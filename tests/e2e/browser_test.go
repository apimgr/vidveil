//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

// Tier 3 - full browser with JavaScript enabled. Enhanced flows, zero console
// errors, and no horizontal scrolling at mobile width (AI.md PART 28).

func assertNoConsoleErrors(t *testing.T, tb *tab, page string) {
	t.Helper()
	for _, msg := range tb.consoleErrors() {
		t.Errorf("%s produced a console error: %s", page, msg)
	}
}

func TestBrowserHomePageIsClean(t *testing.T) {
	tb := newTab(t)
	var title, heading, brand string
	var searchAutocompleteScripts, recentSearchScripts, searchPageScripts string
	err := chromedp.Run(tb.ctx,
		chromedp.Navigate(s.browserBase+"/"),
		chromedp.WaitVisible(`form input[name="q"]`, chromedp.ByQuery),
		chromedp.Title(&title),
		chromedp.Text(".page-title", &heading, chromedp.ByQuery),
		chromedp.Text(".site-brand", &brand, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelectorAll('script[src^="/static/js/components/search-autocomplete.js"]').length.toString()`, &searchAutocompleteScripts),
		chromedp.Evaluate(`document.querySelectorAll('script[src^="/static/js/components/recent-searches.js"]').length.toString()`, &recentSearchScripts),
		chromedp.Evaluate(`document.querySelectorAll('script[src^="/static/js/pages/search.js"]').length.toString()`, &searchPageScripts),
		chromedp.Sleep(500*time.Millisecond),
	)
	if err != nil {
		t.Fatalf("navigate home: %v", err)
	}
	if strings.TrimSpace(title) == "" {
		t.Error("home page has an empty <title>")
	}
	if heading == "" || strings.EqualFold(strings.TrimSpace(heading), strings.TrimSpace(brand)) {
		t.Errorf("home page heading %q must name the page and differ from brand %q", heading, brand)
	}
	if searchAutocompleteScripts != "1" || recentSearchScripts != "1" || searchPageScripts != "0" {
		t.Errorf("homepage scoped scripts = autocomplete:%s recent:%s search-page:%s, want 1, 1, 0", searchAutocompleteScripts, recentSearchScripts, searchPageScripts)
	}
	assertNoConsoleErrors(t, tb, "/")
}

func rewriteWorkerCleanupResponse(response *http.Response, oldWorker, requireWorker *atomic.Bool) error {
	if strings.HasPrefix(response.Header.Get("Content-Type"), "text/html") && requireWorker.Load() {
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil {
			return err
		}
		text := string(body)
		const marker = "<head>"
		index := strings.Index(text, marker)
		if index < 0 {
			return fmt.Errorf("HTML response has no head element")
		}
		text = text[:index+len(marker)] + `<meta name="service-worker" content="required">` + text[index+len(marker):]
		response.Body = io.NopCloser(strings.NewReader(text))
		response.ContentLength = int64(len(text))
		response.Header.Del("Content-Length")
		return nil
	}
	if response.Request.URL.Path != "/sw.js" || !oldWorker.Load() {
		return nil
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		return err
	}
	text := string(body)
	start := strings.Index(text, "const ASSET_STAMP = '")
	if start < 0 {
		return fmt.Errorf("service worker response has no asset stamp")
	}
	start += len("const ASSET_STAMP = '")
	end := strings.IndexByte(text[start:], '\'')
	if end < 0 {
		return fmt.Errorf("service worker response has an unterminated asset stamp")
	}
	text = text[:start] + "previous-build" + text[start+end:]
	response.Body = io.NopCloser(strings.NewReader(text))
	response.ContentLength = int64(len(text))
	response.Header.Del("Content-Length")
	response.Header.Set("ETag", `"previous-build"`)
	return nil
}

func newWorkerCleanupProxy(t *testing.T, oldWorker, requireWorker *atomic.Bool) (*httptest.Server, string) {
	t.Helper()
	target, err := url.Parse(s.localBase)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.ModifyResponse = func(response *http.Response) error {
		return rewriteWorkerCleanupResponse(response, oldWorker, requireWorker)
	}
	proxyListener, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	browserProxy := httptest.NewUnstartedServer(proxy)
	browserProxy.Listener = proxyListener
	browserProxy.StartTLS()
	t.Cleanup(browserProxy.Close)
	browserURL, err := url.Parse(browserProxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	browserBaseURL, err := url.Parse(s.browserBase)
	if err != nil {
		t.Fatal(err)
	}
	browserHost, _, err := net.SplitHostPort(browserBaseURL.Host)
	if err != nil {
		t.Fatal(err)
	}
	_, proxyPort, err := net.SplitHostPort(browserURL.Host)
	if err != nil {
		t.Fatal(err)
	}
	browserURL.Host = net.JoinHostPort(browserHost, proxyPort)
	return browserProxy, browserURL.String()
}

func TestBrowserOrdinaryTabRemovesLeftoverServiceWorker(t *testing.T) {
	oldWorker := &atomic.Bool{}
	oldWorker.Store(true)
	requireWorker := &atomic.Bool{}
	requireWorker.Store(true)
	_, browserURL := newWorkerCleanupProxy(t, oldWorker, requireWorker)
	tb := newTab(t)
	var cleanupResult struct {
		Registrations int      `json:"registrations"`
		Caches        []string `json:"caches"`
	}
	err := chromedp.Run(tb.ctx,
		chromedp.Navigate(browserURL+"/server/about"),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.Evaluate(`navigator.serviceWorker.ready.then(() => {
			if (navigator.serviceWorker.controller) return true;
			return new Promise(resolve => navigator.serviceWorker.addEventListener('controllerchange', () => resolve(true), {once: true}));
		})`, nil, func(params *runtime.EvaluateParams) *runtime.EvaluateParams {
			return params.WithAwaitPromise(true)
		}),
		chromedp.Evaluate(`caches.open('vidveil-cache-previous-build').then(() => true)`, nil, func(params *runtime.EvaluateParams) *runtime.EvaluateParams {
			return params.WithAwaitPromise(true)
		}),
	)
	if err != nil {
		t.Fatalf("install previous-build worker: %v", err)
	}
	oldWorker.Store(false)
	requireWorker.Store(false)
	err = chromedp.Run(tb.ctx,
		chromedp.Reload(),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.Sleep(time.Second),
		chromedp.Evaluate(`(async () => ({
			registrations: (await navigator.serviceWorker.getRegistrations()).length,
			caches: await caches.keys()
		}))()`, &cleanupResult, func(params *runtime.EvaluateParams) *runtime.EvaluateParams {
			return params.WithAwaitPromise(true)
		}),
	)
	if err != nil {
		t.Fatalf("verify ordinary-tab service-worker cleanup: %v", err)
	}
	if cleanupResult.Registrations != 0 {
		t.Errorf("ordinary tab retained %d service-worker registrations, want none", cleanupResult.Registrations)
	}
	for _, name := range cleanupResult.Caches {
		if strings.HasPrefix(name, "vidveil-") {
			t.Errorf("ordinary tab retained VidVeil cache %q", name)
		}
	}
}

func TestBrowserReplacesPreviousBuildServiceWorker(t *testing.T) {
	oldWorker := atomic.Bool{}
	oldWorker.Store(true)
	target, err := url.Parse(s.localBase)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.ModifyResponse = func(response *http.Response) error {
		if strings.HasPrefix(response.Header.Get("Content-Type"), "text/html") {
			body, err := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if err != nil {
				return err
			}
			text := string(body)
			const marker = "<head>"
			index := strings.Index(text, marker)
			if index < 0 {
				return fmt.Errorf("HTML response has no head element")
			}
			text = text[:index+len(marker)] + `<meta name="service-worker" content="required">` + text[index+len(marker):]
			response.Body = io.NopCloser(strings.NewReader(text))
			response.ContentLength = int64(len(text))
			response.Header.Del("Content-Length")
			return nil
		}
		if response.Request.URL.Path != "/sw.js" || !oldWorker.Load() {
			return nil
		}
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil {
			return err
		}
		text := string(body)
		start := strings.Index(text, "const ASSET_STAMP = '")
		if start < 0 {
			return fmt.Errorf("service worker response has no asset stamp")
		}
		start += len("const ASSET_STAMP = '")
		end := strings.IndexByte(text[start:], '\'')
		if end < 0 {
			return fmt.Errorf("service worker response has an unterminated asset stamp")
		}
		text = text[:start] + "previous-build" + text[start+end:]
		response.Body = io.NopCloser(strings.NewReader(text))
		response.ContentLength = int64(len(text))
		response.Header.Del("Content-Length")
		response.Header.Set("ETag", `"previous-build"`)
		return nil
	}
	proxyListener, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	browserProxy := httptest.NewUnstartedServer(proxy)
	browserProxy.Listener = proxyListener
	browserProxy.StartTLS()
	defer browserProxy.Close()
	browserURL, err := url.Parse(browserProxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	browserBaseURL, err := url.Parse(s.browserBase)
	if err != nil {
		t.Fatal(err)
	}
	browserHost, _, err := net.SplitHostPort(browserBaseURL.Host)
	if err != nil {
		t.Fatal(err)
	}
	_, proxyPort, err := net.SplitHostPort(browserURL.Host)
	if err != nil {
		t.Fatal(err)
	}
	browserURL.Host = net.JoinHostPort(browserHost, proxyPort)

	tb := newTab(t)
	if err := chromedp.Run(tb.ctx, network.SetCookie("age_verified", "1").WithDomain(browserHost).WithPath("/")); err != nil {
		t.Fatal(err)
	}
	err = chromedp.Run(tb.ctx,
		chromedp.Navigate(browserURL.String()+"/server/about"),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.Evaluate(`navigator.serviceWorker.ready.then(() => {
			if (navigator.serviceWorker.controller) return true;
			return new Promise(resolve => navigator.serviceWorker.addEventListener('controllerchange', () => resolve(true), {once: true}));
		})`, nil, func(params *runtime.EvaluateParams) *runtime.EvaluateParams {
			return params.WithAwaitPromise(true)
		}),
		chromedp.Reload(),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.Evaluate(`new Promise(resolve => {
			if (navigator.serviceWorker.controller) return resolve(true);
			navigator.serviceWorker.addEventListener('controllerchange', () => resolve(true), {once: true});
		})`, nil, func(params *runtime.EvaluateParams) *runtime.EvaluateParams {
			return params.WithAwaitPromise(true)
		}),
	)
	if err != nil {
		t.Fatalf("install previous-build worker and cache a public page: %v", err)
	}
	oldWorker.Store(false)
	err = chromedp.Run(tb.ctx,
		chromedp.Evaluate(`(async () => {
			const registration = await navigator.serviceWorker.ready;
			let resolveWaiting;
			let rejectWaiting;
			const waitingPromise = new Promise((resolve, reject) => {
				resolveWaiting = resolve;
				rejectWaiting = reject;
			});
			const timeout = setTimeout(() => rejectWaiting(new Error('updated service worker did not finish installing')), 15000);
			const checkWaiting = () => {
				if (registration.waiting) {
					clearTimeout(timeout);
					resolveWaiting(registration.waiting);
					return;
				}
				if (registration.installing) registration.installing.addEventListener('statechange', checkWaiting, {once: true});
			};
			registration.addEventListener('updatefound', checkWaiting, {once: true});
			checkWaiting();
			await registration.update();
			const worker = await waitingPromise;
			const controlled = new Promise(resolve => navigator.serviceWorker.addEventListener('controllerchange', () => resolve(true), {once: true}));
			worker.postMessage({type: 'SKIP_WAITING'});
			return controlled;
		})()`, nil, func(params *runtime.EvaluateParams) *runtime.EvaluateParams {
			return params.WithAwaitPromise(true)
		}),
		chromedp.WaitVisible(".page-title", chromedp.ByQuery),
		chromedp.Sleep(time.Second),
	)
	if err != nil {
		t.Fatalf("activate current service worker after previous build: %v", err)
	}
	var state struct {
		Stamp         string   `json:"stamp"`
		ScriptStamp   string   `json:"scriptStamp"`
		Caches        []string `json:"caches"`
		Registrations int      `json:"registrations"`
		WorkerStatus  int      `json:"workerStatus"`
		RequiredMeta  bool     `json:"requiredMeta"`
		Controlled    bool     `json:"controlled"`
	}
	if err := chromedp.Run(tb.ctx, chromedp.Evaluate(`(async () => {
		const response = await fetch('/sw.js', {cache: 'no-store'});
		const worker = await response.text();
		const stamp = (worker.match(/const ASSET_STAMP = '([^']+)'/) || [])[1] || '';
		const script = document.querySelector('script[src*="/static/js/app.js"]');
		return {
			stamp,
			scriptStamp: script ? new URL(script.src).searchParams.get('v') : '',
			caches: await caches.keys(),
			registrations: (await navigator.serviceWorker.getRegistrations()).length,
			workerStatus: response.status,
			requiredMeta: document.querySelector('meta[name="service-worker"][content="required"]') !== null,
			controlled: navigator.serviceWorker.controller !== null
		};
	})()`, &state, func(params *runtime.EvaluateParams) *runtime.EvaluateParams {
		return params.WithAwaitPromise(true)
	})); err != nil {
		t.Fatal(err)
	}
	if state.WorkerStatus != http.StatusOK {
		t.Errorf("current worker returned HTTP %d, want %d", state.WorkerStatus, http.StatusOK)
	}
	if !state.RequiredMeta || !state.Controlled {
		t.Errorf("worker-required page is not controlled after activation: required=%t controlled=%t", state.RequiredMeta, state.Controlled)
	}
	if state.Stamp == "" || state.Stamp == "previous-build" || state.ScriptStamp != state.Stamp {
		t.Errorf("current page and worker stamps differ or remain stale: state=%+v", state)
	}
	if state.Registrations != 1 {
		t.Errorf("installed app has %d service-worker registrations, want 1", state.Registrations)
	}
	for _, cache := range state.Caches {
		if strings.Contains(cache, "previous-build") {
			t.Errorf("previous-build cache remains after activation: %q", cache)
		}
	}
	assertNoConsoleErrors(t, tb, "previous-build worker replacement")
}

func TestBrowserInstalledPWARecoversAfterNetworkReturns(t *testing.T) {
	tb := newTab(t)
	err := chromedp.Run(tb.ctx,
		chromedp.ActionFunc(func(ctx context.Context) error {
			_, err := page.AddScriptToEvaluateOnNewDocument(`Object.defineProperty(navigator, 'standalone', {get: () => true})`).Do(ctx)
			return err
		}),
		chromedp.Navigate(s.browserBase+"/server/about"),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.Evaluate(`navigator.serviceWorker.ready.then(() => {
			if (navigator.serviceWorker.controller) return true;
			return new Promise(resolve => navigator.serviceWorker.addEventListener('controllerchange', () => resolve(true), {once: true}));
		})`, nil, func(params *runtime.EvaluateParams) *runtime.EvaluateParams {
			return params.WithAwaitPromise(true)
		}),
		chromedp.ActionFunc(func(ctx context.Context) error {
			_, err := network.EmulateNetworkConditionsByRule([]*network.Conditions{{
				DownloadThroughput: -1,
				UploadThroughput:   -1,
			}}).WithEmulateOfflineServiceWorker(true).Do(ctx)
			if err != nil {
				return err
			}
			return network.OverrideNetworkState(true, 0, -1, -1).Do(ctx)
		}),
		chromedp.Navigate(s.browserBase+"/search?q=offline-recovery-check"),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.Sleep(10*time.Second),
		chromedp.ActionFunc(func(ctx context.Context) error {
			_, err := network.EmulateNetworkConditionsByRule([]*network.Conditions{{
				DownloadThroughput: -1,
				UploadThroughput:   -1,
			}}).WithEmulateOfflineServiceWorker(false).Do(ctx)
			if err != nil {
				return err
			}
			return network.OverrideNetworkState(false, 0, -1, -1).Do(ctx)
		}),
		chromedp.WaitVisible(`form input[name="q"]`, chromedp.ByQuery),
	)
	if err != nil {
		t.Fatalf("verify installed-app recovery after connectivity returns: %v", err)
	}
}

func TestBrowserPermissionsPolicyHasNoUnsupportedFeatures(t *testing.T) {
	tb := newTab(t)
	err := chromedp.Run(tb.ctx,
		chromedp.Navigate(s.browserBase+"/server/about"),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.Sleep(500*time.Millisecond),
	)
	if err != nil {
		t.Fatalf("navigate to server page: %v", err)
	}
	for _, message := range tb.consoleErrors() {
		if strings.Contains(message, "Unrecognized feature") {
			t.Errorf("server page emitted an unsupported Permissions-Policy feature: %s", message)
		}
	}
}

func TestBrowserHelpInstallPromptLifecycle(t *testing.T) {
	tb := newTab(t)
	var state struct {
		Present              bool `json:"present"`
		InitiallyHidden      bool `json:"initiallyHidden"`
		InitiallyDisplayNone bool `json:"initiallyDisplayNone"`
		PreventedDefault     bool `json:"preventedDefault"`
		Revealed             bool `json:"revealed"`
		PromptCalled         bool `json:"promptCalled"`
		HiddenAfterClick     bool `json:"hiddenAfterClick"`
		HiddenInstalled      bool `json:"hiddenInstalled"`
	}
	err := chromedp.Run(tb.ctx,
		chromedp.Navigate(s.browserBase+"/server/help"),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.Evaluate(`(() => {
			const button = document.querySelector('[data-install-action]');
			const result = {
				present: !!button,
				initiallyHidden: !!button && button.hidden,
				initiallyDisplayNone: !!button && getComputedStyle(button).display === 'none',
				preventedDefault: false,
				revealed: false,
				promptCalled: false,
				hiddenAfterClick: false,
				hiddenInstalled: false
			};
			if (!button) return result;
			const event = new Event('beforeinstallprompt', {cancelable: true});
			event.prompt = () => { window.__installPromptCalled = true; };
			window.dispatchEvent(event);
			result.preventedDefault = event.defaultPrevented;
			result.revealed = !button.hidden;
			button.click();
			result.promptCalled = window.__installPromptCalled === true;
			result.hiddenAfterClick = button.hidden;
			window.dispatchEvent(new Event('appinstalled'));
			result.hiddenInstalled = button.hidden;
			return result;
		})()`, &state),
	)
	if err != nil {
		t.Fatalf("exercise help install prompt: %v", err)
	}
	if !state.Present || !state.InitiallyHidden || !state.InitiallyDisplayNone || !state.PreventedDefault || !state.Revealed || !state.PromptCalled || !state.HiddenAfterClick || !state.HiddenInstalled {
		t.Errorf("install prompt lifecycle = %+v, want hidden → revealed → prompted → hidden", state)
	}
}

func TestBrowserHomepageHeroAlignment(t *testing.T) {
	tb := newTab(t)
	widths := []int{320, 360, 640, 768, 1024, 1280, 1920}
	for _, width := range widths {
		var centers struct {
			Title  float64 `json:"title"`
			Lead   float64 `json:"lead"`
			Action float64 `json:"action"`
		}
		err := chromedp.Run(tb.ctx,
			chromedp.EmulateViewport(int64(width), 812),
			chromedp.Navigate(s.browserBase+"/"),
			chromedp.WaitVisible(`form.search-form--lead`, chromedp.ByQuery),
			chromedp.Evaluate(`(() => {
				const center = selector => {
					const rect = document.querySelector(selector).getBoundingClientRect();
					return rect.left + rect.width / 2;
				};
				return {
					title: center('.page-header--hero .page-title'),
					lead: center('.page-header--hero .page-lead'),
					action: center('.page-header--hero .search-form--lead')
				};
			})()`, &centers),
		)
		if err != nil {
			t.Fatalf("measure homepage hero at %dpx: %v", width, err)
		}
		for name, center := range map[string]float64{
			"lead": centers.Lead, "main action": centers.Action,
		} {
			if difference := center - centers.Title; difference < -1 || difference > 1 {
				t.Errorf("homepage hero %s center differs from title by %.2fpx at %dpx", name, difference, width)
			}
		}
	}
}

func TestBrowserCardMenuSupportsContextAndLongPress(t *testing.T) {
	tb := newTab(t)
	var menuState struct {
		Open             bool    `json:"open"`
		DefaultPrevented bool    `json:"defaultPrevented"`
		Focused          bool    `json:"focused"`
		Left             float64 `json:"left"`
		Right            float64 `json:"right"`
		Viewport         float64 `json:"viewport"`
	}
	err := chromedp.Run(tb.ctx,
		chromedp.EmulateViewport(320, 720),
		chromedp.Navigate(s.browserBase+"/search?q=card+menu"),
		chromedp.WaitVisible(`#video-grid`, chromedp.ByQuery),
		chromedp.Evaluate(`(() => {
			const card = document.createElement('article');
			card.className = 'video-card';
			card.innerHTML = '<a class="card-link" href="#"><div class="thumb-container"></div></a><details class="card-menu-container"><summary class="card-menu-trigger" aria-label="Video options">⋮</summary><div class="card-menu"><button class="card-menu-item">Open in new tab</button></div></details>';
			document.getElementById('main-content').prepend(card);
			const thumb = card.querySelector('.thumb-container');
			const event = new MouseEvent('contextmenu', { bubbles: true, cancelable: true, button: 2 });
			thumb.dispatchEvent(event);
			const details = card.querySelector('.card-menu-container');
			const menu = card.querySelector('.card-menu').getBoundingClientRect();
			return {
				open: details.open,
				defaultPrevented: event.defaultPrevented,
				focused: document.activeElement === details.querySelector('summary'),
				left: menu.left,
				right: menu.right,
				viewport: window.innerWidth
			};
		})()`, &menuState),
	)
	if err != nil {
		t.Fatalf("open card context menu: %v", err)
	}
	if !menuState.Open || !menuState.DefaultPrevented || !menuState.Focused {
		t.Fatalf("context menu state = %+v, want open, handled, and focused", menuState)
	}
	if menuState.Left < 0 || menuState.Right > menuState.Viewport {
		t.Errorf("card menu bounds [%v, %v] escape %vpx viewport", menuState.Left, menuState.Right, menuState.Viewport)
	}
	var metadataGap float64
	err = chromedp.Run(tb.ctx,
		chromedp.Evaluate(`(() => {
			const card = document.querySelector('.video-card');
			card.insertAdjacentHTML('beforeend', '<div class="video-info"><h3 class="video-title">Example title</h3><div class="video-meta"><span class="video-source">TNAFlix</span><span class="views">22K views</span></div></div>');
			return parseFloat(getComputedStyle(card.querySelector('.video-meta')).rowGap || getComputedStyle(card.querySelector('.video-meta')).gap) || 0;
		})()`, &metadataGap),
	)
	if err != nil {
		t.Fatalf("read card metadata spacing: %v", err)
	}
	if metadataGap <= 0 {
		t.Errorf("card engine and views metadata gap = %v, want a positive gap", metadataGap)
	}

	var closed bool
	err = chromedp.Run(tb.ctx,
		chromedp.Evaluate(`(() => {
			document.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true}));
			return !document.querySelector('.card-menu-container').open;
		})()`, &closed),
	)
	if err != nil || !closed {
		t.Fatalf("Escape did not close the card menu: closed=%v err=%v", closed, err)
	}

	var longPressOpened bool
	err = chromedp.Run(tb.ctx,
		chromedp.Evaluate(`(() => {
			const thumb = document.querySelector('.video-card .thumb-container');
			thumb.dispatchEvent(new PointerEvent('pointerdown', {bubbles: true, isPrimary: true, pointerType: 'touch', clientX: 20, clientY: 20}));
			return true;
		})()`, nil),
		chromedp.Poll(`document.querySelector('.card-menu-container').open`, &longPressOpened, chromedp.WithPollingInterval(50*time.Millisecond), chromedp.WithPollingTimeout(3*time.Second)),
		chromedp.Evaluate(`document.dispatchEvent(new PointerEvent('pointerup', {bubbles: true, isPrimary: true, pointerType: 'touch'}))`, nil),
	)
	if err != nil || !longPressOpened {
		t.Fatalf("long-press did not open the card menu: opened=%v err=%v", longPressOpened, err)
	}
}

func TestBrowserSearchEnhancedFlow(t *testing.T) {
	tb := newTab(t)
	var location string
	var scopedScripts struct {
		Preferences    string `json:"preferences"`
		Autocomplete   string `json:"autocomplete"`
		RecentSearches string `json:"recentSearches"`
		Results        string `json:"results"`
		Fallback       string `json:"fallback"`
		Stream         string `json:"stream"`
		Page           string `json:"page"`
	}
	err := chromedp.Run(tb.ctx,
		chromedp.Navigate(s.browserBase+"/"),
		chromedp.WaitVisible(`form.search-form--lead input[name="q"]`, chromedp.ByQuery),
		chromedp.SendKeys(`form.search-form--lead input[name="q"]`, "browser probe", chromedp.ByQuery),
		chromedp.Click(`form.search-form--lead button[type="submit"]`, chromedp.ByQuery),
	)
	if err != nil {
		t.Fatalf("browser search: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if err := chromedp.Run(tb.ctx, chromedp.Location(&location)); err != nil {
			t.Fatalf("read browser location: %v", err)
		}
		if strings.Contains(location, "/search") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !strings.Contains(location, "/search") {
		t.Errorf("search did not land on /search, got %s", location)
	}
	if err := chromedp.Run(tb.ctx,
		chromedp.WaitVisible("#search-meta", chromedp.ByQuery),
		chromedp.Evaluate(`(() => {
			const count = path => document.querySelectorAll('script[src^="/static/js/' + path + '"]').length.toString();
			return {
				preferences: count('components/search-preferences.js'),
				autocomplete: count('components/search-autocomplete.js'),
				recentSearches: count('components/recent-searches.js'),
				results: count('components/search-results.js'),
				fallback: count('components/search-fallback.js'),
				stream: count('components/search-stream.js'),
				page: count('pages/search.js')
			};
		})()`, &scopedScripts),
	); err != nil {
		t.Fatalf("read search page scoped scripts: %v", err)
	}
	if scopedScripts.Preferences != "1" || scopedScripts.Autocomplete != "1" || scopedScripts.RecentSearches != "1" || scopedScripts.Results != "1" || scopedScripts.Fallback != "1" || scopedScripts.Stream != "1" || scopedScripts.Page != "1" {
		t.Errorf("search page scoped script counts = %+v, want one of each scoped script", scopedScripts)
	}
	assertNoConsoleErrors(t, tb, "/search")
}

func TestBrowserBangAutocomplete(t *testing.T) {
	tb := newTab(t)
	var status int64
	var fetchError string
	err := chromedp.Run(tb.ctx,
		chromedp.Navigate(s.browserBase+"/"),
		chromedp.WaitVisible(`form.search-form--lead input[name="q"]`, chromedp.ByQuery),
		chromedp.Evaluate(`fetch('/api/v1/bangs/autocomplete?q=y').then(r => r.status).catch(e => { window.__autocompleteFetchError = e.name + ': ' + e.message; return 0; })`, &status,
			func(p *runtime.EvaluateParams) *runtime.EvaluateParams { return p.WithAwaitPromise(true) }),
	)
	if err != nil {
		t.Fatalf("bang autocomplete: %v", err)
	}
	if status != 200 {
		_ = chromedp.Run(tb.ctx, chromedp.Evaluate(`window.__autocompleteFetchError || ''`, &fetchError))
		t.Errorf("/api/v1/bangs/autocomplete returned %d (%s)", status, fetchError)
	}
	assertNoConsoleErrors(t, tb, "/")
}

func TestBrowserPreferencesEnhancedFlow(t *testing.T) {
	tb := newTab(t)
	var stored, density, debug string
	err := chromedp.Run(tb.ctx,
		chromedp.Navigate(s.browserBase+"/server/preferences"),
		chromedp.WaitVisible("form", chromedp.ByQuery),
		chromedp.Sleep(500*time.Millisecond),
		chromedp.Evaluate(`JSON.stringify({form:!!document.getElementById('preferences-form'),managed:document.getElementById('preferences-form')?.dataset.managed,buttonForm:document.getElementById('preferences-save-btn')?.form?.id,grid:document.getElementById('grid-density')?.value,helper:typeof mirrorPreferencesToCookies})`, &debug),
	)
	if err != nil {
		t.Fatalf("load preferences page: %v", err)
	}
	pageLoaded := make(chan struct{}, 1)
	chromedp.ListenTarget(tb.ctx, func(event any) {
		if _, ok := event.(*page.EventLoadEventFired); ok {
			select {
			case pageLoaded <- struct{}{}:
			default:
			}
		}
	})
	err = chromedp.Run(tb.ctx,
		chromedp.SetValue("#grid-density", "compact", chromedp.ByQuery),
		chromedp.Click(`input[name="consent_preferences"]`, chromedp.ByQuery),
		chromedp.Click("#preferences-save-btn", chromedp.ByQuery),
	)
	if err != nil {
		t.Fatalf("save preferences: %v", err)
	}
	select {
	case <-pageLoaded:
	case <-time.After(10 * time.Second):
		t.Fatal("preferences save did not finish its redirected page load")
	}
	err = chromedp.Run(tb.ctx,
		chromedp.Evaluate(`localStorage.getItem('vidveil_prefs') || ''`, &stored),
		chromedp.Navigate(s.browserBase+"/server/preferences"),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.Evaluate(`document.getElementById('grid-density').value`, &density),
	)
	if err != nil {
		t.Fatalf("reload preferences page: %v", err)
	}
	if stored != "" {
		t.Errorf("preferences remained load-bearing in localStorage: %q", stored)
	}
	if density != "compact" {
		t.Errorf("server-rendered preference value = %q, want compact", density)
	}
	assertNoConsoleErrors(t, tb, "/server/preferences")
}

func TestBrowserFavoritesEnhancedFlow(t *testing.T) {
	tb := newTab(t)
	var err error
	var added bool
	var imageClass, imageFallback, imageAlt, imageSource, imageAfterFailure, storedOwnerToken, previewScriptCount string
	var renderedFavorite bool
	var favoritesGridFillsMobileWidth bool
	var previewFailure struct {
		Activated       bool `json:"activated"`
		ImageActive     bool `json:"image_active"`
		ImageVisible    bool `json:"image_visible"`
		VideoActive     bool `json:"video_active"`
		VideoHidden     bool `json:"video_hidden"`
		PreviewRetained bool `json:"preview_retained"`
	}
	err = chromedp.Run(tb.ctx,
		chromedp.EmulateViewport(375, 812),
		chromedp.Navigate(s.browserBase+"/search?q=browser+favorite"),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.Evaluate(`(() => {
			const form = document.createElement('form');
			form.action = '/favorites';
			form.method = 'post';
			form.dataset.action = 'favorite-toggle-form';
			const csrf = document.querySelector('input[name="csrf_token"]')?.value || '';
			for (const [name, value] of Object.entries({
				csrf_token: csrf,
				url: 'https://example.test/browser-favorite',
				title: 'Browser favorite',
				source: 'example',
				redirect: '/search?q=browser+favorite'
			})) {
				const input = document.createElement('input');
				input.type = 'hidden';
				input.name = name;
				input.value = value;
				form.appendChild(input);
			}
			const button = document.createElement('button');
			button.type = 'submit';
			button.className = 'video-card-fav-btn';
			button.setAttribute('aria-label', 'Add to favorites');
			button.textContent = 'Add to favorites';
			form.appendChild(button);
			document.querySelector('main').appendChild(form);
			return true;
		})()`, &added),
	)
	if err != nil {
		t.Fatalf("prepare favorite form: %v", err)
	}
	if !added {
		t.Fatal("could not create the server-rendered favorite form fixture")
	}
	var favoriteResponse struct {
		OK     bool   `json:"ok"`
		Status int    `json:"status"`
		Path   string `json:"path"`
	}
	if err = chromedp.Run(tb.ctx, chromedp.Evaluate(`(() => {
		const form = document.querySelector('main form[data-action="favorite-toggle-form"]');
		fetch(form.action, {method: 'POST', body: new FormData(form), credentials: 'same-origin', redirect: 'follow'})
			.then(response => { window.__favoriteResponse = {ok: response.ok, status: response.status, path: new URL(response.url).pathname}; });
		return true;
	})()`, nil), chromedp.Poll(`window.__favoriteResponse !== undefined`, nil), chromedp.Evaluate(`window.__favoriteResponse`, &favoriteResponse)); err != nil {
		t.Fatalf("submit favorite form: %v", err)
	}
	if !favoriteResponse.OK || favoriteResponse.Path != "/server/preferences/tokens" {
		t.Fatalf("favorite response = %+v, want successful one-time token delivery", favoriteResponse)
	}
	if err = chromedp.Run(tb.ctx, chromedp.Navigate(s.browserBase+"/favorites")); err != nil {
		t.Fatalf("navigate to favorites page: %v", err)
	}
	err = chromedp.Run(tb.ctx,
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.Sleep(250*time.Millisecond),
		chromedp.Evaluate(`Array.from(document.querySelectorAll('#favorites-grid .video-card h2, #favorites-grid .video-card h3')).some(e => e.textContent.trim() === 'Browser favorite')`, &renderedFavorite),
		chromedp.Evaluate(`document.querySelector('#favorites-grid .video-card img')?.className || ''`, &imageClass),
		chromedp.Evaluate(`document.querySelector('#favorites-grid .video-card img')?.getAttribute('data-fallback') || ''`, &imageFallback),
		chromedp.Evaluate(`document.querySelector('#favorites-grid .video-card img')?.getAttribute('alt') || ''`, &imageAlt),
		chromedp.Evaluate(`document.querySelector('#favorites-grid .video-card img')?.getAttribute('src') || ''`, &imageSource),
		chromedp.Evaluate(`document.querySelectorAll('script[src^="/static/js/components/video-previews.js"]').length.toString()`, &previewScriptCount),
		chromedp.Evaluate(`(() => {
			const image = document.querySelector('#favorites-grid .video-card img');
			image.setAttribute('src', '/missing-thumbnail.png');
			image.dispatchEvent(new Event('error'));
			return image.getAttribute('src');
		})()`, &imageAfterFailure),
		chromedp.Evaluate(`window.localStorage.getItem('vidveil_owner_token_ab5213f6') || ''`, &storedOwnerToken),
		chromedp.Evaluate(`(() => {
			const grid = document.getElementById('favorites-grid');
			if (!grid || !grid.firstElementChild) return false;
			return grid.firstElementChild.getBoundingClientRect().width >= grid.getBoundingClientRect().width - 1;
		})()`, &favoritesGridFillsMobileWidth),
	)
	if err != nil {
		t.Fatalf("wait for rendered favorite: %v", err)
	}
	if !renderedFavorite {
		t.Error("the saved favorite was not rendered in the browser page")
	}
	if previewScriptCount != "1" {
		t.Errorf("favorite preview component script count = %q, want 1", previewScriptCount)
	}
	if imageClass != "thumb-static" {
		t.Errorf("favorite thumbnail class = %q, want thumb-static", imageClass)
	}
	if strings.SplitN(imageFallback, "?", 2)[0] != "/static/images/placeholder.svg" {
		t.Errorf("favorite thumbnail fallback = %q, want the local placeholder", imageFallback)
	}
	if imageAlt != "" {
		t.Errorf("decorative favorite thumbnail alt = %q, want empty", imageAlt)
	}
	if strings.SplitN(imageSource, "?", 2)[0] != "/static/images/placeholder.svg" {
		t.Errorf("favorite thumbnail source = %q, want local placeholder", imageSource)
	}
	if imageAfterFailure != imageFallback {
		t.Errorf("failed thumbnail source = %q, want fallback %q", imageAfterFailure, imageFallback)
	}
	if storedOwnerToken != "" {
		t.Error("owner token was copied into JavaScript-readable localStorage")
	}
	if !favoritesGridFillsMobileWidth {
		t.Error("a single favorite does not fill the mobile grid width")
	}
	err = chromedp.Run(tb.ctx,
		chromedp.Evaluate(`(() => {
			const card = document.createElement('div');
			card.className = 'video-card';
			card.innerHTML = '<div id="preview-failure-check" class="thumb-container" data-preview="/preview-fails.mp4"><img class="thumb-static" src="/static/images/placeholder.svg" data-fallback="/static/images/placeholder.svg" alt=""><video class="thumb-preview" hidden></video></div>';
			document.getElementById('favorites-grid').appendChild(card);
			return true;
		})()`, nil),
		chromedp.Poll(`document.querySelector('#preview-failure-check')?.dataset.previewReady === 'true'`, nil),
		chromedp.Evaluate(`(() => {
			const container = document.getElementById('preview-failure-check');
			const video = container.querySelector('video');
			video.play = () => Promise.resolve();
			video.pause = () => {};
			container.dispatchEvent(new PointerEvent('pointerenter', {pointerType: 'mouse'}));
			return true;
		})()`, nil),
		chromedp.Sleep(50*time.Millisecond),
		chromedp.Evaluate(`(() => {
			const container = document.getElementById('preview-failure-check');
			const video = container.querySelector('video');
			container.dataset.wasActive = String(video.classList.contains('is-previewing') && container.querySelector('img').classList.contains('is-previewing'));
			video.dispatchEvent(new Event('error'));
		})()`, nil),
		chromedp.Sleep(350*time.Millisecond),
		chromedp.Evaluate(`(() => {
			const container = document.getElementById('preview-failure-check');
			const video = container.querySelector('video');
			const image = container.querySelector('img');
			return {
				activated: container.dataset.wasActive === 'true',
				image_active: image.classList.contains('is-previewing'),
				image_visible: getComputedStyle(image).opacity !== '0',
				video_active: video.classList.contains('is-previewing'),
				video_hidden: video.hidden,
				preview_retained: container.hasAttribute('data-preview')
			};
		})()`, &previewFailure),
	)
	if err != nil {
		t.Fatalf("check failed video preview recovery: %v", err)
	}
	if !previewFailure.Activated || previewFailure.ImageActive || !previewFailure.ImageVisible || previewFailure.VideoActive || !previewFailure.VideoHidden || previewFailure.PreviewRetained {
		t.Errorf("failed preview state = %+v, want activated preview to restore its thumbnail and disable the failed video", previewFailure)
	}
	assertNoConsoleErrors(t, tb, "/favorites")
}

func TestBrowserThemeTogglesComputedStyle(t *testing.T) {
	tb := newTab(t)
	host, err := url.Parse(s.browserBase)
	if err != nil {
		t.Fatal(err)
	}
	var dark, light string
	err = chromedp.Run(tb.ctx,
		network.SetCookie("theme", "dark").WithDomain(host.Hostname()).WithPath("/"),
		chromedp.Navigate(s.browserBase+"/"),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.Sleep(250*time.Millisecond),
		chromedp.Evaluate(`getComputedStyle(document.documentElement).getPropertyValue('--color-bg').trim()`, &dark),
		network.SetCookie("theme", "light").WithDomain(host.Hostname()).WithPath("/"),
		chromedp.Navigate(s.browserBase+"/"),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.Sleep(250*time.Millisecond),
		chromedp.Evaluate(`getComputedStyle(document.documentElement).getPropertyValue('--color-bg').trim()`, &light),
	)
	if err != nil {
		t.Fatalf("theme toggle: %v", err)
	}
	if dark == light {
		t.Errorf("light and dark themes compute the same body background (%s)", dark)
	}
}

func TestBrowserResponsiveNoHorizontalScroll(t *testing.T) {
	tb := newTabWithTimeout(t, 10*time.Minute)
	host, err := url.Parse(s.browserBase)
	if err != nil {
		t.Fatal(err)
	}
	viewports := responsiveReviewViewports()
	paths := []string{
		"/",
		"/search?q=responsive",
		"/favorites",
		"/age-verify",
		"/server/about",
		"/server/contact",
		"/server/dpo",
		"/server/help",
		"/server/help/mcp",
		"/server/privacy",
		"/server/preferences",
		"/server/preferences/sync",
		"/server/preferences/tokens",
		"/server/security",
		"/server/security/policy",
		"/server/security/thanks",
		"/server/terms",
		"/server/docs/swagger",
		"/server/docs/graphql",
		"/server/healthz",
		"/definitely-not-a-route",
	}
	for _, theme := range []string{"dark", "light"} {
		for _, path := range paths {
			results := make([]responsiveViewportResult, len(viewports))
			actions := []chromedp.Action{
				network.SetCookie("theme", theme).WithDomain(host.Hostname()).WithPath("/"),
				chromedp.Navigate(s.browserBase + path),
				chromedp.WaitReady("body", chromedp.ByQuery),
				chromedp.Evaluate(`(() => {
					document.documentElement.style.setProperty('overflow-x', 'visible', 'important');
					document.body.style.setProperty('overflow-x', 'visible', 'important');
					return true;
				})()`, nil),
			}
			for index, viewport := range viewports {
				actions = append(actions,
					chromedp.EmulateViewport(int64(viewport.width), int64(viewport.height)),
					chromedp.Sleep(50*time.Millisecond),
					chromedp.Evaluate(responsiveViewportScript, &results[index]),
				)
			}
			if err := chromedp.Run(tb.ctx, actions...); err != nil {
				t.Errorf("responsive checks for %s in %s theme: %v", path, theme, err)
				continue
			}
			for index, result := range results {
				viewport := viewports[index]
				if result.overflow {
					t.Errorf("%s scrolls horizontally at %dx%d in %s theme: %s", path, viewport.width, viewport.height, theme, result.details)
				}
			}
		}
	}
}

type responsiveViewport struct {
	width  int
	height int
}

type responsiveViewportResult struct {
	overflow bool   `json:"overflow"`
	details  string `json:"details"`
}

var responsiveViewportScript = `(() => {
	return {
		overflow: document.documentElement.scrollWidth > window.innerWidth + 1,
		details: JSON.stringify({
			viewport: {width: innerWidth, height: innerHeight},
			document: {width: document.documentElement.scrollWidth, client: document.documentElement.clientWidth},
			body: {width: document.body.scrollWidth, client: document.body.clientWidth},
			overflow: Array.from(document.querySelectorAll('body *'))
				.filter(element => element.scrollWidth > element.clientWidth + 1)
				.map(element => {
					const rect = element.getBoundingClientRect();
					return {tag: element.tagName, className: typeof element.className === 'string' ? element.className : '', id: element.id, scroll: element.scrollWidth, client: element.clientWidth, left: Math.round(rect.left), right: Math.round(rect.right)};
				}).slice(0, 10),
			outside: Array.from(document.querySelectorAll('body *'))
				.map(element => {
					const rect = element.getBoundingClientRect();
					return {tag: element.tagName, className: typeof element.className === 'string' ? element.className : '', id: element.id, left: Math.round(rect.left), right: Math.round(rect.right), width: Math.round(rect.width)};
			}).filter(element => element.right > innerWidth + 1 || element.left < -1).slice(0, 10)
		})
	};
})()`

func responsiveReviewViewports() []responsiveViewport {
	return []responsiveViewport{
		{320, 640}, {375, 812}, {390, 844},
		{639, 812}, {640, 812}, {767, 812}, {768, 812},
		{1023, 812}, {1024, 812}, {1279, 812}, {1280, 812},
		{768, 1024}, {820, 1180}, {1024, 768}, {1280, 800},
		{1440, 900}, {1920, 1080},
	}
}

func TestBrowserHomeStatsAndSingleResultLayout(t *testing.T) {
	tb := newTab(t)
	var statsFit, statsCentered, singleCardFillsGrid bool
	err := chromedp.Run(tb.ctx,
		chromedp.EmulateViewport(375, 812),
		chromedp.Navigate(s.browserBase+"/"),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.Evaluate(`(() => {
			const stats = document.querySelector('.stats-grid');
			if (!stats) return true;
			const bounds = stats.getBoundingClientRect();
			return bounds.left >= 0 && bounds.right <= innerWidth &&
				Array.from(stats.children).every(child => {
					const item = child.getBoundingClientRect();
					return item.left >= bounds.left - 1 && item.right <= bounds.right + 1;
				});
		})()`, &statsFit),
		chromedp.Evaluate(`(() => {
			const stats = document.querySelector('.stats-grid');
			if (!stats) return true;
			const bounds = stats.getBoundingClientRect();
			const center = (element) => {
				const rect = element.getBoundingClientRect();
				return Math.abs((rect.left + rect.right) / 2 - (bounds.left + bounds.right) / 2) <= 1;
			};
			return Array.from(stats.querySelectorAll('.stat')).every(center);
		})()`, &statsCentered),
		chromedp.Evaluate(`(() => {
			const grid = document.createElement('div');
			grid.className = 'video-grid thumbs-large';
			grid.style.width = '600px';
			grid.innerHTML = '<div class="video-card"></div>';
			document.body.append(grid);
			const gridWidth = grid.getBoundingClientRect().width;
			const cardWidth = grid.firstElementChild.getBoundingClientRect().width;
			grid.remove();
			return cardWidth >= gridWidth - 1;
		})()`, &singleCardFillsGrid),
	)
	if err != nil {
		t.Fatalf("responsive home layout: %v", err)
	}
	if !statsFit {
		t.Error("home service stats extend beyond their visible container")
	}
	if !statsCentered {
		t.Error("home service stats are not centered at the mobile viewport")
	}
	if !singleCardFillsGrid {
		t.Error("a single video card does not fill its available grid column")
	}
	for _, width := range []int{640, 767} {
		var fillsGrid bool
		err := chromedp.Run(tb.ctx,
			chromedp.EmulateViewport(int64(width), 812),
			chromedp.Evaluate(`(() => {
				const grid = document.createElement('div');
				grid.className = 'video-grid thumbs-large';
				grid.style.width = 'calc(100vw - 32px)';
				grid.innerHTML = '<div class="video-card"></div>';
				document.body.append(grid);
				const gridWidth = grid.getBoundingClientRect().width;
				const cardWidth = grid.firstElementChild.getBoundingClientRect().width;
				grid.remove();
				return cardWidth >= gridWidth - 1;
			})()`, &fillsGrid),
		)
		if err != nil {
			t.Fatalf("responsive single-card layout at %dpx: %v", width, err)
		}
		if !fillsGrid {
			t.Errorf("a single video card does not fill the grid at %dpx", width)
		}
	}
}

func TestBrowserSkipLinksAreFirstFocusable(t *testing.T) {
	tb := newTab(t)
	var href string
	err := chromedp.Run(tb.ctx,
		chromedp.Navigate(s.browserBase+"/"),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.Evaluate(`(function () {
			const focusable = document.querySelectorAll('a[href], button, input, select, textarea, [tabindex]:not([tabindex="-1"])');
			return focusable.length ? (focusable[0].getAttribute('href') || '') : '';
		})()`, &href),
	)
	if err != nil {
		t.Fatalf("skip link check: %v", err)
	}
	if !strings.Contains(href, "#main-content") && !strings.Contains(href, "#navigation") {
		t.Errorf("first focusable element is not a skip link, href=%q", href)
	}
}

func TestBrowserNavigationKeyboardControls(t *testing.T) {
	tb := newTab(t)
	var opened, closed, desktopCollapsed, resizedClosed, resizedFocus bool
	err := chromedp.Run(tb.ctx,
		chromedp.EmulateViewport(375, 812),
		chromedp.Navigate(s.browserBase+"/"),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.Click(".nav-toggle", chromedp.ByQuery),
		chromedp.Evaluate(`(function () {
			const checkbox = document.getElementById('nav-toggle');
			return checkbox.checked && document.getElementById('nav-panel').contains(document.activeElement);
		})()`, &opened),
		chromedp.KeyEvent("\u001b"),
		chromedp.Evaluate(`(function () {
			const checkbox = document.getElementById('nav-toggle');
			return !checkbox.checked && document.activeElement === checkbox;
		})()`, &closed),
		chromedp.Evaluate(`document.documentElement.classList.contains('nav-collapsed')`, &desktopCollapsed),
		chromedp.Click(".nav-toggle", chromedp.ByQuery),
		chromedp.EmulateViewport(1024, 812),
		chromedp.Sleep(100*time.Millisecond),
		chromedp.Evaluate(`(function () {
			const checkbox = document.getElementById('nav-toggle');
			const panel = document.getElementById('nav-panel');
			return !checkbox.checked && getComputedStyle(panel).display === 'none';
		})()`, &resizedClosed),
		chromedp.Evaluate(`document.querySelector('.site-header .nav-links').contains(document.activeElement)`, &resizedFocus),
	)
	if err != nil {
		t.Fatalf("navigation keyboard controls: %v", err)
	}
	if !opened {
		t.Error("opening the mobile menu did not move focus into the panel")
	}
	if !closed {
		t.Error("Escape did not close the menu and return focus to its toggle")
	}
	if desktopCollapsed {
		t.Error("a fitting mobile navigation unexpectedly enabled desktop overflow mode")
	}
	if !resizedClosed {
		t.Error("resizing to desktop did not close the hidden mobile menu")
	}
	if !resizedFocus {
		t.Error("resizing to desktop did not return focus to the visible navigation")
	}
}

func TestBrowserDocsPagesLoad(t *testing.T) {
	for _, path := range []string{"/server/docs/swagger", "/server/docs/graphql"} {
		tb := newTab(t)
		var title string
		err := chromedp.Run(tb.ctx,
			chromedp.Navigate(s.browserBase+path),
			chromedp.WaitReady("body", chromedp.ByQuery),
			chromedp.Sleep(2*time.Second),
			chromedp.Title(&title),
		)
		if err != nil {
			t.Errorf("docs page %s: %v", path, err)
			continue
		}
		if strings.TrimSpace(title) == "" {
			t.Errorf("%s has an empty title", path)
		}
		assertNoConsoleErrors(t, tb, path)
	}
}

func TestBrowserMCPHelpAndOwnerTokenPages(t *testing.T) {
	for _, path := range []string{"/server/help/mcp", "/server/preferences/tokens"} {
		tb := newTab(t)
		var body string
		actions := []chromedp.Action{}
		if path == "/server/preferences/tokens" {
			host, err := url.Parse(s.browserBase)
			if err != nil {
				t.Fatal(err)
			}
			actions = append(actions, network.DeleteCookies("vidveil_owner_token_ab5213f6").WithDomain(host.Hostname()))
		}
		actions = append(actions,
			chromedp.Navigate(s.browserBase+path),
			chromedp.WaitReady("body", chromedp.ByQuery),
			chromedp.OuterHTML("html", &body, chromedp.ByQuery),
		)
		err := chromedp.Run(tb.ctx, actions...)
		if err != nil {
			t.Errorf("page %s: %v", path, err)
			continue
		}
		if path == "/server/help/mcp" && !strings.Contains(body, `id="project"`) {
			t.Errorf("MCP help page omitted the project section")
		}
		if path == "/server/preferences/tokens" && (!strings.Contains(body, `action="/server/preferences/token/restore"`) || strings.Contains(body, `action="/server/preferences/token/reveal"`)) {
			t.Errorf("token page should show only restore controls without an owner cookie")
		}
		assertNoConsoleErrors(t, tb, path)
	}
}

func TestBrowserStaticAssetsAllLoad(t *testing.T) {
	tb := newTab(t)
	var failures []string
	err := chromedp.Run(tb.ctx,
		chromedp.Navigate(s.browserBase+"/"),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.Sleep(time.Second),
		chromedp.Evaluate(`(function () {
			return performance.getEntriesByType('resource')
				.filter(e => e.responseStatus && e.responseStatus >= 400)
				.map(e => e.name + ' -> ' + e.responseStatus);
		})()`, &failures),
	)
	if err != nil {
		t.Fatalf("asset check: %v", err)
	}
	for _, failure := range failures {
		t.Errorf("asset failed to load: %s", failure)
	}
}

func TestBrowserHealthzAutoRefreshCanPauseAndResume(t *testing.T) {
	tb := newTab(t)
	var state struct {
		Exists    bool   `json:"exists"`
		Label     string `json:"label"`
		Pressed   string `json:"pressed"`
		Countdown string `json:"countdown"`
	}
	err := chromedp.Run(tb.ctx,
		chromedp.Navigate(s.browserBase+"/server/healthz"),
		chromedp.WaitVisible(".auto-refresh", chromedp.ByQuery),
		chromedp.Evaluate(`(() => {
			const button = document.querySelector('[data-js-healthz-refresh]');
			return {
				exists: Boolean(button),
				label: button ? button.textContent.trim() : '',
				pressed: button ? button.getAttribute('aria-pressed') : '',
				countdown: document.getElementById('countdown')?.textContent.trim() || ''
			};
		})()`, &state),
	)
	if err != nil {
		t.Fatalf("load health auto-refresh controls: %v", err)
	}
	if !state.Exists || state.Label != "Pause" || state.Pressed != "false" {
		t.Fatalf("initial health refresh control = %+v, want Pause and unpressed", state)
	}
	if state.Countdown == "" {
		t.Fatal("health auto-refresh has no countdown")
	}

	if err := chromedp.Run(tb.ctx,
		chromedp.Click("[data-js-healthz-refresh]", chromedp.ByQuery),
		chromedp.Evaluate(`(() => {
			const button = document.querySelector('[data-js-healthz-refresh]');
			return {
				label: button.textContent.trim(),
				pressed: button.getAttribute('aria-pressed'),
				countdown: document.getElementById('countdown').textContent.trim()
			};
		})()`, &state),
	); err != nil {
		t.Fatalf("pause health auto-refresh: %v", err)
	}
	if state.Label != "Resume" || state.Pressed != "true" {
		t.Fatalf("paused health refresh control = %+v, want Resume and pressed", state)
	}
	pausedCountdown := state.Countdown
	if err := chromedp.Run(tb.ctx,
		chromedp.Sleep(1500*time.Millisecond),
		chromedp.Evaluate(`document.getElementById('countdown').textContent.trim()`, &state.Countdown),
	); err != nil {
		t.Fatalf("verify paused health countdown: %v", err)
	}
	if state.Countdown != pausedCountdown {
		t.Errorf("paused countdown changed from %q to %q", pausedCountdown, state.Countdown)
	}

	if err := chromedp.Run(tb.ctx,
		chromedp.Click("[data-js-healthz-refresh]", chromedp.ByQuery),
		chromedp.Evaluate(`(() => {
			const button = document.querySelector('[data-js-healthz-refresh]');
			return {
				label: button.textContent.trim(),
				pressed: button.getAttribute('aria-pressed')
			};
		})()`, &state),
	); err != nil {
		t.Fatalf("resume health auto-refresh: %v", err)
	}
	if state.Label != "Pause" || state.Pressed != "false" {
		t.Errorf("resumed health refresh control = %+v, want Pause and unpressed", state)
	}
}

func TestBrowserHealthzReducedMotionStartsPaused(t *testing.T) {
	tb := newTab(t)
	var state struct {
		Label   string `json:"label"`
		Pressed string `json:"pressed"`
	}
	err := chromedp.Run(tb.ctx,
		emulation.SetEmulatedMedia().WithFeatures([]*emulation.MediaFeature{
			{Name: "prefers-reduced-motion", Value: "reduce"},
		}),
		chromedp.Navigate(s.browserBase+"/server/healthz"),
		chromedp.WaitVisible(".auto-refresh", chromedp.ByQuery),
		chromedp.Evaluate(`(() => {
			const button = document.querySelector('[data-js-healthz-refresh]');
			return {
				label: button ? button.textContent.trim() : '',
				pressed: button ? button.getAttribute('aria-pressed') : ''
			};
		})()`, &state),
	)
	if err != nil {
		t.Fatalf("load reduced-motion health page: %v", err)
	}
	if state.Label != "Resume" || state.Pressed != "true" {
		t.Errorf("reduced-motion refresh control = %+v, want Resume and pressed", state)
	}
}
