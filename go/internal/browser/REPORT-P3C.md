# 191 · P3c — Go 浏览器引擎接线 + head-only 验收门 2 兜底

基线 `origin/go-full@891aba1c`（含 P3b-linux）。分支 `cruz0407/191-p3c`。
模型 `ali/qwen4-max`（百炼）。依据 `go/internal/browser/REPORT.md`（P3b-linux）§5/§8 与
`docs/reports/191-study-antibot.md` §5.2 验收门 2。范围：`go/internal/wire/app.go` 接线、
`go/internal/browser/`（内容兜底 + 终态 reason 对齐）、测试、CI、报告。
**未改 sites/provider 解析，未改 sidecar/discovery/verif 包内部**——discovery/verif 经
wire 注入的同一 `sidecar.BrowserBackend` 消费 Go 引擎；默认引擎仍 `python`，一键回退。

**结论（TL;DR）**：
1. **接线完成**：`JAVSP_BROWSER_ENGINE=go` 时 `wire.New` 以 `browser.Manager`（rod）替换
   `HTTPBrowserBackend`，单交换点覆盖全部四个消费面（verif/discovery 验证、Python/Go
   sidecar 的 internal fetch/result 回调、admin 控制、noVNC desktop）；sidecar token 单扣
   （`AttachScopes`），默认 python 路径逐字节不变；`App.Close` 收浏览器。
2. **f101w Go 0/3 根因修复**：验收门 2 内容兜底落地——`page_problem`-clean 但 head-only
   骨架（无 body 内容）不判 done，继续重读直到 body 物化或会话 deadline；零外网单测用
   P3b-linux CI 取证骨架 fixture 锁定（不判 done / deadline timeout / 诊断开关）。
3. **租约复核**：supervisor `browser-acquire/browser-release` 协议与 Go 客户端逐字对齐；
   wire 路径默认租约（`DefaultDesktopLease`）在控制 socket 存在时走 `XDesktopLease`，
   新增 e2e 单测证明 fetch 全程真实 acquire/release（非仅 abrun harness）。
4. **顺带修复移植 parity 缺口**（新测试暴露）：非取消失败的终态 `terminal_reason` 原一律
   落 `browser_error`，现对齐 Python `_SessionStop.reason`/`_value_error_code`。
5. **CI A/B 复跑（run 50055303561 双 job 全绿）**：**f101w Go 0/3 → 3/3**（20/20 卡，
   24.6-29.5KB 真页，4.58s 快于 Python 5.94s）；javlibrary 双臂对称 0/3（240s timeout）
   = IAD 数据中心出口不可过（如实记录，非 Go 缺陷）；javdb 对照双臂 3/3；全部 18 轮
   残留 0/僵尸 0。验收门 1（B≥A-1）本出口成立。前后对照见 §6。

## 1. 交付物

| 文件 | 职责 |
|---|---|
| `go/internal/wire/app.go`（改） | 引擎开关：`browser.EngineFromEnv()`=go → `browser.New`（Port/Scheme/Hub=DesktopHub，Lease 缺省=supervisor socket）替换 backend；`AttachScopes` 回挂 sidecar token 注册表；`closers` 追加 `mgr.Shutdown`；`App.BrowserEngine` 可观测字段 |
| `go/internal/browser/content.go`（新） | `pageContentReady`（x/net/html 分词：body 内容元素/非空文本才算物化；head 元数据与 script/style/template/noscript 不算）+ `contentGateEnabled`（`JAVSP_BROWSER_CONTENT_GATE` 默认开，off/0/false/no 关） |
| `go/internal/browser/fetch.go`（改） | 读取循环 clean 分支加内容兜底：骨架不判 done，按 loading 相位继续重读（250ms）直到内容或 deadline；终态 reason 对齐 Python except 臂（`_SessionStop.reason`/`_value_error_code`） |
| `go/internal/browser/manager.go`（改） | `Config.ContentGate *bool`（测试/诊断覆写）；`AttachScopes`（wire 先建 ScopeManager 再回挂，避免构造循环依赖） |
| `go/internal/browser/headonly_test.go`（新） | 零外网单测：CI 骨架 fixture 内容边界表、骨架→真页不判 done、永久骨架 deadline timeout（绝不返回骨架）、legacy 开关复现 0/3 根因、默认租约 supervisor acquire/release e2e（AF_UNIX）、fixture 与取证文件一致性 |
| `go/internal/wire/browserengine_test.go`（新） | wire 级零外网单测：默认 python（nil/HTTP bridge）、go 引擎替换 bridge、sidecar token→internal fetch→Manager 单扣+响亮 browser_start、默认租约跨进程 acquire/release、discovery 验证流 202→failed/browser_start、一键回退 |
| `.github/workflows/browser-linux.yml`（改） | push 触发分支加 `cruz0407/191-p3c`；paths 加 `go/internal/{wire,discovery,verif}/**`；A/B 复跑同一协议（unit job 的 `go test ./...` 自动覆盖新测试） |
| `go/internal/browser/REPORT-P3C.md`（本文件） | 交付报告 + A/B 前后对照 |

## 2. 接线设计（任务项 1）

**单交换点**：`wire.New` 中 `app.browserBackend` 的构造处。引擎开关只在此读一次：

```go
app.BrowserEngine = browser.EngineFromEnv()        // 默认 python
if app.BrowserEngine == "go" {
    mgr := browser.New(browser.Config{Port: …, Scheme: …, Hub: app.Desktop})
    app.browserManager = mgr
    app.browserBackend = mgr                        // 替换 HTTPBrowserBackend
    app.closers = append(app.closers, mgr.Shutdown) // Close 收浏览器/租约
} else if bridgeURL := …JAVSP_MANUAL_BROWSER_URL…; bridgeURL != "" {
    app.browserBackend = &sidecar.HTTPBrowserBackend{BaseURL: bridgeURL} // 原路径不变
}
app.Scopes = sidecar.NewScopeManager(port, scheme, backend)
if app.browserManager != nil { app.browserManager.AttachScopes(app.Scopes) }
```

**四个消费面全部自动生效**（同一 backend 实例，无第二处开关）：

| 消费面 | 路径 | go 引擎行为 |
|---|---|---|
| verif/discovery 验证 | `verif.Deps.Backend` → `BrowserAdapter` → `VerificationRegistry`（榜单挑战页人工/自动验证、续页） | `Manager.Start/Result/Status/Cancel/CloseScope`；`BeginJob` 预算/次数仍由 sidecar 单扣，`Manager` external token 不重复记账（P3b `TestAttachedScopeManagerNoDoubleAccounting` + 本批 wire 测试 attempts=1 断言） |
| sidecar internal fetch | `ScopeManager.InternalFetchHandler/InternalResultHandler`（Python 抓取任务与 Go provider `crawlkit.ManualBrowser` BrowserPort 都走此 loopback 回调） | token 校验/BeginJob 不变，`backend.Start` 落 Manager；done 时 `Succeeded` 回退次数语义不变 |
| admin 控制 | `ControlHandler`（sessions/cancel/refresh/extend） | Manager 同形实现（P3b 已对齐 `_PUBLIC_FIELDS`） |
| noVNC desktop | `DesktopHandler` + `Hub: app.Desktop` | 会话终结/取消/scope 关闭 `Revoke(sessionID)`；`BrowserActive` 供桌面鉴权 |

**构造顺序**：ScopeManager 需要 backend、Manager 可选需要 Scopes——先建 Manager（无
Scopes）→ 建 ScopeManager(backend=Manager) → `AttachScopes` 回挂（mu 内写 `scopesRef`）。
不改 sidecar 一行。

**回退**：`JAVSP_BROWSER_ENGINE` 置空/`python`（默认）即回 `HTTPBrowserBackend`；
`docker-entrypoint-go.sh` 未改（bridge 进程照常起，go 引擎时无人调用，无副作用；
supervisor 先于 Go 进程起，控制 socket 就绪）。容器内只需注入/移除一个环境变量。

## 3. head-only 兜底（任务项 2，验收门 2）

**根因（P3b-linux §5.2 HTML 取证确证）**：f101w 在 load 后由站点 JS 构建 body；此前
服务器返回 ~372 字节 head-only 骨架（title/meta/favicon/CSS/jQuery loader，**无 body**）。
该页 `page_problem` 干净（有效标题、无挑战标记、非空）。rod 的 CDP 读取 ~10ms 级，
在 body 物化前命中骨架即按「首个干净页=ready」返回 done（0 解析行）；Python 的
chromedriver 往返 ~100-300ms 级恰好等到渲染完成。MSP/SJC 双出口复现 Go 0/3 vs Python 3/3。

**修复**（`fetch.go` clean 分支，`page_too_large` 检查之后）：

- `pageContentReady(html)`：分词扫描，**任一 body 内容元素或非空白文本**（显式 `<body>`
  或解析器隐含）即物化；head 元数据（title/meta/link/base）与 script/style/template/
  noscript 载荷不计。骨架（无 body）→ false；`<body>` 空/纯空白/仅 script（JS 未渲染）
  → false；真页（含小页、纯图片页、frameset）→ true。扫描遇首个内容 token 即返回，
  常态成本可忽略（12MiB 上限仍由 `page_too_large` 把守）。
- false 时**不判 done**：按 loading 相位（opening/verifying）继续 250ms 重读，直到
  内容物化（返回真页）或会话 deadline（`check()` → `timeout`，骨架绝不进结果/缓存）。
  不依赖慢读取掩盖：快读取+显式内容判定，对齐 Python「干净页即 ready」的**结果语义**
  （Python 恰好读到的就是物化页），同时把「干净页 ≠ 有内容页」的边界显式化。
- **边界**：body 已有元素结构即算物化（空容器/纯图片也算）——门区分「body 未构建」与
  「body 已存在」；行数级校验仍归 importer（`VerifiedPageRows`，allowEmpty=false），
  不在 browser 包引站点解析（范围约束）。
- **诊断开关**：`JAVSP_BROWSER_CONTENT_GATE=off`（或 `Config.ContentGate=false`）恢复
  逐字 Python 首干净页语义——可按需复现 0/3 根因做 A/B 归因（单测锁定）。默认开。
- 人工兜底语义不变：仅 challenge 触发一次性 +120s；head-only 非挑战，不提示操作员，
  直接等到内容或 deadline（f101w 实测 body 在 load 后 ~1-2s 物化，见 §6）。

**顺带 parity 修复**（新 deadline 单测暴露的预存缺口）：Python fetch 的 except 臂
`outcome_reason = exc.reason`（_SessionStop）/`_value_error_code(exc)`（ValueError），
Go 移植原将所有非取消失败的终态 `terminal_reason` 落 `browser_error`。现 defer 内按
返回错误映射（`*sessionStop.reason` / `valueErrorCode`），UI/registry 终态码与 Python
一致（timeout/stalled/empty_stalled/redirect/browser_start/…）。既有测试全绿。

## 4. 跨进程桌面租约复核（任务项 3）

- **协议逐字对齐**：supervisor（`javsp_web/browser_manager.py` DesktopSupervisor）
  `browser-acquire <owner>\n → ok|error desktop busy|error missing owner`、
  `browser-release\n → ok`（仅 holder 连接）、EOF 自动释放、旧 supervisor
  `error unknown command` → Go `ErrLeaseUnsupported` 响亮失败（不串屏）。P3b-linux
  已落地的 Python 侧本批未改。
- **go 路径生效确认**：wire 构造 Manager 不传 Lease → `DefaultDesktopLease()`：
  `JAVSP_XDESKTOP_CONTROL` 设置或 `/tmp/javsp-xdesktop.sock` 存在 → `XDesktopLease`。
  生产 entrypoint 先起 supervisor（socket 就绪）再 exec Go 二进制 → 必然命中跨进程
  租约；与 Python Google 图片浏览器（tasks.py 持同一租约）单桌面互斥。
- **新增 e2e 证据**（此前只有 abrun harness 与 net.Pipe 协议测试）：
  - `browser.TestDefaultLeaseFetchAcquiresRelease`：Config.Lease 缺省 + 真实 AF_UNIX
    fake supervisor，完整 fetch 成功 → scope close，supervisor 侧断言 acquire/release
    各 1 次。
  - `wire.TestBrowserEngineGoWiresManagerAndInternalFetch`：wire 装配的 go 引擎经
    internal fetch 触发 fetch，缺省租约同样真实 acquire/release（失败路径 closeDriver
    释放），并断言 attempts 单扣。
- CI ab job 的 abrun 臂 B 每轮 `lease_kind=xdesktop`（P3b-linux 已证，本批复跑同协议）。

## 5. 测试与验证矩阵

| 检查 | 本机 Windows（go1.26.12，GOTOOLCHAIN=local） | CI ubuntu run 50055303561（双 job success） |
|---|---|---|
| `go build ./...` | 绿 | 绿（cgo libwebp-dev） |
| `go vet ./...` | 绿 | 绿 |
| `go test -count=1 ./...`（零外网，27 个测试包） | 绿（exit 0） | 绿（Go 1.22.12，含 head-only/wire 新测试） |
| `GOOS=linux GOARCH=amd64 go build ./...` | 绿 | 绿（原生） |
| `GOOS=linux GOARCH=arm64` build（browser） | 绿 | — |
| head-only 单测（fixture 不判 done/deadline/开关） | 绿 | 绿 |
| wire 引擎开关/单扣/验证流/回退/租约 e2e | 绿 | 绿 |
| `go test -race ./internal/browser/` | 不可用（无 gcc） | **绿 13.9s** |
| Python 租约/桌面/reaping 测试 | 35 passed + 11 skipped（AF_UNIX e2e 跳过） | **46 passed + 28 subtests**（含 AF_UNIX 端到端） |
| 真机 launch/close 无残留 | —（门控跳过） | **PASS 4.90s** |
| 真机空闲 60s 关闭 | — | **PASS 62.21s** |
| 真机压测 8 轮 | — | **PASS 19.12s**：RSS 16.5→16.9MB，fd 10→10，孤儿回收 79 |
| 真机取消收树 | — | **PASS 2.18s** |
| 真机 A/B 3 站×3 轮×2 臂 | — | 协议完成，数字见 §6 |

说明：全量首跑曾遇 `aichat.TestSSEStreamingProgressPersistedAndRedacted` 10min 超时
（httptest Close 阻塞，负载型 flake，与本批改动无关——aichat 未被触碰）；单独复跑与
随后两次全量均绿。`-race` 与真机门控测试按 P3b-linux 惯例留 CI Linux。

## 6. A/B 前后对照（CI browser-linux ab job，同协议：3 站×3 轮×2 臂、交替臂序、每轮新 profile、timeout=120s+120s 人工兜底、结构化判定）

**前（P3b-linux，修复前）**——run 50031768549（MSP 出口）/ 50038973383（SJC 出口），
Google Chrome 159，Xvfb headed，详见 `REPORT.md` §5：

| 站点 | Python UC | Go rod（修复前） | 归因 |
|---|---|---|---|
| f101w | 3/3（5.0-5.5s） | **0/3**（done 但 372B head-only 骨架，结构 0） | 快读取时序缺陷（本批修复对象） |
| javlibrary | 0/3（240s timeout） | 0/3（240s timeout） | 数据中心出口不可过（双臂对称，研究 §6 风险行） |
| javdb（对照） | 3/3 | 3/3 | 普通 200 站无回归 |

**后（本批，内容兜底开启）**——run **50055303561**（双 job success；ubuntu-latest，
Xvfb :99，Google Chrome **159.0.8154.107** headed + 同版 UC chromedriver，Go 1.22.12，
Python 3.12）。出口起止一致：`ip=172.203.253.193 colo=IAD loc=US`（第三个 Azure 数据中心
runner）；f101w/javlibrary 全部 cf-ray `-IAD`（javdb 边缘 `-EWR`，对照 200 不受影响）。
原始数据：`go/internal/browser/ci-evidence/p3c/ab-results.json`（+ ab-job.log/unit-job.log）。

| 站点 | 臂 | 通过 | 平均耗时 | 平均峰值 RSS | 轮后残留/僵尸 |
|---|---|---|---|---|---|
| f101w | Python UC | 3/3 | 5.94s | 1684MB | 0 / 0 |
| f101w | Go rod（兜底后） | **3/3（修复前 0/3）** | **4.58s** | 1955MB | 0 / 0 |
| javlibrary | Python UC | 0/3（timeout×3） | 240.4s | 2409MB | 0 / 0 |
| javlibrary | Go rod | 0/3（timeout×3） | 240.4s | 2730MB | 0 / 0 |
| javdb（对照） | Python UC | 3/3 | 2.53s | 1413MB | 0 / 0 |
| javdb（对照） | Go rod | 3/3 | 2.06s | 1709MB | 0 / 0 |

**归因与证据**：

1. **f101w Go 0/3 → 3/3（修复生效）**：3 轮均 `state=done`、`video_cards=20/class_id=20`
   （与 Python 同页 20/20 一致）、`html_len=24605/29506/29506`（修复前为 372B 骨架）、
   `challenge=false`、标题为真实榜单页。兜底等待 body 物化后 Go 反而更快（4.58s vs
   5.94s，远低于验收门 1 的 1.5× 上限）——快读取+显式内容判定优于慢读取掩盖。
   本轮 artifact 无 `ab-html/f101w-go.html`（无失败轮可 dump，骨架不再出现）。
   每轮 `lease_kind=xdesktop`、`reaper.subreaper=true`、孤儿回收 8。
2. **javlibrary = 出口不可过（对称失败，如实记录）**：两臂每轮耗尽 120s 自动预算 +
   120s 人工兜底后 `timeout`（240s），preflight 恒 403 `cf-mitigated: challenge`（-IAD）。
   与 MSP/SJC 两出口同构（P3b-linux §5）：数据中心 IP 信誉问题，不归因 Go/Python 实现。
   NAS 家宽出口复验留业主（P3b-linux REPORT §7 runbook）。
3. **javdb 对照双臂 3/3 结构一致**（`main_title=1, video_title=60`），Go 更快
   （2.06s vs 2.53s）——普通 200 站无回归（验收门 4）。
4. **资源/治理**：全部 18 轮轮后残留进程 0、僵尸 0；真机 idle-60s/压测/取消全 PASS
   （§5）；Go 峰值 RSS 约 Python 1.15-1.2×（同量级，与 P3b-linux 一致）。

**验收门对照（研究 §5.2）**：门 1（f101w B≥A-1）**本出口成立**（3/3 = 3/3，耗时更短）；
门 2（挑战页零误解析 + 解析行数兜底）：head-only 骨架不再进 done/缓存（单测 + A/B 实证），
挑战页未进任何通过计数；门 3（续页/取消/CloseScope 无残留）：真机测试绿 + 轮后残留 0；
门 4（javdb 恒 200）：绿；门 5（预算/兜底/延长）：冻结常量与语义未动，单测全绿；
门 6（资源/无僵尸/48h）：CI 短程绿，48h 留 NAS。

## 7. 回退与遗留

- **一键回退**：`JAVSP_BROWSER_ENGINE=python`（或移除该变量）重启即回 Python bridge；
  内容兜底单独回退 `JAVSP_BROWSER_CONTENT_GATE=off`（仅诊断用，恢复旧时序缺陷语义）。
- entrypoint/bridge 进程未改：go 引擎时 bridge 空转（无调用方），后续 Phase 4 清理再议。
- NAS 家宽 A/B 与 48h soak 仍留业主（P3b-linux REPORT §7 runbook 适用：abrun 已含本批
  兜底；容器生产镜像需重新构建 Go 二进制方生效）。
- CI 数据中心出口数字不能外推 NAS；javlibrary 出口不可过为已知风险行，非 Go 缺陷
  （MSP/SJC/IAD 三出口复现）。
- 交互式 Turnstile/JSD 不自动点击（协议禁止）；人工兜底/noVNC 语义未动。
- 证据存档：`go/internal/browser/ci-evidence/p3c/`（run 50055303561：ab-results.json、
  ab-job.log、unit-job.log、supervisor.log）。