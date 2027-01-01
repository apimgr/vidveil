// SPDX-License-Identifier: MIT
package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"embed"
	"encoding/base64"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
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
	"github.com/apimgr/vidveil/src/common/servertiming"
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
	geoipservice "github.com/apimgr/vidveil/src/server/service/geoip"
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

type geoIPLogLookup interface {
	Lookup(ip string) *geoipservice.GeoIPResult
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
	appConfig                    *config.AppConfig
	configDir                    string
	dataDir                      string
	engineMgr                    *engine.EngineManager
	schemaMgr                    DatabaseProvider
	scheduler                    *scheduler.Scheduler
	logger                       *logging.AppLogger
	router                       *chi.Mux
	apiRoutes                    *apiroute.Registry
	requestClassRoutes           []apiroute.Route
	srv                          *http.Server
	windowLimiter                *ratelimit.WindowLimiter
	tokenActionLimiter           *ratelimit.RateLimiter
	searchHandler                *handler.SearchHandler
	submitOnce                   *SubmitOnceStore
	metrics                      *handler.ServerMetrics
	serverHandler                *handler.ServerHandler
	emailService                 *email.EmailService
	activeRequests               atomic.Int64
	maxActiveRequests            atomic.Int64
	transferMu                   sync.Mutex
	transferCounts               map[string]int
	databaseDegradedNotified     atomic.Bool
	databaseDegradedEmailSent    atomic.Bool
	databaseDegradedLastNotified atomic.Int64
	notifyDispatcher             *notify.Dispatcher
	brandingImages               *branding.ImageCache
	brandingCtx                  context.Context
	brandingCancel               context.CancelFunc
	brandingRefreshWG            sync.WaitGroup
	databaseMonitor              alertcheck.DatabaseMonitor
	diskMonitor                  alertcheck.DiskMonitor
	scheduledFailureEmailMu      sync.Mutex
	scheduledFailureEmailAt      map[string]time.Time
	serversMu                    sync.Mutex
	servers                      []*http.Server
	reloadableListeners          []*reloadableHTTPListener
	// stored for Onion-Location middleware
	torSvc handler.TorStatusChecker
	// internal loopback-only Tor control channel per AI.md PART 31
	torControl TorControl
	// geoip for country blocking middleware per AI.md PART 19
	geoIPBlocker   GeoIPBlocker
	geoIPLogLookup geoIPLogLookup
	geoIPCache     geoIPCacheMetadataProvider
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

// DatabaseProvider exposes the transaction-aware database to the server.
type DatabaseProvider interface {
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
func NewServer(appConfig *config.AppConfig, configDir, dataDir string, engineMgr *engine.EngineManager, schemaMgr DatabaseProvider, sched *scheduler.Scheduler, logger *logging.AppLogger) *Server {
	s := newServerState(appConfig, configDir, dataDir, engineMgr, schemaMgr, sched, logger)
	s.ApplyDebugSettings()
	s.maxActiveRequests.Store(int64(config.EffectiveMaxActiveRequests(appConfig.Server.Limits.MaxActiveRequests)))
	s.initializeServerDatabaseSecrets()
	s.configureServerRateLimiters()
	s.initializeBrandingImageCache()
	s.startBrandingImageRefresh()
	s.registerBuiltInServerTasks()
	s.RefreshOperatorTokenHash()
	urlvar.GlobalResolver().SetConfig(urlvar.URLVarsConfigFromAppConfig(appConfig))
	urlvar.GlobalResolver().SetAppConfig(appConfig)
	if s.logger != nil {
		urlvar.GlobalResolver().SetLogger(func(format string, args ...interface{}) {
			s.logger.Warn(fmt.Sprintf(format, args...), nil)
		})
	}
	s.setupMiddleware()
	s.setupRoutes()
	return s
}

func newServerState(appConfig *config.AppConfig, configDir, dataDir string, engineMgr *engine.EngineManager, schemaMgr DatabaseProvider, sched *scheduler.Scheduler, logger *logging.AppLogger) *Server {
	if len(appConfig.Server.I18N.AvailableLanguages) > 0 {
		i18n.GlobalTranslator().SetLocaleConfig(appConfig.Server.I18N.AvailableLanguages, appConfig.Server.I18N.DefaultLanguage)
	}
	// Set templates filesystem for handlers
	handler.SetTemplatesFS(embeddedFS)

	s := &Server{
		appConfig:          appConfig,
		configDir:          configDir,
		dataDir:            dataDir,
		engineMgr:          engineMgr,
		schemaMgr:          schemaMgr,
		scheduler:          sched,
		logger:             logger,
		router:             chi.NewRouter(),
		floodRequests:      make(map[string][]floodRequestRecord),
		floodTriggered:     make(map[string]time.Time),
		metrics:            handler.NewMetrics(appConfig, engineMgr),
		tokenActionLimiter: ratelimit.NewRateLimiter(true, 10, 15*60),
		submitOnce:         NewSubmitOnceStore(appConfig.Server.Session.CookieName),
	}
	return s
}

func (s *Server) initializeServerDatabaseSecrets() {
	if s.schemaMgr == nil {
		return
	}
	if db := s.schemaMgr.GetAppDatabase(); db != nil {
		s.secretsMgr = secret.NewManager(db)
	}
}

func (s *Server) configureServerRateLimiters() {
	var counterDB *database.AppDatabase
	if s.schemaMgr != nil {
		counterDB = s.schemaMgr.GetAppDatabase()
	}
	s.windowLimiter = ratelimit.NewWindowLimiter(counterDB, s.appConfig.Server.RateLimit, s.appConfig.Server.Cache, func(r *http.Request) (string, string) {
		clientIP := urlvar.ClientLogLabel(r)
		identity := clientIP
		if isI2PBackendRequest(r) {
			identity = "i2p:global"
			clientIP = identity
		} else if urlvar.IsTorRequest(r) {
			identity = urlvar.TorClientLabel(r)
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
	s.windowLimiter.SetReportLimits(s.appConfig.Web.Reports.RateLimitPerMinute, s.appConfig.Web.Reports.RateLimitPerIPBurst)
	s.windowLimiter.SetLogger(s.logger)
	s.tokenActionLimiter.SetAllowFunc(func(identity string) bool { return s.windowLimiter.AllowStrict(identity) })
}

func (s *Server) initializeBrandingImageCache() {
	s.brandingImages = branding.NewImageCache(config.GetAppPaths(s.configDir, s.dataDir).Data, branding.ImageSources{
		Logo:    s.appConfig.Server.Branding.Logo,
		Favicon: s.appConfig.Server.Branding.Favicon,
		OGImage: s.appConfig.Server.SEO.OGImage,
	})
	if defaultOG, err := embeddedFS.ReadFile("static/icons/icon-512.png"); err != nil {
		log.Printf("branding default OpenGraph image could not be read")
	} else if err := s.brandingImages.SeedDefaultOG(defaultOG); err != nil {
		log.Printf("branding default OpenGraph image could not be cached")
	}
}

func (s *Server) startBrandingImageRefresh() {
	brandingCtx, brandingCancel := context.WithCancel(context.Background())
	s.brandingCtx = brandingCtx
	s.brandingCancel = brandingCancel
	s.brandingRefreshWG.Add(1)
	go func() {
		defer s.brandingRefreshWG.Done()
		refresh := func() {
			if err := s.RefreshBrandingImages(brandingCtx); err != nil && brandingCtx.Err() == nil {
				log.Printf("branding image refresh failed")
			}
		}
		refresh()
		ticker := time.NewTicker(24 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-brandingCtx.Done():
				return
			case <-ticker.C:
				refresh()
			}
		}
	}()
}

func (s *Server) registerBuiltInServerTasks() {
	if s.scheduler != nil {
		s.registerDatabaseCheckTask()
		s.registerDiskCheckTask()
		s.registerSecurityCleanupTask()
		s.registerCSRFSecretRotationTask()
	}
}

func (s *Server) registerDatabaseCheckTask() {
	sched := s.scheduler
	databaseSchedule := s.appConfig.Server.Schedule.Tasks["database_check"].Schedule
	if databaseSchedule == "" {
		databaseSchedule = "@every 1m"
	}
	if err := sched.RegisterTask("database_check", "Database Connection Check", "Probe the database and notify after consecutive failures", databaseSchedule, func(ctx context.Context) error {
		return s.runDatabaseCheck(ctx)
	}); err != nil {
		if s.logger != nil {
			s.logger.Error("database check task registration failed", map[string]interface{}{"error": err.Error()})
		}
	} else if !s.appConfig.Server.Notifications.DatabaseError.Enabled {
		if err := sched.DisableTask("database_check"); err != nil {
			if s.logger != nil {
				s.logger.Error("database check task disable failed", map[string]interface{}{"error": err.Error()})
			}
		}
	}
}

func (s *Server) registerDiskCheckTask() {
	sched := s.scheduler
	diskSchedule := s.appConfig.Server.Schedule.Tasks["disk_check"].Schedule
	if diskSchedule == "" {
		diskSchedule = "@every 5m"
	}
	if err := sched.RegisterTask("disk_check", "Disk Space Check", "Check data, log, and backup filesystem usage", diskSchedule, func(ctx context.Context) error {
		return s.runDiskCheck(ctx)
	}); err != nil {
		if s.logger != nil {
			s.logger.Error("disk check task registration failed", map[string]interface{}{"error": err.Error()})
		}
	} else if !s.appConfig.Server.Notifications.DiskLow.Enabled {
		if err := sched.DisableTask("disk_check"); err != nil {
			if s.logger != nil {
				s.logger.Error("disk check task disable failed", map[string]interface{}{"error": err.Error()})
			}
		}
	}
}

func (s *Server) registerSecurityCleanupTask() {
	sched := s.scheduler
	configDir := s.configDir
	cleanupSchedule := s.appConfig.Server.Schedule.Tasks["security_cleanup"].Schedule
	if cleanupSchedule == "" {
		cleanupSchedule = "30 3 * * *"
	}
	if err := sched.RegisterTask("security_cleanup", "Security Report Cleanup", "Delete expired reports and old audit mirror rows", cleanupSchedule, func(ctx context.Context) error {
		if _, err := pgp.CleanupRetiredPrivateKey(configDir, time.Now().UTC()); err != nil {
			return err
		}
		if s.schemaMgr == nil || s.schemaMgr.GetAppDatabase() == nil {
			return nil
		}
		if _, err := secret.RetirePreviousEncryptionKey(ctx, s.schemaMgr.GetAppDatabase(), time.Now().UTC()); err != nil {
			return err
		}
		if _, err := secret.RetireExpiredPreviousSecrets(ctx, s.schemaMgr.GetAppDatabase(), time.Now().UTC()); err != nil {
			return err
		}
		deleted, err := secreport.CleanupClosedReports(ctx, s.schemaMgr.GetAppDatabase(), s.appConfig.Server.Security.Reports.RetentionDays, time.Now().UTC())
		if err == nil && deleted > 0 {
			log.Printf("deleted %d expired security reports", deleted)
		}
		if err != nil {
			return err
		}
		db := s.schemaMgr.GetAppDatabase()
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
}

func (s *Server) registerCSRFSecretRotationTask() {
	sched := s.scheduler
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
	if s.schemaMgr != nil && s.schemaMgr.GetAppDatabase() != nil && s.schemaMgr.GetAppDatabase().RemoteFallbackActive(ctx) {
		return nil
	}
	var probeErr error
	if s.schemaMgr == nil || s.schemaMgr.GetAppDatabase() == nil {
		probeErr = fmt.Errorf("database handle is unavailable")
	} else {
		probeErr = s.schemaMgr.GetAppDatabase().Read(ctx, func(readCtx context.Context, readDB dbstore.Reader) error {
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

func (s *Server) handleDatabaseMirrorLifecycle(event string, details map[string]interface{}) {
	if s == nil {
		return
	}
	since, _ := details["since"].(string)
	errorText, _ := details["error"].(string)
	if errorText == "" {
		errorText = "remote database connection failed"
	}
	errorText = safeNotificationText(errorText)
	switch event {
	case "db.degraded", "db.degraded_repeat":
		s.handleDatabaseMirrorDegraded(event, since, errorText)
	case "db.recovered":
		s.handleDatabaseMirrorRecovered(details)
	}
}

func (s *Server) handleDatabaseMirrorDegraded(event, since, errorText string) {
	message := fmt.Sprintf("Database degraded: the remote database is unreachable (%s); running from the local SQLite mirror. Fix the remote database now: writes are kept locally and synced when it returns.", errorText)
	log.Printf("%s", message)
	if s.logger != nil {
		s.logger.Error(message, map[string]interface{}{"event": event, "since": since, "error": errorText})
	}
	if s.appConfig == nil || !s.appConfig.Server.Notifications.DatabaseError.Enabled {
		return
	}
	if event == "db.degraded" {
		s.notifyDatabaseMirrorDegraded(message, since, errorText)
		return
	}
	s.notifyDatabaseMirrorDegradedRepeat(message, since, errorText)
}

func (s *Server) notifyDatabaseMirrorDegraded(message, since, errorText string) {
	if s.databaseDegradedNotified.CompareAndSwap(false, true) && s.notifyDispatcher != nil {
		s.notifyDispatcher.Send(context.Background(), notify.RoleAdmin, notify.Payload{
			Event: "admin.database_error", Subject: "Database connection problem", Body: message, Severity: notify.SeverityCritical,
		})
	}
	if s.databaseDegradedLastNotified.Load() == 0 {
		s.databaseDegradedLastNotified.CompareAndSwap(0, time.Now().UTC().Unix())
	}
	if s.emailService == nil || !s.emailService.TransportAvailable() || s.appConfig.Server.Contact.Admin.Email == "" || !s.databaseDegradedEmailSent.CompareAndSwap(false, true) {
		return
	}
	if err := s.emailService.Send("database_error", s.appConfig.Server.Contact.Admin.Email, map[string]string{"since": since, "error": errorText}); err != nil {
		s.databaseDegradedEmailSent.Store(false)
		if s.logger != nil {
			s.logger.Warn("database problem notification email failed", map[string]interface{}{"error": err.Error()})
		}
	}
}

func (s *Server) notifyDatabaseMirrorDegradedRepeat(message, since, errorText string) {
	repeat := parseDuration(s.appConfig.Server.Notifications.DatabaseError.Repeat, 24*time.Hour)
	now := time.Now().UTC().Unix()
	last := s.databaseDegradedLastNotified.Load()
	if last != 0 && now-last < int64(repeat/time.Second) {
		return
	}
	s.databaseDegradedLastNotified.Store(now)
	if s.notifyDispatcher != nil {
		s.notifyDispatcher.Send(context.Background(), notify.RoleAdmin, notify.Payload{
			Event: "admin.database_error", Subject: "Database connection problem", Body: message, Severity: notify.SeverityCritical,
		})
	}
	if s.emailService != nil && s.emailService.TransportAvailable() && s.appConfig.Server.Contact.Admin.Email != "" {
		if err := s.emailService.Send("database_error", s.appConfig.Server.Contact.Admin.Email, map[string]string{"since": since, "error": errorText}); err != nil && s.logger != nil {
			s.logger.Warn("database problem notification email failed", map[string]interface{}{"error": err.Error()})
		}
	}
}

func (s *Server) handleDatabaseMirrorRecovered(details map[string]interface{}) {
	s.databaseDegradedNotified.Store(false)
	s.databaseDegradedEmailSent.Store(false)
	s.databaseDegradedLastNotified.Store(0)
	if s.logger != nil {
		s.logger.Info("Database connection recovered, mirror synced", details)
	}
	if s.appConfig == nil || !s.appConfig.Server.Notifications.DatabaseError.Enabled {
		return
	}
	variables := map[string]string{
		"duration":  stringField(details, "duration"),
		"replayed":  fmt.Sprint(details["replayed_writes"]),
		"conflicts": fmt.Sprint(details["conflicts"]),
	}
	if s.notifyDispatcher != nil {
		s.notifyDispatcher.Send(context.Background(), notify.RoleAdmin, notify.Payload{
			Event: "admin.database_recovered", Subject: "Database recovered", Body: fmt.Sprintf("The remote database is back and the local mirror is synchronized after %s. Replayed writes: %s. Conflicts (remote values kept): %s.", variables["duration"], variables["replayed"], variables["conflicts"]), Severity: notify.SeverityInfo,
		})
	}
	if s.emailService != nil && s.emailService.TransportAvailable() && s.appConfig.Server.Contact.Admin.Email != "" {
		if err := s.emailService.Send("database_recovered", s.appConfig.Server.Contact.Admin.Email, variables); err != nil && s.logger != nil {
			s.logger.Warn("database recovery notification email failed", map[string]interface{}{"error": err.Error()})
		}
	}
}

func stringField(values map[string]interface{}, key string) string {
	value, _ := values[key].(string)
	return value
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
	return safeNotificationText(err.Error())
}

func safeNotificationText(message string) string {
	fields := logging.SanitizeLogFields(map[string]interface{}{"error": message})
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
		if available && s.schemaMgr != nil && s.schemaMgr.GetAppDatabase() != nil {
			s.schemaMgr.GetAppDatabase().SetMirrorLifecycleHandler(s.handleDatabaseMirrorLifecycle)
		}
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

// NotifySSLRenewed records a successful certificate renewal and sends its
// optional operator email when the configured event switch is enabled.
func (s *Server) NotifySSLRenewed(domain string, validUntil time.Time) {
	if s.appConfig == nil {
		return
	}
	if s.logger != nil {
		s.logger.Info("SSL certificate renewed", map[string]interface{}{
			"certificate_domain": domain,
			"valid_until":        validUntil.UTC().Format(time.RFC3339),
		})
	}
	if s.emailService == nil || !s.emailService.TransportAvailable() || s.appConfig.Server.Contact.Admin.Email == "" {
		return
	}
	validUntilText := i18n.FormatTimeInZone(validUntil, s.appConfig.Server.I18N.DefaultLanguage, s.appConfig.Server.Schedule.Timezone)
	if err := s.emailService.Send("ssl_renewed", s.appConfig.Server.Contact.Admin.Email, map[string]string{
		"certificate_domain": domain,
		"valid_until":        validUntilText,
	}); err != nil && s.logger != nil {
		s.logger.Warn("SSL renewal notification email failed", map[string]interface{}{"error": err.Error()})
	}
}

// NotifyIPBlocked records a configured permanent IP block and sends its optional operator alert.
func (s *Server) NotifyIPBlocked(cidr, reason string) {
	if s.appConfig == nil {
		return
	}
	if strings.TrimSpace(reason) == "" {
		reason = "configured permanent block"
	}
	details := map[string]interface{}{"ip": cidr, "reason": reason, "duration": "permanent", "source": "config"}
	if s.logger != nil {
		s.logger.Warn("IP blocked", details)
		s.logger.Audit("security.ip_blocked", "", "system", "", "success", details)
	}
	if s.emailService == nil || !s.emailService.TransportAvailable() || s.appConfig.Server.Contact.Admin.Email == "" {
		return
	}
	if err := s.emailService.Send("security_alert", s.appConfig.Server.Contact.Admin.Email, map[string]string{
		"event":   "IP blocked",
		"ip":      cidr,
		"details": reason,
	}); err != nil && s.logger != nil {
		s.logger.Warn("IP block notification email failed", map[string]interface{}{"error": err.Error(), "ip": cidr})
	}
}

// NotifyIPUnblocked records removal of a configured permanent IP block.
func (s *Server) NotifyIPUnblocked(cidr, reason string) {
	if s.appConfig == nil {
		return
	}
	if strings.TrimSpace(reason) == "" {
		reason = "removed from configured block list"
	}
	details := map[string]interface{}{"ip": cidr, "reason": reason, "source": "config"}
	if s.logger != nil {
		s.logger.Info("IP unblocked", details)
		s.logger.Audit("security.ip_unblocked", "", "system", "", "success", details)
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
	payload, enabled := maintenanceNotificationPayload(s.appConfig.Server.Maintenance.Notify, entered, reason, duration)
	if !enabled {
		return
	}
	if s.notifyDispatcher != nil {
		s.notifyDispatcher.Send(context.Background(), notify.RoleAdmin, payload)
	}
	s.sendMaintenanceEmail(entered, reason)
}

func maintenanceNotificationPayload(settings config.MaintenanceNotifyConfig, entered bool, reason string, duration time.Duration) (notify.Payload, bool) {
	if entered {
		return notify.Payload{
			Event: "admin.maintenance_entered", Subject: "Server entered read-only maintenance mode",
			Body: "The server entered read-only maintenance mode. Cause: " + reason + ". Self-healing retries continue in the background.", Severity: notify.SeverityCritical,
		}, settings.OnEnter
	}
	return notify.Payload{
		Event: "admin.maintenance_recovered", Subject: "Server recovered from maintenance mode",
		Body: fmt.Sprintf("The server recovered from maintenance mode after %s. Cause: %s.", duration.Round(time.Second), reason), Severity: notify.SeverityCritical,
	}, settings.OnExit
}

func (s *Server) sendMaintenanceEmail(entered bool, reason string) {
	event := "maintenance_recovered"
	if entered {
		event = "maintenance_entered"
	}
	if s.emailService != nil && s.emailService.TransportAvailable() && s.appConfig.Server.Contact.Admin.Email != "" {
		var err error
		if entered {
			err = s.emailService.Send("maintenance_entered", s.appConfig.Server.Contact.Admin.Email, map[string]string{
				"reason": reason,
			})
		} else {
			recoveredAt := i18n.FormatTimeInZone(time.Now(), s.appConfig.Server.I18N.DefaultLanguage, s.appConfig.Server.Schedule.Timezone)
			status := "degraded"
			if s.searchHandler != nil {
				status = s.searchHandler.CurrentHealthStatus()
			}
			language := s.appConfig.Server.I18N.DefaultLanguage
			causeKey := "email.maintenance_cause." + reason
			causeLabel := i18n.Translate(language, causeKey)
			if causeLabel == causeKey {
				causeLabel = reason
			}
			statusKey := "healthz.status_" + status
			statusLabel := i18n.Translate(language, statusKey)
			if statusLabel == statusKey {
				statusLabel = status
			}
			err = s.emailService.Send("maintenance_recovered", s.appConfig.Server.Contact.Admin.Email, map[string]string{
				"cause":        causeLabel,
				"recovered_at": recoveredAt,
				"status":       statusLabel,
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
		if err := s.emailService.Send("self_healing_exhausted", s.appConfig.Server.Contact.Admin.Email, map[string]string{
			"reason":   reason,
			"attempts": strconv.FormatUint(attempts, 10),
		}); err != nil && s.logger != nil {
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
	} else {
		s.geoIPBlocker = nil
	}
	if lookup, ok := g.(geoIPLogLookup); ok {
		s.geoIPLogLookup = lookup
	} else {
		s.geoIPLogLookup = nil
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
	if s.schemaMgr == nil || s.schemaMgr.GetAppDatabase() == nil {
		return fmt.Errorf("database manager is unavailable")
	}
	db := s.schemaMgr.GetAppDatabase()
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
	// Middleware execution order per AI.md PART 5 / PART 16: request ID, logging,
	// URL normalization, path security, response headers, access policy, limits,
	// GeoIP, and authentication.
	s.setupRequestLoggingMiddleware()
	s.setupRequestNormalizationMiddleware()
	s.setupURLResolutionMiddleware()
	s.setupAccessPolicyMiddleware()
	s.setupMutationProtectionMiddleware()
	s.setupRequestRateMiddleware()
	s.setupRequestIdentityMiddleware()
}

func (s *Server) setupRequestNormalizationMiddleware() {
	// URL normalization follows request identity and request logging per AI.md PART 16.
	s.router.Use(URLNormalizeMiddleware)
	s.router.Use(paths.PathSecurityMiddleware)
	s.router.Use(s.serverTimingMiddleware)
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
}

func (s *Server) setupURLResolutionMiddleware() {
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
}

func (s *Server) setupAccessPolicyMiddleware() {
	// Allowlist middleware per AI.md PART 11 — sets trusted-IP context flag so
	// downstream blocklist / rate-limit / geoip middleware can skip enforcement.
	// Auth middleware IGNORES this flag; authentication is always required.
	s.router.Use(s.allowlistMiddleware)

	// Blocklist middleware per AI.md PART 11 — checks IP against external
	// IP/domain blocklists (e.g., abuse databases). Allowlisted IPs are exempt.
	s.router.Use(s.blocklistMiddleware)

	// Sec-Fetch-* validation per AI.md PART 11 — defense-in-depth against CSRF
	// and clickjacking. Present-and-bad reject only; absence is a legacy-browser pass.
	if s.appConfig.Web.Headers.SecFetchValidation {
		s.router.Use(s.secFetchValidationMiddleware)
	}

	// Privacy signal headers per AI.md PART 11 — honor Sec-GPC (and DNT when the
	// operator opts in) as an opt-out; sets the request-lifecycle opt-out flag.
	s.router.Use(s.privacySignalsMiddleware)
}

func (s *Server) setupMutationProtectionMiddleware() {
	// Bound request bodies before CSRF or form middleware can parse them.
	maxBodyBytes := parseBodySize(s.appConfig.Server.Limits.MaxBodySize, 10*1024*1024)
	s.router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requestLimit := maxBodyBytes
			r.Body = http.MaxBytesReader(w, r.Body, requestLimit)
			next.ServeHTTP(w, r)
		})
	})
	s.router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodGet, http.MethodHead, http.MethodOptions:
				next.ServeHTTP(w, r)
				return
			}
			if s.schemaMgr != nil && s.schemaMgr.GetAppDatabase() != nil && s.schemaMgr.GetAppDatabase().SyncInProgress() {
				handler.SendDatabaseWriteError(w, r, database.ErrDatabaseSyncInProgress)
				return
			}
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

}

func (s *Server) setupRequestRateMiddleware() {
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
					s.sendNegotiatedLocalizedError(w, r, handler.CodeForbidden, "error.ip_blocked")
					return
				}
			}
			inner.ServeHTTP(w, r)
		})
	})

	// GeoIP country blocking per AI.md PART 19 — enforces deny_countries /
	// allow_countries config. Allowlisted IPs are exempt.
	s.router.Use(s.geoIPMiddleware)
}

func (s *Server) setupRequestIdentityMiddleware() {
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
}

func (s *Server) setupRequestLoggingMiddleware() {
	// Request identity and logging run before URL normalization so redirects are logged.
	// NOTE: chi's stock middleware.Logger is intentionally NOT used here — its
	// DefaultLogFormatter logs r.RemoteAddr directly, which is blind to
	// X-Forwarded-For/X-Real-IP/CF-Connecting-IP and defeats the trusted-proxy
	// resolution built in urlvar.ResolveClientIP (PART 12 "Client IP Detection").
	// requestLogMiddleware below reproduces the same console format but sources
	// the IP through ResolveClientIP so console logs match the access log file.
	s.router.Use(requestIDMiddleware(s.logger))
	s.router.Use(func(next http.Handler) http.Handler {
		return s.requestLogMiddleware(next)
	})
}

func (s *Server) activeRequestLimitMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.activeRequests.Add(1) > s.maxActiveRequests.Load() {
			s.activeRequests.Add(-1)
			w.Header().Set("Retry-After", "1")
			s.sendNegotiatedLocalizedError(w, r, handler.CodeMaintenance, "error.server")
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

// RefreshRequestTimeouts applies timeout settings to every active listener
// without interrupting existing connections.
func (s *Server) RefreshRequestTimeouts() {
	if s == nil || s.appConfig == nil {
		return
	}
	s.serversMu.Lock()
	listeners := append([]*reloadableHTTPListener(nil), s.reloadableListeners...)
	s.serversMu.Unlock()
	for _, listener := range listeners {
		listener.SwapServer()
	}
}

// writeResponseTimingMiddleware pads state-changing requests to the common
// timing floor so success and failure paths do not expose internal state.
func (s *Server) securityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		policy := ""
		if s.appConfig.Web.CSP.Enabled {
			policy = s.buildCSPHeader(r)
		}
		nonce, err := cspRequestNonce(policy)
		if err != nil {
			log.Printf("CSP request nonce generation failed: %v", err)
		}
		s.setSecurityHeaders(w, r)
		if nonce != "" {
			headerName := "Content-Security-Policy"
			if s.appConfig.Web.CSP.Mode == "report-only" {
				headerName = "Content-Security-Policy-Report-Only"
			}
			policy := w.Header().Get(headerName)
			w.Header().Set(headerName, strings.ReplaceAll(policy, "'nonce-{request_nonce}'", "'nonce-"+nonce+"'"))
		}
		targetWriter := s.responseCacheWriter(w, r)
		var nonceWriter *cspNonceResponseWriter
		if nonce != "" {
			nonceWriter = &cspNonceResponseWriter{ResponseWriter: targetWriter, nonce: nonce}
			targetWriter = nonceWriter
		}
		next.ServeHTTP(targetWriter, r)
		if nonceWriter != nil {
			nonceWriter.finish()
		}
	})
}

func cspRequestNonce(policy string) (string, error) {
	if !strings.Contains(policy, "'nonce-{request_nonce}'") {
		return "", nil
	}
	value := make([]byte, 16)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(value), nil
}

var cspNonceTagPattern = regexp.MustCompile(`(?is)<(script|style)\b([^>]*)>`)
var cspNonceAttributePattern = regexp.MustCompile(`(?i)\bnonce\s*=`)

func addCSPNonceToMarkup(markup []byte, nonce string) []byte {
	return cspNonceTagPattern.ReplaceAllFunc(markup, func(tag []byte) []byte {
		parts := cspNonceTagPattern.FindSubmatch(tag)
		if len(parts) != 3 || cspNonceAttributePattern.Match(parts[2]) {
			return tag
		}
		result := make([]byte, 0, len(tag)+len(nonce)+10)
		result = append(result, '<')
		result = append(result, parts[1]...)
		result = append(result, ` nonce="`...)
		result = append(result, nonce...)
		result = append(result, '"')
		result = append(result, parts[2]...)
		result = append(result, '>')
		return result
	})
}

type cspNonceResponseWriter struct {
	http.ResponseWriter
	nonce      string
	statusCode int
	body       bytes.Buffer
	finished   bool
}

func (w *cspNonceResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *cspNonceResponseWriter) WriteHeader(statusCode int) {
	if w.finished || w.statusCode != 0 {
		return
	}
	w.statusCode = statusCode
}

func (w *cspNonceResponseWriter) Write(data []byte) (int, error) {
	if w.finished {
		return w.ResponseWriter.Write(data)
	}
	if w.statusCode == 0 {
		w.statusCode = http.StatusOK
	}
	return w.body.Write(data)
}

func (w *cspNonceResponseWriter) Flush() {
	if !w.finished {
		mediaType, _, _ := mime.ParseMediaType(w.Header().Get("Content-Type"))
		if mediaType == "text/html" {
			w.finish()
		} else {
			w.finishUnmodified()
		}
	}
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *cspNonceResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	w.finishUnmodified()
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	return hijacker.Hijack()
}

func (w *cspNonceResponseWriter) Push(target string, options *http.PushOptions) error {
	pusher, ok := w.ResponseWriter.(http.Pusher)
	if !ok {
		return http.ErrNotSupported
	}
	return pusher.Push(target, options)
}

func (w *cspNonceResponseWriter) ReadFrom(reader io.Reader) (int64, error) {
	return io.Copy(struct{ io.Writer }{w}, reader)
}

func (w *cspNonceResponseWriter) finish() {
	if w.finished {
		return
	}
	mediaType, _, _ := mime.ParseMediaType(w.Header().Get("Content-Type"))
	if mediaType != "text/html" {
		w.finishUnmodified()
		return
	}
	body := addCSPNonceToMarkup(w.body.Bytes(), w.nonce)
	w.Header().Del("Content-Length")
	w.writeFinal(body)
}

func (w *cspNonceResponseWriter) finishUnmodified() {
	if w.finished {
		return
	}
	w.writeFinal(w.body.Bytes())
}

func (w *cspNonceResponseWriter) writeFinal(body []byte) {
	w.finished = true
	statusCode := w.statusCode
	if statusCode == 0 {
		statusCode = http.StatusOK
	}
	w.ResponseWriter.WriteHeader(statusCode)
	_, _ = w.ResponseWriter.Write(body)
}

func (s *Server) serverTimingMiddleware(next http.Handler) http.Handler {
	if s.appConfig == nil || !serverTimingAllowed(s.appConfig, mode.IsDebugEnabled()) {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, timings := servertiming.WithTimings(r.Context())
		writer := &serverTimingResponseWriter{ResponseWriter: w, started: time.Now(), timings: timings}
		r = r.WithContext(ctx)
		next.ServeHTTP(writer, r)
		writer.finish()
	})
}

func serverTimingAllowed(cfg *config.AppConfig, debugEnabled bool) bool {
	if cfg == nil {
		return false
	}
	if cfg.IsProductionMode() {
		return false
	}
	if debugEnabled {
		return true
	}
	return !cfg.Web.Headers.ServerTimingInDebugOnly
}

type serverTimingResponseWriter struct {
	http.ResponseWriter
	started   time.Time
	timings   *servertiming.Timings
	committed bool
}

func (w *serverTimingResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *serverTimingResponseWriter) WriteHeader(status int) {
	if status < http.StatusOK {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	w.commitTiming()
	w.ResponseWriter.WriteHeader(status)
}

func (w *serverTimingResponseWriter) Write(data []byte) (int, error) {
	w.commitTiming()
	return w.ResponseWriter.Write(data)
}

func (w *serverTimingResponseWriter) Flush() {
	w.commitTiming()
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *serverTimingResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	return hijacker.Hijack()
}

func (w *serverTimingResponseWriter) Push(target string, options *http.PushOptions) error {
	if pusher, ok := w.ResponseWriter.(http.Pusher); ok {
		return pusher.Push(target, options)
	}
	return http.ErrNotSupported
}

func (w *serverTimingResponseWriter) ReadFrom(reader io.Reader) (int64, error) {
	w.commitTiming()
	return io.Copy(struct{ io.Writer }{w.ResponseWriter}, reader)
}

func (w *serverTimingResponseWriter) finish() {
	if !w.committed {
		w.WriteHeader(http.StatusOK)
	}
}

func (w *serverTimingResponseWriter) commitTiming() {
	if w.committed {
		return
	}
	w.committed = true
	database, render := w.timings.Snapshot()
	value := fmt.Sprintf("db;dur=%.1f, render;dur=%.1f, total;dur=%.1f",
		float64(database)/float64(time.Millisecond),
		float64(render)/float64(time.Millisecond),
		float64(time.Since(w.started))/float64(time.Millisecond))
	if previous := w.Header().Get("Server-Timing"); previous != "" {
		value = previous + ", " + value
	}
	w.Header().Set("Server-Timing", value)
}

func (s *Server) setSecurityHeaders(w http.ResponseWriter, r *http.Request) {
	s.setBaseSecurityHeaders(w)
	s.setCrossOriginSecurityHeaders(w)
	s.setContentSecurityPolicy(w, r)
	s.setHSTSHeader(w, r)
	s.setReportingHeaders(w, r)
	if reqID := middleware.GetReqID(r.Context()); reqID != "" {
		w.Header().Set("X-Request-ID", reqID)
	}
}

func (s *Server) setBaseSecurityHeaders(w http.ResponseWriter) {
	webHeaders := s.appConfig.Web.Headers
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.Header().Set("X-XSS-Protection", "1; mode=block")
	w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
	w.Header().Set("Permissions-Policy", permissionsPolicyHeader())
	if webHeaders.CrossDomainPolicies != "" {
		w.Header().Set("X-Permitted-Cross-Domain-Policies", webHeaders.CrossDomainPolicies)
	}
	if webHeaders.OriginAgentCluster {
		w.Header().Set("Origin-Agent-Cluster", "?1")
	}
}

func (s *Server) setCrossOriginSecurityHeaders(w http.ResponseWriter) {
	webHeaders := s.appConfig.Web.Headers
	if webHeaders.COOP != "" {
		w.Header().Set("Cross-Origin-Opener-Policy", webHeaders.COOP)
	}
	if webHeaders.COEP != "" {
		w.Header().Set("Cross-Origin-Embedder-Policy", webHeaders.COEP)
	}
	if webHeaders.CORP != "" {
		w.Header().Set("Cross-Origin-Resource-Policy", webHeaders.CORP)
	}
	if webHeaders.DNSPrefetchControl != "" {
		w.Header().Set("X-DNS-Prefetch-Control", webHeaders.DNSPrefetchControl)
	}
}

func (s *Server) setContentSecurityPolicy(w http.ResponseWriter, r *http.Request) {
	if s.appConfig.Web.CSP.Enabled {
		headerName := "Content-Security-Policy"
		if s.appConfig.Web.CSP.Mode == "report-only" {
			headerName = "Content-Security-Policy-Report-Only"
		}
		w.Header().Set(headerName, s.buildCSPHeader(r))
	}
}

func (s *Server) setHSTSHeader(w http.ResponseWriter, r *http.Request) {
	hsts := s.appConfig.Web.HSTS
	proto, _, _ := urlvar.GetURLVars(r)
	if proto == "https" && hsts.Enabled && hsts.MaxAgeSeconds > 0 && !urlvar.GlobalResolver().IsOverlayRequest(r) {
		value := "max-age=" + strconv.Itoa(hsts.MaxAgeSeconds)
		if hsts.IncludeSubdomains {
			value += "; includeSubDomains"
		}
		if hsts.Preload {
			value += "; preload"
		}
		w.Header().Set("Strict-Transport-Security", value)
	}
}

func (s *Server) setReportingHeaders(w http.ResponseWriter, r *http.Request) {
	webHeaders := s.appConfig.Web.Headers
	reportsBase := urlvar.BuildURL(r, s.appConfig.APIBasePath()+"/server/reports")
	if reportsBase != "" {
		defaultReportsURL := reportsBase + "/default"
		nelReportsURL := reportsBase + "/nel"
		w.Header().Set("Reporting-Endpoints", `default="`+defaultReportsURL+`", nel="`+nelReportsURL+`"`)
		w.Header().Set("Report-To", `{"group":"default","max_age":10886400,"endpoints":[{"url":"`+defaultReportsURL+`"}]}, {"group":"nel","max_age":10886400,"endpoints":[{"url":"`+nelReportsURL+`"}]}`)
		if webHeaders.NELEnabled {
			value := fmt.Sprintf(`{"report_to":"nel","max_age":%d,"include_subdomains":%t,"failure_fraction":%g}`, webHeaders.NELMaxAgeSeconds, webHeaders.NELIncludeSubdomains, webHeaders.NELSampleRate)
			w.Header().Set("NEL", value)
		}
	}
}

func (s *Server) responseCacheWriter(w http.ResponseWriter, r *http.Request) http.ResponseWriter {
	targetWriter := w
	requestPath := r.URL.Path
	if strings.HasPrefix(requestPath, "/static/") {
		if httputil.QueryTextValue(r, "v") == version.AssetStamp() {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("ETag", `"`+version.AssetStamp()+`"`)
		}
	} else if strings.HasPrefix(requestPath, "/api/") {
		publicRead := publicCacheableAPIRead(s.appConfig, r)
		graphqlRoute := publicGraphQLCacheRoute(s.appConfig, requestPath)
		if publicRead {
			w.Header().Del("Cache-Control")
		} else {
			w.Header().Set("Cache-Control", "private, no-store")
		}
		targetWriter = &apiCacheResponseWriter{
			ResponseWriter: w,
			publicRead:     publicRead,
			graphqlRoute:   graphqlRoute,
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
			secure:         urlvar.SecureCookieRequest(r),
			purge:          staleBuild,
		}
	}
	return targetWriter
}

type apiCacheResponseWriter struct {
	http.ResponseWriter
	committed    bool
	publicRead   bool
	graphqlRoute bool
}

func (w *apiCacheResponseWriter) WriteHeader(status int) {
	if w.committed {
		return
	}
	w.committed = true
	mediaType, _, mediaTypeErr := mime.ParseMediaType(w.Header().Get("Content-Type"))
	cacheControl := strings.ToLower(w.Header().Get("Cache-Control"))
	graphqlPublic := w.graphqlRoute && cacheControl == "public, max-age=30"
	if status != http.StatusOK || len(w.Header().Values("Set-Cookie")) > 0 ||
		mediaTypeErr != nil || (mediaType != "application/json" && mediaType != "text/plain") ||
		(strings.Contains(cacheControl, "private") || strings.Contains(cacheControl, "no-store")) && !graphqlPublic ||
		(!w.publicRead && !graphqlPublic) {
		w.Header().Set("Cache-Control", "private, no-store")
	} else if w.publicRead {
		w.Header().Set("Cache-Control", "public, max-age=30")
		w.Header().Add("Vary", "Accept")
		w.Header().Add("Vary", "Accept-Language")
		w.Header().Add("Vary", "User-Agent")
	} else if graphqlPublic {
		w.Header().Set("Cache-Control", "public, max-age=30")
	}
	w.ResponseWriter.WriteHeader(status)
}

func publicGraphQLCacheRoute(cfg *config.AppConfig, path string) bool {
	return cfg != nil && (path == cfg.APIBasePath()+"/server/graphql" || path == "/api/graphql")
}

func publicCacheableAPIRead(cfg *config.AppConfig, r *http.Request) bool {
	if cfg == nil || r == nil || (r.Method != http.MethodGet && r.Method != http.MethodHead) ||
		r.Header.Get("Authorization") != "" {
		return false
	}
	if _, err := r.Cookie(apitoken.OwnerCookieName); err == nil {
		return false
	}
	if _, err := r.Cookie("session_id"); err == nil {
		return false
	}
	base := cfg.APIBasePath()
	switch r.URL.Path {
	case base + "/version", base + "/bangs", base + "/bangs/autocomplete", base + "/engines", base + "/stats":
		return true
	default:
		enginePrefix := base + "/engines/"
		return strings.HasPrefix(r.URL.Path, enginePrefix) && !strings.Contains(strings.TrimPrefix(r.URL.Path, enginePrefix), "/")
	}
}

func (w *apiCacheResponseWriter) Write(body []byte) (int, error) {
	if !w.committed {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(body)
}

func (w *apiCacheResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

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
		preflight := r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != ""
		allowedMethods := []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"}
		if preflight {
			allowedMethods = s.allowedMethodsForPath(r.URL.Path)
			if len(allowedMethods) == 0 {
				http.NotFound(w, r)
				return
			}
			allowedMethods = appendCORSOptionsMethod(allowedMethods)
		}
		cfg := s.appConfig.Server.CORS
		origins, wildcard := s.corsOrigins(r, cfg.AllowedOrigins)
		if len(origins) == 0 {
			next.ServeHTTP(w, r)
			return
		}
		maxAge := cfg.MaxAge
		if maxAge <= 0 {
			maxAge = 86400
		}
		handler := cors.New(cors.Options{
			AllowedOrigins: origins,
			AllowedMethods: allowedMethods,
			AllowedHeaders: []string{
				"Content-Type", "Accept", "X-Requested-With", "Authorization",
				"X-CSRF-Token", "X-XSRF-Token", "MCP-Protocol-Version", "Mcp-Method", "Mcp-Name",
			},
			ExposedHeaders:   []string{"Link"},
			AllowCredentials: !wildcard,
			MaxAge:           maxAge,
		}).Handler(next)
		if preflight {
			w = &corsMethodResponseWriter{ResponseWriter: w, allowedMethods: strings.Join(allowedMethods, ", ")}
		}
		handler.ServeHTTP(w, r)
	})
}

func appendCORSOptionsMethod(methods []string) []string {
	for _, method := range methods {
		if method == http.MethodOptions {
			return methods
		}
	}
	return append(methods, http.MethodOptions)
}

type corsMethodResponseWriter struct {
	http.ResponseWriter
	allowedMethods string
	wroteHeader    bool
}

func (w *corsMethodResponseWriter) WriteHeader(status int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	if status == http.StatusNoContent && w.Header().Get("Access-Control-Allow-Origin") != "" {
		w.Header().Set("Access-Control-Allow-Methods", w.allowedMethods)
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *corsMethodResponseWriter) Write(body []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(body)
}

func (s *Server) corsOrigins(r *http.Request, configured []string) ([]string, bool) {
	if len(configured) == 1 && configured[0] == "" {
		return nil, false
	}
	origins := make([]string, 0, len(configured)+len(urlvar.GetAllDomains())+2)
	wildcard, includeFQDN := false, false
	for _, origin := range configured {
		switch strings.ToLower(strings.TrimSpace(origin)) {
		case "*":
			wildcard = true
		case "fqdn":
			includeFQDN = true
		case "remote", "":
		default:
			origins = appendUniqueOrigin(origins, origin)
		}
	}
	if wildcard {
		return []string{"*"}, true
	}
	for _, domain := range urlvar.GetAllDomains() {
		origins = appendUniqueOrigin(origins, "https://"+domain)
	}
	for _, origin := range urlvar.GetLearnedOrigins() {
		origins = appendUniqueOrigin(origins, origin)
	}
	if includeFQDN {
		origins = appendResolvedRequestOrigin(origins, r)
	}
	if includeFQDN && s.isTorRequest(r) {
		origins = appendUniqueOrigin(origins, "http://"+strings.ToLower(strings.Trim(s.appConfig.Server.Tor.OnionAddress, "[]")))
	}
	return origins, false
}

func appendResolvedRequestOrigin(origins []string, r *http.Request) []string {
	proto, host, port := urlvar.GlobalResolver().GetURLVars(r)
	if proto != "http" && proto != "https" {
		return origins
	}
	if port != "" {
		host = net.JoinHostPort(strings.Trim(host, "[]"), port)
	} else if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]"
	}
	return appendUniqueOrigin(origins, proto+"://"+host)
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
	sources := s.requestCSPSources(r)
	learnedSuffix := cspSourceSuffix(sources.learned)
	connectSrc := "'self'" + learnedSuffix + cspSourceSuffix(append(sources.connections, cfg.ConnectSrcExtra))
	frameAncestors := "'self'" + learnedSuffix
	formAction := "'self'" + learnedSuffix + cspSourceSuffix([]string{cfg.FormActionExtra})
	scriptDefaults := "'self'" + cspSourceSuffix(sources.scripts)
	if isNarrowScriptSourceOverride(cfg.ScriptSrcOverride, scriptDefaults) {
		scriptDefaults = cfg.ScriptSrcOverride
	}
	frameSrc := "'self'" + cspSourceSuffix(sources.frames)
	proto, _, _ := urlvar.GlobalResolver().GetURLVars(r)
	return buildCSPPolicy(cfg, scriptDefaults, connectSrc, frameSrc, frameAncestors, formAction, s.appConfig.APIBasePath(), s.appConfig.Server.SSL.Enabled || proto == "https")
}

type requestCSPSources struct {
	learned     []string
	scripts     []string
	frames      []string
	connections []string
}

func (s *Server) requestCSPSources(r *http.Request) requestCSPSources {
	var sources requestCSPSources
	// {learned_origins} per PART 11: DOMAIN env entries + reverse-proxy-
	// detected host (same source as CORS resolution — PART 16). Applied to
	// connect-src, frame-ancestors, and form-action per the "Auto-detection"
	// note. Every origin is validated as a bare RFC 1123 hostname before
	// being concatenated into the header — request-derived values (fqdn from
	// X-Forwarded-Host) are otherwise attacker-influenced and could inject
	// CSP metacharacters/directives if trusted blindly.
	for _, o := range urlvar.GetAllDomains() {
		if isValidCSPHostname(o) {
			sources.learned = append(sources.learned, o)
		}
	}
	proto, fqdn, _ := urlvar.GlobalResolver().GetURLVars(r)
	if isValidCSPHostname(fqdn) {
		self := proto + "://" + fqdn
		found := false
		for _, o := range sources.learned {
			if o == fqdn || o == self {
				found = true
				break
			}
		}
		if !found {
			sources.learned = append(sources.learned, self)
		}
	}
	trackingScripts, trackingConnections := handler.TrackingCSPOrigins(s.appConfig.Tracking, r)
	captchaScripts, captchaFrames, captchaConnections := handler.CaptchaCSPOrigins(s.appConfig.Server.Pages.Contact, r)
	sources.scripts = append(trackingScripts, captchaScripts...)
	sources.frames = captchaFrames
	sources.connections = append(trackingConnections, captchaConnections...)
	return sources
}

func cspSourceSuffix(sources []string) string {
	var suffix strings.Builder
	for _, source := range sources {
		if source != "" {
			suffix.WriteByte(' ')
			suffix.WriteString(source)
		}
	}
	return suffix.String()
}

func buildCSPPolicy(cfg config.CSPConfig, scriptSource, connectSrc, frameSrc, frameAncestors, formAction, apiBasePath string, upgradeInsecure bool) string {
	directives := []string{
		cspDirective("default-src", "'self'", "", ""),
		cspDirective("script-src", scriptSource, "", ""),
		cspDirective("style-src", "'self' 'unsafe-inline'", cfg.StyleSrcExtra, cfg.StyleSrcOverride),
		cspDirective("img-src", "'self' data: blob: https:", cfg.ImgSrcExtra, ""),
		cspDirective("font-src", "'self' data: https:", cfg.FontSrcExtra, ""),
		"connect-src " + connectSrc + "; ",
		cspDirective("media-src", "'self' blob:", "", ""),
		cspDirective("worker-src", "'self' blob:", "", ""),
		cspDirective("manifest-src", "'self'", "", ""),
		cspDirective("frame-src", frameSrc, cfg.FrameSrcExtra, ""),
		"frame-ancestors " + frameAncestors + "; ",
		cspDirective("base-uri", "'self'", "", ""),
		"form-action " + formAction + "; ",
		cspDirective("object-src", "'none'", "", ""),
	}
	if upgradeInsecure {
		directives = append(directives, "upgrade-insecure-requests; ")
	}
	directives = append(directives, "report-to default; ", "report-uri "+apiBasePath+"/server/reports/csp")
	return strings.Join(directives, "")
}

func cspDirective(name, defaultValue, extra, override string) string {
	if override != "" {
		return name + " " + override + "; "
	}
	value := defaultValue
	if extra != "" {
		value += " " + extra
	}
	return name + " " + value + "; "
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
func requestLogMiddleware(next http.Handler, loggers ...*logging.AppLogger) http.Handler {
	var logger *logging.AppLogger
	if len(loggers) > 0 {
		logger = loggers[0]
	}
	return requestLogMiddlewareWithDetails(next, logger, nil)
}

func (s *Server) requestLogMiddleware(next http.Handler) http.Handler {
	return requestLogMiddlewareWithDetails(next, s.logger, s.accessLogDetails)
}

func requestLogMiddlewareWithDetails(next http.Handler, logger *logging.AppLogger, detailsProvider func(*http.Request, time.Duration) logging.AccessLogDetails) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
		next.ServeHTTP(ww, r)
		if ww.Status() >= http.StatusOK && ww.Status() < http.StatusMultipleChoices && successfulHealthPath(r.URL.Path) {
			return
		}
		writeRequestLogEntry(r, logger, detailsProvider, time.Since(start), ww.Status(), ww.BytesWritten())
	})
}

func writeRequestLogEntry(r *http.Request, logger *logging.AppLogger, detailsProvider func(*http.Request, time.Duration) logging.AccessLogDetails, latency time.Duration, status, size int) {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	reqID := middleware.GetReqID(r.Context())
	// Per AI.md PART 31, never log the Tor daemon's loopback address as a
	// client identifier; substitute the exported circuit ID or "tor" sentinel.
	clientIP := urlvar.ClientLogLabel(r)
	requestHost := urlvar.RequestHost(r)
	requestURI := outsan.RedactURL(r.URL.RequestURI())
	details := accessLogDetails(r, requestHost, requestURI, latency)
	if detailsProvider != nil {
		details = detailsProvider(r, latency)
	}
	if logger != nil {
		logger.AccessWithDetails(r.Method, requestURI, r.Proto, clientIP, r.Referer(), r.UserAgent(), status, size, reqID, details)
	}
	source := ""
	if mcpserver.IsInternalDispatch(r.Context()) {
		source = " source=mcp"
	}
	log.Printf("[%s/%s] %q from %s - %d %dB in %s%s", requestHost, reqID,
		fmt.Sprintf("%s %s://%s%s %s", r.Method, scheme, requestHost, requestURI, r.Proto), clientIP, status, size, latency, source)
}

func (s *Server) accessLogDetails(r *http.Request, latency time.Duration) logging.AccessLogDetails {
	details := accessLogDetails(r, urlvar.RequestHost(r), outsan.RedactURL(r.URL.RequestURI()), latency)
	if s.geoIPLogLookup == nil || s.appConfig == nil || urlvar.IsTorRequest(r) {
		return details
	}
	access := s.appConfig.Server.Logs.Access
	if strings.ToLower(access.Format) != "custom" {
		return details
	}
	custom := access.Custom
	if strings.TrimSpace(custom) == "" {
		custom = s.appConfig.Server.Logs.Defaults.Custom
	}
	if !strings.Contains(custom, "{country}") && !strings.Contains(custom, "{asn}") {
		return details
	}
	if result := s.geoIPLogLookup.Lookup(urlvar.ResolveClientIP(r)); result != nil {
		details.Country = result.CountryCode
		if result.ASN != 0 {
			details.ASN = strconv.FormatUint(uint64(result.ASN), 10)
		}
	}
	return details
}

func accessLogDetails(r *http.Request, host, requestURI string, latency time.Duration) logging.AccessLogDetails {
	now := time.Now()
	_, query, _ := strings.Cut(requestURI, "?")
	details := logging.AccessLogDetails{
		Time:      now.Format("15:04:05"),
		Date:      now.Format("2006-01-02"),
		Datetime:  now.Format(time.RFC3339),
		Query:     query,
		Latency:   latency.String(),
		LatencyMS: strconv.FormatInt(latency.Milliseconds(), 10),
		FQDN:      host,
	}
	if r.TLS != nil {
		switch r.TLS.Version {
		case tls.VersionTLS10:
			details.TLSVersion = "TLS 1.0"
		case tls.VersionTLS11:
			details.TLSVersion = "TLS 1.1"
		case tls.VersionTLS12:
			details.TLSVersion = "TLS 1.2"
		case tls.VersionTLS13:
			details.TLSVersion = "TLS 1.3"
		default:
			details.TLSVersion = fmt.Sprintf("0x%x", r.TLS.Version)
		}
	}
	return details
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
	h, secretsMgr := s.configureSearchHandler()
	s.setupRouteMiddlewareAndAssets(h)
	gql := s.configureGraphQLHandler(h)
	server := s.configureServerHandler(secretsMgr)
	server.SetGraphQLAPIHandler(gql.HandleGraphQLRequest)
	frontend := chi.NewRouter()
	frontend.Use(newCSRFMiddlewareWithConfig(s.appConfig, s.logger, s.secretsMgr, h.RenderErrorPage))
	frontend.NotFound(h.NotFoundHandler)
	frontend.MethodNotAllowed(s.methodNotAllowedHandler(h))
	s.registerFrontendRoutes(frontend, h, server)
	s.registerAPIContractRoutes(h, server, gql, s.appConfig.APIBasePath())
	s.router.Mount("/", frontend)
	s.configureRouterFallbacks(h, server)
}

func (s *Server) registerFrontendRoutes(r chi.Router, h *handler.SearchHandler, server *handler.ServerHandler) {
	r.Get("/age-verify", h.AgeVerifyPage)
	r.Post("/age-verify", h.AgeVerifySubmit)
	r.Get("/server/healthz", h.HealthCheck)
	r.Get("/server/healthz.txt", h.HealthCheck)
	if s.appConfig.Server.Healthz.RootAlias {
		r.Get("/healthz", h.HealthCheck)
	}
	r.Post("/server/announcements/dismiss", h.AnnouncementDismiss)
	s.registerGraphQLDocsPages(r)
	s.registerAgeVerifiedProjectRoutes(r, h)
	s.registerServerPages(r, server)
}

func (s *Server) configureSearchHandler() (*handler.SearchHandler, *secret.Manager) {
	h := handler.NewSearchHandler(s.appConfig, s.engineMgr)
	h.SetRateLimitCacheFallback(s.windowLimiter.Fallback)
	s.initializeOwnerTokenManager()
	s.refreshOwnerTokenMetrics()
	s.router.Use(s.ownerTokenCookieMiddleware)
	s.searchHandler = h
	h.SetDataDir(config.GetAppPaths(s.configDir, s.dataDir).Data)
	secretsMgr := s.configureSearchHandlerDependencies(h)
	return h, secretsMgr
}

func (s *Server) initializeOwnerTokenManager() {
	if s.schemaMgr == nil {
		return
	}
	manager, err := apitoken.NewManager(s.schemaMgr.GetAppDatabase(), s.appConfig.Server.Security.EncryptionKey)
	if err != nil {
		log.Printf("owner-token manager could not be initialized: %v", err)
		return
	}
	manager.SetDecryptionFailureLogger(func(table, rowID string) {
		if s.logger != nil {
			s.logger.Security("security.decrypt_failed", "", map[string]interface{}{"table": table, "row_id": rowID})
		}
	})
	s.tokenManager = manager
}

func (s *Server) refreshOwnerTokenMetrics() {
	if s.schemaMgr == nil {
		return
	}
	if err := svcmetrics.RefreshOwnerTokenMetrics(s.schemaMgr.GetAppDatabase()); err != nil && s.logger != nil {
		s.logger.Warn("could not initialize active owner-token metrics", map[string]interface{}{"error": err.Error()})
	}
}

func (s *Server) configureSearchHandlerDependencies(h *handler.SearchHandler) *secret.Manager {
	secretsMgr := s.secretsMgr
	if secretsMgr == nil {
		db := s.schemaMgr.GetAppDatabase()
		secretsMgr = secret.NewManager(db)
		if db != nil {
			s.secretsMgr = secretsMgr
		}
	}
	h.SetSecretsManager(secretsMgr)
	h.SetOwnerTokenAuditLogger(s.logger)
	h.SetConfigDir(s.configDir)
	h.SetMetrics(s.metrics)
	if s.schemaMgr != nil {
		if err := s.metrics.SetPersistence(s.schemaMgr.GetAppDatabase()); err != nil {
			log.Printf("health: failed to restore request statistics: %v", err)
		}
	}
	h.SetDatabase(s.schemaMgr.GetAppDatabase())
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
	return secretsMgr
}

func (s *Server) setupRouteMiddlewareAndAssets(h *handler.SearchHandler) {
	s.router.Use(s.requestClassTimeoutMiddleware)
	s.router.Use(svcmetrics.AuthAttemptMiddleware)
	s.router.Use(svcmetrics.InstrumentMiddleware)
	s.router.Use(s.activeRequestLimitMiddleware)
	if s.submitOnce != nil {
		s.router.Use(s.submitOnce.Middleware)
	}
	s.router.Use(guaranteedRecoverer)
	s.router.Use(torRequestMetricMiddleware)
	s.router.Use(s.headRoutingMiddleware)
	s.registerStaticAssetRoutes()
	s.registerPublicMetadataRoutes(h)
	s.registerPWAAssetRoutes()
	s.registerDebugRoutes(s.router)
	s.registerTorControlRoutes(s.router)
}

func (s *Server) configureGraphQLHandler(h *handler.SearchHandler) *graphql.GraphQLHandler {
	gql := graphql.NewGraphQLHandler(s.appConfig, s.engineMgr)
	gql.SetSearchRecorder(h.RecordRecentSearch)
	s.registerGraphQLReadOperations(h, gql)
	return gql
}

func (s *Server) registerGraphQLDocsPages(router chi.Router) {
	router.Get("/server/docs/swagger", func(w http.ResponseWriter, r *http.Request) { s.serverHandler.SwaggerDocsPage(w, r) })
	router.Get("/server/docs/graphql", func(w http.ResponseWriter, r *http.Request) { s.serverHandler.GraphQLDocsPage(w, r) })
}

func (s *Server) registerAgeVerifiedProjectRoutes(router chi.Router, h *handler.SearchHandler) {
	router.Group(func(r chi.Router) {
		r.Use(h.AgeVerifyMiddleware)
		r.Get("/", h.HomePage)
		r.Get("/search", h.SearchPage)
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
		r.Post("/server/preferences/tokens/{token_id}/reveal", s.ownerTokenWebRevealLinked)
		r.Post("/server/preferences/tokens/{token_id}/rotate", s.ownerTokenWebRotateLinked)
		r.Post("/server/preferences/tokens/{token_id}/update", s.ownerTokenWebUpdateLinked)
		r.Post("/server/preferences/tokens/{token_id}/revoke", s.ownerTokenWebRevokeLinked)
		r.With(s.ownerTokenRevealMiddlewareFor("/favorites")).Get("/favorites", h.FavoritesPage)
		r.Post("/favorites", h.FavoritesSave)
		r.Get("/favorites/export", h.FavoritesExport)
		r.Get("/favorites/import", h.FavoritesImportPage)
		r.Post("/favorites/import", h.FavoritesImport)
	})
}

func (s *Server) configureServerHandler(secretsMgr *secret.Manager) *handler.ServerHandler {
	server := handler.NewServerHandler(s.appConfig)
	server.SetDatabase(s.schemaMgr.GetAppDatabase())
	server.SetSecretsManager(secretsMgr)
	server.SetConfigDir(s.configDir)
	server.SetLogger(s.logger)
	server.SetOwnerIDResolver(s.resolveOwnerIDFromRequest)
	s.emailService = email.NewEmailServiceAt(s.appConfig, s.configDir)
	server.SetEmailService(s.emailService)
	s.notifyDispatcher = notify.NewDispatcher(&s.appConfig.Server.Contact, paths.ProjectName, version.GetVersion(), s.appConfig.GetPublicURL())
	if s.logger != nil {
		s.notifyDispatcher.SetFailureLogger(func(event string, fields map[string]any) {
			s.logger.Warn(event, fields)
		})
	}
	if s.schemaMgr != nil && s.schemaMgr.GetAppDatabase() != nil {
		s.schemaMgr.GetAppDatabase().SetMirrorLifecycleHandler(s.handleDatabaseMirrorLifecycle)
	}
	server.SetNotifyDispatcher(s.notifyDispatcher)
	if s.scheduler != nil {
		s.scheduler.SetCompletionNotifier(s.handleScheduledTaskCompletion)
	}
	s.serverHandler = server
	return server
}

func (s *Server) resolveOwnerIDFromRequest(ctx context.Context, r *http.Request) (string, bool) {
	if s.tokenManager == nil {
		return "", false
	}
	cookie, err := r.Cookie(apitoken.OwnerCookieName)
	if err != nil {
		return "", false
	}
	principal, err := s.tokenManager.ValidateReadOnly(ctx, cookie.Value)
	if err != nil || principal.OwnerID == "" {
		return "", false
	}
	return principal.OwnerID, true
}

func (s *Server) registerServerPages(router chi.Router, server *handler.ServerHandler) {
	router.Route("/server", func(r chi.Router) {
		r.Get("/", func(w http.ResponseWriter, req *http.Request) {
			http.Redirect(w, req, "/server/about", http.StatusMovedPermanently)
		})
		r.Get("/about", withPublicOfflineCache(server.AboutPage))
		r.Get("/privacy", server.PrivacyPage)
		r.Get("/dpo", withPublicOfflineCache(server.DPOPage))
		r.Get("/tracking.js", server.TrackingJavaScript)
		r.Get("/contact", server.ContactPage)
		r.Post("/contact", server.ContactPage)
		r.Post("/consent", server.ConsentSubmit)
		r.Post("/ccpa", server.CCPASubmit)
		r.Get("/help", withPublicOfflineCache(server.HelpPage))
		r.Get("/help/mcp", withPublicOfflineCache(server.HelpMCPPage))
		r.Get("/terms", withPublicOfflineCache(server.TermsPage))
		r.Get("/security", withPublicOfflineCache(server.SecurityPage))
		r.Get("/security/policy", withPublicOfflineCache(server.SecurityPolicyPage))
		r.Get("/security/thanks", server.SecurityThanksPage)
		r.Get("/security/report/{tracking_id}", server.SecurityReportStatusPage)
	})
}

func (s *Server) configureRouterFallbacks(h *handler.SearchHandler, server *handler.ServerHandler) {
	s.router.NotFound(h.NotFoundHandler)
	s.router.MethodNotAllowed(s.methodNotAllowedHandler(h))
	server.SetPathMatcher(s.pathExists)
}

func (s *Server) methodNotAllowedHandler(h *handler.SearchHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/server/tor/") {
			http.NotFound(w, r)
			return
		}
		methods := s.allowedMethodsForPath(r.URL.Path)
		if len(methods) > 0 {
			w.Header().Set("Allow", strings.Join(methods, ", "))
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			s.writeAPIMethodNotAllowed(w, r)
			return
		}
		h.RenderErrorPage(w, r, http.StatusMethodNotAllowed, "Method Not Allowed", handler.MsgMethodNotAllowed)
	}
}

func (s *Server) allowedMethodsForPath(path string) []string {
	if s.router == nil {
		return nil
	}
	methods := make([]string, 0, 7)
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead, http.MethodOptions} {
		if s.router.Match(chi.NewRouteContext(), method, path) || method == http.MethodHead && s.router.Match(chi.NewRouteContext(), http.MethodGet, path) {
			methods = append(methods, method)
		}
	}
	return methods
}

func (s *Server) writeAPIMethodNotAllowed(w http.ResponseWriter, r *http.Request) {
	if strings.Contains(r.URL.Path, "/server/reports/") {
		handler.SendLocalizedError(w, r, handler.CodeMethodNotAllowed, "error.method_not_allowed")
		return
	}
	s.sendNegotiatedLocalizedError(w, r, handler.CodeMethodNotAllowed, "error.method_not_allowed")
}

func (s *Server) sendNegotiatedLocalizedError(w http.ResponseWriter, r *http.Request, code, key string) {
	if s.searchHandler != nil {
		s.searchHandler.SendNegotiatedLocalizedError(w, r, code, key)
		return
	}
	handler.SendNegotiatedLocalizedError(w, r, code, key)
}

func (s *Server) pathExists(path string) bool {
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead} {
		if s.router.Match(chi.NewRouteContext(), method, path) || method == http.MethodHead && s.router.Match(chi.NewRouteContext(), http.MethodGet, path) {
			return true
		}
	}
	return false
}

// registerGraphQLReadOperations reuses REST handlers to keep response shapes aligned.
func (s *Server) registerGraphQLReadOperations(h *handler.SearchHandler, gql *graphql.GraphQLHandler) {
	registerRead := func(name string, endpoint http.HandlerFunc) {
		gql.SetReadOperation(name, func(request *http.Request, args map[string]any) (string, error) {
			if name == "searchVideos" || name == "searchRSSFeed" || name == "searchAtomFeed" {
				values := request.URL.Query()
				for key, value := range args {
					values.Set(key, fmt.Sprint(value))
				}
				request.URL.RawQuery = values.Encode()
			}
			if name == "engineDetails" {
				routeContext := chi.NewRouteContext()
				engineName, _ := args["name"].(string)
				routeContext.URLParams.Add("name", engineName)
				request = request.WithContext(context.WithValue(request.Context(), chi.RouteCtxKey, routeContext))
			}
			if name == "searchBatch" {
				return graphql.CaptureJSONPost(endpoint, request, map[string]any{"queries": args["queries"]})
			}
			if name == "health" {
				return graphql.CaptureHealthResponse(endpoint, request)
			}
			return graphql.CaptureResponse(endpoint, request)
		})
	}
	registerRead("searchVideos", h.APISearch)
	registerRead("searchRSSFeed", h.SearchRSSFeed)
	registerRead("searchAtomFeed", h.SearchAtomFeed)
	registerRead("bangs", h.APIBangs)
	registerRead("engines", h.APIEngines)
	registerRead("engineHealth", h.APIEngineHealth)
	registerRead("engineDetails", h.APIEngineDetails)
	registerRead("searchBatch", h.BatchSearch)
	registerRead("stats", h.APIStats)
	registerRead("version", h.APIVersion)
	registerRead("health", h.APIHealthCheck)
	registerRead("homepageData", h.APIHomepage)
	registerRead("apiRoot", h.Autodiscover)
	registerRead("autodiscover", h.Autodiscover)
	registerRead("serverAbout", func(w http.ResponseWriter, r *http.Request) { s.serverHandler.APIAbout(w, r) })
	registerRead("serverPrivacy", func(w http.ResponseWriter, r *http.Request) { s.serverHandler.APIPrivacy(w, r) })
	registerRead("serverDpo", func(w http.ResponseWriter, r *http.Request) { s.serverHandler.APIDPO(w, r) })
	registerRead("serverHelp", func(w http.ResponseWriter, r *http.Request) { s.serverHandler.APIHelp(w, r) })
	registerRead("serverHelpMcp", func(w http.ResponseWriter, r *http.Request) { s.serverHandler.APIHelpMCP(w, r) })
	registerRead("serverTerms", func(w http.ResponseWriter, r *http.Request) { s.serverHandler.APITerms(w, r) })
	registerRead("serverSecurity", func(w http.ResponseWriter, r *http.Request) { s.serverHandler.APISecurity(w, r) })
	registerRead("serverSecurityPolicy", func(w http.ResponseWriter, r *http.Request) { s.serverHandler.APISecurityPolicy(w, r) })
	registerRead("serverSecurityThanks", func(w http.ResponseWriter, r *http.Request) { s.serverHandler.APISecurityThanks(w, r) })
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
	for _, route := range apiRoutes.Routes() {
		if route.Class != "" && route.Class != "standard" {
			s.requestClassRoutes = append(s.requestClassRoutes, route)
		}
	}
}

func (s *Server) apiHandlerMap(h *handler.SearchHandler, server *handler.ServerHandler, gql *graphql.GraphQLHandler, metrics http.HandlerFunc) map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{
		"searchVideos": h.APISearch, "batchSearch": h.BatchSearch,
		"getSearchRSSFeed": h.SearchRSSFeed, "getSearchAtomFeed": h.SearchAtomFeed,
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
		"getApiRoot": h.Autodiscover, "autodiscover": h.Autodiscover,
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
	s.router.Get("/static/css/runtime.css", s.serveGeneratedStylesheet)
	s.router.Get("/static/css/swagger-theme.css", s.serveGeneratedStylesheet)
	s.router.Get("/static/css/graphql-theme.css", s.serveGeneratedStylesheet)
	s.router.Handle("/static/*", http.StripPrefix("/static/", http.FileServer(http.FS(staticFS))))
	s.router.Get("/branding/{asset}", s.serveBrandingAsset)
}

func (s *Server) registerPublicMetadataRoutes(h *handler.SearchHandler) {
	s.router.Get("/robots.txt", h.RobotsTxt)
	s.router.Get("/sitemap.xml", h.SitemapXML)
	s.router.Get("/sitemap-{n:[0-9]+}.xml", h.SitemapChildXML)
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

func (s *Server) handleScheduledTaskCompletion(task scheduler.ScheduledTask, history scheduler.TaskHistory) {
	if history.Result == "success" {
		s.resetScheduledFailureEmail(task.ID)
		return
	}
	if history.Result != "failed" {
		return
	}
	s.notifyScheduledTaskFailure(task, history)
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
	if s.emailService != nil && s.emailService.TransportAvailable() && s.appConfig.Server.Contact.Admin.Email != "" && s.allowScheduledFailureEmail(task.ID, time.Now()) {
		if err := s.emailService.Send(templateName, s.appConfig.Server.Contact.Admin.Email, vars); err != nil {
			if s.logger != nil {
				s.logger.Warn("scheduled task notification email failed", map[string]interface{}{
					"task_id": task.ID,
					"event":   event,
					"error":   err.Error(),
				})
			}
		} else {
			s.recordScheduledFailureEmail(task.ID, time.Now())
		}
	}
}

func (s *Server) allowScheduledFailureEmail(taskID string, now time.Time) bool {
	s.scheduledFailureEmailMu.Lock()
	defer s.scheduledFailureEmailMu.Unlock()
	if s.scheduledFailureEmailAt == nil {
		s.scheduledFailureEmailAt = make(map[string]time.Time)
	}
	last, exists := s.scheduledFailureEmailAt[taskID]
	if exists && now.Sub(last) < 24*time.Hour {
		return false
	}
	return true
}

func (s *Server) recordScheduledFailureEmail(taskID string, sentAt time.Time) {
	s.scheduledFailureEmailMu.Lock()
	if s.scheduledFailureEmailAt == nil {
		s.scheduledFailureEmailAt = make(map[string]time.Time)
	}
	s.scheduledFailureEmailAt[taskID] = sentAt
	s.scheduledFailureEmailMu.Unlock()
}

func (s *Server) resetScheduledFailureEmail(taskID string) {
	s.scheduledFailureEmailMu.Lock()
	delete(s.scheduledFailureEmailAt, taskID)
	s.scheduledFailureEmailMu.Unlock()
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
			s.sendNegotiatedLocalizedError(w, r, code, key)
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
	s.logger.Audit("cli.token_rejected", tokenPrefixHash, "cli", urlvar.ClientLogLabel(r), "failure", map[string]interface{}{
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
	listener, err := netutil.ListenTCP(addr)
	if err != nil {
		return err
	}
	return s.serveWithReload(listener, func() *http.Server { return s.newHTTPServer(s.router, nil, nil) }, func(server *http.Server, listener net.Listener) error { return server.Serve(listener) })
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
	var connContext func(context.Context, net.Conn) context.Context
	if marker, ok := listener.(interface{ IsI2PBackendListener() bool }); ok && marker.IsI2PBackendListener() {
		connContext = func(ctx context.Context, _ net.Conn) context.Context {
			return context.WithValue(ctx, i2pBackendRequestKey{}, true)
		}
	}
	return s.serveWithReload(listener, func() *http.Server { return s.newHTTPServer(s.router, nil, connContext) }, func(server *http.Server, listener net.Listener) error { return server.Serve(listener) })
}

// Serve serves on the given listener (for Tor hidden service)
// Per AI.md PART 31: HTTP server serves on both TCP (clearnet) and Tor listener
func (s *Server) Serve(listener net.Listener) error {
	return s.serveWithReload(listener, func() *http.Server { return s.newHTTPServer(s.router, nil, nil) }, func(server *http.Server, listener net.Listener) error { return server.Serve(listener) })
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
	return s.serveWithReload(listener, func() *http.Server {
		return s.newHTTPServer(s.router, s.tlsProvider.GetTLSConfig(), nil)
	}, func(server *http.Server, listener net.Listener) error { return server.ServeTLS(listener, "", "") })
}

// ServeHTTPRedirectOn serves the ACME HTTP-01 challenge handler and redirects all
// other requests to HTTPS on the pre-bound HTTP listener. Used in dual-port mode
// (e.g. "80,443") per AI.md PART 15.
func (s *Server) ServeHTTPRedirectOn(listener net.Listener, httpsPort string) error {
	return s.serveWithReload(listener, func() *http.Server {
		return s.newHTTPServer(s.httpRedirectServerHandler(httpsPort), nil, nil)
	}, func(server *http.Server, listener net.Listener) error { return server.Serve(listener) })
}

func (s *Server) newHTTPServer(handler http.Handler, tlsConfig *tls.Config, connContext func(context.Context, net.Conn) context.Context) *http.Server {
	return &http.Server{
		Handler:           handler,
		TLSConfig:         tlsConfig,
		ReadHeaderTimeout: requestHeaderTimeout,
		IdleTimeout:       parseDuration(s.appConfig.Server.Limits.IdleTimeout, 120*time.Second),
		ConnContext:       connContext,
	}
}

func (s *Server) serveWithReload(listener net.Listener, build func() *http.Server, serve func(*http.Server, net.Listener) error) error {
	managed := newReloadableHTTPListener(listener, build, serve, s.registerHTTPServer, s.unregisterHTTPServer)
	s.addReloadableListener(managed)
	return managed.Serve()
}

func (s *Server) httpRedirectServerHandler(httpsPort string) http.Handler {
	redirectHandler := s.requestTimeoutMiddleware("standard")(s.httpRedirectHandler(httpsPort))
	redirectHandler = svcmetrics.InstrumentMiddleware(s.activeRequestLimitMiddleware(redirectHandler))
	redirectHandler = requestStatsMiddleware(s.metrics)(redirectHandler)
	redirectHandler = s.securityHeadersMiddleware(redirectHandler)
	redirectHandler = URLNormalizeMiddleware(redirectHandler)
	redirectHandler = s.requestLogMiddleware(redirectHandler)
	observedRedirect := requestIDMiddleware(s.logger)(redirectHandler)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if urlvar.IsTorRequest(r) || urlvar.IsI2PRequest(r) {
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

func (s *Server) unregisterHTTPServer(server *http.Server) {
	s.serversMu.Lock()
	for index, registered := range s.servers {
		if registered == server {
			s.servers = append(s.servers[:index], s.servers[index+1:]...)
			break
		}
	}
	if s.srv == server {
		s.srv = nil
		if len(s.servers) > 0 {
			s.srv = s.servers[len(s.servers)-1]
		}
	}
	s.serversMu.Unlock()
}

// httpRedirectHandler routes ACME challenges to the TLS provider's HTTP handler
// and 308-redirects everything else to the HTTPS endpoint per AI.md PART 15.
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
		if urlvar.IsTorRequest(r) || urlvar.IsI2PRequest(r) || isLoopbackPeer(r) {
			s.router.ServeHTTP(w, r)
			return
		}
		_, host, _ := urlvar.GlobalResolver().GetURLVars(r)
		if host == "" {
			http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.server"), http.StatusServiceUnavailable)
			return
		}
		target := "https://" + host
		if httpsPort != "" && httpsPort != "443" {
			target += ":" + httpsPort
		}
		target += r.URL.RequestURI()
		http.Redirect(w, r, target, http.StatusPermanentRedirect)
	})
}

// parseBodySize parses size string like "10MB", "100KB" to bytes per AI.md PART 12
func parseBodySize(s string, defaultVal int64) int64 {
	if s == "" {
		return defaultVal
	}
	s = strings.TrimSpace(strings.ToUpper(s))
	var multiplier int64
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
		multiplier = 1
		s = strings.TrimSuffix(s, "B")
	default:
		return defaultVal
	}
	val, err := strconv.ParseInt(s, 10, 64)
	if err != nil || val < 1 || val > int64(^uint64(0)>>1)/multiplier {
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
	servers := s.shutdownListenersAndServers()
	err := shutdownHTTPServers(ctx, servers)
	if brandingErr := s.shutdownBrandingRefresh(ctx); err == nil {
		err = brandingErr
	}
	s.stopShutdownLimiters()
	if s.metrics != nil {
		if flushErr := s.metrics.Close(); flushErr != nil && err == nil {
			err = fmt.Errorf("persist health request statistics: %w", flushErr)
		}
	}
	return err
}

func (s *Server) shutdownListenersAndServers() []*http.Server {
	s.serversMu.Lock()
	listeners := append([]*reloadableHTTPListener(nil), s.reloadableListeners...)
	s.serversMu.Unlock()
	for _, listener := range listeners {
		listener.Shutdown()
	}
	s.serversMu.Lock()
	servers := append([]*http.Server(nil), s.servers...)
	if len(servers) == 0 && s.srv != nil {
		servers = append(servers, s.srv)
	}
	s.serversMu.Unlock()
	return servers
}

func shutdownHTTPServers(ctx context.Context, servers []*http.Server) error {
	var err error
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
	return err
}

func (s *Server) shutdownBrandingRefresh(ctx context.Context) error {
	if s.brandingCancel != nil {
		s.brandingCancel()
		done := make(chan struct{})
		go func() { s.brandingRefreshWG.Wait(); close(done) }()
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func (s *Server) stopShutdownLimiters() {
	if s.tokenActionLimiter != nil {
		s.tokenActionLimiter.Stop()
	}
	if s.windowLimiter != nil {
		s.windowLimiter.Stop()
	}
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
		if strings.Contains(path, "..") {
			next.ServeHTTP(w, r)
			return
		}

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
				if r.Method == http.MethodHead {
					writeHeadRedirect(w, r, canonical, status)
				} else {
					http.Redirect(w, r, canonical, status)
				}
				return
			}
		}

		next.ServeHTTP(w, r)
	})
}

type headRedirectCapture struct {
	header  http.Header
	status  int
	written int
}

func (w *headRedirectCapture) Header() http.Header {
	return w.header
}

func (w *headRedirectCapture) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}

func (w *headRedirectCapture) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	w.written += len(body)
	return len(body), nil
}

func writeHeadRedirect(w http.ResponseWriter, r *http.Request, target string, status int) {
	capture := &headRedirectCapture{header: make(http.Header)}
	getRequest := r.Clone(r.Context())
	getRequest.Method = http.MethodGet
	http.Redirect(capture, getRequest, target, status)
	for name, values := range capture.header {
		w.Header()[name] = append([]string(nil), values...)
	}
	if w.Header().Get("Content-Length") == "" && capture.written > 0 {
		w.Header().Set("Content-Length", strconv.Itoa(capture.written))
	}
	if capture.status == 0 {
		capture.status = status
	}
	w.WriteHeader(capture.status)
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
// a trusted CIDR in security.allowlist. Downstream middleware (blocklist,
// rate limit, geoip) must check isAllowlisted() and skip enforcement for flagged
// requests. Auth middleware IGNORES this flag — authentication is always required.
// Spec: AI.md PART 11
func (s *Server) allowlistMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entries := s.appConfig.Server.Security.Allowlist
		if len(entries) > 0 && !isI2PBackendRequest(r) && !urlvar.IsTorRequest(r) {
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
		torRequest := urlvar.IsTorRequest(r)
		ip := urlvar.ClientLogLabel(r)
		if !isI2PBackendRequest(r) && !torRequest && s.ipBlocks != nil && s.ipBlocks.IsBlocked(ip) {
			s.sendNegotiatedLocalizedError(w, r, handler.CodeForbidden, "error.ip_blocked")
			return
		}
		if checker == nil || !s.appConfig.Server.Security.Blocklists.Enabled {
			next.ServeHTTP(w, r)
			return
		}
		blocked := ip != "" && !torRequest && checker.IsBlocked(ip)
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
	const requestFloodMultiplier = 10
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
	if s.appConfig == nil {
		return false
	}
	class := requestFloodClass(r)
	limits := s.appConfig.Server.RateLimit
	globalThreshold := multipliedFloodThreshold(limits.GlobalBurst, requestFloodMultiplier, 240)
	classThreshold := floodClassThreshold(class, limits, requestFloodMultiplier)
	return s.recordFloodWindowRequest(ip, class, time.Now(), globalThreshold, classThreshold)
}

func (s *Server) recordFloodWindowRequest(ip, class string, now time.Time, globalThreshold, classThreshold int) bool {
	const requestFloodWindow = time.Minute
	s.floodMu.Lock()
	defer s.floodMu.Unlock()
	requests := s.floodRequests[ip]
	cutoff := now.Add(-requestFloodWindow)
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
		return false
	}
	pruneFloodState(s, cutoff)
	detected := len(kept) > globalThreshold || counts[class] > classThreshold
	if detected {
		s.floodTriggered[ip] = now
	}
	return detected
}

func pruneFloodState(s *Server, cutoff time.Time) {
	for ip, triggered := range s.floodTriggered {
		if !triggered.After(cutoff) {
			delete(s.floodTriggered, ip)
		}
	}
	for ip, requests := range s.floodRequests {
		if len(requests) == 0 || requests[len(requests)-1].at.Before(cutoff) {
			delete(s.floodRequests, ip)
		}
	}
}

func floodClassThreshold(class string, limits config.RateLimitConfig, multiplier int) int {
	classLimits := map[string]config.RateLimitClassConfig{
		"read": limits.Read, "write": limits.Write, "health": limits.Health,
	}
	defaults := map[string]config.RateLimitClassConfig{
		"read":   {Requests: 120, Window: 60},
		"write":  {Requests: 10, Window: 60},
		"health": {Requests: 120, Window: 60},
	}
	limit, ok := classLimits[class]
	if !ok {
		return multipliedFloodThreshold(120, multiplier, 120)
	}
	if limit.Requests <= 0 {
		limit.Requests = defaults[class].Requests
	}
	if limit.Window <= 0 {
		limit.Window = defaults[class].Window
	}
	perMinute := normalizedFloodRequestsPerMinute(limit.Requests, limit.Window)
	return multipliedFloodThreshold(perMinute, multiplier, defaults[class].Requests)
}

func normalizedFloodRequestsPerMinute(requests, windowSeconds int) int {
	maxInt := int64(^uint(0) >> 1)
	count, window := int64(requests), int64(windowSeconds)
	quotient, remainder := count/window, count%window
	if quotient > maxInt/60 {
		return int(maxInt)
	}
	normalized := quotient * 60
	partial := (remainder*60 + window - 1) / window
	if normalized > maxInt-partial {
		return int(maxInt)
	}
	normalized += partial
	if normalized < 1 {
		return 1
	}
	return int(normalized)
}

func multipliedFloodThreshold(value, multiplier, fallback int) int {
	if value <= 0 {
		value = fallback
	}
	maxInt := int(^uint(0) >> 1)
	if value > maxInt/multiplier {
		return maxInt
	}
	return value * multiplier
}

func (s *Server) handleRequestFlood(r *http.Request) bool {
	const requestFloodMultiplier = 10
	const requestFloodWindow = time.Minute
	const requestFloodBlockDuration = time.Hour

	torRequest := urlvar.IsTorRequest(r)
	ip := urlvar.ClientLogLabel(r)
	if isI2PBackendRequest(r) {
		ip = "i2p:global"
	}
	blocked := false
	if isI2PBackendRequest(r) {
		blocked = true
	} else if !torRequest && s.ipBlocks != nil {
		if err := s.ipBlocks.AddTemporary(r.Context(), ip, "request flood", requestFloodBlockDuration, 1); err != nil {
			if s.logger != nil {
				s.logger.Warn("automatic IP block failed", map[string]interface{}{"error": err.Error()})
			}
		} else {
			blocked = true
		}
	}
	details := map[string]interface{}{"ip": ip, "path": r.URL.Path, "class": requestFloodClass(r), "window": requestFloodWindow.String(), "multiplier": requestFloodMultiplier}
	if s.logger != nil {
		subjectType := "ip"
		if isI2PBackendRequest(r) {
			subjectType = "i2p"
		} else if torRequest {
			subjectType = "tor"
		}
		s.logger.Audit("abuse.request_flood", "", subjectType, ip, "success", details)
	}
	event, shouldSendSecurityAlert := requestFloodEmailEvent(true, blocked, s.appConfig.Server.Notifications.Email.Events)
	if shouldSendSecurityAlert && s.emailService != nil && s.emailService.TransportAvailable() {
		to := s.appConfig.Server.Contact.Security.Email
		if to == "" {
			to = s.appConfig.Server.Contact.Admin.Email
		}
		if to != "" {
			go func() {
				if err := s.emailService.Send("security_alert", to, map[string]string{"event": event, "ip": ip, "details": fmt.Sprintf("Class %s exceeded %dx its limit within %s; temporary block applied: %t", details["class"], requestFloodMultiplier, requestFloodWindow, blocked)}); err != nil && s.logger != nil {
					s.logger.Warn("request flood alert email failed", map[string]interface{}{"error": err.Error()})
				}
			}()
		}
	}
	return blocked
}

func requestFloodEmailEvent(autoAlert, blocked bool, events config.EmailEventsConfig) (string, bool) {
	if autoAlert {
		return "Abuse Detection", true
	}
	return "IP blocked", blocked && events.IPBlocked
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
			policy.UnknownBehavior != "block" && policy.TorBehavior != "block" {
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
			s.sendNegotiatedLocalizedError(w, r, handler.CodeForbidden, "error.country_blocked")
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

func secFetchValidationMiddleware(next http.Handler) http.Handler {
	return (&Server{}).secFetchValidationMiddleware(next)
}

// secFetchValidationMiddleware validates Sec-Fetch-* request headers on frontend
// routes per AI.md PART 11. Validation is "present-and-bad reject only": absent
// headers are treated as a legacy-browser pass-through.
//
// Rules per PART 11:
//   - Sec-Fetch-Site: reject cross-site on frontend POST/PUT/PATCH/DELETE without Bearer token.
//   - Sec-Fetch-Mode: backend API requests bypass frontend Sec-Fetch validation.
//   - Sec-Fetch-Dest: reject iframe on endpoints not in frame-ancestors allow-list.
func (s *Server) secFetchValidationMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") || isMCPPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		// Sec-Fetch-Site rejects cross-site frontend mutations before token parsing.
		site := r.Header.Get("Sec-Fetch-Site")
		if site == "cross-site" {
			switch r.Method {
			case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
				if r.Header.Get("Authorization") == "" {
					csrfDeny(w, r, "cross_site", r.URL.Path, s.logger)
					return
				}
			}
		}

		// Sec-Fetch-Mode: block navigate fetches to /api/* — indicates unintended top-level nav
		mode := r.Header.Get("Sec-Fetch-Mode")
		if mode == "navigate" && strings.HasPrefix(r.URL.Path, "/api/") {
			s.sendNegotiatedLocalizedError(w, r, handler.CodeForbidden, "error.api_navigation_blocked")
			return
		}

		next.ServeHTTP(w, r)
	})
}
