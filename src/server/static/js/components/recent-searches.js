// IDEA.md JavaScript feature: private recent searches, 122 code lines.
// Home Page Functions
// ============================================================================
(function() {
    'use strict';

    var homeHistoryDiv = null;

    function initHomePage() {
        var homeInput = document.getElementById('homepage-search-q');
        homeHistoryDiv = document.querySelector('[data-home-history]');

        if (!homeInput) return;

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
            var prefs = window.Vidveil.SearchPreferences.get();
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
        // Strip leading and trailing whitespace per AI.md.
        query = query.trim();
        var history = getHomeSearchHistory();

        // Remove duplicate if exists (case-insensitive per AI.md)
        var queryLower = query.toLowerCase();
        history = history.filter(function(h) { return h.query.toLowerCase().trim() !== queryLower; });

        // Add to front
        history.unshift({ query: query, timestamp: Date.now() });

        // Respect maxHistory preference (0 = unlimited)
        var prefs = window.Vidveil.SearchPreferences.get();
        var maxHist = parseInt(prefs.maxHistory) || 0;
        if (maxHist > 0 && history.length > maxHist) history = history.slice(0, maxHist);
        else if (maxHist === 0 && history.length > 200) history = history.slice(0, 200);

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
    window.Vidveil = window.Vidveil || {};
    window.Vidveil.Home = {
        clearHistory: clearHomeSearchHistory,
        init: initHomePage,
        removeFromHistory: removeFromHomeHistory,
        saveToHistory: saveHomeSearchToHistory,
    };

    document.addEventListener('submit', function(event) {
        var form = event.target.closest('[data-action="search-submit"]');
        if (form && handleSearchSubmit(form) === false) event.preventDefault();
    });

    document.addEventListener('click', function(event) {
        var action = event.target.closest('[data-action="home-clear-history"], [data-action="home-remove-history"]');
        if (!action) return;
        if (action.dataset.action === 'home-clear-history') {
            clearHomeSearchHistory();
            return;
        }
        event.preventDefault();
        removeFromHomeHistory(action.dataset.query || '');
    });
})();

// ============================================================================
