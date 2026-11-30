# Unfinished AI.md Alignment Work

- [ ] Finish the FINAL CHECKPOINT review across implementation, server pages, and docs; resolve any remaining mismatches.
- [ ] Roll out the current page-shell fix to `https://x.scour.li` and verify `/age-verify` serves `runtime.css` and `components.css` in AI.md order with a valid `<body>` element. The live site still serves ETag `d841e6b-d841e6b` and malformed `<bodyZgotmplZ>` from the pre-fix build; the repository's Docker workflow publishes images but does not deploy them.
- [ ] Verify the six GUI artifact build and publish jobs in each of the five provider workflows on their provider runners.
- [ ] Run the Incus systemd and OpenRC suites through the required test gate. `bash tests/incus.sh systemd` is currently rejected before execution; the gate accepts only recognized commands such as `make test` or `incus exec`. The tagged browser E2E suite passed on 2026-11-30.
