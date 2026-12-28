# NOTICE — 许可归属与第三方材料

gGo 自有代码（`core/`、`kit/`、`contrib/*`、`analyzer/`、`cmd/ggo/`、`testkit/`、`examples/`，以及 `docs/`、`evals/`、`scripts/` 中的自有部分）依据仓库根 [LICENSE](LICENSE)（Apache-2.0）许可，Copyright 2026 The gGo Framework Authors。

## 第三方直接依赖（go.work 各模块 go.mod require，保留原许可与归属）

| 模块 | 版本 | 许可 | 归属与来源 |
|---|---|---|---|
| connectrpc.com/connect | v1.21.1 | Apache-2.0 | Connect Authors · https://github.com/connectrpc/connect-go |
| github.com/DATA-DOG/go-sqlmock | v1.5.2 | BSD 3-Clause | Copyright (c) 2013-2019, DATA-DOG team · https://github.com/DATA-DOG/go-sqlmock |
| github.com/ThreeDotsLabs/watermill | v1.5.3 | MIT | Copyright (c) 2019 Three Dots Labs · https://github.com/ThreeDotsLabs/watermill |
| github.com/ThreeDotsLabs/watermill-sql/v4 | v4.1.5 | MIT | Copyright (c) 2019 Three Dots Labs · https://github.com/ThreeDotsLabs/watermill-sql |
| github.com/alibaba/sentinel-golang | v1.0.4 | Apache-2.0 | Alibaba / Sentinel Authors · https://github.com/alibaba/sentinel-golang |
| github.com/fsnotify/fsnotify | v1.10.1 | BSD 3-Clause | Copyright (c) 2012 The Go Authors & fsnotify Authors · https://github.com/fsnotify/fsnotify |
| github.com/golang-jwt/jwt/v5 | v5.4.0 | MIT | Copyright (c) 2012 Dave Grijalva; golang-jwt maintainers · https://github.com/golang-jwt/jwt |
| github.com/jackc/pgx/v5 | v5.14.0 | MIT | Copyright (c) 2013-2021 Jack Christensen · https://github.com/jackc/pgx |
| github.com/knadh/koanf/maps | v0.1.2 | MIT | Copyright (c) 2019, Kailash Nadh · https://github.com/knadh/koanf |
| github.com/knadh/koanf/parsers/json | v1.0.1 | MIT | Copyright (c) 2019, Kailash Nadh · https://github.com/knadh/koanf |
| github.com/knadh/koanf/providers/file | v1.2.1 | MIT | Copyright (c) 2019, Kailash Nadh · https://github.com/knadh/koanf |
| github.com/knadh/koanf/v2 | v2.4.1 | MIT | Copyright (c) 2019, Kailash Nadh · https://github.com/knadh/koanf |
| github.com/modelcontextprotocol/go-sdk | v1.9.1 | Apache-2.0 / MIT | Model Context Protocol Go SDK Authors（MIT 向 Apache-2.0 过渡许可）· https://github.com/modelcontextprotocol/go-sdk |
| github.com/nacos-group/nacos-sdk-go/v2 | v2.3.6 | Apache-2.0 | Alibaba / Nacos Authors · https://github.com/nacos-group/nacos-sdk-go |
| github.com/nats-io/nats.go | v1.56.0 | Apache-2.0 | The NATS Authors · https://github.com/nats-io/nats.go |
| github.com/open-feature/go-sdk | v1.20.1 | Apache-2.0 | OpenFeature Authors · https://github.com/open-feature/go-sdk |
| github.com/prometheus/client_golang | v1.25.0 | Apache-2.0 | The Prometheus Authors · https://github.com/prometheus/client_golang |
| github.com/redis/go-redis/v9 | v9.24.1 | BSD 2-Clause | Copyright (c) 2013 The github.com/redis/go-redis Authors · https://github.com/redis/go-redis |
| github.com/restatedev/sdk-go | v1.2.1 | MIT | Copyright (c) 2024 Restate Software, Inc., Restate GmbH · https://github.com/restatedev/sdk-go |
| github.com/riverqueue/river | v0.51.3 | MPL-2.0 | River Authors（仅 `examples/recipes`）· https://github.com/riverqueue/river |
| github.com/riverqueue/river/riverdriver/riverpgxv5 | v0.51.3 | MPL-2.0 | River Authors（仅 `examples/recipes`）· https://github.com/riverqueue/river |
| github.com/twmb/franz-go | v1.22.5 | BSD 3-Clause | Copyright (c) 2020 Travis Bischel · https://github.com/twmb/franz-go |
| github.com/twmb/franz-go/pkg/kadm | v1.18.0 | BSD 3-Clause | Copyright (c) 2020 Travis Bischel · https://github.com/twmb/franz-go |
| github.com/twmb/franz-go/pkg/kfake | v0.0.0-20261223045904-d440928ec96b | BSD 3-Clause | Copyright (c) 2020 Travis Bischel · https://github.com/twmb/franz-go |
| go.etcd.io/etcd/api/v3 | v3.7.5 | Apache-2.0 | etcd Authors · https://github.com/etcd-io/etcd |
| go.etcd.io/etcd/client/v3 | v3.7.5 | Apache-2.0 | etcd Authors · https://github.com/etcd-io/etcd |
| go.opentelemetry.io/otel | v1.48.0 | Apache-2.0 | OpenTelemetry Authors · https://github.com/open-telemetry/opentelemetry-go |
| go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp | v1.48.0 | Apache-2.0 | OpenTelemetry Authors · https://github.com/open-telemetry/opentelemetry-go |
| go.opentelemetry.io/otel/metric | v1.48.0 | Apache-2.0 | OpenTelemetry Authors · https://github.com/open-telemetry/opentelemetry-go |
| go.opentelemetry.io/otel/sdk | v1.48.0 | Apache-2.0 | OpenTelemetry Authors · https://github.com/open-telemetry/opentelemetry-go |
| go.opentelemetry.io/otel/sdk/metric | v1.48.0 | Apache-2.0 | OpenTelemetry Authors · https://github.com/open-telemetry/opentelemetry-go |
| go.opentelemetry.io/otel/trace | v1.48.0 | Apache-2.0 | OpenTelemetry Authors · https://github.com/open-telemetry/opentelemetry-go |
| go.temporal.io/api | v1.64.4 | MIT | Copyright (c) 2025 Temporal Technologies Inc. · https://github.com/temporalio/api-go |
| go.temporal.io/sdk | v1.53.0 | MIT | Copyright (c) 2020 Temporal Technologies Inc. · https://github.com/temporalio/sdk-go |
| go.uber.org/goleak | v1.3.0 | MIT | Copyright (c) 2018 Uber Technologies, Inc. · https://github.com/uber-go/goleak |
| go.yaml.in/yaml/v3 | v3.0.6 | MIT / Apache-2.0 | YAML Authors · https://github.com/yaml/go-yaml |
| golang.org/x/crypto | v0.61.0 | BSD 3-Clause | Copyright (c) The Go Authors · https://github.com/golang/crypto |
| golang.org/x/mod | v0.43.0 | BSD 3-Clause | Copyright (c) The Go Authors · https://github.com/golang/mod |
| golang.org/x/tools | v0.53.0 | BSD 3-Clause | Copyright (c) The Go Authors · https://github.com/golang/tools |
| google.golang.org/grpc | v1.86.0 | Apache-2.0 | gRPC Authors · https://github.com/grpc/grpc-go |
| google.golang.org/protobuf | v1.36.12 | BSD 3-Clause | Copyright (c) 2018 The Go Authors · https://github.com/protocolbuffers/protobuf-go |
| gopkg.in/yaml.v3 | v3.0.1 | MIT / Apache-2.0 | Canonical Ltd. / go-yaml Authors · https://github.com/go-yaml/yaml |
| modernc.org/sqlite | v1.61.1 | BSD 3-Clause | Copyright (c) 2017 The Sqlite Authors · https://gitlab.com/cznic/sqlite （由 SQLite C 源转译，含 SQLite 原始公有领域声明） |

上述依赖的原许可文本随 Go 模块校验和一并分发，未修改。间接依赖的原许可以其各自仓库为准。

## 上游材料（按需拉取，不随仓库提交）

- `examples/ruoyi/ui/` 上游若依前端（RuoYi-Vue v3.9.2，MIT 许可）已不再直接提交在仓库内，改为通过 `scripts/fetch-ruoyi-ui.sh` 按需拉取；本仓库对上游响应状态码等行为的刻意偏离已在代码注释与文档中声明。

权属与维护主体核验记录见 docs/archive/pre-v0.5-planning/roadmap-2027.md「决策 1 已裁决」（2026-12-13）与 docs/acceptance/06-security.md。
