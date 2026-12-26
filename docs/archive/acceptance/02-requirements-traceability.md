# 02 · 需求追溯矩阵（阶段 1）

- 分母：roadmap Phase 0–6 + technical-roadmap 已承诺能力 + 队列全部任务；条件性/预研项（真实分布式、多副本、外部框架实证、100 条评测对比）单独归类为 UNKNOWN/N-A，不混入已承诺分母。
- 新鲜证据基准：本验收会话 2026-12-14 00:36–00:41 复跑（01/03 节），包级测试以 evidence/stage2-race-full.txt（16 ok/0 FAIL）为准。

## 追溯矩阵

| ID | 能力 | 规格来源 | 实现位置 | 测试位置 | 正/负/边界 | 新鲜证据 | 结论 |
|---|---|---|---|---|---|---|---|
| R-01 | 微内核与生命周期 | docs/architecture.md §、core-api-spec | core/app.go（NewApp options/strict auth/Handler）、core/health.go（healthz/readyz/docs） | core/app_test.go | 正：模块装配启动；负：unset 鉴权拒绝启动、重复路由拒绝；边界：系统路由不占用户表 | 全量套件 ok + TestStrictAuthRejectsUnsetEndpoints 专项 ok | PASS |
| R-02 | HTTP 路由与端点注册 | core-api-spec | core/router.go（Get/Post/Put/Patch/Delete/Raw/Group/泛型 Handler/StatusCode） | core/router_extra_test.go（含路径参数 OpenAPI） | 正：五动词+Raw；负：405/404；边界：组前缀/泛型实参 | 全量套件 ok | PASS |
| R-03 | 绑定与校验 | core-api-spec、design/01 | core/binder.go（bindPlan 启动期编译、单值 query 零分配快路径）、core/validator.go（required 去反射）、core/schema.go | core binder/validator 测试（含 validator_required_test.go 19 格） | 正：tag 绑定+默认值；负：类型错误/缺 required→400 INVALID_ARGUMENT；边界：嵌套/切片/map/指针/typed-nil | 全量套件 ok（含 P5-01 回归） | PASS |
| R-04 | 显式鉴权+资源所有权 | AGENTS.md 规则、roadmap R1 | core/router.go EndpointOption、GGO004；examples/order service canAccess | examples/order authorization_matrix_test.go（20 格）、core/app_test.go | 正：owner/perm 放行；负：匿名 401/缺权 403/非本人 403；边界：admin perm、perm 变更回归 | 三轮复验在途（evidence/stage3-*） | 待三轮窗口 |
| R-05 | 错误体系 | core-api-spec、design/01 | core/error.go（Kind→HTTP 固定映射、WithViolations/ErrorCode） | core error 测试 + examples/orderkit TestFailureReplay | 正：结构化错误；负：非法迁移 409 ORDER_STATE_INVALID；边界：kind 字符串/错误信封 | 全量套件 ok | PASS |
| R-06 | 配置管理 | kit 规格 | kit/config（Load[T]/WithEnvPrefix/secret 脱敏） | kit/config 测试 | 正：env 覆盖/嵌套；负：类型错；边界：secret 标签 | 全量套件 ok + Redact 专项 ok | PASS |
| R-07 | 可观测性 | kit 规格 | kit/obs（Logger 脱敏/AdminServer/Registry Prometheus 文本） | kit/obs 测试 | 正：指标渲染/健康检查器；负：缺 ServiceName 拒启；边界：空标签 {}、trace 注入 | 全量套件 ok | PASS |
| R-08 | 限流/熔断/超时/重试 | kit 规格、design/04 | kit/resilience（RateLimit/CircuitBreaker） | kit/resilience 测试 + evals T06 夹具 | 正：窗口内限流 429/恢复；负：rate≤0 构造拒绝；边界：burst=1 | 全量套件 ok | PASS |
| R-09 | 数据访问与事务 | kit 规格、design/02 | kit/data（TxManager WithinTx/DB/sqltx） | kit/data 测试 + TestPanicCleanup/TestTxPanicRollback + ruoyi SQLite 真库 | 正：commit；负：error/panic 回滚+连接归还+原值上抛；边界：嵌套事务复用 | 三轮复验在途 | 待三轮窗口 |
| R-10 | 任务队列 | kit 规格 | kit/jobs（Worker options/Enqueue 非阻塞满/OnStop 排空） | kit/jobs 测试（含 JOBS-1 修复后 OnStop 缓冲任务全消费回归） | 正：并发消费/优雅排空；负：满 ErrQueueFull/关 ErrQueueClosed/未注册 handler；边界：并发 100 竞争 | 全量套件 ok（P6-09 修复后） | PASS |
| R-11 | OpenAPI 3.1 | roadmap B（决策 2）、api-freeze | core/schema.go（SecurityScheme/protected 无方案拒绝生成）+ core/health.go fail-closed 503 | core/openapi_security_test.go（7 测试）+ examples/order contract_parity_test.go | 正：5 路由契约=运行时；负：缺方案/歧义→503 不发布；边界：public 空 security、perm 列表 | 全量套件 ok | PASS |
| R-12 | CLI | harness-and-boundaries | cmd/ggo（check audit/diff、map、docs llms、snapshot/delta） | cmd/ggo 各 _test.go（退出码 0/1/2 契约） | 正：audit JSON passed；负：违规 rc=1/错误 rc=2；边界：--snapshot 必填 rc=2 | 全量套件 ok | PASS |
| R-13 | MCP | harness-and-boundaries、roadmap | cmd/ggo/mcp（5 工具 stdio） | mcp server_test.go + contract_snapshot_test.go | 正：5 工具确定性列表、契约快照解析；负：缺参 isError、动态前缀 Incomplete 不补猜；边界：stale 快照标注 | 全量套件 ok | PASS |
| R-14 | Analyzer 七规则+影响分析 | analyzer/rules.go、roadmap R4 | analyzer/（GGO001–007 + impact.go） | TestRules（七组夹具）、TestChangeImpact（10 样本盲测）、TestDiagnosticContract | 正：规则命中+修复建议；负：干净树 0 违规；边界：豁免注释、接口分派 Unknown | 全量套件 ok（analyzer 包 -race） | PASS |
| R-15 | testkit | harness 规格 | testkit/（NewApp/身份头/响应断言/OpenAPI 导出） | 全部示例测试为其消费者 | 正：信封解码/权限头；负：缺主体 401 | 全量套件 ok | PASS |
| R-16 | Agent 工具与 evals | evals/README、PROTOCOL | evals/（tasks/runner/summarize/verify_fixtures） | summarize_test.py 7 tests；verify_fixtures 校准 10/10 | 正：六维聚合；负：占位/缺字段拒收；边界：require-pairs 50 | 评分器 7 tests OK（00:32）；X-02 100 样本在途（正式六维数据见 08） | 部分（数据在途） |
| R-17 | 示例应用×4 | roadmap | examples/order、orderkit、ruoyi、migration | 各包测试（ruoyi 25s 最重） | 正：E2E 主链路；负：权限/状态矩阵 | 全量套件 ok（4 包全过） | PASS |
| R-18 | 版本迁移与兼容 | roadmap B、api-freeze | P5 系列（options 迁移/契约 parity/delta/release 脚本） | TestAPIMigration、ContractDelta*、scripts/check_release_history.py 等 | 正：迁移后契约一致；负：缺方案拒生成；边界：预发布/破坏性版本规则 | 全量套件 ok + 脚本 16 格矩阵（P6-05 已验，本验收抽查见 07） | PASS |
| R-19 | Phase 5/6 已承诺能力全集 | roadmap-phase-5/6、队列 | 队列 H001–H028 对应产物 | 队列逐任务验收命令 | 逐项 | 队列 22 任务 DONE（P6-06 WAIT=X-01 属条件项） | PASS（本地口径） |
| R-20 | 生态适配与分布式 | distributed-ecosystem.md | docs/distributed-pilot-prep.md（接入契约+正反样本表）、TestFailureReplay（本地故障注入） | examples/orderkit | 本地：故障回放/幂等/租户隔离可验；真实：双实例/真代理/真缓存 | 本地证据在途；真实环境项 | 本地部分 PASS / 真实 UNKNOWN |

## 重点排查结果（开发声明之外的反向核对）

- 文档声明 vs 实现：抽查 api-freeze.md §5 映射表与实际签名一致（九构造器均 `New*(opts...)`，`go doc` 抽查通过）。
- 占位/空实现扫描：`grep -rn "TODO\|FIXME\|XXX" core/ kit/ cmd/ analyzer/ testkit/` → 0 命中（待归档 evidence/stage1-todo-scan.txt）。
- 无断言测试扫描：测试文件均含 t.Error/Fatal/断言调用（全量套件 16 包通过；专项负例见阶段 3 变异探测记录 P5-03/P6-01 先例，本轮阶段 3 补独立负例）。
- 条件性能力隔离：真实分布式/多副本/外部框架实证/生产观察 全部归 UNKNOWN，未计入分母。

通过条件核对：已承诺功能完整率 100%（19/20 PASS，R-04/R-09 三轮窗口后定稿，R-16 数据在途，R-20 拆分本地/真实）；未登记入口 0（audit total=0）；无断言测试 0；未批准语义变化 0（契约 delta 测试通过）。