# 08 · AI 友好度（R2 阶段 7）

## X-07 v2 数据复核（独立重算，非引用开发侧结论）

- `python3 evals/summarize.py --require-pairs 50` → exit 0，**65 个配对成立**（/tmp/r2-baseline-check.md、/tmp/r2-summarize.log）：130 有效样本 / 13 任务 / capped 111，两通道各 ≥50 配对门槛满足。
- 样本契约独立抽查 12 条 × 14 字段（task/group/round/pass/tokens/seconds/verify_tax/rework/violations/changed_lines/tier/cap_tokens/capped/gate_results）：**0 违规**。
- 六维中位数逐项对表 R1 报告数值（tokens 256,035/227,328；verify_tax 0.100/0.167；seconds 338.5/285.2；rework 0.969/0.738；violation_density 2.92/1.82）：**全部一致** → R1 08 报告引用的数据在 R2 可独立重算复现。

## 3 样本人工核对（复测计划的抽样审计）

跨状态抽样（pass=True ×2、capped=False/True），逐样本核对 transcript 字节、写操作、verify/gate 结果与 pass 标志的自洽性（evidence/r2-stage8-x07-manual-audit.txt）：

| 样本 | pass | capped | tokens/cap | chg | verify 全过 | gate 全过 | 写操作 | 自洽 |
|---|---|---|---|---|---|---|---|---|
| T10b-harness-on-r1 | True | False | 158,551/250k | 38 | True | True | 有 | **True** |
| T07a-harness-on-r1 | False | **True** | 269,277/250k | 0 | — | True | 无 | **True** |
| T09a-harness-off-r1 | True | False | 249,579/250k | 237 | True | True | 有 | **True** |

- capped 样本诚实标注（触 250k cap、零写文件、pass=False）：无虚报。
- **3/3 自洽，抽样审计通过。**

## 判定

- 六维口径维持 R1：harness-on 优于 harness-off（0.369 vs 0.538 pass@1），触顶样本 111/130 与 cap 限制如实登记；增益续测需更大 cap，未排期（X-07 收口时已声明）。
- X-01 100 次运行授权未获（P6-06 维持 WAIT）：AI 友好度仍为「本地 v2 窗口实测」而非全量口径。
