// SPDX-License-Identifier: MIT
// AI.md PART 11: NVD vulnerability data.
package cve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/service/health"
	"github.com/apimgr/vidveil/src/server/service/logging"
	"github.com/apimgr/vidveil/src/server/service/sourcehealth"
)

const maxNVDDataAge = 72 * time.Hour

// CVEService manages the last-known-good NVD vulnerability dataset.
type CVEService struct {
	appConfig    *config.AppConfig
	securityDir  string
	dataDir      string
	mu           sync.RWMutex
	cveData      map[string]CVEItem
	updateFailed bool
	sourceGone   bool
	logger       *logging.AppLogger
	trivyFailed  bool
	trivyValid   bool
	httpClient   *http.Client
}

// SetLogger attaches the application logger used for permanent source warnings.
func (s *CVEService) SetLogger(logger *logging.AppLogger) {
	s.logger = logger
}

func (s *CVEService) reportNVDStatus(err error) {
	var statusErr *nvdHTTPError
	if !errors.As(err, &statusErr) {
		return
	}
	if statusErr.statusCode != http.StatusUnauthorized && statusErr.statusCode != http.StatusForbidden && statusErr.statusCode != http.StatusMethodNotAllowed && statusErr.statusCode != http.StatusNotFound && statusErr.statusCode != http.StatusGone {
		return
	}
	s.mu.Lock()
	s.sourceGone = true
	logger := s.logger
	s.mu.Unlock()
	if statusErr.statusCode == http.StatusNotFound || statusErr.statusCode == http.StatusGone {
		if logger != nil {
			sourcehealth.ReportGone("cve_nvd", statusErr.sourceURL, statusErr.statusCode, time.Now(), logger.Warn)
		}
		return
	}
	if logger != nil {
		logger.Warn("NVD feed request is permanently misconfigured", map[string]interface{}{"status": statusErr.statusCode})
	}
}

// CVEItem is the searchable subset of a raw NVD CVE record.
type CVEItem struct {
	ID          string    `json:"id"`
	Description string    `json:"description"`
	Published   time.Time `json:"published"`
	Modified    time.Time `json:"modified"`
	CVSS        float64   `json:"cvss"`
	Severity    string    `json:"severity"`
	References  []string  `json:"references"`
	CPEs        []string  `json:"cpes"`
}

// NewCVEService uses the required {data_dir}/security/cve path.
func NewCVEService(appConfig *config.AppConfig) *CVEService {
	securityDir := config.SecurityDataDir(appConfig)
	return &CVEService{
		appConfig:   appConfig,
		securityDir: securityDir,
		dataDir:     filepath.Join(securityDir, "cve"),
		cveData:     make(map[string]CVEItem),
	}
}

// HasData reports whether a valid NVD dataset is currently loaded.
func (s *CVEService) HasData() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.cveData) > 0
}

// HasFreshTrivyData reports whether an enabled Trivy dataset is present and due for refresh.
func (s *CVEService) HasFreshTrivyData() bool {
	return s.hasFreshTrivyData(time.Now())
}

// Initialize loads a cached valid dataset without making startup depend on NVD.
func (s *CVEService) Initialize() error {
	if err := os.MkdirAll(s.dataDir, 0o755); err != nil {
		return fmt.Errorf("create NVD data directory: %w", err)
	}
	filename := filepath.Join(s.dataDir, "nvd.json")
	if _, err := os.Stat(filename); err == nil {
		if err := s.loadCVEData(filename); err != nil {
			return fmt.Errorf("load cached NVD data: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect cached NVD data: %w", err)
	}
	if s.appConfig != nil && s.appConfig.Data.Trivy.Enabled {
		s.trivyValid = trivyDataValid(filepath.Join(s.securityDir, "trivy"))
	}
	return nil
}

// RegisterHealthChecks registers NVD as a noncritical dataset check.
func (s *CVEService) RegisterHealthChecks(registry *health.Registry) {
	if registry == nil {
		return
	}
	_ = registry.Register("cve_nvd", false, func() string {
		s.mu.RLock()
		loaded := len(s.cveData) > 0
		updateFailed := s.updateFailed
		sourceGone := s.sourceGone
		s.mu.RUnlock()
		if sourceGone {
			return health.StatusError
		}
		if !loaded {
			return health.StatusError
		}
		lastUpdate := s.LastUpdate()
		if updateFailed || lastUpdate.IsZero() || time.Since(lastUpdate) > maxNVDDataAge {
			return health.StatusDegraded
		}
		return health.StatusOK
	})
	if s.appConfig != nil && s.appConfig.Data.Trivy.Enabled {
		_ = registry.Register("trivy_db", false, func() string {
			s.mu.RLock()
			failed := s.trivyFailed
			valid := s.trivyValid
			s.mu.RUnlock()
			trivyDir := filepath.Join(s.securityDir, "trivy")
			if !valid || !trivyFilesPresent(trivyDir) {
				return health.StatusError
			}
			metadata, err := readTrivyMetadata(trivyDir)
			if failed || err != nil || time.Since(metadata.UpdatedAt) > maxNVDDataAge || time.Now().After(metadata.NextUpdate) {
				return health.StatusDegraded
			}
			return health.StatusOK
		})
	}
}

func trivyDataValid(dir string) bool {
	if _, err := readTrivyMetadata(dir); err != nil {
		return false
	}
	return validateTrivyDatabase(filepath.Join(dir, "trivy.db")) == nil
}

func trivyFilesPresent(dir string) bool {
	metadata, err := readTrivyMetadata(dir)
	if err != nil || metadata.Version < 1 {
		return false
	}
	info, err := os.Stat(filepath.Join(dir, "trivy.db"))
	return err == nil && info.Mode().IsRegular() && info.Size() >= 100 && info.Size() <= trivyDatabaseMax
}

// loadCVEData validates the stored JSON array before replacing the in-memory index.
func (s *CVEService) loadCVEData(filename string) error {
	data, err := os.ReadFile(filename)
	if err != nil {
		return fmt.Errorf("read NVD data: %w", err)
	}
	records, items, skipped, err := decodeNVDRecords(data)
	s.warnSkippedNVDRecords(skipped)
	if err != nil {
		return err
	}
	if len(records) == 0 {
		return fmt.Errorf("NVD data contains no valid CVE records")
	}
	s.mu.Lock()
	s.cveData = items
	s.mu.Unlock()
	return nil
}

func decodeNVDRecords(data []byte) (map[string]json.RawMessage, map[string]CVEItem, nvdSkippedRecords, error) {
	var rawRecords []json.RawMessage
	if err := json.Unmarshal(data, &rawRecords); err != nil {
		return nil, nil, nvdSkippedRecords{}, fmt.Errorf("parse NVD CVE array: %w", err)
	}
	if len(rawRecords) == 0 {
		return nil, nil, nvdSkippedRecords{}, fmt.Errorf("NVD CVE array is empty")
	}
	records := make(map[string]json.RawMessage, len(rawRecords))
	items := make(map[string]CVEItem, len(rawRecords))
	var skipped nvdSkippedRecords
	for _, raw := range rawRecords {
		item, err := parseNVDRecord(raw)
		if err != nil {
			skipped.add(raw)
			continue
		}
		records[item.ID] = append(json.RawMessage(nil), raw...)
		items[item.ID] = item
	}
	if len(records) == 0 {
		return nil, nil, skipped, fmt.Errorf("NVD CVE array contains no valid records")
	}
	return records, items, skipped, nil
}

// calculateSeverity maps a CVSS base score to its severity label.
func (s *CVEService) calculateSeverity(cvss float64) string {
	switch {
	case cvss >= 9.0:
		return "CRITICAL"
	case cvss >= 7.0:
		return "HIGH"
	case cvss >= 4.0:
		return "MEDIUM"
	case cvss > 0:
		return "LOW"
	default:
		return "NONE"
	}
}

// GetCVE retrieves a specific CVE by ID.
func (s *CVEService) GetCVE(cveID string) (CVEItem, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	item, exists := s.cveData[strings.ToUpper(cveID)]
	return item, exists
}

// SearchByCPE searches indexed CVEs by CPE substring.
func (s *CVEService) SearchByCPE(cpe string) []CVEItem {
	s.mu.RLock()
	defer s.mu.RUnlock()
	needle := strings.ToLower(cpe)
	var results []CVEItem
	for _, item := range s.cveData {
		for _, candidate := range item.CPEs {
			if strings.Contains(strings.ToLower(candidate), needle) {
				results = append(results, item)
				break
			}
		}
	}
	sort.Slice(results, func(i, j int) bool { return results[i].ID < results[j].ID })
	return results
}

// GetStats returns dataset counts without exposing filesystem paths.
func (s *CVEService) GetStats() map[string]interface{} {
	s.mu.RLock()
	defer s.mu.RUnlock()
	severityCounts := make(map[string]int)
	for _, item := range s.cveData {
		severityCounts[item.Severity]++
	}
	return map[string]interface{}{"total_cves": len(s.cveData), "by_severity": severityCounts}
}

// LastUpdate returns the successful NVD file replacement time.
func (s *CVEService) LastUpdate() time.Time {
	data, err := os.ReadFile(filepath.Join(s.dataDir, ".last_updated"))
	if err != nil {
		return time.Time{}
	}
	updated, err := time.Parse(time.RFC3339, strings.TrimSpace(string(data)))
	if err != nil {
		return time.Time{}
	}
	return updated
}

// Update applies the NVD JSON 2.0 feeds and atomically installs the merged dataset.
func (s *CVEService) Update(ctx context.Context) (retErr error) {
	if err := os.MkdirAll(s.dataDir, 0o755); err != nil {
		s.mu.Lock()
		s.updateFailed = true
		s.mu.Unlock()
		return fmt.Errorf("create NVD data directory: %w", err)
	}
	if s.appConfig == nil {
		s.mu.Lock()
		s.updateFailed = true
		s.mu.Unlock()
		return fmt.Errorf("NVD configuration is unavailable")
	}
	nvdErr := s.updateNVD(ctx)
	if nvdErr != nil {
		s.reportNVDStatus(nvdErr)
	}
	s.mu.Lock()
	s.updateFailed = nvdErr != nil
	var permanentFailure *nvdPermanentFailure
	s.sourceGone = errors.As(nvdErr, &permanentFailure)
	s.mu.Unlock()
	trivyErr := s.updateTrivy(ctx)
	s.mu.Lock()
	s.trivyFailed = trivyErr != nil
	s.mu.Unlock()
	return errors.Join(nvdErr, trivyErr)
}
