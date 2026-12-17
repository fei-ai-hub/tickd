# 告警设置渠道下拉选择 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 在 tickd「告警设置」中自动加载 notify-hub 可用渠道，并通过多选下拉框选择。

**Architecture:** tickd 后端新增管理员代理接口，使用已保存并解密的 notify-hub 地址与发送密钥调用 notify-hub `GET /api/v1/send/channels`；前端将该接口返回的渠道渲染为原生多选下拉框，并保留当前不可用的已保存渠道。

**Tech Stack:** Go 1.27.5 / Gin / SQLite；原生 HTML/CSS/JS；Python 3 测试；Playwright UI E2E。

**Spec:** `docs/superpowers/specs/2026-12-17-alert-channel-dropdown-design.md`

## Global Constraints

- 发送密钥不得出现在 API 响应、前端存储、页面 DOM 或日志中。
- 不改 notify-hub 接口；不引入前端第三方依赖。
- 已保存但当前不可用的渠道必须保留并标注，不得静默删除。
- 仅管理员可调用新接口；沿用 Cookie 会话 + CSRF（GET 只读）与 API Key 鉴权。

## Review Focus

- 上游 notify-hub 重定向可能把发送密钥转发到其他主机，必须禁止跟随重定向。
- 上游错误响应/错误文本不得包含发送密钥或完整响应体。
- 已保存渠道 ID 与新列表渠道名称匹配时不得重复或丢失选中状态。
- 首次配置尚未保存发送密钥时，渠道列表加载应给出明确提示且不阻塞保存 disabled 草稿配置。
- UI 切页/重新加载/登出时不得残留旧渠道选项或发送密钥。

---

### Task 1: Backend notify-hub channel listing

**Files:**
- Modify: `internal/alert/notifyhub.go`
- Modify: `internal/service/alert_settings.go`
- Modify: `internal/httpapi/alert_settings.go`
- Modify: `internal/httpapi/router.go`
- Modify: `internal/httpapi/response.go`
- Test: `internal/alert/notifyhub_test.go`
- Test: `internal/service/alert_settings_test.go`
- Test: `internal/httpapi/alert_settings_test.go`

**Interfaces:**
- `alert.ListNotifyHubChannels(ctx context.Context, baseURL, sendKey string, timeout time.Duration) ([]NotifyHubChannel, error)`
- `type NotifyHubChannel struct { ID, Name, Type string }` with JSON tags `id`, `name`, `type`
- `(*Service).ListNotifyHubChannels(ctx context.Context) ([]alert.NotifyHubChannel, error)`
- `GET /api/v1/settings/alerts/notify-hub/channels` → `200 {"items":[...]}`

- [ ] Write failing alert package tests for success, request method/path/header, no redirect, HTTP error, invalid body, secret not leaked.
- [ ] Run `go test ./internal/alert -run ListNotifyHubChannels` and confirm failure.
- [ ] Implement `ListNotifyHubChannels` with bounded response body, no redirects, sanitized errors.
- [ ] Write failing service tests for stored settings usage, unconfigured validation error, upstream error wrapping.
- [ ] Implement service method and `UpstreamError` mapping to `502 upstream_error`.
- [ ] Write failing HTTP tests for admin 200 / unauth 401 / operator 403 / upstream 502 and no key leakage.
- [ ] Implement handler/route/DTO and run targeted tests.

### Task 2: Web UI multi-select dropdown and existing-channel preservation

**Files:**
- Modify: `web/index.html`
- Modify: `web/style.css`
- Modify: `web/app.js`
- Test: `scripts/ui_test.mjs`

**Interfaces:**
- DOM controls: `#alert-notify-hub-channels-toggle`, `#alert-notify-hub-channels-summary`, `#alert-notify-hub-channels-dropdown`, `#alert-notify-hub-channels-options`, `#alert-notify-hub-channels-message`, `#alert-notify-hub-channels-refresh`
- API: `GET /api/v1/settings/alerts/notify-hub/channels`

- [ ] Add local mock notify-hub server in `scripts/ui_test.mjs` and update UI test assertions for auto load, multi-select, unavailable saved channel retained, save enabled, cleanup.
- [ ] Run UI test against old UI or inspect failure (TDD red).
- [ ] Replace channel text input with accessible multi-select dropdown and styles.
- [ ] Implement auto load after settings load/save, refresh button, unavailable option rendering, selection summary, outside/Escape close.
- [ ] Run UI test and verify green.

### Task 3: Documentation and verification

**Files:**
- Modify: `README.md`
- Modify: `docs/design.md`
- Modify: `docs/api.md` (if endpoint list/alert settings docs present)

- [ ] Update README/design/api docs for new endpoint and dropdown workflow.
- [ ] Run `make check`, `make test-race`, `make test-e2e`, UI E2E if environment available, `python3 scripts/check_release_version.py --version v0.6.1`, `git diff --check`.
- [ ] Commit on feature branch, merge to `main`, push, verify CI.
