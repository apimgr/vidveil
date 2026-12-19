/* GraphiQL bootstrap for the locally hosted, pinned vendor assets. */
(function () {
    'use strict';

    var mount = document.getElementById('graphiql');
    if (!mount || !window.React || !window.ReactDOM || !window.GraphiQL) return;

    var activeTheme = function () {
        if (document.documentElement.classList.contains('theme-light')) return 'light';
        if (document.documentElement.classList.contains('theme-dark')) return 'dark';
        return window.matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light';
    };

    var labelEditors = function () {
        var widget = mount.querySelector('.graphiql-container');
        if (widget) {
            widget.classList.toggle('theme-dark', activeTheme() === 'dark');
            widget.classList.toggle('theme-light', activeTheme() === 'light');
        }
        mount.querySelectorAll('.CodeMirror textarea').forEach(function (editor, index) {
            if (!editor.hasAttribute('aria-label')) {
                editor.setAttribute('aria-label', mount.dataset.accessibleLabel + ' ' + (index + 1));
            }
        });
        mount.querySelectorAll('.CodeMirror-scroll').forEach(function (editor) {
            if (!editor.hasAttribute('tabindex') || editor.tabIndex < 0) editor.setAttribute('tabindex', '0');
        });
    };
    var observer = new MutationObserver(labelEditors);
    observer.observe(mount, { childList: true, subtree: true });
    var themeObserver = new MutationObserver(labelEditors);
    themeObserver.observe(document.documentElement, { attributes: true, attributeFilter: ['class'] });

    var fetcher = function (params) {
        return fetch(mount.dataset.graphqlUrl, {
            method: 'POST',
            headers: { 'Content-Type': 'application/json', 'Accept': 'application/json' },
            body: JSON.stringify(params)
        }).then(function (response) {
            return response.json();
        });
    };
    var root = window.ReactDOM.createRoot(mount);
    root.render(window.React.createElement(window.GraphiQL, { fetcher: fetcher }));
    labelEditors();
})();
