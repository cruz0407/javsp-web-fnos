# HTTPS 入口诊断与修复（2026-12-03）

- 基线：`34a286b`（`origin/main`）
- 分支：`fix/https-entry`（本地工作树 `cruz0407/javsp-https-entry`）
- 提交：`ae09b965da590579e453de03d2132289cf76d0df`
- 范围：只改 HTTPS/TLS、可信代理、登录 Cookie、WebSocket 同源判断、静态/API 路径相关逻辑；未改根入口默认路由或前端页面，未改生产 NAS、证书或反代。

## 诊断结论

| 项目 | 修复前 | 修复后 |
| --- | --- | --- |
| 直连 TLS | Uvicorn 只监听 HTTP，无证书配置 | `JAVSP_WEB_TLS_CERTFILE` + `JAVSP_WEB_TLS_KEYFILE` 直接监听 HTTPS；缺一个或文件不存在时拒绝启动 |
| 反代终止 TLS | `X-Forwarded-Proto`/`X-Real-IP` 已按 `JAVSP_WEB_TRUSTED_PROXIES` 信任，Secure Cookie 正常 | 保留；补 `X-Forwarded-For` 右向左解析（仅在未提供合法 `X-Real-IP` 时） |
| 代理来源伪造 | 未信任来源的代理头被忽略 | 保持；新增测试覆盖伪造 `X-Forwarded-Proto/For` 不产生 Secure Cookie、不轮换限流 IP |
| WebSocket 同源 | `Origin.netloc == Host` 字符串比较；`Origin: https://host` 对 `Host: host:443` 会误拒 | 按主机名与有效端口比较，兼容 `:443`/`:80` 默认端口；跨站/带凭据 Origin 仍拒绝 |
| 自更新健康检查 | 固定 `http://127.0.0.1:<port>` | 直连 TLS 时改用 HTTPS 回环探测 |
| 人工验证内部回调 | 固定 `http://127.0.0.1:<port>`，爬虫侧只接受 http | 直连 TLS 时改用 HTTPS 回环；爬虫侧允许 loopback HTTPS |
| 静态/API/前端 | 均使用相对路径，HTTPS 下自动 `https`/`wss`，无混合内容 | 未改；验证 `/assets/next/app.css` 为 `text/css` |
| HTTP 兼容 | HTTP 可登录，Cookie 无 Secure | 保持；不在应用层强制跳转，避免反代循环，跳转由反代配置 |

## 改动

- `javsp_web/entry_tls.py`：集中解析直连 TLS 环境变量；`tls_options()` 返回 Uvicorn 参数，`tls_enabled()`/`internal_scheme()` 供健康检查和回环调用。
- `javsp_web/server.py`：启动时读取 TLS 配置；WebSocket 使用统一 `origin_allowed`。
- `javsp_web/login_security.py`：新增 `X-Forwarded-For` 右向左解析和 `origin_allowed`。
- `javsp_web/app_supervisor.py`：健康探测跟随 HTTPS。
- `javsp_web/browser_manager.py` + `vendor/JavSP/javsp/flaresolverr.py`：直连 TLS 下人工验证回环改用 HTTPS，仅 loopback 关闭本机证书校验。
- `javsp_web/manual_browser_api.py`：管理员桌面 WebSocket 使用统一 Origin 判断。
- `docs/https.md`、`README.md`：Nginx/Caddy、可信代理、端口、Cookie、WebSocket、直连证书与验证命令。
- `tests/test_entry_tls.py`、`tests/test_login_security.py`：TLS 配置、健康探测、XFF、Origin 回归测试。

## 验证命令与结果

### Python

```sh
python -m compileall -q javsp_web tests/test_entry_tls.py tests/test_login_security.py tests/test_auth_sessions.py
python -m pytest -q tests/test_entry_tls.py tests/test_login_security.py tests/test_auth_sessions.py \
  tests/test_app_update.py tests/test_flaresolverr.py tests/test_manual_browser_api.py tests/test_updater.py
```

结果：`81 passed, 14 subtests passed`。

### 前端

```sh
cd frontend
npm run typecheck
npm test
npm run build
```

结果：`tsc --noEmit` 通过；Node 测试 `9 passed, 0 failed`；Vite 构建成功（产物在 `.gitignore` 的 `javsp_web/web/assets/next/`）。

### 隔离双路径冒烟（真实进程，自签证书）

临时脚本启动真实 `python -m javsp_web.server` 和 Python TLS 终止代理，使用 `openssl` 自签 `localhost/127.0.0.1` 证书，仅本机端口；脚本与证书在验证后删除，未入库。结果：`27/27 checks passed`。

覆盖：

- 直连 TLS：登录 200，`Set-Cookie` 含 `Secure`，`/api/auth/me` 200，`/`、`/next`、`/api/public-info` 200，`/assets/next/app.css` 为 `text/css`。
- 直连 TLS WebSocket：`wss://` 升级成功，经 VNC echo 回环收发字节一致；无活动验证码会话时按预期 HTTP 403 拒绝升级。
- 反代终止 TLS：代理注入 `X-Forwarded-Proto: https` + `X-Forwarded-For`，登录 Cookie 含 `Secure`，会话、`/`、`/next`、静态资源、API 均正常；`wss://` 经代理升级成功。
- 可信 `X-Forwarded-For`：同一代理来源下，客户端 IP A 的 30 次失败登录不影响客户端 IP B 正常登录（证明限流按真实客户端 IP 而非代理 IP）。
- 伪造代理头：未配置可信代理的 HTTP 实例收到 `X-Forwarded-Proto: https` + `X-Real-IP` + `X-Forwarded-For`，登录仍 200 但 Cookie 无 `Secure`；HTTP 会话继续可用。
- HTTP 兼容：非 TLS 实例登录、`/api/auth/me` 正常。

### curl 证据（直连 TLS 冒烟）

```text
HTTP/1.1 200 OK
content-type: application/json

POST /api/auth/login -> 200
Set-Cookie: javsp_web_session=...; HttpOnly; Max-Age=43200; Path=/; SameSite=lax; Secure
GET / -> 200 text/html
GET /next -> 200 text/html
GET /assets/next/app.css -> 200 text/css
```

## 未验证 / 限制

- 本机无 Docker/Podman（`docker: command not found`），**未执行同 SHA Docker 构建**；CI 的 `docker-fnos.yml` 未在本轮触发。
- 未修改或探测生产 NAS、生产反代、生产证书；`https://javsp.apecme.com` 等生产地址本轮未访问。
- 反代验证使用等价的 Python TLS 终止器（转发 HTTP + WebSocket、注入转发头），未安装真实 Nginx/Caddy 二进制；Nginx/Caddy 配置按文档给出但未在真实二进制上加载。
- 未做真实浏览器截图；用 HTTP 客户端与 wss 客户端验证。自签证书在真实浏览器会提示不受信任，属预期。
- 未验证反向代理到容器的实际网桥 IP；文档要求按部署环境填写 `JAVSP_WEB_TRUSTED_PROXIES`，不能用网段或通配符。
