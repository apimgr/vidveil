// SPDX-License-Identifier: MIT
// Package mcp exposes the public OpenAPI operations through Streamable HTTP.
package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/apimgr/vidveil/src/common/version"
	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/handler"
	"github.com/apimgr/vidveil/src/server/service/urlvar"
	"github.com/apimgr/vidveil/src/swagger"
)

type OperatorAuthorizer func(*http.Request) bool
type BearerAuthorizer func(*http.Request) bool
type ScopeAuthorizer func(*http.Request, string) bool

type rpcEnvelope struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Meta   map[string]any  `json:"_meta"`
	Params struct {
		Name            string         `json:"name"`
		URI             string         `json:"uri"`
		ProtocolVersion string         `json:"protocolVersion"`
		Meta            map[string]any `json:"_meta"`
	} `json:"params"`
}

type internalDispatchKey struct{}

// WithInternalDispatch marks the nested API request created for an MCP tool
// call. Middleware still runs, while the shared outer MCP request supplies the
// rate-limit charge and CSRF is skipped because API clients use Bearer auth or
// anonymous access rather than ambient browser cookies.
func WithInternalDispatch(ctx context.Context) context.Context {
	return context.WithValue(ctx, internalDispatchKey{}, true)
}

// IsInternalDispatch reports whether a request was dispatched from an MCP tool
// through the API router, after its outer MCP request already consumed the
// shared rate-limit allowance.
func IsInternalDispatch(ctx context.Context) bool {
	value, _ := ctx.Value(internalDispatchKey{}).(bool)
	return value
}

// Handler serves MCP requests through the existing API router so API
// validation, authorization, and middleware remain in effect.
func Handler(cfg *config.AppConfig, api http.Handler, isOperator OperatorAuthorizer, isAuthenticated BearerAuthorizer, scopeAuthorizers ...ScopeAuthorizer) http.Handler {
	var scopeAllowed ScopeAuthorizer
	if len(scopeAuthorizers) > 0 {
		scopeAllowed = scopeAuthorizers[0]
	}
	streamable := newStreamableHandler(cfg, api, isOperator, scopeAllowed)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !requireMCPPost(w, r) || !requireMCPAuthentication(w, r, isAuthenticated) {
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 10<<20))
		if err != nil {
			status := http.StatusBadRequest
			if handler.IsRequestBodyTooLarge(err) {
				status = http.StatusRequestEntityTooLarge
			}
			writeRPCError(w, status, nil, -32600, "Invalid request")
			return
		}
		envelope, valid := parseRPCEnvelope(w, body)
		if !valid || !validateRPCProtocol(w, r, envelope) || !validateRPCHeaders(w, r, envelope) ||
			!supportedMethodOrError(w, envelope) || !validateRPCScope(w, r, cfg, isOperator, scopeAllowed, envelope) {
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		streamable.ServeHTTP(w, r)
	})
}

func newStreamableHandler(cfg *config.AppConfig, api http.Handler, isOperator OperatorAuthorizer, scopeAllowed ScopeAuthorizer) http.Handler {
	return sdk.NewStreamableHTTPHandler(func(r *http.Request) *sdk.Server {
		server := sdk.NewServer(&sdk.Implementation{Name: "vidveil", Version: version.GetVersion()}, &sdk.ServerOptions{})
		if cfg == nil || api == nil {
			return server
		}
		operatorAuthorized := isOperator != nil && isOperator(r)
		for _, op := range operations(cfg, r, operatorAuthorized) {
			operation := op
			if scopeAllowed != nil && !scopeAllowed(r, operation.method) {
				continue
			}
			server.AddTool(&sdk.Tool{
				Name:        operation.name,
				Description: operation.description,
				InputSchema: operation.schema,
				Annotations: toolAnnotations(operation.method),
			}, func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
				return callAPI(ctx, api, r, operation, req.Params.Arguments)
			})
		}
		return server
	}, &sdk.StreamableHTTPOptions{Stateless: true, JSONResponse: true, DisableLocalhostProtection: true})
}

func requireMCPPost(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodPost {
		return true
	}
	w.Header().Set("Allow", http.MethodPost)
	writeRPCError(w, http.StatusMethodNotAllowed, nil, -32600, "Method not allowed")
	return false
}

func requireMCPAuthentication(w http.ResponseWriter, r *http.Request, isAuthenticated BearerAuthorizer) bool {
	if isAuthenticated != nil && isAuthenticated(r) {
		return true
	}
	w.Header().Set("WWW-Authenticate", `Bearer`)
	writeRPCError(w, http.StatusUnauthorized, nil, -32000, "Unauthorized")
	return false
}

func parseRPCEnvelope(w http.ResponseWriter, body []byte) (rpcEnvelope, bool) {
	var envelope rpcEnvelope
	if json.Unmarshal(body, &envelope) != nil || envelope.Method == "" {
		writeRPCError(w, http.StatusBadRequest, envelope.ID, -32600, "Invalid request")
		return envelope, false
	}
	return envelope, true
}

func validateRPCProtocol(w http.ResponseWriter, r *http.Request, envelope rpcEnvelope) bool {
	protocol := strings.TrimSpace(r.Header.Get("MCP-Protocol-Version"))
	bodyProtocol := rpcBodyProtocol(envelope)
	initializeVersion := envelope.Params.ProtocolVersion
	legacyInitialize := envelope.Method == "initialize" && protocol == "" && bodyProtocol == "" &&
		r.Header.Get("Mcp-Method") == "" && r.Header.Get("Mcp-Name") == ""
	unsupportedVersion := (protocol != "" && protocol != "2026-07-28") ||
		(envelope.Method == "initialize" && initializeVersion != "" && initializeVersion != "2026-07-28")
	if legacyInitialize || unsupportedVersion {
		writeRPCError(w, http.StatusBadRequest, envelope.ID, -32000, "UnsupportedProtocolVersionError: supported version is 2026-07-28")
		return false
	}
	if len(envelope.ID) != 0 {
		return true
	}
	if protocol != "2026-07-28" {
		writeRPCError(w, http.StatusBadRequest, nil, -32000, "UnsupportedProtocolVersionError: supported version is 2026-07-28")
		return false
	}
	writeRPCError(w, http.StatusBadRequest, nil, -32600, "Invalid Request")
	return false
}

func rpcBodyProtocol(envelope rpcEnvelope) string {
	metadata := envelope.Meta
	if metadata == nil {
		metadata = envelope.Params.Meta
	}
	protocol, _ := metadata["io.modelcontextprotocol/protocolVersion"].(string)
	return protocol
}

func validateRPCHeaders(w http.ResponseWriter, r *http.Request, envelope rpcEnvelope) bool {
	protocol := strings.TrimSpace(r.Header.Get("MCP-Protocol-Version"))
	if protocol == "" || rpcBodyProtocol(envelope) == "" || protocol != rpcBodyProtocol(envelope) || r.Header.Get("Mcp-Method") != envelope.Method {
		writeRPCError(w, http.StatusBadRequest, envelope.ID, -32020, "HeaderMismatch")
		return false
	}
	if !requiresMCPName(envelope.Method) {
		return true
	}
	name := envelope.Params.Name
	if name == "" {
		name = envelope.Params.URI
	}
	headerName, ok := decodeMCPName(r.Header.Get("Mcp-Name"))
	if ok && name != "" && headerName == name {
		return true
	}
	writeRPCError(w, http.StatusBadRequest, envelope.ID, -32020, "HeaderMismatch")
	return false
}

func requiresMCPName(method string) bool {
	return method == "tools/call" || method == "resources/read" || method == "prompts/get"
}

func supportedMethodOrError(w http.ResponseWriter, envelope rpcEnvelope) bool {
	if supportedMethod(envelope.Method) {
		return true
	}
	writeRPCError(w, http.StatusNotFound, envelope.ID, -32601, "Method not found")
	return false
}

func validateRPCScope(w http.ResponseWriter, r *http.Request, cfg *config.AppConfig, isOperator OperatorAuthorizer, scopeAllowed ScopeAuthorizer, envelope rpcEnvelope) bool {
	if envelope.Method != "tools/call" || scopeAllowed == nil {
		return true
	}
	for _, op := range operations(cfg, r, isOperator != nil && isOperator(r)) {
		if op.name == envelope.Params.Name && !scopeAllowed(r, op.method) {
			w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope"`)
			writeRPCError(w, http.StatusForbidden, envelope.ID, -32000, "Insufficient token scope")
			return false
		}
	}
	return true
}

func supportedMethod(method string) bool {
	switch method {
	case "initialize", "ping", "tools/list", "tools/call":
		return true
	default:
		return false
	}
}

func decodeMCPName(value string) (string, bool) {
	if value == "" {
		return "", false
	}
	if strings.HasPrefix(value, "=?") {
		if !strings.HasSuffix(value, "?=") {
			return "", false
		}
		parts := strings.Split(value[2:len(value)-2], "?")
		if len(parts) != 2 || !strings.EqualFold(parts[0], "base64") {
			return "", false
		}
		decoded, err := base64.StdEncoding.DecodeString(parts[1])
		return string(decoded), err == nil && len(decoded) > 0
	}
	for _, r := range value {
		if r > 127 {
			return "", false
		}
	}
	return value, true
}

func writeRPCError(w http.ResponseWriter, status int, id any, code int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": message}})
}

// OriginMiddleware rejects foreign browser origins while allowing the request's
// own origin and explicitly configured public origins.
func OriginMiddleware(cfg *config.AppConfig, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" && !allowedOrigin(cfg, r, origin) {
			writeRPCError(w, http.StatusForbidden, nil, -32000, "Forbidden origin")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func allowedOrigin(cfg *config.AppConfig, r *http.Request, origin string) bool {
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" || parsed.User != nil || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return false
	}
	if isOwnOrigin(cfg, r, parsed) {
		return true
	}
	if cfg == nil {
		return false
	}
	for _, allowed := range cfg.Server.CORS.AllowedOrigins {
		switch strings.ToLower(strings.TrimSpace(allowed)) {
		case "*":
			continue
		case "fqdn":
			if parsed.Scheme == "https" && matchesConfiguredDomain(parsed.Hostname()) ||
				cfg.Server.Tor.OnionAddress != "" && strings.EqualFold(parsed.Hostname(), cfg.Server.Tor.OnionAddress) && parsed.Scheme == "http" {
				return true
			}
		case "remote":
			// The request's own trusted-proxy origin was handled above.
		default:
			if allowed != "" && strings.EqualFold(allowed, origin) {
				return true
			}
		}
	}
	return false
}

func matchesConfiguredDomain(host string) bool {
	for _, domain := range urlvar.GetAllDomains() {
		if name, _, err := net.SplitHostPort(domain); err == nil {
			domain = name
		}
		if strings.EqualFold(strings.TrimSuffix(host, "."), strings.TrimSuffix(strings.Trim(domain, "[]"), ".")) {
			return true
		}
	}
	return false
}

func isOwnOrigin(cfg *config.AppConfig, r *http.Request, origin *url.URL) bool {
	if cfg == nil || r == nil || origin == nil {
		return false
	}
	trusted := trustedOriginHosts(cfg)
	resolver := urlvar.GlobalResolver()
	if learnedOriginMatches(resolver, r, origin) {
		return true
	}
	host := strings.TrimSuffix(strings.ToLower(origin.Hostname()), ".")
	if host == "" || !originPortMatches(cfg, origin) {
		return false
	}
	if forwardedOriginMatches(resolver, r, host) {
		return true
	}
	wildcard := strings.TrimPrefix(strings.ToLower(urlvar.ConfiguredWildcardDomain()), "*.")
	if wildcard != "" && strings.HasSuffix(host, "."+wildcard) {
		return true
	}
	if len(urlvar.GetAllDomains()) == 0 {
		if urlvar.IsNodeIdentityHost(host) {
			return true
		}
	}
	if resolver.IsAcceptedCustomDomain(host) && !resolver.IsPrivatePeer(r) {
		return true
	}
	_, ok := trusted[host]
	return ok
}

func trustedOriginHosts(cfg *config.AppConfig) map[string]struct{} {
	trusted := make(map[string]struct{})
	for _, domain := range urlvar.GetAllDomains() {
		if name, _, err := net.SplitHostPort(domain); err == nil {
			domain = name
		}
		trusted[strings.TrimSuffix(strings.ToLower(strings.Trim(domain, "[]")), ".")] = struct{}{}
	}
	if cfg.Server.Tor.Expose && cfg.Server.Tor.OnionAddress != "" {
		trusted[strings.TrimSuffix(strings.ToLower(cfg.Server.Tor.OnionAddress), ".")] = struct{}{}
	}
	if cfg.Server.I2P.Enabled && cfg.Server.I2P.Expose && cfg.Server.I2P.Address != "" {
		trusted[strings.TrimSuffix(strings.ToLower(cfg.Server.I2P.Address), ".")] = struct{}{}
	}
	return trusted
}

func learnedOriginMatches(resolver *urlvar.URLResolver, r *http.Request, origin *url.URL) bool {
	if !resolver.IsTrustedProxy(r) {
		return false
	}
	for _, learned := range urlvar.GetLearnedOrigins() {
		if resolved, err := url.Parse(learned); err == nil && sameOrigin(origin, resolved) {
			return true
		}
	}
	return false
}

func forwardedOriginMatches(resolver *urlvar.URLResolver, r *http.Request, host string) bool {
	if !resolver.IsTrustedProxy(r) {
		return false
	}
	requestHost := resolver.RequestHost(r)
	if forwardedHost, _, err := net.SplitHostPort(requestHost); err == nil {
		requestHost = forwardedHost
	}
	requestHost = strings.TrimSuffix(strings.ToLower(strings.Trim(requestHost, "[]")), ".")
	return requestHost == host
}

func IsOwnOrigin(cfg *config.AppConfig, r *http.Request, origin *url.URL) bool {
	return isOwnOrigin(cfg, r, origin)
}

func sameOrigin(left, right *url.URL) bool {
	if left == nil || right == nil || !strings.EqualFold(left.Scheme, right.Scheme) ||
		!strings.EqualFold(strings.TrimSuffix(left.Hostname(), "."), strings.TrimSuffix(right.Hostname(), ".")) {
		return false
	}
	port := func(value *url.URL) string {
		if value.Port() != "" {
			return value.Port()
		}
		if strings.EqualFold(value.Scheme, "https") {
			return "443"
		}
		if strings.EqualFold(value.Scheme, "http") {
			return "80"
		}
		return ""
	}
	return port(left) == port(right)
}

func originPortMatches(cfg *config.AppConfig, origin *url.URL) bool {
	port := origin.Port()
	if port == "" {
		if strings.EqualFold(origin.Scheme, "https") {
			port = "443"
		} else if strings.EqualFold(origin.Scheme, "http") {
			port = "80"
		} else {
			return false
		}
	}
	httpPort, httpsPort := config.ParsePorts(cfg.Server.Port, cfg.Server.SSL.Enabled)
	if strings.EqualFold(origin.Scheme, "http") {
		if httpPort == "" {
			httpPort = "80"
		}
		return port == httpPort
	}
	if strings.EqualFold(origin.Scheme, "https") {
		if httpsPort == "" {
			httpsPort = "443"
		}
		return port == httpsPort
	}
	return false
}

type operation struct {
	name        string
	method      string
	path        string
	description string
	schema      map[string]any
	parameters  []map[string]any
	requestBody bool
	multipart   bool
	formEncoded bool
}

func toolAnnotations(method string) *sdk.ToolAnnotations {
	annotations := &sdk.ToolAnnotations{}
	switch strings.ToUpper(method) {
	case http.MethodGet:
		annotations.ReadOnlyHint = true
	case http.MethodDelete:
		annotations.ReadOnlyHint = false
		annotations.IdempotentHint = true
		destructive := true
		annotations.DestructiveHint = &destructive
	case http.MethodPut:
		annotations.ReadOnlyHint = false
		annotations.IdempotentHint = true
	case http.MethodPost, http.MethodPatch:
		annotations.ReadOnlyHint = false
	}
	return annotations
}

func operations(cfg *config.AppConfig, r *http.Request, operatorAuthorized bool) []operation {
	var document map[string]any
	if err := json.Unmarshal([]byte(swagger.GenerateMCPToolSpec(cfg, r)), &document); err != nil {
		return nil
	}
	paths, ok := document["paths"].(map[string]any)
	if !ok {
		return nil
	}
	var result []operation
	for _, path := range sortedMapKeys(paths) {
		result = append(result, pathOperations(cfg, path, paths[path], operatorAuthorized)...)
	}
	return result
}

func sortedMapKeys(values map[string]any) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func pathOperations(cfg *config.AppConfig, path string, rawMethods any, operatorAuthorized bool) []operation {
	if !isMCPToolPath(cfg, path) {
		return nil
	}
	methods, ok := rawMethods.(map[string]any)
	if !ok {
		return nil
	}
	var result []operation
	for _, method := range sortedMapKeys(methods) {
		spec, ok := methods[method].(map[string]any)
		if !ok || spec["x-admin-only"] == true && !operatorAuthorized {
			continue
		}
		if op, ok := makeOperation(path, method, spec); ok {
			result = append(result, op)
		}
	}
	return result
}

func isMCPToolPath(cfg *config.AppConfig, path string) bool {
	return strings.HasPrefix(path, cfg.APIBasePath()+"/") &&
		!strings.Contains(path, "/metrics") &&
		!strings.Contains(path, "/server/preferences") &&
		!strings.Contains(path, "/server/mcp") &&
		!strings.Contains(path, "/cli/binaries/")
}

func makeOperation(path, method string, spec map[string]any) (operation, bool) {
	name, _ := spec["operationId"].(string)
	description, _ := spec["description"].(string)
	if description == "" {
		description, _ = spec["summary"].(string)
	}
	if name == "" || description == "" {
		return operation{}, false
	}
	op := operation{name: name, method: strings.ToUpper(method), path: path, description: description, schema: map[string]any{"type": "object", "properties": map[string]any{}}}
	addOperationParameters(&op, spec)
	addOperationRequestBody(&op, spec)
	return op, true
}

func addOperationParameters(op *operation, spec map[string]any) {
	parameters, ok := spec["parameters"].([]any)
	if !ok {
		return
	}
	for _, parameter := range parameters {
		item, ok := parameter.(map[string]any)
		if !ok {
			continue
		}
		op.parameters = append(op.parameters, item)
		name, ok := item["name"].(string)
		if !ok {
			continue
		}
		properties := op.schema["properties"].(map[string]any)
		properties[name] = item["schema"]
		if item["schema"] == nil {
			properties[name] = map[string]string{"type": "string"}
		}
		if item["required"] == true {
			required, _ := op.schema["required"].([]string)
			op.schema["required"] = append(required, name)
		}
	}
}

func addOperationRequestBody(op *operation, spec map[string]any) {
	body, ok := spec["requestBody"].(map[string]any)
	if !ok {
		return
	}
	content, ok := body["content"].(map[string]any)
	if !ok {
		return
	}
	for _, format := range []struct {
		mediaType string
		multipart bool
		form      bool
	}{
		{mediaType: "application/json"},
		{mediaType: "multipart/form-data", multipart: true},
		{mediaType: "application/x-www-form-urlencoded", form: true},
	} {
		media, ok := content[format.mediaType].(map[string]any)
		if !ok {
			continue
		}
		schema, ok := media["schema"].(map[string]any)
		if !ok {
			continue
		}
		op.schema = schema
		op.requestBody = true
		op.multipart = format.multipart
		op.formEncoded = format.form
		if format.multipart {
			op.schema = multipartInputSchema(schema)
		}
		return
	}
}

func callAPI(ctx context.Context, api http.Handler, incoming *http.Request, op operation, raw json.RawMessage) (*sdk.CallToolResult, error) {
	apiRequest, err := buildMCPAPIRequest(ctx, incoming, op, raw)
	if err != nil {
		return nil, err
	}
	response := httptest.NewRecorder()
	api.ServeHTTP(response, apiRequest)
	return &sdk.CallToolResult{
		Content: []sdk.Content{&sdk.TextContent{Text: response.Body.String()}},
		IsError: response.Code < 200 || response.Code >= 300,
	}, nil
}

func buildMCPAPIRequest(ctx context.Context, incoming *http.Request, op operation, raw json.RawMessage) (*http.Request, error) {
	arguments, err := decodeMCPAPIArguments(raw)
	if err != nil {
		return nil, err
	}
	apiPath, query := mcpAPIPathAndQuery(op, arguments)
	body, contentType, err := mcpAPIRequestBody(op, arguments)
	if err != nil {
		return nil, err
	}
	ctx = context.WithValue(ctx, chi.RouteCtxKey, chi.NewRouteContext())
	ctx = WithInternalDispatch(ctx)
	apiRequest := httptest.NewRequestWithContext(ctx, op.method, apiPath+queryString(query), body)
	if op.requestBody {
		apiRequest.Header.Set("Content-Type", contentType)
	}
	if authorization := incoming.Header.Get("Authorization"); authorization != "" {
		apiRequest.Header.Set("Authorization", authorization)
	}
	apiRequest.Header.Set("Accept", "application/json")
	apiRequest.Header.Set("X-Request-Source", "mcp")
	apiRequest.RemoteAddr = incoming.RemoteAddr
	return apiRequest, nil
}

func decodeMCPAPIArguments(raw json.RawMessage) (map[string]any, error) {
	arguments := make(map[string]any)
	if len(raw) != 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &arguments); err != nil {
			return nil, fmt.Errorf("invalid tool arguments: %w", err)
		}
	}
	return arguments, nil
}

func mcpAPIPathAndQuery(op operation, arguments map[string]any) (string, url.Values) {
	apiPath := op.path
	query := url.Values{}
	for _, parameter := range op.parameters {
		name, _ := parameter["name"].(string)
		in, _ := parameter["in"].(string)
		value, exists := arguments[name]
		if !exists {
			continue
		}
		switch in {
		case "path":
			apiPath = strings.ReplaceAll(apiPath, "{"+name+"}", url.PathEscape(fmt.Sprint(value)))
		case "query":
			query.Set(name, fmt.Sprint(value))
		}
	}
	return apiPath, query
}

func mcpAPIRequestBody(op operation, arguments map[string]any) (io.Reader, string, error) {
	contentType := "application/json"
	if op.requestBody {
		if op.multipart {
			var buffer bytes.Buffer
			writer := multipart.NewWriter(&buffer)
			for key, value := range arguments {
				if key == "backup" {
					encoded, ok := value.(string)
					if !ok {
						return nil, "", fmt.Errorf("backup must be base64 encoded")
					}
					data, err := base64.StdEncoding.DecodeString(encoded)
					if err != nil {
						return nil, "", fmt.Errorf("decode backup: %w", err)
					}
					part, err := writer.CreateFormFile(key, "backup.tar.gz")
					if err != nil {
						return nil, "", err
					}
					if _, err := part.Write(data); err != nil {
						return nil, "", err
					}
				} else if err := writer.WriteField(key, fmt.Sprint(value)); err != nil {
					return nil, "", err
				}
			}
			if err := writer.Close(); err != nil {
				return nil, "", err
			}
			contentType = writer.FormDataContentType()
			return &buffer, contentType, nil
		} else if op.formEncoded {
			values := url.Values{}
			for key, value := range arguments {
				values.Set(key, fmt.Sprint(value))
			}
			contentType = "application/x-www-form-urlencoded"
			return strings.NewReader(values.Encode()), contentType, nil
		}
		encoded, err := json.Marshal(arguments)
		if err != nil {
			return nil, "", err
		}
		return bytes.NewReader(encoded), contentType, nil
	}
	return nil, contentType, nil
}

func multipartInputSchema(schema map[string]any) map[string]any {
	copySchema, err := json.Marshal(schema)
	if err != nil {
		return schema
	}
	var input map[string]any
	if json.Unmarshal(copySchema, &input) != nil {
		return schema
	}
	properties, _ := input["properties"].(map[string]any)
	if backup, ok := properties["backup"].(map[string]any); ok {
		backup["format"] = "base64"
		backup["description"] = "Backup archive encoded as base64"
	}
	return input
}

func queryString(values url.Values) string {
	if len(values) == 0 {
		return ""
	}
	return "?" + values.Encode()
}
