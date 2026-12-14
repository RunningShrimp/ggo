# X-07 任务集重设计提案（2026-12-14，裁决「暂缓+先离线重设计」留痕）

## 背景与问题（来自 X-02 首测 100 样本证据，evals/baseline.md）

- 难度两极分化：T01–T04 全过（100%）、T07/T09/T10 全败（0%）、T05/T06/T08 居中（90%/30%/50%）——组间中位数被两端拉平，harness-on/off 增益无分辨力（UNKNOWN 非 FAIL）。
- 400k token 上限饱和：tokens_median on/off = 401,564/371,189，16 个触顶样本被 cap 截断，rework 0.58/0.52 部分为 cap 伪影而非真实返工。
- changed_lines 口径缺陷：16 个触顶样本 diff 含二进制/生成产物膨胀，violation_density 失真（诚实口径 ≈4.8 违规/千行）。

## 重设计方向（v2 冻结前完成校准）

1. **难度分层重标定**：每题标 S/M/L；三道 0% 题（T07 jobs 一致性、T09 data 事务链、T10 全链路装配）拆为 2–3 道子题，落回中难度档，使中位数落进未饱和区间。
2. **分层 token 上限**：cap 按层设定（S=120k / M=250k / L=400k），触顶样本单独标注不进 tokens_median 主统计。
3. **changed_lines 口径修复**：diff 排除 `*_test.go` 生成夹具外的二进制与 `testdata/` 产物；评分器冻结原则不破——修 runner 计量，不改 summarize 判据。
4. **verify_tax 敏感化**：仅统计任务内门禁轮次（go test/build/vet/gofmt/ggo check），现口径已如此；补记每次门禁的结论（过/败）以区分「验证驱动」与「盲试」。
5. **组间可比性**：同题同组内模型一致（沿用「模型通道变更」节声明）；重设计后先跑 CALIBRATION 口径 10/10 再冻结 v2。
6. **统计功效**：每组 N=50 不变；重设计后若中难度档方差仍大，追加 N 或改报分位数区间。

## 落地顺序与前置

redesign 落盘 tasks_v2 → 校准（CALIBRATION-OK 10/10 + 冒烟 2 题）→ PROTOCOL v2 冻结 → **另约窗口与费用授权（X-07 本体仍 WAIT）** → 重测对照。在窗口获批前不发起任何实测。

---
实施留痕（2026-12-14，P7-02）：tasks_v2.json（13 题+tier/cap_tokens）、六子夹具、runner 计量（cap/tier/capped/gate_results/testdata 排除）、verify_fixtures.py --tasks/--out、PROTOCOL v2 未冻结节均已落盘；CALIBRATION-OK 13 tasks（evals/calibration-v2.json）。冒烟与冻结待窗口获批后执行。
