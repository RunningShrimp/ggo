# 01 · 环境与基线（R3 阶段 0）

候选：`fafd081b1b3ccf485fd58d1780eceb0aa4b31cbc`，分支 `main`，跟踪树干净（仅未跟踪本目录）。

## 候选推进记录（2026-12-14 21:35，由并行开发产生）

验收期间 main 被另一会话推进一次：`fafd081` → `76b77c743e0145bf547834728724b781b6eb90ff`（`docs: update README quick start, gates, and reference links`）。

- 差异仅 `README.md` +11 行（快速开始补克隆入口、说明模块路径与托管地址不一致、命令表补 `scripts/check_vuln.sh`），**0 个 Go 源文件**。
- 处置：不拼接证据。功能证据（基准、覆盖率、X-04/X-05、业务 96/0/0）仍在 `fafd081` 上取得；新 HEAD 上复跑快速门禁与全量 race + 业务三轮，结果 17 ok / 0 FAIL、96/0/0、build/vet/fmt/audit/vuln 全 0（`evidence/r3-candidate-shift-76b77c7.txt`）。
- 该提交把 D-R3-02（模块不可 `go get`）写进了 README 作为已知限制，属披露而非修复；`verify_release.sh` 仍为 FAIL missing=1。
- 本会话的修复改动（go.mod/AGENTS/ci.yml/scripts）仍为未提交状态，并行会话有提交到同一分支的风险。


## 冻结记录

| 项 | 值 |
|---|---|
| HEAD | fafd081b1b3ccf485fd58d1780eceb0aa4b31cbc |
| 提交时间/作者 | 2026-12-14 19:07:11 +0800 / ggo-agent |
| 提交标题 | docs: X-04/X-05 收口（分布式联调五组×3 全过 + 第三方中间件兼容两组件达标，podman 隔离） |
| 分支/远端 | main → origin/main（git@github.com:RunningShrimp/ggo.git） |
| tag | v0.1.0 |
| 未提交修改 | 0（`git diff` / `git diff --cached` 均空） |
| 未跟踪 | `docs/acceptance/round3/`（本次验收产物） |
| 操作系统 | Darwin 27.2.0 arm64（macOS 27.2.1），Apple M4，10 核，24 GiB |
| Go | 默认 go1.27.3 darwin/arm64；go1.27.5 经 `GOTOOLCHAIN` 可用 |
| 模块 | go.mod `module github.com/ggo-framework/ggo`，`go 1.26.0`，**无 toolchain 指令** |
| go.mod/go.sum 校验 | `go mod verify` → all modules verified |

## 源码清单摘要

```bash
git ls-files -co --exclude-standard -- '*.go' go.mod go.sum | LC_ALL=C sort | xargs shasum -a 256 | shasum -a 256
```

- 文件数：139（`*.go`，含未跟踪）
- 聚合 SHA-256：`b690cb754ad26788ea33a0d326a12fad8312a196191c444132ebb97c95d25ac8`

## 候选制品（A5 锁定）

```bash
GOTOOLCHAIN=go1.27.5 go build -trimpath -o /tmp/ggo-r3-1275 ./cmd/ggo
shasum -a 256 /tmp/ggo-r3-1275
GOTOOLCHAIN=go1.27.5 go version -m /tmp/ggo-r3-1275
```

- SHA-256：`22a17b340c9d91d39d1b6a9d1ac65604f708826b415cee28127e63818dbb6496`
- `go version -m`：go1.27.5，path `github.com/ggo-framework/ggo/cmd/ggo`，mod `v0.1.1-0.20261214110711-fafd081b1b3c+dirty`
- `+dirty` 唯一原因是未跟踪的验收目录，不改变源码。

## 与 R2 的增量

R2 候选 `a499a89` → 本候选 `fafd081`：6 个提交，**全部为 docs/ 与 evidence/ 变更，0 个 Go 源文件**。

```
fafd081 docs: X-04/X-05 收口
a8d75f3 docs: X-04/X-05 窗口开跑
b9691f2 docs: X-PUB 发布收口
465330c docs: 队列登记 X-PUB WAIT 行
64ef418 docs: R2 终裁用户确认回填
ddd4362 docs: R2 独立验收
```

`git diff --stat a499a89..HEAD`：39 文件，+2658/-3，全部在 `docs/` 与 `evidence/`。

因此本轮预期：门禁与行为应与 R2 同值。实测确认为同值（见 03–07），不是抄录。

## 队列快照

- DONE 37 项；WAIT 8 项（P6-06、X-03、X-06、X-08、X-09、X-10、X-11，全部为外部授权/真实环境类）。
- 无 TODO / DOING / BLOCKED 实质行（grep 命中的 3 行是状态图例本身）。
- TODO/FIXME/XXX/HACK 扫描：Go 源码命中 2 处，均在 `analyzer/rules.go` 作为「检测 context.TODO 的规则文本」，非未完成标记。

## 更正上一轮的一个错误

上一轮本会话曾报告「`evals/README.md` 缺失」。该结论错误：当时 glob 范围仅 `docs/**/*.md`，从未检查 `evals/`。实际 `evals/README.md` 存在（另有 PROTOCOL.md、runner.py、summarize.py、tasks.json 等）。本轮 19 份必读文档 **全部存在**。

## 环境缺口

- 无真实生产/预生产环境；podman 容器为单机隔离，非跨节点。
- GitHub Actions 从未执行（账户计费锁），CI 无历史。
