# 阶段A·B3 交付报告：封面/剧照编辑族 + 搜图索引 + ffmpeg + 库删修（item 189）

- 分支：`cruz0407/189-b3`（基线 `cruz0407/189-go-dev@0274f36b`）
- 只新增：`go/internal/artwork/`（全部 46 条 `/api/tasks/{id}/...` 族 + `/api/ffmpeg/*` + `/api/library/{delete,repair}`）与 `go/internal/imagesearch/`（`ImageIndex` sqlite 后台线程 + `/api/image-search/{rebuild,pause}` + `httpsrv.ImageSearchSource` 实现）；**未改** `wire/main/contracts/httpsrv/tasks/fnos/sidecar/discovery/imaging`。
- 依赖：只用 A3 `imaging` 导出 API（`WriteDerivative/CacheKey/Revision/PruneCache/BlackFrame/Compose/ExtractFeatures/OpenFeatureImage/Score/Thumbnail/Resize`）、A1 `httpsrv` 读类型（`WriteJSON/OrderedMap/CollectionStore/ImageSearchSource/HTTPError`）、A2 `tasks`（`TaskStore`/`Fingerprint`/`PathKey` 类型），`gz` 仅标准库与既有 `gopkg.in/yaml.v3`/`golang.org/x/text`/`modernc.org/sqlite`。
- 验证：`cd go && go test -count=1 ./...` 全绿；`go vet ./...` 无输出；`GOOS=linux CGO_ENABLED=0 go build ./...` 通过；`gofmt -l internal/artwork internal/imagesearch` 无输出。

---

## 1. 交付内容

### 1.1 `go/internal/artwork`（51 条路由）

| 文件 | 内容 |
|---|---|
| `service.go`/`deps.go`/`routes.go` | `Service`（缓存/单飞/锁/背景任务）、`Deps`、`RegisterRoutes(mux, deps)`、`Routes()`（含 `FrozenPath`/`GuardMethod`/`Auth`） |
| `derive.go` | `artwork.image_response` 等价：ETag=`sha256("{resolved}:{mtime_ns}:{size}:{spec}:{version}")`、`Cache-Control: private, no-cache`、`If-None-Match`（`, ` 分割或 `*`）304、`data/thumbnails/<key>.jpg`+`.revision`、8s 单飞等待、超 60MP 或写失败回落原图 |
| `paths.go`/`progress.go` | `get_cover_path`/`get_fanart_path`/`get_backdrop_path`、`_cover_paths`/`_fanart_paths`/`_resolved_image_output`、`live_artwork`、`JAVSP_PROGRESS` 旧日志 output/image_sources 还原、`task-covers` 兜底 |
| `coveredit.go` | `cover_edit.py`：poster_crop 画布 800×538 填充、默认右对齐 378 裁切、rotate/crop/save/reset/restore/prepared/original/info（含 `/cover/edit?source=fanart` 的 `cover_edit._fanart_info`） |
| `fanartedit.go` | `fanart_edit.py`：比例 1.5/16:9 校验、候选缓存 `data/fanart-edit/<sha256(film_id)[:32]>`、select/deselect/preview/save/restore/info（`.javsp-manual-fanart.json`、`fanart.original.*` 备份、`image_sources.fanart_source` 手动标记） |
| `covercandidates.go` | Google/爬虫候选、缩略图（t66y 378×538 裁切）、search/select（候选下载）、upload、`PUT/DELETE /artwork/{kind}/{index}`（`.javsp-artwork-backup` 保留） |
| `preview.go` | `local_preview.py` 状态机：`public_status`（pending/running/done/failed/missing、手动 preview.jpg 不被掩盖、指纹+source+target 校验）、`queue`、`generate`（ffprobe 头信息、批抽帧 8、4 次重试、黑帧剔除、StillDuplicates、拼图 `imaging.Compose` q85、预算/失败状态、重启恢复 `StartPreviewRecovery`） |
| `local_stills.go` | `local_stills.py`：FC2 识别、`fc2_stills` YAML 预设、8 默认/≤24、30s 最小时长、manifest `.fc2-local-stills.json`、`fc2local-NNN.jpg` 命名空间替换/回滚 |
| `stillsdup.go` | `artwork_validation.py`：DMM NOW PRINTING 16×16 占位图检测、`validate_image` 约束、`StillDuplicates`（sha256 + 32×32 缩略图 RMS≤3 且最大差≤24） |
| `ffmpeg.go` | `ffmpeg_hwaccel.py`：模式别名/归一化/中文报错、能力+设备+`-init_hw_device` 探测、`status()` 全字段与 30s TTL 缓存、`verify()` 测试片解码（含 `switched_to`）、`probe_text` 30s/文件修订缓存、帧命令/批量命令/HW 回退降级 |
| `nfo.go`/`metadata.go`/`manualcopy.go`/`copy.go` | `PATCH metadata`（metadata_override 合并、NFO 同步、manual-copy.json）、`PUT copy`/`POST copy/fetch`（DMM 文案结果拼装 + attempts 汇总 + 引擎/译文、库记录 fallback/直写 SQL） |
| `playback.go` | `/playback`（媒体服务器接口 + 飞牛 `trimmedia.db` 直查兜底，路径映射/标题番号匹配/唯一性校验/`JAVSP_FNOS_WEB_URL`）、`/playback/sessions`、`/playback/seek` |
| `retry.go` | `POST images/retry` 门控 + 后台补图（`_pick_retry_cover`、`_rebuild_retry_poster` 人工标记保护、preview_pics 逐帧/来源组补缺、StillDuplicates 去重、32MiB/占位图/非图片内容拦截） |
| `restore.go` | `POST restore`：`_restore_plan`（move/hardlink 双模式）、生成文件/空目录清理、失败回滚 |
| `collectionops.go` | `PUT /collection`、`POST /collection/recompute`（走 `httpsrv.CollectionStore`）、`POST /library/delete`、`POST /library/repair`（同视频/同来源去重，非 indexed 优先） |
| `httpfetch.go` | `_request_public_image` 等价：SSRF 校验（全局地址+Clash Fake-IP 198.18.0.0/15）、5 次重定向上限、无自动跟随、32MiB 上限 |
| `response.go`/`jsonutil.go`/`fsutil.go` | 中文 `{"detail":...}` 错误、有序响应、Python 真值/`str()`/`canonicalJSON`、原子写、`json.Decoder.UseNumber` 保精度、Windows/Unix 共享文件工具 |

**路由清单（51 = 46 任务族 + 3 ffmpeg + 2 library）**：`Routes()` 的 `FrozenPath` 与 wire 附录 A 的 46 条逐条一致（含 `WEBSOCKET /api/tasks/{task_id}/cover/browser` 以 `GET` 挂载、`GuardMethod="WEBSOCKET"` 供 guard 查 `AuthWS`），另有 `GET/PUT /api/ffmpeg/settings`、`POST /api/ffmpeg/verify`、`POST /api/library/delete`、`POST /api/library/repair`。`routes_test.go::TestRouteTableCoversAll46TaskRoutesPlusFfmpegAndLibrary` 逐条比对方法/auth/路径并确认 guard 收到冻结路径。

### 1.2 `go/internal/imagesearch`（ImageIndex + rebuild/pause）

| 文件 | 内容 |
|---|---|
| `index.go` | `ImageIndex`：`image-search.sqlite3` schema（`images`/`video_bindings` + `image_search_film` 索引）；后台线程（300s tick/pending/rebuild/pause/stop）；扫描使用 `TEMP seen/changed/bindings` 暂存后单事务切换；按 `film.id/kind/path` 生成 id；`read_picture` 修订校验；`_mapped/_validated` 校验 revision/video/fingerprint/artwork 映射；`content()` 摘要失配即标脏；`search` 复刻 `similarity` 阈值 0.82、ratio±0.14、每片 rank、60 候选、12 结果分组、`_match_result`（`indexed-` 版本降级）、`_normalized_code`（NFKC/分隔符/FC2/前缀去横线）；缩略图 320×320 q82 + 64 条/16MiB LRU 共享缓存 |
| `catalog.go`/`stamp_*.go` | `image_search_catalog.Film.from_row`/`artwork`（隔离目录、`*-poster/cover/fanart/thumb`、`extrafanart`、`task-covers` 兜底、`artwork_override`、revision 哈希）与文件 stamp（unix `stat`/Windows `Win32FileAttributeData`） |
| `routes.go` | `Deps{Index, Guard}` + `RegisterRoutes(mux, deps)`；`POST /api/image-search/rebuild`（202 状态）、`/pause`（严格 JSON `paused: bool`，中文 422） |
| 读路径 | `*ImageIndex` 实现 `httpsrv.ImageSearchSource`（`Status/Query/Thumbnail`）：就绪后 `status/query/images/{id}` 从 503「图片索引正在启动」转为正常语义；`Query` 复刻 415/422/429/503 中文详情，`Thumbnail` 复刻 503/404；`model` 使用 A3 `pixel-hash-v2` |

---

## 2. 协调者 wiring 指引（不改本包）

```go
// tasks.db 句柄可选：传入后 catalog 读取/文案回写走精确 SQL（否则走 TaskStore 接口与 CatalogDiscoveryMany fallback）。
tasksDB := app.Tasks.DB()

artworkDeps := artwork.Deps{
    DataDir:  app.Options.DataDir,
    Tasks:    app.Tasks,          // *tasks.TaskStore 直接满足 artwork.TaskRepository
    DB:       tasksDB,
    Collection: app.Server.Collection, // httpsrv.CollectionStore（/collection 写接口）
    Guard: func(method, path string, next http.Handler) http.Handler {
        return app.guard(method, path, next) // 已存在的 guard；path 为冻结 Python 路径
    },
    // 可选注入（nil 时行为见 §4）：
    // Search:  coverSearcher（Python 封面爬虫桥）
    // Copy:    copyFetcher（Python movie_copy 桥 / Go 实现）
    // Translate: copyTranslator
    // Playback: mediaServerPlayback（媒体服务器未移植时留 nil，走飞牛兜底）
    // Media:   mediaArtwork（media-* 影片图片；留 nil 返回 404/400 中文错误）
    // CoverBrowser: 侧 A4 noVNC/浏览器代理处理器
    // IsDocker: &dockerFlag
    // DisabledCrawlers: func() map[string]bool
}
artwork.RegisterRoutes(app.Mux(), artworkDeps) // 在外层 mux 上注册；未命中仍回落 httpsrv 501

idx := imagesearch.NewIndex(imagesearch.IndexDeps{
    DataDir: app.Options.DataDir,
    DB:      tasksDB,             // 可选；nil 时通过 Tasks 接口读取
    Tasks:   app.Tasks,
    MediaIndex: nil,              // 可选；nil 时只读 data/media_index.db
})
idx.Start()                        // defer idx.Stop()
imagesearch.RegisterRoutes(app.Mux(), imagesearch.Deps{Index: idx, Guard: guardClosure})
serverDeps.ImageSearch = idx       // httpsrv.Deps 需在 New 之前赋值，读路径转就绪语义
```

- `httpsrv.Deps.ImageSearch` 需在构建 `httpsrv.Server` 前设置；`idx.Start()` 前读请求按 `state=building, ready=false` 返回 503（同 Python 启动前语义），首次扫描完成后 `ready=true`。
- 自定义 `httpsrv.New` 后可另外调用 `artworkSvc.StartPreviewRecovery()` 以在重启后恢复中断的预览任务（Python `server.py` 导入时调用 `local_preview.start_recovery()`；本包不自动起协程以免影响单测）。
- 路由同时暴露 `artwork.Service.Routes()`（含 `Method/GuardMethod/Pattern/FrozenPath/Auth/Handler`），若协调者更愿意自行包 guard/中间件可直接使用。

---

## 3. Parity 证据（Python 现行为 → Go 测试）

| 项 | Python 事实来源 | Go 测试 |
|---|---|---|
| 派生缓存 key / `.revision` / ETag / 304 / `?v=` | `artwork.py` `_cache_key`/`_derivative_box`/`image_response` | `derive_test.go::TestCoverThumbnailDerivativeCacheKeyETagAnd304`（golden 公式逐字节比对、`.revision` 内容、`v` 版本换 key）、`TestFanartBackdropDerivativesAndErrors`（`w480` 方框/无宽度原图流/中文 404/400/422） |
| If-None-Match `, ` 与 `*` 语义 | `artwork.image_response` | `TestImageResponseIfNoneMatchSplitAndWildcard` |
| poster 画布/默认裁切/rotate/crop/prepared/original | `cover_edit.py`、`poster_crop.py` | `coveredit_test.go::TestCoverEditInfoPreparedPreview`（800×400→800×538 画布、90° 交换、`reset?source=fanart`、中文 400/422） |
| 封面 marker/备份/记录回写/还原/PNG→JPG created_output | `cover_edit.py` `save/restore/_apply_records` | `TestCoverEditSaveRestoreMarkerBackupAndRecords`、`TestCoverEditPNGToJPGCreatedOutputAndRestoreDeletesIt`、`TestCoverEditErrorsWhenRunningOrNoPoster` |
| 横图信息/比例/候选/select/save/restore/警告文案 | `fanart_edit.py`、`fanart_select.py` | `TestFanartEditInfoPreviewSaveRestore`、`TestFanartCandidatesSelectDeselectWithFetcher`、`TestFanartGeometryAndWarning` |
| `/cover/edit?source=fanart` 的 `cover_edit._fanart_info` 形状 | `cover_edit._fanart_info` | `TestCoverEditFanartQueryShape` |
| Google/爬虫候选列表、状态失败文案、缩略图、t66y 裁切、选择/上传 | `tasks.py` `search_google_cover`/`select_google_cover`/`google_cover_thumbnail`/`save_uploaded_cover`、`_t66y_poster` | `TestCoverSearchCandidatesSelectFlow`、`TestCoverSearchGateWhenMissingDvdidAndNoSearcher`、`TestCoverUploadAndT66yThumbnailPoster` |
| artwork 替换/追加/删除与 backup 保留 | `tasks.edit_task_artwork` | `TestArtworkPutDeleteAndOverrideList` |
| metadata override 合并、NFO 保留其它字段、manual-copy、运行中 400 | `tasks.update_task_metadata`/`_write_metadata_nfo`/`manual_copy.py` | `TestMetadataPatchWritesOverrideNFOAndManualCopy`、`TestMetadataCreatesNFOWhenMissing` |
| copy 保存/NFO 只改 plot/库记录、copy/fetch 拼装与 attempts 汇总 | `movie_copy_api.py`/`nfo_copy.py`/`copy_crawlers.py`/`tasks.update_film_copy` | `TestCopySaveAndFetch` |
| collection 写/重算、library 删除/去重修复 | `collection.py`、`task_store.delete_catalog_entries/repair_catalog` | `TestCollectionWriteAndLibraryDeleteRepair` |
| 播放（媒体服务器接口/飞牛兜底/中文失败） | `media.py`、`fnos_bridge/playback.py` | `TestPlaybackEndpointsWithMediaPlayback`、`TestPlaybackFallbackWithoutMediaServers` |
| restore move/hardlink、生成文件与空目录清理 | `tasks._restore_plan/restore_task_files` | `TestRestoreFilesMoveAndHardlink` |
| 预览状态机（missing/done/pending/running/failed/未知/手动 preview/指纹过期） | `local_preview.public_status/preview_path` | `preview_test.go::TestPreviewPublicStatusStateMachine` |
| 预览生成（帧数公式、30s 内范围、拼图尺寸、黑帧重试、全黑失败、digest、ETag、队列 202） | `local_preview.generate/queue` | `TestPreviewFrameTotalRangeAndPickPoints`、`TestPreviewGenerateQueueAndServe` |
| FC2 本地剧照（manifest 复用/重生成/黑帧/短时长/非 FC2/YAML 配置/路由） | `local_stills.py` | `local_stills_test.go` 三测试 |
| 黑帧阈值/占位图/StillDuplicates/SSRF | `frame_quality.py`、`artwork_validation.py`、`tasks._is_public_image_url` | `deps_assert_test.go`、A3 `imaging/luma_test.go` |
| FFmpeg 模式/探测缓存 TTL30s/status/verify/switched_to/前端字段 | `ffmpeg_hwaccel.py`、`server._ffmpeg_payload/verify` | `ffmpeg_test.go` 四测试（含 29s/31s 缓存边界、auto 选 vaapi、失败切换 none 落盘） |
| 中文消息逐条 | 上述各 Python 字符串 | 各测试对 `detail`/`reason`/`message` 做精确等值断言 |
| 搜图索引状态机/扫描/查询/分组/中文错误/缩略图/暂停重建/后台线程 | `image_search.py`、`image_search_api.py`、`image_search_catalog.py` | `imagesearch/index_test.go`（3 测试） |

---

## 4. 诚实限制 / 未在本包内闭环

1. **媒体服务器（Emby/Jellyfin）半区**：`/playback` 的媒体库链接/会话/seek 通过 `Deps.Playback` 注入；`media-*` 封面/剧照/背景走 `Deps.Media`；`/metadata`、`/copy` 对 `media-*` 返回「媒体库资料保存失败：未配置媒体服务器」。媒体服务器客户端按 wire §4.2 未移植，留 nil 时行为与 Python 无媒体服务器配置时一致（飞牛兜底/空会话/400「匹配不唯一」）。协调者若接回媒体服务器客户端，实现 3 个小接口即可。
2. **封面爬虫搜索**：`Deps.Search` 为 nil 时，后台任务按 Python 失败路径写入 `google_cover_search_status=failed` 与固定中文错误（`已配置爬虫未返回可下载封面，请查看任务日志`）；候选列表/缩略图/选择/上传已完整可用。真实爬虫调用需协调者接 Python 侧（`JAVSP_PROGRESS`/crawler 池不在本包）。
3. **文案抓取/翻译**：`Deps.Copy`/`Translate` 为 nil 时 `copy/fetch` 返回 502；`PUT /copy`、NFO、manual-copy 完整可用。DMM/FANZA 抓取与翻译引擎留 Python 面（或后续 Go 实现）通过接口注入。
4. **`cover/browser` WebSocket**：路由按 `GET` 挂载（`GuardMethod=WEBSOCKET` 查 `AuthWS`）；`Deps.CoverBrowser` 为 nil 时返回 503 中文错误；接 A4 桌面/浏览器代理即可。
5. **`images/retry` 的网络补图**：完整复刻了门控、`_pick_retry_cover`、`_rebuild_retry_poster`、人工封面/横图标记保护、`preview_pics` 逐帧+来源组补缺、`StillDuplicates`、装回与失败记录；Python 的 Sakura 兜底抓取（`SakuraArtwork`）随 Sakura 下线未移植，`stills_select.rank_groups` 以来源组顺序近似。日志事件未逐条写 `JAVSP_PROGRESS` 行，仅写中文摘要日志。
6. **`PATCH metadata` 的 NFO 写回**：用轻量 token 树重写指定标签（title/plot/director/studio/publisher/premiered/uniqueid num/actor），其它字段与 `set/name` 保留；未保证与原 ElementTree 的空白/自闭合格式逐字节一致（XML 语义等价）。
7. **预览拼图/派生的像素级差异**：字体渲染（Go x/image/font vs FreeType）与 LANCZOS（Go CatmullRom vs Pillow）按 plan §7.6/§10 视为「视觉等价」，不承诺字节等同；WebP 仍由 A3 `imaging.EncodeWebP`（cgo libwebp q90/method4）负责，本机无 cgo 时 `imaging.TestWebPGoldenDigest` SKIP 属预期。
8. **`/api/library/repair`**：依赖 `Catalog()` 汇总行（`_video_paths` 等）；与 `task_store.repair_catalog` 的键规则一致；直读 SQL 的 `repair_catalog` 版本未在 `tasks` 包实现，故按接口消费。`update_catalog_copy` 在 `Deps.DB != nil` 时走与 Python 相同的 SQL（含 `library_revision_v1` 递增），否则用 `CatalogDiscoveryMany` 落盘（summary/payload 合并写入）。
9. **`image-search` 读路径**：已实现 `httpsrv.ImageSearchSource`，但需要协调者在构建 `httpsrv.Server` 时把 `idx` 赋给 `Deps.ImageSearch` 并在启动时 `idx.Start()`；否则读路径保持 503（A5 现状）。`MODEL` 为 plan §7.6 决定的 `pixel-hash-v2`（`imaging.ModelV2`），旧 v1 索引需重建（`POST /api/image-search/rebuild`）。
10. **`local_preview` 周期 tick**：后台线程缺失时 `pending` 触发扫描；周期重扫间隔默认 300s（与 Python `_INTERVAL` 一致，`IndexDeps.Interval` 可覆盖）。

---

## 5. 组合验证输出

环境：`go1.22.12 windows/amd64`（Go 路径 `/c/Users/CRUZ/tools/go/bin`）。

```
$ cd go && go test -count=1 ./...
?       javsp-go        [no test files]
?       javsp-go/internal/contracts     [no test files]
ok      javsp-go/internal/artwork       (所有封面/剧照/预览/ffmpeg/元数据/恢复/路由测试)
ok      javsp-go/internal/contracts/pyjson ...
ok      javsp-go/internal/discovery ...
ok      javsp-go/internal/fnos ...
ok      javsp-go/internal/httpsrv ...
ok      javsp-go/internal/imagesearch  ...
ok      javsp-go/internal/imaging      ...
ok      javsp-go/internal/sidecar      ...
ok      javsp-go/internal/tasks        ...
ok      javsp-go/internal/wire         ...

$ go vet ./...        （无输出）
$ GOOS=linux CGO_ENABLED=0 go build ./...   （exit 0）
$ gofmt -l internal/artwork internal/imagesearch   （无输出）
```

`go test -count=1 ./internal/artwork ./internal/imagesearch -run ...` 逐项断言见 §3；本机无 cgo/libwebp，`imaging.TestWebPGoldenDigest` 仍 SKIP（预期，阶段B CI 用 `CGO_ENABLED=1` + libwebp-dev 跑）。

## 6. 复跑方式

```sh
export PATH=/c/Users/CRUZ/tools/go/bin:$PATH
cd go
go test -count=1 ./internal/artwork ./internal/imagesearch -v
go test -count=1 ./...
go vet ./...
GOOS=linux CGO_ENABLED=0 go build ./...
```