#!/usr/bin/env python3
"""汇总 evals 结果为六维基线表（协议见 evals/README.md、docs/archive/pre-v0.5-planning/roadmap-2027.md 第七节）。

样本契约：results 目录里每个 *.json 必须是一次完整评测记录，字段与类型：
  task(str) group("harness-on"|"harness-off") round(int>=1) pass(bool)
  tokens(int>=0) seconds(number>=0) verify_tax(number 0..1) rework(bool)
  violations(int>=0) changed_lines(int>=0)
verify-only 占位（runner=verify-only 或缺 pass 字段）、缺字段、类型不符、越界样本
一律拒收：逐条写 stderr、整体退出码 1，绝不静默跳过——占位不得混入统计。
配对语义：pair = (task, round) 在 harness-on 与 harness-off 两组均有完整样本；
--require-pairs N 不足即拒收（缺一对即退出 1）。
--protocol v3 启用严格配对与统计检验，--require-gates 强制完整任务集和 ROI 门禁。
退出码：0=成表；1=存在拒收样本、配对不足或强制门禁失败；2=用法或输入目录错误。
"""
import argparse
import json
import math
import random
import statistics
import sys
from pathlib import Path

REQUIRED_GROUPS = ("harness-on", "harness-off")
METRIC_KEYS = [
    "pass_at_1",
    "tokens_median",
    "verify_tax_median",
    "seconds_median",
    "rework_rate",
    "violation_density",
]


def _is_str(v):
    return type(v) is str and v != ""


def _is_int(v):
    return type(v) is int


def _is_num(v):
    return type(v) in (int, float)


def _is_bool(v):
    return type(v) is bool


def validate(sample):
    """返回 None 表示合法，否则返回拒收原因字符串。"""
    if not isinstance(sample, dict):
        return "not a JSON object"
    if sample.get("runner") == "verify-only":
        return "verify-only placeholder"
    checks = [
        ("task", _is_str),
        ("group", lambda v: v in REQUIRED_GROUPS),
        ("round", lambda v: _is_int(v) and v >= 1),
        ("pass", _is_bool),
        ("tokens", lambda v: _is_int(v) and v >= 0),
        ("seconds", lambda v: _is_num(v) and not _is_bool(v) and v >= 0),
        ("verify_tax", lambda v: _is_num(v) and not _is_bool(v) and 0 <= v <= 1),
        ("rework", _is_bool),
        ("violations", lambda v: _is_int(v) and v >= 0),
        ("changed_lines", lambda v: _is_int(v) and v >= 0),
    ]
    for name, ok in checks:
        if name not in sample:
            return "missing field: " + name
        if not ok(sample[name]):
            return "bad field: " + name
    return None


def load(results_dir, extra_check=None):
    """返回 (合法样本列表, 拒收列表[{file, reason}])。"""
    rows, rejected = [], []
    files = sorted(results_dir.glob("*.json"))
    if not files:
        return rows, rejected
    for f in files:
        try:
            sample = json.loads(f.read_text())
        except Exception as e:  # noqa: BLE001
            rejected.append({"file": f.name, "reason": "invalid JSON: " + str(e)})
            continue
        reason = validate(sample)
        if reason is None and extra_check:
            reason = extra_check(sample)
        if reason is not None:
            rejected.append({"file": f.name, "reason": reason})
            continue
        rows.append(sample)
    return rows, rejected


def count_pairs(rows):
    """pair = (task, round) 两组各有完整样本。"""
    seen = {}
    for r in rows:
        seen.setdefault((r["task"], r["round"]), set()).add(r["group"])
    return sum(1 for groups in seen.values() if set(REQUIRED_GROUPS) <= groups)


def _violations_ci95(rows):
    """按题目整簇重采样，保留同一题的各轮观测及其原始权重。"""
    tasks = {}
    for row in rows:
        key = row["task"]
        total, n = tasks.get(key, (0, 0))
        tasks[key] = total + row["violations"], n + 1
    clusters = [tasks[key] for key in sorted(tasks)]
    rng = random.Random(0)
    rates = []
    for _ in range(10_000):
        draw = rng.choices(clusters, k=len(clusters))
        rates.append(sum(v for v, _ in draw) / sum(n for _, n in draw))
    cuts = statistics.quantiles(rates, n=40, method="inclusive")
    return round(cuts[0], 4), round(cuts[-1], 4)


def summarize_group(rows):
    n = len(rows)
    violations = sum(r["violations"] for r in rows)
    total_lines = sum(r["changed_lines"] for r in rows)
    density = "n/a"
    if total_lines > 0:
        density = round(violations * 1000 / total_lines, 4)
    return {
        "pass_at_1": round(sum(1 for r in rows if r["pass"]) / n, 4),
        "tokens_median": statistics.median(r["tokens"] for r in rows),
        "verify_tax_median": round(statistics.median(r["verify_tax"] for r in rows), 4),
        "seconds_median": round(statistics.median(r["seconds"] for r in rows), 2),
        "rework_rate": round(sum(1 for r in rows if r["rework"]) / n, 4),
        "violation_density": density,
        "violations_per_task": round(violations / n, 4),
        "violations_per_task_ci95": _violations_ci95(rows),
    }


def render(table, pairs, counts, results_dir):
    meta = ("配对样本: " + str(pairs) + " 对；"
            + " ".join(g + "=" + str(counts.get(g, 0)) for g in REQUIRED_GROUPS)
            + "；来源: " + str(results_dir))
    lines = [
        "# 六维基线（自动生成）",
        "",
        meta,
        "",
        "| 指标 | harness-on | harness-off |",
        "|---|---|---|",
    ]
    for k in METRIC_KEYS:
        on = table.get("harness-on", {}).get(k, "n/a")
        off = table.get("harness-off", {}).get(k, "n/a")
        lines.append("| " + k + " | " + str(on) + " | " + str(off) + " |")
    lines.extend(["", "| 并行指标 | harness-on | harness-off |", "|---|---|---|"])
    for k in ("violations_per_task", "violations_per_task_ci95"):
        cells = []
        for g in REQUIRED_GROUPS:
            value = table.get(g, {}).get(k, "n/a")
            cells.append("[{:.4f}, {:.4f}]".format(*value) if isinstance(value, tuple) else str(value))
        lines.append(f"| {k} | " + " | ".join(cells) + " |")
    return "\n".join(lines) + "\n"


def main():
    ap = argparse.ArgumentParser(description="汇总评测结果为六维基线表（拒收占位与缺字段样本）")
    ap.add_argument("--input", default="evals/results", help="结果 JSON 目录")
    ap.add_argument("--require-pairs", type=int, default=0, help="最少完整配对数，不足即退出 1")
    ap.add_argument("--metrics", type=int, default=6, help="协议维度数，仅支持 6")
    ap.add_argument("--out", help="基线表输出路径")
    ap.add_argument("--protocol", choices=("v2", "v3"), default="v2")
    ap.add_argument("--tie-epsilon", type=float, help="v3 密度差容差，默认 0.05")
    ap.add_argument("--rounds", type=int, help="v3 每题要求的完整配对轮数")
    ap.add_argument("--require-gates", action="store_true", help="要求完整 v3 任务集，ROI 门禁失败时退出 1")
    args = ap.parse_args()
    v3 = args.protocol == "v3"
    out = Path(args.out or ("evals/baseline-v3.md" if v3 else "evals/baseline.md"))
    if v3:
        import paired
        if args.tie_epsilon is None:
            args.tie_epsilon = 0.05
        if args.tie_epsilon < 0 or not math.isfinite(args.tie_epsilon):
            ap.error("--tie-epsilon must be finite and nonnegative")
        if args.rounds is not None and args.rounds < 1:
            ap.error("--rounds must be positive")
        if out.resolve() == Path(__file__).resolve().with_name("baseline-v2.md"):
            ap.error("baseline-v2.md is frozen")
    elif args.tie_epsilon is not None or args.rounds is not None or args.require_gates:
        ap.error("--tie-epsilon, --rounds and --require-gates require --protocol v3")

    if args.metrics != 6:
        print("unsupported --metrics " + str(args.metrics) + ": only the 6-dim protocol is defined", file=sys.stderr)
        sys.exit(2)
    results_dir = Path(args.input)
    if not results_dir.is_dir():
        print("results dir missing: " + str(results_dir), file=sys.stderr)
        sys.exit(2)

    rows, rejected = load(results_dir, paired.validate if v3 else None)
    for r in rejected:
        print("REJECTED " + r["file"] + ": " + r["reason"], file=sys.stderr)
    if rejected:
        print("refused: " + str(len(rejected)) + " invalid sample(s); fix or remove them before summarizing", file=sys.stderr)
        sys.exit(1)
    if not rows:
        print("no samples in " + str(results_dir), file=sys.stderr)
        sys.exit(1)

    passed = True
    if v3:
        try:
            aligned = paired.align(rows, REQUIRED_GROUPS, args.rounds, args.require_gates)
        except (ValueError, OSError) as exc:
            sys.exit("refused: " + str(exc))
        pairs = len(aligned)
    else:
        if any(row.get("protocol") == "v3" for row in rows):
            sys.exit("refused: use --protocol v3 for v3 samples")
        pairs = count_pairs(rows)
    if pairs < args.require_pairs:
        print("refused: pairs=" + str(pairs) + " < require-pairs=" + str(args.require_pairs), file=sys.stderr)
        sys.exit(1)

    counts = {}
    for g in REQUIRED_GROUPS:
        counts[g] = sum(1 for r in rows if r["group"] == g)
    table = {}
    for g in REQUIRED_GROUPS:
        group_rows = [r for r in rows if r["group"] == g]
        if group_rows:
            table[g] = summarize_group(group_rows)

    report = render(table, pairs, counts, results_dir)
    if v3:
        supplement, passed = paired.report(aligned, args.tie_epsilon, args.require_gates)
        report += supplement
    out.write_text(report)
    print(report, end="")
    sys.exit(1 if args.require_gates and not passed else 0)


if __name__ == "__main__":
    main()
