# 签到插件字段类型扩展 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [x]`) syntax for tracking.

**Goal:** 通过插件 manifest 声明 `select`/`checkbox`/`default`/`options`，让额外参数获得正确控件、默认值和后端校验。

**Architecture:** `internal/checkin` 扩展 manifest 字段结构并校验；`internal/service` 在保存时统一规范化默认值和校验枚举/布尔；`internal/httpapi` 将字段元数据返回 Web UI；前端按类型渲染原生控件。NodeSeek 仅修改 manifest。

**Tech Stack:** Go 1.27.5 / Gin / SQLite / 原生 HTML/CSS/JS / Playwright。

**Spec:** `docs/superpowers/specs/2026-12-18-checkin-typed-fields-design.md`

## Global Constraints

- 不改变字段到环境变量的通用映射及 secret/file 文件语义。
- 后端必须做最终校验，不能只依赖前端控件。
- 旧 manifest 和旧任务配置保持兼容。
- 不引入前端或 Go 第三方依赖。

## Review Focus

- `select`/`checkbox` 默认值、空值、非法值、必填组合在 UI 与 API/服务层表现一致。
- `secret: true` 禁止 default 且不被新类型绕过，明文不进入任务配置/快照。
- 非 select 字段带 options、select 缺/重复 options、默认值不在 options 内必须被 manifest 加载拒绝。
- 旧任务缺少字段值时 UI 使用默认值，保存后正确写入 env。

---

### Task 1: Manifest 类型、校验与 NodeSeek manifest

**Files:**
- Modify: `internal/checkin/plugin.go`
- Test: `internal/checkin/plugin_test.go`
- Modify: `checkins/nodeseek/plugin.json`

- [x] Write failing manifest tests for select/options/default, checkbox/default, invalid options/defaults and NodeSeek typed fields.
- [x] Run targeted tests RED.
- [x] Implement `Option`, `Default`, validation rules.
- [x] Update NodeSeek manifest `NODESEEK_RANDOM` to `select` with options/default.
- [x] Run tests GREEN.

### Task 2: Service 保存/视图规范化与校验

**Files:**
- Modify: `internal/service/checkins.go`
- Test: `internal/service/checkins_test.go`

- [x] Write failing tests for default application, checkbox normalization/validation, select option validation, view field metadata.
- [x] Run targeted tests RED.
- [x] Implement field metadata in `CheckinField`/view and normalization/validation in `SaveCheckin`.
- [x] Run targeted tests GREEN.

### Task 3: HTTP DTO 与 Web UI

**Files:**
- Modify: `internal/httpapi/checkins.go`
- Test: `internal/httpapi/checkins_test.go`
- Modify: `web/app.js`, `web/style.css`, `scripts/ui_test.mjs`
- Add CI fixture under `scripts/fixtures/checkins/ui-fixture/` and update `.github/workflows/ci.yml` if needed.

- [x] Write failing HTTP test for `default`/`options` DTO + validation error.
- [x] Run RED, implement DTO, run GREEN.
- [x] Implement select/checkbox/default rendering/submission in UI.
- [x] Add UI E2E fixture test select/checkbox defaults/save; run locally if available / rely CI.
- [x] JS syntax check.

### Task 4: Docs and full verification

**Files:**
- Modify: `checkins/PLUGIN_GUIDE.md`, `docs/api.md`, `docs/design.md`, `checkins/nodeseek/README.md`, maybe `checkins/README.md`

- [x] Document field types/options/default and NodeSeek UI.
- [x] Run `make check`, `make test-race`, `make test-e2e`, `python3 scripts/check_release_version.py --version v0.8.0`, `git diff --check`.
- [x] Commit, request review, merge to `main`, push, verify CI.
