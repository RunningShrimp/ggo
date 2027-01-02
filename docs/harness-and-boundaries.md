# gGo AI 友好型 Harness 与架构边界门禁规范

- 状态：Draft v1.0
- 理论依据：`AI友好型开发框架特征.md`（`Agent = Model + Harness`、ACI/AX、棘轮机制与验证税前置）
- 目标：将原本依赖人类代码审查的“验证税（Verification Tax）”前置为秒级可执行的确定性机器门禁，使人类与 AI Agent 均能低成本、低返工地高频迭代企业级 Go 代码。

---

## 1. 为什么必须内置 Harness

行业基准实证表明：
1. **概率联乘衰减**：多步自主开发链路中，单步 95% 准确率连续执行 20 步后整体成功率仅约 36%。高可靠交付必须依靠每一步的即时校验与快速自愈，而非指望模型单次零失误。
2. **失败集中在行为与契约层**：类型错误仅消耗编码 Agent 不到 1% 的时间，绝大部分生产缺陷源于行为逻辑遗漏、接口契约破坏、权限漏控、并发竞态与跨模块隐式耦合。
3. **Go 跨文件补丁痛点**：缺少显式模块地图、零配置内存测试环境和统一静态门禁时，AI 在 Go 大仓中极易出现跨文件遗漏或破坏既有边界。

因此，`gGo` 将 `testkit`、`analyzer`、`cmd/ggo`（Headless CLI + MCP）作为框架一等公民（Layer 2）。

---

## 2. `ggo/testkit`：零配置内存行为测试底座

`testkit` 直接包装 `core/httpx.Server`（实现了 `http.Handler`），无需监听真实端口、无需拉起外部 Docker 容器即可在毫秒级完成完整 HTTP → 鉴权 → 绑定校验 → 业务逻辑 → 错误映射的端到端行为测试。

### 核心能力

```go
package testkit

type TestApp struct {
	Server *httpx.Server
	/* ... */
}

func NewApp(t testing.TB, register func(*httpx.Server)) *TestApp
func NewAppWithOptions(t testing.TB, register func(*httpx.Server), opts ...httpx.Option) *TestApp

// 流式请求构造器（内置鉴权身份模拟，无需伪造 JWT 字符串）
func (a *TestApp) Get(path string) *RequestBuilder
func (a *TestApp) Post(path string) *RequestBuilder
func (a *TestApp) Put(path string) *RequestBuilder
func (a *TestApp) Patch(path string) *RequestBuilder
func (a *TestApp) Delete(path string) *RequestBuilder

// 身份、时钟与并发辅助
func (r *RequestBuilder) AsUser(userID string, perms ...string) *RequestBuilder
func (r *RequestBuilder) Anonymous() *RequestBuilder
func (r *RequestBuilder) Header(k, v string) *RequestBuilder
func (r *RequestBuilder) JSON(body any) *RequestBuilder
func (r *RequestBuilder) Do() *ResponseAssertion

// 契约与错误断言
func (res *ResponseAssertion) AssertStatus(code int) *ResponseAssertion
func (res *ResponseAssertion) AssertErrorCode(code string) *ResponseAssertion
func (res *ResponseAssertion) AssertJSONPath(path string, want any) *ResponseAssertion
func (res *ResponseAssertion) Decode(target any) *ResponseAssertion
```

关键特性：
- **零外部依赖起步**：配合 `kit/data` 的内存/SQLite 事务回滚沙箱与 Fake Clock，每条测试用例默认毫秒级独立执行，支持 `t.Parallel()` 并发测试与 `-race` 竞态检测。
- **契约自动校验**：测试执行时可选开启 Schema 校验，确保实际响应体与端点注册的 `Resp` 类型及 `Errors(...)` 声明 100% 一致，防止契约漂移。

---

## 3. `ggo/analyzer`：确定性架构边界与安全门禁

基于 Go 官方 `golang.org/x/tools/go/analysis` 实现，直接解析源码 AST 与类型信息，**拒绝将可机械化校验的规则只停留在自然语言文档中**。

### 3.1 受保护边界与内置规则集（内置 14 条高信号规则：`GGO001`–`GGO014`）

| 规则 ID | 检查对象 | 阻断条件 | 防范的失效模式 |
| :--- | :--- | :--- | :--- |
| `GGO001` | 模块导入边界 | `internal/modules/<A>` 直接导入 `internal/modules/<B>` 的非契约实现包，或 `domain`/`app` 引入 `contrib/` | 跨模块耦合、架构腐化、AI 随意绕过接口直连内部仓储 |
| `GGO002` | 错误单次处理规则 | 同一 `if err != nil` 分支中既调用 `slog.Error*` 又返回该 `err` | 错误日志在调用链中被重复打印 N 次 |
| `GGO003` | 禁用 `init()` 与可变包级依赖 | 仓库生产与测试代码中声明 `func init()` 或包级 `*sql.DB` / `*http.Client` / 可变 `map` 全局状态（合法例外须 `// ggo:allow GGO003`；当前 `GGO003` 仅 `kit/data/data_test.go:32`，全仓库生产代码现有 18 处正当豁免：`core/httpx/bind.go` ×13 `GGO009` 受控偏移计划、`kit/client/propagator.go` ×3 `GGO005` nil-ctx 回退、`contrib/obs/prom/prom.go` ×2 `GGO007` `maxRoutes`+`OVERFLOW` 有界路由标签） | 隐式初始化顺序陷阱、测试污染、不可替换依赖 |
| `GGO004` | 路由鉴权显式性 | 注册 `httpx.Get/Post/Put/Patch/Delete/Raw` 或 `Mount` 时未显式传入 `Public()`、`RequireAuth()` 或 `RequirePerm(...)` | 重构或新增接口遗漏鉴权导致越权漏洞 |
| `GGO005` | Context 断链检测 | 在携带 `ctx context.Context` 参数的函数内部重新调用 `context.Background()`/`context.TODO()` 传入下游 I/O | 超时失效、Trace 断链、优雅停机无法取消在途任务 |
| `GGO006` | 外部调用超时约束 | 创建 `&http.Client{}` 未设置 `Timeout` 或未配置 `Transport.ResponseHeaderTimeout` | 慢下游耗尽 Goroutine 与连接池导致雪崩 |
| `GGO007` | 高基数指标标签检查 | 在 Prometheus/OTel 指标标签中传入疑似动态 ID（如 `r.URL.Path`、`userID`、`orderID`）；Case C 识别有界 map 基数上限保护（如 `boundRoute`） | 指标基数爆炸打垮监控存储 |
| `GGO008` | 构造器选项形态（V-1） | 导出的 `New*`/`Open*`/`Build*` 构造器返回 `error`，但参数不是「可选前导 `context.Context` + `opts ...Option`」函数选项形态，或末返回值不是 `error`（`ggo:allow GGO008` 行注释豁免） | 构造期校验散落为位置参数或配置结构，调用方无法扩展且校验失败未统一走 `error` |
| `GGO009` | 请求热路径反射（V-2） | `core/` 非测试文件中，函数字面量内或请求热路径函数（名称表或含 `*http.Request`/`http.ResponseWriter` 参数）内的 `reflect` 或 `unsafe` API 调用（启动期计划编译函数放行；仅 `core/httpx/bind.go` 受控偏移计划使用 `// ggo:allow GGO009` 豁免） | 请求期反射导致热路径分配与慢路径，绑定/校验计划未在启动期编译 |
| `GGO010` | 跨传输鉴权显式性 | gRPC、Connect 或 MQ 处理器注册未声明显式鉴权策略（`WithMethodPolicy` / `Public` / `RequireAuth` / `RequirePerm`） | 非 HTTP 入口遗漏鉴权导致越权访问 |
| `GGO011` | 事务内出站调用 | 在 `WithinTx` 回调（含辅助函数）内发起 HTTP/gRPC/Connect 网络调用 | 慢下游长持数据库锁拖垮连接池 |
| `GGO012` | 双写检测 | 同一函数内同时执行数据库写操作与 `spi.Publisher.Publish` | DB 与消息队列状态不一致、消息丢失或幽灵消息 |
| `GGO013` | 裸协程与池化上下文逃逸 | 未使用 `WaitGroup.Go`/`errgroup.Group.Go` 与 `recover()` 保护裸 `go`，或在协程中捕获 `http.ResponseWriter`/`*http.Request` | 协程泄漏、未捕获 panic 崩溃与数据竞态 |
| `GGO014` | OTel 高基数属性 | 在 OTel Meter 调用上使用动态变量、ID 或原始路径作为指标属性 | 遥测指标高基数爆炸 |

### 3.2 Diff 模式 vs Audit 模式与历史基线治理

参考仓库契约与边界治理最佳实践，防止存量项目引入门禁后因历史债导致永久报红：
- **`--mode diff`（默认内环 & PR 门禁）**：仅对 `git diff` 变更文件与新增代码执行阻断检查，确保**零新增架构漂移（Freeze New Violations First）**。
- **`--mode audit`（周期巡检 & 质量报告）**：扫描全仓库并输出按模块汇总的债务快照报告。
- **Baseline / Allowlist 策略**：存量违规可显式登记到 `.ggo-baseline.json`（每条记录必须包含 `file`、`rule`、`owner`、`reason` 与 `expires_at`），禁止静默忽略；基线只允许缩减（棘轮机制），新增违规直接失败。

### 3.3 “报错即 Prompt”的诊断输出结构

所有静态检查失败、构建失败与测试失败，均输出机器可解析且自带修复指向的结构化诊断，促成 Agent 单轮自愈：

```json
{
  "tool": "ggo-analyzer",
  "mode": "diff",
  "passed": false,
  "violations": [
    {
      "rule": "GGO004",
      "severity": "error",
      "path": "internal/modules/order/module.go",
      "line": 24,
      "column": 2,
      "reason": "endpoint POST /v1/orders has no explicit auth policy option",
      "context": "httpx.Post(srv, \"/v1/orders\", m.createOrder, httpx.WithSummary(\"create order\"))",
      "suggested_fix": "Add httpx.RequirePerm(\"order:create\"), httpx.RequireAuth(), or httpx.Public() to endpoint options."
    }
  ]
}
```

---

## 4. `cmd/ggo`：面向 Agent 的双接口设计（Headless CLI + MCP）

### 4.1 Headless CLI 契约

`cmd/ggo` 严格遵循非交互式无头设计：
- **零交互阻塞**：绝不在终端等待用户输入确认或密码；缺失必需参数直接报错并退出。
- **双输出格式**：默认人类可读精简文本，传入 `--format=json` 输出严格 JSON Schema，供 CI 与 Agent 直接解析。
- **定量截断防上下文溢出**：检索与报错列表默认限制返回前 50 条并附带总计与缩窄查询建议，防止全量输出撑爆上下文窗口。
- **确定性退出码**：
  - `0`：全部通过
  - `1`：代码编译、测试或架构门禁失败（可自愈错误）
  - `2`：参数错误或配置非法（调用方式错误）
  - `3`：环境/外部依赖不可用（基础设施异常，需升级人工介入）

核心子命令一览：

| 命令 | 作用 | 典型耗时目标 |
| :--- | :--- | :--- |
| `ggo check [--mode=diff\|audit] [--workspace] [--format=json]` | 静态架构门禁：执行 `analyzer` 规则（`GGO001`–`GGO014`）与基线核验；不自动运行 `go test -race` | `< 3s`（增量内环） |
| `ggo map [--workspace] [--module=order] [--format=json\|md]` | 基于 AST 导出低 Token 体积的模块拓扑、路由契约、权限表与错误码清单 | `< 500ms` |
| `ggo docs --snapshot=FILE --out=DIR` | 从 OpenAPI 快照生成 `openapi.json`、`llms.txt`、`llms-full.txt` 与按模块分片的 `llms/*.txt` | `< 1s` |
| `ggo new <app-name>` | 按垂直切片模板初始化企业级应用（自动生成 `AGENTS.md` 与 `Makefile`） | `< 500ms` |
| `ggo add <contrib>` | 按 `contrib/CATALOG.md` 将独立适配器接入目标项目（`--root=DIR`、`--dry-run`） | `< 500ms` |
| `ggo gen adapter <port> <name>` | 生成符合 `spi` 契约与 `spitest` 的独立适配器骨架 | `< 300ms` |
| `ggo gen module <name>` | 生成标准垂直切片骨架（`internal/modules/<name>/{contract/contract.go,domain/<name>.go,app/service.go,adapter/sqlrepo/repo.go,adapter/httpx/routes.go,adapter/httpx/routes_test.go}`） | `< 300ms` |
| `ggo mcp --root .` | 启动官方 `modelcontextprotocol/go-sdk` stdio MCP Server（6 工具） | 常驻轻量进程 |

### 4.2 内置 MCP Server 工具清单（`ggo mcp`）

为避免 Agent 在大仓中依赖盲目 `grep` 翻页导致上下文塌陷，`ggo mcp` 暴露 6 个最小高信噪比工具：
1. `ggo_check`：运行 `analyzer` 静态门禁（`mode`: `diff`|`audit`，可选 `base`）。
2. `ggo_map`：基于 AST/types 导出路由、鉴权、错误与模块依赖图（可选 `module`、`snapshot`）。
3. `ggo_delta`：在受限根目录内执行双向 OpenAPI 3.1.0 契约 diff（`old`、`new`）。
4. `ggo_run_behavior_test`：执行 `go test -race -count=1 <target>` 并折叠无关输出。
5. `ggo_contract_snapshot`：读取受限根目录内的 OpenAPI 3.1.0 快照文件。
6. `ggo_smoke_call`：调用本地回环开发服务，返回 `trace_id`、`status`、`latency_ms`、`content_type`、`body_preview`、`contract_issues` 与 `truncated`。

### 4.3 零幻觉文档发现协议（AX Discovery）

基于 `gGo` 构建的框架自身与业务服务均默认支持：
- `llms.txt`（精简导航，`< 4KB`）：列出模块清单、核心约定与关键文件指针。
- `llms-full.txt`（全量去噪纯文本 API 参考）与 `llms/*.txt` 分片：由 OpenAPI 快照直接生成，与当前 API 契约同步，消除模型训练截断期造成的 API 幻觉。

---

## 5. 三层反馈闭环与六维度量体系

### 5.1 三层反馈闭环（Three-Loop Ratchet）

1. **内环（Inner Loop，秒级）**：编码/AI 修改文件后立即运行 `ggo check --mode=diff --format=json`；未通过则直接依据 `suggested_fix` 与失败测试断言在单轮内自愈，不打扰人类。
2. **外环（Outer Loop，PR 合并边界）**：CI 执行全量 `go test -race ./...`、`ggo check --mode=audit`、`golangci-lint`、安全扫描（`govulncheck`）与性能基准 `benchstat` 回归对比。GitHub Actions 不可用时，`bash scripts/ci_local.sh` 是同等强度的本地外环入口（宿主直跑；容器演练统一用 podman）。
3. **元环（Meta Loop，周级演进）**：复盘人类在 PR Review 中反复指出的缺陷类型，**优先编写一条新的 `ggo/analyzer` 规则或 `testkit` 断言，而不是往 `AGENTS.md` 追加冗长自然语言**；同时监控规则误报率防止过约束。

### 5.2 六项核心工程度量指标

团队在研发与推广 `gGo` 时，以如下 6 项量化指标评估框架对人机协同效能的真实收益：

| 指标 | 定义 | 采集来源 |
| :--- | :--- | :--- |
| **任务解决率（Task Resolution Rate）** | 提交变更经全套自动化门禁（编译+边界+行为测试）一次通过的比例 | CI 流水线统计 |
| **首次通过率（Pass@1）** | 无需人类额外提示或多次返工即通过 `ggo check` 的任务占比 | 基准任务集评测 |
| **代码翻修率（Code Churn Rate）** | 合入后 14 天内被回滚或重写的 AI/人工代码占比 | Git 提交历史分析 |
| **验证税（Verification Tax）** | PR 首次提交到获批合并的人工审查耗时 | PR 生命周期指标 |
| **底座约束效应（Harness Constraint Effect）** | 固定底层模型，开启 `ggo/analyzer + testkit + ggo map` 前后任务解决率与 Token 消耗净变化 | 对照评测集（参考 `eval-harness`） |
| **缺陷逃逸率（Defect Escape Rate）** | 绕过所有自动门禁流入生产环境的缺陷占比 | 线上故障归因统计 |
