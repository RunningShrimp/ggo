# gGo v0.5 / v1.0 SDD（规格驱动开发）文档体系索引

本目录将 [gGo v0.5 全面批判性审查报告](../archive/architecture-review-v0.5.md) 转化为可执行、可测试、可机械验证的规格与实施计划。

## 1. 文档拓扑

```mermaid
flowchart TD
    R["docs/archive/architecture-review-v0.5.md<br/>审查总账与问题基线"] --> C["docs/sdd/constitution.md<br/>架构宪法 (P1-P9 / 多模块 / SLOC 天花板)"]
    C --> S1["docs/sdd/01-core-host-and-spi-spec.md<br/>core/host, contract, spi, httpx"]
    C --> S2["docs/sdd/02-kit-contrib-and-ecosystem-spec.md<br/>kit/*, contrib/*, Nacos/Java, SDK, Clean Arch"]
    C --> S3["docs/sdd/03-harness-security-and-eval-spec.md<br/>analyzer, cmd/ggo, testkit, 安全/性能/AI 门禁"]
    S1 --> P["docs/sdd/04-implementation-plan.md<br/>分阶段实施计划 (T0.1 - T2.5)"]
    S2 --> P
    S3 --> P
```

| 文档 | 职责 | 需求编号范围 |
|---|---|---|
| [constitution.md](constitution.md) | 9 条不可违背工程铁律、Multi-Module `go.work` 依赖拓扑、逐包 LOC 硬预算与明确不做清单 | `P1`–`P9` |
| [01-core-host-and-spi-spec.md](01-core-host-and-spi-spec.md) | `core/host` 6 阶段生命周期与探针、`core/contract` 不可变错误与主体、`core/spi` 纯标准库端口、`core/httpx` 安全绑定校验与管线 | `REQ-CORE-001`–`REQ-CORE-030` |
| [02-kit-contrib-and-ecosystem-spec.md](02-kit-contrib-and-ecosystem-spec.md) | 精简 `kit/*`（v0.6 历史基线 ≤2,300 行；A-4 现行 ≤4,500 行）、独立 `contrib/*`、Java/Nacos 互通、企业内部 SDK `Extension/Bundle`、单体→微服务参考样板 | `REQ-KIT-001`–`REQ-ECO-020` |
| [03-harness-security-and-eval-spec.md](03-harness-security-and-eval-spec.md) | `analyzer`（A-4 ≤1,950 行）与 `GGO001`–`GGO014`、`cmd/ggo`（A-4 ≤4,000 行）与官方 MCP、`testkit`（A-4 ≤1,150 行）、安全/供应链/基准/AI 正 ROI 门禁 | `REQ-HAR-001`–`REQ-SEC-015` |
| [04-implementation-plan.md](04-implementation-plan.md) | 面向执行代理/工程师的 3 阶段 18 任务 TDD 实施计划、接口契约、Review Focus 与逐任务 LOC 追踪表 | `T0.1`–`T2.5` |

## 2. 强制 SDD 执行协议

1. **需求溯源**：每一次代码提交或 PR 必须引用至少一个 `REQ-*` 编号与一个 `T*.*` 任务编号；未落在规格内的扩展须先更新规格并核对 `constitution.md`。
2. **先红后绿 TDD**：每个任务必须先编写能复现缺陷或契约的失败测试，确认失败原因准确后再做最小实现。
3. **宪法硬约束不可绕过**：不得突破 `go.work` 依赖隔离方向、不得新增未经批准的第三方依赖进 `core/` 或 `kit/`、不得突破逐包 SLOC 天花板（修订案 A-5：`core ≤ 4,000`、`kit ≤ 5,000`、`analyzer ≤ 3,100`、`cmd/ggo ≤ 3,700`、`testkit ≤ 2,400`，五模块合计 **≤ 18,200** SLOC；`v0.6-rc` 阶段历史基线为 `≤ 8,050` 物理行，实测 `7,969` 行）。
4. **文档即代码同步**：任何公开 API、标签语法、CLI 子命令、退出码或 OpenAPI 行为变更，必须在同一变更集中同步更新对应 SDD 规格与可编译示例测试。
5. **诚实门禁**：只有本会话新鲜运行的全量命令全部退出 0 且满足对应验收条件，才能将任务或里程碑标记为完成。

## 3. 三阶段里程碑与总验收门禁

| 阶段 | 名称 | 对应任务 | 核心目标 | 放行硬门禁 |
|---|---|---|---|---|
| **Stage 0** | P0 紧急止血 | `T0.1`–`T0.6` | 在不破坏既有包路径的前提下消灭全部 SIGSEGV/OOB、RCE、任意文件覆写、垂直提权、JWKS DDoS、非法 Prometheus 语法与停机队列竞态 | 全量回归单测 + `-race` 通过；`check_vuln.sh` 覆盖 `./...` 与示例二进制；`bench_test.go` 修复 Header 重置 |
| **Stage 1** | v0.5 激进重组与减半 | `T1.1`–`T1.7` | 完成 Multi-Module `go.work` 拆分、`core/{host,contract,spi,httpx}` 四包重组、精简 `kit/*`、瘦身 `analyzer/` 与 `testkit/`、文档归档收敛 | 独立空模块 `go get .../core` 的 `go list -m all` 含 **0 外部模块**；框架非测试 Go **≤8,050 行**（实测 `7,969` 行）；全模块门禁 + `golangci-lint` v2 通过 |
| **Stage 2** | v0.6 生态、样板与 AI 正 ROI | `T2.1`–`T2.5` | 交付 `contrib/*`（含 Nacos/OTel/Prom/OIDC/gRPC/pgx/NATS/Redis/OpenAPI）、重构 `examples/order` 双装配与治理 `examples/ruoyi`、补齐 `cmd/ggo` 生产力与官方 MCP | 真实 Nacos + Java Spring Cloud 双向互通/摘流演练通过；`evals/tasks_v2.json` 达成正 ROI（`pass@1` 增益 `>= +0.05`）；基准回归 `<10%` |

## 4. v1.0 → v2.0 演进规格（SDD v2）

面向企业级大规模应用与分布式微服务的下一代演进规划见 [v1.0 → v2.0 战略演进路线图](../roadmap-v1-to-v2.md)，分阶段详细设计与权威跨阶段符号注册表见 [SDD v2 索引](v2/README.md)：

- [Stage 0：SPI 跨传输解耦、5 大缺陷修复、Tier-1 插槽与 `spitest` TCK（`v1.0.0`）](v2/stage-0-spi-and-pre-v1-fixes.md)
- [Stage 1：ConnectRPC、高杠杆生态桥、`kit/client`、`kit/defaults` 与 `ggo add`（`v1.1–v1.2`）](v2/stage-1-middleware-and-client-governance.md)
- [Stage 2：分布式数据一致性、`GGO010`–`GGO014` 与多服务 Harness（`v1.3–v1.5`）](v2/stage-2-distributed-data-and-fleet-harness.md)
- [Stage 3：`ggo dev`、运行时 MCP 闭环、Agentic SSOT 与 Eval v3（`v2.0`）](v2/stage-3-ai-native-closed-loop.md)
