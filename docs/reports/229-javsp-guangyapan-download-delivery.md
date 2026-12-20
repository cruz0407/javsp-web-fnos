# 229 · 交付记录：JavSP 调度磁链，光鸭只负责下载（第二批独立候选）

- 初版基线：JavSP `javsp-web-fnos` `main @ 3911c8dc`（分支 `cruz0407/conger`）；光鸭 `cruz0407/guangyapan-fnos @ 81926730`（独立克隆，本地分支 `cruz0407/guangyapan-integration-jobs`）。首批合入 `a003826a` 后已在 conger 重放，当前 SHA 与预合并复验见 `231-batch2-premerge-reverify.md`。
- 仅本地实现、提交与隔离联调：**未推送远端、未合并、未部署、未触碰 NAS、未使用真实账户/磁链/媒体**。首批 226/227/228 未混入。
- 接口契约与边界见 `docs/reports/229-javsp-guangyapan-download-contract.md`；光鸭侧配置见其仓库 `docs/integration-api.md`。

## 1. 本地分支与提交

| 仓库 | 分支 | 提交 | 说明 |
|---|---|---|---|
| JavSP（本仓库） | `cruz0407/conger` | 见 231 记录 | Go `internal/dlmgr` + `taskscan.SubmitExternalScan` + wire 装配 + 前端磁链页 + 契约文档 |
| JavSP（本仓库） | `cruz0407/conger` | 见 231 记录 | 两服务隔离 E2E 脚本与 `dlmgr/e2e_test.go` |
| 光鸭（独立克隆） | `cruz0407/guangyapan-integration-jobs` | `1fd1a3f` | `guangyapan/integration.py`、`web_server.py` 接线、`config.example.json`、`docs/integration-api.md`、测试 |

均未推送；光鸭仓库未注册在 Orca，未嵌入 JavSP 仓库。

## 2. 改动摘要

### 光鸭（只管下载，无 JavSP 业务）
- 新增 `guangyapan/integration.py`：独立令牌（`pbkdf2_sha256` 哈希或环境变量）、目录白名单、持久化作业表（0600 原子写）、稳定 `job_id`、幂等键、状态机 `cloud_pending → cloud_done → downloading → local_done | failed | cancelled`、落盘硬校验（存在/大小/无 `.aria2`/稳定窗/非符号链接）、半成品隔离目录 `.guangyapan-incomplete/`、失败重试/取消、重启后台对账补查。
- `web_server.py` 仅在 `/api/integration/*` 前缀接线：默认关闭返回 404；仅认 `X-Integration-Token`（Web 会话不能访问该前缀）；令牌不入日志/响应。
- 多文件：按 `selection` 向云端传 `fileIndexes`；云完成后兼容 `files/subfiles`、单文件、`resType==2` 文件夹展开与按文件名筛选；每个文件分别下载校验，全部通过才 `local_done`。
- 多文件不全、云完成而本地未完成、失败/取消都会隔离或保持非完成态，完成清单仅含已校验文件路径。

### JavSP（半 Go，默认关闭）
- 新增 `go/internal/dlmgr`（配置/存储/HTTP 客户端/调度/安全门禁/路由）：
  - 配置 `data/download-manager.json`（0600）：`enabled/service_url/token/root_map/allowed_roots/service_target_dir/auto_scrape/preset_id/poll_interval_seconds/stability_seconds`；token 仅写不回显，日志不记录。
  - 新接口（管理员会话鉴权，独立于冻结 231 路由表）：`GET/PUT /api/download-manager/settings`、`POST /api/download-manager/test`、`GET/POST /api/download-manager/jobs`、`GET /api/download-manager/jobs/{id}`、`POST .../{id}/refresh|retry|cancel|scrape`。
  - 只跟踪本应用提交的作业；后台轮询 + 启动即恢复；断网只记 `poll_error` 不丢状态。
  - 自动/手动刮削共用门禁：服务 `local_done` 且清单非空、`root_map` 映射后在白名单根内、`EvalSymlinks` 仍在根内且非符号链接、拒绝 `.guangyapan-incomplete`/`.javsp-txn-*`/`..`、文件存在且大小一致、无 `.aria2`、mtime 稳定 ≥ `stability_seconds`；随后调用 `taskscan.SubmitExternalScan`（精确 `input_files`、`skip_scraped=true`、`preset_id`）。
  - 仅一次：提交前持久化 `submitting` 标记，同作业重复轮询/重启/手动调用都不会二次提交（崩溃窗口宁可少刮不重复）；现有 `submitScan` scope 去重为第二道保护。
- `go/internal/taskscan/external.go`：导出 `SubmitExternalScan`，复用既有 `submitScan`；不改 `POST /api/tasks` 鉴权与冻结路由。
- `go/internal/wire/app.go`：装配 `DownloadMgr`，后台 `Start(ctx)`；管理员检查复用 `Server.RequireAdmin`。
- 前端：`frontend/src/features/downloads/MagnetManager.tsx` + `pages/Downloads.tsx` 新增“磁链下载”标签页：粘贴磁链一键提交、配置保存/测试连接、各阶段与进度、文件清单、失败重试/取消/立即刮削。

## 3. 配置与启用步骤

### 光鸭侧
1. `config.json` 增加 `integration`（见 `config.example.json` 或光鸭 `docs/integration-api.md`）：
   - `enabled: true`
   - `allowed_roots: ["/vol1/1000/Downloads/guangya"]`（必须与 JavSP 的 `root_map[].service_path` 同一宿主路径）
   - `token_hash`: `python -c "from guangyapan.integration import hash_token; print(hash_token('随机长令牌'))"`
   - `stability_seconds: 15`、`max_attempts: 3`、`reconcile_interval_seconds: 5`
2. 重启光鸭服务（后台对账线程随启动运行）。

### JavSP 侧
1. 管理端登录 → 下载管理 → “磁链下载”标签页，填写并保存：
   - 光鸭服务地址（如 `http://127.0.0.1:8998`）、联动令牌（明文只保存服务端 `data/download-manager.json`，0600）
   - 服务端下载根目录 `/vol1/1000/Downloads/guangya` ↔ JavSP 本地根目录 `/video/Downloads/guangya`（`root_map`，首期 UI 单条；API 支持多条）
   - 服务端目标目录（缺省 `/vol1/1000/Downloads/guangya/magnet`，必须在服务根内）
   - 刮削预设 ID（默认 `default`）、自动刮削开关（默认关）、稳定窗（默认 15s）、轮询间隔（默认 10s）
2. 点“测试已保存连接”确认 `/api/integration/health`；启用后即可在“粘贴磁链提交”提交。
3. 注意：若预设开启 JavSP 整理，确认整理输出目录在 `allowed_roots` 内或与下载区隔离，避免“刮削→移走→再下载→再刮”回环。

## 4. 测试命令与结果（均为本次本地实跑）

| 范围 | 命令 | 结果 |
|---|---|---|
| 光鸭联动单测/HTTP 鉴权/重启/隔离/重试/断网/多文件 | `cd <光鸭> && python -m unittest tests.test_integration_jobs -v` | 14 tests OK |
| 光鸭既有回归 | `cd <光鸭> && python -m unittest discover -s tests` | 33 tests OK |
| JavSP `dlmgr` 单测（提交/幂等/云完成≠落盘/仅一次刮削/路径穿越/符号链接/大小/`.aria2`/稳定窗/断网/重试/取消/仅跟踪自有作业/鉴权） | `cd go && go test ./internal/dlmgr/...` | ok |
| JavSP 冻结路由与首批保护回归 | `cd go && go test ./internal/wire/... ./internal/taskscan/... ./internal/httpsrv/... && go build ./...` | ok（231 冻结路由测试通过） |
| 前端类型/单测/构建 | `cd frontend && npm ci && npm run typecheck && npm test && npm run build` | typecheck 通过；208 tests pass；构建成功（产物 `javsp_web/web/assets/next` 按仓库 .gitignore 不入库） |
| 两服务本地隔离 E2E（真实光鸭联动 HTTP + 伪云端/伪本地传输 + Go 调度） | `python tests/e2e_dlmgr_guangyapan.py --guangyapan <光鸭目录> --files 1` 与 `--files 2` | 两次均 `E2E OK`（单文件/双文件、重复提交去重、仅 1 次刮削记录、401/403 负例） |

Go 1.22.12；命令以 `go` 表示，不在 PATH 时通过 `GO_BIN` 指定，E2E 光鸭目录通过 `--guangyapan` 或 `GUANGYAPAN_REPO` 指定。

## 5. 需求覆盖对照

| 要求 | 证据 |
|---|---|
| 通用接口契约、稳定作业 ID、幂等提交 | 契约 §2；光鸭 `test_create_single_dedup_and_cloud_done_is_not_local_done`；JavSP `TestSubmitDedupAndTokenHeader`；E2E 重复提交断言 |
| 独立最小权限令牌、目录白名单、凭据不下发/不入日志 | 光鸭 HTTP 401/403 测试与 `test_secrets_not_exposed_in_public_job_or_logs`；JavSP `TestSettingsDefaultDisabledAndTokenHidden`、`TestCreateDisabledAndAuthGuard` |
| 云完成不等于落盘 | 光鸭 `cloud_done` 阶段测试；JavSP `TestCloudDoneIsNotLocalDoneAndScrapeOnce` |
| 多文件按选择清单处理 | 光鸭 `test_multi_file_manifest_and_name_selection`；JavSP 多文件门禁；E2E `--files 2` |
| 校验完整性、半成品隔离 | 光鸭 `.aria2`/截断/隔离目录测试；JavSP `.aria2`/大小/稳定窗/半成品目录拒绝测试 |
| 失败重试、持久化与重启补查 | 光鸭 `test_restart_recovery_verifies_or_requeues`、`test_half_finished_is_quarantined_then_retry_succeeds`、`test_cloud_submit_failure_persists_failed_job_and_retry_resubmits`；JavSP `TestDisconnectPollKeepsStateAndRecovers`、`TestRetryCancelProxyAndOnlyOwnJobs`、重启不重复刮削测试 |
| 开关关闭 | 光鸭 disabled 404；JavSP 默认关闭 403 + `TestAutoScrapeOffSkipsUntilManual` |
| 仅一次精确刮削、不误扫全库 | JavSP 只传 `input_files` 精确清单；`TestCloudDoneIsNotLocalDoneAndScrapeOnce` 重复刷新/轮询/重启/手动均 `scans==1`；`SubmitExternalScan` 复用 `skip_scraped=true` |
| 不复制下载器、保护首批 | 光鸭仅扩展通用接口；JavSP 未改 `POST /api/tasks`/鉴权/冻结路由表（231 条回归通过） |

## 6. 未验证项与已知缺口（不虚报）

1. 真实光鸭云端 `list_task` 多文件/目录交付形状（真实账号/磁链禁用）：代码兼容 `files/subfiles`、单 `fileId`、`resType==2` 文件夹与未知时探测子项，仍需伪云联调或授权上机核实。
2. 真实 NAS/FUSE 行为：跨卷 rename、mtime 精度、`fsync`、`.aria2` 残留清理、权限（光鸭 root 写 0775/0664 与 JavSP 容器可写）未在真实 NAS 验证。
3. 真实 JavSP 整理（`file_organizer`）与下载区/白名单的输出目录隔离需按实际预设确认。
4. 光鸭已装实例版本是否与本仓库 `81926730` 一致未核实（`/api/settings` 的 `version` 可查）；本批只改仓库源码。
5. E2E 在 Windows 临时目录用绝对盘符路径共享目录；生产 Linux/容器需按 `root_map` 配置同卷/挂载可见路径。JavSP 窗口崩溃在“持久化 submitting 之后、实际提交扫描之前”会按 at-most-once 标记为已提交（可能少刮一次，但绝不重复刮削）；必要时通过既有任务页人工补建。
6. 光鸭侧 `integration.allowed_roots` 与 JavSP `root_map` 需保持一致；本批未做自动发现/握手校验，仅通过 `/api/integration/health` 与环境文档约束。
7. 未推送远端分支、未合并、未做镜像/FPK 打包与部署。