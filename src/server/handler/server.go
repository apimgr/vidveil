// SPDX-License-Identifier: MIT
// AI.md PART 14: /server/ routes
package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"golang.org/x/text/language"

	"github.com/apimgr/vidveil/src/common/authpad"
	"github.com/apimgr/vidveil/src/common/httputil"
	"github.com/apimgr/vidveil/src/common/i18n"
	"github.com/apimgr/vidveil/src/common/markdown"
	"github.com/apimgr/vidveil/src/common/servertiming"
	"github.com/apimgr/vidveil/src/common/theme"
	"github.com/apimgr/vidveil/src/common/version"
	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/notify"
	"github.com/apimgr/vidveil/src/paths"
	"github.com/apimgr/vidveil/src/server/service/database"
	"github.com/apimgr/vidveil/src/server/service/logging"
	"github.com/apimgr/vidveil/src/server/service/pgp"
	"github.com/apimgr/vidveil/src/server/service/secreport"
	"github.com/apimgr/vidveil/src/server/service/secret"
	"github.com/apimgr/vidveil/src/server/service/urlvar"
	"github.com/apimgr/vidveil/src/swagger"
)

// ServerHandler handles /server/ routes per AI.md PART 14
type ServerHandler struct {
	appConfig  *config.AppConfig
	torSvc     TorStatusChecker
	i2pSvc     I2PStatusChecker
	db         *database.AppDatabase
	secretsMgr *secret.Manager
	configDir  string
	logger     *logging.AppLogger
	emailSvc   SecurityReportEmailSender
	graphqlAPI http.HandlerFunc
	// notifyDispatcher routes contact-form and other events to the configured
	// PART 12 webhook transports. Nil until wired via SetNotifyDispatcher.
	notifyDispatcher *notify.Dispatcher
	captchaMu        sync.Mutex
	captchaAnswers   map[string]captchaChallenge
	captchaAttempts  map[string]captchaRateWindow
	contactMu        sync.Mutex
	contactCounts    map[string]contactWindow
	contactSeen      []contactDedup
	contactStrikes   map[string][]time.Time
	contactBans      map[string]time.Time
	pathMatches      func(string) bool
	ownerIDResolver  func(context.Context, *http.Request) (string, bool)
}

// SecurityReportEmailSender sends the maintainer notice and optional researcher acknowledgment.
type SecurityReportEmailSender interface {
	Send(templateName, to string, vars map[string]string) error
	SendRaw(to, subject, body string) error
	SendRawAttachment(to, subject, body, filename, contentType string, payload []byte) error
}

type contactEmailSender interface {
	SendContact(to, replyTo, subject, body string) error
}

// NewServerHandler creates a new server handler
func NewServerHandler(appConfig *config.AppConfig) *ServerHandler {
	// Use default config if nil per AI.md PART 5
	if appConfig == nil {
		appConfig = config.DefaultAppConfig()
	}
	return &ServerHandler{
		appConfig: appConfig,
	}
}

// SetTorService sets the Tor service so the footer can show the onion address
// per AI.md PART 16 (footer row is dropped entirely when Tor is disabled/not running).
func (h *ServerHandler) SetTorService(t TorStatusChecker) {
	h.torSvc = t
}

// SetI2PService wires the optional eepsite state used by public pages.
func (h *ServerHandler) SetI2PService(service I2PStatusChecker) {
	h.i2pSvc = service
}

// SetDatabase wires the shared database store used by the coordinated-disclosure
// pipeline (AI.md PART 11 "Security Reports") to store/read security_reports rows.
func (h *ServerHandler) SetDatabase(db *database.AppDatabase) {
	h.db = db
}

// templatePath adds the request-aware mount prefix to same-origin template URLs.
func templatePath(r *http.Request, value string) string {
	prefix := urlvar.GetPathPrefix(r)
	if prefix == "" || prefix == "/" {
		return value
	}
	return strings.TrimRight(prefix, "/") + "/" + strings.TrimLeft(value, "/")
}

// SetSecretsManager wires the app-secrets manager used to validate the
// rotating {security_id} token (AI.md PART 11 "Security Reports").
func (h *ServerHandler) SetSecretsManager(m *secret.Manager) {
	h.secretsMgr = m
}

// SetConfigDir wires the config directory so the security pipeline can find
// the project PGP keypair under {config_dir}/security/.
func (h *ServerHandler) SetConfigDir(dir string) {
	h.configDir = dir
}

// SetLogger wires the app logger so security-report events can be recorded
// to security.log per AI.md PART 11.
func (h *ServerHandler) SetLogger(l *logging.AppLogger) {
	h.logger = l
}

func (h *ServerHandler) SetGraphQLAPIHandler(endpoint http.HandlerFunc) {
	h.graphqlAPI = endpoint
}

// SetOwnerIDResolver resolves a valid owner cookie for consent audit events.
func (h *ServerHandler) SetOwnerIDResolver(resolve func(context.Context, *http.Request) (string, bool)) {
	h.ownerIDResolver = resolve
}

// SetEmailService wires the email service used to send maintainer
// notifications and researcher acknowledgments per AI.md PART 11.
func (h *ServerHandler) SetEmailService(e SecurityReportEmailSender) {
	h.emailSvc = e
}

// SetNotifyDispatcher wires the PART 12 webhook dispatcher used to route
// non-security /server/contact submissions to the general contact role.
func (h *ServerHandler) SetNotifyDispatcher(d *notify.Dispatcher) {
	h.notifyDispatcher = d
}

func serverDocsStylesheets(r *http.Request) []string {
	switch r.URL.Path {
	case "/server/docs/swagger":
		return []string{"/static/vendor/swagger-ui/swagger-ui.css", "/static/css/swagger-theme.css"}
	case "/server/docs/graphql":
		return []string{"/static/vendor/graphiql/graphiql.min.css", "/static/css/graphql-theme.css"}
	default:
		return nil
	}
}

func runtimeStylesheetURL(r *http.Request, cfg *config.AppConfig) string {
	if cfg == nil {
		return templatePath(r, "/static/css/runtime.css?v="+version.AssetStamp())
	}
	generated := theme.GenerateRuntimeStylesheet(theme.RuntimeCSSConfig{
		ToastDurationSeconds:        cfg.Server.Notifications.WebUI.Duration,
		ToastWarningDurationSeconds: cfg.Server.Notifications.WebUI.WarningDuration,
		Accent:                      cfg.Web.UI.Accent,
	}, version.AssetStamp())
	return templatePath(r, "/static/css/runtime.css?v="+generated.Stamp)
}

func toastDataAttributes(cfg *config.AppConfig) template.HTMLAttr {
	if cfg == nil {
		return ` data-toast-duration="3" data-toast-warning-duration="5" data-toast-position="top-right"`
	}
	webui := cfg.Server.Notifications.WebUI
	return template.HTMLAttr(fmt.Sprintf(` data-toast-duration="%d" data-toast-warning-duration="%d" data-toast-position="%s"`, webui.Duration, webui.WarningDuration, template.HTMLEscapeString(webui.Position)))
}

// renderServerTemplate renders a server page template with common data.
func (h *ServerHandler) renderServerTemplate(w http.ResponseWriter, r *http.Request, templateName string, extraData map[string]interface{}) {
	r = withOperatorConfig(r, h.appConfig)
	operatorVariables := make(map[string]interface{})
	h.addServerTemplateOverlayData(r, operatorVariables)
	r = withOperatorVariables(r, operatorVariables)
	templateFile, ok := serverTemplateFile(templateName)
	if !ok {
		writeServerTemplateSetupError(w, r)
		return
	}
	if templatesFS == nil {
		log.Printf("server template: templates filesystem not initialized")
		writeServerTemplateSetupError(w, r)
		return
	}
	locale := i18n.DetectLocale(r)
	tmpl, err := parseServerTemplate(templateName, templateFile, serverTemplateFuncs(h, r, locale))
	if err != nil {
		log.Printf("server template: %v", err)
		writeServerTemplateSetupError(w, r)
		return
	}
	data := h.serverTemplateData(r, templateName, locale, extraData)
	buf, renderTemplateName, err := executeServerTemplate(tmpl, r, templateName, data)
	if err != nil {
		log.Printf("server template: execute %s: %v", renderTemplateName, err)
		writeGuaranteedErrorPage(w, r, http.StatusInternalServerError)
		return
	}
	writeServerTemplateResponse(w, r, templateName, data, buf)
}

func serverTemplateFile(templateName string) (string, bool) {
	switch templateName {
	case "server-about":
		return "template/page/server-about.tmpl", true
	case "server-privacy":
		return "template/page/server-privacy.tmpl", true
	case "server-dpo":
		return "template/page/server-dpo.tmpl", true
	case "server-contact":
		return "template/page/server-contact.tmpl", true
	case "server-help":
		return "template/page/server-help.tmpl", true
	case "server-help-mcp":
		return "template/page/server-help-mcp.tmpl", true
	case "server-docs-swagger":
		return "template/page/server-docs-swagger.tmpl", true
	case "server-docs-graphql":
		return "template/page/server-docs-graphql.tmpl", true
	case "server-terms":
		return "template/page/server-terms.tmpl", true
	case "server-security":
		return "template/page/server-security.tmpl", true
	case "server-security-policy":
		return "template/page/server-security-policy.tmpl", true
	case "server-security-thanks":
		return "template/page/server-security-thanks.tmpl", true
	case "server-security-report":
		return "template/page/server-security-report.tmpl", true
	default:
		return "", false
	}
}

func writeServerTemplateSetupError(w http.ResponseWriter, r *http.Request) {
	locale := i18n.DetectLocale(r)
	writeGuaranteedErrorPage(w, r, http.StatusInternalServerError,
		i18n.Translate(locale, "error.server"), i18n.Translate(locale, "error.generic"))
}

func serverTemplateFuncs(h *ServerHandler, r *http.Request, locale string) template.FuncMap {
	return template.FuncMap{
		"csrfField": csrfField,
		"dict": func(values ...interface{}) map[string]interface{} {
			data := make(map[string]interface{})
			for index := 0; index+1 < len(values); index += 2 {
				if key, ok := values[index].(string); ok {
					data[key] = values[index+1]
				}
			}
			return data
		},
		"eq":                        func(a, b interface{}) bool { return a == b },
		"t":                         func(key string) string { return i18n.Translate(locale, key) },
		"tf":                        func(key string, args ...interface{}) string { return i18n.TranslateFormat(locale, key, args...) },
		"path":                      func(value string) string { return templatePath(r, value) },
		"overlayRequest":            func() bool { return urlvar.IsTorRequest(r) || urlvar.IsI2PRequest(r) },
		"docsStylesheets":           func() []string { return serverDocsStylesheets(r) },
		"runtimeStylesheet":         func() string { return runtimeStylesheetURL(r, h.appConfig) },
		"toastDataAttrs":            func() template.HTMLAttr { return toastDataAttributes(h.appConfig) },
		"operatorHTML":              func(name string) template.HTML { return operatorHTML(r, name) },
		"operatorContentConfigured": func(name string) bool { return operatorContentConfigured(r, name) },
		"asset":                     func(path string) string { return templatePath(r, path) + "?v=" + version.AssetStamp() },
		"trackingScript":            func() template.HTML { return trackingScriptMarkup(h.appConfig.Tracking, r) },
		"trackingNoScript":          func() template.HTML { return trackingNoScriptMarkup(h.appConfig.Tracking, r) },
		"markdownToHTML":            func(source string) template.HTML { return serverMarkdownToHTML(r, source) },
		"markdownDocumentToHTML":    func(source string) template.HTML { return serverMarkdownDocumentToHTML(r, source) },
	}
}

func serverMarkdownToHTML(r *http.Request, source string) template.HTML {
	rendered := markdown.ToHTML(source)
	if urlvar.IsTorRequest(r) || urlvar.IsI2PRequest(r) {
		return template.HTML(stripExternalAnchorLinks(string(rendered)))
	}
	return rendered
}

func serverMarkdownDocumentToHTML(r *http.Request, source string) template.HTML {
	rendered := markdown.ToDocumentHTML(source)
	if urlvar.IsTorRequest(r) || urlvar.IsI2PRequest(r) {
		return template.HTML(stripExternalAnchorLinks(string(rendered)))
	}
	return rendered
}

func parseServerTemplate(templateName, templateFile string, functions template.FuncMap) (*template.Template, error) {
	tmpl := template.New(templateName).Funcs(functions)
	partialFiles := []string{
		"template/layout/nojs-server.tmpl", "template/layout/public.tmpl",
		"template/partial/public/seo-head.tmpl",
		"template/partial/public/head.tmpl", "template/partial/public/header.tmpl",
		"template/partial/public/nav.tmpl", "template/partial/public/site-banner.tmpl",
		"template/partial/public/footer.tmpl", "template/partial/public/scripts.tmpl",
	}
	for _, partialFile := range partialFiles {
		content, err := fs.ReadFile(templatesFS, partialFile)
		if err != nil {
			continue
		}
		if _, err := tmpl.Parse(string(content)); err != nil {
			return nil, fmt.Errorf("parse %s: %w", partialFile, err)
		}
	}
	content, err := fs.ReadFile(templatesFS, templateFile)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", templateFile, err)
	}
	if _, err := tmpl.Parse(string(content)); err != nil {
		return nil, fmt.Errorf("parse %s: %w", templateFile, err)
	}
	return tmpl, nil
}

func (h *ServerHandler) serverTemplateData(r *http.Request, templateName, locale string, extraData map[string]interface{}) map[string]interface{} {
	data := h.serverTemplateBaseData(r, templateName, locale)
	h.addServerTemplateOverlayData(r, data)
	for key, value := range extraData {
		data[key] = value
	}
	h.addServerTemplateContactData(r, templateName, data)
	r = withOperatorVariables(r, data)
	injectSEOData(r, h.appConfig, data)
	injectLocaleData(r, data)
	return data
}

func (h *ServerHandler) serverTemplateBaseData(r *http.Request, templateName, locale string) map[string]interface{} {
	versionInfo := version.GetVersionInfo()
	themeName := serverTemplateTheme(r, h.appConfig.Web.UI.Theme)
	privacyBanner := h.appConfig.Server.Privacy.GetConsentBanner(locale)
	dpoEmail := strings.TrimSpace(h.appConfig.Server.Contact.DPO.Email)
	if dpoEmail == "" {
		dpoEmail = strings.TrimSpace(h.appConfig.Server.Contact.General.Email)
	}
	return serverTemplateContentData(h, r, templateName, locale, themeName, dpoEmail, versionInfo, privacyBanner)
}

func serverTemplateTheme(r *http.Request, configuredTheme string) string {
	if cookie, err := r.Cookie("theme"); err == nil {
		switch cookie.Value {
		case "dark", "light", "auto":
			return cookie.Value
		}
	}
	if configuredTheme != "" {
		return configuredTheme
	}
	return "dark"
}

func serverTemplateContentData(h *ServerHandler, r *http.Request, templateName, locale, themeName, dpoEmail string, versionInfo map[string]string, privacyBanner config.ConsentBannerConfig) map[string]interface{} {
	return map[string]interface{}{
		"Title": h.appConfig.Server.Branding.Title, "AppName": h.appConfig.Server.Branding.Title,
		"PageContent": h.pageContent(templateName, locale),
		"AppTagline":  h.appConfig.Server.Branding.Tagline, "AppDescription": h.appConfig.Server.Branding.Description,
		"DPOName": h.appConfig.Server.Contact.DPO.Name, "DPOEmail": dpoEmail,
		"BaseURL": urlvar.BuildPageURL(r, ""), "APIBase": h.appConfig.APIBasePath(),
		"Version": versionInfo["version"], "BuildDateTime": versionInfo["build_time"],
		"Theme": themeName, "NextTheme": nextTheme(themeName), "ActiveNav": templateName,
		"TextBrowser": isTextBrowser(r), "Query": "",
		"HasConsentCookie": hasConsentCookie(r), "CSRFToken": cSRFTokenFromRequest(r),
		"ConsentMessage": privacyBanner.Message, "ConsentPolicyURL": privacyBanner.PolicyURL,
		"ConsentPolicyText": privacyBanner.PolicyText, "ConsentDeclineText": privacyBanner.DeclineText,
		"ConsentAcceptText": privacyBanner.AcceptText, "ConsentPreferencesText": privacyBanner.PreferencesText,
		"ConsentShowPreferences": privacyBanner.ShowPreferences,
		"ConsentDataSold":        h.appConfig.Server.Privacy.Data.Sold,
		"CurrentPath":            r.URL.RequestURI(), "Privacy": h.privacyConfigForDisplay(),
		"TorRequest": urlvar.IsTorRequest(r), "CCPAOptedOut": hasCCPAOptOut(r),
		"Robots": robotsDirective(r), "CanonicalURL": urlvar.BuildPageURL(r, r.URL.Path),
	}
}

func (h *ServerHandler) addServerTemplateOverlayData(r *http.Request, data map[string]interface{}) {
	data["Announcements"] = activeAnnouncements(h.appConfig, r)
	if h.torSvc != nil && h.torSvc.IsEnabled() && h.torSvc.IsRunning() {
		data["TorEnabled"], data["TorRunning"] = true, true
		if h.appConfig.Server.Tor.Expose {
			if address, ok := h.torSvc.GetInfo()["onion_address"].(string); ok {
				data["OnionAddress"], data["TorOnionAddr"] = address, address
			}
		}
	}
	if h.i2pSvc != nil && h.i2pSvc.Enabled() && h.i2pSvc.IsRunning() {
		data["I2PEnabled"], data["I2PRunning"] = true, true
		if h.appConfig.Server.I2P.Expose {
			data["I2PAddress"] = h.i2pSvc.Address()
		}
	}
}

func (h *ServerHandler) addServerTemplateContactData(r *http.Request, templateName string, data map[string]interface{}) {
	if templateName != "server-contact" {
		return
	}
	if _, exists := data["FormValues"]; !exists {
		data["FormValues"] = contactFormValues(r)
	}
	contactEnabled, _ := data["ContactEnabled"].(bool)
	securityMode, _ := data["SecurityMode"].(bool)
	if !contactEnabled && !securityMode {
		return
	}
	for key, value := range h.captchaTemplateData(r) {
		data[key] = value
	}
	if !httputil.IsHeadRequest(r) {
		data["ContactFormToken"] = h.issueContactFormToken(r)
	}
}

func executeServerTemplate(tmpl *template.Template, r *http.Request, templateName string, data map[string]interface{}) (*bytes.Buffer, string, error) {
	data, _ = sanitizePublicTemplateData(data).(map[string]interface{})
	buffer := new(bytes.Buffer)
	renderTemplateName := templateName
	if isTextBrowser(r) {
		renderTemplateName = "server-nojs"
	}
	started := time.Now()
	err := tmpl.ExecuteTemplate(buffer, renderTemplateName, data)
	servertiming.AddRender(r.Context(), time.Since(started))
	if err != nil {
		return nil, renderTemplateName, err
	}
	return buffer, renderTemplateName, nil
}

func writeServerTemplateResponse(w http.ResponseWriter, r *http.Request, templateName string, data map[string]interface{}, buffer *bytes.Buffer) {
	contentType, body := serverTemplateBody(r, buffer)
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	if templateName == "server-contact" {
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	}
	w.WriteHeader(serverTemplateStatus(data))
	_, _ = w.Write(body)
}

func serverTemplateStatus(data map[string]interface{}) int {
	status, ok := data["HTTPStatus"].(int)
	if !ok || status < 400 || status > 599 {
		return http.StatusOK
	}
	return status
}

func serverTemplateBody(r *http.Request, buffer *bytes.Buffer) (string, []byte) {
	accept := r.Header.Get("Accept")
	if strings.Contains(accept, "text/plain") && !strings.Contains(accept, "text/html") ||
		isHttpTool(r) && !strings.Contains(accept, "text/html") {
		return "text/plain; charset=utf-8", []byte(convertHTMLToText(buffer.String(), 80) + "\n")
	}
	return "text/html; charset=utf-8", buffer.Bytes()
}

func (h *ServerHandler) pageContent(templateName, locale string) string {
	switch templateName {
	case "server-help":
		return h.appConfig.Server.Pages.Help.Content.ResolveWithFallback(locale, config.DefaultHelpContent)
	default:
		return ""
	}
}

// AboutPage renders /server/about web page
func (h *ServerHandler) AboutPage(w http.ResponseWriter, r *http.Request) {
	if h.serveAPIResponse(w, r, h.APIAbout) {
		return
	}
	h.renderServerTemplate(w, r, "server-about", nil)
}

func (h *ServerHandler) serveAPIResponse(w http.ResponseWriter, r *http.Request, endpoint http.HandlerFunc) bool {
	if detectResponseFormat(r) != "application/json" {
		return false
	}
	endpoint(w, r)
	return true
}

// PrivacyPage renders /server/privacy web page
func (h *ServerHandler) PrivacyPage(w http.ResponseWriter, r *http.Request) {
	if h.serveAPIResponse(w, r, h.APIPrivacy) {
		return
	}
	h.renderServerTemplate(w, r, "server-privacy", nil)
}

// SwaggerDocsPage renders the interactive OpenAPI explorer inside the shared page shell.
func (h *ServerHandler) SwaggerDocsPage(w http.ResponseWriter, r *http.Request) {
	if h.serveAPIResponse(w, r, swagger.SpecHandler(h.appConfig)) {
		return
	}
	data := map[string]interface{}{
		"DocsEndpointURL": templatePath(r, h.appConfig.APIBasePath()+"/server/swagger"),
		"TextBrowser":     isTextBrowser(r),
	}
	if isTextBrowser(r) {
		data["OpenAPIOperations"] = openAPIOperations(h.appConfig, r)
	}
	h.renderServerTemplate(w, r, "server-docs-swagger", data)
}

// GraphQLDocsPage renders GraphiQL inside the shared page shell.
func (h *ServerHandler) GraphQLDocsPage(w http.ResponseWriter, r *http.Request) {
	if h.graphqlAPI != nil && h.serveAPIResponse(w, r, h.graphqlAPI) {
		return
	}
	h.renderServerTemplate(w, r, "server-docs-graphql", map[string]interface{}{
		"DocsEndpointURL": templatePath(r, h.appConfig.APIBasePath()+"/server/graphql"),
		"TextBrowser":     isTextBrowser(r),
	})
}

type openAPIOperation struct {
	Method  string
	Path    string
	Summary string
}

func openAPIOperations(appConfig *config.AppConfig, r *http.Request) []openAPIOperation {
	var document struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal([]byte(swagger.GenerateSpec(appConfig, r)), &document); err != nil {
		return nil
	}

	paths := make([]string, 0, len(document.Paths))
	for path := range document.Paths {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	methods := []string{"get", "post", "put", "patch", "delete"}
	operations := make([]openAPIOperation, 0)
	for _, path := range paths {
		for _, method := range methods {
			raw, ok := document.Paths[path][method]
			if !ok {
				continue
			}
			var details struct {
				Summary string `json:"summary"`
			}
			if err := json.Unmarshal(raw, &details); err != nil {
				continue
			}
			operations = append(operations, openAPIOperation{
				Method:  strings.ToUpper(method),
				Path:    path,
				Summary: details.Summary,
			})
		}
	}
	return operations
}

// DPOPage renders /server/dpo using the configured DPO/general contact fallback.
func (h *ServerHandler) DPOPage(w http.ResponseWriter, r *http.Request) {
	if h.serveAPIResponse(w, r, h.APIDPO) {
		return
	}
	dpo := h.appConfig.Server.Contact.DPO
	dpo.Name = strings.TrimSpace(dpo.Name)
	dpo.Email = strings.TrimSpace(dpo.Email)
	if dpo.Email == "" {
		dpo.Email = strings.TrimSpace(h.appConfig.Server.Contact.General.Email)
	}
	h.renderServerTemplate(w, r, "server-dpo", map[string]interface{}{
		"DPOName":    dpo.Name,
		"DPOEmail":   dpo.Email,
		"PrivacyURL": "/server/privacy",
		"ContactURL": "/server/contact",
	})
}

// ConsentSubmit handles POST /server/consent per AI.md PART 12 — the zero-JS
// consent flow. Reads the choice field, sets the cookie_consent cookie
// (JSON: granular categories + timestamp), and redirects back to the
// originating page so the banner form works with JavaScript disabled.
func (h *ServerHandler) ConsentSubmit(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		if IsRequestBodyTooLarge(err) {
			writeGuaranteedErrorPage(w, r, http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.invalid_input"), http.StatusBadRequest)
		return
	}
	consent, ok := parseConsentChoice(r)
	if !ok {
		http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.invalid_input"), http.StatusBadRequest)
		return
	}
	setConsentCookie(w, r, consent)
	if consent.withdrewPreferences {
		expirePreferenceCookies(w, r)
	}
	if consent.withdrewConsent && h.appConfig != nil && h.appConfig.Web.Headers.ClearSiteDataOnConsentWithdrawal {
		w.Header().Set("Clear-Site-Data", httputil.ClearSiteDataHeader(false))
	}
	h.auditConsentUpdate(r, consent)
	http.Redirect(w, r, consentRedirectTarget(r, consent.preferences), http.StatusSeeOther)
}

type consentChoice struct {
	choice              string
	preferences         bool
	analytics           bool
	withdrewPreferences bool
	withdrewConsent     bool
}

func parseConsentChoice(r *http.Request) (consentChoice, bool) {
	// Accept enables configured optional preferences, decline disables them,
	// and save persists the explicit preferences-page category toggle.
	choice := httputil.PostFormTextValue(r, "choice")
	if choice != "accept" && choice != "decline" && choice != "save" {
		return consentChoice{}, false
	}
	preferences := choice == "accept" || (choice == "save" && consentFormGranted(r, "consent_preferences"))
	analytics := choice == "accept" || (choice == "save" && consentFormGranted(r, "consent_analytics"))
	withdrewPreferences := choice == "decline" || (consentPreferencesEnabled(r, false) && !preferences)
	return consentChoice{
		choice: choice, preferences: preferences, analytics: analytics,
		withdrewPreferences: withdrewPreferences,
		withdrewConsent:     withdrewPreferences || (consentAnalyticsEnabled(r) && !analytics),
	}, true
}

func consentFormGranted(r *http.Request, key string) bool {
	value := httputil.PostFormTextValue(r, key)
	return value == "1" || value == "on"
}

func setConsentCookie(w http.ResponseWriter, r *http.Request, consent consentChoice) {
	if GPCOptOut(r) {
		return
	}
	value := fmt.Sprintf(`{"essential":true,"preferences":%t,"analytics":%t,"timestamp":%d}`, consent.preferences, consent.analytics, time.Now().Unix())
	http.SetCookie(w, &http.Cookie{
		Name: "cookie_consent", Value: url.QueryEscape(value), Path: "/", MaxAge: 31536000,
		HttpOnly: true, Secure: urlvar.SecureCookieRequest(r), SameSite: http.SameSiteLaxMode,
	})
}

func (h *ServerHandler) auditConsentUpdate(r *http.Request, consent consentChoice) {
	if h.logger == nil {
		return
	}
	actorID, actorType := "", "anonymous"
	if h.ownerIDResolver != nil {
		if ownerID, ok := h.ownerIDResolver(r.Context(), r); ok {
			actorID, actorType = ownerID, "owner"
		}
	}
	policyVersion := "1"
	if h.appConfig != nil && h.appConfig.Server.Privacy.Consent.PolicyVersion != "" {
		policyVersion = h.appConfig.Server.Privacy.Consent.PolicyVersion
	}
	h.logger.Audit("compliance.consent_updated", actorID, actorType, urlvar.ClientLogLabel(r), "success", map[string]interface{}{
		"consent_type":   consent.choice,
		"new_value":      map[string]bool{"preferences": consent.preferences, "analytics": consent.analytics},
		"policy_version": policyVersion,
	})
}

func consentRedirectTarget(r *http.Request, preferences bool) string {
	ref, err := url.Parse(r.Referer())
	if err != nil || !strings.HasPrefix(ref.Path, "/") || strings.HasPrefix(ref.Path, "//") {
		return "/"
	}
	target := ref.Path
	if ref.RawQuery != "" {
		query := ref.Query()
		if preferences {
			query.Del("consent_required")
		}
		if encoded := query.Encode(); encoded != "" {
			target += "?" + encoded
		}
	}
	return target
}

// hasCCPAOptOut reports whether the visitor has exercised the CCPA
// "Do Not Sell My Personal Information" opt-out, tracked client-side in the
// ccpa_opt_out cookie per AI.md PART 12 (no server-side visitor state).
func hasCCPAOptOut(r *http.Request) bool {
	c, err := r.Cookie("ccpa_opt_out")
	return err == nil && c.Value == "true"
}

// CCPASubmit handles POST /server/ccpa — the zero-JS CCPA opt-out toggle on
// /server/privacy. Only meaningful when server.privacy.data.sold is true;
// when data is not sold the page renders no form and the endpoint is a no-op
// redirect. Per AI.md PART 12 the choice lives in a cookie, never server-side.
func (h *ServerHandler) CCPASubmit(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		status := http.StatusBadRequest
		if IsRequestBodyTooLarge(err) {
			status = http.StatusRequestEntityTooLarge
		}
		writeGuaranteedErrorPage(w, r, status)
		return
	}

	if GPCOptOut(r) {
		http.Redirect(w, r, "/server/privacy#ccpa-opt-out", http.StatusSeeOther)
		return
	}
	optOut := httputil.PostFormTextValue(r, "choice") == "opt-out"
	secure := urlvar.SecureCookieRequest(r)
	cookie := &http.Cookie{
		Name:     "ccpa_opt_out",
		Value:    "true",
		Path:     "/",
		MaxAge:   31536000,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	}
	// Opting back in clears the cookie rather than storing a negative value
	if !optOut {
		cookie.Value = ""
		cookie.MaxAge = -1
	}
	http.SetCookie(w, cookie)

	http.Redirect(w, r, "/server/privacy#ccpa-opt-out", http.StatusSeeOther)
}

// SetPathMatcher wires the application's router for local reported-URL checks.
func (h *ServerHandler) SetPathMatcher(matches func(string) bool) {
	h.pathMatches = matches
}

// ContactPage renders the report form. A valid security_id selects security mode.
func (h *ServerHandler) ContactPage(w http.ResponseWriter, r *http.Request) {
	if h.serveAPIResponse(w, r, h.APIContact) {
		return
	}
	h.contactPageWorkflow(w, r)
}

// securityIDFromRequest reads the security_id from the query string (used by
// both the GET link in security.txt and the form's action URL) or, failing
// that, a submitted form field.
func (h *ServerHandler) securityIDFromRequest(r *http.Request) string {
	if id := httputil.QueryTextValue(r, "security_id"); id != "" {
		return id
	}
	return httputil.FormTextValue(r, "security_id")
}

// validSecurityID re-validates the security_id server-side per AI.md PART 11
// step 1 of the Submission Flow — the form value can be tampered with.
func (h *ServerHandler) validSecurityID(r *http.Request, id string) bool {
	_, valid := h.securityIDWindow(r, id)
	return valid
}

func (h *ServerHandler) securityIDWindow(r *http.Request, id string) (int64, bool) {
	if id == "" || h.secretsMgr == nil {
		return 0, false
	}
	var window int64
	now := time.Now()
	valid, err := h.secretsMgr.ValidateDerivedWithPrevious(r.Context(), secret.InstallationSecret, func(secretBytes []byte) bool {
		candidate, accepted := secreport.SecurityIDWindow(secretBytes, id, now)
		if accepted {
			window = candidate
		}
		return accepted
	})
	return window, err == nil && valid
}

// defaultDisclosureDays returns the configured default coordinated-disclosure
// window, falling back to the AI.md PART 11 spec default of 90 days.
func (h *ServerHandler) defaultDisclosureDays() int {
	if h.appConfig.Web.Security.DisclosureWindowDays > 0 {
		return h.appConfig.Web.Security.DisclosureWindowDays
	}
	return 90
}

// securityComponentOptions returns the "Affected component" dropdown options
// for the security-mode contact form, per AI.md PART 11: "Dropdown populated
// from project's IDEA.md features (auth, API, frontend, CLI, etc.)". VidVeil
// has no user accounts/auth (IDEA.md non-goals), so the list is drawn from
// IDEA.md's actual in-scope feature set instead of AI.md's generic example.
// The template always appends a final "Other" option with a free-text field.
func (h *ServerHandler) securityComponentOptions() []string {
	return []string{
		"Search / Multi-Engine Aggregation",
		"Thumbnail Proxy",
		"Video Preview",
		"Real-Time Streaming (SSE)",
		"Client-Side Preferences / Favorites / History",
		"Tor Hidden Service",
		"GeoIP Request-Country Policies",
		"AI-Generated Content Filtering",
		"API",
		"Frontend / Web UI",
		"CLI Client",
		"Contact / Security Reporting",
	}
}

// resolveSecurityComponent resolves the "Affected component" value from the
// security-mode contact form: the select dropdown, falling back to the
// adjacent "component_other" free-text field when the dropdown value is
// "other" (AI.md PART 11: "'Other' allows free text").
func resolveSecurityComponent(r *http.Request) string {
	component := httputil.FormTextValue(r, "component")
	if component == "other" {
		return strings.TrimSpace(httputil.FormTextValue(r, "component_other"))
	}
	return component
}

func securityContactLengthError(r *http.Request) string {
	limits := []struct {
		field string
		max   int
	}{{"name", 100}, {"email", 254}, {"component_other", 255}, {"endpoint", 2048}, {"summary", 200}, {"steps", 10000}, {"impact", 5000}, {"suggested_fix", 5000}, {"credit_handle", 100}}
	for _, limit := range limits {
		if runeLength(strings.TrimSpace(httputil.FormTextValue(r, limit.field))) > limit.max {
			return limit.field
		}
	}
	gpg := strings.TrimSpace(httputil.FormTextValue(r, "researcher_gpg"))
	maxGPG := 16384
	if strings.HasPrefix(strings.ToLower(gpg), "https://") {
		maxGPG = 2048
	}
	if runeLength(gpg) > maxGPG {
		return "researcher_gpg"
	}
	if strings.TrimSpace(httputil.FormTextValue(r, "credit_preference")) == "handle" && strings.TrimSpace(httputil.FormTextValue(r, "credit_handle")) == "" {
		return "credit_handle"
	}
	return ""
}

func securityContactValidationError(r *http.Request) string {
	if _, err := mail.ParseAddress(strings.TrimSpace(httputil.FormTextValue(r, "email"))); err != nil {
		return "email"
	}
	if value := strings.ToLower(strings.TrimSpace(httputil.FormTextValue(r, "severity"))); value != "critical" && value != "high" && value != "medium" && value != "low" && value != "informational" {
		return "severity"
	}
	switch strings.TrimSpace(httputil.FormTextValue(r, "credit_preference")) {
	case "real_name", "handle", "anonymous", "none":
	default:
		return "credit_preference"
	}
	return ""
}

func securityCreditName(preference, researcherName, handle string) string {
	switch preference {
	case "handle":
		return strings.TrimSpace(handle)
	case "real_name":
		return strings.TrimSpace(researcherName)
	default:
		return ""
	}
}

func storedSecurityCreditPreference(preference string) string {
	switch preference {
	case "real_name":
		return "name"
	case "anonymous":
		return "anon"
	case "none":
		return "no"
	default:
		return preference
	}
}

func securityReportBody(severity, component, endpoint, summary, steps, impact, suggestedFix string) []byte {
	severity = strings.TrimSpace(severity)
	component = strings.TrimSpace(component)
	endpoint = strings.TrimSpace(endpoint)
	summary = strings.TrimSpace(summary)
	steps = strings.TrimSpace(steps)
	impact = strings.TrimSpace(impact)
	suggestedFix = strings.TrimSpace(suggestedFix)
	var body strings.Builder
	fmt.Fprintf(&body, "Severity: %s\nComponent: %s\n", severity, component)
	if endpoint != "" {
		fmt.Fprintf(&body, "Endpoint: %s\n", endpoint)
	}
	fmt.Fprintf(&body, "Summary: %s\n\nSteps to reproduce:\n%s\n\nImpact:\n%s\n", summary, steps, impact)
	if suggestedFix != "" {
		fmt.Fprintf(&body, "\nSuggested fix:\n%s\n", suggestedFix)
	}
	return []byte(body.String())
}

// logSecurityEvent writes to security.log per AI.md PART 11 when a logger is
// wired; silently no-ops otherwise (e.g. in tests that don't set one up).
func (h *ServerHandler) logSecurityEvent(event string, r *http.Request, details map[string]interface{}) {
	if h.logger == nil {
		return
	}
	// Per AI.md PART 31, Tor requests key security-log entries on the exported
	// circuit ID (or the "tor" sentinel) instead of the Tor daemon's loopback address.
	clientIP := urlvar.ClientLogLabel(r)
	h.logger.Security(event, clientIP, details)
}

func (h *ServerHandler) logSecurityReportReceived(details map[string]interface{}) {
	if h.logger == nil {
		return
	}
	h.logger.Security("security.report_received", "", details)
}

// publicAbuseEmail resolves the abuse-report address shown on /server/contact per
// AI.md PART 16: server.contact.abuse.email if set, else server.contact.general.email
// if set, else empty. The admin address is never public and is deliberately excluded.
func (h *ServerHandler) publicAbuseEmail() string {
	if h.appConfig.Server.Contact.Abuse.Email != "" {
		return h.appConfig.Server.Contact.Abuse.Email
	}
	return h.appConfig.Server.Contact.General.Email
}

func runeLength(value string) int { return utf8.RuneCountInString(value) }

func contactFieldLengthError(name, email, subject, message string) string {
	for _, field := range []struct {
		name  string
		value string
		max   int
	}{{"name", name, 100}, {"email", email, 254}, {"subject", subject, 200}, {"message", message, 5000}} {
		if runeLength(strings.TrimSpace(field.value)) > field.max {
			return field.name
		}
	}
	return ""
}

// renderContactSuccess renders the standard contact-form acknowledgment.
func (h *ServerHandler) renderContactSuccess(w http.ResponseWriter, r *http.Request) {
	h.renderServerTemplate(w, r, "server-contact", map[string]interface{}{
		"ContactEnabled": true,
		"AbuseEmail":     h.publicAbuseEmail(),
		"Message":        h.appConfig.Server.Pages.Contact.SuccessMessage,
		"MessageType":    "success",
	})
}

// renderContactError re-renders the contact form with a validation error.
func (h *ServerHandler) renderContactError(w http.ResponseWriter, r *http.Request, msg string) {
	_, fqdn, _ := urlvar.GetURLVars(r)
	contactType := httputil.FormTextValue(r, "type")
	if !containsString(h.contactTypes(false), contactType) {
		contactType = ""
	}
	h.renderServerTemplate(w, r, "server-contact", map[string]interface{}{
		"ContactEnabled": true,
		"AbuseEmail":     h.publicAbuseEmail(),
		"Robots":         "noindex,nofollow",
		"FormValues":     contactFormValues(r),
		"ContactType":    contactType,
		"ContactTypes":   h.contactTypes(false),
		"FQDN":           fqdn,
		"Message":        msg,
		"MessageType":    "error",
	})
}

func (h *ServerHandler) renderSecurityContactFeedback(w http.ResponseWriter, r *http.Request, securityID, msg, messageType string) {
	h.renderServerTemplate(w, r, "server-contact", map[string]interface{}{
		"ContactEnabled": true, "SecurityMode": true, "SecurityID": securityID,
		"DefaultDisclosureDays": h.defaultDisclosureDays(), "Components": h.securityComponentOptions(),
		"Robots": "noindex,nofollow", "FormValues": contactFormValues(r),
		"Message": msg, "MessageType": messageType,
	})
}

func (h *ServerHandler) renderContactFailure(w http.ResponseWriter, r *http.Request, msg string) {
	if id := h.securityIDFromRequest(r); id != "" && h.validSecurityID(r, id) {
		h.renderSecurityContactFeedback(w, r, id, msg, "error")
		return
	}
	h.renderContactError(w, r, msg)
}

// HelpPage renders /server/help web page
func (h *ServerHandler) HelpPage(w http.ResponseWriter, r *http.Request) {
	if h.serveAPIResponse(w, r, h.APIHelp) {
		return
	}
	h.renderServerTemplate(w, r, "server-help", map[string]interface{}{
		"HelpPages": pagesForHub("help", h.appConfig),
	})
}

// TermsPage renders the /server/terms page from built-in or configured content.
func (h *ServerHandler) TermsPage(w http.ResponseWriter, r *http.Request) {
	if h.serveAPIResponse(w, r, h.APITerms) {
		return
	}
	h.renderServerTemplate(w, r, "server-terms", nil)
}

// handleSecurityReportSubmit implements the Submission Flow of AI.md PART 11
// "Security Reports — Coordinated Disclosure Pipeline" for the HTML form POST.
func (h *ServerHandler) handleSecurityReportSubmit(w http.ResponseWriter, r *http.Request, securityID string) {
	state, ok := h.prepareSecurityReportForm(w, r, securityID)
	if !ok || !h.validateSecurityReportForm(w, r, securityID, &state) {
		return
	}
	if state.Step == "submit" {
		h.renderSecurityReportReview(w, r, securityID, state.Flags)
		return
	}
	if state.Flags == "d" {
		h.renderSecurityContactFeedback(w, r, securityID, "Thank you — your security report was received.", "success")
		return
	}
	submission, researcherPublicKey, ok := h.createSecurityReportSubmission(w, r, securityID, state)
	if !ok {
		return
	}
	maintainerNotified := h.notifyMaintainer(r, submission, state.Severity, state.Component)
	acknowledgmentSent := h.acknowledgeResearcher(r, state.Email, researcherPublicKey, submission.TrackingID, submission.ReportToken)
	h.logSecurityReportReceived(h.securityReportReceivedDetails(submission.TrackingID, maintainerNotified, state.Severity, state.Component))
	message := "We received your report. Your tracking ID is " + submission.TrackingID + "."
	if acknowledgmentSent {
		message += " A confirmation email is on its way."
	}
	h.renderServerTemplate(w, r, "server-contact", map[string]interface{}{
		"Message": message, "MessageType": "success",
	})
}

type securityReportFormState struct {
	Step             string
	Flags            string
	Name             string
	Email            string
	Component        string
	Severity         string
	Summary          string
	Steps            string
	Impact           string
	CreditPreference string
}

func (h *ServerHandler) prepareSecurityReportForm(w http.ResponseWriter, r *http.Request, securityID string) (securityReportFormState, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, contactBodyLimit)
	if err := r.ParseForm(); err != nil {
		status := http.StatusBadRequest
		if IsRequestBodyTooLarge(err) {
			status = http.StatusRequestEntityTooLarge
		}
		w = withResponseStatus(w, status)
		h.renderSecurityReportFailure(w, r, securityID, "Invalid form submission.", false)
		return securityReportFormState{}, false
	}
	if h.contactOriginError(r) {
		h.contactBlock(r, "origin")
		h.renderSecurityContactFeedback(w, r, securityID, "Please submit the form from this site.", "error")
		return securityReportFormState{}, false
	}
	state := securityReportFormState{Step: strings.TrimSpace(httputil.FormTextValue(r, "step"))}
	if state.Step == "" {
		state.Step = "submit"
	}
	if state.Step == "edit" {
		h.renderSecurityContactFeedback(w, r, securityID, "", "")
		return securityReportFormState{}, false
	}
	if h.contactIsBanned(r) {
		h.contactBlock(r, "banned")
		writeContactBanned(w, r, false)
		return securityReportFormState{}, false
	}
	if reason := h.contactShapeError(r, true); reason != "" {
		h.contactBlock(r, reason)
		w = withResponseStatus(w, http.StatusBadRequest)
		h.renderSecurityContactFeedback(w, r, securityID, "Invalid form submission.", "error")
		return securityReportFormState{}, false
	}
	if state.Step == "submit" && h.contactHoneypotFilled(r) {
		state.Flags = "d"
		if h.contactBlock(r, "honeypot") {
			writeContactBanned(w, r, false)
			return securityReportFormState{}, false
		}
	} else if state.Step == "submit" {
		if reason := h.contactFormTokenFailure(r); reason != "" {
			h.contactFormFailure(w, r, reason, false)
			return securityReportFormState{}, false
		}
	}
	return state, true
}

func (h *ServerHandler) validateSecurityReportForm(w http.ResponseWriter, r *http.Request, securityID string, state *securityReportFormState) bool {
	if !h.validateSecurityReportFieldInputs(w, r, securityID, *state) {
		return false
	}
	return h.validateSecurityReportReview(w, r, securityID, state)
}

func (h *ServerHandler) validateSecurityReportFieldInputs(w http.ResponseWriter, r *http.Request, securityID string, state securityReportFormState) bool {
	if field := securityContactLengthError(r); field != "" {
		w = withResponseStatus(w, http.StatusBadRequest)
		h.renderSecurityReportFailure(w, r, securityID, "A field is too long: "+field, false)
		return false
	}
	if field := securityContactValidationError(r); field != "" {
		w = withResponseStatus(w, http.StatusBadRequest)
		h.renderSecurityReportFailure(w, r, securityID, "Invalid value for "+field+".", false)
		return false
	}
	if state.Step == "submit" && state.Flags == "" && !h.verifyCaptcha(r) {
		h.contactFormFailure(w, r, "captcha", false)
		return false
	}
	return true
}

func (h *ServerHandler) validateSecurityReportReview(w http.ResponseWriter, r *http.Request, securityID string, state *securityReportFormState) bool {
	if state.Step == "confirm" {
		var valid bool
		state.Flags, valid = h.validContactReviewToken(r)
		if !valid || !contactBoolValue(httputil.FormTextValue(r, "confirmed")) {
			h.contactBlock(r, "review")
			token := h.issueContactReviewToken(r, "")
			h.renderServerTemplate(w, r, "server-contact", map[string]interface{}{
				"ContactEnabled": true, "SecurityMode": true, "SecurityID": securityID,
				"DefaultDisclosureDays": h.defaultDisclosureDays(), "Components": h.securityComponentOptions(),
				"Robots": "noindex,nofollow", "FormValues": contactFormValues(r),
				"ReviewMode": token != "", "ReviewToken": token,
				"Message": "Please read the details and confirm.", "MessageType": "error",
			})
			return false
		}
	} else if state.Step != "submit" {
		h.renderSecurityContactFeedback(w, r, securityID, "Invalid form submission.", "error")
		return false
	}
	rateReason := h.checkContactRate(r, state.Step == "confirm")
	if rateReason != "" {
		h.contactFormFailure(w, r, rateReason, false)
		return false
	}
	state.Name = strings.TrimSpace(httputil.FormTextValue(r, "name"))
	state.Email = strings.TrimSpace(httputil.FormTextValue(r, "email"))
	state.Component = resolveSecurityComponent(r)
	state.Severity = httputil.FormTextValue(r, "severity")
	state.Summary = httputil.FormTextValue(r, "summary")
	state.Steps = httputil.FormTextValue(r, "steps")
	state.Impact = httputil.FormTextValue(r, "impact")
	state.CreditPreference = httputil.FormTextValue(r, "credit_preference")
	if state.Name == "" || state.Email == "" || state.Component == "" || state.Severity == "" || state.Summary == "" ||
		state.Steps == "" || state.Impact == "" || state.CreditPreference == "" || httputil.FormTextValue(r, "disclosure_agreement") == "" {
		w = withResponseStatus(w, http.StatusBadRequest)
		h.renderSecurityReportFailure(w, r, securityID, "Please complete all required fields, including the coordinated disclosure agreement.", false)
		return false
	}
	return true
}

func (h *ServerHandler) renderSecurityReportReview(w http.ResponseWriter, r *http.Request, securityID, flags string) {
	token := h.issueContactReviewToken(r, flags)
	if token == "" {
		h.renderSecurityContactFeedback(w, r, securityID, "We could not process your report. Please try again later.", "error")
		return
	}
	h.renderServerTemplate(w, r, "server-contact", map[string]interface{}{
		"ContactEnabled": true, "SecurityMode": true, "SecurityID": securityID,
		"DefaultDisclosureDays": h.defaultDisclosureDays(), "Components": h.securityComponentOptions(),
		"Robots": "noindex,nofollow", "FormValues": contactFormValues(r),
		"ReviewMode": true, "ReviewToken": token,
	})
}

func (h *ServerHandler) renderSecurityReportFailure(w http.ResponseWriter, r *http.Request, securityID, message string, includeFormValues bool) {
	data := map[string]interface{}{
		"SecurityMode": true, "SecurityID": securityID,
		"DefaultDisclosureDays": h.defaultDisclosureDays(), "Components": h.securityComponentOptions(),
		"Message": message, "MessageType": "error",
	}
	if includeFormValues {
		data["FormValues"] = contactFormValues(r)
	}
	h.renderServerTemplate(w, r, "server-contact", data)
}

func (h *ServerHandler) createSecurityReportSubmission(w http.ResponseWriter, r *http.Request, securityID string, state securityReportFormState) (*secreport.Submission, []byte, bool) {
	disclosureDays := h.defaultDisclosureDays()
	if v, err := strconv.Atoi(httputil.FormTextValue(r, "disclosure_days")); err == nil && v > 0 {
		disclosureDays = v
	}

	endpoint := strings.TrimSpace(httputil.FormTextValue(r, "endpoint"))
	suggestedFix := strings.TrimSpace(httputil.FormTextValue(r, "suggested_fix"))
	researcherGPG := strings.TrimSpace(httputil.FormTextValue(r, "researcher_gpg"))
	idWindow, validID := h.securityIDWindow(r, securityID)
	if !validID {
		h.renderSecurityContactFeedback(w, r, securityID, "Invalid form submission.", "error")
		return nil, nil, false
	}
	researcherPublicKey, err := validateResearcherAcknowledgmentKey(researcherGPG)
	if err != nil {
		w = withResponseStatus(w, http.StatusBadRequest)
		h.renderSecurityReportFailure(w, r, securityID, "Invalid researcher_gpg public key.", true)
		return nil, nil, false
	}
	body := securityReportBody(state.Severity, state.Component, endpoint, state.Summary, state.Steps, state.Impact, suggestedFix)

	submission, err := secreport.CreateReport(r.Context(), h.db, h.configDir, h.appConfig.Server.Security.EncryptionKey, secreport.Input{
		IDWindow:                 idWindow,
		Severity:                 state.Severity,
		Component:                state.Component,
		Body:                     body,
		ResearcherEmail:          state.Email,
		ResearcherLanguage:       securityResearcherLanguage(r, h.appConfig.Server.I18N),
		ResearcherGPGFingerprint: researcherGPG,
		CVERequested:             httputil.FormTextValue(r, "cve_requested") != "",
		DisclosureWindowDays:     disclosureDays,
		CreditPreference:         storedSecurityCreditPreference(state.CreditPreference),
		CreditName:               securityCreditName(state.CreditPreference, state.Name, httputil.FormTextValue(r, "credit_handle")),
		AppVersion:               version.GetVersion(),
		CommitHash:               version.GetVersionInfo()["commit"],
	})
	if err != nil {
		h.releaseContactRate(r)
		if sendDatabaseWriteError(w, r, err) {
			return nil, nil, false
		}
		log.Printf("security report: create: %v", err)
		h.renderSecurityReportFailure(w, r, securityID, "We could not process your report. Please try again later.", false)
		return nil, nil, false
	}
	return submission, researcherPublicKey, true
}

func securityResearcherLanguage(r *http.Request, settings config.I18NConfig) string {
	available := make([]language.Tag, 0, len(settings.AvailableLanguages))
	for _, code := range settings.AvailableLanguages {
		available = append(available, language.Make(code))
	}
	if cookie, err := r.Cookie("lang"); err == nil {
		if info, ok := i18n.LocaleInfoFor(strings.ToLower(strings.TrimSpace(cookie.Value))); ok {
			for _, code := range settings.AvailableLanguages {
				if code == info.Code {
					return info.Code
				}
			}
		}
	}
	if len(available) > 0 {
		if tags, _, err := language.ParseAcceptLanguage(r.Header.Get("Accept-Language")); err == nil && len(tags) > 0 {
			_, index, confidence := language.NewMatcher(available).Match(tags...)
			if confidence != language.No && index >= 0 && index < len(settings.AvailableLanguages) {
				return settings.AvailableLanguages[index]
			}
		}
	}
	if _, ok := i18n.LocaleInfoFor(settings.DefaultLanguage); ok {
		return settings.DefaultLanguage
	}
	return i18n.DefaultLocale
}

// notifyMaintainer sends encrypted report content to the security contact.
// An admin fallback receives only a metadata summary.
func (h *ServerHandler) notifyMaintainer(r *http.Request, submission *secreport.Submission, severity, component string) bool {
	if submission == nil {
		return false
	}
	component = h.securityLogComponent(component)
	emailNotified := h.sendSecurityReportEmail(submission, severity, component)
	webhookNotified := h.sendSecurityReportWebhook(r, submission, severity, component)
	return emailNotified || webhookNotified
}

func (h *ServerHandler) sendSecurityReportEmail(submission *secreport.Submission, severity, component string) bool {
	if h.emailSvc == nil || len(submission.EncryptedBody) == 0 {
		return false
	}
	securityRecipient := strings.TrimSpace(h.appConfig.Server.Contact.Security.Email)
	if securityRecipient == "" {
		return h.sendSecurityReportAdminSummary(submission, severity, component)
	}
	locale := securityReportLocale(h.appConfig.Server.I18N.DefaultLanguage)
	subject := i18n.TranslateFormat(locale, "email.security_report_maintainer.subject", "severity", severity, "component", component, "tracking_id", submission.TrackingID)
	switch submission.BodyAlgorithm {
	case secreport.EncryptionMethodPGP:
		return h.sendSecurityReportPGPEmail(securityRecipient, subject, submission)
	case secreport.EncryptionMethodAES:
		return h.sendSecurityReportAESEmail(securityRecipient, subject, locale, submission)
	default:
		log.Printf("security report: unknown encrypted body algorithm %q; maintainer notice skipped", submission.BodyAlgorithm)
		return false
	}
}

func securityReportLocale(locale string) string {
	if _, ok := i18n.LocaleInfoFor(locale); !ok {
		return i18n.DefaultLocale
	}
	return locale
}

func (h *ServerHandler) sendSecurityReportAdminSummary(submission *secreport.Submission, severity, component string) bool {
	to := strings.TrimSpace(h.appConfig.Server.Contact.Admin.Email)
	if to == "" {
		return false
	}
	body := fmt.Sprintf("A security report was received.\nTracking ID: %s\nSeverity: %s\nComponent: %s\n", submission.TrackingID, severity, component)
	if err := h.emailSvc.SendRaw(to, "Security report received", body); err != nil {
		log.Printf("security report: send admin summary notification: %s", sanitizedSecurityReportError(err))
		return false
	}
	return true
}

func (h *ServerHandler) sendSecurityReportPGPEmail(to, subject string, submission *secreport.Submission) bool {
	if err := h.emailSvc.SendRaw(to, subject, string(submission.EncryptedBody)); err != nil {
		log.Printf("security report: send PGP-encrypted maintainer notification: %s", sanitizedSecurityReportError(err))
		return false
	}
	return true
}

func (h *ServerHandler) sendSecurityReportAESEmail(to, subject, locale string, submission *secreport.Submission) bool {
	warning := i18n.Translate(locale, "email.security_report_maintainer.aes_warning")
	filename := "security-report-" + submission.TrackingID + ".aesgcm"
	if err := h.emailSvc.SendRawAttachment(to, subject, warning, filename, "application/octet-stream", submission.EncryptedBody); err != nil {
		log.Printf("security report: send AES-encrypted maintainer attachment: %s", sanitizedSecurityReportError(err))
		return false
	}
	return true
}

func (h *ServerHandler) sendSecurityReportWebhook(r *http.Request, submission *secreport.Submission, severity, component string) bool {
	if h.notifyDispatcher == nil || !h.notifyDispatcher.HasConfiguredWebhook(notify.RoleSecurity) {
		return false
	}
	if r != nil && (urlvar.IsTorRequest(r) || urlvar.IsI2PRequest(r)) {
		log.Printf("WARN security report webhook skipped for Tor/I2P request")
		return false
	}
	payload := notify.Payload{
		Event:      "security.report_received",
		Subject:    "Security report received: " + component,
		Body:       paths.ProjectName + " --maintenance security export " + submission.TrackingID + " --output FILE",
		Severity:   notify.Severity(severity),
		TrackingID: submission.TrackingID,
		Component:  component,
	}
	return h.notifyDispatcher.Send(context.Background(), notify.RoleSecurity, payload)
}

// securityLogComponent preserves a known component label and reduces
// researcher-entered component text to a fixed category before logging.
func (h *ServerHandler) securityLogComponent(component string) string {
	for _, known := range h.securityComponentOptions() {
		if component == known {
			return known
		}
	}
	return "other"
}

func sanitizedSecurityReportError(err error) string {
	if err == nil {
		return "unknown error"
	}
	fields := logging.SanitizeLogFields(map[string]interface{}{"error": err.Error()})
	if safe, ok := fields["error"].(string); ok && safe != "" {
		return safe
	}
	return "security report operation failed"
}

func (h *ServerHandler) securityReportReceivedDetails(trackingID string, notified bool, severity, component string) map[string]interface{} {
	return map[string]interface{}{
		"tracking_id": trackingID,
		"notified":    notified,
		"severity":    severity,
		"component":   h.securityLogComponent(component),
	}
}

// acknowledgeResearcher sends the researcher acknowledgment per Submission
// Flow step 5 — PGP-encrypted to the researcher's supplied key when present.
func validateResearcherAcknowledgmentKey(rawResearcherKey string) ([]byte, error) {
	if strings.TrimSpace(rawResearcherKey) == "" {
		return nil, nil
	}
	publicKey, err := secreport.ResolveResearcherKey(rawResearcherKey)
	if err != nil {
		return nil, err
	}
	if len(publicKey) == 0 {
		return nil, fmt.Errorf("researcher key is empty")
	}
	if _, err := pgp.EncryptMessageToPublicKey(publicKey, []byte("VidVeil security report acknowledgment key validation")); err != nil {
		return nil, fmt.Errorf("researcher key cannot encrypt acknowledgments: %w", err)
	}
	return publicKey, nil
}

func (h *ServerHandler) acknowledgeResearcher(r *http.Request, to string, researcherPublicKey []byte, trackingID, reportToken string) bool {
	if h.emailSvc == nil || to == "" {
		return false
	}
	statusURL, ok := urlvar.BuildAbsoluteURL(r, "/server/security/report/"+trackingID)
	if !ok {
		log.Printf("WARN researcher acknowledgment not sent: no public origin is configured or detected")
		return false
	}
	statusURL += "?token=" + reportToken
	vars := map[string]string{
		"tracking_id": trackingID,
		"status_url":  statusURL,
		"locale":      securityResearcherLanguage(r, h.appConfig.Server.I18N),
	}
	if len(researcherPublicKey) > 0 {
		renderer, ok := h.emailSvc.(interface {
			Render(string, map[string]string) (string, string, error)
		})
		if !ok {
			log.Printf("security report: render researcher acknowledgment template: renderer unavailable")
			return false
		}
		subject, body, err := renderer.Render("security_report_ack", vars)
		if err != nil {
			log.Printf("security report: render researcher acknowledgment template: %s", sanitizedSecurityReportError(err))
			return false
		}
		encrypted, err := pgp.EncryptMessageToPublicKey(researcherPublicKey, []byte(body))
		if err != nil {
			log.Printf("security report: encrypt researcher acknowledgment: %s", sanitizedSecurityReportError(err))
			return false
		}
		if err := h.emailSvc.SendRaw(to, subject, string(encrypted)); err != nil {
			log.Printf("security report: send researcher acknowledgment: %s", sanitizedSecurityReportError(err))
			return false
		}
		return true
	}
	if err := h.emailSvc.Send("security_report_ack", to, vars); err != nil {
		log.Printf("security report: send researcher acknowledgment (plaintext fallback): %s", sanitizedSecurityReportError(err))
		return false
	}
	return true
}

// SecurityPage renders /server/security — human-readable rendering of
// security.txt: contact channels in RFC 9116 preference order, Expires,
// and the Encryption key when a keypair exists. Per AI.md PART 11 "Public
// Pages", rendered from live config — nothing to edit.
func (h *ServerHandler) SecurityPage(w http.ResponseWriter, r *http.Request) {
	if h.serveAPIResponse(w, r, h.APISecurity) {
		return
	}
	details := h.securityOverview(r)

	h.renderServerTemplate(w, r, "server-security", map[string]interface{}{
		"Contacts":           details.contacts,
		"Expires":            details.expires,
		"HasPGPKey":          details.pgpAvailable,
		"DisclosureDays":     h.defaultDisclosureDays(),
		"ContactEnabled":     h.appConfig.Server.Pages.Contact.Enabled,
		"SecurityContactURL": details.securityContactURL,
		"ContactReportURL":   details.reportURL,
	})
}

type securityOverviewDetails struct {
	contacts           []string
	contactValues      []map[string]string
	securityContactURL string
	reportURL          string
	expires            string
	pgpAvailable       bool
	pgpURL             *string
	pgpFingerprint     *string
	policyURL          string
	thanksURL          string
}

func publicPGPKeyDetails(db *database.AppDatabase, configDir string, r *http.Request) (string, string, bool) {
	if db == nil {
		return "", "", false
	}
	meta, err := pgp.GetKeypairMeta(db)
	if err != nil || meta == nil || meta.Revoked || meta.Fingerprint == "" {
		return "", "", false
	}
	info, err := os.Stat(filepath.Join(configDir, "security", pgp.PublicKeyFile))
	if err != nil || !info.Mode().IsRegular() {
		return "", "", false
	}
	return urlvar.BuildPageURL(r, "/.well-known/pgp-key.asc"), strings.ToUpper(meta.Fingerprint), true
}

// securityOverview resolves every public security-contact value once for the
// HTML and JSON mirrors so they cannot advertise different channels.
func (h *ServerHandler) securityOverview(r *http.Request) securityOverviewDetails {
	details := securityOverviewDetails{
		contacts: make([]string, 0, 3), contactValues: make([]map[string]string, 0, 3),
		policyURL: urlvar.BuildPageURL(r, "/server/security/policy"),
		thanksURL: urlvar.BuildPageURL(r, "/server/security/thanks"),
	}
	if reportURL := strings.TrimSpace(h.appConfig.Web.Security.ReportURL); reportURL != "" {
		details.contacts = append(details.contacts, reportURL)
		details.contactValues = append(details.contactValues, map[string]string{"type": "github", "value": reportURL})
	}
	if h.appConfig.Server.Pages.Contact.Enabled && h.secretsMgr != nil {
		if installationSecret, err := h.secretsMgr.GetInstallationSecret(r.Context()); err == nil {
			id := secreport.GenerateSecurityID(installationSecret, time.Now())
			details.securityContactURL = urlvar.BuildPageURL(r, "/server/contact") + "?security_id=" + id
			details.reportURL = urlvar.BuildPageURL(r, "/server/contact")
			details.contacts = append(details.contacts, details.securityContactURL)
			details.contactValues = append(details.contactValues, map[string]string{"type": "contact_form", "value": details.securityContactURL})
		}
	}
	mail := strings.TrimSpace(h.appConfig.Server.Contact.Security.Email)
	if urlvar.IsTorRequest(r) {
		mail = strings.TrimSpace(h.appConfig.Server.Tor.ContactEmail)
	} else if mail == "" {
		mail = strings.TrimSpace(h.appConfig.Server.Contact.Admin.Email)
	}
	mail = strings.TrimPrefix(mail, "mailto:")
	if mail != "" {
		mailto := "mailto:" + mail
		details.contacts = append(details.contacts, mailto)
		details.contactValues = append(details.contactValues, map[string]string{"type": "email", "value": mail})
	}
	details.expires = strings.TrimSpace(h.appConfig.Web.Security.Expires)
	if details.expires == "" {
		details.expires = time.Now().AddDate(1, 0, 0).Format(time.RFC3339)
	}
	// AI.md PART 11 makes public key serving conditional only on a live keypair;
	// there is no operator toggle for the Encryption line or download route.
	if keyURL, fingerprint, available := publicPGPKeyDetails(h.db, h.configDir, r); available {
		details.pgpAvailable = true
		details.pgpURL, details.pgpFingerprint = &keyURL, &fingerprint
	}
	if h.appConfig.Server.Pages.Contact.Enabled {
		details.reportURL = urlvar.BuildPageURL(r, "/server/contact")
	}
	return details
}

// SecurityPolicyPage renders /server/security/policy. Content is config-file
// driven (Web.Security.PolicyText) — per AI.md PART 11 "Security
// Administration": "There are no web routes for server administration."
func (h *ServerHandler) SecurityPolicyPage(w http.ResponseWriter, r *http.Request) {
	if h.serveAPIResponse(w, r, h.APISecurityPolicy) {
		return
	}
	h.renderServerTemplate(w, r, "server-security-policy", map[string]interface{}{
		"PolicyText":     h.appConfig.Web.Security.PolicyText,
		"DisclosureDays": h.defaultDisclosureDays(),
	})
}

// SecurityThanksPage renders /server/security/thanks — researchers who opted
// into credit on disclosed reports, per AI.md PART 11 "Public Pages".
func (h *ServerHandler) SecurityThanksPage(w http.ResponseWriter, r *http.Request) {
	if h.serveAPIResponse(w, r, h.APISecurityThanks) {
		return
	}
	type credit struct {
		Name     string
		Year     string
		Severity string
	}
	var credits []credit
	if h.db != nil {
		entries, err := secreport.ListThanks(r.Context(), h.db)
		if err != nil {
			log.Printf("security thanks: load entries: %v", err)
		} else {
			for _, entry := range entries {
				year := entry.DisclosedOn
				if len(year) >= 4 {
					year = year[:4]
				}
				credits = append(credits, credit{Name: entry.Credit, Year: year, Severity: entry.Severity})
			}
		}
	}
	h.renderServerTemplate(w, r, "server-security-thanks", map[string]interface{}{
		"Credits": credits,
	})
}

// APISecurity returns the JSON mirror of the public security overview.
func (h *ServerHandler) APISecurity(w http.ResponseWriter, r *http.Request) {
	details := h.securityOverview(r)
	pgpInfo := map[string]any{"available": details.pgpAvailable, "url": details.pgpURL, "fingerprint": details.pgpFingerprint}
	data := map[string]any{
		"contacts":   details.contactValues,
		"expires":    details.expires,
		"pgp":        pgpInfo,
		"policy_url": details.policyURL,
		"thanks_url": details.thanksURL,
	}
	if h.appConfig.Server.Pages.Contact.Enabled {
		data["report_url"] = details.reportURL
	}
	WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "data": data})
}

// APISecurityPolicy returns the disclosure policy as Markdown source.
func (h *ServerHandler) APISecurityPolicy(w http.ResponseWriter, r *http.Request) {
	policy := strings.TrimSpace(h.appConfig.Web.Security.PolicyText)
	if policy == "" {
		lang := i18n.DetectLocale(r)
		var b strings.Builder
		fmt.Fprintf(&b, "# %s\n\n", i18n.Translate(lang, "security.policy_title"))
		fmt.Fprintf(&b, "## %s\n\n%s\n\n", i18n.Translate(lang, "security.policy_in_scope_title"), strings.Join([]string{
			i18n.Translate(lang, "security.policy_in_scope_1"),
			i18n.Translate(lang, "security.policy_in_scope_2"),
			i18n.Translate(lang, "security.policy_in_scope_3"),
		}, "\n\n"))
		fmt.Fprintf(&b, "## %s\n\n%s\n\n", i18n.Translate(lang, "security.policy_out_of_scope_title"), strings.Join([]string{
			i18n.Translate(lang, "security.policy_out_of_scope_1"),
			i18n.Translate(lang, "security.policy_out_of_scope_2"),
			i18n.Translate(lang, "security.policy_out_of_scope_3"),
			i18n.Translate(lang, "security.policy_out_of_scope_4"),
		}, "\n\n"))
		fmt.Fprintf(&b, "## %s\n\n%s [%s](%s)%s\n", i18n.Translate(lang, "security.policy_safe_harbor_title"),
			i18n.Translate(lang, "security.policy_safe_harbor_body_pre"), i18n.Translate(lang, "security.policy_safe_harbor_link"),
			urlvar.BuildPageURL(r, "/server/security"), i18n.Translate(lang, "security.policy_safe_harbor_body_post"))
		policy = strings.TrimSpace(b.String())
	}
	WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]string{"policy": policy}})
}

// APISecurityThanks returns the ordered public hall of fame.
func (h *ServerHandler) APISecurityThanks(w http.ResponseWriter, r *http.Request) {
	if h.db == nil {
		WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"entries": []map[string]string{}}})
		return
	}
	entries, err := secreport.ListThanks(r.Context(), h.db)
	if err != nil {
		SendLocalizedError(w, r, CodeServerError, "error.server")
		return
	}
	data := make([]map[string]string, 0, len(entries))
	for _, entry := range entries {
		data = append(data, map[string]string{
			"credit":   entry.Credit,
			"date":     entry.DisclosedOn,
			"severity": entry.Severity,
		})
	}
	WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"entries": data}})
}

// SecurityReportStatusPage renders /server/security/report/{tracking_id} —
// the researcher's one-shot status page, gated by ?token=.
func (h *ServerHandler) SecurityReportStatusPage(w http.ResponseWriter, r *http.Request) {
	if detectResponseFormat(r) == "application/json" {
		writeNoJSONRepresentation(w)
		return
	}
	// AI.md PART 11 "Identical auth response timing": pad every exit path to
	// the same floor so a valid-vs-invalid tracking_id/token can't be
	// distinguished by latency (a classic enumeration timing oracle).
	start := time.Now()
	// The one-shot token travels in the query string (delivered via a private
	// email link); prevent it leaking onward through a Referer header on any
	// outbound link/asset this page might render, and never log the URL.
	w.Header().Set("Referrer-Policy", "no-referrer")
	trackingID := httputil.PathTextValue(chi.URLParam(r, "tracking_id"))
	token := httputil.QueryTextValue(r, "token")
	if h.db == nil || trackingID == "" || token == "" {
		authpad.Wait(start)
		http.NotFound(w, r)
		return
	}
	status, err := secreport.GetReportStatus(r.Context(), h.db, trackingID, token)
	if err != nil {
		authpad.Wait(start)
		http.NotFound(w, r)
		return
	}
	authpad.Wait(start)
	h.renderServerTemplate(w, r, "server-security-report", map[string]interface{}{
		"TrackingID":         status.TrackingID,
		"Status":             status.Status,
		"MaintainerComments": status.MaintainerComments,
		"CreatedAt":          status.CreatedAt.Format("2006-01-02"),
	})
}

// API Routes per AI.md PART 14

// APIAbout handles GET {api_version}/server/about
// Per AI.md PART 14: the endpoint returns the source About document as JSON.
func (h *ServerHandler) APIAbout(w http.ResponseWriter, r *http.Request) {
	r = h.operatorContentRequest(r)
	content, format, ok := operatorSource(r, "about")
	if !ok {
		content, format = builtinAboutContent(h), "markdown"
	}
	if getAPIResponseFormat(r) == "text" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = fmt.Fprintln(w, content)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "data": map[string]interface{}{
		"title": h.appConfig.Server.Branding.Title, "content": content, "format": format,
	}})
}

func (h *ServerHandler) operatorContentRequest(r *http.Request) *http.Request {
	r = withOperatorConfig(r, h.appConfig)
	data := make(map[string]interface{})
	h.addServerTemplateOverlayData(r, data)
	return withOperatorVariables(r, data)
}

func builtinAboutContent(h *ServerHandler) string {
	content := "# VidVeil\n\nVidVeil is a privacy-respecting meta search engine for adult video content. It searches across multiple video sites and presents results from the selected sources in one place.\n\n"
	if tagline := strings.TrimSpace(h.appConfig.Server.Branding.Tagline); tagline != "" {
		content += tagline + "\n\n"
	}
	description := strings.TrimSpace(h.appConfig.Server.Branding.Description)
	if description == "" {
		description = "VidVeil minimizes retained search data while being clear that service access logs can contain request metadata."
	}
	content += description + "\n\n## Features\n\n"
	content += "- Offline access to eligible public information pages through the installable PWA.\n"
	content += "- Search across 27 registered video engines, with availability-aware bang shortcuts and streaming results.\n"
	content += "- Discover videos with autocomplete, related searches, source selection, filters, sorting, and pagination.\n"
	content += "- Keep recent searches in the visitor's browser; privacy-filtered queries may appear in bounded public feeds.\n"
	content += "- Proxy thumbnails and previews to protect visitor privacy.\n"
	content += "- Save, organize, export, import, and clear private favorites without named accounts.\n"
	content += "- Restore access and manage primary and linked anonymous-owner tokens.\n"
	content += "- Choose appearance, language, search behavior, and result preferences.\n"
	content += "- Apply request-country policies and filter AI-generated content by default.\n"
	content += "- Use REST, GraphQL, OpenAPI, and MCP interfaces for supported search and discovery.\n"
	content += "- Configure reports, scheduled tasks, backups, and network access as an operator.\n\n"
	content += "## Links\n\n- [Source](https://github.com/apimgr/vidveil)\n- [Website](https://x.scour.li)\n"
	return content
}

// APIDPO mirrors the public DPO contact page as JSON or plain text.
func (h *ServerHandler) APIDPO(w http.ResponseWriter, r *http.Request) {
	dpo := h.appConfig.Server.Contact.DPO
	dpo.Name = strings.TrimSpace(dpo.Name)
	dpo.Email = strings.TrimSpace(dpo.Email)
	if dpo.Email == "" {
		dpo.Email = strings.TrimSpace(h.appConfig.Server.Contact.General.Email)
	}
	privacyURL := ""
	if _, fqdn, _ := urlvar.GetURLVars(r); fqdn != "" {
		privacyURL = urlvar.BuildURL(r, "/server/privacy")
	}
	if getAPIResponseFormat(r) == "text" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = fmt.Fprintf(w, "name: %s\nemail: %s\nprivacy_url: %s\n", dpo.Name, dpo.Email, privacyURL)
		return
	}
	var privacyURLValue any
	if privacyURL != "" {
		privacyURLValue = privacyURL
	}
	WriteJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "data": map[string]interface{}{
		"name": dpo.Name, "email": dpo.Email, "privacy_url": privacyURLValue,
	}})
}

// APIPrivacy handles GET {api_version}/server/privacy
// Per AI.md PART 14: content negotiation required on every API route.
func (h *ServerHandler) APIPrivacy(w http.ResponseWriter, r *http.Request) {
	r = h.operatorContentRequest(r)
	privacy := h.privacyConfigForDisplay()
	if getAPIResponseFormat(r) == "text" {
		writePrivacyAPIText(w, privacy, time.Now())
		return
	}
	locale := resolveLocale(r)
	updated := time.Now().Format("2006-01-02")
	WriteJSON(w, http.StatusOK, map[string]interface{}{
		"ok":   true,
		"data": privacyAPIResponseData(h, r, privacy, locale, updated),
	})
}

func writePrivacyAPIText(w http.ResponseWriter, privacy config.PrivacyConfig, updated time.Time) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = fmt.Fprintf(w, "policy_version: 1.0\nlast_updated: %s\nuser_accounts: false\nthird_party_sharing: %t\ndata_stored_on_server: %t\ndata_sold: %t\nfavorites_storage: server_side_owner_token\n",
		updated.Format("2006-01-02"), len(privacy.ThirdParty.Services) > 0, privacy.Data.StoredOnServer, privacy.Data.Sold)
}

func privacyAPIResponseData(h *ServerHandler, r *http.Request, privacy config.PrivacyConfig, locale, updated string) map[string]interface{} {
	return map[string]interface{}{
		"policy_version":       "1.0",
		"last_updated":         updated,
		"summary":              privacyAPISummary(privacy),
		"cookies":              privacyAPICookies(privacy, locale),
		"data":                 privacyAPIStoredData(privacy),
		"retention":            privacyAPIRetention(privacy, locale),
		"third_party_services": privacy.ThirdParty.Services,
		"tracking":             privacyAPITracking(h),
		"third_party":          map[string]interface{}{"services": privacy.ThirdParty.Services},
		"ccpa":                 privacyAPICCPA(privacy, r),
		"content":              privacyAPIContent(privacy, locale),
		"data_collection":      privacyAPICollection(privacy),
		"client_side_storage":  []string{"vidveil_history"},
		"server_side_storage": []string{
			"favorites (private to the owner identified by an HttpOnly owner-token cookie; no personal data or account profile)",
		},
		"cookies_used": []string{
			"theme and lang (rendering preferences)",
			"vidveil_pref_* (guest preferences)",
			"cookie_consent and ccpa_opt_out (privacy choices)",
			"age_verification (required by law)",
			"content_restriction_acknowledgment (soft-block regions only)",
			"vidveil_owner_token_ab5213f6 (HttpOnly credential that identifies your private favorites; not an account or personal identifier)",
		},
		"thumbnail_proxy":  true,
		"tor_supported":    true,
		"third_party_sent": "Only the video engines you explicitly search receive your query.",
		"extension":        string(operatorHTML(r, "privacy")),
	}
}

func privacyAPISummary(privacy config.PrivacyConfig) map[string]interface{} {
	return map[string]interface{}{
		"data_stored_on_server": privacy.Data.StoredOnServer,
		"data_sold":             privacy.Data.Sold,
		"user_control":          true,
	}
}

func privacyAPICookies(privacy config.PrivacyConfig, locale string) map[string]interface{} {
	return map[string]interface{}{
		"essential": map[string]interface{}{
			"enabled":     true,
			"description": i18n.Translate(locale, "privacy.cookies.essential"),
		},
		"preferences": map[string]interface{}{
			"enabled":     privacy.Cookies.PreferencesEnabled,
			"description": i18n.Translate(locale, "privacy.cookies.preferences"),
		},
		"analytics": map[string]interface{}{
			"enabled":     privacy.Cookies.AnalyticsEnabled,
			"description": privacy.GetAnalyticsDescription(locale),
		},
	}
}

func privacyAPIStoredData(privacy config.PrivacyConfig) map[string]interface{} {
	return map[string]interface{}{
		"sold":             privacy.Data.Sold,
		"stored_on_server": privacy.Data.StoredOnServer,
		"sharing":          privacy.Data.Sharing,
	}
}

func privacyAPIRetention(privacy config.PrivacyConfig, locale string) map[string]interface{} {
	return map[string]interface{}{
		"period":             privacy.GetRetentionPeriod(locale),
		"export_available":   privacy.Retention.ExportAvailable,
		"deletion_available": privacy.Retention.DeletionAvailable,
	}
}

func privacyAPITracking(h *ServerHandler) map[string]interface{} {
	tracking := h.appConfig.Tracking
	return map[string]interface{}{
		"enabled":   trackingConfigured(tracking),
		"type":      tracking.Type,
		"type_name": trackingTypeName(tracking.Type),
	}
}

func privacyAPICCPA(privacy config.PrivacyConfig, r *http.Request) map[string]interface{} {
	return map[string]interface{}{
		"applicable":     privacy.Data.Sold,
		"opt_out_url":    "/server/privacy#ccpa-opt-out",
		"user_opted_out": hasCCPAOptOut(r),
	}
}

func privacyAPIContent(privacy config.PrivacyConfig, locale string) map[string]interface{} {
	return map[string]interface{}{
		"consent_message": privacy.GetConsentBanner(locale).Message,
		"data_usage":      privacy.GetDataUsageContent(),
	}
}

func privacyAPICollection(privacy config.PrivacyConfig) map[string]interface{} {
	return map[string]interface{}{
		"user_accounts":       false,
		"browser_fingerprint": false,
		"user_profiles":       false,
		"third_party_sharing": len(privacy.ThirdParty.Services) > 0,
		"data_sold":           privacy.Data.Sold,
	}
}

// APIContact handles POST {api_version}/server/contact
// Per AI.md PART 9: error codes must use standard constants from response.go.
func (h *ServerHandler) APIContact(w http.ResponseWriter, r *http.Request) {
	h.apiContactWorkflow(w, r)
}

type securityReportFormData struct {
	name, email, component, severity                    string
	summary, steps, impact, creditPreference            string
	endpoint, suggestedFix, researcherGPG, creditHandle string
}

func (h *ServerHandler) apiSecurityReportSubmit(w http.ResponseWriter, r *http.Request, securityID string) {
	if !h.validateSecurityReportSubmission(w, r) {
		return
	}
	form := securityReportFormFromRequest(r)

	disclosureDays := h.defaultDisclosureDays()
	if v, err := strconv.Atoi(httputil.FormTextValue(r, "disclosure_days")); err == nil && v > 0 {
		disclosureDays = v
	}

	idWindow, validID := h.securityIDWindow(r, securityID)
	if !validID {
		SendLocalizedError(w, r, CodeValidation, "error.invalid_input")
		return
	}
	researcherPublicKey, err := validateResearcherAcknowledgmentKey(form.researcherGPG)
	if err != nil {
		sendErrorWithDetails(w, CodeValidation, "Invalid researcher public key.", map[string]string{"field": "researcher_gpg", "rule": "invalid_key"})
		return
	}
	submission, err := h.createSecurityReport(r, form, idWindow, disclosureDays)
	if err != nil {
		h.releaseContactRate(r)
		log.Printf("security report: create: %v", err)
		SendLocalizedError(w, r, CodeServerError, "error.server")
		return
	}

	maintainerNotified := h.notifyMaintainer(r, submission, form.severity, form.component)
	h.acknowledgeResearcher(r, form.email, researcherPublicKey, submission.TrackingID, submission.ReportToken)

	h.logSecurityReportReceived(h.securityReportReceivedDetails(submission.TrackingID, maintainerNotified, form.severity, form.component))

	SendOK(w, map[string]interface{}{"tracking_id": submission.TrackingID})
}

func (h *ServerHandler) validateSecurityReportSubmission(w http.ResponseWriter, r *http.Request) bool {
	if field := securityContactLengthError(r); field != "" {
		sendErrorWithDetails(w, CodeValidation, "Contact field exceeds its maximum length.", map[string]string{"field": field, "rule": "max_length"})
		return false
	}
	if securityContactValidationError(r) != "" {
		SendLocalizedError(w, r, CodeValidation, "error.invalid_input")
		return false
	}
	form := securityReportFormFromRequest(r)
	if form.name == "" || form.email == "" || form.component == "" || form.severity == "" || form.summary == "" ||
		form.steps == "" || form.impact == "" || form.creditPreference == "" || httputil.FormTextValue(r, "disclosure_agreement") == "" {
		SendLocalizedError(w, r, CodeValidation, "error.invalid_input")
		return false
	}
	if _, err := mail.ParseAddress(form.email); err != nil {
		SendLocalizedError(w, r, CodeValidation, "error.invalid_input")
		return false
	}
	if reason := h.contactRateError(r); reason != "" {
		h.contactFormFailure(w, r, reason, true)
		return false
	}
	return true
}

func securityReportFormFromRequest(r *http.Request) securityReportFormData {
	return securityReportFormData{
		name:      strings.TrimSpace(httputil.FormTextValue(r, "name")),
		email:     strings.TrimSpace(httputil.FormTextValue(r, "email")),
		component: resolveSecurityComponent(r), severity: httputil.FormTextValue(r, "severity"),
		summary: httputil.FormTextValue(r, "summary"), steps: httputil.FormTextValue(r, "steps"),
		impact: httputil.FormTextValue(r, "impact"), creditPreference: httputil.FormTextValue(r, "credit_preference"),
		endpoint:      strings.TrimSpace(httputil.FormTextValue(r, "endpoint")),
		suggestedFix:  strings.TrimSpace(httputil.FormTextValue(r, "suggested_fix")),
		researcherGPG: strings.TrimSpace(httputil.FormTextValue(r, "researcher_gpg")),
		creditHandle:  httputil.FormTextValue(r, "credit_handle"),
	}
}

func (h *ServerHandler) createSecurityReport(r *http.Request, form securityReportFormData, idWindow int64, disclosureDays int) (*secreport.Submission, error) {
	body := securityReportBody(form.severity, form.component, form.endpoint, form.summary, form.steps, form.impact, form.suggestedFix)
	return secreport.CreateReport(r.Context(), h.db, h.configDir, h.appConfig.Server.Security.EncryptionKey, secreport.Input{
		IDWindow: idWindow, Severity: form.severity, Component: form.component, Body: body,
		ResearcherEmail: form.email, ResearcherLanguage: securityResearcherLanguage(r, h.appConfig.Server.I18N),
		ResearcherGPGFingerprint: form.researcherGPG,
		CVERequested:             httputil.FormTextValue(r, "cve_requested") != "",
		DisclosureWindowDays:     disclosureDays,
		CreditPreference:         storedSecurityCreditPreference(form.creditPreference),
		CreditName:               securityCreditName(form.creditPreference, form.name, form.creditHandle),
		AppVersion:               version.GetVersion(), CommitHash: version.GetVersionInfo()["commit"],
	})
}

// APIHelp handles GET {api_version}/server/help
// Per AI.md PART 14: content negotiation required; health API is at {api_version}/server/healthz.
func (h *ServerHandler) APIHelp(w http.ResponseWriter, r *http.Request) {
	locale := i18n.DetectLocale(r)
	WriteJSON(w, http.StatusOK, map[string]interface{}{
		"ok": true,
		"data": map[string]interface{}{
			"title":   i18n.Translate(locale, "help.title"),
			"content": h.appConfig.Server.Pages.Help.Content.ResolveWithFallback(locale, config.DefaultHelpContent),
			"format":  "markdown",
			"pages":   pagePayload(pagesForHub("help", h.appConfig), locale),
		},
	})
}

// APITerms handles GET {api_version}/server/terms
// Per AI.md PART 14, it returns the localized terms source and format.
func (h *ServerHandler) APITerms(w http.ResponseWriter, r *http.Request) {
	r = h.operatorContentRequest(r)
	content, format, ok := operatorSource(r, "terms")
	if !ok {
		content, format = builtinTermsContent(h, r), "markdown"
	}
	if getAPIResponseFormat(r) == "text" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = fmt.Fprintln(w, content)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]interface{}{
		"ok": true,
		"data": map[string]interface{}{
			"title": i18n.Translate(i18n.DetectLocale(r), "terms.title"), "content": content, "format": format,
		},
	})
}

func builtinTermsContent(h *ServerHandler, r *http.Request) string {
	locale := i18n.DetectLocale(r)
	appName := h.appConfig.Server.Branding.Title
	content := "# " + i18n.Translate(locale, "terms.title") + "\n\n"
	content += i18n.TranslateFormat(locale, "terms.acceptance_body", "app_name", appName) + "\n\n"
	content += i18n.TranslateFormat(locale, "terms.last_updated", "date", version.GetVersionInfo()["build_time"]) + "\n\n"
	content += "## " + i18n.Translate(locale, "terms.eligibility") + "\n\n"
	content += i18n.TranslateFormat(locale, "terms.eligibility_body", "app_name", appName) + "\n\n"
	content += "## " + i18n.Translate(locale, "terms.acceptable_use") + "\n\n"
	content += i18n.TranslateFormat(locale, "terms.acceptable_use_intro", "app_name", appName) + "\n\n"
	content += "- " + i18n.Translate(locale, "terms.rule_illegal_content") + "\n"
	content += "- " + i18n.Translate(locale, "terms.rule_circumvent") + "\n"
	content += "- " + i18n.Translate(locale, "terms.rule_overload") + "\n"
	content += "- " + i18n.Translate(locale, "terms.rule_probe") + "\n"
	content += "- " + i18n.Translate(locale, "terms.rule_automation") + "\n\n"
	content += "## " + i18n.Translate(locale, "terms.third_party") + "\n\n"
	content += i18n.TranslateFormat(locale, "terms.third_party_body", "app_name", appName) + "\n\n"
	content += "## " + i18n.Translate(locale, "terms.no_warranty") + "\n\n"
	content += i18n.Translate(locale, "terms.no_warranty_body") + "\n\n"
	content += "## " + i18n.Translate(locale, "terms.liability") + "\n\n"
	content += i18n.TranslateFormat(locale, "terms.liability_body", "app_name", appName) + "\n\n"
	content += "## " + i18n.Translate(locale, "terms.changes") + "\n\n"
	content += i18n.Translate(locale, "terms.changes_body") + "\n\n"
	content += "## " + i18n.Translate(locale, "terms.governing_law") + "\n\n"
	content += i18n.Translate(locale, "terms.governing_law_body") + "\n\n"
	content += "## " + i18n.Translate(locale, "terms.questions") + "\n\n"
	content += i18n.Translate(locale, "terms.questions_prefix") + " [" + i18n.Translate(locale, "security.title") + "](" + templatePath(r, "/server/security") + ").\n"
	return content
}

// writeGuaranteedErrorPage writes a minimal, hardcoded, content-negotiated
// error body when template rendering itself has failed — deliberately
// independent of html/template (the failing subsystem), matching the
// canonical error envelope for API/JSON clients and a themeless minimal HTML
// page for browsers, per AI.md PART 16 "Error Pages". Mirrors the
// package-server guaranteedRecoverer fallback (src/server/middleware_recover.go);
// duplicated locally rather than shared to avoid an import cycle (package
// server already imports package handler).
func writeGuaranteedErrorPage(w http.ResponseWriter, r *http.Request, status int, titleMessage ...string) {
	title, message := guaranteedErrorText(status, titleMessage)
	accept := r.Header.Get("Accept")
	wantsJSON := strings.HasPrefix(r.URL.Path, "/api/") || strings.Contains(accept, "application/json")
	if wantsJSON {
		writeGuaranteedJSONError(w, status, message)
		return
	}
	if strings.Contains(accept, "text/plain") {
		writeGuaranteedTextError(w, status, title, message)
		return
	}
	writeGuaranteedHTMLError(w, status, title, message)
}

func guaranteedErrorText(status int, titleMessage []string) (string, string) {
	title := http.StatusText(status)
	if title == "" {
		title = "Server Error"
	}
	message := title
	if status >= http.StatusInternalServerError {
		message = "Something went wrong on our end. Please try again later."
	}
	if len(titleMessage) > 0 && titleMessage[0] != "" {
		title = titleMessage[0]
	}
	if len(titleMessage) > 1 && titleMessage[1] != "" {
		message = titleMessage[1]
	}
	return title, message
}

func writeGuaranteedJSONError(w http.ResponseWriter, status int, message string) {
	code := guaranteedErrorCode(status)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `{"ok":false,"error":%q,"message":%q,"details":{}}`+"\n", code, message)
}

func guaranteedErrorCode(status int) string {
	code := CodeServerError
	switch status {
	case http.StatusBadRequest:
		code = CodeBadRequest
	case http.StatusUnauthorized:
		code = CodeUnauthorized
	case http.StatusForbidden:
		code = CodeForbidden
	case http.StatusNotFound:
		code = CodeNotFound
	case http.StatusMethodNotAllowed:
		code = CodeMethodNotAllowed
	case http.StatusNotAcceptable:
		code = CodeNotAcceptable
	case http.StatusRequestTimeout:
		code = CodeRequestTimeout
	case http.StatusRequestEntityTooLarge:
		code = CodeContentTooLarge
	case http.StatusUnsupportedMediaType:
		code = CodeUnsupportedMediaType
	case http.StatusTooManyRequests:
		code = CodeRateLimited
	case http.StatusServiceUnavailable:
		code = CodeMaintenance
	}
	return code
}

func writeGuaranteedTextError(w http.ResponseWriter, status int, title, message string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, "%d %s: %s\n", status, title, message)
}

func writeGuaranteedHTMLError(w http.ResponseWriter, status int, title, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `<!DOCTYPE html><html lang="en"><head><meta charset="utf-8"><title>%d %s</title></head><body><h1>%d %s</h1><p>%s</p></body></html>`,
		status, title, status, title, message)
}
