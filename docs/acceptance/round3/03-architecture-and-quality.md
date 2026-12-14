# 03 · 架构与工程质量（R3 阶段 2）

## 硬门禁（本候选全新执行）

| # | 命令 | rc | 结果 |
|---|---|---|---|
| 1 | `go build ./...` | 0 | 静默通过 |
| 2 | `go vet ./...` | 0 | 静默通过 |
| 3 | `test -z "$(gofmt -l . \| grep -v -e testdata -e .gomodcache)"` | 0 | 无输出 |
| 4 | `go test -race -count=1 ./...` | 0 | **16 ok / 0 FAIL**（2 包 [no test files]） |
| 5 | `go run ./cmd/ggo check --mode=audit --format=json` | 0 | `passed=true, violations=[], total=0` |

原始输出：`evidence/r3-stage2-gates-quick.txt`、`evidence/r3-stage2-slow.txt`。

内环补充：`ggo check --mode=diff` 亦为 `passed=true,total=0`（不替代 audit）。

## 依赖边界（AGENTS.md 三条）

| 检查 | 命令 | rc |
|---|---|---|
| core 零第三方 | comm 排除自身后的非 stdlib 依赖 | 0（空） |
| kit 仅 core+stdlib | 同上，允许 core/kit | 0（空） |
| harness 不泄漏进 core | `go list -deps ./core/...` 无 testkit/analyzer/cmd | 0（空） |

## 八项原则逐条

| 原则 | 判定 | 证据 / 未验证部分 |
|---|---|---|
| 1. core 零第三方运行时依赖 | **PASS** | 边界命令退出 0；`go.mod` 仅 x/crypto、x/tools、modernc/sqlite，且不在 core 依赖集内 |
| 2. kit 仅依赖 stdlib+core | **PASS** | 边界命令退出 0 |
| 3. 禁止 init / 包级可变依赖 | **PASS（机械+豁免留痕）** | GGO003 已扩展到模块内 `_test.go`；唯一豁免 `kit/data/data_test.go:94` 的 `ggo:allow`（测试桩注册 SQL 驱动），audit total=0 |
| 4. 带校验构造器用 functional options 并返回 error | **PASS（抽样）** | `kit/data.NewDB`/`NewTxManager`：`TestNewDBValidation`、`TestNewTxManagerRequiresDB` 覆盖非法输入 error 路径且本轮通过。V-1 无机械校验，**全量未证** |
| 5. 所有端点显式鉴权策略 | **PASS** | GGO004，audit total=0 |
| 6. 错误单一处理（wrap 和 log 二选一） | **PASS** | GGO002，audit total=0 |
| 7. 热路径零反射、绑定计划启动期编译 | **PASS（推定+基准支持）** | core 的 reflect 仅在 binder/schema/validator（设计上为启动期/绑定期）；StaticRoute 3 allocs、BindRoute 11 allocs 且六样本方差小，无运行期反射放大迹象。V-2 无机械校验，**未证** |
| 8. 资源有界 + 安全默认 | **PASS（抽样）** | MaxBody 中间件、限流器、连接池上限在测试中被断言；D-SEC-02 后 ruoyi 密钥缺省 fail-closed（`TestRuoYiJWTSecretPolicy` 通过）。无生产暴露面证据 |

## 覆盖率

`go test -count=1 -cover ./core/...` → **89.4%**（≥85% 门禁达标；年度目标 ≥90% 差 0.6pp，维持 R1/R2 状态）。

## 结论

工程门禁与分层：**PASS**。八项原则中 6 项有机械证据，2 项（V-1、V-2）仍属人工评审/抽样，不得声称「全部机械验证」。
