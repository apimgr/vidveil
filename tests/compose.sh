#!/usr/bin/env bash
# shellcheck shell=bash
# - - - - - - - - - - - - - - - - - - - - - - - - -
##@Version           :  202612140239-git
# @@Author           :  apimgr
# @@Copyright        :  Copyright: (c) 2026 apimgr
# @@License : MIT
# @@ReadME           :  tests/compose.sh
# @@Created          :  Wednesday, December 02, 2026 19:02 EST
# @@File             :  compose.sh
# @@Description      :  Run the optional test Compose stack in a temporary directory
# @@Changelog        :  Add isolated Compose stack health checks
# @@TODO             :  None
# @@Other            :  No maintainer email is configured
# @@Resource         :  AI.md PART 26 and PART 28
# @@Terminal App     :  no
# @@sudo/root        :  no
# @@Template         :  shell/bash
# - - - - - - - - - - - - - - - - - - - - - - - - -
# shellcheck disable=SC1001,SC1003,SC2001,SC2003,SC2016,SC2031,SC2034,SC2090,SC2115,SC2120,SC2155,SC2199,SC2229,SC2317,SC2329
# - - - - - - - - - - - - - - - - - - - - - - - - -
APPNAME="${0##*/}"
VERSION="202612140239-git"
RUN_USER="${USER}"
SET_UID="${UID}"
SCRIPT_SRC_DIR="$(cd "${BASH_SOURCE%/*}" && pwd)"

set -eo pipefail

if [ "$#" -gt 0 ]; then
  echo "Usage: $0" >&2
  exit 2
fi

COMPOSE_PROJECT_ROOT="$(cd "${SCRIPT_SRC_DIR}/.." && pwd)"
COMPOSE_PROJECT_NAME="$(sed -n 's/^project_name:[[:space:]]*//p' "${COMPOSE_PROJECT_ROOT}/IDEA.md" | head -n1 | tr -d '[:space:]')"
COMPOSE_PROJECT_ORG="$(sed -n 's/^project_org:[[:space:]]*//p' "${COMPOSE_PROJECT_ROOT}/IDEA.md" | head -n1 | tr -d '[:space:]')"
COMPOSE_INTERNAL_NAME="$(sed -n 's/^internal_name:[[:space:]]*//p' "${COMPOSE_PROJECT_ROOT}/IDEA.md" | head -n1 | tr -d '[:space:]')"
COMPOSE_TIMEOUT="${COMPOSE_TIMEOUT:-3600}"
COMPOSE_WAIT_TIMEOUT="${COMPOSE_WAIT_TIMEOUT:-180}"
COMPOSE_TEST_STARTED=0

if [ -z "${COMPOSE_PROJECT_NAME}" ] || [ -z "${COMPOSE_PROJECT_ORG}" ] || [ -z "${COMPOSE_INTERNAL_NAME}" ]; then
  echo "ERROR: project_name, project_org, and internal_name must be set in IDEA.md" >&2
  exit 78
fi

if ! command -v docker >/dev/null 2>&1; then
  echo "ERROR: docker is required to run the Compose integration test" >&2
  exit 69
fi

if ! docker compose version >/dev/null 2>&1; then
  echo "ERROR: Docker Compose v2 is required to run the Compose integration test" >&2
  exit 69
fi

if ! command -v python3 >/dev/null 2>&1; then
  echo "ERROR: python3 is required to select a free test port" >&2
  exit 69
fi

TEST_RUN_ID="$(python3 -c 'import secrets; print(secrets.token_hex(4))')"
TEST_RUN_NAME="${COMPOSE_PROJECT_NAME}-${TEST_RUN_ID}"
TEST_DEADLINE="$(($(date +%s) + COMPOSE_TIMEOUT + 60))"
export TEST_RUN_ID TEST_RUN_NAME TEST_DEADLINE TEST_OWNER="${COMPOSE_PROJECT_NAME}"

for COMPOSE_RESOURCE in "${TEST_RUN_NAME}-app" "${TEST_RUN_NAME}-cache"; do
  if docker container inspect "${COMPOSE_RESOURCE}" >/dev/null 2>&1; then
    echo "ERROR: container ${COMPOSE_RESOURCE} already exists; refusing to alter another stack" >&2
    exit 1
  fi
done

if docker network inspect "${TEST_RUN_NAME}" >/dev/null 2>&1; then
  echo "ERROR: network ${TEST_RUN_NAME} already exists; refusing to alter another stack" >&2
  exit 1
fi

COMPOSE_TEST_HOST_PORT="$(
  python3 - <<'PY'
import secrets
import socket
import sys

ports = list(range(64000, 65000))
secrets.SystemRandom().shuffle(ports)
for port in ports:
    probe = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    try:
        probe.bind(("0.0.0.0", port))
    except OSError:
        continue
    finally:
        probe.close()
    print(port)
    break
else:
    print("ERROR: no free TCP port in 64000-64999", file=sys.stderr)
    sys.exit(1)
PY
)"
export TEST_HOST_PORT="${COMPOSE_TEST_HOST_PORT}"

COMPOSE_TMP_ROOT="$(realpath -m "${TMPDIR:-${HOME}/.local/tmp}")"
if [[ "${COMPOSE_TMP_ROOT}/" == "${COMPOSE_PROJECT_ROOT}/"* ]]; then
  COMPOSE_TMP_ROOT="${HOME}/.local/tmp"
fi
COMPOSE_PROJECT_TMP_DIR="${COMPOSE_TMP_ROOT}/${COMPOSE_PROJECT_ORG}/${COMPOSE_INTERNAL_NAME}"
mkdir -p "${COMPOSE_PROJECT_TMP_DIR}/runs"
COMPOSE_TEMP_DIR="$(mktemp -d "${COMPOSE_PROJECT_TMP_DIR}/runs/${COMPOSE_INTERNAL_NAME}-XXXXXX")"
chmod 0700 "${COMPOSE_TEMP_DIR}"
mkdir -p "${COMPOSE_TEMP_DIR}/volumes/config" "${COMPOSE_TEMP_DIR}/volumes/data"
cp "${COMPOSE_PROJECT_ROOT}/docker/docker-compose.test.yml" "${COMPOSE_TEMP_DIR}/docker-compose.yml"

# This stack owns fixed-name containers and its network; cleanup is registered before compose starts.
__cleanup_compose_test() {
  local exit_status="$?"
  local cleanup_failed=0
  trap - EXIT INT TERM

  if [ "${COMPOSE_TEST_STARTED}" -eq 1 ]; then
    if docker container inspect "${TEST_RUN_NAME}-app" >/dev/null 2>&1; then
      if ! timeout -k 30 "${COMPOSE_TIMEOUT}" docker run --rm --no-healthcheck \
        --user 0:0 \
        -v "${COMPOSE_TEMP_DIR}/volumes/config:/config" \
        -v "${COMPOSE_TEMP_DIR}/volumes/data:/data" \
        --entrypoint chown ghcr.io/apimgr/vidveil:devel \
        -R "$(id -u):$(id -g)" /config /data; then
        echo "ERROR: failed to restore ownership of Compose test data" >&2
        cleanup_failed=1
      fi
    fi
    if ! timeout -k 30 "${COMPOSE_TIMEOUT}" docker compose \
      -p "${TEST_RUN_NAME}" \
      --project-directory "${COMPOSE_TEMP_DIR}" \
      -f "${COMPOSE_TEMP_DIR}/docker-compose.yml" down --volumes --remove-orphans; then
      echo "ERROR: failed to stop the Compose test stack" >&2
      cleanup_failed=1
    fi
  fi

  if ! rm -r -- "${COMPOSE_TEMP_DIR}"; then
    echo "ERROR: failed to remove Compose test directory ${COMPOSE_TEMP_DIR}" >&2
    cleanup_failed=1
  fi

  if [ "${cleanup_failed}" -eq 1 ] && [ "${exit_status}" -eq 0 ]; then
    exit_status=1
  fi
  exit "${exit_status}"
}

trap __cleanup_compose_test EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

echo "Starting the Docker Compose integration stack on 172.17.0.1:${TEST_HOST_PORT}..."
COMPOSE_TEST_STARTED=1
timeout -k 30 "${COMPOSE_TIMEOUT}" docker compose \
  -p "${TEST_RUN_NAME}" \
  --project-directory "${COMPOSE_TEMP_DIR}" \
  -f "${COMPOSE_TEMP_DIR}/docker-compose.yml" \
  up --detach --wait --wait-timeout "${COMPOSE_WAIT_TIMEOUT}"
echo "Docker Compose integration stack passed its health checks."
