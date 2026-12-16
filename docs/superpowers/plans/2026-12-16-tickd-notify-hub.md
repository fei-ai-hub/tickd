# tickd 接入 notify-hub 告警实现计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 为 tickd 增加可通过管理员 Web 界面配置、发送密钥以 AES-256-GCM 加密落库的原生 notify-hub 告警目标，同时保留现有通用 Webhook 兼容。

**Architecture:** 在 `internal/secure` 实现与 notify-hub 一致的加密格式；启动配置新增 `TICKD_SECRET_KEY`；`store.Open` 持有 `secure.Cipher`，SQLite 新增 `alert_settings` 表保存 notify-hub 设置和发送密钥密文；`internal/alert` 扩展为 Webhook/notify-hub 多目标独立投递；`internal/service` 负责设置校验、密钥保留/替换和运行时更新 dispatcher；`internal/httpapi` 与 `web/` 新增管理员设置 API 和「告警设置」页。

**Tech Stack:** Go 1.27、Gin、modernc.org/sqlite、标准库 `crypto/aes` + `crypto/cipher`、原生 ES2020 Web UI、Playwright UI E2E。

**Spec:** `docs/superpowers/specs/2026-12-16-tickd-notify-hub-design.md`

## Global Constraints

- 主密钥 `TICKD_SECRET_KEY` / `TICKD_SECRET_KEY_FILE` 二选一且必填，必须是 32 字节（64 位十六进制或标准/base64url/raw 变体）；启动后从进程环境清除，不写入数据库、日志或 `compose.yaml`。
- 加密格式固定为 notify-hub 兼容的 AES-256-GCM + `enc:v1:<base64url(nonce||ciphertext)>`，`enc:v1:` 作为 AAD；随机 12 字节 nonce。
- 发送密钥只允许以 `enc:v1:` 密文保存在 `alert_settings.notify_hub_send_key`；非空明文或无法用当前主密钥解密的密文必须在启动时失败，不得回退明文。
- API/UI 永不返回真实发送密钥：已保存时 `send_key` 返回固定占位符 `***`，未保存时返回 `""`；更新时 `send_key` 省略、空字符串或 `***` 均表示保留已有密钥。
- `alert_settings` 表结构固定为：`id INTEGER PRIMARY KEY CHECK (id = 1)`、`notify_hub_enabled`、`notify_hub_url`、`notify_hub_channels`（JSON 字符串数组）、`notify_hub_send_key`、`notify_hub_timeout_seconds`（默认 25）、`updated_at`。
- notify-hub 请求：`POST <baseURL>/api/v1/notifications`，`X-API-Key: <send key>`，`Content-Type: application/json`，`Idempotency-Key: tickd-<event>-<run_id>`；`title` 为 `[tickd] <task_name> <event>` 且不超过 200 rune；`content` 不超过 100000 rune 并包含最多 4 KiB 日志尾部；`severity`：`run_failed`→`critical`、`run_interrupted`→`warning`、其他→`warning`；`channels` 至少 1 个、最多 100 个。
- 仅把 HTTP `201` 且响应 JSON `status == "success"` 视为成功；`partial`/`failed`/`processing`/缺失/非法响应不重试；`400/401/403/404/405/409/413` 及其他 4xx（除 `408`、`429`）不重试；`408/429/5xx`、网络错误、超时最多尝试 3 次并复用同一幂等键；退避 1s、2s，若数字 `Retry-After` 更大则采用之且上限 30s。
- 现有 Webhook 行为与 `TICKD_ALERT_WEBHOOK_*` 环境变量保持不变；不新增第三方 Go 依赖；不修改 notify-hub 仓库。
- 设置 API 仅管理员可访问；操作审计日志不记录发送密钥、URL 查询串或配置内容。

## Review Focus

1. 升级后缺少或使用错误主密钥时，服务必须启动失败并保留原数据库，不能覆盖密文或退回明文（Task 3 覆盖）。
2. 数据库中出现非 `enc:v1:` 的发送密钥明文或损坏密文时，启动必须拒绝而非尝试解密/恢复明文（Task 3 覆盖）。
3. 非 loopback HTTP 地址、带 userinfo/query/fragment 的 URL，或未勾选启用但带非法字段的配置被接受（Task 5 覆盖）。
4. 保存/读取设置或校验失败时把真实发送密钥回显到响应、错误信息或日志（Task 5、Task 6 覆盖）。
5. notify-hub 返回 `201` 但 `status=partial/failed` 被当成成功或错误重试，以及 `Retry-After` 被忽略（Task 4 覆盖）。

---

### Task 1: 加密原语 `internal/secure`

**Files:**
- Create: `internal/secure/cipher.go`
- Test: `internal/secure/cipher_test.go`

**Interfaces:**
- Consumes: Go 标准库 `crypto/aes`、`crypto/cipher`、`crypto/rand`、`encoding/base64`。
- Produces:
  - `const Prefix = "enc:v1:"`
  - `type Cipher struct { aead cipher.AEAD }`
  - `func NewCipher(key []byte) (*Cipher, error)`（key 必须恰好 32 字节）
  - `func IsEncrypted(value string) bool`
  - `func (c *Cipher) Encrypt(plaintext []byte) (string, error)`
  - `func (c *Cipher) Decrypt(value string) ([]byte, error)`

- [ ] **Step 1: 写失败测试**

创建 `internal/secure/cipher_test.go`，包含：

```go
func TestEncryptDecryptRoundTrip(t *testing.T) {
    key := bytes.Repeat([]byte{0x42}, 32)
    c, err := NewCipher(key)
    if err != nil { t.Fatal(err) }
    first, err := c.Encrypt([]byte("nh_send_secret"))
    if err != nil { t.Fatal(err) }
    second, err := c.Encrypt([]byte("nh_send_secret"))
    if err != nil { t.Fatal(err) }
    if !strings.HasPrefix(first, Prefix) || !IsEncrypted(first) { t.Fatalf("ciphertext = %q", first) }
    if strings.Contains(first, "nh_send_secret") { t.Fatal("ciphertext contains plaintext") }
    if first == second { t.Fatal("encryptions must use unique nonces") }
    got, err := c.Decrypt(first)
    if err != nil || string(got) != "nh_send_secret" { t.Fatalf("got=%q err=%v", got, err) }
}
```

再覆盖：错误主密钥解密失败；篡改密文末字节（解码 base64url 后翻转最后 1 字节再编码）解密失败；`NewCipher` 拒绝 16/31/33 字节；`Decrypt("plain")` 因缺少前缀失败；`nil` Cipher 调用返回错误。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/secure -v`
Expected: FAIL，`no non-test Go files` 或 `undefined: Prefix/NewCipher`。

- [ ] **Step 3: 实现 `internal/secure/cipher.go`**

参考 `/home/xpf/workspace/notify-hub/internal/secure/cipher.go`：`Prefix = "enc:v1:"`；`Encrypt` 生成 `c.aead.NonceSize()` 随机 nonce，`Seal(nil, nonce, plaintext, []byte(Prefix))`，输出 `Prefix + base64.RawURLEncoding.EncodeToString(nonce||sealed)`；`Decrypt` 要求前缀、`base64.RawURLEncoding.Strict()` 解码、拆分 nonce/ciphertext、`Open(nil, nonce, ciphertext, []byte(Prefix))`；所有错误使用 `fmt.Errorf` 包装且不包含明文。

- [ ] **Step 4: 运行测试确认通过**

Run: `go test ./internal/secure -v`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add internal/secure/cipher.go internal/secure/cipher_test.go
git commit -m "feat: add AES-256-GCM secret storage cipher"
```

---

### Task 2: 主密钥配置与 loopback 校验导出

**Files:**
- Modify: `internal/config/config.go`
- Test: `internal/config/config_test.go`
- Modify: `.github/workflows/ci.yml`

**Interfaces:**
- Consumes: `loadSecret(keyEnv, fileEnv string) (string, error)`（已有，支持 `_FILE` 与互斥校验）。
- Produces:
  - `config.Config.SecretKey []byte`
  - `func IsLoopbackHost(host string) bool`（导出现有 `isLoopbackHost` 行为，原调用点同步更新）
  - 内部 `func parseSecretKey(raw string) ([]byte, error)`

- [ ] **Step 1: 更新测试基础环境并写失败测试**

在 `config_test.go` 的 `setBaseEnv` 增加：

```go
t.Setenv("TICKD_SECRET_KEY", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
```

新增测试：

```go
func TestLoadSecretKeyHexAndBase64(t *testing.T) {
    setBaseEnv(t)
    cfg, err := Load()
    if err != nil { t.Fatal(err) }
    if len(cfg.SecretKey) != 32 { t.Fatalf("secret key len = %d", len(cfg.SecretKey)) }
    t.Setenv("TICKD_SECRET_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x7f}, 32)))
    cfg, err = Load()
    if err != nil || len(cfg.SecretKey) != 32 || cfg.SecretKey[0] != 0x7f { t.Fatalf("base64 key: cfg=%v err=%v", cfg.SecretKey, err) }
}
```

再增加测试：`TICKD_SECRET_KEY_FILE` 读取 600 文件并 trim 换行；缺失/空字符串失败；`KEY` 与 `KEY_FILE` 同时设置失败；64 位非法 hex/非 32 字节 base64 失败；`IsLoopbackHost("127.0.0.1")`、`IsLoopbackHost("localhost")` 为 true，`IsLoopbackHost("notify.example.com")` 为 false。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/config -run 'TestLoadSecretKey|TestIsLoopbackHost' -v`
Expected: FAIL，`SecretKey` 字段与 `IsLoopbackHost` 未定义。

- [ ] **Step 3: 实现配置解析**

在 `config.Config` 的密钥字段附近增加 `SecretKey []byte`。在 `Load()` 最前面（admin key 之前或之后均可）执行：

```go
secretKeyRaw, err := loadSecret("TICKD_SECRET_KEY", "TICKD_SECRET_KEY_FILE")
if err != nil { return Config{}, err }
if secretKeyRaw == "" { return Config{}, fmt.Errorf("TICKD_SECRET_KEY or TICKD_SECRET_KEY_FILE must be set") }
secretKey, err := parseSecretKey(secretKeyRaw)
if err != nil { return Config{}, err }
```

把 `SecretKey: secretKey` 写入 `cfg`。`parseSecretKey` 参考 notify-hub：trim 后若长度为 64 尝试 `hex.DecodeString`；否则依次尝试 `base64.StdEncoding`、`RawStdEncoding`、`URLEncoding`、`RawURLEncoding`，解码长度必须为 32；错误信息固定为 `"TICKD_SECRET_KEY must be 32 bytes encoded as 64 hex characters or base64"`。将 `isLoopbackHost` 重命名为 `IsLoopbackHost` 并更新 `Load` 中的调用。

在 `.github/workflows/ci.yml` 的 `API e2e smoke` 与 `UI e2e` 两次启动 tickd 的环境变量中分别增加：

```bash
TICKD_SECRET_KEY=00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff \
```

- [ ] **Step 4: 运行测试确认通过**

Run: `go test ./internal/config -v`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add internal/config/config.go internal/config/config_test.go .github/workflows/ci.yml
git commit -m "feat: load required secret key from environment or file"
```

---

### Task 3: 存储层加密初始化、`alert_settings` 迁移与设置读写

**Files:**
- Modify: `internal/store/sqlite.go`
- Create: `internal/model/alert_settings.go`（或追加到 `internal/model/model.go`）
- Create: `internal/store/migrations/007_alert_settings.sql`
- Create: `internal/store/alert_settings.go`
- Test: `internal/store/alert_settings_test.go`
- Modify call sites: `cmd/tickd/main.go`、`internal/store/store_test.go`、`internal/auth/auth_test.go`、`internal/httpapi/api_test.go`、`internal/runner/runner_test.go`、`internal/scheduler/scheduler_test.go`、`internal/service/service_test.go`

**Interfaces:**
- Consumes: `secure.NewCipher`、`secure.Cipher`、`secure.IsEncrypted`。
- Produces:
  - `type AlertSettings struct { NotifyHubEnabled bool; NotifyHubURL string; NotifyHubChannels []string; NotifyHubSendKey string; NotifyHubTimeoutSeconds int; UpdatedAt time.Time }`
  - `func Open(ctx context.Context, path string, secretKey []byte) (*SQLiteStore, error)`
  - `func (s *SQLiteStore) GetAlertSettings(ctx context.Context) (*model.AlertSettings, error)`
  - `func (s *SQLiteStore) SaveAlertSettings(ctx context.Context, settings *model.AlertSettings) error`

- [ ] **Step 1: 写失败测试并更新现有调用点**

新建 `internal/store/alert_settings_test.go`：

```go
var alertTestKey = []byte("01234567890123456789012345678901")

func TestAlertSettingsEncryptedAtRest(t *testing.T) {
    ctx := context.Background()
    path := t.TempDir() + "/alerts.db"
    st, err := Open(ctx, path, alertTestKey)
    if err != nil { t.Fatal(err) }
    defer st.Close()
    now := time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC)
    in := &model.AlertSettings{
        NotifyHubEnabled: true,
        NotifyHubURL: "https://notify.pfei.online",
        NotifyHubChannels: []string{"ops-mail", "ops-webhook"},
        NotifyHubSendKey: "nh_send_plain_secret",
        NotifyHubTimeoutSeconds: 25,
        UpdatedAt: now,
    }
    if err := st.SaveAlertSettings(ctx, in); err != nil { t.Fatal(err) }
    var raw string
    if err := st.db.QueryRowContext(ctx, `SELECT notify_hub_send_key FROM alert_settings WHERE id = 1`).Scan(&raw); err != nil { t.Fatal(err) }
    if !secure.IsEncrypted(raw) || strings.Contains(raw, "nh_send_plain_secret") { t.Fatalf("stored key = %q", raw) }
    got, err := st.GetAlertSettings(ctx)
    if err != nil || got.NotifyHubSendKey != "nh_send_plain_secret" ||
        len(got.NotifyHubChannels) != 2 || !got.NotifyHubEnabled || !got.UpdatedAt.Equal(now) {
        t.Fatalf("got=%+v err=%v", got, err)
    }
}
```

再增加测试：
- `TestAlertSettingsDefaults`: 新库 `GetAlertSettings` 返回 `Enabled=false`、`URL=""`、非 nil 空 channels、`TimeoutSeconds=25`、`SendKey=""`。
- `TestOpenRejectsPlaintextOrMismatchedAlertSecret`: 正常保存密文后，`UPDATE alert_settings SET notify_hub_send_key = 'plain-secret' WHERE id = 1` 并关闭，再用同 key `Open` 期望 error 包含 `not encrypted`；另起库保存密文后用错误 key `bytes.Repeat([]byte{0x99}, 32)` `Open` 期望 error 包含 `decrypt`。
- 更新现有所有 `store.Open` / `Open` 调用：`cmd/tickd/main.go` 传 `cfg.SecretKey`；各测试文件调用改为 `store.Open(ctx, path, []byte("01234567890123456789012345678901"))`（包内 `store_test.go` 用 `Open(ctx, path, []byte("01234567890123456789012345678901"))`）。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/store -run TestAlertSettings -v`
Expected: FAIL，`too many arguments in call to Open` 或 `alert_settings` 表不存在。

- [ ] **Step 3: 实现迁移和存储方法**

创建 `internal/store/migrations/007_alert_settings.sql`（内容严格使用 Global Constraints 中的表结构，`notify_hub_channels TEXT NOT NULL DEFAULT '[]'`，`notify_hub_timeout_seconds INTEGER NOT NULL DEFAULT 25`，`updated_at INTEGER NOT NULL`）。

`sqlite.go`：
- `SQLiteStore` 增加 `cipher *secure.Cipher`。
- `Open` 签名改为 `Open(ctx context.Context, path string, secretKey []byte)`；开头 `secretCipher, err := secure.NewCipher(secretKey)`，错误包装 `initialize data encryption: %w`。
- DSN 增加 `q.Add("_pragma", "secure_delete(1)")`。
- 构造 `s := &SQLiteStore{db: db, cipher: secretCipher}`；`migrate` 后调用 `if _, err := s.GetAlertSettings(ctx); err != nil { db.Close(); return nil, fmt.Errorf("validate alert settings: %w", err) }`，再做现有 `chmodDatabaseFiles`。

`alert_settings.go`：
- `GetAlertSettings` 查询 `id=1`；无行返回默认 `NotifyHubTimeoutSeconds:25, NotifyHubChannels: []string{}`。读取时 `json.Unmarshal` channels；非空 `notify_hub_send_key` 必须 `secure.IsEncrypted`，否则返回 `errors.New("alert settings secret is not encrypted")`，再用 `s.cipher.Decrypt` 并返回明文到内存结构。
- `SaveAlertSettings` 将 channels 序列化为 JSON；把 `NotifyHubSendKey` 非空值用 `s.cipher.Encrypt` 加密为密文（空字符串存空）；`INSERT ... VALUES (1, ...) ON CONFLICT(id) DO UPDATE SET ...`。
- 不对 DB 写入/日志输出明文密钥。

- [ ] **Step 4: 运行测试确认通过**

Run: `go test ./internal/store -v`
Expected: PASS（含全部既有 store 测试）。

- [ ] **Step 5: 提交**

```bash
git add internal/secure internal/model internal/store cmd/tickd/main.go \
  internal/auth/auth_test.go internal/httpapi/api_test.go internal/runner/runner_test.go \
  internal/scheduler/scheduler_test.go internal/service/service_test.go
git commit -m "feat: store encrypted alert settings in SQLite"
```

---

### Task 4: 多目标告警与 notify-hub 投递

**Files:**
- Modify: `internal/alert/alert.go`
- Create: `internal/alert/notifyhub.go`
- Modify: `internal/metrics/metrics.go`
- Test: `internal/alert/alert_test.go`、`internal/alert/notifyhub_test.go`

**Interfaces:**
- Consumes: 现有 `Payload`、`NewPayload`、`config.Config` 的 Webhook 字段。
- Produces:
  - `type NotifyHubConfig struct { BaseURL string; SendKey string; Channels []string; Timeout time.Duration }`
  - `func (d *Dispatcher) ConfigureNotifyHub(cfg *NotifyHubConfig)`
  - `func (d *Dispatcher) deliverWebhook(ctx context.Context, payload Payload) error`
  - `func (d *Dispatcher) deliverNotifyHub(ctx context.Context, payload Payload, cfg NotifyHubConfig) error`
  - 包内可替换测试 seam：`var waitBeforeRetry = func(ctx context.Context, delay time.Duration) bool`（默认等待 `delay` 或 ctx 取消，返回 false 表示取消）
  - `metrics.Metrics.AlertDeliveries` 标签改为 `{"target","result"}`，target 值为 `"webhook"` / `"notify_hub"`，result 为 `"success"` / `"failed"` / `"dropped"`

- [ ] **Step 1: 写失败测试**

创建 `internal/alert/notifyhub_test.go` 覆盖：

```go
func TestNotifyHubRequestFormat(t *testing.T) {
    // httptest server 捕获 path、headers、body，返回 201 {"status":"success"}
    // Dispatcher := New(config.Config{}, nil, nil)
    // d.ConfigureNotifyHub(&NotifyHubConfig{BaseURL: server.URL, SendKey: "nh_send_test", Channels: []string{"ops-mail","ops-webhook"}, Timeout: 2 * time.Second})
    // payload：Event run_failed, Task{ID:"task-1", Name:"backup", Type:"shell"}, Run{ID:"run-1", Status:"failed", Attempt:2, ExitCode:&1, DurationMS:1234}, LogTail:"line1\nline2"
    // 断言：POST /api/v1/notifications；X-API-Key=nh_send_test；Content-Type=application/json；
    // Idempotency-Key=tickd-run_failed-run-1；JSON title="[tickd] backup run_failed"；
    // severity="critical"；channels=["ops-mail","ops-webhook"]；content 含 task/run/exit_code 和 log tail；
    // metadata 含 source="tickd"、event、task_id、run_id、status、attempt、exit_code、duration_ms。
}
```

再增加：
- `TestNotifyHubSeverityAndTruncation`: `run_interrupted`→`warning`；构造 250 rune title 与超长 content 验证分别截断到 200/100000 rune；未知 event→`warning`。
- `TestNotifyHubResponseHandling`: 表驱动测试 `201 {"status":"success"}` 成功且访问 1 次；`201 {"status":"partial"}`、`201 {"status":"failed"}`、`201` 非法 JSON 各只访问 1 次且返回 error；`400`、`401`、`409` 只访问 1 次且返回 error。
- `TestNotifyHubRetriesAndRetryAfter`: 替换 `waitBeforeRetry` 记录 delay 并立即返回 true；`500` 连续失败时访问 3 次，记录 delay `[1s, 2s]` 且返回 error；`429` 带 `Retry-After: 7` 时记录 `[7s, 7s]`；每次请求 `Idempotency-Key` 相同。
- `TestNotifyHubRedirectNotFollowed`: 重定向到第二个 server；调用 `deliverNotifyHub` 返回 error 且目标 server 未命中。
- `TestNotifyHubRuntimeEnableAndBothTargets`: 先 `New(empty)` + `Start(ctx)`（`Enabled()==false`、`Enqueue` 返回 false）；随后 `ConfigureNotifyHub` 使 `Enabled()==true`、`Enqueue` 返回 true 并最终命中 server；另一测试同时配置 Webhook（500 失败）与 notify-hub（201 success），`Enabled()` 为 true，两个 server 都被访问；再 `ConfigureNotifyHub(nil)` 后 `Enabled()` 在 Webhook 也为空时变 false。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/alert -v`
Expected: FAIL，`NotifyHubConfig` / `ConfigureNotifyHub` / `deliverNotifyHub` 未定义；`metrics` 标签不匹配。

- [ ] **Step 3: 实现多目标协调与 notify-hub 客户端**

`internal/alert/alert.go`：
- 保留 `Payload`、`NewPayload`、队列容量 100 和丢弃最旧逻辑。
- `Dispatcher` 增加 `notifyHub atomic.Pointer[NotifyHubConfig]`（存储不可变副本）；`ConfigureNotifyHub(nil)` 清空；非 nil 复制 channels 并默认 `Timeout=25s` 后存入。
- `Start` 对非 nil Dispatcher 总是启动 worker；`Enabled()` 返回 Webhook URL 非空或当前 notify-hub 配置非 nil；`Enqueue` 先判断 `Enabled()`，队列满丢弃时按当前启用目标分别递增 `AlertDeliveries.WithLabelValues(target,"dropped")`。
- `deliver` 对每个启用目标并发执行 goroutine + `sync.WaitGroup`；每个 goroutine 内 `recover` 并记录日志/指标；成功记 `success`、失败记 `failed`；Webhook 目标保持原 HMAC、`User-Agent: tickd/0.1`、不跟随重定向、3 次重试、1s/2s 退避；保留现有 `func (d *Dispatcher) post(ctx context.Context, body []byte) error` 签名（既有 `TestWebhookRedirectIsNotFollowed` 直接调用），并抽出公共 `waitBeforeRetry`。
- `metrics.go`：`AlertDeliveries` 增加标签 `target`，Help 改为 `Alert delivery outcomes by target.`。

`internal/alert/notifyhub.go`：
- 请求体结构：`title/content/severity/metadata/channels`，JSON 字段名严格匹配；`metadata` 用 `map[string]any` 包含 Global Constraints 字段（可选 `exit_code`/`http_status` 仅在指针非 nil 时加入）。
- `buildNotifyHubNotification(payload Payload, channels []string)` 按映射规则生成标题/正文/严重级别/metadata；`content` 用固定多行摘要，尾部非空时追加 `\nlog tail:\n` + `payload.LogTail`；`truncateRunes` 按 rune 截断。
- `deliverNotifyHub` 使用 `http.Client{Timeout: cfg.Timeout, CheckRedirect: http.ErrUseLastResponse}`；每次请求 `reqCtx, cancel := context.WithTimeout(ctx, cfg.Timeout)`；设置 `X-API-Key`、`Content-Type`、`User-Agent`、`Idempotency-Key`。
- 响应读取上限 64 KiB；`201` 解码 `struct{ Status string `json:"status"` }`，仅 `success` 成功；非 201：`408/429/5xx` 返回可重试错误并解析数字 `Retry-After`（秒，上限 30s），其他 4xx 永久失败；网络/超时错误可重试。错误信息不得包含响应体全文或任何密钥。
- 最多尝试 3 次；每次失败后若可重试且非最后一次，计算 `delay = 1s/2s`，取 `max(delay, retryAfter)`，调用 `waitBeforeRetry(ctx, delay)`；ctx 取消立即停止。

- [ ] **Step 4: 运行测试确认通过**

Run: `go test ./internal/alert ./internal/metrics -v`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add internal/alert internal/metrics/metrics.go
git commit -m "feat: add notify-hub alert target with per-target delivery"
```

---

### Task 5: Service 告警设置校验、加密保留与运行时更新

**Files:**
- Create: `internal/service/alert_settings.go`
- Test: `internal/service/alert_settings_test.go`
- Modify: `internal/config/config.go`（仅当 Task 2 未导出 `IsLoopbackHost` 时需要；按 Task 2 已完成则无改动）

**Interfaces:**
- Consumes: `store.GetAlertSettings`、`store.SaveAlertSettings`、`alert.Dispatcher.ConfigureNotifyHub`、`config.IsLoopbackHost`。
- Produces:
  - `type AlertSettingsView struct { NotifyHubEnabled bool; NotifyHubURL string; NotifyHubChannels []string; NotifyHubTimeoutSeconds int; NotifyHubHasSendKey bool; UpdatedAt time.Time }`
  - `type SaveAlertSettingsInput struct { NotifyHubEnabled bool; NotifyHubURL string; NotifyHubChannels []string; NotifyHubTimeoutSeconds int; NotifyHubSendKey string }`
  - `func (s *Service) AlertSettings(ctx context.Context) (*AlertSettingsView, error)`
  - `func (s *Service) SaveAlertSettings(ctx context.Context, input SaveAlertSettingsInput) (*AlertSettingsView, error)`
  - `func (s *Service) ConfigureAlerts(ctx context.Context) error`

- [ ] **Step 1: 写失败测试**

创建 `internal/service/alert_settings_test.go`（测试 helper 中 `store.Open` 使用 32 字节测试主密钥；`newTestService` 已由 Task 3 更新）：

```go
func TestAlertSettingsSaveEncryptsAndRedacts(t *testing.T) {
    ctx := context.Background()
    svc, clk := newTestService(t)
    view, err := svc.AlertSettings(ctx)
    if err != nil || view.NotifyHubEnabled || view.NotifyHubTimeoutSeconds != 25 || view.NotifyHubHasSendKey {
        t.Fatalf("default view=%+v err=%v", view, err)
    }
    saved, err := svc.SaveAlertSettings(ctx, SaveAlertSettingsInput{
        NotifyHubEnabled: true,
        NotifyHubURL: "https://notify.pfei.online/",
        NotifyHubChannels: []string{"ops-mail", "OPS-MAIL", " ops-webhook "},
        NotifyHubTimeoutSeconds: 25,
        NotifyHubSendKey: "nh_send_plain_secret",
    })
    if err != nil { t.Fatal(err) }
    if !saved.NotifyHubEnabled || saved.NotifyHubURL != "https://notify.pfei.online" ||
        len(saved.NotifyHubChannels) != 2 || !saved.NotifyHubHasSendKey ||
        !saved.UpdatedAt.Equal(clk.T) {
        t.Fatalf("saved=%+v", saved)
    }
    // 再保存：留空与 "***" 保留已有密钥，替换为新密钥时 HasSendKey 仍为 true。
}
```

再增加：
- `TestAlertSettingsValidation`: 表驱动断言 400 ValidationError：enabled 缺 URL/缺 channels/缺 key（首次无已有密钥）；非绝对 URL、带 userinfo/query/fragment、非 loopback `http://notify.example.com`、loopback `http://127.0.0.1:8081` 允许；channels 超过 100、单项超过 200 字节、空项拒绝；timeout 0 归一为 25，4/301 拒绝，5/300 接受。
- `TestAlertSettingsUpdatesDispatcher`: 用 `alert.New(config.Config{}, nil, nil)` 构造 service（或直接设置 `svc.alerts`），保存启用配置后 `svc.alerts.Enabled()` 为 true；保存 disabled 且 Webhook 为空后 `Enabled()` 为 false。
- `TestConfigureAlertsLoadsStoredSettings`: 先直接通过 store/service 保存启用配置（含密钥），新建无 alerts 的 service 并调用 `ConfigureAlerts`，断言 alerts.Enabled() 与配置生效；错误密文场景由 store 测试覆盖。
- 保留密钥验证：保存一次 key1，再传空/`***` 保存后确认 store 中仍可用 key1（通过直接 `store.GetAlertSettings` 或 service 内调用 dispatcher 请求头验证）。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/service -run TestAlertSettings -v`
Expected: FAIL，`SaveAlertSettingsInput` 等方法未定义。

- [ ] **Step 3: 实现 service 方法**

`alert_settings.go`：
- `AlertSettings` 读取 store 设置，转换为 `AlertSettingsView`（`NotifyHubHasSendKey: settings.NotifyHubSendKey != ""`，channels copy 非 nil）。
- `SaveAlertSettings`：
  1. 读取 existing（保留已有密钥基础）。
  2. `sendKey := strings.TrimSpace(input.NotifyHubSendKey)`；若为空或 `"***"` 则 `sendKey = existing.NotifyHubSendKey`。
  3. `url := strings.TrimRight(strings.TrimSpace(input.NotifyHubURL), "/")`；非空时解析并校验 absolute http/https、host 非空、无 userinfo/query/fragment；非 loopback http 且 `!s.cfg.AlertAllowInsecureHTTP` 拒绝。错误使用 `invalid("notify_hub.url", ...)` 及上述精确消息。
  4. channels 清理：逐个 trim；拒绝空项；按小写去重；单项 `len([]byte(channel)) > 200` 拒绝；总数 >100 拒绝；启用时要求至少 1 个。
  5. timeout：`0`→`25`；范围 `5..300`。
  6. 启用时要求 URL 非空、channels 非空、sendKey 非空，缺一返回对应 `invalid("notify_hub.*", ...)`。
  7. 组装 `model.AlertSettings`，`UpdatedAt = s.clock.Now().UTC()`，调用 `s.store.SaveAlertSettings`；成功后若 `s.alerts != nil`：启用时 `ConfigureNotifyHub(&alert.NotifyHubConfig{BaseURL:url, SendKey:sendKey, Channels:channels, Timeout:time.Duration(timeout)*time.Second})`，否则 `ConfigureNotifyHub(nil)`；写日志 `"alert settings saved"` 仅包含 `notify_hub_enabled`、`notify_hub_channels`（数量）、`notify_hub_has_send_key`，不记录密钥。
  8. 返回视图。
- 抽出 `func validateNotifyHubSettings(enabled bool, rawURL string, channels []string, sendKey string, timeoutSeconds int, allowInsecure bool) (url string, cleanChannels []string, timeout int, err error)` 供 Save 与 Configure 共用，保证校验逻辑一致。
- `ConfigureAlerts`：读取 store 设置；启用时用同一校验函数校验（无效则返回错误导致启动失败），通过后构造 NotifyHubConfig（含已解密密钥）并 `ConfigureNotifyHub`；否则 `ConfigureNotifyHub(nil)`；错误包装返回。
- 校验消息与字段名按 Task 6 测试断言（见 Task 6）；字段统一 `notify_hub.url`、`notify_hub.channels`、`notify_hub.send_key`、`notify_hub.timeout_seconds`。

- [ ] **Step 4: 运行测试确认通过**

Run: `go test ./internal/service -v`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add internal/service/alert_settings.go internal/service/alert_settings_test.go
git commit -m "feat: manage alert settings with validation and encryption"
```

---

### Task 6: 管理员告警设置 API

**Files:**
- Create: `internal/httpapi/alert_settings.go`
- Modify: `internal/httpapi/router.go`
- Test: `internal/httpapi/alert_settings_test.go`

**Interfaces:**
- Consumes: `Service.AlertSettings`、`Service.SaveAlertSettings`、`doJSON` / `doSession` / `doLogin` 测试 helper。
- Produces:
  - `GET /api/v1/settings/alerts`（`adminOnly`）
  - `PUT /api/v1/settings/alerts`（`adminOnly`）
  - JSON 结构固定：`{"notify_hub":{"enabled":bool,"url":string,"channels":[]string,"timeout_seconds":int,"send_key":string,"updated_at":string}}`

- [ ] **Step 1: 写失败测试**

创建 `internal/httpapi/alert_settings_test.go`：
- 默认 GET（管理员 key）：200，`notify_hub.enabled=false`、`url=""`、`channels` 为非 null 空数组、`timeout_seconds=25`、`send_key=""`；响应体不含 `nh_send`。
- 未认证 GET：401；运维 key GET/PUT：403。
- 管理员 PUT 合法：

```go
body := map[string]any{"notify_hub": map[string]any{
    "enabled": true,
    "url": "https://notify.pfei.online/",
    "channels": []string{"ops-mail", "ops-webhook"},
    "timeout_seconds": 25,
    "send_key": "nh_send_plain_secret",
}}
```

  断言 200；响应 JSON 中 `send_key == "***"`、`url == "https://notify.pfei.online"`、`updated_at != ""`，原始响应体不含 `nh_send_plain_secret`；随后 GET 再次确认 `send_key == "***"`。
- PUT 保留密钥：第二次 PUT 省略 `send_key` 或传 `"***"`，返回 200 且 `send_key == "***"`；传新 key 后响应仍 `***`。
- 校验失败：`enabled=true` 且省略 `send_key`（新库）返回 400 `invalid_request`，响应不含任何假定密钥；未知字段（如 `notify_hub.typo`）返回 400；非法 URL、非 loopback HTTP 未开启 allow、超时越界返回 400。
- 会话 CSRF：`doLogin(t, router, testAdminUsername, testAdminPassword)` 获取 cookie+csrf；不带 `X-CSRF-Token` 的 PUT 返回 403 `csrf_invalid`；带 csrf 返回 200。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/httpapi -run TestAlertSettings -v`
Expected: FAIL，404 或类型未定义。

- [ ] **Step 3: 实现 API 路由与 handler**

`alert_settings.go`：
- DTO 定义严格匹配接口；`channels` 为空时输出 `[]` 而非 `null`。
- `getAlertSettings`：调用 `svc.AlertSettings`；`HasSendKey` 为 true 时 `SendKey="***"`，否则 `""`；`updated_at` 用 `formatTime`（零值输出空字符串并 `omitempty`）。
- `saveAlertSettings`：`bindJSON` 到嵌套请求结构（`DisallowUnknownFields` 由 `bindJSON` 保证）；调用 `svc.SaveAlertSettings`；返回更新后的 DTO。
- 保存成功记录审计日志：`h.logger.Info("alert settings updated", "auth_scope", authScopeFrom(c), "notify_hub_enabled", ..., "notify_hub_channel_count", ..., "notify_hub_has_send_key", ..., "request_id", requestIDFrom(c))`；不包含 URL、密钥或配置正文。
- `router.go` 在 `adminAPI` 增加：

```go
adminAPI.GET("/settings/alerts", h.getAlertSettings)
adminAPI.PUT("/settings/alerts", h.saveAlertSettings)
```

- [ ] **Step 4: 运行测试确认通过**

Run: `go test ./internal/httpapi -v`
Expected: PASS（含既有测试）。

- [ ] **Step 5: 提交**

```bash
git add internal/httpapi/alert_settings.go internal/httpapi/router.go internal/httpapi/alert_settings_test.go
git commit -m "feat: add admin alert settings API"
```

---

### Task 7: 启动顺序与密钥环境变量清理

**Files:**
- Modify: `cmd/tickd/main.go`

**Interfaces:**
- Consumes: `store.Open(ctx, path, cfg.SecretKey)`、`Service.ConfigureAlerts(ctx)`、`alert.Dispatcher.Start(ctx)`。
- Produces: 启动时先加载并校验 DB 告警设置、再启动告警 worker；`TICKD_SECRET_KEY` / `TICKD_SECRET_KEY_FILE` 从进程环境清除。

- [ ] **Step 1: 修改 main 启动流程**

按以下顺序调整 `run()`：

```go
st, err := store.Open(ctx, cfg.DBPath, cfg.SecretKey)
// ... existing lock/store handling ...
cfg.SecretKey = nil

alerts := alert.New(cfg, logger, m)
svc := service.New(st, cfg, clock.System{}, logger, m, state, alerts)
if err := svc.ConfigureAlerts(ctx); err != nil {
    return fmt.Errorf("configure alerts: %w", err)
}
alerts.Start(ctx)
```

删除原先先 `alerts.Start(ctx)` 再创建 `svc` 的顺序。`clearSecretEnv()` 列表增加：

```go
"TICKD_SECRET_KEY", "TICKD_SECRET_KEY_FILE",
```

- [ ] **Step 2: 编译与测试确认通过**

Run: `go build ./cmd/tickd && go test ./internal/... -count=1`
Expected: PASS，无编译错误。

- [ ] **Step 3: 提交**

```bash
git add cmd/tickd/main.go
git commit -m "feat: wire alert settings startup and secret env cleanup"
```

---

### Task 8: Web 管理界面「告警设置」页

**Files:**
- Modify: `web/index.html`
- Modify: `web/app.js`
- Modify: `web/style.css`
- Modify: `scripts/ui_test.mjs`

**Interfaces:**
- Consumes: `GET/PUT /api/v1/settings/alerts`、现有 `api()` helper、现有 `applyRole`/`showView`/`showLogin`。
- Produces：管理员可见 `#tab-alerts` 与 `#view-alerts`，表单控件 ID：`#alert-settings-form`、`#alert-notify-hub-enabled`、`#alert-notify-hub-url`、`#alert-notify-hub-channels`、`#alert-notify-hub-timeout`、`#alert-notify-hub-send-key`、`#alert-notify-hub-key-help`、`#alert-settings-error`、`#refresh-alerts-btn`。

- [ ] **Step 1: 添加 HTML 结构与样式**

`index.html`：
- 在导航 tabs 中增加：

```html
<button id="tab-alerts" class="tab" type="button" role="tab" aria-selected="false" aria-controls="view-alerts" hidden>告警设置</button>
```

- 在 `<main class="page">` 内增加独立 `<section id="view-alerts" role="tabpanel" aria-labelledby="tab-alerts" hidden>`，包含标题「告警设置」、说明「配置 notify-hub 告警目标；发送密钥加密保存到数据库」、刷新按钮，以及 `#alert-settings-form`，字段依次为：
  - checkbox `#alert-notify-hub-enabled`（启用 notify-hub 告警）
  - text `#alert-notify-hub-url`（通知基础地址，placeholder `https://notify.pfei.online`）
  - text `#alert-notify-hub-channels`（渠道，逗号分隔，placeholder `ops-mail, ops-webhook`）
  - number `#alert-notify-hub-timeout`（超时秒数，min=5 max=300 value=25）
  - password `#alert-notify-hub-send-key`（发送密钥，`autocomplete="new-password"`，初始为空）
  - 提示 `#alert-notify-hub-key-help`（默认 hidden，文字「已保存；留空保持不变。」）
  - `#alert-settings-error`（error role=alert hidden）和保存按钮。

`style.css` 复用现有 `.panel`、`.form-grid`、`.field`、`.checkbox`、`.actions` 样式；如需要仅增加 `.alert-settings-panel { max-width: 760px; }`。

- [ ] **Step 2: 添加 JS 逻辑并更新 UI 测试**

`app.js`：
- `showLogin` 重置告警设置表单：取消 checkbox、清空 URL/channels/key、timeout 设为 25、隐藏 error/key-help。
- `applyRole` 设置 `$('tab-alerts').hidden = !isAdmin()`。
- `startPolling` 跳过 `checkins` 与 `alerts` 视图。
- `showView`：非 admin 访问 `alerts` 回退 `tasks`；切换 `tab-alerts` active/aria-selected 与 `view-alerts` hidden；进入 `alerts` 时调用 `loadAlertSettings()`。
- 新增 `async function loadAlertSettings()`：调用 `api('/settings/alerts')` 填充字段；`send_key === '***'` 时清空输入框、placeholder 设「已保存，留空保持不变」、显示 `#alert-notify-hub-key-help`，否则 placeholder `nh_send_...`、隐藏提示；请求错误显示在 `#alert-settings-error`。
- 新增 `async function submitAlertSettings(event)`：阻止默认提交；解析 channels 为 `split(',').map(trim).filter(Boolean)`；请求体：

```js
{ notify_hub: {
  enabled: $('alert-notify-hub-enabled').checked,
  url: $('alert-notify-hub-url').value.trim(),
  channels,
  timeout_seconds: Number($('alert-notify-hub-timeout').value),
  send_key: $('alert-notify-hub-send-key').value,
} }
```

  调用 `api('/settings/alerts', { method: 'PUT', body })`；成功 toast「告警设置已保存」并重新加载；失败显示错误；`finally` 清空发送密钥输入框值。
- `bindEvents` 增加 `#tab-alerts` click、`#refresh-alerts-btn` click、`#alert-settings-form` submit。
- 发送密钥输入永不从响应回填，不写入任何浏览器存储。

`scripts/ui_test.mjs`：
- 管理员登录后断言 `#tab-alerts` 可见；点击后等待 `#view-alerts` 可见；断言初始 `#alert-notify-hub-enabled` 未选中、`#alert-notify-hub-timeout` 值为 `25`、`#alert-notify-hub-send-key` 为空。
- 填写 `https://notify.example.com`、`ops-mail, ops-webhook`、发送密钥 `nh_send_ui_test_secret`，勾选启用，等待 `PUT /api/v1/settings/alerts` 响应 200，断言响应 `send_key === '***'`、UI 输入框值已清空、`#alert-notify-hub-key-help` 可见；随后通过 API 将配置保存为 disabled（清理状态）。
- 后文运维登录处断言 `#tab-alerts` 为 hidden。

- [ ] **Step 3: 语法检查并运行完整 Go 测试**

Run: `node --check web/app.js && node --check scripts/ui_test.mjs && go test ./... -count=1`
Expected: PASS。

- [ ] **Step 4: 运行 UI E2E（按 CI 方式启动临时服务）**

启动临时 tickd（使用临时 `/tmp/tickd-ui-local` 目录，设置 `TICKD_ADMIN_KEY`、`TICKD_ADMIN_PASSWORD`、`TICKD_OPERATOR_PASSWORD`、`TICKD_SECRET_KEY=00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff`），执行：

```bash
TICKD_UI_URL=http://127.0.0.1:18080 \
TICKD_ADMIN_KEY=01234567890123456789012345678901 \
TICKD_ADMIN_USERNAME=admin TICKD_ADMIN_PASSWORD=test-admin-password-123 \
TICKD_OPERATOR_USERNAME=operator TICKD_OPERATOR_PASSWORD=test-operator-password-123 \
node scripts/ui_test.mjs
```

Expected: exit 0，无 pageerror/console error。

- [ ] **Step 5: 提交**

```bash
git add web/index.html web/app.js web/style.css scripts/ui_test.mjs
git commit -m "feat: add alert settings page to web UI"
```

---

### Task 9: 部署配置与文档

**Files:**
- Modify: `.env.example`
- Modify: `compose.yaml`
- Modify: `README.md`
- Modify: `docs/design.md`

**Interfaces:**
- Consumes: 已实现的 `TICKD_SECRET_KEY` / `_FILE` 配置、告警设置 API/UI、notify-hub 投递行为。
- Produces: 运维配置模板与文档同步，不引入新代码接口。

- [ ] **Step 1: 更新 `.env.example` 与 `compose.yaml`**

`.env.example` 在管理员密钥区域前增加：

```dotenv
# Required 32-byte master key for encrypting stored alert secrets.
# Generate with: openssl rand -hex 32
# Keep separate from database backups; losing it requires re-entering the notify-hub send key.
TICKD_SECRET_KEY=change-me
# Prefer Docker Secret or a 600 file in production:
# TICKD_SECRET_KEY_FILE=/run/secrets/tickd_secret_key
```

`compose.yaml` 的 `environment` 增加：

```yaml
TICKD_SECRET_KEY: "${TICKD_SECRET_KEY:-}"
TICKD_SECRET_KEY_FILE: "${TICKD_SECRET_KEY_FILE:-}"
```

不得加入发送密钥或 notify-hub 配置环境变量。

- [ ] **Step 2: 更新 `README.md`**

- 开头/特性/安全说明：说明失败告警支持通用 Webhook 与经 Web UI 配置的 notify-hub；notify-hub 发送密钥用 `TICKD_SECRET_KEY` 以 AES-256-GCM 加密存储，接口不返回明文。
- 配置表增加 `TICKD_SECRET_KEY`、`TICKD_SECRET_KEY_FILE`（含 32 字节 hex/base64 表示、升级前必须配置、丢失后需重新录入发送密钥）；把 `TICKD_ALERT_ALLOW_INSECURE_HTTP` 说明扩展到所有告警目标。
- 增加「配置 notify-hub 告警」小节：说明先在 notify-hub 管理台创建渠道与发送密钥，再登录 tickd Web 管理界面 →「告警设置」填写基础地址、渠道、超时和发送密钥；保存后立即生效；密钥不回填、不写入浏览器存储、不落明文；可选配置 `TICKD_SECRET_KEY_FILE`/Docker Secret。
- 部署/升级提示加入：升级到该版本前 `.env` 或密钥文件配置 `TICKD_SECRET_KEY`，并同步更新对应 `compose.yaml` 环境变量映射。

- [ ] **Step 3: 更新 `docs/design.md`**

至少更新以下位置并保持一致语义：
- 摘要/范围/架构与 D7：通用 Webhook 环境变量保留，新增可选原生 notify-hub 告警（通过 Web UI/API 配置，密钥加密存库）。
- 6.11 告警章节改名为 Webhook 与 notify-hub 告警：补充 notify-hub 接口契约、payload 映射、响应/重试规则、运行时更新、管理员设置 API 路径。
- 数据模型新增 `alert_settings` 表定义（与迁移一致）。
- 配置表增加 `TICKD_SECRET_KEY` / `TICKD_SECRET_KEY_FILE`，安全设计 10.2 增加 AES-256-GCM 密文存储、`enc:v1:` 格式、主密钥注入与丢失影响、`secure_delete(1)`、API 脱敏 `***`。
- 指标表 `tickd_alert_deliveries_total{target,result}`。
- 12.2 Compose 示例增加 `TICKD_SECRET_KEY` / `TICKD_SECRET_KEY_FILE` 映射。
- 目录结构增加 `internal/secure/`、告警设置相关说明；开放问题中旧的「告警契约是否需要兼容特定通知系统」更新为已实现 notify-hub 可选集成。

- [ ] **Step 4: 全量校验**

Run: `gofmt -l . && go vet ./... && go test -race ./... && git diff --check`
Expected: `gofmt -l .` 无输出；vet/test 通过；`git diff --check` 无输出。

- [ ] **Step 5: 提交**

```bash
git add .env.example compose.yaml README.md docs/design.md
git commit -m "docs: document notify-hub alert settings and secret key"
```
