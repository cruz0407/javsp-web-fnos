# 269 · 新增 MissAV 爬虫（fanart + 简介，无剧照）

- 基线：`origin/main @ bb2977de2e7ccb0a13596071fd6510e3cbe56719`
- 分支：`cruz0407/missav-crawler`（本地 commit，不 push、不部署）
- 结论：新增可选内置修复版爬虫 `javsp.web.missavfix`；详情页只输出 `cover`（横版 fanart，来自 `og:image`）与 `plot`（`og:description` / `meta description`），从不写 `preview_pics`。已接入文案来源目录（可选 `missavfix`，别名 `missav`），默认刮削列表与默认文案列表（`dmm, jav321`）均未改变。Cloudflare 挑战优先走现有 CookieCloud 注入（按 `missav.live` / `missav.ws` 域名分别匹配），其次镜像回退，只有预设显式开启 FlareSolverr/人工验证时才会在最后调用，否则给出带 CookieCloud 指引的安全错误。

## 1. 站点字段证据（仅结构）

2026-12-26 现场只读结构核对（不保存/输出页面正文、标题或图片内容）：

- 任务给定核对：`https://missav.ws/cn/nmsl-026` 返回 `HTTP 403 cf-mitigated: challenge`；`https://missav.live/cn/nmsl-026` 同路径 200、HTML ~231KB。HTML 中存在 `<title>`、`meta[property=og:image]`（host `d.surrit.com`、jpg）、`meta[property=og:description]` / `meta[name=description]`（非空）以及 Alpine `x-data` / `:data-src` 模板图；**没有剧照字段**。
- 本次在未携带 CookieCloud Cookie 的工作区复核 `https://missav.live/cn/nmsl-026`：返回 `403`，响应头 `cf-mitigated: challenge`（5218 B，Cloudflare 挑战页仅含 `robots` / `viewport` meta，无 `og:*`、无 `<h1>`）。这验证了该站从本机无 Cookie 直连会被挑战，也说明必须走 CookieCloud 路径而不是伪造成功。
- 未验证项：真实 `og:image` 的宽高/比例（结构核对未见 `og:image:width`/`height`），以及页面简介节点的 DOM 结构。因此解析只使用静态 `meta` 字段，不依赖 JS 执行，也不猜测未验证的 DOM class。

## 2. 解析字段与来源

`vendor/JavSP/javsp/web/missavfix.py`：

| 字段 | 来源 | 规则 |
| --- | --- | --- |
| `movie.dvdid` | 请求番号规范化 | 大小写/连字符归一（`nmsl-026` → `NMSL-026`，`FC2-PPV-1234567` → `FC2-1234567`）；再用最终 URL、`link[rel=canonical]`、`og:url`、标题校验，错片抛 `WrongCodeError`，无法确认番号抛 `WebsiteError` |
| `movie.title` | `og:title` → `twitter:title` → `<h1>` → `<title>` | HTML entity 解码、空白清理；去掉尾部 `- MissAV` 站点后缀与重复番号（含 `【CODE】` 前缀），只剩站点名/番号时跳过该候选 |
| `movie.plot` | `og:description` → `meta[name=description]` → `twitter:description` | HTML entity 解码、空白清理、上限 4000 字符；为空时保持 `None`（copy 任务识别为 `empty_plot`） |
| `movie.cover` | `og:image`（备选 `twitter:image`） | 仅接受 `IMAGE_HOSTS`（`surrit.com` / `missav.live` / `missav.ws` 及子域）的 http(s) 地址；若 meta 提供宽高则必须为横图（宽 > 高且宽 ≥ 320）；无尺寸时拒绝路径含 `poster/thumb/preview/sample/still/small/mini` 的地址；**不抓取 DOM 中 Alpine `:data-src` 卡片图/竖版 poster** |
| `movie.url` | 规范化 canonical（同域且番号一致）否则最终响应 URL | 只保留 MissAV 域 |
| `preview_pics` / `preview_pic_groups` | 不设置 | 站点无剧照；字段保持 `None`，合并时不会覆盖其他来源剧照 |
| 演员/日期/分类 | 未解析 | 没有可验证的稳定 DOM 证据，按任务要求不猜测；可后续单独补 |

解析函数是纯静态 HTML 处理，测试 fixture 为中性合成 HTML（`tests/fixtures/site-adapt/missav-detail.html`，番号 `SAMPLE-001`，图片使用 `img.example.test`）。

## 3. 网络、镜像与 CookieCloud

### 3.1 入口与镜像

- 候选根地址：`network.proxy_free.missav`（`CrawlerID.missav`，`vendor/JavSP/config.yml` 默认 `https://missav.live`）优先，随后 `https://missav.ws`、`https://missav.live` 去重回退；切换 .ws 为优先只需在预设「网络 → 免代理站点」把 `missav` 改为 `https://missav.ws`。
- 只允许 `missav.live` / `missav.ws` 及其子域；同站重定向（例如 `/dm170/cn/...`）手动跟随最多 4 跳，跨站重定向在发送 Cookie 前停止并报 `WebsiteError`。
- 每个番号最多对 2 个候选域名各请求一次（429 立即停止，不重试）；正常刮削仍受 JavSP `network.retry` 有界重试约束。

### 3.2 CookieCloud 实际取用方式（不记录 Cookie 值）

1. Web 任务/爬虫测试/封面搜索启动 worker 前，`javsp_web/tasks.py` 已把 CookieCloud 同步结果快照写入 `data/task-cookiecloud/<task>.json`（或封面搜索临时文件），并通过环境变量 `JAVSP_COOKIECLOUD_FILE` 传给子进程；任务结束后删除临时文件。
2. `missavfix` 每次请求候选 URL 时调用 `javsp.cookiecloud.cookie_entries_for_url(url)`（现有统一入口）读取该快照，按目标 host 匹配：`host == domain` 或 `host.endswith('.' + domain)`。因此 `missav.ws` 与 `missav.live`（包含 `.missav.live` 归一化后的键及 `dm170.missav.live` 等子域）各自只取本域 Cookie，两个域名不串用，其他站点 Cookie 不会发送给 MissAV。
3. 过滤语义与 `javsp_web/discovery.py::_cookiecloud_cookies` 一致：始终丢弃 `_cfuvid` 与 `__cf_chl*`（进行中的挑战状态）；`cf_clearance` / `__cf_bm` 仅在 `JAVSP_CF_COOKIE_PASSTHROUGH` 开启时发送（默认开启；`0/false/off/no` 关闭），其余 Cookie 原样发送；模块级 `request.cookies` 可覆盖同 CookieCloud 键。
4. 浏览器兜底时使用 `javsp.web.base._browser_cookies(url, request.cookies)` 把 CookieCloud 元数据交给现有 FlareSolverr/人工验证通道；FlareSolverr payload 与浏览器注入仍按各自既有逻辑再次过滤（`tests/test_flaresolverr.py`、`tests/test_bd_fingerprint.py`、`tests/test_discovery_subscriptions.py` 覆盖）。
5. 会话一致性：模块使用单一模块级 `Request()` 与固定 `User-Agent`/`Accept-Language`，两个域名、两次请求使用同一 UA；不打印 Cookie 值或原始页面 HTML。注意 `cf_clearance` 与出口 IP/UA 绑定，CookieCloud 导出的 Cookie 需来自相同 UA/IP 才可能通过，这是一个真实站点未验证项（见 §7）。

### 3.3 Cloudflare / 错误分类

处理顺序（符合业主「CF 走 CookieCloud，不以 FlareSolverr/人工验证为主路径」）：

1. 直连请求由 `_request_candidate` 使用 `bounded_request`（现有请求超时/代理/网络预算）携带当前域名 CookieCloud Cookie；先尝试配置镜像。
2. 若返回 `cf-mitigated: challenge` 或挑战页标记（`javsp.flaresolverr.is_challenge`），记录挑战并尝试下一个镜像（`missav.ws` ↔ `missav.live`），每个请求按当前域名重新选 Cookie。
3. 所有镜像都挑战/被拒后才检查预设网络配置：仅当 `flaresolverr_enabled` 或 `manual_browser_enabled` 为 true 时，调用现有 `browser_fallback`（一次）；否则抛 `BrowserChallengeError`。错误信息只包含域名与 `cf_clearance`/`__cf_bm`、CookieCloud 过期/不匹配或 `JAVSP_CF_COOKIE_PASSTHROUGH` 提示，不含 Cookie 值或页面正文。

分类映射：

| 情况 | 异常 | copy attempt result | health |
| --- | --- | --- | --- |
| 404/410 | `MovieNotFoundError` | `not_found` | `not_found` |
| 页面/规范 URL/标题对应其他番号 | `WrongCodeError`（新增，`javsp.web.exceptions`） | `wrong_code` | `invalid_response` |
| 403 CF 挑战 / 挑战页 | `BrowserChallengeError`（`SiteBlocked` 子类） | `blocked` | `challenge_required` |
| 401 / 登录/年龄确认页 | `CredentialError` | `manual_verification` | `credential_error` |
| 普通 403 | `SiteBlocked` | `blocked` | `blocked` |
| 429 | `SiteBlocked`（立即停止） | `blocked` | `blocked` |
| 其他 4xx/5xx、空页面、缺少标题/番号 | `WebsiteError` | `parse_error` | `http_error` |
| 网络/超时 | `requests.RequestException` / `Timeout` 透传 | `network_error` / `timeout` | `network_error` / `timeout` |
| 空简介 | 不抛异常，`plot=None` | `_crawler_copy` 抛 `empty_plot` | — |

为让 `WrongCodeError` 与 `BrowserChallengeError` 在文案链中分类准确，`javsp_web/movie_copy.py::_exception_status` 做了最小改动（`WrongCodeError` → `wrong_code`；`BrowserChallengeError` → `blocked`），未改动 Jav321 解析逻辑。

## 4. 是否内置与启用方式

- 已作为**内置可选修复版爬虫**加入 `vendor/JavSP/javsp/web/missavfix.py`；`built_in_paths` 自动发现，无需放入 `data/crawlers`。同时补 `JavSPWeb.spec` 的 hiddenimports（PyInstaller 冻结包）。
- 加入 `OPTIONAL_FIX_CRAWLERS`（Python 与 Go `OptionalFixCrawlers`）：不进入默认 `config.yml` 刮削列表；自动封面探测脚本在未显式选择时也会跳过它，避免对所有用户新增网络请求。
- 刮削启用：预设「爬虫列表」添加 `missavfix`（按顺序放在合适位置，见 §5 封面优先级）；或 YAML：
  ```yaml
  crawler:
    selection:
      normal: [missavfix, jabusfix, javdbfix, javlib, jav321fix]
  ```
- 文案（补简介）启用：预设「影片简介 → 文案爬虫」添加 `MissAV（修复版）`（`missavfix`）；YAML：
  ```yaml
  copywriting:
    fetch: true
    copy_crawlers: [dmm, missavfix]
  ```
  也接受旧/简写 `missav` 并归一化为 `missavfix`（`javsp_web.copy_crawlers.COPY_SOURCE_ALIASES` 与 Go `CopySourceAliases` 同步）。默认 `copy_crawlers` 仍为 `["dmm", "jav321"]`，不强制改变已有预设，无需迁移。
- 文案来源目录标签：`MissAV（修复版）`（Python `CRAWLER_LABELS`、Go `crawlerconfig.CrawlerLabels` / `artwork.copyCrawlerLabels` / `tasks.copySourceLabels`、前端 `film-copy.ts`）。

## 5. 来源合并、封面与剧照边界

- `javsp/__main__.py::info_summary` 按预设爬虫顺序收集 `covers`；`cover` 默认取 `covers[0]`。因此**将 `missavfix` 排在现有封面来源之前时，其 fanart 会成为最终 `cover`**；排在后面时保留已有更早来源的封面。这是现有字段优先级语义，已在报告中明确，测试验证了 `existing` 在前时现有封面保留、`covers` 追加 fanart。若用户不希望 MissAV 覆盖现有封面，把它排在封面来源之后或只作为文案来源使用。
- MissAV 不提供剧照：`missavfix` 不写 `preview_pics` / `preview_pic_groups`。合并时 `preview_pics` 只从已有来源聚合，不会因 MissAV 为空而覆盖或清空已有剧照（合并层测试断言已有 `preview_pics` 保持；`apply_to_info` 测试断言 copy 只改 `plot`，`title`/`cover`/`preview_pics` 不变）。
- copy 任务只读取 `movie.plot`，不触碰封面/剧照文件；`movie_copy.apply_to_info` 仅替换 `plot`，保留其他字段。

## 6. 测试与结果

新增测试：

- `tests/test_missav_crawler.py`（24 项）与 `tests/test_missav_copy.py`（8 项），以及 `tests/fixtures/site-adapt/missav-detail.html` 中性 fixture。覆盖：正常详情（og:image/og:description）、标题去后缀/去番号重复/HTML entity/空白、URL 与规范 URL 错片拒绝、404/not_found、403 CF 挑战/普通 403、429、5xx、超时/网络、登录页、空 plot、空 cover、竖版/poster 路径/未知图片宿主不作为 cover、同站重定向与跨站重定向保护、无效番号不发请求、CookieCloud 双域名命中与隔离、缺失/过期 Cookie、`JAVSP_CF_COOKIE_PASSTHROUGH=0`、镜像切换、浏览器兜底调用顺序（默认不调用）、健康分类、copy 源注册/标签/别名/默认值、copy 链成功/空简介/错片/blocked 分类、合并层 cover/preview_pics 优先级。
- Go：`go/internal/crawlerconfig/missav_test.go`、`go/internal/artwork/copy_missav_test.go`、`go/internal/tasks/missav_label_test.go`、`go/internal/httpsrv/config_missav_test.go`。
- 前端：`frontend/tests/film-copy.test.ts` 新增 `copySourceLabel('missavfix')` 断言。

本机（Windows，Python 3.12 `C:/Users/CRUZ/AppData/Local/Programs/Python/Python312/python.exe`）：

| 命令 | 结果 |
| --- | --- |
| `python -m pytest tests/test_missav_crawler.py tests/test_missav_copy.py -q` | **32 passed, 2 subtests passed** |
| `python -m pytest tests/test_copy_crawlers.py tests/test_movie_copy.py tests/test_official_crawlers.py tests/test_crawler_resolution.py tests/test_scrape_copy.py tests/test_config_validation_messages.py tests/test_source_health.py tests/test_flaresolverr.py -q` | 161 passed；1 失败 `test_source_health.py::test_probe_subprocess_emits_a_result` 为 Windows 子进程输出编码（`\ufffd`）导致，与本改动无关 |
| `python -m pytest tests/test_copy_concurrency.py tests/test_scrape_logging.py tests/test_smart_copy.py tests/test_actor_fetch.py -q` | 62 passed, 5 subtests |
| `python -m pytest tests/test_config_access.py tests/test_crawler_resolution_cache.py tests/test_cover_progress.py tests/test_smart_gap.py tests/test_daily_workflow.py tests/test_vendor_loading.py tests/test_manual_verification_binding.py tests/test_scrape_parallel.py tests/test_discovery_subscriptions.py -q` | 153 passed；1 失败 `test_scrape_parallel.py::test_scrap_interval_paces_request_starts_while_downloads_overlap` 为 Windows 计时抖动（间隔差 0.038s vs 0.04s 阈值） |
| `PYTHONPATH=vendor/JavSP python -m pytest vendor/JavSP/unittest/test_offline_contract.py -q` | **3 passed** |
| `cd go && CGO_ENABLED=0 go test ./...` | 所有包 ok；仅 `internal/sidecar` 的 `TestBridgeManagerRealBridgeScriptIntegration` 失败（本机未运行浏览器 bridge，环境项），改动包 `crawlerconfig`/`artwork`/`tasks`/`httpsrv` 均 ok（含新增 Go 测试） |
| `node --experimental-strip-types --disable-warning=ExperimentalWarning --test tests/film-copy.test.ts`（frontend 目录） | **8 passed** |
| 全部前端 node 测试 | 264 passed；`tests/query-refresh.test.ts` 因缺少 `node_modules` 依赖（未安装依赖）失败，未改动该测试 |

本机无法跑/未跑的项：

- `frontend` 的 `tsc --noEmit`（typecheck）因工作区无 `node_modules` 未运行；改动仅为新增一个标签常量与 `PROXY_SITES` 一项，fixture 测试通过。
- Go `CGO_ENABLED=1` 的 `go vet` / WebP golden 测试未在本机运行（按仓库历史：本机无 gcc/libwebp，由 CI 跑）。
- 真实站点、真实 CookieCloud、NAS 部署、copy 任务实跑均未执行（任务要求不访问真实账号/不部署）。

## 7. 未验证项与 NMSL-026 预期

- **真实站点 DOM**：本次复核 `missav.live` 无 Cookie 返回 403 CF 挑战，未能再次读取详情页；`og:image` 的实际宽高比、`og:description` 的真实文本结构、是否存在稳定演员/日期/分类节点均未验证。解析器对 `og:image` 仅在提供尺寸时强制横图；无尺寸时依赖可信图片宿主 + 非 poster/缩略图路径，这仍存在把竖图误判为 fanart 的风险（报告如实保留，不声称已确认）。
- **NMSL-026**：按任务给定的静态结构证据（`og:description`/`meta description` 非空、`og:image` 为 `d.surrit.com` jpg），在 CookieCloud 能通过 CF 的前提下，**预期可补到 `plot`**；**`cover` 预期可从 `og:image` 取得横版 fanart**，但因未能验证真实宽高比例，不能保证；若真实 `og:image` 为竖版且无尺寸 meta，解析器会按路径/尺寸规则保守处理，可能不设置 cover 而不是误用 poster。最终仍需在可访问的部署上以真实 CookieCloud 验证（未执行）。
- **NAS 部署 / copy 实测 / FlareSolverr 真实服务**：未验证。
- **UA/会话**：模块固定使用 chrome UA；若 CookieCloud 中的 `cf_clearance` 由不同 UA/IP 的浏览器签发，Cloudflare 仍可能挑战并返回带 CookieCloud 指引的 `blocked` 错误（这是预期安全行为，不是绕过）。
- **剧照**：站点无剧照，未尝试从页面提取任何类似剧照的元素。
