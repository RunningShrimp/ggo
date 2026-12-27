"""Check individual and combined ceilings using actual tracked files."""
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest


class LOCBudget(unittest.TestCase):
    def test_amendment_a3(self):
        repo = Path(__file__).resolve().parents[1]
        limits = {"core": 3500, "kit": 4100, "analyzer": 1600, "cmd/ggo": 3700, "testkit": 950}
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}

            def run(*args):
                return subprocess.run(args, cwd=root, env=env, capture_output=True, text=True)

            for rel in ("scripts/check_loc.py", "docs/sdd/constitution.md"):
                (root / rel).parent.mkdir(parents=True)
                shutil.copyfile(repo / rel, root / rel)
            run("git", "init", "-q").check_returncode()
            for mod, count in limits.items():
                (root / mod).mkdir(parents=True)
                (root / mod / "impl.go").write_text("// line\n" * count)
            (root / "kit/extra_test.go").write_text("// ignored\n")
            run("git", "add", ".").check_returncode()
            ok = run(sys.executable, "scripts/check_loc.py")
            self.assertEqual(ok.returncode, 0, ok.stdout + ok.stderr)
            self.assertIn("total: 13850/13850", ok.stdout)
            for mod, count in limits.items():
                self.assertIn(f"{mod}: {count}/{count}", ok.stdout)
                with self.subTest(mod=mod):
                    other = "core" if mod == "kit" else "kit"
                    (root / other / "impl.go").write_text("\n")
                    (root / mod / "impl.go").write_text("\n" * (count + 1))
                    bad = run(sys.executable, "scripts/check_loc.py")
                    self.assertEqual(bad.returncode, 1, bad.stdout + bad.stderr)
                    self.assertIn(f"{mod}: {count+1}/{count}", bad.stdout)
                    for name in (other, mod):
                        (root / name / "impl.go").write_text("\n" * limits[name])
