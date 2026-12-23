## Project description

VidVeil is a privacy-respecting meta search engine for adult video content. It searches across multiple video sites and presents results from the selected sources in one place. It is for privacy-conscious visitors, self-hosters, developers integrating video search, and people who need access through Tor.

VidVeil minimizes retained search data while being clear that service access logs can contain request metadata. It does not have conventional user accounts. Anonymous owner tokens let visitors keep private resources such as favorites without creating named profiles.

## Project variables

project_name:      vidveil
project_org:       apimgr
internal_name:     vidveil
internal_org:      apimgr
app_name:          vidveil
official_site:     https://x.scour.li
coverage_minimum:  60
owner_token:       vidveil_owner_token_ab5213f6

## Business logic

### Product scope & non-goals

**Target users:**
- Privacy-conscious visitors searching adult video content.
- Self-hosters who want to operate a private search service.
- Small and medium-sized businesses and enterprise operators, including those without deep technical experience.
- Developers who need a unified video search service.
- Visitors who access the service through Tor or I2P.

**Features:**
- **Offline access:** The installable PWA keeps static assets and eligible public information pages available offline, partitioned by the visitor's theme, language, and consent preferences. Private pages and form submissions remain online-only; when no matching public page is cached, the app shows a localized offline message.
- **Video search:** Search across 27 registered video engines, target available engines with bang shortcuts, and receive results as engines respond. Bang shortcuts reflect current engine availability; disabled or unavailable engines have no usable bang. A failing or rate-limited source must not prevent results from other sources. Search responses use canonical engine names and display names; blank engine selection means all available engines. The `hellporno`, `nonktube`, `pornbox`, `porntube`, `txxx`, and `vjav` sources are unregistered because they currently return access-blocked, cookie-gated, or unrendered pages. Retest these sources before registering them again.
- **Result discovery:** Refine searches with autocomplete, related searches, source selection, duration and quality filters, sorting, and pagination. Results must match the query's explicit semantic intent; female-only searches such as `lesbian` exclude results identified as including male participants. Entries whose titles or descriptions identify a video as disabled, inactive, deleted, removed, or otherwise unavailable are not valid videos and must not appear in results. The server applies preferences, filtering, sorting, and pagination, and reports the aggregate count collected from responding sources rather than only the displayed page. Upstream sites do not consistently expose all-pages hit counts, so this count covers the results returned for the requested upstream page. When a playable video preview is unavailable, use the result thumbnail as the visual preview. The visitor's recent-search list is private and is not held by the service as per-visitor history; privacy-filtered recent queries may separately appear in public Atom/RSS feeds. Recent-search entries differing only by case or whitespace are deduplicated.
- **Privacy:** Proxy thumbnails through VidVeil, provide optional analytics only with visitor consent, and disclose that access logs may contain request metadata. Consent, opt-out, and announcement-dismissal choices are cookie-only, so their forms remain usable during database maintenance. The privacy page lists export, correction, and deletion rights when the configured controls support them. Tor visitors can read operator and third-party policy content without following external links out of the network. Public Atom and RSS feeds may include only privacy-filtered query text and timestamps; entries are bounded and are not retained across server restarts.
- **Private favorites:** Visitors can save, organize, export, import, and clear favorites. Clearing requires confirmation after the visitor selects Clear all. Browser imports use the dedicated `/favorites/import` page and return to `/favorites`; when an import creates the anonymous owner, its primary token is revealed once on `/favorites`. Imports accept the exported array or an object containing a `favorites` array, pasted video URLs, HTML containing links, or `.txt` and `.html` files. URL imports fetch page metadata concurrently with a bounded worker pool while preserving input order; only registered, available video sources are used, and unavailable pages or unsupported domains are skipped. Entries whose titles or descriptions identify a video as disabled, inactive, deleted, removed, or otherwise unavailable are invalid and are skipped; unavailable saved entries are excluded from favorites lists and exports. Favorites retain the page URL, title, description, thumbnail, playable video preview when supplied by the source, and source. Imports fill missing thumbnails or playable previews when source metadata is available; otherwise the thumbnail remains the visual fallback and a preview is omitted. Thumbnail and preview media use the service's validated privacy proxies. Favorites belong to an anonymous owner, are unique by result URL for that owner, and remain private to that owner. A visitor can manage their own favorites without creating a conventional account.
- **Owner token management:** Owners can restore access to their resources and manage their own primary and linked tokens. Restoring a different primary token while this browser has a valid owner token merges this browser's favorites and linked tokens into the restored owner atomically. Duplicate favorites collapse, token-name conflicts receive a numbered suffix, and the previous primary remains usable as a linked read-write token. The merge is refused without changing either owner if it would exceed the configured active linked-token limit. A linked token can be used for automation without sharing the primary token.
- **Preferences:** Visitors can choose appearance, language, search behavior, and result preferences. Preferences are visitor-scoped and do not require an account. The interface supports English, Arabic, German, Spanish, French, Italian, Japanese, and Chinese.
- **Content safeguards:** GeoIP is always active. Operators may configure request-country policies; the project has no durable public content records, so GeoIP content restrictions remain empty. AI-generated content is filtered by default, with a visitor preference to show it.
- **Service information:** Visitors can read public information, privacy, help, terms, and security reporting content. Operators can extend the built-in About and Privacy pages, replace Terms, append custom footer content while preserving built-in footer rows, and add a localized header fragment; operator-provided content is displayed safely. Search engine metadata and canonical links follow operator SEO settings, and private instances can disable indexing. The report form accepts security reports, terms violations, DMCA notices, and privacy requests; it is not a general support or feedback channel. The service provides a homepage and REST, GraphQL, Swagger/OpenAPI, and MCP interfaces for supported search and discovery functions.
- **Homepage content:** The localized title is “Video Search,” naming the homepage function rather than repeating the product brand, and the English source description is “Search videos across sources with a privacy-first experience.” The homepage includes its project search section, browser-local recent searches, and autocomplete for search terms and currently available bang shortcuts; it has no additional content sections by default.
- **Contact and security reports:** Contact and security-report submissions are checked for validity and abuse before delivery or creation. Tor and I2P requests use the built-in challenge and do not share a tunnel-wide per-IP submission limit.
- **Operator control:** Operators configure the service through operator settings and command-line tools. The maintenance CLI can set the configured server mode to production, development, or debug. Setup creates a missing `server.yml` only; root must confirm creation, and root-only recovery guidance inspects existing configuration without changing it. Built-in scheduled tasks retain run state across restarts and can be configured without a browser-based administration product. Storage-health and low-disk alerts are deduplicated, recover automatically, and use email only when SMTP is available. Backups are encrypted and support scheduled daily incrementals. The maintenance CLI can verify an archive before restore. There is no browser-based operator administration product.
- **Privacy network access:** Tor hidden-service access starts automatically when Tor is installed. Outbound Tor routing follows the operator's server-wide setting. I2P eepsite access is enabled by default in container images and remains opt-in on local machine and VM installs. Visitors cannot override either operator setting.

**Guest preferences:** Visitors can personalize how results and pages are presented without creating an account. Preferences are private to each visitor, remain separate from named-user data, and are included in preference export/import.

| Preference | Choices | Default |
|------------|---------|---------|
| Result density | Comfortable, default, compact | Default |
| Thumbnail size | Small, medium, large | Medium |
| Preview playback | On or off | On |
| Preview start delay | 0, 200, 500, or 1000 milliseconds | 0 |
| Results per page | 0 (infinite scrolling), 20, 50, or 100 | Infinite scrolling |
| Open search results and Favorites in a new tab | On or off | On |
| Show preview before opening a result | On or off | On |
| Show AI-generated content | On or off | Off |
| Default duration filter | Any, short, medium, long | Any |
| Minimum video quality | Any, 240p, 360p, 480p, 720p, 1080p, or 2160p | 360p |
| Default result order | Relevance, longest, shortest, most viewed, or highest quality | Relevance |
| Minimum video duration | 0, 1, 3, 5, 10, 20, or 30 minutes | 10 minutes |
| Maximum recent searches | Unlimited, 10, 25, 50, or 100 | Unlimited |
| Clear recent searches after | Never, 1, 7, or 30 days | Never |
| Search engines | All available engines or a visitor-selected subset | All available engines |

**Non-goals:**
- Named user accounts, social profiles, organizations, or multi-tenant workspaces.
- Server-side per-visitor search history or persistent storage of search results. Visitors may keep a private search-history convenience; short-lived result caching and privacy-filtered public recent-search feeds are separate product behaviors.
- Paid plans, premium features, or advertising-based targeting.
- A guarantee that any third-party video site remains available or returns complete results.

### Roles & permissions

| Role | Product permissions |
|------|---------------------|
| Anonymous visitor | Search and browse public results; manage only favorites and linked tokens belonging to their anonymous owner; change their own preferences. |
| Operator | Configure and administer the service through operating-system access and the supported command-line interface. |

There are no conventional user accounts. Possession of an owner's valid token identifies that anonymous owner for private resources. Public search does not require an owner token.

### Data model & sensitivity

- **Video result:** A transient, available video result has an engine-specific identity, title, source link, thumbnail, source name, and available descriptive metadata such as duration, views, quality, publication date, tags, performer, preview, or download information. A title or description that identifies a video as disabled, inactive, deleted, removed, or otherwise unavailable makes it an invalid result. Search results are not durable public content records and are ineligible for GeoIP content restrictions.
- **Engine:** A searchable source has a name, display name, availability, and supported search or media capabilities. Visitors can see which media details are available for each source. VidVeil registers 27 engines. Individual sources can become unavailable.
- **Search:** Search history remains private to the visitor and is not retained by the service as per-visitor history. Search terms that pass the required privacy filters may appear as query text and timestamps in bounded public Atom and RSS feeds. Queries and results are otherwise transient service data.
- **Favorite:** A visitor-owned saved result represents an available video and can include its source link, title, description, thumbnail, playable preview URL, source, and creation time. Favorites are private to their anonymous owner and persist until that owner removes them or the service data is removed. Unavailable video entries are not valid favorites and are excluded from favorites lists and exports.
- **Owner token:** A credential grants access to one anonymous owner's private resources. Primary and linked tokens have distinct management roles; tokens are sensitive and must not be exposed in public output.
- **System ownership:** VidVeil currently has no server-managed private product resources. Search results are transient, and favorites belong to anonymous visitor owners.
- **Visitor preference:** Appearance, language, and search preferences belong to the visitor's browser and are not tied to a named account. The default language picker offers English, Arabic, German, Spanish, French, Italian, Japanese, and Chinese; operators may narrow the picker to any embedded locales while keeping the six required locales enabled.
- **Operational and compliance information:** Service configuration, security events, backups, certificates, and network identity data may be sensitive. Their handling and retention follow AI.md.

### Trust boundaries & external services

| Boundary | Product assumption | Expected failure behavior |
|----------|--------------------|---------------------------|
| Video search engines | Third-party sites and their responses are untrusted and may change or be unavailable. | Report unavailable sources while continuing with usable results from other engines. |
| Thumbnail and preview sources | External media may be unsafe, malformed, or privacy-invasive. | Serve media through the service's privacy protections; omit unusable media. |
| Tor | Tor may be available on the local machine or deployment, but is not guaranteed. | Preserve ordinary service access when Tor is unavailable. |
| GeoIP and public blocklist data | GeoIP uses the `origin-asn` ASN, `user-country` country, and DB-IP city datasets distributed by sapics/ip-location-db; data can be stale or temporarily unreachable. | Validate each downloaded MMDB against its expected type, metadata, and known-address lookup; retain the last usable data and fail open on lookup errors without treating location data as authoritative identity. |
| Public address detection | The server makes family-specific plain-HTTP requests in order to `ifcfg.us`, `ifconfig.co`, `ifconfig.me`, `api.ipify.org`, `icanhazip.com`, and `checkip.amazonaws.com`. These providers receive the server's network request and can observe its egress IP and request metadata; no visitor address or other payload is sent. Service and policy references: [ifcfg.us](http://ifcfg.us/) (no separate privacy policy was found), [ifconfig.co](http://ifconfig.co/), [ifconfig.me](http://ifconfig.me/), [ipify](http://api.ipify.org/), [icanhazip.com](http://icanhazip.com/), and [AWS Privacy Notice](https://aws.amazon.com/privacy/). | Accept only HTTP 200 responses containing a bare public address of the requested family; never follow redirects. Fall through on request errors, non-200 responses, or invalid bodies. If all IPv6 lookups fail, use a global-unicast local IPv6 interface address; if all IPv4 lookups fail, leave IPv4 unresolved. Each request has a 3-second timeout. |
| Incoming visitors and clients | Requests may be malformed or malicious. | Validate requests and return safe errors without exposing private data or internals. |

### Browser permissions

VidVeil does not use browser camera, microphone, geolocation, sensors, USB, MIDI, display capture, or other locked browser capabilities. Server-side GeoIP lookup does not request browser geolocation.

```yaml
uses_accelerometer: false
uses_ambient_light_sensor: false
uses_battery: false
uses_camera: false
uses_display_capture: false
uses_geolocation: false
uses_gyroscope: false
uses_hid: false
uses_idle_detection: false
uses_magnetometer: false
uses_microphone: false
uses_midi: false
uses_screen_wake_lock: false
uses_serial: false
uses_usb: false
uses_xr_spatial_tracking: false
```

### Threat model & abuse cases

**Primary assets:** visitor privacy; availability of the search service; integrity of operator configuration; and the confidentiality of favorites and owner tokens.

**Untrusted inputs:** search queries, filters, client-provided preferences, external engine responses, external media, and incoming HTTP requests.

The service must limit the risk of correlating visitors with searches, leaking visitor IP addresses to thumbnail providers, injecting hostile engine content into pages, using media handling as a route to internal services, abusing search volume to exhaust resources, bypassing configured geographic restrictions, and taking over private resources through stolen or mishandled tokens. Access logs may contain request metadata, including query strings depending on operator configuration, and this must be disclosed accurately.

### Security decisions & exceptions

| Decision | Product reason |
|----------|-----------------|
| No conventional user accounts or public profiles | Named accounts would create an unnecessary identity layer for a privacy-focused search service. |
| Anonymous owner tokens protect private favorites and token management | Visitors need continuity for private resources without registering a named account. |
| The service does not retain per-visitor search history | Persistent per-visitor history would increase the amount of sensitive visitor data held by the service. |
| Recent-search feeds include only privacy-filtered queries and are bounded | A public feed can support discovery without exposing queries that fail the required privacy checks or retaining the feed across restarts. |
| Thumbnails are served through VidVeil | Direct requests to third-party thumbnail providers would expose visitor network information. |
| AI-generated content is filtered by default | Visitors should not be shown such results unless they choose to enable them. |
| Tor request policy defaults to allow | Operators may explicitly deny Tor requests; this project has no eligible content records for TOR content-ID restrictions, and unavailable GeoIP data applies no country or content restrictions. |
| Search engines are configured for the service as a whole | Visitors may choose among the available engines, while operators control which sources the service contacts. |

### Health reporting

The public `/server/healthz` page and API report service status in their negotiated formats. A malformed operator token or unreadable `secrets.yml` is reported as a degraded reason by name; health responses never expose credential values.

### Homepage

- `title`: “Video Search”.
- `description`: “Search videos across sources with a privacy-first experience.”
- `lead_component`: `Search and suggestions`.
- `sections`, in order:
  - `id`: `recent-searches`; `title` and `description`: empty; `component`: `Recent searches`.
- `actions`, `badge`, and `stats`: none by default.

The search form is the primary function of the homepage. Recent searches are private to the visitor and stored only in browser-local storage; the server does not retain per-visitor search history. Both components render directly on the page without section cards or headings.

### Page routes

| Path | Method | Auth requirement | Purpose and form fields | Paired API route |
|------|--------|------------------|------------------------|------------------|
| `/` | GET | Public | Render the search homepage and browser-local recent-searches component; no form fields. | N/A |
| `/search` | GET | Public | Search available video sources and render server-computed results; query parameters carry the search and filters. | `/api/{api_version}/search` |
| `/age-verify` | GET | Public | Render age verification; optional `redirect` query value selects the safe local return path. | N/A |
| `/age-verify` | POST | Public; CSRF token | Save the age-verification choice; fields: `csrf_token`, `redirect`. | N/A |
| `/favorites` | GET | Public; owner-token cookie scopes private data | Render the visitor's private favorites; no form fields. | `GET /api/{api_version}/favorites` |
| `/favorites` | POST | Public; CSRF token; owner-token cookie for an existing owner | Add or remove a favorite; fields: `csrf_token`, `_method`, `id`, `url`, `title`, `description`, `thumbnail`, `preview_url`, `source`, `redirect`. | `POST /api/{api_version}/favorites` |
| `/favorites/export` | GET | Owner-token cookie required | Export the visitor's private favorites; no form fields. | `GET /api/{api_version}/favorites` |
| `/favorites/import` | GET | Public; owner-token cookie scopes the destination | Render the dedicated favorites import form; no form fields. | N/A |
| `/favorites/import` | POST | CSRF token; owner-token cookie required | Import pasted or uploaded favorites; fields: `csrf_token`, `file` or `urls`. | `POST /api/{api_version}/favorites/import` |
| `/server/preferences` | GET | Public; visitor-scoped | Render visitor-scoped preferences; no form fields. | N/A |
| `/server/preferences` | POST | Public; CSRF token | Save or reset cookie-backed preferences; fields: `csrf_token`, `action`, `redirect`, `lang`, `theme`, `vidveil_pref_*`, `consent_form`, `consent_preferences`, `consent_analytics`, `ccpa_opt_out`, `engines_selection_set`, `engines`. | N/A |
| `/server/preferences/sync` | GET | Public; visitor-scoped | Render export URL/code and import form; no form fields. | N/A |
| `/server/preferences/sync` | POST | Public; CSRF token | Restore preferences from a sync code; fields: `csrf_token`, `code`, and optional preference query values. | N/A |
| `/server/preferences/sync/import` | GET | Public; visitor-scoped | Apply a sync code or direct preference values and redirect to a clean URL; query fields: `code` or supported preference values. | N/A |
| `/server/preferences/tokens` | GET | Public; owner-token cookie scopes token data | Render the anonymous owner's token list and controls; no form fields. | N/A |
| `/server/preferences/tokens` | POST | CSRF token; owner-token cookie required | Create a linked owner token; fields: `csrf_token`, `name`, `scope`, `expires_preset`, `expires_date`. | N/A |
| `/server/preferences/token/restore` | POST | Public; CSRF token | Restore an owner identity in this browser; fields: `csrf_token`, `token`. | N/A |
| `/server/preferences/token/create` | POST | Public; CSRF token | Create the anonymous owner's primary token; field: `csrf_token`. | N/A |
| `/server/preferences/token/forget` | POST | Public; CSRF token | Forget the saved owner token from this browser; field: `csrf_token`. | N/A |
| `/server/preferences/token/reveal` | POST | Owner-token cookie; CSRF token | Reveal the owner's primary token once; field: `csrf_token`. | N/A |
| `/server/preferences/token/rotate` | POST | Owner-token cookie; CSRF token | Rotate the owner's primary token; fields: `csrf_token`, `confirm=rotate`. | N/A |
| `/server/preferences/token/revoke` | POST | Owner-token cookie; CSRF token | Revoke the owner's primary token; fields: `csrf_token`, `confirm`. | N/A |
| `/server/preferences/tokens/{token_id}/reveal` | POST | Owner-token cookie; CSRF token | Reveal the selected linked token once; field: `csrf_token`. | N/A |
| `/server/preferences/tokens/{token_id}/rotate` | POST | Owner-token cookie; CSRF token | Rotate the selected linked token; field: `csrf_token`. | N/A |
| `/server/preferences/tokens/{token_id}/update` | POST | Owner-token cookie; CSRF token | Update selected linked-token metadata; fields: `csrf_token`, `name`, `scope`, `expires_preset`, `expires_date`. | N/A |
| `/server/preferences/tokens/{token_id}/revoke` | POST | Owner-token cookie; CSRF token | Revoke the selected linked token; fields: `csrf_token`, `confirm`. | N/A |
| `/server/announcements/dismiss` | POST | Public; CSRF token | Dismiss an announcement in the visitor cookie; fields: `csrf_token`, `id`, `return_to`. | N/A |
| `/server/contact` | GET | Public | Render contact and security-report forms; no form fields. | N/A |
| `/server/contact` | POST | Public; CSRF, one-time form token, rate limit, and challenge as configured | Review or submit contact/security reports; fields depend on `type` and `step`, including `name`, `email`, `message`, security-report fields, challenge fields, and review confirmation. | N/A |

### API routes

| Path | Method | Purpose | Auth | GraphQL field |
|------|--------|---------|------|---------------|
| `/api/{api_version}/search.rss` | GET | Return current search results as RSS 2.0; requires `q`. | None | `searchRSSFeed` |
| `/api/{api_version}/search.atom` | GET | Return current search results as Atom 1.0; requires `q`. | None | `searchAtomFeed` |
| `/api/{api_version}/homepage` | GET | Return localized homepage content with stable section and item IDs. | None | `homepageData` |
| `/api/{api_version}/search` | GET | Search available video engines with filters and pagination. | None | `searchVideos` |
| `/api/{api_version}/search/batch` | POST | Search a bounded batch of requests. | None | `batchSearch` |
| `/api/{api_version}/bangs` | GET | Return available bang shortcuts. | None | `bangs` |
| `/api/{api_version}/bangs/autocomplete` | GET | Find bang shortcuts matching a query. | None | `autocompleteBangs` |
| `/api/{api_version}/engines` | GET | Return registered engines and capabilities. | None | `engines` |
| `/api/{api_version}/engines/health` | GET | Return engine availability and health. | None | `engineHealth` |
| `/api/{api_version}/engines/{name}` | GET | Return details and capabilities for an engine. | None | `engineDetails` |
| `/api/{api_version}/stats` | GET | Return public aggregate service statistics. | None | `serverStats` |
| `/api/{api_version}/version` | GET | Return running service version information. | None | `serverVersion` |
| `/api/{api_version}/server/healthz` | GET | Return service health. | None | `health` |
| `/api/{api_version}/server/about` | GET | Return localized About content. | None | `serverAbout` |
| `/api/{api_version}/server/privacy` | GET | Return the privacy policy and data practices. | None | `serverPrivacy` |
| `/api/{api_version}/server/dpo` | GET | Return data protection officer information. | None | `serverDPO` |
| `/api/{api_version}/server/auth/check` | GET | Check the supplied server token. | Bearer token | - (Authenticated) |
| `/api/{api_version}/server/contact` | GET | Return the stateful contact form descriptor. | None | - (Stateful) |
| `/api/{api_version}/server/contact` | POST | Submit a contact message or security report. | None | - (write method) |
| `/api/{api_version}/server/help` | GET | Return server help content and page links. | None | `serverHelp` |
| `/api/{api_version}/server/help/mcp` | GET | Return MCP integration help. | None | `serverHelpMCP` |
| `/api/{api_version}/server/terms` | GET | Return localized terms. | None | `serverTerms` |
| `/api/{api_version}/server/security` | GET | Return security contact information. | None | `serverSecurity` |
| `/api/{api_version}/server/security/policy` | GET | Return the security disclosure policy. | None | `serverSecurityPolicy` |
| `/api/{api_version}/server/security/thanks` | GET | Return credited security researchers. | None | `serverSecurityThanks` |
| `/api/{api_version}/server/reports/{name}` | POST | Accept a browser security report. | None | - (write method) |
| `/api/{api_version}/proxy/thumbnails` | GET | Fetch a validated remote thumbnail. | None | - (Binary) |
| `/api/{api_version}/proxy/videos` | GET | Fetch a validated remote video stream. | None | - (Binary) |
| `/api/{api_version}/cli/binaries/{filename}` | GET | Download a verified CLI release binary. | Optional operator token | - (Binary) |
| `/api/{api_version}/favorites` | GET | List private favorites. | Owner token | - (Authenticated) |
| `/api/{api_version}/favorites` | POST | Save a favorite. | Owner token when configured | - (write method) |
| `/api/{api_version}/favorites/{id}` | DELETE | Remove a private favorite. | Owner token | - (write method) |
| `/api/{api_version}/favorites` | DELETE | Clear private favorites. | Owner token | - (write method) |
| `/api/{api_version}/favorites/import` | POST | Import favorites from supported data and URLs. | Owner token | - (write method) |
| `/api/{api_version}/server/preferences` | GET | Read this visitor's preferences. | Visitor cookies | - (Personalized) |
| `/api/{api_version}/server/preferences` | POST | Update this visitor's preferences. | Visitor cookies | - (write method) |
| `/api/{api_version}/server/preferences/sync` | GET | Export this visitor's preferences. | Visitor cookies | - (Personalized) |
| `/api/{api_version}/server/preferences/sync/import` | GET | Apply preference cookies from a sync link. | Visitor cookies | - (Cookie write) |
| `/api/{api_version}/server/preferences/tokens` | GET | List owner tokens. | Owner token | - (Authenticated) |
| `/api/{api_version}/server/preferences/tokens` | POST | Create a linked owner token. | Owner token | - (write method) |
| `/api/{api_version}/server/preferences/tokens/primary` | POST | Issue a primary owner token. | None | - (write method) |
| `/api/{api_version}/server/preferences/tokens/primary/reveal` | POST | Reveal the primary owner token once. | Owner token | - (write method) |
| `/api/{api_version}/server/preferences/tokens/primary/rotate` | POST | Rotate the primary owner token. | Owner token | - (write method) |
| `/api/{api_version}/server/preferences/tokens/primary` | DELETE | Revoke the primary owner token. | Owner token | - (write method) |
| `/api/{api_version}/server/preferences/tokens/{token_id}/reveal` | POST | Reveal a linked owner token once. | Owner token | - (write method) |
| `/api/{api_version}/server/preferences/tokens/{token_id}/rotate` | POST | Rotate a linked owner token. | Owner token | - (write method) |
| `/api/{api_version}/server/preferences/tokens/{token_id}` | PATCH | Update linked token metadata. | Owner token | - (write method) |
| `/api/{api_version}/server/preferences/tokens/{token_id}` | DELETE | Revoke a linked owner token. | Owner token | - (write method) |
| `/api/{api_version}/server/swagger` | GET | Return the OpenAPI specification. | None | - (Document) |
| `/api/{api_version}/server/graphql` | POST | Execute a GraphQL document. | None | - (Transport) |
| `/api/{api_version}/server/graphql` | GET | Execute a query-only GraphQL document. | None | - (Transport) |
| `/api/{api_version}/server/metrics` | GET | Return internal server metrics. | Service token | - (Internal) |
| `/api/{api_version}/server/metrics/{service}` | GET | Return internal service metrics. | Service token | - (Internal) |
| `/api/{api_version}` | GET | Discover the active API version and endpoints. | None | `apiRoot` |
| `/api/autodiscover` | GET | Discover API version and endpoints. | None | `autodiscover` |
| `/api/{api_version}/server/mcp` | POST | Handle the MCP compatibility protocol. | Bearer token | - (Compatibility) |

### UI components

The shared component catalog and primitives follow AI.md PART 16. These rows identify VidVeil's feature-specific blocks, elements, variants, and states used by its server-rendered pages.

| Component | Block and elements | Variants | States |
|-----------|--------------------|----------|--------|
| Search and suggestions | `.search-form`, `.home-search`, `.search-wrapper`, `.search-container`, `.search-header`, `.search-input`, `.search-button`, `.search-btn`, `.search-term`, `.searching`, `.autocomplete-dropdown`, `.autocomplete-icon`, `.autocomplete-item`, `.suggestion-type`, `.suggestion-type--performer`, `.bang-hint`, `.bang-code`, `.bang-indicator`, `.bang-name`, `.related-searches`, `.related-icon`, `.related-label`, `.related-tag`, `.related-tags`, `.source-filter-wrapper`, `.source-filter-toggle`, `.source-filter-dropdown`, `.source-option`, `.source-option-label`, `.source-options` | `--large`, `--compact`, `--inline`, `--performer`, `--special`,  | `.active`, `.selected`, `.show`, `.hidden`, `.collapsed`, `.visible` |
| Search filters | `.filters`, `.filters-content`, `.filters-grid`, `.filters-panel`, `.filter-group`, `.filter-label`, `.filter-select`, `.filter-group--sources`, `.filters-panel--compact`, `.filters-toggle` | `--compact` | `.active`, `.collapsed`, `.show` |
| Video results | `.results`, `.results-grid`, `.results-meta`, `.result-count`, `.result-card`, `.result-info`, `.result-meta`, `.result-source`, `.result-thumbnail`, `.result-title`, `.video-grid`, `.video-card`, `.video-card-fav-btn`, `.video-info`, `.video-title`, `.video-description`, `.video-meta`, `.video-source`, `.views`, `.thumb-container`, `.thumb-static`, `.thumb-preview`, `.duration`, `.quality-badge`, `.download-link`, `.card-menu-container`, `.card-menu-trigger`, `.card-menu`, `.card-menu-item`, `.favorite-toggle-form`, `.favorite-remove-form`, `.favorite-btn` | `--compact`, `--comfortable`, `--small`, `--large`, `--active` | `.favorited`, `.active`, `.loading`, `.no-results`, `.no-more-results`, `.infinite-scroll-sentinel`, `.load-more-indicator`, `.swipe-hint` |
| Favorites and import | `.favorites-import-card`, `.favorites-import-form`, `.favorites-import-file`, `.favorites-token-reveal`, `.favorites-clear-popover`, `.favorites-preview-controls` | none | `.copied`, `.copy-failed` |
| Engine selection and status | `.engine-list`, `.engine-toggle`, `.engine-action`, `.engine-actions`, `.engine-stats`, `.engine-tiers`, `.engine-tiers-info`, `.engine-expand`, `.tier-description`, `.tier-engines`, `.tier-expand`, `.tier-group`, `.tier-header`, `.tier-info`, `.tier-title`, `.tier-toggle`, `.stat`, `.stat-item`, `.stat-label`, `.stat-value`, `.divider` | none | `.active`, `.selected`, `.loading`, `.success`, `.error` |
| Homepage and features | `.home-hero`, `.home-title`, `.home-description`, `.tagline`, `.feature-grid`, `.feature-item`, `.feature-icon`, `.feature-name`, `.section-description`, `.api-endpoints`, `.api-endpoint`, `.mcp-endpoint`, `.info-grid`, `.info-row`, `.info-code`, `.list-plain`, `.list-plain-item` | none | none |
| Recent searches | `.search-history`, `.history-header`, `.history-clear`, `.history-items`, `.history-item`, `.history-label`, `.history-link`, `.history-time`, `.history-remove` | none | `.active`, `.show`, `.hidden`, `.is-visible` |
| Forms and contact review | `.form-input`, `.form-select`, `.form-label`, `.field-error`, `.field-hint`, `.field-success`, `.inline-form`, `.inline-links`, `.contact-honeypot`, `.contact-review`, `.contact-review-email`, `.contact-review-form`, `.invite-container`, `.invite-box`, `.invite-title`, `.password-strength`, `.password-strength-bar`, `.preferences-form`, `.preferences-reset-popover`, `.preference-export-value`, `.select`, `.slider`, `.textarea` | `--buttons` | `.active`, `.error`, `.success`, `.selected`, `.show`, `.hidden` |
| Error, health, and maintenance pages | `.error-page`, `.error-title`, `.error-message`, `.error-code`, `.error-actions`, `.warning-banner`, `.warning-icon`, `.health-meta`, `.health-status`, `.health-footer`, `.checks-grid`, `.check-item`, `.check-name`, `.check-status`, `.status-card`, `.status-bar`, `.status-icon`, `.status-degraded`, `.status-disabled`, `.status-healthy`, `.status-unhealthy`, `.maintenance-page`, `.maintenance-title`, `.maintenance-message`, `.offline-banner`, `.update-banner` | `.badge-ok`, `.badge-info`, `.badge-warning`, `.badge-neutral` | `.error`, `.success`, `.loading`, `.initial-loading`, `.initial-loading-message` |
| Age gate and setup | `.age-gate`, `.age-gate-box`, `.age-gate-description`, `.age-buttons`, `.setup-container`, `.setup-header`, `.setup-card`, `.centered-page-body` | none | `.active`, `.selected`, `.show`, `.hidden` |
| Notifications and profile | `.notification`, `.notification-list`, `.notification-dropdown`, `.notification-item`, `.notification-content`, `.notification-dot`, `.notification-icon`, `.notification-message`, `.notification-time`, `.notification-title`, `.bell-button`, `.bell-icon`, `.mark-all-read`, `.profile-button`, `.profile-dropdown`, `.owner-token-value`, `.api-token`, `.username`, `.org`, `.logout`, `.admin-footer` | `-info`, `-success`, `-warning`, `-error` | `.unread`, `.active`, `.show`, `.hidden` |
| Dialog and code display | `.modal-backdrop`, `.modal-content`, `.modal-dialog`, `.modal-header`, `.modal-title`, `.modal-body`, `.modal-actions`, `.modal-close`, `.modal-fallback-backdrop`, `.modal-fallback-close`, `.modal-native-close`, `.code-header`, `.code-content`, `.code-input`, `.code-lang`, `.code-block-multi`, `.copy-helper-input`, `.copy-failed`, `.long-string` | none | `.modal-open`, `.copied`, `.copy-failed` |
| Layout, footer, and page states | `.site-brand-logo`, `.site-footer-branding`, `.site-footer-build`, `.site-footer-link`, `.site-footer-nav`, `.site-footer-separator`, `.site-footer-version`, `.footer`, `.content`, `.card`, `.card-body`, `.card-footer`, `.card-header`, `.card-link`, `.card-menu`, `.card-menu-item`, `.card-subtitle`, `.card-title`, `.pagination`, `.pagination-container`, `.pagination-link`, `.header-action`, `.header-link`, `.nav-collapsed`, `.nav-panel-close`, `.nav-panel-link`, `.css`, `.tmpl`, `.md`, `.w3`, `.NextTheme` | none | `.active`, `.collapsed`, `.hidden`, `.loading`, `.selected`, `.show`, `.success`, `.error`, `.unread`, `.visible`, `.copied`, `.copy-failed` |
| Remaining feature styles | `.alert-error`, `.alert-info`, `.alert-success`, `.alert-warning`, `.badge-danger`, `.badge-primary`, `.badge-success`, `.btn-file`, `.btn-full`, `.btn-loading`, `.btn-no`, `.btn-spinner`, `.btn-yes`, `.data-table-row`, `.dropdown-arrow`, `.dropdown-divider`, `.dropdown-footer`, `.dropdown-header`, `.icon-auto`, `.icon-dark`, `.icon-light`, `.install-card`, `.notification-error`, `.notification-info`, `.notification-success`, `.notification-slide-out`, `.spinner--lg`, `.status-degraded`, `.status-disabled`, `.status-healthy`, `.status-unhealthy`, `.theme-toggle`, `.source-option--special`, `.search-btn--compact`, `.search-form--compact`, `.search-form--inline`, `.search-form--large`, `.search-input--compact`, `.search-wrapper--compact`, `.grid-comfortable`, `.grid-compact`, `.thumbs-large`, `.thumbs-small`, `.autocomplete-icon--performer`, `.form-group--buttons`, `.legal`, `.maintenance`, `.search-history`, `.search-page`, `.sr-only`, `.table`, `.toast-error`, `.toast-info`, `.toast-success`, `.toast-warning`, `.video-card-fav-btn--active`, `.footer` | none | `.active`, `.selected`, `.collapsed`, `.copied`, `.favorited`, `.loading`, `.show`, `.hidden`, `.unread`, `.visible`, `.success`, `.error` |

### JavaScript features

Only these project-specific enhancements extend AI.md PART 16's closed list. Each has a named section in `src/server/static/js/app.js`; server-rendered pages and native forms remain usable without JavaScript.

| Feature | User action | Why HTML and CSS cannot do it | app.js section code lines |
|---------|-------------|-------------------------------|--------------------------|
| Search autocomplete | Types a search term, performer, or bang shortcut and selects a live suggestion. | The page must request current matches from the autocomplete API and update the suggestion list while the visitor types. | 152 |
| Private recent searches | Opens, revisits, removes, or clears recent searches on the homepage. | The list is deliberately private to this browser and stored locally; HTML and CSS cannot persist and render browser-local entries. | 122 |
| Search result streaming and infinite loading | Watches results arrive from sources and continues to the next server page while scrolling. | HTML and CSS cannot consume the server's SSE stream or request and append later pages without a navigation. | 503 |
| Video previews | Hovers over a result or swipes its thumbnail to play or stop the preview. | HTML and CSS cannot start and stop media in response to these gestures or handle media playback failure. | 78 |
