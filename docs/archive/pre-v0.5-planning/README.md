# Pre-v0.5 历史规划文档归档

本目录归档了 12 份属于 **pre-v0.5 单模块时代**（旧模块路径 `github.com/ggo-framework/ggo`，基准提交 `6c0bd96`）的规划、交接与验收文档。

## 为什么归档

这些文档描述的是早期单 `go.mod`、`core/app.go` 单体形态以及 `P5`/`P6` 本地任务队列，已不再代表当前仓库事实（当前为 `v0.6.0-rc`、19 模块 `go.work`、`github.com/RunningShrimp/ggo`）。继续留在 `docs/` 根目录会误导人类开发者与编码代理。

## 当前权威入口

- **v0.5 / v0.6 重构基线与发布清单**：[docs/sdd/README.md](../../sdd/README.md)（含 [constitution.md](../../sdd/constitution.md)、[v1.0-rc-release-checklist.md](../../sdd/v1.0-rc-release-checklist.md)）
- **v1.0 → v2.0 战略演进路线图**：[docs/roadmap-v1-to-v2.md](../../roadmap-v1-to-v2.md)
- **Stage 0–3 详细设计与跨阶段符号表**：[docs/sdd/v2/README.md](../../sdd/v2/README.md)

## 归档文件清单

| 文件 | 原始用途 | 保留原因 |
|---|---|---|
| `roadmap-2027.md` | 2027 年度战略与 B1–B12 基线 | 供 `scripts/check_perf.py`、`evals/summarize.py` 溯源指标口径 |
| `roadmap-phase-5.md` | Phase 5 任务与 R1–R4 试验 | 历史验收追溯（`docs/archive/acceptance/`） |
| `roadmap-phase-6.md` | Phase 6 分布式与 R5/R6 试验 | 历史验收追溯 |
| `technical-roadmap.md` | 早期技术演进与 12 项预研 | 历史选题来源 |
| `agent-index.md` | 旧版 Agent 启动与导航入口 | 历史交接格式追溯 |
| `agent-queue.md` | 旧版 H001–H015 / P5 / P6 队列 | 历史决策与 `evals/PROTOCOL.md` 基线追溯 |
| `distributed-ecosystem.md` | 旧版分布式边界验证方案 | 历史实测边界追溯 |
| `distributed-pilot-prep.md` | 旧版外部试点准备清单 | 历史试点口径参考 |
| `ecosystem-reuse.md` | 旧版存储/ORM 复用实证 | GORM/sqlc/Ent 负对照结论来源 |
| `api-freeze.md` | Phase 5 API 冻结快照文档 | 历史冻结基线（注意：测试夹具目录 `docs/api-freeze/` 仍在原位，供 `cmd/ggo/delta_test.go` 读取） |
| `api-migration.md` | Phase 5 API 迁移说明 | 历史迁移追溯 |
| `production-acceptance.md` | 旧版生产验收方案 | 历史轮次 `acceptance/` 追溯 |

> 本目录文档**仅作历史溯源，不再维护**。新增设计与任务请统一写入 `docs/sdd/v2/`。
