# 364 · 刮削主任务预览抽帧与抓取/图片并行

> 基线：`main` `499ff0c2`（已 `git fetch origin main` 核对；362/363 在别的 worktree 改 videorepair，未触碰）。独立 worktree `cruz0407/preview-parallel`；改 `go/internal/tasks/queue.go`（启动钩子）、`go/internal/wire/app.go` + 新增 `go/internal/wire/preview_parallel.go`、`go/internal/artwork/preview.go`/`taskops.go` + 新增 `go/internal/artwork/preview_stage.go`、相关测试与本报告。本地 commit，未 push、未部署、未触碰生产/原片/运行中容器任务；真实媒体库文件名不在本报告输出。

## 1. 现串行根因

- 工作流图把「图片下载 / 预览抽帧」画成并行分支，但实现上预览只在 `wire/app.go` 的 `onTaskFinish` 里同步执行（`queueLocalPreview` → `Artwork.GenerateTaskPreviewContext` → `preview.go:generatePreviewContext`）。
- `tasks.Manager.runTask`（`queue.go`）先跑完整个 Python worker（元数据抓取 → 图片下载 → NFO → 文件整理），进程退出后才 `m.cfg.OnFinish(task)`；`ManagerConfig` 只有 `OnFinish/OnEnqueue/OnEvent/OnOperation`，**没有**「任务进入 running / worker spawn 前」的钩子。因此 scrape 主任务无法在抓取阶段就启动同任务的本地预览。
- 对比：`taskscan/preview_step.go:startTaskPreviewStep` 已经为 copy / artwork_repair / actor_backfill 等 Go handler 在任务**开头**并行启动同 task id 的预览步骤（`taskPreviewStep` + `WatchTaskGone` + 终态前 join），scrape 主任务走 Python worker，缺这一层。
- 用户截图现象解释：worker 运行期间没有任何 preview state 文件，`DetailPreviewFields → previewPublicStatus` 返回 `missing/pending`，`workflowPreviewNode` 在任务 running 时给「等待抽帧」；各节点都不处于 running，`workflowCurrent` 回落到「最后一个 done 节点」= 图片下载，于是顶栏显示「当前阶段：图片下载 · 已完成」，而预览实际要等 Python 退出后才跑。

## 2. 复用设计

### 2.1 `tasks.ManagerConfig` 新增两个生命周期钩子（`go/internal/tasks/queue.go`）

| 钩子 | 时机 | 语义 |
| --- | --- | --- |
| `OnStart(task)` | worker 路径任务行已持久化为 `running` 之后、`defaultCommand`/`env`/`cmd.Start()` 之前 | 同 task id 启动后台内部步骤；必须立即返回（重活放 goroutine）。只走 Python worker 路径：handler 类型任务（copy/preview/artwork_repair/actor_backfill）在 `runTask` 更早 return，不会触发。 |
| `OnStop(task)` | worker 阶段结束后的所有结果（成功/失败/取消/启动失败）：`OnFinish` 之后、终态持久化之前；启动失败路径（command/env/pipe/start）由 `defer` 在 `failTask` 之后释放 | 释放 `OnStart` 启动但 `OnFinish` 未 join 的内部步骤（失败/取消/删除/启动失败），取消 ffmpeg 并等待其退出。 |

`OnFinish` 契约保持不变：成功时仍在终态持久化之前调用，仍是「终态前完成内部 preview」的唯一 join 点；`wire.onTaskFinish` 里 `stopped=true` 时依旧跳过 fnOS auto-sync。

### 2.2 `wire` 侧：scrape 主任务的并行预览步骤（`go/internal/wire/preview_parallel.go`）

- `App` 新增 `previewSteps map[string]*scrapePreviewStep`（+ mutex），按 task id 索引；**一部影片一个主任务、一个内部步骤，从不新建 preview 子任务/卡片**。
- `onTaskStart`（`ManagerConfig.OnStart`）：
  - 仅 `task_type` 为 `scrape`（或空）且 `preview_gap=true` 时启动；`preview_gap` 是扫描时算出的「该片缺 preview.jpg」，排队影片不会被提前抽帧（只有真正进入 running 的当前影片才启动）。
  - 对任务做深拷贝快照（`Clone` + `TaskProgress` 投影，与 `taskscan/previewStepSnapshot` 一致）；
  - 复用 `ResolveTaskVideo` / `TaskPreviewGap`：无本地视频 → 记一条 `预览图未生成：未找到本地视频文件`（不启动 ffmpeg）；已有 `preview.jpg` → `预览图已存在，跳过生成`；否则起 goroutine 调 `Artwork.GenerateTaskPreviewStaged`；
  - 同一 taskID 只一份：已在表内直接复用（重复 `OnStart` / 同进程恢复不可能抽两次）；
  - 受控 watcher：`tasks.WatchTaskGone(store, taskID)`，任务行变 cancelled 或消失时取消 ctx，ffmpeg 立即停（H-2 同款）。
- `onTaskStop`（`ManagerConfig.OnStop`）：取走步骤；仍在运行则 `cancel()` + `wait()`（等 ffmpeg 进程/释放），并在失败/取消的任务上追加 `本地预览图生成已停止；已生成的文件保留`（在终态持久化前写入 `log_tail`）。
- `onTaskFinish`（`ManagerConfig.OnFinish`）：
  - 存在已启动步骤 → `joinScrapePreviewStep`：等步骤结束（预览较慢时在此阻塞，任务保持 running + `scrape_result_ready` 检查点）→ 检测 store 侧取消/删除（`stopped=true`，跳过 fnOS）→ 按成功/失败/跳过分别合并日志、`ReconcilePairedPreviewChildren`；
  - 不存在步骤（`preview_gap=false` 的强制重刮、历史任务、无 OnStart 路径）→ 保持原 `queueLocalPreview` 同步路径（兼容）。
  - 预览失败 / 无视频 / 已有预览：**log-only**，不改变 `status`/`error`，任务照常 succeeded；预览失败只在 preview state 记录 failed（workflow 预览节点显示失败 + error，与 257 语义一致）。
  - 预览在成功任务上完成 → 仍按原顺序 `FnosScheduler.QueueAutoSync(outputPaths)`。

### 2.3 关键点：抓取开始时最终输出目录未知 → 暂存（staged）+ join 时发布

`ResolveTaskVideo` 在任务开始只有 `input_files`（源文件）；JavSP 的 `summary.path.output_folder_pattern`（默认 `#整理完成/{actress}/[{num}] {title}`）依赖刮取后的元数据，`file_organizer` 在 worker 末尾才把视频移入输出目录。若一开始就以快照直接 `GenerateTaskPreviewContext`：

- `previewOutputDirectory` 会回落到源目录，`preview.jpg` 被写进**影片即将离开的收件目录**（残留垃圾；收件目录还可能被 JavSP 再次扫描）；
- 刮完快照的 `organized_files/save_dir/source path` 全变 → `previewStateCurrent` 失效，`previewPublicStatus` 回落 missing/pending，预览节点先 done 再跳回「等待抽帧」，最终还要再抽一次（等于没并行）。

因此拆成两步（`go/internal/artwork/preview_stage.go`）：

1. **提取到缓存（staged）**：`GenerateTaskPreviewStaged(ctx, taskID, snapshot, logf)` 复用 `GenerateTaskPreviewContext` 的整条链路（film 级 single-flight、gap 复查、ffmpeg slot 上限、超时/取消、`previewTaskLock`、状态机、compose），只是 `generatePreviewContextTo(..., staged=true)` 把拼图目标改为该任务的预览缓存条目 `previewCacheFile(taskID, source)`，并在 done 状态写 `staged: true`。**不会向媒体目录写任何文件**。
2. **运行期可读**：`previewPublicStatus` / `previewPath` 对 `staged && done` 判定 `previewStagedCurrent`（目标存在 + 当前解析到的视频内容标识 size+mtime 一致，忽略路径——同盘 rename 保留两者）。于是 workflow 预览节点在整个并行期间为 running（`preview_status=running` + `frames_done/frames_total`），提前完成后为 done（`N 帧 · 4 列`），`/preview` 也能直接读缓存拼图。
3. **join 时发布**：`PublishStagedTaskPreview(taskID, finalSnapshot)` 在 scrape 成功、`organized_files` + `progress.output.save_dir` 已知后调用：
   - `ResolveTaskVideo(finalSnapshot)` → 最终视频；`previewSourceRecord` 校验内容标识与 staged 源一致，不一致/视频缺失 → 返回 false，回落到原同步 `queueLocalPreview`（重新生成最终位置，绝不把错片拼图发布出去）；
   - `previewTargetPath` 选出与 257 完全一致的最终目标（可写且非「同目录多片」→ 输出目录 `preview.jpg`；否则仍走缓存条目）；
   - 目标与暂存文件不同则原子拷贝（`atomicWriteBytes`），随后删除暂存缓存条目；
   - 重写 done 状态：`staged` 去掉、`source`=最终视频记录、`task_fingerprint`=最终快照指纹、`target`=最终目标、`output_digest`、`frames_done/frames_total/columns/metadata` 保留、`touchArtworkVersion`。
   - 发布后 `previewStateCurrent(state, finalSnapshot, finalVideo)=true`，与 257「任务完成时生成的预览」状态形状逐字段一致。
4. **恢复路径**：`recoverPreviewState` 跳过 `staged` 状态（崩溃中的并行步骤由重排的主任务重启，不会再排一个独立后台预览写进源目录）；`ResumeTaskPreview` 先尝试 `PublishStagedTaskPreview`（崩溃在 OnFinish join 窗口的 M-1 任务直接发布缓存拼图，不再重复抽取）。

## 3. 启动 / join 时序

```text
Manager.runTask (Python worker 路径)
  ├─ persistIfActiveOrNew  → tasks 行 status=running（watcher 可观察到取消/删除）
  ├─ OnStart → wire.onTaskStart
  │      ├─ preview_gap 且 task_type=scrape？否 → 什么都不做（OnFinish 旧同步路径）
  │      ├─ 快照 Clone + TaskProgress；ResolveTaskVideo(input_files) / TaskPreviewGap
  │      ├─ 无视频 / 已有 preview.jpg → preDone（不启动 ffmpeg）
  │      └─ 注册 step → goroutine: GenerateTaskPreviewStaged(ctx=watcher, snapshot)
  │             preview state: probe → extract(逐帧写 frames_done) → compose → done(staged)
  │             （与 Python 元数据抓取 / 图片下载同时进行；workflow 预览节点 running→done）
  ├─ cmd.Start / consumeOutput（元数据、图片事件照常写入 progress）
  ├─ worker 退出 → 计算 succeeded/failed/cancelled
  ├─ M-1 检查点：succeeded 且 OnFinish → 行保持 running + scrape_result_ready 持久化
  ├─ OnFinish（未取消）→ wire.onTaskFinish
  │      ├─ 取走 step → joinScrapePreviewStep
  │      │      ├─ wait()：预览较慢则在此等待（任务仍是 running）
  │      │      ├─ watcher/store 复查取消或删除 → stopped=true（跳过 fnOS，manager 落 cancelled）
  │      │      ├─ preDone：用最终快照复核（视频已被整理走 → 回落 queueLocalPreview；
  │      │      │           最终仍缺预览 → 生成；仍不需要 → 记“已存在/未找到视频”）
  │      │      ├─ 失败 → 合并 logf 行 + 失败行（log-only）
  │      │      └─ 成功 → PublishStagedTaskPreview(finalSnapshot)
  │      │                 → 输出目录 preview.jpg（或共享/只读目录的缓存条目）+ 状态重写为最终指纹
  │      │                 → 追加“本地预览图已生成：N/M 帧”+ ReconcilePairedPreviewChildren
  │      └─ stopped? → return；否则 FnosScheduler.QueueAutoSync(outputPaths)
  ├─ OnStop → wire.onTaskStop（OnFinish 已 join 时为空操作；否则 cancel+wait，失败/取消时加停止日志）
  └─ H-2 锁内复查取消/删除 → 终态持久化（succeeded / failed / cancelled；已删除则不回写）
```

- 两条分支谁先完成都正确：预览先完成 → 状态 done(staged)，worker 结束后 OnFinish 直接发布收尾；worker 先完成 → OnFinish 在 join 等待（行保持 running + `scrape_result_ready`），预览结束后再发布并落终态。
- 取消/删除：`Cancel` 先把行写成 cancelled → watcher 立刻取消预览 ctx（不等 worker 退出）→ OnStop/join 再 wait 一次确认 ffmpeg 已退出，无遗留进程；H-2 的锁内复查保证不会把 cancelled 覆盖成 succeeded。
- 任务失败：`OnFinish` 不 join（`wire.onTaskFinish` 对非 succeeded 直接 return）→ `OnStop` 取消并等待预览；暂存文件不发布。

## 4. 并发边界与语义保持

- **只并行当前影片内部**：预览步骤只在 scrape 主任务真正 running（worker 即将 spawn）时启动，处于排队状态的影片没有步骤、不会提前抽帧。
- **一部影片一个主任务**：步骤挂在同一 task id 上，只写该 task 的 preview state/缓存；不创建独立 preview 子任务、不新增卡片（测试断言 `tasks` 行数恒为 1）。
- **不重复启动**：`previewSteps` 按 task id 单例；`GenerateTaskPreviewStaged` 保留 film 级 single-flight 与 gap 复查；重启/恢复路径（`RecoverInterruptedTasks` → `OnStart`、`ResumeTaskPreview`、`recoverPreviewState`）各自避免重复。
- **ffmpeg 上限**：沿用 `previewSlots`（`clamp(NumCPU,1,4)`）与 film 锁，不会因并行预览压过同任务的图片下载。
- **不新建/不改变状态语义**：任务终态字段、`scrape_result_ready` 检查点、取消/删除/配对子任务对账（`ReconcilePairedPreviewChildren`）、fnOS auto-sync 顺序保持原样；预览失败仍 log-only。
- **workflow/API**：预览节点在并行期间显示 running（`preview_status=running` + 抽帧进度）、staged 完成显示 done、失败显示 failed+error；主任务阶段文字不再把「图片下载·已完成」当整任务（预览 running 时 `current=预览抽帧`；两分支都完成且 output 证据已到时 `current=整理输出`）。未改前端代码：`TaskWorkflow.tsx` 只消费后端 workflow 数据。

## 5. 测试

新增：

- `go/internal/artwork/preview_stage_test.go`
  - `TestStagedTaskPreviewExtractsToCacheAndPublishesToFinalFolder`：staged 提取落在 `preview-cache`、源目录不产生 `preview.jpg`、`staged` 状态下 public status/previewPath 为 done（迁移前快照与迁移后快照都能读到）、rename 后 `PublishStagedTaskPreview` 发布到输出目录 `preview.jpg`、暂存文件清理、状态重写后 `previewStateCurrent` 为真。
  - `TestStagedTaskPreviewPublishesToCacheForSharedFinalFolder`：输出目录「同目录多片」→ 发布到该片自己的缓存条目，输出目录不写 `preview.jpg`。
  - `TestStagedTaskPreviewPublishRefusesChangedOrMissingVideo`：视频内容变化 / 视频消失 → 拒绝发布、不写 `preview.jpg`、staged 状态保持。
  - `TestStagedTaskPreviewFailureWritesFailedStateAndNeverPublishes`：ffprobe 失败 → state failed、不发布、无 `preview.jpg`。
  - `TestResumeTaskPreviewPublishesStagedCollageAfterRestart`：M-1 重启恢复直接发布已完成的 staged 拼图，不再排队第二次抽帧。
- `go/internal/wire/preview_parallel_test.go`（真实 `tasks.Manager` + 子进程 helper 模拟 JavSP：阻塞在 scrape 阶段、gate 释放后 rename 视频并上报 `output`/`file_organizer` 进度事件；可阻塞/可失败的假 ffmpeg）
  - `TestScrapePreviewRunsInParallelWithWorkerAndPublishesOnJoin`：**worker 被 gate 阻塞在 scrape 阶段时预览已开始抽帧**（worker 退出前），期间行状态 running、`preview_status=running`、任务行数 1；释放后任务 succeeded、日志含「本地预览图已生成：N/M 帧」与「JavSP 执行完成」、`preview.jpg` 落在整理后的输出目录且源目录无残留、最终状态 done 且非 staged、fnOS `AutoDue` 已排。
  - `TestScrapePreviewJoinWaitsForSlowPreviewBeforeTerminalPersist`：预览是慢分支：worker 完成后行停在 running + `scrape_result_ready` 且 RunTask 未返回，释放预览后才落 succeeded 并出现 `preview.jpg`。
  - `TestScrapePreviewFailureIsLogOnly`：预览失败 → 主任务 succeeded/无 error、日志有失败行、state failed、不发布、无新任务。
  - `TestScrapePreviewMissingAndExistingVideoCases`：无视频（不启 ffmpeg、无 state、记「预览图未生成」）；已有 `preview.jpg` 且视频未移动（不启 ffmpeg、记「预览图已存在，跳过生成」）；源目录是过期 `preview.jpg` 而视频被整理走（join 复核后仍生成最终位置的预览）。
  - `TestScrapePreviewCancelStopsExtraction`：Cancel → 阻塞中的 ffmpeg 退出、终态 cancelled/error 空、日志含「任务已停止」与「本地预览图生成已停止」、不发布、不排 fnOS、行数 1。
  - `TestScrapePreviewFailedWorkerStopsExtraction`：worker 失败（退出码 7）→ 阻塞预览被取消并等待（ffmpeg 已退出）、终态 failed、停止日志已持久化、步骤已释放。
  - `TestScrapePreviewDeleteStopsExtraction`：运行中删除任务行 → 预览取消、不重新插入行、不发布、步骤已释放。
  - `TestScrapePreviewFallsBackToOnFinishWhenNotStarted`：`preview_gap` 缺省（强制重刮 / 历史路径）不启动并行步骤，`onTaskFinish` 仍同步生成并落到最终目录（状态非 staged）。
  - `TestScrapePreviewStartIsIdempotent`：同 taskID 重复 `onTaskStart` 只抽一次（extraction 调用数 == 1）；`onTaskStop` 取消阻塞抽帧并记停止日志。
- `go/internal/tasks/scrape_start_hook_test.go`
  - `TestRunTaskStartStopHooksWrapScrapeWorker`：钩子顺序 `[start finish stop]`；`OnStart` 时行已是 running（先持久化后钩子）；`OnStop` 收到 succeeded。
  - `TestRunTaskStopHookRunsOnFailedScrape`：失败任务 `OnFinish` 与 `OnStop` 都收到 failed 状态，顺序 `[start finish stop]`。
  - `TestRunTaskStopHookRunsOnStartupFailure`：command 构建失败（worker 从未启动）仍然 `start → stop`，终态 failed。
  - `TestRunTaskHooksSkipHandlerTasks`：copy 等 handler 任务不触发 scrape 钩子。
- `go/internal/tasks/workflow_test.go`
  - `TestWorkflowScrapeParallelPhaseNeverReportsImagesAsWholeTask`：预览 running 时 `current=预览抽帧`；预览 done + 图片 done + output 证据 → `current=整理输出`（organize running）；预览 done 但 output 未到 → `current=预览抽帧`（绝不回落成「图片下载·已完成」）。

执行结果（本机 Windows，go1.22.12；Linux 交叉仅编译/vet）：

| 命令 | 结果 |
| --- | --- |
| `go test -count=1 ./internal/artwork ./internal/tasks ./internal/taskscan ./internal/wire` | PASS（artwork 48.792s / tasks 27.476s / taskscan 14.841s / wire 44.140s） |
| `go vet ./internal/artwork ./internal/tasks ./internal/wire ./internal/taskscan` | PASS（无输出） |
| `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go vet ./...` | PASS（无输出） |
| `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go test -c`（artwork / tasks / wire） | 编译成功 |
| `go test -count=1 ./...` | PASS（29 个包全部 ok，退出码 0） |

## 6. 未验证项与边界

- 未在真实 Python sidecar（`javsp_web` + `vendor/JavSP`）上跑完整刮削：测试用子进程 helper 模拟「元数据 → 阻塞 → 整理/rename → output/file_organizer 进度事件」，未验证真实 JavSP 在大文件上 `transaction.organize` 与被并行读取的源视频的实际交互（Linux/NAS 上 rename 不影响已打开的读句柄；**Windows 上 ffmpeg 正读文件时 rename 可能失败**，JavSP 会重试/失败，该平台风险未实测）。
- 未在 fnOS/NAS 实机验证：真实 ffmpeg 与图片下载并发时的磁盘 I/O 竞争、FUSE/NAS 上的 rename+stat 内容标识（size+mtime）稳定性、以及 `previewSlots` 上限下的实际耗时收益。
- 未验证前端实际渲染（未改前端；仅用 workflow 数据测试断言节点状态/当前阶段）。
- 未验证 ffmpeg 长时间阻塞时用户强制删除（删除 API 对 running 任务仍要求先停止，本次未改该契约）。
