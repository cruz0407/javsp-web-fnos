# 路线 A：会话、权限与桌面安全

- 基线：`a39484325a7ad2dd65b9e63481904b411d3de157`（cruz0407/javsp-web-fnos main）
- 分支：`feat/manual-verify-A-session`
- 提交：
  - `bd42607` test: lock session, desktop and revocation contract
  - `5b6f69e` test: cover account isolation and same-session reconnect
  - `9aaedc0` feat: single-viewer desktop with immediate revocation
- 只改本路文件：`javsp_web/browser_manager.py`、`javsp_web/manual_browser_api.py`、`javsp_web/vnc_proxy.py`、`tests/test_manual_browser.py`、`tests/test_manual_browser_api.py`、本报告。

计划中指定的 `docs/superpowers/plans/2026-12-13-manual-verification.md` 在基线仓库、全部本地分支和 `origin` 均不存在；本轮以任务契约、现有 `2026-11-05-manual-browser.md` 与代码现状固定契约，未自行补建计划文件。

## 契约冻结（本轮不变）

| 项目 | 冻结值 |
|---|---|
| `GET /api/manual-browser` | 仅管理员；`{"sessions": [...]}`；每条只含 `id, scope, host, status, expires_at`；已取消会话不出现 |
| `expires_at` | Unix 秒（`time.time()` 基准的浮点秒），即当前请求的绝对等待截止；上限 300 秒 |
| `status` | `queued` / `opening` / `waiting`；只有当前 `waiting` 可接管桌面 |
| `DELETE /api/manual-browser/{id}` | 仅管理员；不存在返回 404；取消立即生效 |
| 桌面 WebSocket | `/api/manual-browser/{id}/desktop`，仅同源管理员、仅 `waiting`；路径与页面不出现 VNC 端口 |
| 内部接口 | `/internal/fetch`、`/internal/result/{job}` 仅回环地址且需任务随机令牌；结果只回给发起任务的令牌 |
| 脱敏 | 管理员响应无令牌、Cookie、完整 URL、代理、页面 HTML、VNC 端口；内部结果只含调用方自己提交的最终 URL 与 HTML |

对外字段、过期单位、状态值和既有路径均未改名或新增。

## 本轮实现

### 单桌面与串屏

- `vnc_proxy.DesktopHub` 维护唯一活动桌面。新连接（重连、切换会话或 Google 封面浏览器）先关闭旧 WebSocket，等待旧 VNC 读写在 1 秒内退出，再打开新的 VNC 连接；旧连接结束前不会出现两个画面源。
- `forward_vnc` 的入站、出站和 0.2 秒巡检都重新执行 `allowed()`；登录退出、降权、取消、过期、任务结束任一发生即停止转发并关闭 VNC 读写。
- `browser_manager` 在取消、任务令牌回收、关闭服务、请求结束时主动调用 `hub.revoke(...)`；worker 线程也能触发，不依赖下一次 WebSocket 轮询。

### 会话归属与有效期

- `browser_active` 同时要求：请求仍在、状态为 `waiting`、未取消、`expires_at` 未过、任务令牌仍注册、且该请求就是当前持桌会话。仅“状态为 waiting”不再足够。
- WebSocket 入口先校验会话 ID 形状（`[A-Za-z0-9_-]{1,64}`），再校验 Origin、管理员、归属和有效期；缺失 Origin 也拒绝。
- `manual_browser_api` 内部接口继续拒绝非回环客户端；`url` 只接受 http/https 且禁止 userinfo。没有自动解题、绕过验证或跨站搬运凭据的逻辑。

### 浏览器复用隔离

- 复用键从 `(scope, host, proxy)` 扩展为 `(scope, host, proxy, cookie 指纹)`；指纹是名称/值排序后的 SHA-256，只在内存中比较，不记录原值。不同账号 Cookie、不同代理、不同任务不会共用同一登录上下文。
- 同任务、同主机、同代理、同账号 Cookie 仍复用浏览器；主机变化、账号变化或代理变化先销毁旧 driver。
- 跳转校验改为大小写归一的主机比较，并拒绝最终 URL 中的 userinfo；跨站跳转不返回页面内容。
- 成功后的闲置回收、失败/取消/超时/令牌回收时的 driver 关闭、桌面锁释放与 `operation` 释放均保持并补充断言。

## 验证

计划指定的三文件，加上相邻调用方回归：

```bash
python -m pytest -q tests/test_manual_browser.py tests/test_manual_browser_api.py
# 32 passed

python -m pytest -q tests/test_manual_browser.py tests/test_manual_browser_api.py \
  tests/test_flaresolverr.py tests/test_flaresolverr_api.py \
  tests/test_entry_tls.py tests/test_auth_sessions.py
# 82 passed, 4 subtests passed
```

覆盖矩阵：

| 场景 | 用例 |
|---|---|
| 并发/排队可见 | `test_concurrent_fetches_show_queue_and_only_waiting_session_takes_desktop`；排队会话 `browser_active` 为假 |
| 重连 | `test_same_session_reconnect_replaces_previous_viewer`；旧连接先关闭 |
| 切换会话不串屏 | `test_reconnect_and_session_switch_close_previous_stream_before_connecting`；`vnc-close` 早于新 `vnc-connect` |
| 取消 | 既有取消、等待取消、Selenium 读取中取消；`test_cancelled_sessions_disappear_from_status` |
| 超时 | `test_cancel_and_wait_timeout_close_browser_without_success` |
| 禁用 | `test_disabled_browser_environment_fails_closed_and_releases_desktop` |
| 非管理员 | 列表/取消 403；桌面 Origin/管理员/非 waiting 拒绝 |
| 跨会话/跨任务 | 跨令牌 poll 404；`test_different_tasks_never_share_browser` |
| 重启/关闭 | `test_shutdown_releases_desktop_and_old_tasks_cannot_reuse_it` |
| 重定向 | 既有跨站重定向拒绝；新增 userinfo 与大小写归一校验 |
| 字段/脱敏 | `test_status_freezes_fields_expiry_unit_and_redacts`；`test_internal_endpoint_rejects_non_loopback_even_with_token` |
| 账号隔离 | `test_different_cookie_accounts_never_share_a_browser` |

资源释放：断言取消/超时/关闭后 driver 关闭、`operation` 与桌面锁可再次获取、请求条目清空；VNC 用例断言旧 writer 关闭且 hub 无残留 viewer。

## 未验证项

- 未运行 Docker、真实 Chromium/Xvfb/x11vnc/noVNC 或真实 Cloudflare 站点；桌面切换与撤销使用假 WebSocket、假 VNC 连接和模拟 driver 验证。
- 前端、`server.py`、CSS、CI、发现/TaskInspector、Dockerfile 均未改动，也未做浏览器端联调。
- 计划文件缺失，未能逐条对照其夹具；本报告按任务契约冻结。
- 未在反向代理把外部请求呈现为回环地址的部署下实测内部接口；当前防线是任务随机令牌，回环检查只作附加限制。

## 回退办法

- 分支丢弃：`git branch -D feat/manual-verify-A-session`（未推 main、未更新 latest、未部署）。
- 保留分支单实现回退：`git revert 9aaedc0`，测试契约提交 `5b6f69e`、`bd42607` 可单独保留。
- 完全回到基线：`git reset --hard a39484325a7ad2dd65b9e63481904b411d3de157`。