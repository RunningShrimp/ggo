#!/usr/bin/env bash
# ruoyi-dev.sh — 一键启动若依演示（gGo 后端 :8080 + RuoYi-Vue 前端 :1024）
# 用法: ./scripts/ruoyi-dev.sh          # 前台占用 Shell？不会——两者均 nohup 后台化，日志在 /tmp
#       ./scripts/ruoyi-dev.sh stop     # 按 pidfile 停止
# 说明: 从你自己的终端运行（进程归属你的终端，不随 AI 会话结束被回收）。
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

export GOCACHE="$ROOT/.gocache" GOMODCACHE="$ROOT/.gomodcache" GOSUMDB=off

PID_BACKEND=/tmp/ruoyi-server.pid
PID_FRONTEND=/tmp/ruoyi-ui.pid

stop_one() { # $1=pidfile $2=name
  if [ -f "$1" ]; then
    pid=$(cat "$1" 2>/dev/null || true)
    if [ -n "${pid}" ] && kill -0 "$pid" 2>/dev/null; then
      kill "$pid" && echo "$2 stopped (pid $pid)"
    fi
    rm -f "$1"
  fi
}

if [ "${1:-}" = "stop" ]; then
  stop_one "$PID_FRONTEND" "frontend"
  stop_one "$PID_BACKEND"  "backend"
  exit 0
fi

# 重复启动保护：已在跑就直接退出
if [ -f "$PID_BACKEND" ] && kill -0 "$(cat "$PID_BACKEND")" 2>/dev/null; then
  echo "backend already running (pid $(cat "$PID_BACKEND"))"
else
  echo "building backend..."
  ( cd "$ROOT/examples" && go build -o /tmp/ruoyi-server ./ruoyi )
  # --demo：D-SEC-02 后未提供密钥会 fail-closed，演示脚本显式走内置演示密钥
  nohup /tmp/ruoyi-server --demo > /tmp/ruoyi-server.log 2>&1 &
  echo $! > "$PID_BACKEND"
  echo "backend starting (pid $!)  log: /tmp/ruoyi-server.log"
fi

if [ -f "$PID_FRONTEND" ] && kill -0 "$(cat "$PID_FRONTEND")" 2>/dev/null; then
  echo "frontend already running (pid $(cat "$PID_FRONTEND"))"
elif [ -d "$ROOT/examples/ruoyi/ui/node_modules" ]; then
  ( cd "$ROOT/examples/ruoyi/ui" && nohup env NODE_OPTIONS=--openssl-legacy-provider npm run dev > /tmp/ruoyi-ui.log 2>&1 & echo $! > "$PID_FRONTEND" )
  echo "frontend starting (pid $(cat "$PID_FRONTEND"))  log: /tmp/ruoyi-ui.log"
else
  echo "frontend skipped (examples/ruoyi/ui/node_modules missing)."
  echo "To fetch UI: RUOYI_UI_SHA256=<sha256> bash scripts/fetch-ruoyi-ui.sh && (cd examples/ruoyi/ui && npm install)"
fi

# 就绪等待
for i in $(seq 1 30); do
  if curl -sf http://127.0.0.1:8080/readyz >/dev/null 2>&1; then break; fi
  sleep 1
done
curl -s http://127.0.0.1:8080/readyz >/dev/null && echo "backend ready :8080" || echo "WARN backend not ready, see /tmp/ruoyi-server.log"
echo "frontend : http://localhost:1024 （webpack 编译约 1-2 分钟，见 /tmp/ruoyi-ui.log）"
echo "login: admin / admin123"
