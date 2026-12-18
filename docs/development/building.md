# Building

## Requirements

- Docker
- Make
- Docker for builds and unit tests
- Docker for the basic integration test tier
- Incus (optional) for systemd and OpenRC integration tests

VidVeil uses containerized Go builds. Do **not** run `go build` directly on the local machine.

## Build Commands

```bash
# Debug server and CLI binaries for all 8 OS/architecture pairs
make build

# Run lint, vulnerability, unit, coverage, log-redaction, and binary checks
make test

# Create local production artifacts and checksums (does not tag or publish)
make release

# Build and check the local-platform container image locally
make docker

# Remove binaries and release artifacts, or list supported targets
make clean
make help
```

## Test Commands

```bash
./tests/run_tests.sh
./tests/incus.sh [systemd|openrc|all]
./tests/docker.sh
./tests/e2e.sh
```

`run_tests.sh` is the Docker-only basic tier and never selects Incus.
`docker.sh` validates the server and CLI binaries in Alpine, checks content
negotiation, executes the generated completion scripts in
Bash, Zsh, Fish, PowerShell, and `pwsh`, checks that the installer rejects
unsupported release platforms, and checks Tor and I2P health in its application
container. Run `incus.sh` explicitly for the full
systemd and OpenRC service integration suite. When outbound network access is
unavailable, overlay bootstrap checks report `SKIP: no outbound network`; set
`REQUIRE_OVERLAY=1` to require both overlays to become healthy. The shipped
image is checked after `make docker` and in CI.
The Incus selector defaults to `all`; use `systemd` or `openrc` to run one
init-system suite. Set `E2E_TEST_FILTER=TestName` before `e2e.sh` to run a
matching browser test.

Incus commands use bounded timeouts: quick guest commands default to 60
seconds, package installation to 900 seconds, and each full remote test phase
to 3600 seconds. Incus operations have a separate 600-second timeout. Adjust
these with `INCUS_OP_TIMEOUT`, `INCUS_INSTALL_TIMEOUT`, `INCUS_RUN_TIMEOUT`,
and `INCUS_OPERATION_TIMEOUT`. Containers default to CPU priority 2; override
it with `INCUS_CPU_PRIORITY`.

`e2e.sh` is the headless-browser suite. Run it on demand after major frontend
work, before a release, or for beta testing. It is not part of `make test` or
the commit gate. It covers three tiers: server-rendered HTML, a browser with
JavaScript disabled, and a full browser with JavaScript enabled. The full
browser tier runs axe-core 4.13.0 against registered pages and the 404 page at
320, 768, and 1280 pixels in dark and light themes, including WCAG 2.1 AA
contrast checks. Violations report the rule, impact, help text, selector, and
failure summary. The pinned script and MPL-2.0 license are under
`tests/e2e/vendor/`; chromedp injects the script directly, without a Node
runtime.

Build, unit-test, integration-test, and E2E commands share the per-project Go
caches at `$PROJECT_TMP_DIR/go/mod/` and `$PROJECT_TMP_DIR/go/build/`, where
`PROJECT_TMP_DIR=${TMPDIR:-$HOME/.local/tmp}/apimgr/vidveil`. Local binaries
are written to `$PROJECT_TMP_DIR/go/bin/`; release artifacts go to
`$PROJECT_TMP_DIR/go/release/`. Disposable test data, coverage, logs, and E2E
artifacts use unique `$PROJECT_TMP_DIR/runs/{run-id}/` directories and are
removed when each run ends.

## Output Locations

- `make build` writes debug server and CLI binaries for all 8 supported OS/architecture pairs to `$PROJECT_TMP_DIR/go/bin/`
- `make release` writes local production artifacts and checksums to `$PROJECT_TMP_DIR/go/release/`; it does not tag or publish a release
- Docker assets live under `docker/`
