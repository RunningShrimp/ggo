"""Run the current sample's HTTP fixture and inspect the same trace via stdio MCP."""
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
    dict(name=name, description=description, input_schema=dict(type="object", properties={}, additionalProperties=False))
    for name, description in (
        ("ggo_smoke_call", "Build and call this task's HTTP fixture once. No URL needed. Returns status and spans."),
        ("ggo_trace_inspect", "Return both admin trace inspections captured during the last smoke call. No arguments."),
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
            for key in ("url", "admin_url", "peer"):
                if key == "peer" and not data.get(key):
                    continue
                if not re.fullmatch(r"http://127\.0\.0\.1:[0-9]+(?:/[^\s]*)?", data[key]) or not urlsplit(data[key]).port:
                    raise ValueError("fixture must listen on IPv4 loopback")
            return data
    raise RuntimeError("fixture did not start")


class Session:
    def __init__(self, work, task):
        self.work = work
        self.task = task
        self.last = None

    def call(self, name):
        if name == "ggo_trace_inspect":
            if not self.last:
                raise ValueError("first call ggo_smoke_call")
            return self.last

        import isolation
        from runner import restore_check_tests
        self.last = None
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
            peer = args.pop("peer", "")
            if args.get("body"):
                args["headers"] = {"Content-Type": "application/json"}
            with process(self.work, [str(bindir / "ggo"), "mcp", "--root", "."],
                         stderr=subprocess.PIPE, env={"GGO_DEV_TRACE_PEERS": peer}) as cli:
                rpc = connect(cli)
                smoke = rpc("tools/call", dict(name=name, arguments=args), 3)["structuredContent"]
                trace_id = smoke["trace_id"]
                reports = []
                for i, url in enumerate(filter(None, [args["admin_url"], peer]), 4):
                    params = dict(name="ggo_trace_inspect", arguments=dict(admin_url=url, trace_id=trace_id))
                    reports.append(rpc("tools/call", params, i)["structuredContent"])
                self.last = dict(trace_id=trace_id, sources=reports)
                return smoke
