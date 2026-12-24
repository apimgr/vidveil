// Health page countdown controls enhance the native refresh link.
(function() {
    'use strict';

function initHealthzAutoRefresh() {
    var template = document.getElementById('healthz-auto-refresh-template');
    var container = document.querySelector('.health-checked');
    if (!template || !container) return;

    container.appendChild(template.content.cloneNode(true));
    var button = container.querySelector('[data-js-healthz-refresh]');
    var countdown = container.querySelector('#countdown');
    if (!button || !countdown) return;

    var remaining = 30;
    var paused = window.matchMedia('(prefers-reduced-motion: reduce)').matches;
    var timer = null;

    function updateControl() {
        button.setAttribute('aria-pressed', String(paused));
        button.textContent = paused ? button.dataset.resumeLabel : button.dataset.pauseLabel;
    }

    function startTimer() {
        if (timer !== null) window.clearInterval(timer);
        if (paused) return;
        timer = window.setInterval(function() {
            remaining -= 1;
            countdown.textContent = String(remaining);
            if (remaining <= 0) window.location.reload();
        }, 1000);
    }

    button.addEventListener('click', function() {
        paused = !paused;
        if (!paused) {
            remaining = 30;
            countdown.textContent = String(remaining);
        }
        updateControl();
        startTimer();
    });

    updateControl();
    startTimer();
}


    if (document.readyState === 'loading') {
        document.addEventListener('DOMContentLoaded', initHealthzAutoRefresh, {once: true});
    } else {
        initHealthzAutoRefresh();
    }
})();
