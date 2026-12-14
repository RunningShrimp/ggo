# 03 · 架构与工程质量验收（阶段 2）

- 全部命令为本验收会话新鲜执行（2026-12-14 00:36–00:41），原始输出见 evidence/。
- 注意：本阶段在 X-02 评测批跑并行期间执行——功能测试判定不受 CPU 争用影响（通过/失败是确定性的）；**基准与压测类测量已推迟到干净窗口**（见 05）。

## 2.1 硬门禁五条（CI 口径）

| 命令 | 结果 | 证据 |
|---|---|---|
| `go build ./...` | BUILD-OK rc=0 | evidence/stage2-gates（00-进度索引命令） |
| `go test -race -count=1 ./...` | **16 ok / 0 FAIL / 2 包无测试文件，rc=0** | evidence/stage2-race-full.txt |
| `go vet ./...` | VET-OK rc=0 | 同上会话输出 |
| gofmt（豁免 testdata/.gomodcache） | FMT-CLEAN（无输出） | 同上 |
| `go run ./cmd/ggo check --mode=audit --format=json` | **passed=true, total=0**，rc=0 | /tmp/acc-audit.json（复核脚本输出 True 0） |

## 2.2 依赖边界三条（AGENTS.md）

| 检查 | 结果 |
|---|---|
| DEP1 core 仅 stdlib+core | **OK** |
| DEP2 kit 仅 stdlib+core+kit | **OK** |
| DEP3 harness 不入 core 依赖 | **OK** |

## 2.3 覆盖率

`go test -count=1 -cover ./core/...` → **core 89.4%**（evidence/stage2-coverage.txt）。判定：每次变更 ≥85% 达标；年度 ≥90% 目标未达（89.4%），不构成本轮 FAIL（口径见 roadmap-2027 指标），登记跟踪。

## 2.4 八项架构原则独立判定

| # | 原则 | 判定 | 证据 |
|---|---|---|---|
| 1 | core 零第三方运行时依赖 | **PASS** | DEP1-OK（fresh）+ go.mod require 仅 examples 侧 modernc.org/sqlite |
| 2 | kit 仅依赖 stdlib+core | **PASS** | DEP2-OK（fresh） |
| 3 | 禁 init/包级可变依赖 | **PASS（含已裁决豁免机制）** | audit total=0 含 GGO003 扩展到 _test.go；唯一豁免 kit/data/data_test.go:94 `// ggo:allow GGO003`（测试桩 SQL 驱动，裁决留痕 AGENTS.md V-3 行）；package main 形态不在规则范围（登记为范围边界，非违规） |
| 4 | 带校验构造器 functional options 返回 error | **PASS（9/9 已迁移）** | P5-07 TestAPIMigration（analyzer+cmd/ggo+core 三树测试在 2.1 全量套件内通过）； kits 九构造器签名 `New*(opts...)`；注意 V-1 无独立 analyzer 规则 → 该原则的机器校验=迁移测试而非全量静态门禁，登记为已知验证缺口（AGENTS.md 验证缺口表 V-1 原样保留） |
| 5 | 端点显式鉴权策略 | **PASS** | audit GGO004 total=0 + TestStrictAuthRejectsUnsetEndpoints ok |
| 6 | 错误单一处理 | **PASS** | audit GGO002 total=0 + TestDiagnosticContract（建议含 %w/RequirePerm 互换断言） |
| 7 | 热路径零反射 | **PASS（残余 1 处已登记）** | core/validator.go required 闭包去反射（Slice/Ptr/Interface 直读内存字）；唯一残余 Map 分支 reflect.NewAt（U-P507-2 已登记）；启动期编译 bindPlan 设计 + 6 样本基准（干净窗口复测，见 05） |
| 8 | 全链路资源有界、安全默认 | **PASS（本地口径）** | MaxBody/超时/队列满非阻塞/熔断限流测试在全量套件通过；strict auth 默认开启；真实负载/长稳 → UNKNOWN（无环境，见 05/09） |

## 2.5 判定说明

- audit 通过 ≠ 八项原则全过：原则 1/2 由依赖检查独立证明、原则 3/5/6 由 audit 证明、原则 4 由迁移测试证明（静态规则缺位）、原则 7 由代码审查+基准证明、原则 8 本地证明 + 生产口径 UNKNOWN。
- 工程质量结论：**本地可执行项全部 PASS**；测量类（基准/压测/长稳）待干净窗口与真实环境。