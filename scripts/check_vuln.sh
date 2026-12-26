#!/usr/bin/env bash
# 供应链门禁：全工作区源码扫描 + 用当前工具链构建候选制品，扫描可达漏洞。
# 退出码：0 干净；3 存在可达漏洞（govulncheck 语义）；2 环境缺失。
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT"

command -v govulncheck >/dev/null || {
  echo "govulncheck not found: go install golang.org/x/vuln/cmd/govulncheck@latest" >&2
  exit 2
}

tmpdir="$(mktemp -d)"
trap 'rm -rf "$tmpdir"' EXIT

while IFS= read -r dir; do
  rel="${dir#"$ROOT"}"
  rel="${rel#/}"
  [ -z "$rel" ] && rel="."
  echo "--- govulncheck $rel ---"
  (cd "$dir" && govulncheck ./...)
done < <(go list -m -f '{{.Dir}}')

for modpkg in ./cmd/ggo:. ./examples/ruoyi:.; do
  dir="${modpkg%%:*}"
  sub="${modpkg##*:}"
  bin="$tmpdir/$(basename "$dir")"
  (cd "$dir" && go build -trimpath -o "$bin" "$sub")
  go version -m "$bin" | awk 'NR<=2'
  govulncheck -mode=binary "$bin"
done
