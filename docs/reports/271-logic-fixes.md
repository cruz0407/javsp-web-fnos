# 271 · 任务逻辑/并发/恢复修复（270 审计 01/02/03/04/06/07）

基线 `b7ea49b4`；独立 worktree `cruz0407/fix271-logic`；只改 JavSP Go 代码，本地提交，不 push、不部署、未触碰生产 NAS/真实库/凭据。测试数据均为中性合成值（`SYNTH-999`、`sample.mp4` 等）。

## 逐项状态

### 01 高 · scan/gap 取消后仍创建并排队子任务 — 已修复

- 修复内容：
  - `go/internal/tasks/store.go:990` 新增 `UpsertIfStatus`：仅当持久行仍存在且当前状态在允许集合内才写入，绝不重建已删除行。用于进度/启动/失败等写入。
  - `go/internal/tasks/store.go:1020` 新增 `CommitBatch`：`BEGIN IMMEDIATE` 单事务内先校验父行存在且状态为 `queued/running`，再写父任务与全部子任务；父行已取消/已删除或任意写入失败时整批回滚。
  - `go/internal/taskscan/scan.go:270` 新增 `persistActiveTask`；扫描初始/进度/失败/全已刮成功写均改用它（`scan.go:523,537,547,615`）；最终父成功 + 子任务落库改为单次 `CommitBatch`（`scan.go:693`），提交失败或父行已取消时 `committed` 保持 false，由 defer `discardPrepared` 清理预生成配置，不入队子任务。
  - `go/internal/taskscan/gap.go:261,590,627,666` 进度/失败/阶段写同样只在 active 状态生效；最终 `UpsertMany` 改为 `CommitBatch`（`gap.go:752`）。
- 并发时序：取消在 `filterActiveChildren` 回调中胜出后，父行持久状态已是 `cancelled`，`CommitBatch` 前置条件失败并回滚，scan/gap 都不再写成功父行、不写子行、不 `Enqueue`。
- 测试：`go/internal/taskscan/logic_fix_271_test.go:25,70`（scan/gap 取消竞态）；`go/internal/tasks/logic_fix_271_test.go:10`（状态条件写不覆盖终态/不重建已删行）。

### 02 高 · scan 先报成功再逐条写子任务，崩溃永久漏单 — 已修复

- 修复内容：父任务 succeeded + 全体子任务 queued 同事务提交（`taskscan/scan.go:693` / `taskscan/gap.go:752`）；只有提交成功后才 `committed=true` 并 `Enqueue`。进程在提交前崩溃 → 父行仍为 running，重启 `RecoverInterruptedTasks` 重排；提交后、入队前崩溃 → 子行已是 queued，重启恢复会重排子任务，不会出现“父成功、子缺失”。
- 测试（故障注入）：`taskscan/logic_fix_271_test.go:112` 用 SQLite trigger 阻断 queued 子行插入，验证整批回滚、父行保持 running、无子行、配置清理、`Recoverable` 含父任务；移除 trigger 后恢复并重跑成功创建子任务。`tasks/logic_fix_271_test.go:52` 验证 `CommitBatch` 回滚、成功提交后子行可被恢复入队、取消父行前置条件拒绝提交。

### 03 高 · scrape 启动前取消被 running 覆写、重启重排 — 已修复

- 修复内容：
  - `go/internal/tasks/queue.go:421` `persistIfActive`：仅更新 active 行；`:438` `persistIfActiveOrNew` 仅在行不存在且无 cancel/delete 标记时兼容旧测试的“未持久化直接 RunTask”路径，绝不复活已取消/终态行。
  - `go/internal/tasks/queue.go:882` 启动状态转换改为条件写（允许 queued/running）；失败时走 `resolveUnstartedTask`（`queue.go:464`）。
  - `resolveUnstartedTask` 清理内存标记并核对持久终态；若竞态下取消标记已置但行仍 active，则主动写 `cancelled`，杜绝留下 running 行被重启重排。
  - `queue.go:913` 启动进程前二次检查取消/删除，改走同一终态收敛函数；`:1016` checkpoint `scrape_result_ready`、`:1123` 进度写、`:1091` `failTask` 及 worker 错误/panic 落库均改为条件写（`persistIfActive` / `persistIfActiveOrNew`），避免覆盖取消。
- 测试：`tasks/logic_fix_271_test.go:133` 用 `Now` 回调在写 `started_at` 时精确插入 `Cancel`，验证命令构造未到达、记录保持 cancelled、`Recoverable` 为空、`RecoverInterruptedTasks` 恢复数 0、pending 0。

### 04 高 · 增量重查未接到生产管理器 — 已修复

- 修复内容：
  - `go/internal/wire/app.go:426` 为生产 `tasks.ManagerConfig` 注入 `Classifier: app.classifyIncrementalTask`。
  - `go/internal/wire/app.go:649` 实现分类器：读取任务 `input_files`（回退 `input_directory`），解析任务快照 `config_path` YAML，使用 `tasks.NewInspector(... ExcludeActive: true, Tasks: a.Tasks)` 重新读取文件证据，`ClassifyGroup(paths, cached=false, learn=false)`；非 `new` 由 Manager 既有预检跳过刮削并记录 `incremental_outcome/reason`。
  - 显式强制扫描不携带 `incremental_check`（prepare 既有逻辑），仍走完整刮削命令路径；分类器错误（缺少输入路径）走 `failTask`，不启动进程。
- 测试：`wire/logic_fix_271_test.go:29`（生产 Manager 真实接线：损坏 NFO → `review`、未走命令构造）；`:71`（错误分支失败；无 `incremental_check` 的强制任务仍进入命令路径并报 `启动失败`）。

### 05 中 · 下载列表慢响应回滚取消 — 未修改（按边界归下载 worker）

- 未改 `go/internal/dlmgr/service.go` 或 `go/internal/dlmgr/**`；由下载 worker 处理。

### 06 中 · 启动挂载未就绪清掉预览恢复标志 — 已修复

- 修复内容：`go/internal/wire/app.go:625-756` 重构 `resumeRecoveredScrapePreviews` 为 `tryResumeRecoveredPreview`：
  - 先用 `Artwork.ResolveTaskVideo` 检查视频可达性；不可达时**保留** `preview_recovery_pending`，写入 `preview_recovery_attempts` 与 `preview_recovery_message`（“视频暂不可访问…”），不写预览状态文件。
  - 限次退避重试：最多 5 次，2s 起指数退避封顶 30s（`previewRecoveryDelay`）；超过上限保留标志与说明，下次启动继续尝试。`App.previewRecoveryStop` 与 `Close` 停掉待触发定时器。
  - 视频可达后才调用 `ResumeTaskPreview` 并清除恢复标志；已有预览/已接管/已排队时仍正常消费标志。
- 测试：`wire/logic_fix_271_test.go:124` 从“已 checkpoint、无状态文件、视频不存在”开始，验证首次恢复保留标志/记录说明/无状态文件；创建视频并用新 Artwork 实例清负缓存后再次恢复，验证标志清除、状态 `done`、`preview.jpg` 生成。

### 07 低 · 普通任务永久保留历史配对 ID / 无条件写 pairBlocked — 已修复

- 修复内容：`go/internal/tasks/queue.go:192-240` 新增配对引用判断与释放；primary 结束/取消后若不再有 pending 或 running 配对子任务，删除 `primaryStarted`/`pairBlocked`；`cancelPairedChildrenLocked` 无配对引用时不写 `pairBlocked`，有配对时在子任务清理/结束后释放；`Enqueue` 仅在历史上配对子任务晚到且主任务已终态时补建索引；恢复历史配对子任务路径保持可运行。
- 测试：`tasks/logic_fix_271_test.go:189`（200 个普通任务完成/关闭后 `running=primaryStarted=pairBlocked=0`）；`:213`（历史配对主/子任务均完成后各索引归零）。

### 08 低 · MissAV Twitter 备用图宽高热验 — 未修改（范围外交接）

- 该项位于 Python 爬虫 `vendor/JavSP/javsp/web/missavfix.py:218-219,284-316`（`_image_dimensions` 按 `property` 查 twitter:image 尺寸），不属于 Go/tasks 修复范围；按任务要求记录交接协调者/爬虫 worker 处理（需统一 attr 传递并兼容两种标法、补 `(0,0),True` vs `(400,800),False` 对照测试）。本 worktree 未改 `vendor/**`、`javsp_web/**`。

## 共享文件与 hunk 说明

- `go/internal/wire/app.go`：
  - App 结构新增 `previewRecoveryMu/previewRecoveryStop/previewRecoveryClosed` 字段；
  - `New` 中 ManagerConfig 增加 `Classifier: app.classifyIncrementalTask`；
  - 新增 `classifyIncrementalTask`、`tryResumeRecoveredPreview`、`resumeRecoveredScrapePreviews`、`previewRecoveryDelay`、`previewRecoveryStopped`、`schedulePreviewRecoveryRetry`；
  - `Close` 增加停止预览恢复重试定时器。
- `go/internal/tasks/store.go`：仅新增 `statusAllowed`、`taskStatusTx`、`UpsertIfStatus`、`CommitBatch`，未改既有读写语义。
- `go/internal/tasks/queue.go`：启动/进度/失败条件写与终态收敛、配对索引释放；未改 `dlmgr`、`artwork`、`presets`、`javsp_web`。
- `go/internal/taskscan/scan.go`、`gap.go`：仅 active-only 写与事务提交、失败清理。
- 新增测试文件：`go/internal/tasks/logic_fix_271_test.go`、`go/internal/taskscan/logic_fix_271_test.go`、`go/internal/wire/logic_fix_271_test.go`。

## 测试结果

环境：Go 1.22.12（工具链 `/c/Users/CRUZ/tools/go/bin/go.exe`），`GOPROXY=off GOTOOLCHAIN=local`；本机 `CGO_ENABLED=0` 且无 `gcc`，未运行 `-race`。

- `go test ./internal/tasks -count=1 -timeout=240s` → **ok** (32.970s)
- `go test ./internal/taskscan -count=1 -timeout=180s` → **ok** (27.496s)
- `go test ./internal/wire -count=1 -timeout=300s` → **ok** (38.369s)
- `go build ./...` → **ok**（无输出）
- 新增定向测试全部通过（上述文件内 12 个测试函数，含 scan/gap 取消与故障注入、store 原子条件提交、启动取消竞态、配对索引释放、增量重查接线/错误/强制分支、离线预览恢复标志保留与在线恢复）。

## 未验证 / 边界

- 未运行 `-race`（CGO=0 无 gcc）；未做真实 NAS/挂载盘延迟、真实 ffmpeg、真实进程崩溃/断电复现，仅用临时 SQLite + trigger 故障注入与内存/本机测试替身。
- 06 的 5 次退避重试只验证了首次保留标志、说明字段和视频恢复后的消费路径，未等待完整 2s→30s 全部退避计时。
- 04 的分类器使用任务快照配置 + 文件证据 + `tasks.TaskStore`（`ExcludeActive: true`），未额外注入 `media_index.db` 的 `MediaIndex`；如需把历史 media 索引证据也用于重查，可在不新增第二连接的前提下后续统一注入。
- 05 由下载 worker 范围处理；08 为 Python 爬虫范围，已记录交接。
- 未 push、未部署、未触碰生产数据/凭据。
