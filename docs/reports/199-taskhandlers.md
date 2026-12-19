# item 199 · 半 Go 补齐 copy / preview / artwork_repair 任务处理器

- 分支：`cruz0407/199-taskhandlers`（基线 `origin/main@359c06c1`）
- 症状（业主截图）：任务与进度页 gap plan（智能计划）创建的修复子任务失败：
  `任务类型未注册处理器: preview`、`任务类型未注册处理器: copy`（`artwork_repair` 同样）。
- 代码实锤：`go/internal/tasks/queue.go:518` 对未注册的非 scrape 类型直接 `failTask`；
  半 Go 只注册了 `scan` / `gap`（`go/internal/taskscan/routes.go`），
  而 PY `tasks._run_task` 把 `copy` / `preview` / `artwork_repair` 作为进程内处理器执行
  （`_run_copy_task` / `_run_preview_task` / `artwork_repair.run`）。
- 本次：在 Go 中实现并在 wire 处注册这三个 `Manager` 处理器，复用既有 artwork / tasks 端口，
  状态 / 进度 / 日志 / progress 事件与 PY 逐条对齐。

---

## 1. 改动文件

| 文件 | 变更 |
|---|---|
| `go/internal/taskscan/taskhandlers.go`（新，202 行） | 处理器共用件：`ManualScopeRegistry`、`taskGone`/`handlerCancelled`、`persistHandlerTask`（`_persist` 删除守卫）、`appendProgressEvent`（`JAVSP_PROGRESS ` 行）、`finishHandlerTask`（finally：clean+tail+progress+persist）、`notifyFnos`、`artworkJobStart/Done`（`artwork_repair.running_jobs`）、`taskNetworkOptions`（`manual_verification_task.network_options`）、`handlerEnv`（复用 `Manager.buildEnv`） |
| `go/internal/taskscan/preview_task.go`（新，103 行） | `runPreviewTask`（`_run_preview_task`）+ `queueGapPreview`（`_queue_gap_preview`） |
| `go/internal/taskscan/copy_task.go`（新，547 行） | `runCopyTask`（`_run_copy_task`）+ 一次性 Python sidecar 桥（`movie_copy.fetch_copy` + `copy_translate.translate_values_with_engines`，标记行 `JAVSP_WEB_COPY_TASK `）、`appendCopyAttemptLogs`（`_log_copy_attempts`）、`manualBrowserCapability`（`register_scope`/`close_scope`）、`copySidecarTimeout` |
| `go/internal/taskscan/artwork_repair_task.go`（新，420 行） | `runArtworkRepairTask`（`artwork_repair.run`）+ `repairTaskArtwork`（`artwork_repair.repair`：classify→safe_target→write_missing→warnings→final classify）+ `artworkCheck`（取消 / NFO sha256 / 视频 size+mtime_ns）+ `repairOutcome` |
| `go/internal/artwork/taskops.go`（新，159 行） | 导出端口：`ResolveTaskVideo`、`TaskPreviewGap`、`GenerateTaskPreview`、`QueueTaskPreview`、`WriteTaskCopyNFO`、`ManualCopyEntry`、`UpdateCatalogCopy`、`NFOTitle`、`DownloadTaskImage`、`PickTaskCover`、`RebuildTaskPoster`、`CopySourceLabel`、`CopyAttemptStatusLabel`、`SummarizeCopyAttempts` |
| `go/internal/taskscan/deps.go` | `Deps` 新增 `Artwork *artwork.Service`、`PythonPath`、`ManualScopes`、`OnFinish`；`Service` 持有 `artwork`/`pythonBin`/`copySidecar`（测试 seam）/`artworkJobs`；`New` 用 `defaultPythonBin`、`defaultArtworkService`（默认在 DataDir/Tasks 上建一个，wire 传 `app.Artwork` 时共享预览缓存与锁） |
| `go/internal/taskscan/routes.go` | `RegisterHandlers` 追加 `copy` / `preview` / `artwork_repair`（与 scan/gap 同一处注册，重复注册幂等） |
| `go/internal/taskscan/scan.go` | `reservedIDs` 合并 `artworkJobIDs()`（`artwork_repair.running_jobs` 语义） |
| `go/internal/tasks/queue.go` | 新增 `Manager.WorkerEnv(task)`（一行导出 `buildEnv`，供进程内处理器跑 Python 一次性脚本复用同一份 sidecar 环境） |
| `go/internal/wire/app.go` | `taskscan.RegisterRoutes` 传入 `Artwork: app.Artwork`、`PythonPath: opts.PythonPath`、`ManualScopes: app.Scopes`、`OnFinish: app.onTaskFinish` |
| `go/internal/taskscan/taskhandlers_test.go`（新，861 行） | 19 个处理器测试 |
| `go/internal/artwork/taskops_test.go`（新，120 行） | 4 个导出端口测试 |

未改：`tasks` 的存储/prepare/inspector/progress、`httpsrv`、`contracts`、`imaging`、`go.mod`/`go.sum`、任何 Python 文件。

---

## 2. PY → Go 映射表（逐条）

### 2.1 preview · `tasks._run_preview_task` → `taskscan.runPreviewTask`

| PY | Go | 对齐点 |
|---|---|---|
| `if task_id in _deleted_tasks: return` / `in _cancelled_tasks: return` | `taskGone` 早退（不写状态） | 早退发生在 `try/finally` 之前，故不写 progress / 不 persist |
| `task.update(status='running', started_at=now_iso()); _persist(task)` | 同（`persistHandlerTask`） | ✔ |
| `local_preview.resolve_video(task)` → None 抛 `PreviewError` | `artwork.ResolveTaskVideo(task)`（复用 `previewResolveVideo`：organized_files → input_files → input_directory → `_video_paths` + path-mappings） | 文案 `未找到可用的本地视频文件，请确认影片未移走且当前环境可以访问该目录` 逐字 |
| `local_preview.preview_gap(video)` → `not gap['missing']` 即跳过 | `artwork.TaskPreviewGap(video)`（同目录多片 / 只读 / 缺少 preview.jpg 三态与 reason 逐字） | 日志 `预览图已存在，跳过生成`、`status=succeeded`、`error=None`、`finished_at` |
| `local_preview.generate(task_id, task, force=False, log=logs.append)` | `artwork.GenerateTaskPreview` → `generatePreview(…, columns=4, budget=300)`（ffmpeg 抽帧 + `imaging.Compose` 拼图；生成日志 `正在生成影片预览图：0/N 帧` / `影片预览图已生成：N/T 帧`） | 同一 preview-cache 状态文件（`/api/tasks/{id}/preview/status` 直接可见） |
| 生成后 `task_id in _cancelled_tasks` → `cancelled` + `预览图生成已停止；已生成的文件保留` | 同（`handlerCancelled`） | ✔ |
| `result.reused` → `预览图已存在，跳过生成`；否则 `本地预览图已生成：{n}/{t} 帧` | 同 | ✔ |
| `except PreviewError` → failed + `error=str(exc)` + `本地预览图生成失败：{exc}`（**不写 finished_at**） | 同（`artwork.PreviewError`） | 保持 PY 的 finished_at 不写行为 |
| `except Exception` → failed + `本地预览图生成失败，请查看服务日志` | 同 | ✔ |
| `finally`: clean log_tail / `_task_progress` / persist | `finishHandlerTask` | ✔ |
| —（PY preview 不通知 fnos） | Go 同样不调用 `notifyFnos` | ✔ |

### 2.2 copy · `tasks._run_copy_task` → `taskscan.runCopyTask`

| PY | Go | 对齐点 |
|---|---|---|
| `with _queue_condition: deleted/cancelled` 早退 | `taskGone` 早退（cancelled 时写 `cancelled/error=None/finished_at`） | 早退同样绕开 finally |
| `network_options(task)` + `browser_manager.register_scope` | `taskNetworkOptions`（读 `config_path` YAML 的 `network`，否则 `task['network']`；clamp 30–300）+ `manualBrowserCapability`（优先复用 EnvBuilder 已注册的 `JAVSP_MANUAL_BROWSER_TOKEN/URL`，缺失时用 `Deps.ManualScopes.RegisterScope`） | finally 里 `CloseScope(taskID)`（有 `ManualScopes` 且在 enabled 时，等价 PY `close_scope`） |
| `_copy_code_for(dvdid, file_name)`，空 → `raise ValueError('影片缺少番号，无法补抓简介')` | `tasks.CopyCodeFor` + `failUnexpected("ValueError")` | 走 PY 的通用 except：`error=补抓简介失败，请查看服务日志`、日志 `补抓简介失败，请查看服务日志：ValueError` |
| `manual_copy.get(code)`（再 `stored_code` 回退），有 `plot` → `event('copy', status='skipped', error='人工简介已保护，未覆盖。')` + `人工简介已保护，未补抓简介` + succeeded | `artwork.ManualCopyEntry`（`manualIdentity` 大写归一）+ 同事件/日志/状态 | `manual-copy.json` 保护语义一致 |
| `movie_copy.fetch_copy(code, preset_id, network, crawlers, manual)` | 一次性 Python sidecar（`copySidecarScript`）：`javsp_web.movie_copy.fetch_copy(...)`，标记行 `JAVSP_WEB_COPY_TASK {json}` | 环境用 `Manager.WorkerEnv`（PYTHONPATH 含 `SidecarRepoRoot`/vendor/custom-crawlers、`JAVSP_WEB_DATA_DIR`、禁用内置源、CookieCloud 快照、健康跳过文件） |
| `attempts` + `_log_copy_attempts` | `appendCopyAttemptLogs` + `artwork.CopyAttemptStatusLabel` | `文案来源已采用：{label}` / `文案来源已跳过：{label}：{outcome}（{reason or 未命中}）` 逐字 |
| `original = plot.strip()`；空 → `raise CopyError(MISSING_PLOT)` | `copyMissingPlotText` = `DMM/FANZA 返回的详情缺少简介，未生成预览。`，走 CopyError 分支（attempts 为空，与 PY 一致） | ✔ |
| `copywriting_translate` → `copy_translate.translate_values_with_engines(code, [], {'plot': original}, task['translation_engines'] or [])` | 同一 sidecar 内调用（同一 `translate` 请求字段 + `engines`）；`translated_plot` → `status=translated`，否则 `status=translation_failed` + `copy_error`/`used` | ✔ |
| `_write_copy_nfo(task, {'plot': plot, 'originalplot': original}, code)` | `artwork.WriteTaskCopyNFO`（`writeCopyNFOForTask` → `metadataNFOPath` + `writeCopyNFO` 原子临时文件+rename，只改 `plot`/`originalplot`） | 缺本地目录 → `影片记录缺少本地目录，未写入 NFO` |
| NFO 写失败 → `简介已抓取，但 NFO 写入失败：{err}`、`event('copy', status='failed', error=…)`、failed | 同 | ✔ |
| `event('copy', status=copy_status, source, source_url, plot=original, translated=…, error=copy_error, translation_engine=used, source_version, attempts, attempt_summary)` | `pyjson.OrderedMap` 同键序 + `JAVSP_PROGRESS ` 行；`attempt_summary` = `artwork.SummarizeCopyAttempts`（`copy_crawlers.summarize_attempts` 字段与顺序：kind/total/success/empty/failed/success_source/empty_sources/failed_sources/suggestions） | `tasks.TaskProgress` 从日志事件还原 progress.copy |
| `title = ET.parse(nfo).findtext('title') or task.title`；`event('metadata', dvdid, title, plot)` | `artwork.NFOTitle`（解析失败不覆盖）+ 同事件 | ✔ |
| `library_id` → `task_store.update_catalog_copy(library_id, {'plot': plot})`，失败日志 `简介已写入 NFO，但影片库记录更新失败` | `artwork.UpdateCatalogCopy` + 同日志 | ✔ |
| `已补抓 {source_label} 简介并写入 NFO：{nfo_path}`；`translation_failed` 追加 `简介翻译失败，已保留日文原文：{error or 翻译失败}`；`task['nfo_path']`；`_notify_fnos_after_scrape` | 同（`artwork.CopySourceLabel`；`notifyFnos` → `wire.app.onTaskFinish` 入 fnOS 自动同步队列） | ✔ |
| `except movie_copy.CopyError` → 记录 attempts 日志 + `event('copy', status='failed', error, attempts, attempt_summary)` + `补抓简介失败：{exc}` + failed + `copy_attempt_summary` | 同（`copy_attempt_summary` 存普通 map） | ✔ |
| `except Exception` → `补抓简介失败，请查看服务日志` + 日志 `…：{type_name}` | 同（sidecar `error_type` / 本地错误类型） | ✔ |
| `finally`: `close_scope` → `_queue_gap_preview(task)` → clean log_tail → `_task_progress` → persist | 同（defer：close scope → `queueGapPreview` → `finishHandlerTask`） | ✔ |

`_queue_gap_preview` 四分支逐字：`预览图未生成：未找到本地视频文件` / `预览图已存在，跳过生成` /
`影片预览图已按缺口加入本地生成队列（不联网）` / `影片预览图已在生成中，未重复排队`。

### 2.3 artwork_repair · `artwork_repair.run` + `repair` → `taskscan.runArtworkRepairTask` / `repairTaskArtwork`

| PY | Go | 对齐点 |
|---|---|---|
| `running_jobs.add(task['id'])` | `artworkJobStart/Done`，并入 `reservedIDs`（`task_actions._reserved_ids`） | ✔ |
| `check()`：取消/删除 → `InterruptedError('补图已停止')` | `artworkCheck` → `errArtworkInterrupted` | ✔ |
| `task.update(status='running', started_at); _persist` | 同（`persistHandlerTask`） | ✔ |
| `Inspector(config, include_active=False).classify_group(paths)` | `tasks.NewInspector(InspectorConfig{Config: task['incremental_config'], ExcludeActive: true, Media: mediaIndex, Tasks: store}).ClassifyGroup(paths, false, false)` | 同一套 `incremental.go` 决策 |
| `state=='complete'` → `[]`；`state!='repair'` → `ValueError(plan['reason'])` | 同（`tasks.DecisionState`/`DecisionReason`） | ✔ |
| `member = next(r for r in members if r['state']=='repair')` | `repairMember(plan)` | ✔ |
| `nfo_hash = sha256(nfo.read_bytes())`、`originals=[(p,size,mtime_ns)]` | `snapshotRepair` | 变化检测文案 `NFO 在补图时已变化，停止操作` / `视频在补图时已变化，停止操作` |
| `safe_target`：目标父目录必须是影片目录或（非符号链接的）`extrafanart` | `safeArtworkTarget` + `resolveTaskPath`（`Path.resolve(strict=False)` 语义） | `图片目标超出影片目录，停止补图` |
| `write_missing(target, writer)`：`valid_image` 跳过 → mkdir → `.incremental-<uuid>.ext` 临时文件 → writer → `valid_image(temp)` → `check()` → `os.replace`；writer 异常进 `warnings`，`InterruptedError` 重新抛出 | `writeMissing`（`randomHex(32)` 临时名、`tasks.ValidateImage`、`os.Rename`） | warnings 文案 `{name}：{err}` / `{name}：下载或生成的图片无效` |
| `fanart` 缺失 → `tasks._pick_retry_cover(cover_urls, target)`，无候选 `封面补齐失败：没有可用的横版主图来源` | `artwork.PickTaskCover`（`pickRetryCover`：下载+横图探针+择优） | ✔ |
| `poster` 缺失且 `valid_image(fanart)` → `tasks._rebuild_retry_poster(fanart, target)` | `artwork.RebuildTaskPoster`（`rebuildRetryPoster`：`crop_poster` 等价裁剪 + JPEG 质量 75 / PNG 保留） | ✔ |
| `preview_pics[i]` → `extrafanart/{i}.png` + `_download_retry_image(url, temp)` | `artwork.DownloadTaskImage`（`downloadRetryImage`：SSRF 公网校验、32 MiB 上限、`.part` + rename、`validImage(minSide=8)`） | ✔ |
| 末尾 `check()`；warnings 且无任何有效 cover/fanart/stills → `未获取到有效封面或剧照：` + 最后 3 条 warning（`；` 连接） | 同 | ✔ |
| 无 warnings → 二次 classify，非 complete → `补图后仍需检查：{reason}` | 同 | ✔ |
| 成功：`log_tail.extend(warnings or [])` + `补图完成，已保留可用图片` / `只补齐缺失图片完成，视频与 NFO 保持原样` | `repairOutcome` | ✔ |
| 失败：`error=str(exc)` + 日志追加 str(exc)；`InterruptedError` → `cancelled` | 同 | ✔ |
| finally：取消标记优先 → 未删除才写 `finished_at` + persist；succeeded 且未删除 → `_notify_fnos_after_scrape` | `finish()`（`taskGone` 判定 + `persistTask` + `notifyFnos`） | ✔ |
| `_run_task`：`copy_gap and status=='succeeded'` → `_run_copy_task(task)`，否则 `_queue_gap_preview(task)` | 同（`runCopyTask` 复用 / `queueGapPreview`） | 同一任务内串联补简介 |

---

## 3. 测试与验证

新增测试 23 个（`go/internal/taskscan/taskhandlers_test.go` 19 个 + `go/internal/artwork/taskops_test.go` 4 个）：

- **preview**：已存在跳过（`预览图已存在，跳过生成` + progress）；缺 preview 生成（注入 fake ffmpeg/ffprobe，断言 `preview.jpg` 有效、生成日志与结尾 `本地预览图已生成：N/N 帧`）；视频缺失失败（文案 + 日志 + `finished_at` 为空）；**gap plan 子任务跑通**（`/api/tasks/plan` → gap 处理器创建 preview 子任务 → 处理器执行 → `succeeded`，错误里不含 `未注册处理器`，`preview.jpg` 已生成）。
- **copy**：缺番号失败（`补抓简介失败，请查看服务日志` + `…：ValueError`）；人工简介保护（不调用 sidecar，`skipped` 事件 + progress.copy）；成功写 NFO（`<plot>` + `<originalplot>`、title 不动、`nfo_path`、`已补抓 DMM/FANZA 简介并写入 NFO：…`、`event('copy'…)` / `event('metadata'…)` 两行进度事件、progress.copy/metadata）；翻译失败保留原文（`translation_failed` + `简介翻译失败，已保留日文原文：…`）；来源链失败（两条 `文案来源已跳过：…`、`补抓简介失败：…`、`copy_attempt_summary.kind=all_empty/total=2`、NFO 不动）；`preview_gap` 已存在跳过 / 无视频时 `预览图未生成：未找到本地视频文件`；fetch 期间被 cancel → `cancelled`；`manual_browser_enabled` → scope 注册 + capability 进 sidecar 请求 + finally 关闭 scope。
- **artwork_repair**：缺 poster 由 fanart 重建（`只补齐缺失图片完成，视频与 NFO 保持原样` + poster 有效）；complete 跳过；剧照下载失败只记 warning（`0.png：…` + `补图完成，已保留可用图片`）；目标越界失败（`历史图片目标不在影片目录内，需人工确认`）；`copy_gap` 补图后同一任务继续补简介（NFO 写入 plot + 结尾 `已补抓 DMM/FANZA 简介并写入 NFO：…`）；`reservedIDs` 不残留。
- **artwork 端口**：`TaskPreviewGap` 三态、`NFOTitle`、`ManualCopyEntry`、attempt/source 标签与 `summarize_attempts`。

命令与结果（本机 Go 1.22.12 windows/amd64，CGO 不可用故 CGO_ENABLED=0；CI 用 CGO=1）：

```
cd go
CGO_ENABLED=0 go vet ./...                                  # 无输出
CGO_ENABLED=0 go test -count=1 ./...                        # 23/23 包 ok
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build ./...        # 无输出
GOOS=linux GOARCH=amd64 go vet ./internal/taskscan/ ./internal/artwork/
```

`go test` 关键包：`taskscan ok (13.2s)`、`artwork ok (32.6s)`、`tasks ok (6.8s)`、`wire ok (17.5s)`。

---

## 4. 与 PY 的差异 / 未实现项（如实）

1. **copy 的抓取/翻译仍走 Python sidecar**：Go 侧没有 DMM GraphQL / jav321 / copy_crawlers 的本地实现，处理器每次起一个
   `python -c <script>`（加载 `javsp_web.movie_copy` + `javsp_web.copy_translate`），与 scrape worker 同样依赖镜像里的
   Python + `javsp_web/` + `vendor/JavSP`。脚本强制 stdout UTF-8。若要完全 Go 化，需要另行移植 `movie_copy.py` 与
   `copy_crawlers` 解析器（本 item 不做）。若 Python 不可用，copy 任务失败文案为 `补抓简介失败，请查看服务日志`（通用分支）。
2. **sidecar 超时**：PY 进程内调用只有 requests 级超时；Go sidecar 有整链超时（180s + 人工验证 2×(timeout+5) + FlareSolverr 2×(timeout+15)），
   超时文案用 `DMM/FANZA 请求超时，请检查网络或代理后重试。`。
3. **artwork_repair 的 `_queue_gap_preview` 日志**：PY 该行只写进 `_logs` 的副本、不进 `task['log_tail']`（实际丢失）；Go 把
   `预览图已存在，跳过生成` / `影片预览图已按缺口加入本地生成队列（不联网）` 也写回 `log_tail` 并 persist。
4. **copy 的 `_cancelled_tasks.discard(task_id)`**：`tasks.Manager` 的取消标记没有导出清理方法，处理器结束后该 id 仍留在
   `Manager.cancelled`（只被 Python worker 路径读取，不影响后续任务；新任务是新 id）。如需严格一致，可在 A2 增导出 `ClearCancelled`。
5. **`manual_browser` scope**：PY 只在 `manual_browser_enabled` 时 `register_scope`；wire 的 `sidecarEnv` 对每个任务都注册，
   处理器在 enabled 时复用该 token 并在结束时 `CloseScope`（与 PY 的 close 对齐），未 enabled 时不传 `manual` 也不关闭。
6. **mid-flight 变化守卫未做自动化测试**：`artworkCheck` 的 NFO sha256 / 视频 size+mtime_ns 比对按 PY 实现，但难以在单测中
   确定性地在 writer 中途改文件，未覆盖；已有单测覆盖其前置分类、写图与失败分支。
7. **`tasks.MediaIndex.Lookup` 的 `mtime_ns` 经 float64 回落**（既有行为，非本 item 引入）：生产记录带 `fingerprint`，Inspector
   走指纹比对分支；测试的 media_index 记录按其真实形态同时写入 `size/mtime_ns/fingerprint`。
8. `artwork_repair` 不写 `progress` 字段（PY 同样不写）；`preview` 失败分支不写 `finished_at`（PY 同样不写）。

---

## 5. 交接给协调者（NAS 复验）

- 部署 8092 后执行：智能计划（gap plan）对缺 preview / 缺简介 / 缺图的影片 → 看子任务由 `任务类型未注册处理器` 变为正常完成。
- copy 子任务需要镜像内 `javsp_web/` 与 `JAVSP_PYTHON`（`Dockerfile.go` 已具备：`PYTHONPATH=/app`、`JAVSP_PYTHON=/usr/local/bin/python3`）；
  若预设启用 `manual_browser_enabled`，`manual` capability 由 `app.Scopes` 提供并在任务结束时关闭。