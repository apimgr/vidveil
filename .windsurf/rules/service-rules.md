---
trigger: always_on
description: "Service Rules (PART 23, 24)"
---

# Service Rules (PART 23, 24)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

<!-- Refreshed against AI.md SHA-256 d29fd21d6691eec0c288f18c29ecf53567c7bbe14b94d01162167437697e3a22 on 2026-12-24. -->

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
