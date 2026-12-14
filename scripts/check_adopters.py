#!/usr/bin/env python3
"""check_adopters.py — 生产采用记录校验（docs/roadmap-2027.md 采纳度；docs/roadmap-phase-6.md 阶段验收）。

口径：采用数按组织去重；连续生产 >=30 天计 1 家；示例、内部和重复服务排除；
未获同意或缺版本的记录不计；接触人与复核日期必须可核实。
本工具只做记录格式与阈值校验，不制造、不推断任何真实采纳记录。
合成校准样本见 scripts/testdata/metrics/README.md。

用法：python3 scripts/check_adopters.py --input RECORDS --min-orgs 2 --min-days 30 [--as-of YYYY-MM-DD]
退出码：0 达标；1 未达标（含被剔除后低于下限）；2 输入不可读/JSON 损坏。
"""
import argparse
import json
import re
import sys
from datetime import date

VERSION_RE = re.compile(r'^v\d+\.\d+\.\d+$')
EXCLUDED_KINDS = {'example', 'internal', 'demo'}
REQUIRED = ('org', 'service', 'ggo_version', 'consent', 'contact', 'production_start', 'last_review', 'kind')


def iso(value):
    return date.fromisoformat(str(value))


def main():
    ap = argparse.ArgumentParser(description="Validate production adopter records.")
    ap.add_argument("--input", required=True, help="adopters JSON roster")
    ap.add_argument("--min-orgs", type=int, default=2)
    ap.add_argument("--min-days", type=int, default=30)
    ap.add_argument("--as-of", default=None, help="evaluation date, ISO; defaults to today")
    args = ap.parse_args()

    try:
        with open(args.input, encoding="utf-8") as fh:
            data = json.load(fh)
    except (OSError, ValueError) as exc:
        print(json.dumps({"error": "cannot read input: %s" % exc}), file=sys.stderr)
        return 2
    records = data.get("adopters") if isinstance(data, dict) else None
    if not isinstance(records, list):
        print(json.dumps({"error": "input must be an object with an adopters array"}), file=sys.stderr)
        return 2

    as_of = iso(args.as_of) if args.as_of else date.today()
    excluded = []
    valid = []
    seen_pairs = set()
    seen_orgs = set()
    for idx, rec in enumerate(records):
        ref = {k: rec.get(k) for k in ("org", "service") if isinstance(rec, dict)}
        label = json.dumps({"index": idx, **ref}, ensure_ascii=False)
        if not isinstance(rec, dict):
            excluded.append({"index": idx, "org": None, "reason": "record is not an object"})
            continue
        missing = [f for f in REQUIRED if f not in rec or rec[f] in (None, "")]
        if missing:
            excluded.append({"index": idx, "org": rec.get("org"), "reason": "missing fields: " + ",".join(missing)})
            continue
        if rec["consent"] is not True:
            excluded.append({"index": idx, "org": rec["org"], "reason": "no recorded consent; not counted"})
            continue
        if not VERSION_RE.match(str(rec["ggo_version"])):
            excluded.append({"index": idx, "org": rec["org"], "reason": "ggo_version missing or not vMAJOR.MINOR.PATCH"})
            continue
        if str(rec["kind"]) in EXCLUDED_KINDS:
            excluded.append({"index": idx, "org": rec["org"], "reason": "kind %r is excluded (example/internal/demo)" % str(rec["kind"])})
            continue
        pair = (str(rec["org"]), str(rec["service"]))
        if pair in seen_pairs:
            excluded.append({"index": idx, "org": rec["org"], "reason": "duplicate org+service record"})
            continue
        try:
            start = iso(rec["production_start"])
            review = iso(rec["last_review"])
        except ValueError as exc:
            excluded.append({"index": idx, "org": rec["org"], "reason": "bad date: %s" % exc})
            continue
        if review < start:
            excluded.append({"index": idx, "org": rec["org"], "reason": "last_review earlier than production_start"})
            continue
        if review > as_of:
            excluded.append({"index": idx, "org": rec["org"], "reason": "last_review is in the future relative to as-of"})
            continue
        days = (review - start).days
        if days < args.min_days:
            excluded.append({"index": idx, "org": rec["org"], "reason": "continuous production %d days < %d" % (days, args.min_days)})
            continue
        seen_pairs.add(pair)
        seen_orgs.add(str(rec["org"]))
        valid.append({
            "org": rec["org"],
            "service": rec["service"],
            "ggo_version": rec["ggo_version"],
            "production_days": days,
            "last_review": rec["last_review"],
        })

    passed = len(seen_orgs) >= args.min_orgs
    summary = {
        "input": args.input,
        "as_of": as_of.isoformat(),
        "total_records": len(records),
        "valid_orgs": len(seen_orgs),
        "valid_services": len(valid),
        "excluded": excluded,
        "valid": valid,
        "min_orgs": args.min_orgs,
        "min_days": args.min_days,
        "passed": passed,
    }
    print(json.dumps(summary, ensure_ascii=False, indent=2))
    return 0 if passed else 1


if __name__ == "__main__":
    sys.exit(main())