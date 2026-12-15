# V2EX 每日签到

脚本通过浏览器 Cookie 访问 V2EX 的 `/mission/daily`，找到 `redeem?once=...` 后领取每日登录奖励。脚本是幂等的：当天已领取会直接返回成功，不会重复点击。

## 文件

```text
checkins/v2ex/checkin.py       # 签到脚本，仅标准库
checkins/v2ex/plugin.json      # tickd 插件描述和自定义输入字段
checkins/v2ex/test_checkin.py  # 解析逻辑单元测试
```

## 获取 Cookie

1. 浏览器登录 `https://www.v2ex.com/`。
2. 打开开发者工具 → Network。
3. 刷新页面，选择任意 `www.v2ex.com` 请求。
4. 复制 Request Headers 里的完整 `Cookie` 值。
5. 保存为一行，例如：

```text
A2=...; PB3_SESSION=...; V2EX_LANG=zhcn
```

如果账号启用了两步验证，`A2` Cookie 必须包含在内。

Cookie 等同于账号登录状态，不要提交到 Git、不要发到聊天或日志。

## 本地/容器测试

```bash
# 只检查页面和领取入口，不实际领取
V2EX_COOKIE='A2=...; PB3_SESSION=...' \
  python3 checkins/v2ex/checkin.py --dry-run

# 实际签到
V2EX_COOKIE='A2=...; PB3_SESSION=...' \
  python3 checkins/v2ex/checkin.py

# 从文件读取，并输出 JSON
python3 checkins/v2ex/checkin.py \
  --cookie-file /path/to/v2ex.cookie \
  --json
```

`--dry-run` 只读取 `/mission/daily`，不会请求领取接口。

## 退出码

| 退出码 | 状态 | 说明 |
|---|---|---|
| `0` | `success` / `already` | 签到成功或今日已领取 |
| `1` | `error` / `unknown` | 网络或页面异常，可稍后重试 |
| `2` | `cookie_invalid` / `config_error` | Cookie 失效或配置缺失，需要人工处理 |
| `3` | `not_available` | 尚未到奖励刷新时间，或页面改版 |

## 部署到 tickd

把整个插件目录复制到 tickd 的签到目录：

```text
/data/jobs/checkins/v2ex/checkin.py
/data/jobs/checkins/v2ex/plugin.json
```

容器运行用户为 `10001:10001`，确保文件可读：

```bash
chown -R 10001:10001 /data/jobs/checkins/v2ex
chmod 755 /data/jobs/checkins/v2ex/checkin.py
chmod 600 /data/jobs/checkins/v2ex/plugin.json
```

tickd Compose 已设置：

```text
TICKD_CHECKIN_DIR=/data/jobs/checkins
```

登录 Web UI → **签到** → V2EX：

1. 在 `V2EX Cookie` 输入框粘贴完整 Cookie。
2. 点击“保存并启用”。
3. 页面会创建/更新 `checkin-v2ex` 任务，调度来自 `plugin.json`：
   - 每天 09:30 主检查
   - 每天 10:30 补触发
4. 点击“立即签到”可以手动验证；点击“运行记录”查看结果。

保存后 Cookie 写入 `TICKD_CHECKIN_DIR/.secrets/v2ex/` 下以 `V2EX_COOKIE.` 为前缀的唯一文件（目录 `0700`、文件 `0600`），任务环境变量 `V2EX_COOKIE_FILE` 指向实际文件，脚本通过文件读取 Cookie。明文不会进入任务配置或运行快照。Web UI 和 API 都会把已保存的 Cookie 显示为 `***`；再次保存时留空会保留原值。

如果不用签到页面，也可以手动创建任务：

```json
{
  "command": "exec python3 /data/jobs/checkins/v2ex/checkin.py --json",
  "shell": "/bin/sh",
  "workdir": "/data/work"
}
```

环境变量设置 `V2EX_COOKIE_FILE` 为任务详情中的实际 secret 路径（形如 `/data/jobs/checkins/.secrets/v2ex/V2EX_COOKIE.<suffix>`；脚本也兼容 `V2EX_COOKIE` 或 `--cookie-file`），其余参数与页面创建的任务相同。

V2EX 的每日登录奖励通常在 **北京时间 08:00 后** 刷新，因此不建议安排在凌晨。脚本如果发现没有领取入口，会返回 `not_available`（退出码 `3`），不会误报成功。

手动验证（使用 Cookie 文件时）：

```bash
cd /home/xpf/services/tickd
docker compose exec -u 10001 tickd \
  python3 /data/jobs/checkins/v2ex/checkin.py \
  --cookie-file /data/jobs/checkins/.secrets/v2ex/V2EX_COOKIE.<suffix> \
  --dry-run --json
```

## 注意事项

- Cookie 会过期或触发 V2EX 的安全验证；失效时任务返回退出码 `2`，需要重新获取 Cookie。
- 脚本不处理 V2EX 验证码、登录密码或两步验证，只使用已有登录 Cookie。
- 如果 V2EX 页面结构变化，`--dry-run` 会返回 `unknown` 或 `not_available`，需要更新解析逻辑和测试用例。
