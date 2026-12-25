# 262 — 预览生命周期、取消、重启恢复、读路径缓存与版本修复

- 仓库：`cruz0407/javsp-web-fnos`
- 工作区：`fix261-preview`，基线 `324c02cd506458e27a7d8ad095d1e6bfd400b6d8`（当前 main）
- 审计依据：`docs/reports/261-main-full-audit.md`
- 范围：H-1、H-2、M-1、M-3、L-1、L-3、L-5；保留 256 `artwork_version`、257 单主任务内部预览、258 workflow、260 缓存/失效语义（259 记录的 detail memo、scancache 未改动）。
- 边界：仅修改本工作区；未 push/合并/部署；未访问真实 NAS、生产库、凭据。

---

## 1. 修复摘要

| 编号 | 根因 | 修复 |
| --- | --- | --- |
| H-1 | 辅助任务内部预览按 `task.ID()` 写状态/缓存/指纹，详情与 `/preview*` 按 `linked_film_id` 读 | `GenerateTaskPreviewContext` 与 `queuePreview` 在写状态/缓存前调用 `resolveAuxiliaryPreviewTarget`，统一按关联影片 id + 关联记录生成指纹/目标/状态；读路径保持原有解析，二者一致 |
| H-2 | 预览步骤使用 `context.Background()`，取消只写 DB 不打断 ffmpeg；`join` 只看内存状态；`RunTask` 在 `OnFinish` 后写回 succeeded | 新增 `tasks.TaskGoneWatcher`（轮询 store 的 cancelled/deleted → cancel ctx）；内部预览步骤、preview handler、scrape OnFinish 均使用可取消 ctx；join 检测 watcher/store 并转 cancelled；`Manager.PersistHandlerResult` 与 `RunTask` 最终持久化在 manager 锁内重新确认取消/删除，取消/删除优先且与 `Cancel` 串行 |
| M-1 | scrape 成功结果在 `OnFinish` 预览之后才持久化，重启后整任务重排 | `RunTask` 在 `OnFinish` 前把成功结果以待恢复标记（`scrape_result_ready`）以 running 状态落盘；启动恢复识别标记后直接终态 succeeded（保留输出/日志/时间）并标 `preview_recovery_pending`，不重排 scraper；app 启动在 `StartPreviewRecovery` 后补排缺失预览；已有 done/手动预览时跳过 |
| M-3 | `previewPublicStatus` 每次调用 `previewManualPreview → previewOutputDirectory → previewWritable` 创建/删除写探针，并重复读 `path-mappings.json`、`ReadDir`、stat 视频 | 只读状态路径不再调用写探测；手动 preview.jpg 直接 `stat` 候选目录；`path-mappings.json` 按文件大小/mtime/ctime 签名缓存；视频存在性按候选键 + 短 TTL 缓存；目录共享判定按目录签名 + 短 TTL 缓存；仅生成/补预览入口保留写探测 |
| L-1 | `Children` 未过滤历史 `parallel_preview_of` 配对子任务 | `TaskStore.Children` 过滤 `coalesce(json_extract(payload,'$.parallel_preview_of'),'')=''`；历史行仍保留在 DB 供审计/对账 |
| L-3 | 删除/批量清除任务不清理预览状态与缓存 JPEG；启动恢复不清理孤儿 | 新增 `Service.CleanupTaskPreview` 仅删除 `data/preview-cache/state/<safe>.json` 与 `<safe>-<rev>.jpg`；wire 单删、清空完成/失败、`clear-batch` 删除成功后调用；启动恢复遇到已删除 task/film 的 running/pending 状态也走同一清理 |
| L-5 | 预览成功后 `touchArtworkVersion` 写入 `artwork_version`，最终 `writeTaskTx` 用内存 task 覆盖 tasks/library_films 两行抹掉该字段 | `writeTaskTx` 合并 DB 已存在的 `artwork_version` 并写回 summary/payload；当保留的显式版本晚于任务 `finished_at`（补预览阶段写入）时把最终 `updated_at` 夹到该版本，保持 canonical 版本稳定不额外跳变 |

附带修复（H-1 共享目录验证中发现）：`artwork_repair` 最终校验只看 `ClassifyGroup`，共享/只读目录下预览图落入缓存、目录里永远不会出现 `preview.jpg`，导致带 `preview_gap` 的补图任务以“补图后仍需检查”失败。现在最终状态为 `preview`（仅剩预览缺口，由内部预览步骤负责）也视为补图完成。

---

## 2. 逐项实现位置

### H-1 预览身份统一
- `go/internal/artwork/taskops.go`：`GenerateTaskPreviewContext` 开头解析 `resolveAuxiliaryPreviewTarget(ctx, taskID, item)`。
- `go/internal/artwork/preview.go`：`queuePreview` 同样在写 pending 状态前解析身份；`recoverPreviewState` 解析旧状态身份并迁移/清理旧状态文件。
- 读路径未改：`artwork/routes.go` `/preview`、`/preview/status`、`POST /preview` 与 `wire/app.go:decorateDetailPreview` 继续解析到关联影片；写入改为同一 `(film id, film record)`，因此指纹/目标/状态命中一致。未解析任务两侧仍回退到自身 id。

### H-2 取消
- `go/internal/tasks/gonewatch.go`：`WatchTaskGone` 轮询 store（先做一次同步探测区分“从未存在”和“运行中被删”），返回可取消 context，`Stop()` 等待 goroutine 退出。
- `go/internal/taskscan/preview_step.go`：步骤 ctx 绑定 watcher；`joinTaskPreviewStep` 等待后检查 watcher/`taskGone`，取消时把任务置 cancelled 并丢弃成功日志，删除时不再持久化；失败/取消主任务仍取消并等待 worker/ffmpeg。
- `go/internal/artwork/preview.go`：compose 前后检查 ctx；取消时写 stopped 状态；取消竞态下删除本次新建的 target；沿用既有 `taskRelease` 与临时目录清理。
- `go/internal/taskscan/taskhandlers.go` + copy/actor/repair/preview handler：最终持久化改走 `Manager.PersistHandlerResult`（与 `Cancel` 同锁、取消/删除优先、删除不重插）；修复 handler 的 deferred join 合并到统一 finish。
- `go/internal/wire/app.go`：`queueLocalPreview` 使用 watcher/可取消 ctx，检测到取消/删除返回 true 并追加“本地预览图生成已停止；已生成的文件保留”，`onTaskFinish` 跳过 fnOS 等成功钩子。
- `go/internal/tasks/queue.go`：`RunTask` 在 `OnFinish` 返回后于 manager 锁内复核 `m.cancelled` 与 store 行（删除→不持久化；cancelled→写 cancelled），与 `Cancel` 串行避免覆盖。

### M-1 重启恢复
- `go/internal/tasks/queue.go`：`RunTask` 成功且存在 `OnFinish` 时先以 running + `scrape_result_ready` 持久化刮削结果；`RecoverInterruptedTasks` 对 `running + scrape_result_ready` 不重排队，转为 succeeded、保留 finished_at/结果/日志，写恢复日志并标 `preview_recovery_pending`。
- `go/internal/tasks/store.go`：`PendingPreviewRecovery` / `ClearPreviewRecoveryPending`。
- `go/internal/artwork/taskops.go`：`ResumeTaskPreview` 在当前预览已可用或视频不存在时跳过，否则只排队预览。
- `go/internal/wire/app.go`：启动时在 `RecoverInterruptedTasks` 与 `StartPreviewRecovery` 之后调用 `resumeRecoveredScrapePreviews`，补排仅预览并清标记；正常路径仍保持 `OnFinish` 同步预览完成后才落最终 succeeded。

### M-3 读路径成本
- `go/internal/artwork/service.go`：per-Service 读缓存字段（path-mappings 签名、视频 memo、目录 shared memo、TTL）。
- `go/internal/artwork/preview.go`：`pathMappings` 签名缓存；`previewResolveVideo` 候选键 + TTL；`previewSharedFolderCached` 目录签名 + TTL；`previewManualPreview` 只 `isDir` + 缓存 shared + `stat preview.jpg`；`previewPublicStatus` 对 pending/running 直接返回（不解析视频/不探测目录），done 状态优先于手动预览。`previewOutputDirectory`（含写探测）仅保留给实际生成目标选择。
- `go/internal/artwork/fsutil.go`：`folderWriteProbes` 计数（测试断言只读轮询为 0）。

### L-1 历史配对孩子
- `go/internal/tasks/store.go`：`Children` 增加 `parallel_preview_of=''` 过滤；`ReconcilePairedPreviewChildren` 与 `Record` 审计能力保留。

### L-3 缓存清理
- `go/internal/artwork/preview.go`：`CleanupTaskPreview`（仅受控缓存目录、按 `previewSafeID(task)` 前缀匹配 JPEG 与对应状态 JSON，不碰媒体目录 `preview.jpg` 与其他任务文件）；`recoverPreviewState` 对不存在的 task/film 调清理而非留下 failed 文件。
- `go/internal/wire/routes.go`：`taskDeleteHandler`、`clearIdleTasks`（完成/失败清理）、`clearBatchHandler` 删除成功后调用清理（历史 paired 行经由同一删除路径一并清理）。

### L-5 版本稳定
- `go/internal/tasks/store.go`：`existingArtworkVersionTx` 读取 tasks + library_films 的 summary/payload 显式版本；`writeTaskTx` 合并最新版本写入两行；若保留版本晚于任务 `finished_at`，将持久化 `updated_at` 夹到该版本，使 canonical picker 不再产生第二次跳变。

---

## 3. 测试与验证

### 新增/更新测试
- `go/internal/artwork/preview_lifecycle_fix_test.go`
  - `TestAuxiliaryPreviewWritesLinkedFilmIdentity`（H-1：共享目录辅助预览写入关联影片 id/缓存目标，辅助 id 无分叉状态）
  - `TestAuxiliaryPreviewFailureVisibleOnLinkedFilm`（H-1：ffprobe 失败写入关联影片 failed+error）
  - `TestPreviewCancelStopsBlockedFFmpegAndLeavesNoOutput`（H-2：阻塞 ffmpeg 取消退出、停止状态、无 target/temp 残留）
  - `TestPreviewStatusPollingIsReadOnlyAndBounded`（M-3：空状态/详情轮询写探针=0、path-mappings/视频 stat/ReadDir 次数有界、手动 preview.jpg 及时可见）
  - `TestPathMappingsCacheValidatesFileSignature`（M-3：路径映射签名失效）
  - `TestPreviewVideoResolutionMemoHonoursTTL`（M-3：视频存在性 TTL）
  - `TestCleanupTaskPreviewRemovesOnlyOwnedArtifacts`（L-3：仅删本任务受控文件）
  - `TestPreviewRecoveryAdoptsRunningJobAndCleansOrphans`（L-3/M-1：running 状态恢复完成；孤儿状态与缓存清理）
- `go/internal/tasks/preview_lifecycle_test.go`
  - `TestFinalPersistPreservesPreviewArtworkVersion`（L-5：版本保留、canonical 不回落/不额外跳变、两行字段保留）
  - `TestRecoverInterruptedScrapeWithResultReadyOnlyFinalizes`（M-1：checkpoint 行只终态不重排；普通 running 行仍重排）
  - `TestRunTaskCancelDuringOnFinishPersistsCancelled`（H-2/M-1：OnFinish 阻塞时 Cancel 返回 true，最终 cancelled，无 succeeded 覆盖；期间存在 checkpoint 标记）
- `go/internal/taskscan/preview_lifecycle_fix_test.go`
  - `TestAuxiliaryPreviewSharedDirectoryUsesLinkedFilmIdentity`（H-1：copy / actor_backfill / artwork_repair 共享目录生成后关联影片 preview done + frames>0 + 缓存 target、辅助 id 无状态）
  - `TestAuxiliaryPreviewFailureVisibleOnLinkedFilm`（H-1：copy ffprobe 失败状态/错误）
  - `TestAuxiliaryPreviewCancelStopsBlockedPreview`（H-2：copy / actor / repair 阻塞预览 Cancel→true、ffmpeg 退出、最终 cancelled、无成功日志）
  - `TestPreviewStepDeleteDuringPreviewDoesNotReinsert`（H-2：删除分支停止预览且不重插任务）
- `go/internal/wire/preview_lifecycle_fix_test.go`
  - `TestAuxiliaryPreviewRoutesShareLinkedFilmIdentity`（H-1：辅助/影片 `/preview/status` done、`/preview` 200 同字节、详情 preview 字段与 artwork_version 一致、workflow 预览 done）
  - `TestAuxiliaryPreviewFailureShowsInDetailAndWorkflow`（H-1：详情 preview_status=failed/error、workflow 预览节点 failed+error、`/preview` 404）
  - `TestScrapePreviewCancelDuringOnFinish`（H-2：scrape OnFinish 阻塞预览 Cancel→true、ffmpeg 退出、最终 cancelled）
  - `TestStartupRecoveryResumesOnlyPreviewForCheckpointedScrape`（M-1：恢复不重跑 scraper、不重排队、补排预览完成、结果保留）
  - `TestDeleteAndClearBatchCleanPreviewCache`（L-3：DELETE 与 clear-batch 清理各自状态/缓存，保留其他任务、无关缓存与媒体目录 preview.jpg）
- `go/internal/tasks/paired_preview_compat_test.go`：`Children` 隐藏历史配对子任务，但记录仍可 `Record`/对账（L-1）。

### 执行命令与结果（本工作区，Windows，Go 1.22.12）
```
go test ./internal/taskscan ./internal/tasks ./internal/artwork ./internal/wire ./internal/httpsrv -count=1
ok  javsp-go/internal/taskscan  23.692s
ok  javsp-go/internal/tasks     31.026s
ok  javsp-go/internal/artwork   63.005s
ok  javsp-go/internal/wire      41.618s
ok  javsp-go/internal/httpsrv   6.570s

go vet ./internal/tasks ./internal/artwork ./internal/taskscan ./internal/wire ./internal/httpsrv
（无输出，通过）

go test ./... -run XXXNoSuch -count=1
（全部包编译通过）
```
额外全量 `go test ./... -count=1` 中 `internal/memmon` 的 `TestPeakTriggerRespectsCooldownAfterBurstEnds` 与 `internal/sidecar` 的 `TestBridgeManagerScopeCloseDuringStartForwardsToBridge` 在并行高负载下各超时/抖动一次；单独 `-run` 复跑均通过（`ok ... 0.177s` / `0.604s`），与本次改动包无关。

---

## 4. 未验证项/限制

- 未在真实 NAS / 生产 Docker / 真实 ffmpeg+ffprobe 上测量预览状态轮询的耗时与目录 mtime 影响；M-3 的收益由单元测试计数与静态路径确认。
- 未做真实进程崩溃/强杀与容器重启注入：M-1 通过“checkpoint 行 + 恢复调用 + 启动补预览钩子”的 Go 测试模拟，未覆盖真实容器信号/断电时序。
- 未运行 Playwright 浏览器回归（工作区无 frontend/node_modules）；本次未修改前端，H-1 的 URL/状态一致性由后端路由与 JSON 断言覆盖。
- 真实共享目录的 SMB/NFS 权限行为（只读挂载、写探测缓存 TTL 内外部权限变化）未在真实环境验证；TTL/目录签名变更后才会重新判定。
- 历史 paired 行仍保留在 tasks.db 供审计（已从 children 顶层/列表隐藏）；本次未提供批量清理历史 paired 行的独立 UI 入口。
- 取消宽限：watcher 默认 50ms 轮询，ffmpeg 通过 `exec.CommandContext` 终止；极端情况下系统进程回收延迟未在真实环境测量。
