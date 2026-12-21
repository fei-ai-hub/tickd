# 任务组（纯分组管理）设计

> 日期：2026-12-21
> 状态：待评审
> 版本：目标 v0.10.0（实际发布以维护者发布指令为准）

## 目标

为 tickd 增加“任务组”概念，用于对现有任务做轻量逻辑分组和筛选。任务组只承担组织管理职责：

- 一个任务最多属于一个任务组，也可以不属于任何组。
- 组内各任务仍保持完全独立：调度、执行配置、启停/暂停、超时重试、并发策略、告警、工作目录、运行记录和日志均按任务各自配置和归属，互不影响。
- 支持任务组的创建、改名、描述更新、删除，以及按组筛选任务。
- 删除任务组时保留全部任务，仅将组内任务变为未分组；删除任务不影响所属任务组。

## 背景与现状

- 当前 `tasks` 表为平铺结构，没有分组字段；任务列表通过 `GET /api/v1/tasks` 分页返回，Web UI 以单表展示。
- 任务运行通过 `task_id` 绑定任务，运行快照记录任务类型、配置、超时、重试、并发和告警开关，不记录分组。
- 签到插件通过 `checkin_sites` 表映射到生成的 `checkin-<plugin>` 任务。
- 写操作目前仅管理员可执行，operator 仅可读取任务/运行、触发和取消运行。

## 非目标

- 不改变任务调度、执行、重试、并发、告警、工作目录和运行快照语义。
- 不实现组级配置、组级调度、组级暂停/触发、组级告警、批量操作或任务依赖。
- 不实现多标签/多组归属、嵌套分组、排序、颜色/图标。
- 不修改签到页面、签到插件 manifest 或 `checkin_sites` 映射；签到生成的任务默认为未分组，已有签到任务保存配置时保留原分组。
- 不增加运行记录按任务组筛选；运行列表仍按任务过滤。
- 不引入版本发布动作；实现完成后停留在默认分支，等待维护者明确的发布指令。

## 方案选择

已确认采用**方案 A：独立任务组表 + 单组归属**：

| 方案 | 内容 | 结论 |
|---|---|---|
| A（已选） | `task_groups` 独立表 + `tasks.group_id` 可空外键，单任务最多属一组；组可独立创建、改名、删除；删除组解除归属不删任务 | 采用：改名集中、支持空组、数据模型清晰 |
| B | 多对多任务标签，任务可属多个组 | 放弃：交互与删除语义复杂，超出“纯分组”需要 |
| C | 仅在任务上存组名字符串，组从任务汇总 | 放弃：无法保留空组、改名需批量更新且易冲突 |

已确认的默认规则：

1. 一个任务最多属于一个任务组。
2. 删除任务组时组内任务保留并变为未分组。

## 设计

### 数据模型与迁移

新增迁移 `internal/store/migrations/009_task_groups.sql`：

```sql
CREATE TABLE task_groups (
    id          TEXT PRIMARY KEY,
    name        TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    created_at  INTEGER NOT NULL,
    updated_at  INTEGER NOT NULL
);

CREATE UNIQUE INDEX ux_task_groups_name ON task_groups(name);

ALTER TABLE tasks ADD COLUMN group_id TEXT REFERENCES task_groups(id) ON DELETE SET NULL;
CREATE INDEX ix_tasks_group ON tasks(group_id) WHERE deleted_at IS NULL;
```

- `task_groups.id` 使用现有 `newID()`（UUIDv7）；`created_at`/`updated_at` 为 UTC 毫秒时间戳。
- 模板 `model.TaskGroup` 包含 `ID`、`Name`、`Description`、`CreatedAt`、`UpdatedAt`；查询 DTO 另派生 `TaskCount`（`deleted_at IS NULL` 且归属该组的任务数）。
- `model.Task` 增加 `GroupID *string` 和只读派生字段 `GroupName string`（未分组时为空）。任务读取查询通过 `LEFT JOIN task_groups` 获取组名；任务写入只维护 `group_id`。
- 组名使用精确匹配唯一索引（SQLite 默认二进制比较，区分大小写）；名称在写入前去除首尾空白。
- 现有任务迁移后 `group_id` 全部为 `NULL`（未分组）；现有 API 响应新增字段不破坏旧客户端。
- 分组不进入 `RunSnapshot`，运行快照、调度器查询和运行记录表结构不变。

### 校验与操作语义

#### 任务组字段校验

- `name`：去除首尾空白后必填；长度 1~64 个 Unicode 字符（按 rune 计数）；禁止控制字符（含 NUL、换行、制表符）；重复名称返回 `409 conflict`。创建/修改冲突由唯一索引映射。
- `description`：可选，默认空字符串；去除首尾空白；UTF-8 字节长度不超过 4096；不允许 NUL 字符。
- PATCH 时未提供的字段保持不变；显式设置空 `name` 返回 `400 invalid_request`；空 PATCH 返回当前组且不修改 `updated_at`。
- 任务组不存在时 PATCH/DELETE 返回 `404 not_found`。

#### 删除任务组

- 在单个数据库事务中执行：将 `tasks` 中 `group_id = ?` 的任务（含已软删除任务，保持外键一致）的 `group_id` 置 `NULL`，然后删除 `task_groups` 记录。外键 `ON DELETE SET NULL` 作为数据库层兜底。
- 此操作不修改任务的 `revision`、`next_run_at`、`updated_at`、调度、状态、配置、运行记录或日志，也不唤醒调度器。
- 删除任务组不影响组内任务的后续调度和手动触发。

#### 任务与任务组关联

- `CreateTaskInput` / `UpdateTaskInput` 支持可选 `group_id`：
  - 创建：省略、`null` 或空字符串表示未分组；非空值必须指向已存在的任务组，否则 `400 invalid_request`，字段 `group_id`。
  - 更新：省略表示不变；`null` 或空字符串表示解除分组；非空值必须指向已存在的任务组，否则 `400 invalid_request`，字段 `group_id`。
  - HTTP PATCH 需要区分“未提供”和“显式 null/空字符串”，采用可空可选字段解析。
- 仅修改任务的 `group_id` 时不重新计算 `next_run_at`，不跳过排队运行；正常递增任务 `revision` 和 `updated_at`（与任务 PATCH 一致）。调度器后续推进任务时不得覆盖 `group_id`。
- 暂停/恢复、签到保存等现有的任务部分更新流程必须保留原有 `group_id`。
- 创建签到任务时为未分组；已存在签到任务重新保存时保留当前分组。
- 删除任务不删除任务组；组内最后一个任务被删除后组仍保留，`task_count` 变为 0。
- 重命名任务组后，任务列表/详情通过关联查询立即显示新名称，无需更新任务行。

### HTTP API

所有接口复用现有鉴权、限流、CSRF 和严格 JSON 解析（拒绝未知字段）：

| 方法与路径 | 权限 | 说明 |
|---|---|---|
| `GET /api/v1/task-groups` | admin / operator | 列出全部任务组（按 `created_at ASC, id ASC`），含活跃任务数 `task_count` |
| `POST /api/v1/task-groups` | admin | 创建任务组，返回 `201` |
| `PATCH /api/v1/task-groups/{id}` | admin | 更新名称/描述，返回 `200` |
| `DELETE /api/v1/task-groups/{id}` | admin | 删除任务组并解除任务归属，返回 `204` |

任务组对象：

```json
{
  "id": "01a...",
  "name": "每日签到",
  "description": "签到相关任务",
  "task_count": 2,
  "created_at": "2026-12-21T08:00:00Z",
  "updated_at": "2026-12-21T08:00:00Z"
}
```

- `GET /api/v1/task-groups` 返回 `{"items": [...]}`（不分页）。
- 创建请求 `{"name":"每日签到","description":"可选"}`；更新请求支持 `name`、`description` 任意子集。
- 状态码：校验失败 `400 invalid_request`（带字段名）；重名 `409 conflict`；不存在 `404 not_found`；未鉴权 `401`；operator 写操作 `403 forbidden`。

任务对象新增字段：

```json
{
  "group_id": "01a...",
  "group_name": "每日签到"
}
```

- 未分组时 `group_id` 为 `null`，`group_name` 为空字符串。创建、更新、暂停、恢复、详情和列表响应统一包含这两个字段；operator 响应同样可见（不属于敏感配置）。
- `POST /api/v1/tasks` 与 `PATCH /api/v1/tasks/{id}` 接受可选 `group_id`，语义见上节。
- `GET /api/v1/tasks` 新增查询参数 `group_id`：
  - 省略或空字符串：不按组筛选；
  - `group_id=none`：仅返回未分组任务；
  - `group_id=<任务组 ID>`：仅返回该组任务；不存在的 ID 返回空列表（与现有 `type` 筛选行为一致）。
  - 与现有 `enabled`、`type`、`q`、分页参数可组合使用。

### Web UI

保持现有平铺任务表格与分页/轮询，不做折叠分组视图：

- 任务页工具区新增“任务组”筛选下拉：`全部任务组` / `未分组` / 各组名称；筛选状态保存在前端 state，切换后回到第 1 页并调用 `GET /tasks?group_id=...`；组被删除后若当前筛选指向已删除组，重置为全部。
- 任务表格新增“任务组”列（位于名称与类型之间），显示组名或“未分组”。
- 管理员任务页新增“任务组管理”按钮，展开/收起管理面板：
  - 新建表单：名称、描述（可选）、添加按钮；
  - 列表展示组名、描述、任务数，支持编辑名称/描述和删除；删除确认提示“组内 N 个任务将变为未分组，不会删除任务”；
  - 成功/失败使用现有 toast/error 展示；删除当前筛选组后刷新分组和任务列表。
  - 管理面板和写操作仅管理员可见；operator 仍可使用筛选和查看组名。
- 任务新建/编辑表单新增“任务组”下拉（`未分组` + 各组），创建/更新时提交 `group_id`（未分组提交 `null`）；编辑时回填当前值；分组列表为空时仍可选择“未分组”。
- 任务详情 meta 增加“任务组”展示；组改名或任务改分组后，在任务/分组刷新时同步更新详情显示。
- 分组数据随页面进入/分组变更刷新；任务轮询保持只拉取任务列表。任务表单打开期间若分组被删除，提交时后端返回 `group_id` 校验错误。
- 页面 DOM 使用现有 `textContent`/元素创建方式渲染组名和描述，不插入 HTML。

### 一致性、安全与可观测性

- 所有 SQL 使用参数化查询；任务组名称/描述来自管理员输入，API 和 UI 均按纯文本处理。
- 删除任务组与任务更新并发时，由 SQLite 写事务和外键约束保证不会留下指向已删除组的 `group_id`；任务更新引用不存在组时返回校验错误/冲突，不返回 500。
- 服务层记录任务组 created/updated/deleted 日志（ID、名称、解除归属任务数），不记录敏感配置。
- 指标和告警不做扩展。

## 涉及文件

- 迁移：`internal/store/migrations/009_task_groups.sql`
- 模型与存储：`internal/model/model.go`、`internal/store/groups.go`（新）、`internal/store/sqlite.go`、现有存储测试
- 服务：`internal/service/groups.go`（新）、`internal/service/tasks.go`、`internal/service/service.go`、`internal/service/checkins.go`（确保保留分组）
- HTTP API：`internal/httpapi/groups.go`（新）、`internal/httpapi/handlers.go`、`internal/httpapi/types.go`、`internal/httpapi/router.go`、现有 API 测试
- Web UI：`web/index.html`、`web/app.js`、`scripts/ui_test.mjs`
- 文档：`docs/api.md`、`docs/design.md`、`README.md`

## 验证

- 存储迁移：全新数据库迁移到版本 9；已有任务迁移后保持数据完整且 `group_id=NULL`。
- 服务：任务组校验（必填、trim、长度/控制字符、重名、描述长度、未知组）、CRUD、删除组解除归属且不删任务/运行/日志、仅改组不改 `next_run_at` 和排队运行、暂停/恢复与签到保存保留分组、签到新任务默认未分组。
- API：角色权限（operator 可读不可写、未鉴权 401）、严格 JSON、状态码/错误字段、`PATCH group_id` 的省略/null/空字符串语义、列表按组/未分组筛选、任务响应 `group_id`/`group_name`、删除组后任务仍可查询和触发。
- Web UI E2E：管理员创建组、给任务分组、按组/未分组筛选、改名同步显示、删除组后任务保留为未分组；operator 看不到管理/编辑写操作但能看到分组和筛选；清理测试数据。
- 回归：`make check`、`make test-race`、`make test-e2e`、CI `ui-e2e`；不修改调度/告警/签到/工作目录语义。

## 文档更新

- `docs/api.md`：新增任务组接口、任务对象 `group_id`/`group_name`、创建/修改字段和列表 `group_id` 筛选。
- `docs/design.md`：补充任务组数据模型、删除/更新语义和 UI 说明。
- `README.md`：功能概述补充任务组（纯分组管理）。
