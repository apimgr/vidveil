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
- [x] Current AI.md changes were missing from applicable rule summaries — refreshed the 13 rule files.
- [x] Test container memory limits did not match current spec — FIXED to Docker `6g` and Incus `6GiB`.
- [x] Audit anchor naming, remote log forwarding, system service escalation, devel update threshold, offline cache, and mode completions now follow the checked current PART requirements.

## Pass 6: Code Flow Trace
- [x] Offline cache variant flows from server-rendered meta/header through the service worker without exposing raw consent-cookie values — FIXED.

## Completed
- Added focused offline cache and audit anchor tests; parent must run validation.

## Remaining Audit Work
- [ ] Complete the exhaustive requirement walk and code comparison for every PART and FINAL CHECKPOINT before claiming full alignment.
- [ ] Reconcile any additional findings uncovered by the remaining walk; do not treat unchecked sections as compliant.

## Coverage Status
- [ ] PART 0: reviewed in slices; exhaustive requirement extraction and code comparison remain.
- [ ] PART 1: read in slices through its architecture, security, naming, documentation, and curl rules; comparisons/fixes in progress, exhaustive coverage not complete.
- [ ] PART 2
- [ ] PART 3
- [ ] PART 4
- [ ] PART 5
- [ ] PART 6
- [ ] PART 7
- [ ] PART 8: selected service/CLI requirements reviewed; not exhaustive.
- [ ] PART 9
- [ ] PART 10
- [ ] PART 11: selected logging/audit requirements reviewed; not exhaustive.
- [ ] PART 12
- [ ] PART 13
- [ ] PART 14
- [ ] PART 15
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
