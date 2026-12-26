# X-04 分布式联调判定（试点工程 ggo-pilot-x04，podman 容器隔离）

- 判定日期：2026-12-14。执行者：AI 代理（lead）。授权：用户裁决「X-04/X-05 真实环境窗口，环境使用 podman 隔离」。
- 判定规则：`docs/distributed-ecosystem.md:104-120`（五组各三轮，三条同名 pass + 完整场景断言；一个组合五组全过才算通过）。
- 结论：**五组全过，组合（gRPC-Go + NATS JetStream + Redis + PostgreSQL）分布式联调通过**。

## 版本与拓扑（精确记录）

| 项 | 版本/值 |
|---|---|
| gGo | v0.1.0（module github.com/ggo-framework/ggo，本地 checkout 60cf49b） |
| Go | go1.27.3 darwin/arm64 |
| gRPC | google.golang.org/grpc（go.mod 固定版本，见试点 go.sum） |
| NATS 服务端 | nats-server 2.10.29（docker.io/library/nats:2.10-alpine，-js） |
| NATS 客户端 | github.com/nats-io/nats.go v1.46（jetstream 新 API） |
| Redis 服务端 | 7.4.12（docker.io/library/redis:7-alpine） |
| Redis 客户端 | github.com/redis/go-redis/v9 |
| PostgreSQL 服务端 | 17.12（docker.io/library/postgres:17-alpine，db=orders） |
| PG 驱动 | github.com/jackc/pgx/v5（stdlib）+ database/sql |
| proto 工具 | protoc 37.0 / protoc-gen-go v1.36.12 / protoc-gen-go-grpc |
| 拓扑 | 2 API 实例（独立 pilotdb.Open 连接池，上限 16/池）+ 2 消费者（durable orders-consumer）+ 独立 RPC 下游（quote，gRPC）+ 真实代理（NATS JetStream 流 ORDERS）+ 真实缓存（Redis）+ 真实库（PostgreSQL 17） |
| 容器端口 | redis 127.0.0.1:16379 / nats 127.0.0.1:14222 / pg 127.0.0.1:15432 |
| 试点工程 | /Users/rs/Desktop/project/ggo-pilot-x04（独立 go module：example.com/ggo-pilot-x04） |

## 执行命令与原始计数

```
go test -json -race -count=3 -timeout 900s \\
  -run '^(TestRPCContract|TestBrokerContract|TestCacheContract|TestDistributedOrder|TestDistributedOperations)$' .
```

原始 JSONL 事件流（98,260 B）：`docs/acceptance/x04/five-groups-count3.jsonl`。顶层组计数（pass 动作含父测试与子测试，fail=0）：

| 组 | pass 动作数 | fail 动作数 |
|---|---|---|
| TestRPCContract | 27 | 0 |
| TestBrokerContract | 21 | 0 |
| TestCacheContract | 21 | 0 |
| TestDistributedOrder | 12 | 0 |
| TestDistributedOperations | 24 | 0 |

## 各组场景与故障注入点

### TestRPCContract（RPC 契约，八子场景）
身份不符拒绝（无 x-service-id → PermissionDenied 且 CallCount delta=0、订单 0）、正常报价（1200/p-2026-12-14）、超时（delay 800ms > 500ms 预算 → DeadlineExceeded ≤1.2s，deadline 不重试）、取消（delay 3000ms、cancel@80ms → context.Canceled）、下游离线（SetTarget→端口空闲→attempts 耗尽）、实例替换（新实例 delta=1、价 89800）、只读重试 ≤2、非幂等写自动重试 0。

### TestBrokerContract（代理契约，七子场景）
事务回滚（ALTER outbox RENAME 制造失败 → orders 0 → 恢复）、重复投递效果一次（同 MsgId×100 服务端去重 + 同 event_id 异 MsgId×100 消费端去重 → 效果 1）、乱序、坏消息隔离与重放（坏 JSON 用 NATS MsgId、可解析坏版本用 event_id；ReplayAll 重放成功）、确认丢失恰一次、提交后未确认即退出、代理重启（podman restart x04-nats，45s 内补投）。关键配置：JetStream MsgId 去重窗口默认 2 分钟，测试前缀每次执行刷新（`brokerRun` 以 UnixNano 重算）。

### TestCacheContract（缓存契约，六子场景）
两租户同号资源零串扰（50 轮交替读）、100 次旧值回填不覆盖新值（SetDirect gen5 后 100 次 gen4 全拒，raw 仍 gen5；同世代可写=围栏 ≥）、强一致读不返回旧值（DB 前进 gen2 → consistent 读 2/500/consistent）、TTL/驱逐（TTL∈(0,31s]、Invalidate 后回填）、断网回退（podman stop x04-redis → fallback/700，恢复后正常）、回源并发每实例 ≤8（64 goroutine 并发 Get，pg_stat_activity 采样峰值=1）。

### TestDistributedOrder（端到端，三子场景）
两实例并发同一幂等请求 100 次 → 订单/逻辑事件/统计各 1（createdCount==1、stats 1/1200/1）；同键异参不改写（created=false conflict=true，stats 1/300/1）；切走一 API 一消费者并恢复后 105ms 处理完（≤60s），邻居租户 1/555/1 不变（无跨租户读写）。

### TestDistributedOperations（运维面，七子场景）
拒绝无服务身份跨服务调用（副作用 0）；地址变更（管理端点 /v1/internal/quote-target 热切换 A→B，各自 delta=1）；证书轮换 **未覆盖项**（试点为明文回环无 TLS，登记 N/A 留痕）；过载（AdminRequest{Overload} → HTTP 503 QUOTE_OVERLOAD，失败不落单）；追踪关联（10 个强制采样：traceparent → X-Trace-Id 入口回显 10/10、order_events.trace_id 10/10（事件+消费）、quote tracelog 10/10（RPC））；停机（app.Run 5s 内返回 nil，quote GracefulStop）；日志测试密钥出现 0 次（AccessLog 只记 request_id/method/path/status/bytes/duration_ms，结构性保证）。

## 试点工程中的真实缺陷修复（联调发现）

1. `CreateIdempotent` 两实例并发竞态：INSERT…WHERE NOT EXISTS 同时通过后撞唯一索引 orders_idem（SQLSTATE 23505）原样外泄 → 识别 23505、先 Rollback 归还连接（**池自锁教训：中止事务持连状态下再借同池连接会死锁**，100 并发×16 上限复现为 10 分钟 test timeout）、再借新连接重读比对 idem_hash（同参复用，异参 conflict）。
2. `cache.go` backfill：Eval 失败时 Source 误写 backfill → 改 fallback（值来自 DB 直读但缓存未写成功，诚实标注）。
3. pilotdb 迁移竞态：api+consumer 并发 Open 撞 pg_type 唯一约束（SQLSTATE 23505，IF NOT EXISTS 防不住）→ pg_advisory_lock(872441) 串行化 + 逐条 Exec。

## 未覆盖项与边界

- 证书轮换：明文回环无 TLS，未覆盖（判据允许留痕）；跨主机/分区恢复未测（判据限定本机容器组合）。
- 统计围栏语义为「≥ 世代可写」（ggo cache 围栏 >=），非严格等于。
- 消费者停机仅验证 ctx cancel 5s 内返回；重平衡细分场景未单列。

## 复跑入口

```bash
cd /Users/rs/Desktop/project/ggo-pilot-x04
podman start x04-redis x04-nats x04-pg   # 三容器已在运行则跳过
go test -json -race -count=3 -timeout 900s \\
  -run '^(TestRPCContract|TestBrokerContract|TestCacheContract|TestDistributedOrder|TestDistributedOperations)$' .
```
