# 189 · P8-discovery — 半 Go 发现板块红框源修复（P3c 最小移植）

基线 `origin/go@8d4cdc5f`（半 Go）。分支 `cruz0407/189-p8-discovery`（从 go 建）。
模型 `ali/qwen4-max`。范围：`go/internal/browser/`（新移植）、`go/internal/wire/`、
`go/go.mod`/`go.sum`、测试、CI 触发分支、本报告。**未引入 full-Go 的
crawler/sites、provider 引擎、crawlone、nfo、organize**——半 Go 边界保持。

## 0. 结论（TL;DR）

1. **任务项 1（javranking provider + seam + wire 注册/tick）与项 3（MissAV 4 跳
   同站重定向 + JavLibrary CF/CookieCloud/镜像链）在 go 基线已存在**（B4d/A4 已落地），
   逐项核验 + 单测确认，无需重复移植（§1）。
2. **真实缺口 = 任务项 2（P3c）**：go 缺整个 `browser` 包与 `JAVSP_BROWSER_ENGINE`
   交换点。已从 go-full 原样移植 `browser` 包（含 P3b/P3b-linux/P3c 全部修复）并在
   `wire/app.go` 接线（仅浏览器引擎部分，不含 191 provider 引擎）（§2）。
3. **验证全绿**：`go build ./...`、`go vet ./...`（windows/amd64 + linux/amd64 交叉）、
   `go test -count=1 -p 1 ./...` 全部 24 个测试包通过（零外网；真机浏览器测试按
   `JAVSP_BROWSER_REAL=1` 门控跳过）。CI（docker-fnos go job）随分支 push 触发（§4）。
4. **NAS 复验开关**：部署时设 `JAVSP_BROWSER_ENGINE=go`（容器已含
   Chromium/chromedriver/Xvfb/noVNC，`Dockerfile.go` 与 go-full 逐字节一致）；
   默认仍 `python`（一键回退）。红框源复验由协调者部署后执行（§5）。

## 1. 基线核验：任务项 1/3 已在 go（不重复移植）

| 任务断言的缺口 | go 基线实际状态 | 证据 |
|---|---|---|
| 缺 `go/internal/javranking` provider | **已存在**，与 go-full 逐字节一致（`git diff HEAD origin/go-full -- go/internal/javranking` 为空） | `provider.go` 声明 4 固定板 + 月度板；`routes.go:149` 经 `cache.RegisterProvider(s.Provider)` 注册 |
| 缺 `discovery.RankingCache.RegisterProvider` seam | **已存在**，与 go-full 一致 | `ranking.go:96` `RegisterProvider` / `ranking.go:74` `provided`；`provider_seam_test.go` 通过 |
| 缺 wire 注册 + tick | **已存在** | `wire/app.go` B4d 块 `javranking.New(Deps{Rankings: app.Rankings})` + `RegisterRoutes`；background tick `a.Verif.JavRanking.Tick(time.Now())`；`wire/app_test.go:527` 断言 5 个 `javranking_*` 源进入 Sources()，测试通过 |
| 缺 MissAV 同站 4 跳重定向 | **已存在** | `discovery/client.go` `FetchMoreHTML`：仅 `missav.live`/`*.missav.live`、最多 4 跳、dm* 会话头；`TestFetchMoreHTMLSameSiteRedirects` 通过 |
| 缺 JavLibrary CF/CookieCloud/镜像回退链 | **已存在**，对齐 `javsp_web/discovery.py` | 镜像主站 `https://www.f101w.com`（`sources.go:23` = discovery.py:22）；`JavLibraryHosts={f101w.com,javlibrary.com}`；CookieCloud 域匹配 + `cf_clearance/__cf_bm` passthrough 开关 + 挑战态 Cookie 剔除；JavLibrary `Referer: /cn/`；challenge 时附 CookieCloud 提示文案；`TestFetchHTMLCookiesAndReferer`/`TestCookieCloudCookiesFilteringAndNotes`/`TestIsChallengeResponseVendorRule` 通过 |
| 缺 terminal_reason parity | **已存在**（discovery 侧） | `discovery/verification.go:304/677/758` 消费 `terminal_reason`，与 go-full 一致；browser 侧 parity 随 P3c 移植补齐（§2） |

**红框根因定位**：CF 源（MissAV/JavLibrary/JavRanking 板）自动验证需要可用的
browser backend 完成人机验证后回灌榜单。go 基线只有 Python loopback bridge
（`JAVSP_MANUAL_BROWSER_URL`）一条路，缺 P3c 的进程内 Go 引擎；验证会话卡在
等待态 → 榜单不刷新，表现为旧缓存红框。JavDB/FC2 无 CF 挑战，直读正常。

## 2. 移植内容（任务项 2 = 191 P3c，最小集）

### 2.1 `go/internal/browser/`（28 文件，自 go-full 原样 checkout）

P3c 依赖 P3b/P3b-linux 的 Manager 核心，故整包移植（包内仅依赖
`sidecar`/`contracts`/`discovery`，三者与 go-full 逐字节一致，无边界外依赖）：

- `manager.go`/`rod.go`/`driver.go`/`platform.go`/`proc_linux.go`/`proc_other.go`：
  rod 驱动的进程内浏览器 Manager（BrowserBackend 实现、进程治理
  Setpgid/Pdeathsig/subreaper、空闲回收、noVNC 桌面）。
- `fetch.go` + `content.go`：**P3c 验收门 2 head-only 内容兜底**——
  `page_problem`-clean 但 head-only 骨架（无 body 内容）不判 done，按 loading
  相位继续重读直到 body 物化或会话 deadline；`JAVSP_BROWSER_CONTENT_GATE=off`
  诊断回退（默认开）。**终态 terminal_reason parity**：非取消失败对齐 Python
  `_SessionStop.reason`/`_value_error_code`（不再一律 `browser_error`）。
- `lease.go`：supervisor `browser-acquire/browser-release` 跨进程桌面租约
  （`JAVSP_XDESKTOP_CONTROL` socket 存在时默认启用）。
- `cookies.go`/`pageproblem.go`/`pagewatch.go`/`stealth.go`/`engine.go`：
  CDP Cookie、挑战页判定（复用 discovery 语义）、页面监视、 stealth、引擎开关。
- `abrun/main.go`：A/B 诊断 runner（仅依赖 browser+contracts；手动执行，不进单测）。
- 测试 12 个文件：全部零外网（httptest 本地伺服）；真机 Chromium 测试
  （`realbrowser_linux_test.go`）按 `JAVSP_BROWSER_REAL=1 + DISPLAY + 系统
  Chromium` 门控，常规套件自动跳过。
- `REPORT.md`/`REPORT-P3C.md`：上游移植说明文档随包保留。
- **未移植** `ci-evidence/`（go-full 的 CI 取证存档）；
  `TestHeadOnlySkeletonFixtureMatchesEvidence` 在证据缺席时按设计 skip，
  内嵌骨架 fixture 本身仍由其余 head-only 单测锁定。

### 2.2 `go/internal/wire/app.go`（+40/-6，仅 P3c 浏览器引擎 hunks）

单交换点：`app.browserBackend` 构造处。

```go
app.BrowserEngine = browser.EngineFromEnv()   // 默认 python
if app.BrowserEngine == "go" {
    mgr := browser.New(browser.Config{Port: app.listenPort(), Scheme: app.listenScheme(), Hub: app.Desktop})
    app.browserManager = mgr
    app.browserBackend = mgr                  // 替换 HTTPBrowserBackend
    app.closers = append(app.closers, mgr.Shutdown)
} else if bridgeURL := os.Getenv("JAVSP_MANUAL_BROWSER_URL"); bridgeURL != "" {
    app.browserBackend = &sidecar.HTTPBrowserBackend{BaseURL: bridgeURL}
}
// ScopeManager 建好后回挂：sidecar token 单扣（BeginJob 不重复计费）
app.browserManager.AttachScopes(app.Scopes)
```

一个 backend 覆盖全部四个消费面：verif/discovery 验证、sidecar internal
fetch/result 回调、admin 控制、noVNC 桌面。**明确排除** go-full app.go 中的
191 provider 引擎部分（`ProviderEngine`/`buildProviders`/`providerCommand`/
`sidecarEnv` 引擎戳、options.go 的新字段、main.go 的 crawl-one/provider-run、
tasks 的 CommandBuilder）——半 Go 不引入 full-Go 抓取引擎。

### 2.3 `go/internal/wire/browserengine_test.go`（自 go-full 原样移植）

4 个 wire 级零外网单测：默认 python（nil/HTTP bridge 两态）、go 引擎替换
bridge + sidecar token→internal fetch→Manager 单扣 + 无容器浏览器时响亮
`browser_start`、discovery 验证流 202→failed/browser_start（绝不静默成功）、
一键回退 python。全部通过（§4）。

### 2.4 `go/go.mod`/`go.sum`

新增 `github.com/go-rod/rod v0.116.2`（direct）+ ysmood 间接依赖
（fetchup/goob/got/gson/leakless）；`golang.org/x/sys v0.28.0` 由 indirect 升
direct（proc_linux 用）。**未加** goquery/cascadia（crawler/sites 专用，边界外）。
`go mod tidy` 以 `GOPROXY=off` 纯本地模块缓存完成，版本与 go-full 完全一致。

### 2.5 CI 触发（沿用 B11 先例）

`.github/workflows/docker-fnos.yml` push 分支追加
`cruz0407/189-p8-discovery`（仅一行；go-preview 镜像 job 仍限
189-go-dev/dispatch，不会误发镜像）。go job = libwebp cgo 环境下
`go vet ./...` + `go test -count=1 ./...` + GOOS=linux build，自动覆盖全部新测试。
未移植 go-full 的 `browser-linux.yml`（真机 A/B 触外网，属 go-full 验收门；
如需复跑可由协调者 dispatch，abrun 已随包就位）。

## 3. 半 Go 边界核对

- `go/internal/` 无 crawler/sites/nfo/organize/provider/crawlone/crawlkit/
  browserspike（移植后目录清单核对）。
- discovery/javranking/verif/sidecar/contracts/tasks 包内部**零改动**
 （与 go-full 的 tasks 差异 = provider 引擎，明确不移植）。
- 改动文件清单：browser 包 28 + wire/app.go + wire/browserengine_test.go +
  go.mod/go.sum + docker-fnos.yml 一行 + 本报告。

## 4. 验证（本地，go1.26.12 windows/amd64，CGO_ENABLED=0）

| 检查 | 结果 |
|---|---|
| `go build ./...` | OK |
| `go vet ./...`（windows） | OK |
| `GOOS=linux GOARCH=amd64 go build -trimpath` | OK（32MB 二进制） |
| `GOOS=linux GOARCH=amd64 go vet ./...` | OK（覆盖 proc_linux.go） |
| `go test -count=1 -p 1 ./...` | **EXIT=0，24 包全过**（browser 9.2s / wire 24.8s / discovery 0.3s / javranking 1.3s / verif 0.2s …） |
| `-run TestBrowserEngine ./internal/wire` | 4/4 PASS（默认 python / go 接线+单扣+租约 / 验证流 / 回退） |
| `-run "TestHeadOnly\|TestPageContentReady\|TestContentGate\|TestDefaultLease" ./internal/browser` | 6 PASS + 1 SKIP（ci-evidence 缺席按设计跳过） |

注：首轮并行全量跑时 `aichat` SSE 单测在本机因 CPU 争用挂起（该包与本次改动
零交集，单独跑 1.6s 通过）；`-p 1` 串行复跑全绿。CI ubuntu 环境无此争用。
cgo libwebp golden（TestWebPGoldenDigest）由 CI go job 在 linux/cgo 下执行。

## 5. 部署 / NAS 复验指引（协调者执行）

1. 用本分支构建 go-preview 镜像（dispatch docker-fnos workflow 或合并后走
   189-go-dev 预览通道）。
2. 容器 env 设 **`JAVSP_BROWSER_ENGINE=go`**（entrypoint 已导出
   `JAVSP_GOOGLE_BROWSER_VNC=1` 并启动桌面 supervisor，Go 引擎默认租约自动
   对接其控制 socket；Python bridge 进程可保留不动，go 引擎优先于 bridge URL）。
3. 复验四红框板：MissAV·热门 / JavLibrary·高评价 / 最想要 / JavRanking 各板——
   触发验证→完成→榜单刷新出新数据（head-only 骨架不再误判 done）。
4. 对照 JavDB/FC2 不回归；`JAVSP_BROWSER_ENGINE` 置空/python 即一键回退。
5. 诊断开关：`JAVSP_BROWSER_CONTENT_GATE=off` 可临时关闭内容兜底复现旧语义。

## 6. 交付与 CI

- 分支 `cruz0407/189-p8-discovery`（自 `origin/go@8d4cdc5f`），提交 `9850e1cb`，
  已 push 至 origin（本机海外网络间歇性中断，重试后成功）。
- CI：docker-fnos go job 由 push 触发，run **50086637028**（in_progress，
  约 17min；libwebp cgo + go vet + go test -count=1 ./... + GOOS=linux build）。
  本地等价验证已全绿（§4），CI 结果由协调者收尾确认。

## 7. 遗留

- NAS 真机复验（部署后由协调者执行，本 worker 无 NAS 访问）。
- CI run 50086637028 结果待收尾确认；如失败按日志修复后复跑。
- javlibrary 数据中心出口 CF 不过的问题（go-full P3c REPORT §6 已记录 IAD
  出口双臂 0/3）属出口 IP 信誉问题，非代码缺陷；NAS 住宅出口预期可过。