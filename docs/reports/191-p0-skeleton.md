# 191·P0 契约与骨架交付报告（纯 Go，无 python_bridge）

- 分支：`cruz0407/191-p0`（从 `origin/go-full@23c05ab` 建）
- 基线：`23c05ab`（docs(191): 业主决策纯 Go）
- 范围：只改 `go/`、`go/go.mod`、测试与报告；**不合 main/go**，**无 python_bridge**，**无 L2 Python 桥接**。
- 模型：deepseek-official/deepseek-flash

## 1. 交付内容

### 1.1 `go/internal/provider`（契约/注册/聚合/解析）
- `movieinfo.go`：`MovieInfo` 冻结字段 + `ToMap` / `FromMap` / `FromJSON` / `UnmarshalJSON` / `MarshalOrderedJSON` / `DeepCopy`。可空 Python `None` 用指针区分 null 与 `""`；`score/duration` 保持字符串；`uncensored` 三态 `*bool`；**显式动态键** `covers/big_covers/field_sources/preview_pic_groups`，并用 presence 位保留显式 null/空值键。JSON 键名/顺序对齐 Python `vars(MovieInfo)`（`MovieInfoFieldOrder`）。
- `errors.go`：`Kind*`（not_found/duplicate/blocked/challenge_required/manual_deferred/permission/credential/website/invalid_response/other/network）+ `CrawlError{Crawler,Kind,StatusCode,Retryable,Reason}`；`NotFoundError`/`DuplicateError` 文案逐字对齐 Python；`Unwrap` 保留底层传输错误供 health 细分；`HealthStatus()` 直接走 crawlkit 词表。
- `registry.go`：显式 `Register` / `RegisterAll`（原子校验）/ `Range`（排序、懒实例化）/ `RegisterProvider` / `SetDeps`；`BuiltInNames` 20 站清单与 `crawlerconfig.BuiltInPaths` 对齐；复用 `crawlerconfig.ValidCrawlerName/RetiredCrawlers/CrawlerSite`；无 `init()` 自动注册。接口：`Provider/MovieParser/Searcher/URLProvider/CopySupport/Hardworker/Prober/ImageOnly/RawRetryOne`。
- `aggregate.go`：`info_summary` 纯函数端口——javdb genre 固定优先、去标题尾部女优、按配置优先级逐字段空填（属性按 Python `dir()` 字母序）、cover/big_cover 累积去重、`preview_pics` candidate 归一化与 `preview_pic_groups`、`uncensored` 三态、`respect_site_avid` 多数票、`use_javdb_cover(yes/no/fallback)`、硬字幕/无码 genre、女优别名归一、`required_keys` 中文报错文案、`field_sources`、可选 AVMOO artwork 回退。
- `resolve.go`：`MigrateSelection` / `MigrateSelectionMap`（退役名替换、不可用丢弃、去重、同 site 只留第一个、warning 去重排序）与 `ResolveSource` / `SourceChoiceMap` 薄封装 `crawlerconfig`；`SourceChoicesFromEnv` / `DisabledFromEnv` 读取冻结 env。

### 1.2 `go/internal/crawlkit`（通用抓取基础，无站点知识）
- `client.go`：`ClientFactory`（timeout/retry/黑名单 `{400,401,403,404,410,429}`/TLS 不重试/独立 cookiejar/显式代理/**默认 trust_env=False 忽略环境代理**）；`GetWithMirrorFallback` 仅 TLS 证书失败时从配置镜像回退到 canonical HTTPS（不 `InsecureSkipVerify`）；响应体 16MB 上限；`HTTPStatusError` 保留 body/headers 供 403 证据分类。
- `challenge.go`：`IsChallenge` 严格对齐 `flaresolverr.is_challenge`（429 永不算挑战、`cf-mitigated: challenge`、title+marker）；`DetectChallenge` 合并 javinizer 高置信标记（`cf_chl_`/`cf-challenge`/`enable javascript...`/`checking your browser...`/`cf-error-details`/`challenge-platform`）；`ChallengeEvidence` 对齐 sidecar health 正则。
- `healthclass.go`：完整 port `web/health.py`：`ClassifyResponse` / `ClassifyReason` / `ClassifyException` / `EventStatus` / 词表与 severity/failure 集（与 `sidecar.health` 逐表断言一致）；`SanitizeReason` 复用 sidecar。
- `budget.go`：`RoundBudget`（`retry*timeout + 2*(fs_timeout+15) + 2*(manual_timeout+5)`）、`WithNetworkDeadline` / `RemainingSeconds` / `RequestTimeout`（connect cap 10s）/ `DeadlineSleep`。
- `download.go`：Referer 默认 URL 根、`arzon` 特判 `https://www.arzon.jp/`、图片 32MB / 其它 512MB、120s deadline、Content-Length 上限与截断校验、图片后缀校验（content-type、占位图 URL、min_side=8、6400 万像素、完整解码）、原子临时文件 + rename、非 http 本地镜像拷贝分支。
- `html.go`：goquery 解析/`First`/`FirstByClass`/`FirstText`/`Attr`、`ClassXPath` 字符串逐字对齐 Python、EUC-JP/Shift_JIS 解码（`x/text/encoding/japanese`）、`URLJoin`、`BaseURL`/`MakeLinksAbsolute`。
- `cookies.go`：`CookieStore` 读取 CookieCloud 快照（mtime 缓存、缺失/坏文件同 Python 返回空、normalize 复用 `sidecar.NormalizeCookiePairs`）、域后缀匹配/长域覆盖、`BrowserPayload`、`SitePool`（`pop()` 取末项/按站点域轮换）。
- `fs.go`：FlareSolverr HTTP 端口（endpoint/proxy 校验复用 sidecar、payload cookie 过滤/cf_clearance 透传开关、挑战/登录/权限/429/空页错误映射、`/` health）；人工浏览器 HTTP 端口（127.0.0.1 fetch/result 轮询、token 头、跨站隔离、挑战复检、`Page` 会话复用）。
- `config.go`：`LoadConfigView`/`NetworkSettings`/`CrawlerSettings` 与 `KnownConfigKeys` + `WalkConfigKeys`/`ConfigKeyCovered`，覆盖 vendor `config.yml` 全部键（动态 selection/proxy_free/engine 字段单独校验）。

### 1.3 `go/internal/crawler`（运行器/事件/健康，无 python_bridge）
- `runner.go`：每源 goroutine、单轮绝对 deadline、重试（仅网络/可重试错误，黑名单/TLS 不重试，`RawRetryOne` 强制 retry=1）、成功先 `DeepCopy` 再发布快照、超时后关闭 scope 抑制迟到事件/发布、`timeout` 事件与 `concurrent` 计数、skip env/文件与原因、`cid_with_dvdid` 双源及“仅全 cid 源无 title 才回退”、javlib 人工验证 deferral gate（`AuthorizeManual(ctx)`）、panic recover。结果 `RoundResult` 保序。
- `events.go`：`JAVSP_PROGRESS` 常量集中（stage/status/field 名）、有序 JSON 行输出（`ensure_ascii=False`/紧凑分隔符/不转义 HTML）、`EventScope` 截止/关闭语义、`ParseEventLine`、`JAVSP_PROGRESS` 开关。
- `health.go`：复用 `sidecar.HealthService`，事件/行 → `sidecar.CrawlerEvent` 记录健康与熔断（running/retrying 忽略，skipped 仅记 last_skipped_at）。

### 1.4 命令 `javsp-go crawl-one`
- `go/internal/crawlone` + `go/main.go` 分发：`javsp-go crawl-one --crawler X --dvdid Y [--timeout 10] [--retry 3]`。只读调试，不写任务/NFO/图片/skip 文件，不打印 Cookie/代理凭据；成功输出有序 MovieInfo JSON，CrawlError 打印 kind/health/reason；P0 站点尚未实现，未注册 provider 时明确返回退出码 2（`Go provider 尚未实现或未注册`）。

### 1.5 `go.mod` 最小新增
- 新增：`github.com/PuerkitoBio/goquery v1.9.2` + `github.com/andybalholm/cascadia v1.3.2`（间接）；`x/text/encoding/japanese` 复用已有 `golang.org/x/text v0.21.0`；重试客户端自写（约 30 行，无 retryablehttp）；未引 `utls/tls-client/chromedp/rod/goimagehash`。`go 1.22` 未升级工具链。

## 2. Parity 与测试（CI 零外网：httptest/fixture）

1. **Python golden 重录**：`go/internal/provider/testdata/record_python_goldens.py` 用当前 `vendor/JavSP` 逐例实跑 81 个旧 fixture 的 crawler/id，产物：
   - `testdata/golden/*.json`：**37/81 成功重录**（jav321 5/5、javbus 10/11、airav 8/10、avwiki 2/3、fanza 4/8、dl_getchu 2/4、gyutto 1/2、fc2 1/2、javmenu 4/5 等）。
   - `testdata/golden_manifest.json`：81 条逐例记录成功/失败原因；失败 44 例为当前线上真实行为（`MovieNotFoundError` 21、`ValueError` 11 多为 javdb CF/页面结构、`WebsiteError` 8 多为 javlib 需浏览器、`SiteBlocked` 4 地区限制等），旧 fixture 不再冒充新基准。
   - `testdata/legacy/`：旧 81 fixture 仅作历史形状/回写回归；`TestAll81GoldenLoadAndWriteDontLoseFields` 覆盖 81 例载入/回写不丢字段（旧文件 `注` 非字段注释键按 Python `load` 语义忽略；一条 legacy `genre:""` 兼容为空）。
   - `TestFreshGoldenLoadAndWriteRoundTrip` 断言 37 个新 golden 键集合 = 当前 Python `vars(MovieInfo)`、值往返全等、`MarshalOrderedJSON` 键序为 Python 插入序；动态键/显式 null 往返独立测试。
2. **aggregate parity**：`testdata/record_python_aggregate.py` 从当前 Python AST 提取真实 `info_summary`/`resolve_alias`/`remove_trail_actor_in_title` 录制 8 个场景（字段优先级/javdb genre/cover 策略/respect_site_avid/uncensored 三态/别名归一/required_keys 报错/AVMOO 回退/preview_pics 归一与分组）到 `testdata/aggregate_cases.json`；Go `Aggregate` 逐场景与 Python 输出整 map 全等或报错文案全等。
3. **事件逐行等价**：`testdata/record_python_events.py` 用真实 Python `parallel_crawler` 录制 18 条流（success/not_found/duplicate/manual/blocked/challenge/credential/permission/website/invalid_response/http403/http404/retry_success/network_exhausted/timeout/skipped/skipped_reason/cid_with_dvdid）到 `go/internal/crawler/testdata/events/*.ndjson`；Go 测试对 17 个确定流**逐行字符串全等**，`cid_with_dvdid` 并发流做行集合等价 + 结果语义断言；timeout 场景额外验证迟到 parser 事件/发布被 scope 抑制。
4. **错误→health 表全绿**：`crawlkit/healthclass_test.go` + `provider/errors_test.go` 表驱动覆盖所有异常/HTTP/网络/浏览器错误 kind 与 403 证据升级、状态码词表、severity、sanitize 脱敏；词表映射与 `sidecar.health` 逐表 DeepEqual。
5. **config 键覆盖**：`crawlkit/config_test.go` 解析真实 vendor `config.yml`，遍历全部 leaf path 断言 `ConfigKeyCovered` 为真，并断言 `LoadConfigView` 的 network/crawler 默认值、proxy_free 自动补 javbus/javdb、selection 组顺序、`ToBudget` 结果。
6. **其他**：client 重试黑名单/TLS/镜像回退/trust_env/cookiejar；download Referer/大小/Content-Length/图片校验/deadline/本地拷贝；html EUC-JP/ClassXPath/urljoin；cookies 快照/域匹配/轮换；FlareSolverr/人工浏览器 local httptest 全错误映射；registry/resolve/runner/crawl-one 单测。

## 3. 验证命令（本机全绿）

```sh
cd go
GOTOOLCHAIN=local go test ./...        # 全部包 ok（含既有包）
GOTOOLCHAIN=local go vet ./...         # 无输出
GOTOOLCHAIN=local GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build ./...
```

- `go test ./...`：27 个包全绿（含新增 provider/crawlkit/crawler/crawlone）。
- `go vet ./...`：通过。
- Linux 交叉构建：通过。

## 4. 边界与后续

- 本批 P0 只落契约/骨架/通用抓取层/运行器/只读命令；20 站 Go 实现按 P1–P3 在 `internal/crawler/sites` 用 `provider.RegisterAll` 显式注册，P0 不注册任何站点（故 `crawl-one` 对真实站点名返回“尚未实现”）。
- 按业主裁决**不包含 python_bridge/L2 自定义 .py 支持**；`vendor/JavSP` 未删除（回退用），`crawlerconfig` 公开协议未改。
- 浏览器仅 HTTP 端口接 FlareSolverr 与现有 Python 人工浏览器；未引入 Go 浏览器/TLS 指纹依赖。
- 重录 golden 脚本需 `PYTHONPATH=vendor/JavSP` 与外网（仅重录用，Go 测试默认零外网）；重录失败清单已保留在 manifest，供后续站点修复/夜间 probe 对照。
