# 02 · 需求追溯矩阵（R2 阶段 1）

## TODO/FIXME 全量扫描

命令：`grep -rn 'TODO\|FIXME\|XXX\|HACK' --include='*.go' .`（排除 testdata 与 .gomodcache）。

- 非测试 Go 代码命中 2 处：`analyzer/rules.go:572`、`analyzer/rules.go:605`——均为 GGO005 规则 Doc 文本中对 `context.TODO()` 检测规则的说明文字，非未完成工作。
- **真实未完成项：0。**（evidence/r2-stage1-todo-scan.txt）

## 队列状态核对（docs/agent-queue.md，任务状态唯一来源）

- 统计（扫描时点）：**32 DONE / 9 WAIT / 0 TODO / 0 DOING / 0 BLOCKED**。
- 9 个 WAIT 逐条核对：P6-06（M9 生产条件）、X-03、X-04、X-05、X-06、X-08、X-09、X-10、X-11——全部为「外部真实环境 / 第三方同意 / 用户授权」类，与 R1 判定一致；无应以本地手段推进而停滞的任务。
- X-07（AI 友好度实测）已于本日完成 v2 窗口并 DONE（H033）；X-PUB 发布仍待用户提供 git remote 与发布授权。

## 重点排查结果（开发声明之外的反向核对）

| 排查项 | 方法 | 结果 |
|---|---|---|
| 硬门禁五命令 | 阶段 2 全量复跑 | 全绿（见 03） |
| 依赖三规则 | go list 管道三命令 | DEP1/DEP2/DEP3 全 OK |
| 未跟踪文件 | git status | 跟踪文件干净；未跟踪仅 docs/ 验收产物与建议文件，不进 manifest、不影响构建 |
| 队列与代码一致性 | DONE 任务抽查（P7-01/P7-02/X-07 提交链） | beb9bb0→694ab15→a499a89 链完整，工作树净 |
