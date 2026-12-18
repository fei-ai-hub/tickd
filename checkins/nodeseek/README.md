# NodeSeek 每日签到

脚本使用浏览器 Cookie 调用 NodeSeek 的 `/api/attendance` 领取每日鸡腿。默认使用随机奖励（`random=true`），当天已签到会返回成功，不会重复领取。

NodeSeek 位于 Cloudflare 后面。服务端直连可能被判定为 `high risk action` 或返回挑战页；脚本会把这类情况明确报告为 `blocked`，不会误报签到成功。

## 文件

```text
checkins/nodeseek/checkin.py       # 签到脚本，仅标准库
checkins/nodeseek/plugin.json      # tickd 插件描述和自定义输入字段
checkins/nodeseek/test_checkin.py  # Cookie/响应解析单元测试
```

## 获取 Cookie

1. 浏览器登录 `https://www.nodeseek.com/`。
2. 打开开发者工具 → Network。
3. 刷新页面，选择任意 `www.nodeseek.com` 请求。
4. 复制 Request Headers 里的完整 `Cookie` 值，确保包含 `session`、`pjwt`、`smac`。

`session` 是 HttpOnly Cookie，只能在请求头里看到，不能用 `document.cookie` 复制。缺少 `session` 会一直处于未登录状态。

保存为一行，例如：

```text
session=...; pjwt=...; smac=...
```

Cookie 等同于账号登录状态，不要提交到 Git、不要发到聊天或日志。

## 本地/容器测试

```bash
# 只检查 Cookie 配置，不发送签到请求
NODESEEK_COOKIE='session=...; pjwt=...; smac=...' \
  python3 checkins/nodeseek/checkin.py --dry-run

# 实际签到（随机奖励）
NODESEEK_COOKIE='session=...; pjwt=...; smac=...' \
  python3 checkins/nodeseek/checkin.py

# 固定 5 鸡腿
NODESEEK_COOKIE='session=...; pjwt=...; smac=...' \
  python3 checkins/nodeseek/checkin.py --fixed

# 从文件读取，并输出 JSON
python3 checkins/nodeseek/checkin.py \
  --cookie-file /path/to/nodeseek.cookie \
  --json
```

也兼容环境变量 `NODESEEK_COOKIE_FILE` 和 `NODESEEK_RANDOM=false`（固定奖励）。`--dry-run` 只解析 Cookie，不会访问 NodeSeek。

## 退出码

| 退出码 | 状态 | 说明 |
|---|---|---|
| `0` | `success` / `already` | 签到成功或今日已签到 |
| `1` | `error` | 网络或接口异常，可稍后重试 |
| `2` | `cookie_invalid` / `config_error` | Cookie 失效或配置缺失，需要人工处理 |
| `3` | `blocked` | Cloudflare/风控拦截，需要浏览器验证或更换出口 |

## 部署到 tickd

把整个插件目录复制到 tickd 的签到目录：

```text
/data/jobs/checkins/nodeseek/checkin.py
/data/jobs/checkins/nodeseek/plugin.json
```

容器运行用户为 `10001:10001`，确保文件可读：

```bash
chown -R 10001:10001 /data/jobs/checkins/nodeseek
chmod 755 /data/jobs/checkins/nodeseek/checkin.py
chmod 644 /data/jobs/checkins/nodeseek/plugin.json
```

tickd Compose 已设置：

```text
TICKD_CHECKIN_DIR=/data/jobs/checkins
```

登录 Web UI → **签到** → NodeSeek：

1. 在 `NodeSeek Cookie` 输入框粘贴完整 Cookie。
2. 在「签到奖励」下拉框选择 `随机奖励（默认）` 或 `固定 5 鸡腿`。
3. 可选填写 `User-Agent`；留空使用内置 Chrome UA。
3. `User-Agent` 留空使用内置 Chrome UA；如果遇到 `high risk action`，可填入复制 Cookie 的浏览器 User-Agent。
4. 点击“保存并启用”。
5. 页面会创建/更新 `checkin-nodeseek` 任务，调度来自 `plugin.json`：
   - 每天 08:20 主检查
   - 每天 09:20 补触发
6. 点击“立即签到”可以手动验证；点击“运行记录”查看结果。

保存后 Cookie 写入 `TICKD_CHECKIN_DIR/.secrets/nodeseek/` 下以 `NODESEEK_COOKIE.` 为前缀的唯一文件（目录 `0700`、文件 `0600`），任务环境变量 `NODESEEK_COOKIE_FILE` 指向实际文件，脚本通过文件读取 Cookie。明文不会进入任务配置或运行快照。Web UI 和 API 都会把已保存的 Cookie 显示为 `***`；再次保存时留空会保留原值。

如果不用签到页面，也可以手动创建任务：

```json
{
  "command": "exec python3 /data/jobs/checkins/nodeseek/checkin.py --json",
  "shell": "/bin/sh",
  "workdir": "/data/work"
}
```

环境变量设置 `NODESEEK_COOKIE_FILE` 为任务详情中的实际 secret 路径（形如 `/data/jobs/checkins/.secrets/nodeseek/NODESEEK_COOKIE.<suffix>`；脚本也兼容 `NODESEEK_COOKIE` 或 `--cookie-file`），其余参数与页面创建的任务相同。

手动验证（使用 secret 文件时）：

```bash
cd /home/xpf/services/tickd
docker compose exec -u 10001 tickd \
  python3 /data/jobs/checkins/nodeseek/checkin.py \
  --cookie-file /data/jobs/checkins/.secrets/nodeseek/NODESEEK_COOKIE.<suffix> \
  --dry-run --json
```

确认 Cookie 可读后，去掉 `--dry-run` 再执行一次，或在签到页面点击“立即签到”。

## Cloudflare 与风控

NodeSeek 的签到接口受 Cloudflare 保护。常见结果：

- `200 {"success":true,"gain":5,...}`：签到成功。
- `500 {"success":false,"message":"今天已完成签到，请勿重复操作"}`：今日已签到，按成功处理。
- `403 {"success":false,"message":"high risk action"}`：请求被风控，返回 `blocked`（退出码 `3`）。
- `403` + `cf-mitigated: challenge` / `Just a moment...`：Cloudflare 挑战页，返回 `blocked`。

`blocked` 表示当前出口或 Cookie 未通过站点验证。可以尝试重新登录并更新 Cookie；如果仍然被拦截，说明该主机无法用纯 HTTP 完成签到，需要浏览器会话或更换出口。脚本不会把 `blocked` 当成成功，也不会在单次运行内盲目重试 POST。

## 注意事项

- NodeSeek 登录状态会过期（通常约 7–8 天），失效时任务返回退出码 `2`，需要在签到页面更新 Cookie。
- 脚本不处理登录密码、邮箱验证码或 Turnstile，只使用已有登录 Cookie。
- NodeSeek 每日签到在北京时间凌晨刷新，因此不建议安排在凌晨 0–2 点。
- 如果站点接口或响应格式变化，单元测试和 `--json` 输出可以帮助定位；`--dry-run` 只验证 Cookie 解析，不验证接口可用性。
- 脚本不会打印 Cookie，也不要把 Cookie 写进任务描述或日志。
