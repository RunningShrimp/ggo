# gGo 量化评测基准（Phase 4）

对照评测：同一组任务（`tasks_v2.json`，13 个）分别在 **gGo Harness 开启** 与
**关闭（裸 Go + 通用 lint）** 两种条件下，由同一 agent 模型执行，每组 N=5 次。

## 运行协议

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

具体数字以 `go test -bench=. -benchmem -count=6 ./core/...` 与
docs/design/04 §3.4 预算对照为准；CI 每次主干提交复测并 benchstat 对比
上一基线（见 `.github/workflows/bench.yml`）。

> 注：baseline.md 的 agent 侧 6 维数据需真实模型跑分填充；本仓库交付的
> 是可复现的评测协议、任务集与汇总脚本，不虚构跑分数字。
