#!/usr/bin/env bash
# Only change internal requirements and version-specific development pins.
set -euo pipefail
cd "$(dirname "$0")/.."
version=${1:?usage: bash scripts/release_version.sh v1.0.0}
[[ "$version" =~ ^v1\.[0-9]+\.[0-9]+(-[a-zA-Z0-9.-]+)?$ ]] || exit 2
python3 scripts/check_modules.py --prepare "$version"
