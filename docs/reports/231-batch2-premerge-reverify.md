# 231 · 第二批预合并复验（基于首批正式主线 a003826a，两服务本地隔离）

- 性质：合并前本地复验与必要清理；**未推送、未合并、未部署/发布、未接触线上、真实账户/磁链/NAS/媒体**。
- JavSP 基线：`javsp-web-fnos` `main @ a003826a51176ffb25c48807e4ce333cfbea690d`（首批 226/227/228 + 215 + 图搜开关 + 视频指纹已合入）。工作在本地分支 `cruz0407/conger`。
- 光鸭基线：`cruz0407/guangyapan-fnos` `main @ 819267306fdd4ea44d46e1feed72762d8f221666`；本地分支 `cruz0407/guangyapan-integration-jobs`。

## 1. 可合并 SHA 与净差异

| 仓库 | 可合并分支 | SHA | 相对 main 的净差异 |
|---|---|---|---|
| JavSP | `cruz0407/conger` | 本文件所在提交的 HEAD（实现 `1934e14e` + 复验补充 `05a57bab` + 本记录） | 仅第二批 20 个相关文件，见下 |
| 光鸭 | `cruz0407/guangyapan-integration-jobs` | `f0f2b5d176d17b5d276aca00ca32689a2612daa6` | 5 个文件：`guangyapan/integration.py`（新）、`guangyapan/web_server.py`（+63 行接线）、`config.example.json`（+8）、`docs/integration-api.md`（新）、`tests/test_integration_jobs.py`（新） |

JavSP 净差异（`git diff --stat a003826a..HEAD`，不含本文件时 19 个文件）：
- 新增：`go/internal/dlmgr/*`（`client.go/routes.go/scrape.go/service.go/types.go` 及 3 个测试文件）、`go/internal/taskscan/external.go`、`go/internal/taskscan/external_test.go`、`frontend/src/features/downloads/MagnetManager.tsx`、`tests/e2e_dlmgr_guangyapan.py`、`tests/next_magnet_downloads_browser.cjs`、`docs/reports/229-*`、`230-*`。
- 修改：`go/internal/tasks/store.go`（`FindByExternalRef` + `tasks_external_ref` 部分唯一索引，+36 行）、`go/internal/wire/app.go`（装配 `DownloadMgr` + 回调，+33 行）、`frontend/src/pages/Downloads.tsx`（新增“磁链下载”标签页，+14/-5）、`frontend/package.json`（新增 `test:browser:downloads` 脚本）。
- 未改：冻结 231 路由表、既有登录/Cookie 语义、首批 226/227/228/215/图搜开关/指纹代码、下载器实现。

## 2. 首批整合检查（不覆盖主线）

- 重放方式：将原 conger 5 个提交 `git rebase --onto a003826a 3911c8dc`，**无冲突**合并；随后把候选分支压缩为干净提交并清理本机路径，避免旧历史携带私有路径。
- 重叠文件核对（首批 vs 第二批仅 2 个）：
  - `go/internal/wire/app.go`：保留首批 `imagesearch.Manager`（默认关闭/按需启用）、`actor_backfill` 接线与 `ImageSearch` 生命周期；第二批仅新增 `dlmgr` import/字段/初始化/`RegisterRoutes`/`Start`。
  - `go/internal/tasks/store.go`：保留首批 schema/迁移与索引；第二批仅追加 `tasks_external_ref` 部分唯一索引和 `FindByExternalRef`。
  - `taskscan`：首批 `actor_backfill_task.go`/`gap.go` 等未动；第二批新增独立 `external.go` 并复用 `submitScan` 语义（`skip_scraped=true`、`review_guard=true`、不改 `POST /api/tasks` 鉴权）。
  - 路由表：`go test ./internal/httpsrv/... ./internal/wire/... ./internal/taskscan/...` 全部通过（231 冻结路由与 route pattern 测试）。
- 旧库升级：新增 `taskscan.TestExternalRefIndexUpgradePreservesOldTasks`：构造无 `tasks_external_ref` 索引的旧库并插入 legacy 任务 → 重新 `OpenTaskStore` 后索引重建、legacy 任务可读、旧 `external_ref` 任务可对账、唯一索引拒绝重复引用。
- 完全禁用态：JavSP 默认 `enabled=false`（`TestSettingsDefaultDisabledAndTokenHidden`、`TestCreateDisabledAndAuthGuard`、`TestRoutesRemainAdminGuardedForRecoveryEndpoints`）；光鸭 `integration.enabled=false` 时 `/api/integration/*` 404（`test_http_disabled_and_token_auth`）。首批图搜默认关闭测试（`wire/image_search_toggle_test.go`）随全测通过。
- 独立令牌/目录限制：光鸭 401/401 错令牌/Web 会话不通用/403 越界与 `..`/`.guangyapan-incomplete`/符号链接逃逸测试通过；JavSP 侧新增 `TestCreateJobRejectsUnmappedTargetDir`（未映射目标目录 400，映射根内接受），并继续验证 token 不回显、不入日志。
- 跨容器目录换算：`root_map` 服务端 `/vol1/...` ↔ 本地不同根路径在 dlmgr 单测与跨进程测试中覆盖；浏览器测试也以 `/vol1/downloads/guangya` ↔ `/video/Downloads/guangya` 走真实页面。
- 重启状态与多文件完整性：`dlmgr` 故障注入/子进程重启测试与 `taskscan` 落库测试全部通过（单/双文件、部分接受、已完成任务、待核对恢复、自动关闭、取消、短暂未稳定）。

## 3. 自动构建触发范围与隐私清理

- JavSP `.github/workflows/docker-fnos.yml`：`push.branches` 含 `main` 等且**无 paths 过滤**，合入 main 后任意改动（含 docs/frontend/go/tests）都会触发整条 Docker/测试流水线；其中 `go test -count=1 ./...` 会自动包含新增 `dlmgr`/`taskscan` 测试（`TestCrossServiceE2E` 在未设置 `DLMGR_E2E_URL` 时自动 skip，CI 不会访问本地第二服务）。前端 `npm test` 自动包含现有 213 项；新增 `npm run test:browser:downloads` 为本地/可选浏览器验证，**未改 CI 工作流**（CI 现有浏览器步骤依赖镜像与专用 fixture，未擅自接入）。
- 光鸭 `.github/workflows/release.yml`：`push.branches: [main]` / `workflow_dispatch` 自动构建 FPK 并创建/刷新 GitHub Release。`build_fpk.py` 仅打包 `guangyapan/*.py` 与资源，`integration.py` 自动随包；`tests/`、`docs/` 不入包。合并到 main 会触发既有自动发布流程（版本仍为 `1.2.18`，发布策略/版本号由协调者决定，本批未改工作流）。
- 隐私/无关内容清理：候选差异中已无本机绝对路径（原 `229/230` 文档与 E2E/浏览器脚本里的个人目录、Go SDK 路径已移除，改为 `GO_BIN`/`GUANGYAPAN_REPO`/`--guangyapan`）；测试令牌改为运行时生成；候选分支已压缩提交，旧提交中的本机路径不在可达历史中。两仓净差异均为第二批相关文件，无无关文件。

## 4. 验证命令与结果（当前代码实跑）

| 检查 | 命令 | 结果 |
|---|---|---|
| Go vet | `cd go && go vet ./...` | 无输出（通过） |
| Go 全测 | `cd go && go test -count=1 ./...` | 全部包 ok（aichat/artwork/browser/contracts/dlmgr/downloaders/fnos/fnosdb/httpsrv/imagesearch/imaging/javranking/mediaservers/pathbrowse/presets/profile/readtrace/sidecar/tasks/taskscan/verif/wire） |
| Linux 构建 | `cd go && GOOS=linux CGO_ENABLED=0 go build ./...` | 通过 |
| 前端类型 | `cd frontend && npm run typecheck` | 通过 |
| 前端单测 | `cd frontend && npm test` | 213 passed，0 failed |
| 前端构建 | `cd frontend && npm run build` | 成功（`javsp_web/web/assets/next` 产物按 .gitignore 不入库） |
| 浏览器入口（真实构建产物 + 自动 API 桩） | `npm --prefix frontend run test:browser:downloads` | 通过：侧栏进入下载管理 → 点“磁链下载”标签页 → 禁用态提示 → 勾选启用/填服务地址令牌根目录/勾选自动刮削 → 保存提示可见 → 测试连接成功 → 粘贴磁链提交 → 刷新阶段显示 `needs_review` 原因/“查看刮削任务” → 点“核对并恢复刮削” → 显示“已提交精确刮削（任务 task-abc，复用已有任务）”，恢复按钮消失；无页面错误 |
| 光鸭定向测试 | `cd <光鸭> && python -m unittest tests.test_integration_jobs` | 14 tests OK |
| 光鸭全测 | `cd <光鸭> && python -m unittest discover -s tests` | 33 tests OK |
| 两服务隔离 E2E（单文件） | `GO_BIN=<go> python tests/e2e_dlmgr_guangyapan.py --guangyapan <光鸭> --files 1` | `E2E OK`，`FindByExternalRef` 仅 1 条持久任务 |
| 两服务隔离 E2E（双文件） | 同上 `--files 2` | `E2E OK`，2 文件清单，持久任务 1 条，重复提交去重，手动核对不新增 |
| 重启故障注入 | `cd go && go test ./internal/dlmgr -run 'TestRestart|TestPartial|TestCrossProcess|TestAutoOff|TestUncertain|TestRoutesRemain' -count=1` | 全部通过（真实 tasks.db + 子进程重启，任务数恒 1 不漏不重） |

## 5. 未验证 / 失败项 / 合并注意

- **线上未验**：未推送、未合并、未部署/发布，未在正式镜像或真实 NAS 上运行；真实光鸭云多文件交付形状、真实账户/磁链、FUSE/mtime/rename、JavSP 整理回环仍未验证。
- 浏览器测试使用**真实构建的 `app.js` + 下载管理真实前端路由**，但 `/api/*` 由本地桩响应，不是与完整 Go 进程联合；Go 侧路由/真实 tasks.db 由 dlmgr HTTP 路由测试与两服务 E2E 覆盖，两者分别独立验证。
- 未执行 Linux `CGO_ENABLED=1` 的 golden webp 摘要专项（本地 Windows 全测 + `CGO_ENABLED=0` Linux 交叉构建通过；正式 CI 的 `go test ./...` 会覆盖 `TestWebPGoldenDigest`）。
- 首批的 Python 侧专项测试（如 `tests/test_actor_backfill.py`）本轮未单独执行；首批 Go/前端既有测试均随全量测试通过。
- 新浏览器脚本已加入 `frontend/package.json` 的 `test:browser:downloads`，但未接入 CI；如需纳入流水线由协调者决定。
- 光鸭合并 main 会自动触发 Release 工作流（版本仍 `1.2.18`），合并前请确认是否需要同步升版；`integration.enabled` 默认 `false`，需用户配置令牌哈希与 `allowed_roots` 后才会开放 `/api/integration/*`。
- JavSP 新下载管理默认关闭；需在“下载管理 → 磁链下载”配置光鸭地址、令牌、根目录映射与自动刮削开关后才可用。未完成/关闭/取消/待核对时不会自动刮削；`needs_review` 需通过“核对并恢复刮削/查看刮削任务”人工处理。