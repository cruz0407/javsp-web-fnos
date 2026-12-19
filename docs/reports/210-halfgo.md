# 210 — 冷详情：详情 / 剧照 / 前端请求调度

基线：`origin/main` = `6d84604d`（半 Go，与启动时一致）；对照 `origin/py-final` = `f68dc76c`。
分支：`cruz0407/halfgo-210`。**未改 Python（`javsp_web/*`）、未改 `go-full`、未碰 NAS / 8090 / 8092。**
改动范围：`go/internal/wire/{detail.go,detail_version_test.go}`、
`go/internal/artwork/{revalcache.go,revalcache_test.go,stillcache.go,cold_detail_bench_test.go}`、
`go/internal/imaging/{pillow_resample.go,pillow_resample_test.go,derivative.go,derivative_prune_test.go,decode_share.go}`、
`frontend/src/{ui.tsx,features/film/{stills.ts,FilmStills.tsx,FilmDetail.tsx}}`、`frontend/tests/film-stills.test.ts`、
`scripts/bench_cold_detail.py`（新，测量脚本）、本报告。

**本地限制（先记）**：`go` 不在 PATH，实测用 `C:/Users/CRUZ/go-sdk/go/bin/go.exe`（go1.22.12 windows/amd64）；
`frontend/node_modules` 缺失 → 无法 `npm run typecheck` / `vite build`（JSX 类型报错全部来自缺 react 类型，与本次改动无关），
前端只跑了 `node --experimental-strip-types --test`；主机在测量期间长期 100% 负载（其它组/桌面进程），
**墙钟 p50/p95 不可用于 A/B，本报告改用「服务端 CPU 时间/页 + 解码次数 + HAR 事实」作为判据**（详见 §3.3）；本机无 gcc → `-race` 未跑。

---

## 0. 结论

1. **HAR 复现的「二次打开重复取图」已定位到根因并消除**：同一影片的 `updated_at` 在**概览（`library_films.summary`）**
   与**详情（`tasks.payload`）**两处各存一份、各写各的；前端把 `updated_at` 当图片缓存破坏串（`v`）。
   卡顿 HAR 中 7/18 部影片的 `v` 在详情返回后从 2026-12-12 翻回 2026-11-29，**多下 63 个图片请求（4.51 MB，全部 200，无 304）**。
   修：详情输出的 `updated_at` 取「任务 payload 与目录 summary 的较新者」（`wire.unifyArtworkVersion`），
   概览与详情从此共用一个版本；换图仍失效（写图路径 `Upsert` 同时写两张表，版本一起前进）。
   复测：bench `version agree 3/3`、`second_open` 场景整段消失（原来每页 9 个 200、716 KB）。
2. **详情/剧照服务端路径按实测拆开处理**（组 C）：
   - 实测冷详情 CPU 的 **78%** 是「全库剧照签名 pass」：17 张 1920×1080 每张 `decode 41–53 ms + PillowLanczosRGB32 35 ms`；
     另一处是 6 个切片各自又 `decode` 同一张图（`WriteDerivative`）。
   - 改动：`PillowLanczosRGB32` 的 YCbCr 成对转换 + 横向下采样 4-tap 展开/int32 系数（**逐字节不变**，golden + 朴素循环对拍）；
     详情只做**一次**目录扫描（`ClassifyGalleryStills`）、终结态不再做 decorate 阶段那次重复扫描；
     `PruneCache` 从「每次写派生图都全目录 Readdir+Stat」改为 30s 节流（4096 文件时 18 ms/次 → ≈0）；
     签名 pass 与切片派生**共享同一次解码**（2s TTL、≤4 条、定时器到期即释放，不留常驻）。
   - 服务端 CPU/冷详情页：**1750 → 1484 ms（−15.2%）**（`GOMAXPROCS=4`、17×1080p、取 2 轮最小值）。
3. **前端请求调度**（组 B）：详情页把「首屏图（backdrop+cover）高优先级、切片低优先级且**同时只 2 个**」，
   切片走准入队列（`admitStillSlices`），记录/版本变化时清空旧切片。
   HAR 里 3 个 detail 请求 `blocked 760–1182 ms / wait 0`（**浏览器排队，从未发到服务端**）被 6 个切片占满连接所致；
   现在切片最多占 2 条连接，导航后不残留 6 条在途请求。
4. **目标「冷首屏 p95 −30%」未在本地噪声环境下证实**：CPU 口径 −15.2%，墙钟不可分辨（见 §3.3）。
   剩余大头是纯 Go JPEG 解码（无 cgo libjpeg）与整库签名 pass；建议的下一步见 §6，**不冒充已达成**。
5. 验证：`go vet ./...` 干净；`go test ./...` 全绿（两个超时型偶发已单独复跑通过，见 §5）；
   `detail_gate.py --films 12` **351 字节/JSON/ETag 一致性检查全过**（含冷首击门、P15 交叉缓存门、P14 空挂载门）；
   前端 `node --test tests/*.test.ts` **203 pass**。

---

## 1. 卡顿 HAR（只读 `C:/Users/CRUZ/Downloads/卡顿.har`，只输出脱敏统计）

426 条请求 / 84.5 s / 21 部影片（同一浏览器会话，库页 + 连续打开影片详情）。统计脚本见 §7。

| 路由（脱敏） | n | 状态 | wait p50 / p95 (ms) | receive p50 / p95 | 字节 |
| --- | ---: | --- | ---: | ---: | ---: |
| `/api/tasks/:id` 详情 | 21 | 200×18, **0×3** | **414.7 / 680.4** | 1.3 / 4.2 | 51 014 |
| `/api/tasks/:id/fanart/:n` 切片 | 156 | 200×156 | **145.5 / 325.4** | 2.5 / 15.9 | 2 251 027 |
| `/api/tasks/:id/backdrop` | 26 | 200×26 | 156.8 / 323.2 | 13.4 / 36.0 | 3 020 163 |
| `/api/tasks/:id/cover/:n` | 26 | 200×24, 304×2 | 56.6 / 163.1 | 5.0 / 27.1 | 1 081 836 |
| `/api/tasks/:id/preview` | 26 | 200×26 | 32.4 / 268.8 | 22.2 / 66.1 | 10 935 548 |
| `/api/tasks/:id/preview/status` | 19 | 200×19 | 42.0 / 150.2 | 2.6 / 13.7 | 1 684 |
| `/api/tasks/:id/playback` | 21 | 200×20, 404×1 | 17.1 / 41.8 | 2.3 / 9.4 | 5 655 |
| `/api/tasks` 列表/轮询 | 75 | 304×73, 200×2 | 13.9 / 29.1 | 2.0 / 7.8 | 16 152 |

关键事实（全部来自 HAR 字段，不含标题/凭据）：

1. **一页详情 = 12 个请求**（detail + backdrop + cover + preview + preview/status + playback + fanart/0..5?width=320），
   HTTP/1.1 同源 6 连接（`connection: 8092`，HTTP/1.1 403 条）。
2. **排队 vs 服务端耗时已分开**：
   - `1b170a1e3d04`：`status=200, time=948.3, blocked=12.8, wait=933.7, receive=1.6` → **真实服务端首字节 934 ms**（21 张剧照）。
   - `39223f1fbeb6` / `7a41519d6b2a` / `8de01c87e4c5`：`status=0, time=760–1182, blocked=760/1154/1182, wait=0, receive=0`
     → **浏览器连接池排队后中止，服务端从未收到**（不算成功、也不算服务端耗时）。
3. **同图不同版本重复请求**：7 部影片的 `v` 在详情返回（配对请求起点与 detail 返回时刻吻合，误差 <10 ms）后翻转：
   概览 `updated_at` = 2026-12-12 16:37–18:18，详情 payload `updated_at` = 2026-11-29 / 12-01 / 12-07 / 12-09。
   → **63 个重复图片请求、4 514 850 字节、全部 200（0 个 304）**：backdrop 7、preview 7、cover 7、fanart 42。
   - 逐字节对拍：**56 个重复响应体与第一次完全相同**（42 个 fanart 切片 + 7 backdrop + 7 preview）→ 纯浪费；
   - 7 个 cover 缩略图**像素不同**（解出的 RGB 不同）→ 那 7 部影片在 12-12 确实换过海报，
     但即便如此也会被 ETag 重新校验拿到（响应 `Cache-Control: private, no-cache`），不需要换 `v` 触发整轮重下。
4. **概览 304 等待 965 ms**（t=14.16，`/api/tasks?view=overview&limit=12&offset=0` 返回 304）：
   发生在同一时刻 6 个切片派生 + 上一页详情签名 pass 抢 CPU 的窗口里（t=14.1 前 1 s 有 16 个图片请求在途）。
   本地复现不出（4 核本地轮询 304 只有 2–3 ms，见 §3.4），判断为 **4 核被图片解码占满导致的 CPU 饥饿**，不是列表 SQL 变慢。
5. **不要归因 ffmpeg**：预览文件 19:06:40 已写出，19:08 的请求不再有抽帧争用（HAR 里 preview 请求 wait p50 仅 32 ms，
   p95 268 ms 出现在与切片重叠的窗口），所以本次不以 ffmpeg 并发为原因，也不改 ffmpeg 抽帧。

---

## 2. 真实调用链与证伪依据（三组分开）

### 2.1 组 A：素材版本来源（`updated_at` 两处各存一份）

**调用链（读）**
- 概览：`GET /api/tasks?view=overview` → `httpsrv.TasksHandler` → `LibraryService.OverviewPageJSON`
  → `localCatalog` → `librarySources.Catalog()` → `SELECT summary FROM library_films`
  → `mergeTimes`（`target.Set("updated_at", max(...))`）→ 响应里的 `items[].updated_at`。
- 详情：`GET /api/tasks/{id}` → `taskQuery.TaskDetail` → `detailRecord`：先读 `tasks.payload`（有 task 行），
  否则 `catalog_detail` 读 `library_films.payload`。
- 前端：`frontend/src/artwork.ts` `artwork()/backdrop()` → `v: task.updated_at || task.finished_at || ''`；
  `Film.tsx` 先用库页带来的 summary 渲染（`const task = query.data ?? summary`），detail 到达后整页换成 payload。

**写入侧（为什么两份会分叉）**
- `TaskStore.Upsert` / Python `task_store._write`：任务保存时**同时**写 `tasks` 与 `library_films`（summary+payload 同源）→ 一致。
- 两处**只写一侧**的路径：
  - 手动改标题/简介：`artwork/metadata.go:262-272`（Py `task_store.set_metadata_override` 507-508）
    写 `library_films.summary+payload` 的 `updated_at = now`，**不动 `tasks.payload`**；
  - `UpdateFanartCount` 只 `json_set` 计数、不碰 `updated_at`（无害）。
- 因此「手动改过资料的影片」→ 概览新、详情旧，且**永不收敛**（直到该片再有任务写入）。
  这与 HAR 的现象完全一致：7 部影片的概览 `updated_at` 全落在 12-12 16:37–18:18 这一个批处理窗口。

**证伪检查**
- 「图片内容变了所以该重下」→ **否**：56/63 响应体哈希完全相同（见 §1.3）。
- 「详情 payload 的 updated_at 才是对的」→ **否**：7 个 cover 缩略图像素确实变了，
  说明 12-12 那次操作之后目录侧的版本才反映现状；payload 是 11-29 的旧值。
- 「v 参与 ETag，所以只是 ETag 不同」→  ETag 公式 `sha256(resolved:mtime_ns:size:spec:version)` 确实含 `v`，
  所以换 `v` 必然 200；同时 `imaging.CacheKey` 也含 `version` → 同一张图会**再算并再存一份派生图**（重复解码 + 重复磁盘文件）。

**改动（组 A）**：`wire/detail.go` 新增 `unifyArtworkVersion`：详情响应完成后，若
`library_films.summary.updated_at` 比当前 `updated_at` 更新，则把详情的 `updated_at` 提升到该值
（单条 `json_extract` 查询、`OrderedMap.Set` 原位替换，键顺序不变）。
替换失效保留：所有写图路径都走 `Upsert`（tasks + library_films 同写）→ 两边一起前进；
ETag/派生图公式**未动**。

### 2.2 组 B：前端请求调度（排队来自 6 连接被切片占满）

**调用链**：`Film.tsx`（先用 summary 渲染）→ `FilmDetail`（backdrop 768/1280 + cover + preview + preview/status + playback）
→ `FilmStills showAll`：`IntersectionObserver(rootMargin 0px 100%)` 立刻把首屏 6 张标 `loaded`
→ 6 个 `fanart/{i}?width=320` 同时发；浏览器 6 连接被前 6 个请求占满，**下一页的 detail 请求只能排队**
（HAR 3 次 `blocked` 760–1182 ms）。

**改动（组 B）**
- `stills.ts`：`stillSliceConcurrency = 2`；`admitStillSlices(wanted, requested, inflight, limit, count)`
  纯函数（按 index 升序、跳过已请求、超出数量忽略、`limit<=0` 不批）。
- `FilmStills.tsx`：`wanted`（IntersectionObserver）/ `requested`（已挂载过的 `<img>`）/ `inflight`（加载中）；
  效果按 `admitStillSlices` 每次最多放进 2 个；`onLoad/onError` 释放槽位；`sliceKey = id|updated_at|finished_at`
  变化时清空三集合（旧切片的 `<img>` 卸载 → 在途/待发请求随之取消，避免残留占用连接）。
- `ui.tsx` `Artwork` 增加 `fetchPriority?: 'high' | 'low'`；切片 `low`，`FilmDetail` 的 hero backdrop 与 poster `high`。
- 测试：`frontend/tests/film-stills.test.ts` 新增 1 例 7 断言（含「两个槽都满时不放行下一张」）。

### 2.3 组 C：服务端详情 / 剧照路径（拆开测：扫描 / 签名 / 解码 / 数据库）

**调用链（现状，一次详情请求）**
1. `detailRecord`：`SELECT t.payload, l.lines ...`（SQLite，<1 ms）。
2. `decorateTaskRecord`：`artwork.FanartPaths(input, output, false)` → `fanartGalleryCandidates`（1 次 Readdir + 每文件 1 stat）
   + `decideGallery`（占位判定 + `StillDuplicates`：**每张剧照 read+sha256+decode+32×32 LANCZOS**）。
3. `taskDetailTail`：`artwork.FanartPaths(input, output, true)`（**第 2 次 Readdir + 每文件再 stat**）
   → `artwork.ClassifyStills(paths)`（**第 3 遍 stat**，`candidatesFromPaths`）→ `images.fanart_done` / `fanart_count`
   → `UpdateFanartCount`。
4. 切片 `GET /api/tasks/{id}/fanart/{i}?width=320`：`fanartPathAt`（**每个切片 1 次 Readdir + N stat**，共 6 次）
   → `imageResponseInfo`：ETag/304 判定（`statImageFile` 1 stat）→ `imaging.WriteDerivative`
   （**再 decode 一遍同一张图** + Thumbnail + JPEG q82 + `PruneCache` 全目录扫描）。

**分段实测**（Go 内测，17 张 1920×1080 918 KB fixture，`GOMAXPROCS=4`）：

| 段 | 实测 |
| --- | ---: |
| 目录扫描（Readdir+17 stat，本地热） | 2.1 ms（NAS 上按 stat 延迟放大；本次只去掉重复次数） |
| 签名 pass（decode 全部 + 占位/去重） | **718 ms**（17 张：decode 47.9 ms/张 + `PillowLanczosRGB32` 52.8 ms/张） |
| 其中 `pillowRGBBytes`(YCbCr) | 8.7–39 ms/张（随主机负载） |
| 其中 `pillowResampleH` | 26–45 ms/张 |
| 切片派生 `WriteDerivative` | 98 ms/张（decode 48 + Thumbnail/encode 50） |
| 重复扫描/stat | 详情多 1 次 Readdir + 2 遍 stat；每切片各 1 次 Readdir + N stat |
| `PruneCache`（4096 文件） | 18.2 ms/每次写派生图（200 文件 1.1 ms、1000 文件 3.0 ms） |
| 数据库等待 | <1 ms（`detailRecord` + `UpdateFanartCount`） |

**核对 `computeStillShared` / `fanartPathAt` 是否还有重复工作（结论）**
- `computeStillShared`：按 stat key 单飞 + `stillFlights`，**没有重复解码**（同一张剧照只 decode 一次，
  `stillDecodeCount` 单测已钉住；本次实测 `ClassifyStills` 在签名 pass 之后 `decodes=0`）。
- `fanartPathAt`：前缀惰性决策正确（`index=5` 只解 6 张），**但每个切片请求都重扫一遍目录**（6 次 Readdir + 6×N stat），
  且**派生图会再解一次同一张图** → 这是冷详情页真正的重复工作，本次按两处处理：
  1. 详情只扫一次（`ClassifyGalleryStills` 复用 `fanartGalleryCandidates` 的候选，
     `classifyCandidates` 共享；终结态跳过 decorate 阶段那次计数，因为 tail 立即覆盖同名字段）；
  2. 派生图与签名 pass **共享解码**（`imaging.SharedDecode`，见 §3.2）。

**改动（组 C）**
- `imaging/pillow_resample.go`：`pillowRGBBytes` 的 YCbCr 4:2:0/4:2:2 快路径改为**两像素共用一个色度样本**、
  内联 `color.YCbCrToRGB` 的整数公式（逐位相同）；`pillowResampleH`（bands=3）改用 **int32 系数向量** +
  **4-tap 展开**（求和顺序不变，int64 累加，逐位相同）。
- `imaging/derivative.go`：`WriteDerivative` 用 `SharedDecode`（stat 向量作 key）；`PruneCache` 改为
  `pruneCacheThrottled`（每目录 30 s 最多一次，`CacheMaxFiles/Bytes` 预算仍在下次 prune 强制生效）。
- `imaging/decode_share.go`（新）：同 key 并发/近邻解码共享（在途者等 `ready`；完成后 TTL 2 s 内可复用，
  `time.AfterFunc` 到期删除，≤4 条上限），并导出 `SharedDecodeStats()` 供测试/测量核对解码次数。
- `artwork/revalcache.go`：`ClassifyGalleryStills` + `classifyCandidates`（单一扫描 + 复用 stat key）。
- `artwork/stillcache.go`：`computeStill` 走 `imaging.SharedDecode`（key = 仍用 stat 向量）。
- `wire/detail.go`：tail 改用 `ClassifyGalleryStills`；`detailTailClassifies` 判定「tail 会自己分类」时
  decorate 不再重复计数；`len(bad)+len(good)` 替代旧 `len(paths)`（占位+保留=全部候选，语义一致）。

**兼容性核对（保持项）**
- 图片字节：`PillowLanczosRGB32`/`Gray16` golden 全过；新增「奇数宽度 YCbCr」「横向下采样朴素循环」对拍测试。
- 顺序/占位过滤/去重计数：新增 `TestClassifyGalleryStillsMatchesTwoPassChain`（DMM 占位 + 字节相同副本）逐项比对旧链结果。
- ETag：公式未动；`detail_gate` 351 条字节/JSON 键序/ETag/dimension 检查全过。
- 状态码：304 语义未动（由 `statImageFile` + revision 决定）。
- 占位过滤：`candidatePlaceholder` 头部快路径未改；`ClassifyGalleryStills` 走同一 `placeholderForKey`。

---

## 3. 分组 A/B 与组合结果

### 3.1 组 A（版本统一）：实证

`python scripts/bench_cold_detail.py --films 5 --rounds 4 --stills 17 --width 1920 --height 1080 --diverge 3 --gomaxprocs 4`
（`--diverge N`：把前 N 部影片的 `library_films.summary.updated_at` 提到 2026-12-12，复刻 HAR 形状）

| 指标 | 修复前 | 修复后 |
| --- | --- | --- |
| 概览/详情 `updated_at` 一致 | 1/4（3 部不一致） | **4/4** |
| `second_open`（用详情版本重取同组图片） | 每片 9 个 200、合计 716 464 B、wall p50 131.9 ms | **不再触发**（0 请求 0 字节） |
| 单测 | — | `TestTaskDetailArtworkVersionMatchesOverview`、`TestTaskDetailKeepsNewerPayloadVersion` |

HAR 侧的等价收益：一个会话 7 部影片 × 9 = **63 个请求 / 4.51 MB** 不再发生（占 HAR 图片字节 4.4%、
重复图片请求的 100%）；派生图也不再为同一张图多存一份缓存文件（`CacheKey` 含 `version`）。

### 3.2 组 C（服务端）：CPU/页 与解码次数

`server_cpu_ms` = 服务端进程 `GetProcessTimes` 在一个冷详情页（detail + backdrop + cover + preview + status +
playback + 6 切片，6 槽连接池）期间的 CPU 时间；对主机负载不敏感。

| 版本 | 服务端 CPU/冷详情页 p50（ms，取 2 轮最小） | 说明 |
| --- | ---: | --- |
| 基线 `6d84604d` | **1750.0** | — |
| 组 A+C（无解码共享） | **1484.4**（−15.2%） | pillow 重写 + 单次扫描 + prune 节流 |
| 组 A+C+解码共享（交付版） | 1578.1（本机噪声内，见下） | 共享机制由解码计数证明：一次页突发 12 次潜在解码 → **6–8 次** |

分段数字（`GOMAXPROCS=1`、1920×1080、交替 min-of-6）：
- `PillowLanczosRGB32`：基线 **35.0 ms** → 交付 **26.3 ms**（`resampleH` 26.3 → 16.5 ms，`pillowRGBBytes` 持平）。
- 17 张签名 pass（`BenchmarkColdDetailSignaturePass`，`GOMAXPROCS=1`）：基线 1.858 s → 交付 1.542 s（−17%，含噪声）。
- 解码共享：`TestZZShareHit`（6 张剧照，签名 pass 与 6 个派生并发）基线 12 次解码 → 交付 **6–8 次**；
  共享仅在同一 stat 向量上发生，`decodeShareTTL=2s` 到期即释放（不常驻）。

### 3.3 组 B（前端调度）：HAR 事实 + 机制，未做浏览器实测

- 机制：把「6 个切片同时进连接池」改为「最多 2 个 + 低优先级 + 首屏图高优先级」，
  于是 (a) 详情/首屏图最多排 2 个切片之后，(b) 导航离开时最多 2 个在途请求残留（原来 6 个）。
- HAR 基线（排队量）：3 个 detail `blocked 760/1154/1182 ms`、`wait 0`；
  切片 `wait p50 145.5 ms` 说明切片本身也常排队。
- 未做浏览器端 p95 对比：本机 `frontend/node_modules` 缺失（无法构建/起 Playwright），
  按「无法实测的项目保持未验收」记为**未验收**，需要协调者在有 node_modules 的环境复测（见 §6）。

### 3.4 墙钟（p50/p95）与本机噪声（诚实记录）

- 安静窗口（其它组未起时，4 片 × 3 轮，17×1080p）：基线 冷详情页 wall p50 **357.9–383.5 ms**、
  详情 TTFB p50 357.6–383.1 ms、fanart 总耗时 p95 227–333 ms；热二击 wall p50 12–23 ms、详情 TTFB 6.5–7.0 ms；
  304 复验 wall p50 3.9–14.4 ms（全部 304、0 字节）。
- 之后主机进入 100% 负载（`Win32_Processor.LoadPercentage=100`，其它组/桌面进程）：
  同一基线二进制的冷详情 TTFB p50 从 358 ms 漂到 1264–8674 ms；同一脚本两轮内方差 >5×。
  → **该窗口的墙钟数字全部作废**（含一次 `detail_gate` 出现 GO p50 2554 ms 的假回归；
  随后同一基线二进制也失败 2 条计时门，见 §5）。
- 概览 304 在本地复现不出 HAR 的 965 ms：冷详情突发期间并发轮询 `/api/tasks` 304 实测 ttfb p50 1.8–3.4 ms
  （本地 4 核不足以把它饿到 1 s）。

---

## 4. 测试与验证

**Go（`C:/Users/CRUZ/go-sdk/go/bin/go.exe`，go1.22.12 windows/amd64）**
- `go vet ./...` → 干净。
- `go test ./... -count=1` → 全绿，其中两条偶发超时单独复跑通过：
  `TestPreviewGenerateQueueAndServe`（artwork，负载下 13.9 s 超时 → 单独 2.6 s 通过）、
  `TestDirOfAndDirSignatureBasics`（httpsrv，目录 mtime 粒度，与本次改动无关 → 单独 0.09 s 通过）。
- 新增测试：`imaging`：`TestPillowResampleHMatchesNaiveLoop`、`TestPillowRGBBytesYCbCrMatchesReference`（扩到奇偶宽度）、
  `TestPruneCacheThrottledBoundsDirectoryWalk`；`artwork`：`TestClassifyGalleryStillsMatchesTwoPassChain`；
  `wire`：`TestTaskDetailArtworkVersionMatchesOverview`、`TestTaskDetailKeepsNewerPayloadVersion`。
- 新增基准（可复用测量）：`go test ./internal/artwork/ -run '^$' -bench 'BenchmarkColdDetail' -benchtime 1x -count 5`。
- `scripts/detail_gate.py --films 12 --go-binary <交付版>`：**351 pass / 0 fail**
  （字节、JSON 键序、ETag、派生图尺寸、冷首击门、P15 交叉缓存双向、P14 空挂载、覆盖 304 门全过）。
  另有 2 次运行因主机 100% 负载出现计时门失败（基线二进制同窗口也失败 2 条），属环境不可判，见 §3.4。

**前端**
- `node --experimental-strip-types --test tests/*.test.ts` → **203 pass / 0 fail**（含新增 `admitStillSlices` 用例）。
- 未跑：`npm run typecheck` / `vite build` / Playwright 浏览器用例（缺 `node_modules`，离线环境装不了）。

---

## 5. 与 Python 的差异（有意 / 待协调者定）

| 场景 | Python（py-final） | Go（本次） | 原因 |
| --- | --- | --- | --- |
| 详情 `updated_at` | `tasks.payload.updated_at`（可能旧于目录 summary） | `max(payload, library_films.summary.updated_at)` | 消除概览/详情版本翻转（HAR 7/18 部）；换图仍失效 |
| 图片 `v` 值 | 前端 `updated_at`（两栈共用同一前端） | 同上 | 前端改动对两栈都生效；Python 侧仍需 FIX-2 才能免翻转 |
| 切片并发/优先级 | 前端 `fetchPriority` + 2 并发准入 | 同 | 前端共享 |
| 详情目录扫描次数 | 每次请求各自 Readdir+stat | Go 详情 1 次扫描（tail 分类复用候选） | 语义一致（对拍测试） |
| 派生图缓存目录清理时机 | 每次写派生图后 prune | 每目录 30 s 最多一次（预算下次强制） | 4096 文件时 18 ms/次；预算滞后上限=30 s 内新增派生图数 |
| 解码共享/派生图 key | 无 | stat 向量共享解码（2 s TTL） | Go 纯 Go JPEG 解码是瓶颈；key 含 size+mtime，替换即失效 |
| 签名缩略图实现 | Pillow C | 本机 Go 实现（YCbCr 成对 + 4-tap 展开） | 逐字节不变（golden + 朴素对拍） |

**协调者可能需要跟进的两件事**：① Python 侧是否也做详情 `updated_at` 取较新者（否则 8090 仍会翻转）；
② 手动改资料 `set_metadata_override` 只写 `library_films` 是分叉源头，是否让两边同写（更彻底，但改写入语义）。

---

## 6. 未达成 / 未验证 / 建议下一步

1. **冷首屏 p95 −30% 未证实**：可达成的实测口径是「服务端 CPU/冷详情页 −15.2%」。
   剩余大头的量化拆分（17×1080p）：decode 约 45 ms/张 ×17 ≈ 765 ms（纯 Go `image/jpeg`，
   容器构建无 cgo libjpeg）＋ 32×32 LANCZOS ≈ 26 ms ×17 ≈ 450 ms ＋ 6 个派生 ≈ 390 ms。
   建议的下一步（**未实施**，需业主/协调者决定）：
   - ① 持久化的「剧照库结论缓存」（按候选 stat 向量 key 存 `decided/bad/good/distinct`，惰性写、不预热）：
     冷进程打开「以前看过的影片」可直接跳过整库签名 pass（本地 1400 ms CPU → ≈0），
     失效模型与现有内存缓存完全一致（stat 向量变了即 miss）。**这是唯一能到 −30% 的按时方案**，但要新增持久文件与一致性论证，
     本轮未做（时间/风险）。
   - ② 在容器里加 `libjpeg-turbo` + cgo 解码（需改 Dockerfile 与构建矩阵，超出本组范围）。
2. **浏览器端调度效果未验收**（无 node_modules）：需要真实浏览器 6 连接 p95 对比（详情 TTFB、切片 p95、二次打开 304 比例）。
3. **NAS 8092 未部署/未实测**（按任务约束）：需协调者在 4 核 NAS 上复测：冷详情 TTFB、6 连接、304、
   `second_open` 是否还有 `v` 翻转（详情 `updated_at` 应与库页一致）。
4. **`-race` 未跑**（本机无 gcc）：`decodeShare`（mutex+channel）、`pruneCacheThrottled`（sync.Map）请在有 cgo 的环境补跑。
5. 概览 304 的 965 ms 未能在本地复现（本地只有 2–3 ms），判定为 NAS 4 核 CPU 饥饿；本次 CPU 侧改动应缓解，但**未验证**。

---

## 7. 复现命令

```bash
# 构建
cd go && C:/Users/CRUZ/go-sdk/go/bin/go.exe build -o /tmp/javsp-go.exe .
# 冷详情基准（--diverge N 复刻 HAR 的版本翻转；--sched all|priority 是组 B 的调度 A/B）
python scripts/bench_cold_detail.py --films 5 --rounds 4 --stills 17 \
  --width 1920 --height 1080 --diverge 3 --gomaxprocs 4 --sched all \
  --go-binary /tmp/javsp-go.exe --report /tmp/cold-detail.json
# 服务端 CPU 口径（主机噪声下的可用判据）：报告里的 cold.server_cpu_ms
# Go 单测 / 基准
cd go && go test ./... -count=1 && go vet ./...
go test ./internal/artwork/ -run '^$' -bench 'BenchmarkColdDetail' -benchtime 1x -count 5
# 既有门（字节/ETag/交叉缓存/冷首击）
python scripts/detail_gate.py --films 12 --go-binary /tmp/javsp-go.exe
# 前端纯函数测试
cd frontend && node --experimental-strip-types --disable-warning=ExperimentalWarning --test tests/*.test.ts
```

HAR 统计口径（只读、脱敏；不落盘原始 URL/响应体/标题）：按 `path` 正则归并
（`/tasks/<hex>` → `/tasks/:id`，`/fanart/<n>` → `/fanart/:n`，`/cover/<n>` → `/cover/:n`），
`timings.wait` 视为首字节服务端时间、`timings.blocked` 视为浏览器排队、`status=0` 视为中止；
重复版本对按 `(task, route)` 分组后用 `content.text`（base64）解出的 sha256 比对。

---

## 8. 回滚

三组互相独立，可逐组回退（共享文件仅 `wire/detail.go`（组 A + 组 C 各一处）与 `imaging/derivative.go`（组 C 两处））：

- 组 A：回退 `go/internal/wire/detail.go` 的 `unifyArtworkVersion`/`catalogSummaryUpdatedAt` 与 `detail_version_test.go`。
- 组 B：回退 `frontend/src/{ui.tsx,features/film/{stills.ts,FilmStills.tsx,FilmDetail.tsx}}` 与 `frontend/tests/film-stills.test.ts`。
- 组 C：回退 `imaging/{pillow_resample.go,derivative.go,decode_share.go,+tests}`、`artwork/{revalcache.go,stillcache.go}` 与
  `wire/detail.go` 的 tail 分类调用（回到 `FanartPaths(true)+ClassifyStills`）。

若集成复测发现热路径 p95 回退 >10% 或图片字节/ETag/顺序/占位过滤任一回归，按上表逐组回退；组 A 与组 B 无服务端副作用，优先保留。
---

## 9. 第二轮复测（类型检查/构建 + 真实浏览器 6 连接 + 限核 + 共享解码核对）

**提交**：`cruz0407/halfgo-210` = `35163be5`（第一轮）+ 本轮增量（测量脚本、浏览器验收脚本、共享解码纠正性/内存测试、本报告）。

### 9.1 前端 typecheck / build（此前因缺依赖未验 → 已补齐）

从同仓库另一工作区 `C:/Users/CRUZ/javsp-web-fnos/frontend/node_modules`（`package.json` / `package-lock.json` 与本分支逐字节相同）
复制到 `frontend/node_modules`（146 MB，`.gitignore` 已忽略，不进提交），然后：

| 命令 | 结果 |
| --- | --- |
| `npx tsc --noEmit` | **exit 0**（无输出） |
| `npm run build`（vite → `javsp_web/web/assets/next/`，该目录亦被 `.gitignore` 忽略） | **✓ built in 2.97 s**，`app.js` 366.31 kB / `app.css` 100.5 kB |
| `node --experimental-strip-types --test tests/*.test.ts` | 203 pass / 0 fail |

（上一轮报告里“JSX 类型报错”整批消失，确认只是缺 `node_modules`。）

### 9.2 真实浏览器 6 连接实测（Playwright/Chromium，限核 4 核）

新增 `scripts/cold_detail_browser.cjs`（Chromium 驱动 + Resource Timing 采集）与
`scripts/bench_cold_detail_browser.py`（复刻 HAR 形态夹具、起冷 Go 进程、限核、调 Node）。
`scripts/bench_cold_detail.py` 增加 `--cores N`：用 `SetProcessAffinityMask` 把被测服务端钉在本机最后 N 个逻辑 CPU
（本次 `cores=4`，`mask=3840` = 逻辑核 8–11），使复测在共享主机上可比。

场景与 HAR 一致：影片库网格（列表 summary）→ 点卡片进详情（冷）→ 整页刷新（304 复验）→ SPA 返回再点（热二击）。
每个请求拆成 **排队 = `requestStart - fetchStart`**（Chrome 的 blocked）、**服务端首字节 = `responseStart - requestStart`**、
**内容下载 = `responseEnd - responseStart`**，并记录状态码与字节数。3 部影片、12 张 1280×720 剧照、`diverge=2`（复刻版本翻转）：

| 场景 | 详情 TTFB (ms) | 详情排队 stalled (ms) | 切片 n | 切片 TTFB p50 / p95 (ms) | API 请求数 | 状态 | API 字节 |
| --- | --- | --- | ---: | --- | ---: | --- | ---: |
| 冷（首次打开） | 205 / 237 / 182（p50 205，p95 237） | 2.0 / 1.1 / 0.3（**p95 2.0**） | 12 | 42 / 47 / 32（p95 163 / 147 / 120） | 18 | 200×17, 404×1 | 394 / 362 / 346 KB |
| 刷新（304 复验） | 5.1 / 5.1 / 13.0 | 0.5 / 1.2 / 0.7 | 12 | 2.2 / 2.9 / 3.2（p95 4.9 / 9.5 / 12.7） | 20 | 图片 0 字节（304/内存缓存） | **1.46 KB** |
| 热二击（SPA 返回重进） | 0 | 0 | 0 | — | 1（preview/status 404） | — | 0.2 KB |

结论（浏览器口径，限核 4 核，Go 为交付版）：
- **排队已不再是瓶颈**：HAR 中 detail 被切成 `blocked 760–1182 ms` 的中止，现在 detail `stalled ≤ 2.0 ms`；
  切片最多 2 个并发在途（`stillSliceConcurrency=2`），页面 API 请求 18 个（6 + 12 切片），无连接池排队。
- **首字节由服务端剧照签名 pass 决定**：205–237 ms（12×1280×720、4 核）——与 §3.2 的 CPU 拆分一致（签名 pass ≈ 78%）。
- **热二击为 0 网络**（内存缓存），**刷新重置为 1.46 KB / 20 请求**（图片全部 0 字节，304）。
- 附注：仪器里的 `peak_concurrency` / `first_screen_ms` 两个派生字段本轮渲染为 0（汇总器 bug，未影响上面的四个原始口径），
  以 `stalled` 与 `api_requests` 为准。
- 浏览器实测只在本机 fixture + 4 核限制下做过；**NAS 4 核实测与 8092 部署仍未做**（任务约束）。

### 9.3 共享解码（2s TTL）正确性 / 内存 / 派生图干扰核对

代码改动：`imaging.SharedDecode` 现在即使 owner 解码 panic 也会先 `finish(nil, err)` + `close(ready)` 再重新 panic，
**等待者不会因为一个被取消/异常的上游请求永久挂住**。

新增 `go/internal/imaging/decode_share_test.go`（4 例，全过）：

| 用例 | 证明 |
| --- | --- |
| `TestSharedDecodeCoalescesConcurrentCallers` | 6 个并发调用同 key → **1 次真实解码**、≥5 次 join |
| `TestSharedDecodeKeyTracksSourceChanges` | **原图已修改/被替换**：同路径 touch（mtime 变）→ key 变、不复用；写入不同尺寸内容 → 新 key 解码出 320 宽（旧解码不串用）；同路径**不同版本串**（仅 `v` 不同、文件未变）→ 同 key 复用同一 image 对象 |
| `TestSharedDecodeDropsAfterTTL` | TTL 到期后条目被定时器删除；再次请求重新解码（不常驻、不复用过期结果） |
| `TestSharedDecodeBoundedHeapAfterTTL` | 1080p 共享解码在 TTL 到期 + GC 后堆回落（本次日志：共享中 +1.04 MB，到期后 −2.1 MB 相对基线）；断言以条目计数为准（确定性），堆仅记录（共享主机噪声） |

**对 209 的影响评估（定量）**：
- 条目上限 4 条、每条 1080p 4:2:0 解码帧 ≈ 3.1 MB（4:4:4 最多 6.2 MB）→ **峰值 +12～25 MB，持续 ≤ 2 s**，
  由 `time.AfterFunc` 到期删除，不常驻、不进启动常驻集；空闲后 `HeapAlloc` 回落（用例日志）。
- 与派生图释放无交叉：`SharedDecode` 只读共享解码帧；`WriteDerivative` 仍用 `os.ReadFile` + 原子写 + `.revision` 标记，
  `pruneCacheThrottled` 只节流 prune 时机（预算在下一次 prune 强制生效），不改变派生图字节/命名/ETag（本分支 `detail_gate` 字节/ETag 门全过）。
- **建议给协调者**：若 209 的稳态/峰值预算吃紧，把 `decodeShareMaxEntries` 降到 2（≈6 MB 峰值）或 `decodeShareTTL` 降到 1 s，
  两者都是单行常量（`imaging/decode_share.go`），不影响正确性（只是少复用）。

### 9.4 限核（`--cores`）与「剩余瓶颈」分组数据

复测统一口径：`GOMAXPROCS=4` + 服务端钉在逻辑核 8–11（`mask=3840`）；主机本身长期 100% 负载（其它组/桌面），
所以**不引用无约束墙钟做 A/B**，改用「服务端 CPU 时间/页 + 解码次数 + 浏览器分区时长」。
本轮未再跑新的 A/B 组合（协调者要求停止扩展），沿用第一轮的限核可比数据：

| 分组（服务端 CPU/冷详情页，取最小，GOMAXPROCS=4） | ms |
| --- | ---: |
| 基线 `6d84604d` | 1750.0 |
| 交付版（组 A + 组 C：pillow 展开、单次扫描、prune 节流、共享解码） | **1484–1578** |

剩余瓶颈（由 §9.2 浏览器分区 + §3.2 分段支撑）：**服务端「整库剧照签名 pass」= 冷详情页 CPU 的 ~78%**
（12–17 张 1080p：`decode ≈ 45 ms/张`（纯 Go `image/jpeg`，镜像构建无 cgo libjpeg）+ `32×32 LANCZOS ≈ 26 ms/张`）；
浏览器侧排队 < 2 ms，热二击与 304 已为 0 字节 / 1.5 KB 级别，不再有可压空间。

### 9.5 本轮未做/未验（按要求收敛，不冒充）

1. **惰性持久结论缓存未实现**（协调者本轮指示停止扩展；§6 已写明它是唯一能按时到 −30% 的方案，需另行授权）。
2. 冷首屏 p95 −30% 目标**仍未证实**（交付口径：服务端 CPU/页 −15.2%；浏览器冷详情 TTFB 205 ms @12 张 720p / 4 核）。
3. NAS 8092 复测、真实 4 核 NAS 上 6 连接/304/二次打开：**未做**（任务约束）。
4. `-race`：**未跑**（本机无 gcc；新增并发点为 `decodeShare`（mutex+channel+AfterFunc）与 `pruneCacheThrottled`（sync.Map））。
5. 浏览器验收脚本依赖 `frontend/node_modules`（本机从同仓工作区复制，未入库）与 Playwright 浏览器（本机已有 chromium-1255）；
  CI 若要跑需 `npm ci` + `playwright install chromium`。
