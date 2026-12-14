<!-- SuperProject template v0.1.0 -->
# 现有项目阶段 0 探测报告（superproject-discovery）

本报告由 `scripts/init-existing.sh` 对**已存在**的目标目录做确定性、只读探索后机械渲染。它只记录可追溯到文件、命令与日期的事实；探索结论只是事实，不等于用户答案，不得代替四轮问卷或八道 Gate（含 G1.5 / G3.5 / G5.5）的人工确认。

- 目标目录：/Users/rs/Desktop/project/gGo-framework
- 生成时间：2026-12-13T07:22:45Z（UTC）
- 生成方式：确定性探测（不联网、不修改任何已有文件、不写业务代码）
- 合并策略：merge 而非 overwrite；已有同名文件不覆盖

## 一、现状摘要表（bootstrap/SKILL.md 阶段 0）

| 技术栈 | 已有规约 | 已有测试 | 已有门禁 | 上游状态 | 书单模块启用意向 | 待启用的 L 组 | 待启用的 D 组 | 待启用的 P 组 | 待启用的 C 组 | 冲突风险 |
|---|---|---|---|---|---|---|---|---|---|---|
| go.mod: module=github.com/ggo-framework/ggo； | AGENTS.md 存在；docs/ 存在； | UNKNOWN（未发现测试目录或 *.test.* 文件） | 存在 CI 配置（详见第七节；来源: 文件存在性探测；日期: 2026-12-13T07:22:45Z） | upstream/: 不存在；docs/upstream/merge-notes.md: 不存在（UPSTREAM_STATUS: pending） | UNKNOWN（轮 4 逐模块确认） | UNKNOWN（轮 3 架构子领域与部署形态推导） | UNKNOWN（轮 3 详细设计触发项推导） | UNKNOWN（轮 3 产品形态与是否对外发布推导） | UNKNOWN（轮 3 语言与构建命令推导 C-B；是否存量代码推导 C-C） | 已存在规约文件，与模板默认值可能冲突（须 merge，按 7.2 优先级单独询问）；已存在 CI 门禁，与模板 CI 阈值可能冲突（须人工比对）； |

表下声明：本次采用 merge 而非 overwrite，已有同名文件不覆盖；缺项写 `UNKNOWN` 并注明来源与日期。

## 二、目录树（最多 3 层，排除 .git / node_modules / dist / build / .venv / __pycache__ / vendor）

```text
.cover.out
.github
.github/workflows
.github/workflows/bench.yml
.github/workflows/ci.yml
.gitignore
.golangci.yml
.mimosa
.mimosa/hook-state
.mimosa/hook-state/sess_4d76c6e8-e907-4870-a4ba-c6fff23e9e26.continue.json
.mimosa/hook-state/sess_4d76c6e8-e907-4870-a4ba-c6fff23e9e26.json
.mimosa/hook-state/sess_4d76c6e8-e907-4870-a4ba-c6fff23e9e26.mxlicsta-10754-962524fc15.baseline
.mimosa/hook-status
.mimosa/hook-status/sess_4d76c6e8-e907-4870-a4ba-c6fff23e9e26-6a2df60e60.json
.screenshots
.screenshots/.tmp
.v2c
.v2c/plugin_root
AGENTS.md
Makefile
README.md
analyzer
analyzer/analysis.go
analyzer/baseline.go
analyzer/baseline_test.go
analyzer/config.go
analyzer/config_test.go
analyzer/rules.go
analyzer/rules_test.go
analyzer/run.go
analyzer/testdata
analyzer/testdata/src
cmd
cmd/ggo
cmd/ggo/main.go
cmd/ggo/mcp
cmd/ggo/mcp_cmd.go
core
core/app.go
core/app_test.go
core/bench_test.go
core/binder.go
core/binder_extra_test.go
core/context.go
core/context_test.go
core/error.go
core/error_test.go
core/health.go
core/middleware.go
core/router.go
core/router_extra_test.go
core/run_test.go
core/schema.go
core/validator.go
docs
docs/ai-friendly-deep-test.md
docs/architecture.md
docs/core-api-spec.md
docs/design
docs/design/01-core-internals.md
docs/design/02-kit-enterprise-modules.md
docs/design/03-harness-tooling-design.md
docs/design/04-security-concurrency-perf.md
docs/harness-and-boundaries.md
docs/roadmap.md
evals
evals/README.md
evals/run.sh
evals/summarize.py
evals/tasks.json
examples
examples/order
examples/order/contract.go
examples/order/main.go
examples/order/module.go
examples/order/order_test.go
examples/order/repo.go
examples/order/service.go
examples/orderkit
examples/orderkit/main.go
examples/ruoyi
examples/ruoyi/auth.go
examples/ruoyi/db.go
examples/ruoyi/frontend.go
examples/ruoyi/frontend_test.go
examples/ruoyi/logininfor.go
examples/ruoyi/logininfor_test.go
examples/ruoyi/main.go
examples/ruoyi/operlog.go
examples/ruoyi/ruoyi_test.go
examples/ruoyi/schema.sql
examples/ruoyi/system.go
examples/ruoyi/ui
go.mod
go.sum
kit
kit/auth
kit/auth/.gocache
kit/auth/apikey.go
kit/auth/auth_test.go
kit/auth/jwks.go
kit/auth/jwt.go
kit/config
kit/config/config.go
kit/config/config_test.go
kit/config/validate.go
kit/config/yaml.go
kit/data
kit/data/data.go
kit/data/data_test.go
kit/data/sqltx
kit/jobs
kit/jobs/jobs.go
kit/jobs/jobs_test.go
kit/obs
kit/obs/admin.go
kit/obs/metrics.go
kit/obs/obs.go
kit/obs/obs_test.go
kit/obs/trace.go
kit/resilience
kit/resilience/breaker.go
kit/resilience/maxinflight.go
kit/resilience/ratelimit.go
kit/resilience/resilience_test.go
kit/resilience/retry.go
ruoyi
ruoyi.db
scripts
scripts/ruoyi-dev.sh
testkit
testkit/assert.go
testkit/clock.go
testkit/testkit.go
testkit/testkit_test.go
```

## 三、技术栈探测

- go.mod：module=github.com/ggo-framework/ggo（来源: go.mod）

## 四、可执行命令探测（轮 3 必问项，探测值待人工确认）

- build：候选: make build（来源: Makefile 目标 build；待轮 3 确认）
- test：候选: make test（来源: Makefile 目标 test；待轮 3 确认）
- lint：候选: make lint（来源: Makefile 目标 lint；待轮 3 确认）

以上命令若由配置文件推导而来均标注"候选"，仍须在轮 3 由人确认；找不到明确依据时写 `UNKNOWN`，不得推测。

## 五、git 仓库状态与历史

是否 git 仓库: 是（工作树根: /Users/rs/Desktop/project/gGo-framework）
工作树状态（git status --short）:
?? .mimosa/
?? .v2c/
最近 20 条 git log --oneline:
6c0bd96 docs: 若依后台深测报告（98 用例对抗矩阵，2 例示例缺陷修复，框架零缺陷）
b264df5 test(ruoyi): 补 common 角色只读与软删后重名 409 回归测试
dc8726d fix(ruoyi): 新增用户/角色唯一键预检查覆盖软删行
18739c3 fix(ruoyi): 补配 common 角色(role 2)只读权限种子
5e1d53f docs(agents): 修正若依响应契约描述（真实HTTP状态码，非恒200）+ 补运行命令/SQLite环境/端口占用检查（来自 ruoyi-deep-test agent 反馈）
6e4ccd7 docs(agents): 补充若依实证演示的 harness 入口信息（启动脚本/响应契约/环境陷阱/E2E 参考）
1d2b4b4 feat(ruoyi): sys_logininfor 登录日志模块（AI 友好度实证产出）——登录/登出写日志、kit/jobs 队列增强、testkit 模块测试扩展
e32352c chore(scripts): ruoyi-dev.sh 一键启停若依演示（后端:8080+前端:1024，pidfile 管理防重复启动）
a6e8cc9 feat(ruoyi): 接入 RuoYi-Vue 官方前端 ruoyi-ui（v3.9.2 源码+本地适配）
a87b48f feat(ruoyi): 补齐 RuoYi-Vue 前端必需端点（captchaImage/getRouters/dict data/profile 等）
a5a5eb9 feat(examples): 若依(RuoYi)管理后台复刻——企业级能力实证
87f9e0b docs: README usage guide; ci: full quality gate workflow
13f72b8 feat(phase4): MCP server, evals scaffold, CI bench, production example
64eac3d feat(kit): Phase 3 enterprise standard library (config/obs/resilience/auth/data/jobs)
6661f33 feat(analyzer): Phase 2 — analyzer rules, baseline gate and ggo CLI
b60438b fix(core): bind tag 逗号选项解析与参数缺省回填；examples/order 垂直切片全绿
7b8c32a perf(core): 基准门禁调优至静态 3 allocs 达标并记录预算偏差
dd11035 feat(core): Phase 0+1 microkernel — app/router/binder/validator/context/error/middleware/health/schema

## 六、现存规约清单

- AGENTS.md：存在（来源: AGENTS.md）
- CLAUDE.md：不存在
- .cursorrules：不存在
- .clinerules：不存在
- .cursor/rules/*.mdc：不存在
- rules/：不存在
- specs/：不存在
- docs/：存在（来源: docs/）

## 七、测试与 CI 清单

- tests/：不存在
- test/：不存在
- __tests__/：不存在
- *.test.* / *.spec.*：不存在
- .github/workflows：存在（来源: .github/workflows）
- .gitlab-ci.yml：不存在
- Jenkinsfile：不存在

## 八、上游状态

upstream/: 不存在；docs/upstream/merge-notes.md: 不存在（UPSTREAM_STATUS: pending）

## 九、边界与下一步

- 探索结论只是事实，不等于用户答案；探测到的命令、规约与冲突风险均须在 S1~S4 问卷中由人确认。
- 模板默认值 / 探测事实 / 上游沉淀 / 书单原则发生冲突时，按 `AGENTS.md` 冲突裁决优先级（详见 `upstream/README.md` §2.3）裁决；无法裁决的冲突项单独询问用户，不静默覆盖。
- 请让 agent 读取本报告，进入 bootstrap S0 现状汇总 → S1 轮 1 问卷；探测事实不得代替用户回答。
