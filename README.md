# gGo

gGo 是一个基于 `net/http` 的 Go Web 框架。写一个接口时，你在路由上声明谁能访问，在 Go 结构体上写清楚参数和校验规则。gGo 据此解析请求、校验参数，并生成 OpenAPI 3.1 文档。

[核心包](core/) 只依赖 Go 标准库。已有的 HTTP 服务可以用 `app.Handler()` 接入 gGo，也可以用 `core.Raw` 把现有的 `http.Handler` 挂到 gGo 路由上。

## 快速开始

在自己的 Go 模块中安装 gGo。

```sh
go get github.com/RunningShrimp/ggo@v0.4.0
```

需要为不同端点选择不同的认证方式时，参见[多种凭证共用一个 App](docs/core-api-spec.md#多种凭证共用一个-app)。

运行订单示例时，先克隆 [RunningShrimp/ggo](https://github.com/RunningShrimp/ggo)。

```sh
git clone https://github.com/RunningShrimp/ggo.git
cd ggo
```

本仓库需要 [Go 1.26.0 或更高版本](go.mod)。先在仓库根目录启动[订单示例](examples/order/)，再用 `curl` 发送请求。

```sh
go run ./examples/order
```

服务监听 `127.0.0.1:8080`。示例把订单保存在内存里，重启后会清空，无需安装数据库。

另开一个终端，以 Alice 的身份买两支笔。

```sh
curl -i http://127.0.0.1:8080/v1/orders \
  -H 'Content-Type: application/json' \
  -H 'X-Demo-User: alice' \
  -H 'X-Demo-Perms: order:create' \
  -d '{"sku":"sku-pen","quantity":2}'
```

创建成功会返回 `201 Created`。刚启动服务时，第一笔订单的响应体如下。

```json
{"id":"ord-000001","sku":"sku-pen","quantity":2,"status":"pending","amount_yen":300}
```

换成 Bob，试着查询 Alice 的订单。如果你已经创建了多笔订单，记得换成上一步返回的 `id`。

```sh
curl -i http://127.0.0.1:8080/v1/orders/ord-000001 \
  -H 'X-Demo-User: bob'
```

这次会收到 `403 Forbidden`，响应里的 `error.code` 是 `ORDER_NOT_OWNED`。把 `bob` 改回 `alice`，就能读到这笔订单。

> 示例直接信任客户端传来的 `X-Demo-*` 请求头，仅供本地演示。实际服务请用 `core.WithAuthVerifier` 接入自己的身份校验器，或使用 [kit/auth](kit/auth/) 提供的 JWT、API Key 校验器。

## 为什么 Bob 登录后还是看不到订单？

先看 [module.go](examples/order/module.go) 里的两条路由。这里省略了接口说明。

```go
v1 := r.Group("/v1")
core.Post(v1, "/orders", m.create, core.RequirePerm("order:create"), core.StatusCode(201))
core.Get(v1, "/orders/{id}", m.get, core.RequireAuth())
```

创建订单需要 `order:create` 权限，查询订单只要求登录。Bob 通过了路由的身份检查，接下来 [service.go](examples/order/service.go) 里的 `canAccess` 还要核对订单归属。同一租户内，只有下单人和持有 `order:admin` 权限的用户才能查看这笔订单。示例用 `X-Demo-Tenant` 区分租户，未传时使用空租户。

公开接口也要写明 `core.Public()`。默认情况下，如果某条路由缺少访问策略，或服务有受保护的路由却没有配置身份校验器，`core.NewApp` 会返回错误。

## 请求参数怎么校验？

请求字段定义在 [contract.go](examples/order/contract.go) 里。

```go
type CreateOrderReq struct {
	SKU      string `json:"sku" validate:"required,min=1,max=64"`
	Quantity int    `json:"quantity" validate:"required,min=1,max=1000"`
}
```

把下单请求里的 `quantity` 改成 `1001`，gGo 会在调用 `m.create` 前返回 `400 Bad Request`。服务运行时，打开 [OpenAPI 文档](http://127.0.0.1:8080/docs/openapi.json) 就能看到同一个上限。[接口清单](http://127.0.0.1:8080/docs) 还列出了每条路由的访问策略和源码位置。

## 写一个自己的接口

一个业务模块只需实现 `Name()` 和 `Routes(*core.Router)`。在 [main.go](examples/order/main.go) 里，订单服务通过 `core.WithModules` 注册模块，再用 `app.Run` 启动服务。

<details>
<summary>展开完整示例，写一个公开的问候接口</summary>

在仓库根目录新建 `hello/main.go`，填入下面的代码。示例使用 8081 端口，可以和订单服务一起运行。

```go
package main

import (
	"context"
	"log"

	"github.com/RunningShrimp/ggo/core"
)

type greeter struct{}

type helloReq struct {
	Name string `json:"name" validate:"required,max=64"`
}

type helloResp struct {
	Message string `json:"message"`
}

func (greeter) Name() string { return "greeter" }

func (greeter) Routes(r *core.Router) {
	core.Post(r, "/hello", hello, core.Public())
}

func hello(_ *core.Context, req *helloReq) (*helloResp, error) {
	return &helloResp{Message: "你好，" + req.Name}, nil
}

func main() {
	app, err := core.NewApp(core.WithAddr("127.0.0.1:8081"), core.WithModules(greeter{}))
	if err != nil {
		log.Fatal(err)
	}
	if err := app.Run(context.Background()); err != nil {
		log.Fatal(err)
	}
}
```

在仓库根目录执行 `go run ./hello`，然后另开一个终端发送请求。

```sh
curl -sS http://127.0.0.1:8081/hello \
  -H 'Content-Type: application/json' \
  -d '{"name":"小林"}'
```

服务会返回 `{"message":"你好，小林"}`。

</details>

## 测试接口

[订单测试](examples/order/order_test.go) 用 [testkit](testkit/) 在内存里发送 HTTP 请求。测试里用 `AsUser("alice", "order:create")` 指定用户和权限，无需启动服务或手写请求头。

```sh
go test -v ./examples/order
```

## 按需选用 kit

| 包 | 用途 |
| --- | --- |
| [config](kit/config/) | 从配置文件、环境变量和密钥文件读取配置 |
| [auth](kit/auth/) | 校验 JWT 和 API Key，缓存 JWKS 公钥 |
| [data](kit/data/) | 管理数据库连接池、事务和保存点 |
| [jobs](kit/jobs/) | 在后台处理任务，限制队列长度和并发数 |
| [obs](kit/obs/) | 记录带请求 ID 的结构化日志，导出 Prometheus 指标 |
| [resilience](kit/resilience/) | 限制并发和请求速率，设置熔断与重试策略 |

[orderkit](examples/orderkit/main.go) 展示了如何把 JWT 校验、限流和后台任务接入订单服务。想看数据库读写和权限管理，可以从 [若依示例](examples/ruoyi/) 入手，它使用 SQLite 存储数据。

## 参与开发

设计原则是**每一行代码都是负担**。参见[架构与取舍](docs/architecture.md)和[基于 v0.4.0 的工程审查](docs/architecture-review-v0.4.md)，后者列出了单体、微服务、Nacos 和自有 SDK 的接入边界。

在仓库根目录运行以下命令。当前 [CI](.github/workflows/ci.yml) 使用 Go 1.27。

```sh
go build ./...
go test -race -count=1 ./...
go vet ./...
test -z "$(gofmt -l . | grep -v -e testdata -e '.gomodcache')"
go run ./cmd/ggo check --mode=audit --format=json
bash scripts/check_vuln.sh
```

`ggo check` 会检查跨模块导入、重复处理错误、遗漏鉴权策略等问题。开发时可以用 `go run ./cmd/ggo check --mode=diff --format=json` 只检查相对 `HEAD` 有改动的文件。全部九条规则见 [analyzer/rules.go](analyzer/rules.go)。

改动 `core/` 的请求处理热路径时，再运行基准测试。

```sh
go test -bench=. -benchmem -count=6 ./core/...
```

要让 MCP 客户端查看项目结构、检查路由权限、分析改动或运行测试，可将客户端的工作目录设为仓库根目录，通过标准输入输出启动服务。

```sh
go run ./cmd/ggo mcp --root .
```

## 参考文档

- [架构与设计决策](docs/architecture.md) 和 [详细设计](docs/design/)
- [Core 与 Kit API 规范](docs/core-api-spec.md)
- [测试、静态分析和 MCP 工具](docs/harness-and-boundaries.md)
- [开发路线图](docs/roadmap.md)
- [贡献指南](CONTRIBUTING.md) 和 [变更记录](CHANGELOG.md)
