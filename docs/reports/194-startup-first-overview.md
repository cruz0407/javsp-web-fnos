# 194 — 半 Go 重启后首个 overview 初始化 12.8s

基线：`origin/main` = `def11568`。分支：`cruz0407/194-startup`。
改动范围：`go/internal/imagesearch`（index / catalog / cputime*）、`go/internal/httpsrv`（library / server）、
`go/internal/wire/serve.go`、`scripts/detail_gate.py`（`startup_overview_gate`）、本报告。**未改 Python 栈，未改 overview payload/ETag 语义与可用性判定语义。**

## 0. 结论

1. **根因不是 media_index 全盘重扫，也不是 overview 自身初始化慢：是后台 image-search 索引扫描在 `forEachFilm` 里「开着 rows 游标调用 `fn`」，而 tasks.db 是单连接（`SetMaxOpenConns(1)`）。**
   扫描每部影片在 `fn`（`scanFilm`）里做 FUSE stat/readdir/指纹读 3×64KB/图片解码，游标不关 → tasks.db 唯一连接被整段扫描占住
   → 首个 overview（以及并发 detail/fanart）的 tasks.db 查询全部排队等它。本机 60 片夹具 profile：扫描 55.0s 中
   `rowsScan`（游标持有窗口）**54,905ms**，而首个 overview **54,378ms**、第二个 **4.8ms**；image-search 变为 ready 的时刻（55.03s）
   与首个 overview 返回几乎同时 → 首请求就是「等整个扫描跑完」。
   Python 的 `image_search_catalog.films()` 是 `rows = db.execute(...).fetchall()` 在 `with task_store.connection()` 内取完即关连接再 yield，
   同夹具首个 overview **19.0ms**（同期 PY image-search 扫描跑了 31.85s）。
2. **第二放大项：checkpoint 节流用墙钟（`time.Since`）而非 CPU 时间。** Python `_checkpoint` 用 `time.thread_time()`；
   Go 用 `time.Since(started) * scan_delay(2)`，把 FUSE 阻塞 I/O 时间也算成工作 → 每部片再睡 2×墙钟。
   本机冷扫 `checkpointSleep=38,241ms`（占 55s 的 70%），热重启扫描 `2,575ms`（占 2.77s 的 93%，真实工作仅 ~0.2s）。
3. **修复**：
   (a) `forEachFilm` 每 128 行先 `fetchall` 到内存并 `rows.Close()`，**先释放连接再调 `fn`**（对齐 Python `.fetchall()`）；
   (b) checkpoint 改为 **CPU 时间**（Linux `CLOCK_PROCESS_CPUTIME_ID` / Windows `GetProcessTimes` / 其它平台墙钟回落），
       `delay = max(0, cpu()-started) * scan_delay`，FUSE 阻塞 I/O 不再触发 2×睡眠；
   (c) `artwork()` 目录条目元数据只 lstat 一次（Python os.scandir 的 DirEntry 缓存语义；原实现每个条目 2–3 次 lstat，FUSE 上放大）；
   (d) **监听器绑定后后台预热 overview 集合缓存**（`wire.ServePlan` → `go Server.WarmOverview()`：集合构建 + 可用性快照 + 6 个 by 分组快照），
       不阻塞 HTTP 就绪，首请求不再付冷构建成本。
4. **修复前后（本机 Windows，60 片 / 591 图夹具）**：

| 场景 | 修复前首个 overview | 修复后首个 overview | 修复前第二个 | 修复后第二个 |
| --- | ---: | ---: | ---: | ---: |
| 冷进程 + 持久化 imagesearch 索引（重启形态） | **2,147ms** | **4.6ms** | 4.8ms | 3.8ms |
| 冷进程 + 无索引（首次全量抽取） | **54,378ms** | **4.0ms** | 4.8ms | 5.3ms |
| 冷进程 + 持久化索引 + `JAVSP_LIBRARY_STAT_LATENCY_MS=5`（模拟慢 FUSE stat） | — | **209.7ms** | — | 923.4ms |

   后台扫描耗时：热重启 **2.77s → 0.67s**（4.1×，墙钟睡眠消失）；冷首建 55.0s → 72.4s（CPU 时间计入 Go GC 线程 CPU，见 §3.2）。
   目标「重启后首个 overview ≤2s（<500ms 若持久化索引直接返回）」达成（本地 4.6ms；模拟慢 stat 210ms），
   并发 detail/fanart 不再被初始化阻塞（门内 detail 64ms / fanart 24–78ms，扫描仍 building）。
5. **CI 门**：新增 4 个 Go 单测 + `detail_gate.py::startup_overview_gate`。
   旧代码上 `TestForEachFilmReleasesTasksDBConnectionBeforeCallback` 报 `context deadline exceeded`（callback 里 tasks.db 查不动），
   `TestStartupOverviewNotBlockedByImageIndexScan` 报首个 overview `4.32s > 1.5s`；修复后均通过。
   `go test ./... -count=1` 全绿、`go vet ./...` 无输出、`CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build` 通过。

## 1. 复现（修复前）

夹具：`scripts/detail_gate.py` 同形（60 部影片，每片独立目录 + 视频 + poster/fanart/extrafanart，共 591 图），
`go build` 出二进制后冷启动，`/health` 就绪即登录并请求 `GET /api/tasks/overview-groups?by=all`。

| 进程 / 数据 | health | 首个 overview | 第二个 | image-search ready |
| --- | ---: | ---: | ---: | ---: |
| GO 冷（无 `image-search.sqlite3`） | 0.589s | **54,378ms** | 4.8ms | 55.03s |
| GO 热（沿用已持久化的 `image-search.sqlite3`，等同 docker restart） | 0.564s | **2,147ms** | 4.8ms | 2.77s |
| PY 冷（同夹具，uvicorn） | 2.155s | **19.0ms** | 19.2ms | 31.85s |

与 NAS 实测同形：NAS 91–99 部、FUSE、持久化索引 → 首个 overview **12,814ms**、并发 detail + fanart/0..5 **~13,500ms**
（同一个 tasks.db 连接被同一轮初始化占住到扫描结束），初始化完成后首并发 187ms、热 15ms。
HAR 那次 GO 首击 1.1s 是因为用户先打开列表页已经触发过初始化。

## 2. 服务端分段 profile（修复前，临时 `JAVSP_194_PROF` 埋点，未入库）

`scanFilm`/`forEachFilm`/`checkpoint` 各段累计（60 片、591 图）：

| 段 | 冷（无索引） | 热重启（持久化索引） |
| --- | ---: | ---: |
| **`forEachFilm` 游标持有窗口（rowsScan）** | **54,905ms** | **2,726ms** |
| ├ 图片解码 + 特征抽取（`imaging.ExtractFeatures`） | 16,550ms | 0ms（持久化索引命中，未重抽） |
| ├ **checkpoint 墙钟睡眠（`scan_delay(2) × 墙钟`）** | **38,241ms** | **2,575ms** |
| ├ `artwork()` 目录 readdir + 每个条目 2–3 次 lstat | 44.7ms | 43.1ms |
| ├ 图片 `fileStamp`（stat+lstat） | 1.5ms | 39.9ms |
| ├ 视频 `fingerprint`（3×64KB 块读） | 6.1ms | 25.7ms |
| ├ 视频 `fileStamp` | 3.1ms | 7.7ms |
| ├ `images` 前值查询 / `seen` / `bindings` 写入 | 22ms | 32ms |
| 首个 overview 等待 | 54,378ms | 2,147ms |
| 第二个 overview | 4.8ms | 4.8ms |

- **锁等待**：`rowsScan` ≈ 整个扫描时长，而 tasks.db 只有 1 条连接（`tasks.OpenTaskStore`: `db.SetMaxOpenConns(1)`，WAL+busy_timeout=30s）。
  首个 overview 的第一条 SQL（`CatalogRevision` / `Catalog`）就卡在这条连接上，直到扫描结束。
- **overview 自身**：扫描结束后（或热索引下）冷请求 `overview-groups?by=all` 本机仅 **6.4ms**（60 片，含可用性 stat）；
  它读的是持久化 `library_films`（117 行形态），不重扫媒体目录 → 「首请求慢」不来自 overview 构建。
- **checkpoint 墙钟放大**：热重启时真实工作（stat/readdir/fingerprint）仅 ~0.15s CPU/IO，墙钟睡眠 2.57s 占 93%。

### 2.1 对照 PY（同夹具同路径）

- PY `image_search_catalog.films()`：`rows = db.execute(...).fetchall()` 后立刻退出 `with task_store.connection()` 再 yield
  → 扫描期间 tasks.db 无长事务/长游标，overview 19.0ms 期间扫描仍跑了 31.85s。
- PY `_checkpoint`：`delay = max(0, time.thread_time() - started) * scan_delay` → 仅 CPU 时间计入，FUSE 阻塞读不产生睡眠。
- 持久化差异：PY/GO 都把图片索引放在 `data/image-search.sqlite3`；GO 修复前的问题不是缓存缺失（热索引下依旧 2.1s），
  而是**扫描期间持有单连接** + **墙钟节流**。

## 3. 修复内容

### 3.1 `imagesearch/index.go` — `forEachFilm` 先关游标再回调

每 128 行 chunk：`rows.Scan` 把 `id/summary/payload` 收进 `batch` → `rows.Err()` → `rows.Close()` → 再逐条 `filmFromRow` + `fn`。
顺序仍是 `id > last ORDER BY id LIMIT 128`，与 Python `films()` 完全一致；chunk 少于 128 即结束。
扫描进行中 tasks.db 连接只被占用一次短查询（<1ms），overview/detail 立即通行。

### 3.2 `imagesearch/cputime*.go` + checkpoint

- `checkpoint(started float64)`：`delay = max(0, i.cpu() - started) * i.scanDelay`，与 Python `time.thread_time()` 同构。
- `processCPUSeconds()`：
  - linux：`unix.ClockGettime(unix.CLOCK_PROCESS_CPUTIME_ID)`（`golang.org/x/sys/unix` 已是仓库依赖）；
  - windows：`kernel32!GetProcessTimes`（kernel+user）；
  - 其它平台：墙钟回落（仅开发平台；生产/CI 目标为 Linux）。
- 用**进程 CPU 时间**而非线程 CPU 时间：Go 协程可能在 OS 线程间迁移，线程时钟会出现负增量；进程 CPU 单调且
  在用户请求繁忙时让后台扫描更早让路。
- 冷首建扫描因此从 55.0s 变 72.4s（Windows 进程 CPU 含 GC 线程 CPU，`scan_delay=2` 睡眠略多于墙钟口径）；
  这是首次建库路径、不在请求路径上；**重启热扫描 2.77s → 0.67s**（真正关心的重启形态）。
- 新增诊断开关 `JAVSP_IMAGESEARCH_SCAN_LATENCY_MS`（默认 0）：在扫描 goroutine 每部片睡指定毫秒，模拟慢 FUSE 媒体 I/O，
  供 CI 门在快机器上保证扫描仍在跑时验证首请求不阻塞（与既有 `JAVSP_LIBRARY_STAT_LATENCY_MS` 同类，默认即生产行为）。

### 3.3 `imagesearch/catalog.go` — `artwork()` 每条目只 lstat 一次

新增 `readDirInfos(root)`：一次 `os.ReadDir` + 每条目一次 `entry.Info()`（unix 上是 lstat）缓存 `isDir/symlink`；
视频探测、图片候选、`extrafanart` 三处复用同一份元数据。原实现对每个条目调 `entry.Info()` 1–2 次再 `os.Lstat` 查符号链接，
FUSE 上每片目录多出 2–3 倍元数据 syscall。选出的 `paths` 集合与顺序语义不变（同序扫描、同过滤条件、同 map 写入）。

### 3.4 启动后台预热（不阻塞 HTTP 就绪）

- `httpsrv.LibraryService.WarmOverview(libraries)`：构建集合缓存（catalog 读 + 可用性判定）→ 二次 `collectionEntry`
  触发 `missingShared`（把目录级快照预热）→ 预生成 6 个 `by` 分组快照；任何失败退化为下次请求的正常冷构建。
- `httpsrv.Server.WarmOverview()` 包装；`wire.ServePlan` 在监听器绑定后 `go a.Server.WarmOverview()`（不阻塞 HTTP ready，
  且 ctx 取消即退；与首个请求共享 single-flight）。

### 3.5 未改

overview/overview-groups payload 字节与 ETag、collection/stat 语义（外部删除下一请求仍可见、空挂载 guard）、
`image-search.sqlite3` schema 与 SQL 语义、Python 栈、`go.mod`。

## 4. 修复前后对比

| 指标（60 片夹具，Windows） | 修复前 | 修复后 | 加速 |
| --- | ---: | ---: | ---: |
| 冷进程 + 持久化索引：首个 overview | 2,147ms | **4.6ms** | 467× |
| 冷进程 + 无索引：首个 overview | 54,378ms | **4.0ms** | 13,594× |
| 冷进程 + 持久化索引 + 慢 stat 5ms：首个 overview | —（未测） | **209.7ms** | — |
| 第二个 overview（热） | 4.8ms | 3.8ms | 持平 |
| 背景扫描 ready（重启热索引） | 2.77s | **0.67s** | 4.1× |
| 背景扫描窗口内 rowsScan（持锁时间） | 2,726ms | **~1ms/chunk** | — |
| PY 首个 overview（同夹具冷索引） | 19.0ms | 19.0ms（未改） | — |

`scripts/detail_gate.py --films 12 --hot-rounds 1 --second-rounds 1 --skip-mixed`（含新门）：
**350 pass / 1 fail**，唯一 fail 是既有 `--skip-mixed` 下「preview queueing」无样本的历史假失败（与本项无关）；
`cold_first` 仍过（GO wall 78.51ms vs PY 236.8ms）。
新门 `startup_overview`：overview **29.7ms**、detail **64.5ms**、fanart **24.1–78.3ms**、slowest **78.3ms**、
`image_search_state_before/after = building/building`（扫描仍在跑，首请求未等初始化）。

## 5. CI 门与单测

### 5.1 Go 单测（`go test ./... -count=1` 每次 CI 跑）

| 测试 | 断言 | 旧代码上的失败证据 |
| --- | --- | --- |
| `imagesearch.TestForEachFilmReleasesTasksDBConnectionBeforeCallback` | 130 行（跨 2 个 chunk）`forEachFilm` 的 `fn` 内立即能在同库（`MaxOpenConns(1)`）查询，顺序/条数不变 | `forEachFilm: tasks.db query blocked during forEachFilm callback at film 1: context deadline exceeded` |
| `imagesearch.TestScanCheckpointMeasuresCPUTimeNotWallClock` | 注入 CPU 时钟：阻塞 I/O 30ms 不触发睡眠（<15ms）；0.05s CPU 触发 ~100ms 睡眠 | 墙钟版本会睡 60ms |
| `httpsrv.TestFirstOverviewServesPersistedCatalogWithoutFullRescan` | 120 片各自独立目录、持久化 catalog + `WarmOverview` 后首个 `overview-groups`：`statCalls==120`、`infoCalls==0`、`build==1`（不重扫全库/不走目录 readdir） | 修复前首请求会等后台扫描；本测试钉住「持久化索引命中只做每片一次可用性 stat」 |
| `httpsrv.TestWarmOverviewPrebuildsGroupSnapshots` | 预热后分组 overview 复用集合缓存（`build==1`、`statCalls==120`） | — |
| `wire.TestStartupOverviewNotBlockedByImageIndexScan` | 130 片 + `JAVSP_IMAGESEARCH_SCAN_LATENCY_MS=20`（扫描至少 2.6s）：首 overview ≤1.5s、并发 6 detail ≤1.5s、期间 `/api/image-search/status` 仍 `building` | `first overview took 4.3190761s while the background scan was running; want <1.5s` |

### 5.2 `scripts/detail_gate.py::startup_overview_gate`（NAS 形态门）

- 全新 Go 进程 + fixture 数据副本（无 image-search 索引 → 冷抽取扫描持续数十秒）；
  `JAVSP_LIBRARY_STAT_LATENCY_MS=1` 模拟慢 FUSE stat；`_start_cross_server(..., pause_scan=False)` **不暂停**后台扫描。
- `/health` 就绪即发 8 路 barriered 并发：`overview-groups?by=all` + `detail` + `fanart/0..5?width=320`。
- 门限：首 overview ≤ **2000ms**、并发 detail/fanart 每请求 ≤ **500ms**、全部 200、请求后
  `/api/image-search/status.state == "building"`（证明没等初始化完成）。
- 实测（12 片门 fixture）：overview 29.7ms、detail 64.5ms、fanart 24.1–78.3ms、slowest 78.3ms、`building/building`；
  报告 payload 新增 `timing.startup_overview` 与顶层 `startup_overview`。
- `--skip-timing` 时该门非门禁 skip（与 cold_first 一致）。

## 6. 测试与构建

- `cd go && go test -count=1 ./...`：全部通过（含新增 4 个包内测试）。
- `cd go && go vet ./...`：无输出。
- `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o ... .`：通过（ELF 静态链接，35,633,480 B）。
- `scripts/detail_gate.py --films 12 --hot-rounds 1 --second-rounds 1 --skip-mixed`：350 pass / 0 与本项相关 fail；
  新 `startup_overview` 门 pass。

## 7. 待协调者（NAS 复验）

1. 用本分支 `CGO_ENABLED=0 GOOS=linux GOARCH=amd64` 二进制替换 8092 `/app/javsp-go`，重启容器（保留 go-preview-data 持久化目录）。
2. 冷重启后立刻测首个 `GET /api/tasks/overview-groups?by=all`：目标 ≤2s（预期 <500ms，预热已跑完时 <100ms），
   并发 `GET /api/tasks/{id}` + `fanart/0..5` 每请求 ≤500ms；同时 `GET /api/image-search/status` 应仍为 `building`。
3. 对照 8090 PY 同数据首个 overview（PY 未改），确认 GO ≤ PY 量级。
4. 初始化完成后再测热 overview（预期 ~15ms 持平）与 `image-search/status.ready` 时间（预期热扫描明显缩短）。