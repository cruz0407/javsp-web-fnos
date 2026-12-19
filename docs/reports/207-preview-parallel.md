# 207 — 半 Go 缺「刮削成功后自动排队本地预览」+ 影片预览与刮削解耦并行

基线：`origin/main` = `bcc86f37`。分支：`cruz0407/207-preview-parallel`。
改动范围：`go/internal/artwork/{preview.go,service.go,taskops.go}`、`go/internal/wire/app.go`、
`go/internal/tasks/{incremental.go,prepare.go}`、`go/internal/taskscan/{gap.go,scan.go}` + 对应 Go 单测、本报告。
**未改 Python（`javsp_web/tasks.py` / `local_preview.py` / `task_scans.py`）、未改前端、未改 ffmpeg 抽帧/合图逻辑、未改 NFO/图片判定。**

## 0. 结论

1. **补齐 PY parity**：Go 的 `App.onTaskFinish`（`wire/app.go`）之前只做 `FnosScheduler.QueueAutoSync`。
   现在对 **succeeded 的 scrape 任务**（`task_type` 为 `""` 或 `"scrape"`）调用
   `artwork.QueueScrapePreview(task)`：`preview_gap` 缺失时 `queuePreview(taskID, item, force=false)`，
   入队成功在 `log_tail` 追加 **「影片预览图已加入后台生成队列」**；失败/异常只记日志行，
   **不改 status/error/progress**（与 PY `tasks._queue_local_preview` 一致，OnFinish 在 Manager `persistTask` 之前调用，日志行随任务一起落库）。
2. **并行解耦（业主诉求 a/b）**：对 `state=new && preview_missing=true` 的影片（**返工 §7 起同样覆盖 `state=copy` / `state=repair`**），**gap plan、智能扫描（`skip_scraped` 扫描）和自动刮削定时任务**在创建 scrape/copy/artwork_repair 子任务的同时
   **再创建一个 `task_type=preview` 的子任务**，两者同一批同时入队，预览走现有 preview handler（本地 ffmpeg，不联网），
   **不再等刮削完成**。选这个方案而不是「scrape 入队时进程内起预览」的理由见 §2。
3. **幂等去重**（三层，见 §3）：`preview_gap` 预检（已有 preview.jpg 永不排队/不建子任务）、
   **影片级 single-flight**（同一视频同一时刻只允许一个生成，跨任务 id，scrape 后台队列与 paired preview 子任务互相让路并复用产物）、
   计划级 `filterActiveChildren`（同一影片已有进行中的任务时二次 plan 不建任何子任务）。
4. **文案/计数自洽**：`new + preview_missing` 的 `gaps` 增加「预览」、`actions` 增加「本地生成预览（不联网）」，
   于是「发现 2 项缺口 → 直接创建 2 个修复子任务」（NFO → scrape，预览 → preview 子任务）；
   被跳过的影片数、扫描 `discovered_files` 都按**去重后的影片**计，不会出现「1 部影片跳过 2 个」「发现 1 个文件=2」。
5. 全量验证：`go test ./...` **941 PASS / 0 FAIL**、`go vet ./...` 干净、`GOOS=linux go build ./...` + `go vet` 绿。
   本机无 gcc → `-race` 未跑（见 §6）。

## 1. 改动点

### 1.1 `go/internal/wire/app.go`
- `onTaskFinish` 在 fnos 自动同步之后调用新的 `queueLocalPreview(task)`。
- `queueLocalPreview`：`task_type` 非 `""`/`"scrape"` 直接返回（copy/preview/artwork_repair/gap/scan 不受影响）；
  `a.Artwork == nil` 安全返回；`defer recover()` 兜底（异常只追加「影片预览图排队失败，已保留刮削结果」，不改状态）；
  调用 `a.Artwork.QueueScrapePreview(map[string]any(task))` 并把返回的日志行追加到 `task["log_tail"]`。
- 任务 item 形状 = PY 传入的 task 本体（`id/task_type/input_directory/input_files/file_organizer/progress.output.save_dir/...`），
  `previewResolveVideo` 与 `previewTaskFingerprint` 所需字段齐全（与 `taskscan.queueGapPreview` 传 `map[string]any(task)` 相同）。

### 1.2 `go/internal/artwork/{preview.go,taskops.go,service.go}`
- **影片级 single-flight**：`Service.previewFilms map[string]*previewFilmJob`（key = 规范化视频路径，Windows 下折叠大小写；由既有 `previewMu` 保护）。
  - `acquirePreviewFilm(taskID, video, wait)`：`wait<=0` 不阻塞（被别人占用返回 `ok=false`）；`wait>0` 加入（有界等待对方完成后重新抢占）。
  - `queuePreview`：先抢影片级 single-flight（失败 → `false`），再走既有 `previewActive[taskID]` 逻辑；后台 goroutine `defer releaseFilm()`。
  - `GenerateTaskPreview`（preview handler 用）：先 `acquirePreviewFilm(previewFilmWait=330s)` 加入同名影片的在跑生成，
    再**重新做一次 `TaskPreviewGap`**：等到了别的任务产出的 preview.jpg → 返回 `Reused=true`（handler 记「预览图已存在，跳过生成」），不再抽帧；
   超时 → `PreviewError("影片预览图正在其他任务中生成，请稍后重试")`。
- **`QueueScrapePreview(item) string`**（新，taskops.go）：mirror `_queue_local_preview`，返回要追加的**一行**日志（`""` 不记）：
  - 找不到本地视频 → 「预览图未生成：未找到本地视频文件」（不排队）
  - preview.jpg 已存在（`TaskPreviewGap`）→ 「预览图已存在，跳过生成」（不排队）
  - `queuePreview(id, item, force=false)` 成功 → **「影片预览图已加入后台生成队列」**
  - 影片正在生成中 → 「影片预览图已在生成中，未重复排队」
  - 所有分支都不碰任务 status/error/progress，不 panic。

### 1.3 `go/internal/tasks/incremental.go`（`SmartPlanFields`）
- `state == "new" && preview_missing` 时 `gaps += "预览"`，`actions += "本地生成预览（不联网）"`（原来只有 copy/repair 才加这两项）。
  于是 gap plan / smart scan 的 `items[].gaps`、`gap_counts`、`gap_total`、`actions` 与实际创建的子任务数一致。
- `copy` / `repair` 的既有聚合不变：仍在**同一个** copy/repair 子任务里由 `queueGapPreview` 兜底（不同影片多缺口仍是 1 个修复任务）。

### 1.4 `go/internal/tasks/prepare.go`（智能扫描 / 自动刮削定时任务）
- `SkipScraped` 非 PlanOnly 分支 `state=="new"`：建 scrape 子任务后，若 `preview_missing` 再追加 `newParallelPreviewTask(...)`：
  `task_type=preview`、`preview_gap=true`、`incremental_reason/preview_reason/preview_log` 用影片的 `preview_reason`（缺省「缺少 preview.jpg」）、
  `batch_id` 同 batch、`parallel_preview_of=<scrape 子任务 id>`、`task_concurrency=clamp(opts.Concurrency+1,2,32)`。
- `plan_only`（dry-run）不会生成任何子任务（`if opts.PlanOnly { return true }` 早退，测试覆盖）。

### 1.5 `go/internal/taskscan/gap.go`
- `childTasksForDecision` 的 `state=="new"` 分支同样返回 `[scrape, pairedPreview]`；新增 `makeParallelPreviewTask`（同上字段，`parallel_preview_of`、`task_concurrency=preset 并发+1`）。
- `skipped_active` 用 `skippedFilmCount(skipped)`（按影片去重）而不是 `len(skipped)`，文案「跳过 N 个正在处理的影片」按片计数。

### 1.6 `go/internal/taskscan/scan.go`
- `filterActiveChildren`：路径映射的值从 `bool` 改为 **占用方 task id**（存量 active 任务占位为 `""`）。
  仅当当前子任务带 `parallel_preview_of` 且占位方就是它配对的 scrape 子任务（或占位方就是它自己配对的占位）时**不算重复**；
  其他任何占用（存量 active 任务、其他子任务）照旧跳过 → 既有行为逐条保持。
- 扫描 `discovered_files` 按去重文件计（paired preview 不重复计数）；`skipped_active` 与文案用 `skippedFilmCount`（按去重影片计）。

## 2. 为什么选「gap plan / 扫描同时建 preview 子任务」而不是「scrape 入队即进程内起预览」

| 维度 | A：paired preview 子任务（已实现） | B：scrape 入队时进程内 queuePreview |
| --- | --- | --- |
| 可见性 | 任务列表能看到「补预览：xxx」子任务、进度/日志/取消/失败原因都可查；协调者复验能直接看到 scrape+preview 两个任务 | 只有进程内状态文件，任务列表只有一个 scrape 任务，失败原因不可见 |
| 复用 | 直接复用现有 preview handler（`runPreviewTask`：gap 判定、取消、日志、progress、落库、并发槽） | 需要另写一套入队即触发的编排，绕开 handler 语义（取消/重试/进度都不一致） |
| 并行保证 | Manager 批槽位 `task_concurrency+1` + `filterActiveChildren` 配对豁免，预览与 scrape 同时被 worker 取走（有 Manager 级单测） | 依赖 scrape 入队时机，只在 gap plan/scan 处插桩，语义分散 |
| 幂等 | 影片级 single-flight + gap 预检 + active 路径过滤，三条独立防线 | 同样需要影片级 single-flight（不同任务 id 仍会撞） |
| 风险 | 需要动 `filterActiveChildren`（共享于 scan/gap/schedules）+ `task_concurrency` 语义，改动集中在 2 处且有配对例外控制 | 改动小，但启动时机与任务生命周期解耦（scrape 被取消/删除后进程内预览仍在跑），且无任务可观测性 |

结论：A 的可见性/复用/可测性更好，且与业主「看 scrape+preview 都出任务」的验收一致；风险点（批槽位、重复过滤）已用最小例外处理并各配单测。

## 3. 幂等证据（同一影片同一时刻只有一个进行中的预览生成）

1. **已有 preview.jpg**：`new` 决策 `preview_missing=false` → 不建 preview 子任务（`TestGapPlanNewMovieWithExistingPreviewCreatesOnlyScrape`）；
   scrape 成功后 `QueueScrapePreview` 预检 gap → 只记「预览图已存在，跳过生成」，`runner.callsSnapshot()` 无新增 ffmpeg 调用
   （`TestQueueScrapePreviewLogsQueueSkipAndVideoMissing`、`TestOnTaskFinishSkipsExistingPreview`）。
2. **影片级 single-flight（跨任务 id）**：
   - paired preview 子任务在跑时 scrape 成功的自动排队：`QueueScrapePreview` → 「影片预览图已在生成中，未重复排队」，0 次 ffmpeg（`TestQueueScrapePreviewJoinsPairedFilmGeneration`）。
   - 反向（scrape 后台先生成，preview 子任务后到）：`GenerateTaskPreview` 加入并等待，对方产出 preview.jpg 后返回 `Reused=true`，0 次 ffmpeg（`TestGenerateTaskPreviewJoinsConcurrentFilmGeneration`）。
   - 后台生成失败后释放影片锁，可再次排队（`TestAcquirePreviewFilmReleasedOnFailure`）；超时返回明确错误（`TestGenerateTaskPreviewFilmBusyTimeout`）。
3. **端到端（taskscan）**：gap plan 对无 NFO 新片建 scrape+preview 两个 queued 子任务 → preview 子任务独立跑完生成 preview.jpg，
   scrape 任务仍为 queued（没等刮削）→ 之后 scrape 成功自动排队只记「预览图已存在，跳过生成」
   （`TestGapPlanNewMovieParallelPreviewAndScrapeQueueDoNotDuplicate`）。
4. **计划级**：第一个 plan 的两个子任务还在 queued/running 时再发一次同一目录的 gap plan → `created=0`、`skipped_active=1`（按影片计），任务表只多出第二个 plan 本身
   （`TestGapPlanNewMovieParallelPreviewIsIdempotent`）。
5. **并行可取**：`TestGapPlanParallelPreviewChildIsNotBlockedByBatchConcurrency`（paired preview 子任务 `task_concurrency=2`，与 scrape 同 batch）
   + `tasks.TestTakePendingAllowsPairedPreviewChild`（Manager `TakePending`：scrape 占 1 槽后 paired preview 仍可被取走；`task_concurrency=1` 的普通 preview 仍被挡住）。
6. **dry-run / 只读**：gap plan 取消 → 0 子任务（`TestGapPlanCancelledLeavesNoChildren` 现在覆盖「新片缺预览」）；`PrepareTasks PlanOnly` 对新片缺预览返回 decisions（gaps `[NFO, 预览]`）但 `Prepared` 为空、不写 task-config、不写 media index（`TestPrepareTasksPlanOnlyNewFilmWithPreviewGapCreatesNoPreviewChild`）。

## 4. 与 Python 行为差异（Go 半有意为之）

| 场景 | Python（`tasks.py` / `task_scans.py`） | Go（本次） | 原因 |
| --- | --- | --- | --- |
| scrape 成功自动排队预览 | `local_preview.queue(force=False)` 直接排队（不预检 preview.jpg；`generate` 里靠 state/fingerprint 复用或写到 cache 兜底） | 先 `TaskPreviewGap` 预检：已存在 → 只记「预览图已存在，跳过生成」不排队 | 任务要求「已有 preview 不重复排队」；省一次 ffmpeg/状态写 |
| scrape 成功但找不到本地视频 | 仍 queue，后台生成失败（只在服务日志里） | `log_tail` 追加「预览图未生成：未找到本地视频文件」，不排队 | 与 Go 既有 `queueGapPreview` 文案/行为一致，任务日志可查 |
| 排队失败/已在该影片生成中 | 仅失败时 `logging.exception`，不写 log_tail；已在跑时 `queue` 返回 False 且不记日志 | 追加「影片预览图已在生成中，未重复排队」/ recover 兜底「影片预览图排队失败，已保留刮削结果」 | 可观测；不改任务状态（与 PY 相同） |
| `state=new && preview_missing` 的 gap plan / smart scan / 定时刮削 | 只建 scrape 子任务，gaps 不含「预览」 | 同时建 paired preview 子任务；`gaps` 含「预览」、`actions` 含「本地生成预览（不联网）」 | 业主诉求：预览不依赖刮削、并行；缺口计数与创建任务数自洽 |
| `state=copy` / `state=repair` 且 `preview_missing`（**返工 §7 起**） | 只建 copy / artwork_repair 子任务，预览靠成功后 `_queue_gap_preview` | 同时建 paired preview 子任务（`parallel_preview_of` 指向 copy/repair 子任务） | 业主截图：copy 失败（Jav321 解析失败）导致预览永不生成；预览是本地抽帧，不应依赖文案/补图结果 |
| 智能扫描「已创建 N 个处理任务」「discovered_files」「跳过 N 个已在队列中的影片」 | 1 部新片 = 1 个任务 / 1 个文件 / 1 部跳过 | 1 部新片（缺预览）= **2 个任务**（scrape+preview），`discovered_files` 仍 1，跳过仍按 1 部计 | 反映真实创建的任务数，同时不把文件数/影片数翻倍 |
| 自动刮削定时运行记录 `count` / `message` | 1 部新片 = count 1 /「已创建 1 个任务」 | count 2 /「已创建 2 个任务」（scrape+preview，都带 `source=schedule`、`schedule_id`） | 同上；run 的 `counts.total/queued` 也按真实任务数 |
| 预览生成并发键 | `_active[task_id]`（按任务 id）+ `_task_locks[task_id]` | 在 `previewActive[task_id]` 之外新增**按视频文件**的 single-flight（`previewFilms`） | paired preview 子任务与 scrape 自动排队是两个任务 id，必须跨 id 去重 |
| 合并修复（copy/repair 多缺口） | 1 个 copy/repair 子任务 + 成功后 `_queue_gap_preview` | 不变（仍 1 个修复任务，`gaps` 含「预览」） | 保持「不同影片/多缺口聚合成 1 个修复任务」 |
| 被跳过的计数 | `len(skipped)`（子任务数） | 按**去重影片**计（`skippedFilmCount`） | paired 子任务会让 `len(skipped)`=2 而影片只有 1 部，文案是「跳过 N 个已在队列中的影片」 |

**未同步 PY**：`javsp_web/tasks.py` 的 gap plan / smart scan 仍只建单个子任务（PY 路径的 scrape 成功自动排队本身已有）。若以后仍要跑 Python 半的 gap plan 并期望并行预览，需要把同一对子任务逻辑补到 PY（本次按任务范围只改 Go 半）。

## 5. 测试

新增 15 个 Go 测试函数：

- `go/internal/artwork/preview_scrape_queue_test.go`（5）：scrape 自动排队的日志/去重/缺视频、paired 影片 single-flight 双向互斥、handler 加入并复用、忙超时错误、失败后释放锁。
- `go/internal/wire/app_preview_hook_test.go`（4）：`onTaskFinish` succeeded scrape → 入队日志且 status/error/progress 不变（后台失败不泄漏）；
  已有 preview 只记跳过；failed/cancelled/copy/preview/gap 任务完全不受影响；缺视频只记一行。
- `go/internal/taskscan/gap_test.go`（3 新 + 1 改）：已有 preview 只建 scrape；二次 plan 幂等（created=0，按影片 skipped_active=1）；paired 子任务 `parallel_preview_of`/`task_concurrency=2`/同批；
  原 `TestCreateGapPlanAndRunNewMovie` 更新为 2 缺口/2 子任务（含 paired preview 字段断言）。
- `go/internal/taskscan/taskhandlers_test.go`（1）：gap plan 新片 → 两个子任务同时 queued，preview 子任务独立生成 preview.jpg（scrape 仍 queued），随后 scrape 成功自动排队只记「预览图已存在，跳过生成」。
- `go/internal/tasks/prepare_test.go`（1 新 + 1 改）：skip_scraped 智能扫描为新片准备 scrape+paired preview；PlanOnly 只读不建子任务。
- `go/internal/tasks/queue_test.go`（1）：Manager batch 槽位允许 paired preview 与 scrape 同时在跑，`task_concurrency=1` 的普通 preview 仍被挡。

顺带修正的既有断言（行为确有变化）：`gap_test.go`（新片 2 子任务）、`scan_test.go`（新片 2 任务/`discovered_files` 仍 1）、`schedules_test.go`（定时新片 2 任务）、`prepare_test.go`（prepared 4→5）。

验证输出（本机，`go1.22.12 windows/amd64`）：

```
go test ./... -count=1 -v | grep -c '^--- PASS'   => 941
go test ./...                                      => all ok（无 FAIL）
go vet ./...                                       => 无输出
GOOS=linux GOARCH=amd64 go build ./... && go vet ./... => LINUX_OK
```

## 6. 风险与未做

- **`-race` 未跑**：本机没有 gcc（`CGO_ENABLED=1 go test -race` 不可用）。涉并发的新代码只有 `previewFilms`（全部在既有 `previewMu` 下）与 `filterActiveChildren`（纯本地 map），请协调者在有 cgo 的环境/CI 补跑一次 `-race ./internal/artwork/ ./internal/taskscan/ ./internal/tasks/ ./internal/wire/`。
- **`task_concurrency = 并发+1` 是批槽位语义的唯一“技巧”**：Manager 读的是**待取任务自身**的 `task_concurrency`，paired preview 因此最多让同批总并发 = preset+1（=1 个额外 preview 槽）；若以后 Manager 批槽位改成读 batch 级配置，需要同步调整此处。
- **NAS 8092 复验未做**（由协调者执行）：无 NFO 新片跑 gap plan → 应看到 scrape+preview 两个子任务、preview 不等刮削即生成 preview.jpg、刮削成功后 task 日志出现预览行（「已加入后台生成队列」/「已存在，跳过生成」/「已在生成中，未重复排队」三者之一）。
## 7. 返工（业主截图 FC2-PPV-2526023：state=copy 缺文案+缺预览，copy 失败 → 预览一直「尚未生成预览」）

**根因**：第一轮只在 `state=new` 建 paired preview 子任务；`state=copy` / `state=repair` 仍只建 copy / artwork_repair 子任务，
其预览依赖成功后 `queueGapPreview` 排队 → copy（Jav321 页面无法解析）或补图失败时预览永远不生成。

**修复（同 207 精神：预览是本地 ffmpeg 抽帧，不依赖文案/补图结果）**：

- `go/internal/taskscan/gap.go` `childTasksForDecision`：新增局部 `pairPreview(primary)`，`preview_missing=true` 时对
  `new` / `copy` / `repair` 三种状态都追加 paired preview 子任务（`parallel_preview_of = primary.ID()`、
  `task_concurrency = 并发+1`、同 `batch_id`、`preview_gap=true`、`preview_reason` 用影片的 preview_reason）；
  `state=preview` 仍只建 preview 子任务；`copy`/`repair` 主任务保留 `preview_gap=true` 作为 paired 子任务失败时的兜底。
- `go/internal/tasks/prepare.go` `PrepareTasks`（`SkipScraped` 分支，**同时服务 skip_scraped 智能扫描与 auto-scrape 定时任务**）：
  `new` / `copy` / `repair` 三种状态的 `preview_missing=true` 都在主任务之后追加 `newParallelPreviewTask`；`PlanOnly` 早退不建任何子任务。
- 无需改 `filterActiveChildren`：配对豁免按 `parallel_preview_of == 占位任务 id` 判定，对 copy/repair 同样生效（配对子任务与主任务同 `batch_id` 且可同时被 Manager 取走）。
- 幂等沿用第一轮三层：paired 子任务先跑完 → copy/补图成功后 `queueGapPreview` 的 `TaskPreviewGap` 预检 → 只记「预览图已存在，跳过生成」；
  反之主任务先成功排队（后台生成中）→ paired preview handler 进 `GenerateTaskPreview` 加入同一影片的 single-flight，等对方产出后 `Reused=true`；
  copy/补图失败 → `queueGapPreview` 因 `status != succeeded` 直接返回，不排队、不删已有 preview。
- gaps/计数：`state=copy` + 缺文案 + 缺预览 = `gaps ['简介','预览']`（2）→ `created_tasks 2`（copy + paired preview），
  message「发现 2 项缺口；直接创建 2 个修复子任务」；`state=repair` + 缺海报 + 缺预览 = `gaps ['海报','预览']`（2）→ 2 个子任务；
  `repair` 且 `copy_needed` 时仍把文案合并进 repair 子任务（多缺口聚合 1 个修复任务，原规则不变）。

**与 PY 行为差异（新增）**：Python `_child_tasks_for_decision` 在 `copy`/`repair` 仍只建 1 个子任务（预览靠成功后 `_queue_gap_preview`）；
Go 现在为 `copy`/`repair` + `preview_missing` 额外建 paired preview 子任务（gap plan、智能扫描、定时刮削三处一致）。
副作用：`copy/repair` 的缺口数本就含「预览」（`SmartPlanFields`），第一轮以前是「2 缺口 1 子任务」，现在是「2 缺口 2 子任务」，文案与计数自洽。

**返工新增 6 个 Go 测试**：

- `taskscan/gap_test.go`（2）：`TestGapPlanCopyStateGetsParallelPreviewChild`（state=copy + 缺预览 → copy + paired preview，2 缺口=2 子任务，
  paired 子任务 `parallel_preview_of`/`task_concurrency=2`/同批，二次 plan created=0 且 skipped_active=1 按影片计）；
  `TestGapPlanRepairStateGetsParallelPreviewChild`（state=repair + 缺海报 + 缺预览 → artwork_repair + paired preview，gaps `[海报, 预览]`）。
- `taskscan/taskhandlers_test.go`（1）：`TestGapPlanCopyFailureDoesNotBlockParallelPreview` —— FC2 形状：paired preview 子任务在 copy 仍 queued 时
  生成 preview.jpg；copy 子任务用失败 sidecar（Jav321 `parse_error`）跑成 failed 且日志无预览行、preview 子任务仍 succeeded、preview.jpg 字节不变；
  之后同片 copy 成功 → 末行「预览图已存在，跳过生成」且 preview.jpg 字节不变（不重复生成）。
- `tasks/prepare_test.go`（1）：`TestPrepareTasksSkipScrapedCopyAndRepairGetPairedPreviewChild` —— 共享的 smart-scan/定时任务子任务构建：
  copy 片与 repair 片都得到 paired preview 子任务（同 batch、`task_concurrency=2`、主任务=1、log/reason 文案），`PlanOnly` 只读且 decisions 的 gaps 含「预览」。
- `taskscan/scan_test.go`（1）：`TestRunScanCopyStateCreatesParallelPreviewChild`（skip_scraped 扫描：created_tasks 2、discovered_files 1、
  message「…；补简介 1」、gap_counts `{简介:1, 预览:1}`、copy+paired preview 同扫描 batch）。
- `taskscan/schedules_test.go`（1）：`TestAutoScrapeScheduleCopyStateCreatesParallelPreview`（定时任务手动运行：count 2/「已创建 2 个任务」，
  copy 与 paired preview 均带 `source=schedule`、`schedule_id`，paired preview 指向 copy id）。
- `artwork/preview_scrape_queue_test.go`（顺手稳定化）：`TestAcquirePreviewFilmReleasedOnFailure` 改用 `probeFail` 让后台生成快速失败
  （原 blackAll 需抽 27 帧 × 重试，全量并发跑时接近 5s 超时），waitFor 放宽到 30s。

**验证（返工后）**：

```
go vet ./...                                    => 无输出
go test ./... -count=1                          => all ok（无 FAIL；3m41s）
go test ./internal/taskscan/ ./internal/tasks/ -count=1 -v => 159 PASS（含新增）
GOOS=linux GOARCH=amd64 go build ./... && go vet ./... => LINUX_OK
```

**仍待协调者**：NAS 8092 复验 FC2 形状影片（state=copy/repair 缺预览）：gap plan 应见 copy/补图 + 「补预览」两个子任务，预览不等文案/补图即生成 preview.jpg；
copy 失败时预览仍生成；copy 成功后日志为「预览图已存在，跳过生成」；`-race` 仍受本机无 gcc 限制未跑。
