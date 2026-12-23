#!/usr/bin/env bash
# @@License : MIT
# Installer platform support regression test.

set -eo pipefail

SCRIPT_PATH="${BASH_SOURCE[0]}"
if [[ "${SCRIPT_PATH}" != */* ]]; then SCRIPT_PATH="$(command -v -- "${SCRIPT_PATH}")"; fi
SCRIPT_DIR="$(cd -- "${SCRIPT_PATH%/*}" && pwd -P)"
PROJECT_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd -P)"
PROJECT_ORG="$(sed -n 's/^project_org:[[:space:]]*//p' "${PROJECT_ROOT}/IDEA.md" | head -n1 | tr -d '[:space:]')"
INTERNAL_NAME="$(sed -n 's/^internal_name:[[:space:]]*//p' "${PROJECT_ROOT}/IDEA.md" | head -n1 | tr -d '[:space:]')"
TMP_ROOT="${TMPDIR:-${HOME}/.local/tmp}"
if [[ "${TMP_ROOT}/" == "${PROJECT_ROOT}/"* ]]; then
  TMP_ROOT="${HOME}/.local/tmp"
fi
TEST_BASE="${TMP_ROOT}/${PROJECT_ORG}/${INTERNAL_NAME}/runs"
mkdir -p -- "${TEST_BASE}"
chmod 0700 "${TEST_BASE}"
INSTALLER_TEST_RUN_DIR="$(mktemp -d "${TEST_BASE}/installer-XXXXXX")"
trap 'rm -r -- "${INSTALLER_TEST_RUN_DIR}"' EXIT
MOCK_BIN="${INSTALLER_TEST_RUN_DIR}/mock-bin"
mkdir -p -- "${MOCK_BIN}"
cat >"${MOCK_BIN}/curl" <<'EOF'
#!/bin/sh
printf '{"tag_name":"%s"}\n' "$MOCK_RELEASE_TAG"
EOF
chmod 0700 "${MOCK_BIN}/curl"

(
  # The test sources this local file at runtime; the project gate doesn't pass -x.
  # shellcheck disable=SC1091
  # shellcheck source=scripts/install.sh
  source "${SCRIPT_DIR}/../scripts/install.sh"
  for release_tag in v1.2.3 V1.2.3 1.2.3; do
    MOCK_RELEASE_TAG="$release_tag" PATH="${MOCK_BIN}:${PATH}" __get_latest_version >/dev/null
    # shellcheck disable=SC2153
    if [ "$VERSION" != "1.2.3" ] || [ "$RELEASE_TAG" != "$release_tag" ]; then
      printf 'FAIL: installer parsed release tag %s as %s/%s\n' "$release_tag" "$RELEASE_TAG" "$VERSION" >&2
      exit 1
    fi
    expected_url="https://github.com/${REPO}/releases/download/${release_tag}/sha256.txt"
    if [ "$(__release_asset_url sha256.txt)" != "$expected_url" ]; then
      printf 'FAIL: installer checksum URL does not preserve release tag %s\n' "$release_tag" >&2
      exit 1
    fi
  done
)

FAKE_BIN="${INSTALLER_TEST_RUN_DIR}/bin"
mkdir -p -- "${FAKE_BIN}"
cat >"${FAKE_BIN}/uname" <<'EOF'
#!/bin/sh
case "$1" in
  -s) printf '%s\n' OpenBSD ;;
  -m) printf '%s\n' amd64 ;;
  *) exit 2 ;;
esac
EOF
cat >"${FAKE_BIN}/curl" <<'EOF'
#!/bin/sh
exit 1
EOF
chmod 0700 "${FAKE_BIN}/uname" "${FAKE_BIN}/curl"

LOG_FILE="${INSTALLER_TEST_RUN_DIR}/installer.log"
if PATH="${FAKE_BIN}:${PATH}" TMPDIR="${INSTALLER_TEST_RUN_DIR}" bash "${SCRIPT_DIR}/../scripts/install.sh" >"${LOG_FILE}" 2>&1; then
  printf '%s\n' "FAIL: installer accepted unsupported OpenBSD release artifacts" >&2
  exit 1
fi
if ! grep -q -- "Unsupported OS: openbsd" "${LOG_FILE}"; then
  cat "${LOG_FILE}" >&2
  printf '%s\n' "FAIL: installer did not report OpenBSD as unsupported" >&2
  exit 1
fi

printf '%s\n' "PASS: installer rejects platforms without release artifacts"
