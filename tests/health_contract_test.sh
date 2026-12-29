#!/usr/bin/env bash
# @@License : MIT
# Regression tests for full-health and outbound-overlay-skip assertions.

set -eu

SCRIPT_DIR="$(cd -- "$(dirname -- "$0")" && pwd -P)"
HEALTH_CONTRACT="${SCRIPT_DIR}/health_contract.sh"

if ! command -v jq >/dev/null 2>&1; then
  echo "ERROR: jq is required to test the health contract" >&2
  exit 69
fi

HEALTHY_JSON='{"status":"healthy","degraded_reasons":[],"checks":{"database":"ok","cache":"ok","disk":"ok","scheduler":"ok","tor":"ok"},"features":{"tor":{"enabled":true,"running":true,"status":"healthy"},"i2p":{"enabled":false,"running":false,"status":"disabled"}}}'
OVERLAY_DEGRADED_JSON='{"status":"degraded","degraded_reasons":[],"checks":{"database":"ok","cache":"ok","disk":"ok","scheduler":"ok","tor":"degraded"},"features":{"tor":{"enabled":true,"running":false,"status":"unavailable"},"i2p":{"enabled":false,"running":false,"status":"disabled"}}}'
CORE_DEGRADED_JSON='{"status":"degraded","degraded_reasons":[],"checks":{"database":"error","cache":"ok","disk":"ok","scheduler":"ok","tor":"degraded"},"features":{"tor":{"enabled":true,"running":false,"status":"unavailable"},"i2p":{"enabled":false,"running":false,"status":"disabled"}}}'
INCOHERENT_JSON='{"status":"healthy","degraded_reasons":[],"checks":{"database":"ok","cache":"ok","disk":"ok","scheduler":"ok","tor":"degraded"},"features":{"tor":{"enabled":true,"running":false,"status":"unavailable"},"i2p":{"enabled":false,"running":false,"status":"disabled"}}}'
CVE_DEGRADED_JSON='{"status":"degraded","degraded_reasons":[],"checks":{"database":"ok","cache":"ok","disk":"ok","scheduler":"ok","tor":"ok","i2p":"ok","cve_nvd":"error","engine_youporn":"ok"},"features":{"tor":{"enabled":true,"running":true,"status":"healthy"},"i2p":{"enabled":true,"running":true,"status":"healthy"}}}'
CVE_AND_CORE_DEGRADED_JSON='{"status":"degraded","degraded_reasons":[],"checks":{"database":"ok","cache":"ok","disk":"ok","scheduler":"ok","tor":"ok","i2p":"ok","cve_nvd":"error","engine_youporn":"error"},"features":{"tor":{"enabled":true,"running":true,"status":"healthy"},"i2p":{"enabled":true,"running":true,"status":"healthy"}}}'
BLOCKLIST_DEGRADED_JSON='{"status":"degraded","degraded_reasons":[],"checks":{"database":"ok","cache":"ok","disk":"ok","scheduler":"ok","tor":"degraded","i2p":"ok","blocklist_firehol_level1":"degraded","engine_youporn":"ok"},"features":{"tor":{"enabled":true,"running":false,"status":"unavailable"},"i2p":{"enabled":true,"running":true,"status":"healthy"}}}'

assert_accept() {
  local mode="$1" json="$2" description="$3"
  if ! printf '%s\n' "$json" | "$HEALTH_CONTRACT" "$mode" >/dev/null 2>&1; then
    echo "FAIL: health contract rejected ${description}" >&2
    exit 1
  fi
  echo "PASS: ${description}"
}

assert_reject() {
  local mode="$1" json="$2" description="$3"
  if printf '%s\n' "$json" | "$HEALTH_CONTRACT" "$mode" >/dev/null 2>&1; then
    echo "FAIL: health contract accepted ${description}" >&2
    exit 1
  fi
  echo "PASS: ${description}"
}

assert_accept full "$HEALTHY_JSON" "healthy state with required checks ok"
assert_reject full "$OVERLAY_DEGRADED_JSON" "degraded state as full health"
assert_accept overlay-skip "$OVERLAY_DEGRADED_JSON" "explicit unavailable-overlay skip"
assert_reject overlay-skip "$CORE_DEGRADED_JSON" "overlay skip with a failed core check"
assert_reject overlay-skip "$INCOHERENT_JSON" "healthy state with unavailable Tor"
assert_reject full "$CVE_DEGRADED_JSON" "CVE dataset degradation as full health"
assert_accept expected-dataset-degraded "$CVE_DEGRADED_JSON" "explicit non-critical CVE dataset degradation"
assert_accept expected-dataset-degraded "$BLOCKLIST_DEGRADED_JSON" "explicit non-critical blocklist degradation"
assert_reject expected-dataset-degraded "$CVE_AND_CORE_DEGRADED_JSON" "dataset degradation with an unrelated failed check"
