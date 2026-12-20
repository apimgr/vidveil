# Offline Access

VidVeil can be installed as a Progressive Web App on supported browsers. The
service worker is registered in the installed app only. An ordinary browser
tab removes any VidVeil worker and VidVeil Cache API caches left by an earlier
build. The manifest remains available for the browser's install controls.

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
or service-worker support while the server is reachable. Installed apps check
for updates at launch, when they return to the foreground, when connectivity
returns, and hourly while open. A waiting update is activated on the next page
load; an update that finishes while the app is open offers the normal update
prompt. The worker script is served at `/sw.js` with `Cache-Control: no-cache`.
