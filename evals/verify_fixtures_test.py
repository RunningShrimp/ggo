"""Check the v3 task matrix and the calibration sandbox without running a model."""
import json
import shutil
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import verify_fixtures as verifier


class FixtureTest(unittest.TestCase):
    def test_original_tasks_and_new_budgets(self):
        root = verifier.ROOT / "evals"
        old = json.loads((root / "tasks_v2.json").read_text())["tasks"]
        tasks = json.loads((root / "tasks_v3.json").read_text())["tasks"]
        self.assertEqual(len(old), 13)
        normalized = [
            {**t, "verify": [c.replace("go test -race -count=1 ", "go test -race ") for c in t["verify"]]}
            for t in tasks[:13]
        ]
        self.assertEqual(normalized, old)
        for task in tasks[:13]:
            for cmd in task["verify"]:
                if "go test" in cmd:
                    self.assertIn("-count=", cmd, task["id"])
        self.assertEqual(len(tasks), 19)
        self.assertEqual([t["id"] for t in tasks[13:]], [f"T{n}{suffix}" for n in range(11, 14) for suffix in "ab"])
        categories = ("multi-service-debug", "distributed-bug-replay", "closed-loop-runtime")
        for i, task in enumerate(tasks[13:]):
            self.assertEqual(task["category"], categories[i // 2])
            self.assertEqual(task["cap_tokens"], 250000)
            self.assertEqual(task["tier"], "M")
            self.assertTrue(task["raw_fail_marker"].strip())
            self.assertTrue(task["verify"] and task["checks"])

    def test_inject_scoped_checks_without_copying_secrets_or_answers(self):
        with tempfile.TemporaryDirectory() as path:
            root = Path(path)
            fx = root / "evals/fixtures/T11a"
            (fx / "testdata").mkdir(parents=True)
            (root / "sub").mkdir()
            private = ["sub/.env.local", ".env", ".screenshots", ".worktrees", ".ptc-repl-01.js",
                       "sub/app.log", "sub/test.pid", "ruoyi.db-wal", "evals", "ggo", "core.test"]
            for name in private:
                if name != "evals":
                    (root / name).touch()
            (fx / "testdata/eval_test.go").write_text("package demo\n")
            (fx / "reference.patch").touch()
            with patch.object(verifier, "ROOT", root):
                work = verifier.prepare("T11a", fx, False, "sub")
                self.addCleanup(shutil.rmtree, work)
                self.assertTrue((work / "sub/eval_test.go").is_file())
                for name in private:
                    self.assertFalse((work / name).exists(), name)
                for bad in ("../outside", str(root)):
                    with self.assertRaises(ValueError):
                        verifier.prepare("T11a", fx, False, bad)


if __name__ == "__main__":
    unittest.main()
