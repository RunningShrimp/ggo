#!/usr/bin/env bash
# verify_release.sh — local pre-release verification (P5-13, roadmap-phase-5.md "A 外部可安装").
#
# Usage: bash scripts/verify_release.sh <TAG> [--root DIR] [--skip-install]
#
# Checks, per docs/roadmap-phase-5.md:118:
#   toolchain go >= 1.26.0;
#   git tag <TAG> exists (tagging itself requires release authorization, see X-01);
#   git show <TAG>:LICENSE          non-empty and Apache-2.0;
#   git show <TAG>:CONTRIBUTING.md  non-empty;
#   git show <TAG>:CHANGELOG.md     non-empty and its first version heading equals <TAG>;
#   third-party notice file covers every direct external dependency across <TAG>:go.work modules;
#   CLI version constant in <TAG>:cmd/ggo/main.go matches <TAG>;
#   clean install: empty module + GOFLAGS=-mod=mod go get core, kit, cmd/ggo at <TAG>.
#   (go mod download does not validate the declared module path, so it is not used here.)
#
# Exit codes: 0 pass; 1 release assets missing; 2 version or toolchain mismatch.
set -euo pipefail

TAG=""
ROOT=""
SKIP_INSTALL=0
TMP_DIRS=()
cleanup_tmp() {
  local d
  for d in "${TMP_DIRS[@]+"${TMP_DIRS[@]}"}"; do
    [ -n "$d" ] && rm -rf "$d"
  done
}
trap cleanup_tmp EXIT

while [ $# -gt 0 ]; do
  case "$1" in
    --root) ROOT="$2"; shift 2 ;;
    --skip-install) SKIP_INSTALL=1; shift ;;
    *)
      if [ -z "$TAG" ]; then TAG="$1"; shift;
      else echo "usage: verify_release.sh <TAG> [--root DIR] [--skip-install]" >&2; exit 2; fi ;;
  esac
done
if [ -z "$TAG" ]; then
  echo "usage: verify_release.sh <TAG> [--root DIR] [--skip-install]" >&2
  exit 2
fi
if [ -z "$ROOT" ]; then
  SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)
  ROOT=$(cd "$SCRIPT_DIR/.." && pwd)
fi

MODULE=github.com/RunningShrimp/ggo
missing=0
mismatch=0
HAS_TAG=0
TAG_COMMIT=""
MOD_DIRS=""

ok()       { echo "[OK] $*"; }
note()     { echo "[NOTE] $*"; }
missing_() { echo "[MISSING] $*"; missing=$((missing+1)); }
mismatch_(){ echo "[MISMATCH] $*"; mismatch=$((mismatch+1)); }
pending()  { echo "[PENDING-PUBLISH] $*"; missing=$((missing+1)); }

# --- toolchain gate (missing toolchain is a hard stop) ---
if ! command -v go >/dev/null 2>&1; then
  echo "[TOOLCHAIN] go not found in PATH" >&2
  echo "RESULT: FAIL (toolchain missing)"
  exit 2
fi
GOVER=$(go version | awk '{print $3}')
GOVER=${GOVER#go}
GO_MAJOR=${GOVER%%.*}
GO_REST=${GOVER#*.}
GO_MINOR=${GO_REST%%.*}
if [ "$GO_MAJOR" -gt 1 ] || { [ "$GO_MAJOR" -eq 1 ] && [ "$GO_MINOR" -ge 26 ]; }; then
  ok "toolchain go$GOVER >= 1.26.0"
else
  echo "[TOOLCHAIN] go$GOVER < 1.26.0 (release requires >= 1.26.0)" >&2
  echo "RESULT: FAIL (toolchain too old)"
  exit 2
fi
note "Go 1.26 and 1.27 dual-toolchain runs with GOTOOLCHAIN=local are verified separately in X-01; this machine has go$GOVER only"

# --- tag gate (root + all go.work modules) ---
if git -C "$ROOT" rev-parse -q --verify "refs/tags/$TAG" >/dev/null 2>&1; then
  HAS_TAG=1
  TAG_COMMIT=$(git -C "$ROOT" rev-parse "${TAG}^{commit}")
  ok "tag $TAG exists ($TAG_COMMIT)"
else
  TOTAL_TAGS=$(git -C "$ROOT" tag | wc -l | tr -d " ")
  missing_ "tag $TAG not found (repository has $TOTAL_TAGS tags; tagging requires release authorization, see X-01)"
fi

git_file() { # git_file <path> -> content on stdout, empty on failure
  git -C "$ROOT" show "$TAG:$1" 2>/dev/null || true
}

parse_mod_dirs() { # parse_mod_dirs <go.work file> -> fail-closed module list on stdout
  local gw_json
  gw_json=$(GOWORK=off go work edit -json "$1")
  printf '%s' "$gw_json" | python3 -c '
import json, sys
d = json.load(sys.stdin)
uses = d.get("Use") or []
if not uses:
    raise SystemExit("empty go.work Use list")
dirs = [(u.get("DiskPath") or ".").lstrip("./") or "." for u in uses]
print(" ".join(dirs))
'
}

if [ "$HAS_TAG" -eq 1 ]; then
  GOWORK_FILE=$(git_file go.work)
  if [ -z "$GOWORK_FILE" ]; then
    missing_ "go.work absent at tag $TAG"
  else
    modtmp=$(mktemp -d)
    TMP_DIRS+=("$modtmp")
    printf "%s\n" "$GOWORK_FILE" > "$modtmp/go.work"
    if ! MOD_DIRS=$(parse_mod_dirs "$modtmp/go.work"); then
      echo "[ERROR] failed to parse go.work at tag $TAG" >&2
      exit 2
    fi
    HEAD_COMMIT=$(git -C "$ROOT" rev-parse "HEAD^{commit}")
    if [ "$TAG_COMMIT" != "$HEAD_COMMIT" ]; then
      note "root tag $TAG ($TAG_COMMIT) differs from HEAD ($HEAD_COMMIT)"
    fi
    pub_count=0
    ex_count=0
    for md in $MOD_DIRS; do
      case "$md" in
        examples|examples/*)
          ex_count=$((ex_count+1))
          note "skipping module tag check for internal example module $md"
          continue
          ;;
      esac
      pub_count=$((pub_count+1))
      if [ "$md" = "." ]; then
        mod_tag="$TAG"
      else
        mod_tag="$md/$TAG"
      fi
      if ! git -C "$ROOT" rev-parse -q --verify "refs/tags/$mod_tag" >/dev/null 2>&1; then
        missing_ "module tag $mod_tag not found"
        continue
      fi
      mod_commit=$(git -C "$ROOT" rev-parse "${mod_tag}^{commit}")
      if [ "$mod_commit" != "$TAG_COMMIT" ]; then
        mismatch_ "module tag $mod_tag points to $mod_commit, expected $TAG_COMMIT ($TAG)"
      fi
    done
    total_mods=$((pub_count+ex_count))
    ok "checked $pub_count publishable module tags for $TAG (skipped $ex_count internal examples modules)"
    if [ "$total_mods" -ne 9 ]; then
      note "tag $TAG has $total_mods workspace modules (current repository workspace has 9 modules)"
    fi
  fi
fi

# --- release assets (ownership) ---
if [ "$HAS_TAG" -eq 1 ]; then
  LICENSE=$(git_file LICENSE)
  if [ -n "$LICENSE" ] && printf "%s" "$LICENSE" | grep -q "Apache License" && printf "%s" "$LICENSE" | grep -q "Version 2.0"; then
    ok "LICENSE at tag is Apache-2.0"
  else
    missing_ "LICENSE at tag absent or not Apache-2.0 (adjudicated license: Apache-2.0)"
  fi
  CONTRIB=$(git_file CONTRIBUTING.md)
  if [ -n "$CONTRIB" ]; then ok "CONTRIBUTING.md at tag non-empty"; else missing_ "CONTRIBUTING.md at tag absent or empty"; fi
  CHANGELOG=$(git_file CHANGELOG.md)
  if [ -z "$CHANGELOG" ]; then
    missing_ "CHANGELOG.md at tag absent or empty"
  else
    VER_HEADING=$(printf "%s\n" "$CHANGELOG" | awk '/^#{1,3} +v?[0-9]+\.[0-9]+\.[0-9]+/{print; exit}')
    if [ -z "$VER_HEADING" ]; then
      mismatch_ "CHANGELOG.md has no version heading (expected one matching $TAG)"
    else
      HEAD_VER=$(printf "%s" "$VER_HEADING" | awk '{print $2}')
      HEAD_VER=${HEAD_VER#v}
      EXPECT_VER=${TAG#v}
      if [ "$HEAD_VER" = "$EXPECT_VER" ]; then
        ok "CHANGELOG.md first version $HEAD_VER matches tag"
      else
        mismatch_ "CHANGELOG.md first version $HEAD_VER does not match tag $TAG"
      fi
    fi
  fi
else
  missing_ "LICENSE unverifiable without tag $TAG (adjudicated license: Apache-2.0)"
  missing_ "CONTRIBUTING.md unverifiable without tag $TAG"
  missing_ "CHANGELOG.md unverifiable without tag $TAG"
fi

# --- third-party notices vs direct dependencies ---
if [ "$HAS_TAG" -eq 1 ]; then
  NOTICE=$(git_file NOTICE.md)
  if [ -z "$NOTICE" ]; then NOTICE=$(git_file THIRD_PARTY.md); fi
  if [ -z "$NOTICE" ]; then
    missing_ "third-party notice file (NOTICE.md or THIRD_PARTY.md) absent at tag"
  elif [ -z "$MOD_DIRS" ]; then
    missing_ "third-party notice unverifiable without parsed go.work modules at tag $TAG"
  else
    deptmp=$(mktemp -d)
    TMP_DIRS+=("$deptmp")
    DEPS_FILE="$deptmp/deps.tsv"
    : > "$DEPS_FILE"
    for md in $MOD_DIRS; do
      if [ "$md" = "." ]; then gm_path="go.mod"; else gm_path="$md/go.mod"; fi
      gm=$(git_file "$gm_path")
      if [ -z "$gm" ]; then
        missing_ "missing $gm_path at tag $TAG"
        continue
      fi
      printf "%s\n" "$gm" > "$deptmp/go.mod"
      if ! mod_json=$(GOWORK=off go mod edit -json "$deptmp/go.mod"); then
        echo "[ERROR] go mod edit -json failed for $gm_path" >&2
        exit 2
      fi
      if ! found=$(printf '%s' "$mod_json" | python3 -c '
import json, sys
mod = sys.argv[1]
d = json.load(sys.stdin)
reqs = d.get("Require") or []
for r in reqs:
    if not r.get("Indirect") and r["Path"] != mod and not r["Path"].startswith(mod + "/"):
        print(r["Path"] + "\t" + r.get("Version", ""))
' "$MODULE"); then
        echo "[ERROR] python dependency extraction failed for $gm_path" >&2
        exit 2
      fi
      if [ -n "$found" ]; then printf "%s\n" "$found" >> "$DEPS_FILE"; fi
    done
    sort -u -o "$DEPS_FILE" "$DEPS_FILE"
    if [ ! -s "$DEPS_FILE" ]; then
      ok "no direct third-party dependencies to declare"
    else
      notice_file="$deptmp/NOTICE.md"
      printf "%s\n" "$NOTICE" > "$notice_file"
      check_script="$deptmp/check_notice.py"
      cat > "$check_script" <<'PY'
import sys
from pathlib import Path

notice_path, deps_path = Path(sys.argv[1]), Path(sys.argv[2])
entries = set()
for raw_line in notice_path.read_text(encoding="utf-8", errors="replace").splitlines():
    line = raw_line.strip()
    if not line.startswith("|") or not line.endswith("|"):
        continue
    cols = [c.strip().strip(chr(96)) for c in line.strip("|").split("|")]
    if len(cols) >= 2 and cols[0] and cols[1] and not cols[0].startswith("---"):
        entries.add((cols[0], cols[1]))

for line in deps_path.read_text(encoding="utf-8", errors="replace").splitlines():
    if not line.strip():
        continue
    mod, ver = line.split("\t", 1)
    if (mod, ver) in entries:
        print(f"OK\t{mod}\t{ver}")
    else:
        print(f"MISSING\t{mod}\t{ver}")
PY
      if ! check_out=$(python3 "$check_script" "$notice_file" "$DEPS_FILE"); then
        echo "[ERROR] python NOTICE table verification failed" >&2
        exit 2
      fi
      while IFS=$'\t' read -r status dep ver; do
        [ -z "$status" ] && continue
        if [ "$status" = "OK" ]; then
          ok "third-party notice covers $dep $ver"
        else
          missing_ "third-party notice table missing exact entry $dep $ver"
        fi
      done <<< "$check_out"
    fi
  fi
else
  missing_ "third-party notice unverifiable without tag $TAG"
fi

# --- CLI version constant matches tag ---
if [ "$HAS_TAG" -eq 1 ]; then
  CLI_VER=$(git_file cmd/ggo/main.go | awk -F'"' '/^const version = /{print $2; exit}')
  if [ -z "$CLI_VER" ]; then
    mismatch_ "CLI version constant not found in cmd/ggo/main.go at tag"
  elif [ "$CLI_VER" = "${TAG#v}" ]; then
    ok "CLI version $CLI_VER matches tag"
  else
    mismatch_ "CLI version $CLI_VER does not match tag $TAG"
  fi
  MCP_VER=$(git_file cmd/ggo/mcp/tools.go | sed -nE 's/.*Version:[[:space:]]*"([0-9]+\.[0-9]+\.[0-9]+[^"]*)".*/\1/p' | sed -n '1p')
  if [ "$MCP_VER" = "${TAG#v}" ]; then
    ok "MCP server version $MCP_VER matches tag"
  else
    mismatch_ "MCP server version ${MCP_VER:-missing} in cmd/ggo/mcp/tools.go does not match tag $TAG"
  fi
  ADAPTER_SRC=$(git_file cmd/ggo/adapter.go)
  ADAPTER_VER=$(printf "%s\n" "$ADAPTER_SRC" | sed -nE 's/.*return "(v[0-9]+\.[0-9]+\.[0-9]+[^"]*)".*/\1/p' | sed -n '1p')
  if [ -n "$ADAPTER_VER" ] && [ "$ADAPTER_VER" != "v${TAG#v}" ]; then
    mismatch_ "adapter fallback version $ADAPTER_VER in cmd/ggo/adapter.go does not match tag $TAG"
  elif [ -z "$ADAPTER_VER" ] && ! printf "%s\n" "$ADAPTER_SRC" | grep -Fq 'return "v" + version, nil' && ! printf "%s\n" "$ADAPTER_SRC" | grep -Fq 'return "v"+version, nil'; then
    mismatch_ "cmd/ggo/adapter.go fallback version could not be verified against tag $TAG"
  else
    ok "cmd/ggo/adapter.go version fallback aligned with tag"
  fi
else
  missing_ "CLI version match unverifiable without tag $TAG"
fi

# --- clean module download (publish-dependent) ---
if [ "$SKIP_INSTALL" -eq 1 ]; then
  note "clean install check skipped (--skip-install)"
elif [ "$HAS_TAG" -eq 0 ]; then
  pending "clean module download skipped: tag $TAG does not exist locally"
else
  probe=$(mktemp -d)
  TMP_DIRS+=("$probe")
  if ! (cd "$probe" && GOWORK=off go mod init installprobe >/dev/null 2>&1); then
    echo "[ERROR] failed to initialize install probe module" >&2
    exit 2
  fi
  for pkg in "$MODULE/core@$TAG" "$MODULE/kit@$TAG" "$MODULE/cmd/ggo@$TAG"; do
    if (cd "$probe" && GOWORK=off GOFLAGS=-mod=mod go get "$pkg" >/dev/null 2>&1); then
      ok "clean install go get $pkg"
    else
      pending "module $pkg not installable (go get rejects the path, or the tag predates it; publish a new tag to close)"
    fi
  done
fi

if [ "$mismatch" -gt 0 ]; then RC=2; elif [ "$missing" -gt 0 ]; then RC=1; else RC=0; fi
if [ "$RC" -eq 0 ]; then echo "RESULT: PASS (missing=$missing mismatch=$mismatch)"; else echo "RESULT: FAIL (missing=$missing mismatch=$mismatch)"; fi
exit "$RC"
