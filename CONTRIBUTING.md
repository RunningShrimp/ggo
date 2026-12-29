# 贡献指南（CONTRIBUTING）

感谢关注 gGo Framework。向本仓库提交的任何贡献，均视为依据仓库根 [LICENSE](LICENSE)（Apache-2.0）条款以 inbound=outbound 方式许可。

## 分层与依赖方向（必须遵守）

- `core/` 微内核：仅允许 Go 1.26+ 标准库，零第三方运行时依赖。
- `kit/*`：可依赖标准库、`core/` 和同一 kit 的子包。
- `testkit/`、`analyzer/`、`cmd/ggo/` 属 harness 层，不得进入 `core/` 运行时路径。
- 业务代码（examples/ 等）在 kit 之上，依赖方向单向向下。

## 本地门禁（提交前全绿）

运行 `bash scripts/ci_local.sh`，覆盖构建、格式、vet、竞态测试、全量审计、依赖边界和供应链扫描。各命令见 [AGENTS.md](AGENTS.md)。

改动 `core/httpx/` 热路径时另跑：`cd core && go test -run=^$ -bench=. -benchmem -count=6 ./httpx/...`，不得劣化 [bench_test.go](core/httpx/bench_test.go) 中的预算注释口径。

## 规则与约定

**每一行代码都是负担。** 评审时说明新增代码保障的行为、可复用的现有实现和可以同时删除的旧路径。保留独立的契约样本、回归测试与必要的设计理由。

- 带校验的构造器使用 functional options 并返回 `error`（GGO 规则与 docs/core-api-spec.md）。
- 禁止 `func init()` 与包级可变依赖（全仓生产代码现为 0 处 `// ggo:allow`；仅测试桩可用行注释 `ggo:allow GGO003` 豁免并留痕，当前仅 `kit/data/data_test.go:31`）。
- 每个 HTTP 端点必须显式声明鉴权策略（`Public`/`RequireAuth`/`RequirePerm`）。
- 错误遵循单一处理：要么 `%w` 包装上抛，要么在边界日志一次，不得两者都做。
- 提交信息用祈使句，一个主题一个提交；行为变更必须附回归测试。

## 报告缺陷

开 issue 时附：最小复现命令、实际输出、期望行为、`go version` 与 commit SHA。安全问题请勿公开披露，先私下联系维护者。
