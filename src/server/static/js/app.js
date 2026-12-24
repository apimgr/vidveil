// VidVeil shared frontend enhancements.
// Project-specific features live in page or component files per AI.md PART 16.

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

initNavigationKeyboard();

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

    // Lazy loading uses native loading="lazy" attribute - no JS setup needed

    // Animation styles are now in common.css per AI.md PART 16

    // Initialize home page features
    if (window.Vidveil && window.Vidveil.Home) window.Vidveil.Home.init();

    // Initialize search page features
    if (window.Vidveil && window.Vidveil.Search) window.Vidveil.Search.init();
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
        default:
            return false;
    }
}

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
