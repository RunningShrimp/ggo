# API 冻结快照（迁移前基线 · P5-05）

冻结对象：迁移前（HEAD 6c0bd96，module github.com/ggo-framework/ggo，go 1.26.0，CLI 0.1.0）的 Go 签名、调用点、校验行为与 HTTP 契约。服务两项裁决：决策 3（首版前 API 迁移，P5-07 执行）与决策 2（B 方案：兼容审查后修正线上与离线契约，P5-08 执行）。冻结日期 2026-12-13。迁移开工前若树已漂移，先按文末复现命令重新冻结，不得沿用旧快照。

配套产物（本目录 docs/api-freeze/）：

- openapi-pre-migration.json — buildApp 真实 HTTP 导出的 OpenAPI 3.1 文档（2720 B，5 条路径）。
- mcp-endpoint-inspect-pre-migration.json — ggo_endpoint_inspect 对同一目录的原始输出（978 B，已知错误负例）。

## 1. 现有五条路由的真实权限

来源：examples/order/module.go:23-49（注册选项）、core/app.go:449-478（运行期 Auth Gate）、TestAuthorizationMatrix 20/20（P5-03 验收）。

| 方法+完整路径 | 策略 | 权限实参 | 成功状态码 | 矩阵证据 |
|---|---|---|---|---|
| POST /v1/orders | RequirePerm | order:create | 201（StatusCode 选项） | 匿名 401；alice-no 403；alice-full 201 |
| GET /v1/orders | RequireAuth | - | 200 | 匿名 401；alice 两身份 200（本人范围） |
| GET /v1/orders/{id} | RequireAuth | - | 200 | alice-full 200；bob-full 403（所有权）；alice-no 200 |
| POST /v1/orders/{id}/pay | RequirePerm | order:pay | 200 | alice-full 200；alice-no/bob-full 403 |
| POST /v1/orders/{id}/cancel | RequirePerm | order:cancel | 200 | alice-full 200；alice-no/bob-full 403 |

补充事实：

- 运行期 Unset 策略一律 403（core/app.go:473-476 default 分支），策略缺失无法逃逸。
- /healthz、/readyz、/docs、/docs/openapi.json 由 mountSystemRoutes 直接挂 mux（core/health.go:47-60），不经端点注册表与 Auth Gate，匿名可达；不计业务分母，暴露范围由 P5-12 单独测试。
- 列表所有权过滤与 canAccess（examples/order/service.go:52-54）是业务层防线，矩阵已覆盖。

## 2. Go 签名与调用点清单（决策 3 输入）

构造器（带校验，全部返回 error）：

| 构造器 | 签名形态 | 位置 | 仓内调用点 |
|---|---|---|---|
| core.NewApp | functional options：NewApp(opts ...Option) (*App, error) | core/app.go:224 | testkit/testkit.go:130、examples 全部 |
| jobs.NewWorker | 配置结构：NewWorker(cfg WorkerConfig) (*Worker, error) | kit/jobs/jobs.go:75 | kit/jobs/jobs_test.go:17,25,28,184；examples/orderkit/main.go:54；examples/ruoyi/operlog.go:31；examples/ruoyi/logininfor.go:41 |
| auth.NewAPIKeyVerifier | NewAPIKeyVerifier(cfg APIKeyConfig) (*APIKeyVerifier, error) | kit/auth/apikey.go:43 | 仓外调用方 |
| auth.NewJWKSVerifier | NewJWKSVerifier(ctx context.Context, cfg JWKSConfig) (*JWKSVerifier, error) | kit/auth/jwks.go:68 | 仓外调用方 |
| auth.NewJWTVerifier | NewJWTVerifier(cfg JWTConfig) (*JWTVerifier, error) | kit/auth/jwt.go:104 | 仓外调用方 |
| data.NewTxManager | NewTxManager(cfg TxConfig) (TxManager, error) | kit/data/data.go:42 | kit/data 内部、示例 |
| data.NewDB | NewDB(cfg DBConfig) (*DBBundle, error) | kit/data/data.go:143 | kit/data 内部、示例 |
| obs.NewAdminServer | NewAdminServer(cfg AdminConfig) (*AdminServer, error) | kit/obs/admin.go:47 | 仓外调用方 |
| obs.NewLogger | NewLogger(cfg ObsConfig) (*slog.Logger, error) | kit/obs/obs.go:76 | core/testkit 装配 |
| obs.NewRegistry | NewRegistry() *Registry（无校验） | kit/obs/metrics.go:22 | obs 内部 |
| resilience.NewCircuitBreaker | NewCircuitBreaker(cfg BreakerConfig) (*CircuitBreaker, error) | kit/resilience/breaker.go:67 | 仓外调用方 |

NewWorker 构造期校验语义（jobs.go:79-88）：Concurrency≤0 或 QueueSize≤0 报错；DrainTimeout≤0 默认 10s。该结构即 B10「不能宣称全库满足 functional options」的实证（AGENTS.md V-1 仍在待裁决表）。

端点注册签名（HTTP 面，迁移对照基准）：core.Post/Get/Put/Patch/Delete/Raw(router, pattern, handler, opts ...EndpointOption)，泛型闭包经 compileAndRegister 统一编译（core/app.go:308-328）；Group 前缀在 register 拼入最终模板（core/app.go:354-357，joinPattern）。

## 3. 校验行为快照（B10 冻结）

- 启动期：deriveSchema + bind/validate 计划在注册时编译一次，热路径从 new(Req) 到 Handler 全程零反射（core/app.go:308-312 注释与实现一致）。
- 绑定期 required：bind 阶段对 path/query/header 裁决缺失与零值（core/binder.go:460-466），JSON 字段的 required 由启动期闭包裁决（core/validator.go:88-96）。
- required 零值闭包现状：String/Bool/数值走 unsafe 直读；Slice/Map 与 Ptr/Interface 仍调 reflect.NewAt（core/validator.go:236-244）——V-2 热路径无反射原则的已知例外，迁移时须保语义不变。
- 自定义校验：实现 Validate() error 接口的请求类型在闭包后执行（core/binder.go:476-481）。
- 失败形态：全部 violations 聚合为一次 400（KindInvalidArgument，「request validation failed」，core/app.go:330-334），非首错即停逐字段收集。
- 错误处理：运行期经 resolveError + errorMapper 单点映射（core/app.go:452-462）；GGO002 单次处理规则由 analyzer 保证。

## 4. HTTP 契约快照（决策 2 输入）

openapi-pre-migration.json 事实清单：

- openapi: 3.1.0；info: order-example 0.1.0；5 条路径与 Endpoints 注册一一对应（方法+完整路径 5/5，B5 正面结论）。
- 全部 5 个操作的 security 均为 [{}]（core/schema.go:139-144：public 输出 []，其余输出 [{}]）。按 OpenAPI 3.1 Operation Object 语义，空要求对象表示「可选」，即文档声明与运行期强制的 RequireAuth/RequirePerm 相矛盾（B6：必需凭证表达 0/5）。
- requestBody：reqSchema 有 properties 时输出 required=true（core/schema.go:146-153）；path/query/header 绑定输出 parameters，path 必填（core/schema.go:156-180）。
- operationId 由 method + 路径变换派生（core/schema.go:136）。

## 5. 新旧映射草案（决策 3 · 未批准，仅草案）

原则：docs/roadmap-phase-5.md:163——单列破坏性迁移，调用方与测试一并更新，性能单独验收；执行在 P5-07，此处仅冻结「从什么迁到什么」的候选。

| 旧 API | 候选新 API（草案） | 波及调用点 | 前置裁决 |
|---|---|---|---|
| jobs.NewWorker(WorkerConfig) | jobs.NewWorker(opts ...WorkerOption) (*Worker, error) | jobs_test 4 处、orderkit、ruoyi×2 | V-1（AGENTS.md:35-41 待裁决） |
| auth.New{APIKey,JWT,JWKS}Verifier(cfg…) | 同构改 functional options；JWKS 的 ctx 参数去留单独裁决 | 仓外调用方 | V-1 |
| data.NewDB/NewTxManager(cfg…) | 同构改 functional options | kit/data 内部、示例 | V-1 |
| obs.NewAdminServer/NewLogger(cfg…) | 同构改 functional options | 装配方 | V-1 |
| resilience.NewCircuitBreaker(cfg…) | 同构改 functional options | 仓外调用方 | V-1 |
| required 闭包 reflect.NewAt | 编译期专用化，语义不变（零值判定结果逐类型一致） | core/validator.go:236-244 | V-2 |
| GGO003 范围（modules-root） | 是否扩至 kit/测试文件另行豁免 | analyzer/rules.go:416-424 | V-3 |

core.NewApp 已是 options 形态，为迁移后的目标范式参照。草案不含任何未列出的重命名/移除；P5-07 的实际迁移范围以人工裁决为准，超出本表的变化必须先进未批准变化列表。

## 6. 未批准变化列表

以下语义变化在冻结基线上均未获批准执行；迁移或修复落地前逐项裁决，裁决后从本表移入映射表并记录审批位置。

1. OpenAPI security 修正（决策 2-B 方向已批，具体凭证方案未定）：线上 security:[{}] 改为显式凭证方案。影响：按旧文档生成的客户端可能失效；需双版本快照与一次升级验证；不能安全表示时撤下受影响文档，禁止降级为假 public。执行：P5-08。
2. 构造器 functional options 迁移（V-1）：上表 9 个 cfg 结构构造器的签名破坏性变更，全部调用点（含仓外）更新。执行：P5-07。
3. required 校验闭包去反射（V-2）：core/validator.go:236-244 的 Slice/Map/Ptr/Interface 分支改编译期实现；语义逐类型不变；性能以 P5-06 基线对照。执行：P5-07。
4. GGO003 适用范围（V-3）：扩大范围会命中 kit/data/data_test.go:93 的 SQL 桩 init()，须先裁决测试文件豁免。执行：P5-07 或独立项。
5. MCP ggo_endpoint_inspect 修复（B5 负例）：补 Group 前缀、展开权限实参。输出格式变化，下游消费者需同步。执行：P5-09。
6. 系统路由暴露面（/healthz /readyz /docs* 匿名可达）：是否加策略属 P5-12 裁决，冻结基线不动。

## 7. 兼容性审查结论（决策 2）

1. 文档失实成立：5/5 受保护操作的契约把凭证表达为可选（[{}]），必需凭证表达 0/5；与运行期行为（401/403 强制，P5-03 矩阵 20/20）矛盾。
2. 无鉴权绕过证据：Auth Gate 在分发层强制策略，Unset 一律 403（core/app.go:449-478）；矩阵拒绝格复查订单状态未变。业务行为不受文档错误影响。
3. 处置（按已裁决 B 方案）：兼容审查通过后，线上与离线共用显式凭证方案修正；业务状态码与权限保持不变；修正属于文档语义变化，单列风险并通知现有消费者（双版本快照 + 一次升级验证）。无法安全表达的操作撤下文档，不回退为假公开。
4. 边界：系统探针与文档路由匿名可达是既定设计而非缺陷，但必须单独测试暴露面（P5-12），不得计入业务端点鉴权分母。

## 8. 已知错误保留为负例（有意不修）

冻结基线内以下缺陷原样保留，作为 P5-08/P5-09 修复后 R3（P5-11）比对的负例证据：

1. MCP ggo_endpoint_inspect 完整路径 0/5：AST 取首个「/」开头字符串字面量为 pattern（cmd/ggo/mcp/tools.go:214-221），Group 前缀 /v1 全部丢失（如 POST /orders 应为 POST /v1/orders）。原始输出见 mcp-endpoint-inspect-pre-migration.json。
2. MCP 权限实参省略号：exprString 对 CallExpr 输出 core.RequirePerm(…)（cmd/ggo/mcp/tools.go:259-264,279-287），权限名不可复原。同一负例文件。
3. OpenAPI security:[{}] 0/5：见 openapi-pre-migration.json 与第 4 节。
4. B4 诊断建议互换（GGO002/GGO004）已于 P5-02 修复，不在本快照负例范围；修复前基线以 docs/agent-queue.md H002 证据为准。

## 复现命令（重新冻结时逐条重放）

1. HTTP 快照：临时 overlay 测试在 examples/order 包内调 buildApp()，httptest GET /docs/openapi.json，写 openapi-pre-migration.json（overlay Replace 键相对 go 命令工作目录，value 为替换文件路径）。
2. MCP 负例：printf 一条 tools/call ggo_endpoint_inspect JSON 管道给 go run ./cmd/ggo mcp --root examples/order，stdout 存为负例文件。
3. 运行时鉴权：go test -race -run '^TestAuthorizationMatrix$' ./examples/order（20/20）。
4. 校验行为：go test ./core 的 Bind/Validate 子集 + 本文件第 3 节行号复核。
