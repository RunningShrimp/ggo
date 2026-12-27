# 六维基线（自动生成）

配对样本: 105 对；harness-on=105 harness-off=105；来源: evals/results-v3

| 指标 | harness-on | harness-off |
|---|---|---|
| pass_at_1 | 0.7524 | 0.7143 |
| tokens_median | 100991 | 103946 |
| verify_tax_median | 0.2353 | 0.2609 |
| seconds_median | 51.2 | 62.8 |
| rework_rate | 0.3048 | 0.3524 |
| violation_density | 0.9042 | 1.1214 |

| 并行指标 | harness-on | harness-off |
|---|---|---|
| violations_per_task | 0.0571 | 0.0381 |
| violations_per_task_ci95 | [0.0000, 0.1333] | [0.0000, 0.0952] |

## Eval v3

模型 GLM-5.3-flash，tie_epsilon=0.05，ROI: FAIL

| 诊断 | harness-on | harness-off |
|---|---|---|
| compile_errors | 72 | 20 |
| capped_rate | 0.2857 | 0.3333 |
| trace_tool_calls_median | 0 | 0 |
| smoke_call_success_rate | 0.5417 | n/a |

| 指标 | on − off 配对 Bootstrap 95% CI | 双侧检验 | p-value | 门禁 |
|---|---|---|---|---|
| pass_at_1 | [-0.0476, 0.1333] | McNemar | 0.48068237 | PASS |
| rework_rate | [-0.1714, 0.0667] | McNemar | 0.42435622 | PASS |
| tokens_median | [-39100.0000, 18990.0000] | Wilcoxon | 0.67195514 | PASS |
| seconds_median | [-21.6000, -1.3000] | Wilcoxon | 6.7316881e-06 | — |
| violations_per_task | [0.0000, 0.0476] | — | — | FAIL |
| violation_density | [-0.9832, 1.5826] | Fisher | 0.7474588 | win |

按题整簇配对重采样 10,000 次，随机种子为 0，密度差有效抽样 10000 次。
主门禁要求每样本违规均值差及其区间上界均不超过 0。其余门禁按未舍入的观测值判定。
检验只用于描述统计波动。Fisher 使用违规数与改动行数减违规数，单元格为负时记为 n/a。
