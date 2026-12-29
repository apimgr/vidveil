#!/usr/bin/env bash
# @@License : MIT
# Vidveil Integration Tests - Docker basic tier
# Per AI.md PART 28: Testing & Development

set -eo pipefail

SCRIPT_PATH="${BASH_SOURCE[0]}"
if [[ "${SCRIPT_PATH}" != */* ]]; then SCRIPT_PATH="$(command -v -- "${SCRIPT_PATH}")"; fi
SCRIPT_DIR="$(cd -- "${SCRIPT_PATH%/*}" && pwd -P)"

"${SCRIPT_DIR}/health_contract_test.sh"

if command -v docker >/dev/null 2>&1; then
  RUN_ID="${VIDVEIL_RUN_ID:-$(head -c6 /dev/urandom | od -An -tx1 | tr -d ' \n' | cut -c1-8)}"
  echo "Docker detected - running the basic tests..."
  export VIDVEIL_RUN_ID="${RUN_ID}"
  exec "${SCRIPT_DIR}/docker.sh"
fi

echo "ERROR: docker not found: every test script builds with Docker" >&2
echo "Install Docker: https://docker.com/" >&2
exit 69
