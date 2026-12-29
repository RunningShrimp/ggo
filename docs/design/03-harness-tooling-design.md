# 详细设计 03：Harness 工具链详细设计（`testkit`、`analyzer`、`cmd/ggo` 与 `mcp`）

> **历史文档说明**：本文档反映 pre-v0.5 时期的设计，当前 `testkit/spitest`、`GGO001`–`GGO014` 与 6 工具 MCP 规范请以 [docs/architecture.md](../architecture.md)、[docs/core-api-spec.md](../core-api-spec.md) 与 [docs/harness-and-boundaries.md](../harness-and-boundaries.md) 为准。

- 状态：Detailed Design v1.0 (pre-v0.5 历史参考)
- 所属层级：Layer 2（开发、测试、CI 与 AI Agent 协作底座，零生产运行时侵入）
- 对应上游规范：`docs/harness-and-boundaries.md`、`AI友好型开发框架特征.md`

---

## 1. `testkit`：零端口内存端到端测试引擎

### 1.1 内部架构设计
`testkit.NewApp(t, mods...)` 在测试进程内存中直接构建 `core.App`：
1. 注入 `testAuthVerifier`（识别测试专用请求头 `X-GGo-Test-Subject` / `X-GGo-Test-Perms` 或直接通过 `req.Context()` 传入 `Principal`，无需生成与验证真实 RSA/JWT 密钥）。
2. 注入内存级日志捕获器 `memoryLogHandler`（测试通过时静默；**测试失败时自动通过 `t.Log` 回放本次请求的结构化日志与错误根因**，大幅缩短排查链路）。
3. 自动注册 `t.Cleanup()`：调用所有实现了 `core.Stopper` 的模块 `OnStop`，并与 `go.uber.org/goleak` 兼容检查无 Goroutine 泄漏。
4. 请求直接调用 `app.Handler().ServeHTTP(httptest.NewRecorder(), httpReq)`，绕过 TCP Socket 与端口分配，支持数百个测试用例 `t.Parallel()` 毫秒级并行执行。

### 1.2 沙箱与确定性时间控制
- **Fake Clock**：提供 `type Clock interface { Now() time.Time }` 与 `testkit.NewFakeClock(t0)`，使订单超时、Token 过期、限流窗口与定时任务 100% 确定性可测，彻底消灭 `time.Sleep` 导致的 Flaky Test。
- **事务回滚沙箱 `testkit.WithRollbackTx(t, db)`**：集成测试启动单个数据库事务，将 `*sql.Tx` 注入 `TxManager` 上下文，用例结束时强制 `Rollback()`，保证并发测试零数据残留。
- **契约漂移断言**：`ResponseAssertion` 自动对照 `app.Endpoints()` 元数据，检查错误响应码是否在端点 `Errors(...)` 声明清单中，以及成功响应体是否符合已推导 JSON Schema。

---

## 2. `analyzer`：基于 `go/analysis` 的静态边界与安全门禁

### 2.1 `ggo.yaml` 配置文件 Schema

```yaml
version: 1
modules:
  root: "internal/modules"
  public_contracts:
    - "contract"       # 允许导入 internal/modules/<B>/contract 子包
  allowed_shared:
    - "internal/platform"
    - "pkg/shared"

rules:
  GGO001_module_boundary: error
  GGO002_single_error_handling: error
  GGO003_no_init_or_global_dep: error
  GGO004_explicit_auth: error
  GGO005_context_propagation: error
  GGO006_http_client_timeout: warn
  GGO007_low_cardinality_metric: warn
  GGO008_constructor_options: error
  GGO009_hot_path_reflection: error

baseline: ".ggo-baseline.json"
```

### 2.2 九条规则精确判定算法

| 规则 ID | AST / Type 静态分析判定逻辑 | 误报规避策略 |
| :--- | :--- | :--- |
| `GGO001` | 解析 `file.Imports`；若当前包路径匹配 `internal/modules/<A>/...` 且导入路径匹配 `internal/modules/<B>/...`（`A != B`），且目标不以允许契约子包结尾（如 `/contract`），则报错 | 排除 `*_test.go` 集成测试文件与 `cmd/` 装配根 |
| `GGO002` | 遍历 `ast.IfStmt`（条件判定 `err != nil`），若同一 Block 内同时出现 `slog.Error*` 调用与包含该 `err` 的 `return` 语句，则报告违背 Single Handling Rule | 排除 HTTP 顶层统一错误编码器包 `core/` |
| `GGO003` | 在 `internal/modules/` 下扫描所有 `ast.FuncDecl`（名称为 `init` 且无接收者）以及包级 `var` 声明（类型指向 `*sql.DB`、`*http.Client`、`*redis.Client` 等有状态外部依赖） | 允许包级只读哨兵错误 `Err*`、编译期正则 `regexp.MustCompile` 与 `embed.FS` |
| `GGO004` | 检查所有调用签名匹配 `core.(Get\|Post\|Put\|Patch\|Delete\|Raw)` 的 `ast.CallExpr`，遍历其可变参数列表，核验是否包含 `core.Public` / `core.RequireAuth` / `core.RequirePerm`（或其包装选项） | 支持读取静态常量切片或识别显式 `//ggo:auth-inherited`（路由组已统一声明鉴权时） |
| `GGO005` | 若当前函数参数列表包含 `context.Context` 类型形参，而函数体内调用 `context.Background()` 或 `context.TODO()`，则报错提示改用入参 `ctx` 或 `context.WithoutCancel(ctx)` | 排除 `main()`、测试函数 `Test*`/`Benchmark*` 与显式标注的异步分离辅助函数 |
| `GGO006` | 检查 `&http.Client{...}` 复合字面量或 `http.DefaultClient` 引用，核验是否显式设置 `Timeout` 字段 | 排除 `*_test.go` |
| `GGO007` | 检查指标记录方法（如 `WithLabelValues(...)` / `attribute.String(...)`）的实参表达式，若出现 `r.URL.Path`、`r.RequestURI` 或变量名匹配 `(?i)(user|order|trace|request|session)_?id` 则告警 | 仅针对指标包调用点触发，不影响 `slog` 结构化日志（日志允许高基数字段） |
| `GGO008` | 遍历非测试文件顶层 `*ast.FuncDecl`：导出 `New*` 且有 `error` 结果时，要求参数为可选前导 `context.Context` 加末尾 variadic 函数类型选项，且末返 `error` | 忽略无 `error` 结果的构造器、非导出函数与测试文件；`ggo:allow GGO008` 行注释豁免；“带校验”机械限定为返回 `error` 的导出 `New*` |
| `GGO009` | 对 `hot-packages`（默认 `github.com/RunningShrimp/ggo/core`）非测试文件：函数字面量内，以及热路径名称表或含 `*http.Request`/`http.ResponseWriter` 参数的函数体内的 `reflect` 包调用（含 `reflect.Value`/`reflect.Type` 方法）报错 | 启动期计划编译函数放行；`ggo:allow GGO009` 同线注释豁免已登记残余；静态启发式，不证明经 helper 的传递路径无反射 |

### 2.3 抗行号漂移的历史基线（`.ggo-baseline.json`）

为解决传统按“文件+行号”记录基线在代码增删行后频繁失效的问题，基线指纹采用**语义哈希**：

```text
fingerprint = sha256(rule_id + "|" + relative_path + "|" + enclosing_func_name + "|" + normalized_ast_snippet)
```

- **`--mode diff`**：通过 `git diff --name-only --diff-filter=ACMR <base>` 仅拦截变更文件中的**非基线违规**；若某次修改消除了基线中的旧违规，提示可运行 `ggo baseline prune` 收紧基线（棘轮单向收紧）。
- **`--mode audit`**：输出全仓违规报告、基线过期条目（超过 `expires_at` 自动升格为 `error`）与各模块健康评分。

---

## 3. `cmd/ggo`：Headless CLI 与零幻觉文档流水线

### 3.1 CLI 架构设计（非交互、结构化、定量截断）
采用轻量无膨胀命令树（可选标准库 `flag` 或 `cobra` 封装，确保二进制启动 `< 20ms`）：
- 全局标志：`--format=text|json`、`--max-items=50`、`--config=ggo.yaml`、`--quiet`。
- 标准退出码：`0`（通过）、`1`（代码/门禁/测试失败，可自愈）、`2`（CLI 用法/配置错误）、`3`（外部环境故障）。
- 错误输出强制携带 `path`、`line`、`rule`、`reason`、`context`（前后 3 行代码片段）、`suggested_fix`，严禁无上下文裸退出。

### 3.2 `ggo map --compact`：面向低 Token 预算的 AST 语义地图
解决 AI 在 Go 大仓修改跨文件逻辑时“全仓盲扫导致上下文塌陷”的问题：
1. 使用 `golang.org/x/tools/go/packages` 与 `go/ast` 静态扫描项目（无需编译启动服务）。
2. 提取四类核心高信噪比信息：
   - **模块依赖图**：各业务模块及其依赖的 `contract` 接口清单；
   - **路由契约表**：`METHOD /path` → `AuthPolicy` → `ReqStruct` → `RespStruct` → `file:line`；
   - **错误码词典**：所有 `core.Error` 定义的稳定 `Code` 与对应 `ErrorKind`；
   - **测试入口映射**：每个模块对应的 `*_test.go` 行为测试命令。
3. 支持 `--max-tokens=1500` 软预算裁剪：优先保留模块索引与路由签名，超限时按模块折叠详细字段，并提示用 `--module=<name>` 下钻单个模块。

### 3.3 `ggo docs llms`：单一事实来源导出流水线

```text
Go Source Code (EndpointMeta + Struct Tags + Doc Comments)
       │
       ├──▶ openapi.json                     (OpenAPI 3.1 完整契约，含 Error Schema 与 SecurityScheme)
       ├──▶ llms.txt                         (< 4KB 精简导航：服务概要、认证说明、核心端点索引、关键约定)
       ├──▶ llms-full.txt                    (去噪纯文本全量 API + 字段校验规则 + 请求/响应样例)
       └──▶ .well-known/skills/index.json    (标准 Agent 技能发现索引，指向版本化文档与 MCP 能力)
```

---

## 4. `ggo mcp`：内置 Go MCP Server 详细设计

采用官方 Go MCP SDK（`github.com/modelcontextprotocol/go-sdk/mcp`），通过 `&mcp.StdioTransport{}` 运行，天然兼容 Claude Code、Cursor、Codex、TRAE 等所有 MCP 客户端。

### 4.1 注册能力与强类型 Tool Schema

所有 Tool 强制遵守：入参/出参结构体附带完整 `jsonschema` Tag、严守 `ctx.Done()` 取消与硬超时熔断、输出定量截断（防止大输出撑爆 Agent 上下文）、默认最小权限（只读分析 + 受控沙箱测试，不提供任意 Shell 执行）。

| Tool 名称 | 输入结构体字段 | 输出结构体字段 | 约束与超时 |
| :--- | :--- | :--- | :--- |
| `ggo_project_map` | `module` (string, optional), `max_tokens` (int, default 1500) | `modules`, `endpoints`, `truncated`, `next_hint` | 只读 AST 解析，超时 `5s` |
| `ggo_endpoint_inspect` | `method` (string, required), `path` (string, required) | `handler_loc`, `auth_policy`, `req_schema`, `resp_schema`, `errors`, `test_cmd` | 只读精确查询，超时 `3s` |
| `ggo_check_diff` | `base_ref` (string, default `"HEAD"`), `paths` ([]string, optional) | `passed`, `violations` (上限 50), `failed_tests` (折叠日志), `exit_code` | 增量校验 + 受影响包 `-race` 测试，超时 `30s` |
| `ggo_run_behavior_test` | `module` (string, required), `test_regex` (string, optional), `race` (bool, default true) | `passed`, `duration_ms`, `failed_cases` (含精确断言差异与捕获日志) | 仅允许在仓库根目录运行 `go test`，禁止参数注入，超时 `30s` |

### 4.2 进程生命周期与安全隔离
- 所有子进程调用（如 `go test`）严格使用 `exec.CommandContext(ctx, "go", args...)` 分离参数数组，**严禁拼接 Shell 字符串（杜绝命令注入）**。
- MCP Server 启动时校验工作目录边界（使用 Go 1.24 `os.Root` 限定仅访问当前项目根目录下文件），防止路径穿越读取宿主机敏感文件。
- 收到 `SIGINT`/`SIGTERM` 或 stdio EOF 时立即取消所有在途子任务 `ctx` 并干净退出，无僵尸测试进程残留。
