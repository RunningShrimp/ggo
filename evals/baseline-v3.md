# 六维基线（自动生成）

配对样本: 95 对；harness-on=95 harness-off=95；来源: evals/results-v3

| 指标 | harness-on | harness-off |
|---|---|---|
| pass_at_1 | 1.0 | 1.0 |
| tokens_median | 18127 | 21942 |
| verify_tax_median | 0.2778 | 0.2222 |
| seconds_median | 61.6 | 61.3 |
| rework_rate | 0.0 | 0.0 |
| violation_density | 0.0 | 0.6283 |

| 并行指标 | harness-on | harness-off |
|---|---|---|
| violations_per_task | 0.0 | 0.0211 |
| violations_per_task_ci95 | [0.0000, 0.0000] | [0.0000, 0.0632] |

## Eval v3

模型 DeepSeek-Flash，tie_epsilon=0.05，ROI: FAIL

| 诊断 | harness-on | harness-off |
|---|---|---|
| compile_errors | 0 | 0 |
| capped_rate | 0.0 | 0.0 |
| trace_tool_calls_median | 0 | 0 |
| smoke_call_success_rate | 0.52 | n/a |

| 指标 | on − off 配对 Bootstrap 95% CI | 双侧检验 | p-value | 门禁 |
|---|---|---|---|---|
| pass_at_1 | [0.0000, 0.0000] | McNemar | 1 | FAIL |
| rework_rate | [0.0000, 0.0000] | McNemar | 1 | FAIL |
| tokens_median | [-8616.3750, -1664.0000] | Wilcoxon | 2.2448246e-07 | PASS |
| seconds_median | [-12.8000, 11.2000] | Wilcoxon | 0.87304884 | — |
| violations_per_task | [-0.0632, 0.0000] | — | — | PASS |
| violation_density | [-1.5831, 0.0000] | Fisher | 0.20473582 | win |

按题整簇配对重采样 10,000 次，随机种子为 0，密度差有效抽样 10000 次。
主门禁要求每样本违规均值差及其区间上界均不超过 0。其余门禁按未舍入的观测值判定。
检验只用于描述统计波动。Fisher 使用违规数与改动行数减违规数，单元格为负时记为 n/a。
