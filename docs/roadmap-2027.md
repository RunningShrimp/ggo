# gGo 未来 12 个月路线图 · 2027

[Agent 开发索引](agent-index.md) · [任务状态与交接](agent-queue.md) · [企业生产验收](production-acceptance.md) · [验收实测](acceptance-baseline.md)

[技术演进路线](technical-roadmap.md) · [生态复用与验证](ecosystem-reuse.md) · [分布式方案](distributed-ecosystem.md) · [六个近期方向](#六个近期演进方向) · [Phase 5 分册](roadmap-phase-5.md) · [Phase 6 分册](roadmap-phase-6.md) · [五项裁决](#五项决策与裁决记录)

## 一、执行摘要

**五项决策已通过，暂不发布。** 前半年在 v0.1.0 公开前单列构造器与校验 API 的破坏性迁移，经兼容审查统一线上和离线 OpenAPI 鉴权描述。自有代码采用 Apache-2.0。10 题全部校准后，按两组各 50 次规划评测，运行须另行授权。后半年以两条迁移路径争取两家独立生产用户，验证一套包含 RPC、消息与共享缓存的多副本部署。优先保障契约和升级兼容，只有两家独立试点提出相同需求，才允许为 SSE 试验最小改动 core 响应包装器。条件与边界见八。

**近期试验**　前半年做权限矩阵、状态不变量和契约比较，后半年做变更影响分析、本地故障回放和离线报告。

## 二、事实基线与核实结果

**[已验证] Phase 0–4 有交付物，仍有未满足的验收条件。** 旧路线图要求 CLI 四项扩展、可用的修复建议、契约同步与六维报告（`docs/roadmap.md:39–54,73–82`）。本次发现报告尚不能生成真实六维数据，基准工作流也不阻断退化。规格中 data、jobs 的实际行号是 `docs/core-api-spec.md:231–232`。下文将这些差异计入现有缺口。

[假设] 自 2026-12-13 起算，M6 为 2027-06-13，M12 为 2027-12-13。年度总览负责优先级、共同门禁、成功指标和裁决，两份阶段分册保存详细验收条件。保留旧路线图、规格、AGENTS、CI 和 Makefile，不提交、不推送，不确认问卷或 Gate（`docs/project/INSTANCE.md:42,153–156`）。[已验证] 指本次命令、静态源码或注明出处的公开资料。[待核实] 指缺实测或有效样本。[推测] 统一适用于下文的优先级、预期收益、成本与目标值，已裁决事项以第八节记录为准。标 **拟** 的命令是未来验收接口，目前未执行，不能用作通过证据。

### 规划与实施的分界

本文件保留基线与裁决。执行时先查[队列与交接记录](agent-queue.md)，状态变化只在队列维护。B1–B12 是历史观察编号，R1–R6 是试验编号，P5、P6 和 X 开头的编号分别表示两个阶段的工作及条件项。年度路线图中的“已验证”只适用于标明的版本和样本，不能自动关闭任务。若同一缺陷已修复，在交接记录给出反例失败与修复后通过的证据，保留原观察以供追溯。

### 四项实测

[已验证] `git rev-parse --short HEAD` → `6c0bd96`，`git status --short --branch` → `## superproject-init`，开工时 7 项已有变动。以下是该工作树的本机输出节录，JSON 压缩空白，基准每行摘录首轮，完整样本列于表内。基准单独运行，未开启 race。

```text
$ go version
go version go1.27.3 darwin/arm64
$ go test -bench=. -benchmem -count=6 ./core/...
cpu: Apple M4
BenchmarkStaticRoute-10          5939066    198.1 ns/op     144 B/op    3 allocs/op
BenchmarkBindRoute-10             854335     1384 ns/op    1188 B/op   13 allocs/op
BenchmarkMiddlewareChain-10       431169     2719 ns/op    2462 B/op   26 allocs/op
PASS
ok  github.com/ggo-framework/ggo/core  22.137s
$ benchstat /tmp/ggo-plan.LETfWC/bench
StaticRoute-10        196.1n ±  6%
BindRoute-10          1.037µ ± 33%
MiddlewareChain-10    2.744µ ±  2%
$ go test -race -count=1 -cover ./...
ok  github.com/ggo-framework/ggo/core  1.466s  coverage: 88.7% of statements
$ go run ./cmd/ggo check --mode=audit --format=json
{"tool":"ggo-analyzer","mode":"audit","passed":true,"violations":[],"total":0}
$ ls kit/jobs
jobs.go  jobs_test.go
$ rg -in redis kit/jobs
$ go list -deps ./kit/jobs | grep -i redis
```

两次 Redis 搜索均空，退出 1。源码是 `Enqueuer` 加有界 `chan Job`，满时返回 `ErrQueueFull`，重试遇满或关闭可放弃（`kit/jobs/jobs.go:47–92,115–132,181–194`）。**没有 Redis 驱动，也不能承诺持久投递**。独立 `go test -race -count=1 -coverprofile=/tmp/ggo-plan.LETfWC/core.out ./core/...` 和 `go tool cover -func=/tmp/ggo-plan.LETfWC/core.out` 同为 88.7%，高于 `docs/roadmap.md:34` 的 85%。audit 退出 0。

| 场景 | 六轮 ns/op 原值 | 中位数 / 预算 ns | B/op 范围 | allocs/op 实测 / 上限 | 判定 |
|---|---|---|---|---|---|
| 静态 | 198.1、194.5、195.1、193.1、197.1、207.3 | 196.1 / <800 | 144 | 3 / 3 | 两项达标 |
| 绑定 | 1384、852.8、861.7、1023、1051、1200 | 1037 / <2500 | 1188–1189 | 13 / 8 | 多 5 次 |
| 中间件 | 2719、2705、2707、2780、2793、2768 | 2743.5 / <5000 | 2462–2464 | 26 / 15 | 多 11 次 |

- 依 `docs/core-api-spec.md:268–277`，按仓内基准代理计 **4/6 个阈值、1/3 个场景**达标。前两项直接调端点，第三项用默认 Handler 与模拟身份，未装规格所列 OTel + Obs（`core/bench_test.go:13–15,35–43,81–88,139–157`）。[待核实] 规格全链实绩。不得把 3 条延迟达标外推为完整生产链达标。
- `git show --stat 7b8c32a` 与 `docs/design/04-security-concurrency-perf.md:66–90` 记录旧值 172.6 / 679 / 2174 ns，分配同为 3 / 13 / 26。当前延迟数值分别高约 13.6%、52.7%、26.2%。两次环境未配对，尤其绑定波动大，**不能据此判定单 PR 退化**。本地无 `bench-baseline.txt`，工作流缺基线会复制当次输出，比较还允许失败（`.github/workflows/bench.yml:18–28`）。PR <10% 尚无有效判定。

### 其余基线与反例

| 编号 | [已验证] 观察 | 命令输出或定位 |
|---|---|---|
| B1 分发 | 模块 `github.com/ggo-framework/ggo` 声明 Go 1.26.0，基线提交的 README 称 1.24+，当前工作树 README 已改为 1.26.0+，CI 用 1.27。CLI 自报 0.1.0，没有相应发布证据 | `go.mod:1–9`、`6c0bd96:README.md:3`、`README.md:9`、`.github/workflows/ci.yml:17`。本地 `git tag \| wc -l` → 0，`git remote -v` 空，`test -e` 检查 LICENSE、CONTRIBUTING.md、CHANGELOG.md 均不存在 |
| B2 分层与门禁 | core、kit、harness 三项依赖检查均退出 0。逐包检查还看到 data 使用同一子树的 sqltx。构建与四门禁在本地各退出 0，race 为 12 包 ok、3 包无测试 | `AGENTS.md:7–13,27–31`、`kit/data/data.go:13`。CI vet 显式列六组目录（`.github/workflows/ci.yml:18–25`），本地执行 `go vet ./...`。不能从依赖白名单推出任意 kit 彼此独立 |
| B3 工具 | 编译临时二进制后 `version` → `ggo 0.1.0`，依次执行 `map`、`docs llms`、`new`、`gen module`，均报 `unknown command`，各退出 2。仅 check、mcp、version、help，实际 0/1/2。check 调用 analyzer，不能代替 race | `cmd/ggo/main.go:16–42,70–103` 对照 `docs/harness-and-boundaries.md:118–132`。MCP 四工具见 `cmd/ggo/mcp/tools.go:26–57` |
| B4 诊断 | 临时独立 Go 模块以本地 replace 引入 gGo，放入同分支记录并返回 err、无策略 Raw 两个反例。二进制 audit 退出 1、total=2。GGO002 理由是双处理，建议却是 RequirePerm。GGO004 理由是缺策略，建议却是 Single Handling。正确建议 **0/2** | `analyzer/rules.go:22–29,259–266,461–465`、`analyzer/run.go:205`。`6c0bd96:README.md:70–76` 与实现一致，`docs/harness-and-boundaries.md:69–72` 对调。仓内零违规测不到建议质量 |
| B5 契约 | 临时 Go overlay 在 order 调 `buildApp()`，以 httptest 读取 `/docs/openapi.json` → `200 3.1.0 5`。与 Endpoints 的方法及完整路径匹配 **5/5**。对同目录调用 MCP `ggo_endpoint_inspect` 得到 5 条，漏掉全部 `/v1`，精确匹配 **0/5**，权限实参显示为省略号 | `examples/order/module.go:21–50`、`core/app.go:344–355`、`core/health.go:47–59`、`core/schema.go:119–145,201`、`cmd/ggo/mcp/tools.go:205–238,259–264,279–287`。静态扫描还未列 Raw |
| B6 鉴权 | 上述 5 条受保护操作都输出 `security: [{}]`，在契约中明确要求凭证 **0/5**。[OpenAPI 3.1 Operation Object](https://spec.openapis.org/oas/v3.1.0.html#operation-object) 将空要求解释为可选。运行时仍检查身份与全部权限，未发现据此绕过鉴权的证据 | `core/schema.go:139–144`、`core/app.go:449–478`、`examples/order/order_test.go:21–61`。系统探针、文档路由直接挂 mux，不计业务分母，须单独测暴露范围（`core/health.go:47–60`） |
| B7 数据与协议 | 已有事务、池和 `sqltx.Executor`。`rg -in 'sqlc\|gorm\|querybuilder' kit/data` 无命中。core、kit 的 Go 源码搜索 gRPC、WebSocket、SSE、GraphQL 无专用端点。临时 overlay 经默认 Handler、已鉴权 Raw、httptest.ResponseRecorder 实测 `http.NewResponseController(w).Flush()` → `feature not supported` | `kit/data/data.go:42–100,145–176`、`kit/data/sqltx/sqltx.go:13–31`、`core/router.go:252–253`、`core/middleware.go:79–125`。不能直接承诺 Raw 支持流式传输 |
| B8 示例 | order 展示权限，orderkit 装配工作池等，RuoYi 记录首轮 97/98、两项示例修复、本轮未发现 core 缺陷。未重跑历史 98 项。data_scope 默认全量，验证码演示关闭，tool/gen、druid、server 指标缺失 | `examples/order/order_test.go:21–61`、`examples/orderkit/main.go:90–95`、`docs/ai-friendly-deep-test.md:16,32–37,48–57`、`examples/ruoyi/ruoyi_test.go:176,196`。不据此认定生产隔离或 Agent 提效 |
| B9 评测 | 无 `evals/baseline.md`。run.sh 写 verify-only，未调用模型或执行 verify，已有文件会跳过。汇总仅有四维。T01/T03 把目录当程序，T04 当前已有所有权检查且权限名不同，T05 当前已有锁，原树 `go test -race -count=3 ./examples/order` → ok | `evals/run.sh:19–34`、`evals/summarize.py:12–39`、`evals/tasks.json:5–14`、`examples/order/service.go:16–17,51–66`、`examples/order/repo.go:23–40`。原样跑会混入无效题 |
| B10 原则债务 | 启动期编译计划属实，部分 required 校验闭包仍调用 reflect.NewAt。带校验的 NewWorker 接收配置结构，不能宣称全库满足 functional options。GGO003 有范围限制 | `core/app.go:308–328`、`core/binder.go:468–475`、`core/validator.go:88–96,236–244`、`kit/jobs/jobs.go:75–91`、`analyzer/rules.go:416–424`。V-1 至 V-3 仍按 `AGENTS.md:35–41` 待裁决 |

**B11 · 数据接入新证据。** [已验证] 仓外 SQLite 样本中，只传 ctx 的 GORM 写入在 gGo 事务回滚后仍残留 1 行。显式绑定同一 SQL 事务的混合写入回滚后为 0 行。另一项独立检查在 SQLite 和仓内桩驱动上均发现 panic 后、调用方取消前仍占用 1 条连接。原有四门禁没有断言这项结果。详见[试验设置、适用边界与复现命令](ecosystem-reuse.md#外部事务试验)。

**B12 · 分布式基线。** [已验证] 仓外三轮回环 gRPC 一元调用通过入口授权与截止时间验证。内存 Worker 对两条同键任务执行了两次（`kit/jobs/jobs.go:33–34,115–132`）。SQLite 消费去重样本与内存缓存版本试验符合各自预期。[待核实] 真实消息代理、共享缓存及多节点失效恢复。详见[探针边界](distributed-ecosystem.md#实测与未验证范围)。

**复核 B5 的最短路径。** 下列只读调用可在仓库根目录重放。把结果中的 `pattern` 与 `examples/order/module.go:23–49` 的分组和 `core/app.go:348` 的拼接规则对照。B5–7 的运行时探针通过临时 `go test -overlay` 加载，未在仓库留下测试文件。

```bash
printf '%s\n' '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"ggo_endpoint_inspect","arguments":{}}}' |
  go run ./cmd/ggo mcp --root examples/order
```

## 三、能力矩阵与缺口分级

### 六个近期演进方向

[推测] 首版前先回答“谁可以做什么、状态能否被错误修改、升级改变了什么”。后半年再回答“应当看哪些文件、故障怎样重现、证据是否容易审查”。前五项为 Should，R6 为 Could。均为年度试验，优先复用 A–F 的交付物，不增加运行时依赖或新的硬门禁。详细取舍见[技术演进路线](technical-roadmap.md)。

| 顺序 | 阶段与方向 | 直接收益 | 试验成立的最低证据 |
|---|---|---|---|
| R1 | [Phase 5 · 权限矩阵](roadmap-phase-5.md#r1-权限矩阵) | 少写重复身份测试，捕获状态码正确但列表越权的回归 | 4 种身份 × 5 个操作，拒绝后状态变化 0，能识别所有权校验缺失 |
| R2 | [Phase 5 · 订单状态不变量](roadmap-phase-5.md#r2-订单状态不变量) | 防止对同一订单的支付和取消都成功 | 六种状态迁移正确，100 轮竞争各有唯一成功者 |
| R3 | [Phase 5 · 跨版本契约比较](roadmap-phase-5.md#r3-跨版本契约比较) | 少手工比较升级前后的字段、策略和错误码 | 十份差异样本分类正确，凭证缺失不得判为通过 |
| R4 | [Phase 6 · 变更影响分析](roadmap-phase-6.md#r4-变更影响分析) | 让 Agent 优先阅读关联端点与测试 | 八份可确定补丁不漏标注项，另两份动态案例明确报未知 |
| R5 | [Phase 6 · 本地故障回放](roadmap-phase-6.md#r5-本地故障回放) | 少搭建重复故障环境，核对失败后的业务状态 | 五类故障各三轮，结果和副作用一致，外部写入 0 |
| R6 | [Phase 6 · Studio 离线报告](roadmap-phase-6.md#r6-studio-离线报告) | 评审者在一页内找到失败原因与未验证项 | 五类输入全过，五人试用定位时间中位数降低 ≥20%，漏判不增 |

[已验证] R1、R2 已用仓外临时 overlay 验证正常实现的 20 格权限、6 个迁移与 100 轮同单竞争。另以临时副本移除所有权检查，R1 如期发现详情请求由 403 变成 200。长期回归仍待验证。R3–R6 尚无本轮试验结果。优先交付原有发布和迁移目标，试验工具未成熟时保留人工审查及普通 Go 测试。

**选题来源与近期顺序。** [八个方向的完整索引](technical-roadmap.md#八个方向与全部提案)保留了 27 项提案和 12 项预研。原优先五项分别落在 R4、R1、R2、R5、R6，另加 R3 为首版迁移和升级服务。按依赖顺序先冻结 R1/R2，再做 R3，避免用修改后的实现给自己出题。R4 的优先级不等同于启动月份。

**复用现有生态。** [六项复用表](ecosystem-reuse.md#六项近期试验怎样复用)区分已有依赖、仓外工具与业务方自选组件。数据库只是其中一项。分布式业务沿用 R1–R6 的权限、状态、契约、影响分析、重放和证据，不把第三方 SDK 引入框架运行时。

### 分布式应用的验收目标

**目标是让应用可从单进程演进到多副本。** Phase 5 在[应用边界](roadmap-phase-5.md#分布式边界验证)冻结调用超时、业务幂等、租户隔离和故障预期。Phase 6 在[外部工程](roadmap-phase-6.md#分布式联调)接入至少一套真实 RPC、持久 MQ、共享缓存和服务发现组合。数据库、追踪和生命周期要一起验证。分布式声明必须有真实组合通过的证据，不能由单个 SDK 的连通性推出。

首组候选和替代生态、故障语义、运行探针与验收命令见[分布式应用路线](distributed-ecosystem.md)。决策 4 与 W1、W4、W5 仍有效。业务工程可装配其已有组件，框架不内建协议栈、驱动或分布式事务协调器。

### 比较口径

[已验证] 外部证据为本次查阅的官方指南、项目仓库和发布包索引，未做跨框架跑分。[推测] 评级按下列口径判断。**有**指第一方提供该行主要机制，**部分**指需另配组件、手工组装或只覆盖子集，**无**只表示所查第一方目录未列对应能力，第三方及其他版本[待核实]。每格的词是列头链接内的检索位置，“索引”指该列目录的缺项，另链指向更具体的证据。发布看公开版本与治理入口，门禁看能否随框架检查业务代码，不把框架自身 CI 当用户门禁。两表共用同一条 gGo 基准列，后一表以行号回指。

| 能力 | gGo（仓内路径省略 .go） | [Gin](https://gin-gonic.com/en/docs/) | [Echo](https://echo.labstack.com/guide/quickstart/) | [Chi](https://github.com/go-chi/chi) | [Go-Zero](https://pkg.go.dev/github.com/zeromicro/go-zero) | [Kratos v3](https://go-kratos.dev/docs/) | [GoFrame v2](https://pkg.go.dev/github.com/gogf/gf/v2) |
|---|---|---|---|---|---|---|---|
| 01 路由与契约 | 有 core/router:42,228 | 部分 Routing | 部分 Routing | 部分 Router | 有 .api | 有 Protobuf HTTP | 有 ghttp/goai |
| 02 绑定校验 | 有 core/binder:81,388,469 | 有 Model binding | 部分 Binding 自配校验 | 部分 [render.Bind](https://pkg.go.dev/github.com/go-chi/render) | 有 parameter validation | 有 Validation | 有 gvalid |
| 03 鉴权与授权 | 有 core/app:273,449 | 部分 BasicAuth | 部分 JWT/Casbin | 部分 [BasicAuth](https://pkg.go.dev/github.com/go-chi/chi/v5/middleware#BasicAuth) | 部分 [WithJwt](https://pkg.go.dev/github.com/zeromicro/go-zero/rest#WithJwt) | 部分 Authentication | 部分 [BasicAuth](https://pkg.go.dev/github.com/gogf/gf/v2/net/ghttp#Request.BasicAuth) |
| 04 错误体系 | 有 core/error:15–78 | 部分 Error middleware | 有 Error Handling | 部分 Recoverer | 部分 [SetErrorHandler](https://pkg.go.dev/github.com/zeromicro/go-zero/rest/httpx#SetErrorHandler) | 有 Errors | 有 gcode/gerror |
| 05 应用配置 | 有 kit/config/config:69–139 | 无 索引 | 无 索引 | 无 索引 | 有 core/conf | 有 Configuration | 有 gcfg |
| 06 可观测 | 有 kit/obs/admin:60–71、kit/obs/trace:88 | 部分 Logger | 部分 Request Logger | 部分 Logger | 有 prometheus/trace | 有 Metrics/Tracing | 有 gtrace/gmetric |
| 07 韧性 | 有 kit/resilience/ratelimit:84、breaker:67 | 部分 Recovery | 部分 Rate Limiter | 部分 Throttle/Timeout | 有 breaker/load shedding | 有 Circuit Breaker | 部分 [读超时](https://pkg.go.dev/github.com/gogf/gf/v2/net/ghttp#Server.SetReadTimeout) |
| 08 数据访问 | 部分 B7 | 无 索引 | 无 索引 | 无 索引 | 有 stores/sqlx | 部分 Layout/Ent | 有 gdb |
| 09 任务队列 | 部分 第二节 Worker | 无 索引 | 无 索引 | 无 索引 | 部分 [go-queue](https://github.com/zeromicro/go-queue) | 无 索引 | 部分 [gqueue](https://pkg.go.dev/github.com/gogf/gf/v2/container/gqueue) |
| 10 脚手架 | 无 B3 | 无 索引 | 无 索引 | 无 索引 | 有 goctl | 有 Quick Start | 有 gf init |
| 11 文档与契约导出 | 部分 B5–6 | 无 索引 | 无 索引 | 部分 [docgen](https://pkg.go.dev/github.com/go-chi/docgen) | 有 [goctl swagger](https://pkg.go.dev/github.com/zeromicro/go-zero/tools/goctl/api/swagger) | 有 OpenAPI | 有 goai |
| 12 测试底座 | 有 testkit/testkit:109–149 | 部分 [httptest](https://gin-gonic.com/en/docs/testing/) | 部分 [Testing](https://echo.labstack.com/guide/testing/) | 部分 net/http 接口 | 部分 dbtest/tracetest | 部分 Layout 测试 | 部分 gtest |
| 13 应用门禁 | 有 analyzer/rules_test:26–55、B4 | 无 索引 | 无 索引 | 无 索引 | 部分 [API validate](https://pkg.go.dev/github.com/zeromicro/go-zero/tools/goctl/api/validate) | 无 索引 | 无 索引 |
| 14 生态与插件 | 部分 core/app:153,534、B1 | 有 [gin-contrib](https://github.com/gin-contrib) | 有 Middleware | 有 Middlewares | 有 goctl/mcp-zero | 有 contrib | 有 contrib |
| 15 发布与治理 | 无 B1 | 有 [仓库](https://github.com/gin-gonic/gin) | 有 [仓库](https://github.com/labstack/echo) | 有 仓库 Releases | 有 [仓库](https://github.com/zeromicro/go-zero) | 有 [仓库](https://github.com/go-kratos/kratos) | 有 [仓库](https://github.com/gogf/gf) |

| 能力 | gGo | [Rails](https://guides.rubyonrails.org/) | [Laravel 12](https://laravel.com/docs/12.x) | [Spring Boot](https://docs.spring.io/spring-boot/reference/index.html) | [NestJS](https://docs.nestjs.com/) | [FastAPI](https://fastapi.tiangolo.com/tutorial/) | [ASP.NET Core 10](https://learn.microsoft.com/en-us/aspnet/core/?view=aspnetcore-10.0) |
|---|---|---|---|---|---|---|---|
| 01 路由与契约 | 有 01 | 部分 Routing | 部分 Routing | 部分 [MVC](https://docs.spring.io/spring-boot/reference/web/servlet.html) | 有 Controllers/OpenAPI | 有 Path Operations | 有 Minimal APIs |
| 02 绑定校验 | 有 02 | 有 Validations | 有 Validation | 有 [Validation](https://docs.spring.io/spring-boot/reference/features/index.html) | 有 Validation | 有 Request Body | 有 [控制器](https://learn.microsoft.com/en-us/aspnet/core/tutorials/first-web-api?view=aspnetcore-10.0) |
| 03 鉴权与授权 | 有 03 | 部分 Securing Rails | 有 Authorization | 有 Spring Security | 有 Guards | 有 Security/Scopes | 有 [Policies](https://learn.microsoft.com/en-us/aspnet/core/security/authorization/introduction?view=aspnetcore-10.0) |
| 04 错误体系 | 有 04 | 有 Error Reporting | 有 Error Handling | 有 [Error Handling](https://docs.spring.io/spring-boot/reference/web/servlet.html) | 有 Exception filters | 有 Handling Errors | 有 [ProblemDetails](https://learn.microsoft.com/en-us/aspnet/core/fundamentals/error-handling-api?view=aspnetcore-10.0) |
| 05 应用配置 | 有 05 | 有 Configuring | 有 Configuration | 有 [外部配置](https://docs.spring.io/spring-boot/reference/features/external-config.html) | 有 Configuration | 部分 [Settings](https://fastapi.tiangolo.com/advanced/settings/) | 有 [Configuration](https://learn.microsoft.com/en-us/aspnet/core/fundamentals/?view=aspnetcore-10.0) |
| 06 可观测 | 有 06 | 有 [Instrumentation](https://guides.rubyonrails.org/active_support_instrumentation.html) | 部分 Logging | 有 [Actuator](https://docs.spring.io/spring-boot/reference/actuator/index.html) | 有 Observability | 部分 [Middleware](https://fastapi.tiangolo.com/tutorial/middleware/) | 有 [Logging](https://learn.microsoft.com/en-us/aspnet/core/fundamentals/?view=aspnetcore-10.0) 与诊断 |
| 07 韧性 | 有 07 | 部分 [rate_limit](https://api.rubyonrails.org/classes/ActionController/RateLimiting/ClassMethods.html) | 部分 Rate Limiting | 部分 Cloud Circuit Breaker | 部分 Rate limiting | 无 索引 | 部分 [Rate Limiting](https://learn.microsoft.com/en-us/aspnet/core/performance/rate-limit?view=aspnetcore-10.0) |
| 08 数据访问 | 部分 08 | 有 Active Record | 有 Eloquent | 有 [SQL](https://docs.spring.io/spring-boot/reference/data/sql.html) | 部分 TypeORM | 部分 [SQLModel](https://fastapi.tiangolo.com/tutorial/sql-databases/) | 部分 [EF Core](https://learn.microsoft.com/en-us/aspnet/core/tutorials/first-web-api?view=aspnetcore-10.0) |
| 09 任务队列 | 部分 09 | 有 Active Job | 有 Queues | 部分 [Messaging](https://docs.spring.io/spring-boot/reference/messaging/index.html) | 有 [Queues](https://docs.nestjs.com/techniques/queues) | 部分 Background Tasks | 部分 [Hosted Services](https://learn.microsoft.com/en-us/aspnet/core/fundamentals/host/hosted-services?view=aspnetcore-10.0) |
| 10 脚手架 | 无 10 | 有 Generators | 有 Artisan | 有 [Initializr](https://start.spring.io/) | 有 [CLI](https://docs.nestjs.com/cli/overview) | 部分 [项目模板](https://fastapi.tiangolo.com/project-generation/) | 有 Web API 模板 |
| 11 文档与契约导出 | 部分 11 | 部分 Command Line/routes | 部分 [route:list](https://laravel.com/docs/12.x/routing) | 部分 [mappings](https://docs.spring.io/spring-boot/reference/actuator/endpoints.html) | 有 [Swagger](https://docs.nestjs.com/openapi/introduction) | 有 [OpenAPI](https://fastapi.tiangolo.com/how-to/extending-openapi/) | 有 Generate OpenAPI |
| 12 测试底座 | 有 12 | 有 Testing | 有 HTTP Tests | 有 [Testing](https://docs.spring.io/spring-boot/reference/testing/index.html) | 有 Testing | 有 Testing | 有 [测试宿主](https://learn.microsoft.com/en-us/aspnet/core/test/integration-tests?view=aspnetcore-10.0) |
| 13 应用门禁 | 有 13 | 部分 [应用 CI 模板](https://raw.githubusercontent.com/rails/rails/main/railties/lib/rails/generators/rails/app/templates/config/ci.rb.tt) | 部分 [Pint](https://laravel.com/php/docs/12.x/pint) | 无 索引 | 无 索引 | 无 索引 | 有 [Analyzers](https://learn.microsoft.com/en-us/aspnet/core/diagnostics/code-analysis?view=aspnetcore-10.0) |
| 14 生态与插件 | 部分 14 | 有 Plugins | 有 Packages | 有 [Starters](https://docs.spring.io/spring-boot/reference/using/build-systems.html) | 有 Modules | 有 Middleware/Dependencies | 有 Middleware/DI |
| 15 发布与治理 | 无 15 | 有 [仓库](https://github.com/rails/rails) | 有 [发布政策](https://laravel.com/docs/12.x/releases) | 有 [仓库](https://github.com/spring-projects/spring-boot) | 有 [仓库](https://github.com/nestjs/nest) | 有 [仓库](https://github.com/fastapi/fastapi) | 有 [仓库](https://github.com/dotnet/aspnetcore) |

**[推测] 先争取已有 net/http 服务、需要逐端点授权和回归证据的团队。** 对路由库，迁移的净收益应是少维护权限表、少写身份测试装配（03、11、12）。对微服务框架，要求框架内建持久队列或原生多协议端点的团队仍不匹配，已有基础设施的团队可按 B12 进入外部联调（08–09、B7）。[Go-Zero 已提供 AI 工作流和可选 MCP](https://pkg.go.dev/github.com/zeromicro/go-zero#readme)，只列工具数量没有区分度。建议让两组 Agent 完成同一变更，用返工率检验 gGo 的价值（13、B4、B9）。

### 缺口分级与投资边界

| 级别 | 提案与依据 | 开发者或 Agent 少写什么、少错什么 | 取舍 |
|---|---|---|---|
| Must | A 可安装的 v0 与安全上手样例（B1、B8，10/15） | 避免猜测可用版本、照抄演示身份头和忽略启动错误（`examples/order/main.go:15–29`、`6c0bd96:README.md:39–42`） | 一份可测试的小服务、贡献与变更说明、支持范围。没有授权不发版 |
| Must | B 诊断与契约同源（B3–6） | 少手拼组前缀、权限、错误码，避免按错建议修复 | 先校正建议和示例，再做最小 map、docs llms 与 MCP 对照。禁止把权限未知导出成公开 |
| Must | 首版前 API 迁移（决策 3、B10） | 让开发者和 Agent 只需掌握一套带校验的构造与错误处理方式 | 单列破坏性迁移，调用方和测试一并更新，性能单独验收 |
| Must | C 工程证据和首次对照（B2、B9–10） | 少反复核查“通过”到底检查了什么 | 工程证据约束发布。AI 对照约束提效宣传，缺报告不阻断普通 HTTP 试用 |
| Should | D Gin、Chi 两条迁移路径（01、03、12） | 少重写旧 handler 与鉴权回归用例 | 先 Chi 标准 Handler，再 Gin 的上下文迁出。Echo 等第一个真实需求 |
| Should | E 事务与异步失败样例（B7、09） | 少写事务选择分支，避免把入队成功当作可靠交付 | 沿用 sqltx 与有界 Worker，展示回滚、背压和失败语义。优先验证既有 sqlc 查询和业务侧 ORM 的事务归属，ggorm 须先确认具体模块与版本 |
| Should | F 第三方中间件兼容验证（14） | 少逐个排查中间件顺序、取消与鉴权丢失 | 复用标准签名，按外部仓库固定版本验证，无自动加载 |
| Must | 分布式兼容证据（B11–12，D/E/F） | 让团队复用既有 RPC、消息、缓存与运维平台，少踩跨实例重试和状态错误 | 对宣称支持分布式的组合必需。先做一条跨服务订单流程，普通 HTTP 使用不强制安装中间件 |
| Could | G 有界 SSE 验证（B7） | 经常轮询的消费方可少写重试轮询 | 决策 4 有条件通过。仅在两家独立试点提出相同需求后启动。失败保留普通 HTTP |
| Could | H 静态样例复制与可选导出（B3） | 少复制目录、少手工维护完整离线索引 | 仅当上手失败可归因到复制步骤才考虑 new。llms-full、skills 索引及拓扑按需求开启 |
| Won't | W1–W8，详见九 | 放弃 DSL、生成业务代码、内置驱动、广铺协议、插件宿主、示例大而全和未经证明的承诺 | 避免用另一套类型、状态或运行时换取矩阵里的“有” |

[技术路线](technical-roadmap.md#为什么先选这六个方向)列出六项试验各自的退出条件。R1、R2 给首版 API 迁移提供行为依据，R3 在 B 的同版一致性之上比较两个版本。R4、R5 服务于 D/E，R6 汇总既有证据。

## 四、跨语言借鉴清单

只接受能落到失败断言的机制。命令均从项目根目录运行，现有用例见 B2 全量测试。下列 **拟** 用例和参数不在当前树上。所有具名测试须从 `go test -json` 中核对同名测试的 pass 事件，缺用例、跳过、空集合均算失败。

| 来源机制 | gGo 可执行规则与省下的工作 | 验证方式及阈值 | 原则判定 |
|---|---|---|---|
| [Rails routes](https://guides.rubyonrails.org/command_line.html#bin-rails-routes) → B | 只列已注册的完整方法、路径、权限、相对源码位置。Group、Raw、显式泛型各放一例，避免手拼路径 | **拟** `go test -json -count=1 ./cmd/ggo/... -run TestMapRoutes`，三类全过，order 5/5、额外项 0 | 守。只读快照，无第二套路由 DSL |
| [Laravel HTTP Tests](https://laravel.com/php/docs/12.x/http-tests) → A、D | 对同一写操作用匿名、少权限、具权限三种身份断言，迁移前后复用 HTTP 请求 | `go test -json -race -count=1 ./examples/order -run TestCreateOrderPermissionBoundary`，401、403、201 三项全过（`examples/order/order_test.go:21–41`） | 守。复用 testkit，不加认证替身到生产 |
| [Spring Boot 管理端点](https://docs.spring.io/spring-boot/reference/actuator/endpoints.html) → A | 样例以显式路径白名单暴露业务服务。业务入口不能读取 docs、metrics、pprof，管理端仅回环，pprof 默认关，避免复制公开诊断面 | **拟** `go test -json -race -count=1 ./examples/orderkit -run TestExposure`，四条路径含 openapi.json 均 404，管理端健康 200、pprof 404 | 守。样例外层标准 Handler 组合，不改内核挂载默认值 |
| [NestJS 测试替换](https://docs.nestjs.com/fundamentals/testing) → E | 同一服务显式传成功和失败仓储，在失败路径断言余额、状态均不变，免起整套基础设施 | **拟** `go test -json -race -count=1 ./examples/orderkit -run TestTxFailure`，成功、错误、panic 三种状态均吻合 | 守。只在消费方声明小接口，构造注入，不建 DI 容器 |
| [FastAPI 有效路由生成契约](https://fastapi.tiangolo.com/how-to/extending-openapi/) → B | 从同一 App 取 Endpoints 与运行时文档，按方法和完整模板双向比对。鉴权缺映射时拒绝发布，免抄第二份标签 | **拟** `go test -json -count=1 ./examples/order -run TestContractParity`，5/5，一例缺方案必须失败关闭 | 决策 2 已通过。兼容审查后同步修正在线、离线契约 |
| [ASP.NET Core 构建期 OpenAPI](https://learn.microsoft.com/en-us/aspnet/core/fundamentals/openapi/aspnetcore-openapi?view=aspnetcore-10.0) → B | 同一快照在两个空目录导出，拒绝时间戳、绝对路径、密钥和静默截断，免手工比发布包 | **拟** `go test -json -count=1 ./cmd/ggo -run TestReproducibleExport`，两份文件树逐字节相同，注入的敏感标记命中 0 | 守。离线命令，不加构建钩子或 SDK 生成器 |

### 八条原则逐项裁定

依据 `AGENTS.md:25–41`、`docs/architecture.md:22,29,62–67,75–96`。表中 **守** 是新设计必须满足的约束，**—** 表示不新增该类路径，均非现状认证。依赖列同时要求 core 只用标准库、kit 只向 core 和标准库取依赖、harness 与运行时隔离。无新增 kit 横向引用。

| 提案 | 零第三方 | 禁 init/可变依赖 | 校验构造器 options+error | 显式鉴权 | 错误单一处理 | 热路径零反射 | 资源有界 | 安全默认 |
|---|---|---|---|---|---|---|---|---|
| A 发布与上手 | 守 | 守 | 守 | 守 | 守 | 守 | 守 | 守 |
| B 诊断、快照、导出 | 守 | 守 | 守 | 守 | 守 | 守 | 守 | 守 |
| 首版前 API 迁移 | 守 | 守 | 守 | 守 | 守 | 守 | 守 | 守 |
| C 门禁与评测 | 守 | 守 | — | 守 | 守 | 守 | 守 | 守 |
| D 迁移 | 守 | 守 | 守 | 守 | 守 | 守 | 守 | 守 |
| E 事务、队列 | 守 | 守 | 守 | 守 | 守 | 守 | 守 | 守 |
| F 外部兼容 | 守 | 守 | — | 守 | 守 | 守 | 守 | 守 |
| 分布式业务装配与联调 | 守 | 守 | 守 | 守 | 守 | 守 | 守 | 守 |
| G 流式试验 | 守 | 守 | 守 | 守 | 守 | 守 | 守 | 守 |
| H 复制与索引 | 守 | 守 | 守 | 守 | 守 | — | 守 | 守 |
| R1 权限矩阵 | 守 | 守 | — | 守 | 守 | — | 守 | 守 |
| R2 状态不变量 | 守 | 守 | — | 守 | 守 | — | 守 | 守 |
| R3 契约比较 | 守 | 守 | — | 守 | 守 | — | 守 | 守 |
| R4 影响分析 | 守 | 守 | — | — | 守 | — | 守 | 守 |
| R5 本地故障回放 | 守 | 守 | — | 守 | 守 | — | 守 | 守 |
| R6 离线报告 | 守 | 守 | — | — | 守 | — | 守 | 守 |

所有新增样例以构造参数持有依赖，带校验的构造器使用返回 error 的函数式选项。新增业务路由含 Raw 必须显式三选一。下层只包装返回，边界只记录一次。启动期编译绑定计划，拒绝按请求扫描类型。拟议离线工具只读指定文件，快照上限 8 MiB、单次处理 5 秒，超限退出非零且不留半份产物。外部中间件验证在对方工程执行，不将第三方模块导入本仓运行时。

**没有获准的原则例外。** 以下三处有冲突可能，先给出收益、隔离范围与退回条件。其余无法论证的扩展归九。

- **B** 让客户端不再误判匿名访问，值得校正契约。不得从 RequireAuth 猜出 Bearer 或 API Key。只允许应用装配方提供已有方案与真实凭证位置，权限集来自 EndpointMeta。无映射、冲突或意外放宽时停止产出可发布 OpenAPI，保留本地差异报告。按决策 2，在兼容审查后将同一规则用于现有文档端点和离线导出。
- **首版前 API 迁移与 C** 按决策 3 统一带校验的构造器与校验 API。允许迁移调用签名，不据此改变 required、零值或 HTTP 错误语义。逐项比对迁移前后行为，出现未批准的差异或性能回退时撤回相应变更。V-1 至 V-3 继续留待 G4，决策 3 不代行 G4。
- **G** 决策 4 只在两家独立试点提出相同需求后允许最小的 core 响应包装器兼容改动。SSE 试验留在示例和受控测试，沿用 RequirePerm、连接上限、取消与写超时。不得绕开全局链或引入第三方运行时依赖。任一验收失败即退回普通 HTTP。

## 五、Phase 5（0–6 月）

[Phase 5 独立路线图与详细验收](roadmap-phase-5.md) · 2026-12-13 至 2027-06-13

**目标是让一个外部团队凭版本号独立启动服务，做一次权限变更，并从诊断、运行结果和导出契约得到相同答案。** [推测] 先把这条路径做通，才能区分试用流失究竟来自分发、行为还是工具。

| 顺序 | 范围、依赖与退出条件 | 主要风险与回退 |
|---|---|---|
| 1 · M0–1，A + B（诊断） | 按决策 1 核验发布主体、代码权属与模块路径控制权，分别验证 Go 1.26 和 1.27。并行验证两条错误建议，保持已有 ID、退出码 0/1/2，暂不引入规格中的 3，公开勘误与真实 CLI 能力表 | 在收到发布指令前只做本地预演，不打标签、不推送。若建议不可靠，保留原因、关闭错误提示文案，不取消拦截 |
| 2a · M1–3，独立的破坏性迁移 | 先冻结行为基准，再统一带校验的构造器与校验 API，迁移仓内调用、示例和评测夹具。首版和首次对照评测使用迁移后版本 | 若无法完成全面回归，暂停首版并回到迁移前基线，不把破坏性变更混入补丁版本 |
| 2b · M1–3，A + B | 一份可复制、检查启动错误的小服务，默认拒绝缺策略路由，区分演示身份与真实验证器。B5–6 达标后从同一快照导出契约，先让 order 和一条 Raw 夹具通过 | 没有安全映射时暂停相关契约发布。仅提供经核实的原始元数据和限制说明，禁止降级为 Public |
| 2c · M1–6，分布式行为基线 | 结合 R1/R2 固定 RPC 拒绝、同键重复、事务结果和跨租户缓存预期，交接 B12 样本 | 只做应用侧验证。未接真实组件时不得出具生产兼容结论 |
| 3 · M3–6，C + 首个 v0 | 先冻结反例、任务与基准，再做外部干净安装验证和首轮评测。B1–6 是对外试用的发布前提。决策 5 仅批准规模，运行未获授权前只做确定性校验 | 性能比较无效则重测，未过绝对预算记录偏差。未获模型预算则 AI 里程碑未达成，不能以示例测试代替 |

### 契约的输入边界

`App.Endpoints()` 提供完整路径、权限和声明过的错误码（`core/router.go:42–60`、`core/app.go:558`）。应用自有测试用 httptest 读取同一实例的 OpenAPI，导出本地快照。拟议 CLI 只读该文件，不扫描后自动执行业务程序，不访问运行中的服务。MCP 读取同一快照，保留原静态检索入口，对动态值、过期源码摘要和截断显式报不完整。不能由 AST 推断的项不得补猜。该范围只满足 `docs/harness-and-boundaries.md:129–132` 的一部分。

### 两阶段共同硬条件

以下是每次验收必须单独成功的现有命令，构建加四道门禁。依赖另按 `AGENTS.md:27–29` 原样执行三条命令，三者均须退出 0，核查 go list 本身也成功。diff、单包测试或未来脚本均不能替代。

```bash
go build ./...
go test -race -count=1 ./...
go vet ./...
test -z "$(gofmt -l . | grep -v -e testdata -e '.gomodcache')"
go run ./cmd/ggo check --mode=audit --format=json
```

audit 还须 `passed=true`、`total=0`，不增加基线豁免。两期均执行 `go test -race -count=1 -cover ./core/...` ≥85%，`go test -bench=. -benchmem -count=6 ./core/...` 各有 6 个样本。对触及热路径的变更，从同机、同 Go、同参数的基准提交与候选提交各取一份输出，串行运行，`benchstat base.txt candidate.txt` 看波动。**拟** `python3 scripts/check_perf.py base.txt candidate.txt` 逐行算中位数比值，候选/基线 <1.10 且分配不增，缺样本或不匹配退出非零。只作本地发布验收，现行工作流没有这项拦截。

[已验证] 年度基线核验时按阶段分册和第四节所列现有命令复跑，TestCreateOrderPermissionBoundary、TestStrictAuthRejectsUnsetEndpoints、TestRules/GGO001–007 均返回 JSON pass。第六节 data、jobs 三轮 race 也通过。这些结果不覆盖标为拟议的新断言。

### Phase 5 验收摘要

先以 R1、R2 冻结订单行为，迁移后再据 R3 解释契约变化。详见[试验验收](roadmap-phase-5.md#试验验收)和[发布验收表](roadmap-phase-5.md#阶段验收与交接)。拟议命令仅用于未来复验。

| 结果 | 命令与最低条件 |
|---|---|
| 可迁移 | **拟** `go test -json -race -count=1 ./core/... ./kit/... ./examples/... -run TestAPIMigration`，已知调用方更新 100%，未批准的行为差异 0 |
| 可安装 | **拟** `bash scripts/verify_release.sh "$TAG"`，首版 v0.1.0，Go 1.26 和 1.27 干净安装全过。未授权发布时此项未达 |
| 可核对 | **拟** `go test -json -count=1 ./examples/order -run TestContractParity`，order 5/5、鉴权无歧义。另按分册核验两条诊断建议、Raw、分组和离线导出 |
| 可评测 | 第七节校准与汇总命令，10/10 题校准通过，获准运行后 100 条有效记录、六项可计算。不得以本地试验代替模型数据 |

## 六、Phase 6（6–12 月）

[Phase 6 独立路线图与详细验收](roadmap-phase-6.md) · 2027-06-13 至 2027-12-13

**目标是两家独立团队在生产使用，且升级时能重放关键行为。** [推测] 优先让首批试点保住既有 HTTP 客户端、事务与权限语义。若 M6 尚无外部安装成功记录，继续 A/B，暂停 G/H 和第二条迁移线。生产案例与工程完成度分别报告，少一个都不宣称年度目标达成。

| 顺序 | 依赖 Phase 5 的产出与范围 | 风险与回退 |
|---|---|---|
| 1 · M6–8，D | 用 A 的固定标签和 B 的方法、路径、权限快照重放 Chi 请求，再验证 Gin。仅迁移一个带所有权检查的订单切片。记录旧框架状态码、参数、错误体与取消语义 | 存在未解释的差异即停止切流，原处理器继续服务。旧框架由外部试点持有，仓内只收脱敏请求与预期响应 |
| 2 · M8–10，E | 用 A 的组装方式和 C 的 race 基线验证事务提交、错误和 panic 回滚。核对既有 `DBTX` 方法集，按[Phase 6 E](roadmap-phase-6.md#e-业务侧存储复用)验证具体数据访问方案。订单提交与任务入队分开演示 | 不满足既有 sqlc 方法集就退回 database/sql。事务成功而队列满时不得让调用方盲目重做扣款。需可靠交付的业务继续使用其现有持久系统 |
| 3 · M10–12，F + C 复评 | 用 B 的行为断言验证外部标准中间件，按版本登记结果。用 C 冻结协议重跑并公布负结果 | 不兼容就撤掉该版本兼容声明，保持标准 Handler 入口。模型版本变化则重建两组对照，禁止跨版本归因 |
| 贯穿 D/E/F · 分布式联调 | 用 Phase 5 的样本依次接入独立下游、真实消息代理、共享缓存与服务发现，再做双实例切流 | 无法证明恢复时保留原实现及待发事件，先暂停第二个适配组合和 R6 |
| 条件项 G/H | G 依赖 A 安全入口、C 资源基线和两家独立试点的同类需求记录（决策 4）。H 仅在 5 次独立试用中 ≥2 次卡在复制时试行固定文件复制，扩展索引还需 ≥2 家提出离线需求 | 未触发即不立项。G 失败沿用普通请求。H 不覆盖已有目录，不能稳定复现就保留手工复制和短索引 |

### Phase 6 验收摘要

承接共同硬条件与 Phase 5 的 A/B 回归。R4 只建议测试顺序，R5 复核失败副作用，R6 在证据齐备后试用。详见[试验验收](roadmap-phase-6.md#试验验收)和[年度交付验收表](roadmap-phase-6.md#阶段验收与年度结论)。

| 结果 | 命令与最低条件 |
|---|---|
| 可迁移与恢复 | **拟** `go test -json -race -count=1 ./examples/migration/... -run TestReplay`，两框架各 ≥6 例，无未解释差异。`go test -json -race -count=3 ./kit/data ./kit/jobs` 三轮通过，另验证提交后入队失败不重做扣款 |
| 分布式应用 | 在试点工程执行[五组拟议验收命令](distributed-ecosystem.md#分布式验收)，每组均过三轮。两个 API 实例同键 100 次请求只落一单，消费者业务效果一次，跨租户泄露 0 |
| 可核实的采用 | **拟** `python3 scripts/check_adopters.py --min-orgs 2 --min-days 30`，两家组织分别满 30 天。**拟** `bash scripts/verify_compat.sh "$REPORTS"`，至少两个独立组件有兼容证据 |
| 可复核的升级 | **拟** `python3 scripts/check_release_history.py --months 12`，目标 ≥4 个合规版本。另报六维复评结果及性能达标率。条件试验不能抵扣未达目标 |

## 七、成功指标

[企业验收方案](production-acceptance.md)逐个服务判定功能完整性、预生产恢复能力、真实灰度及连续 30 天表现。采用数按组织去重。单个服务通过稳定性验收和年度两家生产采用分别取证。交接时附[候选验收单](acceptance-record.md)。

[推测] 以下数字为立项建议，不是趋势预测。成本为每次测量的增量预算，多个指标复用同批记录。无分母记 N/A，不把未知填成零。**年度判断顺序是独立生产采用、工程可信、AI 净收益**。星数和下载量只用于判断传播，不能抵扣权限回归或替代生产证据。

### 采纳度

| 指标 | 现状基线 | M12 目标 | 测量方式 | 测量成本 |
|---|---|---|---|---|
| GitHub stars | [待核实] B1 无远端，N/A | ≥100 | 公开后按月读取[仓库 API](https://docs.github.com/en/rest/repos/repos#get-a-repository) 的 stargazers_count，保留日期和仓库 ID | 1 次请求/月 |
| Go module 下载量 | [待核实] 无可用日志，N/A | 首批自愿提供统计的固定代理，末 90 天 ≥100 次 | 只计该模块 `/@v/版本.zip` 成功 GET、HTTP 200，剔除已标识的项目 CI 和探针。按[Go 代理协议](https://go.dev/ref/mod#goproxy-protocol)在代理侧汇总，按月报代理数，不收身份数据，不外推全网 | 首次约 2 小时，之后每代理每月 10 分钟 |
| 外部生产案例 | 已登记 0，实际未知（B1、B8，仓内无 adopters 名册） | ≥2 家 | 经同意记录独立组织、版本、上线与复核日期、可核实负责人。连续生产 ≥30 天计 1 家，排除示例、内部和重复服务 | 每家约 30 分钟/季 |
| 迁移覆盖 | 0 条合格路径（本次 `git ls-files 'docs/*'` 未发现专门指南） | ≥2 个框架 | 指南、来源版本、脱敏样本和第六节 TestReplay 同时具备，按来源框架去重 | 每版本 1 次测试及 15 分钟复核 |
| 第三方中间件或插件 | 已验证 0，实际未知（B1、矩阵 14） | ≥2 个 | 只算独立维护、可定位公开版本、当季通过 F 的组件，按模块路径去重，不计官方 kit | 每组件约 20 分钟/季 |

若代理方不提供可核验的聚合数据，该项保持 N/A 且不能宣称达标。首版前锁定观察窗口与代理名单，新增代理单列。下载请求没有用户去重能力。

### 工程质量

| 指标 | 现状基线 | M12 目标 | 测量方式 | 测量成本 |
|---|---|---|---|---|
| 通过分布式联调的组合 | 0 套完整证据，局部探针见 B12 | ≥1 套真实多副本组合，五组各过三轮 | 按服务、SDK、驱动、拓扑与配置摘要去重。单独登记生产证据，不与插件数混算 | 每个版本组合一次隔离环境联调，记录节点小时和复核工时 |
| 性能预算达标率 | 4/6，完整场景 1/3，规格全链[待核实] | 6/6、3/3，PR 退化 <10% | 延迟和分配分别计分，用第五节命令。仓内代理与规格场景分表，缺等价链不能宣称规格全绿。无新增依赖，缺 OTel 实装证据保留未验证 | 单侧本机实测 22.137 秒，配对约 1–3 分钟 |
| core 语句覆盖 | 88.7% | ≥90%，每次 ≥85% | 同 Go 工具链跑第五节 race + cover，按 core 包，不合并示例 | 本次独立包报告 1.759 秒 |
| 门禁全绿率 | 本地 1/1，历史 CI N/A（B2） | 末 90 天 ≥95%，发版 100% | 按候选 SHA 的首次完整四门禁全过数/候选数，缺失不算成功，重跑不抹首败。另列发版 SHA 最终结果 | 复用现有日志，每月约 10 分钟 |
| 契约一致性 | order 路径 OpenAPI 5/5，MCP 0/5，必需鉴权表达 0/5，CLI N/A | 已发布样例及试点快照 100%，误报 0 | 按 `method + 完整模板` 双向并集，逐路由比对权限集合、成功状态、已声明错误码和 schema 在适用输出中的投影。短索引只比引用与摘要。空集、重复或未知均失败 | 每例一次内存导出与对比，预算 1 分钟/版 |
| 发布节奏及兼容 | 0 个本地标签，无可比区间（B1） | ≥4 个 v0 正式标签，首个 ≤M6，此后间隔 ≤90 天，兼容记录 100% | `git tag --list 'v0.*' --sort=version:refname` 与公开发布日期、CHANGELOG、安装及回放结果核对。排除预发布，禁止复用标签。补丁不破坏，次版本破坏须先列弃用与迁移，并保留至少一个次版本过渡 | 每版约 30 分钟加安装时间 |

决策 1 已通过首版与兼容策略，参照 [Go 模块发布流程](https://go.dev/doc/modules/release-workflow)。上表的发版次数和间隔仍为建议目标。不为凑节奏空发版。若预算与安全校验冲突，保留校验并记录目标未达。

### AI 友好度与首次跑分

**[已验证] 六项基线均为空。** 口径沿用 `evals/README.md:3–28`，对照为同一份可构建 Go 业务起点，off 只给通用 Go 工具，on 额外提供固定规格摘要、四个 MCP 工具和 ggo check。两组都由独立评分程序运行相同行为检查与完整门禁。比较的是工具组合的增量，不推断模型能力或其他框架的效率。

1. **M1–2 校准。** 修正 B9，T01/T03 调用构建好的 CLI，T04/T05 用隔离的缺陷起点。T02 明示业务 422 与 core 默认 400 的差异（`evals/tasks.json:6`、`core/error.go:30–35`），不得改 core 来过题。每题一份冻结行为断言，未做修改必须失败、参考补丁必须通过。记录任务、起点、评分器摘要及失败原因，避免只跑原有测试就得分。
2. **M3–4 首测。** 按决策 5 规划规模。10 题全部校准、首版 API 迁移回归通过，并另行确认模型、数据边界与费用上限后，固定模型版本、提示、工具权限、Go 版本、缓存条件和预算，按题随机交错两个组。10 题 × 2 组 × 5 次独立新会话 = 100 次，五次均从原始起点开始。每次隔离工作区、无凭据、限 15 分钟及 50k 总 token，最多 25 串行小时、500 万 token。费用按获准模型的实付记录。保留首次提交与后续修复事件，评分器独立只读，禁止改题、改基线或跨组复用结果。
3. **M5–6 发布结果，M12 复评。** 每条记录含 run ID、题目、组别、轮次、模型与版本摘要、token、时间、轮次事件、人工介入、改动行数与 audit 指纹。拒收 verify-only、缺字段、重复或不同模型混批。工具故障另记并按预先规定补同一格，模型失败和超时不得换样。发布脱敏逐题汇总、两组分母和按题配对差值，按题重采样给 95% 区间。10 题不能代表所有业务。

**拟** 在替换占位驱动并补齐汇总字段后，使用获准的 MODEL 和一次性 RUN 目录，以下每步均须退出 0。现有脚本不支持这些完整参数。

```bash
python3 evals/verify_fixtures.py --tasks evals/tasks.json
bash evals/run.sh --model "$MODEL" --rounds 5 --tasks evals/tasks.json --out "$RUN"
python3 evals/summarize.py --input "$RUN" --require-pairs 50 --metrics 6 --out evals/baseline.md
```

| 指标 | 现状基线 | M12 目标（on 相对同期 off） | 测量方式 | 测量成本 |
|---|---|---|---|---|
| Pass@1 | N/A，B9 | ≥80% 且提高 ≥10 个百分点 | 各组首次提交即通过全部校验数/50。超时、未交和首交前人工纠偏记失败 | 共用 100 次运行，首次补丁各验一次 |
| Token 消耗 | N/A，B9 | 中位数 ≤85% × off | 每次累计输入加输出，含工具返回与注入内容，所有样本计入 | 100 条用量记录 |
| 验证税 | N/A，B9 | 降低 ≥5 个百分点 | 以一次模型响应为一轮。每次任务中请求验证或按失败修复的轮次/总轮次，取组均值。同轮只计一次，评分器不计入。零轮次无效，未提交按失败另列 | 事件标注，抽核每组 5 条约 1 小时 |
| 端到端时延 | N/A，B9 | 中位数 ≤80% × off | 从 prompt 至首次通过 verify 的挂钟秒数。未通过按 900 秒封顶，另报成功样本中位数与超时率 | 共用时间戳，汇总 <1 分钟预算 |
| 返工率 | N/A，B9 | ≤10% 且不高于 off | 含人工方向修正的任务数/50。按统一干预准则记录首交后提示，另报未解决率，禁止把未解决算作节省 | 每组抽核 5 份会话，约 1 小时 |
| 违规密度 | N/A，B9 | ≤1 条/千行且不高于 off | 对首交补丁跑全量 audit，用起点指纹扣除旧债。新增违规总数 ×1000 / 手写 Go 增删行总数。排除生成与格式噪声，零分母 N/A | 每份补丁一次 audit，可复用评分结果 |

**[推测] 宣传门槛。** 首过率、验证税同时达目标，按题配对区间均支持改善，且其余四项均未变差、越权反例漏放为 0，才对这组任务声明收益。若只提高速度却增加返工，保留原始结果，优先回查 B4–6，暂缓 H。

## 八、风险与取舍

### 触发后怎么收缩

| 风险 | 触发信号 | 预防措施 | 触发后动作 |
|---|---|---|---|
| 分发失败掩盖产品问题（B1） | M3 无获准发布主体，或空缓存安装失败一次 | 提前在空目录核对模块路径、Go 版本和许可 | 继续本地演练，停止对外宣称可安装，暂停 G/H |
| 导出误导授权（B4–6） | 受保护操作显示可选，或反例建议错一项 | 负例与运行时快照双向比对 | 暂停契约发布和受影响版本升级，发布勘误后复验 |
| 数据写入脱离事务或 panic 后占用连接（B11） | 回滚后行数非零，或取消前连接未归还 | 固定唯一事务管理者，在事务外读回并核对池占用 | 暂停该组合的兼容声明，先解决基础清理问题 |
| 性能数字挤压正确性（B10） | 同机退化 ≥10%、分配上升或校验行为改变 | 单变量剖析，固定输入和基准版本 | 退回上个等语义实现，不降鉴权、严格解码或日志要求 |
| 示例被当作生产方案（B7–8） | 试点依赖 data_scope 隔离、演示身份或可靠投递 | 明示默认全量、模拟身份和内存重试丢失边界 | 不将该配置列入生产案例。涉及跨部门隔离时先由业务做拒绝测试 |
| 评测失真（B9） | 不改代码即可过题、两组模型不同或评分器可改 | 独立校准、固定摘要、保留首交 | 作废受污染的整对样本，保留审计记录，停止对外比较 |
| 局部验证被外推为分布式保证（B12） | 重投产生多次效果、过期缓存覆盖新值或跨节点取消失效 | 分开记录进程内与外部证据，冻结失败样本 | 停止切流，保全未确认消息，绕过缓存并限制回源，撤下相关组合的兼容声明 |
| 试点无转化（第七节） | M9 无一家达到 30 天生产标准 | 记录安装、首次授权变更、首次升级在哪一步中断 | 不扩协议或插件目录，集中修复出现次数最多的阻碍 |

### 五项决策与裁决记录

五项均已于 2026-12-13 裁决，以下为路线图决策，不代表实施完成。反转成本为 [推测]。

**决策 1 已裁决 · 2026-12-13 · 用户在本次对话确认。** 批准以下政策，暂不执行发布。

- **发布范围** 采用 A，有条件以 `github.com/ggo-framework/ggo` 公开 v0。发布前核清权利归属、维护主体及模块路径控制权，通过干净安装验证，再由用户明确指示发布。
- **许可证** 对有权许可的 gGo 自有代码采用 [Apache-2.0](https://www.apache.org/licenses/LICENSE-2.0)。第三方材料保留原许可及归属声明，包括若依前端的 MIT 声明（`examples/ruoyi/ui/LICENSE.upstream:1–13`）。根许可证尚未落地。
- **版本策略** 首版 `v0.1.0`。补丁保持兼容。破坏性变更只能在次版本引入，须提前声明弃用、提供迁移说明，保留至少一个次版本的过渡期。已发布标签不得复用。
- **Go 支持** 最低 Go 1.26.0，与 `go.mod:3` 一致。Go 1.26 和 1.27 均通过验证后才对外承诺支持。当前 CI 只使用 1.27（`.github/workflows/ci.yml:15–17`），1.26 仍待验证。

**决策 2 已裁决 · 2026-12-13 · 选 B，尚未实施。** 兼容审查后统一修正现有 `/docs/openapi.json` 与离线导出，维护一套契约。应用显式提供真实凭证方案及位置，端点策略和权限取自 `EndpointMeta`。映射缺失或冲突时拒绝生成误导性文档，不能将受保护操作描述为可匿名访问。保持业务鉴权与业务响应状态码不变。审查时比对变更前后的契约快照，核对现有文档消费者的适配需求。

**决策 3 已裁决 · 2026-12-13 · 选 B，尚未实施。** 在首次公开发布前单列破坏性版本迁移，统一构造器和校验 API，迁移调用方并全面回归。新旧签名对照及迁移说明随首版提供。性能收益待验证，原预算与四项硬门禁不变。此裁决不确认 G4，也不豁免 V-1 至 V-3。公开后按决策 1 的兼容政策执行。

**决策 4 已裁决 · 2026-12-13 · 选 B，有条件通过，尚未实施。** 两家独立试点提出相同需求后，才允许为有界 SSE 试验对 core 响应包装器做最小兼容改动。须验证真实连接、权限、慢读、取消和连接上限，并将这些场景纳入后续版本兼容回归。未触发前维持现状，未通过前不承诺 SSE 支持。此次不批准其他协议、驱动或新增依赖。

**决策 5 已裁决 · 2026-12-13 · 选 A，仅批准评测规模。** 先校准全部 10 题，每题原始夹具必须失败、参考补丁必须通过。校准通过后按 Harness 开、关两组各 50 次规划首次评测，共 100 次，报告第七节六维指标。实际运行前另行确认模型、数据边界和费用上限。未授权调用模型、对外发送代码或付费，未产生真实跑分。

| 决策与状态 | 选项 | 裁决与依据 | 选错后的反转成本 |
|---|---|---|---|
| 1 · 已裁决，能否以当前模块路径发布 | A 许可审定后公开 v0，B 仅受邀试用，C 继续内部验证 | **A 已通过，暂不发布**。具体条件见上方记录，当前分发基线见 B1 | **高**。已分发版本无法靠删标签收回，换路径会波及所有 import 和升级说明。B/C 转 A 则需重做外部基线 |
| 2 · 已裁决，如何处理 B6 | A 保持线上输出，仅离线纠正并拒绝发布有歧义的文档，B 经兼容审查修正线上 OpenAPI 和离线输出，C 新增独立版本端点 | **B 已通过**。先完成兼容审查，线上与离线共用显式凭证方案，业务行为不变 | **中高**。现有消费者可能据文档生成客户端，需通知、双版本快照和一次升级验证。不能安全表示就撤下受影响文档，不能回退为假公开 |
| 3 · 已裁决，性能与历史 API 债务 | A 保持预算和签名，等语义优化，B 单列破坏性版本迁移构造器及校验 API，C 冻结优化只报偏差 | **B 已通过**。利用首次公开前的窗口统一 API，迁移成本和性能收益分开验收 | **低到高**。A 可单补丁撤回，B 要逐个迁移构造器调用方并重测全部绑定类型，C 会延长超支期 |
| 4 · 已裁决，协议和依赖边界 | A 只验证现有标准接口，B 有两家需求后批准极小的 core 响应包装兼容变更，C 将协议或持久驱动交给独立外部项目另审 | **B 有条件通过**。B7 已复现刷新失败。达到试点门槛后只允许最小包装器兼容改动，保持 core 和 kit 的依赖边界 | **高**。暴露新接口后需长期维护写入、取消和中间件组合语义。A 的损失是延后流式试点 |
| 5 · 已裁决，首次对照评测规模 | A 校准后规划完整 100 次，B 仅做小样本调试，C 暂停模型评测 | **A 已通过**。两组各 50 次，执行与费用另行授权，达到预算即停（B9、第七节） | **中**。模型或题集变化需重做两组，最多再投入一轮预算。B/C 不能支撑 AI 采纳结论 |

## 九、明确不做的事

| Won't | 一行理由 |
|---|---|
| W1 · core/kit 引入新运行时依赖、kit 互相捆绑 | 违反分层，迫使只需要 HTTP 的使用者承担驱动或 SDK 的升级成本（B2） |
| W2 · `ggo gen module`、业务代码生成、第二套 DSL、反射式 DI | 增加第二份契约和初始化路径，难以从普通 Go 源码复核行为（B3、B5、B10） |
| W3 · 自研 ORM、查询构建器或内置 GORM/sqlc 生成链 | 先验证现有 Executor 对真实查询是否够用，避免同时维护事务和模型语义（B7、E） |
| W4 · 内建 Redis 驱动、分布式调度与可靠投递保证 | 内存 Worker 不提供这些保证，自写驱动也无法用现有排空测试证明可靠性（第二节、E） |
| W5 · 同时铺开 gRPC、WebSocket、GraphQL 或无界 SSE | 现有包装连 Flush 都未通过，新增协议会扩大鉴权、关闭与资源验证范围（B7、G） |
| W6 · 动态插件宿主、全局注册和隐式 init | 既有 Handler 与 Module 支持显式装配，新增动态入口会削弱依赖可见性（`core/health.go:18–37`、F） |
| W7 · 将 RuoYi 补成完整后台产品 | tool/gen、druid 和 server 看板不验证核心采纳路径，data_scope 全量必须披露，不宣称已隔离（B8） |
| W8 · 用放宽预算、跳过门禁、占位跑分或新增钩子换取完成度 | 与真实基线和已裁决的仓库边界冲突（B2、B9、`docs/project/INSTANCE.md:155–156`） |
