# Project Audit

Started: 2026-12-02

## Pass 1: Security
- [x] Offline cache: cache keys could collide across server-rendered preferences — FIXED with opaque preference variants and response validation.

## Pass 2: Code Quality
- [x] CLI completions: application mode completions omitted `debug` — FIXED.

## Pass 3: Logic
- [x] Audit log integrity: custom audit filenames used the wrong anchor path — FIXED.
- [x] System service commands: failed escalation could fall through to the user service — FIXED.
- [x] Devel updater: any positive publication-time delta passed the freshness check — FIXED to require more than one hour.
- [x] Docker test compose: no runner selected/exported `TEST_HOST_PORT` — FIXED with standalone optional `tests/compose.sh`; `tests/run_tests.sh` remains Docker-only.

## Pass 4: Documentation
- [x] Offline access feature was undocumented — FIXED in README, user guide, docs navigation, and IDEA.md.
- [x] README mode table omitted `debug` — FIXED.
- [x] Remote log debug forwarding docs/config did not match per-sink `forward_debug` — FIXED.

## Pass 5: Spec Compliance
- [x] PART 6 debug mode defaults: `DEBUG` treated an explicitly empty variable as false, contradicting the rule that empty is unset; invalid non-empty values also became false silently instead of warning and defaulting (`AI.md` 9147–9158, 7810). Empty now preserves the mode-derived default; invalid values use `ParseBoolOrDefault` with that default.
- [x] PART 6 diagnostic arguments: `/debug/pprof/cmdline` used `pprof.Cmdline` and `/debug/vars` used the unfiltered expvar handler, exposing process arguments despite the explicit redaction rule (`AI.md` 9275). Both now replace `cmdline` with the binary basename only; focused tests added but not run.
- [x] PART 7 terminal controls: `CanUseANSI` incorrectly let `NO_COLOR` disable cursor/control escapes, contrary to PART 7's rule that `NO_COLOR` affects color and emoji only. Removed that coupling and updated focused tests (not run).
- [x] PART 8 output streams: `ColorEnabled`/`EmojiEnabled` allowed explicit settings to emit ANSI/emoji on non-terminal stdout; both now require a terminal, and the color test reflects this output-stream rule. Server startup errors now include the actual executable name as required for non-zero exits. Focused tests updated/added where applicable (not run).
- [ ] PART 8 startup/config contradiction: the Startup Never Fails section says invalid/missing settings default (AI.md 11129–11136), while the exit-code table describes a bad `server.yml` as validation failure that refuses startup (AI.md 10641). Keep current behavior under review; no contract choice made.
- [ ] PART 10 database TLS CA: PART 3 line 6707 says `tls_ca` selects verified private-CA TLS for self-hosted sqld; `DatabaseConfig` and `openLibSQL` have no CA field or wiring. Pinned `libsql-client-go` v0.0.0-20240902231107-85af5b9d094d has only auth-token/TLS-on-off/proxy/schema-db options and its HTTP connector calls `http.DefaultClient` without transport injection. A global root-pool change would expand trust for unrelated outbound requests; a host-scoped global RoundTripper is possible but unspecified. No implementation chosen pending a safe contract.
- [x] PART 12 cache TLS files: the declared cache keys `tls_ca`, `tls_cert`, and `tls_key` were absent from config and cache wiring. Added config fields, confinement to `{config_dir}/ssl/`, private file-mode enforcement, custom CA roots and client-certificate loading for Valkey/Redis. Focused decode/path/mode tests added but not run.
- [ ] PART 12 config validation provenance: the part requires one warning with source file, YAML line, and key for each invalid setting. `validateConfig` and nested validators currently emit warnings without source location (`src/config/config.go:3090+`); merged YAML does not preserve source provenance. This remains open pending implementation across the 50 warning sites.
- [ ] PART 15 manual HTTPS settings: PART 8's sample config defines `server.ssl.cert`, `server.ssl.key`, and `server.ssl.min_version`; PART 1/12 require these listener settings to restart. `SSLConfig` lacks all three fields and the SSL manager hardcodes TLS 1.2 and never loads the manual pair. PART 15's auto-discovery order does not remove the manual override contract. Implement after checking the exact validation/precedence contract.
- [ ] PART 11 audit ID CSPRNG failure: the required id is a unique raw 26-character ULID (AI.md 16503), but `generateAuditID` ignores `crypto/rand.Read` errors and continues with a zeroed or partial suffix (`src/server/service/logging/logging.go:739-744`). The adjacent comment promises a time-only fallback that the implementation does not provide. The spec does not define the fallback when the CSPRNG fails; the audit writer otherwise reports append errors to stderr. Leave behavior unchanged pending a focused failure-policy decision.
- [x] PART 9 cache warming: implemented the exact safe shapes and TTLs (`security:blocklist` for 1h; `geoip:info` for 7d), with startup warming and a refresh after each successful dataset update. Blocklist rules and GeoIP database contents are excluded. Serialization errors now propagate; focused shape/TTL/error and blocklist-summary tests were added but not run (`src/server/service/cache/cache.go`, `src/server/server.go`, `src/app/app.go`, and service tests).
- [x] PART 5 boolean helper: removed `MustParseBool`'s panic-on-invalid behavior and added the specified `ParseBoolOrDefault` warning/default helper; I2P and legacy env parsing now use it, with updated focused tests (not run).
- [x] PART 5 YAML booleans: the main configuration loader used YAML's native `bool` decoder, rejecting documented aliases such as `oui` and allowing invalid booleans to trigger whole-config fallback. Added config-type-aware YAML normalization through `ParseBool`; invalid/empty values omit that field so initialized defaults remain. Added focused coverage (not run). Warning currently names key and YAML line but not source filename; exact provenance remains open with the drop-in validation review.
- [ ] PART 5 boolean coverage gaps: only the main merged YAML configuration decode is normalized. Alternate JSON/TOML configuration decoders and per-file source provenance were not exhaustively traced; do not claim all documented configuration input classes meet the flexible-boolean and source-specific warning contract.
- [x] PART 5/8 read-only config mounts: config and drop-in readers rejected or discarded a read-only file even when it was not group/world writable; an unrepairable group/world-writable drop-in could reject the entire configuration. Readers now warn and use read-only non-writable files, refuse an unrepairable writable base config, and ignore an unrepairable writable drop-in per the explicit permission rules. Not validated.
- [ ] PART 5 port conflict: AI.md lines 8225 and 8805–8806 conflict. The special-port table says explicit `0` is replaced randomly with a warning; the port fallback text says any user-requested flag, environment, or config port is never replaced. Current validator replaces `0` and other malformed values with a random port, and `applyPortOverride` persists raw flag/PORT values. Do not claim the explicit-invalid-input behavior aligned until this spec conflict is resolved.
- [x] PART 4 Windows privilege paths: system/user directory selection used Unix EUID status on Windows, so Administrator launches always selected user paths; switched startup mode detection to the Windows elevated process token and updated/add focused tests (not run).
- [x] PART 3 Docker context: `.dockerignore` excluded the required root README after `*.md`; re-included `README.md` while preserving the required `IDEA.md` build input.
- [x] PART 3 path resolution / libSQL transport: license verification script now resolves project variables in IDEA.md → git remote → path order; libSQL validation now accepts only documented schemes and rejects HTTP endpoints unless every resolved IP is loopback/private, with focused tests added but not run.
- [ ] PART 3 TLS CA: the AI.md connection-string text specifies a `tls_ca` private-CA option, but no matching configuration field or driver wiring exists; reconcile at PART 10 before claiming the connection-string contract is complete.
- [x] PART 2 license verifier: scanned the wrong package scope, omitted reviewed overrides, and wrote reports/artifacts into the repository root — aligned `scripts/verify-licenses.sh` to `./src/...`, reviewed `.github/license-overrides.txt`, and project-scoped temporary reports/artifacts.
- [ ] PART 2 generator behavior: `scripts/generate-licenses.sh` can overwrite the project-specific LICENSE.md with package/license names and cannot emit the required version/copyright/NOTICE structure from its current scanner output. The AI.md output contract for this helper is unspecified; awaiting the user's choice before changing its behavior.
- [x] Current AI.md changes were missing from applicable rule summaries — refreshed the 13 rule files.
- [x] Test container memory limits did not match current spec — FIXED to Docker `6g` and Incus `6GiB`.
- [x] Audit anchor naming, remote log forwarding, system service escalation, devel update threshold, offline cache, and mode completions now follow the checked current PART requirements.
- [x] PART 1 naming: generic GraphQL request/handler APIs, GUI config/availability, notification constructor, IP block constructor, and security-report status type contradicted the explicit naming table — renamed definitions and in-repo call sites.
- [x] PART 1 data/docs: dynamic read-cache query used `SELECT *`; several API docs and CLI defaults treated `official_site` as a deployed server URL — fixed to explicit columns and operator-supplied server URLs.
- [x] PART 1 curl: external connectivity and TLS checks omitted required curl flags — corrected the identified commands.
- [x] PART 1 input validation: AI.md lines 4518–4519 require shared text normalization. Added common form/query/path and decoded-JSON helpers, secret-boundary validation by explicit `secret:"true"` tag, and covered all production form-value, query, path-parameter, and user-text JSON boundaries identified in handlers; focused helper tests added but not run. Current password-type form is the pasted owner token and remains ordinary trimmed text per the spec.
- [x] PART 1 curl and URL inventory: changed nonconforming test/status curl calls to use the required flags while preserving expected error-status capture; added required flags to generated help examples and GitLab CI curl commands. Runtime docs now use operator-provided service URLs or route-only descriptions; remaining `x.scour.li` references are official-site links only.
- [x] PART 1 live reload: `ConfigWatcher` fingerprinted config, secrets, and drop-ins but not `{config_dir}/assets/`; asset edits could not trigger branding refresh. Added asset tree content/metadata to the fingerprint and a focused test (not run).
- [ ] PART 1 restart policy cross-check: AI.md names `server.ssl.cert`, `server.ssl.key`, and `server.ssl.min_version` as restart-required TLS listener settings, while the current `SSLConfig` exposes only `enabled`, `cert_path`, and `letsencrypt`; reconcile with PARTs 12/15 before changing the config contract.
- [x] PART 1 sensitive-data and audience spot-check: public health output uses an explicit `HealthResponse` shape and `publicHealthMaintenance` allowlist; token-management and Tor control errors expose fixed messages or bounded domain errors, while unexpected failures use generic messages; centralized logging sanitizes credential fields/URLs and tests representative variants. README and admin/installation docs provide Docker, binary, and service paths for self-hosted operators. No concrete PART 1 leak or audience mismatch found in this comparison.

## Pass 6: Code Flow Trace
- [x] Offline cache variant flows from server-rendered meta/header through the service worker without exposing raw consent-cookie values — FIXED.

## Completed
- Added focused offline cache and audit anchor tests; parent must run validation.

## Remaining Audit Work
- [ ] Complete the exhaustive requirement walk and code comparison for every PART and FINAL CHECKPOINT before claiming full alignment.
- [ ] Reconcile any additional findings uncovered by the remaining walk; do not treat unchecked sections as compliant.

## Coverage Status
- [ ] PART 0: reviewed in slices; exhaustive requirement extraction and code comparison remain.
- [ ] PART 1: read in slices across its architecture, security, naming, documentation, curl, configuration, and target-audience rules; concrete fixes and sensitive-data/audience evidence are recorded above. TLS restart policy remains open pending PART 12/15 reconciliation; PART 1 is not marked complete until that cross-check and all extracted requirements are reconciled.
- [ ] PART 2: LICENSE.md, badge, dependency attribution, and build annotations checked; fixed the verifier's scope/override/temp-path drift. Generator behavior is unresolved pending user choice; automation cross-check remains.
- [ ] PART 3: project structure, ignore files, paths, platform/toolchain requirements, and listed library contracts reviewed. Fixed README Docker-context exclusion, project-variable resolution in the license script, and cleartext public libSQL URL validation. TLS CA support remains for PART 10 reconciliation.
- [x] PART 4: compared Linux/macOS/BSD/Windows/Docker path tables against `src/paths` and overrides; corrected Windows Administrator mode selection to use the elevated token.
- [ ] PART 5: path normalization, booleans, env/config files, maintenance, and ports reviewed in slices but not exhaustively completed. Fixed the panic-based environment boolean helper and added flexible typed YAML boolean normalization; warning source provenance, drop-in/migration rules, remaining env precedence, and the explicit-invalid-port conflict remain open. Part 5 is not complete.
- [ ] PART 6: reviewed mode/debug priority, mode states, debug routes/auth, pprof/expvar exposure, and logging excerpts. Fixed empty/invalid DEBUG precedence and process-argument exposure. Full mode behavior, every debug route/handler, all error/logging constraints, and later clauses remain unchecked.
- [ ] PART 7: reviewed static-binary/embed/build assertions, startup/signal paths, display detection, TERM=dumb/NO_COLOR behavior, terminal/theme/banners, and security-data excerpts. Fixed `CanUseANSI` so `NO_COLOR` affects only color/emoji, and checked the server embeds templates/static assets. External-data source/update contracts and the remainder of common-module behavior are not exhaustively traced; PART 7 remains incomplete.
- [ ] PART 8: binary types/flag and output sections, directory/PID/startup excerpt, signal, and token portions reviewed in slices; fixed non-terminal color/emoji output and executable-name prefix on fatal startup error. Startup-vs-exit-code conflict remains; full directory modes/startup steps, token catalog/UI, environment fallbacks, Docker mapping, and remaining requirements are unchecked.
- [ ] PART 9: error response/retry and cache headers/asset stamping/version purge excerpts reviewed; no full call-flow comparison yet. API cache scope, invalidation, warmers, and remaining sections remain unchecked.
- [ ] PART 10: schema, migration, pooling and SQLite concurrency clauses reviewed in slices. `tls_ca` implementation gap from PART 3 remains open; cross-check of all schema statements, connection pools, transaction call sites, and restore/cache behavior is incomplete.
- [ ] PART 11: reviewed public disclosure tiers, defense-in-depth, auth identity, sanitization, cryptographic-key lifecycle, security-report token and flow, reporting headers, log formats, and audit format/integrity excerpts. Found the audit ID CSPRNG failure handling above. Well-known requirements, full CSP and route-context mapping, all security-report lifecycle clauses, remaining logging/remote-delivery rules, compliance, data-protection, abuse detection, and IP-block management remain unchecked; PART 11 is not complete.
- [ ] PART 12: config validation, base URL, limits/compression, trusted proxy/Tor rules, rate limiting, contact/analytics/privacy, cache configuration, and settings excerpts reviewed. Cache CA/client certificate/key fields and wiring fixed with focused tests (not run); required file/line/key provenance for invalid-value warnings remains open. Remaining requirements have not been exhaustively compared.
- [ ] PART 13
- [ ] PART 14
- [ ] PART 15: ACME challenge, certificate lookup/ownership, and TLS listener excerpts reviewed. Manual cert/key/minimum-version settings are missing as recorded above; the Part 3 `tls_ca` for libSQL remains unresolved because the pinned driver has no per-connection transport hook. Full ACME provider, lifecycle, validation, and startup call flow remain unchecked.
- [ ] PART 16: offline caching requirements reviewed; not exhaustive.
- [ ] PART 17
- [ ] PART 18
- [ ] PART 19
- [ ] PART 20
- [ ] PART 21
- [ ] PART 22: devel update comparison reviewed; not exhaustive.
- [ ] PART 23
- [ ] PART 24
- [ ] PART 25: selected Makefile memory requirements reviewed; not exhaustive.
- [ ] PART 26: Compose port and temp workflow reviewed; not exhaustive.
- [ ] PART 27
- [ ] PART 28: Compose/basic-tier workflow excerpts reviewed; not exhaustive.
- [ ] PART 29
- [ ] PART 30
- [ ] PART 31
- [ ] PART 32: mode/completion requirements reviewed; not exhaustive.
- [ ] PART 33
- [ ] FINAL CHECKPOINT: selected excerpts reviewed; checklist not completed.
