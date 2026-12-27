# 分布式试点准备材料（P6-04）

[Agent 开发索引](agent-index.md) · [分布式路线](distributed-ecosystem.md) · [Phase 6 队列](agent-queue.md#phase-6-本地工作) · [Phase 6 路线图](roadmap-phase-6.md#分布式联调)

2026-12-13。本文件是 [P6-04](agent-queue.md#phase-6-本地工作) 的交付物：为在**独立工程**中执行的分布式试点准备行为预期（正反样本）、接入说明与结果校验规则，并固化试点报告的核验口径。真实组件组合的联调属 [X-04](agent-queue.md#需独立条件的工作)，未获授权前本仓不引入任何 SDK；组合选择与阈值沿用[分布式路线的推测标记](distributed-ecosystem.md#生态选择与替换成本)。本文不改 core，不批准任何协议内置，不把普通单测当作联调结果。

## 1. 适用范围与前提

- 试点工程独立于本仓：主仓不出现 gRPC、NATS、Redis 等客户端依赖（`AGENTS.md` 依赖方向一节；core 运行时仅标准库）。
- 五个联调测试（TestRPCContract 等）只存在于试点工程。在主仓运行同名测试并把普通单测当成联调结果，是被明确禁止的行为（distributed-ecosystem.md:84）。
- 每个组合独立验收：第一组合的通过结论不得套用到第二组合（distributed-ecosystem.md:57,120）。
- 模拟边界、缺测项、不完整版本组合不得作为兼容证明（见 4.3 拒收清单）。
- 未取得环境或材料时填"待验证"，不能用本地替身抵扣（distributed-ecosystem.md:110）。
- 本地探针记录过的行为（P5-14 与仓外四探针，distributed-ecosystem.md:90-104）只是样本冻结基线；真实代理、跨主机、驱逐、TTL、重平衡均属其未验证范围。

## 2. 独立工程接入说明

### 2.1 工程形态

- 试点是独立 Go module（`module example.com/<biz>/pilot`），以 `replace` 指向本地 gGo 检出或已发布的 tag；构建命令沿用探针口径：`GOWORK=off GOPROXY=off go test -mod=readonly -race -count=3 -timeout 30s -v .` 与 `GOWORK=off GOPROXY=off go vet -mod=readonly ./...`（distributed-ecosystem.md:92-95）。
- 建议目录：`cmd/api`（两个可执行实例）、`cmd/consumer`（两个消费者实例）、`cmd/publisher`（发布进程）、`internal/quote`、`internal/outbox`、`internal/summarycache`、`contract/`（五组联调测试）。业务服务只接收标准 context 与显式参数。
- 单进程形态用显式注入的本地报价实现、无缓存和内存替身；拆分时每次只替换一个边界并复用同一批订单预期（distributed-ecosystem.md:31）。

### 2.2 职责边界与装配规则

| 责任方 | 拥有什么 | 参见 |
|---|---|---|
| gGo 现有能力 | HTTP 鉴权、错误映射、请求上下文、模块启停、健康探针、内存行为测试 | distributed-ecosystem.md:37 |
| 业务模块 | 普通 Go 接口表达"按租户取报价""保存订单及待发事件""读取订单摘要"；幂等范围、业务码与允许陈旧时间 | distributed-ecosystem.md:38 |
| 装配层/外部模块 | SDK、连接池、序列化、远端身份、消息租约、重试与关闭 | distributed-ecosystem.md:39 |

- 截止时间经 `core.Context.Context()` 带出处理器传递给外呼；`*core.Context` 会被复用，禁止放进异步任务（distributed-ecosystem.md:42；core/context.go:42-59,93-110）。
- 新增带校验的构造器一律用返回 error 的函数式选项；依赖显式装配，禁止包级 init 与全局可变客户端；错误只包装返回或边界记一次；热路径不加反射扫描（distributed-ecosystem.md:42）。
- 一个工作单元有且只有一名事务管理者；禁止把 SQL 事务穿过 RPC；业务写与待发记录同库同事务（distributed-ecosystem.md:51）。
- 只允许一层做业务重试：RPC 自带重试与 `kit/resilience.Retry` 不得相乘（distributed-ecosystem.md:65；kit/resilience/retry.go:10-35）。
- 全局限额不属于本机：`RateLimit` 与 `MaxInFlight` 均为实例本地，两副本各限 100 不是全局限 100（distributed-ecosystem.md:55）。

### 2.3 版本与环境记录（进试点前先建）

每份证据写明：gGo 与组件精确版本、拓扑、模拟或真实边界、故障注入点、预期与实际行数、重复次数、连接占用、未测范围（distributed-ecosystem.md:86）。版本只用于复现，不代表推荐生产版本（distributed-ecosystem.md:90）。

## 3. 五组联调的行为预期（正反样本）

命令与每轮验收条件来自 [分布式验收表](distributed-ecosystem.md#分布式验收)（:112-118）；失败语义细节取自同文同步调用（:61-66）、异步投递（:68-73）、缓存扩缩容停机（:75-80）与 Phase 6 窗口表（roadmap-phase-6.md:41-43）。每组末尾列出本地已验证对照物。

### 3.1 TestRPCContract — 同步报价桥

命令：`go test -json -race -count=3 ./... -run '^TestRPCContract$'`

正样本：
1. 允许调用（过鉴权与权限）→ 出站 unary RPC 恰一次，响应符合契约；
2. 超时 → 入口预算（试验值 800 ms，留 200 ms 给本地提交，报价取剩余减预留与 500 ms 的较小者，非正不再调用，distributed-ecosystem.md:65）耗尽后映射既有错误契约，下游观察到截止时间与取消；
3. 调用方取消 → 无后续写入，结果不明时先按稳定业务键查状态再决定，不盲目重放（:66）；
4. 下游离线 → 返回既有错误契约，不误报成功；
5. 实例替换 → 新请求寻址到新实例，旧连接淘汰。

反样本：
1. 匿名、身份不符、缺权 → 鉴权门拒绝，出站调用 0 次、业务副作用 0；
2. 只读调用总尝试 >2，或非幂等写出现任何自动重试 → 判失败；
3. 双层业务重试（RPC 重试 × kit/resilience.Retry）→ 判失败。

本地对照：examples/order/distributed_boundary_test.go 的 TestQuoteBridgeNoOutboundWithoutAuth（401/403 零外呼、截止时间继承）与 TestQuoteBridgeSlowCallCancelled（慢调用取消→503 QUOTE_UPSTREAM_CANCELLED）；仓外 TestBridge 三轮（distributed-ecosystem.md:99）。

### 3.2 TestBrokerContract — 事务发件箱与消费去重

命令：`go test -json -race -count=3 ./... -run '^TestBrokerContract$'`

正样本：
1. 订单行与待发事件同事务提交，订单响应只承诺本地事务结果（:70）；
2. 发布进程只在收到明确持久化确认后标记已发布；确认丢失或进程退出允许用同一事件 ID 再投（:71）；
3. 消费端去重键=租户+逻辑消费者+事件 ID（不是临时实例 ID），去重记录与本地更新同事务，提交后才确认（:72）；
4. 两个实例重复投递同一事件 100 次 → 本地业务效果恰 1 次；
5. 版本倒退不覆盖新值，版本缺口暂停该聚合并补查；未知版本与持续失败进入隔离区，人工重放走同一去重逻辑（:73）。

反样本：
1. outbox 写入失败 → 业务表与 outbox 一并回滚，两表无痕迹；
2. 未提交事件出现在代理上（发布数 >0）→ 判失败；
3. 去重记录与本地更新不同事务，或确认先于提交 → 判失败；
4. 坏消息不可隔离、或隔离重放绕过去重 → 判失败。

本地对照：TestDuplicateDeliveryAppliedOnce（两池各 100 次 → delivered 200/applied 1/rejects 199/outbox 1；evt-fail 注入回滚）与 TestWorkerIdempotencyKeyIsQueueOnly（Worker 同键执行 2 次——风险证据，去重只在业务存储）；仓外 TestInbox、TestSameKey（distributed-ecosystem.md:100-101）。

### 3.3 TestCacheContract — 旁路缓存与版本栅栏

命令：`go test -json -race -count=3 ./... -run '^TestCacheContract$'`

正样本：
1. 两租户同号资源互不可见（键含租户域）；
2. 100 次旧值回填全部被版本比较拒绝，新值保留；
3. 强一致读绕过缓存直读权威存储，不返回旧值（:77）；
4. TTL、驱逐、断网三场景覆盖；读缓存超时与每副本回源并发上限（建议 8）生效，超限明确返回过载（:78）。

反样本：
1. 缓存缺失被解释为有权限、库存可用或"此前未支付" → 判失败（:78）；
2. 只删键、无版本下界或版本化键，晚到旧读返回旧值 → 判失败（:77）；
3. 回源无并发上限或静默排队 → 判失败。

本地对照：TestCacheTenantIsolationAndStaleWrites（租户隔离 + 100 次迟到旧写全拒 + staleRejected=100）；冻结常量 TTL 30s/回源预算 1 次为本地样本值（distributed_boundary_test.go:294-297），试点实际阈值以 distributed-ecosystem.md:78 推测值为准并在报告写明；仓外 TestCacheFences（:102）。

### 3.4 TestDistributedOrder — 端到端幂等与恢复

命令：`go test -json -race -count=3 ./... -run '^TestDistributedOrder$'`

正样本：
1. 两个 API 实例并发接收同一幂等请求共 100 次 → 最终订单、逻辑事件、统计效果各恰 1；
2. 幂等键作用域含租户、调用者、操作；保存请求摘要，同键异参拒绝；竞争由数据库唯一约束作最后裁决（:64）；
3. 切走一个 API 实例和一个消费者并恢复 → 已提交事件在试验负载下 60 秒内处理完。

反样本：
1. 幂等键缺失或作用域不含三要素 → 判失败；
2. 出现跨租户读写 → 立即停止切流（roadmap-phase-6.md:42）；
3. 同键异参改写了订单，或恢复后仍有积压/重复业务效果 → 判失败。

本地对照：无完整对应（双实例并发属试点独有场景），报告须把本组标为首次验证并写明注入点；P5-14 两池去重与 P6-03 TestFailureReplay 提供单进程侧断言。

### 3.5 TestDistributedOperations — 运行、观测与停机

命令：`go test -json -race -count=3 ./... -run '^TestDistributedOperations$'`

正样本：
1. 拒绝无服务身份的跨服务调用；
2. 地址变更、证书轮换、过载、追踪关联、停机五场景各按预期（:118）；
3. 每轮取 10 个强制采样请求，10/10 可关联入口、RPC、事件、消费四段；
4. 停机顺序：撤销就绪并停止领取新消息 → 在途请求与已领任务在预算内完成 → 关闭 RPC、消息与数据库连接；不能及时完成的消息保留未确认状态（:79）；
5. HealthChecker 遵守传入的两秒上下文；启动失败组件自行清理已申请资源（:80；core/health.go:62-99；core/app.go:577-604）。

反样本：
1. 日志中出现测试密钥或凭证明文 → 判失败；
2. 采样可关联 <10/10 → 判失败；
3. 必需依赖失败导致所有实例同时摘流（应按受影响服务单元摘流）→ 判失败（:80）。

本地对照：运行手册随 P5-14 文件头交付（请求预算、重试负责方、组件版本、追踪字段、启动失败与排空预期，distributed_boundary_test.go:20-23）；gGo 侧 HTTP 排空与逆序停止 core/app.go:674-693。

## 4. 结果校验：报告格式与失败条件

### 4.1 试点报告必填字段（distributed-ecosystem.md:86）

gGo 精确版本（tag+commit）；各组件、服务端与驱动精确版本；拓扑（实例数、进程分布、主机）；每组测试的模拟或真实边界；故障注入点；预期与实际行数（逐场景）；重复次数（每命令 `-count=3` 三轮）；连接占用与归还；未测范围逐项列出。

### 4.2 通过判定（distributed-ecosystem.md:120）

- 每条命令须有三条同名测试 pass 事件及完整场景断言；
- 空集、跳过、未执行的组件均不能计入；
- 一个组合五组全过才可称该组合通过分布式联调；
- 升级任一组件后重跑有关分组和端到端流程；试点通过与连续生产使用 30 天分开统计。

### 4.3 拒收清单（以下均不得作为兼容证明）

1. 用模拟结果抵扣真实边界（本地替身只证明行为样本冻结，distributed-ecosystem.md:110）；
2. 缺测项：五组缺任一组，该组合整体标待验证，不得部分声明；
3. 不完整版本组合：版本字段缺失、模糊或仅写"最新"；
4. 主仓同名测试的普通单测冒充联调（:84）；
5. 第一组合结论套用到第二组合（:57,120）；
6. 探针替代原有两项第三方中间件验收（roadmap-phase-6.md:43）；
7. 三轮不足、skip 事件、空集计入统计（:120）。

### 4.4 失败条件与止损

- 发现重复业务效果或跨租户读取 → 立即停止切流（roadmap-phase-6.md:42）；
- 权限、业务错误码、取消或副作用有未解释差异 → 保留原调用实现（:28）；
- 无法复用业务查询接口 → 退回 database/sql，不强行适配（:29）；
- 提交后入队失败不得重做扣款；写请求结果不明先查状态（distributed-ecosystem.md:66）；
- 共享缓存不可用时，缓存缺失不得参与授权与库存裁决（:78）。

## 5. 与本仓材料的对应及交接

| 本仓材料 | 试点用途 |
|---|---|
| examples/order/distributed_boundary_test.go（P5-14，四场景+Worker 幂等键风险证据） | 行为样本冻结基线与 2.2 的本地对照 |
| examples/orderkit、examples/order 的 TestFailureReplay（P6-03，队列 H019） | E 窗口事务与队列断言复用（roadmap-phase-6.md:42 复用 R2 与 R5 断言） |
| docs/api-freeze.md（R1/R2/R3 快照）与 docs/phase5-handoff.md | D 窗口入口断言与版本记录起点 |
| analyzer 变更影响分析（P6-02，队列 H018） | 试点补丁影响面自查（只读工具） |
| X-04 | 真实组合联调登记；本文件第 4 节为其报告核验依据 |

试点报告经 4.1-4.3 核验通过后，由 X-04 登记该组合的兼容声明；本仓不因试点存在而新增运行时依赖或协议内置。本文所有阈值均继承 distributed-ecosystem.md 的[推测]标记，试点可在报告里给出实测值并写明差异。
