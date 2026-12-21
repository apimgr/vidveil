# Integrations

VidVeil is intentionally narrow: it is a privacy-respecting meta search
engine that aggregates results from upstream video sites. It does not act
as an identity provider, does not manage user accounts, and does not keep
per-visitor search history on the server. The visitor's search-history list
is stored in the browser; privacy-filtered queries may appear in public feeds.

This page describes the small set of external dependencies VidVeil does
talk to, plus the integration surfaces it exposes for clients.

When the server detects a critical database or data-directory write failure,
its API remains available for reads while writes return `503 MAINTENANCE`.
Health endpoints report public-safe recovery state and the configured retry
interval. A positive `maintenance.self_healing.max_attempts` limit can
stop retries with an exhausted state; correct the cause and restart the service
to resume recovery.

## What VidVeil Does **Not** Integrate With

These integrations exist in the `AI.md` template but are **not adopted**
by VidVeil:

- **OIDC / LDAP / external identity providers.** VidVeil has no end-user
  accounts, and operators do not log in to a web interface. Operators
  administer the server through local configuration, CLI commands, and
  explicitly protected API operations.
- **OAuth providers (GitHub, Google, …).** Same reason as above.
- **Email user-onboarding flows.** No registration, no verification email
  loop. The email subsystem exists only for admin notifications.
- **Payment processors / billing systems.** VidVeil is fully free; there
  are no premium tiers, license keys, or paid features.
- **Custom user / org domains.** These are outside VidVeil's product scope.
- **Federation and native app links.** VidVeil does not enable WebFinger,
  OpenID provider metadata, Android App Links, or Apple Universal Links.
- **Inbound webhooks.** VidVeil does not expose webhook receiver routes.

These are excluded by VidVeil's project definition in `IDEA.md`; they are
not features left pending implementation from the current `AI.md`.

## External Services VidVeil Calls

| Direction | Target                                        | Purpose                                                                 | Failure mode                              |
|-----------|-----------------------------------------------|-------------------------------------------------------------------------|-------------------------------------------|
| Outbound  | The 27 registered upstream video search sites  | Fan-out search at request time. Results stream back via SSE.            | Per-engine timeout; partial results returned. |
| Outbound  | Let's Encrypt ACME (`acme-v02.api.letsencrypt.org`) | TLS certificate issuance and renewal when ACME is enabled.              | Falls back to existing cert; alerts admin. |
| Outbound  | ip-location-db GeoIP releases, blocklists, and CVE feeds | GeoIP is always active; all datasets refresh through the internal scheduler. | Each database keeps its last good copy and retries independently. |
| Outbound  | GitHub Releases for `apimgr/vidveil`            | Scheduled and manual server self-update checks and downloads. The CLI reads release metadata from its configured server. | Existing server version remains installed; failed checks/downloads report an error. |
| Outbound  | SMTP server (configurable)                    | Operator alerts, security-report notifications, and researcher acknowledgements. | Server startup reports unavailable SMTP; failed server deliveries are logged. CLI status notices skip when no transport is available and return send failures to the caller. Messages are not queued. The server keeps running, and accepted security reports remain stored if e-mail delivery fails. |
| Outbound  | Operator-configured notification webhooks     | Copies of server notifications and contact/report events over Telegram, Discord, Slack, Mattermost, Pushover, Gotify, or a generic HTTPS endpoint. | Failed deliveries are retried or logged according to the response; clearnet webhooks are skipped for Tor and I2P submissions. |
| Inbound   | Tor hidden service (when `tor` is present)    | Same routes as the public surface.                                      | Hidden service disabled; clearnet unaffected. |
| Inbound   | I2P eepsite (when enabled)                    | Same routes as the public surface through the I2P HTTP proxy.            | Eepsite disabled; clearnet unaffected.       |

Analytics are disabled unless configured by the operator, and analytics
scripts are served only after visitor consent. VidVeil does not contact a
vendor license server. Outbound requests are limited to searches initiated by
visitors, configured ACME issuance/renewal, scheduled data and server-release
checks, server updates requested by an operator, configured SMTP notifications,
and analytics requests enabled by the operator and visitor consent.

### Notification webhooks

Outbound notification webhooks are optional. Configure transport URLs under
`contact.admin`, `contact.security`, `contact.abuse`, or `contact.general` in
`server.yml` or a drop-in; configure their signing secrets in `secrets.yml`.
Role-specific destinations fall back through the documented contact routing
rules. Generic transports require HTTPS. The server signs deliveries with
`X-Webhook-Signature`, includes a fresh per-attempt timestamp and a stable UUID
v7 idempotency ID, and retries network failures, HTTP 408, 429, and 5xx
responses after 1 minute, 5 minutes, 15 minutes, 1 hour, 6 hours, and 24 hours
before dropping the delivery. A longer `Retry-After` value delays the next
attempt. Redirects and other 3xx/4xx responses are permanent failures; they are
logged immediately as `notify.webhook_failed`, at most once per role and
transport per minute. Webhooks receive summaries only; a security report body
is never sent to a webhook. See the [configuration reference](configuration.md)
for the setting names and [security guide](security.md) for the reporting flow.

Generic webhook payloads use an immutable RFC 3339 UTC event timestamp with
whole-second precision. The `X-Webhook-Timestamp` header is Unix seconds for
the individual attempt, while `X-Webhook-ID` stays constant across retries.
Pushover receives form-encoded `user`, `token`, `title`, `message`, and
`priority` values; its priority is `0` for informational or warning events and
`1` for critical events. Gotify priority is `2`, `5`, or `8` for those severity
levels respectively. Outbound webhook User-Agent values contain only
`{project_name}/{version}` and never disclose the application URL.
When a remote database recovers, its operator e-mail reports the outage duration,
the number of replayed local writes, and conflicts where the remote value was kept.

## Integration Surfaces VidVeil Exposes

These are the well-defined entry points clients can integrate against.

### REST API

- Versioned under `/api/v1/...`. See [`api/rest.md`](api/rest.md).
- API routes return JSON by default; explicit `Accept: text/plain` or a
  supported `.txt` route returns text. Non-interactive HTTP tools receive text
  when they omit an explicit format request. Frontend routes render HTML for
  browsers and formatted text for non-interactive clients; `Accept:
  application/json` returns the paired page data where that route supports it.
- Standard error envelope: `{ ok, error, message, details }`.

### GraphQL

- POST `/api/v1/server/graphql` (also `/api/graphql` alias); both routes accept
  query-only GET requests with `query`, `variables`, and `operationName` parameters.
- GraphQL exposes public read data only and requires no authentication.
  Owner, operator, token-gated, and cookie-bound preference reads remain
  REST-only.
- The read-only `POST /api/v1/search/batch` operation is exposed as the
  `searchBatch` query. `openAPI` returns the served, runtime-filtered OpenAPI
  document. Security overview, policy, and acknowledgments reads mirror their
  unauthenticated versioned REST endpoints.
- Query results that mirror structured REST endpoints expose the exact REST
  JSON response body in `JSONResult.json`. Binary media streams and
  machine-only routes are excluded.
- GraphiQL UI at `/server/docs/graphql`.
- See [`api/graphql.md`](api/graphql.md).

### OpenAPI / Swagger

- Spec served at `/api/v1/server/swagger`.
- Swagger UI at `/server/docs/swagger`.

The interactive documentation tools are served from pinned local files under
`src/server/static/vendor/`; their small startup scripts are the documented
`src/server/static/js/docs-{tool}.js` exception to the shared application
bundle. Swagger UI is version 5.36.0. GraphiQL is version 2.4.7 and uses
React and ReactDOM 18.3.1. License texts are shipped beside the assets:
Swagger UI's `LICENSE` and `NOTICE`, plus GraphiQL's `GRAPHIQL-LICENSE`,
React's `LICENSE`, and ReactDOM's `REACT-DOM-LICENSE`. These assets are served
locally and do not require the visitor's browser to contact a third-party CDN.

### MCP and AI-agent discovery

- MCP Streamable HTTP is exposed at `/api/{api_version}/server/mcp`, `/api/mcp`,
  and `/mcp`. Every request requires a valid API Bearer token, including calls
  to public API tools. Use a separately linked owner token for each MCP client.
  Use the operator token only when that client needs operator-only tools; never
  give an MCP client the primary owner token. A `read`-scoped linked token
  lists only read tools and cannot call mutating tools; use `read-write` when
  the client must change owner resources. MCP is always enabled.
- `/server/help/mcp` explains how to connect and lists public API operations;
  `/api/{api_version}/server/help/mcp` returns its JSON metadata.
- An unknown MCP method returns HTTP `404` and JSON-RPC error code `-32601`;
  call a method listed by the server.
- The generated endpoint guide is available at `/.well-known/llms.txt` and
  `/llms.txt`. See [configuration](configuration.md) for settings.

### CLI Client (`vidveil-cli`)

- Talks to the configured server over the REST API.
- See [`cli.md`](cli.md) for command reference and config layout.

### Health / Status

- `GET /server/healthz` — content-negotiated public status.
- `GET /api/v1/server/healthz` — JSON by default; use `.txt` or
  `Accept: text/plain` for text.
  Enabled dataset checks appear after core and overlay checks, with public-safe
  status values only.
- `GET /metrics` — Prometheus exposition when the root alias is enabled.
  Metrics are internal-only and require a per-service bearer token by default.
  Operators can disable authentication only for a firewalled deployment with
  `metrics.allow_unauthenticated: true`.

### Well-Known

- `GET /.well-known/security.txt` — security contact metadata.
- `GET /.well-known/pgp-key.asc` — the configured public security-reporting key,
  when one is available.
- `GET /.well-known/llms.txt` (also `/llms.txt`) — configurable agent
  discovery, generated from the current API description.
- `GET /humans.txt` — project and attribution information.

Other `/.well-known/*` paths return 404 unless explicitly defined. The server
also publishes `/robots.txt`, `/sitemap.xml`, `/feed.xml`, `/rss.xml`,
`/manifest.json`, and `/sw.js`;
the sitemap omits visitor-specific pages.

## Tor Hidden Service

When the `tor` binary is present at startup, VidVeil enables a hidden
service automatically. Operators can inspect its status and address through
the server's documented status interfaces. When the I2P service is enabled,
its published `.b32.i2p` address is available over an I2P HTTP proxy. The
footer links to the matching access guide, and `/server/help` shows the address
and connection steps only while the service is running and the address is
published. Clearnet routing is unaffected. See
[`admin-guide/security.md`](admin-guide/security.md) for operator detail.
