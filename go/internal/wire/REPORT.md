# 阶段A·整合 A5（item 189）交付报告：main.go wiring + 契约收敛 + stub 补齐 + 组合验证

- 分支：`cruz0407/189-a5-integrate`（基线 `cruz0407/189-go-dev@75e69914`，含 A1 httpsrv / A2 tasks（含缺口补齐：YAML task-config、gb18030/cp932、全 Unicode casefold）/ A3 fnos+imaging / A4 sidecar+discovery（含 x/net/html DOM 升级））
- 只改：`go/main.go`、`go/internal/contracts/`（新增 `pyjson` 子包）、新增 `go/internal/wire/`、`go/go.mod`+`go/go.sum`（tidy）、`.gitattributes`（testdata 行尾修复）；`httpsrv` / `tasks` 仅做 `contracts/pyjson` 的 **import/别名替换**（不改逻辑）；`httpsrv/library.go` 删除一行 `rawJSON` 类型声明（改为 `pyjson.RawJSON` 别名）；A2/A3/A4 其余包内部一律未改。
- 工具链：Go 1.22.12 (windows/amd64)，`GOOS=linux CGO_ENABLED=0` 交叉编译。

---

## 1. 契约收敛：`go/internal/contracts/pyjson`

| 项 | 说明 |
|---|---|
| 新增包 | `go/internal/contracts/pyjson`：**唯一** Python 兼容 JSON 编解码器 |
| 类型 | `OrderedMap`（保序对象，Set/SetDefault/Get/Has/Delete/Keys/Len/Clone/String/Map/List）、`JSONPair`/`OrderedObject`、`Number`（保留字面量拼写）、`RawJSON` |
| 函数 | `Dump`/`DumpString`/`DumpBytes`/`DumpPretty`/`Encode`/`EncodeString`/`EncodePretty`/`EncodePrettyString`/`ParseJSON`/`Truthy`/`ConvertToOrdered`/`FormatFloat` |
| 编码规则 | ensure_ascii=False（UTF-8 原样、`<>&` 不转义、U+2028/U+2029 原样、C0 用 `\b\f\n\r\t`/`\u00xx`）；**CPython `repr` 浮点**：`-4 ≤ exp < 16` 定点且整数补 `.0`（`1767225600.0`），否则科学计数两位带符号指数（`1e+16`、`1e-05`、`1e+300`），`NaN`/`Infinity`/`-Infinity` 字面量；insertion order；Go map 回落 sorted keys |
| 收敛方式 | `httpsrv/jsonorder.go` 改为对 `pyjson` 的**类型别名 + 函数委托**（`type OrderedMap = pyjson.OrderedMap`、`jsonNumber`/`rawJSON` 别名，`NewOrderedMap/DumpJSON/ParseJSON/Truthy` 委托）；`tasks/pyjson.go` 改为 `JSONPair`/`OrderedObject` 别名 + `DumpJSON/DumpJSONPretty/DumpBytes` 委托（签名 `(string, error)` 不变）。两包调用点与测试零改动 |
| 顺带修正 | 旧 `httpsrv.writePyFloat` 用 Go `strconv 'g'`（`1767225600.0` 会输出 `1.7672256e+09`）、旧 `tasks.encodeFloat` 用 encoding/json 规则（`1e-09` 而非 `1e-09` 的 Python 写法）都不是 CPython repr；统一后由 `TestFormatFloatMatchesPythonRepr`（26 个 Python 实跑值 + 运行时 `0.1+0.2`）锁定 |
| 测试 | `go/internal/contracts/pyjson/pyjson_test.go`：Python golden（紧凑/pretty/浮点表/控制字符/U+2028/结构化 struct 嵌入/Number/RawJSON/Truthy/OrderedMap 辅助/`ParseJSON` 尾随内容拒绝），golden 由 CPython 3.12 实跑生成 |

`go/internal/httpsrv` 与 `go/internal/tasks` 的既有测试在替换后全部通过（38+ 测试文件，零改动）。

## 2. 跨平台修复：fnos 一致性表 CRLF（协调者补充项）

- 根因：Windows `core.autocrlf=true` 把 `go/internal/fnos/testdata/consistency_table.md`（仓库内为 LF）检出成 CRLF，测试按字节比较 LF 期望值失败（`TestConsistencyTableRowByRow`），与 A2/A3/A4 代码无关。
- 修复：`.gitattributes` 增加
  ```
  go/**/testdata/** -text
  go/**/testdata/*.md text eol=lf
  go/**/testdata/*.json text eol=lf
  ```
  （文本 golden 恒以 LF 检出，PNG 二进制固定件显式 `-text` 不受影响；本机已重检出一遍 testdata，`git ls-files --eol` 与 `file` 确认 LF / PNG 未损）。
- 结果：`TestConsistencyTableRowByRow` 转绿（见 §5）。

## 3. main.go wiring 映射表

`main.go` 仅做：flag/env → `wire.Options` → `wire.New` → `httpsrv.PlanListeners` → `Server.Serve(ctx, plan)`（`signal.NotifyContext` 优雅退出）。全部装配在 `go/internal/wire`。

### 3.1 `httpsrv.Deps` ← 提供方

| Deps 字段 | 提供方（wire 适配器） | 实现要点 |
|---|---|---|
| `DataDir`/`WebDir`/`NoVncDir`/`Version`/`ReleaseLabel`/`Deployment`/`VendorConfigPath` | Options / env / 参数 | `VERSION` 文件回退；`VendorConfigPath = vendor/JavSP/config.yml` |
| `Users` | 留空 → httpsrv `FileUserStore(data/users.json)`（首启 seed admin/admin） | 与 Python 一致 |
| `AIEnabled` | `wire.App.aiEnabled` ← `sidecar.AISettingsStore.LoadAISettings()` | 启用且有 api_key/base_url 才为 true（`/api/runtime.ai_enabled`） |
| `LibrarySources` | `wire.librarySources`（A2 `tasks.TaskStore` + `data/path-mappings.json`） | `Catalog` 直读 `library_films` 并用 `pyjson.ParseJSON` **按存储 JSON 文本重排键序**、补 `_video_paths/_original_paths`（tasks 的 `Catalog()` 返回 Go map 会丢序）；`CatalogRevision` **每请求直读** `task_store_meta.library_revision_v1`（无 TTL）；`CatalogMetrics` 按 Python `_metrics` 的 SELECT 键序重建；`DeleteCatalogEntries` → `TaskStore.DeleteCatalogEntries`；`ListPathMappings` 读 `data/path-mappings.json`；`MediaCatalog`/`MediaRevision`/`Libraries` 空（媒体服务器客户端未移植，见 §4 缺口）；`Stat` = `os.Stat` |
| `TaskSource` | `wire.taskQuery`（A2 `TaskStore.Page/Selection/Children/Record`） | `ListTaskSummaries` = `Page` + 按 id 回读 `tasks.summary` 保序重排、外层键序 `items/total/limit/offset/metrics`；`TaskSelection` = `Selection`；`TaskChildren` = `Children` + 保序重排；`TaskDetail` = `tasks.payload | tasks.summary`（缺失回落 `library_films` 的 `payload|summary`）+ `added_at` 回填（`task_store.catalog_added_at`）；`media-` 前缀返回未找到（媒体服务器客户端缺口） |
| `Collection` | `wire.sqliteCollection`（`tasks.db film_collection` + `data/collection-rules.json`） | 与 `httpsrv.MemoryCollection` 同一套 `EvaluateCollection`/`CollectionFilmKey`/`ParseCollectionRules`，公开载荷逐字段对齐（`app_test` 与 MemoryCollection **逐字节比对**）；`SaveRules` 经 A2 `DataStore.WriteJSON` 单写者落盘；`JudgmentKey` = `[count, max(updated_at), sum(len(manual_state))]` |
| `MediaRoots` | `fnos.LoadSettings().MediaDirs`（A3 `data/fnos_bridge.json` 合并 env 默认） | 每请求读取（小 JSON），设置改动即时生效 |
| `DiscoverySource` | `wire.discoverySource` ← A4 `discovery.RankingCache`（`Fetch`=`discovery.Client.FetchHTML`, `FetchMore`=`FetchMoreHTML`） | `Sources` = `discovery.SourceInfos`；`Rankings` = `Rankings.Get` + `SupersedeVerifications` + `AutoVerificationPayload`（refresh 且 admin）+ owned 标记；`FirstPage` = `FirstPage`+`Peek`；`Discover` = local recents + 订阅 releases + ranking board + subscription_errors；422（`RankingSelectionError`）/502（`SourceError`）直透；owned 标记 `wire.inventory`（catalog → 归一化番号，`owned/cover/source_cover/source_fanart/backdrop/film_id`） |
| `ImageSearch` | **nil**（A3 未移植 `ImageIndex` sqlite 工作线程，仅 features/score） | 保持 Python「索引未就绪」503 语义（非 501 stub） |
| `Stat` | 缺省 `os.Stat`（覆盖点保留） | — |
| `Deps.AvatarCatalog` | 缺省（读 `javsp_web/web/assets/avatar-catalog.json`） | — |

### 3.2 A4 sidecar 装配

| 组件 | 构造 | 用途 |
|---|---|---|
| `ConfigStore` / `ConfigHandlers` | `sidecar.NewConfigStore(dataDir, vendorDir)` + `SeedData()` | `data/config.yml`、`data/presets.json` 种子；A1 的 `GET/PUT /api/config` 仍走 httpsrv 自身实现，ConfigHandlers 保留给后续替换 |
| `AISettingsStore` / `AIHost` | `sidecar.NewAISettingsStore(dataDir)`、`&sidecar.AIHost{Store, Client:nil}` | `/api/ai/settings|test|models`（admin guard） |
| `ExtensionAPI` | `Drafts: NewDraftStore()`、`Auth: wire.sessionToken`（读 httpsrv `SessionToken` + `Sessions.Lookup`）、`Owned: wire.ownedIdentifiers`（catalog 归一化番号） | `/api/extension/owned|drafts|drafts/{key}` |
| `ScopeManager` / `ControlHandler` / `DesktopHub` / `DesktopHandler` | `NewScopeManager(port, scheme, backend)`；backend = `&sidecar.HTTPBrowserBackend{BaseURL: $JAVSP_MANUAL_BROWSER_URL}`（未设置则 nil → 接口返回 503/空态）；`DesktopHandler.Authorized` = httpsrv `RequireAdmin` | 每任务 env 注入 `JAVSP_MANUAL_BROWSER_URL/TOKEN`（`RegisterScope`）；internal fetch/result；sessions/extend/refresh/cancel；desktop WS |
| `HealthService` | `sidecar.NewHealthService(dataDir)` | `GET/POST/PUT /api/channel-health*`；active sources = `crawler.selection`（`data/config.yml` + `data/presets.json`，缺失回退 `vendor/JavSP/config.yml`，5s 缓存，同 `source_health._active_sources`）；探活用 `sidecar.RunHealthProbe`（`javsp_web.health_probe` + 冻结预算） |
| `CookieCloudStore` / `CookieCloudSync` | `NewCookieCloudStore(dataDir)`、`NewCookieCloudSync(dataDir, settingsProvider)` | `GET/PUT /api/cookiecloud`（校验顺序/中文消息同 `server.update_cookiecloud`；`has_password`/`updated_at`）、`POST /sync`、`POST /test`（`FetchCookieCloud` + `CookieCloudSummary`）；每任务 env 写入 `JAVSP_COOKIECLOUD_FILE`=`data/task-cookiecloud/<task>.json`（`WriteCookieCloudSnapshot`，仅在启用时） |

### 3.3 A2 tasks 装配

| 组件 | 构造 / 注入 | 说明 |
|---|---|---|
| `TaskStore` | `tasks.OpenTaskStore(dataDir)` | `httpsrv` 三个适配器的数据源；`Close` 挂 `App.Close` |
| `DataStore` | `tasks.NewDataStore(dataDir)` | `collection-rules.json` 写、`presets.json` 读、auto-scrape schedules 读 |
| `Manager` | `tasks.NewManager(ManagerConfig{Store, DataDir, VendorDir, PythonPath, Workers, EnvBuilder: wire.sidecarEnv, OnFinish: wire.onTaskFinish})` | `EnvBuilder` 注入 browser scope token/URL、CookieCloud 快照文件、健康跳过文件/理由、ffmpeg hwaccel；`OnFinish` 成功后 `FnosScheduler.QueueAutoSync(outputPaths)` |
| `Scheduler` | `tasks.NewScheduler()` + `AddDefaultJobs(...)` + `Add(fnos tick 5s)` + `Add(auto-scrape tick 10s)` | CookieCloud tick → `CookieCloudSync.SchedulerTick()`；subscription tick → `Subscriptions.Enqueue(dueOnly=true)`；source-health tick → 见 §4 缺口（当前仅 `SkipDetails()`）；updater / javranking tick = nil（Python-only）；fnos tick → `FnosScheduler.Tick(ctx)`（A3 `RunNow` 回调 = `fnos.RunOnce`） |
| `FnosScheduler` | `tasks.NewFnosScheduler(dataStore, app.runFnosNow)` | `runFnosNow` 以 goroutine 跑 A3 `fnos.RunOnce(settings, logFn, RunOptions{Mode, Paths})` 并等待 ctx |

### 3.4 A3 fnos 装配

| 项 | 说明 |
|---|---|
| 全局 | `fnos.SetDataDir(dataDir)`、`fnos.VendorDir = vendorDir`（`actress_alias.json` 路径） |
| `BridgeManager` | `fnos.NewManager()`：设置缓存/日志环/pending 队列 | 
| 入口 | `fnos.RunOnce`（`POST /api/fnos-bridge/run` 异步 + `FnosScheduler` tick）、`fnos.SaveSettings` / `Settings`（`GET/PUT /api/fnos-bridge/config`）、`Logs`（`GET /logs`） |
| 未接 | `fnos.RefreshPoster`（需整合层 film 解析：task_store/playback/path_map → A3 报告 §3.3 明确留给整合，本次未实现 → poster status/refresh 保留 501）；`fnos.RefreshSubtitles` 钩子未注入（`subtitles.py` 未移植）；`imaging` 派生/WebP 路径未挂 `/artwork`（A1 的 artwork 路由仍是 stub） |

## 4. stub 补齐结果

命中方式：`wire` 在外层 `http.ServeMux` 注册已实现路由 + `guard()`（按 `httpsrv.Routes()` 的冻结 `Auth` 级别做 user/admin/op/internal 校验，401/403 文案与 httpsrv stub 一致），再把 `httpsrv` 完整 handler 作为 `"/"` 兜底，因此**未命中的路由仍返回原 501 + `X-JavSP-Stub: 1`**；`httpsrv` 内部一行未改。

### 4.1 已 wire 的 42 条（原 501 stub → 实现）

| 路由 | 处理器 | 提供方 |
|---|---|---|
| `POST /api/extension/owned`、`POST /api/extension/drafts`、`POST /api/extension/drafts/{key}` | `ExtensionAPI.*Handler` | A4 |
| `GET/PUT /api/ai/settings`、`POST /api/ai/test`、`POST /api/ai/models` | `AIHost.*Handler` | A4 |
| `POST /api/manual-browser/internal/fetch`、`GET /api/manual-browser/internal/result/{job_id}` | `ScopeManager.Internal*Handler` | A4 |
| `GET /api/manual-browser`、`DELETE /api/manual-browser/{session_id}`、`POST .../{extend,refresh}`、`GET .../{session_id}/desktop`(WS，按 GET 注册) | `ControlHandler` / `DesktopHandler` | A4 |
| `GET /api/channel-health`、`POST /probe`、`POST /reset`、`PUT /settings`、`POST /{source}/probe`、`POST /{source}/reset` | `wire` 薄封装 `HealthService` | A4 |
| `GET/PUT /api/cookiecloud`、`POST /api/cookiecloud/{sync,test}` | `wire` 薄封装 `CookieCloudStore/CookieCloudSync/FetchCookieCloud` | A4 |
| `GET/POST /api/subscriptions`、`POST /refresh`、`GET /actors`、`GET/PATCH/DELETE /{id}` | `wire` 薄封装 `discovery.Subscriptions` + `PublicSubscriptionRow` | A4 |
| `POST /api/tasks/{task_id}/cancel`、`DELETE /api/tasks/{task_id}`、`POST /api/tasks/{completed,failed}/clear` | `wire` → `Manager.Cancel` / `TaskStore.Delete` / `DeleteIdle` | A2 |
| `POST /api/tasks/clear-batch` | `wire` → `TaskStore.DeleteSelected`（含 running 保护） | A2 |
| `GET/PUT /api/fnos-bridge/config`、`GET /status`、`POST /run`、`GET /logs`、`GET /history` | `wire` → `fnos` BridgeManager/RunOnce | A3 |

计：231（冻结路由）= 38（A1 已实现）+ 42（本次 wire）+ 151（仍 501 stub）。

### 4.2 仍为 501 stub 的 151 条（按缺口归因）

| 族 | 条数 | 缺口原因（无 Go 实现者 / 依赖未移植模块） |
|---|---:|---|
| `/api/ai/chat|conversations*|skills*|test-search` | 13 | A4 只做了 settings/test/models；对话/技能/工具调用循环（`ai.py`/`ai_router.py`/`ai_skills.py`）未移植 |
| `/api/auto-scrape-schedules*`、`GET /api/download-auto-scrape-runs` | 7 | A2 有 `DataStore` CRUD 原语但 `create_tasks`/`subscription_tick` 回调依赖 `task_scans.submit_scan` + `PrepareTasks` 编排，未接线（`autoScrapeTick` 目前只跑列表） |
| `/api/crawler-config*`、`/api/crawlers`、`/api/copy-crawlers` | 11 | `crawler_resolution.py`/`crawler_sources.py`（含版本哈希/遮蔽校验、自定义爬虫 AST 扫描）未移植 |
| `/api/discovery/javranking/*`、`/api/discovery/plugins`、`/api/discovery/rankings/verification*` | 7 | Shakura/javranking provider、plugin_host 未移植；`VerificationRegistry` 需要 `BrowserManager` 形状后端（`RegisterScope(scope, float64)(token,err)` / `Start` / `Result` / `Status` / `Cancel`），Go `ScopeManager` 是任务作用域 API，需一层适配（本次未做） |
| `/api/downloaders*`、`/api/downloads*`、`/api/qbittorrent*` | 14 | 下载器/qBittorrent 管理（`qbittorrent.py` 等）未移植 |
| `/api/ffmpeg/*` | 3 | `ffmpeg_hwaccel.py` 探测未移植 |
| `/api/fnos-bridge/database/*`、`poster/{status,refresh}` | 8 | A3 明确未包含 `database.py`/`database_delete.py` 管理端；`poster` 需整合层 film 解析（见 §3.4） |
| `/api/image-search/{rebuild,pause}` | 2 | A3 未移植 `ImageIndex`（索引 sqlite + 后台线程） |
| `/api/library/{delete,repair}` | 2 | `task_actions.py`/`library.py` 删改链路未移植 |
| `/api/media-servers*` | 6 | 媒体服务器（Emby/Jellyfin）客户端未移植（同时导致 `LibrarySources.MediaCatalog/Libraries` 为空） |
| `/api/path/*`、`/api/path-history`、`/api/path-mappings` | 8 | `path_browse.py`/`path_history_api.py` 未移植（`path-mappings.json` 只做只读消费） |
| `/api/presets`（GET/PUT/DELETE/network tests） | 5 | preset 仓储 + 代理/FlareSolverr 连通性测试未移植（A4 有 `ConfigStore` 落盘原语） |
| `/api/profile*` | 4 | 用户 profile/community session（`storage.py` profile）未移植 |
| `/api/sakura/*` | 7 | Sakura 插件宿主/市场按决策下线，未移植 |
| `/api/scrape-status` | 1 | `scrape_status.py` 状态聚合未移植 |
| `POST /api/tasks`、`POST /api/tasks/plan`、`POST /api/tasks/retry-batch` | 3 | 需 `task_scans.submit_scan` / `create_gap_plan` / `task_actions.retry_batch`（智能计划/资料回填/重试编排）未移植；`PrepareTasks`/`Inspector` 可用但缺 config 快照与 scan 任务语义 |
| `/api/tasks/{id}/...`（artwork/cover*/fanart/backdrop/copy*/images/retry/metadata/playback*/preview*/restore/stills/collection 写） | 46 | 封面/剧照编辑管线（`cover_edit.py`/`fanart_edit.py`/`google cover`/`local_preview.py`/`local_stills.py`/`playback`/`artwork_repair.py`）与 A3 派生图未接线 |
| `/api/update*` | 4 | `app_update.py` 未移植（scheduler updater tick = nil） |
| 合计 | 151 | |

（按族聚合条数合计 151 = 46+14+13+11+8+8+7+7+7+6+5+4+4+3+3+2+2+1，与附录 A 逐条清单一致。）

### 4.3 已知偏差 / 诚实限制

1. **`/api/image-search/*` 读路径返回 503**（`图片索引正在启动，请稍后重试`）而非 501：这是 Python 启动前语义，因 `ImageIndex` 未移植；`/rebuild`、`/pause` 仍 501。
2. **A4 返回 Go map 的 payload 键序为 sorted**（`/api/discovery*`、`/api/channel-health*`、`/api/cookiecloud*`、`/api/subscriptions*`）：A4 包用 `map[string]any` 无法恢复 Python dict 插入序。这些接口无 ETag 契约，前端按 JSON 解析，仅字节序与 Python 不同（已在 `orderedDiscoveryMap` 注释与测试说明）。overview/tasks 等有 ETag 契约的载荷走 `pyjson` 保序解析，字节对齐。
3. **媒体服务器（Emby/Jellyfin）半区为空**：`MediaCatalog()` 返回 nil、`Libraries()` 返回 nil、`MediaRevision()` 固定 `"0"`；overview 只合并本地 catalog。
4. **wire 新增路由未包 GZip/静态缓存中间件**（httpsrv 的 gzip 中间件未导出）：这些路由的 JSON 响应不压缩（语义一致、载荷略大）；httpsrv 路由仍走完整中间件。
5. **`/api/channel-health/probe*` 探活依赖 Python**：`sidecar.RunHealthProbe` 需要 `python -m javsp_web.health_probe` 与可用的 `data/config.yml`；无 Python 环境时该接口返回空行集合（不报错）。
6. **健康 source-health 定时 tick 仅刷新跳过快照**：Python `source_health` 的自动探活调度（`auto_probe_enabled` + 间隔）未在 Go tick 中实现；手工探活可用。
7. **auto-scrape tick 未创建任务**（见 §4.2）；**fnos poster 强刷/film 解析**、**`fnos.RefreshSubtitles`** 未接线（见 §3.4）。
8. **`/api/cookiecloud` PUT 的 `updated_at`** 由 wire 补写到 `data/cookiecloud.json`（A4 `CookieCloudStore.Save` 不写该字段），字段集仍与 Python 一致。
9. **`/api/fnos-bridge/status`** 为 Go 侧组装：`running/settings/logs/last_run`；Python 的 `manager.status()` 还含 batch/队列细节，Go 无对应实现（`history` 固定 `{"runs": []}`）。
10. **`/api/subscriptions` POST actor 与 `/actors`** 返回 502（需要 JavDB `WebCatalog` 在线目录，未移植）；film 订阅创建/列表/暂停/删除/刷新排队均已实现，刷新结果因同一原因记录 `last_error`。
11. **`/api/manual-browser` 控制面在未设置 `JAVSP_MANUAL_BROWSER_URL` 时 backend 为 nil**：sessions 返回空列表，extend/refresh/cancel 返回 A4 的不可用响应；deploy 时需由 Python 侧 loopback bridge 提供该地址（A4 报告 §3 已说明浏览器会话仍由 Python 持有）。
12. **A3 `WebP` golden 在本机 SKIP**（Windows 无 cgo/libwebp），阶段 B CI 跑 `CGO_ENABLED=1` + `libwebp-dev 1.6.0`。

## 5. 组合验证输出

环境：`go1.22.12 windows/amd64`，`cd go`。

```
$ go test -count=1 ./...
?   	javsp-go	[no test files]
?   	javsp-go/internal/contracts	[no test files]
ok  	javsp-go/internal/contracts/pyjson	0.084s
ok  	javsp-go/internal/discovery	0.512s
ok  	javsp-go/internal/fnos	14.250s
ok  	javsp-go/internal/httpsrv	2.976s
ok  	javsp-go/internal/imaging	0.337s
ok  	javsp-go/internal/sidecar	1.156s
ok  	javsp-go/internal/tasks	4.958s
ok  	javsp-go/internal/wire	2.321s

$ go vet ./...
（无输出）

$ GOOS=linux CGO_ENABLED=0 go build ./...
（无输出，exit 0）

$ go build ./...
（无输出，exit 0）

$ go mod tidy
（go.mod 无变化；go.sum 去掉未用的 golang.org/x/sys v0.22.0 hashes，保留 v0.28.0）

$ gofmt -l  <LF 归一后的内部副本>    # Windows core.autocrlf=true 会把 CRLF 检出当作未格式化
（无输出）

$ go test -count=1 ./internal/imaging -run TestWebPGolden -v
--- SKIP: TestWebPGoldenDigest (0.00s)   # 本机无 cgo/libwebp，阶段B CI 跑
```

真实二进制冒烟（`main.go` 全链路）：

```
$ go build -o javsp-go . && JAVSP_WEB_PORT=18099 ./javsp-go -data-dir /tmp/a5data -web-dir ../javsp_web/web -vendor-dir ../vendor/JavSP
2026/12/17 03:27:55 javsp-go: 启动监听 http://127.0.0.1:18099 (map[])
health=200 {"status":"ok","version":"1.1.43"}
/login=200   /api/tasks?view=all(anon)=401   /api/fnos-bridge/config(anon)=401
```

`go/internal/wire/app_test.go` 覆盖的组合面：

| 测试 | 断言 |
|---|---|
| `TestWiredAppServesCoreSurface` | 18 条已 wire 路由 200 且无 `X-JavSP-Stub`；7 条仍 stub 路由 501+`X-JavSP-Stub`；匿名访问 wired 路由 401；internal fetch 无 token 被 A4 拒绝；`/api/image-search/status` = 503 且非 stub |
| `TestOverviewReadsCatalogThroughAdapters` | `library_films` → `LibrarySources` → library.go：overview 200、`ETag W/"…"`、同 ETag 复验 304、`metrics` 键存在、collection 判定已并入、`overview-groups?by=actress` 200 |
| `TestTaskReadAndWritePaths` | `GET /api/tasks?view=all`（分页条目）、`GET /api/tasks/{id}`（`added_at` 回填）、`POST /api/tasks/completed/clear`（deleted=1）、`DELETE` 缺失任务 400 + Python 文案 |
| `TestCollectionRulesRoundTripPersistsThroughDataStore` | `PUT/GET /api/library/collection/rules` 往返；重开 app 后 `collection-rules.json` 仍生效 |
| `TestSQLiteCollectionMatchesMemoryCollection` | `sqliteCollection` 与 `httpsrv.MemoryCollection` 在 Enrich/JudgeItem/SetManual(设/清)/RecomputeAll 后的公开载荷**逐字节相同** |
| `TestDiscoverySourceUsesRankingCache` | `/api/discovery/sources` 5 个内置源；未知 source → 422；`/rankings/first-page` 200 非 stub |
| `TestCookieCloudSettingsRoundTrip` | GET 含 `sync`；PUT 后 `has_password=true`、不泄漏 `password`；`clear_password+enabled` → 400 |
| `TestFnosBridgeConfigWired` | GET settings 含 `media_dirs`；PUT 保存；`run` 非法 mode → 400 `同步模式只能是增量或全库` |
| `TestSubscriptionsWired` | 列表/创建(201)/读取/暂停/删除/404；非法番号 422 |
| `TestExtensionDraftAndOwnedWired` | 已登录 `POST /api/extension/owned` 200；匿名 401 |
| `TestAppInventoryMarksOwnedFilms` | `library_films` → `LibrarySources.Catalog` 保序 + `_video_paths/_original_paths`；inventory `owned/film_id/backdrop/source_fanart` 标记；未拥有片 `owned=false` |
| `TestActiveSourcesReadsVendorCrawlerSelection` | 真实 `vendor/JavSP/config.yml` 的 `crawler.selection` → active sources 含 `jabusfix/javdbfix/fc2`；5s 缓存生效 |

## 6. 复跑方式

```sh
cd go
go test -count=1 ./...
go vet ./...
GOOS=linux CGO_ENABLED=0 go build ./...
go build -o javsp-go . && ./javsp-go -data-dir ./data -web-dir ../javsp_web/web -vendor-dir ../vendor/JavSP
```

## 附录 A：仍为 501 stub 的 151 条清单

```
POST /api/ai/chat
GET /api/ai/conversations
DELETE /api/ai/conversations/{conversation_id}
GET /api/ai/conversations/{conversation_id}
PATCH /api/ai/conversations/{conversation_id}
POST /api/ai/conversations/{conversation_id}/actions/{action_id}
POST /api/ai/conversations/{conversation_id}/stop
GET /api/ai/skills
PUT /api/ai/skills
POST /api/ai/skills/restore-defaults
DELETE /api/ai/skills/{name}
GET /api/ai/skills/{name}
POST /api/ai/test-search
GET /api/auto-scrape-schedules
POST /api/auto-scrape-schedules
DELETE /api/auto-scrape-schedules/{schedule_id}
PUT /api/auto-scrape-schedules/{schedule_id}
POST /api/auto-scrape-schedules/{schedule_id}/run
DELETE /api/auto-scrape-schedules/{schedule_id}/runs/{run_id}
GET /api/copy-crawlers
GET /api/crawler-config
DELETE /api/crawler-config/built-in/{name}
POST /api/crawler-config/built-in/{name}/restore
PUT /api/crawler-config/custom
DELETE /api/crawler-config/custom/{name}
GET /api/crawler-config/names
POST /api/crawler-config/test
GET /api/crawler-config/{name}
PUT /api/crawler-config/{name}/version
GET /api/crawlers
POST /api/discovery/javranking/refresh
GET /api/discovery/javranking/schedule
PUT /api/discovery/javranking/schedule
GET /api/discovery/plugins
POST /api/discovery/rankings/verification
DELETE /api/discovery/rankings/verification/{verification_id}
GET /api/discovery/rankings/verification/{verification_id}
GET /api/download-auto-scrape-runs
GET /api/downloaders
POST /api/downloaders
POST /api/downloaders/test
DELETE /api/downloaders/{downloader_id}
PUT /api/downloaders/{downloader_id}
POST /api/downloaders/{downloader_id}/test
GET /api/downloads
POST /api/downloads/auto-scrape/path-check
GET /api/downloads/settings
PUT /api/downloads/settings
DELETE /api/downloads/{downloader_id}/{torrent_hash}
GET /api/ffmpeg/settings
PUT /api/ffmpeg/settings
POST /api/ffmpeg/verify
GET /api/fnos-bridge/database/delete-preview
DELETE /api/fnos-bridge/database/record
GET /api/fnos-bridge/database/record
PATCH /api/fnos-bridge/database/record
GET /api/fnos-bridge/database/rows
GET /api/fnos-bridge/database/tables
POST /api/fnos-bridge/poster/refresh
GET /api/fnos-bridge/poster/status
POST /api/image-search/pause
POST /api/image-search/rebuild
POST /api/library/delete
POST /api/library/repair
GET /api/media-servers
POST /api/media-servers
POST /api/media-servers/libraries
DELETE /api/media-servers/{server_id}
PUT /api/media-servers/{server_id}
POST /api/media-servers/{server_id}/sync
GET /api/path-history
PUT /api/path-history
GET /api/path-mappings
PUT /api/path-mappings
GET /api/path/browse
GET /api/path/options
POST /api/path/select
POST /api/path/select-multi
GET /api/presets
POST /api/presets/network/flaresolverr-test
POST /api/presets/network/proxy-test
DELETE /api/presets/{preset_id}
PUT /api/presets/{preset_id}
GET /api/profile
PUT /api/profile
DELETE /api/profile/community
PUT /api/profile/community
GET /api/qbittorrent/settings
PUT /api/qbittorrent/settings
POST /api/qbittorrent/test
GET /api/sakura/market
POST /api/sakura/market/install/preflight
GET /api/sakura/plugins
POST /api/sakura/plugins/install/confirm
POST /api/sakura/plugins/install/preflight
GET /api/sakura/plugins/{plugin_id}
PUT /api/sakura/plugins/{plugin_id}
POST /api/scrape-status
POST /api/tasks
POST /api/tasks/plan
POST /api/tasks/retry-batch
DELETE /api/tasks/{task_id}/artwork/{kind}/{index}
PUT /api/tasks/{task_id}/artwork/{kind}/{index}
GET /api/tasks/{task_id}/backdrop
PUT /api/tasks/{task_id}/collection
POST /api/tasks/{task_id}/collection/recompute
PUT /api/tasks/{task_id}/copy
POST /api/tasks/{task_id}/copy/fetch
WEBSOCKET /api/tasks/{task_id}/cover/browser
GET /api/tasks/{task_id}/cover/candidates
GET /api/tasks/{task_id}/cover/candidates/{candidate_id}/thumbnail
GET /api/tasks/{task_id}/cover/edit
POST /api/tasks/{task_id}/cover/edit/crop
GET /api/tasks/{task_id}/cover/edit/fanart
GET /api/tasks/{task_id}/cover/edit/fanart/candidates
POST /api/tasks/{task_id}/cover/edit/fanart/crop
POST /api/tasks/{task_id}/cover/edit/fanart/deselect
GET /api/tasks/{task_id}/cover/edit/fanart/original
POST /api/tasks/{task_id}/cover/edit/fanart/restore
POST /api/tasks/{task_id}/cover/edit/fanart/rotate
POST /api/tasks/{task_id}/cover/edit/fanart/save
POST /api/tasks/{task_id}/cover/edit/fanart/select
GET /api/tasks/{task_id}/cover/edit/fanart/selected
GET /api/tasks/{task_id}/cover/edit/original
GET /api/tasks/{task_id}/cover/edit/prepared
POST /api/tasks/{task_id}/cover/edit/reset
POST /api/tasks/{task_id}/cover/edit/restore
POST /api/tasks/{task_id}/cover/edit/rotate
POST /api/tasks/{task_id}/cover/edit/save
GET /api/tasks/{task_id}/cover/google-candidates
POST /api/tasks/{task_id}/cover/google-search
POST /api/tasks/{task_id}/cover/google-select
POST /api/tasks/{task_id}/cover/search
POST /api/tasks/{task_id}/cover/select
POST /api/tasks/{task_id}/cover/upload
GET /api/tasks/{task_id}/cover/{index:int}
GET /api/tasks/{task_id}/fanart/{index:int}
POST /api/tasks/{task_id}/images/retry
PATCH /api/tasks/{task_id}/metadata
GET /api/tasks/{task_id}/playback
POST /api/tasks/{task_id}/playback/seek
GET /api/tasks/{task_id}/playback/sessions
GET /api/tasks/{task_id}/preview
POST /api/tasks/{task_id}/preview
GET /api/tasks/{task_id}/preview/status
POST /api/tasks/{task_id}/restore
POST /api/tasks/{task_id}/stills/generate
GET /api/update
POST /api/update/apply
POST /api/update/check
PUT /api/update/settings
```

（`WEBSOCKET /api/manual-browser/{session_id}/desktop` 已由 wire 以 `GET` 注册并指向 A4 `DesktopHandler`，因此不在上表。）