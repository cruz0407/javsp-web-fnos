# 189 阶段B·B4c 报告：fnOS database/poster + presets + path（22 路由，全量 231 收尾）

- 分支：`cruz0407/189-b4c`（基线 `cruz0407/189-go-dev@b855e533`；B3 wiring 已在基线）
- 模型/工具：ali/deepseek-v4.1-flash-1214；Go 1.22.12 (windows/amd64)
- 新增（仅自己包 + 测试，**未改** `wire/`、`main.go`、`contracts/`、`go.mod`、他人包）：
  - `go/internal/fnosdb/`（8 路由：fnos database 6 + poster 2）
  - `go/internal/pathbrowse/`（8 路由：path 4 + path-history 2 + path-mappings 2）
  - `go/internal/presets/`（6 路由：presets CRUD 4 + network tests 2）
- 测试：**64 个 Go 测试**（fnosdb 35 / pathbrowse 13 / presets 16），`go test -count=1 ./...` 全仓绿；`gofmt -l` 空；`go vet` 0 告警；`GOOS=linux CGO_ENABLED=0 go build ./...` OK。

---

## 1. 交付路由（22 条，全部为原 501 stub 族）

| 方法 | 路径 | 冻结鉴权 | 处理器 | 对应 Python |
|---|---|---|---|---|
| GET | `/api/fnos-bridge/database/tables` | admin | `fnosdb.Service.handleTables` → `fnosdb.ListTables` | `fnos_bridge/database.list_tables` |
| GET | `/api/fnos-bridge/database/rows` | admin | `handleRows` → `browse` | `database.browse` |
| GET | `/api/fnos-bridge/database/record` | admin | `handleRecord` → `Record` | `database.record` |
| PATCH | `/api/fnos-bridge/database/record` | admin | `handleSave` → `Update` | `database.update` + `manager.edit_database` |
| GET | `/api/fnos-bridge/database/delete-preview` | admin | `handleDeletePreview` → `DeletePreview` | `database_delete.preview` |
| DELETE | `/api/fnos-bridge/database/record` | admin | `handleDelete` → `DeleteRecord` | `database_delete.delete` |
| GET | `/api/fnos-bridge/poster/status` | user | `handlePosterStatus` → `ResolveFilm` + `InspectPoster` | `refresh.inspect` |
| POST | `/api/fnos-bridge/poster/refresh` | op | `handlePosterRefresh` → `ResolveFilm` + `RefreshPoster` | `refresh.refresh` |
| GET | `/api/path/browse` | user | `pathbrowse.Service.handleBrowse` → `BrowseDirectory` | `path_browse.browse_directory` |
| GET | `/api/path/options` | user | `handleOptions` → `Options` | `server.path_options` |
| POST | `/api/path/select` | user | `handleSelect` | `server.select_path` |
| POST | `/api/path/select-multi` | user | `handleSelectMulti` | `server.select_multi_paths` |
| GET | `/api/path-history` | user | `handleGetHistory` → `LoadHistory` | `path_history_api.get_path_history` |
| PUT | `/api/path-history` | user | `handlePutHistory` → `RecordPath` | `path_history_api.put_path_history` |
| GET | `/api/path-mappings` | admin | `handleGetMappings` → `ListPathMappings` | `storage.list_path_mappings` |
| PUT | `/api/path-mappings` | admin | `handlePutMappings` → `SavePathMappings` | `storage.save_path_mappings` |
| GET | `/api/presets` | user | `presets.Service.handleList` → `publicPreset`/`operatorPreset` | `server.presets` |
| POST | `/api/presets` | admin | `handleCreate` → `preparePreset` + `SavePreset` | `server.create_preset`（原 httpsrv 501 桩被替换） |
| PUT | `/api/presets/{preset_id}` | admin | `handleUpdate` | `server.update_preset` |
| DELETE | `/api/presets/{preset_id}` | admin | `handleDelete` → `DeletePreset` | `server.remove_preset` |
| POST | `/api/presets/network/proxy-test` | admin | `handleProxyTest` → `proxyConnectivityTest` | `server.test_preset_proxy_connectivity` |
| POST | `/api/presets/network/flaresolverr-test` | admin | `handleFlareSolverrTest` → `browserServiceTest` | `flaresolverr_api.test_browser_service` |

计：原 REPORT §4.2 的 59 条 501 stub 中的 **21 条**（fnos db 8 + path 8 + presets 5）全部落地；另加 `POST /api/presets`（原 httpsrv 带 `X-JavSP-Stub` 的 501 桩）→ **22 条**。
`POST /api/presets/convert` 仍由 httpsrv 实现，本包**不注册**（有测试锁定）。

## 2. 包结构与对齐要点

### 2.1 `go/internal/fnosdb`（对齐 `fnos_bridge/database.py`、`database_delete.py`、`refresh.py inspect` + film 解析）

| 文件 | 内容 |
|---|---|
| `database.go` | `Quote`/`openDB`(mode=ro|rw、`trusted_schema=OFF`、读路径 `query_only=ON` + 3s 截止、busy_timeout 3000)、`tablesFor`/`columnsFor`(PRAGMA table_xinfo，hidden 过滤，`editable` 需 table∈EDITABLE∧有 guid∧字段可编辑∧非 pk∧非 hidden)、`ListTables`、`visible`（`[BLOB · N 字节]`/1000 或 100000 字符截断+`…`/`nan|inf|-inf`）、`revisionFor`（sha256(`json.dumps([path, st_dev, st_ino, table, values], ensure_ascii=True, sort_keys=True)`)，**自写 ensure_ascii 编码器** `jsonascii.go`）、`browse`（非 BLOB 列子串搜索（`instr(lower(CAST(x AS TEXT)),lower(?))`，preferred=title/name/path/guid，最多 24 列）、稳定排序、limit/offset、`editable/deletable/readonly_reason`）、`getRow`、`recordPayload`（BLOB/>100000 字符的列不再声明可编辑）、`Record`、`validatedChanges`（1–16 字段、`字段不允许修改：x`、`x 不允许设置为 NULL。`、`runtime 必须为 0–100000 的整数。`（JSON 整数字面量严格）+ `x 必须是长度不超过 100000 的文本。`）、`backupDatabase`（`VACUUM INTO` → `data/fnos_database_backups/trimmedia-<YYYYmmdd-HHMMSS>-<hex12>.bak`，30s 预算）、`Update`（BEGIN IMMEDIATE → 复核 revision(409 `记录或数据库已发生变化。…`) → 校验 → 无变更直接返回 `backup:null` → **先备份**（失败 503 `备份失败，已停止保存：…`）→ UPDATE + `update_time=now_ms` → 回读 → commit） |
| `database_delete.go` | `deletionPlanFor`（LINKS 已知关联表 + 其行 revision 指纹、`*_guid`/`parent_id|item_id|person_id` 引用计数、`PRAGMA foreign_key_list` 指向目标表/指向关联表的级联阻断、删除触发器 `DELETE ON` 阻断、`sqlite_master` 结构快照 → `sha256(json.dumps([row_rev, fingerprints, schema], ensure_ascii=True))`）、`DeletePreview`、`DeleteRecord`（`PRAGMA foreign_keys=ON` + BEGIN IMMEDIATE + 3s 结构扫描 → revision 409 → blocked 409 `无法删除：…` → 备份（失败 503 `备份失败，未删除任何记录：…`）→ 逐关联表 DELETE + rowcount 校验 → 目标 DELETE + `total_changes()` 校验 → commit） |
| `poster.go` | `ResolveFilm`（`tasks.TaskStore.Record` → `CatalogDetail` 回退；`media-` 前缀 → 404 `媒体库影片不存在或已取消绑定。`）、`folderFor`、`findLocalImage`/`sourcePoster`、`posterConnection`、`playablePaths`（`playback._playable_paths` 逐行移植：organized_files → save_dir 过滤 → 目录集合，`fnos.ToHostPath` + posix normpath）、`findGUID`（`playback._find_guid`：paths IN 查询 + dvdid 正则/标题归一匹配，路径区间 `path >= prefix AND path < prefix[:-1]+'0'`）、`matchFilm`（path→folder→GUID 三级，多匹配 409 `飞牛影视找到多个匹配条目，无法确定要强刷哪一部。`，未找到 404 `未在飞牛影视中找到对应影片，请检查路径映射及扫描状态。`）、`InspectPoster`、`RefreshPoster`（→ **A3 `fnos.RefreshPoster`**）、`cacheDirs`/`cacheBoundary`（`JAVSP_FNOS_TRIM_CACHE_DIR` + `fnos.DefaultCacheDirs`） |
| `routes.go` | `Deps`/`Service`/`RegisterRoutes`/`Routes`；`editDatabase`（互斥 + `Syncing` 钩子 409 `正在同步中，请等待同步完成后保存。` + 日志）、FastAPI 风格 422 `请求参数无效：<field>`、`httpError` 直出、审计日志 `[INFO] 编辑 … · 操作者 … · 备份 …` / `[INFO] 删除数据库记录 … · 清理关联 N 条 · 备份 …` |
| `posixpath.go` / `jsonascii.go` / `statinfo_{unix,windows}.go` | POSIX normpath/dirname/split/splitext；CPython `json.dumps(ensure_ascii=True)` 兼容编码器（含代理对、控制字符、默认 `", "`/`": "` 分隔符、`float.__repr__` 走 `pyjson.FormatFloat`）；`st_dev/st_ino`（unix `syscall.Stat_t`；windows `GetFileInformationByHandle` 卷序列+文件索引） |

复用 A3 导出 API：`fnos.LoadSettings`/`BridgeManager`、`fnos.OpenTrimDB`/`TrimDB.{HasColumn,ToHostPath,FindDirectoryItem,ItemsForDirectory,QueryMaps,Close}`、`fnos.PinEntryFor`/`PinPattern`/`PinRelative`/`TargetPath`/`FilmLock`、`fnos.RefreshPoster`/`RefreshMatch`/`RefreshError`、`fnos.VideoExtensions`、`fnos.CacheEnv`/`DefaultCacheDirs`/`MANUAL_MARKER`、`imaging.EncodeWebP`（经 `fnos.RefreshPoster` 间接）。

### 2.2 `go/internal/pathbrowse`（对齐 `path_browse.py`、`path_history.py`、`path_history_api.py`、`server.path_options/_select_native_paths`、`storage.*path_mappings`）

- **目录浏览安全**：`resolveWithin` 每次 `Abs→EvalSymlinks` 后必须仍在 browse root 内（越界/符号链接逃逸 → 400 `路径超出可浏览范围`；`/nope` → `目录不存在或不可访问`；文件路径 → 同上；子项逐个复验，逃逸子项**跳过不列出**）。
- `isScraped`：`fnos.NFOForVideo` + 2MiB/DTD-ENTITY 拒绝 + `fnos.ParseNFO` Num/Title → `tasks.Identity`，与 `scrape_status.is_scraped` 同义（身份冲突才算未刮削）；`directoryScrapeSummary` 只统计直属视频。
- 排序 `(not is_dir, name.casefold())`；目录项 `size:0` + `scraped/unscraped`，文件项无 `unscraped`（键集与 Python 一致）；`parent` 在 root 为 `null`，直接子目录为 `"/"`。
- `path/options` 非容器返回 `[]`；容器内只列首层；`path/select`/`select-multi`：容器 → 400 `容器环境请使用网页内的路径浏览器`；并发选择窗口 → 409 `已有文件选择窗口打开，请先完成选择`；`kind` 非法 → 422。
- `path-history`：`data/path-history.json`，按账号隔离、`recent` 去重保序限 5、`updated_at` 毫秒、损坏文件降级为空、`ALLOWED_KEYS={scrape,schedule,preset-output}`、`缺少用户名/不支持的路径用途：x/路径不能为空/路径过长`；落盘走 A2 `DataStore` 单写者 + POSIX `0600`。
- `path-mappings`：读 `data/path-mappings.json`（支持 `{"mappings":[…]}` 或裸数组，丢弃缺项，缺 `id` 生成 `token_hex(8)`），写 `{"mappings":[{id:hex12, source_path, target_path}]}`（ensure_ascii=False indent=2）。

### 2.3 `go/internal/presets`（对齐 `storage` preset 仓储 + `server.py` preset 端点 + `config_validation` + `site_health` 无关族）

| 文件 | 内容 |
|---|---|
| `storage.go` | 种子（`data/config.yml` ← vendor 默认；`data/presets.json` ← 默认预设 `{id:"default",name:"默认配置",mode:"form",content,form,created_at,updated_at}`）、`ListPresets`（**倒序**）、`GetPreset`/`SavePreset`（同 id 删除后追加）/`DeletePreset`（`default` 受保护）、`BaseConfig`（vendor 默认 ⊕ data/config.yml，`httpsrv.MergeConfig`）、`ConfigContent` |
| `selection.go` | `effectiveCrawlerSelection`（= `storage.effective_crawler_selection`）：retired 名替换、同名版本决策（`crawlerconfig` 的 `BuiltInPaths`/`CustomPaths`/`DisabledBuiltIns`/`EnsureSameNameDecisions`/`SameNameChoices`/`SourceChoiceMap`/`ResolveSource`/`CrawlerSite` + `RetiredCrawlers`）、`migrateSelection`（vendor `crawler_sources.py` 逐行移植：不可用跳过、同站点保留先出现者）、`migrationWarnings`、warnings 去重保序 |
| `prepare.go` | `preparePreset`（YAML 模式 `YAML 预设不能为空`/`配置文件最外层应按“配置项: 内容”填写…`/`YAML 格式错误（第 x 行，第 y 列）…`；表单模式 `normalizeForm` = `_normalize_form`：分节 YAML/文本校验、`_drop_empty_strings`、`_coerce_like`、`media_types` 裁剪 `crawler.selection`）+ `validateMergedConfig`（httpsrv 校验 + 本包补齐 copywriting 规则） |
| `public.go` | `publicPreset`（=`_public_preset`：`task_concurrency` 1..32 钳制、`form`/`content` 的 crawler 过滤、`form_text`（每节 YAML）、`form_values`、`crawler_warnings`、`copy_crawler_details`/`copy_crawler_all_unavailable` 经 `crawlerconfig.DescribeCopySources`，键序与 Python dict 一致）、`operatorPreset`（=`_operator_preset` 白名单字段 + 掩码 + `redacted:true`）、`redactConfig`/`redactURL`/`redactedYAML`（`********`、URL userinfo/敏感 query 掩码、继承敏感键、list 递归、bool/null/"" 不掩码） |
| `proxy.go` | `proxyConnectivityTest`（`route/proxy_configured/reachable/ip/country` + 日本受限爬虫（mgstage/prestige/fc2/fanza 固定顺序）+ `japan_required/japan_compatible/clash_mihomo_hint` + 三种 `preflight_message` 固定中文文案；`_proxy_test_timeout` 时长钳制 2–10s；`proxy_server` 的 `""/null/~` 归一；scheme/host 校验 400 文案；`crawler_selection` 为空时回落预设 `form_values.crawler.selection`；`trust_env=False`；socks5/socks5h 走 `golang.org/x/net/proxy`（已在 go.mod 直接依赖）） |
| `flaresolverr.go` | `browserServiceTest`（`sidecar.FlareSolverrServiceURL` + 5s、禁 redirect、禁 env 代理的 GET `endpoint[:-3] + "/"`；`ok/version`（截断 80）；`目标服务未返回 FlareSolverr 就绪状态，请检查服务地址`、`FlareSolverr 服务 HTTP <code>，请检查地址和容器状态`（**不回显响应体**）、`FlareSolverr 连接失败、超时或响应无效；请检查配套容器、地址与 Docker 网络`） |
| `yamlutil.go` | `parseYAML`（**先 `normalizeYAMLLists`** 再交 httpsrv）、`mergeConfig`、`dumpYAML`、`numbersToNative`（请求体 `pyjson.Number` → int64/float64）、`pyStr`/`truthy`/`dedupeStrings` |

## 3. 测试与 parity 证据（64 个）

`go test -count=1 ./internal/fnosdb ./internal/pathbrowse ./internal/presets` 全绿；`go test -count=1 ./...` 全仓绿（16 包）。

### fnosdb（35）
- **database**（对齐 `tests/test_fnos_database.py` 11 例全覆盖）：真实 schema/搜索/分页/排序、admin+401/403、备份必须且保留其它字段（备份内是修改前值 + 审计日志）、过期 revision 409 + **换库路径 409**、6 类非法字段原子拒绝（无 .bak 残留）、重复 guid 409 / 只读表 `readonly_reason`、带引号表名+`%_` 字面搜索+BLOB 占位、`syncing` 409 + 备份失败 503 不落库、缺库不创建文件 + 无变更不备份、**WAL 快照备份**、超长/BLOB 列不可编辑；追加 `TestTimestampAndUpdateTimeMaintained`。
- **database_delete**（对齐 `tests/test_fnos_database_delete.py` 8 例全覆盖）：只删目标+已知关联（媒体文件与备份保留）、删演员保留影片、关联/行变更 409、未知引用（`watch_state`）与子项阻断、声明外键到未知列与删除触发器阻断、备份失败/syncing/权限、`PRAGMA foreign_keys=ON` 下关联表清理后 `foreign_key_check` 干净、只读表/重复 guid 拒绝；追加 `TestDeletePayloadShapeValidation`（400 `删除请求格式不正确。`/`编辑请求格式不正确。`）。
- **poster**（对齐 `tests/test_fnos_poster_force_refresh.py` API 断言 + `refresh.inspect`）：status/refresh 全链路（`poster.rel/version/bytes`、`pin`、`reverted`、`cache`、`can_refresh`）、连续强刷版本递增 + 旧版本清理、外部海报 409 `外部/手动海报`、已挂载缓存目录定向清理（`mounted/supported/invalidated/files`）、缺库 503 `数据库不存在`、编码失败库不变、鉴权（401/403/op 可强刷/user 只读）、`task_id` 缺失 400/422、未知影片 404、`media-` 404、`CatalogDetail` 回退、多匹配 409、未匹配 404、缺本地海报（status 仍 200、refresh 400）、`inspect` **只读**（不创建 pin 注册表/同步状态）、路由表冻结校验（8 条 method+path+auth 与 `httpsrv.Routes()` 一致）。
- `TestSubtitlesHookSeamRemainsUnwiredWithoutSubtitles`：`SubtitlesHook` 未注入 → A3 `fnos.RefreshSubtitles` 保持 nil（诚实缺口）；注入则绑定并透传调用。

### pathbrowse（13）
对齐 `tests/test_path_browse.py`（6 例全覆盖：目录优先+视频元数据、进入目录+parent、越界拒绝、缺目录、文件路径、`scraped/unscraped` 混合目录、mtime 近实时）+ `tests/test_path_history.py`（6 例全覆盖：记录/读取、POSIX 0600（Windows SKIP）、去重保序、5 条上限、账号隔离、非法键、损坏文件降级）+ `tests/test_path_history_api.py`（5 例全覆盖：401、`histories`、PUT 返回并落盘、非法键 400、账号隔离）+ path-mappings 读写/权限/字段校验/空集、容器选择器 400、无 NativePicker 的 500 诚实缺口、路由表冻结校验（8 条）。

### presets（16）
- 对齐 `tests/test_config_access.py` 的 preset 切片：**operator 列表脱敏但可用**（表单/ YAML 预设 secret 掩码，`http://********@proxy.local:8080`、`api_key=********`、`cookies.javdb=********`，继承全局 `socks5://********@…`）、admin 保留明文且无 `redacted` 键、legacy 预设迁移顺序（`jav321→jav321fix` 等 5 项）且**不改写已存 YAML**、禁用源在 legacy 预设里被过滤并给出 `javbus/jabusfix` 警告、translation engine 链迁移（google/off/mymemory）、operator 不可写/匿名 401。
- 追加：create/update/delete 全链路（id=10 hex、`created_at` 保留、`updated_at` 刷新、`预设不存在` 404、`默认预设不能删除，或预设不存在` 400、删后不再可删）、校验文案（`配置校验失败: 配置：翻译影片简介前请先启用抓取 DMM/FANZA 日文简介`、YAML 空/列表/语法错误、7 类 422）、表单归一（YAML 分节、空串丢弃、`_coerce_like` 数值、`media_types` 裁剪 `crawler.selection`）、脱敏函数单测、proxy-test 四种分支（直连 JP / 代理 US / 不可达 / 无受限爬虫 → `japan_compatible:null` + 三种 preflight 文案 + Clash hint）、预设回落选择、非法代理/`null|~|""` 归一、`_proxy_test_timeout` 9 组表、flaresolverr-test 全分支（就绪、80 截断、未就绪、HTTP 500 不回显 body、连接失败、非法地址、admin-only）、路由表冻结校验（6 条，且不含 `/api/presets/convert`）。

## 4. 协调者需要做的接线

```go
// wire/routes.go（在我的包之前挂载，早于 httpsrv 的 "/" 回退）
a.FnosDB = fnosdb.RegisterRoutes(outer, fnosdb.Deps{
    DataDir:     opts.DataDir,
    Manager:     app.Fnos,                                    // A3 BridgeManager（设置缓存 + 日志环）
    Syncing:     func() bool { app.fnosMu.Lock(); defer app.fnosMu.Unlock(); return app.fnosRunning },
    Guard:       app.guard,
    Tasks:       app.Tasks,                                   // *tasks.TaskStore 满足 TaskRepository
    CurrentUser: func(r *http.Request) (fnosdb.User, bool) { u, err := app.Server.CurrentUser(r); … },
    // SubtitlesHook: 留 nil（subtitles.py 未移植，见 §5.3）
})
a.PathBrowse = pathbrowse.RegisterRoutes(outer, pathbrowse.Deps{
    DataDir: opts.DataDir, Guard: app.guard, Docker: &dockerFlag,
    CurrentUser: func(r *http.Request) (pathbrowse.User, bool) { … },
    // BrowseRoot 留空 = "/"（CONTAINER_BROWSE_ROOT）
    // NativePicker 留 nil → 非容器 500 诚实缺口
})
a.Presets = presets.RegisterRoutes(outer, presets.Deps{
    DataDir: opts.DataDir, VendorDir: opts.VendorDir, Guard: app.guard,
    CurrentUser: func(r *http.Request) (presets.User, bool) { … },
    ResetBreaker: func(name string) { app.Health.ResetSource(name) },
})
```
- 三个包的 `Guard` 都用 `app.guard`（按冻结表鉴权）；本包**已用测试锁定** 22 条 method+path+auth 与 `httpsrv.Routes()` 一致，因此 `guard` 的冻结表查表不会被 403。
- `CurrentUser` 只影响「非 admin 的 preset 脱敏」「path-history 账号隔离」「数据库编辑日志里的操作者」。**未注入时**：presets 按 admin 处理、path-history 用户名为空（读 `{}`、写 400 `缺少用户名`）、数据库日志操作者为空。生产必须注入。
- `Deps.Syncing` 未注入时视为未同步（不会出现 Python 的 409 保护）；建议接 `app.fnosRunning`（`wire/app.go` 已有 `fnosMu`/`fnosRunning`）。
- `Deps.Docker` 未注入时按 `/.dockerenv` 或 `JAVSP_WEB_DOCKER=1` 自判（与 httpsrv/artwork 同规则）。
- 无需新增 go.mod 依赖（用到既有 `modernc.org/sqlite`、`golang.org/x/net/proxy`、`gopkg.in/yaml.v3` 未用）。

## 5. 已知偏差 / 诚实缺口

1. **`POST /api/presets` 覆盖 httpsrv 的 501 桩**：协调者把 `presets.RegisterRoutes` 挂在 httpsrv 的 `"/"` 回退**之前**（wire 现有顺序即如此）；此后 `httpsrv.CreatePresetHandler` 对该路径不再可达（保留不动，属 A1 文件，未改）。
2. **`yaml.safe_dump` 字节级偏差**：`form_text` / YAML 预设迁移后的 `content` 用 `httpsrv.DumpYAML`（序列项缩进 2 空格；PyYAML 为 `key:\n- item`、条目续行 2 空格），与 Python 输出**仅空白差异**；`form_values` 等数据字段不受影响。另：`httpsrv.ParseYAML` 不接受 PyYAML 式未缩进序列（`key:\n- item`），本包用 `normalizeYAMLLists` 预归一后再解析（含条目续行），否则「Python 端写出的 YAML 预设」在 Go 端会 400 —— **建议 A1 在 httpsrv.ParseYAML 内修复**（当前只在 presets 包内兜底；httpsrv 自己的 `/api/presets/convert`、`/api/config` 仍不接受该写法）。
3. **`RefreshSubtitles` 钩子未注入**：`subtitles.py` 未移植。本包提供 `fnosdb.Deps.SubtitlesHook`（注入即绑定 A3 `fnos.RefreshSubtitles`，有测试），生产留 nil → `RunOnce` 跳过字幕阶段；fnosdb 的 8 条路由与字幕无关。
4. **`/api/path/select`、`/api/path/select-multi` 无原生文件选择窗口**：Python 用 tkinter；Go 服务默认 `NativePicker=nil` → 500 `无法打开系统选择窗口: 当前 Go 服务未提供系统文件选择窗口，请使用网页内路径浏览器`（容器内仍是 400 `容器环境请使用网页内的路径浏览器`，与 Python 一致）。协调者如需该能力可注入 `Deps.NativePicker`。
5. **媒体服务器影片（`media-*`）**：`ResolveFilm` 恒回 404 `媒体库影片不存在或已取消绑定。`（媒体目录未移植，Python 在有目录时会回 400 `媒体服务器影片没有本地海报文件…`）。
6. **poster 强刷依赖 cgo libwebp**（继承 A3）：`fnos.RefreshPoster` → `imaging.EncodeWebP`；`CGO_ENABLED=0` 构建返回 `ErrWebPUnavailable`（本包映射为 503 `飞牛封面强刷失败：…`）。本机（Windows/无 cgo）用 `imaging.EncodeWebP` 注入假编码器跑通全链路；真实 WebP 字节由 A3 的 `TestWebPGoldenDigest` 在 Linux CI 校验。**发布二进制必须 `CGO_ENABLED=1` + libwebp-dev**。
7. **`revision` 指纹跨实现不可比**：`revision_for` 含 `st_dev/st_ino`；Linux 上与 Python 同源（`syscall.Stat_t`），Windows 用「卷序列 + 文件索引」（CPython 用「驱动器号 + 文件索引」）。同一进程族内自洽（409 语义一致）；若客户端缓存了 Python 版返回的 revision 再 POST 给 Go，会得到 409（合理，需重读）。
8. **SQLite 读超时机制不同**：Python 用 `set_progress_handler` 3s 截止；Go 用 3s `context` 截止（长查询会以 503 `数据库读取或写入失败（可能正在占用或查询超时），请刷新重试：context deadline exceeded` 中止）。备份用 `VACUUM INTO`（Python 用 `sqlite3.backup(pages=256, progress=30s)`）：语义一致（WAL 感知的一致快照、写连接持 `BEGIN IMMEDIATE` 时由独立读连接生成，有测试锁定备份内是修改前值）。
9. **`VACUUM INTO` 备份连接**：不设 `query_only=ON`（否则被 SQLite 拒绝），因此该连接理论上可写；只用于随后的 `VACUUM INTO <目标>`，不执行任何写语句。
10. **socks5/socks5h 代理测试**：`golang.org/x/net/proxy` 的 SOCKS5 一律由代理端解析主机名（等价 `socks5h`）；Python `requests` 的 `socks5://` 为本地解析。仅影响「代理测试出口地区」这类域名解析位置，HTTP(S) 代理路径完全一致（`http.ProxyURL`，且 `trust_env=False`）。
11. **`copy_crawler_details` 键序**：`crawlerconfig.DescribeCopySources` 的 `copyDescription` 结构体把 `short_sha256` 排在 `conflict` 之前（Python 为 `conflict` → `short_sha256`）。属 B2 包既有偏差，本包未改；presets 响应无 ETag 契约，仅键序差异。
12. **`httpsrv.ValidateConfigData` 缺 copywriting 规则**：Python `Cfg.validate_copywriting` 的「翻译影片简介前请先启用抓取 DMM/FANZA 日文简介」在 A1 校验器里没有；本包 `validateMergedConfig` 以同一文案补齐（`配置校验失败: 配置：…`）。**建议 A1 补齐后本包可直接删掉这 12 行**。
13. **`path-history` 落盘权限**：经 A2 `DataStore`（单写者 + fsync + 临时文件 + rename）后追加 `chmod 0600`（POSIX）；Windows 无 POSIX 位（Python 自身测试同样 SKIP）。
14. **`path/options` 返回的 `path` 前缀**：Python 用 `item.as_posix()`（容器内即 `/…`）；Go 用 `filepath.ToSlash(abs)`，容器（Linux）下等同，Windows 本机测试会是 `C:/…`。
15. **`/api/fnos-bridge/database/*` 表清单 N+1 查询**：`ListTables`/`columnsFor` 逐表 `PRAGMA table_xinfo`（与 Python `tables_for`+`columns_for` 同构，表数有限）；非性能问题，仅为与 Python 行为逐行对应。

## 6. 如何复跑
```sh
cd go
go test -count=1 ./internal/fnosdb ./internal/pathbrowse ./internal/presets
go test -count=1 ./...
gofmt -l internal/fnosdb internal/pathbrowse internal/presets
go vet ./internal/fnosdb ./internal/pathbrowse ./internal/presets
GOOS=linux CGO_ENABLED=0 go build ./...
```