# tickd

单机自托管的定时任务执行系统。通过 API 管理 Shell / HTTP 任务，支持 cron、固定间隔和一次性调度，记录每次运行的日志和结果，失败时可通过通用 Webhook 或经 Web 管理界面配置的 notify-hub 告警。

当前版本：`0.15.1`（内置同源 Web 管理界面；DAG 暂不排期）。

## 特性

- 任务类型：Shell 命令、HTTP 请求
- 任务组（纯分组管理）：管理员创建/改名/删除任务组并将任务归属到单个组，任务页按任务组分级展示（可折叠分组）并支持按组或未分组筛选；组内任务调度、执行、告警等完全独立，删除任务组仅解除归属不删除任务
- 镜像内置 Python 3 和 git，可直接调度 Python 脚本和需要拉取仓库的任务
- `checkins/` 目录附带可由 tickd 调度的网站每日签到脚本（V2EX、NodeSeek）
- 内置同源 Web 管理界面：任务创建/编辑/暂停/触发、任务组管理与按任务组分级展示/筛选、签到插件折叠展示与配置、运行概览与快捷视图、多条件筛选、运行详情与日志搜索/下载、取消、失败任务池和告警设置
- 任务级「失败/中断时发送告警」与「成功时也发送通知」开关（前者默认开启，后者默认关闭）；运行列表「通知」列展示汇总投递状态，运行详情展示通知类型与 Webhook / notify-hub 逐目标投递结果
- 失败任务池与每日异常汇总：任务最终失败后自动入池，支持忽略/已处理/恢复监控和成功自动恢复；每日按配置时间通过 notify-hub 推送异常汇总，通知内含绑定失败运行的签名操作链接（默认关闭，需显式启用）
- 调度方式：5 字段 cron、固定间隔、一次性
- 任务时区、misfire（错过触发）策略
- 全局 worker 池、任务级并发策略、队列上限
- 超时、进程组终止、失败重试与指数退避
- 手动触发、暂停/恢复、取消运行
- 运行历史、日志文件、日志尾部查询
- SQLite 持久化，WAL 模式，无外部数据库依赖
- Web UI 用户名/密码登录；首次登录强制修改初始密码；忘记密码可通过更新环境变量并重启重置；API Key 鉴权（管理员 / 运维两种权限）、限流、认证失败限流
- 告警：通用 Webhook（支持 HMAC-SHA256 签名，由环境变量配置）与可选 notify-hub（管理员在「告警设置」页配置，发送密钥以 AES-256-GCM 加密存储，接口不返回明文）
- Prometheus 指标、健康检查、优雅停机
- Docker Compose 单容器部署，镜像固定版本

## 快速开始（本地开发/试用）

```bash
cp .env.example .env
chmod 600 .env
# 编辑 .env：
#   TICKD_SECRET_KEY     换成 openssl rand -hex 32 生成的 32 字节主密钥
#   TICKD_ADMIN_KEY      换成至少 32 字符的随机值（API 客户端使用）
#   TICKD_ADMIN_PASSWORD 换成至少 12 字符的初始/重置密码（首次登录后强制修改）

# 容器以 UID 10001 运行，数据目录必须是宿主机 bind mount 且可写
mkdir -p data
sudo chown -R 10001:10001 data

docker compose -f compose.yaml -f compose.dev.yaml up -d --build
docker compose ps
curl http://127.0.0.1:8080/healthz
curl http://127.0.0.1:8080/readyz
```

浏览器打开 `http://127.0.0.1:8080/ui/`，用 `TICKD_ADMIN_USERNAME` / `TICKD_ADMIN_PASSWORD` 登录。首次登录（或管理员重置密码后）会强制设置新密码；新密码以 bcrypt 哈希保存在 SQLite 中，之后环境变量里的密码不会覆盖它。设置 `TICKD_OPERATOR_PASSWORD` 后也可以用运维账号只读登录。用户名/密码只在登录请求中使用，浏览器不会写入本地存储。API Key 只用于脚本或其他 API 客户端。

忘记密码时，在部署主机上把对应账号的 `TICKD_ADMIN_PASSWORD` / `TICKD_OPERATOR_PASSWORD`（或对应 `_FILE` 的内容）改成新的临时密码，然后重启 tickd。服务启动时检测到环境密码变化，会把数据库中的密码重置为该临时密码并要求下次登录后立即修改。API Key 不受影响。

## 生产部署

生产部署**只允许从 GHCR 拉取已发布镜像**，禁止在部署节点 clone 源码或执行任何构建：

```bash
cp .env.example .env
chmod 600 .env
mkdir -p data
sudo chown -R 10001:10001 data

# 私有包需要先 docker login ghcr.io；未登录会返回 401
docker compose pull
docker compose up -d
```

镜像在 `compose.yaml` 中固定为 `ghcr.io/fei-ai-hub/tickd:v0.15.1`，不要使用 `latest` 或省略 tag。升级时只修改 tag，然后执行 `docker compose pull && docker compose up -d`。

`docker compose pull` 失败（401/403、tag 不存在、架构不匹配、网络失败等）时必须停止并原样报告错误，不得改用本地源码构建、其他 registry 或 `latest` 绕过。

容器内 `/data` 是持久化 bind mount，目录布局：

| 路径 | 环境变量 / 来源 | 作用 |
| --- | --- | --- |
| `/data/tickd.db`、`-wal`、`-shm`、`.lock` | `TICKD_DB_PATH` | SQLite 数据库、WAL/SHM 和单实例锁，tickd 自动维护 |
| `/data/logs/YYYY/MM/DD/<run-id>.log` | `TICKD_LOG_DIR` | 运行日志，按保留策略清理，删除任务时同步删除 |
| `/data/work/` | `TICKD_WORK_DIR` | 任务工作目录根；Shell 任务默认使用 `/data/work/tasks/<task_id>/`，删除任务清理自动目录，显式自定义子目录保留 |
| `/data/jobs/` | 任务绝对路径 / `TICKD_CHECKIN_DIR` | 部署方维护的任务脚本、源码、配置和状态数据（如签到插件、`digest-source`、`digest-watchdog`、`ipage-visit`）；tickd 不自动创建/迁移/清理，删除任务不删除 |
| `/data/backups/` | 无（可选） | 人工保留的升级前数据库快照；tickd 不读写也不清理 |

`/data/jobs` 下可能包含敏感文件（签到 `.secrets`、任务 `env` 等），容器内 Shell 任务均以同一 UID 运行，应按高敏感目录管理。

**升级提示：** 升级到支持原生 notify-hub 告警的版本前，必须在 `.env` 中配置 `TICKD_SECRET_KEY`，或通过 `TICKD_SECRET_KEY_FILE` / Docker Secret 提供主密钥文件，并同步更新对应 `compose.yaml` 中的 `TICKD_SECRET_KEY` / `TICKD_SECRET_KEY_FILE` 环境变量映射。主密钥缺失或非法时服务会启动失败；主密钥需与数据库备份分开保管，丢失后需在界面重新录入 notify-hub 发送密钥。

`compose.yaml` 默认只把端口绑定到 `127.0.0.1`。需要从其他机器访问时，可在 `.env` 中设置 `TICKD_BIND_ADDR` 为具体网卡地址（例如 `10.10.10.6`）或 `0.0.0.0`，并确保网络环境可信；公网访问仍必须在前置 TLS 反向代理后面。

## 分支与合并

- `main` 受分支保护：禁止直接 push，禁止 force push 和删除；所有改动必须通过 PR 合入，管理员同样受保护。
- PR 必须通过 `test`、`ui-e2e`，分支必须基于最新 `main`，并取得 1 次人工 Approve；仓库只允许 Rebase and merge（可启用 auto-merge 在满足条件后自动合并）。
- `fei-ai-hub-coding-bot` 提交的受控 PR（同仓库、非 draft、非发布 PR、未修改敏感路径、无 `needs-human-approval`），在 PR 自身 `ci.yml` 全部通过（`test`、`ui-e2e`）且 `main` 最新提交 `ci.yml` 同时通过时，由组织 reusable workflow `fei-ai-hub/.github/.github/workflows/bot-automerge.yml@main`（本仓库薄入口 `.github/workflows/bot-automerge.yml`）自动加上 `automerge` 标签并由 `fei-ai-hub-review-bot` 使用 Rebase and merge 自动合并（免人工 Approve）；`main` 最新 CI 未通过/缺失时自动给 PR 加 `needs-human-approval` 标签并评论，转人工 Approve。`automerge` 是门禁通过后的审计标记而非前置条件，存在 `needs-human-approval` 时禁止自动合并。自动合并还要求 PR 内所有 commit 的 author/committer 与 PR 作者一致（coding-bot PR 须归属 coding-bot[bot]，release-bot 发布 PR 须归属 release-bot[bot]），缺失或不一致时转人工。修改 `.github/workflows/**` 等敏感路径的 PR 不自动合并，必须人工审批；按组织规约该敏感路径允许由有 `Workflows` 权限的维护者提交/推送、coding-bot 创建 PR，但属于 commit/PR 身份一致性例外。发布 PR 需由 `fei-ai-hub-release-bot` 创建且同时带 `release` 标签、分支 `release/vX.Y.Z`、标题 `chore(release): vX.Y.Z`（版本一致）才可由薄入口配置 `allowed_release_pr_authors: fei-ai-hub-release-bot[bot]` 自动合并；格式不完整/版本不一致的发布 PR、其他作者的发布 PR 不自动合并。修改 `.github/workflows/**`、`.github/actions/**` 或发布/CI 脚本的 PR 不自动合并；人类 PR 和其他未列入白名单的 PR 也不自动合并；bot 不 Approve，不能绕过 CI/线性历史/force push/删除限制。
- 自动合并 workflow 需要组织级（并授权当前仓库）Variable `REVIEW_BOT_APP_ID` 和 Secret `REVIEW_BOT_PRIVATE_KEY`（`fei-ai-hub-review-bot` 的 App ID 与私钥，仅保存为 Secret，不写入仓库/日志）；薄入口通过 `allowed_pr_authors: fei-ai-hub-coding-bot[bot]` 允许 coding-bot PR，并通过 `allowed_release_pr_authors: fei-ai-hub-release-bot[bot]` 允许 release-bot 合法发布 PR，合并身份仍为 `fei-ai-hub-review-bot`，自动合并脚本由组织 `.github` 仓库统一维护。
- Agent 和普通贡献者不得自行批准或合并 PR；由维护者或授权的 bot 按分支保护规则合入（上述受控 bot 自动合并流程除外）。
- 普通 PR 合并且 CI 通过只表示代码合入，不会创建 tag、GitHub Release 或镜像。
- 只有收到明确发布指令后创建的“发布 PR”合并才触发发布自动化。发布 PR 必须同时满足：带 `release` 标签、分支名为 `release/vX.Y.Z`、标题为 `chore(release): vX.Y.Z`。

## 镜像发布

GitHub Actions 的发布流程由特殊发布 PR 和稳定版 annotated tag 驱动：

- 默认分支每次 PR/push：只运行 `test` + `ui-e2e` CI 校验，不构建或推送镜像
- 特殊发布 PR（`release` 标签、`release/vX.Y.Z` 分支、`chore(release): vX.Y.Z` 标题）合并且修改版本声明后，`main` push（仅 `compose.dev.yaml` 等版本声明文件变更会触发）运行 `.github/workflows/auto-tag.yml`；该 workflow 通过 GitHub API 找到该提交对应的已合并 PR，校验发布 PR 元数据、版本声明，并等待该合并提交的 `main` CI 中 `test` 和 `ui-e2e` 全部成功（最长等待 30 分钟），随后自动创建并推送 annotated tag `vX.Y.Z`；普通 PR 合并不修改 `compose.dev.yaml` 时不会产生 auto-tag run/skipped run
- 由于 Actions 默认 `GITHUB_TOKEN` 创建 tag 不会触发 tag push workflow，`auto-tag` 在创建 tag 后显式调用 `release.yml`（ref 为该 tag）进入发布校验；普通分支推送或普通 PR 合并不会触发该流程
- `.github/workflows/release.yml` 校验 tag 存在且为 annotated tag、tag 提交属于默认分支、仓库版本声明与 tag 一致、该提交 `ci.yml` 的 `test`/`ui-e2e` 成功（最长等待 30 分钟）
- 校验通过后幂等确保非 draft、非 prerelease 的 GitHub Release 存在（已有 Release 保留原 notes 和元数据），再由 `publish` job 以 tag ref 调用组织统一 reusable workflow `fei-ai-hub/.github/.github/workflows/ghcr-publish.yml@main`，发布同名稳定版 `ghcr.io/fei-ai-hub/tickd:vX.Y.Z` 并更新 `latest`
- 仅校验 tag 存在不会发布；手动在 GitHub Releases 页面创建 Release 不构成发布依据；预发布（prerelease）和草稿（draft）Release 不会发布稳定镜像
- 不发布 `:main` 开发镜像；生产部署只引用固定 `v*` tag，不使用 `main` 或 `latest`，且只允许在部署节点拉取，不允许构建

镜像同时支持 `linux/amd64` 和 `linux/arm64`。发布新版本前，组织 `fei-ai-hub` 的 Actions 需要配置一次发布 Bot 凭据并授权给使用发布流程的仓库：

- `RELEASE_BOT_APP_ID`：组织级 Variable，`fei-ai-hub-release-bot` 的 App ID
- `RELEASE_BOT_PRIVATE_KEY`：组织级 Secret，`fei-ai-hub-release-bot` 私钥（只配置为 GitHub Actions Secret，不写入仓库）

发布新的稳定版本（须先取得明确发布指令）：

1. 收到明确发布指令后，手动触发版本 PR workflow，输入稳定版本号 `vX.Y.Z`：

```bash
gh workflow run bump-version.yml --ref main -f version=vX.Y.Z
```

workflow 会调用 `scripts/bump_version.py` 统一更新所有版本声明并运行 `scripts/check_release_version.py` 校验，然后自动创建 `release/vX.Y.Z` 分支和带 `release` 标签、标题为 `chore(release): vX.Y.Z` 的发布 PR；workflow 本身不会自动 Approve、合并或创建 tag，合法发布 PR 由自动合并流程在门禁通过后由 `fei-ai-hub-review-bot` 合并。

2. 等待 PR CI（`test`、`ui-e2e`）通过；合法发布 PR 由自动合并流程在 PR CI 与 `main` 最新 CI 全部通过且满足门禁后由 `fei-ai-hub-review-bot` 使用 Rebase and merge 合并（未满足自动合并条件时由维护者审查、Approve 并合并）；合并前不得自行打 tag；
3. 发布 PR 合并后，等待合并提交的 `main` CI 通过；`auto-tag` workflow 会自动创建 annotated tag 并触发 `release` workflow；查看 `release` workflow 的 `verify`、`release`、`publish` job：`verify` 校验通过后由 `release` job 自动创建 Release，再由 `publish` job 发布镜像。默认 Release notes 由 `scripts/generate_release_notes.py` 从上一个 tag 到当前 tag 的全部 commit 生成，格式符合组织模板；已有 Release 不会被重跑覆盖。

tag 由 `auto-tag` 正常自动创建；如自动流程失败或需要重跑，可在明确发布指令后、确认发布 PR 已合并且该合并提交 `main` CI 通过后，由维护者按组织发布规约人工处理：

```bash
git fetch origin
git tag -a vX.Y.Z -m "tickd vX.Y.Z" <merged-commit-sha>
git push origin vX.Y.Z
gh workflow run release.yml --ref vX.Y.Z
```

如 tag 已存在，可直接重跑 `release` workflow（不会移动或重打已发布 tag）：

```bash
gh workflow run release.yml --ref vX.Y.Z
```

若希望在 Release 尚未创建前使用人工润色稿，可通过 `workflow_dispatch` 传入 `release_notes`，首行必须是 `## tickd vX.Y.Z`：

```bash
gh workflow run release.yml --ref vX.Y.Z -f release_notes="$(cat release-notes.md)"
```

`release` job 使用 `release` GitHub Environment，管理员可在仓库 Settings → Environments 配置 Required reviewers，使校验通过后仍需人工批准才创建 Release 和发布镜像。

拉取镜像：

```bash
docker pull ghcr.io/fei-ai-hub/tickd:v0.15.1
docker pull ghcr.io/fei-ai-hub/tickd:latest
```

首次发布后，如果 GHCR 包仍是私有可见性，可在 GitHub 仓库的 Packages 设置中改为 Public；私有包拉取前需要先执行 `docker login ghcr.io`。

## 创建任务

```bash
export TICKD_API=http://127.0.0.1:8080
export TICKD_KEY='替换为 .env 中的 TICKD_ADMIN_KEY'

curl -s -X POST "$TICKD_API/api/v1/tasks" \
  -H "X-API-Key: $TICKD_KEY" \
  -H 'Content-Type: application/json' \
  -d '{
    "name": "hello",
    "description": "每分钟打印一次时间",
    "type": "shell",
    "schedule": {
      "kind": "cron",
      "cron": "* * * * *",
      "timezone": "Asia/Shanghai"
    },
    "config": {
      "command": "echo hello; date"
    },
    "timeout_seconds": 30,
    "max_attempts": 2,
    "retry_backoff_seconds": 10,
    "concurrency_policy": "forbid",
    "misfire_policy": "skip",
    "alert_enabled": true,
    "alert_on_success": false
  }'
```

手动触发并查看运行：

```bash
TASK_ID='替换为创建接口返回的 id'
curl -s -X POST "$TICKD_API/api/v1/tasks/$TASK_ID/run" \
  -H "X-API-Key: $TICKD_KEY"

RUN_ID='替换为触发接口返回的 run_id'
curl -s "$TICKD_API/api/v1/runs/$RUN_ID" -H "X-API-Key: $TICKD_KEY"
curl -s "$TICKD_API/api/v1/runs/$RUN_ID/log?tail_lines=200" -H "X-API-Key: $TICKD_KEY"
```

HTTP 任务示例：

```json
{
  "name": "webhook-ping",
  "type": "http",
  "schedule": {"kind": "interval", "interval_seconds": 300},
  "config": {
    "method": "POST",
    "url": "https://example.com/hook",
    "headers": {"Authorization": "Bearer ${ENV:HOOK_TOKEN}"},
    "body": "{\"event\":\"tick\"}",
    "expected_status": [200, 201, 204]
  }
}
```

敏感值建议使用 `${ENV:NAME}` 引用容器环境变量，不要直接写在任务配置里。

## API 摘要

| 方法 | 路径 | 说明 |
|---|---|---|
| POST/GET/DELETE | `/api/v1/session` | 浏览器用户名/密码登录、查询会话、退出登录 |
| POST | `/api/v1/session/password` | 登录后修改密码（首次登录强制） |
| GET/PUT | `/api/v1/settings/alerts` | 读取 / 保存 notify-hub 告警设置（管理员） |
| GET | `/api/v1/settings/alerts/notify-hub/channels` | 只读查询 notify-hub 当前路由可用渠道（管理员，含 `min_severity`） |
| POST | `/api/v1/tasks` | 创建任务（管理员） |
| GET | `/api/v1/tasks` | 任务列表（支持 `enabled`、`type`、`group_id`、`q` 筛选） |
| GET | `/api/v1/tasks/grouped` | 按任务组返回组元数据与任务摘要（支持 `group_id=<ID>|none`，供任务页分级展示） |
| GET/PATCH/DELETE | `/api/v1/tasks/{id}` | 详情 / 修改 / 软删除并删除运行记录与日志（运行中返回 409） |
| GET | `/api/v1/task-groups` | 任务组列表（管理员 / 运维） |
| POST | `/api/v1/task-groups` | 创建任务组（管理员） |
| PATCH/DELETE | `/api/v1/task-groups/{id}` | 修改 / 删除任务组（管理员；删除仅解除任务归属） |
| GET | `/api/v1/checkins` | 签到插件列表与配置状态（管理员） |
| PUT | `/api/v1/checkins/{plugin}` | 保存签到自定义输入（管理员） |
| POST | `/api/v1/checkins/{plugin}/run` | 立即触发签到（管理员） |
| POST | `/api/v1/tasks/{id}/run` | 手动触发 |
| POST | `/api/v1/tasks/{id}/pause`、`/resume` | 暂停 / 恢复 |
| GET | `/api/v1/runs` | 运行列表（含汇总 `alert_status`），支持 `task_id`、`status`/`alert_status`（可逗号多值）、`trigger`、`retry_of_run_id`、`from`、`to`、分页 |
| GET | `/api/v1/runs/summary` | 运行概览统计（`total`/`running`/`succeeded`/`failed`/`alert_abnormal`/`avg_duration_ms`），支持 `task_id`、`trigger`、`from`、`to` |
| GET | `/api/v1/runs/{id}` | 运行详情（含 `alert_status` 和逐目标 `alert_deliveries`） |
| GET | `/api/v1/runs/{id}/log` | 日志 tail，`text/plain` |
| POST | `/api/v1/runs/{id}/cancel` | 取消运行 |
| GET | `/api/v1/failure-pool` | 失败任务池列表（支持 `state`、`task_id`、`group_id`、`q`、分页） |
| POST | `/api/v1/failure-pool/{id}/ignore`、`/handle`、`/restore` | 忽略 / 已处理 / 恢复监控失败池项 |
| GET/POST | `/failure-action` | 签名操作链接确认页 / 表单提交（无需登录，需有效 token） |
| GET | `/healthz`、`/readyz`、`/metrics` | 健康检查与指标 |

API 客户端使用 `X-API-Key: <key>` 或 `Authorization: Bearer <key>` 鉴权。管理员密钥拥有全部权限；可选的运维密钥只能读、触发和取消，不能创建或修改任务，也不能创建、修改或删除任务组（只能读取任务组并按组筛选任务），并可查看失败任务池及执行忽略/已处理/恢复操作。Web UI 使用独立的用户名/密码登录，服务端签发 `HttpOnly` 会话 Cookie，写操作额外校验 CSRF token；API Key 不会出现在浏览器中。

任务创建和 `PATCH /api/v1/tasks/{id}` 支持可选字段 `alert_enabled`（布尔，默认 `true`）与 `alert_on_success`（布尔，默认 `false`），任务对象（列表与详情）始终返回这两个字段；`alert_enabled` 是告警总开关，关闭时失败/中断/成功通知均不发送；`alert_on_success` 仅在总开关开启时控制成功终态是否发送通知。修改后只影响后续新运行的快照，已有/在途运行沿用其生成时的开关（旧快照缺少 `alert_enabled` 按开启处理，缺少 `alert_on_success` 按关闭处理）。运行列表和详情返回 `alert_status`（`""`/`disabled`/`unconfigured`/`pending`/`sent`/`partial`/`failed`/`dropped`），运行详情额外返回按固定顺序（`webhook`、`notify_hub`）排列的 `alert_deliveries` 数组（`target`/`status`/`error`/`updated_at`），列表不返回明细。

任务对象始终返回 `group_id` 和 `group_name`（未分组为 `null` 和 `""`）；创建和 `PATCH /api/v1/tasks/{id}` 支持可选 `group_id`（PATCH 省略保持不变，`null` 或空字符串解除分组，非空值必须指向已存在的任务组），任务列表支持 `group_id=<任务组 ID>` 或 `group_id=none` 筛选。任务组写接口仅管理员可用，运维可读取任务组和任务分组字段。

完整设计见 [`docs/design.md`](docs/design.md)，接口细节见 [`docs/api.md`](docs/api.md)。

## 配置

常用环境变量：

| 变量 | 默认值 | 说明 |
|---|---|---|
| `TICKD_SECRET_KEY` | 与 `TICKD_SECRET_KEY_FILE` 二选一且必填 | 32 字节主密钥，用于加密存储 notify-hub 发送密钥；编码为 64 位十六进制或标准/base64url/raw base64；升级到该版本前必须配置，丢失后需重新录入发送密钥 |
| `TICKD_SECRET_KEY_FILE` | 与 `TICKD_SECRET_KEY` 二选一且必填 | 主密钥文件，推荐 Docker Secret 或 600 权限文件；与数据库备份分开保管 |
| `TICKD_ADMIN_KEY` | 与 `TICKD_ADMIN_KEY_FILE` 二选一 | API 客户端管理员密钥，至少 32 字符 |
| `TICKD_ADMIN_KEY_FILE` | 与 key 二选一 | 管理员 API 密钥文件，文件必须可被容器 UID 10001 读取 |
| `TICKD_OPERATOR_KEY` | 空 | API 客户端运维密钥，可选 |
| `TICKD_ADMIN_USERNAME` | `admin` | Web UI 管理员用户名 |
| `TICKD_ADMIN_PASSWORD` | 空 | Web UI 管理员初始/重置密码，至少 12 字符、最多 72 字节；未设置时禁用管理员密码登录，启动时移除已初始化凭据 |
| `TICKD_ADMIN_PASSWORD_FILE` | 与 password 二选一 | 管理员初始/重置密码文件 |
| `TICKD_OPERATOR_USERNAME` | `operator` | Web UI 运维用户名；仅在设置对应密码时生效 |
| `TICKD_OPERATOR_PASSWORD` | 空 | Web UI 运维初始/重置密码，可选；未设置时禁用运维密码登录 |
| `TICKD_OPERATOR_PASSWORD_FILE` | 与 password 二选一 | 运维初始/重置密码文件 |
| `TICKD_ALERT_WEBHOOK_SECRET_FILE` | 空 | 告警 HMAC 密钥文件 |
| `TICKD_ALERT_WEBHOOK_SECRET` | 空 | 告警 HMAC 密钥，至少 16 字符 |
| `TICKD_MAX_WORKERS` | `4` | 全局并发执行数 |
| `TICKD_MAX_QUEUE` | `1000` | 待执行队列上限 |
| `TICKD_DEFAULT_TIMEOUT` | `300s` | 默认单次超时 |
| `TICKD_MAX_TIMEOUT` | `3600s` | 单次超时硬上限 |
| `TICKD_HTTP_ADDR` | `127.0.0.1:8080` | HTTP 监听地址；Compose 内为 `:8080` |
| `TICKD_WORK_DIR` | `./data/work` | 任务工作目录根；每个 Shell 任务默认使用 `<TICKD_WORK_DIR>/tasks/<task_id>`（Compose 使用 `/data/work`） |
| `TICKD_CHECKIN_DIR` | `./checkins` | 签到插件目录；Compose 内为 `/data/jobs/checkins` |
| `TICKD_RETENTION_DAYS` | `30` | 运行记录保留天数；`0` 仅按每任务上限清理 |
| `TICKD_ALERT_WEBHOOK_URL` | 空 | 通用告警 Webhook；非 loopback 地址默认必须使用 HTTPS；notify-hub 在 Web UI「告警设置」中配置 |
| `TICKD_ALERT_ALLOW_INSECURE_HTTP` | `false` | 允许非 loopback 的 HTTP 告警目标（通用 Webhook、notify-hub 与 `TICKD_PUBLIC_URL`）；默认只允许 HTTPS 或 loopback HTTP |
| `TICKD_PUBLIC_URL` | 空 | 对外公开 Web 访问地址（如 `https://tickd.pfei.online`），用于生成失败任务通知和确认页链接；启用每日失败汇总时必填 |
| `TICKD_FAILURE_DIGEST_ENABLED` | `false` | 是否启用失败任务池每日异常汇总；升级默认关闭，部署时显式开启 |
| `TICKD_FAILURE_DIGEST_TIME` | `09:00` | 每日异常汇总发送时间（24 小时制 `HH:MM`） |
| `TICKD_FAILURE_DIGEST_TIMEZONE` | `Asia/Shanghai` | 每日异常汇总调度时区（IANA 时区名） |
| `TICKD_HTTP_ALLOWED_HOSTS` | 空 | HTTP 任务域名白名单 |
| `TICKD_TRUSTED_PROXIES` | 空 | 可信反向代理 CIDR；反代部署时必须配置 |
| `TICKD_AUTH_FAILURE_LIMIT` | `10` | 每 IP 每分钟认证失败上限 |

完整列表和语义见设计文档。Web UI 环境密码只作为初始/重置密码；不设置某个角色的密码会禁用该角色的密码登录（API Key 不受影响）。

Shell 任务默认在独立持久目录 `<TICKD_WORK_DIR>/tasks/<task_id>` 执行，同一任务的所有运行和重试共享该目录，不同任务互相隔离；目录不存在时自动创建。任务配置显式把 `workdir` 设为 `TICKD_WORK_DIR` 根目录时按任务默认目录处理（兼容旧配置），显式指向根目录内其他子目录时按自定义目录执行。删除任务会同时删除其自动分配的任务工作目录，显式自定义子目录保留。

## 配置 notify-hub 告警

tickd 可以选择启用原生 notify-hub 告警，与现有环境变量配置的通用 Webhook 互不影响，也可以同时启用。

1. 先在 notify-hub 管理台创建通知渠道和应用，在应用下创建任务路由（配置渠道绑定及各渠道最低接收级别 `min_severity`），再创建绑定该任务路由的发送密钥（tickd 不负责创建或管理渠道、任务路由和发送密钥）。
2. 登录 tickd Web 管理界面（管理员账号），打开顶部导航的「告警设置」。
3. 填写 notify-hub 基础地址（例如 `https://notify.pfei.online`）、请求超时（5~300 秒，默认 25 秒）和发送密钥，勾选「启用 notify-hub 告警」并保存即可立即生效，无需重启。tickd 不再选择或保存渠道，目标渠道和最低级别完全由 notify-hub 任务路由决定；页面会自动通过 tickd 后端只读展示当前发送密钥绑定的路由可用渠道及其 `min_severity`，也可点击「刷新渠道」重新查询。

说明：

- 发送密钥使用 `TICKD_SECRET_KEY` 以 AES-256-GCM 加密后存入 SQLite；API 与界面永不返回明文，已保存时只返回固定占位符 `***`。密钥输入框不回填已有值，浏览器不会把发送密钥写入 `localStorage`/`sessionStorage`，保存后会清空输入框。
- 留空发送密钥或提交 `***` 表示保留已保存的密钥；输入新密钥表示替换。启用 notify-hub 时至少需要一个已保存或新提交的发送密钥。
- 非 loopback 的 HTTP 基础地址默认拒绝，需显式设置 `TICKD_ALERT_ALLOW_INSECURE_HTTP=true`；基础地址不能包含 userinfo、查询串或 fragment。
- 生产环境推荐把主密钥放入权限 600 的文件或 Docker Secret，并设置 `TICKD_SECRET_KEY_FILE=/run/secrets/tickd_secret_key`（与 `TICKD_SECRET_KEY` 二选一）。主密钥不要与数据库备份放在一起；丢失主密钥后无法解密已保存的发送密钥，需要重新录入。
- tickd 向 notify-hub 发送告警时只提交 `title`、`content`、`severity` 和 `metadata`，不提交 `channels`；`run_failed` 使用 `critical`，`run_succeeded` 使用 `info`，`run_interrupted` 及其他事件使用 `warning`。目标渠道按 notify-hub 任务路由和 `min_severity` 过滤；全部渠道被跳过时 notify-hub 返回 `201` 且 `status=skipped`，tickd 将其视为已按路由策略处理成功，不会重试。
- 渠道只读列表由 tickd 后端使用已保存并解密的发送密钥请求 notify-hub `GET /api/v1/send/context` 获取，不把发送密钥返回浏览器；列表请求最多等待 25 秒（低于 HTTP 写超时；实际告警投递仍使用保存的超时）。tickd 读取响应中的 `channels` 并返回 `id`、`name`、`type` 和 `min_severity`；如果发送密钥未绑定、绑定的路由不可用或已禁用，notify-hub 仍返回 `200` 且 `route_enabled=false`、`channels=[]`，tickd 按 `route_id`/`route_name` 是否为空映射为 `route_not_configured`/`route_unavailable`/`route_disabled` 并返回 `502 upstream_error`，页面显示脱敏的路由错误码。查询失败时只读列表会清空并提示错误，不会保留过期渠道。
- 升级兼容：旧数据库 `alert_settings.notify_hub_channels` 列保留但不再读写，历史保存的渠道选择不参与投递；升级后渠道以 notify-hub 任务路由为准。
- 告警设置 API 仅管理员可访问：`GET /api/v1/settings/alerts` 读取设置，`PUT /api/v1/settings/alerts` 保存设置（字段仅 `enabled`/`url`/`timeout_seconds`/`send_key`，不再接受 `channels`），`GET /api/v1/settings/alerts/notify-hub/channels` 使用已保存的 notify-hub 地址和发送密钥只读拉取当前路由可用渠道（未保存配置返回 400，上游失败返回 502 `upstream_error`）；运维角色和未认证请求会被拒绝。

## 任务告警/通知开关与运行通知状态

- 任务表单提供「失败/中断时发送告警」和「成功时也发送通知」两个复选框。「失败/中断时发送告警」对应 `alert_enabled`（默认勾选）并作为告警总开关，关闭时后者置灰且不发送任何通知；「成功时也发送通知」对应 `alert_on_success`（默认不勾选），仅在总开关开启时让最终成功运行发送 `run_succeeded` 通知。编辑任务时按当前值回显，任务详情显示告警开关与成功通知状态。只有重试次数耗尽仍未成功的终态（失败/超时为 `run_failed`，中断为 `run_interrupted`）或最终成功终态（`run_succeeded`）才触发通知；中间失败和已排入自动恢复重试的中断运行不告警，等待重试链最终终态时发送对应事件。关闭总开关后，该任务最终失败、超时或中断不再触发告警；`interrupted` 告警仍同时受全局 `TICKD_ALERT_ON_INTERRUPTED` 约束。
- API 字段为 `alert_enabled`（创建省略默认 `true`）和 `alert_on_success`（创建省略默认 `false`），任务列表/详情始终返回，`PATCH` 可修改；Checkin 生成的任务沿用相同默认值。修改只影响之后新建的运行，已排队/运行中的运行沿用原快照；旧快照缺少 `alert_on_success` 时按不发送成功通知处理。
- 运行列表在「状态」列后增加「通知」列，显示每次运行的通知/告警投递汇总状态：空值显示 `—`，`disabled` 通知关闭、`unconfigured` 未配置通知、`pending` 发送中、`sent` 已发送、`partial` 部分失败、`failed` 发送失败、`dropped` 队列已满丢弃。
- 运行详情显示「通知类型」与「通知发送情况」，按目标列出 `webhook` / `notify_hub` 的投递结果（`success` 已发送、`failed` 发送失败、`dropped` 已丢弃）及失败错误；无目标明细时说明通知关闭、未配置通知或队列丢弃。切换运行或登出时清空该区块，避免残留上一运行内容。
- 告警仍为异步、非阻塞、有界重试，不改变运行状态、日志和重试逻辑；任务开启告警但未配置任何启用目标时记录 `unconfigured`，不会入队。

## 失败任务池与每日异常汇总

- 任务在重试链最终结束且状态为 `failed` 或 `timed_out` 时进入失败任务池；`interrupted`、`canceled`、`skipped` 以及仍在等待重试的运行不入池。入池与运行终态在同一 SQLite 事务内提交，不依赖 `task_runs` 保留期；运行记录被清理后池中仍保留任务名、错误摘要、时间和失败次数快照。
- 每个任务最多一条当前异常记录，重复最终失败累加 `failure_count`；任务后续最终成功会自动将异常标记为 `resolved`。处理状态为 `open`（待处理）、`ignored`（已忽略，直到下次成功前不再进入每日汇总）、`handled`（已处理，之后新的最终失败会重新进入待处理）和 `resolved`（已恢复）；支持在 Web UI/API 中恢复监控。
- Web UI 顶部导航提供「失败任务池」页签（管理员和运维均可见），默认展示待处理异常，支持按状态/任务组筛选、每 30 秒自动刷新、查看任务/运行详情及执行忽略/已处理/恢复监控；`/ui/?view=failures` 可直接打开该页签。任务软删除会同步清理其失败池记录。
- 每日汇总默认关闭；启用时设置 `TICKD_FAILURE_DIGEST_ENABLED=true`、`TICKD_PUBLIC_URL`（如 `https://tickd.pfei.online`）、可选 `TICKD_FAILURE_DIGEST_TIME`/`TICKD_FAILURE_DIGEST_TIMEZONE`，并配置 notify-hub 告警目标。每天当地计划时间若存在 `open` 项则通过已保存的 notify-hub 配置发送一次，空池跳过；同一天最多一次，服务当天重启补检一次，历史失败不自动回填。单条通知最多列出 20 个任务，超过时附完整失败池链接。
- 每个任务包含「忽略」「已处理」签名链接，使用 `TICKD_SECRET_KEY` 派生的 HMAC-SHA256 token，绑定对应池项、动作和失败运行 `run_id`，30 天过期；点击先进入 `/failure-action` 确认页（GET 不修改状态），提交表单后才生效。旧链接指向已被新失败替代的运行、任务已恢复/删除或重复点击时不会误改状态；token 不写入访问日志，确认页设置 `no-store`/`no-referrer`/严格 CSP。

## 运行记录页面

- 顶部概览展示当前任务/触发方式/时间范围的总运行、运行中、成功、失败/超时、平均耗时和通知异常数；快捷视图提供全部、运行中、成功、失败/超时、已取消、通知异常（`failed`/`partial`/`dropped`）。
- 筛选区支持任务、状态、通知状态、触发方式（定时/手动/重试）、时间范围（全部/最近 1 小时/24 小时/7 天/自定义）、每页 20/50/100 条和重置筛选；无结果时区分空库与筛选无结果并提供清除筛选。
- 列表支持整行点击/键盘打开详情，保留「日志」按钮并增加「再次运行」快捷操作；状态、触发方式和通知使用中文标签；任务列显示 Run ID 短哈希（点击复制完整 ID）和失败/超时等运行的截断错误/原因摘要（悬停查看完整内容）。
- 运行详情展示任务跳转链接、完整 Run ID 与复制、重试链上一次/下一次跳转、执行结果区块和通知发送情况；日志工具栏支持搜索高亮与上下匹配、复制、下载、自动换行、tail 行数 200/500/2000/5000 和刷新日志。运行中或通知发送中时随 5 秒轮询自动刷新详情；自动刷新显示上次刷新时间并可暂停/继续。
- 关闭运行详情或登出时清空详情、日志、搜索、概览和刷新时间，避免残留上一运行或会话数据。

## 任务组（纯分组管理）

- 一个任务最多属于一个任务组，也可以未分组；任务组只承担组织管理职责，组内任务的调度、执行、重试、并发策略、告警、工作目录、运行记录和日志保持完全独立，分组不进入运行快照，也不提供组级配置、调度、暂停、触发、告警或批量操作。
- 管理员在任务页通过「任务组管理」面板创建、编辑（名称/描述）和删除任务组；任务页按任务组分级展示：每个任务组显示为分组标题（组名、描述、任务数、折叠/展开开关）并在其下显示组内任务，未分组任务归入末尾的「未分组」分组，不再重复显示独立的「任务组」列；任务详情仍显示所属任务组。新建/编辑任务表单可选择任务组。
- 任务页工具区提供任务组筛选：全部任务组 / 未分组 / 指定组；任务页每 15 秒通过 `GET /api/v1/tasks/grouped` 单次刷新分组任务与任务组元数据（外部通过 API 创建/改名/删除任务组后也会同步到分组标题和筛选下拉），切换筛选后重新加载并展示对应分组（筛选状态保存在前端 state）；当前筛选的组被删除后自动重置为全部任务组。
- 删除任务组会在单个事务中解除组内任务归属并删除组记录，保留全部任务，不修改任务的 `revision`、`next_run_at`、`updated_at`、调度、状态、配置、运行记录或日志，任务仍可正常调度和手动触发；删除任务不删除任务组。
- 运维角色可查看分组展示和组名并使用筛选，但界面不显示任务组管理入口、任务编辑等写操作，任务组写接口也返回 `403 forbidden`。
- 组名去除首尾空白后 1~64 个 Unicode 字符，禁止控制字符，全局唯一（精确匹配，重复返回 `409`）；描述去除首尾空白后不超过 4096 字节，禁止 NUL。组名和描述在 API 与 Web UI 中均按纯文本处理。

## 每日签到脚本

[`checkins/`](checkins/) 保存可由 tickd 调度的网站签到脚本，每个站点一个子目录。脚本只依赖 Python 3 标准库，Cookie 等凭据通过环境变量或 `--cookie-file` 读取，不写入仓库。

当前脚本：

- [`checkins/v2ex/`](checkins/v2ex/)：领取 V2EX 每日登录奖励。
- [`checkins/nodeseek/`](checkins/nodeseek/)：领取 NodeSeek 每日签到鸡腿。
- [`checkins/musopia/`](checkins/musopia/)：音乐乌托邦（Musopia）每日签到。

部署方式和安全说明见各目录 README；插件开发规范见 [`checkins/PLUGIN_GUIDE.md`](checkins/PLUGIN_GUIDE.md)。

```bash
V2EX_COOKIE='A2=...; PB3_SESSION=...' \
  python3 checkins/v2ex/checkin.py --dry-run

NODESEEK_COOKIE='session=...; pjwt=...; smac=...' \
  python3 checkins/nodeseek/checkin.py --dry-run

MUSOPIA_COOKIE='c_secure_pass=...; PHPSESSID=...' \
  python3 checkins/musopia/checkin.py --dry-run
```

## 本地开发

需要 Go 1.27：

```bash
export TICKD_SECRET_KEY="$(openssl rand -hex 32)"
export TICKD_ADMIN_KEY="$(openssl rand -hex 32)"
export TICKD_ADMIN_USERNAME=admin
export TICKD_ADMIN_PASSWORD='replace-with-a-strong-password'
export TICKD_DB_PATH=./data-dev/tickd.db
export TICKD_LOG_DIR=./data-dev/logs
export TICKD_WORK_DIR=./data-dev/work
export TICKD_LOG_FORMAT=text

go run ./cmd/tickd
```

测试与检查（也可使用 `Makefile` 快捷命令）：

```bash
make check          # gofmt + go vet + go test + checkins/scripts 测试
make test-race      # 竞态检测
make vulncheck      # govulncheck
make build          # 输出 bin/tickd
make release-check  # 校验仓库版本声明与 VERSION 一致

gofmt -l .
go vet ./...
go test -race ./...
```

Web UI 源码在 `web/`，不需要单独构建；Go 编译时通过 `go:embed` 打包。浏览器端 E2E 测试（CI 的 `ui-e2e` job 也会自动执行）：

```bash
cd scripts
npm install
npx playwright install chromium
TICKD_UI_URL=http://127.0.0.1:8080 \
TICKD_ADMIN_KEY="$TICKD_ADMIN_KEY" \
TICKD_ADMIN_PASSWORD="$TICKD_ADMIN_PASSWORD" \
TICKD_OPERATOR_PASSWORD="${TICKD_OPERATOR_PASSWORD:-}" \
node ui_test.mjs
```

`ui_test.mjs` 需要 tickd 已启动；测试会创建并清理临时任务。首次登录会触发强制改密，脚本会改成随机新密码，因此再次运行前请使用新数据库，或通过修改 `TICKD_ADMIN_PASSWORD` 并重启来重置密码。

## 安全说明

- **能创建 Shell 任务等同于能在容器内执行任意命令。** Web UI 管理员密码和 `TICKD_ADMIN_KEY` 都必须按高敏感凭据保管。
- API 默认只绑定 `127.0.0.1`；公网访问必须加 TLS 反向代理。部署在反向代理后面时设置 `TICKD_TRUSTED_PROXIES`，否则限流和审计会按代理 IP 统计，`X-Forwarded-Proto` 也不会被信任。
- 任务列表不返回 `config`；`config` 只通过任务详情返回。运维密钥查看详情时，`env` 值和敏感 HTTP Header 会脱敏为 `***`。
- Web UI 与 API 同源，静态资源嵌入二进制；会话 Cookie 为 `HttpOnly`、`SameSite=Strict`，HTTPS 下自动加 `Secure`。浏览器不持久化用户名、密码或 API Key。
- Web UI 密码在首次初始化时从环境变量读取，用户设置的新密码以 bcrypt 哈希保存在 SQLite；环境变量中的密码只作为初始/重置密码，`TICKD_*PASSWORD*` 在启动后清除。
- 首次登录或管理员重置密码后，会话被标记为必须修改密码，在完成修改前只能查询会话、修改密码和退出登录。
- 修改密码会销毁该角色的其他浏览器会话，并签发新的会话 Cookie。
- 会话保存在进程内存：空闲 30 分钟或满 12 小时失效，进程重启后需要重新登录。
- `/metrics` 需要管理员或运维 API Key，并受 API 限流保护。
- 容器以非 root 运行，只读根文件系统，仅 `/data` 和 `/tmp` 可写，并移除全部 capabilities；Compose 默认启用 `init`、PID/内存/CPU 限制和 Docker 日志轮转。
- 管理员密钥、Web UI 初始/重置密码和告警加密主密钥默认通过 `.env`（权限 0600）注入；也支持 `TICKD_ADMIN_KEY_FILE`、`TICKD_ADMIN_PASSWORD_FILE` 和 Docker Secret，告警 HMAC 密钥与主密钥也支持文件（`TICKD_ALERT_WEBHOOK_SECRET_FILE`、`TICKD_SECRET_KEY_FILE`）。
- notify-hub 发送密钥使用 `TICKD_SECRET_KEY` 以 AES-256-GCM（随机 12 字节 nonce，密文格式 `enc:v1:<base64url(nonce||ciphertext)>`）加密后存入 SQLite；数据库启用 `secure_delete(1)`，文件权限保持 0600，API 已配置时只返回 `***`（未配置时返回空字符串 `""`）。主密钥只从 `TICKD_SECRET_KEY` 或 `TICKD_SECRET_KEY_FILE` 读取，启动后从进程环境清除，不写入数据库、日志或 `compose.yaml`；启动时会校验已有密文，遇到明文或无法解密的密文会拒绝启动且不覆盖数据库。丢失主密钥后发送密钥不可恢复，需要在界面重新录入。
- 失败任务通知的一键操作 token 使用同一 `TICKD_SECRET_KEY` 经独立域隔离派生的 HMAC-SHA256 密钥签名，只能操作单个失败池项和对应失败运行，30 天过期；token 不写入访问日志、应用日志或审计日志。确认页和结果页不加载外部资源或脚本，并对任务名/错误摘要做 HTML 转义；服务重启或主密钥变更后旧链接失效，可在登录后的失败任务池页面继续处理。
- HTTP 任务默认拒绝回环、私网、链路本地和保留地址，防止 SSRF；确需访问内网时在任务配置中显式设置 `allow_private_networks: true`。
- HTTP 日志和错误只保留 scheme + host，敏感 URL path/query 会脱敏；Shell 子进程会过滤 `TICKD_*` 环境变量并拒绝 `${ENV:TICKD_*}`，服务进程会清除密钥环境变量并设置 `PR_SET_DUMPABLE=0`。
- 任务日志可能包含业务敏感信息，运维密钥也拥有日志读取权限。真正的高隔离部署应把 Shell 执行器放到独立 UID/容器。
- 数据目录必须放在本地文件系统，不要使用 NFS/SMB 等网络卷。

## 版本规划

- `v0.1`：API、Shell/HTTP、调度、重试、日志、告警、指标
- `v0.1.1`：修复代码审查发现的一次性任务、并发更新、取消恢复、日志可靠性、密钥泄露和部署加固问题
- `v0.2`：内置 Web UI（同源部署、会话 Cookie + CSRF、任务与运行管理、日志查看）
- `v0.2.1`：升级 `golang.org/x/net` 和 `quic-go`，修复 govulncheck 报告的 HTTP/2、HTTP/3 漏洞
- `v0.2.2`：Web UI 改为用户名/密码登录；数据目录改为 bind mount；API Key 继续用于 API 客户端
- `v0.3.0`：首次登录强制修改密码，忘记密码可通过环境变量重置；镜像内置 Python 3 和 git，便于迁移脚本类定时任务
- `v0.4.0`：新增插件化签到页面，内置 V2EX 签到脚本；签到任务使用独立映射表和 0600 secret 文件保存敏感输入
- `v0.4.1`：新增 NodeSeek 签到插件（固定/随机奖励、Cloudflare/风控识别）和签到插件开发规范
- `v0.4.2`：代码审查修复与安全加固：登录 CSRF、签到 secret 事务化、认证/代理头/SSRF/重定向、调度与重试一致性、迁移与索引；UI E2E 进入 CI
- `v0.5.0`：新增 Web UI 配置的 notify-hub 告警集成：发送密钥以 AES-256-GCM 加密存库、`TICKD_SECRET_KEY` 主密钥启动校验、`alert_settings` 迁移与多目标告警投递
- `v0.6.0`：新增任务级告警开关、运行告警汇总状态与 Webhook/notify-hub 逐目标投递明细；删除任务时同步删除运行记录与日志
- `v0.6.1`：告警只在重试耗尽后的终态发送；恢复中断时若有自动重试则延迟告警；并发重叠时已排队重试延后执行，避免丢失告警
- `v0.7.0`：告警设置新增 notify-hub 渠道自动加载与多选下拉框，保留不可用的已保存渠道并防止发送密钥泄露
- `v0.8.0`：Shell 任务默认使用独立持久工作目录 `<TICKD_WORK_DIR>/tasks/<task-id>`，删除任务清理自动工作目录，兼容旧 `/data/work` 配置
- `v0.9.0`：签到插件支持 `select`/`checkbox` 字段、`options` 和 `default`，NodeSeek 随机奖励改为下拉选择
- `v0.10.0`：新增任务组（纯分组管理）：独立 `task_groups` 表与 `tasks.group_id` 单组归属、任务组 CRUD API、任务列表按组/未分组筛选及 Web UI 任务组管理与筛选
- `v0.11.0`：适配 notify-hub v0.12 任务路由接口：告警请求不再提交 `channels`、接受 `skipped` 响应并保留路由错误码；移除 tickd 渠道选择与保存，告警设置页改为只读展示 notify-hub 当前路由可用渠道及 `min_severity`
- `v0.12.0`：任务告警新增「成功时也发送通知」开关：API/数据库/运行快照新增 `alert_on_success`（默认关闭），成功终态可发送 `run_succeeded` 通知（notify-hub 使用 `info` 级别），并受任务告警总开关控制
- 下一版本（待发布）：新增失败任务池与每日异常汇总（迁移 `012_failure_pool.sql`、每日 notify-hub 汇总、签名一键操作确认页、Web UI 失败任务池页面和 `TICKD_PUBLIC_URL`/`TICKD_FAILURE_DIGEST_*` 配置；每日汇总默认关闭）
- DAG / 任务依赖：暂不排期，若后续确认将使用独立的工作流模型
