# NOTICE — 许可归属与第三方材料

gGo 自有代码（`core/`、`kit/`、`contrib/*`、`analyzer/`、`cmd/ggo/`、`testkit/`、`examples/`，以及 `docs/`、`evals/`、`scripts/` 中的自有部分）依据仓库根 [LICENSE](LICENSE)（Apache-2.0）许可，Copyright 2026 The gGo Framework Authors。

## 第三方直接依赖（go.work 各模块 go.mod require，保留原许可与归属）

| 模块 | 版本 | 许可 | 归属与来源 |
|---|---|---|---|
| github.com/golang-jwt/jwt/v5 | v5.4.0 | MIT | Copyright (c) 2012 Dave Grijalva; golang-jwt maintainers · https://github.com/golang-jwt/jwt |
| github.com/jackc/pgx/v5 | v5.14.0 | MIT | Copyright (c) 2013-2021 Jack Christensen · https://github.com/jackc/pgx |
| github.com/modelcontextprotocol/go-sdk | v1.9.1 | Apache-2.0 / MIT | Model Context Protocol Go SDK Authors（MIT 向 Apache-2.0 过渡许可）· https://github.com/modelcontextprotocol/go-sdk |
| github.com/nacos-group/nacos-sdk-go/v2 | v2.3.6 | Apache-2.0 | Alibaba / Nacos Authors · https://github.com/nacos-group/nacos-sdk-go |
| github.com/nats-io/nats.go | v1.56.0 | Apache-2.0 | The NATS Authors · https://github.com/nats-io/nats.go |
| github.com/prometheus/client_golang | v1.25.0 | Apache-2.0 | The Prometheus Authors · https://github.com/prometheus/client_golang |
| github.com/redis/go-redis/v9 | v9.24.1 | BSD 2-Clause | Copyright (c) 2013 The github.com/redis/go-redis Authors · https://github.com/redis/go-redis |
| go.opentelemetry.io/otel | v1.48.0 | Apache-2.0 | OpenTelemetry Authors · https://github.com/open-telemetry/opentelemetry-go |
| go.opentelemetry.io/otel/sdk | v1.48.0 | Apache-2.0 | OpenTelemetry Authors · https://github.com/open-telemetry/opentelemetry-go |
| go.opentelemetry.io/otel/trace | v1.48.0 | Apache-2.0 | OpenTelemetry Authors · https://github.com/open-telemetry/opentelemetry-go |
| golang.org/x/crypto | v0.61.0 | BSD 3-Clause | Copyright (c) The Go Authors · https://github.com/golang/crypto |
| golang.org/x/tools | v0.53.0 | BSD 3-Clause | Copyright (c) The Go Authors · https://github.com/golang/tools |
| google.golang.org/grpc | v1.86.0 | Apache-2.0 | gRPC Authors · https://github.com/grpc/grpc-go |
| gopkg.in/yaml.v3 | v3.0.1 | MIT / Apache-2.0 | Canonical Ltd. / go-yaml Authors · https://github.com/go-yaml/yaml |
| modernc.org/sqlite | v1.61.1 | BSD 3-Clause | Copyright (c) 2017 The Sqlite Authors · https://gitlab.com/cznic/sqlite （由 SQLite C 源转译，含 SQLite 原始公有领域声明） |

上述依赖的原许可文本随 Go 模块校验和一并分发，未修改。间接依赖的原许可以其各自仓库为准。

## 上游材料（按需拉取，不随仓库提交）

- `examples/ruoyi/ui/` 上游若依前端（RuoYi-Vue v3.9.2，MIT 许可）已不再直接提交在仓库内，改为通过 `scripts/fetch-ruoyi-ui.sh` 按需拉取；本仓库对上游响应状态码等行为的刻意偏离已在代码注释与文档中声明。

权属与维护主体核验记录见 docs/roadmap-2027.md「决策 1 已裁决」（2026-12-13）与 docs/acceptance/06-security.md。
