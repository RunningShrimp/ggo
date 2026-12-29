"""Offline MCP regression over both revisions of each live HTTP task on Darwin."""
import json
import re
import shutil
import subprocess

import isolation
import probe
import runner


EXPECTED = {
    "T11a": (201, 201),
    "T11b": (500, 504),
    "T13a": (200, 200),
    "T13b": (500, 404),
}


def verify(task, warmed):
    tid = task["id"]
    work, _, base = runner.prepare(tid, task["fixture"], task["check_dir"])
    try:
        isolation.seed_cache(work, warmed)
        session = probe.Session(work, task)
        for phase, expected in zip(("baseline", "reference"), EXPECTED[tid]):
            if phase == "reference":
                patch = runner.ROOT / task["fixture"] / "reference.patch"
                subprocess.run(["git", "apply", str(patch)], cwd=work, check=True)
            smoke = session.call("ggo_smoke_call")
            trace_id = smoke.get("trace_id", "")
            latency_ms = smoke.get("latency_ms")
            actual = smoke["status"]
            if (actual != expected
                    or not re.fullmatch(r"[0-9a-f]{32}", trace_id)
                    or not isinstance(latency_ms, (int, float)) or latency_ms < 0
                    or smoke.get("contract_issues")):
                raise RuntimeError(f"{tid} {phase} expected status={expected}, observed {smoke}")
            print(tid, phase, actual, trace_id, flush=True)
    finally:
        shutil.rmtree(base)


if __name__ == "__main__":
    tasks = json.loads((runner.ROOT / "evals/tasks_v3.json").read_text())["tasks"]
    by_id = {task["id"]: task for task in tasks}
    with runner.warm_cache() as warm:
        for tid in EXPECTED:
            verify(by_id[tid], warm)
    print("PROBES-OK 4 tasks, 8 calls")
