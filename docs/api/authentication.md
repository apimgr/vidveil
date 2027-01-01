# Authentication

## Public Endpoints

Most search and engine endpoints are public and don't require authentication.

## Operator-Protected API

Operator endpoints require the server-wide operator token configured in
`secrets.yml` as `server.operator_token`. Public search endpoints do not require a token.
Anonymous owner tokens are separate from the operator token. A primary token
manages its owner's linked tokens; linked tokens are intended for automation
and cannot manage tokens. API token-management routes accept Bearer credentials
only and ignore cookies. Raw owner tokens are encrypted for explicit reveal;
their SHA-256 digests are used for authentication.

Favorites are private owner resources. The first API favorite creation without
a token issues a primary token and returns it once in `data.owner_token`;
save it securely. Later favorite API requests must send that token or a linked
token as a Bearer credential. API routes ignore the browser owner cookie. Web
forms use the HttpOnly, Secure, SameSite=Strict cookie named
`vidveil_owner_token_ab5213f6`; raw owner tokens are never copied into
JavaScript-readable storage. Browser favorite actions use the same-origin web
route authorized by that cookie. The configured `server.operator_token` has operator
access to every owner's favorites and must not be used by MCP clients.

### Token Authentication

Include the operator token in the `Authorization` header:

```
Authorization: Bearer YOUR_API_TOKEN
```

### Using the Operator Token

Read the operator token from the protected secrets file and provide it as a
bearer credential. The server does not provide an admin web login. Use
the CLI maintenance commands for operator token listing and revocation and
secret operations; see the [CLI reference](../cli.md).

### Owner Token Management

The browser token page is `/server/preferences/tokens`. A visitor without a
valid primary owner cookie can create a new primary identity with
`POST /server/preferences/token/create`; the server sets the owner cookie and
shows the raw token once. Save it securely. To recover an existing owner on a
new browser, restore its primary token. Token management is available when the
primary owner cookie is valid. The owner-token management API is available under
`/api/{api_version}/server/preferences/tokens`. `POST
/api/{api_version}/server/preferences/tokens/primary` issues a new primary
token without credentials; it returns `409` if the caller already presents a
valid token. All other token-management operations require the primary owner
token as `Authorization: Bearer …`. Linked tokens receive `403` on those
routes.
List responses contain masked values only. Reveal and rotation responses use
`Cache-Control: no-store` and return a raw token only for that explicit action.
Use a separately named linked token for each automation or MCP client; linked
tokens can access their owner's resources but cannot manage tokens. A linked
token has an immutable `read` or `read-write` scope (`read-write` by default);
`read` permits resource reads and rejects mutations with `403` and an
`insufficient_scope` Bearer challenge. Choose an expiry of `never`, `7d`,
`30d`, `90d`, `1y`, or a UTC calendar date. A date remains valid through that
day and expires at midnight UTC on the following day. Native API credentials
are accepted only through `Authorization: Bearer …`; alternate credential
headers, cookies, and `?token=` are ignored.

## Rate Limiting

Limits depend on the endpoint class and use the client IP, or the API token
identity when a valid token is present. Defaults include 120 read requests per
minute, 10 write requests per minute, and 120 health requests per minute. Token
issue, reveal, rotate, and revoke operations allow 10 requests per 15-minute
window. Failed authentication attempts are limited separately. A global burst
ceiling also applies across endpoint classes. See the `limit.*` settings in the
[configuration reference](../configuration.md).

Rate-limited responses include `X-RateLimit-Remaining` and
`X-RateLimit-Reset`. The server does not disclose the configured threshold in
a response header.

```
X-RateLimit-Remaining: 115
X-RateLimit-Reset: 1704067200
```
