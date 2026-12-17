# 阶段A·B4d（item 189）交付报告：javranking 4 板 provider + 月度目录/同步 + 插件诊断 410 下线

- 分支：`cruz0407/189-b4d`（基线 `cruz0407/189-go-dev@b855e533`）
- **只新增** `go/internal/javranking/`（8 个实现文件 + 8 个测试文件 + `testdata/` + 本报告）；**未改** `wire` / `main.go` / `contracts` / `httpsrv` / `tasks` / `discovery` / `verif` 等任何既有文件，也未改 `go.mod` / `go.sum`（`git status --short` 仅 `?? go/internal/javranking/`）。
- 参考：`go/internal/wire/REPORT.md` §3.5 / §3.9 / §4.2 / §4.3#13/#17、`go/internal/verif/REPORT.md` §4.1、`javsp_web/javranking.py`、`javsp_web/discovery_api.py`、`tests/test_javranking.py`、`docs/reports/javranking-dmm-monthly-20261214.md`、`go/internal/discovery/{ranking,sources}.go`（B2 seam）。
- 工具链：Go 1.22.12 (windows/amd64)；CPython 3.12.10 生成 golden；`GOOS=linux CGO_ENABLED=0` 构建与测试编译通过。
- 交付：候选分支 + 报告；不自行合 main/dev。

---

## 1. 覆盖范围：`javsp_web/javranking.py` 全量移植

| Python（javranking.py / discovery_api.py） | Go（`go/internal/javranking`） | 说明 |
|---|---|---|
| `SITE/BASE/INDEX_URL/AWARDED/TOP_COUNT/PERIOD/DEFAULT_CRON/DETAIL_DELAY/DETAIL_WORKERS/LIMIT/USER_AGENT/MONTHLY_*` | `constants.go`（`Site/Base/IndexURL/AwardedSlug/TopCount/Period/DefaultCron="20 4 * * 1"/DetailWorkers=6/DetailDelay=0.35/LimitBytes=2MiB/UserAgent/MonthlySource/MonthlyList/MonthlyName/MonthlyMin=80/MonthsTTL=3600`） | 常量值、`RetiredDetail="Sakura 插件功能已下线"` 逐字一致；`MinItems/MonthlyMinItems/DetailDelaySeconds/MonthsTTL` 保留为包变量（Python 测试 patch 点） |
| `BOARDS/BOARD_BY_SLUG/BOARD_BY_ID/SOURCES/MIN_ITEMS/source_id` | `Board`/`Boards`/`BoardBySlug`/`BoardByID`/`Sources()`/`SourceID()` | 4 板顺序、list/slug/name/title/min_items（70/200/200/100）、source id `javranking_<list>` 全等 |
| `month_period/monthly_slug/monthly_from_slug/monthly_board/board_url/board_page_url` | `parse.go` 同名导出函数 | 年份 2000..2100、月份 01..12、`""` 表示 None；awarded 走站点级 URL（非 `/rankings/*`） |
| `parse_month_index/fetch_month_index` | `ParseMonthIndex`/`FetchMonthIndex` | Canonical 行校验、`dmm-monthly-YYYY-MM.md` 去重倒序、两条中文错误 |
| `parse_table` | `ParseTable` | 源推导（BoardBySlug → 月度 slug → `javranking_<slug>` 回落）、Canonical 校验、表头 `Rank/Code` + 分隔行正则、行格式/rank≥1 校验、`strip('|')`、缺 title 回落 code、`video` 链接取 `SITE+videos/N/` 否则 board URL、空表 / 无效番号超一成拒绝、稳定按 rank 排序、重复番号取最高名次、行字段 rank/code/title/source/source_url/cover/released_at |
| `valid_code/normalize_number` | `ValidCode`/`NormalizeNumber` | ASCII 番号语法（`[A-Z0-9][A-Z0-9._+ -]{0,63}` 且含数字）、NFKC 子集（全角 ASCII U+FF01–FF5E、表意空格 U+3000）→ strip/upper → `discovery.NormalizeCode`，回落 raw |
| `cover_url` | `CoverURL` | https-only、拒绝非空 userinfo（空 user 放行同 Python）、host 精确/子域匹配 `static.javranking.cc`/`jdbstatic.com`（大小写不敏感，返回原串）、`/video/cover/N.(webp|jpe?g|png)` 与 `/covers/<...>.(...)` 全匹配；query/fragment 不参与校验 |
| `parse_board_covers` | `ParseBoardCovers` | `data-films-json>(.*?)</script>`（DOTALL）、JSON 非 list/坏 JSON → `{}`、`coverUrl` 过滤、`videoId` 仅接受正 JSON 整数字面量（bool/0/float/字符串不算）、`code` 归一化后同时作为键、后者覆盖前者 |
| `_json_ld_cover` | `jsonLDCover`（`parse.go`） | 所有 `type="application/ld+json"` script（大小写不敏感），逐段越坏 JSON；DFS 栈按 Python `stack.pop/extend(values)` 顺序，`image` 字符串或 `{url}` 取首个合法封面 |
| `VideoCodeParser/parse_video_detail/parse_video_code` | `videoCodeParser`/`ParseVideoDetail`/`ParseVideoCode` | 自实现 HTML tokenizer：`<p class="video-code">` 文本按 `text.strip().upper()` 收集；处理引号/无引号/无值属性、重复 class 后者胜、标签与属性名小写、charref（`html.UnescapeString`）、注释（不产 data）、script/style raw text、`<>`/裸 `<` 文本、自闭合 `<p .../>`、未闭合标签缓冲、多 p 计多码 → `len!=1 or invalid` → `神作榜影片详情缺少唯一有效番号，保留旧榜` |
| `parse_awarded_ids` | `ParseAwardedIDs` | Canonical 校验、`^- \[.+\]\(SITE videos/(\d{1,12})/\)\s*$` 逐行 fullmatch、严格 100 条且去重 → 否 `神作榜链接数量异常（N 条），保留旧榜` |
| `_awarded_cache` | `loadAwardedCache`/`awardedCache` | 兼容旧版「值=code 字符串」缓存（`Cover=nil` 触发一次补抓）；dict 条目要求 `valid_code(code)`（坏条目丢弃 → 视为缺失补抓，同 Python）；`cover_url(cover)` 重校验；保序落盘 |
| `fetch_awarded_items` | `FetchAwardedItems` | 6 worker 并发详情抓取 + `DETAIL_DELAY`、每完成写一次缓存（写失败转内存，后续不再写）、首错即返回（其余结果丢弃，同 Python `future.result()` 语义）、rank 按链接顺序 1..100、重复/无效番号 fail-closed、`MinItems["awarded"]` 下限文案 |
| `fetch_board/fetch_items` | `FetchBoard`/`FetchItems`（+ `ItemFetchOptions`） | `minimum` 默认 `MinItems`、`fetch_board` 下限 `{name} 仅抓到 N 个番号（至少 M 个），拒绝覆盖已有榜单`、封面增强可失败（只吞 JavRankingError，其余错误传播）、`videoId` 优先再回落 code、月度走 `MonthlyMinItems`、awarded 走详情、未知 source → `未知或未启用的榜单来源` |
| `fetch_markdown/fetch_html/_read_text` | `FetchMarkdown`/`FetchHTML`/`readText`（`fetch.go`） | `discovery.NewClient`（connect 4s/read 10s、不跟随重定向：302 落到 `JavRanking 返回 HTTP 302`、`trust_env` 代理）；Accept/UA 头；状态/Content-Type（markdown 接受 `markdown`/`text/plain`，html 接受 `text/html`）；64KiB 分块累计 >2MiB → `JavRanking 响应超出限制`；`utf-8-sig`（去 BOM）；无效 UTF-8 返回普通 decode error（非 JavRankingError，同 Python UnicodeDecodeError 抛出路径）；请求异常映射 `无法读取 {netloc}（ConnectTimeout/ReadTimeout/SSLError/ConnectionError）` |
| `JavRankingProvider` | `Provider`/`ProviderConfig`/`NewProvider`（`provider.go`） | 实现 `discovery.RankingProvider`（`Sources/Fetch/URL` 编译期断言）；`Sources()` = 4 固定板 + 月度源（动态 periods、default_period 首月，空列表恒 `[]string{}`）；`URL` 月度需合法 YYYY-MM；`Fetch` 把 JavRankingError 包成 `discovery.NewSourceError(msg,0,"")`，月度未在目录 → `DMM 月度榜单没有该月份` |
| `MonthlyCatalog` | `MonthlyCatalog`（`catalog.go`） | 持久化 `{'timestamp':float,'months':[...]}`（Python `json.dumps(indent=2)` 字节一致）、TTL 1h、`months(refresh)`、失败负缓存（记 checked 防每次重试）、坏文件/非 list/bool timestamp 忽略、重启复用、`latest` 当月优先否则最新月、互斥锁内抓取（并发只抓一次目录） |
| `JavRankingSync` | `JavRankingSync`（`sync.go`） | `data/javranking-schedule.json` 保序读写（保留未知键、键位置同 Python dict.update）；`Settings()` 8 字段 + 紧凑 JSON 与 Python 逐字节一致；`Configure`（空 cron → 默认；`   ` → 400 文案；非法 → `Cron 表达式无效，请使用标准五段格式，例如：20 4 * * 1`）；`Tick(now)` cron 匹配 + 每分钟 `last_run_key` claim + 运行中拒绝；`RefreshAll()` 并发拒绝（`manual-`+32hex）；`Wait`；`_run`：4 板（`all`）+ 月度当前/最新月仅一个、单板失败不阻断其他、`已刷新 X/Y 个榜单；失败：…`、`last_failed`、`last_run_at`（UTC `...Z` 等价 `+00:00`）、results/errors 保序 |
| `discovery_api.javranking_*` 路由 | `routes.go`：`GET/PUT /api/discovery/javranking/schedule`、`POST /api/discovery/javranking/refresh` | guard 由 wiring 注入（冻结表：GET/PUT admin、refresh user）；`Guard==nil` → 全 503；PUT 校验按 pydantic v2 近似（`enabled` 必填 lax bool；`cron` 必须 string 且 ≤120 runes；非法 body/非对象 → 422 `请求内容格式无效`；cron 非法 → 400 冻结文案）；refresh 202 `{"refreshing":true,"started":bool}`；GET 默认响应体与 Python 逐字节一致 |
| `GET /api/discovery/plugins`（B2 §4.6 / A5 §4.3#17 遗留 501） | `retiredPluginsHandler` | **410 Gone** + `{"detail":"Sakura 插件功能已下线"}` + `X-JavSP-Retired: sakura`（与 verif `/api/sakura/*` 一致）；无 `X-JavSP-Stub`；冻结表 AuthAdmin |
| `RankingCache(providers=...)` + `RegisterProvider` seam | `Service.AttachRankings` / `New(Deps{Rankings})` / `RegisterRoutes` | 经 `discovery.RankingCache.RegisterProvider` 注册；`/api/discovery/sources` 由 5 内置源变 5+5 源；`/api/discovery/rankings?source=javranking_*` 从 422（未知来源）转真实 chart；月度源按目录周期、未知月 422、缺失周期不可用；`/api/discovery/rankings/first-page`、`/api/discovery` 聚合经同一缓存 |

路由注册入口（PARTITION 约定 + 细粒度辅助）：
- `func RegisterRoutes(mux *http.ServeMux, deps Deps) *Service`：建服务（注册 provider）+ 挂 4 条路由。
- `(*Service).RegisterRoutes(mux)` / `RegisterRankingRoutes(mux)` / `RegisterRetiredRoutes(mux)`。
- `func RegisterRetiredRoutes(mux *http.ServeMux, guard GuardFunc)`：只挂 `/api/discovery/plugins` 410（与 verif 既有 javranking 路由零冲突的最小接线）。
- `registerPattern` 对已注册的相同 method+path 采用 recover 跳过（Go 1.22 `ServeMux.registerErr` 在修改路由树**之前**检查冲突并 panic，已核对 `server.go:2742-2783`）——`verif.RegisterRoutes` 已挂在同一 mux 时调用本包 `RegisterRoutes` 不会 panic，verif 保留 3 条 javranking 路由所有权，本包仍完成 provider 注册与 plugins 410 挂载，且重复调用幂等。

## 2. Parity 证据

### 2.1 CPython golden 重放（`testdata/python_golden.json`，54674 字节，sha256 `810aeceb5b9005501bef2ccaaa3e4475eada1e3dfd7c191bd3f9db8de764995f`）

`testdata/gen_python_golden.py` 由 CPython 3.12.10 导入 `javsp_web.javranking` 实跑生成（`python go/internal/javranking/testdata/gen_python_golden.py` 可重复生成同字节文件）。Go 测试 `python_golden_test.go` 逐项重放并与 Python 输出比对：

| golden 段 | 例数 | Go 断言 |
|---|---:|---|
| `parse_table` | 20 | 行数、7 字段逐值（含 source/source_url/title/rank）或错误文案逐字 |
| `month_period` | 10 | 严格 YYYY-MM（None/非法/类型） |
| `parse_month_index` | 5 | 月份列表（倒序去重）或错误文案 |
| `normalize_number` | 16 | `valid_code` + `normalize_number`（全角、FC2-PPV、Heydouga、空白、大小写、None/数字） |
| `cover_url` | 22 | 接受/拒绝与返回原串（协议、userinfo、端口、query/fragment、子域、大小写、jdb） |
| `parse_board_covers` | 13 | map 全等（坏 JSON、非 list、videoId int/bool/0/float、覆盖顺序、两 script、typed script） |
| `parse_video_detail` | 24 | code/cover 或冻结错误（class token、注释、charref 十进制/hex、引号/无引号、大小写、重复 class、自闭合/未闭合、ld+json 5 例） |
| `parse_awarded_ids` | 5 | 100 ids 顺序或错误（99、重复、多余文本、缺 canonical） |
| `schedule_settings` | 4 | `pyjson.DumpString(Settings())` 与 Python `json.dumps(settings, ensure_ascii=False, separators=(',',':'))` **逐字节相等**（含 `next_run_at:"2026-12-21T04:20+00:00"`，注入 UTC 时钟） |
| `sync_run` | 2 | 手动刷新全成 4/4 与 awarded 失败 3/4：message、results/errors 键顺序与值、settings 紧凑 JSON、落盘 `javranking-schedule.json` 字节（Linux LF）全等 |
| `json_files` | 3 | `writeJSONFile` 输出与 Python `json.dumps(..., ensure_ascii=False, indent=2)` 字节相等（months / 空 months / schedule）；空列表内联 `[]` 一致 |

### 2.2 TDD 行为测试（对应 `tests/test_javranking.py` 场景）

`go test -count=1 -v ./internal/javranking` → **55 PASS，0 SKIP，0 FAIL**：

- **固定/月度表**：4 板 sample、全角+去重+空 title+无 video、月度缺位 rank、月度 slug 不匹配拒绝、未知 slug 回落 `javranking_<slug>`、缺 canonical/表头/空表/无效超一成/rank 0 负数非数字/乱序 rank/两列行/双竖线/分隔符变体/空行截断（golden 20 例，行为测试再锁关键中文文案）。
- **上限/下限/封面/受赏**：dmm_weekly 1 条 → `至少 70`；films JSON 封面 + 坏封面页不废榜（请求 URL 顺序 `*.md` → `*/`）；legacy awarded 缓存补抓一次并重写 dict 条目；坏详情（key 50 空 `<p>`）→ `缺少唯一有效番号`；重复番号/无效缓存条目（坏条目丢弃后补抓）fail-closed；99 链接 → `链接数量异常`；awarded 站点级 `.md` + `/videos/<id>/` 101 请求、首页 100 条（rank 1/100）且缓存文件可读。
- **月度目录**：持久化/TTL/失败负缓存（61s 后重试失败不再每请求重试）/重启复用/空或坏 months/布尔 timestamp 不信任（60.5s 重抓）/refresh 绕 TTL/nil fetch 离线/latest 跨年、缺月、空。
- **provider seam（真实 `discovery.RankingCache`）**：`sources` 含月度动态 periods（`['2026-11','2026-10']`, default `2026-11`）与 `source:period` 缓存键；未知/非法月 selection error（422 类）fetch 前拒绝；直接 `provider.Fetch(...,'2026-09')` → SourceError `没有该月份`；`provider.URL` 月度/非法周期；4 板共享缓存（顺序 `dmm_weekly,weekly_hot,javlibrary,awarded`，periods `all`，source_url 为 board page，封面来自 films JSON，awarded 100 条封面来自详情 ld+json）；缓存 TTL 命中、空响应 stale 保留旧榜（error 含 `未收到该榜`、items/fetched_at 不变）、refresh 504 stale、重启后 stale 仍保留 items；6 并发读月度榜目录与榜单各只抓 1 次、缓存文件含 `javranking_dmm_monthly:2026-11`；awarded 站点级 URL 经缓存（101 请求，缓存文件 `javranking-awarded.json` 写入）。
- **同步/调度**：禁用或非命中分钟不提交；命中分钟 claim 一次（4 板 `refresh=true`、`last_run_key`、`last_result` 含 `已刷新 4/4`、`last_run_at` 非空）；手动刷新单板失败保留 3/4 + `last_failed` 含 `来源超时`；运行中二次 RefreshAll 拒绝 + `refreshing` 翻转；非法 cron 400 文案；空 cron 回默认、空白串非法；保留未知键且键序 `custom,enabled,cron`；月度只刷当前或最新月（`2026-11`→`2027-01`→`2026-10` 跨年/缺月）；无 monthly 跳过月源；目录为空 → 月源 error `JavRanking 目录未列出 DMM 月度榜单` + 精确 message/last_failed。
- **路由/下线/接线**：4 条路由与 `httpsrv.Routes()` 冻结表 method/path/auth 全等；GET 默认体逐字节 = Python；PUT 非法 cron → 400 冻结文案、合法 → 200 且 `next_run_at=2026-12-21T04:20+00:00`、落盘文件与 Python golden 字节相等、空 cron 回默认、空白 cron 400、8 种 422 校验（缺 enabled/非 bool/null/cron 数字/null/121 字符/非对象/非 JSON）；refresh 202 `started=true/false` 精确体；`/api/discovery/plugins` 410 + detail + `X-JavSP-Retired: sakura` 无 stub；守卫 401/403（admin-only schedule/plugins、user refresh）；unwired 全部 503；`RegisterRoutes(mux, Deps{Rankings})` → cache.Sources 5+5、weekly/monthly chart 真实 items/封面、selection error、共享缓存文件键；最小接线（`New`+`RegisterRetiredRoutes`）与「verif 已注册 3 条后再调本包 `RegisterRoutes`」均不 panic/不覆盖 verif/重复调用幂等。
- **HTTP 层**：`readText` 头（Accept/UA/GET）、BOM 去除、`text/plain` 接受 markdown、302（不跟重定向）/404、Content-Type 拒绝文案、2MiB 边界（恰好通过/超 1 字节拒绝）、无效 UTF-8 非 JavRankingError、transport 错误映射（ConnectTimeout/ReadTimeout/SSLError/ConnectionError/body 读错误）、`requestHost` netloc/userinfo 回落、默认 client 共享 + `CheckRedirect == ErrUseLastResponse`。

## 3. Wiring 说明（供整合轮，不改 verif 即可接线）

```go
// go/internal/wire/app.go：新增字段
app.JavRanking = javranking.RegisterRoutes(outer, javranking.Deps{
    DataDir: opts.DataDir,
    Guard:   app.guard,
    Rankings: app.Rankings, // A4 RankingCache：New 内通过 RegisterProvider 注册 provider
    // 可选：FetchMarkdown/FetchHTML/MonthsFetch（默认 discovery.Client 4s/10s 不跟重定向 trust_env）
    // 可选：AwardedCachePath/MonthsPath/SchedulePath/Now/Clock/Sleep/Sync/Provider/Monthly
})
```

- 一行即完成 ① provider 经 B2 seam 注册（`/api/discovery/sources` 多 5 个 javranking 源；`/api/discovery/rankings?source=javranking_*` 与 `/api/discovery` 聚合读真实榜单）② `/api/discovery/plugins` 410 ③ 3 条 javranking 路由按「已注册者优先」不 panic（verif 既有注册保留）。
- **月度刷新目标**：若保留 verif 的 schedule/refresh 路由与 `verif.JavRankingSync`，请给 `verif.Deps` 注入 `MonthlyIndexFetch: javranking.FetchMarkdown`（当前 wire §3.5 为 nil → 月度榜不在 verif 刷新目标里；provider 自身仍按 `MonthlyCatalog` 暴露月度周期并支持按需读取/刷新）。若改由本包接管刷新：本包 `Schedule`/`Refresh` handler 与 `Sync.Tick(now)` 已按 Python 契约完整实现并测，协调者需替换 verif 那 3 条注册（并更新 verif 测试），否则无需改动。
- **调度 tick**：wire §3.3 已有 `verif.JavRanking.Tick(time.Now())`（周期 `tasks.JavrankingInterval=10s`）；若切到本包则改为 `app.JavRanking.Sync.Tick(time.Now())`（同样按 cron 分钟 claim，`last_run_key` 防重）。
- 数据文件路径（DataDir 下，与 Python `storage.DATA_DIR` 同名）：`javranking-awarded.json`、`javranking-months.json`、`javranking-schedule.json`；榜单缓存沿用 `data/rankings-cache.json` 的 `javranking_<list>:all` 与 `javranking_dmm_monthly:<YYYY-MM>` 键。

## 4. 诚实限制 / 已知偏差

1. **`MonthlyCatalog.Months` 错误吞并范围**：Python 仅 catch `JavRankingError`（其它异常上抛）；Go 把目录 fetch 的任何错误都按「目录不可用」负缓存（签名无 error 返回）。默认 HTTP fetcher 恒返回 `*Error`，生产语义一致；仅注入非 `*Error` 的测试桩有差别。
2. **`JavRankingSync` Go 形状**：`Tick` 返回 `bool`（Python 返回 future/None）；`Wait` 返回 `*RunResult{Key,Results,Errors,Message}`（Python dict）；`Settings` 用结构体（JSON 键序/值与 Python golden 逐字节一致）。行为（每分钟 claim、并发拒绝、结果顺序、落盘）一致。
3. **requests 异常类名映射是近似**：Go 按 net 错误特征映射为 `ConnectTimeout`/`ReadTimeout`/`SSLError`/`ConnectionError`、URL 构建失败 → `InvalidURL`；Python 真实网络故障可能还有其它 requests 子类名。文案骨架 `无法读取 {netloc}（…）` 一致。
4. **NFKC 子集**：仅全角 ASCII（U+FF01–U+FF5E）与表意空格（U+3000）；①、半角片假名等未映射（此类字符本身不满足 `valid_code` ASCII 语法，实际数据不受影响）。
5. **HTML tokenizer 为 HTMLParser 子集**：覆盖本站详情页用到的标签/属性/注释/charref（`html.UnescapeString`，HTML5 命名实体 + numeric）/script·style raw text/未闭合标签缓冲/`<>` 与裸 `<` 文本；未做 CDATA/doctype 内部语义与 `<template>` 等特殊上下文。26 个 Python 详情夹具逐项一致。
6. **落盘实现**：`writeJSONFile` 用 `sidecar.WriteFileAtomic`（CreateTemp+fsync+rename）而非 Python `.tmp` 替换；内容字节一致（LF）。Windows 上 Python `Path.write_text` 会把换行翻 CRLF 而 Go 恒 LF，生产（Linux/Docker）两者均 LF，golden 以 LF 为准（生成器归一化）。
7. **`神作榜影片 X 的番号无效，保留旧榜` 分支**：实现照搬但正常路径不可达（`_awarded_cache` 已用 `valid_code` 过滤，坏条目会触发补抓），与 Python 相同；行为测试覆盖的是「坏缓存条目丢弃并补抓一次」。
8. **`registerPattern` 依赖 Go 1.22 ServeMux 冲突检查先于树修改**（已核对 `server.go:2742-2783`）；升级 Go 版本需复跑 `TestRegisterRoutesComposesWithExistingVerifRegistrations`。
9. **本机无法跑 `-race`**：Windows 无 cgo 工具链（`go: -race requires cgo`）。并发路径由互斥记录器的并发用例 + `-count=3` 复跑覆盖；阶段 B CI 可用 `CGO_ENABLED=1 go test -race ./internal/javranking` 补跑。
10. **未做真实外网联调**（未请求 javranking.cc）：HTTP 语义用注入 fetcher + fake RoundTripper 覆盖；站点结构变化由 canonical / 表头 / 阈值 fail-closed 兜底（同 Python）。
11. **PUT body 校验为 pydantic v2 近似**：`enabled` 必填 lax bool（true/false/0/1/t/f/y/n/yes/no/on/off 字符串）；`cron` 必须 string ≤120 runes；422 体为既定 `{"detail":"请求内容格式无效"}`（wire/B2 约定，不是 pydantic 明细数组）；cron 空白串经 `configure` strip 后为空 → 400（Python 同）。
12. **只读数据目录**：`JavRankingSync` 写入失败静默保持内存态（Python `_write` 会抛 OSError）；`MonthlyCatalog`/awarded cache 与 Python 一样静默。`AttachRankings` 只在同一 `*Service` 内对同一 cache 去重（多次调用 `RegisterProvider` 不同 service 会追加重复 provider；`Sources()` 按 id 去重、`provided()` 取首个，功能不受影响，wire 只装配一次）。
13. **`GET /api/discovery/plugins`** 410 带 `X-JavSP-Retired: sakura`（与 verif `/api/sakura/*` 一致）；`httpsrv` stub 兜底与冻结路由表未改。

## 5. 组合验证输出（本机实测）

```text
$ cd go
$ gofmt -l ./internal/javranking
（无输出）

$ go vet ./...
（无输出）

$ go test -count=1 ./...
?   	javsp-go	[no test files]
?   	javsp-go/internal/contracts	[no test files]
ok  	javsp-go/internal/artwork	19.481s
ok  	javsp-go/internal/contracts/pyjson	0.087s
ok  	javsp-go/internal/crawlerconfig	2.879s
ok  	javsp-go/internal/discovery	1.560s
ok  	javsp-go/internal/fnos	29.555s
ok  	javsp-go/internal/httpsrv	4.129s
ok  	javsp-go/internal/imagesearch	2.875s
ok  	javsp-go/internal/imaging	0.889s
ok  	javsp-go/internal/javranking	5.311s
ok  	javsp-go/internal/sidecar	2.872s
ok  	javsp-go/internal/tasks	8.519s
ok  	javsp-go/internal/taskscan	8.785s
ok  	javsp-go/internal/verif	0.789s
ok  	javsp-go/internal/wire	7.478s

$ go test -count=1 -v ./internal/javranking | grep -c '^--- PASS'
55
$ go test -count=3 ./internal/javranking
ok  	javsp-go/internal/javranking	6.0s（3 轮稳定）

$ GOOS=linux CGO_ENABLED=0 go build ./...
（exit 0）
$ GOOS=linux CGO_ENABLED=0 go test -c -o /tmp/jr.test ./internal/javranking
（exit 0）

$ go test -count=1 -race ./internal/javranking
go: -race requires cgo; enable cgo by setting CGO_ENABLED=1   # 本机无 cgo，见 §4.9

$ python go/internal/javranking/testdata/gen_python_golden.py
wrote .../go/internal/javranking/testdata/python_golden.json 54674
```

复跑：`cd go && go test -count=1 -v ./internal/javranking`；重新生成 golden：`python go/internal/javranking/testdata/gen_python_golden.py`（需 CPython 3.12 + `requests`/`croniter`，即 `requirements.txt` 环境）。

## 6. 文件清单（全部在 `go/internal/javranking/` 新目录内）

| 文件 | 内容 |
|---|---|
| `constants.go` | 包注释、冻结常量、可 patch 测试旋钮（`MinItems/MonthlyMinItems/DetailDelaySeconds/MonthsTTL`）、`Board`/`Boards`/`BoardBySlug`/`BoardByID`/`SourceID`/`Sources()`、全部 Python 正则（month/link/code/awarded/video/cover/films-json/ld-json/table separator） |
| `parse.go` | `Error`/`IsError`、`splitLines`（Python 全行边界）、月度/URL 辅助、`ParseMonthIndex`、`ValidCode`/`NormalizeNumber`/NFKC 子集、`CoverURL`/`ParseBoardCovers`/`jsonLDCover`、`ParseTable`、HTML tokenizer + `ParseVideoDetail`/`ParseVideoCode`、`ParseAwardedIDs`、awarded cache 读写、`FetchAwardedItems`（并发）、`FetchBoard`/`FetchItems`、`readOrderedJSON` |
| `fetch.go` | `FetchMarkdown`/`FetchHTML`/`readText`（requests 等价 client、头/状态/类型/2MiB/BOM/UTF-8/异常名映射）、`requestHost` |
| `fsutil.go` | `writeJSONFile`（pyjson pretty + `sidecar.WriteFileAtomic`，对齐 `storage._write_json`） |
| `catalog.go` | `MonthlyCatalog`（持久化/TTL/负缓存/最新月）、`FetchMonthIndex`、`LatestMonth` |
| `provider.go` | `Provider`/`ProviderConfig`/`NewProvider`（`discovery.RankingProvider`：`Sources/Fetch/URL`） |
| `sync.go` | `RankingCacheReader`、`ScheduleSettings`、`RunResult`、`JavRankingSync`（settings/configure/tick/refreshAll/wait/run）、`strFieldOr`/`pyStr`/`randomHex` |
| `routes.go` | `GuardFunc`/`Deps`/`Service`/`New`/`AttachRankings`/`RegisterRoutes`/`RegisterRankingRoutes`/`RegisterRetiredRoutes`/`registerPattern`/`retiredPluginsHandler`/`scheduleHandler`/`refreshHandler`/`lenientBool`/`decodeBodyMap` |
| `python_golden_test.go` | CPython golden 重放（parse_table/month_period/month_index/normalize/cover/films/detail/awarded/schedule settings/sync run/json file 字节） |
| `parse_test.go` | 常量/板表、月度辅助与 URL、下限拒截断、films 封面 + 封页失败、awarded 并发缓存/legacy 补抓/坏详情/重复与坏缓存 fail-closed、latest 跨年缺月 |
| `monthly_test.go` | 月度表来源/缺位、月度 board URL/min/covers/非法周期、目录持久化/TTL/负缓存/重启复用/refresh 绕 TTL/坏文件/bool timestamp、`FetchMonthIndex` |
| `provider_test.go` | provider 注册动态月份与缓存键、4 板共享缓存与封面、未知周期 fetch 前拒绝、TTL/空响应/504/重启 stale、6 并发单次抓取、awarded 站点级 URL + 缓存 |
| `sync_test.go` | 禁用/不匹配/claim 一次、手动刷新单板失败、并发拒绝、非法/空白/空 cron、未知键保序、月度只刷当前或最新月、无 monthly、目录缺失错误 |
| `routes_test.go` | 冻结表对齐、schedule GET 字节 + PUT 400/422 + 持久化字节、refresh 202/并发、plugins 410 头/detail、401/403/503、RegisterRoutes 接入真实 RankingCache 全链路、最小接线、与 verif 既有注册组合/幂等 |
| `fetch_test.go` | `readText` 头/BOM/类型/状态/2MiB/UTF-8、transport 错误映射、`requestHost`、默认 client 行为 |
| `helpers_test.go` | 测试夹具构造器（markdown/awarded/detail/board_page/month_index）、`recordingFetcher`（并发安全）、`setMinItems/setMonthlyMin/setDetailDelay`、raw 读写 |
| `testdata/gen_python_golden.py` | CPython golden 生成器（相对路径定位仓库根，输出 LF/UTF-8，UTF 时钟注入，Windows CRLF 归一化） |
| `testdata/python_golden.json` | 54674 字节 golden（LF；sha256 见 §2.1） |
| `REPORT.md` | 本报告 |

## 7. CI 修复（task_cc4d3b13854e）：测试卫生，消除 TempDir cleanup 竞态

- 基线：fetch + merge `origin/go@c6ccc267`（含本包 B4d 已入 dev 的 `cbe70e34` 与 B5–B8 变更）；本分支 `cruz0407/189-b4d` 现基于 `c6ccc267`。**只改了 `go/internal/javranking/*_test.go` + 本报告**（生产代码零改动；其余包未动）。
- CI run 49972188132 Go/cgo stage 唯一失败：`internal/javranking TestRefreshEndpointAndRetiredPluginsRoute` → `testing.go:1231: TempDir RemoveAll cleanup: unlinkat /tmp/TestRefresh.../001: directory not empty`。
- 根因：该测试末尾 `state.role = "operator"` 的 `POST /api/discovery/javranking/refresh` 通过 AuthUser 冻结守卫进入 handler → `RefreshAll()` 启动 `JavRankingSync._run` goroutine，向 `DataDir`（`t.TempDir()`）写 `javranking-schedule.json`（`last_run_at/last_result/last_failed`）；测试未等这次刷新就返回，`t.TempDir()` cleanup 的 `RemoveAll` 与 goroutine 的 `WriteFileAtomic`（临时文件 + rename + 目录 fsync）竞态 → 目录非空。
- 修复（确定性等待，不靠时间/重试）：
  - `helpers_test.go` 新增 `waitForSyncIdle(t, sync)`（`sync.Wait(10s)`；超时且仍 `running` → `t.Errorf`）、`newTestSync(t, ...)`（构造即注册 `t.Cleanup` 等待）、`trackServiceSync(t, service)`（cleanup 时解析 `service.Sync`，支持测试中途替换 Sync）。`t.Cleanup` 为 LIFO，且在 `t.TempDir()` 之后注册 → 等待先于 `RemoveAll` 执行。
  - `routes_test.go`：全部 `New(...)`/`RegisterRoutes(...)` 服务挂 `trackServiceSync`；`TestRefreshEndpointAndRetiredPluginsRoute` 的 operator refresh 改为精确断言 `202 {"refreshing":true,"started":true}` 后显式 `Wait(3s)`，并断言落盘 schedule 已含 `last_result`/`已刷新 4/4`（证明第二次异步写在测试体内完成）；cleanup 作兜底。
  - `sync_test.go` / `python_golden_test.go` / `routes_test.go` 全部 `NewJavRankingSync` 调用改走 `newTestSync(t, ...)`。
  - `JavRankingSync.Wait` 返回时 `run` 的 `writeLocked`（完整 `sidecar.WriteFileAtomic`）已完成且 `done` 已关闭，故等待之后不再存在对 TempDir 的写。
- 验证（本机 Windows 沙箱；无 WSL/Docker/gcc，无法真正执行 Linux `CGO_ENABLED=1 go test`）：
  ```text
  $ gofmt -l ./internal/javranking            # 无输出
  $ go vet ./...                              # 无输出
  $ go test -count=200 -run 'TestRefreshEndpointAndRetiredPluginsRoute|TestManualRefreshKeepsOtherBoardsWhenOneFails|TestCronClaimRunsFourBoardsOncePerMinute|TestSchedulerRefreshesOnlyCurrentOrLatestMonth|TestRefreshAllRejectsConcurrentRun|TestSyncRunParityWithPython' ./internal/javranking
  ok  javsp-go/internal/javranking  18.474s
  $ go test -count=10 ./internal/javranking   # ok 11.202s（10 轮全绿）
  $ go test -count=1 ./...                    # 全部包 ok（含 origin/go 新增 aichat/downloaders/fnosdb/mediaservers/pathbrowse/presets/profile）
  $ GOOS=linux CGO_ENABLED=0 go build ./...   # exit 0
  $ GOOS=linux CGO_ENABLED=0 go test -c -o /tmp/jr.test ./internal/javranking  # exit 0
  ```
  `-race` 与 Linux cgo 实跑留给 CI 复跑确认（修复不依赖调度时序：测试结束前已无任何在跑 sync goroutine）。
- 本轮改动文件：`go/internal/javranking/helpers_test.go`、`routes_test.go`、`sync_test.go`、`python_golden_test.go`、`REPORT.md`。