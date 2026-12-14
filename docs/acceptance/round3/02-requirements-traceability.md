# 02 · 需求追溯矩阵（R3 阶段 1）

分母声明：本框架无可比「企业业务清单」，故分母取两层——(a) `docs/agent-queue.md` 中 37 项 DONE 交付项，(b) `docs/production-acceptance.md` A2 的七组行为矩阵。8 项 WAIT 不计入分母（外部授权类，未承诺已完成）。

格式：需求 → 规格来源 → 实现 → 测试 → 结果 → 证据。

## A. 框架能力（实现 ↔ 测试 ↔ 复跑结果）

| # | 需求 | 规格 | 实现 | 测试入口 | 本轮结果 |
|---|---|---|---|---|---|
| R-01 | 微内核与生命周期（启动失败逆序清理、优雅停机） | design/01 | `core/app.go`, `core/run_test.go` | `core` 67 测试 | PASS（race ok） |
| R-02 | HTTP 路由与端点注册 | api-freeze | `core/router*`/`app.go` | core 路由测试 | PASS |
| R-03 | 请求绑定与启动期校验计划 | core-api-spec §3 | `core/binder.go`, `core/schema.go`, `core/validator.go` | `core/binder*_test.go` | PASS；BenchmarkBindRoute 11 allocs |
| R-04 | 显式鉴权策略（Public/RequireAuth/RequirePerm） | AGENTS GGO004 | 路由注册处 | `ggo check --mode=audit` | PASS total=0 |
| R-05 | 错误体系与单一处理原则 | design/02 | `core/error*` | GGO002 + 单测 | PASS total=0 |
| R-06 | 配置管理 | kit/config | `kit/config` | 9 测试 | PASS |
| R-07 | 可观测性（slog/AccessLog/OTel 导出点） | kit/obs | `kit/obs`, `core/middleware.go` | 8 测试 | PASS（本地）；OTel 实装证据仍缺 |
| R-08 | 限流/重试/熔断/超时 | kit/resilience | `kit/resilience` | 4 测试 | PASS |
| R-09 | 数据访问与事务 | kit/data | `kit/data`, `kit/data/sqltx` | 7 测试（SQLite） | PASS（SQLite）；非 SQLite 驱动见 07 |
| R-10 | 任务队列（OnStop 排空） | kit/jobs | `kit/jobs` | 10 测试 | PASS |
| R-11 | OpenAPI 3.1 与运行时一致性 | api-freeze | `core`+`cmd/ggo` 快照 | `cmd/ggo/mcp` 契约测试 | PASS（TestContractParity 等） |
| R-12 | CLI 命令/退出码/帮助 | agent-index | `cmd/ggo` | 10 测试 + 手跑 | PASS（version 0.1.0，rc=0） |
| R-13 | MCP 工具真实可运行 | harness-and-boundaries | `cmd/ggo/mcp` | stdio 握手 | PASS，5 工具（见缺陷 D-R3-06：文档写 4） |
| R-14 | Analyzer 七规则 | analyzer/rules.go | `analyzer` | 13 测试 + audit | PASS |
| R-15 | testkit | testkit | `testkit` | 13 测试 | PASS |
| R-16 | 示例 order/orderkit/ruoyi | roadmap | `examples/*` | 19/3/27 测试 | PASS |
| R-17 | 版本迁移与兼容 | roadmap-phase-5 | `examples/migration`, `apimigration` | 迁移测试 | PASS（`legacy` 包无独立测试，见缺陷登记说明） |
| R-18 | Phase 6 数据/韧性/任务 | roadmap-phase-6 | kit/* | 见 R-06..R-10 | PASS（本地） |
| R-19 | 生态兼容（第三方中间件） | ecosystem-reuse F | 仓库外 `ggo-compat/*` | 本轮真跑 | PASS 2/2 组件 |
| R-20 | 分布式五组 | distributed-ecosystem | 仓库外 `ggo-pilot-x04` | 本轮真跑 | PASS 5/5 组 ×3 |

## B. 业务行为矩阵（A2 七组）

| 组 | 通过条件 | 本轮实测 | 证据 |
|---|---|---|---|
| 内核与 HTTP | 正常/缺失/零值/非法/超限/取消/panic/停机逐例 | 全量 race 16 包 ok；core 67 测试 | evidence/r3-stage2-slow.txt |
| 权限与所有权 | 每轮 20/20，拒绝后订单不变 | 20 格 × 3 轮全过；变异探测恰 3 格失败 | r3-stage3-biz-3rounds.jsonl / -mutation-probe.txt |
| 状态/事务/并发 | 6/6 迁移；每轮 100 次竞争 | TestOrderTransitions、TestOrderCompetingWrites 各 ×3 全过 | 同上 |
| 配置/观测/鉴权 | 覆盖顺序、泄漏 0、边界错误只记一次 | kit/config、obs、auth 全过 | r3-stage2-slow.txt |
| 韧性/任务/存储 | 超时终止、队满可见、无无限重试 | kit/resilience、jobs 全过 | 同上 |
| 契约/CLI/Agent | 方法与完整路径集合相等 | TestContractParity 全过；MCP 5 工具握手成功 | r3-stage7-cli-mcp-probe.txt |
| 应用与迁移 | 旧客户端访问新服务、共存回读 | 迁移测试全过 | r3-stage2-slow.txt |

## C. 未登记入口 / 空实现 / 无断言测试

- 未登记入口：`ggo check --mode=audit` total=0（GGO004 覆盖 Get/Post/Put/Patch/Delete/Raw）。
- 空实现/TODO：Go 源码 TODO 命中 0（2 处为规则文本）。
- 无断言测试：本轮未做 AST 级全量断言扫描 → 该项 **UNKNOWN**（R1/R2 亦未提供机械证据）。
- 无独立测试的包 2 个：`examples/migration/legacy`、`kit/data/sqltx`。二者由上层测试间接覆盖，但按验收规则不得计为「已覆盖」，登记为缺口。

## D. 分母边界

37 项 DONE 的逐项证据在 `docs/agent-queue.md` 交接记录中；本轮抽查复核了其可复现命令（构建、测试、基准、audit、MCP、发布校验），未逐条重跑每个历史交接里的临时脚本（多数路径在 /tmp，已不存在）。这一点限制 A 的「完整率 100%」强度：**框架层 PASS，企业业务层不适用**。
