# 191·P1 交付报告：13 个纯静态站 Go provider（纯 Go，无 python_bridge）

- 候选分支：`cruz0407/191-p1`（从 `origin/go-full@ad1715f0` 建，含 P0 契约骨架）
- 基线：`ad1715f0`（merge(191-P0)）
- 范围：只改 `go/internal/crawler/sites/` + 测试 + `testdata` + 本报告；**未改 P0 契约（provider/crawlkit/crawler/crawlone）/他人包/main/go**。
- 依据：`191-full-go-plan.md` §2/P1 + `191-study-providers.md` §3/§4/§5.2。
- SOP：每站逐行对照 `vendor/JavSP/javsp/web/<site>.py` 重写（不凭记忆），用 P0 provider 接口 + crawlkit（goquery/euc-jp/urljoin/client/download/cookies）。

## 0. 内容合规（业主约束）

按协调者约束，**代码/测试/注释/本报告/回复均不嵌入显式成人标题/描述/演员名等字符串**：
- golden 基准以**文件路径 + sha256 + 字段形状**记录（`testdata/manifest.json`，由 `build_manifest.py` 生成），不在代码或报告中复述敏感值。
- HTML 回放夹具与 golden 由**重录脚本写文件**（`record_goldens.py` 离线驱动 vendor Python，`record_error_semantics.py` 录制错误语义），脚本本身只含选择器/路径/逻辑。
- 解析实现只写选择器/字段映射/编码特判；错误消息用 `web/health.py` 词表原文（非显式）。
- Go 测试通过**路径加载** golden/manifest 做断言，测试源码无任何显式字面量。

## 1. 交付内容

### 1.1 站点实现（`go/internal/crawler/sites/`，13 站）
`jav321fix.go airavfix.go avsox.go avwiki.go dlgetchu.go gyutto.go arzon.go(含 arzon_iv) fc2fan.go fc2ppvdb.go javmenu.go njav.go mgstage.go` + `helpers.go`（DOM/文本/错误映射共享 helper）+ `eucjp.go`（Python 兼容 EUC-JP 解码）+ `register.go`（显式 `RegisterAll`/`P1Factories`/`NewRegistry`，无 init() 副作用）。

### 1.2 必保特判（逐条落地 + 测试）
| 特判 | 实现 | 测试 |
|---|---|---|
| EUC-JP（dl_getchu/gyutto） | `eucjp.go`：x/text EUC-JP + **wave-dash 修正**（0xA1C1：x/text→U+FF5E，Python→U+301C，归一为 U+301C） | `TestEUCJPWaveDash` + 两站 replay |
| POST 表单（jav321fix） | `POST /search` body `sn=<id>`，`application/x-www-form-urlencoded`；canonical/og:url/dropdown + base_url 三路 + `GET /video/{cid}` zfill(5) 回退 | `TestJav321PostForm` |
| Referer（arzon） | crawlkit download `'arzon' in url → Referer=https://www.arzon.jp/`（P0 已实现，P1 验证） | `TestArzonDownloadReferer` |
| age cookie 固定值 | mgstage `adc=1`（每请求）；arzon/arzon_iv 一次性 `GET index.php?action=adult_customer_agecheck&agecheck=1` 取 cookie 透传 | `TestMgstageFixedCookie`/`TestArzonAgeCheck` |
| 本地图片拷贝（fc2fan） | `crawler.fc2fan_local_path` 存在即用本地 `{dvdid}.html`；preview_pics 转本地 normpath；download 非 http 走拷贝分支 | `TestFc2fanLocalMirror` |
| hardworking 分支（mgstage） | `Config.Crawler.Hardworking` 时才发 `sampleplayer/sampleRespons.php?pid=`，`.ism/`→`.mp4` | `TestMgstageHardworking`(on/off) |
| 429 不重试 | crawlkit 黑名单 `{400,401,403,404,410,429}`；429 单次请求 | `TestNoRetryOn429` |
| preview_pic_groups / respect_site_avid 多数票 / use_javdb_cover | P0 `provider.Aggregate` 已实现；P1 用真实站点输出喂入验证 | `TestAggregateP1Feed` |

### 1.3 注册与调试
- `register.go` 显式 `RegisterAll` 接入 13 站；`Site()` 复用 `crawlerconfig.CrawlerSite`（P1 各站 site=自身；仅 javlibfix→javlib 不在本批）。
- `crawl-one` 可调试：`crawlone.RunWithOptions` 注入 `sites.NewRegistry()` + httptest deps，只读输出有序 MovieInfo JSON（`TestCrawlOneDebug`，退出码 0）。

## 2. Parity 验证（CI 零外网：httptest + fixture）

### 2.1 解析级字段全等（`TestReplayGoldens`，21 例全绿）
每站 1–4 个真实页脱敏夹具经 `httptest` 回放（rewriteTransport 保留真实站 host 以对齐 Python `make_links_absolute` 基准），Go `MovieInfo` 与 **Python 重录 golden 逐字段全等**（键集合、空白折叠、列表序、`score/duration` 字符串、`uncensored` 三态、`genre_id` 长度）。golden 由 `record_goldens.py` 离线驱动 vendor Python 对同一夹具录制；其中 **12 例与 P0 在线重录 golden 逐字节一致**（`p0-match`）。

### 2.2 错误→health 文案表（`TestErrorSemanticsParity`，96 例全绿）
`record_error_semantics.py` 离线录制 vendor Python 对「正常/404/403/429/空/结构变/登录/挑战/重定向/500」的真实异常类型 + `classify_exception` 结果到 `error_semantics.json`；Go 逐站逐场景断言 `HealthStatus()` 与 Python **完全一致**。关键逐站语义（与通用直觉不同，已对齐 Python）：
- jav321fix：HTTP 错误经搜索+回退聚合为 `ValueError`→`invalid_response`；挑战证据升级 `challenge_required`；空页 `ParserError`→`other`。
- airavfix/gyutto：401/403/429→`blocked`（**不**按正文升级挑战）；500→`http_error`；空页→`other`。
- avsox/fc2ppvdb/njav/javmenu（get_html/raise_for_status）：404→`not_found`、401/403→`blocked`（403 CF 升级 `challenge_required`）、**429/500→`http_error`**；空页→`other`。
- avwiki/dl_getchu：仅 404→`not_found`，其余状态解析错误页→`invalid_response`（IndexError/AttributeError）；空页→`other`。
- arzon/arzon_iv：仅 404→`not_found`，其余状态/无结果→`not_found`（无 h2 链接）；空页→`other`。
- fc2fan：404→`not_found`，其余状态/空页/结构变→`http_error`（WebsiteError）。
- mgstage：403→`blocked`（地区）、重定向→`not_found`，404/429/500/结构变→`invalid_response`（IndexError）；空页→`other`。

### 2.3 MovieInfo 往返（`TestGoldenRoundTrip`，21 例全绿）
每个 golden `FromJSON→ToMap→MarshalOrderedJSON→FromJSON` 不丢字段；显式动态键 `covers/big_covers/field_sources`（含显式 null/空列表）与 `preview_pic_groups` 往返保留。

### 2.4 事件流快照（`TestEventStreamSnapshot`）
P1 源经 `crawler.Runner` 输出 `JAVSP_PROGRESS` 行：`running`→终态（success/not_found），success 事件 `dvdid/title/url` 与 golden 一致，`name=javsp.web.<site>`（对齐 Python 线程名）。P0 已有 18 条 Python 录制流逐行等价回归。

### 2.5 聚合喂入（`TestAggregateP1Feed`）
真实 javmenu 输出喂 `provider.Aggregate`：`genre_id` 与 `genre` 等长保留、`preview_pics` 生成 `preview_pic_groups`。

## 3. 逐站 parity 表

| 站点 | 夹具 | golden | 基准来源 | replay 字段全等 | 错误场景 | 特判 |
|---|---|---|---|---|---|---|
| jav321fix | 2 | 2 | live-replay（=P0 在线） | ✅ | 7 | POST 表单/三路+回退 |
| airavfix | 2 | 1 | live-replay | ✅ | 8 | 搜索卡片边界匹配/候选≤8/马赛克破坏版清空 |
| avsox | 4 | 2 | offline-legacy-shape | ✅ | 7 | 镜像 base_url/FC2→FC2-PPV/制作商=系列 |
| avwiki | 2 | 2 | live-replay | ✅ | 7 | srcset 取最大宽/dl.dltable/uncensored=False |
| dl_getchu | 2 | 2 | live-replay | ✅ | 7 | **EUC-JP**/GETCHU- 前缀/※ 截断 plot |
| gyutto | 1 | 1 | live-replay | ✅ | 7 | **EUC-JP**/HTTP/日文日期 strptime |
| arzon | 2 | 1 | offline-legacy-shape | ✅ | 8 | age-check cookie/Referer/https:+去 m_ |
| arzon_iv | 2 | 1 | offline-legacy-shape | ✅ | 8 | IV 分类字段差异/无 preview |
| fc2fan | 2(含 local) | 1 | offline-legacy-shape | ✅ | 7 | **本地镜像+图片拷贝**/100 分制÷10/有无码 |
| fc2ppvdb | 1 | 1 | offline-legacy-shape | ✅ | 7 | 日文标签 starts-with/モザイク三态/strftime→分钟 |
| javmenu | 4 | 4 | live-replay | ✅ | 9 | 重定向首页=NotFound/广告剥离/genre_id pre+shift/多套 class |
| njav | 2 | 1 | offline-legacy-shape | ✅ | 7 | box-item 标题匹配/FC2 特判/uncensored 磁力+标题 |
| mgstage | 2 | 2 | offline-legacy-shape | ✅ | 7 | **adc=1**/403=地区/重定向=NotFound/**hardworking**/评分×2 |
| **合计** | **28** | **21** | 12 live / 9 offline | **21/21** | **96** | — |

> offline-legacy-shape：P0 在线重录失败站（avsox/arzon/arzon_iv 线上 `not_found`、mgstage 地区 `blocked`、fc2fan/fc2ppvdb/njav 无 vendor 在线基准），按 P0 `golden_manifest.json` 注明的 CF/下线/地区情形用回放 + legacy 形状夹具；Go 与 Python 对**同一夹具**逐字段全等。

## 4. 验证命令（本机全绿）

```sh
cd go
GOTOOLCHAIN=local go test ./...                 # 全部包 ok（含 sites 157 个 PASS 用例）
GOTOOLCHAIN=local go vet ./...                  # 无输出
GOTOOLCHAIN=local GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build ./...   # 通过
# 离线重录（仅录制用，Go 测试默认零外网）：
PYTHONPATH=vendor/JavSP python go/internal/crawler/sites/testdata/record_goldens.py
PYTHONPATH=vendor/JavSP python go/internal/crawler/sites/testdata/record_error_semantics.py
python go/internal/crawler/sites/testdata/build_manifest.py
```

- `go test ./internal/crawler/sites/`：15 个顶层测试、157 个 PASS 用例（21 replay + 96 错误语义 + 21 往返 + 特判/注册/调试/事件/聚合）。
- 全模块 `go test ./...` 绿、`go vet ./...` 干净、Linux 交叉构建通过。CI 默认零外网（httptest/fixture）。

## 5. 实现要点与已知差异（归因明确）

1. **HTML5 vs lxml DOM 差异**（已修正，parity 安全）：
   - x/net/html 自动插入 `<tbody>`（lxml 不插）→ dl_getchu 的 `.//table/tr` 谓词接受 `tbody>table`。
   - mgstage 真实页含 `</table>` 后的游离 `<td class="review">`（lxml 保留、HTML5 丢弃）→ 夹具**最小良构化**（游离 td 包入 `<table><tr>`）；重录 golden **sha256 逐字节不变**（`3e37b5de…`/`3957f7cc…`），证明归一化不影响 Python 解析结果。
   - EUC-JP wave-dash（0xA1C1）x/text→U+FF5E vs Python→U+301C → `eucjp.go` 归一为 U+301C（EUC-JP 中 U+FF5E 唯一来源即 0xA1C1，替换精确）。
2. **错误语义按站点对齐 Python**（见 §2.2）：通用 `statusError` 不足以表达逐站差异，新增 `httpRaiseError`（get_html 站 429→http_error）、`emptyBodyError`（空页→other，对齐 lxml ParserError），并移除 avwiki/dl_getchu/arzon/mgstage 的过度状态映射。
3. **已知次要差异（不影响 Kind/health parity）**：通用 HTTP 错误（get_html 站）的 reason 文案 Go 用站点词表（如「非预期状态码 429」），Python 用 requests `HTTPError` 原文（含 URL）；两者 `health_status` 一致。解析期 IndexError/AttributeError 的 reason 为 Go 站点词表，health 一致。P0 事件级回归覆盖通用文案。
4. **浏览器/FS**：P1 静态站默认配置（flaresolverr/manual 关闭）下不触发浏览器；挑战页正确分类为 `challenge_required`/`blocked` 交由运行器/健康处理（浏览器外置为 P3 范围）。

## 6. 边界与后续

- 本批仅 P1 13 静态站；P2（prestige/fanza/fc2）、P3（CF/登录/人工 + 浏览器）另批。
- 未改 P0 契约/他人包/main/go；`vendor/JavSP` 未删（回退用）；`crawlerconfig` 公开协议未动。
- 新增依赖：仅复用 P0 已引 goquery/cascadia/x-text；无新增第三方依赖。
- 灰度：`JAVSP_PROVIDER_ENGINE=shadow` 双跑对照后切 go（P0 已提供开关）；夜间 `probe` 在线冒烟为非阻断站点改版预警。