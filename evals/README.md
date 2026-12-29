# gGo 量化评测基准（Eval v2 / v3）

对照评测：同一组任务（v2：`tasks_v2.json` 13 题；当前 v3：`tasks_v3.json` 19 题）分别在 **gGo Harness 开启** 与
**关闭（裸 Go + 通用 lint）** 两种条件下，由同一 agent 模型执行，每组 N=5 次。

## Eval v3（当前协议）

v3 引入 Darwin `sandbox-exec` 隔离执行器（`evals/isolation.py`）、基于 6 工具 `ggo mcp`（`ggo_smoke_call`）的运行时探针桥（`evals/probe.py`）、严格配对统计检验（`evals/paired.py`）以及 `GGO001`–`GGO014` 规则验证。运行前请阅读 [PROTOCOL.md](PROTOCOL.md)。

> 注：`contrib/mcp`、`ggo_trace_inspect` 与 `kit/obs.TraceBuffer` / `/debug/traces` 已从当前主干退役，活动题集 `tasks_v3.json` 已移除 `T14a`/`T14b`（现 19 题，T11a/T11b/T13a/T13b 改用进程内 OTel `SpanRecorder`）。历史存档 `evals/results-v3/` 与 [baseline-v3.md](baseline-v3.md) 仍保留 v1.6.0 时期的 21 题（105 对，含 `T14a`/`T14b`）运行记录。

```bash
python3 evals/runner.py --protocol v3 --tasks evals/tasks_v3.json --out evals/results-v3 --rounds 5 --workers 3 --channel glm --thinking off
python3 evals/summarize.py --protocol v3 --input evals/results-v3 --out evals/baseline-v3.md
```

- 任务集：[tasks_v3.json](tasks_v3.json)
- 汇总基线：[baseline-v3.md](baseline-v3.md)（配对 Bootstrap 95% CI、McNemar / Wilcoxon / Fisher 检验与 `violations_per_task` 主门禁）
- 安全边界：`run_bash` 在 agent 执行期间强制 `loopback=False`；仅 `probe.Session` 与任务结束后的 `run_verify` 允许回环访问。

## Eval v2（历史协议）

```bash
python3 evals/runner.py --tasks evals/tasks_v2.json --out evals/results-v2 --rounds 5 --workers 3 --channel glm --thinking off
```

1. 每轮把任务 prompt 喂给 agent；Harness 开启组额外注入
   `docs/core-api-spec.md` 速查 + `GGO001`–`GGO009` 通用规则 + CLI 门禁说明。
2. 任务结束后运行任务自带 `verify` 命令，pass/fail 落盘到
   `evals/results-v2/<task>-<group>-r<round>.json`（含 token 用量、时长、
   门禁输出）。
3. 汇总脚本 `evals/summarize.py` 输出 6 维基线表到 `evals/baseline-v2.md`；
   verify-only 占位与缺字段样本一律拒收（退出码 1，不计分），
   `--require-pairs N` 要求配对样本（同 task+round 两组齐全）不少于 N。

## 六维工程指标

| # | 指标 | 定义 |
|---|------|------|
| 1 | Pass@1 | 首次提交即通过 verify 的比例 |
| 2 | Token 消耗 | 每任务输入+输出 token 中位数 |
| 3 | 验证税 | 任务内用于"跑测试/门禁并修复"的轮次占比 |
| 4 | 端到端时延 | prompt → verify 通过的挂钟时间中位数 |
| 5 | 返工率 | 需要人工介入修正方向的任务比例 |
| 6 | 违规密度 | 每千行改动被 `ggo check audit` 命中的违规数 |

## 引擎基线（Phase 1 实测，benchstat 6 轮，Go 1.27）

| 管道 | ns/op | B/op | allocs/op |
|------|-------|------|-----------|
| 静态端点（全中间件链） | 2531→优化后见 bench | — | — |
| 绑定端点 | 见 core bench 门禁 | — | — |
| 完整链（绑定+校验+Authz+Log+Metrics） | 见 core bench 门禁 | — | — |

具体数字以 `cd core && go test -run=^$ -bench=. -benchmem -count=6 ./httpx/...` 为准；CI 每次主干提交在同机提取 `BASE_REF` 复测并由 `scripts/check_perf.py` 对比（见 `.github/workflows/bench.yml`）。

> 注：历史汇总结果见 [baseline-v3.md](baseline-v3.md)（105 对真实样本，当前处于 `pass_at_1` 饱和状态，`ROI: FAIL`）；本仓库交付可复现的评测协议、任务集与汇总脚本，不虚构跑分数字。
