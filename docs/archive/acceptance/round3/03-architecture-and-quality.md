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
| 4. 带校验构造器用 functional options 并返回 error | **PASS（机械+抽样）** | GGO008 覆盖导出且返回 `error` 的 `New*` 构造器（audit total=0；ruoyi `NewStore`/`NewAuthService` 已迁移）。机械判定将“带校验”限定为返回 `error` 的导出 `New*`，无 `error` 结果的构造器不在规则范围（AGENTS.md V-1）。`kit/data.NewDB`/`NewTxManager` 非法输入 error 路径仍由测试覆盖 |
| 5. 所有端点显式鉴权策略 | **PASS** | GGO004，audit total=0 |
| 6. 错误单一处理（wrap 和 log 二选一） | **PASS** | GGO002，audit total=0 |
| 7. 热路径零反射、绑定计划启动期编译 | **PASS（机械+基准支持）** | GGO009 覆盖 `core/` 请求热路径与运行时闭包中的 `reflect` API 调用（audit total=0）；规则运行中发现并修复 `makeRequiredCheck` 默认分支热路径 `ft.Kind()` 反射。唯一登记残余为 Map required 的 `reflect.NewAt`/`v.Len()`（`ggo:allow GGO009`，U-P507-2）。StaticRoute 3 allocs、BindRoute 11 allocs 且六样本方差小。规则为启发式，不覆盖经 helper 间接到达的反射 |
| 8. 资源有界 + 安全默认 | **PASS（抽样）** | MaxBody 中间件、限流器、连接池上限在测试中被断言；D-SEC-02 后 ruoyi 密钥缺省 fail-closed（`TestRuoYiJWTSecretPolicy` 通过）。无生产暴露面证据 |

## 覆盖率

`go test -count=1 -cover ./core/...` → **89.4%**（≥85% 门禁达标；年度目标 ≥90% 差 0.6pp，维持 R1/R2 状态）。

## 结论

工程门禁与分层：**PASS**。八项原则均已有机械证据（V-1/V-2 由 GGO008/GGO009 覆盖；GGO008 将“带校验”限定为返回 error 的导出 `New*`，GGO009 为热路径反射启发式，边界见 AGENTS.md 验证缺口表）。
