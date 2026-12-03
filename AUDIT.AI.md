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
- [x] PART 1 naming: generic GraphQL request/handler APIs, GUI config/availability, notification constructor, IP block constructor, and security-report status type contradicted the explicit naming table — renamed definitions and in-repo call sites.
- [x] PART 1 data/docs: dynamic read-cache query used `SELECT *`; several API docs and CLI defaults treated `official_site` as a deployed server URL — fixed to explicit columns and operator-supplied server URLs.
- [x] PART 1 curl: external connectivity and TLS checks omitted required curl flags — corrected the identified commands.
- [ ] PART 1 input validation: AI.md lines 4518–4519 require a shared normalizer. The repo has no form/request normalizer; 118 `FormValue` calls are spread across handlers, and JSON input decoders exist in preferences, favorites, batch search, owner-token, and Tor-control endpoints. The only current `type="password"` form control is the pasted owner token, which the spec classifies as ordinary trimmed text. Need finish the exact call-site map and normalize every user text boundary without altering secret handling.
- [x] PART 1 curl and URL inventory: changed nonconforming test/status curl calls to use the required flags while preserving expected error-status capture; added required flags to generated help examples and GitLab CI curl commands. Runtime docs now use operator-provided service URLs or route-only descriptions; remaining `x.scour.li` references are official-site links only.
- [x] PART 1 live reload: `ConfigWatcher` fingerprinted config, secrets, and drop-ins but not `{config_dir}/assets/`; asset edits could not trigger branding refresh. Added asset tree content/metadata to the fingerprint and a focused test (not run).

## Pass 6: Code Flow Trace
- [x] Offline cache variant flows from server-rendered meta/header through the service worker without exposing raw consent-cookie values — FIXED.

## Completed
- Added focused offline cache and audit anchor tests; parent must run validation.

## Remaining Audit Work
- [ ] Complete the exhaustive requirement walk and code comparison for every PART and FINAL CHECKPOINT before claiming full alignment.
- [ ] Reconcile any additional findings uncovered by the remaining walk; do not treat unchecked sections as compliant.

## Coverage Status
- [ ] PART 0: reviewed in slices; exhaustive requirement extraction and code comparison remain.
- [ ] PART 1: read in slices across its architecture, security, naming, documentation, curl, configuration, and target-audience rules; concrete fixes are recorded above, but the complete user-input boundary map remains.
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
