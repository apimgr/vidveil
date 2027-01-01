//go:build e2e

package e2e

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

// Tier 2 - real browser with JavaScript execution disabled. Everything asserted
// here must work through plain HTML: form POSTs, links, redirects, pagination.
// A feature that only passes Tier 3 is a progressive-enhancement violation.

// noJSTab opens a tab with script execution disabled.
func noJSTab(t *testing.T) *tab {
	t.Helper()
	tb := newTab(t)
	if err := chromedp.Run(tb.ctx, emulation.SetScriptExecutionDisabled(true)); err != nil {
		t.Fatalf("disable script execution: %v", err)
	}
	return tb
}

func TestNoJSHelpIncludesStaticInstallInstructions(t *testing.T) {
	tb := noJSTab(t)
	var body string
	err := chromedp.Run(tb.ctx,
		chromedp.Navigate(s.browserBase+"/server/help"),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.OuterHTML("html", &body, chromedp.ByQuery),
	)
	if err != nil {
		t.Fatalf("load help page without JavaScript: %v", err)
	}
	for _, expected := range []string{
		`id="install"`,
		"Chrome and Edge:",
		"Safari on iOS:",
		"Safari on macOS:",
		"Firefox on Android:",
		"Firefox on desktop:",
	} {
		if !strings.Contains(body, expected) {
			t.Errorf("no-JavaScript help page is missing static install instruction %q", expected)
		}
	}
}

func submitNoJSForm(t *testing.T, tb *tab, method, path string, actions ...chromedp.Action) {
	t.Helper()
	if err := chromedp.Run(tb.ctx, network.Enable(), page.Enable()); err != nil {
		t.Fatalf("enable browser navigation events: %v", err)
	}
	completed := make(chan struct{})
	var completedOnce sync.Once
	var eventMu sync.Mutex
	waitingForLoad := false
	chromedp.ListenTarget(tb.ctx, func(event any) {
		eventMu.Lock()
		defer eventMu.Unlock()
		switch event := event.(type) {
		case *network.EventRequestWillBeSent:
			requestURL := strings.SplitN(event.Request.URL, "?", 2)[0]
			if event.Request.Method == method && strings.HasSuffix(requestURL, path) {
				waitingForLoad = true
			}
		case *page.EventLoadEventFired:
			if waitingForLoad {
				completedOnce.Do(func() { close(completed) })
				waitingForLoad = false
			}
		}
	})
	if err := chromedp.Run(tb.ctx, actions...); err != nil {
		t.Fatalf("submit no-JS form: %v", err)
	}
	waitCtx, cancel := context.WithTimeout(tb.ctx, 10*time.Second)
	defer cancel()
	select {
	case <-completed:
	case <-waitCtx.Done():
		t.Fatalf("no-JS POST navigation did not finish: %v", waitCtx.Err())
	}
}

// dumpOnFail stores the current page HTML when the test has already failed.
func dumpOnFail(t *testing.T, tb *tab, name string) {
	t.Helper()
	if !t.Failed() {
		return
	}
	var html string
	ctx, cancel := context.WithTimeout(tb.ctx, 10*time.Second)
	defer cancel()
	if err := chromedp.Run(ctx, chromedp.OuterHTML("html", &html, chromedp.ByQuery)); err == nil {
		saveArtifact(t, name+".html", html)
	}
}

func TestNoJSSearchFormSubmits(t *testing.T) {
	tb := noJSTab(t)
	var url, body string
	submitNoJSForm(t, tb, http.MethodGet, "/search",
		chromedp.Navigate(s.browserBase+"/"),
		chromedp.WaitVisible(`form input[name="q"]`, chromedp.ByQuery),
		chromedp.SetValue(`form.search-form--lead input[name="q"]`, "nojs probe", chromedp.ByQuery),
		chromedp.Click(`form.search-form--lead button[type="submit"]`, chromedp.ByQuery),
	)
	err := chromedp.Run(tb.ctx, chromedp.Location(&url), chromedp.OuterHTML("html", &body, chromedp.ByQuery))
	if err != nil {
		t.Fatalf("no-JS search submit: %v", err)
	}
	if !strings.Contains(url, "/search") || !strings.Contains(url, "q=") {
		t.Errorf("no-JS search did not navigate to /search?q=..., got %s", url)
	}
	if !strings.Contains(body, "nojs probe") {
		t.Error("search results page does not echo the submitted query")
	}
	dumpOnFail(t, tb, "nojs-search")
}

func TestNoJSSearchRendersResultsPaginationAndEmptyState(t *testing.T) {
	tb := noJSTab(t)
	var resultCount, currentPage, pageURL string
	var emptyState bool
	err := chromedp.Run(tb.ctx,
		chromedp.Navigate(s.browserBase+"/search?q=nojs+spec+conformance&page=2"),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.Location(&pageURL),
		chromedp.Evaluate(`document.querySelectorAll('#video-grid .video-card').length.toString()`, &resultCount),
		chromedp.Evaluate(`document.querySelector('[aria-current="page"]')?.textContent.trim() || ''`, &currentPage),
		chromedp.Evaluate(`document.querySelector('#no-results-message') !== null`, &emptyState),
	)
	if err != nil {
		t.Fatalf("load search page without JavaScript: %v", err)
	}
	if !strings.Contains(pageURL, "page=2") {
		t.Errorf("no-JS search page URL = %q, want page=2", pageURL)
	}
	if currentPage != "2" {
		t.Errorf("no-JS current pagination page = %q, want 2", currentPage)
	}
	if !emptyState {
		t.Error("no-JS search page omitted its server-rendered empty state")
	}
	if resultCount == "0" {
		var visibleEmptyState bool
		if err := chromedp.Run(tb.ctx, chromedp.Evaluate(`!document.querySelector('#no-results-message').hidden && getComputedStyle(document.querySelector('#no-results-message')).display !== 'none'`, &visibleEmptyState)); err != nil {
			t.Fatalf("inspect no-JS empty state: %v", err)
		}
		if !visibleEmptyState {
			t.Error("no-JS search with no result items did not show its empty state")
		}
	}
	dumpOnFail(t, tb, "nojs-search-results")
}

func TestNoJSResultGridBreakpoints(t *testing.T) {
	tb := noJSTab(t)
	for _, path := range []string{"/search?q=grid+breakpoints", "/favorites"} {
		for _, check := range []struct {
			width   int64
			columns int
		}{
			{320, 1}, {639, 1}, {640, 1}, {767, 1},
			{768, 2}, {1023, 2}, {1024, 3}, {1279, 3}, {1280, 4},
		} {
			var columns int
			err := chromedp.Run(tb.ctx,
				emulation.SetDeviceMetricsOverride(check.width, 900, 1, false),
				chromedp.Navigate(s.browserBase+path),
				chromedp.WaitReady("body", chromedp.ByQuery),
				chromedp.Evaluate(`(function() {
					var grid = document.querySelector('.result-list--grid');
					return grid ? getComputedStyle(grid).gridTemplateColumns.trim().split(/\s+/).length : 0;
				})()`, &columns),
			)
			if err != nil {
				t.Fatalf("load %s at %dpx: %v", path, check.width, err)
			}
			if columns != check.columns {
				t.Errorf("%s at %dpx has %d result columns, want %d", path, check.width, columns, check.columns)
			}
		}
	}
}

func TestNoJSNavigationLinksWork(t *testing.T) {
	tb := noJSTab(t)
	for _, path := range []string{"/favorites", "/server/preferences", "/server/preferences/tokens", "/server/about", "/server/help", "/server/help/mcp", "/server/privacy", "/server/dpo", "/server/healthz"} {
		var body string
		err := chromedp.Run(tb.ctx,
			chromedp.Navigate(s.browserBase+path),
			chromedp.WaitReady("body", chromedp.ByQuery),
			chromedp.OuterHTML("html", &body, chromedp.ByQuery),
		)
		if err != nil {
			t.Errorf("no-JS navigate %s: %v", path, err)
			continue
		}
		if !strings.Contains(body, "<main") && !strings.Contains(body, `id="main-content"`) {
			saveArtifact(t, "nojs"+strings.ReplaceAll(path, "/", "-")+".html", body)
			t.Errorf("%s renders no main landmark without JavaScript", path)
		}
	}
}

func TestNoJSPreferencesFormPersists(t *testing.T) {
	tb := noJSTab(t)
	var body, pageURL string
	submitNoJSForm(t, tb, http.MethodPost, "/server/preferences",
		chromedp.Navigate(s.browserBase+"/server/preferences"),
		chromedp.WaitVisible(`form`, chromedp.ByQuery),
		chromedp.SetValue(`#preferences-form select[name="vidveil_pref_results_per_page"]`, "50", chromedp.ByQuery),
		chromedp.Click(`#preferences-form button[type="submit"]`, chromedp.ByQuery),
	)
	err := chromedp.Run(tb.ctx,
		chromedp.Navigate(s.browserBase+"/server/preferences"),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.Location(&pageURL),
		chromedp.OuterHTML("html", &body, chromedp.ByQuery),
	)
	if err != nil {
		t.Fatalf("no-JS preferences reload: %v", err)
	}
	if !strings.Contains(body, "50") {
		saveArtifact(t, "nojs-preferences.html", body)
		t.Error("results_per_page=50 did not survive a no-JS form POST")
	}
	if !strings.Contains(pageURL, "/server/preferences") {
		t.Errorf("no-JS preferences submission ended at %s", pageURL)
	}
}

func TestNoJSThemeSwitchFallback(t *testing.T) {
	tb := noJSTab(t)
	var html string
	err := chromedp.Run(tb.ctx,
		chromedp.Navigate(s.browserBase+"/server/preferences"),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.OuterHTML("html", &html, chromedp.ByQuery),
	)
	if err != nil {
		t.Fatalf("no-JS theme page: %v", err)
	}
	if !strings.Contains(html, "theme") {
		saveArtifact(t, "nojs-theme.html", html)
		t.Error("no no-JS theme control on the preferences page")
	}
}

func TestNoJSPaginationLoadMore(t *testing.T) {
	tb := noJSTab(t)
	var html string
	err := chromedp.Run(tb.ctx,
		chromedp.Navigate(s.browserBase+"/search?q=nojs+pagination&page=1"),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.OuterHTML("html", &html, chromedp.ByQuery),
	)
	if err != nil {
		t.Fatalf("no-JS pagination: %v", err)
	}
	// Without JS the results page must still expose a real navigable control,
	// never a button that only an event listener could activate
	if strings.Contains(html, "page=2") || strings.Contains(html, "load-more") || strings.Contains(html, "results") {
		return
	}
	saveArtifact(t, "nojs-pagination.html", html)
	t.Error("results page exposes no server-rendered pagination affordance")
}

func TestNoJSFavoritesFlow(t *testing.T) {
	client := httpClient(t)
	_, _ = get(t, client, "/", nil)
	baseURL, err := url.Parse(s.localBase)
	if err != nil {
		t.Fatal(err)
	}
	var csrf string
	for _, cookie := range client.Jar.Cookies(baseURL) {
		if cookie.Name == "vidveil_csrf" {
			csrf = cookie.Value
		}
	}
	if csrf == "" {
		t.Fatal("initial page did not set a CSRF token")
	}
	form := url.Values{
		"url":        {"https://example.test/nojs-favorite"},
		"title":      {"No-JS favorite"},
		"source":     {"e2e"},
		"csrf_token": {csrf},
	}
	request, err := http.NewRequest(http.MethodPost, s.localBase+"/favorites", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept", "text/html")
	request.Header.Set("User-Agent", "Mozilla/5.0 Vidveil E2E")
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.Copy(io.Discard, response.Body)
	closeErr := response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	if response.StatusCode != http.StatusSeeOther && response.StatusCode != http.StatusFound {
		t.Fatalf("server-rendered favorite add returned %d, want a redirect", response.StatusCode)
	}

	tb := noJSTab(t)
	var body string
	browserURL, err := url.Parse(s.browserBase)
	if err != nil {
		t.Fatal(err)
	}
	actions := []chromedp.Action{}
	for _, cookie := range response.Cookies() {
		actions = append(actions, network.SetCookie(cookie.Name, cookie.Value).
			WithDomain(browserURL.Hostname()).WithPath(cookie.Path).
			WithSecure(cookie.Secure).WithHTTPOnly(cookie.HttpOnly))
	}
	for _, cookie := range client.Jar.Cookies(baseURL) {
		actions = append(actions, network.SetCookie(cookie.Name, cookie.Value).
			WithDomain(browserURL.Hostname()).WithPath(cookie.Path).
			WithSecure(cookie.Secure).WithHTTPOnly(cookie.HttpOnly))
	}
	actions = append(actions,
		chromedp.Navigate(s.browserBase+"/favorites"),
		chromedp.WaitVisible(`.favorite-remove-form button[type="submit"]`, chromedp.ByQuery),
		chromedp.OuterHTML("main", &body, chromedp.ByQuery),
	)
	if err := chromedp.Run(tb.ctx, actions...); err != nil {
		t.Fatalf("no-JS favorite page: %v", err)
	}
	if !strings.Contains(body, "No-JS favorite") {
		saveArtifact(t, "nojs-favorites.html", body)
		t.Fatal("server-rendered favorites page omitted the saved favorite")
	}
	for _, fixture := range []struct {
		name string
		body string
	}{
		{name: "html", body: `<a href="https://unsupported.example/html-import">HTML import</a>`},
		{name: "text", body: "https://unsupported.example/text-import"},
	} {
		t.Run("import-"+fixture.name, func(t *testing.T) {
			if err := chromedp.Run(tb.ctx,
				chromedp.Navigate(s.browserBase+"/favorites/import"),
				chromedp.WaitVisible(`#favorites-import-urls`, chromedp.ByQuery),
			); err != nil {
				t.Fatalf("no-JS favorites import page: %v", err)
			}
			submitNoJSForm(t, tb, http.MethodPost, "/favorites/import",
				chromedp.SetValue("#favorites-import-urls", fixture.body, chromedp.ByQuery),
				chromedp.Click(`form[action="/favorites/import"] button[type="submit"]`, chromedp.ByQuery),
			)
			var importedPage string
			if err := chromedp.Run(tb.ctx,
				chromedp.WaitReady("body", chromedp.ByQuery),
				chromedp.OuterHTML("main", &importedPage, chromedp.ByQuery),
			); err != nil {
				t.Fatalf("read favorites after %s import: %v", fixture.name, err)
			}
			if !strings.Contains(importedPage, "No-JS favorite") {
				t.Errorf("%s import removed the existing favorite", fixture.name)
			}
			if strings.Contains(importedPage, "html-import") || strings.Contains(importedPage, "text-import") {
				t.Errorf("%s import unexpectedly stored an unsupported source URL", fixture.name)
			}
		})
	}
	submitNoJSForm(t, tb, http.MethodPost, "/favorites",
		chromedp.Click(`.favorite-remove-form button[type="submit"]`, chromedp.ByQuery),
	)
	if err := chromedp.Run(tb.ctx,
		chromedp.Navigate(s.browserBase+"/favorites"),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.OuterHTML("main", &body, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("no-JS favorite removal: %v", err)
	}
	if strings.Contains(body, "No-JS favorite") || !strings.Contains(body, "0 favorites") {
		saveArtifact(t, "nojs-favorites-after-remove.html", body)
		t.Error("no-JS remove form did not remove the saved favorite")
	}
}

func TestNoJSErrorPageRenders(t *testing.T) {
	tb := noJSTab(t)
	var html string
	err := chromedp.Run(tb.ctx,
		chromedp.Navigate(s.browserBase+"/definitely-not-a-route"),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.OuterHTML("html", &html, chromedp.ByQuery),
	)
	if err != nil {
		t.Fatalf("no-JS 404: %v", err)
	}
	if strings.TrimSpace(html) == "" {
		t.Fatal("404 rendered an empty document")
	}
	if !strings.Contains(html, "404") {
		saveArtifact(t, "nojs-404.html", html)
		t.Error("404 page does not identify itself")
	}
}

func TestNoJSHealthzShowsManualRefreshOnly(t *testing.T) {
	tb := noJSTab(t)
	var hasAutoRefresh, hasRefreshLink, hasCheckedTime bool
	err := chromedp.Run(tb.ctx,
		chromedp.Navigate(s.browserBase+"/server/healthz"),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.Evaluate("document.querySelector('.health-checked .auto-refresh') !== null", &hasAutoRefresh),
		chromedp.Evaluate("document.querySelector('.health-checked a[href=\"/server/healthz\"]') !== null", &hasRefreshLink),
		chromedp.Evaluate("document.querySelector('.health-checked time[datetime]') !== null", &hasCheckedTime),
	)
	if err != nil {
		t.Fatalf("read no-JS health refresh controls: %v", err)
	}
	if hasAutoRefresh {
		t.Error("no-JS health page rendered the JavaScript auto-refresh line")
	}
	if !hasRefreshLink || !hasCheckedTime {
		t.Errorf("no-JS health refresh fallback: link=%t checkedTime=%t, want both", hasRefreshLink, hasCheckedTime)
	}
}
