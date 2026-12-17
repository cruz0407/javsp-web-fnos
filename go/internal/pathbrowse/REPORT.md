# B4c · `go/internal/pathbrowse` 报告（item 189）

完整交付说明（分支、全量路由表、接线片段、全部偏差）见 **`go/internal/fnosdb/REPORT.md`**（B4c 主报告）。本文件只列本包细节。

- 分支：`cruz0407/189-b4c`（基线 `cruz0407/189-go-dev@b855e533`）；仅新增本包 + 测试，未改 `wire/`、`main.go`、`contracts/`、`go.mod`、他人包。
- 测试：**13 个**（`go test -count=1 ./internal/pathbrowse`）全绿；`gofmt`/`go vet` 干净；`GOOS=linux CGO_ENABLED=0 go build ./...` OK。

## 1. 路由（8 条，全部原 501 stub）

| 方法 | 路径 | 冻结鉴权 | 处理器 | Python 对照 |
|---|---|---|---|---|
| GET | `/api/path/browse` | user | `handleBrowse` → `BrowseDirectory` | `path_browse.browse_directory` + `server.browse_path` |
| GET | `/api/path/options` | user | `handleOptions` → `Options` | `server.path_options` |
| POST | `/api/path/select` | user | `handleSelect` → `selectNativePaths` | `server.select_path` |
| POST | `/api/path/select-multi` | user | `handleSelectMulti` | `server.select_multi_paths` |
| GET | `/api/path-history` | user | `handleGetHistory` → `LoadHistory` | `path_history_api.get_path_history` |
| PUT | `/api/path-history` | user | `handlePutHistory` → `RecordPath` | `path_history_api.put_path_history` |
| GET | `/api/path-mappings` | admin | `handleGetMappings` → `ListPathMappings` | `storage.list_path_mappings` |
| PUT | `/api/path-mappings` | admin | `handlePutMappings` → `SavePathMappings` | `storage.save_path_mappings` |

`TestPathBrowseRoutesMatchTheFrozenRouteTable` 锁定 8 条的 method+path+auth 与 `httpsrv.Routes()` 一致。

## 2. 文件

- `browse.go` — `BrowseDirectory`（`resolveWithin` 每次 `Abs→EvalSymlinks` 复验 root 内；目录优先 `(not is_dir, name.casefold())` 排序；目录项 `size:0`+`scraped/unscraped`，文件项无 `unscraped`；`parent` root=`null`/直接子目录=`"/"`）、`isScraped`（`fnos.NFOForVideo` → 2MiB/DTD 拒绝 → `fnos.ParseNFO` → `tasks.Identity`，身份冲突才算未刮削）、`directoryScrapeSummary`、`Options`（非容器 `[]`，容器只列首层）、`containerBrowsePath`。
- `history.go` — `data/path-history.json`（账号隔离、`recent` 去重保序限 5、`updated_at` 毫秒、损坏降级、`ALLOWED_KEYS`、中文错误 `缺少用户名`/`不支持的路径用途：x`/`路径不能为空`/`路径过长`；落盘经 A2 `DataStore` 单写者 + POSIX `0600`）。
- `mappings.go` — `ListPathMappings`（`{"mappings":[…]} ` 或裸数组；缺项丢弃；缺 `id` 生成 `token_hex(8)`）、`SavePathMappings`（`{"mappings":[{id:hex12,source_path,target_path}]}`，ensure_ascii=False indent=2）。
- `routes.go` — `Deps`/`Service`/`RegisterRoutes`/`Routes`；`Docker`/`BrowseRoot`/`VideoExtensions`/`NativePicker`/`CurrentUser` 等 seam；422 `请求参数无效：<field>`；400/403/409/500 中文文案。
- `chmod_unix.go` / `chmod_windows.go` — POSIX 0600 / Windows no-op。

## 3. 依赖的既有导出 API

`httpsrv.WriteJSON`/`NewOrderedMap`、`httpsrv.Routes`（测试）、`tasks.NewDataStore`/`DumpJSONPretty`/`Identity`、`fnos.NFOForVideo`/`ParseNFO`。

## 4. 本包缺口（详见主报告 §5）

- `/api/path/select`、`/api/path/select-multi`：无原生文件选择窗口；`NativePicker=nil` → 500 `无法打开系统选择窗口: 当前 Go 服务未提供系统文件选择窗口，请使用网页内路径浏览器`（容器内 400 `容器环境请使用网页内的路径浏览器`）。协调者可注入 `NativePicker`。
- `CurrentUser` 未注入时 path-history 用户名为空（读 `{}`、写 400 `缺少用户名`）；生产必须注入 `httpsrv.Server.CurrentUser`。
- `path/options` 的 `path` 用 `filepath.ToSlash(abs)`（容器内等同 `item.as_posix()`；Windows 本机会是 `C:/…`）。
- `isScraped` 未复用 A2 的 `Inspector.metadata`（未导出），改用 `fnos.ParseNFO` + `tasks.Identity` 组合；语义一致（身份冲突才算未刮削），DTD/超限/非 movie 根等异常一律按未刮削。