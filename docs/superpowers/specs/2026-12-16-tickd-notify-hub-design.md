# tickd 接入 notify-hub 告警设计

日期：2026-12-16
状态：已批准（主密钥、加密格式与脱敏约定参考 notify-hub）

## 背景与意图

tickd 目前只提供通用 Webhook 告警（`TICKD_ALERT_WEBHOOK_URL` + 可选 HMAC 签名），载荷是 tickd 自定义的 `event/task/run/log_tail`。notify-hub 是对外提供发送 API 的统一通知网关，要求 `POST /api/v1/notifications`、发送密钥、显式 `channels` 和不同的请求体结构。

目标是在 tickd 内新增可选的**原生 notify-hub 告警目标**，管理员可在 Web 管理界面配置 notify-hub 基础地址、可用渠道和发送密钥；发送密钥使用 32 字节主密钥以 AES-256-GCM 加密后存入 SQLite，接口响应、日志、配置文件和数据库中均不出现明文发送密钥。现有通用 Webhook 能力保持不变。tickd 仍不依赖 notify-hub 的代码或数据，只通过 HTTP API 集成。

主密钥配置、加解密格式、密钥脱敏和密文校验方式**参考 notify-hub 的实现约定**：`internal/secure` 使用相同的 `enc:v1:` 密文格式和 AES-256-GCM 参数；主密钥通过 `*_SECRET_KEY` / `*_SECRET_KEY_FILE` 二选一注入；敏感字段在响应中统一显示为 `***`，更新时省略或回传 `***` 保留原值。

## 目标与非目标

目标：

- 在现有 Web 管理界面新增管理员专用的告警设置页，配置 notify-hub 地址、渠道、发送密钥、超时和启用状态，保存后立即生效，无需重启。
- 发送密钥仅在保存请求中短暂经过内存，使用 AES-256-GCM 加密后落库；提供 `enc:v1:` 密文格式、启动解密校验和主密钥配置。
- notify-hub 可单独启用，也可与现有环境变量配置的 Webhook 同时启用；两者互不影响。
- 复用现有告警的异步、非阻塞、有界队列和重试语义，不阻塞任务状态流转。
- 遵循 notify-hub 外部程序接入契约：发送密钥、显式渠道、`title/content/severity/metadata/channels`、`Idempotency-Key`、检查 `status` 与 `deliveries`、按错误类型重试。
- 同步更新 `.env.example`、`compose.yaml`、README 和设计文档。

非目标：

- 不实现 notify-hub 管理能力：不创建/查询渠道、不自动发现渠道、不调用 `/api/v1/send/channels`、不管理发送密钥生命周期。
- 不把现有通用 Webhook 配置迁移到界面；Webhook 继续由现有 `TICKD_ALERT_WEBHOOK_*` 环境变量配置，保持兼容。
- 不改变告警触发条件、任务状态机、任务/运行 API 或调度逻辑。
- 不修改 notify-hub 仓库。
- 不新增持久化告警队列或送达保证；仍为尽力而为，单个目标最多尝试 3 次。

## 方案选择

候选方案：

- **A（采用）**：在 `internal/alert` 内扩展为多目标投递器，并新增 SQLite 告警设置表、管理员 API 和 Web 设置页。保留现有队列和协调逻辑，按配置构造 `webhook` 与 `notify_hub` 目标；每个目标独立重试、独立记录结果，两者可在同一告警事件上同时投递。
- **B**：为 notify-hub 新增一套独立 dispatcher 和队列。隔离性好，但重复队列、重试、指标和启动接线，改动面更大。
- **C**：部署层桥接脚本，不改 tickd 代码。用户已排除；且需要维护额外组件和告警格式转换。

选择 A 的原因：改动集中在现有告警模块、配置/存储层和 Web UI，复用已有非阻塞队列与生命周期，同时保持 Webhook 兼容。

## 主密钥与加密存储设计

新增必填启动配置（与 notify-hub 的 `NOTIFY_SECRET_KEY` 约定一致）：

| 变量 | 说明 |
| --- | --- |
| `TICKD_SECRET_KEY` | 32 字节主密钥，编码为 64 位十六进制或 base64；与 `_FILE` 二选一 |
| `TICKD_SECRET_KEY_FILE` | 主密钥文件；生产推荐 Docker Secret / 权限 600 文件，与数据库备份分开保管 |

- 启动时校验主密钥必须存在且恰好 32 字节；两个变量同时设置或内容无效时启动失败。解析规则参考 notify-hub：64 位十六进制或标准/base64url（含 raw 变体）解码后恰好 32 字节。
- 主密钥加入启动后的环境变量清理列表；不写入数据库、日志或 `compose.yaml`。生产推荐通过 `_FILE` 指向 Docker Secret 或权限 600 文件，并与数据库备份分开保管。
- 新增 `internal/secure`，实现与 notify-hub 保持同一格式：AES-256-GCM，随机 12 字节 nonce，密文格式 `enc:v1:<base64url(nonce||ciphertext)>`，`enc:v1:` 作为 AAD 绑定格式版本。
- 参考 notify-hub，`store.Open` 接收主密钥并初始化 `secure.Cipher`，由存储层负责设置项的加密/解密；SQLite DSN 启用 `PRAGMA secure_delete(1)`，数据库文件权限继续限制为 `0600`。
- SQLite `alert_settings` 表中的 `notify_hub_send_key` 只保存密文或空字符串；任何时刻都不写入明文，也不接受明文回退。启动迁移后校验该表已有密文：非空值必须是合法 `enc:v1:` 密文且能被当前主密钥解密，否则启动失败并提示检查 `TICKD_SECRET_KEY`，不覆盖数据库。
- 使用新密钥替换发送密钥时只写入新的密文；重新保存其他字段时允许使用新 nonce 重新加密已有密钥或保留原密文，二者都不产生明文落盘。
- 丢失主密钥后加密的发送密钥不可恢复，需在界面重新录入发送密钥；升级到本版本前已有部署必须先在环境变量或密钥文件中配置 `TICKD_SECRET_KEY`。
- 新增 SQLite 迁移 `007_alert_settings.sql`：

```sql
CREATE TABLE alert_settings (
    id                         INTEGER PRIMARY KEY CHECK (id = 1),
    notify_hub_enabled         INTEGER NOT NULL DEFAULT 0,
    notify_hub_url             TEXT NOT NULL DEFAULT '',
    notify_hub_channels        TEXT NOT NULL DEFAULT '[]',
    notify_hub_send_key        TEXT NOT NULL DEFAULT '',
    notify_hub_timeout_seconds INTEGER NOT NULL DEFAULT 25,
    updated_at                 INTEGER NOT NULL
);
```

- `notify_hub_channels` 保存 JSON 字符串数组；读取时无记录返回默认关闭配置，保存时按 `id = 1` upsert。
- 发送密钥不返回明文、摘要或部分掩码；响应参考 notify-hub 脱敏约定：已保存时字段返回固定占位符 `***`，未保存时返回空字符串 `""`，前端据此显示「已保存；留空保持不变」。

## 界面与 API 设计

### 管理界面

- 顶部导航新增管理员可见的「告警设置」页签；运维角色不可见，访问按现有角色逻辑回退。
- 表单字段：启用 notify-hub（checkbox）、基础地址、渠道（逗号分隔，支持渠道 ID 或名称）、请求超时（秒，默认 25）、发送密钥（password 输入框）。
- 发送密钥输入框始终不预填已有值；已保存时显示「已保存；留空保持不变」提示。保存时：
  - 输入新密钥 → 替换并加密保存；
  - 留空或 `***` → 保留已有密文；若此前没有密钥且启用 notify-hub，则返回校验错误。
- 页面加载通过 `GET /api/v1/settings/alerts` 读取设置；保存通过 `PUT /api/v1/settings/alerts`，沿用 Cookie 会话 + CSRF token 和现有错误提示/Toast 风格。
- 密钥输入值不写入 `localStorage`/`sessionStorage`，保存成功或失败后不在页面持久显示，日志与 DOM 错误中不回显密钥。
- 保存成功后服务重新加载告警目标，立即生效；无需重启进程。

### API

仅管理员可访问（挂在现有 `adminOnly` 路由组）：

`GET /api/v1/settings/alerts`

```json
{
  "notify_hub": {
    "enabled": true,
    "url": "https://notify.pfei.online",
    "channels": ["ops-mail"],
    "timeout_seconds": 25,
    "send_key": "***",
    "updated_at": "2026-12-16T08:00:00Z"
  }
}
```

`PUT /api/v1/settings/alerts` 请求体：

```json
{
  "notify_hub": {
    "enabled": true,
    "url": "https://notify.pfei.online",
    "channels": ["ops-mail", "ops-webhook"],
    "timeout_seconds": 25,
    "send_key": "nh_send_..."
  }
}
```

- `send_key` 省略、空字符串或 `***` 表示保留已有密钥；非空且非 `***` 表示替换。响应中 `send_key` 已保存时只返回 `***`，不返回真实密钥。
- 保存成功返回 `200` 和更新后的同一 GET 结构；参数校验失败返回 `400 invalid_request`。
- 审计日志记录设置变更事件、启用状态、渠道数量、操作者角色/`request_id`，不记录密钥、URL 查询串或配置内容。

### 校验规则

- `enabled=true` 时：基础地址必填，必须是绝对 `http`/`https` URL、无 userinfo/query/fragment；非 loopback HTTP 必须显式设置现有 `TICKD_ALERT_ALLOW_INSECURE_HTTP=true`；渠道至少 1 个、最多 100 个；必须存在已有或新提供的发送密钥。
- `enabled=false` 时允许空地址/空渠道；非空字段仍做格式校验；超时范围 5~300 秒，默认 25 秒。
- 渠道列表去空白、去重（按现有 `parseList` 规则）、单项不超过 200 字节、最多 100 项。
- 基础地址保存时去掉尾部 `/`，代码拼接 `/api/v1/notifications`。

## 投递设计

### 协调与目标

- `internal/alert.Dispatcher` 保留 `Enqueue`、容量 100 队列、满时丢弃最旧告警的现有行为。
- Webhook 目标继续由启动配置决定；notify-hub 目标由数据库设置构造，支持运行时替换/关闭（并发安全的原子配置），保存设置后立即生效。
- `Start` 始终启动投递 worker（即使启动时未启用任何目标，以便之后通过界面开启 notify-hub）；`Enqueue` / `Enabled` 按当前有效目标判断。
- 每个告警事件对每个已启用目标独立投递：同一事件的两个目标并发执行、各自重试，一个目标失败不影响另一个。
- 每个目标在共享的上下文中运行，进程优雅停机时取消等待和重试；目标 panic 按目标恢复并记录日志。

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
| `channels` | 设置中保存的渠道列表 |

### 响应与重试

- 只把 `201` 且响应 JSON 的 `status == "success"` 视为成功。
- `201` 但 `status` 为 `partial` / `failed` / `processing` / 缺失或响应不可解析：记录失败，不重试（相同幂等键重放不会重新投递）。
- `400/401/403/404/405/409/413` 及其他 4xx（除 `408`、`429`）为永久失败，不重试。
- `408`、`429`、`5xx`、网络错误和超时为可重试错误，单个目标最多尝试 3 次（含首次），同一事件复用同一幂等键。
- 可重试错误使用指数退避（首次重试前 1s，第二次前 2s）；响应带数字 `Retry-After` 且大于当前退避时采用 `Retry-After`（上限 30s）；等待可被上下文取消。
- 错误日志包含目标名、事件、run_id、HTTP 状态码或错误分类，不记录发送密钥、请求体或完整响应体。

## 指标与文档

- 告警投递指标调整为 `tickd_alert_deliveries_total{target,result}`：`target` 为 `webhook` / `notify_hub`，`result` 为 `success` / `failed` / `dropped`。队列满丢弃时按已启用目标分别计入 `dropped`。
- 更新 `docs/design.md`：D7 决策说明、6.11 告警章节、数据模型（`alert_settings`）、配置表（新增 `TICKD_SECRET_KEY`）、指标表、安全设计（加密存储与主密钥）、目录说明。
- 更新 `README.md`、`.env.example`、`compose.yaml`（`TICKD_SECRET_KEY` / `_FILE` 映射）；不修改 notify-hub 仓库。

## 代码影响范围

- `internal/secure/`（新增 AES-256-GCM 加解密及测试）
- `internal/config/config.go`、`internal/config/config_test.go`
- `internal/store/`（`store.Open` 接收主密钥、迁移 `007_alert_settings.sql`、设置存取与加密校验方法及测试）
- `internal/service/`（设置校验、加密/保留密钥、更新告警目标）
- `internal/alert/alert.go`、`internal/alert/notifyhub.go`（新增）、相关测试
- `internal/httpapi/`（管理员设置 API 及测试）
- `web/index.html`、`web/app.js`、`web/style.css`
- `cmd/tickd/main.go`（主密钥清理、初始化加密器、启动加载设置、告警启动顺序）
- `.env.example`、`compose.yaml`、`README.md`、`docs/design.md`

不新增第三方 Go 依赖。

## 测试策略

- 加密测试：加解密往返、随机 nonce 不同、错误密钥/篡改密文失败、前缀与格式校验、`TICKD_SECRET_KEY` hex/base64/文件解析和启动缺失/非法校验。
- 存储/服务测试：迁移创建 `alert_settings`；保存后数据库原始值为 `enc:v1:` 密文且不包含明文发送密钥；保留已有密钥、替换密钥、启用校验；启动加载时主密钥不匹配或库中出现非密文值报错。
- API 测试：管理员 GET/PUT、运维 403、未认证 401、响应不含真实密钥（已配置只返回 `***`）、CSRF 校验沿用现有会话路径、校验错误不回显密钥、保存后立即更新告警目标。
- 告警测试（使用 `httptest` 模拟 notify-hub）：请求路径/头/请求体字段、severity 映射、title/content 截断、metadata 内容、幂等键稳定；201 success 成功；201 partial/failed 不重试；400/401 等不重试；429/5xx/网络错误重试且复用幂等键；`Retry-After` 生效；重定向不跟随；Webhook 与 notify-hub 同时启用时互不影响；队列满丢弃计数；运行时启用/停用 notify-hub 生效。
- Web UI：新增告警设置页菜单/表单/保存/错误提示，密钥输入不回填；必要时补充 UI E2E。
- 运行 `gofmt -l .`、`go vet ./...`、`go test -race ./...`。
