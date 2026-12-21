# f101w Cloudflare 验证无限循环：分层定位、合成复现与最小修复

- 工作区：`char`（分支 `cruz0407/char`，基线 `c5856534`）
- 范围：只读代码/测试审计 + 本机隔离合成夹具；**未访问 NAS/生产、未改 main、未部署/推送、未使用真实账号或凭据、未绕过 Cloudflare、未改来源站请求/代理/Cookie 策略**；所有日志/夹具只含 host/状态/计数/结构布尔，不含页面正文、标题、Cookie 或 URL 路径。
- 结论先说：
  1. **循环的页面层是 Cloudflare 自己的挑战页/Turnstile 失败自刷新**（不是 JavSP 主动 reload；JavSP 在挑战期间只 `driver.get(url)` 一次，随后只读 `page_source/current_url` 与 DOM 探针，`driver.refresh()` 只在管理员点「刷新页面」时发生）。
  2. **JavSP 侧有一个会被该循环放大的状态机缺陷**：挑战页自行重载产生的新文档（Ray ID/文本/资源计数变化）被 `_PageWatch` 当成「有进展」，导致 150s 无进展应转人工等待的阈值永远不触发，会话一直停在 `opening`（`viewable=true, needs_interaction=false`）直到 300s 预算耗尽 + 一次 120s 人工兜底（最长约 420s），从用户视角就是「验证无限循环」。已做最小修复并写回归。
  3. 容器网络是否阻断 `challenges.cloudflare.com` **尚未在本机证实**（无法代表 NAS/容器出口），因此给出最小只读取证方法；在取证前不把网络归因写死为「已证实」。

## 1. 循环分层核对（代码位置与事实）

| 层 | 位置 | 行为 | 是否制造循环 |
| --- | --- | --- | --- |
| 前端人工验证中心轮询 | `frontend/src/features/manual-verification/hooks.ts:31-42`、`model.ts:300-306`、`ManualVerificationCenter.tsx` | 只 GET `/api/manual-browser`；有可查看会话时 2s、空闲 15s；隐藏页停止。`ManualDesktopFrame.tsx` 只轮询 noVNC canvas/状态，不重载远程页面。 | 否 |
| 前端发现验证轮询 | `frontend/src/features/discovery/VerificationNotice.tsx:206-209` | GET 验证记录每 500ms，终态停止；`Explore.tsx` 仅在恢复完成后 refetch，不自动再次 POST 验证。 | 否 |
| Go 发现验证轮询 | `go/internal/discovery/verification.go:340-395` | 每 400ms 读 `Backend.Result` / `Status`，不导航；`renavigateFirstPage` 只在首页解析为 `not_indexed` 空壳时重取一次；续取页每次最多 2 次尝试。 | 否（有界） |
| Python 侧对等 | `javsp_web/discovery_api.py:661-690, 803-850` | 每 400ms 轮询；`_continue_verification` 在独立页预算 15s/总 25s 内顺序取后续页，二次挑战即停止续取。 | 否（有界） |
| browser_manager 导航/刷新 | `javsp_web/browser_manager.py:1022-1029`（唯一 `driver.get(url)`）、`:1052-1064`（仅 `refresh` 事件触发 `driver.refresh()`）、`:718-729` `refresh()` 仅管理员 POST 调用 | 挑战期间每 250ms 只读 `page_source/current_url` + JS 探针；无自动 reload/navigation。管理员点「刷新页面」才会 reload 并重置进度窗口。 | 否（除非人工反复点刷新，这是操作员行为） |
| Go browser.Manager 对等 | `go/internal/browser/fetch.go:315-326`（一次 `driver.Navigate`）、`:369-393`（仅显式 refresh 通道 `driver.Refresh`）、`manager.go:692-706` | 同上。 | 否 |
| Cloudflare 挑战页自身 | 非 JavSP 代码；外部页面 | 挑战脚本加载失败/无解时页面自己 `location.reload()` 反复重试，最终出现「陷入循环? 请进行故障排查」 | **是（本任务循环的页面层来源）** |

挑战状态机预算（Python 与 Go 一致，见 `javsp_web/browser_manager.py:188-194`、`go/internal/discovery/verification.go:22-34`）：
- `CHALLENGE_NO_PROGRESS_WINDOW = 150s`：挑战页 150s 无进展 → `stalled` → `phase=waiting, needs_interaction=true`（自动弹人工验证中心/可查看远程桌面）。
- 验证会话初始预算 300s（`RANKING_VERIFICATION_TTL=300`）；预算耗尽且尚未提示过操作员时 `grant_manual_fallback()` 追加一次 120s（`MANUAL_FALLBACK_SECONDS=120`）；已提示过的人工等待不再延长（`fetch` / `_run_verification` 共同保证）。
- 会话关闭：`fetch` 的 `finally` → `_terminate_locked` + `_revoke_desktop` + 关闭 driver（失败/取消时 touch 过的 driver 立即关闭；成功且无 scope 或空闲到期也关闭）；`cancel`、`close_scope`、`shutdown`、`_run_verification` 超时 `finish(...)` 均收敛到终态；本任务回归验证了取消后 `phase=ended/terminal`、`viewable=false`、`needs_interaction=false`、driver 已关闭。

结论：JavSP 的轮询/导航/刷新/续取均有界且无自动 reload 循环。用户截图的「陷入循环? 请进行故障排查」是 Cloudflare 挑战页自己的提示，与 HAR 中 `Turnstile api.js net::ERR_CONNECTION_CLOSED` 相符：挑战脚本加载失败 → 页面自刷新 → 循环。

## 2. 本机只读外部探测（不代表容器）

在本工作机（Windows，DNS 走 198.18.x.x fake-IP 代理）只做 HEAD/GET 无正文探测：
- `https://www.f101w.com/cn/vl_bestrated.php` → `HTTP 403`，`Cf-Mitigated: challenge`，`Server: cloudflare`（与用户 HAR 一致）。
- `https://challenges.cloudflare.com/turnstile/v0/api.js` → 302 → 200，约 1.42s（**本次**可加载；说明该资源在部分网络/时段会被重置，`ERR_CONNECTION_CLOSED` 很可能与代理/TUN/出口或拦截有关，需容器内复测）。
- 没有打印/保存任何页面正文、媒体标题、Cookie 或账号信息；未更换/猜测账号。

## 3. 合成夹具复现（隔离、零外站）

### 3.1 真实 Chromium + 本地合成挑战页（`tests/cloudflare_loop_probe.cjs`）

夹具：`/board` 返回 403 + `cf-mitigated: challenge` 的本地 Cloudflare 形态页（含 `_cf_chl_opt`、「正在进行安全验证」「安全服务防护恶意自动程序」「陷入循环? 请进行故障排查」），页面加载一个被服务端直接断开连接的 `/turnstile/api.js`（模拟 `ERR_CONNECTION_CLOSED`），并由页面脚本每 700ms `location.reload()`。探针用**全新临时 profile**（无 Cookie/无登录），CDP 只记录：时间、host、HTTP 状态、资源失败类别、challenge 状态布尔、导航次数、是否触发重试；不输出正文/标题。

实跑结果（`node tests/cloudflare_loop_probe.cjs --duration-ms 3000`，exit 0）：
- `chromiumRequestedNavigations: 1`（探针只导航一次），`pageNavigations: 5`，`distinctDocuments: 5` → 页面自行重载；
- `responseStatuses: 403`（favicon 404 除外），`challengeStates: ["challenge"]`；
- `resourceFailures`：`host=127.0.0.1`, `type=Script`, `category=connection_closed`, `error=net::ERR_EMPTY_RESPONSE`（每次重载重复出现）；
- `javspRetries: 0`。

这证明：**即使没有任何 JavSP 刷新/重试，Cloudflare 形态页在 Turnstile 资源断开时也会自己重载成循环**。

### 3.2 浏览器管理器状态机合成回归（`tests/test_challenge_loop_diagnosis.py`）

用假 driver 模拟同一循环（每次自刷新产生新的 `performance.timeOrigin` 与新的 Ray ID 文本，JavSP 只 `get` 一次）：
- 修复前：`_PageWatch` 签名 `(ready,title,text,resources,interactive)` 每次自刷新都变化 → `changed_at` 不断刷新 → 150s 无进展永不触发，会话停在 `opening` 直到 300s+120s。
- 修复后：自刷新（新 `time_origin`）不算进展 → 到达 `CHALLENGE_NO_PROGRESS_WINDOW` 即 `stalled` → `phase=waiting, needs_interaction=true`，用户可接管/取消/超时；同一文档内的真实进展（资源增长）仍不提示操作员（保留 182 行为）。
- 断言 JavSP 侧 `driver.gets == [目标URL]`、`driver.refreshes == 0`、结构化事件不含正文，取消后终态/桌面/驱动均关闭。

## 4. JavSP 侧最小修复

问题：挑战进度签名把「页面自行重载产生的新文档」误判为进展；在 Cloudflare 循环页下导致人工状态永不出现、等待时间被拉长到全部预算。

改动：
- `javsp_web/browser_manager.py`
  - `_PAGE_STATE_JS`（~L232-242）增加只读字段 `time_origin: Number(performance.timeOrigin || 0)`（文档身份，不记录正文）。
  - `_PageWatch`（~L270-320）记录本挑战首次观察到的文档身份；`time_origin` 变化（页面自行 reload）时更新签名但不刷新 `changed_at`，因此无进展窗口仍会到期；`reset()` 清空文档身份。
- `go/internal/browser/pagewatch.go`（与 Python 对等，默认引擎仍为 Python，`JAVSP_BROWSER_ENGINE=go` 时生效）
  - `PageState.TimeOrigin` + `PageStateJS` 的 `time_origin` 字段 + `probePageState` 解析（~L20-24, L60-80, L130-134）。
  - `PageWatch.document` + `Reset` + `Observe` 同一语义（~L200-250）。
- 回归：`tests/test_challenge_loop_diagnosis.py`（3 测试）；Go 对等测试 `go/internal/browser/pagewatch_test.go::TestPageWatchChallengeSelfReloadIsNotProgress`（**本工作机无 Go 工具链，未编译/未运行**）。

未改：挑战判定标记、CookieCloud 透传、请求头/代理/传输、验证预算常量、自动验证入口与前端文案；不提供任何绕过 Cloudflare 的行为。

## 5. 测试结果

- `python -m pytest tests/test_challenge_loop_diagnosis.py -q` → **3 passed**
- `python -m pytest tests/test_manual_browser_session.py -q` → **23 passed**
- `python -m pytest tests/test_page_problem.py::PageProblemChromiumTests::test_changing_challenge_survives_past_thirty_seconds_until_it_finishes ...::test_progressing_challenge_stays_loading_past_old_manual_threshold ...::test_truly_stuck_challenge_offers_manual_waiting -q` → **3 passed**（真实 Chromium 本地夹具，82.6s）
- `node tests/cloudflare_loop_probe.cjs --duration-ms 3000` → **exit 0**（合成循环复现；字段均为结构化脱敏信息）
- 未运行/失败项：Go 测试未运行（工作机没有 `go`）；`tests/test_page_problem.py` 全量一次在 120s 工具超时内未跑完（单测慢速真实浏览器用例已单独通过）；pyright 对 `javsp_web/browser_manager.py` 报告的 9 条为既有平台/可选类型告警（`socket.AF_UNIX`/`fcntl`/`driver` 可选），修复前即存在（文件原有 146 条 lint）。

## 6. 容器/生产最小只读取证方法（不绕过、不猜账号）

在容器（Linux，有 Chromium/noVNC）内按顺序做，全部只读、不改配置、不登录：
1. 代理/出口与 DNS：
   - `env | grep -i proxy`（只看是否设置，不打印值）；
   - `getent hosts challenges.cloudflare.com www.f101w.com`；
   - `curl -sS -o /dev/null -w '%{http_code} %{time_total} %{remote_ip}\n' --max-time 12 https://challenges.cloudflare.com/turnstile/v0/api.js`；
   - `curl -sSI --max-time 12 https://www.f101w.com/` 只看 `HTTP`/`cf-mitigated`/`server`（不打印正文）。
2. 浏览器级结构化取证（全新 profile、无 Cookie、不点击、不验证）：
   ```
   CHROMIUM=/usr/bin/chromium node tests/cloudflare_loop_probe.cjs \
     --url 'https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1' --duration-ms 15000
   ```
   输出：`pageNavigations`、`distinctDocuments`、`resourceFailures[].host/category/error`、`challengeStates`、`responseStatuses`、`javspRetries: 0`（输出永远不含正文/标题/Cookie/路径）。
3. 判读：
   - 若步骤 1 的 Turnstile 请求失败/超时，或步骤 2 出现 `category=connection_closed|dns|timeout|tls` 且 host 为 `challenges.cloudflare.com` → **(b) 容器网络/代理阻断 Turnstile**；检查容器出口/代理配置（`JAVSP_*` 代理、TUN/fake-IP、DNS、系统时钟）并修复网络；**不能也不应自动绕过 Cloudflare**。
   - 若资源可加载但 `distinctDocuments>1` 且挑战状态持续 → Cloudflare 因强 bot 信号/环境拒绝（含容器出口 IP、自动化指纹、错误/过期 `cf_clearance`/`__cf_bm` 透传）判为 **(a)**；可只读对比 `JAVSP_CF_COOKIE_PASSTHROUGH=0` 与默认（不绕过验证），并按 Cloudflare 故障排查建议调整出口/浏览器环境，保留人工验证中心作为用户可操作兜底。
   - 若 `pageNavigations == 1`（无页面自刷新）但 JavSP 侧 `driver.refresh` 明显增加 → 才是 JavSP 主动刷新问题（当前代码路径仅在人工点「刷新页面」时出现）。

## 7. 未知项与对 scope 修复的兼容注意

- 未知：容器内 `challenges.cloudflare.com` 实际连通性/出口 IP 是否被 Cloudflare 判风险；容器内真实页面是否也在自刷新（本机夹具只证明了该机制可行，未在容器复测）；真实用户 HAR 的 `ERR_CONNECTION_CLOSED` 是代理/TUN 还是时段性丢包；Go 侧修改未在本机编译验证。
- 兼容：本次改动只在 `browser_manager._PageWatch` 与 `go/internal/browser/pagewatch.go` 增加 `time_origin` 字段/判定，不触碰 scope 注册/关闭/预算/`ScopeManager`/`verification.go` 导入链路；若 rudd 工作区的 scope 修复修改同一文件，合并时保留双方改动即可（本分支改动为独立小块，无冲突预期）。
- 仍需生产复验：部署后（或容器内运行上面的 probe）确认循环层归因；若确认为网络阻断，先修容器网络/代理，而非继续改浏览器逻辑。