# gGo 适配器目录

每行首列相对于 `github.com/RunningShrimp/ggo/contrib/`，也是 `ggo add <模块> --dry-run` 的输入。CLI 测试逐项核对嵌入的装配清单。维护者列指仓内负责的模块范围。

- **Core-Maintained** 随框架同步验证 SPI 契约、独立构建、版本及漏洞扫描。
- **Enterprise-Interop** 在相同要求上增加发布前的真实服务互通。
- **Experimental** 通过对应契约和独立模块测试，次版本可调整接口。

| 模块 | 实现端口 | 上游依赖 | 支持级别 | 契约测试 | Podman 集成记录 | 维护者 |
|---|---|---|---|---|---|---|
| `transport/connect` | httpx 挂载 | connectrpc.com/connect | Core-Maintained | ComponentLifecycle（含挂载后的 httpx.Server） | 本地同端口实测 | gGo 项目维护者 |
| `transport/grpc` | Transport | grpc-go | Core-Maintained | ComponentLifecycle | 本地健康 RPC | gGo 项目维护者 |
| `data/pgx` | TxManager | pgx/v5 | Core-Maintained | TxManager | 单元与契约测试已通过；本轮未连接真实 PostgreSQL 实例 | gGo 项目维护者 |
| `obs/otel` | TraceExtractor | OpenTelemetry | Core-Maintained | ComponentLifecycle | Nacos/JVM 链路通过 | gGo 项目维护者 |
| `obs/prom` | Metrics | client_golang | Core-Maintained | ComponentLifecycle | 本地采集测试 | gGo 项目维护者 |
| `config/yaml` | ConfigSource | YAML v3 | Core-Maintained | ConfigSource | 本地文件测试 | gGo 项目维护者 |
| `config/k8s` | ConfigSource | fsnotify | Core-Maintained | ConfigSource | 本地原子卷轮转 | gGo 项目维护者 |
| `auth/oidc` | Authenticator | JWT / JWKS | Core-Maintained | ComponentLifecycle | 本地 OIDC 验证 | gGo 项目维护者 |
| `openapi` | EndpointMeta 导出 | core | Core-Maintained | ComponentLifecycle | 本地契约测试 | gGo 项目维护者 |
| `resilience/redis` | Limiter / Locker | go-redis | Core-Maintained | Limiter / Locker 契约与租约测试 | Redis 7 通过 | gGo 项目维护者 |
| `config/nacos` | ConfigSource | nacos-sdk-go/v2 | Enterprise-Interop | ConfigSource | Nacos 2.4.3 通过 | gGo 项目维护者 |
| `registry/nacos` | Registry / Discovery | nacos-sdk-go/v2 | Enterprise-Interop | RegistryDiscovery | Spring Cloud Alibaba 通过 | gGo 项目维护者 |
| `registry/etcd` | Registry / Discovery | etcd client/v3 | Enterprise-Interop | RegistryDiscovery | etcd 3.7.5 租约恢复通过 | gGo 项目维护者 |
| `resilience/sentinel` | Limiter | sentinel-golang | Enterprise-Interop | Limiter | Nacos + JVM 实测 HTTP 429、gRPC ResourceExhausted 及非法规则回滚通过 | gGo 项目维护者 |
| `broker/nats` | Publisher / Subscriber | nats.go | Enterprise-Interop | Broker | NATS 2.10 JetStream 通过 | gGo 项目维护者 |
| `broker/kafka` | Publisher / Subscriber | franz-go | Enterprise-Interop | Broker | Kafka 3.9.1 通过 | gGo 项目维护者 |
| `broker/watermill` | Publisher / Subscriber | Watermill、watermill-sql | Experimental | Broker | GoChannel 与 SQL 模拟测试 | gGo 项目维护者 |
| `config/koanf` | ConfigSource | koanf/v2 | Experimental | ConfigSource | 本地 provider 测试 | gGo 项目维护者 |
| `defaults` | host.Suite | OTel、Prometheus、OIDC | Experimental | ComponentLifecycle、组合根集成测试 | 本地装配 | gGo 项目维护者 |
| `flags/openfeature` | FlagEvaluator | open-feature/go-sdk | Experimental | ComponentLifecycle | 本地 provider 生命周期与评估测试 | gGo 项目维护者 |
| `mcp` | 运行时 MCP / A2A | modelcontextprotocol/go-sdk | Experimental | HTTP/MCP 鉴权与权限对等测试 | 本地 loopback 端到端测试 | gGo 项目维护者 |
| `ai` | GenAI 观测 / SSE | OpenTelemetry | Experimental | Token 指标与 SSE 取消级联测试 | 本地流式取消测试 | gGo 项目维护者 |
