# Backend Rules (PART 9, 10, 11, 31)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

<!-- Refreshed against AI.md SHA-256 db71cfd4d987674c4fc3906a69b1e480a539bb6cad75c3af2e23031a1de0b6de on 2027-01-01. -->

## CRITICAL - NEVER DO
- Return raw internal errors, secrets, tokens, paths, or unsafe diagnostics to callers or logs.
- Store owner/API tokens in plaintext; persist only their SHA-256 hashes.
- Keep 256-bit symmetric keys and hash outputs; preserve Go's default hybrid `X25519MLKEM768` TLS group and test it alongside classical `X25519`. Production code never sets `tls.Config.CurvePreferences`; tests may set it on test clients only.
- Use bcrypt/MD5/SHA-1 for passwords; use Argon2id for login password hashes. Backup-password handling follows its separate encryption-at-rest contract.
- Build SQL by concatenating untrusted input or bypass the shared database/store abstractions.
- Run untrusted content through shell commands, hooks, interpreters, or build tools.
- Operate Tor as a relay, exit, or general-purpose proxy.

## CRITICAL - ALWAYS DO
- Return the prescribed structured API errors; sanitize and classify errors before logging or responding.
- Support the specified SQLite, libSQL, PostgreSQL, MySQL/MariaDB, and MSSQL drivers through the common store and schema-mapping layers; keep remote writes replayable and schema setup idempotent.
- Keep the ordered migration list empty while migrations are off. The runner and fixture test stay, but the empty runner does nothing and writes nothing; do not add legacy conversions, backfills, or compatibility rewrites. `spec_version` records the install's specification version, not the database schema version.
- Use bounded database pools, query timeouts, idempotent schema setup, and transactions for coupled writes.
- Enforce ownership on every private resource operation and apply the authentication/authorization rules from PART 11.
- Protect secrets at rest, redact sensitive fields, audit security-sensitive operations, and apply required security/privacy headers.
- Keep security-report `credit_name` plaintext because the disclosed thanks page publishes it; enforce the same 100 trimmed Unicode-character limit for real names and handles across forms, API validation, and storage.
- Keep Tor support required with its specified runtime activation; keep I2P support required in code, images, and tests, activate it only when `i2p.enabled` is true and a provider is found, default it off on bare metal and VMs and on in application containers, and leave its SAM address empty unless configured.
- Keep remote Loki/syslog delivery optional, asynchronous, bounded, and secret-redacted; queue overflow drops the newest event and warns locally without forwarding the warning.
- Forward access/server/error/audit/security events by default; debug forwarding is disabled unless each Loki or syslog sink independently enables `forward_debug`, and only while debug events are being produced. Mode/debug flags alone never enable forwarding.
- Derive the audit anchor as `{stem}.anchor` beside the configured audit filename, with `{stem}` formed by removing its extension; filename changes start a separate chain.
- Loki labels remain low-cardinality, and remote syslog follows RFC 5424 over UDP, octet-counted TCP, or verified TLS 1.2+.
- Keep remote Loki credentials in `secrets.yml`; resolve syslog TLS files under `{config_dir}/ssl/`, protect client keys as `0600`, and preserve referenced files at their configured paths in backups/restores.
- Validate or generate a UUID v4 request ID before logging, propagate it in `X-Request-ID` and request context, and include it in every access-log format. Middleware order is request ID, request logging, then URL normalization.
- Validate `Sec-Fetch-Dest` on every frontend page; reject `iframe` or `frame` only when that page's effective CSP `frame-ancestors` is `'none'`. An absent header passes through.

## KEY RULES
- Caching must use the prescribed keys, TTLs, invalidation, headers, and version-change purge behavior.
- Retry only typed network failures and HTTP `408`, `429`, `502`, `503`, and `504`; never classify by error text. Use one attempt plus three retries, exponential delay capped at 30 seconds with half-to-full jitter, and let parsed `Retry-After` replace the computed delay. If the wait crosses the context deadline, return the last failure immediately.
- Public API response caching is limited to visitor-identical, stateless successful public reads and uses the exact 30-second TTL and `public, max-age=30`; every other API response is `private, no-store`.
- Covered authentication outcomes share the 100 ms response floor; each success or failure performs one comparable write transaction, and latency parity is tested within each endpoint.
- Database concurrency and transaction semantics are defined in PART 10; do not assume SQLite behavior.
- Persist every `app_secrets` timestamp as RFC 3339 UTC with a `Z` suffix and read it with the shared rotation timestamp parser; never use SQL defaults or driver-specific time values.
- Store full normalized client addresses in access logs and in audit entries only for target addresses or while `pci_dss` is enabled; ordinary request-origin IPs stay out of audit entries. Audit user agents only when `logging.audit_log.include_user_agent` is enabled.
- Debug SQL logs every query with timing, reports write rows affected and QueryRow's result, and never count rows streamed by QueryContext.
- Persistent non-secret owner-cookie migration deadlines belong in `server_state`; rate-limit identities are HMAC-SHA-256 values, never raw IPs or token prefixes.
- Configuration reloads must rebuild changed remote log sinks while requests continue without waiting for remote delivery.
- Metrics bearer tokens are required by default; `allow_unauthenticated` is allowed only behind a trusted internal firewall.
- Frontend CSRF uses the owner-bound signed double-submit token contract; never replace it with server-side sessions or an unbound token.
- Runtime update downloads and other disposable project work use unique children of `$PROJECT_TMP_DIR/runs/`; never use bare OS temp paths or cache copies per run.
- Reviewed against the current AI.md revision; its applicable PART 9, 10, 11, and 31 requirements remain authoritative wherever this summary is brief.

For complete details, see AI.md PART 9, 10, 11, 31.
