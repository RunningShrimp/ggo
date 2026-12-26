# SDD 规格 03：工具链（Harness）、安全、供应链与 AI 正 ROI 门禁

本规格定义 Layer 2 工具链（`analyzer/` ≤ 1,100 行、`cmd/ggo/` ≤ 1,500 行、`testkit/` ≤ 350 行）以及供应链、性能基准与 AI-Native 评测放行门禁。遵守 [架构宪法](constitution.md)（P1–P9）。

---

## 1. `analyzer/` 静态门禁规格（2,632 → ≤ 1,100 LOC）

- **`REQ-HAR-001`（删除死代码与单次加载）**：删除 `analyzer/impact.go`（690 行及对应测试/夹具）；将双遍 `packages.Load("./...")` 合并为单遍 `Tests:true` 加载（按文件后缀区分生产/测试规则），耗时减半；全部规则复用 `golang.org/x/tools/go/analysis/passes/inspect`。
- **`REQ-HAR-002`（单一指令与 JSON 配置）**：废除 3 套不一致豁免解析器，全规则统一唯一解析器 `// ggo:allow <RULE_ID> [reason]`（允许 `//` 后空格、支持同行或紧邻上一行、**必须精确匹配 `<RULE_ID>`**）；删除第 2 个手写 YAML 解析器 `analyzer/config.go`，改用 stdlib `encoding/json`（`ggo.json` + `DisallowUnknownFields`）对齐 `.ggo-baseline.json`；未知键与错类型直接报错。
- **`REQ-HAR-003`（修复 `--mode=diff` 致命假绿与注入）**：
  1. `GOCOMPILE` 错误**永不过滤**（任意未改文件编译失败或包级循环依赖均直接判 `passed: false`）；
  2. 先对全量结果执行 `applyBaseline`，再按变更文件过滤违规（彻底消除未改文件基线的假 `PruneHints`）；
  3. `ChangedFiles` 严拒前导 `-` 的 `base` 参数，调用 `git` 时必加 `-c core.quotepath=false`、`-z` 与 `--` 参数分隔符（防 `--output=` 任意文件覆写，并兼容中文/空格路径）。
- **`REQ-HAR-004`（精准 `GGO001`–`GGO009` 规则规格）**：

| 规则 ID | 精确检查语义与封堵的绕过/误报 |
|---|---|
| `GGO001` | 保护 `internal/modules/<A>/{domain,app}` 与跨模块依赖：修复 `contract/v2` 子包误报与 `internal/secret/contract` 绕过；拦截业务域直接导入 `contrib/*` 或内部 SDK 实现包。 |
| `GGO002` | 错误单一处理：**不再豁免 `core/`**；通过 `TypesInfo` 识别任意 `error` 类型守卫（不限于 `err` 前缀）；完整拦截同分支内既记日志（`slog.Error*`/`Log(...,LevelError,...)`）又返回 `err`、`fmt.Errorf("%w", err)`、`errors.Join` 或命名返回；不误报嵌套 `if` 早返回与独立 `Rollback` 日志。 |
| `GGO003` | 禁 `init()` 与可变包级依赖：**扩展至全仓库生产与测试包**；覆盖 `*sql.DB`、`*pgxpool.Pool`、`*gorm.DB`、`*sqlx.DB`、`*http.Client`、`*grpc.ClientConn`、redis client、可变包级 `map` 及 Go 1.23+ `*types.Alias`。 |
| `GGO004` | 显式路由鉴权：按真实 `httpx.Get/Post/.../Raw` 签名解析（修正 `Raw` 第 4 参数错位）；拒绝空 `RequirePerm()`；删除与运行时矛盾的 `//ggo:auth-inherited` 幽灵指令。 |
| `GGO005` | Context 断链：识别 `context.Context`、`*httpx.Context`、`*http.Request` 及导入别名；覆盖闭包与 `kit/jobs` 处理函数；`// ggo:allow GGO005` 替代散落特例。 |
| `GGO006` | 外部 HTTP 超时：拦截 `http.Get`/`Post`/`Head`（使用 `http.DefaultClient`）、`&http.Client{Timeout: 0}` 与别名绕过；允许配置 `Transport.ResponseHeaderTimeout` 或显式 `// ggo:allow GGO006`（SSE 长连接）。 |
| `GGO007` | 高基数指标标签：**面向 `contrib/obs/prom` 与真实指标调用**（不再扫描未引入库），排除 OTel Trace `span.SetAttributes` 误报；拦截动态变量、`r.URL.Path`/`req.URL.Path`、`c.Request().URL.Path`、`r.PathValue(...)` 与原始 `r.Method`。 |
| `GGO008` | 校验型构造器：检查导出的校验型构造函数（无论是否 `New*` 前缀）是否使用返回 `error` 的 `Option`；支持标准 `// ggo:allow GGO008` 空格写法。 |
| `GGO009` | 热路径安全与反射约束：消除包级可变 `Flags` 污染；禁止在 `core/` 中引入未豁免的 `unsafe.Pointer` 转换与请求期未缓存反射调用。 |

---

## 2. `cmd/ggo/` Headless CLI 与官方 MCP 规格（1,693 → ≤ 1,500 LOC，实测 1,450）

- **`REQ-HAR-005`（单一契约加载器）**：将 3 套分散的 OpenAPI 快照解析逻辑收敛进 `cmd/ggo/internal/contract/`，统一执行 OpenAPI `3.1.0` 版本校验、`8 MiB` 体积上限、`5s` 截止时间、跳过 path-item 元数据键及 `components.securitySchemes` 完整性检查。
- **`REQ-HAR-006`（确定性退出码与子命令契约）**：退出码 `0`（通过）、`1`（编译/测试/门禁失败）、`2`（参数或配置错误）、`3`（环境/外部依赖不可用）；所有命令支持 `--format=json`，补齐 `ggo mcp` 到 `usage()`：
  - `ggo new <app>`：生成多模块就绪的垂直切片工程骨架（自带精简 `AGENTS.md`、Clean Arch `order` 样例、`ggo.json` 与 `Makefile`），初始即通过全量门禁。
  - `ggo gen module <name>`：生成 `domain/`、`app/`、`contract/`、`adapter/{httpx,sqlrepo}` 与内存测试文件（一次通过 `GGO001`–`GGO009`）。
  - `ggo check [--mode=diff|audit] [--format=json]`：一站式执行编译 + `analyzer` + 受影响包 `go test -race`。
  - `ggo map [--module=...] [--format=json|md]`：直接基于 `go/packages` + AST + Types 提取真实路由（含 `httpx.Get(v1, ...)` 分组前缀）、权限、错误码与模块依赖图，**不再强制要求用户先手导快照**；保留可选 `--snapshot` 做一致性对账。
  - `ggo docs [--out=...]`：移除 `"password"`/`"secret"` 路径子串误杀与强空目录限制，输出 `openapi.json` 与精简 `llms.txt`。
  - `ggo sdk gen --lang go|java|ts`：薄封装 `oapi-codegen` / `openapi-generator`（不自研多语言代码生成器）。
  - `ggo delta --old <path> --new <path>`：修复 `x-source-digest` 反转逻辑；改为双向 diff（同时报告新增未保护路由）；递归检查 Envelope 与嵌套 Schema；检查 `ErrorSpec` 状态码与业务码删减。
  - `ggo baseline prune`：补齐 `PruneHints` 引用的真实命令，安全清除失效基线条目。
- **`REQ-HAR-007`（基于官方 SDK 的安全 MCP Server）**：
  - 在 `cmd/ggo/go.mod` 中引入官方 `github.com/modelcontextprotocol/go-sdk/mcp`，彻底删除手写 `cmd/ggo/mcp/server.go`（根除 `json.NewDecoder` 死循环与过期协议版本 `2024-11-05`）。
  - `ggo_run_behavior_test`：`target` 必须匹配严格正则 `^\.(/[a-zA-Z0-9._-]+)*(/\.\.\.)?$`，拒绝前导 `-` 与 `std`/`all`，命令参数必加 `"--"` 隔离，测试失败或超时明确返回 `isError: true`。
  - `ggo_contract_snapshot`：强制经 Go `os.Root` 限域在 `--root` 目录内并限制 `8 MiB` 体积。
  - 截断必须为结构化 JSON 截断（设置 `"truncated": true` 并裁减数组条目），**严禁直接按字节切片破坏 JSON 语法**。

---

## 3. `testkit/` 测试底座规格（551 → ≤ 350 LOC）

- **`REQ-HAR-008`（删除孤儿代码）**：删除 100% 未接线的 `testkit/clock.go`（51 行），文档指引改用 Go 1.26 标准库 `testing/synctest` 或普通 `func() time.Time`。
- **`REQ-HAR-009`（多认证与 OpenAPI 兼容）**：`NewAppWithOptions` 检测到调用方显式传入 `WithAuthScheme` / `WithAuthVerifier` / `WithSecuritySchemes` 时不再强行注入冲突的默认 `TestAuthVerifier` 与 `ggo-test-identity` 方案，使多认证应用可直接使用 `testkit`。
- **`REQ-HAR-010`（断言准确性与 DX）**：全部断言与辅助方法补 `t.Helper()`；`Decode` 显式区分裸 JSON 与 Envelope 模式（移除盲拆 `"data"` 键与 3 次序列化破坏 `>2^53` `int64` 的漏洞）；`lookupPath` 修复空段与整型溢出；新增 `AsTenant`、`AsRoles`、`WithContext`；框架级错误码（`UNAUTHENTICATED`/`FORBIDDEN`/`VALIDATION_FAILED`）不误报业务端点契约漂移；提供可选 SQL 事务回滚沙箱 `WithRollbackTx(t, db)`。

---

## 4. 安全、供应链、性能基准与 AI 正 ROI 门禁规格

- **`REQ-SEC-011`（供应链与仓库卫生）**：
  - `scripts/check_vuln.sh` 扩展为同时执行 `govulncheck ./...` 与全部可发布/示例二进制（含 `cmd/ggo`、`examples/order`、`examples/ruoyi`）的二进制漏洞扫描。
  - 修复 `.golangci.yml` 为合法 v2 Schema（移除废弃 `gosimple` 与 v1 `linters-settings`），并接入 `.github/workflows/ci.yml` 与 `scripts/ci_local.sh`。
  - GitHub Actions 补充 `permissions: { contents: read }` 并将第三方 Actions 与 `go install` 工具锁死具体版本或 Commit SHA。
  - 清除 Git 跟踪的 `kit/auth/.gocache/*` 与 260 个 `evals/results-v2/*`，归档历史验收文档（73 篇 → 5 份活文档）。
- **`REQ-SEC-012`（真实可信的性能基准）**：
  - 修复 `core/bench_test.go` 每迭代重置 `rec.Header()`（不再隐藏每请求 Header map 分配），并新增经过完整 `ServeMux` + 中间件链 + 真实 APIKey/JWT 的端到端基准。
  - `.github/workflows/bench.yml` 接入 `scripts/check_perf.py`，在同机受控环境下阻断中位耗时退化 `>= 10%` 或分配增长。
- **`REQ-SEC-013`（文档与代码编译一致性）**：将 `docs/sdd/` 与 `docs/core-api-spec.md` 中的关键示例提取为编译测试或 CI 校验，杜绝 `path:"id"` vs `bind:"path:id"` 类漂移再次发生。
- **`REQ-SEC-014`（AI-Native 宣称硬门禁）**：在完成 `T2.4`（`ggo new`/`gen`/AST `map`/官方 MCP/文档一致）后，基于 `evals/tasks_v2.json` 重跑配对评测；**必须同时满足下列 4 项门槛，才允许对外宣称“AI 原生”并发布 v1.0-rc**：
  1. `pass_at_1(on) - pass_at_1(off) >= +0.05`
  2. `rework_rate(on) <= rework_rate(off)`
  3. `violation_density(on) < violation_density(off)`
  4. `tokens_median(on) <= tokens_median(off) * 1.10`
- **`REQ-SEC-015`（发布前独立消费者验证）**：在仓库外新建空目录 `go mod init probe`，分别测试 `go get github.com/RunningShrimp/ggo/core`（0 外部模块）、`.../kit`（0 外部模块）与 `.../contrib/registry/nacos`（独立隔离），全部 `go build` 与 `go test -race` 通过。
