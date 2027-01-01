# Configuration Rules (PART 5, 6, 12)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

<!-- Refreshed against AI.md SHA-256 db71cfd4d987674c4fc3906a69b1e480a539bb6cad75c3af2e23031a1de0b6de on 2027-01-01. -->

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
- Support exactly one configured database driver: SQLite, libSQL, PostgreSQL, MySQL/MariaDB, or MSSQL; keep remote credentials in `secrets.yml` and map documented accepted driver value spellings to their canonical stored and displayed names. These accepted values are not legacy configuration aliases.
- Accept each driver's documented URL and native connection-string forms. MSSQL accepts ADO.NET keys `UID`, `PWD`, and `Data Source`, an optional `tcp:` prefix, and `yes`/`no` booleans in addition to the documented canonical forms.
- Treat `DB_PORT`, `DB_NAME`, `DB_USER`, `DB_PASSWORD`, and `DB_TOKEN` as first-run-only environment inputs where the selected driver uses them.
- Treat SMTP environment variables as first-run-only inputs: they seed the full `notify.email.smtp_host`, `notify.email.smtp_port`, `notify.email.smtp_username`, `notify.email.smtp_password`, and `notify.email.smtp_tls` keys, while sender values use `notify.email.from_name` and `notify.email.from_email`; keep the password in `secrets.yml`.
- Validate configuration and every input at the authoritative boundary.
- Apply the specified production/development/debug state priority and security behavior.
- Apply base URL prefixes consistently to routes and URL generation.
- Use the ordered startup pre-read: after private-path checks, peek only the documented `server.yml` keys needed for paths, staged updates, listeners, and raw-protocol listeners. In system mode, the only separate pre-drop reads are `log.audit.group` and `log.audit.file` for audit-log permissions and `ssl.letsencrypt.dns_credentials.DNSUPDATE_TSIG_FILE` for RFC 2136 import; never read unrelated settings or write/copy the DNS source file.
- Every server start holds the shared `{config_dir}/instance.lock` advisory lock from path resolution through exit; a stale reset must take it exclusive before changing state.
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
