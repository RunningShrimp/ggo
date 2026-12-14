#!/usr/bin/env python3
"""check_perf.py - compare two go test -bench outputs as a local release gate.

语义来源 docs/roadmap-2027.md 两阶段共同硬条件：
  逐行算中位数比值，候选/基线 ns/op 比值 <1.10 且分配不增；
  缺样本或不匹配退出非零。仅本地发布验收，现行 CI 不拦截。

用法： python3 scripts/check_perf.py base.txt candidate.txt
选项： --min-samples N（默认 6）  --threshold R（默认 1.10）
退出码： 0 接受； 1 拒绝（缺样本/不可比/分配上涨/退化）； 2 用法或 IO 错误。
"""
import argparse
import statistics
import sys

HEADER_KEYS = ('goos', 'goarch', 'pkg', 'cpu')

def fail(msg):
    print('FAIL ' + msg)
    sys.exit(1)

def parse(path):
    try:
        with open(path, 'r', encoding='utf-8') as fh:
            lines = fh.read().splitlines()
    except OSError as exc:
        print('ERROR cannot read %s: %s' % (path, exc), file=sys.stderr)
        sys.exit(2)
    headers = {}
    groups = {}
    for raw in lines:
        s = raw.strip()
        if not s:
            continue
        head = s.split(':', 1)
        if len(head) == 2 and head[0] in HEADER_KEYS:
            headers[head[0]] = head[1].strip()
            continue
        tok = s.split()
        if len(tok) >= 8 and tok[0].startswith('Benchmark') and tok[3] == 'ns/op':
            try:
                ns = float(tok[2])
            except ValueError:
                continue
            if tok[5] != 'B/op' or tok[7] != 'allocs/op':
                fail('%s: %s 缺 -benchmem 列（B/op allocs/op），须以 go test -benchmem 产出' % (path, tok[0]))
            try:
                bop = int(tok[4])
                allocs = int(tok[6])
            except ValueError:
                fail('%s: %s 分配列不可解析' % (path, tok[0]))
            groups.setdefault(tok[0], []).append((ns, bop, allocs))
    if not groups:
        fail('%s: 未解析到任何基准样本（输出格式不符或缺 -benchmem）' % path)
    return headers, groups

def median(rows, idx):
    return statistics.median(r[idx] for r in rows)

def main():
    ap = argparse.ArgumentParser(description='go 基准对照门禁（本地发布验收，不进 CI）')
    ap.add_argument('base')
    ap.add_argument('candidate')
    ap.add_argument('--min-samples', type=int, default=6)
    ap.add_argument('--threshold', type=float, default=1.10)
    args = ap.parse_args()
    if args.min_samples < 1:
        print('ERROR --min-samples 必须 >=1', file=sys.stderr)
        sys.exit(2)
    hb, gb = parse(args.base)
    hc, gc = parse(args.candidate)

    for k in HEADER_KEYS:
        if k in hb and k in hc and hb[k] != hc[k]:
            fail('不可比 %s: 基线 %s vs 候选 %s（须同机同 Go 同参数）' % (k, hb[k], hc[k]))

    kb = set(gb)
    kc = set(gc)
    if kb != kc:
        only_b = sorted(kb - kc)
        only_c = sorted(kc - kb)
        fail('不可比 基准集合不一致 基线独有 %s 候选独有 %s' % (only_b or '无', only_c or '无'))

    print('benchmark  n(base)/n(cand)  ns/op(base)  ns/op(cand)  ratio  B/op  allocs/op  verdict')
    rejected = False
    for key in sorted(kb):
        rb = gb[key]
        rc = gc[key]
        if len(rb) < args.min_samples or len(rc) < args.min_samples:
            fail('缺样本 %s: 基线 %d 个 候选 %d 个，要求各 >=%d' % (key, len(rb), len(rc), args.min_samples))
        mb = median(rb, 0)
        mc = median(rc, 0)
        bb = median(rb, 1)
        bc = median(rc, 1)
        ab = median(rb, 2)
        ac = median(rc, 2)
        ratio = (mc / mb) if mb else 0.0
        if mc >= args.threshold * mb:
            verdict = 'REJECT 退化'
            rejected = True
        elif bc > bb or ac > ab:
            verdict = 'REJECT 分配上涨'
            rejected = True
        else:
            verdict = 'PASS'
        print('%s  %d/%d  %.1f  %.1f  %.4f  %g->%g  %g->%g  %s'
              % (key, len(rb), len(rc), mb, mc, ratio, bb, bc, ab, ac, verdict))
    if rejected:
        print('RESULT FAIL')
        sys.exit(1)
    print('RESULT PASS（比值 <%.2f 且分配不增，样本各 >=%d）' % (args.threshold, args.min_samples))
    sys.exit(0)

main()
