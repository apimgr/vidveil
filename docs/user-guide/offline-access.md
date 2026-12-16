# Offline Access

VidVeil can be installed as a Progressive Web App on supported browsers. When
the service worker is available, it keeps the app's static assets and eligible
public information pages available for offline reading.

Public pages are cached separately for the selected theme, language, and
consent preferences. Search, owner-token management, favorites, preferences,
and other visitor-specific pages are not cached. Forms are never queued or
submitted while offline.

Navigations try the live server first. If it cannot be reached, VidVeil shows a
matching cached public page when one is available. Otherwise it displays an
offline message with a reload link. A page that was cached before it became
private is removed from the offline cache when the server next returns that
page.

The offline page is an enhancement. VidVeil remains usable without JavaScript
or service-worker support while the server is reachable.
