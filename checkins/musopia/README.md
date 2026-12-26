# Musopia（音乐乌托邦）每日签到

脚本使用浏览器 Cookie 访问 Musopia（音乐乌托邦，`https://www.musopia.vip/attendance.php`）完成每日签到。该站点使用 NexusPHP，当前签到页属于 GET 直接签到的旧式/定制方式：请求 `/attendance.php` 本身就会触发签到并返回结果页，没有「立即签到」POST 表单。

脚本是幂等的：当天已签到页面返回成功，不会误报成功。由于 GET 签到页有副作用，`--dry-run` 只校验 Cookie 和配置，不会请求签到页。

## 文件

```text
checkins/musopia/checkin.py       # 签到脚本，仅标准库
checkins/musopia/plugin.json      # tickd 插件描述和自定义输入字段
checkins/musopia/test_checkin.py  # Cookie/页面解析单元测试
```

## 获取 Cookie

1. 浏览器登录 `https://www.musopia.vip/`。
2. 打开开发者工具 → Network。
3. 刷新页面，选择任意 `www.musopia.vip` 请求。
4. 复制 Request Headers 里的完整 `Cookie` 值，例如 `c_secure_pass=...; PHPSESSID=...`。不同站点/会话的 Cookie 字段可能不同，脚本不强制要求特定字段名。
5. 保存为一行，粘贴到 tickd 签到页的 `Musopia Cookie` 输入框。

Cookie 等同于账号登录状态，不要提交到 Git、不要发到聊天或日志。脚本不会打印 Cookie。

## 本地/容器测试

```bash
# 只校验 Cookie 和配置，不发送签到请求（不会实际签到）
MUSOPIA_COOKIE='c_secure_pass=...; PHPSESSID=...' \
  python3 checkins/musopia/checkin.py --dry-run

# 实际签到（GET attendance.php 会立即触发当日签到）
MUSOPIA_COOKIE='c_secure_pass=...; PHPSESSID=...' \
  python3 checkins/musopia/checkin.py

# 从文件读取，并输出 JSON
python3 checkins/musopia/checkin.py \
  --cookie-file /path/to/musopia.cookie \
  --json
```

也兼容环境变量 `MUSOPIA_COOKIE_FILE` 和 `MUSOPIA_USER_AGENT`。`--dry-run` 不访问网络，因此不能在 dry-run 时验证 Cookie 是否仍然有效或页面是否已改版。

## 退出码

| 退出码 | 状态 | 说明 |
|---|---|---|
| `0` | `success` / `already` / `would_checkin` | 签到成功、今日已签到，或 dry-run 配置校验通过 |
| `1` | `error` | 网络、5xx、页面结构变化等异常，可稍后重试 |
| `2` | `cookie_invalid` / `config_error` | Cookie 失效、跳转登录页或配置缺失，需要人工处理 |
| `3` | `blocked` / `not_available` | Cloudflare、验证码、人机验证或风控拦截，或站点未开放签到 |

成功时会尽力解析并展示「第 N 次签到」「连续 M 天」「本次获得 X 魔力值」等信息。

## 部署到 tickd

把整个插件目录复制到 tickd 的签到目录：

```text
/data/jobs/checkins/musopia/checkin.py
/data/jobs/checkins/musopia/plugin.json
```

容器运行用户为 `10001:10001`，确保文件可读：

```bash
chown -R 10001:10001 /data/jobs/checkins/musopia
chmod 755 /data/jobs/checkins/musopia/checkin.py
chmod 644 /data/jobs/checkins/musopia/plugin.json
```

tickd Compose 已设置：

```text
TICKD_CHECKIN_DIR=/data/jobs/checkins
```

登录 Web UI → **签到** → 音乐乌托邦 / Musopia：

1. 在 `Musopia Cookie` 输入框粘贴完整 Cookie。
2. 可选填写 `User-Agent`；留空使用内置 Chrome UA。
3. 点击“保存并启用”。
4. 页面会创建/更新 `checkin-musopia` 任务，调度来自 `plugin.json`：
   - 每天 08:20 主检查
   - 每天 09:20 补触发
5. 点击“立即签到”可以手动验证；点击“运行记录”查看结果。

保存后 Cookie 写入 `TICKD_CHECKIN_DIR/.secrets/musopia/` 下以 `MUSOPIA_COOKIE.` 为前缀的唯一文件（目录 `0700`、文件 `0600`），任务环境变量 `MUSOPIA_COOKIE_FILE` 指向实际文件，脚本通过文件读取 Cookie。明文不会进入任务配置或运行快照。Web UI 和 API 都会把已保存的 Cookie 显示为 `***`；再次保存时留空会保留原值。

手动验证（使用 secret 文件时）：

```bash
cd /home/xpf/services/tickd
docker compose exec -u 10001 tickd \
  python3 /data/jobs/checkins/musopia/checkin.py \
  --cookie-file /data/jobs/checkins/.secrets/musopia/MUSOPIA_COOKIE.<suffix> \
  --dry-run --json
```

确认配置可读后，去掉 `--dry-run` 再执行一次，或在签到页面点击“立即签到”。

## 排错

- **`cookie_invalid`（退出码 2）**：Cookie 过期或站点跳转到 `login.php`。重新登录站点，复制新的完整 Cookie 覆盖保存。
- **`blocked`（退出码 3）**：遇到 Cloudflare 挑战页、图片验证码、Turnstile/reCAPTCHA 等人工验证。脚本不会尝试绕过，也不会误报成功；请在浏览器中手动签到或更换出口后再试。
- **`error`（退出码 1）**：网络超时、5xx 或页面结构变化。先查看运行日志确认状态码；如果是页面改版，需要更新解析逻辑和离线测试。
- **不要用 `--dry-run` 验证 Cookie 有效性**：为避免实际签到，dry-run 不会请求 `/attendance.php`。

## 注意事项

- 本次实现针对 Musopia 当前的 GET 签到页面；如果站点未来改为 POST「立即签到」表单或启用验证码，需要按新页面更新脚本、测试和 README。
- 脚本不处理账号密码、登录验证码、补签操作或自动绕过人机验证，只使用已有登录 Cookie。
- 请确认目标站点规则允许通过脚本/Cookie 自动签到；如站点禁止自动化，请改用手动签到。
- 手动请求 `attendance.php` 会实际触发签到，排查时注意不要反复触发。
