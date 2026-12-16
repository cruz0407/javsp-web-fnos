# 阶段A·B3 `imagesearch` 包交付说明（item 189）

- 分支：`cruz0407/189-b3`（基线 `cruz0407/189-go-dev@0274f36b`）
- 完整交付报告与 parity 表见 `go/internal/artwork/REPORT.md`（本包与之同批交付；只新增本目录，未改他人包）。

## 提供 API

```go
type IndexDeps struct {
    DataDir    string
    DB         *sql.DB             // 可选：tasks.db（library_films 直读）；nil 时走 Tasks 接口
    Tasks      CatalogRepository   // *tasks.TaskStore 直接满足
    MediaIndex MediaLookup         // 可选：*tasks.MediaIndex；nil 时只读 data/media_index.db
    ScanDelay  float64             // 0 => 2（Python scan_delay）；测试可设 1e-9
    Interval   time.Duration       // 0 => 300s（Python _INTERVAL 周期重扫）
    Clock      func() time.Time
}
func NewIndex(deps IndexDeps) *ImageIndex
func (i *ImageIndex) Start(); func (i *ImageIndex) Stop()
func (i *ImageIndex) Status() *httpsrv.OrderedMap          // httpsrv.ImageSearchSource
func (i *ImageIndex) Query(content []byte, mime string) ([]any, *httpsrv.HTTPError)
func (i *ImageIndex) Thumbnail(imageID string) ([]byte, bool, *httpsrv.HTTPError)
func (i *ImageIndex) ScheduleRebuild() *httpsrv.OrderedMap
func (i *ImageIndex) SetPaused(bool) *httpsrv.OrderedMap

type Deps struct { Index *ImageIndex; Guard GuardFunc }
func RegisterRoutes(mux *http.ServeMux, deps Deps) // POST /api/image-search/{rebuild,pause}
func (i *ImageIndex) RegisterRoutes(mux *http.ServeMux, guard GuardFunc)
```

`GuardFunc = func(method, path string, next http.Handler) http.Handler`（与 `artwork.Deps.Guard` 相同，直接包 wire 的 `app.guard`）。

## 协调者接线（关键）

```go
idx := imagesearch.NewIndex(imagesearch.IndexDeps{
    DataDir: app.Options.DataDir,
    DB:      app.Tasks.DB(),
    Tasks:   app.Tasks,
})
idx.Start() // defer idx.Stop()
imagesearch.RegisterRoutes(app.Mux(), imagesearch.Deps{
    Index: idx,
    Guard: func(method, path string, next http.Handler) http.Handler { return app.guard(method, path, next) },
})
// 关键：构建 httpsrv.Server 之前赋值，读路径从 503 转就绪语义
serverDeps.ImageSearch = idx
```

## 行为要点（与 Python 对齐）

- `status` 字段顺序：`state/ready/images/films/skipped/scanned_films/last_finished_at/detail/model`；`ready = finished_at is not None and detail is None`；`model = {id:"pixel-hash-v2", weights_required:false, semantic:false}`（plan §7.6 升级 v2，旧 v1 索引经 `POST /rebuild` 重建）。
- `POST /api/image-search/rebuild` = 202 + 当前 status；`POST /pause` 要求 JSON 严格 bool（非 bool → 422 `请求参数无效：paused`），暂停时 `schedule_rebuild` 的 status 仍为 `paused`（与 Python `if self.paused` 优先一致）。
- 查询复制 `image_search_api.py` 的错误：415 `仅支持 JPEG、PNG 或 WebP 图片`（httpsrv 层）/ `图片内容与声明的格式不一致`，413/408（httpsrv 层），422 `图片无法解码…`/`请使用单帧图片，边长至少 8 像素且总像素不超过 1600 万`，429 `图搜正在处理其他图片，请稍后重试`，503 `SQLite 图片索引暂不可读，请检查索引状态` / `无法读取索引图片，请刷新或重新查询`，404 `匹配图片已失效`（httpsrv 层）。
- 扫描：`library_films` → `Film.from_row`/`artwork`（隔离目录、`poster/cover/fanart/thumb` 命名、`extrafanart`、`task-covers` 兜底、`artwork_override`）→ 特征 `imaging.ExtractFeatures`（`pixel-hash-v2`）→ 暂存 `TEMP seen/changed/bindings` → 单事务切换；`video_bindings` 指纹绑定保留、`media_index` 证据校验、文件修订/摘要失配标脏重扫。
- 查询打分：`imaging.Score`（精确 digest=1.0；ratio±0.14；gradient 汉明≤32；颜色误差≤14；亮度跨度≥24），score≥0.82，按 film 分区 rank、60 候选、按归一化番号分组最多 12、`indexed-` 版本被正式记录替换并放入 `versions`；`detail_url=/next#/film/<quote(film_id)>`、`image_url=/api/image-search/images/<id>`。
- 缩略图：`OpenFeatureImage`→`Thumbnail(320,320)`→JPEG q82，64 条/16MiB LRU + 单飞缓存。

## 已知限制

- 扫描的 `media_index.lookup` 证据在未注入 `MediaIndex` 时只读 `data/media_index.db` 的 `media` 表（无该文件则跳过证据校验）。
- `Film.artwork` 与 Python 相同只扫描影片目录/`extrafanart`/`task-covers`，不做全盘树遍历。
- `Film.artwork` 返回 Go map，图片处理顺序与 Python dict 插入序可能不同（最终集合/计数一致）。
- 读端点仍由 A1 `httpsrv` 实现；本包只负责 `ImageSearchSource` 与 `rebuild/pause` 路由。