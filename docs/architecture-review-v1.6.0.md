# gGo v1.6.0 全仓库对抗性批判性深度审查报告

> 审查基线：`HEAD = d09390d`（31 模块 `go.work`，`LOCAL-CI PASS` 并不等于可安全发布）。
> 审查日期：2026-12-28
> 覆盖范围：`core/`、`kit/`、`contrib/`（全部 21 模块）、`analyzer/`、`cmd/ggo/`、`scripts/`、`testkit/`、`examples/`、`evals/` 与全量文档；全部 P0 与关键 P1 缺陷均已逐行源码交叉复核。

---

## 一、总评与发布门禁裁决

- **审查结论（修复前）**：`NO-GO`（不建议直接对 `d09390d` 打 `v1.6.0` tag 或对外推广）。
- **复验结论（修复后，2026-12-28）**：**`GO`**（全部 7 项 P0、全部主要 P1、关键 P2 与文档/示例收口已完成修复，31/31 模块通过 `bash scripts/ci_local.sh` `LOCAL-CI PASS`，包括 `GOWORK=off` 独立 `-race` 与 `GOWORK=off` `govulncheck` 零可达漏洞；注：打 tag/推送仍须用户显式指令）。
- **已确认修复裁决（用户拍板，2026-12-28）**：
  - **A1（范围）**：全量推进 **Batch 1–4**——先落盘本报告，再并行多代理修复全部 P0/P1、关键 P2 与文档/示例收口。
  - **A2（LOC 预算）**：批准 **宪法修订案 A-4** 物理行上限——`core: 3,800`、`kit: 4,500`、`analyzer: 1,950`、`cmd/ggo: 4,000`、`testkit: 1,150`，**五模块合计 `15,400`**。
  - **A3（兼容性与评测冻结）**：保持 `core/spi` v1.x 零破坏兼容（不修改 `spi.IdempotencyStore` 方法签名，仅文档化单持有者约束或保留扩展空间）；仅修 `evals/runner.py` 与 `evals/isolation.py`，不修改 `evals/paired.py` 锁定统计口径。

### 三个系统性病灶
1. **LOC 硬上限引发的古德哈特定律（Goodhart's Law）反噬质量**：5 个预算模块已压到极限（`kit: 4100/4100`、`testkit: 950/950`、`analyzer: 1599/1600`、`cmd/ggo: 3692/3700`、`core: 3488/3500`，合计 `13829/13850`）。为省行数，代码普遍出现无空行粘连、240–264 字符超长单行、**576 个无 GoDoc 注释的导出符号**，甚至牺牲了正确性（例如 `analyzer/` 跳过非 `FuncLit`、`kit/auth` 报错仍返回非 nil 指针、`kit/defaults` 用返回 `nil Option` 省错误处理、`kit/resilience` 把 `StatusCode = 500` 当隐式状态通道）——与宪法 P9「零压排版」直接相悖。
2. **多协议信任边界不对称**：`core/httpx` 做了较完整的身份清理与元信息覆盖，但 `kit/client`（`Baggage`）、`kit/resilience`（`IdempotencyMiddleware`）、`contrib/transport/grpc`、`contrib/transport/connect` 均存在信任未净化客户端元信息或未清理 `Principal`/`Tenant` 的缺口。
3. **生命周期与 `context.Context` 错配普遍存在**：要么把短生命周期 RPC/启动 `ctx` 错绑到后台常驻循环（`redis/locker`、`registry/etcd`、`sentinel/watch`），要么在关停阶段未解耦/未取消（`core/httpx` 缺 `BaseContext`、`core/host` 先 `OnStop` 后 `serveWG.Wait`、`kit/outbox` 把停机取消记成死信、`contrib/data/pgx` 无超时回滚）。

---

## 二、P0 — 阻断级缺陷（安全漏洞 / 核心门禁绕过 / 供应链盲区）

| 编号 | 位置 | 缺陷与复现路径 | 最小修复方向 |
|---|---|---|---|
| **P0-1** | `kit/client/propagator.go:30-60`<br>`core/contract/context.go:31-39`<br>`core/contract/principal.go:61-65` | **跨租户身份伪造**：`W3CTraceBaggagePropagator.Extract` 直接把未经认证的入站 HTTP 头 `Baggage: ggo.tenant=victim` 写入 `contract.ContextWithTenant(ctx, ...)`（设置 `tenantKey{}`）。而 `contract.TenantFromContext` 优先读取 `tenantKey{}` 再读 `Principal.Tenant`，且 `ClearPrincipal` 只清 `principalKey{}` 不清 `tenantKey{}`。攻击者持自己合法凭证并附加 `Baggage: ggo.tenant=victim`，即可劫持全链路租户上下文。 | 1) `Extract` 在已认证上下文中禁止写 `contract.ContextWithTenant`；2) `ClearPrincipal` 与 `ContextWithPrincipal` 同步清除 pre-auth `tenantKey{}`。 |
| **P0-2** | `kit/resilience/idempotency.go:147-166`<br>`kit/resilience/idempotency.go:245` | **幂等性绕过与请求哈希篡改**：`IdempotencyMiddleware` 从 `m.Metadata` 读取 `:method`/`:path` 及 `Accept`/`Upgrade`/`Transfer-Encoding`，但 gRPC/Connect/NATS/MCP 均未剥离客户端传入的 `:method`/`:path`。攻击者附带 `:method: GET` 或流式请求头即可绕过写接口幂等保护，附带 `:path: /fake` 可碰撞 `RequestHash`。 | RPC/MQ/MCP 层不信任 `m.Metadata` 中的 `:method`/`:path` 与客户端流式请求头；仅当 `m.Transport == "http"` 时读取 HTTP 元信息。`IdempotencyHTTPMiddleware` 保持与 Stage 2 规格一致的流式豁免语义。 |
| **P0-3** | `analyzer/rules.go:386-391` | **`GGO004` 完全漏检 `Server.Mount` / `Group.Mount`**：`runGGO004` 仅匹配 `Get/Post/Put/Patch/Delete/Raw`，调用 `srv.Mount("/admin", h)` 不传鉴权策略可 0 告警通过 `make audit`（`contract.Map` 同步漏检）。 | `runGGO004` 增加 `"Mount"`（选项起始偏移 `Args[2:]`），同步补齐 `cmd/ggo/internal/contract/map.go:180`。 |
| **P0-4** | `analyzer/rules_distributed.go:82-129`<br>`analyzer/rules_distributed.go:160-185` | **`GGO010` 三处低成本绕过**：1) Connect `Mount` 只要该前缀下任意 1 个 `WithProcedurePolicy` 匹配 `HasPrefix(s, prefix)`，即放行整组服务其余未声明鉴权的 procedure；2) `Subscribe`/`Mount` 不校验 `fn.Pkg()` 且会遍历回调函数体；3) gRPC `WithRegister(s.register)`（`*ast.SelectorExpr`）或 1 跳辅助函数直接 0 告警。 | 严格校验 Connect 服务策略覆盖；`Subscribe`/`Mount` 仅检查选项实参且严格校验 `fn.Pkg()` 与非空策略；`WithRegister` 对非 `FuncLit`/非本地函数声明 fail-closed 报错并检查 1 跳助手。 |
| **P0-5** | `analyzer/rules_distributed.go:290-296`<br>`analyzer/rules_distributed.go:328-355` | **`GGO013` 放行无效 `defer recover()` 且漏检非 `FuncLit` 协程与传参 `*httpx.Context`**：直接 `defer recover()` 是 Go 无效空操作；`go worker()` / `go process(c)` 因 `lit == nil` 被跳过；`go func(ctx *httpx.Context){...}(c)` 参数传入逃逸池化上下文被漏检。 | 要求 `defer` 调用必须是函数体内部直接调用 `recover()`；检查全部 `*ast.GoStmt` 及其 `Args` 中是否含 `*httpx.Context`。 |
| **P0-6** | `analyzer/rules_distributed.go:191-235` | **`GGO011` 漏检真实生成的 gRPC Client Stub**：真实 gRPC stub（`pb.NewOrderClient(conn).Create(ctx, req)`）在外部生成包内部调 `cc.Invoke`，`outbound()` 不匹配；同时漏检 `http.PostForm`、`net.Dial*`、具名回调与 2 跳辅助函数。 | 识别 `*Client` 签名 `(context.Context, ..., ...grpc.CallOption)`，补齐 `PostForm`/`net.Dial*`，解析具名回调并做有界 DFS（深度 4）。 |
| **P0-7** | `scripts/check_vuln.sh:17-30` | **供应链门禁在 `go.work` 激活态下扫描，掩盖独立模块可达 CVE**：`govulncheck ./...` 与二进制构建未加 `GOWORK=off`，工作区 MVS 可能掩盖独立模块的漏洞依赖。 | 复用 `check_modules.py --standalone` 的 `GOWORK=off` 隔离树逐模块跑 `govulncheck` 及二进制扫描。 |

---

## 三、P1 — 高危缺陷（数据损坏 / 可用性故障 / 泄漏 / 竞态 / 安全隐患）

### A. `core/` 微内核
1. **`EndpointInvoker` 双重包装 `MaxBytesReader` + `s.mux.Handler(r)` 路由错配限额绕过 + `//evil.com` URL 混淆** — `core/httpx/mcp.go:73-101`, `core/httpx/middleware.go:97-105`。
2. **`httpx.Server.Bind` 在 Phase 3 回滚时泄漏 TCP Listener** — `core/httpx/router.go:623-672`, `core/host/host.go:151-155`。
3. **`Host` Phase 6 `stopAndWait` 在 `serveWG.Wait()` 之前先执行 `OnStop`，且 Phase 1–4 无视 `ctx.Done()`** — `core/host/host.go:120-203`, `core/host/host.go:297-315`。
4. **`httpx.Server` 未绑定 `BaseContext`，SSE/长连接挂死关停且在 Phase 6 后永久泄漏** — `core/httpx/router.go:623-672`, `core/httpx/sse.go:17-69`。
5. **`WithTLSConfig` 未拦截 TLS 1.0 / 1.1** — `core/httpx/server.go:39-47`。
6. **`bind.go` 对自定义字符串切片类型（如 `type Tags []string`）在首次请求时运行时 Panic** — `core/httpx/bind.go:159-161`, `core/httpx/bind.go:332-343`。
7. **`reqState` 无同步写入存在数据竞态 + `preAuthMws` panic/短路丢失 OTel `trace_id`** — `core/httpx/middleware.go:88-198`, `core/httpx/trace.go:15-39`。
8. **`spi.IdempotencyStore` 契约缺少 claimant 租约令牌** — `core/spi/spi.go:195-202`（**A3 裁决**：保持 v1.x 签名零破坏兼容，文档化单持有者约束）。

### B. `kit/` 标准件
9. **`kit/client` 熔断器将所有硬故障与超时记为成功 + Panic 永久卡死熔断器 + P2C 奖励快失败 503 节点** — `kit/client/outbound.go:97-115, 225-268`。
10. **`kit/outbox/relay.go` 优雅停机/上下文取消消耗重试次数并永久死信健康事件** — `kit/outbox/relay.go:175-212`。
11. **`kit/outbox/sql_store.go` SQLite 时间比较被 Go 单调时钟与格式破坏 + 缺少租约 Fencing Token** — `kit/outbox/sql_store.go:132-189`。
12. **`kit/defaults` 限流器误杀 `/readyz` 探针 + 静默覆盖用户 HTTP 超时** — `kit/defaults/defaults.go:65-81, 129-140`。
13. **`kit/resilience/ratelimit.go` 全局锁内做 O(N) 分片淘汰扫描 + 淘汰绕过突发限流** — `kit/resilience/ratelimit.go:78-96, 150-167`。
14. **`kit/resilience/breaker.go` `onChange` Panic 永久锁死探测槽 + 跨代探针饥饿** — `kit/resilience/breaker.go:106-136`。
15. **`kit/resilience/retry.go` 熔断器套在重试内部 + 未导出 `errRetryStatus` 破坏自定义 `WithIsRetryable`** — `kit/resilience/retry.go:133-192`。
16. **`kit/resilience/idempotency.go` 无 Factory 时重放类型断言 Panic + 副作用已提交但序列化失败反倒释放锁** — `kit/resilience/idempotency.go:164-182`。
17. **`kit/client` 泳道回退对 Filter 输入失效 + 首次调用者 `ctx` 污染并发 `once.Do` + gRPC Resolver 断连永久死亡 + `scores` 内存泄漏与 P2C 冷启动惊群** — `kit/client/selector.go:185-250`, `kit/client/grpc_resolver.go:54-71`, `kit/client/balancer.go:22-66`。
18. **`kit/jobs/jobs.go` `onError` Panic 杀死 Worker 并在 `Drain` 触发 `close(p.done)` 二次关闭 Panic** — `kit/jobs/jobs.go:164-249`。
19. **`kit/obs/obs.go` 日志脱敏漏过 `error` / `http.Header` / `[]byte` / `[]string` / `Basic` / DSN 密码** — `kit/obs/obs.go:97-145`。
20. **`kit/obs/tracebuffer.go` 未校验负 `limit`/`NaN` 且 `NaN`/`Inf` 静默丢弃整条 Span** — `kit/obs/tracebuffer.go:84-176`。
21. **`kit/config/config.go` 非 struct 泛型 `T` 直接 Panic + `Redact` 泄露 `secret:"true"` 嵌入结构体 + `Watch` 静默丢弃 `WithSources`** — `kit/config/config.go:108-358`。
22. **`kit/auth/apikey.go` 构造失败返回非 nil 毒指针** — `kit/auth/apikey.go:63-68`。
23. **`kit/data/data.go` Savepoint 回滚未 `RELEASE SAVEPOINT`** — `kit/data/data.go:59-64`。

### C. `contrib/` 适配器（21 模块）
24. **`contrib/ai/stream.go` `WithCapturePrompts(false)` 被 `streamFailure.Unwrap()` 绕过** — `contrib/ai/stream.go:25-28`。
25. **`contrib/transport/grpc` 透传未脱敏 `status.Error` + `PolicyPublic` 未清理 `Principal` + 鉴权策略校验不完整** — `contrib/transport/grpc/grpc.go:415-497`。
26. **`contrib/transport/connect` 把所有 `*connect.Error` 与 `context.Canceled` 碾平为 `CodeInternal`** — `contrib/transport/connect/error.go:33-42`, `contrib/transport/connect/connect.go:189-192`。
27. **`contrib/broker/nats` 显式 `d.Nack` + 返回 `err` 杀死整个 JetStream 消费者；`WithDLQTopic` 直接废掉 `WithMaxDeliver`** — `contrib/broker/nats/jetstream.go:265-289`。
28. **`contrib/broker/kafka` `Subscribe` 出错零重试直接进 DLQ/崩退 + `OnStop` 超时后并发关闭活跃 Producer** — `contrib/broker/kafka/kafka.go:141-151, 253-262, 383-411`。
29. **`contrib/broker/watermill` 业务成功后遇取消反把成功消息打入 DLQ** — `contrib/broker/watermill/watermill.go:213-220, 312-323`。
30. **`contrib/resilience/redis` 分布式锁看门狗随 `Acquire(ctx)` 超时静默退出，永不关闭 `Lost()`** — `contrib/resilience/redis/locker.go:170-174, 291-315`。
31. **`contrib/registry/etcd` `Register(ctx)` 把后台租约续期错绑到单次注册 RPC ctx** — `contrib/registry/etcd/etcd.go:153`。
32. **`contrib/resilience/sentinel` `OnStart` 错绑启动 ctx + `ReloadRules` 失败泄漏 `known` 配额且 `ClearRulesOfResource` 失败无回滚** — `contrib/resilience/sentinel/watch.go:41`, `contrib/resilience/sentinel/sentinel.go:169-201`。
33. **`contrib/auth/oidc` `OnStart`/`OnStop` 并发竞态永久泄漏刷新协程 + JWKS 重复/空 `kid` 静默覆盖** — `contrib/auth/oidc/oidc.go:342-401, 629-637`。
34. **`contrib/data/pgx` 事务与 Savepoint 回滚使用无超时 `context.WithoutCancel(ctx)`** — `contrib/data/pgx/pgx.go:268-317`。
35. **`contrib/config/koanf` 单次 `Watch()` 失败永久销毁整个 `Source`** — `contrib/config/koanf/watch.go:68-112`。
36. **`contrib/registry/nacos` & `contrib/config/nacos` Watcher 切片只增不删内存泄漏 + `CloseClient()` 并发 use-after-close** — `contrib/registry/nacos/nacos.go:344-351`, `contrib/config/nacos/nacos.go:272-279`。
37. **`contrib/flags/openfeature` `api.Shutdown(ctx)` 在启动失败或停机超时时收到已过期 `ctx`** — `contrib/flags/openfeature/openfeature.go:108-139`。

### D. `cmd/ggo/`、`analyzer/`、`scripts/`、`testkit/`、`evals/`
38. **`ggo dev` `.state` `WriteAt` 未 `Truncate` + `CheckPorts` 无 IPv6/双栈问题 + 忽略 `dashboard.bind_host` + `DATABASE_URL` 泄漏无关服务 + 同项目名跨目录容器撞名** — `cmd/ggo/internal/dev/{runner,podman,config}.go`。
39. **`ggo docs --otel-weaver` 审计 CWD 而非 `--snapshot` 所在模块且漏检点分高基数键** — `cmd/ggo/internal/weaver/registry.go:20-55`。
40. **`cmd/ggo/mcp/` `userGoCacheDir()` SGID 目录永久失败 + `ForceQuery`/空 peers/保留头黑名单缺失** — `cmd/ggo/mcp/{tools,runtime_tools}.go`。
41. **`ggo delta` `$ref` 误杀非 schema 组件引用与 `"$ref"` 属性名；`DiffAsyncAPI` 破坏 JSON 契约** — `cmd/ggo/internal/contract/{schema_diff,asyncapi_delta}.go`。
42. **`GGO007` & `GGO014` 误报与漏报并存** — `analyzer/rules.go:438-449`, `analyzer/rules_distributed.go:360-383`。
43. **发布脚本与版本漂移陷阱**：`adapter.go:70` `"v1.2.0"`、`templates/go.mod.tmpl:5` `v0.0.0`、`verify_release.sh:132` 漏解析单行 `require`、`ci_local.sh:94,97,108` `<(go list ...)` 吞错、`check_modules.py --standalone` 缺 `-race`、`check_loc.py` 漏扫未跟踪文件。
44. **`testkit/spitest/` TCK 测试流于形式** — `testkit/spitest/{spitest,broker}.go`, `testkit/distributed.go`。
45. **`evals/` 运行器与评测口径缺陷**：中途 429 写脏 `.json`、`max_tokens` 死循环、`API["thinking"]` 竞态、`HTTPError` 未关闭、`run_bash` 白名单开了 `loopback=True`；统计脚本 `evals/paired.py` 按 A3 裁决保持冻结不改。

---

## 四、P2 — 中危缺陷与文档/示例漂移

1. **文档版本与规则分裂**：`README.md` 仍停在 `v0.6.0-rc`/19 模块/`GGO001–GGO009`；`CHANGELOG.md` 停在 `v0.6.0-rc.2` 且断链；`docs/architecture-review-v0.{4,5}.md` 含 38 处断链；`docs/harness-and-boundaries.md` 仍写 v0.4 `core.App`；`docs/roadmap-v1-to-v2.md` 与 `docs/sdd/README.md` LOC 表冲突；`contrib/CATALOG.md` 漏列 `Locker`。
2. **`examples/` 缺陷**：`ruoyi/system.go:240` 部门查询漏三级子部门；`ruoyi/{auth,operlog,logininfor}.go` 截断 IPv6；`NewAuthService` 漏检 `s.db == nil`；`order-svc`/`monolith` 无 `--demo` 硬编码密钥及过期 `"0.6.0-rc.2"`；`orderkit` 缺 readiness gate；`order/service.go:97` 忽略 `ok`。
3. **`core/` 边界**：`Group.Mount` 绕过前缀校验、`/healthz`/`/docs/` 遮蔽；`HTTPAuthAdapter` `URL == nil`；`spi.Chain`/`EncodeError`/`PrincipalFromContext(nil)` panic；`WorkerTransport.Drain` 与 panic 栈；`Host` 切片别名/`watchConfig` recover/`HealthRunner` 重名探针；`WriteSSE` flush/retry/cancel；`EndpointInvoker` `Traceparent`/`IdempotencyKey`；`email` 格式/int64 精度/post-Build 注册。
4. **`contrib/` 边界**：`openapi` 递归具名 slice/map 栈溢出与 `required_if` 误判；`otel` `*url.Error` query 密钥泄漏；`mcp` 可空 query 与自定义 slice；`connect` 硬编码 bearer / 放大 `MaxBodyBytes` / 403 错返；`redis` 溢出；`k8s` 嵌套 watch；`koanf` 1s `OnStop` 截断；`nats` 停机 `Nak`；`kafka` 单分区 fetch 退出。
5. **`cmd/ggo/` & `testkit/` 边界**：`baseline prune` 误删；`ggo docs` Markdown 注入/UTF-8 字节截断/tag 撞名/旧文件残留；`mcp` `MaxChars` 与 UTF-8 截断；`DiffProto` 混 stderr；`MemoryBroker` 默认 ACK 未结算投递。

---

## 五、P3 — 代码卫生与吹毛求疵项

- **576 个导出声明缺 GoDoc + 超长压行**：`kit/`（304）、`core/`（164）、`testkit/`（50）、`cmd/ggo/`（42）、`analyzer/`（16）。
- **死原语与小瑕疵**：`kit/obs/tracebuffer.go:72` `RWMutex` 全程用 `Lock()`；`kit/outbox/sql_store.go:105` 构造重编译正则；`contrib/obs/prom/prom.go:175` 缺 `utf8.ValidString(tid)`；`cmd/ggo/adapter.go:196` 硬编码 `toolchain go1.27.5`；`scripts/__pycache__/` 残留；`kit/auth/apikey.go` `ErrUnauthenticated` 非 `*contract.Error` 与 `Authorization: ApiKey <tok>`。

---

## 六、修复进度与验证台账

| 批次 | 范围 | 状态 |
|---|---|---|
| Wave 0 | 落盘本报告、宪法修订案 A-4、`scripts/check_loc.py`（`-co --exclude-standard`） | 已完成（`c378fca`） |
| Wave 1 | `core/{contract,spi,host,httpx}` 租户隔离、`EndpointInvoker`、`WithTLSConfig`、`Host` 关闭顺序、`httpx` 绑定校验与 SSE | 已完成（`2701200`） |
| Wave 2 | 6 路并行修复：`kit` 核心治理（`client`/`resilience`/`outbox`/`defaults`）、`kit` 支撑包（`obs`/`jobs`/`config`/`auth`/`data`）、`contrib` 全部 21 模块、`analyzer`（`GGO001`–`GGO014`）+ `cmd/ggo` + `scripts/`（含 `GOWORK=off` `check_vuln.sh`）、`testkit/spitest` + `evals/{runner,isolation,runner_test,loc_test}.py` + `examples/` + 文档（`README.md`/`CHANGELOG.md`/`contrib/CATALOG.md`/`docs/`） | 已完成 |
| Wave 3 | 跨模块 `make audit` 联调（`GGO004` `append` 解包、`GGO013` 局部函数体解析、补齐 `kafka`/`k8s`/`kit/config` `defer recover()`、`redis`/`router` `GGO005`、`nacos`/`kafka`/`etcd`/模板 `spitest` 修复、`evals/loc_test.py` A-4 同步）、修复被 `go.work` 掩盖的 `examples/recipes` `golang.org/x/net v0.58.0 => v0.65.0`（4 个可达 HTTP/2 漏洞清零）、全量 `ci_local.sh` 与 6 轮 `core/httpx` 基准 | 已完成 |

### 最终验证证据（2026-12-28，Go `go1.27.5 darwin/arm64`）
- **本地 CI 总门禁**：`bash scripts/ci_local.sh --out /tmp/ggo-ci-v16-final.log` → **`LOCAL-CI PASS`**（exit 0，耗时 11m22s）
  - `gofmt` / `build` / `vet` / `golangci-lint v2.15.0`（0 issues）/ `go test -race -count=1`: **31/31 模块通过**
  - `ggo check --mode=audit --format=json`（`GGO001`–`GGO014`）: **31/31 模块 `passed: true, total: 0`**
  - 依赖边界：`core/` 仅标准库 + 零 `unsafe` + 无 harness 泄漏；`kit/` 仅 `core`+标准库、零横向依赖、`GOWORK=off` 校验通过
  - `GOWORK=off` 独立模块 `-race` 构建与单测：**`GOWORK=off PASS 31 modules`**
  - `evals` 单测：`Ran 44 tests in 15.990s — OK`（0 `ResourceWarning`；`evals/paired.py` 按 A3 保持未修改）
  - 供应链扫描（`GOWORK=off` `govulncheck`）：**31/31 独立模块及 `ggo`/`ruoyi` 候选二进制均 0 可达漏洞**（`examples/recipes` 已由 `golang.org/x/net@v0.58.0` 升至 `v0.65.0`）
- **修订案 A-4 LOC 实测（`python3 scripts/check_loc.py`）**：
  - `core: 3799/3800`
  - `kit: 4499/4500`
  - `analyzer: 1949/1950`
  - `cmd/ggo: 3882/4000`
  - `testkit: 1061/1150`
  - `total: 15190/15400`
- **热路径基准（`cd core && go test -run=^$ -bench=. -benchmem -count=6 ./httpx/...`）**：
  - `BenchmarkStaticGET-10`: `2017–2032 ns/op`, `1771 B/op`, `20 allocs/op`（因 `httpx.Empty` 保留请求超时上下文 +1 alloc，已批准）
  - `BenchmarkBindValidatePOST-10`: `3607–3790 ns/op`, `4065–4066 B/op`, `51 allocs/op`
  - `BenchmarkMiddlewareChain-10`: `1356–1364 ns/op`, `784 B/op`, `9 allocs/op`
- **红线复核**：`docs/design/01..04`、`docs/api-freeze/`、`evals/paired.py` 零改动；Go 代码零新增 `// ggo:allow`。
