# Development Guide

VidVeil is a Go server with the companion `vidveil-cli`. Use Docker and the
repository Makefile for builds and Go commands; do not run Go tools or project
binaries directly on the local machine. CI uses explicit commands and does
not invoke Makefile targets.

## Prerequisites

- Docker with BuildKit/buildx support
- GNU Make
- Incus for the optional systemd and OpenRC integration suite

## Build and test

```bash
make build     # Build server and CLI for all eight OS/architecture targets
make test      # Run lint/security checks, Go tests with coverage, and basic integration checks
make docker    # Build and check the local container image
```
`make build` writes the eight platform binaries to
`${TMPDIR:-$HOME/.local/tmp}/apimgr/vidveil/go/bin/`. Build, test, and E2E
commands share the `go/mod` module cache and `go/build` build cache under that
stable project temp root. Disposable test data and coverage output live under
unique `runs/` children and are removed when each run ends. Use
`./tests/run_tests.sh` for the Docker-only basic integration tier. Run
`./tests/incus.sh [systemd|openrc|all]` when checking full service integration.
The browser suite `./tests/e2e.sh` is on demand for frontend changes, beta
testing, and release review; it is not part of `make test`.
Run `./tests/database_compatibility.sh` manually after database driver, schema,
or date/time mapping changes. It requires reachable databases through
`VIDVEIL_COMPAT_LIBSQL_URL`, `VIDVEIL_COMPAT_POSTGRES_URL`,
`VIDVEIL_COMPAT_MYSQL_URL`, and `VIDVEIL_COMPAT_MSSQL_URL`; use
`VIDVEIL_COMPAT_LIBSQL_TOKEN` when the libSQL service requires a token. Weekly
scheduled CI uses the same protected connection variables.

## Run locally for development

`make build` creates debug binaries for all supported platforms under
`${TMPDIR:-$HOME/.local/tmp}/apimgr/vidveil/go/bin/`. Run the server inside a disposable container or through the
project's integration scripts; do not execute the binary on the local machine.
Configuration, database, cache, and log paths are described in the
[configuration guide](configuration.md).

## Source layout

```text
src/app/       startup and application composition
src/client/    companion CLI and optional GUI
src/common/    shared API, i18n, theme, and terminal packages
src/config/    configuration loading and validation
src/server/    HTTP routes, services, templates, and static assets
src/swagger/   generated OpenAPI artifacts
docker/        container definitions and compose files
tests/         Docker, Incus, and browser test suites
docs/          ReadTheDocs documentation
```

See [Architecture](development/architecture.md) for request flow,
[Building](development/building.md) for targets and test tiers, and
[Contributing](development/contributing.md) for change and review guidance.

## Contribution expectations

1. Read `AI.md` and `IDEA.md` before changing behavior.
2. Keep server-rendered pages usable without JavaScript and update their
   translations and documentation when behavior changes.
3. Follow the repository's Go formatting and project rules; add or update
   tests for implementation changes.
4. Run the relevant Makefile and test-script checks before submitting a pull
   request. Do not use Makefile targets in CI workflows.
5. Keep commits focused and describe every changed file in `.git/COMMIT_MESS`.

See [Translating](translating.md) for locale updates and the [CLI
reference](cli.md) for operator and client commands.
