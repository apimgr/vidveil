// IDEA.md JavaScript feature: streamed search and infinite loading, 503 code lines.
// Search Page Functions
// ============================================================================
(function() {
    'use strict';
    function getSearchI18n() {
        var element = document.getElementById('search-i18n');
        if (!element) return {};
        try {
            return JSON.parse(element.textContent || '{}');
        } catch (error) {
            return {};
        }
    }

    var state = { getSearchI18n: getSearchI18n };

    state.searchQuery = '';
    state.allResults = [];
    state.totalResults = 0;
    state.resultCountFormats = [];
    // True while a refetchSearchResults() background update is in flight and
    // the still-visible #video-grid content is the OLD (pre-refetch) result
    // set. The grid is only wiped once new data actually arrives (AI.md PART
    // 16: "JS enhances only, never enables" - the old, already-correct
    // server-rendered results stay usable the whole time, same as a real
    // page navigation leaves the old page intact until the new one is ready).
    state.pendingGridSwap = false;
    state.isSearching = true;
    // Tracks the in-flight SSE connection (initial stream or infinite-scroll
    // page fetch) so it can be closed on pagehide. An open EventSource is a
    // known bfcache blocker (Chrome/Firefox): leaving it open forces a full
    // network reload instead of an instant snapshot restore on browser
    // back/forward, which is what made the back button "reload results" or
    // transiently show "no results found" mid-refetch.
    state.activeEventSource = null;
    // Live tracker, used only while streaming (state.isSearching)
    state.enginesWithResults = new Set();
    // Total engines queried, from the SSE 'done' payload
    state.enginesTotal = 0;
    // Authoritative final count, from the SSE 'done' payload
    state.enginesWithResultsFinal = null;
    state.searchCurrentDurationFilter = '';
    state.searchCurrentQualityFilter = '';
    // Multiple sources may be selected.
    state.searchCurrentSourceFilters = new Set();
    state.searchCurrentSort = '';
    // Preview-first is a sort priority, not an exclusive filter.
    state.searchPreviewFirst = false;
    state.currentPage = 1;
    state.isLoadingMore = false;
    state.hasMoreResults = true;
    state.infiniteScrollObserver = null;
    // Opaque per-search session token, generated once per new search and sent
    // as a passthrough query param on every page request (initial + infinite
    // scroll + fallback) so the server can dedup results across pages.
    state.searchSessionID = '';

    // Preferences loaded from storage
    state.userPrefs = {};

    // Note: Deduplication is handled server-side in manager.go, scoped per
    // state.searchSessionID (see SessionDedupStore). The client performs NO dedup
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

    function initSearchPage() {
        var searchMeta = document.getElementById('search-meta');
        if (!searchMeta) return;

        var initialSearchI18n = getSearchI18n();
        state.resultCountFormats = Array.isArray(initialSearchI18n.resultCountFormats) ? initialSearchI18n.resultCountFormats.slice() : [];
        var initialTotal = Number(searchMeta.dataset.totalResults);
        state.totalResults = Number.isInteger(initialTotal) && initialTotal >= 0 ? initialTotal : 0;
        var initialPage = Number(searchMeta.dataset.page);
        state.currentPage = Number.isInteger(initialPage) && initialPage > 0 ? initialPage : 1;
        state.hasMoreResults = searchMeta.dataset.hasMore === 'true';

        var sourceCheckboxes = Array.from(document.querySelectorAll('#source-options input[type="checkbox"][name="engines"]'));
        var selectedSources = sourceCheckboxes.filter(function(checkbox) { return checkbox.checked; }).map(function(checkbox) { return checkbox.value; });
        var allSourcesCheckbox = document.getElementById('source-all');
        if (sourceCheckboxes.length > 0 && selectedSources.length === 0 && allSourcesCheckbox && !allSourcesCheckbox.checked) {
            state.searchCurrentSourceFilters = new Set(['__none__']);
        } else if (sourceCheckboxes.length > 0 && selectedSources.length < sourceCheckboxes.length) {
            state.searchCurrentSourceFilters = new Set(selectedSources);
        }

        // Initialize autocomplete for results page search
        setupAutocomplete('results-search-input', 'autocomplete-dropdown-results');

        state.searchQuery = searchMeta.dataset.query || new URLSearchParams(window.location.search).get('q') || '';

        // Load preferences merged with defaults so previewFirst:true and
        // other defaults take effect even when user has only partially saved prefs.
        state.userPrefs = window.Vidveil.SearchPreferences.get();
        var minDuration = parseInt(state.userPrefs.minDuration) || 0;

        // Apply grid density and thumbnail size (skip default values as they use base CSS)
        state.searchPreviewFirst = searchMeta.dataset.previewFirst === 'true';
        var urlParams = new URLSearchParams(window.location.search);
        state.searchCurrentDurationFilter = urlParams.has('duration') ? (urlParams.get('duration') || '') : (searchMeta.dataset.filterDuration || '');
        state.searchCurrentQualityFilter = urlParams.has('quality') ? (urlParams.get('quality') || '') : (searchMeta.dataset.filterQuality || '');
        state.searchCurrentSort = urlParams.has('sort') ? (urlParams.get('sort') || '') : (searchMeta.dataset.filterSort || '');
        var durationSelect = document.getElementById('filter-duration');
        if (durationSelect) durationSelect.value = state.searchCurrentDurationFilter;
        var qualitySelect = document.getElementById('filter-quality');
        if (qualitySelect) qualitySelect.value = state.searchCurrentQualityFilter;
        var sortSelect = document.getElementById('filter-sort');
        if (sortSelect) sortSelect.value = state.searchCurrentSort;

        // Save to search history
        if (state.searchQuery) {
            state.searchSessionID = searchMeta.dataset.searchSession || generateSearchSessionID();
            saveSearchPageHistory(state.searchQuery);
            state.pendingGridSwap = true;
            state.allResults = [];
            if (state.searchCurrentSort || state.searchPreviewFirst) {
                window.Vidveil.SearchFallback.fallbackToJSONSearch(state);
            } else {
                window.Vidveil.SearchStream.streamResults(state, minDuration);
            }
        }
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
        if (state.activeEventSource) {
            state.activeEventSource.close();
            state.activeEventSource = null;
        }
    });

    window.Vidveil = window.Vidveil || {};
    window.Vidveil.Search = { init: initSearchPage };
})();

