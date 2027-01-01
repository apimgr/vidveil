#!/usr/bin/env bash
# @@License : MIT
# Vidveil Content Negotiation Tests
# Per AI.md PART 28: Every route tested with ALL applicable Accept headers
# Usage: BASE_URL=http://localhost:8080 EXEC_PREFIX="docker exec container" ./tests/test_content_negotiation.sh

set -eo pipefail

VIDVEIL_RUN_ID="${VIDVEIL_RUN_ID:-$(head -c6 /dev/urandom | od -An -tx1 | tr -d ' \n' | cut -c1-8)}"

BASE_URL="${BASE_URL:-http://localhost:8080}"
# EXEC_PREFIX: prefix before curl for remote exec (e.g. "docker exec vidveil-test" or "incus exec instance --")
EXEC_PREFIX="${EXEC_PREFIX:-}"

RED='\033[0;31m'
GREEN='\033[0;32m'
BLUE='\033[0;34m'
NC='\033[0m'

TESTS_RUN=0
TESTS_PASSED=0
TESTS_FAILED=0

__pass() {
  echo -e "  ${GREEN}+${NC} $1"
  TESTS_PASSED=$((TESTS_PASSED + 1))
  TESTS_RUN=$((TESTS_RUN + 1))
}

__fail() {
  echo -e "  ${RED}x${NC} $1"
  TESTS_FAILED=$((TESTS_FAILED + 1))
  TESTS_RUN=$((TESTS_RUN + 1))
}

__info() {
  echo -e "${BLUE}>${NC} $1"
}

# Run curl with optional exec prefix
__run_curl() {
  if [ -n "$EXEC_PREFIX" ]; then
    $EXEC_PREFIX curl "$@" 2>/dev/null
  else
    curl "$@" 2>/dev/null
  fi
}

# Test an endpoint returns 2xx with a given Accept header
# mode: "" (default) or "browser" (send a browser User-Agent). cookie is an
# optional Cookie header for routes protected by age verification.
__test_accept() {
  local description="$1"
  local accept="$2"
  local url="${BASE_URL}$3"
  local mode="${4:-}"
  local cookie="${5:-}"

  local response status content_type expected_type
  local -a curl_args=(-q -LSs -o /dev/null -w $'%{http_code}\t%{content_type}' -H "Accept: ${accept}")
  if [ "$mode" = "browser" ]; then
    curl_args+=(-H "User-Agent: Mozilla/5.0")
  fi
  if [ -n "$cookie" ]; then
    curl_args+=(-b "$cookie")
  fi
  response=$(__run_curl "${curl_args[@]}" "${url}" || true)
  status="${response%%$'\t'*}"
  content_type="${response#*$'\t'}"
  case "$status" in
    2[0-9][0-9] | 3[0-9][0-9])
      expected_type="${accept%%,*}"
      case "${content_type%%;*}" in
        "${expected_type}") __pass "${description} [Accept: ${accept}] → ${status} (${content_type})" ;;
        *) __fail "${description} [Accept: ${accept}] → ${status} (Content-Type ${content_type}, expected ${expected_type})" ;;
      esac
      ;;
    *)
      __fail "${description} [Accept: ${accept}] → ${status} (expected 2xx)"
      ;;
  esac
}

# Test an expected error response still honors the requested representation.
__test_error_accept() {
  local description="$1"
  local accept="$2"
  local method="$3"
  local path="$4"
  local expected_status="$5"
  local body="${6:-}"
  local mode="${7:-}"
  local cookie="${8:-}"
  local response status content_type expected_type
  local -a curl_args=(-q -LSs -o /dev/null -w $'%{http_code}\t%{content_type}' -H "Accept: ${accept}" -X "${method}")

  if [ "${mode}" = "browser" ]; then
    curl_args+=(-H 'User-Agent: Mozilla/5.0')
  fi
  if [ -n "${cookie}" ]; then
    curl_args+=(-b "${cookie}")
  fi
  if [ -n "${body}" ]; then
    curl_args+=(-H 'Content-Type: application/json' --data-binary "${body}")
  fi
  response=$(__run_curl "${curl_args[@]}" "${BASE_URL}${path}" || true)
  status="${response%%$'\t'*}"
  content_type="${response#*$'\t'}"
  expected_type="${accept%%,*}"
  case "|${expected_status}|" in
    *"|${status}|"*) status_matches=true ;;
    *) status_matches=false ;;
  esac
  if [ "${status_matches}" = true ] && [ "${content_type%%;*}" = "${expected_type}" ]; then
    __pass "${description} [Accept: ${accept}] → ${status} (${content_type})"
  else
    __fail "${description} [Accept: ${accept}] → ${status} (${content_type}); expected ${expected_status} and ${expected_type}"
  fi
}

# Test a .txt URL returns 2xx
__test_txt() {
  local description="$1"
  local path="$2"

  local status
  status=$(__run_curl -q -LSsf -o /dev/null -w "%{http_code}" "${BASE_URL}${path}" || true)
  case "$status" in
    2[0-9][0-9] | 3[0-9][0-9])
      __pass "${description} → ${status}"
      ;;
    *)
      __fail "${description} → ${status} (expected 2xx)"
      ;;
  esac
}

# Test that response body contains a pattern
# mode and cookie: see __test_accept() above.
__test_body() {
  local description="$1"
  local accept="$2"
  local path="$3"
  local pattern="$4"
  local mode="${5:-}"
  local cookie="${6:-}"

  local body
  local -a curl_args=(-q -LSsf -H "Accept: ${accept}")
  if [ "$mode" = "browser" ]; then
    curl_args+=(-H "User-Agent: Mozilla/5.0")
  fi
  if [ -n "$cookie" ]; then
    curl_args+=(-b "$cookie")
  fi
  body=$(__run_curl "${curl_args[@]}" "${BASE_URL}${path}" || echo "")
  if grep -qi -- "$pattern" <<<"$body"; then
    __pass "${description} [Accept: ${accept}] body matches '${pattern}'"
  else
    __fail "${description} [Accept: ${accept}] body does not match '${pattern}' (got: ${body:0:100})"
  fi
}

echo "Vidveil Content Negotiation Tests"
echo "=================================="
echo "Base URL: ${BASE_URL}"
echo

# ---------------------------------------------------------------------------
# SECTION 1: Frontend routes — text/html + text/plain required per PART 28
# ---------------------------------------------------------------------------
__info "Frontend routes — text/html and text/plain"

__test_body "/" "text/html" "/" "<!DOCTYPE html\|<html" "browser" "age_verified=1"
__test_accept "/" "text/plain" "/" "" "age_verified=1"
__test_body "/" "application/json" "/" '"ok"' "" "age_verified=1"
__test_body "/search" "text/html" "/search?q=test" "<!DOCTYPE html\|<html" "browser" "age_verified=1"
__test_accept "/search" "text/plain" "/search?q=test" "" "age_verified=1"
__test_accept "/server/preferences" "text/html" "/server/preferences" "browser" "age_verified=1"
__test_accept "/server/preferences" "text/plain" "/server/preferences" "" "age_verified=1"
__test_accept "/favorites" "text/html" "/favorites" "browser" "age_verified=1"
__test_accept "/favorites" "text/plain" "/favorites" "" "age_verified=1"
__test_body "/favorites" "application/json" "/favorites" '"ok"' "" "age_verified=1"
__test_accept "/age-verify" "text/html" "/age-verify"
__test_accept "/age-verify" "text/plain" "/age-verify"
__test_accept "/server/about" "text/html" "/server/about" "browser"
__test_accept "/server/about" "text/plain" "/server/about"
__test_accept "/server/privacy" "text/html" "/server/privacy" "browser"
__test_accept "/server/privacy" "text/plain" "/server/privacy"
__test_accept "/server/contact" "text/html" "/server/contact" "browser"
__test_accept "/server/contact" "text/plain" "/server/contact"
__test_accept "/server/help" "text/html" "/server/help" "browser"
__test_accept "/server/help" "text/plain" "/server/help"
__test_accept "/server/help/mcp" "text/html" "/server/help/mcp" "browser"
__test_accept "/server/help/mcp" "text/plain" "/server/help/mcp"
__test_accept "/server/preferences/tokens" "text/html" "/server/preferences/tokens" "browser"
__test_accept "/server/preferences/tokens" "text/plain" "/server/preferences/tokens"
__test_accept "/server/terms" "text/html" "/server/terms" "browser"
__test_accept "/server/terms" "text/plain" "/server/terms"
__test_accept "/server/dpo" "text/html" "/server/dpo" "browser"
__test_accept "/server/dpo" "text/plain" "/server/dpo"
__test_accept "/server/security" "text/html" "/server/security" "browser"
__test_accept "/server/security" "text/plain" "/server/security"
__test_accept "/server/security/policy" "text/html" "/server/security/policy" "browser"
__test_accept "/server/security/policy" "text/plain" "/server/security/policy"
__test_accept "/server/docs/swagger" "text/html" "/server/docs/swagger" "browser"
__test_accept "/server/docs/swagger" "text/plain" "/server/docs/swagger"
__test_accept "/server/docs/graphql" "text/html" "/server/docs/graphql" "browser"
__test_accept "/server/docs/graphql" "text/plain" "/server/docs/graphql"
echo

# ---------------------------------------------------------------------------
# SECTION 2: API routes — application/json + text/plain required per PART 28
# ---------------------------------------------------------------------------
__info "API routes — application/json and text/plain"

__test_body "/api/v1/engines" "application/json" "/api/v1/engines" '"ok"'
__test_accept "/api/v1/engines" "text/plain" "/api/v1/engines"
__test_accept "/api/v1/homepage" "application/json" "/api/v1/homepage"
__test_accept "/api/v1/homepage" "text/plain" "/api/v1/homepage"
__test_accept "/api/v1/engines/health" "application/json" "/api/v1/engines/health"
__test_accept "/api/v1/engines/health" "text/plain" "/api/v1/engines/health"
__test_body "/api/v1/bangs" "application/json" "/api/v1/bangs" '"ok"'
__test_accept "/api/v1/bangs" "text/plain" "/api/v1/bangs"
__test_body "/api/v1/bangs/autocomplete" "application/json" "/api/v1/bangs/autocomplete?q=!p" '"ok"'
__test_accept "/api/v1/bangs/autocomplete" "text/plain" "/api/v1/bangs/autocomplete?q=!p"
__test_body "/api/v1/stats" "application/json" "/api/v1/stats" '"ok"'
__test_accept "/api/v1/stats" "text/plain" "/api/v1/stats"
__test_body "/api/v1/version" "application/json" "/api/v1/version" '"version"\|"ok"'
__test_accept "/api/v1/version" "text/plain" "/api/v1/version"
__test_error_accept "Search missing query" "application/json" "GET" "/api/v1/search" "400"
__test_error_accept "Search missing query" "text/plain" "GET" "/api/v1/search" "400"
__test_error_accept "Batch search rejects an empty batch" "application/json" "POST" "/api/v1/search/batch" "400" '{"queries":[]}'
__test_error_accept "Batch search rejects an empty batch" "text/plain" "POST" "/api/v1/search/batch" "400" '{"queries":[]}'
__test_error_accept "Engine detail rejects an unknown engine" "application/json" "GET" "/api/v1/engines/vidveil-test-missing" "404"
__test_error_accept "Engine detail rejects an unknown engine" "text/plain" "GET" "/api/v1/engines/vidveil-test-missing" "404"
__test_error_accept "Thumbnail proxy rejects a missing URL" "application/json" "GET" "/api/v1/proxy/thumbnails" "400"
__test_error_accept "Thumbnail proxy error honors text representation" "text/plain" "GET" "/api/v1/proxy/thumbnails" "400"
__test_error_accept "Video proxy rejects a missing URL" "application/json" "GET" "/api/v1/proxy/videos" "400"
__test_error_accept "Video proxy error honors text representation" "text/plain" "GET" "/api/v1/proxy/videos" "400"
__test_error_accept "CLI download rejects an invalid filename" "application/json" "GET" "/api/v1/cli/binaries/invalid" "404"
__test_error_accept "CLI download error honors text representation" "text/plain" "GET" "/api/v1/cli/binaries/invalid" "404"
__test_error_accept "Favorites list requires an owner token" "application/json" "GET" "/api/v1/favorites" "401"
__test_error_accept "Favorites list requires an owner token" "text/plain" "GET" "/api/v1/favorites" "401"
__test_error_accept "Favorites import requires an owner token" "application/json" "POST" "/api/v1/favorites/import" "401"
__test_error_accept "Favorites import requires an owner token" "text/plain" "POST" "/api/v1/favorites/import" "401"
__test_error_accept "Favorites export requires an owner token" "application/json" "GET" "/favorites/export" "403" "" "browser" "age_verified=1"
__test_error_accept "Favorites export error honors text representation" "text/plain" "GET" "/favorites/export" "403" "" "browser" "age_verified=1"
__test_body "/api/v1/server/healthz" "application/json" "/api/v1/server/healthz" '"status"\|"ok"'
__test_accept "/api/v1/server/healthz" "text/plain" "/api/v1/server/healthz"
__test_body "/api/v1/server/about" "application/json" "/api/v1/server/about" '"ok"'
__test_accept "/api/v1/server/about" "text/plain" "/api/v1/server/about"
__test_body "/api/v1/server/privacy" "application/json" "/api/v1/server/privacy" '"ok"'
__test_accept "/api/v1/server/privacy" "text/plain" "/api/v1/server/privacy"
__test_body "/api/v1/server/help" "application/json" "/api/v1/server/help" '"ok"'
__test_accept "/api/v1/server/help" "text/plain" "/api/v1/server/help"
__test_body "/api/v1/server/help/mcp" "application/json" "/api/v1/server/help/mcp" '"ok"'
__test_accept "/api/v1/server/help/mcp" "text/plain" "/api/v1/server/help/mcp"
__test_body "/api/healthz" "application/json" "/api/healthz" '"status"\|"ok"'
__test_accept "/api/healthz" "text/plain" "/api/healthz"
__test_body "/server/healthz" "application/json" "/server/healthz" '"status"\|"ok"'
__test_accept "/server/healthz" "text/plain" "/server/healthz"
__test_accept "/server/healthz" "text/html" "/server/healthz" "browser"
__test_body "/api/autodiscover" "application/json" "/api/autodiscover" '"data"'
__test_accept "/api/autodiscover" "text/plain" "/api/autodiscover"

# Route-registry read operations with a stable, local response. The search
# endpoints are excluded here because they invoke external video providers;
# their failure and representation paths are covered separately. Owner/service
# authenticated routes are tested in the token E2E flow and their missing-token
# rejection is asserted below.
public_api_reads=(
  "/api/v1"
  "/api/v1/engines/pornhub"
  "/api/v1/server/dpo"
  "/api/v1/server/contact"
  "/api/v1/server/terms"
  "/api/v1/server/security"
  "/api/v1/server/security/policy"
  "/api/v1/server/security/thanks"
  "/api/v1/server/preferences"
  "/api/v1/server/preferences/sync"
  "/api/v1/server/preferences/sync/import?theme=dark&lang=en"
)
for route in "${public_api_reads[@]}"; do
  __test_accept "${route}" "application/json" "${route}"
  __test_accept "${route}" "text/plain" "${route}"
done

# These routes are explicitly non-text or conditional in the route registry:
# Swagger spec and GraphQL/MCP set SkipText; metrics require service auth and
# are configuration-gated; proxy and CLI routes stream binary data. Check the
# auth gate for the read-only token routes here; their authorized lifecycle is
# covered by the browser/API owner-token E2E scenarios.
__test_error_accept "Server auth check requires a bearer token" "application/json" "GET" "/api/v1/server/auth/check" "401"
__test_error_accept "Server auth check requires a bearer token" "text/plain" "GET" "/api/v1/server/auth/check" "401"
__test_error_accept "Owner token list requires a bearer token" "application/json" "GET" "/api/v1/server/preferences/tokens" "401"
__test_error_accept "Owner token list requires a bearer token" "text/plain" "GET" "/api/v1/server/preferences/tokens" "401"

# Every owner-authenticated mutation is checked at the auth boundary. The
# request intentionally has no credential, so no state can be changed.
owner_routes=(
  "POST|/api/v1/favorites/import"
  "DELETE|/api/v1/favorites/1"
  "DELETE|/api/v1/favorites"
  "POST|/api/v1/server/preferences/tokens"
  "POST|/api/v1/server/preferences/tokens/primary/reveal"
  "POST|/api/v1/server/preferences/tokens/primary/rotate"
  "DELETE|/api/v1/server/preferences/tokens/primary"
  "POST|/api/v1/server/preferences/tokens/1/reveal"
  "POST|/api/v1/server/preferences/tokens/1/rotate"
  "PATCH|/api/v1/server/preferences/tokens/1"
  "DELETE|/api/v1/server/preferences/tokens/1"
)
for route in "${owner_routes[@]}"; do
  method="${route%%|*}"
  path="${route#*|}"
  __test_error_accept "Owner route ${method} ${path} requires a bearer token" "application/json" "${method}" "${path}" "401|429"
  __test_error_accept "Owner route ${method} ${path} requires a bearer token" "text/plain" "${method}" "${path}" "401|429"
done

# Browser-only token actions must keep the same negotiated error behavior as
# the API routes when no owner cookie is present.
browser_owner_routes=(
  "/server/preferences/token/restore"
  "/server/preferences/token/create"
  "/server/preferences/token/reveal"
  "/server/preferences/token/rotate"
  "/server/preferences/token/revoke"
)
for path in "${browser_owner_routes[@]}"; do
  __test_error_accept "Browser owner route POST ${path} requires an owner token" "text/html" "POST" "${path}" "403" "" "browser" "age_verified=1"
  __test_error_accept "Browser owner route POST ${path} error honors text representation" "text/plain" "POST" "${path}" "403" "" "browser" "age_verified=1"
done

# Stable validation failures exercise public write routes without sending
# email, creating reports, or persisting preferences.
__test_error_accept "Contact submission rejects an empty form" "application/json" "POST" "/api/v1/server/contact" "400"
__test_error_accept "Contact submission rejects an empty form" "text/plain" "POST" "/api/v1/server/contact" "400"
__test_error_accept "Preferences reject an empty update" "application/json" "POST" "/api/v1/server/preferences" "400" '{}'
__test_error_accept "Preferences reject an empty update" "text/plain" "POST" "/api/v1/server/preferences" "400" '{}'

__test_accept "OpenAPI document" "application/json" "/api/v1/server/swagger"
__test_accept "GraphQL GET query" "application/json" "/api/v1/server/graphql?query=%7B%20health%20%7B%20status%20%7D%20%7D"

echo

# ---------------------------------------------------------------------------
# SECTION 3: .txt endpoints — plain text required per PART 28
# ---------------------------------------------------------------------------
__info ".txt endpoints and well-known files"

__test_txt "robots.txt" "/robots.txt"
__test_txt "humans.txt" "/humans.txt"
__test_txt "security.txt" "/.well-known/security.txt"
# pgp-key.asc returns 404 until a PGP keypair is generated (per AI.md PART 11)
PGP_STATUS=$(__run_curl -q -LSs -o /dev/null -w "%{http_code}" "${BASE_URL}/.well-known/pgp-key.asc" || true)
if [ "$PGP_STATUS" = "200" ] || [ "$PGP_STATUS" = "404" ]; then
  __pass ".well-known/pgp-key.asc (HTTP ${PGP_STATUS})"
else
  __fail ".well-known/pgp-key.asc (expected 200 or 404, got ${PGP_STATUS})"
fi

# Only the AI.md-allowlisted .well-known files are served — everything else
# (including change-password and vidveil.json) must 404 (PART 14 allowlist).
CHANGEPW_STATUS=$(__run_curl -q -LSs -o /dev/null -w "%{http_code}" "${BASE_URL}/.well-known/change-password" || true)
if [ "$CHANGEPW_STATUS" = "404" ]; then
  __pass ".well-known/change-password not allowlisted (HTTP 404)"
else
  __fail ".well-known/change-password (expected 404, got ${CHANGEPW_STATUS})"
fi

VIDVEILJSON_STATUS=$(__run_curl -q -LSs -o /dev/null -w "%{http_code}" "${BASE_URL}/.well-known/vidveil.json" || true)
if [ "$VIDVEILJSON_STATUS" = "404" ]; then
  __pass ".well-known/vidveil.json not allowlisted (HTTP 404)"
else
  __fail ".well-known/vidveil.json (expected 404, got ${VIDVEILJSON_STATUS})"
fi
__test_txt "/server/healthz.txt" "/server/healthz.txt"
__test_txt "/api/v1/engines.txt" "/api/v1/engines.txt"
__test_txt "/api/v1/bangs.txt" "/api/v1/bangs.txt"
__test_txt "/api/v1/stats.txt" "/api/v1/stats.txt"
__test_txt "/api/v1/search.txt" "/api/v1/search.txt?q=test"
__test_txt "/manifest.json" "/manifest.json"
__test_txt "/sw.js" "/sw.js"
__test_txt "/sitemap.xml" "/sitemap.xml"

REPORT_STATUS=$(__run_curl -q -LSs -o /dev/null -w "%{http_code}" \
  -H 'Content-Type: application/reports+json' --data-binary '[]' \
  "${BASE_URL}/api/v1/server/reports/default" || true)
if [ "${REPORT_STATUS}" = "204" ]; then
  __pass "Browser report intake accepts a JSON report (HTTP 204)"
else
  __fail "Browser report intake (expected HTTP 204, got ${REPORT_STATUS})"
fi

echo

# ---------------------------------------------------------------------------
# Summary
# ---------------------------------------------------------------------------
echo "=================================="
echo "Content Negotiation Results"
echo -e "Tests run:    ${TESTS_RUN}"
echo -e "${GREEN}Passed:       ${TESTS_PASSED}${NC}"
if [ "${TESTS_FAILED}" -gt 0 ]; then
  echo -e "${RED}Failed:       ${TESTS_FAILED}${NC}"
  exit 1
else
  echo -e "${GREEN}All content negotiation tests passed!${NC}"
  exit 0
fi
