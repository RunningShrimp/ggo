# Phase 5 交接材料（P5-17）

日期 2026-12-13 · 执行者 lead · 基线 HEAD `6c0bd96` + 本会话工作树（未提交、未打标签）· 工具链 go1.27.3 darwin/arm64（GOMAXPROCS=10, Apple M4）。

状态三分栏约定：**本地通过**=本机命令可复现；**外部验证**=依赖发布授权或公网动作，本阶段未执行；**未获授权**=裁决归 X-01/X-02 等授权项，Phase 5 只交付工具与协议。

## 1. 阶段验收表（docs/roadmap-phase-5.md:111-128 六项）

| # | 项 | 命令 | 结果（2026-12-13 22:41 复跑） | 复核位置 |
|---|---|---|---|---|
| 1 | 首版前 API 迁移 | `go test -race -count=1 ./core/... ./kit/... ./examples/... -run TestAPIMigration` | ok（examples/apimigration pass，其余包 no tests to run 属正常） | H007；docs/api-migration.md |
| 2 | A 外部可安装 | `bash scripts/verify_release.sh <TAG>` | FAIL rc=1 missing=7（仓库 0 tags，X-01 发布授权前保持未达——符合规格预期） | H013（绿态/错版态 fixture 已验 0/1/2 三态） |
| 3 | A 安全上手 | `go test -race -count=1 ./core -run TestStrictAuthRejectsUnsetEndpoints`；`... ./examples/order -run TestCreateOrderPermissionBoundary`；`... ./examples/orderkit -run TestExposure` | 三包全 ok（401/403/201 边界、unset 拒绝、诊断面 404） | H012；roadmap-2027.md:182-183 |
| 4 | B 诊断 | `go test ./analyzer -run TestRules`；`go test ./cmd/ggo -run TestDiagnosticContract` | 双 ok（GGO001–007 七组；退出码 0/1/2 契约） | H002 |
| 5 | B 导出 | `go run ./cmd/ggo map --snapshot docs/api-freeze/openapi-post-migration.json`；`go run ./cmd/ggo docs llms --snapshot ... --out DIR`；契约测试 MapRoutes/OversizeLLMs/DocsLlmsRequiresEmptyDir/ContractDelta/ContractDeltaRepoSnapshots | map 输出 5 端点含 demo-user scheme 与 order:create perms；llms.txt 写出成功；5 测试 ok | H009/H010/H011 |
| 6 | C 实证 | 共同硬条件 + 评测命令 | 五门禁全绿（H015，22:37）；verify_fixtures 10/10；**缺 X-02 授权的 100 条独立结果，不得报告提效** | H015/H016；evals/PROTOCOL.md |

## 2. 两阶段共同硬条件状态

- 五门禁（docs/roadmap-2027.md:237）：22:37 全绿——build OK；`go test -race -count=1 ./...` 15 包 ok（最慢 analyzer 35.4s、ruoyi 48.6s）；vet OK；gofmt OK；audit `passed=true total=0`。
- 依赖三条边界检查（AGENTS.md:27-29）：DEP1/DEP2/DEP3 全 OK（H007 复验；kit/config P5-15 后无新依赖）。
- core 覆盖率：`go test -count=1 -cover ./core/...` = **89.4%** ≥85%（22:41 本轮复跑）。
- 基准六轮原值（`go test -bench=. -benchmem -count=6 ./core/...`，Apple M4）：基线中位数 StaticRoute 335.6 ns / 144 B / 3 allocs；BindRoute 1631.5 ns / 1188 B / 13 allocs；MiddlewareChain 8153.5 ns / 2460 B / 26 allocs。原值 `/tmp/p5-06/base.txt`（易失目录，中位数已抄录于此；存量超预算项见 core/bench_test.go:145,152 注释）。
- 迁移后对照（H007）：StaticRoute 比 0.9310 PASS；BindRoute 1.2197 与 MiddlewareChain 分配 +1B 两项 REJECT → **性能结论不可判定**，转独立项 U-P507-1（对照样本 /tmp/p5-07/after*.txt、base2/3.txt；基线自身 1232–2874 ns 大波动，尺寸类 ±1B 抖动）。交接口径：Phase 6 若触及热路径，须按共同硬条件重取同机六轮并跑 `python3 scripts/check_perf.py base candidate`。

## 3. Phase 6 最小材料对照表

| 材料 | 位置 | 状态 |
|---|---|---|
| 可核验版本与工具链记录 | 本文件头部 + docs/agent-queue.md H001–H017 | 就绪（未提交；提交/打标签需发布授权） |
| 新旧签名映射 | docs/api-migration.md（九构造器 options + validator 去反射 + Map 残余） | 就绪 |
| 同版本端点与 OpenAPI 快照 | docs/api-freeze/openapi-pre-migration.json（迁移前负例）；openapi-post-migration.json（迁移后真快照） | 就绪 |
| R1/R2 预期 | examples/order/authorization_matrix_test.go（20 格）、state_invariants_test.go（六迁移格+100 轮竞争） | 就绪（迁移后 -race 全绿） |
| R3 差异说明 | `ggo delta` 引擎+十样本（H011）；真快照 pre→post ErrInputProblem 拒判（input_problem≥5，x-source-digest 校验）；决策 2 允许的文档变化=components.securitySchemes 出现+protected 端点 security 从空对象改为具名 scheme | 就绪（对称检测未实现已登记） |
| 六轮基准原值及门禁记录 | 本文件 §2 + H006/H007 | 就绪（含不可判定独立项） |
| 首测协议与成本上限 | evals/PROTOCOL.md（冻结基线+脚本 SHA256 前 16 位+require-pairs=50）；X-02 WAIT | 就绪，数值待授权 |

## 4. 验收单 A1–A5 可供料状态（docs/acceptance-record.md；生产判定一律 UNKNOWN，不因本阶段改变）

| ID | 必交材料 | Phase 5 可供料 | 缺项 |
|---|---|---|---|
| A1 | 冻结清单、入口差集、两项分母 | docs/api-freeze.md §1-2（五路由+11 构造器）；docs/openapi.json 同实例导出 | 业务侧需求/场景分母（生产验收时填） |
| A2 | 行为矩阵、独立负例、线上与离线契约、迁移对照 | 20 格矩阵、六迁移格、100 轮竞争、TestContractParity、delta 引擎 | 生产流量对照 |
| A3 | 构建、四门禁、三条依赖检查、八项原则评审 | 全绿可复现（H015） | 八项原则人工评审记录 |
| A4 | 覆盖率、六轮原值、配对退化、代理与等价场景 | 89.4%、六轮原值、check_perf.py、U-P507-1 | 迁移后可判定对照（依赖重取基线） |
| A5 | 来源、制品摘要、双版本兼容、回退物、环境差异 | verify_release.sh 三态验证；go1.27.3 单工具链 | LICENSE/CONTRIBUTING/CHANGELOG/第三方声明/标签（发布资料，人工裁决）+ X-01 双工具链 |

## 5. 缺项清单（人工审定预期）

1. U-P507-1：迁移后基准不可判定——需同机重取基线六轮后由 check_perf 判定（非阻塞）。
2. 发布资料五件套 + 标签：缺 LICENSE、CONTRIBUTING.md、CHANGELOG.md、第三方声明、git tag——外部可安装项保持未达（X-01）。
3. X-02：开关两组 × 50 次首测（10 题）未授权，Phase 5 不报告任何提效数字；协议与校准（原始失败+参考通过 10/10）已冻结。
4. V-3（GGO003 范围裁决）与 kit/jobs OnStop 缓冲任务早退语义矛盾（H014 登记）：留待人工裁决。
5. 未解决独立项：Map required 校验 reflect.NewAt 残余（唯一豁免，H007）、ggo delta 对称检测（H011）、evals T 系 Worker 去重边界（H014）。

## 6. 阶段结论

- **本地通过**：构建+四门禁+依赖边界、TestAPIMigration、TestStrictAuthRejectsUnsetEndpoints、TestCreateOrderPermissionBoundary、TestExposure、TestRules、TestDiagnosticContract、map/docs 导出与五项契约测试、覆盖率 89.4%、校准 10/10、汇总器 50 对六维 7/7。
- **外部验证**：无（公开标签、公网模块下载、双工具链均属 X-01 授权范围）。
- **未获授权**：X-02 首测 100 条；git tag/发布；生产验收判定（acceptance-record 保持 UNKNOWN）。