# 阶段A·B4a（item 189）交付报告：下载器 / qBittorrent / 媒体服务器（Emby/Jellyfin）

- 分支：`cruz0407/189-b4a`（基线 `cruz0407/189-go-dev@b855e533`）
- 改动范围：**只新增** `go/internal/downloaders/`（5 源文件 + 2 测试文件 + 本报告）与 `go/internal/mediaservers/`（7 源文件 + 2 测试文件）；未改 `wire` / `main.go` / `contracts` / `go.mod` / 任何他人包。
- 工具链：Go 1.22.12 (windows/amd64)，`GOOS=linux CGO_ENABLED=0 go build ./...` 通过。
- 覆盖：`wire/REPORT.md` §4.2 / 附录 A 中剩余的 **20 条 501 stub** 全部实现（`/api/downloaders*` 6、`/api/downloads*` 5、`/api/qbittorrent*` 3、`/api/media-servers*` 6），并导出 `httpsrv.LibrarySources.MediaCatalog/MediaRevision/Libraries` 与 `artwork.Deps.{Media,Playback}` 的注入适配器。

---

## 1. 交付包与导出接口

### 1.1 `javsp-go/internal/downloaders`（`qbittorrent.py` + `download_cache.py` + `server.py` 下载族）

| 导出 | 说明 |
|---|---|
| `type Deps struct { DataDir, VendorDir string; Guard GuardFunc; Data *tasks.DataStore; Store *Store; Cache *Cache; Now func() time.Time; UUID, ShortID func() string }` | `Guard` 由协调者传 `app.guard`（`GuardFunc` 底层签名 `func(method,path string,next http.Handler) http.Handler`）；`Guard==nil` 时全部路由答 503 `下载器管理路由尚未完成鉴权装配`（不会无鉴权暴露密码） |
| `func New(deps Deps) *Service` / `func RegisterRoutes(mux *http.ServeMux, deps Deps) *Service` / `(*Service).RegisterRoutes(mux)` | 注册 14 条路由；路由 pattern 带 `{downloader_id}`/`{torrent_hash}`，与 `httpsrv.Routes()` 冻结表逐字一致，`guard` 查表命中 |
| `type Settings struct`（含 `Password`） | `data/qbittorrent.json` 的 downloader 记录（`id,name,type,url,username,password` 顺序） |
| `type QbittorrentError struct{ Message string }` | 所有用户可见失败携带冻结中文消息 |
| `Open(settings) (*Session, error)` | 登录/会话（cookiejar SID、`POST /api/v2/auth/login` 表单顺序 `username&password`、浏览器式头 `Accept/User-Agent: JavSP-WEB/0.1/Referer/Origin`） |
| `TestConnection(settings) (version string, err error)` | `/api/v2/app/version`；HTTP 403 转“未接受登录”长提示 |
| `ListDownloads(settings) ([]TorrentItem, error)` | `/api/v2/torrents/info?filter=all`，字段映射/`round(progress*100,1)`/`content_path` 回落 `save_path` |
| `SetShareLimits(settings, hash, rule map[string]any) error` | `/api/v2/torrents/setShareLimits`，缺省 `-1`，Python `str()` 数字拼写 |
| `SetTorrentTransferLimits(settings, hash, dlKiB, upKiB int64) error` | `setDownloadLimit` + `setUploadLimit`（负数→0 字节，KiB×1024） |
| `DeleteTorrent(settings, hash) error` | `torrents/delete`，`deleteFiles=false`（保留文件） |
| `AddTorrent(settings, AddOptions) error` / `RecheckTorrent(settings, hashes) error` | 任务点名的“添加/校验”客户端能力（`torrents/add`、`torrents/recheck`；Python 无对应路由，已用假服务单测锁表单） |
| `NewCache()` / `(*Cache).Snapshots([]Settings) []Snapshot` / `Invalidate()` | `download_cache` 单飞快照：sha256(settings 全字段含密码) 为键、5s 刷新窗、异步刷新、失败 `items=[]/error/updated_at=null`、刷新中保留旧 items、配置移除即清条目 |
| `type Store`（`NewStore`） | `qbittorrent.json`（含旧单连接格式升级）、`qbittorrent-management.json`、`path-mappings.json`、`presets.json` 存在性（缺失时按 `storage.ensure_seed_data` 用 vendor config 播种 default 预设）；全部经 A2 `tasks.DataStore` 单写者 |

已注册路由（14，全部 admin 除 `GET /api/downloads` 为 user，由 guard 按冻结表裁决）：

```
GET    /api/downloaders
POST   /api/downloaders
POST   /api/downloaders/test
PUT    /api/downloaders/{downloader_id}
DELETE /api/downloaders/{downloader_id}
POST   /api/downloaders/{downloader_id}/test
GET    /api/downloads                       (user)
GET    /api/downloads/settings
PUT    /api/downloads/settings
POST   /api/downloads/auto-scrape/path-check
DELETE /api/downloads/{downloader_id}/{torrent_hash}
GET    /api/qbittorrent/settings
PUT    /api/qbittorrent/settings
POST   /api/qbittorrent/test
```

### 1.2 `javsp-go/internal/mediaservers`（`media.py` + `server.py` 媒体服务器族 + 适配器）

| 导出 | 说明 |
|---|---|
| `type Deps struct { DataDir string; Guard GuardFunc; Data *tasks.DataStore; Store *Store; HTTPClient *http.Client; IsDocker *bool; DockerHostGateway func() string; Now func() time.Time; UUID func() string; PathMappings func() []PathMapping }` | `Guard==nil` 时全部路由答 503 `媒体服务器管理路由尚未完成鉴权装配`；`IsDocker`/`DockerHostGateway`/`HTTPClient`/`Now` 为测试/集成覆盖点 |
| `func New(deps Deps) *Service` / `func RegisterRoutes(mux, deps) *Service` / `(*Service).RegisterRoutes(mux)` | 注册 6 条路由（pattern 与冻结表一致） |
| `type Client struct{ HTTP *http.Client; IsDocker *bool; DockerHostGateway func() string }` | Emby/Jellyfin 客户端：`ServiceURL(server)`（Docker 内 localhost→宿主网关/host.docker.internal）、`ListLibraries(ctx, server) ([]MediaLibrary, error)`（`/Library/VirtualFolders`；Jellyfin 401/403 回落 `/Library/MediaFolders`）、`Sync(ctx, server) error`（逐选中库 `POST /Library/Refresh?LibraryId=…`，未选则整库刷新） |
| `ConnectionError(err) string` / `IsTimeout(err) bool` | `media.connection_error` 中文契约（401/403/其他 HTTP、超时、默认） |
| `(*Service).MediaCatalog() ([]*httpsrv.OrderedMap, []string)` / `MediaRevision() string` / `Libraries() []httpsrv.Library` | 可直接委托给 wire 的 `librarySources`（`httpsrv.LibrarySources` 三方法）；`MediaRevision` 在媒体影片缓存写入/清空时自增（初值 `"0"`） |
| `(*Service).CatalogTask(taskID string) *httpsrv.OrderedMap` | `media.catalog_task`：`media-*` 影片详情（供 wire `TaskDetail` 的 `media-` 分支与 artwork 影片解析使用） |
| `(*Service).PlaybackLinks/Sessions/Seek` | 实现 `artwork.MediaPlayback`（媒体库播放链接、会话列表、投屏跳转；编译期断言在测试中） |
| `(*Service).Image/WriteImage/DeleteImage` | 实现 `artwork.MediaArtwork`（`media-*` 封面/横图读取、上传、删除；`CatalogTask` + `/Items/{id}/Images/{Primary|Backdrop}/{index}`） |
| `(*Service).PathMappings() []httpsrv.PathMapping` | 复用解析后的 `data/path-mappings.json`（可选） |

已注册路由（6，均 admin）：

```
GET    /api/media-servers
POST   /api/media-servers
PUT    /api/media-servers/{server_id}
DELETE /api/media-servers/{server_id}
POST   /api/media-servers/{server_id}/sync
POST   /api/media-servers/libraries
```

### 1.3 协调者 wiring 建议

```go
app.Downloaders = downloaders.RegisterRoutes(outer, downloaders.Deps{
    DataDir: opts.DataDir, VendorDir: opts.VendorDir, Data: app.Data, Guard: app.guard,
})
app.MediaServers = mediaservers.RegisterRoutes(outer, mediaservers.Deps{
    DataDir: opts.DataDir, Data: app.Data, Guard: app.guard,
})

// wire/librarySources.go（新增 3 个委托方法即可满足 httpsrv.LibrarySources）：
func (s *librarySources) MediaCatalog() ([]*httpsrv.OrderedMap, []string) {
    if s.app.MediaServers == nil { return nil, nil }
    return s.app.MediaServers.MediaCatalog()
}
func (s *librarySources) MediaRevision() string { … MediaRevision() }
func (s *librarySources) Libraries() []httpsrv.Library { … Libraries() }

// wire/app.go 装配 artwork 时：
artwork.New(artwork.Deps{ /* …原有… */,
    Playback: app.MediaServers, // artwork.MediaPlayback
    Media:    app.MediaServers, // artwork.MediaArtwork
})

// wire/adapters.go taskQuery.TaskDetail 的 media- 分支：
if strings.HasPrefix(taskID, "media-") {
    if item := q.app.MediaServers.CatalogTask(taskID); item != nil { return item, true }
    return nil, false
}
```

> 说明：`artwork.Service.getFilmDetail` 走的是 `artwork.Deps.Tasks`（A2 `TaskStore`），不会查媒体缓存；`media-*` 影片的详情/封面编辑上下文/播放需要协调者把 `CatalogTask` 接进 `wire.TaskDetail`，并在需要时用包装的 `artwork.Deps.Tasks`（`CatalogDetail` 命中 `media-` 时回落到 `CatalogTask`）注入。本包已导出 `CatalogTask`，不改他人包。

---

## 2. 路由 parity 明细

### 2.1 下载器 / qBittorrent / 下载管理

| 路由 | 行为（对齐 `server.py` 2271-2476 / 2683-2775） |
|---|---|
| `GET /api/downloaders` | `list_downloaders()` 归一化（丢弃无 id/url；name 缺省 `qBittorrent`；url 去尾 `/`；旧单连接格式升级保留密码），输出 `id,name,type=qbittorrent,url,username,password_set`（**不返回密码**） |
| `POST /api/downloaders` | body `DownloaderBody`（`name` 1..80、`url` 1..512、`username` 1..128、`password` ≤256 可空）→ 先 `test_connection`，失败 400 中文原文，成功追加保存并返回公开对象（密码空时保留 `""`） |
| `PUT /api/downloaders/{id}` | 缺失 404 `下载器不存在`；`password` 为空/缺省保留原密码；先测试连通再替换保存；422/404/400 顺序同 FastAPI（先校验 body 再查 id） |
| `POST /api/downloaders/test` | 不落盘测试；响应键序 `ok,version`；连接/凭据失败 400 |
| `POST /api/downloaders/{id}/test` | 缺失 404；空密码继承已存密码测试；响应 `ok,version` |
| `DELETE /api/downloaders/{id}` | 未命中 404 `下载器不存在`；命中写回列表并 `{"ok":true}` |
| `GET /api/qbittorrent/settings` | 取第一个 downloader（无则 `{}`）→ `url`（默认 `http://127.0.0.1:8080`）、`username`、`password_set` |
| `PUT /api/qbittorrent/settings` | `QbittorrentSettingsBody` 校验 → 与实际配置合并（空密码继承）→ 测试连通（失败 400 不保存）→ `save_qbittorrent_settings`（保留首条 id/name，缺省 `qbittorrent-default`/`qBittorrent`；无则新建）→ 公开设置 |
| `POST /api/qbittorrent/test` | 空密码继承首条 downloader 密码；成功 `{"ok":true,"version":…}`（**不保存**） |
| `GET /api/downloads` | 单飞快照：每个 downloader 返回 `{id,name,items,error,updated_at,refreshing}`（`checked` 不输出；`error/updated_at` 失败时为 `null`）；每个 item 追加 `managed`（`takeover_enabled` + `takeover_tags` 交集 + `takeover_category` 精确匹配）；顶层 `{takeover_enabled,downloaders}`；首请求异步刷新不阻塞页面 |
| `GET /api/downloads/settings` | `_public_qbittorrent_management`：14 键固定顺序；rules 归一化 + `when len(rules)==0 and auto_scrape_enabled` 升级旧单规则为 `id:"legacy-default"`；`ratio_limit` 等缺省 `-1`（int），保存后按原字面量（PUT 时 body 显式浮点写入 → `1.5`/`-1.0`） |
| `PUT /api/downloads/settings` | 完整 `QbittorrentManagementBody` 校验（比例 -1..100000、四个限速 int -1..10⁷、tags/category 长度、rules ≤100）；规则 id 为空或重复时生成 12-hex；`preset_id` 缺省 `default` 且必须存在（否则 400 `指定的刮削预设不存在`）；`takeover_tags/category` strip；用首条规则回写 legacy 快照字段；保存后 `_apply_transfer_limits`：对每个 downloader 的 managed torrent 调用 `setDownloadLimit`/`setUploadLimit`，刷新列表确认实际限速，不一致记 `"{下载器名}: qBittorrent 未确认 {name} 的限速设置"`，读取/设置异常记 `"{下载器名}: {err}"`；响应追加 `limit_applied_count,limit_apply_errors` |
| `POST /api/downloads/auto-scrape/path-check` | body `tags≤512/category≤256`（trim）；对每个 downloader 调用 list（失败记 `"{名} 无法读取：{err}"` 不算 ok=false）；对匹配 tags/category 且 `content_path` 非空项：candidates++，经 `_map_download_path`（最长 source 前缀优先、盘符/Windows 不区分大小写、`\`→`/`、尾斜杠、`os.path.normpath` 等价 `filepath.Clean`）映射后 `os.Stat` 存在则 accessible++，否则记 `"{name|hash|未命名任务}：{source_path} 无法映射到当前环境可访问的文件"`；`ok` 取决于 issues 是否含“无法映射”；两种 message 原文，无候选文案不变 |
| `DELETE /api/downloads/{downloader_id}/{torrent_hash}` | 下载器不存在 404；列表读取失败 400；hash 不在 managed 集合 404 `该任务不在当前接管范围内`；`delete_torrent`（保留文件）失败 400；成功 `{"ok":true}` |

qBittorrent 客户端中文错误逐条对齐：URL 非法 `qBittorrent 地址必须是完整 URL，例如 http://127.0.0.1:8080`；缺凭据 `请先填写 qBittorrent 用户名和密码`；登录 HTTP `qBittorrent 拒绝登录（HTTP n）：…`（空正文回落 `请检查 Web UI 地址、用户名和反向代理设置`）；`Fails.` → `qBittorrent 用户名或密码错误`；登录空正文视为反向代理保留 SID 继续；其他正文 → `qBittorrent 登录响应异常：…`；API HTTP → `qBittorrent API 请求失败（HTTP n）：…`（空回落 `请检查认证方式与 Web UI 地址`）；网络/超时 → `无法连接 qBittorrent，请检查服务地址后重试`；版本请求 403 → `qBittorrent 未接受登录。请确认填写的是网页管理地址；如使用反向代理，请确保代理保留登录 Cookie（SID）。`；下载列表 JSON 非法/非数组 → `qBittorrent 返回的下载列表格式无效`。

### 2.2 媒体服务器 / Emby / Jellyfin

| 路由 / 能力 | 行为（对齐 `server.py` 2221-2336 + `media.py`） |
|---|---|
| 存储 `media-servers.json` | 读兼容 `{"servers":[...]}` 与裸列表；归一化：id/name/url 必填、type 仅 emby/jellyfin（缺省 emby 小写）、url/external_url 去尾 `/`、api_key strip、auto_scan bool、auto_scan_delay 0..86400、libraries 过滤空串保留原值；写入固定 `{"servers":[{id,name,type,url,external_url,api_key,auto_scan,auto_scan_delay,libraries}]}` 2 空格缩进（Python `_write_json` 等价） |
| `GET /api/media-servers` | 公开字段固定顺序 `id,name,type,url,external_url,api_key_set,auto_scan,auto_scan_delay,libraries`（不泄漏 key；空列表 `[]`） |
| `POST /api/media-servers` | `MediaServerBody` 校验（name 1..80、url 1..512、type 枚举、external_url ≤512、api_key ≤512 可空、auto_scan_delay 0..86400、libraries ≤100 且全 str）→ `list_media_libraries` 校验：连接失败 400 `媒体服务器连接失败: {connection_error}`；有可用库但未选库 400 `请选择要管理的媒体库`；选了不存在的库 400 `选择的媒体库不存在或已失效，请重新读取` → 保存 + `clear_catalog_cache()` + 公开对象 |
| `PUT /api/media-servers/{id}` | 缺失 404 `媒体服务器不存在`；`api_key` 缺省/空串/null 保留原 key，纯空白显式 strip 为空可清空 key；同校验/保存/清缓存 |
| `DELETE /api/media-servers/{id}` | 未命中 404；删除保存 + 清缓存 + `{"ok":true}` |
| `POST /api/media-servers/{id}/sync` | 缺失 404；先 `clear_catalog_cache()` 再 `sync_media_server`（选中的每个库一次 `POST /Library/Refresh?LibraryId=`，未选一次无参）；失败 400 `媒体库同步失败: {connection_error}`；成功 `{id,name,ok:true,message:"媒体库扫描已启动"}` |
| `POST /api/media-servers/libraries` | `server_id` 非空时继承已存配置（尤其 api_key）；直接 `GET /Library/VirtualFolders`（Jellyfin 401/403 回落 `/Library/MediaFolders`）→ `{libraries:[{id,name,locations}]}`；失败 400 `媒体服务器连接失败: …` |
| 客户端头部 | `Accept: application/json`；key 存在时 `X-Emby-Token: <key>`；`type=="jellyfin"` 追加 `Authorization: MediaBrowser Client="JavSP Web", Device="Server", DeviceId="javsp-web", Version="1.0", Token="<key 去双引号>"` |
| Docker 地址 | `/.dockerenv` 或 `JAVSP_WEB_DOCKER=1` 且 host ∈ {127.0.0.1, localhost, ::1} → 用 `/proc/net/route` 默认网关（不可得则 `host.docker.internal`）替换主机，保留端口/路径/查询，尾斜杠去除（`_service_url`） |
| 连接错误 | 401 `HTTP 401：认证未通过，请确认密钥属于当前服务器且未被撤销`；403 `HTTP 403：密钥没有读取媒体库的权限`；其他状态 `HTTP n：请检查服务地址与权限`；超时 `请求超时，请检查服务地址与网络`；其余 `无法读取媒体服务器，请检查地址、网络及返回数据` |

媒体目录 / 播放适配器 parity：

- `_movie_summary`：键序、`media-<sha256(server.id+":"+item.Id)[:24]>`、`file_name/input_directory/created_at/added_at/updated_at/preset_name/cover_count/fanart_count/log_entries/log_tail/media_reference/library_keys/progress`（`metadata` 9 键顺序、`output.save_dir`、`images:{}`）全对齐；番号识别 `(?<![A-Za-z0-9])([A-Za-z]{2,12})[-_ ]?(\d{2,8})(?!\d)`（RE2 边界手工实现）+ FC2 规则 + `ProviderIds.JavSPDVDID/JavSPPublisher` 优先级；`publish_date` 10 字符截断；`director/producer` 用 `" / "` 连接；`actress` 仅 Actor。
- 抓取：选中库过滤；`/Items` 分页（`StartIndex` 步进、`Limit=1000`、`EnableTotalRecordCount=true`、`TotalRecordCount` 缺失时 `<1000` 结束）；库读取/Items 失败 → `["{服务器名}：{connection_error}"]`，无缓存回空数组、有旧缓存保留旧快照（Python `previous[1] if previous else []` 语义）。
- 缓存：库列表 300s / 失败 60s / 过期旧值兜底；媒体影片缓存 300s（有失败 60s）/ 上限 8 条 / 配置键 = `(id,url,api_key,libraries)` / 单飞 65s 等待与接管；`MediaRevision` 只在影片缓存存储或 `clear_catalog_cache()` 时 +1（库缓存变化不 bump，与 Python 一致）。`clear_catalog_cache()` 由服务器增删改、sync、媒体图片写/删触发。
- `Libraries()`：跳过无 url/api_key 服务器；按选中库过滤；库位置经 `_local_roots`（原根 + 路径映射远端前缀→本地，casefold 不区分、去重保序）→ `httpsrv.Library{Key:"server:lib",Name,Server,Roots}`。
- `PlaybackLinks`：`folder = progress.output.save_dir or input_directory`；附加 `file_organizer.organized_files` 各父目录；路径映射命中 `paths[0]` 追加远端对应路径；支持 `media_reference`（按 server/library/item 直连，不搜库）；否则按库位置前缀匹配，未命中且有番号时回落全部选中库；`/Items` 搜索参数顺序 `ParentId&Recursive&IncludeItemTypes&SearchTerm&Fields&Limit`；精确匹配按目录，否则番号 token（`[-_ ]?` 可选分隔 + 前后非字母数字，re.I）；匹配必须唯一且含 Id；`/System/Info` 身份 id 缓存 300s；链接 URL Emby `/web/index.html#!/item?id=&serverId=`、Jellyfin `/web/#/details?id=&serverId=`，`external_url` 先剥 `/web/index.html` / `/web` 再拼；链接缓存 60s 命中 / 15s 未命中 / 上限 512。
- `Sessions`：逐目标 `GET /Sessions?activeWithinSeconds=900`；跳过 `SupportsRemoteControl is False` / `Capabilities.SupportsMediaControl is False` / playable 存在且无 `Video`；按 `(server_id, Id)` 去重；输出 8 键顺序 `server_id,item_id,server_name(=服务器名 · 库名),session_id,client,device_name,user_name,last_activity`；`session_id` 为假值不输出。
- `Seek`：按 `server_id` 过滤并 `(server_id,item_id)` 去重，非唯一 → `媒体库影片匹配不唯一`；会话不存在 → `播放器会话不存在、已离线或无远程控制权限`；秒数越界（<0 或 >7 天）→ `播放时间超出允许范围`；`POST /Sessions/{quote(session_id, safe="")}/Playing?playCommand=PlayNow&itemIds=&startPositionTicks=seconds*10_000_000`。
- `Image/WriteImage/DeleteImage`：角色 `Primary`/`Backdrop`；GET `…/Images/{Role}/{index}`（cover+thumbnail → `MaxWidth=360&MaxHeight=540`，否则 `MaxWidth=1200`）；POST `…/Images/{Role}/{index}`（`Content-Type: image/jpeg`，index≥0 才拼段）；DELETE `…/Images/{Role}/{index}`；写/删后清缓存；错误文本由 artwork 包装（本包返回上游状态错误）。

---

## 3. 测试与验证

新增测试（全部自包含 httptest 假 qBittorrent / 假 Emby 服务，无外网、无 Python 依赖；含 `httpsrv`/`artwork` 接口编译期适配断言）：

- `go/internal/downloaders/client_test.go`：登录/头/表单顺序/失败分支、403 提示、版本/下载列表映射与四舍五入、无效 JSON、五类写操作表单、cookie 会话、旧格式与归一化。
- `go/internal/downloaders/routes_test.go`：下载器 CRUD+test、qBittorrent 设置、下载管理设置默认/校验/规则 id/legacy 升级/预设播种、限速应用/未确认/异常/未启用、单飞快照生命周期（刷新中/缓存/TTL/错误快照）、端到端假服务快照、path-check 与路径映射、接管删除、guard 注册与 unwired 503、path-mappings 解析。
- `go/internal/mediaservers/client_handlers_test.go`：库解析与头部（含 Jellyfin Authorization 引号剥离）、Jellyfin 401/403 回落与 Emby 不回落、同步参数/失败即停、Docker ServiceURL（`TestServiceURLDockerGate` 注入 `dockerGatewayProbe`，不再依赖跑器自身 `/proc/net/route`；`TestParseDockerHostGateway` 钉住 `/proc/net/route` 第一默认路由小端 hex（例：eth0 0100010A → 10.1.0.1）与无默认路由→空语义，对齐 `media._docker_host_gateway`）、6 路由 CRUD/校验错误/同步/探测、guard 注册与 unwired 503。
- `go/internal/mediaservers/catalog_playback_test.go`：`_movie_summary` 键序/字段/番号与 FC2、分页与失败保留旧快照、revision 与 TTL/失败窗、库总览/localRoots、播放链接（Emby/Jellyfin/token 回落/media_reference）、Sessions 过滤与键序、Seek 成功/错误/多匹配/引用、Media 图片读写删与清缓存、`artwork`/`httpsrv` 接口编译期断言。

验证输出（`cd go`，Go 1.22.12 windows/amd64）：

```
$ go vet ./internal/downloaders/ ./internal/mediaservers/
（无输出）

$ go test -count=1 -cover ./internal/downloaders/ ./internal/mediaservers/
ok  javsp-go/internal/downloaders   0.600s  coverage: 82.1% of statements
ok  javsp-go/internal/mediaservers  0.393s  coverage: 81.2% of statements

$ go test -count=1 ./...          # 组合回归（含 wire/artwork/httpsrv/tasks 等 14 包）
全部 ok（无 FAIL）

$ GOOS=linux CGO_ENABLED=0 go build ./... && go build ./...
（无输出，exit 0）

$ gofmt -l internal/downloaders internal/mediaservers
（无输出）
```

稳定性：`go test -count=1 ./internal/downloaders/ ./internal/mediaservers/` 连续 3 次全绿。

---

## 4. 已知偏差 / 诚实限制

1. **后台 worker 未移植**：Python `_qbittorrent_management_worker`（60s 循环：接管限速/分享率 `setShareLimits`/`_auto_remove_downloads`/`_auto_scrape_downloads` 建刮削任务并写 `auto-scrape-history.json`）不在本次 20 条路由范围内。路由侧已实现 `PUT /api/downloads/settings` 的同步限速确认（`_apply_transfer_limits`），但周期自动删种/按规则自动建刮削任务未运行；`GET /api/download-auto-scrape-runs` 仍由 B1 taskscan 提供历史读取（本包不写 history）。
2. **媒体资料/复制保存未接**：`media.update_catalog_metadata`/`update_catalog_copy` 未实现（`artwork` 当前对 `media-*` 的 metadata/copy 路由直接返回固定 400，也不经 `Deps.Media`）；本次只提供 `Image/WriteImage/DeleteImage`。
3. **`media-*` 影片详情接线仍需协调者**：`wire.TaskDetail` 现有 `media-` 分支返回未找到；本包导出 `CatalogTask` 后 wire 可按 §1.3 接线。同理 `artwork.Service.getFilmDetail` 依赖 `artwork.Deps.Tasks`（A2），需要协调者包装 `TaskRepository` 才能让 `media-*` 的封面编辑/播放拿到影片记录（图片读路径和 `PlaybackLinks` 本身已就绪）。
4. **`AddTorrent` / `RecheckTorrent` 无 Python 路由对照**：任务要求客户端“添加/校验”，已按 qBittorrent WebAPI v2 表单实现并单测；未新增路由。
5. **仅 `os.Stat` 校验挂载路径**：path-check 的 accessible 是映射后本地 `os.Stat` 成功（等价 `os.path.exists`，断链为 false）；映射结果用 `filepath.Clean` 对齐平台 `os.path.normpath`（Windows 输出 `\`）。
6. **Pydantic 校验的边角输入**：Go 侧按 Pydantic v2 常规宽松规则实现（bool 宽松拼写、数字字符串、整数范围、rune 长度）；极端输入（NaN/Inf、非整 float 给 int、异构数组）统一 422，不会出现 Python 未捕获 500 的少数畸形响应。
7. **同步/网络调用共用单锁状态**：库/影片/播放缓存由一把 mutex 保护，网络读取都在锁外；与 Python 的分离锁相比并发粒度更粗，但语义（单飞、TTL、旧值兜底）一致。
8. **上下文**：`MediaCatalog`/`MediaRevision`/`Libraries`/`CatalogTask` 因为 `httpsrv.LibrarySources` 接口无 ctx，使用 `context.Background()` + 客户端单请求超时（20s/30s）；`PlaybackLinks/Sessions/Seek/Image/WriteImage/DeleteImage` 使用调用方 ctx。
9. **`MediaCatalog` 的 `progress.output.save_dir`**：沿用 Python `path.rsplit('/',1)[0]`，非路径输入得到 `""`，根目录文件得到 `""`；与 Python 一致。
10. **`qBittorrent` 客户端的 DNS/系统代理**：使用 Go `http.DefaultClient` 默认 Transport（遵循 `HTTP_PROXY` 环境变量）；Python urllib 也使用环境代理。测试用 fake httptest 显式本地地址，未设置代理环境。
11. **未改 `go.mod`**：仅使用标准库与现有 `tasks`/`httpsrv`/`pyjson` 依赖，无需新增第三方库。

---

## 5. 复跑方式

```sh
cd go
go test -count=1 ./internal/downloaders/ ./internal/mediaservers/
go test -count=1 ./...
go vet ./internal/downloaders/ ./internal/mediaservers/
GOOS=linux CGO_ENABLED=0 go build ./...
gofmt -l internal/downloaders internal/mediaservers
```