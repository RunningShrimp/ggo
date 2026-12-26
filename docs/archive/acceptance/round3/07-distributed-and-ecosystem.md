# 07 · 分布式与生态（R3 阶段 6）

本轮不采信 `docs/acceptance/x04`、`x05` 的历史 JSONL，而是**在本候选上重跑**。两个试点工程都以 `replace github.com/ggo-framework/ggo => /Users/rs/Desktop/project/gGo-framework` 指向当前仓库，因此重跑测的就是 `fafd081`。

## X-04 分布式五组 ×3（真实容器）

```bash
cd /Users/rs/Desktop/project/ggo-pilot-x04
go test -json -race -count=3 -timeout 900s \
  -run '^(TestRPCContract|TestBrokerContract|TestCacheContract|TestDistributedOrder|TestDistributedOperations)$' .
```

**rc=0**，run 动作 105，逐组：

| 组 | pass | fail |
|---|---:|---:|
| TestRPCContract | 27 | 0 |
| TestBrokerContract | 21 | 0 |
| TestCacheContract | 21 | 0 |
| TestDistributedOrder | 12 | 0 |
| TestDistributedOperations | 24 | 0 |

（`evidence/r3-stage6-x04-rerun.jsonl`、`.rc`）

与 `docs/acceptance/x04/x04-verdict.md` 记录的计数**逐组一致**。该文件记录试点 checkout 为 `60cf49b`；本候选与 60cf49b 的差异仅 `examples/ruoyi/*` 与 evals 夹具（9 文件），不触及 core/kit，且本轮实测已直接覆盖 `fafd081`。

容器版本核对（`podman exec` 实读）：

- `nats-server: v2.10.29`（nats:2.10-alpine，-js）
- `Redis server v=7.4.12`（redis:7-alpine）
- `PostgreSQL 17.12 on aarch64-unknown-linux-musl`

与证据声明的版本完全一致。

## X-05 第三方中间件兼容（两组件）

```bash
cd /Users/rs/Desktop/project/ggo-compat/mw-broker && go test -json -race -count=3 -timeout 300s .
cd /Users/rs/Desktop/project/ggo-compat/mw-cache  && go test -json -race -count=3 -timeout 300s .
```

| 组件 | rc | pass | fail |
|---|---|---:|---:|
| mw-broker（NATS JetStream 消费侧） | 0 | 15 | 0 |
| mw-cache（Redis 旁路缓存） | 0 | 15 | 0 |

四类行为（auth_reject / cancel_propagation / error_recorded_once / response_status）各三轮通过。见 `evidence/r3-stage6-x05-*.jsonl`。

> 计数差异：组件报告写「pass 动作 16」，本轮解析为 15。16 把 `run` 动作也计入了。属记账口径问题，不影响结论（见 D-R3-05）。

## 六类事务行为

`go test -race -count=3 ./kit/data -run '^(TestWithinTx…|TestPanicCleanup|TestExecutorFallback|TestNewTxManagerRequiresDB)$'` → **18 pass / 0 fail**（`evidence/r3-stage3-tx6.txt`）。

覆盖：提交复用、错误回滚、panic 回滚并重抛、panic 后清理、执行器回退、非法构造。

**边界**：该 18/18 跑在 **SQLite（modernc 驱动）** 上。按 `docs/ecosystem-reuse.md`，SQLite 通过不能外推到 PostgreSQL/pgx。

### 真实驱动（PostgreSQL + pgx，独立业务工程）

- 工程：`/Users/rs/Desktop/project/ggo-pilot-b3`（module `example.com/ggo-pilot-b3`，replace 本仓）
- 组合：Go 1.27.5 + pgx v5.7.6（`database/sql` stdlib）+ PostgreSQL 17.12（podman `x04-pg`）
- 命令：`go test -json -race -count=3 -run '^TestStoreContract$' ./...`
- 结果：rc=0；6 子用例 ×3 = **18 pass / 0 fail**（提交、返回错误、panic、取消、重复提交、并发条件写），每例检查真实行数、最终状态与连接归还
- 证据：`evidence/b3-store-contract.jsonl`、`evidence/b3-store-contract.md`

**结论**：B3「真实驱动六类事务 18/18」由 UNKNOWN 改为 **PASS**，限定上述版本组合；跨主机与 TLS 仍未覆盖。

## 分布式判据逐条

| 判据 | 结论 |
|---|---|
| 五组各三轮、三条同名 pass | PASS（本轮实测 5/5） |
| 同幂等请求并发 100 次仅一次业务效果 | PASS（TestDistributedOrder） |
| 重复投递不产生重复效果 | PASS（同 MsgId/event_id ×100） |
| 100 次旧值回填不覆盖新值 | PASS（gen4 ×100 全拒，raw 仍 gen5） |
| 跨租户错误读取 0 | PASS（50 轮交替读 + 邻居租户统计不变） |
| 100 次缓存旧值回填 | PASS |
| 节点故障后恢复 | PASS（API/消费者切走恢复 105ms 处理完；NATS 重启 45s 内补投） |
| 已确认写入丢失 0 | PASS（试点内断言） |
| 未提交事务外部副作用 0 | PASS（outbox 事务回滚 → orders 0） |
| 跨主机/网络分区 | **UNKNOWN**：单机 podman，非多节点 |
| TLS 证书轮换 | **N/A（本轮）**：明文回环，判据允许留痕 |

## 生态推广边界

结论只适用于 **gRPC-Go + NATS JetStream 2.10.29 + Redis 7.4.12 + PostgreSQL 17.12 + go-redis v9 + nats.go v1.46.1** 这一个组合。不得推广为「支持所有 MQ/缓存/ORM」。
