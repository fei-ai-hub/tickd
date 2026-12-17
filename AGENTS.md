# tickd 项目 AI 协作约定

本文件补充组织规约，优先级低于 `fei-ai-hub/ai-develop` 中的组织级约定。

## 会话启动

- 每次新会话或新任务开始时执行 `~/.config/opencode/sync-skills.sh`，同步组织技能和文档；同步失败必须报告，不得静默跳过。
- 同步完成后对照同步下来的组织规约（`docs/*.md`）检查本项目是否满足；不符合项必须报告并按规约对齐，或在项目文档中记录经确认的例外。
- 修改共享技能仓库 `fei-ai-hub/ai-develop` 前必须取得用户明确确认。

## 项目概览

- 单机自托管定时任务执行系统：支持 Shell / HTTP 任务、5 字段 cron / interval / once 调度、超时重试、并发控制、运行历史与日志、通用 Webhook 与 notify-hub 告警，内置同源 Web 管理界面。
- 入口：`cmd/tickd`；业务代码：`internal/`；Web UI：`web/`；签到插件：`checkins/`；设计文档：`docs/design.md`；接口文档：`docs/api.md`。
- 版本：`v0.6.0`（应用版本 `0.6.0`）。应用版本号由 `Dockerfile` / `Makefile` / Compose build arg `VERSION` 注入，镜像 tag 为 `ghcr.io/fei-ai-hub/tickd:vX.Y.Z`。
- 项目默认分支 `master` 是组织规约记录的遗留例外；发布 workflow 使用 `github.event.repository.default_branch` 获取默认分支，CI 的 push 触发分支按现状配置为 `master`，不要新增对分支名的硬编码假设。

## 开发命令

```bash
make build          # 输出 bin/tickd
make check          # gofmt + go vet + go test + checkins 测试
make test-race      # 竞态检测
make vulncheck      # govulncheck
make checkins-test  # 签到脚本编译与单元测试
make test-e2e       # 构建并启动临时实例运行 E2E 冒烟脚本
make release-check  # 校验仓库版本声明与 VERSION/tag 一致
```

- Go 版本固定为 `go.mod` 中的 `1.27.5`；不要在 CI 中改用 `latest`。
- 浏览器端到端测试：`scripts/ui_test.mjs`（Playwright，CI `ui-e2e` job）在全新数据库实例上运行，覆盖登录/强制改密、任务管理、运行详情与告警设置等关键 UI 路径；修改 `web/app.js` 后应同步维护并验证。
- 修复 bug 时先补能复现问题的测试。
- 不提交 `.env`、`data/`、`bin/`、SQLite 文件或测试生成的 `__pycache__`。

## 部署红线

- 生产部署只使用 `compose.yaml`，镜像必须是 `ghcr.io/fei-ai-hub/tickd:vX.Y.Z`。
- 部署节点只执行 `docker compose pull && docker compose up -d`。禁止 `git clone`、`docker build`、`docker compose build`、`--build` 或项目构建脚本。
- 本地开发使用 `compose.dev.yaml` 覆盖文件或 `make up`，不得把 `build:` 加回生产 `compose.yaml`。
- 持久化数据必须 bind mount 到宿主机目录，通过 `TICKD_DATA_DIR` 配置（仓库 compose 默认 `./data`，生产建议固定为 `/srv/tickd/data`）。禁止命名卷和匿名卷。
- 数据目录属主为容器用户 `10001:10001`。
- 升级默认必须保留现有数据库和数据目录内容；只有用户明确指示“不保留数据”时，才可重建、清空或丢弃现有数据。
- 升级前备份数据目录并记录备份路径；回滚只切回旧镜像，涉及不兼容迁移时同时恢复升级前数据备份。

## 发布与安全约定

- 发布使用组织 reusable workflow `fei-ai-hub/.github/.github/workflows/ghcr-publish.yml@main`。默认分支 push/PR 只运行 CI 测试（`test`/`ui-e2e`，本项目未启用 `:main` 开发镜像，不发布镜像）；稳定版发布采用 tag 驱动：维护者先提交版本号变更并推送默认分支，等待/通过 CI 后创建 annotated tag `vX.Y.Z` 并推送；tag push（或对已有 tag 手动 `workflow_dispatch --ref vX.Y.Z` 重跑）触发 `release` workflow，校验 tag 存在且为稳定版 annotated tag、指向默认分支提交、仓库版本声明与 tag 一致、该提交 `ci.yml` push 运行中 `test`/`ui-e2e` 全部成功（未完成时最多等待 30 分钟）后，幂等确保非 draft、非 prerelease 的 GitHub Release 存在，并直接以 tag ref 调用组织 reusable workflow 发布 `vX.Y.Z` + `latest` 多架构镜像并校验 package Public；仅校验 tag 存在不够。
- **禁止自动发布 Release**：未收到用户/维护者明确发布指令前，不得创建或推送 `vX.Y.Z` tag，不得创建或发布 GitHub Release，也不得自动执行发布版本号升级提交；完成开发/修复后应停在默认分支并等待指令。
- 版本号和发布节奏遵循组织发布规约：使用语义化版本 `vMAJOR.MINOR.PATCH`（0.x 阶段 bug/安全/依赖修复为 PATCH，新功能/API/配置为 MINOR，行为变化、DB migration 或配置/API 不兼容为 MINOR）；纯文档、测试、CI 或无行为变化的内部重构不发版。预发布使用 `vX.Y.Z-rc.N` 并标记 prerelease，不更新 `latest`、不部署生产；已发布 tag 不可移动、删除或重打，发错版本用下一个 PATCH 修正。
- 版本号变更必须同步更新 `README.md`、`AGENTS.md`、`Dockerfile`、`Makefile`、`compose.yaml`、`compose.dev.yaml`、`docs/design.md` 等声明，并通过 `python3 scripts/check_release_version.py --version vX.Y.Z` 校验。
- Release notes 按 `docs/release-notes-template.md` 编写：标题 `tickd vX.Y.Z`、分类小节、上一个 Release/tag 到当前 tag 的全部 commit（7 位短 SHA）、完整对比链接和镜像地址；tag push 触发时由 `scripts/generate_release_notes.py` 自动生成，已有 Release 不会被覆盖；可在 Release 尚未创建时用 `workflow_dispatch --ref vX.Y.Z` 传入自定义 `release_notes`。`release` job 使用 `release` GitHub Environment 便于管理员配置 required reviewers。
- 管理员密钥、Web UI 密码和 `TICKD_SECRET_KEY` 必须按高敏感凭据保管，不写入日志、数据库明文、Compose 或 Git；改动鉴权、限流、SSRF、加密存储、告警或任务删除逻辑时同步更新测试和文档。
- 不修改已发布 tag；不对共享分支 force push；不跳过 CI 直接合并。
