//go:build e2e

package e2e

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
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
	err := chromedp.Run(tb.ctx,
		chromedp.Navigate(s.browserBase+"/"),
		chromedp.WaitVisible(`form input[name="q"]`, chromedp.ByQuery),
		chromedp.Title(&title),
		chromedp.Text(".home-title", &heading, chromedp.ByQuery),
		chromedp.Text(".site-brand", &brand, chromedp.ByQuery),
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
	assertNoConsoleErrors(t, tb, "/")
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
		chromedp.Navigate(s.browserBase+"/"),
		chromedp.WaitVisible(`form input[name="q"]`, chromedp.ByQuery),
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
		chromedp.Sleep(600*time.Millisecond),
		chromedp.Evaluate(`document.querySelector('.card-menu-container').open`, &longPressOpened),
		chromedp.Evaluate(`document.dispatchEvent(new PointerEvent('pointerup', {bubbles: true, isPrimary: true, pointerType: 'touch'}))`, nil),
	)
	if err != nil || !longPressOpened {
		t.Fatalf("long-press did not open the card menu: opened=%v err=%v", longPressOpened, err)
	}
}

func TestBrowserSearchEnhancedFlow(t *testing.T) {
	tb := newTab(t)
	var location string
	err := chromedp.Run(tb.ctx,
		chromedp.Navigate(s.browserBase+"/"),
		chromedp.WaitVisible(`form.search-form--large input[name="q"]`, chromedp.ByQuery),
		chromedp.SendKeys(`form.search-form--large input[name="q"]`, "browser probe", chromedp.ByQuery),
		chromedp.Click(`form.search-form--large button[type="submit"]`, chromedp.ByQuery),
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
	assertNoConsoleErrors(t, tb, "/search")
}

func TestBrowserBangAutocomplete(t *testing.T) {
	tb := newTab(t)
	var status int64
	var fetchError string
	err := chromedp.Run(tb.ctx,
		chromedp.Navigate(s.browserBase+"/"),
		chromedp.WaitVisible(`form.search-form--large input[name="q"]`, chromedp.ByQuery),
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
	var cookie, stored, density, debug string
	err := chromedp.Run(tb.ctx,
		chromedp.Navigate(s.browserBase+"/server/preferences"),
		chromedp.WaitVisible("form", chromedp.ByQuery),
		chromedp.Sleep(500*time.Millisecond),
		chromedp.Evaluate(`JSON.stringify({form:!!document.getElementById('preferences-form'),managed:document.getElementById('preferences-form')?.dataset.managed,buttonForm:document.getElementById('preferences-save-btn')?.form?.id,grid:document.getElementById('grid-density')?.value,helper:typeof mirrorPreferencesToCookies})`, &debug),
		chromedp.SetValue("#grid-density", "compact", chromedp.ByQuery),
		chromedp.Click("#preferences-save-btn", chromedp.ByQuery),
		chromedp.Sleep(250*time.Millisecond),
		chromedp.Evaluate(`document.cookie`, &cookie),
		chromedp.Evaluate(`localStorage.getItem('vidveil_prefs') || ''`, &stored),
		chromedp.Navigate(s.browserBase+"/server/preferences"),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.Evaluate(`document.getElementById('grid-density').value`, &density),
	)
	if err != nil {
		t.Fatalf("preferences page: %v", err)
	}
	if !strings.Contains(cookie, "vidveil_pref_grid_density=compact") {
		t.Errorf("preference save did not set the grid-density cookie: %q (page state %s)", cookie, debug)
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
	var imageClass, imageFallback, imageAlt, imageSource, storedOwnerToken string
	var renderedFavorite bool
	var favoritesGridFillsMobileWidth bool
	err = chromedp.Run(tb.ctx,
		chromedp.EmulateViewport(375, 812),
		chromedp.Navigate(s.browserBase+"/search?q=browser+favorite"),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.Evaluate(`(() => {
			const form = document.createElement('form');
			form.action = '/favorites';
			form.method = 'post';
			form.dataset.action = 'favorite-toggle-form';
			for (const [name, value] of Object.entries({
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
		chromedp.Click(`main form[data-action="favorite-toggle-form"] button[type="submit"]`, chromedp.ByQuery),
		chromedp.Poll(`document.querySelector('main form[data-action="favorite-toggle-form"] .video-card-fav-btn--active') !== null`, nil, chromedp.WithPollingInterval(50*time.Millisecond)),
		chromedp.Navigate(s.browserBase+"/favorites"),
	)
	if err != nil {
		t.Fatalf("favorites page: %v", err)
	}
	if !added {
		t.Fatal("could not create the server-rendered favorite form fixture")
	}
	err = chromedp.Run(tb.ctx,
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.Sleep(250*time.Millisecond),
		chromedp.Evaluate(`Array.from(document.querySelectorAll('#favorites-grid .video-card h2, #favorites-grid .video-card h3')).some(e => e.textContent.trim() === 'Browser favorite')`, &renderedFavorite),
		chromedp.Evaluate(`document.querySelector('#favorites-grid .video-card img')?.className || ''`, &imageClass),
		chromedp.Evaluate(`document.querySelector('#favorites-grid .video-card img')?.getAttribute('data-fallback') || ''`, &imageFallback),
		chromedp.Evaluate(`document.querySelector('#favorites-grid .video-card img')?.getAttribute('alt') || ''`, &imageAlt),
		chromedp.Evaluate(`document.querySelector('#favorites-grid .video-card img')?.getAttribute('src') || ''`, &imageSource),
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
	if imageClass != "thumb-static" {
		t.Errorf("favorite thumbnail class = %q, want thumb-static", imageClass)
	}
	if imageFallback != "/static/images/placeholder.svg" {
		t.Errorf("favorite thumbnail fallback = %q, want the local placeholder", imageFallback)
	}
	if imageAlt != "" {
		t.Errorf("decorative favorite thumbnail alt = %q, want empty", imageAlt)
	}
	if imageSource != "/static/images/placeholder.svg" {
		t.Errorf("favorite thumbnail source = %q, want local placeholder", imageSource)
	}
	if storedOwnerToken != "" {
		t.Error("owner token was copied into JavaScript-readable localStorage")
	}
	if !favoritesGridFillsMobileWidth {
		t.Error("a single favorite does not fill the mobile grid width")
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
	widths := []int{320, 639, 640, 767, 768, 1023, 1024, 1279, 1280, 1920}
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
		for _, width := range widths {
			for _, path := range paths {
				var overflow bool
				var overflowElements string
				err := chromedp.Run(tb.ctx,
					chromedp.EmulateViewport(int64(width), 812),
					network.SetCookie("theme", theme).WithDomain(host.Hostname()).WithPath("/"),
					chromedp.Navigate(s.browserBase+path),
					chromedp.WaitReady("body", chromedp.ByQuery),
					chromedp.Sleep(100*time.Millisecond),
					chromedp.Evaluate(`document.documentElement.scrollWidth > document.documentElement.clientWidth + 1`, &overflow),
					chromedp.Evaluate(`JSON.stringify({viewport:innerWidth,document:{width:document.documentElement.scrollWidth,client:document.documentElement.clientWidth},body:{width:document.body.scrollWidth,client:document.body.clientWidth},overflow:Array.from(document.querySelectorAll('body *')).filter(e => e.scrollWidth > e.clientWidth + 1).map(e => { const r=e.getBoundingClientRect(); return {tag:e.tagName,className:typeof e.className==='string'?e.className:'',id:e.id,scroll:e.scrollWidth,client:e.clientWidth,left:Math.round(r.left),right:Math.round(r.right)}; }).slice(0,10),outside:Array.from(document.querySelectorAll('body *')).map(e => { const r=e.getBoundingClientRect(); return {tag:e.tagName,className:typeof e.className==='string'?e.className:'',id:e.id,left:Math.round(r.left),right:Math.round(r.right),width:Math.round(r.width)}; }).filter(e => e.right > innerWidth + 1 || e.left < -1).slice(0,10)})`, &overflowElements),
				)
				if err != nil {
					t.Errorf("responsive check %s at %dpx in %s theme: %v", path, width, theme, err)
					continue
				}
				if overflow {
					t.Errorf("%s scrolls horizontally at %dx812 in %s theme: %s", path, width, theme, overflowElements)
				}
			}
			var singleCardFillsGrid bool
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
				})()`, &singleCardFillsGrid),
			)
			if err != nil {
				t.Errorf("single-card responsive check at %dpx in %s theme: %v", width, theme, err)
			} else if !singleCardFillsGrid {
				t.Errorf("a single video card does not fill its grid at %dpx in %s theme", width, theme)
			}
		}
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
			const stats = document.querySelector('.engine-stats');
			if (!stats) return false;
			const bounds = stats.getBoundingClientRect();
			return bounds.left >= 0 && bounds.right <= innerWidth &&
				Array.from(stats.children).every(child => {
					const item = child.getBoundingClientRect();
					return item.left >= bounds.left - 1 && item.right <= bounds.right + 1;
				});
		})()`, &statsFit),
		chromedp.Evaluate(`(() => {
			const stats = document.querySelector('.engine-stats');
			if (!stats) return false;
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
