// SPDX-License-Identifier: MIT
// AI.md PART 19: GeoIP
package geoip

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/oschwald/maxminddb-golang"

	"github.com/apimgr/vidveil/src/common/version"
	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/paths"
	"github.com/apimgr/vidveil/src/server/service/health"
	"github.com/apimgr/vidveil/src/server/service/logging"
	"github.com/apimgr/vidveil/src/server/service/sourcehealth"
)

// Database URLs per AI.md PART 19.
const (
	ASNURL     = "https://github.com/sapics/ip-location-db/releases/download/latest/origin-asn.mmdb"
	CountryURL = "https://github.com/sapics/ip-location-db/releases/download/latest/user-country.mmdb"
	CityURL    = "https://github.com/sapics/ip-location-db/releases/download/latest/dbip-city-ipv4.mmdb"
	CityURLv6  = "https://github.com/sapics/ip-location-db/releases/download/latest/dbip-city-ipv6.mmdb"
)

// countryDBWarnOnce keeps the missing-country-database warning to a single log
// line instead of one per request.
var countryDBWarnOnce sync.Once

// GeoIPResult holds GeoIP lookup results
type GeoIPResult struct {
	IP          string  `json:"ip"`
	Country     string  `json:"country,omitempty"`
	CountryCode string  `json:"country_code,omitempty"`
	City        string  `json:"city,omitempty"`
	Region      string  `json:"region,omitempty"`
	Postal      string  `json:"postal,omitempty"`
	Latitude    float64 `json:"latitude,omitempty"`
	Longitude   float64 `json:"longitude,omitempty"`
	Timezone    string  `json:"timezone,omitempty"`
	ASN         uint    `json:"asn,omitempty"`
	ASNOrg      string  `json:"asn_org,omitempty"`
}

// GeoIPService provides GeoIP lookup functionality
type GeoIPService struct {
	mu        sync.RWMutex
	appConfig *config.AppConfig
	dataDir   string

	asnDB     *maxminddb.Reader
	countryDB *maxminddb.Reader
	// cityDB serves IPv4 lookups and cityDBv6 serves IPv6 lookups: per AI.md
	// PART 19 the DB-IP city databases ship as separate v4/v6 files, so IPv6
	// clients need a separate reader.
	cityDB   *maxminddb.Reader
	cityDBv6 *maxminddb.Reader

	updateFailed map[string]bool
	sourceGone   map[string]bool
	logger       *logging.AppLogger
}

// asnRecord for ASN database queries
type asnRecord struct {
	AutonomousSystemNumber       uint   `maxminddb:"autonomous_system_number"`
	AutonomousSystemOrganization string `maxminddb:"autonomous_system_organization"`
}

// countryRecord for country database queries
type countryRecord struct {
	Country struct {
		ISOCode string `maxminddb:"iso_code"`
	} `maxminddb:"country"`
}

// cityRecord for city database queries
type cityRecord struct {
	City        string  `maxminddb:"city"`
	CountryCode string  `maxminddb:"country_code"`
	State1      string  `maxminddb:"state1"`
	State2      string  `maxminddb:"state2"`
	Postcode    string  `maxminddb:"postcode"`
	Latitude    float64 `maxminddb:"latitude"`
	Longitude   float64 `maxminddb:"longitude"`
	Timezone    string  `maxminddb:"timezone"`
}

func applyCountryRecord(result *GeoIPResult, record countryRecord) {
	result.CountryCode = record.Country.ISOCode
}

func applyCityRecord(result *GeoIPResult, record cityRecord) {
	result.CountryCode = record.CountryCode
	result.City = record.City
	result.Region = record.State1
	if result.Region == "" {
		result.Region = record.State2
	}
	result.Postal = record.Postcode
	result.Latitude = record.Latitude
	result.Longitude = record.Longitude
	result.Timezone = record.Timezone
}

// NewGeoIPService creates a new GeoIP service
// Per AI.md PART 19: GeoIP databases go in {data_dir}/security/geoip/.
func NewGeoIPService(appConfig *config.AppConfig) *GeoIPService {
	dataDir := filepath.Join(config.SecurityDataDir(appConfig), "geoip")

	return &GeoIPService{
		appConfig:    appConfig,
		dataDir:      dataDir,
		updateFailed: make(map[string]bool),
		sourceGone:   make(map[string]bool),
	}
}

// SetLogger attaches the application logger used for permanent source warnings.
func (s *GeoIPService) SetLogger(logger *logging.AppLogger) {
	s.logger = logger
}

// Initialize downloads databases if needed and opens them
func (s *GeoIPService) Initialize() error {
	if err := os.MkdirAll(s.dataDir, 0755); err != nil {
		return fmt.Errorf("failed to create geoip directory: %w", err)
	}

	// Unit and integration harnesses must not depend on an external GeoIP release.
	if !s.appConfig.Runtime.TestMode {
		if err := s.downloadIfMissing(); err != nil {
			log.Printf("geoip: one or more database downloads failed; continuing with available databases: %v", err)
		}
	}

	// Open databases
	return s.openDatabases()
}

// downloadIfMissing downloads databases that don't exist
func (s *GeoIPService) downloadIfMissing() error {
	return s.downloadIfMissingWith(s.downloadFile)
}

func (s *GeoIPService) downloadIfMissingWith(download func(url, path string) error) error {
	var updateErr error
	for _, database := range []struct {
		name string
		id   string
		url  string
		file string
	}{
		{name: "ASN", id: "asn", url: ASNURL, file: "origin-asn.mmdb"},
		{name: "country", id: "country", url: CountryURL, file: "user-country.mmdb"},
		{name: "city IPv4", id: "city_ipv4", url: CityURL, file: "dbip-city-ipv4.mmdb"},
		{name: "city IPv6", id: "city_ipv6", url: CityURLv6, file: "dbip-city-ipv6.mmdb"},
	} {
		updateErr = errors.Join(updateErr, s.downloadDatabaseIfMissing(database.name, database.id, database.url, filepath.Join(s.dataDir, database.file), download))
	}
	return updateErr
}

func (s *GeoIPService) downloadDatabaseIfMissing(name, database, url, path string, download func(url, path string) error) error {
	if _, err := os.Stat(path); err == nil {
		if err := validateMMDB(path); err == nil {
			return nil
		} else {
			log.Printf("geoip: %s database is invalid and will be refreshed: %v", name, err)
		}
	} else if !os.IsNotExist(err) {
		s.setUpdateFailed(database, true)
		return fmt.Errorf("stat %s database: %w", name, err)
	}
	stagePath := path + ".next"
	if err := os.Remove(stagePath); err != nil && !errors.Is(err, os.ErrNotExist) {
		s.setUpdateFailed(database, true)
		return fmt.Errorf("remove stale %s staging file: %w", name, err)
	}
	if err := download(url, stagePath); err != nil {
		err = errors.Join(err, s.reportGeoIPDownloadFailure(database, url, name, stagePath, err))
		s.setUpdateFailed(database, true)
		return fmt.Errorf("download %s database: %w", name, err)
	}
	if err := installGeoIPDatabase(stagePath, path, s.dataDir, database); err != nil {
		if removeErr := os.Remove(stagePath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			err = errors.Join(err, fmt.Errorf("remove failed %s staging file: %w", name, removeErr))
		}
		s.setUpdateFailed(database, true)
		return fmt.Errorf("install %s database: %w", name, err)
	}
	s.setUpdateFailed(database, false)
	s.setDatabaseAvailable(database)
	return nil
}

func (s *GeoIPService) reportGeoIPDownloadFailure(database, url, name, stagePath string, downloadErr error) error {
	var statusErr *sourcehealth.HTTPStatusError
	if errors.As(downloadErr, &statusErr) && (statusErr.StatusCode == http.StatusNotFound || statusErr.StatusCode == http.StatusGone) {
		s.setSourceGone(database, true)
		if s.logger != nil {
			sourcehealth.ReportGone("geoip_"+database, url, statusErr.StatusCode, time.Now(), s.logger.Warn)
		}
	}
	if removeErr := os.Remove(stagePath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
		return fmt.Errorf("remove failed %s staging file: %w", name, removeErr)
	}
	return nil
}

func (s *GeoIPService) setSourceGone(database string, gone bool) {
	s.mu.Lock()
	if s.sourceGone == nil {
		s.sourceGone = make(map[string]bool)
	}
	s.sourceGone[database] = gone
	s.mu.Unlock()
}

func (s *GeoIPService) setUpdateFailed(database string, failed bool) {
	s.mu.Lock()
	if s.updateFailed == nil {
		s.updateFailed = make(map[string]bool)
	}
	s.updateFailed[database] = failed
	s.mu.Unlock()
}

func (s *GeoIPService) setDatabaseAvailable(database string) {
	s.setUpdateFailed(database, false)
	s.setSourceGone(database, false)
}

// downloadFile downloads a file from URL to path
// Validates the MMDB metadata and known-address lookup before atomically replacing the file.
func (s *GeoIPService) downloadFile(url, path string) error {
	return s.downloadFileWithClient(context.Background(), url, path, &http.Client{Timeout: 60 * time.Second})
}

func (s *GeoIPService) downloadFileWithClient(ctx context.Context, url, path string, client *http.Client) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", paths.ProjectName+"/"+version.GetVersion())
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return &sourcehealth.HTTPStatusError{StatusCode: resp.StatusCode}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return fmt.Errorf("create GeoIP database directory: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".geoip-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary GeoIP database: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := func(primary error) error {
		if removeErr := os.Remove(tmpPath); removeErr != nil && !os.IsNotExist(removeErr) {
			return errors.Join(primary, fmt.Errorf("remove temporary GeoIP database: %w", removeErr))
		}
		return primary
	}
	if _, err := io.Copy(tmp, resp.Body); err != nil {
		_ = tmp.Close()
		return cleanup(fmt.Errorf("download GeoIP database: %w", err))
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return cleanup(fmt.Errorf("sync GeoIP database: %w", err))
	}
	if err := tmp.Close(); err != nil {
		return cleanup(fmt.Errorf("close GeoIP database: %w", err))
	}
	if err := validateMMDBForDatabase(tmpPath, path); err != nil {
		return cleanup(fmt.Errorf("validate GeoIP database: %w", err))
	}
	if err := os.Chmod(tmpPath, 0644); err != nil {
		return cleanup(fmt.Errorf("set GeoIP database permissions: %w", err))
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return cleanup(fmt.Errorf("replace GeoIP database: %w", err))
	}
	return nil
}

func installGeoIPDatabase(stagePath, targetPath, dataDir, database string) (retErr error) {
	backupPath, err := snapshotGeoIPDatabase(targetPath)
	if backupPath != "" {
		defer func() {
			if backupPath == "" {
				return
			}
			if removeErr := os.Remove(backupPath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				log.Printf("geoip: could not remove retired database snapshot: %v", removeErr)
			}
		}()
	}
	if err != nil {
		return err
	}
	if err := os.Rename(stagePath, targetPath); err != nil {
		return fmt.Errorf("replace database file: %w", err)
	}
	if err := writeLastUpdated(dataDir, database, time.Now().UTC()); err != nil {
		if backupPath != "" {
			if restoreErr := os.Rename(backupPath, targetPath); restoreErr != nil {
				backupPath = ""
				return errors.Join(fmt.Errorf("write database freshness marker: %w", err), fmt.Errorf("restore previous database: %w", restoreErr))
			}
			backupPath = ""
		} else if removeErr := os.Remove(targetPath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return errors.Join(fmt.Errorf("write database freshness marker: %w", err), fmt.Errorf("remove unmarked database: %w", removeErr))
		}
		return fmt.Errorf("write database freshness marker: %w", err)
	}
	return nil
}

func snapshotGeoIPDatabase(targetPath string) (string, error) {
	info, err := os.Stat(targetPath)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("inspect previous database: %w", err)
	}
	backup, err := os.CreateTemp(filepath.Dir(targetPath), ".geoip-rollback-*")
	if err != nil {
		return "", fmt.Errorf("create previous database snapshot: %w", err)
	}
	backupPath := backup.Name()
	original, err := os.Open(targetPath)
	if err != nil {
		_ = backup.Close()
		return backupPath, fmt.Errorf("open previous database for snapshot: %w", err)
	}
	_, copyErr := io.Copy(backup, original)
	closeOriginalErr := original.Close()
	if copyErr != nil || closeOriginalErr != nil {
		_ = backup.Close()
		return backupPath, fmt.Errorf("copy previous database snapshot: %w", errors.Join(copyErr, closeOriginalErr))
	}
	if err := backup.Chmod(info.Mode().Perm()); err != nil {
		_ = backup.Close()
		return backupPath, fmt.Errorf("preserve previous database permissions: %w", err)
	}
	if err := backup.Sync(); err != nil {
		_ = backup.Close()
		return backupPath, fmt.Errorf("sync previous database snapshot: %w", err)
	}
	if err := backup.Close(); err != nil {
		return backupPath, fmt.Errorf("close previous database snapshot: %w", err)
	}
	return backupPath, nil
}

type databaseValidation struct {
	databaseType string
	address      string
}

type healthDatabase struct {
	key    string
	name   string
	path   string
	marker string
}

func databaseValidationForPath(path string) (databaseValidation, error) {
	name := strings.TrimSuffix(filepath.Base(path), ".next")
	switch name {
	case "origin-asn.mmdb":
		return databaseValidation{databaseType: "ASN (compat=GeoLite2-ASN)", address: "8.8.8.8"}, nil
	case "user-country.mmdb":
		return databaseValidation{databaseType: "Country (compat=GeoLite2-Country)", address: "8.8.8.8"}, nil
	case "dbip-city-ipv4.mmdb":
		return databaseValidation{databaseType: "city ipv4", address: "8.8.8.8"}, nil
	case "dbip-city-ipv6.mmdb":
		return databaseValidation{databaseType: "city ipv6", address: "2001:4860:4860::8888"}, nil
	default:
		return databaseValidation{}, fmt.Errorf("unrecognized GeoIP database file %q", name)
	}
}

func validateMMDB(path string) error {
	return validateMMDBForDatabase(path, path)
}

func validateMMDBForDatabase(filePath, databasePath string) error {
	expected, err := databaseValidationForPath(databasePath)
	if err != nil {
		return err
	}
	db, err := maxminddb.Open(filePath)
	if err != nil {
		return fmt.Errorf("open MMDB: %w", err)
	}
	defer func() { _ = db.Close() }()
	if err := validateDatabaseMetadata(db.Metadata, expected, time.Now()); err != nil {
		return err
	}
	address := net.ParseIP(expected.address)
	var record map[string]any
	if err := db.Lookup(address, &record); err != nil {
		return fmt.Errorf("known-address lookup failed: %w", err)
	}
	return nil
}

func validateDatabaseMetadata(metadata maxminddb.Metadata, expected databaseValidation, now time.Time) error {
	if metadata.DatabaseType != expected.databaseType {
		return fmt.Errorf("database_type is %q, want %q", metadata.DatabaseType, expected.databaseType)
	}
	if metadata.BuildEpoch == 0 || metadata.BuildEpoch > uint(now.Unix())+24*60*60 {
		return fmt.Errorf("build_epoch %d is not sane", metadata.BuildEpoch)
	}
	if metadata.NodeCount == 0 || metadata.NodeCount > 1<<31 {
		return fmt.Errorf("node_count %d is not sane", metadata.NodeCount)
	}
	if metadata.RecordSize != 24 && metadata.RecordSize != 28 && metadata.RecordSize != 32 {
		return fmt.Errorf("record_size %d is not supported", metadata.RecordSize)
	}
	return nil
}

func writeLastUpdated(dir, database string, updated time.Time) error {
	marker := filepath.Join(dir, database+".last_updated")
	tmp, err := os.CreateTemp(dir, "."+database+".last_updated-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := fmt.Fprintln(tmp, updated.UTC().Format(time.RFC3339)); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, marker); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func lastUpdated(dir, database string) (time.Time, error) {
	content, err := os.ReadFile(filepath.Join(dir, database+".last_updated"))
	if err != nil {
		return time.Time{}, err
	}
	updated, err := time.Parse(time.RFC3339, strings.TrimSpace(string(content)))
	if err != nil {
		return time.Time{}, fmt.Errorf("parse GeoIP last-updated timestamp: %w", err)
	}
	return updated, nil
}

// openDatabases opens the fixed GeoIP database set from AI.md PART 19.
func (s *GeoIPService) openDatabases() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	var openErr error
	open := func(label, path string, target **maxminddb.Reader) {
		if _, err := os.Stat(path); err != nil {
			if !os.IsNotExist(err) {
				openErr = errors.Join(openErr, fmt.Errorf("stat %s database: %w", label, err))
			}
			return
		}
		if err := validateMMDB(path); err != nil {
			openErr = errors.Join(openErr, fmt.Errorf("validate %s database: %w", label, err))
			log.Printf("geoip: %s database unavailable: %v", label, err)
			return
		}
		db, err := maxminddb.Open(path)
		if err != nil {
			openErr = errors.Join(openErr, fmt.Errorf("open %s database: %w", label, err))
			log.Printf("geoip: %s database unavailable: %v", label, err)
			return
		}
		*target = db
	}
	open("ASN", filepath.Join(s.dataDir, "origin-asn.mmdb"), &s.asnDB)
	open("country", filepath.Join(s.dataDir, "user-country.mmdb"), &s.countryDB)
	open("city IPv4", filepath.Join(s.dataDir, "dbip-city-ipv4.mmdb"), &s.cityDB)
	open("city IPv6", filepath.Join(s.dataDir, "dbip-city-ipv6.mmdb"), &s.cityDBv6)

	// A corrupt or unavailable dataset is isolated; other open databases remain usable.
	if openErr != nil {
		log.Printf("geoip: one or more database files could not be opened: %v", openErr)
	}
	return nil
}

// Lookup performs a GeoIP lookup for an IP address
func (s *GeoIPService) Lookup(ipStr string) *GeoIPResult {
	ip := net.ParseIP(ipStr)
	if ip == nil {
		return &GeoIPResult{IP: ipStr}
	}

	result := &GeoIPResult{IP: ipStr}
	if isPrivateIP(ip) {
		return result
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	// ASN lookup
	if s.asnDB != nil {
		var record asnRecord
		if err := s.asnDB.Lookup(ip, &record); err == nil {
			result.ASN = record.AutonomousSystemNumber
			result.ASNOrg = record.AutonomousSystemOrganization
		}
	}

	// Country lookup (prefer the family-appropriate city DB if available).
	// IPv6 clients query cityDBv6; IPv4 clients query cityDB. When the
	// family-specific reader is missing, cityReader stays nil so the lookup
	// drops to the family-agnostic country-only DB below rather than probing a
	// database that cannot contain this address family.
	var cityReader *maxminddb.Reader
	if ip.To4() != nil {
		cityReader = s.cityDB
	} else {
		cityReader = s.cityDBv6
	}
	if cityReader != nil {
		var record cityRecord
		if err := cityReader.Lookup(ip, &record); err == nil {
			applyCityRecord(result, record)
		}
	}
	if result.CountryCode == "" && s.countryDB != nil {
		var record countryRecord
		if err := s.countryDB.Lookup(ip, &record); err == nil {
			applyCountryRecord(result, record)
		}
	}

	return result
}

// isPrivateIP reports whether ip is an RFC 1918 / RFC 4193 / loopback / link-local address.
// Private and internal IPs are never subject to country blocking per AI.md PART 19.
func isPrivateIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	privateRanges := []net.IPNet{
		{IP: net.ParseIP("10.0.0.0"), Mask: net.CIDRMask(8, 32)},
		{IP: net.ParseIP("172.16.0.0"), Mask: net.CIDRMask(12, 32)},
		{IP: net.ParseIP("192.168.0.0"), Mask: net.CIDRMask(16, 32)},
		{IP: net.ParseIP("fc00::"), Mask: net.CIDRMask(7, 128)},
		{IP: net.ParseIP("fe80::"), Mask: net.CIDRMask(10, 128)},
	}
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return true
	}
	for _, r := range privateRanges {
		if r.Contains(ip) {
			return true
		}
	}
	return false
}

// IsBlocked checks country lists per AI.md PART 19. AllowCountries takes
// precedence when both lists are set. Private and loopback IPs are never blocked.
func (s *GeoIPService) IsBlocked(ipStr string) bool {
	return s.IsBlockedForRequest(ipStr, false)
}

// IsBlockedForRequest applies configured country, unknown-location, and Tor
// policies. Tor classification and policy do not depend on Country database
// availability; country-based decisions preserve fail-open behavior.
func (s *GeoIPService) IsBlockedForRequest(ipStr string, isTor bool) bool {
	allowList := s.appConfig.Server.GeoIP.AllowCountries
	denyList := s.appConfig.Server.GeoIP.DenyCountries
	unknownBehavior := s.appConfig.Server.GeoIP.UnknownBehavior
	torBehavior := s.appConfig.Server.GeoIP.TorBehavior
	if len(allowList) == 0 && len(denyList) == 0 && unknownBehavior != "block" && torBehavior != "block" {
		return false
	}

	if isTor {
		return torBehavior == "block"
	}

	// Per AI.md PART 19: private/internal IPs are never country-blocked.
	ip := net.ParseIP(ipStr)
	if isPrivateIP(ip) {
		return false
	}
	countryCode, available := s.lookupCountry(ip)
	if !available {
		countryDBWarnOnce.Do(func() {
			log.Printf("geoip: country database unavailable, country blocking skipped")
		})
		return false
	}
	if countryCode == "" {
		return unknownBehavior == "block"
	}
	if len(allowList) > 0 {
		for _, code := range allowList {
			if code == countryCode {
				return false
			}
		}
		return true
	}

	for _, code := range denyList {
		if code == countryCode {
			return true
		}
	}
	return false
}

// countryLookupAvailable reports whether the canonical Country database is open.
func (s *GeoIPService) lookupCountry(ip net.IP) (string, bool) {
	if ip == nil {
		return "", false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.countryDB == nil {
		return "", false
	}
	var record countryRecord
	if err := s.countryDB.Lookup(ip, &record); err != nil {
		return "", false
	}
	result := &GeoIPResult{}
	applyCountryRecord(result, record)
	return result.CountryCode, true
}

// RestrictedContentIDs returns no restrictions because VidVeil has no
// durable, public, user-addressable content records eligible under PART 19.
func (s *GeoIPService) RestrictedContentIDs(string, bool) []string {
	return nil
}

// Update downloads fresh databases
type geoIPUpdate struct{ url, path, name string }

func (s *GeoIPService) Update(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	updates := s.geoIPUpdateFiles()
	staged, validStages, updateErr := s.stageGeoIPUpdates(ctx, updates)
	if len(validStages) == 0 {
		return cleanupGeoIPStages(staged, updateErr)
	}
	if err := s.closeGeoIPDatabasesForUpdate(updates, validStages); err != nil {
		return cleanupGeoIPStages(staged, errors.Join(updateErr, err))
	}
	return s.installGeoIPUpdates(updates, staged, validStages, updateErr)
}

func (s *GeoIPService) geoIPUpdateFiles() []geoIPUpdate {
	return []geoIPUpdate{
		{ASNURL, filepath.Join(s.dataDir, "origin-asn.mmdb"), "asn"},
		{CountryURL, filepath.Join(s.dataDir, "user-country.mmdb"), "country"},
		{CityURL, filepath.Join(s.dataDir, "dbip-city-ipv4.mmdb"), "city_ipv4"},
		{CityURLv6, filepath.Join(s.dataDir, "dbip-city-ipv6.mmdb"), "city_ipv6"},
	}
}

func (s *GeoIPService) stageGeoIPUpdates(ctx context.Context, updates []geoIPUpdate) ([]string, map[int]bool, error) {
	staged := make([]string, len(updates))
	var updateErr error
	validStages := make(map[int]bool, len(updates))
	for i, item := range updates {
		stagePath := item.path + ".next"
		staged[i] = stagePath
		if err := os.Remove(stagePath); err != nil && !os.IsNotExist(err) {
			updateErr = errors.Join(updateErr, fmt.Errorf("remove stale staged database %s: %w", item.name, err))
			s.setUpdateFailed(item.name, true)
			staged[i] = ""
			continue
		}
		if err := s.downloadFileWithClient(ctx, item.url, stagePath, &http.Client{Timeout: 60 * time.Second}); err != nil {
			updateErr = errors.Join(updateErr, fmt.Errorf("failed to update %s: %w", item.name, err))
			s.setUpdateFailed(item.name, true)
			continue
		}
		validStages[i] = true
	}
	return staged, validStages, updateErr
}

func (s *GeoIPService) closeGeoIPDatabasesForUpdate(updates []geoIPUpdate, validStages map[int]bool) error {
	if err := s.Close(); err != nil {
		closeErr := fmt.Errorf("close current GeoIP databases before update: %w", err)
		for i, item := range updates {
			if validStages[i] {
				s.setUpdateFailed(item.name, true)
			}
		}
		_ = s.openDatabases()
		return closeErr
	}
	return nil
}

func (s *GeoIPService) installGeoIPUpdates(updates []geoIPUpdate, staged []string, validStages map[int]bool, updateErr error) error {
	for i, item := range updates {
		if !validStages[i] {
			continue
		}
		if err := installGeoIPDatabase(staged[i], item.path, s.dataDir, item.name); err != nil {
			updateErr = errors.Join(updateErr, fmt.Errorf("install %s: %w", item.name, err))
			s.setUpdateFailed(item.name, true)
			continue
		}
		staged[i] = ""
		s.setDatabaseAvailable(item.name)
	}
	if err := s.openDatabases(); err != nil {
		updateErr = errors.Join(updateErr, err)
	}
	return cleanupGeoIPStages(staged, updateErr)
}

func cleanupGeoIPStages(staged []string, primary error) error {
	for _, path := range staged {
		if path == "" {
			continue
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			if primary == nil {
				primary = fmt.Errorf("remove staged GeoIP database %s: %w", path, err)
			} else {
				primary = fmt.Errorf("%w (remove staged GeoIP database %s: %v)", primary, path, err)
			}
		}
	}
	return primary
}

// LastUpdate returns the most recent successful per-database replacement time.
func (s *GeoIPService) LastUpdate() time.Time {
	var latest time.Time
	for _, name := range []string{"asn", "country", "city_ipv4", "city_ipv6"} {
		updated, err := lastUpdated(s.dataDir, name)
		if err == nil && updated.After(latest) {
			latest = updated
		}
	}
	return latest
}

// GetDatabaseInfo returns public metadata for the currently loaded databases.
func (s *GeoIPService) GetDatabaseInfo() (map[string]any, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	databases := make([]map[string]any, 0, 4)
	for _, item := range []struct {
		file   string
		reader *maxminddb.Reader
	}{
		{file: "origin-asn.mmdb", reader: s.asnDB},
		{file: "user-country.mmdb", reader: s.countryDB},
		{file: "dbip-city-ipv4.mmdb", reader: s.cityDB},
		{file: "dbip-city-ipv6.mmdb", reader: s.cityDBv6},
	} {
		if item.reader == nil {
			continue
		}
		info, err := os.Stat(filepath.Join(s.dataDir, item.file))
		if err != nil {
			return nil, fmt.Errorf("inspect GeoIP database %s: %w", item.file, err)
		}
		metadata := item.reader.Metadata
		databases = append(databases, map[string]any{
			"file":          item.file,
			"database_type": metadata.DatabaseType,
			"build_epoch":   metadata.BuildEpoch,
			"size":          info.Size(),
		})
	}
	return map[string]any{"databases": databases}, nil
}

// RegisterHealthChecks registers each fixed GeoIP database as an
// optional, public-safe cached health check per AI.md PART 13.
func (s *GeoIPService) RegisterHealthChecks(registry *health.Registry) {
	if registry == nil || s.appConfig == nil {
		return
	}
	for _, database := range geoIPHealthDatabases() {
		if err := s.registerDatabaseHealthCheck(registry, database); err != nil {
			log.Printf("geoip: register health check %s: %v", database.key, err)
		}
	}
}

func geoIPHealthDatabases() []healthDatabase {
	return []healthDatabase{
		{key: "geoip_asn", name: "asn", path: "origin-asn.mmdb", marker: "asn"},
		{key: "geoip_country", name: "country", path: "user-country.mmdb", marker: "country"},
		{key: "geoip_city_ipv4", name: "city_ipv4", path: "dbip-city-ipv4.mmdb", marker: "city_ipv4"},
		{key: "geoip_city_ipv6", name: "city_ipv6", path: "dbip-city-ipv6.mmdb", marker: "city_ipv6"},
	}
}

func (s *GeoIPService) registerDatabaseHealthCheck(registry *health.Registry, database healthDatabase) error {
	return registry.Register(database.key, false, func() string {
		return s.databaseHealthStatus(database)
	})
}

func (s *GeoIPService) databaseHealthStatus(database healthDatabase) string {
	s.mu.RLock()
	loaded := geoIPDatabaseLoaded(database.name, s.asnDB != nil, s.countryDB != nil, s.cityDB != nil, s.cityDBv6 != nil)
	updateFailed := s.updateFailed[database.marker]
	sourceGone := s.sourceGone[database.name]
	s.mu.RUnlock()
	if sourceGone || !loaded {
		return health.StatusDegraded
	}
	if _, err := os.Stat(filepath.Join(s.dataDir, database.path)); err != nil {
		return health.StatusDegraded
	}
	updated, timestampErr := lastUpdated(s.dataDir, database.marker)
	if updateFailed || timestampErr != nil || time.Since(updated) > 21*24*time.Hour {
		return health.StatusDegraded
	}
	return health.StatusOK
}

func geoIPDatabaseLoaded(name string, asnLoaded, countryLoaded, cityIPv4Loaded, cityIPv6Loaded bool) bool {
	switch name {
	case "asn":
		return asnLoaded
	case "country":
		return countryLoaded
	case "city":
		return cityIPv4Loaded && cityIPv6Loaded
	case "city_ipv4":
		return cityIPv4Loaded
	case "city_ipv6":
		return cityIPv6Loaded
	default:
		return false
	}
}

// IsEnabled reports the always-active GeoIP feature.
func (s *GeoIPService) IsEnabled() bool {
	return true
}

// Close closes all database readers and reports any close failures.
func (s *GeoIPService) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	var closeErr error
	if s.asnDB != nil {
		if err := s.asnDB.Close(); err != nil {
			closeErr = fmt.Errorf("close ASN database: %w", err)
		}
		s.asnDB = nil
	}
	if s.countryDB != nil {
		if err := s.countryDB.Close(); err != nil {
			closeErr = appendCloseError(closeErr, "country", err)
		}
		s.countryDB = nil
	}
	if s.cityDB != nil {
		if err := s.cityDB.Close(); err != nil {
			closeErr = appendCloseError(closeErr, "city", err)
		}
		s.cityDB = nil
	}
	if s.cityDBv6 != nil {
		if err := s.cityDBv6.Close(); err != nil {
			closeErr = appendCloseError(closeErr, "city IPv6", err)
		}
		s.cityDBv6 = nil
	}
	return closeErr
}

func appendCloseError(current error, name string, err error) error {
	if current == nil {
		return fmt.Errorf("close %s database: %w", name, err)
	}
	return fmt.Errorf("%w; close %s database: %v", current, name, err)
}
