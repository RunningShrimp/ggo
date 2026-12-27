"""Offline MCP regression over both revisions of each live HTTP task on Darwin."""
import json
import shutil
import subprocess

import isolation
import probe
import runner


# HTTP status followed by the number of matching spans per admin server.
EXPECTED = {
    "T11a": ((201, [1, 0]), (201, [2, 1])),
    "T11b": ((500, [2]), (504, [2])),
    "T13a": ((200, [5]), (200, [2])),
    "T13b": ((500, [1]), (404, [1])),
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
            trace = session.call("ggo_trace_inspect")
            observed = [span for source in trace["sources"] for span in source["spans"]]
            actual = (smoke["status"], [s["total"] for s in trace["sources"]])
            if (actual != expected or observed != smoke.get("spans")
                    or any(s["trace_id"] != smoke["trace_id"] for s in observed)):
                raise RuntimeError(f"{tid} {phase} expected {expected}, observed {actual}")
            print(tid, phase, *actual, smoke["trace_id"], flush=True)
    finally:
        shutil.rmtree(base)


if __name__ == "__main__":
    tasks = json.loads((runner.ROOT / "evals/tasks_v3.json").read_text())["tasks"]
    by_id = {task["id"]: task for task in tasks}
    with runner.warm_cache() as warm:
        for tid in EXPECTED:
            verify(by_id[tid], warm)
    print("PROBES-OK 4 tasks, 8 calls")
