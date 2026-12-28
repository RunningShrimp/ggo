# gGo

gGo 是一个基于 `net/http` 的模块化 Go Web 与微服务框架（当前版本：`v1.6.0`，多模块 `go.work` 工作区，共 **31** 个独立模块）。

写一个接口时，你在路由上显式声明访问策略（`httpx.Public`、`httpx.RequireAuth` 或 `httpx.RequirePerm`），在 Go 结构体上通过标签声明绑定来源与校验规则。`core/` 仅依赖 Go 标准库（零第三方依赖、零 `unsafe`），启动期编译绑定与校验计划，热路径保持无反射执行。

## 多模块工作区布局（`go.work`）

仓库通过 [go.work](go.work) 组织为 31 个单向隔离的 Go 模块（Go `1.26.0` minimum / `1.27.5` toolchain）：

- **核心层（仅标准库）**：[core/](core/) — 拆分为四个子包：`core/contract`（错误语义与身份主体）、`core/spi`（纯标准库端口接口）、`core/host`（6 阶段生命周期与健康探针编排）、`core/httpx`（安全绑定、校验、中间件、SSE/`Mount` 与路由引擎）。
- **轻量工具层（仅依赖 `core` + 标准库）**：[kit/](kit/) — `kit/config`、`kit/auth`、`kit/client`、`kit/data`、`kit/defaults`、`kit/obs`、`kit/outbox`、`kit/resilience`、`kit/jobs`。
- **生态适配器（22 个独立模块，按需引入，完整矩阵见 [contrib/CATALOG.md](contrib/CATALOG.md)）**：
  - [contrib/config/yaml](contrib/config/yaml/)、[contrib/config/k8s](contrib/config/k8s/)、[contrib/config/koanf](contrib/config/koanf/)、[contrib/config/nacos](contrib/config/nacos/)
  - [contrib/auth/oidc](contrib/auth/oidc/)、[contrib/flags/openfeature](contrib/flags/openfeature/)
  - [contrib/obs/otel](contrib/obs/otel/)、[contrib/obs/prom](contrib/obs/prom/)、[contrib/ai](contrib/ai/)
  - [contrib/openapi](contrib/openapi/)、[contrib/mcp](contrib/mcp/)、[contrib/defaults](contrib/defaults/)
  - [contrib/registry/etcd](contrib/registry/etcd/)、[contrib/registry/nacos](contrib/registry/nacos/)
  - [contrib/data/pgx](contrib/data/pgx/)
  - [contrib/broker/kafka](contrib/broker/kafka/)、[contrib/broker/nats](contrib/broker/nats/)、[contrib/broker/watermill](contrib/broker/watermill/)
  - [contrib/resilience/redis](contrib/resilience/redis/)、[contrib/resilience/sentinel](contrib/resilience/sentinel/)
  - [contrib/transport/connect](contrib/transport/connect/)、[contrib/transport/grpc](contrib/transport/grpc/)
- **工具链与测试（位于运行时依赖链之外）**：[analyzer/](analyzer/)（`GGO001`–`GGO014` 静态规则）、[cmd/ggo/](cmd/ggo/)（CLI、本地开发编排与官方 MCP SDK 服务）、[testkit/](testkit/)（内存 HTTP 测试客户端与 `testkit/spitest` 契约 TCK）。
- **根模块与示例**：`.`（工作区根模块）、[examples/](examples/)、[examples/interop-nacos-java](examples/interop-nacos-java/)、[examples/recipes](examples/recipes/)。

## 快速开始

在独立模块中消费核心能力时，按需引入对应子模块（`core` 零第三方依赖，可单独验证 `GOWORK=off go list -C core -m all`）：

```sh
git clone https://github.com/RunningShrimp/ggo.git
cd ggo
```

启动[订单垂直切片示例](examples/order/)：

```sh
cd examples && go run ./order
```

服务监听 `127.0.0.1:8080`，数据保存在内存中。另开一个终端以 Alice 的身份创建订单：

```sh
curl -i http://127.0.0.1:8080/v1/orders \
  -H 'Content-Type: application/json' \
  -H 'X-Demo-User: alice' \
  -H 'X-Demo-Perms: order:create' \
  -d '{"sku":"sku-pen","quantity":2}'
```

成功返回 `201 Created`。换成 Bob 查询 Alice 的订单（按实际返回的 `id` 替换）：

```sh
curl -i http://127.0.0.1:8080/v1/orders/ord-000001 \
  -H 'X-Demo-User: bob'
```

Bob 通过了路由层的 `httpx.RequireAuth()`，随后在 [examples/order/service.go](examples/order/service.go) 中被行级归属校验拦截，返回 `403 Forbidden`（错误码 `ORDER_NOT_OWNED`）。

> 示例直接信任 `X-Demo-*` 请求头，仅供本地演示。生产环境请通过 `httpx.WithAuthVerifier` 接入 [kit/auth](kit/auth/)（API Key）或 [contrib/auth/oidc](contrib/auth/oidc/)（JWT / JWKS / OIDC）。

## 使用 `core/host` + `core/httpx` 编写服务

路由注册在 [examples/order/module.go](examples/order/module.go) 中声明显式鉴权策略；服务启动由 `core/host` 统一编排：

```go
package main

import (
	"context"
	"log/slog"
	"os"

	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/httpx"
)

type helloReq struct {
	Name string `json:"name" validate:"required,max=64"`
}

type helloResp struct {
	Message string `json:"message"`
}

func hello(_ context.Context, req helloReq) (helloResp, error) {
	return helloResp{Message: "你好，" + req.Name}, nil
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	srv, err := httpx.New(
		httpx.WithName("greeter"),
		httpx.WithAddr("127.0.0.1:8081"),
		httpx.WithLogger(logger),
	)
	if err != nil {
		logger.Error("init server", "err", err)
		os.Exit(1)
	}
	httpx.Post(srv, "/hello", hello, httpx.Public())
	if err := srv.Build(); err != nil {
		logger.Error("build server", "err", err)
		os.Exit(1)
	}
	h, err := host.New(host.WithLogger(logger), host.WithTransports(srv))
	if err != nil {
		logger.Error("init host", "err", err)
		os.Exit(1)
	}
	if err := h.Run(context.Background()); err != nil {
		logger.Error("host exited", "err", err)
		os.Exit(1)
	}
}
```

OpenAPI 3.1.0 文档默认不随 `core/httpx` 启用；需要对外暴露时，通过独立模块 [contrib/openapi](contrib/openapi/) 构造处理器，并显式传给 `httpx.WithDocsEnabled(true)` 与 `httpx.WithDocsHandler(...)`。

## 能力划分：`kit/*` vs `contrib/*`

`kit/*` 仅依赖 `core` 与标准库，不含外部协议或重型 SDK；需要第三方生态能力时按需引入独立的 `contrib/*` 模块：

| 能力域 | `kit/*`（仅 `core` + stdlib） | `contrib/*`（独立模块） |
| --- | --- | --- |
| 配置与特性 | [kit/config](kit/config/)（多层合并、JSON、Env、`secretfile`、递归脱敏、`Dynamic[T].OnChange`） | [contrib/config/yaml](contrib/config/yaml/)、[contrib/config/k8s](contrib/config/k8s/)、[contrib/config/koanf](contrib/config/koanf/)、[contrib/config/nacos](contrib/config/nacos/)、[contrib/flags/openfeature](contrib/flags/openfeature/) |
| 鉴权 | [kit/auth](kit/auth/)（恒时比对 `APIKeyVerifier`、原子轮换） | [contrib/auth/oidc](contrib/auth/oidc/)（JWT / JWKS / OIDC） |
| 观测与 AI | [kit/obs](kit/obs/)（`slog` 结构化日志、脱敏、`TraceBuffer`、`AdminServer`、pprof 开关） | [contrib/obs/otel](contrib/obs/otel/)（OpenTelemetry）、[contrib/obs/prom](contrib/obs/prom/)（Prometheus）、[contrib/ai](contrib/ai/)（GenAI 观测 / SSE） |
| 数据与一致性 | [kit/data](kit/data/)（`database/sql` 连接池、事务、`Savepoint`、`sqltx`）、[kit/outbox](kit/outbox/)（事务 Outbox/Inbox/Relay） | [contrib/data/pgx](contrib/data/pgx/)（PostgreSQL `pgxpool`） |
| 韧性与客户端 | [kit/resilience](kit/resilience/)（分片本地限流、熔断器、重试、幂等中间件）、[kit/client](kit/client/)（`Selector` P2C/WRR、泳道、W3C Baggage 传播） | [contrib/resilience/redis](contrib/resilience/redis/)（Redis `Limiter`/`Locker`）、[contrib/resilience/sentinel](contrib/resilience/sentinel/)（Sentinel 限流） |
| 异步任务 / 消息 | [kit/jobs](kit/jobs/)（进程内有界重试 `Pool`） | [contrib/broker/kafka](contrib/broker/kafka/)、[contrib/broker/nats](contrib/broker/nats/)（Core/JetStream）、[contrib/broker/watermill](contrib/broker/watermill/) |
| 传输 / 注册 / 装配 / 契约 | `core/httpx`（`net/http`、SSE、`Mount`）、[kit/defaults](kit/defaults/)（`EnterpriseSuite`） | [contrib/transport/connect](contrib/transport/connect/)、[contrib/transport/grpc](contrib/transport/grpc/)、[contrib/registry/etcd](contrib/registry/etcd/)、[contrib/registry/nacos](contrib/registry/nacos/)、[contrib/openapi](contrib/openapi/)、[contrib/mcp](contrib/mcp/)、[contrib/defaults](contrib/defaults/) |

## 示例项目

- **基础垂直切片**：[examples/order](examples/order/)（内存订单服务）与 [examples/orderkit](examples/orderkit/)（接入 `kit/*` 组件）。
- **Clean Arch 单体→微服务双装配**：同一份 [examples/internal/modules/order](examples/internal/modules/order/) 领域与应用层代码，分别装配为单体 [examples/cmd/monolith](examples/cmd/monolith/)（进程内定价 + SQLite + HTTP）与微服务 [examples/cmd/order-svc](examples/cmd/order-svc/)（远程 HTTP 定价 + 熔断 + gRPC + OTel）。
- **RuoYi 后台演示**：[examples/ruoyi](examples/ruoyi/)（SQLite + RBAC + 安全回归）。后端启动须显式传 `--demo`（生产通过 `--jwt-secret` / `RUOYI_JWT_SECRET` 注入密钥）：
  ```sh
  cd examples/ruoyi && go run . --demo -addr :8080
  ```
  上游前端已移出仓库，需通过 [scripts/fetch-ruoyi-ui.sh](scripts/fetch-ruoyi-ui.sh) 并提供固定 `RUOYI_UI_SHA256` 校验和拉取（默认 fail-closed）。
- **Nacos / Java 互通测试驱动**：[examples/interop-nacos-java](examples/interop-nacos-java/)（默认跑本地协议模拟演练；真实 Nacos Server + JVM Spring Cloud Alibaba 实测见[发布清单](docs/sdd/v1.0-rc-release-checklist.md)）。

## `cmd/ggo` 命令行与 MCP

在 `cmd/ggo` 模块下运行（或先 `go build ./cmd/ggo`）：

| 命令 | 用途 |
| --- | --- |
| `ggo dev [status\|down]` | 基于 rootless Podman 编排本地依赖与 Aspire OTLP 面板（`--config=ggo.dev.yaml`） |
| `ggo new <app>` | 生成多模块就绪的 Clean Arch 工程骨架 |
| `ggo add <contrib>` | 将 [contrib/CATALOG.md](contrib/CATALOG.md) 中的适配器接入目标项目（`--root=DIR`、`--dry-run`） |
| `ggo gen adapter <port> <name>` | 生成符合 `spi` 契约与 `spitest` 测试框架的独立适配器骨架 |
| `ggo gen module <name>` | 生成垂直切片模块（`domain`/`app`/`contract`/`adapter`） |
| `ggo check [--mode=diff\|audit] [--workspace] [--format=json]` | 运行 `analyzer` 静态门禁（`GGO001`–`GGO014`，支持 `--workspace` 工作区与 `--config=ggo.json`） |
| `ggo map [--workspace] [--module=...] [--format=json\|md]` | 基于 AST/Types 提取路由、鉴权与依赖图（可选 `--workspace`、`--snapshot`） |
| `ggo docs [--out=...] [--otel-weaver] [--weaver-check]` | 输出 `openapi.json`、分层 `llms.txt` 与可选 OTel Weaver 遥测注册表 |
| `ggo sdk gen --lang go\|java\|ts --spec FILE --out DIR` | 封装 `oapi-codegen` / `openapi-generator` 生成客户端 SDK |
| `ggo delta --kind=openapi\|proto\|asyncapi --old FILE --new FILE` | 双向 OpenAPI 3.1.0、Proto 与 AsyncAPI 契约 diff |
| `ggo baseline prune` | 清除失效的 `.ggo-baseline.json` 条目 |
| `ggo mcp --root .` | 通过官方 `modelcontextprotocol/go-sdk` 启动 stdio MCP 服务（含 `ggo_trace_inspect`、`ggo_smoke_call`） |

## 开发与本地门禁

设计原则是**每一行代码都是负担**。在仓库根目录运行本地全量 CI（遍历全部 31 个模块执行 `gofmt`、`go build`、`go vet`、`golangci-lint` v2、`go test -race -count=1`、`ggo check --mode=audit`、三条依赖边界、`core/` 零 `unsafe` 与 `scripts/check_vuln.sh`）：

```sh
bash scripts/ci_local.sh
```

也可按需使用 [Makefile](Makefile) 目标：`make build`、`make vet`、`make lint`、`make test-race`、`make audit`、`make check`。改动 `core/httpx/` 热路径时运行基准测试：

```sh
cd core && go test -run=^$ -bench=. -benchmem -count=6 ./httpx/...
```

## 参考文档

- [v1.6.0 对抗性深度审查报告](docs/architecture-review-v1.6.0.md)
- [contrib 适配器目录与支持级别矩阵](contrib/CATALOG.md)
- [v1.0 → v2.0 演进路线图与企业级/微服务规划](docs/roadmap-v1-to-v2.md)
- [SDD v2 Stage 0–3 详细设计](docs/sdd/v2/README.md)
- [SDD 规格体系与发布清单](docs/sdd/README.md)（含[架构宪法](docs/sdd/constitution.md)与 [v1.0-rc 发布清单](docs/sdd/v1.0-rc-release-checklist.md)）
- [架构与设计决策](docs/architecture.md) 与 [Core / Kit API 规范](docs/core-api-spec.md)
- [Harness、静态分析与 MCP](docs/harness-and-boundaries.md)
- [贡献指南](CONTRIBUTING.md) 与 [变更记录](CHANGELOG.md)
