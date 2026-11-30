# =============================================================================
# Build Stage - Compile Go binary
# =============================================================================
FROM casjaysdev/go:latest AS builder

# Install git and bash (git: required for go mod download; bash: for build scripts)
RUN apk add --no-cache git bash

ARG TARGETARCH
ARG VERSION=dev
ARG BUILD_EPOCH
ARG COMMIT_ID
ARG OFFICIAL_SITE

WORKDIR /app

# Copy go.mod first for layer caching
COPY go.mod go.sum ./
RUN go mod download

# Copy source and build per AI.md PART 7
# BuildDate is NOT embedded - it is derived from BuildEpoch at process start
COPY . .
RUN set -eu; \
    PROJECT_ORG="$(sed -n 's/^project_org:[[:space:]]*//p' IDEA.md | head -n1)"; \
    INTERNAL_NAME="$(sed -n 's/^internal_name:[[:space:]]*//p' IDEA.md | head -n1)"; \
    PROJECT_TMP_DIR="${TMPDIR:-$HOME/.local/tmp}/$PROJECT_ORG/$INTERNAL_NAME"; \
    mkdir -p "$PROJECT_TMP_DIR/runs"; \
    RUN_DIR="$(mktemp -d "$PROJECT_TMP_DIR/runs/$INTERNAL_NAME-XXXXXX")"; \
    trap 'rm -r -- "$RUN_DIR"' EXIT; \
    go run ./src/specgen --check --output-dir "$RUN_DIR/generated-api"
RUN if [ -f site.txt ]; then OFFICIAL_SITE_VALUE="$(cat site.txt)"; else OFFICIAL_SITE_VALUE="${OFFICIAL_SITE:-}"; fi; \
    CGO_ENABLED=0 GOOS=linux GOARCH=${TARGETARCH} go build \
    -trimpath -buildvcs=false \
    -ldflags "-s -w -X 'main.Version=${VERSION}' -X 'main.CommitID=${COMMIT_ID}' -X 'main.BuildEpoch=${BUILD_EPOCH}' -X 'main.OfficialSite=${OFFICIAL_SITE_VALUE}'" \
    -o /app/binary/vidveil ./src

# =============================================================================
# Runtime Stage - Minimal Alpine image
# =============================================================================
FROM alpine:latest

# ARGs for build-time values (set by docker build --build-arg)
ARG VERSION=dev
ARG BUILD_DATE
ARG COMMIT_ID

# No LABEL blocks — all image metadata is applied as OCI annotations at build time.
# Pass --annotation flags to docker buildx build (Makefile docker target handles this).
# Annotations attach to the manifest index and are visible on multiarch pulls.
# LABEL applies only to per-platform layers and is invisible on multiarch pulls.
# See AI.md PART 26 → "Multi-Arch Image Annotations".

# Install required packages
# Upgrade first so preinstalled base-image packages (e.g. libcrypto3/openssl)
# pick up security fixes published after the alpine:latest image was last built.
# NOTE: Tor binary installed but NOT configured here - binary handles all Tor setup (see PART 31)
RUN apk upgrade --no-cache \
    && apk add --no-cache \
    git \
    curl \
    bash \
    tini \
    tor \
    i2pd \
    tzdata \
    ca-certificates

# NO directory creation - binary handles ALL setup based on env vars
# This allows users to override CONFIG_DIR, DATA_DIR, etc.
# Docker volume mounts auto-create mount points

# Copy binary from builder stage (multi-stage build)
COPY --from=builder /app/binary/vidveil /usr/local/bin/vidveil

# Copy BUILD-TIME overlay (entrypoint.sh) from docker/rootfs/ into image
# Note: This is docker/rootfs/ (build context), NOT runtime ./volumes/ mounts
COPY docker/rootfs/ /

# Copy Dockerfile to image (for reference and backup)
COPY docker/Dockerfile /root/Dockerfile

# Make all binaries/scripts in /usr/local/bin executable (755)
RUN chmod 755 /usr/local/bin/*

# Set environment
# Note: Tor available (binary installed) but server binary controls Tor startup (see PART 31)
# MODE is intentionally NOT set here (AI.md PART 26): the binary defaults to
# production; compose files set MODE explicitly (production/development).
ENV TZ=America/New_York \
    VIDVEIL_SERVER_I2P_BOOTSTRAP_TIMEOUT=10m \
    DATABASE_DIR=/data/db/sqlite

# Expose internal port (always 80)
EXPOSE 80

# Stop signal for graceful shutdown
STOPSIGNAL SIGRTMIN+3

# Health check (long start period for services that need initialization)
# Per AI.md PART 14: Use binary --status command
HEALTHCHECK --start-period=10m --interval=5m --timeout=15s --retries=3 \
    CMD /usr/local/bin/vidveil --status || exit 1

# Use tini as init with signal propagation
# -p SIGTERM: propagate SIGTERM to child processes
ENTRYPOINT [ "tini", "-p", "SIGTERM", "--", "/usr/local/bin/entrypoint.sh" ]
