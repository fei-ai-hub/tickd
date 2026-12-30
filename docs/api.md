# tickd API 参考

- Base URL：`http://127.0.0.1:8080`
- API 前缀：`/api/v1`
- Content-Type：`application/json; charset=utf-8`
- 时间：RFC3339 UTC，例如 `2026-12-12T02:00:00Z`

## 鉴权

API 客户端支持两种 Header：

```http
X-API-Key: <key>
```

或：

```http
Authorization: Bearer <key>
```

| 密钥 | 权限 |
|---|---|
| `TICKD_ADMIN_KEY` | 全部权限 |
| `TICKD_OPERATOR_KEY` | 读取任务、任务组、运行和失败任务池、手动触发、取消运行、读取日志、对失败任务池执行忽略/已处理/恢复；不能创建、修改、删除、暂停/恢复任务，也不能创建、修改、删除任务组 |

API Key 只用于程序化 API 客户端，不能用于 Web UI 登录。认证失败按客户端 IP 限流。响应头 `X-Request-ID` 可用于排查。

Web UI 使用独立的用户名和密码，由 `TICKD_ADMIN_USERNAME` / `TICKD_ADMIN_PASSWORD` 和可选的 `TICKD_OPERATOR_USERNAME` / `TICKD_OPERATOR_PASSWORD` 配置。密码至少 12 字符、最多 72 字节。环境变量中的密码是**初始/重置密码**：首次登录后必须设置自己的新密码，新密码以 bcrypt 哈希保存在 SQLite；之后环境变量不变时不会覆盖用户密码。忘记密码时，把环境变量密码改成新的临时密码并重启 tickd，即可重置并再次强制改密。未设置某个角色的环境密码时，该角色的密码登录被禁用。

## Web UI 与浏览器会话

Web UI 位于 `/ui/`，访问 `/` 会重定向到 `/ui/`。静态资源由同一个二进制通过 `go:embed` 提供，不启用 CORS，也不需要单独的前端容器。

浏览器登录流程：

1. `POST /api/v1/session`，提交 JSON 用户名和密码。
2. 服务端设置 `HttpOnly; SameSite=Strict; Path=/` 的 `tickd_session` Cookie；HTTPS 下自动带 `Secure`。
3. 响应返回当前角色、用户名和 CSRF token。浏览器只在内存中保存 CSRF token，不把用户名或密码写入 localStorage/sessionStorage。
4. 如果 `must_change_password` 为 `true`（首次登录或管理员重置后），浏览器必须先调用 `POST /api/v1/session/password` 设置新密码；在此之前除会话查询、改密和退出外的接口返回 `403 password_change_required`。
5. 使用 Cookie 认证时，所有非 GET/HEAD/OPTIONS 请求必须带 `X-CSRF-Token`；API Key 认证的请求不校验 CSRF。

修改密码成功后服务端会销毁该角色的其他会话，并签发新的 `tickd_session` Cookie。会话保存在服务端内存，空闲 30 分钟或创建满 12 小时后失效；进程重启后全部失效，需要重新登录。

## 错误格式

```json
{
  "error": {
    "code": "invalid_schedule",
    "message": "invalid cron expression",
    "field": "schedule.cron",
    "request_id": "d6a24a77-0366-4709-9b8e-91783f30ef27"
  }
}
```

| HTTP | code | 场景 |
|---|---|---|
| 400 | `invalid_request` | JSON 或字段不合法 |
| 400 | `invalid_password` | 当前密码错误或新密码不符合策略 |
| 401 | `unauthorized` | 缺少或错误的用户名/密码或密钥 |
| 403 | `forbidden` | 密钥或会话权限不足 |
| 403 | `csrf_invalid` | 会话请求缺少或使用了错误的 CSRF token |
| 403 | `password_change_required` | 首次登录或重置后必须先修改密码 |
| 404 | `not_found` / `log_not_found` | 资源或日志不存在 |
| 409 | `conflict` | 并发冲突、重名、任务正在运行、运行已结束 |
| 409 | `queue_full` | 手动触发时队列已满 |
| 413 | `payload_too_large` | 请求体超过 1 MiB |
| 422 | `invalid_schedule` | cron、时区、run_at 不合法 |
| 429 | `rate_limited` | 请求或认证失败过多 |
| 500 | `internal` | 未预期错误 |
| 502 | `upstream_error` | notify-hub 等上游服务请求失败、超时或响应无效 |
| 503 | `auth_not_configured` | 未配置 Web UI 用户名/密码 |
| 503 | `shutting_down` | 进程正在停机 |

## 会话接口

### 登录

`POST /api/v1/session`

使用用户名和密码认证，请求体：

```json
{
  "username": "admin",
  "password": "replace-with-a-strong-password"
}
```

成功返回 `200`，设置会话 Cookie：

```json
{
  "role": "admin",
  "username": "admin",
  "csrf_token": "lXQ...",
  "expires_at": "2026-12-13T22:00:00Z",
  "must_change_password": true
}
```

用户名或密码错误返回 `401 unauthorized`，不区分具体原因；失败次数按客户端 IP 限流。未配置密码登录时返回 `503 auth_not_configured`。`must_change_password` 为 `true` 时必须先调用改密接口。

### 修改密码

`POST /api/v1/session/password`

需要会话 Cookie 和 `X-CSRF-Token`，请求体：

```json
{
  "current_password": "current-password",
  "new_password": "new-strong-password"
}
```

成功返回 `200`，结构与登录响应相同（`must_change_password` 为 `false`），并设置新的会话 Cookie；该角色的其他会话会立即失效。新密码至少 12 字符、最多 72 字节，且不能与当前密码相同。当前密码错误或新密码不合规返回 `400 invalid_password`。

### 忘记密码重置

浏览器不提供匿名重置入口。忘记密码时，在部署主机上修改对应账号的 `TICKD_ADMIN_PASSWORD` / `TICKD_OPERATOR_PASSWORD`（或对应 `_FILE` 的内容）为新的临时密码，重启 tickd。服务启动时检测到环境密码指纹变化，会把数据库中的密码重置为该临时密码，并设置 `must_change_password`；使用临时密码登录后必须立即设置新密码。环境密码未变化时不会覆盖用户已修改的密码。API Key 不受影响。

### 查询当前会话

`GET /api/v1/session`

返回与登录相同的结构，需要有效的会话 Cookie。没有有效 Cookie 时返回 `401 unauthorized`。

### 退出登录

`DELETE /api/v1/session`

需要 Cookie 认证和 `X-CSRF-Token`。销毁服务端会话并清除 Cookie，返回 `204`。

## 签到插件

签到页面由 `TICKD_CHECKIN_DIR` 下的插件目录驱动。插件是宿主机上的可信文件，不能通过 API 上传；新增插件后无需重启 tickd，下一次请求会重新扫描目录。完整的插件开发规范见 [`../checkins/PLUGIN_GUIDE.md`](../checkins/PLUGIN_GUIDE.md)。

每个插件目录包含 `plugin.json` 和入口文件，例如：

```json
{
  "id": "v2ex",
  "name": "V2EX",
  "description": "每天领取 V2EX 每日登录奖励",
  "entry": "checkin.py",
  "interpreter": "python3",
  "args": ["--json"],
  "timeout_seconds": 120,
  "schedule": {"cron": "30 9,10 * * *", "timezone": "Asia/Shanghai"},
  "fields": [
    {
      "key": "V2EX_COOKIE",
      "label": "V2EX Cookie",
      "type": "textarea",
      "required": true,
      "secret": true,
      "file": true,
      "help": "从浏览器请求头复制完整 Cookie"
    }
  ]
}
```

- `fields[].key` 会作为 Shell 任务的环境变量名传给插件，不能以 `TICKD_` 开头。
- `type` 支持 `text`、`password`、`textarea`、`select`、`checkbox`：
  - `select` 声明 `options: [{"value":"...","label":"..."}]`（1~100 项，value 不重复）和可选 `default`；保存值必须是允许项之一。
  - `checkbox` 可选 `default: "true"|"false"`（默认 `"false"`）；UI 提交 `"true"`/`"false"`，保存为小写字符串。
  - 非 secret/file 字段可声明 `default`；字段为空时使用默认值，`required` 最终仍不能为空（checkbox 必填要求为 `"true"`）。
  - `options` 仅用于 `select`；`secret` 仅适用于 `text`/`password`/`textarea`，secret 字段禁止 `default`；非法 manifest 会被列入 `warnings`。
- 签到字段 DTO 返回 `default` 和 `options`（仅 select 返回 options）；保存非法枚举或布尔值返回 `400 invalid_request`，字段路径为 `values.<key>`。
- `secret: true` 的字段在 API 响应中替换为 `***`；保存时发送空字符串或 `***` 会保留已保存的值。
- `file: true`（必须同时 `secret: true`）表示值写入 `TICKD_CHECKIN_DIR/.secrets/<plugin>/` 下以 `<key>.` 为前缀的唯一文件（目录 `0700`、文件 `0600`），任务环境变量为 `<key>_FILE` 路径，不把明文写入任务配置或运行快照。V2EX、NodeSeek 脚本分别通过 `V2EX_COOKIE_FILE`、`NODESEEK_COOKIE_FILE` 读取。
- 保存插件配置会在 tickd 中创建或更新名为 `checkin-<id>` 的 Shell 任务，并通过 `checkin_sites` 映射表按任务 ID 关联插件；任务重命名不会导致签到页失联。调度来自插件 manifest，任务之后也可在任务页面查看和管理。
- 某个插件 manifest 或入口文件损坏时会被跳过，`GET /api/v1/checkins` 通过 `warnings` 返回错误信息，其他插件仍可加载。

签到接口仅管理员可用。

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/v1/checkins` | 插件列表、配置状态、脱敏后的输入和最近运行；无效插件放入 `warnings` |
| PUT | `/api/v1/checkins/{plugin}` | 保存插件自定义输入，创建或更新对应任务 |
| POST | `/api/v1/checkins/{plugin}/run` | 立即触发签到任务 |

保存请求：

```json
{
  "values": {
    "V2EX_COOKIE": "A2=...; PB3_SESSION=..."
  }
}
```

保存成功返回与列表项相同结构。插件不存在返回 `404 not_found`，字段不合法返回 `400 invalid_request`。

## 任务对象

```json
{
  "id": "01a26a7f-be79-761a-9563-e267d0b8f4f6",
  "name": "backup",
  "description": "每日全量备份",
  "group_id": null,
  "group_name": "",
  "type": "shell",
  "schedule": {
    "kind": "cron",
    "cron": "0 3 * * *",
    "timezone": "Asia/Shanghai"
  },
  "config": {
    "command": "./backup.sh --full"
  },
  "enabled": true,
  "paused": false,
  "revision": 1,
  "next_run_at": "2026-12-12T19:00:00Z",
  "timeout_seconds": 1800,
  "max_attempts": 3,
  "retry_backoff_seconds": 60,
  "jitter_seconds": 0,
  "concurrency_policy": "forbid",
  "misfire_policy": "skip",
  "idempotent": false,
  "alert_enabled": true,
  "alert_on_success": false,
  "created_at": "2026-12-12T10:00:00Z",
  "updated_at": "2026-12-12T10:00:00Z"
}
```

列表与详情中的任务对象始终包含 `alert_enabled`、`alert_on_success`、`group_id`、`group_name`。未分组时 `group_id` 为 `null`，`group_name` 为空字符串；已分组时 `group_id` 为任务组 ID，`group_name` 为查询时关联的当前组名（组改名后立即反映，无需更新任务行）。创建、修改、暂停/恢复任务响应同样包含这些字段。

## 调度配置

### cron

```json
{"kind": "cron", "cron": "0 3 * * *", "timezone": "Asia/Shanghai"}
```

标准 5 字段 cron（分钟级）。支持 `*`、范围、列表、步长和月份/星期名称；不接受 `@every` 等描述符。时区使用 IANA 名称，默认 `UTC`。

### interval

```json
{"kind": "interval", "interval_seconds": 300, "timezone": "UTC"}
```

首次执行在创建后一个间隔；后续按计划时间推进，不随执行耗时漂移。

### once

```json
{"kind": "once", "run_at": "2026-12-13T03:00:00Z"}
```

`run_at` 必须是未来时间。执行完成后任务自动禁用。

## 任务接口

### 创建任务

`POST /api/v1/tasks`（管理员）

```json
{
  "name": "backup",
  "description": "每日全量备份",
  "group_id": null,
  "type": "shell",
  "schedule": {"kind": "cron", "cron": "0 3 * * *", "timezone": "Asia/Shanghai"},
  "config": {"command": "./backup.sh --full"},
  "timeout_seconds": 1800,
  "max_attempts": 3,
  "retry_backoff_seconds": 60,
  "jitter_seconds": 0,
  "concurrency_policy": "forbid",
  "misfire_policy": "skip",
  "idempotent": false,
  "alert_enabled": true,
  "alert_on_success": false
}
```

成功返回 `201` 和任务对象。

字段：

| 字段 | 必填 | 默认值 | 说明 |
|---|---|---|---|
| `name` | 是 | | 1~64 字符，字母/数字/`.`/`-`/`_`，不能以 `.` 开头 |
| `group_id` | 否 | 未分组 | 可选任务组 ID；省略、`null` 或空字符串表示未分组，非空值必须指向已存在的任务组，否则返回 `400 invalid_request`（字段 `group_id`） |
| `type` | 是 | | `shell` 或 `http` |
| `schedule` | 是 | | 见上文 |
| `config` | 是 | | 见下文 |
| `timeout_seconds` | 否 | `300` | 1 到 `TICKD_MAX_TIMEOUT` |
| `max_attempts` | 否 | `1` | 1~10，包含首次执行 |
| `retry_backoff_seconds` | 否 | `30` | 0~3600，指数退避基数 |
| `jitter_seconds` | 否 | `0` | 0~3600 |
| `concurrency_policy` | 否 | `forbid` | `forbid` / `allow` |
| `misfire_policy` | 否 | `skip` | `skip` / `run_once` |
| `idempotent` | 否 | `false` | 崩溃恢复时是否允许自动重试 |
| `alert_enabled` | 否 | `true` | 告警总开关；关闭后不发送 `run_failed`、`run_interrupted` 或 `run_succeeded` 通知并记录 `disabled` |
| `alert_on_success` | 否 | `false` | 是否在最终成功后发送 `run_succeeded` 通知；仅在 `alert_enabled=true` 时生效 |

### 任务列表

`GET /api/v1/tasks`

查询参数：`enabled=true|false`、`type=shell|http`、`group_id=<任务组 ID>|none`、`q=<name>`、`page`、`page_size`（最大 100，`page` 最大 1000000）。

- `group_id` 省略或空字符串：不按组筛选；`group_id=none`：仅返回未分组任务；`group_id=<任务组 ID>`：仅返回该组任务。不存在的任务组 ID 返回空列表（与 `type` 筛选行为一致）。
- `group_id` 可与 `enabled`、`type`、`q` 和分页参数组合使用。
- 列表项任务对象均包含 `group_id` 和 `group_name`。

列表项**不包含** `config`，避免大配置随列表轮询传输；需要完整配置时调用任务详情接口。

```json
{"items": [], "page": 1, "page_size": 20, "total": 0}
```

### 分组任务列表

`GET /api/v1/tasks/grouped`

用于 Web 管理界面按任务组展示任务。查询参数：`group_id=<任务组 ID>|none`（可选）。

返回始终包含全部任务组的元数据（含空组，`task_count` 为活跃任务数），任务只包含摘要字段（不返回 `config`）：

- `group_id` 省略或为空：各分组的 `tasks` 包含组内任务，`ungrouped.tasks` 包含未分组任务。
- `group_id=<任务组 ID>`：仅该分组的 `tasks` 有值，其余分组 `tasks` 为空数组，`ungrouped` 为空。
- `group_id=none`：所有分组 `tasks` 为空数组，`ungrouped.tasks` 包含未分组任务。
- 不存在的任务组 ID：返回全部任务组元数据，但各分组与未分组均无任务，`total` 为 `0`。

```json
{
  "groups": [
    {
      "id": "01a2a3b4-c5d6-7e8f-9012-3456789abcde",
      "name": "每日签到",
      "description": "",
      "task_count": 1,
      "created_at": "2026-12-12T10:00:00Z",
      "updated_at": "2026-12-12T10:00:00Z",
      "tasks": [
        {
          "id": "01a2a3b4-c5d6-7e8f-9012-3456789abcdf",
          "name": "hello",
          "group_id": "01a2a3b4-c5d6-7e8f-9012-3456789abcde",
          "group_name": "每日签到",
          "type": "shell"
        }
      ]
    }
  ],
  "ungrouped": {"task_count": 0, "tasks": []},
  "total": 1
}
```

### 任务详情

`GET /api/v1/tasks/{id}`

返回完整任务对象，包含 `config`。使用 operator 密钥时，`config.env` 的值和敏感 HTTP Header（Authorization、Cookie、token 等）会替换为 `***`。

### 修改任务

`PATCH /api/v1/tasks/{id}`（管理员）

请求体可以只包含要修改的字段，支持创建接口的全部字段（含 `alert_enabled`、`alert_on_success`、`group_id`）以及 `enabled`。`enabled=false` 等价暂停（同时设置 `paused=true`），`enabled=true` 恢复；修改调度后会从当前时间重新计算 `next_run_at`，不会补跑旧周期。修改 `alert_enabled` 或 `alert_on_success` 不改变已生成/运行中运行的快照，后续新运行使用新值；缺少 `alert_enabled` 的历史快照按开启告警处理，缺少 `alert_on_success` 按不发送成功通知处理。

`group_id` 采用可空可选字段语义：省略表示保持不变（修改名称、描述、告警等不会清除分组）；`null` 或空字符串表示解除分组；非空值必须指向已存在的任务组，否则返回 `400 invalid_request`（字段 `group_id`）。仅修改 `group_id` 不重新计算 `next_run_at`，不跳过排队中的运行，仍正常递增 `revision` 和 `updated_at`。暂停/恢复以及签到配置重新保存等部分更新流程均保留原 `group_id`。

```json
{
  "timeout_seconds": 600,
  "alert_enabled": false,
  "alert_on_success": false,
  "schedule": {"kind": "cron", "cron": "0 4 * * *", "timezone": "Asia/Shanghai"}
}
```

### 删除任务

`DELETE /api/v1/tasks/{id}`（管理员）

删除任务并同时删除该任务的全部运行记录、运行告警明细、日志文件和自动任务工作目录 `<TICKD_WORK_DIR>/tasks/<task-id>`（显式自定义 `workdir` 子目录不删除），返回 `204`。若存在运行中的运行，返回 `409 conflict`，任务、运行记录与日志保持不变，需先取消运行或等待结束后再删除；任务删除后按任务查询运行记录不再返回历史记录。

### 暂停 / 恢复

- `POST /api/v1/tasks/{id}/pause`：停止未来调度，排队中的运行标记为 `skipped(task_disabled)`；保留任务原 `group_id`。
- `POST /api/v1/tasks/{id}/resume`：从当前时间重算下一次，不补跑暂停期间；保留任务原 `group_id`。

### 手动触发

`POST /api/v1/tasks/{id}/run`

返回 `202`：

```json
{"run_id": "01a26a80-6ccb-79dc-92f3-ec81f39a7178", "status": "queued"}
```

任务使用当前配置快照。`forbid` 策略下正在运行时返回 `409 conflict`；队列满返回 `409 queue_full`。已暂停任务允许手动触发。

## 任务组接口

任务组用于对任务做轻量逻辑分组和筛选（纯分组管理）：一个任务最多属于一个任务组，也可以不属于任何组；组内任务的调度、执行、重试、并发、告警、工作目录、运行记录和日志完全独立，分组不写入运行快照。所有写接口仅管理员可用，`admin` 和 `operator` 均可读取任务组；请求体沿用严格 JSON 解析（拒绝未知字段），未鉴权返回 `401 unauthorized`，operator 写操作返回 `403 forbidden`。

| 方法 | 路径 | 权限 | 说明 |
|---|---|---|---|
| GET | `/api/v1/task-groups` | admin/operator | 列出全部任务组（按 `created_at ASC, id ASC`），不分页，返回 `{"items": [...]}` |
| POST | `/api/v1/task-groups` | admin | 创建任务组，返回 `201` 和任务组对象 |
| PATCH | `/api/v1/task-groups/{id}` | admin | 修改名称/描述，返回 `200` 和任务组对象 |
| DELETE | `/api/v1/task-groups/{id}` | admin | 删除任务组并解除组内任务归属，返回 `204` |

任务组对象：

```json
{
  "id": "01a26a80-4ce5-76af-b13e-9aba0eec5580",
  "name": "每日签到",
  "description": "签到相关任务",
  "task_count": 2,
  "created_at": "2026-12-21T08:00:00Z",
  "updated_at": "2026-12-21T08:00:00Z"
}
```

- `task_count` 为当前归属该组且未删除的任务数；删除任务不删除任务组，组内最后一个任务删除后 `task_count` 为 0。
- 创建请求 `{"name":"每日签到","description":"可选描述"}`；`description` 省略时为空字符串。成功返回 `201` 和任务组对象。
- `name`：去除首尾空白后必填，长度 1~64 个 Unicode 字符（按 rune 计数），禁止控制字符；修改时显式提交空名称返回 `400 invalid_request`（字段 `name`）。组名全局唯一、精确匹配（区分大小写），重名返回 `409 conflict`。
- `description`：可选，去除首尾空白，UTF-8 编码不超过 4096 字节，不允许 NUL 字符；不合法返回 `400 invalid_request`（字段 `description`）。
- 更新请求 `PATCH /api/v1/task-groups/{id}` 支持 `name`、`description` 任意子集，省略字段保持不变；空对象 `{}` 返回当前任务组且不修改 `updated_at`。任务组不存在返回 `404 not_found`。
- 删除任务组在单个事务中先将组内任务的 `group_id` 置空再删除任务组记录，返回 `204`；任务组不存在返回 `404 not_found`。此操作保留全部任务，不修改任务的 `revision`、`next_run_at`、`updated_at`、调度、状态、配置、运行记录或日志，也不影响后续调度和手动触发；组内任务之后在任务接口中表现为未分组（`group_id: null`、`group_name: ""`）。

错误码：

| HTTP | code | 场景 |
|---|---|---|
| 400 | `invalid_request` | 名称/描述不合法或请求体含未知字段（带 `field`） |
| 401 | `unauthorized` | 未认证 |
| 403 | `forbidden` | operator 调用任务组写接口 |
| 404 | `not_found` | 任务组不存在 |
| 409 | `conflict` | 任务组名称重复 |
| 413 | `payload_too_large` | 请求体超过 1 MiB |

与任务接口的关联：

- 任务对象（列表、详情、创建、修改、暂停/恢复响应）始终返回 `group_id` 和 `group_name`；未分组时分别为 `null` 和 `""`。
- `POST /api/v1/tasks` 的可选 `group_id` 省略、`null` 或空字符串表示未分组；非空值必须指向已存在的任务组，否则返回 `400 invalid_request`（字段 `group_id`）。
- `PATCH /api/v1/tasks/{id}` 的 `group_id`：省略表示保持不变；`null` 或空字符串表示解除分组；非空值必须指向已存在的任务组，否则返回 `400 invalid_request`（字段 `group_id`）。仅修改分组不重新计算 `next_run_at`、不跳过排队中的运行，仍递增 `revision` 和 `updated_at`。
- 重命名任务组后，任务列表和详情通过关联查询立即显示新组名，无需更新任务记录。
- 任务列表支持 `group_id=<任务组 ID>` 与 `group_id=none`（仅未分组）筛选，详见“任务列表”。运行记录不按任务组筛选，分组不进入运行快照。
- 签到插件新生成的任务默认为未分组；已有签到任务重新保存配置时保留当前分组。

## 执行配置

### Shell

```json
{
  "command": "./backup.sh --full",
  "env": {"MODE": "full", "TOKEN": "${ENV:BACKUP_TOKEN}"},
  "shell": "/bin/sh"
}
```

- `command` 必填，通过 `<shell> -lc <command>` 执行。
- `workdir` 可选：默认使用任务独立持久目录 `<TICKD_WORK_DIR>/tasks/<task_id>`，同一任务所有运行/重试共享该目录，不同任务互相隔离；显式设置为 `TICKD_WORK_DIR` 根目录时按默认任务目录处理（兼容旧任务），设置为根目录内其他子目录时按显式自定义目录执行（调用方自行避免多任务共用）；目录不存在时自动创建。
- `shell` 默认 `/bin/sh`。
- 支持 `${ENV:NAME}` 引用进程环境变量；缺失会直接失败。`TICKD_` 前缀为系统保留，不能用于任务环境变量或引用。

### HTTP

```json
{
  "method": "POST",
  "url": "https://example.com/hook",
  "headers": {"Authorization": "Bearer ${ENV:HOOK_TOKEN}"},
  "body": "{\"event\":\"tick\"}",
  "expected_status": [200, 201, 204],
  "follow_redirects": false,
  "allow_private_networks": false
}
```

- 默认期望 `200-299`。
- 默认拒绝回环、私网、链路本地和保留地址；内网请求需显式设置 `allow_private_networks: true`。
- `TICKD_HTTP_ALLOWED_HOSTS` 可进一步限制域名；`.example.com` 匹配其子域名。
- 默认不跟随重定向；开启后最多 5 跳，只允许同 host 且不允许 HTTPS→HTTP 降级，每一跳都重新检查地址。
- 响应体最多记录 64 KiB。
- v1 默认直连，不读取 `HTTP_PROXY`/`HTTPS_PROXY`；代理出口环境请使用 Shell 任务配合 `curl`。

## 运行接口

### 运行列表

`GET /api/v1/runs`

查询参数：`task_id`、`status`、`alert_status`、`trigger`、`retry_of_run_id`、`from`、`to`（RFC3339）、`page`、`page_size`。`status` 与 `alert_status` 支持逗号分隔多个值并匹配任一值（例如 `status=failed,timed_out`、`alert_status=failed,partial,dropped`）；`retry_of_run_id` 用于查询某次运行的下一次重试。

列表项为运行对象（字段与运行详情相同），包含通知/告警投递汇总状态 `alert_status`，**不包含** `alert_deliveries` 明细，避免列表变重。

```json
{
  "items": [
    {
      "id": "01a26a80-5887-70f5-8cca-5575822c636e",
      "task_id": "01a26a80-4ce5-76af-b13e-9aba0eec5580",
      "task_name": "hello",
      "task_type": "shell",
      "trigger": "schedule",
      "status": "failed",
      "alert_status": "partial",
      "attempt": 1,
      "scheduled_at": "2026-12-12T13:45:25Z",
      "started_at": "2026-12-12T13:45:25Z",
      "finished_at": "2026-12-12T13:45:30Z",
      "duration_ms": 5000,
      "exit_code": 1,
      "misfire": false,
      "log_available": true,
      "log_size": 291,
      "log_truncated": false,
      "created_at": "2026-12-12T13:45:25Z"
    }
  ],
  "page": 1,
  "page_size": 20,
  "total": 1
}
```

### 运行概览（统计）

`GET /api/v1/runs/summary`

查询参数：`task_id`、`trigger`、`from`、`to`（RFC3339）。统计范围按任务、触发方式和时间范围过滤，不应用 `status`、`alert_status` 或分页参数。

```json
{
  "total": 128,
  "running": 2,
  "succeeded": 120,
  "failed": 6,
  "alert_abnormal": 1,
  "avg_duration_ms": 1800
}
```

字段说明：`total` 为范围内运行总数；`running` 包含 `queued` 与 `running`；`succeeded` 为 `succeeded`；`failed` 包含 `failed` 与 `timed_out`；`alert_abnormal` 为 `alert_status` 属于 `failed`/`partial`/`dropped` 的运行数；`avg_duration_ms` 为已结束运行的平均耗时（毫秒）。

### 运行详情

`GET /api/v1/runs/{id}`

```json
{
  "id": "01a26a80-5887-70f5-8cca-5575822c636e",
  "task_id": "01a26a80-4ce5-76af-b13e-9aba0eec5580",
  "task_name": "hello",
  "task_type": "shell",
  "trigger": "schedule",
  "status": "succeeded",
  "alert_status": "",
  "attempt": 1,
  "scheduled_at": "2026-12-12T13:45:25Z",
  "started_at": "2026-12-12T13:45:25Z",
  "finished_at": "2026-12-12T13:45:25Z",
  "duration_ms": 6,
  "exit_code": 0,
  "misfire": false,
  "log_available": true,
  "log_size": 291,
  "log_truncated": false,
  "created_at": "2026-12-12T13:45:25Z"
}
```

运行状态：`queued`、`running`、`succeeded`、`failed`、`timed_out`、`canceled`、`skipped`、`interrupted`。

运行详情额外返回 `alert_deliveries`（无投递明细时不返回该字段），按固定顺序 `webhook`、`notify_hub` 排列，每项字段为 `target`、`status`、`error`（失败时可能包含，最多 1024 个字符）、`updated_at`。触发过告警的运行示例：

```json
{
  "id": "0193c3d0-0000-7000-8000-000000000002",
  "task_id": "0193c3d0-0000-7000-8000-000000000001",
  "task_name": "backup",
  "task_type": "shell",
  "trigger": "schedule",
  "status": "failed",
  "alert_status": "partial",
  "alert_deliveries": [
    {
      "target": "webhook",
      "status": "success",
      "updated_at": "2026-12-12T13:45:31Z"
    },
    {
      "target": "notify_hub",
      "status": "failed",
      "error": "notify-hub returned HTTP 401",
      "updated_at": "2026-12-12T13:45:32Z"
    }
  ],
  "attempt": 1,
  "scheduled_at": "2026-12-12T13:45:25Z",
  "started_at": "2026-12-12T13:45:25Z",
  "finished_at": "2026-12-12T13:45:30Z",
  "duration_ms": 5000,
  "exit_code": 1,
  "misfire": false,
  "log_available": true,
  "log_size": 512,
  "log_truncated": false,
  "created_at": "2026-12-12T13:45:25Z"
}
```

`alert_status` 为通知/告警投递汇总状态（`alert_status` 字段名保持兼容），含义如下：

| 值 | 说明 |
|---|---|
| `""` | 无告警事件（成功/取消/跳过等）、历史记录，或中断告警全局关闭 |
| `disabled` | 告警事件对应任务快照 `alert_enabled=false`，未入队（成功通知仅在 `alert_on_success=true` 且生成 `run_succeeded` 事件时出现） |
| `unconfigured` | 任务开启告警，但当前没有启用的告警目标 |
| `pending` | 已进入告警队列，等待投递完成 |
| `sent` | 所有已启用目标均成功 |
| `partial` | 至少一个目标成功且至少一个未成功 |
| `failed` | 所有目标均失败，或投递结果为空 |
| `dropped` | 告警队列已满导致事件被丢弃 |

`alert_deliveries[].status` 为单个目标投递状态：`success`、`failed`、`dropped`。`target` 固定为 `webhook` 或 `notify_hub`。

### 日志 tail

`GET /api/v1/runs/{id}/log?tail_lines=200`

返回 `text/plain`。`tail_lines` 默认 200，最大 5000；日志不存在返回 `404 log_not_found`。

### 取消运行

`POST /api/v1/runs/{id}/cancel`

- 排队中：直接取消，返回 `200`。
- 运行中：请求取消，返回 `202`；最终状态为 `canceled`。
- 已终态：返回 `409 conflict`。
- 取消后不进入重试。

## 告警设置接口

告警设置仅管理员可访问（管理员 API Key，或管理员会话 + CSRF）；通用 Webhook 仍由 `TICKD_ALERT_WEBHOOK_*` 环境变量配置。notify-hub 的目标渠道及最低级别由发送密钥绑定的任务路由决定，tickd 不再保存或提交 `channels`。

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/v1/settings/alerts` | 读取 notify-hub 告警设置（发送密钥脱敏为 `***`） |
| PUT | `/api/v1/settings/alerts` | 校验、保存并立即应用 notify-hub 告警设置 |
| GET | `/api/v1/settings/alerts/notify-hub/channels` | 使用已保存配置只读查询 notify-hub 当前路由可用渠道及 `min_severity` |

设置对象与保存请求：

```json
{
  "notify_hub": {
    "enabled": true,
    "url": "https://notify.pfei.online",
    "timeout_seconds": 25,
    "send_key": "***"
  }
}
```

- GET 响应额外包含 `updated_at`；未配置发送密钥时 `send_key` 为空字符串。
- PUT 中 `send_key` 省略、为空或 `***` 保留已有密钥；提供非空且不是 `***` 的值表示替换。请求体不接受 `channels` 字段（返回 `400 invalid_request`）。
- `enabled=true` 时 `url` 和发送密钥必填；`timeout_seconds` 范围 5~300，省略或 0 默认 25。
- 渠道查询响应：`{"items":[{"id":"...","name":"...","type":"...","min_severity":"warning"}]}`。tickd 后端使用已保存发送密钥请求 notify-hub `GET /api/v1/send/context` 并读取 `channels`；`route_enabled=false` 按 `route_id`/`route_name` 是否为空映射为 `route_not_configured`/`route_unavailable`/`route_disabled`，接口返回 `502 upstream_error` 且不返回过期渠道。未保存地址或发送密钥返回 `400 invalid_request`；上游失败返回 `502 upstream_error`，消息仅包含脱敏分类/状态码或白名单路由错误码（`route_not_configured`、`route_unavailable`、`route_disabled`），不包含发送密钥、地址或响应体。

## 失败任务池接口

失败任务池按任务记录最终失败后的当前异常（`failed`/`timed_out` 且重试链结束；`interrupted`/`canceled`/`skipped` 和等待重试的运行不入池）。任务后续最终成功会自动将异常标记为 `resolved`。管理员和运维（API Key 或 Web UI 会话）都可以查看池并执行忽略、已处理和恢复监控；会话写请求需要 CSRF token，未知请求体字段返回 `400 invalid_request`。

| 方法 | 路径 | 权限 | 说明 |
|---|---|---|---|
| GET | `/api/v1/failure-pool` | admin/operator | 查询失败任务池；默认 `state=open` |
| POST | `/api/v1/failure-pool/{id}/ignore` | admin/operator | 将当前异常标记为已忽略（`ignored`） |
| POST | `/api/v1/failure-pool/{id}/handle` | admin/operator | 将当前异常标记为已处理（`handled`） |
| POST | `/api/v1/failure-pool/{id}/restore` | admin/operator | 将已忽略/已处理项恢复为待处理（`open`） |
| GET | `/failure-action?token=...` | 有效 token | HTML 确认页；只展示操作确认，不修改状态 |
| POST | `/failure-action` | 有效 token | 表单字段 `token`；执行忽略/已处理并返回 HTML 结果页 |

列表查询参数：

- `state`：状态过滤，支持逗号多值；省略默认 `open`。取值 `open`（待处理）、`ignored`（已忽略）、`handled`（已处理）、`resolved`（已恢复）。
- `task_id`：按任务 ID 精确过滤。
- `group_id`：任务组 ID；`none` 仅返回未分组任务。
- `q`：按任务名称或错误摘要模糊匹配（不区分大小写，最多 128 个 Unicode 字符）。
- `page`（默认 1）、`page_size`（默认 20，最大 100）。

列表响应：

```json
{
  "items": [
    {
      "id": "01a2b1a6-8a25-7bc1-b968-29672b644732",
      "task_id": "01a2b1a6-8aa0-7c3b-9e3c-0f5e38d8a001",
      "task_name": "backup",
      "task_type": "shell",
      "group_id": "01a2b1a6-8a25-7bc1-b968-29672b644700",
      "group_name": "运维",
      "latest_run_id": "01a2b1a6-8a25-7bc1-b968-29672b644799",
      "status": "failed",
      "error_summary": "exit code 1",
      "failure_count": 2,
      "first_failed_at": "2026-12-26T01:00:01Z",
      "last_failed_at": "2026-12-26T03:00:01Z",
      "state": "open",
      "state_changed_at": "2026-12-26T01:00:01Z",
      "created_at": "2026-12-26T01:00:01Z",
      "updated_at": "2026-12-26T03:00:01Z"
    }
  ],
  "page": 1,
  "page_size": 20,
  "total": 1
}
```

字段说明：

- `id` 为失败池项 ID（UUIDv7），`task_id`/`task_name`/`task_type` 为任务及最近失败快照；`group_id`/`group_name` 为查询时当前任务组，未分组分别为 `null`/`""`。
- `latest_run_id` 是最近一次最终失败运行 ID；运行记录被保留策略清理后变为 `null`，池中的错误摘要、时间和次数快照继续保留。
- `status` 为 `failed` 或 `timed_out`；`error_summary` 为最近失败的脱敏单行摘要（最多 512 个 Unicode 字符）；`failure_count` 为本轮连续最终失败次数；时间均为 RFC3339 UTC。
- `state` 取值 `open`/`ignored`/`handled`/`resolved`。
- 列表项为空时 `items` 返回 `[]`；非法状态、过长 `q` 或分页参数返回 `400 invalid_request`，不存在资源返回 `404 not_found`。

动作接口：

- `POST` 请求体为空或严格空对象 `{}`；未知字段、`null` 或其他 JSON 返回 `400 invalid_request`。
- `ignore`/`handle` 对已处于目标状态的项幂等返回 `200`；`resolved` 项返回 `409 conflict`；不存在的 id 返回 `404 not_found`。
- `restore` 可将 `ignored`/`handled` 恢复为 `open`；`open` 重复恢复幂等返回 `200`；`resolved` 返回 `409 conflict`。
- 成功返回更新后的失败池对象；审计记录操作动作、来源（`web_ui`/`api`/`digest_link`）、操作者角色和请求信息，不记录 token。

### 签名操作确认页

- 每日 notify-hub 汇总中的每个任务包含忽略/已处理两个签名链接，格式为 `/failure-action?token=<token>`。token 使用由 `TICKD_SECRET_KEY` 派生的 HMAC-SHA256 密钥签名，固定 30 天过期，载荷绑定 `action`、`pool_id`、`task_id` 和失败运行 `run_id`（运行已清理时为空字符串）。
- `GET /failure-action?token=...` 只返回 HTML 确认页，不修改状态；`POST /failure-action` 使用 `application/x-www-form-urlencoded` 表单字段 `token` 执行动作并返回 HTML 结果页。
- token 无效、被篡改或过期返回 `400` HTML 错误页；token 指向旧失败运行、任务已恢复/已删除或重复提交时返回 `200` 友好结果页且不误改最新状态；重复提交幂等。
- 页面为服务端渲染并转义任务名和错误摘要，不加载脚本或外部资源，设置 `Cache-Control: no-store`、`Referrer-Policy: no-referrer`、`X-Content-Type-Options: nosniff`、`X-Frame-Options: DENY` 和严格 CSP；确认/提交接口按 IP 限流，访问日志不记录查询串 token。
- 每日汇总默认关闭（`TICKD_FAILURE_DIGEST_ENABLED=false`）；启用后要求配置 `TICKD_PUBLIC_URL`、`TICKD_FAILURE_DIGEST_TIME`（默认 `09:00`）和 `TICKD_FAILURE_DIGEST_TIMEZONE`（默认 `Asia/Shanghai`），每天当地计划时间存在 `open` 项时经已保存的 notify-hub 配置发送一次，空池/未配置/失败仅记录当天状态不重复推送。

## 系统接口

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/ui/` | Web 管理界面 |
| GET | `/failure-action?token=...` | 失败任务处理确认页（无脚本、服务端渲染） |
| POST | `/failure-action` | 执行签名操作链接（表单字段 `token`） |
| GET | `/healthz` | 进程存活 |
| GET | `/readyz` | 数据库可读且调度器心跳正常 |
| GET | `/metrics` | Prometheus 文本格式 |

`/metrics` 需要管理员或运维 API Key（`X-API-Key` 或 Bearer），并受 API 限流保护。

## curl 示例

```bash
export API=http://127.0.0.1:8080
export KEY='<admin key>'

# 创建任务
curl -s -X POST "$API/api/v1/tasks" \
  -H "X-API-Key: $KEY" \
  -H 'Content-Type: application/json' \
  -d '{
    "name": "hello",
    "type": "shell",
    "schedule": {"kind": "interval", "interval_seconds": 60},
    "config": {"command": "echo hello"}
  }'

# 手动触发
curl -s -X POST "$API/api/v1/tasks/<task-id>/run" -H "X-API-Key: $KEY"

# 查看运行
curl -s "$API/api/v1/runs?task_id=<task-id>" -H "X-API-Key: $KEY"

# 查看日志
curl -s "$API/api/v1/runs/<run-id>/log?tail_lines=100" -H "X-API-Key: $KEY"

# 取消
curl -s -X POST "$API/api/v1/runs/<run-id>/cancel" -H "X-API-Key: $KEY"
```
