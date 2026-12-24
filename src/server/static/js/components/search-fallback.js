// JSON fallback enhancement for browsers or proxies without a working event stream.
(function() {
    'use strict';

    function fallbackToJSONSearch(state) {

        var loadingText = document.getElementById('loading-text');
        if (loadingText) loadingText.textContent = state.getSearchI18n().loadingResults;

        var fallbackUrl = apiURL('/search?q=' + encodeURIComponent(state.searchQuery) + '&session=' + encodeURIComponent(state.searchSessionID) + '&display=human');
        fallbackUrl += '&page=' + state.currentPage;
        var fallbackEngineList = Array.from(state.searchCurrentSourceFilters);
        if (fallbackEngineList.length > 0) {
            fallbackUrl += '&engines=' + encodeURIComponent(fallbackEngineList.join(','));
        }
        if (state.searchCurrentDurationFilter) {
            fallbackUrl += '&duration=' + encodeURIComponent(state.searchCurrentDurationFilter);
        }
        if (state.searchCurrentQualityFilter) {
            fallbackUrl += '&quality=' + encodeURIComponent(state.searchCurrentQualityFilter);
        }
        if (state.searchCurrentSort) {
            fallbackUrl += '&sort=' + encodeURIComponent(state.searchCurrentSort);
        }
        if (state.userPrefs.minDuration && parseInt(state.userPrefs.minDuration) > 0) {
            fallbackUrl += '&min_duration=' + parseInt(state.userPrefs.minDuration);
        }
        fallbackUrl += '&preview_first=' + (state.searchPreviewFirst ? '1' : '0');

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
            state.isSearching = false;
            var responseTotal = Number(data.pagination && data.pagination.total);
            state.totalResults = Number.isInteger(responseTotal) && responseTotal >= 0 ? responseTotal : 0;
            var searchMeta = document.getElementById('search-meta');
            if (searchMeta) searchMeta.dataset.totalResults = String(state.totalResults);
            var responsePage = Number(data.pagination && data.pagination.page);
            if (Number.isInteger(responsePage) && responsePage > 0) state.currentPage = responsePage;
            var responseLimit = Number(data.pagination && data.pagination.limit);
            var responseResults = data.data && Array.isArray(data.data.results) ? data.data.results : [];
            state.hasMoreResults = Number.isInteger(responseLimit) && responseLimit > 0 && responseResults.length >= responseLimit;
            var timeContainer = document.getElementById('search-time-container');
            var displayData = data.data && data.data.display;
            if (timeContainer && displayData && typeof displayData.search_time === 'string') {
                timeContainer.textContent = window.Vidveil.SearchResults.formatI18n(state.getSearchI18n().resultsDuration, displayData.search_time);
            }
            if (displayData && Array.isArray(displayData.result_count_formats)) {
                state.resultCountFormats = displayData.result_count_formats.slice();
            }

            if (!data.ok || !data.data || !data.data.results || data.data.results.length === 0) {
                // Confirmed: the new filter/sort truly has zero results - now
                // it's safe to clear the old (stale) grid/count.
                if (state.pendingGridSwap) {
                    state.pendingGridSwap = false;
                    var staleGrid = document.getElementById('video-grid');
                    if (staleGrid) staleGrid.replaceChildren();
                    var staleCountEl = document.getElementById('result-count');
                    if (staleCountEl) staleCountEl.textContent = window.Vidveil.SearchResults.formatResultNumber(state, 0);
                }
                window.Vidveil.SearchResults.hideSearchElement('initial-loading');
                window.Vidveil.SearchResults.showNoResultsMessage();
                state.hasMoreResults = false;
                window.Vidveil.SearchResults.updateSearchStatus(state);
                window.Vidveil.SearchResults.hideSearchElement('status-bar');
                return;
            }

            // Process results. New data has actually arrived - safe to swap
            // out the old (still-valid) grid contents now.
            if (state.pendingGridSwap) {
                state.pendingGridSwap = false;
                var oldGrid = document.getElementById('video-grid');
                if (oldGrid) oldGrid.replaceChildren();
                var oldCountEl = document.getElementById('result-count');
                if (oldCountEl) oldCountEl.textContent = window.Vidveil.SearchResults.formatResultNumber(state, 0);
            }
            window.Vidveil.SearchResults.hideSearchElement('initial-loading');
            window.Vidveil.SearchResults.hideNoResultsMessage();
            window.Vidveil.SearchResults.showSearchElement('search-meta');
            window.Vidveil.SearchResults.showSearchElement('filters');

            // Results already deduplicated server-side
            var results = data.data.results;
            for (var i = 0; i < results.length; i++) {
                var r = results[i];
                state.allResults.push(r);
                // Track engine for status display
                if (r.source) {
                    state.enginesWithResults.add(r.source);
                }
                window.Vidveil.SearchResults.addResultCard(state, r);

                // Add to source filter if new
            }

            var countEl = document.getElementById('result-count');
            var displayCount = displayData && displayData.result_count === state.totalResults
                ? displayData.result_count_text
                : null;
            if (countEl) countEl.textContent = window.Vidveil.SearchResults.formatResultNumber(state, state.totalResults, displayCount);

            window.Vidveil.SearchResults.setupInfiniteScroll(state);
            window.Vidveil.SearchResults.updateSearchStatus(state);
            window.Vidveil.SearchResults.hideSearchElement('status-bar');
        })
        .catch(function(err) {
            state.isSearching = false;
            var i18n = getAppI18n();
            var searchFailedMsg = i18n.searchFailed;
            if (state.pendingGridSwap) {
                // Background refetch failed - the still-visible old results
                // are still correct, leave them in place; just notify.
                state.pendingGridSwap = false;
                window.Vidveil.SearchResults.hideSearchElement('status-bar');
                showToast(searchFailedMsg, 'error');
                return;
            }
            window.Vidveil.SearchResults.hideSearchElement('initial-loading');
            showToast(searchFailedMsg, 'error');
            window.Vidveil.SearchResults.updateSearchStatus(state);
        });
    }

    window.Vidveil = window.Vidveil || {};
    window.Vidveil.SearchFallback = { fallbackToJSONSearch: fallbackToJSONSearch };
})();
