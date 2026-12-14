# 企业验收首轮实测 · 2026-12-13

[验收规则](production-acceptance.md) · [空白验收单](acceptance-record.md) · [实时开发队列](agent-queue.md)

**No-Go，继续本地修复。** A 的首版契约与性能要求未满足，B1 有待处置的标准库告警。B2–B5、C、D 尚无指定服务的证据。未进行外部压测、灰度、生产操作或发布。此页是一次历史采样，开发中的其他工作树必须重新测量。

## 版本与范围

本页 A1–A5、B1–B5 对应[验收方案](production-acceptance.md)，与年度基线编号分开使用。

[已验证] `superproject-init`，HEAD `6c0bd96`，含未提交修改。Go 1.27.3，darwin/arm64，Apple M4。本次五条命令前后 93 个 Go 源文件及模块文件的清单摘要相同，SHA-256 为 `23f2f10b836e825af97ab2f27ac7974f834f64941523a0de44abbfc9477a2b10`。仅用于定位代码样本，未涵盖部署配置、所有夹具或二进制。

```bash
git ls-files -co --exclude-standard -- '*.go' go.mod go.sum | LC_ALL=C sort | xargs shasum -a 256 | shasum -a 256
```

## 本地证据与复验顺序

| 判定 | 新鲜命令输出或样本 | 下一步 |
|---|---|---|
| 通过 · 仓库门禁 | [五条命令](agent-index.md#全量命令)均退出 0。race 有 13 个包 ok。`examples/orderkit`、`kit/data/sqltx` 返回 [no test files]。audit 为 `passed=true, violations=[], total=0` | 两个无独立测试的包不可计作已覆盖，按场景补齐集成证据 |
| 通过 · 局部行为 | 下方六项具名回归各 3/3，权限 20 格 × 3，迁移 6 格 × 3，同单竞争 100 × 3。年度基线 B4 建议错配和 B11 panic 清理在该样本已通过回归。旧[连接探针](ecosystem-reuse.md#先解决-panic-后连接占用)也退出 0 | 对应 P5-01 至 P5-04。SQLite 不代表所有外部驱动，示例身份不证明生产认证 |
| 通过 · 部分工程证据 | `go mod verify` → all modules verified。go list 依赖集合 core 204、kit 221、标准库 381，按 [AGENTS.md](../AGENTS.md#L27-L29) 三项排除后无违规输出。`go test -race -count=1 -cover ./core/...` → 88.7% | 已过 85%，与年度目标 90% 相差 1.3 个百分点。仍须复核未自动覆盖的三项约束 |
| 阻塞 · B1 | `govulncheck ./...` 退出 3，摘要为 `Your code is affected by 7 vulnerabilities from the Go standard library.` | 在候选补丁工具链重建，按实际 GOOS、架构和标签重扫源码与交付制品，并重跑完整门禁 |
| 阻塞 · A2 | 临时 Go overlay 调 `buildApp().Handler()` 取 /docs/openapi.json，HTTP 200、2720 B，5 个受保护操作均输出 `[{}]`。MCP 缺 /v1，完整方法与路径交集 0/5。两份 JSON 均与[迁移前快照](api-freeze.md#4-http-契约快照决策-2-输入)一致 | 按 P5-07 至 P5-11 复验。权限文档错误与业务越权分开判断。不得以放宽运行时权限换取一致 |
| 阻塞 · A4 | 六轮代理预算 4/6，场景 1/3。未取得同机新旧制品对照或与规格等价的完整链 | 优先定位绑定与中间件分配，再比较旧版与候选。不可拿历史不同负载的中位数直接算退化 |
| 待核实 · A1/A5 | `git tag` 计数 0，`git remote -v` 无输出。未提供冻结的企业业务清单、生产二进制及双工具链独立安装结果 | 不能给出全功能完成率。按实际部署清点管理入口、异步任务、真实凭证、租户和数据范围 |
| 待核实 · B 至 D | 无试点容量 P、服务目标签认、真实部署组合、备份恢复、切流与 720 小时记录 | 先完成 A，按[验收单](acceptance-record.md)登记预生产范围。禁止从单机测试推断生产表现 |

### 扫描处置依据

[已验证] `go version -m "$(command -v govulncheck)"` 显示扫描器 v1.9.0。工具对当前 Go 1.27.3 报告 GO-2026-7052、7051、7049、7039、7038、7037 的修复版本为 1.27.5，GO-2026-6859 为 1.27.4。参见 [Go 漏洞库 GO-2026-7052](https://pkg.go.dev/vuln/GO-2026-7052) 和 [GO-2026-6859](https://pkg.go.dev/vuln/GO-2026-6859)。

建议在已修复这些告警的补丁版本上复验，保留每个 ID 对应的模块、调用链与适用性结论。本轮未切换工具链，没有交付制品扫描、完整库时间戳或生产可利用性结论。不能据此断言线上存在七个可利用漏洞，也不能凭版本号关闭告警。

### 性能原值

`go test -bench=. -benchmem -count=6 ./core/...` 退出 0，耗时 24.922 秒。中位数和分配对照 [规格 §4](core-api-spec.md#L268-L277)。

| 基准 | 六次 ns/op | 中位数 / 上限 ns | 每轮 allocs/op / 上限 |
|---|---|---|---|
| StaticRoute | 291.6、327.4、597.5、313.3、318.7、339.6 | 323.05 / <800 | 3 / 3 |
| BindRoute | 2442、1717、1838、2438、1445、1295 | 1777.5 / <2500 | **13 / 8** |
| MiddlewareChain | 4560、6399、4811、3449、4762、4097 | 4661 / <5000 | **26 / 15** |

中间件单轮最高 6399 ns/op，保留原值供复查。`core/bench_test.go:13–15,35–43,81–88,139–157` 说明前两项的端点测量与第三项模拟身份的边界。这里没有生产吞吐或尾延迟数据。

## 复跑关键行为

在仓库根目录用 Bash 和 Python 3 执行。保留 Go 退出码并逐项核对包名、用例名和三轮计数。该检查只覆盖 A2 的一个子集，其余仍须按[完整方案](production-acceptance.md)验收。修改用例名称时同步评审预期集合。

```bash
set -eu
evidence=$(mktemp -d)
echo "Evidence $evidence"
go test -json -race -count=3 ./kit/data ./examples/ruoyi ./examples/order ./cmd/ggo \
  -run '^Test(PanicCleanup|TxPanicRollback|AuthorizationMatrix|OrderTransitions|OrderCompetingWrites|DiagnosticContract)$' > "$evidence/events.jsonl"
python3 - "$evidence/events.jsonl" <<'PY'
import collections, json, sys
prefix = "github.com/ggo-framework/ggo/"
want = {
    ("kit/data", "TestPanicCleanup"),
    ("examples/ruoyi", "TestTxPanicRollback"),
    ("cmd/ggo", "TestDiagnosticContract"),
    ("examples/order", "TestOrderCompetingWrites"),
    ("examples/order", "TestAuthorizationMatrix"),
    ("examples/order", "TestOrderTransitions"),
}
for identity in ("anonymous", "alice-no-perm", "alice-full", "bob-full"):
    for op in ("create", "list", "get", "pay", "cancel"):
        want.add(("examples/order", "TestAuthorizationMatrix/" + identity + "/" + op))
for state in ("pending", "paid", "cancelled"):
    for op in ("pay", "cancel"):
        want.add(("examples/order", "TestOrderTransitions/" + state + "/" + op))
expected = collections.Counter({(prefix + pkg, name): 3 for pkg, name in want})
expected.update({(prefix + pkg, ""): 1 for pkg in set(p for p, _ in want)})
seen = collections.Counter()
with open(sys.argv[1], encoding="utf-8") as f:
    for event in map(json.loads, f):
        if event["Action"] in ("fail", "skip"):
            raise SystemExit("FAIL " + str(event))
        if event["Action"] == "pass":
            seen[event["Package"], event.get("Test", "")] += 1
if seen != expected:
    raise SystemExit("missing=" + str(expected-seen) + " unexpected=" + str(seen-expected))
print("PASS 6 tests + 26 subtests x 3 rounds, 4 packages")
PY
```

[已验证] 本页命令实际输出 `PASS 6 tests + 26 subtests x 3 rounds, 4 packages`。删去一条 pass、加入 skip、重复一条 pass、传入空文件，校验器四次均退出 1。

三轮各自验证 100 次争用的依据是 `examples/order/state_invariants_test.go:76–120` 内部循环与每轮断言。上述 JSON 仅有父测试事件，不能单从事件数推断 300 次。契约取样另按 [API 快照复现说明](api-freeze.md#复现命令重新冻结时逐条重放)执行。若测试或源码摘要变动，保留本次记录并为新候选另开验收单。
