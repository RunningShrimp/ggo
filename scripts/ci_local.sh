#!/usr/bin/env bash
# ci_local.sh — 本地 CI 入口：一次跑完五条硬门禁、三条依赖边界与供应链扫描。
# GitHub Actions 因账户计费锁不可用时，本脚本的输出是当前权威门禁证据。
# 容器相关演练（B2/B4 等）统一用 podman；本脚本不启动容器。
# 用法：bash scripts/ci_local.sh [--out FILE]
set -euo pipefail

OUT=""
while [ $# -gt 0 ]; do
  case "$1" in
    --out) OUT=${2:?--out 需要文件路径}; shift 2 ;;
    *) echo "usage: ci_local.sh [--out FILE]" >&2; exit 2 ;;
  esac
done

ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT"
MODULE=$(go list -m)
HEAD=$(git rev-parse --short HEAD 2>/dev/null || echo unknown)
if [ -z "$(git status --porcelain)" ]; then WORKTREE=clean; else WORKTREE=dirty; fi

main() {
  echo "local-ci $(date -u +%Y-%m-%dT%H:%M:%SZ)"
  echo "head $HEAD"
  echo "worktree $WORKTREE"
  go version
  uname -srm

  echo; echo "=== gofmt ==="
  test -z "$(gofmt -l . | grep -v -e testdata -e '.gomodcache')"

  echo; echo "=== build ==="
  go build ./...

  echo; echo "=== vet ==="
  go vet ./...

  echo; echo "=== golangci-lint ==="
  if [ "${SKIP_GOLANGCI_LINT:-0}" = "1" ]; then
    echo "INFO: SKIP_GOLANGCI_LINT=1; skipping (already run in caller)"
  elif command -v golangci-lint >/dev/null 2>&1; then
    if golangci-lint version 2>/dev/null | grep -qE 'version v?2\.'; then
      golangci-lint run ./...
    else
      echo "INFO: golangci-lint found but is not v2; skipping (install golangci-lint v2 to enable)"
    fi
  else
    echo "INFO: golangci-lint not installed locally; skipping (install golangci-lint v2 to enable)"
  fi

  echo; echo "=== test -race ==="
  go test -race -count=1 ./...

  echo; echo "=== audit ==="
  go run ./cmd/ggo check --mode=audit --format=json

  echo; echo "=== dep: core stdlib only ==="
  test -z "$(comm -23 <(go list -deps ./core/... | sort) <(go list std | sort) | grep -vE "^${MODULE}/core(/|$)")"

  echo; echo "=== dep: kit core+stdlib ==="
  test -z "$(comm -23 <(go list -deps ./kit/... | sort) <(go list std | sort) | grep -vE "^${MODULE}/(core|kit)(/|$)")"

  # 上面的白名单不能阻止 kit 之间的横向依赖。每个 kit 可以使用自己的子包。
  for family in kit/*/; do
    go list -deps "./${family}..." | awk -v root="$MODULE/kit/" -v own="$MODULE/$family" '
      index($0, root) == 1 && index($0 "/", own) != 1 {
        print "unexpected dependency from " own " to " $0
        invalid = 1
      }
      END { exit invalid }
    '
  done

  echo; echo "=== dep: harness not in core ==="
  test -z "$(go list -deps ./core/... | grep -E "^${MODULE}/(testkit|analyzer|cmd)(/|$)")"

  echo; echo "=== supply chain ==="
  bash scripts/check_vuln.sh

  echo
  echo "LOCAL-CI PASS"
}

if [ -n "$OUT" ]; then
  main 2>&1 | tee "$OUT"
  exit "${PIPESTATUS[0]}"
fi
main
