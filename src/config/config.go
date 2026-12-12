// SPDX-License-Identifier: MIT
package config

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/apimgr/vidveil/src/common/i18n"
	paths "github.com/apimgr/vidveil/src/paths"
	"github.com/apimgr/vidveil/src/server/service/system"
	"golang.org/x/net/publicsuffix"
	"gopkg.in/yaml.v3"
)

// paths.ProjectOrg and paths.ProjectName are defined in paths package

// apiVersionPattern validates Server.APIVersion per AI.md PART 14 ({api_version}
// examples: "v1", "v2"). Lowercase "v" followed by one or more digits.
var apiVersionPattern = regexp.MustCompile(`^v[0-9]+$`)
var seoMetaNamePattern = regexp.MustCompile(`^[a-z0-9:_.-]+$`)
var seoOpenGraphTypePattern = regexp.MustCompile(`^[a-z0-9_.-]{1,64}$`)
var llmsMarkdownLinkPattern = regexp.MustCompile(`\]\(([^)]*)\)`)

// Config holds all application configuration per AI.md spec
type ServerConfig struct {
	Server  ServerSettings `yaml:"server"`
	Data    DataConfig     `yaml:"data"`
	CLI     CLIConfig      `yaml:"cli"`
	Output  OutputConfig   `yaml:"output"`
	Web     WebConfig      `yaml:"web"`
	Search  SearchConfig   `yaml:"search"`
	Engines EnginesConfig  `yaml:"engines"`

	// Runtime-only state (never serialised to YAML)
	// Set by ConfigWatcher when restart-required settings change.
	PendingRestart       bool              `yaml:"-" json:"-"`
	RestartReasons       []string          `yaml:"-" json:"-"`
	GeneratedSecretKeys  []string          `yaml:"-" json:"-"`
	GeneratedServerToken bool              `yaml:"-" json:"-"`
	SecretsUnreadable    bool              `yaml:"-" json:"-"`
	LegacyAppSecrets     map[string]string `yaml:"-" json:"-"`
	Runtime              RuntimeConfig     `yaml:"-" json:"-"`
	Version              string            `yaml:"-" json:"-"`
	CommitID             string            `yaml:"-" json:"-"`
	BuildEpoch           string            `yaml:"-" json:"-"`
	OfficialSite         string            `yaml:"-" json:"-"`
}

// OutputConfig controls server console color and emoji output. Pointers retain
// whether each value was explicitly set so environment defaults remain usable.
type OutputConfig struct {
	Color *bool `yaml:"color,omitempty"`
	Emoji *bool `yaml:"emoji,omitempty"`
}

type AppConfig = ServerConfig

type RuntimeConfig struct {
	ConfigPath    string
	ConfigDir     string
	DataDir       string
	CacheDir      string
	LogDir        string
	BackupDir     string
	PIDFile       string
	Address       string
	Port          string
	BaseURL       string
	Mode          string
	Color         string
	Language      string
	Debug         bool
	DebugSet      bool
	I2P           bool
	I2PSet        bool
	Daemon        bool
	PIDFileSet    bool
	PeekDaemonize bool
	Arguments     []string
	Command       []string
	Help          bool
	Version       bool
	Listener      net.Listener
	Ready         chan struct{}
	TestMode      bool
}

// CLIConfig holds server-side companion CLI download settings per AI.md PART 32.
type CLIConfig struct {
	BinaryDownload CLIBinaryDownloadConfig `yaml:"binary_download"`
}

// CLIBinaryDownloadConfig controls whether the server token is required when
// streaming companion CLI release binaries.
type CLIBinaryDownloadConfig struct {
	Dir         string `yaml:"dir"`
	RequireAuth bool   `yaml:"require_auth"`
}

// EnginesConfig holds engine-specific settings
type EnginesConfig struct {
	UserAgent UserAgentConfig `yaml:"useragent"`
}

// ServerBrandingConfig holds branding settings per AI.md PART 16
type ServerBrandingConfig struct {
	Title       string `yaml:"title"`
	Tagline     string `yaml:"tagline"`
	Description string `yaml:"description"`
	// Logo is a local file path or remote URL for the header logo; empty = embedded default.
	Logo string `yaml:"logo"`
	// Favicon is a local file path or remote URL for the favicon; empty = embedded default.
	Favicon string                `yaml:"favicon"`
	Content BrandingContentConfig `yaml:"content"`
}

type BrandingContentConfig struct {
	Header  BrandingPageContent `yaml:"header"`
	About   BrandingPageContent `yaml:"about"`
	Privacy BrandingPageContent `yaml:"privacy"`
	Footer  BrandingPageContent `yaml:"footer"`
	Terms   BrandingPageContent `yaml:"terms"`
}

type BrandingPageContent struct {
	Format string               `yaml:"format"`
	Body   LocalizedContentBody `yaml:"body"`
}

type LocalizedContentBody struct {
	Text   string            `yaml:"-"`
	Values map[string]string `yaml:"-"`
	Order  []string          `yaml:"-"`
}

func (body *LocalizedContentBody) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode {
		body.Text = node.Value
		body.Values = nil
		body.Order = nil
		return nil
	}
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("content body must be text or a language map")
	}
	values := make(map[string]string, len(node.Content)/2)
	order := make([]string, 0, len(node.Content)/2)
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i+1].Kind != yaml.ScalarNode {
			return fmt.Errorf("content body language values must be text")
		}
		values[node.Content[i].Value] = node.Content[i+1].Value
		order = append(order, node.Content[i].Value)
	}
	body.Text = ""
	body.Values = values
	body.Order = order
	return nil
}

func (body LocalizedContentBody) MarshalYAML() (any, error) {
	if len(body.Values) == 0 {
		return body.Text, nil
	}
	order := append([]string(nil), body.Order...)
	if len(order) == 0 {
		for key := range body.Values {
			order = append(order, key)
		}
		sort.Strings(order)
	}
	node := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, key := range order {
		value, ok := body.Values[key]
		if !ok {
			continue
		}
		node.Content = append(node.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value},
		)
	}
	return node, nil
}

func (body LocalizedContentBody) ResolveWithFallback(language, fallback string) string {
	if len(body.Values) == 0 {
		if body.Text != "" {
			return body.Text
		}
		return fallback
	}
	if value := body.Values[language]; value != "" {
		return value
	}
	if value := body.Values["default"]; value != "" {
		return value
	}
	return fallback
}

func (body LocalizedContentBody) Resolve(language string) string {
	if len(body.Values) == 0 {
		return body.Text
	}
	if value := body.Values[language]; value != "" {
		return value
	}
	if value := body.Values[strings.SplitN(language, "-", 2)[0]]; value != "" {
		return value
	}
	return body.Values["default"]
}

// ServerSettings holds the server section of the aggregate runtime configuration.
type ServerSettings struct {
	I18N I18NConfig `yaml:"i18n"`
	// Port: single (HTTP) or dual (HTTP,HTTPS) e.g., "8090" or "8090,64453"
	Port    string `yaml:"port"`
	FQDN    string `yaml:"fqdn"`
	Host    string `yaml:"host"`
	Address string `yaml:"address"`
	// BaseURL is the URL path prefix per AI.md PART 12.
	// Priority: X-Forwarded-Prefix > X-Forwarded-Path > X-Script-Name > this value > "/"
	// CLI flag: --baseurl PATH; env var: BASEURL
	BaseURL string `yaml:"baseurl"`

	// APIVersion is the versioned API path segment per AI.md PART 14
	// ("Always version ALL API routes: /api/{api_version}/..."). Defaults to "v1".
	// Access via AppConfig.APIBasePath() ("/api/{version}") - never hardcode "/api/v1".
	APIVersion string `yaml:"api_version"`

	// Application mode: production or development
	// Can be overridden by MODE env var or --mode CLI flag
	Mode string `yaml:"mode"`

	// Pages holds configurable Markdown appended to server help pages per AI.md PART 16.
	Pages ServerPagesConfig `yaml:"pages"`

	// Tokens controls anonymous owner-token lifecycle per AI.md PART 11.
	Tokens TokensConfig `yaml:"tokens"`

	// Token is the global operator token per AI.md PART 11 ("server.token").
	// Auto-generated and written to secrets.yml on first run if absent or empty.
	// Grants full access to every resource and every sensitive server management
	// operation (PART 5 "Sensitive Operations": restore, mode change, PGP key ops).
	// Validated by SHA-256-hashing the inbound value and comparing against
	// SHA-256(server.token) with crypto/subtle.ConstantTimeCompare - never with ==.
	Token string `yaml:"token"`

	// Application branding per AI.md PART 16
	Branding ServerBrandingConfig `yaml:"branding"`

	// Daemonize is honored only for a manual start. Service managers and
	// containers keep the server in the foreground.
	Daemonize bool `yaml:"daemonize"`

	// PID file
	PIDFile bool `yaml:"pidfile"`

	// Contact routing: admin/security/abuse/general roles with email + webhooks
	Contact ContactConfig `yaml:"contact"`

	// Notifications (email SMTP lives here per AI.md PART 17)
	Notifications NotificationsConfig `yaml:"notifications"`

	// Scheduler
	Schedule ScheduleConfig `yaml:"scheduler"`

	// SSL/TLS
	SSL SSLConfig `yaml:"ssl"`

	// Metrics
	Metrics MetricsConfig `yaml:"metrics"`

	// Logging
	Logs LogsConfig `yaml:"logs"`

	// Rate limiting
	RateLimit RateLimitConfig `yaml:"rate_limit"`

	// Request limits
	Limits LimitsConfig `yaml:"limits"`

	// Compression
	Compression CompressionConfig `yaml:"compression"`

	// Trusted proxies
	TrustedProxies TrustedProxiesConfig `yaml:"trusted_proxies"`

	// Security headers
	SecurityHeaders SecurityHeadersConfig `yaml:"security_headers"`

	// CORS controls browser cross-origin access per AI.md PART 16.
	CORS CORSConfig `yaml:"cors"`

	// Session
	Session SessionConfig `yaml:"session"`

	// Database
	Database DatabaseConfig `yaml:"database"`

	// Cache (optional; default memory) per AI.md PART 12
	Cache CacheConfig `yaml:"cache"`

	// GeoIP
	GeoIP GeoIPConfig `yaml:"geoip"`

	// Security (PART 11) - Blocklists, CVE, etc
	Security SecurityConfig `yaml:"security"`

	// Backup (PART 21) - Backup & Restore settings
	Backup BackupConfig `yaml:"backup"`
	// Maintenance controls read-only recovery and disk-pressure cleanup per PART 13.
	Maintenance MaintenanceConfig `yaml:"maintenance"`
	// Restore archive resource limits per AI.md PART 21.
	Restore RestoreConfig `yaml:"restore"`

	// Compliance holds regulatory-standard toggles per AI.md "Compliance Standards".
	// All disabled by default; enable individually as needed.
	Compliance ComplianceConfig `yaml:"compliance"`

	// Tor (PART 31) - Hidden service and outbound network settings
	Tor TorConfig `yaml:"tor"`

	// I2P (PART 31.2) - eepsite provider settings; default depends on runtime.
	I2P I2PConfig `yaml:"i2p"`

	// Healthz (PART 13) - Optional root-level alias for /server/healthz
	// Canonical route is /server/healthz; root /healthz is opt-in
	Healthz HealthzConfig `yaml:"healthz"`

	// SEO holds SEO and social metadata settings per AI.md PART 16
	SEO SEOConfig `yaml:"seo"`

	// Update holds release-channel and auto-install settings per AI.md PART 22
	Update UpdateConfig `yaml:"update"`

	// Tracking configures the optional analytics provider per AI.md PART 12.
	Tracking TrackingConfig `yaml:"tracking"`

	// Privacy holds the cookie-consent banner text and data-sale disclosure
	// per AI.md PART 12 "Cookie Consent Banner" (server.privacy.consent.*,
	// server.privacy.data.sold)
	Privacy PrivacyConfig `yaml:"privacy"`
}

// I18NConfig selects the default locale and the locales enabled by the server.
type I18NConfig struct {
	DefaultLanguage    string   `yaml:"default_language"`
	AvailableLanguages []string `yaml:"available_languages"`
}

type ServerPagesConfig struct {
	About   ServerPageContentConfig  `yaml:"about"`
	Privacy ServerPageContentConfig  `yaml:"privacy"`
	Contact ServerContactPagesConfig `yaml:"contact"`
	Help    ServerHelpPagesConfig    `yaml:"help"`
	Terms   ServerPageContentConfig  `yaml:"terms"`
}

type ServerPageContentConfig struct {
	Content string `yaml:"content"`
}

type ServerContactPagesConfig struct {
	Enabled          bool                  `yaml:"enabled"`
	Captcha          string                `yaml:"captcha"`
	CaptchaSiteKey   string                `yaml:"captcha_site_key"`
	CaptchaSecretKey string                `yaml:"captcha_secret_key"`
	SuccessMessage   string                `yaml:"success_message"`
	Antispam         ContactAntispamConfig `yaml:"antispam"`
}

type ContactAntispamConfig struct {
	Honeypot             bool     `yaml:"honeypot"`
	MinFillSeconds       int      `yaml:"min_fill_seconds"`
	MaxAgeSeconds        int      `yaml:"max_age_seconds"`
	PerIP                int      `yaml:"per_ip"`
	PerEmail             int      `yaml:"per_email"`
	Global               int      `yaml:"global"`
	Window               string   `yaml:"window"`
	MaxLinks             int      `yaml:"max_links"`
	ReviewMinSeconds     int      `yaml:"review_min_seconds"`
	ReviewMaxSeconds     int      `yaml:"review_max_seconds"`
	RejectMarkup         bool     `yaml:"reject_markup"`
	BlockedWords         []string `yaml:"blocked_words"`
	BlockedEmailDomains  []string `yaml:"blocked_email_domains"`
	Strikes              int      `yaml:"strikes"`
	BanHours             int      `yaml:"ban_hours"`
	DuplicateWindowHours int      `yaml:"duplicate_window_hours"`
}

type ServerHelpPagesConfig struct {
	Content LocalizedContentBody `yaml:"content"`
	MCP     string               `yaml:"mcp"`
}

// DefaultHelpContent is the built-in fallback for server help localization.
const DefaultHelpContent = "VidVeil searches across configured video engines. Search with a phrase, use bang shortcuts such as `!ph`, and manage saved engines and display options under `/server/preferences`."

const vidveilMCPHelp = "VidVeil searches across 27 registered video engines by default and streams results as they respond. Use `searchVideos` for a phrase, optionally with a bang such as `!ph` to target Pornhub; use `listEngines` to inspect engine availability, `listBangs` to discover shortcuts, and `autocompleteBangs` to find matching shortcuts or suggestions. For example: search for ocean sunsets with `!ph`, then compare the returned titles and source engines. Favorites are private owner resources; use a linked token for automation and never share a primary or operator token."

// TokensConfig contains limits and retention for anonymous owner tokens.
type TokensConfig struct {
	MaxLinked     int    `yaml:"max_linked"`
	CookieMaxAge  string `yaml:"cookie_max_age"`
	IdlePurgeDays int    `yaml:"idle_purge_days"`
}

// TrackingConfig controls the optional analytics provider per AI.md PART 12.
type TrackingConfig struct {
	Type string `yaml:"type"`
	ID   string `yaml:"id"`
	URL  string `yaml:"url"`
}

// PrivacyConfig holds cookie-consent and data-sale disclosure settings per
// AI.md PART 12 "Cookie Consent Banner → Implementation" (server.privacy.*)
type PrivacyConfig struct {
	Consent    ConsentConfig          `yaml:"consent"`
	Data       PrivacyDataConfig      `yaml:"data"`
	Retention  PrivacyRetentionConfig `yaml:"retention"`
	Cookies    CookieCategoriesConfig `yaml:"cookies"`
	ThirdParty ThirdPartyConfig       `yaml:"third_party"`
	Content    PrivacyContentConfig   `yaml:"-"`
}

// PrivacyDataConfig holds data-handling disclosures per AI.md PART 12/16.
// Sold gates the CCPA "Do Not Sell" opt-out section and selects the
// cookie-consent banner message (MessageIfSold vs Message).
type PrivacyDataConfig struct {
	Sold bool `yaml:"sold"`
	// StoredOnServer records whether user data stays on this server rather
	// than a third-party cloud; surfaced in the privacy page summary.
	StoredOnServer bool `yaml:"stored_on_server"`
	// Sharing lists the conditions under which data may reach a third party.
	Sharing []SharingCondition `yaml:"sharing"`
}

// SharingCondition describes one situation where data may be shared
// (AI.md PART 12 "Privacy & Consent" → data.sharing)
type SharingCondition struct {
	Condition string `yaml:"condition"`
	When      string `yaml:"when"`
	Data      string `yaml:"data"`
}

// PrivacyRetentionConfig holds the data-retention disclosure and the
// export/deletion rights advertised on the privacy page (AI.md PART 12)
type PrivacyRetentionConfig struct {
	Period            string `yaml:"period"`
	ExportAvailable   bool   `yaml:"export_available"`
	DeletionAvailable bool   `yaml:"deletion_available"`
}

// CookieCategoriesConfig holds the three consent categories rendered in the
// privacy page Cookie Policy section (AI.md PART 12)
type CookieCategoriesConfig struct {
	Essential   CookieCategoryConfig  `yaml:"essential"`
	Preferences CookieCategoryConfig  `yaml:"preferences"`
	Analytics   AnalyticsCookieConfig `yaml:"analytics"`
}

// CookieCategoryConfig holds one cookie category's state and description
type CookieCategoryConfig struct {
	Enabled     bool   `yaml:"enabled"`
	Description string `yaml:"description"`
}

// AnalyticsCookieConfig extends a cookie category with the two data-sale
// dependent description suffixes selected by GetAnalyticsDescription
type AnalyticsCookieConfig struct {
	Enabled                  bool   `yaml:"enabled"`
	Description              string `yaml:"description"`
	DescriptionSuffixNotSold string `yaml:"description_suffix_not_sold"`
	DescriptionSuffixSold    string `yaml:"description_suffix_sold"`
}

// ThirdPartyConfig lists third-party services that receive user data
type ThirdPartyConfig struct {
	Services []ThirdPartyService `yaml:"services"`
}

// ThirdPartyService describes one third-party recipient of user data
type ThirdPartyService struct {
	Name      string `yaml:"name"`
	Purpose   string `yaml:"purpose"`
	DataSent  string `yaml:"data_sent"`
	PolicyURL string `yaml:"policy_url"`
}

// PrivacyContentConfig holds built-in project text for the privacy page.
type PrivacyContentConfig struct {
	DataCollection  string `yaml:"-"`
	DataUsage       string `yaml:"-"`
	DataUsageIfSold string `yaml:"-"`
	DataSecurity    string `yaml:"-"`
}

// ConsentConfig holds the cookie-consent banner text per AI.md PART 12
// "Cookie Consent Banner → Implementation" table (server.privacy.consent.*)
type ConsentConfig struct {
	ShowUntilAcknowledged bool                 `yaml:"show_until_acknowledged"`
	Message               string               `yaml:"message"`
	MessageIfSold         string               `yaml:"message_if_sold"`
	Policy                ConsentPolicyConfig  `yaml:"policy"`
	Buttons               ConsentButtonsConfig `yaml:"buttons"`
	ShowPreferences       bool                 `yaml:"show_preferences"`
	PreferencesText       string               `yaml:"preferences_text"`
}

// ConsentPolicyConfig holds the privacy-policy link shown in the consent banner
type ConsentPolicyConfig struct {
	URL  string `yaml:"url"`
	Text string `yaml:"text"`
}

// ConsentButtonsConfig holds the accept/decline button labels for the consent banner
type ConsentButtonsConfig struct {
	Decline string `yaml:"decline"`
	Accept  string `yaml:"accept"`
}

// GetConsentMessage returns the cookie-consent banner message, selecting
// Consent.MessageIfSold when Data.Sold is true, otherwise Consent.Message,
// per AI.md PART 12 "Cookie Consent Banner → Dynamic Message Selection".
func (p PrivacyConfig) GetConsentMessage() string {
	if p.Data.Sold && p.Consent.MessageIfSold != "" {
		return p.Consent.MessageIfSold
	}
	return p.Consent.Message
}

// GetAnalyticsDescription returns the analytics cookie description with the
// data-sale suffix appended, selecting the sold suffix when Data.Sold is true,
// per AI.md PART 12 "Dynamic Privacy Messaging".
func (p PrivacyConfig) GetAnalyticsDescription() string {
	suffix := p.Cookies.Analytics.DescriptionSuffixNotSold
	if p.Data.Sold {
		suffix = p.Cookies.Analytics.DescriptionSuffixSold
	}
	if suffix == "" {
		return p.Cookies.Analytics.Description
	}
	if p.Cookies.Analytics.Description == "" {
		return suffix
	}
	return p.Cookies.Analytics.Description + " " + suffix
}

// GetDataUsageContent returns the data-usage Markdown body, selecting
// Content.DataUsageIfSold when Data.Sold is true, per AI.md PART 12
// "Dynamic Privacy Messaging".
func (p PrivacyConfig) GetDataUsageContent() string {
	if p.Data.Sold && p.Content.DataUsageIfSold != "" {
		return p.Content.DataUsageIfSold
	}
	return p.Content.DataUsage
}

// HealthzConfig holds health-check route configuration per AI.md PART 13
type HealthzConfig struct {
	// Optional root-level /healthz alias to the canonical /server/healthz handler
	Root HealthzRootConfig `yaml:"root"`
}

// HealthzRootConfig gates the optional /healthz route per AI.md PART 5/13
type HealthzRootConfig struct {
	// When true, mount /healthz to the SAME handler as /server/healthz (NEVER redirect)
	// Default: false. Spec: "Optional root health alias"
	Enabled bool `yaml:"enabled"`
}

// TorConfig holds Tor-related configuration per AI.md PART 31
type TorConfig struct {
	// Binary path (empty = auto-detect from PATH)
	Binary string `yaml:"binary"`
	Expose bool   `yaml:"expose"`

	// --- Outbound Network Settings ---
	// Use Tor network for outbound connections (engine queries)
	// Per PART 31: Particularly relevant for VidVeil to anonymize search queries
	UseNetwork bool `yaml:"use_network"`

	// Allow users to opt-in to forwarding their IP address to video sites
	// When enabled, users can set a preference (via cookie) to include their IP
	// in X-Forwarded-For header - useful for geo-targeted content
	// Default: true (feature available), but user preference defaults to disabled
	AllowUserIPForward bool `yaml:"allow_user_ip_forward"`

	// --- Performance Settings ---
	// Time to wait for Tor's control port during startup (10-300, default 60)
	StartupTimeout int `yaml:"startup_timeout"`

	// Maximum circuits to keep open (1-128, default 32)
	MaxCircuits int `yaml:"max_circuits"`

	// Circuit timeout in seconds (10-300, default 60)
	CircuitTimeout int `yaml:"circuit_timeout"`

	// Bootstrap timeout in seconds (30-600, default 180)
	BootstrapTimeout int `yaml:"bootstrap_timeout"`

	// --- Security Settings ---
	// Scrub sensitive info from Tor logs (default true)
	SafeLogging bool `yaml:"safe_logging"`

	// Maximum concurrent streams per circuit (10-500, default 100)
	MaxStreamsPerCircuit int `yaml:"max_streams_per_circuit"`

	// Close circuit when max streams exceeded (default true)
	CloseCircuitOnStreamLimit bool `yaml:"close_circuit_on_stream_limit"`

	// --- Bandwidth Settings ---
	// Maximum bandwidth rate per second (e.g., "1 MB", "500 KB")
	BandwidthRate string `yaml:"bandwidth_rate"`

	// Maximum bandwidth burst per second (e.g., "2 MB", "1 MB")
	BandwidthBurst string `yaml:"bandwidth_burst"`

	// Maximum monthly bandwidth (e.g., "100 GB", "50 TB", "unlimited")
	// AccountingMax in torrc - resets on 1st of each month
	MaxMonthlyBandwidth string `yaml:"max_monthly_bandwidth"`

	// --- Hidden Service Settings ---
	// Number of introduction points (3-10, default 3)
	NumIntroPoints int `yaml:"num_intro_points"`

	// Virtual port for hidden service (1-65535, default 80)
	VirtualPort int `yaml:"virtual_port"`

	// OnionAddress is the .onion hostname for this service (without http:// prefix).
	// When set, requests whose Host header matches this value are treated as Tor requests.
	// Set automatically by the Tor service on startup; can also be set manually.
	OnionAddress string `yaml:"onion_address"`

	// ContactEmail is the contact address shown in Tor responses (security.txt, contact pages).
	// If unset, no email is shown on Tor responses — never falls back to the clearnet email.
	ContactEmail string `yaml:"contact_email"`
}

// I2PConfig configures the I2P eepsite provider per AI.md PART 31.2.
type I2PConfig struct {
	Enabled          bool   `yaml:"enabled"`
	Expose           bool   `yaml:"expose"`
	Binary           string `yaml:"binary"`
	SAMAddress       string `yaml:"sam_address"`
	VirtualPort      int    `yaml:"virtual_port"`
	InboundLength    int    `yaml:"inbound_length"`
	OutboundLength   int    `yaml:"outbound_length"`
	InboundQuantity  int    `yaml:"inbound_quantity"`
	OutboundQuantity int    `yaml:"outbound_quantity"`
	SignatureType    int    `yaml:"signature_type"`
	BootstrapTimeout int    `yaml:"bootstrap_timeout"`
	Address          string `yaml:"-" json:"-"`
}

// DefaultI2PConfig returns the PART 31.2 settings with I2P disabled. The
// application config enables it by default only in an application container.
func DefaultI2PConfig() I2PConfig {
	return I2PConfig{
		SAMAddress:       "127.0.0.1:7656",
		VirtualPort:      80,
		InboundLength:    3,
		OutboundLength:   3,
		InboundQuantity:  5,
		OutboundQuantity: 5,
		SignatureType:    7,
		BootstrapTimeout: 300,
	}
}

// DefaultTorConfig returns the default Tor configuration per PART 31
func DefaultTorConfig() TorConfig {
	return TorConfig{
		// auto-detect
		Binary: "",
		// disabled by default, user can enable for privacy
		UseNetwork:     false,
		StartupTimeout: 60,
		// feature available, but user must opt-in via preferences
		AllowUserIPForward:        true,
		MaxCircuits:               32,
		CircuitTimeout:            60,
		BootstrapTimeout:          180,
		SafeLogging:               true,
		MaxStreamsPerCircuit:      100,
		CloseCircuitOnStreamLimit: true,
		BandwidthRate:             "1 MB",
		BandwidthBurst:            "2 MB",
		MaxMonthlyBandwidth:       "100 GB",
		NumIntroPoints:            3,
		VirtualPort:               80,
	}
}

// SMTPConfig holds SMTP connection settings per AI.md PART 17
type SMTPConfig struct {
	// If empty: autodetect on first run. If set: test connection on every startup.
	Host     string `yaml:"host"`
	Port     int    `yaml:"port"`
	Username string `yaml:"username"`
	Password string `yaml:"password"`
	// TLS mode: auto, starttls, tls, none
	TLS string `yaml:"tls"`
}

// EmailFromConfig holds sender address settings per AI.md PART 17
type EmailFromConfig struct {
	// Default: app title (Branding.Title)
	Name string `yaml:"name"`
	// Default: no-reply@{fqdn}
	Email string `yaml:"email"`
}

// EmailNotificationsConfig holds email notification config per AI.md PART 17.
// SMTP availability is tracked by EmailService after its connection test.
type EmailNotificationsConfig struct {
	SMTP   SMTPConfig        `yaml:"smtp"`
	From   EmailFromConfig   `yaml:"from"`
	Events EmailEventsConfig `yaml:"events"`
	// ReplyTo is optional. If set, it is included as a Reply-To header on all emails.
	ReplyTo string `yaml:"reply_to,omitempty"`
}

// EmailEventsConfig controls optional email delivery by operator event.
type EmailEventsConfig struct {
	Startup          bool `yaml:"startup"`
	Shutdown         bool `yaml:"shutdown"`
	BackupComplete   bool `yaml:"backup_complete"`
	BackupFailed     bool `yaml:"backup_failed"`
	SSLExpiring      bool `yaml:"ssl_expiring"`
	SSLRenewed       bool `yaml:"ssl_renewed"`
	SSLRenewalFailed bool `yaml:"ssl_renewal_failed"`
	SecurityAlert    bool `yaml:"security_alert"`
	IPBlocked        bool `yaml:"ip_blocked"`
	SchedulerError   bool `yaml:"scheduler_error"`
	UpdateAvailable  bool `yaml:"update_available"`
	UpdateInstalled  bool `yaml:"update_installed"`
	UpdateFailed     bool `yaml:"update_failed"`
	UpdateStaged     bool `yaml:"update_staged"`
}

// NotificationsConfig holds notification settings per AI.md PART 17
type NotificationsConfig struct {
	WebUI         WebUINotificationsConfig `yaml:"webui"`
	Email         EmailNotificationsConfig `yaml:"email"`
	DatabaseError DatabaseErrorConfig      `yaml:"database_error"`
	DiskLow       DiskLowConfig            `yaml:"disk_low"`
}

// WebUINotificationsConfig controls visitor-facing toast placement and timing.
type WebUINotificationsConfig struct {
	Position        string `yaml:"position"`
	Duration        int    `yaml:"duration"`
	WarningDuration int    `yaml:"warning_duration"`
}

// DatabaseErrorConfig controls the database connection failure trigger.
type DatabaseErrorConfig struct {
	Enabled  bool   `yaml:"enabled"`
	Failures int    `yaml:"failures"`
	Repeat   string `yaml:"repeat"`
}

// DiskLowConfig controls low disk space checks and notification thresholds.
type DiskLowConfig struct {
	Enabled          bool   `yaml:"enabled"`
	ThresholdPercent int    `yaml:"threshold_percent"`
	Repeat           string `yaml:"repeat"`
}

// ContactRoleConfig holds contact settings for one notification role per AI.md PART 12.
// Each role has an email address and an open map of named webhook transports.
// Empty fields fall back to the admin role values at dispatch time.
type ContactRoleConfig struct {
	// Email address for this role. Empty string triggers fallback chain.
	Email string `yaml:"email"`
	// Webhooks maps transport name (telegram, discord, slack, mattermost,
	// pushover, gotify, generic, …) to the destination URL/token.
	// Each key also has a companion "<name>_secret" key that holds the
	// per-webhook HMAC-SHA256 signing secret (auto-generated on first save).
	Webhooks map[string]string `yaml:"webhooks,omitempty"`
}

// ContactConfig holds the unified notification-routing tree per AI.md PART 12.
// One config tree for every "where do messages go" decision.
type DPOContactConfig struct {
	Name  string `yaml:"name"`
	Email string `yaml:"email"`
}

type ContactConfig struct {
	Admin    ContactRoleConfig `yaml:"admin"`
	Security ContactRoleConfig `yaml:"security"`
	Abuse    ContactRoleConfig `yaml:"abuse"`
	DPO      DPOContactConfig  `yaml:"dpo"`
	General  ContactRoleConfig `yaml:"general"`
}

// ScheduleConfig holds scheduler settings per AI.md PART 18.
// The scheduler is ALWAYS running — there is no top-level enable/disable.
// Individual tasks can be toggled via Tasks[id].Enabled.
type ScheduleConfig struct {
	Timezone      string                        `yaml:"timezone"`
	CatchUpWindow string                        `yaml:"catch_up_window"`
	Tasks         map[string]ScheduleTaskConfig `yaml:"tasks"`
}

// ScheduleTaskConfig holds per-task scheduler settings per AI.md PART 18
type ScheduleTaskConfig struct {
	Schedule    string `yaml:"schedule"`
	Enabled     bool   `yaml:"enabled"`
	RetryOnFail bool   `yaml:"retry_on_fail,omitempty"`
	RetryDelay  string `yaml:"retry_delay,omitempty"`
	Timeout     string `yaml:"timeout,omitempty"`
}

// SSLConfig holds SSL/TLS settings
type SSLConfig struct {
	Enabled     bool              `yaml:"enabled"`
	CertPath    string            `yaml:"cert_path"`
	LetsEncrypt LetsEncryptConfig `yaml:"letsencrypt"`
}

// LetsEncryptConfig holds Let's Encrypt settings
type LetsEncryptConfig struct {
	Enabled        bool              `yaml:"enabled"`
	Domain         string            `yaml:"domain"`
	Email          string            `yaml:"email"`
	Challenge      string            `yaml:"challenge"`
	DNSProvider    string            `yaml:"dns_provider"`
	DNSCredentials map[string]string `yaml:"dns_credentials" json:"-"`
}

// MetricsConfig holds Prometheus metrics settings per AI.md PART 20
type MetricsConfig struct {
	Enabled         bool              `yaml:"enabled"`
	Root            MetricsRootConfig `yaml:"root"`
	Auth            MetricsAuthConfig `yaml:"auth"`
	IncludeSystem   bool              `yaml:"include_system"`
	IncludeRuntime  bool              `yaml:"include_runtime"`
	DurationBuckets []float64         `yaml:"duration_buckets"`
	SizeBuckets     []float64         `yaml:"size_buckets"`
}

// MetricsRootConfig gates the /metrics[/{service}] root alias per AI.md PART 20
type MetricsRootConfig struct {
	Enabled bool `yaml:"enabled"`
}

// MetricsAuthConfig holds metrics bearer-token auth settings per AI.md PART 20
type MetricsAuthConfig struct {
	// AllowUnauthenticated skips token checks for ALL metrics services -
	// firewalled internal networks only, never on a public server
	AllowUnauthenticated bool                `yaml:"allow_unauthenticated"`
	Tokens               MetricsTokensConfig `yaml:"tokens"`
}

// MetricsTokensConfig holds the per-service metrics bearer tokens per AI.md PART 20.
// An empty token disables that service's endpoints (403).
type MetricsTokensConfig struct {
	Prometheus string `yaml:"prometheus"`
	Grafana    string `yaml:"grafana"`
	Loki       string `yaml:"loki"`
}

// GeoIPConfig holds GeoIP settings per AI.md PART 19
type GeoIPConfig struct {
	DenyCountries   []string `yaml:"deny_countries"`
	AllowCountries  []string `yaml:"allow_countries"`
	UnknownBehavior string   `yaml:"unknown_behavior"`
	TorBehavior     string   `yaml:"tor_behavior"`
	// Presets are named, operator-authored country lists (name -> []code) kept
	// purely for reuse across allow/deny fields and environments. Per AI.md
	// PART 19 they ship empty, are never auto-applied, and never drive
	// enforcement — only deny_countries/allow_countries do.
	Presets map[string][]string `yaml:"presets"`
	// ContentRestrictions maps country, UNKNOWN, or TOR selectors to stable result IDs.
	ContentRestrictions map[string][]string `yaml:"content_restrictions"`
}

// LogsConfig holds logging settings per AI.md PART 11
type LogsConfig struct {
	Level    string            `yaml:"level"`
	Defaults LogDefaultsConfig `yaml:"defaults"`
	Debug    DebugLogConfig    `yaml:"debug"`
	Access   AccessLogConfig   `yaml:"access"`
	Server   ServerLogConfig   `yaml:"server"`
	// AI.md PART 11: error.log
	Error    ErrorLogConfig    `yaml:"error"`
	Audit    AuditLogConfig    `yaml:"audit"`
	Security SecurityLogConfig `yaml:"security"`
	// AI.md PART 11: auth.log (authentication events, syslog format)
	Auth AuthLogConfig `yaml:"auth"`
	// AI.md PART 11: app.log / vidveil.log (general info/warn, logfmt format)
	App    AppLogConfig     `yaml:"app"`
	Remote RemoteLogsConfig `yaml:"remote"`
}

type RemoteLogsConfig struct {
	Loki   RemoteLokiConfig   `yaml:"loki"`
	Syslog RemoteSyslogConfig `yaml:"syslog"`
}

type RemoteLokiConfig struct {
	Enabled       bool              `yaml:"enabled"`
	ForwardDebug  bool              `yaml:"forward_debug"`
	PushURL       string            `yaml:"push_url"`
	TenantID      string            `yaml:"tenant_id"`
	Auth          RemoteLokiAuth    `yaml:"auth"`
	Labels        map[string]string `yaml:"labels"`
	BatchSize     int               `yaml:"batch_size"`
	FlushInterval string            `yaml:"flush_interval"`
	QueueCapacity int               `yaml:"queue_capacity"`
}

type RemoteLokiAuth struct {
	Type        string `yaml:"type"`
	BearerToken string `yaml:"bearer_token" json:"-"`
	Username    string `yaml:"username" json:"-"`
	Password    string `yaml:"password" json:"-"`
}

type RemoteSyslogConfig struct {
	Enabled      bool            `yaml:"enabled"`
	ForwardDebug bool            `yaml:"forward_debug"`
	Address      string          `yaml:"address"`
	Transport    string          `yaml:"transport"`
	AppName      string          `yaml:"app_name"`
	Facility     string          `yaml:"facility"`
	TLS          RemoteSyslogTLS `yaml:"tls"`
}

type RemoteSyslogTLS struct {
	VerifyPeer     *bool  `yaml:"verify_peer"`
	CAFile         string `yaml:"ca_file"`
	ClientCertFile string `yaml:"client_cert_file"`
	ClientKeyFile  string `yaml:"client_key_file"`
}

// LogDefaultsConfig supplies the inherited custom format, rotation, and
// retention policy for each log kind.
type LogDefaultsConfig struct {
	Custom string `yaml:"custom"`
	Rotate string `yaml:"rotate"`
	Keep   string `yaml:"keep"`
}

func (logs *LogsConfig) UnmarshalYAML(node *yaml.Node) error {
	type plainLogs LogsConfig
	defaults := plainLogs(defaultLogsConfig())
	if err := node.Decode(&defaults); err != nil {
		return err
	}
	resolved := LogsConfig(defaults)
	if yamlMapValue(yamlMapValue(node, "defaults"), "rotate") != nil {
		if yamlMapValue(yamlMapValue(node, "debug"), "rotate") == nil {
			resolved.Debug.Rotate = ""
		}
		if yamlMapValue(yamlMapValue(node, "access"), "rotate") == nil {
			resolved.Access.Rotate = ""
		}
		if yamlMapValue(yamlMapValue(node, "server"), "rotate") == nil {
			resolved.Server.Rotate = ""
		}
		if yamlMapValue(yamlMapValue(node, "error"), "rotate") == nil {
			resolved.Error.Rotate = ""
		}
		if yamlMapValue(yamlMapValue(node, "audit"), "rotate") == nil {
			resolved.Audit.Rotate = ""
		}
		if yamlMapValue(yamlMapValue(node, "security"), "rotate") == nil {
			resolved.Security.Rotate = ""
		}
		if yamlMapValue(yamlMapValue(node, "auth"), "rotate") == nil {
			resolved.Auth.Rotate = ""
		}
		if yamlMapValue(yamlMapValue(node, "app"), "rotate") == nil {
			resolved.App.Rotate = ""
		}
	}
	applyLogDefaults(&resolved)
	*logs = resolved
	return nil
}

func defaultLogsConfig() LogsConfig {
	verifyPeer := true
	return LogsConfig{
		Level:    "info",
		Defaults: LogDefaultsConfig{Rotate: "weekly,50MB", Keep: "none"},
		Debug:    DebugLogConfig{Format: "text"},
		Access:   AccessLogConfig{Format: "apache", Rotate: "monthly"},
		Server:   ServerLogConfig{Format: "text"},
		Error:    ErrorLogConfig{Format: "text"},
		Audit: AuditLogConfig{Enabled: true, Format: "json", Rotate: "daily", Events: AuditLogEventsConfig{
			Configuration: true, Security: true, Backup: true, Server: true,
		}, IncludeUserAgent: true},
		Security: SecurityLogConfig{Enabled: true, Format: "fail2ban"},
		Auth:     AuthLogConfig{Enabled: true, Format: "syslog"},
		App:      AppLogConfig{Enabled: true, Format: "logfmt"},
		Remote: RemoteLogsConfig{
			Loki:   RemoteLokiConfig{Auth: RemoteLokiAuth{Type: "none"}, Labels: map[string]string{"service": paths.ProjectName}, BatchSize: 1000, FlushInterval: "1s", QueueCapacity: 10000},
			Syslog: RemoteSyslogConfig{Transport: "udp", AppName: paths.ProjectName, Facility: "user", TLS: RemoteSyslogTLS{VerifyPeer: &verifyPeer}},
		},
	}
}

func applyLogDefaults(logs *LogsConfig) {
	apply := func(custom, keep, rotate *string) {
		if *custom == "" {
			*custom = logs.Defaults.Custom
		}
		if *keep == "" {
			*keep = logs.Defaults.Keep
		}
		if *rotate == "" {
			*rotate = logs.Defaults.Rotate
		}
	}
	apply(&logs.Debug.Custom, &logs.Debug.Keep, &logs.Debug.Rotate)
	apply(&logs.Access.Custom, &logs.Access.Keep, &logs.Access.Rotate)
	apply(&logs.Server.Custom, &logs.Server.Keep, &logs.Server.Rotate)
	apply(&logs.Error.Custom, &logs.Error.Keep, &logs.Error.Rotate)
	apply(&logs.Audit.Custom, &logs.Audit.Keep, &logs.Audit.Rotate)
	apply(&logs.Security.Custom, &logs.Security.Keep, &logs.Security.Rotate)
	apply(&logs.Auth.Custom, &logs.Auth.Keep, &logs.Auth.Rotate)
	apply(&logs.App.Custom, &logs.App.Keep, &logs.App.Rotate)
	if logs.Debug.Filename == "" {
		logs.Debug.Filename = "debug.log"
	}
	if logs.Access.Filename == "" {
		logs.Access.Filename = "access.log"
	}
	if logs.Server.Filename == "" {
		logs.Server.Filename = "server.log"
	}
	if logs.Error.Filename == "" {
		logs.Error.Filename = "error.log"
	}
	if logs.Audit.Filename == "" {
		logs.Audit.Filename = "audit.log"
	}
	if logs.Security.Filename == "" {
		logs.Security.Filename = "security.log"
	}
	if logs.Auth.Filename == "" {
		logs.Auth.Filename = "auth.log"
	}
	if logs.App.Filename == "" {
		logs.App.Filename = "vidveil.log"
	}
}

// DebugLogConfig holds debug log settings
type DebugLogConfig struct {
	Enabled  bool   `yaml:"enabled"`
	Filename string `yaml:"filename,omitempty"`
	Format   string `yaml:"format"`
	Custom   string `yaml:"custom,omitempty"`
	Keep     string `yaml:"keep,omitempty"`
	Rotate   string `yaml:"rotate,omitempty"`
}

// AccessLogConfig holds access log settings
type AccessLogConfig struct {
	Enabled  bool   `yaml:"enabled"`
	Filename string `yaml:"filename,omitempty"`
	Format   string `yaml:"format"`
	Custom   string `yaml:"custom,omitempty"`
	Keep     string `yaml:"keep,omitempty"`
	Rotate   string `yaml:"rotate,omitempty"`
}

// ServerLogConfig holds server log settings
type ServerLogConfig struct {
	Enabled  bool   `yaml:"enabled"`
	Filename string `yaml:"filename,omitempty"`
	Format   string `yaml:"format"`
	Custom   string `yaml:"custom,omitempty"`
	Keep     string `yaml:"keep,omitempty"`
	Rotate   string `yaml:"rotate,omitempty"`
}

// ErrorLogConfig holds error log settings per AI.md PART 11
type ErrorLogConfig struct {
	Enabled  bool   `yaml:"enabled"`
	Filename string `yaml:"filename,omitempty"`
	Format   string `yaml:"format"`
	Custom   string `yaml:"custom,omitempty"`
	Keep     string `yaml:"keep,omitempty"`
	Rotate   string `yaml:"rotate,omitempty"`
}

// AuditLogEventsConfig controls which event categories are written to audit.log
type AuditLogEventsConfig struct {
	Configuration bool `yaml:"configuration"`
	Security      bool `yaml:"security"`
	Backup        bool `yaml:"backup"`
	Server        bool `yaml:"server"`
}

// AuditLogConfig holds audit log settings per AI.md PART 11
type AuditLogConfig struct {
	Enabled          bool                 `yaml:"enabled"`
	Filename         string               `yaml:"filename,omitempty"`
	Group            string               `yaml:"group,omitempty"`
	Format           string               `yaml:"format"`
	Custom           string               `yaml:"custom,omitempty"`
	Keep             string               `yaml:"keep,omitempty"`
	Rotate           string               `yaml:"rotate,omitempty"`
	Compress         bool                 `yaml:"compress"`
	Events           AuditLogEventsConfig `yaml:"events"`
	IncludeUserAgent bool                 `yaml:"include_user_agent"`
}

// SecurityLogConfig holds security log settings
type SecurityLogConfig struct {
	Enabled  bool   `yaml:"enabled"`
	Filename string `yaml:"filename,omitempty"`
	Format   string `yaml:"format"`
	Custom   string `yaml:"custom,omitempty"`
	Keep     string `yaml:"keep,omitempty"`
	Rotate   string `yaml:"rotate,omitempty"`
}

// AuthLogConfig holds authentication log settings per AI.md PART 11
// Default format: syslog (RFC 3164) for Fail2ban/SIEM integration
type AuthLogConfig struct {
	Enabled  bool   `yaml:"enabled"`
	Filename string `yaml:"filename,omitempty"`
	// Format: syslog (default), json
	Format string `yaml:"format"`
	Custom string `yaml:"custom,omitempty"`
	Keep   string `yaml:"keep,omitempty"`
	Rotate string `yaml:"rotate,omitempty"`
}

// AppLogConfig holds general application log settings per AI.md PART 11
// Default format: logfmt (key=value pairs)
// Also known as {project_name}.log
type AppLogConfig struct {
	Enabled  bool   `yaml:"enabled"`
	Filename string `yaml:"filename,omitempty"`
	// Format: logfmt (default), json
	Format string `yaml:"format"`
	Custom string `yaml:"custom,omitempty"`
	Keep   string `yaml:"keep,omitempty"`
	Rotate string `yaml:"rotate,omitempty"`
}

// RateLimitConfig holds rate limiting settings
type RateLimitConfig struct {
	Read         RateLimitClassConfig `yaml:"read"`
	Write        RateLimitClassConfig `yaml:"write"`
	Health       RateLimitClassConfig `yaml:"health"`
	Strict       RateLimitClassConfig `yaml:"strict"`
	AuthFailures RateLimitClassConfig `yaml:"auth_failures"`
	GlobalBurst  int                  `yaml:"global_burst"`
}

type RateLimitClassConfig struct {
	Requests int `yaml:"requests"`
	Window   int `yaml:"window"`
}

// LimitsConfig holds request limit settings
type LimitsConfig struct {
	MaxBodySize       string      `yaml:"max_body_size"`
	MaxActiveRequests OptionalInt `yaml:"max_active_requests,omitempty"`
	ReadTimeout       string      `yaml:"read_timeout"`
	WriteTimeout      string      `yaml:"write_timeout"`
	IdleTimeout       string      `yaml:"idle_timeout"`
}

// OptionalInt preserves whether an integer setting was explicitly configured.
type OptionalInt struct {
	Value   int
	Present bool
	Invalid bool
}

// UnmarshalYAML preserves malformed scalar values so validation can apply the
// documented default without discarding the rest of the configuration.
func (value *OptionalInt) UnmarshalYAML(node *yaml.Node) error {
	value.Present = true
	if node.Kind != yaml.ScalarNode || node.Tag != "!!int" {
		value.Invalid = true
		return nil
	}
	parsed, err := strconv.Atoi(node.Value)
	if err != nil {
		value.Invalid = true
		return nil
	}
	value.Value = parsed
	value.Invalid = false
	return nil
}

// MarshalYAML keeps omitted optional values out of generated configuration.
func (value OptionalInt) MarshalYAML() (any, error) {
	if !value.Present {
		return nil, nil
	}
	return value.Value, nil
}

// IsZero lets yaml.v3 omit an unset optional integer.
func (value OptionalInt) IsZero() bool {
	return !value.Present
}

// DefaultMaxActiveRequests returns the CPU-scaled request limit in PART 12.
func DefaultMaxActiveRequests() int {
	limit := runtime.NumCPU() * 64
	if limit < 32 {
		return 32
	}
	if limit > 4096 {
		return 4096
	}
	return limit
}

// EffectiveMaxActiveRequests returns the configured limit or its CPU default.
func EffectiveMaxActiveRequests(value OptionalInt) int {
	if !value.Present || value.Invalid || value.Value < 1 || value.Value > 65536 {
		return DefaultMaxActiveRequests()
	}
	return value.Value
}

// CompressionConfig holds compression settings
type CompressionConfig struct {
	Enabled bool     `yaml:"enabled"`
	Level   int      `yaml:"level"`
	Types   []string `yaml:"types"`
}

// TrustedProxiesConfig holds trusted proxy settings
type TrustedProxiesConfig struct {
	Additional []string `yaml:"additional"`
}

// CORSConfig controls which browser origins may access the server.
// An exact empty-string origin disables CORS; an empty list uses discovered
// domains and trusted reverse-proxy hosts before falling back to '*'.
type CORSConfig struct {
	AllowedOrigins   []string `yaml:"allowed_origins"`
	AllowCredentials bool     `yaml:"allow_credentials"`
	MaxAge           int      `yaml:"max_age"`
}

// SecurityHeadersConfig holds security header settings
type SecurityHeadersConfig struct {
	Enabled             bool   `yaml:"enabled"`
	HSTS                bool   `yaml:"hsts"`
	HSTSMaxAge          int    `yaml:"hsts_max_age"`
	XFrameOptions       string `yaml:"x_frame_options"`
	XContentTypeOptions string `yaml:"x_content_type_options"`
	XXSSProtection      string `yaml:"x_xss_protection"`
	ReferrerPolicy      string `yaml:"referrer_policy"`
}

// CSPConfig holds Content-Security-Policy settings per AI.md PART 11
// "Content Security Policy". The default policy (see server.buildCSPHeader)
// already covers typical apps (CDN images, web fonts, PWA workers) with zero
// config. Operators extend individual directives via the *_extra keys below —
// these values are APPENDED to the fixed default, never replacing it. The
// *_override keys REPLACE a directive entirely and should be used sparingly
// (e.g. nonce-based script-src tightening).
type CSPConfig struct {
	// Enabled toggles CSP header emission entirely (default true)
	Enabled bool `yaml:"enabled"`
	// Mode is "enforce" (Content-Security-Policy) or "report-only"
	// (Content-Security-Policy-Report-Only)
	Mode string `yaml:"mode"`
	// Per-directive append — added to the fixed default value.
	ScriptSrcExtra  string `yaml:"script_src_extra"`
	StyleSrcExtra   string `yaml:"style_src_extra"`
	ImgSrcExtra     string `yaml:"img_src_extra"`
	FontSrcExtra    string `yaml:"font_src_extra"`
	ConnectSrcExtra string `yaml:"connect_src_extra"`
	FrameSrcExtra   string `yaml:"frame_src_extra"`
	FormActionExtra string `yaml:"form_action_extra"`
	// Override-style — REPLACES the directive instead of appending.
	ScriptSrcOverride string `yaml:"script_src_override"`
	StyleSrcOverride  string `yaml:"style_src_override"`
	// ReportsEnabled controls POSTing violations to /api/{api_version}/server/reports/csp
	ReportsEnabled bool `yaml:"reports_enabled"`
	// ReportsSampleRate is 0.0..1.0 — sample to control volume on busy sites
	ReportsSampleRate float64 `yaml:"reports_sample_rate"`
}

// AllowlistEntry represents a trusted IP/CIDR entry per AI.md PART 11
type AllowlistEntry struct {
	// CIDR is an IP or CIDR notation (e.g., "192.168.1.0/24", "2001:db8::1")
	// Single IPs without a prefix are auto-expanded: /32 for IPv4, /128 for IPv6
	CIDR string `yaml:"cidr" json:"cidr"`
	// Description is a human-readable label (required for clarity)
	Description string `yaml:"description" json:"description"`
}

// BlockedIPEntry is a permanent IP/CIDR block configured by the operator.
type BlockedIPEntry struct {
	CIDR        string `yaml:"cidr" json:"cidr"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
}

type RequestFloodConfig struct {
	Multiplier    int    `yaml:"multiplier"`
	Window        string `yaml:"window"`
	BlockDuration string `yaml:"block_duration"`
}

type AbuseDetectionConfig struct {
	RequestFlood RequestFloodConfig `yaml:"request_flood"`
	AutoBlockIP  bool               `yaml:"auto_block_ip"`
	AutoAlert    bool               `yaml:"auto_alert"`
}

// SecurityConfig holds security-related settings per PART 11
type SecurityConfig struct {
	Dir            string                `yaml:"dir"`
	Allowlist      []AllowlistEntry      `yaml:"allowlist"`
	BlockedIPs     []BlockedIPEntry      `yaml:"blocked_ips"`
	AbuseDetection AbuseDetectionConfig  `yaml:"abuse_detection"`
	Blocklists     BlocklistsConfig      `yaml:"blocklists"`
	Reports        SecurityReportsConfig `yaml:"reports"`
	// EncryptionKey is the canonical 32-byte AES-256-GCM at-rest key (hex-encoded).
	// Per AI.md PART 11 "Cryptographic Keys": auto-generated on first run and
	// persisted in secrets.yml; used for ALL at-rest encryption of sensitive
	// server data (API token hashes, security report bodies as the AES
	// fallback when no PGP keypair exists, and any future at-rest data).
	EncryptionKey        string `yaml:"encryption_key"`
	EncryptionKeyVersion int    `yaml:"encryption_key_version"`
}

// SecurityReportsConfig controls retention for closed coordinated-disclosure
// reports. The hall-of-fame rows are retained independently.
type SecurityReportsConfig struct {
	RetentionDays int `yaml:"retention_days"`
}

// BlocklistsConfig holds IP/domain blocklist settings per PART 11
type BlocklistsConfig struct {
	Enabled       bool              `yaml:"enabled"`
	AutoUpdate    bool              `yaml:"auto_update"`
	Action        string            `yaml:"action"`
	RejectMessage string            `yaml:"reject_message"`
	LogBlocked    bool              `yaml:"log_blocked"`
	ExtraSources  []BlocklistSource `yaml:"extra_sources"`
}

// BlocklistSource represents a blocklist source per PART 11
type BlocklistSource struct {
	ID     string `yaml:"id"`
	URL    string `yaml:"url"`
	Format string `yaml:"format"`
	// Type is "ip" or "domain"
	Type    string `yaml:"type"`
	Enabled bool   `yaml:"enabled"`
}

// DataConfig holds external security dataset configuration per AI.md PART 11.
type DataConfig struct {
	SecurityDir string      `yaml:"security_dir"`
	CVE         CVEConfig   `yaml:"cve"`
	Trivy       TrivyConfig `yaml:"trivy"`
}

// CVEConfig holds NVD API settings per AI.md PART 11.
type CVEConfig struct {
	Source      string `yaml:"source"`
	FilterByCPE bool   `yaml:"filter_by_cpe"`
	APIKey      string `yaml:"api_key"`
}

// TrivyConfig holds optional Trivy vulnerability database settings.
type TrivyConfig struct {
	Enabled bool   `yaml:"enabled"`
	Source  string `yaml:"source"`
}

// BackupConfig holds backup settings per AI.md PART 21
type BackupConfig struct {
	Retention          BackupRetentionConfig  `yaml:"retention"`
	Encryption         BackupEncryptionConfig `yaml:"encryption"`
	EncryptionPassword string                 `yaml:"encryption_password,omitempty" json:"-"`
	PasswordUnreadable bool                   `yaml:"-" json:"-"`
}

// MaintenanceConfig controls automatic recovery and disk-pressure cleanup.
type MaintenanceConfig struct {
	SelfHealing MaintenanceSelfHealingConfig `yaml:"self_healing"`
	Cleanup     MaintenanceCleanupConfig     `yaml:"cleanup"`
	Notify      MaintenanceNotifyConfig      `yaml:"notify"`
}

type MaintenanceSelfHealingConfig struct {
	RetryInterval string `yaml:"retry_interval"`
	MaxAttempts   uint64 `yaml:"max_attempts"`
}

type MaintenanceCleanupConfig struct {
	DiskThreshold    int `yaml:"disk_threshold"`
	LogRetentionDays int `yaml:"log_retention_days"`
}

type MaintenanceNotifyConfig struct {
	OnEnter bool `yaml:"on_enter"`
	OnExit  bool `yaml:"on_exit"`
}

// RestoreConfig bounds compressed and expanded backup archive processing per AI.md PART 21.
type RestoreConfig struct {
	MaxArchiveSize  string `yaml:"max_archive_size"`
	MaxExpandedSize string `yaml:"max_expanded_size"`
	MaxFiles        int    `yaml:"max_files"`
	MaxPathLength   int    `yaml:"max_path_length"`
}

// DefaultRestoreConfig returns the archive limits required by AI.md PART 21.
func DefaultRestoreConfig() RestoreConfig {
	return RestoreConfig{
		MaxArchiveSize:  "20GB",
		MaxExpandedSize: "50GB",
		MaxFiles:        1000000,
		MaxPathLength:   4096,
	}
}

// BackupRetentionConfig holds backup retention settings per AI.md PART 21
type BackupRetentionConfig struct {
	// MaxBackups: daily full backups to keep (default: 1)
	MaxBackups int `yaml:"max_backups"`
	// KeepWeekly: weekly backups (Sunday) to keep (0 = disabled)
	KeepWeekly int `yaml:"keep_weekly"`
	// KeepMonthly: monthly backups (1st of month) to keep (0 = disabled)
	KeepMonthly int `yaml:"keep_monthly"`
	// KeepYearly: yearly backups (Jan 1st) to keep (0 = disabled)
	KeepYearly int `yaml:"keep_yearly"`
	// MaxTotalSize: hard cap on total backup directory size; percent ("10%") or absolute ("50G"); "" or "0" = disabled
	MaxTotalSize string `yaml:"max_total_size"`
}

// BackupEncryptionConfig holds backup encryption settings per AI.md PART 21
type BackupEncryptionConfig struct {
	// Enabled: true if backup password was set
	Enabled bool `yaml:"enabled"`
	// PasswordHint: optional hint for password (never store actual password)
	PasswordHint string `yaml:"password_hint,omitempty"`
}

// ComplianceConfig holds regulatory-standard toggles per AI.md "Compliance Standards".
// All standards are disabled by default; enable individually as needed. When any
// standard is enabled, PART 21's "server.compliance.enabled" backup-encryption
// enforcement (Backup Encryption / Compliance Mode Enforcement) is active - see
// IsEnabled().
type ComplianceConfig struct {
	GDPR     bool `yaml:"gdpr"`
	CCPA     bool `yaml:"ccpa"`
	HIPAA    bool `yaml:"hipaa"`
	SOC2     bool `yaml:"soc2"`
	PCIDSS   bool `yaml:"pci_dss"`
	ISO27001 bool `yaml:"iso27001"`
	FedRAMP  bool `yaml:"fedramp"`
	LGPD     bool `yaml:"lgpd"`
	PIPEDA   bool `yaml:"pipeda"`
	APPI     bool `yaml:"appi"`
	PDPA     bool `yaml:"pdpa"`
}

// IsEnabled reports whether "compliance mode" is active - true when any single
// regulatory standard is enabled. Per AI.md PART 21, this is what gates backup
// encryption being mandatory ("server.compliance.enabled: true").
func (c ComplianceConfig) IsEnabled() bool {
	return c.GDPR || c.CCPA || c.HIPAA || c.SOC2 || c.PCIDSS || c.ISO27001 ||
		c.FedRAMP || c.LGPD || c.PIPEDA || c.APPI || c.PDPA
}

// ComplianceStandard pairs a regulatory standard's config key with its display
// name and whether it is currently enabled. Used by the
// "--maintenance compliance report" summary (AI.md PART 5 "Compliance Routes").
type ComplianceStandard struct {
	Key     string
	Name    string
	Enabled bool
}

// Standards returns every regulatory standard with its enabled state, in a
// stable order matching the AI.md "Compliance-Specific Behaviors" section. The
// order is deterministic so the compliance report is reproducible.
func (c ComplianceConfig) Standards() []ComplianceStandard {
	return []ComplianceStandard{
		{"gdpr", "GDPR (EU General Data Protection Regulation)", c.GDPR},
		{"ccpa", "CCPA (California Consumer Privacy Act)", c.CCPA},
		{"hipaa", "HIPAA (US Health Insurance Portability and Accountability Act)", c.HIPAA},
		{"soc2", "SOC 2 (Service Organization Control 2)", c.SOC2},
		{"pci_dss", "PCI-DSS (Payment Card Industry Data Security Standard)", c.PCIDSS},
		{"iso27001", "ISO 27001 (Information Security Management)", c.ISO27001},
		{"fedramp", "FedRAMP (US Federal Risk and Authorization Management)", c.FedRAMP},
		{"lgpd", "LGPD (Brazil Lei Geral de Proteção de Dados)", c.LGPD},
		{"pipeda", "PIPEDA (Canada Personal Information Protection)", c.PIPEDA},
		{"appi", "APPI (Japan Act on Protection of Personal Information)", c.APPI},
		{"pdpa", "PDPA (Singapore Personal Data Protection Act)", c.PDPA},
	}
}

// EnabledStandards returns the display names of the standards that are enabled,
// in the same stable order as Standards.
func (c ComplianceConfig) EnabledStandards() []string {
	var names []string
	for _, s := range c.Standards() {
		if s.Enabled {
			names = append(names, s.Name)
		}
	}
	return names
}

// UpdateConfig holds update settings per AI.md PART 22
type UpdateConfig struct {
	// Branch: release channel — stable | beta | devel (default: stable)
	Branch string `yaml:"branch"`
	// AutoInstall: when true the update_check scheduler task installs eligible updates automatically
	// Default: false — the task notifies only; installing is always an explicit operator decision
	AutoInstall bool `yaml:"auto_install"`
	// DeferDays: a release must be at least this many days old before the task considers it eligible
	// 0 = immediately eligible; 30 = adopt only after 30 days of public availability
	DeferDays int `yaml:"defer_days"`
	// CLIMinVersion blocks CLI versions below the operator-configured floor.
	CLIMinVersion string `yaml:"cli_min_version"`
}

// NormalizeUpdateChannel maps supported aliases to the canonical stored
// channel names defined in AI.md PART 22.
func NormalizeUpdateChannel(channel string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(channel)) {
	case "", "stable":
		return "stable", true
	case "beta":
		return "beta", true
	case "devel", "daily", "rolling", "dev", "development":
		return "devel", true
	default:
		return "", false
	}
}

// SessionConfig holds session settings
type SessionConfig struct {
	CookieName string `yaml:"cookie_name"`
	MaxAge     int    `yaml:"max_age"`
	Secure     string `yaml:"secure"`
	HTTPOnly   bool   `yaml:"http_only"`
	SameSite   string `yaml:"same_site"`
}

// DatabaseConfig holds database settings per AI.md PART 10.
// Supported drivers: sqlite (aliases sqlite2/sqlite3) and libsql (alias turso).
type DatabaseConfig struct {
	Driver string                  `yaml:"driver"`
	URL    string                  `yaml:"url"`
	Token  string                  `yaml:"token"`
	Pool   DatabasePoolConfig      `yaml:"pool"`
	Cache  DatabaseReadCacheConfig `yaml:"cache"`
}

// DatabaseReadCacheConfig configures the optional local SQLite read replica
// used with a remote libSQL database.
type DatabaseReadCacheConfig struct {
	Enabled      bool   `yaml:"enabled"`
	Path         string `yaml:"path"`
	SyncInterval string `yaml:"sync_interval"`
	OfflineMode  *bool  `yaml:"offline_mode,omitempty"`
	MaxAge       string `yaml:"max_age"`
}

// DatabasePoolConfig configures remote and SQLite read connection pools.
type DatabasePoolConfig struct {
	MaxOpen     int    `yaml:"max_open"`
	MaxIdle     int    `yaml:"max_idle"`
	MaxLifetime string `yaml:"max_lifetime"`
	MaxIdleTime string `yaml:"max_idle_time"`
}

// CacheConfig holds the optional cache backend settings per AI.md PART 12.
// Type defaults to "memory" (in-process). "valkey"/"redis" enable an external
// cache; connect via url OR host/port (url takes precedence).
type CacheConfig struct {
	// Type: none (disabled), memory (default), valkey, redis
	Type string `yaml:"type"`
	// URL takes precedence over host/port when set (redis:// or valkey://)
	URL string `yaml:"url"`
	// Individual connection settings (alternative to url)
	Host     string `yaml:"host"`
	Port     int    `yaml:"port"`
	Username string `yaml:"username"`
	Password string `yaml:"password"`
	DB       int    `yaml:"db"`
	// TLS settings for secure connections
	TLS           bool `yaml:"tls"`
	TLSSkipVerify bool `yaml:"tls_skip_verify"`
	// TLSCA, TLSCert, and TLSKey are names inside {config_dir}/ssl.
	TLSCA   string `yaml:"tls_ca"`
	TLSCert string `yaml:"tls_cert"`
	TLSKey  string `yaml:"tls_key"`
	// Connection pool
	PoolSize int `yaml:"pool_size"`
	MinIdle  int `yaml:"min_idle"`
	// Timeout in seconds
	Timeout int `yaml:"timeout"`
	// Prefix avoids key collisions across apps
	Prefix string `yaml:"prefix"`
	// TTL for the API response (search) cache, in seconds
	TTL int `yaml:"ttl"`
}

// WebConfig holds frontend settings per AI.md
// Note: Branding is under server.branding per AI.md PART 5/16, not here
type WebConfig struct {
	UI            UIConfig            `yaml:"ui"`
	Announcements AnnouncementsConfig `yaml:"announcements"`
	Robots        RobotsConfig        `yaml:"robots"`
	Headers       WebHeadersConfig    `yaml:"headers"`
	Security      WebSecurityConfig   `yaml:"security"`
	Reports       WebReportsConfig    `yaml:"reports"`
	CSP           CSPConfig           `yaml:"csp"`
	CSRF          CSRFConfig          `yaml:"csrf"`
	Footer        FooterConfig        `yaml:"footer"`
	// LLMS configures the AI-agent discovery document per AI.md PART 14.
	LLMS LLMSConfig `yaml:"llms"`
}

// WebHeadersConfig controls optional browser request-header behavior.
type WebHeadersConfig struct {
	HonorDNT bool `yaml:"honor_dnt"`
}

// WebReportsConfig controls public browser-report intake limits per AI.md PART 11.
type WebReportsConfig struct {
	RateLimitPerMinute  int `yaml:"rate_limit_per_minute"`
	RateLimitPerIPBurst int `yaml:"rate_limit_per_ip_burst"`
}

// LLMSConfig controls generated llms.txt output per AI.md PART 14.
type LLMSConfig struct {
	IncludeEndpoints bool          `yaml:"include_endpoints"`
	IncludeSchemas   bool          `yaml:"include_schemas"`
	CustomSections   []LLMSSection `yaml:"custom_sections"`
}

// LLMSSection is one operator-provided section appended to llms.txt.
type LLMSSection struct {
	Title   string `yaml:"title"`
	Content string `yaml:"content"`
}

// UIConfig holds UI settings
type UIConfig struct {
	Theme  string `yaml:"theme"`
	Accent string `yaml:"accent"`
}

// AnnouncementsConfig holds announcement settings per AI.md PART 16/25 "Announcements".
type AnnouncementsConfig struct {
	Enabled  bool           `yaml:"enabled"`
	Messages []Announcement `yaml:"messages"`
}

// Announcement is a single site-wide banner message per AI.md PART 16 "Site Banner".
type Announcement struct {
	ID string `yaml:"id"`
	// Type is one of: info, warning, error, success.
	Type    string `yaml:"type"`
	Title   string `yaml:"title"`
	Message string `yaml:"message"`
	// Start is the ISO 8601 UTC time the banner begins showing; empty = always active from the start.
	Start string `yaml:"start"`
	// End is the ISO 8601 UTC time the banner stops showing; empty = no end.
	End string `yaml:"end"`
	// Dismissible allows visitors to close the banner (tracked via the dismissed_announcements cookie).
	Dismissible bool `yaml:"dismissible"`
}

// RobotsConfig holds robots.txt settings
type RobotsConfig struct {
	Allow []string `yaml:"allow"`
	Deny  []string `yaml:"deny"`
}

// WebSecurityConfig holds security.txt settings
type WebSecurityConfig struct {
	Contact string `yaml:"contact"`
	Expires string `yaml:"expires"`
	// PGPKeyURL is the URL of the published PGP public key (set when a keypair is generated).
	// When non-empty, an Encryption: line is added to security.txt.
	PGPKeyURL string `yaml:"pgp_key_url"`
	// Keyservers lists the OpenPGP keyservers the public key is published to
	// via `--maintenance pgp publish` (AI.md PART 12 "GPG Keypair Management").
	Keyservers []string `yaml:"keyservers"`
	// PublishPGPKey is set true once a keypair has been generated and the public
	// key is being served, gating the security.txt Encryption line and endpoints.
	PublishPGPKey bool `yaml:"publish_pgp_key"`
	// ReportURL is the repo-level (source-code) vulnerability reporting channel
	// (e.g. GitHub private vulnerability reporting). Per AI.md PART 11
	// "Security Reports": this is the FIRST entry in the security.txt Contact
	// preference order, ahead of the /server/contact security-id mode and the
	// mailto CC address.
	ReportURL string `yaml:"report_url"`
	// DisclosureWindowDays is the default coordinated-disclosure window (days)
	// offered to researchers; researcher-submitted preference may differ and
	// is negotiated by maintainers. Per AI.md PART 11 "Security-mode form
	// fields" default 90.
	DisclosureWindowDays int `yaml:"disclosure_window_days"`
	// PolicyText overrides the default /server/security/policy body when set
	// through web.security.policy in the config file, per AI.md PART 11.
	PolicyText string `yaml:"policy"`
}

// SEOCustomTag holds a custom site verification meta tag per AI.md PART 16
type SEOCustomTag struct {
	Name     string `yaml:"name"`
	Property string `yaml:"property"`
	Content  string `yaml:"content"`
}

// SEOVerificationConfig holds search engine verification codes per AI.md PART 16
// All codes are validated before rendering (empty = skip, invalid = error logged, not rendered)
type SEOVerificationConfig struct {
	// Google: alphanumeric+hyphen+underscore, max 43 chars
	Google string `yaml:"google"`
	// Bing: uppercase hex, max 32 chars
	Bing string `yaml:"bing"`
	// Yandex: lowercase hex, max 32 chars
	Yandex string `yaml:"yandex"`
	// Baidu: alphanumeric, max 32 chars
	Baidu string `yaml:"baidu"`
	// Pinterest: lowercase hex, max 32 chars
	Pinterest string `yaml:"pinterest"`
	// Facebook: lowercase alphanumeric, max 64 chars
	Facebook string `yaml:"facebook"`
	// Custom: additional verification tags (validated before rendering)
	Custom []SEOCustomTag `yaml:"custom"`
}

// SEOSitemapConfig controls generated public sitemap output per AI.md PART 16.
type SEOSitemapConfig struct {
	MaxURLs       int  `yaml:"max_urls"`
	IncludeImages bool `yaml:"include_images"`
}

type SEOFeedConfig struct {
	MaxItems int    `yaml:"max_items"`
	Title    string `yaml:"title"`
}

// SEOConfig holds SEO/social metadata per AI.md PART 16
type SEOConfig struct {
	// Keywords for <meta name="keywords"> (if non-empty)
	Keywords []string `yaml:"keywords"`
	// Author for <meta name="author"> (if non-empty)
	Author string `yaml:"author"`
	// OGImage is the OpenGraph/Twitter card image URL
	OGImage string `yaml:"og_image"`
	// TwitterHandle is the @handle for twitter:site card
	TwitterHandle  string            `yaml:"twitter_handle"`
	TitleSeparator string            `yaml:"title_separator"`
	MetaTags       map[string]string `yaml:"meta_tags"`
	Canonical      string            `yaml:"canonical"`
	NoIndex        bool              `yaml:"noindex"`
	OpenGraph      OpenGraphConfig   `yaml:"opengraph"`
	Twitter        TwitterCardConfig `yaml:"twitter"`
	// Verification holds search engine verification codes
	Verification SEOVerificationConfig `yaml:"verification"`
	// Sitemap controls generated sitemap output.
	Sitemap SEOSitemapConfig `yaml:"sitemap"`
	Feed    SEOFeedConfig    `yaml:"feed"`
}

type OpenGraphConfig struct {
	Enabled  bool   `yaml:"enabled"`
	Type     string `yaml:"type"`
	SiteName string `yaml:"site_name"`
}

type TwitterCardConfig struct {
	Enabled bool   `yaml:"enabled"`
	Card    string `yaml:"card"`
	Creator string `yaml:"creator"`
}

// CSRFConfig holds CSRF settings per AI.md PART 16 → CSRF Protection
type CSRFConfig struct {
	Enabled bool `yaml:"enabled"`
	// Secure sets the Secure cookie flag: "auto" (https only), "true", or "false"
	Secure string `yaml:"secure"`
	// ExemptPaths lists endpoints exempt from CSRF (OAuth callbacks, webhook receivers).
	// Glob patterns supported. Default exempts /api/{api_version}/webhooks/*.
	ExemptPaths []string `yaml:"exempt_paths"`
}

// FooterConfig holds footer settings. Cookie-consent banner text lives at
// server.privacy.consent and analytics configuration at server.tracking.
type FooterConfig struct {
	CustomHTML string `yaml:"custom_html"`
}

// SearchConfig holds search-specific settings (project-specific)
// Per PART 31: Tor supports hidden service and optional outbound network routing
type SearchConfig struct {
	DefaultEngines     []string `yaml:"default_engines"`
	ConcurrentRequests int      `yaml:"concurrent_requests"`
	EngineTimeout      int      `yaml:"engine_timeout"`
	ResultsPerPage     int      `yaml:"results_per_page"`
	MaxPages           int      `yaml:"max_pages"`
	// Minimum video duration in seconds (default 600 = 10 minutes)
	MinDurationSeconds int `yaml:"min_duration_seconds"`
	// Minimum relevance score for results (default 10.0 = at least one word match)
	// Results below this score are filtered out. Set to 0 to disable filtering.
	MinRelevanceScore float64 `yaml:"min_relevance_score"`
	// Filter out premium/gold content
	FilterPremium bool `yaml:"filter_premium"`
	// Use spoofed TLS fingerprint (Chrome) to bypass Cloudflare
	SpoofTLS        bool                  `yaml:"spoof_tls"`
	AgeVerification AgeVerificationConfig `yaml:"age_verification"`
	// Custom autocomplete terms to ADD to built-in suggestions
	CustomTerms []string `yaml:"custom_terms"`
	// AI content filter (deepfakes, AI-generated)
	AIFilter AIFilterConfig `yaml:"ai_filter"`
	// Per-engine timeout overrides in seconds (e.g., pornhub: 20)
	// Engines not listed use the global engine_timeout
	EngineTimeouts map[string]int `yaml:"engine_timeouts"`
	// EngineRequestInterval is the minimum time in milliseconds between outbound
	// requests to the same engine. Prevents triggering engine rate limits.
	// Default 0 (no throttle). Recommended: 500-2000ms.
	EngineRequestInterval int `yaml:"engine_request_interval"`
	// Per-engine request interval overrides in milliseconds.
	// Engines not listed use EngineRequestInterval.
	EngineRequestIntervals map[string]int `yaml:"engine_request_intervals"`
	// ThumbnailCacheTTL is the time-to-live for the on-disk thumbnail cache in minutes.
	// Default 1440 (24 hours). Set to 0 to disable disk caching.
	ThumbnailCacheTTL int `yaml:"thumbnail_cache_ttl"`
	// DetailEnrichment fetches each result's own detail page to extract
	// schema.org VideoObject JSON-LD (description/tags/performer/rating/
	// published) that listing pages never carry. Disabled by default: it adds
	// one extra upstream request per enriched result on every search.
	DetailEnrichment DetailEnrichmentConfig `yaml:"detail_enrichment"`
}

// DetailEnrichmentConfig controls the optional per-result detail-page fetch
// used to backfill schema.org VideoObject JSON-LD fields that only appear on
// individual video pages, never on search/listing pages.
type DetailEnrichmentConfig struct {
	// Enabled turns on the extra per-result detail-page fetch. Off by default.
	Enabled bool `yaml:"enabled"`
	// MaxResults caps how many of the top results per engine are enriched,
	// bounding the extra request volume against the upstream site.
	MaxResults int `yaml:"max_results"`
	// Timeout in seconds for each individual detail-page fetch. Kept short by
	// design - enrichment must never make results feel slow to the user; a
	// slow/unresponsive detail page just misses enrichment, it never delays
	// the search response beyond this budget.
	Timeout int `yaml:"timeout"`
}

// AIFilterConfig holds settings for filtering AI-generated content
type AIFilterConfig struct {
	// Enabled: server-wide default for AI content filtering (default: true = blocked)
	Enabled bool `yaml:"enabled"`
	// AllowUserOverride: let users enable AI content via preferences (default: true)
	AllowUserOverride bool `yaml:"allow_user_override"`
	// Keywords to detect AI-generated content in titles/tags
	// Default includes: ai generated, ai porn, deepfake, etc.
	Keywords []string `yaml:"keywords"`
}

// UserAgentConfig holds user agent settings for engine requests
// Configurable to allow updating without rebuild
type UserAgentConfig struct {
	// OS: windows, macos, linux (default: windows)
	OS string `yaml:"os"`
	// Version: OS version number (default: 11 for Windows)
	Version string `yaml:"version"`
	// Browser: chrome, firefox, edge (default: chrome)
	Browser string `yaml:"browser"`
	// BrowserVersion: browser version (default: latest stable)
	BrowserVersion string `yaml:"browser_version"`
}

// String returns the formatted user agent string
// Generates Chrome/Firefox/Edge user agent based on config
func (ua UserAgentConfig) String() string {
	// Map OS to NT version
	var osString string
	switch ua.OS {
	case "windows":
		// Windows 11 = NT 10.0, Windows 10 = NT 10.0
		// Windows versions 10 and 11 both report as NT 10.0
		osString = "Windows NT 10.0; Win64; x64"
	case "macos":
		// macOS version format: 10_15_7
		version := ua.Version
		if version == "" {
			version = "14_0"
		}
		osString = "Macintosh; Intel Mac OS X " + version
	case "linux":
		osString = "X11; Linux x86_64"
	default:
		osString = "Windows NT 10.0; Win64; x64"
	}

	// Map browser to user agent format
	browserVersion := ua.BrowserVersion
	if browserVersion == "" {
		browserVersion = "131"
	}

	switch ua.Browser {
	case "firefox":
		return "Mozilla/5.0 (" + osString + "; rv:" + browserVersion + ".0) Gecko/20100101 Firefox/" + browserVersion + ".0"
	case "edge":
		return "Mozilla/5.0 (" + osString + ") AppleWebKit/537.36 (KHTML, like Gecko) Chrome/" + browserVersion + ".0.0.0 Safari/537.36 Edg/" + browserVersion + ".0.0.0"
	case "chrome":
		fallthrough
	default:
		return "Mozilla/5.0 (" + osString + ") AppleWebKit/537.36 (KHTML, like Gecko) Chrome/" + browserVersion + ".0.0.0 Safari/537.36"
	}
}

// SecChUa returns the Sec-Ch-Ua header value for Chrome/Edge
// Returns empty string for Firefox (doesn't send this header)
func (ua UserAgentConfig) SecChUa() string {
	browserVersion := ua.BrowserVersion
	if browserVersion == "" {
		browserVersion = "131"
	}

	switch ua.Browser {
	case "firefox":
		// Firefox doesn't send Sec-Ch-Ua
		return ""
	case "edge":
		return `"Microsoft Edge";v="` + browserVersion + `", "Chromium";v="` + browserVersion + `", "Not_A Brand";v="24"`
	case "chrome":
		fallthrough
	default:
		return `"Google Chrome";v="` + browserVersion + `", "Chromium";v="` + browserVersion + `", "Not_A Brand";v="24"`
	}
}

// SecChUaPlatform returns the Sec-Ch-Ua-Platform header value
func (ua UserAgentConfig) SecChUaPlatform() string {
	switch ua.OS {
	case "macos":
		return `"macOS"`
	case "linux":
		return `"Linux"`
	case "windows":
		fallthrough
	default:
		return `"Windows"`
	}
}

// IsChromiumBased returns true if the browser is Chromium-based (Chrome, Edge)
// Used to determine if Sec-Ch-* headers should be sent
func (ua UserAgentConfig) IsChromiumBased() bool {
	return ua.Browser != "firefox"
}

// AgeVerificationConfig holds age verification settings
type AgeVerificationConfig struct {
	Enabled    bool `yaml:"enabled"`
	CookieDays int  `yaml:"cookie_days"`
}

// AppPaths holds resolved directory paths
// AppPaths is now defined in paths package
type AppPaths = paths.AppPaths

// ValidateTracking validates an optional analytics provider configuration.
func ValidateTracking(cfg *TrackingConfig) error {
	if cfg == nil || cfg.Type == "" || cfg.Type == "none" {
		return nil
	}
	validURL := func(raw string) bool {
		parsed, err := url.Parse(raw)
		return err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Hostname() != ""
	}
	switch strings.ToLower(cfg.Type) {
	case "google":
		if !regexp.MustCompile(`^(UA-[0-9]+-[0-9]+|G-[A-Z0-9]+)$`).MatchString(cfg.ID) {
			return errors.New("google analytics ID must match UA-N-N or G-XXXXXXXX")
		}
	case "matomo", "piwik":
		if _, err := strconv.Atoi(cfg.ID); err != nil {
			return errors.New("matomo/piwik ID must be an integer")
		}
		if !validURL(cfg.URL) {
			return errors.New("matomo/piwik requires a valid HTTP(S) URL")
		}
	case "owa":
		if cfg.ID == "" || !validURL(cfg.URL) {
			return errors.New("owa requires a site ID and valid HTTP(S) URL")
		}
	case "fathom":
		if cfg.ID == "" || (cfg.URL != "" && !validURL(cfg.URL)) {
			return errors.New("fathom requires a site ID and an optional valid HTTP(S) URL")
		}
	case "plausible":
		if !validAnalyticsDomain(cfg.ID) || (cfg.URL != "" && !validURL(cfg.URL)) {
			return errors.New("plausible requires a domain and an optional valid HTTP(S) URL")
		}
	case "umami":
		if !validAnalyticsUUID(cfg.ID) || !validURL(cfg.URL) {
			return errors.New("umami requires a UUID and valid HTTP(S) URL")
		}
	case "simple":
	case "cloudflare":
		if cfg.ID == "" {
			return errors.New("cloudflare web analytics requires a beacon token")
		}
	default:
		return fmt.Errorf("unknown analytics type %q", cfg.Type)
	}
	if cfg.URL != "" && !validURL(cfg.URL) {
		return errors.New("tracking URL must be a valid HTTP(S) URL")
	}
	cfg.Type = strings.ToLower(cfg.Type)
	return nil
}

var analyticsDomainPattern = regexp.MustCompile(`(?i)^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)+$`)
var analyticsUUIDPattern = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func validAnalyticsDomain(domain string) bool { return analyticsDomainPattern.MatchString(domain) }
func validAnalyticsUUID(id string) bool       { return analyticsUUIDPattern.MatchString(id) }

func validateContactCaptcha(cfg *ServerContactPagesConfig, defaults ServerContactPagesConfig) {
	if cfg == nil {
		return
	}
	cfg.Captcha = strings.ToLower(strings.TrimSpace(cfg.Captcha))
	switch cfg.Captcha {
	case "", "simple":
		cfg.Captcha = "simple"
		cfg.CaptchaSiteKey = ""
		cfg.CaptchaSecretKey = ""
	case "recaptcha", "hcaptcha":
		if cfg.CaptchaSiteKey == "" || cfg.CaptchaSecretKey == "" {
			fmt.Fprintf(os.Stderr, "Warning: %s requires captcha_site_key and captcha_secret_key; using simple captcha instead\n", cfg.Captcha)
			cfg.Captcha = defaults.Captcha
			cfg.CaptchaSiteKey = defaults.CaptchaSiteKey
			cfg.CaptchaSecretKey = defaults.CaptchaSecretKey
		}
	default:
		fmt.Fprintf(os.Stderr, "Warning: unknown contact captcha %q; using simple captcha instead\n", cfg.Captcha)
		cfg.Captcha = defaults.Captcha
		cfg.CaptchaSiteKey = defaults.CaptchaSiteKey
		cfg.CaptchaSecretKey = defaults.CaptchaSecretKey
	}
}

// DefaultAppConfig returns an AppConfig with sensible defaults per AI.md
func defaultAvailableLanguages() []string {
	languages := make([]string, 0, len(i18n.SupportedLanguageRegistry))
	for _, locale := range i18n.SupportedLanguageRegistry {
		languages = append(languages, locale.Code)
	}
	return languages
}

func DefaultAppConfig() *AppConfig {
	fqdn := getHostname()
	host := GetFQDN()
	// Per AI.md PART 5: Default port is random 64xxx (non-privileged, no root required)
	defaultPort := fmt.Sprintf("%d", findUnusedPort())
	if system.DetectServiceManager() == "container" {
		defaultPort = "80"
	}
	// Per AI.md PART 14: default {api_version}; never hardcode "/api/v1" elsewhere.
	defaultAPIVersion := "v1"
	defaultAPIBase := "/api/" + defaultAPIVersion

	return &AppConfig{
		Data: DataConfig{
			SecurityDir: "{data_dir}/security",
			CVE:         CVEConfig{Source: "https://services.nvd.nist.gov/rest/json/cves/2.0"},
			Trivy:       TrivyConfig{Enabled: false, Source: "ghcr.io/aquasecurity/trivy-db:2"},
		},
		CLI: CLIConfig{BinaryDownload: CLIBinaryDownloadConfig{Dir: "{data_dir}/cli"}},
		Server: ServerSettings{
			I18N:       I18NConfig{DefaultLanguage: "en", AvailableLanguages: defaultAvailableLanguages()},
			Port:       defaultPort,
			FQDN:       fqdn,
			Host:       host,
			Address:    "[::]",
			BaseURL:    "/",
			APIVersion: defaultAPIVersion,
			Mode:       "production",
			Pages: ServerPagesConfig{
				Contact: ServerContactPagesConfig{
					Enabled: true, Captcha: "simple", SuccessMessage: "Thank you for your message. We'll respond soon.",
					Antispam: ContactAntispamConfig{
						Honeypot: true, MinFillSeconds: 3, MaxAgeSeconds: 43200,
						PerIP: 5, PerEmail: 3, Global: 60, Window: "1h", MaxLinks: 10,
						ReviewMinSeconds: 2, ReviewMaxSeconds: 900,
						RejectMarkup: true, Strikes: 3, BanHours: 24, DuplicateWindowHours: 24,
					},
				},
				Help: ServerHelpPagesConfig{
					Content: LocalizedContentBody{Text: DefaultHelpContent},
					MCP:     vidveilMCPHelp,
				},
			},
			Tokens: TokensConfig{MaxLinked: 25, CookieMaxAge: "1y", IdlePurgeDays: 0},
			Token:  defaultBearerToken(),
			Security: SecurityConfig{
				EncryptionKey:  generateToken(32),
				Reports:        SecurityReportsConfig{RetentionDays: 365},
				AbuseDetection: AbuseDetectionConfig{RequestFlood: RequestFloodConfig{Multiplier: 10, Window: "60s", BlockDuration: "1h"}, AutoBlockIP: true, AutoAlert: true},
				Blocklists:     BlocklistsConfig{Enabled: true, AutoUpdate: true, Action: "reject", LogBlocked: true, ExtraSources: []BlocklistSource{}},
			},
			Branding: ServerBrandingConfig{
				Title:       "Vidveil",
				Tagline:     "Privacy-first video search",
				Description: "Privacy-respecting adult video search",
			},
			SEO: SEOConfig{
				TitleSeparator: " - ",
				MetaTags:       map[string]string{},
				OpenGraph:      OpenGraphConfig{Enabled: true, Type: "website"},
				Twitter:        TwitterCardConfig{Enabled: true, Card: "summary_large_image"},
				Sitemap:        SEOSitemapConfig{MaxURLs: 50000},
				Feed:           SEOFeedConfig{MaxItems: 50},
			},
			PIDFile:       true,
			Contact:       defaultContactConfig(fqdn),
			Notifications: defaultNotificationsConfig(host),
			Schedule:      defaultScheduleConfig(),
			SSL: SSLConfig{
				Enabled:  false,
				CertPath: "",
				LetsEncrypt: LetsEncryptConfig{
					Enabled:   false,
					Challenge: "http-01",
				},
			},
			Metrics: MetricsConfig{
				Enabled: true,
				Root: MetricsRootConfig{
					Enabled: true,
				},
				Auth: MetricsAuthConfig{
					AllowUnauthenticated: false,
					Tokens:               MetricsTokensConfig{},
				},
				IncludeSystem:   true,
				IncludeRuntime:  true,
				DurationBuckets: []float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10},
				SizeBuckets:     []float64{100, 1000, 10000, 100000, 1000000, 10000000},
			},
			Logs: LogsConfig{
				Level: "info",
				Defaults: LogDefaultsConfig{
					Custom: "",
					Keep:   "none",
					Rotate: "weekly,50MB",
				},
				Debug: DebugLogConfig{
					Enabled:  false,
					Filename: "debug.log",
					Format:   "text",
					Keep:     "none",
					Rotate:   "weekly,50MB",
				},
				Access: AccessLogConfig{
					Filename: "access.log",
					Format:   "apache",
					Keep:     "none",
					Rotate:   "monthly",
				},
				Server: ServerLogConfig{
					Filename: "server.log",
					Format:   "text",
					Keep:     "none",
					Rotate:   "weekly,50MB",
				},
				Error: ErrorLogConfig{
					Filename: "error.log",
					Format:   "text",
					Keep:     "none",
					Rotate:   "weekly,50MB",
				},
				Audit: AuditLogConfig{
					Enabled:  true,
					Filename: "audit.log",
					Format:   "json",
					Keep:     "none",
					// AI.md PART 11: audit.log rotates daily
					Rotate:           "daily",
					Compress:         false,
					IncludeUserAgent: true,
					Events: AuditLogEventsConfig{
						Configuration: true,
						Security:      true,
						Backup:        true,
						Server:        true,
					},
				},
				Security: SecurityLogConfig{
					Enabled:  true,
					Filename: "security.log",
					Format:   "fail2ban",
					Keep:     "none",
					Rotate:   "weekly,50MB",
				},
				Auth: AuthLogConfig{
					Enabled:  true,
					Filename: "auth.log",
					// AI.md PART 11: auth.log default format syslog (RFC 3164)
					Format: "syslog",
					Keep:   "none",
					Rotate: "weekly,50MB",
				},
				App: AppLogConfig{
					Enabled:  true,
					Filename: "vidveil.log",
					// AI.md PART 11: app.log default format logfmt
					Format: "logfmt",
					Keep:   "none",
					Rotate: "weekly,50MB",
				},
				Remote: defaultLogsConfig().Remote,
			},
			RateLimit: RateLimitConfig{
				Read:         RateLimitClassConfig{Requests: 120, Window: 60},
				Write:        RateLimitClassConfig{Requests: 10, Window: 60},
				Health:       RateLimitClassConfig{Requests: 120, Window: 60},
				Strict:       RateLimitClassConfig{Requests: 10, Window: 900},
				AuthFailures: RateLimitClassConfig{Requests: 5, Window: 900},
				GlobalBurst:  240,
			},
			Limits: LimitsConfig{
				MaxBodySize:  "10MB",
				ReadTimeout:  "30s",
				WriteTimeout: "30s",
				IdleTimeout:  "120s",
			},
			Compression: CompressionConfig{
				Enabled: true,
				Level:   5,
				Types: []string{
					"text/html",
					"text/css",
					"text/javascript",
					"application/json",
					"application/xml",
				},
			},
			TrustedProxies: TrustedProxiesConfig{
				Additional: []string{},
			},
			CORS: CORSConfig{
				AllowedOrigins:   []string{"*"},
				AllowCredentials: false,
				MaxAge:           86400,
			},
			SecurityHeaders: SecurityHeadersConfig{
				Enabled:             true,
				HSTS:                true,
				HSTSMaxAge:          31536000,
				XFrameOptions:       "SAMEORIGIN",
				XContentTypeOptions: "nosniff",
				XXSSProtection:      "1; mode=block",
				ReferrerPolicy:      "strict-origin-when-cross-origin",
			},
			Session: SessionConfig{
				CookieName: "session_id",
				// 30 days
				MaxAge:   2592000,
				Secure:   "auto",
				HTTPOnly: true,
				// Strict per AI.md PART 16: blocks cross-site cookie attachment entirely,
				// neutralizing most CSRF before the token check even runs.
				SameSite: "strict",
			},
			Database: DatabaseConfig{
				Driver: "sqlite",
				URL:    "{data_dir}/db/server.db",
				Pool:   DatabasePoolConfig{MaxOpen: 25, MaxIdle: 5, MaxLifetime: "5m", MaxIdleTime: "1m"},
				Cache: DatabaseReadCacheConfig{
					Enabled:      false,
					Path:         "{data_dir}/db/cache.db",
					SyncInterval: "30s",
					MaxAge:       "1h",
				},
			},
			Cache: CacheConfig{
				Type:     "memory",
				Host:     "localhost",
				Port:     6379,
				PoolSize: 10,
				MinIdle:  2,
				Timeout:  5,
				Prefix:   "vidveil:",
				TTL:      30,
			},
			GeoIP: GeoIPConfig{
				DenyCountries:       []string{},
				AllowCountries:      []string{},
				UnknownBehavior:     "allow",
				TorBehavior:         "allow",
				Presets:             map[string][]string{},
				ContentRestrictions: map[string][]string{},
			},
			// Backup settings per AI.md PART 21
			// Default per PART 21: 1 daily backup, weekly/monthly/yearly disabled
			Backup: BackupConfig{
				Retention: BackupRetentionConfig{
					MaxBackups:   1,
					KeepWeekly:   0,
					KeepMonthly:  0,
					KeepYearly:   0,
					MaxTotalSize: "10%",
				},
				Encryption: BackupEncryptionConfig{
					// Not encrypted by default
					Enabled: false,
				},
			},
			Maintenance: MaintenanceConfig{
				SelfHealing: MaintenanceSelfHealingConfig{RetryInterval: "30s", MaxAttempts: 0},
				Cleanup:     MaintenanceCleanupConfig{DiskThreshold: 90, LogRetentionDays: 7},
				Notify:      MaintenanceNotifyConfig{OnEnter: true, OnExit: true},
			},
			Restore: DefaultRestoreConfig(),
			// Tor settings per AI.md PART 31
			// Hidden service auto-enabled if tor binary found
			// Outbound network disabled by default - can be enabled for privacy
			Tor: DefaultTorConfig(),
			I2P: func() I2PConfig {
				cfg := DefaultI2PConfig()
				cfg.Enabled = system.IsApplicationContainer()
				return cfg
			}(),
			// Update settings per AI.md PART 22
			// Branch: stable by default; auto_install: false (notify-only); defer_days: 0
			Update: UpdateConfig{
				Branch:        "stable",
				AutoInstall:   false,
				DeferDays:     0,
				CLIMinVersion: "",
			},
			// Privacy/cookie-consent banner text per AI.md PART 12.
			// Data.Sold defaults false (VidVeil per IDEA.md does not sell data);
			// MessageIfSold supplies the AI.md-required disclosure when an operator
			// enables the data-sold setting.
			Privacy: PrivacyConfig{
				Consent: ConsentConfig{
					ShowUntilAcknowledged: true,
					ShowPreferences:       true,
					Message:               "This site uses essential cookies and, with your consent, preference and analytics cookies. You can change your choice at any time.",
					MessageIfSold:         "This site uses essential cookies and, with your consent, preference and analytics cookies. Your data may be shared with or sold to third parties as described in our Privacy Policy.",
					Policy: ConsentPolicyConfig{
						URL:  "/server/privacy",
						Text: "Privacy Policy",
					},
					Buttons: ConsentButtonsConfig{
						Decline: "Decline",
						Accept:  "Accept",
					},
					PreferencesText: "Manage Preferences",
				},
				Data: PrivacyDataConfig{
					Sold:           false,
					StoredOnServer: true,
					Sharing: []SharingCondition{
						{Condition: "analytics", When: "Tracking configured and user consents", Data: "Anonymized page views, browser type, and country"},
						{Condition: "email", When: "SMTP configured for sending emails", Data: "Email address and message content"},
						{Condition: "user_initiated", When: "User explicitly shares content", Data: "The content the user chooses to share"},
					},
				},
				Retention: PrivacyRetentionConfig{
					Period:            "Favorites remain until you delete them with your owner token. Preferences are stored in browser cookies. Operational logs are kept for up to 30 days. Anonymized analytics data may be retained for up to 12 months when tracking is configured.",
					ExportAvailable:   true,
					DeletionAvailable: true,
				},
				Cookies: CookieCategoriesConfig{
					Essential: CookieCategoryConfig{
						Enabled:     true,
						Description: "Required for the site to function: age acknowledgement, cookie consent state and CSRF protection.",
					},
					Preferences: CookieCategoryConfig{
						Enabled:     true,
						Description: "Remember your theme, language and search settings between visits.",
					},
					Analytics: AnalyticsCookieConfig{
						Enabled:                  false,
						Description:              "Measure aggregate usage of the site.",
						DescriptionSuffixNotSold: "This data is anonymized and never sold.",
						DescriptionSuffixSold:    "This data may be shared with third parties.",
					},
				},
				ThirdParty: ThirdPartyConfig{
					Services: []ThirdPartyService{},
				},
				Content: PrivacyContentConfig{
					DataCollection:  "We process request metadata such as IP addresses for security and abuse prevention. Search queries are sent to the video engines selected for a search. Queries that pass privacy filters may appear in public recent-search feeds; these bounded entries stay in process memory and are cleared on restart. Configured access logs can include request URLs. Optional analytics records usage only after consent.",
					DataUsage:       "Data is used to provide search, maintain service security, and improve reliability. Data is not sold or used for targeted advertising.",
					DataUsageIfSold: "Data is used to provide and secure the service. Some data may be shared or sold as described in the configured third-party services and applicable rights below.",
					DataSecurity:    "Security controls protect service data. Access logs are retained for up to 30 days, and API token identifiers are stored as hashes.",
				},
			},
		},
		Web: WebConfig{
			Reports: WebReportsConfig{RateLimitPerMinute: 60, RateLimitPerIPBurst: 10},
			LLMS:    LLMSConfig{IncludeEndpoints: true, IncludeSchemas: false, CustomSections: []LLMSSection{}},
			UI: UIConfig{
				Theme: "dark",
			},
			Announcements: AnnouncementsConfig{
				Enabled:  true,
				Messages: []Announcement{},
			},
			Robots: RobotsConfig{
				Allow: []string{"/"},
				Deny:  []string{"/search", "/api/"},
			},
			Security: WebSecurityConfig{
				Contact:              "security@" + fqdn,
				Keyservers:           []string{"keys.openpgp.org"},
				DisclosureWindowDays: 90,
			},
			CSP: CSPConfig{
				Enabled:           true,
				Mode:              "enforce",
				ReportsEnabled:    true,
				ReportsSampleRate: 1.0,
			},
			CSRF: CSRFConfig{
				Enabled:     true,
				Secure:      "auto",
				ExemptPaths: []string{defaultAPIBase + "/webhooks/*"},
			},
			Footer: FooterConfig{},
		},
		Search:  defaultSearchConfig(),
		Engines: defaultEnginesConfig(),
	}
}

func defaultSearchConfig() SearchConfig {
	return SearchConfig{
		DefaultEngines:     []string{},
		ConcurrentRequests: 10,
		EngineTimeout:      15,
		ResultsPerPage:     50,
		MaxPages:           10,
		// Default minimum duration: 10 minutes (600 seconds)
		MinDurationSeconds: 600,
		// Default minimum relevance: 10.0 ensures at least one query word matches
		MinRelevanceScore: 10.0,
		FilterPremium:     true,
		// Disabled by default - can cause issues with some engines
		// Enable only for Cloudflare-protected sites
		SpoofTLS: false,
		AgeVerification: AgeVerificationConfig{
			Enabled:    true,
			CookieDays: 30,
		},
		// AI content filter - block deepfakes/AI-generated by default
		AIFilter: defaultAIFilterConfig(),
		// Thumbnail disk cache TTL: 24 hours by default
		ThumbnailCacheTTL: 1440,
		// Detail-page JSON-LD enrichment: off by default (extra upstream
		// request per enriched result); when enabled, cap to the top 5
		// results per engine with a 2s per-fetch budget so it can never
		// make search results feel slow (fetches run concurrently and are
		// bounded by the per-engine search deadline regardless)
		DetailEnrichment: DetailEnrichmentConfig{
			Enabled:    false,
			MaxResults: 5,
			Timeout:    2,
		},
	}
}

func defaultScheduleConfig() ScheduleConfig {
	return ScheduleConfig{
		Timezone:      "America/New_York",
		CatchUpWindow: "1h",
		Tasks: map[string]ScheduleTaskConfig{
			"ssl_renewal":       {Schedule: "0 3 * * *", Enabled: true, Timeout: "1h"},
			"geoip_update":      {Schedule: "0 3 * * 0", Enabled: true, RetryOnFail: true, RetryDelay: "1h", Timeout: "1h"},
			"blocklist_update":  {Schedule: "0 4 * * *", Enabled: true, RetryOnFail: true, RetryDelay: "1h", Timeout: "1h"},
			"security_cleanup":  {Schedule: "30 3 * * *", Enabled: true, Timeout: "1h"},
			"keyserver_retry":   {Schedule: "@every 15m", Enabled: true, Timeout: "1h"},
			"cve_update":        {Schedule: "0 5 * * *", Enabled: true, RetryOnFail: true, RetryDelay: "5m", Timeout: "1h"},
			"update_check":      {Schedule: "0 6 * * *", Enabled: true, Timeout: "1h"},
			"token_cleanup":     {Schedule: "@every 15m", Enabled: true, Timeout: "1h"},
			"ip_block_cleanup":  {Schedule: "@every 1m", Enabled: true, Timeout: "1h"},
			"log_rotation":      {Schedule: "0 0 * * *", Enabled: true, Timeout: "1h"},
			"backup_daily":      {Schedule: "0 2 * * *", Enabled: true, Timeout: "1h"},
			"backup_hourly":     {Schedule: "@hourly", Enabled: false, Timeout: "1h"},
			"disk_check":        {Schedule: "@every 5m", Enabled: true, Timeout: "1h"},
			"database_check":    {Schedule: "@every 1m", Enabled: true, Timeout: "1h"},
			"healthcheck_self":  {Schedule: "@every 5m", Enabled: true, Timeout: "1h"},
			"health_probe":      {Schedule: "@every 30s", Enabled: true, Timeout: "1h"},
			"public_ip_refresh": {Schedule: "@every 12h", Enabled: true, Timeout: "1h"},
			"tor_health":        {Schedule: "@every 10m", Enabled: true, Timeout: "1h"},
			"i2p_health":        {Schedule: "@every 10m", Enabled: true, Timeout: "1h"},
		},
	}
}

func defaultContactConfig(fqdn string) ContactConfig {
	return ContactConfig{
		Admin:    ContactRoleConfig{Email: "admin@" + fqdn, Webhooks: map[string]string{}},
		Security: ContactRoleConfig{Email: "security@" + fqdn, Webhooks: map[string]string{}},
		Abuse:    ContactRoleConfig{Webhooks: map[string]string{}},
		DPO:      DPOContactConfig{},
		General:  ContactRoleConfig{Webhooks: map[string]string{}},
	}
}

func defaultNotificationsConfig(fqdn string) NotificationsConfig {
	return NotificationsConfig{
		WebUI:         WebUINotificationsConfig{Position: "top-right", Duration: 3, WarningDuration: 5},
		DatabaseError: DatabaseErrorConfig{Enabled: true, Failures: 3, Repeat: "24h"},
		DiskLow:       DiskLowConfig{Enabled: true, ThresholdPercent: 85, Repeat: "24h"},
		Email: EmailNotificationsConfig{
			SMTP: SMTPConfig{Port: 587, TLS: "auto"},
			From: EmailFromConfig{Email: "no-reply@" + fqdn},
			Events: EmailEventsConfig{
				BackupFailed: true, SSLExpiring: true, SSLRenewalFailed: true,
				SecurityAlert: true, SchedulerError: true,
				UpdateInstalled: true, UpdateFailed: true, UpdateStaged: true,
			},
		},
	}
}

func defaultAIFilterConfig() AIFilterConfig {
	return AIFilterConfig{
		Enabled:           true,
		AllowUserOverride: true,
		Keywords: []string{
			"ai generated", "ai-generated", "ai porn", "ai-porn",
			"deepfake", "deep fake", "deep-fake",
			"ai model", "ai celebrity", "ai fake",
			"generated porn", "synthetic", "artificially generated",
			"neural network", "machine learning porn",
			"fake celebrity", "celebrity deepfake",
		},
	}
}

func defaultEnginesConfig() EnginesConfig {
	return EnginesConfig{
		UserAgent: UserAgentConfig{
			OS:             "windows",
			Version:        "11",
			Browser:        "chrome",
			BrowserVersion: "131",
		},
	}
}

// GetAppPaths returns OS-appropriate paths (delegated to paths package)
func GetAppPaths(configDir, dataDir string) *AppPaths {
	return paths.GetAppPaths(configDir, dataDir)
}

// GetDatabaseDir returns the SQLite database directory.
func GetDatabaseDir(dataDir string) string {
	return paths.GetDatabaseDir(dataDir)
}

// SQLiteDatabasePath resolves the configured SQLite URL or its default path.
func SQLiteDatabasePath(databaseURL, dataDir string) string {
	path, err := ResolveSQLiteDatabasePath(databaseURL, dataDir)
	if err != nil {
		return databaseURL
	}
	return path
}

// ResolveSQLiteDatabasePath converts a SQLite path or file URL into one
// absolute file path and rejects driver options that the open helper owns.
func ResolveSQLiteDatabasePath(databaseURL, dataDir string) (string, error) {
	defaultURL := "{data_dir}/db/server.db"
	if databaseURL == "" || databaseURL == defaultURL {
		return filepath.Abs(filepath.Join(GetDatabaseDir(dataDir), "server.db"))
	}
	value := strings.ReplaceAll(databaseURL, "{data_dir}", dataDir)
	if strings.HasPrefix(value, "file:") {
		parsed, err := url.Parse(value)
		if err != nil || parsed.Scheme != "file" || parsed.Host != "" || parsed.RawQuery != "" || parsed.ForceQuery {
			return "", fmt.Errorf("SQLite URL must be a local file URL without a query")
		}
		value = parsed.Path
	} else if strings.Contains(value, "://") || strings.Contains(value, "?") {
		return "", fmt.Errorf("SQLite path must not contain a URL scheme or query")
	}
	if !filepath.IsAbs(value) {
		value = filepath.Join(GetDatabaseDir(dataDir), value)
	}
	return filepath.Abs(filepath.Clean(value))
}

// SQLiteCachePath resolves the optional local read-cache path.
func SQLiteCachePath(cachePath, dataDir string) string {
	if cachePath == "" || cachePath == "{data_dir}/db/cache.db" {
		return filepath.Join(GetDatabaseDir(dataDir), "cache.db")
	}
	cachePath = strings.ReplaceAll(cachePath, "{data_dir}", dataDir)
	cachePath = strings.TrimPrefix(cachePath, "file:")
	cachePath, _, _ = strings.Cut(cachePath, "?")
	if !filepath.IsAbs(cachePath) && cachePath != ":memory:" {
		cachePath = filepath.Join(dataDir, cachePath)
	}
	return cachePath
}

// LoadAppConfig loads configuration from file or creates default
func LoadAppConfig(configDir, dataDir string) (*AppConfig, string, error) {
	paths := GetAppPaths(configDir, dataDir)
	dbDir := GetDatabaseDir(paths.Data)

	// Ensure directories exist per AI.md PART 8 and PART 23
	// Binary handles ALL directory creation with proper permissions
	// Permissions: root=0755, user=0700 per AI.md PART 4
	dirPerm := os.FileMode(0755)
	if os.Getuid() != 0 {
		dirPerm = 0700
	}
	for _, dir := range []string{paths.Config, paths.Data, paths.Cache, paths.Log, dbDir} {
		if err := os.MkdirAll(dir, dirPerm); err != nil {
			return nil, "", fmt.Errorf("failed to create directory %s: %w", dir, err)
		}
	}

	configPath := filepath.Join(paths.Config, "server.yml")

	// Check for .yaml migration
	yamlPath := filepath.Join(paths.Config, "server.yaml")
	if _, err := os.Stat(yamlPath); err == nil {
		if _, err := os.Stat(configPath); os.IsNotExist(err) {
			if renameErr := os.Rename(yamlPath, configPath); renameErr != nil {
				fmt.Fprintf(os.Stderr, "Warning: failed to migrate server.yaml to server.yml: %v\n", renameErr)
			} else {
				fmt.Printf("Migrated server.yaml to server.yml\n")
			}
		}
	}

	// Check if config exists
	if _, err := os.Stat(configPath); os.IsNotExist(err) {
		// Create default config
		cfg := DefaultAppConfig()
		cfg.Server.Token = ""
		cfg.Server.Security.EncryptionKey = ""
		cfg.Server.Security.EncryptionKeyVersion = 0

		// Set paths in config
		cfg.Server.SSL.CertPath = filepath.Join(paths.Config, "ssl", "certs")
		seedFirstRunEnvironment(cfg)

		if err := saveInitialServerConfig(cfg, configPath); err != nil {
			return nil, "", fmt.Errorf("failed to save default config: %w", err)
		}

	}
	legacySecrets, migrationErr := migrateConfigLayout(configPath)
	if migrationErr != nil {
		fmt.Fprintf(os.Stderr, "Warning: configuration migration skipped: %v\n", migrationErr)
	}

	// A malformed secrets file is preserved and excluded from the merge so
	// startup can continue without generating credentials over the operator's file.
	secretsPath := filepath.Join(paths.Config, "secrets.yml")
	secretsUnreadable := false
	if secretData, readErr := os.ReadFile(secretsPath); readErr == nil {
		if _, decodeErr := decodeConfigMap(secretData); decodeErr != nil {
			secretsUnreadable = true
			line := 1
			if match := regexp.MustCompile(`line\s+([0-9]+)`).FindStringSubmatch(decodeErr.Error()); len(match) == 2 {
				if parsed, parseErr := strconv.Atoi(match[1]); parseErr == nil {
					line = parsed
				}
			}
			log.Printf("ERROR: configuration file secrets.yml line %d is unreadable; credentials are unavailable until the file is repaired", line)
		}
	}

	// Load existing config
	data, dropins, overrides, err := loadMergedConfigFiles(configPath, !secretsUnreadable)
	if err != nil {
		if strings.Contains(err.Error(), "yaml:") {
			fmt.Fprintf(os.Stderr, "Warning: failed to parse %s (%v), using default configuration\n", configPath, err)
			fallback := DefaultAppConfig()
			clearGeneratedSecretDefaults(fallback)
			data, err = marshalYAML(fallback)
			dropins, overrides = nil, nil
		}
		if err != nil {
			return nil, "", fmt.Errorf("failed to load config: %w", err)
		}
	}

	// Start with defaults and overlay the file contents.
	// Per AI.md PART 5: never fail startup on invalid config - warn and use defaults.
	// Unknown or legacy keys are ignored rather than treated as fatal.
	cfg := DefaultAppConfig()
	cfg.Server.Token = ""
	cfg.Server.Security.EncryptionKey = ""
	cfg.Server.Security.EncryptionKeyVersion = 0
	cfg.Server.Metrics.Auth.Tokens = MetricsTokensConfig{}
	if err := UnmarshalConfigYAML(data, cfg); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: failed to parse %s (%v), using default configuration\n", configPath, err)
		cfg = DefaultAppConfig()
		clearGeneratedSecretDefaults(cfg)
	}
	if !secretsUnreadable {
		cfg.LegacyAppSecrets = legacySecrets
	}
	cfg.SecretsUnreadable = secretsUnreadable
	if secretsUnreadable {
		clearUnavailableConfigSecrets(cfg)
	}
	if cfg.Server.Backup.EncryptionPassword == "********" {
		cfg.Server.Backup.EncryptionPassword = ""
	}
	if !secretsUnreadable && len(cfg.LegacyAppSecrets) == 0 {
		cfg.LegacyAppSecrets = readLegacySecretsFromBackup(configPath)
	}
	if !secretsUnreadable {
		if err := ensureGeneratedConfigSecrets(paths.Config, cfg); err != nil {
			return nil, "", fmt.Errorf("ensure generated config secrets: %w", err)
		}
	}
	credentialFiles := append([]string{configPath}, dropins...)
	if _, err := os.Stat(secretsPath); err == nil && !secretsUnreadable {
		credentialFiles = append(credentialFiles, secretsPath)
	}
	if !secretsUnreadable {
		if err := persistEncryptedCredentials(credentialFiles, cfg.Server.Security.EncryptionKey); err != nil {
			return nil, "", fmt.Errorf("protect encrypted credentials: %w", err)
		}
	}
	for name, value := range cfg.Server.SSL.LetsEncrypt.DNSCredentials {
		if secretsUnreadable {
			cfg.Server.SSL.LetsEncrypt.DNSCredentials[name] = ""
			continue
		}
		plain, decryptErr := decryptDNSCredential(value, cfg.Server.Security.EncryptionKey)
		if decryptErr != nil {
			return nil, "", fmt.Errorf("decrypt DNS credential %s: %w", name, decryptErr)
		}
		cfg.Server.SSL.LetsEncrypt.DNSCredentials[name] = plain
	}
	backupPassword, backupPasswordErr := "", error(nil)
	if !secretsUnreadable {
		backupPassword, backupPasswordErr = decryptDNSCredential(cfg.Server.Backup.EncryptionPassword, cfg.Server.Security.EncryptionKey)
	}
	if backupPasswordErr != nil {
		fmt.Fprintln(os.Stderr, "WARN: backup.password_unreadable: scheduled backups are disabled until the configured encryption key is restored")
		cfg.Server.Backup.EncryptionPassword = ""
		cfg.Server.Backup.PasswordUnreadable = true
	} else {
		cfg.Server.Backup.EncryptionPassword = backupPassword
	}

	// Validate and fix invalid config values per AI.md PART 12
	validateConfig(cfg)
	logConfigSources(dropins, overrides, cfg.Server.Mode == "debug")

	databaseDriver := strings.ToLower(strings.TrimSpace(cfg.Server.Database.Driver))
	if databaseDriver == "" || databaseDriver == "sqlite" || databaseDriver == "sqlite2" || databaseDriver == "sqlite3" {
		resolvedPath, err := ResolveSQLiteDatabasePath(cfg.Server.Database.URL, paths.Data)
		if err != nil {
			return nil, "", fmt.Errorf("invalid server.database.url: %w", err)
		}
		cfg.Server.Database.URL = resolvedPath
	}
	cfg.Server.Database.Cache.Path = SQLiteCachePath(cfg.Server.Database.Cache.Path, paths.Data)

	validateUpdateChannel(&cfg.Server.Update, DefaultAppConfig().Server.Update)
	validateRestoreConfig(&cfg.Server.Restore, DefaultRestoreConfig())

	return cfg, configPath, nil
}

// IsValidOperatorToken reports whether a configured operator token has the
// required public prefix and 32-character base62 secret.
func IsValidOperatorToken(token string) bool {
	if len(token) != len("adm_")+32 || !strings.HasPrefix(token, "adm_") {
		return false
	}
	for _, char := range token[len("adm_"):] {
		switch {
		case char >= '0' && char <= '9':
		case char >= 'A' && char <= 'Z':
		case char >= 'a' && char <= 'z':
		default:
			return false
		}
	}
	return true
}

func clearGeneratedSecretDefaults(cfg *AppConfig) {
	if cfg == nil {
		return
	}
	cfg.Server.Token = ""
	cfg.Server.Security.EncryptionKey = ""
	cfg.Server.Security.EncryptionKeyVersion = 0
	cfg.Server.Metrics.Auth.Tokens = MetricsTokensConfig{}
}

func clearUnavailableConfigSecrets(cfg *AppConfig) {
	clearGeneratedSecretDefaults(cfg)
	cfg.Server.Pages.Contact.CaptchaSecretKey = ""
	cfg.Server.Notifications.Email.SMTP.Password = ""
	cfg.Server.Contact.Admin.Webhooks = nil
	cfg.Server.Contact.Security.Webhooks = nil
	cfg.Server.Contact.Abuse.Webhooks = nil
	cfg.Server.Contact.General.Webhooks = nil
	cfg.Server.Database.Token = ""
	cfg.Server.Database.URL = removeConnectionCredentials(cfg.Server.Database.URL)
	cfg.Server.Cache.Username = ""
	cfg.Server.Cache.Password = ""
	cfg.Server.Cache.URL = removeConnectionCredentials(cfg.Server.Cache.URL)
	cfg.Server.Logs.Remote.Loki.Auth.BearerToken = ""
	cfg.Server.Logs.Remote.Loki.Auth.Username = ""
	cfg.Server.Logs.Remote.Loki.Auth.Password = ""
	cfg.Server.SSL.LetsEncrypt.DNSCredentials = nil
	cfg.Server.Backup.EncryptionPassword = ""
	cfg.Server.Backup.PasswordUnreadable = true
	cfg.Data.CVE.APIKey = ""
}

func removeConnectionCredentials(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	parsed.User = nil
	query := parsed.Query()
	for key := range query {
		lowerKey := strings.ToLower(key)
		if lowerKey == "pwd" || lowerKey == "jwt" || strings.Contains(lowerKey, "token") || strings.Contains(lowerKey, "password") || strings.Contains(lowerKey, "secret") || strings.Contains(lowerKey, "key") || strings.Contains(lowerKey, "auth") {
			query.Del(key)
		}
	}
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

// PeekServerListenConfig reads listen settings from the same merged server.yml
// and yaml.d configuration used by the full loader. It is safe for early
// startup address selection and intentionally returns empty values on error.
func PeekServerListenConfig(configPath string) (address, port string) {
	address, port, _ = PeekServerStartupConfig(configPath)
	return address, port
}

// ServerStartupPeek contains only settings permitted during early startup.
type ServerStartupPeek struct {
	Address       string
	Port          string
	Daemonize     bool
	PIDFile       bool
	PIDFileSet    bool
	AuditGroup    string
	AuditFilename string
}

// PeekServerStartupSettings reads only permitted early-startup settings from
// the merged server configuration before loading the complete application config.
func PeekServerStartupSettings(configPath string) ServerStartupPeek {
	var settings ServerStartupPeek
	data, _, _, err := loadMergedConfigFiles(configPath, false)
	if err != nil {
		return settings
	}
	var document yaml.Node
	if yaml.Unmarshal(data, &document) != nil || len(document.Content) == 0 {
		return settings
	}
	lookup := func(node *yaml.Node, key string) *yaml.Node {
		if node == nil || node.Kind != yaml.MappingNode {
			return nil
		}
		for i := 0; i+1 < len(node.Content); i += 2 {
			if node.Content[i].Value == key {
				return node.Content[i+1]
			}
		}
		return nil
	}
	serverNode := lookup(document.Content[0], "server")
	if serverNode == nil || serverNode.Kind != yaml.MappingNode {
		return settings
	}
	if value := lookup(serverNode, "address"); value != nil && value.Kind == yaml.ScalarNode {
		settings.Address = value.Value
	}
	if value := lookup(serverNode, "port"); value != nil && value.Kind == yaml.ScalarNode {
		settings.Port = value.Value
	}
	if value := lookup(serverNode, "daemonize"); value != nil && value.Kind == yaml.ScalarNode {
		settings.Daemonize = strings.EqualFold(value.Value, "true")
	}
	if value := lookup(serverNode, "pidfile"); value != nil && value.Kind == yaml.ScalarNode {
		if parsed, parseErr := strconv.ParseBool(value.Value); parseErr == nil {
			settings.PIDFile = parsed
			settings.PIDFileSet = true
		}
	}
	logsNode := lookup(serverNode, "logs")
	auditNode := lookup(logsNode, "audit")
	if value := lookup(auditNode, "group"); value != nil && value.Kind == yaml.ScalarNode {
		if validAuditLogGroupName(value.Value) {
			settings.AuditGroup = value.Value
		}
	}
	settings.AuditFilename = "audit.log"
	if value := lookup(auditNode, "filename"); value != nil && value.Kind == yaml.ScalarNode {
		if validAuditLogFilename(value.Value) {
			settings.AuditFilename = value.Value
		}
	}
	return settings
}

// PeekServerStartupConfig preserves the legacy early startup peek API.
func PeekServerStartupConfig(configPath string) (address, port string, daemonize bool) {
	settings := PeekServerStartupSettings(configPath)
	return settings.Address, settings.Port, settings.Daemonize
}

func loadMergedConfig(configPath string) ([]byte, []string, []string, error) {
	return loadMergedConfigFiles(configPath, true)
}

func loadMergedConfigFiles(configPath string, includeSecrets bool) ([]byte, []string, []string, error) {
	baseInfo, err := os.Stat(configPath)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("inspect %s: %w", configPath, err)
	}
	if !baseInfo.Mode().IsRegular() {
		return nil, nil, nil, fmt.Errorf("%s must be a regular file", configPath)
	}
	if baseInfo.Mode().Perm() != 0600 {
		if err := os.Chmod(configPath, 0600); err != nil {
			if baseInfo.Mode().Perm()&0022 != 0 {
				return nil, nil, nil, fmt.Errorf("secure %s: group/world-writable mode cannot be repaired: %w", configPath, err)
			}
			log.Printf("config: using read-only %s without changing mode %04o: %v", configPath, baseInfo.Mode().Perm(), err)
		} else if refreshed, statErr := os.Stat(configPath); statErr == nil {
			if refreshed.Mode().Perm() != 0600 {
				return nil, nil, nil, fmt.Errorf("verify secured %s: expected mode 0600, got %04o", configPath, refreshed.Mode().Perm())
			}
		} else {
			return nil, nil, nil, fmt.Errorf("verify secured %s: %w", configPath, statErr)
		}
	}
	baseData, err := os.ReadFile(configPath)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("read %s: %w", configPath, err)
	}
	var merged yaml.Node
	if err := yaml.Unmarshal(baseData, &merged); err != nil {
		return nil, nil, nil, fmt.Errorf("%s: %w", configPath, err)
	}
	baseInfo, statErr := os.Stat(configPath)
	if statErr != nil {
		return nil, nil, nil, fmt.Errorf("inspect %s: %w", configPath, statErr)
	}
	if len(merged.Content) > 0 && yamlNodeHasSecrets(merged.Content[0]) && baseInfo.Mode().Perm()&0077 != 0 {
		return nil, nil, nil, fmt.Errorf("%s contains secrets and must have mode 0600", configPath)
	}
	if len(merged.Content) == 0 {
		return nil, nil, nil, fmt.Errorf("%s: empty YAML document", configPath)
	}
	if err := validateYAMLNode(merged.Content[0], configPath, ""); err != nil {
		return nil, nil, nil, err
	}
	dropDir := filepath.Join(filepath.Dir(configPath), "yaml.d")
	dropInfo, err := os.Lstat(dropDir)
	if errors.Is(err, os.ErrNotExist) {
		if includeSecrets {
			if err := mergeSecretsFile(&merged, filepath.Join(filepath.Dir(configPath), "secrets.yml")); err != nil {
				return nil, nil, nil, err
			}
		}
		encoded, marshalErr := marshalYAML(&merged)
		return encoded, nil, nil, marshalErr
	}
	if err != nil {
		return nil, nil, nil, fmt.Errorf("inspect %s: %w", dropDir, err)
	}
	if dropInfo.Mode()&os.ModeSymlink != 0 || !dropInfo.IsDir() {
		return nil, nil, nil, fmt.Errorf("%s must be a real directory", dropDir)
	}
	if dropInfo.Mode().Perm() != 0700 {
		if err := os.Chmod(dropDir, 0700); err != nil {
			return nil, nil, nil, fmt.Errorf("secure %s: %w", dropDir, err)
		}
	}
	entries, err := os.ReadDir(dropDir)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("read %s: %w", dropDir, err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	var loaded []string
	overriddenBy := make(map[string]string)
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || (!strings.HasSuffix(name, ".yml") && !strings.HasSuffix(name, ".yaml")) || strings.HasSuffix(name, ".bak") || strings.HasSuffix(name, "~") || strings.HasSuffix(name, ".orig") {
			continue
		}
		file := filepath.Join(dropDir, name)
		info, infoErr := os.Lstat(file)
		if infoErr != nil {
			return nil, nil, nil, fmt.Errorf("inspect %s: %w", file, infoErr)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			target, evalErr := filepath.EvalSymlinks(file)
			if evalErr != nil {
				return nil, nil, nil, fmt.Errorf("resolve %s: %w", file, evalErr)
			}
			rel, relErr := filepath.Rel(dropDir, target)
			if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return nil, nil, nil, fmt.Errorf("%s symlink target must stay inside yaml.d", file)
			}
			info, infoErr = os.Stat(file)
			if infoErr != nil {
				return nil, nil, nil, fmt.Errorf("inspect %s target: %w", file, infoErr)
			}
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if info.Mode().Perm() != 0600 {
			if chmodErr := os.Chmod(file, 0600); chmodErr != nil {
				if info.Mode().Perm()&0022 != 0 {
					log.Printf("config: ignoring group/world-writable %s because mode 0600 could not be set: %v", file, chmodErr)
					continue
				}
				log.Printf("config: using read-only %s without changing mode %04o: %v", file, info.Mode().Perm(), chmodErr)
			}
			if refreshed, statErr := os.Stat(file); statErr == nil {
				info = refreshed
			} else {
				log.Printf("config: ignoring %s because its mode could not be verified: %v", file, statErr)
				continue
			}
		}
		if info.Mode().Perm()&0022 != 0 {
			log.Printf("config: ignoring group/world-writable drop-in %s", file)
			continue
		}
		data, readErr := os.ReadFile(file)
		if readErr != nil {
			return nil, nil, nil, fmt.Errorf("read %s: %w", file, readErr)
		}
		var overlay yaml.Node
		if decodeErr := yaml.Unmarshal(data, &overlay); decodeErr != nil {
			return nil, nil, nil, fmt.Errorf("%s: %w", file, decodeErr)
		}
		if len(overlay.Content) == 0 {
			return nil, nil, nil, fmt.Errorf("%s: empty YAML document", file)
		}
		if validateErr := validateYAMLNode(overlay.Content[0], file, ""); validateErr != nil {
			return nil, nil, nil, validateErr
		}
		if yamlNodeHasSecrets(overlay.Content[0]) && info.Mode().Perm()&0077 != 0 {
			return nil, nil, nil, fmt.Errorf("%s contains secrets and must have mode 0600", file)
		}
		var fileOverrides []string
		collectYAMLOverrides(merged.Content[0], overlay.Content[0], "", &fileOverrides)
		for _, key := range fileOverrides {
			overriddenBy[key] = filepath.Base(file)
		}
		mergeYAMLNodes(merged.Content[0], overlay.Content[0])
		loaded = append(loaded, file)
	}
	if includeSecrets {
		if err := mergeSecretsFile(&merged, filepath.Join(filepath.Dir(configPath), "secrets.yml")); err != nil {
			return nil, nil, nil, err
		}
	}
	encoded, err := marshalYAML(&merged)
	keys := make([]string, 0, len(overriddenBy))
	for key := range overriddenBy {
		keys = append(keys, key+" ("+overriddenBy[key]+")")
	}
	sort.Strings(keys)
	return encoded, loaded, keys, err
}

func mergeSecretsFile(merged *yaml.Node, secretsPath string) error {
	linkInfo, linkErr := os.Lstat(secretsPath)
	if errors.Is(linkErr, os.ErrNotExist) {
		return nil
	}
	if linkErr != nil {
		return fmt.Errorf("inspect secrets.yml: %w", linkErr)
	}
	if linkInfo.Mode()&os.ModeSymlink != 0 || !linkInfo.Mode().IsRegular() {
		return fmt.Errorf("secrets.yml must be a regular file")
	}
	data, err := os.ReadFile(secretsPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read secrets.yml: %w", err)
	}
	info, err := os.Stat(secretsPath)
	if err != nil {
		return fmt.Errorf("inspect secrets.yml: %w", err)
	}
	if info.Mode().Perm() != 0600 {
		if chmodErr := os.Chmod(secretsPath, 0600); chmodErr != nil {
			return fmt.Errorf("secrets.yml must have mode 0600: %w", chmodErr)
		}
	}
	var overlay yaml.Node
	if err := yaml.Unmarshal(data, &overlay); err != nil {
		return fmt.Errorf("parse secrets.yml: %w", err)
	}
	if len(overlay.Content) == 0 {
		return fmt.Errorf("secrets.yml: empty YAML document")
	}
	if err := validateYAMLNode(overlay.Content[0], secretsPath, ""); err != nil {
		return err
	}
	if merged == nil || len(merged.Content) == 0 {
		return fmt.Errorf("merged configuration is empty")
	}
	mergeYAMLNodes(merged.Content[0], overlay.Content[0])
	return nil
}

func yamlNodeHasSecrets(node *yaml.Node) bool {
	if node.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(node.Content); i += 2 {
			key := strings.ToLower(node.Content[i].Value)
			if key == "dns_credentials" {
				credentials := node.Content[i+1]
				if credentials.Kind == yaml.MappingNode {
					for j := 1; j < len(credentials.Content); j += 2 {
						if strings.HasPrefix(credentials.Content[j].Value, "enc:v1:") {
							return true
						}
					}
				}
				continue
			}
			if strings.Contains(key, "token") || strings.Contains(key, "secret") || strings.Contains(key, "password") || strings.Contains(key, "private_key") || strings.Contains(key, "encryption_key") || strings.Contains(key, "api_key") {
				return true
			}
			if yamlNodeHasSecrets(node.Content[i+1]) {
				return true
			}
		}
	}
	for _, child := range node.Content {
		if child.Kind == yaml.SequenceNode && yamlNodeHasSecrets(child) {
			return true
		}
		if child.Kind == yaml.MappingNode && node.Kind != yaml.MappingNode && yamlNodeHasSecrets(child) {
			return true
		}
	}
	return false
}

func validateYAMLNode(node *yaml.Node, file, key string) error {
	if node.Tag == "!!null" {
		return fmt.Errorf("%s:%d: explicit null is not allowed at %s", file, node.Line, key)
	}
	if node.Kind == yaml.MappingNode {
		seen := make(map[string]bool, len(node.Content)/2)
		for i := 0; i+1 < len(node.Content); i += 2 {
			name := node.Content[i].Value
			childKey := name
			if key != "" {
				childKey = key + "." + name
			}
			if seen[name] {
				return fmt.Errorf("%s:%d: duplicate key %s", file, node.Content[i].Line, childKey)
			}
			seen[name] = true
			if err := validateYAMLNode(node.Content[i+1], file, childKey); err != nil {
				return err
			}
		}
	}
	for _, child := range node.Content {
		if child.Kind != yaml.MappingNode && child.Kind != yaml.SequenceNode {
			continue
		}
		if err := validateYAMLNode(child, file, key); err != nil {
			return err
		}
	}
	return nil
}

func mergeYAMLNodes(base, overlay *yaml.Node) {
	if base.Kind != yaml.MappingNode || overlay.Kind != yaml.MappingNode {
		*base = *overlay
		return
	}
	for i := 0; i+1 < len(overlay.Content); i += 2 {
		key, value := overlay.Content[i], overlay.Content[i+1]
		found := -1
		for j := 0; j+1 < len(base.Content); j += 2 {
			if base.Content[j].Value == key.Value {
				found = j + 1
				break
			}
		}
		if found < 0 {
			base.Content = append(base.Content, key, value)
		} else if base.Content[found].Kind == yaml.MappingNode && value.Kind == yaml.MappingNode {
			mergeYAMLNodes(base.Content[found], value)
		} else {
			base.Content[found] = value
		}
	}
}

func collectYAMLOverrides(base, overlay *yaml.Node, prefix string, output *[]string) {
	if base.Kind != yaml.MappingNode || overlay.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(overlay.Content); i += 2 {
		key, value := overlay.Content[i], overlay.Content[i+1]
		path := key.Value
		if prefix != "" {
			path = prefix + "." + path
		}
		for j := 0; j+1 < len(base.Content); j += 2 {
			if base.Content[j].Value == key.Value {
				if base.Content[j+1].Kind == yaml.MappingNode && value.Kind == yaml.MappingNode {
					collectYAMLOverrides(base.Content[j+1], value, path, output)
				} else {
					*output = append(*output, path)
				}
				break
			}
		}
	}
}

// validateConfig validates all config values, replacing invalid with defaults per AI.md PART 12
// Rule: If config setting is invalid, warn and replace with default. Never fail startup.
func validateConfig(cfg *AppConfig) {
	defaults := DefaultAppConfig()
	validateI18NConfig(&cfg.Server.I18N, defaults.Server.I18N)
	validateDataConfig(&cfg.Data, defaults.Data)
	activeRequests := &cfg.Server.Limits.MaxActiveRequests
	if activeRequests.Present && (activeRequests.Invalid || activeRequests.Value < 1 || activeRequests.Value > 65536) {
		fmt.Fprintf(os.Stderr, "Warning: invalid server.limits.max_active_requests, using CPU-scaled default %d\n", DefaultMaxActiveRequests())
		*activeRequests = OptionalInt{Value: DefaultMaxActiveRequests(), Present: true}
	}
	validateDatabaseConfig(&cfg.Server.Database, defaults.Server.Database)
	validateMetricsConfig(&cfg.Server.Metrics, defaults.Server.Metrics)
	validateRemoteLogsConfig(&cfg.Server.Logs.Remote, defaults.Server.Logs.Remote)
	validateLLMSConfig(&cfg.Web.LLMS)
	if cfg.Web.Reports.RateLimitPerMinute <= 0 {
		fmt.Fprintf(os.Stderr, "Warning: invalid web.reports.rate_limit_per_minute, using default %d\n", defaults.Web.Reports.RateLimitPerMinute)
		cfg.Web.Reports.RateLimitPerMinute = defaults.Web.Reports.RateLimitPerMinute
	}
	if cfg.Web.Reports.RateLimitPerIPBurst <= 0 {
		fmt.Fprintf(os.Stderr, "Warning: invalid web.reports.rate_limit_per_ip_burst, using default %d\n", defaults.Web.Reports.RateLimitPerIPBurst)
		cfg.Web.Reports.RateLimitPerIPBurst = defaults.Web.Reports.RateLimitPerIPBurst
	}
	validateWebUINotifications(&cfg.Server.Notifications.WebUI, defaults.Server.Notifications.WebUI)
	accent := strings.TrimSpace(cfg.Web.UI.Accent)
	if accent != "" && !regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`).MatchString(accent) {
		fmt.Fprintln(os.Stderr, "Warning: invalid web.ui.accent; using the built-in theme accent")
		accent = ""
	}
	cfg.Web.UI.Accent = accent
	if !cfg.Server.Privacy.Consent.ShowUntilAcknowledged {
		fmt.Fprintln(os.Stderr, "Warning: server.privacy.consent.show_until_acknowledged must remain true; resetting to true")
		cfg.Server.Privacy.Consent.ShowUntilAcknowledged = true
	}
	if cfg.Server.Privacy.Consent.PreferencesText == "" {
		cfg.Server.Privacy.Consent.PreferencesText = defaults.Server.Privacy.Consent.PreferencesText
	}
	validateTorConfig(&cfg.Server.Tor, defaults.Server.Tor)
	validateI2PConfig(&cfg.Server.I2P, defaults.Server.I2P)
	validateGeoIPConfig(&cfg.Server.GeoIP, defaults.Server.GeoIP)
	validateBlocklistsConfig(&cfg.Server.Security.Blocklists, defaults.Server.Security.Blocklists)
	validateUpdateChannel(&cfg.Server.Update, defaults.Server.Update)
	validatePGPKeyservers(cfg)
	validateIPSecurityConfig(&cfg.Server.Security)
	if err := ValidateTracking(&cfg.Server.Tracking); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: invalid tracking configuration: %v; analytics disabled\n", err)
		cfg.Server.Tracking = defaults.Server.Tracking
	}
	validateContactCaptcha(&cfg.Server.Pages.Contact, defaults.Server.Pages.Contact)
	if cfg.Server.SEO.Feed.MaxItems < 1 || cfg.Server.SEO.Feed.MaxItems > 200 {
		fmt.Fprintf(os.Stderr, "Warning: invalid seo.feed.max_items %d, using default %d\n", cfg.Server.SEO.Feed.MaxItems, defaults.Server.SEO.Feed.MaxItems)
		cfg.Server.SEO.Feed.MaxItems = defaults.Server.SEO.Feed.MaxItems
	}
	validateSEOOptions(&cfg.Server.SEO, defaults.Server.SEO)

	// Validate port (invalid values use the configured random default per PART 5).
	if strings.TrimSpace(cfg.Server.Port) == "" {
		fmt.Fprintf(os.Stderr, "Warning: invalid empty server.port, using default %s\n", defaults.Server.Port)
		cfg.Server.Port = defaults.Server.Port
	} else {
		// Parse port(s) - could be "8080" or "8080,8443"
		ports := strings.Split(cfg.Server.Port, ",")
		for _, p := range ports {
			port := strings.TrimSpace(p)
			if port == "" {
				continue
			}
			portNum, err := strconv.Atoi(port)
			if err != nil || portNum < 1 || portNum > 65535 {
				randomPort := findUnusedPort()
				fmt.Fprintf(os.Stderr, "Warning: invalid port %s, using random port %d\n", port, randomPort)
				cfg.Server.Port = fmt.Sprintf("%d", randomPort)
				break
			}
		}
	}

	// Validate mode per AI.md PART 6 Mode Shortcuts.
	// Accepted: production (prod), development (dev, devel), debug.
	// Shortcuts normalize to the canonical name; "debug" is preserved because
	// it also defaults the debug flag on (PART 6).
	if cfg.Server.Mode != "" {
		switch strings.ToLower(cfg.Server.Mode) {
		case "prod", "production":
			cfg.Server.Mode = "production"
		case "dev", "devel", "development":
			cfg.Server.Mode = "development"
		case "debug":
			cfg.Server.Mode = "debug"
		default:
			fmt.Fprintf(os.Stderr, "Warning: invalid mode %q, using default %q\n", cfg.Server.Mode, defaults.Server.Mode)
			cfg.Server.Mode = defaults.Server.Mode
		}
	}

	// Validate API version (must be non-empty, lowercase "v" + digits, per PART 14)
	if !apiVersionPattern.MatchString(cfg.Server.APIVersion) {
		fmt.Fprintf(os.Stderr, "Warning: invalid api_version %q, using default %q\n", cfg.Server.APIVersion, defaults.Server.APIVersion)
		cfg.Server.APIVersion = defaults.Server.APIVersion
	}

	for name, pair := range map[string]*RateLimitClassConfig{"read": &cfg.Server.RateLimit.Read, "write": &cfg.Server.RateLimit.Write, "health": &cfg.Server.RateLimit.Health, "strict": &cfg.Server.RateLimit.Strict, "auth_failures": &cfg.Server.RateLimit.AuthFailures} {
		fallback := defaults.Server.RateLimit.Read
		switch name {
		case "write":
			fallback = defaults.Server.RateLimit.Write
		case "health":
			fallback = defaults.Server.RateLimit.Health
		case "strict":
			fallback = defaults.Server.RateLimit.Strict
		case "auth_failures":
			fallback = defaults.Server.RateLimit.AuthFailures
		}
		if pair.Requests <= 0 {
			fmt.Fprintf(os.Stderr, "Warning: invalid rate_limit.%s.requests, using default %d\n", name, fallback.Requests)
			pair.Requests = fallback.Requests
		}
		if pair.Window < 1 || pair.Window > 86400 {
			fmt.Fprintf(os.Stderr, "Warning: invalid rate_limit.%s.window, using default %d\n", name, fallback.Window)
			pair.Window = fallback.Window
		}
	}
	if cfg.Server.RateLimit.GlobalBurst <= 0 {
		fmt.Fprintf(os.Stderr, "Warning: invalid rate_limit.global_burst, using default %d\n", defaults.Server.RateLimit.GlobalBurst)
		cfg.Server.RateLimit.GlobalBurst = defaults.Server.RateLimit.GlobalBurst
	}

	// Validate SSL settings
	if cfg.Server.SSL.Enabled && cfg.Server.SSL.LetsEncrypt.Enabled {
		if cfg.Server.SSL.LetsEncrypt.Email == "" {
			fmt.Fprintf(os.Stderr, "Warning: SSL Let's Encrypt enabled but no email configured\n")
		}
	}

	// Validate session same_site (must be strict, lax, or none)
	sameSite := strings.ToLower(cfg.Server.Session.SameSite)
	if sameSite != "" && sameSite != "strict" && sameSite != "lax" && sameSite != "none" {
		fmt.Fprintf(os.Stderr, "Warning: invalid session.same_site %q, using default 'strict'\n", cfg.Server.Session.SameSite)
		cfg.Server.Session.SameSite = "strict"
	}

	// Validate compression level (1-9)
	if cfg.Server.Compression.Level < 0 || cfg.Server.Compression.Level > 9 {
		fmt.Fprintf(os.Stderr, "Warning: invalid compression.level %d, using default 5\n", cfg.Server.Compression.Level)
		cfg.Server.Compression.Level = 5
	}

	validateCORS(&cfg.Server.CORS, defaults.Server.CORS)
	for _, field := range sanitizeSEOVerification(&cfg.Server.SEO.Verification) {
		fmt.Fprintf(os.Stderr, "Warning: invalid %s value; omitting it from rendered SEO metadata\n", field)
	}
	if cfg.Server.SEO.Sitemap.MaxURLs < 1 || cfg.Server.SEO.Sitemap.MaxURLs > 50000 {
		fmt.Fprintf(os.Stderr, "Warning: invalid seo.sitemap.max_urls %d, using default %d\n", cfg.Server.SEO.Sitemap.MaxURLs, defaults.Server.SEO.Sitemap.MaxURLs)
		cfg.Server.SEO.Sitemap.MaxURLs = defaults.Server.SEO.Sitemap.MaxURLs
	}

	// Enforce audit log format as JSON only per AI.md PART 11
	// "audit: format: json only (text not supported for audit - must be machine-parseable)"
	if cfg.Server.Logs.Audit.Format != "" && cfg.Server.Logs.Audit.Format != "json" {
		fmt.Fprintf(os.Stderr, "Warning: audit log format must be 'json', ignoring %q\n", cfg.Server.Logs.Audit.Format)
		cfg.Server.Logs.Audit.Format = "json"
	}
	if !validAuditLogFilename(cfg.Server.Logs.Audit.Filename) {
		fmt.Fprintf(os.Stderr, "Warning: invalid audit log filename %q, using default audit.log\n", cfg.Server.Logs.Audit.Filename)
		cfg.Server.Logs.Audit.Filename = "audit.log"
	}
	if group := cfg.Server.Logs.Audit.Group; group != "" && !validAuditLogGroupName(group) {
		fmt.Fprintf(os.Stderr, "Warning: invalid audit log group %q, ignoring it\n", group)
		cfg.Server.Logs.Audit.Group = ""
	}

	// Validate backup retention settings (warn, don't error - server must start) per AI.md PART 21
	validateBackupRetention(cfg)
	if cfg.Server.Security.Reports.RetentionDays < 1 {
		fmt.Fprintf(os.Stderr, "Warning: invalid server.security.reports.retention_days %d, using default %d\n", cfg.Server.Security.Reports.RetentionDays, defaults.Server.Security.Reports.RetentionDays)
		cfg.Server.Security.Reports.RetentionDays = defaults.Server.Security.Reports.RetentionDays
	}
	validateMaintenanceConfig(&cfg.Server.Maintenance, defaults.Server.Maintenance)
	validateRestoreConfig(&cfg.Server.Restore, defaults.Server.Restore)
}

func validAuditLogFilename(name string) bool {
	if len(name) < 1 || len(name) > 64 || filepath.Base(name) != name {
		return false
	}
	for i, char := range name {
		letter := char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z'
		digit := char >= '0' && char <= '9'
		valid := letter || digit || char == '.' || char == '_' || char == '-'
		if !valid || (i == 0 && !letter && !digit) {
			return false
		}
	}
	return true
}

func validAuditLogGroupName(name string) bool {
	if len(name) < 1 || len(name) > 32 {
		return false
	}
	for i, char := range name {
		letter := char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z'
		digit := char >= '0' && char <= '9'
		valid := letter || digit || char == '_' || char == '-'
		if !valid || (i == 0 && !letter && char != '_') {
			return false
		}
	}
	return true
}

func validateMetricsConfig(cfg *MetricsConfig, defaults MetricsConfig) {
	if cfg == nil {
		return
	}
	if !validMetricBuckets(cfg.DurationBuckets) {
		fmt.Fprintln(os.Stderr, "Warning: invalid server.metrics.duration_buckets; using defaults")
		cfg.DurationBuckets = append([]float64(nil), defaults.DurationBuckets...)
	}
	if !validMetricBuckets(cfg.SizeBuckets) {
		fmt.Fprintln(os.Stderr, "Warning: invalid server.metrics.size_buckets; using defaults")
		cfg.SizeBuckets = append([]float64(nil), defaults.SizeBuckets...)
	}
}

func validMetricBuckets(buckets []float64) bool {
	if len(buckets) == 0 {
		return false
	}
	for i, bucket := range buckets {
		if bucket <= 0 || math.IsNaN(bucket) || math.IsInf(bucket, 0) || i > 0 && bucket <= buckets[i-1] {
			return false
		}
	}
	return true
}

func validateI18NConfig(cfg *I18NConfig, defaults I18NConfig) {
	validLanguages := make([]string, 0, len(cfg.AvailableLanguages))
	seen := make(map[string]struct{}, len(cfg.AvailableLanguages))
	for _, language := range cfg.AvailableLanguages {
		language = strings.ToLower(strings.TrimSpace(language))
		if _, ok := i18n.LocaleInfoFor(language); !ok {
			fmt.Fprintf(os.Stderr, "Warning: invalid server.i18n.available_languages entry %q; using defaults\n", language)
			cfg.AvailableLanguages = append([]string(nil), defaults.AvailableLanguages...)
			validLanguages = nil
			break
		}
		if _, ok := seen[language]; !ok {
			seen[language] = struct{}{}
			validLanguages = append(validLanguages, language)
		}
	}
	if validLanguages != nil {
		cfg.AvailableLanguages = validLanguages
	}
	requiredLanguages := []string{"en", "es", "fr", "de", "it", "ar"}
	enabled := make(map[string]struct{}, len(cfg.AvailableLanguages))
	for _, language := range cfg.AvailableLanguages {
		enabled[language] = struct{}{}
	}
	for _, language := range requiredLanguages {
		if _, ok := enabled[language]; !ok {
			fmt.Fprintln(os.Stderr, "Warning: server.i18n.available_languages must include the six required locales; using defaults")
			cfg.AvailableLanguages = append([]string(nil), defaults.AvailableLanguages...)
			break
		}
	}
	defaultLanguage := strings.ToLower(strings.TrimSpace(cfg.DefaultLanguage))
	if _, ok := i18n.LocaleInfoFor(defaultLanguage); !ok {
		fmt.Fprintln(os.Stderr, "Warning: invalid server.i18n.default_language; using en")
		defaultLanguage = defaults.DefaultLanguage
	}
	if len(cfg.AvailableLanguages) == 0 {
		cfg.AvailableLanguages = append([]string(nil), defaults.AvailableLanguages...)
	}
	defaultEnabled := false
	for _, language := range cfg.AvailableLanguages {
		if language == defaultLanguage {
			defaultEnabled = true
			break
		}
	}
	if !defaultEnabled {
		fmt.Fprintln(os.Stderr, "Warning: server.i18n.default_language is not enabled; using en")
		defaultLanguage = defaults.DefaultLanguage
		cfg.AvailableLanguages = append([]string(nil), defaults.AvailableLanguages...)
	}
	cfg.DefaultLanguage = defaultLanguage
}

func validateRemoteLogsConfig(remote *RemoteLogsConfig, defaults RemoteLogsConfig) {
	if remote == nil {
		return
	}
	if remote.Loki.Enabled {
		parsed, err := url.Parse(strings.TrimSpace(remote.Loki.PushURL))
		invalid := err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.User != nil || !strings.HasSuffix(parsed.Path, "/loki/api/v1/push") || hasCredentialQuery(parsed)
		interval, intervalErr := time.ParseDuration(remote.Loki.FlushInterval)
		invalid = invalid || remote.Loki.BatchSize < 1 || remote.Loki.BatchSize > 10000 || remote.Loki.QueueCapacity < remote.Loki.BatchSize || remote.Loki.QueueCapacity > 100000 || intervalErr != nil || interval < 100*time.Millisecond || interval > time.Minute
		switch remote.Loki.Auth.Type {
		case "", "none":
		case "bearer":
			invalid = invalid || remote.Loki.Auth.BearerToken == "" || strings.ContainsAny(remote.Loki.Auth.BearerToken, "\r\n")
		case "basic":
			invalid = invalid || remote.Loki.Auth.Username == "" || remote.Loki.Auth.Password == "" || strings.ContainsAny(remote.Loki.Auth.Username+remote.Loki.Auth.Password, "\r\n")
		default:
			invalid = true
		}
		for key, value := range remote.Loki.Labels {
			if (key != "service" && key != "environment") || len(key) == 0 || len(value) > 128 || strings.ContainsAny(value, "\r\n") {
				invalid = true
			}
		}
		if invalid {
			fmt.Fprintln(os.Stderr, "Warning: invalid server.logs.remote.loki setting; using disabled defaults")
			remote.Loki = defaults.Loki
		}
	}
	if remote.Syslog.Enabled {
		host, port, addressErr := net.SplitHostPort(remote.Syslog.Address)
		invalid := strings.TrimSpace(remote.Syslog.Address) == "" || strings.ContainsAny(remote.Syslog.Address, "\r\n") || (addressErr != nil && strings.Contains(remote.Syslog.Address, ":") && net.ParseIP(strings.Trim(remote.Syslog.Address, "[]")) == nil)
		if addressErr == nil {
			portNumber, portErr := strconv.Atoi(port)
			if host == "" || portErr != nil || portNumber < 1 || portNumber > 65535 {
				invalid = true
			}
		}
		if remote.Syslog.Transport != "udp" && remote.Syslog.Transport != "tcp" && remote.Syslog.Transport != "tls" {
			invalid = true
		}
		if _, ok := map[string]bool{"kern": true, "user": true, "mail": true, "daemon": true, "auth": true, "syslog": true, "lpr": true, "news": true, "uucp": true, "clock": true, "authpriv": true, "ftp": true, "ntp": true, "audit": true, "alert": true, "clock2": true, "local0": true, "local1": true, "local2": true, "local3": true, "local4": true, "local5": true, "local6": true, "local7": true}[remote.Syslog.Facility]; !ok {
			invalid = true
		}
		if !validRemoteSyslogAppName(remote.Syslog.AppName) {
			invalid = true
		}
		if invalid {
			fmt.Fprintln(os.Stderr, "Warning: invalid server.logs.remote.syslog setting; using disabled defaults")
			remote.Syslog = defaults.Syslog
		}
	}
}

func validRemoteSyslogAppName(value string) bool {
	if len(value) == 0 || len(value) > 48 {
		return false
	}
	for _, char := range value {
		if char < 33 || char > 126 || strings.ContainsRune("<>\"[]{}", char) {
			return false
		}
	}
	return true
}

func hasCredentialQuery(parsed *url.URL) bool {
	if parsed == nil {
		return false
	}
	for key := range parsed.Query() {
		lowerKey := strings.ToLower(key)
		if strings.Contains(lowerKey, "token") || strings.Contains(lowerKey, "password") || strings.Contains(lowerKey, "secret") || strings.Contains(lowerKey, "key") || strings.Contains(lowerKey, "auth") {
			return true
		}
	}
	return false
}

func validateDataConfig(cfg *DataConfig, defaults DataConfig) {
	cfg.SecurityDir = strings.TrimSpace(cfg.SecurityDir)
	if cfg.SecurityDir == "" {
		cfg.SecurityDir = defaults.SecurityDir
	}
	cfg.CVE.Source = strings.TrimSpace(cfg.CVE.Source)
	parsed, err := url.Parse(cfg.CVE.Source)
	if err != nil || parsed.Scheme != "https" || parsed.Host != "services.nvd.nist.gov" || parsed.Path != "/rest/json/cves/2.0" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		fmt.Fprintf(os.Stderr, "Warning: invalid data.cve.source; using %s\n", defaults.CVE.Source)
		cfg.CVE.Source = defaults.CVE.Source
	}
	if cfg.CVE.FilterByCPE {
		fmt.Fprintln(os.Stderr, "Warning: data.cve.filter_by_cpe has no verified dependency mapping; disabling the filter")
		cfg.CVE.FilterByCPE = false
	}
	if strings.TrimSpace(cfg.Trivy.Source) == "" {
		cfg.Trivy.Source = defaults.Trivy.Source
	}
}

// SecurityDataDir resolves the configured root for downloaded security datasets.
func SecurityDataDir(cfg *AppConfig) string {
	dataDir := ""
	securityDir := ""
	if cfg != nil {
		dataDir = cfg.Runtime.DataDir
		securityDir = cfg.Data.SecurityDir
	}
	if dataDir == "" {
		dataDir = GetAppPaths("", "").Data
	}
	if securityDir == "" {
		securityDir = "{data_dir}/security"
	}
	securityDir = strings.ReplaceAll(securityDir, "{data_dir}", dataDir)
	if !filepath.IsAbs(securityDir) {
		securityDir = filepath.Join(dataDir, securityDir)
	}
	return filepath.Clean(securityDir)
}

func validateDatabaseConfig(cfg *DatabaseConfig, defaults DatabaseConfig) {
	switch normalizeDatabaseDriver(cfg.Driver) {
	case "sqlite", "libsql":
		cfg.Driver = normalizeDatabaseDriver(cfg.Driver)
	default:
		fmt.Fprintf(os.Stderr, "Warning: invalid server.database.driver %q; using %s\n", cfg.Driver, defaults.Driver)
		cfg.Driver = defaults.Driver
		cfg.URL = defaults.URL
	}
	if cfg.Driver == "libsql" && strings.TrimSpace(cfg.URL) == "" {
		fmt.Fprintln(os.Stderr, "Error: server.database.url is required for libsql; use the URL form")
	}
	if cfg.Driver == "libsql" {
		if err := validateLibSQLURL(cfg.URL); err != nil {
			fmt.Fprintln(os.Stderr, "Error: invalid server.database.url; use the URL form")
		}
	}
	if cfg.Cache.Path == "" {
		cfg.Cache.Path = defaults.Cache.Path
	}
	if strings.TrimSpace(cfg.Cache.Path) == ":memory:" {
		fmt.Fprintf(os.Stderr, "Warning: server.database.cache.path must name a persistent SQLite file; using %s\n", defaults.Cache.Path)
		cfg.Cache.Path = defaults.Cache.Path
	}
	if duration, err := time.ParseDuration(cfg.Cache.SyncInterval); err != nil || duration <= 0 || cfg.Cache.SyncInterval == "" {
		if cfg.Cache.SyncInterval != "" {
			fmt.Fprintf(os.Stderr, "Warning: invalid server.database.cache.sync_interval %q; using %s\n", cfg.Cache.SyncInterval, defaults.Cache.SyncInterval)
		}
		cfg.Cache.SyncInterval = defaults.Cache.SyncInterval
	}
	if duration, err := time.ParseDuration(cfg.Cache.MaxAge); err != nil || duration <= 0 || cfg.Cache.MaxAge == "" {
		if cfg.Cache.MaxAge != "" {
			fmt.Fprintf(os.Stderr, "Warning: invalid server.database.cache.max_age %q; using %s\n", cfg.Cache.MaxAge, defaults.Cache.MaxAge)
		}
		cfg.Cache.MaxAge = defaults.Cache.MaxAge
	}
	if cfg.Cache.OfflineMode == nil && cfg.Cache.Enabled {
		defaultOffline := true
		cfg.Cache.OfflineMode = &defaultOffline
	}
	if cfg.Driver != "libsql" && cfg.Cache.Enabled {
		fmt.Fprintln(os.Stderr, "Warning: server.database.cache is supported only with libsql; disabling it")
		cfg.Cache.Enabled = false
	}
}

func validateLibSQLURL(rawURL string) error {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Host == "" {
		return errors.New("must be a valid database URL with a hostname")
	}
	if parsed.Scheme == "libsql" || parsed.Scheme == "https" {
		return nil
	}
	if parsed.Scheme != "http" {
		return errors.New("must use libsql://, https://, or restricted http://")
	}
	host := parsed.Hostname()
	if host == "" {
		return errors.New("unencrypted HTTP is allowed only for loopback or private hosts")
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || ip.IsPrivate() {
			return nil
		}
		return errors.New("unencrypted HTTP is allowed only for loopback or private hosts")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	addresses, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil || len(addresses) == 0 {
		return errors.New("unencrypted HTTP host must resolve only to loopback or private addresses")
	}
	for _, address := range addresses {
		if !address.IP.IsLoopback() && !address.IP.IsPrivate() {
			return errors.New("unencrypted HTTP is allowed only when every resolved address is loopback or private")
		}
	}
	return nil
}

func validateLLMSConfig(cfg *LLMSConfig) {
	validSections := make([]LLMSSection, 0, min(len(cfg.CustomSections), 10))
	for _, section := range cfg.CustomSections {
		title := strings.TrimSpace(section.Title)
		content := strings.TrimSpace(section.Content)
		invalid := ""
		switch {
		case len(validSections) >= 10:
			invalid = "maximum of 10 sections exceeded"
		case utf8.RuneCountInString(title) < 1 || utf8.RuneCountInString(title) > 80:
			invalid = "title must contain 1 to 80 characters"
		case utf8.RuneCountInString(content) > 4096:
			invalid = "content exceeds 4096 characters"
		case !llmsLinksAllowed(content):
			invalid = "links must use HTTPS or relative paths"
		}
		if invalid != "" {
			fmt.Fprintf(os.Stderr, "Warning: invalid web.llms.custom_sections item skipped: %s\n", invalid)
			continue
		}
		validSections = append(validSections, LLMSSection{Title: title, Content: content})
	}
	cfg.CustomSections = validSections
}

func llmsLinksAllowed(content string) bool {
	for _, match := range llmsMarkdownLinkPattern.FindAllStringSubmatch(content, -1) {
		target := strings.TrimSpace(match[1])
		parsed, err := url.Parse(target)
		if err != nil {
			return false
		}
		if parsed.IsAbs() {
			if parsed.Scheme != "https" || parsed.Host == "" {
				return false
			}
			continue
		}
		if parsed.Host != "" || strings.HasPrefix(target, "//") || strings.Contains(target, "\\") {
			return false
		}
	}
	return true
}

func validateWebUINotifications(cfg *WebUINotificationsConfig, defaults WebUINotificationsConfig) {
	cfg.Position = strings.ToLower(strings.TrimSpace(cfg.Position))
	switch cfg.Position {
	case "top-right", "top-left", "bottom-right", "bottom-left":
	default:
		fmt.Fprintf(os.Stderr, "Warning: invalid server.notifications.webui.position %q; using %s\n", cfg.Position, defaults.Position)
		cfg.Position = defaults.Position
	}
	if cfg.Duration < 0 {
		fmt.Fprintf(os.Stderr, "Warning: invalid server.notifications.webui.duration %d; using %d\n", cfg.Duration, defaults.Duration)
		cfg.Duration = defaults.Duration
	}
	if cfg.WarningDuration < 0 {
		fmt.Fprintf(os.Stderr, "Warning: invalid server.notifications.webui.warning_duration %d; using %d\n", cfg.WarningDuration, defaults.WarningDuration)
		cfg.WarningDuration = defaults.WarningDuration
	}
}

func validateIPSecurityConfig(cfg *SecurityConfig) {
	if cfg.AbuseDetection.RequestFlood.Multiplier <= 0 {
		fmt.Fprintln(os.Stderr, "Warning: invalid server.security.abuse_detection.request_flood.multiplier; using default 10")
		cfg.AbuseDetection.RequestFlood.Multiplier = 10
	}
	if duration, err := time.ParseDuration(cfg.AbuseDetection.RequestFlood.Window); err != nil || duration <= 0 {
		fmt.Fprintln(os.Stderr, "Warning: invalid server.security.abuse_detection.request_flood.window; using default 60s")
		cfg.AbuseDetection.RequestFlood.Window = "60s"
	}
	if duration, err := time.ParseDuration(cfg.AbuseDetection.RequestFlood.BlockDuration); err != nil || duration <= 0 {
		fmt.Fprintln(os.Stderr, "Warning: invalid server.security.abuse_detection.request_flood.block_duration; using default 1h")
		cfg.AbuseDetection.RequestFlood.BlockDuration = "1h"
	}
	for i := range cfg.Allowlist {
		cidr, err := normalizeIPCIDR(cfg.Allowlist[i].CIDR)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Warning: server.security.allowlist[%d].cidr invalid; entry skipped\n", i)
			cfg.Allowlist[i].CIDR = ""
			continue
		}
		cfg.Allowlist[i].CIDR = cidr
	}
	allow := cfg.Allowlist[:0]
	for _, entry := range cfg.Allowlist {
		if entry.CIDR != "" {
			allow = append(allow, entry)
		}
	}
	cfg.Allowlist = allow
	for i := range cfg.BlockedIPs {
		cidr, err := normalizeIPCIDR(cfg.BlockedIPs[i].CIDR)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Warning: server.security.blocked_ips[%d].cidr invalid; entry skipped\n", i)
			cfg.BlockedIPs[i].CIDR = ""
			continue
		}
		cfg.BlockedIPs[i].CIDR = cidr
	}
	blocked := cfg.BlockedIPs[:0]
	for _, entry := range cfg.BlockedIPs {
		if entry.CIDR != "" {
			blocked = append(blocked, entry)
		}
	}
	cfg.BlockedIPs = blocked
}

func normalizeIPCIDR(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if ip := net.ParseIP(raw); ip != nil {
		bits := 128
		if ip.To4() != nil {
			bits = 32
		}
		return fmt.Sprintf("%s/%d", ip.String(), bits), nil
	}
	ip, network, err := net.ParseCIDR(raw)
	if err != nil {
		return "", err
	}
	bits, _ := network.Mask.Size()
	return fmt.Sprintf("%s/%d", ip.String(), bits), nil
}

func validatePGPKeyservers(cfg *AppConfig) {
	devMode := cfg.Server.Mode == "development" || cfg.Server.Mode == "debug"
	for _, host := range cfg.Web.Security.Keyservers {
		if host != strings.TrimSpace(host) || strings.ContainsAny(host, ":/@?#") || !IsValidHost(host, devMode, paths.ProjectName) {
			defaults := DefaultAppConfig().Web.Security.Keyservers
			fmt.Fprintf(os.Stderr, "Warning: invalid web.security.keyservers host %q, using defaults\n", host)
			cfg.Web.Security.Keyservers = defaults
			return
		}
	}
}

func validateMaintenanceConfig(cfg *MaintenanceConfig, defaults MaintenanceConfig) {
	interval, err := time.ParseDuration(cfg.SelfHealing.RetryInterval)
	if err != nil || interval < time.Second {
		fmt.Fprintf(os.Stderr, "Warning: invalid maintenance.self_healing.retry_interval %q, using default %s\n", cfg.SelfHealing.RetryInterval, defaults.SelfHealing.RetryInterval)
		cfg.SelfHealing.RetryInterval = defaults.SelfHealing.RetryInterval
	}
	if cfg.Cleanup.DiskThreshold < 1 || cfg.Cleanup.DiskThreshold > 99 {
		fmt.Fprintf(os.Stderr, "Warning: invalid maintenance.cleanup.disk_threshold %d, using default %d\n", cfg.Cleanup.DiskThreshold, defaults.Cleanup.DiskThreshold)
		cfg.Cleanup.DiskThreshold = defaults.Cleanup.DiskThreshold
	}
	if cfg.Cleanup.LogRetentionDays < 1 {
		fmt.Fprintf(os.Stderr, "Warning: invalid maintenance.cleanup.log_retention_days %d, using default %d\n", cfg.Cleanup.LogRetentionDays, defaults.Cleanup.LogRetentionDays)
		cfg.Cleanup.LogRetentionDays = defaults.Cleanup.LogRetentionDays
	}
}

func validateTorConfig(cfg *TorConfig, defaults TorConfig) {
	if cfg.StartupTimeout < 10 || cfg.StartupTimeout > 300 {
		fmt.Fprintf(os.Stderr, "Warning: invalid tor.startup_timeout %d, using default %d\n", cfg.StartupTimeout, defaults.StartupTimeout)
		cfg.StartupTimeout = defaults.StartupTimeout
	}
}

func validateUpdateChannel(cfg *UpdateConfig, defaults UpdateConfig) {
	if channel, valid := NormalizeUpdateChannel(cfg.Branch); valid {
		cfg.Branch = channel
		return
	}
	fmt.Fprintf(os.Stderr, "Warning: invalid update.branch %q, using default %q\n", cfg.Branch, defaults.Branch)
	cfg.Branch = defaults.Branch
}

func validateRestoreConfig(cfg *RestoreConfig, defaults RestoreConfig) {
	maxInt64 := uint64(^uint64(0) >> 1)
	for _, field := range []struct {
		name  string
		value *string
		def   string
	}{{"max_archive_size", &cfg.MaxArchiveSize, defaults.MaxArchiveSize}, {"max_expanded_size", &cfg.MaxExpandedSize, defaults.MaxExpandedSize}} {
		bytes, err := ParseSizeBytes(*field.value)
		invalid := err != nil || bytes == 0
		if !invalid && field.name == "max_archive_size" && bytes > maxInt64-(1<<20) {
			invalid = true
		}
		if !invalid && field.name == "max_expanded_size" && bytes >= maxInt64 {
			invalid = true
		}
		if invalid {
			fmt.Fprintf(os.Stderr, "Warning: invalid restore.%s %q, using default %q\n", field.name, *field.value, field.def)
			*field.value = field.def
		}
	}
	if cfg.MaxFiles < 1 {
		fmt.Fprintf(os.Stderr, "Warning: invalid restore.max_files %d, using default %d\n", cfg.MaxFiles, defaults.MaxFiles)
		cfg.MaxFiles = defaults.MaxFiles
	}
	if cfg.MaxPathLength < 1 {
		fmt.Fprintf(os.Stderr, "Warning: invalid restore.max_path_length %d, using default %d\n", cfg.MaxPathLength, defaults.MaxPathLength)
		cfg.MaxPathLength = defaults.MaxPathLength
	}
}

// ParseSizeBytes parses a positive byte count with optional K/KB, M/MB, G/GB,
// or T/TB suffixes using binary units.
func ParseSizeBytes(value string) (uint64, error) {
	value = strings.TrimSpace(value)
	upper := strings.ToUpper(value)
	multiplier := uint64(1)
	for _, unit := range []struct {
		suffix string
		factor uint64
	}{{"TB", 1 << 40}, {"T", 1 << 40}, {"GB", 1 << 30}, {"G", 1 << 30}, {"MB", 1 << 20}, {"M", 1 << 20}, {"KB", 1 << 10}, {"K", 1 << 10}} {
		if strings.HasSuffix(upper, unit.suffix) {
			upper = strings.TrimSpace(upper[:len(upper)-len(unit.suffix)])
			multiplier = unit.factor
			break
		}
	}
	number, err := strconv.ParseFloat(upper, 64)
	if err != nil || number <= 0 || math.IsInf(number, 0) || math.IsNaN(number) || number > float64(^uint64(0))/float64(multiplier) {
		return 0, fmt.Errorf("invalid positive byte size %q", value)
	}
	bytes := number * float64(multiplier)
	if bytes < 1 || bytes >= math.Exp2(63) {
		return 0, fmt.Errorf("byte size %q is outside the supported range", value)
	}
	return uint64(bytes), nil
}

func validateBlocklistsConfig(cfg *BlocklistsConfig, defaults BlocklistsConfig) {
	if cfg.Action != "reject" && cfg.Action != "drop" {
		cfg.Action = defaults.Action
	}
	if cfg.RejectMessage != "" && (len(cfg.RejectMessage) > 512 || strings.ContainsAny(cfg.RejectMessage, "\r\n")) {
		cfg.RejectMessage = defaults.RejectMessage
	}
	seen := make(map[string]struct{}, len(cfg.ExtraSources))
	valid := make([]BlocklistSource, 0, len(cfg.ExtraSources))
	for _, source := range cfg.ExtraSources {
		if source.Format == "" {
			source.Format = "auto"
		}
		_, duplicate := seen[source.ID]
		parsed, parseErr := url.Parse(source.URL)
		ok := regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`).MatchString(source.ID) && source.ID != "firehol_level1" && !duplicate &&
			(source.Type == "ip" || source.Type == "domain") &&
			(source.Format == "auto" || source.Format == "plain" || source.Format == "cidr" || source.Format == "hosts") &&
			(source.Type == "ip" || (source.Format != "cidr" && source.Format != "hosts")) &&
			parseErr == nil && parsed.Scheme == "https" && parsed.Host != "" && parsed.User == nil
		if !ok {
			fmt.Fprintf(os.Stderr, "Warning: invalid blocklist extra source %q; source ignored\n", source.ID)
			continue
		}
		seen[source.ID] = struct{}{}
		valid = append(valid, source)
	}
	cfg.ExtraSources = valid
	if cfg.ExtraSources == nil {
		cfg.ExtraSources = append([]BlocklistSource(nil), defaults.ExtraSources...)
	}
}

// validateGeoIPConfig rejects malformed policy entries without disabling GeoIP.
func validateGeoIPConfig(cfg *GeoIPConfig, defaults GeoIPConfig) {
	for _, field := range []struct {
		name  string
		value *string
	}{{"unknown_behavior", &cfg.UnknownBehavior}, {"tor_behavior", &cfg.TorBehavior}} {
		if *field.value != "allow" && *field.value != "deny" {
			fmt.Fprintf(os.Stderr, "Warning: invalid geoip.%s %q, using default %q\n", field.name, *field.value, "allow")
			*field.value = "allow"
		}
	}
	if !validCountryCodes(cfg.DenyCountries) {
		fmt.Fprintln(os.Stderr, "Warning: invalid geoip.deny_countries, using an empty list")
		cfg.DenyCountries = append([]string(nil), defaults.DenyCountries...)
	}
	if !validCountryCodes(cfg.AllowCountries) {
		fmt.Fprintln(os.Stderr, "Warning: invalid geoip.allow_countries, using an empty list")
		cfg.AllowCountries = append([]string(nil), defaults.AllowCountries...)
	}
	if cfg.Presets == nil {
		cfg.Presets = map[string][]string{}
	}
	for name, codes := range cfg.Presets {
		if strings.TrimSpace(name) != name || name == "" || len(name) > 64 || !validCountryCodes(codes) {
			fmt.Fprintf(os.Stderr, "Warning: invalid geoip.presets entry %q, using an empty preset map\n", name)
			cfg.Presets = map[string][]string{}
			break
		}
	}
	if cfg.ContentRestrictions == nil {
		cfg.ContentRestrictions = map[string][]string{}
	}
	if len(cfg.ContentRestrictions) > 0 {
		fmt.Fprintln(os.Stderr, "Warning: this project has no eligible durable public content for geoip.content_restrictions; using an empty map")
		cfg.ContentRestrictions = map[string][]string{}
	}
}

func validCountryCodes(codes []string) bool {
	for _, code := range codes {
		if len(code) != 2 || code[0] < 'A' || code[0] > 'Z' || code[1] < 'A' || code[1] > 'Z' {
			return false
		}
	}
	return true
}

func validateI2PConfig(cfg *I2PConfig, defaults I2PConfig) {
	if cfg.SAMAddress == "" {
		cfg.SAMAddress = defaults.SAMAddress
	}
	if cfg.VirtualPort < 1 || cfg.VirtualPort > 65535 {
		fmt.Fprintf(os.Stderr, "Warning: invalid i2p.virtual_port %d, using default %d\n", cfg.VirtualPort, defaults.VirtualPort)
		cfg.VirtualPort = defaults.VirtualPort
	}
	if cfg.InboundLength < 0 || cfg.InboundLength > 7 {
		fmt.Fprintf(os.Stderr, "Warning: invalid i2p.inbound_length %d, using default %d\n", cfg.InboundLength, defaults.InboundLength)
		cfg.InboundLength = defaults.InboundLength
	}
	if cfg.OutboundLength < 0 || cfg.OutboundLength > 7 {
		fmt.Fprintf(os.Stderr, "Warning: invalid i2p.outbound_length %d, using default %d\n", cfg.OutboundLength, defaults.OutboundLength)
		cfg.OutboundLength = defaults.OutboundLength
	}
	if cfg.InboundQuantity < 1 || cfg.InboundQuantity > 16 {
		fmt.Fprintf(os.Stderr, "Warning: invalid i2p.inbound_quantity %d, using default %d\n", cfg.InboundQuantity, defaults.InboundQuantity)
		cfg.InboundQuantity = defaults.InboundQuantity
	}
	if cfg.OutboundQuantity < 1 || cfg.OutboundQuantity > 16 {
		fmt.Fprintf(os.Stderr, "Warning: invalid i2p.outbound_quantity %d, using default %d\n", cfg.OutboundQuantity, defaults.OutboundQuantity)
		cfg.OutboundQuantity = defaults.OutboundQuantity
	}
	if cfg.SignatureType != 7 {
		fmt.Fprintf(os.Stderr, "Warning: unsupported i2p.signature_type %d, using default %d\n", cfg.SignatureType, defaults.SignatureType)
		cfg.SignatureType = defaults.SignatureType
	}
	if cfg.BootstrapTimeout < 30 || cfg.BootstrapTimeout > 600 {
		fmt.Fprintf(os.Stderr, "Warning: invalid i2p.bootstrap_timeout %d, using default %d\n", cfg.BootstrapTimeout, defaults.BootstrapTimeout)
		cfg.BootstrapTimeout = defaults.BootstrapTimeout
	}
}

func validateCORS(corsCfg *CORSConfig, defaults CORSConfig) {
	if corsCfg.MaxAge <= 0 {
		corsCfg.MaxAge = defaults.MaxAge
	}
	for _, origin := range corsCfg.AllowedOrigins {
		if origin == "" || origin == "*" {
			continue
		}
		parsed, err := url.Parse(origin)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || (parsed.Path != "" && parsed.Path != "/") {
			fmt.Fprintf(os.Stderr, "Warning: invalid cors.allowed_origins entry %q, using default origins\n", origin)
			corsCfg.AllowedOrigins = append([]string(nil), defaults.AllowedOrigins...)
			return
		}
	}
}

// validateBackupRetention validates cfg.Server.Backup.Retention per AI.md PART 21.
// Invalid values (negative, or max_backups == 0) are reset to their defaults with a WARN.
// Values above the recommended threshold are accepted but still generate a WARN.
func validateBackupRetention(cfg *AppConfig) {
	r := &cfg.Server.Backup.Retention

	if r.MaxBackups < 0 {
		fmt.Fprintf(os.Stderr, "WARN: max_backups: %d invalid, using default 1\n", r.MaxBackups)
		r.MaxBackups = 1
	} else if r.MaxBackups == 0 {
		fmt.Fprintf(os.Stderr, "WARN: max_backups: 0 invalid, using default 1\n")
		r.MaxBackups = 1
	} else if r.MaxBackups > 7 {
		fmt.Fprintf(os.Stderr, "WARN: max_backups: %d exceeds recommended 7 (30 days of daily backups)\n", r.MaxBackups)
	}

	if r.KeepWeekly < 0 {
		fmt.Fprintf(os.Stderr, "WARN: keep_weekly: %d invalid, using default 0\n", r.KeepWeekly)
		r.KeepWeekly = 0
	} else if r.KeepWeekly > 8 {
		fmt.Fprintf(os.Stderr, "WARN: keep_weekly: %d exceeds recommended 8 (2 months of weekly backups)\n", r.KeepWeekly)
	}

	if r.KeepMonthly < 0 {
		fmt.Fprintf(os.Stderr, "WARN: keep_monthly: %d invalid, using default 0\n", r.KeepMonthly)
		r.KeepMonthly = 0
	} else if r.KeepMonthly > 12 {
		fmt.Fprintf(os.Stderr, "WARN: keep_monthly: %d exceeds recommended 12 (2 years of monthly backups)\n", r.KeepMonthly)
	}

	if r.KeepYearly < 0 {
		fmt.Fprintf(os.Stderr, "WARN: keep_yearly: %d invalid, using default 0\n", r.KeepYearly)
		r.KeepYearly = 0
	} else if r.KeepYearly > 2 {
		fmt.Fprintf(os.Stderr, "WARN: keep_yearly: %d exceeds recommended 2 (2 years of yearly backups)\n", r.KeepYearly)
	}
}

// SaveAppConfig saves configuration to file
func encryptDNSCredential(value, key string) (string, error) {
	if strings.HasPrefix(value, "enc:v1:") {
		return value, nil
	}
	keyBytes, err := hex.DecodeString(key)
	if err != nil || len(keyBytes) != 32 {
		return "", errors.New("server.security.encryption_key must be 32-byte hex")
	}
	block, err := aes.NewCipher(keyBytes)
	if err != nil {
		return "", err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := aead.Seal(nonce, nonce, []byte(value), nil)
	return "enc:v1:" + base64.StdEncoding.EncodeToString(sealed), nil
}

func decryptDNSCredential(value, key string) (string, error) {
	if !strings.HasPrefix(value, "enc:v1:") {
		return value, nil
	}
	keyBytes, err := hex.DecodeString(key)
	if err != nil || len(keyBytes) != 32 {
		return "", errors.New("server.security.encryption_key must be 32-byte hex")
	}
	sealed, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(value, "enc:v1:"))
	if err != nil {
		return "", errors.New("invalid encrypted credential")
	}
	block, err := aes.NewCipher(keyBytes)
	if err != nil {
		return "", err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(sealed) < aead.NonceSize() {
		return "", errors.New("invalid encrypted credential")
	}
	plain, err := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], nil)
	if err != nil {
		return "", errors.New("cannot decrypt credential with configured encryption key")
	}
	return string(plain), nil
}

func persistEncryptedCredentials(files []string, key string) error {
	if len(files) == 0 {
		return nil
	}
	for index, file := range files {
		writePath := file
		var err error
		if index > 0 {
			writePath, err = safeConfigDropinTarget(file)
		} else if resolved, resolveErr := filepath.EvalSymlinks(file); resolveErr == nil {
			writePath = resolved
		} else {
			err = resolveErr
		}
		if err != nil {
			return err
		}
		if writePath == "" {
			continue
		}
		data, err := os.ReadFile(writePath)
		if err != nil {
			return err
		}
		var doc yaml.Node
		if err := yaml.Unmarshal(data, &doc); err != nil || len(doc.Content) == 0 {
			continue
		}
		root := doc.Content[0]
		server := yamlMapValue(root, "server")
		ssl := yamlMapValue(server, "ssl")
		le := yamlMapValue(ssl, "letsencrypt")
		credentials := yamlMapValue(le, "dns_credentials")
		changed := false
		if credentials != nil && credentials.Kind == yaml.MappingNode {
			for i := 1; i < len(credentials.Content); i += 2 {
				value := credentials.Content[i]
				if strings.HasPrefix(value.Value, "enc:v1:") {
					continue
				}
				encrypted, err := encryptDNSCredential(value.Value, key)
				if err != nil {
					return fmt.Errorf("%s: %w", file, err)
				}
				value.Value, value.Tag, changed = encrypted, "!!str", true
			}
		}
		backup := yamlMapValue(server, "backup")
		password := yamlMapValue(backup, "encryption_password")
		if password != nil && password.Kind == yaml.ScalarNode && password.Value == "********" {
			password.Value, password.Tag, changed = "", "!!str", true
		} else if password != nil && password.Kind == yaml.ScalarNode && password.Value != "" && !strings.HasPrefix(password.Value, "enc:v1:") {
			encrypted, err := encryptDNSCredential(password.Value, key)
			if err != nil {
				return fmt.Errorf("%s: encrypt backup password: %w", file, err)
			}
			password.Value, password.Tag, changed = encrypted, "!!str", true
		}
		if !changed {
			continue
		}
		encoded, err := marshalYAML(&doc)
		if err != nil {
			return err
		}
		if err := atomicConfigWrite(writePath, encoded); err != nil {
			return err
		}
	}
	return nil
}

func safeConfigDropinTarget(file string) (string, error) {
	info, err := os.Lstat(file)
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink == 0 {
		if !info.Mode().IsRegular() {
			return "", nil
		}
		return file, nil
	}
	target, err := filepath.EvalSymlinks(file)
	if err != nil {
		return "", err
	}
	base := filepath.Dir(file)
	rel, err := filepath.Rel(base, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%s symlink target must stay inside yaml.d", file)
	}
	targetInfo, err := os.Stat(target)
	if err != nil {
		return "", err
	}
	if !targetInfo.Mode().IsRegular() {
		return "", nil
	}
	return target, nil
}

func yamlMapValue(node *yaml.Node, key string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

func atomicConfigWrite(path string, data []byte) error {
	if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() && info.Mode().Perm() == 0600 {
		if existing, readErr := os.ReadFile(path); readErr == nil && bytes.Equal(existing, data) {
			return nil
		}
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

func marshalYAML(value interface{}) ([]byte, error) {
	var output bytes.Buffer
	encoder := yaml.NewEncoder(&output)
	encoder.SetIndent(2)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	if err := encoder.Close(); err != nil {
		return nil, err
	}
	return output.Bytes(), nil
}

func sparseLogsConfig(logs LogsConfig) LogsConfig {
	clearDerivedFilename := func(filename *string, defaultName string) {
		if filepath.Clean(*filename) == defaultName {
			*filename = ""
		}
	}
	clearDerivedFilename(&logs.Debug.Filename, "debug.log")
	clearDerivedFilename(&logs.Access.Filename, "access.log")
	clearDerivedFilename(&logs.Server.Filename, "server.log")
	clearDerivedFilename(&logs.Error.Filename, "error.log")
	clearDerivedFilename(&logs.Audit.Filename, "audit.log")
	clearDerivedFilename(&logs.Security.Filename, "security.log")
	clearDerivedFilename(&logs.Auth.Filename, "auth.log")
	clearDerivedFilename(&logs.App.Filename, "vidveil.log")
	if logs.Debug.Custom == logs.Defaults.Custom {
		logs.Debug.Custom = ""
	}
	if logs.Access.Custom == logs.Defaults.Custom {
		logs.Access.Custom = ""
	}
	if logs.Server.Custom == logs.Defaults.Custom {
		logs.Server.Custom = ""
	}
	if logs.Error.Custom == logs.Defaults.Custom {
		logs.Error.Custom = ""
	}
	if logs.Audit.Custom == logs.Defaults.Custom {
		logs.Audit.Custom = ""
	}
	if logs.Security.Custom == logs.Defaults.Custom {
		logs.Security.Custom = ""
	}
	if logs.Auth.Custom == logs.Defaults.Custom {
		logs.Auth.Custom = ""
	}
	if logs.App.Custom == logs.Defaults.Custom {
		logs.App.Custom = ""
	}
	if logs.Debug.Keep == logs.Defaults.Keep {
		logs.Debug.Keep = ""
	}
	if logs.Access.Keep == logs.Defaults.Keep {
		logs.Access.Keep = ""
	}
	if logs.Server.Keep == logs.Defaults.Keep {
		logs.Server.Keep = ""
	}
	if logs.Error.Keep == logs.Defaults.Keep {
		logs.Error.Keep = ""
	}
	if logs.Audit.Keep == logs.Defaults.Keep {
		logs.Audit.Keep = ""
	}
	if logs.Security.Keep == logs.Defaults.Keep {
		logs.Security.Keep = ""
	}
	if logs.Auth.Keep == logs.Defaults.Keep {
		logs.Auth.Keep = ""
	}
	if logs.App.Keep == logs.Defaults.Keep {
		logs.App.Keep = ""
	}
	if logs.Debug.Rotate == logs.Defaults.Rotate {
		logs.Debug.Rotate = ""
	}
	if logs.Access.Rotate == logs.Defaults.Rotate {
		logs.Access.Rotate = ""
	}
	if logs.Server.Rotate == logs.Defaults.Rotate {
		logs.Server.Rotate = ""
	}
	if logs.Error.Rotate == logs.Defaults.Rotate {
		logs.Error.Rotate = ""
	}
	if logs.Audit.Rotate == logs.Defaults.Rotate {
		logs.Audit.Rotate = ""
	}
	if logs.Security.Rotate == logs.Defaults.Rotate {
		logs.Security.Rotate = ""
	}
	if logs.Auth.Rotate == logs.Defaults.Rotate {
		logs.Auth.Rotate = ""
	}
	if logs.App.Rotate == logs.Defaults.Rotate {
		logs.App.Rotate = ""
	}
	return logs
}

func CreateInitialServerConfig(path string) error {
	if _, err := os.Lstat(path); err == nil {
		return os.ErrExist
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect server configuration: %w", err)
	}

	parent := filepath.Dir(path)
	dirPerm := os.FileMode(0755)
	if os.Getuid() != 0 {
		dirPerm = 0700
	}
	if err := os.MkdirAll(parent, dirPerm); err != nil {
		return fmt.Errorf("create configuration directory: %w", err)
	}
	cfg := DefaultAppConfig()
	clearGeneratedSecretDefaults(cfg)
	cfg.Server.SSL.CertPath = filepath.Join(parent, "ssl", "certs")
	encoded, err := marshalYAML(cfg)
	if err != nil {
		return fmt.Errorf("encode default configuration: %w", err)
	}
	root, err := decodeConfigMap(encoded)
	if err != nil {
		return fmt.Errorf("prepare default configuration: %w", err)
	}
	extractSecretSettings(root)
	parts, _ := partitionConfig(root, "server.yml")
	serverData, err := marshalYAML(parts["server.yml"])
	if err != nil {
		return fmt.Errorf("encode default server configuration: %w", err)
	}
	return atomicConfigCreate(path, append([]byte(serverConfigHeader+"\n"), serverData...))
}

func SetServerMode(path, mode string) error {
	if mode != "production" && mode != "development" && mode != "debug" {
		return fmt.Errorf("invalid server mode %q", mode)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect server configuration: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("server configuration is not a regular file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read server configuration: %w", err)
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return fmt.Errorf("parse server configuration: %w", err)
	}
	if err := validateYAMLNode(&document, path, ""); err != nil {
		return err
	}
	if len(document.Content) == 0 || document.Content[0].Kind != yaml.MappingNode {
		return fmt.Errorf("server configuration root must be a mapping")
	}
	root := document.Content[0]
	server := yamlMapValue(root, "server")
	if server == nil {
		server = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "server"}, server)
	} else if server.Kind != yaml.MappingNode {
		return fmt.Errorf("server configuration section must be a mapping")
	}
	modeNode := yamlMapValue(server, "mode")
	if modeNode == nil {
		server.Content = append(server.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "mode"}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: mode})
	} else {
		modeNode.Kind, modeNode.Tag, modeNode.Value = yaml.ScalarNode, "!!str", mode
		modeNode.Content = nil
	}
	updated, err := marshalYAML(&document)
	if err != nil {
		return fmt.Errorf("encode server configuration: %w", err)
	}
	return atomicConfigWrite(path, updated)
}

func atomicConfigCreate(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Link(tmpPath, path); err != nil {
		return err
	}
	return nil
}

func SaveAppConfig(cfg *AppConfig, path string) (saveErr error) {
	configToSave := *cfg
	if (len(configToSave.Server.SSL.LetsEncrypt.DNSCredentials) > 0 || configToSave.Server.Backup.EncryptionPassword != "") && configToSave.Server.Security.EncryptionKey == "" {
		configToSave.Server.Security.EncryptionKey = generateToken(32)
		configToSave.Server.Security.EncryptionKeyVersion = 1
		cfg.Server.Security.EncryptionKey = configToSave.Server.Security.EncryptionKey
		cfg.Server.Security.EncryptionKeyVersion = 1
		cfg.GeneratedSecretKeys = append(cfg.GeneratedSecretKeys, "server.security.encryption_key")
	}
	configToSave.Server.SSL.LetsEncrypt.DNSCredentials = make(map[string]string, len(cfg.Server.SSL.LetsEncrypt.DNSCredentials))
	for name, value := range cfg.Server.SSL.LetsEncrypt.DNSCredentials {
		encrypted, encryptErr := encryptDNSCredential(value, cfg.Server.Security.EncryptionKey)
		if encryptErr != nil {
			return fmt.Errorf("encrypt DNS credential %s: %w", name, encryptErr)
		}
		configToSave.Server.SSL.LetsEncrypt.DNSCredentials[name] = encrypted
	}
	if configToSave.Server.Backup.EncryptionPassword != "" {
		encrypted, encryptErr := encryptDNSCredential(configToSave.Server.Backup.EncryptionPassword, cfg.Server.Security.EncryptionKey)
		if encryptErr != nil {
			return fmt.Errorf("encrypt backup password: %w", encryptErr)
		}
		configToSave.Server.Backup.EncryptionPassword = encrypted
	}
	configToSave.Server.Logs = sparseLogsConfig(configToSave.Server.Logs)
	return saveConfigLayout(&configToSave, path)
}

func saveInitialServerConfig(cfg *AppConfig, path string) error {
	return SaveAppConfig(cfg, path)
}

func saveConfigLayout(cfg *AppConfig, path string) error {
	encoded, err := marshalYAML(cfg)
	if err != nil {
		return fmt.Errorf("failed to marshal config: %w", err)
	}
	root, err := decodeConfigMap(encoded)
	if err != nil {
		return fmt.Errorf("failed to prepare config layout: %w", err)
	}
	secrets := extractSecretSettings(root)
	parts, _ := partitionConfig(root, "server.yml")
	defaults := DefaultAppConfig()
	defaults.Server.Logs = sparseLogsConfig(defaults.Server.Logs)
	defaultData, err := marshalYAML(defaults)
	if err != nil {
		return fmt.Errorf("prepare default config layout: %w", err)
	}
	defaultRoot, err := decodeConfigMap(defaultData)
	if err != nil {
		return fmt.Errorf("decode default config layout: %w", err)
	}
	extractSecretSettings(defaultRoot)
	defaultParts, _ := partitionConfig(defaultRoot, "server.yml")
	configDir := filepath.Dir(path)
	dropDir := filepath.Join(configDir, "yaml.d")
	areaFiles := make(map[string][]byte)
	for _, name := range orderedAreaFiles {
		area := parts[name]
		if len(area) == 0 {
			continue
		}
		data, err := marshalYAML(area)
		if err != nil {
			return fmt.Errorf("encode %s: %w", name, err)
		}
		areaPath := filepath.Join(dropDir, name)
		if _, statErr := os.Lstat(areaPath); errors.Is(statErr, os.ErrNotExist) {
			defaultData, defaultErr := marshalYAML(defaultParts[name])
			if defaultErr == nil && bytes.Equal(data, defaultData) {
				continue
			}
		} else if statErr != nil {
			return fmt.Errorf("inspect %s: %w", areaPath, statErr)
		}
		areaFiles[name] = data
	}
	if len(areaFiles) > 0 {
		if err := os.MkdirAll(dropDir, 0700); err != nil {
			return fmt.Errorf("create yaml.d: %w", err)
		}
		if err := os.Chmod(dropDir, 0700); err != nil {
			return fmt.Errorf("secure yaml.d: %w", err)
		}
		for name, data := range areaFiles {
			if err := atomicConfigWrite(filepath.Join(dropDir, name), data); err != nil {
				return fmt.Errorf("write %s: %w", name, err)
			}
		}
	}
	if len(secrets) > 0 {
		secretsPath := filepath.Join(configDir, "secrets.yml")
		existing, readErr := os.ReadFile(secretsPath)
		secretsExists := readErr == nil
		if secretsExists {
			prior, decodeErr := decodeConfigMap(existing)
			if decodeErr != nil {
				return fmt.Errorf("parse secrets.yml: %w", decodeErr)
			}
			mergeConfigMap(prior, secrets)
			secrets = prior
		} else if !errors.Is(readErr, os.ErrNotExist) {
			return fmt.Errorf("read secrets.yml: %w", readErr)
		}
		if secretsExists || hasConfiguredSecret(secrets) {
			data, err := marshalYAML(secrets)
			if err != nil {
				return fmt.Errorf("encode secrets.yml: %w", err)
			}
			if err := atomicConfigWrite(secretsPath, data); err != nil {
				return fmt.Errorf("write secrets.yml: %w", err)
			}
		}
	}
	serverData, err := marshalYAML(parts["server.yml"])
	if err != nil {
		return fmt.Errorf("encode server.yml: %w", err)
	}
	if err := atomicConfigWrite(path, append([]byte(serverConfigHeader+"\n"), serverData...)); err != nil {
		return fmt.Errorf("write server.yml: %w", err)
	}
	return nil
}

func hasConfiguredSecret(value interface{}) bool {
	switch typed := value.(type) {
	case map[string]interface{}:
		for _, child := range typed {
			if hasConfiguredSecret(child) {
				return true
			}
		}
	case string:
		return strings.TrimSpace(typed) != ""
	case int, int64, float64:
		return fmt.Sprint(typed) != "0"
	case bool:
		return typed
	case []interface{}:
		for _, child := range typed {
			if hasConfiguredSecret(child) {
				return true
			}
		}
	}
	return false
}

// Helper functions

// ParseBoolEnv parses a boolean value from an environment variable
// Uses the full truthy/falsy value set from bool.go per AI.md PART 5
func ParseBoolEnv(key string, defaultVal bool) bool {
	return ParseBoolOrDefault(key, os.Getenv(key), defaultVal)
}

func getHostname() string {
	hostname, err := os.Hostname()
	if err != nil {
		return ""
	}
	return hostname
}

func findUnusedPort() int {
	// Spec (AI.md PART 5): random unused port in 64000-64999, never sequential
	const portMin = 64000
	const portRange = 1000
	var startOffset int
	b := make([]byte, 2)
	if _, err := rand.Read(b); err == nil {
		startOffset = (int(b[0])<<8 | int(b[1])) % portRange
	}
	for i := 0; i < portRange; i++ {
		port := portMin + (startOffset+i)%portRange
		ln, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
		if err == nil {
			if closeErr := ln.Close(); closeErr == nil {
				return port
			}
		}
	}
	return 64080
}

func generateToken(length int) string {
	bytes := make([]byte, length)
	// A CSPRNG failure must never silently produce a predictable token
	if _, err := rand.Read(bytes); err != nil {
		panic(fmt.Sprintf("config: failed to read from crypto/rand: %v", err))
	}
	return hex.EncodeToString(bytes)
}

// isRunningInContainer detects if running in a container (tini as PID 1)
func isRunningInContainer() bool {
	return system.DetectServiceManager() == "container"
}

// IsDevelopmentMode returns true if the configured mode is development.
func (c *AppConfig) IsDevelopmentMode() bool {
	mode := strings.ToLower(c.Server.Mode)
	return mode == "development" || mode == "dev" || mode == "devel"
}

// IsDebugMode returns true only when the distinct debug mode is selected.
func (c *AppConfig) IsDebugMode() bool {
	return strings.EqualFold(strings.TrimSpace(c.Server.Mode), "debug")
}

// IsProductionMode returns true if running in production mode
func (c *AppConfig) IsProductionMode() bool {
	return !c.IsDevelopmentMode() && !c.IsDebugMode()
}

// current holds the process-wide active AppConfig, set once at startup via
// SetCurrent and mutated in place by the config watcher on hot-reload (see
// ConfigWatcher.reload). It exists so packages outside the request path
// that own the *AppConfig (e.g. src/server/handler) can answer "are we in
// production mode?" without threading a config pointer through every call
// site — needed by the Output Sanitization Pipeline (AI.md PART 11 stage 5:
// "In production mode, drop fields tagged dev_only").
var current atomic.Pointer[AppConfig]

// SetCurrent registers c as the process-wide active AppConfig. Call once
// after the initial config load; subsequent hot-reloads mutate the same
// pointer in place, so SetCurrent does not need to be called again.
func SetCurrent(c *AppConfig) {
	current.Store(c)
}

// IsProductionMode reports whether the process-wide active AppConfig (set
// via SetCurrent) is in production mode. Returns true (fail-safe: strip
// dev-only fields) if no config has been registered yet.
func IsProductionMode() bool {
	c := current.Load()
	if c == nil {
		return true
	}
	return c.IsProductionMode()
}

// NormalizeMode normalizes the mode string to its canonical application mode.
func NormalizeMode(mode string) string {
	mode = strings.ToLower(strings.TrimSpace(mode))
	switch mode {
	case "dev", "devel", "development":
		return "development"
	case "prod", "production", "":
		return "production"
	case "debug":
		return "debug"
	default:
		return "production"
	}
}

// AI.md PART 8: URL/FQDN Detection

// devOnlyTLDs are public-suffix labels allowed only in development mode per AI.md
// PART 8. Keys are the bare suffix as returned by publicsuffix.PublicSuffix.
var devOnlyTLDs = map[string]bool{
	"localhost": true, "test": true, "example": true, "invalid": true,
	"local": true, "lan": true, "internal": true, "home": true,
	"localdomain": true, "home.arpa": true, "intranet": true,
	"corp": true, "private": true,
}

// IsValidHost validates a host per AI.md PART 8 (Go reference implementation).
// In production, only real ICANN eTLD+1 domains are allowed (no IPs, no localhost,
// no dev TLDs, no suffix-only hosts). In development, localhost, dev TLDs, and the
// dynamic ".{projectName}" TLD are additionally allowed. Overlay-network hosts
// (.onion/.i2p/.exit) are always valid since they are app-managed, not DOMAIN-set.
func IsValidHost(host string, devMode bool, projectName string) bool {
	lower := strings.ToLower(strings.TrimSpace(host))

	// Reject empty
	if lower == "" {
		return false
	}

	// Reject IP addresses always
	if net.ParseIP(lower) != nil {
		return false
	}

	// Handle localhost - only valid in dev mode
	if lower == "localhost" {
		return devMode
	}

	// Must contain at least one dot
	if !strings.Contains(lower, ".") {
		return false
	}

	// Overlay network TLDs - valid but app-managed (not set via DOMAIN)
	if strings.HasSuffix(lower, ".onion") ||
		strings.HasSuffix(lower, ".i2p") ||
		strings.HasSuffix(lower, ".exit") {
		return true
	}

	// Dynamic project-specific dev TLD (e.g. app.vidveil) - dev mode only
	if projectName != "" && strings.HasSuffix(lower, "."+strings.ToLower(projectName)) {
		return devMode
	}

	// Get the public suffix (TLD or eTLD like co.uk)
	suffix, icann := publicsuffix.PublicSuffix(lower)

	// Dev-only TLDs are valid in dev mode only
	if devOnlyTLDs[suffix] {
		return devMode
	}

	// In production, require a valid ICANN TLD
	if !devMode && !icann {
		return false
	}

	// Require at least eTLD+1 (e.g. "domain.co.uk", not bare "co.uk")
	etldPlusOne, err := publicsuffix.EffectiveTLDPlusOne(lower)
	if err != nil {
		return false
	}
	return len(etldPlusOne) > 0
}

// IsValidSSLHost validates host for SSL/Let's Encrypt per AI.md
// SSL always requires production-valid host (devMode=false)
func IsValidSSLHost(host string) bool {
	return IsValidHost(host, false, paths.ProjectName)
}

var configuredDomainsState struct {
	sync.Mutex
	raw     string
	domains []string
	loaded  bool
}

// NormalizeDomainEntry converts an operator-provided DOMAIN entry to a bare,
// lowercase hostname. Unsupported schemes and userinfo are rejected.
func NormalizeDomainEntry(entry string) (string, bool) {
	trimmed := strings.TrimSpace(entry)
	if trimmed == "" {
		return "", false
	}
	input := trimmed
	scheme := "http"
	if index := strings.Index(input, "://"); index >= 0 {
		scheme = strings.ToLower(input[:index])
		if scheme != "http" && scheme != "https" {
			return "", true
		}
		input = input[index+3:]
	}
	parsed, err := url.Parse(scheme + "://" + input)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.Opaque != "" {
		return "", true
	}
	host := strings.TrimSuffix(strings.ToLower(parsed.Hostname()), ".")
	if host == "" {
		return "", true
	}
	return host, host != entry
}

// ConfiguredDomains returns normalized, unique DOMAIN entries and logs each
// normalization once when the environment value changes.
func ConfiguredDomains() []string {
	raw := os.Getenv("DOMAIN")
	configuredDomainsState.Lock()
	defer configuredDomainsState.Unlock()
	if configuredDomainsState.loaded && configuredDomainsState.raw == raw {
		return append([]string(nil), configuredDomainsState.domains...)
	}
	domains := normalizeDomainEntries(raw)
	seen := make(map[string]struct{})
	for _, entry := range strings.Split(raw, ",") {
		domain, changed := NormalizeDomainEntry(entry)
		if domain == "" {
			if strings.TrimSpace(entry) != "" {
				log.Printf("WARN invalid DOMAIN entry skipped")
			}
			continue
		}
		if _, exists := seen[domain]; exists {
			log.Printf("INFO duplicate DOMAIN entry collapsed: %s", domain)
			continue
		}
		seen[domain] = struct{}{}
		if changed {
			log.Printf("INFO DOMAIN entry normalized: %s", domain)
		}
	}
	configuredDomainsState.raw = raw
	configuredDomainsState.domains = domains
	configuredDomainsState.loaded = true
	return append([]string(nil), domains...)
}

func normalizeDomainEntries(raw string) []string {
	domains := make([]string, 0)
	seen := make(map[string]struct{})
	for _, entry := range strings.Split(raw, ",") {
		domain, _ := NormalizeDomainEntry(entry)
		if domain == "" {
			continue
		}
		if _, exists := seen[domain]; exists {
			continue
		}
		seen[domain] = struct{}{}
		domains = append(domains, domain)
	}
	return domains
}

// LiveReload per AI.md PART 8 NON-NEGOTIABLE
// Watches config file and reloads on changes

// ReloadCallback is called when configuration is reloaded
type ReloadCallback func(*AppConfig)

// ConfigWatcher watches for config file changes
type ConfigWatcher struct {
	configPath      string
	appConfig       *AppConfig
	callbacks       []ReloadCallback
	stopChan        chan struct{}
	lastFingerprint [32]byte
}

// NewWatcher creates a new config watcher
func NewWatcher(configPath string, appConfig *AppConfig) *ConfigWatcher {
	return &ConfigWatcher{
		configPath:      configPath,
		appConfig:       appConfig,
		callbacks:       make([]ReloadCallback, 0),
		stopChan:        make(chan struct{}),
		lastFingerprint: configFilesFingerprint(configPath),
	}
}

// OnReload registers a callback for config reload events
func (w *ConfigWatcher) OnReload(callback ReloadCallback) {
	w.callbacks = append(w.callbacks, callback)
}

// Start begins watching for config changes
func (w *ConfigWatcher) Start() {
	go w.watch()
}

// Stop stops watching for config changes
func (w *ConfigWatcher) Stop() {
	close(w.stopChan)
}

// watch polls the config file for changes
func (w *ConfigWatcher) watch() {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-w.stopChan:
			return
		case <-ticker.C:
			fingerprint := configFilesFingerprint(w.configPath)
			if fingerprint != w.lastFingerprint {
				w.lastFingerprint = fingerprint
				w.reload()
			}
		}
	}
}

// reload reloads the configuration and notifies callbacks
func (w *ConfigWatcher) reload() {
	data, dropins, overrides, err := loadMergedConfig(w.configPath)
	if err != nil {
		fmt.Printf("⚠️  Failed to read config for reload: %v\n", err)
		return
	}
	// Start from defaults and overlay the file; unknown or legacy keys are
	// ignored rather than fatal (AI.md PART 5 never declares them errors).
	// A genuine parse failure keeps the currently loaded config.
	newCfg := DefaultAppConfig()
	if err := UnmarshalConfigYAML(data, newCfg); err != nil {
		fmt.Printf("⚠️  Failed to parse config for reload: %v\n", err)
		return
	}

	// Invalid values are warned about and replaced with defaults, same as startup
	validateConfig(newCfg)
	databaseDriver := strings.ToLower(strings.TrimSpace(newCfg.Server.Database.Driver))
	if databaseDriver == "" || databaseDriver == "sqlite" || databaseDriver == "sqlite2" || databaseDriver == "sqlite3" {
		resolvedPath, err := ResolveSQLiteDatabasePath(newCfg.Server.Database.URL, w.appConfig.Runtime.DataDir)
		if err != nil {
			fmt.Printf("⚠️  Failed to reload config: invalid server.database.url: %v\n", err)
			return
		}
		newCfg.Server.Database.URL = resolvedPath
	}
	logConfigSources(dropins, overrides, newCfg.Server.Mode == "debug")

	// Keep restart-required values at their active settings until the process
	// restarts. Other settings in the new configuration apply immediately.
	restartReasons := preserveRestartRequiredSettings(w.appConfig, newCfg)
	pendingRestart := len(restartReasons) > 0

	*w.appConfig = *newCfg
	w.appConfig.PendingRestart = pendingRestart
	w.appConfig.RestartReasons = restartReasons

	if pendingRestart {
		fmt.Printf("⚠️  Configuration change requires restart (%s)\n",
			strings.Join(restartReasons, ", "))
	}
	fmt.Printf("🔄 Configuration reloaded\n")

	// Notify callbacks
	for _, callback := range w.callbacks {
		callback(w.appConfig)
	}
}

func preserveRestartRequiredSettings(current, next *AppConfig) []string {
	var reasons []string
	if next.Server.Port != current.Server.Port {
		next.Server.Port = current.Server.Port
		reasons = append(reasons, "server.port")
	}
	if next.Server.Address != current.Server.Address {
		next.Server.Address = current.Server.Address
		reasons = append(reasons, "server.address")
	}
	if next.Server.SSL.Enabled != current.Server.SSL.Enabled {
		next.Server.SSL.Enabled = current.Server.SSL.Enabled
		reasons = append(reasons, "server.ssl.enabled")
	}
	if next.Server.SSL.CertPath != current.Server.SSL.CertPath {
		next.Server.SSL.CertPath = current.Server.SSL.CertPath
		reasons = append(reasons, "server.ssl.cert_path")
	}
	if next.Server.Database != current.Server.Database {
		next.Server.Database = current.Server.Database
		reasons = append(reasons, "server.database")
	}
	if next.Server.Daemonize != current.Server.Daemonize {
		next.Server.Daemonize = current.Server.Daemonize
		reasons = append(reasons, "server.daemonize")
	}
	if next.Server.PIDFile != current.Server.PIDFile {
		next.Server.PIDFile = current.Server.PIDFile
		reasons = append(reasons, "server.pidfile")
	}
	return reasons
}

func configFilesFingerprint(configPath string) [32]byte {
	var content bytes.Buffer
	paths := []string{configPath, filepath.Join(filepath.Dir(configPath), "secrets.yml")}
	dropDir := filepath.Join(filepath.Dir(configPath), "yaml.d")
	if info, statErr := os.Lstat(dropDir); statErr == nil {
		fmt.Fprintf(&content, "dir:%s:%o:%d\x00", dropDir, info.Mode(), info.ModTime().UnixNano())
	} else {
		content.WriteString("dir-missing\x00")
	}
	entries, err := os.ReadDir(dropDir)
	if err == nil {
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, entry := range entries {
			name := entry.Name()
			if strings.HasPrefix(name, ".") || (!strings.HasSuffix(name, ".yml") && !strings.HasSuffix(name, ".yaml")) {
				continue
			}
			paths = append(paths, filepath.Join(dropDir, name))
		}
	}
	for _, path := range paths {
		if info, statErr := os.Lstat(path); statErr == nil {
			fmt.Fprintf(&content, "%s:%o:%d\x00", path, info.Mode(), info.ModTime().UnixNano())
			if info.Mode()&os.ModeSymlink != 0 {
				if targetInfo, targetErr := os.Stat(path); targetErr == nil {
					fmt.Fprintf(&content, "target:%o:%d\x00", targetInfo.Mode(), targetInfo.ModTime().UnixNano())
				}
			}
		}
		data, readErr := os.ReadFile(path)
		content.WriteString(path)
		content.WriteByte(0)
		if readErr != nil {
			content.WriteString(readErr.Error())
		} else {
			content.Write(data)
		}
		content.WriteByte(0)
	}

	assetsDir := filepath.Join(filepath.Dir(configPath), "assets")
	if err := filepath.WalkDir(assetsDir, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			content.WriteString(walkErr.Error())
			content.WriteByte(0)
			return nil
		}
		info, infoErr := os.Lstat(path)
		if infoErr != nil {
			content.WriteString(infoErr.Error())
			content.WriteByte(0)
			return nil
		}
		relativePath, relErr := filepath.Rel(assetsDir, path)
		if relErr != nil {
			return relErr
		}
		fmt.Fprintf(&content, "%s:%o:%d:%d", relativePath, info.Mode(), info.ModTime().UnixNano(), info.Size())
		content.WriteByte(0)
		if info.Mode()&os.ModeSymlink != 0 {
			if target, targetErr := os.Readlink(path); targetErr == nil {
				content.WriteString(target)
				content.WriteByte(0)
			}
		} else if info.Mode().IsRegular() {
			data, readErr := os.ReadFile(path)
			if readErr != nil {
				content.WriteString(readErr.Error())
			} else {
				content.Write(data)
			}
			content.WriteByte(0)
		}
		return nil
	}); err != nil {
		content.WriteString(err.Error())
		content.WriteByte(0)
	}
	return sha256.Sum256(content.Bytes())
}

func logConfigSources(dropins, overrides []string, debug bool) {
	for _, file := range dropins {
		log.Printf("INFO config drop-in loaded: %s", file)
	}
	if debug {
		for _, key := range overrides {
			log.Printf("DEBUG config override: %s", key)
		}
	}
}

// Reload forces a configuration reload
func (w *ConfigWatcher) Reload() error {
	w.reload()
	return nil
}

// GetDisplayHost returns the appropriate host for display per AI.md PART 8
// Never shows: 0.0.0.0, 127.0.0.1, localhost, [::]
// Uses global IP if dev TLD or localhost detected
// ParsePorts splits the configured Server.Port into the HTTP and HTTPS ports
// per AI.md PART 15 "Port Configuration (Project-Wide, NON-NEGOTIABLE)".
//
// Rules:
//   - Two comma-separated ports: first = HTTP, second = HTTPS ("80,443").
//   - Single port: HTTP by default.
//   - Single port 443: HTTPS-only mode.
//   - CONFIG(ssl.enabled) overrides a single port from HTTP to HTTPS.
//
// An empty return value for either port means that protocol is not served.
func ParsePorts(portStr string, sslEnabled bool) (httpPort, httpsPort string) {
	parts := make([]string, 0, 2)
	for _, p := range strings.Split(portStr, ",") {
		if p = strings.TrimSpace(p); p != "" {
			parts = append(parts, p)
		}
	}

	switch {
	case len(parts) == 0:
		return "", ""
	case len(parts) >= 2:
		return parts[0], parts[1]
	default:
		single := parts[0]
		if single == "443" || sslEnabled {
			return "", single
		}
		return single, ""
	}
}

func GetDisplayHost(_ *AppConfig) string {
	fqdn := GetFQDN()

	// If valid production FQDN and not localhost, use it (lines 2443-2445)
	if !isDevTLD(fqdn) && !isLoopback(fqdn) {
		return fqdn
	}

	// Dev TLD or localhost - use global IP instead (lines 2448-2454)
	if ipv6 := getGlobalIPv6(); ipv6 != "" {
		return "[" + ipv6 + "]"
	}
	if ipv4 := getGlobalIPv4(); ipv4 != "" {
		return ipv4
	}

	return ""
}

// GetFQDN returns the best detected public host per AI.md PART 8.
func GetFQDN() string {
	hostname, _ := os.Hostname()
	return resolveFQDNFromDomains(ConfiguredDomains(), hostname, os.Getenv("HOSTNAME"), getGlobalIPv6(), getGlobalIPv4())
}

func resolveFQDNFromSources(domain, hostname, environmentHostname, ipv6, ipv4 string) string {
	return resolveFQDNFromDomains(normalizeDomainEntries(domain), hostname, environmentHostname, ipv6, ipv4)
}

func resolveFQDNFromDomains(domains []string, hostname, environmentHostname, ipv6, ipv4 string) string {
	for _, candidate := range domains {
		if candidate != "" && !isLoopback(candidate) {
			return candidate
		}
	}
	for _, candidate := range []string{hostname, environmentHostname} {
		if candidate = strings.TrimSpace(candidate); candidate != "" && !isLoopback(candidate) {
			return candidate
		}
	}
	if ipv6 != "" {
		return ipv6
	}
	if ipv4 != "" {
		return ipv4
	}
	return ""
}

// isLoopback checks if host is a loopback address per AI.md PART 8
func isLoopback(host string) bool {
	host = strings.TrimSpace(host)
	if parsedHost, _, err := net.SplitHostPort(host); err == nil {
		host = parsedHost
	}
	host = strings.Trim(strings.TrimSuffix(host, "."), "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

// isDevTLD checks if FQDN is a dev TLD per AI.md PART 8
func isDevTLD(fqdn string) bool {
	lower := strings.ToLower(fqdn)
	if lower == "localhost" {
		return true
	}

	// Development TLD suffixes including dynamic project TLD
	devSuffixes := []string{
		".local", ".test", ".example", ".invalid",
		".localhost", ".lan", ".internal", ".home", ".localdomain",
		".home.arpa", ".intranet", ".corp", ".private",
		"." + paths.ProjectName,
	}
	for _, suffix := range devSuffixes {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	return false
}

type detectedInterfaceAddress struct {
	name string
	up   bool
	ip   net.IP
}

// getGlobalIPv6 returns the first public IPv6 address from a usable interface.
func getGlobalIPv6() string {
	return getPublicInterfaceIP(6)
}

// getGlobalIPv4 returns the first public IPv4 address from a usable interface.
func getGlobalIPv4() string {
	return getPublicInterfaceIP(4)
}

func getPublicInterfaceIP(version int) string {
	interfaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	addresses := make([]detectedInterfaceAddress, 0)
	for _, networkInterface := range interfaces {
		interfaceAddresses, addressErr := networkInterface.Addrs()
		if addressErr != nil {
			continue
		}
		for _, address := range interfaceAddresses {
			ip, _, parseErr := net.ParseCIDR(address.String())
			if parseErr == nil {
				addresses = append(addresses, detectedInterfaceAddress{
					name: networkInterface.Name,
					up:   networkInterface.Flags&net.FlagUp != 0,
					ip:   ip,
				})
			}
		}
	}
	return firstPublicInterfaceIP(addresses, version)
}

func firstPublicInterfaceIP(addresses []detectedInterfaceAddress, version int) string {
	for priority := 0; priority < 3; priority++ {
		for _, address := range addresses {
			if !address.up || isVirtualInterface(address.name) || interfacePriority(address.name) != priority {
				continue
			}
			if (version == 4 && address.ip.To4() == nil) || (version == 6 && address.ip.To4() != nil) {
				continue
			}
			if address.ip.IsGlobalUnicast() && !address.ip.IsPrivate() && !address.ip.IsLoopback() && !address.ip.IsLinkLocalUnicast() {
				return address.ip.String()
			}
		}
	}
	return ""
}

func interfacePriority(name string) int {
	for _, prefix := range []string{"eth", "en", "em"} {
		if strings.HasPrefix(name, prefix) {
			return 0
		}
	}
	for _, prefix := range []string{"wlan", "wl", "wifi"} {
		if strings.HasPrefix(name, prefix) {
			return 1
		}
	}
	return 2
}

func isVirtualInterface(name string) bool {
	for _, prefix := range []string{
		"lo", "docker", "br-", "veth", "incus", "lxc", "lxd", "virbr", "vnet",
		"tun", "tap", "wg", "tailscale", "utun", "podman", "cni", "flannel", "calico",
	} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// APIBasePath returns the versioned API base path per AI.md PART 14
// ("Always version ALL API routes: /api/{api_version}/..."), e.g. "/api/v1".
// Never hardcode "/api/v1" in route registration or path construction - use this.
func (c *AppConfig) APIBasePath() string {
	ver := c.Server.APIVersion
	if ver == "" {
		ver = "v1"
	}
	return "/api/" + ver
}

// GetPublicURL returns a startup URL using detected host sources, never server.fqdn.
// It returns an empty string when no host can be resolved.
func (c *AppConfig) GetPublicURL() string {
	httpPort, httpsPort := ParsePorts(c.Server.Port, c.Server.SSL.Enabled)
	protocol, port := "http", httpPort
	if c.Server.SSL.Enabled || httpsPort != "" {
		protocol, port = "https", httpsPort
	}
	return buildPublicURL(GetFQDN(), protocol, port, c.Server.BaseURL)
}

func buildPublicURL(host, protocol, port, baseURL string) string {
	host = strings.TrimSpace(host)
	if host == "" {
		return ""
	}
	if parsed := net.ParseIP(strings.Trim(host, "[]")); parsed != nil && parsed.To4() == nil {
		host = "[" + strings.Trim(host, "[]") + "]"
	}
	if (protocol == "http" && port == "80") || (protocol == "https" && port == "443") {
		port = ""
	}
	if port != "" {
		host += ":" + port
	}
	baseURL = strings.Trim(baseURL, "/")
	if baseURL != "" {
		baseURL = "/" + baseURL
	}
	return protocol + "://" + host + baseURL
}

// validateSEOVerification validates SEO verification codes per AI.md PART 16.
// Returns a list of fields with invalid values; empty = all OK.
// Invalid codes are logged but NOT rejected (server continues with them skipped).
func validateSEOVerification(v SEOVerificationConfig) []string {
	var bad []string
	if v.Google != "" && !seoVerifyPattern(`^[a-zA-Z0-9_-]{1,43}$`, v.Google) {
		bad = append(bad, "seo.verification.google")
	}
	if v.Bing != "" && !seoVerifyPattern(`^[A-F0-9]{1,32}$`, v.Bing) {
		bad = append(bad, "seo.verification.bing")
	}
	if v.Yandex != "" && !seoVerifyPattern(`^[a-f0-9]{1,32}$`, v.Yandex) {
		bad = append(bad, "seo.verification.yandex")
	}
	if v.Baidu != "" && !seoVerifyPattern(`^[a-zA-Z0-9]{1,32}$`, v.Baidu) {
		bad = append(bad, "seo.verification.baidu")
	}
	if v.Pinterest != "" && !seoVerifyPattern(`^[a-f0-9]{1,32}$`, v.Pinterest) {
		bad = append(bad, "seo.verification.pinterest")
	}
	if v.Facebook != "" && !seoVerifyPattern(`^[a-z0-9]{1,64}$`, v.Facebook) {
		bad = append(bad, "seo.verification.facebook")
	}
	for i, ct := range v.Custom {
		key := fmt.Sprintf("seo.verification.custom[%d]", i)
		if ct.Name == "" && ct.Property == "" {
			bad = append(bad, key+".name_or_property")
			continue
		}
		nameOrProp := ct.Name
		if nameOrProp == "" {
			nameOrProp = ct.Property
		}
		if !seoVerifyPattern(`^[a-zA-Z0-9_:-]{1,64}$`, nameOrProp) {
			bad = append(bad, key+".name_or_property")
		}
		if ct.Content == "" || len(ct.Content) > 256 {
			bad = append(bad, key+".content")
		}
	}
	return bad
}

// sanitizeSEOVerification removes invalid provider codes and custom tags so
// templates can only receive values that passed the PART 16 format checks.
func sanitizeSEOVerification(v *SEOVerificationConfig) []string {
	if v == nil {
		return nil
	}
	bad := validateSEOVerification(*v)
	invalid := make(map[string]struct{}, len(bad))
	for _, field := range bad {
		invalid[field] = struct{}{}
	}
	for _, provider := range []struct {
		key   string
		value *string
	}{
		{"google", &v.Google}, {"bing", &v.Bing}, {"yandex", &v.Yandex},
		{"baidu", &v.Baidu}, {"pinterest", &v.Pinterest}, {"facebook", &v.Facebook},
	} {
		if _, exists := invalid["seo.verification."+provider.key]; exists {
			*provider.value = ""
		}
	}
	custom := make([]SEOCustomTag, 0, len(v.Custom))
	for index, tag := range v.Custom {
		prefix := fmt.Sprintf("seo.verification.custom[%d]", index)
		invalidTag := false
		for field := range invalid {
			if strings.HasPrefix(field, prefix+".") {
				invalidTag = true
				break
			}
		}
		if !invalidTag {
			custom = append(custom, tag)
		}
	}
	v.Custom = custom
	return bad
}

func seoVerifyPattern(pattern, value string) bool {
	matched, err := regexp.MatchString(pattern, value)
	return err == nil && matched
}

func validateSEOOptions(cfg *SEOConfig, defaults SEOConfig) {
	if cfg == nil {
		return
	}
	if len(cfg.TitleSeparator) > 8 {
		fmt.Fprintf(os.Stderr, "Warning: invalid seo.title_separator, using default\n")
		cfg.TitleSeparator = defaults.TitleSeparator
	}
	if cfg.Canonical != "" {
		parsed, err := url.Parse(cfg.Canonical)
		if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
			fmt.Fprintf(os.Stderr, "Warning: invalid seo.canonical, using request origin\n")
			cfg.Canonical = defaults.Canonical
		}
	}
	if len(cfg.MetaTags) > 20 {
		fmt.Fprintf(os.Stderr, "Warning: invalid seo.meta_tags, using default\n")
		cfg.MetaTags = defaults.MetaTags
	} else {
		for name := range cfg.MetaTags {
			if !seoMetaNamePattern.MatchString(name) || isReservedSEOMetaName(name) {
				fmt.Fprintf(os.Stderr, "Warning: invalid seo.meta_tags key, ignoring custom tags\n")
				cfg.MetaTags = defaults.MetaTags
				break
			}
		}
	}
	if cfg.OpenGraph.Type == "" || !seoOpenGraphTypePattern.MatchString(cfg.OpenGraph.Type) {
		fmt.Fprintf(os.Stderr, "Warning: invalid seo.opengraph.type, using default\n")
		cfg.OpenGraph.Type = defaults.OpenGraph.Type
	}
	if cfg.Twitter.Card != "summary" && cfg.Twitter.Card != "summary_large_image" {
		fmt.Fprintf(os.Stderr, "Warning: invalid seo.twitter.card, using default\n")
		cfg.Twitter.Card = defaults.Twitter.Card
	}
}

func isReservedSEOMetaName(name string) bool {
	switch name {
	case "description", "keywords", "author", "robots", "viewport":
		return true
	default:
		return false
	}
}
