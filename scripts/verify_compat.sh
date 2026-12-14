#!/usr/bin/env bash
# verify_compat.sh — 第三方组件兼容证据校验（docs/roadmap-2027.md 组件兼容；docs/roadmap-phase-6.md 阶段验收）。
#
# 用法：bash scripts/verify_compat.sh "$REPORTS" [MIN_COMPONENTS]
#   REPORTS 目录下每个子目录代表一个第三方组件，必须包含：
#     record.json  {component, module_path, component_version, ggo_tag, report, checks{
#                   auth_reject, cancel_propagation, error_recorded_once, response_status}}
#     report 文件  record.json 里 report 字段指向的可追溯测试报告（非空文件）
#   四项检查全部 pass 才计 1 个有效组件；按 module_path 去重；缺证据不计；官方 kit（module_path
#   落在 github.com/ggo-framework/ 之下）不计入第三方证据。
# 退出码：0 有效组件 >= MIN；1 未达标（缺证据/重复/单项未过均在结果里列明）；2 用法或目录错误。
set -euo pipefail

REPORTS="${1:-}"
MIN="${2:-2}"
if [ -z "$REPORTS" ] || [ ! -d "$REPORTS" ]; then
    echo "usage: verify_compat.sh REPORTS_DIR [MIN_COMPONENTS]" >&2
    exit 2
fi

exec python3 - "$REPORTS" "$MIN" <<'PY'
import json
import os
import re
import sys

TAG_RE = re.compile('^v\d+\.\d+\.\d+$')
CHECKS = ('auth_reject', 'cancel_propagation', 'error_recorded_once', 'response_status')
required = ('component', 'module_path', 'component_version', 'ggo_tag', 'report')

root, min_components = sys.argv[1], int(sys.argv[2])
valid, excluded = [], []
seen_paths = set()
for name in sorted(os.listdir(root)):
    d = os.path.join(root, name)
    if not os.path.isdir(d):
        continue
    rj = os.path.join(d, 'record.json')
    if not os.path.isfile(rj):
        excluded.append({"component": name, "reason": "missing record.json"})
        continue
    try:
        with open(rj, encoding='utf-8') as fh:
            rec = json.load(fh)
    except ValueError as exc:
        excluded.append({"component": name, "reason": "record.json unreadable: %s" % exc})
        continue
    label = rec.get('component', name)
    missing = [f for f in required if not str(rec.get(f) or '').strip()]
    if missing:
        excluded.append({"component": label, "reason": "missing fields: " + ",".join(missing)})
        continue
    if not TAG_RE.match(str(rec['ggo_tag'])):
        excluded.append({"component": label, "reason": "ggo_tag not a formal vX.Y.Z tag"})
        continue
    if str(rec['module_path']).startswith('github.com/ggo-framework/'):
        excluded.append({"component": label, "reason": "official kit components are not third-party evidence"})
        continue
    if rec['module_path'] in seen_paths:
        excluded.append({"component": label, "reason": "duplicate module_path"})
        continue
    report = os.path.join(d, str(rec['report']))
    if not os.path.isfile(report) or os.path.getsize(report) == 0:
        excluded.append({"component": label, "reason": "test report missing or empty"})
        continue
    checks = rec.get('checks') or {}
    bad = [c for c in CHECKS if checks.get(c) != 'pass']
    if bad:
        excluded.append({"component": label, "reason": "checks not all pass: " + ",".join(bad)})
        continue
    seen_paths.add(rec['module_path'])
    valid.append({
        'component': rec['component'],
        'module_path': rec['module_path'],
        'component_version': rec['component_version'],
        'ggo_tag': rec['ggo_tag'],
        'report': rec['report'],
    })

passed = len(valid) >= min_components
print(json.dumps({
    'reports_dir': root,
    'valid_components': len(valid),
    'valid': valid,
    'excluded': excluded,
    'min_components': min_components,
    'passed': passed,
}, ensure_ascii=False, indent=2))
sys.exit(0 if passed else 1)
PY