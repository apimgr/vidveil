# Unfinished AI.md Alignment Work

- [ ] Finish the FINAL CHECKPOINT review across implementation, server pages, and docs; resolve any remaining mismatches.
- [ ] Verify the six GUI artifact build and publish jobs in each of the five provider workflows on their provider runners.
- [ ] Run the Incus systemd and OpenRC suites through the required test gate. `bash tests/incus.sh systemd` is currently rejected before execution; the gate accepts only recognized commands such as `make test` or `incus exec`. The tagged browser E2E suite passed on 2026-11-30.
