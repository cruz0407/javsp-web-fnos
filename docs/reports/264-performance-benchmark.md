# 264 当前版本性能 benchmark（CI 同 runner 实测）

- 仓库：`cruz0407/javsp-web-fnos`
- 日期：2026-12-26（CI 运行时间 2026-12-25T16:52:28Z–17:01:46Z）
- **CI 运行**：workflow `Perf benchmark 264 (CI multi-baseline)`，run ID **`51817546199`**
  <https://github.com/cruz0407/javsp-web-fnos/actions/runs/51817546199>
  - 事件：`push`；分支 `cruz0407/264-perf-ci`；commit `89ba1974286fa63ee731c3d54d05e45d2358c3aa`
  - 结果：`success`，job「Multi-baseline performance benchmark (same runner/fixture)」9 分 10 秒
  - artifact：`perf-264`（本报告引用文件已复制到 `docs/perf/264/ci-51817546199/`）
- 历史 CI run 参考（旧 189 B8，未用于本次结论）：run `50368023154`
  <https://github.com/cruz0407/javsp-web-fnos/actions/runs/50368023154>
- 边界：**未修改产品代码、未合并、未部署、未触碰生产 NAS/真实媒体库/凭据**；
  仅新增 CI 专用 workflow/脚本并推送到 `cruz0407/264-perf-ci` 分支以触发 CI。
  该分支相对 `8ceda28d` 只增加 3 个文件：
  `.github/workflows/perf-264.yml`、`scripts/bench_perf_264.py`、`scripts/bench_detail_264.py`。
  workflow 中当前版本代码树即 `8ceda28d`（`git diff 8ceda28d..89ba1974` 仅上述 3 个新增文件）。
  **本报告所有性能数字均来自上述唯一一次 CI run，未使用本机 Windows 数字。**

## 1. 基线

| 基线 | ref/SHA | 形态 | 本次 CI 覆盖 |
| --- | --- | --- | --- |
| 当前 Go | `8ceda28d966d29ddc92a9e510e8a2d85c5521945`（main） | Go | 概览 API、详情扇出、浏览器、Go scan/artwork benchmark |
| 之前 Go（255 前正式基线） | `d5dcb6d460de6315ff40007421932828854a8aac` | Go | 概览 API、详情扇出、浏览器、Go scan/artwork benchmark |
| 首批半 Go（趋势参考） | `3911c8dc483a27d1342624ab1fb07f7cd0da03fc` | Go | 概览 API、详情扇出（无浏览器/无 Go bench） |
| Python | `f68dc76c9af53253aa907a08f66b0e68d73dbb57`（`py-final`） | Python/FastAPI | 概览 API、详情扇出（无浏览器/无 Go bench） |
| 当前 Go + 关闭 availability TTL | 同 `8ceda28d`，`JAVSP_LIBRARY_AVAILABILITY_TTL=0` | Go | 概览 API（用于隔离 TTL 贡献） |

## 2. CI runner 与工具链（全部同 runner）

来源：artifact `runner-spec.json`。

| 项 | 值 |
| --- | --- |
| OS / 内核 | Ubuntu 26（runner image `ubuntu26 / 20261214.36.1`）/ Linux `7.0.0-1024-azure` x86_64 |
| CPU | AMD EPYC 7763 64-Core Processor，**4 逻辑核**（GitHub-hosted `ubuntu-latest`） |
| 内存 / 根盘 | 15,759,398,400 bytes（约 15.3 GiB）/ 154,993,672,192 bytes |
| Go | `go1.22.12 linux/amd64`；三个 Go 基线均以同一 flags 构建：`CGO_ENABLED=1 GOOS=linux GOARCH=amd64 go build -trimpath -buildvcs=false -ldflags='-s -w'`；`libwebp 1.5.0` |
| Python | `3.12.16`；SQLite `3.46.1`；FastAPI `0.168.5`；uvicorn `0.58.0`；Pillow `12.3.0`；psutil `7.2.2` |
| Node / 浏览器 | Node `v22.24.0`；Playwright 1.65.2 Chromium（headless，`--no-sandbox`，3 films/3 rounds） |
| 构建 | `javsp-go-current` / `javsp-go-d5` / `javsp-go-3911`；current 与 d5 前端分别 `npm ci && npm run build` |

## 3. 夹具与方法

### 3.1 共享夹具

`scripts/gen_perf_fixture.py` 在 runner 临时目录生成；每个基线启动时复制同一 `size-N/data` 到独立目录，共享只读媒体树，避免写入/迁移互相污染。

| 规模 | 影片 | 记录 | 媒体文件 | 媒体字节 | tasks.db 字节 |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 1000 | 1000 | 1020 | 4002 | 4,784,899 | 4,763,648 |
| 10000 | 10000 | 10200 | 40002 | 47,858,901 | 47,091,712 |

- 详情夹具（`scripts/bench_cold_detail.py` SEED_SOURCE）：4 部影片 × 12 张 1280×720 静帧 + poster/fanart/preview/NFO/64KB 占位视频；`diverge=2` 注入 2 条 sibling 任务（模拟列表/详情版本不一致）。
- 浏览器夹具：3 部 × 12 静帧 1280×720，`diverge=2`；真实 Chromium 通过真实前端 `/next` 走库列表→打开影片→刷新。
- 所有数据均为合成夹具，无真实影片标题/路径/账号/站点/NAS。

### 3.2 样本数与口径

- **概览 API**（`scripts/bench_perf_264.py`，复用 `bench_perf_compare.py` 的 fixture/spawn/Client）：
  - 冷启动：每个基线/规模 3 次全新进程，`/health` 200 计时取中位；
  - 冷 overview：同一全新进程登录 admin 后暂停图搜、等待 CPU 静默，测首个 `GET /api/tasks?view=overview&limit=24`，3 次取中位；
  - 热 overview：单 keep-alive 连接、同一 admin cookie、`Accept-Encoding: identity`，warmup 5 次 + **200 次** `limit=24`；**100 次** `limit=1`；**100 次** 无 `limit`；
  - 并发：5 客户端 × 40 请求（共 200）`limit=24`；5 × 20（共 100）`limit=1`；屏障同时起跑；
  - ETag/304：20 次 `If-None-Match`；记录响应字节、状态、错误数；
  - 资源：psutil 读取进程 RSS 与 `/proc/<pid>/status` VmHWM；Go 额外通过 `JAVSP_GO_DIAG_ADDR` 读 `/debug/memstats` 的 `heap_alloc/heap_inuse/sys`。
  - `current-go-ttl0` 只改服务端环境 `JAVSP_LIBRARY_AVAILABILITY_TTL=0`，用于隔离 259 M-4 availability TTL 的贡献。
- **详情扇出**（`scripts/bench_detail_264.py`，复用 `bench_cold_detail.py` 的 6 槽连接池与请求序）：
  - 每次打开固定 12 请求：`detail`、`backdrop`、`cover/0?thumbnail`、`preview`、`preview/status`、`playback`、`fanart/0..5?width=320`；
  - 3 部影片 × 每部记录 cold / hot / 条件重验证（9 个图片 URL）/ `second_open`（当列表与详情版本不同时）；
  - `preview/status` 额外热轮询 20 次；Go 通过 `JAVSP_READ_TRACE=1` + `/debug/readstats` 记录逻辑 read 次数/字节（按类别）。
  - 版本字段：优先 `artwork_version`（256 统一后的 canonical 字段），不存在时回退 `updated_at`。
- **浏览器**（未改动的 `scripts/bench_cold_detail_browser.py` + `scripts/cold_detail_browser.cjs`）：
  - Playwright Chromium headless，真实前端；3 部影片，每部记录 cold（首次打开）、reload（整页刷新/304 重验证）、hot（SPA 再次点开）；
  - 记录 API 请求数、状态（`0` 即浏览器 abort）、响应字节、detail/fanart TTFB、服务端 CPU。
- **Go 内部 benchmark**：`go test -bench`，current 与 d5 同一 flags；scan 类 `-benchtime=500ms -count=3`，cold artwork `-benchtime=1x -count=3`，fanart/imaging `-benchtime=200ms -count=3`。

## 4. 核心结论（全部为 CI 实测）

1. **热概览 API 是提升最大的维度**：1000 部时 `limit=24` p50 **0.65 ms（current） vs 2.00 ms（d5）vs 15.54 ms（py-final）**；10000 部时 **0.64 ms vs 17.45 ms vs 120.69 ms**。
   - current 相对 d5：1000 部 **3.1×**（p50 -67.5%），10000 部 **27.3×**（p50 -96.3%）；
   - current 相对 py-final：1000 部 **23.9×**，10000 部 **188.6×**；
   - d5 相对 py-final：1000 部 **7.8×**，10000 部 **6.9×**。
   - 直接证据：`current-go-ttl0` 在 1000/10000 部为 **2.08 / 16.62 ms**，与 d5（2.00 / 17.45 ms）基本一致，说明差距几乎全部来自 **259 M-4 availability TTL（默认 30s）**；该 TTL 也让热路径不再随库规模线性增长（d5 2.0→17.5 ms，current 0.65→0.64 ms）。
2. **详情页重复请求被 256 artwork 版本统一消除**：`diverge=2` 时 current 的列表/详情版本 **3/3 一致**，不触发第二次打开（0 次）；d5 / 3911 / py-final 仅 **1/3 一致**，触发第二次打开并重新传输全部图片：
   - d5 `second_open` **110.0 ms / 213,197 bytes**，3911 **113.5 ms / 213,197 bytes**，py-final **279.1 ms / 205,959 bytes**；current 无第二次打开。
   - 浏览器同一场景：current cold 每轮 **12 请求 / 0 abort / 270–343 KB**；d5 为 **13 / 21 / 23 请求**，第 2、3 部出现 **2 / 1 次 abort（status 0）**，响应 **530 KB / 515 KB**（重复 fanart：current 7 张，d5 后两轮 12/13 张）。
3. **详情冷打开耗时几乎不变，热路径与重验证改善**：
   - cold wall p50：current **246.6 ms** vs d5 **251.6 ms**（-2.0%）vs py-final **439.1 ms**（current 快 1.78×）；
   - hot wall p50：current **6.2 ms** vs d5 **6.1 ms**（CI 下持平）vs py-final **252.5 ms**（current 快 40.7×）；
   - 条件重验证（9 图 304）：current **4.0 ms** vs d5 **4.4 ms** vs py-final **142.6 ms**；
   - `preview/status` 20 次热轮询 p50：current **0.28 ms** vs d5 **0.51 ms**（1.8×）vs 3911 **0.50 ms** vs py-final **28.0 ms**（100×）；Go 读路径逻辑 read 次数为 0。
   - 内部 `FanartPathsWarm`：**7.7 µs/op vs 66.5 µs/op（8.6×）**，allocs **33 vs 148**；`FanartPathsCold`：**11.0 µs/op vs 2.05 ms/op（≈186×）**，allocs **34 vs 397**。`ColdDetailSignaturePass`（651.8 vs 636.0 ms）与 `ColdDetailSliceDerivative`（76.7 vs 76.5 ms）无变化，说明冷解码本身未改、变快的是版本/路径/重验证与读缓存层。
4. **冷启动 Python 仍明显慢于 Go，Go 新旧冷启动相差不大**：
   - `/health` 冷启动中位：1000 部 current **42.26 ms** vs d5 **42.37 ms** vs py-final **860.11 ms**（20.4×）；10000 部 current **164.61 ms** vs d5 **124.15 ms** vs 3911 **83.14 ms** vs py-final **900.43 ms**（current 为 Python 的 1/5.5；current 10000 冷启动比 d5 慢约 40 ms，如实记录，未归因于性能优化）。
   - 冷 overview 首请求中位：1000 部 current **19.27 ms** vs d5 **18.45 ms** vs py-final **114.19 ms**；10000 部 current **57.11 ms** vs d5 **40.83 ms** vs 3911 **42.06 ms** vs py-final **983.61 ms**（current 冷首请求在 10000 部比 d5 慢约 16 ms；本次收益集中在热轮询路径，冷首请求未宣称提升）。
5. **资源**：10000 部概览空闲 RSS current **134.2 MiB** vs d5 **131.0 MiB** vs py-final **85.5 MiB**；峰值 HWM current **135.4 MiB** vs d5 **148.0 MiB** vs py-final **175.2 MiB**；Go heap_alloc current 81.9 MiB / d5 81.4 MiB（idle）。详情 3 部打开后 final RSS：current **85.0 MiB** vs d5 **107.2 MiB** vs py-final **165.4 MiB**；Go GC 后 live heap current **10.6 MiB** ≈ d5 **10.6 MiB**。
6. **扫描/PrepareTasks 无性能回归、也无变化**：current 与 d5 的 `fsops/op`、`stat/op`、`entryinfo/op` 逐项完全一致（如 `PrepareTasksPlan` 均 **1677 fsops/op**、`ClassifyGroups` 均 **1481 fsops/op / 160 stat/op**）；耗时在噪声范围内（`PrepareTasksPlan` 35.45 vs 35.87 ms，`PrepareTasksForced` 31.96 vs 32.35 ms，`DiscoverVideos` 1.72 vs 1.75 ms）。JSON 序列化字节因 256 新增 `artwork_version` 每项约 +46 B，`limit=24` 响应从 32,636→33,740 B（1000 部）/ 32,755→33,859 B（10000 部），+3.4%；无错误、304 全命中（20/20）、ETag 唯一。

## 5. 概览库 API（CI 实测）

### 5.1 1000 部

| 指标 | current-go | current-go-ttl0 | d5-go | 3911-go | py-final |
| --- | ---: | ---: | ---: | ---: | ---: |
| 冷启动 /health 中位 ms | 42.26 | 42.35 | 42.37 | 22.06 | 860.11 |
| 冷 overview 首请求中位 ms | 19.27 | 22.73 | 18.45 | 18.18 | 114.19 |
| `limit=24` p50 / p95 ms | **0.65 / 0.72** | 2.08 / 3.09 | 2.00 / 3.16 | 2.08 / 3.27 | 15.54 / 16.09 |
| `limit=1` p50 / p95 ms | 0.58 / 0.63 | 2.11 / 2.94 | 2.00 / 3.01 | 2.03 / 3.03 | 15.41 / 16.08 |
| 无 `limit` p50 / p95 ms | 0.63 / 0.67 | 2.12 / 3.30 | 2.07 / 3.47 | 1.99 / 2.90 | 15.59 / 16.01 |
| 热 `limit=24` 请求数 / 错误数 | 200 / 0 | 200 / 0 | 200 / 0 | 200 / 0 | 200 / 0 |
| `limit=24` 响应字节 | 33,740 | 33,740 | 32,636 | 32,636 | 32,636 |
| `limit=1` 响应字节 | 1,727 | 1,727 | 1,681 | 1,681 | 1,681 |
| `limit=24` 吞吐（单连接）req/s | 1,484.8 | 447.2 | 460.8 | 448.1 | 64.4 |
| 304 命中（20 次） | 20/20 | 20/20 | 20/20 | 20/20 | 20/20 |
| 5 并发 `limit=24` p50 / p95 ms | 1.49 / **2.89** | 3.15 / 4.97 | 3.01 / 5.03 | 3.00 / 4.59 | 31.84 / 39.20 |
| 5 并发 `limit=24` req/s | **2,900.1** | 1,501.9 | 1,479.9 | 1,557.6 | 156.2 |
| 5 并发 `limit=1` p95 ms | 2.44 | 5.35 | 4.52 | 4.56 | 41.75 |
| 空闲 RSS / 峰值 HWM MiB | 67.3 / 73.0 | 67.0 / 73.4 | 66.8 / 71.3 | 67.3 / 72.6 | 85.5 / 96.8 |
| Go heap_alloc MiB（idle） | 32.6 | 32.6 | 32.6 | 32.5 | — |
| 冷 overview 样本数 | 3 | 3 | 3 | 3 | 3 |

### 5.2 10000 部

| 指标 | current-go | current-go-ttl0 | d5-go | 3911-go | py-final |
| --- | ---: | ---: | ---: | ---: | ---: |
| 冷启动 /health 中位 ms | 164.61 | 164.62 | 124.15 | 83.14 | 900.43 |
| 冷 overview 首请求中位 ms | 57.11 | 73.15 | 40.83 | 42.06 | 983.61 |
| `limit=24` p50 / p95 ms | **0.64 / 0.71** | 16.62 / 32.61 | 17.45 / 32.83 | 16.49 / 31.20 | 120.69 / 125.48 |
| `limit=1` p50 / p95 ms | 0.59 / 0.64 | 16.24 / 30.67 | 16.76 / 31.74 | 16.90 / 31.31 | 120.20 / 124.46 |
| 无 `limit` p50 / p95 ms | 0.64 / 0.69 | 16.31 / 33.52 | 16.60 / 31.02 | 17.27 / 31.45 | 120.56 / 125.06 |
| 热 `limit=24` 请求数 / 错误数 | 200 / 0 | 200 / 0 | 200 / 0 | 200 / 0 | 200 / 0 |
| `limit=24` 响应字节 | 33,859 | 33,859 | 32,755 | 32,755 | 32,755 |
| `limit=1` 响应字节 | 1,733 | 1,733 | 1,687 | 1,687 | 1,687 |
| `limit=24` 吞吐（单连接）req/s | 1,392.2 | 51.0 | 49.9 | 54.6 | 8.3 |
| 304 命中（20 次） | 20/20 | 20/20 | 20/20 | 20/20 | 20/20 |
| 5 并发 `limit=24` p50 / p95 ms | 1.49 / **2.69** | 18.35 / 34.92 | 17.75 / 34.57 | 27.66 / 47.26 | 136.79 / 143.91 |
| 5 并发 `limit=24` req/s | **2,998.8** | 169.5 | 242.0 | 166.7 | 36.5 |
| 5 并发 `limit=1` p95 ms | 2.26 | 201.60 | 32.57 | 35.53 | 144.85 |
| 空闲 RSS / 峰值 HWM MiB | 134.2 / 135.4 | 126.8 / 149.9 | 131.0 / 148.0 | 134.4 / 151.9 | 85.5 / 175.2 |
| Go heap_alloc MiB（idle） | 81.9 | 61.6 | 81.4 | 73.4 | — |
| 冷 overview 样本数 | 3 | 3 | 3 | 3 | 3 |

> 冷启动/冷 overview 为 3 次中位；热/并发/304 为单次运行内完整样本。10000 部 `3911-go` 冷 overview 三次样本为 `[42.06, 44.46, 41.42]`，无异常；1000 部样本详见 artifact JSON。全部请求错误数：概览探针/并发均为 **0**；所有基线 304 命中率 **100%**（20/20），ETag 变体数 1。

## 6. 详情扇出（CI 实测）

夹具：4 部 × 12 静帧 1280×720，`diverge=2`，6 槽连接池，每部 3 轮；每次打开 12 请求（`playback` 在合成夹具为 201 字节 404，所有栈相同，故 cold/hot `errors=3`、`second_open` 为 2；不是版本差异）。

| 指标 | current-go | d5-go | 3911-go | py-final |
| --- | ---: | ---: | ---: | ---: |
| 启动到 /health（ms） | 53.4 | 51.7 | 51.5 | 860.8 |
| cold wall p50 / p95（ms） | 246.6 / 248.0 | 251.6 / 252.6 | 250.9 / 251.3 | 439.1 / 443.2 |
| cold 响应字节/次（p50） | 223,055 | 222,132 | 222,132 | 215,473 |
| cold 服务端 CPU p50（ms） | 950 | 950 | 940 | 900–930（墙钟另计） |
| hot wall p50 / p95（ms） | 6.2 / 7.0 | 6.1 / 6.8 | 6.8 / 8.2 | 252.5 / 252.8 |
| 条件重验证 wall p50 / p95（ms） | 4.0 / 4.4 | 4.4 / 4.9 | 4.5 / 5.4 | 142.6 / 144.6 |
| 重验证响应字节/次 | 0（全 304） | 0 | 0 | 0 |
| `second_open` wall p50 / p95（ms） | **不触发（0 次）** | 110.0 / 113.4 | 113.5 / 115.5 | 279.1 / 281.0 |
| `second_open` 响应字节/次 | — | 213,197 | 213,197 | 205,959 |
| 列表/详情版本一致 | **3/3**（`artwork_version`） | 1/3（`updated_at`） | 1/3（`updated_at`） | 1/3（`updated_at`） |
| `preview/status` 20 次轮询 p50 / p95（ms） | **0.28 / 0.31** | 0.51 / 0.56 | 0.50 / 0.53 | 28.0 / 28.4 |
| `preview/status` 响应字节 / 错误 | 88 / 0 | 88 / 0 | 88 / 0 | 88 / 0 |
| Go 逻辑 read（cold，3 轮合计 ops / bytes） | 103 / 7,589,956 | 101 / 7,524,420 | 无 `/debug/readstats` | 无 |
| Go 逻辑 read（hot，3 轮合计 ops / bytes） | 51 / 709,467 | 51 / 709,467 | — | — |
| Go 逻辑 read（revalidate） | 0 / 0 | 0 / 0 | — | — |
| Go 逻辑 read（`second_open`，合计） | — | 34 / 1,968,207 | — | — |
| 空闲 RSS / final RSS / 峰值 HWM MiB | 57.2 / 85.0 / 120.9 | 53.8 / 107.2 / 125.3 | 57.3 / 117.4 / 130.4 | 91.4 / 165.4 / 165.4 |
| Go heap_alloc idle / final / GC 后（MiB） | 14.6 / 28.4 / 10.6 | 16.1 / 37.6 / 10.6 | 14.6 / 43.0 / 10.4 | — |

单轮细节（round 0，current）：cold 内部 read 35 ops / 2.53 MB（original_still 24 次、thumbnail_cache 8 次等），hot 17 ops / 236 KB（original_preview 1 次、thumbnail_cache 8 次、thumbnail_meta 8 次）；hot 各路由 TTFB p50 1.3–4.3 ms，cold 中 `backdrop`/`fanart`/`detail` 是主要耗时（136/109/248 ms TTFB p50）。d5 单轮 cold/hot read 为 34 / 17 ops，与 current 相同；差异集中在 `second_open` 与 `preview/status` 读路径，以及 fanart 路径缓存（见 §8）。

## 7. 浏览器（CI 实测，Playwright Chromium headless）

夹具 3 部 × 12 静帧 1280×720，`diverge=2`；两栈各自构建当前版本前端并由真实 Chromium 驱动 `/next`。`hot`（SPA 再次点开）两栈均因前端查询缓存只发 1 个 `playback` 404，无参考价值；以下为 cold（首次打开）与 reload（刷新/304）。

| 指标 | current-go | d5-go |
| --- | ---: | ---: |
| browser exit / 运行时长 | 0 / 25.8 s | 0 / 40.1 s |
| 服务端 CPU 总耗时（ms） | **3,360** | 4,250（-20.9%） |
| cold API 请求数（3 轮） | **12 / 12 / 12** | 13 / 21 / 23 |
| cold 状态（abort=status 0） | 200×11, 404×1（0 abort）/轮 | 第 1 轮 200×12+404；第 2 轮 **2 abort**；第 3 轮 **1 abort** |
| cold API 字节（KB，3 轮） | 342.7 / 286.0 / 269.9 | 342.5 / **529.8 / 514.8** |
| cold fanart 请求数（3 轮） | 7 / 7 / 7 | 7 / 12 / 13 |
| cold detail TTFB（ms，3 轮） | 281.0 / 275.9 / 258.5 | 324.6 / 305.3 / 322.0 |
| cold fanart TTFB p50（ms） | 71.2 / 53.4 / 56.0 | 78.3 / 48.7 / 54.6 |
| cold fanart TTFB p95（ms） | 131.2 / 168.3 / 191.6 | 199.7 / 181.0 / 174.4 |
| reload API 请求数（3 轮） | **15 / 15 / 15** | 16 / 19 / 19 |
| reload API 字节（KB，3 轮） | 1.66 / 1.66 / 1.66 | 1.43 / 1.43 / **186.26** |
| reload detail TTFB（ms，3 轮） | 4.6 / 3.0 / 3.1 | 2.6 / 3.6 / 4.8 |
| reload fanart TTFB p95（ms） | 2.5 / 2.1 / 2.0 | 2.7 / 1.8 / 5.1 |

- `status 0` 即浏览器 abort（非 HTTP 响应）；current 全轮 0 abort，d5 在版本不一致影片上出现重复 fanart 请求并中止 3 个请求。
- 所有轮次 `statuses` 中的 `404` 均为合成夹具 `playback`（与详情一致）；无 5xx。
- 原 harness 的 `peak_api_concurrency` / `first_screen_complete_ms` 因 ResourceTiming 起点重置报告为 0，未用于结论；请求数/字节/状态/TTFB 由同一 `cold_detail_browser.cjs` 采集。

## 8. Go 内部 benchmark（current vs d5，同一 runner/flags）

| benchmark | current-go | d5-go | 说明 |
| --- | ---: | ---: | --- |
| `ScanDiscoverVideos` ns/op | 1,717,544–1,728,189 | 1,741,178–1,831,434 | 均为 313 fsops/op、1.000 stat/op、122 entryinfo/op |
| `ScanClassifyGroups` ms/op | 34.18–34.84 | 34.22–34.30 | 均为 1481 fsops/op、160 stat/op |
| `ScanClassifyGroupsCached` ms/op | 39.90–41.79 | 39.98–42.47 | 均为 1441 fsops/op |
| `ScanPrepareTasksPlan` ms/op | 35.15–35.58 | 35.79–35.88 | 均为 1677 fsops/op |
| `ScanPrepareTasksForced` ms/op | 31.32–32.25 | 31.39–32.35 | 均为 549 fsops/op |
| `ColdDetailSignaturePass` ms/op | 650.3–658.3 | 634.8–649.8 | 1x/次；冷解码未见变化 |
| `ColdDetailSliceDerivative` ms/op | 75.9–76.8 | 76.1–76.7 | 1x/次；单张 320 切片派生无变化 |
| `FanartPathsWarm` µs/op | **7.63–7.70**（33 allocs） | 66.52–66.66（148 allocs） | **8.6×**，259/262 缓存收益 |
| `FanartPathsCold` µs/op | **11.04–11.13**（34 allocs） | 2,048.65–2,059.16（397 allocs） | **≈185×**，259 scancache/recordcache 收益 |
| `WriteDerivativeCover` ms/op | 40.19–40.67 | 39.42–40.13 | 无变化 |
| `WriteDerivativeFanart480` ms/op | 46.38–46.72 | 47.00–48.36 | 无变化 |
| `WriteDerivativeBackdrop1280` ms/op | 115.03–115.92 | 116.46–117.69 | 无变化 |

- 扫描/PrepareTasks 的文件系统调用次数逐项一致，没有新增 stat/read/open；timing 差异在噪声内。
- 详情派生（封面/横图/切片）本身未改；变快的是版本统一、路径解析/重验证缓存与读路径（`FanartPaths*`）。

## 9. 差异归因与限制

### 9.1 可归因于 255–263 的改动

| 观测 | 归因（代码/提交） | 证据 |
| --- | --- | --- |
| 热概览 1000 部 3.1×、10000 部 27.3× | 259 M-4 overview availability TTL（30s，`availabilityTTLDefault`）；密钥 key 含 collection generation + media roots，catalog 变化立即换 key | `current-go-ttl0` 与 d5 基线在 1000/10000 部基本重合（2.08 vs 2.00 / 16.62 vs 17.45 ms），默认 TTL 下 current 为 0.65/0.64 ms |
| 详情第二次打开从 110–113 ms / 213 KB 降到 0 | 256 `artwork_version` 统一列表/详情/辅助任务版本（`7b1d5a9b`），`diverge=2` 下 current 3/3 一致，d5/3911/py 仅 1/3 | 详情 `second_open` 与浏览器请求数/abort/字节 |
| `FanartPathsWarm` 8.6×、`FanartPathsCold` ≈185×，详情 hot/预览状态轮询降 | 259 M-3 detail fanout record/scancache + 262 M-3 预览读路径缓存（path-mappings、video memo、shared dir memo、无写探测） | Go benchmark allocs 33 vs 148 / 34 vs 397；`preview/status` p50 0.28 vs 0.51 ms，逻辑 read ops 0 |
| 浏览器 cold 少 1–11 个请求、无 abort、字节减少最多 52% | 256 统一 URL/版本 + 260/262 前端查询失效收敛（`b32c3158`、`0e825188`） | current 12 请求 vs d5 13/21/23；d5 status 0 共 3 次；d5 重复 fanart |
| 响应字节 +1,104 B（limit=24）/ +46 B（limit=1） | 256 在 overview item 增加 `artwork_version` 字段 | 33740 vs 32636；33859 vs 32755；每项约 +46 B |
| 扫描/PrepareTasks 无变化 | 255–263 未改变 scan/PrepareTasks 的 fsops/stat 路径 | 逐 benchmark fsops/stat 完全一致；190 项边界外的 198 并发/去重已存在于 d5 |

### 9.2 受平台/测量/夹具影响，不作为版本提升归因

- **cold overview / cold start 单次耗时**：3 次中位但仍在共享 runner 上波动（如 10000 部 d5 冷 overview 样本 `[40.83, 41.10, 40.13]`、current `[57.11, 60.17, 56.04]`；1000 部 3911 一次 712.75 ms 离群但中位 18.18 ms）。current 在 10000 部冷启动/冷 overview 比 d5 慢约 16–40 ms，未归因于优化，报告如实保留。
- **详情 hot wall 6.2 vs 6.1 ms**：HTTP/连接池开销与 4 核下调度噪声盖过内部 fanart 路径收益；内部 benchmark 才能看到 8.6×/185× 的缓存收益，不能把 hot wall 说成显著提升。
- **浏览器 `hot`（SPA 再点开）**：两栈均只发 1 个 `playback` 404（前端查询缓存命中），不是冷打开；不作为对比指标。
- **`playback` 404**：合成视频为随机 64KB 占位字节，无法播放，两栈及所有轮次均 404，计为 3/2 个非 2xx；非性能失败。
- **Python**：`py-final` 的 `preview/status`、`backdrop`、`cover`、`fanart`、`preview`、`detail` 均可运行并实测；`py-final` 与当前前端不同源，**未做浏览器对比**（只做 HTTP 层详情扇出）；Python 无 Go `readtrace/debug/readstats`，无 Go 内部 benchmark。
- **3911**：仅跑概览 API 与详情扇出（趋势参考）；无浏览器、无 Go 内部 benchmark；无 `/debug/readstats`。
- **TTL 30s 墙钟过期探测未在 CI 执行**：仅通过 `JAVSP_LIBRARY_AVAILABILITY_TTL=0` A/B 实测 TTL 贡献；默认 30s 由当前代码常量确认，CI 未额外等待 30s。
- **资源口径**：Linux runner 记录 psutil RSS + `/proc` VmHWM + Go runtime heap（`/debug/memstats`）；未测 PSS、cgroup current/file/anon（本次 CI 未启用 cgroup 采样，无真实 NAS 环境）；不支持把不同平台绝对值直接比较。
- **无真实站点/真实媒体/真实 NAS/凭据**：全程隔离 runner 临时目录、合成影片/NFO/图片、仅 loopback。

## 10. 复现

- workflow：`.github/workflows/perf-264.yml`（本分支 `cruz0407/264-perf-ci` @ `89ba1974`）；当前正在分支上通过 `push` 触发；合并到默认分支后可用
  `gh workflow run perf-264.yml --ref main -f sizes="1000 10000" -f hot_requests=200 -f cold_runs=3 -f detail_films=4 -f detail_rounds=3 -f run_browser=true -f run_go_bench=true`
  重跑。
- 读取本次结果：
  ```sh
  gh run view 51817546199
  gh run download 51817546199 -n perf-264
  ```
- 本地等价命令（仅复现单次；本次报告未用本机数字）：
  ```sh
  python scripts/bench_perf_264.py --fixtures perf-fixtures \
    --baselines perf-out/baselines-overview.json --sizes 1000 10000 \
    --cold-runs 3 --hot-requests 200 --probe-requests 100 --conditional-requests 20 \
    --clients 5 --per-client-requests 40 --probe-per-client 20 --cores 4 \
    --json perf-out/overview-264.json --report perf-out/overview-264.md
  python scripts/bench_detail_264.py --baselines perf-out/baselines-detail.json \
    --work "$RUNNER_TEMP/perf-work-detail" --films 4 --rounds 3 --stills 12 \
    --width 1280 --height 720 --diverge 2 --slots 6 --status-polls 20 --cores 4 --reseed \
    --json perf-out/detail-264.json --report perf-out/detail-264.md
  ```
- 本次 artifact 已在 `docs/perf/264/ci-51817546199/` 保留：
  `runner-spec.json`、`fixture-manifest.json`、`baselines-*.json`、`overview-264.{json,md,log}`、
  `detail-264.{json,md,log}`、`browser-current-d2.json`、`browser-d5-d2.json`、`go-bench-*.txt`；
  GitHub artifact `perf-264` 另含构建日志。
