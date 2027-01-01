# REST API

Route prefix: `/api/v1`

Examples use relative routes. Replace `https://YOUR_SERVER` in runnable
requests with the deployment URL provided by the server operator.

Public endpoints are available without authentication unless noted otherwise.

## Response Format

JSON responses use the unified envelope:

```json
{
  "ok": true,
  "data": {}
}
```

Errors use:

```json
{
  "ok": false,
  "error": "CODE",
  "message": "Human-readable message"
}
```

Unauthenticated `GET` and `HEAD` requests to the global information reads
`/api/v1/version`, `/api/v1/bangs`, `/api/v1/bangs/autocomplete`,
`/api/v1/engines`, `/api/v1/engines/{name}`, and `/api/v1/stats` may be
shared-cacheable for 30 seconds. Engine detail responses are cacheable only
when the requested engine exists. Responses vary by `Accept` and `User-Agent`,
which determine the negotiated representation. Requests carrying an
authorization header, an owner or session cookie, and responses that set a
cookie, return a non-200 status, or use another content type are
`private, no-store`. Health, engine health, search, homepage, preferences, and
other request-specific responses are also `private, no-store`.

## Authentication

Public search and information endpoints do not require authentication.
Operator-protected endpoints accept the server-wide `server.operator_token` as a Bearer
token. Owner-token management is available at
`/api/{api_version}/server/preferences/tokens` and accepts only a primary owner
token as Bearer authorization. The preferences API stores browser preferences
in cookies; it does not change server configuration. See
[authentication](authentication.md) for token scope.

## Homepage Content

```http
GET /api/v1/homepage
```

The response uses the standard success envelope. `data` contains the homepage
catalog fields: `title`, `description`, `badge`, `lead_component`, `actions`,
`stats`, and `sections`. Human-readable fields use the request's active locale
and the stable `homepage.*` translation keys. VidVeil's default title is
`Video Search`; the description is the localized search lead, and the
`recent-searches` component is rendered directly without a section card. Each
catalog section or item has a stable slug ID, and links are validated as
same-origin paths or HTTPS URLs.

```json
{
  "ok": true,
  "data": {
    "title": "Video Search",
    "description": "Search videos across sources with a privacy-first experience.",
    "badge": null,
    "lead_component": "Search and suggestions",
    "actions": [],
    "stats": [],
    "sections": [
      { "id": "recent-searches", "title": "", "description": "", "component": "Recent searches" }
    ]
  }
}
```

The `/` HTML page and its no-JavaScript rendering use the same validated
homepage data.

## Search

### JSON Search

```http
GET /api/v1/search?q={query}&page={page}&limit={limit}
```

```bash
curl -q -LSsf "https://YOUR_SERVER/api/v1/search?q=!ph+amateur&page=1&limit=50"
```

`page` starts at 1. `limit` is an optional integer from 1 through 250 and
overrides the visitor's results-per-page preference for this API response.
When omitted, the server uses the saved preference or configured default.

Browser clients may request `display=human` to add localized presentation
values under `data.display` (`search_time`, `result_count`,
`result_count_text`, and `result_count_formats`). The raw `search_time_ms`,
result, and pagination fields retain their machine-readable values. Ordinary
API clients can omit this option.

Optional search parameters:

| Parameter | Meaning |
|---|---|
| `engines` | Comma-separated or repeated engine names; overrides the browser's saved engine selection. |
| `show_ai` | `0` or `1` to exclude or include AI-generated results; otherwise the saved preference applies. |
| `preview_first` | `0` or `1` to disable or enable preview-first ordering; otherwise the saved preference applies. |
| `sort` | `duration-desc`, `duration-asc`, `views`, `quality`, or empty for relevance. |
| `quality` | Quality preset: `4k`, `1080`, or `720`. |
| `min_quality` | Minimum video height in pixels; a positive integer, defaulting to the saved preference (360). |
| `duration` | `short` (under 10 minutes), `medium` (10 minutes to under 30 minutes), or `long` (30 minutes or more). |
| `min_duration` | Minimum duration in seconds; a positive integer, defaulting to the saved preference (600). |
| `session` | Opaque search-session identifier used to keep paginated requests in the same session. |
| `nocache` | Set to `1` to bypass the result cache. |
| `display_offset` | Prior result count used for localized browser SSE presentation; direct clients can omit it. |

Invalid sort, quality, duration, and numeric filter values are ignored and normal defaults or saved preferences apply. Unknown names in `engines` return HTTP 400.

### SSE Search

The same endpoint switches to Server-Sent Events when `Accept: text/event-stream` is sent:

```bash
curl -q -LSsfN -H "Accept: text/event-stream" \
  "https://YOUR_SERVER/api/v1/search?q=test"
```

`display_offset` is used by the browser when appending an SSE page so the
localized `display_count` continues from the already-rendered result count.
Direct SSE clients can omit it; it affects presentation only.

### Plain Text Search

Plain text is available with `Accept: text/plain`:

```bash
curl -q -LSsf -H "Accept: text/plain" \
  "https://YOUR_SERVER/api/v1/search?q=test"
```

### Batch Search

```http
POST /api/v1/search/batch
```

### Supporting search endpoints

```http
GET /api/v1/bangs
GET /api/v1/bangs/autocomplete?q={partial}
GET /api/v1/engines
GET /api/v1/engines/health
GET /api/v1/engines/{name}
GET /api/v1/stats
GET /api/v1/proxy/thumbnails?url={url}
GET /api/v1/proxy/videos?url={url}
```

The proxy endpoints validate upstream destinations and return proxied media.
Use the thumbnail endpoint for result images; video proxy availability depends
on the source engine and its supported preview data.

## Bangs

```http
GET /api/v1/bangs
GET /api/v1/bangs/autocomplete?q={partial}
```

## Engines

```http
GET /api/v1/engines
GET /api/v1/engines/health
GET /api/v1/engines/{name}
GET /api/v1/stats
GET /api/v1/version
```

`GET /api/v1/engines/health` includes `check_status`, the cached `ok`,
`degraded`, or `error` value from the shared health registry for each enabled
engine. The same field appears in `/api/v1/engines` and
`/api/v1/engines/{name}`. Disabled engines have no registry check and omit
`check_status`.
The health endpoint itself includes `checks.engine_{id}`, the aggregate
`checks.engines`, and the `engines_total` and `engines_healthy` counters.

## Health

```http
GET /api/v1/server/healthz
GET /api/v1/server/healthz.txt
GET /server/healthz
```

`/server/healthz` is the canonical frontend health route. The versioned API
returns JSON by default and supports text through `.txt` or
`Accept: text/plain`. `/healthz` is an optional root alias controlled by
`healthz.root_alias`; it has no suffix form and negotiates like
`/server/healthz`.
Browser requests receive the server-rendered status page; frontend text
negotiation uses human-readable values, while JSON and API text responses keep
machine values. `checks` contains the core components, enabled Tor/I2P checks,
and cached checks for datasets such as GeoIP, blocklists, and the CVE
feed. Dataset check values are only `ok`, `degraded`, or `error`; their keys
follow registration order and never expose paths or error details. Dataset
failures degrade the service unless a check is explicitly registered as
critical.
For a remote database, `features.database.fallback` is present and reports
whether the local SQLite mirror is serving; `checks.database` is `degraded`
while the mirror is active. `features.cache.fallback` separately reports
fallback from the configured external counter cache to in-process counters.
Neither field is emitted as an operator diagnostic or connection detail.

While a complete mirror is serving a remote outage, database writes are
journaled locally and replayed in sequence when connectivity returns. Remote
values are kept when replay detects a conflict. During the recovery full sync,
writes return `503 MAINTENANCE`, `Retry-After: 5`, and
`details.reason: "database_sync"`. Recovery is complete only after the full
sync succeeds; the server then resumes remote writes.

If a critical database or data-directory write failure occurs, the server
enters read-only maintenance mode. Read requests and the health endpoints stay
available; write requests return the standard `503 MAINTENANCE` response with
`Retry-After` set from `maintenance.self_healing.retry_interval` and
`X-Maintenance-*` headers. Health JSON reports the safe failure category and
self-healing attempt schedule. The server retries on the configured interval
and clears maintenance mode when database and file-write checks recover unless
a positive `maintenance.self_healing.max_attempts` limit is reached. An
exhausted state requires correcting the cause and restarting the service. The
health response includes privacy-safe recovery state and fix guidance. There
is no separate `/api/{api_version}/status` endpoint.

## Guest preferences

Guest preferences are cookie based and need no API token. The API can read and
partially update preferences, or export/import them for another device:

```http
GET  /api/v1/server/preferences
POST /api/v1/server/preferences
GET  /api/v1/server/preferences/sync
GET  /api/v1/server/preferences/sync/import?theme=dark&lang=en
```

The browser `POST /server/preferences` route is form only. With a valid CSRF
token, it always redirects with `303`; JSON writes belong to the API mirror at
`POST /api/v1/server/preferences`, which accepts JSON or form fields and
returns the resulting state with `applied` and `ignored` parameter names.
Preference cookies are written only when this device has accepted the
Preferences cookie category. Without that consent, the browser still redirects
with `303` and a `consent_required=1` query marker; the API reports
`consent_required: true` and applies no preference cookies. Accept consent on
the device, then submit the preference action again.

An honored `Sec-GPC: 1` signal, or `DNT: 1` when `web.headers.honor_dnt` is
enabled, overrides stored consent for the request: preference writes and
imports are ignored, and analytics tracking is suppressed. The privacy page
shows that the signal was received.

`GET /server/preferences/sync` returns the effective `theme`, `lang`, and
`prefs` plus a shareable `url` and base64url `code`. The import endpoint accepts
the URL's preference parameters or a `code` parameter and returns the
resulting preference state with `applied` and `ignored` parameter names.
Portable values are `theme`, `lang`, and valid `vidveil_pref_*` cookies.
Consent, CCPA choices, build stamps, sessions, and other credentials are never
exported or imported.

The browser sync page is `/server/preferences/sync`. Its `GET` response is
content-negotiated (HTML, plain text, or JSON), and its `POST` form applies a
short code and redirects back to the sync page by default. Shared import links
use `/server/preferences/sync/import`; both browser routes set cookies without
creating server-side preference records.

## MCP

MCP is enabled by default and uses the same API handlers and Bearer
authentication as REST. Every MCP request requires a valid token, including
calls to public API tools. For owner-scoped tools, use a linked owner token
created for that MCP client; never use the primary owner token or the operator
token (`server.operator_token`). The canonical route and both direct aliases accept Streamable HTTP
JSON-RPC POST requests; GET and DELETE return 405.

```http
POST /api/v1/server/mcp
POST /api/mcp
POST /mcp
Authorization: Bearer {linked-owner-token}
Content-Type: application/json
Accept: application/json, text/event-stream
```

MCP is always enabled. It ignores cookies and validates any supplied `Origin`
against the request origin or an explicitly configured CORS origin.

Connection instructions are available at `GET /server/help/mcp`; the JSON
equivalent is `GET /api/{api_version}/server/help/mcp`. The VidVeil-specific examples are configured by
`page.help.mcp`.

An unknown MCP method returns HTTP `404` with JSON-RPC error code `-32601`.
Call a method listed by the server's MCP endpoint.

## Owner token management

The browser token page is `/server/preferences/tokens`. It supports restoring
an existing primary token when opened in a new browser; management actions are
available only when the primary owner cookie is valid. API management routes
require the primary token in `Authorization: Bearer …`; linked tokens cannot
manage tokens. The first anonymous favorite created through the API returns a
new primary token once in `data.owner_token`. Save it securely and use the
token page to create client-specific linked tokens. Create them with `scope`
`read` or `read-write` (default `read-write`) and either a relative expiry
(`never`, `7d`, `30d`, `90d`, or `1y`) or `expires_on` in `YYYY-MM-DD` format.
The date is interpreted in UTC, remains valid through that day, and expires at
midnight UTC on the next day. A `read` token can read the owner's resources but
cannot mutate them; rejected writes return `403` with an
`insufficient_scope` Bearer challenge. Token scope cannot be changed after
creation; revoke and replace the token to change it.

The API mirrors these actions. Issuing a new primary token needs no credential;
all other management operations require the primary owner token. API routes
ignore owner cookies.

| Method | Route | Action |
|---|---|---|
| `GET` | `/api/v1/server/preferences/tokens` | List masked tokens. |
| `POST` | `/api/v1/server/preferences/tokens/primary` | Issue a primary token for a new owner; returns the token once. |
| `POST` | `/api/v1/server/preferences/tokens` | Create a linked token. |
| `POST` | `/api/v1/server/preferences/tokens/primary/reveal` | Reveal the primary token once. |
| `POST` | `/api/v1/server/preferences/tokens/primary/rotate` | Rotate the primary token in place. |
| `DELETE` | `/api/v1/server/preferences/tokens/primary` | Revoke the primary token and delete its owner, linked tokens, and resources. |
| `POST` | `/api/v1/server/preferences/tokens/{token_id}/reveal` | Reveal a linked token once. |
| `POST` | `/api/v1/server/preferences/tokens/{token_id}/rotate` | Rotate a linked token in place. |
| `PATCH` | `/api/v1/server/preferences/tokens/{token_id}` | Rename a linked token or change its expiry. |
| `DELETE` | `/api/v1/server/preferences/tokens/{token_id}` | Revoke a linked token. |

## Favorites

Favorites are private to an anonymous owner. API requests use a Bearer owner
token; the browser owner cookie is not accepted by API routes.

```http
GET    /api/v1/favorites
POST   /api/v1/favorites
DELETE /api/v1/favorites/{id}
DELETE /api/v1/favorites
POST   /api/v1/favorites/import
```

Favorites import accepts the exported JSON array/object format. It also accepts
`text/plain` URL lists or `text/html` documents containing anchor links. URL
imports fetch title, description, and thumbnail metadata from registered,
available video sources; unsupported domains and unavailable pages are skipped.
The response reports `imported` and, for URL imports, `skipped` counts.

`POST` returns `201 Created` with the saved favorite in `data.favorite`. The
first favorite created without an existing owner token also returns the new
primary token once in `data.owner_token`; store it securely. Use a linked token
for automation; only the primary token can manage linked tokens.

```json
{
  "ok": true,
  "data": {
    "favorite": {
      "id": 17,
      "url": "https://example.test/video",
      "title": "Example video",
      "created_at": "<RFC3339 UTC>"
    },
    "owner_token": "<new primary owner token>"
  }
}
```

## Server information and operator endpoints

```http
GET  /api/v1/server/about
GET  /api/v1/server/privacy
GET  /api/v1/server/dpo
GET  /api/v1/server/help
GET  /api/v1/server/help/mcp
GET  /api/v1/server/terms
GET  /api/v1/server/security
GET  /api/v1/server/security/policy
GET  /api/v1/server/security/thanks
GET  /api/v1/server/contact
POST /api/v1/server/contact
GET  /api/v1/server/auth/check
POST /api/v1/server/reports/{name}
GET  /api/v1/server/metrics/{service}
GET  /api/v1/server/metrics
GET  /api/v1/version
GET  /api/autodiscover
GET  /api/v1/cli/binaries/{filename}
```

`GET /api/{api_version}/server/help` returns `{title, content, format, pages}`.
`content` is the configured localized Markdown source, `format` is always
`markdown`, and each registry-ordered page link contains only `title` and
`path`. The corresponding server-rendered guide uses the same localized
content.

`GET /api/v1/server/about` returns `{title, content, format}` inside the
standard success envelope by default and requires no authentication. `content`
is the localized source configured for the About page after placeholder
substitution; when no operator content is configured, it is Markdown derived
from IDEA.md. The `format` is `markdown`, `html`, or `text` and defaults to
`markdown`. `Accept: text/plain` or the `.txt` suffix returns the source content
as plain text. `/server/about` returns the same JSON document when requested
with `Accept: application/json`.

`GET /api/v1/server/terms` returns `{title, content, format}` in the same
envelope. It uses localized `branding.content.terms` source after placeholder
substitution when configured, or the built-in localized terms as Markdown.
`Accept: text/plain` and `.txt` return the source text.

The report intake route accepts `application/reports+json`; `csp` also accepts
legacy `application/csp-report`, and `error` accepts `application/json`. They
are represented by the canonical path `POST /api/v1/server/reports/{name}`;
the accepted `name` values are `csp`, `nel`, `default`, `deprecation`,
`intervention`, `crash`, and `error`. For a recognized name and supported
media type, valid or malformed reports return an empty `204 No Content`;
report content is never echoed. Unsupported media types return `415`, and
rate-limited requests return an empty `429` with `Retry-After`. The authenticated
`/api/v1/server/metrics/{service}` (also available as `/server/metrics/{service}`)
returns the selected service output. The `loki` route returns the configured
Loki sink's delivery status without log content, target URLs, tenant IDs,
credentials, or raw errors.

The DPO endpoint always returns `200` with `name`, `email`, and `privacy_url`
inside the standard success envelope. The handler uses the request origin,
then the runtime FQDN resolution order, including machine-hostname fallbacks,
to build an absolute URL ending in `/server/privacy`. `privacy_url` is `null`
only when neither source resolves; the handler never invents a hostname. An empty
DPO email falls back to `contact.general.email`; if neither is configured,
`email` is an empty string. The HTML page is available at `/server/dpo` and
links to the privacy page and `/server/security` for contact options.

The three public security JSON endpoints mirror the overview, disclosure policy,
and researcher acknowledgments. The token-bearing
`/server/security/report/{tracking_id}` page has no API mirror.

`GET /api/v1/server/contact` describes the public form, including the fields,
`form_token`, CAPTCHA challenge, and public security/abuse contacts; it never
returns recipient addresses. With a valid `security_id` query parameter it
describes the coordinated-disclosure fields instead. Submit the form in two
`POST` calls. The first sends the `type`, `form_token`, all fields required for
that type, and exactly one CAPTCHA proof. It returns a review and a
`review_token` but does not deliver the report. The second repeats the report
fields, adds `review_token` and `confirmed: true`, and omits both the CAPTCHA
proof and honeypot `website` field. The signed review token proves the CAPTCHA
passed on the first submission. With `simple`
(default), send `captcha_id` and `captcha_answer`; with `recaptcha` or
`hcaptcha`, send `captcha_response` containing the provider response. The
CAPTCHA is required for browser and API submissions. Browser forms include a
single-use built-in challenge in their `<noscript>` fallback. Tor and I2P
always use the built-in challenge. `GET /api/v1/server/auth/check` requires a Bearer token and
returns its kind (`operator` or `owner`) without changing token usage metadata
or echoing the token; without a token, skip the check. Backup restore is CLI-only and
requires the operator token or root access. CLI
binary downloads are public unless `cli.binary_download.require_auth` is enabled. Browser security-report
ingestion routes return `204` after recording a sanitized summary; they do not
return submitted report bodies.

The search-result feed routes are `GET /api/v1/search.rss` and
`GET /api/v1/search.atom`.
Both require a non-empty `q` query parameter and accept an optional positive
`page`; they return the current search results as RSS 2.0 or Atom 1.0.

The public syndication endpoints are `GET` and `HEAD /feed.xml` (Atom 1.0) and
`GET` and `HEAD /rss.xml` (RSS 2.0). Both expose the same bounded set of recent
searches after privacy filtering. They include query text and timestamps only;
queries matching the configured sensitive-data filters are omitted. The
responses use absolute links for the requested domain, XML escaping, `ETag`,
`Last-Modified`, and `Cache-Control: public, max-age=300`.
The Atom feed's required top-level `updated` timestamp is the response
generation time; each entry's `published` timestamp is the search creation time.
An empty RSS feed omits `lastBuildDate`.

## Metrics

When metrics are enabled, the server exposes `/server/metrics/{service}` and
`/api/v1/server/metrics/{service}` for `prometheus`, `grafana`, and `loki`, along with
the base `/server/metrics` Prometheus endpoint. `/metrics[/{service}]` and
`/api/metrics[/{service}]` are aliases; the root alias is controlled by
`metrics.root.enabled`. Each service requires its own bearer token by
default. The `loki` endpoint returns only outbound sink delivery status; it
does not expose logs, target URLs, tenant IDs, credentials, or raw errors. Only enable
`metrics.allow_unauthenticated: true` on a firewalled deployment.

## Agent discovery

The generated discovery document is served at both locations:

```http
GET /.well-known/llms.txt
GET /llms.txt
```

The discovery file is always served and has no enable switch. Configure its
generated endpoint and schema details with `web.llms.include_endpoints` and
`web.llms.include_schemas`; append validated `{title, content}` sections with
`web.llms.custom_sections`. Its endpoint list comes from route definitions and
does not advertise metrics or operator-only operations.

## API Documentation

- OpenAPI UI: `/server/docs/swagger`
- OpenAPI JSON: `/api/v1/server/swagger` (alias: `/api/swagger`)
- GraphQL endpoint: `/api/v1/server/graphql` (alias: `/api/graphql`)
- GraphiQL explorer: `/server/docs/graphql`
