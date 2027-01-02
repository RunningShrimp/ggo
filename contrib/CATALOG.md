# gGo 适配器目录

每行首列相对于 `github.com/RunningShrimp/ggo/contrib/`，也是 `ggo add <模块> --dry-run` 的输入。仓内现将 **13** 个适配器收敛为 **3** 个 Go 模块（`contrib`、`contrib/obs`、`contrib/nacos`）：

- `openapi` 已下沉至零第三方依赖的 `kit/openapi`（`github.com/RunningShrimp/ggo/kit/openapi`）。
- `resilience/sentinel` 已退役删除（限流统一使用 `resilience/redis` 或 `kit` 内存限流）。
- `config/nacos` 与 `registry/nacos` 已迁入 `contrib/nacos` 模块下的 `nacos/config` 与 `nacos/registry`。

支持级别定义：

- **Core-Maintained** 随框架同步验证 SPI 契约、独立构建、版本及漏洞扫描。
- **Enterprise-Interop** 在相同要求上增加发布前的真实服务互通。标准 CI 中 `examples/interop-nacos-java` 运行协议模拟契约测试，真实 JVM / Nacos 容器联调通过 `bash scripts/interop_nacos_java.sh`（`-tags=interop_live`）单独执行。

共享契约测试集 `testkit/spitest` 现已覆盖 `TestAuthenticator`、`TestLocker`、`TestLimiter`/`TestLimiterRefill`、`TestTxManager`、`TestConfigSource`/`TestConfigSourceWatch`、`TestRegistryDiscovery`、`TestBroker` 与 `TestComponentLifecycle`。

| 模块路径 | Go 模块 | 实现端口 | 上游依赖 | 支持级别 | 契约测试 | Podman 集成记录 | 维护者 |
|---|---|---|---|---|---|---|---|
| `transport/connect` | `contrib` | httpx 挂载 | connectrpc.com/connect | Core-Maintained | ComponentLifecycle（含挂载后的 httpx.Server） | 本地同端口实测 | gGo 项目维护者 |
| `transport/grpc` | `contrib` | Transport | grpc-go | Core-Maintained | ComponentLifecycle | 本地健康 RPC | gGo 项目维护者 |
| `data/pgx` | `contrib` | TxManager | pgx/v5 | Core-Maintained | TxManager | 单元与契约测试已通过；本轮未连接真实 PostgreSQL 实例 | gGo 项目维护者 |
| `config/yaml` | `contrib` | ConfigSource（含可选 `NewK8sSource` 原子卷监听） | YAML v3 / fsnotify | Core-Maintained | ConfigSource / ConfigSourceWatch | 本地文件与原子卷轮转测试 | gGo 项目维护者 |
| `auth/oidc` | `contrib` | Authenticator | JWT / JWKS | Core-Maintained | `TestAuthenticator` TCK / ComponentLifecycle | 本地 OIDC 验证 | gGo 项目维护者 |
| `resilience/redis` | `contrib` | Limiter / Locker | go-redis | Core-Maintained | Limiter / `TestLocker` TCK 与租约测试 | Redis 7 通过 | gGo 项目维护者 |
| `registry/etcd` | `contrib` | Registry / Discovery | etcd client/v3 | Enterprise-Interop | RegistryDiscovery | etcd 3.7.5 租约恢复通过 | gGo 项目维护者 |
| `broker/nats` | `contrib` | Publisher / Subscriber | nats.go | Enterprise-Interop | Broker | NATS 2.10 JetStream 通过 | gGo 项目维护者 |
| `broker/kafka` | `contrib` | Publisher / Subscriber | franz-go | Enterprise-Interop | Broker | Kafka 3.9.1 通过 | gGo 项目维护者 |
| `obs/otel` | `contrib/obs` | TraceExtractor | OpenTelemetry | Core-Maintained | ComponentLifecycle | Nacos/JVM 链路通过 | gGo 项目维护者 |
| `obs/prom` | `contrib/obs` | Metrics | client_golang | Core-Maintained | `Metrics` / `Middleware` 单元测试 | 本地采集测试 | gGo 项目维护者 |
| `nacos/config` | `contrib/nacos` | ConfigSource | nacos-sdk-go/v2 | Enterprise-Interop | ConfigSource | Nacos 2.4.3 通过 | gGo 项目维护者 |
| `nacos/registry` | `contrib/nacos` | Registry / Discovery | nacos-sdk-go/v2 | Enterprise-Interop | RegistryDiscovery | Spring Cloud Alibaba 通过 | gGo 项目维护者 |
