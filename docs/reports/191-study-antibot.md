# 191·R2 研读：Go 反爬 TLS / 浏览器 stealth 与替代 UC/selenium/cloudscraper 设计

- 性质：只读研究 + 设计报告，未修改任何业务代码。
- 分支：`cruz0407/191-r2`（go-full 候选分支）；不合 `main`、不合 `go`。
- 日期：2026-12-17（GitHub 数据快照 2026-12-17 UTC；外站只读探测 2026-12-17 06:44–06:47 UTC）。
- 说明：本机没有 Go 工具链和 Chromium，**没有**跑 Go 浏览器实测；本报告把“已实测”“外部证据”“设计推断”分开标注。

---

## 0. 结论摘要（TL;DR）

1. **TLS 指纹模拟不能替代浏览器，也解决不了当前的 f101w/JavLibrary 挑战。** 本机只读探测（同一时段、HKG 边缘）中，Python `requests`、`cloudscraper 1.2.71`、`curl_cffi` 的 `chrome`/`chrome131`/`safari` 全部收到 `HTTP 403` + `cf-mitigated: challenge` + `<title>Just a moment...`；挑战页为 `cType: 'non-interactive'`，由 `/cdn-cgi/challenge-platform/h/g/orchestrate/chl_page/v1` 脚本驱动，必须真浏览器执行 JS 才能拿到 clearance。对照站点 JavDB 同一时段 `requests` 与 `curl_cffi` 均 200，说明差异不是“本机网络不通”。
2. **Go 方案要分两层看**：`utls` / `curl-go` / `tls-client` 属于 **HTTP 快路径的被动指纹层（TLS/HTTP2/Header）**；`go-rod` / `chromedp` + 自研 stealth 属于 **真浏览器层（执行 JS 挑战 + 人工 noVNC 兜底）**。只有后者能替代 `selenium + undetected-chromedriver` 处理 Challenge Pages / Turnstile / JS Detections。
3. **Go 浏览器层推荐自研薄封装 + 移植现有 stealth/PageWatch 语义，不直接依赖 `go-rod/stealth` 或 `Unrevealed`**：
   - `go-rod/stealth` 自 2023-05-15 起无提交（v0.4.9），JS 来自 `extract-stealth-evasions`，且 `go-rod/rod#1208` 的实测表显示 rod + stealth 在 Cloudflare `managed_challenge` 上 0/3，而 `NoDefaultDevice()` 3/3；原因是 rod 默认 device 把 UA 写死为 Chrome/114、`Network.setUserAgentOverride` 丢了 `userAgentMetadata`（`Sec-CH-UA` 消失）、`navigator.languages` 变成 `["en"]`。
   - `smegg99/Unrevealed`（0 star、1 人维护、无 release、`go 1.25.0`、最后一次代码提交 2026-03-09）只适合借鉴思路（Xvfb、stealth flags、ChromeDriver cdc_ 补丁、Chrome 大版本探测），**不适合作为核心依赖**；“Passes Cloudflare Turnstile (as of 27.02.2026)” 是作者自述，仓库测试只断言 `navigator.webdriver` 与 sannysoft，不能当作本项目可验收证据。
   - CDP 驱动建议在 `rod`（MIT、`go 1.21`、依赖小、v0.116.2 后基本只有 sponsor/doc 提交）与 `chromedp`（MIT、2026-12-08 仍发版、13.4k star）之间做一次 spike，二者藏在同一 `Driver` 接口后；**业务语义（会话/预算/PageWatch/cookie/noVNC）不绑死任一库**。
4. **依赖/工具链门槛必须先决策**：本仓库 `go/go.mod` 是 `go 1.22`，`Dockerfile.go` 用 `golang:1.22-bookworm`。而 `utls v1.8.2` 要 `go 1.24`（master 已要 `go 1.27`），`tls-client` 现代版本要 `go 1.24.1+`（最新 v1.18.1 要 `go 1.27`），`curl-go`/`Unrevealed` 要 `go 1.25`。不升 Go 就只能用旧指纹（如 utls v1.6.7 最高 `HelloChrome_120`，`go 1.21`）。
5. **`blat-ai/curl-go` 只适合当实验项，不建议现在作为核心依赖**：1 star、创建和最后推送都在 2026-10-13（单个初始提交 + 一次修复）、无 release；依赖 `CGO_ENABLED=1` + Go ≥1.25 + 运行时 `CURL_IMPERSONATE_LIB` 指向 libcurl-impersonate 动态库；38 个 profile 锚定在 curl-impersonate v2.2.3，落后 lexiforest 当前 2.4.2（Chrome 154 / Firefox 160）。若真需要 libcurl 级保真，优先考虑以子进程调用容器内预编译 `curl-impersonate` 二进制（隔离、可回退），或走纯 Go 的 `tls-client`。
6. **FlareSolverr 暂不删除**：它是外部可选容器（MIT、16.5k star、v3.5.2/2026-09-12、2026-10 仍在提交），本质是 Python + Selenium + undetected-chromedriver。Go 浏览器层达到真实站点 parity 之前保留为兼容回退，之后可降级为“显式可选的第三方 solver”，默认改由同容器 Go 浏览器接管。
7. **noVNC / Xvfb / x11vnc 保留，且本来就是 Go 侧资产**：`go/internal/sidecar/novnc.go` 已实现 `/api/manual-browser/{id}/desktop` WS 代理、单观看者、持续撤销、noVNC 静态来自 `/usr/share/novnc`；`docker-entrypoint-go.sh` 启动 `browser_manager --desktop-supervisor`。换浏览器驱动不改变这套桥。
8. **边界必须保持**：不引入第三方打码/自动点击 Turnstile 服务；不跨站转移 `cf_clearance`/登录 Cookie；浏览器结果只回给同主机页面解析；人工验证始终保留 noVNC 接管。Cloudflare 官方文档明确 `cf_clearance` “securely tied to the specific visitor and device … preventing reuse across machines”，且 Precursor/JS Detections 会持续重评估，所以“导出 clearance 给 HTTP 客户端长期复用”不是可靠设计。

---

## 1. 本仓库现状基线（研读对象）

### 1.1 Python 浏览器 / 反爬链路

| 组件 | 位置 | 职责与关键语义 |
|---|---|---|
| `BrowserManager` | `javsp_web/browser_manager.py:546` | 单可见浏览器、任务 scope/token、单桌面互斥、会话阶段（`queued/starting/opening/waiting/verifying/ready/ended/failed`）、jobs（≤32）、attempts（≤2）、token 24h、终端记录 60s/64 条、空闲复用 60s、驱动 owner=(token,scope,host,proxy,cookie-key) |
| `_PageWatch` / `page_problem` | `browser_manager.py:255`、`:334` | 区分自然加载、需交互、卡死挑战：`CHALLENGE_NO_PROGRESS_WINDOW=150s`、`EMPTY_STALL_AFTER=6s`、`READ_FAILURE_GRACE=4s`、`SESSION_EXTENSION_SECONDS=120/上限240`、`MANUAL_FALLBACK_SECONDS=120`、`MANUAL_FALLBACK_MIN_BUDGET=30`；判定 `loading/interactive/manual/stalled/empty-stalled` |
| `_inject_browser_cookies` | `browser_manager.py:431` | 首次导航前 CDP `Network.setCookie`；过滤 `_cfuvid`/`__cf_chl*`；`cf_clearance`/`__cf_bm` 仅 CookieCloud 元数据且 `JAVSP_CF_COOKIE_PASSTHROUGH` 开时注入；域名只绑定请求 host（不跨域） |
| `create_driver` | `browser_manager.py:513` | Selenium + `ReapingChromeService`（POSIX subreaper 收 Chromium 僵尸）+ UC 补丁 chromedriver + stealth 启动参数/CDP；`--no-sandbox --disable-dev-shm-usage --window-size=1440,900`，代理 `--proxy-server` |
| `browser_uc.py` | `browser_uc.py:54` | 不直接用 UC 启动 Chrome，而是用 `undetected_chromedriver.Patcher` 给 chromedriver 副本打 `cdc_` 补丁并缓存；保留 subreaper 与 noVNC 行为 |
| `browser_stealth.py` | `browser_stealth.py:63/157` | 启动 flags（`excludeSwitches enable-automation`、`disable-blink-features=AutomationControlled`、`--lang=zh-CN`、按容器 Chromium 版本生成 UA） + `Network.setUserAgentOverride` + `Page.addScriptToEvaluateOnNewDocument(STEALTH_JS)`（webdriver/languages/platform/plugins/mimeTypes/permissions/chrome.runtime/WebGL） |
| `vendor/JavSP/javsp/flaresolverr.py` | `:165 solve`、`:211 fallback`、`:227 manual_solve`、`:276 manual_budget` | 仅对明确挑战（`cf-mitigated: challenge` 或 403+挑战页）调用 FlareSolverr `request.get`（`maxTimeout`≤60s、两次预算 `2*(timeout+15)`）；失败且开启人工验证时 loopback 调 `/api/manual-browser/internal/fetch`；`manual_page` 让同一爬虫后续页复用同一浏览器会话；**不把验证 Cookie 回灌 requests** |
| Python 爬虫请求出口 | `vendor/JavSP/javsp/web/base.py:56 Request` | `use_scraper=True` 时用 `cloudscraper.create_scraper()`（javdb/javbus/javlib 等），异常/不支持时退回 `requests`；`Request.get/request_get` 统一挂 `browser_fallback` |
| `ai_web.py` | `javsp_web/ai_web.py:15/109` | 唯一独立使用 `cloudscraper.create_scraper(disableCloudflareV1=True)` 的 Web 面板路径（AI 读网页），与主爬虫无关 |
| 容器桌面 | `Dockerfile.go:64-84`、`docker-entrypoint-go.sh` | 运行时镜像装 `chromium chromium-driver x11vnc xvfb`，解包 `novnc` 到 `/usr/share/novnc`；`DISPLAY=:99`；独立进程跑 `browser_manager --desktop-supervisor` 与 `scripts/go_browser_bridge.py` |

### 1.2 Go 侧现状（反爬相关）

| 组件 | 位置 | 现状 |
|---|---|---|
| Discovery HTTP 客户端 | `go/internal/discovery/client.go:61 NewClient`、`:311 FetchHTML` | 复刻 Python `requests`：不跟随重定向、`TrustEnv`、connect 4s/read 8s、socks4/5/http 代理、CookieCloud 注入、固定 UA/头、2MiB 限制；只做普通 Go TLS |
| 挑战/错误分类 | `go/internal/discovery/challenge.go:22 IsChallengePage`、`:63 UsableCookieWith`、`:146 ResponseProblem`、`:194 IsChallengeResponse` | 与 Python 同一套 `CHALLENGE_MARKERS`、`cf-mitigated`、CF cookie 过滤、中文错误码（`challenge/login/rate_limit/...`） |
| 验证注册表/预算 | `go/internal/discovery/verification.go:14-29` | `RankingVerificationContinueSeconds=25`、`PageSeconds=15`、`TerminalTTL=3600`、`FlareSolverrMaxWaitSeconds=60`、`Overhead=15`、`ChallengeNoProgressWindow=150`、`EmptyStallAfter=6`、`ReadFailureGrace=4`、`ManualFallbackSeconds=120`、`ManualFallbackMinBudget=30`；`ManualBudget = base + 2*(manual_browser_timeout+5)` |
| 浏览器令牌/预算/attempts | `go/internal/sidecar/manual_browser.go:38-46、:165 ScopeManager`、`:525 HTTPBrowserBackend` | Go 已拥有 `RegisterScope/BeginJob/Succeeded/CloseScope`、`BrowserMaxJobs=32`、`BrowserMaxAttempts=2`、token 24h、loopback `/api/manual-browser/internal/fetch|result`；`BrowserBackend` 目前经 HTTP 代理到 Python bridge |
| noVNC 桥 | `go/internal/sidecar/novnc.go:298 DesktopHub`、`:411`、`:537/546 DesktopHandler` | WS 代理、单观看者、Origin/管理员/会话/有效期中继校验、`/tmp/javsp-xdesktop.sock` 触发 x11vnc、持续 revoke；浏览器会话目前仍在 Python |
| verif 适配 | `go/internal/verif/adapter.go:64 BrowserAdapter` | 把 `ScopeManager + BrowserBackend` 适配成 `discovery.VerificationBackend`；token 与预算走 Go，实际 Chromium/UC 会话在 Python |
| Python 浏览器桥 | `scripts/go_browser_bridge.py` | loopback `/internal/browser/*`；文档自己记录了 contract gap：`VerificationRegistry.scopeSession` 比对 `discovery:<random>` scope，而 bridge 只能生成 token 派生的 `go-<hash>` scope，因为 fetch payload 没带 `scope` |
| 工具链约束 | `go/go.mod:3`、`Dockerfile.go:18` | `go 1.22`；Go 构建阶段 `golang:1.22-bookworm`；`CGO_ENABLED=1`（libwebp cgo） |

### 1.3 现有边界（来自人工验证计划，设计必须遵守）

`docs/superpowers/plans/2026-12-13-manual-verification.md` 明确：“不可引入自动解题、绕过验证或跨站转移验证凭据”；normal GET 不自动启动人工会话、普通 403/429/登录页不误判挑战、挑战页不得污染榜单缓存。Go 反爬层设计不得突破这些不变量。

---

## 2. 参考项目研读（截至 2026-12-17 UTC 的 GitHub API 快照）

| 项目 | Star / Fork / Open issues | 最后 push / 最新 release | Go / 许可 | 定位 |
|---|---:|---|---|---|
| `refraction-networking/utls` | 2665 / 424 / 82 | push 2026-11-18；v1.8.2 (2026-01-13) | master `go 1.27`；v1.8.2 `go 1.24`；BSD-3 | 纯 Go 的 `crypto/tls` fork，改写 ClientHello |
| `lwthiker/curl-impersonate` | 7309 / 628 / 83 | push 2024-07-18（休眠，实际由 fork 接续） | 2.3.0；MIT | 打补丁的 curl + BoringSSL/NSS，保真 TLS/H2 |
| `lexiforest/curl-impersonate` | 2952 / 189 / 37 | push 2026-12-13；README 2.4.2（Chrome 154/Firefox 160） | MIT | lwthiker 的活跃 fork；ECH/ZSTD/MLKEM/H3 |
| `blat-ai/curl-go` | 1 / 0 / 0 | 创建/最后 push 2026-10-13；无 release | `go 1.25.0`、CGO=1；MIT | 绑定 lexiforest/curl-impersonate v2.2.3 的 libcurl；38 profiles；仿 curl_cffi `net/http` 客户端 |
| `bogdanfinn/tls-client`（纯 Go 对照） | 1979 / 323 / 33 | push 2026-11-29；v1.18.1 (2026-11-11) | 最新 `go 1.27`；v1.12+ `go 1.24.1`；v1.6 `go 1.20`；BSD-3 | `net/http` 风格客户端，TLS + fhttp H2 + 大量 profile（chrome154、safari27_2 等） |
| `go-rod/rod` | 7170 / 489 / 217 | push 2026-08-11（近两年多为 sponsor/doc）；v0.116.2 (2024-07-12) | `go 1.21`；MIT | 高层 CDP 驱动（Chrome 自动化） |
| `go-rod/stealth` | 341 / 35 / 13 | 最后提交 2023-05-15；v0.4.9 (2023-05-15) | `go 1.15`；MIT | 仅把 `extract-stealth-evasions` 产物 `EvalOnNewDocument` 注入页面 |
| `smegg99/Unrevealed` | 0 / 0 / 0 | 创建 2026-02-27；最后代码 2026-03-09（README 到 2026-05-07）；无 release | `go 1.25.0`；MIT | 仿 UC 的 rod 封装：直连/ChromeDriver 补丁/Xvfb/stealth JS |
| `chromedp/chromedp`（替代 CDP 驱动） | 13417 / — / 0 | push 2026-12-08；v0.24.8 (2026-12-08) | MIT | 活跃维护的 CDP 驱动 |
| `VeNoMouS/cloudscraper`（Python 对照） | 6847 / 634 / 37 | push 2025-06-10；v3.0.0 (2025-06-10)，v1.2.69 (2023) | MIT | `requests` 之上的 CF JS challenge 解释器（仓库锁 1.2.71） |
| `ultrafunkamsterdam/undetected-chromedriver` | 12934 / 1347 / 1142 | 最后 commit 2025-07-05；3.5.5 (2024-02-17) | GPL-3.0 | Selenium ChromeDriver 补丁 + CDP/启动参数 stealth |
| `ultrafunkamsterdam/nodriver`（UC 继任） | 5177 / 460 / 28 | push 2026-10-26 | AGPL-3.0 | UC 继任，纯 CDP（Python） |
| `FlareSolverr/FlareSolverr` | 16499 / 1326 / 117 | push 2026-10-24；v3.5.2 (2026-09-12) | MIT | Python + Selenium + UC 的外部 solver 容器 |

### 2.1 uTLS（Go ClientHello 模拟）

- **原理**：fork `crypto/tls`，用 `UClient`/`ClientHelloID`（如 `HelloChrome_120/131/133/155`、`HelloFirefox_120/148`、`HelloSafari_26_3`、`HelloEdge_*`、`HelloRandomized`）构造接近浏览器的 ClientHello，并提供写入/读取握手细节、假 session ticket 等低层能力。它**只改 TLS 握手**，不实现浏览器 JS 环境。
- **成熟度/活跃度**：2.6k star，学术/反审查社区长期使用；master 2026-11 仍在提交（修 key share、cert compression 等）。但**发布节奏慢**：v1.8.2 是 2026-01，v1.8.2 最高 Chrome 133；Chrome 155/Firefox 148/Safari 26.3 只在 master，且 master 要求 `go 1.27`。v1.6.7 是 `go 1.21`（最高 `HelloChrome_120`）。
- **过 Cloudflare 能力证据**：只解决被动 TLS/JA3-JA4 识别的一层。Cloudflare 官方文档（Bots → Bot scores）列出 heuristics / ML / JS Detections / anomaly 等多引擎；`JA3/JA4` 只是信号之一，且 `cf_clearance` 绑定设备与会话并由 Precursor/JS Detections 持续重评估。第三方实测文章（ScrapingBee 2026-06、status403 2026-12）明确说 TLS impersonation 只过“passive checks”，不能过 JS challenge/Turnstile。
- **局限（二阶指纹）**：
  1. **HTTP/2 指纹没修**：用 uTLS 配 `net/http` 时，HTTP/2 SETTINGS、WINDOW_UPDATE、优先级、伪头顺序仍是 Go `x/net/http2` 的，Akamai h2 指纹和 TLS 指纹会自相矛盾；标准库头顺序/`Sec-CH-UA` 也不匹配。
  2. **无 JS/无 Cookie 挑战能力**：遇到 `cf-mitigated: challenge`（Cloudflare Challenge Page / Turnstile / JSD）必然失败，uTLS 不是替代浏览器的方案。
  3. **parrot 风险**：uTLS 自己的 README 提醒“parrot is dead”和单指纹风险，建议 `Roller` 多指纹；固定 Chrome profile 一旦 Cloudflare 更新规则就会被识别。
  4. 需要自定义 `DialTLSContext`/`Transport`，和现有 `discovery.NewClient`（socks/proxy/timeout/重定向语义）整合要小心不破坏现有 parity。
- **对本仓库**：若只想要“HTTP 快路径在被动拦截站点上更像 Chrome”，且同意升 Go（≥1.24，最好 master/1.27），uTLS 是个轻量起点；但**不要用它实现挑战回退**，也不要在没有真实 JA3/JA4 对比数据前宣称有效（本仓库当前没有被动拦截的实测案例；已有 f101w/javlibrary 都是主动挑战）。

### 2.2 curl-impersonate + curl-go（及纯 Go tls-client 对照）

- **curl-impersonate 原理**：给 curl 打补丁 + 编译 BoringSSL（Chrome/Safari）或 NSS（Firefox），同时改 TLS 扩展/密码套件顺序、HTTP/2 SETTINGS 与默认头；使 TLS、H2、H3、头顺序整体接近真实浏览器。`lwthiker` 版最后 push 2024-07，已休眠；`lexiforest` fork 活跃（2.4.2、Chrome 154、Firefox 160、ECH、MLKEM、HTTP/3 profile）。本仓库 Python 侧 `curl_cffi` 即基于 lexiforest 的绑定；本机验证可用 `curl_cffi 0.17.0`。
- **blat-ai/curl-go 原理**：Go 绑定到 lexiforest/curl-impersonate v2.2.3 的共享库，`Client` 内嵌 `*http.Client`，另提供 `Transport`/`CurlOptions`；使用真实 libcurl/BoringSSL，因此 TLS+H2 伪头顺序+H3+默认头全套保真；声称 38 profiles/17 aliases（锚定 v2.2.3，不是最新 2.4.2）。
- **curl-go 成熟度/门槛**：
  - GitHub 1 star、0 fork、无 issue、无 release、仅两次提交（2026-10-13）；没有社区验证。
  - `go 1.25.0` + C 编译器 + `CGO_ENABLED=1`；安装器下载并校验共享库到 `.lib/`，运行时需 `CURL_IMPERSONATE_LIB` 指定 `.so`/`.dylib`/`.dll` 绝对路径。
  - 本仓库 Go 构建是 `golang:1.22-bookworm`（虽有 gcc/CGO 给 libwebp），直接不可用；运行时镜像还需带上库文件与匹配架构；Docker 构建阶段要联网或预置库。
- **纯 Go 对照 `bogdanfinn/tls-client`**：2k star、2026-11 仍发版，基于 `bogdanfinn/utls` + `bogdanfinn/fhttp`（改 H2 SETTINGS/伪头/头顺序），profile 覆盖 chrome 103→154、safari 27_2、firefox 148、okhttp 等，`net/http` 风格接口，无 CGO、无外部 .so。缺点是最新版本要 `go 1.27`（v1.12+ 要 `go 1.24.1`，只有旧版能配 `go 1.22`，而旧 profile 已过时）。
- **过 Cloudflare 能力证据**：对“只看 TLS/H2/头”的被动拦截有效（这是 curl-impersonate/tls-client 的主场景）；对支持 Cloudflare Challenge Page / Turnstile 的站点无效。本机实测：`curl_cffi` 的 `chrome`、`chrome131`、`safari` 对 f101w 与 javlibrary 全部仍是 403 challenge（见 §5.1）。root cause：挑战需要执行 `_cf_chl_opt` 驱动的 JS 并用结果换 `cf_clearance`，而 TLS 客户端没有 JS 运行时。
- **二阶指纹局限**：即使 TLS/H2 保真，缺少真实 JS 环境（canvas/WebGL/audio/时区/语言/屏幕/插件）、行为节律、IP 信誉，仍会被 JSD/ML 打分；且 curl profile 的 UA/Sec-CH-UA 与真实浏览器版本要一致，不能只换 TLS 不改头；IPv6/IPv4 与 ASN 也参与。
- **对本仓库建议**：
  1. 不作为 Phase 1 必选项，因为当前阻塞是主动挑战而非被动 TLS 拦截。
  2. 若做被动层，优先评估 **纯 Go `tls-client`**（前提是接受 Go 升级）或 **uTLS+自定义 `Transport`**（只覆盖 TLS 层，需接受 H2 不匹配）；把 `curl-go`/libcurl 作为 spike/实验分支，不作为核心依赖。
  3. 若必须 libcurl 级保真且不想引 cgo 库，可评估把 `lexiforest` 的 `curl-impersonate` 静态/动态二进制放入镜像，由 Go 侧以受限子进程方式调用（超时/取消/输出上限），保留回退开关；这比嵌入第三方 1-commit Go 绑定更可控。

### 2.3 go-rod/rod + go-rod/stealth（Go CDP + stealth）

- **rod 原理**：直接走 Chrome DevTools Protocol WebSocket（`ControlURL`/`launcher`），无 chromedriver/Selenium；链式 context 超时取消、自动等待元素、进程泄漏处理（`leakless`）、100% 测试覆盖宣称。可用系统 Chromium（`launcher.New().BinPath(...)`）避免运行时下载。
- **成熟度**：7.1k star，MIT，`go 1.21`（兼容仓库 `go 1.22`，不需要升级即可编译）；最新 tag v0.116.2 是 2024-07，之后公开提交基本是 sponsor/doc，处于低维护但不坏；217 open issues。如需要更活跃的 CDP 适配可换 `chromedp`（v0.24.8 / 2026-12-08，13.4k star）。
- **stealth 包原理**：`stealth.Page(b)` = 新建 page + `p.EvalOnNewDocument(JS)`；JS 是 `extract-stealth-evasions` 生成产物（`assets.go` 185KB），只做 JS 层补丁，不管启动 flags/UA/头/client hints。
- **Cloudflare/Turnstile 能力证据（关键）**：`go-rod/rod#1208`（2026-09-11 评论）在自有 Cloudflare `managed_challenge` zone 上的实测（同 Mac、同 Chrome 152、每次全新 profile、通过 origin 日志而非驱动自报验证）：
  - rod + `go-rod/stealth`：0/3，3 次点击，60s 超时，未到 origin；
  - rod 默认：0/3；去掉 `enable-automation`：0/3；精简启动 flags：0/3；
  - rod + `NoDefaultDevice()`：**3/3，1 次点击，7–11s，到达 origin**；
  - rod + `DefaultDevice` 且设 `UserAgent`+`AcceptLanguage`：3/3，2–3 次点击，16–26s。
  线上抓到的原因（评论作者用 localhost 抓包）：
  1. rod 默认 device UA 硬编码 `Chrome/114.0.0.0`（38 个版本落后），且 silent 覆盖 `--user-agent`；
  2. `Network.setUserAgentOverride` 不带 `userAgentMetadata`，导致 `Sec-CH-UA` 完全消失；
  3. `navigator.languages` 变 `["en"]`；`stealth.JS` 又把页面的 `navigator.languages` 强制成 `["en-US","en"]`，与本项目 zh-CN 环境不符。
  这是**用户实测的 issue 评论，不是官方 benchmark**，但足以说明：**“裸 rod + stealth 包”不能当作过 CF 的保证；UA/client hints/locale/device 配置错误的代价比 JS 补丁更大。**
- **二阶/实现局限**：
  - CDP 本身的自动化痕迹（`Runtime.enable`、console 调试对象、全局变量/target 行为）是社区长期讨论的检测面，rod/stealth 都不处理；
  - `EvalOnNewDocument` 覆盖主页面与同 target 子 frame，但不能保证覆盖 dedicated worker/service worker 的原生原型一致性；
  - 无头模式（`--headless=new`）与真实 headed X11 仍不同（显卡/窗口/字体/WebGL）；本项目容器已有 Xvfb/noVNC，应走 headed；
  - 进程回收：rod 用 `leakless`，与仓库现有 `browser_reaper` subreaper 方案不同；Go 全量接管时要明确 PID 1 下的孤儿/僵尸回收（`PR_SET_CHILD_SUBREAPER` + `wait4` 循环或保留独立 reaper wrapper）。
- **对本仓库用法**：只用 rod 作为 CDP 传输/页面操作层；**不用 `go-rod/stealth` JS**，而是把 `javsp_web/browser_stealth.py::STEALTH_JS` + 启动参数 + 按 Chromium 版本生成 UA + `Sec-CH-UA` metadata 一起移植；明确 `NoDefaultDevice()`/自定义 device，避免 `Chrome/114` 与缺失 client hints。

### 2.4 smegg99/Unrevealed（go-rod undetected-chrome / Turnstile）

- **原理**：封装 `go-rod/rod v0.116.2`，两种模式：
  - **Direct**：自建 `--remote-debugging-port` 启动 Chrome，`rod.New().ControlURL(ws).NoDefaultDevice()` 连接；`Stealth(page)` 注入 `Page.addScriptToEvaluateOnNewDocument` 脚本（webdriver、`window.chrome.runtime`、permissions、`Function.prototype.toString`、WebGL、hardware、canvas）；启动 flags 包含 `disable-blink-features=AutomationControlled`、`no-first-run`、`start-maximized`、`disable-infobars`，删除 `enable-automation`。
  - **ChromeDriver 模式**：`PatchChromeDriver` 自动下载匹配大版本 ChromeDriver 并补丁去掉 `cdc_` 标记（与仓库 `browser_uc.py` 用 UC `Patcher` 的思路相同）。
  - 另提供 Xvfb 虚拟显示（Linux）、Minimal 资源拦截、内存统计。
- **成熟度**：GitHub 0 star、0 fork、0 issue，单作者，无 release（只有 pseudo-version）；`go 1.25.0`（高于仓库 1.22）；测试仅 `bot.sannysoft.com` + `navigator.webdriver` + 内存统计；Turnstile 证据是 README 一句“Passes Cloudflare Turnstile (as of 27.02.2026)”，无可复现脚本/样本/多轮数据。最后代码提交 2026-03-09，之后只有 README/Discord。
- **能力/局限评估**：思路与本仓库需求高度相似（直连 CDP、Xvfb、stealth flags/JS、驱动补丁），但：
  - 不解决 Cloudflare 的 client hints / UA 版本 / Worker/CDP 二阶检测；
  - 没有会话/预算/deadline/PageWatch/noVNC/cookie 注入的工程实现（这些是本项目核心，必须自研）；
  - 依赖版本与 Go 1.25 门槛；单点维护风险；
  - 作为库引入会把我们锁到它的发布节奏与 rod v0.116.2 上。
- **结论**：**不引为依赖**；可在 spike 中参考/挑选其 stealth JS 与 Chrome 版本探测、Xvfb 启动、patcher 逻辑，移植进自研包并保留我们 zh-CN 与 CookieCloud 语义。

### 2.5 Python undetected-chromedriver / cloudscraper 原理对照

#### undetected-chromedriver（UC）

- 原理：下载匹配 Chrome 的 chromedriver，二进制打补丁去掉 `cdc_` 注入变量；启动 Chrome 加 `--disable-blink-features=AutomationControlled`、移除 `enable-automation`、`useAutomationExtension=false`；用 CDP 注入脚本掩盖 `navigator.webdriver`/Chrome 对象，并配合调试端口模式。
- 本仓库只用了 `uc.Patcher` 给 chromedriver 副本打补丁（`browser_uc.py`），启动仍走 Selenium + `ReapingChromeService`，并用自研 `browser_stealth.py` 补 JS/UA；**没有**用 `uc.Chrome()`。好处是保留 subreaper/代理/窗口/noVNC；局限是 UC 3.5.5（2024-02）与 `undetected_chromedriver` 自身已长期低活跃（1142 open issues），且其 README 自己警告数据中心 IP 很可能过不了。UC 继任 `nodriver` 更活跃（2026-10），但为 AGPL 的 Python 项目，不符合 go-full 方向；若 Python fallback 保留，先冻结当前 UC 路径即可，不急着换 nodriver。
- **对照 Go**：`Unrevealed` 的 `PatchChromeDriver` 只是把 UC 的 cdc_ 补丁翻译成 Go；而更彻底的路线是 **rod/chromedp 直连 CDP，不再需要 chromedriver 二进制补丁**（仍需 stealth JS/flags/UA/client hints）。风险点是 rod/Chromium 自带的 CDP 痕迹与进程回收。

#### cloudscraper

- 原理：不是 TLS 指纹库，而是建立在 `requests` 之上的 Cloudflare JS challenge 解释器：解析挑战页里的 `jschl`/`__cf_chl_opt`，用内置 JS 解释器（native/node.js/js2py）计算答案并提交，拿 `cf_clearance`；1.2.x 只覆盖较老的 IUAM/JS challenge，无法处理现代 `managed_challenge`/JSD/Turnstile 行为验证。上游 3.0.0（2025-06，另一维护者发布）宣称 v1/v2/v3/Turnstile 支持，但本仓库锁 `>=1.2.71,<2`；本机实测 1.2.71 对 f101w 只拿到 403 挑战页。
- 本仓库用法：`vendor JavSP` 的 `Request(use_scraper=True)`（javdb/javbus/javlib/javlibfix）与 `ai_web.py`；失败后走 `flaresolverr.fallback`（FlareSolverr → 人工浏览器）。**它不提供 TLS 模拟**——`requests` 仍是 Python/OpenSSL 的 TLS 指纹。
- **替代映射**：
  - cloudscraper 的“TLS/代码指纹”角色 → `tls-client`/`uTLS`/libcurl-impersonate（但只对被动拦截有意义）；
  - cloudscraper 的“JS 挑战求解”角色 → 真浏览器（Go rod/chromedp）或外部 FlareSolverr；
  - 1.2.71 对 f101w/javlibrary 这类现代 Managed/Non-interactive Challenge 已经无效，Go 化时应直接删掉对云挑战解释器的期待，改“HTTP 快路径 → 浏览器/人工”，用现有 `IsChallengePage`/`ResponseProblem` 判定。

#### FlareSolverr

- 原理：独立 HTTP 服务（Bottle+waitress），收到 `request.get` 后用 Selenium + undetected-chromedriver 启动 Chrome，等挑战过或超时，返回 `solution.response/status/url/cookies`。README 说明每次请求启动新浏览器、内存消耗高；`requirements.txt` 明确 `selenium==4.51.0` + `undetected_chromedriver`。v3.5.x（2026）仍在更新（10 月还有 Turnstile 按键随机抖动的提交）。
- 与仓库集成：`docs/flaresolverr.md` 记录 opt-in、5–60s 等待、独立代理、Cookie 只绑定原 host、日志 warning 避免 Cookie 泄露、不把验证 Cookie 回灌 requests。
- **保留/替代判断**：
  - 短期**保留**，作为独立可选回退 + 兼容现有用户配置；不改 `vf` 接口与 `network.flaresolverr_*` 字段。
  - 中期：同容器 Go 浏览器层（已有 Chromium/Xvfb/noVNC）可接管“自动等待/人工接管”流程，减少第二个容器与 Python 依赖；FlareSolverr 保留为显式可选（例如用户本机已有该容器、或希望隔离 IP/Cookie）。
  - 不可把 FlareSolverr 当成 Go 化目标的一部分删除依赖前必须通过真实站点 parity 验收（§5）。

### 2.6 二阶指纹检测分层（为什么“换个库”不等于过挑战）

| 层 | 检测内容 | utls/curl-go/tls-client | rod/stealth/Unrevealed | 备注 |
|---|---|---|---|---|
| L1 TLS | JA3/JA4：TLS 版本、密码套件顺序、扩展集合/顺序、supported groups、ALPN、GREASE、ECH、MLKEM | ✅（需对应 Chrome 版本 profile；utls 只改 ClientHello，需配 H2） | 真 Chromium 天然正确 | Cloudflare 官方 JA3/JA4 仅 Enterprise 可见，但其他 CDN/自建规则同样用 |
| L1.5 HTTP/2 + 头 | SETTINGS/窗口/优先级、伪头顺序、头顺序、`Sec-CH-UA`/`Sec-CH-UA-Platform`、UA 版本一致性、Accept-Language | 仅 libcurl/fhttp 方案（curl-go/tls-client）完整；utls+`net/http` 不完整 | 真实浏览器完整，但 rod DefaultDevice 会破坏（Chrome/114 + 无 client hints） | rod#1208 实测关键 |
| L2 JS 环境 | `navigator.webdriver`、plugins/mimeTypes、WebGL/canvas/audio、`window.chrome.runtime`、Function.toString、iframe/worker 一致性、时区/语言/屏幕、CDP 痕迹（Runtime.enable 等） | ❌ 无 JS 运行时 | 部分：stealth JS 覆盖常见项；worker/CDP 痕迹未完全覆盖；headless 更易暴露 | 本项目 `browser_stealth.STEALTH_JS` 已覆盖部分，但要补 client hints/语言/版本一致性 |
| L3 会话/行为 | IP/ASN 信誉、代理类型、请求节奏、鼠标/键盘轨迹、Cookie 序列、Precursor 连续评估、`cf_clearance` 设备/IP 绑定 | ❌ | 真浏览器提供行为载体，但自动化轨迹/IP 仍可被 ML 打分 | Cloudflare 官方：`cf_clearance` tied to visitor/device；Precursor 可撤销已有 clearance |
| L4 挑战类型 | 被动规则（直接 403/挑战） / Interstitial Challenge Page（`cf-mitigated: challenge`） / Turnstile widget（交互） / JSD（每请求隐形 JS） | ❌ | 现代挑战页需真实浏览器执行 JS；Turnstile 交互仍需人工/求解服务；JSD 需每页运行 JS 才能维持 `cf_clearance` | 本机 f101w 为 `non-interactive` challenge（无可见 Turnstile 控件） |

**对本项目的含义**：即使 Go 浏览器层把 L1/L1.5 交给真实 Chromium，仍然要在 L2/L3 上尽量保持与现有 Python UC 路径一致（headed Xvfb、zh-CN locale、真实 UA、client hints、合理窗口/设备、稳定 profile、不频繁换指纹），否则出现 rod#1208 的 0/3 情况；对 Turnstile 交互挑战，仍必须 noVNC 人工接管。

---

## 3. 替代映射（现有 Python → Go 候选）

| 现有能力 | 当前位置 | Go 候选 | 能否替代 | 说明 / 门槛 |
|---|---|---|---|---|
| TLS/JA3-JA4 被动指纹（cloudscraper 并不提供；Python `requests`/Go `net/http` 均为默认指纹） | `vendor JavSP web/base.py`、`go/internal/discovery/client.go` | ① uTLS（TLS 层）② bogdanfinn/tls-client（TLS+H2+头）③ curl-go/libcurl-impersonate（全保真） | **部分**（只对被动拦截；对主动挑战无效） | 需 Go ≥1.24/1.25/1.27（取决于选择）；utls 需另配 H2；curl-go 需 CGO + 外部 .so 且社区证据薄弱；建议先 spike 再决定 |
| cloudscraper JS 挑战解释 | `vendor JavSP web/base.py`（use_scraper=True）、`ai_web.py:109` | 真浏览器（rod/chromedp）或 FlareSolverr；Go HTTP 仅做快路径 | **是**（但用浏览器而非解释器） | 1.2.71 对 f101w/javlibrary 已无解；无需在 Go 复刻 cloudscraper，`IsChallengePage`→浏览器/人工即可 |
| selenium + chromedriver + UC Patcher + browser_stealth | `javsp_web/browser_manager.py`、`browser_uc.py`、`browser_stealth.py` | 自研 `internal/browser` + rod（或 chromedp）Driver；移植 flags/UA/STEALTH_JS/client hints；不再需要 chromedriver | **是（需 parity 验收）** | 会话/预算/PageWatch/cookie CDP/noVNC/reaper 全要自研移植；rod 本身不提供这些；Unrevealed 不直接用 |
| FlareSolverr 外部 solver | `docker-compose.flaresolverr.yml`、`vendor .../flaresolverr.py:165` | 短期保留；Go 浏览器层可作同容器内主路径 | **先保留，后降级为可选** | 不要在同一 attempt 同时启动两个浏览器（内存/桌面/预算）；顺序和配置语义需固化 |
| 人工验证 noVNC/Xvfb/x11vnc | `go/internal/sidecar/novnc.go`、`docker-entrypoint-go.sh`、`browser_manager.py:DesktopSupervisor` | **保留原生**，浏览器会话回调 `DesktopHub.Revoke(sessionID)`；补跨进程桌面租约 | **是（无需重写）** | noVNC 文件已在运行镜像；WS 代理/鉴权已有；只需把浏览器会话的所有者从 Python 换到 Go（或并存时统一租约） |
| CookieCloud 注入（CDP） | `browser_manager.py:431`、`flaresolverr.py:_payload_cookies` | Go CDP `Network.setCookie`（rod `page.SetCookies`/proto）+ `UsableCookieWith` 已有过滤 | **是** | 保持过滤/域绑定/不透传规则；补 `scope` 到 fetch payload 解决 bridge gap |
| 预算/deadline/风控状态 | `browser_manager.py` 常量、`discovery/verification.go`、`sidecar/manual_browser.go` | 已有 Go 常量与 `ScopeManager`，新增 `browser.PageWatch` 复用同一常量 | **是** | 常量已冻结，禁止新造数值；只用注入时钟测试 |
| AI 网页 cloudscraper | `javsp_web/ai_web.py` | Go HTTP（可复用 `antibot` 快路径）+ 可选浏览器 | 可后置 | 与主爬虫解耦，等主链路完成再处理 |

### 3.1 推荐路线（结论）

1. **先做缺口补齐而不是替换**：真实挑战的唯一现役兜底仍是 Python UC + noVNC；先把 Go 层“被动 HTTP 指纹”作为可选实验，不改默认行为。
2. **浏览器层走“自研控制面 + 现成 CDP 驱动”**：`rod` 为默认候选（依赖小、兼容 Go 1.22、`NoDefaultDevice` 组合有实测线索），`chromedp` 作为活跃维护备选；两者通过 `Driver` 接口可切换。**不要**依赖 `go-rod/stealth` 或 `Unrevealed`。
3. **FlareSolverr 与 Python 浏览器在过渡期共存**：新引擎默认关闭，通过环境变量切换；保留 `scripts/go_browser_bridge.py` 作为回退路径，真实站点验收通过后再讨论移除。
4. **Go 工具链升级单独决策**：如果只做 Go 浏览器层（rod），`go 1.22` 可编译通过（rod `go 1.21`）；但如果要现代 TLS profile（uTLS/tls-client/curl-go），必须升级 Go 与 Docker 基础镜像，建议作为独立前置 PR/评估项，不混在浏览器层 PR 里。

---

## 4. 全 Go 反爬 / 浏览器层设计

### 4.1 目标、非目标与边界

**目标**
- 用 Go 在应用进程内完成：HTTP 快路径（可选 TLS/HTTP2 指纹）、挑战检测与回退策略、真浏览器会话（自动等待 + 人工接管）、Cookie 注入、预算/deadline/PageWatch、与现有 discovery/verif/provider 层及 Python sidecar 契约的对接。
- 保持现有不变量：不自动解题/不打码、不跨站转 Cookie、不把挑战页交给解析器、普通 403/429/登录页不触发浏览器、noVNC 人工验证始终可用、单桌面互斥、日志不泄露 Cookie/Token/URL/代理凭据。
- 可切换、可回退：默认保持现有 Python 浏览器路径，Go 路径 feature flag 开启；任何失败可一键回退。

**非目标（本设计不做）**
- 不引入第三方 solver API、不自动点击 Turnstile、不伪造/搬运 `cf_clearance` 给其他进程或其他域名。
- 不在本次修改业务代码/合 main/go；不改变现有 `BrowserBackend` 外部 HTTP 契约字段（只在内部补 `scope` 传递，保持向后兼容）。
- 不重写已存在的 `sidecar.ScopeManager`/`DesktopHub`/`novnc`/`discovery.RankingCache`；复用并适配。

### 4.2 分层与包结构（建议）

```text
go/internal/
  antibot/                 # 新增：反爬策略与 HTTP 快路径
    fetch.go               #   Fetcher / FetchRequest / FetchResponse / Policy
    stdlib.go              #   复刻 discovery.NewClient 的 stdlib transport（现状语义）
    impersonate.go         #   可选：tls-client / uTLS / curl-go 适配（build tag 或接口注入）
    challenge.go           #   复用 discovery.IsChallengePage/ResponseProblem；策略判定
  browser/                 # 新增：真浏览器控制面（Go 原生替代 Python browser_manager）
    manager.go             #   Manager 实现 sidecar.BrowserBackend
    session.go             #   Session/Job 状态机、owner 复用、idle/terminal 清理
    driver.go              #   Driver 接口；rod 实现（默认）与 chromedp 备选
    stealth.go             #   移植 browser_stealth.py：flags/UA/STEALTH_JS/client hints
    pagewatch.go           #   移植 _PageWatch / page_problem / page_state / password probe
    cookies.go             #   移植 _browser_cookie_allowed/_cdp_cookie_params/注入
    reaper.go              #   Chromium 子进程/PID 组/subreaper（替代 browser_reaper）
  discovery/               # 现有：Client 增加可选 Fetcher/Solver 注入（不破坏现有 API）
  sidecar/                 # 现有：ScopeManager/DesktopHub/novnc 复用；BrowserBackend 不变
  verif/                   # 现有：BrowserAdapter 不变，Backend 可指向 browser.Manager
```

调用关系：

```text
httpsrv / verif / tasks
        │
        ▼
discovery.Client.FetchHTML ──(fast)──► antibot.Fetcher(stdlib)
        │                                  │
        │  challenge && flaresolverr ────► FlareSolverr HTTP（可选外部）
        │  challenge && browser  ───────► browser.Manager（本进程）
        ▼
RankingCache/解析（只接收非挑战 HTML）

Python sidecar（vendor JavSP 爬虫）
   └─ JAVSP_MANUAL_BROWSER_URL → httpsrv /api/manual-browser/internal/fetch
          └─ sidecar.ScopeManager.BeginJob → browser.Manager（当 engine=go）
          └─ 或 HTTPBrowserBackend → scripts/go_browser_bridge.py（回退）

NoVNC 浏览器面板
   └─ /api/manual-browser/{id}/desktop → sidecar.DesktopHandler → DesktopHub
          └─ browser.Manager 会话状态提供 viewable/needs_interaction
```

### 4.3 接口草案

#### 4.3.1 HTTP 快路径（可选指纹）

```go
package antibot

type FetchRequest struct {
    URL      string
    Headers  http.Header
    Cookies  map[string]sidecar.CookieEntry // 复用 CookieCloud 元数据
    Proxy    string
    MaxBytes int64
    Timeout  time.Duration
}

type FetchResponse struct {
    Status   int
    Headers  http.Header
    Body     []byte
    FinalURL string
    Engine   string // "http" | "impersonate:<profile>" | "flaresolverr" | "browser"
}

type Fetcher interface {
    Fetch(ctx context.Context, req FetchRequest) (*FetchResponse, error)
}
```

- `stdlib.go` 直接复用现有 `discovery.NewClient` 语义（不跟随重定向、`TrustEnv`、socks4/5、connect/read 超时、响应上限）。
- `impersonate.go` 用 build tag 或构造器注入，例如 `NewTLSClient(profile string) (Fetcher, error)`，内部可以是 `tls-client`/uTLS/libcurl；**不污染 `discovery.NewClient` 的默认路径**。建议把 profile 和 UA/client hints 作为一对配置，禁止只在 TLS 层伪装、头仍是旧 UA。
- `Policy` 只负责回退顺序与预算，不做页面解析：

```go
type Solver interface { // 外部 FlareSolverr 或本进程浏览器
    Solve(ctx context.Context, rawURL string, cookies map[string]sidecar.CookieEntry, proxy string, budget time.Duration) (*FetchResponse, error)
}

type Policy struct {
    Fast      Fetcher
    Impersonate Fetcher // nil when disabled
    Flare     Solver    // nil when disabled; 保持 2*(timeout+15) 预算语义
    Browser   Solver    // nil when disabled; 走 browser.Manager + PageWatch
}
```

> 现有 discovery 层的 `FetchHTML` 负责 CookieCloud、headers、2MiB、挑战/状态映射；新增的 `Policy` 只应在 `ResponseProblem.Code == "challenge"`（或 `ReadHTML` 的 challenge）时被触发，并保持 `FlareSolverrTimeoutBudget` / `ManualBudget` 预算公式，不在普通 403/429/登录页触发。

#### 4.3.2 浏览器控制面（实现已有 `sidecar.BrowserBackend`）

不新增 token/attempt 账本：继续由 `sidecar.ScopeManager`（`RegisterScope/BeginJob/Succeeded/CloseScope`）持有 24h token、attempts≤2、总预算 `2*(manual_timeout+5)`；`browser.Manager` 只实现已有接口：

```go
// 既有接口（go/internal/sidecar/manual_browser.go:153）
type BrowserBackend interface {
    Start(ctx context.Context, token, targetURL string, timeout float64, cookies map[string]any, proxy string) (string, error)
    Result(ctx context.Context, token, jobID string) (JobState, error)
    Status(ctx context.Context) ([]map[string]any, error)
    Cancel(ctx context.Context, sessionID string) (bool, error)
    Refresh(ctx context.Context, sessionID string) (map[string]any, error)
    Extend(ctx context.Context, sessionID string) (map[string]any, error)
    BrowserActive(ctx context.Context, sessionID string) bool
    CloseScope(ctx context.Context, scope string) error
}
```

`browser.Manager` 建议结构（不暴露内部实现细节）：

```go
type Manager struct {
    cfg      Config
    scopes   *sidecar.ScopeManager // 读取 token→scope；ValidateToken
    desktop  *sidecar.DesktopHub   // 会话结束/回收时调用 Revoke(sessionID)
    lease    DesktopLease          // 跨进程单桌面互斥（见 4.7）
    driver   Driver                // 默认 rod；可换 chromedp
    clock    func() time.Time      // 单调时钟，测试注入
    mu       sync.Mutex
    jobs     map[string]*job       // jobID -> 作业
    sessions map[string]*session   // sessionID -> 会话
    owner    *driverOwner          // 可复用浏览器实例：token/scope/host/proxy/cookie-key
}

type Config struct {
    ChromiumPath   string        // JAVSP_GOOGLE_CHROMIUM 或 PATH 探测
    ProfileRoot    string        // 临时 user-data-dir 根（每次会话/复用窗口）
    StealthJS      string        // 移植自 browser_stealth.STEALTH_JS（zh-CN）
    Flags          []string      // 移植 create_driver/browser_stealth 的 flags
    MaxJobs        int           // 32，复用现有常量
    MaxAttempts    int           // 2
    IdleReuse      time.Duration // 60s
    TerminalTTL    time.Duration // 60s
    TerminalLimit  int           // 64
    PageLimitBytes int64         // 12MiB
    ProxyDefault   string
}
```

`Driver` 接口（把 rod/chromedp 隔离在后面）：

```go
type Driver interface {
    Launch(ctx context.Context, cfg LaunchConfig) (Browser, error)
}

type Browser interface {
    NewPage(ctx context.Context) (Page, error)
    Cookies(ctx context.Context) ([]Cookie, error)
    Close(ctx context.Context) error
}

type Page interface {
    SetCookies(ctx context.Context, cookies []Cookie) error // CDP Network.setCookie(s)，首次导航前
    SetExtraHeaders(ctx context.Context, h http.Header) error
    Navigate(ctx context.Context, url string) error // 15s page load 超时视为可继续（挑战可能已可见）
    HTML(ctx context.Context) (string, error)
    URL(ctx context.Context) (string, error)
    Eval(ctx context.Context, expr string) (any, error)
    Refresh(ctx context.Context) error
    Close(ctx context.Context) error
}
```

`Driver` 默认实现要点：
- 自建 Chromium 进程（不依赖 rod `launcher` 的默认下载）：`--no-sandbox --disable-dev-shm-usage --no-first-run --no-default-browser-check --window-size=1440,900 --lang=zh-CN --disable-blink-features=AutomationControlled`，移除 `enable-automation`/`useAutomationExtension`；代理 `--proxy-server`；`DISPLAY` 使用容器已有 Xvfb（headed，不用 headless）。
- `NoDefaultDevice()` + **显式** `Network.setUserAgentOverride`（含 `userAgentMetadata`：brands、fullVersionList、platform、acceptLanguage、mobile、architecture、bitness），UA 版本由容器 Chromium `--version` 探测；`navigator.languages` 不写死 `en`，与 `zh-CN,zh` 一致（避免 rod#1208 的三处坑）。
- `Page.addScriptToEvaluateOnNewDocument` 在首次导航前安装移植的 `STEALTH_JS`；不引入 `go-rod/stealth` 的 `en-US` 脚本。
- 不使用 headless；统一走 `DISPLAY=:99`（Xvfb）+ x11vnc/noVNC。若未来需要 headless 仅作为测试/CI fixture，不进入默认路径。
- 进程：`SysProcAttr{Setpgid: true, Pdeathsig: SIGKILL}`；关闭时先优雅关闭 CDP 再杀进程组；`reaper.go` 负责 wait4/僵尸；临时 profile 在会话关闭后删除（参考 `browser_reaper.py` 的作用，不直接复用 Python 进程）。

### 4.4 会话生命周期、排队与并发

与 `javsp_web/browser_manager.py` 对齐：

1. **令牌/预算（已有 Go）**：`ScopeManager.RegisterScope`（token 24h，manual_timeout 钳制 30–300）；`BeginJob` 检查 `jobs<32`、`attempts<2`、首次设置 scope 总 deadline=`now+2*(manual_timeout+5)`，`effective=min(timeout, manual_timeout, remaining-1, 300)`；成功后 `Succeeded(token)` 递减 attempts。Go Manager 的 `Start` 不应再重复扣减。
2. **状态字段**：会话公开字段沿用 `_PUBLIC_FIELDS`：`id/scope/host/status/expires_at/phase/viewable/needs_interaction/stage_started_at/phase_deadline/total_deadline/terminal_reason/terminal_at`；`phase ∈ queued/starting/opening/waiting/verifying/ready/ended/failed`；`viewable` 只在 `phase ∈ {waiting, verifying}` 或 `BrowserActive` 判定时 true；`needs_interaction = phase=="waiting" && !cancelled`。`Scope` 直接写 Go 的真实 scope（修 `scripts/go_browser_bridge.py` 记录的 `go-<hash>` 契约缺口）。
3. **单桌面/单浏览器**：
   - Go `operation` channel/信号量保证一个可见浏览器；其他会话排队，公开 `status=queued/phase=queued`。
   - 同一 `owner=(token, scope, host, proxy, cookieKey)` 且浏览器仍存活、在 60s 空闲窗口内：复用页面，刷新则 `Reset` watch；否则关闭旧 driver 并重新 launch（先释放桌面租约再申请）。
   - 桌面租约必须跨进程（见 4.7）。
4. **取消/过期/scope 关闭**：
   - `Cancel(sessionID)`：设置 cancel reason（默认 `cancelled`）→ 终止会话 → `DesktopHub.Revoke(sessionID)` → 若不是成功态则关闭 driver；返回公开 session。
   - `CloseScope(scope)`：丢弃该 scope 所有 token 对应的 jobs/sessions，关掉属于它的 driver，revoke 对应桌面；会话终结原因 `scope_closed`。
   - `Refresh(sessionID)`：仅对活跃（opening/waiting/verifying）会话发刷新事件，重启 watch epoch；`Extend(sessionID)`：每次加 `SESSION_EXTENSION_SECONDS=120`，累计不超过 `SESSION_EXTENSION_LIMIT_SECONDS=240`，同时增加 session/scope deadline 与 job expires，重置 watch 进度窗口；超限返回错误（对应 Python `本次验证已达到最长延长等待时间`）。
   - `TTL/Terminal`：结束会话保留有界终端记录 60s/最多 64 条；`shutdown` 清空并关浏览器。
5. **并发与预算安全**：所有页面 I/O 不持锁；锁内只改状态；读取页面在取消/超时后必须再次 `check()`（Python 在 Selenium 读后检查，Go 用 `ctx` 取消 + 每次循环检查）；`BrowserMaxJobs=32` 与 `BrowserMaxAttempts=2` 保持。

### 4.5 Cookie 注入（CDP）对齐

从 `browser_manager.py:355-448` 逐条移植，保持字节级外的语义等价：

| 规则 | Python 现行为 | Go 实现 |
|---|---|---|
| 丢弃进行中挑战 cookie | `_cfuvid`、`__cf_chl*` 一律不注入 | `discovery.UsableCookieWith`（已存在）或 `browser.CookieAllowed` 同规则 |
| clearance 透传 | `cf_clearance`、`__cf_bm` 仅在 `JAVSP_CF_COOKIE_PASSTHROUGH` 开且 entry 是 CookieCloud 元数据 dict 时允许 | 同一 env（`CFCookiePassthroughEnabled()`），同一元数据判定；纯值 cookie 忽略 |
| 域绑定 | entry.domain 必须与请求 host 相同或是其父域（`target==bare || target.endswith("."+bare)`），否则回退 host | 完全同逻辑，注意 cased host |
| path | entry.path 必须以 `/` 开头，否则 `/` | 同 |
| secure/httpOnly/expires/sameSite | 保留；`expires` 取 `expires` 或 `expirationDate`，>0 才写；`sameSite` 映射 `strict/lax/none/no_restriction` | 传 `proto.NetworkCookieParam`（rod）或 CDP `Network.setCookie` 字段；保持 ISO/epoch 语义 |
| 注入时机 | 首次 `driver.get(url)` 之前 `Network.setCookie`；CDP 失败才降级 `driver.add_cookie` | 在 `Page.Navigate` 前 `SetCookies`；失败记 job error（或按 parity 仅记录，不阻断首次导航前注入挑战所需的 CookieCloud 登录态——建议报错并保持与现 Python 的降级等价：降级到无 CDP 的更简 cookie，但 Go rod 只有 CDP，故失败按 job error `browser_error` 处理并在验收中确认） |
| 回调/结果 | 仅回传 `{status:200,url,response}` 给爬虫；不导出浏览器 cookie | `JobState.Result` 字段保持；**不导出 cookies 到 HTTP 客户端**（与 `docs/flaresolverr.md` 一致） |
| 复用续页 | `flaresolverr.manual_page` 在同一浏览器会话读取后续页 | Go 侧同一 token+host 的第二个 `Start` 在同 owner 存活时复用页面并注入同一 cookies（不重新登录） |
| 跨域重定向 | 最终 host 与请求 host 不同则 `_SessionStop('redirect')`，隔离登录 Cookie | 同：每轮读取比较 `urlsplit(final).hostname.casefold()` 与 host，且拒绝带 userinfo 的 URL |

### 4.6 预算、deadline 与 `_PageWatch` 语义对齐

Go 已有常量（`go/internal/sidecar/manual_browser.go:30-46`、`go/internal/discovery/verification.go:14-29`）与 Python 完全一致，**只复用不新造**：

| 常量 | 值 | Python | Go 现有 | 新 `browser` 使用点 |
|---|---:|---|---|---|
| `CHALLENGE_NO_PROGRESS_WINDOW` | 150s | `browser_manager.py:187` | `sidecar.ChallengeNoProgressWindow` | `PageWatch.observe` 判定 stalled 窗口 |
| `EMPTY_STALL_AFTER` | 6s | `:188` | `sidecar.EmptyStallAfter` | 空页 stall 判定 |
| `READ_FAILURE_GRACE` | 4s | `:189` | `sidecar.ReadFailureGrace` | 页面读取连续失败容忍 |
| `SESSION_EXTENSION_SECONDS` | 120s | `:190` | `sidecar.SessionExtensionSeconds` | `Extend` 每步 |
| `SESSION_EXTENSION_LIMIT_SECONDS` | 240s | `:191` | `sidecar.SessionExtensionLimit` | `Extend` 上限 |
| `MANUAL_FALLBACK_SECONDS` | 120s | `:192` | `sidecar.ManualFallbackSeconds` | 自动预算耗尽后一次性人工窗口 |
| `MANUAL_FALLBACK_MIN_BUDGET` | 30s | `:193` | `sidecar.ManualFallbackMinBudget` | 仅当有真实等待预算才给人工窗口 |
| `FlareSolverrMaxWaitSeconds/Overhead` | 60/15 | `vendor flaresolverr.py` | `discovery` + `sidecar` | FlareSolverr 预算 `2*(timeout+15)` |
| `RankingVerificationTTL/Continue/Page` | 300/25/15 | `discovery_api` | `discovery/verification.go` | 验证注册表（保持不变） |
| `BrowserMaxJobs/MaxAttempts/TokenTTL/TerminalTTL/TerminalLimit` | 32/2/24h/60s/64 | `browser_manager.py` | `sidecar/manual_browser.go` | Manager 限额 |

**`PageWatch` 移植算法**（Go struct，时钟注入）：

```go
type PageWatch struct {
    deadline      time.Time
    challengeSince *time.Time
    emptySince     *time.Time
    signature      pageSignature // (ready,title,text,resources,interactive)
    changedAt      *time.Time
    readErrorSince *time.Time
}

// observe returns: "loading" | "interactive" | "manual" | "stalled" | "empty-stalled"
func (w *PageWatch) Observe(problem string, state *PageState, now time.Time) string
```

对齐要点：
- `signature` 变化即更新 `changedAt`；`problem=="challenge"`：
  - 无 live probe（`state==nil`）→ `interactive`（不武断 stalled）；
  - `state.Interactive` → `interactive`；
  - `state.Ready` 不是 `complete`/`interactive` → `loading`；
  - 已到 deadline → `manual`（自动预算花完转人工兜底）；
  - 仍在推进：`now-changedAt < 150s` 或 `now-challengeSince < 150s` 或 `deadline-now < 150s`（预算比窗口短时由调用方 deadline 收尾）→ `loading`；否则 `stalled`；
- `problem=="login"` → `interactive` 并清 challenge/empty；`problem=="empty"`：页面未完成则 `loading`，否则 `emptySince` 满 6s → `empty-stalled`；未知 problem 保守等待；
- `ReadFailed(now)` 返回 `now-readErrorSince >= 4s`；`ReadOK` 清除；
- **`page_problem(url, html, loginVisible)`** 与 `browser_manager.py:334` 完全一致：登录路径集合 `LOGIN_PATHS`（`/login,/signin,/sign_in,/users/sign_in,/doc/driver-verify,/pay,/subscribe`）；`IsChallengePage(html)` 或 `<title>...attention required` → challenge；空 HTML/非 http(s)/`<title>privacy error` → empty；否则用 DOM 可见 password 探针（`_PASSWORD_PROBE_JS` 的 Go 移植）或静态 `_PasswordProbe` 判 login；
- 浏览器读取循环（与 Python `fetch` 对齐）：
  1. `Navigate`（timeout 视为不致命）；
  2. 循环：检查 cancel/scope deadline/session deadline → 若 `lastProblem=="challenge"` 且符合条件且已到 deadline 且非 `operator_prompted` 且未用过人工兜底 → 一次性 `grantManualFallback()`（+120s，延长 session/scope/job）；若已提示过则不再自动延期；
  3. 处理 `refresh` 事件：清事件→置 `opening`→`Refresh`→`watch.Reset()`（保留 challenge since）；
  4. `HTML()/URL()` 读取失败：`check()`；`ReadFailed` 才报 `connection_lost`；否则按等待中/opening 设置 phase 并 sleep 250ms 继续；
  5. host 不一致或 URL 有 userinfo → `redirect`；
  6. `problem := PageProblem(...)`；无问题：页面 >12MiB → `page_too_large`；否则 `ready` + 成功返回 `{status:200,url,response}`；
  7. `state := PageState()`（无 live probe 时为 nil）→ `watch.Observe`；`manual` 且不允许/已提示→`timeout`，否则补一次人工窗口；`empty-stalled`→`empty_stalled`；`interactive/manual/stalled` 或已人工兜底仍 challenge→`waiting`（`viewable/needs_interaction=true`）；否则 `opening/verifying`；
  8. 最后 `cancel.Wait(250ms)`；`finally` 写终端 reason 并决定 close 或 idle 复用，`operation` 释放。
- **错误码映射**：直接复用 `discovery`/`sidecar` 已有 `browserErrorCodes` 与文本模式（`discovery/verification.go`），Go Manager 的 job `error_code` 取值必须来自同一集合：`stalled/empty_stalled/connection_lost/navigation_failed/browser_start/browser_error/redirect/page_too_large/timeout/cancelled/scope_closed`；不要新增导致 `VerificationFailure` 未知的代码。

### 4.7 人工验证 noVNC 桥接

- **保留** `sidecar.DesktopHub` + `DesktopHandler`（`/api/manual-browser/{id}/desktop`）与 `sidecar/novnc.go` 的 WS 代理；`serve` noVNC 静态、`x11vnc` 按需启动、`/tmp/javsp-xdesktop.sock` 控制协议不变。
- **Go Manager 与桌面桥的接口**：
  - `Manager.Status()` 输出的 session 行必须含 `id/scope/host/phase/viewable/needs_interaction/expires_at` 等字段（与现有 `BrowserBackend` 约定一致）；`DesktopHandler` 的 `Authorized` 回调通过 `Backend.BrowserActive(ctx, sessionID)` 判断。
  - 会话进入 `waiting`/`verifying` 且 `!cancel` 时 `viewable=true`（与 `browser_manager` 的 `_viewable_locked` 及 `browser_active` 对齐：`phase in opening/waiting/verifying` 判 active）。会话终结、取消、scope 关闭、`shutdown` 时调用 `desktop.Revoke(sessionID)`；`ControlHandler` 的 cancel/refresh/extend 直接调用 Manager 方法。
- **跨进程桌面租约**：目前 `browser_manager.py` 在 Python web 进程内用 `_google_browser_session_lock`/`desktop_lock` 与 Google 图片搜索浏览器互斥；Go 接管手动浏览器后，如果 Google 浏览器路径仍在 Python 子进程，需要把租约迁到桌面 supervisor 的 `/tmp/javsp-xdesktop.sock`（增加 `browser-acquire/browser-release` 命令）或由 Go `DesktopLease` 提供统一互斥，避免两个进程同时操作 `:99` 造成串屏。**这是 Go 引擎启用前必须解决的集成点。**
- **安全/鉴权不变**：仅管理员、Origin/Host 校验、会话有效期、连接期间持续校验、单观看者、撤销后关闭 WS；内部 fetch 仅 loopback + 每任务随机 token；不暴露 VNC 端口、不记录 Cookie/Token/完整 URL。

### 4.8 与 Go provider 层的衔接

1. **discovery 客户端**（`go/internal/discovery/client.go`）：
   - 保持现有 `FetchHTML`/`FetchMoreHTML` 的请求构造、CookieCloud 注入、2MiB 上限、状态映射与错误文案；在 `Client` 上新增可选字段（不破坏现有调用）：
     ```go
     type Client struct {
         HTTP        *http.Client
         Provider    CookieCloudProvider
         Passthrough *bool
         // 新增（nil = 保持现状）
         Fetch    antibot.Fetcher // 可选指纹快路径
         Policy   *antibot.Policy // 挑战回退策略（Flare/Browser）
         ProxyURL string          // 浏览器/FlareSolverr 独立出口（沿用 network.flaresolverr_proxy？需与配置层对齐）
     }
     ```
   - 现有 `ResponseProblem` 的 `challenge` 判定是唯一触发点；`IsChallengeResponse` 用于判断 FlareSolverr 返回是否仍被挑战（保持 `429 不算挑战`、`cf-mitigated` 优先、`title+CF marker` 规则）。错误文案和 code 不改变（前端 `VerificationNotice` 依赖 `challenge` 等）。
   - `FetchHTML` 仅把**通过挑战校验的**页面交给解析：browser 结果需再过 `IsChallengePage`/login 路径/最终 host 校验；挑战页绝不写入 `RankingCache`，`AutoVerificationPayload`/`AttachVerification` 流程保持。
2. **javranking provider**：`go/internal/javranking/provider.go` 已通过 `discovery.NewClient` 的 HTTP 客户端读 `.md`/HTML；接入后自动共享 policy（按 host/domain 决定是否允许浏览器或仅 HTTP；`javranking.cc` 之类不应误触发浏览器）。`RankingProvider` 接口不变。
3. **verif / 验证注册表**：`verif.BrowserAdapter` 继续桥接 `sidecar.ScopeManager` + `BrowserBackend`；当 `browserBackend` 改为 `*browser.Manager` 时，`RegisterScope/Start/Result/Status/Cancel/CloseScope` 全在进程内，`VerificationRegistry.scopeSession` 的 `scope` 字段由 Manager 直接填 Go 真 scope（修复 bridge gap）。`VerificationRecord` 语义与 `ManualBudget`/`ManualFallback` 不变。
4. **Python sidecar 爬虫（vendor JavSP）**：
   - 保持 `JAVSP_MANUAL_BROWSER_URL=http://127.0.0.1:<port>/api/manual-browser/internal/fetch` 与 `JAVSP_MANUAL_BROWSER_TOKEN`；`ScopeManager.InternalFetchHandler` 校验 token→`BeginJob`→调用 `browserBackend.Start`。当 `JAVSP_BROWSER_ENGINE=go` 时 `browserBackend` 是 Go `browser.Manager`；当未启用或启动失败时回退现有 `HTTPBrowserBackend`（Python bridge）。这样 vendor 代码零修改即可切换。
   - 爬虫侧 `cloudscraper`/`requests` 快路径先保持；未来将某来源迁到 Go provider 时，使用 `antibot.Fetcher` + `Policy`。不要试图在 Go 中复刻 cloudscraper 的 JS 解释器。
5. **配置/env 映射**（建议）：
   - `JAVSP_BROWSER_ENGINE=python|go`（默认 `python`，Go 引擎通过真实站点验收后再考虑改默认）
   - `JAVSP_ANTIBOT_HTTP=off|tlsclient|utls|curlgo`（默认 `off`，实验性）
   - `JAVSP_BROWSER_DRIVER=rod|chromedp`（默认 `rod`，内部可覆盖）
   - `JAVSP_BROWSER_STEALTH=1`（沿用现有 `JAVSP_BROWSER_STEALTH` 语义；未启用时仍保持 UC 同类 flags 与否需在验收中固化）
   - `JAVSP_BROWSER_BRIDGE_PORT`、`JAVSP_MANUAL_BROWSER_URL` 保持；`network.manual_browser_*`/`flaresolverr_*` YAML 字段不变。
6. **预算/配置读取**：继续走现有 `httpsrv/config_validation.go`/`sidecar/config.go` 的字段与范围（`manual_browser_timeout` 30–300、`flaresolverr_timeout` 5–60），不在新包里重复定义默认值；`ManualBudget` 已有 `sidecar.ManualBudget` 与 `discovery.ManualBudget` 两处同式实现，新代码引用其中一处，避免第三份公式。

### 4.9 进程/资源/安全设计

- **进程回收**：Go 二进制在 go-full 容器是 PID 1。启动 Chromium 需 `Setpgid: true` + `Pdeathsig: SIGKILL`；安装 `PR_SET_CHILD_SUBREAPER`（`golang.org/x/sys/unix` 已是间接依赖，或标准 syscall）并起 `wait4` 循环回收孤儿；或保留一个极小的 Go reaper 旁路。退出/取消时先 `Browser.Close()` 再 `kill(-pgid, SIGKILL)`，最后删除临时 profile。必须写 Linux 单测/集成测试验证无僵尸、无遗留 chromium。
- **资源上限**：同一时间只有一个可见浏览器。`MaxJobs=32`、attempts=2、每会话 12MiB HTML 上限、响应体限制沿用；每个 job 的临时 profile 在关闭时删除；监控 RSS/进程数（参考 Unrevealed `BrowserMemory` 思路但不引入依赖）。
- **网络/SSRF**：浏览器/FlareSolverr 请求目标仅允许 `http/https`、无 userinfo、原 host 相同才返回结果；重定向最终 host 不同则 `redirect` 失败；`BrowserProxyURL` 仅允许无认证 `http/socks4/socks5`（已有校验）。代理由 `network.flaresolverr_proxy`/配置独立给出，不自动继承普通爬虫的 `HTTP_PROXY`（保持文档语义）。
- **日志/凭证**：Go 日志不输出 token、cookie 值、完整 URL（沿用 Python `_service_error`/脱敏约定）；不记录 challenge HTML；错误信息不含服务原始 body。
- **锁与死锁**：`operation` 获取必须可被 cancel/scope close 中断（`select` ctx + ticker）；页面读取期间不持锁；`CloseScope` 不等待页面读取（发 cancel，由工作 goroutine 在 250ms 内退出）；`desktop.Revoke` 不阻塞。
- **兼容性**：`HTTPBrowserBackend` 与 `BrowserBackend` 接口保留；`scripts/go_browser_bridge.py` 保留；Go 引擎只替换 `app.browserBackend` 的构造，不动 `wire/app.go` 以外调用方。

---

## 5. 真实过挑战验证方案（f101w / javlibrary，UC ~2min 现状 vs Go 方案实测）

### 5.1 本机只读探测（已做：2026-12-17 06:44–06:47 UTC，Windows + 本机 TUN 出口，HKG 边缘）

方法：只发送 GET 排行榜页，不登录、不提交表单、不保存 Cookie；`allow_redirects=False`；仅记录状态/关键响应头/标题/大小/耗时/CF 标记。

| 目标 URL | 测试臂（arm） | HTTP | `cf-mitigated` | 标题 | 大小 | 耗时 | 结论 |
|---|---|---|---:|---|---:|---:|---|
| `https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1` | Python `requests`（典型无 TLS 模拟） | 403 | `challenge` | `Just a moment...` | 5500 | 1.17s | 挑战 |
| 同上 | `cloudscraper 1.2.71` | 403 | `challenge` | `Just a moment...` | 5434 | 1.05s | 挑战（未解） |
| 同上 | `curl_cffi impersonate=chrome` | 403 | `challenge` | `Just a moment...` | 5964 | 0.48s | 挑战 |
| 同上 | `curl_cffi impersonate=chrome131` | 403 | `challenge` | `Just a moment...` | 6008 | 0.53s | 挑战 |
| 同上 | `curl_cffi impersonate=safari` | 403 | `challenge` | `Just a moment...` | 5645 | 0.43s | 挑战 |
| `https://www.javlibrary.com/cn/vl_bestrated.php?&mode=1&page=1` | `requests` | 403 | `challenge` | `Just a moment...` | 5428 | 0.93s | 挑战 |
| 同上 | `curl_cffi impersonate=chrome131` | 403 | `challenge` | `Just a moment...` | 5928 | 0.51s | 挑战 |
| `https://javdb.com/rankings/movies?p=daily&t=censored&locale=en`（对照） | `requests` | 200 | 无 | `Daily censored movies ranking...` | 86512 | 1.34s | 正常返回 |
| 同上（对照） | `curl_cffi impersonate=chrome131` | 200 | 无 | 同上 | 86512 | 0.86s | 正常返回（页面含 `challenge-platform` JSD 脚本） |

f101w 403 响应头补充（已观察）：`Server: cloudflare`、`CF-RAY: ...-HKG`、`Cf-Mitigated: challenge`、`Accept-CH`/`Critical-CH` 列出完整 `Sec-CH-UA-*` 系列、CSP 允许 `https://challenges.cloudflare.com` 与 `challenge-platform` 脚本；挑战页内：`window._cf_chl_opt`、`cType: 'non-interactive'`、`challenge-platform/h/g/orchestrate/chl_page/v1`、`__cf_chl_tk` 等。说明是 **Managed / non-interactive Challenge Page**（JS 自动挑战），不是交互式 Turnstile 点击，也不是纯 TLS 拦截。

**解读与限制**
- 该结果直接证明：在这条网络/边缘上，**仅替换 TLS/HTTP2 指纹（curl_cffi 与 curl-go 同源 libcurl-impersonate）不能通过 f101w/javlibrary 的挑战**；`cloudscraper 1.2.71` 同样不能；必须走可执行 JS 的真浏览器（或外部 FlareSolverr）。
- 这不是 Go `utls`/`tls-client` 的直接测试（本机无 Go），但同属“只改 TLS/头、无 JS”的路径，预期一致；仍需在 Go spike 中复测。
- 探测来自开发机（TUN/代理出口 HKG），与 NAS 家宽/数据中心出口的 IP 信誉、边缘节点不同；不能据此预测 NAS 成功率。`javdb` 对照证明本机 HTTPS 出网正常，且 JSD 脚本在正常页面存在但不阻断。
- 该探测未触发任何账号/登录态，也未尝试绕过挑战，仅用于确认当前站点挑战类型与方案边界。

### 5.2 在 NAS/容器上的对照实验设计（待执行）

**站点与 URL**
- 主目标：`https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1`（以及第 2 页 `&page=2` 验证续页/续会话）。
- 次目标：`https://www.javlibrary.com/cn/vl_bestrated.php?&mode=1&page=1`（若 NAS 可达；作为同站不同域名的复验）。
- 对照：`https://javdb.com/rankings/movies?p=daily&t=censored&locale=en`（必须 200，不得回归）。
- 不使用生产数据/用户 Cookie；如使用 CookieCloud，固定一份测试快照并只检查是否带登录态，不记录值。

**实验臂（arm）**（每臂独立干净 profile / 交替顺序，避免 IP/时序偏差；同一台 NAS、同一出口、同一时段）

| 编号 | 路径 | 目的 |
|---|---|---|
| A（基线） | 当前 Python `BrowserManager` + Chromium（Xvfb headed + UC 补丁 + browser_stealth，`network.manual_browser_enabled=true`，超时 300s） | 复现“约 2 分钟自动过挑战”的现状；记录 pass/耗时/点击/失败原因 |
| B | Go `browser.Manager`（rod + 自研 stealth 移植：zh-CN、按 Chromium 版本 UA + `userAgentMetadata`/Sec-CH-UA、`NoDefaultDevice`；Xvfb headed） | 核心对照；验证 Go 层是否达到 A 的通过率/耗时 |
| C | Go Manager 但 `headless=new`（无 Xvfb） | 验证 headless 是否更易被检测（预期较差，仅作边界） |
| D | Go Manager + `go-rod/stealth` 包（不使用自研脚本） | 复现 `rod#1208` 的 0/3 风险，作为反例 |
| E | Go HTTP 快路径（stdlib / 可选 tls-client 或 curl_cffi/c LIB 同源） | 确认被动层对当前挑战无效（预期 403 challenge） |
| F | FlareSolverr（现有可选容器，如 NAS 已配置） | 作为外部 fallback 对照；记录耗时/成功率/内存 |
| G（人工） | 任一 Go 会话进入 waiting 后，通过 noVNC 管理员面板点击/刷新/延长/取消 | 验证人工桥接、权限、撤销、单桌面互斥不回归 |

**协议**
- 每臂运行 **≥3 轮**（建议 5 轮，间隔 ≥5min，随机/交替臂顺序），每轮使用全新临时 user-data-dir，清空 Cookie（除测试 CookieCloud 快照外）；记录 `cf-ray`、最终 URL、HTTP 状态、是否到达 origin（用榜单标题/行数验证，而非仅看浏览器 `document.title`）、`cf_clearance` 是否签发（仅布尔/长度，不记值）、页面是否仍含 `_cf_chl_opt`/`Just a moment`、点击次数（如可见）、从导航到通过的秒数、失败错误码、浏览器 RSS/进程数、宿主机 CPU。
- 判定必须由**解析结果**确认（`VerifiedPageRows`/`RankingCache` 产出行数 >0 且非挑战页），不能只看 driver 自报“URL 变了”或标题变化（rod#1208 作者提到过 2 次假阳性）。
- 自动化脚本只做“导航 + PageWatch 自动等待 + 判定”，不自动点击 Turnstile；交互挑战一律通过 noVNC 人工完成并单列“人工依赖”。

**验收门槛（建议）**
1. 在 f101w 上，B（Go）与 A（Python 基线）的自动通过率差不超过 1 轮/5 轮；若 A 可自动过，B 至少同等；耗时不超过 A 的 1.5 倍或不超过 300s 预算。若 A 在该出口也过不了（IP 信誉/出口差异），如实记录为“出口不可过”，不以 Go/Python 归因。
2. 挑战页零误解析：任何 `IsChallengePage` 命中的响应不得进入榜单缓存/解析器；错误码与前端展示与现状一致。
3. 续页/续会话：首轮通过后同一 token/host 的第 2 页使用同一浏览器会话续取成功率 ≥ A；跨 host 跳转必定 `redirect` 失败；`CloseScope`/取消后无残留 chromium，桌面 WS 被 revoke。
4. 对照站点 javdb 始终 200；不出现因启用 Go 引擎导致的普通 403/登录页误触浏览器。
5. 预算/超时/人工兜底：150s 无进展 → stalled/waiting；预算耗尽 → 一次性 120s 人工窗口；`Extend` 120s/上限 240s；取消/过期/scope 关闭全路径单测+集成测试通过。
6. 资源：单浏览器模式下容器 RSS 增量与 A 同量级；无僵尸进程；48h 空闲无泄漏。

### 5.3 目前未验证 / 需要后续实测的点

- 本机**无 Go 工具链、无 Chromium**：未编译/未运行任何 Go 方案；B/C/D/E/G 臂全部是待执行验证，不是结论。
- `rod` + 自研 stealth 移植在 f101w/javlibrary/真实 NAS 出口的实际通过率未知；`rod#1208` 的 3/3 是第三方在自有 Cloudflare zone 上的一轮小样本，不能直接外推到 f101w。
- `utls`/`tls-client`/`curl-go` 在 Go 中与 `net/http` 的集成（代理/超时/重定向/HTTP2）未实测；本机用 `curl_cffi` 代替只证明 libcurl-impersonate 同源行为。
- Turnstile 交互挑战、JSD 持续评估、Precursor 撤销在本项目站点上的实际触发情况未测。
- noVNC 跨进程桌面租约、Python Google 图片浏览器与 Go 浏览器共存未设计到代码级/未测试。
- 许可证/供应链审查（尤其若引入 tls-client/utls/rod 的传递依赖、curl-impersonate 二进制/库分发）需走仓库依赖评审。

---

## 6. 风险与回退

| 风险 | 影响 | 缓解 | 回退 |
|---|---|---|---|
| Go 版本升级牵动全仓库（go.mod、Dockerfile、CI action） | 编译/镜像/依赖传递变化 | 把工具链升级独立成前置 PR，仅升 Go + 验证现有测试；浏览器层本身用 rod（go 1.21）可不动 Go | 不升级则暂不引入 utls/tls-client/curl-go 现代版本；浏览器层仍可用 rod |
| rod 低维护（v0.116.2/2024-07）或 chromedp API 变动 | 后续 Chrome/CDP 兼容风险 | 抽象 `Driver` 接口；CI 里做 rod/chromedp 二选一 spike；锁定版本 + 记录 Chrome 版本 | 切换另一驱动实现，Manager/PageWatch 不动 |
| rod 默认 UA/client hints/locale 误配 | 直接 0/3 不过 CF（rod#1208） | 明确 `NoDefaultDevice` + `userAgentMetadata` + zh-CN；禁止 `go-rod/stealth` 的 en-US 脚本；验收硬门槛 | 回退 Python UC（env `JAVSP_BROWSER_ENGINE=python`） |
| CDP/worker/iframe 二阶指纹仍被识别 | Go 浏览器通过率低于 Python UC | 先按 B 对照实测；保留 Python fallback；不宣称“过所有挑战”；必要时只做“提高自动通过率 + 人工兜底” | 同上 |
| 容器 IP 信誉/数据中心出口 | 所有浏览器方案均过不了，误判为 Go 缺陷 | 记录出口与 `cf-ray`，同出口 A/B 对照；区分“出口不可过”与“实现缺陷”；UC README 本身警告 datacenter IP | 不改变网络策略；保留 FlareSolverr/人工/外站代理 |
| cf_clearance 设备/IP 绑定 + Precursor 重评估 | “导出 cookie 复用”方案不可靠 | 不做 clearance 回灌；同会话续页；每次挑战按 PageWatch 处理 | 现有 Python 逻辑本就是会话内浏览器解析，不受影响 |
| 单桌面互斥（Python Google 浏览器 vs Go 手动浏览器） | 操作员看到错窗口/webdriver 抢焦点 | 跨进程桌面租约（xdesktop socket）或 Go 引擎启用前先停用/迁移 Google 浏览器路径；单浏览器 operation 锁 | 关闭 Go 引擎，桌面仍由现有 Python supervisor 管理 |
| 进程/僵尸/内存泄漏 | 容器资源耗尽 | `Setpgid`/`Pdeathsig`/subreaper+wait4；profile 清理；空闲 60s 关闭；压测/48h 泄漏测试 | 重启容器；保留 Python 路径时可回退 bridge |
| 依赖供应链/许可证 | 引入未验证代码或 GPL/AGPL | 只引 MIT/BSD 且 pin 版本；不引 Unrevealed/cloudscraper/UC 到 Go；curl-go 不引为核心；依赖评审 | 不启用实验性依赖；默认 stdlib + Python fallback |
| 失败后挑战页污染缓存/误报成功 | 榜单/详情写错 | 所有入口统一 `IsChallengePage`/`ResponseProblem`/`IsChallengeResponse`；验收门 2 强制校验最终解析；禁止挑战页通过 | 保留上一份可用榜单（现有 RankingCache 语义）、人工重试 |
| FlareSolverr 双浏览器/预算竞争 | 内存翻倍、桌面冲突 | 策略固定顺序且同一时刻只用一个浏览器；共享 `ScopeManager` 预算；开启 Go 浏览器时默认不并行 FlareSolverr（或显式配置） | 关闭 Go 引擎或关闭 flaresolverr_enabled |

**回退开关（默认安全）**
- `JAVSP_BROWSER_ENGINE=python` 为默认；Go 引擎上线后任何验收失败可改回，重启后 `app.browserBackend` 回到 `HTTPBrowserBackend`（`scripts/go_browser_bridge.py` + Python `browser_manager`），现有 noVNC/Xvfb/DB/前端零改动。
- `JAVSP_ANTIBOT_HTTP=off` 为默认；TLS 指纹实验完全旁路，失败不影响 fast path。
- `flaresolverr_enabled` 配置字段保留；FlareSolverr 容器/文档/测试不删除。
- 分支策略：仅报告提交在 go-full 候选分支；不合 main/go；回退即 revert 文档提交/不启用开关。

---

## 7. 建议的分阶段实施（本次不执行，供协调者拆单）

1. **Phase 0（本报告）**：结论/设计/验证方案评审；确认 Go 工具链升级与否、浏览器引擎默认开关、跨进程桌面租约方案。
2. **Phase 1（spike，独立分支）**：不接业务，仅在容器/CI 内做：
   - rod vs chromedp 最小 Driver（启动系统 Chromium + Xvfb headed + NoDefaultDevice + UA/client hints + 注入移植 STEALTH_JS + 读 HTML/URL/Eval），跑 `f101w/javlibrary/javdb` 3 轮对照；确认通过率/耗时/资源/僵尸。
   - 可选 HTTP spike：tls-client（若升 Go）或 uTLS 与 `discovery.Client` 的接口适配，验证 passive JA3/JA4 及现有 discovery 单测不回归。
3. **Phase 2（Go 浏览器层）**：实现 `internal/browser`：Manager 实现 `BrowserBackend`、PageWatch/page_problem/password probe、cookie CDP、reaper、noVNC 回调与跨进程租约；用现有 `tests/test_manual_browser*.py`/Go sidecar/verif 测试做 parity；Linux 集成测试用可控本地挑战页（无外站依赖）。
4. **Phase 3（接入 provider/sidecar）**：`wire/app.go` 按 `JAVSP_BROWSER_ENGINE` 选择 Manager/HTTPBrowserBackend；discovery `Client` 接 `antibot.Policy`；补齐 fetch payload `scope`；真实 NAS 验收按 §5.2（人工执行）。
5. **Phase 4（清理/可选）**：验收通过且稳定后，才讨论将 FlareSolverr 降级为可选外部、整理 Python 依赖；在此之前不移除 `selenium/undetected_chromedriver/cloudscraper`、不删 `go_browser_bridge.py`。

---

## 8. 证据与引用清单

### 8.1 本仓库文件（只读研读）

- `javsp_web/browser_manager.py`：`BrowserManager`(:546)、`_PageWatch`(:255)、`page_problem`(:334)、`_inject_browser_cookies`(:431)、`create_driver`(:513)、常量(:187-193)、状态(:690-885)
- `javsp_web/browser_uc.py`（`patched_driver`:54）、`javsp_web/browser_stealth.py`（`STEALTH_JS`:63、`install`:157）
- `vendor/JavSP/javsp/flaresolverr.py`（`solve`:165、`fallback`:211、`manual_solve`:227、`manual_budget`:276）
- `vendor/JavSP/javsp/web/base.py`（`Request`:56、cloudscraper:71）、`javsp_web/ai_web.py`（cloudscraper:15/109）
- `javsp_web/tasks.py:3429`（Google 图片浏览器 Selenium）、`javsp_web/browser_reaper.py`
- `go/internal/discovery/client.go`（`NewClient`:61、`FetchHTML`:311）、`challenge.go`（`IsChallengePage`:22、`UsableCookieWith`:63、`ResponseProblem`:146、`IsChallengeResponse`:194）、`verification.go`(:14-29,100)、`sources.go:174`（`RankingPageURL`）
- `go/internal/sidecar/manual_browser.go`（常量:30-46、`BrowserBackend`:153、`ScopeManager`:165、`HTTPBrowserBackend`:525、`InternalFetchHandler`:425、`ControlHandler`:640+）、`sidecar/novnc.go`（`DesktopHub`:298、`DesktopHandler`:537/546）
- `go/internal/verif/adapter.go:64`（`BrowserAdapter`）、`go/internal/wire/app.go:183-210`（`browserBackend` 构造与 injection）
- `scripts/go_browser_bridge.py`（scope contract gap 记录）、`docker-entrypoint-go.sh`、`Dockerfile.go:18/64-84`、`go/go.mod:3`
- `docs/flaresolverr.md`、`docs/reports/182-discovery-auto-uc.md`、`docs/superpowers/plans/2026-12-13-manual-verification.md`
- 本机探测：2026-12-17 06:44–06:47 UTC，`www.f101w.com` / `www.javlibrary.com` / `javdb.com`（结果见 §5.1；未保存 Cookie/账号数据）

### 8.2 外部资料（2026-12-17 获取）

- GitHub API/README 快照：`refraction-networking/utls`（v1.8.2 2026-01-13；master go 1.27；README parrot caveat）、`lexiforest/curl-impersonate`（2.4.2，Chrome 154/Firefox 160）、`blat-ai/curl-go`（38 profiles，v2.2.3，go 1.25，CGO）、`bogdanfinn/tls-client`（v1.18.1，profiles chrome154 等）、`go-rod/rod`（v0.116.2 2024-07-12）、`go-rod/stealth`（v0.4.9 2023-05-15）、`smegg99/Unrevealed`（README 2026-02-27 Turnstile 自述、tests 仅 sannysoft）、`chromedp/chromedp`（v0.24.8 2026-12-08）、`FlareSolverr`（v3.5.2 2026-09-12；requirements selenium 4.51.0；README 说明 Selenium+UC）、`VeNoMouS/cloudscraper`（3.0.0 2025-06-10；1.2.69 2023）、`undetected-chromedriver`（3.5.5 2024-02；README 数据中心 IP 警告）、`nodriver`（2026-10-26）
- `https://github.com/go-rod/rod/issues/1208`（2025-07-18 报告；2026-02-21 workaround；2026-09-11 附带 Cloudflare `managed_challenge` 对比表与 UA/Sec-CH-UA/navigator.languages 分析）
- Cloudflare 官方文档（`developers.cloudflare.com` 的 `.md` 页面）：Bots → Bot scores（Heuristics/ML/Anomaly/JavaScript detections）、Bots → JA3/JA4 fingerprint、Cloudflare Challenges → Detect a Challenge Page response（`cf-mitigated: challenge`）、JavaScript Detections（每请求、`cf_clearance`/`js_detection.passed`）、Clearance（`cf_clearance` 绑定 visitor/device、Precursor 可撤销/重挑战、Turnstile pre-clearance）、Resolve a Challenge（必须启用 JS 与 cookies）
- ScrapingBee《How to bypass Cloudflare in Golang in 2026》（2026-06-22，摘要明确“Round-tripper libs clear passive checks only; do not pass JS challenge or Turnstile; chromedp/go-rod pass JS challenges but headless detectable without stealth patches”）
- status403《TLS Fingerprinting vs Antibots: Bypasses with tls-client》（2026-12 更新，说明 TLS/H2 指纹与标准 net/http/requests 差异）
- krowdev《TLS Impersonation Libraries: curl_cffi, utls, wreq》（2026-05/06，说明 utls 只覆盖 TLS 层、HTTP/2 指纹另算、TLS impersonation necessary not sufficient）
- `refraction-networking/utls` v1.8.0 Chrome 133 PR #333、v1.8.2 release（修复 Chrome 120 指纹）
- 本机 `curl_cffi 0.17.0` / `requests 2.34.2` / `cloudscraper 1.2.71` 探测（§5.1）

### 8.3 明确未做/未验证

- 未运行 Go 编译/测试（本机 `go` 不存在）；未运行容器内 Chromium/UC 或 noVNC 实测；未在 NAS 上访问真实站点；未验证 Turnstile 交互挑战、FlareSolverr 实际容器、Precursor/JSD 行为；未做依赖许可证最终审查；未修改任何业务代码或提交 main/go。