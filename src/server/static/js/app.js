// VidVeil - Frontend JavaScript
// AI.md PART 16: Single app.js file for all frontend functionality

// ============================================================================
// Theme Management - AI.md PART 16: Supports dark, light, auto modes
// ============================================================================
function getTheme() {
    var match = document.documentElement.className.match(/\btheme-(dark|light|auto)\b/);
    return match ? match[1] : 'auto';
}

function initModalDialogs() {
    document.addEventListener('click', function(event) {
        var trigger = event.target.closest('[data-modal-open]');
        if (!trigger) return;
        var dialog = document.getElementById(trigger.dataset.modalOpen);
        if (!dialog || !dialog.matches('dialog.modal-dialog') || typeof dialog.showModal !== 'function') return;
        event.preventDefault();
        dialog.showModal();
    });

    document.querySelectorAll('dialog.modal-dialog').forEach(function(dialog) {
        dialog.addEventListener('click', function(event) {
            if (event.target !== dialog) return;
            var bounds = dialog.getBoundingClientRect();
            if (event.clientX < bounds.left || event.clientX > bounds.right ||
                event.clientY < bounds.top || event.clientY > bounds.bottom) {
                dialog.close();
            }
        });
        dialog.addEventListener('close', function() {
            if (window.location.hash === '#' + dialog.id) {
                window.history.replaceState(null, '', window.location.pathname + window.location.search);
            }
        });
    });

    var targetID = window.location.hash.slice(1);
    var targetDialog = targetID && document.getElementById(targetID);
    if (targetDialog && targetDialog.matches('dialog.modal-dialog') &&
        !targetDialog.open && typeof targetDialog.showModal === 'function') {
        targetDialog.showModal();
    }
}
initModalDialogs();

function initHealthzAutoRefresh() {
    var template = document.getElementById('healthz-auto-refresh-template');
    var container = document.querySelector('.health-checked');
    if (!template || !container) return;

    container.appendChild(template.content.cloneNode(true));
    var button = container.querySelector('[data-js-healthz-refresh]');
    var countdown = container.querySelector('#countdown');
    if (!button || !countdown) return;

    var remaining = 30;
    var paused = window.matchMedia('(prefers-reduced-motion: reduce)').matches;
    var timer = null;

    function updateControl() {
        button.setAttribute('aria-pressed', String(paused));
        button.textContent = paused ? button.dataset.resumeLabel : button.dataset.pauseLabel;
    }

    function startTimer() {
        if (timer !== null) window.clearInterval(timer);
        if (paused) return;
        timer = window.setInterval(function() {
            remaining -= 1;
            countdown.textContent = String(remaining);
            if (remaining <= 0) window.location.reload();
        }, 1000);
    }

    button.addEventListener('click', function() {
        paused = !paused;
        if (!paused) {
            remaining = 30;
            countdown.textContent = String(remaining);
        }
        updateControl();
        startTimer();
    });

    updateControl();
    startTimer();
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

// Detect desktop navigation overflow; the drawer controls are native HTML/CSS.
function initNavigationMenu() {
    var checkbox = document.getElementById('nav-toggle');
    var nav = document.querySelector('.site-header .nav-links');
    if (!nav) return;

    function updateOverflow() {
        var collapsed = window.innerWidth >= 768 && nav.scrollWidth > nav.clientWidth;
        document.documentElement.classList.toggle('nav-collapsed', collapsed);

        if (checkbox.checked && !collapsed) {
            checkbox.checked = false;
            checkbox.dispatchEvent(new Event('change'));
            var firstNavLink = nav.querySelector('a[href]');
            if (firstNavLink) firstNavLink.focus();
        }
    }

    updateOverflow();
    window.addEventListener('resize', updateOverflow);

}

function initNavigationKeyboard() {
    var checkbox = document.getElementById('nav-toggle');
    var panel = document.getElementById('nav-panel');
    if (!checkbox || !panel) return;
    checkbox.addEventListener('change', function() {
        var firstLink = panel.querySelector('a[href]');
        if (checkbox.checked && firstLink) firstLink.focus();
    });
    document.addEventListener('keydown', function(event) {
        if (!checkbox.checked || !panel.contains(document.activeElement)) return;
        if (event.key === 'Escape') {
            checkbox.checked = false;
            checkbox.dispatchEvent(new Event('change'));
            checkbox.focus();
            return;
        }
        if (event.key !== 'Tab') return;
        var links = Array.from(panel.querySelectorAll('a[href], button:not(:disabled), [tabindex="0"]'));
        if (!links.length) return;
        var first = links[0];
        var last = links[links.length - 1];
        if (event.shiftKey && document.activeElement === first) {
            event.preventDefault();
            last.focus();
        } else if (!event.shiftKey && document.activeElement === last) {
            event.preventDefault();
            first.focus();
        }
    });
}

function openCardMenu(card, event) {
    var menu = card && card.querySelector('details.card-menu-container');
    if (!menu) return false;
    if (event) event.preventDefault();
    menu.open = true;
    var summary = menu.querySelector('summary');
    if (summary) summary.focus();
    return true;
}

document.addEventListener('error', function(event) {
    var image = event.target;
    if (!image || !image.matches || !image.matches('img.thumb-static') || image.dataset.fallbackAttempted) return;
    var fallback = image.dataset.fallback;
    if (!fallback || image.getAttribute('src') === fallback) return;
    image.dataset.fallbackAttempted = 'true';
    image.src = fallback;
}, true);

function initCardMenus() {
    var pressTimer = 0;
    document.addEventListener('contextmenu', function(event) {
        var thumb = event.target.closest('.video-card .thumb-container');
        if (thumb) openCardMenu(thumb.closest('.video-card'), event);
    });
    document.addEventListener('pointerdown', function(event) {
        if (event.pointerType !== 'touch') return;
        var thumb = event.target.closest('.video-card .thumb-container');
        if (!thumb) return;
        var card = thumb.closest('.video-card');
        pressTimer = window.setTimeout(function() { openCardMenu(card); }, 500);
    }, {passive: true});
    ['pointerup', 'pointercancel', 'pointermove'].forEach(function(type) {
        document.addEventListener(type, function() {
            window.clearTimeout(pressTimer);
            pressTimer = 0;
        }, {passive: true});
    });
    document.addEventListener('keydown', function(event) {
        if (event.key !== 'Escape') return;
        var menu = document.querySelector('details.card-menu-container[open]');
        if (!menu) return;
        menu.open = false;
        var summary = menu.querySelector('summary');
        if (summary) summary.focus();
    });
}

initNavigationKeyboard();
initCardMenus();

if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', initNavigationMenu);
} else {
    initNavigationMenu();
}

// Re-apply theme when page is restored from bfcache (browser back/forward).
// Without this, history.back() restores the old DOM class from the cached snapshot.
window.addEventListener('pageshow', function(event) {
    if (event.persisted) {
        updateMetaThemeColor(getTheme());
    }
});

// ============================================================================
// Preferences Management
// ============================================================================
const defaultPrefs = {
    theme: 'auto',  // Per AI.md PART 16: 'auto' uses system preference
    gridDensity: 'default',
    thumbnailSize: 'medium',
    autoplayPreview: true,
    previewDelay: 0,  // Instant
    // Server-authoritative (AI.md PART 16); 0 = infinite scroll (the default).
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
    var prefs = Object.assign({}, defaultPrefs);
    var searchMeta = document.getElementById('search-meta');
    if (searchMeta) {
        var data = searchMeta.dataset;
        if (data.gridDensity) prefs.gridDensity = data.gridDensity;
        if (data.thumbnailSize) prefs.thumbnailSize = data.thumbnailSize;
        if (data.openNewTab) prefs.openNewTab = data.openNewTab === 'true';
        if (data.previewFirst) prefs.previewFirst = data.previewFirst === 'true';
        if (data.showAiContent) prefs.showAIContent = data.showAiContent === 'true';
        if (data.minQuality) prefs.minQuality = data.minQuality;
        if (data.minDuration) prefs.minDuration = Number(data.minDuration);
        if (data.autoplayPreview) prefs.autoplayPreview = data.autoplayPreview === 'true';
        if (data.previewDelay) prefs.previewDelay = Number(data.previewDelay);
        prefs.engineSelectionSet = data.engineSelectionSet === 'true';
        prefs.enabledEngines = data.enabledEngines ? data.enabledEngines.split(',').filter(Boolean) : [];
    }
    prefs.theme = getTheme();
    return prefs;
}

// Lazy loading: Uses native loading="lazy" attribute on images - no JS needed

// ============================================================================
// API Helpers
// ============================================================================
function apiURL(path) {
    var meta = document.querySelector('meta[name="api-base"]');
    var base = meta && meta.content ? meta.content.replace(/\/$/, '') : '/api/v1';
    return base + (path.charAt(0) === '/' ? path : '/' + path);
}

// ============================================================================
// Initialize
// ============================================================================
document.addEventListener('DOMContentLoaded', function() {
    // Set theme
    updateMetaThemeColor(getTheme());
    initHealthzAutoRefresh();

    // Lazy loading uses native loading="lazy" attribute - no JS setup needed

    // Animation styles are now in common.css per AI.md PART 16

    // Initialize home page features
    window.Vidveil.Home.init();

    // Initialize search page features
    window.Vidveil.Search.init();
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
    closeBtn.textContent = '×';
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

// Escape dismisses the topmost (newest) toast per AI.md PART 16
document.addEventListener('keydown', function(e) {
    if (e.key === 'Escape') {
        var toastContainer = document.getElementById('toast-container');
        if (toastContainer && toastContainer.lastElementChild) {
            dismissToast(toastContainer.lastElementChild);
        }
    }
});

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

// IDEA.md JavaScript feature: live search autocomplete, 152 code lines.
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
            var fragment = document.createDocumentFragment();
            state.suggestions.forEach(function(suggestion, index) {
                var isBang = state.suggestionType === 'bang' || state.suggestionType === 'bang_start';
                var type = isBang ? 'bang' : ((suggestion.type || 'search') === 'performer' ? 'performer' : 'search');
                var template = document.getElementById('autocomplete-' + type + '-template');
                if (!template) return;
                var item = template.content.firstElementChild.cloneNode(true);
                item.dataset.index = String(index);
                item.classList.toggle('selected', index === state.selectedIndex);
                if (state.suggestionType === 'bang' || state.suggestionType === 'bang_start') {
                    item.querySelector('.bang-code').textContent = suggestion.short_code || suggestion.Bang || '';
                    item.querySelector('.bang-name').textContent = suggestion.display_name || suggestion.EngineName || '';
                } else {
                    item.querySelector('.search-term').textContent = suggestion.term || suggestion.Term || suggestion;
                }
                fragment.appendChild(item);
            });
            dropdown.replaceChildren(fragment);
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
        if (!e.target.closest('.search-wrapper, .search-form-row')) {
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
// IDEA.md JavaScript feature: private recent searches, 122 code lines.
// Home Page Functions
// ============================================================================
(function() {
    'use strict';

    var homeHistoryDiv = null;

    function initHomePage() {
        var homeInput = document.getElementById('homepage-search-q');
        homeHistoryDiv = document.querySelector('[data-home-history]');

        if (!homeInput) return; // Not on home page

        // Setup autocomplete for home search
        setupAutocomplete('homepage-search-q', 'autocomplete-dropdown');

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
            homeHistoryDiv.replaceChildren();
            homeHistoryDiv.classList.remove('is-visible');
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

        var historyTemplate = document.getElementById('home-history-template');
        var itemTemplate = document.getElementById('home-history-item-template');
        if (!historyTemplate || !itemTemplate) return;
        var fragment = historyTemplate.content.cloneNode(true);
        var itemsContainer = fragment.querySelector('.history-items');
        history.slice(0, 8).forEach(function(item) {
            var itemFragment = itemTemplate.content.cloneNode(true);
            var link = itemFragment.querySelector('.history-link');
            var time = itemFragment.querySelector('.history-time');
            var remove = itemFragment.querySelector('[data-action="home-remove-history"]');
            link.href = '/search?' + new URLSearchParams({q: item.query}).toString();
            link.textContent = item.query;
            time.textContent = formatTimeAgo(item.timestamp);
            remove.dataset.query = item.query;
            itemsContainer.appendChild(itemFragment);
        });
        homeHistoryDiv.replaceChildren(fragment);
        homeHistoryDiv.classList.add('is-visible');
    }

    // Export home functions
    window.handleSearchSubmit = handleSearchSubmit;
    window.Vidveil = window.Vidveil || {};
    window.Vidveil.Home = {
        clearHistory: clearHomeSearchHistory,
        init: initHomePage,
        removeFromHistory: removeFromHomeHistory,
        saveToHistory: saveHomeSearchToHistory,
    };
})();

// IDEA.md JavaScript feature: video previews, 78 code lines.
// Video preview playback is an IDEA-required enhancement: HTML and CSS cannot
// start and stop media in response to hover or swipe gestures.
function setupVideoPreview(card) {
    var container = card.querySelector('.thumb-container[data-preview]');
    if (!container || container.dataset.previewReady === 'true') return;
    var video = container.querySelector('.thumb-preview');
    var image = container.querySelector('.thumb-static');
    if (!video || !image) return;

    container.dataset.previewReady = 'true';
    var prefs = getPreferences();
    var delay = parseInt(prefs.previewDelay, 10);
    if (Number.isNaN(delay)) delay = 0;
    var timer;
    var playing = false;
    var failed = false;
    var startX = 0;
    var startY = 0;
    var swiped = false;

    function stop() {
        clearTimeout(timer);
        video.classList.remove('is-previewing');
        image.classList.remove('is-previewing');
        video.pause();
        video.currentTime = 0;
        playing = false;
    }

    function start() {
        if (failed || playing) return;
        video.hidden = false;
        video.classList.add('is-previewing');
        image.classList.add('is-previewing');
        playing = true;
        video.play().catch(function() {
            failed = true;
            stop();
            video.hidden = true;
            container.removeAttribute('data-preview');
        });
    }

    video.addEventListener('error', function() {
        failed = true;
        video.hidden = true;
        container.removeAttribute('data-preview');
    });

    if (prefs.autoplayPreview !== false) {
        container.addEventListener('pointerenter', function(event) {
            if (event.pointerType === 'mouse') timer = setTimeout(start, Math.max(0, delay));
        });
        container.addEventListener('pointerleave', function(event) {
            if (event.pointerType === 'mouse') stop();
        });
    }

    container.addEventListener('pointerdown', function(event) {
        if (event.pointerType !== 'touch') return;
        startX = event.clientX;
        startY = event.clientY;
        swiped = false;
    }, {passive: true});
    container.addEventListener('pointerup', function(event) {
        if (event.pointerType !== 'touch') return;
        var dx = event.clientX - startX;
        var dy = Math.abs(event.clientY - startY);
        if (dy >= 50 || Math.abs(dx) < 50) return;
        event.preventDefault();
        swiped = true;
        if (dx > 0) {
            start();
            timer = setTimeout(stop, 8000);
        } else {
            stop();
        }
    });
    container.addEventListener('click', function(event) {
        if (!swiped && !playing) return;
        event.preventDefault();
        event.stopPropagation();
        swiped = false;
        if (playing) stop();
    });
}

// ============================================================================
// IDEA.md JavaScript feature: streamed search and infinite loading, 503 code lines.
// Search Page Functions
// ============================================================================
(function() {
    'use strict';

    var searchQuery = '';
    var allResults = [];
    var totalResults = 0;
    var resultCountFormats = [];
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
    // Live tracker, used only while streaming (isSearching)
    var enginesWithResults = new Set();
    // Total engines queried, from the SSE 'done' payload
    var enginesTotal = 0;
    // Authoritative final count, from the SSE 'done' payload
    var enginesWithResultsFinal = null;
    var searchCurrentDurationFilter = '';
    var searchCurrentQualityFilter = '';
    var searchCurrentSourceFilters = new Set(); // Multiple sources allowed
    var searchCurrentSort = '';
    var searchPreviewFirst = false; // Sort priority, not exclusive filter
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

    function formatFallbackNumber(value) {
        var locale = document.documentElement.lang || undefined;
        try {
            return new Intl.NumberFormat(locale).format(value);
        } catch (e) {
            return String(value);
        }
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
        document.querySelectorAll('#video-grid .video-card').forEach(setupVideoPreview);

        searchPreviewFirst = searchMeta.dataset.previewFirst === 'true';
        var urlParams = new URLSearchParams(window.location.search);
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
            pendingGridSwap = true;
            allResults = [];
            if (searchCurrentSort || searchPreviewFirst) {
                fallbackToJSONSearch();
            } else {
                streamResults(minDuration);
            }
        }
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
                        if (staleGrid) staleGrid.replaceChildren();
                        var staleCountEl = document.getElementById('result-count');
                        if (staleCountEl) staleCountEl.textContent = formatResultNumber(0);
                    }
                    showNoResultsMessage();
                    hasMoreResults = false;
                    // A11Y: Announce no results to screen readers
                } else {
                    hideNoResultsMessage();
                    // Setup infinite scroll after initial results load
                    setupInfiniteScroll();
                    // Apply default filters from preferences
                    // A11Y: Announce result count to screen readers
                    // Related searches are server-rendered — just add show-more toggle
                }
                return;
            }

            // Engine completed
            if (data.done) {
                updateSearchStatus();
                return;
            }

            // Error from engine
            if (data.error) {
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
                        if (oldGrid) oldGrid.replaceChildren();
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
                    if (staleGrid) staleGrid.replaceChildren();
                    var staleCountEl = document.getElementById('result-count');
                    if (staleCountEl) staleCountEl.textContent = formatResultNumber(0);
                }
                hideSearchElement('initial-loading');
                showNoResultsMessage();
                hasMoreResults = false;
                updateSearchStatus();
                hideSearchElement('status-bar');
                return;
            }

            // Process results. New data has actually arrived - safe to swap
            // out the old (still-valid) grid contents now.
            if (pendingGridSwap) {
                pendingGridSwap = false;
                var oldGrid = document.getElementById('video-grid');
                if (oldGrid) oldGrid.replaceChildren();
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
            }

            var countEl = document.getElementById('result-count');
            var displayCount = displayData && displayData.result_count === totalResults
                ? displayData.result_count_text
                : null;
            if (countEl) countEl.textContent = formatResultNumber(totalResults, displayCount);

            setupInfiniteScroll();
            updateSearchStatus();
            hideSearchElement('status-bar');
        })
        .catch(function(err) {
            isSearching = false;
            var i18n = getAppI18n();
            var searchFailedMsg = i18n.searchFailed;
            if (pendingGridSwap) {
                // Background refetch failed - the still-visible old results
                // are still correct, leave them in place; just notify.
                pendingGridSwap = false;
                hideSearchElement('status-bar');
                showToast(searchFailedMsg, 'error');
                return;
            }
            hideSearchElement('initial-loading');
            showToast(searchFailedMsg, 'error');
            updateSearchStatus();
        });
    }

    function updateSearchStatus() {
        var status = document.getElementById('status-text');
        var engines = document.getElementById('engine-status');
        var appText = getAppI18n();
        if (isSearching) {
            if (status) status.textContent = fmtI18n(getSearchI18n().resultsCount, formatResultNumber(allResults.length)) + ' (' + (appText.searchStreaming || '') + ')';
            if (engines) engines.textContent = fmtI18n(appText.searchEnginesResponding || '', {count: enginesWithResults.size});
        } else {
            if (status) status.textContent = fmtI18n(getSearchI18n().resultsCount, formatResultNumber(totalResults));
            if (engines) engines.textContent = fmtI18n(appText.searchEnginesCount || '', {count: enginesWithResults.size});
        }
    }

    function setupInfiniteScroll() {
        var meta = document.getElementById('search-meta');
        var sentinel = document.getElementById('scroll-sentinel');
        if (!meta || meta.dataset.infiniteScroll !== 'true' || !sentinel || infiniteScrollObserver) return;
        infiniteScrollObserver = new IntersectionObserver(function(entries) {
            if (entries.some(function(entry) { return entry.isIntersecting; }) && hasMoreResults && !isSearching && !isLoadingMore) {
                loadMoreResults();
            }
        }, {rootMargin: '200px'});
        infiniteScrollObserver.observe(sentinel);
    }

    function loadMoreResults() {
        if (isLoadingMore || !hasMoreResults) return;
        isLoadingMore = true;
        currentPage++;
        var params = new URLSearchParams({q: searchQuery, page: String(currentPage), session: searchSessionID, display: 'human'});
        if (userPrefs.showAIContent) params.set('show_ai', '1');
        if (userPrefs.minQuality) params.set('min_quality', userPrefs.minQuality);
        if (userPrefs.minDuration) params.set('min_duration', String(userPrefs.minDuration));
        if (searchCurrentDurationFilter) params.set('duration', searchCurrentDurationFilter);
        if (searchCurrentQualityFilter) params.set('quality', searchCurrentQualityFilter);
        if (searchCurrentSort) params.set('sort', searchCurrentSort);
        if (searchPreviewFirst) params.set('preview_first', '1');
        var engines = Array.from(searchCurrentSourceFilters);
        if (engines.length) params.set('engines', engines.join(','));
        var indicator = document.getElementById('load-more-indicator');
        if (indicator) indicator.classList.remove('hidden');
        fetch(apiURL('/search?' + params), {headers: {Accept: 'application/json'}})
            .then(function(response) {
                if (!response.ok) throw new Error('Search request failed');
                return response.json();
            })
            .then(function(data) {
                var results = data.data && Array.isArray(data.data.results) ? data.data.results : [];
                results.forEach(function(result) {
                    allResults.push(result);
                    if (result.source) enginesWithResults.add(result.source);
                    addResultCard(result);
                });
                var pagination = data.pagination || {};
                var page = Number(pagination.page);
                var limit = Number(pagination.limit);
                if (Number.isInteger(page) && page > 0) currentPage = page;
                hasMoreResults = Number.isInteger(limit) && limit > 0 && results.length >= limit;
                if (!hasMoreResults) {
                    var message = document.getElementById('no-more-results-message');
                    if (message) message.classList.remove('hidden');
                    if (infiniteScrollObserver) infiniteScrollObserver.disconnect();
                }
                var count = Number(pagination.total);
                if (Number.isInteger(count) && count >= 0) totalResults = Math.max(totalResults, count);
                var countNode = document.getElementById('result-count');
                if (countNode) countNode.textContent = formatResultNumber(totalResults);
            })
            .catch(function() {
                currentPage = Math.max(1, currentPage - 1);
                showToast(getSearchI18n().connectionRetry, 'warning');
            })
            .finally(function() {
                isLoadingMore = false;
                if (indicator) indicator.classList.add('hidden');
            });
    }

    function addResultCard(result) {
        var grid = document.getElementById('video-grid');
        var template = document.getElementById('video-result-template');
        if (!grid || !template) return;

        var card = template.content.firstElementChild.cloneNode(true);
        var link = card.querySelector('.card-link');
        var image = card.querySelector('.thumb-static');
        var preview = card.querySelector('.thumb-preview');
        var container = card.querySelector('.thumb-container');
        var durationLabel = card.querySelector('.duration');
        var qualityLabel = card.querySelector('.quality-badge');
        var title = result.title || '';
        var source = result.source_display || result.source || '';
        var duration = result.duration || '';
        var previewURL = result.preview_url || '';
        var thumbnailURL = result.thumbnail || '';
        var form = card.querySelector('.favorite-toggle-form');

        if (userPrefs.openNewTab !== false) {
            link.target = '_blank';
        }
        link.href = result.url;
        link.setAttribute('aria-label', [title, duration, source].filter(Boolean).join(' - '));
        card.dataset.source = result.source || '';
        card.querySelector('.video-title').textContent = title;
        card.querySelector('.video-source').textContent = source;

        if (thumbnailURL) {
            image.src = apiURL('/proxy/thumbnails?url=' + encodeURIComponent(thumbnailURL));
        }
        if (previewURL) {
            var proxiedPreview = apiURL('/proxy/videos?url=' + encodeURIComponent(previewURL));
            container.dataset.preview = proxiedPreview;
            preview.src = proxiedPreview;
            preview.hidden = false;
        }
        if (duration) {
            if (!duration.includes(':')) {
                var seconds = parseInt(duration, 10);
                if (!isNaN(seconds)) duration = Math.floor(seconds / 60) + ':' + String(seconds % 60).padStart(2, '0');
            }
            durationLabel.textContent = duration;
            durationLabel.hidden = false;
        }
        if (result.quality) {
            qualityLabel.textContent = result.quality;
            qualityLabel.hidden = false;
        }
        if (result.views) {
            var views = card.querySelector('.views');
            views.textContent = result.views + ' ' + views.dataset.suffix;
            views.hidden = false;
        }

        var fields = {
            url: result.url,
            title: title,
            description: result.description || '',
            thumbnail: thumbnailURL,
            preview_url: previewURL,
            source: result.source || ''
        };
        Object.keys(fields).forEach(function(name) {
            form.elements.namedItem(name).value = fields[name];
        });
        grid.appendChild(card);
        setupVideoPreview(card);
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
        if (q && window.Vidveil && window.Vidveil.Home) {
            window.Vidveil.Home.saveToHistory(q);
        }
    }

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

    window.Vidveil = window.Vidveil || {};
    window.Vidveil.Search = { init: initSearchPage };
})();

// PWA Service Worker Registration (AI.md PART 16)
var serviceWorkerUpdateAccepted = false;
var serviceWorkerReloading = false;
var serviceWorkerReloadTimer = null;

function isInstalledApp() {
    return window.matchMedia('(display-mode: standalone)').matches || window.navigator.standalone === true;
}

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
    var cleanup = removeServiceWorkers();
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
    window.addEventListener('load', function() {
        var workerRequired = document.querySelector('meta[name="service-worker"][content="required"]') !== null;
        if (!isInstalledApp() && !workerRequired) {
            removeServiceWorkers();
            return;
        }
        navigator.serviceWorker.register('/sw.js', { scope: '/', updateViaCache: 'none' })
            .then(function(registration) {
                notifyOfflineVariant(registration.active);
                storeOfflineStrings();
                if (registration.waiting) updateApp();
                var checkForUpdate = function() { registration.update().catch(function() {}); };
                checkForUpdate();
                document.addEventListener('visibilitychange', function() {
                    if (document.visibilityState === 'visible') checkForUpdate();
                });
                window.addEventListener('online', checkForUpdate);
                window.setInterval(checkForUpdate, 60 * 60 * 1000);
            })
            .catch(function() {});
    }, { once: true });
}

// Removes the root-scope worker and only VidVeil-owned Cache API entries.
function removeServiceWorkers() {
    if (!('serviceWorker' in navigator)) return Promise.resolve();
    return navigator.serviceWorker.getRegistrations().then(function(registrations) {
        return Promise.all(registrations.filter(function(registration) {
            return registration.scope === new URL('/', window.location.origin).href;
        }).map(function(registration) { return registration.unregister(); }));
    }).then(function() {
        if (!('caches' in window)) return;
        return caches.keys().then(function(names) {
            return Promise.all(names.filter(function(name) { return name.indexOf('vidveil-') === 0; })
                .map(function(name) { return caches.delete(name); }));
        });
    }).catch(function() {});
}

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

// Copy button handler (AI.md PART 16: code-block copy button)
// Handles data-js-copy controls with data-copy or preceding .code-content value.
document.addEventListener('click', function(e) {
    var btn = e.target.closest('[data-js-copy], [data-copy-owner-token]');
    if (!btn) { return; }
    var text = btn.dataset.copy;
    if (!text && btn.dataset.copyTarget) {
        var target = document.getElementById(btn.dataset.copyTarget);
        text = target ? (target.value || target.textContent) : '';
    }
    if (!text && btn.hasAttribute('data-copy-owner-token')) {
        var token = btn.closest('[data-token-card]')?.querySelector('[data-owner-token-value]');
        text = token ? token.textContent : '';
    }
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
    var copiedLabel = btn.dataset.copySuccess || i18n.copySuccess;
    var failedLabel = btn.dataset.copyFailed || i18n.copyFailed;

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
var installButton = document.querySelector('[data-install-action]');
if (installButton) {
    var deferredInstallPrompt = null;
    window.addEventListener('beforeinstallprompt', function(event) {
        event.preventDefault();
        deferredInstallPrompt = event;
        installButton.hidden = false;
    });
    installButton.addEventListener('click', function() {
        if (!deferredInstallPrompt) { return; }
        deferredInstallPrompt.prompt();
        deferredInstallPrompt = null;
        installButton.hidden = true;
    });
    window.addEventListener('appinstalled', function() {
        deferredInstallPrompt = null;
        installButton.hidden = true;
    });
}

// App update notification (AI.md PART 16: service worker update flow)
function showUpdateNotification() {
    if (!isInstalledApp()) {
        navigator.serviceWorker.ready.then(function(registration) {
            if (registration.waiting) registration.waiting.postMessage({ type: 'SKIP_WAITING' });
        }).catch(function() {});
        return;
    }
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
            fetch(form.action, {method: 'POST', body: new FormData(form), credentials: 'same-origin'})
                .then(function(response) {
                    if (!response.ok) throw new Error('Announcement dismissal failed');
                    var banner = form.closest('.site-banner');
                    if (banner) banner.remove();
                })
                .catch(function() { form.submit(); });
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
// Delegated click actions for behaviors that need JavaScript.
function dispatchClickAction(el, e) {
    switch (el.dataset.action) {
        case 'close-toast': {
            var toast = el.closest('.toast');
            if (toast) dismissToast(toast);
            return true;
        }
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
        default:
            return false;
    }
}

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

// The server-rendered empty state is present on every search page.
function showNoResultsMessage() {
    var el = document.getElementById('no-results-message');
    if (el) el.classList.remove('hidden');
}

function hideNoResultsMessage() {
    var el = document.getElementById('no-results-message');
    if (el) el.classList.add('hidden');
}

// Delegated submit actions.
document.addEventListener('DOMContentLoaded', function() {
    document.querySelectorAll('#favorites-grid .video-card').forEach(setupVideoPreview);
});

// Every native form submits once; buttons remain enabled so their name/value
// stays in FormData and the browser can complete native navigation.
function setSubmitBusy(form, busy) {
    if (!form || !form.elements) return;
    if (busy) form.dataset.submitting = 'true';
    else delete form.dataset.submitting;
    Array.from(form.elements).filter(function(element) { return element.tagName === 'BUTTON' && element.type === 'submit'; }).forEach(function(button) {
        if (busy) {
            if (button.dataset.idleText === undefined) {
                button.dataset.idleText = button.textContent;
                if (button.hasAttribute('aria-label')) button.dataset.idleAriaLabel = button.getAttribute('aria-label');
            }
            button.style.setProperty('--btn-hold-width', button.getBoundingClientRect().width + 'px');
            button.setAttribute('aria-busy', 'true');
            button.setAttribute('aria-disabled', 'true');
            var loadingText = button.dataset.loadingText || getAppI18n().submitting;
            button.setAttribute('aria-label', loadingText);
            button.textContent = loadingText;
        } else {
            button.removeAttribute('aria-busy');
            button.removeAttribute('aria-disabled');
            if (button.dataset.idleAriaLabel !== undefined) {
                button.setAttribute('aria-label', button.dataset.idleAriaLabel);
                delete button.dataset.idleAriaLabel;
            } else {
                button.removeAttribute('aria-label');
            }
            if (button.dataset.idleText !== undefined) {
                button.textContent = button.dataset.idleText;
                delete button.dataset.idleText;
            }
            button.style.removeProperty('--btn-hold-width');
        }
    });
}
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

document.addEventListener('submit', function(event) {
    var form = event.target.closest('[data-action="search-submit"]');
    if (form && handleSearchSubmit(form) === false) event.preventDefault();
});

// The native theme form is complete without JS. This enhancement changes the
// current page only after the server confirms that the preference was stored.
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
                    redirect: 'follow'
                });
                if (!response.ok) throw new Error('theme preference request failed');
                var landing = new URL(response.url, window.location.href);
                if (landing.searchParams.has('consent_required')) {
                    window.location.assign(landing.href);
                    return;
                }
                themes.forEach(function(theme) { html.classList.remove('theme-' + theme); });
                html.classList.add('theme-' + next);
                form.elements.theme.value = nextTheme(next);
                notifyOfflineVariant();
                updateMetaThemeColor(next);
            } catch (error) {
                form.submit();
            } finally {
                setSubmitBusy(form, false);
            }
        });
    });
});
