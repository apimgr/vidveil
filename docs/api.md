# API Reference

VidVeil exposes a versioned REST API plus a GraphQL endpoint. API routes return
JSON by default. Routes that support plain text document `Accept:
text/plain`; only the listed endpoints expose a `.txt` path. Search also
supports Server-Sent Events when requested with `Accept: text/event-stream`.
Errors use the standard error envelope.

Examples use relative routes. For a runnable request, replace `https://YOUR_SERVER`
with the deployment URL provided by the server operator.

## Detailed Pages

- [REST API](api/rest.md) — endpoints, request/response formats, status codes
- [GraphQL](api/graphql.md) — schema and query examples
- [Authentication](api/authentication.md) — public access, owner tokens, and operator authorization

## Canonical routes

Canonical API routes use `/api/v1/`. The main public search and discovery
routes are:

| Route | Methods | Purpose |
|---|---|---|
| `/api/v1` and `/api/autodiscover` | GET | Discover the API version and server endpoints. |
| `/api/v1/homepage` | GET | Canonical homepage content shared with the `/` HTML page. |
| `/api/v1/search` | GET | Search enabled engines; supports JSON, text, and SSE responses. |
| `/api/v1/search/batch` | POST | Run a batch of searches. |
| `/api/v1/search.rss`, `/api/v1/search.atom` | GET | Return current search results as RSS or Atom; requires `q`. |
| `/api/v1/bangs` and `/api/v1/bangs/autocomplete` | GET | List available bang shortcuts and autocomplete them. |
| `/api/v1/engines`, `/api/v1/engines/{name}`, `/api/v1/engines/health` | GET | Discover engines and availability. |
| `/api/v1/stats` | GET | Public aggregate service statistics. |
| `/api/v1/server/healthz` | GET | Public server health; JSON by default, text by negotiation or `.txt`. |
| `/api/v1/server/about`, `/api/v1/server/privacy`, `/api/v1/server/dpo`, `/api/v1/server/terms`, `/api/v1/server/security`, `/api/v1/server/security/policy`, `/api/v1/server/security/thanks`, `/api/v1/server/help`, `/api/v1/server/help/mcp` | GET | Public localized service and policy information. |
| `/api/v1/server/contact` | GET, POST | Public contact form descriptor and two-step report submission. |
| `/api/v1/server/auth/check` | GET | Check a supplied Bearer token without changing token usage metadata. |
| `/api/v1/version` | GET | Running service version information. |
| `/api/v1/server/preferences` | GET, POST | Read and update visitor preferences. |
| `/api/v1/server/preferences/sync` | GET | Export preferences for transfer. |
| `/api/v1/server/preferences/sync/import` | GET | Import preferences from a sync code. |
| `/api/v1/server/preferences/tokens` and `/api/v1/server/preferences/tokens/{token_id}...` | GET, POST, PATCH, DELETE | Manage owner tokens; owner-token authorization applies where documented. |
| `/api/v1/favorites` and `/api/v1/favorites/{id}` | GET, POST, DELETE | Read and manage owner-scoped favorites. |
| `/api/v1/proxy/thumbnails`, `/api/v1/proxy/videos` | GET | Validated image and video proxy responses. |
| `/feed.xml`, `/rss.xml` | GET, HEAD | Public Atom and RSS feeds of privacy-filtered recent searches. |
| `/api/v1/server/swagger` | GET | OpenAPI document. |
| `/api/v1/server/graphql` | GET, POST | Query-only GraphQL endpoint. |
| `/api/v1/server/mcp` | POST | MCP Streamable HTTP endpoint. |
| `/api/v1/server/reports/{name}` | POST | Rate-limited browser report intake; returns an empty response. |

Every endpoint listed with `GET` also supports `HEAD` with the same status and
representation headers and an empty body. The table does not repeat `HEAD` for
each `GET` route.

The REST guide documents the remaining server, owner-token, preferences,
favorites, metrics, and discovery routes, including authentication scopes.

## Direct aliases and discovery

These unversioned paths are direct aliases to their canonical handlers; they do
not redirect:

| Alias | Canonical route |
|---|---|
| `/api/swagger` | `/api/v1/server/swagger` |
| `/api/graphql` | `/api/v1/server/graphql` |
| `/api/mcp` and `/mcp` | `/api/v1/server/mcp` |
| `/api/healthz` | `/api/v1/server/healthz` |
| `/api/metrics/{service}` and `/metrics/{service}` | `/api/v1/server/metrics/{service}` |
| `/api/autodiscover` | Unversioned client discovery endpoint. |

Public interactive API documentation is available at `/server/docs/swagger`
and `/server/docs/graphql`. The HTML server health page is `/server/healthz`.
Agent discovery is published at `/.well-known/llms.txt` and `/llms.txt`.
