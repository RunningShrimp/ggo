# 贡献指南（CONTRIBUTING）

感谢关注 gGo Framework。向本仓库提交的任何贡献，均视为依据仓库根 [LICENSE](LICENSE)（Apache-2.0）条款以 inbound=outbound 方式许可。

## 分层与依赖方向（必须遵守）

- `core/` 微内核：仅允许 Go 1.24+ 标准库，零第三方运行时依赖。
- `kit/*`：仅可依赖 `core/` 与标准库，包间零耦合。
- `testkit/`、`analyzer/`、`cmd/ggo/` 属 harness 层，不得进入 `core/` 运行时路径。
- 业务代码（examples/ 等）在 kit 之上，依赖方向单向向下。

## 本地门禁（提交前全绿）

```sh
go build ./...
go test -race -count=1 ./...
go vet ./...
test -z "$(gofmt -l . | grep -v -e testdata -e '.gomodcache')"
go run ./cmd/ggo check --mode=audit --format=json   # 须 passed=true 且 total=0
```

改动 `core/` 热路径时另跑：`go test -bench=. -benchmem -count=6 ./core/...`，不得劣化 [bench_test.go](core/bench_test.go) 中的预算注释口径。

## 规则与约定

- 带校验的构造器使用 functional options 并返回 `error`（GGO 规则与 docs/core-api-spec.md）。
- 禁止 `func init()` 与包级可变依赖（模块内测试文件可用行注释 `ggo:allow GGO003` 豁免并留痕）。
- 每个 HTTP 端点必须显式声明鉴权策略（`Public`/`RequireAuth`/`RequirePerm`）。
- 错误遵循单一处理：要么 `%w` 包装上抛，要么在边界日志一次，不得两者都做。
- 提交信息用祈使句，一个主题一个提交；行为变更必须附回归测试。

## 报告缺陷

开 issue 时附：最小复现命令、实际输出、期望行为、`go version` 与 commit SHA。安全问题请勿公开披露，先私下联系维护者。
