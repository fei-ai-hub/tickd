# 失败任务池与每日异常汇总 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 为 tickd 增加任务级失败任务池、每日 notify-hub 异常汇总和带确认页的免登录签名操作链接。

**Architecture:** 新增 `failure_pool`、`failure_pool_actions`、`failure_digest_runs` 三张 SQLite 表和 `internal/failurepool` 包；在 `FinishRun` / `FinishRunWithRetry` 事务中同步失败池状态；独立 digest worker 按配置时区和日期向现有 notify-hub 目标直接发送日报；服务层提供失败池查询/动作和签名 token 校验，HTTP 层提供 API 与 `/failure-action` 确认页，Web UI 增加失败任务池页签。

**Tech Stack:** Go 1.27.5、Gin、SQLite（modernc.org/sqlite）、内嵌原生 JS/CSS Web UI、Node Playwright E2E。

**Spec:** `docs/design.md`（6.12、7、8.8、9、10、11、14、15、16）

## Global Constraints

- 不修改发布版本号、不创建 tag/Release、不部署生产；完成后停在默认分支/PR 等维护者指令。
- 不引入新依赖；Go 版本沿用 `go.mod` 的 `1.27.5`。
- 只允许重试链最终 `failed`/`timed_out` 入池；`retryQueued=true` 时不更新池；`interrupted`/`canceled`/`skipped` 不入池。
- 失败池写入必须与运行终态在同一 SQLite 事务内提交；任务软删除时清理池项；运行记录保留策略不删除池快照，`latest_run_id` 在运行清理时置为 `NULL`。
- `TICKD_FAILURE_DIGEST_ENABLED` 默认 `false`；启用时要求合法 `TICKD_PUBLIC_URL`，时间为严格 `HH:MM`，时区为合法 IANA 时区。
- 每日汇总只通过 notify-hub 直接发送，不使用单运行告警队列；同一日期最多一次，幂等键为 `tickd-failure-digest-<YYYY-MM-DD>`；空池/未配置/失败均记录日期结果。
- 操作 token 使用由 `TICKD_SECRET_KEY` 派生的 HMAC-SHA256 密钥签名，固定 30 天过期，只能操作单个池项和对应 `run_id`；GET 只显示确认页，POST 才改状态；token 不进入日志。
- 确认页路由使用 `/failure-action`（Gin `StaticFS("/ui")` 的通配路由与 `/ui/failure-action` 冲突，需同步更新设计文档中的路径）。
- 管理员和运维都可查看失败任务池并执行忽略/已处理/恢复监控；Cookie 会话写请求校验 CSRF，API 使用 admin/operator key。
- UI 任务名/错误摘要等全部按纯文本 `textContent` 渲染，不拼 HTML。

## Review Focus

- 自动重试排队中、重试因队列满/任务暂停而 skipped、以及 `FinishRun` panic/执行前失败路径必须和现有“最终失败”告警语义一致，不能误入池或漏入池。
- 失败运行被保留策略清理后，`latest_run_id=NULL` 的池项仍能被每日汇总生成可用的空 `run_id` token 并成功操作；旧 token 指向被新失败替代的 `run_id` 时必须拒绝。
- token 篡改/过期/版本错误/动作非法/空池或空任务 ID 必须拒绝；GET 确认页不得修改状态，重复 POST 幂等，token 不能出现在访问日志中。
- 日报在服务重启、遗留 `sending` 记录、跨时区/日期边界、空池、notify-hub 未配置或投递失败时仍满足同日最多一次且不无限重试。
- 任务软删除后池项和操作审计清理干净；Gin 路由不因 `/ui` 静态通配符冲突；现有迁移测试中的 schema 版本断言更新为 12 且旧数据不受影响。

---

### Task 1: 配置项、校验与环境示例

**Files:**
- Modify: `internal/config/config.go`
- Modify: `internal/config/config_test.go`
- Modify: `compose.yaml`
- Modify: `.env.example`

**Interfaces:**
- Consumes: 现有 `TICKD_SECRET_KEY`、`TICKD_ALERT_ALLOW_INSECURE_HTTP` 校验辅助函数。
- Produces: `config.Config` 新增字段：
  - `PublicURL string`
  - `FailureDigestEnabled bool`
  - `FailureDigestTime string`
  - `FailureDigestTimezone string`
- 环境变量：`TICKD_PUBLIC_URL`、`TICKD_FAILURE_DIGEST_ENABLED`、`TICKD_FAILURE_DIGEST_TIME`、`TICKD_FAILURE_DIGEST_TIMEZONE`。

- [ ] **Step 1: 写失败的配置测试**

在 `internal/config/config_test.go` 增加：

```go
func TestFailureDigestConfigDefaults(t *testing.T)
// 最小合法环境变量下：PublicURL==""、FailureDigestEnabled==false、
// FailureDigestTime=="09:00"、FailureDigestTimezone=="Asia/Shanghai"。

func TestFailureDigestConfigValidAndInvalid(t *testing.T)
// 合法：TICKD_FAILURE_DIGEST_ENABLED=true、TICKD_PUBLIC_URL=https://tickd.example.com/、
// TICKD_FAILURE_DIGEST_TIME=23:59、TICKD_FAILURE_DIGEST_TIMEZONE=UTC；
// 非法表驱动：启用但缺 PublicURL；相对 URL/userinfo/query/fragment/非空 path；
// 非 loopback http 未设置 TICKD_ALERT_ALLOW_INSECURE_HTTP=true；
// 时间 "9:00"/"24:00"/"09:60"/空；时区 "Mars/Olympus"/空；启用值非布尔。
// 断言错误信息包含对应环境变量名。
```

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/config -run 'TestFailureDigestConfig' -count=1`
Expected: FAIL（字段/校验未实现）。

- [ ] **Step 3: 实现配置加载与校验**

`internal/config/config.go`：
- 默认值填入 `cfg` 初始化：`FailureDigestTime: "09:00"`、`FailureDigestTimezone: "Asia/Shanghai"`。
- `parseBool("TICKD_FAILURE_DIGEST_ENABLED", false)`；读取并 trim `TICKD_PUBLIC_URL`、`TICKD_FAILURE_DIGEST_TIME`、`TICKD_FAILURE_DIGEST_TIMEZONE`。
- `TICKD_PUBLIC_URL` 非空时校验绝对 `http`/`https` URL、无 userinfo/query/fragment、path 只能是空或 `/`，去掉尾部 `/`；非 loopback HTTP 需 `TICKD_ALERT_ALLOW_INSECURE_HTTP=true`（复用 `IsLoopbackHost`）。
- 启用时要求 `TICKD_PUBLIC_URL` 非空；时间用正则 `^([01][0-9]|2[0-3]):[0-5][0-9]$` 校验（即使未启用也校验非空值，保证配置错误尽早暴露）；时区用 `time.LoadLocation` 校验。
- 校验失败返回含环境变量名的 `fmt.Errorf`。

`compose.yaml` 在 alert 环境变量附近增加四个 `TICKD_PUBLIC_URL` / `TICKD_FAILURE_DIGEST_*` 透传（`PUBLIC_URL` 默认为空、`ENABLED` 默认 `false`、时间默认 `09:00`、时区默认 `Asia/Shanghai`）。`.env.example` 增加带注释的示例。不修改镜像 tag 或其他版本声明。

- [ ] **Step 4: 运行配置测试并通过**

Run: `go test ./internal/config -count=1`
Expected: PASS。同时执行 `git diff --check`。

- [ ] **Step 5: 提交**

```bash
git add internal/config/config.go internal/config/config_test.go compose.yaml .env.example
git commit -m "feat: add failure digest configuration"
```

---

### Task 2: 迁移、领域模型与终态同事务写入

**Files:**
- Create: `internal/store/migrations/012_failure_pool.sql`
- Create: `internal/model/failure_pool.go`
- Create: `internal/store/failure_pool.go`
- Create: `internal/store/failure_pool_test.go`
- Modify: `internal/store/runs.go`
- Modify: `internal/store/sqlite.go`
- Modify: `internal/store/store.go`
- Modify: `internal/store/task_groups_test.go`（旧迁移兼容测试版本断言 11→12）

**Interfaces:**
- Produces: `model.FailurePoolState`（`open`/`ignored`/`handled`/`resolved`）、`model.FailurePoolAction`（`ignored`/`handled`/`restored`/`auto_resolved`/`reopened`）、`model.FailureDigestStatus`（`sending`/`sent`/`failed`/`skipped`/`unconfigured`）、`model.FailurePoolItem`、`model.FailureDigestRun`（字段见设计 7）。
- Produces: `store.FailurePoolFilter{States []string; TaskID, GroupID, Query string; Page, PageSize int}`。
- Produces: `(*SQLiteStore).ListFailurePool(ctx, filter) (Page[model.FailurePoolItem], error)`、`GetFailurePoolItem(ctx, id) (*model.FailurePoolItem, error)`、`ListOpenFailurePool(ctx) ([]model.FailurePoolItem, error)`、`CountOpenFailurePool(ctx) (int, error)`。
- Produces: `(*SQLiteStore).ApplyFailurePoolAction(ctx, FailurePoolActionInput) (*model.FailurePoolItem, FailurePoolActionResult, error)`，其中：
  ```go
  type FailurePoolActionInput struct {
      ID            string
      Action        model.FailurePoolAction
      ExpectedRunID string // 非空时要求与 latest_run_id 匹配；latest_run_id NULL 视为空字符串
      Source        string // digest_link / web_ui / api / system
      Actor         string
      ClientIP      string
      UserAgent     string
      RequestID     string
      Now           time.Time
  }
  type FailurePoolActionResult string
  const (
      FailurePoolActionApplied FailurePoolActionResult = "applied"
      FailurePoolActionAlready FailurePoolActionResult = "already"
      FailurePoolActionStaleRun FailurePoolActionResult = "stale_run"
      FailurePoolActionResolved FailurePoolActionResult = "resolved"
  )
  ```
- Produces: `(*SQLiteStore).GetFailureDigestRun(ctx, date string) (*model.FailureDigestRun, error)`、`SaveFailureDigestRun(ctx, *model.FailureDigestRun) error`。

- [ ] **Step 1: 写失败的存储层测试**

在 `internal/store/failure_pool_test.go` 增加（复用 `newTestStore`/`newTestTask`/`newRun` 和现有 `FinishRun` 辅助）：

```go
func TestMigration012PreservesExistingDataAndCreatesFailureTables(t *testing.T)
// 用 migrationFS 迁移 001~011 后插入旧任务/运行，再 Open 迁移到 12；
// 旧任务/运行字段不变；三张 failure 表存在且为空。

func TestFinishRunSyncsFailurePoolTransitions(t *testing.T)
// failed 最终运行 -> open，latest_run_id/error_summary/failure_count=1/时间正确；
// 同任务第二次 timed_out -> open 且 failure_count=2，first_failed_at 不变；
// 队列满导致 retry 以 skipped 写入 -> 当前运行按最终失败入池；
// retryQueued=true -> 不创建池项；
// succeeded -> open 变 resolved 并写 auto_resolved 审计；
// canceled/interrupted 不改变池；
// handled 后新失败 -> open 重置 failure_count=1 并写 reopened；
// ignored 后新失败 -> 保持 ignored、failure_count+1；随后成功 -> resolved。

func TestFailurePoolRetentionPurgeAndSoftDelete(t *testing.T)
// 构造旧运行使其被 PurgeRuns 删除后：池项仍在、latest_run_id=NULL、快照保留；
// SoftDeleteTask 删除池项及 failure_pool_actions；
// 任务删除后 ListFailurePool/GetFailurePoolItem 不再返回该项。

func TestFailurePoolListFiltersAndActions(t *testing.T)
// 多任务/多任务组/多状态数据：默认查询按 last_failed_at DESC,id DESC；
// state 多值/task_id/group_id=ID|none/q（大小写不敏感匹配任务名或错误摘要）/分页正确，Total 正确；
// ignore/handle/restore 成功并写入 action 审计（source/actor/client_ip/user_agent/request_id）；
// 重复同状态幂等返回 already 不新增审计；resolved 返回 resolved 结果；
// ExpectedRunID 与 latest_run_id 不匹配返回 stale_run 且不改状态；
// latest_run_id=NULL 时 ExpectedRunID="" 可正常操作。

func TestNormalizeFailureErrorSummary(t *testing.T)
// error 提优先于 reason；换行/Tab/控制字符压成单行空白；
// 超过 512 个 Unicode 字符（含中文）截断且保留有效 UTF-8。

func TestFailureDigestRunStore(t *testing.T)
// Get 不存在返回 ErrNotFound；Save 写入 sending 后可 Get；
// Save 同日更新状态/计数/错误并保留 digest_date；列表无额外记录。
```

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/store -run 'TestMigration012|TestFinishRunSyncsFailurePool|TestFailurePool|TestNormalizeFailureError|TestFailureDigestRunStore' -count=1`
Expected: FAIL（表/模型/方法未定义）。

- [ ] **Step 3: 实现迁移、模型和存储**

- 按设计 7 创建 `012_failure_pool.sql`：三张表、CHECK/外键/索引；`failure_pool.task_id UNIQUE REFERENCES tasks(id) ON DELETE CASCADE`、`latest_run_id REFERENCES task_runs(id) ON DELETE SET NULL`、`failure_pool_actions.pool_id REFERENCES failure_pool(id) ON DELETE CASCADE`。
- `internal/model/failure_pool.go` 定义常量与结构；`internal/store/failure_pool.go` 实现查询/动作/摘要/digest 存取；使用 `uuid.NewV7()` 生成新 ID；错误摘要压成单行并截断 512 rune。
- 修改 `internal/store/runs.go`：
  - `finishRunTx` 改为查询并返回实际终态、`task_id`、`task_name`、`task_type`、`error`、`reason`、`finished_at`。
  - `FinishRun` 使用显式事务：`finishRunTx` + `applyFailurePoolFinishTx`（`succeeded` 将 open/ignored/handled 置 resolved 并写 `auto_resolved`；`failed`/`timed_out` 入池/更新/重开；其他状态不动）+ commit。
  - `FinishRunWithRetry` 在插入重试后若 `!retryQueued` 才调用 `applyFailurePoolFinishTx`，与终态同事务提交。
- 修改 `internal/store/sqlite.go` 的 `SoftDeleteTask`：在删除 `task_runs` 前执行 `DELETE FROM failure_pool WHERE task_id = ?`（审计由外键级联删除）。
- 更新 `internal/store/task_groups_test.go` 的迁移版本断言为 12，并检查新表可查询。

- [ ] **Step 4: 运行存储层测试并通过**

Run: `go test ./internal/store -count=1`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add internal/model/failure_pool.go internal/store/failure_pool.go internal/store/failure_pool_test.go internal/store/runs.go internal/store/sqlite.go internal/store/store.go internal/store/task_groups_test.go internal/store/migrations/012_failure_pool.sql
git commit -m "feat: persist failure pool in run finish transactions"
```

---

### Task 3: 签名操作 token

**Files:**
- Create: `internal/failurepool/token.go`
- Create: `internal/failurepool/token_test.go`

**Interfaces:**
- Produces:
  ```go
  const ActionTokenTTL = 30 * 24 * time.Hour
  var ErrInvalidToken = errors.New("invalid failure action token")
  var ErrExpiredToken = errors.New("expired failure action token")
  type ActionTokenClaims struct {
      Action    model.FailurePoolAction
      PoolID    string
      TaskID    string
      RunID     string
      ExpiresAt time.Time
  }
  type ActionSigner struct { /* derived HMAC key */ }
  func NewActionSigner(secretKey []byte) (*ActionSigner, error)
  func (s *ActionSigner) Sign(action model.FailurePoolAction, poolID, taskID, runID string, now time.Time) (string, error)
  func (s *ActionSigner) Verify(token string, now time.Time) (*ActionTokenClaims, error)
  ```
- token 格式：`base64url(JSON payload) + "." + base64url(HMAC-SHA256)`；payload 字段 `v=1`、`action`、`pool_id`、`task_id`、`run_id`、`exp`（Unix 秒）；HMAC key 由 `HMAC-SHA256(secretKey, "tickd-failure-action-key-v1")` 派生；空 `secretKey` 返回错误；仅允许 `ignored`/`handled` 动作；`runID` 允许空字符串。

- [ ] **Step 1: 写失败的 token 测试**

在 `internal/failurepool/token_test.go` 增加：
- 正确签发/验证保留字段，过期时间为 `now+30d`；空 `runID` 可用；中文/长 ID 可用。
- 篡改 payload、篡改签名、错误密钥、格式缺失点号、非法 base64、版本非 1、动作非 ignored/handled、空 pool/task、过期（`now=exp` 和 `now>exp`）返回对应错误。
- 验证使用不同 `now` 不改变 token。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/failurepool -run 'TestActionSigner' -count=1`
Expected: FAIL（包/类型未定义）。

- [ ] **Step 3: 实现 token 签验**

实现 `token.go`：派生 key、base64url RawURLEncoding、JSON 编解码（严格字段检查可选）、`hmac.Equal` 恒定时间比较、exp 判定先验签后解析；错误统一使用导出 sentinel，内部错误信息不回显 token。

- [ ] **Step 4: 运行测试并通过**

Run: `go test ./internal/failurepool -count=1`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add internal/failurepool/token.go internal/failurepool/token_test.go
git commit -m "feat: sign failure action tokens"
```

---

### Task 4: 通用 notify-hub 通知发送

**Files:**
- Modify: `internal/alert/notifyhub.go`
- Create: `internal/alert/notification_test.go`

**Interfaces:**
- Consumes: 现有 `NotifyHubConfig`、`sendNotifyHubRequest`、`waitBeforeRetry`、notify-hub 错误脱敏/重试规则。
- Produces:
  ```go
  type Notification struct {
      Title    string         `json:"title"`
      Content  string         `json:"content"`
      Severity string         `json:"severity"`
      Metadata map[string]any `json:"metadata"`
  }
  var ErrNotifyHubUnconfigured = errors.New("notify-hub is not configured")
  func (d *Dispatcher) NotifyHubConfigured() bool
  func (d *Dispatcher) SendNotification(ctx context.Context, notification Notification, idempotencyKey string) error
  ```
- `SendNotification` 直接使用当前 notify-hub 运行时配置发送（不进入单运行告警队列）；未配置/`d==nil` 返回 `ErrNotifyHubUnconfigured`；复用 3 次重试、退避/`Retry-After`、response 判定和脱敏错误。

- [ ] **Step 1: 写失败的通知发送测试**

在 `internal/alert/notification_test.go` 增加：
- nil/未配置 Dispatcher 返回 `ErrNotifyHubUnconfigured`，`NotifyHubConfigured()` false/true 正确。
- 配置后 `SendNotification` POST `/api/v1/notifications`，仅四个 JSON 字段，携带 `X-API-Key`、`Content-Type`、`Idempotency-Key`；无 `channels`。
- 5xx/429 重试 3 次且复用同一幂等键；4xx 永久失败不重试；错误不泄露 send key 和响应体。
- 成功响应 `201 {"status":"skipped"}` 视为成功；`partial`/不可解析按失败。
- 运行现有 `go test ./internal/alert -count=1` 全部通过（重构 `buildNotifyHubNotification` 返回导出 `Notification`，现有调用同步）。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/alert -run 'TestSendNotification|TestNotifyHubConfigured' -count=1`
Expected: FAIL（接口未定义）。

- [ ] **Step 3: 实现通用发送**

在 `internal/alert/notifyhub.go` 提取 `sendNotifyHubBody(ctx, cfg, body, idempotencyKey) error`（封装现有 attempt 循环与 `sendNotifyHubRequest`），`deliverNotifyHub` 和 `SendNotification` 共用；`Notification` 作为导出类型；保持现有日志/错误脱敏不变。

- [ ] **Step 4: 运行 alert 测试并通过**

Run: `go test ./internal/alert -count=1`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add internal/alert/notifyhub.go internal/alert/notification_test.go
git commit -m "feat: allow direct notify-hub notifications"
```

---

### Task 5: 指标与每日汇总 worker

**Files:**
- Modify: `internal/metrics/metrics.go`
- Create: `internal/failurepool/digest.go`
- Create: `internal/failurepool/digest_test.go`

**Interfaces:**
- Consumes: Task 2 store 方法、Task 3 `ActionSigner`、Task 4 `Dispatcher.SendNotification`/`NotifyHubConfigured`。
- Produces:
  - `metrics.Metrics` 新增 `FailureDigestTotal *prometheus.CounterVec`（labels `result`）与 `FailurePoolActions *prometheus.CounterVec`（labels `action,source`），注册并注册 `tickd_failure_pool_open` DB collector（调用 `CountOpenFailurePool`）。
  - `failurepool.DigestWorker`：
    ```go
    func NewDigestWorker(st *store.SQLiteStore, cfg config.Config, clk clock.Clock,
        logger *slog.Logger, m *metrics.Metrics, alerts *alert.Dispatcher, signer *ActionSigner) (*DigestWorker, error)
    func (w *DigestWorker) Start(ctx context.Context)
    func (w *DigestWorker) Wait(ctx context.Context) bool
    func (w *DigestWorker) RunOnce(ctx context.Context, now time.Time) error
    ```
  - `RunOnce` 按设计 6.12：检查启用和当地计划时间；读 `failure_digest_runs`；空池写 `skipped`；未配置写 `unconfigured`；非空写 `sending` 并发送；成功写 `sent`；失败写 `failed`（脱敏错误最多 1024 rune）；已有终态同日不再发送；遗留 `sending` 用相同幂等键补发一次；标题/内容/20 项上限/metadata/链接按设计生成。
  - 链接：`<publicURL>/ui/?view=failures`、`<publicURL>/failure-action?token=...`；每个 item 生成 ignore/handle 两个 token（用当前 worker `now`）；`latest_run_id=NULL` 用空 `run_id`；错误摘要单行 512 rune；`severity="warning"`，`metadata.event="failure_digest"`。
  - 发送调用 `alerts.SendNotification(ctx, notification, "tickd-failure-digest-"+date)`；`ErrNotifyHubUnconfigured` 走 `unconfigured`，其他错误走 `failed`。

- [ ] **Step 1: 写失败的 worker/指标测试**

在 `internal/failurepool/digest_test.go` 增加（使用临时 SQLite、`clock.Fake`、httptest notify-hub server、通过 store `CreateTask`/`CreateManualRun`/`ClaimNextRun`/`FinishRun` 种失败池项）：

```go
func TestDigestWorkerDisabledAndBeforeSchedule(t *testing.T)
// 未启用不写记录不发请求；启用但 now 早于当地 09:00 不写记录不发请求。

func TestDigestWorkerSendsDailyDigestOnce(t *testing.T)
// 09:00 Asia/Shanghai（01:00 UTC）发送：记录 sending->sent、task_count；
// 请求 title 含数量、severity=warning、metadata event/digest_date/task_count；
// Idempotency-Key=tickd-failure-digest-<local-date>；
// 内容含任务名/任务组/错误摘要/两个 /failure-action 链接和 /ui/?view=failures；
// 用 ActionSigner.Verify 验证链接 action/pool/task/run 正确；
// 同日再次 RunOnce 不发第二次请求。

func TestDigestWorkerEmptyAndUnconfigured(t *testing.T)
// 空池写 skipped 且无请求；notify-hub 未配置写 unconfigured 且无请求；
// 后续池非空但同日记录已存在仍不发送。

func TestDigestWorkerResumeSendingAndFailure(t *testing.T)
// 预置当天 sending 记录 -> 发送成功更新 sent 且幂等键不变；
// 发送 400/500 失败后记录 failed（脱敏错误<=1024）且同日不重复调用。

func TestDigestWorkerCapsAtTwentyAndSupportsPurgedRun(t *testing.T)
// 21 个 open 项只逐条展示 20 个，内容含“还有 1 个”与完整池链接；
// latest_run_id=NULL 的项生成 run_id 为空的 token 可被 Verify 通过。

func TestMetricsExposeFailurePoolMetrics(t *testing.T)
// FailurePoolActions/FailureDigestTotal 计数；/metrics 输出包含
// tickd_failure_pool_open、tickd_failure_pool_actions_total、tickd_failure_digest_total。
```

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/failurepool ./internal/metrics -run 'TestDigestWorker|TestMetricsExposeFailure' -count=1`
Expected: FAIL（worker/指标未定义）。

- [ ] **Step 3: 实现 worker 与指标**

- `internal/failurepool/digest.go`：构造时解析 `TICKD_FAILURE_DIGEST_TIME`/时区/public URL（由 config 已校验，仍防御性返回错误）；保存 `enabled`、`loc`、`hour/minute`、`publicURL`、`signer`、`clock`；`Start` 幂等启动 goroutine（ticker 30 秒 + 启动立即 `RunOnce`），禁用时直接关闭 `done`；`Wait(ctx)` 同现有组件；`RunOnce` 为上述逻辑，写库使用 `SaveFailureDigestRun`；日志只含 `digest_date`/`task_count`/`result`/脱敏 error，不含 token/链接/发送密钥。
- `internal/metrics/metrics.go`：增加并注册两个 CounterVec；`dbCollector` 增加 `openDesc`，`Describe`/`Collect` 调 `CountOpenFailurePool`；新增 `ObserveFailureDigestResult(result string)` 或暴露字段供 worker 使用（worker 与 metrics 同模块，直接使用字段）。

- [ ] **Step 4: 运行测试并通过**

Run: `go test ./internal/failurepool ./internal/metrics -count=1`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add internal/failurepool/digest.go internal/failurepool/digest_test.go internal/metrics/metrics.go
git commit -m "feat: send daily failure digest"
```

---

### Task 6: 主程序接线与优雅停机

**Files:**
- Modify: `cmd/tickd/main.go`
- Modify: `cmd/tickd/main_test.go`
- Modify: `internal/service/service.go`

**Interfaces:**
- Consumes: Task 3 `NewActionSigner`、Task 5 `NewDigestWorker`。
- Produces: `Service` 增加 `failureSigner *failurepool.ActionSigner` 字段与 `(*Service).SetFailureActionSigner(signer *failurepool.ActionSigner)`；主程序创建 signer 并注入 Service/worker；启动 digest worker；`shutdown` 增加等待 worker 并纳入 `allStopped` 与日志 `digest_stopped`。

- [ ] **Step 1: 写/改失败的测试**

- 在 `cmd/tickd/main_test.go` 更新 `shutdown(...)` 调用签名；增加 `TestShutdownWaitsForDigestWorker`（使用禁用 worker 或立即完成 worker 验证 Wait 返回 true，并断言在预算内完成；同时覆盖 worker 指针 nil 时视为已停止）。
- 更新现有 `TestShutdownStopsComponentsWithinBudget` 传入 worker，确保时间仍在预算内。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./cmd/tickd -run TestShutdown -count=1`
Expected: FAIL（签名/worker 未接线）。

- [ ] **Step 3: 修改 main.go**

- 在读取 config 后、清除 `cfg.SecretKey` 前调用 `failurepool.NewActionSigner(cfg.SecretKey)`；出错返回。
- 在 `internal/service/service.go` 添加 `failureSigner *failurepool.ActionSigner` 字段与 `SetFailureActionSigner` 方法；main 调用 `svc.SetFailureActionSigner(signer)`。
- 创建 `digestWorker, err := failurepool.NewDigestWorker(st, cfg, clock.System{}, logger, m, alerts, signer)`，在 `maintenanceLoop` 附近 `digestWorker.Start(ctx)`。
- `shutdown` 接收 `digestWorker *failurepool.DigestWorker`：在 deadline 内 `waitUntil` 等待 `digestWorker.Wait(ctx)`，记录 `digest_stopped`，`allStopped` 包含它；`main_test` 同步调用。
- 日志/指标不记录 token/密钥。

- [ ] **Step 4: 运行 main 测试并通过**

Run: `go test ./cmd/tickd -count=1`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add cmd/tickd/main.go cmd/tickd/main_test.go
git commit -m "feat: wire failure digest worker into lifecycle"
```

---

### Task 7: 服务层失败池查询、动作与确认页业务

**Files:**
- Create: `internal/service/failure_pool.go`
- Create: `internal/service/failure_pool_test.go`
- Modify: `internal/service/service.go`

**Interfaces:**
- Consumes: Task 2 store 方法、Task 3 `ActionSigner`、Task 6 `Service.SetFailureActionSigner` 提供的 `failureSigner` 字段、`model.FailurePool*`。
- Produces:
  ```go
  type FailurePoolFilterInput struct {
      States []string
      TaskID, GroupID, Query string
      Page, PageSize int
  }
  type FailurePoolActionMeta struct {
      Source, Actor, ClientIP, UserAgent, RequestID string
  }
  type FailureActionOutcome string
  const (
      FailureActionConfirm FailureActionOutcome = "confirm"
      FailureActionApplied FailureActionOutcome = "applied"
      FailureActionAlready FailureActionOutcome = "already"
      FailureActionStale FailureActionOutcome = "stale"
      FailureActionResolved FailureActionOutcome = "resolved"
      FailureActionNotFound FailureActionOutcome = "not_found"
  )
  type FailureActionView struct {
      Outcome FailureActionOutcome
      Action model.FailurePoolAction
      PoolID, TaskName, ErrorSummary string
      LastFailedAt, ExpiresAt time.Time
      Message string
  }
  func (s *Service) SetFailureActionSigner(signer *failurepool.ActionSigner)
  func (s *Service) ListFailurePool(ctx context.Context, input FailurePoolFilterInput) (store.Page[model.FailurePoolItem], error)
  func (s *Service) ApplyFailurePoolAction(ctx context.Context, id string, action model.FailurePoolAction, meta FailurePoolActionMeta) (*model.FailurePoolItem, error)
  func (s *Service) InspectFailureAction(ctx context.Context, token string) (*FailureActionView, error)
  func (s *Service) ApplyFailureActionLink(ctx context.Context, token string, meta FailurePoolActionMeta) (*FailureActionView, error)
  // SetFailureActionSigner 由 Task 6 提供。
  ```

- [ ] **Step 1: 写失败的服务层测试**

在 `internal/service/failure_pool_test.go` 增加（可创建辅助函数通过 svc.store 创建任务/运行并 `FinishRun` 种池项）：
- `TestFailurePoolListValidationAndDefault`：无 state 默认只返回 open；支持多状态/task_id/group_id/query；非法状态返回 `ValidationError` `Field="state"`；query 超过 128 字符返回字段 `q`；分页。
- `TestFailurePoolAuthenticatedActions`：open -> ignore -> 恢复 open -> handle -> 恢复；重复 ignore 幂等；resolved 后动作返回 `store.ErrConflict`；未知 ID `ErrNotFound`；非法动作校验。
- `TestInspectFailureAction`：有效 token 返回 confirm 和任务信息/过期时间；任务名/错误摘要正确；已 resolved 返回 resolved；latest run 被新失败替代返回 stale；latest_run_id NULL 且 token run_id 空返回 confirm/可操作；任务软删除返回 not_found；篡改/过期 token 返回 `failurepool.ErrInvalidToken`/`ErrExpiredToken`。
- `TestApplyFailureActionLink`：有效 token POST 后状态变为 ignored/handled、Result=applied、审计 source=digest_link actor=link；重复 POST 返回 already 不改状态；stale/resolved 不改状态；signer 未配置返回错误。
- `TestFailureActionSignerNotLeakingTokenInLogs`（使用 slog buffer 捕获日志，断言 action 日志无 token/链接）。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/service -run 'TestFailurePool|TestInspectFailureAction|TestApplyFailureActionLink' -count=1`
Expected: FAIL。

- [ ] **Step 3: 实现服务层**

- `service.Service` 已由 Task 6 提供 `failureSigner` 字段与 `SetFailureActionSigner`；本任务直接使用。
- `ListFailurePool` 校验状态白名单（`open`/`ignored`/`handled`/`resolved`），默认 `[]string{"open"}`，trim/校验 query；调用 store 并转换空 slice 为 `[]`（API 负责非 null）。
- `ApplyFailurePoolAction` 校验 action（仅 ignored/handled/restored），设置默认 source/actor，调用 store；`resolved` 结果映射 `store.ErrConflict`，stale（正常情况下不会出现）映射 `store.ErrConflict`；成功时记录 info 日志（task_id/run_id/action/source/actor/request_id），不记录 token；更新 metrics action（仅 applied）。
- Token 校验：
  - `InspectFailureAction`/`ApplyFailureActionLink` 先校验 signer 非 nil，否则返回内部错误；`Verify(token, now)` 保留 `ErrInvalidToken`/`ErrExpiredToken`；按 claims 查池项并校验 `TaskID`；比较 `latest_run_id`（nil 视为 `""`）与 claims.RunID；按设计映射 Outcome/Message；应用时带 `ExpectedRunID=claims.RunID`、`Source=digest_link`、`Actor="link"`，实际状态变更后写日志/metrics。
  - 所有返回的用户可见 message 为固定中文/英文短句，不回显 token 或内部错误。

- [ ] **Step 4: 运行 service 测试并通过**

Run: `go test ./internal/service -count=1`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add internal/service/failure_pool.go internal/service/failure_pool_test.go internal/service/service.go
git commit -m "feat: add failure pool service and action links"
```

---

### Task 8: HTTP API、签名确认页与路由

**Files:**
- Create: `internal/httpapi/failure_pool.go`
- Create: `internal/httpapi/failure_action_page.go`
- Create: `internal/httpapi/failure_pool_test.go`
- Create: `internal/httpapi/failure_action_test.go`
- Modify: `internal/httpapi/router.go`
- Modify: `internal/httpapi/middleware.go`
- Modify: `internal/httpapi/types.go`（DTO 可放 failure_pool.go，不强制改 types.go）

**Interfaces:**
- Produces routes:
  - `GET /api/v1/failure-pool`（admin/operator）
  - `POST /api/v1/failure-pool/:id/ignore|handle|restore`（admin/operator；session 校验 CSRF）
  - `GET /failure-action?token=...`、`POST /failure-action`（公开，按 IP 限流；表单字段 `token`）
- 中间件：`authMiddleware` 在上下文记录认证方式（API key vs session），handler 映射审计 `Source` 为 `api`/`web_ui`；`authScopeFrom` 继续作为 `Actor`。
- DTO 字段按设计 8.8：`id`、`task_id`、`task_name`、`task_type`、`group_id`、`group_name`、`latest_run_id`、`status`、`error_summary`、`failure_count`、`first_failed_at`、`last_failed_at`、`state`、`state_changed_at`、`created_at`、`updated_at`；列表响应 `items`/`total`/`page`/`page_size`，空列表序列化为 `[]`。

- [ ] **Step 1: 写失败的 HTTP/页面测试**

在 `internal/httpapi/failure_pool_test.go` 增加（可复用 `newTestRouterWithStore` 直接通过 store 创建失败运行）：
- 未鉴权 401；admin/operator API key 和会话均可 GET；默认 `state=open`，`state=open,ignored`、`task_id`、`group_id=none/ID`、`q`、分页、非法 query 400。
- ignore/handle/restore 状态码 200 与返回 DTO；未知 id 404；resolved 后 409；重复幂等 200；session 缺少 CSRF 403；operator key 允许；非法 action/未知字段/body 不改变状态（若实现要求空 body，需验证）。
- 失败池列表不含已软删除任务；失败池对象字段/时间 RFC3339 正确。

在 `internal/httpapi/failure_action_test.go` 增加：
- `GET /failure-action?token=...` 返回 200 HTML 确认页、包含任务名/动作/确认按钮，且数据库状态仍为 open。
- `POST /failure-action`（form `token=...`）改为 ignored/handled 并返回结果页；重复 POST 幂等结果页；不存在的 token/篡改/过期返回 400 且不修改。
- 新失败替代旧 run、任务已 resolved/软删除时返回友好结果页且不修改最新状态。
- 任务名/错误摘要含 `<script>` 时 HTML 转义；响应包含 middleware 的 `Cache-Control: no-store`、`Referrer-Policy: no-referrer`、CSP；访问日志（用 buffer logger）不含 token。
- 验证 `NewRouter` 不因 `/ui` StaticFS 与 `/failure-action` 路由冲突 panic。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/httpapi -run 'TestFailurePool|TestFailureAction' -count=1`
Expected: FAIL。

- [ ] **Step 3: 实现 HTTP 层**

- `internal/httpapi/middleware.go` 增加 `authMethodKey`/`authMethodFrom`，在 API key/session 分支设置；不影响现有认证。
- `failure_pool.go`：解析 query/DTO/handlers；`fail` 已映射 `ErrNotFound`/`ErrConflict`/ValidationError；actions 用 `authScopeFrom`/`authMethodFrom`/`ClientIP`/`UserAgent`/`requestIDFrom` 组装 meta；日志/响应不回显 token。
- `failure_action_page.go`：
  - 使用 `html/template` 解析内嵌模板（确认页/结果页/错误页），标签使用 `/ui/style.css`，表单 action `/failure-action`，hidden `token`；不加载脚本/外部资源；所有动态字段由模板转义。
  - GET 读 `token` 查询参数并调用 `InspectFailureAction`；POST 用 `http.MaxBytesReader` 限制小 body，`ParseForm` 取 `token` 并调用 `ApplyFailureActionLink`；invalid/expired 统一 400 错误页，不区分内部原因；其他结果页 200；handler 只按 middleware 日志记录 path（不记录 raw query）。
- `router.go`：注册 operatorAPI 的 GET/actions 路由；在 `StaticFS` 之外注册 `router.GET("/failure-action", rateLimit, ...)` 与 `router.POST("/failure-action", rateLimit, ...)`（root 路径，无冲突）。
- 更新 `docs/design.md` 中 `/ui/failure-action` 为 `/failure-action`（可在本任务或 Task 10 完成）。

- [ ] **Step 4: 运行 httpapi 测试并通过**

Run: `go test ./internal/httpapi -count=1`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add internal/httpapi/failure_pool.go internal/httpapi/failure_action_page.go internal/httpapi/failure_pool_test.go internal/httpapi/failure_action_test.go internal/httpapi/router.go internal/httpapi/middleware.go
git commit -m "feat: expose failure pool API and action pages"
```

---

### Task 9: Web UI 失败任务池页面与 E2E

**Files:**
- Modify: `web/index.html`
- Modify: `web/style.css`
- Modify: `web/app.js`
- Modify: `scripts/ui_test.mjs`

**Interfaces:**
- Consumes: Task 8 API 与 `/failure-action` 页面链接。
- Produces: 顶部导航 `#tab-failures`（管理员/运维均可见，带待处理数量徽标 `#failure-pool-badge` 或页面 `#failure-pool-open-count`）；`#view-failures` 页面含状态筛选（open/ignored/handled/resolved/全部）、任务组筛选、刷新、表格/空状态/错误、上一页/下一页；行操作根据状态显示忽略/已处理/恢复监控；支持 `?view=failures` 深链和 30 秒轮询；登出清理状态。

- [ ] **Step 1: 写/改失败的 UI E2E 场景**

在 `scripts/ui_test.mjs` 的现有流程后增加（不破坏现有 fixture 断言）：
- 通过 API 创建一个最终失败任务（Shell 命令 `exit 1`，`max_attempts=1`，interval 长周期避免自动重复），手动触发并轮询 `/api/v1/runs?task_id=...` 直到 `status==='failed'`；打开 `#tab-failures`，断言行显示任务名、错误摘要、失败次数与 open 状态。
- 点击“忽略”后切换状态筛选“已忽略”看到该项，点击“恢复监控”回到待处理，再点击“已处理”并在“已处理”筛选下看到。
- 断言任务名/错误摘要含尖括号时按纯文本显示（可在错误命令或任务名测试；若不改任务名用错误摘要）。
- 用 `page.goto(base + '/ui/?view=failures')` 验证已登录会话直接打开失败任务池页签；确认测试结束删除测试任务（同时验证池项消失）。
- 在现有 operator 角色流程中补充：operator 可见 `#tab-failures` 并看到/操作失败池（或至少可见页面且写操作带 CSRF）。
- 运行 `node --check web/app.js`、`node --check scripts/ui_test.mjs`。

- [ ] **Step 2: 运行检查确认失败**

Run: `PATH=/tmp/opencode/node-v22.12.0-linux-x64/bin:$PATH node --check web/app.js && PATH=/tmp/opencode/node-v22.12.0-linux-x64/bin:$PATH node --check scripts/ui_test.mjs`
Expected: 语法通过但 E2E 因页面/元素不存在失败（记录基线）。

- [ ] **Step 3: 实现 Web UI**

`web/index.html`：新增页签/徽标和 `view-failures` 结构（风格与现有 tasks/runs 一致，使用 `role="tabpanel"`、`aria-labelledby`、`hidden`）。 `web/style.css`：添加失败池表格、状态 badge、恢复/操作按钮、确认页/结果页布局、徽标样式（响应式）；复用现有 `.panel`/`.table-wrap`/`.pager`/`.badge`。

`web/app.js`：
- state 增加 `failurePool` 列表/筛选/分页/信号/请求 id/加载时间；`showLogin` 重置；`startPolling` 增加 failures 分支（30 秒加载列表并更新徽标；若隐藏/加载中跳过）；`applyRole` 显示 `#tab-failures`（管理员和运维均显示）；`showView` 支持 `failures`，切换 tab/aria/hidden，加载列表；`enterApp` 根据 `URLSearchParams.get('view') === 'failures'` 进入对应视图（仅登录后生效）；绑定页签、筛选、刷新、分页、行操作事件。
- `loadFailurePool` 请求 `GET /failure-pool?state=...&group_id=...&page=...&page_size=...`，更新列表、总数、open 计数徽标（可额外以 `state=open&page_size=1` 取 total 或由列表计算）；渲染用 `el`/`textContent`，错误摘要截断显示并 `title` 完整内容；行操作 POST `failure-pool/:id/ignore|handle|restore`，成功后刷新；按钮禁用防重复。
- 任务组筛选选项复用/刷新任务组列表；空状态区分当前筛选无结果/池为空；切换状态重置 page=1；登出/失败 401 清理状态。
- 不修改现有任务/运行/签到/告警功能行为。

- [ ] **Step 4: 运行本地 UI E2E 并通过**

按仓库既有方式启动临时 `tickd`（18081 端口）并运行 `TICKD_UI_URL=http://127.0.0.1:18081 ... node scripts/ui_test.mjs`；预期 `UI E2E passed`。执行 `node --check` 与 `go test ./...` 确认静态资源嵌入/测试正常。

- [ ] **Step 5: 提交**

```bash
git add web/index.html web/style.css web/app.js scripts/ui_test.mjs
git commit -m "feat: add failure pool page to web ui"
```

---

### Task 10: 文档、示例与全量验证

**Files:**
- Modify: `docs/design.md`
- Modify: `docs/api.md`
- Modify: `README.md`
- Verify: `compose.yaml`、`.env.example`（Task 1 已更新）

**Interfaces:** 无代码接口。

- [ ] **Step 1: 更新文档**

- `docs/design.md`：将确认页路径 `/ui/failure-action` 统一为 `/failure-action`；将新功能从“设计中”更新为已实现/待发布描述（保留 `| 状态 | v0.14.0 已实现 |`、`| 版本 | v0.14.0 |` 等发布声明不变）；补充实际测试覆盖和实现文件说明。
- `docs/api.md`：补充 `GET /failure-pool`、ignore/handle/restore、`/failure-action` GET/POST、字段/错误码/权限/CSRF/token 行为；确认无障碍/HTML 页面说明。
- `README.md`：更新能力列表、Web UI 页面说明、配置项/部署环境变量示例（`TICKD_FAILURE_DIGEST_*`、`TICKD_PUBLIC_URL`）、失败池使用说明与默认关闭/启用注意事项。
- 确认 `docs/design.md` 和 `compose.yaml` 的版本声明保持不变，不修改发布版本号。

- [ ] **Step 2: 运行全量验证**

Run:
```bash
make check
python3 scripts/check_release_version.py --version v0.14.0
go test -race ./...
git diff --check
```
Expected: 全部 PASS。运行本地 Playwright UI E2E 通过（如 Task 9 已运行，可再跑一次确认文档未影响）。

- [ ] **Step 3: 检查变更与提交**

检查 `git diff --stat` 无意外文件（尤其不提交 `.env`、数据库、日志、`__pycache__`），确认只包含功能/测试/文档变更；提交：

```bash
git add docs/design.md docs/api.md README.md
git commit -m "docs: document failure pool and daily digest"
```

- [ ] **Step 4: 最终交接**

运行 `git status --short --branch`，整理 PR 变更说明（功能、迁移 012、配置、默认关闭行为、验证结果、未发布/未部署说明），按仓库分支保护规则推送并创建 PR；等待 CI/自动合并，不主动发布版本或部署。
