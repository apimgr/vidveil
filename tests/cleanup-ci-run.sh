#!/usr/bin/env bash
# @@License : MIT
# Restore workspace ownership and remove CI run data while preserving stale API candidates.

set -euo pipefail

SCRIPT_PATH="${BASH_SOURCE[0]}"
if [[ "${SCRIPT_PATH}" != */* ]]; then SCRIPT_PATH="$(command -v -- "${SCRIPT_PATH}")"; fi
PROJECT_ROOT="$(cd -- "${SCRIPT_PATH%/*}/.." && pwd -P)"
WORKSPACE_OWNER="$(stat -c '%u:%g' "${PROJECT_ROOT}")"
CLEANUP_FAILED=0

__restore_owner() {
  local path="$1"
  if [[ -e "${path}" ]]; then
    if ! chown -R "${WORKSPACE_OWNER}" "${path}"; then
      printf 'ERROR: failed to restore ownership for %s\n' "${path}" >&2
      CLEANUP_FAILED=1
      return 1
    fi
  fi
}

if [[ -n "${RUN_DIR:-}" && -d "${RUN_DIR}" ]]; then
  RUN_DIR="$(realpath -m -- "${RUN_DIR}")"
  if [[ "${RUN_DIR}/" != "${PROJECT_TMP_DIR:-}/runs/"* ]]; then
    printf 'ERROR: refusing to clean a run directory outside the project temp root: %s\n' "${RUN_DIR}" >&2
    exit 2
  fi
  if ! __restore_owner "${RUN_DIR}"; then
    CLEANUP_FAILED=1
  fi
  if [[ "${CLEANUP_FAILED}" -eq 0 ]]; then
    if [[ -f "${RUN_DIR}/KEEP_FOR_REVIEW" ]]; then
      printf 'Keeping failed API snapshot candidates in %s\n' "${RUN_DIR}"
    elif ! rm -r -- "${RUN_DIR}"; then
      printf 'ERROR: failed to remove run directory %s\n' "${RUN_DIR}" >&2
      CLEANUP_FAILED=1
    fi
  fi
fi

if [[ -n "${PROJECT_TMP_DIR:-}" ]]; then
  for OUTPUT_DIR in \
    "${PROJECT_TMP_DIR}/go/bin" \
    "${PROJECT_TMP_DIR}/go/release" \
    "${PROJECT_TMP_DIR}/go/mod" \
    "${PROJECT_TMP_DIR}/go/build"; do
    if [[ -d "${OUTPUT_DIR}" ]]; then
      if ! __restore_owner "${OUTPUT_DIR}"; then
        CLEANUP_FAILED=1
      fi
      if [[ "${OUTPUT_DIR}" == "${PROJECT_TMP_DIR}/go/bin" || "${OUTPUT_DIR}" == "${PROJECT_TMP_DIR}/go/release" ]]; then
        if [[ "${CLEANUP_FAILED}" -eq 0 ]] && ! rm -r -- "${OUTPUT_DIR}"; then
          printf 'ERROR: failed to remove build artifacts %s\n' "${OUTPUT_DIR}" >&2
          CLEANUP_FAILED=1
        fi
      fi
    fi
  done
fi

if [[ -n "${CI_PROJECT_DIR:-}" ]]; then
  GOMODCACHE="${GOMODCACHE:-/usr/local/share/go/pkg/mod}"
  GOCACHE="${GOCACHE:-/usr/local/share/go/cache}"
fi

for CACHE_DIR in "${GOMODCACHE:-}" "${GOCACHE:-}"; do
  if [[ -n "${CACHE_DIR}" ]]; then
    if ! __restore_owner "${CACHE_DIR}"; then
      CLEANUP_FAILED=1
    fi
  fi
done

exit "${CLEANUP_FAILED}"
