#!/usr/bin/env bash
# gGo Phase 4 对照评测驱动（协议骨架，见 evals/README.md）。
# 用法: bash evals/run.sh --model <route> --rounds N
set -euo pipefail
cd "$(dirname "$0")/.."

MODEL="default"
ROUNDS=5
TASKS="evals/tasks.json"
while [[ $# -gt 0 ]]; do
  case "$1" in
    --model) MODEL="$2"; shift 2 ;;
    --rounds) ROUNDS="$2"; shift 2 ;;
    --tasks) TASKS="$2"; shift 2 ;;
    *) echo "unknown flag $1" >&2; exit 2 ;;
  esac
done

mkdir -p evals/results
# 每轮：ggo 门禁自检（确定性前置），然后调用外部 agent runner。
# agent runner 由评测方注入（harness on/off 两种注入配置），
# 协议：stdin=任务 prompt，stdout=JSON {pass, tokens, seconds, patch}。
for round in $(seq 1 "$ROUNDS"); do
  for id in $(python3 -c "import json;print(' '.join(t['id'] for t in json.load(open('$TASKS'))['tasks']))"); do
    for group in harness-on harness-off; do
      out="evals/results/${id}-${group}-r${round}.json"
      [[ -s "$out" ]] && { echo "skip $out"; continue; }
      echo ">> $id $group round $round (model=$MODEL)"
      # 占位执行器：仅运行确定性 verify 部分；真实 agent 接入见 README。
      echo "{\"task\":\"$id\",\"group\":\"$group\",\"round\":$round,\"model\":\"$MODEL\",\"runner\":\"verify-only\"}" > "$out"
    done
  done
done
python3 evals/summarize.py
