#!/usr/bin/env bash
set -eo pipefail

# Check if incus is available
if ! command -v incus &>/dev/null; then
  echo "ERROR: incus not found. Install incus or use tests/docker.sh" >&2
  exit 69
fi

# Usage: tests/incus.sh [systemd|openrc|all]   (default: all)
# systemd runs in a Debian container, openrc in an Alpine container; each gets the full test run
MODE="${1:-all}"
case "$MODE" in
  systemd | openrc) MODES="$MODE" ;;
  all) MODES="systemd openrc" ;;
  *)
    echo "Usage: $0 [systemd|openrc|all]" >&2
    exit 2
    ;;
esac

SCRIPT_PATH="${BASH_SOURCE[0]}"
if [[ "${SCRIPT_PATH}" != */* ]]; then SCRIPT_PATH="$(command -v -- "${SCRIPT_PATH}")"; fi
SCRIPT_DIR="$(cd -- "${SCRIPT_PATH%/*}" && pwd -P)"
PROJECT_ROOT="$(cd -- "${SCRIPT_DIR}/.." && pwd -P)"
cd "${PROJECT_ROOT}"
PROJECT_NAME="$(awk '$1 == "project_name:" {print $2; exit}' IDEA.md)"
PROJECT_ORG="$(awk '$1 == "project_org:" {print $2; exit}' IDEA.md)"
INTERNAL_NAME="${INTERNAL_NAME:-$(awk '$1 == "internal_name:" {print $2; exit}' IDEA.md)}"
INTERNAL_ORG="${INTERNAL_ORG:-$(awk '$1 == "internal_org:" {print $2; exit}' IDEA.md)}"
CONTAINER_PREFIX="${PROJECT_NAME}-$(head -c6 /dev/urandom | od -An -tx1 | tr -d ' \n' | cut -c1-8)"
CONTAINERS=()
CONTAINER_CANDIDATES=()
INCUS_TMP_ROOT="$(realpath -m "${TMPDIR:-${HOME}/.local/tmp}")"
if [[ "${INCUS_TMP_ROOT}/" == "${PROJECT_ROOT}/"* ]]; then
  INCUS_TMP_ROOT="${HOME}/.local/tmp"
fi
INCUS_PROJECT_TMP_DIR="${INCUS_TMP_ROOT}/${PROJECT_ORG}/${INTERNAL_NAME}"
mkdir -p "${INCUS_PROJECT_TMP_DIR}/runs" "${INCUS_PROJECT_TMP_DIR}/go/mod" "${INCUS_PROJECT_TMP_DIR}/go/build"
INCUS_TEMP_DIR="$(mktemp -d "${INCUS_PROJECT_TMP_DIR}/runs/${INTERNAL_NAME}-XXXXXX")"
chmod 0700 "${INCUS_TEMP_DIR}"
BIN_DIR="${INCUS_TEMP_DIR}/bin"
INCUS_GO_CACHE="${GO_CACHE:-${INCUS_PROJECT_TMP_DIR}/go/mod}"
INCUS_GO_BUILD="${GO_BUILD:-${INCUS_PROJECT_TMP_DIR}/go/build}"
INCUS_BUILD_NAME="${CONTAINER_PREFIX}"
INCUS_RUN_ID="${CONTAINER_PREFIX##*-}"
INCUS_DOCKER_DEADLINE="$(($(date +%s) + INCUS_RUN_TIMEOUT + 60))"

# Incus images, one per init system: systemd uses the latest Debian stable, OpenRC uses the
# latest stable Alpine release (update both when new stable releases ship)
INCUS_IMAGE_SYSTEMD="images:debian/trixie"
INCUS_IMAGE_OPENRC="images:alpine/3.24"

# Resource caps for every instance (the counterparts of DOCKER_CPUS and DOCKER_MEM); override from the environment
INCUS_CPUS="${INCUS_CPUS:-2}"
INCUS_MEM="${INCUS_MEM:-6GiB}"
INCUS_CPU_PRIORITY="${INCUS_CPU_PRIORITY:-2}"
INCUS_OP_TIMEOUT="${INCUS_OP_TIMEOUT:-60}"
INCUS_INSTALL_TIMEOUT="${INCUS_INSTALL_TIMEOUT:-900}"
INCUS_RUN_TIMEOUT="${INCUS_RUN_TIMEOUT:-3600}"
INCUS_OPERATION_TIMEOUT="${INCUS_OPERATION_TIMEOUT:-600}"
INCUS_BOOT_WAIT="${INCUS_BOOT_WAIT:-180}"
__incus_op() {
  timeout -k 30 "${INCUS_OPERATION_TIMEOUT}" incus "$@"
}
__iexec() {
  local secs="$1" container="$2"
  shift 2
  timeout "$secs" incus exec "$container" -- "$@"
}
__incus_probe() {
  __iexec 5 "$@"
}

__cleanup() {
  local c failed=0
  local -a remaining=()
  for c in "${CONTAINER_CANDIDATES[@]}"; do
    if [ "$(__incus_op config get "$c" user.vidveil.test-run 2>/dev/null || true)" = "$CONTAINER_PREFIX" ]; then
      CONTAINERS+=("$c")
    fi
  done
  for c in "${CONTAINERS[@]}"; do
    __incus_op delete "$c" --force 2>/dev/null || true
    if __incus_op info "$c" >/dev/null 2>&1; then
      echo "ERROR: Incus instance remains after cleanup: ${c}" >&2
      failed=1
      remaining+=("$c")
    fi
  done
  CONTAINERS=("${remaining[@]}")
  if [ -n "${INCUS_TEMP_DIR:-}" ]; then
    if [ -f "${INCUS_TEMP_DIR}/KEEP_FOR_REVIEW" ]; then
      echo "Keeping failed API snapshot candidates in ${INCUS_TEMP_DIR}"
    else
      rm -r -- "${INCUS_TEMP_DIR}"
    fi
    INCUS_TEMP_DIR=""
  fi
  return "$failed"
}
trap __cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

VERSION="${VERSION:-$(tr -d '[:space:]' <release.txt 2>/dev/null || true)}"
if [ -z "$VERSION" ]; then VERSION="$(git rev-parse --short=7 HEAD)"; fi
COMMIT_ID="$(git rev-parse --short=7 HEAD)"
BUILD_EPOCH="$(date -u +%s)"
OFFICIAL_SITE="${OFFICIAL_SITE:-}"
if [ -z "$OFFICIAL_SITE" ] && [ -f site.txt ]; then OFFICIAL_SITE="$(<site.txt)"; fi
mkdir -p "$BIN_DIR"
echo "Building local platform debug binaries in casjaysdev/go:latest..."
# ShellCheck does not expand variables that are evaluated inside the toolchain container.
# shellcheck disable=SC2016
timeout -k 30 3600 docker run --rm --name "$INCUS_BUILD_NAME" --no-healthcheck \
  --label "owner=${PROJECT_NAME}" --label "deadline=${INCUS_DOCKER_DEADLINE}" --label "run=${INCUS_RUN_ID}" \
  --memory=4g --cpus=2 --cpu-shares=256 \
  --user "$(id -u):$(id -g)" \
  -v "$PROJECT_ROOT:/app" \
  -v "$INCUS_PROJECT_TMP_DIR:$INCUS_PROJECT_TMP_DIR" \
  -e INCUS_PROJECT_TMP_DIR="$INCUS_PROJECT_TMP_DIR" \
  -w /app -e PROJECT_TMP_DIR="$INCUS_PROJECT_TMP_DIR" \
  -e RUN_DIR="$INCUS_TEMP_DIR" \
  -e TMPDIR="$INCUS_TEMP_DIR" \
  -e GOMODCACHE="$INCUS_GO_CACHE" -e GOCACHE="$INCUS_GO_BUILD" \
  -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false \
  -e VERSION="$VERSION" -e COMMIT_ID="$COMMIT_ID" \
  -e BUILD_EPOCH="$BUILD_EPOCH" -e OFFICIAL_SITE="$OFFICIAL_SITE" \
  casjaysdev/go:latest sh -c 'set -eu; go mod download; go run ./src/specgen --check --output-dir "$RUN_DIR/generated-api"; \
    DEBUG_LDFLAGS="-X main.Version=$VERSION -X main.CommitID=$COMMIT_ID -X main.BuildEpoch=$BUILD_EPOCH -X main.OfficialSite=$OFFICIAL_SITE"; \
    DEBUG_CLI_LDFLAGS="-X main.ProjectName=vidveil -X main.Version=$VERSION -X main.CommitID=$COMMIT_ID -X main.BuildEpoch=$BUILD_EPOCH -X main.OfficialSite=$OFFICIAL_SITE"; \
    mkdir -p "$RUN_DIR/bin"; \
    go build -buildvcs=false -gcflags "all=-N -l" -ldflags "$DEBUG_LDFLAGS" -o "$RUN_DIR/bin/vidveil" ./src; \
    go build -buildvcs=false -gcflags "all=-N -l" -ldflags "$DEBUG_CLI_LDFLAGS" -o "$RUN_DIR/bin/vidveil-cli" ./src/client'

REMOTE_LIB=$(
  cat <<'REMOTE_LIB_EOF'
INTERNAL_NAME="${INTERNAL_NAME:-$PROJECT_NAME}"
INTERNAL_ORG="${INTERNAL_ORG:-$PROJECT_ORG}"
FAILURES=0
: "${TEST_TMP_DIR:?test run directory is required}"
mkdir -p "${TEST_TMP_DIR}"
chmod 0700 "${TEST_TMP_DIR}"
__fail() { echo "✗ FAILED: $*" >&2; FAILURES=$((FAILURES + 1)); }
__pass() { echo "✓ $*"; }
__check() { local d="$1"; shift; if "$@" >/dev/null 2>&1; then __pass "$d"; else __fail "$d"; fi; }
__check_not() { local d="$1"; shift; if "$@" >/dev/null 2>&1; then __fail "$d"; else __pass "$d"; fi; }
__wait_for() { local n="$1" i; shift; for i in $(seq 1 "$n"); do "$@" >/dev/null 2>&1 && return 0; sleep 1; done; return 1; }

# A native service listens on the port the server saved in server.yml (a random 64xxx port; 80 is only the container default), so read it there
CONFIG_FILE="/etc/${INTERNAL_ORG}/${INTERNAL_NAME}/server.yml"
CONF_ROOT="/etc/${INTERNAL_ORG}/${INTERNAL_NAME}"
# server.port is read inside the server: section at ANY indentation; a dual port such as "8090,8443" yields its first number
__port() {
  awk '
    /^server:[[:space:]]*$/ {s=1; next}
    /^[^[:space:]#]/ {s=0}
    s && /^  port:/ {v=$2; gsub(/[^0-9,]/, "", v); sub(/,.*/, "", v); print v; exit}
  ' "$CONFIG_FILE" 2>/dev/null
}
__api() { echo "http://localhost:$(__port)/api/v1/server/healthz"; }
__base_url() { echo "http://localhost:$(__port)"; }
__operator_token() {
    awk '/^server:[[:space:]]*$/ {s=1; next} s && /^[^[:space:]#]/ {s=0} s && /^  operator_token:[[:space:]]*/ {sub(/^  operator_token:[[:space:]]*/, ""); gsub(/["\047]/, ""); print; exit}' \
        "/etc/${INTERNAL_ORG}/${INTERNAL_NAME}/secrets.yml" 2>/dev/null
}
# The health helper asks for JSON: without an Accept header a curl client gets plain text and every jq check below would fail
__healthz() { curl -q -LSs --max-time 10 -H 'Accept: application/json' "$(__api)"; }
__healthz_up() { __healthz | jq -e '.status' >/dev/null; }
__status_matches_health() {
    local output result reported health_json health_state health_contract
    if output=$(${PROJECT_NAME} --status 2>&1); then
        result=0
    else
        result=$?
    fi
    reported=$(printf '%s\n' "$output" | sed -n 's/^  Health: //p' | head -n1)
    health_json=$(__healthz 2>/dev/null || true)
    health_state=$(printf '%s\n' "$health_json" | jq -r '.status // empty' 2>/dev/null || true)
    health_contract=$(printf '%s\n' "$health_json" | jq -e '
        . as $health
        | all(["database", "cache", "disk", "scheduler"][]; $health.checks[.] == "ok")
          and all($health.checks | to_entries[]; (.key == "tor" or .key == "i2p") or ((.key == "cve_nvd" or .key == "blocklist_firehol_level1") and (.value == "error" or .value == "degraded")) or .value == "ok")
          and (($health.degraded_reasons // []) | length == 0)
          and ($health.status == "healthy" or $health.status == "degraded")
          and (if $health.status == "healthy" then
                 all($health.checks[]; . == "ok")
                 and (($health.features.tor.enabled == true and ($health.features.tor.status == "healthy" or $health.features.tor.status == "starting") and $health.checks.tor == "ok") or ($health.features.tor.enabled == false and $health.features.tor.status == "disabled" and ($health.checks | has("tor") | not)))
                 and (($health.features.i2p.enabled == true and ($health.features.i2p.status == "healthy" or $health.features.i2p.status == "starting") and $health.checks.i2p == "ok") or ($health.features.i2p.enabled == false and $health.features.i2p.status == "disabled" and ($health.checks | has("i2p") | not)))
               else
                 (($health.checks.cve_nvd == "error" or $health.checks.cve_nvd == "degraded" or $health.checks.blocklist_firehol_level1 == "error" or $health.checks.blocklist_firehol_level1 == "degraded") or ($health.checks.tor == "degraded" and $health.features.tor.enabled == true and $health.features.tor.status == "unavailable") or ($health.checks.i2p == "degraded" and $health.features.i2p.enabled == true and $health.features.i2p.status == "unavailable"))
               end)
    ' >/dev/null 2>&1 && printf true || printf false)
    case "$reported" in
        healthy)
            if [[ "$result" -eq 0 && "$output" == *"Server Status: Running"* && "$health_state" = healthy && "$health_contract" = true ]]; then return 0; fi
            ;;
        degraded)
            if [[ "$result" -eq 1 && "$output" == *"server health is degraded"* && "$health_state" = degraded && "$health_contract" = true ]]; then return 0; fi
            ;;
    esac
    printf 'Reported health=%s; endpoint health=%s; --status exit=%s; report:\n' "${reported:-missing}" "${health_state:-missing}" "$result" >&2
    printf '%s\n' "$health_json" | jq -c '{status, degraded_reasons, checks, features: {tor: .features.tor, i2p: .features.i2p}}' >&2 2>/dev/null || true
    printf '%s\n' "$output" | awk '/^Server Status:|^  Health:|server health is |server is stopped|health endpoint is unavailable/' >&2
    return 1
}
__overlay() { __healthz | jq -r ".features.$1.$2"; }
__i2p_opted_in() { [ "$(__overlay i2p enabled)" = true ] && [ "$(__overlay i2p provider)" = i2pd ]; }

# One set of service helpers per init system; the test steps are identical for both
if [ "$INIT_MODE" = "systemd" ]; then
    UNIT_FILE="/etc/systemd/system/${INTERNAL_NAME}.service"
    __svc_active()  { systemctl is-active --quiet "$INTERNAL_NAME"; }
    __svc_enabled() { systemctl is-enabled --quiet "$INTERNAL_NAME"; }
    __svc_pid()     { systemctl show -p MainPID --value "$INTERNAL_NAME"; }
else
    UNIT_FILE="/etc/init.d/${INTERNAL_NAME}"
    __svc_active()  { rc-service "$INTERNAL_NAME" status 2>&1 | grep -- started >/dev/null; }
    __svc_enabled() { rc-update show default | grep -w -- "$INTERNAL_NAME" >/dev/null; }
    __svc_pid()     { cat "/var/run/${INTERNAL_ORG}/${INTERNAL_NAME}/${INTERNAL_NAME}.pid"; }
fi
__svc_stopped() { ! __svc_active; }
REMOTE_LIB_EOF
)

REMOTE_MAIN=$(
  cat <<'REMOTE_MAIN_EOF'
echo "=== [$INIT_MODE] Init system identity ==="
if [ "$INIT_MODE" = "systemd" ]; then
    __check "PID 1 is systemd" test "$(< /proc/1/comm)" = "systemd"
else
    __check "OpenRC is running" test -d /run/openrc
    __check "no systemd in this container" test ! -d /run/systemd/system
fi

echo "=== Version Check ==="
${PROJECT_NAME} --version

echo "=== Help Check ==="
${PROJECT_NAME} --help

echo "=== Binary Info ==="
ls -lh /usr/local/bin/${PROJECT_NAME}
file /usr/local/bin/${PROJECT_NAME}

echo "=== [$INIT_MODE] Service install (--service --install also enables and starts) ==="
${PROJECT_NAME} --service --install
__check "service file installed at ${UNIT_FILE}" test -f "$UNIT_FILE"
if [ "$INIT_MODE" = "openrc" ]; then
    __check "init script starts with #!/sbin/openrc-run" sh -c "head -1 '$UNIT_FILE' | grep -- '^#!/sbin/openrc-run' >/dev/null"
    __check "init script is executable" test -x "$UNIT_FILE"
    __check_not "init script is not a SysV script" grep -q -- 'BEGIN INIT INFO' "$UNIT_FILE"
fi
__check "service enabled at boot" __svc_enabled
__check "service active after install" __wait_for 30 __svc_active
__check "health endpoint answers after install" __wait_for 300 __healthz_up
if __status_matches_health; then
    __pass "--status exit and output match the live health status"
else
    __fail "--status exit or output did not match the live health status"
fi
__check "service account exists" getent passwd "$INTERNAL_NAME"
__check "server runs as the service account after the privilege drop" test "$(stat -c %U /proc/$(__svc_pid))" = "$INTERNAL_NAME"

echo "=== [$INIT_MODE] Test-only rate-limit configuration ==="
mkdir -p "${CONF_ROOT}/server.d"
cat >"${CONF_ROOT}/server.d/90-test-rate-limits.yml" <<'RATE_LIMIT_EOF'
security:
  allowlist:
    - cidr: 127.0.0.1/32
      description: Local Incus integration test client over IPv4
    - cidr: ::1/128
      description: Local Incus integration test client over IPv6
server:
  tor:
    expose: true
limit:
  read:
    requests: 5000
    window: 60
  write:
    requests: 5000
    window: 60
  health:
    requests: 5000
    window: 60
  strict:
    requests: 1000
    window: 60
  auth_failures:
    requests: 1000
    window: 60
  global_burst: 10000
RATE_LIMIT_EOF
chown "${INTERNAL_NAME}:${INTERNAL_NAME}" "${CONF_ROOT}/server.d" "${CONF_ROOT}/server.d/90-test-rate-limits.yml"
chmod 0700 "${CONF_ROOT}/server.d"
chmod 0600 "${CONF_ROOT}/server.d/90-test-rate-limits.yml"
${PROJECT_NAME} --service restart
__check "test rate-limit override is active" __wait_for 300 __healthz_up

echo "=== [$INIT_MODE] Service restart ==="
OLD_PID=$(__svc_pid)
${PROJECT_NAME} --service restart
__check "service active after restart" __wait_for 30 __svc_active
__check "health endpoint answers after restart" __wait_for 300 __healthz_up
__check "restart replaced the process" test "$(__svc_pid)" != "$OLD_PID"

echo "=== [$INIT_MODE] Service stop and start ==="
${PROJECT_NAME} --service stop
__check "service stopped" __wait_for 30 __svc_stopped
__check_not "health endpoint is down while stopped" curl -q -LSsff --max-time 3 "$(__api)"
if ${PROJECT_NAME} --status >/dev/null 2>&1; then
    __fail "--status returned success while the service is stopped"
else
    __pass "--status returns nonzero while the service is stopped"
fi
${PROJECT_NAME} --service start
__check "service active after start" __wait_for 30 __svc_active
__check "health endpoint answers after start" __wait_for 60 __healthz_up

echo "=== API Endpoint Tests ==="
# JSON response (default)
curl -q -LSsff http://localhost:$(__port)/api/v1/server/healthz || __fail "/api/v1/server/healthz"
# .txt extension (plain text)
curl -q -LSsff http://localhost:$(__port)/api/v1/server/healthz.txt || __fail "/api/v1/server/healthz.txt"
# Accept: application/json
curl -q -LSsff -H 'Accept: application/json' http://localhost:$(__port)/server/healthz || __fail "Accept JSON"
# Accept: text/plain
curl -q -LSsff -H 'Accept: text/plain' http://localhost:$(__port)/server/healthz || __fail "Accept text/plain"
if BASE_URL="$(__base_url)" bash "${TEST_TMP_DIR}/test_content_negotiation.sh"; then
    __pass "comprehensive route content-negotiation suite"
else
    __fail "comprehensive route content-negotiation suite"
fi

echo "=== Project-Specific Endpoint Tests ==="
if curl -q -LSsff --max-time 15 -H 'Accept: application/json' "http://localhost:$(__port)/api/v1/engines" | grep -- '"ok"[[:space:]]*:[[:space:]]*true' >/dev/null; then
    __pass "Video engines API"
else
    __fail "Video engines API"
fi
if curl -q -LSsff --max-time 15 -H 'Accept: application/json' "http://localhost:$(__port)/api/v1/bangs" | grep -- '"ok"[[:space:]]*:[[:space:]]*true' >/dev/null; then
    __pass "Bang shortcuts API"
else
    __fail "Bang shortcuts API"
fi
if curl -q -LSsff --max-time 15 -H 'Accept: text/html' -H 'User-Agent: Mozilla/5.0' "http://localhost:$(__port)/" | grep -i -- '<html' >/dev/null; then
    __pass "Search home page"
else
    __fail "Search home page"
fi
if curl -q -LSsff --max-time 15 -H 'Accept: text/html' -H 'User-Agent: Mozilla/5.0' "http://localhost:$(__port)/server/preferences" | grep -i -- 'preferences' >/dev/null; then
    __pass "Visitor preferences page"
else
    __fail "Visitor preferences page"
fi

echo "=== Open API Smoke Test ==="
# No token needed for the public endpoints; MCP, metrics and token routes are checked separately (a missing token answers 401)
if curl -q -LSsff -H 'Accept: application/json' "http://localhost:$(__port)/server/healthz" | grep -- '"status"' >/dev/null; then
    __pass "Health endpoint works"
else
    __fail "Health endpoint"
fi

echo "=== Owner and Operator Token Tests ==="
OPERATOR_TOKEN=$(__operator_token)
if [[ "${OPERATOR_TOKEN}" =~ ^adm_[A-Za-z0-9]{32}$ ]]; then
    __pass "server.operator_token is present in secrets.yml"
else
    __fail "server.operator_token is missing or malformed in secrets.yml"
fi
AUTH_MISSING_STATUS=$(curl -q -LSsf --max-time 15 -o /dev/null -w "%{http_code}" "$(__base_url)/api/v1/server/auth/check" || true)
__check "auth check rejects a missing token" test "$AUTH_MISSING_STATUS" = 401
AUTH_INVALID_STATUS=$(curl -q -LSsf --max-time 15 -o /dev/null -w "%{http_code}" -H 'Authorization: Bearer invalid-token' "$(__base_url)/api/v1/server/auth/check" || true)
__check "auth check rejects an invalid token" test "$AUTH_INVALID_STATUS" = 401
AUTH_OPERATOR_KIND=$(curl -q -LSsff --max-time 15 -H 'Accept: application/json' \
    -H "Authorization: Bearer ${OPERATOR_TOKEN}" \
    "$(__base_url)/api/v1/server/auth/check" | jq -r '.data.kind // empty' 2>/dev/null || true)
__check "auth check accepts server.operator_token" test "$AUTH_OPERATOR_KIND" = operator
OWNER_TOKEN_RESPONSE=$(curl -q -LSsf --max-time 30 -H 'Accept: application/json' -w "\n%{http_code}" -X POST "$(__base_url)/api/v1/server/preferences/tokens/primary" || true)
OWNER_TOKEN_STATUS=$(printf '%s\n' "$OWNER_TOKEN_RESPONSE" | tail -n1)
API_TOKEN=$(printf '%s\n' "$OWNER_TOKEN_RESPONSE" | sed '$d' | jq -r '.data.owner_token // empty' 2>/dev/null || true)
unset OWNER_TOKEN_RESPONSE
if [ "$OWNER_TOKEN_STATUS" = 201 ] && [[ "$API_TOKEN" =~ ^own_[A-Za-z0-9]{32}$ ]]; then
    __pass "primary owner token issuance succeeds without a token"
else
    __fail "primary owner token issuance returned an invalid response"
fi
AUTH_OWNER_KIND=$(curl -q -LSsff --max-time 15 -H 'Accept: application/json' \
    -H "Authorization: Bearer ${API_TOKEN}" \
    "$(__base_url)/api/v1/server/auth/check" | jq -r '.data.kind // empty' 2>/dev/null || true)
__check "auth check accepts a primary owner token" test "$AUTH_OWNER_KIND" = owner
REMOVED_STATUS_STATUS=$(curl -q -LSsf --max-time 10 -o /dev/null -w "%{http_code}" "$(__base_url)/api/v1/status" 2>/dev/null || true)
__check "removed legacy status API route is absent" test "$REMOVED_STATUS_STATUS" = 404
if [ -f "/usr/local/bin/${PROJECT_NAME}-cli" ] && [ -n "$API_TOKEN" ]; then
    CLI_HEALTH_OUTPUT=$("${PROJECT_NAME}-cli" --server "$(__base_url)" --token "$API_TOKEN" health 2>&1 || true)
    case "$CLI_HEALTH_OUTPUT" in
        *"Server is healthy"*) __pass "CLI health command checks the running server" ;;
        *) __fail "CLI health command failed" ;;
    esac
    __check "CLI engines read command uses an API token" "${PROJECT_NAME}-cli" --server "$(__base_url)" --token "$API_TOKEN" engines
    __check "CLI favorites write command uses an API token" "${PROJECT_NAME}-cli" \
        --server "$(__base_url)" --token "$API_TOKEN" favorites add \
        --url https://example.test/vidveil-cli-check --title VidVeil-CLI-Integration
    CLI_FAVORITES=$("${PROJECT_NAME}-cli" --server "$(__base_url)" --token "$API_TOKEN" favorites list 2>&1 || true)
    case "$CLI_FAVORITES" in
        *VidVeil-CLI-Integration*) __pass "CLI favorites read command returns the saved item" ;;
        *) __fail "CLI favorites read command omitted the saved item" ;;
    esac
    CLI_BAD_TOKEN_OUTPUT=$("${PROJECT_NAME}-cli" --server "$(__base_url)" --token invalid-token favorites list 2>&1 || true)
    case "$CLI_BAD_TOKEN_OUTPUT" in
        *401*|*UNAUTHORIZED*|*unauthorized*) __pass "CLI reports a clear invalid-token error" ;;
        *) __fail "CLI invalid-token failure omitted its authentication error" ;;
    esac
else
    __fail "CLI binary or issued API token is unavailable for the authenticated CLI test"
fi
unset API_TOKEN OPERATOR_TOKEN REMOVED_STATUS_STATUS CLI_HEALTH_OUTPUT CLI_FAVORITES CLI_BAD_TOKEN_OUTPUT

echo "=== Binary Rename Tests ==="
# Binaries show the ACTUAL name in --help/--version (not hardcoded)
cp "/usr/local/bin/${PROJECT_NAME}" "${TEST_TMP_DIR}/renamed-server"
chmod +x "${TEST_TMP_DIR}/renamed-server"
if "${TEST_TMP_DIR}/renamed-server" --help 2>&1 | grep -- 'renamed-server' >/dev/null; then
    __pass "Server binary rename works (--help shows actual name)"
else
    __fail "Server --help does not show renamed binary name"
fi

echo "=== Client Tests (if exists) ==="
if [ -f /usr/local/bin/${PROJECT_NAME}-cli ]; then
    ${PROJECT_NAME}-cli --version || __fail "CLI --version"
    ${PROJECT_NAME}-cli --help || __fail "CLI --help"

    cp "/usr/local/bin/${PROJECT_NAME}-cli" "${TEST_TMP_DIR}/renamed-cli"
    chmod +x "${TEST_TMP_DIR}/renamed-cli"
    if "${TEST_TMP_DIR}/renamed-cli" --help 2>&1 | grep -- 'renamed-cli' >/dev/null; then
        __pass "CLI binary rename works"
    else
        __fail "CLI --help does not show renamed binary name"
    fi

else
    echo 'client not installed - skipping'
fi

echo "=== Agent Tests (if exists) ==="

echo "=== [$INIT_MODE] Tor hidden service (tor is installed in this container) ==="
DATA_ROOT="/var/lib/${INTERNAL_ORG}/${INTERNAL_NAME}"
__check "tor binary is installed" command -v tor
__check "features.tor.enabled is true" test "$(__overlay tor enabled)" = "true"
case "$(__overlay tor status)" in
    disabled|starting|healthy|unavailable) __pass "features.tor.status is one of the four contract words" ;;
    *) __fail "features.tor.status is not one of the four contract words" ;;
esac
# Bootstrap needs outbound network. REQUIRE_OVERLAY=1 makes a missing network a failure instead of a SKIP.
for _ in $(seq 1 "${TOR_WAIT:-300}"); do [ "$(__overlay tor status)" = "healthy" ] && break; sleep 1; done
if [ "$(__overlay tor status)" = "healthy" ]; then
    if [[ "$(__overlay tor hostname)" =~ ^[a-z2-7]{56}\.onion$ ]]; then __pass "tor hostname is a v3 onion address"; else __fail "tor hostname is not a v3 onion address"; fi
    __check "features.tor.running is true" test "$(__overlay tor running)" = "true"
    __check "checks.tor is ok" test "$(__healthz | jq -r '.checks.tor')" = "ok"
    __check "onion hostname file persisted" test -s "${DATA_ROOT}/tor/site/hostname"
    for d in "${CONF_ROOT}/tor" "${DATA_ROOT}/tor" "${DATA_ROOT}/tor/site"; do
        __check "$d is mode 700" test "$(stat -c %a "$d")" = "700"
    done
elif [ "${REQUIRE_OVERLAY:-0}" = "1" ]; then
    __fail "Tor did not become healthy within ${TOR_WAIT:-300}s"
else
    echo "SKIP: Tor did not bootstrap within ${TOR_WAIT:-300}s (no outbound network?). The contract is still checked." >&2
    case "$(__overlay tor status)" in
        starting) __check "starting maps to checks.tor ok" test "$(__healthz | jq -r '.checks.tor')" = "ok" ;;
        unavailable) __check "unavailable maps to checks.tor degraded" test "$(__healthz | jq -r '.checks.tor')" = "degraded" ;;
        *) __fail "Tor is neither starting nor unavailable while not healthy" ;;
    esac
fi
HEALTH_BODY=$(__healthz)
if grep -E -- '/(etc|var|home|config|data)/' <<< "$HEALTH_BODY" >/dev/null; then
    __fail "health response leaks a filesystem path"
else
    __pass "health response carries no filesystem path"
fi

echo "=== [$INIT_MODE] Tor missing binary (must be disabled, never an error) ==="
TOR_PATHS=()
__restore_tor_binaries() {
    local path
    for path in "${TOR_PATHS[@]}"; do
        [ -e "${path}.vidveil-hidden" ] || continue
        mv "${path}.vidveil-hidden" "$path"
    done
}
trap __restore_tor_binaries EXIT
for TOR_BIN in "$(command -v tor)" /usr/bin/tor /usr/sbin/tor /usr/local/bin/tor; do
    [ -e "$TOR_BIN" ] || continue
    [ ! -e "${TOR_BIN}.vidveil-hidden" ] || continue
    mv "$TOR_BIN" "${TOR_BIN}.vidveil-hidden"
    TOR_PATHS+=("$TOR_BIN")
done
${PROJECT_NAME} --service restart
__wait_for 60 __healthz_up
__check "enabled is false without the binary" test "$(__overlay tor enabled)" = "false"
__check "running is false" test "$(__overlay tor running)" = "false"
__check "status is disabled" test "$(__overlay tor status)" = "disabled"
__check "hostname is empty" test -z "$(__overlay tor hostname)"
__check "checks.tor is omitted" test "$(__healthz | jq '(.checks | has("tor"))')" = "false"
__restore_tor_binaries
trap - EXIT
${PROJECT_NAME} --service restart
__wait_for 60 __healthz_up

echo "=== [$INIT_MODE] I2P (off by default in a system container, i2pd is installed) ==="
__check "i2pd binary is installed" command -v i2pd
__check "server.yml is 0600 after start" test "$(stat -c %a "${CONF_ROOT}/server.yml")" = "600"
__check "features.i2p.enabled is false by default in a system container" test "$(__overlay i2p enabled)" = "false"
__check "status is disabled by default" test "$(__overlay i2p status)" = "disabled"
__check "checks.i2p is omitted by default" test "$(__healthz | jq '(.checks | has("i2p"))')" = "false"

echo "=== [$INIT_MODE] I2P enabled by a drop-in (opt-in, i2pd is installed) ==="
mkdir -p "${CONF_ROOT}/server.d"
printf 'i2p:\n  enabled: true\n  expose: true\n' > "${CONF_ROOT}/server.d/50-i2p.yml"
chown "${INTERNAL_NAME}:${INTERNAL_NAME}" "${CONF_ROOT}/server.d" "${CONF_ROOT}/server.d/50-i2p.yml"
chmod 0700 "${CONF_ROOT}/server.d"
chmod 0600 "${CONF_ROOT}/server.d/50-i2p.yml"
${PROJECT_NAME} --service restart
__wait_for 60 __healthz_up
__wait_for 60 __i2p_opted_in
__check "features.i2p.enabled is true after opting in" test "$(__overlay i2p enabled)" = "true"
__check "features.i2p.provider is i2pd" test "$(__overlay i2p provider)" = "i2pd"
case "$(__overlay i2p status)" in
    starting|healthy|unavailable) __pass "features.i2p.status is a contract word for an enabled network" ;;
    *) __fail "features.i2p.status is not valid for an enabled network" ;;
esac
for _ in $(seq 1 "${I2P_WAIT:-600}"); do [ "$(__overlay i2p status)" = "healthy" ] && break; sleep 1; done
if [ "$(__overlay i2p status)" = "healthy" ]; then
    if [[ "$(__overlay i2p hostname)" =~ ^[a-z2-7]{52}\.b32\.i2p$ ]]; then __pass "i2p hostname is a .b32.i2p address"; else __fail "i2p hostname is not a .b32.i2p address"; fi
    __check "features.i2p.running is true" test "$(__overlay i2p running)" = "true"
    __check "checks.i2p is ok" test "$(__healthz | jq -r '.checks.i2p')" = "ok"
    __check "destination key persisted" sh -c "find '${DATA_ROOT}/i2p/site' -type f -size +0 | grep -- . >/dev/null"
elif [ "${REQUIRE_OVERLAY:-0}" = "1" ]; then
    __fail "I2P did not become healthy within ${I2P_WAIT:-600}s"
else
    echo "SKIP: I2P did not build tunnels within ${I2P_WAIT:-600}s (no outbound network?). The contract is still checked." >&2
fi
if __healthz | grep -Eq -- '/(etc|var|home|config|data)/'; then __fail "health response leaks a filesystem path"; else __pass "health response carries no filesystem path"; fi

echo "=== [$INIT_MODE] I2P missing provider (enabled by the drop-in, no i2pd: disabled, never an error) ==="
I2PD_BIN=$(command -v i2pd)
mv "$I2PD_BIN" "${I2PD_BIN}.hidden"
${PROJECT_NAME} --service restart
__wait_for 60 __healthz_up
__check "enabled is false without a provider" test "$(__overlay i2p enabled)" = "false"
__check "status is disabled" test "$(__overlay i2p status)" = "disabled"
__check "provider is none" test "$(__overlay i2p provider)" = "none"
__check "checks.i2p is omitted" test "$(__healthz | jq '(.checks | has("i2p"))')" = "false"
mv "${I2PD_BIN}.hidden" "$I2PD_BIN"
rm -- "${CONF_ROOT}/server.d/50-i2p.yml"
if ${PROJECT_NAME} --service restart; then
    __pass "service restart succeeds after removing the I2P override"
else
    rc-service "${INTERNAL_NAME}" status >&2 || true
    __fail "service restart succeeds after removing the I2P override"
fi
__wait_for 60 __healthz_up

[ "$FAILURES" -eq 0 ] || { echo "$FAILURES check(s) failed" >&2; exit 1; }
echo "=== [$INIT_MODE] Main tests passed ==="
REMOTE_MAIN_EOF
)

REMOTE_AFTER=$(
  cat <<'REMOTE_AFTER_EOF'
echo "=== [$INIT_MODE] Boot persistence (container was restarted) ==="
__check "service still enabled after reboot" __svc_enabled
__check "service came back after reboot" __wait_for 120 __svc_active
__check "health endpoint answers after reboot" __wait_for 120 __healthz_up

echo "=== [$INIT_MODE] Service disable (keeps the service file) ==="
${PROJECT_NAME} --service --disable
__check_not "service not enabled after --disable" __svc_enabled
__check "service not active after --disable" __wait_for 30 __svc_stopped
__check "service file kept after --disable" test -f "$UNIT_FILE"

echo "=== [$INIT_MODE] Service re-install ==="
${PROJECT_NAME} --service --install
__check "service enabled again" __svc_enabled
__check "service active again" __wait_for 30 __svc_active
__check "health endpoint answers again" __wait_for 60 __healthz_up

echo "=== [$INIT_MODE] Service uninstall (confirmation prompt answered with y) ==="
if ${PROJECT_NAME} --service --uninstall <<< 'y'; then
    __pass "uninstall command completed"
else
    __fail "uninstall command completed"
fi
__check_not "service file removed" test -e "$UNIT_FILE"
__check_not "service not enabled" __svc_enabled
__check "service not active" __wait_for 30 __svc_stopped
__check_not "data directory removed" test -d "/var/lib/${INTERNAL_ORG}/${INTERNAL_NAME}"

[ "$FAILURES" -eq 0 ] || { echo "$FAILURES check(s) failed" >&2; exit 1; }
echo "=== [$INIT_MODE] All tests passed ==="
REMOTE_AFTER_EOF
)

# Run a script inside the container with the init mode and project names
# Every script fragment is its own argument: printf puts a newline after each one, because $(cat <<EOF) strips the trailing newline of a heredoc
__remote() {
  local container="$1" init="$2" test_tmp_dir="$3"
  shift 3
  printf '%s\n' "$@" | __iexec "$INCUS_RUN_TIMEOUT" "$container" env INIT_MODE="$init" PROJECT_NAME="$PROJECT_NAME" PROJECT_ORG="$PROJECT_ORG" TEST_TMP_DIR="$test_tmp_dir" \
    INTERNAL_NAME="$INTERNAL_NAME" INTERNAL_ORG="$INTERNAL_ORG" REQUIRE_OVERLAY="${REQUIRE_OVERLAY:-0}" \
    TOR_WAIT="${TOR_WAIT:-300}" I2P_WAIT="${I2P_WAIT:-600}" bash -s
}

# Wait until the container accepts commands, its init system finished booting and the network is up
__wait_boot() {
  local container="$1" init="$2" state deadline=$((SECONDS + INCUS_BOOT_WAIT)) ready=false init_ready=false
  while ((SECONDS < deadline)); do
    if __incus_probe "$container" true 2>/dev/null; then
      ready=true
      break
    fi
    sleep 1
  done
  if [ "$ready" != true ]; then
    echo "ERROR: Incus container did not accept commands within ${INCUS_BOOT_WAIT}s: ${container}" >&2
    return 1
  fi
  if [ "$init" = "systemd" ]; then
    # "degraded" is normal in a container; only "starting" means boot is unfinished
    while ((SECONDS < deadline)); do
      state=$(__incus_probe "$container" systemctl is-system-running 2>/dev/null || true)
      if [ -n "$state" ] && [ "$state" != starting ]; then
        init_ready=true
        break
      fi
      sleep 1
    done
  else
    while ((SECONDS < deadline)); do
      if __incus_probe "$container" test -d /run/openrc 2>/dev/null; then
        init_ready=true
        break
      fi
      sleep 1
    done
  fi
  if [ "$init_ready" != true ]; then
    echo "ERROR: Incus init system did not become ready within ${INCUS_BOOT_WAIT}s: ${container}" >&2
    return 1
  fi
  while ((SECONDS < deadline)); do
    if __incus_probe "$container" sh -c 'ip route | grep -- "^default" >/dev/null' 2>/dev/null; then return 0; fi
    sleep 1
  done
  echo "ERROR: Incus container init or network did not become ready within ${INCUS_BOOT_WAIT}s: ${container}" >&2
  return 1
}

__run_mode() {
  local init="$1" image container guest_tmp_dir
  if [ "$init" = "systemd" ]; then image="$INCUS_IMAGE_SYSTEMD"; else image="$INCUS_IMAGE_OPENRC"; fi
  container="${PROJECT_NAME}-$(head -c6 /dev/urandom | od -An -tx1 | tr -d ' \n' | cut -c1-8)"
  if __incus_op info "$container" >/dev/null 2>&1; then
    echo "ERROR: refusing to replace existing Incus instance ${container}" >&2
    return 73
  fi
  CONTAINER_CANDIDATES+=("$container")

  echo "=== [$init] Launching Incus container ($image) ==="
  __incus_op launch "$image" "$container" \
    -c user.vidveil.test-run="$CONTAINER_PREFIX" \
    -c limits.cpu="$INCUS_CPUS" -c limits.memory="$INCUS_MEM" -c limits.cpu.priority="$INCUS_CPU_PRIORITY"
  __wait_boot "$container" "$init"
  guest_tmp_dir="/root/.local/tmp/${PROJECT_ORG}/${INTERNAL_NAME}/runs/${container}"

  echo "=== [$init] Installing test tools, tor and i2pd ==="
  if [ "$init" = "systemd" ]; then
    __iexec "$INCUS_INSTALL_TIMEOUT" "$container" bash -c 'apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq curl jq file tor i2pd' >/dev/null
    # The distro tor/i2pd services are NOT what is tested: the server runs its own dedicated, isolated instances (PART 31)
    __iexec "$INCUS_OP_TIMEOUT" "$container" systemctl disable --now tor.service tor@default.service i2pd.service 2>/dev/null || true
  else
    __iexec "$INCUS_INSTALL_TIMEOUT" "$container" sh -c 'apk add --no-cache bash curl jq file tor i2pd tzdata ca-certificates' >/dev/null
    __iexec "$INCUS_OP_TIMEOUT" "$container" sh -c 'rc-service tor stop; rc-service i2pd stop; rc-update del tor; rc-update del i2pd' 2>/dev/null || true
  fi

  echo "=== [$init] Copying binaries to container ==="
  __incus_op file push "${BIN_DIR}/${PROJECT_NAME}" "$container/usr/local/bin/"
  __iexec "$INCUS_OP_TIMEOUT" "$container" chmod +x "/usr/local/bin/${PROJECT_NAME}"
  if [ -f "${BIN_DIR}/${PROJECT_NAME}-cli" ]; then
    __incus_op file push "${BIN_DIR}/${PROJECT_NAME}-cli" "$container/usr/local/bin/"
    __iexec "$INCUS_OP_TIMEOUT" "$container" chmod +x "/usr/local/bin/${PROJECT_NAME}-cli"
  fi
  __iexec "$INCUS_OP_TIMEOUT" "$container" mkdir -p "$guest_tmp_dir"
  __iexec "$INCUS_OP_TIMEOUT" "$container" chmod 0700 "$guest_tmp_dir"
  __incus_op file push "${SCRIPT_DIR}/test_content_negotiation.sh" "$container${guest_tmp_dir}/test_content_negotiation.sh"
  __iexec "$INCUS_OP_TIMEOUT" "$container" chmod 0600 "${guest_tmp_dir}/test_content_negotiation.sh"

  echo "=== [$init] Running tests in Incus ==="
  __remote "$container" "$init" "$guest_tmp_dir" "$REMOTE_LIB" "$REMOTE_MAIN"

  echo "=== [$init] Restarting the container (boot persistence) ==="
  __incus_op restart "$container"
  __wait_boot "$container" "$init"
  __remote "$container" "$init" "$guest_tmp_dir" "$REMOTE_LIB" "$REMOTE_AFTER"
  __incus_op delete "$container" --force
}

# One container per init system, run one after the other (never in parallel)
__run_mode_list() {
  local init
  for init in $MODES; do
    __run_mode "$init"
  done
}
__run_mode_list

__cleanup
echo "Incus tests completed successfully ($MODES)"
