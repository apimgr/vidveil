---
trigger: always_on
description: "CI/CD Rules (PART 27)"
---

# CI/CD Rules (PART 27)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

<!-- Refreshed against AI.md SHA-256 9ea151a9efc5e657db68885e5860faeadd3412b82b51b0c4fa3eac1e66b4b777 on 2026-12-31. -->

## CRITICAL - NEVER DO
- Use Makefile targets in workflows or weaken a provider’s tests, coverage, security, build, or release gates.
- Use floating third-party action tags, expose secrets to fork code, or grant workflow-wide write permissions.
- Publish unexpanded placeholders, unverified releases, or signatures/attestations that were not produced.
- Skip checking the real provider run after pushing.

## CRITICAL - ALWAYS DO
- Maintain equivalent GitHub, GitLab, Gitea, Forgejo, and Jenkins workflows using the prescribed provider syntax.
- Set OCI documentation labels and manifest annotations from `DOCS_URL`, falling back to the provider-specific repository `docs/` URL when it is unset.
- Use only `github.*` contexts and `GITHUB_*` variables in Gitea and Forgejo workflows; provider-specific contexts and variables are unavailable.
- Use `secrets.PKG_REGISTRY_TOKEN` with `vars.PKG_REGISTRY_USER || github.actor` for Gitea/Forgejo registry login; use provider API tokens only for API calls explicitly requiring them.
- Use the maintained `casjaysdev/go:latest` toolchain for Go jobs; never install tools inline in CI.
- Never pin `GOTOOLCHAIN` to a version in workflows, Makefiles, Dockerfiles, or scripts; use the maintained image default and `go.mod` toolchain selection.
- Run the independent `check-licenses` workflow/job through `scripts/verify-licenses.sh` on every supported CI provider.
- Run CI toolchain commands in provider job containers; only Jenkins uses `docker run` for its toolchain.
- On Jenkins, `DOCKER_USERNAME`, `DOCKER_REGISTRY`, and `DOCKER_ORG` are environment values; the `DOCKER_TOKEN` Secret text credential ID is bound with `withCredentials` to the `DOCKER_TOKEN` environment variable.
- Pin actions to full SHAs; use least-privilege permissions, secret scanning, workflow-policy checks, vulnerability scans, and image scans.
- Local actions/reusable workflows (`uses: ./...`) and pipeline-built `local/` images are not third-party dependencies and are excluded from external action/image pin checks.
- Keep Renovate's version annotation inline after each SHA-pinned `uses:` reference; this is the sole exception to the no-inline-comment rule.
- Release notes in GitHub, Gitea, and Forgejo workflows must include a Breaking changes section, listing matching commits or stating `None.`.
- Build every server and client platform target for release, beta, and devel. The standard client artifact includes GUI support on Linux, macOS, and Windows; BSD uses the TUI/CLI fallback. Do not build or publish separate GUI artifacts or use a GUI build tag.
- Stable releases use `MAJOR.MINOR.PATCH` tags with an optional leading `v` or `V`; beta tags use `YYYYMMDDHHMMSS-beta` or `MAJOR.MINOR.PATCH-beta`, also with an optional leading `v` or `V`.
- Use the stable project temp root and the same per-project Go cache paths used locally; provider-native cache services may persist only those canonical paths.
- Keep build/release outputs under the project temp language paths. Stage artifacts in the ephemeral workspace only when the provider uploader requires workspace-relative paths.
- Verify real CI after every push and fix failed runs with a follow-up commit.

## KEY RULES
- CI version sources, LDFLAGS, triggers, and generated text expansion are provider-specific; use the exact PART 27 contract.
- Publish checksums, SBOM, release notes, and attestations where supported.
- Filter markdown-only/documentation-only branch events while retaining weekly full-history security scans and scheduled/tag-triggered work.
- For GitLab and Jenkins, mark markdown-only commits `[skip ci]`; never add that marker on GitHub, Gitea, or Forgejo because GitHub's `docs.yml` must still build documentation changes.
- Build the `:devel` container only in the Docker pipeline; standalone devel workflows publish rolling platform-binary artifacts.
- Restore ownership of host-mounted files written by containers before cleanup. Keep failed API snapshot candidates in their run directory; remove other exact disposable run directories. Scripts already inside a toolchain container run tools directly, while jobs that need Docker use host runners.
- Beta tags use the current UTC timestamp form `YYYYMMDDHHMMSS-beta` or semantic-version form `MAJOR.MINOR.PATCH-beta`; apply the current AI.md version and release rules to every provider.
- Gitea/Forgejo beta jobs expose both version and validated tag outputs; release notes and publishing use `needs.version.outputs.tag`.
- GitLab beta and devel releases stage and link all eight server binaries and all eight standard client binaries.
- Build-platform attestations and provenance follow PART 27's wording; local container builds use the local platform terminology.

For complete details, see AI.md PART 27.
