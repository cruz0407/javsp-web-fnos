# HTTP/HTTPS 双监听会话 Cookie 隔离与修复

日期：2026-12-04
分支：`cruz0407/javsp-session-fix`
范围：`javsp_web` 后端会话；不涉及前端构建与生产部署。

## 结论

根因是同域不同 scheme 共用 cookie 名 `javsp_web_session`：

- HTTPS 登录写入 `Secure` cookie，浏览器不会把它发往 HTTP。
- HTTP 登录成功返回 200，但 `Set-Cookie` 使用同名且不带 `Secure`。Chromium 的
  “Leave Secure Cookies Alone” 规则会拒绝该写入，浏览器仍只保留 HTTPS 的
  `Secure` cookie；因此 HTTP 登录看起来成功、后续请求却仍是 401。
- 不支持该保护的浏览器/客户端则可能用非 Secure 同名 cookie 覆盖 Secure cookie，
  造成 HTTPS 会话被替换或降级。
- 会话 token 共用同一服务端内存表，同名 cookie 使两端口无法同时保持独立会话。

## 修复方法

- 安全名保持 `javsp_web_session`（兼容升级前的 HTTPS 会话），新增 HTTP 名
  `javsp_web_session_http`。
- 登录按 `login_context()` 判定的 scheme 只写对应名字；HTTPS 名带 `Secure`，
  HTTP 名不带。属性保持 `HttpOnly; SameSite=Lax; Path=/; Max-Age=43200`。
- 认证按请求 scheme 选择 cookie：HTTPS 优先安全名，HTTP 优先 HTTP 名；缺失时回退
  另一名字。HTTP 优先可让升级前遗留的非 Secure `javsp_web_session` 继续可用，
  又不会在新 HTTP 会话存在时遮蔽它。
- 退出删除两个名字，并撤销本次请求实际携带的所有 token。HTTPS 退出会同时清除两端；
  HTTP 退出只能清除 HTTP cookie，浏览器禁止非安全来源删除 Secure cookie，因此
  HTTPS 会话不会被 HTTP 退出破坏。
- WebSocket 认证与扩展回填草稿的会话摘要改用同一套 scheme 解析，不再只读安全名。

## 根因实测（修复前）

环境：真实 `python -m javsp_web.server` 双监听，隔离临时数据目录、临时测试用户、
自签 IP SAN 证书；同一 Chromium 上下文通过 `javsp.test -> 127.0.0.1` 访问
`http://javsp.test:18090` 与 `https://javsp.test:18091`（使用非 localhost 主机名，
避免 Chrome 对 localhost 的 Secure-cookie 特例）。

| 步骤 | 观察 |
| --- | --- |
| HTTPS 登录 | 200，`Set-Cookie: javsp_web_session=...; HttpOnly; Max-Age=43200; Path=/; SameSite=lax; Secure`；jar 中该 cookie `secure=true` |
| HTTP `/api/auth/me` | 401，请求无 Cookie 头（Secure cookie 未发送） |
| HTTP 登录 | 200，`Set-Cookie: javsp_web_session=...` 无 `Secure`；浏览器 jar 仍是原 `secure=true` token（写入被拒绝） |
| HTTP `/api/auth/me` | 仍 401；HTTP 登录无可用会话 |
| HTTPS `/api/auth/me` | 200，原 token 未变 |

即：共享 cookie 名 + Secure 语义导致 HTTP 登录表面上成功但浏览器不保存；
在缺少 Secure-cookie 保护的客户端，同名非 Secure cookie 可覆盖 Secure cookie。

## 修复后验证（同一双端口浏览器上下文）

| 检查 | 结果 |
| --- | --- |
| HTTPS 登录 | 200；写入 `javsp_web_session`，`Secure` |
| HTTPS `/api/auth/me` | 200 |
| HTTP `/api/auth/me`（HTTPS 已登录） | 401，未发送 Secure cookie |
| HTTP 登录 | 200；写入 `javsp_web_session_http`，无 `Secure` |
| HTTP `/api/auth/me` | 200 |
| HTTPS `/api/auth/me`（HTTP 登录后） | 200；原 Secure token 值不变 |
| HTTPS 请求头 | 同时携带两名 cookie，服务端选择安全名 token |
| HTTP 退出 | 清除 `javsp_web_session_http`；浏览器保留 Secure cookie；HTTP 401，HTTPS 仍 200 |
| HTTPS 退出 | 删除两名 cookie；HTTP 与 HTTPS 均 401 |

## 回归验证

- 单监听 HTTP（18092）：登录写非 Secure `javsp_web_session_http`；预置遗留非 Secure
  `javsp_web_session` 时新 HTTP 名优先，`/api/auth/me` 200；退出后 401。
- 单监听 TLS（18093）：登录写 Secure `javsp_web_session`，不写 HTTP 名；`/me` 200；
  退出后 401。
- 无 cookie：两端均返回 401。
- WebSocket 认证：安全名、HTTP 名均可认证；密码变更后仍按原逻辑拒绝。
- Origin/CSRF 与登录限流逻辑未改，`tests/test_login_security.py` 全通过。

## 测试命令与结果

```sh
python -m pytest tests/test_auth_sessions.py -q
# 15 passed

python -m pytest tests/test_auth_sessions.py tests/test_extension_api.py \
  tests/test_discovery_subscriptions.py tests/test_image_search.py \
  tests/test_manual_browser_api.py tests/test_entry_tls.py \
  tests/test_config_access.py tests/test_profile.py -q
# 67 passed

python -m pytest tests/test_login_security.py -q
# 19 passed
```

新增回归覆盖：按 scheme 写 cookie 名、两种 scheme 的读取优先级、HTTP 登录不影响
HTTPS 会话、退出删除两名并撤销携带的 token、HTTP 退出无法撤销不可见的 Secure 会话、
WebSocket 使用 HTTP 名认证。

## 已知边界

- HTTP 端口退出时，服务端会发送 Secure 名的删除指令，但浏览器按安全规则忽略，
  因此 HTTPS 会话继续有效。这是“HTTP 不得降级/覆盖 HTTPS 会话”的必然结果；
  需要同时退出两端时从 HTTPS 退出。
- 未引入外部会话存储；服务端 `_sessions` 内存表与 12 小时有效期不变。
