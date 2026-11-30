#!/bin/bash
# @@License : MIT
# Generate LICENSE.md with embedded third-party licenses
# Per AI.md PART 2 lines 3174-3340

set -eo pipefail

PROJECTDIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$PROJECTDIR"
PROJECT_NAME="$(sed -n 's/^project_name:[[:space:]]*//p' IDEA.md | head -n1 | tr -d '[:space:]')"
PROJECT_ORG="$(sed -n 's/^project_org:[[:space:]]*//p' IDEA.md | head -n1 | tr -d '[:space:]')"
INTERNAL_NAME="$(sed -n 's/^internal_name:[[:space:]]*//p' IDEA.md | head -n1 | tr -d '[:space:]')"
PROJECT_NAME="${PROJECT_NAME:-$(basename "$PROJECTDIR")}"
PROJECT_ORG="${PROJECT_ORG:-$(basename "$(dirname "$PROJECTDIR")")}"
INTERNAL_NAME="${INTERNAL_NAME:-${PROJECT_NAME}}"

echo "Generating LICENSE.md with embedded dependencies..."

# Create the disposable report directory beneath the canonical project temp root.
TMP_ROOT="${TMPDIR:-${HOME}/.local/tmp}"
PROJECT_TMP_DIR="${TMP_ROOT}/${PROJECT_ORG}/${INTERNAL_NAME}"
mkdir -p "${PROJECT_TMP_DIR}/runs" "${PROJECT_TMP_DIR}/go/mod" "${PROJECT_TMP_DIR}/go/build"
TEMP_DIR="$(mktemp -d "${PROJECT_TMP_DIR}/runs/${INTERNAL_NAME}-XXXXXX")"
trap 'rm -r -- "$TEMP_DIR"' EXIT

# Use casjaysdev/go:latest per PART 26 (Go projects)
docker run --rm -v "$PWD":/build -v "${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR}" -w /build \
  -e GOMODCACHE="${PROJECT_TMP_DIR}/go/mod" -e GOCACHE="${PROJECT_TMP_DIR}/go/build" \
  casjaysdev/go:latest sh -c '
  go-licenses csv ./... 2>/dev/null | sort
' >"$TEMP_DIR/licenses.csv"

echo "Found $(cat "$TEMP_DIR/licenses.csv" | wc -l) dependencies"

# Create LICENSE.md with embedded licenses
cat >LICENSE.md <<'EOF'
MIT License

Copyright (c) 2025 apimgr

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.

---

## Embedded Licenses

This software includes the following third-party libraries:

EOF

{
  echo "---"
  echo ""
  echo "### Dependencies List"
  echo ""
  echo "The following open-source libraries are used:"
  echo ""
} >>LICENSE.md

while IFS=, read -r package _url license; do
  echo "- **${package}** - ${license}" >>LICENSE.md
done <"$TEMP_DIR/licenses.csv"

echo "" >>LICENSE.md
echo "Full license texts for each dependency can be found in their respective repositories." >>LICENSE.md

echo "LICENSE.md generated successfully"
echo "NOTE: Manual verification recommended for compliance"
