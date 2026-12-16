# 任务告警开关与运行告警状态实现计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 为任务增加默认开启的 `alert_enabled` 开关，并持久化、展示每次运行的告警汇总状态与 Webhook/notify-hub 逐目标投递结果。

**Architecture:** `tasks.alert_enabled` 控制任务是否触发告警，运行快照保存开关；`task_runs.alert_status` 保存汇总状态，`run_alert_deliveries` 按 `(run_id,target)` 保存投递明细；`alert.Dispatcher` 通过结果回调和 `Trigger` 辅助函数驱动状态流转并在 Service 中落库；HTTP API 暴露任务开关、运行告警状态和详情明细；Web UI 在任务表单和运行页面展示。

**Tech Stack:** Go 1.27、modernc.org/sqlite、Gin、原生 ES2020 Web UI、Playwright UI E2E。

**Spec:** `docs/superpowers/specs/2026-12-16-task-alert-toggle-run-status-design.md`

## Global Constraints

- `tasks.alert_enabled` 默认 `true`（数据库 `INTEGER NOT NULL DEFAULT 1`）；创建任务省略 `alert_enabled` 时为 `true`；已有任务迁移后保持开启；Checkin 生成任务沿用默认开启；修改任务告警开关不影响在途运行快照，后续新运行使用新值。
- 告警运行快照 `RunSnapshot.AlertEnabled *bool`：新快照写入任务当前值；旧快照缺字段按 `true` 处理。
- 告警状态固定值：汇总 `alert_status` 为 `""`/`disabled`/`unconfigured`/`pending`/`sent`/`partial`/`failed`/`dropped`；目标投递状态为 `success`/`failed`/`dropped`；目标固定为 `webhook`、`notify_hub`。
- 任务关闭告警时，`run_failed`（含 `timed_out`）和 `run_interrupted` 不入队并记录 `disabled`；任务开启但无启用目标时记录 `unconfigured`；有目标时先记录 `pending` 并入队；队列满丢弃记录 `dropped`；投递完成按全部成功 `sent`、部分成功 `partial`、全失败/空结果 `failed` 聚合。
- 告警仍为异步、非阻塞、有界重试；目标错误/结果不得包含发送密钥、请求体或完整响应体；错误文本写入数据库前截断到最多 1024 个字符；异步回写运行已被删除时直接成功忽略，不报外键错误。
- 保持现有 Webhook/notify-hub 请求格式、重试、指标、任务删除事务和运行状态机不变；不新增告警目标类型或第三方 Go 依赖。

## Review Focus

1. 任务关闭告警或旧快照缺少 `alert_enabled` 的行为：关闭不触发，旧快照按开启处理；`run_interrupted` 仍受全局 `TICKD_ALERT_ON_INTERRUPTED` 约束（Task 1、Task 4 覆盖）。
2. 异步结果在任务/运行被删除后到达，或重复回调 upsert 时，不得报外键错误、不得产生孤儿明细、不得破坏最终聚合状态（Task 2、Task 3、Task 4 覆盖）。
3. 队列满丢弃新旧载荷都应回写 `dropped` 和明细，且不改变原有 Enqueue 返回值/指标/队列语义（Task 3 覆盖）。
4. 运行列表只返回汇总 `alert_status`、详情返回按固定顺序排列的 `alert_deliveries`，且无告警记录的运行不出现虚假状态或泄漏错误详情到列表/日志（Task 2、Task 5、Task 6 覆盖）。
5. 任务开关在表单默认勾选、编辑回填、API 默认与 PATCH 持久化；运行详情在登出/切换时清空告警明细，避免残留到下一个运行（Task 5、Task 6 覆盖）。

---

### Task 1: 模型、迁移、任务告警开关与快照

**Files:**
- Modify: `internal/model/model.go`
- Create: `internal/model/alert.go`
- Create: `internal/store/migrations/008_task_alerts.sql`
- Modify: `internal/store/sqlite.go`
- Modify: `internal/snapshot/snapshot.go`
- Test: `internal/store/task_alert_test.go`、`internal/snapshot/snapshot_test.go`
- Test helper updates: `internal/store/store_test.go`、`internal/runner/runner_test.go`、`internal/scheduler/scheduler_test.go`

**Interfaces:**
- Consumes: 现有迁移嵌入 `//go:embed migrations/*.sql`、task CRUD SQL 和 `snapshot.Build`。
- Produces:
  - `model.Task.AlertEnabled bool`
  - `model.RunSnapshot.AlertEnabled *bool`（json `alert_enabled,omitempty`）
  - `model.TaskRun.AlertStatus AlertStatus`
  - `type AlertStatus string` 常量：`AlertStatusNone = ""`、`AlertStatusDisabled = "disabled"`、`AlertStatusUnconfigured = "unconfigured"`、`AlertStatusPending = "pending"`、`AlertStatusSent = "sent"`、`AlertStatusPartial = "partial"`、`AlertStatusFailed = "failed"`、`AlertStatusDropped = "dropped"`
  - `type AlertDeliveryStatus string` 常量：`AlertDeliverySuccess = "success"`、`AlertDeliveryFailed = "failed"`、`AlertDeliveryDropped = "dropped"`
  - `type RunAlertDelivery struct { RunID, Target string; Status AlertDeliveryStatus; Error string; UpdatedAt time.Time }`

- [ ] **Step 1: 写失败测试**

创建 `internal/store/task_alert_test.go`：

```go
func TestTaskAlertEnabledRoundTrip(t *testing.T) {
    ctx := context.Background()
    st := newTestStore(t)
    now := time.Now().UTC().Truncate(time.Millisecond)
    task := newTestTask(t, now.Add(time.Minute))
    task.AlertEnabled = false
    if err := st.CreateTask(ctx, task); err != nil { t.Fatal(err) }
    got, err := st.GetTask(ctx, task.ID)
    if err != nil || got.AlertEnabled { t.Fatalf("got=%+v err=%v", got, err) }
    got.AlertEnabled = true
    if err := st.UpdateTask(ctx, got, got.Revision, got.NextRunAt, "", now); err != nil { t.Fatal(err) }
    again, err := st.GetTask(ctx, task.ID)
    if err != nil || !again.AlertEnabled { t.Fatalf("again=%+v err=%v", again, err) }
}
```

再覆盖：`ListTasks` summary 包含 `AlertEnabled`；查询 `PRAGMA table_info(tasks)` 中 `alert_enabled` 默认值为 `'1'`；`task_runs.alert_status` 默认 `''`；`run_alert_deliveries` 存在列 `run_id,target,status,error,updated_at`，复合主键 `(run_id,target)`，外键指向 `task_runs(id) ON DELETE CASCADE`。

创建 `internal/snapshot/snapshot_test.go`：

```go
func TestBuildCapturesAlertEnabled(t *testing.T) {
    for _, enabled := range []bool{true, false} {
        task := &model.Task{ID: "task-1", Name: "t", Type: model.TaskTypeShell,
            Config: json.RawMessage(`{"command":"true"}`), TimeoutSeconds: 5, MaxAttempts: 1,
            RetryBackoffSeconds: 1, ConcurrencyPolicy: model.ConcurrencyForbid, AlertEnabled: enabled}
        raw, err := snapshot.Build(task)
        if err != nil { t.Fatal(err) }
        var got model.RunSnapshot
        if err := json.Unmarshal(raw, &got); err != nil { t.Fatal(err) }
        if got.AlertEnabled == nil || *got.AlertEnabled != enabled { t.Fatalf("snapshot = %s", raw) }
    }
    var legacy model.RunSnapshot
    if err := json.Unmarshal([]byte(`{"task_id":"old","task_name":"legacy"}`), &legacy); err != nil { t.Fatal(err) }
    if legacy.AlertEnabled != nil { t.Fatalf("legacy AlertEnabled = %v, want nil", *legacy.AlertEnabled) }
}
```

更新 `newTestTask`、`runnerTask`、`schedulerTask` 中的 `model.Task` 字面量增加 `AlertEnabled: true`，保持既有测试默认开启假设。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/store -run TestTaskAlertEnabledRoundTrip -v && go test ./internal/snapshot -v`
Expected: FAIL（`AlertEnabled`/`AlertStatus` 未定义，`snapshot` 测试编译失败）。

- [ ] **Step 3: 实现模型、迁移与 Store/快照**

- `internal/model/alert.go` 定义上述类型和常量；`model.go` 给 `Task` 增 `AlertEnabled bool`、`RunSnapshot` 增 `AlertEnabled *bool`、`TaskRun` 增 `AlertStatus AlertStatus`。
- 创建 `internal/store/migrations/008_task_alerts.sql`，内容严格使用设计文档中的 `ALTER TABLE tasks`、`ALTER TABLE task_runs` 与 `CREATE TABLE run_alert_deliveries` SQL（含 CHECK 与 `ON DELETE CASCADE`）。
- `internal/store/sqlite.go`：
  - `insertTaskTx` 列与参数增加 `alert_enabled`（`boolToInt(task.AlertEnabled)`）。
  - `UpdateTask` 的 `UPDATE tasks SET` 增加 `alert_enabled = ?` 并传 `boolToInt(task.AlertEnabled)`。
  - `taskSelect`、`taskSummarySelect` 的列列表增加 `alert_enabled`；`scanTask`、`scanTaskSummary` 增加 `alertEnabled int` 并 `task.AlertEnabled = alertEnabled != 0`。
- `internal/snapshot/snapshot.go`：取 `enabled := task.AlertEnabled` 并设置 `AlertEnabled: &enabled`。

- [ ] **Step 4: 运行测试确认通过**

Run: `go test ./internal/store ./internal/snapshot -v && go test ./... -count=1`
Expected: PASS（如既有测试因 `AlertEnabled` 默认值假设失败，按上面步骤补齐测试 task 字面量）。

- [ ] **Step 5: 提交**

```bash
git add internal/model/model.go internal/model/alert.go internal/store/migrations/008_task_alerts.sql \
  internal/store/sqlite.go internal/snapshot/snapshot.go internal/store/task_alert_test.go \
  internal/snapshot/snapshot_test.go internal/store/store_test.go internal/runner/runner_test.go \
  internal/scheduler/scheduler_test.go
git commit -m "feat: add task alert flag and run alert schema"
```

---

### Task 2: Store 运行告警状态与逐目标明细

**Files:**
- Modify: `internal/store/runs.go`
- Create: `internal/store/alert_deliveries.go`
- Test: `internal/store/alert_deliveries_test.go`

**Interfaces:**
- Consumes: `model.AlertStatus`、`model.AlertDeliveryStatus`、`model.RunAlertDelivery`、`runSelect`/`runSummarySelect`、`scanRun`/`scanRunSummary`。
- Produces:
  - `func (s *SQLiteStore) SetRunAlertStatus(ctx context.Context, runID string, status model.AlertStatus) error`
  - `func (s *SQLiteStore) RecordRunAlertOutcome(ctx context.Context, runID, reason string, deliveries []model.RunAlertDelivery) error`
  - `func (s *SQLiteStore) ListRunAlertDeliveries(ctx context.Context, runID string) ([]model.RunAlertDelivery, error)`
  - `model.TaskRun.AlertStatus` 在 GetRun 与 ListRuns 中读取返回。

- [ ] **Step 1: 写失败测试**

创建 `internal/store/alert_deliveries_test.go`，新增辅助（沿用 `newTestStore`/`newTestTask`/`newRun`）：

- `TestSetRunAlertStatusAndRunSelects`：创建任务、`CreateManualRun`；`SetRunAlertStatus(ctx, run.ID, model.AlertStatusPending)`；`GetRun` 返回 `AlertStatus == AlertStatusPending`；`ListRuns(RunFilter{TaskID: task.ID, Page:1, PageSize:20})` 返回同样状态；`SetRunAlertStatus(ctx, "missing", ...)` 返回 nil。
- `TestRecordRunAlertOutcomeAggregates`：创建任务和 `CreateManualRun`（得到 run.ID），表驱动调用 `RecordRunAlertOutcome`，每次调用后断言 `GetRun.AlertStatus` 及 `ListRunAlertDeliveries`：
  - 两条 `{webhook,success}`,`{notify_hub,success}` → `sent`，明细顺序 `webhook`、`notify_hub`，Error 空。
  - 一条 success 一条 failed(error `"boom"`) → `partial`，失败错误保留。
  - 两条 failed → `failed`。
  - 两条 dropped 且 reason `"queue_full"` → `dropped`。
  - 无结果 reason `"queue_full"` → `dropped`；无结果 reason `"disabled"` → `unconfigured`；无结果空 reason → `failed`。
  - 重复调用 upsert：先写入 webhook failed + notify_hub success（`partial`），再以同一 run 调用 webhook success + notify_hub success；断言明细仍各只有一条且均为 `success`、最终聚合 `sent`；另测只传 webhook success 更新已有 webhook failed 后聚合基于数据库全部明细行计算而非仅当前入参。
- `TestRecordRunAlertOutcomeTruncatesErrorAndIgnoresMissingRun`：failed error 长度 2048 个字符，保存后明细 Error 长度为 1024（rune 数）；调用不存在 runID 返回 nil，`ListRunAlertDeliveries` 返回空切片（非 nil）。
- `TestRunAlertDeliveriesCascadeOnTaskDelete`：写入 outcome 后 `SoftDeleteTask(ctx, task.ID, now)` 成功；`ListRunAlertDeliveries(ctx, run.ID)` 返回空切片（外键级联）。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/store -run 'TestSetRunAlertStatus|TestRecordRunAlertOutcome|TestRunAlertDeliveries' -v`
Expected: FAIL（方法未定义或 `alert_status` 未读取）。

- [ ] **Step 3: 实现 Store 读取与告警明细方法**

- `internal/store/runs.go`：`runSelect` 和 `runSummarySelect` 的 select 列增加 `alert_status`（放在 `cancel_requested` 之前，保持 select/scan 顺序一致）；`scanRun`、`scanRunSummary` 增加 `alertStatus string` 变量，扫描后 `run.AlertStatus = model.AlertStatus(alertStatus)`。
- 创建 `internal/store/alert_deliveries.go`：
  - `SetRunAlertStatus`：执行 `UPDATE task_runs SET alert_status = ? WHERE id = ?`；错误包装 `set run alert status: %w`；0 行不报错。
  - `RecordRunAlertOutcome`：开启事务；查询 `SELECT COUNT(*) FROM task_runs WHERE id = ?`，不存在时回滚并返回 nil；逐个 upsert `run_alert_deliveries`（`ON CONFLICT(run_id,target) DO UPDATE SET status=excluded.status, error=excluded.error, updated_at=excluded.updated_at`），错误文本先按 rune 截断到 1024；然后查询该 run 在 `run_alert_deliveries` 中全部状态行（按目标固定顺序或 SQL `SELECT status`）作为聚合依据：没有行时 `reason=="queue_full"` → `dropped`、`reason=="disabled"` → `unconfigured`、否则 `failed`；有行时全 success → `sent`、有 success 且非全 success → `partial`、全 dropped → `dropped`、否则 `failed`；更新 `task_runs.alert_status`；提交事务；错误包装含上下文。
  - `ListRunAlertDeliveries`：查询 `run_alert_deliveries WHERE run_id = ? ORDER BY CASE target WHEN 'webhook' THEN 0 WHEN 'notify_hub' THEN 1 ELSE 2 END, target`，返回非 nil 空切片、`UpdatedAt: timeFromMillis(updatedAt)`。
  - `truncateAlertError` 使用 `[]rune` 截断到 1024 字符。

- [ ] **Step 4: 运行测试确认通过**

Run: `go test ./internal/store -v && go test ./... -count=1`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add internal/store/runs.go internal/store/alert_deliveries.go internal/store/alert_deliveries_test.go
git commit -m "feat: persist run alert status and target deliveries"
```

---

### Task 3: Alert Dispatcher 结果回调、Targets 与 Trigger

**Files:**
- Modify: `internal/alert/alert.go`
- Create: `internal/alert/trigger.go`
- Test: `internal/alert/alert_results_test.go`、`internal/alert/trigger_test.go`（或追加到 `alert_test.go`）

**Interfaces:**
- Consumes: `model.AlertStatus` 常量、`Dispatcher.deliver`/`Enqueue`/`Queue`、`config.Config`。
- Produces:
  - `type TargetResult struct { Target string; Status string; Error string }`（Status 为 `success`/`failed`/`dropped`）
  - `type Outcome struct { Payload Payload; Results []TargetResult; Reason string }`
  - `type ResultHandler func(Outcome)`
  - `func (d *Dispatcher) SetResultHandler(handler ResultHandler)`
  - `func (d *Dispatcher) Targets() []string`
  - `type RunAlertStore interface { SetRunAlertStatus(ctx context.Context, runID string, status model.AlertStatus) error }`
  - `func Trigger(ctx context.Context, store RunAlertStore, d *Dispatcher, payload Payload, taskAlertEnabled bool, logger *slog.Logger)`
  - 原因常量 `ReasonQueueFull = "queue_full"`、`ReasonDisabled = "disabled"`。

- [ ] **Step 1: 写失败测试**

创建 `internal/alert/alert_results_test.go`：
- `TestDispatcherTargetsOrder`：无配置返回空；配置 Webhook 返回 `["webhook"]`；配置 Webhook+NotifyHub 返回 `["webhook","notify_hub"]`；仅 NotifyHub 返回 `["notify_hub"]`；`var d *Dispatcher; d.Targets()` 返回 nil 不 panic。
- `TestSetResultHandlerReceivesDeliveryOutcomes`：
  - 两个 `httptest` server：webhook 返回 200，notify-hub 返回 201 `{"status":"success"}`；`d.SetResultHandler` 捕获 `Outcome` 到 channel；调用 `d.deliver(context.Background(), payload)`；断言 `Reason==""`、`Results` 按 `webhook`,`notify_hub` 顺序且均为 `success`。
  - webhook 返回 500（用 `replaceWaitForRetry` 使重试不睡眠）且 notify-hub success：断言 webhook `failed`、notify_hub `success`，错误文本不含发送密钥 `"nh_send_test"` 或响应体 `"response-secret-body"`；服务器在响应体返回该文本。
- `TestQueueDropOutcome`：配置 Webhook+NotifyHub 并 `SetResultHandler`，填满 100 条队列后 `Enqueue` 新载荷成功；接收 channel 中的 `Outcome`：`Reason=="queue_full"`、被丢弃的旧载荷 Run.ID 正确、`Results` 为两目标各 `dropped` 且 error `alert queue full`；指标仍记录 dropped。另测空配置 Dispatcher `SetResultHandler` 后 `Enqueue` 返回 false 并收到 `Reason=="disabled"`、Results 为空。
- `TestTriggerStatusTransitions`（`internal/alert/trigger_test.go`）：用记录器实现 `RunAlertStore`（记录 `[]model.AlertStatus`）和真实 Dispatcher：
  - `taskAlertEnabled=false` → 只记录 `disabled`，不入队（queue len 0），即使 Dispatcher 有目标也不调用。
  - 启用但无目标 → 记录 `unconfigured`，queue len 0。
  - 启用且 Webhook 配置 → 记录 `pending`，`Enqueue` 成功且 queue len 1；store 写入错误不 panic 且继续入队（用会返回 error 的 fake store，logger 捕获警告可选）。
  - `Trigger` 对 nil Dispatcher 按无目标记录 `unconfigured`。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/alert -run 'TestDispatcherTargets|TestSetResultHandler|TestQueueDropOutcome|TestTriggerStatus' -v`
Expected: FAIL（新类型/方法未定义）。

- [ ] **Step 3: 实现 Alert 结果回调与 Trigger**

`internal/alert/alert.go`：
- 给 `Dispatcher` 增加 `handler atomic.Pointer[ResultHandler]`；`SetResultHandler` 非 nil 时存储其副本指针，nil 时清空；`emitOutcome(o Outcome)` 读取 handler，存在时用 defer recover 记录 `alert outcome handler panic recovered` 后调用。
- `Targets()`：nil 返回 nil；否则按顺序追加 `targetWebhook`（Webhook URL 非空）、`targetNotifyHub`（notifyHub Load 非 nil）。
- `deliver`：按当前启用目标构造 `targets` 和等长 `results`，goroutine 按下标写入 `TargetResult`（成功 `Status:"success"`；普通错误/panic/cancel `Status:"failed"` 且 Error 为 err/ recovered panic 文本）；`wg.Wait()` 后 `emitOutcome(Outcome{Payload: payload, Results: results, Reason: ""})`；保留日志和指标行为。
- `Enqueue`：保留队列逻辑与返回值；未启用时调用 `emitOutcome(Outcome{Payload: payload, Reason: ReasonDisabled})` 后返回 false；发生丢弃时构造 `Outcome{Payload: droppedPayload, Results: 每当前目标 {Status:"dropped", Error:"alert queue full"}, Reason: ReasonQueueFull}` 并 `emitOutcome`（旧载荷被腾位丢弃时通知旧 payload；新载荷最终入队失败时通知新 payload）。
- `internal/alert/trigger.go`：实现 `Trigger`：
  - `if taskAlertEnabled == false`：调用 store 设置 `model.AlertStatusDisabled`，返回。
  - `if len(d.Targets()) == 0`：设置 `model.AlertStatusUnconfigured`，返回。
  - 设置 `model.AlertStatusPending`；若 `d.Enqueue(payload)` 返回 false，则按当前 `len(d.Targets())` 为 0 设置 `unconfigured`，否则设置 `dropped`。
  - `setStatus` 辅助函数在 store 写入失败时用 `logger.Warn("set run alert status failed", "run_id", ..., "status", ..., "error", err)`，不中断流程；nil store 防御跳过。

- [ ] **Step 4: 运行测试确认通过**

Run: `go test ./internal/alert -v && go test ./... -count=1`
Expected: PASS（既有 alert/notifyhub 测试不回归）。

- [ ] **Step 5: 提交**

```bash
git add internal/alert/alert.go internal/alert/trigger.go internal/alert/alert_results_test.go \
  internal/alert/trigger_test.go
git commit -m "feat: expose alert targets and delivery outcomes"
```

---

### Task 4: Service/Runner 接入任务告警开关与结果落库

**Files:**
- Modify: `internal/service/service.go`
- Modify: `internal/service/tasks.go`
- Modify: `internal/service/runs.go`
- Create: `internal/service/alert_outcomes.go`
- Modify: `internal/runner/runner.go`
- Modify: `cmd/tickd/main.go`
- Test: `internal/service/task_alert_test.go`、`internal/runner/runner_alert_test.go`

**Interfaces:**
- Consumes: `alert.Trigger`、`alert.Outcome`、`store.RecordRunAlertOutcome`、`store.ListRunAlertDeliveries`、`alert.SetResultHandler`。
- Produces:
  - `CreateTaskInput.AlertEnabled *bool`、`UpdateTaskInput.AlertEnabled *bool`
  - `func (s *Service) RecordAlertOutcome(outcome alert.Outcome)`
  - `func (s *Service) ListRunAlertDeliveries(ctx context.Context, runID string) ([]model.RunAlertDelivery, error)`

- [ ] **Step 1: 写失败测试**

创建 `internal/service/task_alert_test.go`：
- `TestTaskAlertEnabledDefaultsAndUpdate`：`shellTaskInput()` 创建后 `task.AlertEnabled == true`；传 `AlertEnabled: &false` 创建后为 false；`UpdateTask` 用 `&true`/`&false` 切换并断言 `GetTask` 持久值；`TriggerTask` 生成的 `ConfigSnapshot` 中 `AlertEnabled` 指针与任务值一致。
- `TestRecordAlertOutcomeStoresDeliveries`：创建任务并 `TriggerTask` 得到 run；调用 `svc.RecordAlertOutcome(alert.Outcome{Payload: alert.Payload{Run: alert.RunInfo{ID: run.ID}}, Results: []alert.TargetResult{{Target:"webhook",Status:"success"},{Target:"notify_hub",Status:"failed",Error:"boom"}}})`；`GetRun` 的 `AlertStatus == partial`；`ListRunAlertDeliveries` 返回 2 条、顺序与错误正确、`UpdatedAt` 使用 fake clock 时间；再调用全 success outcome 后状态 `sent` 且重复目标被 upsert 为 1 条。
- `TestRecoverInterruptedHonorsTaskAlert`：创建 `AlertEnabled=false` 任务并 `TriggerTask`，`svc.store.ClaimNextRun(ctx, clk.T)` 使 run running；`svc.RecoverInterrupted(ctx)` 后 `GetRun` 为 `interrupted` 且 `AlertStatus == disabled`；再建默认开启任务（无告警目标）同样恢复后 `AlertStatus == unconfigured`。
- `TestRecoverInterruptedSkipsAlertWhenInterruptedDisabled`：配置 `svc.cfg.AlertOnInterrupted=false`，恢复后 `AlertStatus == ""`。

创建 `internal/runner/runner_alert_test.go`（package runner，复用 `newRunnerTest`）：
- `TestRunnerMaybeAlertHonorsTaskAlertSetting`：
  - 配置 `httptest` Webhook 计数 server；用 `newRunnerTest` 得到 st/clk/r 后创建 `alert.New(config.Config{AlertWebhookURL: server.URL, AlertTimeout: 2*time.Second}, logger, nil)`，`d.Start(ctx)`，`r.alerts = d`；`d.SetResultHandler` 捕获 Outcome 或调用 `st.RecordRunAlertOutcome` 写入发送状态。
  - 创建 `alert_enabled=false` 任务、`snapshot.Build` 并 `CreateTask` + `CreateManualRun` + `ClaimNextRun`，调用 `r.maybeAlert(run, model.RunFailed, executor.Result{}, store.RunFinish{DurationMS: 1}, "")`；断言 Webhook 计数 0，`GetRun.AlertStatus == disabled`。
  - 创建 `alert_enabled=true` 任务，相同方式创建/领取 run 并调用 `maybeAlert`；等待结果 handler 收到 `Outcome`（带超时 channel）后断言 Webhook 至少/恰好 1 次；断言 Trigger 已写入 `pending` 或 handler 落库后 `sent`（使用 handler 调用 `st.RecordRunAlertOutcome` 时最终为 `sent`）。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/service -run 'TestTaskAlert|TestRecordAlertOutcome|TestRecoverInterrupted' -v && go test ./internal/runner -run TestRunnerMaybeAlert -v`
Expected: FAIL（字段/方法未定义或旧逻辑不写告警状态）。

- [ ] **Step 3: 实现 Service/Runner/Main 接线**

- `internal/service/service.go`：`CreateTaskInput`/`UpdateTaskInput` 增加 `AlertEnabled *bool`。
- `internal/service/tasks.go`：`buildTask` 初始 `AlertEnabled: true`，`input.AlertEnabled != nil` 时覆盖；`UpdateTask` 在 `Idempotent` 后处理 `input.AlertEnabled`；保持 `CreateTask`/`UpdateTask` 返回模型含该字段。
- `internal/service/alert_outcomes.go`：实现 `RecordAlertOutcome`：把 `outcome.Results` 转为 `model.RunAlertDelivery`（RunID 取 `outcome.Payload.Run.ID`，Status 转换，UpdatedAt 取 `s.clock.Now().UTC()`）；用 `context.WithTimeout(context.Background(), 5*time.Second)` 调用 `store.RecordRunAlertOutcome`；错误仅 `s.logger.Error("record alert outcome", "run_id", ..., "event", ..., "error", err)`；`ListRunAlertDeliveries` 包装 `store.ListRunAlertDeliveries`。
- `internal/runner/runner.go`：修改 `maybeAlert`，移除 `!r.alerts.Enabled()` 提前返回；保留事件判定和 `AlertOnInterrupted` 检查；解析 `run.ConfigSnapshot` 到 `model.RunSnapshot`，`alertEnabled := true; if err == nil && snap.AlertEnabled != nil { alertEnabled = *snap.AlertEnabled }`；用 `alert.Trigger(context.Background(), r.store, r.alerts, payload, alertEnabled, r.logger)`。
- `internal/service/runs.go`：`RecoverInterrupted` 循环中移除 `s.alerts.Enabled()` 前置条件，保留 `s.cfg.AlertOnInterrupted`；按同样方式解析快照 `alert_enabled`（缺失按 true）；构造 `alert.NewPayload` 后调用 `alert.Trigger(ctx, s.store, s.alerts, payload, alertEnabled, s.logger)`。
- `cmd/tickd/main.go`：在 `svc := service.New(...)` 之后、`alerts.Start(ctx)`/`ConfigureAlerts` 之前执行 `alerts.SetResultHandler(svc.RecordAlertOutcome)`。

- [ ] **Step 4: 运行测试确认通过**

Run: `go test ./internal/service ./internal/runner ./internal/alert ./internal/store -v && go test ./... -count=1`
Expected: PASS；注意既有 runner 测试的 `runnerTask` 已带 `AlertEnabled: true`，不会因 nil alerts 导致 panic（`Trigger` 对 nil Dispatcher 记录 `unconfigured`）。

- [ ] **Step 5: 提交**

```bash
git add internal/service/service.go internal/service/tasks.go internal/service/runs.go \
  internal/service/alert_outcomes.go internal/runner/runner.go cmd/tickd/main.go \
  internal/service/task_alert_test.go internal/runner/runner_alert_test.go
git commit -m "feat: add task alert toggle and outcome recording"
```

---

### Task 5: HTTP API 字段与运行详情明细

**Files:**
- Modify: `internal/httpapi/types.go`
- Modify: `internal/httpapi/handlers.go`
- Modify: `internal/httpapi/api_test.go` 或创建 `internal/httpapi/task_alert_test.go`
- Modify: `internal/service/runs.go`（若 `ListRunAlertDeliveries` 未在 Task 4 添加则在此补充）

**Interfaces:**
- Consumes: `CreateTaskInput.AlertEnabled`、`UpdateTaskInput.AlertEnabled`、`model.Task.AlertEnabled`、`model.TaskRun.AlertStatus`、`Service.ListRunAlertDeliveries`。
- Produces:
  - `createTaskRequest.AlertEnabled *bool json:"alert_enabled,omitempty"`、`patchTaskRequest.AlertEnabled *bool`
  - `taskDTO.AlertEnabled bool json:"alert_enabled"`
  - `runDTO.AlertStatus string json:"alert_status"`、`AlertDeliveries []runAlertDeliveryDTO json:"alert_deliveries,omitempty"`
  - `runAlertDeliveryDTO{Target,Status,Error,UpdatedAt}`

- [ ] **Step 1: 写失败测试**

创建 `internal/httpapi/task_alert_test.go`（复用 `newTestRouter`、`newTestRouterWithStore`、`doJSON`、`taskBody`）：
- `TestTaskAlertEnabledAPI`：POST `taskBody("alert-default")` 响应 `alert_enabled == true`；`GET /tasks/{id}` 和 `GET /tasks` 都返回 true；`PATCH` body `{"alert_enabled":false}` 返回 200 且 `alert_enabled == false`，随后 GET 仍 false；POST 显式 `alert_enabled:false` 的任务返回 false。
- `TestRunAlertStatusAndDeliveriesAPI`：`newTestRouterWithStore` 创建任务并触发 run；通过 `st.RecordRunAlertOutcome(ctx, runID, "", []model.RunAlertDelivery{{RunID:runID,Target:"webhook",Status:model.AlertDeliverySuccess,UpdatedAt:now},{RunID:runID,Target:"notify_hub",Status:model.AlertDeliveryFailed,Error:"boom",UpdatedAt:now}})` 写入；GET `/runs/{id}` 返回 `alert_status:"partial"`，`alert_deliveries` 长度 2、顺序 webhook/notify_hub、notify_hub error `"boom"`；GET `/runs?task_id=...` 返回该 run 的 `alert_status:"partial"` 且响应 JSON 不含 `alert_deliveries`；对未产生告警状态的 run 详情 `alert_status == ""` 且 `alert_deliveries` 为空/缺省。
- `TestRunAlertAPIUnknownFieldsStillRejected`：PATCH task body 含未知 `alert_enabled_typo` 返回 400（保持 `DisallowUnknownFields`）。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/httpapi -run 'TestTaskAlertEnabledAPI|TestRunAlertStatusAndDeliveriesAPI' -v`
Expected: FAIL（字段/明细未返回）。

- [ ] **Step 3: 实现 API DTO 与 handler**

- `internal/httpapi/types.go`：
  - `createTaskRequest`、`patchTaskRequest` 加 `AlertEnabled *bool json:"alert_enabled,omitempty"`；`taskDTO` 加 `AlertEnabled bool json:"alert_enabled"`；`taskToDTO` 赋 `AlertEnabled: task.AlertEnabled`。
  - `runDTO` 加 `AlertStatus string json:"alert_status"`、`AlertDeliveries []runAlertDeliveryDTO json:"alert_deliveries,omitempty"`；新增 `runAlertDeliveryDTO{Target string json:"target"; Status string json:"status"; Error string json:"error,omitempty"; UpdatedAt string json:"updated_at"}`；`runToDTO` 赋 `AlertStatus: string(run.AlertStatus)`。
  - 新增 `runAlertDeliveryToDTO(d model.RunAlertDelivery) runAlertDeliveryDTO`。
- `internal/httpapi/handlers.go`：
  - `createInput` 增加 `AlertEnabled: req.AlertEnabled`；`updateInput` 增加 `AlertEnabled: req.AlertEnabled`。
  - `getRun`：先 `run, err := h.service.GetRun...`；再 `deliveries, err := h.service.ListRunAlertDeliveries(ctx, c.Param("id"))`；构造 `dto := runToDTO(run)` 并逐个 append `runAlertDeliveryToDTO`；`c.JSON(200, dto)`。`listRuns` 保持 `runToDTO`（无明细）。
- 若 Task 4 尚未添加 `ListRunAlertDeliveries`，在 `internal/service/runs.go` 添加委托 store 的方法。

- [ ] **Step 4: 运行测试确认通过**

Run: `go test ./internal/httpapi -v && go test ./... -count=1`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add internal/httpapi/types.go internal/httpapi/handlers.go internal/httpapi/task_alert_test.go internal/service/runs.go
git commit -m "feat: expose task alert switch and run alert status in API"
```

---

### Task 6: Web UI 任务告警开关、运行告警列与详情

**Files:**
- Modify: `web/index.html`
- Modify: `web/app.js`
- Modify: `web/style.css`
- Modify: `scripts/ui_test.mjs`

**Interfaces:**
- Consumes: 任务 DTO `alert_enabled`、运行 DTO `alert_status` / 详情 `alert_deliveries`、现有 `api()`/`openTaskForm`/`submitTask`/`renderRuns`/`showRun`/`renderTaskDetail`/`showLogin`。
- Produces:
  - HTML IDs：`#task-alert-enabled`、`#run-alert-detail`、`#run-alert-list`；运行表新增「告警」列。
  - 告警状态中文标签：空 `—`、`disabled` 已关闭、`unconfigured` 未配置告警、`pending` 发送中、`sent` 已发送、`partial` 部分失败、`failed` 发送失败、`dropped` 队列已满丢弃；目标文案 `webhook`/`notify_hub` 及状态 `success` 已发送、`failed` 发送失败、`dropped` 已丢弃。

- [ ] **Step 1: 修改 HTML/CSS**

`web/index.html`：
- 任务表单（`#task-idempotent` 附近）增加：

```html
<div class="field checkbox">
  <label><input id="task-alert-enabled" type="checkbox" checked> 失败/中断时发送告警</label>
</div>
```

- 运行表头改为包含「告警」列：`时间 / 任务 / 状态 / 告警 / 触发 / 尝试 / 耗时 / 操作`。
- 运行详情 panel 内在 `#run-log` 前增加：

```html
<div id="run-alert-detail" class="detail-block" hidden>
  <div class="detail-label">告警发送情况</div>
  <div id="run-alert-list" class="meta"></div>
</div>
```

`web/style.css` 增加告警徽章样式：

```css
.badge.alert-sent { color: var(--ok); background: var(--ok-bg); }
.badge.alert-pending { color: var(--warn); background: var(--warn-bg); }
.badge.alert-failed, .badge.alert-partial, .badge.alert-dropped { color: var(--danger); background: var(--danger-bg); }
.badge.alert-disabled, .badge.alert-unconfigured { color: var(--muted); background: #f2f4f7; }
```

- [ ] **Step 2: 修改 app.js 并写/更新 UI E2E**

`web/app.js`：
- 增加 `ALERT_STATUS_LABELS`、`ALERT_DELIVERY_STATUS_LABELS` 与 `alertStatusLabel(status)`、`alertStatusBadge(status)`（空值显示 `—` 或 muted span，非空生成 `badge alert-${status}` 文本）。
- `openTaskForm`：设置 `$('task-alert-enabled').checked = task ? task.alert_enabled !== false : true;`；`submitTask` payload 增加 `alert_enabled: $('task-alert-enabled').checked`；`renderTaskDetail` meta 增加 `add('告警', task.alert_enabled ? '开启' : '关闭')`。
- `deleteTask` 的确认文案从“运行历史和日志会保留”改为“运行记录和日志会一并删除”（同步修正上一版本行为）。
- `showLogin` 重置 `$('task-alert-enabled').checked = true;`，并隐藏/清空 `#run-alert-detail` 与 `#run-alert-list`。
- `renderRuns`：在状态单元格后创建告警单元格，`alert.appendChild(alertStatusBadge(run.alert_status))`，row.append 顺序加入该单元格；保持取消按钮/日志按钮行为不变。
- `showRun`：meta 增加 `add('告警', alertStatusLabel(run.alert_status))`；在日志加载/早退前填充告警区块：
  - `deliveries = Array.isArray(run.alert_deliveries) ? run.alert_deliveries : []`；
  - 若 `run.alert_status` 或 `deliveries.length` 非空：显示 `#run-alert-detail`；每个 delivery 显示 `目标: 状态`（failed 时附 `error`），无 deliveries 时按汇总状态显示说明（`disabled`: 任务未开启告警；`unconfigured`: 未配置告警目标；`pending`: 等待投递；`dropped`: 队列已满被丢弃；`failed`: 无目标投递明细）；否则隐藏区块。
  - 日志加载失败/无日志早退时仍保留已填充的告警区块；`showLogin` 与切换运行前清理旧内容。

`scripts/ui_test.mjs`：
- 新建任务表单打开后断言 `#task-alert-enabled` 默认 `isChecked() === true`。
- 编辑任务步骤中取消勾选 `#task-alert-enabled` 后保存，断言 PATCH 响应 `alert_enabled === false`；重新打开任务详情断言 meta 文案含 `告警: 关闭`。
- 运行记录页断言表头含「告警」；通过 API 创建 `alert_enabled:false`、命令 `exit 1` 的临时任务并触发 run，`waitForRun` 确认 `failed` 后刷新运行列表，断言该行显示 `已关闭`；打开日志/运行详情断言 `#run-alert-detail` 可见、`#run-alert-list` 含「任务未开启告警」、meta 含 `告警: 已关闭`；将临时任务 ID 加入 `createdTaskIDs` 清理。
- 登出后断言 `#run-alert-detail` 隐藏/清空（不残留上一个运行的告警明细）。

- [ ] **Step 3: 语法检查并运行 Go 测试**

Run: `node --check web/app.js && node --check scripts/ui_test.mjs && go test ./... -count=1`
Expected: PASS（`node` 可用时；若仅环境缺少 node，记录并在 Task 7 用可用环境验证）。

- [ ] **Step 4: 运行 UI E2E（项目现有方式启动临时 tickd）**

按 README/CI 的临时服务方式启动 tickd（临时数据目录，`TICKD_ADMIN_KEY`、`TICKD_ADMIN_PASSWORD`、`TICKD_OPERATOR_PASSWORD`、`TICKD_SECRET_KEY` 等必要环境），执行 `node scripts/ui_test.mjs` 期望 exit 0 无 pageerror/console error。

- [ ] **Step 5: 提交**

```bash
git add web/index.html web/app.js web/style.css scripts/ui_test.mjs
git commit -m "feat: show task alert switch and run alert status in web UI"
```

---

### Task 7: 文档同步与最终校验

**Files:**
- Modify: `docs/design.md`
- Modify: `docs/api.md`
- Modify: `README.md`

**Interfaces:**
- Consumes: 已实现的任务 `alert_enabled`、运行 `alert_status`、`alert_deliveries` 与告警状态机。
- Produces: 与实现一致的 API/设计/用户文档。

- [ ] **Step 1: 更新文档**

`docs/design.md`：
- 任务模型/快照字段增加 `alert_enabled`（默认 true、旧快照缺失按 true）；数据模型增加 `task_runs.alert_status` 与 `run_alert_deliveries` 表定义/迁移 `008_task_alerts.sql`；任务变更语义/运行状态说明补充告警开关和告警发送状态（`disabled`/`unconfigured`/`pending`/`sent`/`partial`/`failed`/`dropped`）；告警章节说明 `alert.Trigger`、ResultHandler、`RecordRunAlertOutcome`、队列丢弃和新旧状态映射及删除任务后回调忽略；API DTO 和 UI 说明同步。
- 在风险/待确认处记录：旧快照按 true 兼容、异步回调运行已删除直接忽略、错误截断 1024 字符、未配置告警记录 unconfigured。

`docs/api.md`：
- 任务创建/修改字段增加 `alert_enabled`（可选，默认 true）；任务对象示例增加 `alert_enabled`。
- 运行对象/运行详情/列表字段增加 `alert_status`；运行详情增加 `alert_deliveries` 示例及状态枚举说明。

`README.md`：
- 特性/任务管理说明补充任务级「失败/中断时发送告警」开关（默认开启）及运行记录「告警」列/详情逐目标结果说明。
- 任务 API 摘要/字段说明同步；不改变发布/部署说明。

- [ ] **Step 2: 全量校验**

Run: `gofmt -l . && go vet ./... && go test -race -count=1 ./... && git diff --check`
Expected: `gofmt` 无输出，`git diff --check` 无输出，vet/test 全部通过。

- [ ] **Step 3: 提交**

```bash
git add docs/design.md docs/api.md README.md
git commit -m "docs: document per-task alert switch and run alert status"
```
