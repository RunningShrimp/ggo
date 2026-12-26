# 03 · 架构与质量门禁（R2 阶段 2）

## 硬门禁五命令（候选树全量，新鲜输出）

| 命令 | 结果 | 证据 |
|---|---|---|
| `go build ./...` | BUILD-OK | evidence/r2-stage2-gates-quick.txt |
| `go vet ./...` | VET-OK（rc=0） | 同上 |
| gofmt 格式检查 | clean（`gofmt -l` 过滤后为空） | 同上 |
| `go test -race -count=1 ./...` | **16 ok / 0 FAIL / 2 包无测试文件，rc=0** | evidence/r2-stage2-race-full.txt |
| `go run ./cmd/ggo check --mode=audit --format=json` | **passed=true，total=0**（/tmp/r2-audit.json） | 同上 |

## 依赖方向三规则（AGENTS.md When 章节）

| 规则 | 结果 |
|---|---|
| DEP1 core 零第三方运行时依赖 | OK |
| DEP2 kit 仅依赖 core+stdlib | OK |
| DEP3 harness 不漏入 core 运行时路径 | OK |

## 契约与诊断测试（架构行为抽查）

- `TestDiagnosticContract`（诊断七组、退出码 0/1/2）在业务三轮套件内 3×3 通过（见 04）。
- analyzer GGO001–GGO007 由 audit total=0 覆盖；GGO003 扩展（模块内 _test.go + ggo:allow 豁免）由 TestRules 夹具与全仓 audit 双重覆盖（P6-08/H024 已收口）。

## 与 R1 差异

- R1 同口径 16 ok / 0 FAIL；R2 候选含 P7-01（D-SEC-02 fail-closed）、P7-02（X-07 v2 任务集与计量）新增/改动，复跑全部通过。
- audit 规则集自 R1 起新增 GGO003 测试文件作用域，R2 为裁决后口径的首次全量验收复跑，total=0 维持。
