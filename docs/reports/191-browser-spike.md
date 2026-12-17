# 191·P3a 浏览器 Spike：rod vs chromedp 真实过 CF 对照

- 性质：独立 spike 报告 + 最小 Driver 两实现；**不接业务、不改 wire/main/go/go-full、不改 go/go.mod**。仅新增 `go/internal/browserspike/`（独立嵌套 module）与本报告。
- 分支：`cruz0407/191-p3a`（基于 `origin/go-full@23c05ab4`；未合 `main`/`go`/`go-full`）。
- 日期：2026-12-17（Windows 本地实测，UTC+8 15:10–15:53）。
- 依据：`docs/reports/191-study-antibot.md` §5/§7 Phase 1、`docs/reports/191-full-go-plan.md` §3。
- 交付：`go/internal/browserspike/`（`Driver` 接口 + rod/chromedp 实现 + 移植 STEALTH_JS + 真站点 runner + Python UC A/B 基线脚本 + 原始 JSON 证据）。

---

## 0. 结论摘要（TL;DR）

1. **本机同出口（Windows + Chrome 158 headed + 出口 `169.128.55.206` / HKG / loc=TW）实测：rod 与 chromedp 都 3/3 通过 f101w 与 javlibrary 挑战，javdb 对照 3/3 正常。** 全部 18 轮 Go 测试：12/12 CF 挑战通过 + 6/6 javdb 正常，未出现超时；f101w/javlibrary 从启动到解析成功约 **11.3–12.9s**（本轮出口未复现“~2min 自动过”，实际约 12s）。
2. **rod 可以继续作为默认候选，但必须强制清理 rod launcher 默认 flag**：实测 rod 默认带的 `--disable-site-isolation-trials` 会让 f101w 稳定 0/3（仍拿到 `cf_clearance` 但页面卡在挑战/`请稍候…`）；删除该 flag 后立刻 3/3，耗时与 chromedp 持平。另建议同时删除 `enable-automation`、`no-startup-window`，并保持真实 `site-per-process`。
3. **UA/hints/locale/stealth 的正确配置是生死线**：两驱动使用 `NoDefaultDevice`（rod）+ 自研 `STEALTH_JS`（移植 `javsp_web/browser_stealth.py`，非 go-rod/stealth 的 en-US 脚本）+ 从实时 `navigator.userAgentData.getHighEntropyValues()` 读取后写入 `Emulation.setUserAgentOverride(..., userAgentMetadata)` + `AcceptLanguage=zh-CN,zh`（让 Chrome 归一化为 `zh-CN,zh;q=0.9`）。页面指纹：UA Chrome/158、platform Win32、languages `["zh-CN","zh"]`、Sec-CH-UA 三项 brands 与 fullVersionList 一致、platform=Windows/arch=x86/bitness=64、plugins=5、mimeTypes=2、chrome.runtime=true、webdriver=undefined；同源 `fetch(location.href)` 复核返回 200 且非挑战页，并记录 `cf-ray`/`cf-clearance` 长度（只记长度/布尔，不记值）。
4. **Python UC 现状 A/B 发现一个真实缺陷**：本机原样跑生产 `BrowserManager` 驱动栈（Selenium + UC 补丁 chromedriver + `browser_stealth.py`）：
   - f101w **3/3**（avg 12.0s）、javdb **3/3**（avg 2.3s）、**javlibrary 0/3**（每轮 120s 超时仍 403 `cf-mitigated: challenge`；单轮放到 200s 仍失败）。
   - 原因隔离：`browser_stealth.install()` 的 `Network.setUserAgentOverride` **没有带 `userAgentMetadata`**，导致页面 `navigator.userAgentData` 的 brands/fullVersionList/platform 全空。脚本内只在内存里补上 `userAgentMetadata`（+ Windows 一致的 UA/platform）后，**f101w/javlibrary/javdb 全部 3/3**（javlibrary 12.6s、f101w 13.9s 含冷启动、javdb 1.9s）。这不是“出口不可过”，也不是 Selenium/chromedriver 必然过不了，而是实现层字段缺失。
   - 因此 Go 两实现（带正确 metadata）在 javlibrary 上**优于当前 Python UC 原样实现**，且与“Python + 修复 metadata 后”的最佳对照持平。
5. **rod vs chromedp 推荐**：
   - **默认继续选 rod**（`go 1.21` 兼容仓库 `go 1.22`，无 chromedriver，依赖小、API 简单，实测总耗时/通过率与 chromedp 持平，Close 后 0 残留、无额外日志噪声）。**前提是把 `sanitizeRodFlags` 作为 `internal/browser` 的硬约束**（见 §3 清单），并用单测/真实站点验收锁住。
   - **chromedp 保留为可切换备选**：同样 3/3，但当前兼容 `go 1.22` 只能锁 `v0.11.0`（2024 年；`v0.11.1+` 要 Go 1.23，`v0.24.8` 要 Go 1.25），且每轮启动配置更慢、挑战帧期间默认打印 `ERROR: unhandled page event *page.EventFrameSubtreeWillBeDetached` 噪声，javdb 一轮有 2 个瞬时残留进程（2s 内自行退出）。若后续决定升 Go，可升级到最新 chromedp 再评估是否换默认。
6. **二阶指纹局限仍在**：本次只覆盖 Windows 本地 headed + 单出口，不能外推 NAS/容器出口；`'webdriver' in navigator` 仍为 true（与现有 Python STEALTH_JS 同源），WebGL/plugins 是 JS 伪造值，worker/service worker/CDP 调试面未覆盖，`cf_clearance` 设备/IP 绑定且会被 Precursor/JSD 重评估；Turnstile 交互、Xvfb/noVNC、POSIX 僵尸回收留给 P3b。
7. **可选 HTTP TLS spike 默认未做**：不引 uTLS/tls-client/curl-go，不动 Go 工具链。依据 R2 §5.1（`requests`/`cloudscraper 1.2.71`/`curl_cffi chrome/chrome131/safari` 对 f101w/javlibrary 全 403 challenge）与本轮 stdlib preflight 复验（403 `cf-mitigated: challenge`），结论不变：**被动 TLS/H2 层解决不了当前主动挑战，不阻塞浏览器层**。

---

## 1. 环境、出口与测试协议

### 1.1 本机环境

| 项 | 值 |
|---|---|
| OS | Windows 10/11 x64（Orca worktree，交互会话可 headed） |
| Go | `go1.22.12 windows/amd64`（仓库既有工具链） |
| Chrome | `C:\Program Files\Google\Chrome\Application\chrome.exe` **158.0.8127.91** |
| 驱动 | `github.com/go-rod/rod v0.116.2`（MIT，go 1.21）；`github.com/chromedp/chromedp v0.11.0`（MIT，go 1.16；最新 v0.24.8 要 go 1.25） |
| Python 基线 | Python 3.12.10、selenium 4.54.0、undetected-chromedriver 3.5.5、cached chromedriver 158.0.8127.107（UC Patcher 补丁副本） |
| 出口 | Cloudflare trace：`ip=169.128.55.206`, `colo=HKG`, `loc=TW`, `http=http/2`, `tls=TLSv1.3`（测试前后一致） |
| 网络 | 有外网；HTTP preflight 对 f101w/javlibrary 为 403 challenge，对 javdb 200（见 §2） |

### 1.2 测试目标与成功判定

- 主目标：`https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1`
- 次目标：`https://www.javlibrary.com/cn/vl_bestrated.php?&mode=1&page=1`
- 对照：`https://javdb.com/rankings/movies?p=daily&t=censored&locale=en`
- **成功判定不依赖 driver 自报**：抓取当前页面 HTML，必须同时满足
  1. 不匹配 `discovery/challenge.go` 同款 `CHALLENGE_MARKERS`（无 `Just a moment`/`请稍候`/`_cf_chl_opt`/`cf-chl-*`）；
  2. 结构解析标记达到生产解析器门槛：javlibrary/f101w = `.video` 卡片 ≥5 且 `class="id"` ≥5；javdb = `.main-title` ≥1 且 `.video-title` ≥5；
  3. 页面内同源 `fetch(location.href, {credentials:'include', cache:'no-store'})` 返回 200、`cf-mitigated` 为空、响应非挑战页，并记录响应 `cf-ray`；
  4. 记录 `cf_clearance`/`__cf_bm`/`cf_chl_2`/`__cfuvid` 的 name/domain/secure/httpOnly/expires 与 **value 长度**（不落盘、不打印值）。
- 流程：每臂每站 3 轮，每轮**全新临时 user-data-dir**；同一 site/round 内两驱动交替顺序（奇数轮 rod 先、偶数轮 chromedp 先）；每轮前/后台记录 `cf-ray` 与出口；每轮预算 120s（Python 原样基线 120s，另加单轮 200s 复核）；目标截图不落盘、不登录、不提交表单、不自动点击 Turnstile。
- 资源统计：Windows 上以 profile dir 为根，用 `Win32_Process` 找命令行含 `--user-data-dir=<profile>` 的主进程并沿 `ParentProcessId` 收全所有 Chrome 子进程（renderer/gpu/network/utility/crashpad），汇总 WorkingSet 为进程树总 RSS（非 PSS，含共享内存重复计数，仅作量级对照）；关闭后等 2s 统计残留/已观察 PID 是否仍存活（Linux `procscan_linux.go` 已实现 `/proc/<pid>/stat` 的 `Z` 僵尸检测与进程树，本机 Windows 无 POSIX 僵尸态）。

### 1.3 如何复现

```sh
# Go 两驱动 3 轮对照（本报告 go-3rounds.json）
cd go/internal/browserspike
/c/Users/CRUZ/go-sdk/go/bin/go.exe run ./cmd/spike \
  -sites f101w,javlibrary,javdb -drivers rod,chromedp -rounds 3 -timeout 120s \
  -out results/go-3rounds.json

# Python UC 当前生产路径（本报告 python-3rounds.json）
python python_baseline.py --sites f101w,javlibrary,javdb --rounds 3 --timeout 120 \
  --out results/python-3rounds.json

# Python 对照修复 metadata 的隔离变体（只在脚本进程内改内存，不改业务代码）
python python_baseline.py --sites f101w,javlibrary,javdb --rounds 3 --timeout 90 \
  --coherent-windows --python-metadata --out results/python-coherent-meta-3rounds.json
```

> `--coherent-windows` 仅把 `browser_stealth.py` 硬编码的 Linux UA/platform/WebGL 串替换成 Windows 宿主一致值；`--python-metadata` 仅把生产遗漏的 `userAgentMetadata` 补进 CDP 命令。两者都不修改仓库业务代码。

---

## 2. 出口/挑战类型证据（同出口基线）

`results/go-3rounds.json` 的 `preflights`（Go stdlib HTTP GET，固定 Chrome UA/zh-CN，不跟随重定向、不保存 Cookie）：

| 目标 | HTTP | `server` | `cf-mitigated` | `cf-ray`（同轮） | 标题 | 字节 | 耗时 | 判定 |
|---|---:|---|---|---|---|---:|---:|---|
| f101w | 403 | cloudflare | `challenge` | `a6b430ceeeba0507-HKG` | `Just a moment...` | 5334 | 472ms | 主动挑战 |
| javlibrary | 403 | cloudflare | `challenge` | `a6b430d2ab65dd32-HKG` | `Just a moment...` | 5267 | 557ms | 主动挑战 |
| javdb | 200 | cloudflare | 无 | `a6b430d63fd08e07-HKG` | `Daily censored movies ranking…` | 99439 | 645ms | 正常 |

- 三条 preflight 与全部 18 轮 Go 测试的 `cf-ray` 后缀均为 `-HKG`，出口 IP/colo 前后一致；Go 通过轮次的同源 fetch `cf-ray` 见 §3 明细。
- **一例边缘波动**：调试期一次 javlibrary 的 chromedp smoke 拿到 `...-LAX` 并 90s 超时，随后正式 3 轮全部回 `-HKG` 并 3/3。说明**每轮记录 `cf-ray`/出口**是区分“出口/边缘差异”与“实现缺陷”的必要字段（正式数据无 LAX 样本）。
- 该出口上 Python `requests`/stdlib 与 R2 的 `cloudflare` 判定一致：**f101w/javlibrary 是必须执行 JS 的 `non-interactive` managed challenge，不是纯 TLS 拦截**；javdb 正常 200 证明本机网络/出口可用。

---

## 3. Go spike 结果（rod vs chromedp，同出口各 3 轮）

原始数据：`go/internal/browserspike/results/go-3rounds.json`（88KB，含每轮 UA/hints/指纹/launch args/cf-ray/cookie 摘要/内存/PID 明细）。

### 3.1 通过率、耗时、资源汇总

| 站点 | 驱动 | 通过 | 每轮总耗时（ms） | 平均总耗时 | 平均 Start（启动+配置+导航返回） | 平均内存 MB（进程树 RSS） | 平均进程数 | 残留/僵尸 |
|---|---|---|---:|---:|---:|---:|---:|---|
| f101w | rod | **3/3** | 11655 / 12851 / 11416 | 11.97s | 1.35s | 1228.6（max 1256.0） | 13.3 | 0 / 0 |
| f101w | chromedp | **3/3** | 11602 / 11948 / 11641 | 11.73s | 5.25s | 1161.9（max 1165.6） | 13.0 | 0 / 0 |
| javlibrary | rod | **3/3** | 11606 / 11331 / 12148 | 11.70s | 1.38s | 1208.1（max 1217.5） | 12.0 | 0 / 0 |
| javlibrary | chromedp | **3/3** | 12062 / 12022 / 11974 | 12.02s | 5.05s | 1216.8（max 1240.5） | 14.3 | 0 / 0 |
| javdb（对照） | rod | **3/3** | 1368 / 1306 / 1298 | 1.32s | 1.27s | 677.2（max 683.0） | 10.0 | 0 / 0 |
| javdb（对照） | chromedp | **3/3** | 2811 / 3057 / 2560 | 2.81s | 2.79s | 684.5（max 686.7） | 11.0 | 2* / 0 |

\* chromedp `javdb` #1 在 Close 后 2s 快照时仍有 2 个已观察子进程存活，随后在清理前自行退出（`leftover_killed=0`），非僵尸；其余 17 轮快照残留 0。所有轮次 `leftover_zombies=0`。Windows 无 POSIX 僵尸态；Linux 僵尸检测留 P3b/CI 验证。

### 3.2 每轮 cf-ray / 挑战通过证据

| 站点 | 驱动 | cf-ray（同源 fetch 200，HKG） | `cf_clearance` 长度 | 解析计数 |
|---|---|---|---:|---|
| f101w | rod | `a6b4312aeb27e2e3-HKG` / `a6b432845a6909cc-HKG` / `a6b432f25d75d76d-HKG` | 1183 | video_cards=20, class_id=20 |
| f101w | chromedp | `a6b4319ba9a98b89-HKG` / `a6b4320ccfde848a-HKG` / `a6b43362e9aff9ad-HKG` | 1183 | video_cards=20, class_id=20 |
| javlibrary | rod | `a6b433d42bca02c2-HKG` / `a6b43527cae78b42-HKG` / `a6b4359b6d88383f-HKG` | 968 | video_cards=20, class_id=20 |
| javlibrary | chromedp | `a6b434465f2c85e0-HKG` / `a6b434ba888920dd-HKG` / `a6b43610f894854e-HKG` | 968 | video_cards=20, class_id=20 |
| javdb | rod | `a6b43640f8348576-HKG` / `a6b436e839e80ed0-HKG` / `a6b4371529078559-HKG` | 未取到* | main_title/video_title 达标 |
| javdb | chromedp | `a6b4367cdeba3947-HKG` / `a6b436b96b5184ca-HKG` / `a6b437498bb61faf-HKG` | 1108 | main_title/video_title 达标 |

\* rod 的 `page.Cookies(nil)` 在该 control 站点返回空集，同源 fetch 与 `cf-ray` 证明会话正常；说明两驱动的 `Cookie()` 语义需在正式 Driver 归一化（chromedp `Network.getCookies` 返回全量，rod 按当前页/URL 过滤）。javdb 正常页是否签发 `cf_clearance` 因 Chromium 版本/时序而异，不作为成功指标。

### 3.3 实际落地指纹（两驱动同站完全一致）

每轮在页面 ready 后由页面内 JS 采集（`Fingerprint` 字段），关键值：

```json
{
  "userAgent": "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/158.0.0.0 Safari/537.36",
  "platform": "Win32",
  "languages": ["zh-CN", "zh"],
  "language": "zh-CN",
  "webdriver": "undefined",
  "webdriverIn": true,
  "plugins": 5,
  "mimeTypes": 2,
  "hardwareConcurrency": 8,
  "deviceMemory": 8,
  "chromeRuntime": true,
  "userAgentData": {
    "brands": [
      {"brand":"Not.A/Brand","version":"24"},
      {"brand":"Chromium","version":"158"},
      {"brand":"Google Chrome","version":"158"}
    ],
    "fullVersionList": [
      {"brand":"Not.A/Brand","version":"24.0.0.0"},
      {"brand":"Chromium","version":"158.0.8127.91"},
      {"brand":"Google Chrome","version":"158.0.8127.91"}
    ],
    "platform": "Windows",
    "platformVersion": "10.0.0",
    "architecture": "x86",
    "bitness": "64",
    "mobile": false,
    "model": "",
    "wow64": false
  },
  "webgl": {
    "vendor": "Google Inc. (Intel)",
    "renderer": "ANGLE (Intel, Intel(R) UHD Graphics 630 Direct3D11 vs_5_0 ps_5_0, D3D11)"
  },
  "screen": {"width": 2560, "height": 1440},
  "inner": {"width": 1426, "height": 806}
}
```

- chromedp 的 `inner.height` 为 750（窗口装饰/Chromium 模式差异，`--window-size=1440,900` 相同），不影响通过。
- 额外用请求头回显（httpbingo.org/headers，诊断用，未入最终证据）逐项比对 rod/chromedp：`User-Agent`、`Sec-Ch-Ua`、`Sec-Ch-Ua-Mobile`、`Sec-Ch-Ua-Platform`、`Accept-Language`、`Accept`、`Sec-Fetch-*` **完全一致**。实测两个坑：
  1. 同时传 CLI `--accept-lang` + CDP `acceptLanguage` 或给 `acceptLanguage` 自带 `;q=0.9` 时，Chrome 158 会发 `zh-CN,zh;q=0.9;q=0.9`；正确做法是只传 `acceptLanguage=zh-CN,zh`（由 Chrome 归一化为 `zh-CN,zh;q=0.9`）。
  2. rod 的 `--disable-site-isolation-trials` 不改 HTTP 头、不改 JS 指纹，却让 f101w 稳定 0/3（三次失败仍签发 `cf_clearance` 但停留在挑战页/`请稍候…`；同源 fetch 403 challenge）；删除后 3/3。这再次说明二阶/启动参数层的实现细节可以决定结果，不能只看 `navigator.*`。

### 3.4 关键修复：rod 默认 flags 的坑

| 阶段 | rod 配置 | f101w 结果 |
|---|---|---:|
| 初版（rod 默认 `--disable-site-isolation-trials` 未删） | `NoDefaultDevice` + `Network.setUserAgentOverride` + metadata + STEALTH_JS | 0/1（60–90s 超时） |
| 改用 `Emulation.setUserAgentOverride`，flag 仍在 | 同上 | 0/1（60s 超时） |
| 删除 `disable-site-isolation-trials` + `no-startup-window` | 同上 Emulation | **1/1（12.2s）** |
| 重新加回 `no-startup-window`，仍删 `disable-site-isolation-trials` | 同上 | **1/1（12.1s）** → 确认元凶是 **`disable-site-isolation-trials`** |
| 最终（删除 `enable-automation`/`disable-site-isolation-trials`/`no-startup-window`，保留 `site-per-process`） | Emulation + metadata | **3/3（avg 11.97s）** |

---

## 4. Python UC 同出口 A/B 对照

原始数据：
- `results/python-3rounds.json`：生产 `browser_manager.create_driver()` + `browser_stealth.py` 原样（Selenium + UC 补丁 chromedriver + headed Chrome）。
- `results/python-coherent-meta-3rounds.json`：同一生产驱动栈，仅在脚本进程内把硬编码 Linux UA/platform 改为 Windows 宿主一致，并给 CDP `Network.setUserAgentOverride` 补上 `userAgentMetadata`（不改仓库文件）。
- `results/python-coherent-javlibrary-3rounds.json` / `python-coherent-javlibrary-200s.json`：未补 metadata 的 javlibrary 复核（0/3；200s 单轮仍失败）。

| 基线臂 | 站点 | 通过 | 平均总耗时 | 平均内存 MB | 指纹关键差异 |
|---|---|---:|---:|---:|---|
| Python 原样（生产路径） | f101w | **3/3** | 12.02s | 1173.8 | UA=`X11; Linux x86_64`（Windows 宿主上），`userAgentData.brands=[]`（空 metadata） |
| Python 原样 | javlibrary | **0/3** | 120.5s（全部 120s 超时） | 1587.9 | 同上；同源 fetch 403 `cf-mitigated: challenge`，无 `cf_clearance` |
| Python 原样 | javdb | **3/3** | 2.32s | 555.8 | 同上 |
| Python + coherent UA/platform（无 metadata） | javlibrary | **0/3** | 90.5s ×3 | — | UA/platform 已改 Win32/Windows，但 `userAgentData` 仍空 |
| Python + coherent + `userAgentMetadata` | f101w | **3/3** | 13.94s（首轮冷 18.08s，其余 11.5/12.2s） | 1178.9 | brands/fullVersionList/platform 完整，与 Go 一致 |
| 同上 | javlibrary | **3/3** | 12.58s（13.3/12.6/11.8s） | 1195.0 | 恢复通过；瞬时残留 1 个（#1） |
| 同上 | javdb | **3/3** | 1.90s | 571.2 | 正常 |

**A/B 解读**
1. **不是出口问题**：同一时段/同一出口/同一 Chrome 二进制，Go rod、Go chromedp、Python 原样 f101w、Python+metadata 全都能过 f101w；javlibrary 只有 Python 原样（缺 metadata）过不了，说明是**实现缺陷**。
2. **根因定位到 `browser_stealth.install()` 漏传 `userAgentMetadata`**：`Network.setUserAgentOverride` 只传 userAgent/acceptLanguage/platform 时，Chrome 158 的 `navigator.userAgentData` 返回空 brands/fullVersionList/platform（HTTP 侧也无法给出正常 client hints 一致性），javlibrary 挑战因此不通过；补上 metadata 后 3/3。f101w 对空 hints 较宽容，javlibrary 更严格。
3. **当前 Python 代码还有一个硬编码**：`browser_stealth._PLATFORM = 'Linux x86_64'` 与 `STEALTH_JS` 的 Linux platform/WebGL 写死；容器内正确，但在非 Linux 宿主/不同镜像上会与真实 UA/client hints 冲突。Go 的 `PlatformProfile` 应按运行时/容器 OS 生成一致值。
4. **结论**：Go 浏览器层至少达到 Python 现状 parity；在 metadata 正确性上优于现有 Python 路径。若后续仍保留 Python 回退，建议单独修 `browser_stealth.install` 补 `userAgentMetadata`（P3b/独立小 PR，不在本 spike 改业务）。

---

## 5. UA / Client Hints / Stealth 配置清单（P3b `internal/browser` 必须照抄）

### 5.1 启动与驱动层

| 项 | rod（默认） | chromedp（备选） |
|---|---|---|
| 二进制 | 系统 Chrome/Chromium（`launcher.Bin(path)`），禁止自动下载 | `chromedp.ExecPath(path)` |
| 模式 | **headed**（`Headless(false)`，无 `--headless`） | `Flag("headless", false)` |
| 设备 | **`NoDefaultDevice()`**，禁止 rod 默认 device 的 Chrome/114 UA | 初始 target，不设 device 覆盖 |
| 必须移除 | `--enable-automation`、`--disable-site-isolation-trials`、`--no-startup-window` | `--enable-automation=false`、`--disable-features=site-per-process`、`--headless=false` |
| 保留/设置 | `--disable-features=TranslateUI`、`--disable-blink-features=AutomationControlled`、`--lang=zh-CN`、`--window-size=1440,900`、`--no-first-run`、`--no-default-browser-check`、`--user-data-dir=<fresh temp>`、`--remote-debugging-port=0` | 同左（实际 argv 由 ExecAllocator 生成，`FormatChromedpArgs` 仅做展示） |
| UA/头覆盖 | `proto.EmulationSetUserAgentOverride`（与 chromedp 同域；`Network.setUserAgentOverride` 在 flag 修好后也可，但统一用 Emulation） | `emulation.SetUserAgentOverride(...).WithAcceptLanguage/WithPlatform/WithUserAgentMetadata(...)` |
| 脚本注入 | `Page.addScriptToEvaluateOnNewDocument` 在**首次导航前**，需 `NoDefaultDevice` 后才设 UA | `page.AddScriptToEvaluateOnNewDocument` 在 Navigate 前同 Run 内执行 |
| 代理 | `--proxy-server=<proxy>`（沿用现有无认证 http/socks 校验） | 同左 |
| 关闭 | CDP `Browser.close`（rod `browser.Close`；本机 0 残留）；P3b 仍需 Linux `Setpgid/Pdeathsig`+subreaper/wait4 + 删 profile | 取消 allocator/target context；等待 Chrome 退出并清理；本机一轮瞬时 2 进程，需显式等待/超时 kill 进程树 |
| 版本兼容 | rod v0.116.2（go 1.21，兼容仓库 go 1.22） | 当前锁 v0.11.0（go 1.16）；`v0.11.1+` 需 go 1.23，`v0.24.8` 需 go 1.25；不升 Go 就不能用新版 |

### 5.2 UA / Client Hints / Locale（一致性契约）

1. 启动前/首次导航前读取**实时** `navigator.userAgentData.getHighEntropyValues(['brands','fullVersionList','platform','platformVersion','architecture','model','mobile','bitness','wow64'])`；若当前页非安全上下文（如 Selenium 的 `data:,`）取不到，则按已探测 Chrome 版本 + 平台 profile 合成（brands 用 GREASE `Not.A/Brand` 24 + Chromium/Google Chrome 同 major；fullVersionList 用完整版本；Windows: platform=Windows、platformVersion=10.0.0、arch=x86、bitness=64；Linux 同理 profile）。
2. UA 前缀按平台 profile：Windows `Mozilla/5.0 (Windows NT 10.0; Win64; x64) ... Chrome/<major>.0.0.0 Safari/537.36`；Linux `Mozilla/5.0 (X11; Linux x86_64) ...`。**禁止**像 rod 默认/`go-rod/stealth` 那样写死 Chrome/114 或 en-US。
3. `Emulation.setUserAgentOverride`：`userAgent`（reduced UA）、`acceptLanguage='zh-CN,zh'`（不要带 `;q=0.9`，不要同时传 CLI `--accept-lang`，否则出现重复 `;q=0.9;q=0.9`）、`platform`（`Win32` 或 `Linux x86_64`）、`userAgentMetadata`（必须完整传递）。
4. `Page.addScriptToEvaluateOnNewDocument(STEALTH_JS)`：直接移植 `javsp_web/browser_stealth.py` 的 `STEALTH_JS`，仅把平台常量（`navigator.platform`、WebGL vendor/renderer）按 `PlatformProfile` 替换，保持 zh-CN languages；**不引 `go-rod/stealth`**。
5. 页面运行时核对：UA/Sec-CH-UA/`navigator.platform`/`navigator.languages`/`window.chrome.runtime`/plugins/mimeTypes/WebGL/webdriver 全一致；`Sec-Ch-Ua` 头与 `navigator.userAgentData` 一致；导航后同源 fetch 复核 200 非挑战页。

### 5.3 Cookie/验证语义

- 注入：首次导航前 CDP `Network.setCookie`；过滤 `_cfuvid`/`__cf_chl*`；`cf_clearance`/`__cf_bm` 仅 CookieCloud 元数据 + `JAVSP_CF_COOKIE_PASSTHROUGH` 开启时透传；域只绑定请求 host/父域；不导出浏览器 Cookie 回灌 HTTP；跨 host 重定向拒绝；只记录 clearance 存在/长度，不落盘值。本次 spike 未接 CookieCloud，只做同会话内验证与只读摘要。

---

## 6. 二阶指纹局限与未验证项

1. **样本与出口**：仅 Windows 本地宿主、单一出口（`169.128.55.206`, HKG）/单一 Chrome 158.0.8127.91；不能直接外推 NAS 家宽/数据中心出口或 Debian 容器 Chromium 版本；P3b 需在目标镜像 + NAS 出口按 §5.2 协议复测。
2. **JS 补丁本地性**：`'webdriver' in navigator` 两种驱动均为 true；WebGL/plugins/mimeTypes/hardwareConcurrency/devices 是固定伪造值，与真实 GPU/Canvas/Audio/字体/timing 可能自相矛盾；dedicated worker/service worker/跨域 iframe 未覆盖；CDP `Runtime.enable`/console 调试对象等自动化面未处理。
3. **UI 差异**：`inner.height` rod 806 vs chromedp 750；`window-size` 相同但窗口装饰/渲染路径略有差异，非决定性；一例 javlibrary smoke 命中 LAX 边缘超时，说明网络边缘选择也会影响单轮结果，正式 3 轮均 HKG。
4. **Python 基线**：本机 `browser_stealth` 的 Linux UA + 空 `userAgentData` 是现状缺陷；容器内是否同样触发 javlibrary 失败取决于镜像 Chromium 版本/出口，需 P3b 容器实测；本报告只证明“补 metadata 后与 Go 一致通过”。
5. **未覆盖**：Turnstile 交互/点击（本任务不自动点击）、人工 noVNC 接管、跨进程桌面租约、Xvfb（本机直接 headed，容器 P3b）、Linux subreaper/僵尸压力测试、48h 泄漏；`cf_clearance` 值未保存，Precursor/JSD 持续重评估未观测。
6. **依赖/工具链**：chromedp 新版本要 Go 1.23/1.25；rod 低维护（v0.116.2 / 2024-07）；Go 1.22 下两者都是 2024 年版本，需锁定 Chrome/Chromium 大版本并定期做真实站点冒烟，不能宣称“过所有 CF 挑战”。
7. **内存口径**：RSS 求和含共享页重复计数，单浏览器 CF 挑战约 1.15–1.25GB（javdb ~0.68GB）显著高于空闲页面；P3b 容器需按 PSS/容器 cgroup 口径复测并与 Python UC 同量级确认。

---

## 7. 可选 HTTP TLS spike 结论（默认不做）

- 按任务要求**未执行** Go 侧 uTLS/tls-client/curl-go spike，**未升级 Go 工具链、未改 `go/go.mod`**（仍 `go 1.22`）。
- 依据：R2 §5.1 同出口实测 `requests`、`cloudscraper 1.2.71`、`curl_cffi 0.17.0`（chrome/chrome131/safari，与 curl-go 同属 libcurl-impersonate 家族）对 f101w/javlibrary 全部 403 `cf-mitigated: challenge`；本轮 stdlib preflight 复验同样 403 challenge。TLS/H2 被动指纹无法执行挑战 JS，不解决当前阻塞；若未来有被动拦截站点再单独立项评估（Go ≥1.24/1.25/1.27 前置决策）。

---

## 8. 推荐与回退建议

1. **P3b `internal/browser` 默认 Driver = rod**，把本报告 §5 的 `sanitizeRodFlags`、`NoDefaultDevice`、`Emulation.setUserAgentOverride`（含 metadata）、`acceptLanguage=zh-CN,zh`、移植 STEALTH_JS、headed 作为强制契约；新增单测断言启动参数不含 `enable-automation`/`disable-site-isolation-trials`，并断言页面指纹与原生 Chrome 版本一致。**不要把 rod launcher 默认 flags 原样用于生产**。
2. **保留 chromedp 作为 `Driver` 备选实现**，通过 `JAVSP_BROWSER_DRIVER=rod|chromedp` 切换（默认 rod）；若后续升 Go 到 1.23/1.25，可升级 chromedp 到新版重新 A/B；如果 rod 未来破版或需新 CDP 能力再评估换默认。
3. **业务接入前保持默认安全**：`JAVSP_BROWSER_ENGINE=python` 仍默认，本 spike 分支不合 `main`/`go`/`go-full`；FlareSolverr + Python UC + noVNC + `go_browser_bridge.py` 保留为回退；任何失败可一键退回 Python 引擎。
4. **Python 回退路径的独立修复建议**（不在本 spike 实施）：给 `browser_stealth.install` 的 `Network.setUserAgentOverride` 补 `userAgentMetadata`（按版本/平台生成），并把 `_PLATFORM`/STEALTH_JS 的平台常量改为按容器/宿主生成；否则同一容器外/Chrome 158 环境下 javlibrary 可能继续 0/3。
5. **P3b 必做验证**：Linux 容器 + Xvfb/X11 + noVNC（headed `DISPLAY=:99`）下用同一 runner 复测三站；加入 Linux 僵尸/孤儿回收测试（`procscan_linux.go` 已具备 Z 状态与进程树检测）；记录容器出口 IP/`cf-ray` 与 NAS 同出口 A/B；补一次 48h/空闲 60s 清理与单桌面租约验证。
6. **回退开关**：`JAVSP_BROWSER_ENGINE=python` 一键回退；本 spike 不改变任何配置默认值、前端、noVNC、DB、wire/main。

---

## 9. 证据文件清单

| 文件 | 内容 |
|---|---|
| `go/internal/browserspike/driver.go` | `Driver` 接口（Start/HTML/URL/Eval/Cookie/Close + Name/LaunchArgs）与工厂 |
| `go/internal/browserspike/rod.go` | rod v0.116.2 实现、flag 清理、NoDefaultDevice、Emulation UA/metadata、STEALTH_JS 注入 |
| `go/internal/browserspike/chromedp.go` | chromedp v0.11.0 实现、flag 清理、UA/metadata、async Eval awaitPromise、Close |
| `go/internal/browserspike/stealth.go` | 移植 `browser_stealth.py::STEALTH_JS`（按平台 profile 替换）、实时 `getHighEntropyValues` 指纹、同源 fetch 复核 |
| `go/internal/browserspike/platform.go` / `challenge.go` / `procscan*.go` | 平台 profile/Chrome 版本与二进制探测、挑战/结构解析判定、进程树/残留/僵尸检测 |
| `go/internal/browserspike/cmd/spike/main.go` | 真站点 3 轮 runner（出口/预检/cf-ray/内存/残留/指纹 JSON） |
| `go/internal/browserspike/python_baseline.py` | Python 生产 UC 驱动栈 A/B 基线（可选仅内存 coherent/metadata 隔离变体） |
| `go/internal/browserspike/results/go-3rounds.json` | Go rod+chromedp 3 轮原始证据 |
| `go/internal/browserspike/results/python-3rounds.json` | Python 原样 3 轮原始证据（javlibrary 0/3） |
| `go/internal/browserspike/results/python-coherent-meta-3rounds.json` | Python 补 metadata 隔离变体 3 轮证据（3/3） |
| `go/internal/browserspike/results/python-coherent-javlibrary-*.json` | Python 未补 metadata 的 javlibrary 复核（0/3、200s 仍失败） |
