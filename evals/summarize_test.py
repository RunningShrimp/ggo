#!/usr/bin/env python3
"""summarize.py 的离线自测：合成样本只写入 tempfile 目录，绝不进 evals/results。

运行：python3 evals/summarize_test.py -v
覆盖：占位拒收、缺字段拒收、50 对成表、缺一对拒收、--metrics 校验、坏 JSON 拒收。
"""
import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

SUMMARIZE = str(Path(__file__).resolve().parent / "summarize.py")


def sample(task, group, rnd, **over):
    base = {
        "task": task,
        "group": group,
        "round": rnd,
        "pass": True,
        "tokens": 1000,
        "seconds": 60.0,
        "verify_tax": 0.2,
        "rework": False,
        "violations": 0,
        "changed_lines": 100,
    }
    base.update(over)
    return base


def write_results(d, samples):
    for i, s in enumerate(samples):
        (d / ("s%03d.json" % i)).write_text(json.dumps(s))


def run_summarize(indir, out, extra=()):
    return subprocess.run(
        [sys.executable, SUMMARIZE, "--input", str(indir), "--metrics", "6", "--out", str(out)] + list(extra),
        capture_output=True, text=True, timeout=60)


class SummarizeTest(unittest.TestCase):
    def full_pairs(self, n_tasks=10, n_rounds=5, **over):
        out = []
        for t in range(n_tasks):
            for r in range(1, n_rounds + 1):
                for g in ("harness-on", "harness-off"):
                    out.append(sample("T%02d" % t, g, r, **over))
        return out

    def test_placeholder_rejected(self):
        with tempfile.TemporaryDirectory() as tmp:
            d = Path(tmp) / "res"
            d.mkdir()
            write_results(d, [
                {"task": "T01", "group": "harness-on", "round": 1, "model": "m", "runner": "verify-only"},
                sample("T01", "harness-off", 1),
            ])
            r = run_summarize(d, Path(tmp) / "baseline.md")
            self.assertEqual(r.returncode, 1)
            self.assertIn("verify-only placeholder", r.stderr)
            self.assertFalse((Path(tmp) / "baseline.md").exists())

    def test_missing_field_rejected(self):
        with tempfile.TemporaryDirectory() as tmp:
            d = Path(tmp) / "res"
            d.mkdir()
            bad = sample("T01", "harness-on", 1)
            del bad["tokens"]
            write_results(d, [bad, sample("T01", "harness-off", 1)])
            r = run_summarize(d, Path(tmp) / "baseline.md")
            self.assertEqual(r.returncode, 1)
            self.assertIn("missing field: tokens", r.stderr)

    def test_bad_json_rejected(self):
        with tempfile.TemporaryDirectory() as tmp:
            d = Path(tmp) / "res"
            d.mkdir()
            (d / "broken.json").write_text("{not json")
            write_results(d, [sample("T01", "harness-on", 1), sample("T01", "harness-off", 1)])
            r = run_summarize(d, Path(tmp) / "baseline.md")
            self.assertEqual(r.returncode, 1)
            self.assertIn("invalid JSON", r.stderr)

    def test_fifty_pairs_ok_and_six_metrics(self):
        with tempfile.TemporaryDirectory() as tmp:
            d = Path(tmp) / "res"
            d.mkdir()
            write_results(d, self.full_pairs())
            out = Path(tmp) / "baseline.md"
            r = run_summarize(d, out, extra=["--require-pairs", "50"])
            self.assertEqual(r.returncode, 0, r.stderr)
            text = out.read_text()
            for metric in ("pass_at_1", "tokens_median", "verify_tax_median",
                           "seconds_median", "rework_rate", "violation_density"):
                self.assertIn(metric, text)
            self.assertIn("50 对", text)
            self.assertIn("| 1.0 | 1.0 |", text)

    def test_missing_pair_rejected(self):
        with tempfile.TemporaryDirectory() as tmp:
            d = Path(tmp) / "res"
            d.mkdir()
            rows = self.full_pairs()
            rows = rows[:-1]  # 拿掉一个样本 → 只剩 49 对
            write_results(d, rows)
            r = run_summarize(d, Path(tmp) / "baseline.md", extra=["--require-pairs", "50"])
            self.assertEqual(r.returncode, 1)
            self.assertIn("pairs=49", r.stderr)

    def test_metrics_flag_validation(self):
        with tempfile.TemporaryDirectory() as tmp:
            d = Path(tmp)
            r = run_summarize(d, Path(tmp) / "baseline.md", extra=["--metrics", "5"])
            self.assertEqual(r.returncode, 2)
            self.assertIn("only the 6-dim protocol", r.stderr)

    def test_empty_dir_usage_error(self):
        with tempfile.TemporaryDirectory() as tmp:
            r = run_summarize(Path(tmp) / "nope", Path(tmp) / "baseline.md")
            self.assertEqual(r.returncode, 2)


def v3_pairs(tasks, rounds=1):
    rows = []
    for task in tasks:
        for rnd in range(1, rounds + 1):
            for group in ("harness-on", "harness-off"):
                on = group == "harness-on"
                row = sample(task, group, rnd, protocol="v3", model="local-fixture",
                             compile_errors=0 if on else 2, trace_tool_calls=1 if on else 0,
                             smoke_calls=2 if on else 0, smoke_successes=int(on), capped=not on,
                             tokens=10 if on else 11, seconds=0.25 if on else 1.5, rework=not on)
                row["pass"] = on
                rows.append(row)
    return rows


class PairedTest(unittest.TestCase):
    def report(self, rows, *extra):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            write_results(root, rows)
            out = root / "report.md"
            result = run_summarize(root, out, ["--protocol", "v3", *extra])
            self.assertEqual(out.read_text() if out.exists() else "", result.stdout)
            return result

    def test_exact_two_sided_probabilities(self):
        import paired
        self.assertAlmostEqual(paired.fisher(1, 9, 11, 3), 0.0027594561852200836)
        self.assertAlmostEqual(paired.fisher(11, 3, 1, 9), 0.0027594561852200836)
        self.assertEqual(paired.fisher(0, 20, 0, 80), 1)
        self.assertEqual(paired.mcnemar(0, 0), 1)
        self.assertEqual(paired.mcnemar(1, 7), 18 / 256)
        self.assertEqual(paired.mcnemar(7, 1), 18 / 256)
        self.assertEqual(paired.wilcoxon([0, 0]), 1)
        self.assertEqual(paired.wilcoxon([1, -1, 2, 0]), 0.75)
        self.assertEqual(paired.wilcoxon([1, 2, 3, -4]), 0.875)

    def test_v3_explicit_opt_in_and_missing_measurements(self):
        rows = v3_pairs("A")
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            write_results(root, rows)
            out = root / "base.md"
            self.assertEqual(run_summarize(root, out, ["--require-gates"]).returncode, 2)
            result = run_summarize(root, out)
            self.assertEqual(result.returncode, 1, result.stderr)
            self.assertIn("--protocol v3", result.stderr)
            self.assertFalse(out.exists())
        for name in ("trace_tool_calls", "smoke_calls", "smoke_successes", "compile_errors", "capped"):
            with self.subTest(name=name):
                rows = v3_pairs("A")
                del rows[0][name]
                result = self.report(rows)
                self.assertEqual(result.returncode, 1, result.stderr)
                self.assertIn(name, result.stderr)
        result = self.report(v3_pairs("A"))
        self.assertIn("未核验全量门禁", result.stdout)
        self.assertNotIn("ROI: PASS", result.stdout)

    def test_paired_report_diagnostics_and_p_values(self):
        rows = v3_pairs("ABC", 2)
        rows[0].update(smoke_calls=5, smoke_successes=4, agent_error="steps")
        rows[1].update(agent_error="cap")
        rows[3].update(agent_error="timeout")
        result = self.report(rows, "--require-pairs", "6")
        self.assertEqual(result.returncode, 0, result.stderr)
        for line in (
            "| compile_errors | 0 | 12 |", "| capped_rate | 0.0 | 1.0 |",
            "| trace_tool_calls_median | 1.0 | 0.0 |", "| smoke_call_success_rate | 0.6 | n/a |",
            "| pass_at_1 | [1.0000, 1.0000] | McNemar | 0.03125 | PASS |",
            "| rework_rate | [-1.0000, -1.0000] | McNemar | 0.03125 | PASS |",
            "| tokens_median | [-1.0000, -1.0000] | Wilcoxon | 0.03125 | PASS |",
            "| seconds_median | [-1.2500, -1.2500] | Wilcoxon | 0.03125 |",
            "| violation_density | [0.0000, 0.0000] | Fisher | 1 | tie |",
            "| violations_per_task | [0.0000, 0.0000] | — | — | PASS |",
        ):
            self.assertIn(line, result.stdout)

    def test_paired_clusters_and_noninferiority_use_difference_not_separate_cis(self):
        rows = v3_pairs("AB", 2)
        rows[0]["violations"] = rows[-1]["violations"] = 2
        report = self.report(rows)
        self.assertEqual(report.returncode, 0, report.stderr)
        self.assertIn("| violations_per_task | [-1.0000, 1.0000] | — | — | FAIL |", report.stdout)
        self.assertIn("| violation_density | [-10.0000, 10.0000] | Fisher | 1 | tie |", report.stdout)
        for row in rows:
            if row["group"] == "harness-off":
                row["violations"] = 2 if row["task"] == "A" and row["round"] == 1 else 0
        aligned = self.report(rows)
        self.assertIn("| violations_per_task | [0.0000, 0.0000] | — | — | PASS |", aligned.stdout)
        self.assertEqual(aligned.stdout.partition("| 指标")[2],
                         self.report(reversed(rows)).stdout.partition("| 指标")[2])

    def test_tie_is_inclusive_or_sparse_but_never_uses_rounded_density(self):
        on, off = v3_pairs("A")
        on.update(violations=2, changed_lines=1000)
        off.update(violations=41, changed_lines=20000)
        for epsilon, verdict in (("0.05", "tie"), ("0.049999", "win")):
            result = self.report([on, off], "--tie-epsilon", epsilon)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn(f"| {verdict} |", result.stdout)
        on.update(violations=1, changed_lines=1)
        off.update(violations=1, changed_lines=3000)
        sparse = self.report([on, off], "--tie-epsilon", "0")
        self.assertIn("| tie |", sparse.stdout)
        self.assertIn("| violations_per_task | [0.0000, 0.0000] | — | — | PASS |", sparse.stdout)
        on.update(violations=3, changed_lines=0)
        invalid = self.report([on, off])
        self.assertIn("| violation_density | n/a | Fisher | n/a | n/a |", invalid.stdout)
        self.assertIn("| violations_per_task | [2.0000, 2.0000] | — | — | FAIL |", invalid.stdout)

    def test_historical_denominator_dispute_and_undefined_fisher(self):
        on, off = v3_pairs("A")
        on.update(violations=1, changed_lines=3081)
        off.update(violations=1, changed_lines=3113)
        result = self.report([on, off])
        self.assertIn("| violation_density | 0.3246 | 0.3212 |", result.stdout)
        self.assertIn("| violation_density | [0.0033, 0.0033] | Fisher | 1 | tie |", result.stdout)
        on.update(violations=3, changed_lines=1)
        off.update(violations=0, changed_lines=20)
        result = self.report([on, off])
        self.assertIn("| violation_density | [3000.0000, 3000.0000] | Fisher | n/a | loss |", result.stdout)

    def test_v3_rejects_invalid_measurements_and_bad_arguments(self):
        for key, value in (("protocol", "v2"), ("compile_errors", True), ("capped", 1),
                           ("trace_tool_calls", -1), ("smoke_successes", 3), ("smoke_calls", 0),
                           ("model", " "), ("seconds", float("inf")), ("agent_error", "HTTP 503"),
                           ("audit_error", "empty output")):
            with self.subTest(field=key):
                rows = v3_pairs("A")
                rows[0][key] = value
                result = self.report(rows)
                self.assertEqual(result.returncode, 1, result.stderr)
                self.assertIn(key, result.stderr)
                self.assertEqual(result.stdout, "")
        for value in ("nan", "-1", "inf"):
            self.assertEqual(self.report(v3_pairs("A"), "--tie-epsilon", value).returncode, 2)

    def test_v3_rejects_unpaired_duplicate_mixed_model_and_skipped_rounds(self):
        rows = v3_pairs("AB", 2)
        for bad, reason in (
            (rows[:-1], "missing pair"),
            (rows + [rows[0]], "duplicate"),
            (rows[:-2] + [dict(row, model="b") for row in rows[-2:]], "model"),
            (rows[:-1] + [dict(rows[-1], thinking=True)], "thinking"),
            (rows[:-1] + [dict(rows[-1], runner="other")], "runner"),
            (rows[:-1] + [dict(rows[-1], cap_tokens=10)], "cap_tokens"),
            (rows[:-2], "round"),
            (rows[2:4], "round"),
        ):
            with self.subTest(case=reason):
                result = self.report(bad)
                self.assertEqual(result.returncode, 1, result.stderr)
                self.assertIn(reason, result.stderr)
                self.assertEqual(result.stdout, "")

    def test_require_gates_rejects_partial_or_failed_protocol(self):
        ids = [f"T{i:02d}" for i in (1, 2, 3, 4, 5, 6, 8)]
        ids.extend(f"T{i:02d}{suffix}" for i in (7, 9, 10, 11, 12, 13, 14) for suffix in "ab")
        rows = v3_pairs(ids)
        for bad in (rows[:-2], v3_pairs([*ids[:-1], "unknown"])):
            result = self.report(bad, "--require-gates")
            self.assertEqual(result.returncode, 1, result.stderr)
            self.assertIn("tasks_v3.json", result.stderr)
        self.assertEqual(self.report(rows, "--require-gates", "--rounds", "2").returncode, 1)
        result = self.report(rows, "--require-gates", "--rounds", "1")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("ROI: PASS", result.stdout)
        for key in ("pass", "rework", "tokens", "violations", "changed_lines"):
            with self.subTest(gate=key):
                failed = v3_pairs(ids)
                for on, off in zip(failed[::2], failed[1::2]):
                    if key == "changed_lines":
                        on.update(violations=1, changed_lines=1)
                        off.update(violations=2, changed_lines=200)
                    else:
                        on[key] = 1 if key == "violations" else off[key]
                result = self.report(failed, "--require-gates")
                self.assertEqual(result.returncode, 1, result.stderr)
                self.assertIn("ROI: FAIL", result.stdout)


if __name__ == "__main__":
    unittest.main(verbosity=2)
