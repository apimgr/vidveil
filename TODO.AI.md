# Unfinished AI.md Alignment Work

- [ ] Finish the FINAL CHECKPOINT review across implementation, server pages, and docs; resolve any remaining mismatches.
- [ ] Verify Makefile, Docker, CI, and test-script temp/cache/generated-output behavior through the required project test gate.
- [ ] Verify the six GUI artifact build and publish jobs in each of the five provider workflows on their provider runners.
- [ ] Run the `make test` commit gate and Incus systemd/OpenRC suites; fix failures. The shared Make slot is currently held by a 24-hour test in the separate `ipgaze` repository, and the test wrapper rejects direct Incus script invocations. The tagged browser E2E suite passed on 2026-11-30.
