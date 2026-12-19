// SPDX-License-Identifier: MIT
// AI.md PART 11: Security & Logging - IP/Domain Blocklist Service
package blocklist

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/service/health"
	"github.com/apimgr/vidveil/src/server/service/logging"
	"github.com/apimgr/vidveil/src/server/service/sourcehealth"
	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

const (
	maxBlocklistTransferred = 64 << 20
	maxBlocklistExpanded    = 256 << 20
)

var errBlocklistTooLarge = errors.New("blocklist exceeds size limit")

// BlocklistService manages IP and domain blocklists per PART 11
type BlocklistService struct {
	appConfig *config.AppConfig
	dataDir   string
	mu        sync.RWMutex
	// ipBlocks contains IP addresses to block
	ipBlocks map[string]bool
	// subnets contains CIDR blocks to check
	subnets []*net.IPNet
	// domains contains domains to block
	domains            map[string]bool
	loadedAt           map[string]time.Time
	sourceData         map[string]*parsedBlocklist
	updateFailed       map[string]bool
	lastError          map[string]string
	sourcesOverride    []config.BlocklistSource
	sourcesOverrideSet bool
	logger             *logging.AppLogger
}

// SetLogger attaches the application logger used for permanent source warnings.
func (s *BlocklistService) SetLogger(logger *logging.AppLogger) {
	s.logger = logger
}

// NewBlocklistService creates a new blocklist service
func NewBlocklistService(appConfig *config.AppConfig) *BlocklistService {
	dataDir := filepath.Join(config.SecurityDataDir(appConfig), "blocklists")

	return &BlocklistService{
		appConfig:  appConfig,
		dataDir:    dataDir,
		ipBlocks:   make(map[string]bool),
		subnets:    make([]*net.IPNet, 0),
		domains:    make(map[string]bool),
		loadedAt:   make(map[string]time.Time),
		sourceData: make(map[string]*parsedBlocklist),
		lastError:  make(map[string]string),
	}
}

// Initialize creates directory structure per PART 11
func (s *BlocklistService) Initialize() error {
	if err := os.MkdirAll(s.dataDir, 0755); err != nil {
		return fmt.Errorf("failed to create blocklist directory: %w", err)
	}
	if s.appConfig == nil || !s.appConfig.Server.Security.Blocklists.Enabled {
		return nil
	}
	for _, source := range s.sources() {
		if !source.Enabled {
			continue
		}
		filename := filepath.Join(s.dataDir, source.ID+".txt")
		if _, err := os.Stat(filename); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return fmt.Errorf("inspect blocklist source %q: %w", source.ID, err)
		}
		if err := s.loadBlocklistSource(filename, source); err != nil {
			return fmt.Errorf("load blocklist source %q: %w", source.ID, err)
		}
	}
	return nil
}

// ReloadConfig applies source edits, reloads cached files and replaces health
// checks after the file-backed configuration watcher accepts a new config.
func (s *BlocklistService) ReloadConfig(appConfig *config.AppConfig, registry *health.Registry) error {
	s.mu.RLock()
	candidate := NewBlocklistService(appConfig)
	candidate.dataDir = s.dataDir
	candidate.sourcesOverride = append([]config.BlocklistSource(nil), s.sourcesOverride...)
	candidate.sourcesOverrideSet = s.sourcesOverrideSet
	candidate.logger = s.logger
	s.mu.RUnlock()
	if err := candidate.Initialize(); err != nil {
		return err
	}
	s.mu.Lock()
	s.appConfig = appConfig
	s.ipBlocks = candidate.ipBlocks
	s.subnets = candidate.subnets
	s.domains = candidate.domains
	s.loadedAt = candidate.loadedAt
	s.sourceData = candidate.sourceData
	s.updateFailed = candidate.updateFailed
	s.lastError = candidate.lastError
	s.mu.Unlock()
	s.RegisterHealthChecks(registry)
	if registry != nil {
		registry.Refresh()
	}
	return nil
}

// RegisterHealthChecks registers one cached check for every enabled source.
func (s *BlocklistService) RegisterHealthChecks(registry *health.Registry) {
	if registry == nil {
		return
	}
	registry.RemovePrefix("blocklist_")
	if s.appConfig == nil || !s.appConfig.Server.Security.Blocklists.Enabled {
		return
	}
	sources := s.sources()
	keys := blocklistHealthKeys(sources)
	for index, source := range sources {
		if !source.Enabled {
			continue
		}
		key := keys[index]
		if key == "" {
			continue
		}
		name := source.ID
		_ = registry.Register(key, false, func() string {
			s.mu.RLock()
			lastUpdate := s.loadedAt[name]
			updateFailed := s.updateFailed[name]
			s.mu.RUnlock()
			if lastUpdate.IsZero() {
				return health.StatusDegraded
			}
			if updateFailed || time.Since(lastUpdate) > 72*time.Hour {
				return health.StatusDegraded
			}
			return health.StatusOK
		})
	}
}

func blocklistHealthKeys(sources []config.BlocklistSource) []string {
	keys := make([]string, len(sources))
	for index, source := range sources {
		if source.Enabled && source.ID != "" {
			keys[index] = "blocklist_" + source.ID
		}
	}
	return keys
}

// Update downloads and updates all enabled blocklists per PART 11
func (s *BlocklistService) Update(ctx context.Context) (retErr error) {
	return s.update(ctx, false)
}

// NeedsInitialUpdate reports whether an enabled source has no usable in-memory
// data and therefore needs its PART 11 first-run download.
func (s *BlocklistService) NeedsInitialUpdate() bool {
	if s == nil || s.appConfig == nil || !s.appConfig.Server.Security.Blocklists.Enabled {
		return false
	}
	sources := s.sources()
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, source := range sources {
		if !source.Enabled {
			continue
		}
		data := s.sourceData[source.ID]
		if data == nil || len(data.ipBlocks)+len(data.subnets)+len(data.domains) == 0 {
			return true
		}
	}
	return false
}

// UpdateForce bypasses the per-source hourly update interval only.
func (s *BlocklistService) UpdateForce(ctx context.Context) error {
	return s.update(ctx, true)
}

func (s *BlocklistService) update(ctx context.Context, force bool) error {
	// Check if blocklists are enabled in config
	if s.appConfig == nil || !s.appConfig.Server.Security.Blocklists.Enabled || (!s.appConfig.Server.Security.Blocklists.AutoUpdate && !force && !s.NeedsInitialUpdate()) {
		return nil
	}

	var failures []string
	for _, source := range s.sources() {
		if !source.Enabled {
			continue
		}
		if err := s.updateSource(ctx, source, force); err != nil {
			failures = append(failures, err.Error())
		}
	}

	if len(failures) > 0 {
		return fmt.Errorf("blocklist update errors: %s", strings.Join(failures, "; "))
	}

	return nil
}

func (s *BlocklistService) updateSource(ctx context.Context, source config.BlocklistSource, force bool) error {
	attemptPath := filepath.Join(s.dataDir, source.ID+".last_attempt")
	if !force && blocklistAttemptIsRecent(attemptPath) {
		return nil
	}
	if err := atomicBlocklistWrite(attemptPath, []byte(time.Now().UTC().Format(time.RFC3339)), 0600); err != nil {
		return fmt.Errorf("%s: record update attempt: %w", source.ID, err)
	}
	if err := s.downloadAndParse(ctx, source); err != nil {
		s.reportGoneSource(source, err)
		s.recordSourceUpdateFailure(source.ID, err)
		return fmt.Errorf("%s: %w", source.ID, err)
	}
	s.recordSourceUpdateSuccess(source.ID)
	return nil
}

func blocklistAttemptIsRecent(attemptPath string) bool {
	data, err := os.ReadFile(attemptPath)
	if err != nil {
		return false
	}
	attempted, err := time.Parse(time.RFC3339, strings.TrimSpace(string(data)))
	return err == nil && time.Since(attempted) < time.Hour
}

func (s *BlocklistService) reportGoneSource(source config.BlocklistSource, err error) {
	var statusErr *sourcehealth.HTTPStatusError
	if !errors.As(err, &statusErr) || (statusErr.StatusCode != http.StatusNotFound && statusErr.StatusCode != http.StatusGone) || s.logger == nil {
		return
	}
	sourcehealth.ReportGone(source.ID, source.URL, statusErr.StatusCode, time.Now(), s.logger.Warn)
}

func (s *BlocklistService) recordSourceUpdateFailure(sourceID string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.updateFailed == nil {
		s.updateFailed = make(map[string]bool)
	}
	if s.lastError == nil {
		s.lastError = make(map[string]string)
	}
	s.updateFailed[sourceID] = true
	if errors.Is(err, errBlocklistTooLarge) {
		s.lastError[sourceID] = "too_large"
		return
	}
	s.lastError[sourceID] = "update_failed"
}

func (s *BlocklistService) recordSourceUpdateSuccess(sourceID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.updateFailed == nil {
		s.updateFailed = make(map[string]bool)
	}
	s.updateFailed[sourceID] = false
	delete(s.lastError, sourceID)
}

func (s *BlocklistService) sources() []config.BlocklistSource {
	if s.sourcesOverrideSet {
		return append([]config.BlocklistSource(nil), s.sourcesOverride...)
	}
	if s.appConfig == nil {
		return nil
	}
	sources := []config.BlocklistSource{{ID: "firehol_level1", Type: "ip", URL: "https://raw.githubusercontent.com/firehol/blocklist-ipsets/master/firehol_level1.netset", Format: "plain", Enabled: true}}
	return append(sources, s.appConfig.Server.Security.Blocklists.ExtraSources...)
}

// downloadAndParse downloads and parses a blocklist source
func (s *BlocklistService) downloadAndParse(ctx context.Context, source config.BlocklistSource) error {
	data, err := downloadBlocklistData(ctx, source.URL)
	if err != nil {
		return err
	}
	parsed := newParsedBlocklist()
	valid, skipped, err := parsed.parse(data, source, s.trustedProxyPrefixes())
	if err != nil {
		return err
	}
	if valid == 0 {
		return fmt.Errorf("blocklist contains no valid %s entries (skipped %d)", source.Type, skipped)
	}
	return s.installDownloadedBlocklist(source, parsed, data, time.Now().UTC())
}

func downloadBlocklistData(ctx context.Context, sourceURL string) ([]byte, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableCompression = true
	client := &http.Client{Timeout: 30 * time.Second, Transport: transport}

	req, err := http.NewRequestWithContext(ctx, "GET", sourceURL, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Accept-Encoding", "gzip")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to download: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, &sourcehealth.HTTPStatusError{StatusCode: resp.StatusCode}
	}

	data, err := readBlocklistResponse(resp, maxBlocklistTransferred, maxBlocklistExpanded)
	if err != nil {
		return nil, fmt.Errorf("read blocklist response: %w", err)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("blocklist response is empty")
	}
	return data, nil
}

func (s *BlocklistService) installDownloadedBlocklist(source config.BlocklistSource, parsed *parsedBlocklist, data []byte, updated time.Time) error {
	filename := filepath.Join(s.dataDir, source.ID+".txt")
	markerPath := filepath.Join(s.dataDir, source.ID+".last_updated")
	if err := installBlocklistFiles(filename, markerPath, data, []byte(updated.Format(time.RFC3339)), atomicBlocklistWrite); err != nil {
		return err
	}
	s.replaceSourceData(source, parsed)
	s.mu.Lock()
	if s.loadedAt == nil {
		s.loadedAt = make(map[string]time.Time)
	}
	s.loadedAt[source.ID] = updated
	s.mu.Unlock()
	return nil
}

func readBlocklistResponse(resp *http.Response, maxTransferred, maxExpanded int64) ([]byte, error) {
	transferred := &countingReader{reader: io.LimitReader(resp.Body, maxTransferred+1)}
	var expanded io.Reader = transferred
	var gzipReader *gzip.Reader
	encoding := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding")))
	if encoding == "gzip" {
		var err error
		gzipReader, err = gzip.NewReader(transferred)
		if err != nil {
			if transferred.count > maxTransferred {
				return nil, errBlocklistTooLarge
			}
			return nil, fmt.Errorf("open gzip blocklist: %w", err)
		}
		defer func() { _ = gzipReader.Close() }()
		expanded = gzipReader
	} else if encoding != "" && encoding != "identity" {
		return nil, fmt.Errorf("unsupported blocklist content encoding %q", encoding)
	}
	data, err := io.ReadAll(io.LimitReader(expanded, maxExpanded+1))
	if transferred.count > maxTransferred || int64(len(data)) > maxExpanded {
		return nil, errBlocklistTooLarge
	}
	if err != nil {
		return nil, fmt.Errorf("read blocklist: %w", err)
	}
	return data, nil
}

type countingReader struct {
	reader io.Reader
	count  int64
}

func (r *countingReader) Read(buffer []byte) (int, error) {
	n, err := r.reader.Read(buffer)
	r.count += int64(n)
	return n, err
}

// loadBlocklist loads a blocklist file into memory
func (s *BlocklistService) loadBlocklist(filename, blockType string) error {
	return s.loadBlocklistSource(filename, config.BlocklistSource{ID: strings.TrimSuffix(filepath.Base(filename), filepath.Ext(filename)), Type: blockType, Format: "auto"})
}

func (s *BlocklistService) loadBlocklistSource(filename string, source config.BlocklistSource) error {
	file, err := os.Open(filename)
	if err != nil {
		return fmt.Errorf("failed to open blocklist: %w", err)
	}
	defer func() { _ = file.Close() }()

	data, err := io.ReadAll(io.LimitReader(file, maxBlocklistExpanded+1))
	if err != nil {
		return fmt.Errorf("read blocklist: %w", err)
	}
	if int64(len(data)) > maxBlocklistExpanded {
		return errBlocklistTooLarge
	}
	parsed := newParsedBlocklist()
	valid, _, err := parsed.parse(data, source, s.trustedProxyPrefixes())
	if err != nil {
		return err
	}
	if valid == 0 {
		return fmt.Errorf("blocklist contains no valid %s entries", source.Type)
	}
	s.replaceSourceData(source, parsed)
	markerPath := filepath.Join(s.dataDir, source.ID+".last_updated")
	marker, markerErr := os.ReadFile(markerPath)
	loadedAt, parseErr := time.Parse(time.RFC3339, strings.TrimSpace(string(marker)))
	if markerErr != nil || parseErr != nil {
		loadedAt = time.Time{}
	}
	s.mu.Lock()
	if s.loadedAt == nil {
		s.loadedAt = make(map[string]time.Time)
	}
	s.loadedAt[source.ID] = loadedAt
	s.mu.Unlock()
	return nil
}

type parsedBlocklist struct {
	ipBlocks map[string]bool
	subnets  []*net.IPNet
	domains  map[string]bool
}

func newParsedBlocklist() *parsedBlocklist {
	return &parsedBlocklist{ipBlocks: make(map[string]bool), subnets: make([]*net.IPNet, 0), domains: make(map[string]bool)}
}

func (p *parsedBlocklist) parse(data []byte, source config.BlocklistSource, trusted []netip.Prefix) (valid, skipped int, retErr error) {
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	scanner.Buffer(make([]byte, 4096), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		fields := strings.Fields(line)
		if source.Format == "hosts" || (source.Format == "auto" && len(fields) > 1 && net.ParseIP(fields[0]) != nil) {
			if source.Type != "ip" || len(fields) == 0 {
				skipped++
				continue
			}
			if p.addIP(strings.TrimSuffix(fields[0], ";"), trusted) {
				valid++
			} else {
				skipped++
			}
			continue
		}
		entry := line
		if index := strings.IndexAny(entry, " \t;"); index >= 0 {
			entry = entry[:index]
		}
		switch source.Type {
		case "ip":
			if p.addIP(entry, trusted) {
				valid++
			} else {
				skipped++
			}
		case "domain":
			if p.addDomain(entry) {
				valid++
			} else {
				skipped++
			}
		default:
			skipped++
		}
	}
	if err := scanner.Err(); err != nil {
		return 0, skipped, fmt.Errorf("scan blocklist: %w", err)
	}
	return valid, skipped, nil
}

func (p *parsedBlocklist) addIP(value string, trusted []netip.Prefix) bool {
	if strings.Contains(value, "/") {
		prefix, err := netip.ParsePrefix(value)
		if err != nil || !safeBlocklistPrefix(prefix, trusted) {
			return false
		}
		_, network, err := net.ParseCIDR(prefix.String())
		if err != nil {
			return false
		}
		p.subnets = append(p.subnets, network)
		return true
	}
	ip, err := netip.ParseAddr(value)
	if err != nil || unsafeBlocklistIP(ip) {
		return false
	}
	parsed := net.ParseIP(ip.String())
	p.ipBlocks[parsed.String()] = true
	return true
}

func safeBlocklistPrefix(prefix netip.Prefix, trusted []netip.Prefix) bool {
	if !prefix.IsValid() {
		return false
	}
	for _, raw := range []string{"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.168.0.0/16", "::1/128", "fc00::/7", "fe80::/10"} {
		protected := netip.MustParsePrefix(raw)
		if prefix.Addr().Is4() == protected.Addr().Is4() && (prefix.Contains(protected.Addr()) || protected.Contains(prefix.Addr())) {
			return false
		}
	}
	for _, protected := range trusted {
		if prefix.Addr().Is4() == protected.Addr().Is4() && (prefix.Contains(protected.Addr()) || protected.Contains(prefix.Addr())) {
			return false
		}
	}
	return true
}

func (s *BlocklistService) trustedProxyPrefixes() []netip.Prefix {
	if s.appConfig == nil {
		return nil
	}
	var prefixes []netip.Prefix
	for _, value := range s.appConfig.Server.TrustedProxies.Additional {
		if prefix, err := netip.ParsePrefix(value); err == nil {
			prefixes = append(prefixes, prefix.Masked())
		} else if address, err := netip.ParseAddr(value); err == nil {
			prefixes = append(prefixes, netip.PrefixFrom(address, address.BitLen()))
		}
	}
	return prefixes
}

func unsafeBlocklistIP(ip netip.Addr) bool {
	if !ip.IsValid() || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
		return true
	}
	if ip.Is4() && netip.MustParsePrefix("100.64.0.0/10").Contains(ip) {
		return true
	}
	return false
}

func (p *parsedBlocklist) addDomain(value string) bool {
	value = strings.TrimSuffix(strings.TrimSpace(strings.ToLower(value)), ".")
	wildcard := strings.HasPrefix(value, "*.")
	if wildcard {
		value = strings.TrimPrefix(value, "*.")
	}
	if strings.ContainsAny(value, "/:@[]") {
		return false
	}
	ascii, err := idna.Lookup.ToASCII(value)
	if err != nil || ascii == "" {
		return false
	}
	if wildcard {
		if !strings.Contains(ascii, ".") || isPublicSuffix(ascii) {
			return false
		}
		ascii = "*." + ascii
	}
	if !validBlocklistHostname(strings.TrimPrefix(ascii, "*.")) {
		return false
	}
	p.domains[ascii] = true
	return true
}

func isPublicSuffix(domain string) bool {
	suffix, _ := publicsuffix.PublicSuffix(domain)
	return suffix == domain
}

func validBlocklistHostname(value string) bool {
	if len(value) > 253 {
		return false
	}
	for _, label := range strings.Split(value, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			switch {
			case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			default:
				return false
			}
		}
	}
	return true
}

func (s *BlocklistService) replaceSourceData(source config.BlocklistSource, parsed *parsedBlocklist) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sourceData == nil {
		s.sourceData = make(map[string]*parsedBlocklist)
	}
	s.sourceData[source.ID] = parsed
	s.ipBlocks = make(map[string]bool)
	s.subnets = nil
	s.domains = make(map[string]bool)
	for _, sourceData := range s.sourceData {
		for ip := range sourceData.ipBlocks {
			s.ipBlocks[ip] = true
		}
		s.subnets = append(s.subnets, sourceData.subnets...)
		for domain := range sourceData.domains {
			s.domains[domain] = true
		}
	}
}

func atomicBlocklistWrite(path string, data []byte, mode os.FileMode) (retErr error) {
	file, err := os.CreateTemp(filepath.Dir(path), ".blocklist-*.tmp")
	if err != nil {
		return fmt.Errorf("create blocklist temporary file: %w", err)
	}
	tmp := file.Name()
	defer func() {
		if err := os.Remove(tmp); err != nil && !os.IsNotExist(err) {
			retErr = errors.Join(retErr, fmt.Errorf("remove blocklist temporary file: %w", err))
		}
	}()
	if err := file.Chmod(mode); err != nil {
		return errors.Join(fmt.Errorf("set blocklist file mode: %w", err), file.Close())
	}
	if _, err := file.Write(data); err != nil {
		return errors.Join(fmt.Errorf("write blocklist file: %w", err), file.Close())
	}
	if err := file.Sync(); err != nil {
		return errors.Join(fmt.Errorf("sync blocklist file: %w", err), file.Close())
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close blocklist file: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("replace blocklist file: %w", err)
	}
	return nil
}

type blocklistFileSnapshot struct {
	data   []byte
	mode   os.FileMode
	exists bool
}

func snapshotBlocklistFile(path string) (blocklistFileSnapshot, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return blocklistFileSnapshot{}, nil
	}
	if err != nil {
		return blocklistFileSnapshot{}, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return blocklistFileSnapshot{}, fmt.Errorf("blocklist snapshot path is not a regular file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return blocklistFileSnapshot{}, err
	}
	return blocklistFileSnapshot{data: data, mode: info.Mode().Perm(), exists: true}, nil
}

func restoreBlocklistFile(path string, snapshot blocklistFileSnapshot, write func(string, []byte, os.FileMode) error) error {
	if snapshot.exists {
		if err := write(path, snapshot.data, snapshot.mode); err != nil {
			return fmt.Errorf("restore blocklist file %q: %w", filepath.Base(path), err)
		}
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove uncommitted blocklist file %q: %w", filepath.Base(path), err)
	}
	return nil
}

func installBlocklistFiles(dataPath, markerPath string, data, marker []byte, write func(string, []byte, os.FileMode) error) error {
	previousData, err := snapshotBlocklistFile(dataPath)
	if err != nil {
		return fmt.Errorf("snapshot previous blocklist: %w", err)
	}
	previousMarker, err := snapshotBlocklistFile(markerPath)
	if err != nil {
		return fmt.Errorf("snapshot previous blocklist marker: %w", err)
	}
	if err := write(dataPath, data, 0644); err != nil {
		return err
	}
	if err := write(markerPath, marker, 0644); err != nil {
		return errors.Join(
			fmt.Errorf("write blocklist freshness marker: %w", err),
			restoreBlocklistFile(dataPath, previousData, write),
			restoreBlocklistFile(markerPath, previousMarker, write),
		)
	}
	return nil
}

// parseIPLine parses an IP address or CIDR block
func (s *BlocklistService) parseIPLine(line string) {
	parsed := newParsedBlocklist()
	if index := strings.IndexAny(line, " \t;"); index >= 0 {
		line = line[:index]
	}
	if parsed.addIP(strings.TrimSpace(line), s.trustedProxyPrefixes()) {
		s.ipBlocks = s.ipBlocksOrNew()
		for ip := range parsed.ipBlocks {
			s.ipBlocks[ip] = true
		}
		s.subnets = append(s.subnets, parsed.subnets...)
	}
}

// parseDomainLine parses a domain name
func (s *BlocklistService) parseDomainLine(line string) {
	parsed := newParsedBlocklist()
	if index := strings.IndexAny(line, " \t;"); index >= 0 {
		line = line[:index]
	}
	if parsed.addDomain(strings.TrimSpace(line)) {
		s.domains = s.domainsOrNew()
		for domain := range parsed.domains {
			s.domains[domain] = true
		}
	}
}

func (s *BlocklistService) ipBlocksOrNew() map[string]bool {
	if s.ipBlocks == nil {
		s.ipBlocks = make(map[string]bool)
	}
	return s.ipBlocks
}

func (s *BlocklistService) domainsOrNew() map[string]bool {
	if s.domains == nil {
		s.domains = make(map[string]bool)
	}
	return s.domains
}

// IsBlocked checks if an IP address or domain is blocked
func (s *BlocklistService) IsBlocked(ipOrDomain string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()

	// Check if it's an IP address
	if ip := net.ParseIP(ipOrDomain); ip != nil {
		// Check exact IP match
		if s.ipBlocks[ipOrDomain] {
			return true
		}

		// Check CIDR blocks
		for _, subnet := range s.subnets {
			if subnet.Contains(ip) {
				return true
			}
		}
		return false
	}

	// Check domain (case-insensitive)
	domain := normalizeBlocklistDomain(ipOrDomain)
	if domain == "" {
		return false
	}
	if s.domains[domain] {
		return true
	}
	for blocked := range s.domains {
		if strings.HasPrefix(blocked, "*.") && strings.HasSuffix(domain, "."+strings.TrimPrefix(blocked, "*.")) && domain != strings.TrimPrefix(blocked, "*.") {
			return true
		}
	}

	return false
}

// IsRequestBlocked checks the client supplied domain targets defined by PART 11.
func (s *BlocklistService) IsRequestBlocked(r *http.Request) bool {
	if r == nil {
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		origin = r.Header.Get("Referer")
	}
	if host := requestTargetHost(origin); host != "" && s.IsBlocked(host) {
		return true
	}
	for _, raw := range r.URL.Query() {
		for _, value := range raw {
			if requestValueBlocked(value, s.IsBlocked) {
				return true
			}
		}
	}
	if r.Body == nil || r.ContentLength == 0 {
		return false
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, (1<<20)+1))
	if err != nil {
		return false
	}
	r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(body), r.Body))
	if len(body) > 1<<20 {
		return false
	}
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	switch mediaType {
	case "application/json":
		var payload interface{}
		if json.Unmarshal(body, &payload) == nil {
			return requestJSONBlocked(payload, s.IsBlocked)
		}
	case "application/x-www-form-urlencoded", "multipart/form-data":
		values, parseErr := url.ParseQuery(string(body))
		if parseErr == nil {
			for _, fields := range values {
				for _, value := range fields {
					if requestValueBlocked(value, s.IsBlocked) {
						return true
					}
				}
			}
		}
	}
	return false
}

func requestJSONBlocked(value interface{}, blocked func(string) bool) bool {
	switch item := value.(type) {
	case string:
		return requestValueBlocked(item, blocked)
	case []interface{}:
		for _, child := range item {
			if requestJSONBlocked(child, blocked) {
				return true
			}
		}
	case map[string]interface{}:
		for _, child := range item {
			if requestJSONBlocked(child, blocked) {
				return true
			}
		}
	}
	return false
}

func requestValueBlocked(value string, blocked func(string) bool) bool {
	value = strings.TrimSpace(value)
	if parsed, err := url.Parse(value); err == nil && parsed.Host != "" {
		if blocked(parsed.Hostname()) {
			return true
		}
	}
	if at := strings.LastIndexByte(value, '@'); at >= 0 && at+1 < len(value) {
		if blocked(strings.TrimSuffix(value[at+1:], ".")) {
			return true
		}
	}
	return false
}

func requestTargetHost(value string) string {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Host == "" {
		return ""
	}
	return parsed.Hostname()
}

func normalizeBlocklistDomain(value string) string {
	value = strings.TrimSpace(value)
	if parsed, err := url.Parse(value); err == nil && parsed.Host != "" {
		value = parsed.Hostname()
	}
	if host, _, err := net.SplitHostPort(value); err == nil {
		value = host
	}
	value = strings.TrimSuffix(strings.ToLower(value), ".")
	if net.ParseIP(value) != nil {
		return ""
	}
	ascii, err := idna.Lookup.ToASCII(value)
	if err != nil {
		return ""
	}
	return ascii
}

// GetStats returns blocklist statistics
func (s *BlocklistService) GetStats() map[string]interface{} {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return map[string]interface{}{
		"ip_count":     len(s.ipBlocks),
		"subnet_count": len(s.subnets),
		"domain_count": len(s.domains),
		"data_dir":     s.dataDir,
	}
}

// GetCacheSummary returns only per-source rule counts and freshness metadata.
func (s *BlocklistService) GetCacheSummary() map[string]any {
	sources := s.sources()
	s.mu.RLock()
	defer s.mu.RUnlock()
	items := make([]map[string]any, 0, len(sources))
	totalRules := 0
	for _, source := range sources {
		if !source.Enabled {
			continue
		}
		data := s.sourceData[source.ID]
		ruleCount := 0
		if data != nil {
			ruleCount = len(data.ipBlocks) + len(data.subnets) + len(data.domains)
		}
		totalRules += ruleCount
		updatedAt := ""
		if updated := s.loadedAt[source.ID]; !updated.IsZero() {
			updatedAt = updated.UTC().Format(time.RFC3339)
		}
		items = append(items, map[string]any{
			"id":         source.ID,
			"rule_count": ruleCount,
			"updated_at": updatedAt,
		})
		if lastError := s.lastError[source.ID]; lastError != "" {
			items[len(items)-1]["last_error"] = lastError
		}
	}
	return map[string]any{"sources": items, "total_rules": totalRules}
}

// LastUpdate returns the last update timestamp
func (s *BlocklistService) LastUpdate() time.Time {
	var latest time.Time
	for _, source := range s.sources() {
		data, err := os.ReadFile(filepath.Join(s.dataDir, source.ID+".last_updated"))
		if err != nil {
			continue
		}
		stamp, err := time.Parse(time.RFC3339, strings.TrimSpace(string(data)))
		if err == nil && stamp.After(latest) {
			latest = stamp
		}
	}
	return latest
}
