# tickd 接入 notify-hub 告警设计

日期：2026-12-16
状态：待批准

## 背景与意图

tickd 目前只提供通用 Webhook 告警（`TICKD_ALERT_WEBHOOK_URL` + 可选 HMAC 签名），载荷是 tickd 自定义的 `event/task/run/log_tail`。notify-hub 是对外提供发送 API 的统一通知网关，要求 `POST /api/v1/notifications`、发送密钥、显式 `channels` 和不同的请求体结构。

目标是在 tickd 内新增可选的**原生 notify-hub 告警目标**，把 `run_failed` / `run_interrupted` 告警直接投递到 notify-hub 指定渠道，同时保留现有通用 Webhook 能力。tickd 仍不依赖 notify-hub 的代码或数据，只通过 HTTP API 集成。

## 目标与非目标

目标：

- tickd 可单独配置 notify-hub 告警，也可与现有 Webhook 同时启用；两者互不影响。
- 复用现有告警的异步、非阻塞、有界队列和重试语义，不阻塞任务状态流转。
- 遵循 notify-hub 外部程序接入契约：发送密钥、显式渠道、`title/content/severity/metadata/channels`、`Idempotency-Key`、检查 `status` 与 `deliveries`、按错误类型重试。
- 配置校验失败时启动失败；密钥支持文件读取并避免出现在日志与子进程环境变量中。
- 同步更新 `.env.example`、`compose.yaml`、README 和设计文档。

非目标：

- 不实现 notify-hub 管理能力：不创建/查询渠道、不自动发现渠道、不调用 `/api/v1/send/channels`、不管理发送密钥。
- 不改变告警触发条件、任务状态机、数据库结构、API 或 Web UI。
- 不修改 notify-hub 仓库。
- 不新增持久化告警队列或送达保证；仍为尽力而为，单个目标最多尝试 3 次。

## 方案选择

候选方案：

- **A（采用）**：在 `internal/alert` 内扩展为多目标投递器。保留现有队列和协调逻辑，按配置构造 `webhook` 与 `notify_hub` 目标；每个目标独立重试、独立记录结果，两者可在同一告警事件上同时投递。
- **B**：为 notify-hub 新增一套独立 dispatcher 和队列。隔离性好，但重复队列、重试、指标和启动接线，改动面更大。
- **C**：部署层桥接脚本，不改 tickd 代码。用户已排除；且需要维护额外组件和告警格式转换。

选择 A 的原因：改动集中在现有告警模块和配置层，复用已有非阻塞队列与生命周期，同时保持 Webhook 兼容。

## 配置设计

沿用现有配置：

| 变量 | 说明 |
| --- | --- |
| `TICKD_ALERT_WEBHOOK_URL` | 现有通用 Webhook 地址 |
| `TICKD_ALERT_WEBHOOK_SECRET` / `_FILE` | 现有 Webhook HMAC 密钥 |
| `TICKD_ALERT_ALLOW_INSECURE_HTTP` | 允许非 loopback HTTP；对 Webhook 和 notify-hub 同时生效 |
| `TICKD_ALERT_TIMEOUT` | 现有 Webhook 请求超时，默认 `10s` |
| `TICKD_ALERT_ON_INTERRUPTED` | 是否对 `run_interrupted` 告警 |

新增配置：

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `TICKD_ALERT_NOTIFY_HUB_URL` | 空 | notify-hub 基础地址，例如 `https://notify.pfei.online`；代码拼接 `/api/v1/notifications` |
| `TICKD_ALERT_NOTIFY_HUB_SEND_KEY` | 空 | notify-hub 发送密钥，与 `_FILE` 二选一 |
| `TICKD_ALERT_NOTIFY_HUB_SEND_KEY_FILE` | 空 | 发送密钥文件，容器内需可读 |
| `TICKD_ALERT_NOTIFY_HUB_CHANNELS` | 空 | 逗号分隔的渠道 ID 或名称，至少 1 个、最多 100 个 |
| `TICKD_ALERT_NOTIFY_HUB_TIMEOUT` | `25s` | notify-hub 请求超时，遵循接入指南建议 |

校验规则：

- notify-hub 基础地址必须是绝对 `http`/`https` URL、无 userinfo/query/fragment；非 loopback HTTP 必须显式设置 `TICKD_ALERT_ALLOW_INSECURE_HTTP=true`。
- 配置了 `TICKD_ALERT_NOTIFY_HUB_URL` 时必须配置非空发送密钥和至少一个渠道；渠道列表去重、去空白，单项不超过 200 字节，最多 100 项。
- 未配置 URL 但配置了发送密钥或渠道时启动失败，避免拼写错误导致静默禁用。
- Webhook 与 notify-hub 均未配置时告警保持禁用；任一已配置即启用。
- `TICKD_ALERT_NOTIFY_HUB_SEND_KEY` / `_FILE` 加入启动后的环境变量清理列表。

## 投递设计

### 协调与目标

- `internal/alert.Dispatcher` 保留 `Enqueue`、容量 100 队列、满时丢弃最旧告警的现有行为。
- 根据配置构造已启用目标（`webhook`、`notify_hub`）。每个告警事件对每个目标独立投递：同一事件的两个目标并发执行、各自重试，一个目标失败不影响另一个。
- 每个目标在共享的上下文中运行，进程优雅停机时取消等待和重试；目标 panic 按目标恢复并记录日志。
- 保留 `Enabled()` 供 runner/service 判断是否生成告警；改为判定任一目标启用。

### notify-hub 请求映射

请求：

- `POST <baseURL>/api/v1/notifications`
- `Content-Type: application/json`
- `X-API-Key: <send key>`
- `Idempotency-Key: tickd-<event>-<run_id>`（同一事件所有重试复用；长度不超过 200 字符）
- 不跟随重定向（保持现有告警客户端策略）

请求体：

| 字段 | 映射 |
| --- | --- |
| `title` | `[tickd] <task_name> <event>`，按 rune 截断到 200 字符 |
| `content` | 任务与运行摘要（task id/name/type、run id、status、attempt、duration、misfire、可选 exit_code/http_status、occurred_at），非空时追加 `log tail:` 与现有 4 KiB 日志尾部；按 rune 截断到 100000 字符 |
| `severity` | `run_failed` → `critical`；`run_interrupted` → `warning`；其他事件回退 `warning` |
| `metadata` | JSON 对象：`source: tickd`、`event`、`occurred_at`、`task_id`、`task_name`、`task_type`、`run_id`、`status`、`attempt`、`duration_ms`、`misfire`，有值时包含 `exit_code`、`http_status`；不包含日志正文 |
| `channels` | `TICKD_ALERT_NOTIFY_HUB_CHANNELS` 解析后的列表 |

### 响应与重试

- 只把 `201` 且响应 JSON 的 `status == "success"` 视为成功。
- `201` 但 `status` 为 `partial` / `failed` / `processing` / 缺失或响应不可解析：记录失败，不重试（相同幂等键重放不会重新投递）。
- `400/401/403/404/405/409/413` 及其他 4xx（除 `408`、`429`）为永久失败，不重试。
- `408`、`429`、`5xx`、网络错误和超时为可重试错误，单个目标最多尝试 3 次（含首次），同一事件复用同一幂等键。
- 可重试错误使用指数退避（首次重试前 1s，第二次前 2s）；响应带数字 `Retry-After` 且大于当前退避时采用 `Retry-After`（上限 30s）；等待可被上下文取消。
- 错误日志包含目标名、事件、run_id、HTTP 状态码或错误分类，不记录发送密钥、请求体或完整响应体。

## 指标与文档

- 告警投递指标调整为 `tickd_alert_deliveries_total{target,result}`：`target` 为 `webhook` / `notify_hub`，`result` 为 `success` / `failed` / `dropped`。队列满丢弃时按已启用目标分别计入 `dropped`。
- 更新 `docs/design.md`：D7 决策说明、6.11 告警章节、配置表、指标表、目录说明；现状仍保持通用 Webhook 为默认、notify-hub 为可选显式集成。
- 更新 `README.md`、`.env.example`、`compose.yaml`；不修改 notify-hub 仓库。

## 代码影响范围

- `internal/config/config.go`、`internal/config/config_test.go`
- `internal/alert/alert.go`、`internal/alert/notifyhub.go`（新增）、相关测试
- `internal/metrics/metrics.go`
- `cmd/tickd/main.go`（清理新增密钥环境变量；必要时启动日志）
- `.env.example`、`compose.yaml`、`README.md`、`docs/design.md`

不新增 Go 依赖。

## 测试策略

- 配置测试：合法 notify-hub 配置、HTTPS/loopback/显式放行校验、缺少 key/channels、key 与 `_FILE` 互斥、渠道去重与数量上限、仅有 key/channels 无 URL 拒绝、默认超时、Webhook 行为不回归。
- 告警测试（使用 `httptest` 模拟 notify-hub）：请求路径/头/请求体字段、severity 映射、title/content 截断、metadata 内容、幂等键稳定；201 success 成功；201 partial/failed 不重试；400/401 等不重试；429/5xx/网络错误重试且复用幂等键；`Retry-After` 生效；重定向不跟随；Webhook 与 notify-hub 同时启用时互不影响；队列满丢弃计数。
- 运行 `gofmt -l .`、`go vet ./...`、`go test -race ./...`。
