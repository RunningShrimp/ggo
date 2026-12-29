#!/usr/bin/env bash
# drill_b5_alerts.sh — B5 告警送达演练：真实 Prometheus + Alertmanager + orderkit。
# 故障注入方式：杀掉 orderkit 进程，制造管理面抓取失败与指标消失（遥测中断）。
# 判定：每轮告警送达本地 webhook ≤300s；三轮无一漏报；恢复后告警可解析。
# 未覆盖：5xx/延迟两类规则无法在不改生产装配的前提下注入，值班人确认与逐笔关联需人工。
# 用法：bash scripts/drill_b5_alerts.sh [--rounds N] [--out FILE]
set -euo pipefail

ROUNDS=3
OUT=""
while [ $# -gt 0 ]; do
  case "$1" in
    --rounds) ROUNDS=${2:?}; shift 2 ;;
    --out) OUT=${2:?}; shift 2 ;;
    *) echo "usage: drill_b5_alerts.sh [--rounds N] [--out FILE]" >&2; exit 2 ;;
  esac
done

ROOT=$(cd "$(dirname "$0")/.." && pwd)
# 镜像可用环境变量覆盖（quay.io 与 docker.io 同名不同源，拉取速度可能差很多）。
PROM_IMG=${PROM_IMG:-docker.io/prom/prometheus:v2.55.1}
AM_IMG=${AM_IMG:-docker.io/prom/alertmanager:v0.27.0}
BIZ_PORT=${BIZ_PORT:-18080}
ADMIN_PORT=${ADMIN_PORT:-9091}
AM_PORT=${AM_PORT:-19093}
PROM_PORT=${PROM_PORT:-19090}
HOOK_PORT=${HOOK_PORT:-19099}
DELIVERY_LIMIT=300

need() { command -v "$1" >/dev/null || { echo "missing: $1" >&2; exit 2; }; }
need podman; need curl; need python3; need go
for img in "$PROM_IMG" "$AM_IMG"; do
  podman image exists "$img" || { echo "missing image: $img（先 podman pull）" >&2; exit 2; }
done

TMP=$(mktemp -d)
LOG=$TMP/received.jsonl
: >"$LOG"
OK_ORDERKIT="$TMP/orderkit"
OK_PID=""
REC_PID=""

cleanup() {
  [ -n "$OK_PID" ] && kill "$OK_PID" 2>/dev/null || true
  [ -n "$REC_PID" ] && kill "$REC_PID" 2>/dev/null || true
  podman rm -f b5-prom b5-am >/dev/null 2>&1 || true
  [ -n "${TMP:-}" ] && rm -rf "$TMP" || true
}
trap cleanup EXIT

say() { printf '%s\n' "$*"; }

# ---- 本地 webhook 接收端：Alertmanager 的投递落点，逐条记时间戳 ----
cat >"$TMP/receiver.py" <<'PY'
import json, sys, time
from http.server import BaseHTTPRequestHandler, HTTPServer

log, port = sys.argv[1], int(sys.argv[2])

class H(BaseHTTPRequestHandler):
    def do_POST(self):
        n = int(self.headers.get("Content-Length", "0"))
        body = self.rfile.read(n)
        try:
            data = json.loads(body)
        except Exception:
            data = {}
        rec = {
            "ts": time.time(),
            "status": data.get("status"),
            "alerts": [
                {"name": a.get("labels", {}).get("alertname"), "status": a.get("status")}
                for a in data.get("alerts", [])
            ],
        }
        with open(log, "a") as f:
            f.write(json.dumps(rec) + "\n")
        self.send_response(200)
        self.end_headers()

    def log_message(self, *a):
        pass

HTTPServer(("127.0.0.1", port), H).serve_forever()
PY
python3 "$TMP/receiver.py" "$LOG" "$HOOK_PORT" &
REC_PID=$!

# ---- Prometheus / Alertmanager 配置：容器内经 host.containers.internal 访问宿主 ----
cat >"$TMP/prometheus.yml" <<YML
global:
  scrape_interval: 5s
  evaluation_interval: 5s
rule_files:
  - /etc/prometheus/alerts.yml
alerting:
  alertmanagers:
    - static_configs:
        - targets: ["host.containers.internal:${AM_PORT}"]
scrape_configs:
  - job_name: orderkit-admin
    static_configs:
      - targets: ["host.containers.internal:${ADMIN_PORT}"]
YML

cat >"$TMP/alertmanager.yml" <<YML
route:
  receiver: drill-hook
  group_by: ["alertname"]
  group_wait: 5s
  group_interval: 10s
  repeat_interval: 4h
receivers:
  - name: drill-hook
    webhook_configs:
      - url: "http://host.containers.internal:${HOOK_PORT}/alerts"
        send_resolved: true
YML

podman run -d --rm --name b5-am -p "${AM_PORT}:9093" \
  -v "$TMP/alertmanager.yml:/etc/alertmanager/alertmanager.yml:ro" \
  "$AM_IMG" --config.file=/etc/alertmanager/alertmanager.yml --log.level=warn >/dev/null
podman run -d --rm --name b5-prom -p "${PROM_PORT}:9090" \
  -v "$TMP/prometheus.yml:/etc/prometheus/prometheus.yml:ro" \
  -v "$ROOT/deploy/orderkit/alerts.yml:/etc/prometheus/alerts.yml:ro" \
  "$PROM_IMG" --config.file=/etc/prometheus/prometheus.yml --storage.tsdb.path=/prometheus \
  --log.level=warn >/dev/null

start_orderkit() {
  ORDERKIT_LISTEN="127.0.0.1:${BIZ_PORT}" \
  ORDERKIT_ADMIN_ADDR="127.0.0.1:${ADMIN_PORT}" \
  ORDERKIT_ENV=drill \
  ORDERKIT_API_KEY=drill-secret-at-least-32-bytes-ok \
    "$OK_ORDERKIT" >"$TMP/orderkit.log" 2>&1 &
  OK_PID=$!
  for _ in $(seq 1 100); do
    curl -fsS "http://127.0.0.1:${ADMIN_PORT}/healthz" >/dev/null 2>&1 && return 0
    sleep 0.2
  done
  say "orderkit 未就绪"
  tail -n 30 "$TMP/orderkit.log" >&2 || true
  return 1
}

target_up() {
  curl -fsS "http://127.0.0.1:${PROM_PORT}/api/v1/query?query=up%7Bjob%3D%22orderkit-admin%22%7D" 2>/dev/null \
    | grep -q '"value":\[[0-9.]*,"1"\]'
}

now() { python3 -c 'import time; print("%.3f" % time.time())'; }

hook_ts() { # name status [after_ts]：只看 after_ts 之后的投递，避免命中上一轮的记录
  python3 - "$LOG" "$1" "$2" "${3:-0}" <<'PY'
import json, sys
log, name, want, after = sys.argv[1], sys.argv[2], sys.argv[3], float(sys.argv[4])
try:
    rows = [json.loads(l) for l in open(log) if l.strip()]
except FileNotFoundError:
    sys.exit(1)
for r in rows:
    if r["ts"] < after:
        continue
    for a in r.get("alerts", []):
        if a.get("name") == name and a.get("status") == want:
            print("%.3f" % r["ts"])
            sys.exit(0)
sys.exit(1)
PY
}

wait_alert() { # name status timeout_s [after_ts]
  local deadline=$(( $(date +%s) + $3 ))
  local after=${4:-0}
  while [ "$(date +%s)" -lt "$deadline" ]; do
    if hook_ts "$1" "$2" "$after" >/dev/null 2>&1; then return 0; fi
    sleep 1
  done
  return 1
}

say "=== 启动 orderkit（业务 :${BIZ_PORT} / 管理面 :${ADMIN_PORT}）"
( cd "$ROOT/examples" && go build -o "$OK_ORDERKIT" ./orderkit )
start_orderkit || exit 1
say "=== 等待 Prometheus 抓取成功"
for _ in $(seq 1 60); do target_up && break; sleep 2; done
target_up || { say "抓取始终未成功，演练中止（不产出结论）"; exit 1; }

RESULT="$TMP/rounds.txt"
: >"$RESULT"
FAIL=0
for round in $(seq 1 "$ROUNDS"); do
  say "=== 第 ${round}/${ROUNDS} 轮：杀掉实例，制造遥测中断"
  kill "$OK_PID"; wait "$OK_PID" 2>/dev/null || true; OK_PID=""
  T0=$(now)
  if ! wait_alert OrderkitDown firing 420 "$T0"; then
    say "  未收到 OrderkitDown 告警：漏报"
    echo "round=${round} firing=missed" >>"$RESULT"
    FAIL=1
    start_orderkit || exit 1
    continue
  fi
  if wait_alert OrderkitTelemetryStale firing 420 "$T0"; then
    TTS=$(hook_ts OrderkitTelemetryStale firing "$T0")
    TLAT=$(python3 -c "print('%.1f' % ($TTS - $T0))")
    say "  遥测中断告警送达 ${TLAT}s"
    echo "round=${round} telemetry_firing_s=${TLAT}" >>"$RESULT"
  else
    say "  未收到 OrderkitTelemetryStale：遥测中断告警漏报"
    echo "round=${round} telemetry_firing=missed" >>"$RESULT"
    FAIL=1
  fi
  T1=$(hook_ts OrderkitDown firing "$T0")
  LAT=$(python3 -c "print('%.1f' % ($T1 - $T0))")
  # 负数说明命中了上一轮记录或时钟异常，一律判失败，不给假 PASS。
  WITHIN=$(python3 -c "print('yes' if 0 <= $LAT <= $DELIVERY_LIMIT else 'no')")
  say "  送达 ${LAT}s（上限 ${DELIVERY_LIMIT}s）within=${WITHIN}"
  [ "$WITHIN" = yes ] || FAIL=1
  echo "round=${round} t0=${T0} delivered=${T1} latency_s=${LAT} within_limit=${WITHIN}" >>"$RESULT"

  say "  恢复实例并等待告警解析"
  start_orderkit || exit 1
  TR=$(now)
  if wait_alert OrderkitDown resolved 420 "$TR"; then
    say "  实例告警已解析"
  else
    say "  实例告警未解析（下一轮可能不重发）"; FAIL=1
  fi
  if wait_alert OrderkitTelemetryStale resolved 420 "$TR"; then
    say "  遥测告警已解析"
    echo "round=${round} telemetry_resolved=yes" >>"$RESULT"
  else
    say "  遥测告警未解析：规则可能写错（如用惰性序列做 absent）"
    echo "round=${round} telemetry_resolved=no" >>"$RESULT"
    FAIL=1
  fi
  sleep 2
done

say
say "=== 结果"
cat "$RESULT"
say "结论：$([ "$FAIL" -eq 0 ] && echo 'PASS（三轮均在时限内送达并可解析）' || echo 'FAIL（见上表）')"
if [ -n "$OUT" ]; then
  mkdir -p "$(dirname "$OUT")"
  {
    echo "drill b5 alerts $(date -u +%Y-%m-%dT%H:%M:%SZ)"
    echo "images ${PROM_IMG} ${AM_IMG}"
    echo "delivery_limit_s ${DELIVERY_LIMIT}"
    cat "$RESULT"
    echo "--- alertmanager 投递原文（received.jsonl）"
    cat "$LOG"
  } >"$OUT"
  say "证据：${OUT}"
fi
[ "$FAIL" -eq 0 ]
