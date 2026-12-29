"""Run the current sample's HTTP fixture via stdio MCP ggo_smoke_call."""
import json
import os
import re
import select
import signal
import subprocess
import sys
import time
from contextlib import contextmanager
from pathlib import Path
from urllib.parse import urlsplit

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
from dev_smoke import connect

TOOLS = [
    dict(
        name="ggo_smoke_call",
        description=(
            "Build and call this task's HTTP fixture once via ggo_smoke_call. "
            "No URL needed. Returns trace_id, status, latency_ms, content_type, and body_preview."
        ),
        input_schema=dict(type="object", properties={}, additionalProperties=False),
    )
]


@contextmanager
def process(work, cmd, stderr=subprocess.STDOUT, **kwargs):
    import isolation
    with isolation.popen(work, cmd, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                         stderr=stderr, text=True, loopback=True, **kwargs) as p:
        try:
            yield p
        finally:
            try:
                p.stdin.close()
                p.wait(timeout=3)
            except (OSError, subprocess.TimeoutExpired):
                pass
            try:
                os.killpg(p.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass


def request(proc):
    end = time.monotonic() + 12
    while select.select([proc.stdout], [], [], max(0, end - time.monotonic()))[0]:
        line = proc.stdout.readline(8192)
        if not line:
            break
        if line.startswith("GGO_PROBE="):
            data = json.loads(line.split("=", 1)[1])
            url = data.get("url", "")
            if not re.fullmatch(r"http://127\.0\.0\.1:[0-9]+(?:/[^\s]*)?", url) or not urlsplit(url).port:
                raise ValueError("fixture must listen on IPv4 loopback")
            args = {"method": data["method"], "url": url}
            if data.get("body"):
                args["body"] = data["body"]
                args["headers"] = {"Content-Type": "application/json"}
            return args
    raise RuntimeError("fixture did not start")


class Session:
    def __init__(self, work, task):
        self.work = work
        self.task = task

    def call(self, name):
        if name != "ggo_smoke_call":
            raise ValueError(f"unsupported probe tool: {name}")

        import isolation
        from runner import restore_check_tests
        restore_check_tests(self.task, self.work)
        pattern = self.task["checks"][0].split(" -run ")[1]
        directory = self.task["check_dir"]
        # Keep executables outside the measured source tree.
        bindir = self.work.resolve().parent / ".eval-sandbox"
        for args in (["test", "-c", "-o", str(bindir / "probe"), "./" + directory],
                     ["build", "-o", str(bindir / "ggo"), "./cmd/ggo"]):
            result = isolation.run(self.work, ["go"] + args, capture_output=True, text=True)
            if result.returncode:
                raise RuntimeError((result.stdout + result.stderr)[-800:])
        with process(self.work, [str(bindir / "probe"), "-test.run", pattern], cwd=directory,
                     env={"GGO_EVAL_PROBE": "1"}) as app:
            args = request(app)
            with process(self.work, [str(bindir / "ggo"), "mcp", "--root", "."],
                         stderr=subprocess.PIPE) as cli:
                rpc = connect(cli)
                return rpc("tools/call", dict(name=name, arguments=args), 3)["structuredContent"]
