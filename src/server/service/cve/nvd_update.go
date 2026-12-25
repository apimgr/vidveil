// SPDX-License-Identifier: MIT
package cve

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/apimgr/vidveil/src/server/service/retry"
)

const (
	nvdDefaultSource = "https://nvd.nist.gov/feeds/json/cve/2.0"
	nvdFeedTimeout   = 5 * time.Minute
	nvdMaxMetaBytes  = 1 << 20
)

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
	if err := json.Unmarshal(raw, &record); err == nil {
		skipped.firstID = record.ID
	}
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
		"count": skipped.count, "first_cve_id": firstID,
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

type nvdFeedMeta struct {
	SHA256 string
	GZSize int64
}

type nvdHTTPError struct {
	statusCode int
	sourceURL  string
}

func (e *nvdHTTPError) Error() string {
	return fmt.Sprintf("NVD feed returned HTTP %d", e.statusCode)
}

type nvdPermanentFailure struct {
	err error
}

func (e *nvdPermanentFailure) Error() string { return e.err.Error() }

func (e *nvdPermanentFailure) Unwrap() error { return e.err }

func (e *nvdPermanentFailure) PermanentTaskFailure() bool { return true }

type nvdFeedEnvelope struct {
	Format          string `json:"format"`
	Version         string `json:"version"`
	Vulnerabilities []struct {
		CVE json.RawMessage `json:"cve"`
	} `json:"vulnerabilities"`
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
	return CVEItem{
		ID: record.ID, Description: nvdDescription(record.Descriptions), Published: published,
		Modified: modified, CVSS: score, Severity: severityForScore(score),
		References: nvdReferences(record.References), CPEs: nvdRecordCPEs(record.Configurations),
	}, nil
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
	base, err := nvdFeedBase(s.appConfig.Data.CVE.Source)
	if err != nil {
		return err
	}
	feedsDir := filepath.Join(s.dataDir, "feeds")
	if err := os.MkdirAll(feedsDir, 0o755); err != nil {
		return fmt.Errorf("create NVD feed cache: %w", err)
	}
	client := s.nvdHTTPClient()
	modifiedMeta, err := s.readNVDFeedMeta(ctx, client, base, "modified")
	if err != nil {
		return err
	}
	filename := filepath.Join(s.dataDir, "nvd.json")
	state, err := s.loadNVDUpdateState(filename)
	if err != nil {
		return err
	}
	appliedHash, _ := os.ReadFile(filepath.Join(s.dataDir, ".modified.sha256"))
	if nvdUpdateIsCurrent(state.lastUpdate, appliedHash, modifiedMeta.SHA256) {
		return nil
	}
	if err := s.applyNVDUpdate(ctx, client, base, feedsDir, filename, modifiedMeta, &state, &skipped); err != nil {
		return err
	}
	return nil
}

func nvdUpdateIsCurrent(lastUpdate time.Time, appliedHash []byte, modifiedHash string) bool {
	return !lastUpdate.IsZero() && strings.TrimSpace(string(appliedHash)) == modifiedHash && time.Since(lastUpdate) <= 7*24*time.Hour
}

func (s *CVEService) applyNVDUpdate(ctx context.Context, client *http.Client, base *url.URL, feedsDir, filename string, modifiedMeta nvdFeedMeta, state *nvdUpdateState, skipped *nvdSkippedRecords) error {
	currentYear := time.Now().UTC().Year()
	initialImport := state.lastUpdate.IsZero()
	if initialImport {
		state.records = make(map[string]json.RawMessage)
		if err := s.ensureNVDYearFeeds(ctx, client, base, feedsDir, currentYear); err != nil {
			return err
		}
		if err := s.ensureNVDFeed(ctx, client, base, feedsDir, "modified", modifiedMeta); err != nil {
			return err
		}
		if err := s.mergeNVDYearFeeds(feedsDir, currentYear, state.records, skipped); err != nil {
			return err
		}
	} else if time.Since(state.lastUpdate) > 7*24*time.Hour {
		state.records = make(map[string]json.RawMessage)
		if err := s.ensureNVDYearFeeds(ctx, client, base, feedsDir, currentYear); err != nil {
			return err
		}
		if err := s.mergeNVDYearFeeds(feedsDir, currentYear, state.records, skipped); err != nil {
			return err
		}
	}
	if !initialImport {
		if err := s.ensureNVDFeed(ctx, client, base, feedsDir, "modified", modifiedMeta); err != nil {
			return err
		}
	}
	if err := s.mergeNVDFeed(filepath.Join(feedsDir, "modified.json.gz"), state.records, skipped); err != nil {
		return err
	}
	if err := s.persistNVDUpdate(filename, time.Now().UTC(), *state, modifiedMeta.SHA256, skipped); err != nil {
		return err
	}
	return nil
}

func (s *CVEService) ensureNVDYearFeeds(ctx context.Context, client *http.Client, base *url.URL, feedsDir string, currentYear int) error {
	for year := 2002; year <= currentYear; year++ {
		name := strconv.Itoa(year)
		meta, err := s.readNVDFeedMeta(ctx, client, base, name)
		if err != nil {
			return err
		}
		if err := s.ensureNVDFeed(ctx, client, base, feedsDir, name, meta); err != nil {
			return err
		}
	}
	return nil
}

func (s *CVEService) mergeNVDYearFeeds(feedsDir string, currentYear int, records map[string]json.RawMessage, skipped *nvdSkippedRecords) error {
	for year := 2002; year <= currentYear; year++ {
		filename := filepath.Join(feedsDir, strconv.Itoa(year)+".json.gz")
		if err := s.mergeNVDFeed(filename, records, skipped); err != nil {
			return err
		}
	}
	return nil
}

type nvdUpdateState struct {
	records         map[string]json.RawMessage
	previousData    []byte
	hadPreviousData bool
	lastUpdate      time.Time
	skipped         nvdSkippedRecords
}

func nvdFeedBase(source string) (*url.URL, error) {
	if strings.TrimSpace(source) == "" {
		source = nvdDefaultSource
	}
	base, err := url.Parse(source)
	if err != nil || base.Scheme != "https" || base.Host != "nvd.nist.gov" || base.Path != "/feeds/json/cve/2.0" || base.User != nil || base.RawQuery != "" || base.Fragment != "" {
		return nil, fmt.Errorf("invalid NVD JSON 2.0 feed source")
	}
	return base, nil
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
	return &http.Client{}
}

func (s *CVEService) readNVDFeedMeta(ctx context.Context, client *http.Client, base *url.URL, name string) (nvdFeedMeta, error) {
	data, err := s.fetchNVDURL(ctx, client, nvdFeedURL(base, name, ".meta"), nvdMaxMetaBytes)
	if err != nil {
		return nvdFeedMeta{}, fmt.Errorf("download NVD %s metadata: %w", name, err)
	}
	meta := nvdFeedMeta{}
	for _, line := range strings.Split(string(data), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok {
			continue
		}
		switch strings.TrimSpace(key) {
		case "sha256":
			meta.SHA256 = strings.ToLower(strings.TrimSpace(value))
		case "gzSize":
			meta.GZSize, _ = strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		}
	}
	if len(meta.SHA256) != sha256.Size*2 {
		return nvdFeedMeta{}, fmt.Errorf("NVD %s metadata has no valid sha256", name)
	}
	if _, err := hex.DecodeString(meta.SHA256); err != nil {
		return nvdFeedMeta{}, fmt.Errorf("NVD %s metadata has invalid sha256", name)
	}
	return meta, nil
}

func nvdFeedURL(base *url.URL, name, suffix string) string {
	copy := *base
	filename := "nvdcve-2.0-" + name + ".json" + suffix
	if suffix == ".meta" {
		filename = "nvdcve-2.0-" + name + ".meta"
	}
	copy.Path = strings.TrimRight(copy.Path, "/") + "/" + filename
	return copy.String()
}

func (s *CVEService) ensureNVDFeed(ctx context.Context, client *http.Client, base *url.URL, directory, name string, meta nvdFeedMeta) error {
	path := filepath.Join(directory, name+".json.gz")
	metaPath := filepath.Join(directory, name+".meta")
	if cachedMeta, err := os.ReadFile(metaPath); err == nil && strings.TrimSpace(string(cachedMeta)) == meta.SHA256 {
		if valid, err := verifyNVDGzip(path, meta.SHA256); err == nil && valid {
			return nil
		}
	}
	compressed, err := s.fetchNVDURL(ctx, client, nvdFeedURL(base, name, ".gz"), 0)
	if err != nil {
		return fmt.Errorf("download NVD %s feed: %w", name, err)
	}
	if meta.GZSize > 0 && int64(len(compressed)) != meta.GZSize {
		return fmt.Errorf("NVD %s feed size does not match metadata", name)
	}
	stageDir := filepath.Join(s.appConfig.Runtime.CacheDir, "tmp")
	if err := stageNVDFeed(compressed, meta.SHA256, stageDir, path); err != nil {
		return fmt.Errorf("verify and install NVD %s feed: %w", name, err)
	}
	if err := atomicWrite(metaPath, []byte(meta.SHA256+"\n")); err != nil {
		return err
	}
	return nil
}

func verifyNVDGzip(path, expected string) (bool, error) {
	compressed, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	return true, verifyNVDGzipBytes(compressed, expected)
}

func verifyNVDGzipBytes(compressed []byte, expected string) error {
	reader, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return err
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, reader); err != nil {
		_ = reader.Close()
		return err
	}
	if err := reader.Close(); err != nil {
		return err
	}
	if hex.EncodeToString(hash.Sum(nil)) != expected {
		return fmt.Errorf("uncompressed sha256 mismatch")
	}
	return nil
}

func (s *CVEService) fetchNVDURL(ctx context.Context, client *http.Client, rawURL string, limit int64) ([]byte, error) {
	cfg := &retry.RetryConfig{MaxAttempts: 4, InitialDelay: time.Second, MaxDelay: 30 * time.Second, Multiplier: 2, Jitter: 0.5}
	return retry.ExecuteWithRetryResult(ctx, cfg, func() ([]byte, error) {
		return s.fetchNVDURLOnce(ctx, client, rawURL, limit)
	})
}

func (s *CVEService) fetchNVDURLOnce(ctx context.Context, client *http.Client, rawURL string, limit int64) ([]byte, error) {
	requestCtx, cancel := context.WithTimeout(ctx, nvdFeedTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create NVD feed request: %w", err)
	}
	request.Header.Set("Accept", "application/json, text/plain, */*")
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("request NVD feed: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		statusErr := &nvdHTTPError{statusCode: response.StatusCode, sourceURL: rawURL}
		switch response.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusMethodNotAllowed, http.StatusNotFound, http.StatusGone:
			return nil, &nvdPermanentFailure{err: statusErr}
		case http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			retryAfter := time.Duration(-1)
			if parsed, ok := parseNVDRetryAfter(response.Header.Get("Retry-After")); ok {
				retryAfter = parsed
			}
			return nil, &retry.HTTPStatusError{Status: response.StatusCode, RetryAfter: retryAfter}
		default:
			return nil, statusErr
		}
	}
	var data []byte
	if limit <= 0 {
		data, err = io.ReadAll(response.Body)
	} else {
		data, err = io.ReadAll(io.LimitReader(response.Body, limit+1))
	}
	if err != nil {
		return nil, fmt.Errorf("read NVD feed response: %w", err)
	}
	if limit > 0 && int64(len(data)) > limit {
		return nil, fmt.Errorf("NVD feed response exceeds %d bytes", limit)
	}
	return data, nil
}

func parseNVDRetryAfter(value string) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if seconds, err := strconv.Atoi(value); err == nil && seconds >= 0 {
		return min(time.Duration(seconds)*time.Second, 5*time.Minute), true
	}
	if retryAt, err := http.ParseTime(value); err == nil {
		return min(max(time.Until(retryAt), 0), 5*time.Minute), true
	}
	return 0, false
}

func stageNVDFeed(compressed []byte, expected, cacheTmp, destination string) error {
	stage, err := os.CreateTemp(cacheTmp, ".nvd-feed-*.tmp")
	if err != nil {
		return fmt.Errorf("create NVD staging file in %q: %w", cacheTmp, err)
	}
	stagePath := stage.Name()
	cleanup := func(cause error) error {
		if removeErr := os.Remove(stagePath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return errors.Join(cause, fmt.Errorf("remove NVD staging file: %w", removeErr))
		}
		return cause
	}
	if _, err := stage.Write(compressed); err != nil {
		_ = stage.Close()
		return cleanup(fmt.Errorf("write NVD staging file: %w", err))
	}
	if err := stage.Sync(); err != nil {
		_ = stage.Close()
		return cleanup(fmt.Errorf("sync NVD staging file: %w", err))
	}
	if err := stage.Close(); err != nil {
		return cleanup(fmt.Errorf("close NVD staging file: %w", err))
	}
	if valid, err := verifyNVDGzip(stagePath, expected); err != nil || !valid {
		if err == nil {
			err = fmt.Errorf("uncompressed sha256 mismatch")
		}
		return cleanup(fmt.Errorf("verify NVD staged feed: %w", err))
	}
	if err := os.Rename(stagePath, destination); err == nil {
		return nil
	}
	if err := copyVerifiedNVDFeed(stagePath, destination); err != nil {
		return cleanup(err)
	}
	return cleanup(nil)
}

func copyVerifiedNVDFeed(source, destination string) error {
	input, err := os.Open(source)
	if err != nil {
		return fmt.Errorf("open verified NVD staging file: %w", err)
	}
	defer func() { _ = input.Close() }()
	output, err := os.CreateTemp(filepath.Dir(destination), ".nvd-feed-*.tmp")
	if err != nil {
		return fmt.Errorf("create NVD feed cache temporary file: %w", err)
	}
	outputPath := output.Name()
	cleanup := func(cause error) error {
		if removeErr := os.Remove(outputPath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return errors.Join(cause, fmt.Errorf("remove NVD feed cache temporary file: %w", removeErr))
		}
		return cause
	}
	if _, err := io.Copy(output, input); err != nil {
		_ = output.Close()
		return cleanup(fmt.Errorf("copy verified NVD feed: %w", err))
	}
	if err := output.Sync(); err != nil {
		_ = output.Close()
		return cleanup(fmt.Errorf("sync NVD feed cache temporary file: %w", err))
	}
	if err := output.Chmod(0o644); err != nil {
		_ = output.Close()
		return cleanup(fmt.Errorf("set NVD feed permissions: %w", err))
	}
	if err := output.Close(); err != nil {
		return cleanup(fmt.Errorf("close NVD feed cache temporary file: %w", err))
	}
	if err := os.Rename(outputPath, destination); err != nil {
		return cleanup(fmt.Errorf("replace NVD cached feed: %w", err))
	}
	return nil
}

func (s *CVEService) mergeNVDFeed(path string, records map[string]json.RawMessage, skipped *nvdSkippedRecords) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open cached NVD feed: %w", err)
	}
	defer func() { _ = file.Close() }()
	reader, err := gzip.NewReader(file)
	if err != nil {
		return fmt.Errorf("open cached NVD gzip feed: %w", err)
	}
	defer func() { _ = reader.Close() }()
	decoder := json.NewDecoder(reader)
	var envelope nvdFeedEnvelope
	if err := decoder.Decode(&envelope); err != nil {
		return fmt.Errorf("decode NVD feed: %w", err)
	}
	if err := decoder.Decode(new(interface{})); err != io.EOF {
		return fmt.Errorf("NVD feed has trailing or incomplete JSON")
	}
	if envelope.Format != "NVD_CVE" || envelope.Version != "2.0" {
		return fmt.Errorf("NVD feed format or version is invalid")
	}
	if len(envelope.Vulnerabilities) == 0 {
		return nil
	}
	validCount := 0
	for _, vulnerability := range envelope.Vulnerabilities {
		item, err := parseNVDRecord(vulnerability.CVE)
		if err != nil {
			skipped.add(vulnerability.CVE)
			continue
		}
		records[item.ID] = append(json.RawMessage(nil), vulnerability.CVE...)
		validCount++
	}
	if validCount == 0 {
		return fmt.Errorf("NVD feed contains no valid vulnerability records")
	}
	return nil
}

func (s *CVEService) persistNVDUpdate(filename string, updated time.Time, state nvdUpdateState, modifiedHash string, skipped *nvdSkippedRecords) error {
	if len(state.records) == 0 {
		return fmt.Errorf("NVD update produced no valid CVE records")
	}
	ids := make([]string, 0, len(state.records))
	for id := range state.records {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	merged := make([]json.RawMessage, 0, len(ids))
	for _, id := range ids {
		merged = append(merged, state.records[id])
	}
	data, err := json.Marshal(merged)
	if err != nil {
		return fmt.Errorf("encode merged NVD data: %w", err)
	}
	_, items, invalid, err := decodeNVDRecords(data)
	if err != nil {
		return fmt.Errorf("validate merged NVD data: %w", err)
	}
	skipped.count += invalid.count
	if skipped.firstID == "" {
		skipped.firstID = invalid.firstID
	}
	lastUpdatedPath := filepath.Join(filepath.Dir(filename), ".last_updated")
	previousLastUpdated, previousLastUpdatedErr := os.ReadFile(lastUpdatedPath)
	if previousLastUpdatedErr != nil && !errors.Is(previousLastUpdatedErr, os.ErrNotExist) {
		return fmt.Errorf("read prior NVD freshness marker: %w", previousLastUpdatedErr)
	}
	if err := atomicWrite(filename, append(data, '\n')); err != nil {
		return err
	}
	if err := writeLastUpdated(lastUpdatedPath, updated); err != nil {
		return rollbackNVDData(filename, state, previousLastUpdated, previousLastUpdatedErr == nil, err)
	}
	if err := atomicWrite(filepath.Join(filepath.Dir(filename), ".modified.sha256"), []byte(modifiedHash+"\n")); err != nil {
		return rollbackNVDData(filename, state, previousLastUpdated, previousLastUpdatedErr == nil, err)
	}
	s.mu.Lock()
	s.cveData = items
	s.mu.Unlock()
	return nil
}

func rollbackNVDData(filename string, state nvdUpdateState, previousLastUpdated []byte, hadPreviousLastUpdated bool, cause error) error {
	lastUpdatedPath := filepath.Join(filepath.Dir(filename), ".last_updated")
	var restoreLastUpdatedErr error
	if hadPreviousLastUpdated {
		restoreLastUpdatedErr = atomicWrite(lastUpdatedPath, previousLastUpdated)
	} else {
		restoreLastUpdatedErr = os.Remove(lastUpdatedPath)
		if errors.Is(restoreLastUpdatedErr, os.ErrNotExist) {
			restoreLastUpdatedErr = nil
		}
	}
	if state.hadPreviousData {
		if restoreErr := atomicWrite(filename, state.previousData); restoreErr != nil {
			return errors.Join(cause, restoreLastUpdatedErr, fmt.Errorf("restore prior NVD data after freshness-marker failure: %w", restoreErr))
		}
		return errors.Join(cause, restoreLastUpdatedErr)
	}
	if removeErr := os.Remove(filename); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
		return errors.Join(cause, restoreLastUpdatedErr, fmt.Errorf("remove unmarked first NVD snapshot: %w", removeErr))
	}
	return errors.Join(cause, restoreLastUpdatedErr)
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
