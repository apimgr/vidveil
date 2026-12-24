// Search result event stream enhancement for the server-rendered search page.
(function() {
    'use strict';

    function streamResults(state, minDuration) {
        if (!state.searchQuery) return;

        // Build search URL with optional parameters
        var searchUrl = apiURL('/search?q=' + encodeURIComponent(state.searchQuery) + '&session=' + encodeURIComponent(state.searchSessionID) + '&display_offset=0');

        // Add show_ai parameter if user has enabled AI content in preferences
        if (state.userPrefs.showAIContent) {
            searchUrl += '&show_ai=1';
        }

        // Add min_quality parameter if user has set a minimum quality preference
        if (state.userPrefs.minQuality && parseInt(state.userPrefs.minQuality) > 0) {
            searchUrl += '&min_quality=' + state.userPrefs.minQuality;
        }

        searchUrl += '&preview_first=' + (state.searchPreviewFirst ? '1' : '0');

        // Engines to query: the filter panel's own source selection (if the
        // visitor has narrowed it) takes priority over the blanket enabled-
        // engines preference, same precedence as the no-JS query param path.
        var streamEngineList = Array.from(state.searchCurrentSourceFilters);
        if (streamEngineList.length > 0) {
            searchUrl += '&engines=' + encodeURIComponent(streamEngineList.join(','));
        }

        // Duration/quality filters are server-authoritative (AI.md PART 16) -
        // forwarded as real query params, same ones parseResultFilterOptions
        // reads on a plain no-JS page load.
        if (state.searchCurrentDurationFilter) {
            searchUrl += '&duration=' + encodeURIComponent(state.searchCurrentDurationFilter);
        }
        if (state.searchCurrentQualityFilter) {
            searchUrl += '&quality=' + encodeURIComponent(state.searchCurrentQualityFilter);
        }

        // Send minimum duration preference to server for early filtering
        if (state.userPrefs.minDuration && parseInt(state.userPrefs.minDuration) > 0) {
            searchUrl += '&min_duration=' + parseInt(state.userPrefs.minDuration);
        }

        var eventSource = new EventSource(searchUrl);
        state.activeEventSource = eventSource;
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
            if (state.allResults.length === 0) {
                window.Vidveil.SearchFallback.fallbackToJSONSearch(state);
            } else {
                state.isSearching = false;
                state.pendingGridSwap = false;
                window.Vidveil.SearchResults.updateSearchStatus(state);
                window.Vidveil.SearchResults.hideSearchElement('status-bar');
                showToast(state.getSearchI18n().enginesFailed, 'warning');
            }
        }, 25000);

        eventSource.onmessage = function(event) {
            var data = JSON.parse(event.data);

            // Final done message
            if (data.done && data.engine === 'all') {
                streamDone = true;
                clearTimeout(streamWatchdog);
                eventSource.close();
                state.isSearching = false;
                if (data.engines_total != null) state.enginesTotal = data.engines_total;
                if (data.engines_with_results != null) state.enginesWithResultsFinal = data.engines_with_results;
                var timeContainer = document.getElementById('search-time-container');
                if (timeContainer && typeof data.elapsed_display === 'string') {
                    timeContainer.textContent = window.Vidveil.SearchResults.formatI18n(state.getSearchI18n().resultsDuration, data.elapsed_display);
                }
                window.Vidveil.SearchResults.updateSearchStatus(state);
                window.Vidveil.SearchResults.hideSearchElement('status-bar');

                if (state.allResults.length === 0) {
                    // Confirmed: the new filter/sort truly has zero results -
                    // now it's safe to clear the old (stale) grid/count and
                    // replace them with the "no results" state.
                    if (state.pendingGridSwap) {
                        state.pendingGridSwap = false;
                        var staleGrid = document.getElementById('video-grid');
                        if (staleGrid) staleGrid.replaceChildren();
                        var staleCountEl = document.getElementById('result-count');
                        if (staleCountEl) staleCountEl.textContent = window.Vidveil.SearchResults.formatResultNumber(state, 0);
                    }
                    window.Vidveil.SearchResults.showNoResultsMessage();
                    state.hasMoreResults = false;
                    // A11Y: Announce no results to screen readers
                } else {
                    window.Vidveil.SearchResults.hideNoResultsMessage();
                    // Setup infinite scroll after initial results load
                    window.Vidveil.SearchResults.setupInfiniteScroll(state);
                    // Apply default filters from preferences
                    // A11Y: Announce result count to screen readers
                    // Related searches are server-rendered — just add show-more toggle
                }
                return;
            }

            // Engine completed
            if (data.done) {
                window.Vidveil.SearchResults.updateSearchStatus(state);
                return;
            }

            // Error from engine
            if (data.error) {
                window.Vidveil.SearchResults.updateSearchStatus(state);
                return;
            }

            // Got a result (already deduplicated server-side)
            if (data.result && data.result.title) {
                var r = data.result;

                // Show UI on first result
                if (firstResult) {
                    firstResult = false;
                    window.Vidveil.SearchResults.hideSearchElement('initial-loading');
                    window.Vidveil.SearchResults.showSearchElement('search-meta');
                    window.Vidveil.SearchResults.showSearchElement('filters');
                    // First new result of a background refetch - this is the
                    // moment new data has actually arrived, so it's safe to
                    // swap out the old (still-valid) grid contents now.
                    if (state.pendingGridSwap) {
                        state.pendingGridSwap = false;
                        var oldGrid = document.getElementById('video-grid');
                        if (oldGrid) oldGrid.replaceChildren();
                        var oldCountEl = document.getElementById('result-count');
                        if (oldCountEl) oldCountEl.textContent = window.Vidveil.SearchResults.formatResultNumber(state, 0);
                    }
                }

                // Add to results and display immediately
                state.allResults.push(r);
                state.enginesWithResults.add(data.engine);
                window.Vidveil.SearchResults.addResultCard(state, r);

                var countEl = document.getElementById('result-count');
                var streamDisplayCount = data.display_count === state.allResults.length ? data.display_count_text : null;
                state.totalResults = Math.max(state.totalResults, state.allResults.length);
                if (countEl) countEl.textContent = window.Vidveil.SearchResults.formatResultNumber(state, state.totalResults, streamDisplayCount);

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
                    state.isSearching = false;
                    state.pendingGridSwap = false;
                    window.Vidveil.SearchResults.updateSearchStatus(state);
                    window.Vidveil.SearchResults.hideSearchElement('status-bar');
                    showToast(state.getSearchI18n().searchBusy, 'warning');
                    return;
                }
            }
            // SSE failed - fallback to JSON API
            if (state.allResults.length === 0) {
                // Show user-friendly error message
                showToast(state.getSearchI18n().connectionRetry, 'warning');
                window.Vidveil.SearchFallback.fallbackToJSONSearch(state);
            } else {
                // We have some results, just finish gracefully
                state.isSearching = false;
                state.pendingGridSwap = false;
                window.Vidveil.SearchResults.updateSearchStatus(state);
                window.Vidveil.SearchResults.hideSearchElement('status-bar');
                showToast(state.getSearchI18n().enginesFailed, 'warning');
            }
        };

        // Update loading text
        var loadingText = document.getElementById('loading-text');
        if (loadingText) loadingText.textContent = state.getSearchI18n().searchingEngines;
    }


    window.Vidveil = window.Vidveil || {};
    window.Vidveil.SearchStream = { streamResults: streamResults };
})();
