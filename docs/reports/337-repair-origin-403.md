# 337 · 修复 WebView 预检 403

基线：`git fetch origin main` 后 HEAD 与 origin/main 同为 `c474ca01`（含 335）。仅改修复 API 共享来源检查和测试，不改业务、权限或生产配置。

## 复现与边界

GET 不走写入检查。旧版 `repairOriginOK` 在管理员已登录时仍一律拒绝缺失 Origin、`Origin: null` 或 `Sec-Fetch-Site: same-site`。先加测试，旧实现的 preview、batches、actions、settings 四条 POST 均复现 403。截图没有请求头，不能据此确认飞牛 App 实际发送了哪一组头。

- 与其他管理 POST 一样，路由先经 `AuthAdmin` / `RequireAdmin`。四条写入再统一经 `readRepairJSON`。`Sec-Fetch-Site` 允许缺失、空、`same-origin`、`same-site`、`none`；明确 `cross-site`、未知值及重复的来源或站点头均拒绝。403 说明校验失败，不回显请求值。
- 缺失、纯空白及字面值 `null` 视为没有可核验来源，兼容代理剥离请求头和 WebView 不透明来源。`null` 不是同源证明，也可能来自沙箱页面。此时主要依赖有效管理员会话、浏览器的 `SameSite=lax` Cookie 和严格 `application/json`（非简单跨域请求），不能单靠 SameSite 区分同站子域；不应配置任意来源携带凭证的跨域访问。
- 普通 Origin 始终交给 `httpsrv.OriginAllowed(origin, r.Host)`，包括 HTTP(S)、主机名、端口及默认 80/443 检查。不信任 `X-Forwarded-Host`；代理须保留外部 Host 和非默认端口。`same-site` 不覆盖显式异源。未改 JSON 16 KiB、单值、未知字段、幂等、版本、修复验证与备份规则。

## 本地验证（Windows）

- `go vet ./internal/{wire,httpsrv,videorepair}`、`go test ./internal/{wire,httpsrv,videorepair} -count=1` 通过（在 `go/` 下，Go 1.22.12）。四接口矩阵用坏 JSON 区分已进入解码的 400 与来源拒绝的 403；无会话 401、operator 403。另验证空白及 null 的有效预检进入部署禁用分支 409。
- `python scripts/next_go_repair_fixture.py <临时目录> --seconds 6` 生成合成夹具，设置 `JAVSP_REPAIR_FIXTURE_DIR` 和媒体工具路径后，`JAVSP_REPAIR_INTEGRATION=1 go test ./internal/wire -run '^TestVideoRepairAPIIntegrationFlow$' -count=1 -v` 通过：管理员不带 Origin 预检 200，后续批次流程通过。
- `frontend/` 下 `npm ci`，指定本机 ffmpeg、ffprobe、mkvmerge 路径，仓库根目录 `PYTHON=python NEXT_REPAIR_PORT=19737 node tests/next_repair_browser.cjs` 通过。真实 Go + Vite + Playwright Chromium 覆盖 333 整合页、选择与确认、队列、备份清理与恢复、失败重试、普通用户拒绝、移动布局等。特殊请求头由 Go HTTP 测试模拟，未在飞牛 App 真机或线上反代验证。
- 仅本地提交，未 push、未部署、未修改生产。
