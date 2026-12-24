---
trigger: always_on
description: "Testing Rules (PART 28, 29, 30)"
---

# Testing Rules (PART 28, 29, 30)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

<!-- Refreshed against AI.md SHA-256 d29fd21d6691eec0c288f18c29ecf53567c7bbe14b94d01162167437697e3a22 on 2026-12-24. -->

## CRITICAL - NEVER DO
- Keep test data, output, config, and runtime state out of the checkout and bare `/tmp`.
- Run Go tests, builds, or binaries directly on the local machine.
- Treat a local test or workflow parse as a substitute for real provider CI.
- Never write to system paths; run host-affecting tests in isolated containers, VMs, chroots, or network namespaces.
- Add documentation outside the MkDocs/ReadTheDocs structure or leave user-facing behavior undocumented.
- Ship untranslated user-visible strings or inaccessible/keyboard-inoperable UI.

## CRITICAL - ALWAYS DO
- Put project-owned temporary data under `${TMPDIR:-$HOME/.local/tmp}/{project_org}/{internal_name}/runs/{run-id}/`, use owner-only permissions where it may contain private data, and clean only the exact saved run path.
- Reuse the same project Go module and build caches for build, test, E2E, and CI; never make test-specific or build-specific cache copies.
- Cover unit behavior, content negotiation, rendered pages with and without JavaScript, integration paths, and required edge/failure cases.
- Enforce the 60% coverage target and follow the exact Docker/Incus tier split in PART 28.
- Run the project test/build/lint gate once after all related changes are complete, not after each file or edit.
- Keep translations synchronized with new health-state reasons and cookie-consent descriptions; verify rendered server pages, language catalogs, and accessibility together.
- Keep every locale's message-key set and order aligned with `en.json`, preserve named placeholders, provide each language's required CLDR plural categories, and update every supported translation with AI-authored best-effort text in the same change as English.
- Run vendored, version-pinned axe-core checks through chromedp on public/error pages at 320, 768, and 1280 pixels in dark and light themes; include WCAG 2.1 AA contrast and keep the upstream license/provenance.
- Use 8g for Go toolchain containers, 6g for the Alpine binary-test container, and 6GiB for Incus; any test Compose stack uses a free runtime-selected 64xxx published port.
- Keep MkDocs, ReadTheDocs, API/config/security/integration docs, and required theme files current.
- Use the prescribed translation keys/locales, build-time i18n validation, RTL behavior, and WCAG accessibility checks.
- Prune stale run directories only after confirming no process or container is using them; keep generated outputs under language-specific paths outside the checkout.
- Localized date/time formatting uses the request's configured server timezone, except Tor requests use UTC; code without a request receives an explicit IANA zone.
- Test scripts build local-platform binaries directly with the toolchain container and never call `make`; `make build` is for developer or assistant sessions.
- Every disposable test resource uses the exact `{project_name}-XXXXXXXX` form with eight lowercase hexadecimal characters; Compose test resources derive from the per-run `TEST_RUN_NAME`.

## KEY RULES
- `make test` runs Phase 1 and the basic Phase 2 tier; `tests/run_tests.sh` runs only the basic Docker tier, while `tests/compose.sh` is an optional explicit Compose stack check.
- ReadTheDocs content and project metadata must use the paths and templates in PART 29.
- Documentation-only branch events are filtered from branch CI; scheduled full-history security scans remain active.
- GitLab and Jenkins use `[skip ci]` for markdown-only commits; GitHub, Gitea, and Forgejo do not, because that marker would suppress GitHub's documentation build.
- Reviewed against the current AI.md revision; its applicable PART 28, 29, and 30 requirements remain authoritative wherever this summary is brief.

For complete details, see AI.md PART 28, 29, 30.
