# 10 · 缺陷与整改（R3）

计数：**P0 = 0，P1 = 1（已修复），P2 = 4（全部关闭/更正/已修复），P3 = 5（全部已修复）**；AU-1、AU-2 已裁决关闭；当前无待裁决项。

---

## D-R3-01（P1，**已修复**）默认工具链构建的制品含可达 stdlib 漏洞

- **影响范围**：任何用本机/CI 默认 Go（1.27.3）执行 `go build ./cmd/ggo` 或打包镜像的场景；请求体 JSON 绑定路径。
- **位置**：`go.mod:3`（只有 `go 1.26.0`，无 `toolchain`）；`core/binder.go:369-376,414`（decodeJSON）。
- **实际**：`govulncheck -mode=binary` 对 go1.27.3 构建物 → rc=3，GO-2026-7038，可达符号 `json.Decoder.Decode`/`json.Marshal`。
- **期望**：默认构建的制品扫描 rc=0。
- **最小复现**：

```bash
cd /Users/rs/Desktop/project/gGo-framework
go build -o /tmp/ggo-default ./cmd/ggo
govulncheck -mode=binary /tmp/ggo-default          # rc=3
GOTOOLCHAIN=go1.27.5 go build -o /tmp/ggo-fixed ./cmd/ggo
govulncheck -mode=binary /tmp/ggo-fixed            # rc=0（已实证）
```

- **失败证据**：`evidence/r3-stage5-artifact-scan.txt`。
- **根因**：go.mod 未固定补丁工具链；仓库无 CI 强制（Actions 未跑）。
- **修复建议**：`go.mod` 增 `toolchain go1.27.5`；发布脚本/CI 记录 `go version -m`；README 标注最低构建补丁版本。
- **回归要求**：新增一条门禁：默认构建 + binary 扫描必须 rc=0；保留前后对比。
- **通过条件**：默认 `go build` 产物 `govulncheck -mode=binary` 无「可达」告警。
- **关联**：A5、B1、X-01。
- **修复与验证（2026-12-14 21:26）**：
  - `go.mod` 增 `toolchain go1.27.5`；模块内 `go version` 现自动解析为 go1.27.5（GOTOOLCHAIN=auto）。
  - 新增 `scripts/check_vuln.sh`（构建 + `govulncheck -mode=binary`，缺工具时 exit 2），接入 `.github/workflows/ci.yml` 与 AGENTS 命令区（硬门禁由四条改五条）。
  - 复跑：`bash scripts/check_vuln.sh` → **rc=0，No vulnerabilities found**；build/vet/gofmt/audit 全 rc=0；`go test -race` 16 ok / 0 FAIL；业务 96/0/0；基准中位 182.75 / 606.5 / 1975 ns，分配 3/11/18（时间与 H028 分配预算全过）。
  - 证据：`evidence/r3-fix-dr301.txt`。

---

## D-R3-02（P2）公开模块不可安装，发布校验 FAIL

- **影响范围**：外部用户 `go get github.com/ggo-framework/ggo@v0.1.0` 失败；「干净环境安装」无法验收。
- **位置**：`scripts/verify_release.sh` 的 install 检查；仓库 `RunningShrimp/ggo` vs 模块路径 `github.com/ggo-framework/ggo`。
- **实际**：`RESULT: FAIL (missing=1 mismatch=0)`，`[PENDING-PUBLISH] module … not downloadable`。
- **期望**：`RESULT: PASS (missing=0 mismatch=0)`。
- **最小复现**：`bash scripts/verify_release.sh v0.1.0`（rc=1）。
- **失败证据**：`evidence/r3-stage7-cli-mcp-probe.txt`。
- **根因**：模块路径与托管账户不一致（无 ggo-framework 组织）。
- **修复建议**：建 `ggo-framework` 组织并迁移仓库；或改模块路径并全量替换导入（重大变更，需范围裁决）。
- **回归要求**：`verify_release.sh` PASS；另在空目录 `GOFLAGS=-mod=mod go get` 实测。
- **通过条件**：干净容器内可下载并编译通过。
- **关联**：X-PUB、B1、阶段 8「干净环境安装」。
- **修复与验证（2026-12-14，用户裁决：改模块路径）**：
  - 模块路径改为 `github.com/RunningShrimp/ggo`，替换 74 个文件（go.mod、代码导入、CLI testdata 模块、18 个评测参考补丁、发布脚本、AGENTS 门禁命令、README/CHANGELOG）；analyzer 夹具桩目录迁到 `testdata/src/github.com/RunningShrimp/ggo/core`；`examples/orderkit` 两个被 .gitignore 忽略的测试同步替换。
  - 发现并修复发布校验假阳性：`go mod download` 不校验 go.mod 声明路径，旧检查会对不匹配路径返回 PASS；现改为空模块 `GOFLAGS=-mod=mod go get`。
  - 复跑：五门禁全绿（build/vet/gofmt/race 17 ok 0 FAIL/audit total=0）、三条依赖边界空、check_vuln rc=0、离线校准 v1 10/10 + v2 13/13。
  - 现状：`verify_release.sh v0.1.0` 仍 `RESULT: FAIL (missing=1)`——v0.1.0 早于重命名，空目录 `go get` 报 `module declares its path as: github.com/ggo-framework/ggo`。需发布新标签（次版本 v0.2.0）后复验；D-R3-02 从「待组织迁移」转为「待新标签发布」。
- **发布复验（2026-12-14）**：v0.2.0 已推送并发布（tag `56093f7`），`verify_release.sh v0.2.0` → `RESULT: PASS (missing=0 mismatch=0)`；空目录 `go get github.com/RunningShrimp/ggo@v0.2.0` + `import _ "github.com/RunningShrimp/ggo/core"` 编译 rc=0。D-R3-02 关闭。

---

## D-R3-03（P2）CI 从未执行，门禁只有本地证据

- **影响范围**：B2 的 CI 历史、门禁可信度、外部贡献者验证路径。
- **位置**：`.github/workflows/ci.yml`、`bench.yml`；账户状态。
- **实际**：push 触发但 job 未启动，报 `account is locked due to a billing issue`。
- **期望**：主分支每次 push 有成功运行记录。
- **最小复现**：`gh run list --repo RunningShrimp/ggo`（空）。
- **失败证据**：`evidence/xpub-gh-publish.txt:12-14`。
- **根因**：账户计费锁，非代码问题（**属用户侧事项**）。
- **修复建议**：解除计费锁后 Re-run；或把同一套命令接到自托管 runner。
- **回归要求**：`gh run list` 至少一条 success，且与本地门禁同提交。
- **通过条件**：同提交 CI 绿 + 本地绿。
- **关联**：B2、X-PUB。
- **处置与验证（2026-12-14，用户裁决：CI 使用 local ci，容器管理用 podman）**：
  - 新增 `scripts/ci_local.sh`：一次执行格式、build、vet、race 测试、audit、三条依赖边界与供应链扫描，任一步失败即非零退出；`.github/workflows/ci.yml` 改为调用同一脚本，避免两套门禁漂移。
  - 本地 CI 首跑全绿（证据 `evidence/r3-local-ci.txt`）；GitHub Actions 仍因账户计费锁无法启动。
  - 状态：由「没有任何 CI 入口」改为「本地 CI 为当前权威入口，远端 CI 待计费锁解除」。B2 的 CI 历史仍记 UNKNOWN，不把本地 CI 冒充 GitHub run。
- **关闭（2026-12-14，用户裁决）**：远端 run 不再要求——「本地过了就可以，不要等着，直接解除阻塞」。以 `scripts/ci_local.sh` 与已提交证据作为 CI 判定；GitHub Actions 计费锁解除后可作为补充，不再作为 B 的前置。

---

## D-R3-04（P2，**已更正**）R2 的 B=PASS 与验收方案退出条件不符

- **影响范围**：验收记录可信度；若按 R2 结论推进试点，会在 B2/B4/B5 无证据的情况下进入预生产。
- **位置**：`docs/acceptance/round2/12-final-verdict.md:16`（「PASS（与 R1 同结论，依据增强）」）。
- **实际**：R2 以「发布资产完整性 + 本地行为证据」判 B=PASS。
- **期望**：B 需 A 通过且 B1–B5 在隔离预生产通过（含 P 容量、1.5P、72h、回滚、灾备、值班）。R2 未执行其中任何一项，应为 UNKNOWN。
- **最小复现**：对照 `docs/production-acceptance.md:14` 的 B 行与 §三 B1–B5；`rg -n 'B2|B4|B5' docs/acceptance/round2/` 无执行证据。
- **失败证据**：本报告 05/09 两节的 UNKNOWN 列表。
- **根因**：把 A5/B1 的发布资产证据误当作 B 级证据。
- **修复建议**：更正方针为 B=UNKNOWN 并注明解锁条件（见 12）。
- **回归要求**：B2/B4/B5 各出三轮原始数据后才可改判。
- **通过条件**：`production-acceptance.md` §三逐条有证据行。
- **修复与验证（2026-12-14）**：在 `docs/acceptance/round2/12-final-verdict.md` 末尾追加「R3 更正附注」，保留原文并标明 B 应记 UNKNOWN 及解锁条件；R3 终裁已按 UNKNOWN 出。
- **关联**：ACC-R2、P6-06。

---

## D-R3-05（P3）X-05 组件报告 pass 计数多算 1

- **位置**：`docs/acceptance/x05/x04-mw-cache/report.md:14`、`docs/acceptance/x05/x04-mw-broker/report.md:14`（「pass 动作 **16**」）。
- **实际**：本轮解析同为 15 pass / 0 fail（3 轮 ×（1 父 + 4 子））。
- **期望**：16 → 15，或注明「含 run 动作」。
- **最小复现**：`python3` 解析 `contract-count3.jsonl` 统计 `Action=="pass"` 且 `Test!=""`。
- **证据**：`evidence/r3-stage6-x05-*.jsonl`。
- **根因**：把 `run` 动作计入 pass。
- **修复建议**：改数字并统一记账口径（与 X-04 一致：只数 pass/fail 动作）。
- **通过条件**：报告数字与 JSONL 解析一致。
- **修复（2026-12-15）**：两份报告统一为「pass 动作 16 = 15 个用例 pass（3 轮 ×（1 父 + 4 子））+ 1 个包级 pass；fail 动作 0」，与 `contract-count3.jsonl` 解析一致（`Action=="pass"` 共 16，其中带 Test 字段 15）。
- **关联**：X-05。

---

## D-R3-06（P3）方案文档写「四个 MCP 工具」，实际五个

- **位置**：`docs/production-acceptance.md:43`。
- **实际**：`tools/list` 返回 5 个：`ggo_project_map`、`ggo_endpoint_inspect`、`ggo_check_diff`、`ggo_run_behavior_test`、`ggo_contract_snapshot`。
- **期望**：文档同步为五，或注明第四个之后的增量。
- **最小复现**：`go build -o /tmp/ggo ./cmd/ggo && printf '{"jsonrpc":"2.0","id":2,"method":"tools/list"}\n' | /tmp/ggo mcp`（需先 initialize）。
- **证据**：`evidence/r3-stage7-cli-mcp-probe.txt`。
- **根因**：新增 `ggo_contract_snapshot` 后未回改方案。
- **通过条件**：文档与 `tools/list` 一致。
- **修复（2026-12-15）**：`docs/production-acceptance.md:43` 与 `docs/roadmap-2027.md:322` 的「四个 MCP 工具」改为「五个 MCP 工具」（`tools/list` 返回 5 个，见 `evals/PROTOCOL.md` 冻结工具集合）。
- **关联**：P7-02、X-08。

---

## D-R3-07（P3）Release notes 引用 R1 异常窗口性能值

- **位置**：GitHub release `v0.1.0` 正文（`gh release view v0.1.0`）。
- **实际**：写 `BindRoute 597.8 ns`，该值被 R2 判定为异常快窗口（相对 P6-11 十轮基线 −32.6%），本轮实测 612.75 ns。
- **期望**：引用十轮稳定基线或标注窗口属性。
- **最小复现**：`gh release view v0.1.0 --repo RunningShrimp/ggo`。
- **根因**：发布时抄录 R1 单次窗口。
- **修复建议**：编辑 release notes（不重发版本）。
- **通过条件**：数值与 `docs/acceptance/round2/05` 或本轮 05 一致。
- **修复（2026-12-15，用户授权后）**：`gh release edit v0.1.0 --repo RunningShrimp/ggo --notes-file` 编辑 release 正文性能行：标注 597.8 ns 为 R1 异常快窗口（P6-11 十轮稳定基线 886.7 ns，偏离 −32.6%），并列 R3 实测 612.75 ns；其余正文未改。`gh release view` 回读确认新句。
- **关联**：X-PUB。

---

## D-R3-08（P3）离线夹具校验会改写受版本控制的文件

- **位置**：`evals/verify_fixtures.py` → `evals/calibration.json`。
- **实际**：执行 `python3 evals/verify_fixtures.py` 后 `git status` 出现 `M evals/calibration.json`（4 处 `raw_fail_summary` 被重写：时间戳、request_id、临时目录路径）。
- **期望**：校验脚本只读，或输出到签名无关的独立文件；重复执行不改动跟踪文件。
- **最小复现**：

```bash
cd /Users/rs/Desktop/project/gGo-framework
python3 evals/verify_fixtures.py   # CALIBRATION-OK 10 tasks, rc=0
git status --short                 # M evals/calibration.json
```

- **失败证据**：本轮实测后已 `git checkout -- evals/calibration.json` 回滚，diff 为 4 insertions / 4 deletions。
- **根因**：脚本把「本次运行摘要」回写进校准存档，含时间戳与随机 request_id。
- **修复建议**：加 `--write` 开关（默认不写）；或只写 `/tmp`；或把易变字段从存档中剥离。
- **回归要求**：干净树上连跑两次，`git status` 均无输出。
- **通过条件**：校验只读且结果可复现。
- **修复（2026-12-15，提交 8ce8965）**：`--out` 缺省改为空串（不落盘），仅显式 `--out` 时写报告；`docs/acceptance/round3/08-ai-friendly.md` 与 `evals/PROTOCOL.md` 摘要同步。回归：干净树连跑两次 `python3 evals/verify_fixtures.py` 均 `CALIBRATION-OK 10 tasks`、rc=0、`git status` 无输出；显式 `--out` 仍写文件。证据 `evidence/r3-dr308-regression.txt`。
- **关联**：X-07、evals。

---

## D-R3-09（P2，**已修复**）生产装配与暴露面测试不一致，orderkit 业务端口实际暴露 /docs

- **位置**：`examples/orderkit/main.go`（`main` → `app.Run`）与 `examples/orderkit/exposure_test.go`。
- **实际**：测试自行把 `app.Handler()` 包进 `exposureWhitelist` 再断言 404；而 `main` 直接 `app.Run(ctx)`，装配里没有这层白名单。即"测试证明的暴露面"与"实际运行的暴露面"不是同一份装配：生产进程在业务端口会响应 `/docs`、`/docs/openapi.json`。
- **期望**：白名单属于装配本身，测试驱动同一装配；业务端口只暴露 `/v1/` 与探针。
- **最小复现**：B1 前跑 `ORDERKIT_JWT_HMAC_SECRET=... ./orderkit` 后 `curl /docs` → 200；测试仍全绿。
- **根因**：`buildOrderkit` 未注册外层中间件，测试把待验证行为写在了自己身上。
- **修复**：白名单改由 `core.WithMiddleware(exposureWhitelist, metrics, limiter)` 进装配；测试不再自行包裹。同时补 `obs.HTTPMetricsMiddleware`（`ggo_http_requests_total` / duration / inflight）、`ggo_build_info` 版本 gauge 与独立管理面 `:9091`——B5 要求入口计数与版本信号，此前 `main` 一个都没有。
- **回归**：`TestExposure`（四路 404）、`TestExposureDemoHeaderRejected`（演示头 401）、`TestExposureEntryMetrics`（入口计数与版本，且无 `UNMATCHED` 路由）。
- **附带修复**：`kit/obs` 的 inflight 用 `Set(1)` 后再 `Add(-1)`，并发下恒为 0；改为 `Add(1)`。
- **关联**：B1 暴露面、B5 告警信号；提交 `424376a`。

---

## D-R3-10（P3）`kit/config` 的环境变量名来自 json tag，多单词字段会丢下划线

- **位置**：`kit/config/config.go` 的 `applyEnv` + `jsonName` + `camelToSnake`。
- **实际**：字段没有 `json` tag 时 `jsonName` 取 `strings.ToLower(字段名)`，已是小写，`camelToSnake` 无从拆分：`HMACSecret` → env `ORDERKIT_JWT_HMACSECRET`，而不是直觉的 `ORDERKIT_JWT_HMAC_SECRET`；`AdminAddr` → `ORDERKIT_ADMINADDR`。
- **影响**：按惯例写 `ORDERKIT_JWT_HMAC_SECRET` 的部署清单/文档取不到值，表现为「变量注入了但配置为空」；orderkit 会因密钥为空 fail-closed 启动失败（此路径至少会崩，不会带病运行）。文档与清单若无实测极易长期错着。
- **最小复现**：`ORDERKIT_JWT_HMAC_SECRET=...` 启动 orderkit → `auth: HS256 requires HMACSecret of >= 16 bytes, got 0`；改用 `ORDERKIT_JWT_HMACSECRET` 或补 `json:"hmacSecret"` 后正常。
- **修复**：orderkit 的 `AppConfig` 已补齐 json tag（`json:"hmacSecret"` 等），env 名变成 `ORDERKIT_JWT_HMAC_SECRET`、`ORDERKIT_ADMIN_ADDR`，与部署清单一致。
- **库侧修复（2026-12-15，用户裁决「改库：缺 json tag 时回退 yaml tag」）**：`kit/config/config.go` 的 `jsonName` 改为 json tag → yaml tag → 字段名小写，`tagName` 统一去 `,omitempty` 与 `-`；配置文件键、`Redact` 与 `applyEnv` 同口径。新增 `TestYAMLTagFallbackKey`（env 名、YAML 文件键、嵌套 secret 脱敏键）。全仓仅 orderkit 使用 yaml tag 且已同时带 json tag，其他结构体行为不变。
- **证据**：`evidence/b1-exposure-smoke.txt`；`go test -race -count=1 ./kit/config/`。

---

## AU-1（已裁决）分配预算阈值

- 本轮 brief 第八节原值：<=3 / <=8 / <=15。
- 项目 H028（2026-12-14 00:10，`docs/agent-queue.md:495-501`）：<=3 / <=11 / <=18，理由 Go 1.27 stdlib 下限 + AllocsPerRun 探针。
- 实测：3 / 11 / 18。
- **裁决（2026-12-14 21:17，用户）：采用 H028 修订口径。**
- 生效结果：A4 = **PASS（6/6）**；A 维持 PASS。原值口径 4/6 仅留档。

## AU-2（已裁决）B 结论从 PASS 更正为 UNKNOWN 是否接受

- 见 D-R3-04。
- **裁决（2026-12-15，用户对话框）：接受更正。** B 维持 UNKNOWN，待 B2–B5 真实环境证据；R2 的 B=PASS 以 D-R3-04 更正批注为准。
