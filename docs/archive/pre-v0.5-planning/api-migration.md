# API 迁移报告（P5-07 · 决策 3）

状态：已完成。迁移前冻结快照见 docs/api-freeze.md（§3 构造器清单、§5 映射草案）；本文为迁移后事实报告。日期 2026-12-13，执行者 lead。

## 1. V-1 构造器迁移：cfg 结构 → functional options（九个，全部落盘）

| 包 | 旧签名（迁移前） | 新签名 | Option 构造器 |
|---|---|---|---|
| kit/jobs | NewWorker(cfg WorkerConfig) | NewWorker(opts ...WorkerOption) | WithConcurrency / WithQueueSize / WithDrainTimeout |
| kit/auth | NewAPIKeyVerifier(cfg APIKeyConfig) | NewAPIKeyVerifier(opts ...APIKeyOption) | WithHeader / WithUsers / WithDigests |
| kit/auth | NewJWTVerifier(cfg JWTConfig) | NewJWTVerifier(opts ...JWTOption) | WithAlgorithms / WithHMACSecret / WithKeyProvider / WithIssuer / WithAudience / WithClockSkew / WithRoleClaim / WithPermClaim |
| kit/auth | NewJWKSVerifier(ctx, cfg JWKSConfig) | NewJWKSVerifier(ctx, opts ...JWKSOption) | WithURL / WithRefreshInterval / WithHTTPClient（ctx 参数保留：构造期 Fail-Fast 拉取需要） |
| kit/data | NewTxManager(cfg TxConfig) | NewTxManager(opts ...TxManagerOption) | WithDB / WithCommitTimeout |
| kit/data | NewDB(cfg DBConfig) | NewDB(opts ...DBOption) | WithDriver / WithDSN / WithMaxOpenConns / WithMaxIdleConns / WithConnMaxLifetime / WithConnMaxIdleTime / WithPingTimeout |
| kit/obs | NewLogger(cfg ObsConfig) | NewLogger(opts ...LoggerOption) | WithServiceName / WithEnv / WithLevel / WithWriter / WithNow |
| kit/obs | NewAdminServer(cfg AdminConfig) | NewAdminServer(opts ...AdminOption) | WithAddr / WithCheckers / WithRegistry / WithLogger / WithPprofEnabled（bool 入参，内部置指针字段） |
| kit/resilience | NewCircuitBreaker(cfg BreakerConfig) | NewCircuitBreaker(opts ...BreakerOption) | WithName / WithFailureThreshold / WithOpenTimeout / WithProbeLimit / WithProbeSuccesses / WithIsFailure |

不变量：校验顺序、默认值回退、错误消息原文逐一保留（docs/api-freeze.md §3 记录的原文即现行为）。obs.NewLogger 不迁移（无 cfg）；core.NewApp 本就是 options 形态，作为目标范式参照。Option 定义按包落 kit/<pkg>/options.go（jobs 在 jobs.go 同文件）。

## 2. V-2 校验闭包去反射（core/validator.go makeRequiredCheck）

- Slice：reflect.NewAt(ft,p).Elem().Len()>0 改 (*sliceHeader)(p).Len > 0（sliceHeader 与 reflect.SliceHeader 同布局，core/validator.go:281 区）。
- Ptr：改 *(*unsafe.Pointer)(p) != nil（单字非零）。
- Interface：改类型字非 nil（typed-nil 判 nil，与 reflect.IsNil 语义一致）。
- Map：保留 reflect.NewAt（validator.go:241，唯一残余——map 无稳定无反射判空方案，行注释已登记）。
- 直测：core/validator_required_test.go TestRequiredCheckKinds 19 格（slice/map/ptr/iface 含 typed-nil、time、标量）。

## 3. 仓内调用方迁移（编译器证明）

- kit/jobs：jobs_test.go 4 处。
- examples/orderkit：main.go 两处（NewLogger、NewJWTVerifier）。
- examples/ruoyi：auth.go（NewJWTVerifier）、db.go（NewDB）、operlog.go 与 logininfor.go（NewWorker）、tx_panic_test.go（NewTxManager）。
- kit/data 内部（data_test.go）、kit/auth/auth_test.go 10 处、kit/obs/obs_test.go、kit/resilience/resilience_test.go、testkit 装配。
- 迁移率 100% 的机械证明：TestAPIMigration 引用全部新构造器与 Option 类型，验收命令编译 ./core/... ./kit/... ./examples/... 三棵树，任何残留旧签名调用点都会使整条命令编译失败。

## 4. TestAPIMigration（examples/apimigration/api_migration_test.go）

- A 签名节：九构造器 variadic、末参为对应 Option 切片、JWKS 首参 context.Context。
- B 无效配置节：十条构造期失败用例，错误原文精确断言（jobs 2 / data 2 / auth 4 / obs 1 / resilience 1）。
- C HTTP 校验节：payloadReq 三字段（slice/ptr/map）全 required——全缺 400×3、空值 400×2、全有效 200；kind=invalid_argument，消息 request validation failed。
- D 行为不变节：obs 缺省 Env 走 JSON handler 且 env 属性回退 prod。

## 5. 性能对照（独立报告；验收命令 scripts/check_perf.py）

结论先行：本机当前负载下 ns/op 中位数不可判定；分配指标无变化；迁移对三个基准的每操作代码路径无可达影响。复测留独立项（见 §7）。

同机（Apple M4）背靠背成对实验三轮（git stash 还原 HEAD 基线二进制 vs 迁移后二进制，-count=6）：

| 实验 | 顺序 | BindRoute ns 比 | MiddlewareChain ns 比 | StaticRoute ns 比 | B/op 中位 | check_perf 判定 |
|---|---|---|---|---|---|---|
| 1 | 基线(午后存档) vs 迁移 | 1.2197 | 0.8124 | 0.9310 | 1188/2460→2461/144 | FAIL |
| 2 | 基线先 | 1.2757 | 1.1887 | 0.8811 | 1188/2461→2460.5/144 | FAIL |
| 3 | 迁移先 | 1.2262 | 0.7069 | 3.1378 | 1188→1187.5/2461→2460.5/144 | FAIL |

不可判定证据：

- 同一代码（HEAD 6c0bd96，零改动）三轮基线中位数漂移：BindRoute 1631.5 → 2435.5 → 6075.5 ns（3.7 倍），StaticRoute 335.6 → 464.4 → 723.6 ns。
- MiddlewareChain ns 比 三轮分别 -19% / +19% / -29%，符号翻转，无方向一致性。
- allocs/op 全部实验两侧完全一致（3 / 13 / 26）；B/op 中位差异仅 ±1 字节且两方向都出现（2460→2461 与 2461→2460.5、1188→1187.5），为分配尺寸类抖动而非真实分配变化。
- 负载来源（ps 实测）：Virtualization.VirtualMachine 59% CPU（当日累计 223 分钟）、billion-context 30%、syspolicyd 31%；基线存档（P5-06 20:14）与复测（20:37-20:41）处于不同负载状态。
- 机制分析：三个基准的 payload 均无 validate:"required" 标签（core/bench_test.go:145-157），makeRequiredCheck 闭包每操作不执行；StaticRoute 不走绑定。迁移只改 required 闭包实现与九个构造器（构造期一次性），基准每操作路径无触及点。

P5-06 基线存档（/tmp/p5-06/base.txt）与三轮原始数据（/tmp/p5-07/base2.txt、after2.txt、after3.txt、base3.txt）保留可复算。

## 6. V-3（未迁移，独立项）

GGO003 适用范围（func init / 包级可变全局）需人工裁决测试文件豁免问题（kit/data/data_test.go:93 SQL 桩驱动以 init 注册为合法用法），不在本次机械迁移范围。

## 7. 未解决事项

- U-P507-1：空载机器上重跑 check_perf 对照（命令与基线路径见 §5），确认 ns/op 在可判定环境下无退化。当前证据（分配不变 + 机制分析 + 三轮矛盾矩阵）表明迁移无热路径影响，但不以噪声环境下的 FAIL/伪 PASS 下结论。
- U-P507-2：core/schema.go deriveSchema 对接口类型字段 panic（迁移前既有限制，与本次无关），V-2 Interface 分支当前仅可经直测到达；若未来 schema 支持接口字段，Map 残余 reflect.NewAt 与 Interface 分支一并复核。