# 发现页自动验证最后仍转人工：真实卡点定位（Go 半栈 × Python 浏览器桥 scope 契约）

- 工作区：`javsp-web-fnos`，基线 `main c5856534`（已含 `f8ea4583` 仅状态提示/同轮旧错误修复）。
- 边界：只读调查 + 本机隔离复现 + 本地修复候选。未访问/修改 NAS、生产库、真实账号、凭据；未部署、未推送、未合并；未请求外站、未抓取/打印任何来源页面、媒体标题或敏感日志。
- 结论先行：`f8ea4583` 只修了「记录存在时怎么显示」。本次定位到 **默认部署（Python 浏览器桥）下 Go 验证记录根本看不到实时浏览器会话**：Go 注册 `discovery:<random>` scope，桥只收到 token 并给 Python 会话打 `go-<sha256(token)[:16]>` 标签，`VerificationRegistry.scopeSession` 精确比对 scope 恒不命中。这使自动挑战进入「需要交互 / 已停滞等待」时，记录里 `session_id` 为空、`phase`/`needs_interaction` 从不更新，前端永远不会给出「在验证中心打开」，操作员无法接管远程浏览器；300s 后浏览器会话超时，记录落到 `expired/timeout`，用户只剩「重新验证」的人工路径。真实上游挑战未在本地/生产取证前，不把超时归因于代理、Cookie 或站点策略。

## 1. 端到端链路与代码位置

| 步骤 | 代码位置 | 实际行为（事件类别，脱敏） |
| --- | --- | --- |
| 榜单刷新 403 分类 | `go/internal/discovery/challenge.go:148-187`、`go/internal/wire/discovery.go:121-142` | `403 + cf-mitigated: challenge` 或 403 挑战页 → `error_code=challenge`；保留旧榜；仅管理员 `refresh=true` 才 `MaybeAutoVerify` |
| 启动自动验证 | `go/internal/discovery/verification.go:262-305`（`Begin`）、`go/internal/verif/adapter.go:137-178` | `RegisterScope("discovery:<rand>",300)` → `ScopeManager.BeginJob`（scope 预算 610s、单次 300s）→ `HTTPBrowserBackend.Start` |
| 桥接 fetch | `go/internal/sidecar/manual_browser.go:586-596`（原）、`scripts/go_browser_bridge.py:60-90,397-415`（原） | 原 payload 只有 `token/url/timeout/cookies/proxy`；`ensure_scope` 用 `go-<sha256(token)[:16]>` 作为 Python scope 标签 |
| 轮询会话 | `go/internal/discovery/verification.go:311-396`（`run`）、`:398-410`（`scopeSession`） | 每 400ms `Status()` 找 `session.scope == rec.Scope`；不命中则 `SessionID=""`、`phase=""`、`viewable=false`、`needs_interaction=false`，`state` 只在 starting/waiting 间切换，从不反映浏览器真实 phase |
| 浏览器自动/人工判定 | `javsp_web/browser_manager.py:292-332`（`_PageWatch.observe`）、`:895-1160`（`fetch`） | 挑战页有可见控件 → `interactive`；无控件且 150s 无进展 → `stalled`；两者都进 `phase=waiting, needs_interaction=true`（Python 会话串级别）。预算耗尽且此前未提示 → 一次 120s 人工兜底；已提示则不再延长 |
| 超时终止 | `javsp_web/browser_manager.py:1008-1016`（`check`）、`go/internal/discovery/verification.go:88-109,766-784` | Python 会话 300s 到期 → job `error_code=timeout`；Go `VerificationFailure` → `expired/timeout`；旧榜保留 |
| 前端呈现 | `frontend/src/features/discovery/VerificationNotice.tsx:66-128,332-405` | `needsInteraction && sessionId && !terminalNow` 才显示「在验证中心打开」；`session_id`/`needs_interaction` 缺失时只剩进度文案 + 取消；终态后 `重新验证` |

## 2. 分站时间线（JavDB 有码日榜 / MissAV，本地脱敏复现 + 代码推演）

> 未取得两站真实上游响应；以下是本机隔离复现的时间线（fake driver / 无网络）。HTTP 与事件类别为代码路径确定的类别，不是线上抓包。

- **t0 刷新**：`GET /api/discovery/rankings?source=javdb|more_hot&period=...&refresh=true`（管理员）→ 榜单抓取 `HTTP 403 challenge` 类 → 旧榜保留，响应 `error_code=challenge`，`verification.auto=true`，记录初始 `state=starting, phase=""`。前端此刻可渲染「正在启动远程浏览器，请稍候…」+「取消验证」（与截图一致）。
- **t0+<1s**：桥接 `ensure_scope` 创建 Python scope 标签 `go-<hash>`；浏览器会话 `phase=queued→starting→opening`。Go `scopeSession` 因 `go-<hash> != discovery:<rand>` 恒返回 nil。记录 `state` 变 `waiting`，但 `phase`、`session_id` 保持空，`viewable/needs_interaction=false`。
- **t0+数秒（若挑战要求交互）**：挑战页出现可见控件类（Turnstile/checkbox/iframe）→ `_PageWatch` 返回 `interactive` → Python 会话 `phase=waiting, needs_interaction=true, viewable=true, session_id=<id>`。**Go 记录仍无 session_id / needs_interaction** → 前端 `manualEntry=false`，操作员无法打开验证中心，也无法在 noVNC 里点一下通过。
- **t0+150s（若挑战页静止、无可操作控件）**：`_PageWatch` 判 `stalled` → 同样进 `phase=waiting`，同样对 Go 不可见。
- **t0+正常自动通过（对照）**：若挑战页自行清成榜单页（`problem==""` → `ready`），job 返回 `state=done` + 页面；`completeWithImporter` 导入并写榜单（旧报告里 JavDB 自动完成即此分支），这条路径本身仍可用。
- **t0+300s**：Python `check()` 超时 → `_SessionStop('timeout','人工验证等待超时')`（已 `operator_prompted` 时不会再给 120s 兜底；未提示过才给一次）→ Go 记录 `expired/timeout`；`finish()` → `closeScope()`：按名字关闭 `discovery:<rand>` 在旧桥接里不命中，随后桥向 Go 探针判令牌失效才关掉 `go-<hash>` 会话。前端显示「验证等待超时，旧榜单保持不变。」+「重新验证」，旧榜/challenge 仍在 → 用户看到的就是「最后仍要求人工」。
- **取消路径**：`DELETE /api/discovery/rankings/verification/{id}` 时 `rec.SessionID==""`，不能按会话 id 取消；依赖 `closeScope` → 桥探针（Go 不可达时最多等 30s reaper / 300s 自然超时）。

## 3. 根因证据（先红后绿）

- 文档已登记同一缺口：`docs/reports/189-full-route-audit.md` G15、`docs/reports/189-go-preview-image.md:58`、`docs/reports/211-halfgo.md` D7/P1-2、`scripts/go_browser_bridge.py` docstring「Known contract gap」。
- 既有测试为何没拦住：`go/internal/wire/discover_verify_flow_test.go` 直接替换 `Registry.Backend`；`go/internal/verif/routes_test.go` 的 fake 用 `ValidateToken` 把会话 scope 伪造成 Go scope，从未模拟桥的真实 `go-<hash>` 标签。
- **红**：新增 `go/internal/verif/routes_test.go::TestVerificationAutoVerifyExposesLiveBridgeSession`（真实 `ScopeManager` + `BrowserAdapter` + 桥式 `go-<hash>` 标签），修复前运行：
  `live bridge session never surfaced on the record: map[state:waiting phase: session_id: needs_interaction:false viewable:false ...]`
- **绿**：修复后同一测试通过；`go test ./internal/verif ./internal/sidecar ./internal/discovery ./internal/browser ./internal/wire -count=1` 全绿。
- **Python 桥隔离复现**：`tests/test_bridge_scope_contract.py`（真实桥 HTTP + 真实 `BrowserManager.fetch` + 脚本化 driver，无网络/无 Chromium/无凭据）：
  - 旧 Go payload（无 `scope`）：交互挑战 → Python 会话 `phase=waiting, needs_interaction=true`，但 `session.scope == go-<hash>`，Go 式比对 `== discovery:<rand>` 为 False（记录盲区）。
  - 带 `scope`：会话 `scope == discovery:<rand>`，比对成立；`scopes/close` 立即按名字关闭（`terminal_reason=scope_closed`）。
  - 对照：挑战页自行清成榜单页 → job `state=done`，返回页面（自动通过不需要人工）。
  - 对照：静止无控件挑战页 → 等待窗口后进入 `waiting/needs_interaction=true`（对应「浏览器被拒/不动」形态）。
  - 5 passed。

## 4. 最小修复候选（仅证据支持的环节）

不绕过 Cloudflare、不改请求头/Cookie/超时策略，只把 Go 注册的 scope 名经桥传给 Python 会话记录，让会话能被验证记录观测：

- `go/internal/sidecar/manual_browser.go`
  - 新增可选接口 `ScopedBrowserBackend{StartScoped(ctx, scope, token, ...)}`；`HTTPBrowserBackend.StartScoped` 在 `/internal/browser/fetch` payload 带 `scope`（空则不传，向后兼容旧桥）；`Start` 委托 `StartScoped("", ...)`。
- `go/internal/verif/adapter.go`
  - `BrowserAdapter.Start` 通过 `Scopes.ValidateToken(token)` 取回 scope 名，后端实现 `ScopedBrowserBackend` 时调用 `StartScoped`，否则沿用 `Start`（fake 后端不受影响）。
- `scripts/go_browser_bridge.py`
  - `_fetch` 读取可选 `scope`；`ensure_scope(token, scope)` 优先使用调用方给的合法 scope 标签（否则保留 `go-<hash>` 回退）；`_BRIDGE_TOKENS` 跟踪桥创建的令牌，`_bridge_scope_records` / reaper 不再依赖 `go-` 前缀，避免 Go 重启后遗留会话无法回收。
- 效果：`scopeSession` 命中后，`session_id/phase/viewable/needs_interaction/expires_at` 正常回填；交互挑战会显示「验证窗口已就绪…」+「在验证中心打开」；`waitPage` 的「再要求人工即停止续取」门生效；取消按会话 id 生效；`run()` 截止时间可随人工兜底 `expires_at` 延长；`CloseScope(rec.Scope)` 立即关桥会话。

未改：挑战判定、榜单抓取请求、Cookie 透传、`CHALLENGE_NO_PROGRESS_WINDOW=150`、300s 验证预算与前端的任何文案。

## 5. 必须人工的边界与尚未归因项

- 必须人工（不视为缺陷）：站点返回真实 Cloudflare 挑战时不做绕过；挑战页确实需要交互（Turnstile/勾选）或站点拒绝自动浏览器时，最终由管理员在验证中心完成；旧榜始终保留；取消始终可用；自动预算耗尽后不无限等待。
- **尚未归因**：JavDB/MissAV 本次在生产中为何 300s 内没有自行清挑战——本地无法区分：
  - (b) 页面需交互（有可见控件）但 Go 记录隐藏了 `needs_interaction`；
  - (c) 来源站按 IP/浏览器环境对自动浏览器不放行（挑战页静止，150s 判 `stalled`）。
  区分方法（生产只读取证，不抓页面内容/标题）：在卡住窗口内用管理员会话 `GET /api/manual-browser`（或本机 `GET 127.0.0.1:8095/internal/browser/sessions`），按 host 看该行 `phase / needs_interaction / viewable / stage_started_at / terminal_reason`：
  - 首次进入 `waiting` 的时间 − 会话开始时间 < ~150s → `interactive` 分支（(b)，操作员本可点一下）；
  - `waiting` 在会话开始 ≥150s 后出现 → `stalled` 分支（(c)，自动浏览器未通过）；
  - 终态 `terminal_reason=timeout` 且全程仅 `opening` → 挑战页一直在加载/变化，属自动求解未完成。
  当前代码在挑战超时/停滞时不打印任何页面结构诊断（只有解析失败才打 `verificationPageDiagnostic`），若需进一步归因，建议下一步加「超时/停滞时的结构诊断日志」（bytes/title_present/challenge_marker/resources/controls 数量/hash，绝不打印页面文本或标题）。

## 6. 回归与未验项

已运行（本机，无外站/凭据）：
- Go（Windows 下临时 go1.22.12 工具链）：`go test ./internal/verif ./internal/sidecar ./internal/discovery ./internal/browser ./internal/wire -count=1` → 全部 ok。
- Python：`python -m pytest tests/test_bridge_scope_contract.py tests/test_discovery_verification.py tests/test_manual_browser_session.py tests/test_manual_browser_api.py tests/test_page_problem.py -q` → 104 passed, 41 subtests passed（另单跑新文件 5 passed）。
- 新增/修改测试：`go/internal/verif/routes_test.go::TestVerificationAutoVerifyExposesLiveBridgeSession`、`go/internal/sidecar/manual_browser_test.go::TestHTTPBrowserBackendStartScopedSendsScope`、`tests/test_bridge_scope_contract.py`。

未验项：
- 未访问生产/NAS/真实来源站：真实 JavDB/MissAV 挑战在容器浏览器中的进展与最终分支（§5）仍待只读取证；本修复不声称站点挑战会自动通过。
- 未运行仓库全量 `go test ./...`（仅受影响包）；未跑前端 typecheck/Playwright 浏览器回归（本次未改前端代码）。
- 未部署、未推送、未合并；修复候选需在隔离环境先做真实桥（`JAVSP_BROWSER_ENGINE` 默认 python 桥与 `=go` 两条路径）复验后再由协调者决定是否上线。