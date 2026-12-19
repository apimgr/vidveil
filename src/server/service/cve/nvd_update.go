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

type nvdSkippedRecords struct {
	count   int
	firstID string
}

func (skipped *nvdSkippedRecords) add(raw json.RawMessage) {
	skipped.count++
	if skipped.firstID != "" {
		return
	}
	var record struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &record); err != nil || !validNVDRecordID(record.ID) {
		return
	}
	skipped.firstID = record.ID
}

func (skipped *nvdSkippedRecords) merge(other nvdSkippedRecords) {
	skipped.count += other.count
	if skipped.firstID == "" {
		skipped.firstID = other.firstID
	}
}

func validNVDRecordID(id string) bool {
	if !strings.HasPrefix(id, "CVE-") || len(id) > 64 {
		return false
	}
	for _, character := range id {
		if character != '-' && (character < '0' || character > '9') && (character < 'A' || character > 'Z') {
			return false
		}
	}
	return true
}

func (s *CVEService) warnSkippedNVDRecords(skipped nvdSkippedRecords) {
	if skipped.count == 0 || s.logger == nil {
		return
	}
	firstID := skipped.firstID
	if firstID == "" {
		firstID = "unknown"
	}
	s.logger.Warn("NVD records could not be parsed and were skipped", map[string]interface{}{
		"count":        skipped.count,
		"first_cve_id": firstID,
	})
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
	published, err := parseNVDTimestamp(record.Published)
	if err != nil {
		return CVEItem{}, fmt.Errorf("invalid published timestamp: %w", err)
	}
	modified, err := parseNVDTimestamp(record.LastModified)
	if err != nil {
		return CVEItem{}, fmt.Errorf("invalid lastModified timestamp: %w", err)
	}
	score := nvdCVSSScore(record)
	item := CVEItem{
		ID:          record.ID,
		Description: nvdDescription(record.Descriptions),
		Published:   published,
		Modified:    modified,
		CVSS:        score,
		Severity:    severityForScore(score),
		References:  nvdReferences(record.References),
		CPEs:        nvdRecordCPEs(record.Configurations),
	}
	return item, nil
}

func nvdDescription(descriptions []struct {
	Lang  string `json:"lang"`
	Value string `json:"value"`
}) string {
	var fallback string
	for _, description := range descriptions {
		if description.Lang == "en" {
			return description.Value
		}
		if fallback == "" {
			fallback = description.Value
		}
	}
	return fallback
}

func nvdCVSSScore(record nvdRecord) float64 {
	switch {
	case len(record.Metrics.V40) > 0:
		return record.Metrics.V40[0].CVSSData.BaseScore
	case len(record.Metrics.V31) > 0:
		return record.Metrics.V31[0].CVSSData.BaseScore
	case len(record.Metrics.V30) > 0:
		return record.Metrics.V30[0].CVSSData.BaseScore
	case len(record.Metrics.V2) > 0:
		return record.Metrics.V2[0].CVSSData.BaseScore
	default:
		return 0
	}
}

func nvdReferences(references []struct {
	URL string `json:"url"`
}) []string {
	result := make([]string, 0, len(references))
	for _, reference := range references {
		if reference.URL != "" {
			result = append(result, reference.URL)
		}
	}
	return result
}

func nvdRecordCPEs(configurations []struct {
	Nodes []nvdNode `json:"nodes"`
}) []string {
	var result []string
	for _, configuration := range configurations {
		for _, node := range configuration.Nodes {
			collectCPEs(node, &result)
		}
	}
	return result
}

func parseNVDTimestamp(value string) (time.Time, error) {
	if parsed, err := time.Parse(time.RFC3339Nano, value); err == nil {
		return parsed, nil
	}
	for _, layout := range []string{"2006-01-02T15:04:05.999999999", "2006-01-02T15:04:05"} {
		if parsed, err := time.ParseInLocation(layout, value, time.UTC); err == nil {
			return parsed, nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid NVD timestamp %q", value)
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
	var skipped nvdSkippedRecords
	defer func() { s.warnSkippedNVDRecords(skipped) }()
	config := s.appConfig.Data.CVE
	endpoint, err := nvdEndpoint(config.Source)
	if err != nil {
		return err
	}
	filename := filepath.Join(s.dataDir, "nvd.json")
	end := time.Now().UTC()
	state, err := s.loadNVDUpdateState(filename)
	if err != nil {
		return err
	}
	skipped.merge(state.skipped)
	client := s.nvdHTTPClient()
	interval := s.nvdRequestInterval(config.APIKey)
	if err := s.fetchNVDUpdates(ctx, client, endpoint, config.APIKey, interval, end, &state, &skipped); err != nil {
		return err
	}
	return s.persistNVDUpdate(filename, end, state, &skipped)
}

type nvdUpdateState struct {
	records         map[string]json.RawMessage
	previousData    []byte
	hadPreviousData bool
	lastUpdate      time.Time
	skipped         nvdSkippedRecords
}

func nvdEndpoint(source string) (*url.URL, error) {
	source = strings.TrimSpace(source)
	if source == "" {
		source = nvdDefaultSource
	}
	endpoint, err := url.Parse(source)
	if err != nil || endpoint.Scheme != "https" || endpoint.Host != "services.nvd.nist.gov" || endpoint.Path != "/rest/json/cves/2.0" || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return nil, fmt.Errorf("invalid NVD API source")
	}
	return endpoint, nil
}

func (s *CVEService) loadNVDUpdateState(filename string) (nvdUpdateState, error) {
	state := nvdUpdateState{records: make(map[string]json.RawMessage)}
	cached, err := os.ReadFile(filename)
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return nvdUpdateState{}, fmt.Errorf("read cached NVD data: %w", err)
	}
	state.previousData = append([]byte(nil), cached...)
	state.hadPreviousData = true
	existing, _, invalid, decodeErr := decodeNVDRecords(cached)
	state.skipped = invalid
	if decodeErr == nil {
		state.records = existing
		if len(existing) > 0 {
			state.lastUpdate = s.LastUpdate()
		}
	}
	return state, nil
}

func (s *CVEService) nvdHTTPClient() *http.Client {
	if s.httpClient != nil {
		return s.httpClient
	}
	return &http.Client{Timeout: 5 * time.Minute}
}

func (s *CVEService) nvdRequestInterval(apiKey string) time.Duration {
	if s.requestInterval > 0 {
		return s.requestInterval
	}
	if apiKey != "" {
		return 610 * time.Millisecond
	}
	return 6100 * time.Millisecond
}

func nvdUpdateWindows(lastUpdate, end time.Time) [][2]time.Time {
	if lastUpdate.IsZero() {
		return [][2]time.Time{{}}
	}
	var windows [][2]time.Time
	for start := lastUpdate.Add(-time.Minute); start.Before(end); {
		windowEnd := start.Add(nvdWindowLimit)
		if windowEnd.After(end) {
			windowEnd = end
		}
		windows = append(windows, [2]time.Time{start, windowEnd})
		start = windowEnd
	}
	return windows
}

func (s *CVEService) fetchNVDUpdates(ctx context.Context, client *http.Client, endpoint *url.URL, apiKey string, interval time.Duration, end time.Time, state *nvdUpdateState, skipped *nvdSkippedRecords) error {
	lastRequest := time.Time{}
	for _, window := range nvdUpdateWindows(state.lastUpdate, end) {
		pageRecords, err := s.fetchNVDWindow(ctx, client, endpoint, apiKey, interval, &lastRequest, skipped, window[0], window[1])
		if err != nil {
			return err
		}
		for id, record := range pageRecords {
			state.records[id] = record
		}
	}
	return nil
}

func (s *CVEService) persistNVDUpdate(filename string, end time.Time, state nvdUpdateState, skipped *nvdSkippedRecords) error {
	if len(state.records) == 0 {
		return fmt.Errorf("NVD update produced no valid CVE records")
	}
	ids := make([]string, 0, len(state.records))
	for id := range state.records {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	data, err := marshalNVDRecords(ids, state.records)
	if err != nil {
		return err
	}
	_, items, invalid, err := decodeNVDRecords(data)
	if err != nil {
		return fmt.Errorf("validate merged NVD data: %w", err)
	}
	skipped.merge(invalid)
	if err := atomicWrite(filename, append(data, '\n')); err != nil {
		return err
	}
	if err := writeLastUpdated(filepath.Join(filepath.Dir(filename), ".last_updated"), end); err != nil {
		return rollbackNVDData(filename, state, err)
	}
	s.mu.Lock()
	s.cveData = items
	s.mu.Unlock()
	return nil
}

func marshalNVDRecords(ids []string, records map[string]json.RawMessage) ([]byte, error) {
	merged := make([]json.RawMessage, 0, len(ids))
	for _, id := range ids {
		merged = append(merged, records[id])
	}
	data, err := json.Marshal(merged)
	if err != nil {
		return nil, fmt.Errorf("encode merged NVD data: %w", err)
	}
	return data, nil
}

func rollbackNVDData(filename string, state nvdUpdateState, cause error) error {
	if state.hadPreviousData {
		if restoreErr := atomicWrite(filename, state.previousData); restoreErr != nil {
			return errors.Join(cause, fmt.Errorf("restore prior NVD data after freshness-marker failure: %w", restoreErr))
		}
		return cause
	}
	if removeErr := os.Remove(filename); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
		return errors.Join(cause, fmt.Errorf("remove unmarked first NVD snapshot: %w", removeErr))
	}
	return cause
}

func (s *CVEService) fetchNVDWindow(ctx context.Context, client *http.Client, endpoint *url.URL, apiKey string, interval time.Duration, lastRequest *time.Time, skipped *nvdSkippedRecords, start, end time.Time) (map[string]json.RawMessage, error) {
	result := make(map[string]json.RawMessage)
	startIndex := 0
	knownTotal := -1
	for {
		if err := waitForNVDRequest(ctx, interval, lastRequest); err != nil {
			return nil, err
		}
		page, err := s.fetchNVDPage(ctx, client, endpoint, apiKey, startIndex, start, end, lastRequest)
		if err != nil {
			return nil, err
		}
		if knownTotal < 0 {
			knownTotal = page.TotalResults
		} else if page.TotalResults != knownTotal {
			return nil, fmt.Errorf("NVD API totalResults changed during pagination")
		}
		if err := addNVDPageRecords(page, result, skipped, startIndex); err != nil {
			return nil, err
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

func waitForNVDRequest(ctx context.Context, interval time.Duration, lastRequest *time.Time) error {
	if lastRequest.IsZero() {
		return nil
	}
	wait := interval - time.Since(*lastRequest)
	if wait <= 0 {
		return nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *CVEService) fetchNVDPage(ctx context.Context, client *http.Client, endpoint *url.URL, apiKey string, startIndex int, start, end time.Time, lastRequest *time.Time) (nvdPage, error) {
	requestURL := nvdPageURL(endpoint, startIndex, start, end)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL.String(), nil)
	if err != nil {
		return nvdPage{}, fmt.Errorf("create NVD API request: %w", err)
	}
	request.Header.Set("Accept", "application/json")
	if apiKey != "" {
		request.Header.Set("apiKey", apiKey)
	}
	*lastRequest = time.Now()
	response, err := client.Do(request)
	if err != nil {
		return nvdPage{}, fmt.Errorf("request NVD API page: %w", err)
	}
	page, err := s.decodeNVDPage(response, endpoint.String())
	if err != nil {
		return nvdPage{}, err
	}
	if err := validateNVDPage(page, startIndex); err != nil {
		return nvdPage{}, err
	}
	return page, nil
}

func nvdPageURL(endpoint *url.URL, startIndex int, start, end time.Time) *url.URL {
	requestURL := *endpoint
	query := requestURL.Query()
	query.Set("resultsPerPage", fmt.Sprint(nvdPageSize))
	query.Set("startIndex", fmt.Sprint(startIndex))
	if !start.IsZero() {
		query.Set("lastModStartDate", start.Format(time.RFC3339))
		query.Set("lastModEndDate", end.Format(time.RFC3339))
	}
	requestURL.RawQuery = query.Encode()
	return &requestURL
}

func (s *CVEService) decodeNVDPage(response *http.Response, endpoint string) (nvdPage, error) {
	body, readErr := io.ReadAll(io.LimitReader(response.Body, nvdMaxPageBytes+1))
	closeErr := response.Body.Close()
	if readErr != nil {
		return nvdPage{}, fmt.Errorf("read NVD API response: %w", readErr)
	}
	if closeErr != nil {
		return nvdPage{}, fmt.Errorf("close NVD API response: %w", closeErr)
	}
	if len(body) > nvdMaxPageBytes {
		return nvdPage{}, fmt.Errorf("NVD API page exceeds %d bytes", nvdMaxPageBytes)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		if response.StatusCode == http.StatusNotFound || response.StatusCode == http.StatusGone {
			s.reportNVDGone(endpoint, response.StatusCode)
		}
		return nvdPage{}, fmt.Errorf("NVD API returned HTTP %d", response.StatusCode)
	}
	var page nvdPage
	if err := json.Unmarshal(body, &page); err != nil {
		return nvdPage{}, fmt.Errorf("decode NVD API page: %w", err)
	}
	return page, nil
}

func validateNVDPage(page nvdPage, startIndex int) error {
	if page.StartIndex != startIndex || page.ResultsPerPage < 0 || page.ResultsPerPage > nvdPageSize || page.TotalResults < 0 || (page.ResultsPerPage == 0 && page.TotalResults > 0) || len(page.Vulnerabilities) > page.ResultsPerPage {
		return fmt.Errorf("NVD API returned inconsistent pagination metadata")
	}
	return nil
}

func addNVDPageRecords(page nvdPage, result map[string]json.RawMessage, skipped *nvdSkippedRecords, startIndex int) error {
	validRecords := 0
	for _, vulnerability := range page.Vulnerabilities {
		item, err := parseNVDRecord(vulnerability.CVE)
		if err != nil {
			skipped.add(vulnerability.CVE)
			continue
		}
		result[item.ID] = append(json.RawMessage(nil), vulnerability.CVE...)
		validRecords++
	}
	if len(page.Vulnerabilities) > 0 && validRecords == 0 {
		return fmt.Errorf("NVD API page at offset %d contains no valid CVE records", startIndex)
	}
	return nil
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
