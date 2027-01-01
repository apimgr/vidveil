---
trigger: always_on
description: "Project Rules (PART 2, 3, 4)"
---

# Project Rules (PART 2, 3, 4)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

<!-- Refreshed against AI.md SHA-256 9ea151a9efc5e657db68885e5860faeadd3412b82b51b0c4fa3eac1e66b4b777 on 2026-12-31. -->

## CRITICAL - NEVER DO
- Add code dependencies blocked by the default license scanner without the documented IDEA.md exception and compatibility review; attribution alone is not permission.
- Hardcode project names, organizations, machine-specific values, or runtime paths.
- Put runtime data or generated binaries in the checkout, or Docker files/compose files in forbidden locations.
- Use `github.com/mattn/go-sqlite3`; the Go SQLite driver is `modernc.org/sqlite`.

## CRITICAL - ALWAYS DO
- Keep project files and source under the AI.md-defined project root and prescribed `src/`, `docker/`, and runtime paths.
- Resolve project variables from IDEA.md first, then the documented remote/path fallbacks.
- Maintainer name defaults to `{project_org}`; leave maintainer email unset and omit it wherever the project has no configured value.
- Use lowercase, snake_case Go filenames and singular package directories, honoring documented exceptions.
- Name project-level documentation in the root and `.github/` with uppercase `.md` filenames; use lowercase, hyphenated `.md` names under `docs/` and `.claude/`.
- Support Linux, macOS, Windows, and FreeBSD on amd64 and arm64.
- Keep the service single-instance; one selected remote database may be libSQL, PostgreSQL, MySQL/MariaDB, or MSSQL.
- Include the prescribed pure-Go remote SQL drivers and their license notices: pgx for PostgreSQL, go-sql-driver/mysql for MySQL/MariaDB, and go-mssqldb for MSSQL.
- Record origin, terms, attribution, and per-record provenance for bundled licensed third-party works. Owner-supplied copied or exported web content, test fixtures, and sample data need no provenance, permission check, ownership question, or `source` key.
- Embed the whole `src/data/` tree, including JSON, text, Markdown, man pages, CSV, YAML, and other non-executable data files.
- Set `mkdocs.yml` `site_url`, the README docs badge, public footer link, and generated systemd `Documentation=` line to the same canonical docs URL that answers; omit optional links only when no canonical destination is available.
- Keep generated local binaries and release outputs outside the checkout under `$PROJECT_TMP_DIR/go/{bin,release}/`.

## KEY RULES
- `AI.md` describes implementation; `IDEA.md` describes product intent; preserve this boundary.
- Keep `IDEA.md` to exactly `## Project description`, `## Project variables`, and `## Business logic`, in that order. Treat `AI.md` as read-only and correct conflicts in `IDEA.md`.
- Keep `IDEA.md` to user-visible behavior, product constraints, roles, data meaning/sensitivity, trust boundaries, threats, and exceptions; implementation details and data schemas belong in `AI.md` or `SPEC.md`.
- List only project-defined routes in IDEA.md `### API routes` and `### Page routes`; AI.md owns template routes. Keep each project route's method and contract summary accurate.
- Root runtime `config/`, `data/`, `logs/`, temp/output directories, `.env` files, and a root Dockerfile/compose file are forbidden.
- Persistent server runtime state is stored in the database area's `server_state` table; it is not a schema-version table.
- Platform paths and privilege behavior must follow PART 4 for the target OS.
- Resolve project temp data under `${TMPDIR:-$HOME/.local/tmp}/{project_org}/{internal_name}/`; use `runs/{run-id}/` for disposable work.
- In project documentation and user-facing text, use “local platform” and “remote machine”; do not use “host” to mean a machine, except for the term “Docker host” or a managed/virtualization machine named by AI.md or IDEA.md. Technical HTTP-header, config-field, URL-component, and documentation-hosting uses are allowed.
- Reviewed against the current AI.md revision; its applicable PART 2, 3, and 4 requirements remain authoritative wherever this summary is brief.

For complete details, see AI.md PART 2, 3, 4.
