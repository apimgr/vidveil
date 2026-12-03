#!/usr/bin/env bash
##@Version           :  202612021943-git
# @@License : WTFPL
# Verify shipped Go dependency licenses against AI.md PART 2.

VERSION="202612021943-git"

set -eo pipefail

SCRIPTNAME_PROJECT_ROOT="$(cd -- "${BASH_SOURCE[0]%/*}/.." && pwd)"
SCRIPTNAME_PROJECT_NAME="$(sed -n 's/^project_name:[[:space:]]*//p' "${SCRIPTNAME_PROJECT_ROOT}/IDEA.md" 2>/dev/null | head -n1 | tr -d '[:space:]')"
SCRIPTNAME_PROJECT_ORG="$(sed -n 's/^project_org:[[:space:]]*//p' "${SCRIPTNAME_PROJECT_ROOT}/IDEA.md" 2>/dev/null | head -n1 | tr -d '[:space:]')"
SCRIPTNAME_INTERNAL_NAME="$(sed -n 's/^internal_name:[[:space:]]*//p' "${SCRIPTNAME_PROJECT_ROOT}/IDEA.md" 2>/dev/null | head -n1 | tr -d '[:space:]')"
SCRIPTNAME_REMOTE_URL="$(git -C "${SCRIPTNAME_PROJECT_ROOT}" remote get-url origin 2>/dev/null || true)"
if [[ -z "${SCRIPTNAME_PROJECT_NAME}" ]]; then
  SCRIPTNAME_PROJECT_NAME="$(printf '%s\n' "${SCRIPTNAME_REMOTE_URL}" | sed -E 's|.*[:/]([^/:]+)$|\1|; s/\.git$//')"
  SCRIPTNAME_PROJECT_NAME="${SCRIPTNAME_PROJECT_NAME:-${SCRIPTNAME_PROJECT_ROOT##*/}}"
fi
if [[ -z "${SCRIPTNAME_PROJECT_ORG}" ]]; then
  SCRIPTNAME_PROJECT_ORG="$(printf '%s\n' "${SCRIPTNAME_REMOTE_URL}" | sed -E 's|.*[:/]([^/:]+)/[^/]+(\.git)?$|\1|')"
  SCRIPTNAME_PROJECT_ORG="${SCRIPTNAME_PROJECT_ORG:-${SCRIPTNAME_PROJECT_ROOT%/*}}"
  SCRIPTNAME_PROJECT_ORG="${SCRIPTNAME_PROJECT_ORG##*/}"
fi
SCRIPTNAME_INTERNAL_NAME="${SCRIPTNAME_INTERNAL_NAME:-${SCRIPTNAME_PROJECT_NAME}}"
SCRIPTNAME_TMP_ROOT="${TMPDIR:-${HOME}/.local/tmp}"
SCRIPTNAME_PROJECT_TMP_DIR="${SCRIPTNAME_TMP_ROOT}/${SCRIPTNAME_PROJECT_ORG}/${SCRIPTNAME_INTERNAL_NAME}"
SCRIPTNAME_LICENSE_TMP_DIR=""
SCRIPTNAME_IGNORE_ARGS=()
SCRIPTNAME_LICENSES=""

__cleanup() {
  if [[ -n "${SCRIPTNAME_LICENSE_TMP_DIR}" && -d "${SCRIPTNAME_LICENSE_TMP_DIR}" ]]; then
    rm -r -- "${SCRIPTNAME_LICENSE_TMP_DIR}"
  fi
}

trap __cleanup EXIT

cd -- "${SCRIPTNAME_PROJECT_ROOT}"

echo "Checking licenses for shipped packages..."
command -v go-licenses >/dev/null 2>&1 || {
  echo "ERROR: go-licenses not found; run inside casjaysdev/go:latest" >&2
  exit 69
}

mkdir -p "${SCRIPTNAME_PROJECT_TMP_DIR}/runs"
SCRIPTNAME_LICENSE_TMP_DIR="$(mktemp -d "${SCRIPTNAME_PROJECT_TMP_DIR}/runs/vidveil-XXXXXX")"

if [[ -f .github/license-overrides.txt ]]; then
  while read -r module _spdx _reviewer_note; do
    [[ -z "${module}" || "${module}" == \#* ]] && continue
    SCRIPTNAME_IGNORE_ARGS+=(--ignore "${module}")
  done < .github/license-overrides.txt
fi

echo "Scanning dependencies..."
SCRIPTNAME_LICENSES="$(go-licenses csv ./src/... "${SCRIPTNAME_IGNORE_ARGS[@]}")"
if [[ -f .github/license-overrides.txt ]]; then
  SCRIPTNAME_LICENSES+=$'\n'"$(awk 'NF && $1 !~ /^#/ { print $1 "," $2 }' .github/license-overrides.txt)"
fi

if grep -iE 'GPL|AGPL|LGPL' <<<"${SCRIPTNAME_LICENSES}"; then
  echo "ERROR: copyleft license detected; review the dependency and its integration." >&2
  exit 1
fi

printf '%s\n' "${SCRIPTNAME_LICENSES}" > "${SCRIPTNAME_LICENSE_TMP_DIR}/licenses.csv"
go-licenses save ./src/... "${SCRIPTNAME_IGNORE_ARGS[@]}" \
  --save_path="${SCRIPTNAME_LICENSE_TMP_DIR}/third_party_licenses"

echo "License scan completed. The temporary report will be removed on exit."
