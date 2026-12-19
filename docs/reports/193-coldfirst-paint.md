# 193 — 冷进程首次进入影片详情加载慢（剧照 1.1s vs PY 0.7s）

基线：`origin/main` = `0192968b`（半 Go）。分支：`cruz0407/193-coldfirst`。
改动范围：`go/internal/artwork`（stillcache / stillsdup / paths）、`go/internal/imaging`（decode / pillow_resample）、
`scripts/detail_gate.py`（冷进程首击并发门）、本报告。**未改 Python 栈，未改字节/ETag 语义**。

## 0. 结论

1. **根因是 6 份重复的全库剧照解码，不是锁串行、不是目录扫描、不是 91 部数据遍历。**
   冷进程首击时，detail 走 `ClassifyStills`（占位判定 + 去重签名，需全库每张剧照一次纯 Go 解码 +
   Pillow 32×32 LANCZOS 签名），而 `fanart/{index>0}` 走 `fanartPaths -> decideGallery`：5 个并发
   `fanart/1..5` 同时 **digest miss**（无 single-flight），每个请求各自再解一遍**整个剧照库**。
   生产影片 `5fa9eaf665c4` 有 17 张剧照 → 6 个请求 × 17 张 = **102 次**纯 Go 全图解码 + LANCZOS 重采样，
   4 核 NAS 上把 detail 和 5 个 fanart 一起拖到 ~1.1s；`fanart/0`（P15 头部快路径，实际只 2ms）是被
   这 72/102 次并发解码抢满 CPU 才显示 496ms。
2. **修复**：(a) 每张剧照的占位+签名计算按 stat key **单飞**（并发 detail + 5 fanart 共享一次解码：102 → 17）；
   (b) `fanart/{index>0}` 改为**惰性前缀决策**（`fanartPathAt`：头部占位判定 + 只解码到 index+1 张所需前缀，
   不再解整库）；(c) 占位判定头部化（`DecodeConfigReader`，P15 的 fanart/0 快路径推广到所有候选）；
   (d) `pillowRGBBytes` / `pillowResampleH` 去掉每像素 append 与重复取址（输出逐字节不变，golden 测试钉住）。
   语义完全对齐 Python `_fanart_paths`（顺序、占位过滤、`StillDuplicates` 精确 digest + 近重复 32×32 阈值）。
3. **修复前后（本机，冷进程首击并发 detail + fanart/0..5?width=320）**：

| 场景 | 修复前 wall / 单张最慢 | 修复后 wall / 单张最慢 | 加速 |
| --- | ---: | ---: | ---: |
| 门 fixture（12 片，11–12 张 640×360–1280×720） | 205–213 ms / 212 ms | **75–82 ms / 82 ms** | 2.6× |
| 生产形状（17 张 1080p/720p/800×538，`GOMAXPROCS=4`） | **1197 ms / 1197 ms** | **247–264 ms / 263 ms** | 4.5–4.8× |
| 生产形状（同上，默认核数） | 1197 ms | **141–145 ms** | 8.2× |

   PY 同条件（门 fixture）：wall 230.59ms、detail 228ms；GO 修复后 wall 76.2ms（**0.33× PY**），
   单张最慢 75.3ms（门限 250ms）。热态不回退：detail 热 p50 3.9–4.7ms、fanart/0..5 热 p50 1.5–2.0ms
   （与修复前 1.6–1.9ms 同量级；门内 detail_hot p50 4.66ms、stills_hot 4.65ms）。
4. **CI 门**：`detail_gate.py` 新增 `cold_first_gate`（冷 GO vs 冷 PY 同数据副本并发 7 请求：
   wall ≤ PY×1.2、单张 ≤250ms、status/detail JSON/ETag/派生图尺寸一致）。实测 **238 pass / 0 fail**
   （含新门）；`--skip-timing` 231 pass / 0 fail / 1 skip（新门非门禁 skip）。

## 1. 生产 HAR 证据（业主，同会话冷态、浏览器无缓存）

Go（8092，`5fa9eaf665c4`，`fanart_count=17`）：detail `1089ms`(wait 1082)；`fanart/0` `496ms`(wait 491)；
`fanart/1..5` `1060–1112ms`(wait 1084–1108, content-download 1–3ms) → 6 个请求几乎同时开始、同时
在 ~1.1s 结束（典型 CPU 抢满的并发风暴形状）。后续影片 `b9df4aad5ff1`/`ee38239ec545`：detail 27–42ms，
fanart 14–63ms（缓存已热）。

PY（8090，同片）：detail `763ms`(wait 755)；`fanart/0..2` wait 531–641ms；`fanart/3..5` blocked 628–652ms
后 wait 52–94ms（浏览器 6 连接上限 + 服务端已由 detail 的 PIL C 解码暖完 LRU）→ wall ~0.76s。

## 2. 复现与 profile 分段（修复前）

复现工具（临时脚本，未入库）：种子与 `detail_gate` 同形（media_index 影片 + 每片目录 NFO/poster/
fanart/extrafanart），冷启动 Go 二进制、登录、暂停 image-search，起 7 个独立连接 barriered 并发请求
`detail + fanart/0..5?width=320`。

### 2.1 生产形状 17 张 1080p/720p 剧照、`GOMAXPROCS=4`（冷进程首击）

```text
修复前 round0: wall 1197.5ms detail 1171.0ms fanart[0..5]=[86.7, 1136.0, 1197.1, 1143.6, 1154.6, 1194.0]
修复前 round1: wall 1196.5ms detail 1188.9ms fanart[0..5]=[185.0, 1166.5, 1172.7, 1141.1, 1166.4, 1195.7]
```
与业主 HAR（1089 / 496 / 1060–1112ms）同形。

### 2.2 服务端分段（12 张 fixture，JAVSP_PROF 临时埋点，修复前）

```text
detail record(fromTask=false)  0.00ms        ← SQLite/JSON 载入不是瓶颈（不遍历 91 部库）
ClassifyStills stat n=12       1.00ms
WarmStillKeys jobs=12        169.75ms        ← detail 首击主体：全库 12 张解码/签名
ClassifyStills TOTAL         170.75ms
detail tail                  178.95ms
detail TOTAL                 178.95ms

getFanartPath index=0          3.11ms        ← P15 头部快路径（fanartPathZero 2.11ms）
imageResponseInfo width=320   16.46ms        ← w320 派生图写盘（decode+resize+encode）

getFanartPath index=1..5     163–189ms 每个  ← fanartPaths -> decideGallery：digest MISS
  WarmStillKeys jobs=12      163.04 / 164.95 / 169.75 / 179.72 / 187.03 / 187.56 ms（6 次！）
  decideGallery kind=fanart n=12 MISS 163.55–188.07ms
imageResponseInfo width=320   14.30–22.12ms
```
`computeStill` 调用计数：**72 次**（6 个请求 × 12 张；同一张被解 6 遍）。生产 17 张即 102 次。

### 2.3 单张剧照成本（1280×720 fixture，Go 1.22 / windows）

| 段 | 耗时 |
| --- | ---: |
| `imaging.DecodeBytes`（纯 Go jpeg） | 7–10 ms |
| `pillowRGBBytes`（`convert('RGB')`，原 append-per-pixel） | 6–8 ms |
| `pillowResampleH`（Pillow LANCZOS 1280→32，3 通道） | 9–10 ms |
| `pillowResampleV`（32 行） | ~1 ms |
| 合计 `computeStill`（read+sha256+decode+sig+placeholder） | 17–25 ms |

### 2.4 排除项

- **不是 Service 级/文件锁串行**：`stillLRU`/`digestLRU` 只锁 map 操作，没有跨请求的长临界区；
  6 个请求在 profile 里是**并行**各自跑完 WarmStillKeys（163–188ms 同时结束），符合 CPU 打满而非排队。
- **不是派生目录 readdir/stat**：`imageResponseInfo` 整体 14–24ms，`PruneCache` 只读 `data/thumbnails`
  （fixture 6 个文件；生产 ≤4096 文件，非 1.1s 来源）。
- **不是 91 部生产数据**：`TaskDetail` 的 record 载入 <1ms（catalog_detail 按 id 查 SQLite，不遍历库）；
  detail 的 1089ms 全部来自同一片 17 张剧照的全库解码 × 并发放大。
- **detail 首击在 P12 暖缓存之前**：`ClassifyStills` 冷态必须为每张剧照算占位+去重签名（Python 同样
  全库 PIL decode+load），本身是必要成本；问题是它被 5 个 `fanart/1..5` 再重复 5 遍。

## 3. 修复内容

### 3.1 `artwork/stillcache.go`

- `computeStillShared(key)`：按 `stillStatKey`（resolved path+size+mtime_ns+ctime_ns）**单飞**。
  并发请求（detail 的 `ClassifyStills` 预热与 `fanart/{index>0}`）共享同一次 `computeStill`；
  结果写回 placeholder(2048)/signature(512) 两个 LRU（key 与 Python lru_cache 同构，内容变化即失效）。
  入口与持锁后各查一次缓存，避免刚结束的 flight 造成重复解码。
- `cachedSignature` 的 miss 改走 `computeStillShared`（一次解码同时产出占位与签名，不再各解一次）。
- `WarmStillKeys` worker 改走 `computeStillShared`（与其他请求合并）。
- `candidatePlaceholder(key)` + `headerPlaceholder(key)`：占位判定头部化——`imaging.DecodeConfigReader`
  流式读 JPEG 头（到 SOF 即停），宽高比不在 DMM 90/122±0.015 内直接判「非占位」，与 Python
  `validate_image`（非 DMM 比例返回 False）结论一致；仅 DMM 形状才整图解码比对 16×16 参考。
- `stillDecodeCount`（atomic）：测试可断言解码次数。

### 3.2 `artwork/paths.go`

- `getFanartPath(index>0)` 不再调用全库 `fanartPaths`，改用 `fanartPathAt`（**惰性前缀**）：
  - 若全库决策已 memo（`galleryOrders` 命中）直接取 `[index]`；
  - 否则按候选顺序：头部占位过滤 → 只收集「达到 index+1 张」所需的前缀候选 → `WarmStillKeys`
    并行解码这批 → 用 `StillDuplicates` 同序比较（精确 digest + 32×32 近重复 RMS≤3/max≤24）；
    前缀内出现重复/占位时自动再补一张。
  - 语义与 `decideGallery` 完全一致（同一候选序、同一占位过滤、同一去重判定）。
- `fanartPathZero` 改用 `candidatePlaceholder`（头部判定，2.1ms → 亚毫秒级读头）。
- `stillsdup.go`：`stillDuplicates.addSignature` 抽出复用，`addKey` 行为不变。

### 3.3 `imaging`

- `DecodeConfigReader(io.Reader)`：流式读头，避免为判定比例把整张剧照读进内存。
- `pillowRGBBytes`：一次分配 `w*h*3` 并按索引写入（原实现每像素 `append(r,g,b)`，1280×720 占 ~6–8ms）；
  4:2:0/4:2:2 的 YCbCr 走每行基址 + `x/2` 直取（奇原点回退逐像素 `COffset`）。
- `pillowResampleH`：先 reslice 出 tap 窗口再累加，减少每 tap 的重复乘法。
- 输出逐字节不变：`TestPillowLanczosGray16MatchesPillow` / `TestPillowLanczosRGB32MatchesPillow`
  的 Pillow golden 字节、`TestPillowRGBBytesYCbCrMatchesReference`（新）全部通过。

### 3.4 未改

响应字节、ETag/revision、`?v=`/`width` 语义、缓存键布局、`detail` JSON 字段与顺序均未改；
P15 交叉缓存（PY 写→GO 首击 ≤50ms、字节一致、未改写缓存）门继续通过。

## 4. 修复前后对比

### 4.1 冷进程首击并发（detail + fanart/0..5 w320）

fixture（`detail_gate` 12 片、选中片 12 张剧照、默认核数）：

| 指标 | 修复前 | 修复后 |
| --- | ---: | ---: |
| wall | 205.1 / 212.2 / 212.8 ms | **75.5 / 78.2 / 82.0 ms** |
| detail | 183.2 / 186.6 / 192.6 ms | **58.3 / 60.4 / 67.1 ms** |
| fanart/0 | 29.0–142.8 ms | **22.8–31.1 ms** |
| fanart/1..5 | 181.8–211.6 ms | **48.1–81.9 ms** |
| `computeStill` 次数 | 72（6×12） | **12（每张 1 次）** |
| 服务端分段 | detail 178.95ms（ClassifyStills 170.75）；fanart/1..5 163–189ms；imageResponse 14–22ms | detail 39.12ms（ClassifyStills 37.59）；fanartPathAt 22.2(1)/36.7–37.2(2..5)；imageResponse 15–24ms |

生产形状（17 张 1920×1080/1280×720/800×538）：

| 环境 | 修复前 wall / detail / fanart0 / fanart1..5 | 修复后 wall / detail / fanart0 / fanart1..5 |
| --- | --- | --- |
| `GOMAXPROCS=4` | 1197 ms / 1171–1189 / 87–185 / 1136–1197 | **247–264 ms / 246–263 / 34–48 / 112–198** |
| 默认核数 | 1197 ms 同形 | **141–145 ms / 135–145 / 35–43 / 101–141** |

### 4.2 热态（不回退）

| 指标 | 修复前 | 修复后 |
| --- | ---: | ---: |
| detail 热 p50（生产形状 15 轮） | 3.6–4.5 ms | **3.9–4.1 ms** |
| fanart/0..5 热 p50（同） | 1.6–1.9 ms | **1.5–2.0 ms** |
| 门内 detail_hot p50（GO vs PY） | — | 4.66 vs 21.54 ms |
| 门内 stills_hot p50（GO vs PY） | — | 4.65 vs 17.16 ms |
| 门内 stills_conditional p50（GO vs PY） | — | 3.45 vs 17.36 ms |

## 5. CI 门与单测

### 5.1 `scripts/detail_gate.py`：`cold_first_gate`

- 取 fixture 中剧照最多的影片（门 fixture 11–12 张；生产 17 张），并发数 `min(6, stills)`；
  `COLD_FIRST_FACTOR=1.2`、`COLD_FIRST_SINGLE_BUDGET_MS=250`。
- 分别在**全新冷进程**上跑（顺序，避免互相抢 CPU）：拷贝 `fixture/data` 到独立数据目录（无
  `data/thumbnails` 派生缓存）→ 起进程（`_start_cross_server`，登录后 `image-search/pause` 停止后台
  扫描）→ 静置 0.3s → 7 个独立 client（各自 cookie jar）barrier 同刻发 `detail + fanart/0..5?width=320`。
- 断言：
  - **墙钟** `go_wall ≤ py_wall × 1.2`；**单请求** `max(go 各请求) ≤ 250ms`；
  - 7 路 status 均 200；detail JSON 与 PY 逐键一致（key 顺序）；
  - 派生 w320 剧照 ETag 一致、解码尺寸一致（GO stdlib 编码器 vs libjpeg，字节不比）。
- 实测（8 片、hot-rounds 2、second-rounds 2）：**238 pass / 0 fail**，
  `go_wall 76.2ms` vs `py_wall 230.59ms`（0.33×），`go_slowest 75.31ms`，
  detail 75.31 vs 228.36ms，fanart[0..5] GO 35.4–73.2ms vs PY 222.7–230.0ms，failures=[]。
- `--skip-timing`：**231 pass / 0 fail / 1 skip**（新门非门禁 skip，不误报）。
- 报告 payload 新增 `timing.cold_first` 与顶层 `cold_first`。

### 5.2 单测（`go/internal/artwork/coldfirst_test.go`、`go/internal/imaging/pillow_resample_test.go`）

- `TestFanartPathIndexSkipsWholeGalleryDecode`：12 张剧照库请求 `fanart/5` → 只解码 ≤6 张（前缀），
  与全库决策 `[5]` 同一路径。
- `TestFanartPathIndexExtendsPastPlaceholdersAndDuplicates`：库内混入 DMM 占位图与字节重复剧照，
  `fanart/1..N-1` 逐个与全库决策一致，越界返回空（前缀自动延伸）。
- `TestConcurrentDetailAndFanartShareStillDecodes`：`ClassifyStills` + `fanart/0..5` 并发（1280×720 剧照，
  barrier 同刻）→ 总解码次数 ≤ 库大小（每张只解一次，实测 8 次）。
- `TestPillowRGBBytesYCbCrMatchesReference`：YCbCr 4:2:0/4:2:2/4:4:4/4:4:0 与偶数原点子图，快速路径
  与逐像素 `YCbCr.COffset`+`color.YCbCrToRGB` 参考逐字节一致。

## 6. 测试与构建

- `go test ./internal/artwork ./internal/imaging ./internal/wire -count=1`：全部通过；
  `go test ./internal/artwork -run 'TestFanartPathIndex|TestConcurrentDetailAndFanart' -count=5`：5/5 通过。
- `go vet ./...`：通过。
- `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o javsp-go .`：通过（35,669,724 B，静态链接 ELF）。
- `go test ./... -count=1`：artwork/imaging/wire/tasks/… 通过；两个**与本次改动无关的既有 Windows 抖动**
  在整套并发跑时失败（两个包都不依赖 artwork/imaging，已用 `go list -deps` 确认）：
  - `httpsrv TestDirOfAndDirSignatureBasics`：在干净 main（stash 掉本次 `go/internal/{artwork,imaging}`
    改动）同样失败——临时目录新增文件后目录 mtime/ctime 在 Windows 同 tick 内不变；单跑 1/3 通过。
  - `verif TestVerificationEndToEndImportsVerifiedBoard`：单跑 3/3 通过，整套负载下 `state` 竞争成
    `waiting` 而非断言的 `starting`（时间敏感）。
- `scripts/detail_gate.py`：完整计时模式 **238 pass / 0 fail**；`--skip-timing` 231 pass / 0 fail / 1 skip。

## 7. 待协调者（NAS 复验）

1. 用本分支 `CGO_ENABLED=0 GOOS=linux` 二进制替换 8092 预览容器 `/app/javsp-go`，重启冷进程。
2. 冷进程首击并发复测（可用 `scripts/detail_gate.py` 思路或 `curl` 并行）：`5fa9eaf665c4`
   `detail + fanart/0..5?width=320`，记录 wall 与单张耗时；目标 wall ≤0.7s、单张 ≤200ms（本机 4 核
   模拟 247–264ms wall；门 fixture 76ms）。
3. 对照 PY：同片同请求 `fanart/0..5` 响应字节/ETag 与 8090 一致（GO 派生图命中已写缓存时字节相同；
   冷生成时 ETag/尺寸相同、编码字节按既有 P13 口径）。
4. 热态复测 detail ≤15ms、fanart/0..5 单数字 ms；生产最终部署按业主指示。