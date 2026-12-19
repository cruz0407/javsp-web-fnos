# 211 · 半 Go 稳定性审计（origin/main 对照 origin/py-final）

- 性质：**只读审计 + 隔离回归测试**。未改产品代码、未合并主线、未改 `go-full`、未触碰 NAS/线上环境；仅新增本报告与 `tests/test_211_halfgo_stability.py`。
- 基线（开工时冻结）：
  - 半 Go / 共同基线：`origin/main @ 6d84604dce9b45226d434b1a9f84daaf1e5c90b7`（工作分支 `cruz0407/halfgo-211` 起点）
  - Python 基线：`origin/py-final @ f68dc76c9af53253aa907a08f66b0e68d73dbb57`
  - merge-base：`f6dc4bfef6abd7588d877e7b183664df7c4b6da4`
  - 基线差：main 相对 merge-base 新增/修改 635 个文件（596 A / 33 M / 6 D，主体是 Go 与报告）；py-final 独有 3 个未入 main 的提交（203 飞牛增量发现、189-P17、189-P18）。共享 Python 文件只有 `javsp_web/artwork.py`、`javsp_web/server.py` 有差异；`javsp_web/fnos_bridge/*`、`tasks.py`、`local_preview.py`、`library.py` 两侧字节一致。
- 环境与限制：
  - Windows 10.0.26300 / Python 3.12.10 / Node 24.16.0；无系统 `go`、无 Docker、无 WSL、无 NAS、无真实 Chromium/X11 桌面、无可用外网爬虫侧。
  - Go 使用模块缓存内的工具链 `C:/Users/CRUZ/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.12.windows-amd64`（`GOTOOLCHAIN=local GOPROXY=off`），可离线构建与跑单测。
  - py-final 以 `git archive origin/py-final` 解包到临时目录运行，不切换/改动任何分支。
  - 所有验证均在临时目录克隆数据（独立 `go`/`py` data 副本 + 媒体树），外网统一经黑洞代理 `127.0.0.1:9` 快速失败。
  - 未验证项已在 §5 单列；无法在本机验收的项目保持"未验证"，不当作通过。

## 0. 结论摘要

**半 Go 的主体读路径与已修复项（G1/G2/G3/G5、203/206/207/208、P14、196）在当前基线上成立；但发现 2 个高危启动恢复断链（任务恢复、飞牛中断批次恢复），以及飞牛历史丢失、飞牛并发互斥缺失、既有 minimal 路由降级仍在、预览终态/单飞释放顺序竞态、浏览器桥 scope 契约缺口。**

| 编号 | 严重度 | 分类 | 一句话 | 状态 |
|---|---|---|---|---|
| D1 | **高** | 缺陷 | Go 启动从不调用 `Manager.RecoverInterruptedTasks`：中断的 running/queued 任务既不恢复也不能被 clear-batch/删除清理 | 已复现（失败测试） |
| D2 | **高** | 缺陷 | Go 启动不恢复飞牛 `running` 批次，`status.resume_pending` 恒 false，无 5s 自动续跑 | 已复现（失败测试） |
| D3 | 中 | 缺陷 | Go 无 `fnos_sync_history.json` 写入/读取：`GET /api/fnos-bridge/history` 恒 `{"runs":[]}`，重启后 `last_run` 丢失 | 已复现（失败测试） |
| D4 | 中 | 缺陷（静态确认，运行时未复现） | 手动 `/api/fnos-bridge/run` 与调度/自动同步共用 `runFnosNow` 时无互斥：调度路径不检查 `fnosRunning` | 待补运行时回归测试 |
| D5 | 中 | 既有降级（行为不一致） | G6/G7/G8/G9/G10/G11 六类 minimal 路由仍在（封面浏览器 WS、copy/fetch、封面搜索、系统路径选择、media-* 写回、AI 工具） | 代码 + 部分实测 |
| D6 | 低 | 缺陷/测试卫生 | 预览队列先写 `failed` 终态、后释放影片级 single-flight；Windows 下 `TestAcquirePreviewFilmReleasedOnFailure` 4/5 清理失败 | 已复现（单测 4/5） |
| D7 | 中低 | 契约缺口（静态确认，无真浏览器未验证） | 人工验证经真实桥时 `session.scope`（`go-<hash>`）≠ `discovery:<rand>`，`scopeSession` 匹配不到；依赖 30s reaper/令牌探测兜底 | 文档+代码，运行时未验证 |

有意差异（不得回退）：G12 Sakura 7 路由 + `/api/discovery/plugins` 返回 410（py-final 仍 200）；P14 空挂载不删 durable `library_films`（py-final 仍删除）；207 补简介/补图失败仍由 paired preview 子任务出预览；196 验证恢复整榜后的前端文案与后端 stale 清理；208 Go 未登记 NFO 增量发现与 py-final 203 行为一致；206 clear-batch `skipped` 数组形状一致。

## 1. 方法与"请求真正落到 Go 还是 Python"的落点

1. Go 侧：从当前工作树 `go/` 构建二进制（`go build -o <tmp>/javsp-go.exe .`），以 `-data-dir` 指向 `go` 克隆副本启动。
2. Python 侧：从 `origin/py-final` 解包目录启动 `uvicorn javsp_web.server:app`，`JAVSP_WEB_DATA_DIR` 指向 `py` 克隆副本。
3. 两侧使用相同种子夹具（媒体树 + NFO + `trimmedia.db` + `fnos_sync_state.db` + `tasks.db`/`library_films` + `data/*.json`），分别请求并同时比对 HTTP 响应与 SQLite/JSON 最终副作用；两侧端口与客户端各自独立，因此每条请求落在哪一侧是确定的。
4. 主要聚焦面的落点：

| 能力 | 落到 Go 的实现 | 落到 Python (py-final) 的实现 |
|---|---|---|
| `/api/tasks?view=overview`、`/api/library/*` | `go/internal/httpsrv/library.go` + `wire` | `javsp_web/library.py` + `task_store.catalog()` |
| `/api/tasks` 创建/plan/retry、取消、clear-batch、扫描 | `go/internal/taskscan/*` + `go/internal/tasks/queue.go` + `go/internal/wire/routes.go` | `javsp_web/tasks.py` / `task_scans.py` / `task_store.py` / `server.py` |
| `/api/fnos-bridge/*`（run/status/history/logs/config） | `go/internal/wire/routes.go` + `go/internal/fnos/*` | `javsp_web/fnos_bridge_api.py` + `fnos_bridge/*` |
| `/api/tasks/{id}/preview*` | `go/internal/artwork/routes.go` + `preview.go` | `javsp_web/local_preview.py` |
| `/api/manual-browser*`、桌面 WS | Go `sidecar.ScopeManager` / `ControlHandler` / `DesktopHandler`；生产经 `scripts/go_browser_bridge.py` 转发给 Python `browser_manager`（本审计验证了真实桥） | `javsp_web/browser_manager.py` 进程内直连 |
| 封面/文案/AI 工具等 seam | `go/internal/artwork/*`、`aichat/*`（多数为 nil seam） | `javsp_web/movie_copy*.py`、`image_search*.py`、`ai_tools.py` |

## 2. 缺陷清单（按严重度，含复现/影响/位置/回归测试）

### D1【高】Go 重启不恢复中断/排队任务

- 代码位置：
  - Go 有实现但**无调用者**：`go/internal/tasks/queue.go:949-951` `RecoverInterruptedTasks`（`grep -rn "RecoverInterruptedTasks" go --include='*.go'` 只命中定义与 `queue_test.go`）。
  - 启动装配：`go/internal/wire/app.go:346-362` 创建 `tasks.NewManager`；`go/internal/wire/app.go:481-486` 启动阶段只调用 `ImageSearch.Start()`、`Artwork.StartPreviewRecovery()`、`buildScheduler()`；`Enqueue` 只在 HTTP 创建任务时触发工作协程。
  - Python 基线：`javsp_web/server.py:132` 在导入/启动阶段调用 `recover_interrupted_tasks()`；`javsp_web/tasks.py:4142-4194` 把 queued/running 改回 queued、`recovery_count+1`、写 `recovered_at` 与日志并重新入队，同时清 `image_retry_running` / `google_cover_search_running` 标记。
- 复现：
  - 命令：`python -m pytest -q tests/test_211_halfgo_stability.py -k red_restart`
  - 夹具：`tasks.db` 预置 `status=running` 与 `status=queued` 两条任务后启动两侧服务并读取 DB。
  - 观测：py-final 两条任务 `recovery_count=1`、`recovered_at` 已写、日志含"服务重启…"，随后进入 worker（本夹具路径不存在→ failed）；Go 两条任务仍是 `running` / `queued`，`recovery_count` 为 `None`、无 `recovered_at`、无恢复日志。
- 影响（放大原因）：中断的 `running` 任务在 Go 中既不会恢复，也会被 `DELETE /api/tasks/{id}` 以"仍在运行"拒绝（`go/internal/wire/routes.go:979-990`），`clear-batch` 也会以"任务执行中或排队中，不能清除"跳过（`routes.go:1069-1120` + `tasks/store.go` 的终态判定），形成**无法恢复、无法清理的僵尸行**；同时 `image_retry_running` / `google_cover_search_running` 也不会被复位。
- 修复建议：在 `wire.New` 完成 `app.Tasks`/`app.Manager` 装配后、开始接收请求前调用 `app.Manager.RecoverInterruptedTasks(ctx)`（仅当 `Manager != nil`），恢复顺序在 worker 启动前完成；或把恢复封装进 `NewManager` 的显式 `Start`。补一条对应的 Go 装配级测试（不仅测试 `RecoverInterruptedTasks` 本身）。
- 回归测试：`tests/test_211_halfgo_stability.py::StabilityAuditTests::test_red_restart_recovers_interrupted_tasks_go`（当前基线预期失败，修复后转绿）。

### D2【高】飞牛中断批次启动不恢复，`resume_pending` 恒 false

- 代码位置：
  - `go/internal/fnos/state.go:1075` 有 `RecoverInterrupted()`，但 `grep -rn "RecoverInterrupted" go/internal --include='*.go'` 只命中定义/`state_test.go`，`go/internal/wire/app.go:342-344`、`app.go:814-817` 从未调用。
  - `go/internal/wire/routes.go:1225` 硬编码 `Set("resume_pending", false)`。
  - Python 基线：`javsp_web/server.py:175` 在 lifespan 调用 `fnos_bridge_manager.start()`；`javsp_web/fnos_bridge/manager.py:166-199` 首次启动执行 `sync_state.recover_interrupted()` 并把 `resume_due = time.time()+5`，调度循环随后以 `mode=resume` 续跑；`manager.py:147` 由 `resume_due` 计算 `resume_pending`。
- 复现：`python -m pytest -q tests/test_211_halfgo_stability.py -k fnos_bridge_recovers`；夹具在 `fnos_sync_state.db` 预置 `batches(id='b-crash', status='running')`。
  - 观测：py-final 启动后 `status.resume_pending=True`、`b-crash.status='interrupted'`；Go `resume_pending=False`、`b-crash` 仍为 `running`（且后续运行会再插入一条新 running 批次）。
- 影响：容器重启/崩溃中断的飞牛同步批次不会自动续跑；状态页永远显示"无待恢复"；批次表残留 `running` 行会污染 `last_batch`/增量状态判断。
- 修复建议：Go 启动时对飞牛状态库调用 `RecoverInterrupted()`，把返回的批次转成待恢复调度（至少 5s 后以 resumed 模式执行一次），并在 `status` 上真实计算 `resume_pending`。补 Go 装配级恢复测试。
- 回归测试：`tests/test_211_halfgo_stability.py::StabilityAuditTests::test_red_fnos_bridge_recovers_interrupted_batch_and_keeps_history`。

### D3【中】飞牛同步历史从不落盘，重启后 last_run 丢失

- 代码位置：
  - `go/internal/wire/routes.go:1363-1366`：`fnosHistoryHandler` 注释明确写着 "A3 gap"，恒返回 `{"runs": []}`；`go/internal/fnos/*` 无历史文件读写；`go/internal/wire/routes.go:1188-1228` 的 `last_run` 只来自进程内 `a.fnosLastSummary`，重启即空。
  - Python 基线：`javsp_web/fnos_bridge/history.py` 读写 `data/fnos_sync_history.json`（保留最近 20 次）；`manager.py:339-341` 每次 `run_now` 结束 `append_run`；`manager.py:121-123` 启动后 `history()` 回填 `_last_run`。
- 复现：同 D2 测试；两侧各执行一次真实 `POST /api/fnos-bridge/run {"dry_run":true,"mode":"incremental"}` 并等待完成：
  - 观测：py-final `GET /api/fnos-bridge/history` 返回 1 条；Go 返回 0 条（恒空）。两侧 dry-run 摘要 `found=2/discovered=1` 等业务字段一致，证明请求确实跑完，不是未执行。
- 影响：前端飞牛同步历史页在 Go 版永远为空；重启后无法回看上次同步结果/错误；`last_run` 与 `thumb_audit_status` 重启即消失。
- 修复建议：按 `history.py` 语义在 Go 侧实现 `data/fnos_sync_history.json` 追加读取（最多 20 条、结果最多 200 条），`fnosHistoryHandler` 返回真实记录，`status` 启动时从历史回填 `last_run`。
- 回归测试：同 D2 测试中的 `history >= 1` 断言。

### D4【中】飞牛同步调度/自动队列路径缺少运行互斥

- 代码位置：
  - `go/internal/wire/app.go:734-765` `runFnosNow`：直接 `a.fnosRunning = true`，**没有**"已运行则拒绝/排队"的判断；完成后无条件置 false。
  - 手动入口：`go/internal/wire/routes.go:1289-1325` 有 `a.fnosRunning` 检查并返回 409，仅保护 HTTP 手动并发。
  - 调度/自动入口：`go/internal/tasks/cron.go:453-490` `Tick` → `RunNow(ctx,"scheduled"/"scrape-batch",...)`，以及 scrape 成功回调 `go/internal/wire/app.go:671-676` `QueueAutoSync`；这两条都直接进入 `runFnosNow`，与正在运行的手动同步可重叠。
  - Python 基线：`javsp_web/fnos_bridge/manager.py:291-305` 用 `self._lock` + `self._syncing` 统一拒绝并发 `run_now`，手动/定时/自动全部走同一门。
- 影响：重叠执行会在同一 `fnos_sync_state.db` 上同时 `BeginBatch`/写 `pending`/`entries`，对同一 `trimmedia.db` 并发写（无全局文件锁）增加 `SQLITE_BUSY`/重复发现/状态互相覆盖风险；`fnosRunning` 标志也会被先结束的一方提前清掉。
- 状态：**代码级确认；运行时未稳定复现**（需要 cron 到期/30s 自动合并与手动 run 重叠，本机未做时钟注入）。
- 修复建议：把运行互斥放进 `runFnosNow` 或 `fnos` 服务（`TryStart` 返回 false 时调度保持 due、不消费下次时间），与手动 handler 共用一个 `TryAcquire`；补 Go 并发测试（两个 goroutine 同时进入应只有一个执行，另一个返回未启动）。
- 回归测试：待补（本次只在报告登记；D2/D3 测试文件已提供 fnos 夹具构造函数可复用）。

### D5【中】既往 minimal 路由复核对账（行为不一致仍在，不是"路由存在=一致"）

G 码沿用 `docs/reports/189-full-route-audit.md`。当前基线逐项复核：

| 码 | 路由 | 当前基线 | 证据/位置 | 判定 |
|---|---|---|---|---|
| G1 | `/api/channel-health*` 6 条 | **已修**，与 py-final 响应 JSON 逐字段一致（仅 `generated_at` 秒级时间不同） | `go/internal/wire/routes.go:140-180`、`sidecar/health.go:1041`；隔离测试 `test_route_surfaces...` 实测 | 已对齐 |
| G2 | 渠道探活子进程 PYTHONPATH | **已修**，`RootDir` 使用 `tasks.SidecarRepoRoot` 指向仓库根 | `go/internal/wire/routes.go:182-207` | 已对齐 |
| G3 | 健康 reset 复位 settings | **已修**，`ResetAll` 删除 state/skip 文件并清内存 | `go/internal/sidecar/health.go:1041-1057`；`go/internal/sidecar/health_snapshot_test.go:56` | 已对齐 |
| G5 | 订阅 film/actor 刷新与演员搜索 | **已修**，已装配 `discovery.WebCatalog` | `go/internal/wire/app.go:235-240`、`routes.go:917-956`；`go test ./internal/wire` 全绿 | 已对齐（离线 502 行为与 py 同类） |
| G6 | `WS /api/tasks/{id}/cover/browser` | Go `CoverBrowser == nil` → 503「封面搜索浏览器代理未配置」；未接线 | `go/internal/artwork/routes.go:733-738`、`wire/app.go:398-419` | 仍 minimal（降级） |
| G7 | `POST /api/tasks/{id}/copy/fetch`、译文/抓取 seam | Go 立即 502「未配置文案抓取服务（DMM/FANZA 需要爬虫侧）」；py-final 实际尝试网络后 502「无法连接 DMM/FANZA…」（离线实测） | `go/internal/artwork/copy.go:172`、`wire/app.go:398-419`；隔离测试实测 | 仍 minimal |
| G8 | `POST /api/tasks/{id}/cover/search`、`/cover/google-search` | Go `Search == nil` → 后台搜索恒 failed，候选永远为空 | `go/internal/artwork/covercandidates.go:353-357` | 仍 minimal（代码） |
| G9 | `POST /api/path/select`、`/select-multi` | Go `NativePicker == nil` → 500「当前 Go 服务未提供系统文件选择窗口」；py 桌面会开系统选择器（容器内双方 400） | `go/internal/pathbrowse/routes.go:224` | 仍 minimal（未见 NativePicker 接线） |
| G10 | `PATCH /api/tasks/{id}/metadata`、`PUT /api/tasks/{id}/copy` 的 `media-*` 分支 | 未配置媒体服务器时本地分支可用；media-* 写回 Go 400「未配置媒体服务器」 | `go/internal/artwork/routes.go:828,904`；`artwork/deps.go:60-70` | 仍 minimal |
| G11 | `POST /api/ai/chat` 工具动作 | `wire/app.go:275-285` 未给 `aichat.Deps.Tools` 提供 hooks，写操作只读降级 | `go/internal/aichat/service.go:70-71`、`wire/app.go:275-285` | 仍 minimal |
| G12 | 7 条 `/api/sakura/*` + `GET /api/discovery/plugins` | Go 410 + `X-Javsp-Retired: sakura`；py-final 200（隔离测试实测） | `go/internal/verif/sakura.go:10-18`、`go/internal/javranking/routes.go:233-235` | 有意下线（非缺陷） |

补充：`wire/app.go:398-401` 注释称 "Optional collaborators stay nil (Python parity)"，但 py-final 对 Copy/Search/CoverBrowser/AI Tools 均有真实实现，这些是 **Go 移植缺口而非 Python 对等语义**，建议修正注释并在版本说明中明示降级。

### D6【低】预览队列终态先于影片级 single-flight 释放；Windows 单测清理竞态

- 代码位置：`go/internal/artwork/preview.go:998-1038` `queuePreview` 持有 `acquirePreviewFilm`，后台 goroutine `defer releaseFilm()`；`generatePreview` 在失败路径调用 `previewRecordFailure`（`preview.go:438-462` 立即写 `status=failed`，见 `740/746/753/772/787`）后才返回，defer 才释放影片级锁。`go/internal/artwork/routes.go:959-975` `handlePreviewPost` 忽略 `queuePreview` 的 bool 结果，总是 202 `{"status":"queued"}`（py 同样忽略 `queue()` 返回值，但 Python 无影片级 single-flight）。
- 复现：
  - `cd go && go test ./internal/artwork -run TestAcquirePreviewFilmReleasedOnFailure -count=5` → 4/5 次以 `TempDir RemoveAll cleanup: ... directory is not empty` 失败；测试体 `--- PASS`（断言都过了，是后台 defer/临时目录清理晚于测试返回）。
  - 语义竞态：轮询到 `status=failed` 后立刻再次 POST preview，可能撞上尚未 `releaseFilm()` 的窗口：`queuePreview` 返回 false，但 HTTP 仍回 202 queued，本次点击实际不会启动生成。
- 影响：失败后立刻重试的首次点击可能"假成功"（需再点一次）；测试在 Windows 上不稳定。严重度低（窗口很小）。
- 修复建议：把终态写入移到 `releaseFilm()` 之后（或先释放 single-flight 再写终态），并让测试等待影片锁释放（例如等待 `QueueScrapePreview` 可再次入队）再结束；`handlePreviewPost` 可按 Python 语义保留 202，但建议返回真实排队结果以避免"假成功"。
- 回归测试：建议把现有 `TestAcquirePreviewFilmReleasedOnFailure` 改为轮询影片级释放条件；本审计不修改产品代码，故仅在报告登记与给出复现命令。

### D7【中低】人工验证 + 真实浏览器桥的 scope 契约缺口（未验证运行时）

- 证据：
  - `scripts/go_browser_bridge.py:26-32` 自身文档化的 "Known contract gap"：`VerificationRegistry.scopeSession` 比较 `session["scope"] == rec.Scope`，而桥只收到 token，Python 侧会话 scope 为 `go-<sha256(token)[:16]>`；建议 Go 侧在 fetch payload 传 `scope`。
  - 当前代码仍如此：`go/internal/discovery/verification.go:266-274` 用 `scope = "discovery:"+randomTokenURL(18)` 注册并启动；`go/internal/sidecar/manual_browser.go:586-595` `Start` payload 只有 token/target_url/timeout/cookies/proxy，没有 scope；`verification.go:375-388` `scopeSession` 要求精确匹配；`go/internal/verif` 的完成/取消正常路径靠 `Result(token, jobID)` 与 `closeScope`（令牌经桥探测 Go `/internal/result` 判 403）兜底。
- 影响：真实桥模式下 `scopeSession` 恒 nil → 验证记录无法从 session 侧感知 `viewable`/`needs_interaction`/桌面就绪，取消与桌面展示依赖 job result 与 reaper（`scripts/go_browser_bridge.py` 30s 周期）；最坏情况遗留浏览器会话到 reaper 或 300s 超时。
- 状态：**本机无真实 Chromium/X11/显示服务，运行时未验证**；仅代码/文档确认。修复方向：Go 的 `HTTPBrowserBackend.Start` 透传 scope，桥端 `ensure_scope` 使用该 scope 或让 `VerificationRegistry` 记录桥分配的 scope；并补一条真实桥 + fake session 的契约测试。
- 回归测试：待补（依赖 D2 同类的桥夹具或 Go `wire` 级集成测试）。

### 其他基线差异（非 8092 缺陷，供整合/212 参考）

- `docker-entrypoint.sh`：py-final 有 189-P18 桌面 supervisor bounded respawn、单 owner 让位、就绪门与 `JAVSP_XDESKTOP_CONTROL` 默认导出；main 的 `docker-entrypoint.sh` 仍是旧版单次后台启动（无 respawn/就绪门）。main 的 Go 镜像使用 `docker-entrypoint-go.sh`（已含同等 respawn 逻辑，`tests/test_go_desktop_entrypoint.py` 覆盖），且 workflow 注释说明 main 不再发布 Python 镜像，8090 保持 py-final 线。因此按现部署不构成 8092 回归；若后续用 main 构建 Python 镜像需先合入 P18。
- 基线测试红：`tests/test_task_scans.py::ScanTests::test_smart_plan_returns_a_task_row_before_any_mount_check` 在 py-final 与 main **两侧都失败**（删掉 `preview.jpg` 后第二次 gap plan `created_tasks` 期望 1 实得 0，疑与目录签名/缓存刷新时序或 Windows mtime 分辨率有关）。非半 Go 回归，但属基线既有红灯，建议扫描模块负责人单独定位。

## 3. 历史缺陷正反对照（第二轮要求）

| 历史缺陷 | py-final 实际行为 | 当前 half-Go 行为 | 判定/证据 |
|---|---|---|---|
| 补简介失败仍出预览（207 返工） | Python 是单任务模型（无 paired preview 子任务） | Go：`state=copy/repair` 也建 paired preview 子任务，副本/补图失败不阻塞预览 | **有意增强，不得回退**；`go test ./internal/taskscan -run 'TestGapPlanCopyStateGetsParallelPreviewChild|TestGapPlanRepairStateGetsParallelPreviewChild|TestGapPlanCopyFailureDoesNotBlockParallelPreview'` 全 PASS；`go/internal/tasks/prepare_test.go:306` PASS |
| 未登记 NFO 增量入账（203/208） | 203 已修：有界发现未登记 NFO 并 `HandleNFO` 纠正原始 Video 行 | 208 Go 实现同语义 | **已对齐（有意保留）**；隔离测试 `test_fn_incr_discover_matches_py_final` 两侧逐字段一致：`found/updated/skipped/failed/discovered=1/1/0/0/1`，item 行 `type=Movie/fetch_status=1/status=Released/title/overview/nfo_path` 一致，entries=`succeeded`，第二轮 `discovered/updated/unchanged=0/0/1`；`go test ./internal/fnos -run TestIncrementalDiscoversUnregisteredNFOAndCorrectsRawVideoRow` PASS |
| 批量清除 skipped 类型（206） | `skipped` 为 `[{id,reason}]` 数组 | 206 已修，同为数组 | **已对齐**；隔离测试 `test_clear_batch_skipped_array_matches_py_final` 两侧响应字节语义一致（deleted=1、skipped 含 running/busy/media missing 各自 reason），DB 剩余一致；`go test ./internal/wire -run TestTasksClearBatchSkippedArrayShape` PASS |
| 空挂载不删库（P14） | py-final 仍删除全部 `library_films`（隔离实测 rows 2→0，overview 0） | Go P14：整 root 全 ENOENT 视为挂载不可用，保留 durable 行；挂载恢复后原样服务 | **有意增强（不可回退到 py-final 旧行为）**；隔离测试 `test_empty_mount_keeps_library_go_enhancement_not_rolled_back` 实测 Go rows 2→2、恢复后 overview 2；`go test ./internal/httpsrv -run TestAvailabilityKeepsCatalogWhenMediaRootEmpties` PASS |
| 验证后全榜恢复（196） | py-final 无 196 前端规则（旧快照/旧缓存文案仍在） | Go 196：续取重试/复用 CookieCloud、清除早于验证的刷新失败、前端 `ranking-view.ts` 恢复整榜规则 | **有意增强**；`go test ./internal/discovery -run TestVerificationContinuationRetriesOnceAndImportsCompleteBoard` PASS；前端纯函数测试 main 31 PASS（py-final 对应旧快照测试 21 PASS）。**无真实浏览器 e2e（未验证）** |
| 飞牛断挂载保留记录 | 203 已修：全部 root 不可达保留 entries 并报错 | Go 同语义（`runner.go:1724-1731`） | **已对齐**；`go test ./internal/fnos -run TestRunMountDisconnectedKeepsRecords` PASS；隔离 fnos dry-run 两侧业务摘要一致 |

## 4. 分组验证结果

### 4.1 隔离差分测试（新增，`tests/test_211_halfgo_stability.py`）

运行命令（首次会自动解包 `origin/py-final` 并构建 Go 二进制约 30s）：

```sh
export JAVSP_211_HAR="C:/Users/CRUZ/Downloads/卡顿.har"   # 可选，仅脱敏统计断言
python -m pytest -q tests/test_211_halfgo_stability.py
```

当前基线结果：**6 passed, 2 failed**（两红为预期的 D1/D2+D3 复现；修复后应转绿）：

| 用例 | 结果 | 说明 |
|---|---|---|
| `test_clear_batch_skipped_array_matches_py_final` | PASS | 两侧响应/副作用一致 |
| `test_cancel_and_delete_queued_task_matches_py_final` | PASS | queued/running cancel 200、重复 400、delete cancelled 200，DB 一致 |
| `test_empty_mount_keeps_library_go_enhancement_not_rolled_back` | PASS | Go 保留 / py-final 删除 / 恢复后可用 |
| `test_fn_incr_discover_matches_py_final` | PASS | 两侧 item 行、entries、summary 一致，第二轮幂等 |
| `test_route_surfaces_and_browser_bridge_characterization` | PASS | G1 健康快照字节一致、真实桥 manual-browser 一致、preview status/404 一致、G12 410、G7 502 降级 |
| `test_har_redacted_stats_when_requested` | PASS/SKIP | 设置 `JAVSP_211_HAR` 时校验脱敏统计不变量 |
| `test_red_restart_recovers_interrupted_tasks_go` | **FAIL（预期红）** | D1：Go 不恢复 running/queued 任务 |
| `test_red_fnos_bridge_recovers_interrupted_batch_and_keeps_history` | **FAIL（预期红）** | D2/D3：Go `resume_pending=false`、批次仍 running、history 为空 |

其他实测（同一夹具，只读探针）：
- `POST /api/tasks` 指向不存在目录：两侧均 202 且生成 scan 任务；`POST /api/tasks/plan` 指向不存在目录：两侧均 202；`POST /api/scrape-status` 缺少有效路径：两侧均 400 同文案。失败入口行为一致。
- `GET /api/fnos-bridge/status` 除 D2/D3 字段与调度线程 `running`（Go 用 `-no-scheduler` 时为 false，生产默认启用）外，settings/preflight/incremental 等结构一致。

### 4.2 既有 Go 单测

```sh
export GOROOT="C:/Users/CRUZ/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.12.windows-amd64"
export GOTOOLCHAIN=local GOPROXY=off GOFLAGS=-mod=mod
cd go && "$GOROOT/bin/go.exe" test ./... -count=1
```

结果：21 个包 `ok`、4 个无测试包；仅 `internal/artwork` 失败，原因全部是 D6 的 `TestAcquirePreviewFilmReleasedOnFailure` TempDir 清理（`go test ./internal/artwork -run ... -count=5` 复跑 4 次失败、1 次通过，测试体本身 PASS）。聚焦面单包 `fnos`(115.9s)、`tasks`(32.9s)、`taskscan`(41.1s)、`httpsrv`(15.5s)、`wire`(40.4s)、`browser`(11.5s)、`sidecar`(7.9s)、`discovery`(4.1s)、`verif`(0.9s) 全部 `ok`。

### 4.3 既有 Python 测试（py-final 共享代码）

```sh
PYTHONPATH=.:vendor/JavSP python -m pytest -q \
  tests/test_local_preview.py tests/test_task_scans.py tests/test_task_store.py \
  tests/test_task_store_batch.py tests/test_fnos_incremental.py tests/test_fnos_writes_164b.py \
  tests/test_desktop_lease.py tests/test_browser_reaping.py
```

结果：`1 failed, 214 passed, 7 skipped, 42 subtests passed`（237s）。唯一失败即 §2 的基线既有红灯 `test_smart_plan_returns_a_task_row_before_any_mount_check`（在 py-final 单独复跑同样失败）。其余预览、任务、飞牛增量/写回、桌面租约、浏览器回收套件全绿。

### 4.4 影子对照 `scripts/shadow_compare.py`（旧 B5 基座在当前基线复跑）

```sh
export GOROOT=... GOTOOLCHAIN=local GOPROXY=off GOFLAGS=-mod=mod
PATH="$GOROOT/bin:$PATH" python scripts/shadow_compare.py \
  --work-dir C:/tmp/audit211/shadow --report C:/tmp/audit211/shadow-report.json
```

结果：`pass=47 fail=5 skip=2 (gating_fail=2, gating_skip=2)`。5 条 fail 全部是 `collection.updated_at` 夹具启动时间差 1 秒导致 ETag/304 不一致（`2026-12-19T14:16:20+00:00` vs `:21`），**不是产品语义差异**；其余覆盖真实封面/背景/剧照字节、trimmedia 只读行、任务/规则写副作用、图片搜索 feature 层、数据文件副作用均一致。另 2 条 skip 是 Windows `st_dev/st_ino` 造成的 trimmedia revision 身份差异（注释说明 Linux 严格比对）。建议夹具固定 `updated_at` 时钟以消除假阳性。

### 4.5 前端纯函数测试

- main：`node --experimental-strip-types --disable-warning=ExperimentalWarning --test tests/ranking-restored-view.test.ts tests/ranking-snapshot-toggle.test.ts tests/film-preview.test.ts` → 31 pass。
- py-final：同命令（旧测试集）`ranking-snapshot-toggle.test.ts`、`film-preview.test.ts` → 21 pass。
- 无 `node_modules`/Chromium：**浏览器 e2e（预览二击、全榜恢复截图）未运行，未验证**。

### 4.6 浏览器会话/桥

- 真实启动 `scripts/go_browser_bridge.py`（Python sidecar 进程）并与 Go 8092 口径的 `HTTPBrowserBackend` 对接：
  - bridge `/health` 返回 ok；Go `GET /api/manual-browser` 与 py-final 逐字节一致（`{"sessions":[]}`）。
  - 对不存在会话的 `DELETE /api/manual-browser/{id}`、`POST .../extend`、`POST .../refresh`，Go（经桥）与 py-final 状态码/文案逐字节一致（404）。
- 桌面 supervisor/WS 桌面、真实登录页验证流程、P8 go 浏览器引擎在本环境**未验证**（无 X11/无 Chromium）；D7 的 scope 缺口为静态确认。

## 5. 未验证与限制清单（保持未验收）

1. 真实浏览器/桌面：WebSocket `/api/manual-browser/{id}/desktop`、`/api/tasks/{id}/cover/browser`、人工验证开浏览器/续取/取消、P8 Go 浏览器引擎——无显示服务与 Chromium，未验收。
2. 扫描/刮削联网路径：实际 `python -m javsp` 子进程抓取、CookieCloud、FlareSolverr、外部渠道探活、订阅在线目录刷新——本审计以黑洞代理隔离，只验证失败模式与本地装配。
3. 飞牛图片写入（WebP）与 libwebp 编码差异：差分测试关闭 `sync_artwork` 以避免 Windows 无 `libwebp-dev` 的编码差异；`go test ./internal/fnos` 单测在无 cgo 时按测试桩运行，生产 Linux libwebp 下的字节级图片一致性本机未复测。
4. 8090/8092 真实部署、cgroup/内存、NAS 挂载权限、Docker 入口与桌面 supervisor 真实生命周期——未触碰；属 209/210/212 或授权的部署验证。
5. D4 飞牛调度/自动同步与手动重叠的运行时复现——仅代码确认，未构造确定性重叠场景。
6. 历史 196 全榜恢复的真实浏览器 e2e 与 207 在真实视频/ffmpeg 下的完整执行——仅单测/纯函数验证。
7. 预存基线红灯 `test_smart_plan_returns_a_task_row_before_any_mount_check` 根因未定位（两侧基线均红）。

## 6. 只读 HAR 脱敏统计（`卡顿.har`，仅聚合计数/分位，无原文/URL/标识/标题）

- 文件只读解析：426 条请求，总耗时约 71.7s；全部目标为 Go 8092 宿主（LAN 地址不在此列出）。
- 状态分布：200 = 345，304 = 75，404 = 1，0（`net::ERR_ABORTED`）= 5；资源类型：image 252、fetch 162、script 12；mime：image/jpeg 252、application/json 157、text/javascript 12。
- 体积：transfer 合计 16.73 MB，decoded content 合计 24.98 MB。
- 时间分位（ms）：
  - 全请求（HAR `time`）：p50 111.6 / p95 465.1 / p99 1031.8 / max 1215.8
  - `wait`（TTFB）：p50 60.3 / p95 367.0 / p99 723.2 / max 965.0
  - `blocked`（含队列）：p50 11.9 / p95 220.0 / p99 431.2 / max 1181.8
  - `receive`：p50 3.0 / p95 23.1 / p99 42.9 / max 81.0
- 关键端点（仅 GET，路径模板脱敏）：
  - `/api/tasks` 列表：75 次（73×304 / 2×200），wait p50 13.9 / p95 34.6 / max 965.0（304 等待最大 965ms 即第二轮的慢 304 现象）
  - `/api/tasks/<task>` 详情：21 次（18×200 / 3×aborted），wait p50 392.2 / p95 680.4 / max 933.7；aborted 的 `wait=0`、全部耗时在 `blocked`（760.0 / 1153.9 / 1181.8ms）
  - `/api/tasks/<task>/fanart/0?width=320`：156 次全 200，wait p50 145.5 / p95 325.5 / max 781.3，total transfer 2.28 MB
  - `/api/tasks/<task>/preview`：26 次全 200，wait p50 39.1 / p95 268.8 / max 519.6，decoded 合计 10.94 MB
  - `/api/tasks/<task>/preview/status`：19 次全 200，wait p50 42.0 / p95 274.9
  - `/api/tasks/<task>/backdrop?width=768`：26 次全 200，wait p50 161.2 / p95 315.3
  - `/api/tasks/<task>/cover/0?thumbnail=true`：26 次（24×200 / 2×304），wait p50 57.4 / p95 159.5
  - `/api/tasks/<task>/playback`：21 次（20×200 / 1×404），wait p50 17.1 / p95 41.8
- 重复请求：
  - 21 个不同 task 中 **7 个 task** 各存在 **9 个资源**（backdrop、cover/0、fanart/0..5、preview）被各请求 2 次且两轮 `v` 参数不同：每组 18 次、共 126 次；同资源同 `v` 的重复为 0。说明同批 9 张图在两轮间版本号变化导致二次取图（供 210 对照摘要/版本来源）。
  - 全 HAR 精确同 URL 重复 20 组（+91 次），其中媒体端点集中在上述版本变化组。
- `status=0` 5 条均为 fetch 被中止（3 条 `/api/tasks/<task>`、`/api/discovery/rankings`、`/api/discovery/rankings/first-page`），`wait=0`，不能当作服务端耗时（与第二轮要求一致）。

## 7. 修复顺序与责任模块

1. **P0（任务恢复 D1）** — `go/internal/wire/app.go` 装配启动处调用 `Manager.RecoverInterruptedTasks`（或 `Manager` 显式 Start 内统一做），补装配级 Go 测试；责任：A2 tasks / wire。
2. **P0（飞牛恢复 D2 + 历史 D3）** — `go/internal/wire/app.go` + `go/internal/fnos/state.go` + `routes.go`：启动恢复中断批次、`resume_pending` 真实计算、5s 续跑；实现 `fnos_sync_history.json` 读写并让 `history`/`last_run` 重启可见；责任：A3 fnos / wire。
3. **P1（飞牛互斥 D4）** — `runFnosNow` 与手动 handler 共用 TryAcquire/互斥，调度未启动时不消费下次时间；补并发 Go 测试；责任：A2 tasks + A3 fnos + wire。
4. **P1（浏览器桥 scope D7）** — `sidecar/manual_browser.go` 的 fetch payload 透传 scope（或桥/验证注册表对齐），加真实桥契约测试；责任：A4 sidecar + discovery/verif。
5. **P1（预览释放顺序 D6）** — `artwork/preview.go` 终态写入与 `releaseFilm` 顺序、`handlePreviewPost` 返回真实排队结果或保持语义可预期，修 `TestAcquirePreviewFilmReleasedOnFailure` 清理竞态；责任：A3 artwork。
6. **P2（既有 minimal D5）** — 按业务优先级补 G6/G7/G8/G9/G10/G11 seam 或在前端/文档明确标记降级；修正 `wire/app.go:398` "Python parity" 误导注释；责任：A3 artwork / A4 aichat / wire / 协调者排期。
7. **文档/整合** — 若需用 main 的 Python 镜像，合入 py-final P18 的 `docker-entrypoint.sh`（当前 8090 走 py-final，不影响 8092）；排查基线既有红灯 `test_smart_plan_returns_a_task_row_before_any_mount_check`；给 `shadow_compare.py` 夹具固定时间基线消除假阳性。

## 8. 复现命令与变更文件

- 新增测试：`tests/test_211_halfgo_stability.py`（隔离、可跳过、失败红测为预期）
- 报告：`docs/reports/211-halfgo.md`
- 关键命令：
  - Go 工具链（模块缓存）：`export GOROOT="C:/Users/CRUZ/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.12.windows-amd64" GOTOOLCHAIN=local GOPROXY=off GOFLAGS=-mod=mod; PATH="$GOROOT/bin:$PATH"`
  - 隔离差分：`python -m pytest -q tests/test_211_halfgo_stability.py`
  - Go 全量：`cd go && "$GOROOT/bin/go.exe" test ./... -count=1`
  - Python 选定套件：见 §4.3
  - 影子对照：见 §4.4
  - 预览 flake：`cd go && "$GOROOT/bin/go.exe" test ./internal/artwork -run TestAcquirePreviewFilmReleasedOnFailure -count=5`
- 未修改任何 Go/Python 产品代码、未推送主线、未改 `go-full`、未访问 NAS。