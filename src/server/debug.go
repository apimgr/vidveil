// SPDX-License-Identifier: MIT
package server

import (
	"encoding/json"
	"expvar"
	"fmt"
	"html/template"
	"net/http"
	"net/http/pprof"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/apimgr/vidveil/src/common/httputil"
	"github.com/apimgr/vidveil/src/common/i18n"
	"github.com/apimgr/vidveil/src/common/servertiming"
	"github.com/apimgr/vidveil/src/common/version"
	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/mode"
	"github.com/apimgr/vidveil/src/server/handler"
	"github.com/apimgr/vidveil/src/server/service/cache"
	"github.com/apimgr/vidveil/src/server/service/database"
	"github.com/apimgr/vidveil/src/server/service/urlvar"
	"github.com/go-chi/chi/v5"
)

// registerDebugRoutes registers debug endpoints (--debug/DEBUG=true only)
func (s *Server) registerDebugRoutes(r chi.Router) {
	if !mode.IsDebugEnabled() {
		return
	}

	r.Route("/debug", func(r chi.Router) {
		r.Group(func(r chi.Router) {
			r.Use(s.debugPprofMiddleware)
			r.Use(s.requireOperatorToken)
			r.Get("/pprof", pprof.Index)
			r.Get("/pprof/cmdline", s.handleDebugCmdline)
			r.Get("/pprof/profile", pprof.Profile)
			r.Get("/pprof/symbol", pprof.Symbol)
			r.Post("/pprof/symbol", pprof.Symbol)
			r.Get("/pprof/trace", pprof.Trace)
			r.Get("/pprof/heap", pprof.Handler("heap").ServeHTTP)
			r.Get("/pprof/goroutine", pprof.Handler("goroutine").ServeHTTP)
			r.Get("/pprof/allocs", pprof.Handler("allocs").ServeHTTP)
			r.Get("/pprof/block", pprof.Handler("block").ServeHTTP)
			r.Get("/pprof/mutex", pprof.Handler("mutex").ServeHTTP)
			r.Get("/pprof/threadcreate", pprof.Handler("threadcreate").ServeHTTP)
		})

		r.Group(func(r chi.Router) {
			r.Use(s.debugRuntimeMiddleware)
			r.Use(s.requireOperatorToken)
			r.Get("/vars", s.handleDebugVars)
		})

		// Custom debug endpoints
		r.Group(func(r chi.Router) {
			r.Use(s.requireOperatorToken)
			r.Get("/config", s.handleDebugConfig)
			r.Get("/routes", s.handleDebugRoutes)
			r.Get("/cache", s.handleDebugCache)
			r.Get("/db", s.handleDebugDB)
			r.Get("/scheduler", s.handleDebugScheduler)
			r.Get("/memory", s.handleDebugMemory)
			r.Get("/goroutines", s.handleDebugGoroutines)
			r.Get("/error500", s.handleDebugError500)
			r.Get("/components", s.handleDebugComponents)
		})
	})
}

func (s *Server) debugPprofMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.appConfig != nil && !s.appConfig.Debug.Pprof {
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) debugRuntimeMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.appConfig != nil && !s.appConfig.Debug.RuntimeEndpoints {
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ApplyDebugSettings updates process-wide runtime profiling according to the
// configured debug opt-in and can be called after a successful config reload.
func (s *Server) ApplyDebugSettings() {
	if s == nil || s.appConfig == nil || !mode.IsDebugEnabled() {
		runtime.SetBlockProfileRate(0)
		runtime.SetMutexProfileFraction(0)
		cache.SetDebugLogging(false)
		database.SetDebugQueryLogging(false)
		return
	}
	runtime.SetBlockProfileRate(s.appConfig.Debug.BlockProfileRate)
	runtime.SetMutexProfileFraction(s.appConfig.Debug.MutexProfileFraction)
	database.SetDebugQueryLogging(s.appConfig.Debug.LogQueries)
	cache.SetDebugLogging(s.appConfig.Debug.LogCache)
}

func (s *Server) handleDebugCmdline(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	name := filepath.Base(os.Args[0])
	if _, err := fmt.Fprint(w, name); err != nil {
		http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.server"), http.StatusInternalServerError)
	}
}

func (s *Server) handleDebugVars(w http.ResponseWriter, r *http.Request) {
	values := make(map[string]json.RawMessage)
	var marshalErr error
	expvar.Do(func(kv expvar.KeyValue) {
		if marshalErr != nil || kv.Key == "cmdline" {
			return
		}
		encoded := json.RawMessage(kv.Value.String())
		if !json.Valid(encoded) {
			marshalErr = fmt.Errorf("encode expvar %s: invalid JSON value", kv.Key)
			return
		}
		values[kv.Key] = encoded
	})
	if marshalErr != nil {
		http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.server"), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err := json.NewEncoder(w).Encode(values); err != nil {
		http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.server"), http.StatusInternalServerError)
	}
}

type debugGalleryView struct {
	Prefix      string
	Lang        string
	PageDir     string
	Theme       string
	Dir         string
	Frame       bool
	ButtonSizes []string
	InputSizes  []string
	Frames      []debugGalleryFrame
}

type debugGalleryFrame struct {
	Theme string
	Dir   string
	URL   string
}

func (s *Server) handleDebugError500(w http.ResponseWriter, r *http.Request) {
	if s.searchHandler == nil {
		handler.SendNegotiatedLocalizedError(w, r, handler.CodeServerError, "error.server")
		return
	}
	s.searchHandler.InternalErrorHandler(w, r)
}

func (s *Server) handleDebugComponents(w http.ResponseWriter, r *http.Request) {
	prefix := strings.TrimRight(urlvar.GetPathPrefix(r), "/")
	theme := httputil.QueryTextValue(r, "theme")
	if theme != "light" && theme != "auto" {
		theme = "dark"
	}
	direction := httputil.QueryTextValue(r, "dir")
	if direction != "rtl" {
		direction = "ltr"
	}
	language := i18n.DetectLocale(r)
	view := debugGalleryView{
		Prefix:      prefix,
		Lang:        language,
		PageDir:     i18n.Direction(language),
		Theme:       theme,
		Dir:         direction,
		Frame:       httputil.QueryTextValue(r, "gallery") == "1",
		ButtonSizes: []string{"sm", "lg", "xl"},
		InputSizes:  []string{"sm", "lg"},
	}
	for _, frameTheme := range []string{"dark", "light"} {
		for _, frameDirection := range []string{"ltr", "rtl"} {
			view.Frames = append(view.Frames, debugGalleryFrame{
				Theme: frameTheme,
				Dir:   frameDirection,
				URL:   fmt.Sprintf("%s/debug/components?gallery=1&theme=%s&dir=%s", prefix, frameTheme, frameDirection),
			})
		}
	}
	asset := func(path string) string {
		return strings.TrimRight(prefix, "/") + path + "?v=" + version.AssetStamp()
	}
	tmpl, err := template.New("components").Funcs(template.FuncMap{"asset": asset}).ParseFS(embeddedFS, "template/debug/components.tmpl")
	if err != nil {
		http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.server"), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	started := time.Now()
	err = tmpl.ExecuteTemplate(w, "components", view)
	servertiming.AddRender(r.Context(), time.Since(started))
	if err != nil {
		return
	}
}

func (s *Server) handleDebugConfig(w http.ResponseWriter, r *http.Request) {
	databaseConfig := map[string]interface{}{"driver": s.appConfig.Server.Database.Driver}
	databaseDriver := strings.ToLower(strings.TrimSpace(s.appConfig.Server.Database.Driver))
	if databaseDriver == "" || databaseDriver == "sqlite" || databaseDriver == "sqlite2" || databaseDriver == "sqlite3" {
		dataDir := config.GetAppPaths(s.configDir, s.dataDir).Data
		databaseConfig["sqlite_path"] = config.SQLiteDatabasePath(s.appConfig.Server.Database.URL, dataDir)
	}
	cfg := map[string]interface{}{
		"server": map[string]interface{}{
			"address": s.appConfig.Server.Address,
			"port":    s.appConfig.Server.Port,
			"mode":    s.appConfig.Server.Mode,
			"debug":   mode.IsDebugEnabled(),
		},
		"database": databaseConfig,
		"search": map[string]interface{}{
			"concurrent_requests":  s.appConfig.Search.ConcurrentRequests,
			"engine_timeout":       s.appConfig.Search.EngineTimeout,
			"results_per_page":     s.appConfig.Search.ResultsPerPage,
			"min_duration_seconds": s.appConfig.Search.MinDurationSeconds,
		},
	}

	// Per AI.md PART 14: Use 2-space indent JSON with trailing newline
	handler.WriteJSON(w, http.StatusOK, cfg)
}

func (s *Server) handleDebugRoutes(w http.ResponseWriter, r *http.Request) {
	routes := []map[string]string{}

	if err := chi.Walk(s.router, func(method string, route string, h http.Handler, middlewares ...func(http.Handler) http.Handler) error {
		routes = append(routes, map[string]string{
			"method": method,
			"route":  route,
		})
		return nil
	}); err != nil {
		http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.server"), http.StatusInternalServerError)
		return
	}

	handler.WriteJSON(w, http.StatusOK, routes)
}

func (s *Server) handleDebugCache(w http.ResponseWriter, r *http.Request) {
	// Search results use the configurable project cache TTL per AI.md PART 12.
	stats := map[string]interface{}{
		"type":   s.appConfig.Server.Cache.Type,
		"status": "active",
	}

	handler.WriteJSON(w, http.StatusOK, stats)
}

func (s *Server) handleDebugDB(w http.ResponseWriter, r *http.Request) {
	// Get database stats from migration manager if available
	store := s.migrationMgr.GetAppDatabase()
	if store == nil {
		data := map[string]interface{}{
			"status": "database not available",
		}
		handler.WriteJSON(w, http.StatusOK, data)
		return
	}

	stats := store.Stats()
	data := map[string]interface{}{
		"open_connections":    stats.OpenConnections,
		"in_use":              stats.InUse,
		"idle":                stats.Idle,
		"wait_count":          stats.WaitCount,
		"wait_duration":       stats.WaitDuration.String(),
		"max_idle_closed":     stats.MaxIdleClosed,
		"max_lifetime_closed": stats.MaxLifetimeClosed,
	}

	handler.WriteJSON(w, http.StatusOK, data)
}

func (s *Server) handleDebugScheduler(w http.ResponseWriter, r *http.Request) {
	data := s.scheduler.Stats()

	tasks := s.scheduler.ListTasks()
	taskList := make([]map[string]interface{}, 0, len(tasks))
	for _, t := range tasks {
		taskList = append(taskList, map[string]interface{}{
			"id":          t.ID,
			"name":        t.Name,
			"schedule":    t.Schedule,
			"enabled":     t.Enabled,
			"last_run":    t.LastRun,
			"last_status": t.LastResult,
			"next_run":    t.NextRun,
			"run_count":   t.RunCount,
			"fail_count":  t.FailCount,
		})
	}
	data["tasks"] = taskList

	handler.WriteJSON(w, http.StatusOK, data)
}

func (s *Server) handleDebugMemory(w http.ResponseWriter, r *http.Request) {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)

	data := map[string]interface{}{
		"alloc_mb":       m.Alloc / 1024 / 1024,
		"total_alloc_mb": m.TotalAlloc / 1024 / 1024,
		"sys_mb":         m.Sys / 1024 / 1024,
		"num_gc":         m.NumGC,
		"goroutines":     runtime.NumGoroutine(),
	}

	handler.WriteJSON(w, http.StatusOK, data)
}

func (s *Server) handleDebugGoroutines(w http.ResponseWriter, r *http.Request) {
	data := map[string]interface{}{
		"count": runtime.NumGoroutine(),
	}

	handler.WriteJSON(w, http.StatusOK, data)
}
