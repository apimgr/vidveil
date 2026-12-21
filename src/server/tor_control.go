// SPDX-License-Identifier: MIT
package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/apimgr/vidveil/src/common/httputil"
	"github.com/apimgr/vidveil/src/server/handler"
	"github.com/apimgr/vidveil/src/server/service/tor"
)

// TorControl is the interface the server uses to expose Tor process
// mutation/inspection to the loopback-only internal control channel.
// Per AI.md PART 31 "CLI-to-running-server control channel": the server
// binary is the sole owner of the embedded Tor process, so a separately
// invoked CLI subcommand reaches it over HTTP instead of touching Tor
// state directly. This is intentionally a separate, additive interface
// from handler.TorStatusChecker (which is shared across ServerHandler,
// SearchHandler, and this Server for unrelated Onion-Location/outbound
// routing concerns) so broadening it here never touches those consumers.
type TorControl interface {
	IsEnabled() bool
	IsRunning() bool
	IsStarting() bool
	GetStatus() tor.TorServiceStatus
	GetStatusString() string
	GetUptime() string
	GetOnionAddress() string
	GetInfo() map[string]interface{}
	GetControlStatus() map[string]interface{}
	RegenerateAddress() error
	GenerateVanityAddress(prefix string, workers ...int) error
	GetVanityStatus() *tor.VanityStatus
	GetVanityCandidates() []string
	CancelVanityGeneration()
	ApplyVanityAddress(address ...string) error
	ImportKeys(secretKey []byte) error
	Restart(ctx context.Context) error
	TestConnection() *tor.TestConnectionResult
}

// SetTorControl wires the live, process-owned Tor service instance into
// the internal loopback-only control channel. Separate from SetTorService
// (handler.TorStatusChecker), which feeds unrelated handler concerns.
func (s *Server) SetTorControl(t TorControl) {
	s.torControl = t
}

// isLoopbackPeer reports whether the request's immediate TCP peer is
// 127.0.0.1/::1. It MUST use the raw, unrewritten r.RemoteAddr — never
// extractClientIP/urlvar.ResolveClientIP, which are proxy-header-aware and
// would let a spoofed forwarded-for chain self-authorize (AI.md PART 12).
func isLoopbackPeer(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		// RemoteAddr without a port (e.g. in some test harnesses) — treat
		// the whole value as the host.
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (s *Server) requireTorControlAuthorization(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !isLoopbackPeer(r) || !s.isBearerOperatorToken(r) {
			handler.SendLocalizedError(w, r, "NOT_FOUND", "error.not_found")
			return
		}
		next(w, r)
	}
}

// registerTorControlRoutes mounts the internal, loopback-gated Tor control
// channel used exclusively by the `{project_name} tor ...` CLI subcommand
// (src/tor_cli.go) to reach the server-owned Tor process. Unlike
// registerDebugRoutes, these routes are ALWAYS registered — authorization
// happens per request via loopback and operator-token checks —
// since the CLI must be able to reach them whenever the server is up.
// Never under /api/{api_version}/**, never in OpenAPI/GraphQL/well-known,
// never advertised via FeaturesInfo (AI.md PART 31).
func (s *Server) registerTorControlRoutes(r chi.Router) {
	r.Route("/server/tor", func(r chi.Router) {
		r.MethodNotAllowed(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			handler.SendLocalizedError(w, r, "NOT_FOUND", "error.not_found")
		}))
		r.Get("/status", s.requireTorControlAuthorization(s.handleTorControlStatus))
		r.Post("/validate", s.requireTorControlAuthorization(s.handleTorControlValidate))
		r.Post("/restart", s.requireTorControlAuthorization(s.handleTorControlRestart))
		r.Post("/regenerate", s.requireTorControlAuthorization(s.handleTorControlRegenerate))
		r.Post("/vanity/start", s.requireTorControlAuthorization(s.handleTorControlVanityStart))
		r.Post("/vanity/stop", s.requireTorControlAuthorization(s.handleTorControlVanityStop))
		r.Post("/vanity/apply", s.requireTorControlAuthorization(s.handleTorControlVanityApply))
		r.Post("/import-keys", s.requireTorControlAuthorization(s.handleTorControlImportKeys))
	})
}

func (s *Server) sendTorControlError(w http.ResponseWriter, r *http.Request, operation string, err error) {
	if s.logger != nil {
		s.logger.Error("Tor control operation failed", map[string]interface{}{
			"operation": operation,
			"error":     err.Error(),
		})
	}
	handler.SendLocalizedError(w, r, "SERVER_ERROR", "error.server")
}

func (s *Server) handleTorControlStatus(w http.ResponseWriter, r *http.Request) {
	if s.torControl == nil {
		handler.SendLocalizedError(w, r, "NOT_FOUND", "error.not_found")
		return
	}
	handler.SendOK(w, s.torControl.GetControlStatus())
}

func (s *Server) handleTorControlValidate(w http.ResponseWriter, r *http.Request) {
	if s.torControl == nil {
		handler.SendLocalizedError(w, r, "NOT_FOUND", "error.not_found")
		return
	}
	result := s.torControl.TestConnection()
	errors := make([]map[string]string, 0)
	if !result.Connected {
		errors = append(errors, map[string]string{"field": "tor", "message": result.Message})
	}
	handler.SendOK(w, map[string]interface{}{
		"valid":  result.Connected,
		"errors": errors,
	})
}

func (s *Server) handleTorControlRestart(w http.ResponseWriter, r *http.Request) {
	if s.torControl == nil {
		handler.SendLocalizedError(w, r, "NOT_FOUND", "error.not_found")
		return
	}
	if err := s.torControl.Restart(r.Context()); err != nil {
		if s.logger != nil {
			s.logger.Error("Tor control operation failed", map[string]interface{}{"operation": "restart", "error": err.Error()})
		}
		handler.SendLocalizedError(w, r, "SERVER_ERROR", "error.server")
		return
	}
	handler.SendOK(w, map[string]interface{}{
		"restarted":     true,
		"onion_address": s.torControl.GetOnionAddress(),
	})
}

func (s *Server) handleTorControlRegenerate(w http.ResponseWriter, r *http.Request) {
	if s.torControl == nil {
		handler.SendLocalizedError(w, r, "NOT_FOUND", "error.not_found")
		return
	}
	var req struct {
		Confirm bool `json:"confirm"`
	}
	if err := decodeTorControlRequest(w, r, &req); err != nil {
		sendTorControlDecodeError(w, r, err)
		return
	}
	if !req.Confirm {
		handler.SendLocalizedError(w, r, "VALIDATION_FAILED", "error.invalid_input")
		return
	}
	previousAddress := s.torControl.GetOnionAddress()
	if err := s.torControl.RegenerateAddress(); err != nil {
		s.sendTorControlError(w, r, "regenerate", err)
		return
	}
	handler.SendOK(w, map[string]interface{}{
		"onion_address":    s.torControl.GetOnionAddress(),
		"previous_address": previousAddress,
	})
}

type torVanityStartRequest struct {
	Prefix  string `json:"prefix"`
	Workers int    `json:"workers,omitempty"`
}

func (s *Server) handleTorControlVanityStart(w http.ResponseWriter, r *http.Request) {
	if s.torControl == nil {
		handler.SendLocalizedError(w, r, "NOT_FOUND", "error.not_found")
		return
	}
	var req torVanityStartRequest
	if err := decodeTorControlRequest(w, r, &req); err != nil {
		sendTorControlDecodeError(w, r, err)
		return
	}
	if req.Prefix == "" || len(req.Prefix) > 6 {
		handler.SendLocalizedError(w, r, "VALIDATION_FAILED", "error.invalid_input")
		return
	}
	for _, char := range strings.ToLower(req.Prefix) {
		if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyz234567", char) {
			handler.SendLocalizedError(w, r, "VALIDATION_FAILED", "error.invalid_input")
			return
		}
	}
	if req.Workers < 0 || req.Workers > runtime.NumCPU() {
		handler.SendLocalizedError(w, r, "VALIDATION_FAILED", "error.invalid_input")
		return
	}
	if err := s.torControl.GenerateVanityAddress(req.Prefix, req.Workers); err != nil {
		if strings.Contains(err.Error(), "already running") {
			handler.SendLocalizedError(w, r, "CONFLICT", "error.generic")
			return
		}
		s.sendTorControlError(w, r, "vanity_start", err)
		return
	}
	status := s.torControl.GetVanityStatus()
	workers := 1
	if status != nil && status.Workers > 0 {
		workers = status.Workers
	}
	w.WriteHeader(http.StatusAccepted)
	handler.SendOK(w, map[string]interface{}{"state": "running", "prefix": strings.ToLower(req.Prefix), "workers": workers})
}

func (s *Server) handleTorControlVanityApply(w http.ResponseWriter, r *http.Request) {
	if s.torControl == nil {
		handler.SendLocalizedError(w, r, "NOT_FOUND", "error.not_found")
		return
	}
	var req struct {
		Address string `json:"address"`
		Confirm bool   `json:"confirm"`
	}
	if err := decodeTorControlRequest(w, r, &req); err != nil {
		sendTorControlDecodeError(w, r, err)
		return
	}
	if !req.Confirm {
		handler.SendLocalizedError(w, r, "VALIDATION_FAILED", "error.invalid_input")
		return
	}
	if err := s.torControl.ApplyVanityAddress(req.Address); err != nil {
		if strings.Contains(err.Error(), "ambiguous") {
			handler.SendLocalizedError(w, r, "CONFLICT", "error.generic")
			return
		}
		if strings.Contains(err.Error(), "no matching vanity candidate") {
			handler.SendLocalizedError(w, r, "NOT_FOUND", "error.not_found")
			return
		}
		s.sendTorControlError(w, r, "vanity_apply", err)
		return
	}
	handler.SendOK(w, map[string]interface{}{
		"onion_address": s.torControl.GetOnionAddress(),
	})
}

func (s *Server) handleTorControlVanityStop(w http.ResponseWriter, r *http.Request) {
	if s.torControl == nil {
		handler.SendLocalizedError(w, r, "NOT_FOUND", "error.not_found")
		return
	}
	status := s.torControl.GetVanityStatus()
	stopped := status != nil && status.Active
	s.torControl.CancelVanityGeneration()
	candidates := s.torControl.GetVanityCandidates()
	handler.SendOK(w, map[string]interface{}{"stopped": stopped, "candidates": candidates})
}

type torImportKeysRequest struct {
	Path    string `json:"path"`
	Confirm bool   `json:"confirm"`
}

func decodeTorControlRequest(w http.ResponseWriter, r *http.Request, target interface{}) error {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return http.ErrNotSupported
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing interface{}
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return errors.New("request body contains multiple JSON values")
		}
		return err
	}
	return httputil.NormalizeTextFields(target)
}

func sendTorControlDecodeError(w http.ResponseWriter, r *http.Request, err error) {
	if handler.IsRequestBodyTooLarge(err) {
		handler.SendRequestBodyTooLarge(w, r)
		return
	}
	handler.SendLocalizedError(w, r, "VALIDATION_FAILED", "error.invalid_input")
}

func (s *Server) handleTorControlImportKeys(w http.ResponseWriter, r *http.Request) {
	if s.torControl == nil {
		handler.SendLocalizedError(w, r, "NOT_FOUND", "error.not_found")
		return
	}
	var req torImportKeysRequest
	if err := decodeTorControlRequest(w, r, &req); err != nil {
		sendTorControlDecodeError(w, r, err)
		return
	}
	req.Path = strings.TrimSpace(req.Path)
	if !req.Confirm || !filepath.IsAbs(req.Path) {
		handler.SendLocalizedError(w, r, "VALIDATION_FAILED", "error.invalid_input")
		return
	}
	keyDir := filepath.Clean(req.Path)
	info, err := os.Stat(keyDir)
	if err != nil || !info.IsDir() {
		handler.SendLocalizedError(w, r, "VALIDATION_FAILED", "error.invalid_input")
		return
	}
	secretKey, err := os.ReadFile(filepath.Join(keyDir, "hs_ed25519_secret_key"))
	if err != nil || len(secretKey) < 64 {
		handler.SendLocalizedError(w, r, "VALIDATION_FAILED", "error.invalid_input")
		return
	}
	if err := s.torControl.ImportKeys(secretKey); err != nil {
		s.sendTorControlError(w, r, "import_keys", err)
		return
	}
	handler.SendOK(w, map[string]interface{}{
		"onion_address": s.torControl.GetOnionAddress(),
	})
}
