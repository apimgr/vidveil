// Video preview playback is an IDEA-required enhancement: HTML and CSS cannot
// start and stop media in response to hover or swipe gestures.
document.addEventListener('error', function(event) {
    var image = event.target;
    if (!image || !image.matches || !image.matches('img.thumb-static') || image.dataset.fallbackAttempted) return;
    var fallback = image.dataset.fallback;
    if (!fallback || image.getAttribute('src') === fallback) return;
    image.dataset.fallbackAttempted = 'true';
    image.src = fallback;
}, true);

(function() {
    'use strict';

    function setupVideoPreview(container, grid) {
        if (!container || container.dataset.previewReady === 'true') return;
        var video = container.querySelector('.thumb-preview');
        var image = container.querySelector('.thumb-static');
        if (!video || !image) return;

        container.dataset.previewReady = 'true';
        var autoplay = grid.dataset.autoplayPreview !== 'false';
        var delay = parseInt(grid.dataset.previewDelay || '0', 10);
        if (Number.isNaN(delay)) delay = 0;
        var timer;
        var playing = false;
        var failed = false;
        var startX = 0;
        var startY = 0;
        var swiped = false;

        function stop() {
            clearTimeout(timer);
            video.classList.remove('is-previewing');
            image.classList.remove('is-previewing');
            video.pause();
            video.currentTime = 0;
            playing = false;
        }

        function start() {
            if (failed || playing) return;
            video.hidden = false;
            video.classList.add('is-previewing');
            image.classList.add('is-previewing');
            playing = true;
            video.play().catch(function() {
                failed = true;
                stop();
                video.hidden = true;
                container.removeAttribute('data-preview');
            });
        }

        video.addEventListener('error', function() {
            failed = true;
            stop();
            video.hidden = true;
            container.removeAttribute('data-preview');
        });

        if (autoplay) {
            container.addEventListener('pointerenter', function(event) {
                if (event.pointerType === 'mouse') timer = setTimeout(start, Math.max(0, delay));
            });
            container.addEventListener('pointerleave', function(event) {
                if (event.pointerType === 'mouse') stop();
            });
        }

        container.addEventListener('pointerdown', function(event) {
            if (event.pointerType !== 'touch') return;
            startX = event.clientX;
            startY = event.clientY;
            swiped = false;
        }, {passive: true});
        container.addEventListener('pointerup', function(event) {
            if (event.pointerType !== 'touch') return;
            var dx = event.clientX - startX;
            var dy = Math.abs(event.clientY - startY);
            if (dy >= 50 || Math.abs(dx) < 50) return;
            event.preventDefault();
            swiped = true;
            if (dx > 0) {
                start();
                timer = setTimeout(stop, 8000);
            } else {
                stop();
            }
        });
        container.addEventListener('click', function(event) {
            if (!swiped && !playing) return;
            event.preventDefault();
            event.stopPropagation();
            swiped = false;
            if (playing) stop();
        });
    }

    function initializeGrid(grid) {
        function initialize(node) {
            if (node.nodeType !== Node.ELEMENT_NODE) return;
            if (node.matches('.thumb-container[data-preview]')) setupVideoPreview(node, grid);
            node.querySelectorAll('.thumb-container[data-preview]').forEach(function(container) {
                setupVideoPreview(container, grid);
            });
        }

        initialize(grid);
        new MutationObserver(function(records) {
            records.forEach(function(record) {
                record.addedNodes.forEach(initialize);
            });
        }).observe(grid, {childList: true, subtree: true});
    }

    function initVideoPreviews() {
        document.querySelectorAll('[data-js-video-previews]').forEach(initializeGrid);
    }

    if (document.readyState === 'loading') {
        document.addEventListener('DOMContentLoaded', initVideoPreviews, {once: true});
    } else {
        initVideoPreviews();
    }
})();
