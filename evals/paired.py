"""Paired, two-sided tests for Eval v3. Uses only the Python standard library."""
import json
import math
import random
import statistics
from decimal import Decimal
from fractions import Fraction
from itertools import groupby
from pathlib import Path


def validate(row):
    """Extra v3 checks after summarize.validate. Budget stops remain in both arms."""
    if row.get("protocol") != "v3":
        return "expected protocol v3"
    if not isinstance(row.get("model"), str) or not row["model"].strip():
        return "bad field: model"
    for key in ("compile_errors", "trace_tool_calls", "smoke_calls", "smoke_successes"):
        if type(row.get(key)) is not int or row[key] < 0:
            return "missing or bad field: " + key
    if row["smoke_successes"] > row["smoke_calls"]:
        return "smoke_successes exceeds smoke_calls"
    if type(row.get("capped")) is not bool:
        return "missing or bad field: capped"
    if not math.isfinite(row["seconds"]):
        return "nonfinite seconds"
    if row.get("audit_error"):
        return "audit_error: unavailable violation count"
    if row.get("agent_error") not in (None, "", "cap", "timeout", "steps"):
        return "agent_error: incomplete measurement"


def align(rows, groups, rounds, require_gates):
    """Fail closed on duplicates and holes before constructing aligned arrays."""
    for key in ("model", "thinking", "runner"):
        if any(r.get(key) != rows[0].get(key) for r in rows):
            raise ValueError("mixed " + key)
    budgets = {}
    index = {g: {} for g in groups}
    for row in rows:
        cap = row.get("cap_tokens")
        if budgets.setdefault(row["task"], cap) != cap:
            raise ValueError(f"mixed cap_tokens for {row['task']}")
        key = (row["task"], row["round"])
        arm = index[row["group"]]
        if key in arm:
            raise ValueError(f"duplicate {key} {row['group']}")
        arm[key] = row
    on, off = index.values()
    if on.keys() != off.keys():
        raise ValueError(f"missing pair for {min(on.keys() ^ off.keys())}")
    tasks = {t for t, _ in on}
    n = rounds or max(r for _, r in on)
    if len(on) != n * len(tasks) or any(r > n for _, r in on):
        raise ValueError(f"expected rounds 1..{n} for each task")
    if require_gates:
        manifest = json.loads(Path(__file__).with_name("tasks_v3.json").read_text())
        expected = {item["id"] for item in manifest["tasks"]}
        if tasks != expected or len(expected) != 21:
            raise ValueError("require all 21 tasks from tasks_v3.json")
    return [(on[key], off[key]) for key in sorted(on)]


def fisher(a, b, c, d):
    """Fixed-margin 2×2 exact test, comparing integer weights to include ties."""
    k = a + c
    m, n = a + b, c + d

    def weight(i):
        return math.comb(m, i) * math.comb(n, k - i)

    observed = weight(a)
    weights = map(weight, range(max(0, k - n), min(k, m) + 1))
    return sum(w for w in weights if w <= observed) / math.comb(m + n, k)


def mcnemar(b, c):
    """Double the smaller exact binomial tail of discordant pairs."""
    n = b + c
    tail = sum(math.comb(n, i) for i in range(min(b, c) + 1))
    return min(1, 2 * tail / (1 << n))


def wilcoxon(differences):
    """Exact sign permutations, dropping zeros and using tied midranks × 2."""
    diffs = sorted((d for d in differences if d), key=abs)
    ranks = []
    positive = 0
    for _, block in groupby(diffs, key=abs):
        tied = list(block)
        rank = 2 * len(ranks) + len(tied) + 1
        ranks.extend([rank] * len(tied))
        positive += rank * sum(d > 0 for d in tied)
    tail = min(positive, sum(ranks) - positive)
    counts = [1] + [0] * tail
    for rank in ranks:
        for i in range(tail, rank - 1, -1):
            counts[i] += counts[i - rank]
    return min(1, 2 * sum(counts) / (1 << len(ranks)))


def _metrics(rows):
    n = len(rows)
    v = sum(r["violations"] for r in rows)
    lines = sum(r["changed_lines"] for r in rows)
    return {
        "pass_at_1": sum(r["pass"] for r in rows) / n,
        "rework_rate": sum(r["rework"] for r in rows) / n,
        "tokens_median": statistics.median(r["tokens"] for r in rows),
        "seconds_median": statistics.median(r["seconds"] for r in rows),
        "violations_per_task": v / n,
        "violation_density": v * 1000 / lines if lines else None,
    }


def _bootstrap(pairs):
    """Sample whole tasks, preserving rounds and treatment pairs within each draw."""
    clusters = [list(block) for _, block in groupby(pairs, key=lambda p: p[0]["task"])]
    rng = random.Random(0)
    draws = {}
    for _ in range(10_000):
        tasks = rng.choices(clusters, k=len(clusters))
        on, off = map(_metrics, zip(*(pair for task in tasks for pair in task)))
        for name, x in on.items():
            if x is not None and off[name] is not None:
                draws.setdefault(name, []).append(x - off[name])
    intervals = {}
    for key, values in draws.items():
        if len(values) >= 2:
            cuts = statistics.quantiles(values, n=40, method="inclusive")
            intervals[key] = cuts[0], cuts[-1]
    return intervals, len(draws.get("violation_density", []))


def _density(arms, epsilon):
    table = []
    for rows in arms:
        v = sum(r["violations"] for r in rows)
        lines = sum(r["changed_lines"] for r in rows)
        if not lines:
            return None, "n/a"
        table.extend((v, lines - v))
    a, b, c, d = table
    p = fisher(*table) if min(table) >= 0 else None
    delta = Fraction(a * 1000, a + b) - Fraction(c * 1000, c + d)
    if max(a, c) <= 1 or abs(delta) <= Fraction(str(epsilon)):
        return p, "tie"
    return p, "win" if delta < 0 else "loss"


def diagnostics(rows):
    calls = sum(r["smoke_calls"] for r in rows)
    successes = sum(r["smoke_successes"] for r in rows)
    return {
        "compile_errors": sum(r["compile_errors"] for r in rows),
        "capped_rate": round(sum(r["capped"] for r in rows) / len(rows), 4),
        "trace_tool_calls_median": statistics.median(r["trace_tool_calls"] for r in rows),
        "smoke_call_success_rate": round(successes / calls, 4) if calls else "n/a",
    }


def report(pairs, epsilon, require_gates):
    """Return the Markdown supplement and unrounded directional gate decision."""
    arms = tuple(zip(*pairs))
    on, off = map(_metrics, arms)
    intervals, valid = _bootstrap(pairs)
    tests = {}
    for metric, key in (("pass_at_1", "pass"), ("rework_rate", "rework")):
        b = sum(x[key] and not y[key] for x, y in pairs)
        c = sum(y[key] and not x[key] for x, y in pairs)
        tests[metric] = "McNemar", mcnemar(b, c)
    for key in ("tokens", "seconds"):
        differences = (Decimal(str(x[key])) - Decimal(str(y[key])) for x, y in pairs)
        tests[key + "_median"] = "Wilcoxon", wilcoxon(differences)
    p, density = _density(arms, epsilon)
    tests["violation_density"] = "Fisher", p
    conditions = {
        "pass_at_1": on["pass_at_1"] > off["pass_at_1"],
        "rework_rate": on["rework_rate"] < off["rework_rate"],
        "tokens_median": on["tokens_median"] < off["tokens_median"],
        "violations_per_task": (on["violations_per_task"] <= off["violations_per_task"]
                                and intervals["violations_per_task"][1] <= 0),
    }
    passed = all(conditions.values()) and density in ("tie", "win")
    verdicts = {key: "PASS" if ok else "FAIL" for key, ok in conditions.items()}
    verdicts["violation_density"] = density

    model = pairs[0][0]["model"]
    decision = ("ROI: PASS" if passed else "ROI: FAIL") if require_gates else "未核验全量门禁"
    lines = ["", "## Eval v3", "", f"模型 {model}，tie_epsilon={epsilon}，{decision}",
             "", "| 诊断 | harness-on | harness-off |", "|---|---|---|"]
    left, right = map(diagnostics, arms)
    for key, value in left.items():
        lines.append(f"| {key} | {value} | {right[key]} |")
    lines.extend(["", "| 指标 | on − off 配对 Bootstrap 95% CI | 双侧检验 | p-value | 门禁 |",
                  "|---|---|---|---|---|"])
    for key in on:
        ci = "[{:.4f}, {:.4f}]".format(*intervals[key]) if key in intervals else "n/a"
        name, p = tests.get(key, ("—", None))
        value = f"{p:.8g}" if p is not None else ("n/a" if name == "Fisher" else "—")
        lines.append(f"| {key} | {ci} | {name} | {value} | {verdicts.get(key, '—')} |")
    lines.extend(["", f"按题整簇配对重采样 10,000 次，随机种子为 0，密度差有效抽样 {valid} 次。",
                  "主门禁要求每样本违规均值差及其区间上界均不超过 0。其余门禁按未舍入的观测值判定。",
                  "检验只用于描述统计波动。Fisher 使用违规数与改动行数减违规数，单元格为负时记为 n/a。"])
    return "\n".join(lines) + "\n", passed
