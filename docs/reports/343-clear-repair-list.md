# 343 · 修复队列/历史增加“清除列表”按钮

> 基线：`git fetch origin main` 后 `origin/main` 与 HEAD 均为 `aa2b8128`（含 333/340/341/342）。独立 worktree `clear-repair-list`，仅本地提交，**未 push、未部署、未触碰生产 NAS/原视频/备份目录**。本次只改修复中心前端、`go/internal/videorepair` 存储/管理器与 `go/internal/wire` 路由/处理器及测试/报告；未改 340 确认框、341/342 修复/回收、339 sysupdate。

## 1. 清除语义（按现有 schema 精确处理）

用户场景：`/repairs` 的「修复队列与备份」堆着旧失败批次（如 `b_c151507e93222255`，失败/失败 6），希望一键清爽列表。新按钮「清除列表」只做**列表记录清理**，规则与存储/并发模型一致：

- **可清除（终态、无备份引用）**：`jobs.status IN ('success','failed','skipped','cancelled','interrupted')` 且该任务**没有受保护提交记录**（无 `commits` 行，或 `commits.backup_state IN ('none','deleted')` 且 `commits.phase` 不在待恢复/清理阶段）。典型即旧失败批次、已取消/跳过/中断任务、备份已删除的成功任务。
- **永不清除**：
  - 活动/排队/暂停/待确认/待清理任务：`queued, paused, running, verifying, backing_up, replacing, post_verifying, refreshing, cleaning, restoring, awaiting_playback, refresh_pending, needs_attention, cleanup_failed, cleanup_unknown` 全部保留（与 `activeStatuses` 唯一索引集合一致，活动任务的文件占用/租约/并发锁不受影响）。
  - 备份/恢复相关记录：`success_retained`、`rolled_back`、`awaiting_playback`、`cleanup_failed`、`cleanup_unknown`、`needs_attention`，以及任何 `commits.backup_state NOT IN ('none','deleted')` 或 `commits.phase IN ('cleanup_intent','restore_intent','replace_intent','installed','post_verified','verified_installed','needs_attention')` 的任务（包括“失败但已生成 original.bak”的任务）——其 `jobs` / `commits` 行、`original.bak` 文件与备份恢复能力完整保留，备份 tab 仍显示、清理/恢复按钮不受影响。
  - 媒体文件、`.javsp-repair/**/original.bak` 备份文件、备份目录：清除逻辑**完全不做任何文件系统操作**，不解析、不删除任何路径。
  - 原视频、其他服务数据、`requests` 幂等表、`settings`、`meta` 不动；审计 `events` 中 `job_id=''` 的批次/全局事件保留，只删除被清除任务自己的事件行。
- **空批次**：被清除任务不再存在后，其 `batches` 行（`id NOT IN (SELECT DISTINCT batch_id FROM jobs)`）在同一事务中删除，避免 `ListBatches(50)` 被空批次占满导致新批次不可见；仍有任何任务（活动或备份保留）的批次不动。
- **有活跃任务时**：不拒绝，只清终态记录，并在响应摘要返回 `kept_active / kept_backup / kept_other / remaining_jobs`，前端结果条明确说明“保留 N 条进行中/排队任务；保留 M 条与备份/恢复相关的记录；原片与备份均未删除”。这样管理员可以随时清旧记录而不打断正在跑的修复。
- **并发/事务/幂等**：`Store.ClearTerminalRecords` 在单个 SQLite 事务中执行（存储 `MaxOpenConns(1)` + WAL/FULL 串行化），候选查询与 `DELETE` 都带同一状态+备份保护谓词，先删非受保护 `commits`（外键）→ 再删 `jobs` → 删任务 `events` → 删空批次；若某个提交仍存在，任务删除会被外键/谓词阻止而回滚，不会误删。清除只删除终态行，不会命正在运行的 run/恢复/清理 goroutine（它们只操作 active 状态任务；`UpdateJob`/`UpdateBatch` 的最佳努力失败被忽略，无悬空/panic；唯一后台 `retryRefreshJobs` 只扫描 `refresh_pending`，不在清除范围）。幂等：`request_id` + `requests` 表 `kind='clear'`，同请求重放返回同一摘要；二次点击清 0 条并返回当前保留计数。
- **可用性**：清除列表只依赖修复 SQLite 健康（不依赖 ffmpeg/mkvmerge/根目录），因此工具缺失或部署强制禁用时仍可清理列表；数据库损坏/不可用时按现有 `STORE_UNAVAILABLE` fail-closed。

## 2. API 与安全契约

- 新路由：`POST /api/library/video-repairs/clear`，冻结路由表登记为 `AuthAdmin`（`Name: clear_video_repair_list`），冻结路由数 245 → 246（两处计数断言同步更新）。
- 请求体（`DisallowUnknownFields`，`application/json`，16 KiB 上限，单 JSON 对象）：`{"request_id": "<8–80 位字母数字_- 随机 ID>", "confirm": true}`；缺/错 `confirm`、未知字段（如任意 `path`/`id`）、非法 JSON、超限、非 JSON 均被拒绝。**不接受任何路径、任务/批次 ID 或文件名**。
- 同源/WebView：复用 `repairOriginOK`（Origin/Sec-Fetch-Site 校验，`null` 仅 WebView 同源语义）与 `requireRepairManager` + `RequireAdmin`；响应 `Cache-Control: no-store`。
- 响应：仅计数字段 `ok, cleared_jobs, cleared_batches, cleared_events, kept_active, kept_backup, kept_other, remaining_jobs`，不含路径、片名、ID 或备份位置；写一条脱敏审计事件 `stage=clear, code=cleared`（计数）。
- 前端：`frontend/src/video-repair.ts` 新增 `repairClearPath`、`RepairClearResult`、`clearableJobs`（与后端可清除状态+备份规则一致，用于按钮禁用）、`repairClearConfirmText`、`repairClearSummary`。`RepairCenter.tsx` 在「修复队列与备份」标题右侧/标签栏同一工具行放置「清除列表」按钮（`data-repair-clear`，Lumen 危险按钮、无下划线、不卡片套卡片）；点击展开**行内简洁二次确认**（`role=alertdialog`，无复刻 340 复杂勾选，说明“只清除列表中的已完成/失败/已取消等终态记录；不删除原片、备份和备份记录，不影响正在运行、排队中的任务”，并显示本次将清除条数）；请求中按钮/确认按钮 `处理中…` 禁用；成功显示结果条并刷新会话（若当前 `?batch=` 过滤的批次已被清除，自动移除失效的 batch 参数）；失败显示 `清除列表失败：…` 并可重试；无可清除终态记录时按钮禁用并带 `title` 说明；仅管理员页渲染（普通用户早退“需要管理员权限”且不请求修复数据）。键盘 Enter 可打开确认、焦点环保留、390 触控目标 ≥44px。

## 3. 测试命令与结果（本机 Windows；Go 1.22.12 / Node 24.16.0 / ffmpeg 8.1.2 / Playwright Chromium）

| 命令 | 结果 |
| --- | --- |
| `cd go && go vet ./internal/videorepair ./internal/wire ./internal/httpsrv` | PASS |
| `cd go && go test ./internal/videorepair -count=1` | PASS（含新增 `clear_test.go`：终态清理/批次与事件清理；活动+备份保护；`original.bak` 与原片字节摘要不变；重启 `OpenStore` 后保留状态与备份账本仍在；幂等重放/二次清 0/rejected 形状；30 行终态 + 活动/新建并发清除不丢活动且每行只计一次） |
| `cd go && go test ./internal/httpsrv -count=1` | PASS（冻结路由表 246） |
| `cd go && go test ./internal/wire -count=1` | PASS（41.3s；含新增 `TestVideoRepairClearEndpoint`：直写真实 SQLite 夹具后走 HTTP 校验匿名 401/操作员 403/跨站/跨源 403/非 JSON 415/未知字段/多 JSON/缺 confirm/false/坏 request_id 400；管理员清除返回确切计数、`no-store`、无路径/片名/ID 泄漏；幂等重放字节一致；二次清 0；DB 行数/提交账本/空批次直接核对；原片与 `original.bak` 摘要不变；GET root 反映清理后活动+备份任务。另 `clear` 加入既有权限/CSRF 矩阵） |
| `cd frontend && npm run typecheck` | PASS |
| `cd frontend && npm test` | PASS（312 tests，含新增 `343: clear-list selection…` 与 `343: clear-list summary…`） |
| `cd frontend && npm run build` | PASS（vite build） |
| `GO=... NEXT_REPAIR_CLEAR_SCREENSHOTS=docs/reports/343-clear-repair-list node tests/next_repair_clear_browser.cjs` | PASS：真实 Go 后端 + Vite 真实前端产物 + Chromium。真实后端直调 `POST /api/library/video-repairs/clear`（200 空库清 0 / 缺 confirm 400 / 跨站 403）；页面使用隔离路由覆盖精确模拟 API 快照（旧失败批次 `b_c151507e93222255` + 活动 + 备份保留）：确认框文案/取消不发请求、键盘 Enter、确认后 `request_id` 仅含 `confirm+request_id` 且 `confirm=true`、请求中按钮/确认按钮禁用显示“处理中…”、结果条计数、旧失败批次消失、队列/历史/备份 tab 计数正确、活动任务与 `success_retained` 备份任务保留、空态按钮禁用、500 错误提示与重试、清除当前过滤批次后移除 `?batch=`、1440/390 light/dark 无横向溢出、对比度 ≥4.5、390 触控 ≥44px、页面无 `pageerror` |

截图（真实 Chromium，均保存于 `docs/reports/343-clear-repair-list/`）：

- 1440 light：`clear-list-light-1440.png`、`clear-confirm-light-1440.png`、`clear-result-light-1440.png`、`clear-empty-light-1440.png`、`clear-error-light-1440.png`
- 1440 dark：`clear-list-dark-1440.png`、`clear-confirm-dark-1440.png`、`clear-result-dark-1440.png`
- 390 light/dark：`clear-list-{light,dark}-390.png`、`clear-confirm-{light,dark}-390.png`、`clear-result-{light,dark}-390.png`、`clear-empty-light-390.png`
- 已目视复核 1440 light 确认态/结果态与 390 dark 确认态：按钮位于标签栏右侧，确认行在标题区下方，结果条清晰，无卡片套卡片/下划线/溢出。

## 4. 未验证项与边界

1. **本机无 mkvmerge**：现有 `tests/next_repair_browser.cjs` 的真实修复流程依赖 mkvmerge v104，未在本机重跑；本轮以新增 `tests/next_repair_clear_browser.cjs`（真实 Go 后端 + 真实后端清除接口 + 真实前端 bundle + Chromium）覆盖清除场景，并用 Go 包测试直写真实 SQLite 验证存储/并发/重启语义。待有 mkvmerge 的环境可再跑原脚本全链路回归（本改动不涉及修复引擎/构建路径）。
2. **浏览器覆盖**：仅 Chromium（Playwright）1440/390/空态/错误态；未在真实 iOS/Android Safari/Firefox 实机验证。
3. **Linux 生产差异**：本机 Windows，未在 NAS/Docker 内实测；清除逻辑纯 SQLite 事务，无平台相关代码。
4. **未推送/未部署**：仅本地 commit；未触碰生产 NAS、原视频、备份或凭据。
