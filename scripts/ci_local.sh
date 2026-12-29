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
TMPDIR_CI=$(mktemp -d)
cleanup_ci() {
  if [ -n "${TMPDIR_CI:-}" ]; then rm -rf "$TMPDIR_CI"; fi
}
trap cleanup_ci EXIT

ROOT_MODULE=$(GOWORK=off go list -m)
MODLIST_CI="$TMPDIR_CI/modules.txt"
go list -m -f '{{.Dir}}' > "$MODLIST_CI"
MODULE_DIRS=()
while IFS= read -r dir; do
  MODULE_DIRS+=("$dir")
done < "$MODLIST_CI"
HEAD=$(git rev-parse --short HEAD 2>/dev/null || echo unknown)
if [ -z "$(git status --porcelain)" ]; then WORKTREE=clean; else WORKTREE=dirty; fi

rel_dir() {
  local d="$1"
  if [ "$d" = "$ROOT" ]; then echo "."; else echo "${d#"$ROOT"/}"; fi
}

main() {

  echo "local-ci $(date -u +%Y-%m-%dT%H:%M:%SZ)"
  echo "head $HEAD"
  echo "worktree $WORKTREE"
  go version
  uname -srm
  echo "modules (${#MODULE_DIRS[@]}):"
  for dir in "${MODULE_DIRS[@]}"; do
    echo "  - $(rel_dir "$dir")"
  done

  echo; echo "=== gofmt ==="
  unformatted=$(find . \( -path './.git' -o -path './.gomodcache' -o -path './.gocache' -o -name 'testdata' \) -prune -o -name '*.go' -exec gofmt -l {} +)
  if [ -n "$unformatted" ]; then
    printf '%s\n' "$unformatted"
    return 1
  fi

  echo; echo "=== build ==="
  mkdir -p "$TMPDIR_CI/build"
  for dir in "${MODULE_DIRS[@]}"; do
    echo "--- build $(rel_dir "$dir") ---"
    # Passing -o <dir>/ when a module contains main packages prevents
    # `go build ./...` from writing ./loadgen into the repo root when the
    # root module holds only a single main package.
    if (cd "$dir" && go list -f '{{.Name}}' ./...) | grep -qx main; then
      (cd "$dir" && go build -o "$TMPDIR_CI/build/" ./...)
    else
      (cd "$dir" && go build ./...)
    fi
  done

  echo; echo "=== vet ==="
  for dir in "${MODULE_DIRS[@]}"; do
    echo "--- vet $(rel_dir "$dir") ---"
    (cd "$dir" && go vet ./...)
  done

  echo; echo "=== golangci-lint ==="
  golangci-lint version | grep -E 'version v?2\.'
  for dir in "${MODULE_DIRS[@]}"; do
    echo "--- golangci-lint $(rel_dir "$dir") ---"
    (cd "$dir" && golangci-lint run --config "$ROOT/.golangci.yml" ./...)
  done

  echo; echo "=== test -race ==="
  for dir in "${MODULE_DIRS[@]}"; do
    echo "--- test -race $(rel_dir "$dir") ---"
    (cd "$dir" && go test -race -count=1 ./...)
  done

  echo; echo "=== audit ==="
  local ggo_bin="$TMPDIR_CI/ggo"
  (cd "$ROOT/cmd/ggo" && go build -o "$ggo_bin" .)
  for dir in "${MODULE_DIRS[@]}"; do
    echo "--- audit $(rel_dir "$dir") ---"
    "$ggo_bin" check --mode=audit --format=json --root "$dir"
  done

  echo; echo "=== dep: core stdlib only ==="
  go list -deps "${ROOT_MODULE}/core/..." | sort > "$TMPDIR_CI/core_deps"
  go list std | sort > "$TMPDIR_CI/std_pkgs"
  test -z "$(comm -23 "$TMPDIR_CI/core_deps" "$TMPDIR_CI/std_pkgs" | grep -vE "^${ROOT_MODULE}/core(/|$)")"
  test -z "$(GOWORK=off go list -C "$ROOT/core" -m all | tail -n +2)"

  echo; echo "=== dep: kit core+stdlib ==="
  go list -deps "${ROOT_MODULE}/kit/..." | sort > "$TMPDIR_CI/kit_deps"
  test -z "$(comm -23 "$TMPDIR_CI/kit_deps" "$TMPDIR_CI/std_pkgs" | grep -vE "^${ROOT_MODULE}/(core|kit)(/|$)")"
  cp "$ROOT/kit/go.mod" "$TMPDIR_CI/kit.mod"
  kit_core_ver=$(GOWORK=off go mod edit -json "$TMPDIR_CI/kit.mod" | python3 -c 'import json,sys; d=json.load(sys.stdin); print(next(r["Version"] for r in d.get("Require") or [] if r["Path"]==sys.argv[1]))' "${ROOT_MODULE}/core")
  GOWORK=off go mod edit -replace="${ROOT_MODULE}/core@${kit_core_ver}=${ROOT}/core" "$TMPDIR_CI/kit.mod"
  GOWORK=off go list -C "$ROOT/kit" -modfile="$TMPDIR_CI/kit.mod" -m all | tail -n +2 > "$TMPDIR_CI/kit_mods"
  test -z "$(grep -vE "^${ROOT_MODULE}/core( |$)" "$TMPDIR_CI/kit_mods" || true)"

  # 上面的白名单不能阻止 kit 之间的横向依赖。每个 kit 可以使用自己的子包。
  for family in kit/*/; do
    [ -d "$family" ] || continue
    (cd "$ROOT/kit" && go list -deps "./${family#kit/}...") | awk -v root="$ROOT_MODULE/kit/" -v own="$ROOT_MODULE/$family" '
      index($0, root) == 1 && index($0 "/", own) != 1 {
        print "unexpected dependency from " own " to " $0
        invalid = 1
      }
      END { exit invalid }
    '
  done

  echo; echo "=== dep: harness not in core ==="
  test -z "$(go list -deps "${ROOT_MODULE}/core/..." | grep -E "^${ROOT_MODULE}/(testkit|analyzer|cmd)(/|$)")"

  echo; echo "=== dep: core zero unsafe ==="
  go list -f '{{range .Imports}}{{println .}}{{end}}{{range .TestImports}}{{println .}}{{end}}{{range .XTestImports}}{{println .}}{{end}}' ./core/... > "$TMPDIR_CI/imports"
  if grep -x unsafe "$TMPDIR_CI/imports"; then return 1; fi

  echo; echo "=== LOC: amendment A-5 ==="
  python3 scripts/check_loc.py
  echo; echo "=== dep: GOWORK=off per-module ==="
  python3 scripts/check_modules.py --standalone
  python3 -B -m unittest discover -s evals -p '*_test.py'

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
