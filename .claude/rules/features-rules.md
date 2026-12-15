# Feature Rules (PART 17–22)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

<!-- Refreshed against AI.md SHA-256 cd82885a1c8441c8223a4aef3bbef0c4114d069fe3c58a4290ad4676457aba7d on 2026-12-15. -->

## CRITICAL - NEVER DO
- Replace the built-in scheduler with external cron or silently drop scheduled maintenance.
- Use unverified GeoIP/blocklist data, overwrite a working database with a failed download, or treat location as authoritative identity.
- Expose sensitive operational metrics publicly or omit required privacy-preserving metric behavior.
- Store backup passwords in plaintext or use bcrypt; follow the encrypted-at-rest backup-secret and Argon2id archive-key contract.
- Install updates without the prescribed source, checksum, platform, and atomic replacement checks.

## CRITICAL - ALWAYS DO
- Implement the email/notification, scheduler, GeoIP, metrics, backup/restore, and update behavior defined in each PART.
- Make feature configuration and failure handling match the documented defaults and operator controls.
- Bound background work, retry/backoff, data retention, and resource use as specified.
- Preserve the last usable GeoIP data on refresh failures and report health accurately.
- Back up and restore `app_secrets` for local and every supported remote database; never include the remote database itself in an application archive.
- GeoIP presets ship empty and contain only operator-authored country codes; never bundle or auto-apply a regulatory list.
- GeoIP files come from the four canonical GitHub release assets in PART 19; do not use the retired jsDelivr assets or upstream `.sha256` files. Validate MMDB type, metadata, and known-address lookup before atomic replacement; update each database and freshness marker independently.
- Release updates use strict stable SemVer ordering, timestamp ordering for beta tags, publication-time selection across beta/stable channels (stable wins ties), and the PART 22 running-build comparison rules.
- Reject updater downloads above 64 MiB transferred or 256 MiB decompressed while streaming; `force` bypasses only the hourly throttle.
- A rolling `devel` release is newer only when its publication time exceeds the running build timestamp by more than one hour.
- Test restore/update failure paths and preserve recoverable state on errors.

## KEY RULES
- Backup archive encryption and backup-password storage are separate contracts; read PART 21 before changing either.
- Scheduled tasks, update status, and public metrics must respect their data-classification and privacy rules.
- `log_rotation` is evaluated at 00:00 UTC regardless of the configured scheduler timezone.
- Scheduler task config has only `enabled`, `schedule`, `retry_on_fail`, `retry_delay`, and `timeout`; the default timeout is 1h and the DB lock lease is twice that timeout, with a 10m minimum. CLI and server runs share the atomic lock.
- `max_total_size` is a target after count retention: count every file, preserve both rolling incrementals and each incremental's full base, and warn if protected restore sets alone exceed the target.

For complete details, see AI.md PART 17–22.
