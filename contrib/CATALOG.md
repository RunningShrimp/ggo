# gGo 适配器目录

每行首列相对于 `github.com/RunningShrimp/ggo/contrib/`，也是 `ggo add <模块> --dry-run` 的输入。CLI 测试逐项核对嵌入的装配清单（共 **15** 个适配器，24 模块工作区）。维护者列指仓内负责的模块范围。

- **Core-Maintained** 随框架同步验证 SPI 契约、独立构建、版本及漏洞扫描。
- **Enterprise-Interop** 在相同要求上增加发布前的真实服务互通。

共享契约测试集 `testkit/spitest` 现已覆盖 `TestAuthenticator`、`TestLocker`、`TestLimiter`/`TestLimiterRefill`、`TestTxManager`、`TestConfigSource`/`TestConfigSourceWatch`、`TestRegistryDiscovery`、`TestBroker` 与 `TestComponentLifecycle`。

| 模块 | 实现端口 | 上游依赖 | 支持级别 | 契约测试 | Podman 集成记录 | 维护者 |
|---|---|---|---|---|---|---|
| `transport/connect` | httpx 挂载 | connectrpc.com/connect | Core-Maintained | ComponentLifecycle（含挂载后的 httpx.Server） | 本地同端口实测 | gGo 项目维护者 |
| `transport/grpc` | Transport | grpc-go | Core-Maintained | ComponentLifecycle | 本地健康 RPC | gGo 项目维护者 |
| `data/pgx` | TxManager | pgx/v5 | Core-Maintained | TxManager | 单元与契约测试已通过；本轮未连接真实 PostgreSQL 实例 | gGo 项目维护者 |
| `obs/otel` | TraceExtractor | OpenTelemetry | Core-Maintained | ComponentLifecycle | Nacos/JVM 链路通过 | gGo 项目维护者 |
| `obs/prom` | Metrics | client_golang | Core-Maintained | `Metrics` / `Middleware` 单元测试 | 本地采集测试 | gGo 项目维护者 |
| `config/yaml` | ConfigSource（含可选 `NewK8sSource` 原子卷监听） | YAML v3 / fsnotify | Core-Maintained | ConfigSource / ConfigSourceWatch | 本地文件与原子卷轮转测试 | gGo 项目维护者 |
| `auth/oidc` | Authenticator | JWT / JWKS | Core-Maintained | `TestAuthenticator` TCK / ComponentLifecycle | 本地 OIDC 验证 | gGo 项目维护者 |
| `openapi` | EndpointMeta 导出 | core | Core-Maintained | OpenAPI 3.1 schema 契约测试 | 本地契约测试 | gGo 项目维护者 |
| `resilience/redis` | Limiter / Locker | go-redis | Core-Maintained | Limiter / `TestLocker` TCK 与租约测试 | Redis 7 通过 | gGo 项目维护者 |
| `config/nacos` | ConfigSource | nacos-sdk-go/v2 | Enterprise-Interop | ConfigSource | Nacos 2.4.3 通过 | gGo 项目维护者 |
| `registry/nacos` | Registry / Discovery | nacos-sdk-go/v2 | Enterprise-Interop | RegistryDiscovery | Spring Cloud Alibaba 通过 | gGo 项目维护者 |
| `registry/etcd` | Registry / Discovery | etcd client/v3 | Enterprise-Interop | RegistryDiscovery | etcd 3.7.5 租约恢复通过 | gGo 项目维护者 |
| `resilience/sentinel` | Limiter | sentinel-golang | Enterprise-Interop | Limiter | Nacos + JVM 实测 HTTP 429、gRPC ResourceExhausted 及非法规则回滚通过 | gGo 项目维护者 |
| `broker/nats` | Publisher / Subscriber | nats.go | Enterprise-Interop | Broker | NATS 2.10 JetStream 通过 | gGo 项目维护者 |
| `broker/kafka` | Publisher / Subscriber | franz-go | Enterprise-Interop | Broker | Kafka 3.9.1 通过 | gGo 项目维护者 |
