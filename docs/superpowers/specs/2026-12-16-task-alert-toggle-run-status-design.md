# 任务告警开关与运行告警状态设计

日期：2026-12-16
状态：已批准

## 背景与意图

当前所有任务的失败/中断告警由全局告警目标决定，单个任务无法关闭告警；告警异步发送结果只写日志和指标，运行记录中看不到是否触发、目标是否发送成功或失败。

本次为任务增加 `alert_enabled` 配置（默认开启，保持现有告警行为），并在执行记录中持久化、展示告警发送情况：运行列表显示汇总状态，运行详情显示 Webhook 与 notify-hub 各自的状态与错误信息。

## 目标与非目标

目标：

- 任务级 `alert_enabled` 配置（默认 `true`）：关闭后该任务不再触发 `run_failed`（含 `timed_out`）和 `run_interrupted` 告警；现有全局目标（Webhook、notify-hub）及其配置继续生效。
- 任务 API 创建/修改/详情/列表返回 `alert_enabled`；Web 任务表单可勾选/取消，任务详情显示告警开关状态。
- 新增持久化运行告警状态：`task_runs.alert_status` 汇总状态 + `run_alert_deliveries` 按目标记录 `success` / `failed` / `dropped` 与错误信息。
- 告警投递仍为异步、非阻塞、有界重试；投递完成后通过回调持久化结果。
- 运行列表增加「告警」列，显示汇总状态徽章；运行详情展示汇总状态与每个已配置目标的投递结果/错误。
- 同步更新迁移、文档和测试。

非目标：

- 不新增告警目标类型、不改变 Webhook/notify-hub 请求格式、重试和指标规则。
- 不改变成功、取消、跳过等运行不触发告警的既有行为。
- 不在任务删除/运行清理之外新增告警历史独立保留表；删除任务时运行告警明细随 `task_runs` 级联删除。
- 不提供历史运行告警补查/重发接口。
- 不将任务告警配置提升到全局设置或新增告警模板。

## 方案选择

- **A（采用）**：`task_runs.alert_status` 保存聚合状态；新增 `run_alert_deliveries`（`run_id + target` 主键）保存每个目标的投递状态和错误；`alert.Dispatcher` 增加结果回调和目标列表查询，Service 将回调结果写入 Store。
- **B**：仅在 `task_runs` 增加 JSON 结果列保存各目标详情。表结构更少，但运行列表查询需要解析 JSON，多个目标并发回写需要读改写，后续扩展查询和排障较弱。

选择 A 的原因：列表可直接按 `alert_status` 过滤/展示，详情按目标读取结构化明细，更新按 `(run_id,target)` upsert 并事务重算汇总状态；删除任务时通过外键级联清理明细。

## 数据模型与迁移

新增迁移 `internal/store/migrations/008_task_alerts.sql`：

```sql
ALTER TABLE tasks ADD COLUMN alert_enabled INTEGER NOT NULL DEFAULT 1
    CHECK (alert_enabled IN (0, 1));

ALTER TABLE task_runs ADD COLUMN alert_status TEXT NOT NULL DEFAULT ''
    CHECK (alert_status IN (
        '', 'disabled', 'unconfigured', 'pending', 'sent', 'partial', 'failed', 'dropped'
    ));

CREATE TABLE run_alert_deliveries (
    run_id     TEXT NOT NULL REFERENCES task_runs(id) ON DELETE CASCADE,
    target     TEXT NOT NULL CHECK (target IN ('webhook', 'notify_hub')),
    status     TEXT NOT NULL CHECK (status IN ('success', 'failed', 'dropped')),
    error      TEXT NOT NULL DEFAULT '',
    updated_at INTEGER NOT NULL,
    PRIMARY KEY (run_id, target)
);
```

模型：

- `model.Task` 增加 `AlertEnabled bool`；`tasks` 的 insert/update/select/scan 全部同步该列。
- `model.TaskRun` 增加 `AlertStatus model.AlertStatus`（字符串枚举，空字符串为默认/未触发）。
- 新增 `model.RunAlertDelivery{RunID, Target string, Status AlertDeliveryStatus, Error string, UpdatedAt time.Time}` 与常量。
- `model.RunSnapshot` 增加 `AlertEnabled *bool`（JSON 字段 `alert_enabled`）：新运行由 `snapshot.Build` 写入任务当前开关；旧快照缺少该字段时为 `nil`，按默认开启处理，避免升级后历史/在途运行改变告警行为。

告警状态含义：

| 值 | 前台文案 | 含义 |
|---|---|---|
| `""` | — | 无告警事件（成功/取消/跳过）、历史记录，或全局不告警的中断事件 |
| `disabled` | 已关闭 | 告警事件对应任务 `alert_enabled=false` |
| `unconfigured` | 未配置告警 | 任务开启告警，但当前没有任何启用的告警目标 |
| `pending` | 发送中 | 已进入告警队列，等待投递完成 |
| `sent` | 已发送 | 所有已启用目标均成功 |
| `partial` | 部分失败 | 至少一个目标成功且至少一个失败 |
| `failed` | 发送失败 | 所有目标均失败，或投递结果为空 |
| `dropped` | 队列已满丢弃 | 告警队列满导致该事件被丢弃 |

## 任务配置与快照

- `tasks.alert_enabled` 默认 `1`，已有数据库迁移后所有已有任务保持开启。
- 创建请求新增可选 `alert_enabled`，省略时默认 `true`；修改请求允许更新为 `false`/`true`。
- 任务 DTO（列表与详情）始终返回 `alert_enabled`；Checkin 生成任务沿用默认 `true`。
- `UpdateTask` 修改 `alert_enabled` 不改变运行中的 run 快照；后续新运行使用新值。历史/重试运行继续使用其 `ConfigSnapshot` 中的 `alert_enabled`（缺失按 `true`）。
- Web 任务表单增加复选框「失败/中断时发送告警」（`#task-alert-enabled`，新建默认选中）；编辑时按任务值回显；任务详情 meta 显示「告警: 开启/关闭」。

## 告警投递结果持久化流程

### alert 包扩展

- 新增类型：

```go
type TargetResult struct {
    Target string
    Status string // success | failed | dropped
    Error  string
}

type Outcome struct {
    Payload Payload
    Results []TargetResult
    Reason  string // "" 正常投递；"queue_full" 队列满丢弃；"disabled" 无可用目标
}

type ResultHandler func(Outcome)
```

- `Dispatcher` 增加 `SetResultHandler(handler ResultHandler)`（启动前设置，线程安全读取/清空）和 `Targets() []string`（按 `webhook`、`notify_hub` 固定顺序返回当前启用目标；nil Dispatcher 返回 nil）。
- `deliver` 为已启用目标并发投递并收集每个目标结果（panic/cancel/重试耗尽均映射为 `failed`，错误文本不包含密钥、请求体或完整响应体），所有目标结束后调用一次 `ResultHandler(Outcome{Payload, Results, Reason:""})`。
- 队列满丢弃（包括新载荷丢弃与为腾位丢弃最旧载荷）调用 `ResultHandler`，`Results` 为当前启用目标各自 `dropped`，错误为 `alert queue full`，`Reason:"queue_full"`；`Enqueue` 在告警未启用时仍返回 `false`，由调用方标记 `unconfigured`。队列行为、日志和指标保持现有语义。

### 触发侧（runner / service.RecoverInterrupted）

在 `internal/alert` 提供统一辅助入口：

```go
type RunAlertStore interface {
    SetRunAlertStatus(ctx context.Context, runID string, status string) error
}

func Trigger(ctx context.Context, store RunAlertStore, d *Dispatcher, payload Payload,
    taskAlertEnabled bool, logger *slog.Logger)
```

`Trigger` 规则：

1. `taskAlertEnabled=false` → `SetRunAlertStatus(runID, "disabled")`，不入队。
2. 启用但 `d.Targets()` 为空 → 设置 `"unconfigured"`，不入队。
3. 否则先设置 `"pending"`，再 `d.Enqueue(payload)`；`Enqueue` 返回 `false`（无目标竞态或队列满未进入）时设置 `"dropped"`（若此时目标为空则 `"unconfigured"`）。
4. 状态写失败只记录警告，不影响任务完成流程；告警仍尽力投递。

`Runner.maybeAlert` 与 `Service.RecoverInterrupted` 事件判定保持原样（`run_failed`、`run_interrupted` 及 `TICKD_ALERT_ON_INTERRUPTED`），改为解析运行快照的 `alert_enabled`（缺失按 `true`）并调用 `Trigger`；`Service.RecoverInterrupted` 不再依赖 `alerts.Enabled()` 提前跳过，确保关闭/未配置状态可记录。

### 结果写入 Store / Service

- `internal/alert.ResultHandler` 在 `cmd/tickd/main.go` 中绑定到 `svc.RecordAlertOutcome`，在 `alerts.Start` 之前设置。
- `Service.RecordAlertOutcome(outcome alert.Outcome)` 调用新的 Store 方法：

```go
func (s *SQLiteStore) RecordRunAlertOutcome(ctx context.Context, runID, reason string,
    deliveries []model.RunAlertDelivery) error
func (s *SQLiteStore) ListRunAlertDeliveries(ctx context.Context, runID string) ([]model.RunAlertDelivery, error)
func (s *SQLiteStore) SetRunAlertStatus(ctx context.Context, runID, status string) error
```

- `RecordRunAlertOutcome` 在事务中：先确认 `task_runs` 行仍存在（不存在则直接成功返回，避免任务已被删除后异步回调写入外键失败）；按 `(run_id,target)` upsert 各目标状态与截断到 1024 字符的错误；重算汇总状态写回 `task_runs.alert_status`：
  - 所有结果 `success` → `sent`；有成功且有非成功 → `partial`；无结果或全失败 → `failed`；全部 `dropped` → `dropped`。
  - `reason="queue_full"` 且无 results → `dropped`；`reason="disabled"` 且无 results → `unconfigured`。
- `SetRunAlertStatus` 只更新 `task_runs.alert_status`（行不存在时不报错）；`ListRunAlertDeliveries` 按固定目标顺序返回，用于运行详情。
- 异步回调仅更新告警字段，不修改运行状态、日志、重试或告警重试逻辑。

## API 与 Web UI

### API

- 任务接口新增/返回：`alert_enabled`（bool）。
- 运行 DTO 新增：
  - 列表与详情均有 `alert_status`（字符串，值见状态表）。
  - 详情 `GET /api/v1/runs/{id}` 额外返回 `alert_deliveries`（数组，每项 `target` / `status` / `error` / `updated_at`）；列表接口不返回明细，避免列表变重。
- 错误/状态码不变；现有任务和运行接口路径不变。

### Web UI

- 任务表单：`#task-alert-enabled` 复选框，新建默认勾选；提交请求包含 `alert_enabled`；编辑时按任务值填充；任务详情 meta 显示告警开关。
- 运行列表：在「状态」列后增加「告警」列，用状态徽章展示 `alert_status`（空值显示 `—`，`disabled`/`unconfigured`/`pending`/`sent`/`partial`/`failed`/`dropped` 映射中文标签与状态色）。
- 运行详情：meta 显示告警汇总状态，并新增「告警发送情况」区块列出每个 `target` 的状态与错误（无明细时说明已关闭/未配置/队列丢弃）；登出或加载失败时清空该区块 DOM，不残留上一运行内容。
- 告警设置页和任务列表其他交互不变；不把任何密钥写入 DOM。

## 文档更新

- `docs/design.md`：任务模型/快照字段、`task_runs`/`run_alert_deliveries` schema、任务变更语义、告警章节的触发与结果回写流程、运行状态说明、API DTO 变更、UI 说明、配置/风险（旧快照默认开启、异步回调与任务删除竞态忽略）。
- `docs/api.md`：任务创建/修改/对象字段 `alert_enabled`、运行对象 `alert_status`、运行详情 `alert_deliveries`。
- `README.md`：任务表单与运行记录告警状态说明，安全/行为说明按需同步。

## 代码影响范围

- `internal/model/model.go`（及 `internal/model/alert.go` 如需）
- `internal/store/migrations/008_task_alerts.sql`
- `internal/store/sqlite.go`、`internal/store/tasks.go`、`internal/store/runs.go`、`internal/store/alert_deliveries.go`（新增）
- `internal/snapshot/snapshot.go`
- `internal/alert/alert.go`、`internal/alert/notifyhub.go`、`internal/alert/trigger.go`（新增）
- `internal/service/tasks.go`、`internal/service/runs.go`、`internal/service/alert_outcomes.go`（新增）
- `internal/runner/runner.go`
- `internal/httpapi/types.go`、`internal/httpapi/handlers.go`、`internal/httpapi/alert_settings.go` 不相关；新增/扩展测试
- `web/index.html`、`web/app.js`、`web/style.css`、`scripts/ui_test.mjs`
- `cmd/tickd/main.go`（绑定 ResultHandler）
- `docs/design.md`、`docs/api.md`、`README.md`

不新增第三方依赖，不改变当前 v0.5.0 标签/发布版本流程。

## 测试策略

- 迁移/Store：`tasks.alert_enabled` 默认 1、更新/读取/快照；`alert_status` 默认空；`RecordRunAlertOutcome` 的 `sent/partial/failed/dropped/unconfigured` 聚合、重复 upsert、错误截断、运行已删除时忽略、`ListRunAlertDeliveries` 顺序与级联删除；`SetRunAlertStatus`。
- Snapshot/Service/Runner：创建/修改任务 `alert_enabled` 默认 true、可切换；快照保存开关，旧快照缺失字段按 true；失败/超时任务关闭告警时不入队且记录 `disabled`；启用但无目标记录 `unconfigured`；启用有目标记录 `pending` 并触发投递；`run_interrupted` 受任务开关和全局 `AlertOnInterrupted` 约束；`RecoverInterrupted` 同样处理。
- Alert：`Targets()` 顺序/运行时启用关闭；`SetResultHandler` 在正常成功、部分失败、全失败、panic、队列满丢弃最旧/新载荷时收到正确 `Outcome`，结果错误不含密钥/响应体；nil handler/旧测试行为不回归。
- HTTP：任务 DTO `alert_enabled`；运行列表 `alert_status`；详情 `alert_deliveries`；无告警运行详情不返回/返回空明细；重启后状态与明细可读取。
- Web UI E2E：任务表单勾选默认开启并可取消后保存；运行列表有告警列；运行详情展示告警汇总与目标明细；登出清理详情。
- 运行 `gofmt -l .`、`go vet ./...`、`go test -race ./...`，并按项目要求更新 `scripts/ui_test.mjs` 跑 UI E2E。
