#!/usr/bin/env bash
# Prepare internal requirements and version-specific development pins.
#
# Multi-module topological release order (tag & push, then go mod tidy per stage):
#   Stage 1 (leaf modules, zero internal deps):   core, analyzer
#   Stage 2 (depend on Stage 1):                  kit, testkit
#   Stage 3 (depend on Stage 1 & Stage 2):        cmd/ggo, contrib, contrib/obs, contrib/nacos (plus internal examples)
#
# Usage:
#   bash scripts/release_version.sh v1.8.0
#   bash scripts/release_version.sh v1.8.0 --print-stages
set -euo pipefail
cd "$(dirname "$0")/.."
version=${1:?usage: bash scripts/release_version.sh v1.0.0 [--print-stages]}
[[ "$version" =~ ^v1\.[0-9]+\.[0-9]+(-[a-zA-Z0-9.-]+)?$ ]] || exit 2
if [ "${2:-}" = "--print-stages" ]; then
  cat <<EOF
Stage 1: core/$version analyzer/$version
Stage 2: kit/$version testkit/$version
Stage 3: cmd/ggo/$version contrib/$version contrib/obs/$version contrib/nacos/$version
EOF
  exit 0
fi
python3 scripts/check_modules.py --prepare "$version"
cat <<EOF
Next — tag, push, and tidy in topological order:
  Stage 1: core/$version analyzer/$version
  Stage 2: kit/$version testkit/$version
  Stage 3: cmd/ggo/$version contrib/$version contrib/obs/$version contrib/nacos/$version
EOF
