# gGo 生态复用与接入验证

[Agent 开发索引](agent-index.md) · [P5-01 事务清理](agent-queue.md#p5-01-事务清理)

[技术路线与提案索引](technical-roadmap.md#八个方向与全部提案) · [年度六项试验](roadmap-2027.md#六个近期演进方向) · [Phase 5](roadmap-phase-5.md) · [Phase 6](roadmap-phase-6.md)

**优先复用团队已有的 RPC、消息、缓存、数据访问和运维生态。** gGo 自己维护的部分是权限与业务预期、证据格式、未验证项和回归判定。一次接入试验不能代表所有驱动、方言或生产部署。

2026-12-13。下文“本地实测”指本次实际执行，“文档核对”指查阅对应项目的发布文档，“候选”与阈值均为 [推测]。不新增本仓模块依赖，不改 CI、Makefile 或运行时。依赖边界见 `AGENTS.md:25–31` 和 `docs/architecture.md:62–67`。

## 分布式生态入口

先读[端到端订单流程和生态替换表](distributed-ecosystem.md#生态选择与替换成本)。在做技术选型之前，先确定哪个系统拥有真实状态、哪个组件负责重试、失败后怎样核对结果。外部组件进入业务项目或独立适配工程，不能进入 core 或 kit 的运行时依赖。

| 场景 | 候选生态 | 本次验证到哪一步 |
|---|---|---|
| 服务间调用 | gRPC-Go、Connect、Kitex、HTTP | 回环 TCP 上验证了 gGo 受保护入口发起 gRPC 一元调用、截止时间与取消。无原生 RPC 端点承诺 |
| 事件与任务 | NATS JetStream、Kafka、RabbitMQ、RocketMQ | 复现内存 Worker 同键执行两次，另验证 SQLite 去重样本。真实代理与消费组待验 |
| 共享和本地缓存 | Redis、Valkey、Memcached、Ristretto | 内存模型验证租户键与版本顺序。真实 TTL、失效与故障待验 |
| 服务治理与可观测 | Kubernetes、Consul、etcd、OpenTelemetry、Prometheus | 当前可复用启停、探针和进程内保护，跨节点寻址、全局配额与追踪需实测 |
| 存储 | database/sql、sqlc、GORM、已有业务封装 | 仅下文指定 SQLite 路径做过实测，不能推广至其他驱动 |

[联调协议](distributed-ecosystem.md#分布式验收)按具体版本组合验收。下文的事务测试只回答数据库接入问题，不能替代 RPC、MQ 或 Cache 的兼容证明。

## 六项近期试验怎样复用

| 试验 | 复用来源和证据 | gGo 还需要负责什么 | 首轮验证与退出条件 |
|---|---|---|---|
| R1 权限矩阵 | 已用 [httptest](https://pkg.go.dev/net/http/httptest) 和 testkit（`testkit/testkit.go:37–58,206–225,247–258`）。业务已用 [Casbin](https://github.com/apache/casbin) 时，在业务侧把其判断作为被测结果 | 单独冻结身份、资源归属、列表可见性和副作用。禁止用当前鉴权器给自己生成正确答案 | Phase 5 的 20 格与所有权反例。外部权限引擎与预期不符时先保留业务检查，不向 core 塞策略语言 |
| R2 状态不变量 | 普通 Go 表测试、`-race`、[Go fuzz](https://go.dev/doc/security/fuzz/) 和 [testing/synctest](https://pkg.go.dev/testing/synctest) | 为动作序列定义允许终态。fuzz 可缩减输入，虚拟时间只用于受控的进程内时序测试，不能保证重放任意并发交错 | 先过六种迁移和同单竞争。外部数据库、真实网络另做集成测试，不能拿虚拟时间代替 |
| R3 跨版本契约 | [oasdiff](https://github.com/oasdiff/oasdiff) 比较 OpenAPI，独立的 [apidiff](https://pkg.go.dev/golang.org/x/exp/apidiff) 辅助找出 Go 导出 API 变化。两者均为仓外工具候选，未安装验证 | 自己比较 RequirePerm、完整权限集、已声明业务码、缺失映射与快照新鲜度。调用方还须编译和回放 | 对十份样本比较工具结果和人工预期。只给工具本地、无外部引用的快照，禁止联网解析。误判时回退到字段对照与源码审查 |
| R4 变更影响分析 | 已有 `golang.org/x/tools v0.53.0`（`go.mod:5–8`、`analyzer/run.go:15`）。先用 [go/packages](https://pkg.go.dev/golang.org/x/tools/go/packages)、go/types、AST，确有跨函数漏报再试 [SSA](https://pkg.go.dev/golang.org/x/tools/go/ssa) | 从变更符号关联路由、测试和源码位置，标明动态调用未知。分析器只处理可信本地工程，结果供 CLI、MCP 和编辑器共用 | 八份可判定补丁不漏标注，两份动态案例报未知。影响推荐只能排先后，不能跳过最终全量门禁 |
| R5 本地故障回放 | 现有 FakeClock、httptest、内存替身和 `go test -json`（`testkit/clock.go:16–43`、`testkit/testkit.go:68–101,247–258`） | 固定依赖返回、合成身份、时钟和副作用。事务回滚必须读取数据库结果及连接占用 | 五类故障各三轮。缺失外部状态时报告不可复现，不记录生产凭证或连接生产服务 |
| R6 Studio 离线报告 | [html/template](https://pkg.go.dev/html/template) 与 JSON 足以试验本地报告。由受信模板处理不可信数据，优先使用静态页面 | 验证版本与摘要，标出缺失和截断，不执行输入里的命令。严禁将外部内容标为可信 HTML | 五类输入、五人对照。收益不足时保留 JSON 和 Markdown，不引入 Web 服务或前端运行时 |

[已验证] 本机 `go list -m all` 输出含 `golang.org/x/tools v0.53.0`，没有 GORM、Sponge、sqlc、oasdiff 模块。`go doc testing/synctest.Test` 与 `go doc golang.org/x/tools/go/packages.Load` 在 Go 1.27.3 可读。模块列表与 API 存在只能证明复用起点，不能证明以上候选都已集成。

## ggorm、GORM 和 sqlc 怎么选

**[待核实] ggorm 的完整模块路径与版本。** 当前仓库没有指定 ggorm。公开项目中可查到 [Sponge 的 ggorm](https://pkg.go.dev/github.com/go-dev-frame/sponge/pkg/ggorm) 和 [另一同名仓库](https://github.com/hanwenbo/ggorm)。前者的 InitMysql 返回 `*gorm.DB`，包页同时提示该路径不在模块最新版本中。不能把同名包、不同模块路径或 GORM 本体的试验合并记为同一项兼容结论。

| 业务方现状 | 建议接法 | 必须核验的边界 |
|---|---|---|
| 已有 database/sql | 继续由 `kit/data.TxManager` 管理事务，仓储从回调 ctx 取 `sqltx.Executor(ctx, db)` | 该接口只有 ExecContext、QueryContext、QueryRowContext 三个方法（`kit/data/sqltx/sqltx.go:13–37`）。先在目标驱动复核下方 panic 清理行为 |
| 已有基于 database/sql 的 sqlc 查询 | 若生成包有 [Queries.WithTx](https://docs.sqlc.dev/en/latest/howto/transactions.html)，在事务回调中取非空 `sqltx.Current(ctx)` 并交给 WithTx，仓外编译验证 | 官方示例的 DBTX 还要求 PrepareContext。不能假设 gGo 的窄接口可直接传给所有生成包。pgx 版本须另验。本仓不引入生成链 |
| 已有 GORM 或返回 *gorm.DB 的 ggorm | 优先让业务仓储通过 [GORM Transaction](https://gorm.io/docs/transactions.html) 管理这一工作单元，所有查询显式使用回调 tx。gGo 只调用业务接口 | 不叠加两个独立事务管理器。初始化、连接数、超时、日志脱敏和生命周期由业务装配方确认。ggorm 的选项、读写分离或插件行为仍须按完整版本验证 |
| 已有 gGo 事务，且同一事务内必须混合 ORM 和原生 SQL | 单独验证驱动能否接收原 `*sql.Tx`。本次仅对 [GORM SQLite 的 Config.Conn](https://pkg.go.dev/gorm.io/driver/sqlite@v1.6.0#Config) 做了小样本试验 | 复用连接池或传 ctx 均不等于绑定事务。无法证明两次写同进同退时，该工作单元保持一种访问方式。不要在每个请求重新初始化 ORM |
| 全新服务且无 ORM 需求 | 用已有 database/sql 作为对照，先在应用层完成真实查询 | 只有在外部团队能证明节省了重复操作且通过同一行为测试时，才讨论复用封装。不在 core 或 kit 中自研 ORM |

`docs/core-api-spec.md:231` 中写有适配目标。当前 `kit/data/data.go:16–20,59–99` 实现的是标准库事务。表中建议不构成 gGo 已内建适配器的声明。

## 执行范围

P5-01 的最小复现只需要本仓、Go 和下方的临时 overlay。外部 GORM 对照使用独立模块与临时数据库，历史命令中的 orm_test.go 不在仓库内。后继可在获准的业务验证工程中按下表重建输入，不能向根 go.mod 添加驱动来复跑历史样本。业务侧存储验收归 X-11，与 X-04 分布式联调独立记分。

## 外部事务试验

[本地实测] 基准提交 `6c0bd96` 的工作树，Go 1.27.3 darwin/arm64。仓外临时模块仅以本地 replace 引入 gGo，使用缓存中的 `gorm.io/gorm v1.31.2`、`gorm.io/driver/sqlite v1.6.0`、`github.com/mattn/go-sqlite3 v1.14.22`，设置 `GOWORK=off GOPROXY=off`。测试使用临时文件库、最多两条连接、单次上下文 3 秒。没有改动本仓 go.mod 或 go.sum。RuoYi 使用另一驱动 modernc（`examples/ruoyi/db.go:15–19`），本结果不等价于该示例或其他数据库的兼容验证。

每项从空表开始，执行一轮主动返回错误和一轮正常提交，从事务外重新读取行数。混合路径写两条，其余各写一条。

| 事务归属与写法 | 错误回滚后行数 | 正常提交后行数 | 结论 |
|---|---:|---:|---|
| GORM 开事务，使用回调 tx.Exec | 0 | 1 | 本样本吻合 |
| gGo 开事务，使用 sqltx.Executor | 0 | 1 | 本样本吻合 |
| gGo 开事务，原生 SQL 和 GORM SQLite 显式绑定同一个 *sql.Tx，各执行一次插入 | 0 | 2 | 仅证明该版本该驱动的 Exec 样本可行 |
| gGo 开事务，GORM 只调用根句柄的 WithContext(ctx).Exec | **1** | 1 | 负向对照。外层回滚未撤销 ORM 写入，禁止作为共享事务接法 |

实际命令 `go test -race -count=3 -run TestOwners orm_test.go` 在临时模块退出 0。最后一行刻意断言能观察到残留记录，因此测试通过并不表示这种接法安全。仍未覆盖 ORM 模型回调、关联写、嵌套保存点、读写分离及其他方言。

### 先解决 panic 后连接占用

[修复前实测] 仓外独立的 `TestPanicCleanup` 连续三轮都失败。事务内写入后 panic，外层恢复时 ctx 仍有效，`db.Stats().InUse` 为 1。调用方取消 ctx 后 InUse 回到 0，行数为 0。另用仓内 ggo_mem 桩驱动隔离 ORM，三轮在恢复 30 ms 后仍为 1。这是连接未在上抛前释放的证据，不能推断所有连接都会永久泄漏。

修复前代码定位见 `6c0bd96:kit/data/data.go:88–98,101–109`。当时 runSafe 直接重新 panic，调用处检查返回错误并执行回滚的分支没有机会运行。原有 `kit/data/data_test.go:139–149` 检查 panic 是否重新抛出，没有核对事务释放。[database/sql.BeginTx](https://pkg.go.dev/database/sql#DB.BeginTx) 在上下文取消时回滚，故需在取消之前检查，否则会漏判。

下方可从仓库根目录重放独立探针，仅使用临时文件和现有桩驱动。P5-01 修复后预期通过。[验收工作树](acceptance-baseline.md#复跑关键行为)已验证原 panic 保留、调用方取消前连接占用回到基线、SQLite 无残留写入，三轮全过。外部 ORM 及目标数据库仍需按各自版本独立验证。

```bash
d=$(mktemp -d)
cat > "$d/cleanup_test.go" <<'GO'
package data_test

import (
	"context"
	"database/sql"
	"github.com/ggo-framework/ggo/kit/data"
	"testing"
	"time"
)

func TestProbePanicCleanup(t *testing.T) {
	db, err := sql.Open("ggo_mem", "")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tm, err := data.NewTxManager(data.TxConfig{DB: db})
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer func() {
			if recover() != "probe" {
				t.Fatal("unexpected panic")
			}
		}()
		_ = tm.WithinTx(ctx, func(context.Context) error { panic("probe") })
	}()
	time.Sleep(30 * time.Millisecond)
	if n := db.Stats().InUse; n != 0 {
		t.Fatalf("before cancel: InUse=%d", n)
	}
}
GO
printf '{"Replace":{"%s/kit/data/probe_test.go":"%s/cleanup_test.go"}}' "$PWD" "$d" > "$d/overlay.json"
go test -overlay="$d/overlay.json" -race -count=3 ./kit/data -run '^TestProbePanicCleanup$'
```

## 怎样把候选升级到已验证

1. **先固定对象。** 记录完整模块路径、版本、方言、驱动、配置、Go 与 gGo 版本。缺一项就保留为候选。只在业务方或隔离验证工程引入其已有依赖，不修改主仓运行时。
2. **复用一套断言。** [拟] 在外部工程运行 `go test -json -race -count=3 ./... -run '^TestStoreContract$'`。覆盖提交、返回错误、panic、取消、重复提交和并发条件写六类，三轮共 18 例。检查真实行数、最终状态和连接归还。零用例、仅检查返回码或缺事务外读回都不计通过。
3. **记录适用范围。** 报告只覆盖具体版本组合。保留失败样本和回退方式，升级后重跑。数据库验证属于 Phase 6 E，不重复计入 F 的第三方中间件数量。需要新增框架依赖、改动 core 或改变公开语义时重新提请裁决。
