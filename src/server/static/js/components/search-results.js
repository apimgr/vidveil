(function() {
    'use strict';

    function formatI18n(tpl, values) {
        if (!tpl) return String(values);
        var replacements = values && typeof values === 'object' ? values : null;
        var usedScalar = false;
        return tpl.replace(/\{([A-Za-z][A-Za-z0-9_]*)\}/g, function(placeholder, name) {
            if (replacements && Object.prototype.hasOwnProperty.call(replacements, name)) return String(replacements[name]);
            if (!replacements && !usedScalar) { usedScalar = true; return String(values); }
            return placeholder;
        });
    }

    function formatResultNumber(state, count, displayText) {
        if (!Number.isInteger(count) || count < 0) count = state.allResults.length;
        if (typeof displayText === 'string' && displayText !== '') {
            state.resultCountFormats[count] = displayText;
        }
        var formatted = state.resultCountFormats[count];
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

    function updateSearchStatus(state) {
        var status = document.getElementById('status-text');
        var engines = document.getElementById('engine-status');
        var appText = getAppI18n();
        if (state.isSearching) {
            if (status) status.textContent = formatI18n(state.getSearchI18n().resultsCount, formatResultNumber(state, state.allResults.length)) + ' (' + (appText.searchStreaming || '') + ')';
            if (engines) engines.textContent = formatI18n(appText.searchEnginesResponding || '', {count: state.enginesWithResults.size});
        } else {
            if (status) status.textContent = formatI18n(state.getSearchI18n().resultsCount, formatResultNumber(state, state.totalResults));
            if (engines) engines.textContent = formatI18n(appText.searchEnginesCount || '', {count: state.enginesWithResults.size});
        }
    }

    function setupInfiniteScroll(state) {
        var meta = document.getElementById('search-meta');
        var sentinel = document.getElementById('scroll-sentinel');
        if (!meta || meta.dataset.infiniteScroll !== 'true' || !sentinel || state.infiniteScrollObserver) return;
        state.infiniteScrollObserver = new IntersectionObserver(function(entries) {
            if (entries.some(function(entry) { return entry.isIntersecting; }) && state.hasMoreResults && !state.isSearching && !state.isLoadingMore) {
                loadMoreResults(state);
            }
        }, {rootMargin: '200px'});
        state.infiniteScrollObserver.observe(sentinel);
    }

    function loadMoreResults(state) {
        if (state.isLoadingMore || !state.hasMoreResults) return;
        state.isLoadingMore = true;
        state.currentPage++;
        var params = new URLSearchParams({q: state.searchQuery, page: String(state.currentPage), session: state.searchSessionID, display: 'human'});
        if (state.userPrefs.showAIContent) params.set('show_ai', '1');
        if (state.userPrefs.minQuality) params.set('min_quality', state.userPrefs.minQuality);
        if (state.userPrefs.minDuration) params.set('min_duration', String(state.userPrefs.minDuration));
        if (state.searchCurrentDurationFilter) params.set('duration', state.searchCurrentDurationFilter);
        if (state.searchCurrentQualityFilter) params.set('quality', state.searchCurrentQualityFilter);
        if (state.searchCurrentSort) params.set('sort', state.searchCurrentSort);
        if (state.searchPreviewFirst) params.set('preview_first', '1');
        var engines = Array.from(state.searchCurrentSourceFilters);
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
                    state.allResults.push(result);
                    if (result.source) state.enginesWithResults.add(result.source);
                    addResultCard(state, result);
                });
                var pagination = data.pagination || {};
                var page = Number(pagination.page);
                var limit = Number(pagination.limit);
                if (Number.isInteger(page) && page > 0) state.currentPage = page;
                state.hasMoreResults = Number.isInteger(limit) && limit > 0 && results.length >= limit;
                if (!state.hasMoreResults) {
                    var message = document.getElementById('no-more-results-message');
                    if (message) message.classList.remove('hidden');
                    if (state.infiniteScrollObserver) state.infiniteScrollObserver.disconnect();
                }
                var count = Number(pagination.total);
                if (Number.isInteger(count) && count >= 0) state.totalResults = Math.max(state.totalResults, count);
                var countNode = document.getElementById('result-count');
                if (countNode) countNode.textContent = formatResultNumber(state, state.totalResults);
            })
            .catch(function() {
                state.currentPage = Math.max(1, state.currentPage - 1);
                showToast(state.getSearchI18n().connectionRetry, 'warning');
            })
            .finally(function() {
                state.isLoadingMore = false;
                if (indicator) indicator.classList.add('hidden');
            });
    }

    function addResultCard(state, result) {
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

        if (state.userPrefs.openNewTab !== false) {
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
    }

    function hideSearchElement(id) {
        var el = document.getElementById(id);
        if (el) el.classList.add('hidden');
    }

    function showSearchElement(id) {
        var el = document.getElementById(id);
        if (el) el.classList.remove('hidden');
    }


    function showNoResultsMessage() {
        var element = document.getElementById('no-results-message');
        if (element) element.classList.remove('hidden');
    }

    function hideNoResultsMessage() {
        var element = document.getElementById('no-results-message');
        if (element) element.classList.add('hidden');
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

    if (document.getElementById('video-grid')) initCardMenus();

    window.Vidveil = window.Vidveil || {};
    window.Vidveil.SearchResults = {
        formatI18n: formatI18n,
        formatResultNumber: formatResultNumber,
        updateSearchStatus: updateSearchStatus,
        setupInfiniteScroll: setupInfiniteScroll,
        loadMoreResults: loadMoreResults,
        addResultCard: addResultCard,
        hideSearchElement: hideSearchElement,
        showSearchElement: showSearchElement,
        showNoResultsMessage: showNoResultsMessage,
        hideNoResultsMessage: hideNoResultsMessage
    };
})();
