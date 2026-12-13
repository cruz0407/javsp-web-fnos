# 路线 B：React 人工验证中心

- 分支：`feat/manual-verify-B-ui`
- 基线/回退 SHA：`a39484325a7ad2dd65b9e63481904b411d3de157`
- 实现提交：`6e685c54b1dedeb219b9dc1f1a253931fc9149d6`
- 测试提交：`399f7dd88bd50e09980d3cd8e789c86de915d63b`
- 报告提交：本文件所在提交
- 未推送 `main`，未更新 `latest`，未部署。

## 契约与实现

按 `docs/superpowers/plans/2026-12-13-manual-verification.md` 固定契约，不新增平行接口：

- `GET /api/manual-browser` → `{ sessions: [{ id, scope, host, status, expires_at }] }`，`expires_at` 为 Unix 秒，`status` 至少 `queued/opening/waiting`。
- `DELETE /api/manual-browser/{id}` 跳过对应会话。
- 同源 WebSocket：`/api/manual-browser/{id}/desktop`。

独立特性目录 `frontend/src/features/manual-verification/`，不修改 `main.tsx`、`server.py`、全局 CSS、`ui.tsx`、`api.ts`、发现页和 `TaskInspector`。

导出（供 E 接线、C/D 复用）：

- `ManualVerificationCenter`：零必填 props（可选 `isAdmin`、`labels`），在 Layout 挂一次。内部读 `['session']` 缓存判断管理员，非管理员不渲染、不查询。
- `ManualVerificationButton`：`{ scope?, label?, className? }`。C/D 传任务/来源 `scope` 和操作名 `label`；无匹配会话或非管理员时渲染 `null`。标签通过 store 注册，面板显示操作名而不是裸 scope。
- `ManualDesktopFrame`：`{ sessionId, active, reconnectToken?, timeoutMs?, onReconnect? }`，仅 `active` 时挂载 noVNC iframe。
- 监听 `window` 事件 `javsp:manual-verification:open`（常量 `manualVerificationOpenEvent`），detail `{ session_id }`，校验 `^[A-Za-z0-9_-]{1,128}$` 后打开并选中；C 的发现页入口已对接。
- 另导出 `selectManualSession`、`openManualVerification`、`minimizeManualVerification` 及纯函数（会话解析、倒计时、轮询间隔、desktop URL）。

行为：

- 顶栏徽标显示未过期会话数；面板列出并发会话、站点、所属操作、状态、剩余时间。
- 状态区分 `排队中 / 正在打开浏览器 / 等待手动验证 / 即将过期 / 已过期 / 状态未知`；消失的会话在本地区分为 `已过期 / 跳过 / 已结束`，保留 60 秒。
- 跳过需二次确认，只 DELETE 该会话；最小化、关闭、浏览器返回都不断开会话，也不取消。
- 远程桌面复用 `/google-browser/vnc.html`，`path=api/manual-browser/<id>/desktop`（不带前导斜杠），由 noVNC 从当前页面生成同源 `ws/wss`；先 HEAD 探测静态资源，缺失时明确报错并可重试；加载超时可重连。
- 单一订阅：同一时间只挂一个 iframe/WebSocket；切换会话先卸载旧桌面。无任务或非 `waiting` 会话不请求 noVNC、不开 WebSocket。
- 轮询：可见且有待操作会话 2 秒、仅排队/打开 3 秒、空闲 15 秒；隐藏标签停止，回焦立即补拉。
- 刷新恢复：面板打开状态和选中会话存 `localStorage`；刷新后仍存在的等待会话自动找回并重连。没有会话时不弹出空面板。
- 手机：全屏对话框、列表/桌面上下分区、页面返回关闭面板、iframe 全屏按钮；复用 noVNC 触控与键盘。隐私模式隐藏站点名；面板不显示令牌、Cookie、完整 URL。

## 验证

已执行（最后一次修改后）：

- `npm run typecheck`：通过。
- `npm test`：119 项通过；新增 `frontend/tests/manual-verification.test.ts` 10 项，覆盖契约过滤、Unix 秒过期、倒计时、排序、轮询、desktop URL、脱敏、终止事件。
- `npm run build`：通过，产物写入被忽略的 `javsp_web/web/assets/next/`。
- `node tests/manual-verification.browser.cjs`：6 组通过，桌面 1440×900 与手机 390×844。覆盖：
  - 并发 3 会话、单一 iframe/WebSocket、切换会话断开旧桌面；
  - 最小化/浏览器返回不取消，重开重连，刷新找回选中会话；
  - C/D 入口按 scope 选中，C 事件打开指定会话，非法 id 忽略；
  - 跳过只 DELETE 目标会话，其他会话与已开桌面保留；
  - 过期状态、过期后断开桌面、会话消失事件、接口失败与重试；
  - 非管理员零查询、无徽标、无 iframe；
  - 手机全宽面板、无横向溢出、iframe 加载、返回关闭。
- `python -m pytest -q tests/test_manual_browser.py tests/test_manual_browser_api.py`：16 项通过（未改后端，仅契约回归）。

截图（`docs/superpowers/reports/2026-12-13-manual-verification/shots-B/`）：

- `desktop-center.png`：并发列表、倒计时、操作标签、选中会话与单一桌面。
- `mobile-center.png`：390×844 全屏面板、列表/桌面分区。
- 截图中的 “模拟远程浏览器桌面” 是测试夹具页面，不是真实容器 noVNC。

未验项：

- 本机无 Docker/容器 Chromium/Xvfb/x11vnc，未对真实 noVNC 桌面、真实 CF 挑战和真实登录 Cookie 做端到端操作；由 E 的隔离容器验收覆盖。iframe 契约、HEAD 探测、同源 WS 路径已由夹具验证。
- 未在真实 `HashRouter` Layout 中跑浏览器返回/刷新，测试夹具无路由；E 接线后需在整页回归一次返回键。
- 手机测试为 Chromium 视口模拟，未验证真实 iOS/Android 软键盘与双指缩放；布局、触控滚动、全屏按钮和 noVNC 参数已就绪。
- 浏览器与服务端时钟偏差会直接反映在倒计时上；同机部署下可接受，未做时钟偏移校正。
- 跨标签页同时打开两个会话时，前端各自只保持一个桌面；服务端桌面互斥与串屏隔离属于路线 A/E 的验收范围。