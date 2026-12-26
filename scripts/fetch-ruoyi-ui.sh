#!/usr/bin/env bash
# fetch-ruoyi-ui.sh — Fetch upstream RuoYi-Vue ruoyi-ui externally (no longer vendored).
#
# License notice:
#   RuoYi-Vue (https://github.com/yangzongzhuan/RuoYi-Vue) is distributed under the MIT License.
#   Copyright (c) 2018 RuoYi. Review upstream LICENSE before redistribution.
#
# Dev-proxy setup:
#   Start the Go backend first:
#     cd examples/ruoyi && go run . --demo -addr :8080
#   Then configure ruoyi-ui's vue.config.js devServer.proxy['/dev-api'].target to
#   http://127.0.0.1:8080 and run:
#     cd "$DEST/ruoyi-ui" && npm install && npm run dev
set -euo pipefail

UPSTREAM_REPO="https://github.com/yangzongzhuan/RuoYi-Vue"
RUOYI_UI_TAG="${RUOYI_UI_TAG:-v3.9.2}"
RUOYI_UI_SHA256="${RUOYI_UI_SHA256:-}"
DEST="${1:-$(cd "$(dirname "$0")/.." && pwd)/.cache/ruoyi-ui}"

if [ -z "${RUOYI_UI_SHA256}" ]; then
  cat >&2 <<EOF
ERROR: RUOYI_UI_SHA256 is required (fail-closed).
Pin the verified SHA-256 checksum for ${UPSTREAM_REPO}/archive/refs/tags/${RUOYI_UI_TAG}.tar.gz before running:
  RUOYI_UI_SHA256=<64-hex-sha256> $0 [DEST]
EOF
  exit 1
fi

if [ -z "${DEST}" ] || [ "${DEST}" = "/" ] || [ "${DEST}" = "." ]; then
  echo "ERROR: refusing unsafe destination path: '${DEST}'" >&2
  exit 1
fi

sha256_of() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print $1}'
  else
    echo "ERROR: neither sha256sum nor shasum found" >&2
    exit 1
  fi
}

TARBALL_URL="${UPSTREAM_REPO}/archive/refs/tags/${RUOYI_UI_TAG}.tar.gz"
TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT
ARCHIVE="${TMP_DIR}/ruoyi-${RUOYI_UI_TAG}.tar.gz"

echo "Fetching ${TARBALL_URL} ..."
curl -fsSL "${TARBALL_URL}" -o "${ARCHIVE}"

ACTUAL_SHA256="$(sha256_of "${ARCHIVE}")"
echo "Downloaded sha256: ${ACTUAL_SHA256}"

if [ "${ACTUAL_SHA256}" != "${RUOYI_UI_SHA256}" ]; then
  echo "ERROR: sha256 mismatch (expected ${RUOYI_UI_SHA256}, got ${ACTUAL_SHA256})" >&2
  exit 1
fi
echo "Checksum verified."

rm -rf "${DEST}"
mkdir -p "${DEST}"
tar -xzf "${ARCHIVE}" -C "${DEST}" --strip-components=1 "RuoYi-Vue-${RUOYI_UI_TAG#v}/ruoyi-ui"

cat <<EOF
Extracted ruoyi-ui (${RUOYI_UI_TAG}) into ${DEST}/ruoyi-ui
Next steps:
  1. Backend:  cd examples/ruoyi && go run . --demo -addr :8080
  2. Proxy:    point vue.config.js devServer.proxy['/dev-api'].target at http://127.0.0.1:8080
  3. Frontend: cd "${DEST}/ruoyi-ui" && npm install && npm run dev
EOF
