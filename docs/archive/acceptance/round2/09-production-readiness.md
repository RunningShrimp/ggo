# 09 · 生产运维与灾难恢复验收（R2 阶段 8）

## 9.1 可本地验证项

| 项 | R2 结果 | 证据 |
|---|---|---|
| 就绪探针（/readyz） | --demo 启动后 readyz=200 | evidence/r2-stage5-dsec02-smoke.txt |
| 密钥准入 fail-closed | 无密钥/短密钥 rc=1，指明补救 flag | 同上 |
| 优雅停机（jobs OnStop 排空） | TestOnStopDrainsBufferedJobs 在全量 -race 中 3 阵营通过（kit/jobs ok） | evidence/r2-stage2-race-full.txt |
| 提交后入队失败不重复扣款 | TestTxPanicRollback / TestPanicCleanup 3×2 通过 | evidence/r2-stage3-biz-3rounds.jsonl |
| 故障回放（迁移 Replay 12/12） | R1 验收项；候选树无 examples/migration 改动，本轮由全量 -race 覆盖 | 同 03 |
| 诊断契约（七组+退出码） | TestDiagnosticContract 3×3 通过 | 同 04 |

## 9.2 生产准入建议目标对照（docs/production-acceptance.md）

- A4 性能口径已同步 U-P610-1 修订（≤3/≤11/≤18，H028 留痕）；R2 六样本全达标（见 05）。
- A5 候选制品：manifest 聚合 SHA + 三制品 SHA256 + `go version -m` + `go mod verify`（30 modules all verified）已留档（01/07）；发布授权单列（X-PUB 待用户）。
- 分布式组合（X-04）、真实第三方组件（X-05）、采纳记录（X-06）、CI 历史（B2）、生产变更窗口：**全部维持外部未授权/未满足**，与 R1 相同，无恶化亦无新增。

## 9.3 判定

- 本地可验项：**全部达标**（无新增缺口）。
- 生产准入：**维持 No-Go**——外部证据项（真实环境、第三方、采纳、CI 历史）不因本地验收轮次而变化，需对应 WAIT 项授权后另行实测。
