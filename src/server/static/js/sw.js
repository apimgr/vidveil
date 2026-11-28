// Service Worker for VidVeil PWA
// AI.md PART 16: PWA Support

// The server rewrites this cache-name placeholder and the asset stamp on each build.
const CACHE_NAME = 'vidveil-cache-v1';
const ASSET_STAMP = '__ASSET_STAMP__';
const STRINGS_CACHE = 'vidveil-offline-strings';
const CONTEXT_CACHE = 'vidveil-offline-context';
const PRECACHE_ASSETS = [
  '/static/css/common.css?v=' + ASSET_STAMP,
  '/static/css/components.css?v=' + ASSET_STAMP,
  '/static/css/public.css?v=' + ASSET_STAMP,
  '/static/js/app.js?v=' + ASSET_STAMP,
  '/static/icons/icon-192.png?v=' + ASSET_STAMP,
  '/static/icons/icon-512.png?v=' + ASSET_STAMP
];

const NAV_TIMEOUT_MS = 8000;
const DEFAULT_STRINGS = {
  lang: 'en',
  dir: 'ltr',
  title: 'Offline',
  heading: 'You are offline',
  message: 'This page could not be loaded and no cached copy is available. Check your connection and try again.',
  reload: 'Reload'
};

function withTimeout(promise, ms) {
  return new Promise((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error('Navigation request timed out')), ms);
    promise.then(
      value => { clearTimeout(timer); resolve(value); },
      error => { clearTimeout(timer); reject(error); }
    );
  });
}

function escapeHtml(value) {
  return String(value).replace(/[&<>"']/g, character => ({
    '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;'
  }[character]));
}

async function offlineFallbackResponse() {
  let strings = DEFAULT_STRINGS;
  try {
    const cache = await caches.open(STRINGS_CACHE);
    const stored = await cache.match(new URL('/offline-strings.json', self.location.origin).href);
    if (stored) strings = Object.assign({}, DEFAULT_STRINGS, await stored.json());
  } catch (_) {
    strings = DEFAULT_STRINGS;
  }

  const document = '<!doctype html><html lang="' + escapeHtml(strings.lang) + '" dir="' + escapeHtml(strings.dir)
    + '"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">'
    + '<title>' + escapeHtml(strings.title) + '</title></head><body><main><h1>'
    + escapeHtml(strings.heading) + '</h1><p>' + escapeHtml(strings.message) + '</p>'
    + '<a href="">' + escapeHtml(strings.reload) + '</a></main></body></html>';
  return new Response(document, {
    status: 503,
    statusText: 'Service Unavailable',
    headers: { 'Content-Type': 'text/html; charset=utf-8' }
  });
}

function contextCacheRequest(clientId) {
  return new URL('/__offline-context__/' + encodeURIComponent(clientId), self.location.origin).href;
}

async function contextForClient(clientId, request) {
  if (clientId) {
    try {
      const cache = await caches.open(CONTEXT_CACHE);
      const stored = await cache.match(contextCacheRequest(clientId));
      if (stored) {
        const context = await stored.json();
        if (!context.lang) context.lang = request.headers.get('Accept-Language') || '';
        return context;
      }
    } catch (_) {
      // An unavailable context cache falls back to the request's language header.
    }
  }
  return {
    theme: 'auto',
    lang: request.headers.get('Accept-Language') || '',
    consent: ''
  };
}

async function contextHash(context) {
  const bytes = new TextEncoder().encode(JSON.stringify(context));
  const digest = await crypto.subtle.digest('SHA-256', bytes);
  return Array.from(new Uint8Array(digest), byte => byte.toString(16).padStart(2, '0')).join('');
}

async function variantRequest(request, context) {
  const url = new URL(request.url);
  url.searchParams.set('__offline_context', await contextHash(context));
  return new Request(url.href, { method: 'GET', headers: request.headers });
}

function basePageURL(request) {
  const url = new URL(request.url);
  url.searchParams.delete('__offline_context');
  return url.href;
}

async function deletePageCopies(cache, request) {
  const base = basePageURL(request);
  const keys = await cache.keys();
  await Promise.all(keys.filter(key => basePageURL(key) === base).map(key => cache.delete(key)));
}

self.addEventListener('install', event => {
  event.waitUntil(caches.open(CACHE_NAME).then(cache => cache.addAll(PRECACHE_ASSETS)));
});

self.addEventListener('activate', event => {
  event.waitUntil(
    caches.keys()
      .then(keys => Promise.all(keys
        .filter(key => key.startsWith('vidveil-cache-') && key !== CACHE_NAME)
        .map(key => caches.delete(key))))
      // Page context is resent by app.js after activation; discard old
      // client identifiers so preferences do not outlive their documents.
      .then(() => caches.delete(CONTEXT_CACHE))
      .then(() => self.clients.claim())
  );
});

self.addEventListener('fetch', event => {
  const request = event.request;
  const url = new URL(request.url);
  if (request.method !== 'GET' || url.origin !== self.location.origin) return;
  if (url.pathname.startsWith('/api/')) return;

  if (request.mode === 'navigate') {
    event.respondWith((async () => {
      const cache = await caches.open(CACHE_NAME);
      const context = await contextForClient(event.clientId, request);
      const key = await variantRequest(request, context);
      try {
        const response = await withTimeout(fetch(request), NAV_TIMEOUT_MS);
        if (response.ok && !response.redirected && response.headers.get('X-Offline-Cache') === 'public') {
          try {
            await cache.put(key, response.clone());
          } catch (_) {
            // Cache quota or policy failures must not block the live page.
          }
        } else {
          await deletePageCopies(cache, request).catch(() => {});
        }
        return response;
      } catch (_) {
        try {
          const cached = await cache.match(key);
          if (cached && cached.ok && !cached.redirected) return cached;
        } catch (_) {
          // A cache failure falls through to the synthesized response.
        }
        return offlineFallbackResponse();
      }
    })().catch(() => offlineFallbackResponse()));
    return;
  }

  if (url.pathname === '/static/css/runtime.css'
      || url.pathname === '/static/css/swagger-theme.css'
      || url.pathname === '/static/css/graphql-theme.css') {
    event.respondWith(caches.open(CACHE_NAME).then(async cache => {
      try {
        const response = await fetch(request);
        if (response.ok && !response.redirected) await cache.put(request, response.clone());
        return response;
      } catch (_) {
        const cached = await cache.match(request);
        return cached || new Response('', { status: 504, statusText: 'Gateway Timeout' });
      }
    }).catch(() => new Response('', { status: 504, statusText: 'Gateway Timeout' })));
    return;
  }

  if (url.pathname.startsWith('/static/')) {
    event.respondWith(caches.open(CACHE_NAME)
      .then(cache => cache.match(request)
        .then(cached => cached || fetch(request).then(response => {
          if (response.ok && !response.redirected) {
            cache.put(request, response.clone()).catch(() => {});
          }
          return response;
        })))
      .catch(() => new Response('', { status: 504, statusText: 'Gateway Timeout' })));
    return;
  }

  event.respondWith(fetch(request)
    .catch(() => new Response('', { status: 504, statusText: 'Gateway Timeout' })));
});

self.addEventListener('message', event => {
  const data = event.data;
  if (data && data.type === 'SET_OFFLINE_CONTEXT' && event.source && event.source.id) {
    const context = data.context || {};
    const safeContext = {
      theme: ['dark', 'light', 'auto'].includes(context.theme) ? context.theme : 'auto',
      lang: typeof context.lang === 'string' ? context.lang.slice(0, 128) : '',
      consent: typeof context.consent === 'string' ? context.consent.slice(0, 4096) : ''
    };
    event.waitUntil(caches.open(CONTEXT_CACHE).then(cache => cache.put(
      contextCacheRequest(event.source.id),
      new Response(JSON.stringify(safeContext), { headers: { 'Content-Type': 'application/json' } })
    )));
    return;
  }
  if (data && data.type === 'SKIP_WAITING') self.skipWaiting();
});
