# Unfinished AI.md Alignment Work

- [ ] Remove obsolete GeoIP settings and align database selection, storage, update validation, country blocking, defaults, and tests with PART 19.
- [ ] Finish auditing the current FINAL CHECKPOINT against implementation, server pages, and docs; fix each confirmed mismatch, including GeoIP and temp/cache rules.
- [ ] Align Makefile, Docker, CI, and test scripts with the current stable project temp root, shared Go caches, generated-output locations, and disposable run directories.
- [ ] Verify the six separate `-tags gui` client artifacts build and publish for Linux, macOS, and Windows in all five provider workflows; keep BSD on the static CLI artifact.
- [ ] Re-run the required Docker test/lint, Incus systemd/OpenRC, browser E2E, and docs gates after integration; fix failures before preparing the commit.
