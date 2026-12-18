# 189·P12 任务详情冷/热性能：Go 版 detail 路径与 fanart/cover 304 重验证修复报告

- 分支：`cruz0407/189-p12-detail`（基于 `cruz0407/189-go-dev@fa211e76`，不合 `main`）
- 范围：`go/internal/artwork`（决策缓存 / 画廊暖缓存 / 304 路径）、`go/internal/imaging`（快速缩放）、`go/internal/wire`（detail 端点）、`go/internal/tasks`（跨平台 ctime）、`scripts/detail_gate.py`（真实数据 CI 门扩场景）、本报告。**未改 Python 栈**。
- 夹具与门：`scripts/detail_gate.py`（99 部、媒体库形态夹具；`media_index` 存片、`tasks` 表为空、每片独立目录 + NFO + poster/fanart/preview + `extrafanart` 剧照库），同一夹具、同一台机器、同一端口口径先后跑 **基线二进制** 与 **修复二进制**。

---

## 1. 结论（同条件实测，99 部夹具）

| 指标（p50，单位 ms） | 基线 GO | 修复 GO | PY（同条件） | 修复 GO / PY |
| --- | ---: | ---: | ---: | ---: |
| detail 冷（首触） | **311.27** | **45.35** | 88.15 | 0.51× |
| detail 热（重复） | **299.79** | **13.36** | 17.13 | 0.78× |
| detail 热二击 | **305.79** | **13.16** | 19.64 | 0.67× |
| fanart/0 冷 | **300.34** | **11.92** | 13.57 | 0.88× |
| fanart/0 热 | **303.16** | **1.73** | 12.83 | 0.13× |
| fanart/0 热二击 | **298.57** | **9.12** | 16.33 | 0.56× |
| **fanart/0 304 重验证** | **300.62**（p95 453.58） | **10.90** | 13.79 | 0.79× |
| backdrop 304 重验证 | 11.99 | 12.33 | 11.31 | 1.09× |
| cover 304 重验证 | 10.75 | 10.96 | 9.50 | 1.15× |
| preview 热 | 2.54 | 2.40 | 18.40 | 0.13× |
| 6 并发 fanart 304 下 preview 排队 | — | **p50 1.85 / p95 2.27**（预算 200） | — | — |

- **门结论**：同一份 `scripts/detail_gate.py` 下，基线二进制 **1982 pass / 4 gating fail**（cold detail、hot detail、304 重验证、热二击四条计时门全部不过），修复二进制 **1986 pass / 0 fail / 0 gating_fail**（字节级 JSON 键序 + 图片字节 + ETag 全部对齐）。
- **NAS 现场问题（本次修复的起因）**：NAS 实测 `fanart/0` 的 **304 条件重验证 GO ≈ 725ms vs PY ≈ 15ms（约 48×）**；本机夹具回归出同一形状（GO 300.62ms vs PY 15.94ms，约 19×，差值由 NAS 每文件 stat 的网络往返放大）。修复后该比值在本机为 0.79×，满足「命中缓存 ≤ PY×1.5」。
- 说明：`热二击 / 304 重验证` 在 Windows 上按**每片批量均值**统计（见 §5），单次采样会在 15.6ms 定时器刻度上出现 1ms↔16ms 双峰；GO 真实 304 成本约 1.1–1.3ms（隔离探针实测，见 §5），门里的 ~11ms 是客户端定时器量化后的同口径读数，两侧同受此影响。

---

## 2. HAR 根因链（NAS 浏览器现场）

1. 剧照/封面响应头为 `Cache-Control: private, no-cache` + `ETag`（与 Python `image_response` 一致），浏览器**每次详情页绘制都必须带 `If-None-Match` 重验证**，不能直接用本地缓存。
2. 详情页一次绘制会并发发出 **6 条 `/fanart/{index}` 重验证**（外加 backdrop/cover），浏览器对同源只有 6 条连接：这 6 条把连接池占满。
3. Go 侧每条 304 在返回前仍要走完整解析链：`getTaskRecord`（SQLite 读 + payload 解析）→ `fanartPaths`（`ReadDir` + 每个剧照 `Info`/`stat` + 排序）→ `isPlaceholder`（**重新解码整张图**做 16×16 DMM 亮度比对）→ `StillDuplicates`（**再读一次 + sha256 + 再解码 + 32×32 缩略图**做 O(n²) 相似度比对）→ 才算出 ETag 比较。Python 侧同样的判断被 `functools.lru_cache`（`_cached_placeholder` 2048 / `_still_signature` 512，键为 `(resolved_path, size, mtime_ns, ctime_ns)`）挡住，所以 PY 15ms、GO 725ms。
4. 6 条 700ms 级的 304 占满连接 → 同一帧里的 `GET /api/tasks/{id}/preview`（剧照预览图）只能排队等连接释放，实测排队 ≈1s → 详情页 UI 卡死 1s。**即：不是 preview 自己慢，而是 304 重验证把连接与 CPU 占满后把 preview 顶到队尾。**

---

## 3. 修复内容（4 层，均保持与 Python 同语义）

### 3.1 stat-keyed 决策缓存（`go/internal/artwork/stillcache.go` + `tasks/ctime.go`）

移植 Python 的两层 `lru_cache`：

- `placeholderCache`（2048，LRU）：`_cached_placeholder` 的占位图判定；
- `signatureCache`（512，LRU）：`_still_signature` 的 `(sha256, aspect, 32×32 thumb)` 签名；
- 键统一为 `(解析后路径, size, mtime_ns, ctime_ns)`，与 Python 键元组一致；`tasks.FileCtimeNs` 提供跨平台 ctime（Unix inode change time / Windows creation time）；
- 目录符号链接解析用 `resolvedDirs` 记忆化（每目录一次 `EvalSymlinks`），与 `stillKey` 共用，保证「扫描得到的键」与「`stillKey` 得到的键」逐字段相同（有 `TestStatKeyOfMatchesStillKey` 守）。

### 3.2 并行预热 + 快速固定点缩放（`WarmStills/WarmStillKeys`、`imaging.TryScaleExact`）

- 冷路径上按 `GOMAXPROCS`（≤8）并行 `computeStill`：一次读盘 + 一次解码同时产出「占位判定」与「去重签名」，把 Python 两次独立 miss 合并成一次；去重顺序不变（仍按画廊顺序串行消费）。
- `imaging.TryScaleExact` 走整数定点 box 预缩 + Catmull-Rom 的快路径（不透明 JPEG 免通用 alpha 合成核），决策结果与固定通用核**逐像素一致**（`TestFastScaleDecisionParity` 守）。

### 3.3 画廊级 stat-vector 暖缓存（`go/internal/artwork/revalcache.go`）——本次续跑新增

304 重验证只关心「哪个文件在 index 上 + 它的 ETag」，但每次都重新做「扫描 + 占位 + 去重」是纯浪费。新增：

- **一次目录读取代价**：`os.ReadDir` + `DirEntry.Info()`（或 `WalkDir` + `Info`）同时给出候选名与 stat 键，供后续占位/去重查找复用，替代原先「每个剧照 3–4 次 stat」（扫描 1 + 占位 1 + 去重 1，路由层再 1）。NAS 上每次 stat 是一次网络往返，这是 304 从 725ms 降到 PY 量级的最大项。
- **决策记忆化**：`decideGallery("fanart", candidates)` / `orderedGalleryPaths("cover", …)` 把「占位过滤 + 去重后的有序列表」/「cover 排名顺序」按**候选 stat 向量**（有序 `(path, size, mtime_ns, ctime_ns)` 的 sha256）记在 256 槽 LRU（`galleryOrders`）里。命中即跳过 O(n²) 32×32 缩略图相似度比对。
- **失效语义与 stillcache 完全一致**：任一文件内容/大小/mtime/ctime 变化、增删、改名、符号链接改指，都会改变 stat 向量 → 必 miss 重算（`TestGalleryCacheInvalidatesOnContentChange/OnAddRemove/OnMtimeTouch` 守）。
- **路由层去重 stat**：`imageResponseInfo` 复用 handler 已取得的 `FileInfo`（fanart/cover 的 304 不再 stat 同一文件两次）；`ClassifyStills` 给 detail 端点用同样「每文件一次 stat」的分类路径。

### 3.4 detail 端点（`go/internal/wire/detail.go`）

`taskDetailTail` 的剧照分类改为 `artwork.ClassifyStills(paths)`：单次 stat + 并行预热 + 缓存命中，替代原来 `WarmStills` + 逐条 `IsPlaceholder` + `UniqueStills` 的三遍 stat。

---

## 4. CI 真实数据门（`scripts/detail_gate.py` 扩场景）

原门只有「cold/hot detail 计时 + 条件请求状态位」，本次扩为 5 个端点（detail / preview / fanart/0 / backdrop / **cover/0**）× 4 个状态（cold / hot / **热二击** / **304 条件重验证**），共 **1986 条断言**：

| 门 | 判定 | 说明 |
| --- | --- | --- |
| cold detail p50 GO ≤ PY×1.5 | 基线 **FAIL**（311.27 vs 88.15）→ 修复 PASS（45.35 vs 88.15） | 冷路径整链 |
| hot detail p50 GO ≤ PY | 基线 **FAIL**（299.79 vs 18.11）→ 修复 PASS（13.36 vs 17.13） | 热路径 |
| **304 重验证 p50 GO ≤ PY×1.5**（fanart/backdrop/cover） | 基线 **FAIL**（stills 300.62 vs 15.94）→ 修复 PASS（stills 10.90 vs 13.79） | 本次新增：`If-None-Match` 命中缓存耗时 |
| **热二击 p50 GO ≤ PY**（全部 5 条路由） | 基线 **FAIL**（detail 305.79 vs 20.79、stills 298.57 vs 18.43）→ 修复 PASS | 本次新增：重复请求不得比首热更慢（NAS 缺陷正是「越点越慢」） |
| 图片条件请求两侧必须 304 | PASS（99×3 条全 304） | 语义门，防「快但错」 |
| **6 并发 fanart 304 下 preview 排队 p50 ≤ 200ms** | 修复 PASS（p50 1.85ms / p95 2.27ms） | 本次新增：HAR 现场复现；preview 排队 = 并发加载耗时 − 自身空载 p50，12 部片逐一采样 |
| 字节级 parity（JSON 键序 / 图片字节 / ETag / 状态码） | 1986/1986 PASS | 未放宽任何归一化器 |

运行方式（与既有一致）：

```bash
python scripts/detail_gate.py --films 99 --work-dir <固定夹具目录> --reuse-fixture \
  --go-binary <目标二进制> --report <report.json>
```

复现本次两组报告（同一夹具目录、同一脚本版本）：

```bash
# 基线与修复各一次（仅 --go-binary 不同）
python scripts/detail_gate.py --films 99 --work-dir %LOCALAPPDATA%/Temp/detail-gate-99-fixed --reuse-fixture \
  --go-binary %LOCALAPPDATA%/Temp/javsp-go-baseline.exe --report %LOCALAPPDATA%/Temp/detail-gate-99-BASELINE-v3-report.json
python scripts/detail_gate.py --films 99 --work-dir %LOCALAPPDATA%/Temp/detail-gate-99-fixed --reuse-fixture \
  --go-binary %LOCALAPPDATA%/Temp/javsp-go-p12.exe --report %LOCALAPPDATA%/Temp/detail-gate-99-FIXED-v3-report.json
```

新增开关：`--second-rounds N`（热二击/304 的每片重复轮次，默认 5）、`--skip-mixed`（跳过并发场景）。

---

## 5. 测量口径与噪声说明（必读）

- **Windows 定时器量化**：客户端（Python `urllib`）单次测得的耗时呈双峰：真实 1ms 级响应若唤醒落在 15.6ms 定时器刻度另一侧，会记成 ~16ms。隔离探针（只起 Go 服务、串行 10 次）实测：`fanart/0` 304 样本 `[1.12, 1.13, 1.19, 24.76, 1.40, 1.21, 1.38, 1.30, 1.10, 1.05]`（中位 ~1.2ms）；`cover/0` 304 中位 ~1.02ms；`backdrop` 304 中位 ~1.3ms。
- 因此 **热二击 / 304 两个门按「每片 N 次批量均值」聚合**（`batch_mean`），再取 99 部片的 p50；量化惩罚对两侧同向叠加，比值仍可比。若改用单次中位，3 样本中位会在 1ms/16ms 两档间抛硬币（首版门 4 部片小样本即出现过 19ms 的假阳性）。
- `cold/hot` 沿用原口径（5 轮中位），与历史报告可比。
- 机器：Windows / AMD Ryzen 5 5600 6-Core / Go 1.24.5（`CGO_ENABLED=0`，纯 Go 解码）；Python 3.12.10 + Pillow（C 解码）。**Go 侧在无 cgo 的纯 Go 解码下取得上述数字**，CI（有 libjpeg-turbo）只会更宽裕。
- 未复测项：NAS 真机 725ms → ? 未在本机重跑（本机无 NAS 挂载）；本次通过「单次 stat + 无重复 stat + 无重复解码」把每请求的 NAS 往返数从 ~4N+4 降到 N+3（N=剧照数），并给出同条件比值门，NAS 复测留给部署侧。

## 6. 测试与构建

- `go test ./...`（含新增 `internal/artwork/revalcache_test.go`：暖命中 / 内容变更失效 / 增删失效 / mtime 触碰失效 / cover 顺序失效 / 键一致性；以及原有 `stillcache_test.go`）
- `go vet ./...`
- `GOOS=linux GOARCH=amd64 go build ./...`
- 基准（`go test ./internal/artwork -bench FanartPaths`，12 张剧照）：
  - `BenchmarkFanartPathsWarm` ≈ **0.205 ms/op**（暖：1 次 readdir + 12 次 stat + 查表）
  - `BenchmarkFanartPathsCold` ≈ **1.731 ms/op**（画廊 memo 失效、逐文件缓存仍命中：含 O(n²) 缩略图比对）

## 7. 变更文件

| 文件 | 变更 |
| --- | --- |
| `go/internal/artwork/stillcache.go`（新） | stat-keyed 占位/签名 LRU、`WarmStills`/`WarmStillKeys`、`resolveDirCached`、`statKeyOf` |
| `go/internal/artwork/revalcache.go`（新） | 画廊 stat 向量缓存（fanart 决策 / cover 顺序）、`ClassifyStills`、`scanGallery`、`statImageFile` |
| `go/internal/artwork/stillsdup.go` | `placeholderForKey` / `addKey`（复用已解析键） |
| `go/internal/artwork/paths.go` | `fanartPaths` / `coverPaths` 改为单次扫描 + 画廊暖缓存 |
| `go/internal/artwork/derive.go` | `imageResponseInfo`（复用 handler 的 stat） |
| `go/internal/artwork/routes.go` | cover/fanart handler 单次 stat 后交给 `imageResponseInfo` |
| `go/internal/imaging/fastscale.go` | `TryScaleExact`（定点快缩放，判定语义不变） |
| `go/internal/wire/detail.go` | 剧照分类改 `ClassifyStills`（单次 stat） |
| `go/internal/tasks/ctime.go`（新） | 跨平台 ctime 访问器 |
| `go/internal/artwork/stillcache_test.go` / `revalcache_test.go`（新） | 缓存/失效/并行/奇偶性测试 |
| `scripts/detail_gate.py` | 5 端点 × 4 状态、304 耗时门、热二击门、6 并发混合排队门、批量均值口径 |
| `docs/reports/189-p12-detail.md` | 本报告 |