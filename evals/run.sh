#!/usr/bin/env bash
# gGo 对照评测驱动（协议骨架，见 evals/README.md）。
# 用法: bash evals/run.sh --model <route> --rounds N [--tasks evals/tasks.json] [--out evals/results]
set -euo pipefail
cd "$(dirname "$0")/.."

MODEL="default"
ROUNDS=5
TASKS="evals/tasks.json"
OUT="evals/results"
while [[ $# -gt 0 ]]; do
  case "$1" in
    --model) MODEL="$2"; shift 2 ;;
    --rounds) ROUNDS="$2"; shift 2 ;;
    --tasks) TASKS="$2"; shift 2 ;;
    --out) OUT="$2"; shift 2 ;;
    *) echo "unknown flag $1" >&2; exit 2 ;;
  esac
done

mkdir -p "$OUT"
# 每轮把任务 prompt 喂给外部 agent runner（评测方注入，harness on/off 两种配置）。
# 完整样本契约（summarize.py 校验）：{task,group,round,pass,tokens,seconds,
# verify_tax,rework,violations,changed_lines}。
# runner 未接入前写 verify-only 占位；占位缺 pass 字段，汇总器一律拒收，不计分。
for round in $(seq 1 "$ROUNDS"); do
  for id in $(python3 -c "import json;print(' '.join(t['id'] for t in json.load(open('$TASKS'))['tasks']))"); do
    for group in harness-on harness-off; do
      out="$OUT/${id}-${group}-r${round}.json"
      [[ -s "$out" ]] && { echo "skip $out"; continue; }
      echo ">> $id $group round $round (model=$MODEL)"
      echo "{\"task\":\"$id\",\"group\":\"$group\",\"round\":$round,\"model\":\"$MODEL\",\"runner\":\"verify-only\"}" > "$out"
    done
  done
done

# 只有存在完整样本（含 pass 字段）时才汇总；纯占位目录无可统计，明确说明后跳过。
if ls "$OUT"/*.json >/dev/null 2>&1 && grep -lq '"pass"' "$OUT"/*.json; then
  python3 evals/summarize.py --input "$OUT" --require-pairs 1 --metrics 6 --out evals/baseline.md
else
  echo "no complete samples in $OUT (verify-only placeholders only); skip summarize"
fi