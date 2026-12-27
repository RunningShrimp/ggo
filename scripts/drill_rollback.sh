#!/usr/bin/env bash
# B4 版本回退演练：新版本二进制 → 旧版本二进制切换。
# 测「停止放量 → 旧版就绪且业务请求成功」的墙钟耗时；共用同一 SQLite 文件以检验向前兼容。
set -euo pipefail

BASE_REV=${BASE_REV:-a499a89}
PORT=${PORT:-18081}
ROOT=$(cd "$(dirname "$0")/.." && pwd)
tmp=$(mktemp -d)
pid=""

cleanup() {
  if [ -n "$pid" ]; then kill "$pid" 2>/dev/null || true; fi
  if [ -d "$tmp/old" ]; then git -C "$ROOT" worktree remove --force "$tmp/old" >/dev/null 2>&1 || true; fi
  rm -rf "$tmp"
}
trap cleanup EXIT

now_ms() { python3 -c 'import time;print(int(time.time()*1000))'; }
probe() {
  curl -sf -o /dev/null "http://127.0.0.1:$PORT/readyz" &&
    curl -sf -o /dev/null "http://127.0.0.1:$PORT/captchaImage"
}

cd "$ROOT"
( cd "$ROOT/examples" && go build -o "$tmp/new" ./ruoyi )
git worktree add --detach "$tmp/old" "$BASE_REV" >/dev/null
if [ -f "$tmp/old/examples/go.mod" ]; then
  ( cd "$tmp/old/examples" && go build -o "$tmp/old-bin" ./ruoyi )
else
  ( cd "$tmp/old" && go build -o "$tmp/old-bin" ./examples/ruoyi )
fi

start() {
  "$1" --demo --db "$tmp/ruoyi.db" -addr "127.0.0.1:$PORT" > "$tmp/server.log" 2>&1 &
  pid=$!
}
wait_ready() {
  for _ in $(seq 1 100); do
    if probe; then return 0; fi
    sleep 0.1
  done
  return 1
}

start "$tmp/new"
if ! wait_ready; then
  echo "FAIL: 新版本未在 10s 内就绪"; tail -10 "$tmp/server.log"; exit 1
fi
echo "new_ready: 1"

t0=$(now_ms)
kill -TERM "$pid"
wait "$pid" 2>/dev/null || true
pid=""
start "$tmp/old-bin"
if ! wait_ready; then
  echo "FAIL: 旧版 $BASE_REV 未在 10s 内就绪或业务请求失败"
  tail -20 "$tmp/server.log"
  exit 1
fi
t1=$(now_ms)

echo "drill_rollback"
echo "  base_rev: $BASE_REV"
echo "  shared_db: sqlite (同一文件，检验旧版可读新版数据)"
echo "  rollback_ms: $((t1-t0))"
echo "  business_probe: /captchaImage 200"
