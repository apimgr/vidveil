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
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/apimgr/vidveil/src/common/connectionurl"
	"github.com/apimgr/vidveil/src/common/i18n"
	"github.com/apimgr/vidveil/src/common/terminal"
	paths "github.com/apimgr/vidveil/src/paths"
	"github.com/apimgr/vidveil/src/server/service/system"
	"golang.org/x/net/http/httpguts"
	"golang.org/x/net/publicsuffix"
	"gopkg.in/yaml.v3"
)

// paths.ProjectOrg and paths.ProjectName are defined in paths package

// apiVersionPattern validates Server.APIVersion per AI.md PART 14 ({api_version}
// examples: "v1", "v2"). Lowercase "v" followed by one or more digits.
var apiVersionPattern = regexp.MustCompile(`^v[0-9]+$`)
var bodySizePattern = regexp.MustCompile(`^([1-9][0-9]*)(B|KB|MB|GB)$`)
var seoMetaNamePattern = regexp.MustCompile(`^[a-z0-9:_.-]+$`)
var seoOpenGraphTypePattern = regexp.MustCompile(`^[a-z0-9_.-]{1,64}$`)
var llmsMarkdownLinkPattern = regexp.MustCompile(`\]\(([^)]*)\)`)
var invalidCustomLogTypeWarnings sync.Map

// Config holds all application configuration per AI.md spec
type ServerConfig struct {
	Server     ServerSettings           `yaml:"server"`
	Tracking   TrackingConfig           `yaml:"tracking"`
	Debug      DebugConfig              `yaml:"debug"`
	Config     ConfigDirectoryConfig    `yaml:"config,omitempty"`
	Data       DataConfig               `yaml:"data"`
	CLI        CLIConfig                `yaml:"cli"`
	Output     OutputConfig             `yaml:"output"`
	Web        WebConfig                `yaml:"web"`
	Search     SearchConfig             `yaml:"search"`
	Engines    EnginesConfig            `yaml:"engines"`
	ThirdParty ThirdPartyServicesConfig `yaml:"third_party"`

	// Runtime-only state (never serialised to YAML)
	// Set by ConfigWatcher when restart-required settings change.
	PendingRestart       bool     `yaml:"-" json:"-"`
	RestartReasons       []string `yaml:"-" json:"-"`
	GeneratedSecretKeys  []string `yaml:"-" json:"-"`
	GeneratedServerToken bool     `yaml:"-" json:"-"`
	SecretsUnreadable    bool     `yaml:"-" json:"-"`
	configSources        map[string]configSourceLocation
	suppressConfigErrors bool          `yaml:"-" json:"-"`
	Runtime              RuntimeConfig `yaml:"-" json:"-"`
	Version              string        `yaml:"-" json:"-"`
	CommitID             string        `yaml:"-" json:"-"`
	BuildEpoch           string        `yaml:"-" json:"-"`
	OfficialSite         string        `yaml:"-" json:"-"`
}

// ConfigDirectoryConfig retains the informational config.dir value from the
// configuration file. The file location is resolved before this value loads.
type ConfigDirectoryConfig struct {
	Dir string `yaml:"dir,omitempty"`
}

// OutputConfig controls server console color and emoji output. Pointers retain
// whether each value was explicitly set so environment defaults remain usable.
type OutputConfig struct {
	Color *bool `yaml:"color,omitempty"`
	Emoji *bool `yaml:"emoji,omitempty"`
}

type AppConfig = ServerConfig

type RuntimeConfig struct {
	ConfigPath     string
	ConfigDir      string
	DataDir        string
	CacheDir       string
	LogDir         string
	BackupDir      string
	PIDFile        string
	Address        string
	AddressSource  string
	Port           string
	PortSource     string
	BaseURL        string
	Mode           string
	ModeSource     string
	Color          string
	Language       string
	Debug          bool
	DebugSet       bool
	OutputColor    string
	OutputEmoji    string
	Daemon         bool
	DaemonSet      bool
	PIDFileSet     bool
	PeekDaemonize  bool
	Arguments      []string
	Command        []string
	Help           bool
	Version        bool
	Listener       net.Listener
	Ready          chan struct{}
	TestMode       bool
	ResetPerformed bool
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

func (content *BrandingPageContent) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("branding page content must be a mapping")
	}
	for index := 0; index+1 < len(node.Content); index += 2 {
		key, value := node.Content[index].Value, node.Content[index+1]
		switch key {
		case "format":
			if err := value.Decode(&content.Format); err != nil {
				return fmt.Errorf("decode branding content format: %w", err)
			}
		case "body":
			if err := content.Body.UnmarshalYAML(value); err != nil {
				return fmt.Errorf("decode branding content body: %w", err)
			}
		}
	}
	return nil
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
	SpecVersion string     `yaml:"spec_version,omitempty"`
	I18N        I18NConfig `yaml:"i18n"`
	// Port: single (HTTP) or dual (HTTP,HTTPS) e.g., "8090" or "8090,64453"
	Port    string `yaml:"port"`
	FQDN    string `yaml:"fqdn"`
	Host    string `yaml:"-"`
	Address string `yaml:"address"`
	// BaseURL is the URL path prefix per AI.md PART 12.
	// Priority: X-Forwarded-Prefix > X-Forwarded-Path > X-Script-Name > this value > "/"
	// CLI flag: --baseurl PATH.
	BaseURL string `yaml:"base_path"`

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

	// Token is the global operator token per AI.md PART 11 ("server.operator_token").
	// Auto-generated and written to secrets.yml on first run if absent or empty.
	// Grants full access to every resource and every sensitive server management
	// operation (PART 5 "Sensitive Operations": restore, mode change, PGP key ops).
	// Validated by SHA-256-hashing the inbound value and comparing against
	// SHA-256(server.operator_token) with crypto/subtle.ConstantTimeCompare - never with ==.
	Token string `yaml:"operator_token"`

	// Application branding per AI.md PART 16
	Branding ServerBrandingConfig `yaml:"branding"`

	// Daemonize is honored only for a manual start. Service managers and
	// containers keep the server in the foreground.
	Daemonize bool `yaml:"daemonize"`

	// PID file
	PIDFile bool `yaml:"pid_file"`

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

	// URLDetection controls trusted-proxy host learning per AI.md PART 5.
	URLDetection URLDetectionConfig `yaml:"url_detection"`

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
	Period            LocalizedContentBody `yaml:"period"`
	ExportAvailable   bool                 `yaml:"export_available"`
	DeletionAvailable bool                 `yaml:"deletion_available"`
}

// CookieCategoriesConfig holds the optional consent categories rendered in the
// privacy page Cookie Policy section (AI.md PART 12)
type CookieCategoriesConfig struct {
	PreferencesEnabled bool `yaml:"preferences_enabled"`
	AnalyticsEnabled   bool `yaml:"analytics_enabled"`
}

// ThirdPartyConfig lists third-party services that receive user data
type ThirdPartyConfig struct {
	Services []ThirdPartyService `yaml:"services"`
}

// ThirdPartyServicesConfig contains integrations declared by the application.
type ThirdPartyServicesConfig struct {
	Maps ThirdPartyMapsConfig `yaml:"maps"`
}

// ThirdPartyMapsConfig configures map tile and geocoding providers per AI.md PART 16.
type ThirdPartyMapsConfig struct {
	Enabled     bool   `yaml:"enabled"`
	Provider    string `yaml:"provider"`
	TileURL     string `yaml:"tile_url"`
	Attribution string `yaml:"attribution"`
	Proxy       bool   `yaml:"proxy"`
	GeocoderURL string `yaml:"geocoder_url"`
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
	ShowUntilAcknowledged bool   `yaml:"show_until_acknowledged"`
	Message               string `yaml:"message"`
	MessageIfSold         string `yaml:"message_if_sold"`
	PolicyText            string `yaml:"policy_text"`
	PolicyURL             string `yaml:"policy_url"`
	PolicyVersion         string `yaml:"policy_version"`
	ButtonsDecline        string `yaml:"buttons_decline"`
	ButtonsAccept         string `yaml:"buttons_accept"`
	ShowPreferences       bool   `yaml:"show_preferences"`
	PreferencesText       string `yaml:"preferences_text"`
}

// ConsentBannerConfig contains localized consent text for one request.
type ConsentBannerConfig struct {
	Message         string
	PolicyText      string
	PolicyURL       string
	DeclineText     string
	AcceptText      string
	ShowPreferences bool
	PreferencesText string
}

// GetConsentMessage returns the cookie-consent banner message, selecting
// Consent.MessageIfSold when Data.Sold is true, otherwise Consent.Message,
// per AI.md PART 12 "Cookie Consent Banner → Dynamic Message Selection".
func (p PrivacyConfig) GetConsentBanner(locale string) ConsentBannerConfig {
	message := p.Consent.Message
	if p.Data.Sold {
		message = p.Consent.MessageIfSold
	}
	if message == "" {
		message = i18n.Translate(locale, "privacy.consent.message")
	}
	policyText := p.Consent.PolicyText
	if policyText == "" {
		policyText = i18n.Translate(locale, "privacy.consent.policy_label")
	}
	policyURL := p.Consent.PolicyURL
	if policyURL == "" {
		policyURL = "/server/privacy"
	}
	declineText := p.Consent.ButtonsDecline
	if declineText == "" {
		declineText = i18n.Translate(locale, "privacy.consent.decline")
	}
	acceptText := p.Consent.ButtonsAccept
	if acceptText == "" {
		acceptText = i18n.Translate(locale, "privacy.consent.accept")
	}
	preferencesText := p.Consent.PreferencesText
	if preferencesText == "" {
		preferencesText = i18n.Translate(locale, "privacy.consent.preferences")
	}
	return ConsentBannerConfig{
		Message: message, PolicyText: policyText, PolicyURL: policyURL,
		DeclineText: declineText, AcceptText: acceptText,
		ShowPreferences: p.Consent.ShowPreferences, PreferencesText: preferencesText,
	}
}

// GetAnalyticsDescription returns the analytics cookie description with the
// data-sale suffix appended, selecting the sold suffix when Data.Sold is true,
// per AI.md PART 12 "Dynamic Privacy Messaging".
func (p PrivacyConfig) GetAnalyticsDescription(locale string) string {
	suffix := "privacy.cookies.analytics_suffix_not_sold"
	if p.Data.Sold {
		suffix = "privacy.cookies.analytics_suffix_sold"
	}
	return i18n.Translate(locale, "privacy.cookies.analytics") + " " + i18n.Translate(locale, suffix)
}

// GetRetentionPeriod resolves operator text or the translated built-in disclosure.
func (p PrivacyConfig) GetRetentionPeriod(locale string) string {
	fallback := i18n.Translate(locale, "privacy.retention.period")
	return p.Retention.Period.ResolveWithFallback(locale, fallback)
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
	// Mount /healthz on the same handler as /server/healthz when enabled.
	RootAlias bool `yaml:"root_alias"`
}

// TorConfig holds Tor-related configuration per AI.md PART 31
type TorConfig struct {
	// Start the hidden service when the Tor binary is available.
	Enabled bool `yaml:"enabled"`

	// Binary path (empty = auto-detect from PATH)
	Binary string `yaml:"binary"`
	Expose bool   `yaml:"expose"`

	// --- Outbound Network Settings ---
	// Use Tor network for outbound connections (engine queries)
	// Per PART 31: Particularly relevant for VidVeil to anonymize search queries
	UseNetwork bool `yaml:"use_network"`

	// OnionAddress is the .onion hostname for this service (without http:// prefix).
	// When set, requests whose Host header matches this value are treated as Tor requests.
	// Set automatically by the Tor service on startup; can also be set manually.
	OnionAddress string `yaml:"-"`

	// ContactEmail is the contact address shown in Tor responses (security.txt, contact pages).
	// If unset, no email is shown on Tor responses — never falls back to the clearnet email.
	ContactEmail string `yaml:"contact_email"`
}

// I2PConfig configures the I2P eepsite provider per AI.md PART 31.2.
type I2PConfig struct {
	Enabled    bool   `yaml:"enabled"`
	Expose     bool   `yaml:"expose"`
	Binary     string `yaml:"binary"`
	SAMAddress string `yaml:"sam_address"`
	Address    string `yaml:"-" json:"-"`
}

// DefaultI2PConfig returns the PART 31.2 settings with I2P disabled. The
// application config enables it by default only in an application container.
func DefaultI2PConfig() I2PConfig {
	return I2PConfig{}
}

// DefaultTorConfig returns the default Tor configuration per PART 31
func DefaultTorConfig() TorConfig {
	return TorConfig{
		Enabled: true,
		// auto-detect
		Binary: "",
		// outbound network use remains opt-in
		UseNetwork: false,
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
	Admin      ContactRoleConfig       `yaml:"admin"`
	Security   ContactRoleConfig       `yaml:"security"`
	Abuse      ContactRoleConfig       `yaml:"abuse"`
	Postmaster PostmasterContactConfig `yaml:"postmaster"`
	DPO        DPOContactConfig        `yaml:"dpo"`
	General    ContactRoleConfig       `yaml:"general"`
}

type PostmasterContactConfig struct {
	Email string `yaml:"email"`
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
	Cert        string            `yaml:"cert"`
	Key         string            `yaml:"key"`
	CertDir     string            `yaml:"-" json:"-"`
	MinVersion  string            `yaml:"min_version"`
	LetsEncrypt LetsEncryptConfig `yaml:"letsencrypt"`
}

// LetsEncryptConfig holds Let's Encrypt settings
type LetsEncryptConfig struct {
	Enabled        bool              `yaml:"enabled"`
	Domain         string            `yaml:"domain"`
	Domains        []string          `yaml:"domains,omitempty"`
	Email          string            `yaml:"email"`
	Challenge      string            `yaml:"challenge"`
	Staging        bool              `yaml:"staging"`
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
	Dir      string            `yaml:"dir,omitempty"`
	Level    string            `yaml:"level"`
	Compress bool              `yaml:"compress"`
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
	App      AppLogConfig                            `yaml:"app"`
	Remote   RemoteLogsConfig                        `yaml:"remote"`
	Protocol map[string]map[string]ProtocolLogConfig `yaml:"protocol"`
}

// ProtocolLogConfig stores options for a declared non-HTTP service log stream.
// It configures logging only and never enables or creates a service.
type ProtocolLogConfig struct {
	File string `yaml:"file"`
	Type string `yaml:"type"`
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

// LogDefaultsConfig supplies the access custom format and inherited rotation
// and retention policies.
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

func decodeLogSettings[T any](node *yaml.Node, defaults T) (T, bool, error) {
	decoded := defaults
	if err := node.Decode(&decoded); err != nil {
		var zero T
		return zero, false, err
	}
	return decoded, yamlMapValue(node, "compress") != nil, nil
}

func defaultLogsConfig() LogsConfig {
	verifyPeer := true
	return LogsConfig{
		Level:    "",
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
	apply := func(keep, rotate *string) {
		if *keep == "" {
			*keep = logs.Defaults.Keep
		}
		if *rotate == "" {
			*rotate = logs.Defaults.Rotate
		}
	}
	if logs.Access.Custom == "" {
		logs.Access.Custom = logs.Defaults.Custom
	}
	apply(&logs.Debug.Keep, &logs.Debug.Rotate)
	apply(&logs.Access.Keep, &logs.Access.Rotate)
	apply(&logs.Server.Keep, &logs.Server.Rotate)
	apply(&logs.Error.Keep, &logs.Error.Rotate)
	apply(&logs.Audit.Keep, &logs.Audit.Rotate)
	apply(&logs.Security.Keep, &logs.Security.Rotate)
	apply(&logs.Auth.Keep, &logs.Auth.Rotate)
	apply(&logs.App.Keep, &logs.App.Rotate)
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
	Keep     string `yaml:"keep,omitempty"`
	Rotate   string `yaml:"rotate,omitempty"`
}

func (settings *DebugLogConfig) UnmarshalYAML(node *yaml.Node) error {
	type plain DebugLogConfig
	decoded, _, err := decodeLogSettings(node, plain(defaultLogsConfig().Debug))
	if err != nil {
		return err
	}
	*settings = DebugLogConfig(decoded)
	return nil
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

func (settings *AccessLogConfig) UnmarshalYAML(node *yaml.Node) error {
	type plain AccessLogConfig
	decoded, _, err := decodeLogSettings(node, plain(defaultLogsConfig().Access))
	if err != nil {
		return err
	}
	*settings = AccessLogConfig(decoded)
	return nil
}

// ServerLogConfig holds server log settings
type ServerLogConfig struct {
	Enabled  bool   `yaml:"enabled"`
	Filename string `yaml:"filename,omitempty"`
	Format   string `yaml:"format"`
	Keep     string `yaml:"keep,omitempty"`
	Rotate   string `yaml:"rotate,omitempty"`
}

func (settings *ServerLogConfig) UnmarshalYAML(node *yaml.Node) error {
	type plain ServerLogConfig
	decoded, _, err := decodeLogSettings(node, plain(defaultLogsConfig().Server))
	if err != nil {
		return err
	}
	*settings = ServerLogConfig(decoded)
	return nil
}

// ErrorLogConfig holds error log settings per AI.md PART 11
type ErrorLogConfig struct {
	Enabled  bool   `yaml:"enabled"`
	Filename string `yaml:"filename,omitempty"`
	Format   string `yaml:"format"`
	Keep     string `yaml:"keep,omitempty"`
	Rotate   string `yaml:"rotate,omitempty"`
}

func (settings *ErrorLogConfig) UnmarshalYAML(node *yaml.Node) error {
	type plain ErrorLogConfig
	decoded, _, err := decodeLogSettings(node, plain(defaultLogsConfig().Error))
	if err != nil {
		return err
	}
	*settings = ErrorLogConfig(decoded)
	return nil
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
	Keep             string               `yaml:"keep,omitempty"`
	Rotate           string               `yaml:"rotate,omitempty"`
	Compress         string               `yaml:"compress"`
	Events           AuditLogEventsConfig `yaml:"events"`
	IncludeUserAgent bool                 `yaml:"include_user_agent"`
}

func (audit *AuditLogConfig) UnmarshalYAML(node *yaml.Node) error {
	type plainAuditLogConfig AuditLogConfig
	decoded, _, err := decodeLogSettings(node, plainAuditLogConfig(defaultLogsConfig().Audit))
	if err != nil {
		return err
	}
	*audit = AuditLogConfig(decoded)
	return nil
}

// SecurityLogConfig holds security log settings
type SecurityLogConfig struct {
	Enabled  bool   `yaml:"enabled"`
	Filename string `yaml:"filename,omitempty"`
	Format   string `yaml:"format"`
	Keep     string `yaml:"keep,omitempty"`
	Rotate   string `yaml:"rotate,omitempty"`
}

func (settings *SecurityLogConfig) UnmarshalYAML(node *yaml.Node) error {
	type plain SecurityLogConfig
	decoded, _, err := decodeLogSettings(node, plain(defaultLogsConfig().Security))
	if err != nil {
		return err
	}
	*settings = SecurityLogConfig(decoded)
	return nil
}

// AuthLogConfig holds authentication log settings per AI.md PART 11
// Default format: syslog (RFC 3164) for Fail2ban/SIEM integration
type AuthLogConfig struct {
	Enabled  bool   `yaml:"enabled"`
	Filename string `yaml:"filename,omitempty"`
	// Format: syslog (default), json
	Format string `yaml:"format"`
	Keep   string `yaml:"keep,omitempty"`
	Rotate string `yaml:"rotate,omitempty"`
}

func (settings *AuthLogConfig) UnmarshalYAML(node *yaml.Node) error {
	type plain AuthLogConfig
	decoded, _, err := decodeLogSettings(node, plain(defaultLogsConfig().Auth))
	if err != nil {
		return err
	}
	*settings = AuthLogConfig(decoded)
	return nil
}

// AppLogConfig holds general application log settings per AI.md PART 11
// Default format: logfmt (key=value pairs)
// Also known as {project_name}.log
type AppLogConfig struct {
	Enabled  bool   `yaml:"enabled"`
	Filename string `yaml:"filename,omitempty"`
	// Format: logfmt (default), json
	Format string `yaml:"format"`
	Keep   string `yaml:"keep,omitempty"`
	Rotate string `yaml:"rotate,omitempty"`
}

func (settings *AppLogConfig) UnmarshalYAML(node *yaml.Node) error {
	type plain AppLogConfig
	decoded, _, err := decodeLogSettings(node, plain(defaultLogsConfig().App))
	if err != nil {
		return err
	}
	*settings = AppLogConfig(decoded)
	return nil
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
	Requests       int `yaml:"requests"`
	Window         int `yaml:"window"`
	PrefixRequests int `yaml:"prefix_requests,omitempty"`
	GlobalRequests int `yaml:"global_requests,omitempty"`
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
	Trusted    []string `yaml:"trusted,omitempty"`
	IPHeader   string   `yaml:"ip_header,omitempty"`
}

// URLDetectionConfig controls trusted-proxy host learning per AI.md PART 5.
type URLDetectionConfig struct {
	Learning     bool   `yaml:"learning"`
	MinSamples   int    `yaml:"min_samples"`
	SampleWindow string `yaml:"sample_window"`
	LogChanges   bool   `yaml:"log_changes"`
	LiveReload   bool   `yaml:"live_reload"`
}

// DebugConfig controls optional diagnostics per AI.md PART 5 and PART 6.
type DebugConfig struct {
	Pprof                bool   `yaml:"pprof"`
	LogQueries           bool   `yaml:"log_queries"`
	LogCache             bool   `yaml:"log_cache"`
	LogBodies            bool   `yaml:"log_bodies"`
	MaxBodyLogSize       string `yaml:"max_body_log_size"`
	BlockProfileRate     int    `yaml:"block_profile_rate"`
	MutexProfileFraction int    `yaml:"mutex_profile_fraction"`
	RuntimeEndpoints     bool   `yaml:"runtime_endpoints"`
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

// SecurityConfig holds security-related settings per PART 11
type SecurityConfig struct {
	Dir        string                `yaml:"dir"`
	Allowlist  []AllowlistEntry      `yaml:"allowlist"`
	BlockedIPs []BlockedIPEntry      `yaml:"blocked_ips"`
	Blocklists BlocklistsConfig      `yaml:"blocklists"`
	Reports    SecurityReportsConfig `yaml:"reports"`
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
	Dir         string      `yaml:"dir,omitempty"`
	SecurityDir string      `yaml:"security_dir"`
	CVE         CVEConfig   `yaml:"nvd"`
	Trivy       TrivyConfig `yaml:"trivy"`
}

// CVEConfig holds NVD JSON 2.0 feed settings per AI.md PART 11.
type CVEConfig struct {
	Source string `yaml:"url"`
}

// TrivyConfig holds optional Trivy vulnerability database settings.
type TrivyConfig struct {
	Enabled bool   `yaml:"enabled"`
	Source  string `yaml:"url"`
}

// BackupConfig holds backup settings per AI.md PART 21
type BackupConfig struct {
	Dir                string                 `yaml:"dir,omitempty"`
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
	MaxBackups int `yaml:"daily"`
	// KeepWeekly: weekly backups (Sunday) to keep (0 = disabled)
	KeepWeekly int `yaml:"weekly"`
	// KeepMonthly: monthly backups (1st of month) to keep (0 = disabled)
	KeepMonthly int `yaml:"monthly"`
	// KeepYearly: yearly backups (Jan 1st) to keep (0 = disabled)
	KeepYearly int `yaml:"yearly"`
	// MaxTotalSize: hard cap on total backup directory size; percent ("10%") or absolute ("50G"); "" or "0" = disabled
	MaxTotalSize string `yaml:"max_size"`
}

// BackupEncryptionConfig holds backup encryption settings per AI.md PART 21
type BackupEncryptionConfig struct {
	// Enabled: true if backup password was set
	Enabled bool `yaml:"enabled"`
	// Password carries the canonical secrets.yml input and is never serialized to JSON.
	Password string `yaml:"password,omitempty" json:"-"`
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
	PDPATh   bool `yaml:"pdpa_th"`
	PDPASg   bool `yaml:"pdpa_sg"`
}

// IsEnabled reports whether "compliance mode" is active - true when any single
// regulatory standard is enabled. Per AI.md PART 21, this is what gates backup
// encryption being mandatory ("server.compliance.enabled: true").
func (c ComplianceConfig) IsEnabled() bool {
	return c.GDPR || c.CCPA || c.HIPAA || c.SOC2 || c.PCIDSS || c.ISO27001 ||
		c.FedRAMP || c.LGPD || c.PIPEDA || c.APPI || c.PDPATh || c.PDPASg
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
		{"pdpa_th", "PDPA Thailand (Personal Data Protection Act)", c.PDPATh},
		{"pdpa_sg", "PDPA Singapore (Personal Data Protection Act)", c.PDPASg},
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
type DatabaseConfig struct {
	Driver   string              `yaml:"driver"`
	URL      string              `yaml:"url"`
	Token    string              `yaml:"token"`
	Host     string              `yaml:"host"`
	Port     string              `yaml:"port"`
	Name     string              `yaml:"name"`
	Username string              `yaml:"user"`
	Password string              `yaml:"password"`
	TLS      DatabaseTLSConfig   `yaml:"tls"`
	Pool     DatabasePoolConfig  `yaml:"pool"`
	Cache    DatabaseCacheConfig `yaml:"cache"`
}

type DatabaseTLSConfig struct {
	Mode string `yaml:"mode"`
	CA   string `yaml:"ca"`
	Cert string `yaml:"cert"`
	Key  string `yaml:"key"`
}

// DatabaseCacheConfig holds external cache settings and internal mirror values.
type DatabaseCacheConfig struct {
	Path         string            `yaml:"-"`
	SyncInterval string            `yaml:"-"`
	MaxAge       string            `yaml:"-"`
	Type         string            `yaml:"type"`
	URL          string            `yaml:"url"`
	Host         string            `yaml:"host"`
	Port         int               `yaml:"port"`
	User         string            `yaml:"user"`
	Password     string            `yaml:"password"`
	DB           int               `yaml:"db"`
	TLS          DatabaseTLSConfig `yaml:"tls"`
	PoolSize     int               `yaml:"pool_size"`
	Timeout      string            `yaml:"timeout"`
	KeyPrefix    string            `yaml:"key_prefix"`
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
	Dir string `yaml:"dir,omitempty"`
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
	TLS           bool   `yaml:"tls"`
	TLSSkipVerify bool   `yaml:"tls_skip_verify"`
	TLSMode       string `yaml:"tls_mode"`
	// TLSCA, TLSCert, and TLSKey are names inside {config_dir}/ssl.
	TLSCA   string `yaml:"tls_ca"`
	TLSCert string `yaml:"tls_cert"`
	TLSKey  string `yaml:"tls_key"`
	// Connection pool
	PoolSize int `yaml:"pool_size"`
	MinIdle  int `yaml:"min_idle"`
	// Timeout is the Valkey/Redis operation timeout.
	Timeout string `yaml:"timeout"`
	// Prefix avoids key collisions across apps
	Prefix string `yaml:"prefix"`
	// TTL for search-result cache entries that do not define their own TTL.
	TTL string `yaml:"ttl"`
}

// WebConfig holds frontend settings per AI.md
// Note: Branding is under server.branding per AI.md PART 5/16, not here
type WebConfig struct {
	HSTS          WebHSTSConfig       `yaml:"hsts"`
	UI            UIConfig            `yaml:"ui"`
	Announcements AnnouncementsConfig `yaml:"announcements"`
	Robots        RobotsConfig        `yaml:"robots"`
	Headers       WebHeadersConfig    `yaml:"headers"`
	Security      WebSecurityConfig   `yaml:"security"`
	Reports       WebReportsConfig    `yaml:"reports"`
	CSP           CSPConfig           `yaml:"csp"`
	Footer        FooterConfig        `yaml:"footer"`
	// LLMS configures the AI-agent discovery document per AI.md PART 14.
	LLMS          LLMSConfig          `yaml:"llms"`
	CustomDomains CustomDomainsConfig `yaml:"custom_domains"`
}

// CustomDomainsConfig controls DNS-validated public request hosts per AI.md PART 8.
type CustomDomainsConfig struct {
	Enabled bool `yaml:"enabled"`
	Max     int  `yaml:"max"`
}

// WebHeadersConfig controls optional browser request-header behavior.
type WebHeadersConfig struct {
	COOP                             string  `yaml:"coop"`
	COEP                             string  `yaml:"coep"`
	CORP                             string  `yaml:"corp"`
	OriginAgentCluster               bool    `yaml:"origin_agent_cluster"`
	CrossDomainPolicies              string  `yaml:"cross_domain_policies"`
	DNSPrefetchControl               string  `yaml:"dns_prefetch_control"`
	HonorSecGPC                      bool    `yaml:"honor_sec_gpc"`
	HonorDNT                         bool    `yaml:"honor_dnt"`
	SecFetchValidation               bool    `yaml:"sec_fetch_validation"`
	ServerTimingInDebugOnly          bool    `yaml:"server_timing_in_debug_only"`
	ClearSiteDataOnConsentWithdrawal bool    `yaml:"clear_site_data_on_consent_withdrawal"`
	ClearSiteDataOnTokenRevocation   bool    `yaml:"clear_site_data_on_token_revocation"`
	ClearSiteDataExecutionContexts   bool    `yaml:"clear_site_data_execution_contexts"`
	NELEnabled                       bool    `yaml:"nel_enabled"`
	NELMaxAgeSeconds                 int     `yaml:"nel_max_age_seconds"`
	NELIncludeSubdomains             bool    `yaml:"nel_include_subdomains"`
	NELSampleRate                    float64 `yaml:"nel_sample_rate"`
}

// WebHSTSConfig controls the clearnet Strict-Transport-Security response.
type WebHSTSConfig struct {
	Enabled           bool `yaml:"enabled"`
	MaxAgeSeconds     int  `yaml:"max_age_seconds"`
	IncludeSubdomains bool `yaml:"include_subdomains"`
	Preload           bool `yaml:"preload"`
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

// FooterConfig holds footer settings. Cookie-consent banner text lives at
// server.privacy.consent and analytics configuration at tracking.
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
			CVE:         CVEConfig{Source: "https://nvd.nist.gov/feeds/json/cve/2.0"},
			Trivy:       TrivyConfig{Enabled: false, Source: "ghcr.io/aquasecurity/trivy-db:2"},
		},
		CLI:     CLIConfig{BinaryDownload: CLIBinaryDownloadConfig{Dir: "{data_dir}/cli"}},
		Server:  defaultServerSettings(fqdn, host, defaultPort, defaultAPIVersion),
		Debug:   defaultDebugConfig(),
		Web:     defaultWebConfig(fqdn, defaultAPIBase),
		Search:  defaultSearchConfig(),
		Engines: defaultEnginesConfig(),
	}
}

func defaultServerSettings(fqdn, host, defaultPort, defaultAPIVersion string) ServerSettings {
	return ServerSettings{
		SpecVersion: "",
		I18N:        I18NConfig{DefaultLanguage: "en", AvailableLanguages: defaultAvailableLanguages()},
		Port:        defaultPort, FQDN: fqdn, Host: host, Address: "[::]", BaseURL: "/", APIVersion: defaultAPIVersion, Mode: "production",
		Pages: defaultServerPagesConfig(), Tokens: TokensConfig{MaxLinked: 25, CookieMaxAge: "1y", IdlePurgeDays: 0}, Token: defaultBearerToken(),
		Security: defaultServerSecurityConfig(), Branding: defaultBrandingConfig(), SEO: defaultSEOConfig(), PIDFile: true,
		URLDetection: defaultURLDetectionConfig(),
		Contact:      defaultContactConfig(fqdn), Notifications: defaultNotificationsConfig(host), Schedule: defaultScheduleConfig(),
		SSL: defaultSSLConfig(), Metrics: defaultMetricsConfig(), Logs: defaultAppLogsConfig(), RateLimit: defaultRateLimitConfig(),
		Limits: defaultLimitsConfig(), Compression: defaultCompressionConfig(), TrustedProxies: defaultTrustedProxiesConfig(),
		CORS: defaultCORSConfig(), SecurityHeaders: defaultSecurityHeadersConfig(), Session: defaultSessionConfig(),
		Database: defaultDatabaseConfig(), Cache: defaultCacheConfig(), GeoIP: defaultGeoIPConfig(),
		// AI.md PART 21 defaults to one daily backup and disables weekly/monthly/yearly retention.
		Backup: defaultBackupConfig(), Maintenance: defaultMaintenanceConfig(), Restore: DefaultRestoreConfig(),
		// Tor auto-enables its hidden service when the binary is present; outbound traffic remains disabled.
		Tor: DefaultTorConfig(), I2P: defaultApplicationI2PConfig(), Update: defaultUpdateConfig(), Privacy: defaultPrivacyConfig(),
	}
}

func defaultSSLConfig() SSLConfig {
	return SSLConfig{Enabled: false, MinVersion: "TLS1.2", LetsEncrypt: LetsEncryptConfig{Enabled: false, Challenge: "http-01"}}
}

func defaultDebugConfig() DebugConfig {
	return DebugConfig{Pprof: true, LogQueries: true, LogCache: true, MaxBodyLogSize: "10KB", BlockProfileRate: 1, MutexProfileFraction: 1, RuntimeEndpoints: true}
}

func defaultURLDetectionConfig() URLDetectionConfig {
	return URLDetectionConfig{Learning: true, MinSamples: 3, SampleWindow: "5m", LogChanges: true, LiveReload: true}
}

func defaultApplicationI2PConfig() I2PConfig {
	cfg := DefaultI2PConfig()
	cfg.Enabled = system.IsApplicationContainer()
	return cfg
}

func defaultPrivacyConfig() PrivacyConfig {
	return PrivacyConfig{
		Consent:    defaultConsentConfig(),
		Data:       defaultPrivacyDataConfig(),
		Retention:  PrivacyRetentionConfig{ExportAvailable: true, DeletionAvailable: true},
		Cookies:    defaultCookieCategoriesConfig(),
		ThirdParty: ThirdPartyConfig{Services: []ThirdPartyService{}},
		Content:    defaultPrivacyContentConfig(),
	}
}

func defaultConsentConfig() ConsentConfig {
	return ConsentConfig{
		ShowUntilAcknowledged: true, ShowPreferences: true,
		Message:       "In accordance with the EU GDPR law this message is being displayed. We use cookies for essential site functionality and, with your consent, for preferences and analytics. Your data is stored on our servers and is never sold.",
		MessageIfSold: "In accordance with the EU GDPR law this message is being displayed. We use cookies for essential site functionality and, with your consent, for preferences and analytics. Your data may be shared with or sold to third parties as described in our Privacy Policy.",
		PolicyURL:     "/server/privacy", PolicyText: "Privacy Policy", PolicyVersion: "1",
		ButtonsDecline: "Decline", ButtonsAccept: "I Agree", PreferencesText: "Manage Preferences",
	}
}

func defaultPrivacyDataConfig() PrivacyDataConfig {
	return PrivacyDataConfig{
		Sold: false, StoredOnServer: true,
		Sharing: []SharingCondition{
			{Condition: "analytics", When: "Tracking configured and user consents", Data: "Anonymized page views, browser type, and country"},
			{Condition: "email", When: "SMTP configured for sending emails", Data: "Email address and message content"},
			{Condition: "user_initiated", When: "User explicitly shares content", Data: "The content the user chooses to share"},
		},
	}
}

func defaultCookieCategoriesConfig() CookieCategoriesConfig {
	return CookieCategoriesConfig{
		PreferencesEnabled: true,
		AnalyticsEnabled:   true,
	}
}

func defaultPrivacyContentConfig() PrivacyContentConfig {
	return PrivacyContentConfig{
		DataCollection:  "We process request metadata such as IP addresses for security and abuse prevention. Search queries are sent to the video engines selected for a search. Queries that pass privacy filters may appear in public recent-search feeds; these bounded entries stay in process memory and are cleared on restart. Configured access logs can include request URLs. Optional analytics records usage only after consent.",
		DataUsage:       "Data is used to provide search, maintain service security, and improve reliability. Data is not sold or used for targeted advertising.",
		DataUsageIfSold: "Data is used to provide and secure the service. Some data may be shared or sold as described in the configured third-party services and applicable rights below.",
		DataSecurity:    "Security controls protect service data. Access logs are retained for up to 30 days, and API token identifiers are stored as hashes.",
	}
}

func defaultMetricsConfig() MetricsConfig {
	return MetricsConfig{
		Enabled: true, Root: MetricsRootConfig{Enabled: true},
		Auth:          MetricsAuthConfig{AllowUnauthenticated: false, Tokens: MetricsTokensConfig{}},
		IncludeSystem: true, IncludeRuntime: true,
		DurationBuckets: []float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10},
		SizeBuckets:     []float64{100, 1000, 10000, 100000, 1000000, 10000000},
	}
}

func defaultRateLimitConfig() RateLimitConfig {
	return RateLimitConfig{
		Read: RateLimitClassConfig{Requests: 120, Window: 60}, Write: RateLimitClassConfig{Requests: 10, Window: 60},
		Health: RateLimitClassConfig{Requests: 120, Window: 60}, Strict: RateLimitClassConfig{Requests: 10, Window: 900},
		AuthFailures: RateLimitClassConfig{Requests: 5, Window: 900, PrefixRequests: 20, GlobalRequests: 1000}, GlobalBurst: 240,
	}
}

func defaultLimitsConfig() LimitsConfig {
	return LimitsConfig{MaxBodySize: "10MB", ReadTimeout: "30s", WriteTimeout: "30s", IdleTimeout: "120s"}
}

func defaultCompressionConfig() CompressionConfig {
	return CompressionConfig{Enabled: true, Level: 5, Types: []string{"text/html", "text/css", "text/javascript", "application/json", "application/xml"}}
}

func defaultTrustedProxiesConfig() TrustedProxiesConfig {
	return TrustedProxiesConfig{Additional: []string{}, IPHeader: "auto"}
}

func defaultCORSConfig() CORSConfig {
	return CORSConfig{AllowedOrigins: []string{"*"}, AllowCredentials: false, MaxAge: 86400}
}

func defaultSecurityHeadersConfig() SecurityHeadersConfig {
	return SecurityHeadersConfig{
		Enabled: true, HSTS: true, HSTSMaxAge: 31536000, XFrameOptions: "SAMEORIGIN",
		XContentTypeOptions: "nosniff", XXSSProtection: "1; mode=block", ReferrerPolicy: "strict-origin-when-cross-origin",
	}
}

// Strict SameSite cookies reject cross-site attachment before CSRF token checks.
func defaultSessionConfig() SessionConfig {
	return SessionConfig{CookieName: "session_id", MaxAge: 2592000, Secure: "auto", HTTPOnly: true, SameSite: "strict"}
}

func defaultDatabaseConfig() DatabaseConfig {
	return DatabaseConfig{
		Driver: "sqlite", URL: "", Host: "localhost", Name: "vidveil", Username: "vidveil",
		Pool:  DatabasePoolConfig{MaxOpen: 25, MaxIdle: 5, MaxLifetime: "5m", MaxIdleTime: "1m"},
		Cache: DatabaseCacheConfig{Path: "{data_dir}/db/cache.db", SyncInterval: "30s", MaxAge: "1h"},
	}
}

func defaultCacheConfig() CacheConfig {
	return CacheConfig{Type: "memory", Host: "localhost", Port: 6379, PoolSize: 10, MinIdle: 2, Timeout: "5s", Prefix: "vidveil:", TTL: "1h", TLSSkipVerify: true}
}

func defaultGeoIPConfig() GeoIPConfig {
	return GeoIPConfig{
		DenyCountries: []string{}, AllowCountries: []string{}, UnknownBehavior: "allow", TorBehavior: "allow",
		Presets: map[string][]string{}, ContentRestrictions: map[string][]string{},
	}
}

func defaultBackupConfig() BackupConfig {
	return BackupConfig{
		Retention:  BackupRetentionConfig{MaxBackups: 1, KeepWeekly: 0, KeepMonthly: 0, KeepYearly: 0, MaxTotalSize: "10%"},
		Encryption: BackupEncryptionConfig{Enabled: false},
	}
}

func defaultMaintenanceConfig() MaintenanceConfig {
	return MaintenanceConfig{
		SelfHealing: MaintenanceSelfHealingConfig{RetryInterval: "30s", MaxAttempts: 0},
		Cleanup:     MaintenanceCleanupConfig{DiskThreshold: 90, LogRetentionDays: 7},
		Notify:      MaintenanceNotifyConfig{OnEnter: true, OnExit: true},
	}
}

func defaultUpdateConfig() UpdateConfig {
	return UpdateConfig{Branch: "stable", AutoInstall: false, DeferDays: 0, CLIMinVersion: ""}
}

func defaultServerSecurityConfig() SecurityConfig {
	return SecurityConfig{
		EncryptionKey: generateToken(32), Reports: SecurityReportsConfig{RetentionDays: 365},
		Blocklists: BlocklistsConfig{Enabled: true, AutoUpdate: true, Action: "reject", LogBlocked: true, ExtraSources: []BlocklistSource{}},
	}
}

func defaultBrandingConfig() ServerBrandingConfig {
	return ServerBrandingConfig{Title: "vidveil", Tagline: "Privacy-first video search", Description: "Privacy-respecting adult video search"}
}

func defaultSEOConfig() SEOConfig {
	return SEOConfig{
		TitleSeparator: " - ", MetaTags: map[string]string{}, OpenGraph: OpenGraphConfig{Enabled: true, Type: "website"},
		Twitter: TwitterCardConfig{Enabled: true, Card: "summary_large_image"}, Sitemap: SEOSitemapConfig{MaxURLs: 50000},
		Feed: SEOFeedConfig{MaxItems: 50},
	}
}

func defaultServerPagesConfig() ServerPagesConfig {
	return ServerPagesConfig{
		Contact: ServerContactPagesConfig{
			Enabled: true, Captcha: "simple", SuccessMessage: "Thank you for your message. We'll respond soon.",
			Antispam: ContactAntispamConfig{
				Honeypot: true, MinFillSeconds: 3, MaxAgeSeconds: 43200,
				PerIP: 5, PerEmail: 3, Global: 60, Window: "1h", MaxLinks: 10,
				ReviewMinSeconds: 2, ReviewMaxSeconds: 900,
				RejectMarkup: true, Strikes: 3, BanHours: 24, DuplicateWindowHours: 24,
			},
		},
		Help: ServerHelpPagesConfig{Content: LocalizedContentBody{Text: DefaultHelpContent}, MCP: vidveilMCPHelp},
	}
}

func defaultWebConfig(fqdn, defaultAPIBase string) WebConfig {
	return WebConfig{
		CustomDomains: CustomDomainsConfig{Enabled: true, Max: 50},
		HSTS:          WebHSTSConfig{Enabled: true, MaxAgeSeconds: 63072000, IncludeSubdomains: true, Preload: true},
		Headers: WebHeadersConfig{
			COOP: "unsafe-none", COEP: "unsafe-none", CORP: "cross-origin", OriginAgentCluster: true,
			CrossDomainPolicies: "none", HonorSecGPC: true, SecFetchValidation: true,
			ServerTimingInDebugOnly: true, ClearSiteDataOnConsentWithdrawal: true,
			ClearSiteDataOnTokenRevocation: true, NELEnabled: true, NELMaxAgeSeconds: 2592000,
			NELIncludeSubdomains: true, NELSampleRate: 1,
		},
		Reports:       WebReportsConfig{RateLimitPerMinute: 60, RateLimitPerIPBurst: 10},
		LLMS:          LLMSConfig{IncludeEndpoints: true, IncludeSchemas: false, CustomSections: []LLMSSection{}},
		UI:            UIConfig{Theme: "dark"},
		Announcements: AnnouncementsConfig{Enabled: true, Messages: []Announcement{}},
		Robots:        RobotsConfig{Allow: []string{"/"}, Deny: []string{"/search", "/api/"}},
		Security: WebSecurityConfig{
			Contact: "security@" + fqdn, Keyservers: []string{"keys.openpgp.org"}, DisclosureWindowDays: 90,
			ReportURL: "https://github.com/" + paths.ProjectOrg + "/" + paths.ProjectName + "/security/advisories/new",
		},
		CSP:    CSPConfig{Enabled: true, Mode: "enforce", ReportsEnabled: true, ReportsSampleRate: 1.0},
		Footer: FooterConfig{},
	}
}

func defaultAppLogsConfig() LogsConfig {
	return LogsConfig{
		Level: "", Defaults: defaultAppLogDefaults(), Debug: defaultAppLogDebug(),
		Access: defaultAppLogAccess(), Server: defaultAppLogServer(), Error: defaultAppLogError(),
		Audit: defaultAppLogAudit(), Security: defaultAppLogSecurity(), Auth: defaultAppLogAuth(),
		App: defaultAppLogApp(), Remote: defaultLogsConfig().Remote,
	}
}

func defaultAppLogDefaults() LogDefaultsConfig {
	return LogDefaultsConfig{Custom: "", Keep: "none", Rotate: "weekly,50MB"}
}

func defaultAppLogDebug() DebugLogConfig {
	return DebugLogConfig{Enabled: false, Filename: "debug.log", Format: "text", Keep: "none", Rotate: "weekly,50MB"}
}

func defaultAppLogAccess() AccessLogConfig {
	return AccessLogConfig{Filename: "access.log", Format: "apache", Keep: "none", Rotate: "monthly"}
}

func defaultAppLogServer() ServerLogConfig {
	return ServerLogConfig{Filename: "server.log", Format: "text", Keep: "none", Rotate: "weekly,50MB"}
}

func defaultAppLogError() ErrorLogConfig {
	return ErrorLogConfig{Filename: "error.log", Format: "text", Keep: "none", Rotate: "weekly,50MB"}
}

func defaultAppLogAudit() AuditLogConfig {
	return AuditLogConfig{
		Enabled: true, Filename: "audit.log", Format: "json", Keep: "none", Rotate: "daily",
		Compress: "", IncludeUserAgent: true,
		Events: AuditLogEventsConfig{Configuration: true, Security: true, Backup: true, Server: true},
	}
}

func defaultAppLogSecurity() SecurityLogConfig {
	return SecurityLogConfig{Enabled: true, Filename: "security.log", Format: "fail2ban", Keep: "none", Rotate: "weekly,50MB"}
}

func defaultAppLogAuth() AuthLogConfig {
	return AuthLogConfig{Enabled: true, Filename: "auth.log", Format: "syslog", Keep: "none", Rotate: "weekly,50MB"}
}

func defaultAppLogApp() AppLogConfig {
	return AppLogConfig{Enabled: true, Filename: "vidveil.log", Format: "logfmt", Keep: "none", Rotate: "weekly,50MB"}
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
			"ssl_renewal":         {Schedule: "0 3 * * *", Enabled: true},
			"geoip_update":        {Schedule: "0 3 * * 0", Enabled: true, RetryOnFail: true, RetryDelay: "1h"},
			"blocklist_update":    {Schedule: "0 4 * * *", Enabled: true, RetryOnFail: true, RetryDelay: "1h"},
			"security_cleanup":    {Schedule: "30 3 * * *", Enabled: true},
			"keyserver_retry":     {Schedule: "@every 15m", Enabled: true},
			"cve_update":          {Schedule: "0 5 * * *", Enabled: true, RetryOnFail: true, RetryDelay: "5m"},
			"cookie_key_rotation": {Schedule: "20 3 * * *", Enabled: true},
			"update_check":        {Schedule: "0 6 * * *", Enabled: true},
			"token_cleanup":       {Schedule: "@every 15m", Enabled: true},
			"ip_block_cleanup":    {Schedule: "@every 1m", Enabled: true},
			"log_rotation":        {Schedule: "0 0 * * *", Enabled: true},
			"backup_daily":        {Schedule: "0 2 * * *", Enabled: true},
			"backup_hourly":       {Schedule: "@hourly", Enabled: false},
			"disk_check":          {Schedule: "@every 5m", Enabled: true},
			"database_check":      {Schedule: "@every 1m", Enabled: true},
			"healthcheck_self":    {Schedule: "@every 5m", Enabled: true},
			"health_probe":        {Schedule: "@every 30s", Enabled: true},
			"public_ip_refresh":   {Schedule: "@every 12h", Enabled: true},
			"tor_health":          {Schedule: "@every 10m", Enabled: true},
			"i2p_health":          {Schedule: "@every 10m", Enabled: true},
		},
	}
}

func defaultContactConfig(fqdn string) ContactConfig {
	adminEmail := ""
	securityEmail := ""
	abuseEmail := ""
	postmasterEmail := ""
	if fqdn != "" {
		adminEmail = "webmaster@" + fqdn
		securityEmail = "security@" + fqdn
		abuseEmail = "abuse@" + fqdn
		postmasterEmail = "postmaster@" + fqdn
	}
	return ContactConfig{
		Admin:      ContactRoleConfig{Email: adminEmail, Webhooks: map[string]string{}},
		Security:   ContactRoleConfig{Email: securityEmail, Webhooks: map[string]string{}},
		Abuse:      ContactRoleConfig{Email: abuseEmail, Webhooks: map[string]string{}},
		Postmaster: PostmasterContactConfig{Email: postmasterEmail},
		DPO:        DPOContactConfig{},
		General:    ContactRoleConfig{Webhooks: map[string]string{}},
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

func resolveConfiguredAppPaths(configDir, dataDir string, runtime RuntimeConfig, cfg *AppConfig) (*AppPaths, error) {
	if cfg == nil {
		return nil, fmt.Errorf("configuration is required to resolve directory paths")
	}
	clean := func(name, value string) (string, error) {
		if strings.TrimSpace(value) == "" {
			return "", nil
		}
		resolved, err := paths.SafeDirPath(value)
		if err != nil {
			fmt.Fprint(os.Stderr, formatConfigWarning(cfg, name, "invalid directory path; ignoring value"))
			return "", nil
		}
		return resolved, nil
	}
	var err error
	if cfg.Data.Dir, err = clean("data.dir", cfg.Data.Dir); err != nil {
		return nil, err
	}
	if cfg.Server.Cache.Dir, err = clean("cache.dir", cfg.Server.Cache.Dir); err != nil {
		return nil, err
	}
	if cfg.Server.Logs.Dir, err = clean("log.dir", cfg.Server.Logs.Dir); err != nil {
		return nil, err
	}
	if cfg.Server.Backup.Dir, err = clean("backup.dir", cfg.Server.Backup.Dir); err != nil {
		return nil, err
	}
	return paths.GetAppPathsWithOverrides(configDir, dataDir, runtime.CacheDir, runtime.LogDir, runtime.BackupDir, cfg.Data.Dir, cfg.Server.Cache.Dir, cfg.Server.Logs.Dir, cfg.Server.Backup.Dir, cfg.Config.Dir), nil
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
func LoadAppConfig(configDir, dataDir string, runtimeOverrides ...RuntimeConfig) (*AppConfig, string, error) {
	runtime := firstRuntimeOverride(runtimeOverrides)
	paths, configPath, dirPerm, err := prepareAppConfigFile(configDir, dataDir)
	if err != nil {
		return nil, "", err
	}

	secretsPath := filepath.Join(paths.Config, "secrets.yml")
	secretsUnreadable := secretsFileUnreadable(secretsPath)

	// Load existing config
	data, dropins, overrides, err := loadConfigDocument(configPath, secretsUnreadable, runtime, true)
	if err != nil {
		return nil, "", fmt.Errorf("failed to load config: %w", err)
	}

	// Start with defaults and overlay the file contents.
	// Per AI.md PART 5: never fail startup on invalid config - warn and use defaults.
	// Unknown keys are ignored rather than treated as fatal.
	cfg := decodeAppConfigDocument(data, configPath, dropins, secretsUnreadable)
	setConfigSourceLocations(cfg, configPath, dropins, !secretsUnreadable, "startup")
	// Resolve YAML directory fallbacks only after the configuration file has
	// been selected. config.dir is informational and never changes configPath.
	paths, err = resolveAndCreateConfigDirs(configDir, dataDir, runtime, cfg, dirPerm)
	if err != nil {
		return nil, "", err
	}
	if err := finalizeLoadedAppConfig(cfg, configPath, secretsPath, paths, dropins, overrides, runtime, secretsUnreadable); err != nil {
		return nil, "", err
	}
	return cfg, configPath, nil
}

// LoadAppConfigReadOnly resolves the current connection settings without
// creating configuration files, directories, secrets, or persisted defaults.
func LoadAppConfigReadOnly(configDir, dataDir string, runtimeOverrides ...RuntimeConfig) (*AppConfig, string, error) {
	runtime := firstRuntimeOverride(runtimeOverrides)
	paths := GetAppPaths(configDir, dataDir)
	configPath := filepath.Join(paths.Config, "server.yml")
	secretsPath := filepath.Join(paths.Config, "secrets.yml")
	secretsUnreadable := secretsFileUnreadable(secretsPath)
	data, dropins, err := loadReadOnlyConfigData(configPath, secretsPath, paths.Config, secretsUnreadable, runtime)
	if err != nil {
		return nil, "", err
	}
	cfg := decodeAppConfigDocument(data, configPath, dropins, secretsUnreadable)
	cfg.SecretsUnreadable = secretsUnreadable
	if err := decryptLoadedConfigCredentials(cfg, secretsUnreadable); err != nil {
		return nil, "", fmt.Errorf("decrypt read-only configuration: %w", err)
	}
	applyRuntimeConfigForValidation(cfg, runtime)
	applyRuntimeConfigSources(cfg, runtime)
	validateConfig(cfg)
	paths, err = resolveConfiguredAppPaths(configDir, dataDir, runtime, cfg)
	if err != nil {
		return nil, "", fmt.Errorf("resolve read-only configuration paths: %w", err)
	}
	runtime.ConfigDir, runtime.DataDir = paths.Config, paths.Data
	runtime.CacheDir, runtime.LogDir, runtime.BackupDir = paths.Cache, paths.Log, paths.Backup
	cfg.Runtime = runtime
	if err := resolveLoadedDatabasePaths(cfg, paths.Data); err != nil {
		return nil, "", err
	}
	if err := resolveDatabaseSSLPaths(cfg); err != nil {
		return nil, "", fmt.Errorf("resolve read-only database TLS settings: %w", err)
	}
	return cfg, configPath, nil
}

func loadReadOnlyConfigData(configPath, secretsPath, configDir string, secretsUnreadable bool, runtime RuntimeConfig) ([]byte, []string, error) {
	_, statErr := os.Lstat(configPath)
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return nil, nil, fmt.Errorf("inspect startup configuration: %w", statErr)
	}
	if errors.Is(statErr, os.ErrNotExist) {
		return loadReadOnlyDefaultConfig(configPath, secretsPath, configDir, secretsUnreadable, runtime)
	}
	data, dropins, _, err := loadConfigDocument(configPath, secretsUnreadable, runtime, false)
	if err != nil {
		return nil, nil, fmt.Errorf("load read-only configuration: %w", err)
	}
	return data, dropins, nil
}

func loadReadOnlyDefaultConfig(configPath, secretsPath, configDir string, secretsUnreadable bool, runtime RuntimeConfig) ([]byte, []string, error) {
	defaults := DefaultAppConfig()
	clearGeneratedSecretDefaults(defaults)
	defaults.Server.Token = ""
	defaults.Server.Security.EncryptionKey = ""
	defaults.Server.Security.EncryptionKeyVersion = 0
	defaults.Server.SSL.CertDir = filepath.Join(configDir, "ssl", "certs")
	seedFirstRunEnvironment(defaults)
	data, err := marshalYAML(defaults)
	if err != nil {
		return nil, nil, fmt.Errorf("encode in-memory default configuration: %w", err)
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return nil, nil, fmt.Errorf("decode in-memory default configuration: %w", err)
	}
	dropins, _, _, err := loadConfigDropinLayers(configPath, &document, runtime)
	if err != nil {
		return nil, nil, fmt.Errorf("load read-only configuration drop-ins: %w", err)
	}
	if !secretsUnreadable {
		if err := mergeSecretsFile(&document, secretsPath, runtime); err != nil {
			return nil, nil, fmt.Errorf("load read-only configuration secrets: %w", err)
		}
	}
	expandConfigEnvironmentReferences(document.Content[0])
	data, err = marshalYAML(&document)
	if err != nil {
		return nil, nil, fmt.Errorf("encode read-only default configuration: %w", err)
	}
	return data, dropins, nil
}

func ResetInstallationDirectories(paths *AppPaths, extraFiles ...string) error {
	return resetInstallationDirectories(paths, nil, "", extraFiles, nil)
}

func ResetInstallationDirectoriesPreservingFiles(paths *AppPaths, preservedFiles []string, resetLinkedFiles ...string) error {
	return resetInstallationDirectories(paths, preservedFiles, "", nil, resetLinkedFiles)
}

func ResetInstallationDirectoriesWithVersion(paths *AppPaths, preservedFiles []string, version string, resetLinkedFiles ...string) error {
	if !validSpecVersion(version) {
		return fmt.Errorf("reset spec version %q is invalid", version)
	}
	return resetInstallationDirectories(paths, preservedFiles, version, nil, resetLinkedFiles)
}

func resetInstallationDirectories(paths *AppPaths, preservedFiles []string, finalVersion string, extraFiles, resetLinkedFiles []string) error {
	if paths == nil {
		return fmt.Errorf("installation paths are required")
	}
	preserve, resetLinkedFiles := resetPreservationPaths(paths, preservedFiles, resetLinkedFiles)
	linkedDirectories := resetLinkedAppDirectories(paths)
	var preservedLinkedContents []string
	for _, root := range resetInstallationRoots(paths) {
		if root.path == "" {
			continue
		}
		if err := clearResetRootDirectory(root.path, root.kind, preserve, linkedDirectories, resetLinkedFiles, &preservedLinkedContents); err != nil {
			return err
		}
	}
	if len(preservedLinkedContents) > 0 {
		sort.Strings(preservedLinkedContents)
		fmt.Fprintf(os.Stderr, "[WARN] Reset preserved unrecognized contents in linked app paths: %s\n", strings.Join(preservedLinkedContents, ", "))
	}
	for _, path := range extraFiles {
		if path == "" {
			continue
		}
		if err := removeResetFile(path); err != nil {
			return err
		}
	}
	configPath := filepath.Join(paths.Config, "server.yml")
	if finalVersion == "" {
		return removeResetSpecVersion(configPath)
	}
	return writeResetSpecVersion(configPath, finalVersion)
}

func resetPreservationPaths(paths *AppPaths, preservedFiles, resetLinkedFiles []string) ([]string, []string) {
	preserve := []string{
		filepath.Join(paths.Config, "server.yml"),
		filepath.Join(paths.Config, "secrets.yml"),
		filepath.Join(paths.Config, "instance.lock"),
		filepath.Join(paths.Config, "ssl"),
		filepath.Join(paths.Config, "tor"),
		filepath.Join(paths.Config, "i2p"),
		filepath.Join(paths.Data, "tor"),
		filepath.Join(paths.Data, "i2p"),
		filepath.Join(paths.Log, "audit"),
		filepath.Join(paths.Log, "audit.log"),
		filepath.Join(paths.Log, "audit.log.anchor"),
	}
	preserve = append(preserve, preservedFiles...)
	for index, path := range preserve {
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			preserve[index] = resolved
		}
	}
	for _, path := range resetLinkedFiles {
		if resolved, err := filepath.EvalSymlinks(path); err == nil && resolved != path {
			resetLinkedFiles = append(resetLinkedFiles, resolved)
		}
	}
	return preserve, resetLinkedFiles
}

func resetInstallationRoots(paths *AppPaths) []struct {
	path string
	kind string
} {
	return []struct {
		path string
		kind string
	}{
		{path: paths.Config, kind: "config"},
		{path: paths.Data, kind: "data"},
		{path: paths.Cache, kind: "cache"},
		{path: paths.Log, kind: "log"},
		{path: paths.Backup, kind: "backup"},
	}
}

func writeResetSpecVersion(configPath, version string) error {
	node, err := readConfigNode(configPath)
	if err != nil {
		return fmt.Errorf("read reset configuration: %w", err)
	}
	writePath, err := configWritePath(configPath, configPath)
	if err != nil {
		return err
	}
	value := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: version}
	if err := setYAMLPath(node, []string{"server", "spec_version"}, value); err != nil {
		return fmt.Errorf("set final reset spec version: %w", err)
	}
	data, err := marshalYAML(node)
	if err != nil {
		return fmt.Errorf("encode reset configuration: %w", err)
	}
	if err := atomicConfigWrite(writePath, append([]byte(serverConfigHeader+"\n"), data...)); err != nil {
		return fmt.Errorf("record final reset spec version: %w", err)
	}
	return nil
}

func removeResetSpecVersion(configPath string) error {
	node, err := readConfigNode(configPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read reset configuration: %w", err)
	}
	writePath, err := configWritePath(configPath, configPath)
	if err != nil {
		return err
	}
	if err := deleteYAMLPath(node, []string{"server", "spec_version"}); err != nil {
		return err
	}
	data, err := marshalYAML(node)
	if err != nil {
		return fmt.Errorf("encode reset configuration: %w", err)
	}
	if err := atomicConfigWrite(writePath, append([]byte(serverConfigHeader+"\n"), data...)); err != nil {
		return fmt.Errorf("remove reset spec version: %w", err)
	}
	return nil
}

func removeResetFile(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect reset file %s: %w", path, err)
	}
	if info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
		return fmt.Errorf("reset file path %s is a directory", path)
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("remove reset file %s: %w", path, err)
	}
	return nil
}

func clearResetRootDirectory(path, kind string, preserve, linkedDirectories, linkedFiles []string, preservedLinkedContents *[]string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) || err == nil && info.Mode()&os.ModeSymlink == 0 {
		return clearResetDirectory(path, preserve, linkedDirectories, linkedFiles, preservedLinkedContents)
	}
	if err != nil {
		return fmt.Errorf("inspect reset directory %s: %w", path, err)
	}
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return fmt.Errorf("resolve reset directory symlink %s: %w", path, err)
	}
	targetInfo, err := os.Stat(target)
	if err != nil {
		return fmt.Errorf("inspect reset directory target %s: %w", target, err)
	}
	if !targetInfo.IsDir() {
		return fmt.Errorf("reset path %s points to a non-directory", path)
	}
	return clearLinkedAppRoot(path, target, kind, preserve, linkedDirectories, linkedFiles, preservedLinkedContents)
}

func clearLinkedAppRoot(link, target, kind string, preserve, linkedDirectories, linkedFiles []string, preservedLinkedContents *[]string) error {
	entries, err := os.ReadDir(target)
	if err != nil {
		return fmt.Errorf("read linked reset root %s: %w", target, err)
	}
	for _, entry := range entries {
		if err := clearLinkedRootEntry(link, target, kind, entry, preserve, linkedDirectories, linkedFiles, preservedLinkedContents); err != nil {
			return err
		}
	}
	return nil
}

func clearLinkedRootEntry(link, target, kind string, entry os.DirEntry, preserve, linkedDirectories, linkedFiles []string, preservedLinkedContents *[]string) error {
	child := filepath.Join(target, entry.Name())
	childLink := filepath.Join(link, entry.Name())
	if resetPathPreserved(childLink, preserve) || resetPathPreserved(child, preserve) {
		return nil
	}
	if kind == "backup" && entry.IsDir() {
		*preservedLinkedContents = append(*preservedLinkedContents, childLink)
		return nil
	}
	if resetPathListed(childLink, linkedFiles) || resetPathListed(child, linkedFiles) {
		return removeResetFileAndJournals(child)
	}
	if entry.Type()&os.ModeSymlink != 0 {
		return clearLinkedRootSymlink(childLink, child, kind, entry.Name(), preserve, linkedDirectories, linkedFiles, preservedLinkedContents)
	}
	if !linkedRootChildIsOwned(kind, entry.Name()) {
		*preservedLinkedContents = append(*preservedLinkedContents, childLink)
		return nil
	}
	_, err := clearLinkedRootOwnedChild(childLink, child, kind, entry.Name(), false, entry.IsDir(), preserve, linkedDirectories, linkedFiles, preservedLinkedContents)
	return err
}

func clearLinkedRootSymlink(link, child, kind, name string, preserve, linkedDirectories, linkedFiles []string, preservedLinkedContents *[]string) error {
	if kind == "backup" {
		if err := os.Remove(child); err != nil {
			return fmt.Errorf("remove linked backup symlink %s: %w", child, err)
		}
		return nil
	}
	resolved, resolveErr := filepath.EvalSymlinks(child)
	if resolveErr == nil && resetPathListed(resolved, linkedFiles) {
		return removeResetFileAndJournals(resolved)
	}
	if resolveErr != nil || !linkedRootChildIsOwned(kind, name) {
		if err := os.Remove(child); err != nil {
			return fmt.Errorf("remove nested reset symlink %s: %w", child, err)
		}
		return nil
	}
	handled, err := clearLinkedRootOwnedChild(link, resolved, kind, name, true, false, preserve, linkedDirectories, linkedFiles, preservedLinkedContents)
	if err != nil || handled {
		return err
	}
	if err := os.Remove(child); err != nil {
		return fmt.Errorf("remove nested reset symlink %s: %w", child, err)
	}
	return nil
}

func clearLinkedRootOwnedChild(link, child, kind, name string, symlink, directory bool, preserve, linkedDirectories, linkedFiles []string, preservedLinkedContents *[]string) (bool, error) {
	if kind == "config" && name == "security" {
		return true, clearLinkedConfigSecurity(link, child, preservedLinkedContents)
	}
	if kind == "data" && name == "security" {
		return true, clearLinkedDataSecurity(link, child, preserve, linkedFiles, preservedLinkedContents)
	}
	if (kind == "config" && name == "server.d") || (kind == "cache" && name == "tmp") || (kind == "log" && name == "old") {
		return true, clearLinkedAppDirectory(link, child, preserve, linkedFiles, preservedLinkedContents)
	}
	if kind == "data" && name == "db" {
		return true, clearLinkedDatabaseContainer(child, link, preserve, linkedFiles, preservedLinkedContents)
	}
	if symlink {
		info, err := os.Stat(child)
		if err != nil || !info.IsDir() {
			return false, nil
		}
		return true, clearLinkedAppDirectory(link, child, preserve, linkedFiles, preservedLinkedContents)
	}
	if directory {
		return true, clearResetDirectory(child, preserve, linkedDirectories, linkedFiles, preservedLinkedContents)
	}
	if err := os.Remove(child); err != nil {
		return true, fmt.Errorf("remove linked reset file %s: %w", child, err)
	}
	return true, nil
}

func linkedRootChildIsOwned(kind, name string) bool {
	switch kind {
	case "config":
		return name == "server.d" || name == "security" || name == "secrets.yml.new"
	case "data":
		switch name {
		case "assets", "backup", "backup.state", "branding", "cli", "db", "maintenance.flag", "maintenance.status.json", "origin-asn.mmdb", "security", "thumbnails", "update", "user-country.mmdb", "dbip-city-ipv4.mmdb", "dbip-city-ipv6.mmdb", "mirror", "sync":
			return true
		default:
			return false
		}
	case "cache":
		return name == "tmp"
	case "log":
		return name == "old" || isKnownLogFile(name) || isRotatedLogFile(name)
	case "backup":
		return isKnownBackupFile(name)
	default:
		return false
	}
}

func clearLinkedConfigSecurity(link, target string, preservedLinkedContents *[]string) error {
	entries, err := os.ReadDir(target)
	if err != nil {
		return fmt.Errorf("read linked configuration security directory %s: %w", target, err)
	}
	knownFiles := map[string]struct{}{
		"keyservers.state":     {},
		"pgp.priv.asc.enc":     {},
		"pgp.priv.asc.enc.new": {},
		"pgp.priv.old.asc.enc": {},
		"pgp.pub.asc":          {},
		"pgp.pub.asc.new":      {},
	}
	for _, entry := range entries {
		path := filepath.Join(target, entry.Name())
		if _, known := knownFiles[entry.Name()]; known && !entry.IsDir() {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("remove linked configuration security file %s: %w", path, err)
			}
			continue
		}
		*preservedLinkedContents = append(*preservedLinkedContents, filepath.Join(link, entry.Name()))
	}
	return nil
}

func clearLinkedDataSecurity(link, target string, preserve, linkedFiles []string, preservedLinkedContents *[]string) error {
	entries, err := os.ReadDir(target)
	if err != nil {
		return fmt.Errorf("read linked data security directory %s: %w", target, err)
	}
	knownDirectories := map[string]struct{}{
		"blocklists": {},
		"cve":        {},
		"geoip":      {},
		"trivy":      {},
	}
	for _, entry := range entries {
		path := filepath.Join(target, entry.Name())
		linkPath := filepath.Join(link, entry.Name())
		if _, known := knownDirectories[entry.Name()]; !known {
			*preservedLinkedContents = append(*preservedLinkedContents, linkPath)
			continue
		}
		if entry.Type()&os.ModeSymlink != 0 {
			resolved, resolveErr := filepath.EvalSymlinks(path)
			if resolveErr != nil {
				if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
					return fmt.Errorf("remove linked data security path %s: %w", path, err)
				}
				continue
			}
			if info, statErr := os.Stat(resolved); statErr != nil || !info.IsDir() {
				if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
					return fmt.Errorf("remove linked data security path %s: %w", path, err)
				}
				continue
			}
			if err := clearLinkedAppDirectory(linkPath, resolved, preserve, linkedFiles, preservedLinkedContents); err != nil {
				return err
			}
			continue
		}
		if !entry.IsDir() {
			*preservedLinkedContents = append(*preservedLinkedContents, linkPath)
			continue
		}
		if err := clearResetDirectory(path, preserve, nil, linkedFiles, preservedLinkedContents); err != nil {
			return err
		}
	}
	return nil
}

func isKnownLogFile(name string) bool {
	switch name {
	case "access.log", "debug.log", "server.log", "error.log", "security.log", "auth.log", "vidveil.log", "tor.log", "i2pd.log":
		return true
	default:
		return strings.HasSuffix(name, ".log")
	}
}

func isRotatedLogFile(name string) bool {
	separator := strings.LastIndex(name, ".log.")
	if separator <= 0 {
		return false
	}
	suffix := strings.TrimSuffix(name[separator+len(".log."):], ".gz")
	for _, layout := range []string{"20060102-150405", "20060102-150405-150405", "2006-01-02", "2006-01-02-150405"} {
		if _, err := time.Parse(layout, suffix); err == nil {
			return true
		}
	}
	return false
}

func isKnownBackupFile(name string) bool {
	switch name {
	case ".vidveil-backup", "vidveil-daily.tar.gz", "vidveil-daily.tar.gz.enc", "vidveil-hourly.tar.gz", "vidveil-hourly.tar.gz.enc":
		return true
	}
	if strings.HasPrefix(name, ".vidveil-backup-") && strings.HasSuffix(name, ".tmp") || strings.HasPrefix(name, ".vidveil-backup-write-probe-") {
		return true
	}
	if !strings.HasPrefix(name, "vidveil_backup_") {
		return false
	}
	for _, extension := range []string{".tar.gz.enc", ".tar.gz"} {
		stamp := strings.TrimSuffix(name, extension)
		if stamp == name {
			continue
		}
		stamp = strings.TrimPrefix(stamp, "vidveil_backup_")
		if _, err := time.Parse("2006-01-02", stamp); err == nil {
			return true
		}
		if index := strings.LastIndex(stamp, "_"); index > 0 {
			if suffix := stamp[index+1:]; len(suffix) != 6 {
				if _, err := strconv.Atoi(suffix); err == nil {
					stamp = stamp[:index]
				}
			}
		}
		if _, err := time.Parse("2006-01-02_150405", stamp); err == nil {
			return true
		}
	}
	return false
}

func clearResetDirectory(path string, preserve, linkedDirectories, linkedFiles []string, preservedLinkedContents *[]string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect reset directory %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return fmt.Errorf("resolve reset directory symlink %s: %w", path, err)
		}
		info, err = os.Stat(resolved)
		if err != nil {
			return fmt.Errorf("inspect reset directory target %s: %w", resolved, err)
		}
		if !info.IsDir() {
			return fmt.Errorf("reset path %s points to a non-directory", path)
		}
		path = resolved
	}
	if resetPathPreserved(path, preserve) {
		return nil
	}
	if !info.IsDir() {
		return fmt.Errorf("reset path %s is not a directory", path)
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return fmt.Errorf("read reset directory %s: %w", path, err)
	}
	for _, entry := range entries {
		if err := clearResetDirectoryEntry(path, entry, preserve, linkedDirectories, linkedFiles, preservedLinkedContents); err != nil {
			return err
		}
	}
	return nil
}

func clearResetDirectoryEntry(path string, entry os.DirEntry, preserve, linkedDirectories, linkedFiles []string, preservedLinkedContents *[]string) error {
	child := filepath.Join(path, entry.Name())
	if entry.Type()&os.ModeSymlink != 0 {
		resolved, resolveErr := filepath.EvalSymlinks(child)
		if resolveErr != nil && resetPathListed(child, linkedDirectories) || resolveErr == nil && resetPathPreserved(resolved, preserve) {
			return nil
		}
		if resolveErr == nil && resetPathListed(child, linkedDirectories) {
			return clearLinkedAppDirectory(child, resolved, preserve, linkedFiles, preservedLinkedContents)
		}
		if resolveErr == nil && (resetPathListed(child, linkedFiles) || resetPathListed(resolved, linkedFiles)) {
			return removeResetFileAndJournals(resolved)
		}
		if err := os.Remove(child); err != nil {
			return fmt.Errorf("remove reset symlink %s: %w", child, err)
		}
		return nil
	}
	if resetPathPreserved(child, preserve) {
		return nil
	}
	if (resetPathContainsPreserved(child, preserve) || resetPathContainsListed(child, linkedDirectories) || resetPathContainsListed(child, linkedFiles)) && entry.IsDir() {
		return clearResetDirectory(child, preserve, linkedDirectories, linkedFiles, preservedLinkedContents)
	}
	if err := os.RemoveAll(child); err != nil {
		return fmt.Errorf("remove reset path %s: %w", child, err)
	}
	return nil
}

func clearLinkedAppDirectory(link, target string, preserve, linkedFiles []string, preservedLinkedContents *[]string) error {
	entries, err := os.ReadDir(target)
	if err != nil {
		return fmt.Errorf("read linked reset directory %s: %w", target, err)
	}
	for _, entry := range entries {
		if err := clearLinkedAppDirectoryEntry(link, target, entry, preserve, linkedFiles, preservedLinkedContents); err != nil {
			return err
		}
	}
	return nil
}

func clearLinkedAppDirectoryEntry(link, target string, entry os.DirEntry, preserve, linkedFiles []string, preservedLinkedContents *[]string) error {
	path := filepath.Join(target, entry.Name())
	linkPath := filepath.Join(link, entry.Name())
	removed, err := removeLinkedGeneratedResetFile(link, path, entry)
	if err != nil || removed {
		return err
	}
	if entry.Type()&os.ModeSymlink != 0 {
		resolved, resolveErr := filepath.EvalSymlinks(path)
		if resolveErr == nil && (resetPathListed(linkPath, linkedFiles) || resetPathListed(resolved, linkedFiles)) {
			return removeResetFileAndJournals(resolved)
		}
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("remove nested reset symlink %s: %w", path, err)
		}
		return nil
	}
	if resetPathPreserved(linkPath, preserve) || resetPathPreserved(path, preserve) {
		return nil
	}
	if resetPathListed(linkPath, linkedFiles) || resetPathListed(path, linkedFiles) {
		if entry.IsDir() {
			return clearResetDirectory(path, preserve, nil, linkedFiles, preservedLinkedContents)
		}
		return removeResetFileAndJournals(path)
	}
	if resetPathContainsListed(linkPath, linkedFiles) || resetPathContainsListed(path, linkedFiles) {
		return clearLinkedDatabaseContainer(path, linkPath, preserve, linkedFiles, preservedLinkedContents)
	}
	*preservedLinkedContents = append(*preservedLinkedContents, linkPath)
	return nil
}

func removeLinkedGeneratedResetFile(link, path string, entry os.DirEntry) (bool, error) {
	name := entry.Name()
	base := filepath.Base(link)
	message := ""
	if base == "server.d" && (isConfigDropinName(name) || strings.HasSuffix(name, ".bak") || strings.HasSuffix(name, "~") || strings.HasSuffix(name, ".orig")) && !entry.IsDir() {
		message = "remove linked configuration drop-in"
	} else if base == "tmp" && strings.HasPrefix(name, ".nvd-feed-") && strings.HasSuffix(name, ".tmp") && !entry.IsDir() {
		message = "remove linked cache temporary file"
	} else if base == "old" && isRotatedLogFile(name) && !entry.IsDir() {
		message = "remove linked rotated log"
	}
	if message == "" {
		return false, nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return true, fmt.Errorf("%s %s: %w", message, path, err)
	}
	return true, nil
}

func clearLinkedDatabaseContainer(path, linkPath string, preserve, linkedFiles []string, preservedLinkedContents *[]string) error {
	entries, err := os.ReadDir(path)
	if err != nil {
		return fmt.Errorf("read linked database directory %s: %w", path, err)
	}
	for _, entry := range entries {
		child := filepath.Join(path, entry.Name())
		childLink := filepath.Join(linkPath, entry.Name())
		if resetPathListed(childLink, linkedFiles) || resetPathListed(child, linkedFiles) {
			if entry.IsDir() {
				if err := clearLinkedDatabaseContainer(child, childLink, preserve, linkedFiles, preservedLinkedContents); err != nil {
					return err
				}
			} else if err := removeResetFileAndJournals(child); err != nil {
				return err
			}
			continue
		}
		if resetPathContainsListed(childLink, linkedFiles) || resetPathContainsListed(child, linkedFiles) {
			if err := clearLinkedDatabaseContainer(child, childLink, preserve, linkedFiles, preservedLinkedContents); err != nil {
				return err
			}
			continue
		}
		if resetPathPreserved(childLink, preserve) || resetPathPreserved(child, preserve) {
			continue
		}
		if entry.Type()&os.ModeSymlink != 0 {
			if err := os.Remove(child); err != nil {
				return fmt.Errorf("remove nested database reset symlink %s: %w", child, err)
			}
			continue
		}
		*preservedLinkedContents = append(*preservedLinkedContents, childLink)
	}
	return nil
}

func resetLinkedAppDirectories(paths *AppPaths) []string {
	if paths == nil {
		return nil
	}
	candidates := []string{
		filepath.Join(paths.Config, "server.d"),
		filepath.Join(paths.Config, "assets"),
		filepath.Join(paths.Config, "security"),
		filepath.Join(paths.Data, "assets"),
		filepath.Join(paths.Data, "db"),
		filepath.Join(paths.Data, "security"),
	}
	var linked []string
	for _, candidate := range candidates {
		info, err := os.Lstat(candidate)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			continue
		}
		target, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			linked = append(linked, candidate)
			continue
		}
		if targetInfo, err := os.Stat(target); err == nil && targetInfo.IsDir() {
			linked = append(linked, candidate)
		}
	}
	return linked
}

func resetPathListed(path string, listed []string) bool {
	cleanPath := filepath.Clean(path)
	for _, item := range listed {
		if cleanPath == filepath.Clean(item) {
			return true
		}
	}
	return false
}

func resetPathContainsListed(path string, listed []string) bool {
	cleanPath := filepath.Clean(path)
	for _, item := range listed {
		cleanItem := filepath.Clean(item)
		if strings.HasPrefix(cleanItem, cleanPath+string(os.PathSeparator)) {
			return true
		}
	}
	return false
}

func removeResetFileAndJournals(path string) error {
	for _, candidate := range []string{path, path + "-wal", path + "-shm", path + "-journal"} {
		if err := removeResetFile(candidate); err != nil {
			return err
		}
	}
	return nil
}

func resetPathPreserved(path string, preserve []string) bool {
	cleanPath := filepath.Clean(path)
	for _, protected := range preserve {
		if protected == "" {
			continue
		}
		cleanProtected := filepath.Clean(protected)
		if cleanPath == cleanProtected || strings.HasPrefix(cleanPath, cleanProtected+string(os.PathSeparator)) {
			return true
		}
	}
	return false
}

func resetPathContainsPreserved(path string, preserve []string) bool {
	cleanPath := filepath.Clean(path)
	for _, protected := range preserve {
		if protected == "" {
			continue
		}
		cleanProtected := filepath.Clean(protected)
		if strings.HasPrefix(cleanProtected, cleanPath+string(os.PathSeparator)) {
			return true
		}
	}
	return false
}

func validSpecVersion(value string) bool {
	if len(value) != 12 {
		return false
	}
	_, err := strconv.Atoi(value)
	return err == nil
}

func finalizeLoadedAppConfig(cfg *AppConfig, configPath, secretsPath string, paths *AppPaths, dropins, overrides []string, runtime RuntimeConfig, secretsUnreadable bool) error {
	runtime.ConfigDir, runtime.DataDir = paths.Config, paths.Data
	runtime.CacheDir, runtime.LogDir, runtime.BackupDir = paths.Cache, paths.Log, paths.Backup
	cfg.Runtime = runtime
	cfg.SecretsUnreadable = secretsUnreadable
	if err := prepareLoadedConfigSecrets(configPath, secretsPath, dropins, paths.Config, cfg, secretsUnreadable); err != nil {
		return err
	}
	if err := decryptLoadedConfigCredentials(cfg, secretsUnreadable); err != nil {
		return err
	}
	if err := validateLoadedConfig(cfg, configPath, dropins, overrides, runtime, paths.Data); err != nil {
		return err
	}
	warnChangedConnectionEnvironment(cfg)
	return nil
}

func prepareAppConfigFile(configDir, dataDir string) (*AppPaths, string, os.FileMode, error) {
	paths := GetAppPaths(configDir, dataDir)
	configPath := filepath.Join(paths.Config, "server.yml")
	dirPerm := configDirectoryPermissions()
	if err := prepareInitialConfigFile(paths.Config, configPath, dirPerm); err != nil {
		return nil, "", 0, err
	}
	if err := enforceConfigPermissions(configPath); err != nil {
		return nil, "", 0, err
	}
	return paths, configPath, dirPerm, nil
}

func setConfigSourceLocations(cfg *AppConfig, configPath string, dropins []string, includeSecrets bool, phase string) {
	sources, err := loadConfigSourceLocations(configPath, dropins, includeSecrets)
	if err != nil {
		log.Printf("config: could not resolve %s warning locations: %v", phase, err)
		cfg.configSources = nil
		return
	}
	cfg.configSources = sources
}

func firstRuntimeOverride(overrides []RuntimeConfig) RuntimeConfig {
	if len(overrides) == 0 {
		return RuntimeConfig{}
	}
	return overrides[0]
}

func resolveAndCreateConfigDirs(configDir, dataDir string, runtime RuntimeConfig, cfg *AppConfig, dirPerm os.FileMode) (*AppPaths, error) {
	paths, err := resolveConfiguredAppPaths(configDir, dataDir, runtime, cfg)
	if err != nil {
		return nil, err
	}
	dbDir := GetDatabaseDir(paths.Data)
	for _, dir := range []string{paths.Config, paths.Data, paths.Cache, paths.Log, paths.Backup, dbDir} {
		if err := os.MkdirAll(dir, dirPerm); err != nil {
			return nil, fmt.Errorf("failed to create directory %s: %w", dir, err)
		}
	}
	return paths, nil
}

func configDirectoryPermissions() os.FileMode {
	if os.Getuid() == 0 {
		return 0755
	}
	return 0700
}

func prepareInitialConfigFile(configDir, configPath string, dirPerm os.FileMode) error {
	if err := os.MkdirAll(configDir, dirPerm); err != nil {
		return fmt.Errorf("failed to create directory %s: %w", configDir, err)
	}
	// Check if config exists
	if _, err := os.Stat(configPath); os.IsNotExist(err) {
		// Create default config
		cfg := DefaultAppConfig()
		cfg.Server.Token = ""
		cfg.Server.Security.EncryptionKey = ""
		cfg.Server.Security.EncryptionKeyVersion = 0

		// Set paths in config
		cfg.Server.SSL.CertDir = filepath.Join(configDir, "ssl", "certs")
		seedFirstRunEnvironment(cfg)

		if err := saveInitialServerConfig(cfg, configPath); err != nil {
			return fmt.Errorf("failed to save default config: %w", err)
		}

	}
	return nil
}

func secretsFileUnreadable(secretsPath string) bool {
	secretData, err := os.ReadFile(secretsPath)
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil {
		log.Printf("ERROR: configuration file %s is unreadable; credentials are unavailable until the file is repaired", secretsPath)
		return true
	}
	if _, err := decodeConfigMap(secretData); err == nil {
		return false
	} else {
		line := 1
		if match := regexp.MustCompile(`line\s+([0-9]+)`).FindStringSubmatch(err.Error()); len(match) == 2 {
			if parsed, parseErr := strconv.Atoi(match[1]); parseErr == nil {
				line = parsed
			}
		}
		log.Printf("ERROR: configuration file secrets.yml line %d is unreadable; credentials are unavailable until the file is repaired", line)
		return true
	}
}

func loadConfigDocument(configPath string, secretsUnreadable bool, runtime RuntimeConfig, cleanupUnknown bool) ([]byte, []string, []string, error) {
	load := loadMergedConfigFiles
	if cleanupUnknown {
		load = loadMergedConfigFilesForStartup
	}
	data, dropins, overrides, err := load(configPath, !secretsUnreadable, runtime)
	if err == nil {
		return data, dropins, overrides, nil
	}
	if !strings.Contains(err.Error(), "yaml:") && !errors.Is(err, os.ErrPermission) {
		return nil, nil, nil, err
	}
	if errors.Is(err, os.ErrPermission) {
		log.Printf("ERROR: configuration file %s is unreadable after permission repair; skipping it: %v", configPath, err)
	} else {
		fmt.Fprintf(os.Stderr, "Warning: failed to parse %s (%v), using default configuration\n", configPath, err)
	}
	fallback := DefaultAppConfig()
	clearGeneratedSecretDefaults(fallback)
	data, err = marshalYAML(fallback)
	return data, nil, nil, err
}

func decodeAppConfigDocument(data []byte, configPath string, dropins []string, secretsUnreadable bool) *AppConfig {
	cfg := DefaultAppConfig()
	clearGeneratedSecretDefaults(cfg)
	cfg.Server.Metrics.Auth.Tokens = MetricsTokensConfig{}
	if err := UnmarshalConfigYAML(data, cfg); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: failed to parse %s (%v), using default configuration\n", configPath, err)
		cfg = DefaultAppConfig()
		clearGeneratedSecretDefaults(cfg)
	}
	return cfg
}

func prepareLoadedConfigSecrets(configPath, secretsPath string, dropins []string, configDir string, cfg *AppConfig, secretsUnreadable bool) error {
	if secretsUnreadable {
		clearUnavailableConfigSecrets(cfg)
		return nil
	}
	if cfg.Server.Backup.EncryptionPassword == "********" {
		cfg.Server.Backup.EncryptionPassword = ""
	}
	if cfg.Server.Backup.Encryption.Password == "********" {
		cfg.Server.Backup.Encryption.Password = ""
	}
	if err := ensureGeneratedConfigSecrets(configDir, cfg); err != nil {
		return fmt.Errorf("ensure generated config secrets: %w", err)
	}
	if err := persistDNSCredentialsInSecretStore(configDir, cfg); err != nil {
		return fmt.Errorf("persist DNS credentials in secrets.yml: %w", err)
	}
	credentialFiles := append([]string{configPath}, dropins...)
	if _, err := os.Stat(secretsPath); err == nil {
		credentialFiles = append(credentialFiles, secretsPath)
	}
	if err := persistEncryptedCredentials(credentialFiles, cfg.Server.Security.EncryptionKey); err != nil {
		return fmt.Errorf("protect encrypted credentials: %w", err)
	}
	return nil
}

func persistDNSCredentialsInSecretStore(configDir string, cfg *AppConfig) error {
	if cfg == nil || len(cfg.Server.SSL.LetsEncrypt.DNSCredentials) == 0 {
		return nil
	}
	secrets := make(map[string]string)
	for name, value := range cfg.Server.SSL.LetsEncrypt.DNSCredentials {
		if name == "DNSUPDATE_TSIG_FILE" || strings.TrimSpace(value) == "" || strings.HasPrefix(value, "enc:v1:") {
			continue
		}
		encrypted, err := encryptDNSCredential(value, cfg.Server.Security.EncryptionKey)
		if err != nil {
			return fmt.Errorf("encrypt DNS credential %s: %w", name, err)
		}
		secrets[name] = encrypted
	}
	if len(secrets) == 0 {
		return nil
	}
	path := filepath.Join(configDir, "secrets.yml")
	node, err := readConfigNode(path)
	if err != nil {
		return fmt.Errorf("read secrets.yml: %w", err)
	}
	for name, value := range secrets {
		encoded, err := yamlNodeForValue(value)
		if err != nil {
			return fmt.Errorf("encode DNS credential %s: %w", name, err)
		}
		if err := setYAMLPath(node, []string{"ssl", "letsencrypt", "dns", "credentials", name}, encoded); err != nil {
			return err
		}
	}
	data, err := marshalYAML(node)
	if err != nil {
		return fmt.Errorf("encode secrets.yml: %w", err)
	}
	return atomicConfigWrite(path, data)
}

func decryptLoadedConfigCredentials(cfg *AppConfig, secretsUnreadable bool) error {
	for name, value := range cfg.Server.SSL.LetsEncrypt.DNSCredentials {
		if name == "DNSUPDATE_TSIG_FILE" {
			continue
		}
		if secretsUnreadable {
			cfg.Server.SSL.LetsEncrypt.DNSCredentials[name] = ""
			continue
		}
		plain, err := decryptDNSCredential(value, cfg.Server.Security.EncryptionKey)
		if err != nil {
			return fmt.Errorf("decrypt DNS credential %s: %w", name, err)
		}
		cfg.Server.SSL.LetsEncrypt.DNSCredentials[name] = plain
	}
	backupPassword, err := decryptBackupPassword(cfg, secretsUnreadable)
	if err != nil {
		fmt.Fprintln(os.Stderr, "WARN: backup.password_unreadable: scheduled backups are disabled until the configured encryption key is restored")
		cfg.Server.Backup.EncryptionPassword = ""
		cfg.Server.Backup.Encryption.Password = ""
		cfg.Server.Backup.PasswordUnreadable = true
		return nil
	}
	cfg.Server.Backup.EncryptionPassword = backupPassword
	cfg.Server.Backup.Encryption.Password = backupPassword
	return nil
}

func decryptBackupPassword(cfg *AppConfig, secretsUnreadable bool) (string, error) {
	if secretsUnreadable {
		return "", nil
	}
	password := cfg.Server.Backup.Encryption.Password
	if password == "" {
		password = cfg.Server.Backup.EncryptionPassword
	}
	return decryptDNSCredential(password, cfg.Server.Security.EncryptionKey)
}

func validateLoadedConfig(cfg *AppConfig, configPath string, dropins, overrides []string, runtime RuntimeConfig, dataDir string) error {
	var err error
	cfg.configSources, err = loadConfigSourceLocations(configPath, dropins, !cfg.SecretsUnreadable)
	if err != nil {
		log.Printf("config: could not resolve validation warning locations: %v", err)
		cfg.configSources = nil
	}
	applyRuntimeConfigForValidation(cfg, runtime)
	applyRuntimeConfigSources(cfg, runtime)
	validateConfig(cfg)
	logConfigSources(dropins, overrides, cfg.Server.Mode == "debug")
	return resolveLoadedDatabasePaths(cfg, dataDir)
}

func resolveLoadedDatabasePaths(cfg *AppConfig, dataDir string) error {
	databaseDriver := strings.ToLower(strings.TrimSpace(cfg.Server.Database.Driver))
	if databaseDriver == "" || databaseDriver == "sqlite" || databaseDriver == "sqlite2" || databaseDriver == "sqlite3" {
		if err := resolveSQLiteDatabaseURL(cfg, dataDir); err != nil {
			return err
		}
	}
	if err := resolveDatabaseSSLPaths(cfg); err != nil {
		return err
	}
	cfg.Server.Database.Cache.Path = SQLiteCachePath(cfg.Server.Database.Cache.Path, dataDir)
	validateUpdateChannel(&cfg.Server.Update, DefaultAppConfig().Server.Update, cfg)
	validateRestoreConfig(&cfg.Server.Restore, DefaultRestoreConfig())
	return nil
}

func resolveSQLiteDatabaseURL(cfg *AppConfig, dataDir string) error {
	database := &cfg.Server.Database
	resolvedPath, err := ResolveSQLiteDatabasePath(database.URL, dataDir)
	if err == nil {
		database.URL = resolvedPath
		return nil
	}
	errorConfigValueWithSources([]*AppConfig{cfg}, "db.url", "invalid SQLite database URL; database will enter maintenance until corrected")
	database.Driver = "invalid"
	return nil
}

func resolveDatabaseSSLPaths(cfg *AppConfig) error {
	database := &cfg.Server.Database
	switch database.Driver {
	case "sqlite":
		ignoreSQLiteDatabaseTLSFiles(cfg, database)
		return nil
	case "libsql":
		if !validateLibSQLDatabaseTLS(cfg, database) {
			return nil
		}
	}
	if !validateDatabaseTLSMode(cfg, database) {
		return nil
	}
	resolveDatabaseTLSFiles(cfg, database)
	return nil
}

func ignoreSQLiteDatabaseTLSFiles(cfg *AppConfig, database *DatabaseConfig) {
	for _, setting := range []*string{&database.TLS.CA, &database.TLS.Cert, &database.TLS.Key} {
		if strings.TrimSpace(*setting) != "" {
			warnConfigValueWithSources([]*AppConfig{cfg}, "db.tls", "TLS file settings are unsupported by the %s driver; ignoring them", database.Driver)
			*setting = ""
		}
	}
}

func validateLibSQLDatabaseTLS(cfg *AppConfig, database *DatabaseConfig) bool {
	// libSQL always verifies TLS with the system trust store and has no
	// per-connection CA or client-certificate settings.
	database.TLS.CA = ""
	database.TLS.Cert = ""
	database.TLS.Key = ""
	_, err := url.Parse(strings.TrimSpace(database.URL))
	if err != nil {
		rejectDatabaseTLSSettings(cfg, "db.tls.mode", "cannot determine the libSQL connection scheme")
		return false
	}
	return true
}

func validateDatabaseTLSMode(cfg *AppConfig, database *DatabaseConfig) bool {
	if strings.EqualFold(database.TLS.Mode, "disable") {
		if database.TLS.CA != "" {
			rejectDatabaseTLSSettings(cfg, "db.tls.mode", "cannot be combined with db.tls.ca")
			return false
		}
		if database.TLS.Cert != "" || database.TLS.Key != "" {
			rejectDatabaseTLSSettings(cfg, "db.tls.mode", "cannot be combined with db.tls.cert or db.tls.key")
			return false
		}
	}
	if (database.TLS.Cert == "") != (database.TLS.Key == "") {
		rejectDatabaseTLSSettings(cfg, "db.tls.cert", "db.tls.cert and db.tls.key must be configured together")
		return false
	}
	return true
}

func resolveDatabaseTLSFiles(cfg *AppConfig, database *DatabaseConfig) {
	if database.TLS.CA == "" && database.TLS.Cert == "" && database.TLS.Key == "" {
		return
	}
	base := filepath.Join(cfg.Runtime.ConfigDir, "ssl")
	if err := os.MkdirAll(base, 0700); err != nil {
		rejectDatabaseTLSSettings(cfg, "db.tls", "cannot create the private TLS configuration directory")
		return
	}
	baseInfo, err := os.Lstat(base)
	if err != nil {
		rejectDatabaseTLSSettings(cfg, "db.tls", "cannot inspect the private TLS configuration directory")
		return
	}
	if baseInfo.Mode()&os.ModeSymlink != 0 || !baseInfo.IsDir() {
		rejectDatabaseTLSSettings(cfg, "db.tls", "the TLS configuration path must be a private directory")
		return
	}
	if err := secureConfigDirectoryMode(base, baseInfo); err != nil {
		rejectDatabaseTLSSettings(cfg, "db.tls", "cannot secure the private TLS configuration directory")
		return
	}
	for _, item := range []struct {
		key   string
		value *string
	}{{"db.tls.ca", &database.TLS.CA}, {"db.tls.cert", &database.TLS.Cert}, {"db.tls.key", &database.TLS.Key}} {
		if strings.TrimSpace(*item.value) == "" {
			continue
		}
		resolved, err := resolveDatabaseSSLPath(base, *item.value)
		if err != nil {
			rejectDatabaseTLSSettings(cfg, item.key, "must name a private file inside config_dir/ssl")
			return
		}
		info, err := os.Lstat(resolved)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			rejectDatabaseTLSSettings(cfg, item.key, "must name an existing regular file inside config_dir/ssl")
			return
		}
		if _, err := secureConfigFileMode(resolved, info, false); err != nil {
			rejectDatabaseTLSSettings(cfg, item.key, "cannot secure the configured TLS file")
			return
		}
		*item.value = resolved
	}
	if database.TLS.Mode == "" && database.TLS.CA != "" {
		database.TLS.Mode = "verify-full"
	}
}

func rejectDatabaseTLSSettings(cfg *AppConfig, key, reason string) {
	errorConfigValueWithSources([]*AppConfig{cfg}, key, "%s; database will enter maintenance until corrected", reason)
	cfg.Server.Database.Driver = "invalid"
	cfg.Server.Database.TLS.CA = ""
	cfg.Server.Database.TLS.Cert = ""
	cfg.Server.Database.TLS.Key = ""
}

func resolveDatabaseSSLPath(base, value string) (string, error) {
	value = strings.TrimSpace(value)
	if filepath.IsAbs(value) {
		absolute, err := filepath.Abs(filepath.Clean(value))
		if err != nil {
			return "", err
		}
		baseAbsolute, err := filepath.Abs(base)
		if err != nil {
			return "", err
		}
		relative, err := filepath.Rel(baseAbsolute, absolute)
		if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return "", paths.ErrPathTraversal
		}
		value = relative
	}
	return paths.SafeFilePath(base, value)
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
	cfg.Server.Database.Password = ""
	cfg.Server.Database.URL = removeConnectionCredentials(cfg.Server.Database.URL)
	cfg.Server.Cache.Username = ""
	cfg.Server.Cache.Password = ""
	cfg.Server.Cache.URL = removeConnectionCredentials(cfg.Server.Cache.URL)
	cfg.Server.Logs.Remote.Loki.Auth.BearerToken = ""
	cfg.Server.Logs.Remote.Loki.Auth.Username = ""
	cfg.Server.Logs.Remote.Loki.Auth.Password = ""
	cfg.Server.SSL.LetsEncrypt.DNSCredentials = nil
	cfg.Server.Backup.EncryptionPassword = ""
	cfg.Server.Backup.Encryption.Password = ""
	cfg.Server.Backup.PasswordUnreadable = true
}

func removeConnectionCredentials(raw string) string {
	if !strings.Contains(raw, "://") {
		return redactNativeConnectionPassword(raw)
	}
	parsed, err := url.Parse(connectionurl.NormalizeUserInfo(raw))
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
// and server.d configuration used by the full loader. It is safe for early
// startup address selection and intentionally returns empty values on error.
func PeekServerListenConfig(configPath string) (address, port string) {
	address, port, _ = PeekServerStartupConfig(configPath)
	return address, port
}

// ServerStartupPeek contains only settings permitted during early startup.
type ServerStartupPeek struct {
	Address       string
	Port          string
	DataDir       string
	CacheDir      string
	LogDir        string
	BackupDir     string
	UpdateBranch  string
	Daemonize     bool
	PIDFile       bool
	PIDFileSet    bool
	AuditGroup    string
	AuditFilename string
	DNSKeyFile    string
}

// PeekServerStartupSettings reads only permitted early-startup settings from
// the merged server configuration before loading the complete application config.
func PeekServerStartupSettings(configPath string, systemMode ...bool) ServerStartupPeek {
	var settings ServerStartupPeek
	data, _, _, err := loadMergedConfigFiles(configPath, false)
	if err != nil {
		return settings
	}
	var document yaml.Node
	if yaml.Unmarshal(data, &document) != nil || len(document.Content) == 0 {
		return settings
	}
	root := document.Content[0]
	settings = readStartupDirectoryAndUpdateSettings(root)
	settings = readStartupServerSettings(root, settings)
	if len(systemMode) > 0 && systemMode[0] {
		settings = readStartupDNSSettings(root, settings)
		settings = readStartupAuditSettings(root, settings)
	}
	return settings
}

func readStartupDNSSettings(root *yaml.Node, settings ServerStartupPeek) ServerStartupPeek {
	sslNode := startupConfigValue(root, "ssl")
	if sslNode == nil {
		sslNode = startupConfigValue(startupConfigValue(root, "server"), "ssl")
	}
	letsencryptNode := startupConfigValue(sslNode, "letsencrypt")
	dnsNode := startupConfigValue(letsencryptNode, "dns")
	credentialsNode := startupConfigValue(dnsNode, "credentials")
	keyFileNode := startupConfigValue(credentialsNode, "DNSUPDATE_TSIG_FILE")
	if keyFileNode != nil && keyFileNode.Kind == yaml.ScalarNode {
		settings.DNSKeyFile = strings.TrimSpace(keyFileNode.Value)
	}
	return settings
}

func readStartupDirectoryAndUpdateSettings(root *yaml.Node) ServerStartupPeek {
	var settings ServerStartupPeek
	settings.DataDir = startupConfigDirectory(root, "data")
	settings.CacheDir = startupConfigDirectory(root, "cache")
	settings.LogDir = startupConfigDirectory(root, "logging")
	if settings.LogDir == "" {
		settings.LogDir = startupConfigDirectory(root, "log")
	}
	settings.BackupDir = startupConfigDirectory(root, "backup")
	if updateNode := startupConfigValue(root, "update"); updateNode != nil && updateNode.Kind == yaml.MappingNode {
		if value := startupConfigValue(updateNode, "branch"); value != nil && value.Kind == yaml.ScalarNode {
			settings.UpdateBranch = value.Value
		}
	}
	return settings
}

func readStartupServerSettings(root *yaml.Node, settings ServerStartupPeek) ServerStartupPeek {
	serverNode := startupConfigValue(root, "server")
	if serverNode == nil || serverNode.Kind != yaml.MappingNode {
		return settings
	}
	if value := startupConfigValue(serverNode, "address"); value != nil && value.Kind == yaml.ScalarNode {
		settings.Address = value.Value
	}
	if value := startupConfigValue(serverNode, "port"); value != nil && value.Kind == yaml.ScalarNode {
		settings.Port = value.Value
	}
	if value := startupConfigValue(serverNode, "daemonize"); value != nil && value.Kind == yaml.ScalarNode {
		settings.Daemonize, _ = ParseBool(value.Value, false)
	}
	if value := startupConfigValue(serverNode, "pid_file"); value != nil && value.Kind == yaml.ScalarNode {
		if parsed, parseErr := ParseBool(value.Value, false); parseErr == nil {
			settings.PIDFile = parsed
			settings.PIDFileSet = true
		}
	}
	return settings
}

func readStartupAuditSettings(root *yaml.Node, settings ServerStartupPeek) ServerStartupPeek {
	logNode := startupConfigValue(root, "logging")
	if logNode == nil {
		logNode = startupConfigValue(root, "log")
	}
	auditNode := startupConfigValue(logNode, "audit_log")
	if auditNode == nil {
		auditNode = startupConfigValue(logNode, "audit")
	}
	if value := startupConfigValue(auditNode, "group"); value != nil && value.Kind == yaml.ScalarNode {
		if validAuditLogGroupName(value.Value) {
			settings.AuditGroup = value.Value
		}
	}
	settings.AuditFilename = "audit.log"
	if value := startupConfigValue(auditNode, "file"); value != nil && value.Kind == yaml.ScalarNode {
		if validAuditLogFilename(value.Value) {
			settings.AuditFilename = value.Value
		}
	}
	return settings
}

func startupConfigDirectory(root *yaml.Node, key string) string {
	section := startupConfigValue(root, key)
	if section == nil || section.Kind != yaml.MappingNode {
		return ""
	}
	value := startupConfigValue(section, "dir")
	if value == nil || value.Kind != yaml.ScalarNode {
		return ""
	}
	return value.Value
}

func startupConfigValue(node *yaml.Node, key string) *yaml.Node {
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

// PeekServerStartupConfig returns the early startup listener settings.
func PeekServerStartupConfig(configPath string) (address, port string, daemonize bool) {
	settings := PeekServerStartupSettings(configPath)
	return settings.Address, settings.Port, settings.Daemonize
}

func loadMergedConfigFiles(configPath string, includeSecrets bool, runtimeOverrides ...RuntimeConfig) ([]byte, []string, []string, error) {
	return loadMergedConfigFilesWithPolicy(configPath, includeSecrets, false, false, runtimeOverrides...)
}

func loadMergedConfigFilesForStartup(configPath string, includeSecrets bool, runtimeOverrides ...RuntimeConfig) ([]byte, []string, []string, error) {
	return loadMergedConfigFilesWithPolicy(configPath, includeSecrets, false, true, runtimeOverrides...)
}

func loadMergedConfigFilesForReload(configPath string, includeSecrets bool, runtimeOverrides ...RuntimeConfig) ([]byte, []string, []string, error) {
	return loadMergedConfigFilesWithPolicy(configPath, includeSecrets, true, true, runtimeOverrides...)
}

func loadMergedConfigFilesWithPolicy(configPath string, includeSecrets, rejectInvalidDropins, cleanupUnknown bool, runtimeOverrides ...RuntimeConfig) ([]byte, []string, []string, error) {
	var runtime RuntimeConfig
	if len(runtimeOverrides) > 0 {
		runtime = runtimeOverrides[0]
	}
	merged, err := loadBaseConfigLayer(configPath, runtime, cleanupUnknown)
	if err != nil {
		return nil, nil, nil, err
	}
	dropins, overrides, dropinsExist, err := loadConfigDropinLayers(configPath, merged, runtime, rejectInvalidDropins, cleanupUnknown)
	if err != nil {
		return nil, nil, nil, err
	}
	if includeSecrets {
		if err := mergeSecretsFile(merged, filepath.Join(filepath.Dir(configPath), "secrets.yml"), runtime); err != nil {
			return nil, nil, nil, err
		}
	}
	if !dropinsExist {
		dropins, overrides = nil, nil
	}
	expandConfigEnvironmentReferences(merged.Content[0])
	encoded, err := marshalYAML(merged)
	return encoded, dropins, overrides, err
}

func persistUnknownKeyCleanup(path, configPath string, original []byte, node *yaml.Node) {
	writePath, err := configWritePath(path, configPath)
	if err != nil {
		return
	}
	encoded, err := marshalYAML(node)
	if err != nil {
		return
	}
	if err := atomicConfigWrite(writePath+".bak", original); err != nil {
		return
	}
	_ = atomicConfigWrite(writePath, encoded)
}

func expandConfigEnvironmentReferences(node *yaml.Node) {
	if node == nil {
		return
	}
	if node.Kind == yaml.ScalarNode && node.Tag == "!!str" {
		node.Value = expandConfigEnvironmentString(node.Value)
	}
	if node.Kind == yaml.MappingNode {
		for index := 1; index < len(node.Content); index += 2 {
			expandConfigEnvironmentReferences(node.Content[index])
		}
		return
	}
	for _, child := range node.Content {
		expandConfigEnvironmentReferences(child)
	}
}

func expandConfigEnvironmentString(value string) string {
	var expanded strings.Builder
	expanded.Grow(len(value))
	for index := 0; index < len(value); {
		if value[index] != '$' || index+1 >= len(value) || value[index+1] != '{' {
			expanded.WriteByte(value[index])
			index++
			continue
		}
		end := strings.IndexByte(value[index+2:], '}')
		if end < 0 {
			expanded.WriteByte(value[index])
			index++
			continue
		}
		end += index + 2
		name, fallback, hasFallback := strings.Cut(value[index+2:end], ":-")
		if name == "" {
			expanded.WriteString(value[index : end+1])
			index = end + 1
			continue
		}
		environment, present := os.LookupEnv(name)
		if !present || (hasFallback && environment == "") {
			if hasFallback {
				environment = fallback
			} else {
				environment = ""
			}
		}
		expanded.WriteString(environment)
		index = end + 1
	}
	return expanded.String()
}

func loadBaseConfigLayer(configPath string, runtime RuntimeConfig, cleanupUnknown ...bool) (*yaml.Node, error) {
	baseInfo, err := os.Stat(configPath)
	if err != nil {
		return nil, fmt.Errorf("inspect %s: %w", configPath, err)
	}
	if !baseInfo.Mode().IsRegular() {
		return nil, fmt.Errorf("%s must be a regular file", configPath)
	}
	if _, err := secureConfigFileMode(configPath, baseInfo, false); err != nil {
		return nil, err
	}
	baseData, err := os.ReadFile(configPath)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", configPath, err)
	}
	var merged yaml.Node
	if err := yaml.Unmarshal(baseData, &merged); err != nil {
		return nil, fmt.Errorf("%s: %w", configPath, err)
	}
	_, statErr := os.Stat(configPath)
	if statErr != nil {
		return nil, fmt.Errorf("inspect %s: %w", configPath, statErr)
	}
	if len(merged.Content) == 0 {
		return nil, fmt.Errorf("%s: empty YAML document", configPath)
	}
	removeDuplicateConfigKeys(merged.Content[0], configPath, "")
	unknownKeysRemoved := discardUnknownConfigKeys(merged.Content[0], configPath)
	if unknownKeysRemoved && len(cleanupUnknown) > 0 && cleanupUnknown[0] {
		persistUnknownKeyCleanup(configPath, configPath, baseData, &merged)
	}
	removeRuntimeShadowedConfigValues(merged.Content[0], runtime)
	if err := validateYAMLNode(merged.Content[0], configPath, ""); err != nil {
		return nil, err
	}
	normalizeConfigLayerBooleans(merged.Content[0], configPath)
	removeUnusableConfigValues(merged.Content[0], "")
	if err := discardInvalidConfigLayer(nil, merged.Content[0], configPath, nil, runtime); err != nil {
		return nil, err
	}
	return &merged, nil
}

func loadConfigDropinLayers(configPath string, merged *yaml.Node, runtime RuntimeConfig, policies ...bool) ([]string, []string, bool, error) {
	dropDir, err := configDropinDir(filepath.Dir(configPath))
	if err != nil {
		return nil, nil, false, fmt.Errorf("resolve configuration drop-ins: %w", err)
	}
	dropInfo, err := os.Stat(dropDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, false, nil
	}
	if err != nil {
		return nil, nil, false, fmt.Errorf("inspect %s: %w", dropDir, err)
	}
	if !dropInfo.IsDir() {
		return nil, nil, false, fmt.Errorf("%s must be a directory", dropDir)
	}
	if err := secureConfigDirectoryMode(dropDir, dropInfo); err != nil {
		return nil, nil, false, err
	}
	entries, err := os.ReadDir(dropDir)
	if err != nil {
		return nil, nil, false, fmt.Errorf("read %s: %w", dropDir, err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	var loaded []string
	overriddenBy := make(map[string]string)
	rejectMalformed := len(policies) > 0 && policies[0]
	cleanupUnknown := len(policies) > 1 && policies[1]
	for _, entry := range entries {
		if !isConfigDropinName(entry.Name()) {
			continue
		}
		file := filepath.Join(dropDir, entry.Name())
		accepted, err := mergeConfigDropinFile(file, merged, loaded, overriddenBy, runtime, rejectMalformed, cleanupUnknown)
		if err != nil {
			return nil, nil, false, err
		}
		if accepted {
			loaded = append(loaded, file)
		}
	}
	keys := make([]string, 0, len(overriddenBy))
	for key := range overriddenBy {
		keys = append(keys, key+" ("+overriddenBy[key]+")")
	}
	sort.Strings(keys)
	return loaded, keys, true, nil
}

func isConfigDropinName(name string) bool {
	return !strings.HasPrefix(name, ".") &&
		(strings.HasSuffix(name, ".yml") || strings.HasSuffix(name, ".yaml")) &&
		!strings.HasSuffix(name, ".bak") && !strings.HasSuffix(name, "~") && !strings.HasSuffix(name, ".orig")
}

func mergeConfigDropinFile(file string, merged *yaml.Node, loaded []string, overriddenBy map[string]string, runtime RuntimeConfig, policies ...bool) (bool, error) {
	rejectMalformed := len(policies) > 0 && policies[0]
	cleanupUnknown := len(policies) > 1 && policies[1]
	eligible, err := secureConfigDropinFile(file)
	if err != nil || !eligible {
		return false, err
	}
	overlay, accepted, err := readConfigDropinLayer(file, runtime, rejectMalformed, cleanupUnknown, filepath.Join(filepath.Dir(filepath.Dir(file)), "server.yml"))
	if err != nil || !accepted {
		return false, err
	}
	if err := discardInvalidConfigLayer(merged.Content[0], overlay.Content[0], file, loaded, runtime); err != nil {
		log.Printf("config: could not validate drop-in %s against lower layers: %v", file, err)
	}
	var fileOverrides []string
	collectYAMLOverrides(merged.Content[0], overlay.Content[0], "", &fileOverrides)
	for _, key := range fileOverrides {
		overriddenBy[key] = filepath.Base(file)
	}
	mergeYAMLNodes(merged.Content[0], overlay.Content[0])
	return true, nil
}

func secureConfigDropinFile(file string) (bool, error) {
	info, err := os.Lstat(file)
	if err != nil {
		return false, fmt.Errorf("inspect %s: %w", file, err)
	}
	isSymlink := info.Mode()&os.ModeSymlink != 0
	if isSymlink {
		if _, err := filepath.EvalSymlinks(file); err != nil {
			return false, fmt.Errorf("resolve %s: %w", file, err)
		}
		info, err = os.Stat(file)
		if err != nil {
			return false, fmt.Errorf("inspect %s target: %w", file, err)
		}
	}
	if !info.Mode().IsRegular() {
		return false, nil
	}
	if _, err := secureConfigFileMode(file, info, isSymlink); err != nil {
		return false, err
	}
	return true, nil
}

var ErrPrivatePath = errors.New("private path enforcement")

func secureConfigFileMode(path string, info os.FileInfo, readOnly bool) (bool, error) {
	if info.Mode().Perm() == 0600 {
		return true, nil
	}
	if !readOnly {
		if err := os.Chmod(path, 0600); err == nil {
			refreshed, statErr := os.Stat(path)
			if statErr != nil {
				return false, fmt.Errorf("verify secured %s: %w", path, statErr)
			}
			if refreshed.Mode().Perm() != 0600 {
				return false, fmt.Errorf("verify secured %s: expected mode 0600, got %04o", path, refreshed.Mode().Perm())
			}
			return true, nil
		} else if info.Mode().Perm()&0077 != 0 {
			return false, fmt.Errorf("%w: %s has mode %04o and cannot be secured to 0600: %v; fix with chmod 0600 %s", ErrPrivatePath, path, info.Mode().Perm(), err, path)
		} else {
			log.Printf("config: using read-only %s without changing mode %04o: %v", path, info.Mode().Perm(), err)
			return true, nil
		}
	}
	if info.Mode().Perm()&0077 != 0 {
		return false, fmt.Errorf("%w: read-only %s has non-private mode %04o; fix the target with chmod 0600", ErrPrivatePath, path, info.Mode().Perm())
	}
	log.Printf("config: reading symlink drop-in %s without changing private target mode %04o", path, info.Mode().Perm())
	return true, nil
}

func secureConfigDirectoryMode(path string, info os.FileInfo) error {
	if info.Mode().Perm() == 0700 {
		return nil
	}
	if err := os.Chmod(path, 0700); err == nil {
		refreshed, statErr := os.Stat(path)
		if statErr != nil {
			return fmt.Errorf("verify secured %s: %w", path, statErr)
		}
		if refreshed.Mode().Perm() != 0700 {
			return fmt.Errorf("verify secured %s: expected mode 0700, got %04o", path, refreshed.Mode().Perm())
		}
		return nil
	} else if info.Mode().Perm()&0077 != 0 {
		return fmt.Errorf("%w: %s has mode %04o and cannot be secured to 0700: %v; fix with chmod 0700 %s", ErrPrivatePath, path, info.Mode().Perm(), err, path)
	} else {
		log.Printf("config: using read-only %s without changing private mode %04o: %v", path, info.Mode().Perm(), err)
		return nil
	}
}

func enforceConfigPermissions(configPath string) error {
	configDir := filepath.Dir(configPath)
	baseInfo, err := os.Stat(configPath)
	if err != nil {
		return fmt.Errorf("inspect %s: %w", configPath, err)
	}
	if !baseInfo.Mode().IsRegular() {
		return fmt.Errorf("%s must be a regular file", configPath)
	}
	if _, err := secureConfigFileMode(configPath, baseInfo, false); err != nil {
		return err
	}
	if err := enforceSecretsConfigPermissions(configDir); err != nil {
		return err
	}
	return enforceConfigDropinPermissions(configDir)
}

func enforceSecretsConfigPermissions(configDir string) error {
	secretsPath := filepath.Join(configDir, "secrets.yml")
	if info, err := os.Lstat(secretsPath); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("%w: secrets.yml must be a regular file with mode 0600", ErrPrivatePath)
		}
		if _, err := secureConfigFileMode(secretsPath, info, false); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect secrets.yml: %w", err)
	}
	return nil
}

func enforceConfigDropinPermissions(configDir string) error {
	dropDir, err := configDropinDir(configDir)
	if err != nil {
		return fmt.Errorf("resolve configuration drop-ins: %w", err)
	}
	dropInfo, err := os.Stat(dropDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect %s: %w", dropDir, err)
	}
	if !dropInfo.IsDir() {
		return fmt.Errorf("%s must be a directory", dropDir)
	}
	if err := secureConfigDirectoryMode(dropDir, dropInfo); err != nil {
		return err
	}
	entries, err := os.ReadDir(dropDir)
	if err != nil {
		return fmt.Errorf("read %s: %w", dropDir, err)
	}
	for _, entry := range entries {
		if !isConfigDropinName(entry.Name()) {
			continue
		}
		if _, err := secureConfigDropinFile(filepath.Join(dropDir, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

func readConfigDropinLayer(file string, runtime RuntimeConfig, rejectMalformed, cleanupUnknown bool, configPath string) (*yaml.Node, bool, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		if !rejectMalformed && errors.Is(err, os.ErrPermission) {
			log.Printf("ERROR: configuration drop-in %s is unreadable after permission repair; skipping it", file)
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("read %s: %w", file, err)
	}
	var overlay yaml.Node
	if err := yaml.Unmarshal(data, &overlay); err != nil {
		if rejectMalformed {
			return nil, false, fmt.Errorf("parse %s: %w", file, err)
		}
		log.Printf("config: skipping malformed drop-in %s: %v", file, err)
		return nil, false, nil
	}
	if len(overlay.Content) == 0 {
		if rejectMalformed {
			return nil, false, fmt.Errorf("%s: empty YAML document", file)
		}
		log.Printf("config: skipping empty drop-in %s", file)
		return nil, false, nil
	}
	if err := normalizeConfigDropin(&overlay, file, runtime, cleanupUnknown, configPath, data); err != nil {
		if rejectMalformed {
			return nil, false, err
		}
		return nil, false, nil
	}
	return &overlay, true, nil
}

func normalizeConfigDropin(overlay *yaml.Node, file string, runtime RuntimeConfig, cleanupUnknown bool, configPath string, raw []byte) error {
	removeDuplicateConfigKeys(overlay.Content[0], file, "")
	unknownKeysRemoved := discardUnknownConfigKeys(overlay.Content[0], file)
	if unknownKeysRemoved && cleanupUnknown {
		persistUnknownKeyCleanup(file, configPath, raw, overlay)
	}
	removeRuntimeShadowedConfigValues(overlay.Content[0], runtime)
	if err := validateYAMLNode(overlay.Content[0], file, ""); err != nil {
		log.Printf("config: skipping invalid drop-in %s: %v", file, err)
		return err
	}
	normalizeConfigLayerBooleans(overlay.Content[0], file)
	removeUnusableConfigValues(overlay.Content[0], "")
	return nil
}

func mergeSecretsFile(merged *yaml.Node, secretsPath string, runtimeOverrides ...RuntimeConfig) error {
	overlay, err := readSecretsConfigOverlay(secretsPath)
	if err != nil || overlay == nil {
		return err
	}
	if merged == nil || len(merged.Content) == 0 {
		return fmt.Errorf("merged configuration is empty")
	}
	if err := discardInvalidConfigLayer(merged.Content[0], overlay.Content[0], secretsPath, nil, runtimeOverrides...); err != nil {
		return err
	}
	mergeYAMLNodes(merged.Content[0], overlay.Content[0])
	return nil
}

func readSecretsConfigOverlay(secretsPath string) (*yaml.Node, error) {
	linkInfo, linkErr := os.Lstat(secretsPath)
	if errors.Is(linkErr, os.ErrNotExist) {
		return nil, nil
	}
	if linkErr != nil {
		return nil, fmt.Errorf("inspect secrets.yml: %w", linkErr)
	}
	if linkInfo.Mode()&os.ModeSymlink != 0 || !linkInfo.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: secrets.yml must be a regular file with mode 0600", ErrPrivatePath)
	}
	info, err := os.Stat(secretsPath)
	if err != nil {
		return nil, fmt.Errorf("inspect secrets.yml: %w", err)
	}
	if _, err := secureConfigFileMode(secretsPath, info, false); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(secretsPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read secrets.yml: %w", err)
	}
	var overlay yaml.Node
	if err := yaml.Unmarshal(data, &overlay); err != nil {
		return nil, fmt.Errorf("parse secrets.yml: %w", err)
	}
	if len(overlay.Content) == 0 {
		return nil, fmt.Errorf("secrets.yml: empty YAML document")
	}
	removeDuplicateConfigKeys(overlay.Content[0], secretsPath, "")
	discardUnknownConfigKeys(overlay.Content[0], secretsPath)
	if err := validateYAMLNode(overlay.Content[0], secretsPath, ""); err != nil {
		return nil, err
	}
	normalizeConfigLayerBooleans(overlay.Content[0], secretsPath)
	retainSecretConfigKeys(overlay.Content[0], "")
	removeUnusableConfigValues(overlay.Content[0], "")
	return &overlay, nil
}

func retainSecretConfigKeys(node *yaml.Node, prefix string) bool {
	if node == nil {
		return false
	}
	if node.Kind != yaml.MappingNode {
		if prefix != "" && isSecretConfigNode(prefix, node) {
			return true
		}
		if prefix != "" {
			log.Printf("config: ignoring non-secret key %s in secrets.yml", prefix)
		}
		return false
	}
	for index := 0; index+1 < len(node.Content); {
		keyNode, valueNode := node.Content[index], node.Content[index+1]
		key := keyNode.Value
		if prefix != "" {
			key = prefix + "." + key
		}
		if retainSecretConfigKeys(valueNode, key) {
			index += 2
			continue
		}
		node.Content = append(node.Content[:index], node.Content[index+2:]...)
	}
	return len(node.Content) > 0
}

func isSecretConfigNode(path string, node *yaml.Node) bool {
	var value interface{}
	if err := node.Decode(&value); err != nil {
		return false
	}
	root := value
	parts := strings.Split(path, ".")
	for index := len(parts) - 1; index >= 0; index-- {
		root = map[string]interface{}{parts[index]: root}
	}
	settings, ok := root.(map[string]interface{})
	return ok && len(extractSecretSettings(settings)) > 0
}

func validateYAMLNode(node *yaml.Node, file, key string) error {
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

func removeDuplicateConfigKeys(node *yaml.Node, file, prefix string) {
	if node == nil || node.Kind != yaml.MappingNode {
		return
	}
	seen := make(map[string]bool, len(node.Content)/2)
	duplicates := make(map[string]bool)
	loggedDuplicates := make(map[string]bool)
	for index := 0; index+1 < len(node.Content); index += 2 {
		key := node.Content[index].Value
		if seen[key] {
			duplicates[key] = true
		}
		seen[key] = true
	}
	for index := 0; index+1 < len(node.Content); {
		keyNode := node.Content[index]
		if duplicates[keyNode.Value] {
			key := keyNode.Value
			if prefix != "" {
				key = prefix + "." + key
			}
			if !loggedDuplicates[key] {
				fmt.Fprintf(os.Stderr, "Warning: %s:%d: %s: duplicated key; ignoring this file-layer value\n", file, keyNode.Line, key)
				loggedDuplicates[key] = true
			}
			node.Content = append(node.Content[:index], node.Content[index+2:]...)
			continue
		}
		key := keyNode.Value
		if prefix != "" {
			key = prefix + "." + key
		}
		removeDuplicateConfigKeys(node.Content[index+1], file, key)
		index += 2
	}
}

func removeUnusableConfigValues(node *yaml.Node, prefix string) {
	if node == nil || node.Kind != yaml.MappingNode {
		return
	}
	for index := 0; index+1 < len(node.Content); {
		keyNode, valueNode := node.Content[index], node.Content[index+1]
		key := keyNode.Value
		if prefix != "" {
			key = prefix + "." + key
		}
		removeUnusableConfigValues(valueNode, key)
		if configValueIsUnusable(valueNode, key) {
			node.Content = append(node.Content[:index], node.Content[index+2:]...)
			continue
		}
		index += 2
	}
}

func configValueIsUnusable(node *yaml.Node, key string) bool {
	if node == nil || node.Tag == "!!null" {
		return true
	}
	if key == "web.cors" {
		return false
	}
	switch node.Kind {
	case yaml.ScalarNode:
		return node.Tag == "!!str" && strings.TrimSpace(node.Value) == ""
	case yaml.SequenceNode:
		return len(node.Content) == 0
	case yaml.MappingNode:
		return len(node.Content) == 0
	default:
		return false
	}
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

func discardInvalidConfigLayer(lower, layer *yaml.Node, file string, priorFiles []string, runtimeOverrides ...RuntimeConfig) error {
	if layer == nil {
		return nil
	}
	if len(runtimeOverrides) > 0 {
		removeRuntimeShadowedConfigValues(layer, runtimeOverrides[0])
	}
	discardInvalidTypedValues(lower, layer, file)
	cfg, err := configLayerValidationConfig(lower, layer, file, priorFiles, runtimeOverrides...)
	if err != nil || cfg == nil {
		return err
	}
	before, err := marshalYAML(cfg)
	if err != nil {
		return err
	}
	validateConfig(cfg)
	after, err := marshalYAML(cfg)
	if err != nil {
		return err
	}
	defaults, err := marshalYAML(DefaultAppConfig())
	if err != nil {
		return err
	}
	paths, err := invalidConfigFallbackPaths(before, after, defaults, layer)
	if err != nil {
		return err
	}
	for _, key := range paths {
		removeYAMLPath(layer, strings.Split(key, "."))
	}
	return nil
}

func removeRuntimeShadowedConfigValues(layer *yaml.Node, runtime RuntimeConfig) {
	if runtime.Port != "" {
		removeYAMLPath(layer, []string{"server", "port"})
	}
	if runtime.Address != "" {
		removeYAMLPath(layer, []string{"server", "address"})
	}
	if runtime.BaseURL != "" {
		removeYAMLPath(layer, []string{"server", "base_path"})
	}
	if runtime.Mode != "" {
		removeYAMLPath(layer, []string{"server", "mode"})
	}
	if runtime.PIDFile != "" {
		removeYAMLPath(layer, []string{"server", "pid"})
	}
	if runtime.DaemonSet {
		removeYAMLPath(layer, []string{"server", "daemonize"})
	}
	if _, ok := runtimeOutputSetting(runtime); ok {
		removeYAMLPath(layer, []string{"output", "color"})
	}
	if _, ok := parseRuntimeOutputValue(runtime.OutputEmoji, false); ok {
		removeYAMLPath(layer, []string{"output", "emoji"})
	}
}

func configLayerValidationConfig(lower, layer *yaml.Node, file string, priorFiles []string, runtimeOverrides ...RuntimeConfig) (*AppConfig, error) {
	candidate, err := cloneYAMLNode(lower)
	if err != nil {
		return nil, err
	}
	if candidate == nil {
		candidate = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	}
	mergeYAMLNodes(candidate, layer)
	candidateData, err := yaml.Marshal(candidate)
	if err != nil {
		return nil, err
	}
	cfg := DefaultAppConfig()
	if err := UnmarshalConfigYAML(candidateData, cfg); err != nil {
		return nil, nil
	}
	if len(runtimeOverrides) > 0 {
		applyRuntimeConfigForValidation(cfg, runtimeOverrides[0])
	}
	sources := make(map[string]configSourceLocation)
	for _, priorFile := range priorFiles {
		prior, readErr := readConfigNode(priorFile)
		if readErr != nil || len(prior.Content) == 0 {
			continue
		}
		canonicalizeConfigNode(prior.Content[0])
		mergeConfigSourceLocations(prior.Content[0], "", priorFile, sources)
	}
	layerForSources, err := cloneYAMLNode(layer)
	if err != nil {
		return nil, err
	}
	if len(layerForSources.Content) > 0 {
		canonicalizeConfigNode(layerForSources.Content[0])
		mergeConfigSourceLocations(layerForSources.Content[0], "", file, sources)
	}
	cfg.configSources = sources
	cfg.suppressConfigErrors = true
	if len(runtimeOverrides) > 0 {
		applyRuntimeConfigSources(cfg, runtimeOverrides[0])
	}
	return cfg, nil
}

func invalidConfigFallbackPaths(before, after, defaults []byte, layer *yaml.Node) ([]string, error) {
	beforeValues, err := yamlLeafValues(before)
	if err != nil {
		return nil, err
	}
	afterValues, err := yamlLeafValues(after)
	if err != nil {
		return nil, err
	}
	defaultValues, err := yamlLeafValues(defaults)
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0)
	for key, value := range beforeValues {
		updated, exists := afterValues[key]
		fallback, hasDefault := defaultValues[key]
		path := strings.Split(key, ".")
		if exists && hasDefault && !reflect.DeepEqual(value, updated) && reflect.DeepEqual(updated, fallback) && yamlMapPath(layer, path) != nil {
			paths = append(paths, key)
		}
	}
	sort.Strings(paths)
	return paths, nil
}

func discardInvalidTypedValues(lower, layer *yaml.Node, file string) {
	for {
		remaining, err := configLayerTypeErrorCount(lower, layer)
		if err != nil || remaining == 0 {
			return
		}
		path, found := firstInvalidConfigLayerPath(lower, layer, remaining)
		if !found {
			return
		}
		line := yamlPathLine(layer, strings.Split(path, "."))
		removeYAMLPath(layer, strings.Split(path, "."))
		fmt.Fprintf(os.Stderr, "Warning: %s:%d: %s: wrong type; ignoring this layer's value\n", file, line, path)
	}
}

func configLayerTypeErrorCount(lower, layer *yaml.Node) (int, error) {
	candidate, err := cloneYAMLNode(lower)
	if err != nil {
		return 0, err
	}
	if candidate == nil {
		candidate = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	}
	mergeYAMLNodes(candidate, layer)
	data, err := yaml.Marshal(candidate)
	if err != nil {
		return 0, err
	}
	decodeErr := UnmarshalConfigYAML(data, DefaultAppConfig())
	return yamlTypeErrorCount(decodeErr), nil
}

func firstInvalidConfigLayerPath(lower, layer *yaml.Node, remaining int) (string, bool) {
	for _, path := range yamlLeafPaths(layer, "") {
		testLayer, err := cloneYAMLNode(layer)
		if err != nil {
			return "", false
		}
		removeYAMLPath(testLayer, strings.Split(path, "."))
		testCandidate, err := cloneYAMLNode(lower)
		if err != nil {
			return "", false
		}
		if testCandidate == nil {
			testCandidate = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		}
		mergeYAMLNodes(testCandidate, testLayer)
		testData, err := yaml.Marshal(testCandidate)
		if err != nil {
			continue
		}
		if yamlTypeErrorCount(UnmarshalConfigYAML(testData, DefaultAppConfig())) < remaining {
			return path, true
		}
	}
	return "", false
}

func yamlTypeErrorCount(err error) int {
	var typeErr *yaml.TypeError
	if errors.As(err, &typeErr) {
		return len(typeErr.Errors)
	}
	return 0
}

func yamlLeafPaths(node *yaml.Node, prefix string) []string {
	if node == nil {
		return nil
	}
	if node.Kind != yaml.MappingNode {
		if prefix == "" {
			return nil
		}
		return []string{prefix}
	}
	var paths []string
	for index := 0; index+1 < len(node.Content); index += 2 {
		key := node.Content[index].Value
		if prefix != "" {
			key = prefix + "." + key
		}
		paths = append(paths, yamlLeafPaths(node.Content[index+1], key)...)
	}
	return paths
}

func yamlPathLine(node *yaml.Node, path []string) int {
	if node == nil || node.Kind != yaml.MappingNode || len(path) == 0 {
		return 1
	}
	for index := 0; index+1 < len(node.Content); index += 2 {
		if node.Content[index].Value != path[0] {
			continue
		}
		if len(path) == 1 {
			return node.Content[index].Line
		}
		return yamlPathLine(node.Content[index+1], path[1:])
	}
	return 1
}

func cloneYAMLNode(source *yaml.Node) (*yaml.Node, error) {
	if source == nil {
		return nil, nil
	}
	data, err := yaml.Marshal(source)
	if err != nil {
		return nil, err
	}
	var clone yaml.Node
	if err := yaml.Unmarshal(data, &clone); err != nil {
		return nil, err
	}
	if len(clone.Content) == 0 {
		return nil, nil
	}
	return clone.Content[0], nil
}

func yamlLeafValues(data []byte) (map[string]interface{}, error) {
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return nil, err
	}
	values := make(map[string]interface{})
	if len(document.Content) > 0 {
		collectYAMLLeafValues(document.Content[0], "", values)
	}
	return values, nil
}

func collectYAMLLeafValues(node *yaml.Node, prefix string, values map[string]interface{}) {
	if node == nil {
		return
	}
	if node.Kind != yaml.MappingNode {
		if prefix != "" {
			var value interface{}
			if node.Decode(&value) == nil {
				values[prefix] = value
			}
		}
		return
	}
	for index := 0; index+1 < len(node.Content); index += 2 {
		key := node.Content[index].Value
		if prefix != "" {
			key = prefix + "." + key
		}
		collectYAMLLeafValues(node.Content[index+1], key, values)
	}
}

func removeYAMLPath(node *yaml.Node, path []string) {
	if node == nil || node.Kind != yaml.MappingNode || len(path) == 0 {
		return
	}
	if len(path) == 1 {
		removeYAMLKey(node, path[0])
		return
	}
	removeYAMLPath(yamlMapValue(node, path[0]), path[1:])
}

func yamlMapPath(node *yaml.Node, path []string) *yaml.Node {
	for _, key := range path {
		node = yamlMapValue(node, key)
		if node == nil {
			return nil
		}
	}
	return node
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
	validateCoreConfig(cfg, defaults)
	validatePrivacyAndWebConfig(cfg, defaults)
	validateServerIdentityConfig(cfg, defaults.Server)
	validateRateLimitConfig(cfg, defaults.Server.RateLimit)
	validateProxyConfig(cfg, defaults.Server.TrustedProxies)
	validateContactWebhooks(cfg)
	validateCacheConfig(&cfg.Server.Cache, defaults.Server.Cache, cfg)
	if cfg.Server.RateLimit.GlobalBurst <= 0 {
		warnConfigValue(cfg, "limit.global_burst", "invalid value, using default %d", defaults.Server.RateLimit.GlobalBurst)
		cfg.Server.RateLimit.GlobalBurst = defaults.Server.RateLimit.GlobalBurst
	}
	validateSSLConfig(cfg, defaults.Server.SSL)
	validateSessionAndCompressionConfig(cfg, defaults.Server)
	validateCORS(&cfg.Server.CORS, defaults.Server.CORS, cfg)
	validateSEOConfig(cfg, defaults.Server.SEO)
	validateCustomLogTypes(cfg, defaults)
	validateAuditLogConfig(cfg)
	validateBackupAndMaintenanceConfig(cfg, defaults.Server)
}

func validateCacheConfig(cfg *CacheConfig, defaults CacheConfig, appConfig *AppConfig) {
	for _, setting := range []struct {
		name  string
		value *string
	}{
		{name: "cache.timeout", value: &cfg.Timeout},
		{name: "cache.ttl", value: &cfg.TTL},
	} {
		parsed, err := time.ParseDuration(*setting.value)
		if err != nil || parsed <= 0 {
			warnConfigValue(appConfig, setting.name, "invalid duration; using default %s", map[string]string{
				"cache.timeout": defaults.Timeout,
				"cache.ttl":     defaults.TTL,
			}[setting.name])
			if setting.name == "cache.timeout" {
				*setting.value = defaults.Timeout
			} else {
				*setting.value = defaults.TTL
			}
		}
	}
}

func validateContactWebhooks(cfg *AppConfig) {
	roles := []struct {
		name   string
		config *ContactRoleConfig
	}{
		{"admin", &cfg.Server.Contact.Admin},
		{"security", &cfg.Server.Contact.Security},
		{"abuse", &cfg.Server.Contact.Abuse},
		{"general", &cfg.Server.Contact.General},
	}
	for _, role := range roles {
		endpoint := strings.TrimSpace(role.config.Webhooks["generic"])
		if endpoint == "" {
			continue
		}
		parsed, err := url.Parse(endpoint)
		if err == nil && strings.EqualFold(parsed.Scheme, "https") && parsed.Host != "" {
			continue
		}
		warnConfigValue(cfg, "contact."+role.name+".webhooks_generic", "invalid generic webhook URL; ignoring value because HTTPS is required")
		role.config.Webhooks["generic"] = ""
	}
}

func validateCoreConfig(cfg *AppConfig, defaults *AppConfig) {
	validateI18NConfig(&cfg.Server.I18N, defaults.Server.I18N, cfg)
	validateURLDetectionConfig(cfg, defaults.Server.URLDetection)
	validateDebugConfig(cfg, defaults.Debug)
	validateDataConfig(&cfg.Data, defaults.Data, cfg)
	validateRequestLimits(&cfg.Server.Limits, defaults.Server.Limits, cfg)
	activeRequests := &cfg.Server.Limits.MaxActiveRequests
	if activeRequests.Present && (activeRequests.Invalid || activeRequests.Value < 1 || activeRequests.Value > 65536) {
		warnConfigValue(cfg, "limit.max_active_requests", "invalid value, using CPU-scaled default %d", DefaultMaxActiveRequests())
		*activeRequests = OptionalInt{Value: DefaultMaxActiveRequests(), Present: true}
	}
	validateDatabaseConfig(&cfg.Server.Database, defaults.Server.Database, cfg)
	validateMetricsConfig(&cfg.Server.Metrics, defaults.Server.Metrics, cfg)
	validateRemoteLogsConfig(&cfg.Server.Logs.Remote, defaults.Server.Logs.Remote, cfg)
}

func validateRequestLimits(cfg *LimitsConfig, defaults LimitsConfig, appConfig *AppConfig) {
	if !validConfigBodySize(cfg.MaxBodySize) {
		warnConfigValue(appConfig, "limit.max_body_size", "invalid size; using default %s", defaults.MaxBodySize)
		cfg.MaxBodySize = defaults.MaxBodySize
	}
	for _, setting := range []struct {
		name     string
		value    *string
		fallback string
	}{
		{name: "limit.read_timeout", value: &cfg.ReadTimeout, fallback: defaults.ReadTimeout},
		{name: "limit.write_timeout", value: &cfg.WriteTimeout, fallback: defaults.WriteTimeout},
		{name: "limit.idle_timeout", value: &cfg.IdleTimeout, fallback: defaults.IdleTimeout},
	} {
		parsed, err := time.ParseDuration(*setting.value)
		if err == nil && parsed > 0 {
			continue
		}
		warnConfigValue(appConfig, setting.name, "invalid duration; using default %s", setting.fallback)
		*setting.value = setting.fallback
	}
}

func validConfigBodySize(value string) bool {
	match := bodySizePattern.FindStringSubmatch(strings.ToUpper(strings.TrimSpace(value)))
	if len(match) != 3 {
		return false
	}
	amount, err := strconv.ParseInt(match[1], 10, 64)
	if err != nil || amount < 1 {
		return false
	}
	multiplier := int64(1)
	switch match[2] {
	case "KB":
		multiplier = 1024
	case "MB":
		multiplier = 1024 * 1024
	case "GB":
		multiplier = 1024 * 1024 * 1024
	}
	return amount <= int64(^uint64(0)>>1)/multiplier
}

func validatePrivacyAndWebConfig(cfg *AppConfig, defaults *AppConfig) {
	validatePrivacyConfig(&cfg.Server.Privacy, defaults.Server.Privacy, cfg)
	validateLLMSConfig(&cfg.Web.LLMS, cfg)
	if cfg.Web.CustomDomains.Max < 0 {
		warnConfigValue(cfg, "web.custom_domains.max", "invalid value, using default %d", defaults.Web.CustomDomains.Max)
		cfg.Web.CustomDomains.Max = defaults.Web.CustomDomains.Max
	}
	validateWebHeaderConfig(cfg, defaults.Web)
	if cfg.Web.Reports.RateLimitPerMinute <= 0 {
		warnConfigValue(cfg, "web.reports.rate_limit_per_minute", "invalid value, using default %d", defaults.Web.Reports.RateLimitPerMinute)
		cfg.Web.Reports.RateLimitPerMinute = defaults.Web.Reports.RateLimitPerMinute
	}
	if cfg.Web.Reports.RateLimitPerIPBurst <= 0 {
		warnConfigValue(cfg, "web.reports.rate_limit_per_ip_burst", "invalid value, using default %d", defaults.Web.Reports.RateLimitPerIPBurst)
		cfg.Web.Reports.RateLimitPerIPBurst = defaults.Web.Reports.RateLimitPerIPBurst
	}
	validateWebUINotifications(&cfg.Server.Notifications.WebUI, defaults.Server.Notifications.WebUI, cfg)
	accent := strings.TrimSpace(cfg.Web.UI.Accent)
	if accent != "" && !regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`).MatchString(accent) {
		warnConfigValue(cfg, "web.ui.accent", "invalid value; using the built-in theme accent")
		accent = ""
	}
	cfg.Web.UI.Accent = accent
	if !cfg.Server.Privacy.Consent.ShowUntilAcknowledged {
		warnConfigValue(cfg, "privacy.consent.show_until_acknowledged", "must remain true; resetting to true")
		cfg.Server.Privacy.Consent.ShowUntilAcknowledged = true
	}
	validateServerSecurityConfig(cfg, defaults)
	if cfg.Server.SEO.Feed.MaxItems < 1 || cfg.Server.SEO.Feed.MaxItems > 200 {
		warnConfigValue(cfg, "seo.feed.max_items", "invalid value %d, using default %d", cfg.Server.SEO.Feed.MaxItems, defaults.Server.SEO.Feed.MaxItems)
		cfg.Server.SEO.Feed.MaxItems = defaults.Server.SEO.Feed.MaxItems
	}
	validateSEOOptions(&cfg.Server.SEO, defaults.Server.SEO, cfg)
}

func validateWebHeaderConfig(cfg *AppConfig, defaults WebConfig) {
	hsts := &cfg.Web.HSTS
	if hsts.MaxAgeSeconds < 0 {
		warnConfigValue(cfg, "web.hsts.max_age", "invalid value, using default %d", defaults.HSTS.MaxAgeSeconds)
		hsts.MaxAgeSeconds = defaults.HSTS.MaxAgeSeconds
	}
	if hsts.Enabled && hsts.MaxAgeSeconds == 0 {
		warnConfigValue(cfg, "web.hsts.max_age", "zero disables HSTS")
	}
	headers := &cfg.Web.Headers
	for _, item := range []struct {
		name     string
		value    *string
		valid    []string
		fallback string
	}{
		{"coop", &headers.COOP, []string{"unsafe-none", "same-origin-allow-popups", "same-origin", "noopener-allow-popups"}, defaults.Headers.COOP},
		{"coep", &headers.COEP, []string{"unsafe-none", "require-corp", "credentialless"}, defaults.Headers.COEP},
		{"corp", &headers.CORP, []string{"cross-origin", "same-site", "same-origin"}, defaults.Headers.CORP},
		{"cross_domain_policies", &headers.CrossDomainPolicies, []string{"none", "master-only", "by-content-type", "by-ftp-filename", "all"}, defaults.Headers.CrossDomainPolicies},
		{"dns_prefetch_control", &headers.DNSPrefetchControl, []string{"", "on", "off"}, defaults.Headers.DNSPrefetchControl},
	} {
		if !containsConfigValue(item.valid, strings.ToLower(*item.value)) {
			warnConfigValue(cfg, "web.headers."+item.name, "invalid value %q, using default %q", *item.value, item.fallback)
			*item.value = item.fallback
		} else {
			*item.value = strings.ToLower(*item.value)
		}
	}
	if headers.NELMaxAgeSeconds < 0 {
		warnConfigValue(cfg, "web.headers.nel_max_age_seconds", "invalid value, using default %d", defaults.Headers.NELMaxAgeSeconds)
		headers.NELMaxAgeSeconds = defaults.Headers.NELMaxAgeSeconds
	}
	if headers.NELSampleRate < 0 || headers.NELSampleRate > 1 || math.IsNaN(headers.NELSampleRate) || math.IsInf(headers.NELSampleRate, 0) {
		warnConfigValue(cfg, "web.headers.nel_sample_rate", "invalid value, using default %g", defaults.Headers.NELSampleRate)
		headers.NELSampleRate = defaults.Headers.NELSampleRate
	}
}

func containsConfigValue(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func validatePrivacyConfig(cfg *PrivacyConfig, defaults PrivacyConfig, sources ...*AppConfig) {
	validatePrivacyConsent(cfg, defaults, sources...)
	validatePrivacyRetention(cfg, defaults, sources...)
	validatePrivacyDisclosure(cfg, defaults, sources...)
}

func validatePrivacyConsent(cfg *PrivacyConfig, defaults PrivacyConfig, sources ...*AppConfig) {
	if utf8.RuneCountInString(cfg.Consent.Message) > 2000 {
		warnConfigValueWithSources(sources, "privacy.consent.message", "exceeds 2000 characters; using the lower-priority value")
		cfg.Consent.Message = defaults.Consent.Message
	}
	if utf8.RuneCountInString(cfg.Consent.MessageIfSold) > 2000 {
		warnConfigValueWithSources(sources, "privacy.consent.message_if_sold", "exceeds 2000 characters; using the lower-priority value")
		cfg.Consent.MessageIfSold = defaults.Consent.MessageIfSold
	}
	for _, field := range []struct {
		key   string
		value *string
		base  string
	}{
		{"privacy.consent.buttons_decline", &cfg.Consent.ButtonsDecline, defaults.Consent.ButtonsDecline},
		{"privacy.consent.buttons_accept", &cfg.Consent.ButtonsAccept, defaults.Consent.ButtonsAccept},
		{"privacy.consent.preferences_text", &cfg.Consent.PreferencesText, defaults.Consent.PreferencesText},
	} {
		if utf8.RuneCountInString(*field.value) > 40 {
			warnConfigValueWithSources(sources, field.key, "exceeds 40 characters; using the lower-priority value")
			*field.value = field.base
		}
	}
	if utf8.RuneCountInString(cfg.Consent.PolicyText) > 80 {
		warnConfigValueWithSources(sources, "privacy.consent.policy_text", "exceeds 80 characters; using the lower-priority value")
		cfg.Consent.PolicyText = defaults.Consent.PolicyText
	}
	if len(cfg.Consent.PolicyVersion) < 1 || len(cfg.Consent.PolicyVersion) > 32 || !regexp.MustCompile(`^[A-Za-z0-9._-]+$`).MatchString(cfg.Consent.PolicyVersion) {
		warnConfigValueWithSources(sources, "privacy.consent.policy_version", "must be 1-32 ASCII letters, digits, dots, underscores or hyphens; using the lower-priority value")
		cfg.Consent.PolicyVersion = defaults.Consent.PolicyVersion
	}
	if !validPrivacyPolicyURL(cfg.Consent.PolicyURL) {
		warnConfigValueWithSources(sources, "privacy.consent.policy_url", "must be a same-site path or an HTTPS URL; using the lower-priority value")
		cfg.Consent.PolicyURL = defaults.Consent.PolicyURL
	}
}

func validatePrivacyRetention(cfg *PrivacyConfig, defaults PrivacyConfig, sources ...*AppConfig) {
	if cfg.Retention.Period.Text != "" && utf8.RuneCountInString(cfg.Retention.Period.Text) > 2000 {
		warnConfigValueWithSources(sources, "privacy.retention.period", "exceeds 2000 characters; using the lower-priority value")
		cfg.Retention.Period = defaults.Retention.Period
	}
	for _, value := range cfg.Retention.Period.Values {
		if utf8.RuneCountInString(value) > 2000 {
			warnConfigValueWithSources(sources, "privacy.retention.period", "a localized value exceeds 2000 characters; using the lower-priority value")
			cfg.Retention.Period = defaults.Retention.Period
			break
		}
	}
}

func validatePrivacyDisclosure(cfg *PrivacyConfig, defaults PrivacyConfig, sources ...*AppConfig) {
	if len(cfg.Data.Sharing) > 20 || !validPrivacySharing(cfg.Data.Sharing) {
		warnConfigValueWithSources(sources, "privacy.data.sharing", "exceeds the entry or text limits; using the lower-priority value")
		cfg.Data.Sharing = defaults.Data.Sharing
	}
	if len(cfg.ThirdParty.Services) > 50 || !validPrivacyThirdPartyServices(cfg.ThirdParty.Services) {
		warnConfigValueWithSources(sources, "privacy.third_party.services", "exceeds the entry or field limits; using the lower-priority value")
		cfg.ThirdParty.Services = defaults.ThirdParty.Services
	}
}

func validPrivacyPolicyURL(raw string) bool {
	if strings.HasPrefix(raw, "/") {
		return !strings.HasPrefix(raw, "//") && !strings.HasPrefix(raw, "/\\") && !strings.ContainsAny(raw, "\\\r\n")
	}
	parsed, err := url.Parse(raw)
	return err == nil && parsed.Scheme == "https" && parsed.Hostname() != "" && parsed.User == nil
}

func validPrivacySharing(values []SharingCondition) bool {
	for _, value := range values {
		if utf8.RuneCountInString(value.Condition) > 500 || utf8.RuneCountInString(value.When) > 500 || utf8.RuneCountInString(value.Data) > 500 {
			return false
		}
	}
	return true
}

func validPrivacyThirdPartyServices(values []ThirdPartyService) bool {
	for _, value := range values {
		if strings.TrimSpace(value.Name) == "" || strings.TrimSpace(value.Purpose) == "" || strings.TrimSpace(value.DataSent) == "" ||
			utf8.RuneCountInString(value.Name) > 200 || utf8.RuneCountInString(value.Purpose) > 200 || utf8.RuneCountInString(value.DataSent) > 200 ||
			!validPrivacyHTTPSURL(value.PolicyURL) {
			return false
		}
	}
	return true
}

func validPrivacyHTTPSURL(raw string) bool {
	parsed, err := url.Parse(raw)
	return err == nil && parsed.Scheme == "https" && parsed.Hostname() != "" && parsed.User == nil
}

func validateServerSecurityConfig(cfg *AppConfig, defaults *AppConfig) {
	validateGeoIPConfig(&cfg.Server.GeoIP, defaults.Server.GeoIP, cfg)
	validateBlocklistsConfig(&cfg.Server.Security.Blocklists, defaults.Server.Security.Blocklists, cfg)
	validateUpdateChannel(&cfg.Server.Update, defaults.Server.Update, cfg)
	validatePGPKeyservers(cfg)
	validateIPSecurityConfig(&cfg.Server.Security, cfg)
	if err := ValidateTracking(&cfg.Tracking); err != nil {
		warnConfigValue(cfg, "tracking", "invalid configuration: %v; analytics disabled", err)
		cfg.Tracking = defaults.Tracking
	}
	validateContactCaptcha(&cfg.Server.Pages.Contact, defaults.Server.Pages.Contact)
}

func validateSSLConfig(cfg *AppConfig, defaults SSLConfig) {
	// Validate SSL settings
	if cfg.Server.SSL.Key != "" && cfg.Server.SSL.Cert == "" {
		warnConfigValue(cfg, "ssl.key", "ignored because ssl.cert is empty")
		cfg.Server.SSL.Key = defaults.Key
	}
	if cfg.Server.SSL.MinVersion != "TLS1.2" && cfg.Server.SSL.MinVersion != "TLS1.3" {
		warnConfigValue(cfg, "ssl.min_version", "invalid value %q, using default %q", cfg.Server.SSL.MinVersion, defaults.MinVersion)
		cfg.Server.SSL.MinVersion = defaults.MinVersion
	}
	var domains []string
	seen := make(map[string]struct{}, len(cfg.Server.SSL.LetsEncrypt.Domains))
	for index, domain := range cfg.Server.SSL.LetsEncrypt.Domains {
		domain, _ = NormalizeDomainEntry(domain)
		if domain == "" || !IsValidSSLHost(domain) {
			warnConfigValue(cfg, fmt.Sprintf("ssl.letsencrypt.domains[%d]", index), "invalid certificate domain; ignoring this entry")
			continue
		}
		if _, exists := seen[domain]; exists {
			continue
		}
		seen[domain] = struct{}{}
		domains = append(domains, domain)
	}
	cfg.Server.SSL.LetsEncrypt.Domains = domains

}

func validateServerIdentityConfig(cfg *AppConfig, defaults ServerSettings) {
	validateServerPort(cfg, defaults.Port)
	validateServerAddressAndMode(cfg, defaults)
	validateServerAPIVersion(cfg, defaults.APIVersion)
}

func validateServerPort(cfg *AppConfig, defaultPort string) {
	// Validate port (invalid values use the configured random default per PART 5).
	if !validRuntimePort(strings.TrimSpace(cfg.Server.Port)) {
		warnConfigValue(cfg, "server.port", "invalid value %q, using default %s", cfg.Server.Port, defaultPort)
		cfg.Server.Port = defaultPort
	}
}

func validateServerAddressAndMode(cfg *AppConfig, defaults ServerSettings) {
	if !validServerAddress(cfg.Server.Address) {
		warnConfigValue(cfg, "server.address", "invalid IP address %q, using default %q", cfg.Server.Address, defaults.Address)
		cfg.Server.Address = defaults.Address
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
			warnConfigValue(cfg, "server.mode", "invalid value %q, using default %q", cfg.Server.Mode, defaults.Mode)
			cfg.Server.Mode = defaults.Mode
		}
	}

}

func validateServerAPIVersion(cfg *AppConfig, defaultVersion string) {
	// Validate API version (must be non-empty, lowercase "v" + digits, per PART 14)
	if !apiVersionPattern.MatchString(cfg.Server.APIVersion) {
		warnConfigValue(cfg, "server.api_version", "invalid value %q, using default %q", cfg.Server.APIVersion, defaultVersion)
		cfg.Server.APIVersion = defaultVersion
	}
}

func validateRateLimitConfig(cfg *AppConfig, defaults RateLimitConfig) {
	for name, pair := range map[string]*RateLimitClassConfig{"read": &cfg.Server.RateLimit.Read, "write": &cfg.Server.RateLimit.Write, "health": &cfg.Server.RateLimit.Health, "strict": &cfg.Server.RateLimit.Strict, "auth_failures": &cfg.Server.RateLimit.AuthFailures} {
		fallback := defaults.Read
		switch name {
		case "write":
			fallback = defaults.Write
		case "health":
			fallback = defaults.Health
		case "strict":
			fallback = defaults.Strict
		case "auth_failures":
			fallback = defaults.AuthFailures
		}
		if pair.Requests <= 0 {
			warnConfigValue(cfg, "limit."+name+".requests", "invalid value, using default %d", fallback.Requests)
			pair.Requests = fallback.Requests
		}
		if pair.Window < 1 || pair.Window > 86400 {
			warnConfigValue(cfg, "limit."+name+".window", "invalid value, using default %d", fallback.Window)
			pair.Window = fallback.Window
		}
		if name == "auth_failures" {
			if pair.PrefixRequests < 1 || pair.PrefixRequests > 1000000 {
				warnConfigValue(cfg, "limit.auth_failures.prefix_requests", "invalid value, using default %d", fallback.PrefixRequests)
				pair.PrefixRequests = fallback.PrefixRequests
			}
			if pair.GlobalRequests < 1 || pair.GlobalRequests > 1000000 {
				warnConfigValue(cfg, "limit.auth_failures.global_requests", "invalid value, using default %d", fallback.GlobalRequests)
				pair.GlobalRequests = fallback.GlobalRequests
			}
		}
	}
}

func validateProxyConfig(cfg *AppConfig, defaults TrustedProxiesConfig) {
	validProxies := make([]string, 0, len(cfg.Server.TrustedProxies.Additional))
	invalidProxy := false
	for _, value := range cfg.Server.TrustedProxies.Additional {
		if net.ParseIP(strings.TrimSpace(value)) != nil {
			validProxies = append(validProxies, strings.TrimSpace(value))
			continue
		}
		if _, _, err := net.ParseCIDR(strings.TrimSpace(value)); err == nil {
			validProxies = append(validProxies, strings.TrimSpace(value))
			continue
		}
		invalidProxy = true
	}
	if invalidProxy {
		warnConfigValue(cfg, "proxy.trusted", "invalid IP address or CIDR entries are ignored")
		cfg.Server.TrustedProxies.Additional = validProxies
	}
	header := strings.TrimSpace(cfg.Server.TrustedProxies.IPHeader)
	if header == "" || strings.EqualFold(header, "auto") {
		cfg.Server.TrustedProxies.IPHeader = defaults.IPHeader
		if cfg.Server.TrustedProxies.IPHeader == "" {
			cfg.Server.TrustedProxies.IPHeader = "auto"
		}
		return
	}
	if !httpguts.ValidHeaderFieldName(header) {
		warnConfigValue(cfg, "proxy.ip_header", "invalid header name, using default %q", defaults.IPHeader)
		cfg.Server.TrustedProxies.IPHeader = defaults.IPHeader
		return
	}
	cfg.Server.TrustedProxies.IPHeader = textproto.CanonicalMIMEHeaderKey(header)
}

func validateSessionAndCompressionConfig(cfg *AppConfig, defaults ServerSettings) {
	// Validate session same_site (must be strict, lax, or none)
	sameSite := strings.ToLower(cfg.Server.Session.SameSite)
	if sameSite != "" && sameSite != "strict" && sameSite != "lax" && sameSite != "none" {
		warnConfigValue(cfg, "session.same_site", "invalid value %q, using default 'strict'", cfg.Server.Session.SameSite)
		cfg.Server.Session.SameSite = "strict"
	}

	// Validate compression level (1-9)
	if cfg.Server.Compression.Level < 0 || cfg.Server.Compression.Level > 9 {
		warnConfigValue(cfg, "compression.level", "invalid value %d, using default 5", cfg.Server.Compression.Level)
		cfg.Server.Compression.Level = 5
	}

}

func validateSEOConfig(cfg *AppConfig, defaults SEOConfig) {
	for _, field := range sanitizeSEOVerification(&cfg.Server.SEO.Verification) {
		warnConfigValue(cfg, field, "invalid value; omitting it from rendered SEO metadata")
	}
	if cfg.Server.SEO.Sitemap.MaxURLs < 1 || cfg.Server.SEO.Sitemap.MaxURLs > 50000 {
		warnConfigValue(cfg, "seo.sitemap.max_urls", "invalid value %d, using default %d", cfg.Server.SEO.Sitemap.MaxURLs, defaults.Sitemap.MaxURLs)
		cfg.Server.SEO.Sitemap.MaxURLs = defaults.Sitemap.MaxURLs
	}
}

func validateAuditLogConfig(cfg *AppConfig) {
	compress := strings.ToLower(strings.TrimSpace(cfg.Server.Logs.Audit.Compress))
	if compress != "" && compress != "true" && compress != "false" {
		warnConfigValue(cfg, "logging.audit_log.compress", "must be true, false, or empty; inheriting logging.compress")
		compress = ""
	}
	cfg.Server.Logs.Audit.Compress = compress
	if cfg.Server.Logs.Audit.Format != "" && cfg.Server.Logs.Audit.Format != "json" {
		warnConfigValue(cfg, "logging.audit_log.format", "must be 'json', using the default 'json' instead of %q", cfg.Server.Logs.Audit.Format)
		cfg.Server.Logs.Audit.Format = "json"
	}
	if !validAuditLogFilename(cfg.Server.Logs.Audit.Filename) {
		warnConfigValue(cfg, "logging.audit_log.file", "invalid value %q, using default audit.log", cfg.Server.Logs.Audit.Filename)
		cfg.Server.Logs.Audit.Filename = "audit.log"
	}
	if group := cfg.Server.Logs.Audit.Group; group != "" && !validAuditLogGroupName(group) {
		warnConfigValue(cfg, "logging.audit_log.group", "invalid value %q, ignoring it", group)
		cfg.Server.Logs.Audit.Group = ""
	}

}

func validateCustomLogTypes(cfg *AppConfig, defaults *AppConfig) {
	logTypes := []struct {
		name     string
		format   *string
		fallback string
	}{
		{name: "debug", format: &cfg.Server.Logs.Debug.Format, fallback: defaults.Server.Logs.Debug.Format},
		{name: "server", format: &cfg.Server.Logs.Server.Format, fallback: defaults.Server.Logs.Server.Format},
		{name: "error", format: &cfg.Server.Logs.Error.Format, fallback: defaults.Server.Logs.Error.Format},
		{name: "audit", format: &cfg.Server.Logs.Audit.Format, fallback: defaults.Server.Logs.Audit.Format},
		{name: "security", format: &cfg.Server.Logs.Security.Format, fallback: defaults.Server.Logs.Security.Format},
		{name: "auth", format: &cfg.Server.Logs.Auth.Format, fallback: defaults.Server.Logs.Auth.Format},
		{name: "app", format: &cfg.Server.Logs.App.Format, fallback: defaults.Server.Logs.App.Format},
	}
	for _, item := range logTypes {
		if !strings.EqualFold(strings.TrimSpace(*item.format), "custom") {
			continue
		}
		*item.format = item.fallback
		if _, warned := invalidCustomLogTypeWarnings.LoadOrStore(item.name, struct{}{}); !warned {
			warnConfigValue(cfg, "logging."+item.name+"_log.format", "custom is supported only for the access log; using the default %q", item.fallback)
		}
	}
}

func validateBackupAndMaintenanceConfig(cfg *AppConfig, defaults ServerSettings) {
	// Validate backup retention settings (warn, don't error - server must start) per AI.md PART 21.
	validateBackupRetention(cfg)
	if cfg.Server.Security.Reports.RetentionDays < 1 {
		warnConfigValue(cfg, "security.reports.retention_days", "invalid value %d, using default %d", cfg.Server.Security.Reports.RetentionDays, defaults.Security.Reports.RetentionDays)
		cfg.Server.Security.Reports.RetentionDays = defaults.Security.Reports.RetentionDays
	}
	validateMaintenanceConfig(&cfg.Server.Maintenance, defaults.Maintenance, cfg)
	validateRestoreConfig(&cfg.Server.Restore, defaults.Restore, cfg)
}

func validateURLDetectionConfig(cfg *AppConfig, defaults URLDetectionConfig) {
	if cfg.Server.URLDetection.MinSamples < 1 || cfg.Server.URLDetection.MinSamples > 1000 {
		warnConfigValue(cfg, "url_detection.min_samples", "invalid value, using default %d", defaults.MinSamples)
		cfg.Server.URLDetection.MinSamples = defaults.MinSamples
	}
	window, err := time.ParseDuration(cfg.Server.URLDetection.SampleWindow)
	if err != nil || window < time.Minute || window > 24*time.Hour {
		warnConfigValue(cfg, "url_detection.sample_window", "invalid value, using default %q", defaults.SampleWindow)
		cfg.Server.URLDetection.SampleWindow = defaults.SampleWindow
	}
}

func validateDebugConfig(cfg *AppConfig, defaults DebugConfig) {
	maxBodyBytes, err := ParseSizeBytes(cfg.Debug.MaxBodyLogSize)
	if err != nil || maxBodyBytes == 0 || maxBodyBytes >= uint64(^uint(0)>>1) {
		warnConfigValue(cfg, "debug.max_body_log_size", "invalid value, using default %q", defaults.MaxBodyLogSize)
		cfg.Debug.MaxBodyLogSize = defaults.MaxBodyLogSize
	}
	if cfg.Debug.BlockProfileRate < 0 {
		warnConfigValue(cfg, "debug.block_profile_rate", "invalid value, using default %d", defaults.BlockProfileRate)
		cfg.Debug.BlockProfileRate = defaults.BlockProfileRate
	}
	if cfg.Debug.MutexProfileFraction < 0 {
		warnConfigValue(cfg, "debug.mutex_profile_fraction", "invalid value, using default %d", defaults.MutexProfileFraction)
		cfg.Debug.MutexProfileFraction = defaults.MutexProfileFraction
	}
}

func warnConfigValue(cfg *AppConfig, key, format string, values ...interface{}) {
	message := fmt.Sprintf(format, values...)
	fmt.Fprint(os.Stderr, formatConfigWarning(cfg, key, message))
}

func errorConfigValueWithSources(configs []*AppConfig, key, format string, values ...interface{}) {
	if len(configs) > 0 && configs[0] != nil && configs[0].suppressConfigErrors {
		return
	}
	message := fmt.Sprintf(format, values...)
	if len(configs) > 0 && configs[0] != nil {
		formatted := formatConfigWarning(configs[0], key, message)
		fmt.Fprint(os.Stderr, "ERROR: ", strings.TrimPrefix(formatted, "Warning: "))
		return
	}
	fmt.Fprintf(os.Stderr, "ERROR: %s: %s\n", key, message)
}

func warnConfigValueWithSources(configs []*AppConfig, key, format string, values ...interface{}) {
	if len(configs) > 0 && configs[0] != nil {
		warnConfigValue(configs[0], key, format, values...)
		return
	}
	fmt.Fprintf(os.Stderr, "Warning: %s: %s\n", key, fmt.Sprintf(format, values...))
}

func applyRuntimeConfigForValidation(cfg *AppConfig, runtime RuntimeConfig) {
	if runtime.Port != "" {
		cfg.Server.Port = runtime.Port
	}
	if runtime.Address != "" {
		cfg.Server.Address = runtime.Address
	}
	if runtime.BaseURL != "" {
		cfg.Server.BaseURL = runtime.BaseURL
	}
	if runtime.Mode != "" {
		cfg.Server.Mode = runtime.Mode
	}
	if runtime.PIDFile != "" {
		cfg.Server.PIDFile = true
	}
	if runtime.DaemonSet {
		cfg.Server.Daemonize = runtime.Daemon
	}
	if color, ok := runtimeOutputSetting(runtime); ok {
		cfg.Output.Color = color
	}
	if emoji, ok := parseRuntimeOutputValue(runtime.OutputEmoji, false); ok {
		cfg.Output.Emoji = emoji
	}
}

func runtimeOutputSetting(runtime RuntimeConfig) (*bool, bool) {
	if runtime.Color != "" {
		if color, ok := parseRuntimeOutputValue(runtime.Color, true); ok {
			return color, true
		}
	}
	return parseRuntimeOutputValue(runtime.OutputColor, true)
}

func parseRuntimeOutputValue(raw string, allowAuto bool) (*bool, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, false
	}
	if allowAuto && strings.EqualFold(raw, "auto") {
		return nil, true
	}
	value, err := ParseBool(raw, false)
	if err != nil {
		return nil, false
	}
	return &value, true
}

func validServerAddress(address string) bool {
	if strings.TrimSpace(address) != address {
		return false
	}
	if strings.HasPrefix(address, "[") && strings.HasSuffix(address, "]") {
		address = strings.TrimSuffix(strings.TrimPrefix(address, "["), "]")
	}
	return net.ParseIP(address) != nil
}

func applyRuntimeConfigSources(cfg *AppConfig, runtime RuntimeConfig) {
	setSource := func(key, flag, environment, selectedSource, value string, set bool) {
		if !set || value == "" {
			return
		}
		source := selectedSource
		if source == "" {
			source = environment
			for _, argument := range runtime.Arguments {
				if argument == flag || strings.HasPrefix(argument, flag+"=") {
					source = flag
					break
				}
			}
		}
		if cfg.configSources == nil {
			cfg.configSources = make(map[string]configSourceLocation)
		}
		cfg.configSources[key] = configSourceLocation{File: source}
	}
	setSource("server.port", "--port", "PORT", runtime.PortSource, runtime.Port, runtime.Port != "")
	setSource("server.address", "--address", "LISTEN", runtime.AddressSource, runtime.Address, runtime.Address != "")
	setSource("server.base_path", "--baseurl", "--baseurl", "", runtime.BaseURL, runtime.BaseURL != "")
	setSource("server.mode", "--mode", "MODE", runtime.ModeSource, runtime.Mode, runtime.Mode != "")
	setSource("server.daemonize", "--daemon", "", "--daemon", strconv.FormatBool(runtime.Daemon), runtime.DaemonSet)
	if _, set := runtimeOutputSetting(runtime); set {
		source, value, flag := "VIDVEIL_OUTPUT_COLOR", runtime.OutputColor, "--color"
		if _, flagSet := parseRuntimeOutputValue(runtime.Color, true); flagSet {
			source, value = flag, runtime.Color
		}
		setSource("output.color", flag, "VIDVEIL_OUTPUT_COLOR", source, value, true)
	}
	if _, set := parseRuntimeOutputValue(runtime.OutputEmoji, false); set {
		setSource("output.emoji", "", "VIDVEIL_OUTPUT_EMOJI", "VIDVEIL_OUTPUT_EMOJI", runtime.OutputEmoji, true)
	}
}

func formatConfigWarning(cfg *AppConfig, key, message string) string {
	location, ok := cfg.configSources[key]
	if ok && location.File != "" && location.Line < 1 {
		return fmt.Sprintf("Warning: %s: %s: %s\n", location.File, key, message)
	}
	if !ok || location.File == "" || location.Line < 1 {
		return fmt.Sprintf("Warning: <configuration>:1: %s: %s\n", key, message)
	}
	return fmt.Sprintf("Warning: %s:%d: %s: %s\n", location.File, location.Line, key, message)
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

func validateMetricsConfig(cfg *MetricsConfig, defaults MetricsConfig, sources ...*AppConfig) {
	if cfg == nil {
		return
	}
	if !validMetricBuckets(cfg.DurationBuckets) {
		warnConfigValueWithSources(sources, "metric.duration_buckets", "invalid value; using defaults")
		cfg.DurationBuckets = append([]float64(nil), defaults.DurationBuckets...)
	}
	if !validMetricBuckets(cfg.SizeBuckets) {
		warnConfigValueWithSources(sources, "metric.size_buckets", "invalid value; using defaults")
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

func validateI18NConfig(cfg *I18NConfig, defaults I18NConfig, sources ...*AppConfig) {
	validateAvailableLanguages(cfg, defaults, sources...)
	defaultLanguage := strings.ToLower(strings.TrimSpace(cfg.DefaultLanguage))
	if _, ok := i18n.LocaleInfoFor(defaultLanguage); !ok {
		warnConfigValueWithSources(sources, "i18n.default_language", "invalid value; using en")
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
		warnConfigValueWithSources(sources, "i18n.default_language", "is not enabled; using en")
		defaultLanguage = defaults.DefaultLanguage
		cfg.AvailableLanguages = append([]string(nil), defaults.AvailableLanguages...)
	}
	cfg.DefaultLanguage = defaultLanguage
}

func validateAvailableLanguages(cfg *I18NConfig, defaults I18NConfig, sources ...*AppConfig) {
	validLanguages := make([]string, 0, len(cfg.AvailableLanguages))
	seen := make(map[string]struct{}, len(cfg.AvailableLanguages))
	for _, language := range cfg.AvailableLanguages {
		language = strings.ToLower(strings.TrimSpace(language))
		if _, ok := i18n.LocaleInfoFor(language); !ok {
			warnConfigValueWithSources(sources, "i18n.available_languages", "invalid entry %q; using defaults", language)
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
			warnConfigValueWithSources(sources, "i18n.available_languages", "must include the six required locales; using defaults")
			cfg.AvailableLanguages = append([]string(nil), defaults.AvailableLanguages...)
			break
		}
	}
}

func validateRemoteLogsConfig(remote *RemoteLogsConfig, defaults RemoteLogsConfig, sources ...*AppConfig) {
	if remote == nil {
		return
	}
	validateRemoteLokiConfig(&remote.Loki, defaults.Loki, sources...)
	validateRemoteSyslogConfig(&remote.Syslog, defaults.Syslog, sources...)
}

func validateRemoteLokiConfig(loki *RemoteLokiConfig, defaults RemoteLokiConfig, sources ...*AppConfig) {
	if !loki.Enabled || !invalidRemoteLokiConfig(loki) {
		return
	}
	warnConfigValueWithSources(sources, "metric.loki", "invalid setting; using disabled defaults")
	*loki = defaults
}

func invalidRemoteLokiConfig(loki *RemoteLokiConfig) bool {
	parsed, err := url.Parse(strings.TrimSpace(loki.PushURL))
	invalid := err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.User != nil || !strings.HasSuffix(parsed.Path, "/loki/api/v1/push") || hasCredentialQuery(parsed)
	interval, intervalErr := time.ParseDuration(loki.FlushInterval)
	invalid = invalid || loki.BatchSize < 1 || loki.BatchSize > 10000 || loki.QueueCapacity < loki.BatchSize || loki.QueueCapacity > 100000 || intervalErr != nil || interval < 100*time.Millisecond || interval > time.Minute
	switch loki.Auth.Type {
	case "", "none":
	case "bearer":
		invalid = invalid || loki.Auth.BearerToken == "" || strings.ContainsAny(loki.Auth.BearerToken, "\r\n")
	case "basic":
		invalid = invalid || loki.Auth.Username == "" || loki.Auth.Password == "" || strings.ContainsAny(loki.Auth.Username+loki.Auth.Password, "\r\n")
	default:
		invalid = true
	}
	for key, value := range loki.Labels {
		if (key != "service" && key != "environment") || len(key) == 0 || len(value) > 128 || strings.ContainsAny(value, "\r\n") {
			invalid = true
		}
	}
	return invalid
}

func validateRemoteSyslogConfig(syslog *RemoteSyslogConfig, defaults RemoteSyslogConfig, sources ...*AppConfig) {
	if !syslog.Enabled || !invalidRemoteSyslogConfig(syslog) {
		return
	}
	warnConfigValueWithSources(sources, "logging.syslog", "invalid setting; using disabled defaults")
	*syslog = defaults
}

func invalidRemoteSyslogConfig(syslog *RemoteSyslogConfig) bool {
	if strings.HasPrefix(syslog.Address, "/") {
		return strings.ContainsAny(syslog.Address, "\r\n") || strings.ContainsRune(syslog.Address, 0) || syslog.Transport == "tls" || (syslog.Transport != "udp" && syslog.Transport != "tcp") || !validRemoteSyslogAppName(syslog.AppName) || !allowedRemoteSyslogFacilities[syslog.Facility]
	}
	host, port, addressErr := net.SplitHostPort(syslog.Address)
	invalid := strings.TrimSpace(syslog.Address) == "" || strings.ContainsAny(syslog.Address, "\r\n") || (addressErr != nil && strings.Contains(syslog.Address, ":") && net.ParseIP(strings.Trim(syslog.Address, "[]")) == nil)
	if addressErr == nil {
		portNumber, portErr := strconv.Atoi(port)
		if host == "" || portErr != nil || portNumber < 1 || portNumber > 65535 {
			invalid = true
		}
	}
	if syslog.Transport != "udp" && syslog.Transport != "tcp" && syslog.Transport != "tls" {
		invalid = true
	}
	if _, ok := allowedRemoteSyslogFacilities[syslog.Facility]; !ok {
		invalid = true
	}
	return invalid || !validRemoteSyslogAppName(syslog.AppName)
}

var allowedRemoteSyslogFacilities = map[string]bool{"kern": true, "user": true, "mail": true, "daemon": true, "auth": true, "syslog": true, "lpr": true, "news": true, "uucp": true, "clock": true, "authpriv": true, "ftp": true, "ntp": true, "audit": true, "alert": true, "clock2": true, "local0": true, "local1": true, "local2": true, "local3": true, "local4": true, "local5": true, "local6": true, "local7": true}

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

func validateDataConfig(cfg *DataConfig, defaults DataConfig, sources ...*AppConfig) {
	cfg.SecurityDir = strings.TrimSpace(cfg.SecurityDir)
	if cfg.SecurityDir == "" {
		cfg.SecurityDir = defaults.SecurityDir
	}
	cfg.CVE.Source = strings.TrimSpace(cfg.CVE.Source)
	parsed, err := url.Parse(cfg.CVE.Source)
	if err != nil || parsed.Scheme != "https" || parsed.Host != "nvd.nist.gov" || parsed.Path != "/feeds/json/cve/2.0" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		warnConfigValueWithSources(sources, "data.nvd.url", "invalid value; using %s", defaults.CVE.Source)
		cfg.CVE.Source = defaults.CVE.Source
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

func validateDatabaseConfig(cfg *DatabaseConfig, defaults DatabaseConfig, sources ...*AppConfig) {
	normalizeDatabaseDriverConfig(cfg, defaults, sources...)
	validateDatabaseURL(cfg, sources...)
	validateDatabaseCache(cfg, defaults, sources...)
	validateDatabaseConnectionSettings(cfg, defaults, sources...)
}

func normalizeDatabaseDriverConfig(cfg *DatabaseConfig, defaults DatabaseConfig, sources ...*AppConfig) {
	if strings.TrimSpace(cfg.URL) == defaults.URL && cfg.URL != "" && !databaseURLHasSource(sources) {
		driver := normalizeDatabaseDriver(cfg.Driver)
		if driver != "" && driver != "sqlite" {
			cfg.URL = ""
		}
	}
	connection := strings.TrimSpace(cfg.URL)
	if connection != "" {
		selected := databaseDriverForURL(connection)
		if selected == "" {
			parsed, err := url.Parse(connection)
			if err == nil && parsed.Scheme == "" && !strings.Contains(connection, "=") {
				selected = "sqlite"
			}
		}
		if selected == "" {
			errorConfigValueWithSources(sources, "db.url", "unsupported connection string; use the URL form or the driver's native form")
			cfg.Driver = "invalid"
		} else {
			if current := normalizeDatabaseDriver(cfg.Driver); current != selected && current != "" {
				warnConfigValueWithSources(sources, "db.url", "connection string selects database driver %s; configured driver is ignored", selected)
			}
			cfg.Driver = selected
		}
	}
	switch normalizeDatabaseDriver(cfg.Driver) {
	case "sqlite", "libsql", "postgres", "mysql", "mssql", "invalid":
		cfg.Driver = normalizeDatabaseDriver(cfg.Driver)
	default:
		warnConfigValueWithSources(sources, "db.driver", "invalid value %q; using %s", cfg.Driver, defaults.Driver)
		cfg.Driver = defaults.Driver
		cfg.URL = defaults.URL
	}
	normalizeLibSQLConnectionURL(cfg)
	if cfg.Driver == "libsql" && strings.TrimSpace(cfg.URL) == "" {
		errorConfigValueWithSources(sources, "db.url", "required for libsql; use the URL form")
		cfg.Driver = "invalid"
	}
}

func validateDatabaseURL(cfg *DatabaseConfig, sources ...*AppConfig) {
	if cfg.Driver == "libsql" {
		if err := validateLibSQLURL(cfg.URL); err != nil {
			errorConfigValueWithSources(sources, "db.url", "invalid value; use the URL form")
			cfg.Driver = "invalid"
		}
	}
}

func validateDatabaseCache(cfg *DatabaseConfig, defaults DatabaseConfig, sources ...*AppConfig) {
	if cfg.Cache.Path == "" {
		cfg.Cache.Path = defaults.Cache.Path
	}
	if strings.TrimSpace(cfg.Cache.Path) == ":memory:" {
		warnConfigValueWithSources(sources, "database cache mirror path", "must name a persistent SQLite file; using %s", defaults.Cache.Path)
		cfg.Cache.Path = defaults.Cache.Path
	}
	if duration, err := time.ParseDuration(cfg.Cache.SyncInterval); err != nil || duration <= 0 || cfg.Cache.SyncInterval == "" {
		if cfg.Cache.SyncInterval != "" {
			warnConfigValueWithSources(sources, "database cache mirror sync interval", "invalid value %q; using %s", cfg.Cache.SyncInterval, defaults.Cache.SyncInterval)
		}
		cfg.Cache.SyncInterval = defaults.Cache.SyncInterval
	}
	if duration, err := time.ParseDuration(cfg.Cache.MaxAge); err != nil || duration <= 0 || cfg.Cache.MaxAge == "" {
		if cfg.Cache.MaxAge != "" {
			warnConfigValueWithSources(sources, "database cache mirror max age", "invalid value %q; using %s", cfg.Cache.MaxAge, defaults.Cache.MaxAge)
		}
		cfg.Cache.MaxAge = defaults.Cache.MaxAge
	}
}

func validateDatabaseConnectionSettings(cfg *DatabaseConfig, defaults DatabaseConfig, sources ...*AppConfig) {
	if cfg.Host == "" {
		cfg.Host = defaults.Host
	}
	if cfg.Name == "" {
		cfg.Name = defaults.Name
	}
	if cfg.Username == "" {
		cfg.Username = defaults.Username
	}
	if cfg.Port != "" {
		port, err := strconv.Atoi(cfg.Port)
		if err != nil || port < 1 || port > 65535 {
			warnConfigValueWithSources(sources, "db.port", "invalid TCP port; using the driver default")
			cfg.Port = ""
		}
	}
	if cfg.TLS.Mode != "" {
		switch strings.ToLower(strings.TrimSpace(cfg.TLS.Mode)) {
		case "disable", "prefer", "require", "verify-ca", "verify-full", "allow":
			cfg.TLS.Mode = strings.ToLower(strings.TrimSpace(cfg.TLS.Mode))
			if cfg.TLS.Mode == "allow" {
				cfg.TLS.Mode = "prefer"
			}
		default:
			warnConfigValueWithSources(sources, "db.tls.mode", "invalid TLS mode; using connection-string defaults")
			cfg.TLS.Mode = ""
		}
	}
}

func databaseURLHasSource(sources []*AppConfig) bool {
	for _, source := range sources {
		if source == nil {
			continue
		}
		for _, key := range []string{"server.database.url", "db.url"} {
			if _, exists := source.configSources[key]; exists {
				return true
			}
		}
	}
	return false
}

func validateLibSQLURL(rawURL string) error {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Host == "" {
		return errors.New("must be a valid database URL with a hostname")
	}
	if strings.EqualFold(parsed.Scheme, "libsql") || strings.EqualFold(parsed.Scheme, "https") {
		return nil
	}
	if !strings.EqualFold(parsed.Scheme, "http") {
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

func validateLLMSConfig(cfg *LLMSConfig, sources ...*AppConfig) {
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
			warnConfigValueWithSources(sources, "web.llms.custom_sections", "invalid item skipped: %s", invalid)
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

func validateWebUINotifications(cfg *WebUINotificationsConfig, defaults WebUINotificationsConfig, sources ...*AppConfig) {
	cfg.Position = strings.ToLower(strings.TrimSpace(cfg.Position))
	switch cfg.Position {
	case "top-right", "top-left", "bottom-right", "bottom-left":
	default:
		warnConfigValueWithSources(sources, "notify.webui.position", "invalid value %q; using %s", cfg.Position, defaults.Position)
		cfg.Position = defaults.Position
	}
	if cfg.Duration < 0 {
		warnConfigValueWithSources(sources, "notify.webui.duration", "invalid value %d; using %d", cfg.Duration, defaults.Duration)
		cfg.Duration = defaults.Duration
	}
	if cfg.WarningDuration < 0 {
		warnConfigValueWithSources(sources, "notify.webui.warning_duration", "invalid value %d; using %d", cfg.WarningDuration, defaults.WarningDuration)
		cfg.WarningDuration = defaults.WarningDuration
	}
}

func validateIPSecurityConfig(cfg *SecurityConfig, sources ...*AppConfig) {
	for i := range cfg.Allowlist {
		cidr, err := normalizeIPCIDR(cfg.Allowlist[i].CIDR)
		if err != nil {
			warnConfigValueWithSources(sources, fmt.Sprintf("security.allowlist[%d].cidr", i), "invalid value; entry skipped")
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
			warnConfigValueWithSources(sources, fmt.Sprintf("security.blocked_ips[%d].cidr", i), "invalid value; entry skipped")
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
			warnConfigValue(cfg, "web.security.keyservers", "invalid host %q, using defaults", host)
			cfg.Web.Security.Keyservers = defaults
			return
		}
	}
}

func validateMaintenanceConfig(cfg *MaintenanceConfig, defaults MaintenanceConfig, sources ...*AppConfig) {
	interval, err := time.ParseDuration(cfg.SelfHealing.RetryInterval)
	if err != nil || interval < time.Second {
		warnConfigValueWithSources(sources, "maintenance.self_healing.retry_interval", "invalid value %q, using default %s", cfg.SelfHealing.RetryInterval, defaults.SelfHealing.RetryInterval)
		cfg.SelfHealing.RetryInterval = defaults.SelfHealing.RetryInterval
	}
	if cfg.Cleanup.DiskThreshold < 1 || cfg.Cleanup.DiskThreshold > 99 {
		warnConfigValueWithSources(sources, "maintenance.cleanup.disk_threshold", "invalid value %d, using default %d", cfg.Cleanup.DiskThreshold, defaults.Cleanup.DiskThreshold)
		cfg.Cleanup.DiskThreshold = defaults.Cleanup.DiskThreshold
	}
	if cfg.Cleanup.LogRetentionDays < 1 {
		warnConfigValueWithSources(sources, "maintenance.cleanup.log_retention_days", "invalid value %d, using default %d", cfg.Cleanup.LogRetentionDays, defaults.Cleanup.LogRetentionDays)
		cfg.Cleanup.LogRetentionDays = defaults.Cleanup.LogRetentionDays
	}
}

func validateUpdateChannel(cfg *UpdateConfig, defaults UpdateConfig, sources ...*AppConfig) {
	if channel, valid := NormalizeUpdateChannel(cfg.Branch); valid {
		cfg.Branch = channel
		return
	}
	warnConfigValueWithSources(sources, "update.branch", "invalid value %q, using default %q", cfg.Branch, defaults.Branch)
	cfg.Branch = defaults.Branch
}

func validateRestoreConfig(cfg *RestoreConfig, defaults RestoreConfig, sources ...*AppConfig) {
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
			warnConfigValueWithSources(sources, "restore."+field.name, "invalid value %q, using default %q", *field.value, field.def)
			*field.value = field.def
		}
	}
	if cfg.MaxFiles < 1 {
		warnConfigValueWithSources(sources, "restore.max_files", "invalid value %d, using default %d", cfg.MaxFiles, defaults.MaxFiles)
		cfg.MaxFiles = defaults.MaxFiles
	}
	if cfg.MaxPathLength < 1 {
		warnConfigValueWithSources(sources, "restore.max_path_length", "invalid value %d, using default %d", cfg.MaxPathLength, defaults.MaxPathLength)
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

func validateBlocklistsConfig(cfg *BlocklistsConfig, defaults BlocklistsConfig, sources ...*AppConfig) {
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
			warnConfigValueWithSources(sources, "security.blocklists.sources", "invalid source %q; source ignored", source.ID)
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
func validateGeoIPConfig(cfg *GeoIPConfig, defaults GeoIPConfig, sources ...*AppConfig) {
	for _, field := range []struct {
		name  string
		value *string
	}{{"unknown_behavior", &cfg.UnknownBehavior}, {"tor_behavior", &cfg.TorBehavior}} {
		if *field.value != "allow" && *field.value != "block" {
			warnConfigValueWithSources(sources, "geoip."+field.name, "invalid value %q, using default %q", *field.value, "allow")
			*field.value = "allow"
		}
	}
	if !validCountryCodes(cfg.DenyCountries) {
		warnConfigValueWithSources(sources, "geoip.deny_countries", "invalid value; using an empty list")
		cfg.DenyCountries = append([]string(nil), defaults.DenyCountries...)
	}
	if !validCountryCodes(cfg.AllowCountries) {
		warnConfigValueWithSources(sources, "geoip.allow_countries", "invalid value; using an empty list")
		cfg.AllowCountries = append([]string(nil), defaults.AllowCountries...)
	}
	if cfg.Presets == nil {
		cfg.Presets = map[string][]string{}
	}
	for name, codes := range cfg.Presets {
		if strings.TrimSpace(name) != name || name == "" || len(name) > 64 || !validCountryCodes(codes) {
			warnConfigValueWithSources(sources, "geoip.presets", "invalid entry %q, using an empty preset map", name)
			cfg.Presets = map[string][]string{}
			break
		}
	}
	if cfg.ContentRestrictions == nil {
		cfg.ContentRestrictions = map[string][]string{}
	}
	if len(cfg.ContentRestrictions) > 0 {
		warnConfigValueWithSources(sources, "geoip.content_restrictions", "this project has no eligible durable public content; using an empty map")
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

func validateCORS(corsCfg *CORSConfig, defaults CORSConfig, sources ...*AppConfig) {
	if corsCfg.MaxAge <= 0 {
		corsCfg.MaxAge = defaults.MaxAge
	}
	for _, origin := range corsCfg.AllowedOrigins {
		if origin == "" || origin == "*" || origin == "fqdn" || origin == "remote" {
			continue
		}
		parsed, err := url.Parse(origin)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || (parsed.Path != "" && parsed.Path != "/") {
			warnConfigValueWithSources(sources, "web.cors", "invalid allowed origins entry %q, using default origins", origin)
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
		warnConfigValue(cfg, "backup.retention.daily", "invalid value %d, using default 1", r.MaxBackups)
		r.MaxBackups = 1
	} else if r.MaxBackups == 0 {
		warnConfigValue(cfg, "backup.retention.daily", "invalid value 0, using default 1")
		r.MaxBackups = 1
	} else if r.MaxBackups > 7 {
		warnConfigValue(cfg, "backup.retention.daily", "value %d exceeds recommended 7 (30 days of daily backups)", r.MaxBackups)
	}

	if r.KeepWeekly < 0 {
		warnConfigValue(cfg, "backup.retention.weekly", "invalid value %d, using default 0", r.KeepWeekly)
		r.KeepWeekly = 0
	} else if r.KeepWeekly > 8 {
		warnConfigValue(cfg, "backup.retention.weekly", "value %d exceeds recommended 8 (2 months of weekly backups)", r.KeepWeekly)
	}

	if r.KeepMonthly < 0 {
		warnConfigValue(cfg, "backup.retention.monthly", "invalid value %d, using default 0", r.KeepMonthly)
		r.KeepMonthly = 0
	} else if r.KeepMonthly > 12 {
		warnConfigValue(cfg, "backup.retention.monthly", "value %d exceeds recommended 12 (2 years of monthly backups)", r.KeepMonthly)
	}

	if r.KeepYearly < 0 {
		warnConfigValue(cfg, "backup.retention.yearly", "invalid value %d, using default 0", r.KeepYearly)
		r.KeepYearly = 0
	} else if r.KeepYearly > 2 {
		warnConfigValue(cfg, "backup.retention.yearly", "value %d exceeds recommended 2 (2 years of yearly backups)", r.KeepYearly)
	}
}

// SaveAppConfig saves configuration to file
func encryptDNSCredential(value, key string) (string, error) {
	if strings.HasPrefix(value, "enc:v1:") {
		return value, nil
	}
	keyBytes, err := hex.DecodeString(key)
	if err != nil || len(keyBytes) != 32 {
		return "", errors.New("security.encryption_key must be 32-byte hex")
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
		return "", errors.New("security.encryption_key must be 32-byte hex")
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
	symlinkTargets := make(map[string]struct{})
	for _, file := range files {
		if resolved, err := filepath.EvalSymlinks(file); err == nil && resolved != file {
			symlinkTargets[resolved] = struct{}{}
		}
	}
	for index, file := range files {
		if err := persistEncryptedCredentialFile(index, file, key, symlinkTargets); err != nil {
			return err
		}
	}
	return nil
}

func persistEncryptedCredentialFile(index int, file, key string, symlinkTargets map[string]struct{}) error {
	if _, readOnlyTarget := symlinkTargets[file]; readOnlyTarget {
		return nil
	}
	writePath, err := encryptedCredentialWritePath(index, file)
	if err != nil || writePath == "" {
		return err
	}
	data, err := os.ReadFile(writePath)
	if err != nil {
		return err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil || len(doc.Content) == 0 {
		return nil
	}
	changed, err := protectConfigCredentials(doc.Content[0], key, file)
	if err != nil || !changed {
		return err
	}
	encoded, err := marshalYAML(&doc)
	if err != nil {
		return err
	}
	return atomicConfigWrite(writePath, encoded)
}

func encryptedCredentialWritePath(index int, file string) (string, error) {
	if index > 0 {
		writePath, err := safeConfigDropinTarget(file)
		if errors.Is(err, errReadOnlyConfigSymlink) {
			return "", nil
		}
		return writePath, err
	}
	if resolved, err := filepath.EvalSymlinks(file); err == nil {
		return resolved, nil
	} else {
		return "", err
	}
}

func protectConfigCredentials(root *yaml.Node, key, file string) (bool, error) {
	server := yamlMapValue(root, "server")
	ssl := yamlMapValue(root, "ssl")
	if ssl == nil {
		ssl = yamlMapValue(server, "ssl")
	}
	credentials := yamlMapValue(yamlMapValue(yamlMapValue(ssl, "letsencrypt"), "dns"), "credentials")
	changed, err := protectDNSCredentials(credentials, key, file)
	if err != nil {
		return false, err
	}
	password := backupPasswordNode(root, server)
	return protectBackupPassword(password, key, file, changed)
}

func protectDNSCredentials(credentials *yaml.Node, key, file string) (bool, error) {
	changed := false
	if credentials == nil || credentials.Kind != yaml.MappingNode {
		return changed, nil
	}
	for i := 1; i < len(credentials.Content); i += 2 {
		if credentials.Content[i-1].Value == "DNSUPDATE_TSIG_FILE" {
			continue
		}
		value := credentials.Content[i]
		if strings.HasPrefix(value.Value, "enc:v1:") {
			continue
		}
		encrypted, err := encryptDNSCredential(value.Value, key)
		if err != nil {
			return false, fmt.Errorf("%s: %w", file, err)
		}
		value.Value, value.Tag, changed = encrypted, "!!str", true
	}
	return changed, nil
}

func backupPasswordNode(root, server *yaml.Node) *yaml.Node {
	backup := yamlMapValue(root, "backup")
	if backup == nil {
		backup = yamlMapValue(server, "backup")
	}
	password := yamlMapValue(yamlMapValue(backup, "encryption"), "password")
	if password == nil {
		password = yamlMapValue(backup, "encryption_password")
	}
	return password
}

func protectBackupPassword(password *yaml.Node, key, file string, changed bool) (bool, error) {
	if password == nil || password.Kind != yaml.ScalarNode {
		return changed, nil
	}
	if password.Value == "********" {
		password.Value, password.Tag = "", "!!str"
		return true, nil
	}
	if password.Value == "" || strings.HasPrefix(password.Value, "enc:v1:") {
		return changed, nil
	}
	encrypted, err := encryptDNSCredential(password.Value, key)
	if err != nil {
		return false, fmt.Errorf("%s: encrypt backup password: %w", file, err)
	}
	password.Value, password.Tag = encrypted, "!!str"
	return true, nil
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
	return "", errReadOnlyConfigSymlink
}

var errReadOnlyConfigSymlink = errors.New("configuration drop-in is a read-only symlink")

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
	sparseLogFiles(&logs)
	sparseLogFormats(&logs)
	sparseLogRetention(&logs)
	sparseLogRotation(&logs)
	return logs
}

func sparseLogFiles(logs *LogsConfig) {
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
}

func sparseLogFormats(logs *LogsConfig) {
	if logs.Access.Custom == logs.Defaults.Custom {
		logs.Access.Custom = ""
	}
}

func sparseLogRetention(logs *LogsConfig) {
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
}

func sparseLogRotation(logs *LogsConfig) {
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
	cfg.Server.SSL.CertDir = filepath.Join(parent, "ssl", "certs")
	return saveConfigChanges(cfg, cfg, path)
}

func SetServerMode(path, mode string) error {
	if mode != "production" && mode != "development" && mode != "debug" {
		return fmt.Errorf("invalid server mode %q", mode)
	}
	return setConfigValue(path, "server.mode", mode)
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
	backupPassword := configToSave.Server.Backup.Encryption.Password
	if backupPassword == "" {
		backupPassword = configToSave.Server.Backup.EncryptionPassword
	}
	if (hasDNSCredentialSecret(configToSave.Server.SSL.LetsEncrypt.DNSCredentials) || backupPassword != "") && configToSave.Server.Security.EncryptionKey == "" {
		configToSave.Server.Security.EncryptionKey = generateToken(32)
		configToSave.Server.Security.EncryptionKeyVersion = 1
		cfg.Server.Security.EncryptionKey = configToSave.Server.Security.EncryptionKey
		cfg.Server.Security.EncryptionKeyVersion = 1
		cfg.GeneratedSecretKeys = append(cfg.GeneratedSecretKeys, "security.encryption_key")
	}
	plainConfig := *cfg
	configToSave.Server.SSL.LetsEncrypt.DNSCredentials = make(map[string]string, len(cfg.Server.SSL.LetsEncrypt.DNSCredentials))
	for name, value := range cfg.Server.SSL.LetsEncrypt.DNSCredentials {
		if name == "DNSUPDATE_TSIG_FILE" {
			configToSave.Server.SSL.LetsEncrypt.DNSCredentials[name] = value
			continue
		}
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
	if configToSave.Server.Backup.Encryption.Password != "" {
		encrypted, encryptErr := encryptDNSCredential(configToSave.Server.Backup.Encryption.Password, cfg.Server.Security.EncryptionKey)
		if encryptErr != nil {
			return fmt.Errorf("encrypt backup password: %w", encryptErr)
		}
		configToSave.Server.Backup.Encryption.Password = encrypted
	}
	configToSave.Server.Logs = sparseLogsConfig(configToSave.Server.Logs)
	return saveConfigChanges(&plainConfig, &configToSave, path)
}

func hasDNSCredentialSecret(credentials map[string]string) bool {
	for name, value := range credentials {
		if name != "DNSUPDATE_TSIG_FILE" && strings.TrimSpace(value) != "" {
			return true
		}
	}
	return false
}

func saveInitialServerConfig(cfg *AppConfig, path string) error {
	return SaveAppConfig(cfg, path)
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
	if strings.ContainsAny(host, " \t\r\n:/\\?#@") {
		return false
	}
	lower := strings.ToLower(host)
	if !isValidHostName(lower, devMode) {
		return false
	}
	if isOverlayNetworkHost(lower) {
		return true
	}
	if isProjectDevelopmentHost(lower, projectName) {
		return devMode
	}
	return isPublicSuffixHost(lower, devMode)
}

func isValidHostName(host string, devMode bool) bool {
	if host == "" || net.ParseIP(host) != nil {
		return false
	}
	if host == "localhost" {
		return devMode
	}
	return strings.Contains(host, ".")
}

func isOverlayNetworkHost(host string) bool {
	return strings.HasSuffix(host, ".onion") || strings.HasSuffix(host, ".i2p") || strings.HasSuffix(host, ".exit")
}

func isProjectDevelopmentHost(host, projectName string) bool {
	return projectName != "" && strings.HasSuffix(host, "."+strings.ToLower(projectName))
}

func isPublicSuffixHost(host string, devMode bool) bool {
	suffix, icann := publicsuffix.PublicSuffix(host)

	// Dev-only TLDs are valid in dev mode only
	if devOnlyTLDs[suffix] {
		return devMode
	}

	// In production, require a valid ICANN TLD
	if !devMode && !icann {
		return false
	}

	// Require at least eTLD+1 (e.g. "domain.co.uk", not bare "co.uk")
	etldPlusOne, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil {
		return false
	}
	return len(etldPlusOne) > 0
}

// IsValidSSLHost validates host for SSL/Let's Encrypt per AI.md
// SSL always requires production-valid host (devMode=false)
func IsValidSSLHost(host string) bool {
	if host == "" || host != strings.TrimSpace(host) || strings.ContainsAny(host, ":/?#@\\") {
		return false
	}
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
	runtime         RuntimeConfig
	callbacks       []ReloadCallback
	stopChan        chan struct{}
	lastFingerprint [32]byte
}

// NewWatcher creates a new config watcher
func NewWatcher(configPath string, appConfig *AppConfig) *ConfigWatcher {
	return &ConfigWatcher{
		configPath:      configPath,
		appConfig:       appConfig,
		runtime:         appConfig.Runtime,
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
				_ = w.reload()
			}
		}
	}
}

// reload reloads the configuration and notifies callbacks
func (w *ConfigWatcher) reload() error {
	data, dropins, overrides, err := loadMergedConfigFilesForReload(w.configPath, true, w.runtime)
	if err != nil {
		return rejectConfigReload(err)
	}
	newCfg, err := w.reloadConfigCandidate(data, dropins, overrides)
	if err != nil {
		return rejectConfigReload(err)
	}

	// Keep restart-required values at their active settings until the process
	// restarts. Other settings in the new configuration apply immediately.
	restartReasons := preserveRestartRequiredSettings(w.appConfig, newCfg)
	pendingRestart := len(restartReasons) > 0

	*w.appConfig = *newCfg
	w.appConfig.PendingRestart = pendingRestart
	w.appConfig.RestartReasons = restartReasons

	w.finishReload(restartReasons, pendingRestart)
	return nil
}

func (w *ConfigWatcher) reloadConfigCandidate(data []byte, dropins, overrides []string) (*AppConfig, error) {
	// Start from defaults and overlay the file; unknown keys are
	// ignored rather than fatal (AI.md PART 5 never declares them errors).
	newCfg := DefaultAppConfig()
	if err := UnmarshalConfigYAML(data, newCfg); err != nil {
		return nil, fmt.Errorf("parse configuration for reload: %w", err)
	}
	var err error
	newCfg.configSources, err = loadConfigSourceLocations(w.configPath, dropins, true)
	if err != nil {
		log.Printf("config: could not resolve validation warning locations: %v", err)
		newCfg.configSources = nil
	}
	newCfg.Runtime = w.runtime
	applyRuntimeConfigForValidation(newCfg, w.runtime)
	applyRuntimeConfigSources(newCfg, w.runtime)
	validateConfig(newCfg)
	if err := resolveReloadDatabasePath(newCfg, w.appConfig.Runtime.DataDir); err != nil {
		return nil, fmt.Errorf("invalid db.url: %w", err)
	}
	logConfigSources(dropins, overrides, newCfg.Server.Mode == "debug")
	return newCfg, nil
}

func rejectConfigReload(err error) error {
	log.Printf("ERROR config.reload_rejected: %v", err)
	return err
}

func (w *ConfigWatcher) finishReload(restartReasons []string, pendingRestart bool) {
	if pendingRestart {
		fmt.Printf("%s  Configuration change requires restart (%s)\n", reloadIndicator("⚠️", "WARN"), strings.Join(restartReasons, ", "))
	}
	fmt.Printf("%s Configuration reloaded\n", reloadIndicator("🔄", "[OK]"))
	for _, callback := range w.callbacks {
		callback(w.appConfig)
	}
}

func reloadIndicator(emoji, fallback string) string {
	return terminal.Emoji(emoji, fallback)
}

func resolveReloadDatabasePath(cfg *AppConfig, dataDir string) error {
	databaseDriver := strings.ToLower(strings.TrimSpace(cfg.Server.Database.Driver))
	if databaseDriver != "" && databaseDriver != "sqlite" && databaseDriver != "sqlite2" && databaseDriver != "sqlite3" {
		return nil
	}
	return resolveSQLiteDatabaseURL(cfg, dataDir)
}

func preserveRestartRequiredSettings(current, next *AppConfig) []string {
	var reasons []string
	reasons = preserveServerRestartSettings(current, next, reasons)
	reasons = preserveDirectoryConfigSettings(current, next, reasons)
	return preserveRuntimeDirectorySettings(current, next, reasons)
}

func preserveServerRestartSettings(current, next *AppConfig, reasons []string) []string {
	reasons = preserveServerIdentitySettings(current, next, reasons)
	reasons = preserveServerSSLSettings(current, next, reasons)
	reasons = preserveServerStorageSettings(current, next, reasons)
	reasons = preserveServerServiceSettings(current, next, reasons)
	return preserveServerAuditSettings(current, next, reasons)
}

func preserveServerIdentitySettings(current, next *AppConfig, reasons []string) []string {
	if next.Server.Mode != current.Server.Mode {
		next.Server.Mode = current.Server.Mode
		reasons = append(reasons, "server.mode")
	}
	if next.Server.Port != current.Server.Port {
		next.Server.Port = current.Server.Port
		reasons = append(reasons, "server.port")
	}
	if next.Server.Address != current.Server.Address {
		next.Server.Address = current.Server.Address
		reasons = append(reasons, "server.address")
	}
	return reasons
}

func preserveServerSSLSettings(current, next *AppConfig, reasons []string) []string {
	if next.Server.SSL.Enabled != current.Server.SSL.Enabled {
		next.Server.SSL.Enabled = current.Server.SSL.Enabled
		reasons = append(reasons, "ssl.enabled")
	}
	if next.Server.SSL.Cert != current.Server.SSL.Cert {
		next.Server.SSL.Cert = current.Server.SSL.Cert
		reasons = append(reasons, "ssl.cert")
	}
	if next.Server.SSL.Key != current.Server.SSL.Key {
		next.Server.SSL.Key = current.Server.SSL.Key
		reasons = append(reasons, "ssl.key")
	}
	if next.Server.SSL.MinVersion != current.Server.SSL.MinVersion {
		next.Server.SSL.MinVersion = current.Server.SSL.MinVersion
		reasons = append(reasons, "ssl.min_version")
	}
	return reasons
}

func preserveServerStorageSettings(current, next *AppConfig, reasons []string) []string {
	if next.Server.Database != current.Server.Database {
		next.Server.Database = current.Server.Database
		reasons = append(reasons, "db")
	}
	return reasons
}

func preserveServerServiceSettings(current, next *AppConfig, reasons []string) []string {
	if next.Server.Daemonize != current.Server.Daemonize {
		next.Server.Daemonize = current.Server.Daemonize
		reasons = append(reasons, "server.daemonize")
	}
	if next.Server.PIDFile != current.Server.PIDFile {
		next.Server.PIDFile = current.Server.PIDFile
		reasons = append(reasons, "server.pid")
	}
	return reasons
}

func preserveServerAuditSettings(current, next *AppConfig, reasons []string) []string {
	if next.Server.Logs.Audit.Group != current.Server.Logs.Audit.Group {
		next.Server.Logs.Audit.Group = current.Server.Logs.Audit.Group
		reasons = append(reasons, "logging.audit_log.group")
	}
	if next.Server.Logs.Audit.Filename != current.Server.Logs.Audit.Filename {
		next.Server.Logs.Audit.Filename = current.Server.Logs.Audit.Filename
		reasons = append(reasons, "logging.audit_log.file")
	}
	return reasons
}

func preserveDirectoryConfigSettings(current, next *AppConfig, reasons []string) []string {
	if next.Config.Dir != current.Config.Dir {
		next.Config.Dir = current.Config.Dir
		reasons = append(reasons, "config.dir")
	}
	if next.Data.Dir != current.Data.Dir {
		next.Data.Dir = current.Data.Dir
		reasons = append(reasons, "data.dir")
	}
	if next.Server.Cache.Dir != current.Server.Cache.Dir {
		next.Server.Cache.Dir = current.Server.Cache.Dir
		reasons = append(reasons, "cache.dir")
	}
	if next.Server.Logs.Dir != current.Server.Logs.Dir {
		next.Server.Logs.Dir = current.Server.Logs.Dir
		reasons = append(reasons, "logging.dir")
	}
	if next.Server.Backup.Dir != current.Server.Backup.Dir {
		next.Server.Backup.Dir = current.Server.Backup.Dir
		reasons = append(reasons, "backup.dir")
	}
	return reasons
}

func preserveRuntimeDirectorySettings(current, next *AppConfig, reasons []string) []string {
	for _, setting := range []struct {
		key string
		old *string
		new *string
	}{{"config.dir", &current.Runtime.ConfigDir, &next.Runtime.ConfigDir}, {"data.dir", &current.Runtime.DataDir, &next.Runtime.DataDir}, {"cache.dir", &current.Runtime.CacheDir, &next.Runtime.CacheDir}, {"logging.dir", &current.Runtime.LogDir, &next.Runtime.LogDir}, {"backup.dir", &current.Runtime.BackupDir, &next.Runtime.BackupDir}} {
		if *setting.new == *setting.old {
			continue
		}
		*setting.new = *setting.old
		found := false
		for _, reason := range reasons {
			if reason == setting.key {
				found = true
				break
			}
		}
		if !found {
			reasons = append(reasons, setting.key)
		}
	}
	paths.SetRuntimeDirectoryDefaults(current.Runtime.DataDir, current.Runtime.CacheDir, current.Runtime.LogDir, current.Runtime.BackupDir)
	return reasons
}

func configFilesFingerprint(configPath string) [32]byte {
	var content bytes.Buffer
	appendConfigFileFingerprint(&content, configPath)
	appendAssetFingerprint(&content, filepath.Join(filepath.Dir(configPath), "assets"))
	return sha256.Sum256(content.Bytes())
}

func appendConfigFileFingerprint(content *bytes.Buffer, configPath string) {
	paths := []string{configPath, filepath.Join(filepath.Dir(configPath), "secrets.yml")}
	dropDir, dropErr := configDropinDir(filepath.Dir(configPath))
	if dropErr != nil {
		dropDir = filepath.Join(filepath.Dir(configPath), "server.d")
	}
	if info, statErr := os.Lstat(dropDir); statErr == nil {
		fmt.Fprintf(content, "dir:%s:%o:%d\x00", dropDir, info.Mode(), info.ModTime().UnixNano())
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
			fmt.Fprintf(content, "%s:%o:%d\x00", path, info.Mode(), info.ModTime().UnixNano())
			if info.Mode()&os.ModeSymlink != 0 {
				if targetInfo, targetErr := os.Stat(path); targetErr == nil {
					fmt.Fprintf(content, "target:%o:%d\x00", targetInfo.Mode(), targetInfo.ModTime().UnixNano())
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
}

func appendAssetFingerprint(content *bytes.Buffer, assetsDir string) {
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
		fmt.Fprintf(content, "%s:%o:%d:%d", relativePath, info.Mode(), info.ModTime().UnixNano(), info.Size())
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
	return w.reload()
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

// HasHTTPSListener reports whether the effective startup configuration serves
// HTTPS. A supplied listener and test mode bypass the configured port binding.
func HasHTTPSListener(cfg *AppConfig) bool {
	if cfg == nil || cfg.Runtime.TestMode || cfg.Runtime.Listener != nil {
		return false
	}
	_, httpsPort := ParsePorts(cfg.Server.Port, cfg.Server.SSL.Enabled)
	return httpsPort != ""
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

func validateSEOOptions(cfg *SEOConfig, defaults SEOConfig, sources ...*AppConfig) {
	if cfg == nil {
		return
	}
	if len(cfg.TitleSeparator) > 8 {
		warnConfigValueWithSources(sources, "seo.title_separator", "invalid value, using default")
		cfg.TitleSeparator = defaults.TitleSeparator
	}
	if cfg.Canonical != "" {
		parsed, err := url.Parse(cfg.Canonical)
		if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
			warnConfigValueWithSources(sources, "seo.canonical", "invalid value, using request origin")
			cfg.Canonical = defaults.Canonical
		}
	}
	if len(cfg.MetaTags) > 20 {
		warnConfigValueWithSources(sources, "seo.meta_tags", "invalid value, using default")
		cfg.MetaTags = defaults.MetaTags
	} else {
		for name := range cfg.MetaTags {
			if !seoMetaNamePattern.MatchString(name) || isReservedSEOMetaName(name) {
				warnConfigValueWithSources(sources, "seo.meta_tags", "invalid key, ignoring custom tags")
				cfg.MetaTags = defaults.MetaTags
				break
			}
		}
	}
	if cfg.OpenGraph.Type == "" || !seoOpenGraphTypePattern.MatchString(cfg.OpenGraph.Type) {
		warnConfigValueWithSources(sources, "seo.opengraph.type", "invalid value, using default")
		cfg.OpenGraph.Type = defaults.OpenGraph.Type
	}
	if cfg.Twitter.Card != "summary" && cfg.Twitter.Card != "summary_large_image" {
		warnConfigValueWithSources(sources, "seo.twitter.card", "invalid value, using default")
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
