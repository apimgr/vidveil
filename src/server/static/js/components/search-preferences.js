// Shared search preferences read from server-rendered page data.
(function() {
    'use strict';

const defaultPrefs = {
    // Per AI.md PART 16, 'auto' follows the system preference.
    theme: 'auto',
    gridDensity: 'default',
    thumbnailSize: 'medium',
    autoplayPreview: true,
    // Start preview playback immediately by default.
    previewDelay: 0,
    // Server-authoritative (AI.md PART 16); 0 = infinite scroll (the default).
    resultsPerPage: 0,
    openNewTab: true,
    previewFirst: true,
    // AI content is hidden by default.
    showAIContent: false,
    defaultDuration: '',
    // Results default to 360p quality or higher.
    minQuality: '360',
    defaultSort: '',
    // Results default to ten minutes or longer.
    minDuration: 600,
    // Zero means no visitor-selected history limit.
    maxHistory: 0,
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


    window.Vidveil = window.Vidveil || {};
    window.Vidveil.SearchPreferences = { get: getPreferences };
})();
