---
trigger: always_on
description: "AI Rules (PART 0, 1, 33)"
---

# AI Rules (PART 0, 1, 33)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

<!-- Refreshed against AI.md SHA-256 9ea151a9efc5e657db68885e5860faeadd3412b82b51b0c4fa3eac1e66b4b777 on 2026-12-31. -->

## CRITICAL - NEVER DO
- Guess requirements, values, file locations, or product behavior; search AI.md and the repository, then ask only when the spec is silent or materially ambiguous.
- Modify AI.md, skip its relevant PART, or use existing code as the authority over the spec.
- Add unspecified features, placeholder content, stubs, partial implementations, or TODO comments in production code.
- Run Go tools or project binaries directly on the local machine; use the project’s Docker/Makefile workflow.
- Put project-owned temporary files in the stable `${TMPDIR:-$HOME/.local/tmp}/{project_org}/{internal_name}/` root, never bare `/tmp`.
- Weaken mandatory requirements because a feature is a product non-goal.

## CRITICAL - ALWAYS DO
- Read the complete relevant AI.md PART before implementation and return to the prior section after following cross-references.
- Resolve project values from IDEA.md and runtime commands; never invent them.
- Make complete changes, update IDEA.md when product features change, and keep README, docs, API specs, and implementation synchronized.
- Treat the deployment as one instance using at most one database; do not add clustering or horizontal scaling.
- Make all related changes before running the project gate once over the complete change set; do not run tests, builds, or linters after each file or edit.
- Reuse the same canonical project Go caches in build, test, E2E, and CI; keep generated outputs and run data in their prescribed temp paths.
- Before changing a topic, inventory its names, synonyms, filenames, values, and rule words across source, tests, docs, configuration, templates, examples, CI, Makefiles, instructions, IDEA, TODO, and specs; read every hit, update each statement of the rule, then search again and account for remaining matches.
- Follow the task lifecycle and final compliance checklist in AI.md PART 0.

## KEY RULES
- AI.md is the read-only implementation source of truth; IDEA.md defines product WHAT only.
- SPEC.md may add a technical contract for an IDEA.md feature AI.md does not define; it must not loosen the baseline unless the project explicitly specifies an override.
- Do one coherent task at a time; check requirements every 3–5 changes and do not report completion while required checks remain pending.
- Treat spec contradictions as template issues; do not silently “improve” the spec.
- Keep schema startup in four ordered phases: create tables, add missing columns, run data/key/hash rewrites, then create indexes/views/triggers; test empty and previous-release shapes.
- Re-read the live AI.md after it changes during a task; rule summaries never override it.
- In project documentation and user-facing text, use “local platform” and “remote machine”; do not use “host” to mean a machine, except for the term “Docker host” or a managed/virtualization machine named by AI.md or IDEA.md. Technical HTTP-header, config-field, URL-component, and documentation-hosting uses are allowed.
- If AI.md changes or is newer than `.claude/rules/`, refresh all rule summaries against the current PARTs before relying on them.
- Restore ownership of host-mounted files written by containers before cleanup. Preserve run directories marked `KEEP_FOR_REVIEW`; prune other stale runs only after checking for active processes or containers.

For complete details, see AI.md PART 0, 1, 33.
