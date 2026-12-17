# 189 阶段A·A3 报告：fnos bridge / 图像 / 搜图 v2（Go 一次性落地）

分支：`cruz0407/189-a3-fnos`（从 `cruz0407/189-go-dev` 的脚手架基线开始）。
改动范围：仅 `go/internal/fnos/`、`go/internal/imaging/` 及本包测试；`contracts/`、`main.go`、`go.mod`、他人目录未改。

## 1. 交付内容

### 1.1 `go/internal/fnos`（fnos bridge，对齐 `javsp_web/fnos_bridge/`）
| 文件 | 对应 Python | 说明 |
|---|---|---|
| `config.go` | `config.py` | `BridgeSettings`/`DefaultSettings`(env)/`Merged`/`Validate`(中文消息逐条)/`ToHostPath`(最长整前缀、保留大小写)/`LoadSettings`/`SaveSettings`(temp+0600+rename) |
| `cron.go` | `config.py` validate(croniter) | 5 段 cron 合法性（`*`、`*/n`、范围、列表、月/周名），错误消息同文案 |
| `nfo.go` | `nfo.py` | Kodi/Emby NFO：`<movie>` 包裹、outline/releasedate/year/runtime 回退、genre+tag 去重保序、actor、`uniqueid type=num/cid`、`is_adult` |
| `video_match.go` | `video_match.py` | `MatchVideo`(exact/single/ambiguous/missing，多点 stem 不二次剥)、`FolderMixed`、`MovieFileKey`、`AmbiguousReason` |
| `mediapath.go` | `scrape_status.py` | `VideoExtensions`、`InternalMediaPath`(.javsp-txn-*/.javsp-backup-*)、`NFOForVideo`、`PathKey = normcase(abspath)` |
| `state.go` | `state.py` | `fnos_sync_state.db`：WAL+busy_timeout=15000、`meta/entries/pending/batches` 建表 + `artwork` 列迁移；**签名 payload 与 Python `json.dumps(sort_keys,separators)` 逐字节一致**；`Enqueue/ForPaths/Pending*/Entries/ScanEntries(不遍历媒体目录)/MarkSuccess(+Many 批写)/MarkSkipped/MarkFailure/Begin/Finish/RecoverInterrupted/Stats`；单轮 `RunCache` 目录快照缓存 |
| `trimdb.go` | `trimdb.py` | `trimmedia.db`：`timeout30+busy_timeout=15000`、缺库报错含挂载提示、`_load_columns`、**首写备份**（`VACUUM INTO` 一致快照含已提交 WAL 页，命名 `.nfo-bridge-<YYYYmmdd-HHMMSS>-<hex8>.bak`，每 handle 一次，失败 `ErrBackupFailed` 中止写入）、**每片一次事务**(`WithDeferred` 延迟 BEGIN，首个写入才备份+开事务；错误整片回滚)、`UpdateItem`(列存在过滤/空值跳过/overwrite/与实时行 diff 不 bmup update_time)、`UpdateOverviewIfEmpty`、`EnsurePerson`+头像(`FetchAndStore` 独立提交点)、`UpdateArtwork`、`LinkPerson`、`PruneActorAliasLinks`、`SetTags`、`RegisterSubtitles`、`FindItemForVideo`(Video 优先→Directory)、`ItemsForDirectory`(LIKE 通配转义+仅直属子项)、`SameValue`(字符串形式比较) |
| `pins.go` | `pins.py` | `fnos_poster_versions.json` 版本注册表（md5 分片路径 `/ab/cd/<kind>-<guid>(-vN)?.webp`，原子写 0600），`PinPattern/VersionOf/NextVersion/Pinned/Remember/FilmLock`；poster 扁平字段+farkind 保留 |
| `runner.go` | `runner.py` | `RunOnce`：mode/scope 归一、**无基线自动升级全库**、**挂载守护**（全不可达=error+failed=known+保留 entries/pending；部分=WARN+failed+保留）、`CollectNFOFiles`、`candidatesForRun`(full/incremental/batch)、缺失 NFO→unreachable 保留/否则 forget+failed、`repairCandidates`(目标/图片漂移)、`overviewMissingTargets`(只补空 overview，重复检查空值)、`HandleNFO`(解析→匹配→混合目录规则→演员别名归并→deferred 写→syncArtwork)、`SyncArtwork`(版本递增、复用免重编码、共享 references 迁移、旧版本清理)、50 条 `MarkSuccessMany` 批写、结果/批记录/基线/subtitles 钩子、每路径都跑 400px 巡检并回填 `thumb_*` 字段 |
| `refresh.go` | `refresh.py` | 定向强刷：`RefreshError{Status}`、`connection`(503 文案)、外部/手动海报保护 409、版本递增 `PinNextVersion`、**写文件→`BEGIN IMMEDIATE` 改列→回读引用数校验→失败回滚并删除新文件**、提交后清理无人引用旧版本、`adoptStamp` 回写增量 artwork、`PinsRemember`、定向缓存清理（`JAVSP_FNOS_TRIM_CACHE_DIR`+`/trim/cache`，仅含 guid/basename 的文件，深度≤2，不跟随符号链接）、返回机制/边界说明 |
| `audit.go` | `audit.py` | 400px 展示图巡检：状态文件 `fnos_thumb_audit.json`(cursor/failures 合并写)、缓存边界探测/扫描/展示图候选与历史残留、解码→**多箱裁切 MAE(同一 CatmullRom 重采样)**、阈值 FRESH8/STALE22、`fresh/stale/unverified/protected/concurrent_skip`、重试上限 3、轮巡游标有界批(默认 8)、全库覆盖、失败不清缓存不写库、`AuditStatus` |
| `images.go` | `images.py` | 头像下载（Chrome/122 UA、HTTP 200、非空、大小上限、代理；无代理时不使用环境代理）、`StoreImage`(key 清洗/两位分片/JPEG 也存 .webp) |
| `manager.go` | `manager.py` | 设置缓存/`SaveSettings`/日志环/`NotifyScrapeCompleted`（即使关闭自动同步也入队 pending） |

### 1.2 `go/internal/imaging`（图像 / 搜图 v2）
| 文件 | 对应 Python | 说明 |
|---|---|---|
| `luma.go` | `frame_quality.py` | **Pillow `convert('L')` 精确整数式** `(R*19595+G*38470+B*7471+0x8000)>>16`（ITU-R 601-2 + 0x8000 舍入）、population stddev、阈值 `BLACK_MEAN=12 / FLAT_DEVIATION=3 / FLAT_BLACK_MEAN=28`、不可读=黑帧 |
| `decode.go` | PIL 解码/EXIF/alpha | JPEG/PNG/GIF/WebP/BMP 解码、JPEG EXIF orientation(1..8) 转置、`FlattenAlpha` 白底合成（特征路径） |
| `resize.go` | `thumbnail`/LANCZOS | `CatmullRom` 统一重采样、`Thumbnail`(保持比例仅缩小)、`ToRGB` 保留原通道丢弃 alpha（对齐 Pillow `convert('RGB')`，非预乘）、Python `round`(half-even) |
| `webp.go` / `webp_cgo.go` / `webp_stub.go` | Pillow `save('WEBP', quality=90, method=4)` | **cgo libwebp**（`WebPConfigInit` + `quality`/`method` + `WebPConfigValidate` + `WebPPictureImportRGB` + `WebPMemoryWriter` + `WebPEncode`，与 Pillow `_webp.c` 同库同参）；产物 `ArtworkWebPOptions=q90/m4`、`FanartWebPOptions=q88/m4`；非 cgo/Windows 构建返回 `ErrWebPUnavailable`（**绝不换编码器**） |
| `cachekey.go` | `artwork.py` | `CacheKey` 复刻 `_cache_key`(sha256(resolved) + `-sha256(version)[:16]` + `-width`)、`Revision/ETag`(`resolved:mtime_ns:size:spec:version`)、`DerivativeBox`、宽度集合/`COVER_BOX`/预算常量 |
| `derivative.go` | `artwork.py` | `WriteDerivative`(EXIF 转置→缩略→JPEG q82 原子写→`.revision`→按预算清旧)、`PruneCache`、`InvalidateDerivatives` |
| `mae.go` | `audit.py` | `SmallSize`(CompareSide=96, Python round)、`CropBoxes`(fit + center/left/right 或 center/top/bottom 去重)、`MAE`(ImageChops.difference 语义)、`BestMAE`(参考图与每个裁切**同一重采样**) |
| `collage.go` | `local_preview.py` | 4 列×≤40 帧、320×180、头 132、颜色常量、`x/image/font/opentype` + CJK 字体候选（/usr/share/fonts/noto*、wqy、DejaVu、Windows msyh 等，TTC 用 `ParseCollection`）、`ellipsize` 二分、时长/大小标签、时间戳描边、JPEG q85 原子写；`JAVSP_PREVIEW_FONT` 可覆盖字体 |
| `features.go` | `image_search_features.py` | **`MODEL v2` = `pixel-hash-v2`**（weights_required=false, semantic=false）；8MB/16MP/边长≥8/单帧(动图检测)/MIME 一致校验；`thumbnail(640)` → 9×9 灰度 dhash(水平+垂直 128bit) + 6×6 `YCbCr`(BT.601)；`DifferenceHash` 与 Python 位序一致；`Score` 复刻 ratio±0.14、汉明≤32、色差≤14、平坦度<24 拒绝、`round(min(.999,1-.4d/128-.6e/85),4)`。**明确不像素级复刻 Pillow LANCZOS，上线需重建索引** |

## 2. 测试与 parity 证据（114 个 Go 测试，`go test ./...` 全绿）

本机（Windows, Go 1.22.12, CGO_ENABLED=0）运行：`go test -count=1 ./...` → `internal/fnos ok ~13s`，`internal/imaging ok`。

### 高风险逐条（inventory §21）
| # | 高风险点 | 测试 |
|---|---|---|
| 1 | trimmedia 首写备份（命名/仅一次/WAL 快照/失败中止） | `TestBackupBeforeFirstWriteIncludesWALSnapshot`（另一连接 WAL 未 checkpoint 行必须进备份；备份为写前快照；二次写不再备）、`TestBackupFailureAbortsWrite`（`ErrBackupFailed`/标题未写/无 .bak/dry-run 不备）、`TestRunActorAliasesAndConvergence`（备份含收敛前引用） |
| 2 | 每片一次事务 | `TestPerFilmSingleTransaction`（4 类写入共 1 次 `CommitCount()==1`；deferred 内报错整片回滚；成功块每次 +1）、`TestSetTags`/`TestUpdateArtwork`/`TestUpdateOverviewIfEmpty` |
| 3 | 增量基线/游标（键/签名/50 批写/artwork 迁移/无基线升级） | `TestSignatureGoldenParity`（**与 Python `state.signature()` 实跑输出 `147d0468…` 逐字节一致**）、`TestSignatureSeesInRunCacheChanges`、`TestPathKeyNormcase`、`TestState*`（含 pre-164 `artwork` 列迁移、`MarkSuccessMany`、批次/中断恢复）、`TestRunFlushesSuccessInFifties`、`TestRunIncrementalNoOpAndSingleChange`、`TestRunOverview*` |
| 4 | 挂载断开=保留不是清空 | `TestRunMountDisconnectedKeepsRecords`（全不可达 error+failed=known+entries/baseline 保留；全库断开不清基线；恢复后 unchanged）、`TestRunPartialUnmountWarnsAndKeepsRows`（部分=WARN+failed+保留，恢复后 unchanged=2） |
| 6 | WebP 字节（同 libwebp q90 method4） | `go/internal/imaging/testdata/webp_golden.json`（从 **Pillow 12.3.0 / libwebp 1.6.0** 生成源 PNG 的 q90/q88 method4 digest）；`TestWebPGoldenDigest` 在 cgo+libwebp 构建逐字节比对（本机无 cgo → **SKIP**）；`TestArtwork*`/`TestRefresh*` 用可注入 encoder 覆盖写入/版本/回滚/摘要整链 |
| 6b | WebP **解码**颜色（studio-range YCbCr→RGB，对齐 libwebp/Pillow） | `imaging/webp_decode.go`：`x/image/webp` 返回 VP8 原始 studio-range YCbCr（Y 16..235），Go `image.YCbCr` 按全范围解释会把白色 240 解成 222（全图 MAE ≈11.8），Linux/cgo 下 `TestAuditFreshCompressionAndCropZeroWrites` 因此被误判 unverified（`目标 WebP 与源图差异不足以确证 11.5`）。`DecodeBytes` 对 webp 结果调用 `NormalizeWebPDecode`（libwebp `VP8YUVToR/G/B` 定点系数），`luma.go` 也统一走 `DecodeFile`。`testdata/poster_q90.webp` 与 `webp_golden.json` q90 digest 逐字节相同；`TestWebPYUVToRGBStudioRange`、`TestDecodeWebPColoursMatchLibwebp`（Pillow 解码 (10,10)=(240,240,240)、MAE≤FRESH_MAE） |

| 7 | 黑帧判定 | `TestLumaPillowParity`（Pillow 12.3.0 `convert('L')` 实值 11 组）、`TestGrayPixelsAndStatsParity`（16×12 定值图案灰度 sha256 + mean/stddev 与 Pillow 一致）、`TestBlackFrameThresholds`（12/28/29 边界、0/40 棋盘非平坦、损坏/缺失=黑）、`TestToRGBMatchesPillowConvertRGB`(RGBA→L=[76,150]) |
| 8 | 搜图特征 BLOB（升 v2 重建） | `TestModelV2Declaration`、`TestDifferenceHashGolden`（Python `difference_hash` 实值水平/垂直/全 0/全 1）、`TestExtractFeaturesShapeAndDeterminism`（16B gradient+108B colors+sha256 digest+ratio=ln(w/h)，MIME 校验）、`TestYCbCrConversion`、`TestScoreSemantics`（digest 1.0、ratio 0.15 拒绝、汉明 32→0.9 / 33→0、色差 15→0、平坦→0、0.999 上限）、`TestOpenFeatureImageLimits` |
| 9 | 拼图/预览产物（视觉等价） | `TestCollageSizeLayout`(4 列 40 帧 1280×1932、2 列 5 帧 640×672、clamp)、`TestDurationAndSizeLabels`、`TestComposeStructureAndColors`(JPEG 可解、尺寸 1280×492、头底色(14,14,14)、5 帧各自颜色、时间戳渲染、空帧与缺帧报错) |
| — | 审计 MAE + found/updated/skipped/failed/unchanged 一致性表 | `TestCropBoxesMultiBox`/`TestMAEAndBestMAEMultiBox`/`TestSmallSizeMatchesPythonRound`；`TestAuditStaleDisplayRefreshedOnUnchangedSync`、`TestAuditFreshCompressionAndCropZeroWrites`、`TestAuditUnreadableAndUncertainAreUnverified`、`TestAuditUnmountedCacheMarksAllUnverified`、`TestAuditCurrentCacheMissingAfterRefresh`、`TestAuditSharedAndExternalReferencesProtected`、`TestAuditRetryLimitStopsRepeatedFailures`、`TestAuditIncrementalRotationBounded`、`TestAuditDatabaseUnavailableMarksUnverifiedWithoutAdvancingCursor`；**一致性表 `testdata/consistency_table.md` + `TestConsistencyTableRowByRow`（13 场景逐行断言 found/updated/skipped/failed/unchanged，含全断开/部分断开/overview/刮削批次/试运行）** |
| — | 事务回读校验失败回滚 | `TestRefreshReadbackFailureRollsBackAndRemovesNewFile`（触发器让 UPDATE 被忽略→回读 0≠updated→`RefreshError 500`、旧引用/旧文件保留、新版本文件被删、版本注册表不变）、`TestRefreshPosterVersionedAndReadbackVerified`（v2→v3、引用迁移、旧文件清理、缓存定向清理、stamp/pin 更新）、`TestRefreshProtectsExternalPoster`(409)、`TestRefreshMissingDatabaseAndImageDirErrors`(503) |

### 其它测试文件
`config_test.go`（ToHostPath 最长整前缀/大小写/反斜杠、Validate 中文消息逐条、Merged 类型转换、保存 0600 往返、cron、Manager 入队）、`nfo_test.go`、`video_match_test.go`、`state_test.go`、`trimdb_test.go`、`runner_test.go`、`artwork_test.go`、`pins_test.go`、`images_test.go`（httptest UA/上限/非 200/代理/分片存储）、`batch_test.go`、`consistency_test.go`。imaging：`luma_test.go`、`cachekey_test.go`、`features_test.go`、`mae_test.go`、`collage_test.go`、`derivative_test.go`、`webp_test.go`（含 `ArtworkWebPOptions` 常量断言）。

## 3. 集成方（协调者）需要做的事

### 3.1 go.mod 依赖（本包未改 go.mod；以下为本地验证通过的最小 `go mod tidy` 结果，Go 1.22）
```go
require (
	golang.org/x/image v0.15.0
	modernc.org/sqlite v1.29.10
)
// indirect: github.com/dustin/go-humanize v1.0.1, github.com/google/uuid v1.6.0,
// github.com/hashicorp/golang-lru/v2 v2.0.7, github.com/mattn/go-isatty v0.0.20,
// github.com/ncruces/go-strftime v0.1.9, github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec,
// golang.org/x/sys v0.19.0, golang.org/x/text v0.14.0, modernc.org/gc/v3 v3.0.0-20240107210532-573471604cb6,
// modernc.org/libc v1.49.3, modernc.org/mathutil v1.6.0, modernc.org/memory v1.8.0,
// modernc.org/strutil v1.2.0, modernc.org/token v1.1.0
```
（SQLite 驱动注册名为 `"sqlite"`，包内已 blank import `modernc.org/sqlite`；若 A2 统一改用其他驱动需协调。）

### 3.2 cgo libwebp 构建依赖（**必须**，否则 WebP 编码返回 `ErrWebPUnavailable`）
- 编译：`CGO_ENABLED=1`，安装 `libwebp-dev`（pkg-config 名 `libwebp`）+ C 编译器（gcc/clang）。
- Dockerfile 建议：`apt-get install -y --no-install-recommends libwebp-dev pkg-config`（多阶段构建时保留 `libwebp7` 运行时库）。
- **digest 稳定性**：Pillow 12.3.0 内置 libwebp **1.6.0**；Go 侧链接的系统 libwebp 需同版本（或经 stage B 实测证同版本 digest 一致），否则 `TestWebPGoldenDigest` 会失败并提示版本漂移。基线/升级 Pillow 时必须同步重跑该测试。
- 构建标记：`webp_cgo.go` = `//go:build cgo && (linux || darwin || freebsd)`，其余平台/无 cgo 走 `webp_stub.go`。

### 3.3 接线约定
- 全局配置：`fnos.DataDir`（默认 `env JAVSP_WEB_DATA_DIR` 或 `"data"`）、`fnos.VendorDir`（默认 `vendor/JavSP`，用于 `data/actress_alias.json`）；`fnos.DefaultCacheDirs` 默认 `[]string{"/trim/cache"}`。主进程启动时设置一次即可（或用 `fnos.SetDataDir`）。
- 入口：`fnos.RunOnce(settings, logFn, RunOptions{DryRun, Mode, Scope, Paths, Resumed})` 返回 `*Summary`（JSON tag 与 Python summary 键一致）；`fnos.RefreshPoster(settings, RefreshMatch{GUID,Path,Title}, taskID, folder, source, manual, log)`；`fnos.AuditRun(settings, log, AuditOptions)`；`fnos.AuditStatus()`；`fnos.NewManager()`。
- 字幕刷新阶段：`fnos.RefreshSubtitles = func(videos []string) (message string, count int)`（由 A2/整合层注入 `subtitles.refresh_fnos_subtitles` 等价实现；未注入则跳过）。
- `RefreshPoster` 的影片解析（Python `refresh.resolve_film/_folder_for/_match`，依赖 task_store/playback/path_map）留给整合层：整合层解析出 `guid/folder/source` 后调用本包。
- `imaging.WriteDerivative/CacheKey/Revision/InvalidateDerivatives` 供 A1 的 `/artwork` 静态/派生响应接线。

### 3.4 已知边界/未尽事项
- **cgo libwebp 路径未在本机编译**（Windows 无 gcc/libwebp）：`webp_cgo.go` 与 `TestWebPGoldenDigest` 需在 Linux cgo 构建/CI 首次跑通；若 digest 不匹配优先核对 libwebp 版本（1.6.0）与 `WebPPictureImportRGB` 导入路径。
- 黑帧对 JPEG 的交叉验证：Go `YCbCr→RGB→L` 与 Pillow/libjpeg `RGB→L` 在边界帧可能差 ±1；PNG/精确 RGB 已逐字节对齐；建议 stage B 用真实抽帧抽样对比（必要时改用 JPEG Y 平面直读）。
- 搜图特征 v2 的 YCbCr 采用 BT.601 浮点四舍五入（与 Pillow 整数表个别值差 1），**MODEL 已升 `pixel-hash-v2`，上线必须重建 `image-search.sqlite3` 索引**；旧 v1 索引不可混用（`ModelV2.ID` 已暴露）。
- 拼图字体/字形度量与 Pillow FreeType 视觉等价、非字节等同（任务允许）；Docker 已装 `fonts-noto-cjk`，本机 Windows 自动回退到 msyh/内置字体。
- 未包含（不在 A3 范围清单内）：`fnos_bridge/database.py`/`database_delete.py` 管理端数据库编辑器、`playback/pins 查询 API`、`manager` 的 cron 调度线程与历史/状态 HTTP 端点、`refresh.inspect`、`subtitles.py`。`Manager` 仅提供设置/日志/入队（非调度循环）。
- 本机为 Windows + 无 cgo，`TestWebPGoldenDigest` 被 SKIP（输出已注明）；其余 113 个测试实际执行通过。

## 4. 如何复跑
```sh
cd go
go test -count=1 ./...            # 需要先按 §3.1 把依赖写进 go.mod（或 go mod tidy）
UPDATE_GOLDEN=1 go test ./internal/fnos -run TestConsistencyTable   # 仅需更新一致性表基线时运行
```

## 5. 复验（合入最新 dev e78d1090 后；sqlite 统一 v1.34.5）

协调者已将 A3 合入 dev 并在 dev 预置 `go.mod`（`golang.org/x/image v0.15.0`、`modernc.org/sqlite v1.34.5`、`golang.org/x/text v0.21.0`、`gopkg.in/yaml.v3 v3.0.1`、`github.com/robfig/cron/v3`）。本分支 `fetch` 后与 `origin/cruz0407/189-go-dev@e78d1090` **fast-forward 对齐**，未改 `go.mod` 直接依赖（`git diff e78d1090 -- go/go.mod` 为空）。

- **依赖**：`go.sum` 由 `go mod tidy` 补齐（原 dev `go.sum` 缺 `golang.org/x/image v0.15.0`、`golang.org/x/text v0.21.0` 等校验和，导致 `go build` 失败）。注意：合并树中 `gopkg.in/yaml.v3` 与 `golang.org/x/text` 尚无包直接 import，`go mod tidy` 会尝试把两者从直接 require 移除/降为 indirect；按协调者要求**保留 dev 的 go.mod 不变**（仅提交 `go.sum` 增量），待 A4 等包接线后 tidy 自会稳定。
- **命令结果（Windows, Go 1.22.12, CGO_ENABLED=0）**：
  - `go vet ./...` → 0 告警
  - `GOOS=linux CGO_ENABLED=0 go build ./...` → OK（`webp_stub.go` 路径）
  - `go test -count=1 ./...` → `fnos ok 14.0s`、`imaging ok`、`httpsrv ok`、`tasks ok`（A3 全部用例通过，sqlite v1.34.5 + x/image v0.15.0）
  - `gofmt -l internal/fnos internal/imaging` → 空
  - `TestWebPGoldenDigest` → 本机无 cgo/libwebp，按预期 SKIP（真实 WebP digest 验证留阶段B CI：`CGO_ENABLED=1` + `libwebp-dev 1.6.0`）
- **接线边界不变**：`fnos.RefreshSubtitles` 钩子、`RefreshPoster` 的 film resolution 由协调者在整合时接 A4/A2；`contracts/`、`main.go`、`go.mod` 未由 A3 修改。
