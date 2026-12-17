# B4c · `go/internal/presets` 报告（item 189）

完整交付说明（分支、全量路由表、接线片段、全部偏差）见 **`go/internal/fnosdb/REPORT.md`**（B4c 主报告）。本文件只列本包细节。

- 分支：`cruz0407/189-b4c`（基线 `cruz0407/189-go-dev@b855e533`）；仅新增本包 + 测试，未改 `wire/`、`main.go`、`contracts/`、`go.mod`、他人包。
- 测试：**16 个**（`go test -count=1 ./internal/presets`）全绿；`gofmt`/`go vet` 干净；`GOOS=linux CGO_ENABLED=0 go build ./...` OK。

## 1. 路由（6 条；5 条原 501 stub + `POST /api/presets` 原 httpsrv 501 桩）

| 方法 | 路径 | 冻结鉴权 | 处理器 | Python 对照 |
|---|---|---|---|---|
| GET | `/api/presets` | user | `handleList`（admin → `publicPreset`；非 admin → `operatorPreset`） | `server.presets` |
| POST | `/api/presets` | admin | `handleCreate` → `preparePreset` + `SavePreset` | `server.create_preset`（+ `_prepare_preset`） |
| PUT | `/api/presets/{preset_id}` | admin | `handleUpdate` | `server.update_preset` |
| DELETE | `/api/presets/{preset_id}` | admin | `handleDelete` → `DeletePreset` | `server.remove_preset` |
| POST | `/api/presets/network/proxy-test` | admin | `handleProxyTest` → `proxyConnectivityTest` | `server.test_preset_proxy_connectivity` |
| POST | `/api/presets/network/flaresolverr-test` | admin | `handleFlareSolverrTest` → `browserServiceTest` | `flaresolverr_api.test_browser_service` |

`POST /api/presets/convert` 仍属 httpsrv（A1 已实现），本包**不注册**（`TestPresetRoutesMatchTheFrozenRouteTable` 锁定）。

## 2. 文件与对齐要点

- `storage.go` — `data/config.yml`（缺则拷 vendor 默认）+ `data/presets.json`（缺则写默认预设 `{id:"default",name:"默认配置",mode:"form",content,form,created_at,updated_at}`）；`ListPresets`（倒序）、`GetPreset`、`SavePreset`（同 id 删后追加）、`DeletePreset`（`default` 受保护）、`BaseConfig`（vendor ⊕ data/config.yml，`httpsrv.MergeConfig`）、`ConfigContent`。
- `selection.go` — `effectiveCrawlerSelection`（= `storage.effective_crawler_selection`）：retired 名替换（`javbus→jabusfix` 等）、同名版本决策（`crawlerconfig` 的 `BuiltInPaths`/`CustomPaths`/`DisabledBuiltIns`/`EnsureSameNameDecisions`/`SameNameChoices`/`SourceChoiceMap`/`ResolveSource`/`CrawlerSite` + `RetiredCrawlers`）、`migrateSelection`（vendor `crawler_sources.migrate_selection` 逐行移植：退役/不可用跳过、同站点保留靠前者）、`migrationWarnings`（`爬虫 x 选择的版本不可用（reason），已在 g 中跳过。`）、warnings 去重保序。
- `prepare.go` — `preparePreset`；`normalizeForm`（`_normalize_form`：分节必须是 YAML 文本/对象、`_drop_empty_strings`、`_coerce_like`、`media_types` 裁剪 `crawler.selection`）；`validateMergedConfig`（`httpsrv.ValidateConfigData` + 本包补齐的 copywriting 规则 `配置校验失败: 配置：翻译影片简介前请先启用抓取 DMM/FANZA 日文简介`）。
- `public.go` — `publicPreset`（`_public_preset`：`task_concurrency` 1..32 钳制、`form`/`content` 过滤、`form_text`、`form_values`、`crawler_warnings`、`copy_crawler_details`/`copy_crawler_all_unavailable` 经 `crawlerconfig.DescribeCopySources`；键序对齐 Python dict）、`operatorPreset`（`_operator_preset` 白名单 + `redacted:true`）、`redactConfig`/`redactURL`/`redactedYAML`。
- `proxy.go` — `proxyConnectivityTest`（`route/proxy_configured/reachable/ip/country` + `restricted_sites`(mgstage,prestige,fc2,fanza 顺序)/`japan_required`/`japan_compatible`/`clash_mihomo_hint` + 三种 `preflight_message` 固定文案；`proxyTestTimeout` 2–10s；`""/null/~` 归一；scheme/host 400 文案；`crawler_selection` 为空回落预设 `form_values.crawler.selection`；`trust_env=False`；socks5/socks5h 走 `golang.org/x/net/proxy`）。
- `flaresolverr.go` — `browserServiceTest`（`sidecar.FlareSolverrServiceURL`；5s / 禁 redirect / 禁 env 代理；GET `endpoint[:-3]+"/"`；`{"ok":true,"version":<截断80>}`；未就绪 400、非 200 400（不回显 body）、连接失败 400、非法地址 400）。
- `yamlutil.go` / `util.go` / `routes.go` — `parseYAML`（**先 `normalizeYAMLLists`**）、`mergeConfig`、`dumpYAML`、`numbersToNative`、`pyStr`/`truthy`/`dedupeStrings`；`Deps`/`Service`/`RegisterRoutes`/`Routes`；`nowISO`/`randomHex`。

## 3. 依赖的既有导出 API

`httpsrv.WriteJSON`/`NewOrderedMap`/`Routes`（测试）、`httpsrv.ParseYAML`/`MergeConfig`/`MigrateTranslationEngines`/`ValidateConfigData`/`YAMLErrorMessage`/`DumpYAML`；`crawlerconfig.NewStore`/`BuiltInPaths`/`CustomPaths`/`DisabledBuiltIns`/`EnsureSameNameDecisions`/`SameNameChoices`/`SourceChoiceMap`/`ResolveSource`/`CrawlerSite`/`RetiredCrawlers`/`DescribeCopySources`；`sidecar.FlareSolverrServiceURL`；`tasks.NewDataStore`/`DumpJSONPretty`/`DumpBytes`/`NowISO`；`pyjson`。

## 4. 本包缺口（详见主报告 §5）

1. `form_text` 与迁移后的 YAML `content` 用 `httpsrv.DumpYAML`：与 PyYAML `safe_dump` **仅空白差异**（序列项缩进 2 空格 vs 父键同列）。
2. `httpsrv.ParseYAML` 不接受 PyYAML 式未缩进序列（`key:\n- item`）：本包用 `normalizeYAMLLists` 兜底；**建议 A1 在 httpsrv 内修复**（`/api/presets/convert`、`/api/config` 仍受影响）。
3. `httpsrv.ValidateConfigData` 缺 copywriting 规则：本包 `validateMergedConfig` 以同一中文文案补齐（12 行，A1 补齐后可删）。
4. `copy_crawler_details` 内部键序 `short_sha256` 先于 `conflict`（B2 的 `DescribeCopySources` 结构体顺序；Python 相反）。无 ETag 契约，仅键序差异。
5. `CurrentUser` 未注入时按 admin 处理（不脱敏）；生产必须注入。`ResetBreaker` 未注入时同名版本切换不重置健康熔断。
6. `POST /api/presets` 覆盖 httpsrv 的 501 桩：协调者须把本包挂在 httpsrv `"/"` 回退之前。
7. socks5/socks5h 代理测试由代理端解析域名（≈ `socks5h`）；Python `socks5://` 为本地解析。