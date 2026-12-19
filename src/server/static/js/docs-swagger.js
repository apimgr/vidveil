/* Swagger UI bootstrap for the locally hosted, pinned vendor assets. */
(function () {
    'use strict';

    var mount = document.getElementById('swagger-ui');
    if (!mount || typeof window.SwaggerUIBundle !== 'function') return;

    var activeTheme = function () {
        if (document.documentElement.classList.contains('theme-light')) return 'light';
        if (document.documentElement.classList.contains('theme-dark')) return 'dark';
        return window.matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light';
    };

    var labelControls = function () {
        var widget = mount.querySelector('.swagger-ui');
        if (widget) {
            widget.classList.toggle('theme-dark', activeTheme() === 'dark');
            widget.classList.toggle('theme-light', activeTheme() === 'light');
        }
        var downloadURL = mount.querySelector('#download-url-input');
        if (downloadURL && !downloadURL.hasAttribute('aria-label')) {
            downloadURL.setAttribute('aria-label', mount.dataset.accessibleLabel);
        }
        var servers = mount.querySelector('#servers');
        if (servers && !servers.hasAttribute('aria-label')) {
            servers.setAttribute('aria-label', mount.dataset.accessibleLabel);
        }
        mount.querySelectorAll('.float-right > a[target="_blank"]').forEach(function (link) {
            if (!link.textContent.trim() && !link.hasAttribute('aria-label')) {
                link.setAttribute('aria-label', mount.dataset.accessibleLabel);
            }
        });
    };
    var observer = new MutationObserver(labelControls);
    observer.observe(mount, { childList: true, subtree: true });
    var themeObserver = new MutationObserver(labelControls);
    themeObserver.observe(document.documentElement, { attributes: true, attributeFilter: ['class'] });
    labelControls();

    window.SwaggerUIBundle({
        url: mount.dataset.specUrl,
        dom_id: '#swagger-ui',
        deepLinking: false,
        presets: [window.SwaggerUIBundle.presets.apis, window.SwaggerUIStandalonePreset],
        layout: 'StandaloneLayout'
    });
})();
