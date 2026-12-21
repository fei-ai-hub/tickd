# 任务组（纯分组管理）Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 为 tickd 增加纯分组管理的任务组：管理员可创建/改名/删除任务组并将任务归属到单个组，按组筛选任务，组内任务保持完全独立。

**Architecture:** 新增 `task_groups` 表和 `tasks.group_id` 可空外键；存储层在任务查询中附带组名并支持 `group_id` 过滤；服务层负责校验、部分更新语义和删除时解除归属；HTTP 层新增管理员写/双角色读的 `/api/v1/task-groups` 接口并扩展任务 DTO；Web UI 在现有平铺任务页增加组列、筛选、管理面板和表单选择。调度、执行、告警、工作目录和运行快照完全不改。

**Tech Stack:** Go 1.27.5、Gin、SQLite（modernc.org/sqlite）、内嵌原生 JS Web UI、Node Playwright E2E。

**Spec:** `docs/superpowers/specs/2026-12-21-task-groups-design.md`

## Global Constraints

- 不修改调度、执行、重试、并发、告警、工作目录和 `RunSnapshot` 语义。
- 所有写接口仅管理员可用；operator 可读任务组和任务分组字段，不能写。
- 不新增依赖；Go 版本沿用 `go.mod` 的 `1.27.5`。
- 不修改版本号、不创建 tag、不发布 Release、不部署；完成后停在默认分支提交等维护者指令。
- 组名校验：trim 后 1~64 个 Unicode 字符、禁止控制字符、全局唯一（精确匹配）；描述 trim 后 ≤4096 字节、禁止 NUL。
- 删除任务组只解除任务归属，不删除任务、不修改任务 `revision`/`next_run_at`/运行记录/日志。
- 一个任务最多属于一个任务组；HTTP PATCH `group_id`：省略=不变，`null` 或空字符串=解除，非空=必须指向存在的组。
- UI 中组名/描述必须按纯文本渲染，不拼 HTML；operator 不显示任务组管理入口和任务编辑写操作。

## Review Focus

- PATCH 任务时区分 `group_id` 省略与显式 `null`/`""`，避免改名/改告警误清除分组，也避免无法解除分组。
- 删除任务组时任务仍可查询、暂停/恢复、手动触发；任务 `revision` 和 `next_run_at` 不被组删除改动；并发引用已删组不会留下悬挂外键或 500。
- 任务改名、暂停/恢复、签到重新保存只改部分字段时必须保留原有 `group_id`；仅改分组不重算 `next_run_at`、不跳过排队运行。
- 组名校验覆盖中文/Unicode 长度、首尾空白、控制字符、重复名；`group_id=none` 仅筛未分组，未知组 ID 返回空列表。
- operator 能读取任务组和任务 `group_id`/`group_name`、能按组筛选，但任何任务组写操作及 UI 管理/编辑入口都不可用。

---

### Task 1: 数据层：迁移、模型、任务组存储与任务分组持久化

**Files:**
- Create: `internal/store/migrations/009_task_groups.sql`
- Create: `internal/store/groups.go`
- Create: `internal/store/task_groups_test.go`
- Modify: `internal/model/model.go`
- Modify: `internal/store/store.go`
- Modify: `internal/store/sqlite.go`

**Interfaces:**
- Produces:
  - `model.TaskGroup{ID, Name, Description string; TaskCount int; CreatedAt, UpdatedAt time.Time}`
  - `model.Task` 新增 `GroupID *string`、`GroupName string`
  - `store.TaskFilter` 新增 `GroupID string`（`""`=全部，`"none"`=未分组，其余=精确 ID）
  - `(*SQLiteStore).CreateTaskGroup(ctx, *model.TaskGroup) error`
  - `(*SQLiteStore).GetTaskGroup(ctx, id string) (*model.TaskGroup, error)`
  - `(*SQLiteStore).ListTaskGroups(ctx) ([]model.TaskGroup, error)`（按 `created_at ASC, id ASC`，含活跃任务数）
  - `(*SQLiteStore).UpdateTaskGroup(ctx, *model.TaskGroup) error`（不存在返回 `ErrNotFound`）
  - `(*SQLiteStore).DeleteTaskGroup(ctx, id string) (int, error)`（返回解除归属任务数；不存在返回 `ErrNotFound`）

- [ ] **Step 1: 写失败的存储层测试**

在 `internal/store/task_groups_test.go` 添加测试，使用现有 `newTestStore` / `newTestTask` 风格：

```go
func TestTaskGroupsCRUDAndDeleteUnassignsTasks(t *testing.T)
// 创建组（含中文名/描述），Get/List 返回一致字段和 task_count；
// 重名 Create/Update 返回 ErrConflict；
// 创建/更新不存在的组返回 ErrNotFound；
// 两个任务归属后 List task_count=2；软删除一个任务后 task_count=1；
// DeleteTaskGroup 返回解除数=1，剩余活跃任务 GetTask 仍存在、GroupID=nil、
// Revision/UpdatedAt/NextRunAt 不变；重复 Delete 返回 ErrNotFound；
// 对已删除组 ID 直接调用 UpdateTask（绕过服务层校验）返回 ErrConflict 而非裸错误。

func TestMigration009PreservesExistingTasks(t *testing.T)
// 用 migrationFS 中 001~008 脚本和 schema_migrations 1~8 构造只含旧任务/运行数据的数据库文件；
// 调用 Open 后迁移到版本 9，旧任务字段与运行记录保持不变，group_id=NULL，task_groups 为空。

func TestTaskListFiltersByGroupAndReadsGroupName(t *testing.T)
// 创建组 g1、g2；三个任务分别隶属 g1/g2/未分组；
// GetTask 返回 GroupID 与 GroupName；
// ListTasks(GroupID: g1.ID) 只返回 g1 任务；GroupID: "none" 只返回未分组；
// GroupID: "missing-id" 返回 Total=0；
// 更新任务 GroupID=nil 后读取为未分组，组改名后任务 GroupName 返回新名字。
```

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/store -run 'TestTaskGroup|TestTaskListFiltersByGroup' -count=1`
Expected: FAIL（`TaskGroup`、`GroupID` 字段或方法未定义）。

- [ ] **Step 3: 实现迁移与存储层**

迁移 `009_task_groups.sql` 按设计创建 `task_groups` 表、唯一索引、`tasks.group_id` 外键列和分组索引。

`internal/model/model.go` 增加 `TaskGroup` 结构，`Task` 增加 `GroupID`/`GroupName`。`internal/store/store.go` 的 `TaskFilter` 增加 `GroupID`。

`internal/store/groups.go` 实现五个组方法；`CreateTaskGroup`/`UpdateTaskGroup` 使用 `mapConstraintError`；`DeleteTaskGroup` 在单个事务中先 `UPDATE tasks SET group_id = NULL WHERE group_id = ?` 并读取 `RowsAffected`，再删除组记录（0 行则回滚返回 `ErrNotFound`）。组读取使用相关子查询统计 `deleted_at IS NULL` 的任务数。

`internal/store/sqlite.go`：
- `insertTaskTx` 与 `UpdateTask` 的 SQL/参数加入 `group_id`（使用 `*string`，nil 存 NULL）；任务部分更新只在调用方传入的 `task.GroupID` 上写入，不主动清空。
- `taskSelect` 与 `taskSummarySelect` 增加 `group_id` 和 `(SELECT name FROM task_groups WHERE task_groups.id = tasks.group_id) AS group_name`；`scanTask`/`scanTaskSummary` 用 `sql.NullString` 扫描并填充 `GroupID`/`GroupName`。
- `ListTasks` 根据 `filter.GroupID` 追加 `group_id IS NULL`（`"none"`）或 `group_id = ?`（其他非空值），与现有过滤条件组合。

- [ ] **Step 4: 运行存储层测试并通过**

Run: `go test ./internal/store -count=1`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add internal/model/model.go internal/store/store.go internal/store/sqlite.go internal/store/groups.go internal/store/task_groups_test.go internal/store/migrations/009_task_groups.sql
git commit -m "feat: persist task groups and task group membership"
```

---

### Task 2: 服务层：任务组校验/CRUD、任务分组语义与签到保留

**Files:**
- Create: `internal/service/groups.go`
- Create: `internal/service/groups_test.go`
- Modify: `internal/service/service.go`
- Modify: `internal/service/tasks.go`

**Interfaces:**
- Consumes: Task 1 的 `store.*TaskGroup` 方法和 `Task.GroupID`/`Task.GroupName`、`TaskFilter.GroupID`。
- Produces:
  - `service.CreateTaskGroupInput{Name, Description string}`
  - `service.UpdateTaskGroupInput{Name, Description *string}`
  - `(*Service).ListTaskGroups(ctx) ([]model.TaskGroup, error)`
  - `(*Service).CreateTaskGroup(ctx, CreateTaskGroupInput) (*model.TaskGroup, error)`
  - `(*Service).UpdateTaskGroup(ctx, id string, UpdateTaskGroupInput) (*model.TaskGroup, error)`
  - `(*Service).DeleteTaskGroup(ctx, id string) error`
  - `CreateTaskInput.GroupID *string`
  - `UpdateTaskInput.GroupID *string` + `UpdateTaskInput.GroupIDSet bool`

- [ ] **Step 1: 写失败的服务层测试**

在 `internal/service/groups_test.go` 添加：

```go
func TestTaskGroupValidationAndCRUD(t *testing.T)
// Create 返回 trim 后的中文名称/描述、ID、时间、TaskCount=0；
// 重名返回 ErrConflict；
// 空名、纯空白、65 字符、控制字符 name 返回 ValidationError Field="name"；
// 4096 字节以上描述、含 NUL 描述返回 ValidationError Field="description"；
// Update 只改描述保留名称；改名/改名冲突；空 PATCH 返回当前组且 UpdatedAt 不变；
// Delete 后 List 为空；Get/Update/Delete 不存在组返回 ErrNotFound。

func TestTaskGroupAssignmentPreservesScheduleAndDeleteUnassigns(t *testing.T)
// 创建组与 interval 任务；记录 next_run_at；
// UpdateTask 仅设置 GroupIDSet=true, GroupID=&group.ID 后 next_run_at 不变；
// 未知 group_id 返回 ValidationError Field="group_id"；
// UpdateTask 只改名保留 GroupID；Pause/Resume 保留 GroupID；
// 任务排队运行后 DeleteTaskGroup：任务仍在、GroupID=nil、Revision 未变、
// 排队运行未被跳过（状态仍为 queued），仍可 TriggerTask；
// UpdateTask GroupIDSet=true, GroupID=nil 以及 pointer 指向空字符串都可清除分组。

func TestCheckinTaskGroupPreservedAndNewTaskUngrouped(t *testing.T)
// 使用 writeCheckinPlugin（同包 helper）；首次 SaveCheckin 生成任务 GroupID=nil；
// 给任务设置分组后再次 SaveCheckin 更新输入，任务 GroupID 仍为同一组；
// 删除任务不删除任务组。
```

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/service -run 'TestTaskGroup|TestCheckinTaskGroup' -count=1`
Expected: FAIL（方法/字段未定义）。

- [ ] **Step 3: 实现服务层**

`internal/service/groups.go` 实现输入结构、校验和 CRUD：
- `validateTaskGroup(name, description string) error`：校验上述长度/控制字符/NUL 规则，错误字段为 `name`/`description`。
- Create 生成 `newID()`、记录 `s.clock.Now().UTC()` 并调用 store；Update 先 `GetTaskGroup`（不存在返回 `ErrNotFound`），按 nil 字段保留原值、trim/校验后调用 store 并重新 Get 返回；空 PATCH 直接返回当前组不写库；Delete 调用 store 并记录 `task group deleted` 日志（`group_id`、`ungrouped_tasks`）。
- 日志记录 created/updated/deleted，不修改调度器。

`internal/service/service.go` 为 `CreateTaskInput`/`UpdateTaskInput` 增加字段。

`internal/service/tasks.go`：
- 新增 `normalizeGroupID(raw *string) *string`（nil→nil，trim 后空→nil，否则返回 trim 值）和 `validateTaskGroupRef(ctx, groupID *string) error`（非 nil 时调用 store.GetTaskGroup，`ErrNotFound` 转为 `invalid("group_id", "task group not found")`）。
- `CreateTask` 在 `buildTask` 前规范化/校验 `input.GroupID`，`buildTask` 写入 `task.GroupID`。
- `UpdateTask` 当 `input.GroupIDSet` 时规范化、校验并更新 `updated.GroupID`；不因仅 `GroupID` 变化设置 `recompute`；其余现有部分更新路径自然保留 `GroupID`。
- 确保 `UpdateTask` 后返回的 `GroupName` 来自最新读取（更新后重新 `GetTask` 或由 store 返回关联组名），避免响应中组名为空。
- `DeleteTask` 不触碰任务组。

- [ ] **Step 4: 运行服务层测试并通过**

Run: `go test ./internal/service -count=1`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add internal/service/service.go internal/service/tasks.go internal/service/groups.go internal/service/groups_test.go
git commit -m "feat: add task group service and task assignment semantics"
```

---

### Task 3: HTTP API：任务组接口、任务 DTO/筛选与权限

**Files:**
- Create: `internal/httpapi/groups.go`
- Create: `internal/httpapi/groups_test.go`
- Modify: `internal/httpapi/types.go`
- Modify: `internal/httpapi/handlers.go`
- Modify: `internal/httpapi/router.go`

**Interfaces:**
- Consumes: Task 2 的服务方法和 Task 1 的 `TaskFilter.GroupID`。
- Produces:
  - `GET /api/v1/task-groups`（admin/operator）→ `{"items":[taskGroupDTO...]}`
  - `POST /api/v1/task-groups`（admin，201）请求 `{"name","description"}`
  - `PATCH /api/v1/task-groups/:id`（admin，200）请求可选 `name`/`description`
  - `DELETE /api/v1/task-groups/:id`（admin，204）
  - 任务请求/响应支持 `group_id`/`group_name`，任务列表支持 `group_id=<id>|none`

- [ ] **Step 1: 写失败的 API 测试**

在 `internal/httpapi/groups_test.go` 添加：

```go
func TestTaskGroupAPIAndPermissions(t *testing.T)
// 未鉴权 GET /task-groups -> 401；
// operator GET -> 200 items=[]；
// operator POST/PATCH/DELETE -> 403 forbidden；
// admin POST 含首尾空白名称 -> 201，返回 trim 后 name/description/task_count=0/id/created_at/updated_at；
// 重名 POST -> 409 conflict；空 name/控制字符 -> 400 invalid_request field="name"；
// 未知 JSON 字段 -> 400 invalid_request；
// PATCH 改名/描述 -> 200，空 PATCH -> 200 且 updated_at 不变；
// PATCH/DELETE 不存在 -> 404 not_found；DELETE -> 204，再次 DELETE -> 404。

func TestTaskGroupAssignmentFilterAndDeleteOverHTTP(t *testing.T)
// 创建组与两个任务（一个创建时带 group_id，一个不带）；
// 响应分别有 group_name / group_id=null、group_name=""；列表也带字段；
// GET /tasks?group_id=<id> 只含组内任务；group_id=none 只含未分组；
// operator GET 任务/任务组 -> 200；
// PATCH 只改 description 不丢 group_id；PATCH {"group_id":null} 清除；
// 再赋值后 PATCH {"group_id":""} 清除；PATCH 未知 group_id -> 400 field="group_id"；
// 重新分组后 DELETE 任务组 -> 204；任务 GET 200 且 group_id=null，手动触发 -> 202。
```

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/httpapi -run 'TestTaskGroup' -count=1`
Expected: FAIL（路由/字段不存在）。

- [ ] **Step 3: 实现 HTTP 层**

`internal/httpapi/types.go`：
- `taskDTO` 增加 `GroupID *string \`json:"group_id"\``、`GroupName string \`json:"group_name"\``，`taskToDTO` 复制。
- `createTaskRequest`、`patchTaskRequest` 增加 `GroupID nullableString \`json:"group_id"\``；实现 `type nullableString struct { Set bool; Value *string }` 的 `UnmarshalJSON`（记录字段出现，`null`→Value=nil，字符串→Value=&s，其他类型报错）。
- `taskGroupDTO`、`taskGroupRequest`、`patchTaskGroupRequest`、`taskGroupListResponse`。

`internal/httpapi/groups.go`：四个 handler 调用服务层；`taskGroupToDTO`；绑定严格 JSON；`deleteTaskGroup` 返回 204。

`internal/httpapi/handlers.go`：
- `createInput` 传递 `GroupID: req.GroupID.Value`（未出现/`null`/空字符串由服务层规范化为未分组）。
- `updateInput` 当 `req.GroupID.Set` 时设置 `input.GroupIDSet=true` 与 `input.GroupID=req.GroupID.Value`；否则不改。
- `parseTaskFilter` 读取 `strings.TrimSpace(c.Query("group_id"))` 到 `filter.GroupID`。

`internal/httpapi/router.go`：adminAPI 注册 POST/PATCH/DELETE `/task-groups`；operatorAPI 注册 GET `/task-groups`。

- [ ] **Step 4: 运行 HTTP 测试并通过**

Run: `go test ./internal/httpapi -count=1`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add internal/httpapi/types.go internal/httpapi/handlers.go internal/httpapi/router.go internal/httpapi/groups.go internal/httpapi/groups_test.go
git commit -m "feat: expose task group HTTP API and task filters"
```

---

### Task 4: Web UI 与端到端测试

**Files:**
- Modify: `web/index.html`
- Modify: `web/app.js`
- Modify: `scripts/ui_test.mjs`

**Interfaces:**
- Consumes: Task 3 的 `/api/v1/task-groups` 接口和任务接口 `group_id`/`group_name`。

**DOM/状态约定：**
- `state.taskGroups = []`、`state.tasksGroup = ''`、`state.editingGroupId = null`；`loadTaskGroups()` 调用 `GET /task-groups`，`loadTasks()` 传 `group_id` 查询参数并同时确保分组已加载。
- 任务页新增：`#tasks-group-filter` 下拉（`""`=全部、`"none"`=未分组、组 ID）、`#task-groups-manage-btn`（仅 admin 可见）、`#task-groups-panel` 管理面板（创建/编辑共用表单 `#task-group-form`、`#task-group-name`、`#task-group-description`、提交按钮 `#task-group-submit`、取消编辑 `#task-group-edit-cancel`、列表 `#task-groups-list`）。
- 管理列表每行使用 `.task-group-item[data-group-id="<id>"]`，包含名称/描述/任务数和 `.task-group-edit`、`.task-group-delete` 按钮；点击编辑用该行当前值回填上方表单并切换为 PATCH 更新模式，取消恢复创建模式。
- 任务表新增“任务组”列；任务表单新增 `#task-group-select`（`""`=未分组）；详情 meta 增加“任务组: …”。

- [ ] **Step 1: 编写 UI 页面结构与交互**

`web/index.html`：
- 任务页工具区在刷新/新建按钮旁增加分组筛选 `<select id="tasks-group-filter">` 和 admin 管理按钮 `#task-groups-manage-btn`（初始 hidden，角色确定后按 admin 显示）。
- 增加隐藏在 `#task-form-panel` 之前/附近的 `#task-groups-panel`：标题、关闭按钮、创建表单（名称/描述/添加）、`#task-groups-list` 和管理表单错误区。
- 任务表头在“名称”和“类型”之间加入“任务组”。
- 任务表单在类型/调度附近增加“任务组”字段/下拉 `#task-group-select`。

`web/app.js`：
- 重置状态/登出时清空 `taskGroups`、`tasksGroup` 和相关 DOM；加载分组 `api('/task-groups')` 并渲染筛选下拉、表单下拉、管理列表（纯文本 `textContent`）。
- `loadTasks` URL 拼接 `group_id`（`encodeURIComponent`）；切换筛选重置 `tasksPage=1` 并加载；若当前筛选组已不存在则回到全部。
- 表格和详情按 `task.group_name` 显示，空值显示“未分组”；详情随任务刷新/分组重绘更新。
- 任务表单打开/提交读取/发送 `group_id`（未分组发送 `null`）；新建/编辑成功后刷新任务和分组（更新 task_count）。
- 管理面板：`state.editingGroupId` 为空时提交 `POST /task-groups`，编辑模式提交 `PATCH /task-groups/:id`；删除确认后调用 `DELETE /task-groups/:id`，提示 `组内 N 个任务将变为未分组，不会删除任务`，完成后刷新分组和任务并更新筛选；错误使用现有 toast/error 展示，重置表单和编辑状态。
- 所有新增按钮/面板对 operator 隐藏，operator 仍可使用筛选并查看组列。

- [ ] **Step 2: 扩展 `scripts/ui_test.mjs` 端到端断言**

在现有任务 UI 流程中增加并维护 `createdGroupIDs` 清理数组（`finally` 先删任务再删组）：
- 管理员打开 `#task-groups-panel`，创建组（名称 `ui-group-${suffix}`、描述），断言 `POST /api/v1/task-groups` 201 并记录 ID。
- 创建/编辑任务时通过 `#task-group-select` 选择该组，断言请求/响应 `group_id`、`group_name` 和任务行组列显示正确。
- 用 `#tasks-group-filter` 按该组筛选（等待 `GET /tasks?...group_id=` 响应），断言目标任务可见；切换 `none` 后不可见，再切回全部。
- 在管理面板改名组：点击 `.task-group-item[data-group-id="<id>"] .task-group-edit`，回填 `#task-group-name` 后提交，断言 `PATCH /api/v1/task-groups/<id>` 200，任务行组列更新为新组名；重新打开任务详情断言 meta 显示新组名。
- 删除该组：点击 `.task-group-item[data-group-id="<id>"] .task-group-delete` 并处理确认对话框，断言 `DELETE /api/v1/task-groups/<id>` 204，任务仍存在且组列/详情显示未分组。
- operator 登录后断言 `#tasks-group-filter` 可用、任务/组信息可见，且 `#task-groups-manage-btn`/`#task-groups-panel` 不可见，原有创建/编辑按钮隐藏断言仍通过。

- [ ] **Step 3: 运行 JS 语法检查与可运行的 UI 测试**

Run: `node --check web/app.js && node --check scripts/ui_test.mjs`（或按本地已有 Docker Node 镜像执行）
Expected: PASS（无输出）。如本地有运行中的 tickd/Playwright 环境，再按现有命令运行 `scripts/ui_test.mjs`。

- [ ] **Step 4: 提交**

```bash
git add web/index.html web/app.js scripts/ui_test.mjs
git commit -m "feat: manage and filter task groups in web UI"
```

---

### Task 5: 文档更新与全量验证

**Files:**
- Modify: `docs/api.md`
- Modify: `docs/design.md`
- Modify: `README.md`

**Interfaces:**
- Consumes: Task 1~4 已完成的行为与接口。

- [ ] **Step 1: 更新文档**

- `docs/api.md`：新增“任务组接口”章节（四个端点、请求/响应、权限、错误码）；任务对象示例加入 `group_id`/`group_name`；任务创建/修改说明补充 `group_id` 创建与 PATCH 语义；任务列表查询参数补充 `group_id=<id>|none`。
- `docs/design.md`：数据模型补充 `task_groups` 与 `tasks.group_id`；任务变更语义补充分组仅元数据、不改调度/运行快照；删除任务组语义；Web UI 任务组管理/筛选说明；版本说明/现有能力摘要同步。
- `README.md`：功能列表/Web UI 说明补充任务组（纯分组管理）。
- 不修改任何 Dockerfile/Makefile/compose/版本声明，不做发版提交。

- [ ] **Step 2: 运行全量检查**

Run:
```bash
gofmt -w .
go vet ./...
make check
make test-race
make test-e2e
git diff --check
```
Expected: 全部通过（包括 checkins 测试和临时实例 E2E 冒烟）。

- [ ] **Step 3: 提交文档**

```bash
git add docs/api.md docs/design.md README.md
git commit -m "docs: document task groups"
```

- [ ] **Step 4: 汇报状态**

汇总提交、测试结果和修改范围；不发布版本、不创建 tag、不部署，等待维护者后续指令。
