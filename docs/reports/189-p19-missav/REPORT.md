# 189 · P19 MissAV 直连快路径（GO 与 PY 一样绕过 CF，不弹人工验证）

- 基线：`origin/go` @ `e6c3c62b`（P17 REPORT 收尾）
- 分支：`cruz0407/189-p19-missav`
- 结论：GO 直连 MissAV 的 403 根因是 **Go `crypto/tls` 的 ClientHello 指纹**（JA3/JA4 扩展集合与 OpenSSL 不同）被 Cloudflare 拦，不是出口、不是 headers、不是 B9 stealth；已在 discovery 的 MissAV 专用传输上引入 **uTLS（`github.com/refraction-networking/utls` v1.6.7，纯 Go）** 固定浏览器 ClientHello + HTTP/1.1-only ALPN + 经典曲线 + requests 头形状。JavLibrary / 其他源与验证路径**完全未改**。

## 1. 根因与同刻 A/B 证据（本机，HKG 出口）

同一出口、同一分钟、同一 URL `https://missav.live/cn/weekly-hot`、同一套 requests 头（`Accept: text/html`、`Accept-Language: en,ja;q=0.8`、`User-Agent: Chrome/131`、`Accept-Encoding: gzip, deflate`）：

| 客户端 | 结果 | 证据 |
| --- | --- | --- |
| Python `requests`（= PY 生产 arm） | `301 → 200`，190368 B，标题 `本週热门 AV 在线看 - MissAV` | `evidence/local-missav-probe.json` → `variants.requests-python-shape` |
| Go `crypto/tls`（h1 ALPN + 经典曲线 + requests 全头，即 P17 对齐后的形状） | **403 `cf-mitigated: challenge`** `cf-ray a6c0611e0f03dd9a-HKG`，2971 B CF 验证页 | `evidence/local-classic-go-tls.txt`（`hop=0 status=403 cf-mitigated="challenge"`） |
| Python `http.client`（Go 头形状，OpenSSL 默认上下文） | 403 `challenge`，5263 B | `evidence/local-missav-probe.json` → `variants.httpclient-go-headers-h1` |
| **新 GO 直连传输（uTLS `Firefox-120` + HTTP/1.1 ALPN + requests 全头）** | **`301 → 200`**，190368 B，`cf_mitigated=""`，`challenge_marker=false`，标题同 PY | `evidence/local-cfprobe-utls.json`（hops: 301 `cf-ray a6c060e33b8e269e-HKG` → 200 `a6c060e44e1e269e-HKG`）、`evidence/local-missav-probe.json` → `variants.go-utls` |

要点：**headers 完全相同**（两行 Go 探针都带 `Accept-Encoding: gzip, deflate`）时，`crypto/tls` 403、uTLS 200 → 差异只在 ClientHello 指纹；P17 的「关 h2 / 去 ML-KEM / 对齐曲线与头」都不足以过 CF。
（本机 HKG 出口是 P17 报告里「能过」的出口，说明指纹在这一出口同样是决定因素，不是「只在 NAS 出口才触发」。）

## 2. 改动

### 2.1 `go/internal/discovery/cftls.go`（新，纯 Go uTLS 传输）
- `cfClientHelloID = utls.HelloFirefox_Auto`（= `HelloFirefox_120`）。选 Firefox 而不是 `HelloChrome_Auto`：utls 的 Chrome 预设每次连接**随机打乱扩展顺序**（`ShuffleChromeTLSExtensions`），指纹不可复现；Firefox 预设扩展顺序固定，才能做「指纹可重复」单测与 CI 门。
- `cfALPN = ["http/1.1"]`：把预设里的 `ALPNExtension`（原 `h2, http/1.1`）替换为只 offer `http/1.1`，与 GO 侧「HTTP/1.1 + `gzip, deflate`」一致（请求 h2 却没有 h2 编解码会误读帧，P17 已踩）。
- `cfClientHelloSpec(host)`：每次连接重建 spec（`ApplyPreset` 会原地填 key-share），SNI = host。
- `cfDialTLSContext(connect, classic, configFor, resolve)`：`http.Transport.DialTLSContext` 钩子；**只对 `cfDirectHosts`（`missav.live` 及其子域）** 走 uTLS；其它 host（含 `f101w.com` / `javlibrary.com`）走 `classicTLSHandshake`（原 crypto/tls 形状：HTTP/1.1 ALPN、X25519/P-256/P-384/P-521、无 ML-KEM）。`configFor` / `resolve` 仅测试注入用，生产传 nil。
- `CFClientHelloReport(host)` + `ParseClientHelloFingerprint(raw)`：把生产同一路径（`ApplyPreset` + `MarshalClientHello`）产出的 ClientHello 解析成 JA3 风格指纹（version、ciphers、extensions、groups、ALPN、points；GREASE/SNI/随机字段剔除，含 raw sha256）。
- `cfHostAllowed(host)`：白名单 = `missav.live` 与 `*.missav.live`。

### 2.2 `go/internal/discovery/client.go`
- `NewClient` 的 MissAV 传输（`MoreHTTP`，仅 `FetchMoreHTML` 使用）在**直连**时安装 `DialTLSContext = cfDialTLSContext(connect, tlsConfig, nil, nil)`；保留原有 `ForceAttemptHTTP2=false`、空 `TLSNextProto`、`TLSClientConfig`（h1 ALPN + 经典曲线，作为非 MissAV host 的 fallback）。
- 代理场景：`net/http` 对**经代理**的 HTTPS 请求不会调用 `DialTLSContext`（会把代理地址当目标做 TLS），因此显式 `Proxies` / `ProxyFromEnvironment` 判定为「经代理（对 `https://missav.live/cn/weekly-hot`）」时**不装**该钩子，退回 P17 的经典形状（不会半坏的指纹）；`NO_PROXY` 命中则仍走 uTLS 直连。`transportProxiesURL` 是可单测的纯函数。
- `Client.HopObserver`（诊断 seam，生产 nil）：把每个 MissAV 跳的 url/status/header/body 交给 `go/internal/discovery/cfprobe`，让探针跑**生产同一路径**而不是复刻。
- 默认 `HTTP` 客户端（javdb/fc2/JavLibrary/WebCatalog）**未改**（仍 HTTP/2、无 uTLS 钩子）→ JavLibrary 的 CookieCloud + 挑战→人工/浏览器验证路径零改动。

### 2.3 `go/internal/discovery/sources.go`
- 新增 `SourceErrorDetails(err) (status, code)`：给探针读 `SourceError` 的 status/code（`sourceErrorOf` 是包内私有）。

### 2.4 `go/internal/discovery/cfprobe/main.go`（新探针 helper，镜像约定同 `internal/browser/abrun`）
- `javsp-go-cfprobe -fingerprint`：不联网，打印 `CFClientHelloReport` JSON（CI 门用）。
- `javsp-go-cfprobe -url URL`：用生产 `discovery.Client` + `HopObserver` 跑 `FetchMoreHTML`，输出与 `missav_probe.py` 同形的逐跳 `status/cf_ray/cf_mitigated/server/content_type/encoding/bytes/title` + `ok/challenge_marker/error_code`。

### 2.5 `scripts/missav_probe.py`
- 新增 `go-utls` 变体：定位 `javsp-go-cfprobe`（`--go-probe PATH` / 环境 `JAVSP_GO_CFPROBE` / `PATH` / `/app/javsp-go-cfprobe`），子进程跑生产传输并把逐跳结果并入 `variants.go-utls`；找不到二进制时输出 `skipped` 不失败。
- 默认 URL 由 `/en/weekly-hot` 改为生产的 `/cn/weekly-hot`（`--url` 可覆盖），并新增 `--url` / `--go-probe` 参数。

### 2.6 镜像与 CI
- `Dockerfile.go`：go-build 阶段额外 `CGO_ENABLED=0 GOOS=linux go build ./internal/discovery/cfprobe -o /out/javsp-go-cfprobe`，runtime 阶段 `COPY` 到 `/app/javsp-go-cfprobe` 并 `chmod 755`（NAS 容器内可直接跑探针）。
- `.github/workflows/docker-fnos.yml`：`on.push.branches` 与 `go-preview.if` 加入 `cruz0407/189-p19-missav`；**go job 新增门**「MissAV uTLS ClientHello fingerprint gate + cfprobe build」：构建 cfprobe → `-fingerprint` → 断言 `client_hello=Firefox-120`、`alpn=["http/1.1"]`、`fingerprint=9fef75b0430808a99d1044428b36ba72`、无 `0x11ec/0x6399/0x639a`（ML-KEM/Kyber 混合）。

## 3. 产品语义（任务第 2 条）

直连成功（200）时走的是既有「正常抓取」入库路径：`entries[source:period] = {timestamp, items, url, is_complete:true, error:"", error_code:""}`，`view()` 输出 `stale=false`、`error=""`、`error_code=""`、`import_origin=""`（非 `verification`）、`is_complete=true`，且 `AttachVerification` / `MaybeAutoVerify` 只在 `error_code=="challenge"` 时才会挂 `verification` → 前端 `VerificationNotice.tsx` 的「来源站要求人机验证；正在自动尝试通过」徽标不会出现，也不会启动自动验证浏览器。由 `TestMissAVDirectSuccessIsNotVerification` 断言（走 `FetchMoreHTML → ParseMoreHot → RankingCache.Get` 全链）。

## 4. 依赖与许可

| 模块 | 版本 | 角色 | 许可 |
| --- | --- | --- | --- |
| `github.com/refraction-networking/utls` | v1.6.7 | 直接依赖（ClientHello 指纹） | BSD-3-Clause（Go 风格） |
| `github.com/cloudflare/circl` | v1.3.7 | 间接（utls 的 KEM/曲线） | BSD-3-Clause |
| `github.com/klauspost/compress` | v1.17.4 | 间接（utls 证书压缩） | BSD-3-Clause |
| `github.com/andybalholm/brotli` | v1.0.6 | 间接（证书压缩 brotli） | MIT |
| `golang.org/x/crypto` | v0.31.0 | 间接 | BSD-3-Clause |

- 全部为宽松许可（BSD-3/MIT），无 copyleft、无新增运行时服务/二进制、无 cgo（`CGO_ENABLED=0 GOOS=linux` 静态构建 34 MB 已验证）。
- `go.mod` 保持 `go 1.22`；**没有选 uTLS ≥ v1.7**：v1.7+ 要求 `go >= 1.24`，CI `setup-go` 与 Dockerfile.go 的模块 `go 1.22`（golang:1.24 镜像可编，但 go job 用 1.22）会破；v1.6.7 要求 `go 1.21`，兼容且自带 `HelloFirefox_120`。
- 未走备选（MissAV 专用 Python sidecar 代取）：uTLS 纯 Go、无 cgo、`GOOS=linux` 交叉编译通过，无需半 Go 专用路径；sidecar 方案会让 Go 进程依赖 Python 侧 HTTP 栈且无法在 Go 侧做指纹单测，故不采用。

## 5. 对 go-full 的影响

- 改动集中在 `go/internal/discovery` + 探针/CI/镜像；无 Python 侧行为变化（`javsp_web/discovery.py` 未动）。
- 合并/摘入 `go-full` 时需一起带：`go/go.mod`、`go/go.sum`（新增 utls 及 4 个间接依赖）、`internal/discovery/cftls.go`、`client.go` 的 `NewClient`/`HopObserver` 段、`sources.go` 的 `SourceErrorDetails`、`internal/discovery/cfprobe`、`scripts/missav_probe.py`、`Dockerfile.go`、workflow 门。`go-full` 若已有自己的 `NewClient` 变体，只需把 `more.DialTLSContext = cfDialTLSContext(connect, tlsConfig, nil, nil)`（直连时）与 `cfHostAllowed` 白名单搬过去即可，不引入强耦合。
- go-full 的 `go.mod` 若已升到 go 1.24+，可自由改用 uTLS v1.8.x；指纹门（`TestCFClientHelloShape` / `CFClientHelloReport` 的 digest）需随预设重新固定。

## 6. 测试与 CI 门

新增/更新的单测（`go test ./...` 全跑；CI go job 用 `CGO_ENABLED=1`）：
- `TestCFHostAllowedScope`：白名单只含 MissAV（含 `*.missav.live`），JavLibrary/`notmissav.live`/`missav.live.evil.com` 等一律 false。
- `TestCFClientHelloShape`：**TLS 配置/ClientHello 形状断言** —— `Firefox-120`、ALPN 只有 `http/1.1`（不 offer h2）、groups = `X25519,P-256,P-384,P-521,ffdhe2048,ffdhe3072`、无 `0x11ec/0x6399/0x639a`、JA3 串与 digest `9fef75b0430808a99d1044428b36ba72` 固定。
- `TestCFClientHelloFingerprintRepeatable`：**指纹可重复性** —— 连续 2+3 次构建 ja3/digest 完全相同（只有 random/session/raw 字节不同），换 SNI host（`dm170.missav.live`）指纹不变。
- `TestCFDialFingerprintsOnlyMissAV`：本地自签 TLS 服务器（SAN `missav.live`、`f101w.com`，ALPN `http/1.1`）驱动真实 `cfDialTLSContext` —— `missav.live` 返回 `*utls.UConn` 且协商 `http/1.1`；`f101w.com`（JavLibrary）返回 `*tls.Conn`（不进指纹路径）。
- `TestMoreHTTPTransportMatchesRequestsShape`：MoreHTTP 关闭 h2、空 `TLSNextProto`、`TLSClientConfig` 经典曲线 + ALPN 只 `http/1.1`、无 ML-KEM、**装有 `DialTLSContext`**；默认 `HTTP` 客户端保持 HTTP/2 且**没有**该钩子。
- `TestMoreHTTPTransportSkipsFingerprintWhenProxied` + `TestTransportProxiesURL`：经代理不装钩子（显式 `Proxies` / resolver 返回 nil 视为直连）。
- `TestFetchMoreHTMLRequestsShape`：**头形状断言** —— `Accept: text/html`、`Accept-Language: en,ja;q=0.8`、`User-Agent: Chrome/131`、`Accept-Encoding: gzip, deflate`，且不带 `Referer` / `Cookie`。
- `TestMissAVDirectSuccessIsNotVerification`：直连 200 → `stale=false`、`error=""`、`error_code=""`、`import_origin != "verification"`、`is_complete=true`、无 `verification` 键。
- CI go job 另跑「fingerprint gate」步骤（见 §2.6），断言与 `TestCFClientHelloShape` 相同的 digest/ALPN/无混合曲线。

CI（push `65f96e55`，run <https://github.com/cruz0407/javsp-web-fnos/actions/runs/50366331568>）：
- job **Go tests (cgo libwebp)** → `success`：`go vet (CGO_ENABLED=1)`、`go test ./... (CGO_ENABLED=1; runs TestWebPGoldenDigest)`、`GOOS=linux build (CGO_ENABLED=1)`、**`MissAV uTLS ClientHello fingerprint gate + cfprobe build`** 全部 success。
- job **Go preview image (Dockerfile.go)** → `success`：镜像 `ghcr.io/cruz0407/javsp-web-fnos:go-preview-65f96e5` 已发布（见 §7 部署）。
- job `build`（Python 全量验收，非 Go 路径）在本分支 push 时按 P17 惯例同样触发，本报告收尾时仍在跑，不阻塞 MissAV 判定。

本地验证（Windows，`/c/Users/CRUZ/go-toolchain/go/bin/go` 1.22.12，**本机无 gcc/无 libwebp，故 CGO_ENABLED=0；CGO_ENABLED=1 的 vet/test/WebP golden + GOOS=linux build 由 CI go job 跑**）：
- `go vet ./...` → 0。
- `go test -count=1 ./...` → 22/22 包 ok（含 `internal/discovery` 1.6 s）。注：`internal/httpsrv` 的 `TestDirOfAndDirSignatureBasics` 在 Windows 并行负载下会偶发目录 mtime 粒度抖动；**在 `origin/go@e6c3c62b` 干净 worktree 上同样 3 次里失败 1 次**（pre-existing flake，与本次改动无关），单独跑与 Linux CI 均通过。
- `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath .` → 34 MB ELF 静态可执行（另有 `cfprobe` 构建通过）。
- `gofmt` 对改动 Go 文件无差异；`python -m py_compile scripts/missav_probe.py` 通过；probe 本机实跑 4 变体（`evidence/local-missav-probe.json`）。

## 7. NAS 复验（协调者代跑；需要 8092 部署 `go-preview-<shortsha>`，镜像内置 `/app/javsp-go-cfprobe`）

前置：部署已发布镜像 `ghcr.io/cruz0407/javsp-web-fnos:go-preview-65f96e5`（分支 `cruz0407/189-p19-missav` @ `65f96e55`，binds/env 不变，容器名同前 `<CONTAINER>`）。

1. **部署物自检（不联网）**
   ```sh
   docker exec <CONTAINER> /app/javsp-go-cfprobe -fingerprint
   ```
   判定：`ok=true`、`tls.client_hello=="Firefox-120"`、`tls.alpn==["http/1.1"]`、`tls.fingerprint=="9fef75b0430808a99d1044428b36ba72"`、`groups` 不含 `0x11ec/0x6399/0x639a`。不符即部署的不是本分支镜像。

2. **NAS 出口四变体探针**
   ```sh
   docker exec <CONTAINER> python3 /app/scripts/missav_probe.py > /tmp/missav-probe-p19.json
   ```
   判定（`/tmp/missav-probe-p19.json`）：
   - `variants["go-utls"]` 为两跳：`301`（`cf_mitigated==""`）→ `200`（`cf_mitigated==""`，`bytes` ≈ 18–20 万，`title` 含 `MissAV`）；`variants["go-utls"]` 里不得出现 `403`/`error`/`skipped`。
   - 对照：`variants["requests-python-shape"]` 亦应 `301 → 200`（PY parity）；若 PY 也 403 则属出口/IP 被 CF 拦，不是本次修复失败。
   - `go_probe` 字段应为 `/app/javsp-go-cfprobe`（否则 go-utls 变体会 skipped）。

3. **直连快路径真实刷新（admin 会话 curl）**
   ```sh
   curl -s -b '<admin-session-cookie>' \
     'http://127.0.0.1:8092/api/discovery/rankings?source=more_hot&period=monthly&refresh=true' \
     > /tmp/missav-monthly-refresh.json
   ```
   判定（全部满足）：
   - `stale == false`；`error == ""`；`error_code == ""`
   - 响应**没有** `verification` 键（无自动验证启动）
   - `import_origin` 非 `"verification"`（直连入库应为空串）；`is_complete == true`
   - `total_items` ≥ 12（正常 96–100）；`source_url` 以 `https://missav.live/cn/monthly-hot` 开头（若为 `/dm<id>/...` 则是验证导入而非直连）
   - 服务日志无该源的 `[人工验证页面解析失败]` / 无 `more_hot` 的 `Begin` 验证记录。

4. **前端复验（业主可见判定）**
   登录 8092 → 发现页 → `MissAV · 热门 · 月榜` → 点「更新榜单」：不出现「来源站要求人机验证；正在自动尝试通过」徽标、不出现「旧缓存」徽标、不弹人工验证中心；卡片出榜为新月份。

5. **回归对照（JavLibrary 不变）**
   ```sh
   curl -s -b '<admin-session-cookie>' \
     'http://127.0.0.1:8092/api/discovery/rankings?source=javlibrary_top&period=monthly&refresh=true'
   ```
   判定：JavLibrary 行为与 P17 一致（若 CF 挑战仍走 `error_code=challenge` + `verification.auto=true` 自动浏览器路径）；响应里的 `source_url` 为 `https://www.f101w.com/cn/...`；不得因本次改动变成 uTLS 指纹路径（如出现「无挑战但内容异常」即为回归，回滚该镜像）。

## 8. 残余风险 / 后续

- **经代理的部署**（`HTTPS_PROXY`/显式 `Proxies`）：`net/http` 不支持经代理时用 `DialTLSContext`，此配置下 MissAV 仍走 crypto/tls（可能仍 403，落回浏览器自动验证）；当前 NAS 为直连出口。若要覆盖，需在代理 CONNECT 之后自己做 uTLS 握手（自实现 CONNECT RoundTripper），本次未做。
- **CF 规则变化**：指纹被固定成 `Firefox-120`；若 CF 日后封该预设，需换 `cfClientHelloID` 并同步更新 `TestCFClientHelloShape` 与 CI 门里的 digest（门会明确报红，不会静默）。
- **utls v1.6.7 预设较旧**（Firefox 120，2023-11）；若要更新的预设（v1.7+）需先把 CI `setup-go` 与模块 go 版本升到 1.24（与 Dockerfile.go 的 golang:1.24 一致），本次为保持 `go 1.22` 兼容未升级。
- 本机证据来自 HKG 出口（与 NAS 出口不同）；NAS 出口的最终判定见 §7，由协调者代跑并回填证据。