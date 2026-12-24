# Security

VidVeil is built around a privacy-first design. This page describes the
public-facing security model, public endpoints, and how to report
vulnerabilities.

## Threat Model Summary

VidVeil is internet-facing by default and assumes hostile traffic.

- The search-history list is stored in the visitor's browser; the server does
  not maintain per-visitor search history. Privacy-filtered query text and
  timestamps may appear in public recent-search feeds. Access logs can include
  request paths, client IP addresses, and other metadata; custom formats can
  include query strings. Optional analytics require operator configuration
  and visitor consent.
- The server **does not** store user accounts. There is no registration,
  no profiles, and no server-side search history.
- Operators configure the service through `server.yml` and the CLI. There is
  no runtime configuration API, admin web UI, or operator account login;
  operator-token-protected API endpoints provide only their documented
  operational actions.
- Tor hidden service support starts by default when the `tor` binary is
  available; operators can disable it with `tor.enabled: false`.

## Public Status Endpoints

These endpoints are public and safe to monitor. They never expose secrets,
internal IPs, query strings, or stack traces.

| Endpoint                             | Purpose                                       |
|--------------------------------------|-----------------------------------------------|
| `GET /server/healthz`               | Health, version, build info, uptime.          |
| `GET /api/v1/server/healthz`        | Same data, JSON by default; `Accept: text/plain` or `.txt` returns text. |
| `GET /.well-known/security.txt`     | Machine-readable security contact metadata.   |
| `GET /.well-known/pgp-key.asc`       | Public reporting key, while a security keypair exists. |
| `GET /.well-known/llms.txt`           | Generated API and agent discovery information, or the clearnet operator override. |
| `GET /.well-known/acme-challenge/{token}` | Let's Encrypt HTTP-01 challenge response, while HTTP-01 validation is active. |
| `GET /server/security`               | Security contacts and reporting guidance.     |

## Operator Diagnostics

The public health response includes privacy-safe maintenance state and recovery
guidance. There is no separate `/api/{api_version}/status` endpoint.

Metrics routes are **internal only** and require a per-service bearer token
by default. An operator can disable token checks with
`metrics.allow_unauthenticated: true`; this is intended only for a
firewalled deployment. The root `/metrics` alias is controlled by
`metrics.root.enabled`. Detailed performance telemetry never appears on
the public health endpoints.

## Reporting a Vulnerability

Use the coordinated disclosure flow in this order:

- Preferred: [open a private security advisory][advisory] on GitHub.
- For an instance vulnerability, use the security-report form linked from
  `/server/security`; its `security_id` is valid for the current and previous
  48-hour windows. The form stores the encrypted report even when email delivery
  is unavailable.
- The configured security email is the final CC contact in
  `/.well-known/security.txt`.

[advisory]: https://github.com/apimgr/vidveil/security/advisories/new

Please **do not** file a public issue for security problems. Public bug
reports for vulnerabilities are explicitly discouraged in
`.github/SECURITY.md` and the security overview.

The public security overview is `/server/security`; it mirrors the current
`/.well-known/security.txt` contacts and links to `/server/security/policy`,
`/server/security/thanks`, the public key, and the machine-readable file.
Researchers can open the coordinated-disclosure report form from
`/server/security`; the form is served at `/server/contact?security_id=…` and
accepts the current or immediately previous 48-hour security ID. A one-shot emailed link opens
`/server/security/report/{tracking_id}` to show report status without exposing
the report body.

Unauthenticated JSON mirrors are available at
`/api/{api_version}/server/security`, `/api/{api_version}/server/security/policy`,
and `/api/{api_version}/server/security/thanks`. The token-bearing report
status page has no API mirror.

What to include:

- Affected version (`/server/healthz` `version` field, or `vidveil --version`).
- Steps to reproduce or a minimal proof-of-concept.
- Whether the issue has been disclosed elsewhere.

After an accepted report, the form returns a tracking ID. When SMTP delivery
is available, the researcher receives an acknowledgment containing that ID and
a one-time status link; the email never includes report contents. The
acknowledgment uses the submitter's resolved language (`lang` cookie, then
`Accept-Language`, then the configured default). When the researcher supplies
a valid public key, the acknowledgment is PGP-encrypted to that key. See the
status page for updates.

## Defense-in-Depth Controls

| Layer            | Control                                                            |
|------------------|--------------------------------------------------------------------|
| TLS              | TLS 1.2 minimum; auto-detected Let's Encrypt cert paths.           |
| Validation       | All inbound paths run through `SafePath` / path-traversal middleware. |
| CSRF             | Tokens protect cookie-authenticated state-changing frontend requests; `/api/**` and compatibility layers do not use CSRF tokens. |
| Headers          | CSP, `X-Frame-Options: SAMEORIGIN`, `X-Content-Type-Options: nosniff`, and `Referrer-Policy: strict-origin-when-cross-origin`. Sensitive one-shot report-status pages use `no-referrer`. |
| Rate limiting    | Per-IP and per-endpoint class, configurable in `server.yml`; trusted allowlisted IPs bypass it. |
| GeoIP policy | Always-on ip-location-db lookups; country lists are empty and missing or failed databases fail open. |
| Country blocking | `deny_countries`, `allow_countries`, `unknown_behavior`, and `tor_behavior` via GeoIP (PART 19). |
| Content filtering | VidVeil has no durable, public, user-addressable content records, so `geoip.content_restrictions` must remain empty; transient search results are ineligible. |
| Blocklists       | Domain and IP blocklists, refreshed by the internal scheduler.     |
| IP blocks        | Permanent CIDR blocks from config and persistent one-hour automatic blocks; allowlisted CIDRs take precedence. Config reloads log and audit added or removed permanent blocks, and added blocks can send the `security_alert` email when `notify.email.events_ip_blocked` is enabled. |
| Flood detection  | A 10× per-class or global burst in a 60-second window automatically blocks the source for one hour, records an audit event, and always sends an `Abuse Detection` e-mail when SMTP is available. |
| Argon2id         | Password hashing and backup archive key derivation. Backup passwords stored in `secrets.yml` use AES-256-GCM encryption at rest. |
| Tor              | Hidden service starts when `tor` is present unless `tor.enabled` is false. |
| Logging          | Structured logs; secrets and tokens are never logged plaintext.    |

## Supported Versions

VidVeil follows semantic versioning. Security fixes target the latest minor
version on `main`. Older minor versions do not receive backports unless
explicitly noted in the release notes.

## Operator Checklist

When operating VidVeil, follow this minimum baseline:

- Run behind HTTPS (Let's Encrypt or your own CA).
- Set `DOMAIN` to your public domain so generated links use the correct origin; `server.fqdn` is informational only.
- Keep the operator token in `secrets.yml` private and use it only for
  operator-protected API and maintenance actions.
- Keep the always-on rate limits at their documented defaults or tune the
  endpoint-class limits for the deployment's traffic pattern.
- Review `security.allowlist` and `security.blocked_ips` for the deployment
  network. Abuse detection is always on with fixed thresholds; allowlisted
  sources bypass rate limits, GeoIP restrictions, and IP blocks.
- Configure GeoIP / blocklist updates (defaults run via the internal
  scheduler).
- Subscribe to release notifications on the GitHub repo so you see security
  releases promptly.

For full operator detail, see [`admin-guide/security.md`](admin-guide/security.md).

## Well-known namespace

VidVeil defines `/.well-known/security.txt` and `/.well-known/llms.txt`;
`/.well-known/pgp-key.asc` is present while a security keypair is available,
and `/.well-known/acme-challenge/{token}` is present while Let's Encrypt
HTTP-01 validation is active. The agent discovery document also has the
`/llms.txt` alias. Other `/.well-known/*` paths return `404`; feature-gated
entries such as WebFinger, OpenID Provider Metadata, and mobile-app association
files are not enabled by this project. Operators may replace either required
file's generated body by placing `security.txt` or `llms.txt` in
`{data_dir}/web/.well-known/`; this does not disable either route. Both
overrides apply to clearnet requests only. Over Tor, both files use their
generated onion-safe bodies and ignore the operator override so a clearnet URL
cannot leak through. The generated security file resolves its policy URL per
request, orders configured language tags with the default first, and omits
language metadata for a single language and for Tor or I2P requests. Tor output
omits the clearnet advisory URL and clearnet email fallback.
