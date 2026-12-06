// SPDX-License-Identifier: MIT
package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"embed"
	"encoding/base64"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/rs/cors"

	"github.com/apimgr/vidveil/src/common/apiroute"
	"github.com/apimgr/vidveil/src/common/authpad"
	"github.com/apimgr/vidveil/src/common/dbstore"
	"github.com/apimgr/vidveil/src/common/httputil"
	"github.com/apimgr/vidveil/src/common/i18n"
	"github.com/apimgr/vidveil/src/common/netutil"
	"github.com/apimgr/vidveil/src/common/outsan"
	sharedtheme "github.com/apimgr/vidveil/src/common/theme"
	"github.com/apimgr/vidveil/src/common/version"
	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/graphql"
	"github.com/apimgr/vidveil/src/mode"
	"github.com/apimgr/vidveil/src/notify"
	paths "github.com/apimgr/vidveil/src/paths"
	"github.com/apimgr/vidveil/src/server/handler"
	mcpserver "github.com/apimgr/vidveil/src/server/mcp"
	"github.com/apimgr/vidveil/src/server/service/alertcheck"
	"github.com/apimgr/vidveil/src/server/service/apitoken"
	"github.com/apimgr/vidveil/src/server/service/branding"
	"github.com/apimgr/vidveil/src/server/service/cache"
	"github.com/apimgr/vidveil/src/server/service/database"
	"github.com/apimgr/vidveil/src/server/service/email"
	"github.com/apimgr/vidveil/src/server/service/engine"
	"github.com/apimgr/vidveil/src/server/service/health"
	"github.com/apimgr/vidveil/src/server/service/ipblock"
	"github.com/apimgr/vidveil/src/server/service/logging"
	"github.com/apimgr/vidveil/src/server/service/maintenance"
	svcmetrics "github.com/apimgr/vidveil/src/server/service/metric"
	"github.com/apimgr/vidveil/src/server/service/pgp"
	"github.com/apimgr/vidveil/src/server/service/ratelimit"
	"github.com/apimgr/vidveil/src/server/service/scheduler"
	"github.com/apimgr/vidveil/src/server/service/secreport"
	"github.com/apimgr/vidveil/src/server/service/secret"
	"github.com/apimgr/vidveil/src/server/service/ssl"
	"github.com/apimgr/vidveil/src/server/service/urlvar"
	"github.com/apimgr/vidveil/src/swagger"
)

//go:embed static template
var embeddedFS embed.FS

// GetTemplatesFS returns the embedded templates filesystem
func GetTemplatesFS() embed.FS {
	return embeddedFS
}

// GeoIPBlocker is a minimal interface for country-based IP blocking per AI.md PART 19
type GeoIPBlocker interface {
	IsBlocked(ipStr string) bool
}

type GeoIPRequestBlocker interface {
	IsBlockedForRequest(ipStr string, isTor bool) bool
}

// IPBlocklistChecker is a minimal interface for IP/domain blocklist checks per AI.md PART 11
type IPBlocklistChecker interface {
	IsBlocked(ipOrDomain string) bool
}

type RequestDomainBlocklistChecker interface {
	IsRequestBlocked(*http.Request) bool
}

// TLSProvider supplies the TLS config and ACME HTTP handler for HTTPS serving
// per AI.md PART 15. Implemented by the ssl.SSLManager. Kept as a local interface
// so the server package does not import the ssl package directly.
type TLSProvider interface {
	GetTLSConfig() *tls.Config
	GetHTTPHandler() http.Handler
}

// Server represents the HTTP server
type Server struct {
	appConfig          *config.AppConfig
	configDir          string
	dataDir            string
	engineMgr          *engine.EngineManager
	migrationMgr       MigrationManager
	scheduler          *scheduler.Scheduler
	logger             *logging.AppLogger
	router             *chi.Mux
	apiRoutes          *apiroute.Registry
	srv                *http.Server
	windowLimiter      *ratelimit.WindowLimiter
	tokenActionLimiter *ratelimit.RateLimiter
	searchHandler      *handler.SearchHandler
	submitOnce         *SubmitOnceStore
	metrics            *handler.ServerMetrics
	serverHandler      *handler.ServerHandler
	emailService       *email.EmailService
	activeRequests     atomic.Int64
	maxActiveRequests  atomic.Int64
	notifyDispatcher   *notify.Dispatcher
	brandingImages     *branding.ImageCache
	brandingCtx        context.Context
	brandingCancel     context.CancelFunc
	brandingRefreshWG  sync.WaitGroup
	databaseMonitor    alertcheck.DatabaseMonitor
	diskMonitor        alertcheck.DiskMonitor
	serversMu          sync.Mutex
	servers            []*http.Server
	// stored for Onion-Location middleware
	torSvc handler.TorStatusChecker
	// internal loopback-only Tor control channel per AI.md PART 31
	torControl TorControl
	// geoip for country blocking middleware per AI.md PART 19
	geoIPBlocker GeoIPBlocker
	geoIPCache   geoIPCacheMetadataProvider
	// blocklist for IP/domain blocklist middleware per AI.md PART 11
	ipBlocklist    IPBlocklistChecker
	blocklistCache blocklistCacheSummaryProvider
	ipBlocks       *ipblock.Service
	floodMu        sync.Mutex
	floodRequests  map[string][]floodRequestRecord
	floodTriggered map[string]time.Time
	// tlsProvider supplies TLS config + ACME handler for HTTPS serving per AI.md PART 15
	tlsProvider         TLSProvider
	operatorTokenHashMu sync.RWMutex
	operatorTokenHash   [sha256.Size]byte
	operatorTokenSet    bool
	tokenManager        *apitoken.Manager
	secretsMgr          *secret.Manager
}

type i2pBackendRequestKey struct{}

func isI2PBackendRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	active, _ := r.Context().Value(i2pBackendRequestKey{}).(bool)
	return active
}

type geoIPCacheMetadataProvider interface {
	GetDatabaseInfo() (map[string]any, error)
}

type blocklistCacheSummaryProvider interface {
	GetCacheSummary() map[string]any
}

type floodRequestRecord struct {
	at    time.Time
	class string
}

// MigrationManager interface for database migrations
type MigrationManager interface {
	GetMigrationStatus() ([]map[string]interface{}, error)
	RunMigrations() error
	RollbackMigration() error
	GetAppDatabase() *database.AppDatabase
}

func permissionsPolicyHeader() string {
	locked := map[string]bool{
		"accelerometer": false,
		"camera":        false, "display-capture": false, "geolocation": false,
		"gyroscope": false, "hid": false, "idle-detection": false,
		"magnetometer": false, "microphone": false, "midi": false,
		"screen-wake-lock": false, "serial": false, "usb": false,
		"xr-spatial-tracking": false,
	}
	features := make(map[string]string, len(locked)+11)
	for feature, used := range locked {
		value := "()"
		if used {
			value = "(self)"
		}
		features[feature] = value
	}
	for _, feature := range []string{"attribution-reporting", "browsing-topics"} {
		features[feature] = "()"
	}
	for _, feature := range []string{"autoplay", "encrypted-media", "fullscreen", "payment", "picture-in-picture", "publickey-credentials-get", "storage-access"} {
		features[feature] = "(self)"
	}
	names := make([]string, 0, len(features))
	for feature := range features {
		names = append(names, feature)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, feature := range names {
		parts = append(parts, feature+"="+features[feature])
	}
	return strings.Join(parts, ", ")
}

// NewServer creates a new server instance
func NewServer(appConfig *config.AppConfig, configDir, dataDir string, engineMgr *engine.EngineManager, migrationMgr MigrationManager, sched *scheduler.Scheduler, logger *logging.AppLogger) *Server {
	if len(appConfig.Server.I18N.AvailableLanguages) > 0 {
		i18n.GlobalTranslator().SetAvailableLocales(appConfig.Server.I18N.AvailableLanguages)
	}
	// Set templates filesystem for handlers
	handler.SetTemplatesFS(embeddedFS)

	s := &Server{
		appConfig:          appConfig,
		configDir:          configDir,
		dataDir:            dataDir,
		engineMgr:          engineMgr,
		migrationMgr:       migrationMgr,
		scheduler:          sched,
		logger:             logger,
		router:             chi.NewRouter(),
		floodRequests:      make(map[string][]floodRequestRecord),
		floodTriggered:     make(map[string]time.Time),
		metrics:            handler.NewMetrics(appConfig, engineMgr),
		tokenActionLimiter: ratelimit.NewRateLimiter(true, 10, 15*60),
		submitOnce:         NewSubmitOnceStore(appConfig.Server.Session.CookieName),
	}
	s.maxActiveRequests.Store(int64(config.EffectiveMaxActiveRequests(appConfig.Server.Limits.MaxActiveRequests)))
	if migrationMgr != nil && migrationMgr.GetAppDatabase() != nil {
		s.secretsMgr = secret.NewManager(migrationMgr.GetAppDatabase())
	}
	var counterDB *database.AppDatabase
	if migrationMgr != nil {
		counterDB = migrationMgr.GetAppDatabase()
	}
	s.windowLimiter = ratelimit.NewWindowLimiter(counterDB, appConfig.Server.RateLimit, appConfig.Server.Cache, func(r *http.Request) (string, string) {
		clientIP := urlvar.ResolveClientIP(r)
		identity := clientIP
		if isI2PBackendRequest(r) {
			identity = "i2p:global"
			clientIP = identity
		} else if urlvar.IsTorRequest(r) {
			identity = "tor:" + urlvar.TorClientLabel(r)
			clientIP = identity
		}
		if token, ok := bearerToken(strings.TrimSpace(r.Header.Get("Authorization"))); ok {
			if s.matchesOperatorToken(token) {
				identity = "token:" + token
			} else if s.tokenManager != nil {
				if _, err := s.tokenManager.ValidateOnly(r.Context(), token); err == nil {
					identity = "token:" + token
				}
			}
		}
		if isI2PBackendRequest(r) {
			identity = "i2p:global"
			clientIP = identity
		}
		return identity, clientIP
	})
	s.windowLimiter.SetReportLimits(appConfig.Web.Reports.RateLimitPerMinute, appConfig.Web.Reports.RateLimitPerIPBurst)
	s.windowLimiter.SetLogger(logger)
	s.tokenActionLimiter.SetAllowFunc(func(identity string) bool { return s.windowLimiter.AllowStrict(identity) })
	s.brandingImages = branding.NewImageCache(config.GetAppPaths(configDir, dataDir).Data, branding.ImageSources{
		Logo:    appConfig.Server.Branding.Logo,
		Favicon: appConfig.Server.Branding.Favicon,
		OGImage: appConfig.Server.SEO.OGImage,
	})
	if defaultOG, err := embeddedFS.ReadFile("static/icons/icon-512.png"); err != nil {
		log.Printf("branding default OpenGraph image could not be read")
	} else if err := s.brandingImages.SeedDefaultOG(defaultOG); err != nil {
		log.Printf("branding default OpenGraph image could not be cached")
	}
	brandingCtx, brandingCancel := context.WithCancel(context.Background())
	s.brandingCtx = brandingCtx
	s.brandingCancel = brandingCancel
	s.brandingRefreshWG.Add(1)
	go func() {
		defer s.brandingRefreshWG.Done()
		if err := s.RefreshBrandingImages(brandingCtx); err != nil && brandingCtx.Err() == nil {
			log.Printf("initial branding image refresh failed")
		}
	}()
	if sched != nil {
		databaseSchedule := appConfig.Server.Schedule.Tasks["database_check"].Schedule
		if databaseSchedule == "" {
			databaseSchedule = "@every 1m"
		}
		if err := sched.RegisterTask("database_check", "Database Connection Check", "Probe the database and notify after consecutive failures", databaseSchedule, func(ctx context.Context) error {
			return s.runDatabaseCheck(ctx)
		}); err != nil {
			if s.logger != nil {
				s.logger.Error("database check task registration failed", map[string]interface{}{"error": err.Error()})
			}
		} else if !appConfig.Server.Notifications.DatabaseError.Enabled {
			if err := sched.DisableTask("database_check"); err != nil {
				if s.logger != nil {
					s.logger.Error("database check task disable failed", map[string]interface{}{"error": err.Error()})
				}
			}
		}
		diskSchedule := appConfig.Server.Schedule.Tasks["disk_check"].Schedule
		if diskSchedule == "" {
			diskSchedule = "@every 5m"
		}
		if err := sched.RegisterTask("disk_check", "Disk Space Check", "Check data, log, and backup filesystem usage", diskSchedule, func(ctx context.Context) error {
			return s.runDiskCheck(ctx)
		}); err != nil {
			if s.logger != nil {
				s.logger.Error("disk check task registration failed", map[string]interface{}{"error": err.Error()})
			}
		} else if !appConfig.Server.Notifications.DiskLow.Enabled {
			if err := sched.DisableTask("disk_check"); err != nil {
				if s.logger != nil {
					s.logger.Error("disk check task disable failed", map[string]interface{}{"error": err.Error()})
				}
			}
		}
		interval := parseDuration(appConfig.Server.Branding.RefreshInterval, 24*time.Hour)
		if interval <= 0 {
			interval = 24 * time.Hour
		}
		if err := sched.RegisterTask("branding_refresh", "Branding Image Refresh", "Refresh and resize configured branding images", "@every "+interval.String(), func(ctx context.Context) error {
			return s.RefreshBrandingImages(ctx)
		}); err != nil {
			log.Printf("branding image refresh task registration failed: %v", err)
		}
		if err := sched.RegisterTask("owner_idle_purge", "Idle Owner Purge", "Remove owner tokens for owners with no favorites after the configured idle period", "@daily", func(ctx context.Context) error {
			idleDays := appConfig.Server.Tokens.IdlePurgeDays
			if idleDays <= 0 || s.migrationMgr == nil {
				return nil
			}
			manager, err := apitoken.NewManager(s.migrationMgr.GetAppDatabase(), appConfig.Server.Security.EncryptionKey)
			if err != nil {
				return err
			}
			purged, err := manager.PurgeIdleOwners(ctx, idleDays)
			if err == nil && purged > 0 {
				log.Printf("purged %d idle owner identities", purged)
			}
			return err
		}); err != nil {
			log.Printf("idle owner purge task registration failed: %v", err)
		}
		if err := sched.RegisterTask("security_cleanup", "Security Report Cleanup", "Delete expired reports and old audit mirror rows", "30 3 * * *", func(ctx context.Context) error {
			if _, err := pgp.CleanupRetiredPrivateKey(configDir, time.Now().UTC()); err != nil {
				return err
			}
			if s.migrationMgr == nil || s.migrationMgr.GetAppDatabase() == nil {
				return nil
			}
			if _, err := secret.RetirePreviousEncryptionKey(ctx, s.migrationMgr.GetAppDatabase(), time.Now().UTC()); err != nil {
				return err
			}
			deleted, err := secreport.CleanupClosedReports(ctx, s.migrationMgr.GetAppDatabase(), appConfig.Server.Security.Reports.RetentionDays, time.Now().UTC())
			if err == nil && deleted > 0 {
				log.Printf("deleted %d expired security reports", deleted)
			}
			if err != nil {
				return err
			}
			db := s.migrationMgr.GetAppDatabase()
			removed, err := cleanupAuditMirrorRows(ctx, db, time.Now())
			if err != nil {
				return err
			}
			if removed > 0 {
				log.Printf("deleted %d old audit log mirror rows", removed)
			}
			return nil
		}); err != nil {
			log.Printf("security report cleanup task registration failed: %v", err)
		}
		if s.secretsMgr != nil {
			if err := sched.RegisterTask("csrf_secret_rotation", "CSRF Secret Rotation", "Rotate the CSRF token HMAC secret every 180 days", "@daily", func(ctx context.Context) error {
				rotated, err := s.secretsMgr.RotateIfDue(ctx, secret.CSRFTokenSecret, 180*24*time.Hour)
				if err == nil && rotated {
					log.Printf("CSRF token secret rotated after reaching its 180-day age")
				}
				return err
			}); err != nil {
				log.Printf("CSRF secret rotation task registration failed: %v", err)
			}
		}
	}
	s.RefreshOperatorTokenHash()

	// Wire app config into the URL resolver for trusted proxy gate and Tor detection
	// per AI.md PART 12. Must be called before setupMiddleware uses the resolver.
	urlvar.GlobalResolver().SetAppConfig(appConfig)

	s.setupMiddleware()
	s.setupRoutes()

	return s
}

// RefreshBrandingImages reloads configured sources and refreshes the local
// cache. It is used at startup, by the scheduler, and after config hot-reload.
func (s *Server) RefreshBrandingImages(ctx context.Context) error {
	if s.brandingImages == nil || s.appConfig == nil {
		return nil
	}
	s.brandingImages.SetSources(branding.ImageSources{
		Logo:    s.appConfig.Server.Branding.Logo,
		Favicon: s.appConfig.Server.Branding.Favicon,
		OGImage: s.appConfig.Server.SEO.OGImage,
	})
	return s.brandingImages.Refresh(ctx)
}

func (s *Server) runDatabaseCheck(ctx context.Context) error {
	if !s.appConfig.Server.Notifications.DatabaseError.Enabled {
		return nil
	}
	var probeErr error
	if s.migrationMgr == nil || s.migrationMgr.GetAppDatabase() == nil {
		probeErr = fmt.Errorf("database handle is unavailable")
	} else {
		probeErr = s.migrationMgr.GetAppDatabase().Read(ctx, func(readCtx context.Context, readDB dbstore.Reader) error {
			return alertcheck.ProbeDatabase(readCtx, readDB)
		})
	}
	settings := s.appConfig.Server.Notifications.DatabaseError
	failureThreshold := settings.Failures
	if failureThreshold < 1 {
		failureThreshold = 3
	}
	repeat := parseDuration(settings.Repeat, 24*time.Hour)
	event := s.databaseMonitor.Observe(probeErr, time.Now(), failureThreshold, repeat)
	if event.Recovered {
		if s.logger != nil {
			s.logger.Info("Database connection recovered", map[string]interface{}{"event": "database_recovered"})
		}
		return nil
	}
	if !event.Alert {
		return nil
	}
	safeError := safeNotificationError(event.Error)
	fields := map[string]interface{}{"since": event.Since.UTC().Format(time.RFC3339), "error": safeError}
	if s.logger != nil {
		s.logger.Warn("Database connection problem", fields)
	}
	to := s.appConfig.Server.Contact.Admin.Email
	if s.emailService != nil && s.emailService.TransportAvailable() && to != "" {
		if err := s.emailService.Send("database_error", to, map[string]string{
			"since": event.Since.UTC().Format(time.RFC3339),
			"error": safeError,
		}); err != nil && s.logger != nil {
			s.logger.Warn("database problem notification email failed", map[string]interface{}{"error": err.Error()})
		}
	}
	return nil
}

func (s *Server) runDiskCheck(context.Context) error {
	settings := s.appConfig.Server.Notifications.DiskLow
	if !settings.Enabled {
		return nil
	}
	appPaths := config.GetAppPaths(s.configDir, s.dataDir)
	checkPaths := []string{appPaths.Data, appPaths.Log, appPaths.Backup}
	repeat := parseDuration(settings.Repeat, 24*time.Hour)
	var probeErrors []string
	for _, path := range checkPaths {
		used, free, volume, err := alertcheck.ProbeDisk(path)
		if err != nil {
			probeErrors = append(probeErrors, fmt.Sprintf("%s: %v", path, err))
			continue
		}
		event := s.diskMonitor.Observe(volume, path, used, free, settings.ThresholdPercent, repeat, time.Now())
		if event.Recovered {
			if s.logger != nil {
				s.logger.Info("Disk space recovered", map[string]interface{}{"path": path, "used_percent": used})
			}
		}
		if !event.Alert {
			continue
		}
		fields := map[string]interface{}{"path": path, "used_percent": used, "free_bytes": free}
		if s.logger != nil {
			s.logger.Warn("Disk space low", fields)
		}
		to := s.appConfig.Server.Contact.Admin.Email
		if s.emailService != nil && s.emailService.TransportAvailable() && to != "" {
			if err := s.emailService.Send("disk_low", to, map[string]string{
				"path":              path,
				"used_percent":      fmt.Sprintf("%.1f", used),
				"free":              fmt.Sprintf("%d bytes", free),
				"threshold_percent": fmt.Sprintf("%d", settings.ThresholdPercent),
			}); err != nil && s.logger != nil {
				s.logger.Warn("disk space notification email failed", map[string]interface{}{"error": err.Error()})
			}
		}
	}
	if len(probeErrors) > 0 {
		return fmt.Errorf("probe disk space: %s", strings.Join(probeErrors, "; "))
	}
	return nil
}

func safeNotificationError(err error) string {
	if err == nil {
		return "unknown database error"
	}
	fields := logging.SanitizeLogFields(map[string]interface{}{"error": err.Error()})
	if safe, ok := fields["error"].(string); ok {
		return safe
	}
	return "database probe failed"
}

// APIRoutes returns the per-server API route definitions bound to live handlers.
func (s *Server) APIRoutes() []apiroute.Route {
	if s == nil || s.apiRoutes == nil {
		return nil
	}
	return s.apiRoutes.Routes()
}

func (s *Server) serveGeneratedStylesheet(w http.ResponseWriter, r *http.Request) {
	var content []byte
	var etag string
	switch r.URL.Path {
	case "/static/css/runtime.css":
		if s.appConfig == nil {
			http.NotFound(w, r)
			return
		}
		generated := sharedtheme.GenerateRuntimeStylesheet(sharedtheme.RuntimeCSSConfig{
			ToastDurationSeconds:        s.appConfig.Server.Notifications.WebUI.Duration,
			ToastWarningDurationSeconds: s.appConfig.Server.Notifications.WebUI.WarningDuration,
			Accent:                      s.appConfig.Web.UI.Accent,
		}, version.AssetStamp())
		content, etag = generated.Content, generated.ETag
	case "/static/css/swagger-theme.css":
		content = []byte(swagger.Stylesheet())
	case "/static/css/graphql-theme.css":
		content = []byte(graphql.Stylesheet())
	default:
		http.NotFound(w, r)
		return
	}
	if etag == "" {
		digest := sha256.Sum256(content)
		etag = fmt.Sprintf("\"%x\"", digest[:])
	}
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.Header().Set("ETag", etag)
	_, _ = w.Write(content)
}

func (s *Server) serveBrandingAsset(w http.ResponseWriter, r *http.Request) {
	if s.brandingImages == nil {
		http.NotFound(w, r)
		return
	}
	name := httputil.PathTextValue(chi.URLParam(r, "asset"))
	f, err := s.brandingImages.Open(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	http.ServeContent(w, r, name, info.ModTime(), f)
}

// SetTorService sets the Tor service for handlers that need it
func (s *Server) SetTorService(t handler.TorStatusChecker) {
	s.torSvc = t
	if s.searchHandler != nil {
		s.searchHandler.SetTorService(t)
	}
	if s.serverHandler != nil {
		s.serverHandler.SetTorService(t)
	}
}

// SetRuntimeSMTP configures a transient relay discovered by SMTP probing.
// The discovered endpoint is never persisted to server.yml.
func (s *Server) SetRuntimeSMTP(host string, port int) {
	if s.emailService != nil {
		s.emailService.SetRuntimeSMTP(host, port)
	}
}

// SetEmailTransportAvailable records whether the current SMTP relay passed its
// connection test.
func (s *Server) SetEmailTransportAvailable(available bool) {
	if s.emailService != nil {
		s.emailService.SetTransportAvailable(available)
	}
}

// NotifyLifecycle records startup or shutdown and sends its optional email.
func (s *Server) NotifyLifecycle(shuttingDown bool, reason string) {
	if s.appConfig == nil {
		return
	}
	now := time.Now().UTC()
	hostname, err := os.Hostname()
	if err != nil && s.logger != nil {
		s.logger.Warn("resolve lifecycle hostname", map[string]interface{}{"error": err.Error()})
	}
	templateName := "startup"
	message := "server started"
	if shuttingDown {
		templateName = "shutdown"
		message = "server stopped"
	}
	if s.logger != nil {
		s.logger.Info(message, map[string]interface{}{"version": version.GetVersion(), "mode": s.appConfig.Server.Mode, "hostname": hostname, "timestamp": now.Format(time.RFC3339), "reason": reason})
	}
	if s.emailService == nil || !s.emailService.TransportAvailable() || s.appConfig.Server.Contact.Admin.Email == "" {
		return
	}
	vars := map[string]string{
		"hostname":  hostname,
		"version":   version.GetVersion(),
		"mode":      s.appConfig.Server.Mode,
		"timestamp": now.Format(time.RFC3339),
		"reason":    reason,
	}
	var sendErr error
	if shuttingDown {
		sendErr = s.emailService.SendWithTimeout(templateName, s.appConfig.Server.Contact.Admin.Email, vars, 5*time.Second)
	} else {
		sendErr = s.emailService.Send(templateName, s.appConfig.Server.Contact.Admin.Email, vars)
	}
	if sendErr != nil && s.logger != nil {
		s.logger.Warn("lifecycle notification email failed", map[string]interface{}{"event": templateName, "error": sendErr.Error()})
	}
}

// NotifyBackupComplete records a successful scheduled backup and sends its
// optional operator email.
func (s *Server) NotifyBackupComplete(filename, size string) {
	if s.appConfig == nil {
		return
	}
	if s.logger != nil {
		s.logger.Info("Backup complete", map[string]interface{}{"filename": filename, "size": size})
	}
	if s.emailService == nil || !s.emailService.TransportAvailable() || s.appConfig.Server.Contact.Admin.Email == "" {
		return
	}
	if err := s.emailService.Send("backup_complete", s.appConfig.Server.Contact.Admin.Email, map[string]string{
		"filename": filename,
		"size":     size,
	}); err != nil && s.logger != nil {
		s.logger.Warn("backup completion notification email failed", map[string]interface{}{"error": err.Error()})
	}
}

// NotifySSLExpiring records the configured certificate warning milestones.
func (s *Server) NotifySSLExpiring(domain string, days int, expiry time.Time) {
	if s.appConfig == nil || (days != 30 && days != 14 && days != 7 && days != 3 && days != 1) {
		return
	}
	if s.logger != nil {
		s.logger.Warn("SSL certificate expiring", map[string]interface{}{"certificate_domain": domain, "expires_in": days, "expiry_date": expiry.UTC().Format(time.RFC3339)})
	}
	if days > 7 || s.emailService == nil || !s.emailService.TransportAvailable() || s.appConfig.Server.Contact.Admin.Email == "" {
		return
	}
	if err := s.emailService.Send("ssl_expiring", s.appConfig.Server.Contact.Admin.Email, map[string]string{
		"certificate_domain": domain,
		"expires_in":         fmt.Sprintf("%d", days),
		"expiry_date":        expiry.UTC().Format(time.RFC3339),
	}); err != nil && s.logger != nil {
		s.logger.Warn("SSL expiration notification email failed", map[string]interface{}{"error": err.Error()})
	}
}

func cleanupAuditMirrorRows(ctx context.Context, db *database.AppDatabase, now time.Time) (int64, error) {
	if db == nil {
		return 0, fmt.Errorf("database handle is unavailable")
	}
	cutoff := now.UTC().Add(-90 * 24 * time.Hour).Unix()
	result, err := db.ExecContext(ctx, db.TranslateQuery("DELETE FROM audit_log WHERE timestamp < ?"), cutoff)
	if err != nil {
		return 0, fmt.Errorf("delete audit log mirror rows older than 90 days: %w", err)
	}
	removed, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("read deleted audit log mirror row count: %w", err)
	}
	return removed, nil
}

// SetI2PService wires the optional eepsite manager into public status handlers.
func (s *Server) SetI2PService(service handler.I2PStatusChecker) {
	if s.searchHandler != nil {
		s.searchHandler.SetI2PService(service)
	}
	if s.serverHandler != nil {
		s.serverHandler.SetI2PService(service)
	}
}

// SetHealthRegistry wires cached dataset checks into the public health pages.
func (s *Server) SetHealthRegistry(registry *health.Registry) {
	if s.searchHandler != nil {
		s.searchHandler.SetHealthRegistry(registry)
	}
}

// RefreshHealthSnapshot updates the stable public health response after a
// configuration or lifecycle change that does not refresh the health registry.
func (s *Server) RefreshHealthSnapshot() {
	if s.searchHandler != nil {
		s.searchHandler.RefreshHealthSnapshot()
	}
}

func (s *Server) SetMaintenanceStatus(status *maintenance.MaintenanceStatus) {
	if s.searchHandler != nil {
		s.searchHandler.SetMaintenanceStatus(status)
	}
}

// NotifyMaintenance sends operator notifications for automatic maintenance
// transitions when the corresponding settings and transports are configured.
func (s *Server) NotifyMaintenance(entered bool, reason string, duration time.Duration) {
	if s.appConfig == nil {
		return
	}
	settings := s.appConfig.Server.Maintenance.Notify
	event := "admin.maintenance_recovered"
	subject := "Server recovered from maintenance mode"
	body := fmt.Sprintf("The server recovered from maintenance mode after %s. Cause: %s.", duration.Round(time.Second), reason)
	enabled := settings.OnExit
	if entered {
		event = "admin.maintenance_entered"
		subject = "Server entered read-only maintenance mode"
		body = "The server entered read-only maintenance mode. Cause: " + reason + ". Self-healing retries continue in the background."
		enabled = settings.OnEnter
	}
	if !enabled {
		return
	}
	if s.notifyDispatcher != nil {
		s.notifyDispatcher.Send(context.Background(), notify.RoleAdmin, notify.Payload{
			Event: event, Subject: subject, Body: body, Severity: notify.SeverityCritical,
		})
	}
	if s.emailService != nil && s.emailService.TransportAvailable() && s.appConfig.Server.Contact.Admin.Email != "" {
		var err error
		if entered {
			err = s.emailService.SendRaw(s.appConfig.Server.Contact.Admin.Email, subject, body)
		} else {
			err = s.emailService.Send("maintenance_recovered", s.appConfig.Server.Contact.Admin.Email, map[string]string{
				"recovery_cause": reason,
				"recovery_time":  time.Now().UTC().Format(time.RFC3339),
				"status":         "healthy",
			})
		}
		if err != nil && s.logger != nil {
			s.logger.Warn("maintenance notification email failed", map[string]interface{}{"event": event, "error": err.Error()})
		}
	}
}

// NotifySelfHealingExhausted asks the configured operator channels to act after
// the maintenance retry limit is reached.
func (s *Server) NotifySelfHealingExhausted(reason string, attempts uint64) {
	if s.appConfig == nil {
		return
	}
	subject := "Server self-healing exhausted"
	body := fmt.Sprintf("The server remains in read-only maintenance mode after %d failed recovery attempts. Cause: %s. Correct the cause and restart the service to resume recovery.", attempts, reason)
	if s.notifyDispatcher != nil {
		s.notifyDispatcher.Send(context.Background(), notify.RoleAdmin, notify.Payload{
			Event: "admin.self_healing_exhausted", Subject: subject, Body: body, Severity: notify.SeverityCritical,
		})
	}
	if s.emailService != nil && s.emailService.TransportAvailable() && s.appConfig.Server.Contact.Admin.Email != "" {
		if err := s.emailService.SendRaw(s.appConfig.Server.Contact.Admin.Email, subject, body); err != nil && s.logger != nil {
			s.logger.Warn("self-healing exhaustion notification email failed", map[string]interface{}{"error": err.Error()})
		}
	}
}

// NotifyUpdateFailure reports a failed update without exposing filesystem paths
// or secrets in operator-facing notification content.
func (s *Server) NotifyUpdateFailure(previousVersion, attemptedVersion, failureStage, reason string) {
	s.sendUpdateNotification("admin.update_failed", "update_failed", "Update failed", fmt.Sprintf("Update %s → %s failed during %s: %s", previousVersion, attemptedVersion, failureStage, reason), map[string]string{
		"previous_version":  previousVersion,
		"attempted_version": attemptedVersion,
		"failure_stage":     failureStage,
		"reason":            reason,
	})
}

// NotifyUpdateStaged tells operators that an update waits for a manual restart.
func (s *Server) NotifyUpdateStaged(version string) {
	s.sendUpdateNotification("admin.update_staged", "update_staged", "Update staged", "Version "+version+" is staged and will be applied after the server restarts.", map[string]string{"version": version})
}

// NotifyUpdateInstalled reports a candidate finalized after readiness.
func (s *Server) NotifyUpdateInstalled(previousVersion, newVersion string) {
	s.sendUpdateNotification("admin.update_installed", "update_installed", "Update installed", fmt.Sprintf("VidVeil was updated from %s to %s.", previousVersion, newVersion), map[string]string{
		"previous_version": previousVersion,
		"new_version":      newVersion,
	})
}

// NotifyUpdateAvailable reports a release only to configured operator channels.
func (s *Server) NotifyUpdateAvailable(currentVersion, newVersion, channel, command string) {
	s.sendUpdateNotification("admin.update_available", "update_available", "Update available", fmt.Sprintf("Version %s is available on the %s channel. Run %s to install it.", newVersion, channel, command), map[string]string{
		"current_version": currentVersion,
		"new_version":     newVersion,
		"channel":         channel,
	})
}

func (s *Server) sendUpdateNotification(event, templateName, subject, body string, vars map[string]string) {
	if s.appConfig == nil {
		return
	}
	if s.notifyDispatcher != nil {
		s.notifyDispatcher.Send(context.Background(), notify.RoleAdmin, notify.Payload{
			Event: event, Subject: subject, Body: body, Severity: notify.SeverityCritical,
		})
	}
	if s.emailService != nil && s.emailService.TransportAvailable() && s.appConfig.Server.Contact.Admin.Email != "" {
		if err := s.emailService.Send(templateName, s.appConfig.Server.Contact.Admin.Email, vars); err != nil && s.logger != nil {
			s.logger.Warn("update notification email failed", map[string]interface{}{"event": event, "error": err.Error()})
		}
	}
}

// SetGeoIPService sets the GeoIP service for content restriction checks and country blocking
func (s *Server) SetGeoIPService(g handler.GeoIPChecker) {
	if s.searchHandler != nil {
		s.searchHandler.SetGeoIPService(g)
	}
	// Also store as GeoIPBlocker for the country-blocking middleware per AI.md PART 19
	if blocker, ok := g.(GeoIPBlocker); ok {
		s.geoIPBlocker = blocker
	}
	if provider, ok := g.(geoIPCacheMetadataProvider); ok {
		s.geoIPCache = provider
	}
}

// SetBlocklistService sets the IP/domain blocklist service for the blocklist middleware
// per AI.md PART 11. Must be called after NewServer().
func (s *Server) SetBlocklistService(b IPBlocklistChecker) {
	s.ipBlocklist = b
	if provider, ok := b.(blocklistCacheSummaryProvider); ok {
		s.blocklistCache = provider
	}
}

// WarmDatasetCache writes the required public-safe blocklist and GeoIP summaries.
func (s *Server) WarmDatasetCache(ctx context.Context) error {
	if s == nil || s.searchHandler == nil {
		return nil
	}
	data := cache.WarmCacheData{}
	if s.blocklistCache != nil {
		data.BlocklistSummary = s.blocklistCache.GetCacheSummary()
	}
	if s.geoIPCache != nil {
		info, err := s.geoIPCache.GetDatabaseInfo()
		if err != nil {
			return err
		}
		data.GeoIPInfo = info
	}
	return s.searchHandler.WarmCache(ctx, data)
}

// SetIPBlockService configures permanent and persisted temporary IP blocks.
func (s *Server) SetIPBlockService(service *ipblock.Service) { s.ipBlocks = service }

// RefreshDatabaseDependencies reinstalls handlers that require remote secrets
// after the database recovery sequence has completed.
func (s *Server) RefreshDatabaseDependencies() error {
	if s.migrationMgr == nil || s.migrationMgr.GetAppDatabase() == nil {
		return fmt.Errorf("database manager is unavailable")
	}
	db := s.migrationMgr.GetAppDatabase()
	secrets := secret.NewManager(db)
	if err := secrets.EnsureSecrets(context.Background()); err != nil {
		return err
	}
	manager, err := apitoken.NewManager(db, s.appConfig.Server.Security.EncryptionKey)
	if err != nil {
		return err
	}
	s.secretsMgr = secrets
	s.tokenManager = manager
	if s.searchHandler != nil {
		s.searchHandler.SetSecretsManager(secrets)
		s.searchHandler.SetOwnerTokenManager(manager)
		s.searchHandler.SetDatabase(db)
		if err := s.metrics.SetPersistence(db); err != nil {
			return err
		}
	}
	return nil
}

// setupMiddleware configures middleware
func (s *Server) setupMiddleware() {
	// Middleware execution order per AI.md PART 5 / PART 16 spec (first Use = first to execute):
	// 1. URLNormalize → 2. RequestID → 3. PathSecurity → 4. SecurityHeaders →
	// 5. Allowlist → 6. Blocklist → 7. RateLimit → 8. GeoIP → 10. Logger (innermost)

	// URL Normalization per AI.md PART 16 — MUST be first to execute.
	s.router.Use(URLNormalizeMiddleware)
	// Strip HEAD response bodies and response cookies while preserving GET metadata.
	s.router.Use(headResponseMiddleware)
	s.router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if isI2PBackendRequest(r) {
				for name := range r.Header {
					if strings.HasPrefix(strings.ToLower(name), "x-i2p-") {
						r.Header.Del(name)
					}
				}
			}
			next.ServeHTTP(w, r)
		})
	})
	s.router.Use(middleware.RequestID)
	s.router.Use(paths.PathSecurityMiddleware)
	s.router.Use(s.securityHeadersMiddleware)
	s.router.Use(requestStatsMiddleware(s.metrics))

	if s.appConfig != nil && s.appConfig.Server.SEO.NoIndex {
		s.router.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Robots-Tag", "noindex, nofollow")
				next.ServeHTTP(w, r)
			})
		})
	}
	// Finalize every state-changing response to the PART 11 minimum duration.
	// This covers both successful writes and early failures from downstream
	// middleware or handlers, including CSRF and rate-limit rejections.
	s.router.Use(writeResponseTimingMiddleware)

	// NOTE: chi's middleware.RealIP is intentionally NOT used — it mutates
	// r.RemoteAddr from proxy headers unconditionally (no trusted_proxies gate),
	// which is the same IP-spoofing class as GHSA-3fxj-6jh8-hvhx / GHSA-rjr7-jggh-pgcp
	// / GHSA-9g5q-2w5x-hmxf and is now deprecated upstream for it. r.RemoteAddr is
	// left untouched here; urlvar.ResolveClientIP resolves the trusted-gated client
	// IP per AI.md PART 12 without rewriting the original TCP peer (see PART 12
	// "Middleware ordering").

	// URL Variables resolution per AI.md PART 8 (reverse proxy headers)
	s.router.Use(urlvar.GlobalResolver().Middleware)

	// Recoverer — recover panics in any downstream middleware or handler.
	// guaranteedRecoverer replaces chi's stock middleware.Recoverer (which
	// leaves an empty 500 body) with one that always renders a minimal,
	// content-negotiated error body per AI.md PART 16.
	s.router.Use(guaranteedRecoverer)

	// CORS
	s.router.Use(s.corsMiddleware)

	// Allowlist middleware per AI.md PART 11 — sets trusted-IP context flag so
	// downstream blocklist / rate-limit / geoip middleware can skip enforcement.
	// Auth middleware IGNORES this flag; authentication is always required.
	s.router.Use(s.allowlistMiddleware)

	// Blocklist middleware per AI.md PART 11 — checks IP against external
	// IP/domain blocklists (e.g., abuse databases). Allowlisted IPs are exempt.
	s.router.Use(s.blocklistMiddleware)

	// Sec-Fetch-* validation per AI.md PART 11 — defense-in-depth against CSRF
	// and clickjacking. Present-and-bad reject only; absence is a legacy-browser pass.
	s.router.Use(secFetchValidationMiddleware)

	// Privacy signal headers per AI.md PART 11 — honor Sec-GPC (and DNT when the
	// operator opts in) as an opt-out; sets the request-lifecycle opt-out flag.
	s.router.Use(s.privacySignalsMiddleware)

	// Bound request bodies before CSRF or form middleware can parse them.
	maxBodyBytes := parseBodySize(s.appConfig.Server.Limits.MaxBodySize, 10*1024*1024)
	s.router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requestLimit := maxBodyBytes
			r.Body = http.MaxBytesReader(w, r.Body, requestLimit)
			next.ServeHTTP(w, r)
		})
	})
	// Reject state-changing requests during database maintenance before CSRF
	// middleware attempts to load its remote-only secret.
	s.router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if s.searchHandler != nil {
				s.searchHandler.MaintenanceModeMiddleware(next).ServeHTTP(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	})

	// CSRF double-submit cookie middleware per AI.md PART 16 → CSRF Protection.
	// Runs after Sec-Fetch-* (which blocks cross-site requests from modern browsers)
	// as the second CSRF layer for legacy browsers without Sec-Fetch-* headers.
	if s.appConfig.Web.CSRF.Enabled {
		s.router.Use(newCSRFMiddleware(s.appConfig.Web.CSRF, s.logger, s.secretsMgr))
	}

	// Rate limiting per AI.md PART 12 — allowlisted IPs bypass rate limiting
	s.router.Use(func(next http.Handler) http.Handler {
		inner := s.windowLimiter.Middleware(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if isAllowlisted(r) || mcpserver.IsInternalDispatch(r.Context()) {
				next.ServeHTTP(w, r)
				return
			}
			if s.recordFloodRequest(r) {
				if s.handleRequestFlood(r) {
					handler.SendNegotiatedLocalizedError(w, r, handler.CodeForbidden, "error.ip_blocked")
					return
				}
			}
			inner.ServeHTTP(w, r)
		})
	})

	// GeoIP country blocking per AI.md PART 19 — enforces deny_countries /
	// allow_countries config. Allowlisted IPs are exempt.
	s.router.Use(s.geoIPMiddleware)

	// Onion-Location header per Tor spec: when a hidden service is running,
	// clearnet responses include the .onion address so Tor Browser auto-redirects.
	s.router.Use(s.onionLocationMiddleware)

	// Extension stripping middleware per AI.md PART 14
	// Strips .txt and .json extensions from API paths for routing
	s.router.Use(extensionStripMiddleware)

	// Resolve locale after URL normalization and before handlers render templates.
	// Query-selected languages persist as the visitor's one-year preference.
	s.router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if urlvar.IsTorRequest(r) {
				r = r.WithContext(i18n.WithTorRequest(r.Context()))
			}
			next.ServeHTTP(w, r)
		})
	})
	s.router.Use(i18n.GlobalTranslator().MiddlewareWithSecure(func(r *http.Request) bool {
		proto, _, _ := urlvar.GetURLVars(r)
		return strings.EqualFold(proto, "https")
	}))

	// Logger is LAST (innermost) per AI.md PART 5/16 so logs carry request_id.
	// NOTE: chi's stock middleware.Logger is intentionally NOT used here — its
	// DefaultLogFormatter logs r.RemoteAddr directly, which is blind to
	// X-Forwarded-For/X-Real-IP/CF-Connecting-IP and defeats the trusted-proxy
	// resolution built in urlvar.ResolveClientIP (PART 12 "Client IP Detection").
	// requestLogMiddleware below reproduces the same console format but sources
	// the IP through ResolveClientIP so console logs match the access log file.
	s.router.Use(requestLogMiddleware)
}

func (s *Server) activeRequestLimitMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.activeRequests.Add(1) > s.maxActiveRequests.Load() {
			s.activeRequests.Add(-1)
			w.Header().Set("Retry-After", "1")
			handler.SendNegotiatedLocalizedError(w, r, handler.CodeMaintenance, "error.server")
			return
		}
		defer s.activeRequests.Add(-1)
		next.ServeHTTP(w, r)
	})
}

// RefreshActiveRequestLimit applies the configured limit after a live reload.
func (s *Server) RefreshActiveRequestLimit() {
	if s == nil || s.appConfig == nil {
		return
	}
	s.maxActiveRequests.Store(int64(config.EffectiveMaxActiveRequests(s.appConfig.Server.Limits.MaxActiveRequests)))
}

// writeResponseTimingMiddleware pads state-changing requests to the common
// timing floor so success and failure paths do not expose internal state.
func (s *Server) securityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetWriter := w
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("X-XSS-Protection", "1; mode=block")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		w.Header().Set("X-Permitted-Cross-Domain-Policies", "none")
		w.Header().Set("Origin-Agent-Cluster", "?1")
		w.Header().Set("Cross-Origin-Opener-Policy", "unsafe-none")
		w.Header().Set("Cross-Origin-Embedder-Policy", "unsafe-none")
		w.Header().Set("Cross-Origin-Resource-Policy", "cross-origin")
		if s.appConfig.Web.CSP.Enabled {
			headerName := "Content-Security-Policy"
			if s.appConfig.Web.CSP.Mode == "report-only" {
				headerName = "Content-Security-Policy-Report-Only"
			}
			w.Header().Set(headerName, s.buildCSPHeader(r))
		}
		w.Header().Set("Permissions-Policy", permissionsPolicyHeader())
		if s.appConfig.Server.SSL.Enabled && !urlvar.GlobalResolver().IsOverlayRequest(r) {
			w.Header().Set("Strict-Transport-Security", "max-age=63072000; includeSubDomains; preload")
		}
		reportsBase := urlvar.BuildURL(r, s.appConfig.APIBasePath()+"/server/reports")
		if reportsBase != "" {
			defaultReportsURL := reportsBase + "/default"
			nelReportsURL := reportsBase + "/nel"
			w.Header().Set("Reporting-Endpoints", `default="`+defaultReportsURL+`", nel="`+nelReportsURL+`"`)
			w.Header().Set("Report-To", `{"group":"default","max_age":10886400,"endpoints":[{"url":"`+defaultReportsURL+`"}]}, {"group":"nel","max_age":10886400,"endpoints":[{"url":"`+nelReportsURL+`"}]}`)
			w.Header().Set("NEL", `{"report_to":"nel","max_age":2592000,"include_subdomains":true}`)
		}
		if reqID := middleware.GetReqID(r.Context()); reqID != "" {
			w.Header().Set("X-Request-ID", reqID)
		}
		requestPath := r.URL.Path
		if strings.HasPrefix(requestPath, "/static/") {
			if httputil.QueryTextValue(r, "v") == version.AssetStamp() {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			} else {
				w.Header().Set("Cache-Control", "no-cache")
				w.Header().Set("ETag", `"`+version.AssetStamp()+`"`)
			}
		} else if strings.HasPrefix(requestPath, "/api/") {
			if (r.Method == http.MethodGet || r.Method == http.MethodHead) && r.Header.Get("Authorization") == "" {
				w.Header().Set("Cache-Control", "public, max-age=60")
			} else {
				w.Header().Set("Cache-Control", "private, no-store")
			}
		} else {
			w.Header().Set("Cache-Control", "no-store, must-revalidate")
			w.Header().Set("ETag", `"`+version.AssetStamp()+`"`)
			stamp := version.AssetStamp()
			staleBuild := false
			if cookie, err := r.Cookie("vidveil_build"); err == nil && cookie.Value != stamp {
				staleBuild = true
			}
			targetWriter = &buildStampWriter{
				ResponseWriter: w,
				request:        r,
				stamp:          stamp,
				secure:         s.appConfig.Server.SSL.Enabled && !urlvar.GlobalResolver().IsOverlayRequest(r),
				purge:          staleBuild,
			}
		}
		next.ServeHTTP(targetWriter, r)
	})
}

func writeResponseTimingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
		default:
			response := authpad.WrapResponse(w, time.Now())
			next.ServeHTTP(response, r)
			response.Finish()
		}
	})
}

// corsMiddleware resolves configured and trusted learned origins per request.
func (s *Server) corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cfg := s.appConfig.Server.CORS
		if len(cfg.AllowedOrigins) == 1 && cfg.AllowedOrigins[0] == "" {
			next.ServeHTTP(w, r)
			return
		}

		origins := make([]string, 0, len(cfg.AllowedOrigins)+4)
		for _, origin := range cfg.AllowedOrigins {
			if origin != "" {
				origins = appendUniqueOrigin(origins, origin)
			}
		}
		for _, domain := range urlvar.GetAllDomains() {
			origins = appendUniqueOrigin(origins, "https://"+domain)
		}
		torRequest := s.isTorRequest(r)
		if urlvar.GlobalResolver().IsTrustedProxy(r) {
			proto, host, port := urlvar.GlobalResolver().GetURLVars(r)
			if proto == "http" || proto == "https" {
				if port != "" {
					host = net.JoinHostPort(strings.Trim(host, "[]"), port)
				} else if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
					host = "[" + host + "]"
				}
				origins = appendUniqueOrigin(origins, proto+"://"+host)
			}
		}
		if torRequest {
			origins = appendUniqueOrigin(nil, "http://"+strings.ToLower(strings.Trim(s.appConfig.Server.Tor.OnionAddress, "[]")))
		}
		if len(origins) == 0 {
			origins = []string{"*"}
		}

		wildcard := false
		for _, origin := range origins {
			if origin == "*" {
				wildcard = true
				break
			}
		}
		maxAge := cfg.MaxAge
		if maxAge <= 0 {
			maxAge = 86400
		}
		cors.New(cors.Options{
			AllowedOrigins: origins,
			AllowedMethods: []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
			AllowedHeaders: []string{
				"Content-Type", "Accept", "X-Requested-With", "Authorization",
				"X-CSRF-Token", "X-XSRF-Token",
			},
			ExposedHeaders:   []string{"Link"},
			AllowCredentials: cfg.AllowCredentials && !wildcard,
			MaxAge:           maxAge,
		}).Handler(next).ServeHTTP(w, r)
	})
}

// isTorRequest recognizes requests addressed to the configured onion host,
// including a host forwarded by a trusted reverse proxy.
func (s *Server) isTorRequest(r *http.Request) bool {
	if s.appConfig != nil {
		return urlvar.IsTorRequestForAddress(r, s.appConfig.Server.Tor.OnionAddress)
	}
	return urlvar.IsTorRequest(r)
}

// appendUniqueOrigin adds an origin only when it is a valid HTTP origin.
func appendUniqueOrigin(origins []string, origin string) []string {
	if origin == "*" {
		for _, existing := range origins {
			if existing == "*" {
				return origins
			}
		}
		return append(origins, origin)
	}
	parsed, err := url.Parse(origin)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || (parsed.Path != "" && parsed.Path != "/") {
		return origins
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	hostname := strings.ToLower(parsed.Hostname())
	if hostname == "" {
		return origins
	}
	port := parsed.Port()
	if (parsed.Scheme == "http" && port == "80") || (parsed.Scheme == "https" && port == "443") {
		port = ""
	}
	if port != "" {
		parsed.Host = net.JoinHostPort(hostname, port)
	} else if strings.Contains(hostname, ":") {
		parsed.Host = "[" + hostname + "]"
	} else {
		parsed.Host = hostname
	}
	parsed.Path = ""
	origin = parsed.String()
	for _, existing := range origins {
		if strings.EqualFold(existing, origin) {
			return origins
		}
	}
	return append(origins, origin)
}

// cspHostnamePattern validates a bare hostname (no scheme, no port, no path)
// before it is concatenated into a CSP directive value. Request-derived
// fqdn values (e.g. from X-Forwarded-Host) must never carry CSP metacharacters
// (';', '"', whitespace, etc.) into the header — see PART 11 "Content
// Security Policy" — hence a strict RFC 1123 label/hostname allowlist.
var cspHostnamePattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)

// isValidCSPHostname reports whether host is safe to embed directly in a CSP
// directive value (letters, digits, '.', '-' only; RFC 1035 253-char cap).
func isValidCSPHostname(host string) bool {
	return host != "" && len(host) <= 253 && cspHostnamePattern.MatchString(host)
}

// buildCSPHeader constructs the Content-Security-Policy value from the fixed
// default directives, extended per-directive by web.csp.*_extra config keys
// (appended, never replacing the default) or replaced wholesale by the
// corresponding *_override key when set. Per AI.md PART 11 "Content Security
// Policy" the operator never has to redefine the whole policy.
func (s *Server) buildCSPHeader(r *http.Request) string {
	cfg := s.appConfig.Web.CSP

	// {learned_origins} per PART 11: DOMAIN env entries + reverse-proxy-
	// detected host (same source as CORS resolution — PART 16). Applied to
	// connect-src, frame-ancestors, and form-action per the "Auto-detection"
	// note. Every origin is validated as a bare RFC 1123 hostname before
	// being concatenated into the header — request-derived values (fqdn from
	// X-Forwarded-Host) are otherwise attacker-influenced and could inject
	// CSP metacharacters/directives if trusted blindly.
	var learnedOrigins []string
	for _, o := range urlvar.GetAllDomains() {
		if isValidCSPHostname(o) {
			learnedOrigins = append(learnedOrigins, o)
		}
	}
	proto, fqdn, _ := urlvar.GlobalResolver().GetURLVars(r)
	if isValidCSPHostname(fqdn) {
		self := proto + "://" + fqdn
		found := false
		for _, o := range learnedOrigins {
			if o == fqdn || o == self {
				found = true
				break
			}
		}
		if !found {
			learnedOrigins = append(learnedOrigins, self)
		}
	}
	learnedSuffix := ""
	for _, o := range learnedOrigins {
		learnedSuffix += " " + o
	}

	trackingScripts, trackingConnections := handler.TrackingCSPOrigins(s.appConfig.Server.Tracking, r)
	captchaScripts, captchaFrames, captchaConnections := handler.CaptchaCSPOrigins(s.appConfig.Server.Pages.Contact, r)
	connectSrc := "'self'" + learnedSuffix
	for _, origin := range append(trackingConnections, captchaConnections...) {
		connectSrc += " " + origin
	}
	if cfg.ConnectSrcExtra != "" {
		connectSrc += " " + cfg.ConnectSrcExtra
	}
	frameAncestors := "'self'" + learnedSuffix
	formAction := "'self'" + learnedSuffix
	if cfg.FormActionExtra != "" {
		formAction += " " + cfg.FormActionExtra
	}

	directive := func(name, def, extra, override string) string {
		if override != "" {
			return name + " " + override + "; "
		}
		val := def
		if extra != "" {
			val += " " + extra
		}
		return name + " " + val + "; "
	}

	scriptDefaults := "'self'"
	for _, origin := range append(trackingScripts, captchaScripts...) {
		scriptDefaults += " " + origin
	}
	scriptSource := scriptDefaults
	if isNarrowScriptSourceOverride(cfg.ScriptSrcOverride, scriptDefaults) {
		scriptSource = cfg.ScriptSrcOverride
	}
	frameSrc := "'self'"
	for _, origin := range captchaFrames {
		frameSrc += " " + origin
	}
	policy := directive("default-src", "'self'", "", "") +
		directive("script-src", scriptSource, "", "") +
		directive("style-src", "'self' 'unsafe-inline'", cfg.StyleSrcExtra, cfg.StyleSrcOverride) +
		directive("img-src", "'self' data: blob: https:", cfg.ImgSrcExtra, "") +
		directive("font-src", "'self' data: https:", cfg.FontSrcExtra, "") +
		"connect-src " + connectSrc + "; " +
		directive("media-src", "'self' blob:", "", "") +
		directive("worker-src", "'self' blob:", "", "") +
		directive("manifest-src", "'self'", "", "") +
		directive("frame-src", frameSrc, cfg.FrameSrcExtra, "") +
		"frame-ancestors " + frameAncestors + "; " +
		directive("base-uri", "'self'", "", "") +
		"form-action " + formAction + "; " +
		directive("object-src", "'none'", "", "")
	if s.appConfig.Server.SSL.Enabled || proto == "https" {
		policy += "upgrade-insecure-requests; "
	}
	policy +=
		"report-to default; " +
			"report-uri " + s.appConfig.APIBasePath() + "/server/reports/csp"

	return policy
}

func isNarrowScriptSourceOverride(override, allowedSources string) bool {
	if strings.TrimSpace(override) == "" {
		return false
	}
	allowed := map[string]struct{}{"'self'": {}}
	for _, source := range strings.Fields(allowedSources) {
		allowed[source] = struct{}{}
	}
	for _, source := range strings.Fields(override) {
		if _, ok := allowed[source]; ok || source == "'strict-dynamic'" || source == "'report-sample'" {
			continue
		}
		if source == "'nonce-{request_nonce}'" {
			continue
		}
		if isValidScriptHashSource(source) {
			continue
		}
		return false
	}
	return true
}

func isValidScriptHashSource(source string) bool {
	if !strings.HasPrefix(source, "'") || !strings.HasSuffix(source, "'") {
		return false
	}
	parts := strings.SplitN(strings.Trim(source, "'"), "-", 2)
	if len(parts) != 2 {
		return false
	}
	wantBytes := map[string]int{"sha256": 32, "sha384": 48, "sha512": 64}[parts[0]]
	if wantBytes == 0 {
		return false
	}
	decoded, err := base64.StdEncoding.DecodeString(parts[1])
	return err == nil && len(decoded) == wantBytes
}

// requestLogMiddleware logs each request to the console in the same format as
// chi's DefaultLogFormatter ("[host/request-id] "METHOD scheme://host/path proto"
// from <ip> - <status> <size>B in <duration>"), but resolves the client IP via
// urlvar.ResolveClientIP instead of raw r.RemoteAddr, so console output honors
// trusted reverse-proxy headers per AI.md PART 12.
func requestLogMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
		next.ServeHTTP(ww, r)
		if ww.Status() >= http.StatusOK && ww.Status() < http.StatusMultipleChoices && successfulHealthPath(r.URL.Path) {
			return
		}

		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		reqID := middleware.GetReqID(r.Context())
		// Per AI.md PART 31 never log the Tor daemon's loopback address as a
		// client identifier — substitute the exported circuit ID (or the
		// "tor" sentinel when unavailable) for Tor requests
		clientIP := urlvar.ResolveClientIP(r)
		if urlvar.IsTorRequest(r) {
			clientIP = urlvar.TorClientLabel(r)
		}
		requestHost := urlvar.RequestHost(r)
		requestURI := outsan.RedactURL(r.URL.RequestURI())
		source := ""
		if mcpserver.IsInternalDispatch(r.Context()) {
			source = " source=mcp"
		}
		log.Printf("[%s/%s] %q from %s - %d %dB in %s%s",
			requestHost, reqID,
			fmt.Sprintf("%s %s://%s%s %s", r.Method, scheme, requestHost, requestURI, r.Proto),
			clientIP,
			ww.Status(), ww.BytesWritten(),
			time.Since(start), source,
		)
	})
}

func successfulHealthPath(path string) bool {
	for _, suffix := range []string{".json", ".txt"} {
		path = strings.TrimSuffix(path, suffix)
	}
	return path == "/healthz" || strings.HasSuffix(path, "/healthz")
}

// onionLocationMiddleware adds the Onion-Location header on clearnet HTML responses
// when a Tor hidden service is running. This allows Tor Browser to auto-redirect
// to the .onion address. Per Tor Project spec:
// https://community.torproject.org/onion-services/advanced/onion-location/
//
// ONLY set on HTML page responses — never on SSE streams, JSON API, static assets,
// RSS/Atom feeds, or plain-text responses. Setting it on non-HTML responses causes
// Tor Browser to abort live streams (EventSource) mid-flight.
func (s *Server) onionLocationMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Skip entirely if Tor is not running or this request uses the configured onion host.
		if s.torSvc == nil || s.isTorRequest(r) {
			next.ServeHTTP(w, r)
			return
		}

		// Skip non-HTML paths upfront to avoid wrapping overhead
		// API routes, static files, SSE streams, feeds — never get Onion-Location
		path := r.URL.Path
		if strings.HasPrefix(path, "/api/") ||
			strings.HasPrefix(path, "/static/") {
			next.ServeHTTP(w, r)
			return
		}

		// Also skip SSE requests (Accept: text/event-stream)
		if strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
			next.ServeHTTP(w, r)
			return
		}

		// Skip non-HTML Accept headers (JSON, plain-text, RSS, Atom, CSV clients)
		accept := r.Header.Get("Accept")
		if accept != "" &&
			!strings.Contains(accept, "text/html") &&
			!strings.Contains(accept, "*/*") {
			next.ServeHTTP(w, r)
			return
		}

		info := s.torSvc.GetInfo()
		addr, ok := info["onion_address"].(string)
		if !ok || addr == "" {
			next.ServeHTTP(w, r)
			return
		}

		// Wrap ResponseWriter to intercept Content-Type and only set the header
		// when the actual response is HTML (e.g. not a redirect to /static/).
		onionURL := "http://" + addr + r.URL.RequestURI()
		rw := &onionLocationWriter{ResponseWriter: w, onionURL: onionURL}
		next.ServeHTTP(rw, r)
	})
}

// onionLocationWriter wraps ResponseWriter to defer Onion-Location until WriteHeader,
// at which point we know the Content-Type and can safely add the header.
type onionLocationWriter struct {
	http.ResponseWriter
	onionURL    string
	wroteHeader bool
}

func (o *onionLocationWriter) WriteHeader(code int) {
	if !o.wroteHeader {
		o.wroteHeader = true
		ct := o.ResponseWriter.Header().Get("Content-Type")
		if strings.HasPrefix(ct, "text/html") {
			o.ResponseWriter.Header().Set("Onion-Location", o.onionURL)
		}
	}
	o.ResponseWriter.WriteHeader(code)
}

func (o *onionLocationWriter) Write(b []byte) (int, error) {
	if !o.wroteHeader {
		// Implicit 200 — trigger our header check
		o.WriteHeader(http.StatusOK)
	}
	return o.ResponseWriter.Write(b)
}

// Unwrap allows http.Flusher and other interfaces to be accessed through the wrapper
func (o *onionLocationWriter) Unwrap() http.ResponseWriter {
	return o.ResponseWriter
}

// Implement http.Flusher so SSE (which bypasses us via the path check above) still works
func (o *onionLocationWriter) Flush() {
	if f, ok := o.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// extensionStripMiddleware strips .txt, .json, .rss, and .atom extensions from paths
// Per AI.md PART 14: Content Negotiation - .txt and .json extensions should work on all API routes
func extensionStripMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path

		// Only process API routes
		if !strings.HasPrefix(path, "/api/") {
			next.ServeHTTP(w, r)
			return
		}

		// Store original path in context for detectResponseFormat
		ctx := context.WithValue(r.Context(), handler.OriginalPathKey, path)
		r = r.WithContext(ctx)

		// Strip known format extensions for routing
		switch {
		case strings.HasSuffix(path, ".txt"):
			r.URL.Path = strings.TrimSuffix(path, ".txt")
		case strings.HasSuffix(path, ".json"):
			r.URL.Path = strings.TrimSuffix(path, ".json")
		case strings.HasSuffix(path, ".rss"):
			r.URL.Path = strings.TrimSuffix(path, ".rss")
		case strings.HasSuffix(path, ".atom"):
			r.URL.Path = strings.TrimSuffix(path, ".atom")
		case strings.HasSuffix(path, ".csv"):
			r.URL.Path = strings.TrimSuffix(path, ".csv")
		}

		next.ServeHTTP(w, r)
	})
}

// setupRoutes configures all routes
func (s *Server) setupRoutes() {
	h := handler.NewSearchHandler(s.appConfig, s.engineMgr)
	h.SetRateLimitCacheFallback(s.windowLimiter.Fallback)
	if s.migrationMgr != nil {
		manager, err := apitoken.NewManager(s.migrationMgr.GetAppDatabase(), s.appConfig.Server.Security.EncryptionKey)
		if err != nil {
			log.Printf("owner-token manager could not be initialized: %v", err)
		} else {
			manager.SetDecryptionFailureLogger(func(table, rowID string) {
				if s.logger != nil {
					s.logger.Security("security.decrypt_failed", "", map[string]interface{}{"table": table, "row_id": rowID})
				}
			})
			s.tokenManager = manager
		}
	}
	if s.migrationMgr != nil {
		if err := svcmetrics.RefreshOwnerTokenMetrics(s.migrationMgr.GetAppDatabase()); err != nil && s.logger != nil {
			s.logger.Warn("could not initialize active owner-token metrics", map[string]interface{}{"error": err.Error()})
		}
	}
	s.router.Use(s.ownerTokenCookieMiddleware)
	// Store handler reference for later service injection
	s.searchHandler = h
	// Set data directory for thumbnail disk cache
	h.SetDataDir(config.GetAppPaths(s.configDir, s.dataDir).Data)

	// Secrets manager backs the {security_id} rotating token (AI.md PART 11
	// "Security Reports") for both the security.txt Contact: line and the
	// /server/contact?security_id={id} mode switch.
	secretsMgr := s.secretsMgr
	if secretsMgr == nil {
		db := s.migrationMgr.GetAppDatabase()
		secretsMgr = secret.NewManager(db)
		if db != nil {
			s.secretsMgr = secretsMgr
		}
	}
	h.SetSecretsManager(secretsMgr)
	h.SetOwnerTokenAuditLogger(s.logger)
	// Set config directory so the PGP public key (/.well-known/pgp-key.asc) can
	// be served from {config_dir}/security/pgp.pub.asc per AI.md PART 12.
	h.SetConfigDir(s.configDir)
	metrics := s.metrics
	h.SetMetrics(metrics)
	if s.migrationMgr != nil {
		if err := metrics.SetPersistence(s.migrationMgr.GetAppDatabase()); err != nil {
			log.Printf("health: failed to restore request statistics: %v", err)
		}
	}

	// Wire real dependency probes for /server/healthz (AI.md PART 13): the
	// database ping and the scheduler running-state check.
	h.SetDatabase(s.migrationMgr.GetAppDatabase())
	h.SetOwnerTokenManager(s.tokenManager)
	h.SetOwnerTokenDelivery(func(w http.ResponseWriter, r *http.Request, _ string) {
		s.redirectOwnerTokenReveal(w, r, "", true, "")
	})
	h.SetOwnerTokenImportDelivery(func(w http.ResponseWriter, r *http.Request, _ string) {
		s.redirectOwnerTokenRevealTo(w, r, "", true, "", "/favorites")
	})
	if s.scheduler != nil {
		h.SetScheduler(s.scheduler)
	}

	// Prometheus labeled HTTP metrics per AI.md PART 20 (REQUIRED)
	s.router.Use(svcmetrics.AuthAttemptMiddleware)
	s.router.Use(svcmetrics.InstrumentMiddleware)
	// Keep saturation responses inside the statistics, access-log, and
	// Prometheus instrumentation already registered on the router.
	s.router.Use(s.activeRequestLimitMiddleware)
	if s.submitOnce != nil {
		s.router.Use(s.submitOnce.Middleware)
	}
	// Recover inside submission capture so panic responses are replayed exactly.
	s.router.Use(guaranteedRecoverer)

	// Tor hidden service request counter per AI.md PART 20
	s.router.Use(torRequestMetricMiddleware)
	s.router.Use(s.headRoutingMiddleware)

	// Maintenance mode middleware (applied globally, but allows admin access)

	s.registerStaticAssetRoutes()

	// Age verification endpoints (before middleware)
	s.router.Get("/age-verify", h.AgeVerifyPage)
	s.router.Post("/age-verify", h.AgeVerifySubmit)

	// Zero-JS site-banner dismissal per AI.md PART 16 "Site Banner"
	s.router.Post("/server/announcements/dismiss", h.AnnouncementDismiss)

	s.registerPublicMetadataRoutes(h)

	s.registerPWAAssetRoutes()
	// Debug endpoints (PART 6: only when --debug flag or DEBUG=true)
	s.registerDebugRoutes(s.router)

	// Internal loopback-only Tor control channel per AI.md PART 31 —
	// always registered, gated per-request by requireLoopback.
	s.registerTorControlRoutes(s.router)

	// OpenAPI/Swagger and GraphQL — canonical routes per AI.md PART 14.
	// Web UI pages: /server/docs/swagger  /server/docs/graphql
	// Versioned API: {api_version}/server/swagger  {api_version}/server/graphql
	// Unversioned aliases (same handler, no redirect): /api/swagger  /api/graphql
	apiBase := s.appConfig.APIBasePath()
	var server *handler.ServerHandler
	gql := graphql.NewGraphQLHandler(s.appConfig, s.engineMgr)
	gql.SetSearchRecorder(h.RecordRecentSearch)
	s.registerGraphQLReadOperations(h, gql)

	// Interactive documentation pages use the shared server-rendered shell.
	s.router.Get("/server/docs/swagger", func(w http.ResponseWriter, r *http.Request) { s.serverHandler.SwaggerDocsPage(w, r) })
	s.router.Get("/server/docs/graphql", func(w http.ResponseWriter, r *http.Request) { s.serverHandler.GraphQLDocsPage(w, r) })

	// Routes that require age verification (project-specific per PART 14)
	s.router.Group(func(r chi.Router) {
		// Age verification check comes second
		r.Use(h.AgeVerifyMiddleware)

		r.Get("/", h.HomePage)
		r.Get("/search", h.SearchPage)
		r.Get("/search.rss", h.SearchRSSFeed)
		r.Get("/search.atom", h.SearchAtomFeed)
		r.Get("/server/preferences", h.PreferencesPage)
		r.Get("/server/preferences/sync", h.PreferencesExport)
		r.Post("/server/preferences/sync", h.PreferencesSyncSave)
		r.Get("/server/preferences/sync/import", h.PreferencesImport)
		r.With(s.ownerTokenRevealMiddleware).Get("/server/preferences/tokens", h.OwnerTokensPage)
		r.Post("/server/preferences", h.PreferencesSave)
		r.Post("/server/preferences/token/restore", s.ownerTokenRestore)
		r.Post("/server/preferences/token/create", s.ownerTokenWebIssuePrimary)
		r.Post("/server/preferences/token/forget", s.ownerTokenWebForget)
		r.Post("/server/preferences/token/reveal", s.ownerTokenWebRevealPrimary)
		r.Post("/server/preferences/token/rotate", s.ownerTokenWebRotatePrimary)
		r.Post("/server/preferences/token/revoke", s.ownerTokenWebRevokePrimary)
		r.Post("/server/preferences/tokens", s.ownerTokenWebCreateLinked)
		r.Post("/server/preferences/tokens/{id}/reveal", s.ownerTokenWebRevealLinked)
		r.Post("/server/preferences/tokens/{id}/rotate", s.ownerTokenWebRotateLinked)
		r.Post("/server/preferences/tokens/{id}/update", s.ownerTokenWebUpdateLinked)
		r.Post("/server/preferences/tokens/{id}/revoke", s.ownerTokenWebRevokeLinked)
		r.With(s.ownerTokenRevealMiddlewareFor("/favorites")).Get("/favorites", h.FavoritesPage)
		r.Post("/favorites", h.FavoritesSave)
		r.Get("/favorites/export", h.FavoritesExport)
		r.Get("/favorites/import", h.FavoritesImportPage)
		r.Post("/favorites/import", h.FavoritesImport)
		// About/privacy are at /server/* per PART 14 Route Scopes
	})

	// Server routes per AI.md PART 14 (Route Scopes)
	server = handler.NewServerHandler(s.appConfig)
	server.SetDatabase(s.migrationMgr.GetAppDatabase())
	server.SetSecretsManager(secretsMgr)
	server.SetConfigDir(s.configDir)
	server.SetLogger(s.logger)
	s.emailService = email.NewEmailServiceAt(s.appConfig, s.configDir)
	server.SetEmailService(s.emailService)
	s.notifyDispatcher = notify.NewDispatcher(&s.appConfig.Server.Contact, paths.ProjectName, version.GetVersion(), s.appConfig.GetPublicURL())
	if s.logger != nil {
		s.notifyDispatcher.SetFailureLogger(func(event string, fields map[string]any) {
			s.logger.Warn(event, fields)
		})
	}
	server.SetNotifyDispatcher(s.notifyDispatcher)
	if s.scheduler != nil {
		s.scheduler.SetFailureNotifier(s.notifyScheduledTaskFailure)
	}
	s.serverHandler = server
	s.router.Route("/server", func(r chi.Router) {
		// Per AI.md PART 16 Standard Pages table: bare /server redirects to
		// /server/about (301, no shim/legacy handler duplication).
		r.Get("/", func(w http.ResponseWriter, req *http.Request) {
			http.Redirect(w, req, "/server/about", http.StatusMovedPermanently)
		})
		r.Get("/about", withPublicOfflineCache(server.AboutPage))
		r.Get("/privacy", server.PrivacyPage)
		r.Get("/dpo", withPublicOfflineCache(server.DPOPage))
		r.Get("/tracking.js", server.TrackingJavaScript)
		r.Get("/contact", server.ContactPage)
		r.Post("/contact", server.ContactPage)
		// Zero-JS cookie-consent flow per AI.md PART 12 — banner forms POST here
		r.Post("/consent", server.ConsentSubmit)
		// CCPA "Do Not Sell" opt-out toggle on /server/privacy (AI.md PART 12)
		r.Post("/ccpa", server.CCPASubmit)
		r.Get("/help", withPublicOfflineCache(server.HelpPage))
		r.Get("/help/mcp", withPublicOfflineCache(server.HelpMCPPage))
		r.Get("/terms", withPublicOfflineCache(server.TermsPage))
		r.Get("/security", withPublicOfflineCache(server.SecurityPage))
		r.Get("/security/policy", withPublicOfflineCache(server.SecurityPolicyPage))
		r.Get("/security/thanks", server.SecurityThanksPage)
		r.Get("/security/report/{tracking_id}", server.SecurityReportStatusPage)
	})

	s.registerAPIContractRoutes(h, server, gql, apiBase)

	// Custom 404 handler per AI.md PART 14
	s.router.NotFound(h.NotFoundHandler)
	s.router.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/server/tor/") {
			http.NotFound(w, r)
			return
		}
		methods := make([]string, 0, 7)
		for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead, http.MethodOptions} {
			if s.router.Match(chi.NewRouteContext(), method, r.URL.Path) {
				methods = append(methods, method)
			} else if method == http.MethodHead && s.router.Match(chi.NewRouteContext(), http.MethodGet, r.URL.Path) {
				methods = append(methods, method)
			}
		}
		if len(methods) > 0 {
			w.Header().Set("Allow", strings.Join(methods, ", "))
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			if strings.Contains(r.URL.Path, "/server/reports/") {
				handler.SendLocalizedError(w, r, handler.CodeMethodNotAllowed, "error.method_not_allowed")
				return
			}
			handler.SendNegotiatedLocalizedError(w, r, handler.CodeMethodNotAllowed, "error.method_not_allowed")
			return
		}
		h.RenderErrorPage(w, r, http.StatusMethodNotAllowed, "Method Not Allowed", handler.MsgMethodNotAllowed)
	})
	server.SetPathMatcher(func(path string) bool {
		for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead} {
			if s.router.Match(chi.NewRouteContext(), method, path) ||
				method == http.MethodHead && s.router.Match(chi.NewRouteContext(), http.MethodGet, path) {
				return true
			}
		}
		return false
	})
}

// registerGraphQLReadOperations reuses REST handlers to keep response shapes aligned.
func (s *Server) registerGraphQLReadOperations(h *handler.SearchHandler, gql *graphql.GraphQLHandler) {
	registerRead := func(name string, endpoint http.HandlerFunc) {
		gql.SetReadOperation(name, func(request *http.Request, args map[string]any) (string, error) {
			if name == "engineDetails" {
				routeContext := chi.NewRouteContext()
				engineName, _ := args["name"].(string)
				routeContext.URLParams.Add("name", engineName)
				request = request.WithContext(context.WithValue(request.Context(), chi.RouteCtxKey, routeContext))
			}
			if name == "searchBatch" {
				return graphql.CaptureJSONPost(endpoint, request, map[string]any{"queries": args["queries"]})
			}
			return graphql.CaptureResponse(endpoint, request)
		})
	}
	registerRead("engineHealth", h.APIEngineHealth)
	registerRead("engineDetails", h.APIEngineDetails)
	registerRead("searchBatch", h.BatchSearch)
	registerRead("stats", h.APIStats)
	registerRead("version", h.APIVersion)
	registerRead("healthz", h.APIHealthCheck)
	registerRead("serverAbout", func(w http.ResponseWriter, r *http.Request) { s.serverHandler.APIAbout(w, r) })
	registerRead("serverPrivacy", func(w http.ResponseWriter, r *http.Request) { s.serverHandler.APIPrivacy(w, r) })
	registerRead("serverDpo", func(w http.ResponseWriter, r *http.Request) { s.serverHandler.APIDPO(w, r) })
	registerRead("serverContact", func(w http.ResponseWriter, r *http.Request) { s.serverHandler.APIContact(w, r) })
	registerRead("serverHelp", func(w http.ResponseWriter, r *http.Request) { s.serverHandler.APIHelp(w, r) })
	registerRead("serverHelpMcp", func(w http.ResponseWriter, r *http.Request) { s.serverHandler.APIHelpMCP(w, r) })
	registerRead("serverTerms", func(w http.ResponseWriter, r *http.Request) { s.serverHandler.APITerms(w, r) })
	registerRead("serverSecurity", func(w http.ResponseWriter, r *http.Request) { s.serverHandler.APISecurity(w, r) })
	registerRead("serverSecurityPolicy", func(w http.ResponseWriter, r *http.Request) { s.serverHandler.APISecurityPolicy(w, r) })
	registerRead("serverSecurityThanks", func(w http.ResponseWriter, r *http.Request) { s.serverHandler.APISecurityThanks(w, r) })
	registerRead("openAPI", swagger.SpecHandler(s.appConfig))
}

func (s *Server) registerAPIContractRoutes(h *handler.SearchHandler, server *handler.ServerHandler, gql *graphql.GraphQLHandler, apiBase string) {
	metricsHandler := svcmetrics.ServiceHandler(s.appConfig, s.logger)
	mcpHandler := s.newMCPHandler()
	apiRoutes := apiroute.NewRegistry()
	apiHandlers := s.apiHandlerMap(h, server, gql, metricsHandler)
	apiHandlers["executeMCP"] = mcpHandler.ServeHTTP
	for _, definition := range apiroute.Definitions() {
		handlerFunc := apiHandlers[definition.OperationID]
		if handlerFunc == nil {
			panic(fmt.Errorf("missing API route handler for operation %q", definition.OperationID))
		}
		if err := apiRoutes.Add(apiroute.Route{Definition: definition, Handler: handlerFunc}); err != nil {
			panic(fmt.Errorf("register API route %q: %w", definition.OperationID, err))
		}
	}
	conditionEnabled := func(condition string) bool {
		switch condition {
		case "debug":
			return mode.IsDebugEnabled()
		case "server.metrics.enabled":
			return s.appConfig.Server.Metrics.Enabled
		case "server.metrics.root.enabled":
			return s.appConfig.Server.Metrics.Enabled && s.appConfig.Server.Metrics.Root.Enabled
		default:
			return false
		}
	}
	if err := apiRoutes.Mount(s.router, apiBase, conditionEnabled, handler.RouteResponseMiddleware); err != nil {
		panic(fmt.Errorf("mount API route registry: %w", err))
	}
	s.apiRoutes = apiRoutes
}

func (s *Server) apiHandlerMap(h *handler.SearchHandler, server *handler.ServerHandler, gql *graphql.GraphQLHandler, metrics http.HandlerFunc) map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{
		"searchVideos": h.APISearch, "batchSearch": h.BatchSearch,
		"listBangs": h.APIBangs, "autocompleteBangs": h.APIAutocomplete,
		"listEngines": h.APIEngines, "getEngineHealth": h.APIEngineHealth,
		"getEngineDetails": h.APIEngineDetails, "getServerStats": h.APIStats,
		"getServerVersion": h.APIVersion, "getServerHealth": h.APIHealthCheck,
		"getHomepageData": h.APIHomepage,
		"getServerAbout":  server.APIAbout, "getServerPrivacy": server.APIPrivacy, "getServerDPO": server.APIDPO,
		"checkServerToken": s.APIAuthCheck, "getServerContactForm": server.APIContact, "submitServerContact": server.APIContact,
		"getServerHelp": server.APIHelp, "getServerHelpMCP": server.APIHelpMCP,
		"getServerTerms": server.APITerms, "getServerSecurity": server.APISecurity,
		"getServerSecurityPolicy": server.APISecurityPolicy, "getServerSecurityThanks": server.APISecurityThanks,
		"submitBrowserReport": server.Reports,
		"proxyThumbnail":      h.ProxyThumbnail, "proxyVideo": h.ProxyVideo,
		"downloadCLIBinary": func(w http.ResponseWriter, r *http.Request) {
			if s.appConfig.CLI.BinaryDownload.RequireAuth {
				s.requireOperatorToken(http.HandlerFunc(h.CLIBinaryDownload)).ServeHTTP(w, r)
				return
			}
			h.CLIBinaryDownload(w, r)
		},
		"listFavorites": h.FavoritesAPIList, "addFavorite": h.FavoritesAPIAdd,
		"importFavorites": h.FavoritesImport, "removeFavorite": h.FavoritesAPIRemove,
		"clearFavorites": h.FavoritesAPIClear,
		"getPreferences": h.PreferencesAPIGet, "savePreferences": h.PreferencesAPISet,
		"exportPreferences": h.PreferencesExport, "importPreferences": h.PreferencesImport,
		"listOwnerTokens": s.ownerTokensAPIList, "createLinkedToken": s.ownerTokensAPICreate,
		"issuePrimaryOwnerToken": s.ownerTokensAPIIssuePrimary, "revealPrimaryToken": s.ownerTokensAPIRevealPrimary,
		"rotatePrimaryToken": s.ownerTokensAPIRotatePrimary, "revokePrimaryToken": s.ownerTokensAPIRevokePrimary, "revealLinkedToken": s.ownerTokensAPIRevealLinked,
		"rotateLinkedToken": s.ownerTokensAPIRotateLinked, "updateLinkedToken": s.ownerTokensAPIUpdateLinked,
		"revokeLinkedToken": s.ownerTokensAPIRevokeLinked,
		"getOpenAPISpec":    swagger.SpecHandler(s.appConfig), "executeGraphQL": gql.HandleGraphQLRequest, "executeGraphQLQuery": gql.HandleGraphQLRequest,
		"getMetrics": metrics, "getServiceMetrics": metrics,
		"getAPIRoot": h.Autodiscover, "autodiscover": h.Autodiscover,
	}
}

func (s *Server) newMCPHandler() http.Handler {
	return mcpserver.OriginMiddleware(s.appConfig, mcpserver.Handler(s.appConfig, s.router, s.isBearerOperatorToken, func(r *http.Request) bool {
		return s.bearerTokenKind(r) != ""
	}, func(r *http.Request, method string) bool {
		if s.isBearerOperatorToken(r) {
			return true
		}
		token, ok := bearerToken(strings.TrimSpace(r.Header.Get("Authorization")))
		if !ok || s.tokenManager == nil {
			return false
		}
		principal, err := s.tokenManager.ValidateOnly(r.Context(), token)
		if err != nil {
			return false
		}
		switch principal.Scope {
		case "global", "read-write":
			return true
		case "read":
			return method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
		default:
			return false
		}
	}))
}

func (s *Server) registerStaticAssetRoutes() {
	staticFS, _ := fs.Sub(embeddedFS, "static")
	s.router.Get("/locales/{lang}.json", i18n.LocaleJSONHandler().ServeHTTP)
	s.router.Get("/static/css/runtime.css", s.serveGeneratedStylesheet)
	s.router.Get("/static/css/swagger-theme.css", s.serveGeneratedStylesheet)
	s.router.Get("/static/css/graphql-theme.css", s.serveGeneratedStylesheet)
	s.router.Handle("/static/*", http.StripPrefix("/static/", http.FileServer(http.FS(staticFS))))
	s.router.Get("/branding/{asset}", s.serveBrandingAsset)
}

func (s *Server) registerPublicMetadataRoutes(h *handler.SearchHandler) {
	s.router.Get("/server/healthz", h.HealthCheck)
	s.router.Get("/server/healthz.json", h.HealthCheck)
	s.router.Get("/server/healthz.txt", h.HealthCheck)
	// The optional root health path maps directly to the same handler; it never redirects.
	if s.appConfig.Server.Healthz.Root.Enabled {
		s.router.Get("/healthz", h.HealthCheck)
	}
	s.router.Get("/robots.txt", h.RobotsTxt)
	s.router.Get("/sitemap.xml", h.SitemapXML)
	s.router.Get("/feed.xml", func(w http.ResponseWriter, r *http.Request) { h.PublicFeed(w, r, true) })
	s.router.Head("/feed.xml", func(w http.ResponseWriter, r *http.Request) { h.PublicFeed(w, r, true) })
	s.router.Get("/rss.xml", func(w http.ResponseWriter, r *http.Request) { h.PublicFeed(w, r, false) })
	s.router.Head("/rss.xml", func(w http.ResponseWriter, r *http.Request) { h.PublicFeed(w, r, false) })
	s.router.Get("/.well-known/security.txt", h.SecurityTxt)
	s.router.Get("/.well-known/pgp-key.asc", h.PGPKeyAsc)
	// Agent discovery is served at both its well-known path and root alias.
	s.router.Get("/.well-known/llms.txt", h.LlmsTxt)
	s.router.Get("/llms.txt", h.LlmsTxt)
	s.router.Get("/humans.txt", h.HumansTxt)
	s.router.Get("/favicon.ico", h.Favicon)
	s.router.Get("/apple-touch-icon.png", h.AppleTouchIcon)
}

func (s *Server) registerPWAAssetRoutes() {
	// Keep the service worker at the root so it can control the full application.
	s.router.Get("/sw.js", func(w http.ResponseWriter, r *http.Request) {
		data, err := embeddedFS.ReadFile("static/js/sw.js")
		if err != nil {
			http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.not_found"), http.StatusNotFound)
			return
		}
		swCache := "vidveil-cache-v" + version.Version + "-" + version.CommitID
		body := strings.Replace(string(data), "vidveil-cache-v1", swCache, 1)
		body = strings.ReplaceAll(body, "__ASSET_STAMP__", version.AssetStamp())
		w.Header().Set("Content-Type", "application/javascript")
		w.Header().Set("Service-Worker-Allowed", "/")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("ETag", `"`+version.AssetStamp()+`"`)
		_, _ = w.Write([]byte(body))
	})
	s.router.Get("/manifest.json", func(w http.ResponseWriter, r *http.Request) {
		data, err := embeddedFS.ReadFile("static/manifest.json")
		if err != nil {
			http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.not_found"), http.StatusNotFound)
			return
		}
		if s.brandingImages != nil && s.brandingImages.Has("favicon-192.png") {
			data = bytes.ReplaceAll(data, []byte("/static/icons/icon-192.png"), []byte("/branding/favicon-192.png"))
			data = bytes.ReplaceAll(data, []byte("/static/icons/icon-512.png"), []byte("/branding/favicon-512.png"))
		}
		w.Header().Set("Content-Type", "application/manifest+json")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("ETag", `"`+version.AssetStamp()+`"`)
		_, _ = w.Write(data)
	})
}

// requestStatsMiddleware maintains the public aggregate counters. Health and
// metrics scrapes are excluded from the request totals by the PART 13 contract.
func requestStatsMiddleware(metrics *handler.ServerMetrics) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if metrics == nil {
				next.ServeHTTP(w, r)
				return
			}
			metrics.IncrementActiveConnections()
			defer metrics.DecrementActiveConnections()
			path := strings.TrimSuffix(r.URL.Path, ".json")
			path = strings.TrimSuffix(path, ".txt")
			isHealth := path == "/healthz" || strings.HasSuffix(path, "/healthz")
			isMetrics := path == "/metrics" || strings.HasSuffix(path, "/metrics")
			if !isHealth && !isMetrics {
				metrics.IncrementRequests()
			}
			next.ServeHTTP(w, r)
		})
	}
}

func (s *Server) notifyScheduledTaskFailure(task scheduler.ScheduledTask, history scheduler.TaskHistory) {
	templateName := "scheduler_error"
	event := "admin.scheduler_error"
	vars := map[string]string{
		"task_name": task.Name,
		"error":     history.Error,
		"next_run":  task.NextRun.Format(time.RFC3339),
	}
	subject := "Scheduled task failed: " + task.Name

	switch task.ID {
	case "backup_daily", "backup_hourly":
		templateName = "backup_failed"
		event = "admin.backup_failed"
	case "ssl_renewal":
		templateName = "ssl_renewal_failed"
		event = "admin.ssl_renewal_failed"
		vars["fqdn"] = config.GetFQDN()
		vars["next_retry"] = task.NextRun.Format(time.RFC3339)
		if certInfo, err := s.sslCertificateInfo(); err == nil {
			vars["certificate_domain"] = certInfo.Domain
			vars["expires_in"] = fmt.Sprintf("%d", certInfo.DaysLeft)
			vars["expiry_date"] = certInfo.NotAfter.Format(time.RFC3339)
		}
	}

	body := fmt.Sprintf("Task: %s\nError: %s\nNext run: %s", task.Name, history.Error, task.NextRun.Format(time.RFC3339))
	if s.notifyDispatcher != nil {
		s.notifyDispatcher.Send(context.Background(), notify.RoleAdmin, notify.Payload{
			Event: event, Subject: subject, Body: body, Severity: notify.SeverityCritical,
		})
	}
	if s.emailService != nil && s.emailService.TransportAvailable() && s.appConfig.Server.Contact.Admin.Email != "" {
		if err := s.emailService.Send(templateName, s.appConfig.Server.Contact.Admin.Email, vars); err != nil && s.logger != nil {
			s.logger.Warn("scheduled task notification email failed", map[string]interface{}{
				"task_id": task.ID,
				"event":   event,
				"error":   err.Error(),
			})
		}
	}
}

func (s *Server) sslCertificateInfo() (*ssl.CertInfo, error) {
	provider, ok := s.tlsProvider.(interface {
		GetCertInfo() (*ssl.CertInfo, error)
	})
	if !ok {
		return nil, fmt.Errorf("certificate information is unavailable")
	}
	return provider.GetCertInfo()
}

// requireOperatorToken protects diagnostics with the configured server token.
// It compares fixed-length SHA-256 digests in constant time per AI.md PART 11.
func (s *Server) requireOperatorToken(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		cliRequest := strings.HasPrefix(r.UserAgent(), paths.ProjectName+"-cli/")
		deny := func(code, key, challenge string) {
			handler.SetBearerChallenge(w, challenge)
			authpad.Wait(start)
			handler.SendNegotiatedLocalizedError(w, r, code, key)
		}
		kind := s.bearerTokenKind(r)
		if kind == "owner" {
			if cliRequest {
				s.auditRejectedCLIToken(r)
				deny(handler.CodeUnauthorized, "error.unauthorized", "")
				return
			}
			deny(handler.CodeForbidden, "error.forbidden", "insufficient_scope")
			return
		}
		if kind != "operator" {
			challenge := ""
			header := strings.TrimSpace(r.Header.Get("Authorization"))
			if _, ok := bearerToken(header); ok && !cliRequest {
				challenge = "invalid_token"
			}
			if cliRequest {
				s.auditRejectedCLIToken(r)
			}
			deny(handler.CodeUnauthorized, handler.MsgUnauthorized, challenge)
			return
		}
		response := authpad.WrapResponse(w, start)
		next.ServeHTTP(response, r)
		response.Finish()
	})
}

func (s *Server) auditRejectedCLIToken(r *http.Request) {
	if s.logger == nil {
		return
	}
	tokenPrefixHash := ""
	if token, ok := bearerToken(strings.TrimSpace(r.Header.Get("Authorization"))); ok {
		if len(token) > 12 {
			token = token[:12]
		}
		digest := sha256.Sum256([]byte(token))
		tokenPrefixHash = fmt.Sprintf("%x", digest[:4])
	}
	s.logger.Audit("cli.token_rejected", tokenPrefixHash, "cli", urlvar.ResolveClientIP(r), "failure", map[string]interface{}{
		"token_prefix_sha256": tokenPrefixHash,
	})
}

func (s *Server) isBearerOperatorToken(r *http.Request) bool {
	value := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(value) < len("Bearer ") || !strings.EqualFold(value[:len("Bearer ")], "Bearer ") {
		return false
	}
	return s.matchesOperatorToken(strings.TrimSpace(value[len("Bearer "):]))
}

// bearerTokenKind validates the same operator and owner credentials accepted
// by the API. It does not update token-use metadata.
func (s *Server) bearerTokenKind(r *http.Request) string {
	provided, ok := bearerToken(strings.TrimSpace(r.Header.Get("Authorization")))
	if !ok {
		svcmetrics.RecordAuthAttempt(r, "operator_token", "failure")
		return ""
	}
	if s.matchesOperatorToken(provided) {
		svcmetrics.RecordAuthAttempt(r, "operator_token", "success")
		return "operator"
	}
	if s.tokenManager != nil {
		var err error
		if httputil.IsHeadRequest(r) {
			_, err = s.tokenManager.ValidateReadOnly(r.Context(), provided)
		} else {
			_, err = s.tokenManager.ValidateOnly(r.Context(), provided)
		}
		if err == nil {
			svcmetrics.RecordAuthAttempt(r, "owner_token", "success")
			return "owner"
		}
	}
	method := "operator_token"
	if strings.HasPrefix(provided, "own_") {
		method = "owner_token"
	}
	svcmetrics.RecordAuthAttempt(r, method, "failure")
	return ""
}

func (s *Server) matchesOperatorToken(providedToken string) bool {
	if providedToken == "" {
		return false
	}
	providedHash := sha256.Sum256([]byte(providedToken))
	configuredHash, configured := s.getOperatorTokenHash()
	return configured && subtle.ConstantTimeCompare(providedHash[:], configuredHash[:]) == 1
}

func (s *Server) APIAuthCheck(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	kind := s.bearerTokenKind(r)
	if kind == "" {
		handler.SetBearerChallenge(w, "")
		if header := strings.TrimSpace(r.Header.Get("Authorization")); strings.HasPrefix(strings.ToLower(header), "bearer ") && strings.TrimSpace(header[len("Bearer "):]) != "" {
			handler.SetBearerChallenge(w, "invalid_token")
		}
		handler.SendLocalizedError(w, r, handler.CodeUnauthorized, "error.unauthorized")
		return
	}
	handler.SendOK(w, map[string]string{"kind": kind})
}

// extractRequestToken accepts only the native Bearer credential form.
func extractRequestToken(r *http.Request) (string, bool) {
	if value := strings.TrimSpace(r.Header.Get("Authorization")); value != "" {
		return bearerToken(value)
	}
	return "", false
}

// RefreshOperatorTokenHash updates the digest after a config reload without
// retaining the raw operator token in request-auth state.
func (s *Server) RefreshOperatorTokenHash() {
	s.operatorTokenHashMu.Lock()
	defer s.operatorTokenHashMu.Unlock()
	s.operatorTokenHash = [sha256.Size]byte{}
	s.operatorTokenSet = false
	if s.appConfig == nil || !config.IsValidOperatorToken(s.appConfig.Server.Token) {
		return
	}
	s.operatorTokenHash = sha256.Sum256([]byte(s.appConfig.Server.Token))
	s.operatorTokenSet = true
}

// RotateCSRFSecretAfterOperatorTokenChange invalidates outstanding CSRF
// tokens after the operator credential is regenerated.
func (s *Server) RotateCSRFSecretAfterOperatorTokenChange(ctx context.Context) error {
	if s == nil || s.secretsMgr == nil {
		return fmt.Errorf("secret manager unavailable")
	}
	return s.secretsMgr.RotateImmediately(ctx, secret.CSRFTokenSecret)
}

// RefreshEncryptionKey applies the key from a live secrets.yml reload. The
// database fingerprint marker independently rejects writes from stale workers.
func (s *Server) RefreshEncryptionKey(key string) {
	if s != nil && s.tokenManager != nil && key != "" {
		s.tokenManager.SetEncryptionKey(key)
	}
}

func (s *Server) getOperatorTokenHash() ([sha256.Size]byte, bool) {
	s.operatorTokenHashMu.RLock()
	defer s.operatorTokenHashMu.RUnlock()
	return s.operatorTokenHash, s.operatorTokenSet
}

// bearerToken extracts a non-empty Bearer credential without accepting extra
// whitespace or additional authorization parameters.
func bearerToken(value string) (string, bool) {
	scheme, token, ok := strings.Cut(value, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" || strings.ContainsAny(token, " \t\r\n") {
		return "", false
	}
	return token, true
}

// ListenAndServe starts the HTTP server
func (s *Server) ListenAndServe(addr string) error {
	// Parse timeouts from config per AI.md PART 12
	readTimeout := parseDuration(s.appConfig.Server.Limits.ReadTimeout, 30*time.Second)
	writeTimeout := parseDuration(s.appConfig.Server.Limits.WriteTimeout, 30*time.Second)
	idleTimeout := parseDuration(s.appConfig.Server.Limits.IdleTimeout, 120*time.Second)

	srv := &http.Server{
		Addr:         addr,
		Handler:      s.router,
		ReadTimeout:  readTimeout,
		WriteTimeout: writeTimeout,
		IdleTimeout:  idleTimeout,
	}
	s.registerHTTPServer(srv)
	listener, err := netutil.ListenTCP(addr)
	if err != nil {
		return err
	}
	return srv.Serve(listener)
}

// Listen binds to the given address and returns the listener without accepting
// connections. Call Serve(l) after privilege drop.
// Per AI.md PART 23: bind privileged ports as root, then drop, then serve.
func (s *Server) Listen(addr string) (net.Listener, error) {
	return netutil.ListenTCP(addr)
}

// ServeOn serves HTTP requests on the given pre-bound listener.
// Per AI.md PART 23: called after privilege drop.
func (s *Server) ServeOn(listener net.Listener) error {
	readTimeout := parseDuration(s.appConfig.Server.Limits.ReadTimeout, 30*time.Second)
	writeTimeout := parseDuration(s.appConfig.Server.Limits.WriteTimeout, 30*time.Second)
	idleTimeout := parseDuration(s.appConfig.Server.Limits.IdleTimeout, 120*time.Second)

	srv := &http.Server{
		Handler:      s.router,
		ReadTimeout:  readTimeout,
		WriteTimeout: writeTimeout,
		IdleTimeout:  idleTimeout,
	}
	if marker, ok := listener.(interface{ IsI2PBackendListener() bool }); ok && marker.IsI2PBackendListener() {
		srv.ConnContext = func(ctx context.Context, _ net.Conn) context.Context {
			return context.WithValue(ctx, i2pBackendRequestKey{}, true)
		}
	}
	s.registerHTTPServer(srv)
	return srv.Serve(listener)
}

// Serve serves on the given listener (for Tor hidden service)
// Per AI.md PART 31: HTTP server serves on both TCP (clearnet) and Tor listener
func (s *Server) Serve(listener net.Listener) error {
	// Parse timeouts from config per AI.md PART 12
	readTimeout := parseDuration(s.appConfig.Server.Limits.ReadTimeout, 30*time.Second)
	writeTimeout := parseDuration(s.appConfig.Server.Limits.WriteTimeout, 30*time.Second)
	idleTimeout := parseDuration(s.appConfig.Server.Limits.IdleTimeout, 120*time.Second)

	torSrv := &http.Server{
		Handler:      s.router,
		ReadTimeout:  readTimeout,
		WriteTimeout: writeTimeout,
		IdleTimeout:  idleTimeout,
	}
	s.registerHTTPServer(torSrv)
	return torSrv.Serve(listener)
}

// SetSSLManager wires the TLS provider (ssl.SSLManager) used for HTTPS serving
// and ACME challenges per AI.md PART 15. Must be called before ServeTLSOn.
func (s *Server) SetSSLManager(p TLSProvider) {
	s.tlsProvider = p
}

// ServeTLSOn serves HTTPS on the pre-bound listener using the wired TLS provider.
// Per AI.md PART 15/23: bind privileged ports as root, drop, then serve TLS.
func (s *Server) ServeTLSOn(listener net.Listener) error {
	if s.tlsProvider == nil {
		return http.ErrServerClosed
	}
	readTimeout := parseDuration(s.appConfig.Server.Limits.ReadTimeout, 30*time.Second)
	writeTimeout := parseDuration(s.appConfig.Server.Limits.WriteTimeout, 30*time.Second)
	idleTimeout := parseDuration(s.appConfig.Server.Limits.IdleTimeout, 120*time.Second)

	srv := &http.Server{
		Handler:      s.router,
		TLSConfig:    s.tlsProvider.GetTLSConfig(),
		ReadTimeout:  readTimeout,
		WriteTimeout: writeTimeout,
		IdleTimeout:  idleTimeout,
	}
	s.registerHTTPServer(srv)
	// Empty cert/key: the certificate is served via TLSConfig.GetCertificate.
	return srv.ServeTLS(listener, "", "")
}

// ServeHTTPRedirectOn serves the ACME HTTP-01 challenge handler and redirects all
// other requests to HTTPS on the pre-bound HTTP listener. Used in dual-port mode
// (e.g. "80,443") per AI.md PART 15.
func (s *Server) ServeHTTPRedirectOn(listener net.Listener, httpsPort string) error {
	readTimeout := parseDuration(s.appConfig.Server.Limits.ReadTimeout, 30*time.Second)
	writeTimeout := parseDuration(s.appConfig.Server.Limits.WriteTimeout, 30*time.Second)
	idleTimeout := parseDuration(s.appConfig.Server.Limits.IdleTimeout, 120*time.Second)

	redirectSrv := &http.Server{
		Handler:      s.httpRedirectServerHandler(httpsPort),
		ReadTimeout:  readTimeout,
		WriteTimeout: writeTimeout,
		IdleTimeout:  idleTimeout,
	}
	s.registerHTTPServer(redirectSrv)
	return redirectSrv.Serve(listener)
}

func (s *Server) httpRedirectServerHandler(httpsPort string) http.Handler {
	observedRedirect := middleware.RequestID(s.securityHeadersMiddleware(requestStatsMiddleware(s.metrics)(requestLogMiddleware(
		svcmetrics.InstrumentMiddleware(s.activeRequestLimitMiddleware(s.httpRedirectHandler(httpsPort))),
	))))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if urlvar.IsTorRequest(r) {
			s.router.ServeHTTP(w, r)
			return
		}
		observedRedirect.ServeHTTP(w, r)
	})
}

func (s *Server) registerHTTPServer(server *http.Server) {
	s.serversMu.Lock()
	s.srv = server
	s.servers = append(s.servers, server)
	s.serversMu.Unlock()
}

// httpRedirectHandler routes ACME challenges to the TLS provider's HTTP handler
// and 301-redirects everything else to the HTTPS endpoint per AI.md PART 15.
func (s *Server) httpRedirectHandler(httpsPort string) http.Handler {
	var acme http.Handler
	if s.tlsProvider != nil {
		acme = s.tlsProvider.GetHTTPHandler()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if acme != nil && strings.HasPrefix(r.URL.Path, "/.well-known/acme-challenge/") {
			acme.ServeHTTP(w, r)
			return
		}
		if urlvar.IsTorRequest(r) {
			s.router.ServeHTTP(w, r)
			return
		}
		_, host, _ := urlvar.GlobalResolver().GetURLVars(r)
		target := "https://" + host
		if httpsPort != "" && httpsPort != "443" {
			target += ":" + httpsPort
		}
		target += r.URL.RequestURI()
		http.Redirect(w, r, target, http.StatusMovedPermanently)
	})
}

// parseBodySize parses size string like "10MB", "100KB" to bytes per AI.md PART 12
func parseBodySize(s string, defaultVal int64) int64 {
	if s == "" {
		return defaultVal
	}
	s = strings.TrimSpace(strings.ToUpper(s))
	var multiplier int64 = 1
	switch {
	case strings.HasSuffix(s, "GB"):
		multiplier = 1024 * 1024 * 1024
		s = strings.TrimSuffix(s, "GB")
	case strings.HasSuffix(s, "MB"):
		multiplier = 1024 * 1024
		s = strings.TrimSuffix(s, "MB")
	case strings.HasSuffix(s, "KB"):
		multiplier = 1024
		s = strings.TrimSuffix(s, "KB")
	case strings.HasSuffix(s, "B"):
		s = strings.TrimSuffix(s, "B")
	}
	val := int64(0)
	for _, c := range s {
		if c < '0' || c > '9' {
			return defaultVal
		}
		val = val*10 + int64(c-'0')
	}
	if val == 0 {
		return defaultVal
	}
	return val * multiplier
}

// parseDuration parses a duration string, returning the default if parsing fails
func parseDuration(s string, defaultVal time.Duration) time.Duration {
	if s == "" {
		return defaultVal
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return defaultVal
	}
	return d
}

// Shutdown gracefully shuts down the server
func (s *Server) Shutdown(ctx context.Context) error {
	var err error
	s.serversMu.Lock()
	servers := append([]*http.Server(nil), s.servers...)
	if len(servers) == 0 && s.srv != nil {
		servers = append(servers, s.srv)
	}
	s.serversMu.Unlock()
	if len(servers) > 0 {
		results := make(chan error, len(servers))
		for _, server := range servers {
			go func(server *http.Server) {
				results <- server.Shutdown(ctx)
			}(server)
		}
		for range servers {
			if shutdownErr := <-results; shutdownErr != nil && err == nil {
				err = shutdownErr
			}
		}
	}
	if s.brandingCancel != nil {
		s.brandingCancel()
		done := make(chan struct{})
		go func() { s.brandingRefreshWG.Wait(); close(done) }()
		select {
		case <-done:
		case <-ctx.Done():
			if err == nil {
				err = ctx.Err()
			}
		}
	}
	if s.tokenActionLimiter != nil {
		s.tokenActionLimiter.Stop()
	}
	if s.windowLimiter != nil {
		s.windowLimiter.Stop()
	}
	if s.metrics != nil {
		if flushErr := s.metrics.Close(); flushErr != nil && err == nil {
			err = fmt.Errorf("persist health request statistics: %w", flushErr)
		}
	}
	return err
}

// URLNormalizeMiddleware normalizes URLs for consistent routing per AI.md PART 16
// - Collapses repeated slashes and removes trailing slashes (except for root "/")
// - Redirects to the canonical URL if normalization changed the path: 301 for GET/HEAD, 308 for other methods
var slashRuns = regexp.MustCompile(`/{2,}`)

func URLNormalizeMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := slashRuns.ReplaceAllString(r.URL.Path, "/")
		r.URL.Path = path
		r.URL.RawPath = ""

		// Root path "/" stays as-is
		if path == "/" {
			next.ServeHTTP(w, r)
			return
		}

		// Remove trailing slash (canonical form: no trailing slash)
		if strings.HasSuffix(path, "/") {
			// Exception: explicit file requests (e.g., /dir/index.html)
			lastSlashIdx := strings.LastIndex(path, "/")
			if lastSlashIdx >= 0 && !strings.Contains(path[lastSlashIdx:], ".") {
				canonical := strings.TrimSuffix(path, "/")
				// Preserve query string
				if r.URL.RawQuery != "" {
					canonical += "?" + r.URL.RawQuery
				}
				status := http.StatusMovedPermanently
				if r.Method != http.MethodGet && r.Method != http.MethodHead {
					status = http.StatusPermanentRedirect
				}
				http.Redirect(w, r, canonical, status)
				return
			}
		}

		next.ServeHTTP(w, r)
	})
}

// ctxKeyAllowlisted is the context key used to flag a request as allowlisted.
type ctxKeyAllowlistType struct{}

var ctxKeyAllowlisted = ctxKeyAllowlistType{}

// isAllowlisted reports whether the request context carries the allowlisted flag.
func isAllowlisted(r *http.Request) bool {
	v, _ := r.Context().Value(ctxKeyAllowlisted).(bool)
	return v
}

// allowlistMiddleware sets the allowlisted context flag when the client IP matches
// a trusted CIDR in server.security.allowlist. Downstream middleware (blocklist,
// rate limit, geoip) must check isAllowlisted() and skip enforcement for flagged
// requests. Auth middleware IGNORES this flag — authentication is always required.
// Spec: AI.md PART 11
func (s *Server) allowlistMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entries := s.appConfig.Server.Security.Allowlist
		if len(entries) > 0 && !isI2PBackendRequest(r) {
			ip := extractClientIP(r)
			parsed := net.ParseIP(ip)
			if parsed != nil {
				for _, entry := range entries {
					cidr := entry.CIDR
					// Auto-expand bare IPs: IPv4 → /32, IPv6 → /128
					if !strings.Contains(cidr, "/") {
						if strings.Contains(cidr, ":") {
							cidr += "/128"
						} else {
							cidr += "/32"
						}
					}
					_, network, err := net.ParseCIDR(cidr)
					if err == nil && network.Contains(parsed) {
						ctx := r.Context()
						ctx = context.WithValue(ctx, ctxKeyAllowlisted, true)
						r = r.WithContext(ctx)
						break
					}
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// torRequestMetricMiddleware counts requests that arrived over the Tor hidden
// service listener. The counter carries no labels, so no client identifier is
// ever recorded.
// Spec: AI.md PART 20
func torRequestMetricMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if urlvar.IsTorRequest(r) {
			svcmetrics.RecordTorRequest()
		}
		next.ServeHTTP(w, r)
	})
}

// blocklistMiddleware checks the client IP against the configured IP/domain
// blocklist. Allowlisted IPs are exempt. Blocked IPs receive 403 Forbidden.
// Spec: AI.md PART 11
func (s *Server) blocklistMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Allowlisted IPs bypass blocklist per spec
		if isAllowlisted(r) {
			next.ServeHTTP(w, r)
			return
		}
		checker := s.ipBlocklist
		ip := extractClientIP(r)
		if !isI2PBackendRequest(r) && s.ipBlocks != nil && s.ipBlocks.IsBlocked(ip) {
			handler.SendNegotiatedLocalizedError(w, r, handler.CodeForbidden, "error.ip_blocked")
			return
		}
		if checker == nil || !s.appConfig.Server.Security.Blocklists.Enabled {
			next.ServeHTTP(w, r)
			return
		}
		blocked := ip != "" && checker.IsBlocked(ip)
		if requestChecker, ok := checker.(RequestDomainBlocklistChecker); ok && !blocked {
			blocked = requestChecker.IsRequestBlocked(r)
		}
		if blocked {
			policy := s.appConfig.Server.Security.Blocklists
			if policy.LogBlocked && s.logger != nil {
				s.logger.Security("blocklist.blocked", ip, map[string]interface{}{"method": r.Method, "route": r.URL.Path})
			}
			if policy.Action == "drop" {
				if hijacker, ok := w.(http.Hijacker); ok {
					if connection, _, err := hijacker.Hijack(); err == nil {
						_ = connection.Close()
						return
					}
				}
			}
			message := policy.RejectMessage
			if message == "" {
				message = i18n.Translate(i18n.DetectLocale(r), "error.forbidden")
			}
			handler.SendConfiguredError(w, r, handler.CodeForbidden, message)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func requestFloodClass(r *http.Request) string {
	p := strings.ToLower(strings.TrimSuffix(r.URL.Path, ".txt"))
	if strings.HasSuffix(p, "/healthz") || strings.HasSuffix(p, "/health") || p == "/healthz" {
		return "health"
	}
	if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch || r.Method == http.MethodDelete {
		return "write"
	}
	return "read"
}

func (s *Server) recordFloodRequest(r *http.Request) bool {
	if isAllowlisted(r) || mcpserver.IsInternalDispatch(r.Context()) {
		return false
	}
	ip := extractClientIP(r)
	if isI2PBackendRequest(r) {
		ip = "i2p:global"
	}
	if ip == "" {
		return false
	}
	cfg := s.appConfig.Server.Security.AbuseDetection
	window, err := time.ParseDuration(cfg.RequestFlood.Window)
	if err != nil || window <= 0 {
		window = time.Minute
	}
	multiplier := cfg.RequestFlood.Multiplier
	if multiplier <= 0 {
		multiplier = 10
	}
	class := requestFloodClass(r)
	now := time.Now()
	s.floodMu.Lock()
	requests := s.floodRequests[ip]
	cutoff := now.Add(-window)
	kept := requests[:0]
	counts := map[string]int{}
	for _, item := range requests {
		if item.at.After(cutoff) {
			kept = append(kept, item)
			counts[item.class]++
		}
	}
	kept = append(kept, floodRequestRecord{at: now, class: class})
	counts[class]++
	s.floodRequests[ip] = kept
	if triggered, ok := s.floodTriggered[ip]; ok && triggered.After(cutoff) {
		s.floodMu.Unlock()
		return false
	}
	for key, at := range s.floodTriggered {
		if !at.After(cutoff) {
			delete(s.floodTriggered, key)
		}
	}
	for key, items := range s.floodRequests {
		if len(items) == 0 || items[len(items)-1].at.Before(cutoff) {
			delete(s.floodRequests, key)
		}
	}
	globalBurst := s.appConfig.Server.RateLimit.GlobalBurst
	if globalBurst <= 0 {
		globalBurst = 240
	}
	limits := map[string]int{"read": s.appConfig.Server.RateLimit.Read.Requests, "write": s.appConfig.Server.RateLimit.Write.Requests, "health": s.appConfig.Server.RateLimit.Health.Requests}
	defaults := map[string]int{"read": 120, "write": 10, "health": 120}
	for name := range limits {
		if limits[name] <= 0 {
			limits[name] = defaults[name]
		}
	}
	detected := len(kept) > multiplier*globalBurst
	if counts[class] > multiplier*limits[class] {
		detected = true
	}
	if detected {
		s.floodTriggered[ip] = now
	}
	s.floodMu.Unlock()
	return detected
}

func (s *Server) handleRequestFlood(r *http.Request) bool {
	ip := extractClientIP(r)
	if isI2PBackendRequest(r) {
		ip = "i2p:global"
	}
	cfg := s.appConfig.Server.Security.AbuseDetection
	duration, err := time.ParseDuration(cfg.RequestFlood.BlockDuration)
	if err != nil || duration <= 0 {
		duration = time.Hour
	}
	blocked := false
	if isI2PBackendRequest(r) {
		blocked = true
	} else if cfg.AutoBlockIP && s.ipBlocks != nil {
		if err := s.ipBlocks.AddTemporary(r.Context(), ip, "request flood", duration, 1); err != nil {
			if s.logger != nil {
				s.logger.Warn("automatic IP block failed", map[string]interface{}{"error": err.Error()})
			}
		} else {
			blocked = true
		}
	}
	details := map[string]interface{}{"ip": ip, "path": r.URL.Path, "class": requestFloodClass(r), "window": cfg.RequestFlood.Window, "multiplier": cfg.RequestFlood.Multiplier}
	if s.logger != nil {
		subjectType := "ip"
		if isI2PBackendRequest(r) {
			subjectType = "i2p"
		}
		s.logger.Audit("abuse.request_flood", "", subjectType, ip, "success", details)
	}
	event, shouldSendSecurityAlert := requestFloodEmailEvent(cfg.AutoAlert, blocked, s.appConfig.Server.Notifications.Email.Events)
	if shouldSendSecurityAlert && s.emailService != nil && s.emailService.TransportAvailable() {
		to := s.appConfig.Server.Contact.Security.Email
		if to == "" {
			to = s.appConfig.Server.Contact.Admin.Email
		}
		if to != "" {
			go func() {
				if err := s.emailService.Send("security_alert", to, map[string]string{"event": event, "ip": ip, "details": fmt.Sprintf("Class %s exceeded %dx its limit within %s; temporary block applied: %t", details["class"], cfg.RequestFlood.Multiplier, cfg.RequestFlood.Window, blocked)}); err != nil && s.logger != nil {
					s.logger.Warn("request flood alert email failed", map[string]interface{}{"error": err.Error()})
				}
			}()
		}
	}
	return blocked
}

func requestFloodEmailEvent(autoAlert, blocked bool, events config.EmailEventsConfig) (string, bool) {
	shouldSend := autoAlert || (blocked && events.IPBlocked)
	event := "Request flood detected"
	if blocked && (!autoAlert || !events.SecurityAlert) {
		event = "IP blocked"
	}
	return event, shouldSend
}

// geoIPMiddleware enforces country blocking per server.geoip.deny_countries /
// server.geoip.allow_countries config. Allowlisted IPs are exempt. Private/
// internal IPs are never blocked (handled by GeoIPService.IsBlocked).
// Spec: AI.md PART 19
func (s *Server) geoIPMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Allowlisted IPs bypass country blocking per spec
		if isAllowlisted(r) {
			next.ServeHTTP(w, r)
			return
		}
		blocker := s.geoIPBlocker
		if blocker == nil {
			next.ServeHTTP(w, r)
			return
		}
		policy := s.appConfig.Server.GeoIP
		if len(s.appConfig.Server.GeoIP.DenyCountries) == 0 &&
			len(s.appConfig.Server.GeoIP.AllowCountries) == 0 &&
			policy.UnknownBehavior != "deny" && policy.TorBehavior != "deny" {
			next.ServeHTTP(w, r)
			return
		}
		ip := extractClientIP(r)
		blocked := false
		if ip != "" {
			if requestBlocker, ok := blocker.(GeoIPRequestBlocker); ok {
				blocked = requestBlocker.IsBlockedForRequest(ip, urlvar.IsTorRequest(r))
			} else {
				blocked = blocker.IsBlocked(ip)
			}
		}
		if blocked {
			handler.SendNegotiatedLocalizedError(w, r, handler.CodeForbidden, "error.country_blocked")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// extractClientIP returns the resolved client IP per AI.md PART 12 "Client IP
// Detection" — proxy headers only honored when the immediate peer passes the
// trusted_proxies gate, otherwise falls back to the raw TCP peer.
func extractClientIP(r *http.Request) string {
	return urlvar.ResolveClientIP(r)
}

// secFetchValidationMiddleware validates Sec-Fetch-* request headers on frontend
// routes per AI.md PART 11. Validation is "present-and-bad reject only": absent
// headers are treated as a legacy-browser pass-through.
//
// Rules per PART 11:
//   - Sec-Fetch-Site: reject cross-site on frontend POST/PUT/PATCH/DELETE without Bearer token.
//   - Sec-Fetch-Mode: backend API requests bypass frontend Sec-Fetch validation.
//   - Sec-Fetch-Dest: reject iframe on endpoints not in frame-ancestors allow-list.
func secFetchValidationMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") || isMCPPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		// Sec-Fetch-Site: block cross-site state-changing requests without Bearer auth
		site := r.Header.Get("Sec-Fetch-Site")
		if site == "cross-site" {
			switch r.Method {
			case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
				// Allow Bearer requests — they are not authenticated by ambient cookies.
				if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
					handler.SendNegotiatedLocalizedError(w, r, handler.CodeForbidden, "error.cross_site_blocked")
					return
				}
			}
		}

		// Sec-Fetch-Mode: block navigate fetches to /api/* — indicates unintended top-level nav
		mode := r.Header.Get("Sec-Fetch-Mode")
		if mode == "navigate" && strings.HasPrefix(r.URL.Path, "/api/") {
			handler.SendNegotiatedLocalizedError(w, r, handler.CodeForbidden, "error.api_navigation_blocked")
			return
		}

		next.ServeHTTP(w, r)
	})
}
