# 删除任务时同时删除运行记录实现计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 删除任务时在同一事务内删除该任务的全部运行记录及运行日志，并在存在运行中 run 时返回 409 拒绝删除。

**Architecture:** `store.SoftDeleteTask` 改为在事务内检查 `running` run、软删除任务、收集日志路径、删除全部 `task_runs` 和 `checkin_sites`，返回日志相对路径列表；`service.DeleteTask` 在事务成功后尽力删除对应日志文件。HTTP API 复用现有 `store.ErrConflict` → `409 conflict` 映射，不新增接口。

**Tech Stack:** Go 1.27、modernc.org/sqlite（SQLite WAL、`_txlock=immediate`）、Gin。

**Spec:** `docs/superpowers/specs/2026-12-16-delete-task-runs-design.md`

## Global Constraints

- 删除任务时若该任务存在 `status = 'running'` 的 `task_runs`，必须返回 `store.ErrConflict`，事务回滚，任务、运行记录和日志文件都不得修改。
- 不存在 running run 时，任务软删除（`deleted_at` 设置、`enabled=0`、`revision` 递增）与删除该任务全部 `task_runs`、清理 `checkin_sites` 映射必须在同一个事务内完成。
- 事务提交后才删除日志文件；单个日志删除失败记录 `s.logger.Warn("remove run log", "path", path, "error", err)`，不影响删除成功结果。
- `DELETE /api/v1/tasks/{id}` 成功返回 `204`；任务不存在或已删除返回 `404`；存在运行中 run 返回 `409 conflict`；不新增 API 路径或请求字段。
- 保持现有软删除任务名复用语义、运行保留策略和其他任务操作行为不变。

## Review Focus

1. 任务存在 running run 时删除必须失败且不产生任何部分修改（Task 1、Task 2、Task 3 覆盖）。
2. 删除任务时所有状态（queued/succeeded/failed/skipped/canceled）的 `task_runs` 都被清理，而不是仅取消 queued 状态（Task 1 覆盖）。
3. 删除后日志文件同步移除；日志删除失败不影响业务删除成功（Task 2 覆盖）。
4. 任务删除后 API 查询任务返回 404、按 task_id 查询运行记录为空、Dispatcher 不会继续领取或写回已删除运行（Task 1、Task 3 覆盖）。
5. Checkin 映射清理和重复删除/不存在任务仍返回 404，不破坏现有行为（Task 1、Task 2 覆盖）。

---

### Task 1: Store 事务化删除任务与运行记录

**Files:**
- Modify: `internal/store/sqlite.go`
- Create: `internal/store/delete_task_test.go`

**Interfaces:**
- Consumes: 现有 `rowScanner`/事务写法、`task_runs` 与 `checkin_sites` 表、`store.ErrNotFound`、`store.ErrConflict`。
- Produces:
  - `func (s *SQLiteStore) SoftDeleteTask(ctx context.Context, id string, now time.Time) ([]string, error)`

- [ ] **Step 1: 写失败测试**

创建 `internal/store/delete_task_test.go`，复用同包 `newTestStore`、`newTestTask`、`newRun`（位于 `store_test.go`）：

```go
func TestSoftDeleteTaskDeletesRunsAndReturnsLogPaths(t *testing.T) {
    ctx := context.Background()
    st := newTestStore(t)
    now := time.Now().UTC().Truncate(time.Millisecond)
    task := newTestTask(t, now.Add(time.Minute))
    if err := st.CreateTask(ctx, task); err != nil { t.Fatal(err) }

    queued := newRun(t, task, now)
    if err := st.CreateManualRun(ctx, queued, 0, 100); err != nil { t.Fatal(err) }
    // 再创建一条 claims 为 running 后 FinishRun 为 succeeded 且带 log_path 的运行
    // （可直接使用 newRun + CreateManualRun + ClaimNextRun + FinishRun(LogPath: "2026/12/16/done.log")）
    // 断言 SoftDeleteTask 返回 []string{"2026/12/16/done.log"} 且 err == nil
    // 断言 GetTask(task.ID) == ErrNotFound；ListRuns(RunFilter{TaskID: task.ID}) Total == 0
    // 断言 checkin_sites 中 task_id 记录不存在；重复调用 SoftDeleteTask 返回 ErrNotFound
}
```

再增加 `TestSoftDeleteTaskRejectsRunningRun`：创建任务 + 一条 `CreateManualRun`，调用 `st.ClaimNextRun(ctx, now.Add(time.Hour))` 使其变为 running；调用 `SoftDeleteTask` 断言返回 `ErrConflict` 且返回路径为 nil；断言 `GetTask(task.ID)` 仍可读取且 `deleted_at`/`Enabled` 未被删除流程修改；断言 `ListRuns(task_id)` 仍包含该 running run；用 `FinishRun` 将其标记 `succeeded` 后再 `SoftDeleteTask` 成功并返回 nil/空路径列表，且运行记录和任务均不可查询。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/store -run TestSoftDeleteTask -v`
Expected: FAIL，`SoftDeleteTask` 返回值数量不匹配或 `task_runs` 未被删除。

- [ ] **Step 3: 实现 Store 事务**

修改 `internal/store/sqlite.go` 的 `SoftDeleteTask` 签名和实现：

1. 在 `BEGIN IMMEDIATE` 事务内先查询任务是否存在且 `deleted_at IS NULL`；不存在或已删除返回 `ErrNotFound`。
2. 查询 `SELECT COUNT(*) FROM task_runs WHERE task_id = ? AND status = 'running'`；`> 0` 时返回 `ErrConflict`（回滚，不修改任何记录）。
3. 更新任务 `deleted_at`、`updated_at`、`enabled = 0`、`revision = revision + 1`。
4. 查询并收集 `SELECT log_path FROM task_runs WHERE task_id = ? AND log_path <> '' ORDER BY created_at, id`，忽略空路径。
5. 执行 `DELETE FROM task_runs WHERE task_id = ?`。
6. 执行 `DELETE FROM checkin_sites WHERE task_id = ?`。
7. 提交事务并返回收集到的 `[]string`（无日志时返回 nil 或空切片均可）。
- 事务内所有错误都回滚并包装合适的错误上下文；保留 `ClaimNextRun` 中针对 `deleted_at` 的防御分支不变。

- [ ] **Step 4: 运行测试确认通过**

Run: `go test ./internal/store -run TestSoftDeleteTask -v && go test ./internal/store -count=1`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add internal/store/sqlite.go internal/store/delete_task_test.go
git commit -m "fix: delete task runs atomically with task"
```

---

### Task 2: Service 日志清理与运行中冲突处理

**Files:**
- Modify: `internal/service/tasks.go`
- Test: `internal/service/service_test.go`（或新建 `internal/service/delete_task_test.go`）

**Interfaces:**
- Consumes: `SQLiteStore.SoftDeleteTask(ctx, id, now) ([]string, error)`、`logfile.Remove(logDir, relPath) error`。
- Produces: `Service.DeleteTask` 对 `ErrNotFound`/`ErrConflict` 透传；成功时删除日志文件并记录删除日志。

- [ ] **Step 1: 写失败测试**

在 `internal/service/delete_task_test.go`（复用 `newTestService(t)` 与 `clock.Fake`）增加：

- `TestDeleteTaskRemovesRunsAndLogs`：
  - `svc, clk := newTestService(t)`；通过 `svc.CreateTask(ctx, shellTaskInput())` 创建任务。
  - 用 `svc.TriggerTask(ctx, task.ID)` 创建 queued run `r1`；调用 `svc.store.ClaimNextRun(ctx, clk.T)` 领取 `r1`，再调用 `svc.store.FinishRun(ctx, r1.ID, store.RunFinish{Status: model.RunSucceeded, FinishedAt: clk.T, LogPath: "2026/12/16/run-1.log"})` 使其成为带日志路径的终态 run；在 `filepath.Join(svc.cfg.LogDir, "2026/12/16/run-1.log")` 创建日志文件（`os.MkdirAll` + `os.WriteFile`）。
  - 再调用 `svc.TriggerTask(ctx, task.ID)` 创建第二个 queued run `r2`。
  - 调用 `svc.DeleteTask(ctx, task.ID)` 期望成功。
  - 断言 `svc.GetTask` 返回 `store.ErrNotFound`；`svc.GetRun` 对 `r1`/`r2` 均返回 `store.ErrNotFound`；日志文件 `os.Stat` 返回 `os.ErrNotExist`。
- `TestDeleteTaskRejectsRunningRun`：
  - 创建任务并用 `svc.TriggerTask` 创建 run；调用 `svc.store.ClaimNextRun(ctx, clk.T)` 使其变为 running；调用 `svc.store.SetRunLogPath(ctx, run.ID, "2026/12/16/running.log")` 并创建对应日志文件；
  - 调用 `svc.DeleteTask` 断言 `errors.Is(err, store.ErrConflict)`；
  - 断言 `svc.GetTask` 仍成功、`svc.GetRun` 仍返回 running 状态、日志文件仍存在。
- `TestDeleteTaskIgnoresLogRemoveFailure`：创建任务并创建 run，FinishRun 时将 `LogPath` 设为 `"../escape.log"`（`logfile.Resolve` 会失败）；调用 `DeleteTask` 仍返回 nil，任务和运行记录已删除（验证尽力清理不影响业务删除）。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/service -run TestDeleteTask -v`
Expected: FAIL，`DeleteTask` 未处理新返回值或运行记录/日志未删除。

- [ ] **Step 3: 实现 Service**

修改 `internal/service/tasks.go` 的 `DeleteTask`：

```go
paths, err := s.store.SoftDeleteTask(ctx, id, now)
if err != nil {
    return err
}
for _, path := range paths {
    if err := logfile.Remove(s.cfg.LogDir, path); err != nil {
        s.logger.Warn("remove run log", "path", path, "error", err)
    }
}
s.logger.Info("task deleted", "task_id", id, "removed_logs", len(paths))
s.wakeDispatcher()
return nil
```

（确保导入 `tickd/internal/logfile`；`ErrConflict` 不在 service 层转换，交由 HTTP 层映射 409。）

- [ ] **Step 4: 运行测试确认通过**

Run: `go test ./internal/service -run TestDeleteTask -v && go test ./internal/service -count=1`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add internal/service/tasks.go internal/service/delete_task_test.go internal/service/service_test.go
git commit -m "fix: remove run logs when deleting task"
```

---

### Task 3: HTTP API 测试与文档同步

**Files:**
- Modify: `internal/httpapi/api_test.go`
- Modify: `docs/api.md`
- Modify: `docs/design.md`

**Interfaces:**
- Consumes: `DELETE /api/v1/tasks/{id}`、`service.DeleteTask`、`handle` 现有错误映射 `store.ErrConflict → 409 conflict`。
- Produces: 删除任务行为文档与 204/409/404 端到端测试。

- [ ] **Step 1: 写失败 HTTP 测试**

在 `internal/httpapi/api_test.go`（或新建 `internal/httpapi/delete_task_test.go`）新增测试 helper：

```go
func newTestRouterWithStore(t *testing.T, opts ...func(*config.Config)) (*gin.Engine, *service.Service, *store.SQLiteStore)
```

让现有 `newTestRouterWithPasswordChange` 内部复用该 helper（保持两个现有 `newTestRouter*` 签名不变），返回已打开的 `*store.SQLiteStore`。然后增加测试：

- 创建任务（`taskBody("delete-runs")`），调用 `/tasks/{id}/run` 得到 queued run；调用 `DELETE /api/v1/tasks/{id}` 期望 `204`；随后 `GET /api/v1/tasks/{id}` 期望 `404`，`GET /api/v1/runs/{run_id}` 期望 `404`，`GET /api/v1/runs?task_id={id}` 返回 `total == 0`。
- 创建任务并触发 run，使用 `st.ClaimNextRun(ctx, time.Now().UTC().Add(time.Hour))` 将其置为 running；调用 `DELETE /api/v1/tasks/{id}` 期望 `409` 且响应 `error.code == "conflict"`；随后 `GET task` 仍为 200、`GET run` 仍为 200；用 `st.FinishRun` 将其完成后再 `DELETE` 期望 `204`。
- 再次删除同一任务期望 `404`。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/httpapi -run TestDeleteTask -v`
Expected: FAIL，删除后运行记录仍可查询或 running 删除未返回 409。若失败原因只是 Task 1/Task 2 尚未完成，先完成前置任务；HTTP 层继续使用 `h.fail` → `respondError` 的现有 `store.ErrConflict` → `409 conflict` 映射，不新增 handler 特判。

- [ ] **Step 3: 更新文档**

更新 `docs/api.md` 的「删除任务」：

> 删除任务并同时删除该任务的全部运行记录和日志文件，返回 `204`。若存在运行中的运行，返回 `409 conflict`，需先取消运行或等待结束后再删除；任务删除后按任务查询运行记录不再返回历史记录。

更新 `docs/design.md`：

- 任务变更语义表「删除」行改为：软删除任务并删除其全部运行记录与日志；存在 running run 时返回 `409 conflict`，任务与运行保持不变。
- Dispatcher 流程中 `task_deleted` 分支标注为对历史残留/异常状态的防御处理。
- 6.10 数据清理补充：删除任务时立即删除其 `task_runs` 与日志文件；保留期清理继续处理其他任务的终态运行。
- 如有「删除任务不删除运行记录」相关描述一并修正。

- [ ] **Step 4: 验证与全量测试**

Run: `gofmt -l . && go vet ./... && go test -race ./... && git diff --check`
Expected: `gofmt`/`git diff --check` 无输出，vet/test 全部通过。

- [ ] **Step 5: 提交**

```bash
git add internal/httpapi/api_test.go internal/httpapi/delete_task_test.go docs/api.md docs/design.md
git commit -m "docs: document task deletion removes runs and logs"
```

（如测试全部写在 `api_test.go`，则 `git add` 不要包含不存在的 `delete_task_test.go`。）
