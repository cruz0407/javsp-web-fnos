# 171-R：现场返工排查修复（opening 阶段 viewer 可见与失败原因分流）

- 基线：`a48a10c5dbe26a2fcf6ee54ab676420b2067c216`（`origin/main`）
- 分支：`cruz0407/171-R`；未改 main，未部署 NAS，未推 latest
- 范围：现场只读核对、脱敏时间线复核、隔离复现、最小修复与真实 Chromium/noVNC 隔离验证

## 一、现场只读核对

NAS 只读检查（`trim-cli docker container ls/inspect/image inspect/compose ls`，未写容器、未 exec、未重启）：

| 项 | 观测值 |
| --- | --- |
| 运行容器 | `javsp-web-fnos`，running |
| 镜像 tag | `ghcr.io/cruz0407/javsp-web-fnos:sha-a48a10c` |
| 镜像 digest | `sha256:416605915869ea71f1068f1395cd0c0a0aada899c2780ab4ceeda11b4e03dc32` |
| revision label / 运行时变量 | `a48a10c5dbe26a2fcf6ee54ab676420b2067c216`（两处一致） |
| 8090 / 8091 | 两端口返回同一前端资源 `assets/next/app.js`：363449 字节，sha256 前缀 `88599c71fa8dc4cf`，与本地 `.nas-app.js` 一致 |
| noVNC 静态页 | `/google-browser/vnc.html` 200，17810 字节，含 `#noVNC_status` 与 noVNC 模块入口 |
| SMB | `//192.168.5.250/飞牛影视/` 只读可列出；未写入 |

字段核对：NAS 实际运行代码与已合入 #171 修复的基线 `a48a10c5` 一致；现场失败不是旧版本未升级。

## 二、现场脱敏日志时间线

基于 `.r171/65d.log` 仅用本地脚本提取时间戳、logger、行号、事件枚举与布尔值（原始文件处理后删除，未输出正文）：

| 时刻 | 事件 |
| --- | --- |
| 22:34:28.533 | 任务启动 |
| 22:34:39.324 / 22:34:55.355 | 自动浏览器路径两次 timeout 后重试 |
| 22:35:33.895 | 自动路径未取得页面，进入人工验证等待 |
| 22:35:33.897 | 人工验证内部 fetch 发起（200） |
| 22:35:33.906 | 首次 result 轮询（pending） |
| 22:35:33.906 → 22:36:11.466 | result 轮询 75 次，约 0.5s/次，跨度 **37.560s** |
| 22:36:11.468 | 主流程记录 SiteBlocked，距 fetch **37.571s** |

- traceback 安全帧名：`javsp/web/javlibfix.py` → `javsp/web/base.py` → `javsp/flaresolverr.py::fallback` → `manual_solve`。
- 错误文本含“安全验证一直停在……页面没有可操作控件/重试/跳过”，对应 browser_manager 的 `stalled` 分类。
- 任务日志只包含 worker 对 `internal/fetch` 与 `internal/result` 的调用，没有桌面 WebSocket/noVNC 记录；说明现场日志中 frontend noVNC 未形成可见帧就进入停滞失败。

## 三、隔离基线复现（第一处断点）

本地隔离脚本使用真实 `BrowserManager` 状态机 + 无可操作控件的验证页（只输出状态/耗时/错误码）：

1. 基线 `_viewable_locked` 只允许 `waiting/verifying`；无控件慢页全程停留在 `opening`。
2. 基线状态转移：`opening(viewable=false, browser_active=false)` 从 0s 持续到约 0.59s 的失败终止；期间 viewer 授权始终为 false。
3. 基线 `start()` job 结果只有 `state`/`error`，**没有 `error_code`**。
4. 基线 discovery `_verification_failure` 将停滞、连接异常、浏览器启动/操作失败全部映射为 `verify_failed`。

结论：首处失败环节不在 noVNC 渲染，而在**会话可见性契约**——无控件验证页不会进入 `waiting`，`opening` 又被 viewer 授权与前端挂载双重拒绝，导致 noVNC 全程不挂载/无画面；随后 `stalled` 终止时原因码又在任务结果与发现层丢失，前端只能显示泛化失败。

## 四、根因与修复

1. **opening 阶段显式可见**
   - `javsp_web/browser_manager.py::_viewable_locked` 在会话已独占桌面且未过期/未取消时，允许 `opening`（以及 `waiting`/`verifying`）为 viewable；`starting/queued` 仍不可见。`needs_interaction` 仍仅在 `waiting` 为真，保留“自然加载不自动弹窗”语义。
   - 发现页在 `viewable=true` 时显示“在验证中心打开”；验证中心在无选中项时优先选择 `firstActionable ?? firstViewable`，点击角标/入口即可在站点仍加载时看到真实浏览器。
   - `opening` 阶段仍保留权限复核：`manual_browser_api` 同源+管理员+`browser_active`，`vnc_proxy` 在 claim/ensure_desktop/open_connection/accept/watch 各阶段复核原授权闭包。
2. **站点停滞与桌面/浏览器故障分流**
   - `browser_manager` 保留 `_SessionStop` 原因码，任务结果新增 `error_code`，`result()` 白名单透出；启动参数/环境类 `ValueError` 映射 `browser_start`/`browser_error`。
   - `discovery_api` 按原因码与文本映射为 `stalled`、`connection`、`browser_start`、`browser_error`、`login`、`empty`、`permission`、`redirect`、`timeout`、`cancelled` 等，并在终态写入 `terminal_reason`；失败不写缓存，旧榜保持且可“重新验证”。
   - 前端失败原因文案区分“站点停顿无可操作控件”与“远程浏览器连接/启动/操作失败”；验证中心补充原始终态码（`connection_lost`/`navigation_failed`/`empty_stalled` 等）的中文映射，终态行不再显示无效的“跳过”按钮。
3. **停滞上限与人工等待预算对齐**
   - `_PageWatch` 接受会话单调截止时间：停滞硬上限取 `min(SPINNER_MAX_WAIT, max(1s, deadline - now - 1s))`，避免最小人工等待 30s 时通用超时先于停滞原因触发。
4. **noVNC 无首帧/断线/过早关闭**
   - `ManualDesktopFrame` 状态文本同时检查 `#noVNC_status` 与 `#noVNC_fallback_errormsg`，补充 `disconnect/connection lost/not connected/unable to connect/连接已关闭` 等匹配；失败/缺失态带 `data-desktop-state` 且提供重连，不取消后端会话。
   - 测试覆盖：无首帧等待、noVNC 加载失败、首帧前断线、重连恢复到真实绘制帧，且全程不发送会话 DELETE。

## 五、修改文件

- 后端：`javsp_web/browser_manager.py`、`javsp_web/discovery_api.py`
- 前端：`frontend/src/features/discovery/VerificationNotice.tsx`、`frontend/src/features/manual-verification/{model.ts,ManualVerificationCenter.tsx,ManualSessionList.tsx,ManualDesktopFrame.tsx}`
- 测试：`tests/test_manual_browser_session.py`、`tests/test_manual_browser_api.py`、`tests/test_page_problem.py`、`tests/test_discovery_verification.py`、`tests/manual_acceptance_browser.cjs`、`frontend/tests/171-f-desktop-fixture.cjs`、`frontend/tests/171-f-desktop.browser.cjs`、`frontend/tests/171-f-discovery.browser.cjs`、`frontend/tests/171-f-discovery.test.ts`

## 六、验证结果（最后一次修改后）

| 检查 | 结果 |
| --- | --- |
| `npm --prefix frontend run typecheck` | 通过 |
| `npm --prefix frontend test` | 178 passed |
| `npm --prefix frontend run build` | 通过 |
| `frontend/tests/171-f-desktop.browser.cjs`（真实 Chromium + 可控 noVNC/WS fixture） | 通过：opening 可见、真实首帧检测、桌面失败/断线/重连、双标签单 viewer、终态原因 |
| `PYTHON=python frontend/tests/171-f-discovery.browser.cjs`（真实 Chromium + 真实发现页） | 通过：opening 阶段“在验证中心打开”挂载 viewer；站点停滞与桌面失败原因分别显示、旧榜保留、重新验证成功渲染本轮标记 |
| `frontend/tests/manual-verification.browser.cjs` | 6 组通过 |
| Python 受影响套件（manual browser/api/session、page_problem、discovery verification/priority、manual/cookie fixture、manual binding/task、flaresolverr、idle desktop、browser reaping、auth sessions、docker image contract） | 234 passed, 8 skipped, 114 subtests passed |
| `tests/test_cookie_e2e_recovery.py`（真实无头 Chromium + 真实 FastAPI 夹具） | 4 passed, 3 subtests passed |
| 真实 noVNC 隔离冒烟（从 NAS 只读取得的 noVNC 静态客户端 + 本地隔离 RFB-over-WebSocket + 真实 Chromium） | 通过：首帧 880ms，canvas 640×480 像素非空；主动模拟 WS 立即关闭显示桌面失败且不 DELETE；重连恢复真实首帧；临时静态文件已删除，不入库 |

现场前后对照：修复前无控件慢页在 `opening` 全程 `viewable=false/browser_active=false`，noVNC 不挂载，约 37.56s 后以泛化 `verify_failed` 结束；修复后同一状态序列为 `opening(viewable=true, browser_active=true)`，发现页/验证中心可立即挂载真实 noVNC viewer，停滞/桌面故障原因独立透传，旧榜保留并可重试。

## 七、未验与边界

- **真实外站人工完成**：真实 Cloudflare/验证页需本人在浏览器完成；未绕过、未读取/导出真实 Cookie、令牌、页面正文或榜单正文，真实外站成功闭环未验。
- **本地无 Docker 守护进程**：未在本机重跑容器内 `tests/manual_acceptance_browser.cjs` / `tests/cookie_e2e_browser.cjs`；已更新其中 opening 可见性断言，并以真实 noVNC 静态客户端 + 本地 RFB-over-WS + 真实 Chromium 做隔离冒烟。真实容器/CI 内 noVNC 与 Xvfb/x11vnc 全链路留待同分支 CI 或人工复核。
- **未部署 NAS、未改 compose、未动其他容器、未合并 main、未推 latest**。
- 既有无关测试 `tests/next_manual_verification_browser.cjs` 在本地因等待旧文案“等待人工验证”而超时（当前验证中心模型使用“等待手动验证”），该文件未在本次修改范围内。