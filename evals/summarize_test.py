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


if __name__ == "__main__":
    unittest.main(verbosity=2)