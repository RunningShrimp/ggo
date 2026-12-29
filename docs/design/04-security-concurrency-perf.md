# 详细设计 04：安全基线、并发模型与性能工程规范

> **历史文档说明**：本文档反映 pre-v0.5 时期的设计，当前 24 模块安全基线、规则与基准命令请以 [docs/architecture.md](../architecture.md) 与 [docs/core-api-spec.md](../core-api-spec.md) 为准。

- 状态：Detailed Design v1.0 (pre-v0.5 历史参考)
- 目标：确保 `gGo` 框架自身及基于其构建的企业服务在默认配置下即具备生产级安全性、零竞态并发鲁棒性与可度量的高性能。

---

## 1. 企业级安全基线（STRIDE 防御矩阵）

`gGo` 践行纵深防御（Defense in Depth）与默认拒绝（Fail Closed），将高危漏洞直接扼杀在框架默认行为中：

| STRIDE 威胁类别 | 典型风险 | `gGo` 默认内置防护机制 |
| :--- | :--- | :--- |
| **S — 伪造身份** | JWT `alg: none`、弱密钥、定时攻击 | 强制算法白名单；API Key/Token 比对强制使用 `crypto/subtle.ConstantTimeCompare`；所有随机 ID/Nonce 强制使用 `crypto/rand` |
| **T — 数据篡改** | 未知 JSON 字段注入（Mass Assignment）、超大载荷 | `json.Decoder.DisallowUnknownFields()` 默认开启；`MaxBodyBytes`（默认 `1MB`）在 `http.MaxBytesReader` 层硬截断 |
| **R — 抵赖** | 缺少操作审计、错误与请求无法串联 | 每个请求强制绑定不可伪造的 `request_id` 与 `trace_id`；`401`/`403` 与敏感写操作记录含 `subject`、`route` 的结构化审计日志 |
| **I — 信息泄露** | 响应透出 SQL/堆栈、日志泄露 PII/密钥、路径穿越 | `core.Error` 永不对外序列化 `Cause`；`kit/config` 与 `kit/obs` 自动脱敏 `secret` 字段；文件访问全部限定在 Go 1.24 `os.Root` 沙箱内 |
| **D — 拒绝服务** | Slowloris 慢速攻击、ReDoS、无界内存/Goroutine | 默认配置 `ReadHeaderTimeout: 5s`、`ReadTimeout: 15s`、`WriteTimeout: 30s`、`IdleTimeout: 60s`、`MaxHeaderBytes: 1MB`；限流器与缓冲池全部有界 |
| **E — 权限提升** | 重构或新增接口遗漏鉴权中间件 | `WithStrictAuth(true)` 启动期阻断 + `analyzer` `GGO002` 编译期静态拦截双重兜底 |

### 强制安全验证手段（外环 CI 门禁）
- **SAST 与漏洞扫描**：利用 Go 1.24+ `tool` 指令在 `go.mod` 管理 `gosec` 与 `govulncheck`，PR 合并前自动扫描高危模式与已知依赖 CVE。
- **模糊测试（Fuzz Testing）**：针对 `core/binder.go`（Path/Query/Header/JSON 解析）、`core/validator.go` 与 `kit/auth` Token 解析器强制编写 `Fuzz*` 用例（`go test -fuzz=...`），防止畸形输入触发 Panic 或 CPU 死循环。
- **响应安全头默认中间件**：可选一键开启 `X-Content-Type-Options: nosniff`、`X-Frame-Options: DENY`、`Referrer-Policy: no-referrer` 与 HTTPS 下的 `Strict-Transport-Security`。

---

## 2. 并发模型与 Goroutine 生命周期纪律

### 2.1 无孤儿 Goroutine 铁律（Structured Concurrency）
框架与业务模块内启动的每一个 Goroutine 必须具备**明确的所有者、可感知的取消通道（`ctx.Done()`）与可等待的退出屏障（`sync.WaitGroup` / `errgroup.Group`）**：
- `core` 与 `kit` 内部严禁在未追踪退出的前提下执行裸 `go func()`；
- 多子任务并发聚合（如 `/readyz` 并行探活、批量下游查询）统一使用 `errgroup.WithContext(ctx)` 并显式调用 `g.SetLimit(n)` 限制最大并发度；
- 所有 Channel 遵循**发送方负责关闭**的单一所有权规则，并通过单向通道签名（`chan<- T` / `<-chan T`）在编译期约束方向。

### 2.2 状态共享与锁设计原则
- **启动期写、运行期只读（Immutable After Build）**：`routeRegistry`、`bindPlan`、`validatePlan`、`EndpointMeta` 在 `NewApp()` 完成后冻结为只读结构，请求热路径**完全无锁读取**。
- **原子变量优于互斥锁**：就绪标志（`atomic.Bool`）、在途计数（`atomic.Int64`）与限流热路径优先使用 `sync/atomic`；涉及多字段不变量保护时缩小临界区，严禁在持有 `sync.Mutex` 时执行任何网络/磁盘 I/O。
- **竞态零容忍**：所有单元与内存集成测试默认使用 `go test -race ./...` 运行，核心组件单元测试接入 `go.uber.org/goleak` 校验退出后零 Goroutine 泄漏。

---

## 3. 性能工程与内存布局规范

遵循“先测量再优化（Profile Before Optimizing）”与“降分配优先于微调 CPU”的方法论。

### 3.1 热路径内存优化策略
1. **结构字段对齐（`fieldalignment`）**：对高频创建的 `core.Context`、`bindPlan`、`fieldBinder` 与 `core.Error` 按字段大小降序排列，最小化结构体 Padding 与 L1 缓存行占用。
2. **避免切片底层数组泄漏与反复扩容**：已知元素数量时预先 `make([]T, 0, n)`；截取大缓冲子切片后如需长期持有，必须 `bytes.Clone` / `slices.Clone` 释放原大底层数组。
3. **字符串与 `[]byte` 边界一致**：I/O 与序列化编码全链路保持 `[]byte`，拼接循环统一使用 `strings.Builder` / `bytes.Buffer` 并预 `Grow()`，避免热路径 `string([]byte)` 反复转换。
4. **缓冲池上限保护**：`sync.Pool` 仅回收容量 `<= 64KB` 的 `bytes.Buffer`，超过阈值的偶发大对象交给 GC 回收，杜绝大对象长期霸占 P 级缓存。
5. **非必要不引入 `unsafe`**：仅当 `pprof` 与 `benchstat` 证明某核心热路径（如 `bindPlan` 偏移写入）性能提升超过 10% 且配有完备 `-race` 与单元测试覆盖时才允许使用，并附带清晰注释说明不变量与基准数据。

### 3.2 容器运行时与 GC 调优指引
- **容器内存上限感知**：企业部署模板默认配置 `GOMEMLIMIT` 为容器 Memory Limit 的 `80%–85%`（结合 `automemlimit` 或 K8s Downward API），配合合理的 `GOGC` 避免流量峰值触发容器 OOMKill。
- **HTTP 出站连接池默认规范**：`kit` 提供的默认出站 `http.Client` 显式定制 `http.Transport`（`MaxIdleConns: 256`、`MaxIdleConnsPerHost: 64`、`IdleConnTimeout: 90s`、`TLSHandshakeTimeout: 5s`），彻底规避标准库 `MaxIdleConnsPerHost` 默认仅为 `2` 导致的高并发短连接风暴。

### 3.3 自动化基准与 CI 回归门禁
- 所有性能基准采用 Go 1.24+ `for b.Loop()` 写法，单次基准只测一个隔离单元，避免跨函数污染。
- 优化流程严格执行：
  1. 基线测量：`go test -bench=BenchmarkCore -benchmem -count=6 ./core/... > /tmp/base.txt`
  2. 单点改动并记录原因注释
  3. 复测对比：`benchstat /tmp/base.txt /tmp/new.txt`
- CI 在涉及 `core/` 的 PR 中自动对比主干基线，单次退化超过 `10%` 或无故新增热路径堆分配即阻断合并。

### 3.4 Phase 1 实测基线与预算偏差记录（2026-12-09）

`core/bench_test.go` 三条基准 `-count=6` 中位数（Apple M 系列、Go 1.27、`-race` 关闭）：

| 基准 | 实测（中位数） | spec §4 预算 | 结论 |
|---|---|---|---|
| BenchmarkStaticRoute（GET /ping，端点流水线） | 172.6 ns / 144 B / **3 allocs** | <800 ns / ≤3 allocs | ✅ 达标 |
| BenchmarkBindRoute（path+query+header+JSON 全绑定） | 679 ns / 1187 B / 13 allocs | <2.5 µs / ≤8 allocs | ✅ 时延达标；allocs 超预算 |
| BenchmarkMiddlewareChain（全链：mux→AccessLog→RequestID→鉴权→限流→绑定→JSON 响应） | 2174 ns / 2459 B / 26 allocs | <5 µs / ≤15 allocs | ✅ 时延达标；allocs 超预算 |

**偏差根因（pprof alloc_objects 证据）**：超出的分配均为「语义必需特性 × 标准库实现地板」，
非框架自身浪费——

1. `DisallowUnknownFields` 严格 JSON 解码必须走 `encoding/json`（v1 兼容 API）；
   Go 1.27 的 v1 shim 无 `Decoder.Reset`，池化不可行（`encoding/json/v2` 虽可用但违背
   「core 仅 Go 1.24+ stdlib」硬规则）→ 每请求 ≈3.5 allocs。
2. 每请求身份传播（`request_id`、`Principal`）共 ≈4–5 次 `context.WithValue` 装箱。
3. `net/url.ParseQuery` ≈2 allocs、响应编码 `SetEscapeHTML(false)`+解码选项
   `JoinOptions` ≈2、`textproto.MIMEHeader.Set`（Content-Type + X-Request-Id）≈1.5、
   `slog.Record` 6 属性溢出内联槽 ≈1。

已完成的框架侧优化（从基线 5/17/35 → 3/13/26）：懒 query 解析（bindPlan `hasQuery`）、
traceparent 直查 map、栈上 `[1]string` 单值源、statusWriter/`bytes.Buffer` 池化、
`LogAttrs` 替代 kv 装箱、header 规范名启动期固化（`fieldBinder.canon`）。
CI 门禁以本节基线为回归阈值（±10% 或新增热路径分配即阻断），预算行按上表实况记录。
