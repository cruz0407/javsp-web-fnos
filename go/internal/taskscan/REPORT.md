# 阶段A·B1（item 189）交付报告：刮削触发 / 智能计划 / 批重试 / 自动刮削 / 刮削状态 / 应用更新

> 历史记录：[295](../../../docs/reports/295-inapp-update.md) 已删除应用更新相关实现、测试、依赖参数、四条路由和定时检查。下文的旧接口和接线示例不适用于现版。

- 分支：`cruz0407/189-b1`（基线 `cruz0407/189-go-dev@0274f36b`，含 A1-A5），交付候选不合 main/dev。
- 唯一改动：新增 `go/internal/taskscan/`（实现 + 测试 + `testdata/plan_golden.json`）。**未改** `wire` / `main.go` / `contracts` / `httpsrv` / `tasks` / `fnos` / `sidecar` 任何文件；`go.mod` / `go.sum` 无变化（无新增依赖）。
- 工具链：Go 1.22.12（windows/amd64 本机）+ `GOOS=linux CGO_ENABLED=0` 交叉编译；Python 3.12.10 用于生成 golden（本机已装 fastapi/pydantic/croniter/pyyaml）。

---

## 1. 交付范围与入口 API

包 `javsp-go/internal/taskscan`，唯一对外入口：

```go
svc := taskscan.RegisterRoutes(outerMux, taskscan.Deps{
    DataDir: opts.DataDir, VendorDir: opts.VendorDir,
    Version: opts.Version, ReleaseLabel: opts.ReleaseLabel,
    Data: app.Data, Tasks: app.Tasks, Manager: app.Manager,
    Guard: func(method, path string, next http.Handler) http.Handler {
        return app.guard(method, path, next)
    },
    // 可选：ReservedIDs / ValidateConfig / Media / BaseRoot / ...（测试 seam 与集成钩子）
})
// 调度器：把 A5 里 updater=nil 与 a.autoScrapeTick 替换为：
//   scheduler.AddDefaultJobs(..., svc.UpdaterTick, ...)
//   scheduler.Add(tasks.ScheduledJob{Name: "auto-scrape-schedules", Interval: tasks.AutoScrapeInterval, Tick: svc.AutoScrapeTick})
// App.Close 里追加 svc.Close()（释放惰性打开的 media_index.db）。
```

- `RegisterRoutes(mux, deps)` 返回 `*Service`；若 `Deps.Manager != nil` 同时 `Manager.RegisterHandler("scan", svc.runScan)`、`("gap", svc.runGapPlan)`（也可显式 `svc.RegisterHandlers(manager)`，重复注册幂等）。
- `Deps.Guard` 为空时路由不加鉴权（仅包内测试）；协调者必须传 `wire.App.guard`。`routes_test.go:TestRoutesMatchFrozenTable` 把 15 条路由的 method+pattern+Auth 级别与 `httpsrv.Routes()` 冻结表逐一锁定（`POST /api/tasks/retry-batch`=op，其余 schedules/update-check/apply/settings=admin，tasks/plan/scrape-status/update=user），`TestRegisterRoutesHonoursGuard` 断言 Guard 收到的是冻结 pattern（含 `{schedule_id}` 占位符）。`TestRouteTableHasNoUnregisteredB1Stubs` 断言 15 条全部命中实现、无一条落入 501 stub。

### 1.1 已实现路由（补齐 wire REPORT §4.2 的 16 条 stub，含 1 条方法纠偏）

| 方法 | 路径（冻结表） | Auth | 处理器 | 语义来源 |
|---|---|---|---|---|
| POST | `/api/tasks` | user | `handleStartTask` → `submitScan` | `server.start_task` + `task_scans.submit_scan` |
| POST | `/api/tasks/plan` | user | `handlePlanTask` → `createGapPlan` | `server.plan_task` + `tasks.create_gap_plan` |
| POST | `/api/tasks/retry-batch` | op | `handleRetryBatch` → `retryBatch` | `server.retry_failed_tasks` + `task_actions.retry_batch` |
| POST | `/api/scrape-status` | user | `handleScrapeStatus` → `scrapeStatusInspect` | `scrape_status_api.scrape_status_check` + `scrape_status.inspect` |
| GET/POST | `/api/auto-scrape-schedules` | admin | 列表 / 创建 | `server.get/create_auto_scrape_schedule` |
| PUT/DELETE | `/api/auto-scrape-schedules/{schedule_id}` | admin | 更新 / 删除 | 同上 |
| POST | `/api/auto-scrape-schedules/{schedule_id}/run` | admin | 手动运行（202） | `server.run_auto_scrape_schedule_now` + `_run_auto_scrape_schedule` |
| DELETE | `/api/auto-scrape-schedules/{schedule_id}/runs/{run_id}` | admin | 删除运行记录 | `server.delete_auto_scrape_run` |
| GET | `/api/download-auto-scrape-runs` | admin | 下载自动刮削历史 + `run_counts` | `server.download_auto_scrape_runs` |
| GET | `/api/update` | user | `updateStatus(true)` | `updater.status` |
| POST | `/api/update/check` | admin | `checkUpdate(force=true)` | `updater.check` |
| POST | `/api/update/apply` | admin | `applyUpdate(false)`，`UpdateError`→409 | `updater.apply` |
| PUT | `/api/update/settings` | admin | 保存设置 + 体验版切换触发 activate | `server.update_settings` + `updater.apply` |

> 任务书写的是 “GET /api/scrape-status”；冻结路由表（`httpsrv/routes_table.go:174`）与 Python（`scrape_status_api.py` `@router.post`）均为 **POST**，按冻结表实现为 POST。若要同时兼容 GET 需协调者改表（不在 B1 范围）。

### 1.2 调度器 tick（真正建任务 / 检查更新）

- `Service.AutoScrapeTick(ctx)`：复用 A2 `tasks.AutoScrapeScheduler.RunOnce`（10s `tasks.AutoScrapeInterval`；按本地时区分钟键 claim，`enabled` + `CronMatch` 命中才跑）。`CreateTasks` 回调 = `PrepareTasks(skip_scraped=true, source="schedule", schedule_id=<schedule_id>)` → `filter_active_children` → 丢弃 skipped 的 config → `Upsert` → `Manager.Enqueue`。替代 A5 `wire.autoScrapeTick`（原来只 `ListAutoScrapeSchedules`，不建任务）。
- `Service.UpdaterTick(ctx)`：`tasks.UpdaterInterval`（60s；A2 已带 `InitialDelay=60s`）。`check_enabled` + 非 busy 才检查；缓存/通道/版本不匹配或超 `check_interval_hours*3600` 才 `check(false)`；`auto_update` + 有可用版本 + 无 error + `app_update.enabled()` + 无活动任务 → `apply(automatic=true)`。

---

## 2. Parity 对齐（与 Python 逐项）

### 2.1 状态机与整批预检（review_guard）

- `submit_scan`：路径校验（`请选择目录或视频文件`）→ `abspath(expanduser(strip))` 去重 → 12 位 hex 任务 id → `扫描：N 个所选文件` / `扫描：<目录名>`；任务字段集/顺序语义与 `task_scans.py:25-46` 一致（`task_type=scan`、`batch_id=id`、`task_concurrency=1`、`size_bytes=0`、`skip_scraped`、`review_guard`、`retry_of`、`scan{discovered_files,created_tasks,message}`、`log_tail`、可选 `backfill`）。同 scope 活动 scan（`task_actions.scope_key`：分 P 词法识别 + files/path 归一）复用并返回 `reused=True`、`stopping=status=='cancelled'`，不重复落库/入队。
- `run_scan`（`Manager` "scan" handler）：进入即 `queued→running`（`started_at`、`正在读取输入路径；网络挂载盘可能需要较长时间`），随后按 Python 首个 progress 消息更新为 `正在检查输入路径`；`PrepareTasks` 带 `BatchID=scan id`、`ReviewGuard = task.review_guard && !skip_scraped && !backfill`（=整批预检：`GuardGroups` 在任何子任务/config/索引之前否决，中文否决文案由 A2 锁定）；`OnDecision` 累计 `incremental_counts`（首遇顺序）/`decisions`（≤200，字段 path,name,state,label,reason,files,availability,subtitles,gaps,actions,readonly,preview_missing,manual_plot）/`decisions_total`/`gap_counts`/`availability_counts`（8 字段 × present/missing/unknown，全字段补零）；提交前二次取消检查 → `filter_active_children`（重叠路径跳过并丢弃 config）→ 成功消息 `扫描完成，已创建 N 个处理任务（分 P 已合并），跳过 M 个已在队列中的影片；<标签 计数…>`；`AllScrapedError` → 成功 + `created_tasks=0` + 原文消息（**仅** `*tasks.AllScrapedError`，与 Python `except AllScrapedError` 一致）；普通 `NoScrapeTasksError`/其它 → 失败 `扫描失败：…`（`status=failed`、`error`、`scan.message`、日志追加）；取消（`Manager.Cancel` 已落 `cancelled`）→ 不重建子任务、不覆盖状态、丢弃未提交 config；`upsert_many([...children, scan])` 后逐子 `Enqueue`。
- `create_gap_plan` / `run_gap_plan`（"gap" handler）：同 scope 活动 `gap`（`gap_plan != None` 且 queued/running）复用 `reused=True`；首次 `gap_plan` 初始字段/文案与 `tasks.py:1893-1905` 一致（`phase=queued`、`已排队，等待后台只读检查本地资料`、`log_tail=["智能计划已排队：<dir>"]`、`preset_name` 取预设名）。运行：`planning`（`正在只读检查本地资料，不会联网` + `开始只读检查本地 NFO、标题/简介、海报、横图、剧照与预览`）→ `PrepareTasks(SkipScraped, PlanOnly, ReviewGuard=false)` 只读分类（不写索引/config/任务）→ `creating` → 按 decision 建子任务（`new` 走 `tasks.CreateTask` 且**不**带 `incremental_check`；`copy`/`preview`/`repair` 在包内按 A2 同字段镜像构造，`repair` 含 `copy_needed` 合并 `copy_gap`）→ `filter_active_children` → `gap_batch`（`total_films/gap_total/gap_counts/created_tasks/skipped_complete/skipped_attention/skipped_active/failed/failures≤50/message`，文案逐字：`本地缺口计划完成：检查 N 部，发现 M 项缺口；直接创建 K 个修复子任务，跳过完整片 S 部。` + `另有 A 部需人工检查，未创建任务。` / `跳过 B 个正在处理的影片。` / ` C 项无法创建任务。`）→ `gap_plan.phase=done` + 计数/失败/消息 + 日志（含 `已创建子任务：名（id）…`）→ `UpsertMany([...kept, task])` 后入队。失败：`_fail_gap_plan` 等价（`智能计划失败：<err>`、`phase=done`、日志追加、CleanLogLines/Tail 5000）；取消：已被 `Manager.Cancel` 落状态，直接返回且丢弃子 config。
- `retry_batch`：请求校验 `ids` 1..50（422）；随 `queueMu`（等价 `_queue_condition` 可重入：内部走 `submitScanLocked`/`createGapPlanLocked`）按 Python 逐条判定顺序与中文原因：`记录不存在`→`媒体库记录不可重试`→`任务不再处于失败或停止状态`→`正在补图或搜索封面`→`历史记录缺少输入路径`→`原预设已删除，请单条重试并选择可用预设`；随后 `任务正在停止，请等待进程退出`（reserved ids 钩子）→ previous queued/running `已提交重试，请等待扫描完成`→ previous succeeded 时查 `batch_id` 子任务（`LIMIT 51`）：>50 `该批次较大，请直接在失败列表勾选影片任务，分批重试`，有失败/停止子任务则把它们回填 `pending` 并记 `上次扫描已完成，改为处理其中 N 条失败/停止影片任务`（带 `name`），否则 `重试影片仍在处理或已完成，没有需要再次重试的失败影片`；`gap` 且带 `gap_plan` → 重新 `create_gap_plan`（复用则 `相同范围已有运行中的智能计划，未重复创建：<id>`，无 name 键）；`copy/preview/artwork_repair` → 克隆任务（去 `log_tail/log_entries/progress/started_at/finished_at/error/retry_task_id/retry_of`，新 12 hex id、`status=queued`、`created_at`、`retry_of=原id`、`log_tail=[重试<type>任务：<name|file_name|id>]`，回写 `original.retry_task_id`、持久化+入队）；其余 → `submit_scan(input_directory, preset_id|'default', input_files, skip_scraped=(type=='artwork_repair'), retry_of=id, review_guard=bool(original.review_guard))`（`ValueError/OSError` 等价→ skipped `{'id','reason'}`；reused→`相同范围已有活动扫描，未重复提交：<id>`；成功回写 `retry_task_id`）。上限：`len(visited)>=200 || len(accepted)>=50` → `单次最多提交 50 条，请在失败列表分批重试`。响应 `{tasks, count, scan:true, skipped}`，`skipped` 项键序 `id,name,reason`（无 name 的形态不带 name 键；无原记录时 `name:null`）。

### 2.2 自动刮削规则 + 下载自动刮削历史

- CRUD 校验顺序与文案：Pydantic 表面校验（`name≤80`、`enabled` lax bool、`cron` 1..160、`input_directory` 1..2048、`preset_id≤128`，缺字段/类型错/显式 null→422 `请求内容格式无效`）→ `Cron 表达式无效，请使用标准五段格式，例如：0 2 * * *`（`tasks.ValidateAutoScrapeCron`）→ `自动刮削目录不存在或不是文件夹` → `指定的刮削预设不存在`（`presets.json` 缺失时按 `ensure_seed_data` 语义先由 vendor config 种子化）；404 `自动刮削规则不存在` / `运行记录不存在`。创建/更新默认名 `Path(input_directory).name or "自动刮削规则"`；创建写入 `id(12hex)/name/enabled/cron/input_directory/preset_id/created_at/updated_at/last_run_key/last_run_at/last_result="尚未执行"/runs=[]`。
- 列表/创建/更新响应：`{**schedule, runs: run_counts(runs), next_run_at: croniter-next(isoformat(timespec='minutes'))}`（`runs` 保持原位置、`next_run_at` 追加；`runs` 每项补 `counts{total,succeeded,failed,running,queued}`，cancelled 记 failed；`next_run_at` 用 `tasks.CronNextISO`，与 croniter golden 对齐）。
- 手动运行（202）：`run_key="manual-"+32hex`；内部复用 A2 `AutoScrapeScheduler.RunSchedule`（活动 schedule 任务→`SkipAutoScrapeScheduleRun("上一次定时刮削尚未完成，已跳过本次运行")`，claim→`createTasks`→`RecordAutoScrapeScheduleResult("已创建 N 个任务", ids)`；`NoScrapeTasksError/AllScrapedError`→`RecordAutoScrapeScheduleEmpty("未发现符合条件的影片，已跳过本次运行")`；其它 `PrepareTasks` 错误包成 `*tasks.ValueError` → 记录 `执行失败：…` 且 HTTP 400）。响应 `{schedule_id, run_id, count, task_ids, skipped, message}`，`skipped = count==0 且 message==跳过文案`。
- `GET /api/download-auto-scrape-runs`：`data/auto-scrape-history.json` 用 `pyjson.ParseJSON` 保序读取（dict 值按插入序），`{**entry, "id": str(entry.id or run_key)}`（已有 id 原位替换），按 `str(created_at or "")` 降序（稳定），再 `run_counts`（statuses 取自 `tasks.db`，缺失 id 不计状态但计入 total）。文件缺失/坏 JSON → `[]`。

### 2.3 刮削状态（POST /api/scrape-status）

- 校验：body 非对象→422；`请先选择要检查的路径`（400）；`input_files` 必须 list、1..10000、逐项非空 str 且无 `\0`，否则 `所选文件清单无效。`（400）；`preset_id` 真值且非 str/超 128 → `检查失败：预设标识无效`（400）；`preset_id` 存在时走 `LoadPresetConfigDataWithOptions`（`Validate` 可注入），不存在回退 `default`（同 `get_preset(p) or get_preset('default')`）。
- `scrape_status.inspect` 镜像：目录 `rglob` 视频（排除 `.javsp-txn-/javsp-backup-`，按 `str.lower` 排序）/单文件/显式清单（内部路径/非视频/不存在→`检查失败：所选文件不存在或不是支持的视频文件，请重新选择。`）；`Inspector.Classify(learn=true)` 逐项；输出 `{path,is_dir,error,total,scraped,unscraped,items,counts(首遇顺序),algorithm:"smart-incremental-v1"}`；`路径不存在`/`不是视频文件`/`无法读取目录：…` 走 200 + `error` 字段（与 Python 同）。

### 2.4 应用更新（updater.py + app_update.py）

- 状态文件：`data/update-settings.json`（写入键序 `check_enabled,auto_update,experience_program,check_interval_hours,last_check_at,last_result`，等价 `storage.get/save_update_settings`，含 `auto_update` 强制 `check_enabled=true`）、`data/updates/{check,job,app-current}.json`（`updates/` 0700；JSON 保序/pretty 无尾换行）。`current_version` = `trim v/V (JAVSP_WEB_RELEASE_LABEL or __version__)`；`channel` = `experience_program ? bata : stable`；`capability` 三态文案与 `app_supervisor.BASE_ROOT`（默认 `/app`）`Dockerfile` 存在判定一致。
- `check`：60s 缓存（channel+current 一致）、`registry_target` 全流程（Docker Hub token → manifest index/list 按 `linux/<arch>` 选层（无匹配→`该版本尚未发布适合当前 CPU 架构的 Docker 镜像`）→ digest 校验 `更新源未返回有效镜像摘要` → config blob env 解析 `JAVSP_WEB_RELEASE_LABEL/COMMIT` → 缺版本 `更新镜像缺少版本标识，已停止自动安装`）；bata 校验 `bata\.\d{14}`（`体验版镜像的版本信息不完整，请稍后重试或手动更新镜像`）、stable 校验 semver（`正式版镜像的版本标识无效`）；`switching_channel = current.startswith('bata.') != (channel=='bata')`；可用性 = 切通道 True / bata 字符串比较 / stable 三段版本比较；结果键序 `channel,current,checked_at,checked_epoch,available,error[,target,image,image_id,tag,commit][,switching_channel]` 与 Python 插入顺序一致；非 `UpdateError` 统一 `无法连接更新源，请检查服务器网络后重试`。
- `status`：`{settings, result(通道/版本不匹配时清空), job, current, channel[, capability]}`。
- `apply`：顺序 `已有更新正在执行` → 自动 `自动更新已关闭` → 活动任务 `当前还有刮削、排队或图片任务，请等待任务结束后更新` → capability 原因 → `check(force=True)`（error 上抛）→ `available=False` 返回 `{status:"current", **info}` → 自动重试暂停 `该镜像上次更新失败，已暂停自动重试；请检查后手动重试` → 写 `job`（`id(32hex),mode=app,status=scheduled,message=应用更新已排队,image,target,channel,automatic,started_at`）→ 后台 `app_update.schedule`：`downloading(正在下载并校验更新文件)` → `stage`（GitHub commit/tree 枚举 + `allowed()` 白名单 `Dockerfile|requirements.txt|javsp_web/*|scripts/*|vendor/JavSP/*` + zipball 下载（100MB 上限 `更新文件超过大小限制`）→ `extract_verified`（路径穿越 `更新文件中存在不安全路径`、重复/未在 tree/符号链接 `更新文件与 Git 提交不符`、解压 200MB `更新文件解压大小超过限制`、Git blob id 校验 `更新文件校验失败：<name>`、必需集 `更新文件缺少必需内容`）→ Dockerfile/requirements.txt 与基础镜像逐字节比较 `新版本修改了镜像或依赖；请手动更新 Docker 镜像` → rename 到 `updates/apps/<label>`（已存在则仅 `root_for` 校验：`更新文件不完整`/`更新文件需要新的 Docker 镜像或依赖，请手动更新镜像`/`更新版本标识无效`））→ 写 `app-current.json`（`current,commit,previous,previous_commit,pending=true,base_image{label,commit,files_sha256}`，`base_image` 兼容 `JAVSP_WEB_BASE_*`）→ `restarting(更新文件已就绪，正在重新启动服务)` → 2s → `Exit(75)`；失败：已切换则回滚 `app-current.json`，`job.status=failed, message=应用更新失败：…, error=…`。
- `PUT /api/update/settings`：`switching = body.experience_program != (channel=='bata')`（保存前判定）→ 保存 → `status()` → 若切换则 `activation=apply()`（`UpdateError` → `activation_error`）→ `response.update(status())`。`UpdateSettingsBody` 校验（`check_interval_hours` 1..168 整数，lax int 接受 `True→1`、`"24"`、`24.0`，拒绝小数/区间外/显式 null → 422）。

---

## 3. 测试（57 个测试函数，Python golden 锁定）

`go test -count=1 ./internal/taskscan/` 全绿；`testdata/plan_golden.json` 由 CPython 3.12.10 实跑 `javsp_web` 生成（`scope_key` 10 例、`validate_identifier` 8 例、`_copy_code_for` 4 例、`git_blob_sha` 3 例、`_plan_items/_plan_summary/_gap_batch_payload` 4 组、croniter next 3 例），Go 侧逐项比对（`scope` 用 `tasks.PathKey` 消除 Windows/Linux normcase 差异并锁定 files/path 类别；plan 结构按 JSON 深比较）：

| 文件 | 覆盖 |
|---|---|
| `scan_test.go` | golden（scope/identifier/copy-code/git blob/plan helpers/cron next）；`POST /api/tasks` 任务字段/reused/stopping/manifest 名/`input_files` 去重；Pydantic 422 与 `请选择目录或视频文件` 400；backfill 校验（title/目录/番号/额外键/封面域）+ 400 文案 + `skip_scraped` 强制 false + `资料回填不适用智能计划`；`runScan` 新建子任务（`incremental_check`、config 落盘、`preset_name=默认配置`、`scan` 计数/decisions/availability_counts/中文消息、子任务入队）；`AllScrapedError`→成功 0 子任务；空目录→失败 `扫描失败：…`；取消→无子任务；backfill 子任务带 `backfill` |
| `gap_test.go` | `POST /api/tasks/plan` 响应与 `gap` 任务全字段（含 `preset_name`、`gap_plan` 初始）；同 scope 复用；`runGapPlan` new 子任务（无 `incremental_check`、`gap_batch`/`gap_plan`/日志/入队）；preview 子任务（`gaps=["简介","预览"]`、`补预览：`、日志前缀）；complete 跳过（`跳过完整片 1 部`、0 子任务）；空目录失败 `智能计划失败：…`；取消保留 `已取消，未创建修复子任务`；入口校验 |
| `retry_test.go` | 422 校验（空/非 str/51 条）；6 类跳过原因与 `name:null`；失败 scrape → 新 scan + `retry_of` + 回写 `retry_task_id` + 二次跳过 `已提交重试…`；copy 克隆（字段保留/剔除/日志/回写/入队）；gap 重试建新计划；previous succeeded 失败子任务回填（含同 scope 去重复用）；无可重试子任务跳过；50 条上限（直接调用）与 HTTP 50 上限；ReservedIDs 钩子（`任务正在停止…` + cancelled scan 复用 `stopping=true`）；`filter_active_children`（`跳过 1 个已在队列中的影片`） |
| `schedules_test.go` | CRUD 全流程（创建默认名/`runs=[]`/`next_run_at` 形态、列表、更新保留 `created_at`/`last_result`、404 文案、删除幂等 404）；9 组校验（cron 两态/目录/预设/缺字段/空 cron/缺目录/bad bool/超长 name）；手动 run（202、`run_id=manual-<32hex>`、子任务 `source=schedule`/`schedule_id`、入队、列表 `runs[0].counts`、二次 run 跳过文案、删除运行记录不影响任务）；空目录 run（`未发现符合条件的影片…`、空运行不入历史）；`AutoScrapeTick`（`* * * * *` 命中、`0 0 1 1 *` 不命中、同分钟二次 tick 不重复建任务）；`download-auto-scrape-runs`（排序/缺 id 回退/cancelled 记 failed/空与坏文件） |
| `scrape_status_test.go` | 目录/清单/单文件与 complete 前后 `scraped/unscraped/counts/items`；preset 生效；全部 400 文案（空白 path、非法清单 5 形态、非视频/缺失选择、坏 preset 类型）；不存在目录 `路径不存在`、文本文件 `不是视频文件` |
| `updater_test.go` | 默认 status/capability 文案（OS 感知 `/.dockerenv`）；设置持久化键序、`auto_update` 强制 `check_enabled`、5 组 422、通道切换触发 activation（无 supervisor→`activation_error`）；check 可用/缓存命中不触网/强制触网/status 透出；6 类 check 错误文案（网络/稳定版错标/体验版错标/切通道/tag=bata/缺版本）；manifest list 架构匹配/不匹配/坏摘要；apply 守卫（capability 409/`已有更新正在执行`/活动任务/自动关闭）；`status=current`；**端到端假上游**：apply→stage（GitHub tree/zipball 校验）→`app-current.json`/`base_image`/目标目录字节/`README.md` 被白名单跳过/重启码 75/二次 apply 409；自动重试暂停；stage 8 类错误（版本提交非法、sha 不匹配、内容篡改、缺必需文件、Dockerfile 变更、路径穿越、符号链接）；已存在目标校验（不触网）；`UpdaterTick`（关闭跳过/到期检查/缓存复用/活动任务等待/自动应用含退出码）；check 错误端到端 409；空 body 422 |
| `routes_test.go` | 15 条路由与 `httpsrv.Routes()` 冻结表 method+pattern+Auth 对齐；Guard 包装与 pattern 传递；全部路由不落 501 stub |

---

## 4. 组合验证输出

环境：`go1.22.12 windows/amd64`，`cd go`。

```
$ go test -count=1 ./...
ok  	javsp-go/internal/contracts/pyjson	0.046s
ok  	javsp-go/internal/discovery	0.567s
ok  	javsp-go/internal/fnos	18.629s
ok  	javsp-go/internal/httpsrv	3.205s
ok  	javsp-go/internal/imaging	0.483s
ok  	javsp-go/internal/sidecar	1.576s
ok  	javsp-go/internal/tasks	6.957s
ok  	javsp-go/internal/taskscan	6.850s
ok  	javsp-go/internal/wire	2.749s

$ go vet ./...
（无输出）

$ GOOS=linux CGO_ENABLED=0 go build ./...
（无输出，exit 0）

$ go build ./...
（无输出，exit 0）

$ gofmt -l internal/taskscan/
（无输出）

$ go mod tidy
（go.mod / go.sum 无变化；已还原工作区换行）
```

`go test -race` 未跑（本机 Go `-race` 需 CGO，Windows 无 gcc）；并发路径（`queueMu`/`updateMu`/`checkMu`/A2 scheduler 互斥）在设计上无嵌套反向加锁（见 §5 死锁说明）。

---

## 5. 设计要点 / 陷阱记录

- **可重入锁**：Python `_queue_condition` 是 `RLock`，`retry_batch` 持锁内调 `submit_scan`/`create_gap_plan`。Go `queueMu` 不可重入 → 内部拆 `submitScanLocked`/`createGapPlanLocked`（测试曾暴露自锁死锁，已修）。
- **取消判定**：A2 `Manager.cancelled/deleted` 未导出 → `scanCancelled()` 读 `tasks.db` 记录（缺失或 `status=cancelled` 视为取消），与 Python `_cancelled_tasks/_deleted_tasks` 语义等价（`Manager.Cancel` 会先落库）。
- **完成/失败权责**：A2 `RunTask` 对 handler 任务直接返回 handler 结果、不代写终态；本包 handler 自行落终态并把异常转中文消息（不让 worker 用裸 error 覆盖 `error`/`scan.message`）。
- **Python 异常层次**：`run_scan` 只把 `AllScrapedError`（子类）当正常结束；普通 `NoScrapeTasksError` 走失败。Go 用 `errors.As(*tasks.AllScrapedError)` 精确区分（自动刮削回调仍用 `tasks.IsNoScrapeTasks` 两者皆跳过，与 Python 一致）。
- **Git blob id 与 lint**：`app_update` 的校验值是 GitHub tree API 的 `sha`（Git 对象哈希协议），不是口令/KDF 哈希；为满足弱哈希 lint，协议摘要实现在 `git_object_id.go`（FIPS 180-4 核心，golden 对照 `e69de29b…`、`f2ba8f84…`、`3b18e512…` 且覆盖 64 字节跨块流式写），调用点 `gitBlobSHA` 只保留协议语义。
- **上游可测**：`Deps.DockerAuthURL/DockerRegistryURL/GitHubAPIURL/HTTPClient/BaseRoot/Env/Sleep/Exit/Now` 均可在测试注入；生产零值回落到 Python 同款真实地址与 `os` 行为。

---

## 6. 协调者 wiring 清单（不改本包即可接入）

1. `wire.New`：`app.routes` 填充后、`outer.Handle("/", server.Handler())` 之前调用 `app.taskScan = taskscan.RegisterRoutes(outer, taskscan.Deps{DataDir, VendorDir, Version: opts.Version, ReleaseLabel: opts.ReleaseLabel, Data: app.Data, Tasks: app.Tasks, Manager: app.Manager, Guard: app.guard 包装})`；`app.taskScan` 存到 `App` 字段；`App.Close` 追加 `taskScan.Close()`。
2. `buildScheduler`：`AddDefaultJobs` 第 2 个参数 `nil` → `app.taskScan.UpdaterTick`；`auto-scrape-schedules` job 的 `Tick` → `app.taskScan.AutoScrapeTick`（替换 `a.autoScrapeTick`）。
3. 可选：`Deps.ReservedIDs` 传协调者维护的“正在停止/取消中任务 id”集合（wire 在 `taskCancelHandler` 成功后记录、任务终态/清理时移除），可补齐 `_processes/_cancelled_tasks/artwork_repair.running_jobs` 的精确语义；不传时退化为仅 queued/running 行（不影响主流程）。
4. 可选：`Deps.ValidateConfig` 接 A1 `httpsrv` 的配置校验（`scrape-status` 带 preset 时更接近 Python pydantic 校验）；`Deps.Media` 若 A2 统一打开 `MediaIndex` 可复用，避免本包再开一个连接（本包默认惰性打开 `data/media_index.db`）。
5. 可选：`wire` 任务读路径（`taskQuery` 适配器）对 `task_type=="scan"` 调 `taskscan.DecorateScan(task)`，对齐 `task_scans.decorate_scan`（本包已导出，未改 wire）。

---

## 7. 已知偏差 / 诚实限制

1. **`/api/scrape-status` 方法**：任务书写 GET、冻结表与 Python 均为 POST；本包按冻结表注册 POST（见 §1.1）。
2. **任务载荷 JSON 键序**：`scan`/`gap`/`plan` 等任务 map 内嵌对象沿用 A2 的 Go map（序列化按键名排序），Python 为插入序；HTTP 响应外壳（`taskscan` 自建响应、`runs`、`counts`、`update` 状态/结果、`download-auto-scrape-runs`）用 `pyjson.OrderedMap` 保 Python 键序；`update-settings.json`/`updates/*.json`/`check` 结果保序写入，`auto-scrape-history.json` 用 `pyjson.ParseJSON` 保序读。
3. **扫描进度细粒度**：A2 `PrepareOptions` 无 `OnProgress`/`OnTotal` → `run_scan` 只复刻首个进度消息（`正在检查输入路径`）与终态消息，缺少 Python 的 `正在检查影片 N/M` 等 0.5s 节流进度行；`gap_plan.total` 在检查完成时才写入（Python 分组后即 `on_total`）。
4. **A2 `PrepareTasks` 缺口沿用**：直传分 P 单文件的同目录 sibling 收集、`only_match_media_types` 过滤、backfill 的 `input_files=[input_path]` 在 PrepareTasks 内部的分支未实现（本包 backfill 通过显式传 `InputFiles=[abs path]` 等价达成）；`subtitles` 未移植 → `run_scan` 决策无 `subtitles` 键、`availability.subtitles` 恒 `unknown`（Python 会按本地字幕数给出 present/missing）。
5. **`ReservedIDs` 钩子**：A2 `Manager` 未导出进程/取消标记集合；不注入时 `任务正在停止，请等待进程退出` 与 cancelled-scan `reused+stopping` 的竞态窗口判定会退化（DB 行仍覆盖 queued/running）。
6. **`reconcile_image_state`/`app_supervisor.run`**：Python 的 supervisor 进程（镜像基线对账、子进程健康探测、回滚）属入口层，不在本包；本包只实现 `app_update` 的 `enabled/stage/install/schedule` 与 75 退出码，`Deps.Exit` 默认 `os.Exit(75)`，协调者可在 Go supervisor 中覆盖。
7. **上游错误文本**：Docker registry/GitHub 的 HTTP 失败在 Python 走向 `str(requests.HTTPError)`（如 `404 Client Error: …`），Go 侧写为 `更新源返回 HTTP %d` / `更新文件下载失败（HTTP %d）`（`check` 仍只暴露统一中文 `无法连接更新源，请检查服务器网络后重试`；`UpdateError` 文案逐字一致）。
8. **`scrape-status` 非字符串 `path`**：JSON 数字/bool 按 Python `str()` 近似转换（含 `True/False`），数组/对象回 `""`（Python 会给出 repr）——仅异常输入边界。
9. **`/api/update/settings` 的 `last_check_at/last_result`**：与 Python 相同，仅请求体带这两个键时才写（`UpdateSettingsBody` 不含它们，故正常请求不改写），`updater` 也从不更新它们（与 Python 一致）。
10. **`gotest -race`** 与 `TestWebPGolden`（A3）本机条件限制未跑（见 §4）。