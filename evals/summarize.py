#!/usr/bin/env python3
"""汇总 evals/results/*.json 为 6 维基线表（写入 evals/baseline.md）。

verify-only 占位结果不计入统计；带 pass/tokens/seconds 字段的完整结果
按组聚合并输出中位数。
"""
import json
import statistics
import sys
from pathlib import Path

RESULTS = Path(__file__).parent / "results"
METRICS = ["pass_rate", "tokens_median", "seconds_median", "rework_rate"]


def load():
    rows = []
    for f in sorted(RESULTS.glob("*.json")):
        try:
            rows.append(json.loads(f.read_text()))
        except Exception as e:  # noqa: BLE001
            print(f"skip {f.name}: {e}", file=sys.stderr)
    return rows


def summarize(rows):
    by_group = {}
    for r in rows:
        if "pass" not in r:  # verify-only 占位
            continue
        by_group.setdefault(r["group"], []).append(r)
    out = {}
    for g, rs in by_group.items():
        out[g] = {
            "pass_rate": sum(1 for r in rs if r["pass"]) / len(rs),
            "tokens_median": statistics.median(r["tokens"] for r in rs),
            "seconds_median": statistics.median(r["seconds"] for r in rs),
            "rework_rate": sum(1 for r in rs if r.get("rework")) / len(rs),
        }
    return out


def main():
    rows = load()
    summary = summarize(rows)
    lines = ["# 6 维基线（自动生成）", "", "| 指标 | harness-on | harness-off |", "|---|---|---|"]
    keys = METRICS
    for k in keys:
        lines.append(
            f"| {k} | {summary.get('harness-on', {}).get(k, 'n/a')} | {summary.get('harness-off', {}).get(k, 'n/a')} |"
        )
    if not summary:
        lines += ["", "> 暂无完整 agent 跑分（只有 verify-only 占位）。协议见 README.md。"]
    (Path(__file__).parent / "baseline.md").write_text("\n".join(lines) + "\n")
    print("\n".join(lines))


if __name__ == "__main__":
    main()
