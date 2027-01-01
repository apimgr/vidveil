# ============================================
# LOCAL DEVELOPMENT ONLY - NOT FOR CI/CD
# CI/CD pipelines MUST use explicit commands
# ============================================

# PROJECT_NAME and PROJECT_ORG: IDEA.md first, then the Git remote, then the project path.
PROJECT_NAME := $(shell value=$$(sed -n 's/^project_name:[[:space:]]*//p' IDEA.md 2>/dev/null | head -n1 | tr -d '[:space:]'); if [ -n "$$value" ]; then printf '%s' "$$value"; else remote=$$(git remote get-url origin 2>/dev/null || true); if [ -n "$$remote" ]; then printf '%s\n' "$$remote" | sed -E 's|.*/([^/]+)(\.git)?$$|\1|'; else basename "$$(pwd)"; fi; fi)
PROJECT_ORG := $(shell value=$$(sed -n 's/^project_org:[[:space:]]*//p' IDEA.md 2>/dev/null | head -n1 | tr -d '[:space:]'); if [ -n "$$value" ]; then printf '%s' "$$value"; else remote=$$(git remote get-url origin 2>/dev/null || true); if [ -n "$$remote" ]; then printf '%s\n' "$$remote" | sed -E 's|.*[:/]([^/:]+)/[^/:]+(\.git)?$$|\1|'; else basename "$$(dirname "$$(pwd)")"; fi; fi)

# Frozen on-disk identity — read from IDEA.md (never re-derived; may differ from
# PROJECT_NAME after a project rename), falls back to PROJECT_NAME on first run
INTERNAL_NAME := $(shell grep -E '^internal_name:[[:space:]]*.+$$' IDEA.md 2>/dev/null | sed -E 's/^internal_name:[[:space:]]*//' | tr -d '[:space:]')
ifeq ($(INTERNAL_NAME),)
INTERNAL_NAME := $(PROJECT_NAME)
endif

# Local version precedence: explicit VERSION environment override > non-empty release.txt > short Git commit id > UTC build time outside Git.
VERSION ?= $(shell value="$$(tr -d '[:space:]' < release.txt 2>/dev/null)"; if [ -n "$$value" ]; then printf '%s' "$$value"; else git rev-parse --short=7 HEAD 2>/dev/null || date -u +%Y%m%d%H%M; fi)

# Build info — BUILD_EPOCH is the single captured time source (AI.md PART 25)
# Unix build timestamp (seconds, UTC) — embedded via -ldflags; BuildDate is derived from it at process start
BUILD_EPOCH := $(shell date -u +%s)
# Derived from BUILD_EPOCH — used only for Docker OCI labels, never an ldflag
BUILD_DATE  := $(shell date -u -d @$(BUILD_EPOCH) +"%Y-%m-%dT%H:%M:%SZ")
COMMIT_ID   := $(shell git rev-parse --short=7 HEAD 2>/dev/null || echo "N/A")

# Official site URL (OPTIONAL — never guess or assume)
# Sources in priority order: site.txt → OFFICIAL_SITE env → empty
OFFICIAL_SITE := $(shell [ -f site.txt ] && cat site.txt || echo "$${OFFICIAL_SITE:-}")

# Production go build flags (AI.md PART 25; debug builds preserve source paths)

# Linker flags to embed build info into server binary (AI.md PART 7/25)
# BuildDate is NOT embedded - it is derived from BuildEpoch at process start
LDFLAGS := -s -w \
	-X 'main.Version=$(VERSION)' \
	-X 'main.CommitID=$(COMMIT_ID)' \
	-X 'main.BuildEpoch=$(BUILD_EPOCH)' \
	-X 'main.OfficialSite=$(OFFICIAL_SITE)'

# Linker flags for CLI client binary (AI.md PART 8/25)
# BuildDate is NOT embedded - it is derived from BuildEpoch at process start
CLI_LDFLAGS := -s -w \
	-X 'main.ProjectName=$(PROJECT_NAME)' \
	-X 'main.Version=$(VERSION)' \
	-X 'main.CommitID=$(COMMIT_ID)' \
	-X 'main.BuildEpoch=$(BUILD_EPOCH)' \
	-X 'main.OfficialSite=$(OFFICIAL_SITE)'

# Debug builds preserve source paths and disable optimization/inlining.
DEBUG_LDFLAGS := \
	-X 'main.Version=$(VERSION)' \
	-X 'main.CommitID=$(COMMIT_ID)' \
	-X 'main.BuildEpoch=$(BUILD_EPOCH)' \
	-X 'main.OfficialSite=$(OFFICIAL_SITE)'
DEBUG_CLI_LDFLAGS := \
	-X 'main.ProjectName=$(PROJECT_NAME)' \
	-X 'main.Version=$(VERSION)' \
	-X 'main.CommitID=$(COMMIT_ID)' \
	-X 'main.BuildEpoch=$(BUILD_EPOCH)' \
	-X 'main.OfficialSite=$(OFFICIAL_SITE)'
DEBUG_GCFLAGS := all=-N -l

# Stable project-scoped temp root and shared Go caches.
TMPDIR_ABS := $(abspath $(TMPDIR))
ifneq ($(filter $(CURDIR) $(CURDIR)/%,$(TMPDIR_ABS)),)
TMP_ROOT ?= $(HOME)/.local/tmp
else
TMP_ROOT ?= $(if $(TMPDIR),$(TMPDIR),$(HOME)/.local/tmp)
endif
PROJECT_TMP_DIR ?= $(TMP_ROOT)/$(PROJECT_ORG)/$(INTERNAL_NAME)
BINDIR := $(PROJECT_TMP_DIR)/go/bin
RELDIR := $(PROJECT_TMP_DIR)/go/release
GO_CACHE ?= $(PROJECT_TMP_DIR)/go/mod
GO_BUILD ?= $(PROJECT_TMP_DIR)/go/build
BINDIR_IN_CONTAINER := $(BINDIR)
RELDIR_IN_CONTAINER := $(RELDIR)

# Build targets — all 8 platforms (space-separated for for-loop)
PLATFORMS ?= linux/amd64,linux/arm64,darwin/amd64,darwin/arm64,windows/amd64,windows/arm64,freebsd/amd64,freebsd/arm64

# Registry for Docker target
REGISTRY ?= ghcr.io/$(PROJECT_ORG)/$(PROJECT_NAME)
PLATFORM_REPO_URL := https://github.com/$(PROJECT_ORG)/$(PROJECT_NAME)
DOCS_URL ?= https://vidveil.readthedocs.io/

# Resource limits for build containers (AI.md PART 25)
DOCKER_MEM  ?= 8g
DOCKER_CPUS ?= 2
DOCKER_CPU_SHARES ?= 256
DOCKER_TIMEOUT ?= 3600

# Internal: base docker run options without the image.
# GO_DOCKER (below) is the standard single-command form for simple Go commands.
# GO_DOCKER_RUN is used when extra -e or -v flags must appear before the image name
# (e.g. cross-compile with -e GOOS/-e GOARCH).
GO_DOCKER_RUN = timeout -k 30 $(DOCKER_TIMEOUT) docker run --rm --no-healthcheck \
	--name $(PROJECT_NAME)-$$(head -c6 /dev/urandom | od -An -tx1 | tr -d ' \n' | cut -c1-8) \
	--label owner=$(PROJECT_NAME) --label deadline=$$(( $$(date +%s) + $(DOCKER_TIMEOUT) + 60 )) --label run=$(RUN_ID) \
	--memory=$(DOCKER_MEM) --cpus=$(DOCKER_CPUS) --cpu-shares=$(DOCKER_CPU_SHARES) \
	--user $$(id -u):$$(id -g) \
	-v "$(PWD):/app" \
	-v "$(PROJECT_TMP_DIR):$(PROJECT_TMP_DIR)" \
	-v "$(GO_CACHE):/usr/local/share/go/pkg/mod" \
	-v "$(GO_BUILD):/usr/local/share/go/cache" \
	-v "$$RUN_DIR:$$RUN_DIR" \
	-w /app \
	-e CGO_ENABLED=0 \
	-e PROJECT_TMP_DIR=$(PROJECT_TMP_DIR) \
	-e RUN_DIR=$$RUN_DIR \
	-e TMPDIR=$$RUN_DIR \
	-e GOMODCACHE=/usr/local/share/go/pkg/mod \
	-e GOCACHE=/usr/local/share/go/cache \
	-e GOFLAGS=-buildvcs=false

# Standard Go Docker command (per AI.md PART 25 — includes image for simple go commands)
GO_DOCKER = $(GO_DOCKER_RUN) casjaysdev/go:latest

.DEFAULT_GOAL := help
RUN_ID ?= $(shell head -c6 /dev/urandom | od -An -tx1 | tr -d ' \\n' | cut -c1-8)
.PHONY: build test lint release docker clean help

# =============================================================================
# CLEAN — Remove build artifacts (AI.md PART 25)
# =============================================================================
clean:
	@for dir in "$(PROJECT_TMP_DIR)/go/bin" "$(PROJECT_TMP_DIR)/go/release"; do \
		if [ -d "$$dir" ]; then rm -r -- "$$dir"; fi; \
	done

# =============================================================================
# BUILD — Compile local server/CLI binaries and all 8 platform pairs via Docker (AI.md PART 25)
# =============================================================================
build: clean
	@mkdir -p "$(BINDIR)" "$(GO_CACHE)" "$(GO_BUILD)" "$(PROJECT_TMP_DIR)/runs" || exit; \
	set -eu; \
	RUN_DIR=$$(mktemp -d "$(PROJECT_TMP_DIR)/runs/$(INTERNAL_NAME)-XXXXXX"); \
	trap 'if [ -f "$$RUN_DIR/KEEP_FOR_REVIEW" ]; then echo "Keeping failed API snapshot candidates in $$RUN_DIR"; else rm -r -- "$$RUN_DIR"; fi' EXIT; \
	echo "Building debug binaries, version $(VERSION)..."; \
	$(GO_DOCKER_RUN) -e BUILD_LDFLAGS="$(DEBUG_LDFLAGS)" -e CLI_LDFLAGS="$(DEBUG_CLI_LDFLAGS)" -e BUILD_GCFLAGS="$(DEBUG_GCFLAGS)" casjaysdev/go:latest sh -c 'set -eu; go mod tidy; go mod download; go run ./src/specgen --check --output-dir "$$RUN_DIR/generated-api"; \
		GOOS=$$(go env GOOS) GOARCH=$$(go env GOARCH) go build -buildvcs=false -gcflags "$$BUILD_GCFLAGS" -ldflags "$$BUILD_LDFLAGS" -o $(BINDIR_IN_CONTAINER)/$(PROJECT_NAME) ./src; \
		if [ -d src/client ]; then GOOS=$$(go env GOOS) GOARCH=$$(go env GOARCH) go build -buildvcs=false -gcflags "$$BUILD_GCFLAGS" -ldflags "$$CLI_LDFLAGS" -o $(BINDIR_IN_CONTAINER)/$(PROJECT_NAME)-cli ./src/client; fi; \
		for platform in $$(echo "$(PLATFORMS)" | tr "," " "); do OS=$${platform%/*}; ARCH=$${platform#*/}; EXT=""; \
			if [ "$$OS" = windows ]; then EXT=.exe; fi; \
			GOOS=$$OS GOARCH=$$ARCH go build -buildvcs=false -gcflags "$$BUILD_GCFLAGS" -ldflags "$$BUILD_LDFLAGS" -o $(BINDIR_IN_CONTAINER)/$(PROJECT_NAME)-$$OS-$$ARCH$$EXT ./src; \
			if [ -d src/client ]; then GOOS=$$OS GOARCH=$$ARCH go build -buildvcs=false -gcflags "$$BUILD_GCFLAGS" -ldflags "$$CLI_LDFLAGS" -o $(BINDIR_IN_CONTAINER)/$(PROJECT_NAME)-cli-$$OS-$$ARCH$$EXT ./src/client; fi; \
		done'; \
	echo "Build complete: $(BINDIR)/"

# =============================================================================
# RELEASE — Production binaries, source archive and checksums; CI owns publishing
# =============================================================================
release:
	@mkdir -p "$(GO_CACHE)" "$(GO_BUILD)" "$(PROJECT_TMP_DIR)/runs" || exit; \
	set -eu; \
	if [ -d "$(RELDIR)" ]; then rm -r -- "$(RELDIR)"; fi; \
	mkdir -p "$(RELDIR)"; \
	RUN_DIR=$$(mktemp -d "$(PROJECT_TMP_DIR)/runs/$(INTERNAL_NAME)-XXXXXX"); \
	trap 'if [ -f "$$RUN_DIR/KEEP_FOR_REVIEW" ]; then echo "Keeping failed API snapshot candidates in $$RUN_DIR"; else rm -r -- "$$RUN_DIR"; fi' EXIT; \
	echo "Building production binaries, version $(VERSION)..."; \
	$(GO_DOCKER_RUN) -e BUILD_LDFLAGS="$(LDFLAGS)" -e CLI_LDFLAGS="$(CLI_LDFLAGS)" casjaysdev/go:latest sh -c 'set -eu; go mod tidy; go mod download; go run ./src/specgen --check --output-dir "$$RUN_DIR/generated-api"; \
		for platform in $$(echo "$(PLATFORMS)" | tr "," " "); do OS=$${platform%/*}; ARCH=$${platform#*/}; EXT=""; \
			if [ "$$OS" = windows ]; then EXT=.exe; fi; \
			GOOS=$$OS GOARCH=$$ARCH go build -buildvcs=false -trimpath -ldflags "$$BUILD_LDFLAGS" -o $(RELDIR_IN_CONTAINER)/$(PROJECT_NAME)-$$OS-$$ARCH$$EXT ./src; \
			if [ -d src/client ]; then GOOS=$$OS GOARCH=$$ARCH go build -buildvcs=false -trimpath -ldflags "$$CLI_LDFLAGS" -o $(RELDIR_IN_CONTAINER)/$(PROJECT_NAME)-cli-$$OS-$$ARCH$$EXT ./src/client; fi; \
		done'; \
	echo "$(VERSION)" > "$(RELDIR)/version.txt"; \
	tar --exclude='.git' --exclude='.github' --exclude='.gitea' --exclude='.forgejo' --exclude='.ci-tmp' \
		--exclude='.claude/settings.local.json' --exclude='.cursor/settings.json' \
		--exclude='.windsurf/settings.json' --exclude='CLAUDE.local.md' \
		--exclude='binaries' --exclude='releases' \
		--exclude='*.tar.gz' \
		-C "$(PWD)" -czf "$(RELDIR)/$(PROJECT_NAME)-$(VERSION)-source.tar.gz" .; \
	(cd "$(RELDIR)" && FILES="$$(ls -1 | LC_ALL=C sort | sed '/^sha256\.txt$$/d; /^sha512\.txt$$/d')" && sha256sum $$FILES > sha256.txt && sha512sum $$FILES > sha512.txt); \
	echo "Release build complete: $(RELDIR)/"

# =============================================================================
# DOCKER — Build the local platform's container image; CI/CD publishes images
# =============================================================================
docker:
	@echo "Building Docker image $(VERSION)..."
	@docker buildx version > /dev/null 2>&1 || (echo "docker buildx required" && exit 1)
	@docker buildx create --name multiarch-builder --use 2>/dev/null || \
		docker buildx use multiarch-builder
	@timeout -k 30 $(DOCKER_TIMEOUT) docker buildx build \
		-f docker/Dockerfile \
		--load \
		--build-arg VERSION="$(VERSION)" \
		--build-arg BUILD_EPOCH="$(BUILD_EPOCH)" \
		--build-arg BUILD_DATE="$(BUILD_DATE)" \
		--build-arg COMMIT_ID="$(COMMIT_ID)" \
		--build-arg OFFICIAL_SITE="$(OFFICIAL_SITE)" \
		--label "maintainer=$(PROJECT_ORG)" \
		--label "org.opencontainers.image.vendor=$(PROJECT_ORG)" \
		--label "org.opencontainers.image.authors=$(PROJECT_ORG)" \
		--label "org.opencontainers.image.title=$(PROJECT_NAME)" \
		--label "org.opencontainers.image.base.name=$(PROJECT_NAME)" \
		--label "org.opencontainers.image.description=$(PROJECT_NAME) - privacy-respecting meta search engine for adult video content" \
		--label "org.opencontainers.image.licenses=GPL-3.0-or-later" \
		--label "org.opencontainers.image.created=$(BUILD_DATE)" \
		--label "org.opencontainers.image.version=$(VERSION)" \
		--label "org.opencontainers.image.schema-version=$(VERSION)" \
		--label "org.opencontainers.image.revision=$(COMMIT_ID)" \
		--label "org.opencontainers.image.url=$(PLATFORM_REPO_URL)" \
		--label "org.opencontainers.image.source=$(PLATFORM_REPO_URL)" \
		--label "org.opencontainers.image.documentation=$(DOCS_URL)" \
		--label "org.opencontainers.image.vcs-type=Git" \
		--label "com.github.containers.toolbox=false" \
		--annotation "maintainer=$(PROJECT_ORG)" \
		--annotation "org.opencontainers.image.title=$(PROJECT_NAME)" \
		--annotation "org.opencontainers.image.vendor=$(PROJECT_ORG)" \
		--annotation "org.opencontainers.image.authors=$(PROJECT_ORG)" \
		--annotation "org.opencontainers.image.base.name=$(PROJECT_NAME)" \
		--annotation "org.opencontainers.image.description=$(PROJECT_NAME) - privacy-respecting meta search engine for adult video content" \
		--annotation "org.opencontainers.image.schema-version=$(VERSION)" \
		--annotation "org.opencontainers.image.vcs-type=Git" \
		--annotation "com.github.containers.toolbox=false" \
		--annotation "org.opencontainers.image.licenses=GPL-3.0-or-later" \
		--annotation "org.opencontainers.image.created=$(BUILD_DATE)" \
		--annotation "org.opencontainers.image.version=$(VERSION)" \
		--annotation "org.opencontainers.image.revision=$(COMMIT_ID)" \
		--annotation "org.opencontainers.image.url=$(PLATFORM_REPO_URL)" \
		--annotation "org.opencontainers.image.source=$(PLATFORM_REPO_URL)" \
		--annotation "org.opencontainers.image.documentation=$(DOCS_URL)" \
		-t $(REGISTRY):$(VERSION) \
		-t $(REGISTRY):latest \
		.
	@set -eu; \
		image="$(REGISTRY):$(VERSION)"; \
		suffix=$$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n'); \
		container="$(PROJECT_NAME)-$$suffix"; \
		deadline=$$(( $$(date +%s) + $(DOCKER_TIMEOUT) + 60 )); \
		created=false; \
		cleanup_image_check() { \
			status=$$?; \
			if [ "$$created" = true ] || [ "$$(docker inspect --format '{{ index .Config.Labels "vidveil.image-check" }}' "$$container" 2>/dev/null || true)" = "$$suffix" ]; then \
				if [ "$$status" -ne 0 ]; then \
					echo "Docker image check logs (last 100 lines):" >&2; \
					docker logs --tail 100 "$$container" 2>&1 | sed -E -e 's/((Admin )?[Tt]oken[^:]*: ).*/\1xxxxx/' -e 's/(Bearer[[:space:]]+)[^[:space:]]+/\1xxxxx/Ig' -e 's/((token|password|secret)[=:][[:space:]]*)[^[:space:],"]+/\1xxxxx/Ig' -e 's/(adm|own)_[A-Za-z0-9]+/xxxxx/g' >&2 || true; \
				fi; \
				docker stop "$$container" >/dev/null 2>&1 || true; \
				docker rm -v "$$container" >/dev/null 2>&1 || true; \
			fi; \
			return "$$status"; \
		}; \
		trap cleanup_image_check EXIT; \
		trap 'exit 130' INT; \
		trap 'exit 143' TERM; \
		if docker container inspect "$$container" >/dev/null 2>&1; then echo "ERROR: refusing to replace existing container $$container" >&2; exit 73; fi; \
		if ! command -v jq >/dev/null 2>&1; then echo "ERROR: jq is required to validate image health" >&2; exit 69; fi; \
		timeout -k 30 $(DOCKER_TIMEOUT) docker run --rm --no-healthcheck --name "$(PROJECT_NAME)-$$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')" --label "owner=$(PROJECT_NAME)" --label "deadline=$$deadline" --label "run=$(RUN_ID)" --memory=$(DOCKER_MEM) --cpus=$(DOCKER_CPUS) --cpu-shares=$(DOCKER_CPU_SHARES) --entrypoint sh "$$image" -c 'for c in bash curl tor i2pd tini; do command -v "$$c" || exit 1; done'; \
		timeout -k 30 $(DOCKER_TIMEOUT) docker run -d --rm --no-healthcheck --name "$$container" --label "owner=$(PROJECT_NAME)" --label "deadline=$$deadline" --label "run=$(RUN_ID)" --label "vidveil.image-check=$$suffix" --memory=$(DOCKER_MEM) --cpus=$(DOCKER_CPUS) --cpu-shares=$(DOCKER_CPU_SHARES) "$$image" >/dev/null; \
		created=true; \
		outbound=false; \
		for url in https://check.torproject.org/ https://example.com/; do \
			if timeout -k 5 10 docker exec "$$container" curl -q -LSsf --connect-timeout 3 --max-time 5 "$$url" -o /dev/null >/dev/null 2>&1; then outbound=true; break; fi; \
		done; \
		wait_seconds=180; \
		health_ready=false; \
		health_json=""; \
		while [ "$$wait_seconds" -gt 0 ]; do \
			health_json=$$(timeout -k 5 15 docker exec "$$container" curl -q -LSs --max-time 10 -H 'Accept: application/json' http://localhost/api/v1/server/healthz 2>/dev/null || true); \
			health_ready=$$(printf '%s\n' "$$health_json" | jq -e '.status == "healthy" and .features.tor.enabled == true and .features.tor.status == "healthy" and .checks.tor == "ok" and .features.i2p.enabled == true and .features.i2p.status == "healthy" and .checks.i2p == "ok" and all(.checks[]; . == "ok")' >/dev/null 2>&1 && echo true || echo false); \
			if [ "$$health_ready" = true ]; then break; fi; \
			if printf '%s\n' "$$health_json" | tests/health_contract.sh expected-dataset-degraded >/dev/null 2>&1; then break; fi; \
			if [ "$$outbound" = false ]; then break; fi; \
			sleep 5; wait_seconds=$$((wait_seconds - 5)); \
		done; \
		if [ "$$health_ready" = true ]; then \
			printf '%s\n' "$$health_json" | tests/health_contract.sh full; \
		elif printf '%s\n' "$$health_json" | jq -e '.status == "degraded" and ((.checks.cve_nvd == "error" or .checks.cve_nvd == "degraded") or (.checks.blocklist_firehol_level1 == "error" or .checks.blocklist_firehol_level1 == "degraded"))' >/dev/null 2>&1; then \
			printf '%s\n' "$$health_json" | tests/health_contract.sh expected-dataset-degraded; \
		elif [ "$$outbound" = false ] && [ "$${REQUIRE_OVERLAY:-0}" != 1 ]; then \
			if ! printf '%s\n' "$$health_json" | jq -e '.features.tor.enabled == true and .features.i2p.enabled == true' >/dev/null 2>&1; then echo "ERROR: shipped image did not enable its required Tor and I2P providers" >&2; printf '%s\n' "$$health_json" | tests/health_contract.sh full; exit 1; fi; \
			printf '%s\n' "$$health_json" | tests/health_contract.sh overlay-skip; \
		elif [ "$${REQUIRE_OVERLAY:-0}" = 1 ]; then \
			echo "ERROR: required overlay health did not become fully healthy before timeout" >&2; printf '%s\n' "$$health_json" | tests/health_contract.sh full; exit 1; \
		else \
			echo "ERROR: shipped image health did not become fully healthy before timeout" >&2; printf '%s\n' "$$health_json" | tests/health_contract.sh full; exit 1; \
		fi
	@echo "Docker build complete: $(REGISTRY):$(VERSION)"

# =============================================================================
# LINT — Static analysis and shell checks without running tests (AI.md PART 25)
# =============================================================================
lint:
	@mkdir -p "$(GO_CACHE)" "$(GO_BUILD)" "$(PROJECT_TMP_DIR)/runs" || exit; \
	set -eu; \
	RUN_DIR=$$(mktemp -d "$(PROJECT_TMP_DIR)/runs/$(INTERNAL_NAME)-XXXXXX"); \
	trap 'rm -r -- "$$RUN_DIR"' EXIT; \
	$(GO_DOCKER_RUN) casjaysdev/go:latest sh -c 'set -eu; go mod download; go vet ./...; staticcheck ./...; if ls tests/*.sh >/dev/null 2>&1; then shellcheck tests/*.sh; shfmt -d -i 2 -ci tests/*.sh; fi'

# =============================================================================
# TEST — Run unit tests with coverage enforcement (AI.md PART 25, 29)
# Coverage minimum: 60% (AI.md PART 25 default floor, IDEA.md coverage_minimum).
# Coverage output goes to a disposable project-scoped run directory.
# One bounded toolchain container runs checks and coverage together.
# =============================================================================
test:
	@mkdir -p "$(GO_CACHE)" "$(GO_BUILD)" "$(PROJECT_TMP_DIR)/runs" || exit; \
	set -eu; \
	RUN_DIR=$$(mktemp -d "$(PROJECT_TMP_DIR)/runs/$(INTERNAL_NAME)-XXXXXX"); \
	trap 'if [ -f "$$RUN_DIR/KEEP_FOR_REVIEW" ]; then echo "Keeping failed API snapshot candidates in $$RUN_DIR"; else rm -r -- "$$RUN_DIR"; fi' EXIT; \
	echo "Running tests with coverage..."; \
	$(GO_DOCKER_RUN) casjaysdev/go:latest sh -c 'set -eu; go mod download; go run ./src/specgen --check --output-dir "$$RUN_DIR/generated-api"; go vet ./...; staticcheck ./...; GOMEMLIMIT=4GiB govulncheck ./...; shellcheck tests/*.sh; shfmt -d -i 2 -ci tests/*.sh; \
		COVDIR="$$RUN_DIR/coverage"; \
		mkdir -p "$$COVDIR/data"; \
		TMPDIR="$$RUN_DIR" go test -cover ./... -args -test.gocoverdir="$$COVDIR/data"; \
		go tool covdata textfmt -i="$$COVDIR/data" -o="$$COVDIR/coverage.out"; \
		COVERAGE=$$(go tool cover -func="$$COVDIR/coverage.out" | awk '\''/^total:/ {gsub("%", "", $$3); print $$3}'\''); \
		awk -v coverage="$$COVERAGE" '\''BEGIN { if (coverage < 60) { printf "coverage %.1f%% is below the 60%% minimum\\n", coverage; exit 1 } }'\''; \
		printf "Coverage: %s%%\\n" "$$COVERAGE"'; \
	sh tests/test_log_redaction.sh; \
	./tests/run_tests.sh

# =============================================================================
# HELP — List the seven supported Makefile targets
# =============================================================================
help:
	@printf '%s\n' \
		'build   Build debug server and CLI binaries for all 8 platforms' \
		'test    Run lint, vulnerability, unit and binary checks' \
		'lint    Run static analysis and shell checks without tests' \
		'release Build production binaries, source archive and checksums locally' \
		'docker  Build and check the local platform container image' \
		'clean   Remove build and release artifacts' \
		'help    List these targets'
