# 280 · 发现页：自动读取优先，手动验证须确认

基线：`git fetch origin main` 后本地 HEAD 和 `origin/main` 均为 `99f5eb74`。只分析仓库、用隔离 fixture 测试；没有访问真实来源、生产 NAS、真实数据库、日志或凭据。未推送、未部署。

## 结论与证据

**能够复现的是挑战后未经确认就启动浏览器，不能据此断定站点为何今天多发挑战。** 原先“自动通过”可能是两条不同的路径：普通网络请求直接成功；或首次请求已失败，后台自行启动远程验证浏览器，在需要操作前已恢复榜单。后者本来就是人工服务的一部分，不能一边禁止未确认启动，一边保留其无提示启动。现在第一条路径保留，第二条必须确认后才可运行。

- **已证实的启动点**：基线 `go/internal/wire/discovery.go:123-141` 在管理员刷新时对无缓存挑战和带旧榜的挑战均调用 `MaybeAutoVerify`。基线 `go/internal/discovery/verification.go:931` 调用 `Begin`，先占记录，再注册 scope、启动浏览器、轮询。此行为可追溯至 `b1a77c75`，`f8ea4583` 对显示进度和同轮错误的调整并非确认门。Python 兼容 API 同样在 `_maybe_auto_verify` 内启动。前端拿到 `auto/id` 后接管进度；只拦验证中心弹窗无法阻止后台启动。`manual_browser_enabled` 出现在任务环境和预算逻辑（`go/internal/wire/app.go:932-954`、`go/internal/discovery/verification.go:121-132`），不是该 GET 的启动开关。
- **另一个已证实的缺口**：基线 `go/internal/wire/app.go:269-291` 构造直连 client 时没设 `Provider`，只有验证适配器拿到了 store/sync。`go/internal/discovery/client.go:422-446` 的 `FetchHTML` 虽然调用 CookieCloud，`challenge.go:85-119` 却会因 provider 为 nil 直接返回空集合。该装配来自 `7664723f`，不是近期 #273 新引入。现在 `go/internal/wire/app.go:179-183,277-298` 为直连和已确认的验证共用现有 provider，继续由设置、同步状态、域匹配、`JAVSP_CF_COOKIE_PASSTHROUGH` 和既有过滤规则决定可用性。未启用时仍匿名请求。修复可影响 JavDB / JavLibrary 等 `FetchHTML` 读取，不能证明生产上已启用或该缺口就是本次挑战的成因。
- **MissAV 不走上述分支**：`go/internal/discovery/ranking.go:994-1027` 分派 `more_hot` 至 `FetchMoreHTML`；`client.go:119-166,474-538` 和 `cftls.go:32,47` 使用独立请求头、同站有限跳转、受代理配置影响的专用传输，不读取 `FetchHTML` 的 provider。Python `javsp_web/discovery.py:220,471` 也分开处理。直连实现最近相关变更为 `65f96e55`，此次不改变传输、UA、地区、代理、重定向或验证策略，不将另一条路径的 Cookie 扩散到跳转链。无证据说明近期 fast path 回退或站点策略一定改变。
- **错误与缓存**：`go/internal/discovery/challenge.go:148-172` 区分登录跳转、明确挑战头或带挑战标记的 403、普通限流、拒绝访问、未收录和上游异常；网络错误单列。只认 `error_code=challenge`，不从泛化错误文字推测。`ranking.go:222-315,437-478` 普通读取有默认 3600 秒 TTL、60 秒失败节流，显式更新绕过 TTL/节流，失败可继续显示旧榜。旧提示不代表本次已经启动会话。该请求链不通过爬虫的健康冷却或 FlareSolverr 求解流程。检查 `0bf21107` / `539e7bd5`，#273 改的是 vendor 爬虫及其 CookieCloud、FlareSolverr 等，不改 Go 发现 client、Python 发现 API 或本次入口；没有证据将变化归因于 #271/#273。

## 交互、协议与边界

1. 自动读取成功不显示确认、不启动浏览器。挑战只附加 `verification.available=true, state=pending_confirmation` 和来源信息，没有 id、记录、scope、计时器或验证轮询。管理员明确更新榜单遇到新挑战时显示中文确认框，普通读缓存仅显示可点击入口。空榜与旧榜、重试共用 `frontend/src/pages/Explore.tsx:39-67,305-306`、`frontend/src/features/discovery/VerificationNotice.tsx:176-210,335-412`。来源用真实响应的站点域名标明；取消或关闭只更改本地提示，仍可重试。
2. 只有点击“确认启动”才 POST `/api/discovery/rankings/verification`，提交 `source`、`period`、布尔 `confirmed:true`。`go/internal/verif/registry.go:81-130` 和 `javsp_web/discovery_api.py:63-68,916-920` 拒绝缺失、假值、类型错误及额外字段（422），仍有管理员权限和来源/周期白名单。该字段是明确的 API 启动意图，不是对客户端点击的密码学证明。旧客户端请求会失败，前后端应配套更新；仅更新前端不能防止旧后端 GET 自启。
3. `go/internal/discovery/verification.go:242-310,775-793,857-878,928-990`、`javsp_web/discovery_api.py:565-580,854-947`：按来源和周期互斥复用；刷新只可重新关联已确认且未终止的记录。确认后才开始原有等待、状态查询、交互提示、DELETE 取消、超时及结果恢复。另一标签页在启动过程中取消时，由仍持有未发布 scope 的启动方释放，避免泄漏。失败、超时、取消后重新启动必须再次确认。保留旧榜、首页快照和同轮恢复判断。
4. JavDB、MissAV、JavLibrary 和其他有固定榜单 URL 的内建源走同一确认门。JavRanking 经 `go/internal/javranking/routes.go:138-149` 注册 provider，不是 `go/internal/discovery/sources.go:188,327` 中的人工验证目标，不增加任意地址入口。发现聚合只附加提示（`wire/discovery.go:238,246`）；订阅、演员、详情读 `WebCatalog`（`wire/app.go:284-287`、`discovery/webcatalog.go:39,60,112,207,244`），共享正常请求但不调用 `Begin`。未改变爬虫、其他任务的人工验证或全局验证中心行为。

## 本地验证

- Go 1.26.12：`go test -count=1 ./internal/discovery ./internal/verif ./internal/wire ./internal/javranking` 四包通过。改动 Go 文件按仓库换行方式比对 gofmt 一致。`discovery/verification_test.go:197,254` 测待确认零记录及并发取消释放，`verif/routes_test.go:638` 测严格确认，`wire/discover_verify_flow_test.go:222,231,292,382,415,457` 测 provider 装配、双源正常直连结果、恢复、超时和错误分类。已有 MissAV 本地传输测试一并通过。
- Python：`python -m unittest tests.test_discovery_verification tests.test_discovery_priority` 42 项通过；新增确认检查在旧实现返回 202 而非 422，启动过程中取消的释放测试在修复前也失败。同步更新 `tests/test_cookie_e2e_recovery.py` 的请求契约，未执行该独立 Selenium 套件。
- 前端：`npm run typecheck`、`npm run build` 通过；`node --experimental-strip-types --test tests/171-f-discovery.test.ts tests/manual-verification*.test.ts` 36 项通过。Playwright 本地 `discovery-verify-prompt.browser.cjs`、`discovery-verification.browser.cjs`、`171-f-discovery.browser.cjs` 均通过，覆盖正常读取不弹、离线不弹、取消零 POST/零 scope、确认后进度、两标签去重、恢复和重试。确认框用例在旧构建上超时。测试生成的预览文件已还原。未测试真实远程桌面或真实挑战；本机缺少系统 noVNC 静态目录，浏览器用例使用本地模拟。编辑器对 Python 仍有既有导入解析、fixture 类型推断和异常分支等静态提示，不宣称全仓静态检查通过。

## 生产核对建议（未执行）

由维护者核对部署镜像对应提交与前端资源版本、实际 Go/Python 入口、CookieCloud 启用与最近同步是否成功、目标域匹配状态、既有透传设置、容器是否经代理及出口地区和浏览器环境是否发生变化。只比对脱敏状态码、错误分类、时间和缓存命中情况，不采集 Cookie、认证头、响应正文或登录信息。策略、出口或会话变化均可能导致挑战；没有生产证据无法指定其中一项，也不承诺自动读取永远成功。无须为本次改造打开爬虫人工验证开关。
