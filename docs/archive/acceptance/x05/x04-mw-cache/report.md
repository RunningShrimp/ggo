# x04-mw-cache 组件兼容报告（Redis 旁路缓存中间件）

- 模块：`example.com/x04-compat/mw-cache`（第三方证据按 scripts/verify_compat.sh 口径）
- 版本组合：gGo **v0.1.0**（replace 本地 checkout）· Redis 服务端 **7.4.12**（docker.io/library/redis:7-alpine，127.0.0.1:16379）· go-redis 客户端 **v9** · Go **go1.27.3 darwin/arm64**
- 判定依据：docs/ecosystem-reuse.md F；数据库验证属 Phase 6 E，不重复计入 F（本组件为缓存，不是数据库）
- 适用范围：仅本版本组合；升级任一组件须重跑本合同

## 执行命令与结果

```
go test -json -race -count=3 -timeout 300s .   # 2026-12-14
```

- 退出码 0；pass 动作 **16** = 15 个用例 pass（父 + 四子测试 ×3 轮）+ 1 个包级 pass；fail 动作 **0**。
- 原始 JSONL：`contract-count3.jsonl`（同目录）。

## 四类行为判定

| 检查 | 行为证据（全部 3 轮通过） |
|---|---|
| auth_reject | 空租户 → `core.KindForbidden`（MW_TENANT_REQUIRED）；跨租户零串扰：tenant-a 写入后 tenant-b 读同逻辑键 = miss（键命名空间 `mwcache:<tenant>:<key>`），不返回他人载荷 |
| cancel_propagation | 已取消 ctx 调用 Get → Redis 操作中止，返回 `KindUnavailable`（MW_CANCELED 语义类） |
| error_recorded_once | 同键回源失败 10 并发 → fetcher 每次都执行（10 次，错误向每个调用方返回），但失败登记 `FetchErrs`=1（同键 once-guard，供记录器去重） |
| response_status | source 口径：hit/miss→200、fallback→503；实测 miss（回源 fresh）→ 再次读 hit（不再 fetch） |

## 失败样本与回退方式

- 未发现失败样本（3 轮全过）。回退：缓存可整体绕过（直读回源路径），受回源并发上限约束；不将持久数据迁入缓存语义。