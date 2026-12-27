# Stage 2：分布式数据一致性、特性开关与车队级 Harness（`v1.3–v1.5`）

- 状态：Draft v2.0（依赖 Stage 0 `v1.0.0` SPI 冻结与 Stage 1 `v1.1–v1.2` `kit/client` / `contrib/transport/connect` 就绪）
- 需求范围：`REQ-V2-S2-001`–`REQ-V2-S2-015`
- 上游依据：[docs/roadmap-v1-to-v2.md](../../roadmap-v1-to-v2.md)、[SDD v2 权威符号注册表](README.md)、[docs/sdd/constitution.md](../constitution.md)
- 代码基线：`v0.6.0-rc`（19 模块 `go.work`，Go `1.26.0` minimum / `1.27.5` toolchain，容器运行时 `podman`）

> **跨阶段契约约束**：本文档逐字复用 [docs/sdd/v2/README.md](README.md) 第 2 节注册表中的包路径、类型名、函数名与命令名。若实现期需调整签名，须先更新该注册表并核查 Stage 3 下游引用。

---

## 1. 目标版本、需求清单（`REQ-V2-S2-001`–`015`）与宪法/LOC 预算影响

### 1.1 目标版本与定位

Stage 2 面向 **50+ 微服务规模与多副本生产环境**，解决两类核心问题：
1. **分布式数据与状态一致性**：将目前锁死在 `contrib/broker/nats` 与 `examples/` 中的 Outbox/Inbox 抽离为 Broker 无关的 `kit/outbox`，补齐多副本 `FOR UPDATE SKIP LOCKED`、指数退避、毒丸 DLQ、HTTP/RPC `Idempotency-Key`、带单调 Fencing Token 与续租看门狗的 Redis `spi.Locker`/`spi.Lease`、OpenFeature 特性开关以及 River / Temporal / Restate 薄集成配方。
2. **车队级 AI Harness 盲区清零**：修复 `cmd/ggo/internal/contract/delta.go` 的 `$ref` 与组合模式漏报、`cmd/ggo/commands.go` 的 4KB 硬拒绝、`analyzer/` 与 `cmd/ggo` 缺失的 `go.work` 多模块工作区支持，新增 `GGO010`–`GGO014` 分布式静态门禁规则与多传输 `testkit` 断言助手。

### 1.2 需求清单（`REQ-V2-S2-001`–`015`）

| 编号 | 类别 | 需求摘要 | 验收指标 / 关键约束 |
|---|---|---|---|
| `REQ-V2-S2-001` | 分布式数据 | 新增 Broker 无关 `kit/outbox.Store` 与 Postgres/SQLite DDL | 支持 `FOR UPDATE SKIP LOCKED` 租约抢占、CloudEvents/TraceParent 字段、`dead_letter` 状态；`kit/outbox` 零跨 `kit` 依赖 |
| `REQ-V2-S2-002` | 分布式数据 | 新增 `kit/outbox.Relay`，通过 `host.NewWorkerTransport` 托管 | 单条失败不阻塞同批次其他消息；指数退避 + Full Jitter；超限转 DLQ；`MarkPublished` 使用 `context.WithoutCancel` + 有界超时 |
| `REQ-V2-S2-003` | 分布式数据 | 新增 `kit/outbox.InboxStore`（SQL 实现 + 迁出 `MemoryInbox`） | 幂等消费去重原子化；`contrib/broker/nats` 旧 `Inbox`/`OutboxStore`/`RelayOutbox` 标记兼容废弃并委派 |
| `REQ-V2-S2-004` | 幂等性 | `spi.IdempotencyStore` + `kit/resilience.IdempotencyMiddleware` | 在途租约锁、SHA-256 规范化载荷哈希冲突返回 `409 IDEMPOTENCY_CONFLICT`、结果回放、有界 TTL、流式/SSE 安全豁免 |
| `REQ-V2-S2-005` | 分布式锁 | 升级 `contrib/resilience/redis` 实现 `spi.Locker` 与 `spi.Lease` | Redis `INCR` 单调 fencing token (`uint64`)、Lua 原子 `Compare-and-Renew` / `Compare-and-Delete`、受控续租看门狗、Fail-Closed 默认 |
| `REQ-V2-S2-006` | 特性开关 | `spi.FlagEvaluator` + 新增 `contrib/flags/openfeature` 模块 | 按域隔离 Client、透传租户/Principal `EvaluationContext`、有界超时、故障回退默认值、零全局可变状态 |
| `REQ-V2-S2-007` | 任务与工作流 | 官方 Tier-1 集成配方：River + Temporal / Restate | River 通过 `pgxdata.Manager.TxFromContext` 实现事务内原子入队；Temporal/Restate 透传 `Principal`/`TraceID`/`Tenant`/`contract.Error` |
| `REQ-V2-S2-008` | 契约演进 | 修复 `cmd/ggo/internal/contract/delta.go` 递归 `$ref` 与约束检测 | 带 `(oldPtr, newPtr)` 环守卫的递归 `$ref`、`oneOf`/`anyOf`/`allOf`、`type`/可空性翻转、`enum` 与数值/长度约束收紧、内容类型移除 |
| `REQ-V2-S2-009` | 多协议契约 | `ggo delta` 扩展 Protobuf/Connect 与 AsyncAPI 3.0 破坏性检查 | `buf breaking` 适配器（缺失外部二进制返回退出码 `3`、`--` 参数隔离）；AsyncAPI 3.0 复用递归 Schema 差分引擎 |
| `REQ-V2-S2-010` | 文档与索引 | 重构 `cmd/ggo` `ggo docs` 移除 4KB 硬拒绝 | 分层输出：`<4KB` `llms.txt` 索引 + `llms/<module>.txt` + `llms-full.txt` + 规范排序 `openapi.json`，确定性输出 |
| `REQ-V2-S2-011` | 工作区工具链 | `ggo check --workspace` 与 `ggo map --workspace` | 解析 `go.work` 全部模块；产出跨服务 HTTP/gRPC/Connect/MQ 调用与事件拓扑及静态变更影响图 |
| `REQ-V2-S2-012` | 静态门禁 | `analyzer/` 规则注册升级 + **`GGO010`** | `ruleFixes` 改为 `map[string]string`；`GGO010` 检查 gRPC / Connect / MQ Handler 显式鉴权策略声明 |
| `REQ-V2-S2-013` | 静态门禁 | **`GGO011`** 与 **`GGO012`** | `GGO011` 拦截 `WithinTx` 内出站网络/RPC；`GGO012` 拦截无 Outbox 的 DB 写 + `spi.Publisher.Publish` 双写（豁免事务内 River 入队） |
| `REQ-V2-S2-014` | 静态门禁 | **`GGO013`** 与 **`GGO014`** | `GGO013` 拦截无追踪 `go func()` 与闭包捕获池化 `*httpx.Context`；`GGO014` 拦截 OTel Meter 高基数动态属性 |
| `REQ-V2-S2-015` | 测试底座 | 多传输 `testkit` 扩展 | gRPC/Connect 内存测试客户端、`MemoryBroker` + Outbox/Inbox 断言、OTel 内存 `SpanRecorder` 断言、确定性故障/时钟回放助手 |

### 1.3 现状代码审计实证（Stage 2 直接修复的既有缺陷）

| 文件与行号 | 已核实的既有缺陷 / 盲区 | 对应修复需求 |
|---|---|---|
| `cmd/ggo/internal/contract/delta.go:163-199` | `diffSchema` 仅反序列化 `Properties`/`Items`/`Required`，**完全忽略 `$ref`**；而 `contrib/openapi/openapi.go:382-385, 591-623` 对所有具名结构体请求体、响应体及 `ErrorResponse` 均输出 `{"$ref": "#/components/schemas/<Name>"}`，对指针字段输出 `anyOf: [$ref, null]`，导致绝大多数 DTO 破坏性变更静默漏报；且无环检测、无 `oneOf`/`anyOf`/`allOf`、无 `type`/`enum`/约束收紧检查 | `REQ-V2-S2-008` |
| `cmd/ggo/commands.go:177-179` | `cmdDocs` 硬编码 `if b.Len() >= 4096 { return refuseExport("ggo docs", ...) }`，约 60–100 条路由的真实服务直接拒绝生成 `openapi.json` 与 `llms.txt` | `REQ-V2-S2-010` |
| `examples/internal/modules/order/adapter/sqlrepo/repo.go:188-195` & `examples/internal/modules/order/outbox_relay.go:108-128` | `ListPendingOutbox` 无行锁、无租约列（多副本必然重复投递）；`OutboxRelay.Flush` 遇首条 `Publish` 错误即 `return sent, err`（毒丸头阻塞）；未填充 `TraceParent` / CloudEvents 字段；`Flush` 复用业务 `ctx` 调 `MarkOutboxPublished`，停机取消窗口内易导致已投递消息未标记 | `REQ-V2-S2-001`–`003` |
| `contrib/broker/nats/nats.go:57-196` | `Inbox`、`MemoryInbox`、`OutboxRecord`、`OutboxStore`、`RelayOutbox` 锁死在 NATS 包内，且 `RelayOutbox` 同样存在首错中止批处理的毒丸阻塞缺陷 | `REQ-V2-S2-001`–`003` |
| `contrib/resilience/redis/redis.go:281-298` | `Lock` 仅使用 16 字节随机 hex 属主令牌，缺单调 fencing token（GC 停顿后脑裂写）、缺 `Compare-and-Renew` Lua 原子续租与后台看门狗，未实现 `spi.Locker`/`spi.Lease` | `REQ-V2-S2-005` |
| `analyzer/rules.go:27-44` & `analyzer/config.go:28-32` & `analyzer/run.go:88-92` | `ruleFixes` 硬编码为 `[9]string`、`ruleFixFor` 仅匹配 `GGO001`–`GGO009`；`DefaultConfig` 未注册新规则；`analyzePackages` 与 `contract.Map` 仅加载单目录 `./...`，无法覆盖 `go.work` 全部模块 | `REQ-V2-S2-011`–`014` |
| `analyzer/rules.go` (`GGO004` / `GGO007`) | `GGO004` 仅识别 `core/httpx` 路由注册，漏检 gRPC/Connect/MQ；`GGO007` 仅识别 Prometheus，漏检 `go.opentelemetry.io/otel/metric` | `REQ-V2-S2-012`, `014` |

### 1.4 宪法铁律与 Amendment A-1 LOC 预算影响

| 宪法条款 | 合规设计说明 |
|---|---|
| **P1（`core/` 零外部依赖）** | `spi.IdempotencyStore`、`spi.Locker`/`spi.Lease`、`spi.FlagEvaluator`、`spi.Message`（CloudEvents）已在 Stage 0 冻结或仅用 Go 标准库扩展，零第三方导入 |
| **P2（禁 `init()` / 禁可变全局 / 禁跨 `kit` 依赖）** | `kit/outbox` 不导入 `kit/data/sqltx`，改用注入式 `TxExtractor func(context.Context) DBTX`；`kit/resilience.IdempotencyMiddleware` 仅依赖 `core/spi`、`core/contract` 与标准库 `net/http`；`contrib/flags/openfeature` 通过构造器持有独立 Client，禁止调用 `openfeature.SetProvider` 全局单例子（除非调用方显式装配，组件内部零全局状态） |
| **P3（`GGO008` 函数选项）** | 全部导出返回 `error` 的 `New*` 构造器均为 `NewX(opts ...Option) (*T, error)` 或 `NewX(ctx context.Context, opts ...Option) (*T, error)`，显式防御 `nil` option |
| **P7（有界并发与可取消）** | `kit/outbox.Relay`、Redis `Lease` 续租看门狗、工作区并行加载器全部绑定 `ctx.Done()`、`sync.WaitGroup` 与 `recover()` 边界；`MemoryInbox` 与缓存均设最大条目与 TTL 上限 |
| **P8（Fail-Closed）** | `IdempotencyMiddleware` 在 `IdempotencyStore` 不可用时默认拒绝写请求（返回 503，需显式 `WithFailOpen(true)` 放行）；`contrib/resilience/redis` 锁获取/续租默认 fail-closed；`ggo delta` `buf` 适配器使用 `exec.CommandContext` + 参数正则校验 + `--` 隔离 + `os.Root` 限域 |
| **P9（删除优先）** | 移除 `examples/internal/modules/order/outbox_relay.go` 重复轮子（转交 `kit/outbox.Relay`），`contrib/broker/nats` 移除重复的 `RelayOutbox` 实现体改为薄委托 |

**LOC 预算影响（对照 Amendment A-1 提议上限）：**

| 模块 | 当前上限 (`v0.6-rc`) | A-1 提议上限 | `v0.6-rc` 实测 | Stage 2 预估净增 | Stage 2 后累计 | 状态 |
|---|---:|---:|---:|---:|---:|---|
| `core/` | 2,800 | 3,400 | 2,774 | 0（消费 Stage 0 SPI） | ~3,200 | 合规（≤3,400） |
| `kit/` | 2,300 | 3,300 | 2,298 | +480（`outbox` ~300 + `idempotency` ~180） | ~3,180 | 合规（≤3,300） |
| `analyzer/` | 1,100 | 1,600 | 1,097 | +430（`GGO010`–`014` ~340 + `go.work` 加载 ~90） | ~1,527 | 合规（≤1,600） |
| `cmd/ggo/` | 1,500 | 2,400 | 1,450 | +420（`delta` `$ref`/AsyncAPI/`buf` ~240 + 分层 `docs` ~90 + `--workspace` ~90） | ~2,260 | 合规（≤2,400） |
| `testkit/` | 350 | 950 | 350 | +260（gRPC/Connect、`MemoryBroker`、Outbox/Inbox、`SpanRecorder`、Replay） | ~890 | 合规（≤950） |
| `contrib/*` | 独立 `go.mod` | 独立预算 | 5,410 | +260（`redis` Lease ~120 + `flags/openfeature` ~140） | ~5,670 | 独立管理 |

> 补充修订案 A-2 已获批准，现行上限以宪法 §3 为准。上表及预估值保留为历史设计依据。

> **预算警示**：Stage 2 实施前必须确保 Amendment A-1 已获书面裁决并回写 [constitution.md](../constitution.md)；若 `kit/` 或 `cmd/ggo/` 在 Stage 1 后余量紧张，优先将 SQL 方言 DDL 生成器与 `buf` JSON 解析提取为精简纯函数，避免膨胀。

---

## 2. 架构与关键流程 Mermaid 图

### 2.1 Transactional Outbox + `FOR UPDATE SKIP LOCKED` + `InboxStore` 时序图

```mermaid
sequenceDiagram
    autonumber
    participant Client as "Client (HTTP/RPC)"
    participant App as "Order App Service"
    participant DB as "SQL DB (Postgres / SQLite)"
    participant R1 as "Relay Replica 1 (host.RoleWorker)"
    participant R2 as "Relay Replica 2 (host.RoleWorker)"
    participant MQ as "Broker (spi.Publisher / Delivery)"
    participant Cons as "Downstream Consumer"
    participant Inbox as "kit/outbox.InboxStore"

    Client->>App: "CreateOrder(ctx, req)"
    App->>DB: "WithinTx: INSERT orders + INSERT ggo_outbox (status='pending', traceparent, idempotency_key)"
    DB-->>App: "COMMIT (atomically persisted)"
    App-->>Client: "201 Created"

    par "Multi-Replica Concurrent Claim"
        R1->>DB: "BEGIN; SELECT ... WHERE status='pending' AND next_attempt_at<=now ORDER BY created_at LIMIT 32 FOR UPDATE SKIP LOCKED; UPDATE status='leased', locked_until=now+30s"
        DB-->>R1: "Batch A (rows 1..32)"
    and "No Duplicate Row Lock"
        R2->>DB: "Same SQL with FOR UPDATE SKIP LOCKED"
        DB-->>R2: "Batch B (rows 33..64)"
    end

    loop "Per-record isolation (no head-of-line block)"
        R1->>MQ: "Publish(ctx, spi.Message with CloudEvents + TraceParent)"
        alt "Publish succeeds"
            R1->>DB: "MarkPublished(context.WithoutCancel(ctx), timeout=5s)"
        else "Publish fails (attempts < max)"
            R1->>DB: "Reschedule(id, next_attempt_at = now + expBackoffWithJitter)"
        else "Poison pill (attempts >= max)"
            R1->>DB: "MarkDeadLetter(id, last_err) + OnDeadLetter callback"
        end
    end

    MQ-->>Cons: "Delivery(msg)"
    Cons->>Inbox: "MarkSeen(ctx, consumerName, msg.IdempotencyKey)"
    alt "Already processed (duplicate)"
        Inbox-->>Cons: "duplicate = true"
        Cons-->>MQ: "Ack(ctx) (no side effect)"
    else "First delivery"
        Inbox-->>Cons: "duplicate = false"
        Cons->>Cons: "Execute business handler within Tx"
        Cons-->>MQ: "Ack(ctx) (on error: Release if retryable + Nack(requeue=true))"
    end
```

### 2.2 `Idempotency-Key` 状态机

```mermaid
stateDiagram-v2
    [*] --> ValidateKey: "Request with Idempotency-Key"
    ValidateKey --> Bypass: "Missing key OR safe verb (GET/HEAD/OPTIONS) OR SSE/streaming"
    Bypass --> [*]

    ValidateKey --> Claim: "CheckKey(tenant, key, sha256(method+path+body))"
    Claim --> InFlight: "Key absent -> INSERT status='in_flight', lease_until=now+leaseTTL"
    Claim --> HashCheck: "Key exists"

    HashCheck --> Conflict409: "req_hash != stored_hash"
    Conflict409 --> [*]: "409 IDEMPOTENCY_CONFLICT (never execute handler)"

    HashCheck --> WaitOrConflict409: "status='in_flight' AND lease_until > now"
    WaitOrConflict409 --> [*]: "409 IDEMPOTENCY_IN_PROGRESS + Retry-After"

    HashCheck --> Replay: "status='completed' AND expires_at > now"
    Replay --> [*]: "Cached status + headers + body + Idempotency-Replayed: true"

    HashCheck --> InFlight: "status='in_flight' AND lease_until <= now (abandoned lease reclaimed)"

    InFlight --> Completed: "Handler returns non-5xx (or configured cacheable status)"
    InFlight --> Released: "Handler returns 5xx / panic / ctx.Canceled (DELETE key for safe retry)"
    Completed --> [*]: "Return response (stored until TTL)"
    Released --> [*]: "Propagate error"
```

### 2.3 `go.work` 多服务拓扑与 `ggo delta` 多协议检测流水线

```mermaid
flowchart LR
    GW["go.work<br/>(discover all use modules)"] --> LD["analyzer / contract loader<br/>(single-pass multi-module load)"]
    LD --> CK["ggo check --workspace<br/>(GGO001..GGO014)"]
    LD --> MP["ggo map --workspace<br/>(HTTP + gRPC + Connect + MQ topology)"]
    MP --> IMP["Static Impact Graph<br/>(changed package -> impacted services/topics)"]

    subgraph "ggo delta Pipeline"
        direction TB
        OA["OpenAPI 3.1.0 Snapshot<br/>(old.json vs new.json)"] --> REF["Recursive $ref Resolver<br/>(visited-pair cycle guard + maxDepth=32)"]
        REF --> SD["Schema Diff Engine<br/>(oneOf/anyOf/allOf, type, nullability, enum, constraints)"]
        AA["AsyncAPI 3.0 Channels/Messages"] --> SD
        PB["Protobuf / Connect (.proto)"] --> BUF["buf breaking Adapter<br/>(os.Root + '--' + exit 3 if missing)"]
        SD --> OUT["Unified DeltaFinding[] JSON/Text<br/>(exit 0 pass / 1 drift / 2 input err / 3 missing tool)"]
        BUF --> OUT
    end
```

---

## 3. 详细设计与精确 Go 契约

### 3.1 Broker 无关 `kit/outbox`（`REQ-V2-S2-001`–`003`）

> **依赖约束（P2）**：`kit/outbox` 仅导入 `core/spi`、`core/host`、`core/contract` 与 Go 标准库，**严禁导入 `kit/data/sqltx`**。事务透传通过 `WithTxExtractor(func(context.Context) DBTX)` 在装配层注入（如绑定 `sqltx.Executor` 或 `pgx` 适配器）。

#### 3.1.1 核心接口与数据结构

```go
package outbox

import (
	"context"
	"database/sql"
	"time"

	"github.com/RunningShrimp/ggo/core/spi"
)

// DBTX matches *sql.DB, *sql.Tx, and kit/data/sqltx.DBTX without importing kit/data.
type DBTX interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// TxExtractor returns the transaction-bound DBTX from ctx, or nil to use the pool.
type TxExtractor func(ctx context.Context) DBTX

// Status enumerates lifecycle states of an outbox row.
type Status string

const (
	StatusPending    Status = "pending"
	StatusLeased     Status = "leased"
	StatusPublished  Status = "published"
	StatusDeadLetter Status = "dead_letter"
)

// Record represents a durable transactional outbox message carrying CloudEvents metadata.
type Record struct {
	ID             string
	AggregateID    string
	Tenant         string
	Topic          string
	Key            string
	EventType      string
	Source         string
	Subject        string
	ContentType    string
	IdempotencyKey string
	TraceParent    string
	Headers        map[string]string
	Payload        []byte
	Status         Status
	Attempts       int
	MaxAttempts    int
	LockedBy       string
	LockedUntil    time.Time
	NextAttemptAt  time.Time
	LastError      string
	CreatedAt      time.Time
	PublishedAt    time.Time
}

// ClaimRequest describes a multi-replica atomic lease claim.
type ClaimRequest struct {
	OwnerID   string
	Limit     int
	LeaseTTL  time.Duration
	Now       time.Time
}

// Store abstracts transactional outbox persistence across Postgres, SQLite, or native pgx.
type Store interface {
	// Enqueue inserts rec inside the caller's active DB transaction (extracted from ctx).
	Enqueue(ctx context.Context, rec Record) error
	// Claim atomically claims up to Limit due rows (pending or expired lease) for OwnerID.
	Claim(ctx context.Context, req ClaimRequest) ([]Record, error)
	// MarkPublished transitions a leased row to published (idempotent; checks owner when non-empty).
	MarkPublished(ctx context.Context, id, ownerID string, publishedAt time.Time) error
	// Reschedule releases the lease and schedules retry at nextAttemptAt.
	Reschedule(ctx context.Context, id, ownerID string, attempts int, nextAttemptAt time.Time, lastErr string) error
	// MarkDeadLetter quarantines a poison-pill row after exhausting MaxAttempts.
	MarkDeadLetter(ctx context.Context, id, ownerID string, attempts int, lastErr string, at time.Time) error
}

// InboxStore provides atomic, multi-replica consumer deduplication.
type InboxStore interface {
	// MarkSeen atomically records (consumer, key). Returns duplicate=true if an unexpired row exists.
	MarkSeen(ctx context.Context, consumer, key string, ttl time.Duration) (duplicate bool, err error)
	// Delete removes (consumer, key) to allow retry when a handler fails before committing.
	Delete(ctx context.Context, consumer, key string) error
}
```

#### 3.1.2 构造器与 `GGO008` 函数选项（含 `host.NewWorkerTransport` 托管）

```go
// Dialect selects parameterized SQL statements.
type Dialect string

const (
	DialectPostgres Dialect = "postgres" // $1..$n + FOR UPDATE SKIP LOCKED
	DialectSQLite   Dialect = "sqlite"   // ? + single-writer BEGIN IMMEDIATE UPDATE ... RETURNING
)

type SQLStoreOption func(*SQLStore) error

func WithDB(db *sql.DB) SQLStoreOption
func WithDialect(d Dialect) SQLStoreOption
func WithTableName(name string) SQLStoreOption      // 严格正则 ^[a-z_][a-z0-9_]*$ 校验（P8 防 SQL 注入）
func WithInboxTableName(name string) SQLStoreOption // 同上
func WithTxExtractor(fn TxExtractor) SQLStoreOption
func WithDefaultMaxAttempts(n int) SQLStoreOption   // default: 8

func SQLiteSchema() string // 嵌入 sqlite.sql，示例在运行时无需访问源码目录
func NewSQLStore(opts ...SQLStoreOption) (*SQLStore, error)

// RelayOption configures Relay (GGO008).
type RelayOption func(*Relay) error

func WithStore(s Store) RelayOption
func WithPublisher(pub spi.Publisher) RelayOption
func WithOwnerID(id string) RelayOption             // default: hostname + random 8-byte hex
func WithPollInterval(d time.Duration) RelayOption  // default: 500ms
func WithBatchSize(n int) RelayOption               // default: 32, max 1000
func WithLeaseTTL(d time.Duration) RelayOption      // default: 30s (must be >= 2*PublishTimeout)
func WithPublishTimeout(d time.Duration) RelayOption // default: 5s
func WithAckTimeout(d time.Duration) RelayOption    // default: 5s (used with context.WithoutCancel)
func WithBaseBackoff(d time.Duration) RelayOption   // default: 500ms
func WithMaxBackoff(d time.Duration) RelayOption    // default: 5m
func WithMaxAttempts(n int) RelayOption             // default: 8
func WithConcurrency(n int) RelayOption             // default: 1 (bounded worker pool <= BatchSize)
func WithOnDeadLetter(fn func(ctx context.Context, rec Record, cause error)) RelayOption
func WithClock(now func() time.Time) RelayOption
func WithRand(r func(max int64) int64) RelayOption  // deterministic jitter hook for tests
func WithLogger(l *slog.Logger) RelayOption

type Relay struct { /* ... */ }

func NewRelay(opts ...RelayOption) (*Relay, error)

// Flush executes one Claim -> Publish -> Ack/Reschedule/DLQ cycle.
func (r *Relay) Flush(ctx context.Context) (published, retried, deadLettered int, err error)

// Run loops Flush until ctx is canceled; safe for wrapping with host.NewWorkerTransport.
func (r *Relay) Run(ctx context.Context) error

// AsTransport wraps Relay with host.NewWorkerTransport (RoleWorker + DrainTimeout).
func (r *Relay) AsTransport(name string, drainTimeout time.Duration) (host.Transport, error)
```

**关键生产不变量（P7 / P8）**：
1. **单条毒丸隔离**：`Flush` 对批次内每条消息独立处理，`Publish` 失败时计算 Full Jitter 退避 `random(0, min(maxBackoff, baseBackoff * 2^(attempts-1)))` 并调用 `Reschedule`；当 `attempts >= rec.MaxAttempts` 时调用 `MarkDeadLetter` 并触发 `OnDeadLetter`（含 `recover()` 保护），**绝不提前中止同批次后续健康消息**。
2. **停机提交窗口保护**：`Publish` 成功后，`MarkPublished` 使用 `context.WithTimeout(context.WithoutCancel(ctx), r.ackTimeout)`，避免优雅停机取消瞬间造成“已投递但未标记”。
3. **CloudEvents + TraceParent 完整映射**：`Relay` 构造 `spi.Message` 时完整回填 `ID`、`Source`、`Type`、`Subject`、`Time`、`ContentType`、`TraceParent`、`IdempotencyKey`、`Headers`、`Payload`（修复 `examples/internal/modules/order/outbox_relay.go:115-120` 丢字段问题）。
4. **有界并发与崩溃回收**：当 `WithConcurrency(n) > 1` 时使用有界 semaphore（`n <= BatchSize`）与 `WaitGroup` + `recover()`，确保同批次不泄漏 goroutine；若副本硬崩溃，租约到期（`locked_until <= now`）后其他副本通过 `Claim` 自动接管。

#### 3.1.3 标准 SQL DDL（PostgreSQL 主路径 + SQLite 开发/单测回退）

**PostgreSQL（生产推荐，多副本零重复抢占）**：

```sql
CREATE TABLE IF NOT EXISTS ggo_outbox (
    id              TEXT        PRIMARY KEY,
    aggregate_id    TEXT        NOT NULL,
    tenant          TEXT        NOT NULL DEFAULT '',
    topic           TEXT        NOT NULL,
    msg_key         TEXT        NOT NULL DEFAULT '',
    event_type      TEXT        NOT NULL DEFAULT '',
    source          TEXT        NOT NULL DEFAULT '',
    subject         TEXT        NOT NULL DEFAULT '',
    content_type    TEXT        NOT NULL DEFAULT 'application/json',
    idempotency_key TEXT        NOT NULL DEFAULT '',
    traceparent     TEXT        NOT NULL DEFAULT '',
    headers_json    JSONB       NOT NULL DEFAULT '{}'::jsonb,
    payload         BYTEA       NOT NULL,
    status          TEXT        NOT NULL DEFAULT 'pending'
                                CHECK (status IN ('pending', 'leased', 'published', 'dead_letter')),
    attempts        INTEGER     NOT NULL DEFAULT 0,
    max_attempts    INTEGER     NOT NULL DEFAULT 8,
    locked_by       TEXT        NOT NULL DEFAULT '',
    locked_until    TIMESTAMPTZ,
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_error      TEXT        NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    published_at    TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_ggo_outbox_due
    ON ggo_outbox (next_attempt_at, created_at)
    WHERE status IN ('pending', 'leased');

CREATE TABLE IF NOT EXISTS ggo_inbox (
    consumer        TEXT        NOT NULL,
    idempotency_key TEXT        NOT NULL,
    expires_at      TIMESTAMPTZ NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (consumer, idempotency_key)
);

CREATE INDEX IF NOT EXISTS idx_ggo_inbox_expires ON ggo_inbox (expires_at);
```

**PostgreSQL `Claim` 原子抢占 SQL（`FOR UPDATE SKIP LOCKED`）**：

```sql
WITH due AS (
    SELECT id
    FROM ggo_outbox
    WHERE (status = 'pending' AND next_attempt_at <= $1)
       OR (status = 'leased'  AND locked_until    <= $1)
    ORDER BY next_attempt_at ASC, created_at ASC
    LIMIT $2
    FOR UPDATE SKIP LOCKED
)
UPDATE ggo_outbox o
SET status       = 'leased',
    locked_by    = $3,
    locked_until = $4
FROM due
WHERE o.id = due.id
RETURNING o.id, o.aggregate_id, o.tenant, o.topic, o.msg_key, o.event_type,
          o.source, o.subject, o.content_type, o.idempotency_key, o.traceparent,
          o.headers_json, o.payload, o.status, o.attempts, o.max_attempts,
          o.locked_by, o.locked_until, o.next_attempt_at, o.last_error,
          o.created_at, o.published_at;
```

> **SQLite 回退说明**：SQLite 不支持 `FOR UPDATE SKIP LOCKED`，`DialectSQLite` 下采用单写者事务 + `UPDATE ... WHERE id IN (SELECT ... LIMIT ?) RETURNING ...`（须在 DSN 启用 WAL 与 `_pragma=busy_timeout(5000)`），仅用于本地开发、单进程与零端口单元测试，并在启动日志打印 `WARN` 提示多副本生产须使用 PostgreSQL。

内存实现 `NewMemoryInbox(opts ...InboxOption) (*MemoryInbox, error)` 支持 `WithMaxEntries(n int) InboxOption`，到达上限只清理过期项，不驱逐仍有效的去重键。

**`InboxStore` 清理策略**：由调用方低频调用 `(*SQLStore).PurgeExpired(ctx context.Context, now time.Time) (int64, error)` 清理（按 `expires_at < now` 分批 `DELETE LIMIT 500`）防止表无限增长；`MarkSeen` 使用 `INSERT ... ON CONFLICT (consumer, idempotency_key) DO UPDATE SET expires_at = EXCLUDED.expires_at WHERE ggo_inbox.expires_at <= $3 RETURNING expires_at` 实现“过期键原子复用、未过期键返回 `duplicate=true`”。

---

### 3.2 HTTP/RPC `Idempotency-Key` 幂等层（`REQ-V2-S2-004`）

#### 3.2.1 `core/spi.IdempotencyStore`（Stage 0 注册符号，Stage 2 落地）

```go
package spi

import (
	"context"
	"errors"
	"time"
)

var (
	// ErrIdempotencyConflict indicates key reuse with a different request payload hash.
	ErrIdempotencyConflict = errors.New("spi: idempotency key payload mismatch")
	// ErrIdempotencyInFlight indicates a concurrent request with the same key holds an active lease.
	ErrIdempotencyInFlight = errors.New("spi: idempotency key already in flight")
)

type IdempotencyRecord struct {
	Key         string
	RequestHash string            // hex-encoded SHA-256 of canonical method + operation + body
	StatusCode  int               // HTTP status or gRPC/Connect code mapping
	Headers     map[string]string // allow-listed replay headers (e.g. Content-Type)
	Body        []byte
	InFlight    bool
	LeaseUntil  time.Time
	ExpiresAt   time.Time
}

type IdempotencyStore interface {
	// Begin atomically claims (scope, key) with requestHash and leaseTTL.
	// - If absent or expired lease: inserts/reclaims in-flight row and returns (nil, true, nil).
	// - If existing hash differs: returns (nil, false, ErrIdempotencyConflict).
	// - If completed: returns (cachedRecord, false, nil).
	// - If active in-flight lease: returns (nil, false, ErrIdempotencyInFlight).
	Begin(ctx context.Context, scope, key, requestHash string, leaseTTL time.Duration) (cached *IdempotencyRecord, acquired bool, err error)
	// Complete persists the response for replay until ttl expires.
	Complete(ctx context.Context, scope, key string, rec IdempotencyRecord, ttl time.Duration) error
	// Release removes an in-flight claim after a retryable failure or panic.
	Release(ctx context.Context, scope, key string) error
}
```

#### 3.2.2 `kit/resilience.IdempotencyMiddleware`

S2-T4 实测新增后 kit 达到 4,123 行。遵循 P9，将 host 和各 kit 反复实现的函数选项校验收敛至 `core/contract.CheckedOption[T any](ok bool, message string, set func(*T)) func(*T) error` 与 `core/contract.ApplyOptions[T any, O ~func(*T) error](dst *T, opts []O, nilMessage string) error`。维持调用顺序和原错误，首个失败时停止。HTTP 批量收集全部配置错误的入口保留原语义。

> **依赖约束**：`kit/resilience` 仅导入 `core/spi`、`core/contract` 与 Go 标准库（含 `net/http`），零依赖 `core/httpx`。

```go
package resilience

type IdempotencyOption func(*idempotencyCfg) error

func WithIdempotencyStore(s spi.IdempotencyStore) IdempotencyOption
func WithIdempotencyResponseFactory(fn func(operation string) any) IdempotencyOption // RPC 类型擦除时为反序列化提供新的具体响应指针
func WithIdempotencyHeader(name string) IdempotencyOption        // default: "Idempotency-Key"
func WithIdempotencyMaxKeyLen(n int) IdempotencyOption           // default: 128
func WithIdempotencyTTL(d time.Duration) IdempotencyOption       // default: 24h
func WithIdempotencyLeaseTTL(d time.Duration) IdempotencyOption  // default: 30s
func WithIdempotencyMaxBodyBytes(n int64) IdempotencyOption      // default: 1 MiB (防 OOM)
func WithIdempotencyFailOpen(open bool) IdempotencyOption        // default: false (Fail-Closed -> 503)
func WithIdempotencyAllowHeaders(keys ...string) IdempotencyOption // default: ["Content-Type"]
func WithIdempotencyScopeFunc(fn func(ctx context.Context, op string) string) IdempotencyOption // default: tenant + ":" + subject

// IdempotencyMiddleware returns a Tower-style spi.Middleware for HTTP/gRPC/Connect/MQ.
func IdempotencyMiddleware(opts ...IdempotencyOption) (spi.Middleware, error)

// IdempotencyHTTPMiddleware returns a pure stdlib net/http middleware adapter.
func IdempotencyHTTPMiddleware(opts ...IdempotencyOption) (func(http.Handler) http.Handler, error)
```

`spi.Invoker` 的结果为 `any`。持久化 JSON 时，gRPC、Connect 等强类型结果由调用方按操作传入响应工厂（返回新指针），无工厂时回放通用 JSON 值。HTTP 适配器在读取请求头后写入保留键 `:method` 与 `:path`，避免由外部请求头决定是否豁免。原始 HTTP 事务在 `IdempotencyHTTPMiddleware` 层处理。

**关键安全与流式豁免规则**：
1. **安全方法与流式豁免**：`GET`/`HEAD`/`OPTIONS`、请求/响应 `Accept: text/event-stream`、`Content-Type: text/event-stream`、`Upgrade: websocket` 或 `Transfer-Encoding: chunked` 流式路由直接透传，不缓存体字节，避免阻塞 SSE 或耗尽内存。
2. **载荷哈希规范化**：`scope = tenant + ":" + principal.Subject`（防止跨租户猜测 Key 探测响应）；`hash = SHA-256(method + "\n" + routeOrOperation + "\n" + canonicalContentType + "\n" + bodyBytes)`。超 `maxBodyBytes` 返回 `413 Payload Too Large`（不截断后算哈希，防止哈希碰撞绕过）。
3. **响应缓存边界**：仅当状态码 `< 500`（且非流式）时调用 `Complete(context.WithoutCancel(ctx), ...)` 缓存并回放；`5xx`、handler panic 或 `ctx.Canceled` 调用 `Release` 释放租约允许客户端安全重试。
4. **回放标识与防竞态**：命中缓存返回原状态码、白名单响应头及响应体，并附加 `Idempotency-Replayed: true`；并发在途请求返回 `409 IDEMPOTENCY_IN_PROGRESS` + `Retry-After: 1`。
5. **Key 格式约束**：校验长度 `1..maxKeyLen` 且仅含可打印 ASCII，拒绝控制字符与空白注入。

---

### 3.3 分布式锁 `spi.Locker` 与 `spi.Lease`（`REQ-V2-S2-005`）

#### 3.3.1 `contrib/resilience/redis` 升级与单调 Fencing Token

复用 `core/spi` 权威定义：
- `Locker`: `Acquire(ctx context.Context, key string, ttl time.Duration) (Lease, bool, error)`
- 第二返回值遵循 Stage 0 已冻结的 `spi.Locker`。抢占成功返回租约、`true` 和 `nil`，竞争失败返回 `nil, false, ErrLockNotAcquired`，后端异常返回 `nil, false, err`。
- `Lease`: `Token() uint64`, `Renew(ctx context.Context) error`, `Release(ctx context.Context) error`

**三段原子 Lua 脚本（单 Redis 键空间，避免跨 Slot 集群报错）**：

> **Redis Cluster 兼容性**：lock 键与 fencing 计数器键必须共享 hash tag，例如 `{ggo:lock:<key>}:val` 与 `{ggo:lock:<key>}:seq`，确保 Lua 脚本落于同一 Slot。

```lua
-- acquireLua: KEYS[1]=lockKey, KEYS[2]=seqKey, ARGV[1]=ttlMs, ARGV[2]=ownerID
-- Returns: {1, fencingToken} if acquired; {0, 0} if held by another owner.
if redis.call('EXISTS', KEYS[1]) == 0 then
  local token = redis.call('INCR', KEYS[2])
  local val = ARGV[2] .. ':' .. tostring(token)
  redis.call('SET', KEYS[1], val, 'PX', ARGV[1])
  return {1, token}
end
return {0, 0}

-- renewLua: Compare-and-Renew (KEYS[1]=lockKey, ARGV[1]=expectedVal, ARGV[2]=ttlMs)
if redis.call('GET', KEYS[1]) == ARGV[1] then
  return redis.call('PEXPIRE', KEYS[1], ARGV[2])
end
return 0

-- releaseLua: Compare-and-Delete (KEYS[1]=lockKey, ARGV[1]=expectedVal)
if redis.call('GET', KEYS[1]) == ARGV[1] then
  return redis.call('DEL', KEYS[1])
end
return 0
```

> **持久性提示**：若 Redis 发生无持久化重启导致 `seqKey` 归零，下游存储应结合业务单调约束或开启 Redis AOF `appendfsync everysec`；`Lease.Token()` 仅供下游幂等存储执行 `WHERE fencing_token <= $token` 拒绝旧持有者陈旧写入。

**`contrib/resilience/redis` 导出 API 与 Watchdog 语义**：

```go
package redislimit

var (
	ErrLockNotAcquired = errors.New("redislimit: lock not acquired")
	ErrLeaseLost       = errors.New("redislimit: lock lease lost")
)

type LockerOption func(*lockerCfg) error

func WithLockPrefix(prefix string) LockerOption      // default: "ggo:lock:"
func WithLockWatchdog(enabled bool) LockerOption     // default: false (opt-in auto renewal)
func WithLockRenewInterval(d time.Duration) LockerOption // default: ttl / 3
func WithLockOnLost(fn func(key string, token uint64, err error)) LockerOption
func WithLockClient(rdb redis.UniversalClient) LockerOption

func NewLocker(opts ...LockerOption) (spi.Locker, error)

// LeaseHandle extends spi.Lease with a cancellation channel signaled if renewal fails.
type LeaseHandle interface {
	spi.Lease
	Lost() <-chan struct{}
}
```

- **看门狗取消安全（P7）**：开启 `WithLockWatchdog(true)` 时，后台 goroutine 严格受 `leaseCtx` 控制，每次按 `ttl / 3` 调 `Renew(leaseCtx)`；若 `Renew` 返回 `ErrLeaseLost` 或连续失败至剩余租期不足安全阈值，关闭 `Lost()` 通道（业务侧应 `select` 监听或传入派生 `ctx`）并触发 `OnLost`。调用 `Release(ctx)` 会先 cancel 看门狗、`wg.Wait()` 回收 goroutine，再用 `context.WithoutCancel(ctx)`（有界超时）执行 `releaseLua`。
- **向后兼容**：保留既有 `(*Limiter).TryLock`、`(*Lock).Unlock` 至下一个主版本，内部可标注 `Deprecated: use NewLocker implementing spi.Locker`。

---

### 3.4 特性开关 `contrib/flags/openfeature`（`REQ-V2-S2-006`）

```go
// core/spi (Stage 0/2 canonical port, stdlib only)
package spi

type EvalContext struct {
	TargetingKey string
	Tenant       string
	Subject      string
	Attributes   map[string]any
}

type FlagEvaluator interface {
	BoolValue(ctx context.Context, flag string, defaultValue bool, eval EvalContext) bool
	StringValue(ctx context.Context, flag string, defaultValue string, eval EvalContext) string
	IntValue(ctx context.Context, flag string, defaultValue int64, eval EvalContext) int64
}
```

**`contrib/flags/openfeature`（独立 `go.mod`，封装 `github.com/open-feature/go-sdk/openfeature`）**：

```go
package openfeatureflags

type Option func(*config) error

func WithDomain(domain string) Option                 // required or default "ggo"
func WithProvider(p openfeature.FeatureProvider) Option // required; domain-scoped, no global SetProvider mutation
func WithEvalTimeout(d time.Duration) Option          // default: 100ms
func WithLogger(l *slog.Logger) Option

type Evaluator struct { /* holds domain-scoped *openfeature.Client */ }

var (
	_ spi.FlagEvaluator  = (*Evaluator)(nil)
	_ host.Component     = (*Evaluator)(nil)
	_ host.Starter       = (*Evaluator)(nil)
	_ host.Stopper       = (*Evaluator)(nil)
)

func New(opts ...Option) (*Evaluator, error)
```

**不变量**：
- 构造 `EvalContext` 时，若调用方未显式填写 `Tenant`/`Subject`/`TargetingKey`，自动从 `core/contract.TenantFromContext(ctx)`、`contract.PrincipalFromContext(ctx)` 补齐（Stage 0 下沉后的传输无关上下文键）。
- 每次评估强制派生 `context.WithTimeout(ctx, evalTimeout)`；评估报错、Provider 不可用或超时，记单次 `WARN`（采样/限频）并安全返回 `defaultValue`（Fail-Safe，禁止 panic）。
- 禁止调用包级 `openfeature.SetProvider`；采用 `openfeature.NewClient(domain)` 配合域绑定 Provider（若上游 SDK 特定版本仅提供 `SetNamedProvider`，须在 `OnStart`/`OnStop` 严格配对并在文档留痕，避免多测试并发污染）。

---

### 3.5 River 与 Temporal / Restate 官方 Tier-1 集成配方（`REQ-V2-S2-007`）

依据 [roadmap-v1-to-v2.md](../../roadmap-v1-to-v2.md) 第 3 节 Tier-1 原则：**严禁为作业队列或工作流引擎做最小公约数抽象封装**，仅提供薄生命周期插槽与上下文透传规范（落于 `docs/recipes/` + `examples/` 可编译回归测试）：

#### 3.5.1 River（PostgreSQL 事务原子入队）
- 利用 `contrib/data/pgx` 暴露的 `(*pgxdata.Manager).TxFromContext(ctx)`：
  ```go
  err := txMgr.WithinTx(ctx, func(txCtx context.Context) error {
      tx, ok, err := pgxMgr.TxFromContext(txCtx)
      if err != nil || !ok {
          return errors.New("active pgx tx required")
      }
      if err := repo.InsertOrder(txCtx, tx, order); err != nil {
          return err
      }
      _, err = riverClient.InsertTx(txCtx, tx, SendReceiptArgs{
          OrderID:     order.ID,
          Tenant:      contract.TenantFromContext(txCtx),
          TraceParent: traceParentFromCtx(txCtx),
      }, nil)
      return err
  })
  ```
- 生命周期托管：`host.NewWorkerTransport(host.WithWorkerName("river"), host.WithWorkerRun(run), host.WithDrainTimeout(15*time.Second))` 接入 `core/host`。
- 静态分析配合：`GGO012` 显式白名单识别 `InsertTx`（同事务原子入队），不将其误报为非 Outbox 双写（见 §3.7.3）。

#### 3.5.2 Temporal / Restate（上下文与 `contract.Error` 透传）
- **最小信封结构** `WorkflowEnvelope`（放入业务 `contract/` 包，禁止引入 SDK 类型至 `domain/`）：
  - `Tenant string`
  - `Subject string`
  - `Roles []string`
  - `TraceParent string`
  - `IdempotencyKey string`
- **Temporal `ContextPropagator`**：注入/提取 `ggo-principal`（签名/受控内部字段）、`ggo-tenant`、`traceparent`；Activity 错误映射适配器将 `*contract.Error` 转为 `temporal.NewNonRetryableApplicationError`（当 `Kind` ∈ `{InvalidArgument, Unauthenticated, Forbidden, NotFound, Conflict}`）或可重试应用错误（`Unavailable`, `RateLimited`）。
- **Restate Ingress / Handler**：通过 `httpx.Server.Mount("/restate/", restateHandler, httpx.RequireAuth())` 挂载（消费 Stage 0 `Mount`），在 Restate Durable Execution 内透传 `Idempotency-Key` 与 W3C `traceparent`。
- **安全约束**：禁止把原始 Bearer Token 写入持久化工作流历史；仅持久化最小化的 `Subject`/`Tenant`/`Roles` 快照或在敏感 Activity 执行前重验授权。

---

### 3.6 车队级 Harness 升级（`REQ-V2-S2-008`–`011`）

#### 3.6.1 `cmd/ggo/internal/contract/delta.go` 递归 `$ref` 与约束检测修复（`REQ-V2-S2-008`）

新增 `DeltaFinding.Kind` 常量：
- `DeltaSchemaTypeChanged = "schema_type_changed"`
- `DeltaSchemaConstraintTightened = "schema_constraint_tightened"`
- `DeltaSchemaEnumChanged = "schema_enum_changed"`
- `DeltaSchemaNullabilityChanged = "schema_nullability_changed"`
- `DeltaSchemaCompositionChanged = "schema_composition_changed"`
- `DeltaContentTypeRemoved = "content_type_removed"`

**解析器设计与环守卫**：

```go
type schemaResolver struct {
	doc      map[string]any // raw parsed JSON document root (components.schemas, $defs)
	maxDepth int            // default: 32
}

type visitPair struct{ oldRef, newRef string }

func (r *schemaResolver) resolve(raw json.RawMessage) (map[string]any, string, error)
func diffSchemaDeep(prefix string, oldRes, newRes *schemaResolver, oRaw, nRaw json.RawMessage, reqOnly bool, depth int, seen map[visitPair]bool) ([]DeltaFinding, error)
```

核心规则：
1. **本地 JSON Pointer 解析**：解析 `#/components/schemas/<Name>` 与 `#/$defs/<Name>`（RFC 6901 `~1`/`~0` 反转义）；外部文件/HTTP `$ref` 直接返回 `DeltaInputProblem`（**P8 禁 SSRF 与越界文件读取**）。
2. **双指针环守卫**：仅当 `(oldRef, newRef)` **同时非空**且已存在 `seen` 中时剪枝返回 `nil`（防止 `contrib/openapi/openapi.go:616-620` 自引用占位符递归爆栈）；若 `depth > maxDepth` 返回 `DeltaInputProblem`。
3. **`oneOf`/`anyOf`/`allOf`**：
   - `allOf`：扁平合并其子 schema 的 `properties`、`required` 与约束再做差分；
   - `anyOf`/`oneOf`：识别 `makeNullable` 产生的 `[T, null]` 模式（见 `contrib/openapi/openapi.go:591`），以及分支增删（响应端新增未知分支或移除旧分支均报 `DeltaSchemaCompositionChanged`；请求端移除旧分支报破坏性变更）。
4. **类型与可空性**：`type` 集合变化（如 `integer`→`string`、`string`→`["string","null"]`）；响应端新增 `null` 或请求端移除 `null` 均报告 `DeltaSchemaNullabilityChanged`。
5. **枚举与约束收紧**：
   - 响应端 `enum` 新增值 → 破坏性（客户端可能穷举 switch）；请求端 `enum` 删除值 → 破坏性；
   - 请求端收紧：`minLength` 增大、`maxLength` 减小、`minimum` 增大、`maximum` 减小、`pattern` 变更、`additionalProperties: true→false`、`minItems` 增大、`maxItems` 减小；
   - 响应端放宽：`minLength` 减小、`maxLength` 增大、`minimum` 减小、`maximum` 增大、`additionalProperties: false→true`、`required` 字段被移除。
6. **响应/请求媒体类型与参数**：`requestBody.content` 移除媒体类型返回 `DeltaContentTypeRemoved`。响应端沿用既有 `response_field_removed` 分类，避免重复报告。`Operation.Parameters[]` 匿名结构新增 `Schema json.RawMessage`，在原有 `Required` 比对基础上执行递归差分。

#### 3.6.2 Protobuf/Connect 与 AsyncAPI 3.0 破坏性检查（`REQ-V2-S2-009`）

```go
// CLI: ggo delta --kind openapi|proto|asyncapi --old OLD --new NEW [--format text|json]
```

内部入口为 `contract.DiffAsyncAPI(oldPath, newPath, root string) ([]DeltaFinding, error)` 和 `contract.DiffProto(oldPath, newPath, root string) ([]DeltaFinding, error)`。

- **`--kind proto`（`buf breaking` 薄适配）**：
  - `exec.LookPath("buf")` 失败时返回退出码 **`3`**（与 `cmdSDK` `oapi-codegen` 语义一致）；
  - 仅接受受限本地路径/目录（`ResolveConfined`），使用 `exec.CommandContext(ctx, bin, "breaking", "--against", oldRef, "--error-format", "json", "--", newRef)`（`--` 隔离防参数注入）；
  - 将 `buf` JSON 输出归一化为 `[]DeltaFinding`（`Kind` 前缀 `proto_`）。
- **`--kind asyncapi`（AsyncAPI 3.0 事件契约差分）**：
  - 校验 `asyncapi` 版本前缀 `3.`；比对 `channels.<name>.messages.<msg>.payload` 与 `headers`；
  - 复用 `diffSchemaDeep`（发布者端按响应语义校验移除/改型/可空，消费端按请求语义校验新增必填），并检测 channel 删除、消息 schema 删除、`idempotency_key` 缺失等事件破坏性变更。

#### 3.6.3 分层 `ggo docs` 移除 4KB 硬拒绝（`REQ-V2-S2-010`）

读取 `contract.Operation.Tags []string`。迁移 `TestOversizeLLMsRefused` 时保留 407 条路由，断言完整内容超限时仍拒绝将其写入轻量索引，同时验证退出码为 0、索引严格小于 4096 字节、所有路由均在全量文件及模块详情中。小型索引可附加路径示例。

输出目录结构：
```text
<out>/
├── openapi.json              # 规范化排序（json.Marshal 键有序）的完整 OpenAPI 3.1.0 文档
├── llms.txt                  # 严格 < 4096 bytes 的轻量路由索引（按模块/Tag 分组统计 + 链接）
├── llms-full.txt             # 确定性排序的全量端点/鉴权/错误码摘要（无 4KB 上限）
└── llms/
    ├── _index.json           # 机器可读模块清单（模块名、路由数、文件 SHA-256）
    └── <module>.txt          # 单模块明细（端点、参数、错误码、auth 策略）
```

- **模块归属规则**：优先使用 OpenAPI `tags[0]`，缺省取路径首个业务段（如 `/api/v1/orders/{id}` → `orders`），清洗文件名仅允许 `^[a-z0-9_-]+$`（P8 防路径穿越）。
- **确定性 `<4KB` 保证**：`llms.txt` 仅列标题、版本、全局说明与模块级摘要行（``- [orders](llms/orders.txt): 12 endpoints (2 public, 10 auth)``）；若极端情况（>150 个模块）仍逼近 4,096 bytes，按固定预算截断并写入 `... (+N more modules in llms/_index.json)`，保证**永远不会因路由数量增加而硬失败**。

#### 3.6.4 工作区感知 `ggo check --workspace` & `ggo map --workspace`（`REQ-V2-S2-011`）

```go
// analyzer/workspace.go
type WorkspaceModule struct {
	Dir    string // absolute directory
	Path   string // go.mod module path
}

// DiscoverWorkspace parses go.work (use directives) using os.Root and golang.org/x/mod/modfile (already in the analyzer graph)
// and resolves module paths without shelling out to arbitrary commands.
func DiscoverWorkspace(startDir string) (workFile string, modules []WorkspaceModule, err error)
```

- `ggo check --workspace` 设置 `analyzer.Options.Workspace bool`。从 `startDir` 向上查找 `go.work`，逐模块或合并 `packages.Load` 执行 `GGO001`–`GGO014`，在 `Violation` JSON 中补充可选字段 `Module string`（`omitempty` 保持兼容），并在 `--mode=diff` 下仅扫描包含变更文件及其直接依赖方的模块。
- `ggo map --workspace`：调用 `internal/contract.Map(root, filter, snap, snapRoot string, workspace bool) (MapReport, error)`，现有 MCP 调用保持单模块。类型为 `ServiceNode{Module string; HTTP []Route; GRPC, Connect, Subscribes, Publishes, Clients []string}` 和 `TopologyEdge{From, To, Kind, Target, File string; Line int; Incomplete string}`，在 `MapReport` 中增量扩展：
  - `Services []ServiceNode`（模块名、HTTP 路由、gRPC/Connect 服务方法、MQ 订阅 Topic、MQ 发布 Topic、出站 HTTP/gRPC Client 目标）；
  - `Edges []TopologyEdge`（`From`, `To`, `Kind`: `"http"|"grpc"|"connect"|"mq"`, `Target`, `File`, `Line`）；
  - `Impact map[string][]string`（由变更包/契约反向追踪受影响的下游服务与 Topic）。
- **跨服务匹配规则**：基于字面量/常量解析（`strConst`）：
  - MQ：`spi.Publisher.Publish` / `spi.Subscriber.Subscribe` 的 Topic 常量匹配 → 生成 `mq` 边；
  - HTTP/gRPC/Connect：`kit/client.NewOutboundClient` 不接收服务名，匹配 URL 主机、Selector 的 Select/Snapshot 服务名、WithResolverTarget 的 Service、WithMethodPolicy/WithProcedurePolicy、gRPC 生成客户端包导入关系、`proto` 服务全限定名 → 生成 `http`/`grpc`/`connect` 边；无法静态求值的动态目标标记 `Incomplete: "dynamic target"`（诚实降级，不猜测）。

---

### 3.7 静态分析规则 `GGO010`–`GGO014`（`REQ-V2-S2-012`–`014`）

#### 3.7.1 `analyzer/` 规则注册升级

- 将 `analyzer/rules.go:27-44` 的 `[9]string` 数组改为 `map[string]string`（`ruleFixes`），`DefaultConfig().Rules` 注册 `GGO010`–`GGO014`：
  - `GGO010`: `SevError`（与 `GGO004` 同级，安全硬门禁）
  - `GGO011`: `SevWarn`（初版默认 `warn` 观察误报率，v1.5 可经 `ggo.json` 升为 `error`）
  - `GGO012`: `SevWarn`（同上）
  - `GGO013`: `SevError`（直击 P7 并发泄漏与 `*httpx.Context` 池化 Use-After-Free）
  - `GGO014`: `SevWarn`（与 `GGO007` 对齐）
- 豁免语法统一复用既有正则 `^//\s*ggo:allow\s+(GGO[0-9]{3})(?:$|\s|[:—-])`（扩展说明：必填原因建议，匹配同/上一行注释）。

#### 3.7.2 五条规则精确检测口径、`suggested_fix` 与误报缓解

| 规则 | 目标反模式 | 精确 AST / `go/types` 检测口径 | 误报缓解策略 | `suggested_fix` JSON 文案 |
|---|---|---|---|---|
| **`GGO010`** | gRPC / Connect / MQ Handler 缺少显式鉴权策略声明 | ① `grpctransport.New(...)` 调用中存在 `WithRegister(fn)` 时，收集函数体内 `Register*Server(s, impl)` 对应的导出 RPC 方法全名，校验同调用内存在覆盖该服务的 `WithMethodPolicy(...)`（且非 `PolicyUnset` / 空 `RequirePerm`）；② `contrib/transport/connect` 注册的 Handler 校验经过 `WithProcedurePolicy` / `WithAuthPolicy` / 显式 `Public` / `RequireAuth` / `RequirePerm` 包装；③ `spi.Subscriber.Subscribe` 回调未声明 `// ggo:allow GGO010` 时检查回调或外层选项是否包含 `WithMessageAuth` / `Public`（内部可信队列允许行级标注） | 测试文件跳过；`grpc.health.v1.Health` 与反射服务豁免；仅当参数可静态定位 `Register*Server` 实现类型时断言，动态反射注册上报 `warn` 或要求 `// ggo:allow GGO010` | `"Declare explicit auth policy (WithMethodPolicy / Public / RequireAuth / RequirePerm) for every gRPC, Connect, or MQ handler."` |
| **`GGO011`** | `TxManager.WithinTx` 闭包内发生出站网络 / RPC 调用 | 匹配接收者实现 `core/spi.TxManager`（或直接匹配 `WithinTx` 签名）的第 2 参数 `*ast.FuncLit`（并做 1 层同包函数摘要追踪），检查调用体是否含：`(*net/http.Client).Do/Get/Post/Head`、`net/http.Get/Post/Head`、`*kit/client.*` 出站调用、`google.golang.org/grpc.ClientConn.Invoke/NewStream`、Connect 生成 Client 调用 | 跳过 `database/sql` / `pgx` / `sqltx` / 内存 stub / `river.Client.InsertTx`（事务内 DB 操作）；`// ggo:allow GGO011 <reason>` 显式豁免；仅扫描生产文件 | `"Move outbound HTTP/gRPC/Connect calls outside WithinTx; persist intent via kit/outbox inside the transaction instead."` |
| **`GGO012`** | 同函数内 DB 写入 + `spi.Publisher.Publish` 双写（未用 Outbox） | 在同一生产函数/方法内同时检测到：① DB 写调用（`Exec`/`ExecContext`/`QueryRowContext` 且 SQL 字面量含 `INSERT`/`UPDATE`/`DELETE`，或调用实现 `Repo` 的 `Create`/`Save`/`Update`/`Delete` 方法）；② `core/spi.Publisher.Publish` 调用（无论是否在 `WithinTx` 内） | **明确豁免**：① `river.InsertTx` 事务内原子入队；② 函数体内包含 `outbox.Store.Enqueue` 或处于 `kit/outbox` / `Relay` 包内；③ 只读查询（`SELECT`）；④ 测试文件；⑤ `// ggo:allow GGO012 <reason>` | `"Replace DB write + spi.Publisher.Publish dual-write with kit/outbox.Store.Enqueue inside WithinTx and async kit/outbox.Relay."` |
| **`GGO013`** | 野生 `go func()`（无等待归属或无 `recover`）或闭包捕获池化 `*httpx.Context` | 扫描所有 `*ast.GoStmt`：① 若 `GoStmt.Call.Fun` 为 `*ast.FuncLit`，检查闭包外部变量引用是否包含类型 `*github.com/RunningShrimp/ggo/core/httpx.Context`（**致命 Use-After-Free**）；② 检查所在函数或该 goroutine 是否有 `sync.WaitGroup.Go`/`Add`+`Done`、`errgroup.Group.Go`、`host.Transport` 托管或显式 `defer recover()`（允许调用已知安全 wrapper 如 `wg.Go`） | 识别 Go 1.25/1.26 `(*sync.WaitGroup).Go` 与 `(*errgroup.Group).Go` 为结构化并发；跳过 `main` 顶层信号协程及测试文件；`// ggo:allow GGO013 <reason>` 豁免 | `"Use WaitGroup.Go/errgroup.Group.Go with recover() instead of bare go func(), and copy values out of *httpx.Context before spawning."` |
| **`GGO014`** | OTel Meter API 传入高基数动态属性 | 匹配 `go.opentelemetry.io/otel/metric` 测量调用（`Add`/`Record`）及 `metric.WithAttributes(...)` 内的 `go.opentelemetry.io/otel/attribute.String/Int/Int64/Float64` 构造；检测值参数是否为：`*http.Request.URL.Path`、`RequestURI`、`PathValue(...)`、非 `const` 局部变量、或键名命中高基数黑名单（`user_id`/`order_id`/`request_id`/`trace_id`/`span_id`/`ip`/`email`/`token`） | 放行 `const` 字面量、枚举型常量、以及 HTTP 路由模板（`httpx.RoutePattern(ctx)`）；与 `GGO007` 共享 `isHighCardinalityExpr` 辅助函数避免重复逻辑 | `"Use bounded low-cardinality attributes (constants, enums, httpx.RoutePattern) on OTel Meter calls; put IDs on spans/logs instead."` |

---

### 3.8 多传输 `testkit` 扩展（`REQ-V2-S2-015`）

保持 `testkit/` 仅依赖 `core/` 与 Go 标准库（**零端口、零外部 SDK**）：

```go
package testkit

// 1. In-memory RPC / Connect / HTTP-mounted handler client (zero TCP port).
type RPCClient struct { /* invokes http.Handler or spi.Invoker directly */ }
func NewRPCClient(t testing.TB, inv spi.Invoker) *RPCClient
func (c *RPCClient) Call(ctx context.Context, meta *spi.CallMeta, req any) (any, error)
func AssertContractErrorKind(t testing.TB, err error, want contract.ErrorKind)

// 2. MemoryBroker implementing spi.Publisher + spi.Subscriber with Delivery Ack/Nack tracking.
type MemoryBrokerOption func(*MemoryBroker) error
func WithFailTopicOnce(topic string, err error) MemoryBrokerOption
func WithMaxHistory(n int) MemoryBrokerOption // bounded P7

type MemoryBroker struct { /* ... */ }
func NewMemoryBroker(opts ...MemoryBrokerOption) (*MemoryBroker, error)
func (b *MemoryBroker) Publish(ctx context.Context, msg spi.Message) error
func (b *MemoryBroker) Subscribe(ctx context.Context, topic string, fn func(context.Context, spi.Message) error) error
func (b *MemoryBroker) SubscribeDelivery(ctx context.Context, topic string, fn func(context.Context, spi.Delivery) error, opts ...spi.SubscribeOption) error
func (b *MemoryBroker) Published(topic string) []spi.Message
func (b *MemoryBroker) AssertPublishedCount(t testing.TB, topic string, want int)

// 3. Outbox / Inbox contract assertions (uses minimal local interface to avoid importing kit/outbox).
func AssertOutboxPendingCount(t testing.TB, countFn func(context.Context) (int, error), want int)
func AssertOutboxDeadLettered(t testing.TB, ids []string, wantID string)
func AssertInboxIdempotent(t testing.TB, markSeen func(context.Context, string) (bool, error), key string)

// 4. Lightweight SpanRecorder view (zero OTel SDK dependency inside testkit/).
type RecordedSpan struct {
	Name       string
	TraceID    string
	SpanID     string
	ParentID   string
	Attributes map[string]string
	Error      bool
}
func AssertSpanExists(t testing.TB, spans []RecordedSpan, name string) RecordedSpan
func AssertSpanTracePropagation(t testing.TB, parent, child RecordedSpan)

// 5. Deterministic clock & failure replay helper.
type ReplayController struct { /* mutex-guarded fake clock + scripted error sequence */ }
func NewReplayController(start time.Time) *ReplayController
func (rc *ReplayController) Now() time.Time
func (rc *ReplayController) Advance(d time.Duration)
func (rc *ReplayController) ScriptErrors(op string, errs ...error)
func (rc *ReplayController) NextError(op string) error
```

外部 SDK 夹具使用 `grpctest.NewClient(t testing.TB, register func(grpc.ServiceRegistrar)) *grpc.ClientConn` 和 `oteltest.RecordedSpans(rec *tracetest.SpanRecorder) []testkit.RecordedSpan`。内存 Broker 串行交付，测试订阅从当前有界历史开始，Nack(true) 重新交付。

> **依赖隔离说明**：针对真实 `google.golang.org/grpc` 的 `bufconn` 客户端夹具放在 `contrib/transport/grpc/grpctest`（或测试包内），避免把 `google.golang.org/grpc` 拉入零外部依赖的 `testkit/go.mod`；针对 OTel `tracetest.SpanRecorder` 的转换函数放在 `contrib/obs/otel/oteltest`，输出 `[]testkit.RecordedSpan` 供断言函数复用。

---

## 4. 受影响文件清单与向后兼容/迁移策略

### 4.1 受影响文件清单

| 模块 | 新增文件 | 修改文件 | 删除 / 迁移 |
|---|---|---|---|
| `kit/` | `kit/outbox/outbox.go`, `kit/outbox/sql_store.go`, `kit/outbox/relay.go`, `kit/outbox/inbox.go`, `kit/outbox/outbox_test.go`; `kit/resilience/idempotency.go`, `kit/resilience/idempotency_test.go` | — | — |
| `contrib/resilience/redis/` | `locker.go`, `locker_test.go` | `redis.go`（`TryLock` 标注兼容过渡） | — |
| `contrib/broker/nats/` | — | `nats.go`（`Inbox`/`MemoryInbox`/`OutboxStore`/`RelayOutbox` 标记 `Deprecated` 并委派或保留兼容签名至 v2.0） | 迁移核心逻辑至 `kit/outbox` |
| `contrib/flags/openfeature/` | `go.mod`, `go.sum`, `openfeature.go`, `openfeature_test.go` | `go.work`（新增 `./contrib/flags/openfeature`） | — |
| `contrib/transport/grpc/` | `grpctest/bufconn.go`（可选零端口真实 gRPC 测试夹具） | — | — |
| `contrib/obs/otel/` | `oteltest/recorder.go`（对接 `testkit.RecordedSpan`） | — | — |
| `analyzer/` | `workspace.go`, `rules_distributed.go`, `testdata/src/ggo010..ggo014/` | `rules.go`（`ruleFixes` 改 map）、`config.go`（注册 `GGO010`–`014`）、`run.go`（`--workspace` 加载） | — |
| `cmd/ggo/` | `internal/contract/schema_diff.go`, `internal/contract/proto_delta.go`, `internal/contract/asyncapi_delta.go` | `internal/contract/delta.go`, `internal/contract/map.go`, `commands.go`, `main.go` | — |
| `testkit/` | `distributed.go`, `distributed_test.go` | — | — |
| `examples/` | `docs/recipes/river.md`, `docs/recipes/temporal-restate.md` | `examples/internal/modules/order/module.go`, `examples/internal/modules/order/adapter/sqlrepo/repo.go` | 删除重复轮子 `examples/internal/modules/order/outbox_relay.go` |

### 4.2 向后兼容与平滑迁移策略

1. **`examples/internal/modules/order/outbox_relay.go` 迁移**：
   - 将 `order_outbox` 表升级为 `ggo_outbox` 兼容列（或保留表名通过 `outbox.WithTableName("order_outbox")` 接入）；
   - 将 `module.go` 中 `NewOutboxRelay(...)` 替换为 `outbox.NewSQLStore` + `outbox.NewRelay` + `relay.AsTransport("order-outbox-relay", 10*time.Second)`；
   - 删除 `examples/internal/modules/order/outbox_relay.go`，保留并升级 `equivalence_test.go` 验证零行为回归。
2. **`contrib/broker/nats` Inbox/Outbox 迁移**：
   - `nats.go` 中既有导出类型 `Inbox`、`MemoryInbox`、`OutboxRecord`、`OutboxStore`、`RelayOutbox` 在 `v1.3`–`v1.5` 标注 `// Deprecated: use github.com/RunningShrimp/ggo/kit/outbox`，内部 `RelayOutbox` 修复毒丸问题或直接复用兼容逻辑；**不在 `v1.x` 破坏既有签名**（避免破坏外部调用方与 `nats_test.go`），`v2.0` 正式移除。
   - **依赖注意**：`contrib/broker/nats` 是否依赖 `kit/` 须遵循 [constitution.md](../constitution.md) 第 2 节拓扑（`contrib -.可选适配.-> kit`）；若保持 `contrib/broker/nats` 仅依赖 `core/`，则保留 `nats.go` 精简废弃存根，文档引导迁移至 `kit/outbox`。
3. **`cmd/ggo/commands.go` 导出兼容**：
   - `ggo docs` 继续在 `<out>/openapi.json` 与 `<out>/llms.txt` 输出文件，既有调用脚本无需改路径；新增 `<out>/llms/*.txt` 与 `<out>/llms-full.txt`。
   - `ggo delta` 默认 `--kind=openapi`，无须改既有 CI 参数。
4. **`analyzer/` 规则渐进落地**：
   - `GGO010`、`GGO013` 默认 `error`；`GGO011`、`GGO012`、`GGO014` 默认 `warn`，支持业务通过 `ggo.json` `"rules": {"GGO011": "error"}` 逐步收紧或用 `ggo baseline` 登记存量技术债。

---

## 5. 失效模式与 Review Focus

| # | 失效模式 / 边界隐患 | 根因与后果 | 防御设计与审查重点 | 锁定测试名 |
|---|---|---|---|---|
| **1** | **Outbox 毒丸消息头阻塞与多副本重复投递** | 单条坏消息（序列化错误/Broker 拒绝）导致 `Flush` 提前返回，后续全批次永不投递；无行锁时多副本并发查到同一批 | `FOR UPDATE SKIP LOCKED` 原子抢占 + 单条错误隔离 + Full Jitter 退避 + `MaxAttempts` 后转 `dead_letter` + `MarkPublished` 用 `context.WithoutCancel` | `TestOutboxRelay_PoisonPillDoesNotBlockBatch`, `TestOutboxSQLStore_PostgresMultiReplicaSkipLocked` |
| **2** | **`Idempotency-Key` 并发重复执行与载荷哈希碰撞/滥用** | 先 `SELECT` 再 `INSERT` 的竞态导致两并发请求同时穿透业务层；仅按 Key 匹配忽略载荷，攻击者/BUG 复用 Key 改金额被静默放行 | 唯一索引 + 原子 `Begin` 租约；SHA-256 含方法+路径+类型+完整体（超限 413 不截断）；`scope` 强制绑 `tenant+subject`；`5xx`/panic 释放租约 | `TestIdempotencyMiddleware_ConcurrentDuplicateExecutesOnce`, `TestIdempotencyMiddleware_PayloadMismatchReturns409`, `TestIdempotencyMiddleware_StreamsBypass` |
| **3** | **Redis 锁 GC 停顿后脑裂写（缺 Fencing Token）** | 持有者 A 发生 STW 超过 TTL，锁过期被 B 抢占；A 恢复后仍继续写共享存储且误删 B 的锁 | `acquireLua` 用 `INCR` 颁发单调 `uint64` token，下游以 `fencing_token` 拒绝旧写；`releaseLua`/`renewLua` 比对 `ownerID:token`；看门狗丢失信号关闭 `Lost()` | `TestRedisLocker_FencingTokenMonotonic`, `TestRedisLocker_ExpiredOwnerCannotReleaseOrRenew`, `TestRedisLocker_WatchdogStopsOnRelease` |
| **4** | **`ggo delta` 解析自引用 `$ref` 导致无限递归 / Stack Overflow** | `contrib/openapi/openapi.go:616-620` 支持结构体自引用输出循环 `$ref`；朴素递归解析会 OOM/栈溢出，外部 `$ref` 还可能触发 SSRF/越界读 | `(oldRef, newRef)` 双指针 `seen` map 剪枝 + `maxDepth=32`；仅允许 `#/components/schemas/` 与 `#/$defs/` 本地指针，其他一律报 `DeltaInputProblem` | `TestDelta_RecursiveRefCycleGuard`, `TestDelta_ExternalRefRejected`, `TestDelta_RefFieldRemovalDetected` |
| **5** | **`GGO011` / `GGO012` 在只读查询、测试或事务内 River 入队上的误报** | 机械匹配所有 `db.Exec`/`Query` 或 `Insert*` 会让合法的事务查询和 River 原子作业入队被拦截，导致团队大面积加 `ggo:allow` | 显式区分 `SELECT` 与写 SQL；显式豁免 `river.InsertTx` 与 `outbox.Store.Enqueue`；生产文件限定 + 默认 `warn` 灰度 | `TestGGO011_WithinTxOutbound`, `TestGGO012_RiverInsertTxNotFlagged`, `TestGGO012_OutboxEnqueueNotFlagged` |
| **6** | **`GGO013` 漏检 `*httpx.Context` 池化逃逸 / 误杀 Go 1.26 `WaitGroup.Go`** | `*httpx.Context` 在请求结束后归还 `sync.Pool`，闭包异步读取造成数据竞争与跨请求信息泄漏；若只认 `wg.Add/Done` 会误伤 `wg.Go` | 类型精确匹配 `*core/httpx.Context` 跨 `FuncLit` 捕获；同步识别 `WaitGroup.Go` 与 `errgroup.Group.Go` 为受管并发 | `TestGGO013_PooledContextCaptureFlagged`, `TestGGO013_WaitGroupGoAllowed` |
| **7** | **`ggo docs` 分层文件写入路径穿越或非确定性抖动** | 恶意 OpenAPI tag 如 `../../etc` 导致越界写；Go map 遍历随机顺序导致每次生成 `openapi.json`/`llms.txt` diff 噪声不断 | `module` 文件名严格正则清洗 `^[a-z0-9_-]+$` + `os.Root` 写入；输出前对模块、路径、方法、键全量排序 | `TestDocs_100RoutesIndexUnder4KB`, `TestDocs_SanitizesMaliciousTag`, `TestDocs_DeterministicOutput` |

---

## 6. 任务拆解与验证计划（DoD：`S2-T1`–`S2-T12`）

每个任务严格遵循 **先红后绿 TDD**，并须在最终树执行 `bash scripts/ci_local.sh`（含全部 `go.work` 模块 `vet`/`test-race`/`gofmt`/`audit`/`vulncheck` 及 `GOWORK=off` 单模块核验）：

| 任务 | 对应需求 | 交付内容 | 必跑验证与通过标准 |
|---|---|---|---|
| **S2-T1** | `REQ-V2-S2-001` | 实现 `kit/outbox` `Store` 接口、Postgres/SQLite DDL、`SQLStore`（含表名正则校验与 `TxExtractor`） | 单测 `TestOutboxSQLStore_SQLiteClaimAndRetry`、`TestOutboxSQLStore_InvalidTableNameRejected`；`GOWORK=off` 确认零跨 `kit` 依赖 |
| **S2-T2** | `REQ-V2-S2-002`, `003` | 实现 `kit/outbox.Relay`（指数退避+Jitter、DLQ、`context.WithoutCancel` Ack、`AsTransport`）与 `InboxStore` + `MemoryInbox` | `TestOutboxRelay_PoisonPillDoesNotBlockBatch`、`TestOutboxRelay_AckUsesWithoutCancel`、`TestOutboxRelay_GracefulDrain`、`TestInboxStore_ConcurrentMarkSeen`（`-race` 通过） |
| **S2-T3** | `REQ-V2-S2-001`–`003` | Podman PostgreSQL 多副本 Outbox 压测集成测试 + 迁移 `examples/internal/modules/order/outbox_relay.go` 并标注 `contrib/broker/nats` 兼容废弃 | `podman` 拉起 Postgres 16，跑 3 副本 `Relay` 并发投递 1,000 条消息（含 20 条毒丸）：**零重复投递、零丢消息、20 条精准进 `dead_letter`**；`examples` `equivalence_test.go` 全绿 |
| **S2-T4** | `REQ-V2-S2-004` | 实现 `kit/resilience/idempotency.go`（`IdempotencyMiddleware` + `IdempotencyHTTPMiddleware`）及内存测试 `IdempotencyStore` | `TestIdempotencyMiddleware_ConcurrentDuplicateExecutesOnce`、`TestIdempotencyMiddleware_PayloadMismatchReturns409`、`TestIdempotencyMiddleware_StreamsBypass`、`TestIdempotencyMiddleware_FailClosedDefault`（`-race` 通过） |
| **S2-T5** | `REQ-V2-S2-005` | 升级 `contrib/resilience/redis/locker.go` 实现 `spi.Locker`/`spi.Lease`（Lua `acquire`/`renew`/`release`、hash tag、fencing token、看门狗） | `TestRedisLocker_FencingTokenMonotonic`、`TestRedisLocker_ExpiredOwnerCannotReleaseOrRenew`、`TestRedisLocker_WatchdogStopsOnRelease` + Podman Redis 集成测试 |
| **S2-T6** | `REQ-V2-S2-006` | 新增 `contrib/flags/openfeature` 独立模块并加入 `go.work` | `TestOpenFeatureEvaluator_TenantContextPropagation`、`TestOpenFeatureEvaluator_TimeoutFallbackDefault` + `GOWORK=off` 独立构建通过 |
| **S2-T7** | `REQ-V2-S2-007` | 编写 River（`pgxdata.TxFromContext`）与 Temporal/Restate 官方集成配方及可编译示例测试 | `go test -race` 通过配方测试（或无外部服务环境下的编译 + 契约测试） |
| **S2-T8** | `REQ-V2-S2-008` | 重写 `cmd/ggo/internal/contract/schema_diff.go` 接入 `delta.go`（递归 `$ref`、环守卫、`oneOf`/`anyOf`/`allOf`、type/nullability/enum/约束） | `TestDelta_RecursiveRefCycleGuard`、`TestDelta_ExternalRefRejected`、`TestDelta_RefFieldRemovalDetected`、`TestDelta_AnyOfNullableFlip`、`TestDelta_ConstraintTightening` 全绿 |
| **S2-T9** | `REQ-V2-S2-009`, `010` | 实现 `ggo delta --kind proto|asyncapi`（`buf` 缺省退出码 `3`）及分层 `ggo docs`（`<4KB` `llms.txt` + `llms/*.txt` + `llms-full.txt`） | `TestDelta_BufMissingExits3`、`TestDelta_AsyncAPIBreaking`、`TestDocs_100RoutesIndexUnder4KB`、`TestDocs_SanitizesMaliciousTag`、`TestDocs_DeterministicOutput` |
| **S2-T10** | `REQ-V2-S2-011` | 实现 `analyzer/workspace.go` + `ggo check --workspace` + `ggo map --workspace`（跨服务拓扑与变更影响图） | `TestWorkspace_DiscoverGoWork`、`TestMapWorkspace_CrossServiceEdges`、`TestCheckWorkspace_MultiModuleDiff` |
| **S2-T11** | `REQ-V2-S2-012`–`014` | `analyzer/rules.go` `ruleFixes` 改为 map，实现 `GGO010`–`GGO014` 与 `analysistest` 正反例夹具 | `analysistest.Run` 覆盖 `ggo010`–`ggo014` 全量正反例（含 `TestGGO012_RiverInsertTxNotFlagged`、`TestGGO013_PooledContextCaptureFlagged`、`TestGGO014_RoutePatternAllowed`） |
| **S2-T12** | `REQ-V2-S2-015` | 实现 `testkit/distributed.go`、`contrib/transport/grpc/grpctest`、`contrib/obs/otel/oteltest` 及全量门禁验收 | `TestDistributedTestkit_*` 全绿；`bash scripts/ci_local.sh` 全模块通过 |

**Stage 2 放行硬门禁（DoD）**：
1. Podman 3 副本 PostgreSQL Outbox 压测：1,000 条消息（含毒丸）**零重复投递、零丢消息、死信精准隔离**。
2. `ggo delta` 精准拦截 `contrib/openapi` 实际生成的 `$ref` DTO 字段移除与必填新增，自引用结构体无栈溢出。
3. 100 路由 OpenAPI 夹具执行 `ggo docs` 成功退出 `0`，`llms.txt` 字节数严格 `< 4096` 且二次运行字节级一致。
4. `GGO010`–`GGO014` 全量 `analysistest` 正反例通过，且对现有 gGo 仓库 `make audit` 零误报阻塞。
5. `bash scripts/ci_local.sh`（含全部 `go.work` 模块及新增 `contrib/flags/openfeature` 的 `GOWORK=off` 核验）100% 通过。

---

## 7. 明确不做清单（Explicit Non-Goals）

1. **不自研分布式事务协调器（Seata AT/XA/TCC）**：强一致仅限单库 `WithinTx`，跨服务一致统一走 Transactional Outbox + 幂等消费 + 业务补偿（Saga/Temporal/Restate）。
2. **不自研工作流引擎或持久化任务队列**：River、Temporal、Restate 均以 Tier-1 直接透传模式接入，禁止在 `core/` 或 `kit/` 造最小公约数包装。
3. **不在 `kit/outbox` 内置 CDC（Debezium/WAL 复制）协议栈**：轮询 `FOR UPDATE SKIP LOCKED` 足以覆盖绝大多数企业吞吐（万级 TPS 内），超大规模场景由运维外挂 Debezium 复用相同 `ggo_outbox` 表结构。
4. **不将 `redis`/`pgx`/`openfeature`/`grpc`/`otel` 运行时依赖引入 `core/`、`kit/` 或 `testkit/`**：所有外部 SDK 严格隔离在各自独立 `contrib/*` 模块。
5. **不在 `ggo delta` 中解析远程 HTTP/HTTPS `$ref`**：禁止网络拉取，杜绝 SSRF 与 CI 非确定性；所有契约快照必须自包含或在 `os.Root` 限域目录内。
6. **不在 `testkit/` 中集成 `testcontainers` 或 `podman` 自动拉起**：容器化多副本测试属于显式集成测试脚本与 Stage 3 `ggo dev` 职责，`testkit/` 始终保持零端口、秒级内存运行。
