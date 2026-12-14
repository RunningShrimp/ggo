# B3 · 真实驱动六类事务（PostgreSQL + pgx）

- 日期：2026-12-14
- 工程：`/Users/rs/Desktop/project/ggo-pilot-b3`（独立 module，`replace github.com/RunningShrimp/ggo =>` 本仓）
- 组合：Go 1.27.5；pgx v5.7.6（`database/sql` stdlib 适配）；PostgreSQL 17.12（podman `x04-pg`，127.0.0.1:15432）
- 表：`b3_orders(id text primary key, status text, amount integer, version integer, updated_at timestamptz)`
- 命令：`go test -json -race -count=3 -run '^TestStoreContract$' ./...`
- 结果：rc=0；6 个子用例 ×3 = **18 pass / 0 fail**（原始 JSONL：`b3-store-contract.jsonl`）
- 子用例：Commit / ReturnError / Panic / Cancel / DuplicateSubmit / ConditionalWrite
- 每例断言：真实行数、最终状态、连接归还（`db.Stats().InUse` 回 0）；DuplicateSubmit 20 并发仅 1 成功；ConditionalWrite 两并发恰一成功一冲突
- 未覆盖：跨主机、TLS、连接池上限压测；结论只适用于上述版本组合
