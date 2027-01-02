#!/usr/bin/env bash
# 供应链门禁：暂存独立 GOWORK=off 树并写入本地 replace，逐模块源码扫描 + 候选二进制扫描。
# 退出码：0 干净；3 存在可达漏洞（govulncheck 语义）；2 环境缺失。
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT"

command -v govulncheck >/dev/null || {
  echo "govulncheck not found: go install golang.org/x/vuln/cmd/govulncheck@latest" >&2
  exit 2
}

tmpdir="$(cd "$(mktemp -d)" && pwd -P)"
trap 'rm -rf "$tmpdir"' EXIT

STAGE="$tmpdir/src"
MODLIST="$tmpdir/modules.txt"
python3 - "$ROOT" "$STAGE" "$MODLIST" <<'PY'
import json, os, shutil, subprocess, sys
from pathlib import Path

root, stage, modlist = Path(sys.argv[1]), Path(sys.argv[2]), Path(sys.argv[3])
ws = json.loads(subprocess.check_output(["go", "work", "edit", "-json"], cwd=root))
modules = {}
for entry in ws["Use"]:
    path = root / entry["DiskPath"]
    info = json.loads(subprocess.check_output(["go", "mod", "edit", "-json"], cwd=path,
                                              env=dict(os.environ, GOWORK="off")))
    modules[info["Module"]["Path"]] = (path, info)

kit = modules["github.com/RunningShrimp/ggo/kit"][1]
version = next(r["Version"] for r in kit["Require"] if r["Path"] == "github.com/RunningShrimp/ggo/core")

files = subprocess.check_output(["git", "ls-files", "-co", "--exclude-standard", "-z"], cwd=root).decode().split("\0")
for rel in files:
    if not rel or not (root / rel).is_file():
        continue
    dst = stage / rel
    dst.parent.mkdir(parents=True, exist_ok=True)
    shutil.copy2(root / rel, dst, follow_symlinks=False)

staged = {name: stage / path.relative_to(root) for name, (path, _) in modules.items()}
lines = []
for name, path in staged.items():
    pins = [f"-replace={dep}@{version}={directory}" for dep, directory in staged.items() if dep != name]
    if pins:
        subprocess.run(["go", "mod", "edit", *pins], cwd=path, check=True,
                       env=dict(os.environ, GOWORK="off"))
    lines.append(str(path))
modlist.write_text("\n".join(lines) + "\n")
PY

while IFS= read -r dir; do
  rel="${dir#"$STAGE"}"
  rel="${rel#/}"
  [ -z "$rel" ] && rel="."
  echo "--- govulncheck (GOWORK=off) $rel ---"
  (cd "$dir" && GOWORK=off govulncheck ./...)
done < "$MODLIST"

for mod in ./cmd/ggo ./examples; do
  dir="$STAGE/${mod#./}"
  while IFS= read -r sub; do
    [ -z "$sub" ] && continue
    name="$(basename "$mod")-$(basename "$sub")"
    [ "$sub" = "." ] && name="$(basename "$mod")"
    bin="$tmpdir/$name"
    echo "--- govulncheck binary $mod ($sub) ---"
    (cd "$dir" && GOWORK=off go build -trimpath -o "$bin" "$sub")
    go version -m "$bin" | awk 'NR<=2'
    GOWORK=off govulncheck -mode=binary "$bin"
  done < <(cd "$dir" && GOWORK=off go list -f '{{if eq .Name "main"}}{{.Dir}}{{end}}' ./... | while IFS= read -r d; do
    [ -z "$d" ] && continue
    rel="${d#"$dir"}"
    rel="${rel#/}"
    if [ -z "$rel" ]; then echo "."; else echo "./$rel"; fi
  done | sort)
done
