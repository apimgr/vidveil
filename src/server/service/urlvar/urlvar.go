// SPDX-License-Identifier: MIT
// AI.md PART 8/12: URL Variables & Reverse Proxy Headers
// X-Forwarded-* headers are only trusted when the immediate peer IP is in the
// trusted set (loopback, RFC1918, fc00::/7, link-local, and additional CIDRs).
// Tor requests (Host, or trusted forwarded Host, matches tor.onion_address)
// bypass the gate at priority 0.
package urlvar

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/paths"
)

// URLVarsConfig holds URL detection configuration per AI.md
type URLVarsConfig struct {
	Learning     bool          `yaml:"learning" json:"learning"`
	MinSamples   int           `yaml:"min_samples" json:"min_samples"`
	SampleWindow time.Duration `yaml:"sample_window" json:"sample_window"`
	LogChanges   bool          `yaml:"log_changes" json:"log_changes"`
	LiveReload   bool          `yaml:"live_reload" json:"live_reload"`
}

// DefaultURLVarsConfig returns sane defaults per AI.md
func DefaultURLVarsConfig() URLVarsConfig {
	return URLVarsConfig{
		Learning:     true,
		MinSamples:   3,
		SampleWindow: 5 * time.Minute,
		LogChanges:   true,
		LiveReload:   true,
	}
}

// domainObservation tracks domain observations for learning
type domainObservation struct {
	domain    string
	count     int
	firstSeen time.Time
	lastSeen  time.Time
}

var cachedPublicIP atomic.Value
var cachedPublicIPv4 atomic.Value
var externalPublicIPv4Lookup = lookupExternalPublicIPv4
var externalPublicIPv6Lookup = lookupExternalPublicIPv6

// URLResolver handles URL variable resolution per AI.md PART 8/12
type URLResolver struct {
	mu           sync.RWMutex
	config       URLVarsConfig
	observations map[string]*domainObservation
	baseDomain   string
	wildcard     string
	logger       func(format string, args ...interface{})
	// appCfg provides trusted_proxies.additional and tor.onion_address
	appCfg *config.AppConfig
}

// NewURLResolver creates a new URL resolver
func NewURLResolver(cfg URLVarsConfig) *URLResolver {
	return &URLResolver{
		config:       cfg,
		observations: make(map[string]*domainObservation),
	}
}

// SetAppConfig updates the app config reference used for trusted proxy and Tor detection.
// Must be called before the resolver handles requests. Safe to call concurrently.
func (r *URLResolver) SetAppConfig(cfg *config.AppConfig) {
	r.mu.Lock()
	r.appCfg = cfg
	r.mu.Unlock()
}

// isTorRequest returns true when the request Host, after trusted proxy host
// resolution, matches tor.onion_address per AI.md PART 12.
func (r *URLResolver) isTorRequest(req *http.Request) bool {
	if req == nil {
		return false
	}
	r.mu.RLock()
	cfg := r.appCfg
	r.mu.RUnlock()
	if cfg == nil || cfg.Server.Tor.OnionAddress == "" {
		return false
	}
	return matchesOnionAddress(r.RequestHost(req), cfg.Server.Tor.OnionAddress)
}

// isI2PRequest recognizes only the app-managed destination when I2P is active.
func (r *URLResolver) isI2PRequest(req *http.Request) bool {
	if req == nil {
		return false
	}
	r.mu.RLock()
	cfg := r.appCfg
	r.mu.RUnlock()
	if cfg == nil || !cfg.Server.I2P.Enabled || cfg.Server.I2P.Address == "" {
		return false
	}
	return matchesOnionAddress(req.Host, cfg.Server.I2P.Address)
}

func matchesOnionAddress(host, onionAddress string) bool {
	if strings.TrimSpace(onionAddress) == "" {
		return false
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.EqualFold(strings.Trim(host, "[]"), strings.TrimSpace(onionAddress))
}

// isTrustedProxy returns true when the request's immediate peer IP is in the trusted set
// per AI.md PART 12: loopback, RFC1918, fc00::/7, link-local, and additional CIDRs.
func (r *URLResolver) isTrustedProxy(remoteAddr string) bool {
	host := remoteAddr
	if h, _, err := net.SplitHostPort(remoteAddr); err == nil {
		host = h
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	// Always trusted: loopback (127.0.0.0/8, ::1)
	if ip.IsLoopback() {
		return true
	}
	// Always trusted: link-local (169.254.0.0/16, fe80::/10)
	if ip.IsLinkLocalUnicast() {
		return true
	}
	// Always trusted: private ranges (RFC1918 + fc00::/7)
	if ip.IsPrivate() {
		return true
	}
	// Check additional CIDRs from config
	r.mu.RLock()
	cfg := r.appCfg
	r.mu.RUnlock()
	if cfg != nil {
		// Same /24 as the configured listen address (containerized reverse-proxy
		// sidecar pattern) per AI.md PART 12 trusted-proxy table.
		if sameSubnetAsListen(ip, cfg.Server.Address) {
			return true
		}
		for _, cidr := range cfg.Server.TrustedProxies.Additional {
			if cidrContains(cidr, ip) {
				return true
			}
		}
	}
	return false
}

// IsTrustedProxy reports whether the request's immediate peer is trusted to
// supply forwarding headers under the configured proxy policy.
func (r *URLResolver) IsTrustedProxy(req *http.Request) bool {
	return req != nil && r.isTrustedProxy(req.RemoteAddr)
}

// RequestHost returns the request host after applying only trusted forwarded
// host headers. It preserves any port so same-origin comparisons remain exact.
func (r *URLResolver) RequestHost(req *http.Request) string {
	if req == nil {
		return ""
	}
	if r.isTrustedProxy(req.RemoteAddr) {
		for _, header := range []string{"X-Forwarded-Host", "X-Real-Host", "X-Original-Host"} {
			if host := strings.TrimSpace(req.Header.Get(header)); host != "" {
				return host
			}
		}
	}
	return req.Host
}

// RequestHost returns the request host after trusted proxy resolution.
func RequestHost(req *http.Request) string {
	return GlobalResolver().RequestHost(req)
}

// sameSubnetAsListen reports whether an IPv4 peer shares the /24 network of the
// configured IPv4 listen address, per AI.md PART 12.
// An unset or unparseable listen address trusts nothing extra.
func sameSubnetAsListen(ip net.IP, listenAddr string) bool {
	// Configured IPv6 addresses may be written in bracketed form ("[::1]"),
	// which ParseIP rejects, so strip the brackets before parsing.
	listenIP := net.ParseIP(strings.Trim(strings.TrimSpace(listenAddr), "[]"))
	if listenIP == nil {
		return false
	}
	// A wildcard bind ("[::]" / "0.0.0.0", the default) names no single host, so
	// deriving a /24 from it would trust an arbitrary subnet. Trust nothing extra.
	if listenIP.IsUnspecified() {
		return false
	}
	// The listen-address convenience rule is specified only for IPv4. IPv6
	// peers can still be trusted through the explicit ranges or additional list.
	if listenIP.To4() == nil || ip.To4() == nil {
		return false
	}
	mask := net.CIDRMask(24, 32)
	return listenIP.Mask(mask).Equal(ip.Mask(mask))
}

// cidrContains returns true when ip falls within the given CIDR or equals the given IP.
func cidrContains(cidr string, ip net.IP) bool {
	if !strings.Contains(cidr, "/") {
		peer := net.ParseIP(cidr)
		return peer != nil && peer.Equal(ip)
	}
	_, network, err := net.ParseCIDR(cidr)
	if err != nil {
		return false
	}
	return network.Contains(ip)
}

// SetLogger sets the logger function
func (r *URLResolver) SetLogger(logger func(format string, args ...interface{})) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.logger = logger
}

// log logs a message if logger is set and LogChanges is enabled
func (r *URLResolver) log(format string, args ...interface{}) {
	if r.logger != nil && r.config.LogChanges {
		r.logger(format, args...)
	}
}

// GetURLVars returns resolved URL variables from request per AI.md
// Checks reverse proxy headers first, triggers live reload on detection
// Port is empty string for 80/443 (always stripped)
func (r *URLResolver) GetURLVars(req *http.Request) (proto, fqdn, port string) {
	proto = r.resolveProto(req)
	fqdn = r.resolveFQDN(req)
	port = r.resolvePort(req, proto)

	// Record observation for learning
	if r.config.Learning && fqdn != "" {
		r.recordObservation(fqdn)
	}

	return
}

// resolvePathPrefix resolves the base URL path prefix per AI.md PART 12 priority order.
// Priority 1: X-Forwarded-Prefix (from trusted proxy)
// Priority 2: X-Forwarded-Path (alternative, from trusted proxy)
// Priority 3: X-Script-Name (WSGI-style, from trusted proxy)
// Priority 4: server.baseurl config / BASEURL env var / --baseurl CLI flag
// Priority 5: "/"
func (r *URLResolver) resolvePathPrefix(req *http.Request) string {
	// Reverse proxy headers only trusted from known-good peers
	if !r.isTorRequest(req) && !r.isI2PRequest(req) && r.isTrustedProxy(req.RemoteAddr) {
		if prefix := req.Header.Get("X-Forwarded-Prefix"); prefix != "" {
			return normalizePathPrefix(prefix)
		}
		if prefix := req.Header.Get("X-Forwarded-Path"); prefix != "" {
			return normalizePathPrefix(prefix)
		}
		if prefix := req.Header.Get("X-Script-Name"); prefix != "" {
			return normalizePathPrefix(prefix)
		}
	}

	// Config value (populated from server.baseurl YAML or --baseurl CLI flag via BASEURL env)
	r.mu.RLock()
	cfg := r.appCfg
	r.mu.RUnlock()
	if cfg != nil && cfg.Server.BaseURL != "" && cfg.Server.BaseURL != "/" {
		return normalizePathPrefix(cfg.Server.BaseURL)
	}

	// BASEURL env var (set by main.go from --baseurl or env)
	if baseurl := os.Getenv("BASEURL"); baseurl != "" && baseurl != "/" {
		return normalizePathPrefix(baseurl)
	}

	return "/"
}

// normalizePathPrefix ensures the prefix starts with "/" and has no trailing slash.
// "/" is returned as-is. Empty string becomes "/".
func normalizePathPrefix(s string) string {
	s = strings.TrimRight(s, "/")
	if s == "" {
		return "/"
	}
	if !strings.HasPrefix(s, "/") {
		s = "/" + s
	}
	return s
}

// GetPathPrefix returns the resolved path prefix for the given request.
func (r *URLResolver) GetPathPrefix(req *http.Request) string {
	return r.resolvePathPrefix(req)
}

// IsOverlayRequest reports whether a request targets this app's Tor or I2P identity.
func (r *URLResolver) IsOverlayRequest(req *http.Request) bool {
	return r.isTorRequest(req) || r.isI2PRequest(req)
}

// resolveProto resolves protocol per AI.md PART 12 priority order.
// X-Forwarded-* headers are only honored from trusted proxy peers.
// Tor requests always return "http" — TLS terminates in the Tor layer.
func (r *URLResolver) resolveProto(req *http.Request) string {
	// Overlay exceptions — always http, no proxy header inspection.
	if r.isTorRequest(req) || r.isI2PRequest(req) {
		return "http"
	}

	// Proxy headers only trusted from known-good peers
	if r.isTrustedProxy(req.RemoteAddr) {
		// Priority 1: X-Forwarded-Proto
		if proto := req.Header.Get("X-Forwarded-Proto"); proto != "" {
			return strings.ToLower(proto)
		}

		// Priority 2: X-Forwarded-Ssl
		if ssl := req.Header.Get("X-Forwarded-Ssl"); strings.EqualFold(ssl, "on") {
			return "https"
		}

		// Priority 3: X-Url-Scheme
		if scheme := req.Header.Get("X-Url-Scheme"); scheme != "" {
			return strings.ToLower(scheme)
		}
	}

	// Priority 4: TLS on connection
	if req.TLS != nil {
		return "https"
	}

	// Priority 5: Default
	return "http"
}

// resolveFQDN resolves FQDN per AI.md PART 12 priority order.
// Priority 0 (Tor) is evaluated before any proxy headers — no IP check required.
// Reverse proxy headers (priority 1) are only honored from trusted peers.
func (r *URLResolver) resolveFQDN(req *http.Request) string {
	// Priority 0: Tor request detection — always trusted, bypasses proxy gate
	isTor := r.isTorRequest(req)
	isI2P := !isTor && r.isI2PRequest(req)
	if isTor || isI2P {
		r.mu.RLock()
		fqdn := r.appCfg.Server.Tor.OnionAddress
		if isI2P {
			fqdn = r.appCfg.Server.I2P.Address
		}
		r.mu.RUnlock()
		return fqdn
	}

	// Priority 1: Reverse Proxy Headers — only from trusted peers
	if r.isTrustedProxy(req.RemoteAddr) {
		if host := req.Header.Get("X-Forwarded-Host"); host != "" {
			if h, ok := r.validDisplayHost(host); ok {
				return h
			}
		}
		if host := req.Header.Get("X-Real-Host"); host != "" {
			if h, ok := r.validDisplayHost(host); ok {
				return h
			}
		}
		if host := req.Header.Get("X-Original-Host"); host != "" {
			if h, ok := r.validDisplayHost(host); ok {
				return h
			}
		}
	}

	// The request Host is usable only when it is valid and, when DOMAIN pins
	// the deployment, belongs to that allowlist or its inferred wildcard.
	if req.Host != "" {
		if host, ok := r.validDisplayHost(req.Host); ok && r.requestHostAllowed(host) {
			return host
		}
	}

	// Priority 2: DOMAIN env var (first in comma-separated list)
	if domain := os.Getenv("DOMAIN"); domain != "" {
		parts := strings.Split(domain, ",")
		for _, part := range parts {
			candidate := strings.TrimSpace(part)
			if candidate != "" && r.validConfiguredHost(candidate) {
				return candidate
			}
		}
	}

	// Priority 3: os.Hostname()
	if hostname, err := os.Hostname(); err == nil && hostname != "" {
		if candidate, ok := r.validDisplayHost(hostname); ok {
			return candidate
		}
	}

	// Priority 4: $HOSTNAME env var
	if hostname := os.Getenv("HOSTNAME"); hostname != "" {
		if candidate, ok := r.validDisplayHost(hostname); ok {
			return candidate
		}
	}

	// Priority 5 & 6: Public IP detection
	if publicIP := getPublicIP(); publicIP != "" {
		return publicIP
	}

	// Priority 7: unresolved. Never manufacture a localhost URL.
	return ""
}

func (r *URLResolver) validDisplayHost(authority string) (string, bool) {
	host := strings.TrimSpace(authority)
	if host == "" || strings.Contains(host, ",") {
		return "", false
	}
	if parsedHost, _, err := net.SplitHostPort(host); err == nil {
		host = parsedHost
	} else if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	}
	r.mu.RLock()
	mode := ""
	if r.appCfg != nil {
		mode = r.appCfg.Server.Mode
	}
	r.mu.RUnlock()
	devMode := strings.EqualFold(mode, "development") || strings.EqualFold(mode, "debug")
	if !config.IsValidHost(host, devMode, paths.ProjectName) {
		return "", false
	}
	return host, true
}

func (r *URLResolver) validConfiguredHost(host string) bool {
	_, ok := r.validDisplayHost(host)
	return ok
}

func (r *URLResolver) requestHostAllowed(host string) bool {
	domain := strings.TrimSpace(os.Getenv("DOMAIN"))
	if domain == "" {
		return true
	}
	for _, entry := range strings.Split(domain, ",") {
		allowed := strings.TrimSpace(entry)
		if allowed == "" || !r.validConfiguredHost(allowed) {
			continue
		}
		if strings.EqualFold(host, allowed) {
			return true
		}
	}
	wildcard := strings.TrimPrefix(strings.TrimSpace(r.GetWildcardDomain()), "*.")
	return wildcard != "" && strings.HasSuffix(strings.ToLower(host), "."+strings.ToLower(wildcard))
}

// resolvePort resolves port per AI.md PART 12 priority order.
// Returns empty string for 80/443 (always stripped).
// Tor requests always return empty — port is never appended to onion URLs.
func (r *URLResolver) resolvePort(req *http.Request, proto string) string {
	// Tor exception: no port in onion URLs
	if r.isTorRequest(req) || r.isI2PRequest(req) {
		return ""
	}

	var port string

	// Priority 1: X-Forwarded-Port — only from trusted peers
	if r.isTrustedProxy(req.RemoteAddr) {
		if p := req.Header.Get("X-Forwarded-Port"); p != "" {
			port = p
		}
	}

	// Priority 2: Host header port
	if port == "" {
		if _, p, err := net.SplitHostPort(req.Host); err == nil && p != "" {
			port = p
		}
	}

	// Priority 3: Server listen port
	if port == "" {
		if addr := req.Context().Value(http.LocalAddrContextKey); addr != nil {
			if tcpAddr, ok := addr.(*net.TCPAddr); ok {
				port = strings.TrimPrefix(strings.TrimPrefix(tcpAddr.String(), "[::]:"), ":")
			}
		}
	}

	// Priority 4: Proto default
	if port == "" {
		if proto == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}

	// Port stripping: 80 and 443 are NEVER included per AI.md
	if port == "80" || port == "443" {
		return ""
	}

	return port
}

// getPublicIP returns first public IP (IPv6 preferred, then IPv4)
func getPublicIP() string {
	if value := cachedPublicIP.Load(); value != nil {
		return value.(string)
	}
	return detectPublicIP()
}

// RefreshPublicIP refreshes the interface-derived public IPv6 and externally
// detected public IPv4 addresses used as the lowest-priority host sources.
func RefreshPublicIP() string {
	ipv6 := externalPublicIPv6Lookup()
	if ipv6 == "" {
		ipv6, _ = detectLocalPublicIPs()
	}
	ipv4 := externalPublicIPv4Lookup()
	cachedPublicIPv4.Store(ipv4)
	address := ipv6
	if address == "" {
		address = ipv4
	}
	cachedPublicIP.Store(address)
	return address
}

// GetPublicIPv4 returns the externally detected public IPv4 address after refresh.
// IPv4 remains unresolved when all configured lookup services fail.
func GetPublicIPv4() string {
	if value := cachedPublicIPv4.Load(); value != nil {
		return value.(string)
	}
	return ""
}

func detectPublicIP() string {
	ipv6, _ := detectLocalPublicIPs()
	if ipv6 != "" {
		return ipv6
	}
	return ""
}

func detectLocalPublicIPs() (ipv6, ipv4 string) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return "", ""
	}
	for _, addr := range addrs {
		ipNet, ok := addr.(*net.IPNet)
		if !ok {
			continue
		}

		ip := ipNet.IP

		// Skip loopback, link-local, private
		if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsPrivate() {
			continue
		}

		// Must be global unicast
		if !ip.IsGlobalUnicast() {
			continue
		}

		// Prefer IPv6
		if ip.To4() == nil {
			if ipv6 == "" {
				ipv6 = ip.String()
			}
		} else {
			if ipv4 == "" {
				ipv4 = ip.String()
			}
		}
	}

	return ipv6, ipv4
}

func lookupExternalPublicIPv4() string {
	return lookupPublicIPWith("tcp4", func(endpoint, network string) string {
		return requestPublicIP(endpoint, network)
	})
}

func lookupExternalPublicIPv6() string {
	return lookupPublicIPWith("tcp6", func(endpoint, network string) string {
		return requestPublicIP(endpoint, network)
	})
}

func lookupPublicIPWith(network string, lookup func(string, string) string) string {
	for _, endpoint := range []string{
		"http://ifcfg.us/",
		"http://ifconfig.co/ip",
		"http://ifconfig.me/ip",
		"http://api.ipify.org",
		"http://icanhazip.com",
		"http://checkip.amazonaws.com",
	} {
		if ip := parsePublicIP(lookup(endpoint, network), network); ip != "" {
			return ip
		}
	}
	return ""
}

func requestPublicIP(endpoint, network string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return ""
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, network, addr)
		},
	}
	client := &http.Client{
		Timeout:   3 * time.Second,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	response, err := client.Do(request)
	if err != nil {
		return ""
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return ""
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 64))
	if err != nil {
		return ""
	}
	return string(body)
}

func parsePublicIP(value, network string) string {
	ip := net.ParseIP(strings.TrimSpace(value))
	if ip == nil || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return ""
	}
	if network == "tcp4" && ip.To4() == nil || network == "tcp6" && ip.To4() != nil {
		return ""
	}
	return ip.String()
}

// recordObservation records a domain observation for learning
func (r *URLResolver) recordObservation(domain string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	now := time.Now()

	// Clean old observations outside sample window
	for d, obs := range r.observations {
		if now.Sub(obs.lastSeen) > r.config.SampleWindow {
			delete(r.observations, d)
		}
	}

	// Record or update observation
	if obs, ok := r.observations[domain]; ok {
		obs.count++
		obs.lastSeen = now
	} else {
		r.observations[domain] = &domainObservation{
			domain:    domain,
			count:     1,
			firstSeen: now,
			lastSeen:  now,
		}
	}

	// Check if we can infer patterns
	r.inferPatterns()
}

// inferPatterns infers base domain and wildcard from observations
func (r *URLResolver) inferPatterns() {
	if len(r.observations) < r.config.MinSamples {
		return
	}

	// Group by base domain (extract TLD+1)
	domainCounts := make(map[string]int)
	for _, obs := range r.observations {
		base := extractBaseDomain(obs.domain)
		domainCounts[base] += obs.count
	}

	// Find most common base domain
	var mostCommon string
	var maxCount int
	for base, count := range domainCounts {
		if count > maxCount {
			maxCount = count
			mostCommon = base
		}
	}

	// Check for wildcard pattern (multiple subdomains of same base)
	subdomains := 0
	for _, obs := range r.observations {
		base := extractBaseDomain(obs.domain)
		if base == mostCommon && obs.domain != base {
			subdomains++
		}
	}

	oldBase := r.baseDomain
	oldWildcard := r.wildcard

	r.baseDomain = mostCommon

	if subdomains >= 2 {
		r.wildcard = "*." + mostCommon
	}

	// Log changes if enabled
	if r.config.LogChanges {
		if oldBase != r.baseDomain {
			r.log("URL detection: base domain changed from %s to %s", oldBase, r.baseDomain)
		}
		if oldWildcard != r.wildcard && r.wildcard != "" {
			r.log("URL detection: wildcard inferred as %s", r.wildcard)
		}
	}
}

// extractBaseDomain extracts base domain (TLD+1) from hostname
func extractBaseDomain(hostname string) string {
	parts := strings.Split(hostname, ".")
	if len(parts) <= 2 {
		return hostname
	}
	// Return last two parts (e.g., example.com from www.example.com)
	return strings.Join(parts[len(parts)-2:], ".")
}

// BuildURL constructs full URL with automatic port stripping per AI.md
// :80 and :443 are NEVER included
func (r *URLResolver) BuildURL(req *http.Request, path string) string {
	proto, fqdn, port := r.GetURLVars(req)
	if fqdn == "" {
		return ""
	}
	prefix := r.resolvePathPrefix(req)
	// Avoid double-slash: if prefix is "/" treat as empty path component.
	var base string
	if port == "" {
		base = proto + "://" + fqdn
	} else {
		base = proto + "://" + fqdn + ":" + port
	}
	if prefix == "/" {
		return base + path
	}
	return base + prefix + path
}

// GetBaseDomain returns inferred base domain from learning
// Returns: "myapp.com" even if accessed via "www.myapp.com"
func (r *URLResolver) GetBaseDomain() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.baseDomain
}

// GetWildcardDomain returns inferred wildcard if detected
// Returns: "*.myapp.com" or empty if no wildcard pattern
func (r *URLResolver) GetWildcardDomain() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.wildcard
}

// GetLearnedDomains returns observed hosts that reached the configured sample threshold.
func (r *URLResolver) GetLearnedDomains() []string {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	domains := make([]string, 0, len(r.observations))
	for domain, observation := range r.observations {
		if observation.count >= r.config.MinSamples {
			domains = append(domains, domain)
		}
	}
	sort.Strings(domains)
	return domains
}

// GetAllDomains returns all domains from DOMAIN env var
func GetAllDomains() []string {
	domain := os.Getenv("DOMAIN")
	if domain == "" {
		return nil
	}

	parts := strings.Split(domain, ",")
	domains := make([]string, 0, len(parts))
	for _, p := range parts {
		if d := strings.TrimSpace(p); d != "" {
			domains = append(domains, d)
		}
	}
	return domains
}

// GetLearnedDomains returns hosts learned by the process-wide URL resolver.
func GetLearnedDomains() []string {
	return GlobalResolver().GetLearnedDomains()
}

// Global resolver instance
var (
	globalResolver *URLResolver
	globalOnce     sync.Once
)

// GlobalResolver returns the global resolver instance
func GlobalResolver() *URLResolver {
	globalOnce.Do(func() {
		globalResolver = NewURLResolver(DefaultURLVarsConfig())
	})
	return globalResolver
}

// GetURLVars is a convenience function using global resolver
func GetURLVars(req *http.Request) (proto, fqdn, port string) {
	return GlobalResolver().GetURLVars(req)
}

// BuildURL is a convenience function using global resolver
func BuildURL(req *http.Request, path string) string {
	return GlobalResolver().BuildURL(req, path)
}

// BuildPageURL builds an absolute page URL when the public origin is known and
// otherwise returns the request's bare path with its configured prefix.
func BuildPageURL(req *http.Request, path string) string {
	if req != nil {
		if absolute := BuildURL(req, path); absolute != "" {
			return absolute
		}
	}
	if req == nil {
		if path == "" {
			return "/"
		}
		return path
	}
	if path == "" {
		path = "/"
	} else if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	prefix := GlobalResolver().resolvePathPrefix(req)
	if prefix == "/" {
		return path
	}
	return prefix + path
}

// GetBaseDomain is a convenience function using global resolver
func GetBaseDomain() string {
	return GlobalResolver().GetBaseDomain()
}

// GetWildcardDomain is a convenience function using global resolver
func GetWildcardDomain() string {
	return GlobalResolver().GetWildcardDomain()
}

// GetPathPrefix is a convenience function using global resolver
func GetPathPrefix(req *http.Request) string {
	return GlobalResolver().GetPathPrefix(req)
}

// resolveClientIP resolves the client IP per AI.md PART 12 "Client IP Detection"
// priority order. Headers are only honored when the immediate TCP peer passes
// isTrustedProxy — evaluated against req.RemoteAddr, which this resolver never
// mutates. Otherwise resolution falls straight to req.RemoteAddr (priority 6).
func (r *URLResolver) resolveClientIP(req *http.Request) string {
	if r.isTrustedProxy(req.RemoteAddr) {
		// Priority 1: CF-Connecting-IP (Cloudflare)
		if ip := strings.TrimSpace(req.Header.Get("CF-Connecting-IP")); ip != "" {
			return ip
		}
		// Priority 2: True-Client-IP (Akamai / Cloudflare Enterprise)
		if ip := strings.TrimSpace(req.Header.Get("True-Client-IP")); ip != "" {
			return ip
		}
		// Priority 3: X-Real-IP (nginx)
		if ip := strings.TrimSpace(req.Header.Get("X-Real-IP")); ip != "" {
			return ip
		}
		// Priority 4: X-Forwarded-For — leftmost entry of "client, proxy1, proxy2"
		if xff := req.Header.Get("X-Forwarded-For"); xff != "" {
			leftmost := xff
			if idx := strings.Index(xff, ","); idx != -1 {
				leftmost = xff[:idx]
			}
			if ip := strings.TrimSpace(leftmost); ip != "" {
				return ip
			}
		}
		// Priority 5: X-Client-IP
		if ip := strings.TrimSpace(req.Header.Get("X-Client-IP")); ip != "" {
			return ip
		}
	}

	// Priority 6: r.RemoteAddr fallback
	host, _, err := net.SplitHostPort(req.RemoteAddr)
	if err != nil {
		return req.RemoteAddr
	}
	return host
}

// ResolveClientIP returns the resolved client IP for req using the global
// resolver, per AI.md PART 12 "Client IP Detection" priority order. This is
// the canonical client-IP source for access logs, rate limiting, blocklists,
// and GeoIP — it never mutates req.RemoteAddr, so trust-gate checks elsewhere
// (isTrustedProxy, BuildURL, X-Forwarded-Prefix, domain/CORS/CSP learning)
// keep evaluating the original TCP peer.
func ResolveClientIP(req *http.Request) string {
	return GlobalResolver().resolveClientIP(req)
}

// IsTorRequest reports whether req arrived via the Tor hidden service (Host
// matches tor.onion_address) using the global resolver. Per AI.md PART 31,
// loggers must never record 127.0.0.1 for Tor requests — callers substitute
// the "tor" sentinel for the client IP when this returns true.
func IsTorRequest(req *http.Request) bool {
	return GlobalResolver().isTorRequest(req)
}

// IsI2PRequest reports whether req arrived through this application's I2P address.
func IsI2PRequest(req *http.Request) bool {
	return GlobalResolver().isI2PRequest(req)
}

// IsTorRequestForAddress classifies a request against an explicit configured
// onion address while resolving forwarded hosts through the global trust policy.
func IsTorRequestForAddress(req *http.Request, onionAddress string) bool {
	if req == nil {
		return false
	}
	return matchesOnionAddress(GlobalResolver().RequestHost(req), onionAddress)
}

// torCircuitIDNet is the fc00::/8 range Tor's HiddenServiceExportCircuitID
// haproxy setting uses to encode the 64-bit rendezvous circuit ID in the
// PROXY-protocol v1 source address (AI.md PART 31 "Circuit-ID Export &
// PROXY-Protocol Backend Listener").
var torCircuitIDNet = &net.IPNet{IP: net.ParseIP("fc00::"), Mask: net.CIDRMask(8, 128)}

// TorClientLabel returns the opaque per-session client label for a Tor
// hidden-service request: "tor:{circuit_id}" when the dedicated PROXY-
// protocol backend listener resolved a circuit ID from req.RemoteAddr (an
// fc00::/8 address), or the literal sentinel "tor" when circuit-ID export
// is unavailable. Callers substitute this for the client IP in access logs,
// audit trails, and rate-limit keys — never 127.0.0.1, never deanonymizing.
func TorClientLabel(req *http.Request) string {
	host, _, err := net.SplitHostPort(req.RemoteAddr)
	if err != nil {
		host = req.RemoteAddr
	}
	ip := net.ParseIP(host)
	if ip != nil && torCircuitIDNet.Contains(ip) {
		circuitID := strings.TrimLeft(strings.ReplaceAll(ip.String(), ":", ""), "0")
		if circuitID == "" {
			circuitID = "0"
		}
		return "tor:" + circuitID
	}
	return "tor"
}

// Middleware returns HTTP middleware that sets X-Resolved-* headers for templates
func (r *URLResolver) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		proto, fqdn, port := r.GetURLVars(req)
		prefix := r.resolvePathPrefix(req)
		// Set resolved values as headers for downstream handlers
		req.Header.Set("X-Resolved-Proto", proto)
		req.Header.Set("X-Resolved-Host", fqdn)
		if port != "" {
			req.Header.Set("X-Resolved-Port", port)
		}
		// X-Resolved-PathPrefix: "/" means root (no prefix)
		req.Header.Set("X-Resolved-PathPrefix", prefix)
		// Set full base URL including path prefix for convenience
		baseURL := proto + "://" + fqdn
		if port != "" {
			baseURL += ":" + port
		}
		if prefix != "/" {
			baseURL += prefix
		}
		req.Header.Set("X-Resolved-BaseURL", baseURL)
		next.ServeHTTP(w, req)
	})
}
