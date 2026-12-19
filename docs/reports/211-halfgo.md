# 211 · 半 Go 稳定性审计（origin/main 对照 origin/py-final）

- 性质：**只读审计 + 隔离回归测试**。未改产品代码、未合并主线、未改 `go-full`、未触碰 NAS/线上环境；仅新增本报告与 `tests/test_211_halfgo_stability.py`。
- 基线（开工时冻结）：
  - 半 Go / 共同基线：`origin/main @ 6d84604dce9b45226d434b1a9f84daaf1e5c90b7`（工作分支 `cruz0407/halfgo-211` 起点）
  - Python 基线：`origin/py-final @ f68dc76c9af53253aa907a08f66b0e68d73dbb57`
  - merge-base：`f6dc4bfef6abd7588d877e7b183664df7c4b6da4`
  - 基线差：main 相对 merge-base 新增/修改 635 个文件（596 A / 33 M / 6 D，主体是 Go 与报告）；py-final 独有 3 个未入 main 的提交（203 飞牛增量发现、189-P17、189-P18）。共享 Python 文件只有 `javsp_web/artwork.py`、`javsp_web/server.py` 有差异；`javsp_web/fnos_bridge/*`、`tasks.py`、`local_preview.py`、`library.py` 两侧字节一致。
- **实施状态（本分支后续提交）**：D1（普通任务启动恢复）、D2（飞牛中断批次自动续跑）、D3（历史/last_run 持久化恢复）、D4（手动/定时/续跑统一互斥）已实施并通过真实强杀/二次重启/受控锁/旧库兼容回归；D5（G6–G11 降级）、D6（预览释放顺序）、D7（浏览器桥 scope）不在本次修复范围，保留原审计结论。实现细节、验收结果与证据见 §10 与 `docs/reports/211-fix-evidence.txt`。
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
| D1 | **高** | 缺陷 | Go 启动从不调用 `Manager.RecoverInterruptedTasks`：中断的 running/queued 任务既不恢复也不能被 clear-batch/删除清理 | **已修复（§10）**：启动恢复接入，真实强杀/二次重启通过 |
| D2 | **高** | 缺陷 | Go 启动不恢复飞牛 `running` 批次，`status.resume_pending` 恒 false，无 5s 自动续跑 | **已修复（§10）**：启动恢复 + 5s 自动续跑 |
| D3 | 中 | 缺陷 | Go 无 `fnos_sync_history.json` 写入/读取：`GET /api/fnos-bridge/history` 恒 `{"runs":[]}`，重启后 `last_run` 丢失 | **已修复（§10）**：历史持久化 + last_run 恢复 |
| D4 | 中 | 缺陷 | 手动 `/api/fnos-bridge/run` 与调度/自动同步共用 `runFnosNow` 时无互斥：调度路径不检查 `fnosRunning` | **已修复（§10）**：统一 TryStart 互斥，受控重叠复测无重叠 |
| D5 | 中 | 既有降级（行为不一致） | G6/G7/G8/G9/G10/G11 六类 minimal 路由仍在（封面浏览器 WS、copy/fetch、封面搜索、系统路径选择、media-* 写回、AI 工具） | 代码 + 部分实测 |
| D6 | 低 | 缺陷/测试卫生 | 预览队列先写 `failed` 终态、后释放影片级 single-flight；Windows 下 `TestAcquirePreviewFilmReleasedOnFailure` 4/5 清理失败 | 已复现（单测 4/5） |
| D7 | 中低 | 契约缺口（静态确认，无真浏览器未验证） | 人工验证经真实桥时 `session.scope`（`go-<hash>`）≠ `discovery:<rand>`，`scopeSession` 匹配不到；依赖 30s reaper/令牌探测兜底 | 文档+代码，运行时未验证 |

有意差异（不得回退）：G12 Sakura 7 路由 + `/api/discovery/plugins` 返回 410（py-final 仍 200）；P14 空挂载不删 durable `library_films`（py-final 仍删除）；207 补简介/补图失败仍由 paired preview 子任务出预览；196 验证恢复整榜后的前端文案与后端 stale 清理；208 Go 未登记 NFO 增量发现与 py-final 203 行为一致；206 clear-batch `skipped` 数组形状一致。

## 1. 方法与"请求真正落到 Go 还是 Python"的落点

1. Go 侧：从当前工作树 `go/` 构建二进制（`go build -o <tmp>/javsp-go.exe .`），以 `-data-dir` 指向 `go` 克隆副本启动。
2. Python 侧：从 `origin/py-final` 解包目录以生产入口 `python -m javsp_web.server` 启动（等价 `app_supervisor` 的子进程命令），`JAVSP_WEB_DATA_DIR` 指向 `py` 克隆副本。Go 侧二进制参数与 `docker-entrypoint-go.sh` 一致；Windows 无法直接执行 POSIX 入口脚本（见 §9.1）。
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
- 状态：**已复现并已修复**（受控阻塞 + 每分钟 cron 对齐见 §9.4；统一 `tryStartFnosRun` 互斥后 §10 复测无重叠）。
- 修复建议：把运行互斥放进 `runFnosNow` 或 `fnos` 服务（`TryStart` 返回 false 时调度保持 due、不消费下次时间），与手动 handler 共用一个 `TryAcquire`；补 Go 并发测试（两个 goroutine 同时进入应只有一个执行，另一个返回未启动）。
- 回归测试：`test_red_d4_manual_and_scheduled_do_not_overlap` 已改为断言"无重叠/调度延后"并先在基线验证失败、修复后通过（§10）；Go 单测 `TestFnosSchedulerResumePriorityAndRetry` 覆盖 resume/cron 优先级与 due 不吞。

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

修复前基线结果（2026-12-19 复跑，设置 `JAVSP_211_HAR`）：**7 passed, 2 failed**（两红为预期的 D1/D2+D3 复现；修复后为 10 passed，见 §10）：

| 用例 | 结果 | 说明 |
|---|---|---|
| `test_clear_batch_skipped_array_matches_py_final` | PASS | 两侧响应/副作用一致 |
| `test_cancel_and_delete_queued_task_matches_py_final` | PASS | queued/running cancel 200、重复 400、delete cancelled 200，DB 一致 |
| `test_empty_mount_keeps_library_go_enhancement_not_rolled_back` | PASS | Go 保留 / py-final 删除 / 恢复后可用 |
| `test_fn_incr_discover_matches_py_final` | PASS | 两侧 item 行、entries、summary 一致，第二轮幂等 |
| `test_route_surfaces_and_browser_bridge_characterization` | PASS | G1 健康快照字节一致、真实桥 manual-browser 一致、preview status/404 一致、G12 410、G7 502 降级 |
| `test_har_redacted_stats_when_requested` | PASS/SKIP | 设置 `JAVSP_211_HAR` 时校验脱敏统计不变量 |
| `test_red_restart_recovers_interrupted_tasks_go` | 基线 FAIL → 修复后 PASS | D1：真实强杀 gap 任务后恢复/标志/无重复（§9.2/§10） |
| `test_red_fnos_bridge_recovers_interrupted_batch_and_keeps_history` | 基线 FAIL → 修复后 PASS | D2/D3：真实强杀飞牛 run 后恢复/续跑/历史/last_run（§9.3/§10） |
| `test_red_d4_manual_and_scheduled_do_not_overlap` | 基线 FAIL → 修复后 PASS | D4 受控 SQLite 排他锁 + 每分钟 cron：基线 Go 并发两个 running 批次；修复后要求无重叠/串行交付（§9.4/§10） |
| `test_old_db_compatibility_recovery` | 修复后 PASS | 旧 tasks.db 三列 + 旧 fnos state 无 artwork/有 running 批次：迁移、恢复、续跑一次、无重复（§10） |
| `test_cancel_and_delete_queued_task_matches_py_final` | PASS | queued/running cancel 200、重复 400、delete cancelled 200，DB 一致 |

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
5. D4 飞牛手动/定时重叠已用受控阻塞复现（§9.4）；自动同步（scrape 后 30s 合并）与手动重叠、以及修复后的并发验收仍未验证。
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
3. **P1（飞牛互斥 D4，已受控复现）** — `runFnosNow` 与手动 handler 共用 TryAcquire/互斥，调度未启动时不消费下次时间；补并发 Go 测试并翻转 §9.4 断言；责任：A2 tasks + A3 fnos + wire。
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

## 9. 第二轮加深：真实入口中断/重启、D4 受控阻塞、红测断言与修复验收

### 9.1 真实入口与隔离边界

- **Go 入口**：从当前树构建的 Go 二进制，启动参数与 `docker-entrypoint-go.sh` 最终 `exec "$app_dir/javsp-go"` 相同（`--data-dir/--web-dir/--vendor-dir/--novnc-dir/--python/--deployment` 等价项；测试按场景带/不带 `-no-scheduler`，不带时为完整后台调度）。崩溃模拟用 `taskkill /F /T` 强杀整个进程树（等价 OOM/`kill -9`，无优雅退出）。
- **Python 入口**：`python -m javsp_web.server`（`app_supervisor.py:185` 生产子进程命令；`server.py` 导入阶段执行 `recover_interrupted_tasks()`，lifespan 执行 `fnos_bridge_manager.start()`）。不再用测试专用的 `uvicorn` CLI。
- **未直接执行的入口层**：本机为 Windows 无 `/app`、无 Docker、无 Xvfb/x11vnc/noVNC、无 Linux `id/update-ca-certificates`，无法原样运行 `docker-entrypoint-go.sh` / `docker-entrypoint.sh` 的 X 桌面与容器初始化段；入口脚本的桌面/进程契约由既有 `tests/test_go_desktop_entrypoint.py` 与实启 `scripts/go_browser_bridge.py` 覆盖，本报告将"容器入口脚本实跑"列为未验证（§9.7）。
- **受控阻塞**：测试进程对 `trimmedia.db` 执行 `sqlite3 BEGIN EXCLUSIVE`（Go/Python busy_timeout 均为 15s，实际持有 4–9s 即释放或强杀，不会触发超时），用于把运行稳定卡在 `BeginBatch` 之后、trim 写入之前，保证崩溃/重叠窗口可重复。
- 两侧夹具仍是独立数据副本 + 媒体树克隆 + 黑洞代理；所有断言比对 HTTP 响应、`tasks.db`/`task_logs`/`library_films`、`fnos_sync_state.db`（batches/entries）与 `trimmedia.db` 最终副作用。

### 9.2 D1 真实中断/重启（任务：gap plan 被强杀）

夹具：352 部完整影片（2 个种子 + 350 个完整 BULK 目录，含 NFO/封面/背景/预览；scanner.minimum_size 在夹具默认预设中降为 1B），`POST /api/tasks/plan` 启动只读缺口计划；另插入 4 条"应终止/不应重跑"保护行（`image_retry_running=true` 的 failed、`google_cover_search_running=true` 的 failed、cancelled、succeeded）。

| 阶段 | py-final（Python 基线） | Go（半 Go 当前基线） |
|---|---|---|
| 强杀前 | `status=running`，`started_at` 已写、`finished_at=null` | 同左（轮询 DB 确认两侧都在运行后同时强杀） |
| 强杀后（崩溃残留） | `status=running`，`finished_at=null` | 同左 |
| 重启 #1 后任务 | 恢复并完成：`status=succeeded`、`recovery_count=1`、`recovered_at` 已写、`task_logs` 含"服务重启，正在重新排队并恢复刮削任务"；任务总数 7 → 无重复子任务（gap 创建 0 个子任务） | **仍 `status=running`、`recovery_count=None`、无 `recovered_at`**；`GET /api/tasks/{id}` 200 仍显示 running；`DELETE /api/tasks/{id}` 400「任务不存在或仍在运行，请先停止任务」；`clear-batch` 200 `deleted=0`、skipped 原因「任务执行中或排队中，不能清除」 |
| 重启 #1 标志行 | `guard-img` 保持 failed、`image_retry_running` 清为 false、日志含"服务重启，图片下载已中止，可重新下载"；`guard-google` 保持 failed、`google_cover_search_running` 清为 false、`google_cover_search_status=failed`；cancelled/succeeded 不变 | 两个运行标志仍为 true（未清理） |
| 重启 #2（幂等） | 已完成任务仍 `succeeded`、`recovery_count` 仍为 1、无新子任务；cancelled/succeeded 保护行不变 → **正常续跑只执行一次，终态行不重复执行** | 任务仍卡在 running（无重复执行，但也无恢复） |

结论：`running/queued`（崩溃残留）属于"应续跑"；`cancelled/succeeded/failed` 属于"应终止、不得重跑"；`image_retry_running` / `google_cover_search_running` 属于"应终止并复位标志"。py-final 全部符合；Go 在 D1 修复前全部缺失，且僵尸行无法通过删除/批量清除清理，是本次最高优先级缺陷。

### 9.3 D2/D3 真实中断/重启（飞牛增量：受控阻塞后强杀）

夹具：1 部未登记 NFO 的影片 + 原始 Video 行 + 增量基线状态（同 203/208 形态）；两侧 `trimmedia.db` 由测试进程 `BEGIN EXCLUSIVE` 锁住；`POST /api/fnos-bridge/run {"mode":"incremental"}` 后两侧都执行了 `BeginBatch`（状态库出现 `batches.status=running`），随后强杀进程树并释放锁。

| 阶段/字段 | py-final | Go（当前基线） |
|---|---|---|
| 强杀后状态库 | 1 条 batch `manual/incremental/running` | 同左 |
| 重启后立即 | `resume_pending=true`；旧 batch 被标记 `interrupted`（1 条） | `resume_pending=false`；旧 batch 仍 `running`（`resumed=0`） |
| 5s 自动续跑 | 以 `mode=resume, resumed=1` 新建批次并完成；`status.last_run.mode="resume"`、`resumed=true`；`GET /api/fnos-bridge/history` 返回 ≥1 条 | 等待 7s 后**仍无**续跑批次；`last_run=null`；history `runs=[]` |
| 最终业务副作用 | `trimmedia.db` 条目纠正为 `type=Movie/status=Released/fetch_status=1`；`entries` 恰 1 条 `succeeded`；batches 共 2 条（旧 interrupted + 新 resumed completed），无重复执行 | 条目仍 `type=Video`、`entries=[]`；batches 仅旧 running |
| 正常续跑/应终止判定 | 旧批次保留 `interrupted` 审计、新批次 `resumed=1` 是正常续跑；终态 entries 不会重复处理（第二轮增量 `unchanged` 幂等见 §3/§4.1） | 旧批次永久 running；若再次手动 run 会新增 batch，旧行残留并污染 `last_batch` |

两项红测的 D2/D3 断言汇总（Go 侧 7 项不满足；py-final 侧全部通过）：`resume_pending` 为 true、旧批次为 `interrupted`、存在 `resumed=1` 续跑批次、条目被纠正为 Movie、entries 为 succeeded、history ≥1、`last_run.mode=resume`。

### 9.4 D4 受控阻塞验证（手动 run 与定时 cron 重叠）

- 夹具：`fnos_bridge.json` `enabled=true`、`cron="* * * * *"`、增量基线已建立；两侧 `trimmedia.db` 在手动 run 前被测试进程 `BEGIN EXCLUSIVE` 锁住。
- 时间对齐：服务器启动后等到"下一分钟边界前 4 秒"发起两侧手动 `POST /api/fnos-bridge/run`（均 200 `started=true`）；锁保持到观察到重叠（最晚边界后 7s），全程 <10s < busy_timeout 15s。
- 观测（以同一轮为例）：
  - **Go**：手动 run 约 5.56s 后（分钟边界后的首次调度 tick）`GET /api/fnos-bridge/status` 显示 `syncing=true, current_mode="scheduled"`；状态库同时存在两条 `running` 批次：`("manual","running")` 与 `("scheduled","running")`；`/api/fnos-bridge/logs` 出现两条"开始…同步"（手动 + 定时）。释放锁后：manual 批次运行 5.25s；scheduled 批次 `started_at` 比 manual `finished_at` 早 **0.23s**（并发重叠），两条批次均 `completed`、各扫描同一批 2 个候选（`total=2, skipped=2` 重复扫描），Go history 仍 0（同时印证 D3）。
  - **py-final**：同一时刻 `current_mode="manual"`、仅 1 条 `("manual","running")`，日志只有 1 条"开始…同步"；调度 tick 调 `run_now(mode="scheduled")` 因 `_syncing` 为 true 返回未启动，不推进 `_next_run`；释放锁后手动完成（约 5.7s），定时批次在其后才开始（日志/批次时间顺序串行），history 累计 2 条。
- 结论：D4 从"静态疑点"升级为"受控复现缺陷"：Go 的手动与定时路径可以同时在两个 goroutine 中执行 `fnos.RunOnce`，存在并发写 `fnos_sync_state.db`/`trimmedia.db`、重复扫描与状态覆盖风险；py-final 通过统一 `_syncing` 门实现串行与延后（正常续跑/顺延，不丢 due）。
- 测试：基线时该用例以缺陷特征化通过；实施修复时先改为断言"无重叠/调度不丢"并验证基线失败，修复后通过（§10.2/证据文件 §1）。

### 9.5 两项红测断言与输出（修复前基线证据）

复现命令：

```sh
python -m pytest -q tests/test_211_halfgo_stability.py -k red_ --tb=short
# 2026-12-19 本机输出：2 failed, 7 deselected in 54.09s
```

**红测 1** `test_red_restart_recovers_interrupted_tasks_go`（真实强杀 gap 任务 + 两次重启）：

- py-final 断言全部通过（succeeded / recovery_count=1 / recovered_at / task_logs 服务重启 / 任务数 7 无重复子任务 / 标志清除 / 终态不重跑 / 第二次重启 recovery_count 仍 1）。
- Go 断言失败清单（实际输出，已去除控制台 GBK 乱码与超长 API body）：
  1. `gap task not recovered: status=running recovery_count=None`（API `GET /api/tasks/{id}` 仍返回 `status: "running"`、`finished_at: null`）
  2. `missing recovery_count=1: None`
  3. `missing recovered_at`
  4. `image_retry_running flag not cleared on restart`
  5. `google_cover_search_running flag not cleared on restart`
  6. `stuck running row cannot be deleted/cleared: delete=400:{"detail":"任务不存在或仍在运行，请先停止任务"} clear=200:{"deleted":0,"deleted_ids":[],"skipped":[{"id":"...","reason":"任务执行中或排队中，不能清除"}]}`

**红测 2** `test_red_fnos_bridge_recovers_interrupted_batch_and_keeps_history`（真实强杀飞牛增量 + 重启 + 等 5s 续跑）：

- py-final 断言全部通过（resume_pending=true、旧批次 interrupted、resume 批次 `mode=resume/resumed=1/completed`、item=Movie/Released、entries=succeeded、history≥1、last_run.mode=resume、batches=2）。
- Go 断言失败清单（实际输出）：
  1. `status.resume_pending is false after an interrupted batch`
  2. `interrupted batch not recovered/resumed: [["manual", "running", 0]]`
  3. `no resumed batch after restart`
  4. `item row not corrected after resume: type=Video`
  5. `entries not succeeded: []`
  6. `history is empty after crash/restart/resume`
  7. `status.last_run missing resume record: None`

全量隔离套件结果（修复前，含 D4 结构特征化与 HAR 断言）：`2 failed, 7 passed in 98.39s`（两红即上述两项；D4 用例通过；`test_har_redacted_stats_when_requested` 通过）。控制台中文为 GBK 乱码仅显示问题，断言文本来自 UTF-8 测试源码。

> 修复后同一命令及新增旧库兼容用例的结果为 **10 passed**（见 §10）。

### 9.6 G6–G11 中文影响（用户可见）

| 码 | 路由/功能 | 中文影响（相对 py-final） | 现有替代/现状 | 建议优先级 |
|---|---|---|---|---|
| G6 | `WS /api/tasks/{id}/cover/browser` | 任务详情的「浏览器搜封面」不可用：Go 直接 503「封面搜索浏览器代理未配置」，前端无法打开内置浏览器取封面；Python 可拉起真实浏览器会话 | 只能本地候选/上传封面；属功能缺失 | P2（若要恢复浏览器搜封面，需把 CoverBrowser 接到现有桌面/桥会话） |
| G7 | `POST /api/tasks/{id}/copy/fetch`（及译文/译文抓取 seam） | 「抓取文案/补简介」不可用：Go 立即 502「未配置文案抓取服务（DMM/FANZA 需要爬虫侧）」；Python 会真实请求来源（离线时才 502 网络错误）。用户会看到"未配置"而不是真实抓取结果，文案翻译/补齐链路降级 | 只能使用本地已有简介；copy 保存分支可用 | P2（接 movie_copy 桥或明确 UI 禁用） |
| G8 | `POST /api/tasks/{id}/cover/search`、`/cover/google-search` | 「在线找封面」表面 202 已排队，后台搜索恒 failed、候选列表永远为空；用户等待后无结果，属静默失败体验 | 仅手动上传封面 | P2（接爬虫搜索 runner；未接前返回明确失败而不是伪排队） |
| G9 | `POST /api/path/select`、`/select-multi` | 桌面端「浏览…选择目录」弹不出系统文件夹选择窗：Go 返回 500「当前 Go 服务未提供系统文件选择窗口」；Python 桌面可弹原生选择器（容器内双方 400） | 可用页面内路径浏览器 `/api/path/browse` | P2（桌面壳接 NativePicker；或统一引导到网页路径浏览器） |
| G10 | `PATCH /api/tasks/{id}/metadata`、`PUT /api/tasks/{id}/copy` 的 `media-*` 分支 | Emby/Jellyfin 媒体库影片可查看/可播放，但保存元数据/文案回媒体服务器时返回 400「未配置媒体服务器」；管理员会误以为"没配置媒体服务器"而非"写回未移植" | 本地影片可编辑保存 | P2（接 mediaservers 写回，或对 media-* 明确提示仅本地可编辑） |
| G11 | `POST /api/ai/chat` 工具动作 | 开启 AI 后对话只能只读建议，无法真正创建任务、修改元数据、测试爬虫、查询番号/写配置；工具调用静默降级或不可执行，用户以为 AI 已执行 | 手工在界面完成操作 | P2（接 aichat Tools hooks；未接前在回复中明确告知不能执行） |

说明：上述 6 项在 py-final 均有真实实现（G12 Sakura 除外，G12 是有意下线）；严重度按"用户可见功能缺失/误导"定为中，建议在修复 P0/P1 后按业务需求排序补齐，并在未补齐前修正 `wire/app.go:398` 的"Python parity"误导注释与前端降级提示。

### 9.7 覆盖分母与未测范围

| 维度 | 分母 | 本次覆盖/结果 | 未覆盖或边界 |
|---|---|---|---|
| 冻结路由表 | **231** 条（GET 91 / POST 89 / PUT 27 / DELETE 18 / PATCH 4 / WEBSOCKET 2，`go/internal/httpsrv/routes_table.go`） | 隔离套件本轮 live 约 20 个方法+路径模板（见 §4.1/§9.2-9.4）；G1–G12 逐条代码复核；既有 189 审计为 231/231 全量回放基线；shadow_compare 修复后 52 pass / 0 fail | 2 条 WS 未做真实握手；约 200+ 非重点路由本轮未重新 live（依赖既有 189 审计与 shadow 对照） |
| Go 单测 | **974** 个 `func Test*`，22 个 `go/internal` 包（414 个 .go） | `go test ./... -count=1`：21 包 ok + 4 无测试包；失败仅 D6 Windows 清理与受负载影响的 speedup 用例（单跑 3.7x PASS），受影响包重跑全绿（§10.3） | 生产 Linux cgo/libwebp 编码差异；Windows-only 测试行为 |
| Python 选定套件 | 8 个测试文件 / 215 用例 + 42 subtests | `1 failed, 214 passed, 7 skipped`（唯一红为 py-final/main 两侧既有 `test_task_scans` 用例） | 其余 Python 测试文件；真实浏览器 e2e |
| 新隔离套件 | **10** 用例（`tests/test_211_halfgo_stability.py`） | 修复后全量：**10 passed**（248.13s）；含真实强杀/二次重启、D4 无重叠、旧库兼容、HAR 脱敏断言 | 真实浏览器/桌面、联网爬虫、Docker 入口未测 |
| 聚焦域 | 7 域（minimal 路由 / scan / tasks / fnos sync / preview / browser session / empty mount） | 7/7 均有实测或代码+单测；历史 5 项正反对照全部有证据（§3） | 真实 Chromium/桌面与联网爬虫侧 |
| 历史对照 | 5 项（补简介失败仍出预览、未登记 NFO 入账、clear-batch skipped、空挂载不删库、验证后全榜恢复） | 5/5 有 Go 单测或双侧 live 证据（§3） | 196 真浏览器 e2e；207 真实视频 ffmpeg 全流程 |
| HAR 脱敏统计 | 426 条请求 | 状态/资源类型/体积/时间分位/重复组/端点模板全部统计（§6） | 未取得 HAR 原始时间线逐请求日志，不输出原文/URL/标题 |

未测范围（保持未验收）：真实浏览器与桌面（WebSocket 桌面、cover/browser WS、人工验证完整浏览器流程、196 真浏览器截图）；联网扫描/刮削/订阅/CookieCloud/FlareSolverr/渠道探活；真实 Docker 镜像与 `docker-entrypoint*.sh` 桌面/Xvfb/supervisor 生命周期；8090/8092 线上部署、NAS 挂载/权限、cgroup 内存；WebP/libwebp 图片写入字节一致性；前端浏览器 e2e（无 node_modules/Chromium，仅纯 TS 单测 31+21 通过）；Linux 专用 st_dev/st_ino revision 严格相等（Windows shadow skip 2 条）。

### 9.8 分优先级最小修复方案与验收用例

> 其中 D1、D2+D3、D4 已按本表最小方案实施并验收（§10）；D7、D6、G6–G11 仍未在本次改动范围。

| 优先级 | 缺陷 | 最小改动（责任模块） | 验收用例（修复后必须全绿） |
|---|---|---|---|
| **P0-1** | D1 任务恢复 | `go/internal/wire/app.go` 在 `tasks.NewManager` 装配后、启动 scheduler/接收请求前调用 `app.Manager.RecoverInterruptedTasks(ctx)`（仅 Manager != nil）；恢复顺序放在 worker 启动前；不改队列算法（`tasks/queue.go` 已有实现）（A2 tasks + wire） | A1 强杀运行中 gap/scan 任务→重启：running/queued 变 queued/恢复并最终终态，`recovery_count=1`、`recovered_at`、`task_logs` 含服务重启；A2 `image_retry_running`/`google_cover_search_running` 复位并写冻结中文日志；A3 cancelled/succeeded/failed 不重跑；A4 连续第二次重启 `recovery_count` 不增、无重复子任务/副作用；A5 `test_red_restart...` 转绿且不再出现 DELETE 400/clear-batch skipped |
| **P0-2** | D2 + D3 飞牛恢复/历史 | `go/internal/wire/app.go` 启动调用 `fnos.NewState(...).RecoverInterrupted()`，对返回批次设置 5s 后 `mode=resume` 调度（`RunOptions.Resumed=true`）；`routes.go:1225` 由 `resume_due` 计算 `resume_pending`；按 `javsp_web/fnos_bridge/history.py` 实现 `data/fnos_sync_history.json` 追加/读取（上限 20 条、results 上限 200），`fnosHistoryHandler` 返回真实记录，status 启动时从历史回填 `last_run`（A3 fnos + wire） | B1 受控锁强杀飞牛 run→重启：`resume_pending=true`、旧批次 `interrupted`、5s 后出现 `mode=resume/resumed=1` 批次并完成、`last_run.mode=resume`、history ≥1；B2 条目只纠正一次、entries 仅 1 条 succeeded、batches 恰 2 条（无重复执行）；B3 再次重启不重复续跑；B4 history 文件持久化包含 dry-run/正常 run 且上限 20；B5 `test_red_fnos...` 与 dry-run history 断言转绿 |
| **P1-1** | D4 飞牛运行互斥 | 在 `fnos.BridgeManager`/wire 增加统一 `TryStart`（`a.fnosMu` 下检查 `fnosRunning`），`runFnosNow` 与 `fnosRunHandler` 共用；调度 tick 收到未启动时不推进 `next_run`/`autoDue`（保持 due 顺延，不丢同步）；不要仅靠文件锁（A2 tasks + A3 fnos + wire） | C1 §9.4 受控锁 + 每分钟 cron：Go 同时只 1 条 running 批次，定时批次在手动完成后才开始，无重叠 `started_at/finished_at`；C2 定时 due 不丢失（手动结束后自动执行一次，且只一次）；C3 手动/手动仍第二个 409；C4 翻转后的 D4 用例与新增 Go 并发单测通过 |
| **P1-2** | D7 浏览器桥 scope | `go/internal/sidecar/manual_browser.go` 的 `Start` payload 透传 scope（`sidecar.ScopeManager`/`VerificationRegistry` 传入）；桥 `go_browser_bridge.py:ensure_scope` 使用该 scope（或验证注册表记录桥 scope）；保持 token/预算语义不变（A4 sidecar + discovery/verif） | D1 真实桥 + fake/真实浏览器验证：`scopeSession` 能匹配会话，`viewable/needs_interaction/phase` 可见；D2 `closeScope(rec.Scope)` 立即关闭对应桥会话（不等 30s reaper/300s 超时）；D3 现有 manual-browser 合同测试与桥 self-test 全绿 |
| **P1-3** | D6 预览终态/释放顺序 | `artwork/preview.go`：先释放影片级 single-flight 再写 `failed` 终态（或终态写入后显式释放再返回，保证状态可见即可重试）；`routes.go:959` 可保留 202 但建议按真实排队结果返回/记录；测试改为等待影片锁释放条件（A3 artwork） | E1 失败后立即重新 `POST /preview` 必启动新生成，不出现"202 但未生成"；E2 `go test ./internal/artwork -run TestAcquirePreviewFilmReleasedOnFailure -count=20` 在 Windows/macOS/Linux 全绿且无 TempDir 清理失败；E3 成功/失败/取消状态与 py-final 合同字段一致 |
| **P2** | G6–G11 既有降级 | 按业务排序逐项接 seam 或明确禁用：G6 CoverBrowser 接桌面/桥；G7 Copy/Translate 接 Python movie_copy 桥（模式同 manual-browser 桥）；G8 封面搜索接 crawler runner，未接前 202 改明确失败；G9 NativePicker 接桌面壳或统一引导网页浏览器；G10 mediaservers 写回接口（未配置仅在确实未配置时 400）；G11 aichat Tools hooks 接真实动作；同时修正 `wire/app.go:398` "Python parity" 注释（A3 artwork / A4 aichat / wire / 协调者） | F1 G6 授权会话 WS 101/403 与 py-final 一致或明确 503 降级提示；F2 G7 离线 502 文案与 py-final 同源、在线 fixture provider 成功；F3 G8 缺封面任务 202→候选非空/真实失败态；F4 G9 容器 400 与桌面选择器行为对齐；F5 G10 Emby fixture 写回 200、未配置才 400；F6 G11 AI 工具在隔离夹具中真实创建任务/改元数据并留审计日志；F7 每项在 `wire/app.go` 注释与前端提示同步标注 |
| **P2/整合** | 文档/既有红灯 | 合入 py-final P18 到 main 的 `docker-entrypoint.sh`（仅在 main 需要构建 Python 镜像时）；定位 `test_smart_plan_returns_a_task_row_before_any_mount_check` 在两侧都红的原因；给 `shadow_compare.py` 夹具固定 collection 时间基 | G1 main Python 入口脚本具备 supervisor respawn/就绪门（若启用）；G2 `test_task_scans.py` 该用例在 Windows/Linux 稳定；G3 shadow_compare 无时间戳假阳性（gating_fail=0） |

> D1、D2+D3、D4 已按上表最小方案实施并通过回归（§10）；其余 D6/D7/G6–G11 尚未实施。实施前本分支仅包含报告与隔离测试；修复后按 §9.5 两项红测与 §9.4 D4 断言回归，并重新运行 §4.2–4.4 基线套件。


## 10. 第三轮实施：D1/D2/D3/D4 修复与验收

实施基线：审计分支 `cruz0407/halfgo-211 @ f8b9567d`。仅改 Go 产品代码与隔离测试/报告，未改 Python 产品代码，未合并主线、未部署、未触碰 NAS。证据汇总见 `docs/reports/211-fix-evidence.txt`。

### 10.1 改动清单

| 项 | 文件 | 最小实现 |
|---|---|---|
| D1 任务启动恢复 | `go/internal/wire/app.go` | `wire.New` 在路由/处理器装配完成后、启动后台前调用 `app.Manager.RecoverInterruptedTasks(ctx)`（30s 超时）；仅 `Manager != nil` 时执行；恢复失败返回错误不静默吞掉。复用既有 `tasks.Manager.RecoverInterruptedTasks`：queued/running → `queued`（`recovery_count+1`、`recovered_at`、区分 queued/running 的冻结中文日志）并重新入队；cancelled/succeeded/failed 终态不重放；`image_retry_running` / `google_cover_search_running` 子操作终止并复位（写冻结日志/失败状态），不重放整个任务；`recoveredOnce` 保持同进程/同 store 幂等。 |
| D4 统一互斥 | `go/internal/wire/app.go`、`routes.go` | 新增 `tryStartFnosRun(mode, scope, paths, dryRun)`：在 `fnosMu` 下检查 `fnosRunning`，busy 时直接返回 false；手动 handler、`runFnosNow`（cron/auto）与 `runFnosResume` 共用同一门。手动 409 文案对齐 py-final「正在同步中，请稍候」。`runFnosNow` 改为启动后台并立即返回 started（同 Python `run_now`），busy 时返回 false 让 `FnosScheduler` 保留 `next_run`/`auto_due`/`resume_due`，不吞待办。 |
| D2 飞牛中断恢复 | `go/internal/wire/app.go`、`tasks/cron.go` | `wire.New` 调用 `recoverFnosInterrupted()`（状态库存在时）：`State.RecoverInterrupted()` 把 `batches.status='running'` 标为 `interrupted`，读取被中断批次 scope，调用 `FnosScheduler.ScheduleResume(scope, now+5s)`；`startBackground` 补冻结日志「检测到未完成的同步批次，5 秒后自动恢复（范围：…）」。`tasks.FnosScheduler` 新增 `RunResume`、`resumeDue/resumeScope`、`ScheduleResume`、状态 `ResumeDue`；`Tick` 按 Python 优先级先处理 resume（不依赖 settings.enabled），启动成功清零、busy 时保留 due 且不落入 cron/auto（下一拍重试）。恢复进程级幂等以 state DB 路径为键。 |
| D3 历史/last_run | `go/internal/fnos/history.go`（新）、`go/internal/wire/app.go`、`routes.go` | 新增 `LoadHistoryRuns` / `AppendHistoryRun`：读写 `data/fnos_sync_history.json`（新记录置顶、最多 20 条、`results` 截断 200 并写 `results_total`、`id` 为 UUID4 32 位 hex；`pyjson.DumpPretty` 输出与 Python `json.dumps(indent=2, ensure_ascii=False)` 同形、键序一致；同进程互斥写）。每次 run 结束（含 dry-run/resume/失败）先追加历史再清 `syncing`；追加失败记 `[ERROR] 同步已结束，但历史保存失败：…` 并回退 summary。`status` 在 `fnosLastRun == nil` 时从历史回填（重启后 `last_run` 恢复），`thumb_audit_status` 按 `last_run.thumb_audit or None` 语义；`GET /api/fnos-bridge/history` 返回真实记录，文件损坏记 `[ERROR] 同步历史读取失败：…` 并返回空列表（不 500）。 |
| 未改 | D5/D6/D7 | G6–G11 降级、预览释放顺序/Windows 清理 flake、浏览器桥 scope 缺口不在本次修复范围。 |

### 10.2 修复前后关键验证

- **D4 测试先改为要求无重叠并验证基线失败**：修复前 `pytest -k d4` 失败，断言 `'scheduled' != 'manual'`，阻塞期 Go 出现 `[('manual','running'), ('scheduled','running')]`（证据见 `211-fix-evidence.txt` §1）。修复后同一用例通过（67.31s）：阻塞期间 Go/py-final 均只有 `('manual','running')` 且 `current_mode=manual`；释放锁后手动完成、定时随后完成，`scheduled.started_at >= manual.finished_at`，无区间重叠、定时 due 未丢失（夹具 `schedule_mode=full` 保证 scheduled 有实际工作并写批次）。新增 Go 单测 `TestFnosSchedulerResumePriorityAndRetry` 覆盖 resume 优先、busy 保留 due/重试、resume 清零后 cron 不被吞。
- **D1 普通任务真实强杀/重启**：原红测先验证基线失败（Go running/rc None/标志未清/无法删除清除），修复后同一真实强杀 gap plan 流程通过：Go 与 py-final 均 `succeeded`、`recovery_count=1`、`recovered_at`、`task_logs` 含「服务重启…」，任务总数 7（无重复子任务），`image_retry_running`/`google_cover_search_running` 复位并写冻结日志，`cancelled`/`succeeded` 保护行不变，`GET /api/tasks/{id}` 为 succeeded；**连续第二次重启**两侧 `recovery_count` 仍为 1、终态行不重跑、任务数不变。
- **D2/D3 飞牛真实强杀/重启**：原红测先验证基线失败（7 项 Go 断言失败），修复后受控锁强杀 + 重启通过：两侧重启后立即 `resume_pending=true`、旧批次 `[('manual','interrupted',0)]`；约 5s 后自动续跑 `mode=resume, resumed=1, status=completed`；`item` 纠正为 `Movie/Released/fetch_status=1`，`entries=['succeeded']`；`batches` 恰 2 条（旧 interrupted + 新 resumed completed）；`history` 恰 1 条且字段/键序与 py-final 一致（`... results, error, thumb_audit, ..., id, results_total`）；等待后无重复运行。**第三次重启**：不重新执行，`status.last_run` 从历史恢复为 `mode=resume/resumed=true`，`history` 仍 1 条、`batches` 仍 2 条。
- **旧库兼容**：新增 `test_old_db_compatibility_recovery`（31.9s）：旧 `tasks.db`（仅 `id/created_at/payload` 三列）+ 旧 `fnos_sync_state.db`（`entries` 无 `artwork` 列、存在 `running` 批次）。两侧启动均自动迁移出 `summary/status/group_key` 与 `artwork` 列；`old-running` `recovery_count` 2→3、`old-queued` 0→1 并写服务重启日志；`old-cancelled/succeeded` 不变；`old-image` 标志清除；`old-batch` 标为 interrupted、5s 后 resume 仅一次（history=1）、entries key 唯一无重复、旧条目仍恰一份。
- **无重复写入/子任务/不吞待办**：任务夹具任务数恒 7；飞牛 entries key 唯一、batches 计数符合预期、history 仅 1 条；二次/三次重启不增 recovery_count、不重跑；D4 阻塞期仅 1 条 running 批次，scheduled due 在手动结束后补跑且无重叠；resume 被占时保留 due 并在后续 tick 补跑。

### 10.3 测试与构建结果

| 验证 | 命令 | 结果 |
|---|---|---|
| 隔离套件（10 例，含真实强杀/二次重启/D4/旧库/HAR） | `python -m pytest -q tests/test_211_halfgo_stability.py` | **10 passed in 248.13s** |
| 受影响 Go 包 | `go test ./internal/fnos ./internal/tasks ./internal/wire ./internal/taskscan -count=1` | 全部 `ok`（fnos 137.2s / tasks 58.3s / wire 95.9s / taskscan 99.8s） |
| 新增 Go 单测 | `TestFnosSchedulerResumePriorityAndRetry`（tasks）、`TestHistoryAppendLoadLimitsAndShape`/`TestHistoryLoadMissingAndCorrupt`（fnos） | 全部 PASS |
| Go vet / build / linux build / gofmt | `go vet ./...`、`go build ./...`、`GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build ./...`、`gofmt -l <changed>` | 全部 exit 0 / 无输出 |
| 全量 Go 回归 | `go test ./... -count=1`（Windows 本机） | 21 包 ok + 4 无测试包；2 个非本次改动包失败：既有 D6 `TestAcquirePreviewFilmReleasedOnFailure` Windows TempDir 清理（测试体 PASS）、`TestScanPlanParallelSpeedup` 受并发负载影响（1.11s vs 1.35s；单独复跑 3.7x PASS）；受影响包重跑全绿 |
| 影子对照（Go vs py-final） | `scripts/shadow_compare.py` | **52 pass / 0 fail / 2 skip（gating_fail=0）**；2 skip 为 Windows `st_dev/st_ino` revision 差异（与基线一致）；`GET /api/fnos-bridge/status` PASS |
| 原有 Python 选定套件 | 见 §4.3 | Python 产品代码未改，结果与 §4.3 一致（1 项两侧既有 `test_task_scans` 红灯） |

### 10.4 未改/未测与交付边界

- 未改：G6–G11 降级（§9.6）、D6 预览释放顺序/Windows 清理、D7 浏览器桥 scope、D5 其它既有差异、Python 产品代码、`go-full`、线上/NAS、`docker-entrypoint*.sh`。
- 未验证项保持 §9.7 所列：真实浏览器/桌面 WS、联网爬虫/订阅/渠道探活、真实 Docker 入口/Xvfb/supervisor、8090/8092 部署、Linux libwebp 图片字节一致性、前端浏览器 e2e。
- 本分支只提交代码与审计报告/证据，不合并主线、不部署。
