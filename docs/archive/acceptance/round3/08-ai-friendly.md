# 08 · AI 原生能力（R3 阶段 7）

## Analyzer 七规则

`go run ./cmd/ggo check --mode=audit --format=json` → `passed=true, violations=[], total=0`；`--mode=diff` 同。

`analyzer` 13 个测试全过（含 GGO003 对模块内 `_test.go` 的扫描与 `ggo:allow` 豁免）。本轮未对每条规则单独构造违反样本，规则检出力沿用 R2 的历史证据 → 该项 **部分 UNKNOWN**。

## CLI

| 检查 | 结果 |
|---|---|
| `ggo version` | `ggo 0.1.0`，rc=0 |
| `ggo check --mode=diff|audit` | 两者 total=0，rc=0 |
| 退出码契约 | `TestDiagnosticContract` ×3 通过 |
| 帮助文本与文档一致 | 未逐条比对 → **UNKNOWN** |

## MCP（stdio 实测）

本候选构建二进制后做真实 JSON-RPC 握手：

```
initialize → result.protocolVersion = 2024-11-05   INIT_OK: true
tools/list → 5 个工具：
  ggo_check_diff, ggo_contract_snapshot, ggo_endpoint_inspect,
  ggo_project_map, ggo_run_behavior_test
```

- 工具集与 R2 记录的 5 个完全一致（顺序无关）。
- 全部工具可列出；本轮未逐一调用 5 个工具做正向/负向断言 → 调用面 **部分 UNKNOWN**。
- `cmd/ggo/mcp` 的 `TestContractParity`、`TestContractSnapshot*`、`TestInitializeHandshake`、`TestToolsListDeterministic` 全过。

**文档不一致（D-R3-06，2026-12-15 已修）**：`docs/production-acceptance.md` A2 行原写「四个 MCP 工具」，实际 5 个；已改为「五个 MCP 工具」（`docs/roadmap-2027.md` 同处一并更正）。

## OpenAPI 与运行时一致性

`TestContractParity` / `TestContractParityMissingSchemeRefused` 通过：同版本运行时快照、离线快照与 MCP 快照的方法+路径集合相等；缺失或冲突时拒绝签发。订单 5/5 契约由历史 R3 十例覆盖，本轮未重跑该十例 → 部分 UNKNOWN。

## evals（十题 + 评分器）

本轮执行离线校验（不需要模型授权）：

```bash
python3 evals/verify_fixtures.py
→ CAL T01..T10 raw_fail=True ref_pass=True OK
→ CALIBRATION-OK 10 tasks   (rc=0)
```

即：10 道任务的评分器能同时做到「原始错误答案判失败」与「参考解答判通过」，评分器不是恒真。

副作用（D-R3-08，2026-12-15 已修）：该脚本此前会重写 `evals/calibration.json`（时间戳/request_id/临时路径），使工作树变脏。现默认只校验不落盘，显式 `--out` 才写报告；干净树连跑两次 `git status` 无输出，见 `evidence/r3-dr308-regression.txt`。

正式 AI 评测（10 任务 × 2 对照组 × 5 次）**未执行**：缺模型授权、数据范围与费用授权。Pass@1 / Token / 验证税 / 时延 / 返工率 / 违规密度六项 = **UNKNOWN**，不得用离线校准替代。

## Agent 工具能力

- `ggo_project_map`、`ggo_endpoint_inspect`、`ggo_contract_snapshot`、`ggo_check_diff`、`ggo_run_behavior_test` 均已注册并可被 MCP 客户端发现。
- 空任务/错误结果/缺字段数据的拒绝行为：`TestContractSnapshotRequiresPath`、`TestContractSnapshotStale` 通过，其余工具未做负例 → 部分 UNKNOWN。
