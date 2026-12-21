# tickd 版本自动化与发布 PR 设计

> 日期：2026-12-21
> 状态：已确认，待实施
> 相关约定：`release-conventions.md`、`project-conventions.md`

## 目标

在保留“发布 PR 必须人工 Approve/合并”的前提下，实现版本发布链路自动化：

- 维护者输入稳定版本号并手动触发 workflow；
- workflow 调用统一的版本修改脚本，自动更新仓库内所有版本声明；
- 自动创建特殊发布 PR（`release` 标签、`release/vX.Y.Z` 分支、`chore(release): vX.Y.Z` 标题）；
- PR 自动运行 CI，由维护者审查、Approve 并合并；
- 发布 PR 合并且 `main` CI 通过后，自动创建 annotated tag、触发 Release 和 GHCR 镜像发布；
- 普通 PR 合并不产生 `auto-tag` run，也不产生 skipped run；
- 生产 oci-jp 升级继续保留人工指令，不纳入本次自动化。

## 背景与现状

- 版本声明当前分散在 `README.md`、`AGENTS.md`、`Dockerfile`、`Makefile`、`compose.yaml`、`compose.dev.yaml`、`docs/design.md`，由 `scripts/check_release_version.py` 校验 10 项声明；README 还包含 `docker pull` 示例等当前版本引用。
- `main` 已启用分支保护：禁止直接 push、force push、删除，管理员同样受限；PR 需通过 `test`、`ui-e2e`，分支基于最新 `main`，取得 1 次人工 Approve，仅允许 Rebase and merge。
- 发布 PR 约定：`release` 标签、`release/vX.Y.Z` 分支、`chore(release): vX.Y.Z` 标题；发布 PR 合并且合并提交 `main` CI 成功后，`auto-tag` 自动创建 annotated tag 并触发 `release.yml`。
- 当前 `auto-tag` 旧实现监听 `pull_request: closed`，普通 PR 关闭时也会产生 `skipped` run；已讨论改为 `push: main` + 路径过滤，避免普通 PR 产生无意义 run。
- 仓库已有非管理员 GitHub App `wangdali-agent-bot`，可用于自动创建分支和 PR，使 PR 事件正常触发 CI；其私钥目前仅在本机，Actions Secrets 尚未配置。
- 当前发布版本变更依赖人工逐个文件修改，容易遗漏版本声明或误改历史记录，需要集中到脚本并由校验脚本兜底。

## 方案选择

| 方案 | 内容 | 结论 |
|---|---|---|
| A. 外部监控/轮询脚本 | 服务器常驻或定时轮询 GitHub，检测发布时机后修改版本号、创建 PR/打 tag | 不采用：需长期保存凭据、轮询延迟、单点故障、与 Actions 状态易不同步；且仍受分支保护限制 |
| B. 人工逐个修改版本文件 | 保持现状，人工修改所有版本声明后开 PR | 不采用：重复且易漏、容易改错历史记录 |
| C. 手动触发 workflow 调用版本脚本（已选） | 输入版本号，workflow 调用 `scripts/bump_version.py` 更新全部声明并创建发布 PR；PR 仍需人工 Approve/合并；合并后自动 tag/Release/发布 | 采用：符合人工发布确认和 PR 审查要求，版本修改集中、可测试，后续发布链自动 |
| D. 自动推断版本号并自动发版 | 根据 commit 类型或标签推断 major/minor/patch 并自动创建 PR/发布 | 本期不采用：规则复杂且误判代价高；本设计只接受人工输入稳定版本号 |

`auto-tag` 触发方式选择：**`push: main` + `paths: [compose.dev.yaml]`**（替代 `pull_request: closed`）。

- 发布 PR 必须更新 `compose.dev.yaml` 版本声明（由 `check_release_version.py` 强制），合并后可触发 `auto-tag`；
- 普通 PR 不修改该文件时不创建 `auto-tag` run/skipped run；
- 若普通 PR 意外修改了 `compose.dev.yaml`，会触发一次 `auto-tag`，但会因缺少 `release` 标签/分支/标题等校验失败，不会创建 tag 或发布；
- 不采用外部监控脚本，也不采用每次 PR 关闭都触发的 `pull_request: closed`。

## 设计

### 1. 版本修改脚本 `scripts/bump_version.py`

统一负责所有当前版本声明修改，不依赖人工逐文件编辑。

#### 命令行

```bash
python3 scripts/bump_version.py --version vX.Y.Z [--root .]
```

- 仅接受稳定版 `^v(\d+\.\d+\.\d+)$`，不接受预发布、轻量版本或非 semver 输入；
- 从当前仓库声明（如 `Makefile` 的 `VERSION ?=` / README 当前版本）读取当前版本；
- 目标版本必须严格高于当前版本，拒绝相等、降级；
- 只修改当前版本声明，保留历史版本记录（如 README 的版本规划条目、`docs/design.md` 历史实现说明）。

#### 修改位置与规则

| 文件 | 需要更新的当前声明 |
|---|---|
| `README.md` | `当前版本：\`X.Y.Z\``；`compose.yaml` 固定镜像 `vX.Y.Z`；`docker pull` 示例 `vX.Y.Z`；不修改历史版本规划条目 |
| `AGENTS.md` | 版本行 `vX.Y.Z` / 应用版本 `X.Y.Z` |
| `Dockerfile` | `ARG VERSION=X.Y.Z` |
| `Makefile` | `VERSION ?= X.Y.Z` |
| `compose.yaml` | `image: ghcr.io/fei-ai-hub/tickd:vX.Y.Z` |
| `compose.dev.yaml` | `image: tickd:X.Y.Z`、`VERSION: "X.Y.Z"` |
| `docs/design.md` | 顶部状态/版本行、compose 示例镜像 `vX.Y.Z`；不改历史版本总结段落 |

#### 校验与原子性

- 所有目标文件先读取、按固定模式构造新内容，并检查每处期望声明都存在且匹配唯一；任一处缺失或异常则报错，不写入任何文件；
- 写入后运行 `python3 scripts/check_release_version.py --version vX.Y.Z` 校验；失败时恢复原始文件内容并返回非零；
- 仅允许修改上述允许文件；输出修改文件列表；
- 不自动修改 release notes、历史版本段落或无关文档；
- 新增 `scripts/test_bump_version.py` 覆盖正常升级、所有声明替换、历史条目不变、非法/预发布/相等/降级版本、缺失声明失败且文件不变。

### 2. 手动版本发布 workflow `.github/workflows/bump-version.yml`

#### 触发与输入

```yaml
on:
  workflow_dispatch:
    inputs:
      version:
        description: "Stable release version (vMAJOR.MINOR.PATCH)"
        required: true
        type: string
```

GitHub UI 或命令行：

```bash
gh workflow run bump-version.yml --ref main -f version=v0.10.0
```

- 仅允许从 `refs/heads/main` 运行；其他 ref 直接失败；
- 使用并发组 `bump-version-${{ github.repository }}`、`cancel-in-progress: false`，避免并发创建分支；
- 不提供版本号自动推断；不提供预发布。

#### 凭据与身份

- 使用 GitHub App `wangdali-agent-bot` 的 Actions Secrets：
  - `RELEASE_BOT_APP_ID`
  - `RELEASE_BOT_PRIVATE_KEY`
- workflow 通过固定版本的 `actions/create-github-app-token`（不使用 `@main`/`latest`）生成仅限当前仓库的安装令牌；即使 App 已安装到多个仓库，令牌仍通过 `owner: fei-ai-hub`、`repositories: tickd` 限定为 `tickd`；
- 原因：Actions 默认 `GITHUB_TOKEN` 创建的分支/PR 事件不会触发新的 `ci.yml` workflow run，必须使用 GitHub App 令牌让 `pull_request` CI 正常触发；
- App 只需 Contents write、Pull requests write、Metadata read；当前 App 已具备这些权限（另有 Workflows write，本 workflow 不修改 workflow 文件）；
- 私钥只配置在 GitHub Actions Secrets，不写入仓库、日志或 workflow 文件；
- 保持 App 现有安装范围（当前包含 `tickd`、`.github`），不强制收窄到仅 `tickd`：后续可能扩展到其他组织仓库；每个 workflow 仍只请求其目标仓库范围的令牌。

#### 执行步骤

1. 校验 workflow 运行 ref 为 `main`，输入 `version` 符合稳定 semver；
2. 通过 GitHub API 检查目标 `vX.Y.Z` 对应的 tag、Release 不存在，`release/vX.Y.Z` 分支不存在，且不存在同 head 分支的开启 PR；存在则失败退出，不覆盖已有分支/tag；
3. 获取 GitHub App 令牌，检出最新 `main`（`fetch-depth: 0`、`fetch-tags: true`）；
4. 读取当前版本，确认目标版本更高；运行 `python3 scripts/bump_version.py --version vX.Y.Z`；再次运行 `scripts/check_release_version.py`；
5. 检查 `git diff` 仅包含允许的版本声明文件，且存在变更；`git diff --check` 通过；
6. 配置 git 作者为 `opencode <371774805+wangdali-agent-bot[bot]@users.noreply.github.com>`，提交 `chore(release): vX.Y.Z`；
7. 创建并推送分支 `release/vX.Y.Z`（使用 App token，不直接推 `main`）；
8. 使用 App token 创建 PR：
   - base：`main`
   - head：`release/vX.Y.Z`
   - title：`chore(release): vX.Y.Z`
   - body：自动生成的版本更新摘要、校验命令结果、后续人工 Approve/合并提示；
   - 使用 workflow 的 `GITHUB_TOKEN`（仅授予 `pull-requests: write`、`issues: write`）为 PR 添加 `release` 标签并重试确认标签已生效，避免要求扩展现有 GitHub App 的 Issues 权限；
9. 在 workflow summary 输出 PR URL；
10. 不 Approve、不合并、不创建 tag、不触发 `release.yml`；发布 PR 的审查和合并必须由维护者人工完成。

#### 失败与恢复

- 任一步骤失败均不修改或回滚已提交到远端的内容；已推送的分支需要维护者手动删除或复用；
- 若 PR 创建失败但分支已推送：可手动开 PR，或删除远端分支后重新触发 workflow；workflow 不 force push、不自动删除用户分支；
- 若 PR CI 失败：检查修复后重新推送或关闭 PR 重来；不会产生 tag/Release；
- 并发触发由 concurrency 串行，后一次会等待/排队，开始时会因分支已存在而失败，不会覆盖。

### 3. 发布 PR 审查与合并

保持现有分支保护不变：

- 发布 PR 由非管理员 `wangdali-agent-bot[bot]` 创建，作者不能自审；
- 维护者 `wangdali2233`（或其他管理员）审查、Approve；
- 必需检查 `test`、`ui-e2e` 通过；
- 仅允许 Rebase and merge；不自动合并，不放宽分支保护，不给 bot 管理员权限或分支保护绕过权限。

### 4. 合并后的自动发布链路

沿用并完善 `auto-tag` 自动触发方案（`push: main` + `paths: [compose.dev.yaml]`）：

1. 发布 PR 合并触发 `main` push；只有包含 `compose.dev.yaml` 变更的推送进入 `auto-tag` workflow；普通 PR 合并不会产生 `auto-tag` run/skipped run；
2. `auto-tag` 通过 GitHub API `GET /repos/{owner}/{repo}/commits/{sha}/pulls` 找到该提交关联的已合并 PR（`scripts/check_release_pr.py --commit-pulls`）；
3. 校验：同仓库、目标 `main`、PR 已合并、带 `release` 标签、`release/vX.Y.Z` 分支、`chore(release): vX.Y.Z` 标题、版本声明与输入版本一致；
4. 使用 `scripts/verify_release_ci.py` 等待该合并提交的 `main` push CI 中 `test`、`ui-e2e` 全部成功（最长 30 分钟，失败停止）；
5. 校验并创建 annotated tag `vX.Y.Z`：
   - tag 不存在时创建并推送；
   - tag 已存在时必须是同一提交的 annotated tag，可复用并继续触发 release；轻量 tag 或指向其他提交则失败；
6. 使用 `gh workflow run release.yml --ref vX.Y.Z` 触发现有 `release.yml`（Actions 默认 `GITHUB_TOKEN` 创建 tag 不会自动触发 tag push workflow）；
7. `release.yml` 继续校验 tag/版本/默认分支 CI，通过后幂等创建 GitHub Release 并发布 GHCR `vX.Y.Z` + `latest`；当前 `release` Environment 无 Required reviewers，因此发布不会暂停等待人工环境审批。

失败处理：

- main CI 失败：不创建 tag；修复 main 或重跑 CI 后由维护者处理；
- tag 已存在但不同提交/轻量 tag：失败，不移动已有 tag；
- 触发 `release.yml` 失败：tag 已创建，维护者显式 `gh workflow run release.yml --ref vX.Y.Z` 重跑；
- 已发布 tag 不可变，由现有 tag 规则集禁止删除/移动。

### 5. 文档与组织规约

- tickd `AGENTS.md`、`README.md`：
  - 说明 `bump_version.py` 与 `bump-version.yml` 的手动发布方式、输入格式、需要配置的 Actions Secrets；
  - 明确发布 PR 仍需人工 Approve/合并；
  - 明确普通 PR 不触发 `auto-tag`，发布 PR 合并后所有发布流程自动完成；
- `ai-develop/docs/project-conventions.md`、`release-conventions.md`：
  - 允许维护者在明确发布指令后手动触发版本 PR workflow，由授权 GitHub App 创建特殊发布 PR；
  - 强调版本 PR 仍需人工审查合并，不能自动绕过分支保护；
  - 记录推荐的版本声明自动更新与 `auto-tag` 路径过滤做法，并同步本机配置；
- 新增仓库 Actions Secrets 配置说明（不写入密钥值）。

## 非目标

- 不实现版本号自动推断或基于提交的自动发版；
- 不自动 Approve/合并发布 PR，不绕过分支保护，不自动删除远端分支；
- 不自动升级 oci-jp 生产环境；
- 不实现外部服务器轮询/监控脚本；
- 不修改任务调度、执行器、告警、工作目录等业务逻辑；
- 不支持预发布版本自动流程（后续如需可扩展 `vX.Y.Z-rc.N` 规则）；
- 不自动改写历史版本规划/历史实现说明和 Release notes 正文。

## 涉及文件（实施阶段）

- 新增 `scripts/bump_version.py`
- 新增 `scripts/test_bump_version.py`
- 新增 `.github/workflows/bump-version.yml`
- 修改 `.github/workflows/auto-tag.yml`、`scripts/check_release_pr.py`、`scripts/test_check_release_pr.py`（若 PR #3 尚未合并，则一并纳入/基于其实现）
- 修改 `AGENTS.md`、`README.md`
- 更新 `ai-develop/docs/project-conventions.md`、`release-conventions.md` 并同步本机文档
- GitHub 仓库配置：添加 Actions Secrets `RELEASE_BOT_APP_ID`、`RELEASE_BOT_PRIVATE_KEY`（不写入 Git）

## 验证

- 单元测试：`python3 -m unittest discover -s scripts -p 'test_*.py'`，含 `bump_version` 全量测试；
- 本地检查：`make check`、`make test-race`、`make test-e2e`、`actionlint .github/workflows/*.yml`、`git diff --check`；
- 版本脚本用临时目录/副本验证：正确版本升级、历史条目不变、失败不落盘；
- 实施阶段不创建真实版本 tag/Release，不修改当前版本号；首次真实发布由维护者在明确发布指令后触发 workflow，验证 PR 创建、CI、人工合并及后续自动发布链路；
- 检查 GitHub 设置：分支保护仍要求 1 次人工 Approve、必需检查 `test`/`ui-e2e`、禁止直接 push/force push/删除；tag 规则集仍禁止移动/删除 `v*` tag；`release` Environment 如无 Required reviewers 则自动发布，否则需明确是否保留审批。

## 已确认决策

1. 使用 `scripts/bump_version.py` 统一完成所有当前版本号声明修改，并由 workflow 调用；
2. 版本 workflow 默认只创建发布 PR，不自动请求审查，也不自动启用 auto-merge；发布 PR 的审查、Approve 和合并由维护者人工完成；
3. Actions Secrets 名称采用 `RELEASE_BOT_APP_ID` 和 `RELEASE_BOT_PRIVATE_KEY`；
4. 版本号只接受稳定版 `vX.Y.Z`，本期不支持预发布；
5. 保持 `wangdali-agent-bot` 当前安装范围（`tickd`、`.github`），不强制收窄到仅 `tickd`，以便后续扩展到其他组织仓库；工作流令牌仍通过 `repositories: tickd` 限定在本次目标仓库。
