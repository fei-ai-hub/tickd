# 删除任务时同时删除运行记录设计

日期：2026-12-16
状态：待批准

## 背景与意图

当前删除任务（`DELETE /api/v1/tasks/{id}`）只软删除任务：任务从列表隐藏，排队中的运行被标记为 `canceled`，已完成、已取消、跳过和运行中的运行记录全部保留，对应日志文件也保留。用户希望删除任务后，不再保留该任务的运行记录。

本次改动让删除任务同时删除该任务的全部 `task_runs` 记录及对应日志文件；任务本身仍保持现有软删除语义（`deleted_at`），不影响任务名复用、审计或历史数据迁移。

## 目标与非目标

目标：

- 删除任务时，在一个事务内删除该任务的全部运行记录（不区分终态/排队/跳过/取消）。
- 同步删除这些运行记录对应的日志文件；文件删除失败记录警告，不阻塞任务删除，遗留孤儿日志由现有启动孤儿清理兜底。
- 若任务当前存在 `running` 状态的运行，拒绝删除并返回 `409 conflict`，要求先取消运行或等待结束后再删除。
- 保持现有任务软删除、Checkin 映射清理和任务名称复用语义。
- 更新 Store/Service 测试与 API/设计文档。

非目标：

- 不清理 notify-hub 中已经发送的历史通知记录。
- 不修改运行历史保留策略（`TICKD_RETENTION_DAYS` / `TICKD_MAX_RUNS_PER_TASK`）、日志目录结构或其他 API 行为。
- 不改变任务已软删除后的历史遗留数据迁移；已有软删除任务的残留运行记录仍由原保留策略清理。
- 不增加前端新页面或新 API。

## 方案选择

- **A（采用）**：删除任务时检查是否存在 `running` run；存在则返回 `409 conflict` 并保持任务与运行不变；否则在同一事务内软删除任务、删除该任务所有 `task_runs` 并清理 `checkin_sites` 映射，事务提交后删除对应日志文件。
- **B**：删除任务时取消运行中的 run 并立即删除记录。需要处理运行进程终止、日志写入竞态和告警时序，复杂度和出错面明显更高。
- **C**：保留任务删除但后台异步清理运行记录。用户删除后仍可能查询到记录，且需要额外清理任务和状态。

选择 A：满足“删除任务后不保留运行记录”，同时通过拒绝运行中任务删除避免删除后仍有 worker 写回不存在的 run/日志。HTTP 层复用现有 `store.ErrConflict` → `409 conflict` 映射。

## 详细设计

### Store

修改 `internal/store/sqlite.go` 中 `SoftDeleteTask`：

```go
func (s *SQLiteStore) SoftDeleteTask(ctx context.Context, id string, now time.Time) ([]string, error)
```

在 `BEGIN IMMEDIATE` 事务内按顺序执行：

1. 查询任务 `deleted_at`：不存在或已删除返回 `ErrNotFound`（沿用现有行为）。
2. 查询 `SELECT COUNT(*) FROM task_runs WHERE task_id = ? AND status = 'running'`；大于 0 返回 `store.ErrConflict`，事务回滚，不修改任务或运行。
3. 更新任务为软删除：`deleted_at = now, updated_at = now, enabled = 0, revision = revision + 1`，条件 `id = ? AND deleted_at IS NULL`。
4. 查询 `SELECT log_path FROM task_runs WHERE task_id = ? AND log_path <> ''` 收集待删除日志相对路径。
5. `DELETE FROM task_runs WHERE task_id = ?` 删除该任务全部运行记录。
6. `DELETE FROM checkin_sites WHERE task_id = ?`（沿用现有映射清理）。
7. 提交事务并返回日志相对路径列表。

事务由 SQLite `_txlock=immediate` 保证与 Dispatcher 领取运行串行化，避免检查无运行后又被并发领取的竞态；`CheckNextRun` 等删除后查询因 `deleted_at IS NOT NULL` 不再选取该任务。`ClaimNextRun` 中针对 `deleted_at` 的 `skipped(task_deleted)` 分支保持作为历史残留/防御逻辑。

### Service

修改 `internal/service/tasks.go` 的 `DeleteTask`：

- 调用 `paths, err := s.store.SoftDeleteTask(ctx, id, now)`；失败直接返回（`ErrNotFound` → 404，`ErrConflict` → 409）。
- 事务成功后遍历 `paths`，调用 `logfile.Remove(s.cfg.LogDir, path)`；删除失败记录 `s.logger.Warn("remove run log", "path", path, "error", err)`，不改变成功结果。
- 记录 `task deleted` 日志（可增加 `removed_logs` 数量），并 `s.wakeDispatcher()`。

### API 与文档

- `DELETE /api/v1/tasks/{id}` 路径与响应保持不变，成功 `204`；任务不存在/已删除 `404`；存在运行中 run 返回 `409 conflict`。
- 更新 `docs/api.md` 删除任务说明：删除任务同时删除全部运行记录和日志；运行中需先取消或等待结束，否则 `409`。
- 更新 `docs/design.md` 任务变更语义、数据清理和运行状态相关说明；更新 `README`（如有删除行为描述）。

## 影响范围

- `internal/store/sqlite.go`
- `internal/service/tasks.go`
- `internal/store/store_test.go` 或新增删除测试
- `internal/service/service_test.go` 或新增删除测试
- `internal/httpapi/api_test.go`（补充 204/409 端到端断言，如需要）
- `docs/api.md`、`docs/design.md`

## 测试策略

- Store：创建任务及多条运行（含 queued、终态、带 `log_path`），`SoftDeleteTask` 返回对应日志路径、任务不可再查询、该任务 `task_runs` 为 0、`checkin_sites` 映射已删除。
- Store：存在 `running` run 时 `SoftDeleteTask` 返回 `ErrConflict`，任务仍存在且运行记录数量不变；将其变为终态后再次删除成功并清理运行记录。
- Service：创建任务、产生运行和日志文件，`DeleteTask` 后任务与运行记录均不存在、日志文件被删除；存在 `running` run 时 `DeleteTask` 返回 `ErrConflict` 且任务/运行/日志保持。
- HTTP API：`DELETE /tasks/{id}` 成功返回 `204` 并删除运行记录；运行中返回 `409 conflict`，任务仍可查询。
- 全量 `gofmt -l .`、`go vet ./...`、`go test -race ./...`。
