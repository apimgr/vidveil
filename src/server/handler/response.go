// SPDX-License-Identifier: MIT
// AI.md PART 9: Error Handling & Response Format
// AI.md PART 11: Security - Secure Cookie Handling

package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/apimgr/vidveil/src/common/apiroute"
	commonhttputil "github.com/apimgr/vidveil/src/common/httputil"
	"github.com/apimgr/vidveil/src/common/i18n"
	"github.com/apimgr/vidveil/src/common/outsan"
	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/mode"
	"github.com/apimgr/vidveil/src/server/service/urlvar"
)

// SetBearerChallenge advertises the native Bearer authentication failure
// details required by AI.md PART 8 without echoing the supplied credential.
func SetBearerChallenge(w http.ResponseWriter, errorCode string) {
	challenge := `Bearer realm="vidveil"`
	switch errorCode {
	case "invalid_token":
		challenge += `, error="invalid_token"`
	case "insufficient_scope":
		challenge = `Bearer error="insufficient_scope"`
	}
	w.Header().Set("WWW-Authenticate", challenge)
}

// injectLocaleData populates Lang and Dir on template data per AI.md PART 30
// (<html lang="{{.Lang}}" dir="{{.Dir}}">). Locale resolution: ?lang= query,
// "lang" cookie, then the first acceptable Accept-Language tag, otherwise
// the default locale.
func injectLocaleData(r *http.Request, data map[string]interface{}) {
	if data == nil || r == nil {
		return
	}
	if _, ok := data["Lang"]; !ok {
		data["Lang"] = resolveLocale(r)
	}
	if _, ok := data["Dir"]; !ok {
		data["Dir"] = i18n.Direction(data["Lang"].(string))
	}
	if _, ok := data["LanguageName"]; !ok {
		name := "English"
		if locale, exists := i18n.LocaleInfoFor(data["Lang"].(string)); exists {
			name = locale.NativeName
		}
		data["LanguageName"] = name
	}
}

// resolveLocale returns the locale for a request. Prefers the value set by
// i18n.LanguageMiddleware in the request context (primary path); falls back to
// direct header/cookie/query inspection when the middleware is not in the chain.
func resolveLocale(r *http.Request) string {
	return i18n.GlobalTranslator().GetLocale(r)
}

// newSecureCookie creates a cookie with proper security flags per AI.md PART 11.
func newSecureCookie(name, value, path string, maxAge int, secure bool) *http.Cookie {
	cookie := &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     path,
		MaxAge:   maxAge,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
	}
	return cookie
}

// newSecureCookieStrict creates a cookie with SameSite=Strict per AI.md PART 11
// Use for sensitive operations like pending 2FA tokens
func newSecureCookieStrict(name, value, path string, maxAge int, secure bool) *http.Cookie {
	cookie := &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     path,
		MaxAge:   maxAge,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   secure,
	}
	return cookie
}

// deleteCookie creates a cookie that deletes an existing cookie
func deleteCookie(name, path string) *http.Cookie {
	return &http.Cookie{
		Name:   name,
		Value:  "",
		Path:   path,
		MaxAge: -1,
	}
}

// APIResponse is the unified response structure per AI.md PART 9
// Details carries optional structured context for validation errors and similar
// (e.g. {"field":"email","rule":"format"}). It is omitted when not needed.
type APIResponse struct {
	OK      bool   `json:"ok"`
	Data    any    `json:"data,omitempty"`
	Error   string `json:"error,omitempty"`
	Message string `json:"message,omitempty"`
	Details any    `json:"details,omitempty"`
}

// RouteResponseMiddleware serializes negotiated API text from the registered
// route's response model and primary/message metadata.
func RouteResponseMiddleware(route apiroute.Route, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if route.Binary != "" {
			if originalPath(r) != "" && strings.HasSuffix(originalPath(r), ".txt") {
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, "ERROR: NOT_FOUND: Binary routes do not have a text representation\n")
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		if route.OperationID == "getServerHealth" && getAPIResponseFormat(r) == "text" {
			next.ServeHTTP(w, r)
			return
		}
		if route.SkipText || strings.Contains(r.Header.Get("Accept"), "text/event-stream") || getAPIResponseFormat(r) != "text" {
			next.ServeHTTP(w, r)
			return
		}

		request := r.Clone(context.WithValue(r.Context(), OriginalPathKey, r.URL.Path))
		request.Header = r.Header.Clone()
		request.Header.Set("Accept", "application/json")
		captured := httptest.NewRecorder()
		next.ServeHTTP(captured, request)
		for name, values := range captured.Header() {
			if strings.EqualFold(name, "Content-Type") || strings.EqualFold(name, "Content-Length") {
				continue
			}
			for _, value := range values {
				w.Header().Add(name, value)
			}
		}
		status := captured.Code
		if status == 0 {
			status = http.StatusOK
		}
		if status == http.StatusNoContent {
			w.WriteHeader(status)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, routeTextBody(route, captured.Body.Bytes(), status))
	})
}

func originalPath(r *http.Request) string {
	if path, ok := r.Context().Value(OriginalPathKey).(string); ok {
		return path
	}
	return r.URL.Path
}

func routeTextBody(route apiroute.Route, body []byte, status int) string {
	if status == http.StatusNoContent {
		return ""
	}
	if len(body) == 0 && status < http.StatusBadRequest {
		return fmt.Sprintf("OK: %s\n", routeMessage(route, nil))
	}
	var value any
	if err := json.Unmarshal(body, &value); err != nil {
		return strings.TrimRight(string(body), "\r\n") + "\n"
	}
	root, _ := value.(map[string]any)
	if status >= http.StatusBadRequest {
		return routeTextError(root, status)
	}
	return routeTextSuccess(route, root, value)
}

func routeTextError(root map[string]any, status int) string {
	code, _ := root["error"].(string)
	message, _ := root["message"].(string)
	if code == "" {
		code = "SERVER_ERROR"
	}
	if message == "" {
		message = http.StatusText(status)
	}
	return fmt.Sprintf("ERROR: %s: %s\n", code, message)
}

func routeTextSuccess(route apiroute.Route, root map[string]any, value any) string {
	if route.OperationID == "getServerHealth" {
		data := value
		if root != nil {
			if wrapped, found := root["data"]; found {
				data = wrapped
			}
		}
		return flattenTypedText(data, "", nil, responseDataModel(route.Response))
	}
	data, hasData := root["data"]
	if !hasData {
		data = value
	}
	message := routeMessage(route, root)
	if route.Primary != "" {
		if object, ok := data.(map[string]any); ok {
			if primary, found := object[route.Primary]; found {
				return bareText(primary)
			}
		}
	}
	switch collection := data.(type) {
	case []any:
		return routeTextCollection(route, collection, message)
	case map[string]any:
		return routeTextObject(route, collection, message)
	default:
		if data == nil || data == "" {
			return fmt.Sprintf("OK: %s\n", message)
		}
		return fmt.Sprintf("OK: %s\ndata: %v\n", message, data)
	}
}

func routeMessage(route apiroute.Route, root map[string]any) string {
	if root != nil {
		if message, ok := root["message"].(string); ok && message != "" {
			return message
		}
	}
	if route.Message != "" {
		return route.Message
	}
	return operationMessage(route.Method)
}

func routeTextCollection(route apiroute.Route, collection []any, message string) string {
	if len(collection) == 0 {
		return fmt.Sprintf("OK: %s\n", message)
	}
	if _, objects := collection[0].(map[string]any); !objects {
		var b strings.Builder
		fmt.Fprintf(&b, "OK: %d items found\n", len(collection))
		for _, item := range collection {
			b.WriteString(bareText(item))
		}
		return b.String()
	}
	var b strings.Builder
	fmt.Fprintf(&b, "OK: %d items found\n", len(collection))
	for index, item := range collection {
		if index > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(flattenTypedText(item, "", nil, responseDataElementModel(route.Response)))
	}
	return b.String()
}

func routeTextObject(route apiroute.Route, collection map[string]any, message string) string {
	if len(collection) == 0 {
		return fmt.Sprintf("OK: %s\n", message)
	}
	return fmt.Sprintf("OK: %s\n", message) + flattenTypedText(collection, "", nil, responseDataModel(route.Response))
}

func operationMessage(method string) string {
	switch strings.ToUpper(method) {
	case http.MethodGet, http.MethodHead:
		return "Retrieved successfully"
	case http.MethodPost:
		return "Created successfully"
	case http.MethodPut, http.MethodPatch:
		return "Updated successfully"
	case http.MethodDelete:
		return "Deleted successfully"
	default:
		return "OK"
	}
}

func bareText(value any) string {
	if value == nil {
		return "\n"
	}
	return fmt.Sprint(value) + "\n"
}

func flattenTypedText(value any, prefix string, preferred []string, model reflect.Type) string {
	var b strings.Builder
	write := func(key string, item any) {
		itemModel := modelFieldType(model, strings.TrimPrefix(key, prefix+"."))
		if nested, ok := item.(map[string]any); ok {
			b.WriteString(flattenTypedText(nested, key, nil, itemModel))
			return
		}
		if list, ok := item.([]any); ok {
			parts := make([]string, 0, len(list))
			for _, part := range list {
				parts = append(parts, fmt.Sprint(part))
			}
			fmt.Fprintf(&b, "%s: %s\n", key, strings.Join(parts, ", "))
			return
		}
		fmt.Fprintf(&b, "%s: %v\n", key, item)
	}
	switch object := value.(type) {
	case map[string]any:
		for _, key := range orderedModelKeys(object, model, preferred) {
			name := key
			if prefix != "" {
				name = prefix + "." + key
			}
			write(name, object[key])
		}
	case []any:
		for _, item := range object {
			write(prefix, item)
		}
	default:
		if prefix != "" {
			write(prefix, object)
		}
	}
	return b.String()
}

func orderedModelKeys(object map[string]any, model reflect.Type, preferred []string) []string {
	if len(preferred) == 0 {
		preferred = modelFieldNames(model)
	}
	keys := make([]string, 0, len(object))
	seen := make(map[string]bool, len(object))
	for _, key := range preferred {
		if _, ok := object[key]; ok {
			keys = append(keys, key)
			seen[key] = true
		}
	}
	remaining := make([]string, 0, len(object)-len(keys))
	for key := range object {
		if !seen[key] {
			remaining = append(remaining, key)
		}
	}
	sort.Strings(remaining)
	return append(keys, remaining...)
}

func responseDataModel(response any) reflect.Type {
	typeOf := reflect.TypeOf(response)
	for typeOf != nil && typeOf.Kind() == reflect.Pointer {
		typeOf = typeOf.Elem()
	}
	if typeOf == nil || typeOf.Kind() != reflect.Struct {
		return nil
	}
	for index := 0; index < typeOf.NumField(); index++ {
		if strings.EqualFold(typeOf.Field(index).Name, "Data") {
			return typeOf.Field(index).Type
		}
	}
	return typeOf
}

func responseDataElementModel(response any) reflect.Type {
	typeOf := responseDataModel(response)
	for typeOf != nil && (typeOf.Kind() == reflect.Pointer || typeOf.Kind() == reflect.Slice || typeOf.Kind() == reflect.Array) {
		if typeOf.Kind() == reflect.Pointer {
			typeOf = typeOf.Elem()
		} else {
			typeOf = typeOf.Elem()
		}
	}
	return typeOf
}

func modelFieldNames(model reflect.Type) []string {
	model = dereferenceType(model)
	if model == nil || model.Kind() != reflect.Struct {
		return nil
	}
	names := make([]string, 0, model.NumField())
	for index := 0; index < model.NumField(); index++ {
		name := strings.Split(model.Field(index).Tag.Get("json"), ",")[0]
		if name == "" {
			name = model.Field(index).Name
		}
		if name != "-" {
			names = append(names, name)
		}
	}
	return names
}

func modelFieldType(model reflect.Type, fieldName string) reflect.Type {
	model = dereferenceType(model)
	if model == nil || model.Kind() != reflect.Struct {
		return nil
	}
	for index := 0; index < model.NumField(); index++ {
		field := model.Field(index)
		name := strings.Split(field.Tag.Get("json"), ",")[0]
		if name == "" {
			name = field.Name
		}
		if name == fieldName {
			return field.Type
		}
	}
	return nil
}

func dereferenceType(model reflect.Type) reflect.Type {
	for model != nil && model.Kind() == reflect.Pointer {
		model = model.Elem()
	}
	return model
}

type deferredStatusResponseWriter struct {
	http.ResponseWriter
	preferred int
	wrote     bool
}

func withResponseStatus(w http.ResponseWriter, status int) http.ResponseWriter {
	return &deferredStatusResponseWriter{ResponseWriter: w, preferred: status}
}

func (w *deferredStatusResponseWriter) WriteHeader(status int) {
	if w.wrote {
		return
	}
	if status < http.StatusBadRequest && w.preferred != 0 {
		status = w.preferred
	}
	w.wrote = true
	w.ResponseWriter.WriteHeader(status)
}

func (w *deferredStatusResponseWriter) Write(data []byte) (int, error) {
	if !w.wrote {
		status := w.preferred
		if status == 0 {
			status = http.StatusOK
		}
		w.WriteHeader(status)
	}
	return w.ResponseWriter.Write(data)
}

// marshalPublicJSON is the shared sanitization chokepoint for every public
// JSON response, including canonical success and error envelopes.
func marshalPublicJSON(data any) ([]byte, error) {
	production := config.IsProductionMode() && !mode.IsDebugEnabled()
	return json.MarshalIndent(outsan.Sanitize(addDebugErrorContext(data), production), "", "  ")
}

func sanitizePublicTemplateData(data any) any {
	return outsan.SanitizeValue(data, config.IsProductionMode() && !mode.IsDebugEnabled())
}

func addDebugErrorContext(data any) any {
	if !mode.IsDebugEnabled() {
		return data
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		return data
	}
	var response map[string]any
	if err := json.Unmarshal(encoded, &response); err != nil || response["ok"] != false {
		return data
	}
	debug, ok := response["_debug"].(map[string]any)
	if !ok {
		debug = make(map[string]any)
	}
	if code, ok := response["error"].(string); ok && code != "" {
		debug["error_code"] = code
	}
	if details, ok := response["details"]; ok {
		debug["details"] = details
	}
	debug["mode"] = mode.AppModeString()
	response["_debug"] = debug
	return response
}

// SendOK sends a success response per AI.md PART 9
func SendOK(w http.ResponseWriter, data any) {
	sendSuccess(w, http.StatusOK, data)
}

// SendCreated sends a resource-creation response with the canonical 201 status.
func SendCreated(w http.ResponseWriter, data any) {
	sendSuccess(w, http.StatusCreated, data)
}

func sendSuccess(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	// Use MarshalIndent with 2-space indentation per PART 14
	response := APIResponse{OK: true, Data: data}
	output, err := marshalPublicJSON(response)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"ok":false,"error":"SERVER_ERROR","message":"Failed to encode response"}`))
		_, _ = w.Write([]byte("\n"))
		return
	}
	w.WriteHeader(status)
	_, _ = w.Write(output)
	_, _ = w.Write([]byte("\n"))
}

// SendError sends an error response per AI.md PART 9
// SendLocalizedError writes a JSON error using a locale key and the request's
// resolved language.
func SendLocalizedError(w http.ResponseWriter, r *http.Request, code, key string) {
	SendError(w, code, i18n.Translate(i18n.DetectLocale(r), key))
}

// SendNegotiatedLocalizedError writes a translated error in the negotiated
// response format.
func SendNegotiatedLocalizedError(w http.ResponseWriter, r *http.Request, code, key string) {
	SendNegotiatedError(w, r, code, i18n.Translate(i18n.DetectLocale(r), key))
}

// SendNegotiatedLocalizedError writes a localized error in the route's
// negotiated format, including a themed page for browser requests.
func (h *SearchHandler) SendNegotiatedLocalizedError(w http.ResponseWriter, r *http.Request, code, key string) {
	h.sendNegotiatedLocalizedError(w, r, code, key)
}

// sendNegotiatedLocalizedError uses themed HTML for browser routes and the
// negotiated JSON or text format for API and command-line clients.
func (h *SearchHandler) sendNegotiatedLocalizedError(w http.ResponseWriter, r *http.Request, code, key string) {
	message := i18n.Translate(i18n.DetectLocale(r), key)
	if !strings.HasPrefix(r.URL.Path, "/api/") && detectResponseFormat(r) == "text/html" {
		status := ErrorCodeToHTTP(code)
		h.RenderErrorPage(w, r, status, http.StatusText(status), message)
		return
	}
	SendNegotiatedError(w, r, code, message)
}

// SendConfiguredError sends an operator-provided error message, which
// intentionally overrides the translated default per AI.md PART 11.
func SendConfiguredError(w http.ResponseWriter, r *http.Request, code, message string) {
	SendNegotiatedError(w, r, code, message)
}

func writeNoJSONRepresentation(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(http.StatusNotAcceptable)
}

func SendError(w http.ResponseWriter, code string, message string) {
	status := ErrorCodeToHTTP(code)
	w.Header().Set("Cache-Control", "no-store")
	// Use MarshalIndent with 2-space indentation per PART 14
	response := APIResponse{OK: false, Error: code, Message: message}
	output, err := marshalPublicJSON(response)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"ok":false,"error":"SERVER_ERROR","message":"Failed to encode error"}`))
		_, _ = w.Write([]byte("\n"))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(output)
	_, _ = w.Write([]byte("\n"))
}

// SendNegotiatedError writes an error using the canonical JSON envelope for API
// and JSON clients and a plain-text body for everything else, per AI.md PART 14
// content negotiation. Middleware that runs ahead of routing uses this so an
// /api/** rejection never returns a bare non-canonical body.
func SendNegotiatedError(w http.ResponseWriter, r *http.Request, code string, message string) {
	if sanitized, ok := sanitizePublicTemplateData(message).(string); ok {
		message = sanitized
	}
	if strings.HasPrefix(r.URL.Path, "/api/") {
		if getAPIResponseFormat(r) == "text" {
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, message, ErrorCodeToHTTP(code))
			return
		}
		SendError(w, code, message)
		return
	}
	if detectResponseFormat(r) == "application/json" {
		SendError(w, code, message)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, message, ErrorCodeToHTTP(code))
}

// sendErrorWithDetails sends an error response including the structured details
// object per AI.md PART 14 (e.g. {"field":"email","rule":"format"}).
func sendErrorWithDetails(w http.ResponseWriter, code string, message string, details any) {
	status := ErrorCodeToHTTP(code)
	w.Header().Set("Cache-Control", "no-store")
	response := APIResponse{OK: false, Error: code, Message: message, Details: details}
	output, err := marshalPublicJSON(response)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"ok":false,"error":"SERVER_ERROR","message":"Failed to encode error"}`))
		_, _ = w.Write([]byte("\n"))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(output)
	_, _ = w.Write([]byte("\n"))
}

// ErrorCodeToHTTP maps error codes to HTTP status codes per AI.md PART 9
func ErrorCodeToHTTP(code string) int {
	switch code {
	case "BAD_REQUEST", "VALIDATION_FAILED":
		return 400
	case "UNAUTHORIZED", "TOKEN_EXPIRED", "TOKEN_INVALID", "2FA_REQUIRED", "2FA_INVALID":
		return 401
	case "FORBIDDEN", "ACCOUNT_LOCKED", "CSRF_FAILED":
		return 403
	case "NOT_FOUND":
		return 404
	case "METHOD_NOT_ALLOWED":
		return 405
	case "NOT_ACCEPTABLE":
		return 406
	case "REQUEST_TIMEOUT":
		return 408
	case "CONTENT_TOO_LARGE":
		return 413
	case "UNSUPPORTED_MEDIA_TYPE":
		return 415
	case "CONFLICT":
		return 409
	case "RATE_LIMITED":
		return 429
	case "MAINTENANCE":
		return 503
	default:
		return 500
	}
}

// Standard error codes per AI.md PART 9
const (
	CodeBadRequest           = "BAD_REQUEST"
	CodeValidation           = "VALIDATION_FAILED"
	CodeUnauthorized         = "UNAUTHORIZED"
	CodeTokenExpired         = "TOKEN_EXPIRED"
	CodeTokenInvalid         = "TOKEN_INVALID"
	Code2FARequired          = "2FA_REQUIRED"
	Code2FAInvalid           = "2FA_INVALID"
	CodeForbidden            = "FORBIDDEN"
	CodeAccountLocked        = "ACCOUNT_LOCKED"
	CodeNotFound             = "NOT_FOUND"
	CodeMethodNotAllowed     = "METHOD_NOT_ALLOWED"
	CodeNotAcceptable        = "NOT_ACCEPTABLE"
	CodeRequestTimeout       = "REQUEST_TIMEOUT"
	CodeContentTooLarge      = "CONTENT_TOO_LARGE"
	CodeUnsupportedMediaType = "UNSUPPORTED_MEDIA_TYPE"
	CodeConflict             = "CONFLICT"
	CodeRateLimited          = "RATE_LIMITED"
	CodeServerError          = "SERVER_ERROR"
	CodeMaintenance          = "MAINTENANCE"
)

// Standard error messages per AI.md PART 9
const (
	MsgBadRequest           = "Invalid request format"
	MsgValidation           = "Validation failed"
	MsgUnauthorized         = "Authentication required"
	MsgTokenExpired         = "Token has expired"
	MsgTokenInvalid         = "Invalid token"
	Msg2FARequired          = "Two-factor authentication required"
	Msg2FAInvalid           = "Invalid 2FA code"
	MsgForbidden            = "Permission denied"
	MsgAccountLocked        = "Account locked"
	MsgNotFound             = "Resource not found"
	MsgMethodNotAllowed     = "Method not allowed"
	MsgNotAcceptable        = "No representation matches the Accept header"
	MsgRequestTimeout       = "Request timeout"
	MsgContentTooLarge      = "Request body exceeds the maximum allowed size"
	MsgUnsupportedMediaType = "Unsupported media type"
	MsgConflict             = "Resource already exists"
	MsgRateLimited          = "Too many requests"
	MsgServerError          = "Internal server error"
	MsgMaintenance          = "Service unavailable"
)

// IsRequestBodyTooLarge reports whether a request body parser exceeded its
// MaxBytesReader limit.
func IsRequestBodyTooLarge(err error) bool {
	var maxBytesError *http.MaxBytesError
	return errors.As(err, &maxBytesError)
}

// SendRequestBodyTooLarge writes the canonical API response for an oversized
// request body.
func SendRequestBodyTooLarge(w http.ResponseWriter, r *http.Request) {
	SendNegotiatedError(w, r, CodeContentTooLarge, MsgContentTooLarge)
}

// renderResponse renders appropriate response based on client type
// Per AI.md PART 14: Different clients get different formats
func (h *SearchHandler) renderResponse(w http.ResponseWriter, r *http.Request, name string, data map[string]interface{}) {
	h.renderResponseStatus(w, r, name, data, http.StatusOK)
}

// RequestBodyTooLarge sends the standard oversized-body response in the
// negotiated API format or the themed frontend error page.
func (h *SearchHandler) RequestBodyTooLarge(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.URL.Path, "/api/") && detectResponseFormat(r) != "application/json" {
		h.RenderErrorPage(w, r, http.StatusRequestEntityTooLarge, "Payload Too Large", MsgContentTooLarge)
		return
	}
	SendRequestBodyTooLarge(w, r)
}

// renderResponseStatus is renderResponse with an explicit HTTP status code.
// Needed so overload/error conditions detected after a search runs (e.g. the
// RATE_LIMITED envelope returned by EngineManager.SearchWithOperators when the
// searchSem concurrency guard is saturated, AI.md PART 12 "Rate Limiting") can
// surface as a real 429 instead of always answering 200. The status is set via
// an explicit w.WriteHeader(status) before handing off to each client-type
// branch below, so every branch (JSON, text/plain, no-JS HTML, full HTML)
// honors it without needing its own status parameter.
func (h *SearchHandler) renderResponseStatus(w http.ResponseWriter, r *http.Request, name string, data map[string]interface{}, status int) {
	accept := r.Header.Get("Accept")
	// Explicit media preferences take priority; the User-Agent is only a fallback.
	if acceptsExplicit(accept, "application/json") || (isOurCliClient(r) && isImplicitAcceptHeader(accept)) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		WriteJSON(w, status, data)
		return
	}

	h.populateResponseTemplateData(r, data)

	// An explicit HTML preference precedes the text-browser fallback.
	if acceptsExplicit(accept, "text/html") {
		h.renderResponseHTML(w, r, name, data, status)
		return
	}

	// Explicit plain text uses the same formatted output as HTTP tools.
	if acceptsExplicit(accept, "text/plain") {
		h.renderResponseText(w, name, data, status)
		return
	}

	// 3. Text browsers (lynx, w3m, links) - INTERACTIVE, NO JavaScript
	//    Receive server-rendered HTML that works without JS
	if isTextBrowser(r) {
		h.renderResponseNoJS(w, r, name, data, status)
		return
	}

	// 4. HTTP tools (curl, wget) - NON-INTERACTIVE, just dump output
	//    Receive pre-formatted text via HTML2TextConverter
	//    Exception: if Accept header explicitly requests text/html, return HTML
	if isHttpTool(r) && !strings.Contains(accept, "text/html") {
		h.renderResponseText(w, name, data, status)
		return
	}

	// 5. Regular browsers (Chrome, Firefox) - full HTML with JavaScript
	h.renderResponseHTML(w, r, name, data, status)
}

func (h *SearchHandler) populateResponseTemplateData(r *http.Request, data map[string]interface{}) {
	injectLocaleData(r, data)
	if data["CSRFToken"] == nil {
		data["CSRFToken"] = cSRFTokenFromRequest(r)
	}
	if data["Theme"] == nil {
		data["Theme"] = h.getRequestTheme(r)
	}
	if data["NextTheme"] == nil {
		if theme, ok := data["Theme"].(string); ok {
			data["NextTheme"] = nextTheme(theme)
		} else {
			data["NextTheme"] = nextTheme(h.getRequestTheme(r))
		}
	}
	if data["AppURL"] == nil {
		data["AppURL"] = urlvar.BuildPageURL(r, "")
	}
	if data["CurrentPath"] == nil {
		data["CurrentPath"] = r.URL.RequestURI()
	}
	if data["HasConsentCookie"] == nil {
		data["HasConsentCookie"] = hasConsentCookie(r)
	}
	h.populateResponseConsentData(r, data)
	if data["Announcements"] == nil {
		data["Announcements"] = activeAnnouncements(h.appConfig, r)
	}
}

func (h *SearchHandler) populateResponseConsentData(r *http.Request, data map[string]interface{}) {
	if h.appConfig == nil {
		return
	}
	privacy := h.appConfig.Server.Privacy
	consent := privacy.GetConsentBanner(resolveLocale(r))
	if data["ConsentPreferences"] == nil {
		data["ConsentPreferences"] = consentPreferencesEnabled(r, false)
	}
	if data["AnalyticsConsent"] == nil {
		data["AnalyticsConsent"] = consentAnalyticsEnabled(r)
	}
	defaults := map[string]interface{}{
		"ConsentMessage":         consent.Message,
		"ConsentPolicyURL":       consent.PolicyURL,
		"ConsentPolicyText":      consent.PolicyText,
		"ConsentDeclineText":     consent.DeclineText,
		"ConsentAcceptText":      consent.AcceptText,
		"ConsentPreferencesText": consent.PreferencesText,
		"ConsentShowPreferences": consent.ShowPreferences,
		"ConsentDataSold":        privacy.Data.Sold,
	}
	for key, value := range defaults {
		if data[key] == nil {
			data[key] = value
		}
	}
}

func (h *SearchHandler) renderResponseText(w http.ResponseWriter, name string, data map[string]interface{}, status int) {
	html := h.renderSimpleHTML(name, data)
	text := convertHTMLToText(html, 80)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(text + "\n"))
}

func (h *SearchHandler) renderResponseNoJS(w http.ResponseWriter, r *http.Request, name string, data map[string]interface{}, status int) {
	noJSTemplate := "nojs/" + name
	if override, ok := data["NoJSTemplate"].(string); ok && override != "" {
		noJSTemplate = override
	}
	h.renderResponseHTML(w, r, noJSTemplate, data, status)
}

func (h *SearchHandler) renderResponseHTML(w http.ResponseWriter, r *http.Request, name string, data map[string]interface{}, status int) {
	w.WriteHeader(status)
	h.renderTemplate(w, r, name, data)
}

// hasConsentCookie reports whether the request carries a non-empty
// cookie_consent cookie (AI.md PART 12 — server skips rendering the banner).
func hasConsentCookie(r *http.Request) bool {
	c, err := r.Cookie("cookie_consent")
	return err == nil && c.Value != ""
}

func consentPreferencesEnabled(r *http.Request, defaultValue bool) bool {
	cookie, err := r.Cookie("cookie_consent")
	if err != nil || cookie.Value == "" {
		return defaultValue
	}
	value, err := url.QueryUnescape(cookie.Value)
	if err != nil {
		return defaultValue
	}
	var consent struct {
		Preferences bool `json:"preferences"`
	}
	if json.Unmarshal([]byte(value), &consent) != nil {
		return defaultValue
	}
	return consent.Preferences
}

func consentAnalyticsEnabled(r *http.Request) bool {
	cookie, err := r.Cookie("cookie_consent")
	if err != nil || cookie.Value == "" {
		return false
	}
	value, err := url.QueryUnescape(cookie.Value)
	if err != nil {
		return false
	}
	var consent struct {
		Analytics bool `json:"analytics"`
	}
	return json.Unmarshal([]byte(value), &consent) == nil && consent.Analytics
}

// BannerAnnouncement is the per-request template view of an active,
// undismissed site-wide announcement (AI.md PART 16 "Site Banner").
type BannerAnnouncement struct {
	ID          string
	Type        string
	Title       string
	Message     string
	Dismissible bool
}

// dismissedAnnouncementIDs parses the dismissed_announcements cookie
// (comma-separated ids, AI.md PART 16 "Site Banner" -> Storage) into a set.
func dismissedAnnouncementIDs(r *http.Request) map[string]bool {
	c, err := r.Cookie("dismissed_announcements")
	if err != nil || c.Value == "" {
		return nil
	}
	value := c.Value
	if unescaped, err := url.QueryUnescape(value); err == nil {
		value = unescaped
	}
	ids := make(map[string]bool)
	for _, id := range strings.Split(value, ",") {
		id = strings.TrimSpace(id)
		if id != "" {
			ids[id] = true
		}
	}
	return ids
}

// activeAnnouncements returns the site-wide announcements to render for this
// request, in config order, per AI.md PART 16 "Site Banner" / PART 25
// "Announcements": disabled/empty config = no banner; each message's
// start/end window (ISO 8601 UTC) gates visibility; ids present in the
// dismissed_announcements cookie are skipped server-side (no flash of a
// dismissed banner, works with zero JS).
func activeAnnouncements(cfg *config.AppConfig, r *http.Request) []BannerAnnouncement {
	if cfg == nil || !cfg.Web.Announcements.Enabled || len(cfg.Web.Announcements.Messages) == 0 {
		return nil
	}
	dismissed := dismissedAnnouncementIDs(r)
	now := time.Now().UTC()
	var active []BannerAnnouncement
	for _, a := range cfg.Web.Announcements.Messages {
		if a.ID == "" || dismissed[a.ID] {
			continue
		}
		if a.Start != "" {
			if start, err := time.Parse(time.RFC3339, a.Start); err == nil && now.Before(start) {
				continue
			}
		}
		if a.End != "" {
			if end, err := time.Parse(time.RFC3339, a.End); err == nil && now.After(end) {
				continue
			}
		}
		active = append(active, BannerAnnouncement{
			ID:          a.ID,
			Type:        a.Type,
			Title:       a.Title,
			Message:     a.Message,
			Dismissible: a.Dismissible,
		})
	}
	return active
}

// Client detection helpers per AI.md PART 14
func isOurCliClient(r *http.Request) bool {
	ua := r.Header.Get("User-Agent")
	// Check for vidveil-cli/ prefix
	return len(ua) >= 12 && ua[:12] == "vidveil-cli/"
}

func isImplicitAcceptHeader(accept string) bool {
	for _, mediaRange := range strings.Split(accept, ",") {
		mediaType := strings.TrimSpace(strings.SplitN(mediaRange, ";", 2)[0])
		if mediaType != "" && mediaType != "*/*" && !strings.HasSuffix(mediaType, "/*") {
			return false
		}
	}
	return true
}

func isTextBrowser(r *http.Request) bool {
	ua := r.Header.Get("User-Agent")
	if len(ua) == 0 {
		return false
	}
	// Lowercase the UA for prefix matching (ASCII only — UA values are ASCII)
	ual := strings.ToLower(ua)
	// Check for all known text/terminal browser signatures
	return strings.HasPrefix(ual, "lynx") ||
		strings.HasPrefix(ual, "w3m") ||
		strings.HasPrefix(ual, "links") ||
		strings.HasPrefix(ual, "elinks") ||
		strings.HasPrefix(ual, "browsh/") ||
		strings.HasPrefix(ual, "carbonyl/") ||
		strings.HasPrefix(ual, "netsurf")
}

func isHttpTool(r *http.Request) bool {
	return commonhttputil.IsHttpTool(r)
}

// renderSimpleHTML creates basic HTML for HTTP tools (to be converted to text)
func (h *SearchHandler) renderSimpleHTML(name string, data map[string]interface{}) string {
	data, _ = sanitizePublicTemplateData(data).(map[string]interface{})
	return "<html><body>" + simpleHTMLContent(name, data) + "</body></html>"
}

func simpleHTMLContent(name string, data map[string]interface{}) string {
	switch name {
	case "error":
		return simpleHTMLError(data)
	case "home":
		return simpleHTMLHome()
	case "about":
		return simpleHTMLAbout()
	case "privacy":
		return simpleHTMLPrivacy()
	case "favorites":
		return simpleHTMLFavorites()
	case "preferences":
		return simpleHTMLPreferences()
	case "owner-tokens":
		return simpleHTMLOwnerTokens()
	case "search":
		return simpleHTMLSearch(data)
	case "age-verify":
		return simpleHTMLAgeVerify()
	}
	return ""
}

func simpleHTMLError(data map[string]interface{}) string {
	return fmt.Sprintf("<h1>%s</h1><p>%s</p><a href=\"/\">Home</a>", htmlEscape(fmt.Sprint(data["Title"])), htmlEscape(fmt.Sprint(data["Message"])))
}

func simpleHTMLHome() string {
	return "<h1>VidVeil - Privacy-Respecting Video Search</h1>" +
		"<p>Search across 27 registered adult video engines by default. Search history stays in your browser, not as per-visitor history on the server.</p>" +
		"<p>Enter a search query or use bang shortcuts like !ph for PornHub.</p><hr><h2>Features</h2><ul>" +
		"<li>27 registered video search engines</li>" +
		"<li>Search history stays in your browser, not on the server as per-visitor history</li>" +
		"<li>SSE streaming results</li><li>Thumbnail proxy</li>" +
		"<li>Bang shortcuts (!ph, !rt, !xv, etc.)</li></ul>"
}

func simpleHTMLAbout() string {
	return "<h1>About VidVeil</h1><p>VidVeil is a privacy-respecting meta search engine for adult video content.</p>" +
		"<h2>Key Features</h2><ul>" +
		"<li>Search history stays in your browser, not on the server as per-visitor history</li>" +
		"<li>27 registered search engines</li><li>SSE streaming results</li><li>Thumbnail proxy</li>" +
		"<li>Built-in Tor support</li><li>Single static binary</li></ul>"
}

func simpleHTMLPrivacy() string {
	return "<h1>Privacy Policy</h1>" +
		"<p>Search history stays in your browser; the server does not keep per-visitor search history. Privacy-filtered query text and timestamps may appear in public recent-search feeds. Operational and security logs may contain request details, including IP addresses. Favorites are stored privately on the server under an owner token.</p>" +
		"<h2>Data Handling</h2><ul>" +
		"<li>Browser-local search history; no server-side per-visitor history</li>" +
		"<li>Operational and security logs may contain request details, including IP addresses.</li>" +
		"<li>No advertising cookies</li><li>Optional analytics require configuration and consent.</li>" +
		"<li>No advertising trackers</li></ul>"
}

func simpleHTMLFavorites() string {
	return "<h1>Favorites</h1>" +
		"<p>Favorites are stored on this server privately under your owner token. Restore the token to access the same list from another browser.</p>" +
		"<p>Visit /favorites in a browser to view and manage your saved items.</p>"
}

func simpleHTMLPreferences() string {
	return "<h1>Preferences</h1><p>Customize your search experience.</p><h2>Available Settings</h2><ul>" +
		"<li>Theme (light/dark/auto)</li><li>Enable/disable engines</li>" +
		"<li>Results per page</li><li>Safe search</li></ul>"
}

func simpleHTMLOwnerTokens() string {
	return "<h1>Owner tokens</h1>" +
		"<p>View, rotate, restore, and manage linked tokens for your owner identity.</p>"
}

func simpleHTMLSearch(data map[string]interface{}) string {
	content := "<h1>Search Results</h1>"
	if query, ok := data["query"].(string); ok {
		content += "<p>Results for: " + htmlEscape(query) + "</p>"
	}
	if results, ok := data["results"].([]interface{}); ok {
		content += "<p>Found " + intToString(len(results)) + " results</p>"
	}
	return content
}

func simpleHTMLAgeVerify() string {
	return "<h1>Age Verification</h1>" +
		"<p>You must be 18 or older to use this service.</p>" +
		"<p>By continuing, you confirm you are of legal age.</p>"
}

// convertHTMLToText uses the full HTML2TextConverter
func convertHTMLToText(html string, width int) string {
	return commonhttputil.HTML2TextConverter(html, width)
}

// Helper functions
func htmlEscape(s string) string {
	result := ""
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '<':
			result += "&lt;"
		case '>':
			result += "&gt;"
		case '&':
			result += "&amp;"
		case '"':
			result += "&quot;"
		default:
			result += string(c)
		}
	}
	return result
}

func intToString(n int) string {
	if n == 0 {
		return "0"
	}
	negative := n < 0
	if negative {
		n = -n
	}
	digits := ""
	for n > 0 {
		digits = string(rune('0'+(n%10))) + digits
		n /= 10
	}
	if negative {
		digits = "-" + digits
	}
	return digits
}

func repeatStr(s string, n int) string {
	result := ""
	for i := 0; i < n; i++ {
		result += s
	}
	return result
}

func replaceAll(s, old, new string) string {
	result := ""
	for {
		i := indexOf(s, old)
		if i == -1 {
			result += s
			break
		}
		result += s[:i] + new
		s = s[i+len(old):]
	}
	return result
}

func indexOf(s, substr string) int {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return i
		}
	}
	return -1
}
