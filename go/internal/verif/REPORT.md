# 阶段A·B2（item 189）交付报告：验证中心 / 爬虫管理 / javranking / Sakura 下线

- 分支：`cruz0407/189-b2`（基线 `cruz0407/189-go-dev@0274f36b`）
- **只新增** `go/internal/crawlerconfig/`（11 文件，含测试）与 `go/internal/verif/`（10 文件，含测试 + 本报告）；**未改** `wire` / `main.go` / `contracts` / `httpsrv` / `tasks` / `sidecar` / `discovery` 等他人包与 `go.mod`。
- 工具链：Go 1.22.12 (windows/amd64)；`GOOS=linux CGO_ENABLED=0 go build ./...` 通过。
- 参考：`go/internal/wire/REPORT.md` §4.2（151 stub 缺口）· `189-go-rewrite-plan.md` §7.4 · `189-go-rewrite-inventory.md` §5.6 / §6.4 / §7。
- Python 对照源：`javsp_web/crawler_resolution.py`、`javsp_web/copy_crawlers.py`、`vendor/JavSP/javsp/crawler_sources.py`、`javsp_web/server.py`（crawler 路由 + `_CRAWLER_TEST_SCRIPT`）、`javsp_web/discovery_api.py`（verification / javranking 路由）、`javsp_web/javranking.py`（`JavRankingSync` / `MonthlyCatalog` / `parse_month_index`）。

---

## 1. 覆盖的 24 条冻结路由

包内一律 `RegisterRoutes(mux *http.ServeMux, deps Deps)`（PARTITION.md 约定），鉴权等级由 `Deps.Guard`（签名 `func(method, path string, next http.Handler) http.Handler`，可直接传 wire 的 `a.guard`）按 `httpsrv.Routes()` 冻结表施加；`Guard == nil` 时所有路由返回 503（防未装配暴露爬虫源码/验证浏览器）。测试用守卫对每条注册路由回查 `httpsrv.Routes()`，路径或鉴权级别不符即失败。

### 1.1 `crawlerconfig`（11 条）

| 路由 | 鉴权 | 处理器（对应 Python） |
|---|---|---|
| `GET /api/crawler-config`、`GET /api/crawlers`、`GET /api/crawler-config/names` | user | `get_crawler_config` / `get_crawler_config_names`（三者同一载荷） |
| `GET /api/copy-crawlers` | user | `get_copy_crawlers` |
| `GET /api/crawler-config/{name}` | admin | `get_crawler_source` |
| `PUT /api/crawler-config/{name}/version` | admin | `switch_crawler_version` |
| `PUT /api/crawler-config/custom` | admin | `save_custom_crawler` |
| `DELETE /api/crawler-config/custom/{name}` | admin | `delete_custom_crawler` |
| `DELETE /api/crawler-config/built-in/{name}` | admin | `disable_built_in_crawler` |
| `POST /api/crawler-config/built-in/{name}/restore` | admin | `restore_built_in_crawler` |
| `POST /api/crawler-config/test` | admin | `test_crawler`（Python 子进程单源测试） |

语义要点（逐条对齐 Python）：

- **来源发现**：`BuiltInPaths(vendor/javsp/web)`（`*.py`、`^[a-z][a-z0-9_]*$`、排除 `RETIRED_CRAWLERS` 与 7 个支持模块）、`CustomPaths(data/crawlers)`（仅目录内直接文件、符号链接越界排除）。`RETIRED_CRAWLERS` 顺序 `javbus/javdb/airav/jav321`。
- **版本事实**：一次读盘同时喂 SHA-256 与 AST 扫描（`exists/copy_capable/sha256/short_sha256/available/reason`）；`LEGACY_DISTRIBUTION_SHA256` 5 个旧版哈希照搬；`identical` / `legacy_distributed` / `default_built_in` 警告文案逐字一致。
- **遮蔽校验（`ResolveSource`）**：显式选择永远生效且缺失不回落（`已选择自定义版本，但文件不存在` 等）；非显式决定每次按当前策略重算（旧自动 custom 决定被迁回 built_in）；内置可用 → built_in，仅停用/缺失才自动回落 custom；`EnsureSameNameDecisions` 迁移并把 `crawler-settings.json` 落盘，仅在有效版本变化（或首次迁移）时通过 `Deps.ResetBreaker` 重置该源熔断（wire `HealthService.ResetSource`），并写 `same_name_migration_version: 2`。
- **自定义爬虫 AST 扫描**：`pyscan.go` 内置 Python 迷你词法（注释/字符串/前缀/三引号/转义解码/数字字面量/属性链），实现 `source_supports_copy` 的两条 AST 判定（`Attribute.attr=="plot"`、字符串常量 `"plot"`）；`"movie.plot"` 字符串、注释、`def plot` 均不误判；未闭合字面量按 Python `SyntaxError` → `false`。
- **禁用 / 同名选择**：`data/crawler-settings.json` 经 A2 单写者 `tasks.DataStore`（fsync+flock）读写，键 `disabled_built_ins`（排序）与 `same_name_choices`；`disabled_built_ins` 响应剔除退役名。
- **copy 能力**：`ListCopySources`（legacy `dmm`/`jav321` 在前、同名冲突一条两版本、`已在资料来源中停用` 原因）、`DescribeCopySources`（details/warnings/all_unavailable）、`ResolveCopyCrawlers`（保序去重、`None` → 默认 `dmm,jav321`）、`SourceLabel` 24 个中文标签。
- **单源测试**：内嵌 `server.py::_CRAWLER_TEST_SCRIPT` 原文；写临时 YAML（`tasks.DumpYAML`）→（可选）`ScopeManager.RegisterScope` 注入 `JAVSP_MANUAL_BROWSER_TOKEN/URL` → 快照 CookieCloud → 临时 `crawler_test` 任务记录（`TaskStore.Upsert/Delete`）→ `python -c <script> -c <cfg> <name> <value>`（cwd=`VendorDir`）；env：`PYTHONPATH`、`JAVSP_WEB_CUSTOM_CRAWLERS_DIR`、`JAVSP_WEB_DATA_DIR`、`JAVSP_WEB_DISABLED_BUILT_INS`、`JAVSP_WEB_SOURCE_CHOICES`（`_crawler_choice_env` 等价）、`JAVSP_COOKIECLOUD_FILE`；超时 `90 + 2*(flaresolverr_timeout+15) + 2*(manual_browser_timeout+5)`；解析末行 `JAVSP_WEB_CRAWLER_TEST `；`output` 保留末 40000 字符；成功分支键序 `crawler,input_value,data,error,task_id,output`，超时/无标记/异常分支为 Python 字面量字典序 `crawler,input_value,task_id,data,error,output`。
- **`PUT /api/crawler-config/custom` 语法校验**：注入 `Deps.PythonPath` 时跑 CPython `compile()` 取真实 `SyntaxError` 文案与行号（`Python 语法错误: {msg}（第 {line} 行）`）；未注入时退化为迷你词法可证明的子集（未闭合字面量/括号），文案格式一致。

### 1.2 `verif`（13 条）

| 路由 | 鉴权 | 说明 |
|---|---|---|
| `POST /api/discovery/rankings/verification` | admin | 202 + 公开记录；422 `该来源不支持人工验证`/`该来源没有可验证的榜单地址`；409 `人工验证浏览器无法启动` 等 |
| `GET /api/discovery/rankings/verification/{verification_id}` | admin | 200 / 404 `人工验证请求不存在或已清理` |
| `DELETE /api/discovery/rankings/verification/{verification_id}` | admin | 取消并释放 scope；终态重复 DELETE 原样返回 |
| `GET` / `PUT /api/discovery/javranking/schedule` | admin | 读/写 `data/javranking-schedule.json`；非法 cron 400 `Cron 表达式无效，请使用标准五段格式，例如：20 4 * * 1` |
| `POST /api/discovery/javranking/refresh` | user | 202 `{"refreshing":true,"started":bool}` |
| `GET /api/sakura/market`、`POST /api/sakura/market/install/preflight`、`GET /api/sakura/plugins`、`POST /api/sakura/plugins/install/{confirm,preflight}`、`GET` / `PUT /api/sakura/plugins/{plugin_id}` | 各自原冻结等级（user/admin） | **下线**：410 Gone + `{"detail":"Sakura 插件功能已下线"}` + `X-JavSP-Retired: sakura`（不再是 501 stub，也不再带 `X-JavSP-Stub`） |

验证中心语义（`adapter.go` + `registry.go`）：

- **适配形状**：`verif.BrowserAdapter` 实现 A4 `discovery.VerificationBackend`：`RegisterScope(scope string, manualTimeout float64) (token string, err error)`（内部 `sidecar.ScopeManager.RegisterScope(scope, int)`，clamp 30..300、24h token、同 scope 先关闭）/ `Start(token, url, timeout, cookies)`（`BeginJob` 预算+次数+deadline 记账 → `BrowserBackend.Start(ctx, token, url, effective, cookies, "")` → 成功后 `Succeeded(token)` 回退一次计数）/ `Result`（先 `ValidateToken`，失效返回 `state=error,error=人工验证任务令牌已失效` 且**不**带 `error_code`，与 Python `manual_manager.result` 抛 ValueError 后经 `_verification_failure` 文本判定 `expired/expired` 一致）/ `Status` / `Cancel` / `CloseScope`。
- **Cookie 配对**：`Start` 收到空 cookies 时调用 A4 `discovery.CookieCloudCookies(url, provider, CFCookiePassthroughEnabled())`（`CookieProvider` 适配 `sidecar.CookieCloudStore` + `CookieCloudSync`），把 `cf_clearance`/`__cf_bm` 与登录 Cookie 一起按 `{value,domain,path,expires,secure,httpOnly,sameSite}` 元数据下发，`_cfuvid`/`__cf_chl*` 丢弃、跨域 cookie 不串（测试逐条断言）。挑战判定/预算常量未改（`discovery/challenge.go` / `verification.go` 原样复用）。
- **耐心自动 UC 语义保留**：使用 A4 `discovery.VerificationRegistry`（`Begin` 去重共享同一 (source,period) 会话、`MaybeAutoVerify`、`Supersede`、`Public`、`AutoVerificationPayload`、`VerificationFailure` 映射表全部照用）+ `Service.MaybeAutoVerify(chart)`（内部先 `discovery.AttachVerification` 再 auto，浏览器/装配失败时保留普通挑战入口，不泄露 `auto`/`id`）。
- **公开载荷键序**：`id,operation_id,state,source,period,page,host,session_id,started_at,expires_at,version,import_scope,phase,viewable,needs_interaction,terminal_reason,error,error_code`（与 `_verification_public` 一致，测试断言）。
- **javranking**：`JavRankingSync`（settings/configure/tick/refreshAll/wait/_run + `data/javranking-schedule.json`）、`MonthlyCatalog`（目录校验 `Canonical HTML: https://javranking.cc/zh-hans/rankings/`、`dmm-monthly-YYYY-MM.md` 解析、TTL 3600、落盘 `data/javranking-months.json`、`latest` 优先当月否则最新月）、`JavRankingBoards`/`JavRankingSources` 常量；cron 校验/`next_run_at`（`2006-01-02T15:04-07:00`）/`match` 复用 A2 `tasks.ValidateJavrankingCron`/`CronNextISO`/`CronMatch`（与 Python 输出逐字段核对：`{"enabled":true,...,"next_run_at":"2026-12-21T04:20+08:00"}` 键序与值一致）。

---

## 2. Parity 证据

1. **真实 vendor 树逐字节比对**：用同一 `vendor/JavSP/javsp/web`（20 个现役内置）分别跑 Python `copy_crawlers.list_copy_sources` + `crawler_resolution.source_status` 与 Go `ListCopySources` + `Store.Catalog`：`22` 条 copy 源、`20` 条 catalog 条目、顺序、字段值、无 custom 安装时的 `reason/custom.exists` 全等；紧凑 JSON 规范化后 **`compact equal: True`**（py 31180 字节 == go 31180 字节）。
2. **中文文案**：全部逐字对齐（`爬虫不存在或已移除`、`爬虫名称无效`、`爬虫不存在`、`所选版本的文件不存在`、`所选内置版本已停用，请先恢复内置爬虫`、`请选择内置、自定义或自动解析`、`爬虫代码必须定义 parse_data(movie) 函数`、`该名称已退役，请使用其他名称`、`爬虫名称已被内置爬虫使用，请使用其他名称`、`爬虫名称已存在，请使用其他名称`、`原自定义爬虫不存在，无法重命名`、`自定义爬虫不存在`、`内置爬虫不存在`、`请输入要测试的番号`、`测试预设不存在`、`测试任务编号已被占用`、`人工验证请求不存在或已清理`、`该来源不支持人工验证`、`人工验证浏览器无法启动`、`Cron 表达式无效，请使用标准五段格式，例如：20 4 * * 1`、`Sakura 插件功能已下线` …）。
3. **TDD 测试**：`crawlerconfig` 26 个（含 16 个 AST 扫描子测试）/ `verif` 18 个 Go 测试：`go test -v` 计 44 PASS，0 SKIP/FAIL，覆盖 `tests/test_crawler_resolution.py`、`tests/test_crawler_resolution_cache.py`（换同身份重写不复用旧事实）、`tests/test_copy_crawlers.py`、`tests/test_discovery_verification.py`（端到端：真实 `discovery.RankingCache` 作为 Importer，验证页 → `VerifiedPageRows` → `ImportVerified` → 缓存可读 `ABC-001` 且 `operation_id` 一致；取消 → `cancelled` + session cancel + scope close；过期 → `expired/expired`；自动验证共享同一会话/被新正常页 supersede）、`tests/test_javranking.py`（schedule/cron/tick/4 板+月度 5/5/失败保留其他板/目录解析与持久化/`latest` 当月优先）、`tests/test_config_access.py`（custom 生命周期、遮蔽冲突、版本切换、禁用恢复、copy 目录）、`tests/test_sakura_plugins.py` 下线语义。

## 3. 协调者 wiring（不在本分支内）

```go
// go/internal/wire/app.go：App 增加两个字段并在 New() 里装配
app.CrawlerConfig = crawlerconfig.New(crawlerconfig.Deps{
    DataDir: opts.DataDir, VendorDir: opts.VendorDir, Data: app.Data,
    Guard: a.guard,
    ResetBreaker: func(name string) { app.Health.ResetSource(name) },
    PythonPath: opts.PythonPath,          // 单源测试 + compile() 精确语法校验
    Scopes: app.Scopes, CookieStore: app.CookieStore, CookieSync: app.CookieSync,
    TaskStore: app.Tasks,                 // 临时 crawler_test 任务记录
})
app.Verif = verif.New(verif.Deps{
    DataDir: opts.DataDir, Data: app.Data, Guard: a.guard,
    Scopes: app.Scopes, Backend: backend,          // backend 是 wire.New 里的 sidecar.BrowserBackend（需提到 App 字段或重取）
    Rankings: app.Rankings,                        // 同时作为 VerificationRegistry.Importer
    CookieStore: app.CookieStore, CookieSync: app.CookieSync,
    // 可选：MonthlyIndexFetch（javranking.cc 目录页抓取）、RefreshChart
})

// go/internal/wire/routes.go registerWiredRoutes(outer) 末尾：
app.CrawlerConfig.RegisterRoutes(mux)
app.Verif.RegisterRoutes(mux)

// go/internal/wire/discovery.go 两处替换（修 A5 现存 bug + 打开自动 UC 语义）：
// 1) 原 `chart = discovery.AutoVerificationPayload(chart)`（1 参重载被当“payload 构造器”，
//    会把 admin refresh 的 chart 替成一份 verification payload）改为：
chart = d.app.Verif.MaybeAutoVerify(chart)
// 2) 原 `discovery.SupersedeVerifications(chart, nil)` 改为：
discovery.SupersedeVerifications(chart, d.app.Verif.Supersede)
// 3) challenge 分支（chart 无 normal 页时）也要先 Attach：chart = d.app.Verif.Attach(chart)
```

`verif.Service` 已导出 `Attach/MaybeAutoVerify/Supersede/VerificationChartHandler` 与 `Registry`，便于 wire 直接接 A4 hook。`verif` 的 `JavRankingSync.Tick` 可挂到 `tasks.Scheduler`（周期同 `tasks.JavrankingInterval`，wire §3.3 当前 javranking tick = nil）。

## 4. 诚实限制 / 仍存在的缺口

1. **javranking 4 板 provider 未移植**（A5 报告 §4.2 已列）：`/api/discovery/javranking/schedule` GET/PUT 与 `POST /refresh` 已实现且落盘；`_run` 的刷新目标委托 `Deps.RefreshChart`（默认 `Rankings.Get(source, period, true)`）。因 A4 `discovery.RankingCache.providers` 为未导出字段且无 `RegisterProvider`，本包无法把 `javranking_*` 源注册进榜单缓存——需要协调者在 `discovery` 加一行导出注册入口 + 移植 `javranking.py` 的 markdown/HTML 解析（约 400 行 + 夹具）。在此之前：`/api/discovery/rankings?source=javranking_*` 仍 422，`refresh` 把 4 条 selection error 如实记进 `last_failed`/`last_result`（不会假装成功）。`MonthlyIndexFetch` 未注入时月度目标直接跳过。
2. **验证会话仍依赖 Python 浏览器桥**：`Deps.Backend == nil`（未设 `JAVSP_MANUAL_BROWSER_URL`）时 `POST verification` 返回 409 `人工验证浏览器无法启动`、`MaybeAutoVerify` 保留普通挑战入口（不崩）；要真正跑验证需 Python loopback bridge 提供 `/internal/browser/{fetch,result,sessions}`（A4 `HTTPBrowserBackend` 契约），与 A5 报告 §4.3#11 同源。
3. **版本事实无跨请求缓存**：Python 的 `_file_version` 身份缓存（dev/ino/size/mtime/change）未移植，Go 每次解析重读文件（20 个小文件级别，实测单请求 <2ms）；结果与失效语义一致（重写必重算），只是多几次 IO。
4. **`PUT /api/crawler-config/custom` 语法校验在未注入 `PythonPath` 时是子集**：仅能证明未闭合字面量/括号（`compile()` 其余语法错误如非法缩进/缺 `def` 冒号无法在无解释器时精确复现）；部署环境（wire 有 `PythonPath`）走 CPython `compile()` 得到与 Python 完全一致的 `SyntaxError` 文案/行号。
5. **单源测试运行环境**：`POST /api/crawler-config/test` 未注入 `PythonPath` 时返回 200 + `{"error":"单源测试未装配 Python 解释器"}`（不是 501）；注入但无 `TaskStore` 时跳过 inspector 临时记录；`Scopes`/`CookieStore` 缺失时对应 env 不注入（与 Python「无该子系统」一致）。Windows 上 Python stdout 默认 ANSI 码页会乱码（Python 侧同样如此）；部署（Linux/Docker）为 UTF-8，测试为模拟该环境设 `PYTHONIOENCODING=utf-8`。
6. **`/api/discovery/plugins`、`/api/discovery/rankings` 挑战富化仍归 wire/A4**：本包只提供 `Attach/MaybeAutoVerify/Supersede` 与 `/api/sakura/*` 下线；`/api/discovery/plugins`（Sakura 插件诊断）不在 B2 范围，保持 501 stub（Sakura 已下线，建议协调者后续按 410 一并处理）。
7. **`/api/crawler-config/{name}` 的 `versions` 为空的分支**：Python `if not status["available"]` 返回 `versions: {}`，Go 同（`orderedSourceVersions{}` → `{}`）。

## 5. 组合验证输出（本机实测）

```
$ cd go
$ go vet ./...                                   # 无输出
$ go test -count=1 ./...
ok  javsp-go/internal/contracts/pyjson
ok  javsp-go/internal/crawlerconfig   0.920s   （新增）
ok  javsp-go/internal/discovery
ok  javsp-go/internal/fnos
ok  javsp-go/internal/httpsrv
ok  javsp-go/internal/imaging
ok  javsp-go/internal/sidecar
ok  javsp-go/internal/tasks
ok  javsp-go/internal/verif           0.354s   （新增）
ok  javsp-go/internal/wire
$ GOOS=linux CGO_ENABLED=0 go build ./...        # 通过
$ gofmt -l ./internal/crawlerconfig ./internal/verif   # 无输出
```

复跑：`cd go && go test -count=1 ./internal/crawlerconfig ./internal/verif -v`

## 6. 文件清单

`go/internal/crawlerconfig/`：`sources.go`（来源发现/退役表/路径规范化）· `pyscan.go`（Python 迷你词法 + AST plot 扫描 + 语法子集）· `copy.go`（copy 源目录/描述/解析/标签）· `resolution.go`（`ResolveSource`/`SourceChoiceMap`/旧版哈希/SHA-256）· `store.go`（`crawler-settings.json` 读写、`EnsureSameNameDecisions`、catalog、`SourceDetail`）· `test.go`（内嵌单源测试脚本、超时/环境/结果折叠）· `handlers.go`（11 路由处理器）· `routes.go`（`Deps`/`Service`/`RegisterRoutes`/compile 校验/预设加载）· `resolution_test.go` · `store_copy_test.go` · `handlers_test.go`。

`go/internal/verif/`：`adapter.go`（`BrowserAdapter` + `CookieProvider` + cookie 元数据转换）· `registry.go`（3 条验证路由 + 公开载荷 + `Attach/MaybeAutoVerify/Supersede`）· `javranking.go`（`JavRankingSync`/`MonthlyCatalog`/月份解析/常量）· `sakura.go`（410 下线）· `routes.go`（`Deps`/`Service`/`RegisterRoutes` + 3 条 javranking 路由）· `routes_test.go` · `REPORT.md`。