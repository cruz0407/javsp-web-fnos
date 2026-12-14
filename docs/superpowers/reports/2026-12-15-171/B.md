# 171-B：人工验证状态机与脱敏日志只读调查

只读调查，未修改代码、未操作 NAS、未读取凭据。日志引用均已脱敏（隐藏 URL、任务内容、Cookie/令牌、完整主机与请求编号）。

## 1. 基线与实际版本核对

| 项 | 结果 |
|---|---|
| 任务基线 `main` | `bc9cce4e81a14e62c819506005b4dae2c289ab7b` |
| 当前工作区 `171-B` | `a39484325a7ad2dd65b9e63481904b411d3de157`（本地 `main` 也在该旧提交） |
| `origin/main` | `bc9cce4e81a14e62c819506005b4dae2c289ab7b` |
| 工作区与基线关系 | 旧 `a3948432` 是 `bc9cce4e` 的祖先合并基点；工作区缺少 `frontend/src/features/manual-verification/**` 等人工验证中心文件。本报告所有代码行号取自 `bc9cce4e` 树（`git show bc9cce4e` 解出的只读快照）。 |
| NAS 运行容器 | `javsp-web-fnos`，镜像 `ghcr.io/cruz0407/javsp-web-fnos:sha-bc9cce4`，revision `bc9cce4e81a14e62c819506005b4dae2c289ab7b`，创建/启动 `2026-12-14T15:44:19Z / 15:44:21Z`（23:44 CST），状态 running |
| 运行时版本 | HTTP 8090 与 HTTPS 8091 的 `/health` 均返回 `{"status":"ok","version":"1.1.43"}` |
| 代码覆盖 | `data/updates/app-current.json` 的 `current` 为 `null`、`base_image.commit` 为 `bc9cce4e…`，没有额外的代码热更新覆盖镜像；Compose 也指向 `sha-bc9cce4`。**部署运行代码与基线 `bc9cce4e` 一致。** |

### 只读日志与证据来源

- NAS 只读 SMB 共享 `javsp/data`：
  - `task-logs/777e…log`（2026-12-13 02:41:47–02:45:20，历史生产日志，部署 `bc9cce4e` 之前）：`javlibfix` 挑战 → FlareSolverr 等待约 60 秒后返回服务 500 → 02:42:49 进入人工验证，向 `/api/manual-browser/internal/fetch` 提交成功；worker 每 0.5 秒轮询 `/internal/result/<id>` 均为 200/19 字节（pending）；02:43:34 返回 200/103 字节错误结果，任务日志记录 `SiteBlocked: 人工验证浏览器启动或操作失败，请检查容器浏览器环境`；其他来源已在运行，任务最终于 02:45:20 正常刮削成功。
  - `task-logs/5fa9…log`（2026-12-14 00:55:56–00:57:17）：`javlibfix` 挑战由 FlareSolverr 在约 23 秒后取得页面并继续解析，任务成功；属于自然成功路径，未进入人工验证。
  - 当前容器于 2026-12-14 23:44 CST 重启，`task-logs` 最新文件停在此前，未发现升级后的任务级人工验证日志；容器 stdout 不在该只读共享内，本次未取得。
- 仓库既有只读证据：`docs/superpowers/reports/2026-12-13-163/{A.md,README.md}`（f101w 持续转圈只读观测、JavDB 正常页），`docs/superpowers/reports/2026-12-13-cross/README.md` §8（真实容器首次打开 noVNC 到 canvas 有像素 15,166 ms，重开/切换 35–3,046 ms，刷新重连 513 ms）。
- 代码证据全部来自 `bc9cce4e` 快照；只读核对，未运行修改。

## 2. 实际状态机时序

`BrowserManager`（`javsp_web/browser_manager.py`）：

1. `register_scope`：每任务最多 `max_attempts=2`；`start()` 首次调用时设置总预算 `deadline = now + 2*(manual_timeout+5)`（360–364、450–455）。
2. `fetch()` 进入时立即以 `timeout` 同时设置单调时钟截止 `deadline` 和前端用的 `expires_at`（480–482），随后才：
   - 排队等待 `operation`（491–492）；
   - 等桌面锁、启动 driver，状态置 `opening`（497–507）；
   - `driver.get(url)`，`TimeoutException` 被吞掉（511–515）；
   - 循环读取 `page_source/current_url`，调用 `page_problem` 与 `_PageWatch.observe`（523–560）。
3. 只有 `verdict == 'interactive'` 才置 `waiting`；`loading`/`empty` 维持 `opening`；`stalled`/`empty-stalled`/读页失败/异常直接抛错（552–563）。
4. 正常页面（`page_problem` 为空）直接 `success=True` 返回 200（548–551），全程不会出现 `waiting`。
5. `finally` 无论成功、失败、取消、超时都立即 `requests.pop(session_id)` 并撤销桌面，任务成功时才保留 driver 60 秒（564–574）。

前端状态来源只有 `GET /api/manual-browser` 的实时 `requests` 列表（`status()` 375–378）；没有终态记录、失败原因或成功通知字段。初始 `queued` → `opening` → `waiting`，任何结束都表现为“行从列表消失”。

## 3. 逐项核对

### 3.1 `opening` 是否阻塞 viewer

**结论：是，后端和前端都只允许 `waiting` 接管桌面；`opening` 期间无法打开 viewer。**

- 后端：`browser_active()` 要求 `status == 'waiting'`、未取消、未过期、令牌仍注册且为当前 `desktop_session`（`browser_manager.py:380–385`）；WebSocket 路由在入口校验 `browser_active`，否则 1008（`manual_browser_api.py:61–67`）；`vnc_proxy.forward_vnc` 入口再次检查 `allowed()`（`vnc_proxy.py:104–115`）。
- 前端：中心仅在 `actionablePhase`（`waiting`/`expiring`）挂载 `ManualDesktopFrame`，`opening` 只显示占位提示（`ManualVerificationCenter.tsx:114–116,171–179`）；任务详情只在 `status === 'waiting'` 显示“打开验证窗口”，状态离开 `waiting` 即关闭 dialog 并卸载 iframe（`ManualVerification.tsx:41–46,57`）。
- 文案矛盾：`opening` 的按钮文案是“查看进度”（`model.ts:191–195`），提示是“远程浏览器正在启动，就绪后可操作”（`model.ts:87–94`）；但点击后没有任何进度页面，且页面加载阶段也被归入 `opening`，不是仅“浏览器启动”。163-A 也已记录“自然加载期间沿用既有 `opening`，不会出现 `waiting` 弹窗或桌面”。
- 附加状态机缺口：只有 `fresh == True` 才把状态设为 `opening`（`browser_manager.py:496–507`）。同一任务/主机复用 driver（`fresh == False`）时状态保持 `queued`，即使在 `driver.get` 和读页循环中已实际占用桌面，前端仍显示“排队中/等待其他验证结束”，直到裁决为 `interactive` 才跳到 `waiting`（与 505、559 对比）。这是明确的进度状态错误。

### 3.2 站点停滞超时 / 会话倒计时冲突

**结论：两套时钟起点不同，最小 30 秒人工超时与 30 秒停滞硬上限直接竞争，导致“倒计时还在走但会话已按停滞结束”，且终态被前端显示成“已结束”而非停滞。**

- 监控窗口：`SPINNER_STILL_AFTER=12s`、`SPINNER_MAX_WAIT=30s`、`EMPTY_STALL_AFTER=6s`、`READ_FAILURE_GRACE=4s`（`browser_manager.py:148–151`）。
- `challenge_since` 在 `observe()` 首次看到 `problem == 'challenge'` 时才开始计（`browser_manager.py:251–268`），即发生在 driver 启动 + `driver.get`（最长 15 秒页面加载超时）之后；163-A 实测真实 f101w 总耗时约 35 秒（12 秒窗口 + 浏览器启动/导航）。
- 会话 `deadline` 与前端 `expires_at` 从 `fetch()` 入口就开始计，包含排队、桌面锁等待、浏览器启动、`driver.get`、cookie 刷新、之后所有加载时间（`browser_manager.py:480–482`）。
- 冲突一（30 秒下限）：若预设 `manual_browser_timeout=30`，`check()` 在 `fetch()` 开始后 30 秒抛“人工验证等待超时”（`485–488`，循环每 0.25 秒检查）；`SPINNER_MAX_WAIT` 30 秒从 challenge 首次观测起算，加上启动/导航通常先到 30 秒；结果是**超时消息先于停滞消息**，且 12 秒窗口/30 秒上限没有足够预算。163-A“未验证/取舍”已提示此风险，代码仍未对齐。
- 冲突二（12 秒停滞早于倒计时）：默认 180 秒时，持续无控件转圈在第 12 秒左右抛停滞错误并删除会话，而 `expires_at` 还有约 168 秒。前端 `sessionPhase` 只在 `expires_at` 已过时才判 `expired`（`model.ts:65–69`），所以该会话消失会被归类为 `ended`（见 3.3），不是停滞；任务/发现页看到的原因也不同。
- 冲突三（首帧与交互预算）：浏览器首次 noVNC 打开实测 15,166 ms（cross §8），之外还有人工等待前的浏览器启动/加载时间；这些时间全部扣减同一个 `expires_at`。最小 30 秒配置下，即使用户在 `waiting` 出现后立刻点开，可能只剩十余秒甚至更少。
- 发现页额外冲突：`RANKING_VERIFICATION_TTL=300`（`discovery_api.py:101`）；`_run_verification` 只要 `status()` 中看到本 scope 的任意会话（包括 `queued`/`opening`）就写入 `session_id` 并把记录置 `verifying`（`799–805,823–825`），前端把 `waiting`/`verifying` 一律显示“验证窗口已就绪”并允许“在验证中心打开”（`VerificationNotice.tsx:89–107`）。但实际 session 可能还在 `opening`/`queued`，中心不会显示桌面；这同时是进度误报和倒计时/就绪状态冲突。
- 次要错误映射：`BrowserManager.result()` 在 job 过期时弹出并抛“人工验证请求不存在、已过期或任务不匹配”（`465–471`）；worker 的 `manual_solve` 经 `_service_call` 收到 HTTP 404 时只得到 `FlareSolverr 服务 HTTP 404，请检查地址和容器状态`（`flaresolverr.py:90–119`），会把人工等待过期误报成 FlareSolverr 服务故障；发现页直接用 `manager.result()` 则按“过期”关键字映射，路径不一致。

### 3.3 状态消失被误报“结束”

**结论：后端没有终态条目；前端靠快照差分猜测 `expired/cancelled/ended`，导致停滞、连接失败、浏览器错误、自然成功都被统一成“会话已结束”。**

- 后端 `finally` 立即删除请求（`browser_manager.py:564–567`），`status()` 只列活动请求（`375–378`）；错误只在内部 job result 和任务日志里，管理员会话列表拿不到终态或原因。
- 前端 `sessionEvents()` 规则（`model.ts:164–180`，`eventLabels` 197–201）：
  - 本地 `cancelled` 集合里有该 id → `cancelled`（“已跳过，仅结束此来源的验证”）；
  - `expires_at <= now` → `expired`；
  - 其余一律 `ended`（“会话已结束，结果以原操作日志为准”）。
- 具体误报路径：
  - 停滞（12 秒）、连接异常（4 秒读失败/`driver.get` 异常）、浏览器启动失败、跨站跳转等都在 `expires_at` 之前消失，均显示“已结束”，而不是失败或停滞原因。
  - 自然成功也在未到 `expires_at` 时消失，同样显示“已结束”；若会话在两次轮询之间完成/失败，`previous` 里没有它，连事件都不会生成。
  - `markManualSessionCancelled` 只在中心自己的 `useSkipManualSession` 成功时调用（`hooks.ts:46–55`、`ManualVerificationCenter.tsx:34`）。任务详情面板的“跳过本站验证”使用独立 mutation（`ManualVerification.tsx:30–33`），发现页“取消验证”调用的是 `/api/discovery/rankings/verification/{id}`（`VerificationNotice.tsx:49–57`，后端 `discovery_api.py:907–910` 调 `manager.cancel`）；这两条路径都没有告诉中心“这是取消”，中心会把它们误报成 `ended`/`expired`。
  - 任务详情面板会话消失后若没有 notice，整个 `ManualVerificationPanel` 返回 `null`（`ManualVerification.tsx:48`），只在 `sessionEnded` 时触发一次 `refresh()`（24–28）；面板本身不显示终态/原因。
  - 发现页虽保留终态 `done/expired/cancelled/failed`（`discovery_api.py:754–762`，`VerificationNotice.tsx:10–18`），但 `_verification_failure()` 只识别取消/超时/过期/登录/空页/权限/跳转（`discovery_api.py:705–721`），停滞文案（如“安全验证一直停在…没有可操作控件”）和连接异常/浏览器启动失败均落到 `failed/verify_failed`，前端只显示“验证未完成，旧榜单保持不变”，丢失具体原因。
- 与 777e 日志的关系：该历史日志中人工等待 45 秒后会话错误消失，但任务因其他来源成功继续并在 2 分钟后成功；这正说明“会话消失”既不能推出任务失败，也不能推出任务成功，当前前端缺少终态和原因字段。

### 3.4 noVNC 首帧前终态

**结论：后端在 `ensure_desktop` 后不再复核权限，前端以 iframe `onLoad` 冒充桌面就绪；会话在首帧前结束（成功/停滞/连接失败/取消/过期）时只表现为 iframe 卸载或 noVNC 自动重连，没有终态提示。**

- 后端连接路径（`vnc_proxy.py:104–156`）：
  - 入口检查 `allowed()` → `hub.claim(session_id, websocket)` → 复核 → `await ensure_desktop()`（默认 12 秒，控制端 `ensure_vnc` 启动 x11vnc 默认上限 8 秒，`browser_manager.py:600–602,699–706`）→ 连接 5900 → `websocket.accept()`。
  - `ensure_desktop()` 之后、`accept()` 之前没有再检查 `allowed()`。若会话在 x11vnc 启动/首帧前已结束，仍会继续连接并 accept，然后由 `outbound/watch` 每 0.2 秒发现 `usable()` 为假才关闭 1008（`vnc_proxy.py:125–153`）；`hub.revoke` 在 `browser_manager` 的 finally/取消/关闭路径触发（`browser_manager.py:394–400,568`）。
- 首帧耗时：真实容器首次打开到 canvas 有像素 **15,166 ms**（cross §8；含 x11vnc 冷启动、noVNC 握手与 iframe），重开/切换 35–3,046 ms，刷新重连 513 ms。
- 前端 `ManualDesktopFrame.tsx`：
  - 先 HEAD `/google-browser/vnc.html`，再挂 iframe；`slow` 定时器默认 **8,000 ms**（12、37–41）；真实首次打开 15 秒，因此正常首次打开也必然弹出“远程桌面加载较慢。验证仍在后台等待”，即使验证可能已经结束。
  - `onLoad` 仅表示 iframe 文档加载完成，不代表 RFB 握手或首帧（54–62）；收到 `onLoad` 就清除加载状态，无法识别 noVNC 卡在连接/首帧前。
  - `desktopUrl()` 固定 `autoconnect=true&reconnect=true&reconnect_delay=1500`（`model.ts:146–154`）。会话结束后 WebSocket 返回 1008/1011，noVNC 会自行反复重连；`ManualDesktopFrame` 没有 WebSocket 关闭/错误态，也没有“会话已结束”的处理，直到中心下一次 2 秒轮询删除会话并卸载 iframe。
  - 会话在等待/首帧期间变为终态时：中心 `selected` 变空或 `desktopActive=false`，直接切回占位“选择一个等待中的会话”（`ManualVerificationCenter.tsx:114–116,171–179`）；60 秒事件仍只显示“已结束”。任务详情 iframe 更是只随 dialog 关闭（`ManualVerification.tsx:44–45,67–72`），无加载/重连/终态 UI。
- 因此，**首帧前终态**的实际用户表现是：要么 never-mounted（`opening` 阶段不允许 viewer），要么 iframe 短暂出现后消失/停在内部重连界面；没有“验证已完成/失败/超时/站点停滞”的明确画面。

### 3.5 重试与恢复路径

- 任务级预算：每 scope `max_attempts=2`（`browser_manager.py:357–365`），每次 `start()` 在领取任务前就 `attempts += 1`（440–456）；首次人工请求启动时即开始总预算 `2*(manual_timeout+5)`（450–452）。排队时间计入总预算，停滞/连接失败也消耗一次额度。
- 验证后原操作恢复（现有正向路径）：
  - `manual_solve` 拿到最终 HTML 后返回给原解析器，并设置线程局部 `_manual_state.verified = (token, host)`（`flaresolverr.py:188–231`）。
  - `manual_page` 在同一 token/host 后续页面请求时直接再次走 `manual_solve`（`flaresolverr.py:240–244`），而 `BrowserManager.fetch` 按 `(scope, host, proxy, cookie 指纹)` 复用 driver（`browser_manager.py:495–508`）；成功后保留 driver 60 秒（572–573），失败/撤销/取消则关闭（570）。
  - 发现页验证成功通过 `_complete_verification` 写入验证页，前端 `onDone` 触发精确查询失效并恢复原榜单；`settleRankingVerification` 在正常榜单恢复时单次退休等待（已由 163-C 覆盖）。`VerificationNotice` 有 `failed/expired` 的“重新验证”按钮（`VerificationNotice.tsx:110–111`）。
- 恢复/重试缺口：
  - 同主机后续页面（如搜索页成功后的详情页）也调用 `manual_solve`，会消耗第二次 attempts；若第一次是搜索页成功、第二次详情页停滞/连接失败，已无第三次额度，只能重新开始整个任务。若首次就失败，只剩一次重试。
  - 任务面板只有“跳过本站验证”，没有停滞/连接/浏览器失败后的“重试本站验证”；失败后会话消失、面板隐藏（`ManualVerification.tsx:48,57–63`），需重新提交任务才能获得新 scope/额度。发现页虽有“重新验证”，但每次 POST 新建随机 scope（`discovery_api.py:869–872`），旧记录要等 1 小时清理，且失败原因被泛化（见 3.3）。
  - `_manual_state` 是 `threading.local()`，不是 context/请求局部（`flaresolverr.py:19,227,240–244`）；同任务后续页面若由另一线程发起，已恢复标记不可见，会重新走普通 HTTP/再次触发验证。这一跨线程行为未验证。
  - worker 的 `manual_solve` 轮询遇到 result 404 会得到 FlareSolverr 服务 HTTP 404 的误导错误（见 3.2），不是可重试/过期提示。

## 4. 四类场景对照

| 场景 | 代码路径与观测 | 用户看到 / 终态 | 判定 |
|---|---|---|---|
| 慢加载转交互 | challenge 页 `readyState` 未完成或内容/资源变化时 `_PageWatch` 返回 `loading`，状态 `opening`；出现可见按钮/可交互 captcha iframe 后变为 `interactive` → `waiting`（`browser_manager.py:242–269,552–559`）。163-A 测试有转圈→交互用例；真实慢加载耗时无专门生产日志。 | `opening` 期间无法打开 viewer，只显示“正在打开浏览器/查看进度”；变为 `waiting` 后才可打开，但倒计时已从 fetch 起点消耗；首帧仍需约 15 秒。 | 交互判定逻辑基本正确；**代码缺陷**在 `opening` 文案/进度、viewer 阻断和时钟起点；站点慢是**站点/网络行为**。 |
| 持续转圈 | challenge + `readyState=complete` + 无可见控件 + 12 秒不变 → `stalled`；持续变化超过 30 秒 → `stalled`；空页 6 秒 → `empty-stalled`（`browser_manager.py:148–151,242–276`）。163-A 真实 f101w 只读观测：页面约 3 秒稳定、无可见控件、challenge 资源 200、总耗时 35.1 秒后报停滞；163-README 记录 f101w 时间线仅 `opening`。 | 后端返回明确停滞/空页文案并释放桌面；但管理员中心会话在 `expires_at` 前消失 → 显示“已结束”；发现页映射为泛化“验证未完成”；30 秒下限预设会先报“等待超时”。 | 无控件转圈是**站点行为**（不能自动解题）；12/30 秒窗口、30 秒超时竞争、终态丢失是**代码缺陷**；12 秒阈值对“之后才出现控件”的站点存在误杀风险。 |
| 自然成功 | 无 `page_problem` 直接返回 200（`browser_manager.py:547–551`）；挑战页若在 `opening` 期间自动完成同样直接返回。777e 历史日志的最终刮削成功来自其他来源；5fa9 日志为 FlareSolverr 自动成功后继续解析；163 真实 JavDB 页面经 `BrowserManager.fetch` 200/60 条，状态仅 `opening`。 | 会话在未进入 `waiting` 或刚消失时被移除；若曾出现在列表中，中心标记“已结束”；不显示“站点验证已通过/操作已继续”，操作结果以任务日志/发现页刷新为准。 | 站点自动通过是**站点行为**；前端缺少成功终态/恢复反馈、`opening` 不可见是**代码缺陷**。 |
| 连接失败 | `driver.get` 非 Timeout 异常 → `无法打开 <site>，浏览器连接异常（<Type>）`（511–515）；读页连续 4 秒失败 → `无法读取…连接可能已中断`（527–535）；`empty-stalled` 6 秒 → `长时间没有返回页面内容，可能连接异常`（556–558）；其他异常统一 `人工验证浏览器启动或操作失败…` 且 `from None` 丢弃原因（561–563）。777e 历史日志正是最后一条通用文案（45 秒后），任务最终由其他来源成功。 | 会话消失；中心按 `ended` 显示；发现页显示“验证未完成”；真实原因只在任务日志的 SiteBlocked/堆栈，甚至被通用文案吞掉。 | 浏览器/代理/网络断开是**环境/站点行为**；通用异常吞因、6 秒空页阈值可能把慢站点误标连接异常、终态缺失是**代码缺陷**。 |

## 5. 最小修复建议

按“缩短首帧、明确进度/终态、可重试、验证后恢复原操作”分组；均是在 `bc9cce4e` 上的最小改动方向，本次未实施。

### 5.1 缩短首帧（不增加常驻 VNC 成本）

1. **提前预热 x11vnc**：`DesktopSupervisor` 当前首次 viewer 连接才启动 x11vnc（`browser_manager.py:699–706`、`vnc_proxy.py:116`），首次打开实测 15,166 ms（`docs/superpowers/reports/2026-12-13-cross/README.md` §8）。在会话进入 `waiting`（或选定 `waiting` 会话前）通过现有 control socket 触发一次 `vnc-start`，让 x11vnc 启动与用户看到提示/点击重叠；保留 `vnc_idle=600` 的空闲回收。需先测量 15.2 秒中 x11vnc 启动、noVNC 握手、Playwright/CPU 的占比，再决定是否还要调整。
2. **对齐前端就绪判定**：`ManualDesktopFrame` 默认 `timeoutMs=8_000` 低于实测首次打开 15 秒（`ManualDesktopFrame.tsx:12,37–41`），应改为按实测 p95 设定（如 ≥20 秒）或从会话进入 `waiting` 时开始计时；不要用 iframe `onLoad` 当作 RFB 首帧，至少增加 WebSocket 断开/连接超时后的明确状态，避免“验证仍在后台等待”的误导。任务详情 iframe 也应使用同一组件而不是裸 iframe（`ManualVerification.tsx:71`）。

### 5.2 明确进度与终态

1. **拆分 `opening` 子状态并修正复用路径**：把启动 driver、加载站点、等待站点验证、等待人工操作分开（至少新增 `launching`/`loading` 或 `opening_kind`）；复用 driver 路径也要在获取 operation 后置为 `opening`/实际状态，不能保持 `queued`（`browser_manager.py:496–507`）。若产品仍坚持“只有 `waiting` 可接管桌面”，中心应显示真实阶段与剩余预算，不再把 `opening` 按钮写成“查看进度”却不给进度；若允许观察加载，可在 driver 已存在且会话持有桌面时允许 viewer 只读附着（需要同步修改 `browser_active` 契约与测试）。
2. **保留短期终态记录与原因**：`requests.pop` 后保留 60 秒终态（字段含 `status/outcome/error_code/safe_message`），`GET /api/manual-browser` 继续返回活动与终态；或增加只读历史接口。`manual_solve`/任务日志使用同一 `error_code`（`stalled/empty/connection/browser_start/timeout/cancelled/redirect/success`）。
3. **停止吞原因与泛化映射**：`browser_manager.py:561–563` 的通用异常应保留异常类型和安全原因；`discovery_api.py:705–721` 增加“停滞/没有可操作控件”“连接/无法读取/无法打开”“浏览器启动”映射，发现页终态文案显示具体原因；任务面板在会话消失时读取终态并显示，不再只消失。
4. **统一时钟**：让倒计时与停滞/读页/连接窗口使用同一基准，或明确区分“总等待预算”和“进入 `waiting` 后的操作预算”；保证 `SPINNER_MAX_WAIT + 启动/导航 < manual_timeout`，至少在 `manual_timeout=30` 时让停滞原因优先于通用超时。前端 `sessionEvents` 应优先消费服务端终态原因，取消路径（中心跳过、任务面板跳过、发现页取消）统一写入 `cancelled` 标记，缺失时不再用 `expires_at` 猜测后统一标成 `ended`。

### 5.3 可重试

1. 为任务级会话增加“重试本站验证”（中心与 `ManualVerificationPanel`），在停滞、空页、连接异常、浏览器启动失败后允许一次有界重试，而不是只能跳过或重新提交整个任务；重试复用该任务预算并明确剩余次数。
2. 区分“同任务同主机后续页面”与“失败重试”的额度：后续页面（搜索→详情）由 `manual_page` 复用浏览器时不应挤占唯一的失败重试额度，或把 `max_attempts` 改为按首次验证尝试计数/在配置中可见。
3. `manual_solve` 轮询结果 404 时解析为人工验证过期/任务已结束，而非 `FlareSolverr 服务 HTTP 404`（`flaresolverr.py:104–119,210–213`）；发现页重试继续使用独立 scope，但保留具体失败原因，避免把停滞/连接失败只显示为泛化 `verify_failed`。

### 5.4 验证后恢复原操作

1. 保持现有“验证返回 HTML → 原解析器继续 → 同 task/host 复用浏览器读取后续页”的路径，不导出验证 Cookie；把 `_manual_state` 从 `threading.local()` 改为与 `use_manual_browser` 一致的 `contextvars`/请求作用域，或在每条爬虫线程显式传递已验证状态，避免线程切换后恢复丢失。
2. 任务详情在会话结束（成功或失败）后等待/读取任务终态与日志再刷新，避免 `close_scope` 先于任务状态落盘导致一次刷新读到旧 `running`；发现页保持 163-C 的 `cancelQueries + 精确键失效` 与单次 `settleRankingVerification`，并在终态失败时保留“重新验证”入口（已存在）。
3. 保留成功后的 60 秒 driver 复用与失败/取消/过期关闭语义；验证成功后若后续页面再次遇到挑战，应在新预算内重新进入可重试路径，而不是直接返回已耗尽额度错误。

### 5.5 noVNC 首帧前终态的最小补丁

- `vnc_proxy.forward_vnc` 在 `await ensure_desktop()` 返回后、连接 VNC/`accept()` 前再次检查 `allowed()`；若会话已终态，直接关闭并记录原因（`vnc_proxy.py:116–123`）。
- 前端在会话终态时立即卸载 iframe 并显示“验证已完成/失败原因/已超时”，而不是等待下一次轮询后显示空白占位；关闭 `reconnect` 自动重连或把自动重连限制在会话仍 `waiting` 时；iframe 加载不应清除“首次桌面尚未就绪”状态。

## 6. 未验证 / 边界

- **未取得升级后的人工验证现场日志**：当前容器 2026-12-14 23:44 CST 启动，`task-logs` 最新文件为升级前；容器 stdout 位于 NAS 非共享路径，本次未读取（也未通过 trim-cli 绕过脱敏 URL）。报告中的 777e 日志是历史生产日志，不能证明 `bc9cce4e` 下同一堆栈仍会复现通用启动错误（该版本已增加读页 4 秒宽限与 `driver.get` 分类）。
- **未在真实浏览器中人工操作 noVNC**：首帧 15,166 ms 来自 cross 报告的真实容器 CI 证据；本次未重新测量 x11vnc 启动、noVNC 握手、Playwright 各段耗时，也未实测首帧前终态、noVNC 自动重连次数。
- **未验证真实 Cloudflare/Turnstile 交互**：持续转圈/慢加载转交互/自然成功/连接失败的四类场景证据来自源码、既有 163 只读证据与 777e/5fa9 日志；未运行真实站点人工验证，无法判断所有站点在 12 秒内是否会出现控件，也无法证明跨域 captcha iframe 内部可操作性。
- **未验证跨线程恢复**：`_manual_state` 的线程局部行为只做代码核对，未构造跨线程爬虫请求；未验证真实 NAS 上的多任务并发、浏览器复用 60 秒回收与重启恢复。
- **未改代码、未跑测试**：本次仅只读代码核对、只读 NAS 版本/日志核对并输出本报告；修复建议需另行实现并做定向回归（至少覆盖 `opening` viewer 契约、29/30 秒超时竞争、停滞终态展示、跳过/取消分类、首帧前终态、二次人工请求预算、跨线程恢复）。
