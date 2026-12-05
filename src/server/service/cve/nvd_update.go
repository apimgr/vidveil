// SPDX-License-Identifier: MIT
package cve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	nvdDefaultSource = "https://services.nvd.nist.gov/rest/json/cves/2.0"
	nvdPageSize      = 2000
	nvdMaxPageBytes  = 64 << 20
	nvdWindowLimit   = 120 * 24 * time.Hour
)

type nvdPage struct {
	ResultsPerPage  int `json:"resultsPerPage"`
	StartIndex      int `json:"startIndex"`
	TotalResults    int `json:"totalResults"`
	Vulnerabilities []struct {
		CVE json.RawMessage `json:"cve"`
	} `json:"vulnerabilities"`
}

type nvdRecord struct {
	ID           string `json:"id"`
	Published    string `json:"published"`
	LastModified string `json:"lastModified"`
	Descriptions []struct {
		Lang  string `json:"lang"`
		Value string `json:"value"`
	} `json:"descriptions"`
	Metrics struct {
		V40 []struct {
			CVSSData struct {
				BaseScore float64 `json:"baseScore"`
			} `json:"cvssData"`
		} `json:"cvssMetricV40"`
		V31 []struct {
			CVSSData struct {
				BaseScore float64 `json:"baseScore"`
			} `json:"cvssData"`
		} `json:"cvssMetricV31"`
		V30 []struct {
			CVSSData struct {
				BaseScore float64 `json:"baseScore"`
			} `json:"cvssData"`
		} `json:"cvssMetricV30"`
		V2 []struct {
			CVSSData struct {
				BaseScore float64 `json:"baseScore"`
			} `json:"cvssData"`
		} `json:"cvssMetricV2"`
	} `json:"metrics"`
	References []struct {
		URL string `json:"url"`
	} `json:"references"`
	Configurations []struct {
		Nodes []nvdNode `json:"nodes"`
	} `json:"configurations"`
}

type nvdNode struct {
	CPEMatch []struct {
		Criteria string `json:"criteria"`
	} `json:"cpeMatch"`
	Children []nvdNode `json:"children"`
}

func parseNVDRecord(raw json.RawMessage) (CVEItem, error) {
	var record nvdRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		return CVEItem{}, err
	}
	if !strings.HasPrefix(record.ID, "CVE-") {
		return CVEItem{}, fmt.Errorf("invalid CVE id %q", record.ID)
	}
	published, err := time.Parse(time.RFC3339, record.Published)
	if err != nil {
		return CVEItem{}, fmt.Errorf("invalid published timestamp: %w", err)
	}
	modified, err := time.Parse(time.RFC3339, record.LastModified)
	if err != nil {
		return CVEItem{}, fmt.Errorf("invalid lastModified timestamp: %w", err)
	}
	description := ""
	for _, candidate := range record.Descriptions {
		if candidate.Lang == "en" {
			description = candidate.Value
			break
		}
		if description == "" {
			description = candidate.Value
		}
	}
	var score float64
	switch {
	case len(record.Metrics.V40) > 0:
		score = record.Metrics.V40[0].CVSSData.BaseScore
	case len(record.Metrics.V31) > 0:
		score = record.Metrics.V31[0].CVSSData.BaseScore
	case len(record.Metrics.V30) > 0:
		score = record.Metrics.V30[0].CVSSData.BaseScore
	case len(record.Metrics.V2) > 0:
		score = record.Metrics.V2[0].CVSSData.BaseScore
	}
	item := CVEItem{ID: record.ID, Description: description, Published: published, Modified: modified, CVSS: score, Severity: severityForScore(score)}
	for _, reference := range record.References {
		if reference.URL != "" {
			item.References = append(item.References, reference.URL)
		}
	}
	for _, configuration := range record.Configurations {
		for _, node := range configuration.Nodes {
			collectCPEs(node, &item.CPEs)
		}
	}
	return item, nil
}

func collectCPEs(node nvdNode, result *[]string) {
	for _, match := range node.CPEMatch {
		if match.Criteria != "" {
			*result = append(*result, match.Criteria)
		}
	}
	for _, child := range node.Children {
		collectCPEs(child, result)
	}
}

func severityForScore(score float64) string {
	switch {
	case score >= 9:
		return "CRITICAL"
	case score >= 7:
		return "HIGH"
	case score >= 4:
		return "MEDIUM"
	case score > 0:
		return "LOW"
	default:
		return "NONE"
	}
}

func (s *CVEService) updateNVD(ctx context.Context) error {
	config := s.appConfig.Data.CVE
	source := strings.TrimSpace(config.Source)
	if source == "" {
		source = nvdDefaultSource
	}
	endpoint, err := url.Parse(source)
	if err != nil || endpoint.Scheme != "https" || endpoint.Host != "services.nvd.nist.gov" || endpoint.Path != "/rest/json/cves/2.0" || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return fmt.Errorf("invalid NVD API source")
	}
	filename := filepath.Join(s.dataDir, "nvd.json")
	records := make(map[string]json.RawMessage)
	var previousData []byte
	hadPreviousData := false
	if cached, readErr := os.ReadFile(filename); readErr == nil {
		previousData = append([]byte(nil), cached...)
		hadPreviousData = true
		if existing, _, decodeErr := decodeNVDRecords(cached); decodeErr == nil {
			records = existing
		}
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return fmt.Errorf("read cached NVD data: %w", readErr)
	}
	lastUpdate := time.Time{}
	if len(records) > 0 {
		lastUpdate = s.LastUpdate()
	}
	client := s.httpClient
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Minute}
	}
	lastRequest := time.Time{}
	interval := s.requestInterval
	if interval <= 0 {
		interval = 6100 * time.Millisecond
		if config.APIKey != "" {
			interval = 610 * time.Millisecond
		}
	}
	end := time.Now().UTC()
	var windows [][2]time.Time
	if lastUpdate.IsZero() {
		windows = append(windows, [2]time.Time{})
	} else {
		start := lastUpdate.Add(-time.Minute)
		for start.Before(end) {
			windowEnd := start.Add(nvdWindowLimit)
			if windowEnd.After(end) {
				windowEnd = end
			}
			windows = append(windows, [2]time.Time{start, windowEnd})
			start = windowEnd
		}
	}
	for _, window := range windows {
		pageRecords, fetchErr := s.fetchNVDWindow(ctx, client, endpoint, config.APIKey, interval, &lastRequest, window[0], window[1])
		if fetchErr != nil {
			return fetchErr
		}
		for id, record := range pageRecords {
			records[id] = record
		}
	}
	if len(records) == 0 {
		return fmt.Errorf("NVD update produced no valid CVE records")
	}
	ids := make([]string, 0, len(records))
	for id := range records {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	merged := make([]json.RawMessage, 0, len(ids))
	for _, id := range ids {
		merged = append(merged, records[id])
	}
	data, err := json.Marshal(merged)
	if err != nil {
		return fmt.Errorf("encode merged NVD data: %w", err)
	}
	_, items, err := decodeNVDRecords(data)
	if err != nil {
		return fmt.Errorf("validate merged NVD data: %w", err)
	}
	if err := atomicWrite(filepath.Join(s.dataDir, "nvd.json"), append(data, '\n')); err != nil {
		return err
	}
	if err := writeLastUpdated(filepath.Join(s.dataDir, ".last_updated"), end); err != nil {
		if hadPreviousData {
			if restoreErr := atomicWrite(filename, previousData); restoreErr != nil {
				return errors.Join(err, fmt.Errorf("restore prior NVD data after freshness-marker failure: %w", restoreErr))
			}
		} else if removeErr := os.Remove(filename); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return errors.Join(err, fmt.Errorf("remove unmarked first NVD snapshot: %w", removeErr))
		}
		return err
	}
	s.mu.Lock()
	s.cveData = items
	s.mu.Unlock()
	return nil
}

func (s *CVEService) fetchNVDWindow(ctx context.Context, client *http.Client, endpoint *url.URL, apiKey string, interval time.Duration, lastRequest *time.Time, start, end time.Time) (map[string]json.RawMessage, error) {
	result := make(map[string]json.RawMessage)
	startIndex := 0
	knownTotal := -1
	for {
		if !lastRequest.IsZero() {
			wait := interval - time.Since(*lastRequest)
			if wait > 0 {
				timer := time.NewTimer(wait)
				select {
				case <-timer.C:
				case <-ctx.Done():
					timer.Stop()
					return nil, ctx.Err()
				}
			}
		}
		requestURL := *endpoint
		query := requestURL.Query()
		query.Set("resultsPerPage", fmt.Sprint(nvdPageSize))
		query.Set("startIndex", fmt.Sprint(startIndex))
		if !start.IsZero() {
			query.Set("lastModStartDate", start.Format(time.RFC3339))
			query.Set("lastModEndDate", end.Format(time.RFC3339))
		}
		requestURL.RawQuery = query.Encode()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL.String(), nil)
		if err != nil {
			return nil, fmt.Errorf("create NVD API request: %w", err)
		}
		request.Header.Set("Accept", "application/json")
		if apiKey != "" {
			request.Header.Set("apiKey", apiKey)
		}
		*lastRequest = time.Now()
		response, err := client.Do(request)
		if err != nil {
			return nil, fmt.Errorf("request NVD API page: %w", err)
		}
		body, readErr := io.ReadAll(io.LimitReader(response.Body, nvdMaxPageBytes+1))
		closeErr := response.Body.Close()
		if readErr != nil {
			return nil, fmt.Errorf("read NVD API response: %w", readErr)
		}
		if closeErr != nil {
			return nil, fmt.Errorf("close NVD API response: %w", closeErr)
		}
		if len(body) > nvdMaxPageBytes {
			return nil, fmt.Errorf("NVD API page exceeds %d bytes", nvdMaxPageBytes)
		}
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			if response.StatusCode == http.StatusNotFound || response.StatusCode == http.StatusGone {
				s.reportNVDGone(endpoint.String(), response.StatusCode)
			}
			return nil, fmt.Errorf("NVD API returned HTTP %d", response.StatusCode)
		}
		var page nvdPage
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, fmt.Errorf("decode NVD API page: %w", err)
		}
		if page.StartIndex != startIndex || page.ResultsPerPage < 0 || page.ResultsPerPage > nvdPageSize || page.TotalResults < 0 || (page.ResultsPerPage == 0 && page.TotalResults > 0) || len(page.Vulnerabilities) > page.ResultsPerPage {
			return nil, fmt.Errorf("NVD API returned inconsistent pagination metadata")
		}
		if knownTotal < 0 {
			knownTotal = page.TotalResults
		} else if page.TotalResults != knownTotal {
			return nil, fmt.Errorf("NVD API totalResults changed during pagination")
		}
		for index, vulnerability := range page.Vulnerabilities {
			item, err := parseNVDRecord(vulnerability.CVE)
			if err != nil {
				return nil, fmt.Errorf("validate NVD CVE at offset %d: %w", startIndex+index, err)
			}
			result[item.ID] = append(json.RawMessage(nil), vulnerability.CVE...)
		}
		startIndex += len(page.Vulnerabilities)
		if startIndex >= knownTotal {
			return result, nil
		}
		if len(page.Vulnerabilities) == 0 || startIndex <= page.StartIndex {
			return nil, fmt.Errorf("NVD API pagination stopped before totalResults")
		}
	}
}

func atomicWrite(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".nvd-*.tmp")
	if err != nil {
		return fmt.Errorf("create NVD temporary file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := func(primary error) error {
		if removeErr := os.Remove(tmpPath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return errors.Join(primary, fmt.Errorf("remove NVD temporary file: %w", removeErr))
		}
		return primary
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return cleanup(fmt.Errorf("write NVD temporary file: %w", err))
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return cleanup(fmt.Errorf("sync NVD temporary file: %w", err))
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return cleanup(fmt.Errorf("set NVD data permissions: %w", err))
	}
	if err := tmp.Close(); err != nil {
		return cleanup(fmt.Errorf("close NVD temporary file: %w", err))
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return cleanup(fmt.Errorf("replace NVD data: %w", err))
	}
	return nil
}

func writeLastUpdated(path string, updated time.Time) error {
	if err := atomicWrite(path, []byte(updated.UTC().Format(time.RFC3339)+"\n")); err != nil {
		return fmt.Errorf("write NVD freshness marker: %w", err)
	}
	return nil
}
