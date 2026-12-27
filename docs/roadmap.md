# gGo 分阶段实施路线图与验收标准

> [!NOTE]
> 本文记录的是早期 Phase 0–4 MVP 历史基线。当前 `v1.0 → v2.0` 企业级与分布式微服务演进规划请见 [v1.0 → v2.0 架构演进路线图](roadmap-v1-to-v2.md) 与 [SDD 规格体系](sdd/README.md)（含 [SDD v2 Stage 0–3 设计](sdd/v2/README.md)）。

- 状态：Draft v1.0（历史 MVP 基线）
- 演进原则：小步闭环、先内核与门禁后全家桶、每个阶段均以自动化测试与基准门禁作为完成标准（DoD）。

---

## Phase 0：仓库基础设施初始化（Bootstrap）

### 交付物
- `go.mod`（设定 `go 1.24` 最低版本，模块路径可配置）
- `Makefile`（统一封装 `test`、`test-race`、`vet`、`lint`、`bench`、`check`）
- `.golangci.yml`（启用高信号静态规则，禁止过约束噪音）
- `.gitignore` 与基础 GitHub Actions CI 工作流（运行 `go test -race ./...` 与 `go vet ./...`）

### 验收标准（DoD）
- `make test-race` 与 `make vet` 在干净环境下直接通过。

---

## Phase 1：微内核 `core` + 内存测试底座 `testkit`（MVP）

### 交付物
- `core/app.go`：`NewApp`、返回 `error` 的 Functional Options、`Module`/`Starter`/`Stopper`/`HealthChecker` 生命周期 DAG 与逆序优雅停机。
- `core/router.go`：基于 Go 1.22+ `http.ServeMux` 的泛型契约路由（`Get`/`Post`/`Put`/`Patch`/`Delete`/`Raw`/`Group`）、`EndpointMeta` 注册表。
- `core/binder.go`：启动期预编译 `bindPlan`（`path`、`query`、`header`、`json`、`default` 与核心 `validate` 规则），热路径零反射扫描。
- `core/error.go`：结构化 `core.Error`、`ErrorKind`（从 1 开始枚举）、标准 JSON 错误编码器与单次日志处理收口。
- `core/context.go`：`sync.Pool` 复用的请求上下文与 `Principal` 抽象。
- `testkit/`：`NewApp`、流式 `RequestBuilder`、身份模拟与响应/错误码/JSONPath 断言器。
- `examples/order/`：完整垂直切片参考示例，含单元测试、权限边界测试与并发竞态测试。

### 验收标准（DoD）
- `core/` 零第三方依赖（`go list -f '{{.Imports}}' ./core/...` 仅含标准库与内部包）。
- `go test -race -cover ./...` 全绿，核心包覆盖率 `>= 85%`。
- 静态路由基准测试满足 `docs/core-api-spec.md` 第 4 节预算目标。

---

## Phase 2：架构门禁 `analyzer` + 无头工具链 `cmd/ggo`

### 交付物
- `analyzer/`：基于 `go/analysis` 实现 9 条规则（`GGO001`–`GGO009`；V-1/V-2 裁决后新增 `GGO008`/`GGO009`），支持 `--mode diff` / `--mode audit`、`.ggo-baseline.json` 历史基线机制以及“报错即 Prompt”的 JSON 诊断格式。
- `cmd/ggo/`：
  - `ggo check [--mode=diff|audit] [--format=json]`（内环秒级门禁，确定性退出码 `0/1/2/3`）
  - `ggo map --compact`（基于 Go AST 生成低 Token 模块与路由契约拓扑）
  - `ggo docs llms`（从 `EndpointMeta` 自动导出 OpenAPI 3.1、`llms.txt`、`llms-full.txt`）
  - `ggo new` 与 `ggo gen module`（垂直切片脚手架生成，自动带 `<3000` 字符 `AGENTS.md`）

### 验收标准（DoD）
- 使用 `analysistest` 为 `GGO001`–`GGO009` 全部编写正反例夹具测试。
- 在 `examples/order/` 上运行 `ggo check --mode=audit --format=json` 退出码为 `0`；故意制造越权路由或跨模块穿透导入时，准确拦截并输出可操作 `suggested_fix`。
- `ggo docs llms` 生成的 `llms.txt` 体积 `< 4KB` 且与代码路由 100% 同步。

---

## Phase 3：企业级第一方标准件 `kit/*`

### 交付物
- `kit/config`：泛型强类型配置加载、YAML/Env 覆盖、启动校验与 `secret` 脱敏。
- `kit/obs`：`log/slog` JSON 管道、OpenTelemetry Trace/Metrics 接入、Prometheus Histogram（低基数路由模板标签 + Exemplar）、`/healthz` `/readyz` `/metrics` 与受保护的 `pprof` 开关。
- `kit/resilience`：`Recover`、`Timeout` 预算透传、`MaxInFlight`、`RateLimit` 与 `CircuitBreaker`。
- `kit/auth`：JWT/APIKey 认证适配器与 RBAC 策略验证器（对接 `core.AuthVerifier`）。
- `kit/data`：`TxManager` 事务上下文抽象 + `database/sql`/`sqlc`/`GORM` 轻量适配器 + 有界连接池强制校验。
- `kit/jobs`：异步任务队列与定时调度器抽象（内存实现 + Redis 驱动接口）。

### 验收标准（DoD）
- 每个 `kit/*` 子包均可独立引入，互不产生强耦合。
- 端到端压测与 `-race` 并发测试下无 Goroutine 泄漏（配合 `goleak` 验证）。
- 优雅停机测试验证在途请求完整排空且未触发 5xx 断连。

---

## Phase 4：Agent 深度集成（`ggo mcp`）与量化评测基准

### 交付物
- `cmd/ggo/mcp`：轻量 stdio MCP Server，暴露 `ggo_project_map`、`ggo_endpoint_inspect`、`ggo_check_diff`、`ggo_run_behavior_test`。
- `evals/`（基于 `eval-harness` 思路）：构建 10–20 个典型企业变更任务（新增接口、跨模块调用、权限修复、并发竞态修复），对照测试开启/关闭 `gGo Harness` 时的 Pass@1、Token 消耗与验证税变化。
- 完整生产级示例项目与 `benchstat` CI 性能回归流水线。

### 验收标准（DoD）
- `ggo mcp` 通过标准 MCP 工具调用联调，所有输出具备 Token 上限截断与确定性 Schema。
- 对照评测报告产出明确的 6 维工程指标基线数据。
