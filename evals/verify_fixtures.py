#!/usr/bin/env python3
"""evals fixture 校准器（P5-15）。

对每道任务验证校准契约：
  1. 原始起点（可含 baseline.patch 缺陷）跑 checks 必须失败；
  2. 应用 reference.patch 参考实现后，checks + verify 必须全部通过。

不对称判定：起点只跑 checks（快速判失败）；参考补丁必须过 checks 与 verify 全量。
默认只校验不落盘（重复执行不改动跟踪文件）；显式 --out 才写校准报告。
退出码 0=全部通过，1=有失败。
"""
import argparse
import json
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
# The checks and reference patches are injected from the trusted checkout.
RSYNC_EXCLUDES = ["--exclude=" + pattern for pattern in (
    ".git", ".gocache", ".gomodcache", ".env", ".env.*", "*.log", "*.pid", "*.db*",
    ".mimosa", ".v2c", "__pycache__", ".screenshots", ".worktrees", ".ptc-repl-*.js",
    "/evals", "/ggo", "/core.test", "node_modules",
)]


def as_cmd_list(value):
    if isinstance(value, str):
        return [value] if value.strip() else []
    return [v for v in value if v.strip()]


def run_shell(cmd, cwd, timeout=1200):
    return subprocess.run(cmd, cwd=str(cwd), shell=True, capture_output=True, text=True, timeout=timeout)


def run_batch(work, cmds):
    """逐条执行，第一条失败的命令与输出尾部进报告。"""
    for c in cmds:
        r = run_shell(c, work)
        if r.returncode != 0:
            tail = (r.stdout + "\n" + r.stderr)[-2500:]
            return False, c, tail
    return True, "", ""


def prepare(task_id, fx_dir, keep, check_dir="examples/order"):
    if Path(check_dir).is_absolute() or ".." in Path(check_dir).parts:
        raise ValueError("check_dir must be relative to the workspace")
    work = Path(tempfile.mkdtemp(prefix="eval-" + task_id + "-"))
    subprocess.run(
        ["rsync", "-a"] + RSYNC_EXCLUDES + [str(ROOT) + "/", str(work) + "/"],
        check=True)
    baseline = fx_dir / "baseline.patch"
    if baseline.exists() and baseline.stat().st_size > 0:
        r = subprocess.run(
            ["git", "apply", "--whitespace=nowarn", str(baseline.resolve())],
            cwd=str(work), capture_output=True, text=True)
        if r.returncode != 0:
            raise RuntimeError(task_id + ": baseline patch failed: " + r.stderr)
    dst = (work / check_dir).resolve()
    if not dst.is_relative_to(work.resolve()):
        raise ValueError("check_dir resolves outside the workspace")
    dst.mkdir(parents=True, exist_ok=True)
    for src in sorted((fx_dir / "testdata").glob("*.go")):
        if (dst / src.name).is_symlink():
            raise ValueError("check file must not be a symlink")
        shutil.copy(src, dst / src.name)
    return work


def main():
    ap = argparse.ArgumentParser(description="校准 evals 夹具：起点必须失败、参考必须通过")
    ap.add_argument("--tasks", default="evals/tasks_v2.json", help="任务清单 JSON 路径")
    ap.add_argument("--out", default="", help="校准报告输出路径；缺省不写（避免改写受版本控制的存档）")
    ap.add_argument("--only", default="", help="逗号分隔的任务 id，如 T01,T04")
    ap.add_argument("--keep", action="store_true", help="保留工作目录并打印路径")
    args = ap.parse_args()

    tasks_path = ROOT / args.tasks
    if not tasks_path.exists():
        print("tasks file missing: " + str(tasks_path), file=sys.stderr)
        sys.exit(2)
    tasks = json.loads(tasks_path.read_text())["tasks"]
    if args.only:
        ids = set(args.only.split(","))
        tasks = [t for t in tasks if t["id"] in ids]

    report = []
    failed = []
    for t in tasks:
        tid = t["id"]
        fx = ROOT / t["fixture"]
        checks = as_cmd_list(t.get("checks", []))
        verify = as_cmd_list(t.get("verify", []))
        ref = fx / "reference.patch"
        if not checks or not ref.exists():
            print("SKIP-BROKEN " + tid + " (missing checks or reference.patch)", file=sys.stderr)
            failed.append(tid)
            continue

        work = prepare(tid, fx, args.keep, t.get("check_dir", "examples/order"))

        raw_ok, raw_cmd, raw_out = run_batch(work, checks)
        # v3 defects must fail a specific assertion. A build failure, unrelated
        # panic, or unavailable dependency is not a valid reproduction.
        marker = t.get("raw_fail_marker", "")
        reproduced = not raw_ok and marker in raw_out
        if not reproduced and marker:
            print(f"{tid}: expected {marker!r}, got {raw_out[:500]!r}", file=sys.stderr)

        r = subprocess.run(
            ["git", "apply", "--whitespace=nowarn", str(ref.resolve())],
            cwd=str(work), capture_output=True, text=True)
        if r.returncode != 0:
            print("PATCH-FAIL " + tid + ": " + r.stderr.strip()[:500], file=sys.stderr)
            failed.append(tid)
            report.append({"id": tid, "raw_pass": raw_ok,
                           "raw_expect": "fail",
                           "reference_applied": False})
            if args.keep:
                print("kept:", work)
            else:
                shutil.rmtree(work, ignore_errors=True)
            continue

        ref_checks_ok, ref_checks_cmd, ref_checks_out = run_batch(work, checks)
        ref_ok = ref_checks_ok
        ref_fail_cmd, ref_fail_out = ref_checks_cmd, ref_checks_out
        if ref_ok:
            ref_verify_ok, ref_verify_cmd, ref_verify_out = run_batch(work, verify)
            ref_ok = ref_verify_ok
            ref_fail_cmd, ref_fail_out = ref_verify_cmd, ref_verify_out

        entry = {
            "id": tid,
            "raw_pass": raw_ok,
            "raw_expect": "fail",
            "raw_first_fail_cmd": raw_cmd,
            "reference_pass": ref_ok,
            "reference_first_fail_cmd": ref_fail_cmd,
        }
        if not raw_ok:
            entry["raw_fail_summary"] = raw_out[:400]
        else:
            entry["raw_fail_summary"] = "checks unexpectedly passed on baseline"
        if not ref_ok:
            entry["reference_fail_tail"] = ref_fail_out[:1500]
        report.append(entry)
        if marker:
            entry["raw_reproduced"] = reproduced
        ok = reproduced and ref_ok
        print("CAL " + tid + " raw_fail=" + str(not raw_ok) + " ref_pass=" + str(ref_ok) + (" OK" if ok else " MISMATCH"))
        if not ok:
            failed.append(tid)
        if args.keep:
            print("kept:", work)
        else:
            shutil.rmtree(work, ignore_errors=True)

    if args.out:
        out = ROOT / args.out
        out.write_text(json.dumps({"tasks": report, "passed": not failed}, ensure_ascii=False, indent=2) + "\n")
        print("report: " + str(out))
    if failed:
        print("CALIBRATION-FAIL " + ",".join(failed), file=sys.stderr)
        sys.exit(1)
    print("CALIBRATION-OK " + str(len(report)) + " tasks")


if __name__ == "__main__":
    main()
