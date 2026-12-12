// Vidveil - Frontend JavaScript
// AI.md PART 16: Single app.js file for all frontend functionality

// ============================================================================
// Theme Management - AI.md PART 16: Supports dark, light, auto modes
// ============================================================================
function setTheme(theme) {
    // Per AI.md PART 16: Use class instead of data-theme attribute
    // Supports: 'dark', 'light', 'auto' (auto uses prefers-color-scheme)
    document.documentElement.classList.remove('theme-dark', 'theme-light', 'theme-auto');
    document.documentElement.classList.add('theme-' + theme);

    // Cookie is the authoritative preference — server reads it to render <html class="theme-X">
    // with no init JS and no FOUC (AI.md PART 16: "Store preference in the theme cookie")
    document.cookie = 'theme=' + encodeURIComponent(theme) + '; path=/; max-age=31536000; SameSite=Lax' + (window.location.protocol === 'https:' ? '; Secure' : '');
    notifyOfflineVariant();

    // Update meta theme-color for mobile browsers
    updateMetaThemeColor(theme);
}

function getTheme() {
    // Cookie is the primary source — server reads it per AI.md PART 16
    var match = document.cookie.match(/(?:^|;\s*)theme=([^;]*)/);
    if (match) return decodeURIComponent(match[1]);
    // Default 'auto' per AI.md PART 16
    return 'auto';
}

// results_per_page is server-authoritative (IDEA.md "Search Settings"), so the
// cookie wins over the localStorage mirror — the same cookie-first shape as
// getTheme() above. Reading only localStorage let a visitor who set 20/50/100
// with JS disabled (or who cleared localStorage) get the server-rendered
// "Load more" link while JS still armed infinite scroll, running both at once.
// Cookie values are constrained to 0/20/50/100 server-side
// (getRequestResultsPerPage in src/server/handler/handlers.go); mirror that
// validation and fall back to the caller's localStorage value only when the
// cookie is absent or out of range.
function getServerResultsPerPage(localFallback) {
    var match = document.cookie.match(/(?:^|;\s*)vidveil_pref_results_per_page=([^;]*)/);
    if (match) {
        var n = parseInt(decodeURIComponent(match[1]), 10);
        if ([0, 20, 50, 100].indexOf(n) !== -1) return n;
    }
    var fb = parseInt(localFallback ?? 0, 10);
    return [0, 20, 50, 100].indexOf(fb) !== -1 ? fb : 0;
}

// Get the effective theme (resolves 'auto' to actual light/dark)
function getEffectiveTheme() {
    var theme = getTheme();
    if (theme === 'auto') {
        return window.matchMedia('(prefers-color-scheme: light)').matches ? 'light' : 'dark';
    }
    return theme;
}

// Update meta theme-color based on current theme
function updateMetaThemeColor(theme) {
    var metaTheme = document.querySelector('meta[name="theme-color"]');
    if (!metaTheme) {
        metaTheme = document.createElement('meta');
        metaTheme.name = 'theme-color';
        document.head.appendChild(metaTheme);
    }

    // Read the resolved --color-bg custom property rather than hardcoding a
    // hex literal here — the theme-{dark,light,auto} class is already applied
    // to <html> by the caller, so this always matches the single source of
    // truth (common.css :root / html.theme-light, generated from the Go
    // palette in src/common/theme/colors.go per AI.md PART 16).
    var bg = getComputedStyle(document.documentElement).getPropertyValue('--color-bg').trim();
    if (bg) {
        metaTheme.content = bg;
    }
}

// Listen for system preference changes when in auto mode
function setupThemeMediaListener() {
    var mediaQuery = window.matchMedia('(prefers-color-scheme: light)');

    function handleChange() {
        // Only react if we're in auto mode
        if (getTheme() === 'auto') {
            updateMetaThemeColor('auto');
            // Dispatch custom event for any components that need to know
            window.dispatchEvent(new CustomEvent('themechange', {
                detail: { theme: 'auto', effective: getEffectiveTheme() }
            }));
        }
    }

    // Modern browsers
    if (mediaQuery.addEventListener) {
        mediaQuery.addEventListener('change', handleChange);
    } else if (mediaQuery.addListener) {
        // Older Safari
        mediaQuery.addListener(handleChange);
    }
}

// Initialize theme listener on load
setupThemeMediaListener();

// Enhance the CSS-only navigation with overflow detection and keyboard focus
// handling. The checkbox, scrim, close label, and mobile breakpoint work
// without this script (AI.md PART 16).
function initNavigationMenu() {
    var checkbox = document.getElementById('nav-toggle');
    var panel = document.getElementById('nav-panel');
    var nav = document.querySelector('.site-header .nav-links');
    if (!checkbox || !panel || !nav) return;

    function panelFocusTargets() {
        return Array.prototype.slice.call(panel.querySelectorAll('a[href], button:not([disabled]), [tabindex]:not([tabindex="-1"])'));
    }

    function updateOverflow() {
        var focusInPanel = panel.contains(document.activeElement);
        var collapsed = window.innerWidth >= 768 && nav.scrollWidth > nav.clientWidth;
        document.documentElement.classList.toggle('nav-collapsed', collapsed);

        if (checkbox.checked && !collapsed) {
            checkbox.checked = false;
            checkbox.dispatchEvent(new Event('change'));
            if (focusInPanel) {
                var firstNavLink = nav.querySelector('a[href]');
                if (firstNavLink) firstNavLink.focus();
            }
        }
    }

    updateOverflow();
    window.addEventListener('resize', updateOverflow);

    checkbox.addEventListener('change', function() {
        if (checkbox.checked) {
            var targets = panelFocusTargets();
            if (targets.length) targets[0].focus();
        } else if (window.getComputedStyle(checkbox).display !== 'none') {
            checkbox.focus();
        }
    });

    document.addEventListener('keydown', function(event) {
        if (!checkbox.checked) return;

        if (event.key === 'Escape' || event.key === 'Esc' || event.key === 'ESC') {
            event.preventDefault();
            checkbox.checked = false;
            checkbox.dispatchEvent(new Event('change'));
            return;
        }

        if (event.key !== 'Tab') return;
        var targets = panelFocusTargets();
        if (!targets.length) {
            event.preventDefault();
            return;
        }

        var first = targets[0];
        var last = targets[targets.length - 1];
        if (event.shiftKey && (document.activeElement === first || !panel.contains(document.activeElement))) {
            event.preventDefault();
            last.focus();
        } else if (!event.shiftKey && (document.activeElement === last || !panel.contains(document.activeElement))) {
            event.preventDefault();
            first.focus();
        }
    });
}

if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', initNavigationMenu);
} else {
    initNavigationMenu();
}

// Re-apply theme when page is restored from bfcache (browser back/forward).
// Without this, history.back() restores the old DOM class from the cached snapshot.
window.addEventListener('pageshow', function(event) {
    if (event.persisted) {
        setTheme(getTheme());
    }
});

// ============================================================================
// Screen Reader Announcements (AI.md PART 31: A11Y)
// ============================================================================
var announcer = null;

function initAnnouncer() {
    if (announcer) return;
    announcer = document.createElement('div');
    announcer.setAttribute('role', 'status');
    announcer.setAttribute('aria-live', 'polite');
    announcer.setAttribute('aria-atomic', 'true');
    announcer.className = 'sr-only';
    announcer.id = 'a11y-announcer';
    document.body.appendChild(announcer);
}

// Announce messages to screen readers without moving focus
function announce(message, priority) {
    if (!announcer) initAnnouncer();
    // Clear first, then set after delay to trigger announcement
    announcer.textContent = '';
    announcer.setAttribute('aria-live', priority === 'assertive' ? 'assertive' : 'polite');
    setTimeout(function() {
        announcer.textContent = message;
    }, 100);
}

// Initialize announcer when DOM is ready
if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', initAnnouncer);
} else {
    initAnnouncer();
}

// ============================================================================
// Preferences Management
// ============================================================================
const defaultPrefs = {
    theme: 'auto',  // Per AI.md PART 16: 'auto' uses system preference
    gridDensity: 'default',
    thumbnailSize: 'medium',
    autoplayPreview: true,
    previewDelay: 0,  // Instant
    // Server-authoritative (IDEA.md "Search Settings") — mirrored into the
    // vidveil_pref_results_per_page cookie on save; 0 = infinite scroll (the default)
    resultsPerPage: 0,
    openNewTab: true,
    previewFirst: true,
    showAIContent: false,  // AI content hidden by default
    defaultDuration: '',
    minQuality: '360',  // Default to 360p+ quality
    defaultSort: '',
    minDuration: 600,  // 10 minutes in seconds
    maxHistory: 0,  // 0 = unlimited
    autoClearHistory: 0,
    useTor: false,
    enabledEngines: [],
    engineSelectionSet: false
};

function getPreferences() {
    return readPreferenceCookies(defaultPrefs);
}

function savePreferences(prefs) {
    mirrorPreferencesToCookies(prefs);
}

function resetPreferences() {
    document.cookie.split(';').forEach(function(cookie) {
        var name = cookie.split('=')[0].trim();
        if (name === 'theme' || name === 'lang' || name.indexOf('vidveil_pref_') === 0) {
            document.cookie = name + '=; path=/; max-age=0; SameSite=Lax';
        }
    });
    location.reload();
}

function preferenceCookieName(key) {
    return 'vidveil_pref_' + key.replace(/[A-Z]/g, function(letter) { return '_' + letter.toLowerCase(); });
}

function readPreferenceCookies(defaults) {
    var prefs = Object.assign({}, defaults);
    var packedEngineSelectionSeen = false;
    var cookies = document.cookie ? document.cookie.split(';') : [];
    cookies.forEach(function(cookie) {
        var parts = cookie.trim().split('=');
        var name = parts.shift();
        if (name.indexOf('vidveil_pref_') !== 0) return;
        var raw = decodeURIComponent(parts.join('='));
        var key = name.slice('vidveil_pref_'.length).replace(/_([a-z])/g, function(_, letter) { return letter.toUpperCase(); });
        if (key.indexOf('engine_') === 0) {
            if (!Array.isArray(prefs.enabledEngines)) prefs.enabledEngines = [];
            if (raw === '1') {
                prefs.enabledEngines.push(key.slice('engine_'.length));
                prefs.engineSelectionSet = true;
            }
            return;
        }
        if (key === 'enginesSelected') {
            prefs.engineSelectionSet = raw === '1';
            return;
        }
        if (key === 'engines') {
            if (raw === 'none') {
                packedEngineSelectionSeen = true;
                prefs.engineSelectionSet = true;
                prefs.enabledEngines = [];
            } else if (/^b[0-9a-f]{10,63}$/.test(raw) && raw.length % 2 === 1) {
                packedEngineSelectionSeen = true;
                prefs.engineSelectionSet = true;
            } else if (raw !== '') {
                packedEngineSelectionSeen = true;
                prefs.engineSelectionSet = true;
                prefs.enabledEngines = raw.split('.');
            }
            return;
        }
        if (!(key in defaults)) return;
        var fallback = defaults[key];
        if (typeof fallback === 'boolean') prefs[key] = raw === '1' || raw === 'true';
        else if (typeof fallback === 'number') prefs[key] = Number(raw);
        else if (key === 'defaultDuration' || key === 'defaultSort') prefs[key] = raw === 'any' ? '' : raw;
        else prefs[key] = raw;
    });
    if (!packedEngineSelectionSeen && (!prefs.enabledEngines || prefs.enabledEngines.length === 0)) {
        prefs.engineSelectionSet = false;
    }
    var themeCookie = document.cookie.match(/(?:^|;\s*)theme=([^;]*)/);
    if (themeCookie) prefs.theme = decodeURIComponent(themeCookie[1]);
    return prefs;
}

// ============================================================================
// Engine Selection
// ============================================================================
function selectAllEngines() {
    document.querySelectorAll('input[name="engines"]').forEach(cb => cb.checked = true);
}

function selectNoneEngines() {
    document.querySelectorAll('input[name="engines"]').forEach(cb => cb.checked = false);
}

function selectTier(maxTier) {
    document.querySelectorAll('.tier').forEach((tier, index) => {
        const checkboxes = tier.querySelectorAll('input[name="engines"]');
        checkboxes.forEach(cb => cb.checked = (index + 1) <= maxTier);
    });
}

// ============================================================================
// Search Results Sorting/Filtering
// ============================================================================
// ============================================================================
// Unified Filter Panel - Uses HTML5 details/summary for toggle
// ============================================================================
// Update filter count badge
function updateFilterCount() {
    var countEl = document.getElementById('filter-count');
    if (!countEl) return;

    var count = 0;
    var selects = document.querySelectorAll('.filters-content select');
    selects.forEach(function(select) {
        if (select.value && select.value !== '') {
            count++;
        }
    });

    if (count > 0) {
        countEl.textContent = count;
        countEl.classList.remove('hidden');
    } else {
        countEl.classList.add('hidden');
    }
}

// Handle filter changes - records the requested duration/quality/sort, then
// (on the search-results page) re-runs the search server-side so the server
// stays authoritative for the actual filtered/sorted set - AI.md PART 16
// "JavaScript enhances, it does not enable". On the home page (no
// #filters-form yet, no results to refetch), this only updates the count
// badge; the values still submit natively with the main search form.
function handleFilterChange() {
    updateFilterCount();

    var duration = document.getElementById('filter-duration');
    var quality = document.getElementById('filter-quality');
    var sort = document.getElementById('filter-sort');

    if (duration) filterByDuration(duration.value);
    if (quality) filterByQuality(quality.value);
    // Source filter is now handled independently via updateSourceFilter()
    if (sort) sortResults(sort.value);

    if (document.getElementById('filters-form') && window.Vidveil && window.Vidveil.Search && window.Vidveil.Search.refetch) {
        window.Vidveil.Search.refetch();
    }
}

// Close filters when clicking outside (for compact mode)
document.addEventListener('click', function(e) {
    var panel = document.getElementById('filters-panel');
    var toggle = document.getElementById('filters-toggle');
    if (!panel || !toggle) return;

    // Check if panel is in compact mode
    if (!panel.classList.contains('filters-panel--compact')) return;

    // If click is outside the panel, close it
    if (!panel.contains(e.target)) {
        var content = document.getElementById('filters-content');
        if (content && content.classList.contains('expanded')) {
            toggle.setAttribute('aria-expanded', 'false');
            content.classList.remove('expanded');
        }
    }
});

// Export functions globally
// Note: toggleFilters removed - using native HTML5 details/summary for toggle
window.updateFilterCount = updateFilterCount;
window.handleFilterChange = handleFilterChange;

// Note: filterByDuration/filterByQuality/sortResults used by
// handleFilterChange() above resolve to window.filterByDuration etc., which
// the search-page IIFE assigns further down (window.filterByDuration =
// searchFilterByDuration, etc.) before any filter-change event can fire.

// Lazy loading: Uses native loading="lazy" attribute on images - no JS needed

// ============================================================================
// Keyboard Shortcuts
// ============================================================================
function setupKeyboardShortcuts() {
    document.addEventListener('keydown', (e) => {
        // Focus search on '/' key
        if (e.key === '/' && document.activeElement.tagName !== 'INPUT') {
            e.preventDefault();
            const searchInput = document.querySelector('.search-form input');
            if (searchInput) searchInput.focus();
        }

        // Clear search on Escape
        if (e.key === 'Escape') {
            const searchInput = document.querySelector('.search-form input');
            if (searchInput && document.activeElement === searchInput) {
                searchInput.blur();
            }
        }
    });
}

// ============================================================================
// Preferences Form
// ============================================================================
function setupPreferencesForm() {
    const form = document.getElementById('preferences-form');
    if (!form) return;

    // If preferences.tmpl already set up the form, don't interfere
    if (form.dataset.managed === 'true') return;

    const prefs = getPreferences();

    // Set form values from preferences
    const themeSelect = document.getElementById('theme');
    if (themeSelect) themeSelect.value = prefs.theme;

    const gridDensitySelect = document.getElementById('grid-density');
    if (gridDensitySelect) gridDensitySelect.value = prefs.gridDensity || 'default';

    const thumbnailSizeSelect = document.getElementById('thumbnail-size');
    if (thumbnailSizeSelect) thumbnailSizeSelect.value = prefs.thumbnailSize || 'medium';

    const autoplayCheckbox = document.getElementById('autoplay-preview');
    if (autoplayCheckbox) autoplayCheckbox.checked = prefs.autoplayPreview !== false;

    const previewDelaySelect = document.getElementById('preview-delay');
    if (previewDelaySelect) previewDelaySelect.value = prefs.previewDelay ?? 0;

    const resultsSelect = document.getElementById('results-per-page');
    // Cookie is server-authoritative (IDEA.md "Search Settings"); the server
    // already rendered `selected` from it, so only fall back to localStorage.
    if (resultsSelect) resultsSelect.value = getServerResultsPerPage(prefs.resultsPerPage);

    const openNewTabCheckbox = document.getElementById('open-new-tab');
    if (openNewTabCheckbox) openNewTabCheckbox.checked = prefs.openNewTab !== false;

    const previewFirstCheckbox = document.getElementById('preview-first');
    if (previewFirstCheckbox) previewFirstCheckbox.checked = prefs.previewFirst !== false;

    const defaultDurationSelect = document.getElementById('default-duration');
    if (defaultDurationSelect) defaultDurationSelect.value = prefs.defaultDuration || '';

    const defaultSortSelect = document.getElementById('default-sort');
    if (defaultSortSelect) defaultSortSelect.value = prefs.defaultSort || '';

    const minDurationSelect = document.getElementById('min-duration');
    if (minDurationSelect) minDurationSelect.value = prefs.minDuration ?? 600;

    const torCheckbox = document.getElementById('use-tor');
    if (torCheckbox) torCheckbox.checked = prefs.useTor || false;

    // Restore engine selections from localStorage
    if (prefs.engineSelectionSet || (prefs.enabledEngines && prefs.enabledEngines.length > 0)) {
        document.querySelectorAll('input[name="engines"]').forEach(cb => {
            cb.checked = prefs.enabledEngines.includes(cb.value);
        });
    }

    // Handle form submission
    form.addEventListener('submit', (e) => {
        e.preventDefault();

        const engines = [];
        document.querySelectorAll('input[name="engines"]:checked').forEach(cb => {
            engines.push(cb.value);
        });

        const newPrefs = {
            theme: document.getElementById('theme')?.value || 'auto',
            gridDensity: document.getElementById('grid-density')?.value || 'default',
            thumbnailSize: document.getElementById('thumbnail-size')?.value || 'medium',
            autoplayPreview: document.getElementById('autoplay-preview')?.checked ?? true,
            previewDelay: parseInt(document.getElementById('preview-delay')?.value ?? 0),
            resultsPerPage: parseInt(document.getElementById('results-per-page')?.value ?? 0),
            openNewTab: document.getElementById('open-new-tab')?.checked ?? true,
            previewFirst: document.getElementById('preview-first')?.checked ?? true,
            defaultDuration: document.getElementById('default-duration')?.value || '',
            defaultSort: document.getElementById('default-sort')?.value || '',
            minDuration: parseInt(document.getElementById('min-duration')?.value ?? 600),
            useTor: document.getElementById('use-tor')?.checked || false,
            enabledEngines: engines,
            engineSelectionSet: true
        };

        savePreferences(newPrefs);
        setTheme(newPrefs.theme);
        mirrorPreferencesToCookies(newPrefs);

        showNotification('Preferences saved!', 'success');
    });
}

// Mirrors the two server-authoritative preferences (IDEA.md "Search Settings":
// resultsPerPage, openNewTab) into their cookies so the server can decide
// pagination/link-target for both this JS client and any no-JS client that
// later loads the same browser profile. Same pattern as the theme cookie
// above (setTheme) — cookie name/values match resultsPerPageCookieName /
// openNewTabCookieName in src/server/handler/handlers.go.
function mirrorPreferencesToCookies(prefs) {
    var maxAge = 31536000;
    var secure = window.location.protocol === 'https:' ? '; Secure' : '';
    // Engine selection is a client preference too. Store each enabled engine
    // as a small cookie so it survives reloads and is available to the
    // server-rendered preferences page's JavaScript enhancement.
    if (Array.isArray(prefs.enabledEngines)) {
        document.cookie.split(';').forEach(function(cookie) {
            var name = cookie.split('=')[0].trim();
            if (/^vidveil_pref_engine_[a-z0-9_]+$/.test(name)) {
                document.cookie = name + '=; path=/; max-age=0; SameSite=Lax' + secure;
            }
        });
        var engines = prefs.enabledEngines.filter(function(engine) {
            return /^[a-z0-9_]{1,48}$/.test(engine);
        }).sort();
        document.cookie = 'vidveil_pref_engines=' + (engines.length ? engines.join('.') : 'none') + '; path=/; max-age=' + maxAge + '; SameSite=Lax' + secure;
        document.cookie = 'vidveil_pref_engines_selected=1; path=/; max-age=' + maxAge + '; SameSite=Lax' + secure;
    }
    Object.keys(prefs).forEach(function(key) {
        if (key === 'theme' || key === 'enabledEngines' || key === 'engines') return;
        var value = prefs[key];
        if (typeof value === 'boolean') value = value ? '1' : '0';
        if (value === '') value = 'any';
        value = String(value);
        if (!/^[A-Za-z0-9_.-]{1,64}$/.test(value)) return;
        document.cookie = preferenceCookieName(key) + '=' + encodeURIComponent(value) + '; path=/; max-age=' + maxAge + '; SameSite=Lax' + secure;
    });
}

// ============================================================================
// Notifications
// ============================================================================
function showNotification(message, type = 'info') {
    // Remove existing notifications
    document.querySelectorAll('.notification').forEach(n => n.remove());

    // Create notification element - styles are in common.css per AI.md PART 16
    const notification = document.createElement('div');
    notification.className = `notification notification-${type}`;
    notification.textContent = message;

    document.body.appendChild(notification);

    setTimeout(() => {
        notification.classList.add('notification-slide-out');
        setTimeout(() => notification.remove(), 300);
    }, 3000);
}

// ============================================================================
// API Helpers
// ============================================================================
function apiURL(path) {
    var meta = document.querySelector('meta[name="api-base"]');
    var base = meta && meta.content ? meta.content.replace(/\/$/, '') : '/api/v1';
    return base + (path.charAt(0) === '/' ? path : '/' + path);
}

// Read the csrf_token cookie for the CSRF double-submit pattern (AI.md PART 16)
function getCsrfToken() {
    var match = document.cookie.match(/(?:^|;\s*)csrf_token=([^;]*)/);
    return match ? decodeURIComponent(match[1]) : '';
}

async function fetchAPI(endpoint, options = {}) {
    try {
        var method = (options.method || 'GET').toUpperCase();
        // Add X-CSRF-Token header on non-GET/HEAD/OPTIONS requests (AI.md PART 16 CSRF)
        var csrfHeaders = {};
        if (method !== 'GET' && method !== 'HEAD' && method !== 'OPTIONS') {
            csrfHeaders['X-CSRF-Token'] = getCsrfToken();
        }
        const requestOptions = {
            ...options,
            headers: {
                'Content-Type': 'application/json',
                ...csrfHeaders,
                ...options.headers
            }
        };
        var apiPath = endpoint.replace(/^\/v1(?=\/|$)/, '');
        let response = await fetch(apiURL(apiPath), requestOptions);

        if (!response.ok) {
            if (!response.ok) throw new Error(`API error: ${response.status}`);
        }

        const payload = await response.json();
        return payload && payload.ok === true && Object.prototype.hasOwnProperty.call(payload, 'data') ? payload.data : payload;
    } catch (error) {
        console.error('API request failed:', error);
        throw error;
    }
}

async function getEngineCount() {
    try {
        const data = await fetchAPI('/engines');
        return data.engines?.length || 43;
    } catch {
        return 43; // Default fallback
    }
}

// ============================================================================
// Initialize
// ============================================================================
document.addEventListener('DOMContentLoaded', async function() {
    document.querySelectorAll('[data-copy-owner-token]').forEach(function(button) {
        button.addEventListener('click', async function() {
            var token = button.closest('[data-token-card]')?.querySelector('[data-owner-token-value]');
            var status = button.parentElement?.querySelector('[role="status"]');
            if (!token || !status) return;
            try {
                if (navigator.clipboard && window.isSecureContext) {
                    await navigator.clipboard.writeText(token.textContent);
                } else {
                    var selection = window.getSelection();
                    var range = document.createRange();
                    range.selectNodeContents(token);
                    selection.removeAllRanges();
                    selection.addRange(range);
                    if (!document.execCommand('copy')) throw new Error('copy failed');
                    selection.removeAllRanges();
                }
                status.textContent = button.dataset.copySuccess;
            } catch (error) {
                status.textContent = button.dataset.copyFailed;
            }
        });
    });

    // Set theme
    setTheme(getTheme());

    // Setup theme selector if present. The preferences page manages its own
    // #theme select (live preview + persist on save), so skip binding there to
    // avoid a duplicate change listener that would persist before the user saves.
    const themeSelect = document.getElementById('theme');
    if (themeSelect && !document.getElementById('preferences-form')) {
        themeSelect.value = getTheme();
        themeSelect.addEventListener('change', function() {
            setTheme(this.value);
        });
    }

    // Lazy loading uses native loading="lazy" attribute - no JS setup needed

    // Setup keyboard shortcuts
    setupKeyboardShortcuts();

    // Setup preferences form
    setupPreferencesForm();

    // Update engine count on home page
    const engineCountEl = document.getElementById('engine-count');
    if (engineCountEl) {
        const count = await getEngineCount();
        engineCountEl.textContent = count;
    }

    // Animation styles are now in common.css per AI.md PART 16

    // Initialize home page features
    initHomePage();

    // Initialize search page features
    initSearchPage();
});

// ============================================================================
// Shared UI Helpers - AI.md PART 16
// ============================================================================

// Toast notification system per AI.md PART 16: max 5 stacked, configured auto-dismiss
// durations come from server-rendered body data attributes; Error never auto-dismisses,
// pause-on-hover, Escape dismisses the topmost toast.
var toastData = document.body.dataset;
var toastDuration = Number.parseInt(toastData.toastDuration, 10);
var toastWarningDuration = Number.parseInt(toastData.toastWarningDuration, 10);
if (!Number.isFinite(toastDuration) || toastDuration < 0) toastDuration = 3;
if (!Number.isFinite(toastWarningDuration) || toastWarningDuration < 0) toastWarningDuration = 5;
var TOAST_DISMISS_MS = { success: toastDuration * 1000, info: toastDuration * 1000, warning: toastWarningDuration * 1000, error: 0 };
var TOAST_ICONS = { success: '✓', error: '✗', warning: '⚠', info: 'ℹ' };
var toastCounter = 0;

function showToast(message, type) {
    type = type || 'info';
    var container = document.getElementById('toast-container');
    if (!container) return null;
    // Max 5 stacked — drop the oldest to make room
    while (container.children.length >= 5) {
        container.removeChild(container.firstChild);
    }
    var i18n = getAppI18n();
    var dismissMs = TOAST_DISMISS_MS[type] !== undefined ? TOAST_DISMISS_MS[type] : 3000;
    var toast = document.createElement('div');
    toast.className = 'toast toast-' + type;
    toast.id = 'toast-' + (++toastCounter);
    // Errors and warnings interrupt; success/info announce politely (PART 30)
    if (type === 'error' || type === 'warning') {
        toast.setAttribute('role', 'alert');
        toast.setAttribute('aria-live', 'assertive');
    } else {
        toast.setAttribute('role', 'status');
        toast.setAttribute('aria-live', 'polite');
    }
    // Build via DOM methods so message text can never inject HTML
    var iconSpan = document.createElement('span');
    iconSpan.className = 'toast-icon';
    iconSpan.setAttribute('aria-hidden', 'true');
    iconSpan.textContent = TOAST_ICONS[type] || TOAST_ICONS.info;
    var msgSpan = document.createElement('span');
    msgSpan.className = 'toast-message';
    msgSpan.textContent = message;
    var closeBtn = document.createElement('button');
    closeBtn.type = 'button';
    closeBtn.className = 'toast-close';
    closeBtn.setAttribute('data-action', 'close-toast');
    closeBtn.setAttribute('aria-label', i18n.close || '');
    closeBtn.innerHTML = '&times;';
    toast.appendChild(iconSpan);
    toast.appendChild(msgSpan);
    toast.appendChild(closeBtn);
    // Countdown bar; CSS pauses its animation on hover, JS syncs the timer
    if (dismissMs > 0) {
        var progress = document.createElement('div');
        progress.className = 'toast-progress';
        toast.appendChild(progress);
    }
    container.appendChild(toast);
    setTimeout(function() { toast.classList.add('is-active'); }, 10);
    // Clicking anywhere on the toast dismisses it per AI.md PART 16
    toast.addEventListener('click', function() { dismissToast(toast); });
    if (dismissMs > 0) {
        var dismissTimer = setTimeout(function() { dismissToast(toast); }, dismissMs);
        // Pause auto-dismiss while hovered, restart on leave
        toast.addEventListener('mouseenter', function() { clearTimeout(dismissTimer); });
        toast.addEventListener('mouseleave', function() {
            dismissTimer = setTimeout(function() { dismissToast(toast); }, dismissMs);
        });
    }
    return toast.id;
}

// Accepts a toast element or the id returned by showToast()
function dismissToast(toast) {
    if (typeof toast === 'string') toast = document.getElementById(toast);
    if (!toast) return;
    toast.classList.remove('is-active');
    setTimeout(function() { toast.remove(); }, 300);
}

function dismissAllToasts() {
    var container = document.getElementById('toast-container');
    if (!container) return;
    Array.prototype.slice.call(container.children).forEach(dismissToast);
}

// Escape dismisses the topmost (newest) toast per AI.md PART 16
document.addEventListener('keydown', function(e) {
    if (e.key === 'Escape') {
        var toastContainer = document.getElementById('toast-container');
        if (toastContainer && toastContainer.lastElementChild) {
            dismissToast(toastContainer.lastElementChild);
        }
    }
});

function showSuccess(msg) { showToast(msg, 'success'); }
function showError(msg) { showToast(msg, 'error'); }
function showWarning(msg) { showToast(msg, 'warning'); }
function showInfo(msg) { showToast(msg, 'info'); }

// Reads the #app-i18n data island rendered by partial/public/head.tmpl on every page.
function getAppI18n() {
    var el = document.getElementById('app-i18n');
    if (!el) return {};
    try {
        return JSON.parse(el.textContent || '{}');
    } catch (e) {
        return {};
    }
}

// Body scroll lock while a modal is open per AI.md PART 16 "Modals".
// The dialog 'close' event does not bubble, so the release listener is
// registered in the capture phase on document.
function lockBodyScroll() {
    document.body.classList.add('modal-open');
}

function unlockBodyScroll() {
    if (!document.querySelector('dialog[open]')) {
        document.body.classList.remove('modal-open');
    }
}

document.addEventListener('close', function(e) {
    if (e.target && e.target.tagName === 'DIALOG') unlockBodyScroll();
}, true);

// Confirmation modal per AI.md PART 16 & PART 31 (A11Y)
var confirmModalCounter = 0;
function showConfirm(message, onConfirm, onCancel) {
    var id = 'confirm-modal-' + (++confirmModalCounter);
    var i18n = getAppI18n();
    var modal = document.createElement('dialog');
    // Native dialogs use the top layer and must not inherit the legacy
    // overlay class, whose hidden state is controlled by `.modal.show`.
    modal.className = 'modal-dialog confirm-modal';
    modal.setAttribute('role', 'dialog');
    modal.setAttribute('aria-modal', 'true');
    modal.setAttribute('aria-labelledby', id + '-title');
    modal.setAttribute('aria-describedby', id + '-desc');
    modal.innerHTML = '<div class="modal-header">' +
        '<h3 class="modal-title" id="' + id + '-title"></h3>' +
        '<button type="button" class="modal-close"></button>' +
        '</div>' +
        '<div class="modal-body"><p id="' + id + '-desc"></p></div>' +
        '<div class="modal-footer">' +
        '<button type="button" class="btn btn-secondary cancel-btn"></button>' +
        '<button type="button" class="btn btn-primary confirm-btn"></button>' +
        '</div>';
    // Labels set via textContent/aria-label so they can never inject HTML
    modal.querySelector('.modal-title').textContent = i18n.modalConfirmTitle || '';
    modal.querySelector('.modal-close').setAttribute('aria-label', i18n.close || '');
    modal.querySelector('.modal-close').textContent = '×';
    modal.querySelector('.cancel-btn').textContent = i18n.cancel || '';
    modal.querySelector('.confirm-btn').textContent = i18n.confirm || '';
    // Message set via textContent so it can never inject HTML
    modal.querySelector('#' + id + '-desc').textContent = message;
    document.body.appendChild(modal);
    var triggerElement = document.activeElement;
    modal.showModal();
    lockBodyScroll();
    // Focus on confirm button per PART 31 (first focusable element)
    modal.querySelector('.confirm-btn').focus();

    function closeModal(callback) {
        modal.close();
        modal.remove();
        unlockBodyScroll();
        // Return focus to trigger element per PART 31
        if (triggerElement && triggerElement.focus) {
            triggerElement.focus();
        }
        if (callback) callback();
    }

    modal.querySelector('.modal-close').onclick = function() { closeModal(onCancel); };
    modal.querySelector('.cancel-btn').onclick = function() { closeModal(onCancel); };
    modal.querySelector('.confirm-btn').onclick = function() { closeModal(onConfirm); };
    modal.addEventListener('cancel', function() { closeModal(onCancel); });
    // Backdrop click closes the dialog per AI.md PART 16 — the ::backdrop is
    // part of the <dialog> element itself, so a click whose target is the
    // dialog (not its content) landed outside the modal box.
    modal.addEventListener('click', function(e) {
        if (e.target === modal) closeModal(onCancel);
    });
}

// ============================================================================
// Download Privacy Warning (IDEA.md: one-time warning for direct downloads)
// ============================================================================
var DOWNLOAD_WARNING_KEY = 'vidveil_download_warning_dismissed';

function isDownloadWarningDismissed() {
    try {
        return localStorage.getItem(DOWNLOAD_WARNING_KEY) === 'true';
    } catch (e) {
        return false;
    }
}

function dismissDownloadWarning() {
    try {
        localStorage.setItem(DOWNLOAD_WARNING_KEY, 'true');
    } catch (e) {}
}

function handleDownloadClick(event, downloadUrl) {
    if (isDownloadWarningDismissed()) {
        return true; // Allow navigation
    }
    event.preventDefault();
    event.stopPropagation();
    showConfirm(
        'Downloads connect directly to the source site, which exposes your IP address. ' +
        'Consider using a VPN or Tor Browser for privacy. This warning will not be shown again.',
        function() {
            dismissDownloadWarning();
            window.open(downloadUrl, '_blank', 'noopener,noreferrer');
        }
    );
    return false;
}

// ============================================================================
// Favorites are server-owned resources. The owner cookie authorizes browser
// forms; browser enhancements use the same-origin page route and HttpOnly
// owner cookie rather than exposing bearer credentials to JavaScript.
// ============================================================================
(function() {
    'use strict';
    var cache = null;
    var loadPromise = null;
    function normalize(list) {
        var i18n = getAppI18n();
        return (list || []).map(function(f) {
            return {
                id: f.id,
                url: f.url,
                title: f.title || i18n.searchCardUntitled || 'Untitled',
                thumbnail: f.thumbnail || '',
                preview_url: f.preview_url || '',
                source: f.source || ''
            };
        });
    }

    function loadFromDataIsland() {
        var el = document.getElementById('favorites-data');
        if (!el) {
            return null;
        }
        try {
            return normalize(JSON.parse(el.textContent || '[]'));
        } catch (e) {
            return null;
        }
    }

    function webFavoritesRequest(method, fields) {
        var body = new URLSearchParams(fields || {});
        var headers = {'Accept': 'application/json'};
        var csrf = getCsrfToken();
        if (csrf) {
            headers['X-CSRF-Token'] = csrf;
            body.set('csrf_token', csrf);
        }
        return fetch('/favorites', {
            method: method,
            credentials: 'same-origin',
            headers: headers,
            body: method === 'GET' ? undefined : body
        }).then(function(response) {
            if (!response.ok) {
                throw new Error('Favorites request failed: ' + response.status);
            }
            return response.json();
        }).then(function(payload) {
            if (!payload || payload.ok !== true) {
                throw new Error('Favorites request returned an invalid response');
            }
            return payload.data || {};
        });
    }

    function refresh() {
        loadPromise = webFavoritesRequest('GET').then(function(data) {
            cache = normalize(data.favorites);
            return cache;
        }).catch(function() {
            cache = cache || [];
            return cache;
        });
        return loadPromise;
    }

    function ensureLoaded() {
        if (cache) {
            return Promise.resolve(cache);
        }
        var island = loadFromDataIsland();
        if (island) {
            cache = island;
            return Promise.resolve(cache);
        }
        if (loadPromise) {
            return loadPromise;
        }
        return refresh();
    }

    function isFavorite(url) {
        return !!(cache && cache.some(function(f) { return f.url === url; }));
    }

    function findByUrl(url) {
        return cache ? cache.find(function(f) { return f.url === url; }) : null;
    }

    function add(video) {
        var i18n = getAppI18n();
        var fields = {
            url: video.url,
            title: video.title || i18n.searchCardUntitled || 'Untitled',
            description: video.description || '',
            thumbnail: video.thumbnail || '',
            preview_url: video.preview_url || '',
            source: video.source || ''
        };
        // Browser mutations use the same-origin page route so the server sets
        // and reads the HttpOnly owner cookie. /api/** stays Bearer-only.
        return webFavoritesRequest('POST', fields).then(function() {
            return refresh();
        });
    }

    function removeByUrl(url) {
        var existing = findByUrl(url);
        if (!existing) {
            return Promise.resolve();
        }
        return webFavoritesRequest('POST', {_method: 'DELETE', id: String(existing.id)}).then(function() {
            return refresh();
        });
    }

    function removeById(id) {
        return webFavoritesRequest('POST', {_method: 'DELETE', id: String(id)}).then(function() {
            return refresh();
        });
    }

    function clear() {
        return webFavoritesRequest('POST', {_method: 'DELETE'}).then(function() {
            return refresh();
        });
    }

    function toggle(video) {
        if (isFavorite(video.url)) {
            return removeByUrl(video.url).then(function() { return false; });
        }
        return add(video).then(function() { return true; });
    }

    // Export to Vidveil namespace
    window.Vidveil = window.Vidveil || {};
    window.Vidveil.Favorites = {
        ensureLoaded: ensureLoaded,
        isFavorite: isFavorite,
        toggle: toggle,
        add: add,
        removeByUrl: removeByUrl,
        removeById: removeById,
        clear: clear,
        refresh: refresh
    };

    document.addEventListener('DOMContentLoaded', function() {
        // The favorites page already contains the authoritative server
        // rendering. Hydrate the client cache from its data island without
        // rebuilding the cards; JavaScript should not be able to blank a
        // working no-JS page during initial load.
        var island = loadFromDataIsland();
        if (island) {
            cache = island;
            return;
        }
        ensureLoaded().then(function(list) {
            if (typeof window.renderFavoritesGrid === 'function') {
                window.renderFavoritesGrid(list);
            }
        });
    });
})();

// ============================================================================
// Autocomplete System - Reusable for all search inputs
// ============================================================================
(function() {
    'use strict';

    // Track all active autocomplete instances for global click handling
    var autocompleteInstances = [];

    // Create autocomplete for a search input
    function setupAutocomplete(inputId, dropdownId) {
        var input = document.getElementById(inputId);
        var dropdown = document.getElementById(dropdownId);
        if (!input || !dropdown) return null;

        var state = {
            input: input,
            dropdown: dropdown,
            selectedIndex: -1,
            suggestions: [],
            suggestionType: 'search',
            // Trailing phrase the autocomplete API says a selection replaces
            replaceToken: '',
            debounceTimer: null
        };

        function show() {
            dropdown.classList.add('visible');
            dropdown.hidden = false;
        }

        function hide() {
            dropdown.classList.remove('visible');
            dropdown.hidden = true;
            state.selectedIndex = -1;
        }

        function render() {
            if (state.suggestions.length === 0) {
                hide();
                return;
            }
            var html = state.suggestions.map(function(s, i) {
                var cls = 'autocomplete-item' + (i === state.selectedIndex ? ' selected' : '');
                if (state.suggestionType === 'bang' || state.suggestionType === 'bang_start') {
                    // Bang suggestions (engine shortcuts)
                    return '<div class="' + cls + '" data-index="' + i + '" role="option">' +
                           '<svg class="autocomplete-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M13 2L3 14h9l-1 8 10-12h-9l1-8z"/></svg>' +
                           '<span class="bang-code">' + escapeHtmlUtil(s.short_code || s.Bang || '') + '</span>' +
                           '<span class="bang-name">' + escapeHtmlUtil(s.display_name || s.EngineName || '') + '</span>' +
                           '</div>';
                } else {
                    // Search or performer suggestions
                    var term = s.term || s.Term || s;
                    var suggType = s.type || 'search';
                    var icon = '';
                    var typeLabel = '';

                    if (suggType === 'performer') {
                        // Performer icon (person silhouette)
                        icon = '<svg class="autocomplete-icon autocomplete-icon--performer" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M20 21v-2a4 4 0 0 0-4-4H8a4 4 0 0 0-4 4v2"/><circle cx="12" cy="7" r="4"/></svg>';
                        typeLabel = '<span class="suggestion-type suggestion-type--performer">performer</span>';
                    } else {
                        // Search icon (magnifying glass)
                        icon = '<svg class="autocomplete-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><circle cx="11" cy="11" r="8"/><path d="M21 21l-4.35-4.35"/></svg>';
                        typeLabel = '';
                    }

                    return '<div class="' + cls + '" data-index="' + i + '" role="option">' +
                           icon +
                           '<span class="search-term">' + escapeHtmlUtil(term) + '</span>' +
                           typeLabel +
                           '</div>';
                }
            }).join('');
            dropdown.innerHTML = html;
            show();
        }

        function select(index) {
            if (index < 0 || index >= state.suggestions.length) return;
            var s = state.suggestions[index];
            var val = input.value;
            var words = val.split(/\s+/);

            if (state.suggestionType === 'bang' || state.suggestionType === 'bang_start') {
                var bangCode = s.short_code || s.Bang || '';
                for (var i = words.length - 1; i >= 0; i--) {
                    if (words[i].startsWith('!')) {
                        words[i] = bangCode;
                        break;
                    }
                }
                if (val.trim().startsWith('!') && words.length === 1) {
                    words[0] = bangCode + ' ';
                }
                input.value = words.join(' ');
            } else {
                var term = s.term || s.Term || s;
                // Prefer the server's `replace` field: it names the exact
                // trailing phrase the suggestion should substitute (e.g. the
                // whole "@mia kh" for a multi-word performer name), so the
                // suggestion replaces instead of appending.
                var rep = state.replaceToken;
                if (rep && val.toLowerCase().endsWith(rep.toLowerCase())) {
                    input.value = val.slice(0, val.length - rep.length) + term;
                } else if (words.length <= 1) {
                    input.value = term;
                } else {
                    words[words.length - 1] = term;
                    input.value = words.join(' ');
                }
            }
            hide();
            input.focus();
        }

        function fetch_suggestions() {
            var q = input.value;
            if (!q || q.length < 2) {
                hide();
                return;
            }

            fetch(apiURL('/bangs/autocomplete?q=' + encodeURIComponent(q)))
                .then(function(r) { return r.json(); })
                .then(function(data) {
                    var payload = data && data.data;
                    if (data.ok && payload && payload.suggestions && payload.suggestions.length > 0) {
                        state.suggestions = payload.suggestions;
                        state.suggestionType = payload.type || 'search';
                        // Trailing phrase the API says a selection should replace
                        state.replaceToken = payload.replace || '';
                        state.selectedIndex = -1;
                        render();
                    } else {
                        hide();
                    }
                })
                .catch(function() { hide(); });
        }

        // Event listeners
        input.addEventListener('input', function() {
            clearTimeout(state.debounceTimer);
            state.debounceTimer = setTimeout(fetch_suggestions, 150);
        });

        input.addEventListener('keydown', function(e) {
            if (!dropdown.classList.contains('visible')) return;

            if (e.key === 'ArrowDown') {
                e.preventDefault();
                state.selectedIndex = Math.min(state.selectedIndex + 1, state.suggestions.length - 1);
                render();
            } else if (e.key === 'ArrowUp') {
                e.preventDefault();
                state.selectedIndex = Math.max(state.selectedIndex - 1, 0);
                render();
            } else if (e.key === 'Enter' && state.selectedIndex >= 0) {
                e.preventDefault();
                select(state.selectedIndex);
            } else if (e.key === 'Escape') {
                hide();
            } else if (e.key === 'Tab' && state.selectedIndex >= 0) {
                e.preventDefault();
                select(state.selectedIndex);
            }
        });

        input.addEventListener('focus', function() {
            if (state.suggestions.length > 0) {
                render();
            }
        });

        dropdown.addEventListener('click', function(e) {
            var item = e.target.closest('.autocomplete-item');
            if (item) {
                select(parseInt(item.dataset.index, 10));
            }
        });

        autocompleteInstances.push({ hide: hide, input: input });
        return { hide: hide, fetch: fetch_suggestions };
    }

    // Global click handler to hide all dropdowns
    document.addEventListener('click', function(e) {
        if (!e.target.closest('.search-wrapper')) {
            autocompleteInstances.forEach(function(inst) { inst.hide(); });
        }
    });

    // Export for use by other modules
    window.setupAutocomplete = setupAutocomplete;
    window.hideAllAutocomplete = function() {
        autocompleteInstances.forEach(function(inst) { inst.hide(); });
    };
})();

// ============================================================================
// Home Page Functions
// ============================================================================
(function() {
    'use strict';

    var homeHistoryDiv = null;
    var homeAutocomplete = null;

    function initHomePage() {
        var homeInput = document.getElementById('search-input');
        homeHistoryDiv = document.querySelector('[data-home-history]');

        if (!homeInput) return; // Not on home page

        // Setup autocomplete for home search
        homeAutocomplete = setupAutocomplete('search-input', 'autocomplete-dropdown');

        // Render history on page load
        renderHomeSearchHistory();
    }

    function handleSearchSubmit(form) {
        // Hide all autocomplete dropdowns
        if (window.hideAllAutocomplete) window.hideAllAutocomplete();

        // Save to history
        var query = form.querySelector('input[name="q"]');
        if (query && query.value) {
            saveHomeSearchToHistory(query.value);
        }

        // Note: the engine tier <select name="engines"> (home page filters
        // panel) is now a DOM descendant of this form - see index.tmpl -
        // so it submits natively with the query. No manual hidden-field
        // copy needed (and copying it here would duplicate the param).

        return true;
    }

    function getHomeSearchHistory() {
        try {
            var history = JSON.parse(localStorage.getItem('vidveil_history') || '[]');
            // Auto-clear old entries based on preference
            var prefs = getPreferences();
            var autoClear = parseInt(prefs.autoClearHistory) || 0;
            if (autoClear > 0) {
                var cutoff = Date.now() - (autoClear * 86400000);
                var filtered = history.filter(function(h) { return h.timestamp >= cutoff; });
                if (filtered.length !== history.length) {
                    localStorage.setItem('vidveil_history', JSON.stringify(filtered));
                }
                return filtered;
            }
            return history;
        } catch (e) {
            return [];
        }
    }

    function saveHomeSearchToHistory(query) {
        if (!query || query.trim().length < 2) return;
        query = query.trim(); // Strip whitespace per AI.md
        var history = getHomeSearchHistory();

        // Remove duplicate if exists (case-insensitive per AI.md)
        var queryLower = query.toLowerCase();
        history = history.filter(function(h) { return h.query.toLowerCase().trim() !== queryLower; });

        // Add to front
        history.unshift({ query: query, timestamp: Date.now() });

        // Respect maxHistory preference (0 = unlimited)
        var prefs = getPreferences();
        var maxHist = parseInt(prefs.maxHistory) || 0;
        if (maxHist > 0 && history.length > maxHist) history = history.slice(0, maxHist);
        else if (maxHist === 0 && history.length > 200) history = history.slice(0, 200); // hard cap

        try {
            localStorage.setItem('vidveil_history', JSON.stringify(history));
        } catch (e) {}
    }

    function removeFromHomeHistory(query) {
        var history = getHomeSearchHistory();
        history = history.filter(function(h) { return h.query !== query; });
        try {
            localStorage.setItem('vidveil_history', JSON.stringify(history));
        } catch (e) {}
        renderHomeSearchHistory();
    }

    function clearHomeSearchHistory() {
        try {
            localStorage.removeItem('vidveil_history');
        } catch (e) {}
        renderHomeSearchHistory();
    }

    function formatTimeAgo(timestamp) {
        var seconds = Math.floor((Date.now() - timestamp) / 1000);
        var i18n = getAppI18n();
        if (seconds < 60) return i18n.timeNow || '';
        var minutes = Math.floor(seconds / 60);
        if (minutes < 60) return (i18n.timeMinutes || '').replace('{count}', minutes);
        var hours = Math.floor(minutes / 60);
        if (hours < 24) return (i18n.timeHours || '').replace('{count}', hours);
        var days = Math.floor(hours / 24);
        if (days < 7) return (i18n.timeDays || '').replace('{count}', days);
        return new Date(timestamp).toLocaleDateString();
    }

    function renderHomeSearchHistory() {
        if (!homeHistoryDiv) return;

        var history = getHomeSearchHistory();
        if (history.length === 0) {
            homeHistoryDiv.innerHTML = '';
            homeHistoryDiv.style.display = 'none';
            return;
        }

        // Deduplicate history (case-insensitive) per AI.md
        var seen = {};
        var deduped = [];
        history.forEach(function(item) {
            var key = item.query.toLowerCase().trim();
            if (!seen[key]) {
                seen[key] = true;
                deduped.push(item);
            }
        });
        history = deduped;

        var i18n = getAppI18n();
        var historyLabel = escapeHtmlUtil(i18n.recentSearches || '');
        var clearLabel = escapeHtmlUtil(i18n.clearHistory || '');
        var deleteLabel = escapeHtmlUtil(i18n.deleteItem || '');
        var html = '<div class="history-header"><span class="history-label">' + historyLabel + '</span><button type="button" data-action="home-clear-history" class="history-clear" aria-label="' + clearLabel + '">' + clearLabel + '</button></div>';
        html += '<div class="history-items">';

        history.slice(0, 8).forEach(function(item) {
            html += '<div class="history-item">';
            html += '<a href="/search?q=' + encodeURIComponent(item.query) + '" class="history-link" data-action="search-spinner">' + escapeHtmlUtil(item.query) + '</a>';
            html += '<span class="history-time">' + formatTimeAgo(item.timestamp) + '</span>';
            html += '<button type="button" data-action="home-remove-history" data-query="' + escapeHtmlUtil(item.query) + '" class="history-remove" aria-label="' + deleteLabel + '">×</button>';
            html += '</div>';
        });

        html += '</div>';
        homeHistoryDiv.innerHTML = html;
        homeHistoryDiv.style.display = 'block';
    }

    // Show spinner when clicking search history link
    function showSearchSpinner(link, event) {
        // Change link text to spinner
        link.innerHTML = '<span class="btn-spinner"></span> ' + getAppI18n().searchSearching;
        link.classList.add('searching');
        // Allow navigation to continue
        return true;
    }

    window.showSearchSpinner = showSearchSpinner;

    // Export history to JSON file
    function exportHistory() {
        var data = JSON.stringify(getHomeSearchHistory(), null, 2);
        var blob = new Blob([data], {type: 'application/json'});
        var url = URL.createObjectURL(blob);
        var a = document.createElement('a');
        a.href = url;
        a.download = 'vidveil-history.json';
        document.body.appendChild(a);
        a.click();
        document.body.removeChild(a);
        URL.revokeObjectURL(url);
        showSuccess('History exported');
    }

    // Import history from JSON file
    function importHistory(file) {
        var reader = new FileReader();
        reader.onload = function(e) {
            try {
                var imported = JSON.parse(e.target.result);
                if (Array.isArray(imported)) {
                    localStorage.setItem('vidveil_history', JSON.stringify(imported));
                    showSuccess('History imported (' + imported.length + ' items)');
                    renderHomeSearchHistory();
                } else {
                    showError('Invalid file format');
                }
            } catch (err) {
                showError('Failed to parse file');
            }
        };
        reader.readAsText(file);
    }

    // Export home functions
    window.initHomePage = initHomePage;
    window.handleSearchSubmit = handleSearchSubmit;
    window.Vidveil = window.Vidveil || {};
    window.Vidveil.Home = {
        clearHistory: clearHomeSearchHistory,
        removeFromHistory: removeFromHomeHistory,
        saveToHistory: saveHomeSearchToHistory,
        getHistory: getHomeSearchHistory,
        exportHistory: exportHistory,
        importHistory: importHistory
    };
    window.clearSearchHistory = clearHomeSearchHistory;
    window.removeFromHistory = removeFromHomeHistory;
})();

// ============================================================================
// Search Page Functions
// ============================================================================
(function() {
    'use strict';

    var searchQuery = '';
    var RESULTS_PER_BATCH = 20;
    var allResults = [];
    var totalResults = 0;
    var resultCountFormats = [];
    var displayedCount = 0;
    // True while a refetchSearchResults() background update is in flight and
    // the still-visible #video-grid content is the OLD (pre-refetch) result
    // set. The grid is only wiped once new data actually arrives (AI.md PART
    // 16: "JS enhances only, never enables" - the old, already-correct
    // server-rendered results stay usable the whole time, same as a real
    // page navigation leaves the old page intact until the new one is ready).
    var pendingGridSwap = false;
    var isSearching = true;
    // Tracks the in-flight SSE connection (initial stream or infinite-scroll
    // page fetch) so it can be closed on pagehide. An open EventSource is a
    // known bfcache blocker (Chrome/Firefox): leaving it open forces a full
    // network reload instead of an instant snapshot restore on browser
    // back/forward, which is what made the back button "reload results" or
    // transiently show "no results found" mid-refetch.
    var activeEventSource = null;
    var enginesCompleted = 0;
    // Live tracker, used only while streaming (isSearching)
    var enginesWithResults = new Set();
    // Total engines queried, from the SSE 'done' payload
    var enginesTotal = 0;
    // Authoritative final count, from the SSE 'done' payload
    var enginesWithResultsFinal = null;
    var sourcesSet = new Set();
    var searchCurrentDurationFilter = '';
    var searchCurrentQualityFilter = '';
    var searchCurrentSourceFilters = new Set(); // Multiple sources allowed
    var searchCurrentSort = '';
    var searchPreviewFirst = false; // Sort priority, not exclusive filter
    var isTouchDevice = 'ontouchstart' in window || navigator.maxTouchPoints > 0;
    var currentPage = 1;
    var isLoadingMore = false;
    var hasMoreResults = true;
    var infiniteScrollObserver = null;
    // Opaque per-search session token, generated once per new search and sent
    // as a passthrough query param on every page request (initial + infinite
    // scroll + fallback) so the server can dedup results across pages.
    var searchSessionID = '';

    // Preferences loaded from storage
    var userPrefs = {};

    // Note: Deduplication is handled server-side in manager.go, scoped per
    // searchSessionID (see SessionDedupStore). The client performs NO dedup
    // logic itself — it only generates and forwards the opaque session token.
    // AND-based term filtering with synonym expansion is also handled server-side
    // in manager.go using taxonomy.go. Search filters and ordering are always
    // applied by the server; the client forwards preference values and renders
    // the returned results.

    // Generates a random opaque session token for the current search.
    // Uses crypto.randomUUID() where available, falling back to Math.random()
    // for older browsers (progressive enhancement — dedup simply narrows to
    // per-request scope if the token is empty, per server contract).
    function generateSearchSessionID() {
        if (window.crypto && typeof window.crypto.randomUUID === 'function') {
            return window.crypto.randomUUID();
        }
        return 'xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx'.replace(/x/g, function() {
            return Math.floor(Math.random() * 16).toString(16);
        });
    }

    function formatResultNumber(count, displayText) {
        if (!Number.isInteger(count) || count < 0) count = allResults.length;
        if (typeof displayText === 'string' && displayText !== '') {
            resultCountFormats[count] = displayText;
        }
        var formatted = resultCountFormats[count];
        if (typeof formatted !== 'string') formatted = formatFallbackNumber(count);
        return formatted;
    }

    function formatResultCount(count, displayText) {
        return fmtI18n(getSearchI18n().resultsCount, formatResultNumber(count, displayText));
    }

    function formatFallbackNumber(value) {
        var locale = document.documentElement.lang || undefined;
        try {
            return new Intl.NumberFormat(locale).format(value);
        } catch (e) {
            return String(value);
        }
    }

    function formatSearchNumber(value) {
        if (!Number.isInteger(value) || value < 0) return String(value);
        var formatted = resultCountFormats[value];
        return typeof formatted === 'string' ? formatted : formatFallbackNumber(value);
    }

    function initSearchPage() {
        var searchMeta = document.getElementById('search-meta');
        if (!searchMeta) return; // Not on search page

        var initialSearchI18n = getSearchI18n();
        resultCountFormats = Array.isArray(initialSearchI18n.resultCountFormats) ? initialSearchI18n.resultCountFormats.slice() : [];
        var initialTotal = Number(searchMeta.dataset.totalResults);
        totalResults = Number.isInteger(initialTotal) && initialTotal >= 0 ? initialTotal : 0;
        var initialPage = Number(searchMeta.dataset.page);
        currentPage = Number.isInteger(initialPage) && initialPage > 0 ? initialPage : 1;
        hasMoreResults = searchMeta.dataset.hasMore === 'true';

        var sourceCheckboxes = Array.from(document.querySelectorAll('#source-options input[type="checkbox"][name="engines"]'));
        var selectedSources = sourceCheckboxes.filter(function(checkbox) { return checkbox.checked; }).map(function(checkbox) { return checkbox.value; });
        var allSourcesCheckbox = document.getElementById('source-all');
        if (sourceCheckboxes.length > 0 && selectedSources.length === 0 && allSourcesCheckbox && !allSourcesCheckbox.checked) {
            searchCurrentSourceFilters = new Set(['__none__']);
        } else if (sourceCheckboxes.length > 0 && selectedSources.length < sourceCheckboxes.length) {
            searchCurrentSourceFilters = new Set(selectedSources);
        }

        // Initialize autocomplete for results page search
        setupAutocomplete('results-search-input', 'autocomplete-dropdown-results');

        searchQuery = searchMeta.dataset.query || new URLSearchParams(window.location.search).get('q') || '';

        // Load preferences merged with defaults so previewFirst:true and
        // other defaults take effect even when user has only partially saved prefs.
        userPrefs = getPreferences();
        var minDuration = parseInt(userPrefs.minDuration) || 0;

        // Apply grid density and thumbnail size (skip default values as they use base CSS)
        var grid = document.getElementById('video-grid');
        if (grid) {
            if (userPrefs.gridDensity && userPrefs.gridDensity !== 'default') {
                grid.classList.add('grid-' + userPrefs.gridDensity);
            }
            if (userPrefs.thumbnailSize && userPrefs.thumbnailSize !== 'medium') {
                grid.classList.add('thumbs-' + userPrefs.thumbnailSize);
            }
        }

        // Apply default filters from preferences. Preview-first, duration,
        // quality, and sort are server-authoritative search options (AI.md
        // PART 16), and their defaults are stored in app preference cookies.
        // A saved default takes effect
        // through an in-place refetch when it was not applied during rendering. A
        // saved default takes effect via an in-place refetch (same request
        // parseResultFilterOptions/SearchWithOperators would apply from a
        // real query param) - never a full-page navigation, which was
        // causing a visible second page load (grid reset, scroll jump,
        // "in Xms" flicker) on every search that had a saved default.
        searchPreviewFirst = searchMeta.dataset.previewFirst === 'true';
        var previewCheckbox = document.getElementById('filter-preview-first');
        if (previewCheckbox) previewCheckbox.checked = searchPreviewFirst;
        var urlParams = new URLSearchParams(window.location.search);
        var missingDefaults = new URLSearchParams();
        var preferencesAppliedByServer = searchMeta.dataset.preferencesApplied === 'true';
        if (!preferencesAppliedByServer && userPrefs.defaultDuration && !urlParams.has('duration')) {
            missingDefaults.set('duration', userPrefs.defaultDuration);
        }
        if (!preferencesAppliedByServer && userPrefs.defaultSort && !urlParams.has('sort')) {
            missingDefaults.set('sort', userPrefs.defaultSort);
        }
        var hasMissingDefaults = [...missingDefaults.keys()].length > 0;
        if (hasMissingDefaults) {
            missingDefaults.forEach(function(value, key) { urlParams.set(key, value); });
        }
        searchCurrentDurationFilter = urlParams.has('duration') ? (urlParams.get('duration') || '') : (searchMeta.dataset.filterDuration || '');
        searchCurrentQualityFilter = urlParams.has('quality') ? (urlParams.get('quality') || '') : (searchMeta.dataset.filterQuality || '');
        searchCurrentSort = urlParams.has('sort') ? (urlParams.get('sort') || '') : (searchMeta.dataset.filterSort || '');
        var durationSelect = document.getElementById('filter-duration');
        if (durationSelect) durationSelect.value = searchCurrentDurationFilter;
        var qualitySelect = document.getElementById('filter-quality');
        if (qualitySelect) qualitySelect.value = searchCurrentQualityFilter;
        var sortSelect = document.getElementById('filter-sort');
        if (sortSelect) sortSelect.value = searchCurrentSort;

        // Save to search history
        if (searchQuery) {
            searchSessionID = searchMeta.dataset.searchSession || generateSearchSessionID();
            saveSearchPageHistory(searchQuery);
            if (hasMissingDefaults) {
                // The page the server rendered didn't have these defaults
                // applied yet - refetch once, in place, with them included.
                refetchSearchResults();
            } else if (!hydrateServerResults()) {
                // Hydrate from the server-rendered inline payload (no second
                // search). If it is missing, fetch from the server using the
                // selected sort mode instead of sorting records in the browser.
                if (searchCurrentSort || searchPreviewFirst) {
                    fallbackToJSONSearch();
                } else {
                    streamResults(minDuration);
                }
            }
        }
    }

    // Enhance the server-rendered first page: read the inline JSON payload the
    // server already computed and rebuild richer cards (preview hover,
    // favorites, and display attributes). No network round-trip — the search
    // ran once, server-side. Returns false when no payload is present (e.g. an
    // old cached page) so the caller can fetch the result set from the server.
    function hydrateServerResults() {
        var dataEl = document.getElementById('search-results-data');
        if (!dataEl) return false;

        var serverResults;
        try {
            serverResults = JSON.parse(dataEl.textContent || '[]');
        } catch (e) {
            return false;
        }
        if (!Array.isArray(serverResults)) return false;

        var searchI18n = getSearchI18n();
        resultCountFormats = Array.isArray(searchI18n.resultCountFormats) ? searchI18n.resultCountFormats.slice() : [];

        isSearching = false;
        hideSearchElement('initial-loading');

        // Replace the plain no-JS cards with enhanced cards built from the payload.
        var grid = document.getElementById('video-grid');
        if (grid) grid.innerHTML = '';

        if (serverResults.length === 0) {
            showNoResultsMessage();
            hasMoreResults = false;
            showSearchElement('search-meta');
            announce(getSearchI18n().noResults);
            updateSearchStatus();
            return true;
        }

        hideNoResultsMessage();
        showSearchElement('search-meta');
        showSearchElement('filters');

        for (var i = 0; i < serverResults.length; i++) {
            var r = serverResults[i];
            allResults.push(r);
            var source = r.source || '';
            if (source) enginesWithResults.add(source);
            addResultCard(r);
            if (source && !sourcesSet.has(source)) {
                sourcesSet.add(source);
                addSourceCheckbox(source, r.source_display || source);
            }
        }

        var countEl = document.getElementById('result-count');
        if (countEl) countEl.textContent = formatResultNumber(totalResults);

        // The server rendered this page; infinite scroll fetches subsequent
        // pages using the selected server-side search path.
        setupInfiniteScroll();
        announce(formatResultCount(totalResults));
        initRelatedSearchesToggle();
        updateSearchStatus();
        return true;
    }

    function streamResults(minDuration) {
        if (!searchQuery) return;

        // Build search URL with optional parameters
        var searchUrl = apiURL('/search?q=' + encodeURIComponent(searchQuery) + '&session=' + encodeURIComponent(searchSessionID) + '&display_offset=0');

        // Add show_ai parameter if user has enabled AI content in preferences
        if (userPrefs.showAIContent) {
            searchUrl += '&show_ai=1';
        }

        // Add min_quality parameter if user has set a minimum quality preference
        if (userPrefs.minQuality && parseInt(userPrefs.minQuality) > 0) {
            searchUrl += '&min_quality=' + userPrefs.minQuality;
        }

        searchUrl += '&preview_first=' + (searchPreviewFirst ? '1' : '0');

        // Engines to query: the filter panel's own source selection (if the
        // visitor has narrowed it) takes priority over the blanket enabled-
        // engines preference, same precedence as the no-JS query param path.
        var streamEngineList = Array.from(searchCurrentSourceFilters);
        if (streamEngineList.length > 0) {
            searchUrl += '&engines=' + encodeURIComponent(streamEngineList.join(','));
        }

        // Duration/quality filters are server-authoritative (AI.md PART 16) -
        // forwarded as real query params, same ones parseResultFilterOptions
        // reads on a plain no-JS page load.
        if (searchCurrentDurationFilter) {
            searchUrl += '&duration=' + encodeURIComponent(searchCurrentDurationFilter);
        }
        if (searchCurrentQualityFilter) {
            searchUrl += '&quality=' + encodeURIComponent(searchCurrentQualityFilter);
        }

        // Send minimum duration preference to server for early filtering
        if (userPrefs.minDuration && parseInt(userPrefs.minDuration) > 0) {
            searchUrl += '&min_duration=' + parseInt(userPrefs.minDuration);
        }

        var eventSource = new EventSource(searchUrl);
        activeEventSource = eventSource;
        var firstResult = true;
        var streamDone = false;

        // Watchdog: some reverse proxies buffer text/event-stream and never
        // flush the final "done" message or fire onerror, leaving the
        // connection open indefinitely and the spinner stuck forever (IDEA.md
        // "SSE -> JSON fallback" error handling requirement). Bound the wait
        // to the server's own per-search budget (engine timeout, default 15s)
        // plus margin, then fall back to the JSON API if nothing arrived.
        var streamWatchdog = setTimeout(function() {
            if (streamDone) return;
            eventSource.close();
            if (allResults.length === 0) {
                fallbackToJSONSearch();
            } else {
                isSearching = false;
                pendingGridSwap = false;
                updateSearchStatus();
                hideSearchElement('status-bar');
                showToast(getSearchI18n().enginesFailed, 'warning');
            }
        }, 25000);

        eventSource.onmessage = function(event) {
            var data = JSON.parse(event.data);

            // Final done message
            if (data.done && data.engine === 'all') {
                streamDone = true;
                clearTimeout(streamWatchdog);
                eventSource.close();
                isSearching = false;
                if (data.engines_total != null) enginesTotal = data.engines_total;
                if (data.engines_with_results != null) enginesWithResultsFinal = data.engines_with_results;
                var timeContainer = document.getElementById('search-time-container');
                if (timeContainer && typeof data.elapsed_display === 'string') {
                    timeContainer.textContent = fmtI18n(getSearchI18n().resultsDuration, data.elapsed_display);
                }
                updateSearchStatus();
                hideSearchElement('status-bar');

                if (allResults.length === 0) {
                    // Confirmed: the new filter/sort truly has zero results -
                    // now it's safe to clear the old (stale) grid/count and
                    // replace them with the "no results" state.
                    if (pendingGridSwap) {
                        pendingGridSwap = false;
                        var staleGrid = document.getElementById('video-grid');
                        if (staleGrid) staleGrid.innerHTML = '';
                        var staleCountEl = document.getElementById('result-count');
                        if (staleCountEl) staleCountEl.textContent = formatResultNumber(0);
                    }
                    showNoResultsMessage();
                    hasMoreResults = false;
                    // A11Y: Announce no results to screen readers
                    announce(getSearchI18n().noResults);
                } else {
                    hideNoResultsMessage();
                    // Setup infinite scroll after initial results load
                    setupInfiniteScroll();
                    // Apply default filters from preferences
                    // A11Y: Announce result count to screen readers
                    announce(formatResultCount(totalResults));
                    // Related searches are server-rendered — just add show-more toggle
                    initRelatedSearchesToggle();
                }
                return;
            }

            // Engine completed
            if (data.done) {
                enginesCompleted++;
                updateSearchStatus();
                return;
            }

            // Error from engine
            if (data.error) {
                enginesCompleted++;
                updateSearchStatus();
                return;
            }

            // Got a result (already deduplicated server-side)
            if (data.result && data.result.title) {
                var r = data.result;

                // Show UI on first result
                if (firstResult) {
                    firstResult = false;
                    hideSearchElement('initial-loading');
                    showSearchElement('search-meta');
                    showSearchElement('filters');
                    // First new result of a background refetch - this is the
                    // moment new data has actually arrived, so it's safe to
                    // swap out the old (still-valid) grid contents now.
                    if (pendingGridSwap) {
                        pendingGridSwap = false;
                        var oldGrid = document.getElementById('video-grid');
                        if (oldGrid) oldGrid.innerHTML = '';
                        var oldCountEl = document.getElementById('result-count');
                        if (oldCountEl) oldCountEl.textContent = formatResultNumber(0);
                    }
                }

                // Add to results and display immediately
                allResults.push(r);
                enginesWithResults.add(data.engine);
                addResultCard(r);

                var countEl = document.getElementById('result-count');
                var streamDisplayCount = data.display_count === allResults.length ? data.display_count_text : null;
                totalResults = Math.max(totalResults, allResults.length);
                if (countEl) countEl.textContent = formatResultNumber(totalResults, streamDisplayCount);

                // Add to source filter if new
                var source = r.source || '';
                if (source && !sourcesSet.has(source)) {
                    sourcesSet.add(source);
                    addSourceCheckbox(source, r.source_display || source);
                }
            }
        };

        eventSource.onerror = function(err) {
            // EventSource fires onerror when server closes connection (normal after done)
            if (streamDone) {
                eventSource.close();
                return;
            }
            clearTimeout(streamWatchdog);
            eventSource.close();
            // A named "event: error" SSE frame (the server's RATE_LIMITED
            // overload signal) arrives here with a data payload; a transport
            // drop does not. Don't JSON-fallback a deliberate overload
            // response into a second search — it would just get a 429 too.
            if (err && typeof err.data === 'string') {
                var overloaded = false;
                try {
                    overloaded = JSON.parse(err.data).error === 'RATE_LIMITED';
                } catch (e) {
                    overloaded = false;
                }
                if (overloaded) {
                    isSearching = false;
                    pendingGridSwap = false;
                    updateSearchStatus();
                    hideSearchElement('status-bar');
                    showToast(getSearchI18n().searchBusy, 'warning');
                    return;
                }
            }
            // SSE failed - fallback to JSON API
            if (allResults.length === 0) {
                // Show user-friendly error message
                showToast(getSearchI18n().connectionRetry, 'warning');
                fallbackToJSONSearch();
            } else {
                // We have some results, just finish gracefully
                isSearching = false;
                pendingGridSwap = false;
                updateSearchStatus();
                hideSearchElement('status-bar');
                showToast(getSearchI18n().enginesFailed, 'warning');
            }
        };

        // Update loading text
        var loadingText = document.getElementById('loading-text');
        if (loadingText) loadingText.textContent = getSearchI18n().searchingEngines;
    }

    // Fallback to JSON API when SSE fails (e.g., proxy doesn't support SSE)
    function fallbackToJSONSearch() {
        var loadingText = document.getElementById('loading-text');
        if (loadingText) loadingText.textContent = getSearchI18n().loadingResults;

        var fallbackUrl = apiURL('/search?q=' + encodeURIComponent(searchQuery) + '&session=' + encodeURIComponent(searchSessionID) + '&display=human');
        fallbackUrl += '&page=' + currentPage;
        var fallbackEngineList = Array.from(searchCurrentSourceFilters);
        if (fallbackEngineList.length > 0) {
            fallbackUrl += '&engines=' + encodeURIComponent(fallbackEngineList.join(','));
        }
        if (searchCurrentDurationFilter) {
            fallbackUrl += '&duration=' + encodeURIComponent(searchCurrentDurationFilter);
        }
        if (searchCurrentQualityFilter) {
            fallbackUrl += '&quality=' + encodeURIComponent(searchCurrentQualityFilter);
        }
        if (searchCurrentSort) {
            fallbackUrl += '&sort=' + encodeURIComponent(searchCurrentSort);
        }
        if (userPrefs.minDuration && parseInt(userPrefs.minDuration) > 0) {
            fallbackUrl += '&min_duration=' + parseInt(userPrefs.minDuration);
        }
        fallbackUrl += '&preview_first=' + (searchPreviewFirst ? '1' : '0');

        fetch(fallbackUrl, {
            headers: { 'Accept': 'application/json' }
        })
        .then(function(response) {
            if (!response.ok) {
                throw new Error('Search request failed');
            }
            return response.json();
        })
        .then(function(data) {
            isSearching = false;
            var responseTotal = Number(data.pagination && data.pagination.total);
            totalResults = Number.isInteger(responseTotal) && responseTotal >= 0 ? responseTotal : 0;
            var searchMeta = document.getElementById('search-meta');
            if (searchMeta) searchMeta.dataset.totalResults = String(totalResults);
            var responsePage = Number(data.pagination && data.pagination.page);
            if (Number.isInteger(responsePage) && responsePage > 0) currentPage = responsePage;
            var responseLimit = Number(data.pagination && data.pagination.limit);
            var responseResults = data.data && Array.isArray(data.data.results) ? data.data.results : [];
            hasMoreResults = Number.isInteger(responseLimit) && responseLimit > 0 && responseResults.length >= responseLimit;
            var timeContainer = document.getElementById('search-time-container');
            var displayData = data.data && data.data.display;
            if (timeContainer && displayData && typeof displayData.search_time === 'string') {
                timeContainer.textContent = fmtI18n(getSearchI18n().resultsDuration, displayData.search_time);
            }
            if (displayData && Array.isArray(displayData.result_count_formats)) {
                resultCountFormats = displayData.result_count_formats.slice();
            }

            if (!data.ok || !data.data || !data.data.results || data.data.results.length === 0) {
                // Confirmed: the new filter/sort truly has zero results - now
                // it's safe to clear the old (stale) grid/count.
                if (pendingGridSwap) {
                    pendingGridSwap = false;
                    var staleGrid = document.getElementById('video-grid');
                    if (staleGrid) staleGrid.innerHTML = '';
                    var staleCountEl = document.getElementById('result-count');
                    if (staleCountEl) staleCountEl.textContent = formatResultNumber(0);
                }
                hideSearchElement('initial-loading');
                showNoResultsMessage();
                hasMoreResults = false;
                announce(getSearchI18n().noResults);
                updateSearchStatus();
                hideSearchElement('status-bar');
                return;
            }

            // Process results. New data has actually arrived - safe to swap
            // out the old (still-valid) grid contents now.
            if (pendingGridSwap) {
                pendingGridSwap = false;
                var oldGrid = document.getElementById('video-grid');
                if (oldGrid) oldGrid.innerHTML = '';
                var oldCountEl = document.getElementById('result-count');
                if (oldCountEl) oldCountEl.textContent = formatResultNumber(0);
            }
            hideSearchElement('initial-loading');
            hideNoResultsMessage();
            showSearchElement('search-meta');
            showSearchElement('filters');

            // Results already deduplicated server-side
            var results = data.data.results;
            for (var i = 0; i < results.length; i++) {
                var r = results[i];
                allResults.push(r);
                // Track engine for status display
                if (r.source) {
                    enginesWithResults.add(r.source);
                }
                addResultCard(r);

                // Add to source filter if new
                var source = r.source || '';
                if (source && !sourcesSet.has(source)) {
                    sourcesSet.add(source);
                    addSourceCheckbox(source, r.source_display || source);
                }
            }

            var countEl = document.getElementById('result-count');
            var displayCount = displayData && displayData.result_count === totalResults
                ? displayData.result_count_text
                : null;
            if (countEl) countEl.textContent = formatResultNumber(totalResults, displayCount);

            setupInfiniteScroll();
            announce(formatResultCount(totalResults, displayCount));
            updateSearchStatus();
            hideSearchElement('status-bar');
        })
        .catch(function(err) {
            isSearching = false;
            var i18n = getAppI18n();
            var searchFailedMsg = i18n.searchFailed || 'Search failed - check your connection';
            if (pendingGridSwap) {
                // Background refetch failed - the still-visible old results
                // are still correct, leave them in place; just notify.
                pendingGridSwap = false;
                hideSearchElement('status-bar');
                showToast(searchFailedMsg, 'error');
                return;
            }
            var loadingEl = document.getElementById('initial-loading');
            if (loadingEl) {
                var connErrP = document.createElement('p');
                connErrP.appendChild(document.createTextNode((i18n.searchConnectionError || 'Connection error.') + ' '));
                var retryBtn = document.createElement('button');
                retryBtn.type = 'button';
                retryBtn.setAttribute('data-action', 'reload');
                retryBtn.className = 'retry-btn';
                retryBtn.textContent = i18n.retry || 'Retry';
                connErrP.appendChild(retryBtn);
                loadingEl.innerHTML = '';
                loadingEl.appendChild(connErrP);
            }
            showToast(searchFailedMsg, 'error');
            updateSearchStatus();
        });
    }

    function addResultCard(r) {
        var grid = document.getElementById('video-grid');
        if (!grid) return;

        var i18n = getAppI18n();
        var card = document.createElement('article');
        card.className = 'video-card';
        card.setAttribute('role', 'listitem');
        card.setAttribute('aria-label', r.title || i18n.searchCardVideoResultLabel || 'Video result');

        var duration = r.duration || '';
        if (duration && !duration.includes(':')) {
            var secs = parseInt(duration);
            if (!isNaN(secs)) {
                var mins = Math.floor(secs / 60);
                var s = secs % 60;
                duration = mins + ':' + (s < 10 ? '0' : '') + s;
            }
        }

        card.dataset.source = r.source || '';
        card.dataset.duration = r.duration_seconds || 0;
        card.dataset.views = r.views_count || 0;
        card.dataset.quality = r.quality || '';
        card.dataset.title = (r.title || '').toLowerCase();
        card.dataset.tags = (r.tags || []).join(',').toLowerCase();
        card.dataset.performer = (r.performer || '').toLowerCase();

        var previewUrl = r.preview_url || '';
        var hasPreview = previewUrl && previewUrl.length > 0;
        card.dataset.hasPreview = hasPreview ? '1' : '';
        // Proxy preview URL to avoid CORS issues
        var proxiedPreviewUrl = hasPreview ? apiURL('/proxy/videos?url=' + encodeURIComponent(previewUrl)) : '';
        var downloadUrl = r.download_url || '';
        var hasDownload = downloadUrl && downloadUrl.length > 0;

        // Check open in new tab preference (default true)
        var targetAttr = userPrefs.openNewTab !== false ? ' target="_blank"' : '';
        var html = '<a href="' + escapeHtmlUtil(r.url) + '"' + targetAttr + ' rel="noopener noreferrer nofollow" class="card-link">';
        html += '<div class="thumb-container"' + (hasPreview ? ' data-preview="' + escapeHtmlUtil(proxiedPreviewUrl) + '"' : '') + '>';
        var thumbSrc = '/static/images/placeholder.svg';
        if (r.thumbnail) {
            thumbSrc = apiURL('/proxy/thumbnails?url=' + encodeURIComponent(r.thumbnail));
        }
        html += '<img class="thumb-static" src="' + escapeHtmlUtil(thumbSrc) + '" alt="" loading="lazy" data-fallback="/static/images/placeholder.svg">';

        if (hasPreview) {
            html += '<video class="thumb-preview" src="' + escapeHtmlUtil(proxiedPreviewUrl) + '" muted loop playsinline preload="none"></video>';
            if (isTouchDevice) {
                html += '<div class="swipe-hint">' + escapeHtmlUtil(i18n.searchCardSwipePreview || 'Swipe to preview') + '</div>';
            }
        }

        if (duration) html += '<span class="duration">' + escapeHtmlUtil(duration) + '</span>';
        if (r.quality) html += '<span class="quality-badge">' + escapeHtmlUtil(r.quality) + '</span>';
        html += '</div></a>';

        // Card menu using HTML5 details/summary (no JS toggle needed)
        html += '<details class="card-menu-container">';
        html += '<summary class="card-menu-trigger" aria-label="' + escapeHtmlUtil(i18n.searchCardVideoOptions || 'Video options') + '"><svg xmlns="http://www.w3.org/2000/svg" width="16" height="16" viewBox="0 0 24 24" fill="currentColor"><circle cx="12" cy="5" r="2"/><circle cx="12" cy="12" r="2"/><circle cx="12" cy="19" r="2"/></svg></summary>';
        html += '<div class="card-menu">';
        html += '<button type="button" class="card-menu-item" data-action="newtab" data-url="' + escapeHtmlUtil(r.url) + '"><span>' + escapeHtmlUtil(i18n.searchCardOpenNewTab || 'Open in new tab') + '</span></button>';
        html += '<button type="button" class="card-menu-item" data-action="copy" data-url="' + escapeHtmlUtil(r.url) + '"><span>' + escapeHtmlUtil(i18n.searchCardCopyLink || 'Copy link') + '</span></button>';
        html += '<button type="button" class="card-menu-item" data-action="favorite" data-video=\'' + escapeHtmlUtil(JSON.stringify({url: r.url, title: r.title || i18n.searchCardUntitled || 'Untitled', description: r.description || '', thumbnail: r.thumbnail || '', preview_url: r.preview_url || '', source: r.source || ''})) + '\'><span>' + escapeHtmlUtil(i18n.favoritesAdd || 'Add to favorites') + '</span></button>';
        if (hasDownload) {
            html += '<button type="button" class="card-menu-item" data-action="newtab" data-url="' + escapeHtmlUtil(downloadUrl) + '"><span>' + escapeHtmlUtil(i18n.searchCardDownload || 'Download') + '</span></button>';
        }
        html += '</div></details>';

        html += '<div class="video-info">';
        html += '<h3 class="video-title"><a href="' + escapeHtmlUtil(r.url) + '"' + targetAttr + ' rel="noopener noreferrer nofollow">' + escapeHtmlUtil(r.title || i18n.searchCardUntitled || 'Untitled') + '</a></h3>';
        html += '<div class="video-meta"><span class="video-source">' + escapeHtmlUtil(r.source_display || r.source || '') + '</span>';
        if (r.views) html += '<span class="views">' + escapeHtmlUtil(r.views) + ' ' + escapeHtmlUtil(i18n.timeViews || 'views') + '</span>';
        html += '</div></div>';

        card.innerHTML = html;
        grid.appendChild(card);

        // Setup video preview for this card
        setupSearchCardPreview(card);
        displayedCount++;
    }

    function setupSearchCardPreview(card) {
        var container = card.querySelector('.thumb-container[data-preview]');
        if (!container) return;

        var video = container.querySelector('.thumb-preview');
        var staticImg = container.querySelector('.thumb-static');
        var swipeHint = container.querySelector('.swipe-hint');
        if (!video) return;

        // Check autoplay preference (default true)
        var autoplayEnabled = userPrefs.autoplayPreview !== false;
        var previewDelayRaw = parseInt(userPrefs.previewDelay, 10);
        var previewDelay = isNaN(previewDelayRaw) ? 0 : previewDelayRaw;

        var isPlaying = false;
        var videoFailed = false;
        var hoverTimeout;
        var touchStartX = 0;
        var touchStartY = 0;

        // Handle video load errors - hide preview and remove indicator
        video.addEventListener('error', function() {
            videoFailed = true;
            video.style.display = 'none';
            container.removeAttribute('data-preview');
            if (swipeHint) swipeHint.style.display = 'none';
        });

        if (!isTouchDevice && autoplayEnabled) {
            // Desktop: hover behavior (only if autoplay enabled)
            container.addEventListener('mouseenter', function() {
                if (videoFailed) return;
                hoverTimeout = setTimeout(function() {
                    if (videoFailed) return;
                    video.classList.add('is-previewing');
                    staticImg.classList.add('is-previewing');
                    video.play().catch(function() {
                        videoFailed = true;
                        video.classList.remove('is-previewing');
                        staticImg.classList.remove('is-previewing');
                        video.style.display = 'none';
                        container.removeAttribute('data-preview');
                    });
                    isPlaying = true;
                }, previewDelay);
            });

            container.addEventListener('mouseleave', function() {
                clearTimeout(hoverTimeout);
                video.classList.remove('is-previewing');
                staticImg.classList.remove('is-previewing');
                video.pause();
                video.currentTime = 0;
                isPlaying = false;
            });
        } else if (isTouchDevice) {
            // Mobile: swipe right to preview
            var didSwipe = false;

            container.addEventListener('touchstart', function(e) {
                touchStartX = e.touches[0].clientX;
                touchStartY = e.touches[0].clientY;
                didSwipe = false;
            }, { passive: true });

            container.addEventListener('touchend', function(e) {
                var touchEndX = e.changedTouches[0].clientX;
                var touchEndY = e.changedTouches[0].clientY;
                var deltaX = touchEndX - touchStartX;
                var deltaY = Math.abs(touchEndY - touchStartY);

                // Swipe right detected - start preview
                if (deltaX > 50 && deltaY < 50) {
                    didSwipe = true;
                    e.preventDefault();
                    if (!isPlaying && !videoFailed) {
                        video.classList.add('is-previewing');
                        staticImg.classList.add('is-previewing');
                        if (swipeHint) swipeHint.classList.add('hidden');
                        video.play().catch(function() {
                            videoFailed = true;
                            video.classList.remove('is-previewing');
                            staticImg.classList.remove('is-previewing');
                            video.style.display = 'none';
                            container.removeAttribute('data-preview');
                            if (swipeHint) swipeHint.style.display = 'none';
                        });
                        isPlaying = true;

                        // Auto-stop after 8 seconds
                        setTimeout(function() {
                            if (isPlaying) {
                                video.classList.remove('is-previewing');
                                staticImg.classList.remove('is-previewing');
                                video.pause();
                                video.currentTime = 0;
                                isPlaying = false;
                            }
                        }, 8000);
                    }
                }
                // Swipe left to stop preview
                else if (deltaX < -50 && deltaY < 50 && isPlaying) {
                    didSwipe = true;
                    e.preventDefault();
                    video.classList.remove('is-previewing');
                    staticImg.classList.remove('is-previewing');
                    video.pause();
                    video.currentTime = 0;
                    isPlaying = false;
                }
            }, { passive: false });

            // Prevent click navigation after swipe or when preview is playing
            container.addEventListener('click', function(e) {
                if (didSwipe) {
                    e.preventDefault();
                    e.stopPropagation();
                    didSwipe = false;
                    return;
                }
                // If preview is playing, stop it instead of navigating
                if (isPlaying) {
                    e.preventDefault();
                    e.stopPropagation();
                    video.classList.remove('is-previewing');
                    staticImg.classList.remove('is-previewing');
                    video.pause();
                    video.currentTime = 0;
                    isPlaying = false;
                }
            });
        }
    }

    // Duration/quality/sort/source are server-authoritative filters (AI.md
    // PART 16 "JavaScript enhances, it does not enable") - these setters only
    // record the requested value; refetchSearchResults() below is what
    // actually asks the server for the filtered/sorted set. They never
    // filter or reorder already-rendered cards themselves.
    function searchFilterByDuration(value) {
        searchCurrentDurationFilter = value;
    }

    function searchFilterByQuality(value) {
        searchCurrentQualityFilter = value;
    }

    function searchFilterBySource(sources) {
        // sources can be an array or Set of source names
        if (Array.isArray(sources)) {
            searchCurrentSourceFilters = new Set(sources);
        } else if (sources instanceof Set) {
            searchCurrentSourceFilters = sources;
        } else if (sources) {
            searchCurrentSourceFilters = new Set([sources]);
        } else {
            searchCurrentSourceFilters = new Set();
        }
    }

    function addSourceCheckbox(source, displayName) {
        var sourceOptions = document.getElementById('source-options');
        if (!sourceOptions) return;
        var existing = sourceOptions.querySelectorAll('input[type="checkbox"][name="engines"]');
        for (var i = 0; i < existing.length; i++) {
            if (existing[i].value === source) return;
        }
        var label = document.createElement('label');
        label.className = 'source-option';
        // name="engines" matches the server's <select>/checkbox parsing
        // (handlers.go accepts repeated "engines" values) so this checkbox
        // also submits correctly if the filters form is posted without JS.
        label.innerHTML = '<input type="checkbox" name="engines" value="' + escapeHtmlUtil(source) + '" checked data-action="source-filter-change"><span>' + escapeHtmlUtil(displayName) + '</span>';
        sourceOptions.appendChild(label);
    }

    // toggleSourceFilter removed - now uses HTML5 details/summary

    function toggleAllSources(checked) {
        var checkboxes = document.querySelectorAll('#source-options input[type="checkbox"]');
        checkboxes.forEach(function(cb) { cb.checked = checked; });
        updateSourceFilter();
    }

    function updateSourceFilter() {
        var checkboxes = document.querySelectorAll('#source-options input[type="checkbox"]');
        var allCheckbox = document.getElementById('source-all');
        var selectedSources = [];
        var allChecked = true;

        checkboxes.forEach(function(cb) {
            if (cb.checked) {
                selectedSources.push(cb.value);
            } else {
                allChecked = false;
            }
        });

        // Update "All Sources" checkbox state
        if (allCheckbox) {
            allCheckbox.checked = allChecked;
        }

        // Update label
        var label = document.getElementById('source-filter-label');
        if (label) {
            if (allChecked) {
                label.textContent = getAppI18n().searchAllSources;
            } else if (selectedSources.length === 0) {
                label.textContent = getAppI18n().searchNoSourcesSelected;
            } else if (selectedSources.length === 1) {
                label.textContent = selectedSources[0];
            } else {
                label.textContent = selectedSources.length + ' sources';
            }
        }

        searchCurrentSourceFilters = allChecked ? new Set() : new Set(selectedSources.length ? selectedSources : ['__none__']);
        updateFilterCount();
        refetchSearchResults();
    }

    function updatePreviewFirst(checked) {
        searchPreviewFirst = checked;
        updateFilterCount();
        refetchSearchResults();
    }

    function searchSortResults(value) {
        searchCurrentSort = value;
    }

    // Re-runs the search against the server with the current
    // duration/quality/sort/source filter state (a JS-enhanced equivalent of
    // submitting #filters-form and letting the browser reload /search with
    // the same query params - see AI.md PART 16). Never computes the
    // filtered/sorted result set itself.
    function refetchSearchResults() {
        if (!searchQuery) return;

        var params = new URLSearchParams(window.location.search);
        params.set('page', '1');
        if (searchCurrentDurationFilter) params.set('duration', searchCurrentDurationFilter); else params.delete('duration');
        if (searchCurrentQualityFilter) params.set('quality', searchCurrentQualityFilter); else params.delete('quality');
        if (searchCurrentSort) params.set('sort', searchCurrentSort); else params.delete('sort');
        params.delete('engines');
        var allSourcesCheckbox = document.getElementById('source-all');
        if (allSourcesCheckbox && allSourcesCheckbox.checked) {
            params.append('engines', '__all__');
            document.querySelectorAll('#source-options input[type="checkbox"][name="engines"]:checked').forEach(function(checkbox) {
                params.append('engines', checkbox.value);
            });
        } else if (searchCurrentSourceFilters.size > 0) {
            searchCurrentSourceFilters.forEach(function(s) { params.append('engines', s); });
        }
        params.set('preview_first', searchPreviewFirst ? '1' : '0');
        history.replaceState(null, '', window.location.pathname + '?' + params.toString());

        if (infiniteScrollObserver) {
            infiniteScrollObserver.disconnect();
            infiniteScrollObserver = null;
        }
        allResults = [];
        totalResults = 0;
        sourcesSet = new Set();
        enginesWithResults = new Set();
        enginesWithResultsFinal = null;
        enginesTotal = 0;
        enginesCompleted = 0;
        hasMoreResults = true;
        currentPage = 1;
        isLoadingMore = false;
        isSearching = true;
        searchSessionID = generateSearchSessionID();

        // Do NOT clear #video-grid/#result-count or show the full-page
        // #initial-loading spinner here - the currently displayed results are
        // still correct and usable (AI.md PART 16: JS enhances only, never
        // blocks/replaces working content). Leave them in place and only
        // swap them out once the background update actually has new data
        // (see the firstResult/success branches in streamResults() and
        // fallbackToJSONSearch()). Surface the in-progress update via the
        // small, non-blocking status bar instead of a full-page spinner.
        pendingGridSwap = true;
        var statusText = document.getElementById('status-text');
        if (statusText) statusText.textContent = getSearchI18n().updatingResults;
        showSearchElement('status-bar');

        var minDuration = parseInt(userPrefs.minDuration) || 0;
        if (searchCurrentSort || searchPreviewFirst) {
            // Global sort requires the synchronous JSON API - the SSE stream
            // only orders results within each engine's own batch, not globally.
            fallbackToJSONSearch();
        } else {
            streamResults(minDuration);
        }
    }

    function updateSearchStatus() {
        var statusText = document.getElementById('status-text');
        var engineStatus = document.getElementById('engine-status');

        // Load min duration from prefs for display
        var prefs = getPreferences();
        var minDuration = parseInt(prefs.minDuration) || 0;

        var appI18n = getAppI18n();
        var searchI18n = getSearchI18n();
        if (isSearching) {
            // This live tally is a progress indicator, not the final server count.
            if (statusText) statusText.textContent = formatResultCount(allResults.length) + ' (' + appI18n.searchStreaming + ')';
            if (engineStatus) engineStatus.textContent = fmtI18n(appI18n.searchEnginesResponding, {count: formatSearchNumber(enginesWithResults.size)});
        } else {
            document.querySelectorAll('form[data-action="filters-submit"][data-submitting]').forEach(function(form) {
                setSubmitBusy(form, false);
            });
            var msg = formatResultCount(totalResults);
            if (minDuration > 0) {
                msg += ' ' + fmtI18n(appI18n.searchMinimumDuration, {minutes: formatSearchNumber(Math.floor(minDuration / 60))});
            }
            if (statusText) statusText.textContent = msg;
            // Final state: use server-authoritative counts from the SSE done payload.
            if (engineStatus) {
                if (enginesWithResultsFinal != null && enginesTotal > 0) {
                    engineStatus.textContent = fmtI18n(appI18n.searchEnginesWithResults, {count: formatSearchNumber(enginesWithResultsFinal), total: formatSearchNumber(enginesTotal)});
                } else {
                    engineStatus.textContent = fmtI18n(appI18n.searchEnginesCount, {count: formatSearchNumber(enginesWithResults.size)});
                }
            }
        }
    }

    // Progressive enhancement for server-rendered related searches.
    // The tags are already in the DOM from the server. This just adds a
    // "Show more" toggle button if there are hidden items (class related-tag--hidden).
    function initRelatedSearchesToggle() {
        var tagsContainer = document.getElementById('related-tags');
        if (!tagsContainer) return;

        var hiddenTags = tagsContainer.querySelectorAll('.related-tag--hidden');
        if (hiddenTags.length === 0) return;

        var showMoreBtn = document.createElement('button');
        showMoreBtn.type = 'button';
        showMoreBtn.className = 'related-show-more';
        showMoreBtn.innerHTML = '<span>' + getAppI18n().searchRelatedShowMore.replace('{count}', formatSearchNumber(hiddenTags.length)) + '</span>';
        showMoreBtn.onclick = function() {
            tagsContainer.classList.toggle('related-tags--expanded');
            var all = tagsContainer.querySelectorAll('.related-tag--hidden');
            if (tagsContainer.classList.contains('related-tags--expanded')) {
                showMoreBtn.innerHTML = '<span>' + getAppI18n().searchRelatedShowLess + '</span>';
                all.forEach(function(t) { t.classList.add('related-tag--visible'); });
            } else {
                showMoreBtn.innerHTML = '<span>' + getAppI18n().searchRelatedShowMore.replace('{count}', formatSearchNumber(all.length)) + '</span>';
                all.forEach(function(t) { t.classList.remove('related-tag--visible'); });
            }
        };
        tagsContainer.appendChild(showMoreBtn);
    }

    // Infinite scroll - loads more pages as user scrolls.
    // Server-authoritative per IDEA.md "Search Settings": the server always
    // decides page size/content; JS only decides *when* to request the next
    // page, and auto-fetches by default (vidveil_pref_results_per_page cookie "0",
    // "Infinite scroll") unless the visitor picks 20/50/100 in Preferences.
    // In that case the server renders real Prev/Next links
    // (search.tmpl #pagination-container) and this function returns
    // immediately without touching them.
    function setupInfiniteScroll() {
        var resultsPerPage = getServerResultsPerPage(userPrefs && userPrefs.resultsPerPage);
        if (resultsPerPage !== 0) {
            return;
        }

        var grid = document.getElementById('video-grid');
        if (!grid || infiniteScrollObserver) return;

        // Create sentinel element at end of grid
        var sentinel = document.createElement('div');
        sentinel.className = 'infinite-scroll-sentinel';
        sentinel.id = 'scroll-sentinel';
        grid.parentNode.insertBefore(sentinel, grid.nextSibling);

        // Create load more indicator
        var loadIndicator = document.createElement('div');
        loadIndicator.className = 'load-more-indicator hidden';
        loadIndicator.id = 'load-more-indicator';
        loadIndicator.innerHTML = '<div class="spinner"></div><span>' + getSearchI18n().loadingMore + '</span>';
        grid.parentNode.insertBefore(loadIndicator, sentinel);

        // Setup intersection observer
        infiniteScrollObserver = new IntersectionObserver(function(entries) {
            entries.forEach(function(entry) {
                if (entry.isIntersecting && !isLoadingMore && hasMoreResults && !isSearching) {
                    loadMoreResults();
                }
            });
        }, {
            rootMargin: '200px' // Start loading 200px before sentinel is visible
        });

        infiniteScrollObserver.observe(sentinel);
    }

    function loadMoreResultsJSON() {
        var params = new URLSearchParams({
            q: searchQuery,
            page: String(currentPage),
            session: searchSessionID,
            display: 'human'
        });
        if (userPrefs.showAIContent) params.set('show_ai', '1');
        if (userPrefs.minQuality && parseInt(userPrefs.minQuality) > 0) {
            params.set('min_quality', String(parseInt(userPrefs.minQuality)));
        }
        if (userPrefs.minDuration && parseInt(userPrefs.minDuration) > 0) {
            params.set('min_duration', String(parseInt(userPrefs.minDuration)));
        }
        if (searchCurrentDurationFilter) params.set('duration', searchCurrentDurationFilter);
        if (searchCurrentQualityFilter) params.set('quality', searchCurrentQualityFilter);
        if (searchCurrentSort) params.set('sort', searchCurrentSort);
        params.set('preview_first', searchPreviewFirst ? '1' : '0');
        var selectedEngines = searchCurrentSourceFilters.size > 0
            ? Array.from(searchCurrentSourceFilters)
            : (userPrefs.enabledEngines || []);
        if (selectedEngines.length > 0) {
            params.set('engines', selectedEngines.join(','));
        } else if (userPrefs.engineSelectionSet) {
            params.set('engines', '__none__');
        }

        var loadIndicator = document.getElementById('load-more-indicator');
        if (loadIndicator) loadIndicator.classList.remove('hidden');

        fetch(apiURL('/search?' + params.toString()), {
            headers: { 'Accept': 'application/json' }
        })
        .then(function(response) {
            if (!response.ok) throw new Error('Search request failed');
            return response.json();
        })
        .then(function(data) {
            var pageResults = data.data && Array.isArray(data.data.results) ? data.data.results : [];
            var pagination = data.pagination || {};
            var responsePage = Number(pagination.page);
            var responseLimit = Number(pagination.limit);
            if (Number.isInteger(responsePage) && responsePage > 0) currentPage = responsePage;

            if (!data.ok || pageResults.length === 0) {
                hasMoreResults = false;
                currentPage = Math.max(1, currentPage - 1);
                var sentinel = document.getElementById('scroll-sentinel');
                if (sentinel) {
                    if (infiniteScrollObserver) infiniteScrollObserver.unobserve(sentinel);
                    var endMessage = document.createElement('p');
                    endMessage.className = 'no-more-results';
                    endMessage.textContent = getAppI18n().searchNoMoreResults;
                    sentinel.replaceWith(endMessage);
                }
                return;
            }

            pageResults.forEach(function(result) {
                allResults.push(result);
                if (result.source) enginesWithResults.add(result.source);
                addResultCard(result);
                var source = result.source || '';
                if (source && !sourcesSet.has(source)) {
                    sourcesSet.add(source);
                    addSourceCheckbox(source, result.source_display || source);
                }
            });

            var responseTotal = Number(pagination.total);
            if (Number.isInteger(responseTotal) && responseTotal >= 0) {
                totalResults = Math.max(totalResults, responseTotal, allResults.length);
            } else {
                totalResults = Math.max(totalResults, allResults.length);
            }
            hasMoreResults = Number.isInteger(responseLimit) && responseLimit > 0 && pageResults.length >= responseLimit;
            var countEl = document.getElementById('result-count');
            if (countEl) countEl.textContent = formatResultNumber(totalResults);
            updateSearchStatus();
        })
        .catch(function() {
            currentPage = Math.max(1, currentPage - 1);
            showToast(getSearchI18n().connectionRetry, 'warning');
        })
        .finally(function() {
            isLoadingMore = false;
            if (loadIndicator) loadIndicator.classList.add('hidden');
        });
    }

    function loadMoreResults() {
        if (isLoadingMore || !hasMoreResults) return;

        isLoadingMore = true;
        currentPage++;

        if (searchCurrentSort || searchPreviewFirst) {
            loadMoreResultsJSON();
            return;
        }

        var loadIndicator = document.getElementById('load-more-indicator');
        if (loadIndicator) loadIndicator.classList.remove('hidden');

        // Stream next page of results (include AI, quality, preview, and engine preferences)
        var pageUrl = apiURL('/search?q=' + encodeURIComponent(searchQuery) + '&page=' + currentPage + '&session=' + encodeURIComponent(searchSessionID) + '&display_offset=' + allResults.length);
        if (userPrefs.showAIContent) {
            pageUrl += '&show_ai=1';
        }
        if (userPrefs.minQuality && parseInt(userPrefs.minQuality) > 0) {
            pageUrl += '&min_quality=' + userPrefs.minQuality;
        }
        pageUrl += '&preview_first=' + (searchPreviewFirst ? '1' : '0');
        if (userPrefs.enabledEngines && (userPrefs.enabledEngines.length > 0 || userPrefs.engineSelectionSet)) {
            pageUrl += '&engines=' + encodeURIComponent(userPrefs.enabledEngines.length ? userPrefs.enabledEngines.join(',') : '__none__');
        }
        if (userPrefs.minDuration && parseInt(userPrefs.minDuration) > 0) {
            pageUrl += '&min_duration=' + parseInt(userPrefs.minDuration);
        }
        var eventSource = new EventSource(pageUrl);
        activeEventSource = eventSource;
        var gotResults = false;
        var streamDone = false;

        eventSource.onmessage = function(event) {
            var data = JSON.parse(event.data);

            // Final done message
            if (data.done && data.engine === 'all') {
                streamDone = true;
                eventSource.close();
                isLoadingMore = false;
                if (loadIndicator) loadIndicator.classList.add('hidden');

                // If no results on this page, stop infinite scroll
                if (!gotResults) {
                    hasMoreResults = false;
                    currentPage--; // revert so a retry would re-try same page
                    var sentinel = document.getElementById('scroll-sentinel');
                    if (sentinel) {
                        if (infiniteScrollObserver) infiniteScrollObserver.unobserve(sentinel);
                        // Replace sentinel with end-of-results message
                        var endMsg = document.createElement('p');
                        endMsg.className = 'no-more-results';
                        endMsg.textContent = getAppI18n().searchNoMoreResults;
                        sentinel.replaceWith(endMsg);
                    }
                }
                updateSearchStatus();
                return;
            }

            // Skip done/error from individual engines
            if (data.done || data.error) return;

            // Got a result (already deduplicated server-side)
            if (data.result && data.result.title) {
                gotResults = true;
                var r = data.result;

                allResults.push(r);
                // Track engine for status display
                if (data.engine) {
                    enginesWithResults.add(data.engine);
                }
                addResultCard(r);

                var countEl = document.getElementById('result-count');
                var streamDisplayCount = data.display_count === allResults.length ? data.display_count_text : null;
                totalResults = Math.max(totalResults, allResults.length);
                if (countEl) countEl.textContent = formatResultNumber(totalResults, streamDisplayCount);
            }
        };

        eventSource.onerror = function(event) {
            // EventSource fires onerror when server closes connection (normal after done)
            if (streamDone) {
                eventSource.close();
                return;
            }
            eventSource.close();
            isLoadingMore = false;
            if (loadIndicator) loadIndicator.classList.add('hidden');

            // A named "event: error" SSE frame from the server (the
            // RATE_LIMITED overload signal) dispatches here with a data
            // payload; a plain transport drop has no data. Surface the
            // overload distinctly and revert the page counter so the next
            // scroll retries this same page.
            if (event && typeof event.data === 'string') {
                currentPage--;
                var overloaded = false;
                try {
                    overloaded = JSON.parse(event.data).error === 'RATE_LIMITED';
                } catch (e) {
                    overloaded = false;
                }
                showToast(overloaded ? getSearchI18n().searchBusy : getSearchI18n().failedLoadMore, 'warning');
                return;
            }

            // Transport closed without the final done frame. If this page
            // already streamed results, finish gracefully instead of showing
            // the false-positive "error loading results" at end of stream —
            // keep the page counter so the next scroll requests the next page
            // (server session dedup prevents repeats either way).
            if (gotResults) {
                updateSearchStatus();
                return;
            }

            // No results and no done frame: a real failure — revert the page
            // counter so the next scroll retries this same page.
            currentPage--;
            // Show subtle error - don't block the user
            showToast(getSearchI18n().failedLoadMore, 'warning');
        };
    }

    function hideSearchElement(id) {
        var el = document.getElementById(id);
        if (el) el.classList.add('hidden');
    }

    function showSearchElement(id) {
        var el = document.getElementById(id);
        if (el) el.classList.remove('hidden');
    }

    function saveSearchPageHistory(q) {
        if (!q || q.trim() === '') return;
        var key = 'vidveil_history';
        var history = [];
        try {
            history = JSON.parse(localStorage.getItem(key) || '[]');
        } catch (e) {}

        // Remove if already exists
        history = history.filter(function(h) { return h.query !== q; });

        // Add to beginning
        history.unshift({ query: q, timestamp: Date.now() });

        // Keep only last 50
        if (history.length > 50) history = history.slice(0, 50);

        try {
            localStorage.setItem(key, JSON.stringify(history));
        } catch (e) {}
    }

    // Export search functions
    window.initSearchPage = initSearchPage;
    window.Vidveil = window.Vidveil || {};
    window.Vidveil.Search = {
        filterByDuration: searchFilterByDuration,
        filterByQuality: searchFilterByQuality,
        filterBySource: searchFilterBySource,
        sortResults: searchSortResults,
        toggleAllSources: toggleAllSources,
        updateSourceFilter: updateSourceFilter,
        updatePreviewFirst: updatePreviewFirst,
        refetch: refetchSearchResults
    };
    window.filterByDuration = searchFilterByDuration;
    window.filterByQuality = searchFilterByQuality;
    window.filterBySource = searchFilterBySource;
    window.sortResults = searchSortResults;
    window.toggleAllSources = toggleAllSources;
    window.updateSourceFilter = updateSourceFilter;
    window.updatePreviewFirst = updatePreviewFirst;

    // Close source filter dropdown when clicking outside (details element)
    document.addEventListener('click', function(e) {
        var wrapper = document.getElementById('source-filter-wrapper');
        if (wrapper && wrapper.open && !wrapper.contains(e.target)) {
            wrapper.removeAttribute('open');
        }
    });

    // Close any in-flight SSE connection before the page is torn down/hidden.
    // A still-open EventSource makes the search page bfcache-ineligible, so
    // pressing back forces a full network reload (visible as a results
    // "reload" or a transient "no results found" flash) instead of an
    // instant restore of the already-correct previous page state.
    window.addEventListener('pagehide', function() {
        if (activeEventSource) {
            activeEventSource.close();
            activeEventSource = null;
        }
    });
})();

// ============================================================================
// Shared Utility Functions
// ============================================================================
function escapeHtmlUtil(str) {
    if (!str) return '';
    return String(str).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
}

// ============================================================================
// Card Menu Functions - uses HTML5 details/summary, minimal JS
// ============================================================================

// Close all open card menus (details elements)
function closeAllCardMenus() {
    document.querySelectorAll('.card-menu-container[open]').forEach(function(d) {
        d.removeAttribute('open');
    });
}

function openCardMenu(details) {
    if (!details) return;
    closeAllCardMenus();
    details.open = true;
    var trigger = details.querySelector('summary');
    if (trigger) trigger.focus();
}

var cardMenuLongPressTimer = null;
var cardMenuLongPressPoint = null;
var cardMenuSuppressClickFor = null;

function cancelCardMenuLongPress() {
    if (cardMenuLongPressTimer !== null) {
        window.clearTimeout(cardMenuLongPressTimer);
        cardMenuLongPressTimer = null;
    }
    cardMenuLongPressPoint = null;
}

document.addEventListener('contextmenu', function(e) {
    var card = e.target.closest('.video-card');
    if (!card || e.target.closest('.card-menu-container')) return;
    var details = card.querySelector('.card-menu-container');
    if (!details) return;
    e.preventDefault();
    openCardMenu(details);
});

document.addEventListener('pointerdown', function(e) {
    if (!e.isPrimary || (e.pointerType !== 'touch' && e.pointerType !== 'pen')) return;
    var card = e.target.closest('.video-card');
    if (!card || e.target.closest('.card-menu-container')) return;
    var details = card.querySelector('.card-menu-container');
    if (!details) return;
    cancelCardMenuLongPress();
    cardMenuLongPressPoint = {x: e.clientX, y: e.clientY};
    cardMenuLongPressTimer = window.setTimeout(function() {
        cardMenuLongPressTimer = null;
        cardMenuSuppressClickFor = card;
        openCardMenu(details);
    }, 550);
});

document.addEventListener('pointermove', function(e) {
    if (cardMenuLongPressTimer === null || !cardMenuLongPressPoint) return;
    var dx = e.clientX - cardMenuLongPressPoint.x;
    var dy = e.clientY - cardMenuLongPressPoint.y;
    if (dx * dx + dy * dy > 144) cancelCardMenuLongPress();
});

document.addEventListener('pointerup', function() {
    cancelCardMenuLongPress();
    if (cardMenuSuppressClickFor) {
        window.setTimeout(function() {
            cardMenuSuppressClickFor = null;
        }, 0);
    }
});

document.addEventListener('pointercancel', function() {
    cancelCardMenuLongPress();
    cardMenuSuppressClickFor = null;
});

document.addEventListener('click', function(e) {
    if (!cardMenuSuppressClickFor) return;
    var card = e.target.closest('.video-card');
    if (card === cardMenuSuppressClickFor) {
        e.preventDefault();
        e.stopImmediatePropagation();
    }
    cardMenuSuppressClickFor = null;
}, true);

document.addEventListener('click', function(e) {
    var trigger = e.target.closest('.card-menu-container > summary');
    if (!trigger) return;
    var current = trigger.parentElement;
    document.querySelectorAll('.card-menu-container[open]').forEach(function(details) {
        if (details !== current) details.open = false;
    });
}, true);

document.addEventListener('keydown', function(e) {
    if (e.key !== 'Escape') return;
    var details = document.querySelector('.card-menu-container[open]');
    if (!details) return;
    details.open = false;
    var trigger = details.querySelector('summary');
    if (trigger) trigger.focus();
    e.preventDefault();
});

// Delegated event handler for card menu actions
document.addEventListener('click', function(e) {
    // Generic data-action dispatch (CSP-safe replacement for inline onclick).
    // Returns true when it handled the action; card-menu actions (newtab/copy/
    // favorite) are not claimed here and fall through to the logic below.
    var actionEl = e.target.closest('[data-action]');
    if (actionEl && dispatchClickAction(actionEl, e)) {
        return;
    }

    var btn = e.target.closest('.card-menu-item');
    if (!btn) {
        // Click outside - close all menus
        if (!e.target.closest('.card-menu-container')) {
            closeAllCardMenus();
        }
        return;
    }

    var i18n = getAppI18n();
    var action = btn.dataset.action;
    var details = btn.closest('.card-menu-container');
    var linkCopiedMsg = i18n.searchCardLinkCopied || 'Link copied to clipboard';
    var favAddedMsg = i18n.favoritesAdded || 'Added to favorites';
    var favRemovedMsg = i18n.favoritesRemoved || 'Removed from favorites';
    var favAddLabel = i18n.favoritesAdd || 'Add to favorites';
    var favRemoveLabel = i18n.favoritesRemove || 'Remove from favorites';

    if (action === 'newtab') {
        window.open(btn.dataset.url, '_blank', 'noopener,noreferrer');
    } else if (action === 'copy') {
        var url = btn.dataset.url;
        navigator.clipboard.writeText(url).then(function() {
            showNotification(linkCopiedMsg, 'success');
        }).catch(function() {
            // Fallback for older browsers
            var input = document.createElement('input');
            input.value = url;
            document.body.appendChild(input);
            input.select();
            document.execCommand('copy');
            document.body.removeChild(input);
            showNotification(linkCopiedMsg, 'success');
        });
    } else if (action === 'favorite') {
        var videoData = JSON.parse(btn.dataset.video);
        var span = btn.querySelector('span');
        window.Vidveil.Favorites.toggle(videoData).then(function(added) {
            showNotification(added ? favAddedMsg : favRemovedMsg, added ? 'success' : 'info');
            if (span) {
                span.textContent = added ? favRemoveLabel : favAddLabel;
            }
        });
    }

    // Close menu after action
    if (details) details.removeAttribute('open');
});

// Update favorite button text when menu opens
document.addEventListener('toggle', function(e) {
    if (!e.target.matches('.card-menu-container') || !e.target.open) return;

    // Close other open menus
    document.querySelectorAll('.card-menu-container[open]').forEach(function(d) {
        if (d !== e.target) d.removeAttribute('open');
    });

    // Update favorite button text
    var favBtn = e.target.querySelector('[data-action="favorite"] span');
    if (favBtn) {
        var toggleI18n = getAppI18n();
        var videoData = JSON.parse(e.target.querySelector('[data-action="favorite"]').dataset.video);
        window.Vidveil.Favorites.ensureLoaded().then(function() {
            favBtn.textContent = window.Vidveil.Favorites.isFavorite(videoData.url) ? (toggleI18n.favoritesRemove || 'Remove from favorites') : (toggleI18n.favoritesAdd || 'Add to favorites');
        });
    }
}, true);

// ============================================================================
// Export for global access
// ============================================================================
window.Vidveil = window.Vidveil || {};
Object.assign(window.Vidveil, {
    setTheme: setTheme,
    getTheme: getTheme,
    getEffectiveTheme: getEffectiveTheme,
    getPreferences: getPreferences,
    savePreferences: savePreferences,
    resetPreferences: resetPreferences,
    selectAllEngines: selectAllEngines,
    selectNoneEngines: selectNoneEngines,
    selectTier: selectTier,
    updateSort: window.sortResults,
    filterBySource: filterBySource,
    filterByDuration: filterByDuration,
    showNotification: showNotification,
    fetchAPI: fetchAPI,
    announce: announce
});

window.showToast = showToast;
window.dismissToast = dismissToast;
window.dismissAllToasts = dismissAllToasts;
window.showSuccess = showSuccess;
window.showError = showError;
window.showWarning = showWarning;
window.showInfo = showInfo;
window.showConfirm = showConfirm;
window.handleDownloadClick = handleDownloadClick;
window.announce = announce;

// PWA Service Worker Registration (AI.md PART 16)
var serviceWorkerUpdateAccepted = false;
var serviceWorkerReloading = false;
var serviceWorkerReloadTimer = null;

var clientWatchdog = window.setTimeout(function() {
    var recoveryKey = 'vidveil_recovered';
    var alreadyRecovered = false;
    try {
        alreadyRecovered = window.sessionStorage.getItem(recoveryKey) === '1';
    } catch (_) {
        alreadyRecovered = true;
    }
    if (alreadyRecovered) {
        var translations = getAppI18n();
        var main = document.createElement('main');
        var heading = document.createElement('h1');
        var message = document.createElement('p');
        var reload = document.createElement('a');
        heading.textContent = translations.offlineHeading || 'The site did not respond';
        message.textContent = translations.offlineMessage || 'This page could not be loaded. Check your connection and try again.';
        reload.href = window.location.href;
        reload.textContent = translations.offlineReload || 'Reload';
        main.appendChild(heading);
        main.appendChild(message);
        main.appendChild(reload);
        document.body.replaceChildren(main);
        return;
    }
    try {
        window.sessionStorage.setItem(recoveryKey, '1');
    } catch (_) {
        // Continue recovery even when session storage is unavailable.
    }
    var cleanup = Promise.all([
        ('serviceWorker' in navigator)
            ? navigator.serviceWorker.getRegistrations().then(function(registrations) {
                return Promise.all(registrations.map(function(registration) {
                    return registration.unregister().catch(function() {});
                }));
            }).catch(function() {})
            : Promise.resolve(),
        ('caches' in window)
            ? caches.keys().then(function(keys) {
                return Promise.all(keys.map(function(key) { return caches.delete(key); }));
            }).catch(function() {})
            : Promise.resolve()
    ]);
    Promise.race([cleanup, new Promise(function(resolve) { window.setTimeout(resolve, 2000); })])
        .then(function() { window.location.reload(); });
}, 10000);
function finishClientStartup() {
    window.clearTimeout(clientWatchdog);
    try {
        window.sessionStorage.removeItem('vidveil_recovered');
    } catch (_) {
        // The recovery marker is optional when session storage is unavailable.
    }
}
window.addEventListener('load', finishClientStartup, { once: true });

function offlineVariant() {
    var meta = document.querySelector('meta[name="offline-variant"]');
    return meta ? meta.content : '';
}

function notifyOfflineVariant(worker) {
    if (!('serviceWorker' in navigator)) return;
    var target = worker || navigator.serviceWorker.controller;
    if (!target) return;
    target.postMessage({ type: 'OFFLINE_VARIANT', variant: offlineVariant() });
}

function storeOfflineStrings() {
    if (!('caches' in window)) return;
    var translations = getAppI18n();
    if (!translations.offlineTitle || !translations.offlineHeading ||
        !translations.offlineMessage || !translations.offlineReload) return;
    var strings = {
        lang: document.documentElement.lang || 'en',
        dir: document.documentElement.dir || 'ltr',
        title: translations.offlineTitle,
        heading: translations.offlineHeading,
        message: translations.offlineMessage,
        reload: translations.offlineReload
    };
    var request = new Request(new URL('/offline-strings.json', window.location.origin).href, { method: 'GET' });
    var response = new Response(JSON.stringify(strings), {
        headers: { 'Content-Type': 'application/json; charset=utf-8' }
    });
    caches.open('vidveil-offline-strings').then(function(cache) {
        return cache.put(request, response);
    }).catch(function() {});
}

function reloadAfterServiceWorkerUpdate() {
    if (serviceWorkerReloading) { return; }
    serviceWorkerReloading = true;
    if (serviceWorkerReloadTimer) {
        clearTimeout(serviceWorkerReloadTimer);
        serviceWorkerReloadTimer = null;
    }
    window.location.reload();
}

if ('serviceWorker' in navigator) {
    navigator.serviceWorker.addEventListener('controllerchange', function() {
        notifyOfflineVariant();
        if (serviceWorkerUpdateAccepted) {
            reloadAfterServiceWorkerUpdate();
        }
    });
    navigator.serviceWorker.register('/sw.js', { scope: '/' })
        .then(function(registration) {
            notifyOfflineVariant(registration.active);
        })
        .catch(function() {});
    navigator.serviceWorker.ready.then(function(registration) {
        notifyOfflineVariant(registration.active);
    }).catch(function() {});
}
storeOfflineStrings();

// Offline / online indicator (AI.md PART 16)
window.addEventListener('online', function() {
    var indicator = document.getElementById('offline-indicator');
    if (indicator) { indicator.hidden = true; }
});
window.addEventListener('offline', function() {
    var indicator = document.getElementById('offline-indicator');
    if (!indicator) {
        indicator = document.createElement('div');
        indicator.id = 'offline-indicator';
        indicator.className = 'offline-banner';
        indicator.textContent = getAppI18n().offlineMessage;
        document.body.insertBefore(indicator, document.body.firstChild);
    }
    indicator.hidden = false;
});

// Admin globals — read from data attributes on <body> (set by admin layout template)
(function() {
    var body = document.body;
    if (!body) { return; }
    var apiBase = body.getAttribute('data-api-base');
    var adminPath = body.getAttribute('data-admin-path');
    if (apiBase)   { window.API_BASE   = apiBase; }
    if (adminPath) { window.ADMIN_PATH = adminPath; }
}());

// Copy button handler (AI.md PART 16: code-block copy button)
// Handles data-js-copy controls with data-copy or preceding .code-content value.
document.addEventListener('click', function(e) {
    var btn = e.target.closest('[data-js-copy]');
    if (!btn) { return; }
    var text = btn.dataset.copy;
    if (!text) {
        var prev = btn.previousElementSibling;
        if (prev) { text = prev.textContent; }
    }
    if (!text) { return; }
    var i18n = getAppI18n();
    var label = btn.querySelector('.copy-text, [aria-live="polite"]');
    var icon = btn.querySelector('.copy-icon');
    var originalLabel = label ? label.textContent : '';
    var originalIcon = icon ? icon.textContent : '';
    var originalButtonText = btn.textContent;
    var copiedLabel = btn.dataset.copySuccess || i18n.copySuccess || 'Copied!';
    var failedLabel = btn.dataset.copyFailed || i18n.copyFailed || 'Copy failed';

    function finishCopy(success) {
        if (label) { label.textContent = success ? copiedLabel : failedLabel; }
        else { btn.textContent = success ? copiedLabel : failedLabel; }
        if (icon) { icon.textContent = success ? '✓' : originalIcon; }
        btn.classList.toggle('copied', success);
        btn.classList.toggle('copy-failed', !success);
        window.setTimeout(function() {
            if (label) { label.textContent = originalLabel; }
            else { btn.textContent = originalButtonText; }
            if (icon) { icon.textContent = originalIcon; }
            btn.classList.remove('copied', 'copy-failed');
        }, 2000);
    }

    function fallbackCopy() {
        var ta = document.createElement('textarea');
        ta.className = 'copy-helper-input';
        ta.value = text;
        document.body.appendChild(ta);
        ta.select();
        var copied = false;
        try { copied = document.execCommand('copy'); } catch (error) { copied = false; }
        document.body.removeChild(ta);
        return copied ? Promise.resolve() : Promise.reject(new Error('copy failed'));
    }

    var write = navigator.clipboard && navigator.clipboard.writeText
        ? navigator.clipboard.writeText(text)
        : fallbackCopy();
    Promise.resolve(write).then(function() {
        finishCopy(true);
    }).catch(function() {
        finishCopy(false);
    });
});

// PWA install prompt (AI.md PART 16)
var deferredPrompt = null;
window.addEventListener('beforeinstallprompt', function(e) {
    e.preventDefault();
    deferredPrompt = e;
    var installBtn = document.getElementById('pwa-install-btn');
    if (installBtn) { installBtn.hidden = false; }
});
window.addEventListener('appinstalled', function() {
    deferredPrompt = null;
    var installBtn = document.getElementById('pwa-install-btn');
    if (installBtn) { installBtn.hidden = true; }
});

// App update notification (AI.md PART 16: service worker update flow)
function showUpdateNotification() {
    if (document.getElementById('update-banner')) { return; }
    var dock = document.getElementById('banner-dock');
    if (!dock) { return; }
    var banner = document.createElement('div');
    banner.id = 'update-banner';
    banner.className = 'update-banner';
    var message = document.createElement('span');
    message.textContent = dock.dataset.updateAvailable || '';
    var update = document.createElement('button');
    update.type = 'button';
    update.dataset.action = 'update-app';
    update.className = 'btn btn-primary btn-sm';
    update.textContent = dock.dataset.updateNow || '';
    var dismiss = document.createElement('button');
    dismiss.type = 'button';
    dismiss.dataset.action = 'dismiss-update';
    dismiss.className = 'btn btn-secondary btn-sm';
    dismiss.textContent = dock.dataset.updateLater || '';
    banner.appendChild(message);
    banner.appendChild(update);
    banner.appendChild(dismiss);
    dock.appendChild(banner);
}

function updateApp() {
    serviceWorkerUpdateAccepted = true;
    serviceWorkerReloadTimer = setTimeout(reloadAfterServiceWorkerUpdate, 5000);
    if (!('serviceWorker' in navigator)) {
        reloadAfterServiceWorkerUpdate();
        return;
    }
    navigator.serviceWorker.ready.then(function(reg) {
        if (reg.waiting) {
            reg.waiting.postMessage({ type: 'SKIP_WAITING' });
        } else {
            reloadAfterServiceWorkerUpdate();
        }
    }).catch(reloadAfterServiceWorkerUpdate);
}

// Check for SW updates and notify user (AI.md PART 16)
if ('serviceWorker' in navigator) {
    navigator.serviceWorker.ready.then(function(reg) {
        reg.addEventListener('updatefound', function() {
            var newWorker = reg.installing;
            if (!newWorker) { return; }
            newWorker.addEventListener('statechange', function() {
                if (newWorker.state === 'installed' && navigator.serviceWorker.controller) {
                    showUpdateNotification();
                }
            });
        });
    });
}

window.showUpdateNotification = showUpdateNotification;
window.updateApp = updateApp;

// ============================================================================
// Announcement Banner Dismissal (AI.md PART 16)
// Enhancement only — the POST form works without JS (server appends id to cookie)
// ============================================================================
(function() {
    'use strict';
    // Intercept dismiss forms to avoid a full page reload while keeping the
    // dismissed_announcements cookie so the server never renders them again.
    // Dismissal is keyed on the announcement id — changing the id resets dismissals.
    document.querySelectorAll('.site-banner .site-banner-dismiss').forEach(function(form) {
        form.addEventListener('submit', function(event) {
            event.preventDefault();
            var banner = form.closest('.site-banner');
            if (!banner) return;
            var id = banner.dataset.announcementId;
            if (!id) return;
            var match = document.cookie.match(/(?:^|;\s*)dismissed_announcements=([^;]*)/);
            var ids = match ? decodeURIComponent(match[1]).split(',').filter(Boolean) : [];
            if (ids.indexOf(id) === -1) {
                ids.push(id);
            }
            document.cookie = 'dismissed_announcements=' + encodeURIComponent(ids.join(',')) +
                '; path=/; max-age=31536000; SameSite=Lax; Secure';
            banner.remove();
        });
    });
})();

// ============================================================================
// CSP-safe delegated dispatchers (AI.md PART 11: script-src 'self')
// All inline event handlers were migrated here. Elements carry data-action
// (plus data-* args) and are wired through these document-level listeners.
// ============================================================================

// Run fn once the DOM is ready (app.js loads at end of <body>).
function onReady(fn) {
    if (document.readyState === 'loading') {
        document.addEventListener('DOMContentLoaded', fn);
    } else {
        fn();
    }
}

// Where to send the user after closing/saving preferences — the page they
// arrived from, captured server-side (Referer, validated by safeReturnPath
// in handlers.go) and threaded onto #preferences-form as data-return-to.
// Deterministic by design: window.history.back() was tried here previously
// but silently did nothing useful when history.length was 1 (direct URL,
// bookmark, new tab) or when the prior entry was /server/preferences itself.
function preferencesReturnTo() {
    var form = document.getElementById('preferences-form');
    var target = form && form.dataset.returnTo;
    return target || '/';
}

// Delegated click actions. Returns true when handled. Card-menu actions
// (newtab/copy/favorite) are intentionally not claimed here so the existing
// card-menu dispatcher handles them.
function dispatchClickAction(el, e) {
    switch (el.dataset.action) {
        case 'leave-site':
            window.location.href = 'https://www.google.com';
            return true;
        case 'close-dialog': {
            var dlg = el.closest('dialog');
            if (dlg) dlg.close();
            return true;
        }
        case 'close-toast': {
            var toast = el.closest('.toast');
            if (toast) dismissToast(toast);
            return true;
        }
        case 'back':
            if (window.history.length > 1) {
                window.history.back();
            } else {
                window.location.href = '/';
            }
            return true;
        case 'reload':
            location.reload();
            return true;
        case 'update-app':
            updateApp();
            return true;
        case 'dismiss-update':
            if (el.parentElement) el.parentElement.remove();
            return true;
        case 'home-clear-history':
            if (window.Vidveil && window.Vidveil.Home) window.Vidveil.Home.clearHistory();
            return true;
        case 'home-remove-history':
            e.preventDefault();
            if (window.Vidveil && window.Vidveil.Home) window.Vidveil.Home.removeFromHistory(el.dataset.query || '');
            return true;
        case 'search-spinner':
            // On a history <a>: show spinner, allow navigation to continue.
            showSearchSpinner(el, e);
            return true;
        case 'close-prefs':
            window.location.href = preferencesReturnTo();
            return true;
        case 'export-history':
            if (typeof window.exportHistory === 'function') window.exportHistory();
            return true;
        case 'clear-history':
            if (typeof window.clearHistory === 'function') window.clearHistory();
            return true;
        case 'select-all-engines':
            if (typeof window.selectAllEngines === 'function') window.selectAllEngines();
            return true;
        case 'select-none-engines':
            if (typeof window.selectNoneEngines === 'function') window.selectNoneEngines();
            return true;
        case 'reset-preferences':
            if (typeof window.resetPreferences === 'function') window.resetPreferences();
            return true;
        case 'copy-field': {
            var targetId = el.dataset.target;
            var field = targetId ? document.getElementById(targetId) : null;
            var copyMsg = 'Copied!';
            var copyIsland = document.getElementById('preferences-export-i18n');
            if (copyIsland) {
                try { copyMsg = JSON.parse(copyIsland.textContent).copied || copyMsg; } catch (e) {}
            }
            if (field && navigator.clipboard && navigator.clipboard.writeText) {
                navigator.clipboard.writeText(field.value).then(function() {
                    showNotification(copyMsg, 'success');
                });
            } else if (field) {
                field.select();
            }
            return true;
        }
        default:
            return false;
    }
}

// Delegated change actions (no pre-existing change dispatcher to extend).
document.addEventListener('change', function(e) {
    var el = e.target.closest('[data-action]');
    if (!el) return;
    switch (el.dataset.action) {
        case 'filter-change':
            handleFilterChange();
            break;
        case 'preview-first':
            updatePreviewFirst(el.checked);
            break;
        case 'toggle-all-sources':
            toggleAllSources(el.checked);
            break;
        case 'source-filter-change':
            updateSourceFilter();
            break;
        case 'import-history':
            if (typeof window.importHistory === 'function') window.importHistory(el.files[0]);
            break;
    }
});

// Reads the #search-i18n data island rendered by search.tmpl.
function getSearchI18n() {
    var el = document.getElementById('search-i18n');
    if (!el) return {};
    try {
        return JSON.parse(el.textContent || '{}');
    } catch (e) {
        return {};
    }
}

// Substitutes the single placeholder verb in a translated string (the same
// {count} that the Go side fills server-side) with a client-side value, so the
// count/time labels stay translated while results stream in. Falls back to
// the bare value when the key is missing from the #search-i18n payload.
function fmtI18n(tpl, values) {
    if (!tpl) return String(values);
    var replacements = values && typeof values === 'object' ? values : null;
    var usedScalar = false;
    return tpl.replace(/\{([A-Za-z][A-Za-z0-9_]*)\}/g, function(placeholder, name) {
        if (replacements && Object.prototype.hasOwnProperty.call(replacements, name)) {
            return String(replacements[name]);
        }
        if (!replacements && !usedScalar) {
            usedScalar = true;
            return String(values);
        }
        return placeholder;
    });
}

// Shows the in-body "no results" state. Reuses the server-rendered
// #no-results-message element when present (initial zero-result page load);
// creates it in place, right after #search-meta, when a later client-side
// re-search (filter/sort change) finds zero results and the element was
// never server-rendered. Always lands inside <main>, never near the footer.
function showNoResultsMessage() {
    var i18n = getSearchI18n();
    var el = document.getElementById('no-results-message');
    if (!el) {
        el = document.createElement('div');
        el.id = 'no-results-message';
        el.className = 'empty-state no-results';
        el.setAttribute('role', 'status');
        el.setAttribute('aria-live', 'polite');
        var meta = document.getElementById('search-meta');
        if (meta && meta.parentNode) {
            meta.parentNode.insertBefore(el, meta.nextSibling);
        } else {
            var main = document.getElementById('main-content');
            if (main) main.appendChild(el);
        }
    }
    // Rebuild the documented empty-state structure (icon + title + message)
    // so the client-rendered state matches the server-rendered one exactly.
    el.textContent = '';
    var icon = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
    icon.setAttribute('class', 'empty-state-icon');
    icon.setAttribute('viewBox', '0 0 24 24');
    icon.setAttribute('fill', 'none');
    icon.setAttribute('stroke', 'currentColor');
    icon.setAttribute('stroke-width', '2');
    icon.setAttribute('aria-hidden', 'true');
    var circle = document.createElementNS('http://www.w3.org/2000/svg', 'circle');
    circle.setAttribute('cx', '11');
    circle.setAttribute('cy', '11');
    circle.setAttribute('r', '8');
    var line = document.createElementNS('http://www.w3.org/2000/svg', 'line');
    line.setAttribute('x1', '21');
    line.setAttribute('y1', '21');
    line.setAttribute('x2', '16.65');
    line.setAttribute('y2', '16.65');
    icon.appendChild(circle);
    icon.appendChild(line);
    var title = document.createElement('h3');
    title.className = 'empty-state-title';
    title.textContent = i18n.noResults || '';
    var hint = document.createElement('p');
    hint.className = 'empty-state-message';
    hint.textContent = i18n.noResultsHint || '';
    el.appendChild(icon);
    el.appendChild(title);
    el.appendChild(hint);
    el.classList.remove('hidden');
}

// Hides/clears the "no results" state left over from a previous search.
function hideNoResultsMessage() {
    var el = document.getElementById('no-results-message');
    if (el) el.classList.add('hidden');
}

// Delegated submit actions.
function getFavoritesI18n() {
    var el = document.getElementById('favorites-i18n') || document.getElementById('preferences-i18n');
    if (!el) return {};
    try {
        return JSON.parse(el.textContent || '{}');
    } catch (e) {
        return {};
    }
}

function updateFavoritesCountLabel(count) {
    var i18n = getFavoritesI18n();
    // /favorites page label.
    var label = document.getElementById('favorites-count-label');
    if (label) {
        label.textContent = count === 1 ? (i18n.countSingular || i18n.favCountSingular || String(count)) :
            i18n.countPlural.replace('{count}', count);
    }
    // Preferences page count span (server-supplied data-format, e.g. "{count} favorites").
    var prefsCount = document.getElementById('favorites-count');
    if (prefsCount) {
        var fmt = prefsCount.getAttribute('data-format') || '{count}';
        prefsCount.textContent = fmt.replace('{count}', count);
    }
}

// Rebuilds the /favorites page grid from the resolved favorites list.
// Called after ensureLoaded() to refresh the server-rendered list after an
// API mutation without requiring a page reload.
function renderFavoritesGrid(list) {
    var grid = document.getElementById('favorites-grid');
    if (!grid) {
        return;
    }
    list = list || [];

    // Skip the rebuild when the server-rendered grid already matches —
    // avoids flicker (thumbnail reload, lost scroll position) on the common
    // case where nothing needed restoring.
    var rendered = {};
    var renderedCount = 0;
    // Each server-rendered favorite also puts data-fav-id on its remove
    // button. Count cards only, or the matching check always fails and
    // needlessly destroys the server-rendered grid during enhancement.
    grid.querySelectorAll('.video-card[data-fav-id]').forEach(function(card) {
        rendered[card.getAttribute('data-fav-id')] = true;
        renderedCount++;
    });
    var same = list.length === renderedCount &&
        list.every(function(f) { return rendered[String(f.id)]; });
    if (same) {
        grid.querySelectorAll('.video-card').forEach(setupFavoriteCardPreview);
        return;
    }

    var i18n = getFavoritesI18n();
    var removeLabel = i18n.remove;
    var untitledLabel = i18n.untitled || 'Untitled';
    var csrf = getCsrfToken();
    grid.innerHTML = '';
    list.forEach(function(f) {
        var card = document.createElement('div');
        card.className = 'video-card';
        card.setAttribute('role', 'listitem');
        card.setAttribute('data-source', f.source || '');
        card.setAttribute('data-fav-id', f.id);
        var targetAttr = userPrefs.openNewTab !== false ? ' target="_blank"' : '';
        var html = '<a href="' + escapeHtmlUtil(f.url) + '"' + targetAttr + ' rel="noopener noreferrer nofollow" aria-label="' +
            escapeHtmlUtil((f.title || untitledLabel) + ' - ' + (f.source || '')) + '">';
        var favoriteThumb = f.thumbnail ? apiURL('/proxy/thumbnails?url=' + encodeURIComponent(f.thumbnail)) : '/static/images/placeholder.svg';
        var favoritePreview = f.preview_url ? apiURL('/proxy/videos?url=' + encodeURIComponent(f.preview_url)) : '';
        html += '<div class="thumb-container"' + (favoritePreview ? ' data-preview="' + escapeHtmlUtil(favoritePreview) + '"' : '') + '>';
        html += '<img class="thumb-static" src="' + escapeHtmlUtil(favoriteThumb) + '" alt="" loading="lazy" data-fallback="/static/images/placeholder.svg">';
        if (favoritePreview) {
            html += '<video class="thumb-preview" src="' + escapeHtmlUtil(favoritePreview) + '" muted loop playsinline preload="none"></video>';
        }
        html += '</div>';
        html += '<div class="video-info"><h3 class="video-title">' + escapeHtmlUtil(f.title || untitledLabel) +
            '</h3><p class="video-source">' + escapeHtmlUtil(f.source || '') + '</p></div></a>';
        html += '<form action="/favorites" method="post" class="favorite-remove-form" data-action="remove-fav-form">';
        if (csrf) {
            html += '<input type="hidden" name="csrf_token" value="' + escapeHtmlUtil(csrf) + '">';
        }
        html += '<input type="hidden" name="_method" value="DELETE">';
        html += '<input type="hidden" name="id" value="' + escapeHtmlUtil(String(f.id)) + '">';
        html += '<button type="submit" class="video-card-fav-btn video-card-fav-btn--active" data-fav-id="' +
            escapeHtmlUtil(String(f.id)) + '" aria-label="' + escapeHtmlUtil(removeLabel) + '" title="' +
            escapeHtmlUtil(removeLabel) + '">&#9733;</button></form>';
        card.innerHTML = html;
        grid.appendChild(card);
        setupFavoriteCardPreview(card);
    });

    var empty = document.getElementById('favorites-empty');
    if (empty) {
        empty.hidden = list.length > 0;
    }
    updateFavoritesCountLabel(list.length);
}
window.renderFavoritesGrid = renderFavoritesGrid;

function setupFavoriteCardPreview(card) {
    var container = card.querySelector('.thumb-container[data-preview]');
    if (!container || container.dataset.previewReady === 'true') return;
    var video = container.querySelector('.thumb-preview');
    var image = container.querySelector('.thumb-static');
    if (!video || !image) return;

    container.dataset.previewReady = 'true';
    var prefs = getPreferences();
    var hoverCapable = window.matchMedia('(hover: hover) and (pointer: fine)').matches;
    var failed = false;
    var timer;
    var playing = false;

    function stopPreview() {
        clearTimeout(timer);
        video.classList.remove('is-previewing');
        image.classList.remove('is-previewing');
        video.pause();
        video.currentTime = 0;
        playing = false;
    }

    function startPreview() {
        if (failed || playing) return;
        video.classList.add('is-previewing');
        image.classList.add('is-previewing');
        video.play().then(function() {
            playing = true;
        }).catch(function() {
            failed = true;
            stopPreview();
            video.style.display = 'none';
            container.removeAttribute('data-preview');
        });
    }

    video.addEventListener('error', function() {
        failed = true;
        video.style.display = 'none';
        container.removeAttribute('data-preview');
    });

    if (hoverCapable && prefs.autoplayPreview !== false) {
        var delay = parseInt(prefs.previewDelay, 10);
        if (Number.isNaN(delay)) delay = 0;
        container.addEventListener('mouseenter', function() {
            if (!failed) timer = setTimeout(startPreview, Math.max(0, delay));
        });
        container.addEventListener('mouseleave', stopPreview);
        return;
    }

    if (!hoverCapable) {
        var startX = 0;
        var startY = 0;
        container.addEventListener('touchstart', function(event) {
            startX = event.touches[0].clientX;
            startY = event.touches[0].clientY;
        }, {passive: true});
        container.addEventListener('touchend', function(event) {
            var dx = event.changedTouches[0].clientX - startX;
            var dy = Math.abs(event.changedTouches[0].clientY - startY);
            if (dy < 50 && dx > 50) {
                event.preventDefault();
                startPreview();
                timer = setTimeout(stopPreview, 8000);
            } else if (dy < 50 && dx < -50) {
                event.preventDefault();
                stopPreview();
            }
        });
    }
}

// Every native form submits once; buttons remain enabled so their name/value
// stays in FormData and the browser can complete native navigation.
function setSubmitBusy(form, busy) {
    if (!form || !form.elements) return;
    if (busy) form.dataset.submitting = 'true';
    else delete form.dataset.submitting;
    Array.from(form.elements).filter(function(element) { return element.type === 'submit'; }).forEach(function(button) {
        if (busy) {
            if (button.dataset.idleText === undefined) {
                button.dataset.idleText = button.textContent;
                if (button.hasAttribute('aria-label')) button.dataset.idleAriaLabel = button.getAttribute('aria-label');
            }
            button.style.minWidth = button.getBoundingClientRect().width + 'px';
            button.setAttribute('aria-busy', 'true');
            button.setAttribute('aria-disabled', 'true');
            var loadingText = button.dataset.loadingText || getAppI18n().submitting || 'Submitting...';
            button.setAttribute('aria-label', loadingText);
            if (button.tagName === 'INPUT') {
                var indicator = button.nextElementSibling;
                if (!indicator || indicator.dataset.submitStatus !== 'true') {
                    indicator = document.createElement('span');
                    indicator.className = 'status-text';
                    indicator.setAttribute('role', 'status');
                    indicator.dataset.submitStatus = 'true';
                    var spinner = document.createElement('span');
                    spinner.className = 'btn-spinner';
                    spinner.setAttribute('aria-hidden', 'true');
                    indicator.appendChild(spinner);
                    button.insertAdjacentElement('afterend', indicator);
                }
                var spinner = indicator.querySelector('.btn-spinner');
                indicator.replaceChildren(document.createTextNode(loadingText), spinner);
            } else {
                button.textContent = loadingText;
            }
        } else {
            button.removeAttribute('aria-busy');
            button.removeAttribute('aria-disabled');
            if (button.dataset.idleAriaLabel !== undefined) {
                button.setAttribute('aria-label', button.dataset.idleAriaLabel);
                delete button.dataset.idleAriaLabel;
            } else {
                button.removeAttribute('aria-label');
            }
            var indicator = button.nextElementSibling;
            if (button.tagName === 'INPUT' && indicator && indicator.dataset.submitStatus === 'true') indicator.remove();
            if (button.dataset.idleText !== undefined) {
                if (button.tagName !== 'INPUT') button.textContent = button.dataset.idleText;
                delete button.dataset.idleText;
            }
            button.style.minWidth = '';
        }
    });
}
window.restoreSubmitButton = function(button) {
    if (button && button.form) setSubmitBusy(button.form, false);
};

document.addEventListener('submit', function(event) {
    var form = event.target;
    if (!form || !form.elements || form.method === 'dialog') return;
    if (form.dataset.submitting) {
        event.preventDefault();
        return;
    }
    setSubmitBusy(form, true);
}, true);

window.addEventListener('pageshow', function(event) {
    if (!event.persisted) return;
    document.querySelectorAll('form[data-submitting]').forEach(function(form) {
        setSubmitBusy(form, false);
    });
});

document.addEventListener('submit', function(e) {
    var form = e.target;
    var el = e.target.closest('[data-action]');
    if (!el) return;
    if (el.dataset.action === 'search-submit') {
        if (handleSearchSubmit(el) === false) {
            e.preventDefault();
        }
    }
    if (el.dataset.action === 'filters-submit') {
        // #filters-form (search-results page only) posts GET /search with
        // duration/quality/sort/engines - works with JS disabled. With JS,
        // intercept and re-fetch via the same server-authoritative path
        // (refetchSearchResults) instead of a full page reload.
        if (window.Vidveil && window.Vidveil.Search && window.Vidveil.Search.refetch) {
            e.preventDefault();
            window.Vidveil.Search.refetch();
        }
    }
    if (el.dataset.action === 'remove-fav-form') {
        // Server-rendered form works without JS via a full POST + redirect.
        // With JS, intercept and remove the card in place (no reload).
        e.preventDefault();
        var idInput = el.querySelector('input[name="id"]');
        var id = idInput ? idInput.value : '';
        if (!id) {
            el.submit();
            return;
        }
        window.Vidveil.Favorites.removeById(id).then(function() {
            var card = el.closest('.video-card');
            if (card) card.remove();
            var grid = document.getElementById('favorites-grid');
            var count = grid ? grid.querySelectorAll('.video-card').length : 0;
            updateFavoritesCountLabel(count);
            if (grid && count === 0) {
                var empty = document.getElementById('favorites-empty');
                if (empty) empty.hidden = false;
            }
        }).catch(function() {
            el.submit();
        }).finally(function() {
            setSubmitBusy(el, false);
        });
    }
    if (el.dataset.action === 'favorite-toggle-form') {
        // Server-rendered form on the search results page works without JS
        // via a full POST + redirect back to the same results page. With JS,
        // intercept and toggle the star in place (no reload).
        e.preventDefault();
        var urlInput = el.querySelector('input[name="url"]');
        var titleInput = el.querySelector('input[name="title"]');
        var thumbInput = el.querySelector('input[name="thumbnail"]');
        var previewInput = el.querySelector('input[name="preview_url"]');
        var sourceInput = el.querySelector('input[name="source"]');
        if (!urlInput) {
            el.submit();
            return;
        }
        var video = {
            url: urlInput.value,
            title: titleInput ? titleInput.value : '',
            thumbnail: thumbInput ? thumbInput.value : '',
            preview_url: previewInput ? previewInput.value : '',
            source: sourceInput ? sourceInput.value : ''
        };
        var btn = el.querySelector('button[type="submit"]');
        window.Vidveil.Favorites.toggle(video).then(function(added) {
            var i18n = getFavoritesI18n();
            if (btn) {
                btn.classList.toggle('video-card-fav-btn--active', added);
                var label = added ? i18n.remove : i18n.add;
                btn.setAttribute('aria-label', label);
                btn.setAttribute('title', label);
            }
            var methodInput = el.querySelector('input[name="_method"]');
            if (added) {
                if (!methodInput) {
                    methodInput = document.createElement('input');
                    methodInput.type = 'hidden';
                    methodInput.name = '_method';
                    el.appendChild(methodInput);
                }
                methodInput.value = 'DELETE';
            } else if (methodInput) {
                methodInput.remove();
            }
        }).catch(function() {
            el.submit();
        }).finally(function() {
            setSubmitBusy(el, false);
        });
    }
});

// Image fallback (replaces inline onerror; error does not bubble, use capture).
document.addEventListener('error', function(e) {
    var img = e.target;
    if (!img || img.tagName !== 'IMG') return;
    var fb = img.getAttribute('data-fallback');
    if (!fb || img.getAttribute('data-fallback-applied') === '1') return;
    img.setAttribute('data-fallback-applied', '1');
    img.src = fb;
}, true);

// ============================================================================
// JS-only controls. Elements marked data-js-only ship hidden in the server
// -rendered HTML and are revealed here, so a no-JS visitor never sees a
// control that cannot work (e.g. the error page "Go Back" button).
// ============================================================================
(function() {
    onReady(function() {
        var controls = document.querySelectorAll('[data-js-only]');
        for (var i = 0; i < controls.length; i++) {
            controls[i].removeAttribute('hidden');
        }
    });
})();

// ============================================================================
// Health page auto-refresh (moved from healthz.tmpl) — runs only on /healthz
// ============================================================================
(function() {
    onReady(function() {
        var countdown = document.getElementById('countdown');
        if (!countdown) return;
        var seconds = 30;

        function statusClass(val) { return val === 'ok' ? 'status-ok' : 'status-error'; }
        function statusLabel(val) { return val === 'ok' ? '✅ OK' : '❌ Error'; }

        function applyUpdate(d) {
            var banner = document.querySelector('.status-banner');
            if (banner) {
                banner.className = 'status-banner status-' + (d.status === 'healthy' ? 'healthy' : d.status === 'unhealthy' ? 'unhealthy' : 'degraded');
                var icon = banner.querySelector('.status-icon');
                var text = banner.querySelector('.status-text');
                if (icon) icon.textContent = d.status === 'healthy' ? '✅' : d.status === 'unhealthy' ? '🔴' : '⚠️';
                if (text) text.textContent = d.status === 'healthy' ? 'All Systems Operational' : d.status === 'unhealthy' ? 'System Unhealthy' : 'System Degraded';
            }
            var checks = d.checks || {};
            var checkMap = {database: '🗄️ Database', cache: '💾 Cache', disk: '💿 Disk', scheduler: '⏰ Scheduler'};
            document.querySelectorAll('.checks-table tbody tr').forEach(function(row) {
                var label = row.cells[0] && row.cells[0].textContent.trim();
                for (var key in checkMap) {
                    if (checkMap.hasOwnProperty(key) && label === checkMap[key] && row.cells[1]) {
                        row.cells[1].className = statusClass(checks[key]);
                        row.cells[1].textContent = statusLabel(checks[key]);
                    }
                }
            });
            var stats = d.stats || {};
            var statRows = document.querySelectorAll('.stats-grid dd');
            if (statRows[0]) statRows[0].textContent = stats.requests_total || 0;
            if (statRows[1]) statRows[1].textContent = stats.requests_24h || 0;
            if (statRows[2]) statRows[2].textContent = stats.active_connections || 0;
            var ts = document.getElementById('hz-timestamp');
            if (ts && d.timestamp) {
                var dt = new Date(d.timestamp);
                ts.setAttribute('datetime', d.timestamp);
                ts.textContent = dt.toLocaleString();
            }
        }

        setInterval(function() {
            seconds--;
            if (countdown) countdown.textContent = seconds;
            if (seconds <= 0) {
                seconds = 30;
                fetch('/healthz', {cache: 'no-store', headers: {'Accept': 'application/json'}})
                    .then(function(r) { return r.json(); })
                    .then(applyUpdate)
                    .catch(function() { location.reload(); });
            }
        }, 1000);
    });
})();

// ============================================================================
// Preferences page (moved from preferences.tmpl) — runs only on /server/preferences
// i18n strings come from the #preferences-i18n data island.
// ============================================================================
(function() {
    onReady(function() {
        var form = document.getElementById('preferences-form');
        if (!form) return;

        var i18n = {};
        var island = document.getElementById('preferences-i18n');
        if (island) {
            try { i18n = JSON.parse(island.textContent); } catch (e) { i18n = {}; }
        }

        var HISTORY_KEY = 'vidveil_history';

        var defaults = {
            theme: 'auto',
            gridDensity: 'default',
            thumbnailSize: 'medium',
            autoplayPreview: true,
            previewDelay: '0',
            resultsPerPage: '0',
            openNewTab: true,
            previewFirst: true,
            showAIContent: false,
            defaultDuration: '',
            minQuality: '360',
            defaultSort: '',
            minDuration: '600',
            maxHistory: '0',
            autoClearHistory: '0',
            useTor: false,
            engines: []
        };

        function loadPreferences() {
            var prefs = readPreferenceCookies(defaults);

            document.cookie.split(';').forEach(function(cookie) {
                var name = cookie.split('=')[0].trim();
                if (/^vidveil_pref_engine_[a-z0-9_]+$/.test(name)) {
                    document.cookie = name + '=; path=/; max-age=0; SameSite=Lax' + (window.location.protocol === 'https:' ? '; Secure' : '');
                }
            });

            document.getElementById('theme').value = prefs.theme;
            document.documentElement.classList.remove('theme-dark', 'theme-light', 'theme-auto');
            document.documentElement.classList.add('theme-' + prefs.theme);
            document.getElementById('grid-density').value = prefs.gridDensity;
            document.getElementById('thumbnail-size').value = prefs.thumbnailSize;

            document.getElementById('autoplay-preview').checked = prefs.autoplayPreview;
            document.getElementById('preview-delay').value = prefs.previewDelay;

            document.getElementById('results-per-page').value = getServerResultsPerPage(prefs.resultsPerPage);
            document.getElementById('open-new-tab').checked = prefs.openNewTab;

            document.getElementById('preview-first').checked = prefs.previewFirst;
            document.getElementById('show-ai-content').checked = prefs.showAIContent;
            document.getElementById('default-duration').value = prefs.defaultDuration;
            document.getElementById('min-quality').value = prefs.minQuality;
            document.getElementById('default-sort').value = prefs.defaultSort;
            document.getElementById('min-duration').value = prefs.minDuration;

            document.getElementById('max-history').value = prefs.maxHistory;
            document.getElementById('auto-clear-history').value = prefs.autoClearHistory;

            var torPreference = document.getElementById('use-tor');
            if (torPreference) torPreference.checked = prefs.useTor;

        }

        // Single-submit-only guard (AI.md PART 16: "Never let a single-submit
        // form button be clickable twice"). Without this, rapid repeat clicks
        // on Save each independently queue their own delayed navigate-away
        // call, so the redirect fires once per click instead of once total.
        var saving = false;

        function preparePreferencesSubmit(e) {
            if (e.submitter && e.submitter.name === 'action' && e.submitter.value === 'reset') return;
            if (saving) return;
            saving = true;

            var saveBtn = document.getElementById('preferences-save-btn');
            if (saveBtn) {
                saveBtn.disabled = true;
                saveBtn.textContent = i18n.saving;
            }

        }

        window.resetPreferences = function() {
            document.cookie.split(';').forEach(function(cookie) {
                var name = cookie.split('=')[0].trim();
                if (name === 'theme' || name === 'lang' || name.indexOf('vidveil_pref_') === 0) {
                    document.cookie = name + '=; path=/; max-age=0; SameSite=Lax';
                }
            });
            loadPreferences();
            showToast(i18n.resetDone, 'info');
        };

        window.selectAllEngines = function() {
            document.querySelectorAll('input[name="engines"]').forEach(function(cb) { cb.checked = true; });
            document.querySelectorAll('.tier-toggle input').forEach(function(cb) { cb.checked = true; });
        };
        window.selectNoneEngines = function() {
            document.querySelectorAll('input[name="engines"]').forEach(function(cb) { cb.checked = false; });
            document.querySelectorAll('.tier-toggle input').forEach(function(cb) { cb.checked = false; });
        };

        window.exportHistory = function() {
            var history = JSON.parse(localStorage.getItem(HISTORY_KEY) || '[]');
            downloadJSON(history, 'vidveil-history.json');
            showToast(i18n.historyExported, 'success');
        };

        window.importHistory = function(file) {
            if (!file) return;
            var reader = new FileReader();
            reader.onload = function(e) {
                try {
                    var data = JSON.parse(e.target.result);
                    if (Array.isArray(data)) {
                        localStorage.setItem(HISTORY_KEY, JSON.stringify(data));
                        showToast(i18n.historyImported.replace('{count}', data.length), 'success');
                    } else {
                        showToast(i18n.historyInvalidFile, 'error');
                    }
                } catch (err) {
                    showToast(i18n.historyParseFailed, 'error');
                }
            };
            reader.readAsText(file);
        };

        window.clearHistory = function() {
            showConfirm(i18n.historyClearConfirm, function () {
                localStorage.removeItem(HISTORY_KEY);
                showToast(i18n.historyCleared, 'info');
            });
        };

        function downloadJSON(data, filename) {
            var blob = new Blob([JSON.stringify(data, null, 2)], { type: 'application/json' });
            var url = URL.createObjectURL(blob);
            var a = document.createElement('a');
            a.href = url;
            a.download = filename;
            document.body.appendChild(a);
            a.click();
            document.body.removeChild(a);
            URL.revokeObjectURL(url);
        }

        document.getElementById('theme').addEventListener('change', function() {
            document.documentElement.classList.remove('theme-dark', 'theme-light', 'theme-auto');
            document.documentElement.classList.add('theme-' + this.value);
        });

        function initEngineTiers() {
            var container = document.getElementById('engine-tiers');
            var engines = container.querySelectorAll('.engine-toggle[data-tier]');

            var tiers = {};
            var tierNames = {
                1: i18n.tier1,
                2: i18n.tier2,
                3: i18n.tier3,
                4: i18n.tier4,
                5: i18n.tier5,
                6: i18n.tier6
            };

            engines.forEach(function(eng) {
                var tier = eng.dataset.tier;
                if (!tiers[tier]) tiers[tier] = [];
                tiers[tier].push(eng);
            });

            container.innerHTML = '';

            var sortedTiers = Object.keys(tiers).sort(function(a, b) { return parseInt(a) - parseInt(b); });

            sortedTiers.forEach(function(tier) {
                var tierEngines = tiers[tier];
                var tierName = tierNames[tier] || 'Tier ' + tier;

                var group = document.createElement('details');
                group.className = 'tier-group';
                group.dataset.tier = tier;

                var header = document.createElement('summary');
                header.className = 'tier-header';
                var toggleLabel = document.createElement('label');
                toggleLabel.className = 'toggle tier-toggle';
                var tierToggle = document.createElement('input');
                tierToggle.type = 'checkbox';
                tierToggle.dataset.tier = tier;
                var slider = document.createElement('span');
                slider.className = 'slider';
                var title = document.createElement('span');
                title.className = 'toggle-label';
                title.textContent = tierName + ' (' + tierEngines.length + ' ' + i18n.tierEngines + ')';
                toggleLabel.appendChild(tierToggle);
                toggleLabel.appendChild(slider);
                toggleLabel.appendChild(title);
                header.appendChild(toggleLabel);
                group.appendChild(header);

                var list = document.createElement('div');
                list.className = 'tier-engines';
                tierEngines.forEach(function(eng) {
                    eng.hidden = false;
                    list.appendChild(eng);
                });
                group.appendChild(list);

                container.appendChild(group);

                tierToggle.addEventListener('change', function() {
                    var checked = this.checked;
                    tierEngines.forEach(function(eng) {
                        eng.querySelector('input').checked = checked;
                    });
                });

                tierEngines.forEach(function(eng) {
                    eng.querySelector('input').addEventListener('change', function() {
                        var allChecked = tierEngines.every(function(en) { return en.querySelector('input').checked; });
                        var someChecked = tierEngines.some(function(en) { return en.querySelector('input').checked; });
                        tierToggle.checked = allChecked;
                        tierToggle.indeterminate = someChecked && !allChecked;
                    });
                });

                var allChecked = tierEngines.every(function(eng) { return eng.querySelector('input').checked; });
                var someChecked = tierEngines.some(function(eng) { return eng.querySelector('input').checked; });
                tierToggle.checked = allChecked;
                tierToggle.indeterminate = someChecked && !allChecked;
            });
        }

        form.dataset.managed = 'true';
        loadPreferences();
        initEngineTiers();
        form.addEventListener('submit', preparePreferencesSubmit);
    });
})();

// Optional enhancement per AI.md PART 16 — mirror the browser's native
// validationMessage into the styled .field-error element. Styling and
// submit-blocking already work with JS disabled via HTML5 + :user-invalid,
// so this only adds the message text. The 'invalid' and 'blur' events do not
// bubble, which is why these listeners are registered in the capture phase.
(function() {
    'use strict';

    var FIELD_SELECTOR = '.form-group input, .form-group select, .form-group textarea';

    function isField(el) {
        return el && el.matches && el.matches(FIELD_SELECTOR);
    }

    function fieldErrorFor(el) {
        if (!el || !el.id) return null;
        return document.getElementById(el.id + '-error');
    }

    function showError(el) {
        el.setAttribute('aria-invalid', 'true');
        var error = fieldErrorFor(el);
        if (!error) return;
        error.hidden = false;
        error.textContent = el.validationMessage;
    }

    function clearError(el) {
        el.setAttribute('aria-invalid', 'false');
        var error = fieldErrorFor(el);
        if (!error) return;
        error.hidden = true;
        error.textContent = '';
    }

    document.addEventListener('invalid', function(e) {
        if (!isField(e.target)) return;
        showError(e.target);
    }, true);

    // Validate on blur only — never while the user is still typing.
    document.addEventListener('blur', function(e) {
        var el = e.target;
        if (!isField(el) || !el.checkValidity) return;
        if (el.checkValidity()) {
            clearError(el);
        } else {
            showError(el);
        }
    }, true);

    // Clear the mirrored message as soon as the field becomes valid again.
    document.addEventListener('input', function(e) {
        var el = e.target;
        if (!isField(el) || !el.checkValidity) return;
        if (el.checkValidity()) clearError(el);
    }, true);
})();

// The native theme form is complete without JS; this sends the same POST in the background when JS is available.
onReady(function() {
    var themes = ['dark', 'light', 'auto'];
    function nextTheme(current) {
        return themes[(themes.indexOf(current) + 1) % themes.length];
    }
    document.querySelectorAll('.theme-toggle-form').forEach(function(form) {
        form.addEventListener('submit', async function(event) {
            event.preventDefault();
            var html = document.documentElement;
            var match = html.className.match(/\btheme-(dark|light|auto)\b/);
            var current = match ? match[1] : 'dark';
            var next = nextTheme(current);
            form.elements.theme.value = next;
            try {
                var response = await fetch(form.action, {
                    method: 'POST',
                    body: new FormData(form),
                    credentials: 'same-origin',
                    redirect: 'manual'
                });
                if (!response.ok && response.type !== 'opaqueredirect') {
                    throw new Error('theme preference request failed');
                }
                themes.forEach(function(theme) { html.classList.remove('theme-' + theme); });
                html.classList.add('theme-' + next);
                form.elements.theme.value = nextTheme(next);
            } catch (error) {
                form.submit();
            } finally {
                setSubmitBusy(form, false);
            }
        });
    });

});

onReady(function() {
    var locale = document.documentElement.lang;
    if (!locale) return;
    fetch('/locales/' + encodeURIComponent(locale) + '.json', {
        headers: { Accept: 'application/json' },
        credentials: 'same-origin'
    }).then(function(response) {
        if (!response.ok) throw new Error('locale catalog request failed');
        return response.json();
    }).then(function(catalog) {
        window.VidveilLocale = Object.freeze(catalog);
        document.dispatchEvent(new CustomEvent('vidveil:locale-ready', { detail: catalog }));
    }).catch(function(error) {
        console.warn('Unable to load the embedded locale catalog', error);
    });
});
