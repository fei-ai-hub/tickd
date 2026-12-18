# 签到插件开发规范

本文是 tickd 签到插件的开发、测试和部署规范。插件是宿主机上的可信代码，不是通过 API 上传的远程包。

## 1. 核心原则

- 一个站点一个目录：`checkins/<id>/`。
- 脚本只依赖 Python 3 标准库；tickd 镜像没有 pip，不能假设部署节点能安装第三方包。
- 凭据不进入 Git、运行快照或日志；任务配置中也不应出现明文（Cookie 使用 `file: true`）。
- 脚本必须幂等：当天已签到返回成功，不重复领取。
- 使用明确的退出码区分成功、可重试错误、配置错误和风控拦截。
- 插件文件不进入 tickd 镜像，部署时复制到 `TICKD_CHECKIN_DIR`。

## 2. 目录结构

```text
checkins/<id>/
├── plugin.json       # 必须，插件 manifest
├── checkin.py        # 入口脚本
├── test_checkin.py   # 单元测试，不访问网络
├── README.md         # 站点 Cookie 获取、测试、部署、排错
└── __init__.py       # 让 unittest discover 能递归发现测试
```

约定：

- `<id>` 必须匹配 `^[a-z0-9][a-z0-9_-]{0,31}$`。
- `plugin.json` 里的 `id` 可省略，省略时使用目录名；显式写了必须与目录名一致。
- 入口文件必须在插件目录内，不能是绝对路径或 `..`。
- 没有 `plugin.json` 的目录会被静默跳过；以 `.` 开头的隐藏目录也会跳过。
- 插件目录是可信代码，不能通过 API 上传；新增目录后下一次请求自动扫描，无需重启 tickd。

## 3. plugin.json

### 3.1 完整示例

```json
{
  "id": "example",
  "name": "Example",
  "description": "每天签到 Example，支持自定义 Cookie",
  "entry": "checkin.py",
  "interpreter": "python3",
  "args": ["--json"],
  "timeout_seconds": 120,
  "schedule": {
    "cron": "20 8,9 * * *",
    "timezone": "Asia/Shanghai"
  },
  "fields": [
    {
      "key": "EXAMPLE_COOKIE",
      "label": "Example Cookie",
      "type": "textarea",
      "placeholder": "session=...; token=...",
      "help": "浏览器登录后从 Network → Request Headers 复制完整 Cookie。Cookie 会保存到 0600 的 secret 文件，不进入任务配置。",
      "required": true,
      "secret": true,
      "file": true
    },
    {
      "key": "EXAMPLE_RANDOM",
      "label": "随机奖励",
      "type": "select",
      "options": [
        {"value": "true", "label": "随机奖励（默认）"},
        {"value": "false", "label": "固定奖励"}
      ],
      "default": "true",
      "help": "选择随机或固定奖励。",
      "required": false
    }
  ]
}
```

### 3.2 字段说明

| 字段 | 必填 | 默认值 | 说明 |
|---|---|---|---|
| `id` | 否 | 目录名 | 必须与目录名一致，匹配 `^[a-z0-9][a-z0-9_-]{0,31}$` |
| `name` | 是 | — | 页面显示名称，≤128 字节 |
| `description` | 否 | 空 | 页面描述，≤4096 字节 |
| `entry` | 是 | — | 插件目录内的相对路径，必须是普通文件 |
| `interpreter` | 否 | `python3` | 只允许 `[A-Za-z0-9_./-]` |
| `args` | 否 | 空 | 传给入口脚本的参数，每个 ≤1024 字节，不能含 NUL/CR/LF |
| `timeout_seconds` | 否 | `120` | 1–86400，且不能超过 tickd 的 `TICKD_MAX_TIMEOUT`（默认 3600 秒） |
| `schedule.cron` | 是 | — | 标准 5 字段 cron，≤256 字节 |
| `schedule.timezone` | 否 | `UTC` | IANA 时区，例如 `Asia/Shanghai` |
| `fields` | 否 | 空 | 自定义输入字段 |

`fields[]` 的约束：

| 字段 | 约束 |
|---|---|
| `key` | 合法环境变量名 `[A-Za-z_][A-Za-z0-9_]*`，不能以 `TICKD_` 开头，不能重复 |
| `label` | 必填 |
| `type` | 支持 `text`、`password`、`textarea`、`select`、`checkbox`；默认 `text` |
| `options` | 仅 `select` 支持；1~100 项，每项 `value`/`label` 必填且 `value` 不重复，各 ≤512 字节 |
| `default` | 可选默认值；≤4096 字节，不能含 NUL；`secret`/`file` 字段禁止设置 |
| `help` | ≤2048 字节 |
| `placeholder` | ≤512 字节 |
| `secret` | `true` 时 UI/API 显示 `***`；仅支持 `text`/`password`/`textarea` |
| `file` | 必须同时 `secret: true` |
| `required` | 必填字段不能为空；`checkbox` 必填表示必须为 `true` |

类型与默认值规则：

- `select`：`options` 至少 1 项；`default` 若提供必须等于某个 `option.value`；保存值必须属于 `options`（空值使用 `default`）
- `checkbox`：`default` 若提供只能是 `"true"` 或 `"false"`，省略时默认 `"false"`；UI 提交 `"true"`/`"false"`，保存时统一为小写字符串并写入环境变量
- `text`/`password`/`textarea`：保存值为空时使用 `default`
- 旧插件不写 `type`/`default`/`options` 时行为不变，默认 `type` 为 `text`
- Web UI 按字段类型自动渲染原生 `<select>` / 复选框 / 文本输入，后端仍执行最终校验；非法值返回 `400 invalid_request`（字段 `values.<key>`）。

manifest 必须是单个 JSON 对象，使用严格 JSON 解码，**不允许未知字段**。多写一个未知字段会导致整个插件被跳过，并在 API 的 `warnings` 中返回错误。

### 3.3 字段行为

- `secret: true`：页面和 API 显示 `***`；再次保存时发送空字符串或 `***` 会保留原值。
- `file: true`（必须同时 `secret: true`）：值写入 `TICKD_CHECKIN_DIR/.secrets/<plugin>/` 下以 `<key>.` 为前缀的唯一文件（目录 `0700`、文件 `0600`）；任务环境变量 `<KEY>_FILE` 指向实际文件。重新保存会生成新文件，任务更新成功后再删除旧文件。
- **Cookie、Token 等凭据一律使用 `secret: true` + `file: true`**。只写 `secret: true` 虽然 API 会脱敏，但明文仍会进入任务配置和运行快照。
- 非敏感字段（例如 `EXAMPLE_RANDOM`）会作为普通环境变量写入任务配置；留空时按 `default` 回填，没有默认值且非必填时不会写入，重新保存时会被移除。
- `***` 的保留语义只对 `secret` 字段有效；普通字段填 `***` 会按字面值保存。
- 删除签到任务不会自动删除 `.secrets/<plugin>/`；不再使用时手动删除。
- secret 文件内容不会自动追加换行；脚本读取后应 `strip()`。

## 4. checkin.py 规范

### 4.1 命令行参数

入口脚本至少支持：

```text
--json          输出单个 JSON 对象
--dry-run       只检查配置/页面，不执行领取动作
--cookie-file   从文件读取 Cookie，便于本地和容器内验证
--timeout       单次 HTTP 超时秒数
```

站点特有参数可以增加，例如 NodeSeek 的 `--fixed`。

凭据优先级建议：

1. `--cookie-file`
2. `<SITE>_COOKIE` 环境变量
3. `<SITE>_COOKIE_FILE` 环境变量

tickd 通过 `file: true` 创建的任务只会设置 `<KEY>_FILE`，不会设置明文 `<KEY>`。

### 4.2 输出

`--json` 输出单个 JSON 对象，至少包含：

```json
{
  "status": "success",
  "message": "签到成功",
  "checked_at": "2026-12-14T14:14:40+00:00"
}
```

可以增加 `gain`、`current`、`streak` 等业务字段。不要输出 Cookie、Token、完整请求头或响应头。

### 4.3 状态与退出码

| 退出码 | 状态示例 | 含义 |
|---|---|---|
| `0` | `success`、`already`、`would_checkin` | 成功、今日已签到或 dry-run |
| `1` | `error` | 网络、页面解析或服务端错误，可重试 |
| `2` | `cookie_invalid`、`config_error` | Cookie 失效或配置缺失，需要人工处理 |
| `3` | `blocked`、`not_available` | 风控/人工验证拦截，或尚未到刷新时间 |

站点可以按自身语义使用 `3`，但必须在站点 README 中写清楚。

### 4.4 幂等与重试

- 当天已签到必须返回 `0`，不能重复点击/重复 POST。
- 不要盲目重试非幂等 POST。签到接口大多没有事务，超时后应先核对状态，而不是连续重发。
- 区分可重试错误和永久错误：网络/5xx 可以是 `1`；Cookie 失效是 `2`；CF/风控是 `3`。
- 单次运行内不要自动重试 POST；依靠下一个 cron 或手动触发。
- check-in 任务默认 `max_attempts=1`，失败不会自动重试；建议在 manifest 中配置两个 cron 时间点，例如 08:20 和 09:20。

### 4.5 安全要求

- 不打印 Cookie、Token、完整请求头。
- 不把凭据放进 `args`、任务描述或 README 示例。
- 不在脚本里 `set -x` 或输出调试用的完整 HTTP 请求。
- 读取 secret 文件后只保留内存中的 Cookie 字符串，不写回日志。
- 对 Cloudflare/风控要单独识别为 `blocked`，不能当成普通网络错误，更不能当成成功。

## 5. 测试规范

- 使用 `unittest`，测试文件放在插件目录的 `test_checkin.py`。
- 测试不能访问真实网络；用 `mock.patch` 替换 `fetch`、`load_cookie` 等函数。
- 插件目录需要 `__init__.py`，否则 `python3 -m unittest discover -s checkins` 不会递归发现测试。
- 多个插件都有 `checkin.py` 时，不要直接 `import checkin`，否则 `sys.modules` 会串。使用唯一模块名：

```python
import importlib.util
import sys
from pathlib import Path

spec = importlib.util.spec_from_file_location(
    "example_checkin", Path(__file__).parent / "checkin.py"
)
checkin = importlib.util.module_from_spec(spec)
sys.modules[spec.name] = checkin
spec.loader.exec_module(checkin)
```

至少覆盖：

- Cookie 解析和清洗（前缀、引号、BOM、零宽字符、换行）。
- 成功、已签到、Cookie 失效、CF/风控、普通 5xx 的分类。
- 退出码映射。
- `--dry-run` 不发送请求。
- 站点特有开关（例如随机/固定奖励）。
- 网络异常和 HTTP 异常分支。

CI 会执行：

```bash
python3 -m py_compile checkins/*/checkin.py
python3 -m unittest discover -s checkins -p 'test_*.py'
go test -race ./...
```

## 6. 任务与调度

保存插件配置时，tickd 会创建/更新 `checkin-<id>` Shell 任务：

- `idempotent=true`
- `concurrency_policy=forbid`
- `misfire_policy=run_once`
- `max_attempts=1`
- `timeout_seconds` 来自 manifest
- 环境变量来自 `fields`
- 命令为 `exec '<interpreter>' '<plugin_dir>/<entry>' '<args...>'`
- Shell 为 `/bin/sh`，工作目录为 `TICKD_WORK_DIR`

调度注意：

- 建议配置两个 cron 时间点，间隔约 1 小时；第一次遇到瞬时网络/CF 问题，第二次还能补。
- 修改 `plugin.json` 的 cron 不会自动更新已创建任务的调度；已有任务以任务页面里的实际调度为准。需要改调度时在任务页面修改，或删除任务后重新保存插件。
- 删除插件目录不会删除 `checkin-<id>` 任务；不用了要在任务页面暂停/删除。
- 插件和任务通过 `checkin_sites` 映射表按任务 ID 关联，任务改名不会导致签到页失联。
- 删除任务时会同时删除映射；已写入的 secret 文件不会自动删除。
- 无法解析或校验失败的插件会被跳过，API 通过 `warnings` 返回错误，其他插件仍可正常加载。

## 7. 部署

插件不会打进 tickd 镜像。部署时把整个目录复制到：

```text
/data/jobs/checkins/<id>/
```

并确保容器用户 `10001:10001` 可读：

```bash
chown -R 10001:10001 /data/jobs/checkins/<id>
chmod 755 /data/jobs/checkins/<id>/checkin.py
chmod 644 /data/jobs/checkins/<id>/plugin.json
```

tickd Compose 已设置：

```text
TICKD_CHECKIN_DIR=/data/jobs/checkins
```

部署后：

1. 登录 Web UI → **签到**。
2. 填写 manifest 定义的字段。
3. 点击“保存并启用”。
4. 点击“立即签到”验证，或查看“运行记录”。

不需要重新构建镜像，也不需要重启 tickd。新增插件后下一次请求会自动扫描。

手动验证示例：

```bash
cd /home/xpf/services/tickd
docker compose exec -u 10001 tickd \
  python3 /data/jobs/checkins/<id>/checkin.py \
  --cookie-file /data/jobs/checkins/.secrets/<id>/<KEY>.<suffix> \
  --dry-run --json
```

## 8. 新插件检查清单

- [ ] 目录名符合 `^[a-z0-9][a-z0-9_-]{0,31}$`，`plugin.json` 的 `id` 与目录名一致。
- [ ] `entry` 在插件目录内，`interpreter` 和 `args` 合法。
- [ ] Cookie 字段使用 `secret: true` + `file: true`。
- [ ] 没有把 Cookie 写进 `args`、`description`、README 示例或测试。
- [ ] 脚本只依赖 Python 3 标准库。
- [ ] 支持 `--json`、`--dry-run`、`--cookie-file`。
- [ ] 当天已签到返回 `0`。
- [ ] CF/风控返回 `3`，不误报成功。
- [ ] 单次运行内不盲目重试非幂等 POST。
- [ ] 测试全部离线，覆盖成功/已签到/Cookie 失效/风控/5xx。
- [ ] `__init__.py` 存在，`unittest discover` 能发现测试。
- [ ] 站点 README 写清楚 Cookie 获取、部署路径、退出码和排错。
- [ ] 插件目录属主为 `10001:10001`，`checkin.py` 可读。
- [ ] `GET /api/v1/checkins` 无 `warnings`，插件显示为可配置。
- [ ] 保存后任务为 `checkin-<id>`，调度、超时和 secret 路径正确。

## 9. 参考实现

- `checkins/v2ex/`：Cookie 页面解析、领取入口、复核。
- `checkins/nodeseek/`：JSON API、CF/风控分类、固定/随机奖励、User-Agent 覆盖。
- `internal/checkin/plugin.go`：manifest 发现、校验、命令生成。
- `internal/service/checkins.go`：任务创建、映射、secret 文件、脱敏视图。
- `docs/api.md`：签到 API 契约。
- `docs/design.md`：签到页面和 `checkin_sites` 表设计。
