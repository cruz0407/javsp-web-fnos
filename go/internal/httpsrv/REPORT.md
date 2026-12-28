# 阶段A · A1 httpsrv 交付报告（item 189）

> 历史记录：[295](../../../docs/reports/295-inapp-update.md) 已删除旧应用更新路由；现行接口以 `routes_table.go` 为准。

- 分支：`cruz0407/189-a1-httpsrv`（基线 `cruz0407/189-go-dev` d42e8bbb）
- 包目录：`go/internal/httpsrv/`（只改本目录与自己的测试；`contracts/`、`main.go`、`go.mod` 未改）
- 工具链：Go 1.22.12（本机临时安装验证），仅标准库；未引入 `chi`（`go.mod` 由协调者维护；路由用 Go 1.22 `net/http.ServeMux` 的 method+wildcard 模式，路由表与接口契约不变；协调者若加 chi，可直接复用 `routes_table.go` 与 `handlers()`）。
- 验证：`cd go && go test -count=1 ./...` 全绿；`go vet ./...` 无输出。

---

## 1. 已完成范围

### 1.1 路由骨架 + 231 API（`routes_table.go` / `server.go`）
- 按 `javsp_web/*.py` 装饰器实测导出 **231 条** `method+path`（含 2 条 WebSocket），`Routes()` 返回只读清单；`MuxPattern` 把 FastAPI `{x:int}`/`{path:path}` 转 Go 1.22 `{x}`/`{path...}`，根路由用 `GET /{$}` 避免与 SPA 回退冲突。
- 每条路由先做**认证分级**（public/user/admin/op/internal/ws），再进入 handler 或 stub；stub 统一 `501` + header `X-JavSP-Stub: 1` + 中文 detail `该接口尚未在 Go 版本实现：METHOD PATH（阶段A stub，由 A2/A3/A4 补齐）`。未登录/无权限时仍先返回与 Python 一致的 401/403 中文消息。
- 已实现的读路径 handler：
  - `GET /api/tasks`（`view=overview` 走缓存+ETag；`view=all/manual` 委托 `TaskQuerySource`）
  - `GET /api/tasks/overview-groups`、`GET /api/tasks/selection`、`GET /api/tasks/{task_id}`、`GET /api/tasks/{task_id}/children`
  - `GET /api/library/collection/rules`、`PUT /api/library/collection/rules`、`POST /api/library/collection/recompute`
  - `GET /api/discovery`、`/api/discovery/sources`、`/api/discovery/rankings`、`/api/discovery/rankings/first-page`
  - `GET /api/image-search/status`、`POST /api/image-search/query`、`GET /api/image-search/images/{image_id}`
  - 认证：`POST /api/auth/login`、`/api/auth/logout`、`GET /api/auth/me`、`GET/POST/PUT/DELETE /api/users`（admin）
  - 公共/静态：`/health`、`/api/public-info`、`/api/runtime`、`/api/config`(GET/PUT)、`/api/presets/convert`、`/api/avatars/{id}`、`/login`、`/`、`/next`、`/index.html`、`/classic`、`/favicon.ico`、`/fnos-bridge`、`/{path:path}`、`/assets/*`、`/google-browser/*`
- 其余写/刮削/NAS/榜单验证/AI/fnos/Sakura/订阅/extension 等为 stub（缺口见 §4）。

### 1.2 auth / session（`auth.go`、`login_security` 等价、`listeners.go`）
- cookie 名冻结：HTTPS `javsp_web_session`（`Secure`），HTTP `javsp_web_session_http`；`HttpOnly; Max-Age=43200; Path=/; SameSite=lax`，属性顺序按 Starlette `SimpleCookie` 排序逐字节对齐；删除 cookie 输出 `name=""; expires=<now GMT>; HttpOnly; Max-Age=0; Path=/; SameSite=lax[; Secure]`。
- `session_token` 选名/回落优先级逐条对齐（HTTPS 优先 Secure 名，HTTP 优先 http 名，另一名可回落；两种 scheme 同时到达时按各自优先）。
- 内存 session：`token_urlsafe(32)`（32 随机字节 base64url 无填充，43 字符）；记录 `(user_id, auth_version, expiry=now+43200)`；过期/登出/改密/改角色/改用户名/删号重建全部失效；profile/无操作更新不失效；重启即登出语义保持。双监听共享同一 `*Server`/`SessionStore`。
- PBKDF2-HMAC-SHA256 240000 轮，`pbkdf2_sha256$<salt_hex32>$<hex>` 逐字节一致（自实现 RFC2898，恒定时比较；测试含 Python 生成 golden 向量）。
- 登录限流逐条对齐 `login_security.LoginLimiter`：ip 30/username 10/窗口 300s/max_keys 4096，哈希前预留 pending、成功退款、失败不驱逐活桶、429 中文消息 + `Retry-After`。
- 代理信任 `proxy_headers=False` 等价：默认不信任任何 `X-Forwarded-*`；仅当 socket peer 精确命中 `JAVSP_WEB_TRUSTED_PROXIES`（IP 白名单，支持 `::ffff:` 映射）才解析 `X-Real-IP`（仅单值且合法）或 `X-Forwarded-For` 最右未受信跳（畸形即作废），`X-Forwarded-Proto` 仅单值 `https` 生效；`origin_allowed` 跨默认端口规则对齐。
- 监听计划 `PlanListeners/PlanListenersFromMap/PlanListenersFrom`：`JAVSP_WEB_TLS_CERTFILE/KEYFILE/TLS_PORT/PORT/HOST` 校验与中文错误消息对齐 `entry_tls.py`；`Serve(ctx, plan)` 支持 plain / 单 TLS / 双监听（HTTP + 第二 TLS 端口），共享 handler 与 session，`proxy headers` 不自动信任。

### 1.3 静态前端 + 缓存 / ETag / GZip（`static.go`、`response.go`）
- `ASSET_VERSION`：`web/assets` 顶层文件按名排序拼接后 sha256 取前 16 hex（与 server.py 一致）。
- `/login` 替换 `__ASSET_VERSION__`、`Cache-Control: no-cache`；`/`、`/next` 返回 `next.html` + `no-store`；`/index.html` 307 → `/`；`/classic` 精确内联 shim；`/favicon.ico` `no-cache`；`/fnos-bridge` 307 → `/#fnos-bridge`；SPA 名单/前缀 307 → `/#/...`，未知 404 `{"detail":"页面不存在"}`。
- `/assets/*` 中间件：`?v=ASSET_VERSION` 或 `/assets/next/assets/` → `public, max-age=31536000, immutable`，其余 `public, no-cache`；文件响应带 `Content-Type`/`Content-Length`/`Accept-Ranges`/`Last-Modified`/`ETag`（`md5(str(mtime)-size)`，内联 RFC1321 仅作缓存校验键）与 `If-None-Match`/`If-Modified-Since` 304。
- 任务/overview 响应：`ETag = W/"<payload sha256 hex>"`，`Cache-Control: private, no-cache`；**304 仍先完整重算 payload**（不早短路）；payload 用保序 JSON 序列化器对齐 Python `json.dumps(ensure_ascii=False, separators=(',',':'))`（含浮点 `0.7`/`0.0`、控制字符、U+2028 不转义、`<>&` 不转义）。
- GZip 中间件对齐 Starlette：`Accept-Encoding` 含 `gzip` 且 body ≥1024 且非 206/已有 `Content-Encoding`/排除类型（图片/字体/zip/grpc/event-stream/video 等）才压缩，`compresslevel=9`，追加 `Vary: Accept-Encoding` 并更新 `Content-Length`；小响应、304、`image/jpeg` 不压缩。

### 1.4 library/overview 读路径缓存（`library.go`、`collection.go`、`metrics_cache.go`）
- 完整移植 `library.py` 合并链路：本地 catalog/媒体服务器远端合并（`_local_collection` DSU 去重、`_merge_remote`、`_merge_times/_merge_keys/_merge_film/_film_mergeable/_media_record`）、路径归一/可用性判定、排序（`added_at`/`updated_at`/`created_at`/`publish_date`，稳定排序与 `_first_at` 回退）、搜索、分组（library/actress/producer/year/series/all，`未知女优/未知片商/未知年份` 占位、头像 catalog/actress_scope=all）、分页 offset 截断。
- 缓存：collection LRU 容量 8（签名含 catalog 修订、media 修订、libraries、path mappings；单飞构建；single-flight `_missing_shared` 可用性 pass）；response LRU 容量 64（key 含 generation、scope、judgments、libraries、metrics、rules、参数）；统计计数 `hit/miss/build/check_run/check_reuse/page_build/page_reuse/group_build/group_reuse`（`LibraryCacheStats()`）。
- **目录级可用性快照缓存（item 189 B10，`library_statcache.go`）**：可用性判定仍逐请求执行，但按目录取证：同目录 ≥2 条受判路径时缓存「目录签名（mtime/ctime/size/ino/dev）→ 路径判定」，每请求每目录只做一次目录 stat；目录签名变化（新增/删除/重命名/替换）只刷新该目录的已知路径，无 TTL，因此**外部删除仍在下一请求生效**并触发 `DeleteCatalogEntries`；catalog/media 修订号（集合签名）变化时丢弃全部快照重 stat；非 ENOENT 的 stat 错误不误删；目录无法 stat（权限/卸载/被删）时回落逐路径探测；**单片独占目录保持逐路径 stat**（快照只会多一次系统调用）。诊断计数 `stat_path/stat_dir/stat_reuse/stat_dir_refresh/stat_fallback/stat_revision_drop`；`JAVSP_LIBRARY_STAT_CACHE=off` 与 `JAVSP_LIBRARY_STAT_LATENCY_MS` 仅作性能诊断开关（默认值即生产行为）。并发同 generation 请求仍共享一次可用性 pass；≥512 片时 4 并发分片。
- `/api/tasks/{task_id}/preview` 与 FC2 本地剧照的抽帧：按 Python `_FRAME_BATCH=8` 分块，每块最多 8 个输入的单个 ffmpeg 进程；多输入 VAAPI 命令用一次 `-init_hw_device vaapi=javsp_hw:<node>` 注册设备、每个输入引用命名设备 `javsp_hw`（避免按输入重复建 VAAPI 连接）；失败即 degrade，落到原有 8 帧分块软解与单帧重试，`ffmpeg_hwaccel` 探测 TTL 30s、`set_mode`/`reset` 语义不变。
- 修订号每请求读取（`CatalogRevision()` 接口无 TTL，必须由 A2 直读 tasks.db `task_store_meta.library_revision_v1`）；`MetricsCache` 实现 `catalog_metrics` 0.5s TTL 合并（可注入 Clock/TTL/Key/Revision，返回副本，防止写污染）。
- 收集判定：`collection.py` 评估函数/规则/人工状态/`_public` 字段顺序逐条移植（默认 `MemoryCollection`，可注入 SQLite 版 `CollectionStore`）。
- query string 形态：`/api/tasks` 参数名/默认值/Literal 词表与 Python 一致（`view=all|manual|overview` 等）；非法参数 422；`view=overview&sort=created_at` 映射为 `added_at` 与 Python 相同。

### 1.5 config_validation / 错误消息（`config_validation.go`、`config_messages.go`、`yamlmini.go`、`config_handlers.go`）
- 中文消息表 `_FIELD_LABELS`/`_TYPE_MESSAGES`/`_MEDIA_RULE_MESSAGES` 从 Python 文件生成，`ValidationMessage`/`FormatValidationErrors`/`YAMLErrorMessage`/`MigrateTranslationEngines`/`MergeConfig` 逐条对齐；错误消息不回显提交值/密钥。
- 自实现最小 YAML 解析器（块映射/块序列/flow 列表与映射/引号/注释/YAML1.1 yes/no），用于 `/api/config`、`/api/presets/convert`；`test_error_messages` 的 `[private-test-secret,,]` 例给出 `第 2 行，第 32 列`（与 PyYAML 一致），无坐标时不编造坐标。
- `ValidateConfigData`：Go 版 schema 校验子集（scanner/media_types 规则、network/retry/timeout/proxy、crawler、summarizer/path、translator/fields/engine、copywriting/other），`test_config_validation_messages.py` 的全部断言在 Go 侧复刻通过；vendor `config.yml` 可被解析并校验通过。
- 配置 HTTP：`GET/PUT /api/config`（原文保留+解析错误脱敏；非映射中文提示；校验失败 400）、`POST /api/presets/convert`（YAML 内容错误与按 section 标头的 form 错误；非 admin 密钥脱敏）、`POST /api/presets` 的 YAML 校验边界（持久化仍 stub，见 §4）。

---

## 2. Parity 证据（Python 现行为 → Go 断言）

| 项 | 断言来源 | Go 测试 |
|---|---|---|
| overview 页面/分组 payload 字节 + ETag | 用 Python `library.overview_page_json/overview_groups_json`（固定 clock/avatar fixture）捕获 18 个 case 写入 `testdata/overview_golden.json`（default/page2/added_asc/updated_desc/publish_asc/publish_desc/query/group_actress/group_series/各组分组/actress_all/clamped_offset/media_merged/media_groups_library） | `TestOverviewGoldenParity` 逐字节比对 payload + `W/"sha256"` + `ETagForPayload` |
| HTTP ETag/304/If-None-Match | Python `_etag_json_parts`（304 仍重算、header 仅 ETag/Cache-Control） | `TestOverviewHTTPEtag304AndGzip` |
| PBKDF2/格式 | `hashlib.pbkdf2_hmac("sha256", b"admin", salt, 240000)` golden hex | `TestPBKDF2GoldenVectorAndFormat` |
| cookie 名/优先级/删除 cookie 字节 | `tests/test_auth_sessions.py`、`tests/test_login_security.py` 全部断言 | `TestLoginWritesOnlyTheCookieNameForItsScheme`、`TestCookiePriorityAndLogoutSemantics`、`TestAuthFailureMessagesAndRevocation`、`TestLoginLimiter*`、`TestLoginContextProxyTrustMatchesPython`、`TestOriginAllowedMatchesPython` |
| 监听计划错误消息/双监听共享 session | `tests/test_entry_tls.py` + server.py `_serve_dual` 注释 | `TestPlanListenersMatchesEntryTLS`、`TestDualListenersShareSessionStore`、`TestSingleTLSListenerServesHTTPSOnMainPort` |
| 静态缓存/SPA/头像/经典 shim | `tests/test_fnos_bridge_api.py::test_page_renders/default_page...` + server.py/inventory §11.4 | `TestStaticPagesAndCacheRules`、`TestAssetVersionMatchesPythonAlgorithm` |
| GZip 规则 | Starlette `GZipMiddleware(minimum_size=1024, compresslevel=9)` 源码行为 | `TestOverviewHTTPEtag304AndGzip`（含小响应/304 不压缩、解压后字节一致） |
| config_validation 中文消息 | `tests/test_config_validation_messages.py` 逐 case | `TestConfigValidationMessages`、`TestVendorConfigParsesAndValidates` |
| YAML 坐标/脱敏错误 | `tests/test_error_messages.py` YAML 部分 | `TestYAMLErrorMessageMatchesPython`、`TestConfigHTTPErrorContract` |
| overview 缓存容量/单飞/stat 语义 | `tests/test_library_overview_cache.py` 语义 | `TestStatCacheHitAndExternalDeletion`、`TestStatCacheIncrementalInvalidation`、`TestStatCachePerFilmDirectoryKeepsOneProbePerFilm`、`TestConcurrentIdenticalRequestsShareOneStatPass`、`TestConcurrentIdenticalRequestsShareOneColdStatPass`、`TestCollectionAndResponseCacheBoundsAndRevisionInvalidation`、`TestCollectionRulesAndManualChangesInvalidateETag` |
| 抽帧分块 / 硬解初始化复用 | `docs/reports/vaapi-intel-fnos-146.md`（每进程 0.3s VAAPI 初始化）+ `ffmpeg_hwaccel.extract_frames` | `TestPreviewJobChunksHardwareDecodeAtMostEightInputs`、`TestStillsJobHardwareBatchStaysWithinChunk`、`TestExtractFramesDegradesOnHardwareFailureAndStatusShowsNone`、`TestPreviewJobFallsBackToChunkedSoftwareWhenHardwareFails`、`TestFramesCommandHardwareUsesOneNamedVAAPIDevice`、`TestExtractFramesSoftwareSendsNoHwaccel`、`TestFramesCommandMatchesSingleFrameCommandsWithRealFFmpeg` |
| 0.5s metrics TTL | `task_store.catalog_metrics` | `TestMetricsCacheHalfSecondTTL` |
| query 词表/默认值 | 前端 `invalidateQueries` 前缀与 FastAPI 签名 | `TestQueryStringShapePreserved` |
| discovery/搜图错误契约 | `discovery_api.py`、`image_search_api.py`、`tests/test_image_search.py` 语义 | `TestDiscoveryReadEndpoints`、`TestImageSearchQueryErrorContract` |

TDD 说明：JSON 保序/浮点序列化与 auth 先写测试并观察红（编译失败/断言失败）后实现；library golden 在实现前先由 Python 抓取并落盘，Go 测试跑通即字节级对齐；其余按 Python 现有 pytest 断言逐条移植为 Go 用例。

---

## 3. 协调者 wiring：Deps 接口（`server.go`）

```go
// 入口（PARTITION 约定）
func RegisterRoutes(mux *http.ServeMux, deps Deps)
func New(deps Deps) *Server
func (s *Server) RegisterRoutes(mux *http.ServeMux) // 逐路由包 GZip/静态缓存/恢复中间件，可与其它 workstream 共用 mux
func (s *Server) Handler() http.Handler            // 整 mux 包一层中间件
func (s *Server) Serve(ctx context.Context, plan ListenerPlan) error // 双监听共享 session
func PlanListeners() (ListenerPlan, error)         // /PlanListenersFromMap/From
func (s *Server) LibraryCacheStats() map[string]int
func (s *Server) ClearLibraryCaches()
func (s *Server) OverviewPageJSON(...) / OverviewGroupsJSON(...)
```

`Deps` 关键字段（均可留零值安全降级）：

| 字段 | 用途 / 需要的实现 |
|---|---|
| `DataDir` / `WebDir` / `NoVncDir` / `VendorConfigPath` | 数据目录（users.json/config.yml）、`javsp_web/web`、noVNC 静态、vendor `JavSP/config.yml` |
| `Version` / `ReleaseLabel` / `Deployment` / `IsDocker` / `AIEnabled` | `/health`、`/api/public-info`、`/api/runtime`、`/api/update` 展示字段（默认 1.1.43） |
| `Users UserStore` | `FindUser/FindUserByID/ListUsers/UpsertUser/DeleteUser`；已提供 `FileUserStore(users.json)`（首启 seed admin/admin）与 `MemoryUserStore` |
| `Sessions *SessionStore` / `Limiter *LoginLimiter` / `Clock` / `TrustedProxies map[string]bool` | 内存 session 与限流；TrustedProxies 为 nil 时读 `JAVSP_WEB_TRUSTED_PROXIES`，空 map 表示不信任任何代理（`proxy_headers=False` 等价） |
| `LibrarySources LibrarySources` | A2 提供：`Catalog() ([]*OrderedMap, error)`（library_films summary + `_video_paths/_original_paths`）、`DeleteCatalogEntries(ids)`、`CatalogRevision()`（**每请求直读 tasks.db，不缓存**）、`CatalogMetrics()`、`MediaCatalog()`、`MediaRevision()`、`ListPathMappings()`、`Libraries()`（overview_libraries）；`Stat(path)` 可另在 `Deps.Stat` 注入（默认 os.Stat） |
| `Deps.Collection CollectionStore` | 默认 `MemoryCollection`；生产建议 A2 以 tasks.db `film_collection` 实现 `Rules/PublicRules/Enrich/EnrichItem/SetManual/JudgeItem/RecomputeAll/SaveRules/JudgmentKey` |
| `Deps.TaskSource TaskQuerySource` | A2 提供 `/api/tasks?view=all|manual`、selection、detail、children 的 SQL 结果（`ListTaskSummaries/TaskSelection/TaskDetail/TaskChildren`）；handler 负责参数校验、认证、enrich、ETag/304 |
| `Deps.MediaRoots func() []string` | A3/A4 提供 fnos manager `settings().media_dirs`（可用性判定与逐请求 stat 的根目录） |
| `Deps.Stat func(string) error` | 默认 os.Stat；测试注入计数/延迟 |
| `Deps.DiscoverySource DiscoverySource` | A4 提供 `Sources/Rankings/FirstPage/Discover`（可直接透传 422/502 `*HTTPError`、user/role/preiod/refresh） |
| `Deps.ImageSearch ImageSearchSource` | A3 提供 `Status()/Query(content,mime)/Thumbnail(id)`；handler 负责 503/415/413/408/429/422/404 中文映射与 no-store |
| `Deps.AvatarCatalog []AvatarEntry` | 可选覆盖 `assets/avatar-catalog.json`（`Source=="gfriends"` 才进入 actress 头像映射） |

`*OrderedMap` 为保序 JSON 对象（同 CPython dict 插入序），跨 workstream 传数据请用 `ParseJSON`/`OrderedMap`/`DumpJSON`，不要用 Go map 传需字节对齐的 payload。

---

## 4. Stub 缺口 / 已知限制（诚实清单）

### 4.1 仍为 stub 的接口族（501 + `X-JavSP-Stub: 1`）
- 写/刮削/NAS：`POST /api/tasks`、`/api/tasks/plan`、`/api/tasks/{...}/cancel|restore|metadata|images/retry|stills/generate|playback*`、`/api/library/{delete,repair}`、tasks collection 写、`POST /api/tasks/{...}/collection/recompute`；
- 任务/影片详情外观：所有 `/api/tasks/{id}/cover*`、`/fanart*`、`/backdrop`、`/preview*`、`/copy*`；`local_preview.decorate` 未调用；
- 配置/预设写：`POST /api/presets`（校验后 stub）、`PUT/DELETE /api/presets/{id}`、`POST /api/presets/network/*`、`PUT /api/config` 已实现但 `effective_crawler_selection`（爬虫清单过滤/迁移）未实现、`GET /api/config` 返回 `crawler_warnings: []`；
- 其它读但属 A2/A3/A4：`/api/update*`、`/api/ffmpeg/*`、`/api/path/*`、`/api/cookiecloud*`、`/api/crawler-config*`、`/api/copy-crawlers`、`/api/presets*` GET、`/api/tasks` 无 `TaskSource` 时、`/api/fnos-bridge/*`、`/api/media-servers*`、`/api/qbittorrent*`、`/api/downloads*`、`/api/downloaders*`、`/api/auto-scrape-schedules*`、`/api/channel-health*`、`/api/subscriptions*`、`/api/sakura/*`、`/api/discovery/javranking/*`、`/api/discovery/plugins`、`/api/discovery/rankings/verification*`、`/api/ai/*`、`/api/extension/*`、`/api/manual-browser*`（含 2 个 WebSocket）、`/api/image-search/{rebuild,pause}`、`/api/profile*`、`/api/scrape-status`。
- WebSocket 路由按 `GET` 注册（Go ServeMux 无 WS method），当前 stub/未做 upgrade 转发（A4）。

### 4.2 已知实现差异/限制
1. **未加 chi**：`go.mod` 禁改且不可引入依赖；当前用 Go 1.22 ServeMux。协调者加 chi 后路由表可直接迁移（`allRoutes` 已冻结）。
2. **config 校验模型是子集**：覆盖 `test_config_validation_messages.py` 全部场景与 vendor 默认配置；未逐条复刻 pydantic 全部 400+ 字段/联合类型错误；`effective_crawler_selection`、`_coerce_like`、YAML `safe_dump` 精确输出未对齐（`DumpYAML` 为近似块样式）；`test_core_model_import_failure` 对应 Python import 场景在 Go 无等价物。
3. **YAML 解析器为最小子集**：支持 vendor config.yml 结构、块/flow 列表映射、单双引号、注释、YAML 1.1 bool；不支持锚点/别名、多文档、block scalar(|/>)、复杂转义；解析错误坐标对 `[a,,b]` 与 PyYAML 一致，其他畸形输入坐标可能略有偏差（消息格式一致且不泄露源文）。
4. **GZip 压缩字节**：Go `compress/gzip` 与 Python zlib 输出字节不同（语义/解压后一致；ETag 基于未压缩 payload，不受影响）。
5. **静态文件 Range/多段 Range 未实现**：`Accept-Ranges: bytes` 头保留，但 Range 请求返回 200 全量（前端静态资源无视频流需求；媒体播放走 A3/A4）。
6. **静态文件 ETag**：为与 Starlette `md5(str(mtime)-size)` 对齐内联了 RFC1321（仅缓存键用途）；浮点 mtime 字符串精度与 Python 在极高精度下可能有末位差异。
7. **runtime.deployment**：非 Docker 返回 `"go"`（Python 为 `"python"`/`"exe"`）；Docker 返回 `"docker"` 一致。若需完全对齐可改 `Deps.Deployment`。
8. **`/api/tasks?view=overview` 的 collection filter 与 enrich**：依赖 `CollectionStore`；默认 `MemoryCollection` 的 `film_key`/规则/公开字段已移植，但 SQLite 落表由协调者注入实现（A2 schema `film_collection`）。
9. **`film_detail`**：`media-` 前缀路由、`local_preview.decorate`、`collection_judge.enrich_item` 的后续展示细节（nfo/subtitles/预览状态）不在本包，`TaskDetail` 由 `TaskQuerySource` 返回并 enrich collection。
10. **登录限流状态内存**：与现状一致（单进程单副本假设；多副本需共享存储）。
11. **`POST /api/presets` 等写路由**：为满足错误消息契约先做 YAML/校验，再返回 501；真正持久化交 A2 `data/` 单写者。
12. **`test_core_model_import_failure` / `_redacted_yaml` 精确缩进**：未逐字节复刻；非 admin 的 convert 脱敏按 key 递归替换 `********`（URL 内嵌凭据脱敏未做）。

---

## 5. 测试清单（`go test ./internal/httpsrv -v`）

- `jsonorder_test.go`：Python json.dumps 字节/浮点/控制字符/U+2028/保序解析更新。
- `auth_test.go`：PBKDF2 golden、cookie 名/优先级、登录/登出/me/users、吊销全链路、admin/op 403 消息、限流准入/pending/容量、代理上下文全表、origin_allowed、token TTL。
- `web_test.go`：asset version、静态页面与缓存、头像、ETag/304/GZip、query 形态、231 路由清单与 stub。
- `library_test.go`：18 个 Python golden case 字节+ETag 对齐。
- `library_cache_test.go`：逐请求 stat/外部删除/非 ENOENT、并发单飞、容量 8/64、修订失效、规则/人工判定失效、metrics 0.5s TTL、query 词表。
- `listeners_test.go`：监听计划校验/错误消息、双监听共享 session、单 TLS、坏证书。
- `handlers_test.go`：discovery 默认参数/透传、搜图 503/415/413/408/429/422/404 与 no-store。
- `config_test.go`：vendor 配置解析校验、config_validation 全消息场景、YAML 坐标/脱敏、`/api/config`/`/api/presets/convert` HTTP 错误契约。