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
   - `_PageWatch` 接受会话单调截止时间：仅当剩余预算大于 `SPINNER_STILL_AFTER` 时，停滞硬上限取 `min(SPINNER_MAX_WAIT, max(SPINNER_STILL_AFTER, remaining - 1s))`，避免最小人工等待 30s 时通用超时先于停滞原因触发，同时保留短超时（如 3s）的 `timeout` 分类。
4. **noVNC 无首帧/断线/过早关闭**
   - 桌面 URL 关闭 noVNC 自动重连（`reconnect=false`），使断开/首帧前关闭明确进入失败态，由操作员显式“重连桌面”恢复；`ManualDesktopFrame` 在已就绪后仍持续监测 noVNC 状态，主动断线会切换为 `failed`，不发送会话 DELETE。
   - 状态文本同时检查 `#noVNC_status` 与 `#noVNC_fallback_errormsg`，补充 `disconnect/connection lost/not connected/unable to connect/连接已关闭` 等匹配；失败/缺失态带 `data-desktop-state` 且提供重连，不取消后端会话。
   - 测试覆盖：无首帧等待、noVNC 加载失败、首帧前断线、首帧后断线、重连恢复到真实绘制帧，且全程不发送会话 DELETE。

## 五、修改文件

- 后端：`javsp_web/browser_manager.py`、`javsp_web/discovery_api.py`
- 前端：`frontend/src/features/discovery/VerificationNotice.tsx`、`frontend/src/features/manual-verification/{model.ts,ManualVerificationCenter.tsx,ManualSessionList.tsx,ManualDesktopFrame.tsx}`
- 测试：`tests/test_manual_browser_session.py`、`tests/test_manual_browser_api.py`、`tests/test_page_problem.py`、`tests/test_discovery_verification.py`、`tests/manual_acceptance_browser.cjs`、`frontend/tests/171-f-desktop-fixture.cjs`、`frontend/tests/171-f-desktop.browser.cjs`、`frontend/tests/171-f-discovery.browser.cjs`、`frontend/tests/171-f-discovery.test.ts`
- 容器复验追加（提交 `e16ca1620e6b7c851ede7b55421b4d338e8bad1d`）：`frontend/src/features/manual-verification/{model.ts,ManualDesktopFrame.tsx}`、`javsp_web/browser_manager.py`、`tests/manual_acceptance_app.py`、`tests/opening_stall_browser.cjs`（新增）、`tests/next_manual_verification_browser.cjs`、`tests/test_cookie_e2e_fixture.py`、`tests/test_page_problem.py`、`frontend/tests/{171-f-desktop-fixture.cjs,171-f-desktop.browser.cjs,manual-verification.test.ts}`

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
- **容器全链路**：本机无 Docker 守护进程，追加阶段已使用隔离 VM `docker-test-171` 的 Boot2Docker 19.03.12 完成真实容器复验（见第八节）；本机仅保留隔离夹具与真实 noVNC/RFB 冒烟。
- **未部署 NAS、未改 compose、未动其他容器、未合并 main、未推 latest**。
- `tests/next_manual_verification_browser.cjs` 旧文案超时根因已在追加阶段查清并修复（见第八节），本机构建产物路径实际跑通。

## 八、追加：隔离 VM 真实容器复验

### 8.1 VM 与镜像

- 复用既有 VMware Workstation 隔离 VM `docker-test-171`（Boot2Docker 19.03.12，Linux 4.19.130），无 WSL/Docker Desktop、无 GitHub Actions、未触碰 NAS。
- VM 内临时 Dockerfile 截去可选 `release-nobrowser` 阶段并启用 allow-all seccomp profile；因 VM 对外下载偶发空包/慢速，VM 构建时临时使用 USTC apt 镜像与 Aliyun pip 镜像。仓库 `Dockerfile`/产品依赖清单未改。
- 镜像来源：先构建 `cf780037` 源码镜像做容器复现；该基线镜像已验证 opening viewer 首帧可用，但真实 noVNC 断线自动重连隐藏失败、短超时分类回归后，追加小修复提交 `e16ca1620e6b7c851ede7b55421b4d338e8bad1d` 并重建最终镜像：
  - 标签：`javsp-web-fnos:verify-r171-final`；镜像 ID `sha256:d3fd8410fb7b84d3ce1c93c676f59bb0ef75304d0846e064014752bd0977aae0`
  - revision label：`e16ca1620e6b7c851ede7b55421b4d338e8bad1d`
  - 与最终容器套件所测镜像（`sha256:d52d6a690601…`）的产品文件哈希一致；最终镜像重跑 opening/断线容器检查通过。

### 8.2 真实容器发现页入口（opening 无控件慢页 + 断线重连 + 停滞失败）

`tests/opening_stall_browser.cjs`（本地夹具 scenario=`stall_no_control`，无可见可操作控件；真实 Chromium/Xvfb/x11vnc/noVNC）在最终镜像上 `outcome=passed`：

| 事件 | 实测耗时（自点击“人工接管验证”） |
| --- | ---: |
| opening 阶段出现 `viewable=true`（`needs_interaction=false`） | 1,269 ms |
| 点击“在验证中心打开”到 iframe 挂载 | 3 ms |
| iframe 挂载到 canvas 出现 | 882 ms |
| canvas 到真实非空首帧 | 19 ms |
| 首帧总耗时（自点击验证） | **2,570 ms** |
| 主动关闭桌面 WS（fixture `hub.revoke`）到桌面失败态显示 | **96 ms** |
| 点击“重连桌面”到恢复真实首帧 | **456 ms** |
| 站点停滞终止（`error_code=stalled`、会话 `terminal_reason=stalled`） | 13,784 ms（首帧后 11,214 ms） |
| 失败后“重新验证”到 waiting | 1,031 ms |
| 重试 viewer 真实首帧 | 2,256 ms |
| 重试后人工点击到发现页自动显示新标记（无刷新/无再次点击） | 4,572 ms |
| 页面重载后本轮标记可见 | 384 ms |

- 阶段序列：`starting(viewable=false, needs_interaction=false)` → `opening(viewable=true, needs_interaction=false)`；桌面失败与站点停滞原因分别显示；失败旧榜 `OLD-001` 保留且“重新验证”可见，无假成功；桌面断线/重连全程 `DELETE /api/manual-browser/...` 次数为 0。
- 重试人工完成：测试站记录 page1/page2/page3 三次有效请求与完整 50 条本轮标记；提示清除、`.rank-verification-success` 在渲染后出现，刷新与测试站第二页请求均通过。
- 追加根因修复：`cf780037` 容器实测已能显示 opening viewer 与首帧，但首帧后主动断线时 noVNC 自动重连掩盖失败（且 `ManualDesktopFrame` 在 ready 后停止轮询）；已改为 `reconnect=false` 并在 ready 后继续监测状态。另修正停滞上限逻辑，避免短人工超时被归类成 stalled（容器内 `test_an_unresolved_challenge_times_out_on_its_own` 已回归通过）。

### 8.3 容器内其余实测与回归

| 检查 | 结果与关键脱敏数据 |
| --- | --- |
| `tests/cookie_e2e_browser.cjs` 冷/暖（最终镜像） | 均 `passed`；冷启动首帧 715ms、人工点击→新标记 2,331ms、done 2,304ms、重载 883ms；暖启动首帧 454ms、点击→新标记 2,096ms、done 1,755ms、重载 389ms；每轮 50 条两页+空页终止、提示清除、验证后刷新与 reload 标记保留 |
| `tests/cookie_e2e_negative_browser.cjs`（最终镜像） | `passed`；取消/切榜/空页失败保留旧榜并可重试，重试到新标记 7,022ms |
| `tests/manual_acceptance_browser.cjs`（最终镜像，未设 `ACCEPTANCE_CONTAINER`） | `passed`；阶段 `starting(false)→opening(true)→waiting(true,true)`；completed/cancelled/timeout 终态明确；真实桌面 10 次打开均绘制（16–2,076ms）；第二来源在等待期间完成；容器内 docker-exec 僵尸/reaper 子断言因无 host Docker 为 null，`test_browser_reaping.py` 已由容器 pytest 覆盖 |
| 容器 pytest（manual browser/api/session、page_problem、discovery verification/priority/chromium、manual/cookie fixture、manual binding/task、browser reaping） | **160 passed, 13 skipped, 66 subtests passed in 47.84s** |
| 容器 `tests/test_cookie_e2e_recovery.py`（独立进程真实无头 Chromium） | **4 passed, 3 subtests passed in 120.02s** |
| 前端（本机 host，真实 Chromium + 构建产物） | `typecheck` 通过；178 单测通过；`build` 通过；`171-f-desktop.browser.cjs`、`171-f-discovery.browser.cjs`、`manual-verification.browser.cjs` 通过 |
| `tests/next_manual_verification_browser.cjs`（本机 host + 构建产物 + noVNC HEAD 静态夹具） | **passed**（容器镜像无 Node，未在容器内运行） |

### 8.4 `next_manual_verification_browser.cjs` 旧文案超时根因与修复

- 根因是测试断言过期，不是产品回归：#171-F 合入共享 `model.ts` 后，任务面板统一使用 `phaseLabels.waiting = 等待手动验证`；旧测试仍断言 `等待人工验证`。另外短寿会话夹具设为 `expires_at=now+1s`，页面尚未渲染就可能已过期，且临近 15s 阈值时显示 `即将过期` 而非 waiting；catch 分支还引用了未定义的 `state`。
- 修复：断言改为 `等待手动验证`；短寿会话改为 `+5s` 并先断言 `即将过期`、再断言过期后 `等待任务收回`；移除无效 catch 调试代码。有效验收未删弱，本机实际跑通。

### 8.5 未验（追加阶段）

- 真实外站（真实 Cloudflare/f101w/JavLibrary）人工闭环：**未验**，需本人在真实浏览器操作；未绕过验证、未读取/导出真实 Cookie、令牌或页面正文。
- 未部署 NAS、未合并 main、未推 latest；VM 仅作临时验证环境，未改动仓库 Dockerfile 或产品依赖清单。
- 真实容器复验使用 VM 内临时 apt/pip 镜像与 legacy Docker 19.03；未在 GitHub Actions 重跑。