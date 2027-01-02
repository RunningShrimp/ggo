# gGo 架构设计主文档

- 本文记录设计目标与当前 9 模块微内核架构（历史审查见 [archive/architecture-review-v0.4.md](archive/architecture-review-v0.4.md)、[archive/architecture-review-v0.5.md](archive/architecture-review-v0.5.md)，近期审查见 [architecture-review-v1.6.0.md](architecture-review-v1.6.0.md)）。
- Go 版本以各模块 `go.mod` 与 [go.work](../go.work) 为准。当前最低 1.26.0，推荐工具链 1.27.5。
- 适用范围：企业级 Web API、微服务、内部中台服务与 AI Agent 协同高频迭代工程

---

## 1. 背景与定位

### 1.1 取舍

gGo 以标准 HTTP 服务和类型化契约为中心。已有路由器的项目可以复用 `http.Handler`，需要服务发现或多协议传输时由应用按需引入独立 `contrib/*` 模块。选型时先检查团队真正要维护的依赖、生成物和故障恢复流程。对标框架与验证方法见[历史工程审查](archive/architecture-review-v0.4.md)。

### 1.2 AI 时代的新约束

依据 AI 友好型开发框架的实证规律（`Agent = Model + Harness`）：
1. **验证税前置**：连续 20 步即便单步准确率 95%，联合无错概率也仅约 36%。高可靠交付不能靠自然语言提示词约束，而必须依靠框架内置的确定性静态门禁与高速行为测试闭环。
2. **行为与契约优于冗余注解**：实证显示类型错误仅占 Agent 耗时不到 1%，真实失败主要集中在行为逻辑、接口契约破坏、并发竞态与权限漏控；同时 Go 在跨文件补丁任务中对显式模块边界和零配置集成测试高度敏感。
3. **单一事实来源（SSOT）与低魔法**：一份强类型代码同时驱动运行时校验、OpenAPI 3.1、MCP 能力与 `llms.txt` 机器文档；禁止隐式 `init()`、全局可变状态与黑盒反射容器。

### 1.3 gGo 核心定位

`gGo` 定位为 **AI 原生、企业级、极简 Idiomatic Go 应用框架**：
- **对人类工程师（DX）**：100% 遵循标准库与 Go 惯用法，读 3 个文件即可理解完整请求链路，写业务像 FastAPI/Laravel 一样顺手且无样板噪音。
- **对 AI Agent（AX/ACI）**：垂直切片局部聚合、显式边界门禁、毫秒级内存行为测试、Headless CLI + MCP 双接口、带修复建议的结构化报错。
- **对企业生产（Production-Ready）**：热路径零反射、全链路资源有界、默认可观测、优雅停机、安全默认开启。

---

## 2. 顶层分层架构

`gGo` 采用 **9 模块 `go.work` 单向隔离架构（`core` 微内核 + `kit` 标准件 + 3 个独立 `contrib` 适配器模块 + 旁路 Harness + 单一 `examples` 模块）**：

```text
+-------------------------------------------------------------------------+
|                        Business Application                             |
|   cmd/server/main.go   |   internal/modules/{order,user,...} (垂直切片)  |
+------------------------------------+------------------------------------+
                                     |
          +--------------------------+--------------------------+
          v                          v                          v
+--------------------+    +--------------------+    +--------------------+
|  Layer 2: harness  |    |   Layer 1: kit     |    |   Layer 0: core    |
|  (开发/测试/Agent)  |    | (9 个标准件按需用) |    | (4 子包, 零外依)   |
+--------------------+    +--------------------+    +--------------------+
| - testkit/spitest  |    | - kit/config       |    | - core/contract    |
| - analyzer (001-14)|    | - kit/obs, openapi |    | - core/spi         |
| - cmd/ggo (CLI/MCP)|    | - kit/resilience   |    | - core/host        |
| - docs (OpenAPI/   |    | - kit/auth         |    | - core/httpx       |
|   llms.txt)        |    | - kit/data, outbox |    | (unsafe 限 bind.go)|
|                    |    | - kit/client, jobs |    |                    |
+---------+----------+    +---------+----------+    +---------+----------+
          |                         |                         |
          +------------+------------+                         |
                       v                                      v
            [仅依赖 core + stdlib]                  [100% Go 标准库]

    可选第三方适配器：contrib、contrib/obs、contrib/nacos（3 个独立 go.mod）
```

### 分层依赖铁律

1. **`core` 零第三方强依赖**：只依赖 Go 标准库（`net/http`、`context`、`log/slog`、`errors`、`encoding/json`、`reflect` 仅限启动期）。任何时候业务方都可以只引入 `core` 运行。
2. **`kit/*` 彼此解耦**：每个 `kit` 子包仅依赖 `core` 接口与标准库，不强制捆绑其他 `kit` 包，支持独立版本演进或由企业自有实现替换。
3. **`harness` 零运行时侵入**：`testkit`、`analyzer`、`cmd/ggo` 仅在开发、测试、CI 与 Agent 协作期运行，不给生产二进制增加运行时开销或攻击面。
4. **业务领域纯洁性**：应用层 `service.go`（Domain/UseCase）不直接依赖 `net/http` 与具体数据库驱动，只依赖 `context.Context`、`ggo.Error` 语义与局部定义的 Port 接口。

---

## 3. 企业级质量属性设计

### 3.1 极简风格与可读性

**每一行代码都是负担。** 每次变更先说明需要守住的业务行为，再依次尝试删除无用路径、复用标准库、组合已有实现。两个调用方需要同时修改同一条业务规则时，让规则只有一个归属。只是长得像的流程可以分开演进。

评审要能回答三个问题。删掉这段代码会破坏哪个可复现的行为？谁负责它的初始化、失败处理和释放？新增抽象后，下一次同类变更能少改哪些地方？同时核算生产代码、测试、生成物和转移到业务方的维护成本。禁止用删断言、压缩排版或挪目录换行数。

- **Functional Options 返回 `error`**：所有核心构造函数采用 `NewApp(opts ...Option) (*App, error)`，在构造期捕获非法配置而非推迟到运行期。
- **禁用 `init()` 与可变全局变量**：所有依赖通过构造函数显式传入，彻底消除文件字母序初始化陷阱与测试互相污染。
- **枚举从 1 开始**：所有框架状态/策略枚举将 `0` 保留为 `Unknown/Unset`，使非法零值在启动期即刻暴露。
- **单一方式原则（One Obvious Way）**：路由注册、参数绑定、错误返回、权限声明均只提供唯一官方范式，降低团队风格分歧与 AI 生成熵。

### 3.2 可扩展性与可维护性
- **标准 `http.Handler` 全兼容**：中间件签名兼容 `func(http.Handler) http.Handler` 与 `ggo.Middleware`，可直接接入社区成熟的 CORS、OTel、压缩与安全中间件。
- **显式 `host.Component` / `host.Transport` 扩展点**：组件实现 `host.Component`（按需实现 `host.Starter`/`host.Stopper`/`host.HealthChecker`），网络/后台入口实现 `host.Transport`；`core/host` 按注册顺序启动并按逆序优雅关闭。
- **架构防腐化（`ggo/analyzer`）**：将目录所有权与依赖方向转化为 `go/analysis` 机械检查，从根源遏制跨模块穿透调用、循环依赖与上帝包膨胀。

### 3.3 高性能设计
- **路由层零重造**：直接复用 Go 1.22+ 标准 `http.ServeMux`（内核已支持 `METHOD /path/{id}` 高效前缀匹配），避免维护高风险自研 HTTP 协议栈（如 `fasthttp` 带来的生态割裂与非标准语义）。
- **启动期预编译执行计划（Startup Plan Compilation）**：在 `Routes()` 注册阶段完成请求结构体的 Tag 解析、字段偏移索引与校验规则编译，生成强类型绑定闭环；**请求热路径避免反复反射遍历与 `reflect.DeepEqual`**。
- **低分配与零拷贝优先**：
  - `core/httpx` 为各泛型路由使用类型化 `reqPool`（`sync.Pool` 复用 `reqBox[Req]`）减少热路径请求结构体分配；
  - 内部 I/O 与路由日志优先使用 `[]byte` 与 `slog.LogAttrs` 避免不必要装箱与字符串分配；
  - 针对大载荷传输支持流式 `io.Reader`/`io.Writer` 与 Go 1.23+ 迭代器直通，防止 OOM。
- **容器与 GC 友好**：内置 `GOMEMLIMIT` 与有界并发提示，要求所有连接池、队列与缓存必须配置上限（Limit Everything）；性能回归由 `go test -bench` + `benchstat` 在 CI 门禁守护。

### 3.4 鲁棒性与稳定性
- **错误单次处理原则（Single Handling Rule）**：严格要求每一层对 `error` 要么添加上下文包装后返回（`fmt.Errorf("...: %w", err)`），要么在最顶层统一记录日志并转化为 HTTP 响应，**严禁既记日志又返回**导致日志风暴；跨系统边界时用 `%v` 或结构化脱敏避免泄露内部实现链。
- **Panic 边界隔离**：`panic` 仅保留给不可恢复的编码不变量违背；HTTP 入口、异步 Worker 与自定义 Goroutine 均配备统一 Recover 边界，记录堆栈与 `trace_id` 并返回 500 结构化错误，防止单个请求击垮进程。
- **全链路有界资源与超时预算**：
  - 默认启用 `http.Server` 的 `ReadHeaderTimeout`、`ReadTimeout`、`WriteTimeout`、`IdleTimeout` 与 `MaxHeaderBytes`；
  - `RequestTimeout` 中间件为每个请求强制派生带超时的 `context.Context`，重试逻辑强制检查 `ctx.Err()` 并使用退避策略；
  - 支持并发限流与负载卸载，防止慢下游拖垮上游线程池。
- **确定性优雅停机（Graceful Shutdown）**：捕获 `SIGINT`/`SIGTERM` 后，先切换 `/readyz` 为 `503` 摘流 → 排空在途入口/后台 `host.Transport`（带总超时上限） → 按逆序调用各 `host.Stopper.OnStop(ctx)` 刷盘与关闭连接池 → 报告任何 `Close/Flush` 持久化错误。

### 3.5 五信号可观测性（Five-Signal Observability）
- **Logs（`log/slog`）**：生产默认 JSON 结构化输出至 `stdout`；统一使用 `slog.InfoContext`/`slog.ErrorContext` 自动携带 `trace_id`、`span_id`、`request_id`；保持日志消息模板低基数（Low-Cardinality），高基数业务 ID 全部放结构化属性；内置脱敏过滤器防止 PII/密钥落盘。
- **Metrics（Prometheus / OTel）**：每个注册端点自动暴露请求总数、错误总数与耗时直方图（**强制使用 Histogram 而非 Summary**，支持跨实例分位数聚合）；路由标签严格使用路由模板（如 `/v1/orders/{id}`）而非原始 URL，杜绝高基数标签爆炸；支持挂载 `trace_id` Exemplar 实现从 P99 尖刺直达 Trace。
- **Traces（OpenTelemetry）**：自动在入口解析/传播 W3C TraceContext，为每个 Endpoint、DB 事务与外部调用建立 Span，错误自动调用 `span.RecordError`。
- **Profiles（`pprof`）**：通过环境变量动态启停并挂载至独立管理端口或受鉴权保护路径，绝不裸奔在公网业务端口。
- **Health & Diagnostics**：内置 `/healthz`（存活）与 `/readyz`（聚合各 `host.HealthChecker` 结果）。

---

## 4. 核心架构决策记录（ADR）

| ADR 编号 | 决策主题 | 最终选型 | 放弃方案及原因 |
| :--- | :--- | :--- | :--- |
| **ADR-001** | HTTP 传输与路由引擎 | Go 1.22+ 标准 `net/http.ServeMux` 封装 | 放弃 `fasthttp`（破坏 `net/http` 标准生态，复用指针易引发数据竞态）与自研复杂 Radix 树（标准库已足够快且零维护风险） |
| **ADR-002** | Endpoint 契约模式 | 泛型强类型 Handler + 启动期预编译校验计划 | 放弃 `func(c *Context)` 黑盒取值模式（丢失静态契约，无法从源码单一来源导出 OpenAPI / `llms.txt`） |
| **ADR-003** | 依赖注入与生命周期 | 显式构造函数组装 + `host.Component`/`host.Transport` 注册顺序启动、逆序关闭 | 放弃运行时反射容器（如 Uber Fx/Dig 黑盒错误难追踪、AI 难以静态推理依赖图）；大型项目可选配编译期代码生成（如 Wire），框架不强绑定 |
| **ADR-004** | 鉴权挂载机制 | 路由级显式 Policy 元数据 + `go/analysis` 漏配拦截 | 放弃纯路径前缀组中间件（重构或新增路由时极易遗漏鉴权导致越权漏洞） |
| **ADR-005** | 数据层与事务抽象 | ORM 中立 + 基于 `context.Context` 的 `TxManager` | 放弃强绑单一 ORM（不同企业偏好 `sqlc`、`GORM` 或 `Ent`；接口化事务管理同时保留性能与生态自由） |
| **ADR-006** | 应用目录组织范式 | 垂直切片（Feature-First）+ `contract.go` 边界门禁 | 放弃传统水平分层（`controllers/`、`services/`、`models/` 导致单功能改动散落全仓，显著放大人类与 AI 的上下文切换成本） |
| **ADR-007** | AI 工具链交互接口 | Headless CLI（JSON 输出）+ 内置 MCP Server + `llms.txt` | 放弃交互式 TUI 向导（CI 与自治 Agent 无法可靠操作交互式提示，易造成阻塞或解析失败） |

---

## 5. 框架仓库自身目录规划

`gGo` 仓库采用多模块或清晰包边界布局，确保 `core` 依赖树始终洁净：

```text
gGo-framework/
├── AGENTS.md                        # AI 仓库入口导航
├── go.work                          # 9 模块工作区声明
├── docs/
│   ├── architecture.md              # 本文档：顶层架构与 ADR
│   ├── core-api-spec.md             # core / kit API 规范速查
│   ├── harness-and-boundaries.md    # testkit / analyzer / CLI / MCP 门禁设计
│   ├── sdd/                         # 架构宪法（A-6 SLOC）与 SDD 规格
│   ├── design/                      # 历史 pre-v0.5 内部设计归档（01–04）
│   ├── archive/                     # 历史审查报告（v0.4/v0.5）与验收记录
│   └── roadmap.md                   # 分阶段实施计划与验收标准
├── core/                            # Layer 0：contract / spi / host / httpx（零第三方依赖，unsafe 限 bind.go）
├── kit/                             # Layer 1：config/obs/resilience/auth/data/outbox/client/jobs/openapi
├── contrib/                         # 3 个独立适配器模块（contrib、contrib/obs、contrib/nacos）
├── testkit/                         # Layer 2：内存级测试底座与 spitest 契约 TCK
├── analyzer/                        # Layer 2：go/analysis 静态门禁（GGO001–GGO014）
├── cmd/ggo/                         # Layer 2：Headless CLI、脚手架、文档导出与 6 工具 MCP Server
├── examples/                        # 单一模块：参考垂直切片、双装配、recipes、interop 与 loadgen
├── .golangci.yml                    # 统一静态检查规则（v2）
└── Makefile                         # 构建 / vet / lint / test-race / audit 入口
```

---

## 6. 关联规范文档

- 核心接口签名、模块规范与性能预算：见 `docs/core-api-spec.md`
- AI 友好底座、静态门禁规则、CLI/MCP 协议与 6 维度量：见 `docs/harness-and-boundaries.md`
- 各子系统内部详细设计：见 `docs/design/01-core-internals.md`、`docs/design/02-kit-enterprise-modules.md`、`docs/design/03-harness-tooling-design.md`、`docs/design/04-security-concurrency-perf.md`
- 分阶段开发路线图与验收门禁：见 `docs/roadmap.md`
