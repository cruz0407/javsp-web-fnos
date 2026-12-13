# 路线 A：#163 page_problem 密码框误判

- 基线：`2e402c00d051aa55ad59634c71e7719c50959892`（`fix/tests162-integration`）
- 对照：`a394843`（旧树，`browser_manager.py` 已被后续 TLS/desktop 提交扩展）
- 分支：`fix/163-A-pageproblem`（只推候选，不合 main/latest）
- 提交：
  - `77fc8a34` test(browser): reproduce page_problem misreading hidden auth modal
  - `0cda6557` fix(browser): judge login by visible password field, not raw HTML
- 只改本路文件：`javsp_web/browser_manager.py`、`tests/test_page_problem.py`、本报告。

## 复现与根因

目标 URL：`https://javdb.com/rankings/movies?p=daily&t=censored&locale=en`。

抓取真实响应（200，85,368 字符）后：

```text
page_problem(url, html) = 'login'
html 中 .movie-list .item 存在，<h3 class="main-title"> 存在
```

真实页面在 `</footer>` 之后携带未登录的认证弹层：

```html
<div class="modal auth-modal" id="auth-modal">
  ... <form action="/login">
    <input class="input" type="password" name="password" required
           autocomplete="current-password" placeholder="Password" aria-label="Password">
```

页面只引用 `/packs/css/app-1f91bab5.css`，Bulma 的 `.modal{display:none}` 在正常加载时把整个表单隐藏。旧 `page_problem` 对全文做 `<input[^>]+type=password` 正则，不区分声明式隐藏、CSS 隐藏、模板内容或实际布局，因此榜单已渲染仍返回 `login`，`fetch` 每 0.25s 重试，状态永远 `waiting`。

隔离 Chromium 对真实 DOM 的观测（两种实际状态）：

| 状态 | modal 计算样式 | 5 个 password 输入 | 榜单 | 结论 |
|---|---|---|---|---|
| CSS 正常加载 | `display:none` | `getClientRects().length=0`，宽高 0 | 60 items | 不可见、不可编辑，不应等待 |
| CSS 请求失败（无样式） | `display:block`，位于文档流 | 第一个输入 `top=11266px`，窗口高 746px | 60 items | 已滚出实际窗口，内容已完整，不应等待 |

失败证据（修复前新增测试）：

```text
python -m pytest -q tests/test_page_problem.py
27 failed, 7 passed, 7 subtests passed
```

其中覆盖了 `display:none`、`visibility:hidden`、`opacity:0`、零尺寸、`hidden`、`aria-hidden`、`inert`、`<template>`、`<script>`、`<noscript>` 以及真实登录框；最直接的一条是 `test_fetch_accepts_rankings_page_with_hidden_login_form` 以 `人工验证等待超时` 失败。

## 修复

`javsp_web/browser_manager.py`：

- `page_problem(url, html, login_visible=None)`：先按 URL 路径（`/login` 等）、challenge 标题、空页/非 HTTP 判定；有实时探针时只由 `login_visible()` 决定 login；无驱动时回退到静态解析。
- `has_visible_password(driver)`：在真实渲染结果上判定“需要交互的登录框”：
  - 元素可编辑（非 `disabled`/`readonly`），排除 `hidden`/`inert`/`aria-hidden="true"` 祖先；
  - 计算样式 `display`/`visibility`/`opacity`，祖先 `opacity:0`、`content-visibility:hidden`；
  - `getClientRects().length > 0`、布局宽高 > 1px，且与外层实际窗口相交（上下左右都判断）；
  - 递归同源 iframe；iframe 自身不可见则跳过。
- `_PasswordProbe` 静态回退：跳过 `script/style/template/noscript`，跳过声明式隐藏（`hidden`、`inert`、`aria-hidden`、内联 `display:none`、`visibility:hidden|collapse`、`opacity:0`、宽高同时为 0）及隐藏祖先；不再用跨标签正则。
- `fetch` 仅在 driver 提供 `execute_script`（真实 Selenium）时传入实时探针；既有测试夹具 driver 无该方法，保持静态路径，行为不变。

判定仍在 `page_problem` 内完成，challenge 标题和 `/login` 等路径照旧判 `waiting`，验证页不会被绕过；只是不再把隐藏/装饰性密码框当作交互要求。

## 测试

新增 `tests/test_page_problem.py`：

- 静态：12 种声明式隐藏/模板/脚本密码框、可见登录框、大写 `TYPE`、实时探针优先级、探针异常保守等待、challenge、空页、加载骨架、登录路径。
- 隔离 Chromium（本机 Chrome 158，headless，`127.0.0.1` 临时 HTTP 服务）：
  - 关闭的 Bulma 式 `.modal` + 榜单 → 不等待；
  - 打开的 `.modal` / 真实登录框 → `login`；
  - `visibility:hidden`、零尺寸、`aria-hidden`、`template`、隐藏 iframe → 不等待；
  - 可见同源 iframe 内密码框 → `login`；
  - 无 CSS、认证表单落在 2000px 内容之后（实际窗口外）→ 不等待；
  - 桌面 1418x746 与移动模拟 390x844 结论一致。
- `BrowserManager.fetch` 接线：隐藏密码框的榜单返回 200；可见登录框仍等待到超时。

结果（最后一次编辑后）：

```text
python -m pytest -q tests/test_page_problem.py
16 passed, 26 subtests passed in 7.49s

python -m pytest -q tests/test_page_problem.py tests/test_manual_browser.py \
  tests/test_manual_browser_api.py tests/test_entry_tls.py
58 passed, 26 subtests passed in 9.73s
```

修复后对真实抓取 HTML 走本地 Chromium：

```text
items 60
modal display block        # 未加载外部 CSS 的对照状态
first password top 11266   # 窗口高 746
has_visible_password False
page_problem(url, html, probe) = ''
```

## 未验证项

- 未在容器 noVNC/真实人工验证链路里点开登录弹层复测；未跑 Docker/CI。
- 验证期间 javdb 直连在多次请求后开始 TLS 握手失败，最终端到端 `fetch` 未能再次打到线上；线上证据为事先抓取的 HTML 与早前一次 CSS 已加载的实时 DOM 观测。
- 跨域 iframe 的 `contentDocument` 不可读，登录框若只在跨域 iframe 内不会被识别（同源 iframe 已覆盖）。
- 位于首屏之外、需要滚动的真实登录表单会被当作“无需交互”（“实际窗口”语义的取舍）；`/login` 等路径仍直接判 login。
- 静态回退无法解析外部 CSS 类（如 `.modal`），只能处理声明式隐藏；生产路径始终使用实时探针。

## 回退

```bash
git revert --no-edit 0cda6557 77fc8a34   # 先回实现再回测试
# 或直接删除 fix/163-A-pageproblem；未合 main/latest，未部署
```

## 追加：持续转圈 / 交互 / 停滞 / 连接异常（f101w）

- 基线：`843e8f27`（本分支上一提交）
- 实现与回归：`0f1dee5fe8` fix(browser): classify spinner loading, interaction, stall and connection errors
- 只改：`javsp_web/browser_manager.py`、`tests/test_page_problem.py`、本报告。

### 现象与只读证据

目标 URL：`https://www.f101w.com/cn/vl_bestrated.php?mode=1&page=1`。本地 Chrome
`158.0.8127.91` headless，单次 GET，不点击、不输入、不刷新、不读取任何凭据：

| 观测项 | 结果 |
|---|---|
| navigation entries | 始终为 1（无重复导航/刷新） |
| title / body | `Just a moment...` / `Performing security verification` |
| 12 秒内 readyState | 始终 `complete`；正文与资源数在约 3 秒后稳定 |
| challenge 资源 | `chl_page` JS 200、Turnstile `api.js` 200、challenge XHR 200 |
| Turnstile iframe 资源 | `responseStatus=0`（跨域 opaque，不是 HTTP 错误） |
| favicon | 403（与验证无关） |
| 可操作控件 | 无：只有 `type=hidden` 的 turnstile response、Cloudflare/Privacy 两个页脚链接；`window.frames=0` |

这些证据只支持“页面停在转圈且没有可操作控件”这一结论；**没有证据**表明存在资源/网络错误或反复导航，因此不能据此推断网络故障。

### 分类规则

`_PageWatch.observe` 只根据实时 `page_source`、`readyState`、正文/资源变化和可见控件分类：

| 实时观测 | 分类 | 会话状态 / 桌面 |
|---|---|---|
| 页面正常（`page_problem` 为空） | 正常 | 直接返回 200 |
| 登录路径、可见密码框 | 确需交互 | `waiting`，可用远程桌面 |
| challenge + 可见 checkbox/button/select/可交互 captcha iframe | 确需交互 | `waiting`，可用远程桌面 |
| challenge + `readyState` 未完成，或正文/资源仍在变化（12 秒内，硬上限 30 秒） | 自然加载 | `opening`，不弹窗、不自动占用桌面 |
| challenge + 已完成 + 无可见控件 + 连续 12 秒无变化，或持续变化超过 30 秒 | 停滞 | 抛出明确错误并关闭浏览器/释放桌面 |
| 空页面 + 已完成 + 连续 6 秒无内容 | 停滞 | 明确错误并释放桌面 |
| `page_source`/`current_url` 连续 4 秒读取失败 | 连接异常 | 明确错误并释放桌面；短暂失败（人工点击导航）保留原 `waiting` 状态，不打断桌面 |
| `driver.get` 非超时异常 | 连接异常 | 明确错误并释放桌面 |

停滞文案包含实际主机名、“一直停在 Performing security verification / 没有可操作控件”，并提示“可重试或跳过该来源”。所有失败路径都走原有 `finally`：`_close_driver()`、注销会话、释放 operation 与桌面租约，其他来源可继续。

未新增 `refresh`、点击、填表、验证码识别或任何自动解题逻辑；只读取渲染状态与页面 HTML。隐藏 `input`、`aria-hidden`、零尺寸、页脚链接和不可见 iframe 不计为可操作控件；跨域 iframe 只按可见性与 `src/title` 判定，不读取其内容。

### 测试

隔离 Chromium（本机 Chrome headless + `127.0.0.1` 临时服务）：

- 持续转圈：12 秒窗口后报停滞，驱动关闭，`status()` 为空，operation 与桌面锁均可再次获取；
- 转圈→正常：400ms 后替换为榜单，正常返回，不进入等待；
- 转圈→交互：出现可见按钮后状态变为 `waiting` 且 `browser_active=true`，随后页面正常并返回榜单；
- 超时与取消：均关闭驱动、释放桌面；
- 真实 f101w 只读运行：状态时间线只有 `opening`（`browser_active=false`），最终返回上面的停滞文案，operation/桌面锁均已释放；浏览器启动与 `driver.get` 计入总耗时，约 35 秒（等待窗口本身 12 秒）。

```text
python -m pytest -q tests/test_page_problem.py
26 passed, 26 subtests passed in 25.73s

python -m pytest -q tests/test_page_problem.py tests/test_manual_browser.py \
  tests/test_manual_browser_api.py tests/test_entry_tls.py \
  tests/test_flaresolverr.py tests/test_discovery_verification.py
99 passed, 38 subtests passed in 30.61s
```

### 未验证 / 取舍

- 未在容器 noVNC/有头 Chromium 中人工点开或操作真实 Turnstile；本地证据只有 headless。真实站点也从未出现可操作控件。
- 未验证跨域 captcha iframe 内部是否真的可操作；当前只把可见的 challenge/captcha/turnstile iframe 计为交互入口。
- 前端未改：自然加载期间沿用既有 `opening` 状态（界面显示“正在打开浏览器”，不会出现 `waiting` 弹窗或桌面）；如需“正在加载验证页”文案，由 163-C 或后续前端提交处理。
- 未端到端跑任务级“重试/跳过”按钮；发现页 `failed` 后已有“重新验证”，跳过即取消该会话/该来源继续，行为未改。
- 30 秒硬上限从首次识别 challenge 开始计，不含浏览器启动和 `driver.get`；最小 30 秒人工超时的任务可能先收到“等待超时”，而非停滞文案。

### 回退（本次追加）

```bash
git revert --no-edit 0f1dee5fe8
```