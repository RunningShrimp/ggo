#!/usr/bin/env python3
"""check_release_history.py — 发布历史校验（docs/roadmap-2027.md 发布节奏与兼容记录；docs/roadmap-phase-6.md 阶段验收）。

口径：窗口内 >= --min-releases（默认 4）个 v0 正式标签；正式标签排除了预发布后缀；
禁止复用标签；补丁版本不得破坏；次版本破坏必须先列弃用与迁移说明，并声明保留了
至少一个次版本过渡窗口；每条记录都要有公开发布日期、CHANGELOG、安装与回放核对结果。
窗口外的记录仍做格式检查，但不计入达标数。首个标签 <=M6 属日历目标，工具只提示不裁决。

用法：python3 scripts/check_release_history.py --input RELEASES --months 12 [--min-releases 4 --max-gap-days 90 --as-of YYYY-MM-DD]
退出码：0 全部合规且达标；1 存在违规或低于下限；2 输入不可读/JSON 损坏。
"""
import argparse
import json
import re
import sys
from datetime import date

TAG_RE = re.compile(r'^v(\d+)\.(\d+)\.(\d+)$')
REQUIRED = ('tag', 'date', 'changelog', 'install_verified', 'replay_verified', 'breaking')


def iso(value):
    return date.fromisoformat(str(value))


def main():
    ap = argparse.ArgumentParser(description="Validate v0 release history records.")
    ap.add_argument("--input", required=True)
    ap.add_argument("--months", type=int, default=12)
    ap.add_argument("--min-releases", type=int, default=4)
    ap.add_argument("--max-gap-days", type=int, default=90)
    ap.add_argument("--as-of", default=None)
    args = ap.parse_args()

    try:
        with open(args.input, encoding="utf-8") as fh:
            data = json.load(fh)
    except (OSError, ValueError) as exc:
        print(json.dumps({"error": "cannot read input: %s" % exc}), file=sys.stderr)
        return 2
    records = data.get("releases") if isinstance(data, dict) else None
    if not isinstance(records, list):
        print(json.dumps({"error": "input must be an object with a releases array"}), file=sys.stderr)
        return 2

    as_of = iso(args.as_of) if args.as_of else date.today()
    window_start = as_of.replace(year=as_of.year - 1) if args.months == 12 else None
    if args.months != 12:
        # 近似窗口：按 30 天/月回推。
        from datetime import timedelta
        window_start = as_of - timedelta(days=30 * args.months)

    violations = []
    seen_tags = {}
    window = []
    skipped = []
    for idx, rec in enumerate(records):
        if not isinstance(rec, dict):
            violations.append({"index": idx, "tag": None, "reason": "record is not an object"})
            continue
        tag = rec.get("tag")
        missing = [f for f in REQUIRED if rec.get(f) in (None, "")]
        if missing:
            violations.append({"index": idx, "tag": tag, "reason": "missing fields: " + ",".join(missing)})
            continue
        m = TAG_RE.match(str(tag))
        if not m:
            violations.append({"index": idx, "tag": tag, "reason": "not a formal vX.Y.Z tag (pre-release or malformed tags are excluded)"})
            continue
        if tag in seen_tags:
            violations.append({"index": idx, "tag": tag, "reason": "duplicate tag reuse with index %d" % seen_tags[tag]})
            continue
        seen_tags[tag] = idx
        try:
            when = iso(rec["date"])
        except ValueError as exc:
            violations.append({"index": idx, "tag": tag, "reason": "bad date: %s" % exc})
            continue
        if not rec["install_verified"] or not rec["replay_verified"]:
            violations.append({"index": idx, "tag": tag, "reason": "install/replay verification must be recorded as true"})
        breaking = bool(rec["breaking"])
        major, minor, patch = (int(x) for x in m.groups())
        if breaking and patch > 0:
            violations.append({"index": idx, "tag": tag, "reason": "breaking change on a patch release is not allowed"})
        if breaking and patch == 0:
            notes = ("deprecation_notes", "migration_notes")
            empties = [n for n in notes if not str(rec.get(n) or "").strip()]
            if empties:
                violations.append({"index": idx, "tag": tag, "reason": "breaking minor needs " + "+".join(empties)})
            if rec.get("retained_previous_minor") is not True:
                violations.append({"index": idx, "tag": tag, "reason": "breaking minor must retain at least one previous minor as transition"})
        entry = {"tag": tag, "date": when, "breaking": breaking}
        if when > as_of or when < window_start:
            skipped.append({"index": idx, "tag": tag, "reason": "outside the %d-month window; format still checked" % args.months})
        else:
            window.append(entry)

    window.sort(key=lambda e: e["date"])
    gaps = []
    for prev, cur in zip(window, window[1:]):
        gap = (cur["date"] - prev["date"]).days
        gaps.append({"from": prev["tag"], "to": cur["tag"], "days": gap})
        if gap > args.max_gap_days:
            violations.append({"index": None, "tag": cur["tag"], "reason": "release gap %d days exceeds %d (from %s)" % (gap, args.max_gap_days, prev["tag"])})

    compliant = len(window) - sum(1 for v in violations if v["index"] is not None and any(
        e["tag"] == v["tag"] for e in window))
    # 违规条目不计达标数：先求窗口内带违规的 tag 集合。
    bad_tags = {v["tag"] for v in violations if v["index"] is not None and v["tag"]}
    compliant = sum(1 for e in window if e["tag"] not in bad_tags)
    passed = not violations and compliant >= args.min_releases
    summary = {
        "input": args.input,
        "as_of": as_of.isoformat(),
        "months": args.months,
        "total_records": len(records),
        "in_window": len(window),
        "compliant": compliant,
        "min_releases": args.min_releases,
        "max_gap_days": args.max_gap_days,
        "gaps": gaps,
        "violations": violations,
        "skipped_out_of_window": skipped,
        "first_release_by_m6": "not machine-checked; calendar target M6 for the first formal tag",
        "passed": passed,
    }
    print(json.dumps(summary, ensure_ascii=False, indent=2))
    return 0 if passed else 1


if __name__ == "__main__":
    sys.exit(main())