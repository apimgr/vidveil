#!/bin/sh
# @@License : MIT
# Verify container log filters redact credentials printed during startup.

set -eu

actual="$(printf '%s\n' \
  'Admin token (shown once): adm_TESTVALUE' \
  'Authorization: Bearer own_TESTVALUE' \
  'password=secret_TESTVALUE' |
  sed -E \
    -e 's/((Admin )?[Tt]oken[^:]*: ).*/\1xxxxx/' \
    -e 's/(Bearer[[:space:]]+)[^[:space:]]+/\1xxxxx/Ig' \
    -e 's/((token|password|secret)[=:][[:space:]]*)[^[:space:],"]+/\1xxxxx/Ig' \
    -e 's/(adm|own)_[A-Za-z0-9]+/xxxxx/g')"
expected="$(printf '%s\n' \
  'Admin token (shown once): xxxxx' \
  'Authorization: Bearer xxxxx' \
  'password=xxxxx')"

if [ "$actual" != "$expected" ]; then
  printf 'Log redaction mismatch:\n%s\n' "$actual" >&2
  exit 1
fi

echo 'Log redaction checks passed.'
