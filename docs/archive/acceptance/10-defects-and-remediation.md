# 10 · 缺陷清单与整改闭环（阶段汇总）

分级口径：P0 阻断 / P1 严重 / P2 一般 / P3 优化。全部条目可直接交给开发 Agent。

## D-SEC-01（P2 → 已关闭 2026-12-14）Go 工具链标准库已知漏洞（7 项）
- 等级依据：非代码缺陷、本地不可利用性未证实，但 MaxBytesReader header race（GO-2026-6859）与框架 MaxBody 中间件直接相关 → 生产准入阻断项（不允许带 7 项告警签认生产）。
- 位置：go1.27.3 工具链；影响面 core/middleware.go（MaxBody）、kit/obs/admin.go（反代）、core/binder.go（multipart/json）等。
- 实际：govulncheck ./... rc=3（7 项 touched）；二进制扫描 rc=3（7 项，其中 2 项 imported-not-called）。期望：源码+二进制扫描归零。最小复现：`govulncheck ./...`。证据：evidence/stage5-govulncheck*.txt。
- 根因：工具链版本落后于修复版（非仓库代码）。修复建议：工具链升级 ≥1.27.5（CI 镜像同步）后全量复扫 + 交付二进制扫描。回归：扫描输出 0 告警。关联：D-SEC-01 / X-09 无（工具链属环境），生产准入 G-gate 前置。
- **处置与关闭（2026-12-14 用户裁决「立即升级」）**：go1.27.5 安装（sha256 校验通过）后整树五门禁全绿（evidence/remediation-dsec01-gates-go1275.txt）；govulncheck 源码 rc=0 + 三交付二进制 rc=0（evidence/remediation-dsec01-govulncheck-go1275.txt）→ 回归条件「扫描 0 告警」达成，关闭。CI `go-version: "1.27"` 浮动口径已覆盖修复版。

## D-SEC-02（P2 → 已关闭 2026-12-14）examples/ruoyi JWT secret 静默回退演示密钥
- 位置：examples/ruoyi/main.go:36-41。实际：env RUOYI_JWT_SECRET 未设或长度 <16 时静默使用硬编码 `ruoyi-demo-secret-change-me!` 继续启动。期望：生产口径 fail-closed（缺 secret/长度不足 → 启动失败并明确报错；演示模式需显式 flag）。
- 复现：`cd examples/ruoyi && go run . -addr :8080`（不带 env）→ 服务以公开密钥启动。等级依据：示例应用、非 kit 缺陷，但该示例被用作企业级实证入口。
- 修复建议：构造期校验（len<16 → error），显式 `--demo` 才允许演示密钥。回归：无 env 启动失败用例 + 带 env 启动成功用例。关联：AGENTS.md RuoYi 手册更新。
- 处置（2026-12-14 P7-01，队列 H031）：examples/ruoyi/secret.go 新增 `resolveJWTSecret` fail-closed 准入——显式密钥 <16 字节一律报错（即使演示模式）；未提供密钥仅显式 `--demo` 才回退内置演示密钥，否则拒绝启动并指明 `--jwt-secret`/`RUOYI_JWT_SECRET`。main.go 加 `--demo` flag；scripts/ruoyi-dev.sh 与 AGENTS.md 运行手册同步。回归 `TestRuoYiJWTSecretPolicy` 四子用例全过；行为冒烟三态（无密钥 rc=1 / 短密钥 rc=1 / `--demo` readyz ok）。终树五门禁全绿（/tmp/p701b-tests.txt、/tmp/p701b-audit.json）。

## D-ACC-03（P3）年度指标校验正例夹具时效性
- 位置：scripts/testdata/metrics/{adopters.json,releases.json}（合成日期 2027 年）。实际：以现实日期运行正例被「未来复核日期/窗口外」规则拒绝（rc=1），必须显式 `--as-of 2027-12-15` 才复现 P6-05 的 16 格结论。期望：夹具 README 或脚本 --help 注明 as-of 口径，或夹具改相对日期生成。
- 复现：`python3 scripts/check_adopters.py --input scripts/testdata/metrics/adopters.json`（无 --as-of）→ rc=1。证据：evidence/stage7-metrics-matrix.txt。脚本行为本身正确（防伪造规则生效）。

## D-ACC-04（P3）性能分配预算属 stdlib 下限（已裁决关闭，留痕）
- core/bench_test.go 分配预算经 AllocsPerRun 探针证明为 Go 1.27 stdlib 下限（json v2 内核 ~7 allocs + ServeMux + header map）；2026-12-14 用户裁决修订预算 BindRoute ≤11 / MiddlewareChain ≤18（H028）。非缺陷，登记供审计追溯：时间预算 3/3 达标，中位数较基线 0.6151/0.3632/0.6852（P6-10）与 0.5435/0.3615/0.7402（P6-11 十轮）。

## D-ACC-05（P3）生产验收方案文档与 U-P610-1 裁决不同步
- 位置：docs/production-acceptance.md:56（A4 节）。实际：分配预算行仍写 <=3/<=8/<=15（原口径）；2026-12-14 用户裁决已将 core/bench_test.go 修订为 <=3/<=11/<=18（stdlib 下限实测，队列 H028 留痕）。期望：文档 A4 行同步修订口径并注明裁决依据，避免后续验收用两套预算得出相反结论。
- 验收处理：本验收 05 报告按「修订口径判定 + 原值口径并列记录」执行，两套数字均留档；文档同步交开发 Agent 处理。复现：对照 docs/production-acceptance.md:56 与 core/bench_test.go:148/157 注释。

## 已知缺口（非缺陷，验收如实登记）
- V-1（构造器 options）无静态 analyzer 规则，机器校验=迁移测试（TestAPIMigration）而非全量门禁（AGENTS.md 验证缺口表原样保留，待人工裁决新增规则）。
- U-P507-2：core/validator.go Map 分支 reflect.NewAt 残余（热路径原则已判定 PASS，登记透明）。
- core 覆盖率 89.4% < 年度 90% 目标（≥85% 每次变更达标）。
- examples/ruoyi 部分子系统无后端实现（tool/gen、monitor/druid 等，主链路不受影响，演示口径）。
- jobs OnStop「存量任务继续消费」历史注释与早退实现的矛盾已在 P6-09 修复并加回归；无残留。

统计（2026-12-14 终版）：**P0=0；P1=0；P2=0（D-SEC-01/D-SEC-02 均已修复关闭）；P3=3（D-ACC-03/04/05）+ 缺口登记 5 条。**（历史口径 P2=2、P2=1 见 git 历史） 
