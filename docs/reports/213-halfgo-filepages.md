# 213 半 Go 内存优化第二阶段：分离文件页来源，降低无收益读盘与缓存

- 基线：本分支起点 `3911c8dc483a27d1342624ab1fb07f7cd0da03fc`（开工复核与本地 main 最新已核一致）；生产对照 `bd5d7eb7`。`git diff --stat bd5d7eb7 HEAD -- go scripts docs/operations` 在相关路径（`go/internal/artwork`、`httpsrv`、`imaging`、`imagesearch`、`scripts`）无差异，差异仅在 `discovery`（另见 `d8353622:docs/operations/testing.md`、`troubleshooting.md` 的测试/只读取证约定）。未合并、未推送、未部署。
- 分支：`cruz0407/halfgo-2-filepages`（独立工作区，合成夹具 + 独立 data 副本；未访问 NAS/真实媒体/生产库）。
- 平台：Windows 11（本机），Python 3.12，Go 1.22.12 windows/amd64 本地构建；**无 Linux/WSL/Docker，无 cgroup v2**。
- 证据：`docs/reports/213-evidence/summary.json`（脱敏聚合，无原始路径/标题/凭据）；测量脚本与夹具命令见 §7。

## 0. 摘要

1. **现场事实 vs 实验结论分开**：现场 cgroup `anon 110.71 / file 567.52 / kernel 8.54 MiB`（`active_file 554.13`、`inactive_file 13.39`、`shmem 0`）只证实文件页占比高，不等于泄漏，也不证明某个文件是来源；旧 Python 截图不是同条件对照。本机**没有 Linux cgroup v2**，因此本轮**没有实测文件页**：报告中 Windows 的 `cgroup` 字段全部为 `null`，只报告**逻辑读盘计数**（readtrace 分类 + 进程 IO 计数），并交付可在 Linux 容器/隔离 cgroup 直接复测文件页的分阶段脚本。逻辑读字节包含 page cache 命中，**不能冒充文件页**。
2. **锁定来源（30 部 × 12 张 1920×1080 合成剧照 + 2 个真实 6s 测试视频，媒体 109.8 MiB）**：
   - 空启动：无用户请求、无图片内容读取（逻辑读 0）；启动阶段进程读 ~13.0 MiB（DB/配置/静态等，未分类残差）。
   - 仅列表：26 ops / 0.01 MiB（仅 DB/JSON）。
   - 连续浏览 30 部不同详情（每部详情 + 首屏图：detail/backdrop 768/cover thumb/preview/status/playback/fanart 0..5）：**冷首次 144.24 MiB**，其中 `original_still` 540 ops/127.00 MiB（详情签名 pass 读全部剧照 + 首次派生缩略图再读原图），`thumbnail_cache` 6.26 MiB、fanart/poster/preview 原图 10.69 MiB。
   - 同一 data 副本**新进程二开（browse30_warm）**：基线仍重读 `original_still` **360 ops / 85.04 MiB**（内存 LRU 不跨进程），总 **95.48 MiB**。
   - 独立图片索引：418 张原图读取 **91.4 MiB**（poster/fanart/still），总 97.74 MiB；索引本身已是增量（未变文件仅 stat）。
   - 独立视频预览：19.88 MiB，其中字体一次性读取 **18.79 MiB**，视频子进程+其他 <1.1 MiB（6s 合成视频）。
3. **最小有效改动（按证据）**：
   - **持久化剧照决策缓存**（`still-decisions.sqlite3`，按现有 stat 向量 `path,size,mtime_ns,ctime_ns` 建键，存 placeholder 判定 + 去重签名，惰性写入、20000 行上限裁剪、失败自动回退内存、`JAVSP_STILL_DECISIONS=0` 可关闭）：新进程二开浏览 30 部时 `original_still` **85.04 MiB → 0**，总读盘 **95.48 → 14.12 MiB（−85.2%）**，`detail` p50 **193.45 → 8.93 ms**、p95 **221–548 → 32–33 ms**，负载 30 部 **11.1 → 4.2 s**；进程 Working Set 峰值 **207.1 → 53.7 MiB**，稳态 **152.7 → 51.8 MiB**（Windows 代理，非文件页）。**冷首次浏览不变**（144.24→145.28 MiB；新装首次仍必须读取原图做签名/去重，见 §5 局限），并在冷详情 p50 上多 ~3–5%（SQLite miss/写入，重复配对中位 196→207 ms，p95 噪声内）。
   - **流式图片响应 + gzip 中间件直通**：`serveFile`/缓存缩略图改为 open+io.Copy（不再整文件读入 Go 堆），`gzipMiddleware` 对 image/video 等排除类型在 `WriteHeader` 即直通底层（浏览器带 `Accept-Encoding: gzip` 时不再把整张图片缓冲进 `statusRecorder`）；同时去掉派生缓存 owner 路径上的重复 `cached()` marker 读取。字节/头/304 完全一致（§4）。
   - **默认关闭的诊断**：`go/internal/readtrace`（`JAVSP_READ_TRACE=1`）与既有 `JAVSP_GO_DIAG_ADDR` 回环诊断新增 `GET /debug/readstats`，默认零行为变化。
   - 未改：扫描/索引算法、详情语义、缩略图字节、Python 栈、ffmpeg 抽帧、进程管理；未设 GOGC/GOMEMORYLIMIT、未强制 GC、未全局清缓存、未对共享原片做 fadvise。脚本中的 `posix_fadvise(POSIX_FADV_DONTNEED)` 仅作用于**合成夹具私有文件**，且仅在 Linux 可用。
4. **验证**：`go vet ./...` 干净；`go test ./... -count=1` 24 个含测试包全部 `ok`（含新增 `readtrace`、`stillstore`、gzip 直通测试）；基线 vs 改动后两 Go 二进制 **parity 0 diff**（30 部详情/首屏图冷热两遍、304 条件复验、图搜查询、索引 DB 行摘要、预览字节全部一致；仅把 `collection.updated_at` 运行时钟归一化）。
5. **探索目标未达成/未验证项如实记录**：文件页（闲置≤250、浏览≤350、文件≤150 MiB）在 Windows **未测**；非文件/闲置目标只有 Windows Working Set 代理（warm 稳态 51.8 MiB、冷浏览稳态 ~76 MiB；冷浏览峰值 179–182 MiB 高于 120）；10 分钟空闲本地只跑到 20s（脚本支持 `--idle-seconds 600`，Linux 全量待复测）；NAS/305 部/10k 库、长视频、浏览器临时文件未验证。

## 1. 方法（分阶段、独立进程与数据副本）

- 夹具：30 部影片（`FP-000..029`），每部 poster 600×900、fanart 1280×720、preview 1280×720（前 2 部无 preview 以测试生成）、`extrafanart/` 12 张 1920×1080（每第 3 部含 1 张字节相同副本以覆盖去重），前 2 部为 ffmpeg 生成的真实 6s testsrc mp4，其余为 64KB×8 占位视频；媒体合计 109.8 MiB。`tasks.db`/`media_index.db` 由仓库既有 Python `task_store` 种子生成（与 210 夹具同形）。
- 每阶段：**独立服务器进程 + 独立 data 副本**（从 `fixture/data` 拷贝；`index` 阶段删除 `image-search.sqlite3*`）；合成媒体树只读共享（如 209）；非索引阶段使用 prepare 阶段生成的预置 `image-search.sqlite3`，启动扫描仅 stat 增量、不读图片内容。
- 请求：`startup`（仅健康+登录+就绪）→ `list`（overview 3 次）→ `browse30`（每部按浏览器首屏顺序发 detail、backdrop?width=768、cover/0?thumbnail=true、preview、preview/status、playback、fanart/0..5?width=320）→ `browse30_warm`（在 `browse30` 的 data 副本上**新起进程**再浏览同一 30 部）→ `index`（空索引全量扫描至 ready）→ `preview`（POST 生成 2 部真实视频的预览并 GET）。
- 指标：
  - **逻辑读盘**：Go `readtrace`（opt-in）按路径分类：`original_still`（extrafanart 原图）、`original_poster`、`original_fanart`、`original_preview`、`thumbnail_cache`（含 `.revision` 标记单独可归为 `thumbnail_meta`）、`index_db`/`decision_cache`/`database`、`font`、`video`、`static`、`data_state`；并叠加进程树 `GetProcessIoCounters`（Windows，缓存命中同样计数，已用同一文件读两次验证；ffmpeg/ffprobe 子进程按轮询累积）或 `/proc/<pid>/io`（Linux rchar 逻辑 / read_bytes 存储）。
  - **文件页（仅 Linux）**：cgroup v2 `memory.current` + `memory.stat`（`anon/file/active_file/inactive_file/shmem/kernel/slab/sock/...`）+ `memory.peak`；每阶段脚本读 `--cgroup-dir`（默认 `/sys/fs/cgroup`）。主机 root cgroup 的数值是整机值，不能归因给本进程；脚本在元数据中标注 `cgroup_is_host_root`。**本机 Windows 全为 null**。
  - **内存代理（Windows）**：psutil 进程树 Working Set/Private（Linux 为 VmRSS/RssAnon/RssFile/VmHWM）；**不使用它冒充文件页**。
- 隔离与冷热：Linux 上每阶段开始前只对合成夹具自身文件执行 `posix_fadvise(DONTNEED)`（`--no-drop-fixture-cache` 可关），不使用全局 `drop_caches`、不碰共享原片；建议最终文件页验收时每阶段在独立容器/cgroup 内单跑 `--stages X`，避免跨阶段 page cache 归属混淆。Windows 无 fadvise，但本轮报告不使用文件页口径，读盘计数不受 cache 冷热影响。

## 2. 分阶段结果（基线 vs 改动后，同一夹具/顺序）

基线二进制 = 本分支「诊断/夹具提交」构建（含 readtrace 端点，未含优化）；改动后二进制 = 同一构建 + 本轮优化。两者均在 `JAVSP_READ_TRACE=1` + `JAVSP_GO_DIAG_ADDR` 下测量（默认关闭，不影响产品行为）。

| 阶段 | 指标 | 基线 | 改动后 | 说明 |
| --- | --- | ---: | ---: | --- |
| startup | 负载逻辑读 / 启动读 | 0.00 / 13.07 MiB | 0.00 / 13.04 MiB | 无图片内容读取；13 MiB 为进程启动 DB/配置等未分类残差 |
| list | 负载逻辑读 | 26 ops / 0.01 MiB | 26 ops / 0.01 MiB | 仅概览 JSON/DB |
| browse30（冷首次） | 负载逻辑读 | 144.24 MiB / 3361 ops | 145.28 MiB / 4059 ops | `original_still` 540/127.0 MiB 两边相同；改动后多 ~1 MiB 为 decision DB miss/写入残差 + 2 次 preview 读取（+0.06 MiB） |
| browse30（冷首次） | detail p50 / p95 | 204.3 / 447.1 ms | 210.2 / 519.6 ms | 单轮受共享主机影响；配对重复见 §3 |
| browse30_warm（新进程二开） | 负载逻辑读 | **95.48 MiB** / 3363 ops | **14.12 MiB** / 4014 ops | **−85.2%**；`original_still` 360/85.04 MiB → **0** |
| browse30_warm | detail p50 / p95 | 193.5 / 547.8 ms | **8.9 / 32.1 ms** | 内存 LRU 不跨进程 → 持久缓存命中 |
| browse30_warm | 负载时长 | 11.09 s | 4.16 s | |
| index | 负载逻辑读 / 时长 | 97.74 MiB / 103.9 s | 97.72 MiB / 96.0 s | `original_still` 84.6 MiB 两边相同（增量索引未改）；时长受主机与 CPU 节流噪声影响 |
| preview | 负载逻辑读 | 19.88 MiB | 19.83 MiB | 字体 18.79 MiB 一次性读取占主；视频 6s 子进程 <1.1 MiB |
| preview | 预览图字节 | — | — | 2 部生成结果 sha256 与基线一致（§4） |

readtrace 分类明细（负载窗口增量，MiB）：

| 阶段 | 栈 | original_still | poster | fanart | preview | thumbnail_cache | font |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| browse30 | 基线 | 540 ops / 127.00 | 30 / 2.80 | 30 / 4.03 | 28 / 3.86 | 240 / 6.26 | — |
| browse30 | 改动后 | 540 / 127.00 | 30 / 2.80 | 30 / 4.03 | 30 / 3.92 | 240 / 6.26 | — |
| browse30_warm | 基线 | 360 / 85.04 | — | — | 28 / 3.86 | 480 / 6.28 | — |
| browse30_warm | 改动后 | **0 / 0.00** | — | — | 30 / 3.92 | 480 / 6.28 | — |
| index | 基线 / 改动后 | 358 / 84.56 / 84.59 | 30 / 2.80 | 30 / 4.03 | — | — | — |
| preview | 基线 / 改动后 | — | — | — | 6 / 0.18（image_other 0.05/0.16） | — | 8 / 18.79 |

注：`thumbnail_cache` 480 ops 中包含 240 次 `.revision` 标记读取（改动后 `stillcache` 分类已扩展 `thumbnail_meta` 供后续复测；本轮 JSON 为扩展前采集，标记字节极小）。

## 3. 冷详情延迟配对复测与内存代理

共享主机噪声明显，冷详情 p95 单轮波动大（例如首轮 447→520 ms、内存轮 266→280 ms）。为判定「热路径 P95 回退 >10% 不可放行」，追加 2 轮配对（每轮独立 data 副本，`--stages browse30`，同顺序）：

| 运行 | 负载 s | detail p50 ms | detail p95 ms | 逻辑读 MiB |
| --- | ---: | ---: | ---: | ---: |
| base-r1 | 24.63 | 187.8 | 362.2 | 144.30 |
| base-r2 | 24.62 | 204.9 | 235.6 | 144.30 |
| opt-r1（默认开启持久缓存） | 24.27 | 202.3 | 233.7 | 145.27 |
| opt-r2 | 25.47 | 212.6 | 308.9 | 145.28 |
| opt-off-r1（`JAVSP_STILL_DECISIONS=0`） | 24.76 | 201.8 | 311.4 | 144.30 |
| opt-off-r2 | 25.11 | 207.8 | 247.9 | 144.30 |

结论：冷首次 p50 中位 196→207 ms（+5.6%，与关闭持久缓存的 opt-off 205 ms 接近，来源为 miss lookup/插入 SQLite；总负载时长中位 24.6→24.8 s 在噪声内），冷 p95 中位 299→271 ms（无回退）；warm 二开 p50/p95 均大幅下降（§2）。**未观察到 >10% 热路径 P95 回退**，但冷首次新装无收益（需先产生缓存）。

进程内存代理（Windows Working Set/Private，MiB；20s 空闲，非文件页）：

| 阶段 | 栈 | 负载峰值 RSS | 负载峰值 Private | 负载后 RSS | 20s 稳态 RSS |
| --- | --- | ---: | ---: | ---: | ---: |
| browse30 | 基线 | 182.3 | 182.0 | 144.1 | 78.9 |
| browse30 | 改动后 | 179.0 | 178.7 | 130.6 | 76.4 |
| browse30_warm | 基线 | 207.1 | 206.8 | 153.8 | 152.7 |
| browse30_warm | 改动后 | **53.7** | **53.5** | 51.8 | **51.8** |

说明：warm 稳态 51.8 MiB 远低于 120 MiB 代理目标；冷首次峰值 ~180 MiB 仍高（并发解码 12 张 1080p 的瞬态 + 解码缓冲），属既有问题（209 §15 已归因 `ExtractFeatures/Thumbnail` 分配与 GOGC 2× 目标），本轮未改扫描/解码算法、未设 GOGC/MemoryLimit。

## 4. 一致性（响应、字节、索引、预览）

`scripts/check_halfgo_filepages_parity.py`（同夹具、各自 data 副本，基线 vs 改动后）：**PARITY OK，diff_count=0**。覆盖：
- 30 部详情页全部资源冷/热两遍：状态码、Content-Type、Content-Length、ETag、Last-Modified、Cache-Control、Accept-Ranges、Content-Encoding、响应体 sha256（detail JSON 仅归一化 data 目录与运行期 `collection.updated_at` 时钟，其余键序/值逐字节一致；图片/fanart/backdrop/cover/preview 字节 sha256 完全一致）。
- 条件复验：detail / fanart_0 / backdrop 带 `If-None-Match` 均 304 且响应体/头一致。
- 图搜：`POST /api/image-search/query`（上传夹具剧照）响应完全一致；索引阶段生成的 `image-search.sqlite3` 与基线预置索引对比 `images` 420 行与 `video_bindings` 30 行摘要完全一致（`images_digest=8db021dd…`、`bindings_digest=6ce15e30…`）。
- 预览：2 部真实视频生成状态与 `preview.jpg` sha256、长度一致。

单测补充：`go/internal/artwork/stillstore_test.go`（跨内存缓存重置命中且不重复解码、stat 向量变化失效重算、`JAVSP_STILL_DECISIONS=0` 回退、行数上限裁剪、损坏缩略图按 miss 重算）；`go/internal/httpsrv/response_passthrough_test.go`（gzip 中间件对 image 直通且不缓冲、JSON 仍 gzip）；`go/internal/readtrace/readtrace_test.go`（分类表、开关、流式读取计数）。

## 5. 改动文件与边界

| 文件 | 类型 | 说明 |
| --- | --- | --- |
| `go/internal/artwork/stillstore.go` / `stillstore_test.go` | 新增 | 持久化剧照决策缓存（SQLite WAL `still-decisions.sqlite3`，stat 向量 sha256 主键，placeholder + digest/aspect/32×32 thumb，`touched_ns`，每 256 次写入裁剪到 20000 行；懒打开、失败禁用；`JAVSP_STILL_DECISIONS=0` 关闭） |
| `go/internal/artwork/stillcache.go` | 修改 | `computeStillShared` / `cachedPlaceholder` / `candidatePlaceholder` 在内存未命中时查持久缓存，命中回填内存 LRU；计算成功后惰性写入；语义/键不变 |
| `go/internal/wire/app.go` | 修改 | `wire.New` 按 `opts.DataDir` 配置持久缓存（默认启用，best-effort） |
| `go/internal/artwork/derive.go` | 修改 | 派生缓存 owner 路径去重复 `cached()` marker 读取；缩略图与原图响应改为 `serveArtworkFile` open+io.Copy 流式（头/ETag/Last-Modified/Accept-Ranges 不变） |
| `go/internal/httpsrv/response.go` | 修改 | `statusRecorder` 在 `WriteHeader` 发现排除压缩的类型（image/video/event-stream/304/206/已编码）即直通底层 writer，不再把整张图片缓冲进中间件；JSON 仍按原逻辑 gzip |
| `go/internal/readtrace/readtrace.go` / `_test.go` | 新增 | opt-in（`JAVSP_READ_TRACE=1`）逻辑读盘分类计数；默认关闭时与 `os.ReadFile/Open` 等价 |
| `go/internal/wire/memdiag.go` | 修改 | 既有回环诊断 `JAVSP_GO_DIAG_ADDR` 增加 `GET /debug/readstats`（默认不创建监听/路由不变） |
| `go/internal/imaging/{decode,derivative,collage}.go`、`internal/imagesearch/index.go`、`internal/artwork/{local_stills,preview}.go` | 修改 | 仅把关键读点换成 `readtrace.ReadFile/Open`（默认无行为差异） |
| `scripts/bench_halfgo_filepages.py` | 新增 | 分阶段夹具/测量/报告脚本（Linux cgroup v2 + 私有合成文件 fadvise + 逻辑读/内存代理 + `--compare` + `--self-test`） |
| `scripts/check_halfgo_filepages_parity.py` | 新增 | 两 Go 二进制响应/字节/304/图搜/预览/索引 DB 摘要对照 |
| `docs/reports/213-halfgo-filepages.md`、`213-evidence/summary.json` | 新增 | 本报告与脱敏证据 |

未改：Python 栈、详情/扫描/索引算法、ffmpeg 抽帧、缩略图/预览字节算法、进程管理、CI、NAS。回滚：回退 `stillcache.go` 的持久缓存钩子 + 删除 `stillstore.go`（或用 `JAVSP_STILL_DECISIONS=0` 仅关持久层）；流式/gzip 直通可单独回退 `derive.go`/`response.go`（均有单测与 parity 门）。

## 6. 未验证 / 局限（保持未验收）

1. **文件页口径未测**：Windows 无 cgroup v2，`memory.current/memory.stat` 全为 null；闲置总量≤250、浏览≤350、文件页≤150 MiB 的探索目标**未在本机验证**（不可用逻辑字节/Working Set 代替）。需在 Linux 容器/隔离 cgroup 用 §7 命令分阶段复测；脚本默认 `--idle-seconds 600` 覆盖 10 分钟空闲，本轮本机只跑 20s 空闲观察（无读盘、warm 稳态 51.8 MiB）。
2. **冷首次无收益**：新装/清缓存后首次打开影片仍需读取原图做签名与去重（30 部冷首次 144 MiB 不变），持久缓存只对「重启/再次打开」有效；若需压冷首次，只能从解码/去重算法或索引集成入手（未做）。
3. **非文件目标仅代理**：Windows Working Set/Private 不是 cgroup anon/kernel；冷浏览峰值 ~180 MiB 高于 120 MiB 代理目标（既有并发解码瞬态），warm 稳态 51.8 MiB。
4. **夹具规模**：30 部 × 12 张 1920×1080 + 2 个 6s 视频，不是 NAS 305 部/10k 库；长视频（多帧预览）、真实 FUSE/NAS 延迟、10k `collection` LRU、真实浏览器并发 6 连接与浏览器临时文件未测。字体 18.79 MiB 为一次性读取（属正常资源）。
5. **Linux 路径未执行**：`posix_fadvise`、cgroup 采样、`/proc/<pid>/io` 逻辑/存储分离、每阶段独立 cgroup 建议均只在 Windows 分支通过 `--self-test`（解析/汇总/渲染纯函数）与代码审阅，未在 Linux 实跑。
6. **Windows 子进程短读可能漏计**：ffmpeg/ffprobe 按轮询累积 IO，短于轮询间隔的读取可能漏计（6s 视频影响很小）；readtrace 只覆盖 Go 侧显式替换的读点，SQLite/配置/静态等为「未分类残差」（由进程 IO 总数减 traced 得到）。
7. `-race` 未跑（本机无 gcc）；新增并发点为持久缓存 mutex + SQLite 单连接与既有 LRU/flight 交互，已由全量单测覆盖但未 race 验证。

## 7. 可复验命令

```bash
# 构建（本机）
export PATH="<go1.22.12>/bin:$PATH" GOTOOLCHAIN=local GOPROXY=off GOFLAGS=-mod=mod
(cd go && go vet ./... && go test ./... -count=1 && go build -o /tmp/javsp-go-opt.exe .)

# 基线（诊断提交，无优化）与改动后；夹具只在首次生成
python scripts/bench_halfgo_filepages.py --work /tmp/halfgo2 --films 30 --stills 12 \
  --width 1920 --height 1080 --go-binary /tmp/javsp-go-base.exe --seed-only
python scripts/bench_halfgo_filepages.py --work /tmp/halfgo2 --films 30 --stills 12 \
  --width 1920 --height 1080 --go-binary /tmp/javsp-go-opt.exe \
  --stages startup,list,browse30,browse30_warm,index,preview --idle-seconds 600 \
  --json /tmp/halfgo2/opt.json --report /tmp/halfgo2/opt.md
# 基线对比（同一 work、同一夹具）
python scripts/bench_halfgo_filepages.py --work /tmp/halfgo2 --films 30 --stills 12 \
  --width 1920 --height 1080 --go-binary /tmp/javsp-go-base.exe \
  --stages startup,list,browse30,browse30_warm,index,preview --idle-seconds 600 \
  --skip-prepare-index --json /tmp/halfgo2/base.json --report /tmp/halfgo2/base.md \
  --compare /tmp/halfgo2/opt.json

# Linux 容器/隔离 cgroup 文件页验收（推荐每阶段单独容器/cgroup 单跑）
python3 scripts/bench_halfgo_filepages.py --work /work --films 30 --stills 12 \
  --cgroup-dir /sys/fs/cgroup --go-binary /tmp/javsp-go \
  --stages browse30 --idle-seconds 600 --json /work/browse.json --report /work/browse.md
# 目标核对：报告里 cgroup.peak.memory_current / file / active_file / inactive_file / anon / kernel 与 steady 字段；
# 每阶段数据副本/独占 cgroup 时，file 即该阶段文件页；若在主机 root cgroup 运行，数值为整机值（不可归因）。

# 一致性 + 索引 DB 摘要 + 预览字节
python scripts/check_halfgo_filepages_parity.py --fixture-work /tmp/halfgo2 \
  --base /tmp/javsp-go-base.exe --opt /tmp/javsp-go-opt.exe --work /tmp/halfgo2-parity \
  --index-db-base /tmp/halfgo2/fixture/data/image-search.sqlite3 \
  --index-db-opt /tmp/halfgo2/stages/index/data/image-search.sqlite3 \
  --json /tmp/halfgo2-parity/parity.json

# 诊断开关（默认关闭）
# JAVSP_READ_TRACE=1 + JAVSP_GO_DIAG_ADDR=127.0.0.1:<port> -> GET /debug/readstats
# JAVSP_STILL_DECISIONS=0 -> 关闭持久剧照决策缓存（回退基线行为）
python scripts/bench_halfgo_filepages.py --self-test
```

## 8. 现场来源判断与交接

- 现场 554 MiB `active_file` 与「冷进程重复整库剧照签名/解码」及「首次图片索引扫描」形态一致（30 部合成夹具冷首次浏览 127 MiB `original_still`、索引 91 MiB 原图；规模随影片/剧照数线性增长），但**本机无法证明现场文件页的具体来源**（需 NAS 容器内只读 cgroup 采样 + 我们的 readtrace 或等价文件读取追踪）。
- 可交给协调者的复验：在 Linux CI 或授权容器内用 §7 脚本跑 `browse30`/`browse30_warm`/`index`/`preview`，读取 cgroup `file/active_file/inactive_file` 峰谷与 10 分钟空闲回落；并验证 305 部规模下持久缓存磁盘预算（当前 20000 行 ≈ 最大 ~60 MB 磁盘，305×17≈5185 行约 15 MB）与冷首次收益边界。