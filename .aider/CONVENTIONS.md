# Project Conventions (Auto-generated from AI.md)

AI.md is the read-only source of truth. Read the relevant PART before editing; IDEA.md defines product intent. These summaries are concise entry points, not replacements for AI.md.

# AI Rules (PART 0, 1, 33)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

<!-- Refreshed against AI.md SHA-256 9ea151a9efc5e657db68885e5860faeadd3412b82b51b0c4fa3eac1e66b4b777 on 2026-12-31. -->

## CRITICAL - NEVER DO
- Guess requirements, values, file locations, or product behavior; search AI.md and the repository, then ask only when the spec is silent or materially ambiguous.
- Modify AI.md, skip its relevant PART, or use existing code as the authority over the spec.
- Add unspecified features, placeholder content, stubs, partial implementations, or TODO comments in production code.
- Run Go tools or project binaries directly on the local machine; use the project’s Docker/Makefile workflow.
- Put project-owned temporary files in the stable `${TMPDIR:-$HOME/.local/tmp}/{project_org}/{internal_name}/` root, never bare `/tmp`.
- Weaken mandatory requirements because a feature is a product non-goal.

## CRITICAL - ALWAYS DO
- Read the complete relevant AI.md PART before implementation and return to the prior section after following cross-references.
- Resolve project values from IDEA.md and runtime commands; never invent them.
- Make complete changes, update IDEA.md when product features change, and keep README, docs, API specs, and implementation synchronized.
- Treat the deployment as one instance using at most one database; do not add clustering or horizontal scaling.
- Make all related changes before running the project gate once over the complete change set; do not run tests, builds, or linters after each file or edit.
- Reuse the same canonical project Go caches in build, test, E2E, and CI; keep generated outputs and run data in their prescribed temp paths.
- Before changing a topic, inventory its names, synonyms, filenames, values, and rule words across source, tests, docs, configuration, templates, examples, CI, Makefiles, instructions, IDEA, TODO, and specs; read every hit, update each statement of the rule, then search again and account for remaining matches.
- Follow the task lifecycle and final compliance checklist in AI.md PART 0.

## KEY RULES
- AI.md is the read-only implementation source of truth; IDEA.md defines product WHAT only.
- SPEC.md may add a technical contract for an IDEA.md feature AI.md does not define; it must not loosen the baseline unless the project explicitly specifies an override.
- Do one coherent task at a time; check requirements every 3–5 changes and do not report completion while required checks remain pending.
- Treat spec contradictions as template issues; do not silently “improve” the spec.
- Keep schema startup in four ordered phases: create tables, add missing columns, run data/key/hash rewrites, then create indexes/views/triggers; test empty and previous-release shapes.
- Re-read the live AI.md after it changes during a task; rule summaries never override it.
- In project documentation and user-facing text, use “local platform” and “remote machine”; do not use “host” to mean a machine, except for the term “Docker host” or a managed/virtualization machine named by AI.md or IDEA.md. Technical HTTP-header, config-field, URL-component, and documentation-hosting uses are allowed.
- If AI.md changes or is newer than `.claude/rules/`, refresh all rule summaries against the current PARTs before relying on them.
- Clean only the saved run directory; prune stale runs only after checking for active processes or containers.

For complete details, see AI.md PART 0, 1, 33.

# API Rules (PART 13, 14, 15)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

<!-- Refreshed against AI.md SHA-256 9ea151a9efc5e657db68885e5860faeadd3412b82b51b0c4fa3eac1e66b4b777 on 2026-12-31. -->

## CRITICAL - NEVER DO
- Leave a defined API route unimplemented, undocumented, or inconsistent with its contract.
- Expose private diagnostics on public endpoints or bypass base URL, validation, authentication, or rate-limit rules.
- Weaken TLS or certificate validation contrary to PART 15.
- Let generated OpenAPI/Swagger output drift from the actual route registry and handlers.

## CRITICAL - ALWAYS DO
- Implement required health, readiness, version, and operational endpoints with their exact public/private data classifications.
- Use the API versioning, route structure, status codes, pagination, error, and content-negotiation rules in PART 14.
- List routes use `page` and `limit`, return `page`, `limit`, `total`, and `pages`, default to 250 with a 250 maximum, and follow any route-specific lower bound in PART 14.
- Keep IDEA.md’s route inventory, handler behavior, route registry, Swagger/OpenAPI, and docs synchronized.
- Keep split sitemap children in route inventory as one `/sitemap-{n}.xml` pattern; return `404` for an out-of-range file or while the sitemap is not split.
- Treat route registries and settings schemas as the API contract; registration, schema, handler, and generated documentation must agree.
- Validate TLS configuration, ACME behavior, certificate lifecycle, and challenge inputs per PART 15.
- Normalize valid certificate domains before validation; host values used for FQDN validation remain bare names and are rejected if they include whitespace or URL components.
- Keep compatibility shims limited to third-party service formats; never retain this project's removed routes or add backward-compatibility aliases for them.
- Apply the request limits, trusted-proxy, Tor semantics, and base URL rules from PART 12.

## KEY RULES
- Public health output must not leak Tier 1 or Tier 3 information.
- GraphQL is public and read-only: expose public data only, without owner, operator, token-gated, or cookie-bound preference fields.
- Route changes require matching API documentation and tests for supported response formats.
- Keep OpenAPI and GraphQL generated output synchronized with the route and response contracts; GraphQL is derived only from eligible public reads and remains read-only.
- The homepage API and `/` use one locale-resolved data model. Human-readable values come from the stable `homepage.*` translation keys; section and item IDs are unique lowercase slugs, and every item has a stable ID.
- Browser report intake uses `/server/reports/{name}`; media types, empty 204, 429/Retry-After, 415, and the generated OpenAPI path parameter must match PART 11 and 14.
- A compatibility layer is an adapter over canonical services: implement only the requested route inventory and preserve the target wire format while enforcing canonical authorization, limits, validation, logging, and privacy.

For complete details, see AI.md PART 13, 14, 15.

# Backend Rules (PART 9, 10, 11, 31)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

<!-- Refreshed against AI.md SHA-256 9ea151a9efc5e657db68885e5860faeadd3412b82b51b0c4fa3eac1e66b4b777 on 2026-12-31. -->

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
- Support the specified PostgreSQL, MySQL/MariaDB, and MSSQL drivers through the common store and schema-mapping layers; keep remote writes replayable and migrations idempotent.
- Use bounded database pools, query timeouts, idempotent migrations, and transactions for coupled writes.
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
- Debug SQL logs every query with timing, reports write rows affected and QueryRow's result, and never count rows streamed by QueryContext.
- Persistent non-secret owner-cookie migration deadlines belong in `server_state`; rate-limit identities are HMAC-SHA-256 values, never raw IPs or token prefixes.
- Configuration reloads must rebuild changed remote log sinks while requests continue without waiting for remote delivery.
- Metrics bearer tokens are required by default; `allow_unauthenticated` is allowed only behind a trusted internal firewall.
- Frontend CSRF uses the owner-bound signed double-submit token contract; never replace it with server-side sessions or an unbound token.
- Runtime update downloads and other disposable project work use unique children of `$PROJECT_TMP_DIR/runs/`; never use bare OS temp paths or cache copies per run.
- Reviewed against the current AI.md revision; its applicable PART 9, 10, 11, and 31 requirements remain authoritative wherever this summary is brief.

For complete details, see AI.md PART 9, 10, 11, 31.

# Binary Rules (PART 7, 8, 32)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

<!-- Refreshed against AI.md SHA-256 9ea151a9efc5e657db68885e5860faeadd3412b82b51b0c4fa3eac1e66b4b777 on 2026-12-31. -->

## CRITICAL - NEVER DO
- Enable CGO or ship a dynamically linked application binary.
- Drop required server CLI flags/subcommands, change their names, or add short flags other than `-h` and `-v`.
- Embed mutable external databases or platform data that AI.md requires to be downloaded/managed at runtime.
- Make the companion CLI a thin alias when PART 32 requires full CLI/TUI/GUI behavior.

## CRITICAL - ALWAYS DO
- Build static server and companion client binaries for all eight required OS/architecture combinations.
- Embed application assets and follow PART 7’s display, theme, terminal, and banner package requirements.
- Follow server startup order, graceful shutdown, PID handling, directory validation, output-stream, and exit-code contracts.
- Support NO_COLOR and the specified CLI display/mode selection (`production`, `development`, or `debug`) and resize behavior.
- Detect remote sessions from `SSH_CLIENT`, `SSH_TTY`, or `SSH_CONNECTION`; compile the GUI into the standard client artifact on supported Linux, macOS, and Windows targets, with no GUI build tag or separate GUI artifact.
- User-selected `--config` and `logging.file` paths may be external; never escalate, change their ownership/mode, or create external parent directories. External config paths must already exist and are read-only.
- The companion CLI always accepts `--server` for the server URL; an embedded official site supplies only the default.
- Send CLI errors to stderr, preserving stdout for normal output and machine-readable responses.
- Write CLI audit events to the configured `log.file` (default `{log_dir}/cli.log`) and stderr; never send them to the server audit log.
- Keep runtime update sources, checksum verification, and replacement behavior aligned with AI.md.
- Encode every user-controlled CLI URL component by path segment or query-value rules; do not interpolate raw input into request URLs.
- Keep the canonical client `--output` formats to `json`, `table`, and `plain`.
- Generate shell completion from the same command/flag definitions as help; support arbitrary argument order, scoped non-repeating flags, dynamic values, file-path flags, and all five specified shells.
- Server release selection follows PART 22: strict SemVer for stable tags, 14-digit UTC timestamps for beta tags, publication-time comparison across formats, and no update when current-release metadata is missing unless `BUILD_EPOCH` provides the specified baseline.
- Parse NVD timestamps without a zone suffix as UTC; accept `Z` and offsets too. Skip and count malformed records with one warning per run that includes the count and first CVE ID; fail only when a non-empty page has no valid record.
- Keep the server startup banner responsive on TTY output; for non-TTY stdout, emit its Plain form, and never write a startup banner to logs.
- For per-user updates, keep the full readiness/finalize/rollback flow under the installing UID and never escalate.
- `--status` exits `0` only for healthy and `1` for degraded or unhealthy; the client warns only when server/client major versions differ.
- Each binary and command help text ends with an `Exit Codes` block listing every code above `2` that it can return; top-level help lists the whole binary, and scoped help lists that command.
- A command that writes requested output returns `74` and reports the stdout write failure on stderr; the final help block follows all help text and includes `74` where output can fail.

## KEY RULES
- Server is `{project_name}`; the required client is `{project_name}-cli`.
- Local Go binaries and release outputs belong under `$PROJECT_TMP_DIR/go/bin/` and `$PROJECT_TMP_DIR/go/release/`, outside the source checkout.
- See PART 8 for the non-negotiable server command interface and PART 32 for client/TUI/GUI behavior.
- For clients with bare search terms, recognized commands take precedence; unmatched first words remain search input and `-- <term>` forces a command-like term to be searched.
- Client help documents `0`, `1`, `2`, and the binary's applicable codes above `2` in its final `Exit Codes` block.

For complete details, see AI.md PART 7, 8, 32.

# CI/CD Rules (PART 27)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

<!-- Refreshed against AI.md SHA-256 9ea151a9efc5e657db68885e5860faeadd3412b82b51b0c4fa3eac1e66b4b777 on 2026-12-31. -->

## CRITICAL - NEVER DO
- Use Makefile targets in workflows or weaken a provider’s tests, coverage, security, build, or release gates.
- Use floating third-party action tags, expose secrets to fork code, or grant workflow-wide write permissions.
- Publish unexpanded placeholders, unverified releases, or signatures/attestations that were not produced.
- Skip checking the real provider run after pushing.

## CRITICAL - ALWAYS DO
- Maintain equivalent GitHub, GitLab, Gitea, Forgejo, and Jenkins workflows using the prescribed provider syntax.
- Set OCI documentation labels and manifest annotations from `DOCS_URL`, falling back to the provider-specific repository `docs/` URL when it is unset.
- Use only `github.*` contexts and `GITHUB_*` variables in Gitea and Forgejo workflows; provider-specific contexts and variables are unavailable.
- Use `secrets.PKG_REGISTRY_TOKEN` with `vars.PKG_REGISTRY_USER || github.actor` for Gitea/Forgejo registry login; use provider API tokens only for API calls explicitly requiring them.
- Use the maintained `casjaysdev/go:latest` toolchain for Go jobs; never install tools inline in CI.
- Never pin `GOTOOLCHAIN` to a version in workflows, Makefiles, Dockerfiles, or scripts; use the maintained image default and `go.mod` toolchain selection.
- Run the independent `check-licenses` workflow/job through `scripts/verify-licenses.sh` on every supported CI provider.
- Run CI toolchain commands in provider job containers; only Jenkins uses `docker run` for its toolchain.
- On Jenkins, `DOCKER_USERNAME`, `DOCKER_REGISTRY`, and `DOCKER_ORG` are environment values; the `DOCKER_TOKEN` Secret text credential ID is bound with `withCredentials` to the `DOCKER_TOKEN` environment variable.
- Pin actions to full SHAs; use least-privilege permissions, secret scanning, workflow-policy checks, vulnerability scans, and image scans.
- Local actions/reusable workflows (`uses: ./...`) and pipeline-built `local/` images are not third-party dependencies and are excluded from external action/image pin checks.
- Keep Renovate's version annotation inline after each SHA-pinned `uses:` reference; this is the sole exception to the no-inline-comment rule.
- Release notes in GitHub, Gitea, and Forgejo workflows must include a Breaking changes section, listing matching commits or stating `None.`.
- Build every server and client platform target for release, beta, and devel. The standard client artifact includes GUI support on Linux, macOS, and Windows; BSD uses the TUI/CLI fallback. Do not build or publish separate GUI artifacts or use a GUI build tag.
- Stable releases use `MAJOR.MINOR.PATCH` tags with an optional leading `v` or `V`; beta tags use `YYYYMMDDHHMMSS-beta` or `MAJOR.MINOR.PATCH-beta`, also with an optional leading `v` or `V`.
- Use the stable project temp root and the same per-project Go cache paths used locally; provider-native cache services may persist only those canonical paths.
- Keep build/release outputs under the project temp language paths. Stage artifacts in the ephemeral workspace only when the provider uploader requires workspace-relative paths.
- Verify real CI after every push and fix failed runs with a follow-up commit.

## KEY RULES
- CI version sources, LDFLAGS, triggers, and generated text expansion are provider-specific; use the exact PART 27 contract.
- Publish checksums, SBOM, release notes, and attestations where supported.
- Filter markdown-only/documentation-only branch events while retaining weekly full-history security scans and scheduled/tag-triggered work.
- For GitLab and Jenkins, mark markdown-only commits `[skip ci]`; never add that marker on GitHub, Gitea, or Forgejo because GitHub's `docs.yml` must still build documentation changes.
- Build the `:devel` container only in the Docker pipeline; standalone devel workflows publish rolling platform-binary artifacts.
- Remove the exact disposable run directory at job completion; do not leave caches or generated outputs in the checkout.
- Beta tags use the current UTC timestamp form `YYYYMMDDHHMMSS-beta` or semantic-version form `MAJOR.MINOR.PATCH-beta`; apply the current AI.md version and release rules to every provider.
- Gitea/Forgejo beta jobs expose both version and validated tag outputs; release notes and publishing use `needs.version.outputs.tag`.
- GitLab beta and devel releases stage and link all eight server binaries and all eight standard client binaries.
- Build-platform attestations and provenance follow PART 27's wording; local container builds use the local platform terminology.

For complete details, see AI.md PART 27.

# Configuration Rules (PART 5, 6, 12)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

<!-- Refreshed against AI.md SHA-256 9ea151a9efc5e657db68885e5860faeadd3412b82b51b0c4fa3eac1e66b4b777 on 2026-12-31. -->

## CRITICAL - NEVER DO
- Put YAML comments after a setting; place them above the setting.
- Use `strconv.ParseBool()`; use `config.ParseBool()`.
- Trust request paths, filesystem paths, proxy headers, or configuration input without the PART 5/12 validation and normalization rules.
- Treat debug endpoints as production endpoints; mount them only under the specified debug conditions.
- Store machine-detected values as build-time or config defaults.

## CRITICAL - ALWAYS DO
- Keep operator settings in the prescribed `server.yml`, `server.d/`, and `secrets.yml` configuration sources.
- Use the NVD JSON 2.0 feed base `https://nvd.nist.gov/feeds/json/cve/2.0`; do not retain the retired API endpoint or `data.cve.api_key` setting.
- Built-in GeoIP, blocklist, CVE, and update-check schedules use their documented randomized minute in the 03:00–05:59 window, persisted at first run; task timeout is the smaller of 1h and half the interval between runs.
- Validate `DOMAIN` and `HOSTNAME` as bare host names: reject whitespace, schemes, ports, paths, queries, userinfo, and backslashes instead of trimming or normalizing them.
- `config.dir` locates `server.yml`, so it comes only from `--config`, `CONFIG_DIR`, or the platform default; any file value is informational and never used to locate itself.
- `DEBUG` is a per-run flag with no config key; directory settings are restart-required because startup owns their resolution and preparation.
- Import legacy database-backed secrets only after the database schema is ready: insert missing rows transactionally, then remove old file values so a crash can safely retry.
- Support exactly one configured database driver: SQLite, libSQL, PostgreSQL, MySQL/MariaDB, or MSSQL; keep remote credentials in `secrets.yml` and normalize aliases before opening the driver.
- Treat `DB_PORT`, `DB_NAME`, `DB_USER`, `DB_PASSWORD`, and `DB_TOKEN` as first-run-only environment inputs where the selected driver uses them.
- Treat SMTP environment variables as first-run-only inputs: they seed the full `notify.email.smtp_host`, `notify.email.smtp_port`, `notify.email.smtp_username`, `notify.email.smtp_password`, and `notify.email.smtp_tls` keys, while sender values use `notify.email.from_name` and `notify.email.from_email`; keep the password in `secrets.yml`.
- Validate configuration and every input at the authoritative boundary.
- Apply the specified production/development/debug state priority and security behavior.
- Apply base URL prefixes consistently to routes and URL generation.
- Use the ordered startup pre-read: after private-path checks, peek only the documented `server.yml` keys needed for paths, staged updates, listeners, and raw-protocol listeners. In system mode, the only separate pre-drop reads are `log.audit.group` and `log.audit.file` for audit-log permissions and `ssl.letsencrypt.dns_credentials.DNSUPDATE_TSIG_FILE` for RFC 2136 import; never read unrelated settings or write/copy the DNS source file.
- Follow the exact maintenance-mode recovery, health, and operator-guidance behavior.
- Resolve `web.cors` exactly: unset or `*` allows every origin without credentials; empty disables CORS; any other value is an additive list of explicit origins and `fqdn`/`remote` keywords plus `DOMAIN` and learned origins. Credentials are allowed only for a matching explicit origin.
- Treat `compliance.*` as the exact closed set of declared switches. A project-specific option belongs in IDEA.md Business Logic with its schema, default, validation, consumer, and reload behavior; an already implemented option remains supported.
- Apply legacy DNS provider alias migration across the merged configuration: equal aliases rename in their source files, differing aliases without a canonical value remain untouched and degrade configuration health, and read-only files use the legacy value for that run.
- Prepare `{config_dir}/ssl/letsencrypt/`, the security data subdirectories, `{cache_dir}/tmp/`, and required user-mode data directories in the exact startup order from PART 8.
- Inbound webhooks are implemented only for IDEA.md-declared receivers. Keep the per-webhook and one-per-provider models separate, store each secret in its specified secret store, verify raw bodies in constant time, and apply the matching delivery dedupe and response contract.

## KEY RULES
- Runtime detection and configuration override precedence are defined in PARTS 5, 6, and 12; follow those sections for each setting.
- `PID_FILE` is an every-start operational path, not a configuration key or `--config` source; display, service-manager/container, and CLI locale detection inputs also stay outside the closed override lists.
- Debug pprof/expvar behavior is restricted to the debug mode and exposure rules in PART 6.
- No `.env` file may be required for runtime behavior.
- Keep the frozen `internal_name` stable; project temp paths and persistent runtime paths derive from the canonical project identity, not a random run suffix.
- Persistent runtime state such as owner-cookie migration deadlines belongs in the `server_state` database table, not configuration.
- `limit.max_active_requests` defaults to `max(32, min(4096, logical CPUs × 64))`; omitted is normal, while present malformed or out-of-range overrides warn once and use that default. Reject excess executing handlers immediately with `503` and `Retry-After: 1`; apply changes by live reload.
- `custom` is supported only by `log.access.type`; `log.access.custom` overrides `log.custom`. If both access formats are empty, use Apache layout and warn once. Other log kinds ignore `type: custom`, warn once per kind, and retain their configured default format.
- `custom`, `rotate`, and `keep` apply to every log kind unless that kind overrides them. `log.compress` applies to every kind; only `log.audit.compress` overrides it, and empty per-kind values inherit it. Compression is useful only when retention `keep` is not `none`. Only `access`, `error`, and `audit` accept a `file` setting, which is a bare filename under `{log_dir}`.

For complete details, see AI.md PART 5, 6, 12.

# Docker Rules (PART 26)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

<!-- Refreshed against AI.md SHA-256 9ea151a9efc5e657db68885e5860faeadd3412b82b51b0c4fa3eac1e66b4b777 on 2026-12-31. -->

## CRITICAL - NEVER DO
- Place Dockerfiles or compose files in the repository root.
- Override the canonical container ENTRYPOINT or CMD; startup customization belongs in `entrypoint.sh`.
- Commit local runtime volumes or use a runtime directory as the build-time rootfs overlay.
- Use unbounded/local-machine-wide port bindings where the deployment contract requires a restricted bridge bind.

## CRITICAL - ALWAYS DO
- Use `docker/` for Dockerfiles/compose, `docker/rootfs/` for build-time overlay, and separate runtime volumes.
- Use the required multi-stage build, maintained Go builder, runtime packages, OCI labels, and multi-architecture metadata.
- Set the OCI documentation label and manifest annotation to the canonical docs URL; use `DOCS_URL` with the prescribed repository `docs/` fallback in provider workflows.
- Run via `tini` and the prescribed entrypoint; preserve signal forwarding and health behavior.
- Keep SQLite files under `/data/db/sqlite/` and apply the specified internal/external port, timezone, and environment defaults.
- Maintain production, development, and AI test compose variants with the exact isolation and path rules.
- Bind the canonical project Go cache paths into toolchain containers; keep test volumes and disposable compose files beneath `$PROJECT_TMP_DIR/runs/{run-id}/`.
- Default Docker test memory to 6g. The test Compose published port comes from a runtime-selected free 64xxx `TEST_HOST_PORT`, never a fixed port.
- Name every disposable test container, instance, network, and test Compose run with the required `{project_name}-XXXXXXXX` suffix: exactly eight lowercase hexadecimal characters. Compose tests export `TEST_RUN_NAME` and use it consistently for the Compose project, network, and test service container names.

## KEY RULES
- Tor and I2P container detection/defaults are defined in PART 26 and PART 31; I2P defaults on only in an application container.
- Build-time assets and runtime data have different lifecycles and must not be mixed.
- Remove each image this task built when it is no longer needed unless the user asked to keep it; verify exact repository:tag names, and never remove pulled, base, or other-project images.
- Documentation-only branch events do not rebuild branch images; the `:devel` container is produced by the Docker workflow's dedicated job.
- Reviewed against the current AI.md revision; its applicable PART 26 and 31 requirements remain authoritative wherever this summary is brief.

For complete details, see AI.md PART 26.

# Feature Rules (PART 17–22)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

<!-- Refreshed against AI.md SHA-256 9ea151a9efc5e657db68885e5860faeadd3412b82b51b0c4fa3eac1e66b4b777 on 2026-12-31. -->

## CRITICAL - NEVER DO
- Replace the built-in scheduler with external cron or silently drop scheduled maintenance.
- Use unverified GeoIP/blocklist data, overwrite a working database with a failed download, or treat location as authoritative identity.
- Expose sensitive operational metrics publicly or omit required privacy-preserving metric behavior.
- Store backup passwords in plaintext or use bcrypt; follow the encrypted-at-rest backup-secret and Argon2id archive-key contract.
- Install updates without the prescribed source, checksum, platform, and atomic replacement checks.

## CRITICAL - ALWAYS DO
- Implement the email/notification, scheduler, GeoIP, metrics, backup/restore, and update behavior defined in each PART.
- Write SMTP configuration keys in full (`notify.email.smtp_host`, `notify.email.smtp_port`, `notify.email.smtp_username`, `notify.email.smtp_password`, `notify.email.smtp_tls`); nested `smtp.*` names are Email settings API JSON fields only.
- Make feature configuration and failure handling match the documented defaults and operator controls.
- Bound background work, retry/backoff, data retention, and resource use as specified.
- Preserve the last usable GeoIP data on refresh failures and report health accurately.
- `geoip.unknown_behavior` and `geoip.tor_behavior` accept `allow` or `block`; classify Tor only by the configured hidden-service Host, never an exit-node IP.
- Back up and restore `app_secrets` for local and every supported remote database; never include the remote database itself in an application archive.
- GeoIP presets ship empty and contain only operator-authored country codes; never bundle or auto-apply a regulatory list.
- GeoIP files come from the four canonical GitHub release assets in PART 19; do not use the retired jsDelivr assets or upstream `.sha256` files. Validate MMDB type, metadata, and known-address lookup before atomic replacement; update each database and freshness marker independently.
- Release updates use strict stable SemVer ordering, timestamp ordering for beta tags, publication-time selection across beta/stable channels (stable wins ties), and the PART 22 running-build comparison rules.
- Reject updater downloads above 64 MiB transferred or 256 MiB decompressed while streaming; `force` bypasses only the hourly throttle.
- A rolling `devel` release is newer only when its publication time exceeds the running build timestamp by more than one hour.
- Test restore/update failure paths and preserve recoverable state on errors.
- Scheduled task failures send one email when the task starts failing, then at most one every 24 hours per task; success resets the limit, retries do not send email, and every run remains recorded. The in-memory limit may send once again after restart or on another cluster node.
- `healthcheck_self` performs one loopback GET to the actually bound listener with a fixed 10-second timeout, no proxy, and TLS certificate verification disabled for the local HTTPS probe. `200` and maintenance-mode `503` succeed; it reads cached probes only.
- NVD updates consume the JSON 2.0 data feeds with bounded retry/backoff, validate each feed page, preserve prior data and freshness markers on failure, and report the latest run state.
- Randomized built-in maintenance schedules are saved at first run; scheduler deadlines are the smaller of 1h and half the interval between occurrences, and completed history distinguishes `success`, `failed`, `skipped`, and `interrupted`.

## KEY RULES
- Backup archive encryption and backup-password storage are separate contracts; read PART 21 before changing either.
- PGP backup archives include the keypair in `app_secrets.json`; local SQLite backup and restore also preserve the `security_pgp_key_metadata` row with the database rows. Remote database rows are backed by their provider and are excluded from the archive; restore skips that metadata row and startup adopts it from the active PGP key.
- Scheduled tasks, update status, and public metrics must respect their data-classification and privacy rules.
- `log_rotation` is evaluated at 00:00 UTC regardless of the configured scheduler timezone.
- Scheduler task config has only `enabled`, `schedule`, `retry_on_fail`, `retry_delay`, and `timeout`; the default timeout is the smaller of 1h and half the gap between runs, and the DB lock lease is derived from that timeout with a 10m minimum. CLI and server runs share the atomic lock.
- `max_total_size` is a target after count retention: count every file, preserve both rolling incrementals and each incremental's full base, and warn if protected restore sets alone exceed the target.

For complete details, see AI.md PART 17–22.

# Frontend Rules (PART 16)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

<!-- Refreshed against AI.md SHA-256 9ea151a9efc5e657db68885e5860faeadd3412b82b51b0c4fa3eac1e66b4b777 on 2026-12-31. -->

## CRITICAL - NEVER DO
- Use client-side rendering (React, Vue, Angular, etc.), client-side routing, or JavaScript for core functionality.
- Put business logic in JavaScript or require JavaScript for core functionality.
- Use desktop-first CSS, inline CSS/JavaScript, JavaScript alerts, placeholder pages, or empty handlers.
- Let long strings break mobile layouts.

## CRITICAL - ALWAYS DO
- Use server-side Go templates and progressive enhancement; every core flow must work without JavaScript.
- Use mobile-first responsive CSS, WCAG 2.1 AA accessibility, and touch targets of at least 44×44px.
- Footer links use `.site-footer a` as inline blocks with `min-height` and `line-height` of `var(--size-md)`; keep their base link colors.
- Include the canonical documentation link in the public footer when its destination answers; do not expose external destinations through Tor or I2P pages.
- Apply `word-break: break-all`, `overflow-wrap: break-word`, and monospace styling to specified long strings; use the separate scroll-box treatment for onion/I2P copy targets.
- Source about/help content from IDEA.md; source privacy, terms, and contact content/settings exactly as PART 16 specifies.
- Keep every server page useful, complete, secure, localized, and consistent with real routes and behavior.
- Render cookie-consent categories and analytics disclosure from canonical localized content, matching the operator's configured sharing state.
- The `/` page and homepage API share one locale-resolved, validated data model; every homepage locale ships the stable keys, including translated section/item values when IDEA.md declares them.
- Raw owner tokens remain in HttpOnly cookies and are never stored in JavaScript-readable storage. Browser favorite actions use the cookie-authorized same-origin route; `/api/**` remains Bearer-authenticated.

## KEY RULES
- Server owns validation, rendering, formatting, and business logic. JavaScript is limited to browser-only enhancements.
- Follow the page, theme, CSP, responsive breakpoint, form, and no-JS requirements in PART 16.
- Search query and filters share one server-rendered GET `/search` form; result and favorite cards use the specified responsive grid breakpoints and remain usable without JavaScript.
- Follow responsive action-row ordering and omit the header theme-toggle form only on `/server/preferences`, where the page form provides the theme control.
- Every `/server/*` page uses the shared page shell and registry-driven hubs; each table scrolls only inside its `.table-wrapper`, and long content must wrap or use its specified scroll-box component.
- Include the specified 640px small+ and 1280px large-desktop+ responsive breakpoints.
- Verify layouts at the required narrow mobile widths without using global horizontal clipping to hide overflow.
- The navigation checkbox carries the accessible name; do not add `aria-label` to its hamburger, close, or scrim labels.
- Persist the theme cookie only after consent to the Preferences category; without consent, leave it unset and show the required consent notice.
- Place `.nav-panel` and `.nav-overlay` after the footer as siblings of `<main>`; they must never sit between `<main>` and the footer.
- Cache only eligible public navigation responses under `/__offline/{variant}{path}{query}`; the server supplies the preference-only variant in a header and page meta tag, and the worker never uses `ignoreVary`.
- Register the worker only for installed-app pages or the explicit push/sync meta contract; ordinary tabs remove the root-scope registration and VidVeil caches without reloading. Check for updates on load, visible, online, and hourly.

For complete details, see AI.md PART 16.

# Makefile Rules (PART 25)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

<!-- Refreshed against AI.md SHA-256 9ea151a9efc5e657db68885e5860faeadd3412b82b51b0c4fa3eac1e66b4b777 on 2026-12-31. -->

## CRITICAL - NEVER DO
- Invoke Makefile targets from CI/CD; workflows must use explicit provider commands.
- Run Go build, test, or execution commands directly on the local machine.
- Copy or symlink generated binaries into tracked source locations.
- Guess version, commit, architecture, or build metadata that a command can provide.

## CRITICAL - ALWAYS DO
- Provide the required local build, release, Docker, test, and development targets with the exact semantics in PART 25.
- Run local toolchain work in the maintained Go container with isolated/project-scoped build caches.
- Leave `GOTOOLCHAIN=auto`; do not pin a Go version for builds or individual tools in the Makefile.
- Use one stable `${TMPDIR:-$HOME/.local/tmp}/{project_org}/{internal_name}/` root; bind the same `$PROJECT_TMP_DIR/go/mod` and `go/build` caches into every container.
- Default Go toolchain containers to 8g; the separate Alpine binary-test container defaults to 6g.
- Build all eight required server and client platform targets with CGO disabled.
- Keep debug artifacts, production release artifacts, metadata, checksums, and versioning in their specified locations and formats.
- Use a Debian-based image for scripts that require Bash; Alpine images provide BusyBox `sh` unless Bash is installed explicitly.
- Make clean/remove behavior narrowly scoped to project-generated artifacts.
- Store local binaries/releases in `$PROJECT_TMP_DIR/go/bin/` and `go/release/`; put coverage and other run outputs in a saved `runs/{run-id}/` directory and remove only that directory afterward.

## KEY RULES
- Local Makefile version precedence and CI version derivation differ; follow the defined precedence exactly.
- `make docker` builds one container image for the local platform and loads it into the local image store; CI publishes multi-platform images.
- Remove each image this task built when it is no longer needed unless the user asked to keep it; verify exact repository:tag names, and never remove pulled, base, or other-project images.
- Beta tags use `YYYYMMDDHHMMSS-beta`; never add a `v` prefix to timestamp-based tags.
- `make test` is the local quality gate and must include every check required by PART 25 and PART 28.
- Documentation-only changes still require the applicable strict documentation build.
- Never create checkout `binaries/`, `releases/`, coverage files, logs, or run-specific cache copies.

For complete details, see AI.md PART 25.

# Project Rules (PART 2, 3, 4)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

<!-- Refreshed against AI.md SHA-256 9ea151a9efc5e657db68885e5860faeadd3412b82b51b0c4fa3eac1e66b4b777 on 2026-12-31. -->

## CRITICAL - NEVER DO
- Add code dependencies blocked by the default license scanner without the documented IDEA.md exception and compatibility review; attribution alone is not permission.
- Hardcode project names, organizations, machine-specific values, or runtime paths.
- Put runtime data or generated binaries in the checkout, or Docker files/compose files in forbidden locations.
- Use `github.com/mattn/go-sqlite3`; the Go SQLite driver is `modernc.org/sqlite`.

## CRITICAL - ALWAYS DO
- Keep project files and source under the AI.md-defined project root and prescribed `src/`, `docker/`, and runtime paths.
- Resolve project variables from IDEA.md first, then the documented remote/path fallbacks.
- Maintainer name defaults to `{project_org}`; leave maintainer email unset and omit it wherever the project has no configured value.
- Use lowercase, snake_case Go filenames and singular package directories, honoring documented exceptions.
- Name project-level documentation in the root and `.github/` with uppercase `.md` filenames; use lowercase, hyphenated `.md` names under `docs/` and `.claude/`.
- Support Linux, macOS, Windows, and FreeBSD on amd64 and arm64.
- Keep the service single-instance; one selected remote database may be libSQL, PostgreSQL, MySQL/MariaDB, or MSSQL.
- Include the prescribed pure-Go remote SQL drivers and their license notices: pgx for PostgreSQL, go-sql-driver/mysql for MySQL/MariaDB, and go-mssqldb for MSSQL.
- Keep LICENSE.md dependency and embedded-data provenance current.
- Set `mkdocs.yml` `site_url`, the README docs badge, public footer link, and generated systemd `Documentation=` line to the same canonical docs URL that answers; omit optional links only when no canonical destination is available.
- Keep generated local binaries and release outputs outside the checkout under `$PROJECT_TMP_DIR/go/{bin,release}/`.

## KEY RULES
- `AI.md` describes implementation; `IDEA.md` describes product intent; preserve this boundary.
- Keep `IDEA.md` to exactly `## Project description`, `## Project variables`, and `## Business logic`, in that order. Treat `AI.md` as read-only and correct conflicts in `IDEA.md`.
- Keep `IDEA.md` to user-visible behavior, product constraints, roles, data meaning/sensitivity, trust boundaries, threats, and exceptions; implementation details and data schemas belong in `AI.md` or `SPEC.md`.
- List only project-defined routes in IDEA.md `### API routes` and `### Page routes`; AI.md owns template routes. Keep each project route's method and contract summary accurate.
- Root runtime `config/`, `data/`, `logs/`, temp/output directories, `.env` files, and a root Dockerfile/compose file are forbidden.
- Persistent server runtime state is stored in the database area's `server_state` table; it is not a schema-version table.
- Platform paths and privilege behavior must follow PART 4 for the target OS.
- Resolve project temp data under `${TMPDIR:-$HOME/.local/tmp}/{project_org}/{internal_name}/`; use `runs/{run-id}/` for disposable work.
- In project documentation and user-facing text, use “local platform” and “remote machine”; do not use “host” to mean a machine, except for the term “Docker host” or a managed/virtualization machine named by AI.md or IDEA.md. Technical HTTP-header, config-field, URL-component, and documentation-hosting uses are allowed.
- Reviewed against the current AI.md revision; its applicable PART 2, 3, and 4 requirements remain authoritative wherever this summary is brief.

For complete details, see AI.md PART 2, 3, 4.

# Service Rules (PART 23, 24)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

<!-- Refreshed against AI.md SHA-256 9ea151a9efc5e657db68885e5860faeadd3412b82b51b0c4fa3eac1e66b4b777 on 2026-12-31. -->

## CRITICAL - NEVER DO
- Run the long-lived server permanently with elevated privileges when the specified privilege drop is available.
- Assume an OS, init system, privilege manager, UID/GID, service user, or service home directory.
- Install, uninstall, disable, or alter an existing service without the prescribed detection and safety checks.
- Generate service definitions that bypass the canonical binary arguments, paths, or signals.

## CRITICAL - ALWAYS DO
- Detect platform and privilege state at runtime and follow PART 23’s per-OS escalation and account-selection rules.
- Detect whether service actions target an installed system service: escalate for system-wide start/stop/restart/reload/disable/uninstall, fail if unavailable, and use user scope only for a user service.
- Bind privileged resources before dropping privileges where required, then run as the dedicated service account.
- Provide and maintain service templates for each required init/service manager in PART 24.
- Add the answering canonical documentation URL as the systemd `Documentation=` entry immediately after `Description=`.
- Set service paths, environment, working directory, permissions, restart behavior, and signal handling exactly as specified.
- Keep service install/uninstall/help output accurate and safe to run repeatedly.
- For runit, install under `/etc/sv/{internal_name}`, find the active `runsvdir` scan directory from its process arguments (fallback `/var/service`, `/etc/service`, `/service`), enable by symlink, and wait up to 10 seconds for `supervise/ok`. `sv` lifecycle commands target that scan-directory link; both scripts are mode `0755`.

## KEY RULES
- Keep the service account’s home and data directories aligned with the resolved platform-specific paths.
- Service management must degrade safely when the target manager is unavailable.
- `--service reload` re-reads the installed definition only: systemd runs `daemon-reload` (with `--user` for a user unit); other managers report a successful no-op, while containers or missing installs fail without signaling or restarting the app.
- Keep service lifecycle work and test runtime data in the resolved OS/project paths; do not create generated binaries or run artifacts in the checkout.
- Handlers and health checks must receive the resolved OS-specific data path, including when operators use default paths.
- Reviewed against the current AI.md revision; its applicable PART 23 and 24 requirements remain authoritative wherever this summary is brief.

For complete details, see AI.md PART 23, 24.

# Testing Rules (PART 28, 29, 30)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

<!-- Refreshed against AI.md SHA-256 9ea151a9efc5e657db68885e5860faeadd3412b82b51b0c4fa3eac1e66b4b777 on 2026-12-31. -->

## CRITICAL - NEVER DO
- Keep test data, output, config, and runtime state out of the checkout and bare `/tmp`.
- Run Go tests, builds, or binaries directly on the local machine.
- Treat a local test or workflow parse as a substitute for real provider CI.
- Never write to system paths; run host-affecting tests in isolated containers, VMs, chroots, or network namespaces.
- Add documentation outside the MkDocs/ReadTheDocs structure or leave user-facing behavior undocumented.
- Ship untranslated user-visible strings or inaccessible/keyboard-inoperable UI.

## CRITICAL - ALWAYS DO
- Put project-owned temporary data under `${TMPDIR:-$HOME/.local/tmp}/{project_org}/{internal_name}/runs/{run-id}/`, use owner-only permissions where it may contain private data, and clean only the exact saved run path.
- Reuse the same project Go module and build caches for build, test, E2E, and CI; never make test-specific or build-specific cache copies.
- Cover unit behavior, content negotiation, rendered pages with and without JavaScript, integration paths, and required edge/failure cases.
- Enforce the 60% coverage target and follow the exact Docker/Incus tier split in PART 28.
- Run the project test/build/lint gate once after all related changes are complete, not after each file or edit.
- Keep translations synchronized with new health-state reasons and cookie-consent descriptions; verify rendered server pages, language catalogs, and accessibility together.
- Keep every locale's message-key set and order aligned with `en.json`, preserve named placeholders, provide each language's required CLDR plural categories, and update every supported translation with AI-authored best-effort text in the same change as English.
- Run vendored, version-pinned axe-core checks through chromedp on public/error pages at 320, 768, and 1280 pixels in dark and light themes; include WCAG 2.1 AA contrast and keep the upstream license/provenance.
- Use 8g for Go toolchain containers, 6g for the Alpine binary-test container, and 6GiB for Incus; any test Compose stack uses a free runtime-selected 64xxx published port.
- Keep MkDocs, ReadTheDocs, API/config/security/integration docs, and required theme files current.
- Use the prescribed translation keys/locales, build-time i18n validation, RTL behavior, and WCAG accessibility checks.
- Prune stale run directories only after confirming no process or container is using them; keep generated outputs under language-specific paths outside the checkout.
- Localized date/time formatting uses the request's configured server timezone, except Tor requests use UTC; code without a request receives an explicit IANA zone.
- Test scripts build local-platform binaries directly with the toolchain container and never call `make`; `make build` is for developer or assistant sessions.
- Every disposable test resource uses the exact `{project_name}-XXXXXXXX` form with eight lowercase hexadecimal characters; Compose test resources derive from the per-run `TEST_RUN_NAME`.

## KEY RULES
- `make test` runs Phase 1 and the basic Phase 2 tier; `tests/run_tests.sh` runs only the basic Docker tier, while `tests/compose.sh` is an optional explicit Compose stack check.
- ReadTheDocs content and project metadata must use the paths and templates in PART 29.
- Documentation-only branch events are filtered from branch CI; scheduled full-history security scans remain active.
- GitLab and Jenkins use `[skip ci]` for markdown-only commits; GitHub, Gitea, and Forgejo do not, because that marker would suppress GitHub's documentation build.
- Reviewed against the current AI.md revision; its applicable PART 28, 29, and 30 requirements remain authoritative wherever this summary is brief.

For complete details, see AI.md PART 28, 29, 30.
