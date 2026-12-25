---
trigger: always_on
description: "Feature Rules (PART 17–22)"
---

# Feature Rules (PART 17–22)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

<!-- Refreshed against AI.md SHA-256 8de81aeb254b75cc1c1a11781d608fc351345251e9d02537c72aaa369b00f77c on 2026-12-24. -->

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
