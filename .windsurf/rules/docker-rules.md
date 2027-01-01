---
trigger: always_on
description: "Docker Rules (PART 26)"
---

# Docker Rules (PART 26)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

<!-- Refreshed against AI.md SHA-256 9ea151a9efc5e657db68885e5860faeadd3412b82b51b0c4fa3eac1e66b4b777 on 2026-12-31. -->

## CRITICAL - NEVER DO
- Place Dockerfiles or compose files in the repository root.
- Override the canonical container ENTRYPOINT or CMD; startup customization belongs in `entrypoint.sh`.
- Commit local runtime volumes or use a runtime directory as the build-time rootfs overlay.
- Use unbounded/local-machine-wide port bindings where the deployment contract requires a restricted bridge bind.

## CRITICAL - ALWAYS DO
- Use `docker/` for Dockerfiles/compose, `docker/rootfs/` for build-time overlay, and separate runtime volumes.
- Use the required multi-stage build, maintained Go builder, runtime packages, OCI labels, and multi-architecture metadata.
- Run `apk upgrade --no-cache` before installing runtime packages so the image receives security fixes published after its Alpine base image was built.
- Set the OCI documentation label and manifest annotation to the canonical docs URL; use `DOCS_URL` with the prescribed repository `docs/` fallback in provider workflows.
- Run via `tini` and the prescribed entrypoint; preserve signal forwarding and health behavior.
- Keep SQLite files under `/data/db/sqlite/` and apply the specified internal/external port, timezone, and environment defaults.
- Maintain production, development, and AI test compose variants with the exact isolation and path rules.
- Bind the canonical project Go cache paths into toolchain containers; keep test volumes and disposable compose files beneath `$PROJECT_TMP_DIR/runs/{run-id}/`.
- Default Docker test memory to 6g. The test Compose published port comes from a runtime-selected free 64xxx `TEST_HOST_PORT`, never a fixed port.
- Name every disposable test container, instance, network, and test Compose run with the required `{project_name}-XXXXXXXX` suffix: exactly eight lowercase hexadecimal characters. Compose tests export `TEST_RUN_NAME` and use it consistently for the Compose project, network, and test service container names.

## KEY RULES
- Tor and I2P container detection/defaults are defined in PART 26 and PART 31; I2P defaults on only in an application container.
- Build-time assets and runtime data have different lifecycles and must not be mixed.
- Remove each image this task built when it is no longer needed unless the user asked to keep it; verify exact repository:tag names, and never remove pulled, base, or other-project images.
- Documentation-only branch events do not rebuild branch images; the `:devel` container is produced by the Docker workflow's dedicated job.
- Reviewed against the current AI.md revision; its applicable PART 26 and 31 requirements remain authoritative wherever this summary is brief.

For complete details, see AI.md PART 26.
