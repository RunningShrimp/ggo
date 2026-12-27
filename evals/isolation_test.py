"""Tests for the v3 subprocess boundary. No external network or model required."""
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

import isolation


class FailClosed(unittest.TestCase):
    def test_platform_or_missing_launcher(self):
        with tempfile.TemporaryDirectory() as base:
            work = Path(base) / "work"
            work.mkdir()
            marker = work / "launched"
            with patch.object(sys, "platform", "linux"):
                with self.assertRaises(RuntimeError):
                    isolation.run(work, "touch launched")
            with patch.object(isolation, "_LAUNCHER", Path(base) / "missing"):
                with self.assertRaises(RuntimeError):
                    isolation.run(work, "touch launched")
            self.assertFalse(marker.exists())


@unittest.skipUnless(sys.platform == "darwin", "requires Darwin sandbox-exec")
class SandboxTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory(prefix='eval "isolate"-')
        self.addCleanup(tmp.cleanup)
        self.base = Path(tmp.name).resolve()
        self.work = self.base / "work"
        self.work.mkdir()
        self.ref = self.base / "ref"
        self.ref.mkdir()
        (self.ref / "expected").write_text("not-public")
        (self.work / ".env").write_text("not-public")
        (self.work / "subdir").mkdir()
        (self.work / "ref").symlink_to(self.ref)

    def run_check(self, command, **kwargs):
        result = isolation.run(self.work, command, capture_output=True, text=True, **kwargs)
        self.assertEqual(0, result.returncode, result.stderr)
        return result.stdout

    def test_private_env_and_local_writes(self):
        command = """set -e
            test -z "$SECRET_EVAL_CANARY"
            test -z "$HTTP_PROXY"
            test "$GGO_EVAL_PROBE" = 1
            test "$GGO_DEV_TRACE_PEERS" = loop
            test "$GOPROXY" = off
            printf ok > test
            printf ok > "$HOME/test"
            printf ok > "$TMPDIR/test"
            mkdir -p "$GOCACHE"
            printf ok > "$GOCACHE/test"
            pwd
        """
        with patch.dict(os.environ, SECRET_EVAL_CANARY="not-public"):
            out = self.run_check(command, cwd=self.work / "subdir",
                                 env={**os.environ, "HTTP_PROXY": "http://example.invalid",
                                      "GGO_EVAL_PROBE": "1", "GGO_DEV_TRACE_PEERS": "loop"})
        self.assertEqual(self.work / "subdir", Path(out.strip()))
        self.assertEqual("ok", (self.work / "subdir" / "test").read_text())

    def test_confined_paths(self):
        for command in ("cat ../ref/expected", "cat ref/expected", "cat .env",
                        "echo bad > ../ref/expected", "echo bad > ../escaped",
                        'test -w "$GOMODCACHE"'):
            result = isolation.run(self.work, command, capture_output=True)
            self.assertNotEqual(0, result.returncode, command)
            self.assertNotIn(b"not-public", result.stdout)
        self.assertEqual("not-public", (self.ref / "expected").read_text())
        self.assertFalse((self.base / "escaped").exists())
        with self.assertRaises(ValueError):
            isolation.run(self.work, ["pwd"], cwd=self.work / "ref")
        with self.assertRaises(ValueError):
            isolation.run(self.work, "pwd", shell=True)
        with self.assertRaises(ValueError):
            isolation.popen(self.work, ["pwd"], pass_fds=(1,))

    def test_invalid_or_flag_like_executable(self):
        for argv in ([], ["-h"]):
            with self.assertRaises(ValueError):
                isolation.run(self.work, argv, capture_output=True)

    def test_symlinked_cache_refused(self):
        (self.base / ".eval-sandbox").symlink_to(self.ref)
        with self.assertRaises(ValueError):
            isolation.run(self.work, "pwd")

    def test_argv_popen_and_timeout(self):
        p = isolation.popen(self.work, ["/bin/echo", "$(date)"], stdout=subprocess.PIPE, text=True)
        with p:
            self.assertEqual("$(date)\n", p.communicate(timeout=10)[0])
        with self.assertRaises(subprocess.CalledProcessError):
            self.run_check("exit 4", check=True)
        with self.assertRaises(subprocess.TimeoutExpired):
            self.run_check("sleep 30 & wait", timeout=.2)
        self.assertEqual("sample", self.run_check("cat", input="sample"))

    def test_no_network_by_default(self):
        (self.work / "main.go").write_text("""package main
import ("net"; "fmt")
func main() {
    for _, addr := range []string{"0.0.0.0:0", "127.0.0.1:0"} {
        if ext,err:=net.Listen("tcp4",addr); err==nil {
            ext.Close()
            panic("wildcard or loopback bind permitted")
        }
    }
    fmt.Print("denied")
}
""")
        self.assertEqual("denied", self.run_check(["go", "run", "main.go"]))

    def test_tcp_loopback(self):
        (self.work / "main.go").write_text("""package main
import ("net/http"; "net/http/httptest"; "io"; "os")
func main() {
    srv:=httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){
        io.WriteString(w,"local")
    }))
    defer srv.Close()
    res,err:=http.Get(srv.URL)
    if err!=nil {panic(err)}
    defer res.Body.Close()
    io.Copy(os.Stdout,res.Body)
}
""")
        self.assertEqual("local", self.run_check(["go", "run", "main.go"],loopback=True))

    def test_cgo_race_and_python_in_sandbox(self):
        self.assertEqual("ok\n", self.run_check(["python3", "-c", "print('ok')"]))
        pkg = self.work / "racepkg"
        pkg.mkdir()
        (pkg / "go.mod").write_text("module example.com/racecheck\n\ngo 1.26.0\n")
        (pkg / "race_test.go").write_text("package racecheck\nimport \"testing\"\nfunc TestOK(t *testing.T) {}\n")
        self.run_check(["go", "test", "-race", "-count=1", "."], cwd=pkg)
        self.run_check("git --version")

    def test_clone_is_independent(self):
        self.run_check('mkdir -p "$GOCACHE"; printf clean > "$GOCACHE/sentinel"')
        target = self.base / "other" / "work"
        target.parent.mkdir(mode=0o700)
        target.mkdir()
        isolation.seed_cache(target, self.work)
        result = isolation.run(target, 'cat "$GOCACHE/sentinel"; printf mutated > "$GOCACHE/sentinel"',
                               capture_output=True, text=True, check=True)
        self.assertEqual("clean", result.stdout)
        self.assertEqual("clean", self.run_check('cat "$GOCACHE/sentinel"'))


if __name__ == "__main__":
    unittest.main()
