# 191 · P3b-manager — Go 浏览器 Manager 核心

基线 `origin/go-full@e14d90b5`；已 merge `origin/go-full=9f9fcf47`（上游 W-int 基线编译修复 + provider wiring，
merge commit `3e284e89`，无冲突）。分支 `cruz0407/191-p3b`。模型 `ali/qwen4-max`。
范围：仅 `go/internal/browser/`（新包）+ 其测试；为引入 rod 驱动对 `go/go.mod`/`go/go.sum`
做了最小依赖增补。**未改 wire/sidecar 内部**——本包实现 `sidecar.BrowserBackend` 接口，
由协调者 P3 接线按 `JAVSP_BROWSER_ENGINE` 选择。Linux/Xvfb/subreaper/NAS A/B 留 P3b-linux。

## 1. 交付物

`go/internal/browser/`（19 个 `.go`，约 5.4k 行，含测试）：

| 文件 | 职责 | 移植来源 |
|---|---|---|
| `manager.go` | `Manager` 实现 `sidecar.BrowserBackend`；scope/job/session/terminal 记账、`RegisterScope`、`Start/Result/Status/Cancel/Refresh/Extend/BrowserActive/CloseScope/Shutdown`、空闲复用 | `browser_manager.py:BrowserManager` |
| `fetch.go` | 会话读取循环：operation 单浏览器槽 + 桌面租约获取、cookie 注入、导航、PageWatch 判定、人工兜底、终态 | `browser_manager.py:fetch` |
| `pagewatch.go` | `PageWatch`（时钟注入）+ `PageState` + `PageStateJS`/`PasswordProbeJS` | `_PageWatch`/`_PAGE_STATE_JS`/`_PASSWORD_PROBE_JS` |
| `pageproblem.go` | `PageProblem` + 静态 `_PasswordProbe`（x/net/html 分词）+ `LOGIN_PATHS` | `page_problem`/`_PasswordProbe`/`_hidden_by_declaration` |
| `cookies.go` | `CookieAllowed`/`CookieKey`/`CDPCookieParams`/`AllowedCookieParams` + Python 真值/str/float 语义 | `_browser_cookie_allowed`/`_cookie_key`/`_cdp_cookie_params` |
| `driver.go` | `Driver`/`Session` 接口、`CookieParam`/`LaunchConfig`、`sessionStop`、错误码映射、冻结文案 | `_SessionStop`/`_value_error_code` |
| `rod.go` | rod 驱动：净化 flags、`NoDefaultDevice`、zh-CN UA+`userAgentMetadata`、STEALTH_JS、CDP `Network.setCookie` | browserspike `rod.go`（P3a 胜者） |
| `stealth.go`/`platform.go` | STEALTH_JS 模板 + 平台指纹/UA profile/版本探测 | browserspike（源自 `browser_stealth.py`） |
| `lease.go` | `DesktopLease`：`LocalLease`（进程内）+ `XDesktopLease`（`/tmp/javsp-xdesktop.sock` `browser-acquire/release`） | 研究 §4.7 跨进程桌面租约 |
| `engine.go` | `EngineFromEnv`/`GoEngineEnabled`（默认 `python`） | 回退开关 |

## 2. 冻结常量（只复用 sidecar，不新造）

`150/6/4/120/240/120/30` 全部取自 `sidecar.ChallengeNoProgressWindow / EmptyStallAfter /
ReadFailureGrace / SessionExtensionSeconds / SessionExtensionLimit / ManualFallbackSeconds /
ManualFallbackMinBudget`；`MaxJobs=32 / MaxAttempts=2 / TokenTTL=24h / TerminalTTL=60s /
TerminalLimit=64`  likewise。`TestFrozenConstants` 断言这些值不漂移。错误码取值限定在
`discovery.browserErrorCodes` 集合（`stalled/empty_stalled/connection_lost/navigation_failed/
browser_start/browser_error/redirect/page_too_large/timeout/cancelled/scope_closed`），未新增。

## 3. 关键语义对齐

- **PageWatch**：signature=(ready,title,text,resources,interactive) 变化即刷新 `changedAt`；
  challenge 无 live probe→interactive、interactive→interactive、未完成→loading、到 deadline→manual、
  仍在推进（`now-changedAt<150` 或 `now-challengeSince<150` 或 `deadline-now<150`）→loading、否则 stalled；
  login 清 challenge/empty；empty 满 6s→empty-stalled；未知 problem 保守 interactive。
  `ReadFailed` 4s 宽限、`ReadOK` 清零、`Reset(keepChallenge)`。
- **page_problem**：登录路径集合→login；`discovery.IsChallengePage` 或 `<title>…attention required`→challenge；
  空/非 http(s)/`<title>privacy error`→empty；live DOM password 探针（出错→login 保持等待）或静态探针→login。
  静态探针跳过 script/style/template/noscript、hidden/inert/aria-hidden/inline 隐藏与隐藏祖先。
- **读取循环**：导航 15s 超时非致命；refresh 事件→opening→Reload→`Reset`；读失败先 `check()` 再按 4s 宽限判
  connection_lost；最终 host 不一致或带 userinfo→redirect；无问题且 >12MiB→page_too_large，否则 ready+`{status:200,url,response}`；
  manual/empty-stalled/interactive/stalled 分支与人工兜底（一次性 +120s，同步延长 session/scope/job）与 Python 一致。
- **cookie CDP 注入**：首次导航前 `Network.setCookie`；`_cfuvid/__cf_chl*` 丢弃；`cf_clearance/__cf_bm` 仅在
  passthrough 开且为元数据 dict 时放行；域绑定（同域/父域，否则回退 host）、path 归一、secure/httpOnly/expires/sameSite
  与 Python 真值语义一致；CDP 失败降级到简化 cookie 一次，再失败按 browser_error。
- **noVNC 回调**：`Manager` 持 `DesktopRevoker`（`*sidecar.DesktopHub` 满足），会话终结/取消/scope 关闭/shutdown
  调 `Revoke(sessionID)`；`Status` 行含 `_PUBLIC_FIELDS` 全字段，`viewable/needs_interaction/BrowserActive` 与
  `_viewable_locked`/`browser_active` 对齐，供现有 `DesktopHandler`/`ControlHandler` 直接复用。
- **跨进程桌面租约**：`XDesktopLease` 走 supervisor 控制 socket，租约绑定连接（进程崩溃自动释放）；对旧 supervisor
  返回 `ErrLeaseUnsupported`，Manager **响亮失败**（browser_start）而非与 Python Google 浏览器串屏。supervisor 侧
  `browser-acquire/browser-release` 命令是 P3b-linux 集成点。
- **rod 驱动**：剥离 `--enable-automation`/`--disable-site-isolation-trials`/`--no-startup-window`，保留
  `--disable-features=TranslateUI`；`NoDefaultDevice` + 显式 `Emulation.setUserAgentOverride`（zh-CN、
  `userAgentMetadata` 取 live `navigator.userAgentData`，回退按 Chromium 版本构造）；首次导航前装 STEALTH_JS；
  headed（继承容器 `DISPLAY`），不用 headless。

## 4. 默认回退不变

`EngineFromEnv()` 默认返回 `python`；本包不自行切换引擎、不改 wire/main。`sidecar.HTTPBrowserBackend`
与 Python bridge 契约原样保留，P3 接线只需把 `app.browserBackend` 在 `JAVSP_BROWSER_ENGINE=go` 时换成本包 `Manager`。
`Manager` 可选 `Scopes *sidecar.ScopeManager`：挂载后接受 sidecar token 且 `Start` **不重复** BeginJob 的
预算/次数记账（`TestAttachedScopeManagerNoDoubleAccounting` 验证 attempts 不被二次扣减/回退）。

## 5. 测试（零外网）

fake `Driver`/`Session` + 本地 `httptest` 挑战页（前 N 次返回 Cloudflare 挑战、之后返回真实页）。覆盖：
PageWatch 全分支与常量、page_problem/静态 password 探针（含 JavDB 关闭 modal）、cookie 过滤/域绑定/元数据/Key、
RegisterScope 钳制与重发、Start 预算/次数/MaxJobs、Result 校验与过期、Cancel/Refresh/Extend(120/240 上限)、
CloseScope/Shutdown、redirect/page_too_large/导航超时非致命/读失败宽限与瞬态、empty_stalled、challenge
stalled→waiting、progress 永不提示、人工兜底一次性 +120、小预算不兜底、已提示不自动延期、空闲复用/单浏览器排队、
挂载 ScopeManager 不双扣、租约不支持响亮失败、工厂错误码、XDesktopLease 协议（net.Pipe）、rod flags 净化、
UA/profile/STEALTH 渲染、本地挑战页 markup-only/auto-solving/waiting→cancel/scope-close 端到端。

## 6. 验证结果（本机 Windows，go1.22.12；merge origin/go-full=9f9fcf47 后）

本分支已 `git fetch` + `merge origin/go-full`（merge commit `3e284e89`，无冲突），带入上游 W-int 的基线编译修复
与 provider wiring。merge 后整模块全绿：

- `go build ./...`：**绿**（exit 0）。
- `go vet ./...`：**绿**（exit 0）。
- `go test ./...`：**全部 ok**（含 `crawler/sites`、`crawlone`、`wire`、`browser`；exit 0）。
- `GOOS=linux GOARCH=amd64 go build ./...`：**绿**（exit 0）。
- `go test -count=1 ./internal/browser/`：**ok**（9.29s，无缓存复跑；此前 `-count=3` 亦无 flake）。
- `GOOS=linux GOARCH=amd64 go vet ./internal/browser/`：绿。
- `-race` 本机不可用（无 C 编译器，cgo 关闭）；竞态检测留 P3b-linux 在 Linux 跑。

## 7. 基线预存缺陷——已由上游 W-int 修复（本分支未越界）

pristine `e14d90b5` 的 `go/internal/crawler/sites` 曾**无法编译**：P1 合并带入的 `helpers.go` 与 P2 的 `common.go`
重复声明 `firstDirectText/tailText/normalizeSpace/strftimeToMinutes`（xhtml.Node 版 vs goquery.Selection 版）且调用点
签名不匹配。该缺陷在本任务开始前即存在、与本任务无关。**协调者裁决：不越界修**——上游 W-int 已以零语义机械改名
修复（`12cd1016`）并合入 `origin/go-full=9f9fcf47`。本分支据此 `fetch`+`merge origin/go-full`（`3e284e89`），
merge 后整模块 `go build ./...`/`go test ./...` 全绿（见 §6）。本任务**未重复改名、未动 wire/sidecar/crawler**；
相对 `origin/go-full` 的增量严格为 `go/internal/browser/`（含测试与本报告）+ `go.mod`/`go.sum` 的 rod 依赖。

## 8. 留 P3b-linux

Linux/Xvfb headed 真机、`Setpgid/Pdeathsig` + `PR_SET_CHILD_SUBREAPER`/wait4 回收、临时 profile 清理压测、
supervisor 侧 `browser-acquire/browser-release` 命令、`-race`、NAS A/B（f101w/javlibrary/javdb 对照）与 48h 泄漏。