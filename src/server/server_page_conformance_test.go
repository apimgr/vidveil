// SPDX-License-Identifier: MIT
package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/handler"
	"github.com/apimgr/vidveil/src/server/service/database"
	"github.com/apimgr/vidveil/src/server/service/secreport"
	"github.com/go-chi/chi/v5"
	"golang.org/x/net/html"
)

func TestServerPageConformance(t *testing.T) {
	s := newTestServer(t)
	paths := []string{
		"/server/about", "/server/privacy", "/server/contact", "/server/dpo",
		"/server/help", "/server/terms", "/server/security",
		"/server/security/policy", "/server/security/thanks",
		"/server/preferences", "/server/docs/swagger", "/server/docs/graphql",
		"/server/healthz",
	}
	paths = append(paths, handler.RegisteredHubPagePaths(s.appConfig)...)
	paths = uniquePagePaths(paths)
	for _, path := range paths {
		t.Run(strings.TrimPrefix(path, "/"), func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, path, nil)
			request.Header.Set("Accept", "text/html")
			request.Header.Set("User-Agent", "Mozilla/5.0")
			request.AddCookie(&http.Cookie{Name: "age_verified", Value: "1"})
			s.router.ServeHTTP(recorder, request)
			if recorder.Code != http.StatusOK {
				t.Fatalf("GET %s returned %d: %s", path, recorder.Code, recorder.Body.String())
			}
			checkServerPageDocument(t, s, path, recorder.Body.String(), false)

			textBrowser := httptest.NewRecorder()
			textRequest := httptest.NewRequest(http.MethodGet, path, nil)
			textRequest.Header.Set("Accept", "text/html")
			textRequest.Header.Set("User-Agent", "Lynx/2.9.0")
			textRequest.AddCookie(&http.Cookie{Name: "age_verified", Value: "1"})
			s.router.ServeHTTP(textBrowser, textRequest)
			if textBrowser.Code != http.StatusOK {
				t.Fatalf("text-browser GET %s returned %d: %s", path, textBrowser.Code, textBrowser.Body.String())
			}
			checkServerPageDocument(t, s, path, textBrowser.Body.String(), true)
		})
	}

	t.Run("security-report-status", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "server.db")
		schema, err := database.NewSchemaManager(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := schema.EnsureSchema(); err != nil {
			_ = schema.Close()
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := schema.Close(); err != nil {
				t.Errorf("close conformance schema: %v", err)
			}
		})
		s.appConfig.Server.Security.EncryptionKey = strings.Repeat("a", 64)
		s.serverHandler.SetDatabase(schema.GetAppDatabase())
		submission, err := secreport.CreateReport(t.Context(), schema.GetAppDatabase(), s.configDir, s.appConfig.Server.Security.EncryptionKey, secreport.Input{
			IDWindow: time.Now().Unix(), Severity: "low", Component: "conformance",
			Body: []byte("conformance report"), CreditPreference: "none",
		})
		if err != nil {
			t.Fatal(err)
		}
		path := "/server/security/report/" + submission.TrackingID
		request := httptest.NewRequest(http.MethodGet, path+"?token="+url.QueryEscape(submission.ReportToken), nil)
		request.Header.Set("Accept", "text/html")
		request.Header.Set("User-Agent", "Mozilla/5.0")
		request.AddCookie(&http.Cookie{Name: "age_verified", Value: "1"})
		recorder := httptest.NewRecorder()
		s.router.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK {
			t.Fatalf("GET %s returned %d: %s", path, recorder.Code, recorder.Body.String())
		}
		checkServerPageDocument(t, s, path, recorder.Body.String(), false)
	})

	t.Run("themed-error-statuses", func(t *testing.T) {
		statuses := []struct {
			code  int
			title string
		}{
			{http.StatusBadRequest, "Bad Request"},
			{http.StatusRequestTimeout, "Request Timeout"},
			{http.StatusRequestEntityTooLarge, "Request Entity Too Large"},
			{http.StatusUnsupportedMediaType, "Unsupported Media Type"},
			{http.StatusUnauthorized, "Unauthorized"},
			{http.StatusForbidden, "Forbidden"},
			{http.StatusNotFound, "Not Found"},
			{http.StatusInternalServerError, "Internal Server Error"},
			{http.StatusBadGateway, "Bad Gateway"},
			{http.StatusServiceUnavailable, "Service Unavailable"},
		}
		for _, status := range statuses {
			t.Run(strconv.Itoa(status.code), func(t *testing.T) {
				path := "/server/__error_" + strconv.Itoa(status.code)
				request := httptest.NewRequest(http.MethodGet, path, nil)
				request.Header.Set("Accept", "text/html")
				request.Header.Set("User-Agent", "Mozilla/5.0")
				request.AddCookie(&http.Cookie{Name: "age_verified", Value: "1"})
				request = request.WithContext(context.WithValue(request.Context(), handler.CSRFTokenKey, "conformance-token"))
				recorder := httptest.NewRecorder()
				s.searchHandler.RenderErrorPage(recorder, request, status.code, status.title, status.title+" details")
				if recorder.Code != status.code {
					t.Fatalf("error render status = %d, want %d", recorder.Code, status.code)
				}
				checkServerPageDocument(t, s, path, recorder.Body.String(), false)
			})
		}
	})

	t.Run("branded-404", func(t *testing.T) {
		const path = "/server/__page_conformance_missing__"
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("Accept", "text/html")
		request.Header.Set("User-Agent", "Mozilla/5.0")
		request.AddCookie(&http.Cookie{Name: "age_verified", Value: "1"})
		s.router.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusNotFound {
			t.Fatalf("GET %s returned %d, want 404", path, recorder.Code)
		}
		checkServerPageDocument(t, s, path, recorder.Body.String(), false)
	})

	t.Run("operator-header-fragment", func(t *testing.T) {
		defaultHeader := renderConformancePage(t, s, "/server/about")
		custom := newTestServerWithCfg(t, func(cfg *config.AppConfig) {
			cfg.Server.Branding.Content.Header.Format = "html"
			cfg.Server.Branding.Content.Header.Body.Text = "<p>Conformance header fragment</p>"
		})
		customHeader := renderConformancePage(t, custom, "/server/about")
		defaultChildren := elementChildren(defaultHeader)
		customChildren := elementChildren(customHeader)
		if len(defaultChildren) != 4 || len(customChildren) != 5 {
			t.Fatalf("header element counts: default=%d custom=%d, want 4 and 5", len(defaultChildren), len(customChildren))
		}
		for i := range defaultChildren {
			if defaultChildren[i].Data != customChildren[i].Data || attr(defaultChildren[i], "class") != attr(customChildren[i], "class") {
				t.Errorf("operator header fragment changed header element %d", i)
			}
		}
		last := customChildren[len(customChildren)-1]
		if last.Data != "p" || strings.TrimSpace(textContent(last)) != "Conformance header fragment" {
			t.Errorf("operator fragment is not the last header element: <%s>%s", last.Data, textContent(last))
		}
	})
}

func TestFooterBrandingExtendsBuiltInFooter(t *testing.T) {
	s := newTestServer(t)
	s.appConfig.Server.Branding.Content.Footer = config.BrandingPageContent{
		Format: "html",
		Body:   config.LocalizedContentBody{Text: `<p id="operator-footer">Operator footer</p>`},
	}
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/server/about", nil)
	request.Header.Set("Accept", "text/html")
	request.Header.Set("User-Agent", "Mozilla/5.0")
	request.AddCookie(&http.Cookie{Name: "age_verified", Value: "1"})
	s.router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET /server/about returned %d: %s", recorder.Code, recorder.Body.String())
	}
	body := recorder.Body.String()
	customIndex := strings.Index(body, "Operator footer")
	navIndex := strings.Index(body, `class="site-footer-nav"`)
	brandingIndex := strings.Index(body, `class="site-footer-branding"`)
	if customIndex < 0 || navIndex < 0 || brandingIndex < 0 || customIndex > navIndex || navIndex > brandingIndex {
		t.Fatalf("custom footer must precede the built-in footer rows, which must remain present: %q", body)
	}
}

func TestEmptyOperatorFooterDoesNotRenderABlock(t *testing.T) {
	s := newTestServer(t)
	s.appConfig.Server.Branding.Content.Footer = config.BrandingPageContent{
		Format: "html",
		Body:   config.LocalizedContentBody{Text: " \n\t "},
	}
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/server/about", nil)
	request.Header.Set("Accept", "text/html")
	request.Header.Set("User-Agent", "Mozilla/5.0")
	request.AddCookie(&http.Cookie{Name: "age_verified", Value: "1"})
	s.router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET /server/about returned %d: %s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), `class="site-footer-custom"`) {
		t.Fatalf("empty operator footer rendered a custom block: %q", recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), `class="site-footer-branding"`) {
		t.Fatal("default footer branding is missing")
	}
}

func TestAgeVerificationPagesLoadSharedStylesheets(t *testing.T) {
	s := newTestServer(t)
	for _, test := range []struct {
		name      string
		userAgent string
	}{
		{name: "browser", userAgent: "Mozilla/5.0"},
		{name: "no-javascript-browser", userAgent: "Lynx/2.9.0"},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/age-verify", nil)
			request.Header.Set("Accept", "text/html")
			request.Header.Set("User-Agent", test.userAgent)
			recorder := httptest.NewRecorder()
			s.router.ServeHTTP(recorder, request)
			if recorder.Code != http.StatusOK {
				t.Fatalf("GET /age-verify returned %d: %s", recorder.Code, recorder.Body.String())
			}

			body := recorder.Body.String()
			previous := -1
			for _, stylesheet := range []string{
				"/static/css/common.css",
				"/static/css/runtime.css",
				"/static/css/components.css",
				"/static/css/public.css",
			} {
				index := strings.Index(body, stylesheet)
				if index < 0 {
					t.Errorf("age verification page omits %s", stylesheet)
					continue
				}
				if index <= previous {
					t.Errorf("age verification stylesheet %s is out of shared load order", stylesheet)
				}
				previous = index
			}
			if strings.Contains(body, "ZgotmplZ") {
				t.Error("age verification page contains a template escaping failure")
			}
			if !strings.Contains(body, `data-toast-duration=`) || !strings.Contains(body, `data-toast-warning-duration=`) {
				t.Error("age verification page omits toast timing attributes")
			}
		})
	}
}

func TestInteractiveAPIDocumentationAssetsAreSelfHosted(t *testing.T) {
	s := newTestServer(t)
	assets := map[string]string{
		"/static/vendor/swagger-ui/swagger-ui.css":                  "text/css",
		"/static/vendor/swagger-ui/swagger-ui-bundle.js":            "javascript",
		"/static/vendor/swagger-ui/swagger-ui-standalone-preset.js": "javascript",
		"/static/vendor/graphiql/graphiql.min.css":                  "text/css",
		"/static/vendor/graphiql/graphiql.min.js":                   "javascript",
		"/static/vendor/graphiql/react.production.min.js":           "javascript",
		"/static/vendor/graphiql/react-dom.production.min.js":       "javascript",
		"/static/js/docs-swagger.js":                                "javascript",
		"/static/js/docs-graphql.js":                                "javascript",
	}
	for path, contentType := range assets {
		t.Run(strings.TrimPrefix(path, "/static/"), func(t *testing.T) {
			recorder := httptest.NewRecorder()
			s.router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
			if recorder.Code != http.StatusOK {
				t.Fatalf("GET %s returned %d", path, recorder.Code)
			}
			if got := recorder.Header().Get("Content-Type"); !strings.Contains(got, contentType) {
				t.Errorf("GET %s Content-Type = %q, want to contain %q", path, got, contentType)
			}
			if recorder.Body.Len() == 0 {
				t.Errorf("GET %s returned an empty asset", path)
			}
		})
	}
}

func renderConformancePage(t *testing.T, s *Server, path string) *html.Node {
	t.Helper()
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.Header.Set("Accept", "text/html")
	request.Header.Set("User-Agent", "Mozilla/5.0")
	request.AddCookie(&http.Cookie{Name: "age_verified", Value: "1"})
	s.router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET %s returned %d: %s", path, recorder.Code, recorder.Body.String())
	}
	root, err := html.Parse(strings.NewReader(recorder.Body.String()))
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return findNodes(root, func(node *html.Node) bool {
		return node.Type == html.ElementNode && node.Data == "header" && hasClass(node, "site-header")
	})[0]
}

func elementChildren(node *html.Node) []*html.Node {
	children := make([]*html.Node, 0)
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if child.Type == html.ElementNode {
			children = append(children, child)
		}
	}
	return children
}

func uniquePagePaths(paths []string) []string {
	seen := make(map[string]struct{}, len(paths))
	result := make([]string, 0, len(paths))
	for _, path := range paths {
		if _, exists := seen[path]; exists {
			continue
		}
		seen[path] = struct{}{}
		result = append(result, path)
	}
	return result
}

func checkServerPageDocument(t *testing.T, s *Server, pagePath, document string, textBrowser bool) {
	t.Helper()
	root, err := html.Parse(strings.NewReader(document))
	if err != nil {
		t.Fatalf("parse HTML: %v", err)
	}

	mainCount := len(findNodes(root, func(node *html.Node) bool { return node.Type == html.ElementNode && node.Data == "main" }))
	if mainCount != 1 {
		t.Errorf("%s has %d main elements, want 1", pagePath, mainCount)
	}
	titles := findNodes(root, func(node *html.Node) bool {
		return node.Type == html.ElementNode && node.Data == "h1" && hasClass(node, "page-title")
	})
	if len(titles) != 1 {
		t.Errorf("%s has %d h1.page-title elements, want 1", pagePath, len(titles))
	}
	containers := findNodes(root, func(node *html.Node) bool { return node.Type == html.ElementNode && hasClass(node, "container") })
	if len(containers) == 0 {
		t.Errorf("%s has no shared container", pagePath)
	}
	pageHeaders := findNodes(root, func(node *html.Node) bool { return node.Type == html.ElementNode && hasClass(node, "page-header") })
	if len(pageHeaders) != 1 {
		t.Errorf("%s has %d page headers, want 1", pagePath, len(pageHeaders))
	}
	if len(pageHeaders) == 1 && len(findDescendants(pageHeaders[0], func(node *html.Node) bool {
		return node.Type == html.ElementNode && hasClass(node, "page-lead")
	})) != 1 {
		t.Errorf("%s page header must contain one page lead", pagePath)
	}
	for _, container := range containers {
		widths := 0
		for _, width := range []string{"container-sm", "container-md", "container-lg"} {
			if hasClass(container, width) {
				widths++
			}
		}
		if widths != 1 {
			t.Errorf("%s container has %d width modifiers, want exactly 1", pagePath, widths)
		}
	}

	cards := findNodes(root, func(node *html.Node) bool { return node.Type == html.ElementNode && hasClass(node, "section-card") })
	if len(cards) == 0 {
		t.Errorf("%s has no section card", pagePath)
	}
	for _, card := range cards {
		labelledBy := attr(card, "aria-labelledby")
		if labelledBy == "" {
			t.Errorf("%s has an unlabelled section card", pagePath)
			continue
		}
		label := findNodes(card, func(node *html.Node) bool {
			return node.Type == html.ElementNode && node.Data == "h2" && attr(node, "id") == labelledBy
		})
		if len(label) != 1 {
			t.Errorf("%s section card label %q does not identify exactly one h2", pagePath, labelledBy)
		}
	}
	for _, heading := range findNodes(root, func(node *html.Node) bool { return node.Type == html.ElementNode && node.Data == "h2" }) {
		if ancestorWithClass(heading, "section-card") == nil {
			t.Errorf("%s has an h2 outside a section card", pagePath)
		}
	}
	for _, card := range cards {
		if ancestorWithClass(card, "section-card") != nil {
			t.Errorf("%s nests section cards", pagePath)
		}
	}

	breadcrumbs := findNodes(root, func(node *html.Node) bool { return node.Type == html.ElementNode && hasClass(node, "breadcrumb") })
	if strings.HasPrefix(pagePath, "/server/preferences/") || strings.HasPrefix(pagePath, "/server/help/") || strings.HasPrefix(pagePath, "/server/security/") {
		if len(breadcrumbs) != 1 {
			t.Errorf("%s has %d breadcrumbs, want 1", pagePath, len(breadcrumbs))
		} else if len(findDescendants(breadcrumbs[0], func(node *html.Node) bool { return node.Type == html.ElementNode && node.Data == "a" })) != 1 {
			t.Errorf("%s breadcrumb must contain exactly one link", pagePath)
		}
	} else if len(breadcrumbs) != 0 {
		t.Errorf("hub or top-level page %s has a breadcrumb", pagePath)
	}

	checkSkipLinks(t, pagePath, root)
	checkServerHeader(t, pagePath, root)
	checkServerBodyConformance(t, pagePath, root, textBrowser)
	if pagePath == "/server/healthz" {
		checkHealthPageRendering(t, root)
	}
	checkProjectJavaScript(t, pagePath, root, textBrowser)
	checkNoInlineBehavior(t, pagePath, root)
	checkImagesAndForms(t, pagePath, root)
	checkTables(t, pagePath, root)
	checkInternalLinks(t, s, pagePath, root)
}

func checkServerBodyConformance(t *testing.T, pagePath string, root *html.Node, textBrowser bool) {
	t.Helper()
	bodies := findNodes(root, func(node *html.Node) bool {
		return node.Type == html.ElementNode && node.Data == "body"
	})
	if len(bodies) != 1 {
		t.Errorf("%s has %d body elements, want 1", pagePath, len(bodies))
		return
	}
	body := bodies[0]
	for _, attribute := range body.Attr {
		if attribute.Key != "class" {
			t.Errorf("%s body has forbidden %s attribute", pagePath, attribute.Key)
		}
	}
	classes := strings.Fields(attr(body, "class"))
	if len(classes) > 1 || (len(classes) == 1 && !strings.HasPrefix(classes[0], "page-")) {
		t.Errorf("%s body has invalid page-hook classes %q", pagePath, classes)
	}

	children := elementChildren(body)
	index := 0
	expect := func(name, class string) *html.Node {
		t.Helper()
		if index >= len(children) {
			t.Errorf("%s body is missing <%s class=%q> at position %d", pagePath, name, class, index+1)
			return nil
		}
		child := children[index]
		index++
		if child.Data != name || (class != "" && !hasClass(child, class)) {
			t.Errorf("%s body child %d is <%s class=%q>, want <%s class=%q>", pagePath, index, child.Data, attr(child, "class"), name, class)
			return nil
		}
		return child
	}

	for _, target := range []string{"#main-content", "#navigation"} {
		link := expect("a", "skip-link")
		if link != nil && attr(link, "href") != target {
			t.Errorf("%s body skip link %d targets %q, want %q", pagePath, index, attr(link, "href"), target)
		}
	}
	for index < len(children) && hasClass(children[index], "site-banner") {
		index++
	}
	expect("div", "banner-dock")
	expect("input", "nav-checkbox")
	expect("header", "site-header")
	main := expect("main", "site-main")
	if main != nil && attr(main, "id") != "main-content" {
		t.Errorf("%s main id is %q, want main-content", pagePath, attr(main, "id"))
	}
	expect("footer", "site-footer")
	expect("nav", "nav-panel")
	expect("label", "nav-overlay")
	expect("div", "toast-container")
	if index < len(children) && children[index].Data == "noscript" {
		index++
	}
	script := expect("script", "")
	if script != nil && !strings.Contains(attr(script, "src"), "/static/js/app.js") {
		t.Errorf("%s shared body script is %q, want app.js", pagePath, attr(script, "src"))
	}
	for index < len(children) {
		child := children[index]
		index++
		source := attr(child, "src")
		if child.Data != "script" || textBrowser ||
			(!strings.Contains(source, "/static/js/components/") && !strings.Contains(source, "/static/js/pages/")) || !hasAttr(child, "defer") {
			t.Errorf("%s has an unexpected element after the shared app.js script: <%s src=%q defer=%q>", pagePath, child.Data, source, attr(child, "defer"))
		}
	}
}

func checkHealthPageRendering(t *testing.T, root *html.Node) {
	t.Helper()
	stats := findNodes(root, func(node *html.Node) bool {
		return node.Type == html.ElementNode && node.Data == "dl" && hasClass(node, "info-list") && hasClass(node, "stats-grid")
	})
	if len(stats) != 1 {
		t.Errorf("/server/healthz has %d info-list stats grids, want 1", len(stats))
	}
	checkedRegions := findNodes(root, func(node *html.Node) bool {
		return node.Type == html.ElementNode && hasClass(node, "health-checked")
	})
	if len(checkedRegions) != 1 {
		t.Errorf("/server/healthz has %d last-checked regions, want 1", len(checkedRegions))
		return
	}
	refreshLinks := findNodes(checkedRegions[0], func(node *html.Node) bool {
		return node.Type == html.ElementNode && node.Data == "a" && attr(node, "href") == "/server/healthz"
	})
	if len(refreshLinks) != 1 {
		t.Errorf("/server/healthz must show one manual refresh link, got %d", len(refreshLinks))
	}
	checkedTimes := findNodes(checkedRegions[0], func(node *html.Node) bool {
		return node.Type == html.ElementNode && node.Data == "time" && attr(node, "id") == "hz-timestamp" && attr(node, "datetime") != ""
	})
	if len(checkedTimes) != 1 {
		t.Errorf("/server/healthz must show one last-checked time")
	}
	if len(findNodes(root, func(node *html.Node) bool {
		return node.Type == html.ElementNode && node.Data == "meta" && strings.EqualFold(attr(node, "http-equiv"), "refresh")
	})) != 0 {
		t.Errorf("/server/healthz must not force an inaccessible timed page refresh")
	}
	statuses := findNodes(root, func(node *html.Node) bool {
		return node.Type == html.ElementNode && node.Data == "span" && hasClass(node, "status")
	})
	if len(statuses) == 0 {
		t.Fatal("/server/healthz has no status cells")
	}
	for _, status := range statuses {
		valid := (hasClass(status, "status-ok") && strings.Contains(textContent(status), "✅")) ||
			(hasClass(status, "status-warning") && strings.Contains(textContent(status), "⚠️")) ||
			(hasClass(status, "status-error") && strings.Contains(textContent(status), "❌"))
		if !valid {
			t.Errorf("/server/healthz status cell lacks its matching class and icon: %q", textContent(status))
		}
	}
}

func checkProjectJavaScript(t *testing.T, pagePath string, root *html.Node, textBrowser bool) {
	t.Helper()
	appScripts := 0
	declaredScopedScripts := declaredJavaScriptFeatures(t)
	seenScopedScripts := make(map[string]bool)
	walkHTML(root, func(node *html.Node) {
		if node.Type != html.ElementNode || node.Data != "script" {
			return
		}
		source := attr(node, "src")
		if strings.Contains(source, "/static/js/app.js") {
			appScripts++
		}
		if strings.Contains(source, "/static/js/docs-swagger.js") || strings.Contains(source, "/static/js/docs-graphql.js") {
			return
		}
		if !strings.Contains(source, "/static/js/") || strings.Contains(source, "/static/js/app.js") {
			return
		}
		if textBrowser {
			t.Errorf("%s text-browser response loads scoped project JavaScript %q", pagePath, source)
		}
		if !hasAttr(node, "defer") {
			t.Errorf("%s scoped project JavaScript %q is missing defer", pagePath, source)
		}
		path := strings.SplitN(source, "?", 2)[0]
		projectPath := "src/server" + path
		if _, ok := declaredScopedScripts[projectPath]; !ok {
			t.Errorf("%s loads project JavaScript %q with no IDEA.md JavaScript feature row", pagePath, source)
		}
		if seenScopedScripts[path] {
			t.Errorf("%s loads scoped project JavaScript %q more than once", pagePath, source)
		}
		seenScopedScripts[path] = true
	})
	if appScripts != 1 {
		t.Errorf("%s loads app.js %d times, want exactly once", pagePath, appScripts)
	}
	if !textBrowser && strings.Contains(pagePath, "/docs/swagger") && !strings.Contains(renderedScriptSources(root), "/static/js/docs-swagger.js") {
		t.Errorf("%s omits its documentation startup script", pagePath)
	}
	if !textBrowser && strings.Contains(pagePath, "/docs/graphql") && !strings.Contains(renderedScriptSources(root), "/static/js/docs-graphql.js") {
		t.Errorf("%s omits its documentation startup script", pagePath)
	}
}

func declaredJavaScriptFeatures(t *testing.T) map[string]struct{} {
	t.Helper()
	content, err := os.ReadFile(filepath.Join("..", "..", "IDEA.md"))
	if err != nil {
		t.Fatalf("read IDEA.md JavaScript feature inventory: %v", err)
	}
	features := make(map[string]struct{})
	insideFeatures := false
	for _, line := range strings.Split(string(content), "\n") {
		if strings.HasPrefix(line, "### ") {
			if line == "### JavaScript features" {
				insideFeatures = true
				continue
			}
			if insideFeatures {
				break
			}
		}
		if !insideFeatures {
			continue
		}
		for _, cell := range strings.Split(line, "`") {
			if strings.HasPrefix(cell, "src/server/static/js/") && strings.HasSuffix(cell, ".js") {
				features[cell] = struct{}{}
			}
		}
	}
	return features
}

func renderedScriptSources(root *html.Node) string {
	var sources strings.Builder
	walkHTML(root, func(node *html.Node) {
		if node.Type == html.ElementNode && node.Data == "script" {
			sources.WriteString(attr(node, "src"))
			sources.WriteByte('\n')
		}
	})
	return sources.String()
}

func checkSkipLinks(t *testing.T, pagePath string, root *html.Node) {
	t.Helper()
	focusable := make([]*html.Node, 0)
	walkHTML(root, func(node *html.Node) {
		if node.Type != html.ElementNode || hasAttr(node, "hidden") || hasAttr(node, "disabled") {
			return
		}
		if (node.Data == "a" && attr(node, "href") != "") || node.Data == "button" || node.Data == "select" || node.Data == "textarea" || (node.Data == "input" && attr(node, "type") != "hidden") || (hasAttr(node, "tabindex") && attr(node, "tabindex") != "-1") {
			focusable = append(focusable, node)
		}
	})
	if len(focusable) < 2 || !hasClass(focusable[0], "skip-link") || !hasClass(focusable[1], "skip-link") || attr(focusable[0], "href") != "#main-content" || attr(focusable[1], "href") != "#navigation" {
		t.Errorf("%s does not put main and navigation skip links first", pagePath)
	}
}

func checkServerHeader(t *testing.T, pagePath string, root *html.Node) {
	t.Helper()
	headers := findNodes(root, func(node *html.Node) bool {
		return node.Type == html.ElementNode && node.Data == "header" && hasClass(node, "site-header")
	})
	if len(headers) != 1 {
		t.Errorf("%s has %d shared headers, want 1", pagePath, len(headers))
		return
	}
	children := elementChildren(headers[0])
	if len(children) != 4 || children[0].Data != "a" || !hasClass(children[0], "site-brand") || children[1].Data != "nav" || !hasClass(children[1], "nav-links") || children[2].Data != "label" || !hasClass(children[2], "nav-toggle") || children[3].Data != "div" || !hasClass(children[3], "site-header-actions") {
		t.Errorf("%s shared header elements are not in the required order", pagePath)
	}
	if len(children) > 0 && (attr(children[0], "href") != "/" || strings.TrimSpace(textContent(children[0])) == "") {
		t.Errorf("%s brand must be a named link to /", pagePath)
	}
	if len(children) > 3 {
		actions := make([]*html.Node, 0)
		for child := children[3].FirstChild; child != nil; child = child.NextSibling {
			if child.Type == html.ElementNode {
				actions = append(actions, child)
			}
		}
		if len(actions) == 0 || actions[0].Data != "a" || attr(actions[0], "href") != "/server/preferences" {
			t.Errorf("%s header actions must start with the preferences link", pagePath)
		} else if pagePath == "/server/preferences" {
			if len(actions) != 1 {
				t.Errorf("%s must omit its separate theme form", pagePath)
			}
		} else if len(actions) != 2 || actions[1].Data != "form" || attr(actions[1], "method") != "post" || !hasClass(actions[1], "theme-toggle-form") {
			t.Errorf("%s header actions must include the theme form", pagePath)
		}
	}
}

func checkNoInlineBehavior(t *testing.T, pagePath string, root *html.Node) {
	t.Helper()
	walkHTML(root, func(node *html.Node) {
		if node.Type != html.ElementNode {
			return
		}
		if node.Data == "style" {
			t.Errorf("%s contains a style element", pagePath)
		}
		if node.Data == "script" && isExecutableScriptType(attr(node, "type")) && textContent(node) != "" {
			t.Errorf("%s contains executable inline script content", pagePath)
		}
		for _, attribute := range node.Attr {
			if strings.EqualFold(attribute.Key, "style") || strings.HasPrefix(strings.ToLower(attribute.Key), "on") {
				t.Errorf("%s contains forbidden %s attribute", pagePath, attribute.Key)
			}
		}
	})
}

func isExecutableScriptType(scriptType string) bool {
	scriptType = strings.ToLower(strings.TrimSpace(scriptType))
	return scriptType == "" || scriptType == "module" || strings.Contains(scriptType, "javascript") || strings.Contains(scriptType, "ecmascript")
}

func checkImagesAndForms(t *testing.T, pagePath string, root *html.Node) {
	t.Helper()
	walkHTML(root, func(node *html.Node) {
		if node.Type != html.ElementNode {
			return
		}
		if node.Data == "img" && !hasAttr(node, "alt") {
			t.Errorf("%s has an image without alt text", pagePath)
		}
		if node.Data != "form" {
			return
		}
		method := strings.ToLower(attr(node, "method"))
		if method == "" {
			method = "get"
		}
		readOnlyGraphQLQuery := pagePath == "/server/docs/graphql" && method == "get" &&
			strings.HasSuffix(attr(node, "action"), "/api/v1/server/graphql") &&
			len(findDescendants(node, func(item *html.Node) bool {
				return item.Data == "textarea" && attr(item, "name") == "query"
			})) == 1
		if method != "post" && !readOnlyGraphQLQuery {
			for _, submit := range findDescendants(node, func(item *html.Node) bool {
				return (item.Data == "button" && (attr(item, "type") == "submit" || attr(item, "type") == "")) || (item.Data == "input" && (attr(item, "type") == "submit" || attr(item, "type") == "image"))
			}) {
				if !hasAttr(submit, "formaction") || strings.ToLower(attr(submit, "formmethod")) != "get" {
					t.Errorf("%s has a state-changing form without method=post", pagePath)
					break
				}
			}
		}
		if method == "post" {
			fields := findDescendants(node, func(item *html.Node) bool {
				return item.Data == "input" || item.Data == "select" || item.Data == "textarea"
			})
			if len(fields) == 0 || fields[0].Data != "input" || attr(fields[0], "type") != "hidden" || attr(fields[0], "name") != "csrf_token" {
				t.Errorf("%s has a POST form without csrf_token as its first field", pagePath)
			}
		}
		for _, control := range findDescendants(node, func(item *html.Node) bool {
			return item.Data == "input" && attr(item, "type") != "hidden" && attr(item, "type") != "submit" && attr(item, "type") != "button" && attr(item, "type") != "reset" || item.Data == "select" || item.Data == "textarea"
		}) {
			if !controlHasLabel(control, root) {
				t.Errorf("%s has an unlabeled %s control (%s)", pagePath, control.Data, attr(control, "name"))
			}
		}
	})
}

func checkTables(t *testing.T, pagePath string, root *html.Node) {
	t.Helper()
	for _, table := range findNodes(root, func(node *html.Node) bool { return node.Type == html.ElementNode && node.Data == "table" }) {
		if ancestorWithClass(table, "table-wrapper") == nil {
			t.Errorf("%s has a table outside .table-wrapper", pagePath)
		}
		if len(findDescendants(table, func(node *html.Node) bool { return node.Type == html.ElementNode && node.Data == "thead" })) == 0 {
			t.Errorf("%s has a table without thead", pagePath)
		}
		for _, heading := range findDescendants(table, func(node *html.Node) bool { return node.Type == html.ElementNode && node.Data == "th" }) {
			if attr(heading, "scope") != "col" {
				t.Errorf("%s has a table header without scope=col", pagePath)
			}
		}
	}
}

func checkInternalLinks(t *testing.T, s *Server, pagePath string, root *html.Node) {
	t.Helper()
	walkHTML(root, func(node *html.Node) {
		if node.Type != html.ElementNode || node.Data != "a" {
			return
		}
		href := attr(node, "href")
		parsed, err := url.Parse(href)
		if err != nil || parsed.IsAbs() || strings.HasPrefix(href, "//") || parsed.Path == "" {
			return
		}
		matched := false
		for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
			routeContext := chi.NewRouteContext()
			if s.router.Match(routeContext, method, parsed.Path) {
				matched = true
				break
			}
		}
		if !matched {
			t.Errorf("%s links to unresolved internal route %q", pagePath, href)
		}
	})
}

func controlHasLabel(control, root *html.Node) bool {
	if attr(control, "aria-label") != "" || attr(control, "aria-labelledby") != "" {
		return true
	}
	if id := attr(control, "id"); id != "" && len(findNodes(root, func(node *html.Node) bool {
		return node.Type == html.ElementNode && node.Data == "label" && attr(node, "for") == id
	})) > 0 {
		return true
	}
	for parent := control.Parent; parent != nil; parent = parent.Parent {
		if parent.Data == "label" {
			return true
		}
		if parent.Data == "form" {
			break
		}
	}
	return false
}

func ancestorWithClass(node *html.Node, class string) *html.Node {
	for parent := node.Parent; parent != nil; parent = parent.Parent {
		if hasClass(parent, class) {
			return parent
		}
	}
	return nil
}

func hasClass(node *html.Node, class string) bool {
	for _, value := range strings.Fields(attr(node, "class")) {
		if value == class {
			return true
		}
	}
	return false
}

func attr(node *html.Node, name string) string {
	for _, attribute := range node.Attr {
		if attribute.Key == name {
			return attribute.Val
		}
	}
	return ""
}

func hasAttr(node *html.Node, name string) bool {
	for _, attribute := range node.Attr {
		if attribute.Key == name {
			return true
		}
	}
	return false
}

func findNodes(root *html.Node, predicate func(*html.Node) bool) []*html.Node {
	result := make([]*html.Node, 0)
	walkHTML(root, func(node *html.Node) {
		if predicate(node) {
			result = append(result, node)
		}
	})
	return result
}

func findDescendants(root *html.Node, predicate func(*html.Node) bool) []*html.Node {
	result := make([]*html.Node, 0)
	for child := root.FirstChild; child != nil; child = child.NextSibling {
		walkHTML(child, func(node *html.Node) {
			if predicate(node) {
				result = append(result, node)
			}
		})
	}
	return result
}

func walkHTML(root *html.Node, visit func(*html.Node)) {
	visit(root)
	for child := root.FirstChild; child != nil; child = child.NextSibling {
		walkHTML(child, visit)
	}
}

func textContent(root *html.Node) string {
	var content strings.Builder
	walkHTML(root, func(node *html.Node) {
		if node.Type == html.TextNode {
			content.WriteString(node.Data)
		}
	})
	return strings.TrimSpace(content.String())
}
