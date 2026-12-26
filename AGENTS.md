# tickd 项目 AI 协作约定

本文件补充组织规约，优先级低于 `fei-ai-hub/ai-develop` 中的组织级约定。

## 会话启动

- 每次新会话或新任务开始时执行 `~/.config/opencode/sync-skills.sh`，同步组织技能和文档；同步失败必须报告，不得静默跳过。
- 同步完成后对照同步下来的组织规约（`docs/*.md`）检查本项目是否满足；不符合项必须报告并按规约对齐，或在项目文档中记录经确认的例外。
- 修改共享技能仓库 `fei-ai-hub/ai-develop` 前必须取得用户明确确认。

## 项目概览

- 单机自托管定时任务执行系统：支持 Shell / HTTP 任务、5 字段 cron / interval / once 调度、超时重试、并发控制、运行历史与日志、通用 Webhook 与 notify-hub 告警，内置同源 Web 管理界面。
- 入口：`cmd/tickd`；业务代码：`internal/`；Web UI：`web/`；签到插件：`checkins/`；设计文档：`docs/design.md`；接口文档：`docs/api.md`。
- 版本：`v0.15.0`（应用版本 `0.15.0`）。应用版本号由 `Dockerfile` / `Makefile` / Compose build arg `VERSION` 注入，镜像 tag 为 `ghcr.io/fei-ai-hub/tickd:vX.Y.Z`。
- 默认分支为 `main`，受分支保护：禁止直接 push、force push 或删除，所有改动必须通过 PR 合入。

## 开发命令

```bash
make build          # 输出 bin/tickd
make check          # gofmt + go vet + go test + checkins/scripts 测试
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

## 分支与合并约定

- 从 `main` 切出 `feat/...`、`fix/...`、`ci/...`、`docs/...` 分支，推送后开 PR；不得直接向 `main` 推送，也不得 force push 或删除 `main`。
- PR 必须通过必需检查 `test`、`ui-e2e`，分支必须基于最新 `main`，并取得 1 次人工 Approve；仓库只允许 Rebase and merge。
- `fei-ai-hub-coding-bot` 提交的受控 PR（同仓库、非 draft、非发布 PR、未修改敏感路径、无 `needs-human-approval`）由本仓库薄入口 `.github/workflows/bot-automerge.yml` 调用组织 reusable workflow `fei-ai-hub/.github/.github/workflows/bot-automerge.yml@main`，在门禁全部通过后自动加上 `automerge` 标签并由 `fei-ai-hub-review-bot` 以 Rebase and merge 免人工 Approve 自动合并，必须同时满足：PR 自身 `ci.yml` 全部通过（`test`、`ui-e2e`）、`main` 最新提交的 `ci.yml` 同样通过且 PR 分支不落后；否则添加 `needs-human-approval` 标签并评论转人工 Approve。发布 PR 需由 `fei-ai-hub-release-bot` 创建且同时带 `release` 标签、分支 `release/vX.Y.Z`、标题 `chore(release): vX.Y.Z`（版本一致）才可由薄入口配置 `allowed_release_pr_authors: fei-ai-hub-release-bot[bot]` 自动合并；格式不完整/版本不一致的发布 PR、其他作者的发布 PR 不自动合并。修改 `.github/workflows/**`、`.github/actions/**` 或发布/CI 脚本（如 `scripts/verify_release_ci.py` 等）的 PR 不自动合并；人类 PR 和其他未列入白名单的 PR 也不自动合并。`automerge` 是门禁通过后的审计标记而非前置条件，存在 `needs-human-approval` 标签时禁止自动合并。自动合并还要求 PR 内所有 commit 的 author/committer 与 PR 作者一致（coding-bot PR 须归属 coding-bot[bot]，release-bot 发布 PR 须归属 release-bot[bot]），缺失或不一致时转人工。修改 `.github/workflows/**` 等敏感路径的 PR 不自动合并，必须人工审批；按组织规约该敏感路径允许由有 `Workflows` 权限的维护者提交/推送、coding-bot 创建 PR，但属于 commit/PR 身份一致性例外。
- Bot 不执行 Approve，不能绕过必需 CI、线性历史、禁止 force push 或删除限制；自动合并只调用 API 以 Rebase and merge 合并。组织 Actions 需配置并授权当前仓库 Variable `REVIEW_BOT_APP_ID`、Secret `REVIEW_BOT_PRIVATE_KEY`（`fei-ai-hub-review-bot` 的 App ID 与私钥，私钥不得写入仓库或日志）；薄入口通过 `allowed_pr_authors: fei-ai-hub-coding-bot[bot]` 允许 coding-bot PR，并通过 `allowed_release_pr_authors: fei-ai-hub-release-bot[bot]` 允许 release-bot 合法发布 PR，合并身份仍为 `fei-ai-hub-review-bot`，自动合并脚本与测试由组织 `.github` 仓库统一维护。
- 除上述受控 bot 自动合并外，Agent 不得自行批准或合并 PR，除非用户明确授权并符合分支保护规则；普通 PR 合并后只运行 `main` CI，不创建 tag、GitHub Release 或镜像。
- 只有特殊发布 PR 被合并且合并提交的 `main` CI 成功后，才允许进入自动打 tag 和发布流程。发布 PR 必须同时满足：带 `release` 标签、分支为 `release/vX.Y.Z`、标题为 `chore(release): vX.Y.Z`；发布 PR 必须更新版本声明文件（至少包括 `compose.dev.yaml`）。
- 版本号修改统一由手动触发的 `.github/workflows/bump-version.yml` 完成：`gh workflow run bump-version.yml --ref main -f version=vX.Y.Z`。workflow 调用 `scripts/bump_version.py` 更新全部当前版本声明并校验，使用组织级发布 Bot `fei-ai-hub-release-bot` 创建 `release/vX.Y.Z` 分支和带 `release` 标签、标题为 `chore(release): vX.Y.Z` 的发布 PR；workflow 本身不会自动 Approve、合并或打 tag，合法发布 PR 由自动合并流程在门禁通过后由 `fei-ai-hub-review-bot` 合并。组织 Actions 需配置 Variable `RELEASE_BOT_APP_ID` 与 Secret `RELEASE_BOT_PRIVATE_KEY`（私钥不得写入仓库或日志），并授权给使用发布流程的仓库。
- `auto-tag` workflow 只在 `main` push 修改 `compose.dev.yaml`（版本声明文件）时触发；普通 PR 合并不修改该文件，因此不会产生 auto-tag run 或 skipped run。发布 PR 仅在收到用户/维护者明确发布指令后创建和合并；不得由普通版本号变更或普通 PR 触发发布。

## 发布与安全约定

- 收到明确发布指令后，手动触发 `bump-version` workflow（`gh workflow run bump-version.yml --ref main -f version=vX.Y.Z`）自动更新版本声明并创建特殊发布 PR（`release` 标签、`release/vX.Y.Z`、`chore(release): vX.Y.Z`）；PR 由自动合并流程在 CI/门禁通过后由 `fei-ai-hub-review-bot` 合并（未满足自动合并条件时由人工审查、Approve 后合并）且该合并提交 `main` CI 成功后，`auto-tag` workflow 校验发布 PR 元数据、版本声明和 CI，自动创建 annotated tag `vX.Y.Z`，再显式触发 `release` workflow（`workflow_dispatch --ref vX.Y.Z`，tag push 仍兼容）；`release` workflow 校验 tag 存在且为稳定版 annotated tag、指向默认分支提交、仓库版本声明与 tag 一致、该提交 `ci.yml` push 运行中 `test`/`ui-e2e` 全部成功（未完成时最多等待 30 分钟）后，幂等确保非 draft、非 prerelease 的 GitHub Release 存在，并直接以 tag ref 调用组织 reusable workflow 发布 `vX.Y.Z` + `latest` 多架构镜像并校验 package Public；仅校验 tag 存在不够。
- **禁止自动发布 Release**：未收到用户/维护者明确发布指令前，不得触发 `bump-version` workflow、不得创建或合并发布 PR、不得创建或推送 `vX.Y.Z` tag、不得创建或发布 GitHub Release，也不得自动执行版本号升级提交；完成开发/修复后应停在 PR/默认分支并等待指令。收到明确指令后，发布 PR 合并 + main CI 成功触发的自动 tag 与 Release/镜像是授权的发布流程；普通 PR 合并、普通 push 或 `auto-tag` 条件不满足时不得创建 tag。
- 版本号和发布节奏遵循组织发布规约：使用语义化版本 `vMAJOR.MINOR.PATCH`（0.x 阶段 bug/安全/依赖修复为 PATCH，新功能/API/配置为 MINOR，行为变化、DB migration 或配置/API 不兼容为 MINOR）；纯文档、测试、CI 或无行为变化的内部重构不发版。预发布使用 `vX.Y.Z-rc.N` 并标记 prerelease，不更新 `latest`、不部署生产；已发布 tag 不可移动、删除或重打，发错版本用下一个 PATCH 修正。
- 版本号变更必须由 `scripts/bump_version.py` 同步更新 `README.md`、`AGENTS.md`、`Dockerfile`、`Makefile`、`compose.yaml`、`compose.dev.yaml`、`docs/design.md` 等声明，并通过 `python3 scripts/check_release_version.py --version vX.Y.Z` 校验；不得只改部分声明或改写历史版本记录。
- Release notes 按 `docs/release-notes-template.md` 编写：标题 `tickd vX.Y.Z`、分类小节、上一个 Release/tag 到当前 tag 的全部 commit（7 位短 SHA）、完整对比链接和镜像地址；tag push 或 `auto-tag` 触发 `release` workflow 时由 `scripts/generate_release_notes.py` 自动生成，已有 Release 不会被覆盖；可在 Release 尚未创建时用 `workflow_dispatch --ref vX.Y.Z` 传入自定义 `release_notes`。`release` job 使用 `release` GitHub Environment 便于管理员配置 required reviewers。
- 管理员密钥、Web UI 密码和 `TICKD_SECRET_KEY` 必须按高敏感凭据保管，不写入日志、数据库明文、Compose 或 Git；改动鉴权、限流、SSRF、加密存储、告警或任务删除逻辑时同步更新测试和文档。
- 不修改已发布 tag；不对共享分支 force push；不跳过 CI 直接合并。
