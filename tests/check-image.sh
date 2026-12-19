#!/bin/sh
# @@License : MIT
# Validate a built container image against AI.md PART 26.

set -e

if [ "$#" -ne 1 ]; then
  echo "Usage: $0 IMAGE_REF" >&2
  exit 2
fi

if ! command -v docker >/dev/null 2>&1 || ! command -v curl >/dev/null 2>&1 || ! command -v jq >/dev/null 2>&1; then
  echo "ERROR: docker, curl, and jq are required to check the image" >&2
  exit 69
fi

CHECK_IMAGE_REF="$1"
CHECK_IMAGE_SUFFIX="$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')"
CHECK_PACKAGE_CONTAINER="vidveil-${CHECK_IMAGE_SUFFIX}"
CHECK_HEALTH_CONTAINER="vidveil-$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')"

if ! docker image inspect "$CHECK_IMAGE_REF" >/dev/null 2>&1; then
  docker pull "$CHECK_IMAGE_REF"
fi

docker run --rm --name "$CHECK_PACKAGE_CONTAINER" --entrypoint sh "$CHECK_IMAGE_REF" -c \
  'for c in bash curl tor i2pd tini; do command -v "$c" >/dev/null || exit 1; done; test -s /etc/ssl/certs/ca-certificates.crt; test -f /usr/share/zoneinfo/America/New_York'

trap 'docker stop "$CHECK_HEALTH_CONTAINER" >/dev/null 2>&1 || true' EXIT
docker run -d --rm --name "$CHECK_HEALTH_CONTAINER" -p '127.0.0.1::80' "$CHECK_IMAGE_REF" >/dev/null
CHECK_HEALTH_PORT="$(docker port "$CHECK_HEALTH_CONTAINER" 80/tcp | sed 's/.*://')"
trap 'exit 130' INT
trap 'exit 143' TERM

CHECK_OUTBOUND=false
for CHECK_URL in https://check.torproject.org/ https://example.com/; do
  if docker exec "$CHECK_HEALTH_CONTAINER" curl -q -LSsf --connect-timeout 3 --max-time 5 "$CHECK_URL" -o /dev/null 2>/dev/null; then
    CHECK_OUTBOUND=true
    break
  fi
done

if [ "$CHECK_OUTBOUND" = true ]; then
  echo "Image outbound HTTPS probe passed: $CHECK_IMAGE_REF"
else
  echo "Image outbound HTTPS probe failed: $CHECK_IMAGE_REF"
fi

CHECK_LAST_STATUS=""
CHECK_ATTEMPT=0
while [ "$CHECK_ATTEMPT" -lt 180 ]; do
  CHECK_ATTEMPT=$((CHECK_ATTEMPT + 1))
  CHECK_HEALTH_JSON="$(curl -q -LSsf --connect-timeout 2 --max-time 5 -H 'Accept: application/json' \
    "http://127.0.0.1:${CHECK_HEALTH_PORT}/api/v1/server/healthz" 2>/dev/null || true)"
  CHECK_LAST_STATUS="$(printf '%s' "$CHECK_HEALTH_JSON" | jq -r '.features.tor.status // empty' 2>/dev/null || true)"
  if [ "$CHECK_LAST_STATUS" = healthy ]; then
    echo "Image Tor health check passed: $CHECK_IMAGE_REF"
    exit 0
  fi
  if [ "${REQUIRE_OVERLAY:-0}" != 1 ] && [ "$CHECK_OUTBOUND" = false ] && { [ "$CHECK_LAST_STATUS" = starting ] || [ "$CHECK_LAST_STATUS" = unavailable ]; }; then
    echo "SKIP: no outbound network; Tor status is $CHECK_LAST_STATUS" >&2
    exit 0
  fi
  sleep 1
done
echo "ERROR: Tor did not become healthy within 180 seconds (status: ${CHECK_LAST_STATUS:-missing})" >&2
docker exec "$CHECK_HEALTH_CONTAINER" sh -c \
  'if [ -r /data/log/vidveil/tor.log ]; then tail -n 100 /data/log/vidveil/tor.log; else echo "Tor log is unavailable"; fi' 2>/dev/null |
  sed -E \
    -e 's/((Admin )?[Tt]oken[^:]*: ).*/\1xxxxx/' \
    -e 's/(Bearer[[:space:]]+)[^[:space:]]+/\1xxxxx/Ig' \
    -e 's/((token|password|secret)[=:][[:space:]]*)[^[:space:],"]+/\1xxxxx/Ig' \
    -e 's/(adm|own)_[A-Za-z0-9]+/xxxxx/g' >&2 || true
docker logs --tail 100 "$CHECK_HEALTH_CONTAINER" 2>/dev/null |
  sed -E \
    -e 's/((Admin )?[Tt]oken[^:]*: ).*/\1xxxxx/' \
    -e 's/(Bearer[[:space:]]+)[^[:space:]]+/\1xxxxx/Ig' \
    -e 's/((token|password|secret)[=:][[:space:]]*)[^[:space:],"]+/\1xxxxx/Ig' \
    -e 's/(adm|own)_[A-Za-z0-9]+/xxxxx/g' >&2 || true
exit 1
