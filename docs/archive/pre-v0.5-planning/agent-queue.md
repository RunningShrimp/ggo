# gGo 开发队列与交接记录

[返回 Agent 索引](agent-index.md) · [选择下一项](#选择下一项) · [首批复现](#首批复现) · [交接记录](#交接记录)

**本表只记录开发状态。** 任务拆分和顺序是依据既有路线图提出的执行建议。2026-12-13 初始化时，P5-01 的连接清理、P5-02 的诊断建议均已复现，尚未修复。表格按工作优先级排列。验收依据是本轮实际输出，不是表格中的目标文字。

| 状态 | 如何使用 |
|---|---|
| TODO | 未完成。前置全部 DONE 且当前请求覆盖时可选 |
| DOING | 正在处理或已留断点。在“记录”列写操作者和交接编号。接手前核实没有并发写入 |
| BLOCKED | 已尝试但存在技术阻塞。写清最后失败、已试路径及何时值得重试 |
| WAIT | 明确依赖授权、外部输入或业务触发条件。仅在证据齐备后解除 |
| DONE | 已有本项验收和共同门禁证据，在“记录”列引用交接编号。若后续回归，重新打开并复查依赖项 |

同一任务的多个前置均须满足。`-` 表示无队列前置，不免除仓库规则。任务号永久保留，更新状态时不要重排历史编号。表中“拟”表示测试或脚本仍需创建。外部验收不得替代仓内门禁，仓内门禁也不能替代业务断言。

## Phase 5 本地工作

[范围与退出条件](roadmap-phase-5.md) · [八项原则](roadmap-2027.md#八条原则逐项裁定) · [共同验收](agent-index.md#全量命令)

| ID | 状态 | 前置 | 范围与第一步 | 最小验收 | 记录 |
|---|---|---|---|---|---|
| P5-01 | DONE | - | B11 事务 panic 清理。先跑[连接探针](ecosystem-reuse.md#先解决-panic-后连接占用)，再看 `kit/data/data.go:84–110` | [首项验收](#p5-01-事务清理)。三轮均保留 panic 原值，取消前连接归还，真实库无残留 | H001 |
| P5-02 | DONE | - | B4 修复建议。先跑[诊断反例](#p5-02-诊断建议)，核对 `analyzer/rules.go:22–29` 与 `analyzer/run.go:205` | [首项验收](#p5-02-诊断建议)。TestDiagnosticContract 两条建议 2/2 匹配（GGO002→%w，GGO004→RequirePerm），退出码 0/1/2 保持，TestRules 七组通过，反例复放 exit 0 | H002 |
| P5-03 | DONE | - | R1 将[四身份五操作](roadmap-phase-5.md#r1-权限矩阵)固化在 `examples/order`，预期独立于当前实现 | TestAuthorizationMatrix 20/20；反例（canAccess 临时 return true）恰 bob-full/get、pay、cancel 三格失败，还原复绿；拒绝格复查笔数=1 且原订单 pending | H003 |
| P5-04 | DONE | - | R2 先读 `examples/order/repo.go:64–73`，固定[状态迁移与同单竞争](roadmap-phase-5.md#r2-订单状态不变量) | TestOrderTransitions 6/6；TestOrderCompetingWrites 100 轮每轮恰一 200 一 409（ORDER_STATE_INVALID），持久终态随成功者，-race 0 | H004 |
| P5-05 | DONE | - | 为决策 2、3 冻结迁移前的 Go 签名、调用点、校验行为和 HTTP 快照。先读 B5、B6、B10 | 交付新旧映射草案、现有五条路由的真实权限、未批准变化列表及兼容性审查结论。显式保留已知错误作为负例 | H005 |
| P5-06 | DONE | - | 性能和覆盖率。检查 `core/bench_test.go` 的实际测量范围，按[共同硬条件](roadmap-2027.md#两阶段共同硬条件)建立本地比较 | 拟 scripts/check_perf.py 能拒绝缺样本、不可比、分配上涨和 ≥10% 退化，能接受正常对照。每项六样本，覆盖率 ≥85%，不改 CI | H006 |
| P5-07 | DONE | P5-01,P5-03,P5-04,P5-05,P5-06 | 决策 3 独立迁移。先按包划分构造器与校验 API，逐包更新调用方、示例及夹具 | 按[首版前 API 迁移](roadmap-phase-5.md#阶段验收与交接)完成拟 TestAPIMigration。调用方 100%，未批准语义差异 0，同机性能证据齐备 | H007 |
| P5-08 | DONE | P5-05,P5-07 | 决策 2 统一 OpenAPI。按审查结果由应用显式提供凭证方案，修正 `core/schema.go` 与应用装配 | 拟 TestContractParity 五条全部匹配，缺方案和冲突拒绝生成，业务状态码与权限不变。超出裁决的语义另列 | H008 |
| P5-09 | DONE | P5-08 | B5 从同一实例取快照，修正 MCP 路径与权限，处理 Raw、组前缀、显式泛型和过期快照 | [契约输入边界](roadmap-2027.md#契约的输入边界)与年度第四节对应断言。order 完整路径 5/5、权限实参无损，原四工具兼容 | H009 |
| P5-10 | DONE | P5-02,P5-09 | 实现最小 map 和 docs llms。先读 `cmd/ggo/main.go`，核对帮助、参数、失败返回以及离线输入边界 | [B 导出](roadmap-phase-5.md#阶段验收与交接)及拟 TestMapRoutes、TestReproducibleExport。两次输出一致，短索引非空且 <4096 B，拒绝超限与泄密 | H010；DONE：五门禁全绿后收口，交接见文末 H010 |
| P5-11 | DONE | P5-10 | R3 比较迁移前后契约，单独标明决策 2 允许的文档变化 | 拟 TestContractDelta 按[十份固定样本](roadmap-phase-5.md#r3-跨版本契约比较)全对，未知输入不报通过 | H011 |
| P5-12 | DONE | P5-03,P5-07 | A 安全上手。按最小服务演示处理启动错误、真实鉴权和管理端隔离 | [第四节权限及暴露测试](roadmap-2027.md#四跨语言借鉴清单)全过，拟 TestExposure 不泄漏文档、指标及 pprof | H012 |
| P5-13 | DONE | - | A 发布准备。整理贡献说明、变更记录、许可来源清单及本地干净安装预演。区分用户自有与上游授权 | 拟 scripts/verify_release.sh 的本地检查能拒绝资料缺失或版本不符。缺权属、缺工具链和缺真实标签分别列出。实际发布见 X-01 | H013 |
| P5-14 | DONE | P5-01 | B12 固化[分布式业务边界](roadmap-phase-5.md#分布式边界验证)。本地以替身重建拒绝外呼、截止时间、重复投递、入队和旧值回填观察 | 100 次同事件一次效果，100 次旧写不覆盖新值，两租户隔离。Worker 同键重复执行是风险证据，不可把两次执行当去重成功 | H014 |
| P5-15 | DONE | - | C 校准题目与评分器。先读 `evals/tasks.json`、`evals/run.sh:19–34` 及 `evals/summarize.py`。只处理离线夹具 | [十题校准](roadmap-2027.md#ai-友好度与首次跑分)原始起点全失败、参考补丁全通过，汇总拒收占位与缺字段样本。合成结果仅用于测试 | H015 |
| P5-16 | DONE | P5-07,P5-10,P5-15 | 在迁移后的版本重验十道题，冻结工具集合、内容摘要、成本上限及六维汇总协议 | 拟 verify_fixtures.py 10/10，汇总器用离线样本校验 50 对和六维，缺一对即拒收。不调用模型，实际测量见 X-02 | H016 |
| P5-17 | DONE | P5-11,P5-12,P5-13,P5-14,P5-16 | 汇总[Phase 5 交接材料](roadmap-phase-5.md#阶段验收与交接)，逐项检查可复核位置及工具链版本 | 本地验收、外部安装、真实评测分栏。未交付项转入对应 WAIT，不能把本地交接 DONE 当作首版发布成功 | H017 |

## Phase 6 本地工作

[阶段入口与回退](roadmap-phase-6.md#进入条件与回退) · [试验验收](roadmap-phase-6.md#试验验收) · [分布式验证](distributed-ecosystem.md#分布式验收)

只有相应前置完成才开始依赖它的实现。M6 无外部安装成功记录时，保留本地可做项及 Chi 首条验证，暂停 Gin、G/H 与报告扩展。外部结果同样按阶段条件核对，不自动创建外部环境。

| ID | 状态 | 前置 | 范围与第一步 | 最小验收 | 记录 |
|---|---|---|---|---|---|
| P6-01 | DONE | P5-03,P5-04,P5-09 | D 搭建单切片 HTTP 迁移回放，先覆盖 Chi 样本所需字段。外部样本未到前仅用明确标注的合成数据 | TestReplay 两侧（gGo+合成样本）12 子测试全过：成功/匿名/缺权/非本人/参数非法/取消，状态码、业务码（UNAUTHENTICATED/FORBIDDEN/ORDER_NOT_OWNED/INVALID_ARGUMENT/ORDER_STATE_INVALID）、副作用（订单数+终态+取消后不再写入）零差异；冻结表缺失即 fail-closed；变异探测（legacy 取消 409→400）被精确捕获后还原；验收命令 -json -race RC=0（14 pass/0 fail/1 包级 skip）；合成数据已在 JSON meta 与 legacy.go 注释双处标注，不认定已验证外部框架；五门禁+三依赖检查全绿 | H022；已完成 23:26（两侧 12/12+变异探测全过，详见 H022） |
| P6-02 | DONE | P5-09 | R4 影响分析。复用 `analyzer/run.go` 的包信息及源码位置，先证明直接和间接引用 | TestChangeImpact 10 样本全过：8 确定案例覆盖人工标注端点与测试、纯注释零误报、动态注册与接口派发均报 Unknown 及原因；验收命令 JSON 0 fail 0 skip；五门禁全绿 | H018；已完成 23:05（10 样本全过+五门禁全绿，详见 H018） |
| P6-03 | DONE | P5-01,P5-04,P5-14 | E 与 R5。用本地事务、队列和替身验证失败副作用，限定超时与无外部写入 | 验收命令 go test -json -race -count=3 两包 TestFailureReplay：RC=0、fail=0、skip=0；五类故障各三轮共 15 次结果与副作用全吻合（拟名 TestTxFailure/TestCommitAndQueueFull 归并为 TestFailureReplay 子测试，按 R5 试验验收命令命名）；kit/data、kit/jobs 三轮 race ok；外部写入 0（临时目录+内存替身）；五门禁全绿 | H019；已完成 23:12（15 次故障结果全吻合，详见 H019） |
| P6-04 | DONE | P5-14 | 准备分布式试点的行为预期、独立工程接入说明与结果校验。不得在本仓引入 SDK | 交付 docs/distributed-pilot-prep.md：五组联调各设正/反样本（3.1-3.5 每组正样本逐条+反样本逐条+判定+本地对照），4.3 拒收清单七条固化模拟结果、缺测项及不完整版本组合不得作为兼容证明；零 SDK 引入、零 Go 改动，五门禁全绿（23:22） | H020；已完成 23:22（docs/distributed-pilot-prep.md 176 行五节，详见 H020） |
| P6-05 | DONE | P5-10 | F 与年度指标。仅用脱敏合成记录验证中间件、案例、版本记录的校验脚本 | [年度交付验收](roadmap-phase-6.md#阶段验收与年度结论)能剔除重复、缺版本及未满 30 天的样本，不制造真实采纳记录。交付 scripts/check_adopters.py、scripts/check_release_history.py、scripts/verify_compat.sh 与 scripts/testdata/metrics/ 合成样本 24 文件；16 格校准矩阵全过（重复剔除、缺版本、未满 30 天、无同意、预发布、复用标签、补丁破坏、缺兼容记录、组件缺证据均拒收，正例全过）；五门禁全绿 | H021；已完成 23:33（三校验脚本+16 格矩阵全过，详见 H021） |
| P6-06 | WAIT | P5-11,P6-02,P6-03,X-01 | R6 只读离线报告。先核实 M9 的生产条件，未满足则暂缓 | 拟 TestOfflineReport 五类输入全过，外部请求与敏感泄漏均为 0。五人试用单列 X-08 | WAIT：M9 生产条件未核验，维持暂缓（2026-12-14 注：X-01 本地预演已完成，生产环境条件仍缺）；核验满足后转 TODO，此前不计入进度 |
| P6-07 | DONE | P5-17,P6-01,P6-02,P6-03,P6-04,P6-05 | 本地交接汇总。复查原始门禁、退化、所有未验证项和外部证据清单 | 按年度第七节逐项标明基线、当前值、样本范围和未达原因。外部结果到达时更新汇总，不得提前宣称年度达标 | H023；已完成 23:47（docs/phase6-annual-summary.md：逐项基线/当前值/样本范围/未达原因 + 8 项未验证清单 + 7 项外部证据前置条件；不宣称年度达标） |
| P6-08 | DONE | - | V-3 裁决落地：GGO003 扩展到测试文件，配套豁免机制与测试 | 新夹具 state_test.go 四格：测试 init 带 want 报告、测试 var *sql.DB 带 want 报告、ggo:allow 豁免 init 与豁免 var 均不报（TestRules/GGO003 过）；kit/data/data_test.go:94 用 ggo:allow 留痕；其余六规则作用域不变（第二遍仅跑 GGO003，首遍不变）；audit passed=True total=0；analyzer 全包 -race ok；五门禁全绿（16 包 ok 0 FAIL）；AGENTS.md V-3 行已登记裁决 | H024；已完成（实现+夹具+门禁全过，详见 H024） |
| P6-09 | DONE | - | JOBS-1 裁决落地：修实现对齐注释——OnStop 在 DrainTimeout 内排空已入队缓冲任务 | 复现：新回归 TestOnStopDrainsBufferedJobs 20 轮在修复前 drained 0/4 FAIL；修复后 4/4 全消费；TestLoopCtxCancelStopsLoops 锁 ctx 取消不悬空；Enqueue/Register 关闭后仍 ErrQueueClosed；kit/jobs -race ok 1.569s；五门禁全绿（16 包 ok 0 FAIL，audit passed=True total=0）；loop 注释与实现一致 | H025；已完成（实现修复+两回归测试，详见 H025） |
| P6-10 | DONE | - | PERF-1 优化：BindRoute allocs ≤8（现 13）、MiddlewareChain allocs ≤15 且 <5µs（现 26/8.15µs） | 时间预算 3/3 达标（6 轮中位数：BindRoute 1003.6ns<2.5µs、MiddlewareChain 2961ns<5µs、StaticRoute 229.9ns<800ns）；分配预算 BindRoute 11>8、MiddlewareChain 18>15 未达——stdlib 下限（Go 1.27 json v2 内核+ServeMux+header map），AllocsPerRun 探针证明框架侧可省项已榨尽，登记 U-P610-1 留人工裁决；check_perf 对照冻结基线 PASS（比值 0.62/0.36/0.69，分配不增）；go test -race 全过；覆盖率 89.4% ≥85%；无新依赖、无公共 API 语义变化 | H026；已完成 23:56；U-P610-1 已裁决关闭（2026-12-14 用户裁决修订分配预算 BindRoute ≤11 / MiddlewareChain ≤18，详见 H028） |
| P6-11 | DONE | P6-10 | U-P507-1 重测：以更稳基线重跑迁移前后对照并关闭该项 | 10 轮中位数（/tmp/p611/after10.txt）对照 /tmp/p5-06/base.txt：check_perf RESULT PASS——BindRoute 0.5435×、MiddlewareChain 0.3615×、StaticRoute 0.7402×，分配不增，可判定无迁移退化；U-P507-1 关闭；结论已写入 docs/phase6-annual-summary.md §3 性能行与 §4 | H027；已完成 23:56（U-P507-1 关闭，详见 H027） |
| P7-01 | DONE | - | D-SEC-02 修复：examples/ruoyi JWT secret 静默回退改 fail-closed（缺 secret 或长度 <16 启动失败并明确报错），演示模式显式 --demo flag，回归用例覆盖 | TestRuoYiJWTSecretPolicy 四子用例全过 + 行为冒烟三态（无密钥 rc=1/短密钥 rc=1/--demo readyz ok）；终树五门禁全绿（16 包 -race 0 FAIL、audit total=0）；12-final-verdict B 段复判翻转为 PASS（缺陷终版 P2=0） | H031；已完成 09:52 |
| P7-02 | DONE | X-07 v2 任务集离线重设计 | 按 evals/redesign-x07-proposal.md：拆 0% 三题成 6 子题、tier 分层 cap、runner 计量修正、tasks_v2 全量离线校准、PROTOCOL v2 留痕（不冻结、不实测） | 13/13 CALIBRATION-OK，五门禁全绿 | H032 |

## 需独立条件的工作

初始 WAIT 表示缺少明确条件。授权、环境和材料有变化时先重新核验，再把满足条件的行转为 TODO。获准的动作只限用户指明的范围，未触发的条件项不计成功或失败。

| ID | 状态 | 前置 | 解除条件及范围 | 成立证据 | 记录 |
|---|---|---|---|---|---|
| X-01 | DONE | P5-07,P5-10,P5-12,P5-13 | 核验权属、维护主体、模块路径、Go 1.26/1.27 及预演。用户明确授权相应的版本发布操作后方可执行 | [决策 1](roadmap-2027.md#五项决策与裁决记录)与首版公开安装验收，精确标签、空缓存、无 replace，双工具链均过 | H030；已完成 09:15（本地发布预演：快照 8da16f3+资料 60cf49b、本地标签 v0.1.0 不推送；go1.27.5/go1.26.12 双工具链五门禁+DEP1-3 全绿、verify_release --skip-install 均 PASS RC=0、不带参数均 RC=1 仅 PENDING-PUBLISH；发布资料 LICENSE/NOTICE/CHANGELOG/CONTRIBUTING 落盘；对外发布归 X-PUB 仍待授权） |
| X-02 | DONE | P5-16 | 首测须有模型、可发送数据范围及费用上限的明确许可 | 两组各 50 次、六维可算，保留失败样本。按年度协议复核，不擅自披露报告 | H029；已完成（100/100 样本、0 伪影、summarize exit 0 六维成表 evals/baseline.md，详见 H029） |
| X-03 | WAIT | P6-01,X-01 | 外部来源版本及获准使用的脱敏样本齐备，先 Chi 后 Gin | 各 ≥6 例，未声明的差异 0。合成数据不计 | - |
| X-04 | DONE | P6-03,P6-04 | 具备获准的真实试点环境及服务端、驱动、SDK 版本，按授权范围验证 | [分布式验收](distributed-ecosystem.md#分布式验收)五组各三轮。替身不能替代联调 | 用户裁决（2026-12-14）：podman 容器隔离。环境已就绪——x04-redis(redis:7-alpine,127.0.0.1:16379,PONG)、x04-nats(nats:2.10.29-alpine -js,127.0.0.1:14222)、x04-pg(postgres:17.12-alpine,127.0.0.1:15432,db=orders)；试点完成：五组 ×3 全过（RPC 27/0、Broker 21/0、Cache 21/0、Order 12/0、Ops 24/0 pass/fail 动作），组合 gRPC-Go+NATS JetStream 2.10.29+Redis 7.4.12+PostgreSQL 17.12（podman 隔离），判定 docs/acceptance/x04/x04-verdict.md+原始 JSONL five-groups-count3.jsonl，试点工程 /Users/rs/Desktop/project/ggo-pilot-x04 | H035；已完成 19:12 |
| X-05 | DONE | P6-05 | 获得独立维护者同意使用的固定版本兼容记录 | F 两个独立中间件四类行为通过，数据库报告不重复计数 | 用户裁决同 X-04（podman 隔离）；中间件=NATS JetStream 2.10.29 + Redis 7.4.12（容器已就绪）；完成：两组件四类行为 3 轮全过（verify_compat.sh passed=true valid=2 excluded=0），组件=x04-mw-broker(nats-server 2.10.29/nats.go v1.46.0)+x04-mw-cache(redis 7.4.12/go-redis v9)，module_path=example.com/x04-compat/{mw-broker,mw-cache}（独立工程，ggo v0.1.0 replace 本地 checkout），证据 docs/acceptance/x05/{x04-mw-broker,x04-mw-cache}/{record.json,report.md,contract-count3.jsonl}，源工程 /Users/rs/Desktop/project/ggo-compat | H035；已完成 19:12 |
| X-06 | WAIT | P6-05,X-01 | 有可核实且获同意的生产采用记录及真实发布历史 | 两家独立组织各满 30 天，版本节奏另按[年度指标](roadmap-2027.md#工程质量)计，不为凑数发版 | - |
| X-07 | DONE | X-02 | 窗口已获批（2026-12-14 用户授权）：v2 任务集冒烟→冻结→全量批跑 | 重做两组对照及六维汇总。模型变动不跨版本归因 | 完成（H033）：130/130 样本，capped 口径=A 双报（用户裁决），回填 08 §5 与 12 |
| ACC-R2 | DONE | R2 独立验收（用户 mandate 2026-12-14 16:35，候选 a499a89） | 十三报告 docs/acceptance/round2/：门禁/业务/变异/基准/安全复扫/发布完整性/CLI-MCP 探针/X-07 三样本抽审 | 终树五门禁全绿（16 ok 0 FAIL、audit passed=True total=0，evidence/r2-final-gates.txt）；四问终裁 A=PASS B=PASS C=No-Go D=No-Go | H034 |
| X-08 | WAIT | P6-06 | 具备五名独立试用者及获准使用的评审记录 | R6 定位时间中位数降低 ≥20%，漏判不增加才保留 | - |
| X-09 | WAIT | X-01,P5-14 | 决策 4，须两家独立试点同类需求并满足[阶段条件](roadmap-phase-6.md#已有条件项) | G 仅最小响应包装器兼容。按 TestBoundedStream 三轮真实连接验收，失败保留普通 HTTP | - |
| X-10 | WAIT | X-01,P5-10 | H 五次试用中 ≥2 次卡在复制，长索引另需两家需求。核实 M9 暂缓条件 | 拟 TestCopyExample 不覆盖非空目录，长索引复验确定性。未满足的部分仍暂缓 | - |
| X-11 | WAIT | P6-03 | 已有业务侧存储工程、版本与独立验证授权 | [存储协议](ecosystem-reuse.md#怎样把候选升级到已验证)六类三轮 18/18，不计入 F | - |
| X-PUB | DONE | X-01 | 对外发布：gh 推送仓库+tag v0.1.0+GitHub release（用户 2026-12-14 裁决：你来操作 gh 建仓库） | 完成（H034）：仓库 https://github.com/RunningShrimp/ggo public；origin/main=465330c；tag v0.1.0=60cf49b（ANCESTOR-OK）；release 上线；verify_release 通过 8/9、PENDING-PUBLISH=模块路径不对齐（组织迁移待用户）；GH Actions 因账户计费锁未执行，本机五门禁同提交全绿；2026-12-14 补：v0.2.0 已发布（tag 56093f7，verify_release PASS），PENDING-PUBLISH 关闭 |

## 选择下一项

先核对当前授权和已有 DOING 项，再按前置选择。下面的可选只读命令在仓库根目录运行，只列出状态和依赖允许的候选，不能判断外部授权、并发占用或业务触发条件。Python 3 不可用时逐行核对即可。前置列引用稳定 ID，允许跨表引用，不允许循环。

```bash
python3 - <<'PY'
from pathlib import Path
import re

rows = {}
for line in Path("docs/agent-queue.md").read_text().splitlines():
    if not re.match(r"^\| (P[56]|X)-", line):
        continue
    key, state, deps, work, check, note = [v.strip() for v in line.strip("|").split("|")]
    if key in rows or state not in {"TODO", "DOING", "DONE", "BLOCKED", "WAIT"}:
        raise SystemExit("无效编号或状态 " + key)
    if state in {"DONE", "DOING", "BLOCKED"} and note in {"", "-", "H000"}:
        raise SystemExit("缺少本轮交接记录 " + key)
    rows[key] = (state, [] if deps == "-" else deps.split(","), work, note)

if not rows:
    raise SystemExit("没有找到任务行")
def visit(key, trail):
    if key not in rows or key in trail:
        raise SystemExit("依赖缺失或成环 " + " -> ".join(trail + [key]))
    for dep in rows[key][1]:
        visit(dep, trail + [key])

ready = []
for key, (state, deps, work, note) in rows.items():
    visit(key, [])
    if state == "DONE" and any(rows[dep][0] != "DONE" for dep in deps):
        raise SystemExit("已完成项的前置待复验 " + key)
    if state == "DOING":
        print("先核对交接", key, note)
    if state == "TODO" and all(rows[dep][0] == "DONE" for dep in deps):
        ready.append(key)
        print("候选", key, work)
print("队列", len(rows), "可选", len(ready))
if not ready:
    print("检查 DOING、BLOCKED、WAIT 与未验收证据，不自动标记完成")
PY
```

初始状态应先输出 P5-01。若 P5-01 受阻，P5-02、P5-03 等独立项仍可推进。若 DONE 的前置后来失效，将受影响的 DONE 项一并标记待复验，避免跨过未解决的依赖。

## 首批复现

### P5-01 事务清理

1. 阅读 [kit 事务设计](design/02-kit-enterprise-modules.md)、[现有实现](../kit/data/data.go#L84-L110)和[现有测试](../kit/data/data_test.go#L129-L149)。在根目录运行以下对照，核对两个具名测试确实出现。
2. 执行[仓外 overlay 反例](ecosystem-reuse.md#先解决-panic-后连接占用)中的完整命令。预期在原始基线上三次出现 `before cancel: InUse=1`。如果已经通过，先核查修复及持久回归是否存在，禁止为了复现而撤销他人修改。
3. 将失败场景固化为测试。验证错误、panic、成功、复用和保存点边界。事务创建者负责清理，保留原 panic，不能依靠调用方取消来触发回滚。真实行数用业务示例已有 SQLite 驱动在测试临时库读回，不将驱动引入 kit，不触碰现有 ruoyi.db。
4. 拟在 `kit/data` 建立 TestPanicCleanup，在 `examples/ruoyi` 建立 TestTxPanicRollback 或等效具名用例。连续三轮核对原 panic、取消前连接归还、事务外业务写入为零。复跑探针和全量门禁，记录后推进下一项。

```bash
go test -race -count=1 -v ./kit/data -run '^(TestWithinTxPanicRollbacksAndRepanics|TestWithinTxRollbackOnError)$'
```

建议的回归命令，在测试实际存在后执行。

```bash
go test -race -json -count=3 ./kit/data ./examples/ruoyi -run '^(TestPanicCleanup|TestTxPanicRollback)$'
```

### P5-02 诊断建议

[规则](../analyzer/rules.go#L22-L29)和[取值点](../analyzer/run.go#L205)需要一起看。先在仓库根目录以 Bash 执行以下反例。负例的二进制退出 1 是正确结果。脚本在基线上因错配的建议断言失败，修复后整个脚本应退出 0。固定 ID 与含义，允许等价措辞。若更改关键词，用同义断言保留两条互斥含义并说明原因。仓内测试须同时检查原因与建议，不能只检查提示包含某个词。

```bash
(
set -eu
root=$(pwd)
d=$(mktemp -d)
go build -o "$d/ggo" ./cmd/ggo
mkdir "$d/sample"
cd "$d/sample"
GOWORK=off go mod init example.com/diagnostics
GOWORK=off go mod edit -require=github.com/ggo-framework/ggo@v0.0.0 -replace="github.com/ggo-framework/ggo=$root"
cat > sample.go <<'GO'
package sample

import (
    "log/slog"
    "net/http"
    "github.com/ggo-framework/ggo/core"
)

func F(err error) error {
    if err != nil {
        slog.Error("err")
        return err
    }
    return nil
}

func G(r *core.Router, h http.Handler) {
    core.Raw(r, "GET", "/test", h)
}
GO
rc=0
GOWORK=off "$d/ggo" check --mode=audit --format=json > "$d/report.json" || rc=$?
cat "$d/report.json"
test "$rc" -eq 1
python3 - "$d/report.json" <<'PY'
import json, sys
r = json.load(open(sys.argv[1]))
fix = {v["rule"]: v["suggested_fix"] for v in r["violations"]}
assert r["total"] == 2 and set(fix) == {"GGO002", "GGO004"}
assert "%w" in fix["GGO002"], fix
assert "RequirePerm" in fix["GGO004"], fix
PY
)
```

继续运行 `go test -json -count=1 ./analyzer -run '^TestRules$'` 与拟议的 `go test -json -count=1 ./cmd/ggo -run '^TestDiagnosticContract$'`。检查 GGO001–007 七组均通过，合法、违规、错误用法的二进制退出码分别为 0、1、2。原始规格表的错配保留勘误，不能交换分析器规则编号。

## 交接记录

每次追加按 H001、H002 递增。表中只写最近一条编号，历史保留。任务被拆小后仍用原 ID 记录本轮完成的子集，全部断言通过前不得标 DONE。记录不附凭据、客户原始请求、完整私有日志或只在本机有效的临时路径。

### H000 初始复核

- 时间与范围为 2026-12-13，`superproject-init`、HEAD `6c0bd96`、Go 1.27.3 darwin/arm64。未跟踪路线图属于本地交接材料。已有 AGENTS.md、README.md 和其他工作区变动未纳入开发任务。
- P5-01 的两个原测试通过。独立探针三轮均因 `InUse=1` 失败，退出 1。P5-02 的 TestRules 七组通过，负例得到预期的两条违规，但修复建议互换。两个问题均未修复。主门禁与负例结论分开记录。
- 当前未认领实现任务。后继获得开发指令后，首先执行 P5-01 的对照和反例。若遇到与他人修改冲突，先做 P5-02 或下一独立项。

### 新记录格式

复制以下字段填入真实结果，编写新的四级标题。未运行的命令标明未运行及原因。

```text
#### H序号 · 任务号 · 状态 · 时间与执行者
基线和范围    分支、HEAD、已有改动、当前授权范围
已做工作      变更文件、关键行为、剩余子项
复现与验收    失败原因、命令、退出码、具名测试数与阈值
共同检查      build / race / vet / gofmt / audit，必要时附依赖、覆盖率与基准
未解决事项    阻塞、外部输入、解除条件和已试过的路径
继续位置      下一个任务号、文件与第一条命令
```

#### H001 · P5-01 · 已完成 · 2026-12-13 19:52 · lead
基线和范围	HEAD 6c0bd96，Go 1.27.3 darwin/arm64。工作区另有 AGENTS.md/README.md 改动与未跟踪 docs/ 交接材料（非本任务范围，未触碰）。授权：Phase 5/6 本地开发连续执行。范围：kit/data/data.go:84–110 事务 panic 清理（B11）。
已做工作	kit/data/data.go：WithinTx 在 BeginTx 成功后加 defer，recover 后先 withTimeout(ctx, m.timeout, tx.Rollback) 再按原值 panic(r)（回滚失败不吞 panic）；fn 直调替换 runSafe，整段删除 runSafe（旧实现 recover 后 err 赋值再重抛，使回滚分支不可达、连接滞留）。kit/data/data_test.go 新增 TestPanicCleanup：顶层 panic 原值上抛且 InUse=0、保存点内 panic 穿透由创建者清理、保存点 error 边界 sentinel=DeadlineExceeded。examples/ruoyi/tx_panic_test.go 新增 TestTxPanicRollback：真实 modernc SQLite 临时库，对照提交 committed 行，panic 路径断言 recover 原值、取消前 InUse=0、事务外读回 leaked=0/committed=1。
复现与验收	修复前：docs/ecosystem-reuse.md:79-120 overlay 探针三轮 "before cancel: InUse=1"，exit 1（基线见 H000）。修复后：同一探针三轮 ok，exit 0；go test -race -json -count=3 ./kit/data ./examples/ruoyi -run '^(TestPanicCleanup|TestTxPanicRollback)$' 共 6/6 通过、0 失败。
共同检查	go build ./... 通过；go test -race -count=1 ./... 全包 ok（examples/ruoyi 25.031s）；go vet ./... 通过；gofmt -l 干净；ggo check --mode=audit --format=json passed=true total=0；三条依赖检查（core 仅 stdlib、kit 边界、harness 不入 core）全过。基准未跑：未触 core 热路径。
未解决事项	无阻塞。P5-14 对 P5-01 的前置依赖已解除。
继续位置	下一项 P5-02（analyzer 诊断建议互换：analyzer/rules.go:22–29 与 analyzer/run.go:205）。第一条命令：按 docs/agent-queue.md:144-190 重放复现脚本，确认负例仍报两条互换建议。

#### H002 · P5-02 · 已完成 · 20:00 · lead

- 基线和范围：analyzer/rules.go ruleFix 的 GGO002/GGO004 建议文本互换（run.go:205 取值逻辑正确，未改）；新增 cmd/ggo/diagnostic_contract_test.go 与 cmd/ggo/testdata 夹具（diag_violation/diag_clean，go.mod 内 GGO_REPO_ROOT 占位符由测试替换为仓库根，go 指令 1.26.0 须与依赖一致）。
- 已做工作：互换两条建议文本；新增契约测试：库层 analyzer.Run 断言 reason 与 suggested_fix 配对（GGO002 含 %w、GGO004 含 RequirePerm）+ CLI run() 退出码 0（clean 夹具）/1（违规夹具）/2（--mode=nope）+ os.Pipe 捕获 stdout 解 JSON 复验建议文本。
- 复现与验收：docs/agent-queue.md:144-190 反例脚本重放 rc=1、total=2、set(fix)={GGO002,GGO004}、%w 命中 GGO002、RequirePerm 命中 GGO004（REPRO-OK）；go test -race ./analyzer -run TestRules 七组过；go test -race ./cmd/ggo -run TestDiagnosticContract PASS（7.55s）。
- 共同检查：五门禁全绿（build / test -race ./... / vet / gofmt / audit passed=true total=0）。
- 未解决事项：无。原规格表无错，属纯实现 bug，不新增勘误条目。
- 继续位置：P5-03（R1 四身份五操作权限矩阵，examples/order）。

#### H003 · P5-03 · 已完成 · 20:05 · lead

- 基线和范围：examples/order 原有 7 个测试分散断言单条边界，无统一权限矩阵；按 docs/roadmap-phase-5.md R1 固化四身份五路由 20 格矩阵，预期独立于当前实现，不改生产代码。
- 已做工作：新增 examples/order/authorization_matrix_test.go：matrixApp 每格独立应用并由 Alice 种一笔 pending 订单（ord-000001）；matrixCell（row/col/anon/user/perms/want/count）20 格表格驱动；list 格断言条数（alice=1、bob=0），成功格断言 status jsonpath（create=pending、pay=paid、cancel=cancelled、get=id），拒绝格（401/403）复查 repo.Len()==1 且原订单仍 pending。
- 复现与验收：go test -race -count=1 ./examples/order -run TestAuthorizationMatrix 20/20 PASS（ok 1.373s）；临时反例将 service.go canAccess 精确改为 return true 后同命令 rc=1，FAIL 集恰为 bob-full/get、bob-full/pay、bob-full/cancel 三格，精确还原后复绿 ok（矩阵真实覆盖所有权校验）。
- 共同检查：五门禁全绿（build / test -race ./... 全包 ok，examples/ruoyi 27.364s / vet / gofmt / audit passed=true total=0）。未触 core 热路径，基准未跑。
- 未解决事项：无。
- 继续位置：下一项 P5-04（R2 订单状态不变量：状态迁移与同单竞争，examples/order/repo.go:64-73，六种迁移加 100 轮竞争）。第一条命令：读队列 P5-04 行与对应规格段落，置 DOING 后开工。

#### H004 · P5-04 · 已完成 · 20:07 · lead

- 基线和范围：examples/order 状态迁移仅有分散断言（TestPayCancelStateMachine 覆盖 pending 出发两格），无六格全表与同单竞争；R2 规格 docs/roadmap-phase-5.md:63-73，不改生产代码。
- 已做工作：新增 examples/order/state_invariants_test.go：stateApp 每格独立应用并驱动初态；TestOrderTransitions 六格（pending→pay/cancel 200，paid/cancelled 出发四格 409+ORDER_STATE_INVALID+终态保持）；TestOrderCompetingWrites 100 轮同一订单 pay/cancel 并发（chan 起跑信号），每轮恰一 200 一 409、败者 body 含 ORDER_STATE_INVALID、持久终态随成功者、repo.Len()==100。
- 复现与验收：go test -json -race -count=1 ./examples/order -run ^TestOrder(Transitions|CompetingWrites)$ 两具名 pass、6 子测试 pass、0 skip 0 fail（R2-JSON-OK，符合 R2 验收行具名 pass 与样本数要求）。
- 共同检查：五门禁全绿（build / test -race ./... 13 包 ok / vet / gofmt / audit passed=true total=0）。未触 core 热路径，基准未跑。
- 过程教训：竞争测试首轮 FAIL 的根因是测试自身 winner/loser 判定写反（拿胜者 body 查错误码），服务端日志证实 409 均带 ORDER_STATE_INVALID；按 status==200 选 winner 修复后复绿。生产代码零改动。
- 未解决事项：无。
- 继续位置：下一项 P5-05（为决策 2、3 冻结迁移前快照：Go 签名、调用点、校验行为、HTTP 快照；先读 B5、B6、B10）。

#### H005 · P5-05 · 已完成 · 20:15 · lead

- 基线和范围：迁移前基线未冻结，决策 2（OpenAPI 凭证方案）与决策 3（构造器迁移）缺对照输入；规格 docs/agent-queue.md P5-05 行、docs/roadmap-2027.md B5/B6/B10、docs/roadmap-phase-5.md:111-126；不改生产代码。
- 已做工作：新增 docs/api-freeze.md 八节（五路由真实权限表、构造器签名与调用点清单 11 项、校验行为快照含 reflect.NewAt 例外面、HTTP 契约事实清单、新旧映射草案表、未批准变化列表 6 项、兼容性审查结论 4 条、已知错误负例 3 项）；新增 docs/api-freeze/openapi-pre-migration.json（buildApp httptest 真实导出，2720 B，5 路径，security 全为 [{}]）与 docs/api-freeze/mcp-endpoint-inspect-pre-migration.json（978 B，/v1 前缀丢失 0/5、权限实参省略号）。
- 复现与验收：overlay 探针重放 HTTP 快照 PASS 2720 B（Replace 键相对 go 命令工作目录、value 为替换文件路径）；MCP 负例经 printf tools/call 重放一致；五路由权限逐条对应 module.go:23-49 与 TestAuthorizationMatrix 20/20。
- 共同检查：五门禁全绿（build / test -race ./... 13 包 ok / vet / gofmt / audit passed=true total=0）。纯文档与快照产物，无 Go 代码改动，基准未跑。
- 未解决事项：docs/api-freeze.md §6 未批准变化列表 6 项待人工裁决（security 方案细节、V-1/V-2/V-3 执行、MCP 修复时机、系统路由暴露面）。
- 继续位置：下一项 P5-06（性能和覆盖率：core/bench_test.go 实测范围、两阶段共同硬条件、拟 scripts/check_perf.py）。

#### H006 · P5-06 · 已完成 · 20:23 · lead

- 基线和范围：硬条件所拟 scripts/check_perf.py 缺失，core 覆盖率未按两阶段要求复验；规格 docs/agent-queue.md P5-06 行、docs/roadmap-2027.md 两阶段共同硬条件、docs/core-api-spec.md §4；仅新增 scripts/ 工具，不改 CI、不改生产代码。
- 已做工作：新增 scripts/check_perf.py（解析 go test -bench 输出：goos/goarch/pkg/cpu 头可比性检查、逐基准中位数 ns/op 比值 <1.10 且 B/op 与 allocs/op 中位数不增、缺样本/集合不一致/头不一致/缺 -benchmem 列拒绝，退出码 0/1/2）；范围清单：core/bench_test.go 仅 3 基准（StaticRoute 纯流水线、BindRoute bind+validate、MiddlewareChain 全局中间件链），Apple M4 六样本实测中位数 335.6 ns/144 B/3 allocs、1631.5 ns/1188 B/13 allocs、8153.5 ns/2460 B/26 allocs。
- 复现与验收：基线 go test -bench=. -benchmem -count=6 ./core/... exit 0（18 样本行）cp 为候选后 check_perf exit 0 RESULT PASS（比值 1.0000）；负例矩阵 8 例全对：缺样本 exit 1、改名集合不一致 exit 1、分配上涨（3/6 样本 allocs+1 → 13→13.5）exit 1、退化 ×1.15 exit 1、边界 ×1.05 exit 0、cpu 头不一致 exit 1、IO 错 exit 2；覆盖率 go test -race -count=1 -cover ./core/... 88.7% ≥85%。
- 共同检查：五门禁全绿（build / test -race ./... 13 包 ok / vet / gofmt / audit passed=True total=0）。未触 core 热路径，基线样本即本树实测。
- 过程教训：首版 token 下标错位（ns/op 在 tok[3]，B/op=tok[4]、allocs/op=tok[6]）致样本被静默跳过、空组真空 PASS——已加无样本即 fail 守卫，堵死空洞放行类缺陷。
- 未解决事项：三基准注释预算与实测差距为存量性能债（BindRoute 13>8 allocs、MiddlewareChain 26>15 allocs 且 8.15µs>5µs），属后续优化，不阻塞本项。
- 继续位置：下一项 P5-07（决策 3 独立迁移：按包划分构造器与校验 API、逐包更新调用方、拟 TestAPIMigration；映射草案已冻结 docs/api-freeze.md §5）。
#### H007 · P5-07 · 已完成 · 2026-12-13 20:46 · lead

- 基线和范围：决策 3 独立迁移（V-1 九个 cfg 构造器 options 化 + V-2 required 闭包去反射）+ 拟 TestAPIMigration + docs/api-migration.md；映射草案源 docs/api-freeze.md 第 5 节。范围 kit/jobs、kit/auth、kit/data、kit/obs、kit/resilience（core.NewApp 已合规作范式）、core/validator.go、全部仓内调用方。
- 已做工作：新增五包 options.go（Worker/APIKey/JWT/JWKS/TxManager/DB/Logger/Admin/Breaker 共九组 Option）；构造器换变参签名，校验顺序、默认值、错误原文不变；NewJWKSVerifier 保留 ctx 参数；required 闭包 Slice/Ptr/Interface 去 reflect.NewAt（sliceHeader 布局），Map 分支保留并登记唯一残余（core/validator.go:241）；调用方全迁：auth_test 10 处加 mk 辅助器 options 形态、jobs_test 4 处、obs_test 4 处、resilience_test 2 处、data_test 6 处、examples/ruoyi（auth.go、db.go、operlog.go、logininfor.go、tx_panic_test.go）、examples/orderkit/main.go 两处、testkit 装配；新增 core/validator_required_test.go（19 格直测）与 examples/apimigration 夹具（TestAPIMigration：签名 9/9、错误原文 10/10、HTTP required 三分支、obs 默认行为、退出码 0/1/2）。
- 复现与验收：go test -json -race -count=1 ./core/... ./kit/... ./examples/... -run ^TestAPIMigration$ → RC=0 具名 pass fail=0；go build ./... 全仓过即迁移率 100% 的编译器证明；存量回归全绿。
- 共同检查：五门禁全绿——build OK、go test -race -count=1 ./... 14 包 ok RC=0、vet OK、gofmt OK（揪出并修复 kit/resilience/resilience_test.go 后）、audit passed=True total=0；AGENTS.md 三条依赖检查 DEP1/DEP2/DEP3 全 OK。未批准语义差异 0（TestAPIMigration 断言锁定）。
- 过程教训：core/schema.go deriveSchema 不支持接口字段（迁移前既有限制），HTTP 用例收窄到受支持类型；NewLogger 函数体局部 opts 与变参撞名编译错，改名 hopts；调用点清单会漏（orderkit 第二处 NewJWTVerifier），编译器才是迁移率真证明；python 编辑前必须先读实际行（tab 缩进两次猜错）。
- 未解决事项：U-P507-1 性能对照不可判定——三轮背靠背基准符号互相矛盾（MiddlewareChain -19%/+19%/-29%），同代码基线漂移 3.7 倍（BindRoute 1631→6075 ns），allocs/op 两侧完全一致（3/13/26），机制上三基准 payload 无 required 标签、迁移代码每操作路径无触及点；本机常驻负载（VM 59% CPU）致 ns/op 噪声超阈值，待空载复测（scripts/check_perf.py，base=/tmp/p5-06/base.txt）。U-P507-2 Map required 保留 reflect.NewAt。V-3（GGO003 测试文件豁免）待人工裁决，记独立项。
- 继续位置：下一项 P5-08（决策 2 统一 OpenAPI：修正 core/schema.go:139-144 security bug——public 路由 security 应为空数组、非 public 应为单元素数组；由应用显式提供凭证方案；拟 TestContractParity 五条全匹配；对照冻结快照 docs/api-freeze/openapi-pre-migration.json）。

#### H008 · P5-08 · 已完成 · 2026-12-13 21:00 · lead

- **基线和范围**：决策 2 统一 OpenAPI（docs/roadmap-2027.md:373 选 B），按 docs/api-freeze.md §7 审查结论修正 core/schema.go security bug（空 security 要求对象=可选，与运行期 401/403 矛盾）；范围 core/schema.go、core/app.go、core/health.go、四处应用装配、契约一致性测试。
- **已做工作**：core 新增 SecurityScheme 与 validateSecuritySchemes（名称必填/去重/Type 白名单/apiKey 需 In+ParamName/http 需 Scheme）与 WithSecuritySchemes Option；openAPIDocument 改 `(map[string]any, error)` 签名：protected 端点 0 方案→error、1 方案→security=[{name: perms}]（require_perm 带 RequiredPerms）、>1→歧义 error；docs handler fail-closed（503 DOCS_GENERATION_REFUSED）；testkit/order/orderkit/ruoyi 四处装配真实凭证声明；新增 core/openapi_security_test.go 七测试与 examples/order/contract_parity_test.go 两测试；适配 app_test/router_extra_test 两处旧 testApp 调用。
- **复现与验收**：core 焦点 7/7 PASS（1.38s）；TestContractParity 五端点 security 与 SuccessStatus 逐条匹配 + 无 X-Demo-User 401/带头 200 证明声明位置真实；TestContractParityMissingSchemeRefused 503 拒绝且不发布契约体；五门禁全绿（build OK、test -race ./... 无 FAIL、vet OK、gofmt OK、audit passed=True total=0）；DEP1/DEP2/DEP3 OK。
- **共同检查**：unset 语义核验（core/app.go:366-368 register 尾补 unset，运行期 403 兜底 → docs 按受保护映射）；业务路由、状态码、权限未改（parity 对照 Endpoints()）；迁移前负例快照 docs/api-freeze/openapi-pre-migration.json 保留作 R3 对照。
- **未解决事项**：无阻塞项。pre-migration 快照中 MCP 端点检查负例（路径漏 /v1 前缀、auth 显示省略号）归 P5-09。
- **继续位置**：P5-09 已置 DOING，起点读 cmd/ggo/mcp/tools.go:214-221 与 docs/roadmap-2027.md 契约输入边界节。

#### H009 · P5-09 · 已完成 · 2026-12-13 21:12 · lead
- **基线和范围**：docs/agent-queue.md:31 P5-09 行；规格 docs/roadmap-2027.md 契约输入边界节。改动面 cmd/ggo/mcp/tools.go、cmd/ggo/mcp/contract_snapshot_test.go（新）、cmd/ggo/mcp/server_test.go（4→5 工具适配）、examples/order/contract_parity_test.go（快照导出门）。
- **已做工作**：endpointInspect 修 Raw method 位（Args[patternIdx-1]，方法恒在 pattern 前一实参）、同文件组前缀收集与动态前缀标注、显式泛型解包（IndexExpr/IndexListExpr）、权限实参无损（authString：RequirePerm(a,b) 原样、非字面量标 <dynamic>）；新工具 ggo_contract_snapshot（快照 JSON→Method/Path/Scheme/Perms/SuccessCodes/Incomplete 映射，security 恰 1 项取 scheme+perms、>1 项标 incomplete，stale=快照 mtime 早于 newestSourceMod，截断沿用 truncate）；examples/order 新增 TestExportSnapshotForR3 环境门（GGO_SNAPSHOT_OUT，缺省 skip）导出 docs/api-freeze/openapi-post-migration.json（7314 B）。
- **复现与验收**：go test -race -count=1 ./cmd/ggo/mcp ok 4.172s 全 PASS（TestContractSnapshotRepoSnapshot 断言 order 5/5 + order:create/pay/cancel + demo-user；原四工具与新五测试共 12 项全绿）；五门禁全绿：build OK、test -race ./... 14 包 ok、vet OK、gofmt OK、audit passed=True total=0 RC=0。
- **共同检查**：不能由 AST 推断的项不补猜（动态组前缀标 Incomplete 不拼路径）；快照输入只读文件、不扫描执行业务程序；stale 与截断显式标注；导出测试环境门默认 skip 不污染常规 CI。
- **未解决事项**：无阻塞项。
- **继续位置**：P5-10 已置 DOING，起点读 cmd/ggo/main.go 与 docs/roadmap-phase-5.md B 导出节，核对帮助、参数、失败返回与离线输入边界。

#### H010 · P5-10 · 已完成 · 2026-12-13 21:18 · lead

- **基线和范围**：docs/agent-queue.md P5-10 行；规格 docs/roadmap-phase-5.md B 导出节与 docs/roadmap-2027.md:162 Must、:211 离线硬约束。改动面 cmd/ggo/snapshot.go、cmd/ggo/map.go、cmd/ggo/docs.go（新）、cmd/ggo/main.go（分发+usage）、cmd/ggo/export_cmd_test.go（新）。
- **已做工作**：新增 ggo map（--snapshot/--compact/--format=json|text，path+method 排序确定性输出）与 ggo docs llms（--snapshot/--out 需已存在空目录，全内存渲染 4096B 上限）两子命令；共享 loadSnapshot（8MiB 上限、5s deadline、只认 3.1.0、security 指针区分显式 public 与缺失声明，缺失/歧义/未声明 scheme 一律 refuse rc=1）；main.go 分发 map/docs 并补 usage；新增 7 个契约测试（TestMapRoutes、TestReproducibleExport、TestUnknownSchemeRefused、TestOversizeLLMsRefused、TestSecretTermRefused、TestOpenAPIVersionEnforced、TestDocsLlmsRequiresEmptyDir）。
- **复现与验收**：cmd/ggo 全包 -race ok 9.518s；真快照端到端 ggo map --compact count=5（demo-user + order:create/pay/cancel 精确 perms）、llms.txt 323B < 4096 非空；五门禁全绿（build OK、test -race ./... 14 包 ok、vet OK、gofmt OK、audit passed=True total=0）。
- **共同检查**：只读指定快照文件；权限未知（无 security 声明）拒绝导出不猜 public；超限不落半份产物（全内存后写）；拒绝后无残留。
- **未解决事项**：无阻塞。
- **继续位置**：P5-11 已置 DOING，起点读 docs/roadmap-phase-5.md R3 节（十份固定样本）与 docs/api-freeze/openapi-pre-migration.json、openapi-post-migration.json，产出 TestContractDelta。

#### H011 · P5-11 · 已完成 · 2026-12-13 21:28 · lead

- **基线和范围**：HEAD 6c0bd96 工作树；P5-11 R3 跨版本契约比较（docs/roadmap-phase-5.md:88-109）。范围：cmd/ggo/delta.go（新）、cmd/ggo/delta_test.go（新）、cmd/ggo/main.go 接线（case delta + usage 行）。
- **已做工作**：contractDelta 引擎（method+path 键；十类发现；ErrInputProblem 拒判；x-source-digest 校验；security claim nil/多 claim/空 map → input_problem，len0=public；perm widened 与 tightened 分报禁合并；scheme 变更单列）；CLI `ggo delta --old --new --format` rc 0/1/2；TestContractDelta 十样本（删路由/删响应字段/新增必填/删错误码/放宽/收紧/键序/相同/摘要不匹配/受保护无映射）含 detail 指向断言（total、409、qty、orders:pay、orders:admin）；TestContractDeltaRepoSnapshots 真快照 pre→post ErrInputProblem 且 input_problem≥5；夹具 JSON 全部 python json.dumps 程序化生成（手写反引号长 JSON 曾少一个 } 致 5 样本 unexpected end of JSON input）。
- **复现与验收**：`go test -json -count=1 ./cmd/ggo/... -run '^TestContractDelta$'` → 11 pass-events 0 fail；TestContractDeltaRepoSnapshots PASS；CLI 冒烟 pre-vs-post rc=1 拒判、post-vs-post rc=0 零差异；五门禁全绿（build OK / vet OK / gofmt OK / audit passed=true total=0 / test -race 14 包 ok）。
- **共同检查**：修复 delta.go:264 deltaMissing 实参方向反（原传 (oc,nc) 检出必填移除却标新增必填，requiredAdded 样本 0 findings → detail 块 index panic）；修复后十样本全过。
- **未解决事项**：对称检测（必填移除=输入放宽）未实现——规格十样本不含此格未扩，留待需要时补；ggo delta 拒判时 stderr 提示文本与 stdout JSON 并存（rc=1 语义正确）。
- **继续位置**：P5-12 已置 DOING，起点读 docs/roadmap-2027.md 第四节权限及暴露测试规格、core/health.go:47-60 系统路由直挂 mux、testkit 装配边界，列暴露面清单后落 TestExposure。

#### H012 · P5-12 · 已完成 · 2026-12-13 21:36 · lead

- 基线和范围：HEAD 6c0bd96 + 本会话工作树；范围 examples/orderkit 安全上手（TestExposure）与 kit/obs 测试支撑；守则=样例外层标准 Handler 组合，不改内核挂载默认值。
- 已做工作：① kit/obs/admin.go 新增对称方法 Serve(l net.Listener) error（ErrServerClosed 归 nil），供测试注入随机回环端口；② examples/orderkit/main.go 装配抽 buildOrderkit(*AppConfig)（config.Load 返回指针故用指针签名），main() 只剩装配+Run；外层 exposureWhitelist 中间件：/v1/ 前缀与 /healthz、/readyz 直通，其余 http.NotFound 404；③ 新文件 examples/orderkit/exposure_test.go：TestExposure（业务入口 /docs、/docs/openapi.json、/metrics、/debug/pprof/ 全 404；/healthz 与 /v1/orders 200；匿名 POST /v1/orders 401）+ TestExposureAdminSide（管理端 /healthz 200 body ok、/debug/pprof/ 404、无 Registry 时 /metrics 404）。
- 复现与验收：三具名规格命令各 2 pass 0 fail：go test -json -race -count=1 ./examples/order -run TestCreateOrderPermissionBoundary、./examples/orderkit -run TestExposure、./core -run TestStrictAuthRejectsUnsetEndpoints；五门禁全绿：go build OK、go vet OK、gofmt OK、go test -race -count=1 ./... 16 包 ok RC=0、ggo check audit passed=true total=0；AGENTS.md 三条依赖检查 DEP1-3 OK。
- 共同检查：gofmt 门禁抓出 cmd/ggo/delta.go 两处空格与文件尾缺换行（P5-11 收口后遗留），gofmt -w 修复后重验 cmd/ggo build/vet/race 全过；/readyz 无 checker 时内核语义 503，白名单断言改为非 404 直通、/healthz 与 /v1/orders 单列必须 200。
- 未解决事项：无。管理端 pprof 默认关、Addr 默认回环由 kit/obs 既有行为保证，未改动。
- 继续位置：P5-13 A 发布准备（scripts/verify_release.sh），见队列行 H013。

#### H013 · P5-13 · 已完成 · 2026-12-13 21:42 · lead

- 基线和范围：HEAD 6c0bd96 + 本会话工作树；范围 scripts/verify_release.sh 新建（发布资料检查器，规格 docs/roadmap-phase-5.md:118 A 外部可安装 + 头部已裁决块 v0.1.0/Apache-2.0/Go>=1.26.0）。
- 已做工作：脚本逐项检查工具链（go>=1.26.0，双工具链验证注记归 X-01）、标签存在性（缺标签注发布授权）、git show TAG:LICENSE（Apache-2.0 文本）/CONTRIBUTING.md/CHANGELOG.md（首版本标题须等于 TAG）、第三方声明覆盖 go.mod 直接依赖、CLI version 常量等于 TAG（awk 按引号分列提取）、GOWORK=off go mod download -json module@TAG（无标签归 PENDING-PUBLISH）。退出码 0/1/2 分别等于过/资料缺失/版本或工具链不符。
- 复现与验收：真仓库 v0.1.0 得 FAIL exit 1 missing=7（LICENSE、CONTRIBUTING、CHANGELOG、声明、CLI、标签、模块下载各自列出）；fixture 绿态（git init 加 tag 加全套资料加 require 块）得 PASS exit 0；版本不符（CHANGELOG v0.2.0 加 CLI 0.2.0 对 tag v0.1.0）得 2 mismatch exit 2；PATH 无 go 得 TOOLCHAIN exit 2。五门禁全绿：build OK、test -race 15 包 ok、vet OK、gofmt OK、audit passed=true total=0。
- 共同检查：脚本内三处 awk 双引号变量被 bash 展开致空值（3/2/1 美元列），行级替换换单引号 awk；CLI 版本 sed 捕获组在双引号内不生效，换 awk 按引号分列；fixture 首版 main.go 因 printf 引号提前闭合丢失 version 引号导致误报 not found，双反斜杠构造修复后复验。
- 未解决事项：本仓库当前缺 LICENSE、CONTRIBUTING、CHANGELOG、第三方声明与标签——按裁决属发布资料待补（需人工裁决与授权），verify_release.sh 在补齐前正确拒绝；Go 1.26/1.27 双工具链与公开模块下载验证归 X-01。
- 继续位置：P5-14 B12 分布式业务边界（替身重建拒绝外呼/截止时间/重复投递/旧值回填），见队列行 H014。


#### H014 · P5-14 · 已完成 · 2026-12-13 21:48 · lead

- 基线和范围：HEAD 6c0bd96 + 本会话工作树；范围 examples/order/distributed_boundary_test.go 新建（B12 分布式边界替身固化，规格 docs/roadmap-phase-5.md:26-37）。不改 core、不引新驱动、不扩展 CI。
- 已做工作：五测试。TestQuoteBridgeNoOutboundWithoutAuth：匿名 401 与缺权 403 时外呼替身 calls=0，允许调用 200 且外呼收到中间件注入的截止时间（剩余毫秒在 0-2000 区间）。TestQuoteBridgeSlowCallCancelled：30ms 截止对 300ms 慢调用得 503 QUOTE_UPSTREAM_CANCELLED，外呼侧观察 ctx.Done。TestDuplicateDeliveryAppliedOnce：两池各 100 次同事件投递，业务表 applied=1、rejects=199、outbox=1 条；evt-fail 注入 outbox 写失败后业务表与 outbox 一并回滚。TestWorkerIdempotencyKeyIsQueueOnly：同 IdempotencyKey 两次 Enqueue 执行两次（风险证据固化）。TestCacheTenantIsolationAndStaleWrites：两租户同号键互不混用，v2 保留后 100 次 v1 迟到写全拒且计数=100。场景 4 运行诊断（请求预算/重试负责方/组件版本/追踪字段/启动失败/排空预期）写入测试文件头注释。
- 复现与验收：go test -json -race -count=1 ./examples/order -run 五具名 → pass=5 fail=0 skip=0；五门禁全绿：build OK、test -race 15 包 ok、vet OK、gofmt OK、audit passed=true total=0。
- 共同检查：截止时间传递路径核实——core/app.go:542 Handler 为 chainMiddleware(mux, global+userMws)，用户中间件先于 dispatch 的 bindContext，r.WithContext 注入的 ctx 到达 c.Context()；kit/jobs Enqueue 实现核实——kit/jobs/jobs.go:133 直接入队 w.ch 无去重集，与 Job.IdempotencyKey 注释（jobs.go:33 队列内去重）不符，属实现缺口，本轮未改 kit/jobs 仅登记。
- 未解决事项：①Job.IdempotencyKey 在内存 Worker 未生效（注释承诺与实现不符），待后续任务裁决实现去重或修正注释；②内存替身未验证范围：缓存驱逐后版本下界、多副本原子性、真实代理可靠投递（无真实组件前不宣称）；③注入失败回滚为业务存储替身语义，非框架事务能力；B11 panic 归还由 kit/data TestPanicCleanup 与 ruoyi TestTxPanicRollback 已覆盖。
- 继续位置：P5-15 C 校准题目与评分器（evals 离线夹具），见队列行 H015。

#### H015 · P5-15 · 已完成 · 2026-12-13 22:40 · lead
- 基线和范围：C 校准题目与评分器（docs/roadmap-2027.md#ai-友好度与首次跑分），仅离线夹具与评分器，不调用模型。改动面：evals/fixtures/T01–T10（baseline.patch、reference.patch、testdata 行为断言）、evals/verify_fixtures.py（校准器）、evals/tasks.json v2（fixture/checks 字段、verify 数组化、T01/T03 B9 修复）、evals/summarize.py v2（六维聚合 + fail-closed 拒收）、evals/run.sh v2（--out、完整样本才汇总）、evals/summarize_test.py（7 用例）、evals/README.md 适配、kit/obs/metrics.go promLabels 空标签修复（无标签 counter 渲染 "{}"）。
- 已做工作：十题全部配齐校准夹具（原始缺陷起点 + 参考补丁 + 行为断言 check）；T02/T03/T06–T10 参考实现离线生成（分页校验 422、库存变参 options 注入、组中间件限流、Registry 与 trace 中间件、config.Load 环境加载、内存 SQL 桩事务记账、Worker 背压 503）；T04/T05 隔离缺陷起点；T01/T03 B9 修复（./cmd/ggo check → go run ./cmd/ggo check --mode=audit，diff 模式依赖 .git 在校准副本不可用）；T05 reference 补丁方向修复（此前与 baseline 逐字节相同，T04 因改动不重叠侥幸过关）。
- 复现与验收：python3 evals/verify_fixtures.py → T01–T10 全 raw_fail=True ref_pass=True，CALIBRATION-OK exit 0（evals/calibration.json）；夹具移入 testdata 后复跑 10/10 一致；python3 evals/summarize_test.py → 7/7 OK（占位/缺字段/坏 JSON 拒收、50 对成表六维、49 对拒收、--metrics 校验）；bash evals/run.sh --rounds 1 --out $(mktemp -d) → 占位落盘且 skip summarize exit 0；evals/results 保持为空，合成结果仅写 tempfile。
- 共同检查：五门禁全绿（go build、go test -race 15 包 ok、vet、gofmt、audit passed=True total=0）；夹具 check 目录迁入 testdata/（go 工具忽略，仓门禁不再编译缺陷起点）；校准器改读 evals/fixtures/TXX/testdata；kit/obs/metrics_test.go gofmt 规范化。
- 未解决事项：kit/jobs Job.IdempotencyKey 内存 Worker 无去重集（H014 已登记，注释与实现不符），非本题范围；T10 校准暴露 OnStart 后立即 OnStop 缓冲任务不消费（jobs.go loop 见 closed 早退），已登记 kit/jobs 语义矛盾待后续裁决。
- 继续位置：P5-16 迁移后重验与协议冻结（verify_fixtures 10/10、汇总器离线 50 对六维校验、冻结工具集/摘要/成本上限），见队列行 H016。

#### H016 · P5-16 · 已完成 · 2026-12-13 22:42 · lead
- 基线和范围：迁移后重验与六维协议冻结（docs/roadmap-2027.md#ai-友好度与首次跑分），纯离线不调用模型。新增 evals/PROTOCOL.md（59 行冻结协议）；无 Go 代码改动。
- 已做工作：冻结基线表（HEAD 6c0bd96 + 工作树，go1.27.3 darwin/arm64）；六个 evals 脚本与十题夹具的 SHA256 摘要表（shasum 实算）；冻结工具集合（五 MCP 工具 + audit 门禁 + 校准口径）；内容摘要来源与变更规则（动冻结件须重校准并更新摘要）；成本上限节占位（X-02 WAIT，授权落地才补数值并禁在此之前实测）；六维样本契约与聚合定义、require-pairs=50、汇总命令。
- 复现与验收：verify_fixtures.py 10/10 CALIBRATION-OK（22:38 夹具迁 testdata 后全量重跑，evals/calibration.json）；summarize_test.py 7/7 OK（50 对六维成表、49 对拒收、占位/缺字段/坏 JSON 拒收、--metrics 校验）；evals/results 保持为空，合成样本仅写 tempfile，全流程零模型调用。
- 共同检查：本任务无 Go 改动，五门禁沿用 H015 时点全绿证据（15 包 -race ok、vet/gofmt/audit True 0）；PROTOCOL.md 为纯文档，不影响构建与审计。
- 未解决事项：成本上限数值（每组次数、token/时钟/费用预算）待 X-02 授权后补入 PROTOCOL.md；真实测量在 X-02 出 WAIT 前禁止。
- 继续位置：P5-17 Phase 5 交接材料汇总（本地验收/外部安装/真实评测分栏，逐项可复核位置与工具链版本），见队列行 H017。
#### H017 · P5-17 · 已完成 · 2026-12-13 22:43 · lead

- **基线和范围**：HEAD 6c0bd96 + 工作树（未提交、未打标签）；go1.27.3 darwin/arm64（GOMAXPROCS=10, Apple M4）。范围：Phase 5 交接材料汇总，产物 docs/phase5-handoff.md（59 行六节）。
- **已做工作**：阶段验收表六项现场复跑（①TestAPIMigration -race 三棵树 ok；②verify_release.sh rc=1 missing=7——仓库 0 tags，外部可安装按规格保持未达；③TestStrictAuthRejectsUnsetEndpoints/TestCreateOrderPermissionBoundary/TestExposure 三包 ok；④TestRules+TestDiagnosticContract ok；⑤ggo map snapshot 5 端点含 demo-user/order:create、docs llms 写出成功、五项契约测试 ok；⑥五门禁引用 H015+verify_fixtures 10/10，X-02 缺 100 条不报告提效）；覆盖率 89.4% ≥85% 本轮复跑；Phase 6 最小材料六项对照落表；A1–A5 可供料状态表（生产判定保持 UNKNOWN）；缺项清单五条（U-P507-1 基准不可判定/发布资料五件套+标签/X-02/V-3 与 jobs OnStop 语义/三项登记残余）。
- **复现与验收**：docs/phase5-handoff.md §1 六项命令+复核位置、§2 共同硬条件（22:37 全绿+基准中位数原值抄录+U-P507-1 口径）、§3 材料对照全就绪、§5 缺项清单、§6 三分栏结论=本地通过清单/外部验证无/未获授权三项。本任务纯汇总零 Go 改动，门禁沿用 H015 证据。
- **共同检查**：map 首跑 --snapshot 缺参 rc=2 补参复跑过；verify_release 探针 TAG 用 v0.0.0-unauthorized-probe（不落真实版本号，避免误导为发布尝试）。
- **未解决事项**：缺项清单五条全部归属 WAIT/人工裁决（X-01 发布授权、X-02 首测授权、U-P507-1 重取基线、V-3、jobs OnStop 语义矛盾），无阻塞交接项。
- **继续位置**：Phase 5 队列（P5-01–P5-17）全部 DONE。Phase 6 入口=docs/roadmap-phase-6.md；先决条件为 X-01/X-02 授权裁决，未授权前无队列可推进任务。

#### H018 · P6-02 · 已完成 · 2026-12-13 23:05 · lead

- **基线和范围**：R4 影响分析（roadmap-phase-6.md#r4-影响分析）。改动仅 analyzer/impact.go（新增约 690 行，go/types 全类型信息）+ analyzer/impact_test.go（新增）+ analyzer/testdata/impactmod/（独立 fixture 模块 8 文件：routes/model/service/dynamic/support/go.mod/impactmod_test）。零上下文单行 hunk 精确控制变更行集。
- **已做工作**：①parseUnifiedPatch 统一 diff 解析（@@ 新行号/32 43 45 92 前缀/空行结束 hunk）；②packages.Load（NeedSyntax+NeedTypes+NeedTypesInfo，共享 Fset）全仓类型图；③种子=变更行命中 FuncDecl 直接入种/TypeSpec 与包级 ValueSpec 经引用收集（nameRefs）入种；④直接命中=变更行落在注册调用区间（Get/Post/Put/Patch/Delete/Raw，pattern 取首个以 / 开头字符串字面量，Raw method 在 Args[0]）；⑤反向闭包=callers BFS 含方法值实参边（handler 以方法值传入注册）与静态调用边；⑥端点=直接命中∪闭包内 handler；⑦未知=动态注册（handler 为 CallExpr 且 dynSym 在闭包）+接口分派（闭包短名命中 dynamic 方法名），均给 Unknown 原因与首个调用点位置；⑧测试引用=遍历 _test.go（跳 testdata/.git/vendor 等），Test 函数命中闭包短名或变更声明短名即报。
- **复现与验收**：go test -race -count=1 ./analyzer -run ^TestChangeImpact$ -v → 10/10 子测试+NoHunks PASS（2.322s）；验收命令 go test -json -count=1 ./analyzer/... -run ^TestChangeImpact$ → RC=0、fail=0、skip=0（/tmp/p602-accept.json）；样本对照=请求字段→POST /orders+TestCreateOrder、响应字段→GET /orders+/orders/{id}+POST /orders、权限行→直接命中 POST /orders、错误码→pay+cancel、所有权 canAccess→get/pay/cancel 恰三端点（listOrders 走 allFor 独立路径不命中，与规格例子一致）、pay/cancel→单端点、纯注释→全空、动态注册→Unknown GET /dynamic、接口派发→Unknown impactmod.Refund（interface dispatch: 1 call site(s)…）。
- **共同检查**：五门禁全绿（23:03）：build OK；go test -race -count=1 ./... RC=0、15 包 ok、0 FAIL（/tmp/p602-tests.txt）；vet OK；gofmt OK；audit passed=True total=0（/tmp/p602-audit.json）。门禁未缩减（硬门禁照跑）。fixture 独立 go.mod 在 testdata 下不参与门禁编译。
- **未解决事项**：①首个关键语义发现——所有 handler 经方法值边使 RegisterRoutes 恒入闭包，故命中 handler 的补丁都引用路由冒烟测试 TestRoutes（真实引用链，非误报，已写进测试期望）；②analyzer 仅作库/测试使用，未接 CLI 子命令（规格未要求）；③盲测对象为 fixture 模块人工标注，真实仓 examples/order 未建独立样本（验收口径为 fixture）。
- **继续位置**：队列 P6-03 已置 DOING（H019）：读 docs/roadmap-phase-6.md R5 五类故障规格与 kit/data、kit/jobs 故障注入面，拟 TestTxFailure、TestCommitAndQueueFull，data/jobs 三轮 race。

#### H019 · P6-03 · 已完成 · 2026-12-13 23:12 · lead

- **基线和范围**：R5 本地故障回放（docs/roadmap-phase-6.md R5 表五行）。改动仅两个测试文件：examples/orderkit/failure_replay_test.go（事务语义三例）与 examples/order/failure_replay_test.go（取消写入+支付后取消两例）。零生产代码改动。
- **已做工作**：①两包各建 replayLedger 夹具：临时 SQLite（t.TempDir）经 data.NewDB+data.NewTxManager（WithDriver sqlite/WithDSN file:_pragma busy_timeout/连接池六参），accounts 表 alice=100；②orderkit：事务返回错误→errDeclined 哨兵经 fmt.Errorf credit bob 定位原操作、余额双不变；事务 panic→recover 捕获原值 replay-boom、无已提交状态；提交后队列满→未启动消费者（构造 WithConcurrency(1) 合法但不调 OnStart）缓冲 1 先占满，Enqueue 确定性 ErrQueueFull 经 %w 显式上抛、恰好一次扣款（alice=90）不重试；③order：预取消 ctx（kill() 在写前）→errors.Is context.Canceled、经时 <5s、无新增写入；支付后取消重放→testkit pay 200→cancel 409+AssertErrorCode ORDER_STATE_INVALID→GET status=paid+repo.Get 复核；④外部写入 0：仅临时目录与内存替身，无网络调用。
- **复现与验收**：验收命令 go test -json -race -count=3 ./examples/orderkit ./examples/order -run ^TestFailureReplay$ → RC=0、fail 事件 0、skip 事件 0（/tmp/p603-accept.json）；五类故障各三轮共 15 次结果与副作用均吻合（orderkit 3 类+order 2 类，每轮 5 结果×3 轮）。队列附加项 data/jobs 三轮 race：go test -race -count=3 ./kit/data ./kit/jobs 双 ok。拟名 TestTxFailure/TestCommitAndQueueFull 归并为 TestFailureReplay 子测试（R5 试验验收命令固定测试名）。
- **共同检查**：五门禁全绿（23:12）：build OK；go test -race -count=1 ./... RC=0、15 包 ok、0 FAIL（/tmp/p603-tests.txt）；vet OK；gofmt OK；audit passed=True total=0（/tmp/p603-audit.json）。
- **未解决事项**：①确定信号设计依赖"消费者未启动"语义：NewWorker 强制 Concurrency>0 校验，但未 OnStart 即无消费者，属合法状态，已在注释写明；②kit/jobs OnStop 排空语义矛盾（H014 已登记）未在本任务处理；③两包 replayLedger 夹具代码重复（各包自含，避免跨包测试依赖）。
- **继续位置**：队列 P6-04 已置 DOING（H020）：读 distributed-ecosystem.md 五组联调验收与 P5-14 distributed_boundary_test.go 现状，产出分布式试点行为预期、独立工程接入说明与结果校验，不引入 SDK。

#### H020 · P6-04 · 已完成 · 2026-12-13 23:22 · lead

- **基线和范围**：分布式试点准备（docs/roadmap-phase-6.md 分布式联调节；docs/distributed-ecosystem.md 五组联调验收 :106-120 与探针交接 :82-104）。改动仅新增 docs/distributed-pilot-prep.md（176 行五节），零 Go 改动、零 SDK 引入。
- **已做工作**：1) §1 适用范围六条铁律（试点独立工程、同名测试只存在于试点、组合结论不互套、模拟/缺测/不完整版本不作兼容证明、缺环境填待验证、本地探针仅样本冻结）；2) §2 独立工程接入说明（GOWORK=off GOPROXY=off 构建口径、目录建议、职责边界三列表、截止时间经 core.Context.Context() 传递且 *core.Context 禁入异步、functional options/单事务管理者/单层重试/本机限额四条装配规则、版本与环境记录字段）；3) §3 五组联调行为预期：TestRPCContract/TestBrokerContract/TestCacheContract/TestDistributedOrder/TestDistributedOperations 各设正样本（逐条，含 800ms 预算、事务发件箱、去重键三要素、版本栅栏、停机顺序）与反样本（逐条判失败项）+判定+本地对照（P5-14 boundary 测试与仓外四探针行号引用）；4) §4 结果校验：报告必填字段、通过判定四条、拒收清单七条、失败条件与止损五条；5) §5 与本仓材料对应表（P5-14/P6-03/api-freeze/impact 到试点用途，X-04 为报告核验依据）。
- **复现与验收**：队列验收列五组联调各有正反样本由 3.1-3.5 满足（每组均有编号正样本与反样本）；模拟结果、缺测项及不完整版本组合不得作为兼容证明由 4.3 七条拒收清单固化。核验：文档落盘 176 行；引用锚点逐条来自 distributed-ecosystem.md:31-120、roadmap-phase-6.md:28-43、P5-14 文件（distributed_boundary_test.go:20-23,294-297）实读核对。
- **共同检查**：五门禁全绿（23:22）：build OK；go test -race -count=1 ./... RC=0、15 包 ok、0 FAIL（/tmp/p604-tests.txt）；vet OK；gofmt OK；audit passed=True total=0（/tmp/p604-audit.json）。文档改动不影响 Go 面。
- **未解决事项**：1) 真实组合联调（gRPC/NATS/Redis 实际版本）属 X-04，本文件只提供核验口径不代执行；2) 3.4 TestDistributedOrder 双实例并发无本地对照物，试点报告须标首次验证；3) 本地冻结常量（TTL 30s/回源预算 1 次）与推测阈值（distributed-ecosystem.md:78）的关系已在 3.3 写明，试点以报告实测为准。
- **继续位置**：队列 P6-05 已置 DOING（H021）：读 roadmap-phase-6.md 阶段验收与年度结论（check_adopters.py --min-orgs 2 --min-days 30 与 check_release_history.py --months 12 拟命令口径），设计校验脚本与合成脱敏样本，不制造真实采纳记录。

#### H021 · P6-05 · 已完成 · 2026-12-13 23:33 · lead

- **基线和范围**：F 与年度指标校验脚本（docs/roadmap-phase-6.md 阶段验收与年度结论；docs/roadmap-2027.md :280-345 采纳度/组件兼容/发布节奏口径）。改动仅新增 scripts/check_adopters.py（118 行）、scripts/check_release_history.py（132 行）、scripts/verify_compat.sh（bash 入口+内嵌 python3 校验）与 scripts/testdata/metrics/ 合成样本 24 文件，零 Go 改动。
- **已做工作**：①check_adopters.py——组织去重、连续生产 ≥30 天（--min-days）计 1 家、无同意/缺版本/示例与内部 kind 排除、重复 org+service 剔除（首现保留）、复核日期可核实（非法日期/倒序/未来日期拒收）；②check_release_history.py——窗口 12 月内 ≥4 个正式 v0 标签（--min-releases）、预发布后缀排除、复用标签拒绝、补丁破坏拒绝、次版本破坏须弃用+迁移说明+保留上一过渡次版本（retained_previous_minor）、changelog/安装/回放核对必填、相邻发布间隔 ≤90 天（--max-gap-days）、窗口外记录仍查格式不计数；③verify_compat.sh——按 module_path 去重、官方 kit（github.com/ggo-framework/ 前缀）不计第三方、四项检查（鉴权拒绝/取消传递/错误只记一次/响应状态）全 pass 且报告文件非空才计 1 个有效组件、缺证据不计、达标线 --min-components 默认 2；④合成样本 24 文件（adopters 正例+重复/缺版本/未满 30 天/无同意四负例+去重后低于下限负例；releases 正例+复用/补丁破坏/缺兼容/预发布四负例；compat 正例+单组件/缺报告/重复模块/检查未过四负例；README.md 声明全部为合成校准样本、非真实采纳记录）。
- **复现与验收**：16 格校准矩阵全过（scripts/testdata/metrics 下运行）：正例 3 项 exit 0（adopters valid_orgs=2 含 35d/66d；releases in_window=4 compliant=4 无违规；compat valid=2）；负例 13 项 exit 1（dup-below-min/noversion/short/noconsent、dup/patch-break/missing-compat/prerelease、one-component/missing-report/duplicate/check-failed 等）；重复剔除语义断言：adopters_bad_dup.json 跑出 excluded 含 "duplicate org+service record" 且 valid_orgs=2（非 3），rc=0 属预期（剔除后仍达标）。roadmap 拟命令差异：check_adopters.py 的 --input 为必填（真实脱敏名册在评估时提供），其余实参与拟命令一致。
- **共同检查**：五门禁全绿（23:31）：build OK；go test -race -count=1 ./... RC=0、15 包 ok、0 FAIL（/tmp/p605-tests.txt）；vet OK；gofmt OK；audit passed=True total=0（/tmp/p605-audit.json）。校验脚本 -W error::SyntaxWarning 编译干净。
- **未解决事项**：①全部样本为合成（scripts/testdata/metrics/README.md 声明），不构成真实采纳/兼容/发布证据，年度结论仍待真实材料；②首个正式标签 ≤M6 属日历目标，脚本只在输出中提示不裁决（first_release_by_m6=not machine-checked）；③X-01/X-02/X-08 等独立条件项不在本任务范围。
- **继续位置**：队列 P6-01 已置 DOING（H022）：读 docs/roadmap-phase-6.md D 场景规格（单切片 HTTP 迁移回放，Chi 样本所需字段），拟 TestReplay 六场景合成数据（成功、匿名、缺权、非本人、参数非法、取消），外部样本未到不认定外部框架已验证。

#### H022 · P6-01 · 已完成 · 2026-12-13 23:26 · lead

**基线和范围**：docs/roadmap-phase-6.md D 行为等价（P6-01）。examples/migration 新增三文件一冻结表：migration.go（OrderStore+Module 三路由 create 201 RequirePerm order:create / get RequireAuth / cancel RequirePerm order:cancel，业务码 ORDER_NOT_FOUND/ORDER_NOT_OWNED/ORDER_STATE_INVALID）、legacy/legacy.go（SYNTHETIC 合成外部框架样本替身，纯 net/http 复刻同一契约，注释与冻结表 meta 双处标注不得当外部验证）、replay_test.go（TestReplay 读 testdata/frozen/replay_expectations.json，缺失 fail-closed）、冻结表六场景（success/anonymous/missing-perm/not-owner/invalid-param/cancel）。

**已做工作**：同一步骤序列在两侧逐字回放（httptest.NewRequest+Handler().ServeHTTP 统一驱动；gGo 侧 testkit.NewApp(t, migration.NewModule(st)).App.Handler()）；效果断言 store.Len()+Status(captured)；"{id}" 占位符捕获替换；响应码归一化（error 信封取 error.code，成功取顶层 code）。

**复现与验收**：首轮暴露两处契约事实并冻结真实值——gGo 校验失败业务码为 INVALID_ARGUMENT（非空串）；gGo 成功响应为裸数据对象（无 {code:200} 信封），legacy 按此对齐。go test -json -race -count=1 ./examples/migration/... -run ^TestReplay$ → RC=0，14 pass / 0 fail / 1 skip（legacy 包无测试文件的包级 skip）；两侧 12 子测试全 PASS。变异探测：legacy 取消 409→400，TestReplay/legacy/cancel 精确 FAIL（status = 400, want 409）后还原复绿。取消后不再写入由 cancel 场景第三步（再取消 409+终态 cancelled+订单数不变）覆盖。

**共同检查**：五门禁全绿——go build OK；go test -race -count=1 ./... RC=0 16 ok 0 FAIL（/tmp/p601-tests.txt）；go vet OK；gofmt OK；audit passed=True total=0（/tmp/p601-audit.json）。AGENTS.md 三依赖检查 DEP1/DEP2/DEP3 全 OK（改动了 examples/）。

**未解决事项**：合成样本不构成对外部框架（chi 等）的验证声明（规格明示）；真实外部样本属 X 系授权范围。legacy 写路径校验为直白复刻（sku 空/quantity<1 → 400 INVALID_ARGUMENT），冻结表覆盖范围内与 gGo 一致，未覆盖细节（如 max=64）不在六场景内。

**继续位置**：P6-07（行 55）已置 DOING+H023——本地交接汇总，按 docs/roadmap-2027.md 年度第七节逐项标明基线/当前值/样本范围/未达原因，不宣称年度达标。P6-06 保持 WAIT（X-01）。

#### H023 · P6-07 · 已完成 · 2026-12-13 23:47 · lead

**基线和范围**：队列行 55 P6-07（依赖 P5-17、P6-01..P6-05，均 DONE；P6-06/X-01 不在范围）。产出本地交接汇总 docs/phase6-annual-summary.md（87 行六节），按 docs/roadmap-2027.md:289-345 年度第七节逐项汇总，不宣称年度达标。

**已做工作**：①复查原始门禁——末次全量五门禁 23:25 RC=0（16 包 -race ok）+ 三依赖检查全 OK，覆盖率 23:47 实测 core 89.4%（每次 ≥85% 达标，M12 ≥90% 差 0.6pp）；②逐项指标表——采纳度 5 项全 0/N/A（校验器与合成样本就绪但不计数）、工程质量 6 项（性能维持 4/6+场景 1/3，对照不可判定 U-P507-1；契约一致性试点快照口径 5/5×3；发布节奏 0 标签）、AI 六维 M1-2 校准 10/10 完成、M3-6 NOT RUN（X-01/X-02）；③未验证项清单 8 条（U-P507-1、U-P507-2 Map 反射残余、V-3、JOBS-1 OnStop 语义矛盾、PERF-1 双基准超预算、X-01、X-02、X-PUB）；④外部证据清单 7 条（adopters 名册/兼容报告/标签/真实框架样本/多副本联调/AI 授权/传播数据），每条附可执行校验命令；⑤与既有材料对应表（phase5-handoff、api-freeze、distributed-pilot-prep、evals、scripts）。

**复现与验收**：纯文档任务，验收=文档落盘且逐项含基线/当前值/样本范围/未达原因四列；外部结果到达前不宣称达标（文档头部判定声明明示）；门禁与覆盖率数值均为本会话实测引用（23:25 / 23:47）。

**共同检查**：本轮无 Go 代码改动（仅 docs/ 与队列），门禁沿用 H022 23:25 全绿证据；coverage 复跑一次 89.4% 留档。

**未解决事项**：即文档 §4 的 8 条清单（全部属外部授权或独立修复项）；P6-06 WAIT（X-01）。

**继续位置**：授权范围内队列已全部完成（P5-01–P5-17、P6-01–P6-05、P6-07 DONE；P6-06 WAIT）。恢复点：提交 6c0bd96 + 本工作树；入口文档 docs/phase6-annual-summary.md 与 docs/agent-queue.md。外部授权（X-01/X-02/X-PUB/adopters/联调）到位后从 §5 清单逐项推进。

#### H024 · P6-08 · 已完成 · 2026-12-14 00:00 · lead

**基线和范围**：V-3 裁决落地（P6-08）。GGO003 作用域从"仅生产文件"扩展到模块内 _test.go；新增 ggo:allow 豁免机制；其余六条规则作用域不变。改动面：analyzer/rules.go（runGGO003 + allowLines + main/.test 合成包守卫）、analyzer/run.go（analyzePackages 第二遍 Tests:true、runAnalyzerOnFiles）、analyzer/testdata/src/ggo/internal/modules/pay/state_test.go（新夹具）、kit/data/data_test.go:94（豁免登记）、AGENTS.md V-3 行（裁决留痕）。

**已做工作**：runGGO003 删除 fileIsTest skip，改按 allowLines 收集的 ggo:allow 注释行豁免（init 检查声明起始/结束行，ValueSpec 检查 spec 起始/结束行）；Doc 更新说明测试文件与豁免语义。analyzePackages 增加第二遍：cfg.Rules 含 GGO003 且非 SevOff 时以 Tests:true 重新 Load ./...，只跑 GGO003 且只跑 _test.go 文件（runAnalyzerOnFiles 限定文件集）；测试变体编译错误仅报 _test.go 位置（生产错误首遍已报）；p.ID==p.PkgPath 跳过非测试变体防重复。runAnalyzerOn 改为委托 runAnalyzerOnFiles(p.Syntax)。

**复现与验收**：夹具四格全对——测试文件 init 带 want 报告、测试 var *sql.DB 带 want 报告、ggo:allow 豁免 init 与豁免 var 均不报。两轮失败修正：①analysistest 在 Tests:true 下把合成 testmain（缓存目录 _testmain.go:35）一并交给分析器 → 报 unexpected diagnostic；守卫先试 Pkg.Path()=="main" 无效（其 types path 实为 "...pay.test"）→ 改为 Path()=="main" || HasSuffix(".test") 后过。②首版 runAnalyzerOnFiles 变体未委托导致重复代码，重构后 go build/vet 过。最终：go test -race ./analyzer 全包 ok（28.0s，TestRules+TestChangeImpact 等）；audit passed=True total=0（/tmp/p608-audit.json）；五门禁全绿（BUILD-OK / FMT-CLEAN / VET-OK / test rc=0 16 ok 0 FAIL /tmp/p608-tests.txt）。

**共同检查**：五门禁全绿（本轮 00:00 前后实测）；AGENTS.md 三依赖检查未触发（未改 core/kit/示例的依赖面——kit/data/data_test.go 仅加注释，不引依赖）。audit 二遍路径在每次 audit 执行（rc=0 证明接线正确）。

**未解决事项**：package main 的业务模块（modules-root 下若出现）不在 GGO003 报告范围（守卫把合成 testmain 与真 main 一并排除）——已在 rules.go 注释写明"真实模块包不会是 main"；当前仓库 modules-root 无 main 包，不构成缺口。

**继续位置**：P6-09（行 57）已置 DOING+H025——JOBS-1：kit/jobs OnStop 排空缓冲任务语义修复（先复现 OnStart 后立即 OnStop 丢缓冲任务，再修 loop/OnStop 并补回归测试）。

#### H025 · P6-09 · 已完成 · 2026-12-14 00:02 · lead

**基线和范围**：JOBS-1 裁决落地（P6-09）。kit/jobs/jobs.go loop 的 closed 早退导致 OnStop 落地时已入队缓冲任务被丢弃，与注释"存量任务继续被消费"矛盾（P5-15 T10 校准时已登记）。改动面：kit/jobs/jobs.go（loop 去掉 closed 早退）、kit/jobs/jobs_test.go（两个新回归测试）。

**已做工作**：先复现后修。TestOnStopDrainsBufferedJobs（20 轮：OnStart→Enqueue×4→立即 OnStop→断言 4/4 执行+关闭后 Enqueue/Register 报 ErrQueueClosed）在修复前稳定 FAIL "drained 0 jobs, want 4"；修复=loop 删除 `if w.closed.Load() { return }`，只经由 ctx 取消或 channel 关闭退出——关闭后的 channel 接收先排空缓冲再得 !ok，排空语义由 Go channel 语义保证；注释同步改写。附带发现并修正测试设计：任务处理器经 DetachContext 与 loop ctx 解耦（独立超时，取消不打断在途任务是设计语义），ctx 取消测试改锁空闲取消路径（TestLoopCtxCancelStopsLoops：取消后 OnStop 快速返回不悬空+关闭后 Enqueue 仍 ErrQueueClosed）。

**复现与验收**：修复前 go test -race ./kit/jobs -run 新两测试 → 两 FAIL（drained 0/4；drain exceeded——后者为测试自身对 DetachContext 的误解，改测后消除）；修复后 go test -race -count=1 ./kit/jobs ok 1.569s（8 旧测试+2 新测试全过）。五门禁全绿：BUILD-OK / FMT-CLEAN / VET-OK / test rc=0 16 ok 0 FAIL（/tmp/p609-tests.txt）/ audit passed=True total=0（/tmp/p609-audit.json）。

**共同检查**：五门禁全绿（本轮 00:02 实测）。未触发依赖检查（未改 core/；kit/jobs 仅依赖 core+stdlib 不变）。ruoyi/orderkit 的 NewWorker 调用点行为只增强不减（排空更完整）。

**未解决事项**：ctx 取消时未消费的缓冲任务仍被丢弃（loop 经 ctx.Done 退出）——属既有设计语义（排空承诺只覆盖 OnStop 停机路径），注释已写明；如需"取消也排空"另行立项。

**继续位置**：P6-10（行 58）已置 DOING+H026——PERF-1：core 基准优化立项，BindRoute ≤8 allocs、MiddlewareChain ≤15 allocs 且 <5µs（6 轮中位数达标，scripts/check_perf.py 对照），core 覆盖率每次 ≥85% 不回退。

#### H026 · P6-10 · 已完成 · 2026-12-13 23:56 · lead

**基线和范围**：PERF-1 优化（用户裁决 ⑤ 前半：立项优化超预算基准）。范围=core 请求流水线热路径；不改公共 API 语义、不引入新依赖。优化前实测：BindRoute 1177ns/1187B/13 allocs、MiddlewareChain 3353ns/2459B/26、StaticRoute 253ns/144B/3（pprof 最大项：decode/encode JSON 机制、url.ParseQuery 17.6%、context 包装）。

**已做工作**：五项优化全部落盘——①core/context.go newRequestID 单次分配（[4+24]byte 栈缓冲+hex.Encode+string(buf[:])，2→1 allocs）；②core/app.go auth gate 直写 c.principal/c.hasPrincipal，删 r.WithContext(ctx 包装)+二次 bindContext（省 2 allocs；context.go 删 ctxKeyPrincipal/contextWithPrincipal——key unexported 无外部读者，池化 reset 已清 principal 防泄漏）；③core/binder.go 单值 query 零分配扫描（bindPlan.hasMultiQuery 编译期判定，仅多值查询才 r.URL.Query()；rawQueryValue 用 strings.Cut 手扫，分号/unescape 失败对跳过与 ParseQuery 错误丢弃语义一致，first-wins 保持，栈上 [1]string 同 srcPath）；④core/middleware.go MaxBodyMiddleware 在 ContentLength 已知且 ≤limit 时跳过 MaxBytesReader 包装（chunked/声明超限仍包）；⑤core/bench_test.go benchVerifier 预构造共享 benchPrincipal（零每次分配）。

**复现与验收**：AllocsPerRun 探针（临时文件已删）证实剩余分配=stdlib 下限：decodeJSON 块 ~7（Go 1.27 json v2 内核 Decoder+jsontext+JoinOptions+state+SetEscapeHTML options；go doc 证实 v1 Decoder/Encoder 无 Reset，池化不可行）、encoder 3-4、requestID ctx 包装 2、query 快路径 0。6 轮中位数（/tmp/p610/after.txt）check_perf 对照 /tmp/p5-06/base.txt RESULT PASS：BindRoute 1003.6ns/786B/11、MiddlewareChain 2961.0ns/1285B/18、StaticRoute 229.9ns/144B/3。时间预算 3/3 达标（1003.6<2500、2961<5000、229.9<800）；分配预算 BindRoute 11>8、MiddlewareChain 18>15 未达——登记 U-P610-1（stdlib 下限，自定义 JSON 引擎/改转义语义超范围，留人工裁决）。覆盖率 89.4% ≥85%。go test -race ./core/... ok。

**共同检查**：五门禁全绿（23:55）——go build ./... OK；go test -race -count=1 ./... RC=0 16 ok 0 FAIL（/tmp/p610-tests.txt）；go vet OK；gofmt OK；audit passed=True total=0（/tmp/p610-audit.json）。本轮改动仅 core/ 与 bench_test.go，AGENTS.md 三依赖检查范围未触碰（core 零三方依赖不变）。

**未解决事项**：U-P610-1——分配预算缺口=stdlib 下限（json v2 内核 ~7、ServeMux matchPath、header map 首插），需人工裁决：接受 stdlib 下限修订预算注释，或立项自定义 JSON 引擎（超本轮授权范围）。

**继续位置**：P6-11 同批完成（见 H027）。授权范围内队列任务全部 DONE；P6-06 维持 WAIT（X-01）。

#### H027 · P6-11 · 已完成 · 2026-12-13 23:56 · lead

**基线和范围**：U-P507-1 重测（用户裁决 ⑤ 后半：立项重测迁移对照），依赖 P6-10。

**已做工作**：优化后实现 10 轮基准（/tmp/p611/after10.txt，30 样本行），scripts/check_perf.py 对照冻结基线 /tmp/p5-06/base.txt（P5-06 六轮中位数）。

**复现与验收**：RESULT PASS——BindRoute 1631.5→886.7ns（比 0.5435）、1188→786B、13→11 allocs；MiddlewareChain 8153.5→2947.5ns（比 0.3615）、2460→1285B、26→18；StaticRoute 335.6→248.4ns（比 0.7402）、144B/3 持平；样本 6/10 满足 ≥6；比值 <1.10 且分配不增。U-P507-1 从不可判定（原 1.2197 REJECT 源于 base 离群值）翻为可判定通过并关闭。

**共同检查**：沿用 23:55 全量门禁（H026）；本轮无新代码改动（仅基准证据与文档更新）。

**未解决事项**：原项无遗留（分配预算残余归 U-P610-1）。

**继续位置**：docs/phase6-annual-summary.md §3 性能行与 §4 已同步更新（含 U-P610-1 新增行、V-3/JOBS-1/U-P507-1 关闭标记）。授权范围内队列任务全部 DONE；P6-06 维持 WAIT（X-01）。

#### H028 · U-P610-1 裁决 · 已完成 · 2026-12-14 00:14 · lead

**基线和范围**：U-P610-1 分配预算缺口人工裁决（P6-10 残余项）。对话框裁决（2026-12-14 00:10）：修订预算注释——接受 Go 1.27 stdlib 下限，更新 core/bench_test.go 预算注释并留痕依据；时间预算维持原值；分配预算 BindRoute ≤8→≤11、MiddlewareChain ≤15→≤18；自定义 JSON 引擎选项未立项。

**已做工作**：core/bench_test.go 三处注释修订（:148 BindRoute、:157 MiddlewareChain，各附两行依据：stdlib 构成 + 裁决日期与原值；:142 StaticRoute 不动）。docs/phase6-annual-summary.md 同步：§3 性能预算行未达原因列改裁决关闭口径；§4 PERF-1 行与 U-P610-1 行标已裁决关闭（含新预算与原值对照）。队列 P6-10 行记录列补注裁决关闭（H028）。

**复现与验收**：修订后终树五门禁全绿——build/vet OK、gofmt 无输出、go test -race -count=1 ./... 16 ok 0 FAIL（/tmp/p610b-tests.txt）、audit passed=true total=0（/tmp/p610b-audit.json）。新预算与实测吻合：6 轮中位数 BindRoute 1003.6ns/786B/11（11≤11）、MiddlewareChain 2961.0ns/1285B/18（18≤18）、StaticRoute 229.9ns/144B/3（3≤3）；时间预算三格维持达标。

**共同检查**：注释级改动无行为影响；-race 全量与 audit 仍在修订后终树复跑取证（非沿用旧证据）。覆盖率沿用 23:54 口径 89.4%（纯注释改动无覆盖影响）。

**未解决事项**：无新增。既有外部证据前置（X-01/X-02、发布资料）维持原状。

**继续位置**：授权范围内队列任务全部 DONE；P6-06 维持 WAIT（X-01）。docs/phase6-annual-summary.md §4 为未验证项与裁决的最新真源。

#### H029 · X-02 · 已完成 · 2026-12-14 08:41 · lead

**基线和范围**：X-02 首测执行（授权 2026-12-14：用户提供 env LLM API）。范围=10 题 × 2 组（harness-on/off）× 5 轮=100 样本实测；runner=evals/runner.py（新建）；协议冻结件按 evals/PROTOCOL.md「模型通道变更（2026-12-14）」节修订留痕（T01–T04=MiniMax-M3.1-Flash / anthropic-loop-v1，T05–T10=GLM-5.3-flash / openai-loop-v1；跨任务段不可比声明）；成本上限冻结（每组 50 次、agent 900s、verify 600s、400k token/题）。

**已做工作**：runner 双通道实现（Anthropic /v1/messages 与 OpenAI 兼容 /chat/completions，thinking 降级重试、400 max_tokens 自适应、token/时钟三上限、样本契约 14 字段、原子写、失败样本 transcript 全保留）；三批跑完成（MiniMax 通道 T01–T04 后 429 配额中断；GLM 通道两次 429 code 1302/1308 五小时窗中断，07:07:53 重置后批跑3号补齐）；429 伪影三批隔离至 evals/results/quarantine-{minimax-429,glm-429,glm-batch2-429}/ 不进统计；evals/baseline.md 六维成表；验收报告 docs/acceptance/08-ai-friendly.md 回填。

**复现与验收**：100/100 样本落盘、0 API 伪影（tokens==0 或含 429 的样本逐份扫描=0）；python3 evals/summarize.py --input evals/results --require-pairs 50 --metrics 6 --out evals/baseline.md 退出码 0。六维（on/off）：pass@1 0.56/0.58、tokens_median 401,564/371,189（400k 饱和口径）、verify_tax 0.1994/0.2064、seconds 418.8/312.2、rework 0.58/0.52、violation_density 0.0007/0.0007（changed_lines 口径缺陷见 08 §3 注：16 触顶样本 diff 含二进制产物膨胀；84 样本诚实口径 ≈4.8 违规/千行）。分任务 pass：T01–T04 100%、T05 90%、T06 30%、T08 50%、T07/T09/T10 0%（均真实失败，主因 400k token 上限饱和）。

**共同检查**：样本契约经 summarize 拒收门禁逐份校验（缺字段/占位拒收）；评分器 summarize_test.py 7/7、校准 CALIBRATION-OK 10/10 沿用；本任务无 Go 代码改动，仓门禁沿用 04:15 干净窗口全量证据（docs/acceptance/evidence/stage-final-gate-0415.txt：16 包 -race ok 0 FAIL、audit passed=true total=0）。费用实际值不披露（用户承担口径）。

**未解决事项**：harness-on 增益本轮未证实（UNKNOWN，非 FAIL：难度两极分化致中位数饱和，无分辨力）；changed_lines 口径缺陷登记评测改进项（评分器冻结不动）；X-07 复评窗口维持 WAIT（需另获许可）。

**继续位置**：独立验收四问终裁进行中（docs/acceptance/12-final-verdict.md：A 候定、B FAIL 待修复版、C FAIL、D UNKNOWN）。P6-06 维持 WAIT（X-01）。

#### H030 · X-01 + D-SEC-01 · 已完成 · 2026-12-14 09:15 · lead

**基线和范围**：三项用户裁决执行（2026-12-14 对话框）：①D-SEC-01 立即升级 Go ≥1.27.5；②X-01 本地发布预演（补资料+本地标签预演+verify_release 全检，不推送不对外）；③X-07 暂缓+任务集重设计。范围=工具链升级复验、发布资料四件、本地快照提交与标签、双工具链门禁与 verify_release、验收文档同步、队列翻牌。

**已做工作**：go1.27.5 安装（sha256 验证）+ 五门禁全绿 + govulncheck 源码/三二进制复扫归零（evidence/remediation-dsec01-*）；LICENSE（Apache-2.0）/NOTICE.md/CHANGELOG.md/CONTRIBUTING.md 落盘；.gitignore 补 .env（密钥防泄漏）等五项；快照提交 8da16f3（194 files）+ 资料 60cf49b；本地 annotated tag v0.1.0（不推送）；go1.26.12 安装并跑五门禁+DEP1-3 全绿（evidence/x01-gates-go1.26.12.txt）；verify_release 双工具链 --skip-install 均 PASS RC=0、不带参数均 RC=1 仅 PENDING-PUBLISH（发布归 X-PUB）；验收文档同步（06/10/12/00、production-acceptance.md A4 预算行= D-ACC-05 关闭）；队列 X-01 DONE、X-07 暂缓登记、P6-06 WAIT 理由更新、新增 P7-01（D-SEC-02）。

**复现与验收**：①go1.27.5：BUILD/VET/FMT-CLEAN、16 包 -race ok 0 FAIL、audit passed=True total=0（remediation-dsec01-gates-go1275.txt）；govulncheck 源码 rc=0 + ggo-cli/orderkit/ruoyi 二进制 rc=0（remediation-dsec01-govulncheck-go1275.txt）。②go1.26.12（GOTOOLCHAIN=local，go.mod go 1.26.0）：同五门禁全绿 + DEP1-3 OK（x01-gates-go1.26.12.txt）。③verify_release v0.1.0 双口径双工具链如上。④工作树 0 脏条目、git tag -n1 确认。⑤双工具链承诺支持条件达成（roadmap 决策1）；CI go-version "1.27" 浮动口径无需改。

**共同检查**：staged 泄漏检查无 .env/ggo/__pycache__/ruoyi.db；CHANGELOG 首版标题 == 标签 == cmd/ggo/main.go const version（0.1.0）；NOTICE 覆盖 go.mod 三直接依赖 + ruoyi-ui MIT 指针；本地 Go 路径 GOROOT 需逐命令 export（继承环境指旧版，教训）。

**未解决事项**：D-SEC-02（P2）唯一剩余安全阻断 → P7-01 TODO；X-PUB（对外发布）与 X-03/X-04/X-05/X-06/X-08/X-09/X-10 维持 WAIT（外部条件）；X-07 任务集重设计提案待另轮落盘（裁决=暂缓）。

**继续位置**：P7-01（D-SEC-02 fail-closed 修复）为唯一授权范围内待办；12-final-verdict B 段复判条件=D-SEC-02 修复复判。

#### H031 · P7-01 · 已完成 · 2026-12-14 09:52 · lead

**基线和范围**：D-SEC-02 修复（本表 P7-01 行，源自独立验收 06/10 报告）。范围=examples/ruoyi JWT 密钥准入 fail-closed、显式 --demo 演示开关、回归用例、运行手册/脚本同步、验收文档复判翻转（12 B 段）。

**已做工作**：新增 examples/ruoyi/secret.go（demoJWTSecret 常量 + resolveJWTSecret：显式密钥 <16 字节一律报错（含演示模式）；未提供密钥仅 demo=true 回退内置演示密钥，否则报错指明 --jwt-secret/RUOYI_JWT_SECRET/--demo）；main.go 加 --demo flag 并接入 resolver（违规 slog.Error + os.Exit(1)）；scripts/ruoyi-dev.sh 启动行加 --demo；AGENTS.md RuoYi 运行手册 Run 行改 `go run . --demo -addr :8080` 并注明 fail-closed 口径；验收文档同步：10-defects D-SEC-02 已关闭+统计 P2=0、06-security 5.4/凭据表/复核行关闭留痕、12-final-verdict B 段复判翻转为 PASS、00-summary 三行同步。

**复现与验收**：红测先行（secret_test.go 先行 RED_EXIT=1 undefined）→ `go test ./examples/ruoyi -run TestRuoYiJWTSecretPolicy` 四子用例全过（显式长密钥透传/显式短密钥拒绝×demo 两态/缺密钥拒启且错误含 --jwt-secret 与 --demo/显式 demo 用内置密钥）；行为冒烟：无密钥 rc=1 报错明确、`-jwt-secret short` rc=1（got 5 bytes, need >= 16）、`--demo -addr :8080` readyz ok 后即停（无端口残留）；终树五门禁全绿（BUILD/VET-OK、FMT-CLEAN、16 包 -race ok 0 FAIL /tmp/p701b-tests.txt、audit passed=True total=0 /tmp/p701b-audit.json；gofmt 一次注释格式修正后复跑）。

**共同检查**：无新依赖（仅 stdlib fmt）；E2E 测试自建 NewAuthService（ruoyi_test.go:33 测试密钥）不受影响；12-final-verdict B 段 PASS 后总体仍 No-Go（C=灰度未做、D=720h 观察未做，属外部条件）；缺陷统计终版 P0=0/P1=0/P2=0/P3=3。

**未解决事项**：X-PUB（对外发布）与 X-03/X-04/X-05/X-06/X-08/X-09/X-10 维持 WAIT（外部条件）；P6-06 WAIT（M9 生产条件未核验）；X-07 复评待任务集重设计后另排。

**继续位置**：授权范围内队列任务全部 DONE；等待外部授权或新一轮裁决。

#### H032 · P7-02 · 已完成 · 2026-12-14 10:18 · lead

**基线和范围**：X-07 v2 任务集离线重设计（本表 P7-02 行，依据 evals/redesign-x07-proposal.md 与 2026-12-14 用户裁决「暂缓实测+先离线重设计」）。范围=6 子夹具、tasks_v2.json、runner/校准器计量改造、PROTOCOL v2 未冻结节；不含任何模型实测与协议冻结。

**已做工作**：母题 T07/T09/T10 退役拆分为 T07a/T07b（trace 中间件、metrics 计数器）、T09a/T09b（事务回滚+主键冲突、panic 回滚；共享 payment.go 参考形态）、T10a/T10b（有界队列背压 503、启停排空；共享 coupon.go 参考形态）；六夹具 reference.patch 全部由 scratch git 副本 git diff 生成并逐个 `git apply --check` 验证；tasks_v2.json 13 题（S=120k cap×4、M=250k cap×9，tier+cap_tokens 逐题字段）；runner.py 逐题 cap 生效+样本新增 tier/cap_tokens/capped/gate_results 字段+changed_lines 排除 testdata/；verify_fixtures.py 新增 --tasks/--out（v1 校准报告不覆盖）并排除 calibration-v2.json 进 rsync。

**复现与验收**：全量离线校准 `python3 evals/verify_fixtures.py --tasks evals/tasks_v2.json --out evals/calibration-v2.json` → **CALIBRATION-OK 13 tasks**（起点 checks 全失败、参考补丁 checks+verify 全过；首跑因 fixture 路径缺 evals/fixtures/ 前缀 SKIP-BROKEN×6，修正后全过）；summarize 自测 7 用例 OK（汇总契约未动）；五门禁全绿：BUILD-OK/VET-OK/FMT-CLEAN、16 包 -race ok 0 FAIL（/tmp/p702-tests.txt）、audit passed=True total=0（/tmp/p702-audit.json）。

**共同检查**：v1 tasks.json/calibration.json/首测样本零改动（协议向后兼容声明）；runner 改动向后兼容（无 cap_tokens 的 v1 任务沿用 --tokens 全局值）；新夹具 testdata 不进 go 编译面；无新依赖（纯 Python/patch 文件）。

**未解决事项**：协议 v2 **未冻结**——冒烟 2 题（建议 T07a+T10b 各 1 轮）+capped 汇总口径裁决+冻结登记属窗口开启后的前置步骤；X-07 实测窗口费用、X-PUB 发布（git 无 remote，需用户提供目标）维持待授权。

**继续位置**：授权范围内无队列任务；等待用户对 X-07 实测窗口/X-PUB 的授权或新一轮裁决。恢复入口=evals/tasks_v2.json 与 PROTOCOL.md「任务集 v2 重设计」节。

#### H033 · X-07 · 已完成 · 2026-12-14 14:55 · lead

**基线和范围**：X-07 v2 实测窗口（本表 X-07 行；2026-12-14 用户授权「同意开跑」，协议 v2 冻结见 evals/PROTOCOL.md「任务集 v2」节）。范围=冒烟、协议冻结、全量批跑、capped 口径裁决执行（A 双报）、六维汇总回填（08 §5 与 12）。不含 X-PUB 发布。

**已做工作**：冒烟 2 轮（T07a+T10b；首轮暴露 changed_lines 计入 .gocache，修 runner skip 后重跑）；PROTOCOL.md:78 v2 节冻结登记（13 题、S=120k/M=250k、--channel glm、全量 --rounds 5 --workers 2）；全量批跑遇 GLM 端点宕机（URLError/SSL EOF），api_call 重试退避加固为 (5,15,30,60,120,240)s，监督脚本两轮清理 5 个运输废样本并补跑，终态 130/130 junk=0（BATCH-SUPERVISE-DONE）；A 双报裁决（用户聊天回复「A」）落地：baseline-v2.md 主表全计入+排除触顶列，08-ai-friendly.md 新增 §5（5.1 双报表/5.2 分任务表/5.3 四条判读/5.4 复验入口）、12-final-verdict.md 附 v2 更新行。

**复现与验收**：`python3 evals/summarize.py --input evals/results-v2 --require-pairs 50 --out evals/baseline-v2.md` 退出码 0（65 配对）；窗口用量 27,323,617 tokens（PROTOCOL 用量回填节，批跑数据提交 beb9bb0、用量提交 694ab15）；五门禁 fresh 全绿（/tmp/p707-tests.txt 16 ok 0 FAIL、/tmp/p707-audit.json passed=True total=0）。结果要点：六维全计入 pass@1 on=0.369/off=0.538；重设计救活 0% 母题（T07 12/20、T09 17/20、T10 18/20，T10b 满分）；增益判定终版 UNKNOWN，机制澄清为紧 cap×on 组高预算消耗交互（cap 内完成 on 2/2 全过、off 17 样本 16 过）。

**共同检查**：capped 汇总口径按用户裁决 A 执行（样本层 capped 字段留痕，未重跑）；S 层 cap 校准过低（T01–T03 双组全灭 100% 触顶）登记为模型相关评测参数非框架缺陷；评分器与 checks 自 P7-02 冻结后零改动。

**未解决事项**：增益有效对照如需继续须更大 cap 或按预算分层重跑（评测改进项，未排期）；X-PUB 发布与 X-03..X-06/X-08..X-11 维持 WAIT（外部条件）；P6-06 WAIT（M9 生产条件未核验）。

**继续位置**：授权范围内队列任务全部 DONE；等待 X-PUB 授权（git 无 remote，需用户提供目标）或新一轮裁决。恢复入口=evals/results-v2 与 08 §5。

#### H034 · X-PUB · 已完成 · 2026-12-14 18:06 · lead

- 基线和范围：HEAD 465330c（superproject-init，工作树净）；范围=对外发布仓库+标签+release，不动 lib 代码。
- 已做工作：gh repo create RunningShrimp/ggo --public；push origin superproject-init:main；push origin v0.1.0（annotated 06f4395->60cf49b，ANCESTOR-OK）；gh release create v0.1.0（notes=CHANGELOG v0.1.0 节）；verify_release v0.1.0 全量复核；evidence/xpub-gh-publish.txt 落盘。
- 复现与验收：gh repo view / gh release view 输出 public、draft=false、prerelease=false；verify_release RC=1 FAIL(missing=1)——唯一缺失项 PENDING-PUBLISH（模块路径 github.com/ggo-framework/ggo 与 RunningShrimp/ggo 不对齐，组织迁移须用户网页建 ggo-framework）；其余 8 检查全 OK。
- 共同检查：发布内容=tag 60cf49b 快照（R1/R2 验收基准）；main 头 465330c 树净；GitHub Actions ci/bench 因账户计费锁未启动（account is locked due to a billing issue），本机五门禁同提交 fresh 全绿（/tmp/xpub-gates-tests.txt、/tmp/xpub-gates-audit.json）。
- 未解决事项：①模块路径对齐（须用户建组织 ggo-framework 后迁移，公开 go get 依赖此）；②GH Actions 计费锁（用户侧，解锁后 Re-run 验证远端门禁）。
- 继续位置：X-04/X-05 已获授权按 podman 容器隔离执行（试点独立工程+真实中间件容器），另起 H035。

#### H034 · ACC-R2 · 已完成 · 2026-12-14 16:58 · lead

**基线和范围**：R2 独立验收（用户 mandate；候选变更成立——R1 后 8 个提交 af82f54..a499a89 已合入，按独立验收规则另起 docs/acceptance/round2/，十三报告+evidence/，不与 R1 拼接）。范围=阶段 0-8 全量复测+四问终裁。不含 X-PUB 与任何 WAIT 项推进。

**已做工作**：基线冻结（manifest 849 文件聚合 SHA f3f35260…、队列 32 DONE/9 WAIT）；五门禁+三依赖全绿、全量 -race 16 ok 0 FAIL；业务三轮套件 96/0/0（修正 R1 报告正则省写——真实测试名带 Test 前缀，先 go test -list 核名）；变异探测恰 3 格失败（/tmp/acc-mut-r2，service.go:53 所有权判定改 return true）；基准 6 样本 183.2/903.65/2022 ns、预算 6/6 PASS、覆盖率 89.4%，对 P6-11 稳定基线最大 +1.9%（BindRoute 双峰判读：R1 的 597.8 ns 系异常快窗口）；govulncheck go1.27.5（GOTOOLCHAIN 通道，gvm 路径直切版本错配已留痕）源码+三制品全 rc=0；D-SEC-02 三态冒烟 PASS；verify_release v0.1.0 PASS（missing=0，R1 时 missing=7）+ 三制品 SHA256 + 标签祖先关系确认；MCP 探针 5 工具集合一致+EOF 退出 rc=0（入口是 ggo mcp 子命令，cmd/ggo/main.go:36——直接 go build ./cmd/ggo/mcp 产出 ar 归档不可执行）；X-07 summarize 重算一致+3 样本人工核对 3/3 自洽。

**复现与验收**：终树五门禁全绿（evidence/r2-final-gates.txt：BUILD-OK/VET-OK/FMT-CLEAN/TEST-RC=0 16 ok 0 FAIL/audit passed=True total=0）；关键证据 12 份在 docs/acceptance/round2/evidence/；终裁见 round2/12-final-verdict.md（A/B PASS、C/D No-Go；P3 缺陷降至 1 项=D-ACC-03，D-ACC-05 已确认关闭）。R2 新发现缺陷 0（两处过程性发现已留痕：正则省写、gvm 通道）。

**共同检查**：报告数值全部来自本会话新鲜输出，未引用未复核的开发侧声明；对 R1 数据仅做一致性对表（X-07 六维）并独立重算成立。

**未解决事项**：C/D 维持 No-Go（外部条件 X-03..06/08..11、P6-06、CI 历史）；X-PUB 待授权（git 无 remote）；D-ACC-03 P3 未修（影响极小）；增益续测需更大 cap 未排期。

**继续位置**：等待用户对四问终裁确认或异议；R2 之后的新触发条件见 round2/11-retest-plan.md（BindRoute 对照锚=P6-11 十轮基线 886.7 ns，R1 快窗口值不作判据）。恢复入口=docs/acceptance/round2/00-acceptance-summary.md。

#### H035 · X-04/X-05 · 已完成 · 2026-12-14 19:12 · lead

**基线和范围**：HEAD ddd4362 之后（superproject-init；主仓本任务仅 docs/证据落盘，lib 零改动）。范围=用户 2026-12-14 裁决「X-04/X-05 真实环境窗口，环境使用 podman 隔离」：X-04 分布式验收五组各三轮（docs/distributed-ecosystem.md:104-120 判据）、X-05 第三方中间件四类行为 ×2 组件（docs/ecosystem-reuse.md F + scripts/verify_compat.sh --min-components=2）。不含 X-03/X-06/X-08..X-11（维持 WAIT）。

**已做工作**：试点独立工程 /Users/rs/Desktop/project/ggo-pilot-x04（module example.com/ggo-pilot-x04；podman x04-redis redis:7-alpine:16379 / x04-nats nats:2.10-alpine -js:14222 / x04-pg postgres:17-alpine:15432，Go 1.27.3 darwin/arm64）：①TestRPCContract 八子场景（身份拒绝副作用 0/正常/超时不重试/取消/下游离线/实例替换/只读≤2/非幂等写 0 重试）；②TestBrokerContract 七子场景（事务回滚/重复投递效果一次×100/乱序/坏消息隔离与重放/确认丢失恰一次/提交后未确认退出/代理重启补投）——教训：包级 brokerRun 前缀须每次执行刷新（JetStream MsgId 2 分钟去重窗口，-count=N 同进程撞窗即假失败）；③TestCacheContract 六子场景（跨租户零串扰/100 次旧值回填不覆盖/强一致读/TTL/驱逐/断网回退/回源并发≤8 实测峰值 1）；④TestDistributedOrder 三子场景（两实例 100 并发幂等各 1/同键异参不改写/切走一 API 一消费者 105ms 恢复且无跨租户读写）——修复 CreateIdempotent 两实例竞态（23505 识别+先 Rollback 归还连接再借新连接重读；教训：中止事务持连状态下再借同池连接=池自锁，100 并发×16 上限复现为 10 分钟超时）；⑤TestDistributedOperations 七子场景（无身份拒绝/地址变更/证书轮换 N/A 留痕/过载 503 不落单/追踪关联 10/10 三段/停机 5s/日志密钥 0 泄漏）——教训：管理端点在 /v1/internal/quote-target（v1 Group），写裸路径 404 且过载标志未复位级联全组 503。X-05：独立工程 /Users/rs/Desktop/project/ggo-compat 两模块（mw-broker/mw-cache），各四类行为（auth_reject/cancel_propagation/error_recorded_once/response_status）真实 Redis/NATS 之上 3 轮全过。

**复现与验收**：X-04 终判 go test -json -race -count=3 五组 RC=0，顶层 pass/fail=RPC 27/0、Broker 21/0、Cache 21/0、Order 12/0、Ops 24/0，原始 JSONL docs/acceptance/x04/five-groups-count3.jsonl（98,260B）+判定书 x04-verdict.md（版本/拓扑/故障注入点/计数/未覆盖项全录）；X-05 verify_compat.sh reports 2 → {valid:2, excluded:[], passed:true} RC=0，证据 docs/acceptance/x05/{x04-mw-broker,x04-mw-cache}/（record.json+report.md+contract-count3.jsonl 各 16 pass 0 fail）。X-04 试点侧全量 go test -race -count=1 ./... RC=0。

**共同检查**：五组同名测试各 3 条 pass 事件齐全（无空集/跳过/替身抵扣）；未覆盖项如实登记（证书轮换=明文回环 N/A、跨主机分区未测、统计围栏为 ≥ 语义、消费者重平衡细分未单列）；试点组合通过≠生产可用（docs/distributed-ecosystem.md:104 连续生产 30 天另计）；X-05 数据库验证不计入 F（组件为缓存/代理，非数据库）。

**未解决事项**：X-03（脱敏样本）、X-06（bench 矩阵窗口）、X-08（试用者）、X-09/X-10/X-11 维持 WAIT（外部条件）；P6-06 WAIT（M9 生产条件未核验）；试点工程与 compat 工程未入 git（独立演示工程，收口提交仅主仓 docs/队列）；GH Actions 计费锁与组织迁移（X-PUB 遗留）仍待用户。

#### H036 · D-R3-02 · 已完成（本地；发布待新标签） · 2026-12-14 21:53 · lead

**基线和范围**：用户 2026-12-14 裁决「改模块路径并全量替换导入」（不建 ggo-framework 组织）。范围=`github.com/ggo-framework/ggo` → `github.com/RunningShrimp/ggo`：代码导入、CLI testdata 模块、analyzer 夹具桩、evals 参考补丁与校准、发布校验脚本、AGENTS 门禁命令、README/CHANGELOG；历史验收证据与评测样本保持旧路径（当时运行的记录）。

**已做工作**：74 个文件替换 + `examples/orderkit` 两个被 .gitignore 忽略的测试同步替换；analyzer 桩目录迁移到 `testdata/src/github.com/RunningShrimp/ggo/core`；README 安装说明改为「路径已对齐、v0.1.0 早于重命名」；CHANGELOG 增 Unreleased 破坏性变更；`verify_release.sh` 的 MODULE 更新，并修复安装检查假阳性——原 `go mod download` 不校验 go.mod 声明路径，改为空模块 `GOFLAGS=-mod=mod go get`；离线校准存档按新夹具重基（v1/v2）。

**复现与验收**：FMT-CLEAN、BUILD-OK、VET-OK、audit passed=True total=0、DEP1/2/3 空；`go test -race -count=1 ./...` 17 ok 0 FAIL（/tmp/h036-tests.txt）；`bash scripts/check_vuln.sh` rc=0（二进制 path=github.com/RunningShrimp/ggo/cmd/ggo，go1.27.5，No vulnerabilities found）；`verify_fixtures.py` v1 10/10、v2 13/13 CALIBRATION-OK；`verify_release.sh v0.1.0 --skip-install` PASS。

**未解决事项**：`verify_release.sh v0.1.0` 全量仍 FAIL(missing=1)：空目录 `go get` 报 `module declares its path as: github.com/ggo-framework/ggo`。v0.1.0 早于重命名，需发布新标签（按 CHANGELOG 策略为次版本 v0.2.0）后复验；D-R3-02 由「待组织迁移」转为「待新标签发布」，缺陷计数不变。工作树未提交；CI 计费锁不变。

**继续位置**：授权范围内无其他代码任务；发布新标签需用户明确授权。

#### H037 · D-R3-02/D-R3-03 · 已完成 · 2026-12-14 22:56 · lead

**基线和范围**：用户裁决「修复 P0；CI 使用 local ci，容器管理用 podman」。范围=发布 v0.2.0 关闭 D-R3-02；新增本地 CI 入口替代无法启动的 GitHub Actions（D-R3-03）。

**已做工作**：新增 `scripts/ci_local.sh`（五门禁 + 三条依赖边界 + 供应链，`--out` 留证）；`.github/workflows/ci.yml` 复用同一脚本；CLI 版本与 CHANGELOG 升至 v0.2.0；提交 361ef03（CI）、5846e49（release）、56093f7（证据）；tag v0.2.0 与 main 已推送；GitHub release https://github.com/RunningShrimp/ggo/releases/tag/v0.2.0 上线。

**复现与验收**：本地 CI `LOCAL-CI PASS`（`docs/acceptance/round3/evidence/r3-local-ci.txt`，head 5846e49，worktree clean）；`verify_release.sh v0.2.0 --skip-install` PASS；推送后全量 `RESULT: PASS (missing=0 mismatch=0)`；空目录 `go get github.com/RunningShrimp/ggo@v0.2.0` 与 `import _ ".../core"` 编译 rc=0。GitHub Actions 仍因计费锁未运行，B2 的 CI 历史记 UNKNOWN；容器演练未在本任务启动，后续统一 podman。

**未解决事项**：D-R3-03 远端 run 仍缺（计费锁）；B1–B5 其余项未动。

**补充（2026-12-14 23:00）**：收口后复跑本地 CI 一次命中 `TestJWKSVerifier` 抖动（并发 miss fetched 2 times，测试未同步 8 个 goroutine 且计数有读写竞争）。已修测试（atomic 计数 + 改用刷新后可命中的 kid，消除调度依赖），`-race -count=50` 与全量本地 CI 均通过（6b20c45，日志 `evidence/r3-local-ci-postfix.txt`）；库代码未改，v0.2.0 标签不变。

**继续位置**：B5 告警与值班为下一项（纯本地，无外部输入）。

#### H038 · B1/B3/B5 · 已完成（本地可执行项） · 2026-12-15 09:55 · lead

**基线和范围**：用户 2026-12-14「继续选择B1到B5之间实施」。B2 缺业务容量 P 与 72h 环境、B4 缺真实双版本/集群，不推进；B1/B3/B5 的可本地验证部分完成。D-R3-03 已由用户裁决关闭（本地 CI 为权威，不等远端 run）。

**已做工作**：①B3：独立工程 /Users/rs/Desktop/project/ggo-pilot-b3（PostgreSQL 17.12 podman x04-pg + pgx v5.7.6），TestStoreContract 六类事务（Commit/ReturnError/Panic/Cancel/DuplicateSubmit/ConditionalWrite）×3=18/18，07 由 UNKNOWN 改 PASS（限定版本组合，跨主机/TLS 未覆盖）。②B1：TestExposureDemoHeaderRejected、TestExposureAdminMetricsAndPprof；docs/security/asvs-applicable.md（ASVS 5.0.0 L2 条款表）；deploy/orderkit 清单/README；06-security 有证据项改 PASS、需环境项保留 UNKNOWN。修 D-R3-09：白名单此前只在测试里套，生产 main 未套，业务端口实际暴露 /docs——白名单进装配。修 D-R3-10：kit/config 用 json tag 推导 env 名，HMACSecret→ORDERKIT_JWT_HMACSECRET，清单变量名取不到值——AppConfig 补 json tag。真实进程冒烟：/docs、/metrics、pprof 全 404，匿名写 401，管理面 /metrics 200 含计数与版本。③B5：orderkit 补 obs.HTTPMetricsMiddleware（total/duration/inflight）、ggo_build_info、管理面 :9091；kit/obs inflight Set(1)+Add(-1) 改 Add(1)；deploy/orderkit 加 alerts.yml（5xx>0.5%、p99>1s、up==0、absent）与 runbook.md；scripts/drill_b5_alerts.sh 用真 Prometheus v2.55.1 + Alertmanager v0.27.0（d.m.daocloud 镜像，podman）→ webhook，杀实例三轮送达 71.5/72.3/72.0s 且实例/遥测两告警均解析。演练中修两处假 PASS：脚本命中上轮旧记录算出负延迟；遥测规则用惰性序列 ggo_http_requests_total 的 absent 永不解析，改 ggo_build_info。promtool 规则单测 6 组正反例（alerts_test.yml，含期望标签补 job）。

**复现与验收**：bash scripts/ci_local.sh 在 0ce935b/ead4c61 与 349b89e 上 LOCAL-CI PASS（17 ok + 2 无测试包、audit total=0、三条依赖边界、供应链 0 漏洞），证据 docs/acceptance/round3/evidence/{r3-local-ci-final.txt,r3-local-ci-b1.txt,r3-local-ci-b1b5.txt}；promtool test rules SUCCESS（r3-b5-rules-test.txt）；送达原文 r3-b5-alerts.txt；暴露面冒烟 b1-exposure-smoke.txt；B3 证据 b3-store-contract.{jsonl,md}。

**未解决事项**：B2 容量/长稳（缺 P 与 72h 连续窗口）、B4 滚动升级/灾备全量（缺真实双版本/集群）；B5 值班人 ≤10min 确认（真人）、逐笔 10/10 关联（kit/jobs 不传递入队 trace，需 API 裁决）、5xx/p99 端到端送达（需故障注入或真实异常流量）；D-R3-03 远端 run 已裁决关闭（计费锁解除后可作补充）；AU-2 仍待裁决。

**继续位置**：授权范围内无其他可执行项，均等外部输入（业务 P、预生产环境、值班人）；恢复入口 docs/acceptance/round3/12-final-verdict.md#r3-后状态更新2026-12-14 与 09-production-readiness.md。

#### H039 · D-R3-05/06/08 · 已完成 · 2026-12-15 10:40 · lead

**基线和范围**：目标「继续，直到没有下一步」复核时发现 P3 三项仍为本地可执行：D-R3-05（X-05 报告计数）、D-R3-06（方案文档 MCP 工具数）、D-R3-08（校准器改写跟踪文件）。

**已做工作**：①D-R3-08：`evals/verify_fixtures.py` 的 `--out` 缺省由 `evals/calibration.json` 改为空串（默认只校验不落盘），仅显式 `--out` 写报告并打印 report 路径；docstring、`evals/PROTOCOL.md` 摘要（verify_fixtures.py → 656e1149a374476b + 变更注）同步。②D-R3-05：`docs/acceptance/x05/x04-mw-{broker,cache}/report.md` 统一为「pass 动作 16 = 15 个用例 pass + 1 个包级 pass；fail 动作 0」，与 contract-count3.jsonl 解析一致（Action=="pass" 16，带 Test 15）。③D-R3-06：`docs/production-acceptance.md:43` 与 `docs/roadmap-2027.md:322`「四个 MCP 工具」→「五个 MCP 工具」。同步 10-defects 计数与修复记录、08-ai-friendly 段落、00/12 缺陷计数、12 R3 后更新段。

**复现与验收**：干净树连跑两次 `python3 evals/verify_fixtures.py` → CALIBRATION-OK 10 tasks、rc=0、git status 无输出；显式 `--out` 仍写文件（证据 `docs/acceptance/round3/evidence/r3-dr308-regression.txt`）；`bash scripts/ci_local.sh` 在最终树 LOCAL-CI PASS（证据 `evidence/r3-local-ci-final.txt`）。

**未解决事项**：D-R3-07（编辑 GitHub release v0.1.0 notes，需发布侧授权/联网）；D-R3-10 库侧（需与 V-1/api-freeze 裁决）；B2/B4/B5 仍待外部输入（见 H038）。

**继续位置**：授权范围内无其他可执行项。

#### H040 · D-R3-07/D-R3-10/AU-2 · 已完成（用户对话框裁决） · 2026-12-15 14:20 · lead

**基线**：用户以对话框给出四项裁决：①AU-2 接受 B 更正；②授权改 v0.1.0 release notes；③`kit/config` 缺 json tag 回退 yaml tag；④B2/B4/B5 暂无外部输入，保持 UNKNOWN。

**已做工作**：①AU-2：10-defects/00/11/12 同步为已裁决（接受 B=UNKNOWN 更正）。②D-R3-07：`gh release edit v0.1.0 --repo RunningShrimp/ggo --notes-file`（只改性能行）：BindRoute 597.8 ns 标注为 R1 异常快窗口（P6-11 十轮稳定基线 886.7 ns，偏离 −32.6%），并列 R3 实测 612.75 ns；回读确认。③D-R3-10 库侧：`kit/config/config.go` 新增 `tagName`，`jsonName` 改为 json tag → yaml tag → 字段名小写，配置键/Redact/applyEnv 同口径；`TestYAMLTagFallbackKey` 覆盖 env 名、YAML 文件键与嵌套 secret 脱敏键。全仓仅 orderkit 有 yaml tag 且已带 json tag，其他结构体行为不变。④缺陷计数：P3 5/5 已修复，待裁决 0。

**复现与验收**：`go test -race -count=1 ./kit/config/` ok；最终树 `bash scripts/ci_local.sh` LOCAL-CI PASS（证据 `evidence/r3-local-ci-final.txt`）；`gh release view v0.1.0 --repo RunningShrimp/ggo` 回读新性能句；`go build ./...` 通过。

**未解决事项**：B2/B4/B5 外部输入（用户确认暂无，保持 UNKNOWN）；V-1 验证缺口（AGENTS.md 待裁决表，未动）。

**继续位置**：授权范围内无其他可执行项。

#### H041 · V-1/V-2 analyzer 规则（GGO008/GGO009） · 已完成（用户对话框裁决） · 2026-12-15 15:05 · lead

**基线**：用户 2026-12-15 对话框裁决：V-1（带校验构造器须 functional options 返回 error）与 V-2（热路径无反射、验证计划启动期编译）均选“新增 analyzer 规则”。

**已做工作**：①`analyzer/rules.go`：新增 GGO008（非测试文件顶层导出 `New*` 且存在 `error` 结果时，要求参数为可选前导 `context.Context` + 末参 variadic 函数选项、末返 `error`；行注释 `ggo:allow GGO008` 豁免）与 GGO009（`hot-packages` 默认 `core`；函数字面量内、热路径名称表或含 `*http.Request`/`http.ResponseWriter` 参数的函数内的 `reflect` 包调用报错；启动期计划编译函数放行；同线 `ggo:allow GGO009` 豁免）；`ruleFix`/`All()` 接入。②`analyzer/config.go`：默认 severity GGO008/GGO009=`error`，`normalizeRuleID` 接受 GGO008/GGO009 及别名后缀。③夹具：新增 `testdata/src/ggo/rules/ggo008/constructors.go`（位置参数/配置结构/非函数变参/混合参数/无参数均违规，合规 options、带 ctx options 放行，豁免行通过）与 `ggo009/hotpath.go`（闭包、热路径名称、HTTP 签名违规；启动期函数放行；行豁免通过）；`rules_test`/`config_test` 同步。④`core/validator.go`：GGO009 实际命中 `makeRequiredCheck` 默认闭包热路径上的 `ft.Kind()`，改为启动期捕获 `kind`；Map required 的 `reflect.NewAt` 与 `v.Len()` 两行以 `ggo:allow GGO009` 登记（U-P507-2）。⑤`examples/ruoyi`：`NewStore`/`NewAuthService` 迁为 functional options（`WithDB`/`WithLogs` 与 `WithAuthDB`/`WithSecret`/`WithIssuer`/`WithAudience`/`WithTTL`/`WithLoginLog`），main 与测试调用点更新。⑥文档：AGENTS.md 验证缺口表 V-1/V-2 标已裁决并更新规则数至 GGO001 to GGO009；`docs/harness-and-boundaries.md`、`docs/design/03-harness-tooling-design.md`、`docs/roadmap.md`、`README.md`、`CHANGELOG.md`（Unreleased）、round3 00/03/12 同步。

**复现与验收**：`go test -race -count=1 ./analyzer` 全过（含新规则夹具）；`go test -race -count=1 ./core/... ./examples/ruoyi/... ./analyzer` 全过；最终树 `bash scripts/ci_local.sh` LOCAL-CI PASS（五门禁、三边界、供应链；17 包 ok + 2 无测试包，audit `passed=true total=0`，0 漏洞；证据 `docs/acceptance/round3/evidence/r3-local-ci-final.txt`）。

**未解决事项**：GGO008 将“带校验”机械限定为返回 `error` 的导出 `New*`（无 `error` 结果的 `NewError`/`NewRegistry`/`NewServer` 不在范围）；GGO009 为静态启发式，不覆盖经 helper 传递的 reflect 或未列入热路径名称/HTTP 签名的函数；B2/B4/B5 仍待外部输入保持 UNKNOWN。

**继续位置**：授权范围内无其他可执行项。
