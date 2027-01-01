# Contributing

## Getting Started

1. Fork the repository
2. Create a feature branch
3. Make your changes using the supported containerized workflow
4. Run the relevant checks:
   - `make build` for debug server and CLI binaries across all 8 OS/architecture pairs
   - `make test` for unit tests
   - `./tests/run_tests.sh` for containerized integration tests
5. Submit a pull request

Translation updates follow the [translator guide](../translating.md).

## CI/CD providers

The repository includes workflows for all five providers required by AI.md:
GitHub Actions (`.github/workflows/`), GitLab CI (`.gitlab-ci.yml`), Gitea
Actions (`.gitea/workflows/`), Forgejo Actions (`.forgejo/workflows/`), and
Jenkins (`Jenkinsfile`). Only the provider configured for a repository or mirror runs
its workflow. CI commands are explicit and do not call Makefile targets.

### GitLab scheduled pipelines

GitLab schedules are configured in Project → Build → Pipeline schedules. The
daily **Devel Build** schedule targets `main` at 03:00 UTC and sets
`SCHEDULE_TARGET=binary`; the daily **Devel Image Build** schedule targets
`main` at 04:00 UTC and sets `SCHEDULE_TARGET=image`.
The quarterly **Database Compatibility** schedule targets `main` at 06:00 UTC
on January 1, April 1, July 1, and October 1, and sets
`SCHEDULE_TARGET=database`. These values keep each scheduled job separate.

## Code Style

- Follow Go conventions
- Comments above code, not inline
- Run `gofmt` before committing
- Keep docs aligned with implemented behavior and current paths/URLs

## Dependency Licenses

Use `scripts/generate-licenses.sh` to review a temporary CSV report for shipped
Go dependencies under `src/`; it does not modify `LICENSE.md`. Review dependency
versions, SPDX identifiers, and copyright notices, then update `LICENSE.md`
manually. Run `scripts/verify-licenses.sh` in the maintained Go toolchain to
check for incompatible copyleft licenses and generate temporary license notices.
Both scripts remove their saved reports when they exit.

## Pull Requests

- Clear description
- Reference any related issues
- Include tests for new features
- Do not introduce local-machine-only build or test steps; use the existing Makefile and test scripts
