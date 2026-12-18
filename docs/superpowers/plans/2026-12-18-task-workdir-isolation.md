# 任务级独立工作目录 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 每个 Shell 任务默认使用 `<TICKD_WORK_DIR>/tasks/<task-id>` 独立持久工作目录。

**Architecture:** Shell executor 根据运行快照 TaskID 派生并校验默认工作目录；旧配置中的根目录 `workdir` 在运行时映射为任务目录；显式子目录覆盖保持兼容；删除任务清理自动目录。

**Tech Stack:** Go 1.27.5 / SQLite / Gin；现有 `go test` 与 Makefile。

**Spec:** `docs/superpowers/specs/2026-12-18-task-workdir-isolation-design.md`

## Global Constraints

- 默认目录固定为 `<TICKD_WORK_DIR>/tasks/<task-id>`，必须进行路径归属校验。
- 不改 HTTP 任务、不改调度/重试/告警语义、不引入新依赖。
- 旧任务的根目录 `workdir` 必须自动视为默认任务目录，不能继续共享根目录。
- 显式自定义子目录保留且不自动删除。

## Review Focus

- 恶意或异常 TaskID 不得逃逸 `TICKD_WORK_DIR`。
- `workdir` 带尾斜杠/相对形式等规范化后等于根目录时必须识别为旧默认。
- 同一任务重试/重跑必须继续使用同一目录。
- Checkin 再次保存不应重新写入根目录 `workdir`。
- 删除任务只能清理自动任务目录，不能误删用户显式子目录。

---

### Task 1: Executor 默认任务目录

**Files:**
- Modify: `internal/executor/shell.go`
- Test: `internal/executor/executor_test.go`

**Interfaces:**
- `TaskWorkdir(workdirRoot, taskID string) (string, error)`
- `resolveShellWorkdir(workdirRoot string, snapshot model.RunSnapshot, cfg ShellConfig) (string, error)`

- [ ] Write failing executor tests for different-task isolation, same-task persistence, legacy root mapping, explicit subdir, unsafe TaskID.
- [ ] Run `go test ./internal/executor -run TestShellExecutor.*Workdir -count=1` and observe RED.
- [ ] Implement `TaskWorkdir` and `resolveShellWorkdir`; use in `ShellExecutor.Execute`.
- [ ] Re-run targeted tests GREEN.

### Task 2: Checkin 生成器与删除任务清理

**Files:**
- Modify: `internal/service/checkins.go`
- Modify: `internal/service/tasks.go`
- Test: `internal/service/checkins_test.go`
- Test: `internal/service/service_test.go` or new `internal/service/workdir_test.go`

- [ ] Add failing test asserting generated checkin shell config has empty `workdir`.
- [ ] Change checkin config generation to omit `workdir`.
- [ ] Add failing test that deleting task removes auto task workdir but preserves explicit custom dir.
- [ ] Update `DeleteTask` to remove auto workdir with warning on failure.
- [ ] Run targeted service tests GREEN.

### Task 3: Docs and full verification

**Files:**
- Modify: `README.md`
- Modify: `docs/api.md`
- Modify: `docs/design.md`

- [ ] Document default `<TICKD_WORK_DIR>/tasks/<task-id>`, legacy root mapping, explicit subdir override, deletion cleanup, checkin behavior.
- [ ] Run `make check`, `make test-race`, `make test-e2e`, `python3 scripts/check_release_version.py --version v0.7.0`, `git diff --check`.
- [ ] Commit, request code review, merge to `main`, push, verify CI.
