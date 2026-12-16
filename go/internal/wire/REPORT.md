# 阶段A·整合 A5（item 189）交付报告：main.go wiring + 契约收敛 + stub 补齐 + 组合验证

- 分支：`cruz0407/189-a5-integrate`（基线 `cruz0407/189-go-dev@7c0bc0c3`：A5 已合入 dev `0274f36b`、B2 `fc768483`、B1 `42c06fd2`（taskscan）、本轮再合 B3 `241fa362`（artwork + imagesearch））
- 只改：`go/main.go`、`go/internal/contracts/`（新增 `pyjson` 子包）、新增 `go/internal/wire/`、`go/go.mod`+`go/go.sum`（tidy）、`.gitattributes`（testdata 行尾修复）；第二轮 B2 wiring 另改：`go/internal/wire/{app,routes,discovery,app_test}.go`、新增 `go/internal/wire/serve.go`（真实监听 bug 修复，见 §3.6）、`go/main.go`（改调 `ServePlan`）、`go/internal/discovery/ranking.go`（新增 `RegisterProvider`/`Sources` seam + `provider_seam_test.go`）；第三轮 B1 wiring 只改 `go/internal/wire/{app,routes,adapters,app_test}.go`；第四轮 B3 wiring 改 `go/internal/wire/{app,app_test}.go` **+ 一个 A2 真 bug 修复**：`go/internal/tasks/queue.go`（`Manager.Enqueue` 深拷贝任务，见 §3.9）与新增 `go/internal/tasks/enqueue_copy_test.go`（未改 artwork / imagesearch / httpsrv / main.go / go.mod）；`httpsrv` / `tasks` 仅做 `contracts/pyjson` 的 **import/别名替换**（不改逻辑）；`httpsrv/library.go` 删除一行 `rawJSON` 类型声明（改为 `pyjson.RawJSON` 别名）；A1/A2/A3/A4 与 B1/B3 其余包内部一律未改。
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
| `Scheduler` | `tasks.NewScheduler()` + `AddDefaultJobs(...)` + `Add(fnos tick 5s)` + `Add(auto-scrape tick 10s)` | CookieCloud tick → `CookieCloudSync.SchedulerTick()`；subscription tick → `Subscriptions.Enqueue(dueOnly=true)`；**auto-scrape tick → `app.autoScrapeTick` → `taskscan.Service.AutoScrapeTick(ctx)`（B1：真正按 cron claim + `PrepareTasks` 建任务 + 入队，替代 A5 的"只列 schedules"）**；source-health tick → 见 §4 缺口（当前仅 `SkipDetails()`）；**javranking tick（周期 `tasks.JavrankingInterval`）→ `verif.JavRanking.Tick(time.Now())`（B2 第二轮接入）**；**updater tick（`tasks.UpdaterInterval`，InitialDelay 同）→ `app.updaterTick` → `taskscan.Service.UpdaterTick(ctx)`（B1 第三轮接入）**；fnos tick → `FnosScheduler.Tick(ctx)`（A3 `RunNow` 回调 = `fnos.RunOnce`） |
| `FnosScheduler` | `tasks.NewFnosScheduler(dataStore, app.runFnosNow)` | `runFnosNow` 以 goroutine 跑 A3 `fnos.RunOnce(settings, logFn, RunOptions{Mode, Paths})` 并等待 ctx |

### 3.4 A3 fnos 装配

| 项 | 说明 |
|---|---|
| 全局 | `fnos.SetDataDir(dataDir)`、`fnos.VendorDir = vendorDir`（`actress_alias.json` 路径） |
| `BridgeManager` | `fnos.NewManager()`：设置缓存/日志环/pending 队列 | 
| 入口 | `fnos.RunOnce`（`POST /api/fnos-bridge/run` 异步 + `FnosScheduler` tick）、`fnos.SaveSettings` / `Settings`（`GET/PUT /api/fnos-bridge/config`）、`Logs`（`GET /logs`） |
| 未接 | `fnos.RefreshPoster`（需整合层 film 解析：task_store/playback/path_map → A3 报告 §3.3 明确留给整合，本次未实现 → poster status/refresh 保留 501）；`fnos.RefreshSubtitles` 钩子未注入（`subtitles.py` 未移植）；`imaging` 派生/WebP 路径未挂 `/artwork`（A1 的 artwork 路由仍是 stub） |

### 3.5 B2（crawlerconfig + verif）装配（第二轮）

| 组件 | 构造 / 注入 | 说明 |
|---|---|---|
| `CrawlerConfig` | `crawlerconfig.New(crawlerconfig.Deps{DataDir, VendorDir, Data: app.Data, Guard: app.guard, ResetBreaker: func(name){ app.Health.ResetSource(name) }, PythonPath: opts.PythonPath, Scopes: app.Scopes, CookieStore: app.CookieStore, CookieSync: app.CookieSync, TaskStore: app.Tasks})` | 11 条路由：catalog/names/copy-crawlers、source 详情、版本切换、自定义爬虫增删、内置禁用/恢复、单源测试（`python -c` + 临时 YAML + 可选 task 记录）；`ResetBreaker` 让版本切换后该源熔断立即复位；`TestRunner` 未注入（走真实子进程） |
| `Verif` | `verif.New(verif.Deps{DataDir, Data: app.Data, Guard: app.guard, Scopes: app.Scopes, Backend: app.browserBackend, CookieStore: app.CookieStore, CookieSync: app.CookieSync, Rankings: app.Rankings})` | 13 条路由：验证中心（`verif.BrowserAdapter` 把 `ScopeManager` 适配成 A4 `discovery.VerificationBackend`，`Rankings` 同时作为 `Importer`）、javranking schedule/refresh、Sakura 410 下线；`MonthlyIndexFetch` 未注入（月度榜 disabled，同 B2 报告 §4.1）；`RefreshChart` 用默认 `Rankings.Get(source, period, true)` |
| `browserBackend` | `App.browserBackend`（`$JAVSP_MANUAL_BROWSER_URL` 存在则 `&sidecar.HTTPBrowserBackend{BaseURL}`，否则 nil） | 提为字段，供 `ScopeManager`/`ControlHandler`/`DesktopHandler`/`verif.BrowserAdapter` 共用；nil 时验证启动返回 409 `人工验证浏览器无法启动`、`MaybeAutoVerify` 保留普通挑战入口 |
| 路由挂载 | `wire.registerWiredRoutes` 末尾 `app.CrawlerConfig.RegisterRoutes(mux)`、`app.Verif.RegisterRoutes(mux)` | 两包的 `Deps.Guard` 直接用 `wire.App.guard`；`guard` 现在对**冻结路由表里查不到的 path 直接 403**（不再放行），避免路径漂移绕过鉴权 |
| discovery hook（修 A5 两处 bug） | `wire/discovery.go` | ① admin refresh 不再误调 1 参 `discovery.AutoVerificationPayload(chart)` → 改为 `verif.Attach` + `verif.MaybeAutoVerify`；② `discovery.SupersedeVerifications(chart, nil)` → 传 `app.Verif.Supersede`；③ 新增 challenge 分支：`SourceError.Code=="challenge"` 且 source 在 `RankingSourcePeriods` 时返回挑战 chart（`error_code/challenge` + 空 items + `is_complete:false`）并 `Attach`/（admin refresh）`MaybeAutoVerify`，其余 source error 仍 502；④ `/api/discovery` 聚合只在 challenge 时 `Attach`，**不**启动自动验证（Python `discover` 无 `_maybe_auto_verify`）；⑤ `/api/discovery/sources` 改读 `Rankings.Sources()`（含 `RegisterProvider` 注册的 provider 源） |
| javranking provider seam | `discovery.RankingCache.RegisterProvider(RankingProvider)` + `Sources()`（`provider_seam_test.go`） | 新增导出 seam：provider 源进入 `Sources()/SourcePeriods()/ChartURL()/Get()`，与 Python `RankingCache(providers=...)` 对齐；**provider 本体（`javranking.py` markdown/HTML 解析 ~690 行）仍未移植**，因此没有调用 `RegisterProvider`，`javranking_*` 榜单仍 422、`POST /api/discovery/javranking/refresh` 如实把 selection error 记进结果（见 §4.2/§4.3） |

### 3.6 真实监听修复：`wire.App.ServePlan`（第二轮发现的 A5 真 bug）

- 现象：`main.go` 原先把 `httpsrv.ListenerPlan` 交给 `httpsrv.Server.Serve(ctx, plan)`，而后者内部固定用 `Server.Handler()`（**httpsrv 自己的 mux**）监听——wire 挂在外层 mux 上的全部路由（A2/A3/A4 + B2）在真实二进制里根本收不到请求，admin 实测 `/api/crawler-config`、`/api/cookiecloud`、`/api/fnos-bridge/config` 全是 501 stub；A5 单测走 `httptest.NewServer(app.Handler)` 因此没暴露。
- 修复（只改 wire + main.go，不动 httpsrv）：新增 `go/internal/wire/serve.go`
  - `App.Serve(ctx)`：`httpsrv.PlanListeners()` → `ServePlan`；`App.Start` 委托 `Serve`。
  - `App.ServePlan(ctx, plan)`：按冻结计划绑定 plain / 单 TLS / 双监听（第二 TLS 端口），两个监听共用 `App.Handler`（同一 `SessionStore`），TLS 配置/错误文案（`HTTPS 证书或私钥无效：…`、`HTTP 无法监听 host:port：…`、`设置 JAVSP_WEB_TLS_PORT 时必须同时设置 …`）与 `httpsrv.Serve` 对齐，`30s` 优雅 Shutdown。
  - `main.go` 改调 `app.ServePlan(ctx, plan)`。
- 回归锁：`TestServePlanServesWiredRoutes` 起真实 loopback 监听，断言 10 条 wired 路由（含 crawler-config/copy-crawlers/javranking schedule/channel-health/cookiecloud/fnos-bridge/overview）不是 501 且无 `X-JavSP-Stub`、`/api/sakura/market` = 410、`/api/path/options` 仍 501+stub、匿名 `/api/crawler-config` = 401。

### 3.7 B1（taskscan）装配（第三轮）

| 组件 | 构造 / 注入 | 说明 |
|---|---|---|
| `TaskScan` | `taskscan.RegisterRoutes(outer, taskscan.Deps{DataDir, VendorDir, Version: opts.Version, ReleaseLabel: opts.ReleaseLabel, Data: app.Data, Tasks: app.Tasks, Manager: app.Manager, Guard: app.guard, ReservedIDs: app.reservedTaskIDs, ValidateConfig: app.validateConfigMap})` | 15 条路由（`POST /api/tasks`、`POST /api/tasks/plan`、`POST /api/tasks/retry-batch`、`POST /api/scrape-status`、auto-scrape schedules CRUD+run+run-delete、`GET /api/download-auto-scrape-runs`、`GET /api/update`、`POST /api/update/{check,apply}`、`PUT /api/update/settings`）；`Deps.Manager != nil` 时**自动** `Manager.RegisterHandler("scan", runScan)` / `("gap", runGapPlan)`；返回 `*Service` 存到 `App.TaskScan` |
| `Guard` | `app.guard` | 与其它 wire 路由同一冻结表鉴权包装（查不到表项 → 403）；`/api/scrape-status` 按冻结表为 **POST**（任务书写的 GET 与冻结表/Python 不一致，按冻结表实现；实测 GET 落到 404，不是 501） |
| `ReservedIDs`（可选钩子） | `app.reservedTaskIDs` ← `App.cancelling` map | `POST /api/tasks/{id}/cancel` 成功后 `markCancelling(id)`；`ReservedIDs` 返回 `cancelGraceWindow=5s` 内的 id（等价 `Manager` 的 SIGTERM 宽限，之后子进程已退出即可重试），补齐 `task_actions._reserved_ids` 的 `_cancelled_tasks` 窗口；运行中进程本身由 taskscan 的 queued/running 行查询覆盖 |
| `ValidateConfig`（可选钩子） | `app.validateConfigMap` → `httpsrv.ValidateConfigData` | 把 A1 的配置校验子集适配成 `func(map[string]any) error`（`map[string]any` → `httpsrv.OrderedMap`），使 `scrape-status`/`PrepareTasks` 取预设配置时按冻结中文文案校验 |
| `Media`（可选钩子） | **不注入** | taskscan 自己惰性打开 `data/media_index.db`，`App.Close` 调 `TaskScan.Close()` 释放；wire 目前不持有 `MediaIndex`，避免两个连接 |
| `App.Close` | 先 `Scheduler.Stop()`，再 `TaskScan.Close()`，最后按逆序执行 closers（`Manager.Close` / `TaskStore.Close`） | 释放 media_index.db 后再关任务库 |
| 任务列表装饰（B1 §6.5） | `wire/adapters.go: decorateTaskListed` | `/api/tasks?view=all|manual` 的 `task_type=="scan"|"gap"` 行按 `tasks._decorate_task` 清空 `title/cover_count/fanart_count/image_retry_available/restore_available`，`progress={}`、`log_entries=[]`（等价 `task_scans.decorate_scan`） |

### 3.8 B3（artwork + imagesearch）装配（第四轮）

| 组件 | 构造 / 注入 | 说明 |
|---|---|---|
| `ImageSearch` | `imagesearch.NewIndex(imagesearch.IndexDeps{DataDir, DB: app.Tasks.DB(), Tasks: app.Tasks})` → `App.ImageSearch` → **`httpsrv.Deps.ImageSearch = app.ImageSearch`**（构建 `httpsrv.Server` 之前赋值） | 读路径（`GET /api/image-search/status`、`POST /query`、`GET /images/{id}`）从 A5 的 503「图片索引正在启动」转为就绪语义（`state/ready/images/films/skipped/scanned_films/last_finished_at/detail/model`，`model=pixel-hash-v2`）；`New()` 末尾 `app.ImageSearch.Start()`（Python lifespan `index.start()`），`App.Close` 先 `Stop()` 再关任务库；索引文件 `data/image-search.sqlite3` |
| imagesearch 路由 | `app.ImageSearch.RegisterRoutes(outer, app.guard)` | `POST /api/image-search/rebuild`（202 + status）、`POST /api/image-search/pause`（严格 `paused:bool`，非 bool → 422 `请求参数无效：paused`）；两条均 admin（冻结表） |
| `Artwork` | `artwork.New(artwork.Deps{DataDir, Tasks: app.Tasks, DB: app.Tasks.DB(), Collection: collectionStore, Guard: app.guard, IsDocker: &dockerFlag, DisabledCrawlers: func() map[string]bool {…}})` → `App.Artwork`；`app.Artwork.RegisterRoutes(outer)` + `app.Artwork.StartPreviewRecovery()` | 51 条路由：cover/fanart/backdrop 图读、cover edit 8 条、fanart edit/candidates/select/save 10 条、google/cover 候选+缩略图+搜索+选择+上传 9 条、`/cover/browser`(WS，按 GET 注册)、artwork PUT/DELETE、images/retry、metadata、copy 2 条、preview 3 条、restore、stills/generate、collection 2 条、playback 3 条、ffmpeg 3 条、library delete/repair |
| `Collection` | 同一个 `*sqliteCollection` 实例同时赋给 `httpsrv.Deps.Collection` 与 `artwork.Deps.Collection` | `PUT /api/tasks/{id}/collection`、`POST .../collection/recompute` 走 wire 的 SQLite `film_collection` 存储（与 overview 同一份判定） |
| `IsDocker` | `&dockerFlag`（`JAVSP_WEB_DOCKER=1` 或 `/.dockerenv`） | `/api/ffmpeg/settings` 的能力文案与 httpsrv 同一判定 |
| `DisabledCrawlers` | `crawlerconfig.NewStore(dataDir, data).DisabledBuiltIns() ∪ crawlerconfig.RetiredCrawlers` | google 封面候选过滤等价 Python `get_disabled_built_in_crawlers() | RETIRED_CRAWLERS` |
| 可选协作者（按报告留 nil，Python 一致降级） | `Search`（封面爬虫桥）、`Copy`（movie_copy 桥）、`Translate`、`Playback`（媒体服务器）、`Media`（`media-*` 图片）、`CoverBrowser`（A4 桌面 WS） | `Search=nil` → 搜索后台任务按 Python 失败路径写 `google_cover_search_status=failed` + 固定中文错误，候选列表/缩略图/选择/上传仍可用；`Playback/Media=nil` → 飞牛兜底/`media-*` 走 404/400 中文错误；`CoverBrowser=nil` → `/cover/browser` 已注册但答 503（**不是** 501 stub） |

### 3.9 真 bug 修复：`Manager.Enqueue` 深拷贝任务（B1/B3 组合暴露的 fatal race）

- 现象：`go test -count=1 ./internal/wire` 约 1/6 概率 **fatal error: concurrent map read and map write**（栈：`taskscan.handleStartTask` → `taskscan.writeJSON` → `pyjson.Dump` 读任务 map，另一 goroutine 是 `tasks.(*Manager).Enqueue` 起的 worker 在写同一张 map）。生产上对应 `POST /api/tasks` / `POST /api/tasks/plan` 把刚入队的任务 map 直接序列化进 202 响应，而 Manager worker 同时在改它（status/started_at/progress/logs）——**整个进程会被打崩**，且 B3 之前的 wire 组合测试里没有真跑 Manager 的用例，所以前几轮没暴露。
- 根因：`taskscan.submitScanLocked`/`createGapPlanLocked`/`retryBatch`/`AutoScrapeTick` 都是「先 `Manager.Enqueue(task)`，再把同一个 task map 返回给 HTTP 层」；A2 `Manager` 没有约定所有权，worker 直接改这张 map。
- 修复（单点，2 行语义）：`internal/tasks/queue.go` 的 `Manager.Enqueue` 在入队前用既有 `tasks.DeepCopyValue` 深拷贝 `Task`（含嵌套 map/slice），worker 拥有副本，调用方保留自己的快照；`OnEnqueue` 也收到队列内那份副本。这样 `scan`/`gap`/`retry`/auto-scrape 所有调用点一次性修复，无需逐处改 taskscan。
- 回归锁：`internal/tasks/enqueue_copy_test.go::TestEnqueueCopiesTaskForWorkerOwnership`（handler 跑时改 status/progress/嵌套 map，调用方快照必须保持 queued 且不含 worker 键；持久化记录仍是 worker 的终态）；`internal/wire` 连续 8 次 `go test -count=1 ./internal/wire` 全绿（此前 6 次内必现崩溃），全量 `go test -count=1 ./...` 连续 3 次全绿。

## 4. stub 补齐结果

命中方式：`wire` 在外层 `http.ServeMux` 注册已实现路由 + `guard()`（按 `httpsrv.Routes()` 的冻结 `Auth` 级别做 user/admin/op/internal 校验，401/403 文案与 httpsrv stub 一致；查不到冻结路由 → 403），再把 `httpsrv` 完整 handler 作为 `"/"` 兜底，因此**未命中的路由仍返回原 501 + `X-JavSP-Stub: 1`**；`httpsrv` 内部一行未改。B2 两包自带 `RegisterRoutes`，以同一 `guard` 挂载。

### 4.1 已 wire 的 134 条（42 条 A2/A3/A4 + 24 条 B2 + 15 条 B1 + 2 条 imagesearch + 51 条 artwork；原 501 stub → 实现/410）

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
| `GET /api/crawler-config`、`GET /api/crawlers`、`GET /api/crawler-config/names`、`GET /api/copy-crawlers` | `crawlerconfig` `RegisterRoutes` | B2（user） |
| `GET /api/crawler-config/{name}`、`PUT /api/crawler-config/{name}/version`、`PUT /api/crawler-config/custom`、`DELETE /api/crawler-config/custom/{name}`、`DELETE /api/crawler-config/built-in/{name}`、`POST /api/crawler-config/built-in/{name}/restore`、`POST /api/crawler-config/test` | `crawlerconfig` `RegisterRoutes` | B2（admin） |
| `POST /api/discovery/rankings/verification`、`GET/DELETE /api/discovery/rankings/verification/{verification_id}` | `verif` `RegisterRoutes`（`BrowserAdapter` + A4 `VerificationRegistry`） | B2（admin） |
| `GET/PUT /api/discovery/javranking/schedule`、`POST /api/discovery/javranking/refresh` | `verif` `RegisterRoutes` + `JavRankingSync` | B2（admin/user） |
| `GET /api/sakura/market`、`POST /api/sakura/market/install/preflight`、`GET /api/sakura/plugins`、`POST /api/sakura/plugins/install/{confirm,preflight}`、`GET/PUT /api/sakura/plugins/{plugin_id}` | `verif` `RegisterRoutes` → **410 Gone** + `X-JavSP-Retired: sakura` | B2 下线 |
| `POST /api/tasks`、`POST /api/tasks/plan`、`POST /api/tasks/retry-batch`、`POST /api/scrape-status` | `taskscan` `RegisterRoutes`（`submitScan` / `createGapPlan` / `retryBatch` / `scrape_status.inspect`） | B1（user/op） |
| `GET/POST /api/auto-scrape-schedules`、`PUT/DELETE /api/auto-scrape-schedules/{schedule_id}`、`POST /api/auto-scrape-schedules/{schedule_id}/run`、`DELETE /api/auto-scrape-schedules/{schedule_id}/runs/{run_id}`、`GET /api/download-auto-scrape-runs` | `taskscan` `RegisterRoutes`（A2 `AutoScrapeScheduler` + `auto-scrape-history.json`） | B1（admin） |
| `GET /api/update`、`POST /api/update/check`、`POST /api/update/apply`、`PUT /api/update/settings` | `taskscan` `RegisterRoutes`（`updater` + `app_update`） | B1（user/admin） |
| `POST /api/image-search/rebuild`、`POST /api/image-search/pause` | `imagesearch.ImageIndex.RegisterRoutes`（`app.guard`） | B3（admin）；读路径 `status/query/images/{id}` 由 `httpsrv.Deps.ImageSearch` 提供 |
| `/api/tasks/{id}/` 封面/横图/背景图读 + cover edit 8 + fanart edit 10 + google/cover 候选·搜索·选择·上传 9 + `/cover/browser`(WS) + artwork PUT/DELETE + images/retry + metadata + copy 2 + preview 3 + restore + stills/generate + collection 2 + playback 3（共 46） | `artwork.Service.RegisterRoutes`（`app.guard`） | B3（user/op/ws） |
| `GET/PUT /api/ffmpeg/settings`、`POST /api/ffmpeg/verify`、`POST /api/library/delete`、`POST /api/library/repair` | `artwork.Service.RegisterRoutes` | B3（admin/user） |

计：231（冻结路由）= 38（A1 已实现）+ 134（wire 挂载：42 A2/A3/A4 + 24 B2 + 15 B1 + 2 imagesearch + 51 artwork）+ 59（仍 501 stub）。实现合计 172/231 ≈ 74.5%。

### 4.2 仍为 501 stub 的 59 条（按缺口归因，全部属 B4 可选族）

| 族 | 条数 | 缺口原因 |
|---|---:|---|
| `/api/downloaders*`、`/api/downloads*`、`/api/qbittorrent*` | 14 | 下载器/qBittorrent 管理（`qbittorrent.py` 等）未移植 |
| `/api/ai/chat`、`/api/ai/conversations*`、`/api/ai/skills*`、`/api/ai/test-search` | 13 | 对话/技能/工具调用循环（`ai.py`/`ai_router.py`/`ai_skills.py`）未移植 |
| `/api/fnos-bridge/database/*`、`poster/{status,refresh}` | 8 | A3 明确未包含 `database.py`/`database_delete.py` 管理端；`poster` 需整合层 film 解析（见 §3.4） |
| `/api/path/*`、`/api/path-history`、`/api/path-mappings` | 8 | `path_browse.py`/`path_history_api.py` 未移植（`path-mappings.json` 只做只读消费） |
| `/api/media-servers*` | 6 | 媒体服务器（Emby/Jellyfin）客户端未移植（同时使 `LibrarySources.MediaCatalog/Libraries` 为空、`artwork.Deps.{Playback,Media}` 为 nil） |
| `/api/presets`（GET/PUT/DELETE/network tests） | 5 | preset 仓储 + 代理/FlareSolverr 连通性测试未移植（读路径已由 taskscan/PrepareTasks 支持） |
| `/api/profile*` | 4 | 用户 profile/community session（`storage.py` profile）未移植 |
| `GET /api/discovery/plugins` | 1 | Sakura 插件诊断宿主已下线；B2 报告建议随后按 410 与 `/api/sakura/*` 一并处理 |
| 合计 | 59 | |

（按族聚合条数合计 59 = 14+13+8+8+6+5+4+1，与附录 A 逐条清单一致。B3 覆盖掉的 53 条已从本表移出：artwork 51 条（含 ffmpeg 3、library delete/repair 2）+ imagesearch rebuild/pause 2。）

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
13. **javranking 4 板 + 月度 provider 未移植**（B2 报告 §4.1 同缺口）：`discovery.RankingCache` 已导出 `RegisterProvider`/`Sources` seam 并有单测，但 `javranking.py` 的 markdown 表解析、封面/受赏 id/详情页解析与月度目录抓取本体未移植，wire 未注册任何 provider；因此 `GET /api/discovery/rankings?source=javranking_*` 仍 422，`/api/discovery/javranking/schedule` 可读写、`POST /refresh` 会如实记录 selection error，`MonthlyIndexFetch` 未注入（月度榜 disabled）。
14. **`/api/discovery/rankings` 的 challenge 语义改为 Python 对齐**（第二轮修正）：challenge 码不再 502，而是 200 + 挑战 chart（`error_code:"challenge"`、空 `items`、`is_complete:false`）+ `verification{available,source,period,host,url}`；admin+refresh 才触发 `MaybeAutoVerify`（耐心 UC 自动验证，浏览器/装配失败回落普通挑战入口）；新正常页经 `SupersedeVerifications(chart, verif.Supersede)` 取代等待中的验证。`/api/discovery` 聚合仅 `Attach` 不自动验证（Python 同）。`verification` 块内的 `auto_verification` 等字段由 A4 `VerificationRegistry.AutoVerificationPayload` 产生，键序随排序（§4.3#2 的既有偏差）。
15. **验证会话仍依赖 Python 浏览器桥**：`JAVSP_MANUAL_BROWSER_URL` 未设置时 `POST /api/discovery/rankings/verification` 返回 409 `人工验证浏览器无法启动`，`MaybeAutoVerify` 不启动（测试覆盖）；真实 UC 会话需 Python loopback bridge 提供 `/internal/browser/*`（同 §4.3#11）。
16. **`/api/crawler-config/test` 单源测试需 Python**：wire 已注入 `PythonPath`（flag/env）、`Scopes`、`CookieStore`/`CookieSync`、`TaskStore`；无 Python 解释器时该路由返回 200 + 错误字段（B2 语义），不是 501。
17. **`GET /api/discovery/plugins`** 仍 501（Sakura 宿主已下线；是否改 410 留给后续，B2 报告 §4.6 建议按 410 处理）。
18. **`/api/scrape-status` 只注册 POST**（冻结表 `httpsrv/routes_table.go` 与 Python `scrape_status_api.py` 均为 POST，任务书写 GET 有误）：实测 `GET /api/scrape-status` 落到 404（SPA/未注册），不是 501；若要同时支持 GET 需改冻结表（不在 B1 范围）。
19. **`Deps.Media` 未注入**：taskscan 自己惰性打开 `data/media_index.db`（`App.Close` 已调 `TaskScan.Close()` 释放），wire 不持有 `MediaIndex`；若后续 wire/A2 统一持有可改为注入共用。
20. **`ReservedIDs` 为时间窗近似**：wire 用 `cancelling` map + 5s 宽限（= `Manager` 的 SIGTERM 宽限）记录 API 取消的任务；A2 `Manager` 未导出进程/取消标记集合，故"进程仍在跑但状态已 cancelled"的窗口由该 5s 近似（与 Python `_cancelled_tasks` 在 worker 回收时 discard 的语义一致，只是按时间而非事件关闭）。运行中（queued/running）任务仍由 taskscan 的 tasks.db 行查询精确覆盖。
21. **updater tick 会在启用时联网**：`taskscan.UpdaterTick` 按 `check_enabled` + `check_interval_hours` 访问 Docker Hub / GitHub（`app_update` 自动更新同理，需 `auto_update`+活动任务为空）；默认设置 `check_enabled=true`，因此**生产启动后首个 tick 会做一次检查**（Python 行为一致）。测试与本次真机冒烟用 `-no-scheduler` 关闭。
22. **image-search 读路径已就绪，但历史 v1 索引需重建**：`data/image-search.sqlite3` 由 B3 `ImageIndex` 后台线程扫描（首轮 `ScanDelay` 2s，周期 300s）；`model=pixel-hash-v2`，旧 v1 索引需 `POST /api/image-search/rebuild`。空库首轮 1s 内可 `ready=true`（真机冒烟与 `TestImageSearchIndexReadyWired` 已测）。
23. **artwork 可选协作者全部留 nil（按 B3 报告 §4 的 Python 降级语义）**：`Search`（封面爬虫桥）、`Copy`/`Translate`（movie_copy 桥）、`Playback`/`Media`（媒体服务器，未移植）、`CoverBrowser`（A4 桌面 WS）。表现：封面搜索后台任务写 `google_cover_search_status=failed` + 固定中文错误（候选列表/缩略图/选择/上传可用）；`/playback` 走飞牛兜底、`media-*` 图片 404/400 中文错误；`/cover/browser` 已注册但答 503（不是 501）。
24. **`/api/library/delete`、`/api/library/repair` 已实现**（artwork 包）：请求体校验失败按 Python 422 `请求参数无效：…`；真实删除/修复会改 tasks.db + 文件（`TestArtworkServiceWired` 只做非 501/非 5xx 冒烟，真实语义由 artwork 包测试覆盖）。
25. **artwork 的 `StartPreviewRecovery()`** 在 `wire.New` 末尾启动（Python `server.py` 导入即调 `local_preview.start_recovery()`），中断的预览任务会在重启后恢复；测试目录无状态文件时为空转。
26. **`DecorateScan` 仅作用于列表**：`/api/tasks?view=all|manual` 的 scan/gap 行按 `tasks._decorate_task` 清空展示字段；单条 `/api/tasks/{id}` 与 overview 管线不装饰（与 Python `_film_detail` 一致）。
27. **A2 `Manager.Enqueue` 现为深拷贝语义**（§3.9）：调用方 `Enqueue(task)` 之后再改自己的 task map 不会影响执行中的 worker，worker 的终态也不会回写到调用方的 map（一律以 `tasks.db` 为准）。这是对 Python「共享 dict + `_lock`」的 Go 等价取舍，已加回归测试。

## 5. 组合验证输出

环境：`go1.22.12 windows/amd64`，`cd go`。

```
$ go test -count=1 ./...
?   	javsp-go	[no test files]
?   	javsp-go/internal/contracts	[no test files]
ok  	javsp-go/internal/artwork	12.275s
ok  	javsp-go/internal/contracts/pyjson	0.033s
ok  	javsp-go/internal/crawlerconfig	1.071s
ok  	javsp-go/internal/discovery	0.608s
ok  	javsp-go/internal/fnos	16.344s
ok  	javsp-go/internal/httpsrv	3.319s
ok  	javsp-go/internal/imagesearch	1.764s
ok  	javsp-go/internal/imaging	0.450s
ok  	javsp-go/internal/sidecar	1.423s
ok  	javsp-go/internal/tasks	6.071s
ok  	javsp-go/internal/taskscan	5.960s
ok  	javsp-go/internal/verif	0.367s
ok  	javsp-go/internal/wire	5.959s

$ go vet ./...
（无输出）

$ GOOS=linux CGO_ENABLED=0 go build ./...
（无输出，exit 0）

$ go build ./...
（无输出，exit 0）

$ go mod tidy
（go.mod / go.sum 无变化）

$ gofmt -l  <LF 归一后的内部副本>    # Windows core.autocrlf=true 会把 CRLF 检出当作未格式化
（无输出）

$ go test -count=1 ./internal/imaging -run TestWebPGolden -v
--- SKIP: TestWebPGoldenDigest (0.00s)   # 本机无 cgo/libwebp，阶段B CI 跑

# 稳定性复跑（§3.9 race 修复后）：go test -count=1 ./... 连续 3 次 0 FAIL；
# go test -count=1 ./internal/wire 连续 8 次全 ok（修复前 6 次内必现 fatal concurrent map read/write）
```

真实二进制冒烟（`main.go` 全链路 + B1/B2/B3 wiring，`-no-scheduler` 避免 updater 首次联网）：

```
$ go build -o javsp-go . && JAVSP_WEB_PORT=18109 ./javsp-go -data-dir /tmp/a5data6 -web-dir ../javsp_web/web -vendor-dir ../vendor/JavSP -no-scheduler
login=200
GET  /api/image-search/status   -> 200 {"state":"ready","ready":true,"images":0,"films":0,…,"model":{"id":"pixel-hash-v2",…}}
GET  /api/ffmpeg/settings       -> 200 {"mode":"auto","source":"default","env_mode":"","modes":[…],"effective":{…}}
POST /api/image-search/pause    -> 200 {"state":"paused","ready":true,…}
POST /api/image-search/rebuild  -> 202 {"state":"paused","ready":true,…}
GET  /api/tasks/nope/cover/0    -> 404 {"detail":"封面不存在"}
POST /api/library/delete        -> 422 {"detail":"请求参数无效：ids"}
GET  /api/downloaders           -> 501 {"detail":"该接口尚未在 Go 版本实现：GET /api/downloaders…"}
GET  /api/presets               -> 501 …   GET /api/path/options -> 501 …   GET /api/media-servers -> 501 …
data/ 新建 image-search.sqlite3（B3 索引）
```

（此前轮次的冒烟结论仍成立：`/api/crawler-config`、`/api/copy-crawlers`、`/api/channel-health`、`/api/cookiecloud`、`/api/fnos-bridge/config`、`/api/update`、`/api/auto-scrape-schedules`、`/api/scrape-status`(POST) 均 200，`/api/sakura/market` 410，`/api/tasks`(POST) 202 且 Manager 的 scan handler 真实执行。）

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
| `TestCrawlerConfigWired`（B2） | 真实 vendor 爬虫树：`GET /api/crawler-config` 与别名 `/api/crawlers` 同载荷且非空、`GET /api/crawler-config/avsox` 详情、内置禁用→恢复往返、缺失源中文详情、`/api/copy-crawlers` 含 `sources`、匿名 `POST /api/crawler-config/test` → 401 |
| `TestVerificationCenterAndJavrankingWired`（B2） | 未知/取消验证 id → 404 `人工验证请求不存在或已清理`；backend=nil 时 `POST verification` → 409 `人工验证浏览器无法启动`；非法 source/period → 422；javranking schedule GET 默认、PUT 非法 cron → 400 `Cron 表达式无效`、PUT 合法 → 200 且含 `next_run_at`；`POST /refresh` → 202 含 `refreshing` |
| `TestDiscoveryChallengeChartDegradesToVerification`（B2 修正） | 注入 challenge 抓取失败：admin `refresh=true` 的 `/api/discovery/rankings` → 200 且仍是 chart（`source/period/error_code=challenge`、空 `items`）+ `verification{available,source,period,host}`（不再 502、不再被 payload 替换）；非 challenge 源错 → 502 且带上游文案；`/api/discovery` 聚合 challenge → 200 + `ranking.verification` 且无 `auto_verification`（不自动验证） |
| `TestWiredAppServesCoreSurface`（更新） | 新增 B2 路由 200 非 stub（crawler-config/crawlers/names/copy-crawlers/javranking schedule）；Sakura 4 条 → 410 + `X-JavSP-Retired: sakura` 且无 `X-JavSP-Stub`；`/api/discovery/plugins` 仍 501 stub；匿名访问 crawler-config/javranking schedule → 401 |
| `TestServePlanServesWiredRoutes`（真实监听回归） | `ServePlan` 起 loopback 监听：10 条 wired 路由 200/410 且无 `X-JavSP-Stub`、stub 路由仍 501+stub、匿名 crawler-config 401、取消 ctx 后优雅退出 |
| `TestScrapeTriggerWiredAndRunsScanHandler`（B1，真实 Manager） | `DisableManager=false` 启动：`POST /api/tasks` → 202 + `scan` 任务；Manager 的 `scan` handler 在进程内跑完空目录 → `status=failed` + `error` 含 `扫描失败` |
| `TestScrapeStatusPlanRetryAutoScrapeAndUpdaterWired`（B1） | `POST /api/scrape-status` 200（`algorithm=smart-incremental-v1`、1 项），GET 非 200；空 path → 400 `请先选择要检查的路径`；`POST /api/tasks/plan` → 202 `plan/plan_id`；`POST /api/tasks/retry-batch` 缺记录 → `记录不存在`；auto-scrape 创建(含 `next_run_at`)/列表/删除 + 非法 cron 400；`GET /api/download-auto-scrape-runs` 200；`GET /api/update` 200（`channel=stable`）、`PUT /api/update/settings` 200 且持久化、非法 interval 422 |
| `TestReservedCancelledTaskBlocksRetry`（B1 钩子） | `markCancelling` 后 `reservedTaskIDs` 命中；`POST /api/tasks/retry-batch` 对 cancelled 任务返回 `任务正在停止，请等待进程退出` |
| `TestScanTaskListedDecorated`（B1 §6.5） | `/api/tasks?view=all` 的 scan 行 `title=""`、`progress={}`、`cover_count=0`、`restore_available=false`（`tasks._decorate_task` 等价） |
| `TestArtworkServiceWired`（B3） | 目录内影片的 `GET /api/tasks/F-1/{cover/0,fanart/0,backdrop}` → 404 中文详情（非 501、非 stub）；cover edit / fanart edit / preview status / playback / playback sessions / ffmpeg settings / metadata PATCH / library delete·repair 均非 501 且 <500；`/cover/browser` 注册但 503（非 501）；匿名 ffmpeg settings → 401、匿名 metadata → 401 |
| `TestImageSearchIndexReadyWired`（B3） | `App.ImageSearch` 已赋值并 `Start()`：轮询 `GET /api/image-search/status` 到 `ready=true` 且 `model.id=pixel-hash-v2`；`POST /query` 非图片 → 422（不再是 503 启动回落）、`text/plain` → 415；64-hex 未知 id → 404 `匹配图片已失效`、非法 id → 422 `图片 ID 无效`；`pause` 200 / 非 bool → 422 `请求参数无效：paused` / `rebuild` 202；匿名 pause/rebuild → 401 |
| `TestEnqueueCopiesTaskForWorkerOwnership`（tasks，§3.9） | `Manager.Enqueue` 后 handler 在 worker 里改 status/progress/嵌套 map 并持久化失败终态；调用方快照保持 `queued`、无 worker 键、嵌套 map 未变；存储记录为 `failed` |
| `TestRegisterProviderJoinsRankingReads`（discovery seam） | 注册 provider 后 `Sources()` 追加并去重、`SourcePeriods/ChartURL` 走 provider、`Get` 用 provider 抓取并入缓存、非法周期为 selection error、空结果 `未返回可识别`、provider 失败保留 `SourceError` |

## 6. 复跑方式

```sh
cd go
go test -count=1 ./...
go vet ./...
GOOS=linux CGO_ENABLED=0 go build ./...
go build -o javsp-go . && ./javsp-go -data-dir ./data -web-dir ../javsp_web/web -vendor-dir ../vendor/JavSP
```

## 附录 A：仍为 501 stub 的 59 条清单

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
GET /api/discovery/plugins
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
GET /api/fnos-bridge/database/delete-preview
DELETE /api/fnos-bridge/database/record
GET /api/fnos-bridge/database/record
PATCH /api/fnos-bridge/database/record
GET /api/fnos-bridge/database/rows
GET /api/fnos-bridge/database/tables
POST /api/fnos-bridge/poster/refresh
GET /api/fnos-bridge/poster/status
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
```

（`WEBSOCKET /api/manual-browser/{session_id}/desktop` 已由 wire 以 `GET` 注册并指向 A4 `DesktopHandler`，`WEBSOCKET /api/tasks/{task_id}/cover/browser` 已由 artwork 以 `GET` 注册（无 CoverBrowser 协作者时答 503），二者都不在上表；B1 15 条、B2 24 条、B3 53 条已实现/410 路由亦不在上表。）