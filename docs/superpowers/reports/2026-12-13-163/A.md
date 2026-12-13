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