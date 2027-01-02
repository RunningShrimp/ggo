"""Eval v3 harness protocol. These tests never contact a model."""
import shutil
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import runner


class RunnerTest(unittest.TestCase):
    def test_prepare_and_restore_scoped_fixtures(self):
        with tempfile.TemporaryDirectory() as tmp, patch.object(runner, "ROOT", Path(tmp)):
            root = Path(tmp)
            (root / "contrib/transport/connect").mkdir(parents=True)
            (root / ".env.local").touch()
            fx = root / "evals/fixtures/T11a/testdata"
            fx.mkdir(parents=True)
            (fx / "eval_T11a_test.go").write_text("package connectx\n")
            task = dict(id="T11a", fixture="evals/fixtures/T11a", check_dir="contrib/transport/connect")
            w, ref, base = runner.prepare(task["id"], task["fixture"], task["check_dir"])
            self.addCleanup(shutil.rmtree, base)
            target = w / "contrib/transport/connect/eval_T11a_test.go"
            self.assertTrue(target.is_file())
            self.assertFalse((w / ".env.local").exists())
            self.assertFalse((w / "evals").exists())
            self.assertFalse((w / "examples/order/eval_T11a_test.go").exists())
            target.write_text("mutated")
            runner.restore_check_tests(task, w)
            self.assertEqual(runner.changed_lines(ref, w), 0)
            self.assertEqual(target.read_text(), "package connectx\n")
            outside = base / "outside"
            outside.write_text("safe")
            target.unlink()
            target.symlink_to(outside)
            with self.assertRaises(ValueError):
                runner.restore_check_tests(task, w)
            self.assertEqual(outside.read_text(), "safe")
            with self.assertRaises(ValueError):
                runner.restore_check_tests(dict(task, check_dir="../outside"), w)

    def test_task_module_and_system_cache(self):
        for directory, mod in [("contrib/transport/connect", "contrib/transport/connect"),
                                ("examples/cmd/devshop", "examples")]:
            task = dict(check_dir=directory)
            self.assertEqual(runner.audit_root(task), mod)
            self.assertIn("--root " + mod, runner.build_system("harness-on", task))
            self.assertNotIn("ggo check", runner.build_system("harness-off", task))

    def test_measure_tool_use_not_chat_text(self):
        def tool(name):
            return dict(type="tool_use", name=name, id=name, input={})
        responses = [
            (dict(content=[tool("ggo_smoke_call")], usage=dict(input_tokens=8)), None),
            (dict(content=[tool("ggo_smoke_call")]), None),
            (dict(stop_reason="end_turn", content=[dict(type="text", text="ggo_smoke_call")]), None),
        ]
        with patch.object(runner, "api_call", side_effect=responses), patch("probe.Session.call") as call:
            call.side_effect = [dict(status=201, trace_id="0" * 32), dict(status=500, trace_id="1" * 32)]
            row = runner.run_agent("sys", Path("."), "p", 10, 10, 80, task=dict(id="T11a"), group="harness-on")
            self.assertEqual((row["smoke_calls"], row["smoke_successes"], row["trace_tool_calls"]), (2, 1, 0))
            self.assertEqual(call.call_count, 2)
        self.assertEqual(len(runner.tools_for(dict(id="T11a"), "harness-on")), 4)
        self.assertEqual(len(runner.tools_for(dict(id="T11a"), "harness-off")), 3)
        self.assertEqual(len(runner.tools_for(None, "harness-on")), 3)

    def test_network_permission_only_for_registered_commands(self):
        task = dict(id="T13a", checks=["cd examples && go test -race ./order"], verify=[])
        cmd = task["checks"][0]
        self.assertTrue(runner.allows_loopback(task, cmd))
        self.assertFalse(runner.allows_loopback(task, cmd + " && echo no"))
        self.assertIn(cmd, runner.build_system("harness-off", task))
        self.assertNotIn(cmd, runner.build_system("harness-off", None))
        self.assertIn(cmd, runner.build_system("harness-on", task))

    def test_invalid_protocol_counts_cannot_be_skipped(self):
        from types import SimpleNamespace
        task = dict(id="T11a")
        with tempfile.TemporaryDirectory() as dest:
            path = Path(dest) / "T11a-harness-on-r1.json"
            path.write_text('{"pass": true, "model":"old"}')
            with self.assertRaises(ValueError):
                runner.run_sample(task, "harness-on", 1, dest, SimpleNamespace(protocol="v3"))

    def test_protocol_guard(self):
        self.assertEqual(runner.protocol_paths("v3", None, None), ("evals/tasks_v3.json", "evals/results-v3"))
        self.assertEqual(runner.protocol_paths("v2", None, None), ("evals/tasks_v2.json", "evals/results-v2"))
        with self.assertRaises(ValueError):
            runner.protocol_paths("v3", None, "evals/results-v2")
        with self.assertRaises(ValueError):
            runner.protocol_paths("v2", "evals/tasks_v3.json", None)

    def test_fatal_quota_error_aborts_without_retry(self):
        import io
        import urllib.error
        from types import SimpleNamespace

        self.addCleanup(lambda: runner.ABORT_EVENT.clear())
        self.addCleanup(lambda: runner.reset_key_state())
        self.assertTrue(runner.is_fatal_quota_error(429, '{"error":{"code":"1310","message":"您已达到每周/每月使用上限"}}'))
        self.assertTrue(runner.is_fatal_quota_error(429, "已达到 Token Plan 用量上限(2056)"))
        self.assertTrue(runner.is_fatal_quota_error(401, "unauthorized"))
        self.assertFalse(runner.is_fatal_quota_error(429, '{"error":{"code":"1302","message":"rate limit"}}'))

        def make_429():
            return urllib.error.HTTPError(
                "https://example.invalid", 429, "Too Many Requests", {},
                io.BytesIO('{"error":{"code":"1310","message":"quota"}}'.encode()),
            )

        orig_api = runner.API.copy()
        self.addCleanup(lambda: runner.API.update(orig_api))

        for provider, fn in (("anthropic", runner.api_call), ("openai", runner.api_call_openai)):
            runner.ABORT_EVENT.clear()
            runner.reset_key_state()
            runner.API.update(provider=provider, base="https://example.invalid", key="k", keys=["k"], model="m", thinking=False)
            with patch("urllib.request.urlopen", side_effect=lambda *a, **kw: (_ for _ in ()).throw(make_429())), patch("time.sleep") as mock_sleep:
                out, err = fn("sys", [{"role": "user", "content": "hi"}])
            self.assertIsNone(out)
            self.assertIn("1310", err or "")
            self.assertEqual(mock_sleep.call_count, 0)
            self.assertTrue(runner.ABORT_EVENT.is_set())

        with tempfile.TemporaryDirectory() as dest:
            res = runner.run_sample(dict(id="T01"), "harness-on", 1, dest, SimpleNamespace(protocol="v3"))
            self.assertIsNone(res)
            self.assertEqual(list(Path(dest).glob("*.json")), [])

    def test_mid_run_abort_discards_sample_even_with_tokens(self):
        from types import SimpleNamespace

        self.addCleanup(lambda: runner.ABORT_EVENT.clear())
        with tempfile.TemporaryDirectory() as tmp:
            base = Path(tmp)
            work = base / "work"
            ref = base / "ref"
            out_dir = base / "out"
            work.mkdir()
            ref.mkdir()
            out_dir.mkdir()
            fake_agent = dict(
                turns=3, gate_turns=1, tokens=1234, gate_results=[],
                finished=False, error="HTTP 429: quota", seconds=1.2,
                transcript=["assistant: partial"],
                smoke_calls=0, smoke_successes=0, trace_tool_calls=0,
            )
            runner.ABORT_EVENT.set()
            opts = SimpleNamespace(protocol="v3", steps=10, minutes=1, tokens=10000, keep=True, warmed=work)
            with patch.object(runner, "prepare", return_value=(work, ref, base)), \
                    patch("isolation.seed_cache"), \
                    patch.object(runner, "build_system", return_value="sys"), \
                    patch.object(runner, "run_agent", return_value=fake_agent), \
                    patch.object(runner, "run_verify") as m_verify, \
                    patch.object(runner, "count_violations") as m_viols, \
                    patch.object(runner, "changed_lines") as m_lines:
                # Re-enter run_sample bypassing the top-level early exit by setting ABORT_EVENT inside run_agent.
                runner.ABORT_EVENT.clear()

                def abort_during_agent(*args, **kwargs):
                    runner.ABORT_EVENT.set()
                    return fake_agent

                with patch.object(runner, "run_agent", side_effect=abort_during_agent):
                    res = runner.run_sample(dict(id="T01", prompt="p"), "harness-on", 1, str(out_dir), opts)
            self.assertIsNotNone(res)
            self.assertEqual(res["agent_error"], "HTTP 429: quota")
            self.assertEqual(m_verify.call_count, 0)
            self.assertEqual(m_viols.call_count, 0)
            self.assertEqual(m_lines.call_count, 0)
            self.assertEqual(list(out_dir.glob("*.json")), [])
            self.assertEqual(list(out_dir.glob("*.transcript.txt")), [])

    def test_max_tokens_retry_guarded_and_capped(self):
        import io
        import json
        import urllib.error

        self.addCleanup(lambda: runner.ABORT_EVENT.clear())
        self.addCleanup(lambda: runner.reset_key_state())
        orig_api = runner.API.copy()
        self.addCleanup(lambda: runner.API.update(orig_api))
        runner.ABORT_EVENT.clear()
        runner.reset_key_state()
        runner.API.update(provider="openai", base="https://example.invalid", key="k", keys=["k"], model="m", thinking=False)

        seen_max_tokens = []

        def always_bad_max_tokens(req, timeout=600):
            payload = json.loads(req.data.decode())
            seen_max_tokens.append(payload.get("max_tokens"))
            raise urllib.error.HTTPError(
                "https://example.invalid", 400, "Bad Request", {},
                io.BytesIO('{"error":{"message":"invalid max_tokens"}}'.encode()),
            )

        with patch("urllib.request.urlopen", side_effect=always_bad_max_tokens):
            out, err = runner.api_call_openai("sys", [{"role": "user", "content": "hi"}], retries=())
        self.assertIsNone(out)
        self.assertIn("max_tokens", err or "")
        self.assertEqual(seen_max_tokens, [16000, 8192])

    def test_run_bash_forces_loopback_false(self):
        task = dict(id="T13a", checks=["cd examples && go test -race ./order"], verify=[])
        cmd = task["checks"][0]
        from types import SimpleNamespace
        with patch.object(runner, "execute", return_value=SimpleNamespace(returncode=0, stdout="ok", stderr="")) as m_exec:
            out = runner.run_bash(cmd, Path("."), task=task)
        self.assertTrue(out.startswith("exit=0"))
        self.assertIs(m_exec.call_args.kwargs.get("loopback"), False)

    def test_load_env_strips_quotes_and_thinking_fallback_local(self):
        import io
        import json
        import urllib.error

        with tempfile.TemporaryDirectory() as tmp:
            env_path = Path(tmp) / ".env"
            env_path.write_text('A="hello"\nB=\'world\'\nC=plain\nD="x\n')
            loaded = runner.load_env(env_path)
        self.assertEqual(loaded, {"A": "hello", "B": "world", "C": "plain", "D": '"x'})

        self.addCleanup(lambda: runner.ABORT_EVENT.clear())
        self.addCleanup(lambda: runner.reset_key_state())
        orig_api = runner.API.copy()
        self.addCleanup(lambda: runner.API.update(orig_api))
        runner.ABORT_EVENT.clear()
        runner.reset_key_state()
        runner.API.update(provider="anthropic", base="https://example.invalid", key="k", keys=["k"], model="m", thinking=True)

        class DummyResp:
            def read(self):
                return json.dumps({"content": [{"type": "text", "text": "ok"}], "stop_reason": "end_turn", "usage": {"input_tokens": 1, "output_tokens": 1}}).encode()

            def __enter__(self):
                return self

            def __exit__(self, *args):
                return False

        calls = [0]

        def reject_thinking(req, timeout=600):
            calls[0] += 1
            if calls[0] == 1:
                raise urllib.error.HTTPError(
                    "https://example.invalid", 400, "Bad Request", {},
                    io.BytesIO('{"error":{"message":"thinking unsupported"}}'.encode()),
                )
            return DummyResp()

        with patch("urllib.request.urlopen", side_effect=reject_thinking):
            out, err = runner.api_call("sys", [{"role": "user", "content": "hi"}], retries=())
        self.assertIsNotNone(out)
        self.assertIsNone(err)
        self.assertTrue(runner.API["thinking"])

    def test_key_rotation_on_fatal_quota_error(self):
        import io
        import json
        import urllib.error

        self.addCleanup(lambda: runner.ABORT_EVENT.clear())
        self.addCleanup(lambda: runner.reset_key_state())
        orig_api = runner.API.copy()
        self.addCleanup(lambda: runner.API.update(orig_api))

        keys = runner.collect_keys(
            {"LLM_API_KEY": "k0", "LLM_API_KEY1": "k1", "LLM_API_KEY2": "", "LLM_API_KEY3": "k0"},
            "LLM_API_KEY",
        )
        self.assertEqual(keys, ["k0", "k1"])

        runner.reset_key_state()
        runner.API.update(provider="anthropic", base="https://example.invalid", key="k0", keys=keys, model="m", thinking=False)
        self.assertEqual(runner.next_api_key(), (0, "k0"))
        self.assertEqual(runner.next_api_key(), (1, "k1"))
        self.assertEqual(runner.next_api_key(), (0, "k0"))

        class DummyResp:
            def __init__(self, payload):
                self._b = json.dumps(payload).encode()

            def read(self):
                return self._b

            def __enter__(self):
                return self

            def __exit__(self, *args):
                return False

        def fake_open(req, timeout=600):
            if req.get_header("X-api-key") == "k0":
                raise urllib.error.HTTPError(
                    "https://example.invalid", 429, "Too Many Requests", {},
                    io.BytesIO('{"error":{"message":"limit (2056)"}}'.encode()),
                )
            return DummyResp({"content": [{"type": "text", "text": "ok"}], "stop_reason": "end_turn", "usage": {"input_tokens": 1, "output_tokens": 1}})

        runner.ABORT_EVENT.clear()
        runner.reset_key_state()
        with patch("urllib.request.urlopen", side_effect=fake_open), patch("time.sleep") as mock_sleep:
            out, err = runner.api_call("sys", [{"role": "user", "content": "hi"}])
        self.assertIsNotNone(out)
        self.assertIsNone(err)
        self.assertEqual(mock_sleep.call_count, 0)
        self.assertFalse(runner.ABORT_EVENT.is_set())
        self.assertEqual(runner.next_api_key(), (1, "k1"))

        def all_429(req, timeout=600):
            raise urllib.error.HTTPError(
                "https://example.invalid", 429, "Too Many Requests", {},
                io.BytesIO('{"error":{"message":"limit (2056)"}}'.encode()),
            )

        runner.ABORT_EVENT.clear()
        runner.reset_key_state()
        with patch("urllib.request.urlopen", side_effect=all_429), patch("time.sleep") as mock_sleep:
            out, err = runner.api_call("sys", [{"role": "user", "content": "hi"}])
        self.assertIsNone(out)
        self.assertIn("2056", err or "")
        self.assertEqual(mock_sleep.call_count, 0)
        self.assertTrue(runner.ABORT_EVENT.is_set())

    def test_run_agent_emits_explicit_limit_errors(self):
        tool_resp = (
            dict(content=[dict(type="tool_use", name="read_file", id="t1", input={"path": "missing"})],
                 usage=dict(input_tokens=5, output_tokens=5)),
            None,
        )
        with patch.object(runner, "api_call", return_value=tool_resp):
            capped = runner.run_agent("sys", Path("."), "p", 5, 60, 10)
            self.assertEqual(capped["error"], "cap")
            step_limited = runner.run_agent("sys", Path("."), "p", 1, 60, 1000)
            self.assertEqual(step_limited["error"], "steps")
            timed_out = runner.run_agent("sys", Path("."), "p", 5, 0, 1000)
            self.assertEqual(timed_out["error"], "timeout")

    def test_main_layers_os_environ_over_dotenv(self):
        import os
        orig_api = runner.API.copy()
        self.addCleanup(lambda: runner.API.update(orig_api))
        dotenv = {"LLM_BASE": "https://dotenv.invalid", "LLM_API_KEY": "dotenv-key", "LLM_MODEL": "dotenv-model"}
        overrides = {"LLM_BASE": "https://env.invalid", "LLM_API_KEY": "env-key"}
        with tempfile.TemporaryDirectory() as tmp, \
                patch.object(runner, "load_env", return_value=dotenv), \
                patch.dict(os.environ, overrides, clear=False), \
                patch.object(runner, "batch", return_value=0) as m_batch, \
                patch("sys.argv", ["runner.py", "--out", tmp, "--only", "T01", "--rounds", "1"]):
            rc = runner.main()
        self.assertEqual(rc, 0)
        self.assertEqual(m_batch.call_count, 1)
        self.assertEqual(runner.API["base"], "https://env.invalid")
        self.assertEqual(runner.API["key"], "env-key")
        self.assertEqual(runner.API["model"], "dotenv-model")

    def test_count_violations_restores_tampered_audit_toolchain(self):
        from types import SimpleNamespace

        with tempfile.TemporaryDirectory() as tmp:
            base = Path(tmp)
            trusted = base / "trusted"
            work = base / "work"
            outside = base / "outside"
            outside.mkdir()
            (outside / "keep.txt").write_text("safe")
            for rel, body in (
                ("analyzer/rules.go", "package analyzer // trusted\n"),
                ("cmd/ggo/main.go", "package main // trusted\n"),
                ("ggo.json", '{"rules":{"GGO004":"error"}}\n'),
            ):
                p = trusted / rel
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_text(body)
            # Tamper with working copy: corrupt trusted files, symlink analyzer out, plant rogue baseline.
            (work / "cmd/ggo").mkdir(parents=True)
            (work / "cmd/ggo/main.go").write_text("tampered")
            (work / "ggo.json").write_text('{"rules":{"GGO004":"off"}}')
            (work / ".ggo-baseline.json").write_text('[{"rule":"GGO004"}]')
            (work / "analyzer").symlink_to(outside)

            with patch.object(runner, "ROOT", trusted), \
                    patch.object(runner, "execute", return_value=SimpleNamespace(returncode=0, stdout='{"violations":[]}', stderr="")):
                ggo_count, compile_count, err = runner.count_violations(work, task=dict(check_dir="examples/order"))

            self.assertEqual((ggo_count, compile_count, err), (0, 0, None))
            self.assertFalse((work / "analyzer").is_symlink())
            self.assertEqual((work / "analyzer/rules.go").read_text(), "package analyzer // trusted\n")
            self.assertEqual((work / "cmd/ggo/main.go").read_text(), "package main // trusted\n")
            self.assertEqual((work / "ggo.json").read_text(), '{"rules":{"GGO004":"error"}}\n')
            self.assertFalse((work / ".ggo-baseline.json").exists())
            self.assertEqual((outside / "keep.txt").read_text(), "safe")


if __name__ == "__main__":
    unittest.main()
