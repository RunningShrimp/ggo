#!/usr/bin/env bash
# ruoyi-dev.sh — 一键启动若依演示（gGo 后端 :8080 + RuoYi-Vue 前端 :1024）
# 用法: ./scripts/ruoyi-dev.sh          # 两者均 nohup 后台化，运行时文件在 mktemp 私有目录
#       ./scripts/ruoyi-dev.sh stop     # 按 pidfile 停止并清理临时目录
# 说明: 从你自己的终端运行（进程归属你的终端，不随 AI 会话结束被回收）。
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

export GOCACHE="$ROOT/.gocache" GOMODCACHE="$ROOT/.gomodcache"
if [ "${GGO_OFFLINE:-0}" = "1" ] && [ -z "${GOSUMDB+x}" ]; then
  export GOSUMDB=off
fi

STATE_FILE="$ROOT/.cache/ruoyi-dev.dir"
UI_DIR="$ROOT/.cache/ruoyi-ui/ruoyi-ui"

ensure_run_dir() {
  if [ -f "$STATE_FILE" ]; then
    local existing
    existing="$(cat "$STATE_FILE" 2>/dev/null || true)"
    if [ -n "$existing" ] && [ -d "$existing" ]; then
      RUN_DIR="$existing"
      return 0
    fi
  fi
  mkdir -p "$ROOT/.cache"
  RUN_DIR="$(mktemp -d "${TMPDIR:-/tmp}/ruoyi-dev.XXXXXX")"
  chmod 700 "$RUN_DIR"
  umask 077
  printf '%s\n' "$RUN_DIR" > "$STATE_FILE"
}

stop_one() { # $1=pidfile $2=name
  if [ -f "$1" ]; then
    local pid
    pid=$(cat "$1" 2>/dev/null || true)
    if [ -n "${pid}" ] && kill -0 "$pid" 2>/dev/null; then
      kill "$pid" && echo "$2 stopped (pid $pid)"
    fi
    rm -f "$1"
  fi
}

port_8080_in_use() {
  if command -v lsof >/dev/null 2>&1; then
    lsof -iTCP:8080 -sTCP:LISTEN >/dev/null 2>&1
    return $?
  fi
  python3 -c '
import socket, sys
s = socket.socket()
try:
    s.bind(("127.0.0.1", 8080))
except OSError:
    sys.exit(0)
finally:
    s.close()
sys.exit(1)
'
}

if [ "${1:-}" = "stop" ]; then
  if [ -f "$STATE_FILE" ]; then
    RUN_DIR="$(cat "$STATE_FILE" 2>/dev/null || true)"
    if [ -n "$RUN_DIR" ] && [ -d "$RUN_DIR" ]; then
      stop_one "$RUN_DIR/ruoyi-ui.pid" "frontend"
      stop_one "$RUN_DIR/ruoyi-server.pid" "backend"
      rm -rf "$RUN_DIR"
    fi
    rm -f "$STATE_FILE"
  fi
  exit 0
fi

ensure_run_dir
PID_BACKEND="$RUN_DIR/ruoyi-server.pid"
PID_FRONTEND="$RUN_DIR/ruoyi-ui.pid"
LOG_BACKEND="$RUN_DIR/ruoyi-server.log"
LOG_FRONTEND="$RUN_DIR/ruoyi-ui.log"

# 重复启动保护：已在跑就直接退出；否则检查 :8080 端口占用
if [ -f "$PID_BACKEND" ] && kill -0 "$(cat "$PID_BACKEND")" 2>/dev/null; then
  echo "backend already running (pid $(cat "$PID_BACKEND"))"
elif port_8080_in_use; then
  echo "ERROR: port 8080 is already in use; stop the existing listener before starting" >&2
  exit 1
else
  echo "building backend..."
  ( cd "$ROOT/examples" && go build -o "$RUN_DIR/ruoyi-server" ./ruoyi )
  # 在 examples/ruoyi 下运行，避免 ruoyi.db 污染仓库根目录；--demo 启用演示密钥（D-SEC-02）。
  ( cd "$ROOT/examples/ruoyi" && nohup "$RUN_DIR/ruoyi-server" --demo > "$LOG_BACKEND" 2>&1 & echo $! > "$PID_BACKEND" )
  echo "backend starting (pid $(cat "$PID_BACKEND"))  log: $LOG_BACKEND"
fi

if [ -f "$PID_FRONTEND" ] && kill -0 "$(cat "$PID_FRONTEND")" 2>/dev/null; then
  echo "frontend already running (pid $(cat "$PID_FRONTEND"))"
elif [ -d "$UI_DIR/node_modules" ]; then
  ( cd "$UI_DIR" && nohup env NODE_OPTIONS=--openssl-legacy-provider npm run dev > "$LOG_FRONTEND" 2>&1 & echo $! > "$PID_FRONTEND" )
  echo "frontend starting (pid $(cat "$PID_FRONTEND"))  log: $LOG_FRONTEND"
else
  echo "frontend skipped ($UI_DIR/node_modules missing)."
  echo "To fetch UI: RUOYI_UI_SHA256=<sha256> bash scripts/fetch-ruoyi-ui.sh && (cd \"$UI_DIR\" && npm install)"
fi

# 就绪等待
for _ in $(seq 1 30); do
  if curl -sf http://127.0.0.1:8080/readyz >/dev/null 2>&1; then break; fi
  sleep 1
done
curl -s http://127.0.0.1:8080/readyz >/dev/null && echo "backend ready :8080" || echo "WARN backend not ready, see $LOG_BACKEND"
echo "frontend : http://localhost:1024 （webpack 编译约 1-2 分钟，见 $LOG_FRONTEND）"
echo "login: admin / admin123"
