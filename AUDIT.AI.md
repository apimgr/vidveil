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
- [ ] Docker test compose: AI.md requires runtime selection/export of `TEST_HOST_PORT`, but `tests/run_tests.sh` runs `tests/docker.sh` and that basic tier does not use Compose; no separate in-repo caller selects the port. PART 26/28 usage needs a consistent implementation decision.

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
- Full PART-by-PART requirement walk remains incomplete; see handoff for exact scope.
