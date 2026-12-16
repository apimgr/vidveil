# CI/CD Rules (PART 27)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

<!-- Refreshed against AI.md SHA-256 e5546f0eb49386c9cf99e140a59e05d6153064dd643e8c1e9b4dba26d186514d on 2026-12-16. -->

## CRITICAL - NEVER DO
- Use Makefile targets in workflows or weaken a provider’s tests, coverage, security, build, or release gates.
- Use floating third-party action tags, expose secrets to fork code, or grant workflow-wide write permissions.
- Publish unexpanded placeholders, unverified releases, or signatures/attestations that were not produced.
- Skip checking the real provider run after pushing.

## CRITICAL - ALWAYS DO
- Maintain equivalent GitHub, GitLab, Gitea, Forgejo, and Jenkins workflows using the prescribed provider syntax.
- Use the maintained `casjaysdev/go:latest` toolchain for Go jobs; never install tools inline in CI.
- Run CI toolchain commands in provider job containers; only Jenkins uses `docker run` for its toolchain.
- Pin actions to full SHAs; use least-privilege permissions, secret scanning, workflow-policy checks, vulnerability scans, and image scans.
- Keep Renovate's version annotation inline after each SHA-pinned `uses:` reference; this is the sole exception to the no-inline-comment rule.
- Release notes in GitHub, Gitea, and Forgejo workflows must include a Breaking changes section, listing matching commits or stating `None.`.
- Build the required platform matrix; keep release, beta, devel, and Docker tags/metadata aligned with PART 27.
- Stable releases use only `vMAJOR.MINOR.PATCH` tags; beta tags use exactly `YYYYMMDDHHMMSS-beta`.
- Use the stable project temp root and the same per-project Go cache paths used locally; provider-native cache services may persist only those canonical paths.
- Keep build/release outputs under the project temp language paths. Stage artifacts in the ephemeral workspace only when the provider uploader requires workspace-relative paths.
- Verify real CI after every push and fix failed runs with a follow-up commit.

## KEY RULES
- CI version sources, LDFLAGS, triggers, and generated text expansion are provider-specific; use the exact PART 27 contract.
- Publish checksums, SBOM, release notes, and attestations where supported.
- Filter markdown-only/documentation-only branch events while retaining weekly full-history security scans and scheduled/tag-triggered work.
- Build the `:devel` container only in the Docker pipeline; standalone devel workflows publish rolling platform-binary artifacts.
- Remove the exact disposable run directory at job completion; do not leave caches or generated outputs in the checkout.
- Beta tags use the current 14-digit UTC timestamp form `YYYYMMDDHHMMSS-beta`; apply the current AI.md version and release rules to every provider.
- Gitea/Forgejo beta jobs expose both version and validated tag outputs; release notes and publishing use `needs.version.outputs.tag`.

For complete details, see AI.md PART 27.
