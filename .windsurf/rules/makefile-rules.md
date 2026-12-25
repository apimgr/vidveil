---
trigger: always_on
description: "Makefile Rules (PART 25)"
---

# Makefile Rules (PART 25)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

<!-- Refreshed against AI.md SHA-256 8de81aeb254b75cc1c1a11781d608fc351345251e9d02537c72aaa369b00f77c on 2026-12-24. -->

## CRITICAL - NEVER DO
- Invoke Makefile targets from CI/CD; workflows must use explicit provider commands.
- Run Go build, test, or execution commands directly on the local machine.
- Copy or symlink generated binaries into tracked source locations.
- Guess version, commit, architecture, or build metadata that a command can provide.

## CRITICAL - ALWAYS DO
- Provide the required local build, release, Docker, test, and development targets with the exact semantics in PART 25.
- Run local toolchain work in the maintained Go container with isolated/project-scoped build caches.
- Leave `GOTOOLCHAIN=auto`; do not pin a Go version for builds or individual tools in the Makefile.
- Use one stable `${TMPDIR:-$HOME/.local/tmp}/{project_org}/{internal_name}/` root; bind the same `$PROJECT_TMP_DIR/go/mod` and `go/build` caches into every container.
- Default Go toolchain containers to 8g; the separate Alpine binary-test container defaults to 6g.
- Build all eight required server and client platform targets with CGO disabled.
- Keep debug artifacts, production release artifacts, metadata, checksums, and versioning in their specified locations and formats.
- Use a Debian-based image for scripts that require Bash; Alpine images provide BusyBox `sh` unless Bash is installed explicitly.
- Make clean/remove behavior narrowly scoped to project-generated artifacts.
- Store local binaries/releases in `$PROJECT_TMP_DIR/go/bin/` and `go/release/`; put coverage and other run outputs in a saved `runs/{run-id}/` directory and remove only that directory afterward.

## KEY RULES
- Local Makefile version precedence and CI version derivation differ; follow the defined precedence exactly.
- `make docker` builds one container image for the local platform and loads it into the local image store; CI publishes multi-platform images.
- Remove each image this task built when it is no longer needed unless the user asked to keep it; verify exact repository:tag names, and never remove pulled, base, or other-project images.
- Beta tags use `YYYYMMDDHHMMSS-beta`; never add a `v` prefix to timestamp-based tags.
- `make test` is the local quality gate and must include every check required by PART 25 and PART 28.
- Documentation-only changes still require the applicable strict documentation build.
- Never create checkout `binaries/`, `releases/`, coverage files, logs, or run-specific cache copies.

For complete details, see AI.md PART 25.
