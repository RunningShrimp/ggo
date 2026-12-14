#!/usr/bin/env bash
# 供应链门禁：用当前工具链构建候选制品，扫描可达漏洞。
# 退出码：0 干净；3 存在可达漏洞（govulncheck 语义）；2 环境缺失。
set -euo pipefail
cd "$(dirname "$0")/.."

command -v govulncheck >/dev/null || {
  echo "govulncheck not found: go install golang.org/x/vuln/cmd/govulncheck@latest" >&2
  exit 2
}

bin="$(mktemp -d)/ggo"
go build -trimpath -o "$bin" ./cmd/ggo
go version -m "$bin" | head -2
govulncheck -mode=binary "$bin"
