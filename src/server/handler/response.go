// SPDX-License-Identifier: MIT
// AI.md PART 9: Error Handling & Response Format
// AI.md PART 11: Security - Secure Cookie Handling

package handler

import (
	"context"
	"encoding/json"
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

// newSecureCookie creates a cookie with proper security flags per AI.md PART 11
// The Secure flag is set when sslEnabled is true
func newSecureCookie(name, value, path string, maxAge int, sslEnabled bool) *http.Cookie {
	cookie := &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     path,
		MaxAge:   maxAge,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		// Per AI.md PART 11: Secure flag when SSL enabled
		Secure: sslEnabled,
	}
	return cookie
}

// newSecureCookieStrict creates a cookie with SameSite=Strict per AI.md PART 11
// Use for sensitive operations like pending 2FA tokens
func newSecureCookieStrict(name, value, path string, maxAge int, sslEnabled bool) *http.Cookie {
	cookie := &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     path,
		MaxAge:   maxAge,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   sslEnabled,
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
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		status := captured.Code
		if status == 0 {
			status = http.StatusOK
		}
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
	if len(body) == 0 && status < http.StatusBadRequest {
		message := route.Message
		if message == "" {
			message = operationMessage(route.Method)
		}
		return fmt.Sprintf("OK: %s\n", message)
	}
	var value any
	if err := json.Unmarshal(body, &value); err != nil {
		return strings.TrimRight(string(body), "\r\n") + "\n"
	}
	root, _ := value.(map[string]any)
	if route.OperationID == "getServerHealth" {
		data := value
		if root != nil {
			if wrapped, found := root["data"]; found {
				data = wrapped
			}
		}
		return flattenTypedText(data, "", nil, responseDataModel(route.Response))
	}
	if status >= http.StatusBadRequest {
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
	data, hasData := root["data"]
	if !hasData {
		data = value
	}
	message, _ := root["message"].(string)
	if message == "" {
		message = route.Message
	}
	if message == "" {
		message = operationMessage(route.Method)
	}
	if route.Primary != "" {
		if object, ok := data.(map[string]any); ok {
			if primary, found := object[route.Primary]; found {
				return bareText(primary)
			}
		}
	}
	switch collection := data.(type) {
	case []any:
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
	case map[string]any:
		if len(collection) == 0 {
			return fmt.Sprintf("OK: %s\n", message)
		}
		return fmt.Sprintf("OK: %s\n", message) + flattenTypedText(collection, "", nil, responseDataModel(route.Response))
	default:
		if data == nil || data == "" {
			return fmt.Sprintf("OK: %s\n", message)
		}
		return fmt.Sprintf("OK: %s\ndata: %v\n", message, data)
	}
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
		keys := make([]string, 0, len(object))
		seen := make(map[string]bool, len(object))
		if len(preferred) == 0 {
			preferred = modelFieldNames(model)
		}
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
		keys = append(keys, remaining...)
		for _, key := range keys {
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
	return json.MarshalIndent(outsan.Sanitize(data, config.IsProductionMode()), "", "  ")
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

// SendConfiguredError sends an operator-provided error message, which
// intentionally overrides the translated default per AI.md PART 11.
func SendConfiguredError(w http.ResponseWriter, r *http.Request, code, message string) {
	SendNegotiatedError(w, r, code, message)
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
	MsgUnsupportedMediaType = "Unsupported media type"
	MsgConflict             = "Resource already exists"
	MsgRateLimited          = "Too many requests"
	MsgServerError          = "Internal server error"
	MsgMaintenance          = "Service unavailable"
)

// renderResponse renders appropriate response based on client type
// Per AI.md PART 14: Different clients get different formats
func (h *SearchHandler) renderResponse(w http.ResponseWriter, r *http.Request, name string, data map[string]interface{}) {
	h.renderResponseStatus(w, r, name, data, http.StatusOK)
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

	// Inject locale and direction per AI.md PART 30 (<html lang="{{.Lang}}" dir="{{.Dir}}">)
	injectLocaleData(r, data)

	// Inject CSRF token per AI.md PART 16 — server-rendered HTML always provides the
	// token in template data so POST forms can include the hidden input automatically.
	if data["CSRFToken"] == nil {
		data["CSRFToken"] = cSRFTokenFromRequest(r)
	}

	// Inject the resolved theme per AI.md PART 16 — header.tmpl's theme toggle
	// is rendered on every page and needs the current theme regardless of
	// whether the individual handler already set it.
	if data["Theme"] == nil {
		data["Theme"] = h.getRequestTheme(r)
	}

	// Inject the next theme in the cycle per AI.md PART 16 "Theme Cycle
	// Logic" — the toggle form's hidden input always posts this computed
	// value so repeated clicks keep cycling instead of sticking after the
	// first submit.
	if data["NextTheme"] == nil {
		if themeStr, ok := data["Theme"].(string); ok {
			data["NextTheme"] = nextTheme(themeStr)
		} else {
			data["NextTheme"] = nextTheme(h.getRequestTheme(r))
		}
	}

	// Resolved per request via BuildURL (AI.md PART 12) — never frozen at
	// startup/config, so og:url/canonical matches the Host/proto the client
	// actually used, including behind a reverse proxy. Set here (where r is
	// in scope) so renderTemplate's own fallback is only ever hit by direct
	// test calls that construct data maps without going through renderResponse.
	if data["AppURL"] == nil {
		data["AppURL"] = urlvar.BuildPageURL(r, "")
	}

	// The header's <noscript> theme-switch form (AI.md PART 16) posts to
	// /server/preferences with redirect=CurrentPath so a no-JS visitor
	// lands back on the page they switched theme from, not always /server/preferences.
	if data["CurrentPath"] == nil {
		data["CurrentPath"] = r.URL.RequestURI()
	}

	// Consent banner gating per AI.md PART 12/16 — the server renders the
	// banner only when no valid cookie_consent cookie exists (zero-JS flow).
	if data["HasConsentCookie"] == nil {
		data["HasConsentCookie"] = hasConsentCookie(r)
	}

	// Consent banner text/links per AI.md PART 12 "Cookie Consent Banner ->
	// Implementation" (server.privacy.consent.*, server.privacy.data.sold).
	// Fallback defaults here so any handler that builds its own data map
	// without going through server.go's renderTemplate() still gets a
	// correctly populated banner instead of missing template keys.
	if h.appConfig != nil {
		privacy := h.appConfig.Server.Privacy
		if data["ConsentPreferences"] == nil {
			data["ConsentPreferences"] = consentPreferencesEnabled(r, privacy.Cookies.Preferences.Enabled)
		}
		if data["AnalyticsConsent"] == nil {
			data["AnalyticsConsent"] = consentAnalyticsEnabled(r)
		}
		if data["ConsentMessage"] == nil {
			data["ConsentMessage"] = privacy.GetConsentMessage()
		}
		if data["ConsentPolicyURL"] == nil {
			data["ConsentPolicyURL"] = privacy.Consent.Policy.URL
		}
		if data["ConsentPolicyText"] == nil {
			data["ConsentPolicyText"] = privacy.Consent.Policy.Text
		}
		if data["ConsentDeclineText"] == nil {
			data["ConsentDeclineText"] = privacy.Consent.Buttons.Decline
		}
		if data["ConsentAcceptText"] == nil {
			data["ConsentAcceptText"] = privacy.Consent.Buttons.Accept
		}
		if data["ConsentPreferencesText"] == nil {
			data["ConsentPreferencesText"] = privacy.Consent.PreferencesText
		}
		if data["ConsentShowPreferences"] == nil {
			data["ConsentShowPreferences"] = privacy.Consent.ShowPreferences
		}
		if data["ConsentDataSold"] == nil {
			data["ConsentDataSold"] = privacy.Data.Sold
		}
	}

	// Site banner per AI.md PART 16 "Site Banner" / PART 25 "Announcements" —
	// server filters to active, undismissed announcements so the shared
	// footer/banner partial has no flash of a dismissed or expired banner.
	if data["Announcements"] == nil {
		data["Announcements"] = activeAnnouncements(h.appConfig, r)
	}

	// An explicit HTML preference precedes the text-browser fallback.
	if acceptsExplicit(accept, "text/html") {
		w.WriteHeader(status)
		h.renderTemplate(w, r, name, data)
		return
	}

	// Explicit plain text uses the same formatted output as HTTP tools.
	if acceptsExplicit(accept, "text/plain") {
		html := h.renderSimpleHTML(name, data)
		text := convertHTMLToText(html, 80)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(text + "\n"))
		return
	}

	// 3. Text browsers (lynx, w3m, links) - INTERACTIVE, NO JavaScript
	//    Receive server-rendered HTML that works without JS
	if isTextBrowser(r) {
		// Use no-JS templates from template/nojs/ directory per AI.md PART 14
		w.WriteHeader(status)
		noJSTemplate := "nojs/" + name
		if override, ok := data["NoJSTemplate"].(string); ok && override != "" {
			noJSTemplate = override
		}
		h.renderTemplate(w, r, noJSTemplate, data)
		return
	}

	// 4. HTTP tools (curl, wget) - NON-INTERACTIVE, just dump output
	//    Receive pre-formatted text via HTML2TextConverter
	//    Exception: if Accept header explicitly requests text/html, return HTML
	if isHttpTool(r) && !strings.Contains(accept, "text/html") {
		html := h.renderSimpleHTML(name, data)
		text := convertHTMLToText(html, 80)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(text + "\n"))
		return
	}

	// 5. Regular browsers (Chrome, Firefox) - full HTML with JavaScript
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
	ua := r.Header.Get("User-Agent")
	if ua == "" {
		return false
	}
	if len(ua) < 4 {
		return false
	}
	ual := ""
	for i := 0; i < len(ua) && i < 7; i++ {
		c := ua[i]
		if c >= 'A' && c <= 'Z' {
			c = c + 32
		}
		ual += string(c)
	}
	return (len(ual) >= 4 && ual[:4] == "curl") ||
		(len(ual) >= 4 && ual[:4] == "wget") ||
		(len(ual) >= 6 && ual[:6] == "httpie")
}

// renderSimpleHTML creates basic HTML for HTTP tools (to be converted to text)
func (h *SearchHandler) renderSimpleHTML(name string, data map[string]interface{}) string {
	html := "<html><body>"

	switch name {
	case "error":
		html += fmt.Sprintf("<h1>%s</h1><p>%s</p><a href=\"/\">Home</a>", htmlEscape(fmt.Sprint(data["Title"])), htmlEscape(fmt.Sprint(data["Message"])))
	case "home":
		html += "<h1>VidVeil - Privacy-Respecting Video Search</h1>"
		html += "<p>Search across 27 registered adult video engines by default. Search history stays in your browser, not as per-visitor history on the server.</p>"
		html += "<p>Enter a search query or use bang shortcuts like !ph for PornHub.</p>"
		html += "<hr>"
		html += "<h2>Features</h2>"
		html += "<ul>"
		html += "<li>27 registered video search engines</li>"
		html += "<li>Search history stays in your browser, not on the server as per-visitor history</li>"
		html += "<li>SSE streaming results</li>"
		html += "<li>Thumbnail proxy</li>"
		html += "<li>Bang shortcuts (!ph, !rt, !xv, etc.)</li>"
		html += "</ul>"
	case "about":
		html += "<h1>About VidVeil</h1>"
		html += "<p>VidVeil is a privacy-respecting meta search engine for adult video content.</p>"
		html += "<h2>Key Features</h2>"
		html += "<ul>"
		html += "<li>Search history stays in your browser, not on the server as per-visitor history</li>"
		html += "<li>27 registered search engines</li>"
		html += "<li>SSE streaming results</li>"
		html += "<li>Thumbnail proxy</li>"
		html += "<li>Built-in Tor support</li>"
		html += "<li>Single static binary</li>"
		html += "</ul>"
	case "privacy":
		html += "<h1>Privacy Policy</h1>"
		html += "<p>Search history stays in your browser; the server does not keep per-visitor search history. Privacy-filtered query text and timestamps may appear in public recent-search feeds. Operational and security logs may contain request details, including IP addresses. Favorites are stored privately on the server under an owner token.</p>"
		html += "<h2>Data Handling</h2>"
		html += "<ul>"
		html += "<li>Browser-local search history; no server-side per-visitor history</li>"
		html += "<li>Operational and security logs may contain request details, including IP addresses.</li>"
		html += "<li>No advertising cookies</li>"
		html += "<li>Optional analytics require configuration and consent.</li>"
		html += "<li>No advertising trackers</li>"
		html += "</ul>"
	case "favorites":
		html += "<h1>Favorites</h1>"
		html += "<p>Favorites are stored on this server privately under your owner token. Restore the token to access the same list from another browser.</p>"
		html += "<p>Visit /favorites in a browser to view and manage your saved items.</p>"
	case "preferences":
		html += "<h1>Preferences</h1>"
		html += "<p>Customize your search experience.</p>"
		html += "<h2>Available Settings</h2>"
		html += "<ul>"
		html += "<li>Theme (light/dark/auto)</li>"
		html += "<li>Enable/disable engines</li>"
		html += "<li>Results per page</li>"
		html += "<li>Safe search</li>"
		html += "</ul>"
	case "owner-tokens":
		html += "<h1>Owner tokens</h1>"
		html += "<p>View, rotate, restore, and manage linked tokens for your owner identity.</p>"
	case "search":
		html += "<h1>Search Results</h1>"
		if query, ok := data["query"].(string); ok {
			html += "<p>Results for: " + htmlEscape(query) + "</p>"
		}
		if results, ok := data["results"].([]interface{}); ok {
			html += "<p>Found " + intToString(len(results)) + " results</p>"
		}
	case "age-verify":
		html += "<h1>Age Verification</h1>"
		html += "<p>You must be 18 or older to use this service.</p>"
		html += "<p>By continuing, you confirm you are of legal age.</p>"
	}

	html += "</body></html>"
	return html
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
