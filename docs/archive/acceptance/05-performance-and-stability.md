# 05 · 性能与稳定性验收

- 验收人：lead（独立验收） · 状态：**§3 已回填（2026-12-14 04:04 干净窗口复测）；负载/长稳仍 UNKNOWN** · 首稿 2026-12-14 00:58
- 候选版本：HEAD 6c0bd96 + 未提交工作树（Phase 5/6 全部改动，见 01 基线；中段指纹复核见 evidence/stage4-artifacts.txt）
- 制品 SHA-256：ggo-cli fd2f0840… / orderkit 77bbc42c… / ruoyi 8bffb633…（完整值见 evidence/stage4-artifacts.txt）

## 1. 基准真实性审查（独立读源，已完成）

审查对象 core/bench_test.go（全文已读）。三场景链路与预算：

| 场景 | 调用链 | 时间预算 | 分配预算* |
|---|---|---|---|
| BenchmarkStaticRoute | /ping，Public，空绑定，Context 池→dispatch→编码 | <800 ns/op | ≤3 |
| BenchmarkBindRoute | POST /orders/{id}/items：path+query+header+JSON 解码+validate | <2500 ns/op | ≤11（U-P610-1 修订） |
| BenchmarkMiddlewareChain | app.Handler() 全链 Recover+RequestID+MaxBody+AccessLog+AuthGate+RequireAuth | <5000 ns/op | ≤18（U-P610-1 修订） |

*分配预算 2026-12-14 用户裁决修订（U-P610-1）：原 ≤8/≤15 为 Go 1.27 前口径；现值=stdlib 下限实测（json v2 内核约 7 allocs + ServeMux + header map），留痕在 core/bench_test.go 注释与队列 H028。验收按修订后预算执行，同时独立记录原值口径结果以备追溯。

审查结论：
- 三场景覆盖规格（core-api-spec §4）要求的绑定、校验、中间件、鉴权链路，PASS。
- harness 纪律：ResetTimer 前预编译路由/应用、resetReader 复用 body、rec.Reset 复用 recorder，计时窗口内无框架外分配，PASS。
- 口径限定（写进结论）：行 1/2 用 req.SetPathValue 手动注入路径参数，不含 ServeMux 匹配成本；mux 匹配仅由行 3（app.Handler()）承载。三行合计覆盖完整链，但单看行 1/2 不是端到端数字。

## 2. 独立复测计划（本验收执行口径）

- `go test -bench=. -benchmem -count=6 ./core/...` 六样本取中位数，原始输出留 evidence/stage4-bench.txt。
- 执行条件：X-02 评测批跑（4 并发 LLM agent）结束后的干净窗口——批跑期间 CPU 满载，基准数字会被争用污染，不接受污染窗口的数据。
- 退化对照基线：docs/phase6-annual-summary.md §3 迁移前中位数（StaticRoute 335.6ns / BindRoute 1631.5ns / MiddlewareChain 8153.5ns）；退化阈值 <10%。
- 结果落点：本文件 §3 表格 + evidence/stage4-bench.txt。

## 3. 结果（干净窗口复测 2026-12-14 04:04，evidence/stage4-bench.txt）

复测条件：X-02 GLM 批跑2号结束后、批跑3号（07:09 定时重启）之前的空闲窗口，无并发测试进程。六样本中位数：

| 场景 | 中位数 | B/op | allocs/op | 时间预算 | 分配预算 | vs 迁移前基线 |
|---|---:|---:|---:|---|---|---|
| StaticRoute | 175.3 ns | 144 | 3 | <800 ✓ | ≤3 ✓（3） | 0.522× |
| BindRoute | 597.8 ns | 787 | 11 | <2500 ✓ | ≤11 ✓（11，修订口径） | 0.366× |
| MiddlewareChain | 1928.5 ns | 1287 | 18 | <5000 ✓ | ≤18 ✓（18，修订口径） | 0.237× |

| 指标 | 要求 | 实测 | 结论 |
|---|---|---|---|
| 时间预算 3 场景 | 全部达标 | 175.3 / 597.8 / 1928.5 ns | PASS |
| 分配预算 3 场景（修订口径） | 全部达标 | 3 / 11 / 18 | PASS |
| 预算达标率 | 6/6 | 6/6 | PASS |
| 性能退化 | <10% | 全场景大幅优于迁移前基线（0.237×–0.522×），无退化 | PASS |
| 原值口径（≤8/≤15）备查 | 修订裁决留痕 | BindRoute 11、MiddlewareChain 18（超原值，属 stdlib 下限，U-P610-1/H028） | 已裁决口径执行 |
| core 覆盖率 | 每次 ≥85%（年度 ≥90%） | 89.4%（evidence/stage2-coverage.txt） | PASS（每次口径） |

## 4. 负载与长稳验收（真实环境项）

| 项目 | 要求 | 结论 | 依据 |
|---|---|---|---|
| 正常/峰值/1.5×峰值/2×突发负载 | 探索性执行 | **UNKNOWN** | 无授权隔离压测环境；httptest 微基准不能外推为负载结论 |
| 72 小时持续稳定 | 通过 | **UNKNOWN** | 无真实环境，验收窗口仅数小时 |
| 内存/goroutine/连接池/fd 泄漏 | 检查通过 | 部分 PASS（本地口径） | -race 套件覆盖泄漏路径；生产口径需长稳窗口 |
| GC/队列积压/资源排空 | 检查通过 | 部分 PASS | kit/jobs 排空语义已修复+回归（P6-09）；72h 口径 UNKNOWN |

## 5. 开发侧对照数据（不作为验收证据，仅记录）

开发 Agent 报告（队列 H026/H027）：6 轮中位数 BindRoute 1003.6ns/786B/11、MiddlewareChain 2961.0ns/1285B/18、StaticRoute 229.9ns/144B/3；10 轮复测 0.5435×/0.3615×/0.7402×（对照迁移前）。本验收 §2 流程独立重跑后才可引用；此处仅证明「预算内可行」已被开发侧声称，验收结论不由该声明替代。

## 6. 复验入口

复测已于 2026-12-14 04:04 执行（`go test -bench=. -benchmem -count=6 ./core/... 2>&1 | tee docs/acceptance/evidence/stage4-bench.txt`，22.8s）。复验：同一命令重跑即可，须在无并发测试进程的窗口执行。
