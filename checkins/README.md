# 每日签到脚本

这个目录保存可由 tickd 调度的网站每日签到脚本。每个站点独立子目录，脚本默认只依赖 Python 3 标准库，不把 Cookie、Token 等凭据写入仓库。

完整的 manifest 校验、脚本、测试和部署规范见 [PLUGIN_GUIDE.md](PLUGIN_GUIDE.md)。

## 目录约定

```text
checkins/
├── README.md
├── musopia/
│   ├── checkin.py
│   ├── plugin.json
│   ├── test_checkin.py
│   └── README.md
├── nodeseek/
│   ├── checkin.py
│   ├── plugin.json
│   ├── test_checkin.py
│   └── README.md
└── v2ex/
    ├── checkin.py
    ├── plugin.json
    ├── test_checkin.py
    └── README.md
```

新增站点时：

1. 创建 `checkins/<site>/`。
2. 脚本命名为 `checkin.py`，支持 `--dry-run`、`--json` 和明确的退出码。
3. 添加 `plugin.json` 描述名称、入口、调度和自定义输入字段。
4. 凭据通过环境变量或 `--cookie-file` 读取，禁止提交到 Git。
5. 在站点 README 中写清楚 Cookie 获取、部署路径、tickd 任务配置和失败处理。
6. 如无第三方依赖，不要引入额外包；tickd 镜像内置 Python 3，但没有 pip 安装环境。

## 插件 manifest

`plugin.json` 示例：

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

`fields[].key` 会作为任务环境变量传给插件；支持 `text`、`password`、`textarea`、`select`（含 `options`/`default`）和 `checkbox`（`default` 为 `true`/`false`）；`secret: true` 的字段在 Web UI/API 中脱敏。`file: true`（必须同时 `secret: true`）会把值写入 `TICKD_CHECKIN_DIR/.secrets/<plugin>/` 下以 `<key>.` 为前缀的唯一文件，只把 `<KEY>_FILE` 路径传给任务，避免明文进入任务配置和运行快照。删除签到任务不会自动删除对应 secret 文件；不再使用时手动删除 `.secrets/<plugin>/`。`TICKD_CHECKIN_DIR` 默认 `./checkins`，生产 Compose 使用 `/data/jobs/checkins`。插件目录是宿主机可信文件，不会通过 API 上传。

## 部署到 tickd

checkins 不会自动进入 tickd 镜像。部署时把整个站点插件目录复制到 tickd 的持久化数据目录，例如：

```text
/data/jobs/checkins/v2ex/checkin.py
/data/jobs/checkins/v2ex/plugin.json
```

文件属主为容器运行用户 `10001:10001`，并确保 `checkin.py` 可读。tickd Compose 设置：

```text
TICKD_CHECKIN_DIR=/data/jobs/checkins
```

然后登录 Web UI → **签到**：

1. 页面自动发现插件并默认按插件标题折叠展示。
2. 点击站点标题展开描述、状态和自定义输入，填写 Cookie 等字段，点击“保存并启用”。
3. tickd 自动创建/更新 `checkin-<id>` Shell 任务，调度来自插件 manifest。
4. 点击“立即签到”或“运行记录”查看结果。

插件配置会写入对应任务的环境变量。`secret: true` 的字段在页面和 API 中脱敏，重新保存时留空会保留原值。check-in 任务使用 `idempotent=true`、`concurrency_policy=forbid`、`misfire_policy=run_once`，tickd 短暂停机后可以补执行一次。这些任务可通过现有任务页面继续管理，也会随 tickd 数据备份一起保存；备份本身应加密。

注意：任务创建后，修改 `plugin.json` 中的 cron 不会自动覆盖已有任务的调度；已有任务以任务页面中的实际调度为准。删除插件目录也不会删除已经创建的 `checkin-<id>` 任务，需要在任务页面暂停或删除。插件和任务通过数据库映射按任务 ID 关联，任务可以重命名，不会因为改名导致签到页失联。无法解析或校验失败的插件会被跳过，API 通过 `warnings` 字段返回加载错误，其他插件仍可正常使用。

## 退出码约定

| 退出码 | 含义 |
|---|---|
| `0` | 签到成功或今天已经签到 |
| `1` | 网络、页面解析或服务端错误，可重试 |
| `2` | 配置错误或 Cookie 失效，需要人工处理 |
| `3` | 站点要求人工验证、尚未到刷新时间或被风控拦截 |

脚本不要打印 Cookie，也不要把凭据写进日志。
