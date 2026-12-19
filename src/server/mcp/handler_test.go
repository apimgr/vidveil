// SPDX-License-Identifier: MIT
package mcp

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/service/urlvar"
)

func TestHandlerServesStatelessOpenAPITools(t *testing.T) {
	cfg := config.DefaultAppConfig()
	var dispatched *http.Request
	handler := OriginMiddleware(cfg, Handler(cfg, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dispatched = r
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}), nil, validTestBearer))

	response := serveMCP(t, handler, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`, "")
	if response.Code != http.StatusOK {
		t.Fatalf("tools/list status = %d, body: %s", response.Code, response.Body.String())
	}
	body := response.Body.String()
	for _, operation := range []string{`"name":"searchVideos"`, `"name":"submitServerContact"`, `"name":"proxyVideo"`} {
		if !strings.Contains(body, operation) {
			t.Fatalf("tools/list omitted OpenAPI operation %s: %s", operation, body)
		}
	}
	for _, operation := range []string{"getOperatorStatus", "debugEngines", "debugEngine", "getPreferences", "savePreferences", "exportPreferences", "importPreferences", "listOwnerTokens", "createLinkedToken", "executeMCP", "OwnerToken", "LinkedToken"} {
		if strings.Contains(body, operation) {
			t.Fatalf("tools/list exposed a protected or cookie-bound preferences operation %q: %s", operation, body)
		}
	}
	if response.Header().Get("Mcp-Session-Id") != "" {
		t.Fatal("stateless MCP response minted a session id")
	}
	operatorHandler := OriginMiddleware(cfg, Handler(cfg, http.NotFoundHandler(), func(r *http.Request) bool { return r.Header.Get("Authorization") == "Bearer operator-token" }, validTestBearer))
	operatorRequest := httptest.NewRequest(http.MethodPost, "http://api.example.test/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":3,"method":"tools/list","params":{}}`))
	setMCPHeaders(operatorRequest, `{"jsonrpc":"2.0","id":3,"method":"tools/list","params":{}}`)
	operatorRequest.Header.Set("Authorization", "Bearer operator-token")
	operatorResponse := httptest.NewRecorder()
	operatorHandler.ServeHTTP(operatorResponse, operatorRequest)
	if strings.Contains(operatorResponse.Body.String(), "getOperatorStatus") || strings.Contains(operatorResponse.Body.String(), "restoreServerBackup") || strings.Contains(operatorResponse.Body.String(), "debugEngines") || strings.Contains(operatorResponse.Body.String(), "debugEngine") {
		t.Fatalf("operator tools/list exposed a forbidden status or debug tool: %s", operatorResponse.Body.String())
	}

	debugCfg := config.DefaultAppConfig()
	debugCfg.Server.Mode = "debug"
	debugOwnerHandler := OriginMiddleware(debugCfg, Handler(debugCfg, http.NotFoundHandler(), nil, validTestBearer))
	debugOwnerResponse := serveMCP(t, debugOwnerHandler, `{"jsonrpc":"2.0","id":4,"method":"tools/list","params":{}}`, "")
	for _, operation := range []string{"getOperatorStatus", "debugEngines", "debugEngine"} {
		if strings.Contains(debugOwnerResponse.Body.String(), operation) {
			t.Fatalf("owner tools/list exposed operator-only operation %q: %s", operation, debugOwnerResponse.Body.String())
		}
	}
	debugOperatorHandler := OriginMiddleware(debugCfg, Handler(debugCfg, http.NotFoundHandler(), func(r *http.Request) bool { return r.Header.Get("Authorization") == "Bearer operator-token" }, validTestBearer))
	debugOperatorRequest := httptest.NewRequest(http.MethodPost, "http://api.example.test/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":5,"method":"tools/list","params":{}}`))
	setMCPHeaders(debugOperatorRequest, `{"jsonrpc":"2.0","id":5,"method":"tools/list","params":{}}`)
	debugOperatorRequest.Header.Set("Authorization", "Bearer operator-token")
	debugOperatorResponse := httptest.NewRecorder()
	debugOperatorHandler.ServeHTTP(debugOperatorResponse, debugOperatorRequest)
	if strings.Contains(debugOperatorResponse.Body.String(), "getOperatorStatus") || strings.Contains(debugOperatorResponse.Body.String(), "debugEngines") || strings.Contains(debugOperatorResponse.Body.String(), "debugEngine") {
		t.Fatalf("debug routes or the forbidden status operation were exposed in MCP: %s", debugOperatorResponse.Body.String())
	}

	request := httptest.NewRequest(http.MethodPost, "http://api.example.test/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"searchVideos","arguments":{"q":"needle"}}}`))
	setMCPHeaders(request, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"searchVideos","arguments":{"q":"needle"}}}`)
	request.Header.Set("Authorization", "Bearer test-token")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `\"ok\":true`) {
		t.Fatalf("tools/call response = %d %s", response.Code, response.Body.String())
	}
	if dispatched == nil || dispatched.URL.Query().Get("q") != "needle" {
		t.Fatalf("API dispatch request = %#v", dispatched)
	}
	if dispatched.Header.Get("Authorization") != "Bearer test-token" {
		t.Fatal("tool dispatch did not forward the Bearer token")
	}
}

func TestHandlerDispatchesAPIWithFreshChiRouteContext(t *testing.T) {
	cfg := config.DefaultAppConfig()
	router := chi.NewRouter()
	var dispatchedMethod string
	router.Get("/api/v1/favorites", func(w http.ResponseWriter, r *http.Request) {
		dispatchedMethod = r.Method
		w.WriteHeader(http.StatusOK)
	})
	router.Post("/api/v1/favorites", func(w http.ResponseWriter, r *http.Request) {
		dispatchedMethod = r.Method
		w.WriteHeader(http.StatusOK)
	})
	router.Post("/api/v1/server/mcp", Handler(cfg, router, nil, validTestBearer).ServeHTTP)
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"listFavorites","arguments":{}}}`
	request := httptest.NewRequest(http.MethodPost, "http://api.example.test/api/v1/server/mcp", strings.NewReader(body))
	setMCPHeaders(request, body)
	request.Header.Set("Authorization", "Bearer test-token")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("tools/call response = %d %s", response.Code, response.Body.String())
	}
	if dispatchedMethod != http.MethodGet {
		t.Fatalf("nested API dispatch method = %q, want GET", dispatchedMethod)
	}
}

func TestHandlerFiltersAndRejectsToolsOutsideTokenScope(t *testing.T) {
	cfg := config.DefaultAppConfig()
	handler := Handler(cfg, http.NotFoundHandler(), nil, validTestBearer, func(_ *http.Request, method string) bool {
		return method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
	})
	listBody := `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`
	listed := serveMCP(t, handler, listBody, "")
	if listed.Code != http.StatusOK || strings.Contains(listed.Body.String(), `"name":"submitServerContact"`) || !strings.Contains(listed.Body.String(), `"name":"searchVideos"`) {
		t.Fatalf("read-scoped tools/list did not filter mutation tools: %d %s", listed.Code, listed.Body.String())
	}
	callBody := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"submitServerContact","arguments":{}}}`
	request := httptest.NewRequest(http.MethodPost, "http://api.example.test/mcp", strings.NewReader(callBody))
	setMCPHeaders(request, callBody)
	request.Header.Set("Authorization", "Bearer test-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden || response.Header().Get("WWW-Authenticate") != `Bearer error="insufficient_scope"` {
		t.Fatalf("read-scoped mutating tool response = %d %s", response.Code, response.Body.String())
	}
}

func TestHandlerOriginValidation(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Server.Port = "18080"
	cfg.Server.TrustedProxies.Additional = []string{"127.0.0.1/32"}
	handler := OriginMiddleware(cfg, Handler(cfg, http.NotFoundHandler(), nil, validTestBearer))
	rebinding := httptest.NewRequest(http.MethodPost, "http://attacker.example:18080/mcp", strings.NewReader(`{}`))
	rebinding.Header.Set("Origin", "http://attacker.example:18080")
	rebindingResponse := httptest.NewRecorder()
	handler.ServeHTTP(rebindingResponse, rebinding)
	if rebindingResponse.Code != http.StatusForbidden {
		t.Fatalf("DNS-rebinding origin status = %d, want 403", rebindingResponse.Code)
	}

	request := httptest.NewRequest(http.MethodPost, "http://api.example.test/mcp", strings.NewReader(`{}`))
	request.Header.Set("Origin", "https://attacker.example")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("foreign origin status = %d, want 403", response.Code)
	}

	request = httptest.NewRequest(http.MethodPost, "http://api.example.test/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
	setMCPHeaders(request, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	request.Header.Set("Authorization", "Bearer test-token")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("MCP without a foreign origin status = %d, want 200: %s", response.Code, response.Body.String())
	}
}

func TestAllowedOriginTrustsLearnedReverseProxyOrigin(t *testing.T) {
	t.Setenv("DOMAIN", "")
	cfg := config.DefaultAppConfig()
	cfg.Server.Port = "80,443"
	urlvar.GlobalResolver().SetAppConfig(cfg)
	t.Cleanup(func() { urlvar.GlobalResolver().SetAppConfig(nil) })
	request := httptest.NewRequest(http.MethodPost, "http://internal:18080/mcp", nil)
	request.RemoteAddr = "127.0.0.1:12345"
	request.Header.Set("X-Forwarded-Host", "public.example.com:443")
	request.Header.Set("X-Forwarded-Proto", "https")
	request.Header.Set("X-Forwarded-Port", "443")
	origin, err := url.Parse("https://public.example.com")
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		urlvar.GlobalResolver().GetURLVars(request)
	}
	if !allowedOrigin(cfg, request, origin.String()) {
		t.Fatalf("learned reverse-proxy own origin was rejected: origins=%q trusted=%t", urlvar.GetLearnedOrigins(), urlvar.GlobalResolver().IsTrustedProxy(request))
	}
}

func TestAllowedOriginTrustsConfiguredWildcardDomain(t *testing.T) {
	t.Setenv("DOMAIN", "vidveil.example.com, www.vidveil.example.com")
	cfg := config.DefaultAppConfig()
	cfg.Server.Port = "80,443"
	urlvar.GlobalResolver().SetAppConfig(cfg)
	t.Cleanup(func() { urlvar.GlobalResolver().SetAppConfig(nil) })
	request := httptest.NewRequest(http.MethodPost, "https://vidveil.example.com/mcp", nil)
	origin := "https://api.vidveil.example.com"
	if !allowedOrigin(cfg, request, origin) {
		t.Fatalf("configured wildcard own origin was rejected: %s", origin)
	}
	if allowedOrigin(cfg, request, "https://api.other.example.net") {
		t.Fatal("origin outside configured wildcard was trusted")
	}
}

func TestHandlerRejectsSessionAndStreamingMethods(t *testing.T) {
	cfg := config.DefaultAppConfig()
	handler := OriginMiddleware(cfg, Handler(cfg, http.NotFoundHandler(), nil, validTestBearer))
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		request := httptest.NewRequest(method, "http://api.example.test/mcp", nil)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s status = %d, want 405", method, response.Code)
		}
	}
	request := httptest.NewRequest(http.MethodPost, "http://api.example.test/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
	setMCPHeaders(request, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	request.Header.Set("Authorization", "Bearer test-token")
	request.Header.Set("Mcp-Session-Id", "legacy-session-id")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("stateless request with legacy session id status = %d: %s", response.Code, response.Body.String())
	}
	if response.Header().Get("Mcp-Session-Id") != "" {
		t.Fatal("stateless server echoed a legacy session id")
	}
}

func TestHandlerMCPValidationContract(t *testing.T) {
	cfg := config.DefaultAppConfig()
	handler := OriginMiddleware(cfg, Handler(cfg, http.NotFoundHandler(), nil, validTestBearer))
	legacy := httptest.NewRequest(http.MethodPost, "http://api.example.test/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":7,"method":"initialize"}`))
	legacy.Header.Set("Authorization", "Bearer test-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, legacy)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "UnsupportedProtocolVersionError") || response.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("legacy initialize response = %d %s", response.Code, response.Body.String())
	}

	request := httptest.NewRequest(http.MethodPost, "http://api.example.test/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":8,"method":"tools/list","params":{}}`))
	setMCPHeaders(request, `{"jsonrpc":"2.0","id":8,"method":"tools/list","params":{}}`)
	request.Header.Set("Authorization", "Bearer test-token")
	request.Header.Del("MCP-Protocol-Version")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `-32020`) {
		t.Fatalf("missing protocol header response = %d %s", response.Code, response.Body.String())
	}
	request = httptest.NewRequest(http.MethodPost, "http://api.example.test/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":12,"method":"tools/list","params":{}}`))
	request.Header.Set("Authorization", "Bearer test-token")
	request.Header.Set("Mcp-Method", "tools/list")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `-32020`) {
		t.Fatalf("missing protocol header and body metadata response = %d %s", response.Code, response.Body.String())
	}

	request = httptest.NewRequest(http.MethodPost, "http://api.example.test/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":9,"method":"tools/list","params":{}}`))
	setMCPHeaders(request, `{"jsonrpc":"2.0","id":9,"method":"tools/list","params":{}}`)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized || response.Header().Get("WWW-Authenticate") != "Bearer" || !strings.Contains(response.Body.String(), `"error"`) {
		t.Fatalf("unauthenticated response = %d %s", response.Code, response.Body.String())
	}

	request = httptest.NewRequest(http.MethodPost, "http://api.example.test/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":10,"method":"tools/list","params":{}}`))
	setMCPHeaders(request, `{"jsonrpc":"2.0","id":10,"method":"tools/list","params":{}}`)
	request.Header.Set("Authorization", "Bearer test-token")
	request.Header.Set("Mcp-Method", "ping")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `-32020`) {
		t.Fatalf("mismatched method header response = %d %s", response.Code, response.Body.String())
	}

	request = httptest.NewRequest(http.MethodPost, "http://api.example.test/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":11,"method":"made/up","params":{}}`))
	setMCPHeaders(request, `{"jsonrpc":"2.0","id":11,"method":"made/up","params":{}}`)
	request.Header.Set("Authorization", "Bearer test-token")
	request.Header.Set("Mcp-Method", "made/up")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), `-32601`) {
		t.Fatalf("unknown method response = %d %s", response.Code, response.Body.String())
	}
}

func TestHandlerRejectsNotificationsAfterOriginAuthAndVersionChecks(t *testing.T) {
	cfg := config.DefaultAppConfig()
	handler := OriginMiddleware(cfg, Handler(cfg, http.NotFoundHandler(), nil, validTestBearer))

	request := httptest.NewRequest(http.MethodPost, "http://api.example.test/mcp", strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/cancelled"}`))
	request.Header.Set("Authorization", "Bearer test-token")
	request.Header.Set("MCP-Protocol-Version", "2026-07-28")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"id":null`) || !strings.Contains(response.Body.String(), `"code":-32600`) || !strings.Contains(response.Body.String(), `"message":"Invalid Request"`) {
		t.Fatalf("valid-version notification response = %d %s", response.Code, response.Body.String())
	}

	for _, protocol := range []string{"", "2025-11-25"} {
		request = httptest.NewRequest(http.MethodPost, "http://api.example.test/mcp", strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/cancelled"}`))
		request.Header.Set("Authorization", "Bearer test-token")
		if protocol != "" {
			request.Header.Set("MCP-Protocol-Version", protocol)
		}
		response = httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "UnsupportedProtocolVersionError") || strings.Contains(response.Body.String(), `-32600`) {
			t.Errorf("notification protocol %q response = %d %s", protocol, response.Code, response.Body.String())
		}
	}

	request = httptest.NewRequest(http.MethodPost, "http://api.example.test/mcp", strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/cancelled"}`))
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated notification status = %d, want 401", response.Code)
	}
}

func TestToolAnnotationsFollowHTTPMethod(t *testing.T) {
	get := toolAnnotations(http.MethodGet)
	if !get.ReadOnlyHint || get.IdempotentHint || get.DestructiveHint != nil {
		t.Errorf("GET annotations = %#v", get)
	}
	post := toolAnnotations(http.MethodPost)
	if post.ReadOnlyHint || post.IdempotentHint || post.DestructiveHint != nil {
		t.Errorf("POST annotations = %#v", post)
	}
	put := toolAnnotations(http.MethodPut)
	if put.ReadOnlyHint || !put.IdempotentHint || put.DestructiveHint != nil {
		t.Errorf("PUT annotations = %#v", put)
	}
	delete := toolAnnotations(http.MethodDelete)
	if delete.ReadOnlyHint || !delete.IdempotentHint || delete.DestructiveHint == nil || !*delete.DestructiveHint {
		t.Errorf("DELETE annotations = %#v", delete)
	}
}

func serveMCP(t *testing.T, handler http.Handler, body, origin string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "http://api.example.test/mcp", strings.NewReader(body))
	setMCPHeaders(request, body)
	request.Header.Set("Authorization", "Bearer test-token")
	if origin != "" {
		request.Header.Set("Origin", origin)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func validTestBearer(r *http.Request) bool {
	return r.Header.Get("Authorization") == "Bearer test-token" || r.Header.Get("Authorization") == "Bearer operator-token"
}

func setMCPHeaders(request *http.Request, body string) {
	var envelope map[string]any
	if err := json.Unmarshal([]byte(body), &envelope); err != nil {
		request.Body = io.NopCloser(strings.NewReader(body))
		return
	}
	params, ok := envelope["params"].(map[string]any)
	if !ok {
		params = make(map[string]any)
		envelope["params"] = params
	}
	params["_meta"] = map[string]any{
		"io.modelcontextprotocol/clientCapabilities": map[string]any{"sampling": map[string]any{}},
		"io.modelcontextprotocol/protocolVersion":    "2026-07-28",
	}
	encodedBody, err := json.Marshal(envelope)
	if err == nil {
		body = string(encodedBody)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	request.Header.Set("MCP-Protocol-Version", "2026-07-28")
	method, _ := envelope["method"].(string)
	request.Header.Set("Mcp-Method", method)
	if method == "tools/call" {
		if name, ok := params["name"].(string); ok {
			request.Header.Set("Mcp-Name", name)
		}
	}
	request.Body = io.NopCloser(strings.NewReader(body))
}
