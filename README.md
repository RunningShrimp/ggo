# gGo

Go 企业级 Web 微内核框架：零依赖 core 微内核 + 有界企业套件（kit）+ 自带质量门禁（ggo check）+ MCP 工具集成。Go 1.24+，运行时仅标准库。

> 架构与设计文档见 [`docs/`](docs/)：[`docs/architecture.md`](docs/architecture.md)（架构与 ADR）、[`docs/core-api-spec.md`](docs/core-api-spec.md)（Core/Kit API 规范）、[`docs/harness-and-boundaries.md`](docs/harness-and-boundaries.md)（门禁与 CLI/MCP）、[`docs/design/`](docs/design/)（详细设计）、[`docs/roadmap.md`](docs/roadmap.md)（路线图与 DoD）。

## 特性

- **零第三方运行时依赖**：`core/` 仅用 Go 标准库；`kit/*` 只依赖 `core/` + 标准库。
- **显式鉴权策略**：每个端点必须声明 `Public` / `RequireAuth` / `RequirePerm`，启动期校验。
- **编译期绑定计划**：请求绑定/校验在启动时编译，热路径零反射。
- **结构化错误**：`ErrorKind` → HTTP 状态 → 默认 code 一致映射，单一处理规则。
- **有界资源**：限流（有界 LRU 桶）、熔断、并发闸、作业队列全部构造期校验 + 有界。
- **自带门禁**：`ggo check` 七规则静态分析（GGO001–007），CI 直接可用。

## 快速开始

```go
package main

import (
    "context"

    "github.com/ggo-framework/ggo/core"
)

type helloReq struct{ Name string `json:"name" validate:"required,min=1,max=64"` }
type helloResp struct{ Msg string `json:"msg"` }

type greeter struct{}

func (greeter) Name() string { return "greeter" }
func (greeter) Routes(r *core.Router) {
    core.Post(r, "/v1/hello", func(c *core.Context, req *helloReq) (*helloResp, error) {
        return &helloResp{Msg: "hello " + req.Name}, nil
    }, core.Public())
}

func main() {
    app, _ := core.NewApp(core.WithAddr(":8080"), core.WithModules(greeter{}))
    _ = app.Run(context.Background())
}
```

## 企业套件（kit）

| 包 | 内容 |
|---|---|
| `kit/config` | 文件+环境变量+secretfile 分层配置，`${VAR}` 展开，密钥脱敏 |
| `kit/obs` | slog JSON 日志（service/env/request_id 字段）、Prometheus 文本指标、HTTP 中间件 |
| `kit/resilience` | MaxInFlight 并发闸、令牌桶限流（IP/租户维度）、熔断器、有界重试 |
| `kit/auth` | JWT（算法白名单 + JWKS 缓存防击穿）、API Key（恒时比较） |
| `kit/data` | 透明事务 TxManager（嵌套 savepoint）、连接池有界校验、`sqltx.Executor` |
| `kit/jobs` | 有界内存队列 worker 池、背压 `ErrQueueFull`、优雅排空、DetachContext |

完整生产级组装示例见 [`examples/orderkit/`](examples/orderkit/)（config → obs → auth → jobs → resilience → core.App 全链路）。

## 质量门禁

```bash
# 全量审计（CI 用）
ggo check --mode=audit --format=json

# 只查本次改动（增量，--base 指定对比 ref，缺省 HEAD）
ggo check --mode=diff --format=json
```

七规则（`ggo.yaml` 可按项目调整，`baseline` 键指向豁免清单，缺省 `.ggo-baseline.json`）：

- **GGO001** 跨模块实现导入越过 `internal/modules/<A>/contract` 边界
- **GGO002** 错误双重处理（既 `slog.Error` 又 return 同一错误）
- **GGO003** 业务模块中的 `func init()` 与包级 `*sql.DB`/`*http.Client`/redis 声明
- **GGO004** 端点注册缺显式鉴权策略（`Public`/`RequireAuth`/`RequirePerm`）
- **GGO005** 已有 `ctx context.Context` 参数的函数内调用 `context.Background()/TODO()`
- **GGO006** `&http.Client{}` 无 Timeout、使用 `http.DefaultClient`
- **GGO007** 动态标识符（`r.URL.Path`、`*_id` 变量）流入指标标签位

## MCP 集成

```bash
ggo mcp --root .
```

stdio JSON-RPC 2.0 服务，暴露 `ggo_project_map`（项目地图）、`ggo_endpoint_inspect`（端点清单含鉴权策略）、`ggo_check_diff`（门禁结果）、`ggo_run_behavior_test`（race 测试）四个工具，可直接接入 Claude/DeepSeek 等 MCP 客户端。

## 开发

```bash
go test -race ./...        # 单元 + race
go vet ./...
go test -bench=. -benchmem -count=6 ./core/...   # 基准（CI 有 benchstat 对比）
```

CI（`.github/workflows/ci.yml`）：gofmt → vet → `go test -race` → `ggo check --mode=audit` 自吃狗粮；基准对比见 `bench.yml`。
