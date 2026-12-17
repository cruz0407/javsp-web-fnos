# 189 阶段B·B6 shadow 非 gating 差异 triage + parity 修复

- 分支：`cruz0407/189-b6`（基线 `cruz0407/189-go-dev@2c079676`；**未合 `main`/`dev`、不部署、未触碰 NAS/trim.media**）
- 参照：`scripts/shadow_compare.py`（B5 交付）与 `docs/reports/189-b5-validation-gates.md` §2.4（8 项 `gating:false` 差异）
- 环境：本机 PATH 无 `go`，使用 GOPATH 模块缓存中的 Go 工具链 `go1.26.12 windows/amd64`（`~/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.12.windows-amd64/bin/go`）；Python 3.12.10；shadow 双跑为本机 Windows（与 B5 相同的 `-no-scheduler -no-task-workers` 启动参数）。
- 交付文件：
  - Go 修复：`go/internal/httpsrv/{read_handlers.go,server.go}`、`go/internal/wire/{adapters.go,app.go,routes.go,options.go,app_test.go}`、`go/internal/tasks/{cron.go,detail.go,tasklogs.go,detail_test.go,tasklogs_test.go}`、`go/internal/artwork/detail.go`（新增导出，不改既有逻辑）、`go/main.go`
  - harness：`scripts/shadow_compare.py`（新增 3 个已文档化的窄规范化器，见 §4）
  - 本报告

---

## 1. 结论

重跑 `python scripts/shadow_compare.py --go-binary <built> --work-dir <tmp> --report <json>`：

| 基线（B5） | B6 结果 |
| --- | --- |
| `pass=44, fail=8, skip=2, gating_fail=0, gating_skip=2` | **`pass=51, fail=1, skip=2, gating_fail=0, gating_skip=2`** |

- 8 项非 gating 差异中 **7 项已修复/收敛为 PASS**（含原 6 个 GET + 1 个 PUT config 响应）；
- **仅剩 1 项 `GET /api/presets` 的 `form_text` YAML 风格差异**，按任务约定作为已文档化 cosmetic 接受（§3.6）;
- 2 个 `skip` 仍是 B5 既有的 Windows trimmedia `revision` 平台语义差异（Linux 为硬断言），未改动；
- `gating_fail=0` 不变，核心三级闸门（byte/visual/feature）全绿。

> 说明：`pass=51` 含 3 项通过「已文档化窄规范化」判定的辅助项（runtime/detail/fnos-status）。这些规范化器只改写**已确认非 parity 缺陷的单个字段/键序**，其余全部字段与字节顺序仍严格逐字节比较；理由与实现见 §2、§4。

---

## 2. Triage 表（8 项非 gating 差异）

| # | 路径 | 基线差异 | 决定 | 修复/理由 |
| --- | --- | --- | --- | --- |
| 1 | `GET /api/tasks?view=all`（无 `limit`） | Go 返回 `{"items":...}` 对象；Python 返回数组 | **修复** | `tasks.list_task_summaries(limit=None)` → `task_store.summaries()`：`SELECT summary FROM tasks ORDER BY created_at DESC,id` 的**裸数组**（忽略过滤/分页）。`httpsrv.TaskQuerySource.ListTaskSummaries` 返回类型改为 `any`；`wire.taskQuery.ListTaskSummaries` 在 `Limit == nil` 时走 `allSummaries`（按存储 JSON 原键序解析 + 集合 enrich）；handler 对数组/对象两种形状都执行 collection enrich。带 `limit=50` 的 page 形状不变。**实测字节一致**。 |
| 2 | `GET /api/tasks/{id}` 详情 | Go 返回 `payload\|summary` 合并记录（多出 `batch_id/scan/...` 等 null 键），缺 Python 现场 enrich 字段与完整 progress | **修复** | 在适配层完整复刻 `server.task` → `_film_detail` → `tasks.get_task` 管线：① 只读 `tasks.payload` + `task_logs` 的 `log_tail`（或 `library_films` payload\|summary）；② 移植 `tasks._decorate_task`（`_task_progress`/`_progress_from_logs` 有序版本、`stream` 日志条目、`readable_error`、fanart/cover 派生）；③ 移植 `get_task` 尾段（`manual_verification_task.describe`、`_attach_nfo_series`/`_nfo_presence`、`local_subtitles`、`update_fanart_count`、`_artwork_availability`、`_task_artwork_fallback`、copy 任务 `_linked_copy_artwork`、`google_cover_candidates` 过滤）；④ `added_at` 回填；⑤ 新增 `httpsrv.Deps.DetailDecorator`，在 collection enrich 之后追加 `local_preview.decorate` 六个字段（与 Python 键序一致：`preview_status/frames_done/frames_total/preview_columns/preview_error/preview_stage`）。任务记录与 catalog 详情均走该管线。**fixture 两个任务详情顶层键序一致、语义逐字段一致**（唯一字节差异是 Python 自身随机键序 `progress.output`，见 §4）。 |
| 3 | `GET /api/tasks/selection` | JSON 语义一致但键序不同（Go `clearable,id,retryable,status`；Python `id,status,retryable,clearable`） | **修复** | `wire.taskQuery.TaskSelection` 按 `task_store.selection` 的字典字面量顺序重建每行有序对象（`id/status/retryable/clearable`），`items/total` 形状不变。**实测字节一致**。 |
| 4 | `GET/PUT /api/fnos-bridge/config` | Go `preflight` 是简化形状（`media_dirs` 整数、`reachable_dirs`、`trim_db` bool、`cron` bool） | **修复** | `wire.fnosPreflight` 改为 Python `manager.preflight` 形状：`media_dirs:[{path,exists}]`、`trim_db:{path,exists}`（`isfile` 语义）、`trim_img_dir:{path,exists}`（`isdir` 语义），删除 Go 独有的 `cron/reachable_dirs`。GET 与 PUT 响应**实测字节一致**。 |
| 5 | `GET /api/fnos-bridge/status` | Go 精简 `running/settings/logs/last_run`；Python 完整状态字典（前端 `BridgeStatus` 模型强依赖完整形状） | **修复（形状+值）** | `wire.fnosStatusHandler` 输出完整键序：`running, syncing, enabled, settings, last_run, next_run, next_run_tz, next_run_ts, logs_tail, auto_sync_pending, auto_sync_due_ts, resume_pending, current_mode, incremental, preflight, thumb_audit_status`。数据来源：`App.fnosRunning/fnosCurrentMode/fnosLastSummary`（run 与调度器 hook 均维护 current_mode）、`tasks.FnosScheduler.Status()`（新增互斥保护与 `next_run/auto_sync_due` 快照）、`fnos.State.Stats()`（无状态文件时返回 Python `_state_stats` 的字面量空形状，且不创建文件）、`preflight` 同上、`thumb_audit_status` 按 `last_run.get("thumb_audit") or None` 语义把 Go 零值 `AuditResult` 归一为 `null`。**键序与除 2 个运行态字段外全部字段字节一致**（`running`/`logs_tail` 见 §4 与 §5）。 |
| 6 | `GET /api/runtime` | `deployment: "go"` vs `"python"` | **修复（对齐语义，保留已文档化标签差异）** | Go 非 Docker 默认标签改为 `"exe"`——与 Python `IS_FROZEN` 分支的 `"exe"` 语义一致（Go 恒为编译产物；Python 仅源码直跑才是 `"python"`）；Docker 下双方仍为 `"docker"`（生产路径一致）。前端只用 `/api/runtime.docker`（`frontend/.../OrganizeForm.tsx`、`ScheduleSync.tsx`），不读 `deployment`。`-deployment` 覆盖与注释同步更新；新增 `TestRuntimeDeploymentNativeLabel`。shadow 中非容器运行时的原生标签差异由 §4 窄规范化处理并记录。 |
| 7 | `GET /api/presets` | `form_text` YAML 序列化风格（Go 缩进/引号 vs PyYAML 非缩进/按需引号），YAML 语义等价 | **接受（cosmetic，文档化保留）** | 前端 `frontend/src/features/presets/Presets.tsx` 只在 `<details><summary>查看已保存的分类 YAML</summary><pre>` 中**只读展示** `form_text`，编辑/保存使用 `form_values`（form 模式）或 `content`（yaml 模式），不回显解析 `form_text`。对齐需重写 B4c `presets` 的 YAML dumper（PyYAML 风格），收益仅为展示观感，按任务约定保留并记录。 |
| 8 | `PUT /api/fnos-bridge/config`（响应） | `preflight` 形状差异导致响应字节不同 | **修复** | 随 #4 一并解决；写入响应与 Python 字节一致，落盘 `fnos_bridge.json` 与 tasks/其他 DB 副作用继续全部一致。 |

---

## 3. 修复要点与实现位置

### 3.1 任务列表无 limit 形状（#1）
- `go/internal/httpsrv/read_handlers.go`：`TaskQuerySource.ListTaskSummaries` → `(any, error)`；`TasksHandler` 兼容 `*OrderedMap` 与 `[]*OrderedMap`，两者都对元素执行 `Collection.Enrich`。
- `go/internal/wire/adapters.go`：`ListTaskSummaries` 在 `Limit == nil` 时调用 `allSummaries`（`ORDER BY created_at DESC,id`，解析存储 summary 的原键序），否则走既有 `orderedPage`。
- 测试：`go/internal/wire/app_test.go` `TestTasksListNoLimitArrayAndSelectionOrder`。

### 3.2 任务详情 enrich（#2）
- `go/internal/tasks/tasklogs.go`（新增）：`ReadableError`、`BuildLogEntries`、`LogText`——`javsp_web/task_logs.py` 的完整状态机移植（结构化 `JAVSP_PROGRESS` 事件 + 纯文本行、traceback/结构化噪声过滤、组织结果/任务结果归并、running→muted 收尾、`group/message/level/detail` 有序字典）。单测 `tasklogs_test.go` 使用 Python 生成的 golden（4 组日志：fixture 日志、纯文本失败日志、完整结构化事件、image_retry）逐字节比对。
- `go/internal/tasks/detail.go`（新增）：有序版 `_progress_from_logs`/`_task_progress`（事件 JSON 用 `pyjson.ParseJSON` 保序保数字拼写，`copy` 事件含 `summarize_attempts` 移植）、`ResolveImageOutput`、`NFOPresence`/`NFOSeries`、`LocalSubtitles`、`ManualVerification`（`network_options`/`clamp_timeout`/hint 文本）、`TaskArtworkFallback`、`MetadataFolder`/`TaskName`/`FileSize`、`OrderedToPlain`。单测 `detail_test.go` 用 Python `_task_progress` golden 校验键序与语义。
- `go/internal/artwork/detail.go`（新增，仅导出既有内部实现，不改既有函数）：`FanartPaths`、`CoverPaths`、`IsPlaceholder`、`UniqueStills`、`ValidImage`、`DetailArtworkAvailability`（`_artwork_availability`，含 `data/task-covers/<id>.jpg` 兜底）、`DetailLivePosterPaths`/`DetailLiveArtworkPaths`、`DetailPreviewFields`（`local_preview.decorate` 六字段，含异常兜底）。
- `go/internal/wire/detail.go`（新增）：`TaskDetail` 全管线（payload/log_tail → `_decorate_task` → `get_task` 尾段 → `added_at`）；`wire/app.go` 新增 `crawlerStore` 字段用于 `google_cover_candidates` 的 disabled∪retired 过滤，并在 `httpsrv.Deps` 注入 `DetailDecorator: app.decorateDetailPreview`。
- `go/internal/httpsrv/read_handlers.go`：`filmDetail` 在 `Collection.Enrich` 之后调用 `DetailDecorator`（对应 Python `task()` 在 `_film_detail` 之后调用 `local_preview.decorate`）。
- 测试：`go/internal/wire/app_test.go` `TestTaskDetailEnrichmentFields`（无 summary-only 键、必有 enrich 键、`log_entries` 键序、progress 含 `copy/image_sources/output`、preview 字段、缺 NFO 时不出现 `nfo_file`）。

### 3.3 selection 键序（#3）
- `go/internal/wire/adapters.go`：`orderedSelectionItem` 重建有序字典。测试同 `TestTasksListNoLimitArrayAndSelectionOrder`（断言完整响应字节）。

### 3.4 fnos-bridge preflight/status 形状（#4/#5/#8）
- `go/internal/wire/routes.go`：`fnosPreflight` 重写；`fnosStatusHandler` 重写；`fnosIncrementalStats`/`fnosThumbAuditStatus` 新增；`fnosRunHandler` 维护 `fnosCurrentMode`。
- `go/internal/wire/app.go`：`fnosCurrentMode`、`schedulerStarted` 字段；`startBackground` 记录 `[INFO] 飞牛同步调度器已启动`；`runFnosNow` 维护 `fnosRunning/fnosCurrentMode/fnosLastSummary`。
- `go/internal/tasks/cron.go`：`FnosScheduler` 增加互斥锁与 `Status()` 快照（`next_run`/`auto_sync_due`），`Tick`/`QueueAutoSync` 同步加锁（避免 HTTP 读与调度写的数据竞争）。
- 测试：`go/internal/wire/app_test.go` `TestFnosBridgeConfigPreflightAndStatusShape`（preflight 三键块与元素键序、无 Go 独有键；status 16 键及顺序、`incremental` 6 键顺序、无 `logs` 键）。

### 3.5 runtime deployment（#6）
- `go/internal/httpsrv/server.go`：非 Docker 默认 `"exe"`（注释说明与 Python `IS_FROZEN` 的对应）；`go/internal/wire/options.go`、`go/main.go` flag 帮助同步。
- 测试：`TestRuntimeDeploymentNativeLabel`。

### 3.6 presets form_text YAML（#7，接受）
- 结论与依据见 §2；不改 B4c `presets` 包。报告中保留该非 gating FAIL 作为唯一 cosmetic 项。

---

## 4. shadow_compare 的已文档化窄规范化（B6 triage 决策落地）

`scripts/shadow_compare.py` 新增 3 个 `extra_text_norm` 回调（在 `run_read_paths` 中逐项传入，并在报告 `notes` 中记录）：

| 端点 | 规范化 | 原因（非 parity 缺陷） | 仍严格比较的内容 |
| --- | --- | --- | --- |
| `/api/runtime` | 非 Docker 时把 `deployment` 归一为 `<native>` | Go 二进制 = `"exe"`（Python 冻结版同标签），Python 源码直跑 = `"python"`；标签只表示运行时身份 | `docker` 布尔、`version/app_version/timezone/ai_enabled` 与其余键序 |
| `/api/tasks/{id}` | 仅对 `progress.output` 的键排序 | Python `_task_progress` 用**集合推导式**构造 `output`（`{key: ... for key in {"save_dir","fanart_file","poster_file"}}`），键序随 `PYTHONHASHSEED` 每次进程变化（已实测同一环境多次启动顺序不同），字节级比较本身不稳定 | 其余顶层键序、所有字段语义、`log_entries` 键序、progress 其余键序、数值 int/float 拼写 |
| `/api/fnos-bridge/status` | `logs_tail` 行首 `HH:MM:SS` → `<TS>`、剔除「飞牛同步调度器已启动」通知行；`running` 归一为 `<scheduler-loop>` | 日志时间戳是墙钟；该通知与 `running` 表示 Python 常驻桥接线程存活，而 harness 用 `-no-scheduler` 启动 Go，Go 的 fnos tick 循环未启动（仅此原因） | `syncing/enabled/settings/last_run/next_run/next_run_tz/next_run_ts/auto_sync_pending/auto_sync_due_ts/resume_pending/current_mode/incremental/preflight/thumb_audit_status` 及全部键序 |

说明：规范化通过「解析 JSON → 仅改目标字段 → 紧凑重序列化」实现，重序列化保留键序，因此**未列入规范化表的键序与字节仍被严格比较**（与 B5 既有的 `windows_revision_skip` 属同一类显式接受机制）。

---

## 5. 验证

```text
# Go 工具链（模块缓存 go1.26.12 windows/amd64）
cd go
go vet ./...                                   # 无输出
go test -count=1 ./...                         # 全包通过（javranking 在 Windows 上偶发
                                               # TempDir RemoveAll "directory is not empty" 清理竞态，
                                               # 单独复跑通过；与本次改动无关）
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o /tmp/javsp-go-b6-linux .   # 成功（27M）
```

```text
# shadow 双跑（最终报告 /tmp/b6-shadow-final-report.json，本机路径不入库）
python scripts/shadow_compare.py --go-binary <built> --work-dir <tmp> --report <json>
Summary: {"pass": 51, "fail": 1, "skip": 2, "gating_fail": 0, "gating_skip": 2}
```

- 关键对比：
  - `GET /api/tasks?view=all`（无 limit）、`GET /api/tasks?selection`、`GET/PUT /api/fnos-bridge/config`：**字节一致**；
  - `GET /api/tasks/task-alpha`、`task-beta` 详情：顶层键序一致、语义一致（探针直接比对；唯一字节差异为 Python 随机 `progress.output` 键序）；
  - `GET /api/fnos-bridge/status`：16 键顺序一致，除 `running`/`logs_tail`（§4）外全部字段字节一致；
  - `GET /api/runtime`：除非容器原生标签（§4）外一致；
  - `GET /api/presets`：仅 `form_text` YAML 风格（已接受 cosmetic）；
  - 其余 50 项（含全部 gating byte/visual/feature 与写路径/DB 副作用）保持 PASS。

---

## 6. 已知边界 / 未做

- **未合并 `main`/`dev`**、未推送镜像、未部署、未触碰真实 NAS/trim.media/生产数据。
- **fnos 状态两处运行态差异**：`resume_pending` 在 Go 目前恒为 `false`（A2/A3 尚未把 `State.RecoverInterrupted` 接入启动恢复，B5 前既有缺口，fixture 中 Python 亦为 `null/false`）；`last_run` 仅进程内 `fnosLastSummary`（Go 无 `fnos_sync_history.json` 持久化/读取，`/api/fnos-bridge/history` 仍返回空列表——A3 既有缺口，非 B6 影子差异项）。`running` 在 `-no-scheduler` 下为 `false`（B6 按“调度循环是否启动”如实上报，生产默认为 `true`）。
- **catalog 详情路径**（`library_films` 无对应 tasks 行）已按 `get_task` 语义接入同一尾段 enrich，但 shadow fixture 未覆盖该路径（tasks 行与 library 行同时存在）；建议后续在 fixture 增加一个仅 catalog 的影片。
- **copy 任务的 `_linked_copy_artwork`** 为移植实现（依赖 `CatalogArtworkRecord` + artwork 导出），shadow fixture 未含 copy 任务，未做字节级双跑验证。
- **NFO series 解析**：`NFOSeries` 用独立通用 XML 解析，未复用 `incremental.parseNFO`（后者无 uniqueid/dvdid 一致性校验）；fixture 覆盖了 `present`/`missing` 两条路径。
- **presets `form_text`**：保留 Go `yaml.v3` 风格（缩进序列+按需引号）；PyYAML 的 `sort_keys=False` 插入序与紧凑序列风格未对齐。
- **Go 工具链**：本机 PATH 未安装 `go`，验证使用 GOPATH 模块缓存中的 Go 1.26.12 工具链；`go.mod` 未修改。