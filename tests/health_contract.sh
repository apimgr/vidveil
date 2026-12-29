#!/bin/sh
# @@License : MIT
# Validate the documented JSON health contract used by runtime image tests.

set -eu

if [ "$#" -ne 1 ]; then
  echo "Usage: $0 full|overlay-skip|expected-dataset-degraded" >&2
  exit 2
fi

HEALTH_CONTRACT_MODE="$1"
case "$HEALTH_CONTRACT_MODE" in
  full | overlay-skip | expected-dataset-degraded) ;;
  *)
    echo "ERROR: unsupported health contract mode: $HEALTH_CONTRACT_MODE" >&2
    exit 2
    ;;
esac

HEALTH_CONTRACT_JSON="$(cat)"
if [ -z "$HEALTH_CONTRACT_JSON" ]; then
  echo "ERROR: health endpoint returned no JSON" >&2
  exit 1
fi

health_contract_diagnostics() {
  printf '%s\n' "$HEALTH_CONTRACT_JSON" |
    jq -c '{status, degraded_reasons, checks, features: {tor: .features.tor, i2p: .features.i2p}}' >&2 ||
    printf '%s\n' 'Health response could not be decoded as the documented JSON object.' >&2
}

HEALTH_CONTRACT_CORE_OK=''
HEALTH_CONTRACT_CORE_OK="$(printf '%s\n' "$HEALTH_CONTRACT_JSON" | jq -e --arg mode "$HEALTH_CONTRACT_MODE" '
  . as $health
  | ($health.checks | type == "object")
    and ($health.features | type == "object")
    and all(["database", "cache", "disk", "scheduler"][]; $health.checks[.] == "ok")
    and all($health.checks | to_entries[]; (.key == "tor" or .key == "i2p" or ($mode == "expected-dataset-degraded" and (.key == "cve_nvd" or .key == "blocklist_firehol_level1"))) or .value == "ok")
    and (($health.degraded_reasons // []) | length == 0)
' >/dev/null 2>&1 && printf true || printf false)"

if [ "$HEALTH_CONTRACT_CORE_OK" != true ]; then
  echo "ERROR: required core or non-overlay health checks are not all ok" >&2
  health_contract_diagnostics
  exit 1
fi

HEALTH_CONTRACT_FULL="$(printf '%s\n' "$HEALTH_CONTRACT_JSON" | jq -e '
  . as $health
  | $health.status == "healthy"
    and all($health.checks[]; . == "ok")
    and (if $health.features.tor.enabled == true then $health.features.tor.status == "healthy" and $health.checks.tor == "ok" else $health.features.tor.enabled == false and $health.features.tor.status == "disabled" and ($health.checks | has("tor") | not) end)
    and (if $health.features.i2p.enabled == true then $health.features.i2p.status == "healthy" and $health.checks.i2p == "ok" else $health.features.i2p.enabled == false and $health.features.i2p.status == "disabled" and ($health.checks | has("i2p") | not) end)
' >/dev/null 2>&1 && printf true || printf false)"

if [ "$HEALTH_CONTRACT_MODE" = full ]; then
  if [ "$HEALTH_CONTRACT_FULL" != true ]; then
    echo "ERROR: full health expected status healthy and every required enabled component ready" >&2
    health_contract_diagnostics
    exit 1
  fi
  echo "PASS: overall status and all required enabled health checks are healthy"
  exit 0
fi

if [ "$HEALTH_CONTRACT_MODE" = expected-dataset-degraded ]; then
  HEALTH_CONTRACT_DATASET_DEGRADED="$(printf '%s\n' "$HEALTH_CONTRACT_JSON" | jq -e '
    . as $health
    | $health.status == "degraded"
      and (([$health.checks.cve_nvd, $health.checks.blocklist_firehol_level1] | any(. == "error" or . == "degraded")))
      and all($health.checks | to_entries[]; (.key == "tor" or .key == "i2p") or ((.key == "cve_nvd" or .key == "blocklist_firehol_level1") and (.value == "error" or .value == "degraded")) or .value == "ok")
      and (if $health.features.tor.enabled == true then
             ($health.features.tor.status == "healthy" and $health.checks.tor == "ok")
             or ($health.features.tor.status == "starting" and $health.checks.tor == "ok")
             or ($health.features.tor.status == "unavailable" and $health.checks.tor == "degraded")
           else $health.features.tor.enabled == false and $health.features.tor.status == "disabled" and ($health.checks | has("tor") | not) end)
      and (if $health.features.i2p.enabled == true then
             ($health.features.i2p.status == "healthy" and $health.checks.i2p == "ok")
             or ($health.features.i2p.status == "starting" and $health.checks.i2p == "ok")
             or ($health.features.i2p.status == "unavailable" and $health.checks.i2p == "degraded")
           else $health.features.i2p.enabled == false and $health.features.i2p.status == "disabled" and ($health.checks | has("i2p") | not) end)
  ' >/dev/null 2>&1 && printf true || printf false)"
  if [ "$HEALTH_CONTRACT_DATASET_DEGRADED" != true ]; then
    echo "ERROR: expected non-critical dataset degradation did not match the documented health checks" >&2
    health_contract_diagnostics
    exit 1
  fi
  echo "EXPECTED DEGRADED: non-critical dataset checks are degraded; all core and other component checks were verified" >&2
  exit 0
fi

HEALTH_CONTRACT_PENDING="$(printf '%s\n' "$HEALTH_CONTRACT_JSON" | jq -e '
  (.features.tor.enabled == true and .features.tor.status != "healthy")
    or (.features.i2p.enabled == true and .features.i2p.status != "healthy")
' >/dev/null 2>&1 && printf true || printf false)"

HEALTH_CONTRACT_PENDING_VALID="$(printf '%s\n' "$HEALTH_CONTRACT_JSON" | jq -e '
  . as $health
  | (if $health.features.tor.enabled == true then
       ($health.features.tor.status == "healthy" and $health.checks.tor == "ok")
       or ($health.features.tor.status == "starting" and $health.checks.tor == "ok")
       or ($health.features.tor.status == "unavailable" and $health.checks.tor == "degraded")
     else $health.features.tor.enabled == false and $health.features.tor.status == "disabled" and ($health.checks | has("tor") | not) end)
    and (if $health.features.i2p.enabled == true then
       ($health.features.i2p.status == "healthy" and $health.checks.i2p == "ok")
       or ($health.features.i2p.status == "starting" and $health.checks.i2p == "ok")
       or ($health.features.i2p.status == "unavailable" and $health.checks.i2p == "degraded")
     else $health.features.i2p.enabled == false and $health.features.i2p.status == "disabled" and ($health.checks | has("i2p") | not) end)
    and ($health.status == "healthy" or $health.status == "degraded")
    and (($health.checks.tor == "degraded" or $health.checks.i2p == "degraded") == ($health.status == "degraded"))
' >/dev/null 2>&1 && printf true || printf false)"

if [ "$HEALTH_CONTRACT_PENDING" != true ] || [ "$HEALTH_CONTRACT_PENDING_VALID" != true ]; then
  echo "ERROR: outbound-network overlay skip does not match the documented degraded health contract" >&2
  health_contract_diagnostics
  exit 1
fi

echo "SKIP: outbound-network overlay health was unavailable; all core and other enabled checks passed, full health was not claimed" >&2
