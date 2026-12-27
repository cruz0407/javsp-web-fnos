# 272 · JavSP 旧分支清理（2026-12-27）

范围：`C:/Users/CRUZ/javsp-web-fnos`，Orca repo `df7116a3-90dd-4ddd-8a34-6238e0ac27ab`。依照 `C:/Users/CRUZ/.orca/bots/bot/.agents/skills/local-workspace-cleanup/SKILL.md` 第 1–4、7 节盘点、分类、备份、删除和复核。以下为报告提交前快照，基准 `origin/main=c23e50de`，与 `git ls-remote --heads origin` 一致。

| 项目 | 前 | 后 | 删除 |
|---|---:|---:|---:|
| Git / Orca 工作区 | 9 | 9 | 0 |
| 本地已合并 / 未合并 | 71 / 36 | 22 / 36 | 49 |
| origin 已合并 / 未合并（不计 HEAD） | 5 / 6 | 1 / 6 | 4 |
| C: 可用（`df -h /c`） | 594G | 594G | 无可测净释放 |

`df -B1 /c` 可用 637,396,013,056 → 637,382,107,136 字节（全盘净减少 13.26 MiB，不能归因于清理）。工作区释放 0 B；仅删分支引用，提交仍由主线可达，未做 GC。未清理临时目录、侧栏、Bot 或对话。

## 工作区与保留判断

`orca bot work list`、`orca bot item list` 按已登记 Bot 检查：仅当前任务 working，无 queued。结合开放事项、`orca worktree ps` 和 `orca workspace cleanup preview --json`，9 项均 keep，无可删工作区。下表除主仓库外均在 `C:/Users/CRUZ/orca/workspaces/javsp-web-fnos/`，分支默认前缀 `cruz0407/`，大小取预览。

| 工作区 | 字节 | `origin/main..HEAD` 提交 | 状态 / 判断 |
|---|---:|---:|---|
| 主仓库 `main` | 639642413 | 0 | not-removable；1 项未跟踪，价值未判定，原样保留 |
| cleanup-merged | 未给出 | 0 | 当前 worker，waiting |
| astra-crawlers | 195676960 | 1 | waiting，独有文档 |
| astra-downloads | 195677955 | 1 | waiting，独有文档 |
| astra-logic | 195687066 | 1 | waiting，独有文档 |
| astra-security2 | 195668647 | 1 | waiting，独有文档 |
| astra-ui | 332709241 | 1 | waiting，独有文档目录变更 |
| security-audit-fallback | 198051154 | 1 | waiting，独有文档 |
| perf-benchmark | 334186125 | 2 | 分支 `264-perf-ci`；ignored-files，独有文档、脚本和 CI 变更 |

逐项检查 `git status --porcelain`（另查 `-uno`）、`git log --oneline origin/main..HEAD`、`git diff --stat HEAD` 和三点差异路径。全部 tracked 干净，非主工作区无未跟踪项。7 个未合并工作区的提交可能仍有用，保留原分支和目录；没有待删工作区需要 `tracked.patch` 或 `files/`，未复制主仓库未跟踪内容。

## 备份和删除记录

删除前备份到 `C:/Users/CRUZ/.orca/bots/bot/tmp/archived-worktrees-20261227/272-javsp-refs/`：`meta.txt` 为本地、远端跟踪引用及标签的完整 SHA 对照，`candidates.txt` 为本地候选，`history.txt` 为候选 reflog 提交 ID，共 17,623 字节。不是仓库副本；已验证全部被删引用的提交均在 `origin/main` 历史中，可据对照用 `git branch <本地分支名> <SHA>` 恢复本地引用。

本地：排除已检出、保护、近 24 小时更新、事项相关或不确定、reflog 有主线外提交者；逐个 `git branch -d` 成功，无强删。删除清单（49）：

```text
cruz0407/189-b8-perf
cruz0407/226-browse-prefetch
cruz0407/bakekujira
cruz0407/cetus
cruz0407/download-ux
cruz0407/eider
cruz0407/fix261-preview
cruz0407/full-audit
cruz0407/galeocerdo
cruz0407/halfgo-210-stills
cruz0407/halfgo-211
cruz0407/halfgo-212
cruz0407/halfgo-integrate
cruz0407/handshake-check
cruz0407/houndshark
cruz0407/integration-D
cruz0407/jabusfix-flare-check
cruz0407/javsp-link-pairing
cruz0407/javsp-merge-131
cruz0407/javsp-six-plots
cruz0407/main-batch-20261225b
cruz0407/memmon-fadvise
cruz0407/missav-crawler
cruz0407/plaice
cruz0407/pompano
cruz0407/preview-peak-opt
cruz0407/redhorse
cruz0407/ref-autoscan
cruz0407/ref-moviepilot
cruz0407/ref-silo
cruz0407/rudd
cruz0407/steelhead
cruz0407/stills-refresh-fix
cruz0407/tarpon
cruz0407/thresher
cruz0407/toadfish
cruz0407/tunicate
cruz0407/video-fp-cache
cruz0407/waste-fix-backend
cruz0407/waste-fix-frontend
cruz0407/workflow-ui
feat/health-scrape-tab
feat/manual-verify-E2
feat/smart-plan-inline
fix/210-ci-go-python-deps
integration/batch1-20261221
integration/library-discovery-return
integration/nasv2-manual-cross
preview/film-detail-v2
```

远端：GitHub 开放 PR 为 0，分支 API 均为非保护，实时 SHA 与跟踪引用及备份一致，逐项 `git merge-base --is-ancestor origin/<分支> origin/main` 成功。一次 `git push origin --delete`（禁用 followTags）删除以下 4 项，无失败或待重试项：

- `cruz0407/copepod` · `725d5cc5`
- `fix/discovery-scope-verify` · `79f1ccce`
- `integrate/237-240` · `c9a5e1da`
- `integration/batch1-20261221` · `a003826a`

## 保留与复核

本地已合并保留 22 项（无斜杠者除 `main` 外均省略 `cruz0407/`）：

- 主仓库及当前任务：`main`、`cleanup-merged`。本报告提交后当前分支将多 1 个未合并提交。
- 近期：`astra-security`、`fix271-crawlers`、`fix271-downloads`、`fix271-logic`、`fix271-security`、`fix271-ui`。
- 未结事项引用、提交重合或关联不确定：`164-A`、`166-A`、`170-A`、`171-A`、`171-B`、`feat/167-B-frontend`、`copy-jav321-fix`、`d77j-magnet-resolve`、`waste-audit`。`perf-benchmark` 与保留目录同名，保守跳过。
- reflog 有主线外提交：`189-a5-integrate`、`javsp-javlibfix-breaker`、`feat/fnos-incremental-sync`、`fix/164-B-fnos-writes`。

`git branch --merged origin/main`、`--no-merged` 及 `-r` 复核如上表。36 个本地未合并分支全部保留，包括审计、backup、docs、feat 等。`git ls-remote --heads origin` 剩 `main` 及未合并的 `cruz0407/264-perf-ci`、`cruz0407/lab226-batch1-20261221`、`cruz0407/lab226-linux-202612202357`、`fix/f101w-verify`、`go-full`、`py-final`。`dev` 前后均不存在。

引用前后比对仅少上述 53 项；标签、保护分支不变。本地 `main=6d84604d`，主仓库状态摘要前后一致。`git worktree list --porcelain` 与 Orca 路径集合一致，项目 live terminal 为 0；psutil 可见的项目进程工作目录仅当前任务，无旧目录残留进程，未终止进程，无需重启 Orca。未推送代码或报告，未部署。
