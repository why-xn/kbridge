#!/bin/sh
# kbridge CLI installer. Usage:
#   curl -fsSL https://raw.githubusercontent.com/why-xn/kbridge/master/install.sh | sh
#   KBRIDGE_VERSION=v0.4.0-alpha.1 KBRIDGE_INSTALL_DIR=~/.local/bin sh install.sh
set -eu

REPO="why-xn/kbridge"
INSTALL_DIR="${KBRIDGE_INSTALL_DIR:-/usr/local/bin}"

fail() { echo "install: $1" >&2; exit 1; }
warn() { echo "install: $1" >&2; }
case "$INSTALL_DIR" in /*) ;; *) fail "KBRIDGE_INSTALL_DIR must be an absolute path" ;; esac
gh_tag() { curl -fsSL "$1" | grep '"tag_name"' | head -1 | cut -d'"' -f4; }

os="$(uname -s | tr '[:upper:]' '[:lower:]')"
case "$os" in linux|darwin) ;; *) fail "unsupported OS: $os" ;; esac
arch="$(uname -m)"
case "$arch" in
  x86_64|amd64) arch="amd64" ;;
  aarch64|arm64) arch="arm64" ;;
  *) fail "unsupported arch: $arch" ;;
esac

version="${KBRIDGE_VERSION:-}"
if [ -z "$version" ]; then
  api="https://api.github.com/repos/${REPO}/releases"
  version="$(gh_tag "${api}/latest" 2>/dev/null)" || version=""
  if [ -z "$version" ]; then
    version="$(gh_tag "${api}?per_page=1")" || version=""
    [ -z "$version" ] || warn "no stable release found; installing pre-release ${version}"
  fi
  [ -n "$version" ] || fail "could not resolve latest version"
fi

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
ver="${version#v}"
archive="kb_${ver}_${os}_${arch}.tar.gz"
base="https://github.com/${REPO}/releases/download/${version}"

echo "Downloading ${archive} ..."
curl -fsSL "${base}/${archive}" -o "${tmp}/${archive}" || fail "download failed"
curl -fsSL "${base}/checksums.txt" -o "${tmp}/checksums.txt" || fail "checksums download failed"

echo "Verifying checksum ..."
sha="sha256sum"; command -v sha256sum >/dev/null 2>&1 || sha="shasum -a 256"  # macOS has only shasum
# shellcheck disable=SC2086 # $sha is a command and its flags
( cd "$tmp" && grep " ${archive}\$" checksums.txt | $sha -c - ) || fail "checksum verification failed"

tar -xzf "${tmp}/${archive}" -C "$tmp" kb || fail "extract failed"

mkdir -p "$INSTALL_DIR" 2>/dev/null || true
if [ -w "$INSTALL_DIR" ]; then
  install -m 0755 "${tmp}/kb" "${INSTALL_DIR}/kb"
else
  echo "Elevating to install into ${INSTALL_DIR} (set KBRIDGE_INSTALL_DIR to avoid sudo)"
  sudo mkdir -p "$INSTALL_DIR"
  sudo install -m 0755 "${tmp}/kb" "${INSTALL_DIR}/kb"
fi

echo "Installed kb to ${INSTALL_DIR}/kb"
"${INSTALL_DIR}/kb" --version || true
