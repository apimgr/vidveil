// Service Worker for VidVeil PWA
// AI.md PART 16: PWA Support

// The server rewrites this cache-name placeholder and the asset stamp on each build.
const ASSET_STAMP = '__ASSET_STAMP__';
const CACHE_NAME = 'vidveil-cache-' + ASSET_STAMP;
const STRINGS_CACHE = 'vidveil-offline-strings';
const VARIANT_CACHE = 'vidveil-offline-variant';
const STATIC_META_CACHE = 'vidveil-static-meta-v1';
const STATIC_CACHE_MAX_BYTES = 50 * 1024 * 1024;
const STATIC_CACHE_MAX_AGE_MS = 7 * 24 * 60 * 60 * 1000;
const LARGE_CACHE_CHECK_BYTES = 1024 * 1024;
let staticCacheWrite = Promise.resolve();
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
  siteUnresponsive: 'This site did not respond',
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
    + '<meta name="color-scheme" content="dark light"><meta http-equiv="refresh" content="10">'
    + '<title>' + escapeHtml(strings.title) + '</title></head><body><main><h1>'
    + escapeHtml(navigator.onLine === false ? strings.heading : (strings.siteUnresponsive || DEFAULT_STRINGS.siteUnresponsive))
    + '</h1><p>' + escapeHtml(strings.message) + '</p>'
    + '<a href="">' + escapeHtml(strings.reload) + '</a></main></body></html>';
  return new Response(document, {
    status: 503,
    statusText: 'Service Unavailable',
    headers: { 'Content-Type': 'text/html; charset=utf-8' }
  });
}

function variantCacheRequest(clientId) {
  return new URL('/__offline-variant__/' + encodeURIComponent(clientId), self.location.origin).href;
}

function validOfflineVariant(value) {
  return typeof value === 'string' && /^(dark|light|auto)\.[a-z0-9-]{2,16}\.[a-f0-9]{64}$/.test(value);
}

async function fetchNavigation(request) {
  const deadline = Date.now() + NAV_TIMEOUT_MS;
  try {
    return await withTimeout(fetch(request), NAV_TIMEOUT_MS);
  } catch (error) {
    const remaining = deadline - Date.now();
    if (remaining <= 0) throw error;
    return withTimeout(fetch(request), remaining);
  }
}

async function offlineVariantForClient(clientId) {
  if (clientId) {
    try {
      const cache = await caches.open(VARIANT_CACHE);
      const stored = await cache.match(variantCacheRequest(clientId));
      if (stored) {
        const variant = await stored.text();
        if (validOfflineVariant(variant)) return variant;
      }
    } catch (_) {
      // A missing client variant falls through to the synthesized offline page.
    }
  }
  return '';
}

function syntheticPageRequest(request, variant) {
  const url = new URL(request.url);
  const key = new URL('/__offline/' + encodeURIComponent(variant) + url.pathname + url.search, self.location.origin);
  return new Request(key.href, { method: 'GET', headers: request.headers });
}

function staticMetadataRequest(request) {
  return new URL('/__static-meta__/' + encodeURIComponent(request.url), self.location.origin).href;
}

async function staticCacheTimestamp(request) {
  try {
    const metadata = await caches.open(STATIC_META_CACHE);
    const record = await metadata.match(staticMetadataRequest(request));
    return record ? Number(await record.text()) : 0;
  } catch (_) {
    return 0;
  }
}

async function pruneStaticCache(cache, requiredBytes) {
  const entries = [];
  let totalBytes = 0;
  for (const request of await cache.keys()) {
    const response = await cache.match(request);
    const size = Number(response && response.headers.get('Content-Length')) || 0;
    totalBytes += size;
    entries.push({ request, size, storedAt: await staticCacheTimestamp(request) });
  }
  entries.sort((left, right) => left.storedAt - right.storedAt);
  const metadata = await caches.open(STATIC_META_CACHE);
  for (const entry of entries) {
    if (totalBytes + requiredBytes <= STATIC_CACHE_MAX_BYTES) break;
    await cache.delete(entry.request);
    await metadata.delete(staticMetadataRequest(entry.request));
    totalBytes -= entry.size;
  }
  return totalBytes + requiredBytes <= STATIC_CACHE_MAX_BYTES;
}

async function cachedStaticResponse(cache, request) {
  const response = await cache.match(request);
  if (!response) return null;
  const storedAt = await staticCacheTimestamp(request);
  if (!storedAt || Date.now() - storedAt > STATIC_CACHE_MAX_AGE_MS) {
    await cache.delete(request);
    const metadata = await caches.open(STATIC_META_CACHE);
    await metadata.delete(staticMetadataRequest(request));
    return null;
  }
  return response;
}

function cacheStaticResponse(cache, request, response) {
  staticCacheWrite = staticCacheWrite.then(() => writeStaticResponse(cache, request, response));
  return staticCacheWrite;
}

async function writeStaticResponse(cache, request, response) {
  const size = Number(response.headers.get('Content-Length'));
  if (!Number.isFinite(size) || size < 0 || size > STATIC_CACHE_MAX_BYTES) return;
  if (size >= LARGE_CACHE_CHECK_BYTES && navigator.storage && navigator.storage.estimate) {
    try {
      const estimate = await navigator.storage.estimate();
      if (estimate.quota && estimate.usage + size > estimate.quota) return;
    } catch (_) {
      // Storage estimates are advisory; the cache write remains best-effort.
    }
  }
  if (!await pruneStaticCache(cache, size)) return;
  await cache.put(request, response.clone());
  const metadata = await caches.open(STATIC_META_CACHE);
  await metadata.put(staticMetadataRequest(request), new Response(String(Date.now())));
}

async function deletePageCopies(cache, request) {
  const original = new URL(request.url);
  const keys = await cache.keys();
  const copies = keys.filter(key => {
    const url = new URL(key.url);
    if (!url.pathname.startsWith('/__offline/')) return false;
    const variantEnd = url.pathname.indexOf('/', '/__offline/'.length);
    return variantEnd >= 0 && url.pathname.slice(variantEnd) === original.pathname && url.search === original.search;
  });
  await Promise.all(copies.map(key => cache.delete(key)));
}

self.addEventListener('install', event => {
  event.waitUntil(caches.open(CACHE_NAME).then(async cache => {
    await Promise.all(PRECACHE_ASSETS.map(async asset => {
      const request = new Request(new URL(asset, self.location.origin).href);
      const response = await fetch(request);
      if (!response.ok || response.redirected) throw new Error('Failed to precache static asset');
      await cacheStaticResponse(cache, request, response);
    }));
  }));
});

self.addEventListener('activate', event => {
  event.waitUntil(
    caches.keys()
      .then(keys => Promise.all(keys
        .filter(key => key.startsWith('vidveil-cache-') && key !== CACHE_NAME)
        .map(key => caches.delete(key))))
      // Page variant is resent by app.js after activation; discard old
      // client identifiers so preferences do not outlive their documents.
      .then(() => caches.delete(VARIANT_CACHE))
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
      const clientVariant = await offlineVariantForClient(event.clientId);
      try {
        const response = await fetchNavigation(request);
        const responseVariant = response.headers.get('X-Offline-Variant');
        if (response.ok && !response.redirected && response.headers.get('X-Offline-Cache') === 'public' && validOfflineVariant(responseVariant)) {
          try {
            await cache.put(syntheticPageRequest(request, responseVariant), response.clone());
          } catch (_) {
            // Cache quota or policy failures must not block the live page.
          }
        } else {
          await deletePageCopies(cache, request).catch(() => {});
        }
        return response;
      } catch (_) {
        try {
          if (clientVariant) {
            const cached = await cache.match(syntheticPageRequest(request, clientVariant));
            if (cached && cached.ok && !cached.redirected) return cached;
          }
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
      const cached = await cachedStaticResponse(cache, request);
      if (cached) return cached;
      try {
        const response = await fetch(request);
        if (response.ok && !response.redirected) {
          await cacheStaticResponse(cache, request, response).catch(() => {});
        }
        return response;
      } catch (_) {
        return new Response('', { status: 504, statusText: 'Gateway Timeout' });
      }
    }).catch(() => new Response('', { status: 504, statusText: 'Gateway Timeout' })));
    return;
  }

  if (url.pathname.startsWith('/static/')) {
    event.respondWith(caches.open(CACHE_NAME)
      .then(async cache => {
        const cached = await cachedStaticResponse(cache, request);
        if (cached) return cached;
        const response = await fetch(request);
        if (response.ok && !response.redirected) {
          await cacheStaticResponse(cache, request, response).catch(() => {});
        }
        return response;
      })
      .catch(() => new Response('', { status: 504, statusText: 'Gateway Timeout' })));
    return;
  }

  event.respondWith(fetch(request)
    .catch(() => new Response('', { status: 504, statusText: 'Gateway Timeout' })));
});

self.addEventListener('message', event => {
  const data = event.data;
  if (data && data.type === 'OFFLINE_VARIANT' && event.source && event.source.id && validOfflineVariant(data.variant)) {
    event.waitUntil(caches.open(VARIANT_CACHE).then(cache => cache.put(
      variantCacheRequest(event.source.id),
      new Response(data.variant, { headers: { 'Content-Type': 'text/plain; charset=utf-8' } })
    )));
    return;
  }
  if (data && data.type === 'SKIP_WAITING') self.skipWaiting();
});
