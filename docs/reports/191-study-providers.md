# 191·R1 研读报告：Go 刮削参考项目 + 全 Go provider 层设计（只读研究）

- 候选分支：`cruz0407/191-r1`（基线 `16571608`，与 `go-full` 相同；本报告只新增本文档，不改业务代码）
- 范围：只读研读 5 个参考项目 + 对照本仓库 `vendor/JavSP/javsp/web/*`（20 现役站点）、`javsp_web/crawler_resolution.py`、`vendor/JavSP/javsp/datatype.py`、`vendor/JavSP/javsp/config.py`、`go/internal/*` 已落地部分
- 研读方式：`git clone --depth 1` 到本地 `/tmp/refs/*` 逐文件读源码（引用的行号即 clone 后源码行号），并对照工作区文件行号；引用未注明日期的站点行为均为源码所写，不代表今天线上可用
- 结论先行：**「全 Go」可行，但边界必须定义成「Go 解析 + Go HTTP/重试/健康 + 保留外部浏览器与 Python 兼容层」。** 20 个现役站点中 15 个可以用纯 Go `net/http + goquery` 直接重写，5 个（javlibfix/javlib、jabusfix、javdbfix、fanza、fc2）的反爬/登录/地区语义需要 cookie 策略 + 外部 FlareSolverr/浏览器或人工接管服务；自定义 Python 刮削器（`data/crawlers/*.py`）、Sakura 插件、人工浏览器 UC/noVNC 在近期必须保留，Go 侧用桥接 agent 兼容。

---

## 0. 摘要（TL;DR，12 条）

1. `Icodezhan/JavSP-Go` **不是 Go 项目**，是上游 `Yuukiy/JavSP` 的 Python fork（`LICENSE` = GPL-3.0，README 仍挂 Anti-996 徽章）。它把网络层升级为「JavBus 浏览器头 + 年龄确认表单 POST、镜像证书失败回退官网、CookieCloud、400/401/403/404/410/429 不重试」。这些点与本仓库已实现部分高度重合，可直接对照做 parity 清单，但没有 Go 代码可抄。
2. `metatube-sdk-go`（Apache-2.0）是最成熟的 Go provider 框架：`provider/provider.go:13/30/46/85` 的 `Provider / MovieSearcher / MovieProvider / Fetcher` 接口 + `provider/factory.go:21` 泛型注册 + `engine/init.go:56/68` 初始化与 `Priority()<=0` 停用 + `engine/movie.go:90` 全 provider 并发搜索 + `engine/image.go:78` 人脸裁切 + `imageutil/*`（jpegn 兜底解码、goimagehash 相似度）+ `detector/detector.go`（pigo 人脸）+ `translate` 注册表 + `internal/envconfig`（`MT_MOVIE_PROVIDER_<name>__key` 环境变量覆盖）。32 个内置 provider（`engine/register.go`）+ 4 个 `experimental` build-tag provider（`engine/register_exp.go`）。
3. `javinizer-go`（MIT）是「大而全 Go 重写」范式：`internal/scraper/registration.go:24` 显式 `RegisterAll` 16 个 scraper；`internal/challengedetect/challenge.go:53` Cloudflare 挑战页检测（纯字符串、零内部依赖）；`internal/httpclient/*` 统一 resty 客户端工厂（proxy profiles / FlareSolverr / 头预设）；`internal/scrape/circuit_breaker.go:17/25` 熔断（连续 2 次 Unavailable → 60s 冷却半开）；`internal/scrape/errors.go` 失败种类优先级；`internal/models/scraper.go:245` Scraper 接口 + 可选能力接口（`URLHandler`/`ImageOnlyScraper`/`DownloadProxyResolver`/`ScraperQueryResolver`/`ContentIDResolver`/`HTMLParser`）；图片 `internal/imageutil/poster.go:27/47`（DMM `awsimgsrc` `ps.jpg` 探测、<600×800 回退裁封面）与 `poster.go/crop.go`（landscape 裁 47.2% / 方形居中裁 2:3）；NFO/组织/SQLite(goose) 全 Go。
4. `mediahome/javscrape`+`go-scrape`（Apache-2.0，2021 年停更）是「声明式规则」思路：TOML 规则（`rule/rule.go`、`templates/javbus.toml`）+ action 列表 + badger 缓存。可借鉴为未来「新站点免编译」的 recipe 方案，但其代码/规则已过时，不建议直接复用。
5. `Dyeink02/javflow`（MIT，Wails+Go）证明了两件事：(a) Go 桌面端可以不重造轮子——`wails-shell/go.mod:9` 直接 `require metatube-sdk-go v1.4.0`，`internal/librarymetadata/service.go:29` 内嵌 metatube engine 做媒体库刮削；(b) 反爬用 Go 原生 `chromedp` 做兜底是可行的——`internal/crawlrequest/browser_fallback.go:43` 的 `getPageWithBrowserFallback` 内含 UC 风格反检测脚本（`:101`）、屏蔽图片/字体/统计资源（`:112`）、JavBus 年龄确认勾选与按钮点击（`:129-140`）、验证通过后回收浏览器 cookie（`:154`），并有 `internal/antiblock/service.go:33/347` 抓取并持久化「防屏蔽地址」列表。它的 `internal/crawlexecution`（phases/state_machine/reconciliation）是 Go 侧跑步进度的好参考。
6. 本仓库 20 个现役站点（`crawler_sources.built_in_paths`，`crawler_sources.py:22`，排除 `RETIRED_CRAWLERS` 4 个与 `_SUPPORT_MODULES` 7 个）按主难度分档为 **易 13 / 中 3 / 难 4**（详见 §3）：易 13 个为纯静态 HTML/JSON、无 JS 挑战（`jav321fix, airavfix, avsox, avwiki, dl_getchu, gyutto, arzon, arzon_iv, fc2fan, fc2ppvdb, javmenu, njav, mgstage`）；中 3 个（`prestige, fanza, fc2`）静态为主但带年龄 cookie / GraphQL / 200 提示页 / 500=未找到等语义；难 4 个（`jabusfix, javdbfix, javlibfix, javlib`）带 Cloudflare 挑战、登录态、CookieCloud、镜像证书回退与人工验证。
7. 难度最集中的 4 个：`javlibfix`（Cloudflare + 登录/权限页 + 429 限流 + 镜像证书回退 + 人工验证 deferral gate + 多候选详情去重）、`javdbfix`（CF 挑战 → 换会话 ≤2 次/域 → 多候选域 → /login 判定 CredentialError → /pay 判定 SitePermissionError）、`jabusfix`（年龄确认页/登录页检测、CookieCloud 池轮换、镜像回退）、`fanza`（DMM GraphQL `api.video.dmm.co.jp/graphql` + 旧版 HTML 两套解析 + 地区封锁文案）。
8. Go 侧已有可直接复用的资产：`go/internal/crawlerconfig`（crawler 源注册、同名 built_in/custom 决策、停用 built-ins、复制能力 AST 扫描，parity `javsp_web/crawler_resolution.py`）、`go/internal/sidecar`（`ipc.go:259` 用 `python -m javsp -c config.yml` 拉起 worker；`health.go:87` 挑战正则与状态词表；`manual_browser.go:26` 人工浏览器预算常量冻结）、`go/internal/tasks`（`queue.go:400` 冻结环境变量）、`go/internal/artwork` + `go/internal/imaging`（图片解码/EXIF 自动转正/裁切/拼图/派生缓存/NFO 保留式编辑）、`go/internal/fnos`（trimmedia 事务与审计）、`go/internal/contracts`（`JAVSP_PROGRESS` NDJSON 契约 `contracts.go:43`）。
9. 全 Go provider 层应当是**新增包**（建议 `go/internal/provider` 契约 + `go/internal/crawler` 运行器/客户端/健康 + `go/internal/crawler/sites/*` 每站一包），**不改** `crawlerconfig` 冻结的 `/api/crawler-config*` 语义，**不改** `JAVSP_PROGRESS` 事件与 `JAVSP_WEB_SKIP_FILE` 协议，**不改** `JAVSP_*` 环境变量名。
10. 自定义刮削器兼容策略：推荐三层——L1 Go 内置 20 站；L2 `data/crawlers/*.py` 与复制/文案能力继续走 Python 桥接（Go 侧 `pythonProvider` 适配器，一次调用一个 JSON 往返，沿用 `crawler_sources.load_crawler` 与同名决策）；L3 未来声明式 recipe（YAML，javscrape 风格）。**不推荐**直接砍掉 Python 生态，也不建议把 `MovieTransaction`（组织事务）与 NFO 生成和 provider 重写捆在同一个批次。
11. 分批：P0 骨架与契约 → P1 10 个纯静态站 → P2 4 个 cookie/API 站 → P3 3 个 CF/登录/人工站（javlibfix/javdbfix/jabusfix）+ 浏览器外置 → P4 聚合/NFO/组织（独立立项）。每批以「golden JSON + httptest HTML 回放 + 错误/事件 parity」验收。
12. 最大风险是三点：**脱离上游自维护**（4 个 fix 站本就是本项目自研，Go 化后站点改版只能自己跟）、**纯 Go 无法解 JS 挑战**（必须保留 FlareSolverr/UC 浏览器，所以「全 Go」要接受「Go + 外部浏览器服务」边界）、**细节回归**（编码 euc-jp、POST 表单、Referer 特判、年龄 cookie 固定值、403/429/500 语义、重试黑名单、镜像证书回退、manual deferral gate）。

---

## 1. 参考项目研读

### 1.1 Icodezhan/JavSP-Go（实际是 Python fork，GPL-3.0）

**定位**：`README.md`：「本仓库基于 Yuukiy/JavSP…升级了网络抓取层」；`javsp/` 目录是 Python（`javsp/web/*.py` 24 个模块），没有 `go.mod`。

**网络层的关键改造（可对照清单）**
- `javsp/web/javbus.py:19-33`：`JAVBUS_HEADERS`（Chrome 124 UA + `Accept`/`Accept-Language`/`Upgrade-Insecure-Requests`）、`AGE_GATE_TITLE='Age Verification'`、`AGE_GATE_FORM={'Submit': '確認'}`；`:46-65` `confirm_age_verification()` 命中年龄页时 `POST` 表单一次。本仓库现采用 `dv=1` cookie（`vendor/JavSP/javsp/web/jabusfix.py:23`）——两条路都可，Go 实现建议 cookie 优先、表单兜底。
- `javsp/web/base.py:127-131`：403 且正文含 `>Just a moment...<` 直接 `SiteBlocked`（跳过 `raise_for_status` 的通用报错）。
- `javsp/__main__.py:111-141` `crawl_with_retry`：`:135` `SSLError` 或 400/401/403/404/410/429 **不再重试**；超时/连接错误才按 `network.retry` 重试。本仓库 `vendor/JavSP/javsp/__main__.py:172-186` 已等价实现（还额外加了 `health_status`）。
- `javsp/web/javdb.py`：`base_url.rstrip('/')` 修搜索地址双斜杠、镜像证书失败回退官网（本仓库 `web/mirrors.py` 更完整，另有 `canonical_movie_url` 处理镜像相对 href）。
- `javsp/web/jav321.py`：搜索结果空列表 → `MovieNotFoundError`（上游是 IndexError）。本仓库 `jav321fix.py:86-118` 已用 canonical/og:url/dropdown 三路 + GET `/video/{prefix}{number.zfill(5)}` 回退。
- README「证书错误以及 400/401/403/404/410/429 不再重试」「一部失败继续下一部」「可选 CookieCloud（`JAVSP_COOKIECLOUD_FILE`）」。

**可借鉴**：JavBus 年龄确认表单兜底；把「不重试状态码集合」写成显式常量并做单测；CookieCloud 文件路径走环境变量（我们已用）。
**不可借鉴**：它没有本仓库的 fix 层（airavfix/jabusfix/javdbfix/javlibfix/jav321fix 都不是它的代码），没有健康熔断、人工浏览器、noVNC、manual deferral gate；它的 `javbus.py` 等仍是单文件 XPath 直写，没有抽象层。
**许可**：GPL-3.0（与本仓库 `README.md:154` 声明的 GPL-3.0 + Anti-996 一致；抄代码需保留版权头并注意传染性）。

### 1.2 metatube-community/metatube-sdk-go（Apache-2.0）

**定位**：Go 编写的「元数据刮削 SDK + REST 服务」；`cmd/server` 是 gin 服务，`engine` 是编排，`provider/*` 是站点，`model`/`database` 是持久化，`imageutil`/`detector` 是图像管线，`translate` 是翻译。

**架构证据**
| 主题 | 证据（文件:行） | 要点 |
|---|---|---|
| 核心接口 | `provider/provider.go:13,30,46,85` | `Provider`(Name/Priority/Language/URL) → `MovieProvider`(NormalizeMovieID/ParseMovieIDFromURL/GetMovieInfoByID/ByURL) + 可选 `MovieSearcher`、`ActorProvider`；`Fetcher`；`RequestTimeoutSetter`/`ProxySetter`/`ConfigSetter` 能力接口 |
| 注册 | `provider/factory.go:21-45` | 泛型 `Register[T Provider](name, factory)`，按是否实现 `ActorProvider`/`MovieProvider` 分别登记两个 map；`Range*Factory` 迭代 |
| 初始化/配置 | `engine/init.go:56-122` | 遍历工厂实例化 → 注入全局 timeout/代理 → `applyProviderConfig` 覆盖 priority/proxy/timeout → `Priority()<=0` 即停用；同时建立 `host -> []provider` 反查表（`engine.go:114-141` `GetMovieProviderByURL` 按 host+path 前缀路由） |
| 配置来源 | `internal/envconfig/envconfig.go:20-80` | 全环境变量 `MT_PROVIDER_<NAME>__<KEY>` / `MT_MOVIE_PROVIDER_<NAME>__<KEY>`，大小写不敏感；名字含 `_`/`-` 双写兼容 |
| 并发搜索 | `engine/movie.go:90-147` | `searchMovieAll`：每 provider 一 goroutine + `respCh`，收集耗时与错误、失败不弃其它；`SearchMovieAll` 再聚合结果 |
| 错误语义 | `provider/errors.go:10-15` + `errors/errors.go` | `ErrInvalidID`(400)/`ErrInfoNotFound`(404)/`ErrInvalidURL`/`ErrKeyword`/`ErrProviderNotFound`/`ErrImageNotFound`；`errors.HTTPError{Code,Message}` 直通 HTTP 状态码 |
| HTTP 层 | `common/fetch/fetch.go:66-95,140-155` | `retryablehttp`（RetryMax=3、1s–3s 退避）+ `RaiseForStatus`（非 200 直接返回 typed error）+ 可选 cookie jar + 随机 UA；`WithHeader/WithReferer/WithCookies` 等 Option |
| provider 脚手架 | `provider/internal/scraper/scraper.go` + `option.go` | `Scraper` 为所有 provider 组合的 colly 封装：`WithDisableRedirects`（`ParseHTTPErrorResponse` + `ErrUseLastResponse`）、`WithCookies(url, cookies)`、`WithRandomUserAgent`、`WithLimit`；`AcceptHTML` 头帮助器 |
| 站点样例 | `provider/javbus/javbus.go:46-64` | JavBus 预置 cookie `dv=1, existmag=all, age=verified` + Referer + 禁止重定向；`OnXML` 分字段解析；封面缩略图通过 HEAD 探测存在性 |
| 图像管线 | `imageutil/crop.go:13,18-36`；`imageutil/hash.go:19-46`；`imageutil/decode.go:20-31`；`imageutil/resize.go` | `CropImagePosition(img, ratio, pos)` 通用比例裁切；`Similar()` 三哈希阈值（aHash<6/dHash<5/pHash<6，goimagehash）；解码遇 `jpeg.UnsupportedError` 回退 `jpegn`；`imaging.Resize` Lanczos |
| 人脸裁切 | `detector/detector.go:22-45,56-90`；`engine/image.go:78-90` | pigo 级联（maxImageWidth 650、minFaceSize 20、maxFaceSize=0.8W）；`GetImageByURL` 在 `auto=true` 时 `FindPrimaryFaceAxisRatio` 覆盖裁切位置；是否 auto 由 `common/number/number.go:70 RequiresFaceDetection`（无码/FC2/素人号段）决定 |
| 番号归一 | `common/number/number.go:16-45` | `Trim` 处理扩展名/域名/分集/fps/字幕/修复标签/厂商前缀，`IsUncensored/IsFC2/IsSpecial` |
| 模型/DB | `model/movie.go:14-113`；`database/database.go:47-95`；`engine/dbengine/*` | `MovieInfo{ID,Number,Title,Summary,Actors,ThumbURL,BigThumbURL,CoverURL,BigCoverURL,PreviewVideoURL,PreviewVideoHLSURL,PreviewImages,Maker,Label,Series,Genres,Score,Runtime,ReleaseDate}`，`IsValid()` 要求 ID/Number/Title/CoverURL/Provider/Homepage；sqlite(纯 Go glebarez)/postgres 由 DSN 选；gorm |
| 翻译 | `translate/translate.go:10-70` | `Translator` 接口 + 反射式 `Register` 注册表，`New(name, unmarshal)` |
| REST | `route/search.go:17-33`、`route/cache.go` | `q/provider/fallback` 查询参数；未指定 provider 即全量搜索；`Cache-Control` 中间件 |

**可借鉴**：能力接口拆分（`MovieProvider` 必需 + `MovieSearcher/URL/Proxy/Timeout/Config` 可选）、`Priority()<=0` 停用、按 host+path 反查 provider、`retryablehttp` + `RaiseForStatus`、`CropImagePosition` + 人脸裁切阈值、`number.Trim` 的番号归一规则、环境变量覆盖 per-provider 配置、`SearchMovieAll` 的「失败不弃其它」。
**不可借鉴**：它面向「按 ID/URL 拉单条」，没有我们 `parallel_crawler` 的「按分组跑多个 parse_data、同一轮共享 deadline、发布快照、javlib 人工验证 deferral」语义；它没有浏览器官网挑战（FlareSolverr 不在本仓库内）与 CookieCloud；它持久化用 gorm 与我们的 SQLite 契约不同；go.mod 依赖很重（gin/colly/gorm/sobek…）。
**许可**：Apache-2.0，与 GPL-3.0 兼容；参照实现请在文件头写明来源与许可证。

### 1.3 javinizer/javinizer-go（MIT）

**定位**：CLI/TUI/REST/Web/桌面（Wails）一体的 Go 重写（`docs/16-architecture.md` 的流水线：Scanner → Matcher → Scrapers → Aggregator → DB → Downloader → Organizer → NFO → Progress）。

**架构证据**
- **Scraper 契约**：`internal/models/scraper.go:245-275` `Name()/Search(ctx,id)/GetURL/IsEnabled/Config()/Close()`；可选接口 `ImageOnlyScraper`（只出图不单独算成功）、`URLHandler`（CanHandleURL/ExtractIDFromURL/ScrapeURL）、`DownloadProxyResolver`、`ScraperQueryResolver`、`ContentIDResolver(Ctx)`、`HTMLParser`（把解析与 HTTP 解耦，用 goquery.Document 做 fixture 测试）。
- **注册**：`internal/scraper/registration.go:24-42` 显式 `RegisterAll(reg)`（16 源：r18dev,dmm,javlibrary,javdb,javbus,mgstage,fc2,jav321,javstash,aventertainment,caribbeancom,dlgetchu,libredmm,tokyohot,xcity,avchannel）；`internal/scraperutil/*` 提供注册表 + 目录 + 模块接口 + 默认值/校验函数 + 选项。
- **配置**：`internal/scraperconfig/config.go`（ProxyConfig+profiles YAML/JSON 反序列化、拒绝旧字段、null profile 语义）；`docs/02-configuration.md`；`docs/08-migration-guide.md` 记录 v1/v2→v3 配置迁移策略（备份、手动重设）。
- **HTTP 客户端工厂**：`internal/httpclient/scraper_client.go:148` `BuildScraperClient` / `:195` `InitScraperClient`（失败回退直连）、`:59` `WithFlareSolverr()`（scraper 与全局同时启用才走 FS，初始化失败回退普通 resty）、`factory.go:77` `NewTransport`（http/https/socks5/socks5h + 认证代理；直连忽略环境代理）、`presets.go:8` `StandardHTMLHeaders()`、`referer.go`、`image_probe.go`。
- **挑战检测**：`internal/challengedetect/challenge.go:17-53` 高置信标记（`cf-browser-verification`、`cf_chl_`、`cf-challenge`、`enable javascript and cookies to continue`、`checking your browser before accessing`…）+ 标题佐证（`just a moment` / `attention required` / `one more step`）+ `cf-error-details` 签名 + `/cdn-cgi/challenge-platform/orchestrate/*` 路径解析；库被抽成零依赖叶子包，供 models 与 scraper 共用。
- **失败语义/熔断**：`internal/scrape/errors.go:10-56` `classifyFailures` 优先级 NotFound > Blocked > RateLimited > Unavailable > Unknown；`circuit_breaker.go:17-25` 阈值 2、冷却 60s、半开探测，仅 `Unavailable`（超时/5xx/连接/DNS）计熔断，NotFound/Blocked/RateLimited 不计；`internal/ratelimit/limiter.go` 每站限流（含取消、冷却、预留槽）。
- **聚合**：`internal/aggregator/*` 按字段优先级挑源（`docs/02-configuration.md:435` 明确 18 个字段），genre/word 替换、女优别名合并、provenance 记录。
- **图像**：`internal/imageutil/poster.go:27-75`（DMM `pics.dmm.co.jp/...pl.jpg` → `awsimgsrc...ps.jpg`，尺寸≥600×800 直接用，否则回退封面裁剪）、`crop.go:30-60`（landscape 裁右 47.2%；方形/竖版居中裁 2:3；`maxPosterHeight=0` 不强制降采样）、`poster_fallback.go`、`screenshot.go`、`discover_sampling.go`；`internal/imagevalidate` 校验；`downloader` 统一下载（proxy + retry）。
- **NFO/组织/DB**：`internal/nfo/generator.go` + `merge_with_existing.go` + `merger_*.go`（保留手改字段）、`internal/organizer/*`（冲突/去重/路径规划）、`internal/database`（mattn sqlite + goose 迁移）、`internal/videocollision`、`internal/ssrf`、`internal/applyplan`（先出计划再落地）、`internal/workflow` + `worker`（阶段化并发与进度）。
- **浏览器**：仅 `internal/scraper/dmm/browser.go` 用 chromedp（DMM 年龄/地区），其余走 HTTP/FlareSolverr。

**可借鉴**：`challengedetect` 字符串判定（比单 title 判定稳）；熔断与错误分类；`ScraperError{Kind,Retryable,Temporary,StatusCode}` 模型；`BuildScraperClient` 的代理/FS 回退规则；`HTMLParser` 接口便于 fixture 化测试；`imageutil` 的 DMM poster 直接 URL 推导（fanza 可用）；配置迁移的备份+手动重设态度。
**不可借鉴**：16 源里没有 arzon/avsox/avwiki/gyutto/fc2fan/fc2ppvdb/javmenu/njav（我们 20 站里 8 个它没有）；无 CookieCloud、无人工接管/UC；`internal/*` 体量极大（20.6 万行非测试 Go），结构复杂，不适合整体照搬。
**许可**：MIT，兼容；借鉴保留出处。

### 1.4 mediahome/javscrape + go-scrape（Apache-2.0，2021 停更）

- **架构**：`rule/rule.go` `Rule{Name,Entrance,MainPage,InputKey,InputType,Preset,Actions}` + TOML（`templates/javbus.toml` 用 `[[actions]]` + `[actions.web] method/relative/value/selector` + `[[actions.web.success]] name/type/property/selector/compare` 描述「搜索 → 取 nexturl → 详情 → 每字段 put」）；`core/grab.go` `IGrab`、`internal/scrape_impl.go`、`internal/grab_impl.go`、`internal/action/*`、`cache`（badger/query cache）、`network/proxy.go`。
- **可借鉴**：**声明式 recipe** 的方向——把「搜索 → 详情 → 字段 XPath」变成数据而不是代码，适合未来「新站免编译」和用户自定义；`InputKey/InputType`（URL/番号）概念。
- **不可借鉴**：规则语法陈旧、只支持 javbus/javdb 两站、无错误分类/健康/挑战处理/图像/聚合；`go.mod` 为 go 1.13，依赖（badger-cache v3 等）已过时。
- 许可：Apache-2.0。

### 1.5 Dyeink02/javflow（MIT，Wails v2 + Go）

- **架构证据**
  - `wails-shell/go.mod:9-11`：`require metatube-sdk-go v1.4.0` + `chromedp` + `wails v2`；`internal/librarymetadata/service.go:29` 注释「embedded metatube-sdk-go」，`:20-23` 引 `engine`/`providerid`/`model`/`provider`；`:254` 允许 provider 注入自定义配置。
  - **抓取分层**：`internal/crawlfetch/service.go`（index/detail/magnet 抓取门面，`ServiceOptions{Headers,ConfigCookie,CloudflareCookies,Proxy,Timeout,UserAgent,RetryCount,RetryDelay,AntiBlockURLs}`）→ `internal/crawlrequest`（`client_parse.go` + `browser_fallback.go`）→ `internal/crawlindex`/`crawlparse`（`FilmData`/`Metadata`）→ `crawlexecution`（phase/state machine/reconciliation/detail_failure_policy/detail_recovery）→ `crawlquality`/`crawlreview` → `crawloutput`；`internal/crawlrunner/{runner,phases,diagnostics,final_state,reconciliation}.go`。
  - **浏览器兜底**：`internal/crawlrequest/browser_fallback.go:43` `getPageWithBrowserFallback`：年龄确认页单独串行（`:49-52` 互斥锁）+ 先用已有 cookie 重试（`:57`）；`chromedp` 启动（`:65-82`，交互/年龄页 3 分钟预算）；`Emulation.SetUserAgentOverride` + `AddScriptToEvaluateOnNewDocument(antiDetectScript)`（`:101-117`，重写 `navigator.languages` 等）；`network.SetBlockedURLs` 屏蔽图片/字体/GA/双击（`:112`）；年龄确认勾选 `#ageVerify input[type=checkbox]` 与点击 `a[href*="age=verified"]`/`a[href*="agecheck"]`/`button.alert_common_btn`（`:129-140`）；成功判据 = 非空 + 非年龄页 + 非 CF 挑战（`:153`）；随后 `network.GetCookies` 回收 cookie（`:154`）。
  - **防屏蔽地址**：`internal/antiblock/service.go:33` 持久化 `.jav-scrapy-antiblock-urls.json`；`:347` `Update` 从基址抓页面解析备用域名；`:10-25` 响应体 16MB 上限、`defaultTimeout=15s`、系统默认 TLS 校验（审计后不再 InsecureSkipVerify）、重定向上限 10。
  - **其他**：`internal/subcrawlv2/{service,task,crawl_loop}.go`（Go 爬取任务循环）、`internal/actressranking/browser.go`（chromedp 抓榜单）、`internal/actressalias`、`internal/netguard`、`internal/proxy`、`internal/organizer`、`internal/librarymetadata`（NFO/媒体库）。
- **可借鉴**：Go 原生 chromedp 兜底 + 反检测脚本 + 资源屏蔽 + cookie 回收的完整流程；「年龄确认页单独互斥、先重放已有 cookie」；`crawlrequest` 的「HTTP 快路径 + 浏览器慢路径」边界划分；`antiblock` 持久化镜像地址（可对应我们的 `proxy_free`/`discovery` 站源）；用 metatube 做第二源而不是重复造轮子。
- **不可借鉴**：它是 Windows 桌面单机流程（Wails 服务暴露方式不同），没有 CookieCloud/健康熔断/人工 noVNC；`crawl*` 包数量多、契约分散，不宜整体移植。
- 许可：MIT。

### 1.6 横向对比

| 维度 | metatube-sdk-go | javinizer-go | javflow | javscrape | JavSP-Go(实为Py) | 本仓库现状 |
|---|---|---|---|---|---|---|
| 语言/许可 | Go / Apache-2.0 | Go / MIT | Go+Wails / MIT | Go / Apache-2.0 | Python / GPL-3.0 | Python(GPL-3.0)+Go 控制面 |
| provider 数 | 32(+4 exp) | 16 | 复用 metatube | 2 | 24 模块 | 20 现役 |
| 注册方式 | 泛型工厂+init 空导入 | 显式 `RegisterAll` | 委托 metatube | TOML 规则 | 文件发现+环境选择 | 文件发现+环境选择(Go 已镜像) |
| 配置 | 环境变量 per-provider | YAML v3+迁移 | JSON/结构体 | TOML | YAML(pydantic) | `config.yml`+`crawler-settings.json` |
| 并发 | 每 provider goroutine | 有界并发+取消 | phase 状态机 | 无 | 每源线程 | 每源线程+轮 deadline |
| 错误模型 | HTTPError 状态码 | ScraperError{Kind,Retryable,Temporary} | 阶段错误策略 | 弱 | 9 类异常 | 9 类异常+health 词表 |
| 熔断/限流 | 无 | 熔断(2/60s)+限流 | 无 | 无 | 无 | 通道健康+skip 文件(Python)+Go 侧边车已镜像词表 |
| 反爬 | colly+随机UA+禁重定向 | challengedetect+FS+chromedp(dmm) | chromedp 兜底+antiblock | 无 | cloudscraper+镜像 | cloudscraper+FS+人工UC/noVNC+CookieCloud+健康 |
| 图像 | crop/hash/face/pigo | poster 探测+裁切+校验 | 复用 metatube | 无 | PIL+slimeface 裁切 | Go imaging/artwork 已有大部分+Python PIL/slimeface |
| NFO/组织 | 无 | 全 Go | Go | 无 | Python | Go 局部(编辑/合并)+Python 主流程 |
| 可借主线 | 接口/图像/番号归一 | 错误/熔断/FS工厂/fixture 测试 | chromedp 兜底边界 | recipe 思路 | 年龄表单/不重试集合 | — |

---

## 2. 本仓库现状基线

### 2.1 20 个现役站点是怎么算出来的

`vendor/JavSP/javsp/crawler_sources.py:22-28`：`javsp/web/*.py` 中 `stem` 匹配 `^[a-z][a-z0-9_]*$`、不属于 `RETIRED_CRAWLERS`（`javbus→jabusfix, javdb→javdbfix, airav→airavfix, jav321→jav321fix`，`:11-16`）、不属于 `_SUPPORT_MODULES`（`base, exceptions, health, mirrors, parsing, proxyfree, translate`，`:18`）。

现役 20 个：`airavfix arzon arzon_iv avsox avwiki dl_getchu fanza fc2 fc2fan fc2ppvdb gyutto jabusfix jav321fix javdbfix javlib javlibfix javmenu mgstage njav prestige`。
注意：`javlib` 与 `javlibfix` **都**是现役 built-in，但 `crawler_site('javlibfix')=='javlib'`（`crawler_sources.py:46`），`migrate_selection`（`:78`）在同一站点只保留排序靠前的那个（并给出 warning）；`_javlib_detail.py` 以下划线开头，不是 crawler。

Go 侧已完整镜像这套语义：`go/internal/crawlerconfig/sources.go`（`RetiredCrawlerOrder`/`RetiredCrawlers`/`OptionalFixCrawlers`/`supportModules`/`ValidCrawlerName`/`CrawlerSite`/`BuiltInPaths`）、`resolution.go`（`LegacyDistributionSHA256`、`FileSHA256`、文件名解析与同名决策）、`store.go`（`data/crawler-settings.json` 的 `disabled_built_ins`/`same_name_choices`，经 A2 `tasks.DataStore` 单写者）、`pyscan.go`（不执行用户代码的 Python 迷你词法器，判定 `plot` 支持复制）、`copy.go`/`handlers.go`/`routes.go`（`/api/crawler-config*`、`/api/crawlers`、`/api/copy-crawlers`）。

### 2.2 Go↔Python 现状边界（provider 必须兼容的协议）

| 边界 | 证据 | 说明 |
|---|---|---|
| worker 进程 | `go/internal/sidecar/ipc.go:259-263` `Run` → `exec.CommandContext(ctx, python, "-m", "javsp", "-c", ConfigPath)` | Go 每次任务拉起一个 Python 进程跑完整 `javsp.__main__`；`Run` 把 stdout 逐行喂 `ParseIPCLine` |
| 事件协议 | `go/internal/contracts/contracts.go:28-42`、`vendor/JavSP/javsp/progress.py:13,51-68` | `JAVSP_PROGRESS {json ndjson}`；`stage` 取值见 `__main__.py`：`notice/scan/crawler/concurrent/metadata/movie/images/image_sources/summary/copy/subtitle_*/file_organizer/output/task` |
| 环境契约 | `go/internal/tasks/queue.go:400-431`；`go/internal/sidecar/env.go:15-40`；`vendor/JavSP/javsp/__main__.py:74-98,284-300,323-336` | `JAVSP_WEB_DATA_DIR`、`JAVSP_WEB_CUSTOM_CRAWLERS_DIR`、`JAVSP_WEB_DISABLED_BUILT_INS`、`JAVSP_WEB_SOURCE_CHOICES`、`JAVSP_WEB_SKIP_SOURCES`、`JAVSP_WEB_SKIP_REASONS`、`JAVSP_WEB_SKIP_FILE`、`JAVSP_COOKIECLOUD_FILE`、`JAVSP_MANUAL_BROWSER_URL/TOKEN`、`JAVSP_PROGRESS`、`JAVSP_DIAGNOSTIC_LOG` |
| 健康/熔断 | `vendor/JavSP/javsp/web/health.py:29-110,167-260`；`javsp_web/source_health.py`；`go/internal/sidecar/health.go:87,753-791` | 状态词表 `ok/not_found/invalid_response/duplicate/timeout/dns_error/tls_error/network_error/http_error/blocked/ip_banned/geo_blocked/challenge_required/client_rendered/source_defunct/credential_error/other/inconclusive/skipped/unchecked`；Go 侧已从 `JAVSP_PROGRESS` 的 `crawler` 事件 `note_crawler_event` 记录并写 skip 文件 |
| 人工浏览器 | `vendor/JavSP/javsp/flaresolverr.py:276-295`；`go/internal/sidecar/manual_browser.go:26-50` | `manual_budget = base + 2*(manual_browser_timeout+5)`；`ManualVerificationDeferred` 只为 javlib 的「其它源全失败才允许人工」门控存在（`__main__.py:264-281`） |
| 探针 | `javsp_web/health_probe.py:14-20,63-110` | 独立进程 `javsp_web.health_probe --source X --sample IPX-001`，输出 `JAVSP_HEALTH {...}`；样例表 `SAMPLE_BY_SOURCE={fc2,fc2ppvdb,dl_getchu,gyutto,fanza,mgstage,prestige}` |
| CookieCloud | `vendor/JavSP/javsp/cookiecloud.py`；`go/internal/sidecar/cookiecloud.go` | 文件快照 + 域匹配；`Request` 每次请求自动注入（`web/base.py:95-99`） |

### 2.3 抓取层契约（Go provider 必须逐条对齐）

**异常族**（`vendor/JavSP/javsp/web/exceptions.py`）：`CrawlerError` → `MovieNotFoundError(mod,avid)`、`MovieDuplicateError(mod,avid,dup_count)`、`SiteBlocked`（→ `BrowserChallengeError`）、`ManualVerificationDeferred`、`SitePermissionError`、`CredentialError`、`WebsiteError`、`OtherError`。

**运行器语义**（`vendor/JavSP/javsp/__main__.py:103-349`）：
- 每源一个线程，`retry = Cfg().network.retry`（默认 3）；模块有 `parse_data_raw` 时强制 `retry=1`（`__main__.py:326-330`，TODO 已注明）；有 `migrate_selection` 后按配置顺序保序输出（与完成顺序无关，`:318-320`）。
- 轮 deadline：`timeout = retry * network.timeout`，`flaresolverr_enabled` 再加 `2*(flaresolverr_timeout+15)`，再 `manual_budget`（`:111-119`）；所有 `join` 共享一个绝对 deadline（`:313-315`）。
- 重试黑名单：`SSLError` 或 400/401/403/404/410/429 不重试（`:177-186`）；404/410 记 `not_found`，其它记 `failed` 并带 `health_status`。
- 发布：私有 `info` → 成功后 `deepcopy` 快照、在锁内发布（`:148-160`），超时线程的半个对象永不发布；完成后仍按 `all_info` 键序过滤（`:318-320`）。
- `cid_with_dvdid` 双源：`is_cid_media_type(data_src)` 且同时有 `dvdid` 时，额外跑兜底分组（排除同 site），**只有**全部 cid 源都没 title 才把数据源改成兜底（`:226-244,336-348`）。
- 跳过源：`JAVSP_WEB_SKIP_SOURCES` ∪ `SKIP_FILE`；原因来自 `SKIP_REASONS`（`:284-302`）。
- `javlib` 人工门控：`other_pending`/`other_success` + Condition；其它源只要成功就 `ManualVerificationDeferred`（`:264-281`）。

**合并语义**（`__main__.py:350-505` `info_summary`）：`genre` **固定优先 javdbfix**；`title` 可选去掉尾部女优名；按配置优先级（`all_info` 键序）逐字段「空才填」；`cover/big_cover/preview_pics` 累积去重（`candidate_url` 白名单过滤）并生成 `preview_pic_groups[{source,urls}]`；`uncensored` 三态（`None` 才算空）；`respect_site_avid` 时按「有 title 的源」多数票改番号；`use_javdb_cover`（`no` 移除 / `fallback` 移到末尾）；硬字幕/无码追加 genre；`normalize_actress_name` 走 `actressAliasMap`；`required_keys` 缺失 → `ValueError`；`field_sources[field]=[sources]`。

**配置字段**（`vendor/JavSP/javsp/config.py`）：`CrawlerID` 19 项（`:92-111`，注意无 `javlibfix/jabusfix/javdbfix/jav321fix` 的独立 ID，按 site 归并）；`Network`（`proxy_server/retry/timeout/proxy_free/flaresolverr_enabled/flaresolverr_url/flaresolverr_timeout/flaresolverr_proxy/manual_browser_enabled/manual_browser_timeout`，`:113-139`，`proxy_free` 校验器自动补 `javbus/javdb` 键）；`Crawler`（`selection/required_keys/hardworking/respect_site_avid/fc2fan_local_path/sleep_after_scraping/use_javdb_cover/normalize_actress_name/ai_enabled/ai_fallback_only`，`:202-212`）；`CrawlerSelect` 固定 5 组 `normal/fc2/cid/getchu/gyutto`（`:141-171`）；`Scanner.media_types` 可扩展分组（`normalize_crawler_categories` 在 `:330+` 过滤 selection 键）。

**HTTP 出口**（`vendor/JavSP/javsp/web/base.py`）：`Request` 类（`use_scraper=True` 走 cloudscraper，失败回退 requests，`:60-86`）；`get()` 先 `manual_page`（人工接管优先）、再 `bounded_request`（预算）、再 `browser_fallback`（FlareSolverr 挑战兜底）；cookies 来自 CookieCloud 域匹配 + 实例 `cookies`；`request_get/request_post` 模块级；`download()`（`web/base.py:294-355`：Referer 取自 URL 根、`arzon` 特判 `Referer=https://www.arzon.jp/`、图片 32MB/其它 512MB 上限、`network_deadline(120)`、`validate_image(min_side=8)`、Content-Length 校验、`transaction.image_partial/publish_image`）。

**健康分类**（`web/health.py:167-260`）：`classify_response`（状态码/cf-mitigated/标题）→ `classify_reason`（正则证据表：ip_ban `error 1005`…、geo `copyright restrictions|...`、challenge、client_rendered、source_defunct）→ `classify_exception`（异常类型 → 词表）。

### 2.4 Go 已有可复用资产（不必重造）

| 包 | 已有能力 | 与 provider 层的关系 |
|---|---|---|
| `go/internal/crawlerconfig` | 源目录、同名决策、停用、复制能力扫描、HTTP 面（全套 parity） | provider 注册表直接复用其名字集合/可用性判定 |
| `go/internal/sidecar` | `OrderedMap`+`MergeConfig`（配置保序合并）、`ManualBudget`/`FlareSolverrServiceURL`/`BrowserProxyURL`、健康词表与挑战正则、CookieCloud 快照解析、`ParseIPCLine` | provider 配置解码、健康分类、事件输出直接复用 |
| `go/internal/tasks` | `DataStore` 单写者、`defaultEnv` 冻结环境、media_index/task_store、调度器、worker gate | Go provider 运行器作为任务执行体时需要复用其并发/取消/恢复语义 |
| `go/internal/artwork` + `imaging` | 解码/EXIF 自动转正/缩放/裁切/派生缓存/拼图/MAE/`local_stills`/封面候选/封面与 fanart 编辑保护/重试/下载缓存 | 图像下载与后处理优先用 Go，Python 只保留 slimeface 裁切与个别校验 |
| `go/internal/fnos` | trimmedia 首写备份/每片事务/增量/审计、艺术图发布规则 | 组织/事务 Go 化的参考，但 191 不要求完成 |
| `go/internal/downloaders` | 下载器/缓存/代理 | 封面/剧照下载可复用 |

---

## 3. 20 站点逐站映射

难度口径：**易**＝纯 `net/http`+`goquery`，无 JS 挑战、cookie 可常量或不需要；**中**＝静态 HTML 但带年龄/登录 cookie、地区语义（403/500/200 提示页）、JSON/GraphQL API 或镜像回退；**难**＝Cloudflare 挑战/登录态/多候选域/人工验证，必须外部浏览器或 FlareSolverr。

| # | crawler | 站点/入口 | 现有解析要点（证据） | 反爬/凭据依赖 | 难度 | 可借的现成解析 |
|---|---|---|---|---|---|---|
| 1 | `jav321fix` | jav321.com；`POST /search {sn:id}` | `jav321fix.py:47-88` 三路找详情（canonical/og:url/dropdown）+ 字段 `b/following-sibling` + `artwork_candidates` 过滤 `/video/{cid}/` 与 `data-original/data-src/src`；失败回退 `GET /video/{prefix}{n.zfill(5)}` | 无（POST 表单） | 易 | metatube `provider/jav321`、javinizer `internal/scraper/jav321`（均含 fixture 测试可参考字段取舍） |
| 2 | `airavfix` | airav.io；`/search_result?kw=` → `/video?hid=` | `airavfix.py:34-52,102-208` 404→NotFound、401/403/429→Blocked、≥400→Website；搜索结果卡片番号 match（`_id_matches` 边界规则）；候选≤8 入详情核对；`_pick_dvdid` 双路；马赛克破坏版清空 title/genre | 无 CF（注释：新站无挑战） | 易 | 无（metatube/javinizer 均无 airav.io 新站） |
| 3 | `avsox` | `base_url = Cfg().network.proxy_free[avsox]`（镜像）；`/tw/search/{id}` → `/cn/` 详情 | `avsox.py:14-58` 搜索列表按 date 精确匹配番号、FC2 转 `FC2-PPV-` 并改 producer=series | 镜像来自配置（可用 discovery 站源） | 易 | — |
| 4 | `avwiki` | av-wiki.net；`GET /{dvdid}` | `avwiki.py:13-56` 404→NotFound；`srcset` 取最大宽图；`dl.dltable` 的 dt/dd 映射（メーカー/AV女優名/メーカー品番/シリーズ/配信開始日） | 无 | 易 | — |
| 5 | `dl_getchu` | dl.getchu.com；`GET /i/item{id}`，`euc-jp` | `dl_getchu.py:12-50` 番号必须 `GETCHU-` 前缀（否则 ValueError→Other）；容器缺失→Website | 无（**编码 EUC-JP**，Go 需 `golang.org/x/text/encoding/japanese`） | 易 | metatube `provider/getchu`；javinizer `dlgetchu` |
| 6 | `gyutto` | `http://gyutto.com/i/item{id}?select_uaflag=1`，`euc-jp` | `gyutto.py:12-70` 401/403/429→Blocked；404→NotFound；≥500→Website；`dl.BasicInfo` | 无（**HTTP 非 HTTPS + EUC-JP**） | 易 | — |
| 7 | `arzon` | arzon.jp；先 `GET index.php?action=adult_customer_agecheck&agecheck=1` 取 cookie → `itemlist.html?q=` → 详情 | `arzon.py:14-60` 双步 + cookie 透传；图片 Referer 特判（`web/base.py:319`）；`detail_title_new2`/`item_register` 表 | 年龄确认 cookie（一次性 GET 即可拿） | 易 | — |
| 8 | `arzon_iv` | 同上（IV 分类） | `arzon_iv.py` 与 arzon 同构，字段略有差异 | 同上 | 易 | — |
| 9 | `fc2fan` | 本地镜像 `crawler.fc2fan_local_path/{dvdid}.html` 或 `https://fc2club.top/html/{id}.html` | `fc2fan.py:11-66` 本地存在即用本地文件；404→NotFound；空 body→Website；分 100 分制评分 ÷10；预览图可为**本地路径**（`download` 非 http 走拷贝分支 `web/base.py:296-310`） | 无 | 易 | — |
| 10 | `fc2ppvdb` | fc2ppvdb.com；`GET /articles/{fc2_id}` | `fc2ppvdb.py:12-46` 容器缺失→NotFound；`startswith(text(),'女優：')` 等日文标签 | 无 | 易 | metatube `provider/fc2ppvdb` |
| 11 | `javmenu` | mrzyx.xyz；`GET /{dvdid}` | `javmenu.py:16-90` 重定向到首页→NotFound；`detail_container` 结构化失败→Website；标题含广告串需剥离；FC2 封面 `<img>` 兜底；多套 class 兼容 | 无（站点质量差、改版频繁） | 易（但脆弱） | — |
| 12 | `njav` | njav.tv/ja；`/search?keyword=` → 详情 | `njav.py:16-100` `box-item` 列表按标题包含番号匹配（FC2 特判）；`detail-item` 日文标签循环 | 无 | 易 | — |
| 13 | `mgstage` | mgstage.com；`GET /product/product_detail/{id}/` | `mgstage.py:13-104` cookie `adc=1`；403→地区封锁 Blocked；有 history→重定向=NotFound；`hardworking` 时 `sampleplayer/sampleRespons.php?pid=` 取 preview_video；多处 `[0]` 直取（空页会 IndexError→`Other`，Go 应升级成 Website） | 年龄/地区 cookie `adc=1`；403=地区 | 易-中 | metatube `provider/mgstage`、javinizer `mgstage` |
| 14 | `prestige` | prestige-av.com；`GET /goods/goods_detail.php?sku=` | `prestige.py:13-60` cookie `__age_auth__=true`；**500→NotFound**（非网络问题）；403→地区 Blocked；容器缺失→NotFound | 年龄 cookie + 地区 | 易-中 | — |
| 15 | `fanza` | dmm.co.jp；GraphQL `POST api.video.dmm.co.jp/graphql`（`ppvContent`）+ 旧版 `/search/?...` + detail HTML | `fanza.py:18-193` cookie `age_check_done=1`；`_parse_catalog` 严格校验返回 JSON/`ppvContent`/`id==cid`；legacy 路径按 `_PRODUCT_PRIORITY/_TYPE_PRIORITY` 排序，正则取 JS 内嵌 JSON；`resp2html_wrapper` 对 `/age_check/`、`/login/` 路径与 `not available in your region` 判 Blocked；`awsimgsrc` `jp` 大图推导（`:87-99`） | 年龄 cookie + 地区封锁 + GraphQL | 中 | javinizer `internal/scraper/dmm`（含 `browser.go`、`jsonld.go`、`awsimgsrc` poster 构造）；javinizer `imageutil/poster.go:88-160`；metatube `provider/fanza` |
| 16 | `fc2` | adult.contents.fc2.com；`GET /article/{id}/` | `fc2.py:40-126` 404→NotFound；401/403/429 或落到 `id.fc2.com`→Blocked；200 且标题含「找不到您要找的商品/お探しの商品が見つかりませんでした」→NotFound；`og:url` 与 final_url 双校验防跳转；`hardworking`：review 页评分（≥2 票才计）+ `/api/v2/videos/{id}/sample?key=` 取 preview | 拒访/登录重定向 | 中 | metatube `provider/fc2`、javinizer `fc2` |
| 17 | `jabusfix` | javbus.com；`/search/{id}` 或直达详情 | `jabusfix.py:23-260` cookie `dv=1`；验证页判定（`/doc/driver-verify`、`/login`、title `age verification`，`:75-95`）；CookieCloud/浏览器 cookie 池轮换（`:55-73,180-230`）；镜像 SSLError 回退官网（`web/mirrors.py`）；404→NotFound、401/403/429→Blocked、≥400→Website、空 body→Website、`404 Page Not Found!` 标题→NotFound | 年龄 cookie + CookieCloud/浏览器 cookie + 镜像 + CF 可能性 | 难 | metatube `provider/javbus`（cookie `dv/existmag/age`、禁重定向）；javflow `browser_fallback.go`；javflow `antiblock`；JavSP-Go `javbus.py` 表单兜底 |
| 18 | `javdbfix` | javdb.com；`/search?q=` → 详情 | `javdbfix.py:81-160` 候选域 `[base, configured, permanent, javdb.com]`；每域最多 2 次会话重建；429→Blocked；CF 判定（403/503/`cf-mitigated: challenge`/title `just a moment|attention required|redirecting`）；`/login` 或登录表单→CredentialError；`pay/payments/subscribe`→SitePermissionError；≥400→Website；空 body→Website | CF 挑战 + 登录 CookieCloud + 多域 | 难 | javinizer `challengedetect`、`javdb` scraper；metatube 无 javdb |
| 19 | `javlibfix` | javlibrary.com；`/cn/vl_searchbyid.php?keyword=` → 详情（`_javlib_detail.py`） | `javlibfix.py:29-95` `candidate_urls` 当前入口→主站→配置镜像，**仅连接错误**回退；429→Blocked（不重试）；`is_challenge`→Blocked；非 2xx→Website；空页→Website；`/login /signin /users/sign_in /doc/driver-verify`→CredentialError；`/pay /subscribe /payments`→SitePermissionError；出现 password 输入框→CredentialError；搜索多结果去重（2 个时排除蓝光）→`MovieDuplicateError` | CF + 登录 + 429 + 镜像 + 人工验证 | 难 | 无直接 Go 参考（challengedetect 可借；人工验证只能沿用现有 Python 浏览器/noVNC） |
| 20 | `javlib`（legacy） | 同上；`init_network_cfg` 依次试 `proxy_free` 镜像/主站 + 代理开关，5s 探测 | `javlib.py:18-45` 与 javlibfix 共用 `_javlib_detail.py`；**同一 site 与 javlibfix 互斥**（`crawler_site`） | 同上（无 CF 专项） | 中-难 | 同上；通常用户只启用 javlibfix |

**分档结论**：易 13（含 mgstage/prestige 归「易-中」按 2 个计为 15 需注意）、中 2（fanza/fc2）、难 3（jabusfix/javdbfix/javlibfix）+ javlib 与 javlibfix 同 site。
精确口径（按主难度）：**易 13**：jav321fix, airavfix, avsox, avwiki, dl_getchu, gyutto, arzon, arzon_iv, fc2fan, fc2ppvdb, javmenu, njav, mgstage（13）；
**中 3**：prestige（cookie+500 语义）、fanza、fc2；
**难 4**：jabusfix, javdbfix, javlibfix, javlib。
（mgstage/prestige 的 cookie 是固定常量，故 mgstage 归易、prestige 归中只因其 500=未找到 这种非标准语义易踩坑。）

**可借现成解析的站点（6 个）**：`jav321、dl_getchu、mgstage、fanza、fc2、fc2ppvdb`（metatube 与/或 javinizer 有实现与 fixture 测试）；`javbus` 可借 metatube+javflow+javflow antiblock；`javdb` 可借 javinizer（含 challenge 检测）；其余 9 个（airavfix、avsox、avwiki、gyutto、arzon、arzon_iv、fc2fan、javmenu、njav、prestige、javlib/javlibfix）无 Go 现成实现，只能以本仓库 Python 源码为唯一规范重写。

---

## 4. 全 Go provider 层设计

### 4.1 目标与非目标

**目标**
1. 用 Go 实现 20 站点的抓取解析（`parse_data` 等价物），产出与 Python `MovieInfo` 逐字段等价的 Go 结构。
2. 保持对外协议零变更：`config.yml` 字段/优先级、`crawler-settings.json`、`/api/crawler-config*`、`JAVSP_*` 环境变量、`JAVSP_PROGRESS` 事件、`JAVSP_WEB_SKIP_FILE`、`JAVSP_HEALTH` 探针输出、人工浏览器 token/noVNC。
3. 保留自定义 Python 刮削器与 Sakura 插件的可运行性（桥接）。
4. 与 Go 控制面（任务队列/取消/恢复/健康熔断/下载/图片）同进程，去掉每任务一个 Python 进程的主要开销。

**非目标（本阶段不做）**
- 不砍掉 Python 浏览器栈（UC 补丁 chromedriver、noVNC、Sakura 插件宿主）。
- 不在 191 P1–P3 内改 `MovieTransaction`/NFO 生成/文件组织（另立 P4）。
- 不复刻 Discovery（榜单）与 AI 刮削链路（可后续共享同一 HTTP/浏览器基础包）。

### 4.2 包布局（建议）

```
go/internal/crawlkit/          # 通用抓取基础（无站点知识）
  client.go                    # 客户端工厂：timeout/retry/重试黑名单/cookie jar/代理/mirror 回退
  challenge.go                 # CF 挑战判定（字符串近似 javinizer challengedetect + 现有 sidecar/health.go:87）
  healthclass.go               # 响应/原因/错误 → 状态词表（port web/health.py classify_*）
  budget.go                    # 轮预算（retry*timeout + fs + manual）
  download.go                  # 封面/剧照下载（Referer、大小上限、deadline、Content-Length、图片校验）
  html.go / text.go            # goquery 帮助器（first/class_xpath/encoded euc-jp/urljoin 绝对化）
  cookies.go                   # CookieCloud 文件（复用 sidecar/cookiecloud.go）+ 站点 cookie 池
  fs.go                        # FlareSolverr/browser 端口（HTTP 调现有 Python 服务）

go/internal/provider/          # 契约与注册（可被 tasks/httpsrv 依赖）
  movieinfo.go                 # MovieInfo（字段冻结）+ 与 Python JSON 的同构序列化
  provider.go                  # Provider/MovieParser/Searcher/URLProvider/CopySupport/Prober 接口
  errors.go                    # Kind* + CrawlError（Crawler,Kind,StatusCode,Retryable,Reason）
  registry.go                  # Register/RegisterAll/Range、可用性（复用 crawlerconfig）
  aggregate.go                 # info_summary 等价（字段优先级/javdb genre/cover 策略/required_keys/field_sources）
  resolve.go                   # selection 迁移/同 site 去重（薄封装 crawlerconfig）

go/internal/crawler/           # 运行器（对应 parallel_crawler）
  runner.go                    # 每源 goroutine、重试、发布快照、deadline、cid_with_dvdid、javlib 门控
  events.go                    # JAVSP_PROGRESS 事件（复用 contracts.IPCEvent 序列化）
  health.go                    # 事件 → 健康记录（复用 sidecar.health）
  python_bridge.go             # 自定义 .py / sakura / 未迁移站点的子进程桥（JSON 往返）

go/internal/crawler/sites/     # 20 个站点（每站一文件或一子包）
  airavfix.go avsox.go avwiki.go dlgetchu.go gyutto.go arzon.go arzon_iv.go
  fc2fan.go fc2ppvdb.go javmenu.go njav.go mgstage.go prestige.go
  jav321fix.go fanza.go fc2.go jabusfix.go javdbfix.go javlibfix.go javlib.go
  register.go                  # 显式 RegisterAll（javinizer 风格）
```

> 注册风格建议用**显式 `RegisterAll`**（javinizer `internal/scraper/registration.go:24`）而不是 metatube 的 `init()` 空导入：便于测试按表裁剪、避免 init 顺序与包重名，且与现有 `crawlerconfig` 的清单式管理一致。

### 4.3 接口与注册（草案）

```go
// package provider
type Provider interface {
    Name() string   // "jabusfix"（与 crawler_sources 名字同名同拼写，含 fix 后缀）
    Site() string   // crawler_site(name)：javlibfix -> javlib
}
type MovieParser interface {
    Provider
    Parse(ctx context.Context, m *MovieInfo) error   // 对应 parse_data(movie)
}
// 可选能力（类型断言，metatube/javinizer 同款）
type Searcher interface{ Search(ctx context.Context, id string) ([]Candidate, error) }
type CopySupport interface{ SupportsCopy() bool }      // 对应 copy_crawlers._COPY_CAPABLE_BUILT_INS + AST
type Hardworker interface{ FetchExtras(ctx context.Context, m *MovieInfo) error } // Cfg().crawler.hardworking
type Prober interface{ Probe(ctx context.Context, sample string) error }         // JAVSP_HEALTH
type ImageOnly interface{ ImageOnly() bool }                                     // 预留 sakura 图片源

type Factory func(deps Deps) (Provider, error)
type Deps struct {
    HTTP      *crawlkit.ClientFactory  // 由 Network 配置构造（proxy/retry/timeout/proxy_free/fs）
    Cookies   *crawlkit.CookieStore    // CookieCloud + 浏览器 cookie 池（来自 JAVSP_COOKIECLOUD_FILE）
    Browser   crawlkit.BrowserPort     // FlareSolverr / 人工接管 / （可选）chromedp
    Settings  *crawlerconfig.Store     // 同名决策/停用
    Cfg       *CfgView                 // config.yml 只读视图（OrderedMap 保序）
    Logf      func(format string, args ...any)
}
```

**错误模型**（与 Python 异常一一对应，含 health 映射）：

| Python 异常 | Go Kind | 默认 health 状态（`web/health.py:29`） | 是否重试 |
|---|---|---|---|
| `MovieNotFoundError` | `KindNotFound` | `not_found` | 否（终态） |
| `MovieDuplicateError` | `KindDuplicate` | `duplicate` | 否 |
| `SiteBlocked`（一般） | `KindBlocked` | `blocked` / `ip_banned` / `geo_blocked`（按证据升级） | 否 |
| `BrowserChallengeError` | `KindChallenge` | `challenge_required` | 否（转 FS/人工） |
| `ManualVerificationDeferred` | `KindManualDeferred` | `skipped` | 否 |
| `SitePermissionError` | `KindPermission` | `blocked` | 否 |
| `CredentialError` | `KindCredential` | `credential_error` | 否 |
| `WebsiteError` | `KindWebsite` | `invalid_response` / `http_error` | 否 |
| `OtherError`/panic | `KindOther` | `other` | 按 retry（仅网络类） |
| `net.Error` 超时/连接 | `KindNetwork` | `timeout`/`network_error`/`dns_error`/`tls_error` | 是（≤retry） |

- 重试规则冻结为常量：`nonRetryableStatus = {400,401,403,404,410,429}` 且 `*url.Error` 含 TLS 证书错误不重试（对齐 `__main__.py:177-186` 与 JavSP-Go `__main__.py:135`）。
- `parse_data_raw` 语义改为能力接口（`Searcher`/`RawRetryOne`）→ 运行器 `retry=1`，避免用函数名嗅探。

### 4.4 配置兼容矩阵

| 配置/环境 | 现状来源 | Go provider 读取方式 | 注意 |
|---|---|---|---|
| `crawler.selection[group]` | config.yml；分组来自 `scanner.media_types`（兜底 id 见 `default_media_types` 的 `normal`） | `CfgView.Selection`（保序） | 顺序=优先级；`javlib`/`javlibfix` 同 site 去重；`migrate_selection` 退役名替换与 warning 复用 `crawlerconfig` |
| `crawler-settings.json` | `disabled_built_ins`、`same_name_choices` | `crawlerconfig.Store`（已有 Go parity） | 同名 built_in/custom 决策必须与 `crawler_resolution.resolve_source` 同结果 |
| `network.*` | `proxy_server/retry/timeout/proxy_free/flaresolverr_*/manual_browser_*` | `CfgView.Network` → `crawlkit.ClientFactory` | `proxy_free` 校验器自动补 `javbus/javdb`；`flaresolverr_url` 缺 `/v1` 自动补；代理地址/凭据不得回显 |
| `crawler.hardworking` | bool | 能力接口 `Hardworker` | funza/fanza/fc2/mgstage 的附加请求只在 true 时发 |
| `crawler.required_keys` | 列表 | `aggregate` 校验 | 缺失中文报错文案保持（`__main__.py:490-500`） |
| `crawler.respect_site_avid` | bool | `aggregate` 多数票 | 只在有 title 的源里投票 |
| `crawler.use_javdb_cover` | `yes/no/fallback` | `aggregate` cover 列表处理 | `javdbfix` 封面去水印语义 |
| `crawler.normalize_actress_name` | bool | `aggregate`（`actressAliasMap`） | 别名表来源需确认（`__main__.py:63-71` 初始化为空，Web 侧注入） |
| `crawler.fc2fan_local_path` | Path | `fc2fan` 站点实现 | 本地图片路径需下载器支持拷贝分支 |
| `crawler.sleep_after_scraping` | Duration | 运行器完成后 sleep | 影响任务总时长与取消 |
| `network.timeout/retry` | 运行时预算 | `crawlkit.Budget` | `timeout = retry*timeout + fs budget + manual budget` |
| 自定义刮削器目录 | `JAVSP_WEB_CUSTOM_CRAWLERS_DIR` | `crawlerconfig.CustomCrawlersDir()` | 仅 `data/crawlers/*.py` |
| 同名/停用/退役 | env `JAVSP_WEB_DISABLED_BUILT_INS`/`SOURCE_CHOICES` | `crawlerconfig` | 事件 `notice` 文案保持 |
| 跳过源 | env `JAVSP_WEB_SKIP_SOURCES`/`SKIP_REASONS`/`SKIP_FILE` | 运行器 | Go 控制面写 skip 文件（`sidecar/health.go`） |

**配置解码实现建议**：复用 `sidecar` 的 `OrderedMap`（`go/internal/sidecar/yaml.go`）而不是新引 YAML 库；若需要强类型，新增 `go/internal/crawlkit/cfgview.go` 把 `OrderedMap` 映射为只读结构，字段名/默认值与 `vendor/JavSP/javsp/config.py` 对齐并写表驱动单测（把 `config.yml` 示例逐键断言）。

### 4.5 网络与反爬策略（统一客户端）

```
ClientFactory.Config{
  Timeout, Retry, NonRetryableStatus   // 默认 3 次、{400,401,403,404,410,429}
  ProxyURL (network.proxy_server)
  Mirrors  map[site]string             // network.proxy_free
  FlareSolverrURL/Timeout/Proxy        // network.flaresolverr_*
  ManualBrowserURL/Token               // JAVSP_MANUAL_BROWSER_URL/TOKEN
  ManualBudget                         // sidecar.ManualBudget
}
```

- **Cookie 分层**（对齐 `web/base.py:95-99`）：地址域 CookieCloud（`JAVSP_COOKIECLOUD_FILE`）→ 站点常量 Cookie（`dv=1`、`adc=1`、`__age_auth__=true`、`age_check_done=1`、`dv=1;existmag=all;age=verified`）→ 实例 Cookie（CookieCloud/浏览器池按域过滤轮换）。
- **镜像回退**（对齐 `web/mirrors.py` + `javlibfix.candidate_urls` + `javdbfix.candidate_urls`）：`SSLError` 时只从「配置镜像」回退到其 canonical 站点；`javlibfix` 按「当前 base → permanent → 配置镜像」；`javdbfix` 按「配置 base → permanent → javdb.com」且每域≤2 次会话重建；Go 需保留「证书失败回退」这一条（`mirrors.py` 的核心语义），不要简单 `InsecureSkipVerify`（javflow 审计 H-12 也明确禁止）。
- **挑战判定**：端口 `sidecar/health.go:87` 的 challenge 正则 + javinizer `challengedetect` 的高置信标记/标题/cf-error 三段判定；作用到 `cf-mitigated: challenge`、403/503、标题 `just a moment/attention required/redirecting`。
- **浏览器端口**（`crawlkit.BrowserPort`）：
  1. `Solve(url, cookies) (html, cookies, error)` → 先调 FlareSolverr（`POST {url}/v1` 兼容 `request.get/post/getHtml` 响应结构，参考 `vendor/JavSP/javsp/flaresolverr.py:211-273`）；
  2. 需要人机/人工时走现有 Python 人工浏览器服务（`manual_manager` + noVNC），Go 已冻结其预算与 token（`go/internal/sidecar/manual_browser.go:26-50`）；
  3. 可选：Go 原生 chromedp 兜底（javflow `browser_fallback.go:43-160` 的流程：反检测脚本 + 资源屏蔽 + 年龄确认勾选点击 + cookie 回收）作为 FlareSolverr 不可用时的降级，但**不要**用它替代容器里已存在的 UC 浏览器（UC 补丁对 CF 更隐蔽）。
- **地区封锁/限流语义**：`403` 在 `mgstage/prestige` = 地区封锁（Blocked，不重试）；`429` 一律 Blocked/rate-limited 不重试；`prestige 500` = NotFound；`fc2 200 提示页` = NotFound；`javdb /login|密码框` = CredentialError、`/pay` = SitePermissionError。这些**逐站写进站点实现并各配一个表驱动单测**（对照 `web/health.py` 证据正则）。
- **Federation/限流**：建议引入每站速率限制（javinizer `internal/ratelimit` 思路）与全局并发上限；同一轮里同站点（`crawler_site` 相同）只允许一个源运行（Python 现状由 `migrate_selection` 去重保证，Go 运行器再加一层防御）。
- **免费地址/镜像来源**：`web/proxyfree.py` 用固定网址抓取（avsox: tellme.pw、javbus: javbus.one、javlib: github javlibcom、javdb: 页脚）——Go 侧建议与 `internal/discovery` 的站点表合并成一处维护（避免两套镜像来源漂移），但首期可以照搬 Python 行为做 parity。

### 4.6 错误语义、事件与健康/熔断

- 运行器把 `CrawlError` 映射到与 `__main__.py:161-205` 相同的 `crawler` 事件（`status=running/success/not_found/duplicate/skipped/failed/retrying/timeout`，`reason`、`health_status`、`attempt/total`、`dvdid/title/url`）。
- 事件序列必须逐字一致（下游 `sidecar/health.go:753` 与 `javsp_web/tasks.py:405-523` 都在解析）：成功事件带 `dvdid`（优先 `dvdid` 否则 `cid`）、`title`、`url`；失败/重试带 `attempt` 与 `total=retry-1`。
- 健康状态分类直接移植 `web/health.py` 的 `classify_response/classify_reason/classify_exception`（Python 侧词表与正则已完整，Go 现有的 `sidecar/health.go` 只覆盖了 challenge 正则一部分，需补齐 `_GEO_BLOCK_RE/_IP_BAN_RE/_CLIENT_RENDERED_RE/_SOURCE_DEFUNCT_RE/_CODE_MISMATCH_RE`）。
- 熔断采用「现有 `source_health`（Python 侧持久化状态文件 + `fail_threshold` + cooldown + skip 文件）」不变；Go 侧只负责写 `JAVSP_WEB_SKIP_FILE` 并读 `JAVSP_WEB_SKIP_SOURCES/REASONS`（与今日一致），**不引入** javinizer 的第二套熔断，避免两套状态打架。
- `Panic` 捕获：站点解析 panic 必须转 `KindWebsite/other`（Python 的 `except Exception`），不能崩掉整轮；每源独立 goroutine + `recover`。

### 4.7 并发与轮次预算（Go 实现语义）

1. `all_info` 按 `selection` 顺序建 `map[name]*MovieInfo`（每源**私有**对象）→ `cid_with_dvdid` 追加兜底分组（同 site 排除）。
2. 每源起 goroutine（`errgroup.WithContext` 或手写 waitgroup；数量 ≤20，可用 `GOMAXPROCS` 之外再加 `maxPerRound` 信号量，建议默认无上限但落一个 `MaxConcurrentProviders=20` 常量）。
3. 轮 deadline：`ctx, cancel := context.WithDeadline(now+Budget)`；轮内 `Budget` 同 Python 公式；所有等待者共享。
4. 每源内部再按 `Network.Timeout` 设单请求超时（Go `http.Client.Timeout` 或 ctx per request），`retry` 次仅对可重试错误。
5. 成功后 `deepcopy`（Go 值拷贝 MovieInfo，切片要深拷贝）在互斥锁内写入 `completed[name]`，与 `eventScope.accepting()` 等价（截止前才接受事件与发布）。
6. `javlib` 门控：`javlibfix/javlib` 内部在真正触发人工浏览器前调用 `authorizeManual()`（条件变量等 `other_pending` 清空且 `other_success==false`），等价 `__main__.py:254-281`。
7. 结束后：`all_info = completed` 按 `selection` 顺序；超时源记 `timeout` 事件；`cid_with_dvdid` 的 title 判据与回退；返回 `map[string]*MovieInfo` 给聚合层。
8. `sleep_after_scraping` 放在轮后（Python 在每部影片后处理）。

### 4.8 图像管线（provider 只出 URL，Go 下载与后处理）

- Provider 只负责把 `cover/big_cover/preview_pics/preview_video/actress_pics` 填 URL（或 fc2fan 本地路径），**不做下载**（与 Python 现状一致：下载在 `RunNormalMode`/`artwork` 层）。
- Go 下载复用 `crawlkit/download.go` 规则（对齐 `web/base.py:294-355`）：
  - 图片后缀集合 `{.jpg,.jpeg,.png,.webp,.gif,.bmp,.avif,.tif,.tiff}`；图片 32MB / 其它 512MB 上限；下载 deadline 120s；`Content-Length` 校验与中途截断报错；`validate_image(min_side=8)` 等价的 Go 校验（`internal/imaging`/`artwork` 已有像素校验与 `artwork_validation` 等价物）。
  - Referer：默认取 URL 根；`arzon` 特判 `https://www.arzon.jp/`。
  - 原子落盘：先临时文件再 `os.Rename`，失败清理；有事务时走 Go 侧已有 `artwork` 发布规则（`go/internal/artwork/paths.go`/`local_stills.go`），不要绕开。
  - 非 http 的本地图片（fc2fan 镜像）走拷贝分支。
- 图像变换：Go 已有 `internal/imaging`（解码/EXIF/缩放/裁切/拼图/MAE）与 `internal/artwork`（封面候选、预览、fanart、重试）；Python 独有的 `slimeface` 裁切（`CoverCrop.engine`）与 `poster_crop.py` 的 378px 右对齐规则需移植到 `internal/imaging`（可按 `poster_crop.py:1-60` 的数值规则做单测：800×538、短横图 pad 到 800×538、右对齐 378 宽）。
- 可借 metatube/javinizer 的两点：`awsimgsrc` 大图/`ps.jpg` 推导（fanza 已有等价 `_sample_image`）、`imagehash` 三阈值相似度（剧照去重/封面回退判定，Go 侧可直接上 `goimagehash` 或复用现有 MAE）。
- 人脸裁切：现有 Python `slimeface`+`poster_crop`；Go 可后续接 metatube 的 pigo 方案（`detector/detector.go`）作为「无 slimeface 环境」的备选，但**不是本期必需**。

### 4.9 聚合（info_summary）与 MovieInfo 对齐

`MovieInfo` 字段冻结（`vendor/JavSP/javsp/datatype.py:17-100`）：`dvdid, cid, url, plot, cover, big_cover, genre, genre_id, genre_norm, score, title, ori_title, magnet, serial, actress, actress_pics, director, duration, producer, publisher, uncensored, publish_date, preview_pics, preview_pic_groups, preview_video`，运行期追加 `covers, big_covers, field_sources, nfo_title, ori_plot`（`__main__.py:440-505`、`nfo.py:13-35`、`__main__.py:565+`）。

对齐要点（每一条都要 parity 测试）：
1. `score` 是**字符串**（如 `"7.50"`），`duration` 是**字符串分钟**（`"120"`）；Go 结构体用字符串字段，不要用 float/int（会破坏 NFO/模板格式化）。
2. `uncensored` 三态 `*bool`；`genre/genre_id/genre_norm` 是 `[]string` 且 `genre_id` 与 `genre` 等长（javmenu 用 `pre/shift` 拼 `genre_id`）。
3. `actress_pics` 是 `map[string]string`（女优名→头像 URL），`preview_pics` 是去重有序 `[]string`，`preview_pic_groups` 是 `[]struct{Source string; URLs []string}`。
4. `magnet` 是 `[]string`（javmenu/javdb 才填）。
5. JSON 序列化字段名与 Python `json.dumps(vars(info))` 一致（snake_case），并保留 `covers/big_covers/field_sources` 这类动态字段——Go 若用 struct 需显式提供「渲染为 map 且含动态键」的输出函数，或直接以 `map[string]any` 作为任务记录/事件载荷；建议 `MovieInfo` 为 struct + `ToMap()` 负责动态键。
6. `info_summary` 移植顺序（全部纯函数，易 parity）：javdb genre 优先 → 去尾部女优名 → 逐源逐字段空填（`cover/big_cover` 收集去重；`preview_pics` 收集 + groups；`uncensored` 三态）→ `respect_site_avid` 多数票 → `use_javdb_cover` → 硬字幕/无码 genre → 别名归一 → `required_keys` 校验（中文报错）→ `field_sources`。
7. `resolve_alias` 的别名表来源：`__main__.py:63-71` 在本文件是空 dict，说明由 Web 侧/外部注入（需确认注入点；移植时把别名表作为 `aggregate.Config` 依赖注入，并写测试）。
8. 番号归一：可借 metatube `common/number.Trim` 的思路，但**我们的 `avid.py` 是既有契约**（`vendor/JavSP/javsp/avid.py`：`guess_av_type`、`media_types` 正则），provider 层不应改番号归一逻辑，只消费已判定的 `dvdid/cid`。仅在 `airavfix`/`javdb` 这类「站点番号与请求不一致」时按站点规则更新 `movie.dvdid`。

### 4.10 自定义刮削器与 Python 生态兼容策略

**现状**：`data/crawlers/*.py` 由 `crawler_sources.custom_paths` 发现，通过 `load_crawler(name, custom_path)` 以 `spec_from_file_location` 加载（含 mtime/size/inode/ctime 五元组 stamp 与字节码清理，`crawler_sources.py:118-168`）；同名冲突走 `javsp_web/crawler_resolution.py:335 resolve_source`（Go 已镜像）；复制/文案能力用 AST 扫描 `plot`（Go `crawlerconfig/pyscan.go` 已镜像）；Sakura 插件（`javsp_web/sakura_host.py`+`sakura_scrape.py`+`sakura_contracts.py` HOST_API_VERSION 18）是独立的 Python 沙箱生态；人工浏览器是 Python+UC+noVNC。

**推荐策略：三层共存，不弃 Python**

| 层 | 谁 | 执行位置 | 兼容方式 |
|---|---|---|---|
| L1 内置 20 站 | Go `internal/crawler/sites` | Go 进程内 | `crawlerconfig` 名字集合保持；`SOURCE_CHOICES` 中 `built_in` 指向 Go 实现 |
| L2 用户自定义 `.py`、同名 `custom`、Sakura 插件、未迁移站点 | Python 桥接进程 | `go/internal/crawler/python_bridge.go` 起一次性子进程（或常驻 worker 池）：`python -m javsp_web.crawler_bridge --crawler <name> --dvdid <id> --config <yml>` → 单行 JSON（MovieInfo map 或 error{kind,message,status_code}） | 复用 `crawler_sources.load_crawler`、`crawler_resolution`、CookieCloud 文件、`JAVSP_*` 环境；stderr 走日志；超时/取消杀进程；`SOURCE_CHOICES=custom` 走此路径；`skipped`/`health_status` 映射成同一 `CrawlError` |
| L3 新站声明式 recipe（未来） | Go `internal/crawler/recipe` | Go 进程内 | YAML 规则（参考 javscrape `rule/rule.go` 但用 Goquery/XPath 子集 + 明确错误语义），给用户「不改代码也能加站」，不替代 L2 |

**为什么要保留 L2**：`docs/reports/same-name-crawler-version-143.md` 与 `crawler_resolution.py` 的整套复杂度说明「用户目录会覆盖/并列内置爬虫」是既有产品语义；Sakura 插件是 Python 打包生态（`plugin-preflight-interpreter`、`plugin-install-concurrency-e2e` 等报告）；人工浏览器/UC/noVNC 是 Python 进程。**在 Go 侧完成 L1 后，L2 只在存在自定义/插件/未迁移源时启动**，普通用户（全内置、最新 Go 版本）完全不再起 Python 抓取进程。
**迁移顺序**：L1 全部 20 站上线并经过一轮 NAS 验收后，再把「同名 built-in 优先」切到 Go；`custom` 同名的用户文件始终走 L2（与今日语义一致：显式 `custom` 才用自定义）。
**禁止**：不要在 Go 里「重新实现 Python AST/exec」来运行用户脚本（不可维护且安全面更大）；不要悄悄删除 `data/crawlers` 或改 `JAVSP_WEB_CUSTOM_CRAWLERS_DIR` 名。

### 4.11 NFO / 组织 / 事务是否需要 Go 化

| 能力 | Python 现状 | Go 现状 | 建议 |
|---|---|---|---|
| NFO 生成（`nfo.py`） | lxml 序列化，字段顺序固定，`atomic_text` | 只有「保留式编辑/合并」（`go/internal/artwork/nfo.go`、`metadata.go`、`nfo_copy` 等价） | **P4**：先做「Go 生成 vs Python 字节 diff」的 parity 工具与 golden，再决定是否切换；不阻塞 191 |
| 文件组织/事务（`organization.py`、`datatype.Movie.prepare_organization/rename_files`、`transaction_recovery.py`） | 目录锁 O_EXCL、`.javsp-txn-*` 暂存、journal、fsync、部分发布、manual cover/fanart marker 保护 | `go/internal/fnos` 有 trimmedia 事务/备份/审计，`artwork` 有发布保护 | **独立立项**：风险高（crash recovery/跨 FS/Windows 文件语义），不在 provider 重写里做；provider 层只保证 MovieInfo 完整可序列化 |
| 聚合 `info_summary` | 纯 Python 逻辑 | 无 | **可随 P1/P2 在 Go 做**（纯函数、高价值：让 Go 拿到结构化结果直接写库/出 NFO 前预览），与 `MovieInfo` 对齐同一批 |
| 翻译（`web/translate.py` 引擎链 + AI） | baidu/bing/claude/openai/google/mymemory | 无 | P4 或与 aichat 统一；先保留 Python |
| 健康探针（`health_probe.py`） | Python 进程跑 `parse_data` | Go 侧有 `sidecar/health_probe.go` 镜像 | P3 后切到 Go provider（`Prober` 接口），`JAVSP_HEALTH` 输出格式不变 |
| 复制/文案（`movie_copy.py`、`copy_crawlers.py`、DMM GraphQL 文案） | Python | `crawlerconfig/copy.go` + `pyscan.go` 已镜像注册面 | Go 侧已有 `JAVSP` 之外独立 GraphQL 文案请求逻辑可参考 `movie_copy.py:16-40`；建议 P2 后单独移植（`fanza`/`jav321` plot 读取） |

**结论**：provider 层只负责「给 MovieInfo 填值 + 正确报错」；聚合可顺带；NFO/组织/事务/翻译/自定义与浏览器保留 Python，待 P4 逐项 parity 后再谈 Go 化。

### 4.12 可观测性、安全与协议冻结清单

- 事件前缀与 JSON 键冻结（见 2.2/4.6）；新增调试字段只能追加，不能改名/删。
- 日志脱敏：复用 `web/health.py:sanitize_reason`（URL、query、`token/secret/session/cookie/key=...`、IP、代理凭据全部替换）——Go 侧 `sidecar/health.go` 已有部分，需补齐与单测。
- CookieCloud/代理凭据/人工 token 不得出现在日志、事件、错误消息、HTTP API 响应（现状：`go/internal/crawlerconfig/sources.go` 头注释明确「No path or credential is ever returned to the browser」）。
- SSRF：Go provider 下载用户给的 URL 时限制 scheme/host（图片只允许 http/https、拒绝 localhost/链路本地/元数据地址——参考 javinizer `internal/ssrf`）；大小上限与超时同上。
- 请求头：UA 用统一默认 Chrome 头（不随机化，便于站点白名单与复现）；按站点覆盖 `Accept-Language`（javlibfix: `zh-TW,...`、javdbfix: `zh-CN,...`、jabusfix: `zh-TW,...`、fanza: `ja,en-US;q=0.9`、airavfix: `zh-TW,zh;q=0.9`）。
- 取消：任务取消 → 轮 ctx cancel → 所有 provider 请求立刻返回（`context` 传递到 `http.Client` 与 `BrowserPort`），`sidecar/ipc.go` 现有 kill 子进程逻辑保留给 L2/L3。

---

## 5. 迁移分批建议、parity 验证与风险

### 5.1 分批

| 批 | 范围 | 交付与验收 | 风险 |
|---|---|---|---|
| **P0 契约与骨架** | `internal/provider`（MovieInfo/Error/Registry/aggregate 接口）、`internal/crawlkit`（client/challenge/healthclass/budget/download/html/cookies/fs 端口）、`internal/crawler`（runner/events/health 骨架）、命令 `javsp-go crawl-one --crawler X --dvdid Y`（只读调试） | 单测：错误→health 状态表全绿；事件与 Python 录制流逐行等价；`config.yml` 键覆盖测试；`MovieInfo` JSON 与 Python `str(MovieInfo)` 键名一致（81 个 golden 载入/回写） | 低（不动线上路径） |
| **P1 13 个纯静态站** | `jav321fix, airavfix, avsox, avwiki, dl_getchu, gyutto, arzon, arzon_iv, fc2fan, fc2ppvdb, javmenu, njav, mgstage`（mgstage 含固定 cookie） | 每站：HTML 回放 fixture 测试 + golden JSON 字段全等（含编码 euc-jp、POST 表单、Referer 特判、本地图片拷贝、`hardworking` 分支）；事件流快照 | 低-中 |
| **P2 3 个 cookie/API 站** | `prestige, fanza, fc2` | fanza：GraphQL 请求体/响应校验 + legacy 排序 + geo/age 判定；fc2：`id.fc2.com`、200 提示页、review 评分、sample API；prestige：500=NotFound、403=Blocked、cookie 常量 | 中（站点改版/地区） |
| **P3 3 个 CF/登录/人工站 + 浏览器外置** | `jabusfix, javdbfix, javlibfix, javlib`；`crawlkit.BrowserPort` 接 FlareSolverr 与现有 Python 人工浏览器 | 挑战判定/会话重建/多域回退/证书回退/登录与权限页判定/人工 deferral gate/`BrowserChallengeError`；FlareSolverr 集成测试用本地 httptest 模拟 `/v1`；人工流程在 noVNC 夹具下回归 | 高（CF 变更、人工流程耦合） |
| **P4（另立项）** | 聚合 `info_summary` 落地、`health_probe` 切 Go、NFO 生成/组织事务/翻译/文案 Go 化、`data/crawlers` L3 recipe | 字节级 NFO diff；事务 crash 恢复夹具；NAS 双栈对照一周 | 高 |

**每批开关策略**：分批上线期间用 `JAVSP_WEB_SOURCE_CHOICES`/`disabled_built_ins` 与一个「ProviderEngine=go|python|shadow」预设（影子模式：只 Go 跑、Python 也跑、比较差异但不采用 Go 结果）灰度；无差异站点再切 go。影子模式的比较结果写 `data/` 诊断文件（不写用户目录）。

### 5.2 parity 验证方法（分四级 + 在线）

1. **解析级（字段全等）**
   - 基准 1：`vendor/JavSP/unittest/data/*.json` 81 个（javdb 11、javbus 11、airav 10、fanza 8、javlib 7、javmenu 5、jav321 5、avsox 5、dl_getchu 4、avwiki 3、prestige 2、mgstage 2、gyutto 2、fc2 2、arzon_iv 2、arzon 2）。**注意这些 fixture 早于 2026-10 的 airav.io 迁移与 2026-12 的 JavBus 年龄 cookie 改造**，需先用现 Python 重录一份作为新基准（旧 fixture 仅作字段形状参考）。
   - 基准 2：HTML 回放。为每站保存 1–3 个真实页面（仅本地/私有 CI artifact，不提交版权正文；可用压缩后放 `testdata` 并脱敏脚本与追踪参数），Go 用 `httptest.Server` 回放、断言 `MovieInfo` 与 Python 同输入结果**逐字段相等**（空白折叠、列表顺序、`score/duration` 字符串格式、`uncensored` 三态、`genre_id` 长度）。
   - 基准 3：每个站点对「正常/404/403/429/空页/结构变化/登录页/挑战页/重定向到首页/500」各一条夹具，断言 `Kind` 与 `health_status` 文案完全一致（对照 `web/health.py` 词表）。
   - 基准 4：列表/表格驱动的 `MovieInfo` 往返测试（`ToMap` → JSON → `FromMap` 字段不丢，动态键 `covers/big_covers/field_sources/preview_pic_groups` 保留）。
2. **事件级**：脚本化场景（多源成功/部分失败/超时/跳过/重试/人工 deferred）录制 Python 的 `JAVSP_PROGRESS` 行序列，Go 运行器输出必须逐行等价（键集合、值、顺序；时间戳除外）。`sidecar/health.go` 的 `note_crawler_event` 对 Go 流再跑一遍，健康记录与 Python 结果一致。
3. **端到端（双栈对照）**：同一 `config.yml` + 同一批本地视频 + 本地假站（httptest/可配置镜像），分别跑 Python 任务与 Go 任务，比较：任务记录字段、输出目录树、NFO 文本（若 P4 前仍是 Python 生成则只比较传给模板的 `MovieInfo` 字典）、下载图片 SHA256、`field_sources`。差异必须归因到明确规则，写进报告。
4. **在线冒烟（非 CI 阻断）**：等价 `tests/check_crawlers.py` 的 Go 命令 `javsp-go probe --source X --sample IPX-001`，夜间 job 跑全 20 站并对比 Python 结果（记录 `health_status`、耗时、`not_found`），只作为「站点改版预警」，失败不阻断合并；探针输出沿用 `JAVSP_HEALTH`。
5. **NAS 验收**：每批最少量：P1 选 3 站（如 jav321fix/avwiki/dl_getchu）、P2 选 fanza/fc2、P3 选 javlibfix/javdbfix/jabusfix 各实机刮削 5 部，核对 title/cover/stills/NFO/事件页/健康页；P3 必测人工接管（noVNC）与 CookieCloud 凭据透传（对应 `docs/reports/182-discovery-auto-uc.md` 的挑战处理验收方式）。
6. **CI 约定**：默认 `go test ./...` 仅 httptest 与 fixture，零外网；`-tags live` 才跑在线；Python 侧 `pytest tests/test_crawler_resolution.py tests/test_crawlers.py` 保持绿（现有回归网）。

### 5.3 风险登记

| # | 风险 | 证据/原因 | 缓解 |
|---|---|---|---|
| R1 | **脱离上游自维护** | 现役 4 个 fix 站（`jabusfix/javdbfix/javlibfix/jav321fix` 与 `airavfix`）都是本仓库自研，不是上游 Yuukiy/JavSP 或 JavSP-Go 代码（`vendor/JavSP/javsp/web/*fix.py`、`docs/reports/same-name-crawler-version-143.md`） | 把「站点契约测试 + 夜间 live probe + 健康页预警」当作 Go 化的前置条件；Go 站点实现按「一个站点一个文件 + 一个夹具文件 + 一个错误语义测试」模板化，降低改版维护成本 |
| R2 | **反爬不可 Go 化** | CF JS 挑战/UC 补丁 cookie（`javsp_web/browser_uc.py`）、人工 noVNC（`manual_browser_api.py`）都在 Python；纯 Go 无法解 JS 挑战 | 明确边界「Go HTTP/解析 + 外部 FlareSolverr/人工浏览器服务」；`BrowserPort` 抽象；不要删除 Python 浏览器栈；容器保留 chromium/UC/noVNC |
| R3 | **站点行为细节回归** | euc-jp（`dl_getchu/gyutto`）、POST 表单（`jav321fix`）、Referer 特判（`arzon`）、age cookie 固定值（`dv=1/adc=1/__age_auth__/age_check_done`）、403=地区 / 500=NotFound（prestige）/200 提示页=NotFound（fc2）、429 不重试、`preview_pic_groups`、`respect_site_avid` 多数票、`use_javdb_cover`、`hardworking` 分支、`parse_data_raw→retry=1`、`cid_with_dvdid` 双源、manual deferral gate、重试黑名单 | 每条在 P0/P1 写成表驱动测试（§5.2）；移植时以「逐行对照 Python 源码」为 SOP，不凭记忆重写 |
| R4 | **许可与归属** | 本仓库 GPL-3.0（`README.md:154`，vendor GPL-3.0）；metatube Apache-2.0；javinizer/javflow MIT；javscrape Apache-2.0；JavSP-Go GPL-3.0 | 参照设计不算抄代码，但复制片段须在文件头注明来源+许可证并保留 NOTICE；避免把 GPL 代码拷进未来可能拆分的非 GPL 模块；新增依赖优先选 MIT/BSD/Apache（goquery 已是 BSD，`golang.org/x/text` 已是 BSD） |
| R5 | **并发/限流** | 20 源并发 + 重试 + FS = 峰值请求多；站点 429/封 IP（`web/health.py` 有 `ip_banned/geo_blocked` 分类） | 全局与每站限流（参考 javinizer `internal/ratelimit`）、共享 `crawl_site` 去重、复用健康 skip 文件；`MaxConcurrentProviders` 可配但不进 config.yml（走内部常量或环境变量） |
| R6 | **两套镜像/站点知识漂移** | `web/proxyfree.py`（tellme.pw/javbus.one/github javlibcom/页脚）与 `javsp_web/discovery.py` 的 `SOURCES`/`browser_manager` 是两套 | Go 侧新建 `internal/sitesources` 统一站点表，先镜像 Python 两个来源，后续收敛；P3 前不改变现有 discovery 行为 |
| R7 | **自定义生态被破坏** | `data/crawlers/*.py` 用户文件、Sakura 插件（HOST_API_VERSION 18）、复制刮削器 AST 识别、`JAVSP_WEB_SOURCE_CHOICES` 同名语义 | L2 桥接保留全部语义；`crawlerconfig` 不动；每次发布跑 `tests/test_crawler_resolution.py`、`test_crawler_resolution_cache.py`、`test_vendor_loading.py` |
| R8 | **可观测性契约漂移** | 下游 `javsp_web/tasks.py:405-523` 与 `sidecar/health.go:753` 按 `stage/status/health_status/reason` 解析事件 | 事件常量集中在 `internal/crawler/events.go` 并有「与 Python 录制流逐行 diff」测试；`sanitize_reason` 对齐 |
| R9 | **性能收益不确定** | Python 现状是每片一个子进程 + 每源线程；Go 内进程可省启动与内存，但图像/浏览器/ffmpeg 仍在 Python | P1 后测「单片耗时/内存/子进程数」对比并写报告；不要把 Go 化宣传为速度提升，先看 A9 的冷启动/峰值基线 |
| R10 | **回滚路径** | 双栈切换需可逆 | 保留 `ProviderEngine=python` 开关，任务记录里记 `provider_engine`，可一键回退；`vendor/JavSP` 不删 |

### 5.4 需要协调者决策的开放问题

1. **L2 桥接的进程模型**：每次调用一次性子进程（简单、慢）还是常驻 worker 池（快、需管生命周期/崩溃重起）？建议先一次性（自定义 crawler 使用量低），常驻池另立。
2. **`MovieInfo` Go 表示**：struct+`ToMap`（类型安全、迁移干净）还是 `map[string]any`（与 Python 动态字段 100% 兼容）？建议 struct + 显式动态键，并在 `aggregate` 输出处转 map。
3. **`resolve_alias` 别名表**注入点确认（`__main__.py:63` 为空 dict，实际由 Web 侧写入？需 grep 注入源）。
4. **P4 范围**：NFO 生成与组织事务是否需要 Go 化（本报告建议独立立项，不阻塞 191）。
5. **是否允许新增第三方 Go 依赖**（goquery/cascadia、goimagehash、retryablehttp、`golang.org/x/text/encoding/japanese`、chromedp）：现有 `go.mod` 极简（只有 cron/x-image/x-net/x-text/yaml/sqlite）。建议最小集：`goquery`+`cascadia`（解析）、`x/text/encoding`（euc-jp，已有 x/text）、`retryablehttp`（重试，或自写 30 行）、`goimagehash`（可选）；chromedp **先不引入**（浏览器放外部服务）。
6. **灰度开关命名与位置**（`ProviderEngine` 放预设还是环境变量；影子模式诊断文件放 `data/task-logs/` 还是新目录）。

---

## 附：研读证据索引（文件:行）

**JavSP-Go（Icodezhan，Python fork，GPL-3.0）**
`javsp/web/javbus.py:19-33`（JAVBUS_HEADERS/AGE_GATE_TITLE/AGE_GATE_FORM）、`:46-65`（confirm_age_verification）、`javsp/web/base.py:127-131`（403 Just a moment → SiteBlocked）、`javsp/__main__.py:111-141`（crawl_with_retry 不重试集合 `:135`）、`javsp/web/jav321.py:52-56`（空 `urls` → MovieNotFoundError）、`javsp/web/javdb.py`（`base_url.rstrip("/")`、镜像回退旧版）、`README.md`（网络层升级/不重试/失败继续）。

**metatube-sdk-go（Apache-2.0）**
`provider/provider.go:13/30/46/85`、`provider/factory.go:21-45`、`provider/errors.go:10-15`、`provider/internal/scraper/scraper.go:29-90` + `option.go`（colly 选项/`WithDisableRedirects`/`WithCookies`）、`provider/javbus/javbus.go:46-64`（cookie dv/existmag/age + Referer + 禁重定向）、`engine/engine.go:114-141`（host 路由）、`engine/init.go:11/56/68/83-122`（init/停用/applyProviderConfig）、`engine/movie.go:90-147`（并发搜索）、`engine/image.go:15-90`（默认裁切位置/人脸 auto/`GetImageByURL`）、`engine/register.go:1-38`（32 provider）、`engine/register_exp.go`（4 experimental）、`common/fetch/fetch.go:66/71/80/140-155`、`common/number/number.go:16/45/52/59/70`、`imageutil/crop.go:13/18-36`、`imageutil/hash.go:19-46`、`imageutil/decode.go:20-31`、`imageutil/resize.go`、`detector/detector.go:22-45/56-90`、`model/movie.go:14-113`、`database/database.go:47-95`、`internal/envconfig/envconfig.go:20-80`、`translate/translate.go:10-70`、`route/search.go:17-33`。

**javinizer-go（MIT）**
`internal/models/scraper.go:245-275`（Scraper 接口）、`:210-240`（ActressInfo）、`:280-345`（ImageOnlyScraper/URLHandler/DownloadProxyResolver/ScraperQueryResolver/ContentIDResolver/HTMLParser）、`internal/scraper/registration.go:24-42`（RegisterAll 16 源）、`internal/challengedetect/challenge.go:17-53`、`internal/httpclient/README.md` + `scraper_client.go:59/148/195` + `factory.go:77` + `presets.go:8`、`internal/scrape/errors.go:10-56`、`internal/scrape/circuit_breaker.go:17/25/53`、`internal/imageutil/poster.go:20-75/88-160`、`internal/imageutil/crop.go:30-60`、`internal/scraperconfig/config.go`（ProxyConfig/profiles 反序列化）、`internal/scraper/dmm/browser.go`、`docs/16-architecture.md`、`docs/02-configuration.md:435`、`docs/08-migration-guide.md`。

**javscrape/go-scrape（Apache-2.0）**
`rule/rule.go`（Rule 结构）、`templates/javbus.toml`（声明式 actions 示例）、`core/grab.go`、`internal/scrape_impl.go:32-60`、`cache/*`、`network/proxy.go`。

**javflow（MIT）**
`wails-shell/go.mod:9-11`（metatube v1.4.0 + chromedp + wails）、`wails-shell/internal/librarymetadata/service.go:20-29/254`、`wails-shell/internal/crawlrequest/browser_fallback.go:43-160`（chromedp 兜底/反检测脚本 `:101`/资源屏蔽 `:112`/年龄确认点击 `:129-140`/cookie 回收 `:154`）、`wails-shell/internal/antiblock/service.go:10-33/347`、`wails-shell/internal/crawlfetch/service.go:29-40`（ServiceOptions）、`wails-shell/internal/crawlexecution/*`（phases/state_machine/reconciliation）、`wails-shell/internal/crawlrunner/*`。

**本仓库（基线 16571608）**
`vendor/JavSP/javsp/crawler_sources.py:11/17/18/22/30/46/50/78/135`、`vendor/JavSP/javsp/web/base.py:60-99/127-131/294-355`、`vendor/JavSP/javsp/web/exceptions.py`、`vendor/JavSP/javsp/web/health.py:29/52/167/178/223`、`vendor/JavSP/javsp/web/mirrors.py`、`vendor/JavSP/javsp/web/parsing.py`、`vendor/JavSP/javsp/web/proxyfree.py:16-80`、`vendor/JavSP/javsp/web/translate.py:30-66`、`vendor/JavSP/javsp/flaresolverr.py:91/211/276/282`、`vendor/JavSP/javsp/__main__.py:63-98/103-349/350-505/932-1200/1397-1413`、`vendor/JavSP/javsp/datatype.py:17-100/125-250/252`、`vendor/JavSP/javsp/config.py:92-212/330+`、`vendor/JavSP/javsp/nfo.py:13-127`、`vendor/JavSP/javsp/organization.py:1-141`、`vendor/JavSP/javsp/poster_crop.py:1-60`、`vendor/JavSP/javsp/progress.py:13/51-68`、`javsp_web/crawler_resolution.py:1-40/335/426/445/463`、`javsp_web/copy_crawlers.py:1-85`、`javsp_web/health_probe.py:14-20/63`、`javsp_web/source_health.py`、`javsp_web/sakura_scrape.py:1-45`、`javsp_web/sakura_contracts.py:10-70`、`javsp_web/browser_uc.py:1-60`、`javsp_web/discovery.py:45-73/171-235`、`javsp_web/tasks.py:2960-3010/405-523`、`go/internal/crawlerconfig/{sources,resolution,store,pyscan,handlers,routes}.go`、`go/internal/sidecar/{ipc.go:259,health.go:87/753,manual_browser.go:26-50,cookiecloud.go,config.go,yaml.go,env.go:15-40}`、`go/internal/tasks/queue.go:400-431`、`go/internal/contracts/contracts.go:28-50`、`go/internal/artwork/{nfo,metadata,covercandidates,local_stills,retry}.go`、`go/internal/imaging/{decode,derivative,collage,cachekey}.go`、`go/internal/fnos/*`、`docs/reports/182-discovery-auto-uc.md`、`docs/reports/same-name-crawler-version-143.md`。

**黄金夹具**
`vendor/JavSP/unittest/data/` 共 81 个 `{id} ({crawler}).json`（javdb 11、javbus 11、airav 10、fanza 8、javlib 7、javmenu 5、jav321 5、avsox 5、dl_getchu 4、avwiki 3、prestige 2、mgstage 2、gyutto 2、fc2 2、arzon_iv 2、arzon 2）——注意时间早于 2026-10 airav.io 迁移与 2026-12 JavBus 年龄 cookie 变更，移植前需用现 Python 重录。