# Unfinished Work

- [ ] Complete the current AI.md PART-by-PART source, configuration, documentation, server-page, and workflow comparison and resolve every mismatch. CSRF now follows the user's owner-token-cookie binding decision recorded in SPEC.md.
- [ ] Resolve the PART 11 `cli.update_started` audit-address ambiguity: its event row requires the request IP in `audit.log`, while the general rule excludes client-origin IPs outside PCI-DSS. The `security.security_id_invalid` and `security.csrf_failure` events go to `security.log` and do not conflict with this rule.
- [ ] Validate native GUI resizing and operation on a supported local desktop display, then fix and verify any failures. The Docker-wrapped `go test -tags gui ./src/client/gui` passed, but it does not exercise a native window. The available `DISPLAY=localhost:10.0` is SSH-forwarded, and PART 32 requires remote sessions to use TUI; prior Xvfb attempts crashed in `goffi` EGL initialization, and the Incus service lacks `qemu-system-x86_64`.
- [ ] After the requested commit is pushed, inspect the provider CI run for that commit and fix any failures before closing the audit.
