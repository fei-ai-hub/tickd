# tickd 定时任务执行系统设计方案

| 项 | 内容 |
|---|---|
| 状态 | v0.15.0 已实现 |
| 版本 | v0.15.0 |
| 日期 | 2026-12-18 |
| 项目 | tickd（独立项目） |
| 阶段 | 已实现，随代码提交 |
| 已扩展 | 失败任务池与每日异常汇总（见 6.12、8.8；已实现，待随下一版本发布） |

---

## 0. 摘要

- **定位**：单机自托管的定时任务服务，API 优先，内置同源 Web 管理界面。
- **能力**：Shell / HTTP 任务，cron / interval / once 调度，超时、重试、并发控制、手动触发、取消、运行历史和日志，任务级告警总开关与成功通知开关、每次运行的通知/告警投递状态与逐目标投递结果，任务组（纯分组管理）与按组筛选。
- **可靠性**：SQLite 作为持久队列，调度与执行解耦；重启后恢复队列，运行中崩溃默认标记为 `interrupted`，不自动重跑非幂等任务。
- **运维**：单容器 Compose，SQLite + 本地日志，通用 Webhook 与经 Web UI/API 配置的 notify-hub 告警，Prometheus 指标。
- **失败任务池**：任务最终失败后进入待处理池，支持忽略、已处理和成功自动恢复；池中存在待处理项时每日经 notify-hub 汇总推送一次，通知内含绑定单次失败运行的签名操作链接。
- **安全边界**：能创建 Shell 任务等同于容器内任意命令执行，API 必须限制在内网并妥善保管密钥；notify-hub 发送密钥使用主密钥以 AES-256-GCM 加密后存入 SQLite。
- **暂不包含**：多节点、多租户、DAG（暂定，暂不排期）。Web UI 从 v0.2 起提供，与 API 同源。

## 1. 背景与目标

当前机器上的定时任务主要散落在 crontab 和各类脚本里，存在以下问题：

- 任务定义分散，没有统一入口，修改和排查依赖登录机器。
- 执行结果不可见，失败后只能靠翻日志或人工发现。
- 没有超时、重试、并发控制和运行历史。
- 进程重启或机器重启后，无法判断哪些任务执行到一半。

tickd 的目标是提供一个**单机自托管、API 优先**的定时任务执行系统：

- 统一管理任务定义和调度周期。
- 每次执行都有状态、耗时、退出码和日志。
- 支持 Shell 命令和 HTTP 请求两类任务。
- 具备超时、重试、并发控制、错过触发处理和崩溃恢复。
- 单容器部署，数据落本地 SQLite，零外部依赖。
- 失败可通过通用 Webhook 或可选原生 notify-hub 告警；核心仍不依赖特定通知系统的代码或数据。

## 2. 范围

### 2.1 v1 包含

- 任务类型：`shell`、`http`
- 任务组：独立任务组管理与任务单组归属、按组/未分组筛选（纯分组管理，不影响调度与执行）
- 调度方式：5 字段 cron、固定间隔、一次性
- 任务时区、错过触发（misfire）策略
- 任务级并发策略、全局 worker 池、队列上限
- 单次执行超时、失败重试与指数退避
- 手动触发、暂停/恢复、取消运行
- 运行历史、日志文件、日志尾部查询
- 历史数据与日志的定期清理
- Web UI 用户名/密码登录、API Key 鉴权、请求限流、审计日志
- 告警：通用 Webhook（支持 HMAC 签名）与可选 notify-hub 原生告警（管理员通过 Web UI/API 配置，发送密钥加密存库）
- Prometheus 指标、健康检查、优雅停机
- Docker Compose 单容器部署，镜像固定版本

### 2.2 v1 不包含

- 多节点调度、选主、分布式锁、故障转移
- exactly-once 语义；DAG/任务依赖/工作流编排暂定，不纳入当前版本
- 多租户与细粒度 RBAC
- 秒级 cron（固定间隔任务可以到秒级）
- 独立前端容器、跨域部署或依赖外部 CDN 的 UI（v0.2 起提供同源内置 UI）
- 指定容器/镜像内执行任务（v1 只在 tickd 容器内执行）
- 跨机器分发任务
- notify-hub 配置/管理能力（不创建渠道、任务路由或发送密钥，不管理其生命周期；仅通过只读渠道查询展示当前发送密钥绑定路由可用渠道）

### 2.3 扩展功能（已实现，待发布）

- **失败任务池与每日异常汇总**：维护任务级待处理异常状态，支持忽略、已处理、恢复监控和成功自动恢复；池中存在 `open` 任务时每日经 notify-hub 汇总推送一次，通知包含可确认的签名操作链接。详细设计见 6.12、7、8.8、9、10、11、14。

## 3. 技术选型

| 项 | 选择 | 理由 |
|---|---|---|
| 语言 | Go 1.27 | 单二进制、并发模型适合调度、部署简单 |
| HTTP 框架 | Gin | 与现有项目风格一致，中间件生态成熟 |
| 数据库 | SQLite（modernc.org/sqlite，WAL） | 单机零依赖，事务可靠，纯 Go 驱动 |
| 日志 | 标准库 `log/slog` | 结构化 JSON，无额外依赖 |
| Cron 解析 | `robfig/cron/v3` | 成熟稳定，支持时区 |
| 指标 | `prometheus/client_golang` | 标准 Prometheus 文本格式 |
| ID | UUIDv7 | 可按时间排序，便于分页和排查 |
| 加密 | 标准库 `crypto/aes` + `crypto/cipher` | 与 notify-hub 兼容的 AES-256-GCM 发送密钥密文存储 |
| 部署 | Docker Compose，固定镜像 tag | 符合现有部署规范 |

这是一个**独立项目**：独立目录、独立进程、独立数据库，不依赖 notify-hub 的代码或数据。告警同时支持通用 Webhook 与可选的原生 notify-hub HTTP API 集成：Webhook 继续由环境变量配置；notify-hub 由管理员在 Web UI/API 配置，发送密钥使用 32 字节主密钥以 AES-256-GCM 加密存储在 SQLite 中。

## 4. 总体架构

```text
                      ┌──────────────────────────────┐
 API Clients ────────►│ HTTP API (Gin)               │
                      │ 鉴权 / 限流 / 任务 CRUD      │
                      └──────────────┬───────────────┘
                                     │
                          Task Service / Run Service
                                     │
          ┌──────────────────────────┼──────────────────────────┐
          ▼                          ▼                          ▼
   Scheduler (1s tick)        Dispatcher                 Maintenance
   到期任务 -> queued          queued -> running          清理 / 告警投递
          │                          │
          └────────────┬─────────────┘
                       ▼
                 SQLite (WAL)
                       │
              data/logs/<run_id>.log
```

组件职责：

- **API 层**：任务与运行的增删改查、手动触发、取消、日志查询。
- **Task/Run Service**：参数校验、状态机约束、事务边界。
- **Scheduler**：轮询到期任务，在事务内生成 `queued` 运行记录并推进 `next_run_at`。
- **Dispatcher**：从数据库领取 `queued` 运行，按并发策略交给 worker 执行。
- **Executor**：Shell 与 HTTP 两种执行器，向上返回统一结果。
- **Maintenance**：历史清理、Webhook 与 notify-hub 告警投递、孤儿日志清理。
- **Failure Digest**：维护失败任务池状态并每日发送一次异常汇总；与调度/执行解耦，停机时纳入优雅停机等待预算。
- **SQLite**：任务、运行记录和状态的唯一事实来源；日志正文写在文件系统。

调度与执行解耦，进程重启后 `queued` 运行可以继续被领取，`running` 运行按崩溃恢复规则处理。

## 5. 关键设计决策

| # | 决策 | 说明 | 主要备选方案 |
|---|---|---|---|
| D1 | 数据库作为唯一事实来源和持久队列 | 调度、状态流转、崩溃恢复都依赖 DB | 内存队列，重启丢任务 |
| D2 | 单实例 + 数据目录文件锁 | SQLite 单写者，避免双实例重复调度 | 多实例 + Postgres + 选主 |
| D3 | 调度与执行解耦 | Scheduler 只写 `queued`，Dispatcher 负责执行 | 调度协程直接执行，易阻塞 |
| D4 | 每次尝试一条运行记录 | 重试历史清晰，日志按次独立 | 单条记录多个 attempt，日志混杂 |
| D5 | 崩溃时 `running` 转为 `interrupted`，默认不自动重跑 | 避免副作用重复；幂等任务可显式配置重试 | 一律自动重跑，可能重复副作用 |
| D6 | API 优先，v0.2 增加同源 Web UI | 首版降低复杂度和攻击面；UI 与 API 同源部署，复用同一套 API | 独立前端服务 |
| D7 | 通用 Webhook + 可选原生 notify-hub 告警 | 保留现有 Webhook 环境变量兼容；notify-hub 通过管理员 Web UI/API 配置，发送密钥加密存库，仍不依赖 notify-hub 代码或数据 | 仅 Webhook（无法直接使用 notify-hub API）；仅 notify-hub（破坏现有兼容） |
| D8 | Shell 使用独立进程组，两级信号终止 | 保证子进程被清理，避免孤儿进程 | 只 kill 父进程 |
| D9 | 时间统一存 UTC，调度按任务时区计算 | 避免跨时区和夏令时歧义 | 全部存本地时间 |
| D10 | Web UI 使用用户名/密码 + 同源会话认证 | 浏览器提交用户名/密码后使用 HttpOnly Cookie + CSRF，不把凭据放进 localStorage；API Key 留给程序化客户端 | 前端保存 API Key |
| D11 | 任务组采用独立表 + 任务单组外键 | `task_groups` 独立管理名称/描述，`tasks.group_id` 可空外键（删除组 `ON DELETE SET NULL`）；删除任务组只解除归属不删任务，组内任务保持完全独立，分组不进入运行快照 | 多对多标签（交互与删除语义复杂）；仅在任务表存组名字符串（无法保留空组、改名需批量更新且易冲突） |
| D12 | 失败任务池使用独立持久表 + 终态同事务更新 | 任务最终失败/成功时在同一 SQLite 事务更新池快照与状态，不依赖运行记录保留期或额外历史回填；通知操作链接使用绑定失败运行的限时 HMAC token + 确认页 POST | 直接查询最新 `task_runs`（运行清理后丢失、并发判定复杂）；GET 链接直接处理（可能被预取/误点）；无签名任务 ID 链接（可被枚举） |

## 6. 详细设计

### 6.1 领域模型

**Task（任务）**

任务定义和调度配置，包含：

- 基本信息：名称、描述、类型、启用状态。
- 分组归属：`group_id`（可空，指向 `task_groups.id`，一个任务最多属于一个任务组）和查询时派生的 `group_name`（未分组为空字符串）。
- 调度配置：cron / interval / once，时区，misfire 策略。
- 执行配置：Shell 命令或 HTTP 请求参数。
- 运行约束：超时、最大尝试次数、退避、并发策略、jitter。
- 告警配置：`alert_enabled`（布尔，默认 `true`，告警/通知总开关，关闭后不发送任何通知）与 `alert_on_success`（布尔，默认 `false`，总开关开启时是否对成功终态发送 `run_succeeded` 通知）。
- 调度状态：`next_run_at`。

任务配置在生成运行记录时做快照写入运行记录，快照包含 `alert_enabled` 与 `alert_on_success`（JSON 字段同名）；旧快照缺少 `alert_enabled` 时按 `true` 处理，缺少 `alert_on_success` 时按 `false` 处理。已排队和运行中的任务都不受后续编辑影响，修改任务告警开关只对之后新建的运行生效。

**TaskGroup（任务组）**

轻量逻辑分组，只承担组织管理职责，包含 `id`（UUIDv7）、`name`（全局唯一，去空白后 1~64 个 Unicode 字符，禁止控制字符）、`description`（去空白后不超过 4096 字节，禁止 NUL）、`created_at` 和 `updated_at`；查询时派生 `task_count`（归属该组且未删除的任务数）。一个任务最多属于一个任务组，组内任务的调度、执行、重试、并发、告警、工作目录、运行记录和日志完全独立，互不影响；分组不写入运行快照（`RunSnapshot`/`config_snapshot_json`），不提供组级配置、调度、暂停/触发、告警或批量操作。删除任务组仅解除组内任务归属，不删除任务。

**Run（运行）**

一次具体执行。每次重试生成一条新的 Run，`attempt` 递增，`retry_of_run_id` 指向被重试的运行。运行记录保存通知/告警投递汇总状态 `alert_status`，逐目标投递结果保存在 `run_alert_deliveries`（见 6.3、6.11）。

**FailurePoolItem（失败任务池项）**

任务当前异常状态的持久化快照，每个任务最多一条记录。保存任务与最近一次最终失败的运行、失败状态 `failed`/`timed_out`、错误摘要、失败次数、首末失败时间和处理状态；处理状态为 `open`（待处理）、`ignored`（已忽略，直到下次成功）、`handled`（已处理本轮异常）或 `resolved`（任务成功自动恢复）。详见 6.12。

**FailureDigest（每日异常汇总）**

每日按配置时区检查失败任务池；存在 `open` 项时经 notify-hub 发送一次汇总，并按本地日期记录发送/跳过结果，保证同日幂等。详见 6.12。

**Schedule（调度）**

三种调度方式：

| kind | 配置 | 说明 |
|---|---|---|
| `cron` | `cron` + `timezone` | 标准 5 字段 cron，分钟级 |
| `interval` | `interval_seconds` | 固定间隔，最小 1 秒，按计划时间推进防漂移 |
| `once` | `run_at` | 一次性任务，最后一次运行入队后禁用（该运行仍会执行） |

**Executor（执行器）**

统一接口，输入运行上下文，输出退出码 / HTTP 状态码 / 错误，日志写入指定 writer。

### 6.2 调度器

调度器每秒执行一次 tick，也支持 API 修改任务后主动唤醒。

单次 tick 流程：

```text
now = clock.Now()
tasks = SELECT * FROM tasks
        WHERE enabled = 1 AND deleted_at IS NULL AND next_run_at <= now
        ORDER BY next_run_at
        LIMIT 100

for task in tasks:
    due = task.next_run_at
    latest = 从 due 开始，找到 <= now 的最近一次计划时间
    lag = now - due

    decision = 不执行
    if lag <= misfire_grace:
        decision = 执行(scheduled_at=latest, misfire=false)
    else if task.misfire_policy == "run_once":
        decision = 执行(scheduled_at=latest, misfire=true)
        // 多个错过的周期合并为最近一次
    // "skip" 策略保持不执行；once 任务会写入 skipped(misfire) 记录

    next = 第一个 > now 的计划时间
    has_next = next 存在
    transaction:
        UPDATE tasks SET next_run_at = next, revision = revision + 1
        WHERE id = task.id AND next_run_at = task.next_run_at
        // CAS 失败说明已被其他流程修改，回滚并跳过

        if decision == 执行:
            dispatch_when_disabled = not has_next
            if queued_count >= max_queue:
                INSERT task_runs(status='skipped', reason='queue_full', dispatch_when_disabled=...)
            else:
                INSERT task_runs(status='queued', dispatch_when_disabled=...)
    commit
```

关键点：

- `next_run_at` 从**计划时间**推进，不是从当前时间推进，避免长期漂移。
- 停机错过多个周期时只补最近一次，绝不重放全部周期，避免恢复瞬间雪崩。
- 回溯计算设有最大迭代次数；超出后直接按 `skip` 处理并记录日志。
- 所有到期任务的处理放在短事务内，使用 `BEGIN IMMEDIATE` + CAS 更新，避免重复调度。
- 队列上限在入队时检查；达到上限的到期运行记为 `skipped(queue_full)`，不进入待执行队列。
- 单实例通过数据目录上的文件锁保证；第二个实例启动失败并退出。该机制要求数据目录位于本地文件系统，不支持 NFS。
- 调度器每秒 tick 是精度上限；cron 本身是分钟级，interval 最小 1 秒。

**下次时间计算**

- cron：在任务时区内用 `schedule.Next` 计算；夏令时不存在的时间跳过，重复的时间只保留一次。
- interval：`latest + interval`，循环直到大于 `now`。
- once：没有下一次；最后一次运行入队时 `next_run_at = NULL` 并禁用任务，但该运行仍会执行。

**任务变更语义**

| 操作 | 行为 |
|---|---|
| 创建 cron 任务 | `next_run_at` = 当前时间之后的下一个 cron 点 |
| 创建 interval 任务 | 首次执行在 `now + interval` |
| 创建 once 任务 | `run_at` 必须大于当前时间，否则返回 422 |
| 创建任务未指定告警开关 | `alert_enabled` 默认为 `true`、`alert_on_success` 默认为 `false`；Checkin 生成任务同样沿用默认值 |
| 修改调度 | 立即按新调度重算下一次，不补跑旧周期 |
| 修改告警开关 | 更新 `alert_enabled` / `alert_on_success`；不改变已生成/运行中运行的快照，后续新运行使用新值 |
| 创建任务未指定任务组 | 省略、`null` 或空字符串表示未分组；非空值必须指向已存在的任务组，否则返回 `400 invalid_request`（字段 `group_id`）；签到生成的新任务默认未分组 |
| 修改任务组归属 | `PATCH` 省略表示不变，`null` 或空字符串解除分组，非空值必须指向已存在任务组；仅修改 `group_id` 不重算 `next_run_at`、不跳过排队运行，仍递增 `revision` 与 `updated_at` |
| 重命名任务组 | 任务列表/详情通过关联查询立即显示新组名，无需更新任务行 |
| 删除任务组 | 单事务解除组内任务归属并删除组记录；保留全部任务，不修改任务 `revision`/`next_run_at`/`updated_at`/调度/状态/配置/运行记录/日志，不影响后续调度与手动触发；组不存在返回 `404 not_found` |
| 暂停 | `enabled = 0`，不再产生计划运行；已排队运行标记为 `skipped`；保留原 `group_id` |
| 恢复 | `enabled = 1`，按当前时间重算下一次，不补跑暂停期间；保留原 `group_id` |
| 删除 | 软删除任务并删除其全部运行记录与日志文件；存在 `running` 运行时返回 `409 conflict`，任务、运行记录与日志均保持不变；不删除所属任务组 |
| 手动触发已暂停任务 | 允许，属于显式操作，仍受并发策略限制 |

其他任务部分更新流程（如签到配置重新保存）同样保留原有 `group_id`；组内最后一个任务被删除后任务组仍保留，`task_count` 变为 0。

### 6.3 运行状态机

```text
queued ──► running ──► succeeded
                    ├─► failed
                    ├─► timed_out
                    └─► canceled

queued ──► skipped        （并发冲突 / 队列满 / 任务暂停 / 历史残留 task_deleted）
queued ──► canceled       （排队期间人工取消）
running ─► interrupted    （进程崩溃，启动恢复时写入）
```

状态说明：

| 状态 | 含义 |
|---|---|
| `queued` | 已生成，等待 worker |
| `running` | 已领取，进程或请求执行中 |
| `succeeded` | Shell 退出码为 0 / HTTP 状态码符合预期 |
| `failed` | 执行完成但结果不符合预期 |
| `timed_out` | 超过任务超时时间被终止 |
| `canceled` | 人工取消 |
| `skipped` | 未执行，原因写入 `reason`（overlap、queue_full、task_disabled、misfire、历史残留 task_deleted 等） |
| `interrupted` | 进程崩溃或强制停机导致状态不明，默认不自动重跑 |

状态流转只允许上述方向；终态不可修改。所有状态变更都带 `finished_at` / `duration_ms`。

**运行通知/告警投递状态**

`task_runs.alert_status` 是每次运行的通知/告警投递汇总状态，固定取值如下：

| 状态 | 前台文案 | 含义 |
|---|---|---|
| `""` | — | 无告警事件（未开启成功通知的成功运行、取消、跳过等）、历史记录，或受 `TICKD_ALERT_ON_INTERRUPTED` 关闭的中断事件 |
| `disabled` | 已关闭 | 告警事件对应的运行快照 `alert_enabled=false`，未入队 |
| `unconfigured` | 未配置告警 | 任务开启告警，但触发时没有任何启用的告警目标 |
| `pending` | 发送中 | 已进入告警队列，等待投递完成 |
| `sent` | 已发送 | 所有已启用目标均投递成功 |
| `partial` | 部分失败 | 至少一个目标成功且至少一个目标未成功 |
| `failed` | 发送失败 | 所有目标均失败，或投递结果为空 |
| `dropped` | 队列已满丢弃 | 告警队列满导致事件被丢弃（含为腾位丢弃的最旧事件） |

逐目标投递结果 `run_alert_deliveries.status` 固定为 `success` / `failed` / `dropped`，目标固定为 `webhook`、`notify_hub`。`alert_status` 与运行执行状态相互独立；异步告警回写不会修改运行状态、日志或重试。

### 6.4 Dispatcher 与并发控制

Dispatcher 是单协程，负责全局决策，worker 只执行：

```text
for {
    等待空闲 worker 槽位
    transaction (BEGIN IMMEDIATE):
        取最早的一条 queued 运行
        # 正常删除任务会同步删除运行记录；此分支防御历史残留或异常状态
        if 运行对应任务已删除:
            mark skipped(reason=task_deleted)
            continue
        if 运行触发不是 manual and 任务已暂停:
            mark skipped(reason=task_paused)
            continue
        if 运行触发不是 manual and 任务已禁用 and 运行的 dispatch_when_disabled=0:
            mark skipped(reason=task_disabled)
            continue
        if 运行快照的 concurrency_policy == "forbid" and 该任务已有 running:
            mark skipped(reason=overlap)
            continue
        UPDATE task_runs SET status='running', started_at=now
        WHERE id=? AND status='queued'
    commit
    if affected == 1:
        go worker(run)
}
```

- 使用 `BEGIN IMMEDIATE` 事务领取，`UPDATE ... WHERE status='queued'` 影响行数为 1 才执行，避免重复领取。
- 全局 worker 数默认 4，可配置。
- 每个任务默认 `forbid`：同一任务不允许重叠执行，重叠时跳过并记录原因。
- `allow`：允许同一任务并发执行，仍受全局 worker 上限约束。
- 队列上限默认 1000，在**入队时**检查；达到上限的到期运行记为 `skipped(queue_full)`，避免无限堆积。
- 手动触发时如果 `forbid` 且任务正在运行，API 预检查返回 409；Dispatcher 仍保留二次检查作为兜底。
- 一次性任务的最后一次运行在任务被禁用（计划耗尽）后仍然可以执行；`dispatch_when_disabled` 区分这种情况和显式暂停。
- 可选 jitter：生成运行记录时把 0~N 秒随机偏移加到 `scheduled_at`，`next_run_at` 保留 cron/interval 基准；Dispatcher 只领取 `scheduled_at <= now` 的运行，不阻塞 worker，也不改变调度基准。
- Worker 顶层执行 `recover`；执行器 panic 记录为 `failed` 并写入日志，不允许拖垮整个进程。

### 6.5 Shell 执行器

配置示例：

```json
{
  "command": "./backup.sh --full",
  "env": {
    "MODE": "full",
    "API_TOKEN": "${ENV:BACKUP_API_TOKEN}"
  },
  "shell": "/bin/sh"
}
```

执行规则：

- 使用 `<shell> -lc <command>` 执行，默认 `/bin/sh`，可配置为 `/bin/bash`。
- 合并任务 env 与进程 env；任务 env 优先。
- 工作目录：每个任务默认使用独立持久目录 `<TICKD_WORK_DIR>/tasks/<task-id>`，同一任务的所有运行和重试共享该目录，不同任务互相隔离；目录不存在时在执行前自动创建（权限 0750）。`config.workdir` 为空或规范化为 `TICKD_WORK_DIR` 根目录时使用任务默认目录（兼容旧任务的 `/data/work` 配置）；显式指定根目录内其他子目录时按该子目录执行，调用方需自行避免多个任务共用。工作目录必须位于 `TICKD_WORK_DIR` 下，且任务 ID 不允许为空、`.`、`..` 或包含路径分隔符。`TICKD_WORK_DIR` 本身由服务启动时创建。
- 使用独立进程组：`SysProcAttr.Setpgid = true`。
- 超时或取消时先向整个进程组发送 `SIGTERM`，宽限 5 秒后发送 `SIGKILL`。
- stdout 和 stderr 合并写入运行日志文件。
- 成功条件：退出码为 0。
- 退出码、启动失败、信号终止信息写入运行记录。

安全说明：Shell 执行器本质上允许管理员在容器内执行任意命令，API Key 等同于容器内的命令执行权限，必须按高敏感凭据管理。

### 6.6 HTTP 执行器

配置示例：

```json
{
  "method": "POST",
  "url": "https://example.com/hook",
  "headers": {
    "Content-Type": "application/json",
    "Authorization": "Bearer ${ENV:HOOK_TOKEN}"
  },
  "body": "{\"event\":\"tick\"}",
  "expected_status": [200, 201, 204],
  "follow_redirects": false,
  "allow_private_networks": false
}
```

执行规则：

- 默认期望状态码为 `200-299`，可显式配置列表。
- 默认不跟随重定向；开启后最多跟随 5 次，且只允许同 host、非 HTTPS→HTTP 降级的跳转，每一跳都重新做 SSRF 检查。
- 响应体最多读取 64 KiB 写入日志，超出部分截断并标记。
- 超时覆盖连接、读取和重定向全过程。
- 成功条件：最终状态码在期望列表中。
- 失败分类：
  - 传输错误、DNS 失败、连接超时：可重试。
  - `429`、`5xx`：可重试。
  - 其他非期望 `4xx`：不可重试。
- SSRF 防护：
  - 默认拒绝回环、私网、链路本地、组播、保留地址。
  - 在自定义 `DialContext` 中对解析后的 IP 做检查，防止 DNS rebinding。
  - 可配置 host 白名单；`allow_private_networks` 只能由管理员在任务配置中显式开启。
  - 重定向后的目标同样检查。
- TLS 证书默认严格校验；v1 不提供“跳过证书校验”选项。需要私有 CA 时通过容器挂载 CA 文件并配置系统信任。
- v1 HTTP 执行器不读取 `HTTP_PROXY`/`HTTPS_PROXY`，默认直连；代理出口环境请使用 Shell 任务配合 `curl`，或后续版本增加显式代理配置（需同时定义代理场景下的 SSRF 边界）。

### 6.7 超时、重试与退避

- 每次尝试独立计时，默认超时 300 秒，任务可配置，硬上限默认 3600 秒。
- 最大尝试次数默认 1（即不重试），可配置。
- 重试只针对 `failed`、`timed_out` 和可重试的 HTTP 失败；`canceled` 不重试。
- 退避公式：`min(max_backoff, base * 2^(attempt-1))`，叠加 0~20% 随机抖动。
- 重试生成新的 `queued` 运行，`attempt = 上一次 + 1`，`retry_of_run_id` 指向上一跳。
- 重试沿用上一跳运行的配置快照，不读取最新任务配置，保证同一轮重试的语义一致。
- 重试与 cron 下一次计划触发相互独立；如果同时到期，仍按任务并发策略处理。`forbid` 策略下普通计划/手动运行因重叠跳过，但已排队重试遇到重叠时延后执行而不是丢弃，避免延迟的失败告警丢失。
- 暂停任务时，已排队的运行（含重试）立即标记为 `skipped(task_disabled)`；运行中的任务允许结束。

### 6.8 日志

- 每次运行一个日志文件：`data/logs/YYYY/MM/DD/<run_id>.log`。
- 文件头写入运行元信息：run_id、task_id、attempt、开始时间。
- stdout/stderr 原样追加；HTTP 执行器写入请求摘要（不含敏感 Header）和响应体摘要。
- 单文件默认上限 10 MiB，超出后写入截断标记并停止写入，`log_truncated = 1`。
- 数据库只存相对路径、大小、截断标记和错误摘要，不存日志正文。
- API 支持按行 tail，默认 200 行，最大 5000 行；不支持全文检索。
- 日志可能包含业务敏感信息，日志读取权限仅授予管理员和运维密钥。
- 磁盘写满或日志写入失败时，运行标记为 `failed`，错误摘要写入 `error` 字段。
- 清理运行记录时同步删除日志文件；启动时清理“数据库无记录且超过 24 小时”的孤儿日志。

### 6.9 崩溃恢复与优雅停机

**启动恢复**

1. 获取数据目录文件锁；失败则退出。
2. 执行数据库迁移。
3. 将所有 `running` 运行标记为 `interrupted`，记录恢复时间。
4. 如果任务配置了 `idempotent = true` 且未超过 `max_attempts`，为 `interrupted` 运行创建一次重试；否则保持终态，等待人工处理。
5. 将上次进程遗留的 `alert_status = pending` 运行标记为 `failed`（内存告警队列无法跨重启恢复）。
6. 启动 Scheduler、Dispatcher、Maintenance。
7. `queued` 运行保持原状，由 Dispatcher 继续领取；`alert_status = failed` 的遗留告警不会自动重发。

**语义说明**

- 调度触发语义为 at-least-once：数据库提交后即使进程崩溃，运行记录仍然存在。
- 执行语义对 `interrupted` 为 at-most-once：无法确认是否已执行，默认不自动重跑，避免重复副作用。
- 需要自动恢复的非幂等任务，应把业务逻辑设计成幂等，或显式配置 `idempotent = true`。

**优雅停机**

1. 停止接受新 HTTP 请求（返回 503），停止调度新任务。
2. 在总停机预算 `shutdown_timeout`（默认 30 秒）内先等待运行中的 worker；为取消剩余运行和最终落库预留部分预算（最多 10 秒）。
3. 到达 worker 等待截止时间后取消剩余运行：Shell 进程组发 `SIGTERM`，5 秒后 `SIGKILL`；HTTP 取消请求上下文。
4. 若 worker 在预算内停止，将未完成运行标记为 `interrupted`，写 `reason = shutdown`。
5. 在剩余预算内等待告警 Dispatcher、Scheduler 和 Maintenance 停止；worker 与告警均停止后把仍为 `pending` 的告警状态标记为 `failed`，全部组件停止后关闭数据库、释放文件锁；仍有组件未停止时保留数据库打开并由进程退出，避免在后台写入期间关闭数据库。

Compose 的 `stop_grace_period` 必须大于 `shutdown_timeout` 并留出余量（默认预算 30 秒、宽限 40 秒）。

### 6.10 历史清理

Maintenance 每小时执行一次：

- 删除 `finished_at` 早于 `now - retention_days` 的终态运行，默认保留 30 天。
- 每个任务最多保留 `max_runs_per_task` 条终态运行，默认 1000 条。
- 永不删除 `queued` 和 `running`。
- 先删除数据库记录，再删除日志文件；文件删除失败由孤儿清理兜底。
- 启动时做一次孤儿日志清理。
- 清理操作记录日志和指标，单次删除分批进行，避免长事务阻塞调度。
- 删除任务时在同一事务中删除该任务的全部 `task_runs` 记录并清理 `checkin_sites` 映射，事务提交后删除对应日志文件和自动任务工作目录 `<TICKD_WORK_DIR>/tasks/<task-id>`（显式自定义子目录不自动删除）；存在 `running` 运行时返回 `409 conflict`，不修改任务、运行记录或日志。

### 6.11 Webhook 与 notify-hub 告警

告警是**尽力而为**，不阻塞任务状态流转。支持两个可同时启用的目标：由环境变量配置的通用 Webhook，以及由管理员在 Web UI/API 配置的原生 notify-hub。两者互不影响、独立投递和重试。

触发条件：

- 运行最终失败（`failed` / `timed_out` 且重试耗尽），事件名 `run_failed`。
- 运行最终成功（`succeeded`），且运行快照 `alert_on_success=true`，事件名 `run_succeeded`；需要快照 `alert_enabled=true` 才实际入队，否则记录 `disabled`。`alert_on_success=false` 或旧快照缺少该字段时不产生告警事件。
- 运行被标记为 `interrupted`，事件名 `run_interrupted`，同时受全局 `TICKD_ALERT_ON_INTERRUPTED`（默认开启）和任务开关约束。
- 只有不再有后续重试的终态才发送告警：中间失败或已成功排入自动恢复重试的 `interrupted` 运行不发送告警，等待重试链最终终态时发送对应事件（`failed`/`timed_out` 为 `run_failed`，`interrupted` 为 `run_interrupted`）；重试因队列满或任务暂停/停用/删除等原因未能入队时按终态处理。已排队重试因 `forbid` 并发重叠延后执行，不丢弃告警；任务被暂停/停用后其排队重试按既有策略跳过，不补发告警。
- 任务级 `alert_enabled` 默认 `true` 为总开关，`alert_on_success` 默认 `false`；告警事件按运行快照中的两个开关判断，旧快照缺少 `alert_enabled` 按 `true`、缺少 `alert_on_success` 按 `false` 处理，修改任务开关不影响已生成/运行中的运行。总开关关闭时告警事件不入队并记录 `disabled`。
- v0.2 可选：任务连续失败 N 次。

#### 投递协调

- Dispatcher 使用容量 100 的异步队列；是否启用按当前有效目标判断（通用 Webhook 已配置或 notify-hub 已启用）。队列满时丢弃最旧告警（以及队列满未能入队的新载荷），按当前已启用目标分别计入 `tickd_alert_deliveries_total{target,result}` 的 `dropped`，并通过结果回调记录各目标 `dropped` 明细（错误为 `alert queue full`，`reason="queue_full"`）。
- 每个告警事件对每个已启用目标独立投递：两个目标并发执行、各自重试，一个目标失败不影响另一个；目标 panic 按目标恢复并记录日志。
- 进程启动后始终运行投递 worker（即使启动时没有启用任何目标），以便之后在界面开启 notify-hub 后立即生效。通用 Webhook 目标由启动环境变量确定；notify-hub 目标保存在 `alert_settings`，保存设置后原子替换运行时配置，无需重启。
- 每个目标最多尝试 3 次（含首次）；重试等待可被优雅停机上下文取消。
- 告警日志只记录目标名、事件、run_id、HTTP 状态码或错误分类，不记录发送密钥、请求体或完整响应体。

#### 触发、结果回写与状态映射

- 触发入口统一为 `alert.Trigger(ctx, store, dispatcher, payload, taskAlertEnabled, logger)`，由 runner 的 `run_failed`、`run_succeeded` 路径和 `Service.RecoverInterrupted` 的 `run_interrupted` 路径调用；`Service.RecoverInterrupted` 不再因当前未配置目标提前跳过，以确保关闭/未配置状态也能落库。
- `Trigger` 状态规则：任务关闭 → `SetRunAlertStatus(runID, "disabled")` 且不入队；任务开启但 `Dispatcher.Targets()` 为空 → `unconfigured` 且不入队；否则先写 `pending` 再 `Enqueue`。`Enqueue` 返回 `false` 时写 `dropped`（若此时已无目标则写 `unconfigured`）。状态写入失败只记录警告，不影响任务完成流程，告警仍尽力投递。
- `Dispatcher` 提供 `Targets()`（按固定顺序 `webhook`、`notify_hub` 返回当前启用目标，nil Dispatcher 返回 nil）和 `SetResultHandler(ResultHandler)`（启动前设置，可线程安全读取/清空）。正常投递完成或队列满丢弃时调用一次回调，传入 `Outcome{Payload, Results, Reason}`；`Results` 为每个启用目标的 `TargetResult{Target, Status, Error}`，状态为 `success`/`failed`/`dropped`，错误文本不包含发送密钥、请求体或完整响应体。
- `cmd/tickd/main.go` 在 `alerts.Start` 前调用 `alerts.SetResultHandler(svc.RecordAlertOutcome)`；`Service.RecordAlertOutcome` 将 `Outcome` 转为 `model.RunAlertDelivery` 并调用 `Store.RecordRunAlertOutcome`。
- `RecordRunAlertOutcome(ctx, runID, reason, deliveries)` 在事务中先确认 `task_runs` 行仍存在；运行已被删除（例如任务删除后异步回调才到达）时直接成功返回，不报外键错误、不写入孤儿明细。随后按 `(run_id,target)` upsert 目标状态和错误（写库前按 rune 截断到最多 1024 字符），并基于该运行全部已持久化投递行重算汇总状态：全部 `success` → `sent`；至少一个成功且存在非成功 → `partial`；全部 `dropped` → `dropped`；无结果或全失败 → `failed`；无结果且 `reason="queue_full"` → `dropped`；无结果且 `reason="disabled"` → `unconfigured`。重复回调按同一主键幂等 upsert，不破坏最终聚合。
- `SetRunAlertStatus` 只更新 `task_runs.alert_status`（运行不存在不报错）；`ListRunAlertDeliveries` 按 `webhook`、`notify_hub` 固定顺序返回明细。异步回调只更新告警字段，不修改运行状态、日志、重试或告警重试逻辑；删除任务时运行告警明细随 `task_runs` 外键级联删除。

#### 通用 Webhook

请求格式：

```json
{
  "event": "run_failed",
  "occurred_at": "2026-12-12T10:00:00Z",
  "task": {
    "id": "0193...",
    "name": "backup",
    "type": "shell"
  },
  "run": {
    "id": "0193...",
    "status": "failed",
    "attempt": 3,
    "exit_code": 1,
    "duration_ms": 1234,
    "misfire": false
  },
  "log_tail": "最后 4 KiB 日志"
}
```

- 使用 `POST`，`Content-Type: application/json`。
- 配置 `TICKD_ALERT_WEBHOOK_SECRET` 时，增加 `X-Tickd-Timestamp` 和 `X-Tickd-Signature`：
  - 签名内容：`timestamp + "." + body`
  - 算法：HMAC-SHA256，十六进制输出
  - 接收方应校验时间戳偏差（建议 5 分钟）防重放。
- 最多投递 3 次（含首次），失败后指数退避；仍失败则丢弃并记录日志和指标，不无限重试。
- 不跟随重定向；非 loopback 地址默认必须使用 HTTPS，除非显式设置 `TICKD_ALERT_ALLOW_INSECURE_HTTP=true`。
- 通用 Webhook 继续只通过 `TICKD_ALERT_WEBHOOK_*` 环境变量配置，不从 Web UI 管理。

#### notify-hub 目标

请求：

- `POST <baseURL>/api/v1/notifications`
- `Content-Type: application/json`
- `X-API-Key: <send key>`
- `Idempotency-Key: tickd-<event>-<run_id>`（同一事件所有重试复用，按 rune 截断不超过 200 字符）
- 不跟随重定向。

请求体字段映射：

| 字段 | 映射 |
|---|---|
| `title` | `[tickd] <task_name> <event>`，按 rune 截断到 200 字符 |
| `content` | 任务与运行摘要（task id/name/type、run id、status、attempt、duration_ms、misfire、occurred_at，有值时包含 exit_code/http_status），日志尾部非空时追加 `log tail:` 与最多 4 KiB 日志尾部；按 rune 截断到 100000 字符 |
| `severity` | `run_failed` → `critical`；`run_succeeded` → `info`；`run_interrupted` → `warning`；其他事件 → `warning` |
| `metadata` | JSON 对象：`source: "tickd"`、`event`、`occurred_at`、`task_id`、`task_name`、`task_type`、`run_id`、`status`、`attempt`、`duration_ms`、`misfire`，有值时包含 `exit_code`、`http_status`；不包含日志正文 |

请求体不包含 `channels`；notify-hub v0.12 起发送密钥请求携带 `channels` 会返回 `400 invalid_request`，目标渠道和最低级别完全由发送密钥绑定的任务路由决定。

响应与重试规则：

- HTTP `201` 且响应 JSON 的 `status` 为 `success` 或 `skipped` 视为成功：`skipped` 表示路由绑定的渠道全部按策略被跳过（如低于 `min_severity`、渠道禁用或不可用），不重新投递。
- HTTP `201` 但 `status` 为 `partial` / `failed` / `processing`、缺失或响应不可解析：记录失败，不重试（相同幂等键重放不会重新投递）。
- `400/401/403/404/405/409/413` 及其他 4xx（除 `408`、`429`）为永久失败，不重试；`403` 响应体中的已知路由错误码 `route_not_configured`、`route_unavailable`、`route_disabled` 以脱敏形式保留为 `notify-hub returned <code> (HTTP 403)`，不回显响应正文。
- `408`、`429`、`5xx`、网络错误和超时为可重试错误，单个目标最多尝试 3 次（含首次），同一事件复用同一幂等键：首次重试前退避 1s，第二次前退避 2s；响应带数字 `Retry-After` 且大于当前退避时采用 `Retry-After`（上限 30s）；等待可被上下文取消。

#### 管理员设置 API 与 Web UI

设置 API 仅管理员可访问（管理员 API Key 或管理员会话 + CSRF；运维与未认证请求被拒绝）：

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/v1/settings/alerts` | 读取 notify-hub 告警设置 |
| PUT | `/api/v1/settings/alerts` | 校验、保存并立即应用 notify-hub 告警设置 |
| GET | `/api/v1/settings/alerts/notify-hub/channels` | 使用已保存地址和发送密钥只读查询 notify-hub 当前路由可用渠道 |

GET 响应（保存后包含 `updated_at`）：

```json
{
  "notify_hub": {
    "enabled": true,
    "url": "https://notify.pfei.online",
    "timeout_seconds": 25,
    "send_key": "***",
    "updated_at": "2026-12-16T08:00:00Z"
  }
}
```

PUT 请求体字段与 GET 相同（不含 `updated_at`，且不接受 `channels`）。`send_key` 省略、空字符串或 `***` 表示保留已有密钥；非空且不是 `***` 表示替换。响应中 `send_key` 已保存时固定返回 `***`，未保存时返回 `""`，永不返回真实密钥；保存成功返回 `200` 和更新后的同一 GET 结构，参数校验失败返回 `400 invalid_request`（错误信息不回显密钥）。

校验规则：

- `enabled=true` 时：基础地址必填，必须是绝对 `http`/`https` URL，且不含 userinfo、查询串或 fragment；非 loopback 的 HTTP 地址必须显式设置 `TICKD_ALERT_ALLOW_INSECURE_HTTP=true`；必须存在已保存或新提供的发送密钥。
- `enabled=false` 时允许空地址，但非空地址仍做格式校验；超时范围 5~300 秒，默认 25 秒。
- 基础地址保存时去掉尾部 `/`，投递时拼接 `/api/v1/notifications`。
- 审计日志记录设置变更事件、启用状态、是否存在发送密钥、操作者角色和 `request_id`，不记录发送密钥、URL 查询串或配置内容。

渠道查询接口 `GET /api/v1/settings/alerts/notify-hub/channels`（管理员）使用已保存并解密的 notify-hub 基础地址和发送密钥请求 notify-hub `GET /api/v1/send/context`，请求携带 `X-API-Key`、`Accept: application/json`；超时使用已保存的 5~300 秒设置但单次列表请求最多等待 25 秒，以保证在 HTTP 服务器 30 秒写超时前返回脱敏错误（实际告警投递仍使用保存的超时）。禁止跟随重定向，响应体上限 1 MiB，响应必须包含布尔 `route_enabled` 和非 null 的 `channels` 数组。`route_enabled=true` 时成功返回 `{"items":[{"id":"...","name":"...","type":"...","min_severity":"warning"}]}`，不包含渠道配置、发送密钥或基础地址；`min_severity` 是该渠道在绑定路由中的最低接收级别；`route_enabled=false` 时按上下文元数据映射为脱敏路由错误：`route_id` 为空映射 `route_not_configured`，`route_name` 为空映射 `route_unavailable`，否则映射 `route_disabled`，且不返回渠道。未保存基础地址或发送密钥返回 `400 invalid_request`（字段 `notify_hub`），上游网络/状态/解析失败或不可用路由返回 `502 upstream_error`，错误文本只包含脱敏分类（超时/请求失败）、状态码、`route_enabled=false` 标记或白名单路由错误码（`route_not_configured`/`route_unavailable`/`route_disabled`），不包含地址、凭据、路由名称或响应体。该接口不修改设置和 dispatcher。

Web UI 顶部导航为管理员显示「告警设置」页（运维不可见）：表单包含启用 notify-hub 复选框、基础地址、超时和发送密钥 password 输入框；渠道区域为只读提示和「刷新渠道」按钮，不再提供渠道多选或保存渠道字段。只读列表在页面打开和保存成功后基于已保存配置自动加载，也可点击「刷新渠道」重新拉取；展示渠道名称、类型、最低级别和 ID。未保存基础地址或发送密钥时提示先保存；加载失败只显示脱敏错误并清空只读列表，避免展示过期渠道。密钥输入框始终不预填已有值，已保存时显示「已保存；留空保持不变」提示；保存成功或失败后不在页面持久显示，不写入 `localStorage`/`sessionStorage`，DOM 错误中不回显密钥。页面通过 `GET`/`PUT /api/v1/settings/alerts` 与 `GET /api/v1/settings/alerts/notify-hub/channels` 加载和保存，沿用 Cookie 会话 + CSRF。

### 6.12 失败任务池与每日异常汇总

> 本节为已实现功能设计，待随下一版本发布；不改变当前 v0.14.0 版本声明。

#### 目标与边界

- 维护任务级待处理异常池 `failure_pool`，每个任务最多一条当前异常记录；同一任务连续失败只更新同一条记录，不按运行逐条堆积。
- 仅当重试链最终结束且运行终态为 `failed` 或 `timed_out` 时入池；`interrupted` 暂不纳入，`canceled`、`skipped`、仍在排队/运行/等待重试的运行不入池。
- 手动触发和重试触发的最终失败同样入池；任务暂停或停用不阻止入池；任务软删除时清理池项。入池不依赖任务级 `alert_enabled`（该开关继续只控制单次运行即时告警）。
- 任务后续最终成功时自动将当前异常标记为 `resolved`；新的最终失败再重新进入 `open`。
- 每日汇总只通过现有 notify-hub 目标发送，v1 不扩展通用 Webhook 的日报协议；池中没有 `open` 项时不推送。
- 管理界面提供失败任务池页面和操作；通知内提供免登录签名链接，点击后经确认页执行“忽略”或“已处理”。
- 默认不回填升级前的历史失败运行，只记录迁移完成后发生的最终失败；入池更新与运行终态在同一数据库事务内完成，不依赖额外回填或启动扫描。

#### 领域模型与状态流转

状态取值固定为 `open`、`ignored`、`handled`、`resolved`，流转规则如下：

| 当前状态 | 事件 | 结果 |
|---|---|---|
| 无记录 / `resolved` | 任务最终 `failed` 或 `timed_out` | 进入 `open`，`first_failed_at = last_failed_at = now`，`failure_count = 1`，记录最新运行与错误摘要 |
| `open` | 再次最终失败 | 保持 `open`，更新 `latest_run_id`、状态、错误摘要、`last_failed_at`，`failure_count + 1` |
| `handled` | 再次最终失败 | 重新进入 `open`，视为新异常，重置 `first_failed_at`、`last_failed_at`、`failure_count = 1` 并记录 `reopened` 审计 |
| `ignored` | 再次最终失败 | 保持 `ignored`，仅更新最新运行、状态、错误摘要、`last_failed_at`，`failure_count + 1`，不重复进入每日汇总 |
| `open` / `ignored` / `handled` | 任务最终成功 | 变为 `resolved`，写入 `state_changed_at` 和 `auto_resolved` 审计 |
| `open` | 用户点击“忽略” | 变为 `ignored`，记录操作审计 |
| `open` | 用户点击“已处理” | 变为 `handled`，记录操作审计 |
| `ignored` / `handled` | 用户点击“恢复监控” | 若任务仍存在且存在失败快照，回到 `open`，记录 `restored` 审计 |

说明：

- `failure_count` 统计本轮异常内的“最终失败运行”次数，不统计同一运行的重试 attempt。
- `ignored` 表示持续忽略该任务异常，直到任务成功恢复；恢复成功后再次失败会重新进入 `open`。
- `handled` 只关闭当前异常；之后出现新的最终失败会重新提醒。
- 并发运行按终态完成顺序应用上述规则：后续成功可自动恢复，之后的新失败重新进入 `open`。
- 任务软删除（`SoftDeleteTask`）在同一事务中删除其失败池记录，操作审计随池记录级联删除。
- `latest_run_id` 仅作为引用，运行记录被保留策略清理后置为 `NULL`；池中的任务名称、状态、错误摘要、时间和次数快照继续保留，页面和操作仍可用。

#### 事务一致性与写入入口

- `FinishRun` 与 `FinishRunWithRetry` 在同一 SQLite 事务中完成运行终态和失败池更新：
  - 若最终仍排队了自动重试（`retryQueued=true`），当前运行不是最终终态，不修改失败池。
  - 否则实际终态为 `failed` / `timed_out` 时执行入池 upsert；为 `succeeded` 时将已有 `open` / `ignored` / `handled` 项置为 `resolved`。
  - 其他终态（`canceled`、`skipped`、`interrupted`）不改变失败池。
- 执行前失败、panic 等使用 `FinishRun` 的路径同样应用上述规则。
- 崩溃恢复产生的 `interrupted` / `canceled` 不进入失败池；若以后需要纳入 `interrupted`，需单独调整恢复路径。
- 池更新与运行终态同事务提交或回滚，保证不会出现“运行已失败但池无记录”或相反的持久化不一致。
- 单运行即时告警仍由异步 `alert.Dispatcher` 处理，与失败池互不阻塞；`alert_enabled=false` 只影响即时告警，不影响失败池收集和每日汇总。

#### 每日汇总调度与投递

配置（默认关闭，部署时显式开启，避免升级后自动产生新通知）：

- `TICKD_FAILURE_DIGEST_ENABLED`：是否启用每日失败汇总，默认 `false`。
- `TICKD_PUBLIC_URL`：对外公开访问地址（如 `https://tickd.pfei.online`），用于生成确认页和失败池链接；启用汇总时必填。必须是绝对 `http`/`https` URL，不含 userinfo、查询串或 fragment；非 loopback HTTP 必须复用 `TICKD_ALERT_ALLOW_INSECURE_HTTP=true` 允许，保存时去掉尾部 `/`。
- `TICKD_FAILURE_DIGEST_TIME`：每日发送时间，24 小时 `HH:MM`，默认 `09:00`。
- `TICKD_FAILURE_DIGEST_TIMEZONE`：调度时区，合法 IANA 时区名，默认 `Asia/Shanghai`。

调度与幂等规则：

- 独立后台 goroutine（可注入时钟）至少每 60 秒检查一次，并在启动后立即检查一次；与 Scheduler/Dispatcher 独立。启用时纳入优雅停机等待预算，停机时在剩余预算内等待其退出。
- 以配置时区的本地日期 `YYYY-MM-DD` 作为 `failure_digest_runs.digest_date` 唯一键。计算当天 `HH:MM` 的计划时间：
  - 未到计划时间不处理。
  - 当天已有记录且状态为 `sent` / `failed` / `skipped` / `unconfigured` 时不再发送。
  - 当天无记录且已过计划时间（包括服务停机后当天重启补检）时只补发当前本地日期一次，不补发历史日期。
  - 启动恢复发现当天遗留 `sending` 记录时，使用相同幂等键补发一次后落为 `sent` 或 `failed`；运行中的周期检查不重复处理 `sending`。
- 计划时间到达且无记录时：
  1. notify-hub 未启用或缺少发送密钥：写入 `unconfigured` 记录并记录警告日志，不推送。
  2. 查询 `failure_pool` 中 `state='open'` 的项，按 `last_failed_at DESC, id DESC` 排序；为空时写入 `skipped` 记录，不推送（当天稍后新产生的失败等到次日计划时间）。
  3. 非空时先写入 `sending` 记录及 `task_count`，再发送日报；成功后更新为 `sent`，重试耗尽仍失败则更新为 `failed` 并保存脱敏错误摘要（最多 1024 字符），同一天不再重复尝试。
- 日报另行按日期生成幂等键 `tickd-failure-digest-<YYYY-MM-DD>`，同一日期重试复用同一键。v1 只发送到 notify-hub，不占用单运行告警队列容量，避免突发告警导致日报被丢弃；复用已保存 notify-hub 配置、发送密钥解密、地址/SSRF/重定向限制、超时、响应判定、脱敏错误和最多 3 次重试（退避 1s/2s，`Retry-After` 上限 30s）规则。
- notify-hub 返回 `201` 且 `status` 为 `success` 或 `skipped` 视为发送成功；`partial` / `failed` / `processing` / 不可解析响应按失败记录且不在同日重发。

#### 通知内容与链接

- 标题：`[tickd] 每日异常任务汇总（N 个待处理）`，按 rune 截断到 200 字符。
- `severity` 固定为 `warning`；`metadata` 包含 `source: "tickd"`、`event: "failure_digest"`、`digest_date`、`task_count`，不包含 token、完整链接或错误日志正文。
- 内容包含日期、时区、待处理数量；每个任务展示任务名（及当前任务组名）、失败状态、最近失败时间、本轮最终失败次数、单行错误摘要（最多 512 字符，去除控制字符/换行）以及“查看详情/忽略/已处理”链接。
- 单条通知最多展示 20 个任务；超过时追加“还有 N 个待处理任务”和完整失败任务池链接。
- 所有链接使用 `TICKD_PUBLIC_URL` 绝对地址，不接受请求 Host 头：
  - 失败任务池页面：`<TICKD_PUBLIC_URL>/ui/?view=failures`（未登录时先登录，登录后打开失败任务池）。
  - 操作确认页：`<TICKD_PUBLIC_URL>/failure-action?token=<signed-token>`。
  - Web UI 确认页为 `GET /failure-action?token=...`，只展示任务和将执行的动作，不修改状态；页面表单 `POST /failure-action` 后才执行动作并返回结果页。

#### 一键操作 token 与确认页

- 每个待处理任务在日报中生成两个 token，分别绑定动作 `ignored` 和 `handled`。token 载荷为 JSON/base64url：版本 `v`、`action`、`pool_id`、`task_id`、`run_id`、过期时间 `exp`；签名为 HMAC-SHA256，签名密钥由 `TICKD_SECRET_KEY` 经域隔离标签派生，验证使用恒定时间比较。
- token 有效期固定 30 天；当日日报每日生成新 token。token 只授予对应 `pool_id` 和对应 `run_id` 的单个忽略/已处理动作，不包含读取任务、日志或其他管理权限。
- 点击确认页和提交表单都不需要登录；动作提交幂等：
  - 当前 `latest_run_id` 与 token 的 `run_id` 不一致（已有更新的失败运行）时，不执行动作，提示查看最新失败记录。
  - 当前状态为 `resolved` 或任务已删除时，提示任务已恢复/不存在，无需操作。
  - 当前 `latest_run_id` 匹配且状态为 `open`/`ignored`/`handled` 时，更新为目标状态并记录 `digest_link` 来源审计；重复点击同状态返回成功结果页。
- 确认页和结果页为服务端渲染的最小 HTML，任务名/错误摘要按纯文本转义，不加载外部资源、不执行第三方脚本；设置 `Cache-Control: no-store`、`Referrer-Policy: no-referrer`、`X-Content-Type-Options: nosniff`、`X-Frame-Options: DENY` 和严格 CSP。
- 查询串中的 token 不写入访问日志、应用日志或审计日志；审计只记录 `task_id`、`run_id`、`action`、`source`、`actor`、`client_ip`、`user_agent`、`request_id`。确认页和提交接口沿用按 IP 限流。

#### 存储、清理与并发

- 池记录与操作审计只存在 SQLite，随数据库备份；`failure_pool_actions` 保留任务删除前的操作历史和系统自动状态变更。
- `failure_pool` 不受 `TICKD_RETENTION_DAYS` / `TICKD_MAX_RUNS_PER_TASK` 清理影响；`latest_run_id` 在运行清理时为 `NULL`，快照字段保留。
- `failure_digest_runs` 记录按日期幂等，不自动清理或只保留固定历史（v1 保留全部，数据量每日最多一行）。
- 单实例进程模型下只有单个调度 goroutine；即使异常重启也由日期唯一键与 notify-hub 幂等键避免同日重复推送。

#### 权限与管理界面

- 管理员和运维（`admin`/`operator`）都可查看失败任务池并在 Web UI/API 执行忽略、已处理和恢复监控；会话写请求校验 CSRF，API 使用 `TICKD_ADMIN_KEY` 或 `TICKD_OPERATOR_KEY`。操作审计记录角色和来源。
- Web UI 顶部导航新增“失败任务池”页签（管理员/运维可见），默认展示 `open` 项，支持按状态（待处理/已忽略/已处理/已恢复/全部）和任务组筛选，显示任务名、任务组、状态、最近失败时间、失败次数、错误摘要、详情入口及操作按钮；`ignored`/`handled` 提供“恢复监控”。页面显示待处理数量徽标，可按 30 秒轮询刷新；切换页面或登出时清理敏感内容（错误摘要等按纯文本 `textContent` 渲染）。
- 通知中的“查看详情”和完整失败池链接打开 Web UI 失败任务池；未登录时沿用现有登录流程，登录后跳转或切换到失败任务池页签。
- 失败池详情显示运行记录已清理时仍显示池快照，并提供任务入口；运行仍存在时可跳转运行详情。

#### 实现范围与拆分

1. **迁移与存储**：新增迁移 `012_failure_pool.sql` 与 store 方法（终态入池/恢复、池查询与动作、操作审计、每日汇总状态读写），并在 `SoftDeleteTask` 事务中清理池项。
2. **终态集成**：在 `FinishRun` / `FinishRunWithRetry` 事务内更新失败池；新增失败池领域模型与错误摘要规范化。
3. **每日汇总**：新增独立日报调度 goroutine 与 notify-hub 日报发送适配（复用配置解密、超时、重试、脱敏），纳入 `cmd/tickd/main.go` 启动与优雅停机预算；新增环境变量配置与校验。
4. **HTTP 与页面**：实现失败池列表/动作 API、签名 token 生成校验、确认页/结果页，以及 Web UI“失败任务池”页签、筛选、操作按钮和待处理数量徽标。
5. **验证与文档**：补充 store/service/HTTP/alert 单元与集成测试、UI E2E，更新 `docs/api.md`、README、部署手册和 Compose 示例配置；发布前确认不影响现有 `alert_enabled` 即时告警行为。

## 7. 数据模型

数据库使用 SQLite，开启 WAL、外键和 busy timeout。所有时间字段为 UTC 毫秒时间戳，API 输出 RFC3339 UTC 字符串。

```sql
PRAGMA journal_mode = WAL;
PRAGMA foreign_keys = ON;
PRAGMA busy_timeout = 5000;
PRAGMA synchronous = NORMAL;
PRAGMA secure_delete = ON;

CREATE TABLE schema_migrations (
    version     INTEGER PRIMARY KEY,
    applied_at  INTEGER NOT NULL
);

CREATE TABLE users (
    role                    TEXT PRIMARY KEY CHECK (role IN ('admin', 'operator')),
    username                TEXT NOT NULL UNIQUE,
    password_hash           TEXT NOT NULL,
    must_change_password    INTEGER NOT NULL DEFAULT 0,
    bootstrap_hash          TEXT NOT NULL DEFAULT '',
    password_updated_at     INTEGER NOT NULL,
    created_at              INTEGER NOT NULL,
    updated_at              INTEGER NOT NULL
);

CREATE TABLE checkin_sites (
    plugin_id  TEXT PRIMARY KEY,
    task_id    TEXT NOT NULL UNIQUE,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);

CREATE TABLE alert_settings (
    id                          INTEGER PRIMARY KEY CHECK (id = 1),
    notify_hub_enabled          INTEGER NOT NULL DEFAULT 0,
    notify_hub_url              TEXT NOT NULL DEFAULT '',
    notify_hub_channels         TEXT NOT NULL DEFAULT '[]', -- legacy, ignored
    notify_hub_send_key         TEXT NOT NULL DEFAULT '',
    notify_hub_timeout_seconds  INTEGER NOT NULL DEFAULT 25,
    updated_at                  INTEGER NOT NULL
);

CREATE TABLE task_groups (
    id          TEXT PRIMARY KEY,
    name        TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    created_at  INTEGER NOT NULL,
    updated_at  INTEGER NOT NULL
);

CREATE UNIQUE INDEX ux_task_groups_name
    ON task_groups(name);

CREATE TABLE tasks (
    id                      TEXT PRIMARY KEY,
    name                    TEXT NOT NULL,
    description             TEXT NOT NULL DEFAULT '',
    type                    TEXT NOT NULL CHECK (type IN ('shell', 'http')),
    config_json             TEXT NOT NULL,
    schedule_kind           TEXT NOT NULL CHECK (schedule_kind IN ('cron', 'interval', 'once')),
    cron_expr               TEXT,
    interval_seconds        INTEGER,
    run_at                  INTEGER,
    timezone                TEXT NOT NULL DEFAULT 'UTC',
    enabled                 INTEGER NOT NULL DEFAULT 1,
    alert_enabled           INTEGER NOT NULL DEFAULT 1
                            CHECK (alert_enabled IN (0, 1)),
    alert_on_success        INTEGER NOT NULL DEFAULT 0
                            CHECK (alert_on_success IN (0, 1)),
    next_run_at             INTEGER,
    misfire_policy          TEXT NOT NULL DEFAULT 'skip'
                            CHECK (misfire_policy IN ('skip', 'run_once')),
    concurrency_policy      TEXT NOT NULL DEFAULT 'forbid'
                            CHECK (concurrency_policy IN ('forbid', 'allow')),
    timeout_seconds         INTEGER NOT NULL DEFAULT 300,
    max_attempts            INTEGER NOT NULL DEFAULT 1,
    retry_backoff_seconds   INTEGER NOT NULL DEFAULT 30,
    jitter_seconds          INTEGER NOT NULL DEFAULT 0,
    idempotent              INTEGER NOT NULL DEFAULT 0,
    revision                INTEGER NOT NULL DEFAULT 1,
    paused                  INTEGER NOT NULL DEFAULT 0,
    group_id                TEXT REFERENCES task_groups(id) ON DELETE SET NULL,
    created_at              INTEGER NOT NULL,
    updated_at              INTEGER NOT NULL,
    deleted_at              INTEGER
);

CREATE UNIQUE INDEX ux_tasks_active_name
    ON tasks(name) WHERE deleted_at IS NULL;

CREATE INDEX ix_tasks_due
    ON tasks(next_run_at) WHERE enabled = 1 AND deleted_at IS NULL;

CREATE INDEX ix_tasks_group
    ON tasks(group_id) WHERE deleted_at IS NULL;

CREATE TABLE task_runs (
    id                    TEXT PRIMARY KEY,
    task_id               TEXT NOT NULL REFERENCES tasks(id),
    task_name             TEXT NOT NULL,
    task_type             TEXT NOT NULL CHECK (task_type IN ('shell', 'http')),
    trigger               TEXT NOT NULL CHECK (trigger IN ('schedule', 'manual', 'retry')),
    status                TEXT NOT NULL CHECK (status IN (
                              'queued', 'running', 'succeeded', 'failed',
                              'timed_out', 'canceled', 'skipped', 'interrupted')),
    alert_status          TEXT NOT NULL DEFAULT '' CHECK (alert_status IN (
                              '', 'disabled', 'unconfigured', 'pending',
                              'sent', 'partial', 'failed', 'dropped')),
    attempt               INTEGER NOT NULL DEFAULT 1,
    retry_of_run_id       TEXT REFERENCES task_runs(id) ON DELETE SET NULL,
    scheduled_at          INTEGER NOT NULL,
    started_at            INTEGER,
    finished_at           INTEGER,
    duration_ms           INTEGER NOT NULL DEFAULT 0,
    exit_code             INTEGER,
    http_status           INTEGER,
    error                 TEXT NOT NULL DEFAULT '',
    reason                TEXT NOT NULL DEFAULT '',
    misfire               INTEGER NOT NULL DEFAULT 0,
    dispatch_when_disabled INTEGER NOT NULL DEFAULT 0,
    config_snapshot_json  TEXT NOT NULL,
    log_path              TEXT NOT NULL DEFAULT '',
    log_size              INTEGER NOT NULL DEFAULT 0,
    log_truncated         INTEGER NOT NULL DEFAULT 0,
    cancel_requested      INTEGER NOT NULL DEFAULT 0,
    created_at            INTEGER NOT NULL
);

CREATE INDEX ix_runs_dispatch
    ON task_runs(status, scheduled_at);

CREATE INDEX ix_runs_task_created
    ON task_runs(task_id, created_at DESC);

CREATE INDEX ix_runs_finished
    ON task_runs(finished_at);

CREATE TABLE run_alert_deliveries (
    run_id     TEXT NOT NULL REFERENCES task_runs(id) ON DELETE CASCADE,
    target     TEXT NOT NULL CHECK (target IN ('webhook', 'notify_hub')),
    status     TEXT NOT NULL CHECK (status IN ('success', 'failed', 'dropped')),
    error      TEXT NOT NULL DEFAULT '',
    updated_at INTEGER NOT NULL,
    PRIMARY KEY (run_id, target)
);

CREATE TABLE failure_pool (
    id               TEXT PRIMARY KEY,
    task_id          TEXT NOT NULL UNIQUE REFERENCES tasks(id) ON DELETE CASCADE,
    latest_run_id    TEXT REFERENCES task_runs(id) ON DELETE SET NULL,
    task_name        TEXT NOT NULL,
    task_type        TEXT NOT NULL CHECK (task_type IN ('shell', 'http')),
    status           TEXT NOT NULL CHECK (status IN ('failed', 'timed_out')),
    error_summary    TEXT NOT NULL DEFAULT '',
    failure_count    INTEGER NOT NULL DEFAULT 1,
    first_failed_at  INTEGER NOT NULL,
    last_failed_at   INTEGER NOT NULL,
    state            TEXT NOT NULL CHECK (state IN ('open', 'ignored', 'handled', 'resolved')),
    state_changed_at INTEGER NOT NULL,
    created_at       INTEGER NOT NULL,
    updated_at       INTEGER NOT NULL
);

CREATE INDEX ix_failure_pool_state_last_failed
    ON failure_pool(state, last_failed_at DESC, id DESC);

CREATE TABLE failure_pool_actions (
    id         TEXT PRIMARY KEY,
    pool_id    TEXT NOT NULL REFERENCES failure_pool(id) ON DELETE CASCADE,
    task_id    TEXT NOT NULL,
    run_id     TEXT NOT NULL,
    action     TEXT NOT NULL CHECK (action IN (
                   'ignored', 'handled', 'restored', 'auto_resolved', 'reopened'
               )),
    source     TEXT NOT NULL CHECK (source IN ('digest_link', 'web_ui', 'api', 'system')),
    actor      TEXT NOT NULL DEFAULT '',
    client_ip  TEXT NOT NULL DEFAULT '',
    user_agent TEXT NOT NULL DEFAULT '',
    request_id TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL
);

CREATE INDEX ix_failure_pool_actions_pool_created
    ON failure_pool_actions(pool_id, created_at DESC, id DESC);

CREATE TABLE failure_digest_runs (
    digest_date TEXT PRIMARY KEY,
    status      TEXT NOT NULL CHECK (status IN ('sending', 'sent', 'failed', 'skipped', 'unconfigured')),
    task_count  INTEGER NOT NULL DEFAULT 0,
    error       TEXT NOT NULL DEFAULT '',
    created_at  INTEGER NOT NULL,
    updated_at  INTEGER NOT NULL
);
```

补充约束：

- 任务名称长度 1~64，允许字母、数字、`-`、`_`、`.`，不能以 `.` 开头。
- `cron_expr` 与 `schedule_kind = 'cron'` 时必须存在，且能解析。
- `interval_seconds` 最小 1，最大 365 天。
- `timeout_seconds` 在 1 到全局硬上限之间。
- `max_attempts` 在 1~10 之间，退避上限 1 小时。
- `config_json` 按任务类型做结构校验，未知字段拒绝（避免拼写错误被静默忽略）。
- `config_snapshot_json` 保存生成运行记录时的完整运行快照，包括任务名称、类型、执行配置、超时、最大尝试次数、退避、幂等标记、`alert_enabled` 和 `alert_on_success`；旧快照缺少 `alert_enabled` 按 `true` 处理、缺少 `alert_on_success` 按 `false` 处理，敏感值只保留 `${ENV:NAME}` 引用。
- `revision` 每次任务写入递增；API 更新使用 revision + next_run_at 双 CAS，避免并发 PATCH 丢更新或把暂停任务重新启用。
- `paused` 表示显式暂停；一次性任务执行完成后是 `enabled=0, paused=0`，显式暂停是 `enabled=0, paused=1`，两者不能混用。
- `dispatch_when_disabled` 标记“计划耗尽后的最后一次运行”或手动运行；Dispatcher 允许这类运行在任务因计划耗尽而禁用时执行，但显式暂停仍会阻止非手动运行。
- `alert_settings` 是单例表（`id = 1`，迁移 `007_alert_settings.sql`），无记录时返回默认关闭配置和 25 秒超时；`notify_hub_channels` 是历史遗留列，升级后不再读写，保存设置时保持数据库兼容不删除/不更新该列；`notify_hub_send_key` 只允许空字符串或 `enc:v1:` 密文，启动时校验非空密文必须能被当前主密钥解密。
- 任务告警字段和明细表由迁移 `008_task_alerts.sql` 新增：`tasks.alert_enabled` 默认 `1`，已有任务迁移后保持开启；`task_runs.alert_status` 默认空字符串，取值为 `""`/`disabled`/`unconfigured`/`pending`/`sent`/`partial`/`failed`/`dropped`；`run_alert_deliveries` 以 `(run_id, target)` 为主键，`target` 固定为 `webhook`/`notify_hub`，`status` 为 `success`/`failed`/`dropped`，`error` 写库前截断到最多 1024 个字符，运行删除时 `ON DELETE CASCADE` 清理明细。迁移 `010_task_success_alerts.sql` 新增 `tasks.alert_on_success INTEGER NOT NULL DEFAULT 0 CHECK (alert_on_success IN (0, 1))`，已有任务默认不发送成功通知。迁移 `011_run_indexes.sql` 为 `task_runs.retry_of_run_id`（部分索引）以及 `status`/`alert_status` 与 `created_at` 组合查询增加索引。
- 任务组由迁移 `009_task_groups.sql` 新增：`task_groups` 保存 `id`、`name`（精确匹配唯一索引 `ux_task_groups_name`）、`description`、`created_at`、`updated_at`；`tasks.group_id` 为可空外键，引用 `task_groups(id)` 并带 `ON DELETE SET NULL`，配合 `ix_tasks_group`（仅未删除任务）支持按组筛选。已有任务迁移后 `group_id` 为 `NULL`（未分组）。删除任务组时在单个事务中先将组内任务（含软删除任务，保持外键一致）的 `group_id` 置空再删除组记录；`task_count` 仅统计未删除任务。分组不写入 `task_runs.config_snapshot_json` 运行快照或运行记录，也不修改调度器查询。
- 失败任务池与每日异常汇总由迁移 `012_failure_pool.sql` 新增：`failure_pool.task_id` 唯一，每个任务最多一条当前异常记录；`latest_run_id` 在运行清理时置为 `NULL` 但保留快照；`error_summary` 写库前压成单行并截断到最多 512 个 Unicode 字符；`failure_pool_actions` 记录 ignored/handled/restored/auto_resolved/reopened 操作审计；`failure_digest_runs` 以配置时区的 `digest_date`（`YYYY-MM-DD`）为主键，保存 `sending`/`sent`/`failed`/`skipped`/`unconfigured` 状态和脱敏错误（最多 1024 字符）。现有 `task_runs` 清理不删除 `failure_pool`；任务软删除时在同一事务中删除 `failure_pool` 记录并由外键级联清理操作审计。

## 8. API 设计

### 8.1 通用约定

- 前缀：`/api/v1`
- 请求/响应：`application/json; charset=utf-8`
- 鉴权：`Authorization: Bearer <key>` 或 `X-API-Key: <key>`
- 时间：RFC3339 UTC，例如 `2026-12-12T02:00:00Z`
- 请求体上限：1 MiB
- 请求 ID：响应头 `X-Request-ID`
- 分页：`page`（默认 1）、`page_size`（默认 20，最大 100），响应包含 `total`

错误响应：

```json
{
  "error": {
    "code": "invalid_cron",
    "message": "cron 表达式无法解析",
    "request_id": "req_01..."
  }
}
```

常用错误码：

| HTTP | code | 场景 |
|---|---|---|
| 400 | `invalid_request` | JSON 结构或字段不合法 |
| 400 | `invalid_password` | 当前密码错误或新密码不符合策略 |
| 401 | `unauthorized` | 缺少或无效的凭据 |
| 403 | `forbidden` | 密钥权限不足 |
| 403 | `csrf_invalid` | 会话请求缺少或使用了错误的 CSRF token |
| 403 | `password_change_required` | 首次登录或重置后必须先修改密码 |
| 404 | `not_found` | 任务或运行不存在 |
| 409 | `conflict` | 并发冲突、重复名称、运行已结束 |
| 409 | `queue_full` | 手动触发时待执行队列已满 |
| 422 | `invalid_schedule` | cron、时区、run_at 不合法 |
| 429 | `rate_limited` | 超过限流 |
| 500 | `internal` | 未预期错误 |
| 503 | `auth_not_configured` | 未配置 Web UI 用户名/密码 |
| 503 | `shutting_down` | 进程停机中 |

### 8.2 鉴权与权限

API 客户端使用环境变量配置两个密钥：

| 密钥 | 权限 |
|---|---|
| `TICKD_ADMIN_KEY` | 全部权限：任务 CRUD、暂停/恢复、手动触发、取消、查看日志、查询运行 |
| `TICKD_OPERATOR_KEY`（可选） | 只读任务与运行、手动触发、取消运行、查看日志；不能创建、修改、删除、暂停任务 |

- 密钥长度至少 32 字符，启动时校验，不满足直接失败。
- operator 读取任务详情时，`config.env` 的值和敏感 HTTP Header（Authorization、Cookie、token 等）会被替换为 `***`；任务列表不返回 `config`。
- 支持 `TICKD_ADMIN_KEY_FILE` / `TICKD_OPERATOR_KEY_FILE` 从文件读取，适配 Docker Secret。
- 比较使用恒定时间比较，避免时序侧信道。
- 认证失败按 IP 限流并记录审计日志。
- v1 不支持在线创建/轮换密钥，轮换需要更新环境变量并重启。

Web UI 使用独立的用户名/密码登录：

| 配置 | 说明 |
|---|---|
| `TICKD_ADMIN_USERNAME` / `TICKD_ADMIN_PASSWORD` | 管理员用户名和初始/重置密码；用户名默认 `admin` |
| `TICKD_OPERATOR_USERNAME` / `TICKD_OPERATOR_PASSWORD`（可选） | 运维用户名和初始/重置密码；设置密码后才启用，用户名默认 `operator` |

- 密码至少 12 字符、最多 72 字节（bcrypt 上限），启动时校验并哈希。
- 环境变量密码只作为**初始/重置密码**。首次启动时写入 `users` 表并设置 `must_change_password = 1`；用户在 Web UI 改密后，新密码以 bcrypt 哈希保存在 SQLite，后续重启不会用环境变量覆盖。
- 每次启动计算环境密码的 SHA-256 指纹并与 `users.bootstrap_hash` 比较。指纹不同表示管理员主动修改了环境密码，此时重置数据库密码并再次要求登录后改密；这是忘记密码的重置手段。指纹相同则保留用户自己设置的密码。
- 用户名变化但环境密码指纹不变时只更新用户名，不重置密码。
- 未设置某个角色的环境密码时，启动时删除该角色已初始化的凭据，禁用其密码登录；API Key 不受影响。
- 支持 `TICKD_ADMIN_PASSWORD_FILE` / `TICKD_OPERATOR_PASSWORD_FILE` 从文件读取，适配 Docker Secret。
- 对比使用 bcrypt；未知用户名也执行一次 bcrypt 比较，降低用户名枚举的时序差异。
- 登录成功后才签发会话，设置 `HttpOnly` + `SameSite=Strict` Cookie；不把用户名/密码存入 localStorage。
- `must_change_password` 会话只能查询会话、修改密码和退出登录，其他接口返回 `403 password_change_required`。
- 修改密码需要当前密码和 CSRF token，成功后清除强制改密标记、销毁该角色的全部会话并签发新 Cookie；新密码不能与当前密码相同。
- Cookie 认证的写请求必须携带 CSRF token；API Key 直接认证的请求不涉及 CSRF。
- 会话只存内存，进程重启后全部失效；登录失败与 API Key 失败共用按 IP 的认证失败限流。

### 8.3 任务接口

| 方法 | 路径 | 权限 | 说明 |
|---|---|---|---|
| POST | `/tasks` | admin | 创建任务 |
| GET | `/tasks` | admin/operator | 列表，支持 `enabled`、`type`、`group_id`（任务组 ID 或 `none`）、`q`、分页；不返回 `config` |
| GET | `/tasks/grouped` | admin/operator | 按任务组返回全部组元数据与任务摘要（支持 `group_id=<ID>|none`），供 Web UI 分组展示与轮询刷新 |
| GET | `/tasks/{id}` | admin/operator | 任务详情，包含 `config`；operator 的敏感值会脱敏 |
| PATCH | `/tasks/{id}` | admin | 局部更新 |
| DELETE | `/tasks/{id}` | admin | 软删除任务并删除全部运行记录与日志；运行中返回 409 |
| POST | `/tasks/{id}/run` | admin/operator | 手动触发，返回 run_id |
| POST | `/tasks/{id}/pause` | admin | 暂停 |
| POST | `/tasks/{id}/resume` | admin | 恢复 |

创建请求示例：

```json
{
  "name": "backup",
  "description": "每日全量备份",
  "type": "shell",
  "schedule": {
    "kind": "cron",
    "cron": "0 3 * * *",
    "timezone": "Asia/Shanghai"
  },
  "config": {
    "command": "./backup.sh --full",
    "env": {
      "MODE": "full"
    }
  },
  "timeout_seconds": 1800,
  "max_attempts": 3,
  "retry_backoff_seconds": 60,
  "concurrency_policy": "forbid",
  "misfire_policy": "skip",
  "jitter_seconds": 0,
  "idempotent": false,
  "alert_enabled": true,
  "alert_on_success": false
}
```

创建成功返回 `201` 和任务对象，任务对象包含计算后的 `next_run_at`。任务对象（列表与详情）始终返回 `alert_enabled` 与 `alert_on_success`；创建时分别默认为 `true` 和 `false`，`PATCH` 可修改，且只影响之后新建的运行快照。

手动触发成功返回 `202` 和 `{ "run_id": "..." }`，使用当前任务配置快照。`forbid` 且任务正在运行返回 `409 conflict`；队列已满返回 `409 queue_full`。

**任务组字段与接口**

任务对象（列表、详情、创建、更新、暂停/恢复）始终返回 `group_id`（未分组为 `null`）和 `group_name`（未分组为 `""`，由关联 `task_groups` 查询派生，组改名后立即反映）。创建任务 `group_id` 省略、`null` 或空字符串表示未分组；`PATCH /tasks/{id}` 省略表示不变、`null` 或空字符串解除分组、非空值必须指向已存在的组；仅修改分组不重算 `next_run_at`、不跳过排队运行。任务列表 `group_id=<任务组 ID>` 仅返回该组任务，`group_id=none` 仅返回未分组任务，不存在的组 ID 返回空列表，可与 `enabled`、`type`、`q` 和分页组合。

| 方法 | 路径 | 权限 | 说明 |
|---|---|---|---|
| GET | `/task-groups` | admin/operator | 列出全部任务组（按 `created_at ASC, id ASC`），含活跃任务数 `task_count`，不分页 |
| POST | `/task-groups` | admin | 创建任务组，返回 `201` |
| PATCH | `/task-groups/{id}` | admin | 局部更新名称/描述，返回 `200` |
| DELETE | `/task-groups/{id}` | admin | 删除任务组并解除组内任务归属，返回 `204` |

任务组对象字段：`id`、`name`、`description`、`task_count`、`created_at`、`updated_at`。`name` 去除首尾空白后 1~64 个 Unicode 字符、禁止控制字符、全局唯一（重复返回 `409 conflict`）；`description` 去除首尾空白后不超过 4096 字节且禁止 NUL；`PATCH` 未提供字段保持不变，空对象不修改 `updated_at`；组不存在返回 `404 not_found`；operator 写操作返回 `403 forbidden`；请求体严格 JSON 解析（拒绝未知字段），不合法返回 `400 invalid_request`（带字段名）。

### 8.4 运行接口

| 方法 | 路径 | 权限 | 说明 |
|---|---|---|---|
| GET | `/runs` | admin/operator | 全局运行列表，支持 `task_id`、`status`（可逗号多值）、`alert_status`（可逗号多值）、`trigger`、`retry_of_run_id`、`from`、`to`、分页 |
| GET | `/runs/summary` | admin/operator | 运行概览统计（`total`/`running`/`succeeded`/`failed`/`alert_abnormal`/`avg_duration_ms`），按 `task_id`、`trigger`、`from`、`to` 过滤 |
| GET | `/runs/{id}` | admin/operator | 运行详情，含错误摘要和日志元信息 |
| GET | `/runs/{id}/log` | admin/operator | 日志 tail，`tail_lines` 默认 200，最大 5000，返回 `text/plain` |
| POST | `/runs/{id}/cancel` | admin/operator | 取消排队中或运行中的任务 |

运行对象（列表与详情）均包含通知/告警投递汇总状态 `alert_status`（值见 6.3）；运行详情 `GET /runs/{id}` 额外返回按固定顺序（`webhook`、`notify_hub`）排列的 `alert_deliveries`，每项包含 `target`、`status`、`updated_at`，失败时含 `error`（最多 1024 个字符），列表接口不返回明细。无通知/告警事件的运行 `alert_status` 为空字符串，无明细时详情不返回该数组。

运行列表 `status` 与 `alert_status` 支持逗号分隔多值（如 `status=failed,timed_out`、`alert_status=failed,partial,dropped`）；`retry_of_run_id` 返回该运行的下一次重试。`GET /runs/summary` 返回当前任务/触发方式/时间范围下的运行总数、运行中（queued+running）、成功、失败/超时（failed+timed_out）、通知异常（alert_status 为 failed/partial/dropped）和已完成运行平均耗时，不受状态/通知筛选影响。

取消语义：

- `queued`：直接置为 `canceled`。
- `running`：设置 `cancel_requested = 1`，取消执行上下文；最终状态为 `canceled`。
- 已终态：返回 `409 conflict`。
- 取消后不进入重试。

### 8.5 系统接口

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/healthz` | 进程存活，返回 200 |
| GET | `/readyz` | 数据库可读 + 调度器心跳正常 + 迁移完成 |
| GET | `/metrics` | Prometheus 文本格式 |
| GET | `/ui/` | Web 管理界面（v0.2） |
| POST/GET/DELETE | `/api/v1/session` | 浏览器会话（v0.2） |
| POST | `/api/v1/session/password` | 登录后修改密码（首次登录/重置后强制） |
| GET/PUT | `/api/v1/settings/alerts` | 管理员读取/保存 notify-hub 告警设置（见 6.11） |
| GET | `/api/v1/settings/alerts/notify-hub/channels` | 管理员只读查询 notify-hub 当前路由可用渠道及 `min_severity`（见 6.11） |

`/metrics` 需要管理员或运维 API Key；如果绑定公网，必须在反向代理层限制。

### 8.6 Web UI（v0.2 已实现）

Web UI 不改变 v1 的 API 契约，只新增同源会话接口和静态资源路由。

- **同源部署**：UI 静态资源通过 `go:embed` 编进二进制，从 `/ui/` 提供，访问 `/` 重定向到 `/ui/`；API 仍在 `/api/v1`，不启用 CORS，不新增前端容器。
- **页面范围**：任务列表、创建/编辑、详情、暂停/恢复、手动触发；任务组管理与按组筛选；运行概览、快捷视图、多条件筛选、运行详情与日志查看；取消运行；管理员告警设置（notify-hub）；失败任务池与签名操作确认页（见 6.12、8.8）。首版 UI 不提供任务依赖图。
- **会话接口**：
  - `POST /api/v1/session`：用管理员/运维用户名和密码登录，成功返回角色和 CSRF token，并设置 `tickd_session` Cookie。
  - `GET /api/v1/session`：返回当前角色和 CSRF token。
  - `POST /api/v1/session/password`：校验当前密码后设置新密码；首次登录或重置后会强制进入该流程。
  - `DELETE /api/v1/session`：退出登录，服务端销毁会话。
- **Cookie 属性**：`HttpOnly`、`SameSite=Strict`、`Path=/`；HTTPS 下增加 `Secure`。
- **CSRF**：Cookie 认证的所有非 GET 请求必须带 `X-CSRF-Token`；API Key 认证的请求不校验 CSRF。
- **会话生命周期**：256-bit 随机 ID，服务端内存存储；空闲 30 分钟或绝对 12 小时过期；进程重启后全部失效，需要重新登录。改密成功后该角色的其他会话立即失效。
- **凭据处理**：环境变量密码仅用于初始化和重置；用户密码以 bcrypt 哈希保存在 SQLite。浏览器只在登录时提交一次用户名和密码，不写入 localStorage/sessionStorage；CSRF token 只保存在内存；页面不展示解析后的环境变量。忘记密码时通过修改环境变量密码并重启重置，重置后再次强制改密。
- **前端技术栈**：原生 ES2020 + HTML/CSS 单页应用，无框架、无运行时构建链；源码位于 `web/`，通过 `go:embed` 编入二进制。约束同源、嵌入式发布和上述安全属性。
- **权限映射**：管理员登录后可创建、编辑、删除、暂停/恢复任务，管理任务组，并可访问「告警设置」页配置 notify-hub；运维登录后只能查看、手动触发、取消运行和读取日志，界面同时隐藏管理员操作、任务组管理入口与告警设置页。
- **任务组管理与分级展示**：任务页按任务组分级展示，前端每 15 秒通过单次 `GET /tasks/grouped` 刷新全部任务组元数据和当前筛选范围内的任务摘要（不再循环分页请求 `/tasks`，数据未变化时跳过 DOM 重绘，并修复外部 API 创建/改名/删除任务组后分组数据陈旧的问题）；每个任务组标题行显示组名、描述、任务数和折叠开关（可折叠/展开组内任务），空组显示「该任务组暂无任务。」，未分组任务归入末尾「未分组」分组，表格不再重复显示「任务组」列；任务详情 meta 仍显示所属任务组，组改名、任务改分组或删除任务组后分组标题、任务归属和详情同步更新。任务页工具区提供任务组筛选下拉（「全部任务组」/「未分组」/各组名称），筛选状态保存在前端 state，切换后请求 `GET /tasks/grouped?group_id=...` 并只展示所选分组；当前筛选的组被删除后重置为全部任务组并重新加载。管理员任务页显示「任务组管理」按钮，展开/收起管理面板，可创建、编辑（名称/描述）和删除任务组，删除确认提示组内 N 个任务将变为未分组且不会删除任务；删除当前筛选组后刷新分组与任务列表。任务新建/编辑表单新增「任务组」下拉（「未分组」+ 各组，未分组提交 `group_id: null`），编辑时回填当前值。运维角色仍可查看分组和组名、使用筛选，但看不到管理面板与任务编辑写操作。组名/描述通过 `textContent`/`Option` 按纯文本渲染，不拼接 HTML。
- **任务告警开关**：任务表单提供「失败/中断时发送告警」复选框（`#task-alert-enabled`）和「成功时也发送通知」复选框（`#task-alert-on-success`），新建时前者默认选中、后者默认不选中且受总开关控制（总开关关闭时后者置灰），编辑时按任务 `alert_enabled`/`alert_on_success` 回填，提交时随任务请求发送；任务详情 meta 显示「告警: 开启/关闭」与「成功通知: 开启/关闭」。
- **运行通知展示**：运行列表在「状态」列后增加「通知」列，用徽章展示 `alert_status`（空值显示 `—`，其余映射通知语义中文标签与状态色：`disabled` 通知关闭、`unconfigured` 未配置通知、`pending` 发送中、`sent` 已发送、`partial` 部分失败、`failed` 发送失败、`dropped` 队列已满丢弃），徽章 title 显示「通知类型：状态」；运行详情 meta 按运行状态显示「通知类型」（成功通知/失败告警/中断告警）和通知汇总状态，并新增「通知发送情况」区块按目标展示投递状态和失败错误，无明细时显示通知关闭/未配置通知/队列丢弃等说明。切换或加载运行、登出时清空该区块 DOM，避免残留上一运行内容；错误文本不含发送密钥。
- **运行记录页增强**：顶部概览卡片展示当前任务/触发方式/时间范围的总运行、运行中、成功、失败/超时、平均耗时和通知异常数；快捷视图提供全部、运行中、成功、失败/超时、已取消、通知异常（`alert_status=failed,partial,dropped`）并与筛选区联动；筛选区支持任务、状态、通知、触发方式、最近 1 小时/24 小时/7 天/自定义时间范围、每页 20/50/100 条和重置筛选。列表支持整行点击/Enter/Space 打开详情并保留「日志」显式按钮；状态、触发方式、通知状态使用中文标签；任务列显示 Run ID 短哈希（点击复制完整 ID）和失败/超时等运行的截断错误/原因摘要（title 展示完整内容）；操作列提供「再次运行」（按现有手动触发权限对管理员/运维均可见）。运行详情展示任务链接（跳转任务详情）、完整 Run ID 与复制、重试链上一次/下一次跳转、执行结果区块（退出码/HTTP 状态/原因/错误/日志大小/截断）和通知区块；日志工具栏支持关键词搜索高亮及上下匹配、复制、下载、自动换行、tail 行数 200/500/2000/5000 和刷新日志；运行处于 queued/running 或通知 pending 时随 5 秒轮询自动刷新详情和日志，并保持用户滚动位置。自动刷新区显示上次刷新时间并可暂停/继续；无结果时区分空库与筛选无结果并提供清除筛选；首次加载显示加载中。关闭运行详情或登出时清空详情 meta/执行结果/通知明细/日志/搜索/概览和刷新时间，避免残留敏感内容。
- **DAG**：不在 UI 规划内；若后续确认，单独设计工作流模型和页面，不复用任务详情页强行拼装。

### 8.7 签到页面与插件（v0.4.0 已实现）

- 插件目录由 `TICKD_CHECKIN_DIR` 指定，默认 `./checkins`，生产 Compose 使用 `/data/jobs/checkins`。
- 每个插件是宿主机上的一个子目录，包含 `plugin.json` 和入口脚本；运行时不通过 API 上传插件，新增目录后下一次请求自动扫描。
- Web UI 仅管理员显示“签到”页签；签到页按插件展示折叠卡片：默认只显示插件标题和展开箭头，点击标题展开描述、状态/调度/下次运行/最近运行 meta、配置表单以及保存/立即签到/运行记录操作；使用原生 `<details>`/`<summary>` 实现键盘和屏幕阅读器可访问性，支持同时展开多个插件，保存或刷新后保留已展开插件的展开状态，收起时保留未提交的表单值，登出时清空展开状态。插件 manifest 的 `fields` 定义自定义输入，支持 `text`/`password`/`textarea`/`select`/`checkbox`、`options` 与 `default`，按类型渲染原生控件并由后端校验枚举/布尔/必填/默认值；`secret` 字段在 API 和页面中脱敏。
- 保存配置会创建/更新名为 `checkin-<id>` 的 Shell 任务，并通过 `checkin_sites(plugin_id, task_id)` 映射表按任务 ID 关联，任务重命名不会导致签到页失联；生成的签到任务配置不再显式写入 `workdir`，使用任务默认独立工作目录 `<TICKD_WORK_DIR>/tasks/<task-id>`。
- 字段值作为任务环境变量传入插件；保存时发送空字符串或 `***` 表示保留已有密钥。`select` 保存值必须在 `options` 内，`checkbox` 规范化为 `"true"`/`"false"`，非 secret 空值使用 `default`；manifest 的 `options` 仅用于 select，secret/file 字段禁止默认值。
- `file: true` 的敏感字段写入 `TICKD_CHECKIN_DIR/.secrets/<plugin>/` 下以 `<key>.` 为前缀的唯一文件（目录 `0700`、文件 `0600`），任务只拿到 `<KEY>_FILE` 路径；这样 Cookie 等明文不会进入任务配置或运行快照。V2EX、NodeSeek 插件使用该模式。
- 无法解析或校验失败的插件会被跳过，API 返回 `warnings`，不会让整个签到页 500。
- 删除插件目录不会删除已创建的 `checkin-<id>` 任务，需要在任务页面手动暂停或删除；删除任务时会同时删除映射。签到生成的新任务默认未分组；已存在的签到任务重新保存配置时保留当前任务组归属。
- v0.4.1 补充 NodeSeek 签到插件（固定/随机奖励、Cloudflare/风控分类）和 `checkins/PLUGIN_GUIDE.md` 开发规范。
- v0.4.2 根据代码审查加固：签到 secret 改为唯一版本化文件、任务与 mapping 事务化、补 `checkin_sites.task_id` 外键；登录/代理头/SSRF/重定向/调度重试/迁移等修复见 `docs/code-review/`。

### 8.8 失败任务池接口

以下接口和页面已实现，供客户端和 Web UI 使用。

| 方法 | 路径 | 权限 | 说明 |
|---|---|---|---|
| GET | `/api/v1/failure-pool` | admin/operator | 查询失败任务池，默认 `state=open`，支持 `state`（逗号多值）、`task_id`、`group_id`（任务组 ID 或 `none`）、`q`、分页；按 `last_failed_at DESC, id DESC` 排序 |
| POST | `/api/v1/failure-pool/{id}/ignore` | admin/operator | 将当前 `open` 项标记为 `ignored`；重复同状态幂等返回当前项，`resolved` 返回 `409 conflict` |
| POST | `/api/v1/failure-pool/{id}/handle` | admin/operator | 将当前 `open` 项标记为 `handled`；重复同状态幂等返回当前项，`resolved` 返回 `409 conflict` |
| POST | `/api/v1/failure-pool/{id}/restore` | admin/operator | 将 `ignored`/`handled` 项恢复为 `open`；`resolved` 返回 `409 conflict` |
| GET | `/failure-action?token=...` | 无（有效 token） | 显示忽略/已处理确认页，不修改状态 |
| POST | `/failure-action` | 无（有效 token） | 表单字段 `token`，执行 token 绑定的动作并返回结果页 |

失败池对象字段：

| 字段 | 说明 |
|---|---|
| `id` | 池项 ID（UUIDv7） |
| `task_id`、`task_name`、`task_type` | 任务来源；`task_name` 为最近失败时的快照，列表可同时返回当前任务名 |
| `group_id`、`group_name` | 当前任务组归属（查询时派生，未分组为 `null`/空字符串） |
| `latest_run_id` | 最近最终失败运行 ID；运行记录被清理后为 `null` |
| `status` | `failed` 或 `timed_out` |
| `error_summary` | 最近一次最终失败的脱敏错误摘要（最多 512 字符） |
| `failure_count` | 本轮连续最终失败次数 |
| `first_failed_at`、`last_failed_at`、`state_changed_at` | 时间字段，API 输出 RFC3339 UTC |
| `state` | `open` / `ignored` / `handled` / `resolved` |
| `created_at`、`updated_at` | 创建/更新时间 |

- 列表响应为 `{"items":[...],"total":N,"page":1,"page_size":20}`；`state` 支持逗号多值（如 `state=open,ignored`），`q` 按任务名/错误摘要模糊匹配（大小写不敏感，最多 128 字符）。不存在返回 `404 not_found`；`POST` 请求体为空或严格空对象，未知字段返回 `400 invalid_request`。
- 动作接口写入操作审计（`source=web_ui` 或 `api`，`actor` 为 `admin`/`operator`，记录 `client_ip`、`user_agent`、`request_id`）；会话认证写请求必须带 CSRF token。API Key 的 admin/operator 均允许执行动作。
- 确认页/提交页：GET 只渲染确认页（显示任务名、错误摘要、最近失败时间、动作和过期时间），POST 才写入状态。无效、篡改或过期 token 返回 `400 invalid_token` 的纯文本/HTML 错误页；运行已被更新失败替代、任务已删除/已恢复或已经处理时显示友好结果页且不产生错误状态变更。POST 幂等，重复点击安全。
- 每日汇总的日期、跳过/失败状态可通过管理日志查看；v1 不新增对外设置 API，配置通过环境变量完成。后续可补充管理员“发送测试日报”按钮，首版不纳入实现范围。

## 9. 配置项

| 环境变量 | 默认值 | 说明 |
|---|---|---|
| `TICKD_HTTP_ADDR` | `127.0.0.1:8080` | HTTP 监听地址；Compose/Dockerfile 显式设为 `:8080` |
| `TICKD_DB_PATH` | `./data/tickd.db` | SQLite 路径（Compose 使用 `/data/tickd.db`） |
| `TICKD_LOG_DIR` | `./data/logs` | 运行日志目录（Compose 使用 `/data/logs`） |
| `TICKD_WORK_DIR` | `./data/work` | 任务工作目录根；每个 Shell 任务默认使用 `<TICKD_WORK_DIR>/tasks/<task-id>`（Compose 使用 `/data/work`） |
| `TICKD_CHECKIN_DIR` | `./checkins` | 签到插件目录，每个站点一个子目录（Compose 使用 `/data/jobs/checkins`） |
| `TICKD_SECRET_KEY` | 与 `_FILE` 二选一且必填 | 32 字节主密钥（64 位十六进制或标准/base64url/raw base64 编码），用于加密存储 notify-hub 发送密钥；启动后从进程环境清除，不写入数据库、日志或 compose；升级到该功能前必须配置 |
| `TICKD_SECRET_KEY_FILE` | 与 `TICKD_SECRET_KEY` 二选一且必填 | 主密钥文件，推荐 Docker Secret 或 600 权限文件；与数据库备份分开保管，丢失后需重新录入发送密钥 |
| `TICKD_ADMIN_KEY` | 必填 | API 客户端管理员密钥，至少 32 字符 |
| `TICKD_ADMIN_KEY_FILE` | 空 | 管理员 API 密钥文件，二选一；文件必须可被容器 UID 10001 读取 |
| `TICKD_OPERATOR_KEY` | 空 | API 客户端运维密钥 |
| `TICKD_OPERATOR_KEY_FILE` | 空 | 运维 API 密钥文件 |
| `TICKD_ADMIN_USERNAME` | `admin` | Web UI 管理员用户名 |
| `TICKD_ADMIN_PASSWORD` | 空 | Web UI 管理员初始/重置密码，至少 12 字符、最多 72 字节；未设置时禁用管理员密码登录 |
| `TICKD_ADMIN_PASSWORD_FILE` | 空 | 管理员初始/重置密码文件，二选一 |
| `TICKD_OPERATOR_USERNAME` | `operator` | Web UI 运维用户名；仅在设置对应密码时生效 |
| `TICKD_OPERATOR_PASSWORD` | 空 | Web UI 运维初始/重置密码，可选；未设置时禁用运维密码登录 |
| `TICKD_OPERATOR_PASSWORD_FILE` | 空 | 运维初始/重置密码文件，二选一 |
| `TICKD_MAX_WORKERS` | `4` | 全局并发执行数 |
| `TICKD_MAX_QUEUE` | `1000` | 待执行队列上限 |
| `TICKD_DEFAULT_TIMEOUT` | `300s` | 默认单次超时 |
| `TICKD_MAX_TIMEOUT` | `3600s` | 单次超时硬上限 |
| `TICKD_MISFIRE_GRACE` | `60s` | 判定错过的宽限时间 |
| `TICKD_SHUTDOWN_TIMEOUT` | `30s` | 优雅停机总预算（HTTP 排空、等待/取消 worker、等待告警与维护停止） |
| `TICKD_RETENTION_DAYS` | `30` | 运行记录保留天数；`0` 关闭按时间清理，仅按每任务上限清理 |
| `TICKD_MAX_RUNS_PER_TASK` | `1000` | 单任务运行记录上限 |
| `TICKD_LOG_MAX_BYTES` | `10485760` | 单次日志上限（10 MiB） |
| `TICKD_ALERT_WEBHOOK_URL` | 空 | 通用 Webhook 告警地址；notify-hub 在 Web UI/API 的告警设置中配置 |
| `TICKD_ALERT_ALLOW_INSECURE_HTTP` | `false` | 允许非 loopback 的 HTTP 告警目标（通用 Webhook 与 notify-hub）；默认只允许 HTTPS 或 loopback HTTP |
| `TICKD_ALERT_ON_INTERRUPTED` | `true` | `interrupted` 运行是否触发告警 |
| `TICKD_ALERT_WEBHOOK_SECRET` | 空 | 通用 Webhook 告警 HMAC 密钥，至少 16 字符 |
| `TICKD_ALERT_WEBHOOK_SECRET_FILE` | 空 | 通用 Webhook 告警 HMAC 密钥文件，二选一 |
| `TICKD_ALERT_TIMEOUT` | `10s` | 通用 Webhook 告警请求超时；notify-hub 超时在告警设置中配置（默认 25s） |
| `TICKD_PUBLIC_URL` | 空 | 对外公开 Web 访问地址（如 `https://tickd.pfei.online`），用于生成失败任务通知的确认/详情链接；启用每日失败汇总时必填 |
| `TICKD_FAILURE_DIGEST_ENABLED` | `false` | 是否启用失败任务池每日异常汇总；升级默认关闭，部署时显式开启 |
| `TICKD_FAILURE_DIGEST_TIME` | `09:00` | 每日异常汇总发送时间，24 小时制 `HH:MM` |
| `TICKD_FAILURE_DIGEST_TIMEZONE` | `Asia/Shanghai` | 每日异常汇总调度时区，合法 IANA 时区名 |
| `TICKD_RATE_LIMIT_RPS` | `20` | 每个客户端 IP 的请求速率 |
| `TICKD_RATE_LIMIT_BURST` | `40` | 限流突发容量 |
| `TICKD_AUTH_FAILURE_LIMIT` | `10` | 每 IP 每分钟认证失败上限，0 关闭 |
| `TICKD_HTTP_ALLOWED_HOSTS` | 空 | HTTP 任务域名白名单，逗号分隔；`.example.com` 匹配子域名 |
| `TICKD_TRUSTED_PROXIES` | 空 | 可信反向代理 CIDR，逗号分隔；部署在反代后面时必须配置，否则 `ClientIP` 会变成代理 IP，`X-Forwarded-Proto` 也不会被信任 |
| `TICKD_LOG_LEVEL` | `info` | `debug/info/warn/error` |
| `TICKD_LOG_FORMAT` | `text` | `json/text`；Compose 默认 JSON |
| `TZ` | `UTC` | 容器默认时区，任务仍按自身时区计算 |

启动时做完整配置校验，任何非法值直接失败，避免带病运行。notify-hub 基础地址、超时和发送密钥不使用环境变量配置，而是保存在 `alert_settings` 表中，通过管理员设置 API/Web UI 修改；启动时同时校验已有发送密钥密文，主密钥缺失、非法或无法解密密文都会导致启动失败。失败任务每日汇总默认关闭，不影响现有部署升级；启用时校验 `TICKD_PUBLIC_URL` 必须为合法绝对地址、`TICKD_FAILURE_DIGEST_TIME` 为合法 `HH:MM`、`TICKD_FAILURE_DIGEST_TIMEZONE` 可加载，非法配置启动失败。

## 10. 安全设计

### 10.1 威胁模型

系统的主要风险不是调度逻辑，而是**能创建或触发 Shell 任务的人可以在容器内执行任意命令**。

| 威胁 | 缓解 |
|---|---|
| API 暴露公网被扫描 | 默认只绑定 `127.0.0.1`，前置 TLS 反向代理；强密钥 |
| 管理员密钥/密码泄露 | 支持文件挂载 Docker Secret；密码用 bcrypt 哈希；审计所有写操作；限制容器权限 |
| 运维密钥泄露 | 只能触发/取消/查看和按组筛选，不能改任务或创建/修改/删除任务组；可单独轮换 |
| HTTP 任务被用于 SSRF | 默认拒绝私网/回环/链路本地地址，DNS 解析和重定向均检查 |
| 任务读取宿主机敏感文件 | 容器只挂载 `/data`，只读根文件系统；不挂载 Docker socket |
| 日志泄露敏感信息 | 日志权限受密钥控制；文档明确提示不要在命令中硬编码密钥 |
| 失败任务通知中的一键链接泄露或被预取 | 任意人可忽略/处理任务或误触发 | HMAC 能力 token 仅绑定单条失败池记录/失败运行/动作并 30 天过期；GET 只显示确认页、POST 才修改；作用域仅限忽略/已处理；不记录 token；确认页 no-store/no-referrer + 按 IP 限流 |
| 恶意 cron 表达式消耗 CPU | 解析失败拒绝；调度回溯有迭代上限；每 tick 限制批量 |
| 磁盘被日志写满 | 单次日志上限 + 保留策略 + 磁盘监控 |

### 10.2 密钥与敏感配置

- 任务配置中的环境变量值支持 `${ENV:NAME}` 引用，运行时从进程环境解析；HTTP 日志和错误信息只保留 scheme + host，path/query 会脱敏，解析后的值不写数据库、不写日志。
- Shell 命令和 HTTP Header 中同样支持 `${ENV:NAME}`；Shell 命令中的引用会被转换为安全的 shell 变量引用，不会把值直接插入命令源码。敏感值应放在 `config.env` 中并通过安全引用使用。
- 管理员密钥、Web UI 初始/重置密码和告警加密主密钥默认通过 `.env`（权限 0600）注入；也支持 `TICKD_ADMIN_KEY_FILE`、`TICKD_ADMIN_PASSWORD_FILE` / Docker Secret。Web UI 密码在启动时用 bcrypt 哈希，配置结构中不保留明文；用户设置的新密码哈希保存在 SQLite。告警 HMAC 密钥和告警加密主密钥支持文件（`TICKD_ALERT_WEBHOOK_SECRET_FILE`、`TICKD_SECRET_KEY_FILE`）。
- 进程启动后会清除密钥和密码环境变量（含 `TICKD_SECRET_KEY` / `TICKD_SECRET_KEY_FILE`），Shell 子进程过滤 `TICKD_*` 环境变量并拒绝 `${ENV:TICKD_*}`；服务进程设置 `PR_SET_DUMPABLE=0`，降低同 UID 子进程读取 `/proc/1/environ` 的风险。Docker inspect 仍可能保留容器创建时的环境变量，宿主机管理员应视为可信边界；真正的高隔离部署应把 Shell 执行器放到独立 UID/PID namespace 或独立容器。
- notify-hub 发送密钥使用 `TICKD_SECRET_KEY` / `TICKD_SECRET_KEY_FILE` 提供的 32 字节主密钥以 AES-256-GCM 加密存储：随机 12 字节 nonce，密文格式为 `enc:v1:<base64url(nonce||ciphertext)>`，`enc:v1:` 作为 AAD 绑定格式版本。主密钥与环境变量/文件二选一注入，不写入数据库、日志或 `compose.yaml`；数据库中的 `alert_settings.notify_hub_send_key` 只允许空字符串或合法 `enc:v1:` 密文，出现明文或无法用当前主密钥解密的密文时启动失败且不覆盖数据库。丢失主密钥后加密的发送密钥不可恢复，需要在界面重新录入。
- SQLite DSN 启用 `PRAGMA secure_delete(1)`，数据库及 WAL/SHM 文件权限保持 `0600`。告警设置 API 永不返回真实发送密钥：已配置时 `send_key` 固定返回 `***`，未配置时返回空字符串 `""`；更新时省略、空字符串或 `***` 均保留已有密钥。审计日志不记录发送密钥、URL 查询串或配置内容。notify-hub 基础地址不允许 userinfo/query/fragment，非 loopback HTTP 必须显式设置 `TICKD_ALERT_ALLOW_INSECURE_HTTP=true`。
- HTTP 重定向默认拒绝跨 host 和 HTTPS→HTTP；Webhook 与 notify-hub 默认不跟随重定向。
- `X-Forwarded-Proto` 只有在配置了 `TICKD_TRUSTED_PROXIES` 时才用于判断 HTTPS（Secure Cookie）；否则视为普通请求，避免直接客户端伪造该头。
- 失败任务一键链接 token 使用 `TICKD_SECRET_KEY` 经域隔离标签派生的 HMAC-SHA256 密钥签名，载荷包含版本、动作、`pool_id`、`task_id`、失败运行 `run_id` 和过期时间（30 天）；验证使用恒定时间比较。token 只授予单条异常记录的忽略/已处理能力，不包含读取任务、日志或其他管理权限；查询串中的 token 不写入访问日志、应用日志或审计日志。

### 10.3 容器加固

- 非 root 用户运行（UID/GID 固定）。
- `no-new-privileges: true`
- `cap_drop: [ALL]`
- `read_only: true`，仅 `/data` 卷和 `/tmp` tmpfs 可写
- 不挂载 Docker socket，不使用 `privileged`
- 设置 `HOME=/tmp`，避免工具尝试写用户目录
- `init: true`、`pids_limit`、内存/CPU 限制和 Docker 日志轮转在 Compose 中默认开启
- 生产环境建议把执行器放到独立 UID/容器，避免 Shell 任务读取 tickd 的配置和数据库

### 10.4 API 防护

- 请求体 1 MiB 上限。
- 每客户端 IP 令牌桶限流，认证失败、403 和 401 也受限。
- 认证失败按 IP 限流并记录审计日志；operator 成功请求不会重置 admin 失败计数。
- 只接受 JSON，拒绝未知字段。
- 关闭 CORS；Web UI 与 API 同源部署，不开启跨域。
- Web UI 启用 CSP、`X-Frame-Options: DENY`、`X-Content-Type-Options: nosniff`；Cookie 使用 `HttpOnly` + `SameSite=Strict`，HTTPS 下加 `Secure`；Cookie 认证的写请求校验 CSRF token。
- 登录接口受 API 限流和认证失败限流保护，避免密码或 API Key 爆破；日志内容按纯文本渲染，禁止插入 HTML。
- `/metrics` 需要管理员或运维 API Key；HTTP method label 归一化，未匹配路由不进入指标，避免基数膨胀。
- 所有请求通过访问日志记录：时间、`request_id`、密钥角色、客户端 IP、方法、路径、状态码；任务创建/更新等操作的 `task_id` 另见应用日志。
- 失败任务确认页和结果页为最小服务端 HTML：转义任务名/错误摘要，不加载外部资源、不执行脚本，设置 `Cache-Control: no-store`、`Referrer-Policy: no-referrer`、`X-Content-Type-Options: nosniff`、`X-Frame-Options: DENY` 和严格 CSP；确认/提交接口按 IP 限流，错误不泄露任务或用户是否存在。

## 11. 可观测性

### 11.1 指标

| 指标 | 类型 | 说明 |
|---|---|---|
| `tickd_tasks_total{enabled}` | gauge | 任务数量 |
| `tickd_runs_total{status,type}` | counter | 运行结果计数 |
| `tickd_run_duration_seconds{type}` | histogram | 执行耗时 |
| `tickd_queue_depth` | gauge | 当前 queued 数 |
| `tickd_running` | gauge | 当前 running 数 |
| `tickd_scheduler_lag_seconds` | gauge | 到期任务的实际延迟 |
| `tickd_scheduler_ticks_total` | counter | 调度 tick 次数 |
| `tickd_worker_busy` | gauge | 忙碌 worker 数 |
| `tickd_alert_deliveries_total{target,result}` | counter | 告警投递结果；`target` 为 `webhook` / `notify_hub`，`result` 为 `success` / `failed` / `dropped` |
| `tickd_http_requests_total{method,path,status}` | counter | API 请求量 |
| `tickd_purged_runs_total` | counter | 历史清理删除的终态运行数 |
| `tickd_failure_pool_open` | gauge | 当前 `state=open` 的失败任务数 |
| `tickd_failure_pool_actions_total{action,source}` | counter | 失败池操作次数；`action` 为 `ignored`/`handled`/`restored`/`auto_resolved`/`reopened`，`source` 为 `digest_link`/`web_ui`/`api`/`system` |
| `tickd_failure_digest_total{result}` | counter | 每日失败汇总结果；`result` 为 `sent`/`failed`/`skipped`/`unconfigured` |

### 11.2 日志

结构化 JSON，字段包括：

- `time`、`level`、`msg`
- `request_id`
- `task_id`、`run_id`
- `trigger`、`attempt`
- `duration_ms`、`status`
- `error`

日志不记录 API Key、Web UI 密码、解析后的环境变量和 HTTP Authorization Header。
- 失败池操作日志记录 `task_id`、`run_id`、`action`、`source`、`actor`、`request_id`，不记录 token 或完整确认链接。
- 每日汇总日志记录 `digest_date`、`task_count`、结果和脱敏错误摘要，不记录发送密钥、完整通知内容或确认链接 token。

### 11.3 健康检查

- `/healthz`：进程存活即可，不检查依赖。
- `/readyz`：DB 可读、迁移完成、调度器最近一次 tick 在 5 秒内、非停机状态。
- 启动失败、迁移失败、文件锁被占用时进程退出，由 Compose 重启策略处理。

## 12. 部署方案

### 12.1 镜像

- 多阶段构建：Go builder + 运行时镜像。
- 运行时包含：`bash`、`ca-certificates`、`tzdata`、`wget`（健康检查）、`python3`、`git`（用于 Python/脚本类任务）。
- 基础镜像固定具体版本，不省略 tag。
- 应用以非 root 用户运行，`/data` 在镜像内预创建并设置属主。
- 版本号通过构建参数写入二进制，启动日志可显示。
- v0.2 起 Web UI 静态资源嵌入二进制，由同一容器同源提供；不新增前端容器，也不依赖外部 CDN。
- GitHub Actions 采用 tag 驱动发布：默认分支推送和 PR 只运行 `test` + `ui-e2e` CI 校验，不发布 `:main` 开发镜像；推送稳定版 annotated tag `vX.Y.Z` 触发 `release` workflow，校验 tag 存在且为 annotated tag、tag 提交属于默认分支、仓库版本声明一致（`scripts/check_release_version.py`），并等待该提交默认分支 `ci.yml` 的 `test`/`ui-e2e` 全部成功（最长 30 分钟）后，幂等确保非 draft、非 prerelease 的 GitHub Release 存在，再以 tag ref 调用组织 reusable workflow 发布 `ghcr.io/fei-ai-hub/tickd:vX.Y.Z` 和 `latest` 多架构镜像并校验 Public 可见性；仅校验 tag 存在或手动创建 Release 不发布镜像。已有 Release 保留原 notes/元数据，默认 notes 由 `scripts/generate_release_notes.py` 生成。`main` 分支连续推送和 PR 更新会通过 concurrency 取消旧运行，避免重复消耗 Actions。发布使用 `GITHUB_TOKEN` 和 `packages: write`，不依赖额外仓库密钥。

### 12.2 Compose 示例

生产 `compose.yaml` 只引用 GHCR 固定镜像，不包含 `build:` 段；本地开发通过 `compose.dev.yaml` 覆盖并构建。部署节点只执行 `docker compose pull`，拉取失败时直接报错停止，禁止源码构建。

```yaml
services:
  tickd:
    image: ghcr.io/fei-ai-hub/tickd:v0.15.0
    container_name: tickd
    restart: unless-stopped
    init: true
    pids_limit: 512
    mem_limit: "1g"
    cpus: "2.0"
    logging:
      driver: json-file
      options:
        max-size: "10m"
        max-file: "3"
    ports:
      # 默认只绑定本机；局域网访问可设置 TICKD_BIND_ADDR，公网访问请加 TLS 反向代理。
      - "${TICKD_BIND_ADDR:-127.0.0.1}:${TICKD_PORT:-8080}:8080"
    environment:
      TICKD_HTTP_ADDR: ":8080"
      TICKD_DB_PATH: "/data/tickd.db"
      TICKD_LOG_DIR: "/data/logs"
      TICKD_WORK_DIR: "/data/work"
      TICKD_CHECKIN_DIR: "/data/jobs/checkins"
      TICKD_SECRET_KEY: "${TICKD_SECRET_KEY:-}"
      TICKD_SECRET_KEY_FILE: "${TICKD_SECRET_KEY_FILE:-}"
      TICKD_ADMIN_KEY: "${TICKD_ADMIN_KEY:?TICKD_ADMIN_KEY must be set in .env}"
      TICKD_OPERATOR_KEY: "${TICKD_OPERATOR_KEY:-}"
      TICKD_ADMIN_USERNAME: "${TICKD_ADMIN_USERNAME:-admin}"
      TICKD_ADMIN_PASSWORD: "${TICKD_ADMIN_PASSWORD:-}"
      TICKD_OPERATOR_USERNAME: "${TICKD_OPERATOR_USERNAME:-}"
      TICKD_OPERATOR_PASSWORD: "${TICKD_OPERATOR_PASSWORD:-}"
      TICKD_MAX_WORKERS: "${TICKD_MAX_WORKERS:-4}"
      TICKD_SHUTDOWN_TIMEOUT: "30s"
      TICKD_RETENTION_DAYS: "${TICKD_RETENTION_DAYS:-30}"
      TICKD_ALERT_WEBHOOK_URL: "${TICKD_ALERT_WEBHOOK_URL:-}"
      TICKD_ALERT_WEBHOOK_SECRET: "${TICKD_ALERT_WEBHOOK_SECRET:-}"
      TICKD_PUBLIC_URL: "${TICKD_PUBLIC_URL:-}"
      TICKD_FAILURE_DIGEST_ENABLED: "${TICKD_FAILURE_DIGEST_ENABLED:-false}"
      TICKD_FAILURE_DIGEST_TIME: "${TICKD_FAILURE_DIGEST_TIME:-09:00}"
      TICKD_FAILURE_DIGEST_TIMEZONE: "${TICKD_FAILURE_DIGEST_TIMEZONE:-Asia/Shanghai}"
      TZ: "${TZ:-Asia/Shanghai}"
    volumes:
      - "${TICKD_DATA_DIR:-./data}:/data"
    read_only: true
    tmpfs:
      - /tmp:size=64m
    security_opt:
      - no-new-privileges:true
    cap_drop:
      - ALL
    # 必须大于 TICKD_SHUTDOWN_TIMEOUT 并留出余量，避免 Docker 在标记 interrupted 或关闭数据库前发送 SIGKILL。
    stop_grace_period: 40s
    healthcheck:
      test: ["CMD", "wget", "-qO-", "http://127.0.0.1:8080/readyz"]
      interval: 30s
      timeout: 3s
      retries: 3
      start_period: 5s
```

### 12.3 数据目录布局

容器内 `/data` 为持久化 bind mount，默认挂载宿主机 `<data>/`：

| 路径 | 作用 |
| --- | --- |
| `/data/tickd.db`、`tickd.db-wal`、`tickd.db-shm`、`tickd.db.lock` | SQLite 数据库、WAL/SHM 文件和单实例文件锁，由 tickd 自动维护 |
| `/data/logs/YYYY/MM/DD/<run-id>.log` | 运行日志，受 `TICKD_RETENTION_DAYS` / `TICKD_MAX_RUNS_PER_TASK` 清理；任务删除同步删除 |
| `/data/work/` | `TICKD_WORK_DIR` 根目录；Shell 任务默认使用 `/data/work/tasks/<task-id>/`，自动目录随任务删除清理，显式自定义子目录保留 |
| `/data/jobs/` | 部署方维护的任务脚本、源码、配置和状态（签到插件及 secret、任务源码仓库、任务 env/state 等绝对路径数据）；tickd 不自动管理，删除任务不删除，可能含敏感凭据 |
| `/data/backups/` | 可选的人工升级前数据库快照目录；tickd 不读写/清理，不能替代外部备份 |

所有 `/data` 目录都在同一挂载内，Shell 任务共享容器 UID 10001；不要把无关高敏感凭据放入任务可读目录。

### 12.4 运维要点

- 备份：停止写入或使用 SQLite 在线备份 API；至少定期备份 `/data/tickd.db`。主密钥必须与数据库备份分开保管。
- 失败任务池：池状态、操作审计和每日汇总记录保存在 SQLite，随数据库一起备份；`TICKD_SECRET_KEY` 变化或丢失会使未执行的签名操作链接失效，需要从 Web UI 重新处理。`TICKD_FAILURE_DIGEST_ENABLED` 默认关闭，启用前需配置 `TICKD_PUBLIC_URL` 和 notify-hub 发送密钥。
- 升级：先看迁移是否向后兼容，滚动升级不适用于单实例，直接停机升级。升级到支持 notify-hub 告警的版本前，先在环境变量或密钥文件中配置 `TICKD_SECRET_KEY` / `TICKD_SECRET_KEY_FILE`，并同步更新对应 `compose.yaml` 映射；缺失或非法主密钥会导致启动失败。主密钥丢失后需在界面重新录入 notify-hub 发送密钥。
- 磁盘：监控 `/data` 使用率；日志上限和保留策略是兜底，不是无限容量。
- 时钟：宿主机必须开启 NTP；时钟大幅回拨会影响调度，需要人工检查 `next_run_at`。
- 镜像：Shell 任务依赖的工具需要自定义镜像；默认镜像只包含基础工具，不承诺完整发行版环境。
- 存储：数据目录必须放在本地文件系统，不要使用 NFS/SMB 等网络卷，否则文件锁和 SQLite WAL 不可靠。

## 13. 代码组织（实现阶段）

```text
tickd/
├── cmd/tickd/              # 程序入口
├── internal/
│   ├── httpapi/            # 路由、中间件、处理器、浏览器会话与告警设置 API
│   ├── alert/              # Webhook 与 notify-hub 告警投递
│   ├── auth/               # Web UI 凭据、初始/重置密码与密码策略
│   ├── clock/              # 可注入时钟，便于测试
│   ├── config/             # 环境变量配置与校验
│   ├── executor/           # shell / http 执行器
│   ├── instance/           # 单实例文件锁
│   ├── metrics/            # Prometheus 指标
│   ├── model/              # 领域模型与状态常量
│   ├── scheduler/          # 调度与派发
│   ├── secure/             # AES-256-GCM 加解密与 enc:v1: 密文格式
│   ├── service/            # 任务/运行/任务组业务逻辑与告警设置校验/更新
│   ├── session/            # 浏览器会话存储（v0.2）
│   └── store/              # SQLite 存储与迁移（含任务组、加密告警设置）
├── web/                    # Web UI 源码与 go:embed 入口（含管理员告警设置页）
├── checkins/               # 网站每日签到脚本（v2ex 等，由 tickd 调度）
├── docs/
│   ├── design.md           # 本文件
│   └── api.md              # 实现后补
├── scripts/e2e_test.py     # API/部署端到端测试
├── scripts/ui_test.mjs     # Playwright Web UI 端到端测试
├── compose.yaml
├── Dockerfile
├── .env.example
└── go.mod
```

所有外部依赖通过接口注入（Clock、Executor、Alert Sender），核心调度逻辑不直接依赖系统时间或网络。

## 14. 测试策略

### 14.1 单元测试

- cron 下次时间计算：跨天、跨月、闰年、时区、夏令时。
- interval 漂移与错过周期合并。
- misfire 的 `skip` / `run_once` 行为。
- 状态机非法流转拒绝。
- 重试次数、退避、抖动范围。
- Shell 超时、进程组终止、退出码解析。
- HTTP 期望状态码、重试分类、响应体截断。
- SSRF 地址判定、重定向检查、DNS rebinding 防护。
- 日志截断、tail 行数限制。
- API 鉴权、权限矩阵、参数校验、错误码。
- 浏览器会话、Cookie 属性、CSRF 校验、登录限流（v0.2）。
- AES-256-GCM 加解密、随机 nonce、篡改/错误密钥/格式校验；主密钥 hex/base64/文件解析与启动校验。
- 告警设置校验、发送密钥保留/替换、数据库仅保存 `enc:v1:` 密文、启动拒绝明文或错误主密钥密文。
- notify-hub 请求映射（不含 `channels`）、`success`/`skipped` 响应判定、路由错误码脱敏、`Retry-After`、幂等键、与 Webhook 独立投递及运行时启停。
- 任务告警开关（`alert_enabled` 默认 `true`、`alert_on_success` 默认 `false`）、任务快照开关、成功/失败/中断通知触发条件、运行告警汇总状态与逐目标投递结果。
- 任务组名称/描述校验、唯一冲突、任务分组与 `group_id` 部分更新语义、删除任务组仅解除归属与按组/未分组筛选。
- 失败任务池：最终 `failed`/`timed_out` 入池、重试排队中不入池、`interrupted`/取消/跳过不入池、连续最终失败计数、`ignored` 持续忽略到成功、`handled` 后新失败重开、成功自动恢复、软删除清理、运行清理后快照保留；每日汇总时区/DST、空池跳过、当天一次与重启幂等、`unconfigured`/失败状态、超过 20 项截断；操作 token 签名/篡改/过期/运行不匹配/幂等和确认页转义。

### 14.2 集成测试

- 临时 SQLite + 真实迁移，启动 Scheduler/Dispatcher，使用可注入时钟手动推进时间。
- 并发触发同一任务，验证 `forbid` 只执行一次、另一次记为 `skipped`。
- 模拟崩溃：预置 `running` 记录，重启后验证变为 `interrupted`。
- 优雅停机：运行长任务，触发停机，验证进程被终止并落库。
- 清理任务：构造过期运行和日志，验证删除顺序与幂等性。
- Webhook：使用 `httptest` 验证签名、重试和超时。
- 失败任务池：`FinishRunWithRetry` 事务内验证最终失败入池、排队重试不入池、成功自动恢复；重启后同一天不重复推送、`sending` 记录补发复用幂等键；mock notify-hub 验证日报请求、幂等键、重试和脱敏错误；停机预算下等待日报调度器退出。

### 14.3 端到端测试

`scripts/e2e_test.py` 使用 Docker Compose 启动服务：

1. 创建每分钟 cron 的 Shell 任务，等待执行并校验运行记录和日志。
2. 创建 HTTP 任务，用 mock server 校验成功和失败路径。
3. 手动触发、取消、暂停/恢复。
4. 错误密钥、限流、非法参数。
5. 重启容器，验证历史保留和 `queued` 恢复。
6. v0.2：`scripts/ui_test.mjs` 使用 Playwright 覆盖登录、任务创建、手动触发、日志查看；验证 Cookie 认证的写请求缺少 CSRF 时被拒绝。
7. 任务组：`scripts/ui_test.mjs` 覆盖管理员创建任务组、空分组占位、给任务分组、任务页按任务组分级展示与折叠/展开、`/tasks/grouped` 单次刷新与外部 API 新建分组后的轮询同步、按组/未分组筛选、任务组改名同步分组标题和详情、删除任务组后任务保留并归入未分组分组，以及运维可查看分组和组名、使用筛选但不可管理或编辑任务。
8. 失败任务池：`scripts/ui_test.mjs` 覆盖失败池页面展示与忽略/已处理/恢复操作、管理员和运维权限、`?view=failures` 深链和登出清理；Go HTTP 测试覆盖确认页 GET 不修改状态、POST 幂等、过期/篡改/旧运行/已恢复/已删除 token 与 HTML 转义；`internal/failurepool` 测试覆盖每日汇总 mock notify-hub 请求、链接、幂等、重试和脱敏错误。

### 14.4 质量门禁

- `gofmt -l` 无输出
- `go vet ./...`
- `go test -race ./...`
- `govulncheck ./...`
- E2E 通过
- 容器以非 root 运行，Compose 配置校验通过

## 15. 里程碑

| 阶段 | 内容 | 验收标准 |
|---|---|---|
| M1 可用骨架 | 项目骨架、配置、迁移、任务 CRUD、API Key 鉴权、cron/interval/once 调度、Shell/HTTP 执行器、手动触发、运行记录与日志、Compose | 能创建并稳定运行 Shell 和 HTTP 任务，能查询运行与日志 |
| M2 v0.1 完整 | 超时、重试、misfire、并发策略、取消、崩溃恢复、优雅停机、历史清理、Webhook 告警、限流、指标、API 文档、E2E | 通过全部测试用例；kill -9 后重启状态正确；超时能清理子进程 |
| M3 v0.2 增强 | Web UI（任务管理、运行记录、日志查看、手动触发/取消/暂停恢复）、任务导入导出、密钥管理改进、私有 CA、更多执行器（按需求） | UI 可完成任务管理、运行查看和日志查看；同源会话、CSRF 和登录限流测试通过 |
| M4 失败任务池（已实现，待发布） | 失败池状态机（终态同事务更新）、每日 notify-hub 汇总、签名一键操作确认页、失败任务池 Web UI、迁移 `012_failure_pool.sql`、配置与安全加固、测试和文档 | 最终失败入池/成功自动恢复/忽略与已处理语义正确；空池不推送；同日最多一次且重启不重复；通知链接可确认操作，篡改/过期/旧运行链接被拒绝；管理员与运维可按权限操作 |

v0.1 已实现 M1 + M2；v0.2 已实现 M3 中的 Web UI 部分（任务管理、运行记录、日志查看、手动触发/取消/暂停恢复、同源会话与 CSRF）。任务导入导出、密钥管理改进、私有 CA 和更多执行器仍待按需求推进。DAG 暂定，不排期。DAG 如果后续确认，单独设计 `workflows` / `workflow_runs` 模型和迁移，不复用 `tasks` / `task_runs` 的语义。

## 16. 风险与权衡

| 风险 | 影响 | 缓解 |
|---|---|---|
| API 被攻破导致任意命令执行 | 容器内完全失守 | 只绑内网、TLS、强密钥、容器加固、最小挂载 |
| SQLite 写锁竞争 | API 和调度延迟 | 短事务、WAL、busy timeout、单写者模型 |
| 长时间停机后集中补跑 | 资源被打满 | 只补最近一次、回溯上限、队列上限、jitter |
| 进程组仍有逃逸子进程 | 残留进程 | 进程组信号、容器 PID 命名空间、停机宽限后 SIGKILL |
| 日志占满磁盘 | 服务不可用 | 单文件上限、保留策略、磁盘监控 |
| 崩溃后无法判断是否执行 | 业务重复或漏执行 | 默认不重跑、幂等标记、人工重跑接口 |
| 时区/DST 计算错误 | 任务在错误时间执行 | 统一 UTC 存储、任务时区、DST 单元测试 |
| Webhook 接收方不可用 | 告警丢失 | 有限重试、告警队列上限、指标告警 |
| 升级前的历史/在途运行快照缺少 `alert_enabled` 或 `alert_on_success` | 旧运行告警行为改变 | `RunSnapshot.AlertEnabled *bool` 缺失按 `true` 处理；`RunSnapshot.AlertOnSuccess *bool` 缺失按 `false` 处理，保持原有行为并默认不发送成功通知 |
| 异步告警回调到达时任务/运行已被删除 | 外键错误或产生孤儿明细 | `RecordRunAlertOutcome` 先确认运行仍存在，不存在直接成功忽略；明细随运行外键级联删除 |
| 目标错误文本过长或包含敏感信息 | 数据库膨胀或泄露 | 结果错误不包含发送密钥、请求体或完整响应体，写库前按 rune 截断到最多 1024 字符 |
| 任务开启告警但没有启用目标 | 用户误以为已发送 | 触发时记录 `unconfigured` 且不入队，UI 显示「未配置告警」 |
| 失败池依赖运行记录保留策略 | 长期异常任务在清理后消失或详情失效 | 独立 `failure_pool` 保存快照与状态，`latest_run_id` 允许置空；操作不依赖历史运行仍存在 |
| 每日汇总重复或漏发 | 重复打扰或当天未提醒 | `digest_date` 唯一记录 + 日期幂等键；当天补检一次；遗留 `sending` 启动仅在当天复用幂等键补发 |
| 一键操作链接被预取、误点或泄露 | 错误忽略/处理任务 | 绑定 `run_id` + 动作的 30 天 HMAC token；GET 只确认、POST 才修改；仅授予单条记录操作权；审计和限流 |
| 升级时历史失败被意外推送 | 上线首日出现大量历史通知 | 默认关闭日报；不回填历史失败，只记录迁移后的终态事务 |

## 17. 后续待确认

1. **项目名**：`tickd` 是否可用，还是换一个名字。
2. **技术栈**：v0.1 已采用 Go 1.27 + Gin + SQLite；如后续换栈需单独评估。
3. **调度精度**：cron 采用标准 5 字段（分钟级）是否满足；秒级需求是否只用 interval。
4. **告警契约**：通用 Webhook + HMAC 保持兼容；已实现可选的 notify-hub 原生集成（管理员在 Web UI/API 配置，发送密钥加密存库），不再作为待确认项。
5. **保留策略**：30 天 / 单任务 1000 条 / 单次日志 10 MiB 是否合适。
6. **后续范围**：Web UI 已纳入 v0.2；DAG 暂定不排期。如果 DAG 要做，是否接受单独的 `workflows` / `workflow_runs` 模型，而不是改造现有任务表？
7. **Web UI 技术栈**：已选择原生 ES2020 + HTML/CSS，零框架、零构建链，源码在 `web/` 并通过 `go:embed` 发布。

v0.1 已按本设计实现；v0.2 已实现 Web UI；v0.3.0 已实现 Web UI 首次登录强制改密/密码重置，并在镜像中内置 Python 3 和 git；v0.4.0 已实现插件化签到页面、签到任务映射和敏感输入 secret 文件；v0.4.1 补充 NodeSeek 签到插件和插件开发规范；v0.4.2 完成代码审查修复与安全加固；v0.5.0 完成可选的 notify-hub 告警设置、主密钥加密发送密钥与多目标告警投递；v0.6.0 增加任务级告警开关、运行告警汇总状态与逐目标投递明细，并实现删除任务时同步删除运行记录与日志；v0.6.1 修复为仅在重试耗尽后的最终终态发送告警，中断恢复排入自动重试时延迟告警，并发重叠时延后执行排队重试以避免丢失告警；v0.7.0 新增告警设置渠道自动加载与多选下拉框（后端代理 notify-hub 可用渠道接口，保留不可用的已保存渠道并保持发送密钥不出后端）；v0.8.0 将 Shell 任务默认工作目录隔离为 `<TICKD_WORK_DIR>/tasks/<task-id>`，兼容旧根目录 `workdir`，删除任务清理自动工作目录并保留显式自定义目录；v0.9.0 为签到插件增加 `select`/`checkbox` 类型、`options` 和 `default` 支持，NodeSeek 随机奖励改为下拉选择；v0.10.0 实现任务组（纯分组管理）：独立 `task_groups` 表与 `tasks.group_id` 单组归属、管理员任务组 CRUD、任务列表按组/未分组筛选及 Web UI 管理；v0.11.0 适配 notify-hub v0.12 任务路由接口：移除 tickd 渠道配置，告警请求不再提交 `channels`，接受 `skipped` 响应并保留路由错误码，告警设置页改为只读展示当前路由可用渠道及 `min_severity`；v0.12.0 新增任务级「成功时也发送通知」开关：`alert_on_success` 默认关闭，成功终态可发送 `run_succeeded` 通知（notify-hub 使用 `info` 级别），并受 `alert_enabled` 总开关控制。失败任务池与每日异常汇总已实现（见 6.12、7、8.8、9、10、11、14、15、16），待随下一版本发布；不改变当前 v0.14.0 版本声明。以上其余条目为后续版本或运维决策的待确认项。
