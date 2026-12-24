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
