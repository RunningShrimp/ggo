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

TARBALL_URL="${UPSTREAM_REPO}/archive/refs/tags/${RUOYI_UI_TAG}.tar.gz"
TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT
ARCHIVE="${TMP_DIR}/ruoyi-${RUOYI_UI_TAG}.tar.gz"

echo "Fetching ${TARBALL_URL} ..."
curl -fsSL "${TARBALL_URL}" -o "${ARCHIVE}"

ACTUAL_SHA256="$(shasum -a 256 "${ARCHIVE}" | awk '{print $1}')"
echo "Downloaded sha256: ${ACTUAL_SHA256}"

if [ -n "${RUOYI_UI_SHA256}" ]; then
  if [ "${ACTUAL_SHA256}" != "${RUOYI_UI_SHA256}" ]; then
    echo "ERROR: sha256 mismatch (expected ${RUOYI_UI_SHA256}, got ${ACTUAL_SHA256})" >&2
    exit 1
  fi
  echo "Checksum verified."
else
  echo "NOTE: RUOYI_UI_SHA256 is unset; pin RUOYI_UI_SHA256=${ACTUAL_SHA256} for reproducible CI verification."
fi

rm -rf "${DEST}"
mkdir -p "${DEST}"
tar -xzf "${ARCHIVE}" -C "${DEST}" --strip-components=1 "RuoYi-Vue-${RUOYI_UI_TAG#v}/ruoyi-ui"

cat <<EOF
Extracted ruoyi-ui (${RUOYI_UI_TAG}) into ${DEST}
Next steps:
  1. Backend:  cd examples/ruoyi && go run . --demo -addr :8080
  2. Proxy:    point vue.config.js devServer.proxy['/dev-api'].target at http://127.0.0.1:8080
  3. Frontend: cd ${DEST} && npm install && npm run dev
EOF
