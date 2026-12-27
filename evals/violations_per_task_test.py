"""Offline regressions for REQ-V2-S0-014. Run from the repository root."""
import tempfile
import unittest
from pathlib import Path

from summarize import summarize_group
from summarize_test import run_summarize, sample, write_results


class ViolationsPerTaskTest(unittest.TestCase):
    def test_counts_all_violations_and_rounds_including_zero_change(self):
        rows = [
            sample("A", "harness-on", 1, violations=4, changed_lines=0),
            sample("A", "harness-on", 2, violations=1, changed_lines=20),
            sample("B", "harness-on", 1, violations=0, changed_lines=80),
        ]
        summary = summarize_group(rows)
        self.assertEqual(summary["violation_density"], 50.0)
        self.assertEqual(summary["violations_per_task"], 1.6667)
        self.assertEqual(summary["violations_per_task_ci95"], (0.0, 2.5))
        self.assertEqual(summarize_group(list(reversed(rows))), summary)

    def test_no_changes_does_not_hide_violations(self):
        for n in (0, 3):
            with self.subTest(violations=n):
                row = sample("A", "harness-on", 1, violations=n, changed_lines=0)
                result = summarize_group([row])
                self.assertEqual(result["violation_density"], "n/a")
                self.assertEqual(result["violations_per_task"], n)
                self.assertEqual(result["violations_per_task_ci95"], (n, n))

    def test_six_metrics_preserved_and_parallel_report_reproducible(self):
        rows = [
            sample("T%02d" % task, group, rnd,
                   changed_lines=50 if group == "harness-on" else 100,
                   violations=int(task == 0 and rnd == 1))
            for task in range(13) for rnd in range(1, 6)
            for group in ("harness-on", "harness-off")
        ]
        with tempfile.TemporaryDirectory() as tmp:
            directory = Path(tmp)
            out = directory / "summary.md"
            write_results(directory, rows)
            first = run_summarize(directory, out, ["--require-pairs", "65"])
            self.assertEqual(first.returncode, 0, first.stderr)
            self.assertIn("| violation_density | 0.3077 | 0.1538 |", first.stdout)
            self.assertIn("| violations_per_task | 0.0154 | 0.0154 |", first.stdout)
            self.assertIn("| violations_per_task_ci95 | [0.0000, 0.0462] | [0.0000, 0.0462] |", first.stdout)
            write_results(directory, reversed(rows))
            second = run_summarize(directory, out, ["--require-pairs", "65"])
            self.assertEqual(second.returncode, 0, second.stderr)
            self.assertEqual(first.stdout, second.stdout)


if __name__ == "__main__":
    unittest.main(verbosity=2)
