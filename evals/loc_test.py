"""Check individual and combined SLOC ceilings using actual tracked files."""
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest


class LOCBudget(unittest.TestCase):
    def _setup_repo(self, root: Path):
        repo = Path(__file__).resolve().parents[1]
        env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}

        def run(*args):
            return subprocess.run(args, cwd=root, env=env, capture_output=True, text=True)

        for rel in ("scripts/check_loc.py", "docs/sdd/constitution.md"):
            (root / rel).parent.mkdir(parents=True)
            shutil.copyfile(repo / rel, root / rel)
        run("git", "init", "-q").check_returncode()
        return run

    def test_amendment_a5_ceilings(self):
        limits = {"core": 3800, "kit": 4500, "analyzer": 1950, "cmd/ggo": 4000, "testkit": 1150}
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            run = self._setup_repo(root)
            for mod, count in limits.items():
                (root / mod).mkdir(parents=True)
                (root / mod / "impl.go").write_text("var _ = 1\n" * count)
            (root / "kit/extra_test.go").write_text("var _ = 2\n")
            run("git", "add", ".").check_returncode()
            ok = run(sys.executable, "scripts/check_loc.py")
            self.assertEqual(ok.returncode, 0, ok.stdout + ok.stderr)
            self.assertIn("total: 15400/15400", ok.stdout)
            for mod, count in limits.items():
                self.assertIn(f"{mod}: {count}/{count}", ok.stdout)
                with self.subTest(mod=mod):
                    other = "core" if mod == "kit" else "kit"
                    (root / other / "impl.go").write_text("var _ = 1\n")
                    (root / mod / "impl.go").write_text("var _ = 1\n" * (count + 1))
                    bad = run(sys.executable, "scripts/check_loc.py")
                    self.assertEqual(bad.returncode, 1, bad.stdout + bad.stderr)
                    self.assertIn(f"{mod}: {count+1}/{count}", bad.stdout)
                    for name in (other, mod):
                        (root / name / "impl.go").write_text("var _ = 1\n" * limits[name])

    def test_sloc_skips_blanks_and_comments_and_respects_literals(self):
        modules = ("core", "kit", "analyzer", "cmd/ggo", "testkit")
        sample = "\n".join([
            "",
            "   \t  ",
            "// standalone line comment",
            "    // indented comment with /* and \" and `",
            "/* single-line block comment */",
            "/* block a */ /* block b */ // trailing",
            "/*",
            "multi-line block comment",
            "*/",
            "/*/",
            "still inside block comment",
            "*/",
            "package sample // trailing comment",  # 1
            "/* lead */ var a = 1",  # 2
            'var s1 = "// not a comment"',  # 3
            'var s2 = "/* not a comment */"',  # 4
            'var s3 = "escaped \\" // still string"',  # 5
            'var s4 = "escaped \\\\" // real comment',  # 6
            "var r1 = '\"' // rune quote then comment",  # 7
            "var r2 = '\\'' // escaped rune then comment",  # 8
            "var r3 = '\\\\' // escaped backslash rune",  # 9
            "var raw1 = `/* raw */`",  # 10
            "var raw2 = `// raw` // real comment",  # 11
            "var raw3 = `",  # 12
            "// literal inside raw string",  # 13
            "",
            "   ",
            "/* literal block inside raw string */",  # 14
            "`",  # 15
            "// comment after raw string",
            "var tail = 1",  # 16 (no trailing newline)
        ])
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            run = self._setup_repo(root)
            for mod in modules:
                (root / mod).mkdir(parents=True)
                (root / mod / "impl.go").write_text("var _ = 1\n")
            (root / "core/impl.go").write_text(sample, encoding="utf-8")
            run("git", "add", ".").check_returncode()
            res = run(sys.executable, "scripts/check_loc.py")
            self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
            self.assertIn("core: 16/3800", res.stdout)
            self.assertIn("total: 20/15400", res.stdout)
