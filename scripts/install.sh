#!/bin/bash
# @@License : MIT
# Vidveil Install Script
# OS/distro agnostic installer

set -eo pipefail

BINARY_NAME="vidveil"
REPO="apimgr/vidveil"
PROJECT_ORG="${REPO%%/*}"
INTERNAL_NAME="${BINARY_NAME}"
INSTALL_DIR="/usr/local/bin"
INSTALL_SCRIPT_PATH="${BASH_SOURCE[0]}"
if [[ "${INSTALL_SCRIPT_PATH}" != */* ]]; then
  INSTALL_SCRIPT_PATH="$(command -v -- "${INSTALL_SCRIPT_PATH}")"
fi
INSTALL_SCRIPT_DIR="$(cd -- "${INSTALL_SCRIPT_PATH%/*}" && pwd -P)"
INSTALL_PROJECT_ROOT="$(cd -- "${INSTALL_SCRIPT_DIR}/.." && pwd -P)"
INSTALL_CALLER_ROOT="$(pwd -P)"
TMP_ROOT="${TMPDIR:-${HOME}/.local/tmp}"
if [ -d "${TMP_ROOT}" ]; then
  TMP_ROOT="$(cd -- "${TMP_ROOT}" && pwd -P)"
elif [[ "${TMP_ROOT}" != /* ]]; then
  TMP_ROOT="${INSTALL_CALLER_ROOT}/${TMP_ROOT}"
fi
if [[ "${TMP_ROOT}/" == "${INSTALL_PROJECT_ROOT}/"* || "${TMP_ROOT}/" == "${INSTALL_CALLER_ROOT}/"* ]]; then
  TMP_ROOT="${HOME}/.local/tmp"
fi
PROJECT_TMP_DIR="${TMP_ROOT}/${PROJECT_ORG}/${INTERNAL_NAME}"
RUN_DIR=""
SHA256_FILE=""
TMP_FILE=""
OS=""
ARCH=""
VERSION=""
RELEASE_TAG=""

# Colors
RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
NC='\033[0m'

__info() { printf '%b\n' "${GREEN}[INFO]${NC} $1"; }
__warn() { printf '%b\n' "${YELLOW}[WARN]${NC} $1"; }
__error() {
  printf '%b\n' "${RED}[ERROR]${NC} $1"
  exit 1
}

__cleanup() {
  if [ -n "${RUN_DIR}" ] && [ -d "${RUN_DIR}" ]; then
    rm -r -- "${RUN_DIR}"
  fi
}

# Detect OS and architecture
__detect_platform() {
  OS=$(uname -s | tr '[:upper:]' '[:lower:]')
  ARCH=$(uname -m)

  case "$ARCH" in
    x86_64 | amd64) ARCH="amd64" ;;
    aarch64 | arm64) ARCH="arm64" ;;
    *) __error "Unsupported architecture: $ARCH" ;;
  esac

  case "$OS" in
    linux) OS="linux" ;;
    darwin) OS="darwin" ;;
    freebsd) OS="freebsd" ;;
    *) __error "Unsupported OS: $OS" ;;
  esac

  __info "Detected platform: $OS/$ARCH"
}

# Check for required tools
__check_deps() {
  for cmd in curl tar; do
    if ! command -v -- "$cmd" &>/dev/null; then
      __error "Required command not found: $cmd"
    fi
  done
  if ! command -v sha256sum &>/dev/null && ! command -v shasum &>/dev/null; then
    __error "Required SHA-256 tool not found: install sha256sum or shasum"
  fi
}

# Compute the SHA-256 of a file (portable: sha256sum on Linux, shasum on macOS/BSD)
__sha256_of() {
  if command -v sha256sum &>/dev/null; then
    sha256sum "$1" | awk '{print $1}'
  else
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}

# Return a release asset URL using the exact tag returned by the release API.
__release_asset_url() {
  printf 'https://github.com/%s/releases/download/%s/%s' "$REPO" "$RELEASE_TAG" "$1"
}

# Download the release sha256.txt manifest once (mandatory per AI.md PART 8/22).
__fetch_sha256_manifest() {
  local SHA256_URL
  SHA256_URL=$(__release_asset_url "sha256.txt")
  SHA256_FILE="${RUN_DIR}/sha256.txt"
  if ! curl -q -LSsf "$SHA256_URL" -o "$SHA256_FILE"; then
    __error "Could not download sha256.txt - refusing to install unverified binary"
  fi
}

# Verify a downloaded file against its sha256.txt entry.
# __verify_checksum <file> <asset_name>
__verify_checksum() {
  local file="$1" asset="$2" expected actual
  expected=$(awk -v a="$asset" '$2 == a {print $1}' "$SHA256_FILE")
  if [ -z "$expected" ]; then
    __error "No checksum entry for $asset - refusing to install unverified binary"
  fi
  actual=$(__sha256_of "$file")
  if [ "$expected" != "$actual" ]; then
    __error "Checksum mismatch for $asset (expected $expected, got $actual)"
  fi
  __info "Verified checksum for $asset"
}

# Get latest release version
__get_latest_version() {
  RELEASE_TAG=$(curl -q -LSsf "https://api.github.com/repos/$REPO/releases/latest" | sed -nE 's/.*"tag_name"[[:space:]]*:[[:space:]]*"([^"]+)".*/\1/p' | head -n 1)
  if [ -z "$RELEASE_TAG" ]; then
    __error "Could not determine latest version"
  fi
  VERSION="${RELEASE_TAG#[vV]}"
  __info "Latest version: $VERSION"
}

# Download and install binaries (server + CLI per AI.md PART 8)
__install_binary() {
  local DOWNLOAD_URL CLI_URL
  # Install server binary
  DOWNLOAD_URL=$(__release_asset_url "${BINARY_NAME}-${OS}-${ARCH}")
  __info "Downloading server from: $DOWNLOAD_URL"

  TMP_FILE="${RUN_DIR}/${BINARY_NAME}-${OS}-${ARCH}"
  if ! curl -q -LSsf "$DOWNLOAD_URL" -o "$TMP_FILE"; then
    __error "Server download failed"
  fi

  __verify_checksum "$TMP_FILE" "${BINARY_NAME}-${OS}-${ARCH}"

  chmod +x "$TMP_FILE"

  if [ -w "$INSTALL_DIR" ]; then
    mv "$TMP_FILE" "$INSTALL_DIR/$BINARY_NAME"
  else
    __info "Elevated permissions required for installation"
    sudo mv "$TMP_FILE" "$INSTALL_DIR/$BINARY_NAME"
  fi

  __info "Installed server to $INSTALL_DIR/$BINARY_NAME"

  # Install CLI binary (required per AI.md PART 8)
  CLI_URL=$(__release_asset_url "${BINARY_NAME}-cli-${OS}-${ARCH}")
  __info "Downloading CLI from: $CLI_URL"

  TMP_FILE="${RUN_DIR}/${BINARY_NAME}-cli-${OS}-${ARCH}"
  if ! curl -q -LSsf "$CLI_URL" -o "$TMP_FILE"; then
    __error "CLI download failed - refusing to install without the required client binary"
  fi

  __verify_checksum "$TMP_FILE" "${BINARY_NAME}-cli-${OS}-${ARCH}"

  chmod +x "$TMP_FILE"

  if [ -w "$INSTALL_DIR" ]; then
    mv "$TMP_FILE" "$INSTALL_DIR/${BINARY_NAME}-cli"
  else
    sudo mv "$TMP_FILE" "$INSTALL_DIR/${BINARY_NAME}-cli"
  fi

  __info "Installed CLI to $INSTALL_DIR/${BINARY_NAME}-cli"
}

# Verify installation
__verify() {
  if command -v -- "$BINARY_NAME" &>/dev/null; then
    __info "Installation successful!"
    "$BINARY_NAME" --version
  else
    __warn "Binary installed but not in PATH"
    __info "You may need to add $INSTALL_DIR to your PATH"
  fi
}

# Main
__main() {
  __info "Installing $BINARY_NAME..."

  mkdir -p "${PROJECT_TMP_DIR}/runs"
  RUN_DIR="$(mktemp -d "${PROJECT_TMP_DIR}/runs/${INTERNAL_NAME}-XXXXXX")"
  trap __cleanup EXIT

  __check_deps
  __detect_platform
  __get_latest_version
  __fetch_sha256_manifest
  __install_binary
  __verify

  echo ""
  __info "Run '$BINARY_NAME --help' for usage information"
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
  __main "$@"
fi
