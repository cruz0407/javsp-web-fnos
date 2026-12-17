# 191·P2 3 个 cookie/API 站 Go provider 交付报告（纯 Go，无 python_bridge）

- 分支：`cruz0407/191-p2`（从 `go-full@ad1715f0` 建，含 P0）
- 模型：`deepseek-official/deepseek-flash`
- 范围：仅新增 `go/internal/crawler/sites/`（实现 + 测试 + `testdata`）与本报告；**未改** P0 契约/`crawlkit`/`provider`/`crawler`/`crawlone`/`main`/`go`/`main` 分支，未改 `go.mod`/`go.sum`、未改 `vendor/JavSP`。
- 3 站：`prestige`、`fanza`、`fc2`，逐行对照 `vendor/JavSP/javsp/web/{prestige,fanza,fc2}.py`，并复用 `javsp/web/parsing.py`、`javsp/artwork_validation.py`、`javsp/lib.py` 的语义。

## 1. 交付结构

```
go/internal/crawler/sites/
  common.go            公共 HTTP/CookieCloud/artwork_url/sample_image/JSON/Python 日期与时长/DOM 帮助器
  prestige.go          prestige parse_data
  fanza.go             fanza GraphQL catalog + legacy videoa/anime + legacy 搜索排序
  fc2.go               fc2 详情 + 200 提示页 + review 评分 + sample API + 星标评分
  register.go          显式 RegisterAll 注册 fanza/fc2/prestige（无 init 副作用）
  *_test.go            站点 golden parity、错误→health 表、MovieInfo 往返、事件流、register
  testdata/
    record_python_goldens.py  用当前 vendor Python 3 站模块回放本地 fixture 重录 golden（零外网）
    prestige/ fanza/ fc2/     本地 HTML/JSON fixture 与 Python 录制的 golden
    events/                   与 Runner 集成的事件流 golden（prestige 成功 / fanza 目录受限 / fc2 not_found）
```

### 1.1 公开接口

- `sites.RegisterAll(registry *provider.Registry) error`：显式注册 `fanza`、`fc2`、`prestige`，原子校验；`NewFanza/NewFC2/NewPrestige(deps provider.Deps)` 可用。
- 3 个 provider 均实现 `provider.MovieParser`（`Name()/Site()/Parse`）；`prestige/fanza` 实现 `CopySupport=true`，`fc2` 为 `false`（对齐 `_COPY_CAPABLE_BUILT_INS`）。
- 测试用 `hostRouter` 自定义 `http.RoundTripper` 把生产官方域名（`www.prestige-av.com` / `www.dmm.co.jp` / `video.dmm.co.jp` / `api.video.dmm.co.jp` / `adult.contents.fc2.com` / `id.fc2.com`）路由到 `httptest.Server`，**provider 代码不使用测试专用 URL 覆盖**，输出的 `MovieInfo.url` 与 Python 官方 URL 逐字一致；CI 零外网。

## 2. 逐站 parity 表

### 2.1 prestige（`vendor/JavSP/javsp/web/prestige.py`）

| 项目 | Python 行为 | Go 实现 | 覆盖测试/fixture |
|---|---|---|---|
| 请求 | `GET https://www.prestige-av.com/goods/goods_detail.php?sku={dvdid}`；cookie `__age_auth__=true`；CookieCloud 平铺 cookie 先合并、显式常量覆盖 | 同 URL；`mergedCookies` 先 CookieCloud 再显式 cookie；默认 UA 来自 `crawlkit` | `TestPrestigeParseMatchesPythonGolden` 断言 host/path/query/cookie |
| 500 | `MovieNotFoundError(__name__, dvdid)`，不重试 | `NotFoundError("javsp.web.prestige", dvdid)`，消息 `javsp.web.prestige: 未找到影片: 'ABC-000'` | 错误表 `500_means_not_found` / `500_with_body_still_not_found` |
| 403 | `SiteBlocked('prestige不允许从当前IP所在地区访问，请尝试更换为日本地区代理')` | `BlockedError` 同文案；health=`blocked` | 错误表 `403_region_block` 断言原文 |
| 404/429/其它 | `raise_for_status()` | 返回 `*crawlkit.HTTPStatusError`（404→not_found，429→http_error） | 错误表 `404` / `429` |
| 空/挑战/重定向 | lxml 空文档 ParserError；挑战页在运行时由浏览器回退处理 | 空体 `OtherError("Document is empty")`（health other，对齐 lxml ParserError→other）；2xx/503 CF 挑战页→`ChallengeError` 不进解析器；重定向登录页无容器→NotFound | 错误表 `empty_body` / `challenge_200` / `challenge_header_200` / `redirect_to_login_page` |
| 容器缺失 | `//section[@class='px-4 mb-4 md:px-8 md:mb-16']` 缺失→`MovieNotFoundError` | 同 class 精确匹配，缺失→NotFound | `structure_change_missing_section` |
| 字段解析 | `h1/span` 的 `.tail.strip()` 标题；封面 `c-ratio-image mr-8/picture/source/img/@src` 去 `?`；演员去空格；时长取首个 `\d+`；`発売日` href 取 `?date=` 后值；`メーカー/品番/ジャンル/レーベル` following-sibling；`商品紹介` `p.text`；`サンプル画像` img 去 `?`；缺失索引/属性→invalid_response | Go DOM 帮助器逐条对齐；`picture/source/img` 同时兼容 libxml（img 在 source 内）与 x/net/html（source 为空元素、img 为 picture 子级）；`NextAllFiltered("div")` 保持 following-sibling::div 收集语义（fixture golden 中 label 链接也被 genre 收集） | `detail.html` + `ABP-647.json` 逐字段全等；`structure_change_missing_required_field` |
| 赋值 | `url=请求URL`、`dvdid=页面值`、`title/cover/actress/publish_date/producer/genre/serial/plot/preview_pics`、`uncensored=false`；未设置 `big_cover` 保持 null | 同；空列表为非 nil `[]`，可选字段保持 nil | golden 全等（含 `big_cover:null`、`genre` 顺序、`actress` 去空格） |

### 2.2 fanza（`vendor/JavSP/javsp/web/fanza.py`）

| 项目 | Python 行为 | Go 实现 | 覆盖测试/fixture |
|---|---|---|---|
| 主请求 | `GET https://www.dmm.co.jp/digital/videoa/-/detail/=/cid={cid}/`（`cid=cid.strip().lower()`）；cookie `age_check_done=1`；Header `Accept-Language: ja,en-US;q=0.9` | 同 URL/小写 strip/CookieCloud+显式 cookie/请求头 | `TestFanzaCatalogMatchesPythonGolden`、legacy 测试断言 |
| cid 空 | `movie.cid.strip()` AttributeError→invalid_response | `InvalidResponseError`（health invalid_response） | `TestFanzaCIDRequiredAndIdentity` |
| 默认响应非 404 | `_parse_detail`：若最终 host=`video.dmm.co.jp` 且 path.rstrip=`/av/content` →受限状态检查→`_parse_catalog`；否则旧版 HTML 校验 `品番：` 与查询 casefold 相等后 legacy parser | 同流程；`video` host/path 判断、`fanzaLegacyNumber` normalize-space 比较；旧版缺少/不匹配 `品番`→`WebsiteError('FANZA 旧版详情缺少 CID 或与查询不匹配')` | `TestFanzaCatalogMatchesPythonGolden`、`TestFanzaDetailCatalogErrorHealthTable`、`TestFanzaLegacyDefaultErrorHealthTable` |
| GraphQL 请求体 | `POST https://api.video.dmm.co.jp/graphql`，`json.dumps({'query': _CATALOG_QUERY, 'variables': {'id': cid}})`（含空格分隔与 `\n` 转义），Header `Content-Type/Accept/Origin/Referer` | `pyJSONString` 复刻 Python ensure_ascii 字符串；手工拼装与 Python `json.dumps` **逐字节相同**（测试字面量 365 字节断言）；不发送 `age_check_done`（api_request 独立，仅 CookieCloud） | `TestFanzaCatalogMatchesPythonGolden` 断言 body 与全部请求头/cookie |
| GraphQL 响应校验 | 401/403/429→`SiteBlocked('FANZA 目录请求受限（HTTP N）')`；HTTP 错误 raise；非 JSON→WebsiteError；`data` 非 dict/缺 `ppvContent`/`errors` truthy→WebsiteError；`ppvContent:null`→NotFound；id 不等/非 dict→WebsiteError；title 非字符串或空白→WebsiteError | 同顺序与原文；`parseJSONAny` 拒绝尾随数据并保留 int/float 区别；`isTruthy` 模拟 Python truthiness | `TestFanzaCatalogValidationErrorTable` 18 例 |
| catalog 字段 | `makerReleasedAt` ISO→若有 tz 转 JST +09:00 取日期；`duration` 仅 Python int>0 时 `str(duration//60)`；`artwork_url`（dmm 强制 https、去占位图/折叠路径/去 fragment）；`_sample_image` 数字缩略图→`jp-N` 并保留 query；`preview_pics` 保序去重；maker/label/series/actress/director/genres 过滤空值；`url=https://video.dmm.co.jp/av/content/?id=...`；`genre_id` 同长；空列表为 `[]` | 同；`jsonInt` 区分 bool（Python bool 是 int 子类）/float/string；`sampleImage` 保留 query；`optionalString`/`fanzaNestedName` 保持 null/空串；日期 UTC 跨日、naive、+09:00、date-only 均测试 | `abc00123.json` golden + `TestFanzaCatalogFieldEdgeCases` 全部子例 |
| 旧版搜索 | `GET /search/?redirect=1&enc=UTF-8&category=&searchstr={cid}&commit.x=0&commit.y=0`（**参数顺序固定**）；`resp2html_wrapper`；`//ul[@id='list']/li/div/p/a/@href`；`_LEGACY_DETAIL` 严格匹配 host/path/cid casefold；detail URL 去 query、补尾部 `/`；dict 去重；`sort_search_result` 按 `(product,type)` 优先级稳定降序 | 同 query 字符串顺序；列表直接子链；`url.Parse`+host/cid 校验；归一化 detail URL；map 保序去重；`sort.SliceStable` 降序（等分保持输入序） | `TestFanzaGetURLsOfCIDFixture`（精确 query/候选顺序/去重/过滤）、`TestFanzaSortSearchResult` |
| 搜索错误/geo/age | 404→NotFound；401/403/429 或最终 path `/age_check/` `/login/`→`SiteBlocked('FANZA 请求受限，请检查访问地区和年龄验证状态')`；HTML 文本含 `not available in your region`→`SiteBlocked('FANZA不允许从当前IP所在地区访问，请检查你的网络和代理服务器设置')`；空/挑战/500 按通用规则 | 同文案/顺序；2xx/503 CF 挑战页→ChallengeError；空→OtherError；500→HTTPStatusError | `TestFanzaSearchErrorHealthTable` 11 例、`TestFanzaLegacyDefaultErrorHealthTable` 14 例 |
| legacy 候选循环 | 类型映射 `videoa/ppr/nikkatsu→videoa`，`anime/doujin→anime`；候选 404 skip；`MovieNotFoundError` continue；`WebsiteError`/`IndexError` 记 last_error 继续；其它（ValueError 等）直接抛出；最后 last_error→`WebsiteError('FANZA: 无法解析 CID {cid} 的候选详情')`，否则 NotFound | 同；`fanzaIndexError` 包装 IndexError 等价 `InvalidResponseError` 供候选循环捕获/默认路径按 invalid_response 上报，ValueError 类不包装不捕获；final WebsiteError 原文 | `TestFanzaLegacyAnimeFlowMatchesPythonGolden`（请求顺序 4 条与 golden）、`TestFanzaLegacyCandidateErrors` 3 例 |
| videoa parser | 标题/封面/配信開始日/収録時間/演员/監督/シリーズ/メーカー/ジャンル（`?keyword=` 或 `article=keyword` 链接过滤 + `split('=')[-1].strip('/')`）/品番/plot 首直接文本/preview img/@src/评分（`d-review__average strong` 首个 `\d+` ×2 格式 `%.2f`，否则 `平均評価` img 文件名 int）；`hardworking` 时抓 html5_player 脚本内 JSON 取 `src`（`//` 补 `https:`），脚本缺失 IndexError、JSON 解析异常忽略 | 同；评分旧分支 Python 赋 int，Go 受 P0 `score` 字符串契约约束写十进制字符串（见 §4）；`player.html` golden 验证 `preview_video` | `legacyv001.json`、`legacyv001-hardworking.json` golden；`TestFanzaHardworkingPlayerErrorCases` |
| anime parser | 标题/封面/発売日/収録時間（去 `分`）/シリーズ/メーカー/ジャンル（仅 `article=keyword`）/品番/plot `text_content().strip()`/`data-lazy` 原样 `/rating/N.gif` N/5 `%.2f` | 同；`data-lazy` 不经 URL 绝对化（与 lxml make_links_absolute 一致，golden 中保留 `/pics/anime_sample1.jpg`）；空 actress/director 为 null | `legacyd002.json` golden |
| 其它 | fanza 支持复制（plot）；无 parse_data_raw | `SupportsCopy=true`；无 RawRetryOne | `TestFanzaCIDRequiredAndIdentity` |

### 2.3 fc2（`vendor/JavSP/javsp/web/fc2.py`）

| 项目 | Python 行为 | Go 实现 | 覆盖测试/fixture |
|---|---|---|---|
| dvdid 校验 | `re.fullmatch(r'FC2[-_ ]*(?:PPV[-_ ]*)?([0-9]{5,7})', dvdid.strip(), re.I)`；不匹配裸 `ValueError('Invalid FC2 number: ' + dvdid)` | `ParseFC2ID` 同正则（剥离首尾空白，错误文案用原始输入）；`InvalidResponseError`，P0 health `_CODE_MISMATCH_RE` 匹配 `Invalid FC2 number` → not_found（与 Python health 一致） | `TestParseFC2ID` 12 例、`TestFC2ErrorHealthTable/invalid_number` |
| 请求/状态 | `GET https://adult.contents.fc2.com/article/{id}/`；404→NotFound；401/403/429 或最终 hostname=`id.fc2.com`→`SiteBlocked('FC2 拒绝请求，请检查访问地区及登录状态')`；其它 `raise_for_status` | 同；显式状态优先于挑战检测（保留 Python 403/429=Blocked）；500→HTTPStatusError；2xx/503 CF 挑战页→ChallengeError | `TestFC2StarsMatchesPythonGolden`、`TestFC2ErrorHealthTable` 19 例（含 id.fc2.com 跳转、404/401/403/429/500） |
| 200 提示页 | `string(/html/head/title)` 含中文/日文提示→`MovieNotFoundError(__name__, dvdid)` | 同标题检测先于容器解析；两条提示页分别测试 | `notice_page_chinese` / `notice_page_japanese` |
| 容器/结构 | `detail_container`：`items_article_left` 缺失时文本含 `just a moment/verify you are human/captcha/access denied`→Blocked 验证页；含日/中/英未找到 token→NotFound；否则 `WebsiteError('fc2: 页面缺少影片信息区域，可能是页面结构变化或返回了异常页')` | 同 token 与文案（文本 lower）；注意 `detail_container` 的 NotFound 用短名 `site='fc2'`（非 `__name__`），消息为 `fc2: 未找到影片: '...'`；空体→OtherError；挑战页优先 ChallengeError | `structure_change_no_container` / `access_denied_page` / `body_video_not_found_token`（断言短名原文） / `challenge_200` |
| 商品号校验 | `og:url` 缺失/空→`WebsiteError('FC2: 详情页缺少商品地址，无法确认商品号')`；`og:url` 与最终 URL host 必须为 `adult.contents.fc2.com`、path.rstrip 必须 `/article/{id}`；否则 NotFound | 同 host/path/`TrimRight('/')` 校验；重定向到首页/他商品/其它 host→NotFound | `missing_og_url` / `og_url_mismatch` / `redirect_final_path_mismatch` |
| 标题/字段 | `headerInfo/h3` 直接文本拼接后 strip，空→WebsiteError；`span/img/@src` 与 `og:image` 经 `artwork_url`；`items_article_info` 文本走 `strftime_to_minutes`（失败忽略）；`li` 首文本 normalize-space=`by` 下 `a` 文本=producer；`a.tag.tagTag` 全部直接文本=genre；`items_article_Releasedate` 所有后代文本 join 空格后取首个 `YYYY[/-]MM[/-]DD`；`ul[data-feed=sample-images]/li/a/@href` 经 `artwork_urls` 解析/去重/过滤占位图 | 同；`strftimeToMinutes` 使用 Python int 解析与 `RoundToEven` 银行家舍入；日期 join 空格；`artworkURLs` 过滤 `no_image/now_printing` 并去重；空 genre/preview_pics 非 nil `[]`；cover 顺序 thumb→big→首个 preview | `article.html` + `FC2-718323.json` golden、`TestFC2CoverFallbackAndIdentity` |
| 非 hardworking 评分 | `items_article_Stars/p/span/@class` 正则 `items_article_Star([0-5])\b` → 星数×2 格式 `%.2f` | 同；可跨多个匹配 a 找首个 attr | `FC2-718323.json`（`8.00`） |
| hardworking 评分 | `get_html(/article/{id}/review)`；`//ul[@class='items_comment_headerReviewInArea']/li`；`div/span/text()` 与 `''.join(span//text())` 均 isdigit 才计入，`reviews[score]=vote` 覆盖；总票≥2 → `sum(k*v)/total*2`；truthy 才写 `%.2f`；异常 `(RequestException,CrawlerError,ValueError)` 忽略 | 同；review fixture 得 `9.60`；少于 2 票不评分；重复 score 覆盖；非法条目跳过；review 500 忽略 | `FC2-718323-hardworking.json`、`TestFC2GetMovieScore` 5 例、`TestFC2HardworkingOptionalFailuresIgnored` |
| hardworking 预览 | `section.items_article_Contents/iframe/@src` 非空→`key=src.split('=')[-1]`→`GET /api/v2/videos/{id}/sample?key={key}`；dict 时取 `path`；请求/JSON 异常忽略 | 同 URL/原始 key；dict `path` 字符串写入 `preview_video`；失败/非 JSON/非 dict 忽略；无 iframe 不发 API | `FC2-718323-hardworking.json`、`TestFC2HardworkingWithoutIframeSkipsSampleAPI`、`TestFC2HardworkingOptionalFailuresIgnored` |
| 输出赋值 | `dvdid=FC2-{id}`、`url=构造URL`、`title/genre/producer/duration/publish_date/preview_pics/big_cover/cover`；`uncensored/plot/actress/...` 不赋值保持 null | 同；未触碰字段保持 nil | 两 golden 逐字段全等 |

## 3. 错误→health 文案表（测试覆盖）

下表为本次表驱动测试实际断言值（`crawlkit.ClassifyException` / `CrawlError.HealthStatus`）：

| 场景 | prestige | fanza | fc2 |
|---|---|---|---|
| 正常成功 | ok | ok | ok |
| HTTP 404 | not_found（HTTPStatusError） | not_found（搜索/候选 NotFound；catalog 404→HTTPStatusError→not_found） | not_found（CrawlError NotFound） |
| HTTP 403 | **blocked**（地区封锁原文；先于挑战检测） | **blocked**（wrapper 通用/详情 `FANZA 详情请求受限（HTTP 403）`/目录 `FANZA 目录请求受限（HTTP 403）`） | **blocked**（`FC2 拒绝请求...`；先于挑战检测） |
| HTTP 429 | http_error（`raise_for_status`） | **blocked**（wrapper/详情/目录受限原文） | **blocked** |
| 空 body 200 | other（`Document is empty`） | other（`Document is empty`） | other（`Document is empty`） |
| 结构变化（有效 HTML 缺容器/字段） | 缺 section→not_found；section 在但缺字段→invalid_response | 旧版缺 `品番`→http_error；旧版缺必需字段→invalid_response；候选全部 Website/IndexError→http_error（`FANZA: 无法解析 CID ...`）；catalog 校验错→http_error；字段类型/日期/数字错误→invalid_response | 缺容器→http_error；缺 `og:url`/空标题→http_error；`og:url`/最终路径不符→not_found |
| 登录 | 重定向登录页（无 section）→not_found | `/login/` 重定向→blocked（`FANZA 请求受限...`） | 跳转 `id.fc2.com`→blocked |
| 挑战 | 200 CF 挑战页 / `cf-mitigated: challenge`→challenge_required | 搜索/旧版/catalog/详情 200 CF 挑战页或 `cf-mitigated: challenge`→challenge_required（403 仍 blocked） | 200 CF 挑战页 / `cf-mitigated: challenge`→challenge_required（403 仍 blocked） |
| 重定向 | 重定向登录页→not_found | `/age_check/` 或 `/login/`→blocked；正常旧版 path 不变；detail→video 404 落入 legacy search→not_found | 重定向到 `id.fc2.com`→blocked；最终 path 非目标 article→not_found |
| HTTP 500 | **not_found**（`500=未找到`） | http_error（HTTPStatusError，重试由上层/客户端策略决定） | http_error |
| 200 提示页 | lxml 空文档/缺 section 已覆盖 | 旧版 HTML 无 `品番`→http_error | 中文/日文提示页标题→not_found |
| 非法番号（附加） | — | cid 缺失→invalid_response | `Invalid FC2 number: ...`→KindInvalidResponse，但 health 证据表→**not_found**（对齐 `health._CODE_MISMATCH_RE`） |

## 4. 与 Python 的已知差异/边界说明

1. **挑战页提前拦截**：3 站在明确的状态语义（prestige 403/500、fanza 401/403/429+age/login 路径、fc2 401/403/429/id.fc2.com）之后，对 2xx/503 的 CF 挑战页用 `crawlkit.DetectChallenge` 提前返回 `ChallengeError`，保证“挑战页不进解析器”；Python 在浏览器回退未启用时会交给解析器报错。403/429 的站点显式 Blocked 语义保持不变。
2. **空 body**：Python lxml `fromstring('')` 抛 `ParserError`，`health.classify_exception` 落 `other`；Go 统一返回 `OtherError("Document is empty")` → `other`，避免 panic。
3. **fanza videoa 旧评分分支**：Python `movie.score = int(score_img... )` 会把 JSON 类型变成 number；P0 `MovieInfo.Score` 冻结为 `*string`，Go 写入十进制字符串（如 `"40"`）。主路径 `d-review__average`（`%.2f`）与 anime 评分与 Python 类型一致（字符串）。
4. **HTML 解析器差异**：libxml2 保留 `picture/source/img` 嵌套，x/net/html 按 HTML5 将 `source` 视作空元素使 `img` 成为 `picture` 子级；Prestige 封面/预览图帮助器同时支持两者，fixture 经 Python 录制 golden 验证字段一致。
5. **hardworking 默认值**：Go 从 `Deps.Config.Crawler.Hardworking` 读取；`Config==nil` 时零值为 false。生产由 configview（vendor `config.yml` 默认 `hardworking: true`）注入，测试分别显式覆盖 false/true。
6. **每次外部请求独立 cookie jar**：对齐 Python `requests.get/post` 无跨调用 Session 持久化；CookieCloud 快照仍按 URL 域合并，显式站点 cookie 覆盖 CookieCloud。
7. **lxml `.text` 与 goquery `.Text()`**：prestige/fanza genre 锚点在 Python 用 `tag.text`（lxml 仅取首个子元素前的前导文本），Go 用全量文本；fixture 锚点均为纯文本，golden 逐字段全等。若真实页面 genre 锚点内嵌子元素，两者可能不同（lxml 前导文本可能为 None→AttributeError）。
8. **`str.isdigit()` 的 Unicode 宽度**：fc2 review 计票 Python `isdigit()` 接受全角数字等 Unicode 数字，Go `pyIsDigit` 仅 ASCII 0-9；真实评论页票数为 ASCII，病态 Unicode 条目 Go 跳过而 Python 可能计入或整体 ValueError 忽略。

## 5. Parity 夹具与测试

- **Python golden 录制**：`go/internal/crawler/sites/testdata/record_python_goldens.py` 用当前 `vendor/JavSP` 的 3 站模块 + 本地 fixture 重录 7 份 golden（prestige 1、fanza 4、fc2 2），记录 fanza legacy 请求顺序 4 条与 fc2 hardworking 请求顺序 3 条；**零外网**。
- **字段全等**：`assertMovieGolden` 将 Go `MovieInfo.ToMap()` JSON 与 Python `str(MovieInfo)` 解析后整 map `DeepEqual`：Prestige `ABP-647`、Fanza `abc00123/legacyv001/legacyv001-hardworking/legacyd002`、FC2 `FC2-718323/FC2-718323-hardworking`。
- **错误→health**：Prestige 11 例、Fanza catalog 18 例 + catalog 字段边界 12 例 + search 11 例 + legacy default 14 例 + detail catalog 6 例 + candidate 3 例、FC2 19 例 + score 5 例；逐例断言 Kind/原文/health。
- **MovieInfo 往返**：7 份 golden `FromJSON→ToMap→MarshalOrderedJSON→FromJSON` 全等，并额外验证 `covers/big_covers/field_sources` 显式动态键往返（28 键）。
- **事件流**：通过真实 `crawler.Runner` + `sites.RegisterAll` + httptest 回放，逐行断言 3 条 golden 流（prestige 成功、fanza 目录 403 blocked、fc2 404 not_found）。
- **Cookie 常量**：断言 prestige 请求携带 `__age_auth__=true`、fanza GET 携带 `age_check_done=1`、catalog POST 不携带该 cookie、请求头 `Accept-Language`/`Origin`/`Referer`/`Content-Type`/`Accept` 精确匹配；CookieCloud 域合并与显式覆盖单测。

## 6. 验证命令（本机全绿）

```sh
cd go
GOTOOLCHAIN=local go test ./internal/crawler/sites   # ok（全部 P2 测试）
GOTOOLCHAIN=local go test ./...                      # 全部包 ok（含既有包，零外网）
GOTOOLCHAIN=local go vet ./...                       # 无输出，退出 0
GOTOOLCHAIN=local GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build ./...  # 退出 0
```

- `go test ./...`：26 个测试包全部 ok（另 2 包无测试；含新增 `internal/crawler/sites`，171 个通过用例）。
- `go vet ./...`：VET_EXIT=0。
- Linux amd64 交叉构建：BUILD_EXIT=0。
- 未新增第三方依赖（`go.mod/go.sum` 未改）。
- **交付前复核（本会话）**：重跑 `record_python_goldens.py`（零外网），7 份 golden 与提交版本逐字节一致；独立验证 GraphQL 请求体字面量与 Python `json.dumps` 输出 365 字节逐字节相等；逐行对照 3 站 Python 源码时发现并修复 `fc2DetailContainer` NotFound 消息前缀偏差（`javsp.web.fc2:`→`fc2:`，对齐 `parsing.detail_container(site='fc2')`），并在 `body_video_not_found_token` 用例中补断言原文。

## 7. 边界与交接

- 本批只落 `go/internal/crawler/sites/`：3 站 provider + `register.go` 显式注册入口；未把 `RegisterAll` 接入 `crawl-one`/wire/任务 runner（按任务约束“只改 sites + 测试 + testdata + 报告”，接线留给整合/P3 批次）。
- 无 `python_bridge`/L2 自定义 `.py` 支持；`vendor/JavSP` 保留作回退与 golden 录制基准。
- 未改 P0 契约、`crawlerconfig`、`events`/health 词表、`go`/`main` 分支。
