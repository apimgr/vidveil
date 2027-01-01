#!/usr/bin/env bash
##@Version           :  202612140239-git
VERSION="202612140239-git"
# @@License : MIT
# Generate a temporary report of shipped Go dependency licenses.

set -eo pipefail

SCRIPTNAME_PROJECT_ROOT="$(cd -- "${BASH_SOURCE[0]%/*}/.." && pwd)"
SCRIPTNAME_PROJECT_NAME="$(sed -n 's/^project_name:[[:space:]]*//p' "${SCRIPTNAME_PROJECT_ROOT}/IDEA.md" | head -n1 | tr -d '[:space:]')"
SCRIPTNAME_PROJECT_ORG="$(sed -n 's/^project_org:[[:space:]]*//p' "${SCRIPTNAME_PROJECT_ROOT}/IDEA.md" | head -n1 | tr -d '[:space:]')"
SCRIPTNAME_INTERNAL_NAME="$(sed -n 's/^internal_name:[[:space:]]*//p' "${SCRIPTNAME_PROJECT_ROOT}/IDEA.md" | head -n1 | tr -d '[:space:]')"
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
SCRIPTNAME_TMP_ROOT="$(realpath -m "${TMPDIR:-${HOME}/.local/tmp}")"
if [[ "${SCRIPTNAME_TMP_ROOT}/" == "${SCRIPTNAME_PROJECT_ROOT}/"* ]]; then
  SCRIPTNAME_TMP_ROOT="${HOME}/.local/tmp"
fi
SCRIPTNAME_PROJECT_TMP_DIR="${SCRIPTNAME_TMP_ROOT}/${SCRIPTNAME_PROJECT_ORG}/${SCRIPTNAME_INTERNAL_NAME}"
SCRIPTNAME_LICENSE_TMP_DIR=""
SCRIPTNAME_IGNORE_ARGS=()
SCRIPTNAME_OVERRIDE_LICENSES=""

__cleanup() {
  if [[ -n "${SCRIPTNAME_LICENSE_TMP_DIR}" && -d "${SCRIPTNAME_LICENSE_TMP_DIR}" ]]; then
    rm -r -- "${SCRIPTNAME_LICENSE_TMP_DIR}"
  fi
}

trap __cleanup EXIT

cd -- "${SCRIPTNAME_PROJECT_ROOT}"
mkdir -p "${SCRIPTNAME_PROJECT_TMP_DIR}/runs" "${SCRIPTNAME_PROJECT_TMP_DIR}/go/mod" "${SCRIPTNAME_PROJECT_TMP_DIR}/go/build"
SCRIPTNAME_LICENSE_TMP_DIR="$(mktemp -d "${SCRIPTNAME_PROJECT_TMP_DIR}/runs/${SCRIPTNAME_INTERNAL_NAME}-XXXXXX")"

if [[ -f .github/license-overrides.txt ]]; then
  while read -r module spdx _reviewer_note; do
    [[ -z "${module}" || "${module}" == \#* ]] && continue
    SCRIPTNAME_IGNORE_ARGS+=(--ignore "${module}")
    SCRIPTNAME_OVERRIDE_LICENSES+="${module},${spdx}"$'\n'
  done <.github/license-overrides.txt
fi

SCRIPTNAME_CONTAINER="${SCRIPTNAME_INTERNAL_NAME}-$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')"
docker run --rm --name "${SCRIPTNAME_CONTAINER}" \
  --user "$(id -u):$(id -g)" \
  -v "${SCRIPTNAME_PROJECT_ROOT}:/app" \
  -v "${SCRIPTNAME_PROJECT_TMP_DIR}:${SCRIPTNAME_PROJECT_TMP_DIR}" \
  -w /app \
  -e GOMODCACHE="${SCRIPTNAME_PROJECT_TMP_DIR}/go/mod" \
  -e GOCACHE="${SCRIPTNAME_PROJECT_TMP_DIR}/go/build" \
  casjaysdev/go:latest go-licenses csv ./src/... "${SCRIPTNAME_IGNORE_ARGS[@]}" >"${SCRIPTNAME_LICENSE_TMP_DIR}/licenses.csv"
if [[ -n "${SCRIPTNAME_OVERRIDE_LICENSES}" ]]; then
  printf '%s' "${SCRIPTNAME_OVERRIDE_LICENSES}" >>"${SCRIPTNAME_LICENSE_TMP_DIR}/licenses.csv"
fi

echo "Dependency license report ${VERSION} for shipped packages (./src/...):"
cat "${SCRIPTNAME_LICENSE_TMP_DIR}/licenses.csv"
echo "Report saved temporarily at ${SCRIPTNAME_LICENSE_TMP_DIR}/licenses.csv and removed on exit."
echo "Update LICENSE.md manually after reviewing dependency versions, licenses, and copyright notices."
