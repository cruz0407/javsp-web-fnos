# 171-A 只读运行时复现：f101w 容器桌面冷/暖启动

- 基线：`bc9cce4e81a14e62c819506005b4dae2c289ab7b`（`main`，工作树干净）
- 环境：本机 Windows 无 Docker/WSL；用隔离 VMware 上的 boot2docker（Linux 4.19.130 + Docker 19.03.12）运行真实应用镜像，未改业务代码、未部署、未写 NAS。
- 镜像：`ghcr.io/cruz0407/javsp-web-fnos@sha256:123d7a4bed7bd8affa4187c5e59977faf7fc85721421461e6c15d867052bf3d4`（与 NAS 运行中容器同一 digest / revision）。
- 只读 NAS 核对：`trim-cli --host 192.168.5.250 --tls-insecure docker container inspect javsp-web-fnos`、`docker container top`、`curl /health`。未取凭据、未 exec、未改容器、未部署。

## 一、结论摘要

1. **`opening` 期间 viewer 被完全挡住**：后端 `browser_active()` 只接受 `status == waiting`，WebSocket 在进入 `forward_vnc` 前被拒绝（浏览器侧看到握手 HTTP 403 / close 1006）；前端只对 `waiting/expiring` 挂载 `iframe`，`opening` 期间显示占位“正在打开浏览器”。真实 f101w 持续转圈 35s 全程 `opening`，noVNC/x11vnc 从未启动，但 Chromium 已在 Xvfb 上渲染挑战页（见 `shots/live-f101w-cold-opening-xvfb.png`）。
2. **状态语义不一致**：发现接口在手动会话仍是 `opening` 时就把 verification 标成 `verifying`（前端显示“验证窗口已就绪”+“在验证中心打开”），此时验证中心实际不能打开桌面。
3. **验证中心首次打开为空**：页面初始 `/api/manual-browser` 返回空后，空队列轮询间隔 15s，`javsp:manual-verification:open` 事件不会触发重新拉取；10 次 discovery 运行中 `center_open_initial` 全部 `rows=0`，需要点“刷新”才出现会话（本探针点了刷新）。
4. **停滞上限与会话倒计时冲突**：`SPINNER_MAX_WAIT=30s` 从首次识别 challenge 起算，而会话 deadline/`expires_at` 从 `fetch` 入口起算，且 `manual_timeout` 最小 30s。持续变化转圈实测：30s 超时在 30.196s 以“人工验证等待超时”结束，30s 停滞硬上限（约 31.4s 总耗时）根本没机会触发；35s 超时才报停滞（31.427s fetch）。前端还会用本地时间提前显示“已过期”。
5. **状态消失不会把仍在运行的会话误报结束，但终态标注不准确/滞后**：会话确实在 `fetch` `finally` 才移除；消失后手动中心一律落为 `ended`（“会话已结束，结果以原操作日志为准”）：自然成功、转圈失败、连接失败、以及发现侧 `DELETE` 取消（verification 已 `cancelled`）都是这个文案；只有手动中心自己跳过或倒计时已过才分别显示 `cancelled`/`expired`。行在列表里还会多停留约 1.5–1.7s（下一次 3s 轮询前）。
6. **额外发现**：每次 Chromium 会话结束后留下约 10 个 `Z`（defunct）进程（8 `chromium` + 2 `chrome_crashpad`，PPID=1），两次会话累积到 16+4；生产 PID1 是 `app_supervisor`，同样没有 reap。业务层 `driver/owner/operation/hub/sessions` 均正常清空。

## 二、实际版本与脱敏日志核对

只读命令（NAS）：

```sh
trim-cli --host 192.168.5.250 --tls-insecure docker container ls
trim-cli --host 192.168.5.250 --tls-insecure docker container inspect javsp-web-fnos
trim-cli --host 192.168.5.250 --tls-insecure docker container top javsp-web-fnos
curl -sS -m 5 http://192.168.5.250:8090/health
```

NAS 运行中容器（与基线一致）：

| 项 | 观测值 |
| --- | --- |
| 容器 / 状态 | `javsp-web-fnos` / running（`Up 30 minutes`） |
| 镜像 tag / ImageID | `ghcr.io/cruz0407/javsp-web-fnos:sha-bc9cce4` / `sha256:97eca159…` |
| RepoDigest | `ghcr.io/cruz0407/javsp-web-fnos@sha256:123d7a4bed7bd8affa4187c5e59977faf7fc85721421461e6c15d867052bf3d4` |
| revision label / created | `bc9cce4e81a14e62c819506005b4dae2c289ab7b` / `2026-12-14T01:56:08.382Z` |
| `/health` | `{"status":"ok","version":"1.1.43"}`（8090；8091 无内容返回） |
| 进程（空闲） | `app_supervisor` → `browser_manager --desktop-supervisor` → `Xvfb :99`；`server`；**无 `x11vnc`** |
| 端口 | 8090、8091；isolation 容器仅映射 `18090->8090`（测试用） |

隔离容器内（同一 digest，实际运行时）版本：Debian 13（trixie）、Chromium `156.0.8078.149`、ChromeDriver `156.0.8078.149`、Xvfb、x11vnc `0.9.17`、ffmpeg 含 `x11grab`、`/usr/share/novnc/vnc.html`、应用 `/health` `1.1.43`。

脱敏说明：探针只记录主机名、状态、时长和错误类别；会话/verification/scope 标识在时间线中做 SHA-256 短哈希（如 `<06388de6>`），不记录 Cookie、Token、Authorization、代理凭据或完整页面内容。截图中的 `discovery:<随机>` 是隔离容器一次性 scope，容器已销毁，不是凭据。NAS 日志正文未读取：`trim-cli file download-url` 只返回脱敏占位，未尝试绕过；NAS 侧仅用只读 `inspect/top/health`。下面日志来自同一镜像的隔离真实容器。

## 三、隔离真实容器桌面与复现命令

不可用的宿主方式：本机无 `docker`、`podman`、`nerdctl`，WSL 未安装。改用 VMware Workstation 启动 boot2docker，在 VM 内运行 Docker；VM 内拉取与 NAS 相同 digest 的镜像。boot2docker 19.03 默认 seccomp 拦截 Debian 13 glibc 的 `clone3`，首次出现 `RuntimeError: can't start new thread`；加 `--security-opt seccomp=unconfined` 后正常。

关键命令：

```sh
# VM 内（Docker 19.03.12）
docker pull ghcr.io/cruz0407/javsp-web-fnos@sha256:123d7a4bed7bd8affa4187c5e59977faf7fc85721421461e6c15d867052bf3d4
docker run -d --name run171-static --security-opt seccomp=unconfined \
  -p 18090:8090 -e SCENARIO=spinner_static -e FIXTURE=1 \
  -v /tmp/harness171:/app/harness:ro \
  --entrypoint /app/harness/start.sh \
  ghcr.io/cruz0407/javsp-web-fnos@sha256:123d7a4bed7bd8affa4187c5e59977faf7fc85721421461e6c15d867052bf3d4

# Windows 宿主 Playwright 探针（Chromium 158 headless，1440×900）
node probe.cjs --base http://192.168.89.129:18090 --kind discovery --case spinner \
  --period monthly --label spinner_static-cold --shots .../shots --out .../spinner_static-cold.json
node probe.cjs --base http://192.168.89.129:18090 --kind direct --case direct \
  --timeout 30 --label direct-timeout30-cold --shots .../shots --out ...
```

探针结构（均只读挂载，不改镜像内 `/app` 业务代码）：

- `/app/harness/start.sh`：复刻 `docker-entrypoint.sh` 契约——先启动 `python -m javsp_web.browser_manager --desktop-supervisor`，等 `/tmp/.X11-unix/X99`，再启动真实 `javsp_web.server.app` + 真实路由/前端静态资源（测试数据目录 `/tmp/171-data`，仅创建测试管理员 `admin171`）。`FIXTURE=1` 时把 `www.f101w.com` 指向 `127.0.0.1` 并在容器内起 80 端口夹具服务；`FIXTURE=0` 时使用真实 `https://www.f101w.com`。
- 运行时探针（仅包装函数，不落盘修改业务代码）：`BrowserManager.start/fetch`、`create_driver`、`driver.get/page_source/current_url/quit`、`_PageWatch.observe`、`vnc_proxy.ensure_desktop`、`manual_browser_api.forward_vnc`、HTTP 中间件；`/__171/state` 只读返回 manager/desktop/hub/进程/VNC 端口/`/proc` 计数；`/__171/xvfb.png` 用容器自带 `ffmpeg -f x11grab :99` 抓真实 Xvfb 帧缓冲。
- 夹具场景（仅影响夹具响应，不替换产品逻辑）：`slow_interactive`（challenge 变化 5s 后出现居中可见 button，点击后变 25 条榜单）；`spinner_static`（无控件静态“请稍候…”+`_cf_chl_opt`）；`spinner_changing`（每 500ms 改正文，持续变化）；`natural_success`（4s 后自动变 25 条榜单）；`connection_fail`（浏览器请求 302 到关闭端口 18081 → `ERR_CONNECTION_REFUSED`）；`live`（真实 f101w）。非浏览器发现请求一律返回 403 + `Cf-Mitigated: challenge`，与产品发现链路一致。
- 冷/暖：同一容器第一次会话为冷（Xvfb 已由 supervisor 启动、x11vnc 未启动、Chromium 首次拉起）；同一容器第二次会话为暖（Xvfb/x11vnc 常驻，Chromium 进程重新拉起）。

## 四、冷/暖启动分段计时

容器启动（全部 7 个隔离容器，`date` 记录，`start.sh` 内）：

| 阶段 | 观测 |
| --- | --- |
| `supervisor` 启动 | 容器开始后 1.6–3.1 ms |
| X11 socket 就绪（Xvfb 1440×900×24） | 1.046–1.276 s |
| `/health` 首次 200（宿主 `docker run`→HTTP 轮询） | 3.708–5.033 s（含 VM/端口等待） |
| 容器空闲进程 | `Xvfb=1`，`x11vnc=0`，`chromium/chrome/chromedriver=0`；`vnc_port_open=false`；control socket 存在 |

`slow_interactive`（交互会话，冷/暖对比；时间来自各自同一时钟源）：

| 阶段 | 冷（首次） | 暖（同容器第二次） |
| --- | --- | --- |
| 点击“人工接管验证”→ POST 202 | 32 ms（服务端 POST ~7ms） | 41 ms |
| `notice_ready`（前端显示“验证窗口已就绪”） | 100 ms，手动会话 `opening` | 79 ms，`opening` |
| 验证中心首开 / 刷新后行可见 | `rows=0`（空缓存）→ 刷新后 349 ms | `rows=0` → 300 ms |
| `opening` 期间 iframe / WS | 0 个 iframe；WS 握手 403（close 1006） | 0 个 iframe；WS 握手 403 |
| Chromium 启动（`create_driver`） | 1405.1 ms | 858.5 ms |
| 导航 `driver.get` | 96.5 ms | 104.7 ms |
| 首份 `page_source` | 8.8 ms（6900 B） | 18.6 ms（6900 B） |
| 页面从 loading→interactive（夹具按钮 5s） | 5.097 s（页面加载后） | 5.034 s |
| 后端 interactive → 浏览器 WS `ws_forward_enter` | 3.305 s（前端轮询等待） | 0.794 s |
| x11vnc（`ensure_desktop`） | **冷启动 106.1 ms**（`already_open=false`） | **已暖 3.6 ms**（`already_open=true`） |
| WS accept | 14.875（服务端 mono） | 29.004 |
| noVNC canvas attached（相对点击） | 9.980 s | 6.884 s |
| **noVNC 首帧有像素（相对点击）** | **10.632 s**（1440×900，中心像素 `[49,64,88,255]`） | **7.636 s** |
| WS 首帧相对 WS open（Playwright） | 525 ms（10 帧） | 556 ms（20 帧） |
| 点击桌面中心→列表恢复（`TOP-001`，notice 消失） | 11.660 s → 12.300 s | 8.565 s → 10.282 s |
| 会话结束清理 | sessions=0, driver=false, owner=false, operation_locked=false, hub=空；x11vnc 保留、Xvfb 保留 | 同上 |

说明：暖启动冷/暖差异主要在 Chromium 启动（1405→858ms）、x11vnc（106→3.6ms）和无缓存轮询对齐；若首次会话等待到 15s 空轮询，首帧会更晚（见 CI 同类基线 15s）。

## 五、四类场景时间线与截图

### 5.1 慢加载转交互（`slow_interactive`）

夹具 challenge 先变化 5s（`page_watch` loading），再插入可见 button → verdict `interactive`，手动状态 `opening`→`waiting`。冷/暖分段见上一节；操作员点击 noVNC 画布中心后按钮触发正常榜单（25 条，真实 `import_verified` 成功）。

- 冷：`page_watch interactive` 服务端 mono 11.462；`session_fetch_ok` 16.625（fetch 11.801s，含人工点击等待）；列表恢复 12.300s；终端 `done`。
- 暖：`interactive` 28.203；`session_fetch_ok` 30.756（fetch 8.603s）；列表恢复 10.282s；终端 `done`。
- 截图：`shots/slow_interactive-cold-opening.png`（opening 占位、无 iframe）、`shots/slow_interactive-cold-opening-xvfb.png`（Xvfb 上 Chromium 已渲染夹具挑战页）、`shots/slow_interactive-cold-waiting.png`（noVNC 已出图）、`shots/slow_interactive-cold-done.png`（恢复榜单+“会话已结束”事件）、暖启动同名 `*-warm-*`。
- 日志：`run171-interactive` 服务端时间线中的 `x11vnc_ensure_begin/end`、`ws_forward_enter`、`session_fetch_ok`。

### 5.2 持续转圈（`spinner_static` 与 `spinner_changing`）

`spinner_static` 冷/暖：无控件静态挑战，始终 `opening`，iframe=0，WS 握手 403，从未启动 x11vnc。

| 项 | 冷 | 暖 |
| --- | --- | --- |
| Chromium 启动 / 导航 | 1067.1 ms / 65.0 ms | 809.2 ms / 66.5 ms |
| 首次 challenge 观测→`stalled` | 12.178 s（18.399−6.221） | 12.035 s（37.206−25.171） |
| `session_fetch_error` 总耗时 | 13.409 s | 13.010 s |
| UI 观察到 terminal failed（相对点击） | 13.742 s | 13.355 s |
| 会话消失→terminal 观测（探针） | 16478 ms → 16706 ms（~0.23s） | 14611 → 14839 ms |
| 手动中心行消失（下一次 3s 轮询） | 18431 ms（消失后 ~1.7s） | 16846 ms |
| 终态 error / error_code | `www.f101w.com 的安全验证一直停在“Performing security verification”，页面没有可操作控件。已停止等待；可重试或跳过该来源。` / `verify_failed` | 同左 |
| 手动中心事件 | `会话已结束，结果以原操作日志为准` | 同左 |
| 发现 notice | `验证未完成，旧榜单保持不变。` + `重新验证` | 同左 |

`spinner_changing`（发现链路，TTL 300s）：首次 challenge 6.804 → `stalled` 37.04（30.236s）；fetch 31.647s；UI terminal failed 31.926s；session_gone 34199ms → terminal 34423ms；行消失 36147ms；同样全程 `opening`、WS 403、x11vnc=0。

截图：`shots/spinner_static-cold-opening.png`、`shots/spinner_static-cold-failed.png`、`shots/spinner_changing-discovery-cold-opening.png`、`shots/spinner_changing-discovery-cold-failed.png`（均可见“正在打开浏览器”与失败 notice）。

### 5.3 自然成功（`natural_success`）

夹具 challenge 变化 4s 后自动转为 25 条正常榜单；手动状态全程 `opening`（不进入 `waiting`），无 viewer、WS 403、x11vnc=0；`import_verified` 成功并清除 notice。

| 项 | 冷 | 暖 |
| --- | --- | --- |
| Chromium 启动 / 导航 / 首份 HTML | 1313.4 ms / 138.3 ms / 16.1 ms | 764.6 ms / 60.9 ms / 11.8 ms |
| `session_fetch_ok`（200，5566 B）总耗时 | 5.421 s | 5.029 s |
| 发现 terminal `done`（相对点击） | 5.721 s | 5.264 s |
| UI 结果 | notice 消失、`TOP-001` 出现；手动中心事件 `会话已结束，结果以原操作日志为准` | 同左 |

截图：`shots/natural_success-cold-opening.png`、`shots/natural_success-cold-done.png`。

### 5.4 连接失败（`connection_fail`）

浏览器收到 302 后跳到关闭的 `127.0.0.1:18081`，`driver.get` 抛 `WebDriverException: net::ERR_CONNECTION_REFUSED`：

| 项 | 冷 | 暖 |
| --- | --- | --- |
| Chromium 启动 | 1117.3 ms | 940.3 ms |
| `navigate_error`（WebDriverException） | 210.0 ms | 286.9 ms |
| `session_fetch_error` 总耗时 | 1.400 s | 1.301 s |
| 终态 | `failed` / `verify_failed`，错误 `无法打开 www.f101w.com，浏览器连接异常（WebDriverException）。可重试或跳过该来源。` | 同左 |
| UI | notice `验证未完成，旧榜单保持不变。`；手动中心事件 `会话已结束，结果以原操作日志为准`；行在 terminal 后约 1.5s 才消失 | 同左 |

截图：`shots/connection_fail-cold-opening.png`、`shots/connection_fail-cold-failed.png`。

### 5.5 真实 f101w（只读，live）

`FIXTURE=0`，不改 `/etc/hosts`，真实 `https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1`；发现 `requests` 取到 HTTP 403 + `Cf-Mitigated: challenge` 后由管理员点“人工接管验证”。

| 阶段 | 观测 |
| --- | --- |
| Chromium 启动 / 导航到真实站点 | 1285.1 ms / **3381.0 ms** |
| 首份 `page_source` | 9.7 ms，44,682 B；标题 `Just a moment...`，正文 `www.f101w.com Performing security verification This website uses…`，controls=[] |
| 资源数变化 | 5→6→3→4→5→6→7…（`page_watch` 多次 loading，非静态） |
| `stalled`（30s 硬上限） | 首次 challenge 12.427 → 42.671（30.244s） |
| fetch error 总耗时 / 相对点击 UI terminal | 35.023 s / 35.530 s |
| error_code | `verify_failed`（文案同停滞）；notice `验证未完成，旧榜单保持不变。` |
| viewer | 全程 `opening`：iframe=0、WS 403、x11vnc=0；直到失败未见可操作控件，未点击/输入任何真实挑战 |
| Xvfb 画面 | `shots/live-f101w-cold-opening-xvfb.png` 非空（15007 B；空白 Xvfb 仅 3964 B），说明 Chromium 已把 f101w 挑战页画在 Xvfb 上，但操作员看不到 |
| 手动中心事件 | `会话已结束，结果以原操作日志为准`（与真实失败原因不同） |

截图：`shots/live-f101w-cold-opening.png`、`shots/live-f101w-cold-opening-xvfb.png`、`shots/live-f101w-cold-failed.png`。

## 六、重点问题证据

### 6.1 `opening` 是否挡住 viewer：是，且前端状态超前

- 后端：`BrowserManager.browser_active()` 要求 `item['status'] == 'waiting'`。全部 10 次 discovery 运行在 `notice_ready` 时手动会话都是 `opening`；`opening` 期间直接 `new WebSocket(.../desktop)` 被 `manual_browser_api.desktop` 在 `forward_vnc` 之前拒绝：Playwright 记录握手 HTTP 403、close 1006、0 帧，服务端无 `ws_forward_enter`。
- 前端：`ManualVerificationCenter` 的 `desktopActive = actionablePhase(selectedPhase)` 仅 `waiting/expiring` 挂载 `ManualDesktopFrame`；`opening` 时显示“正在打开浏览器”占位与“查看进度”。`slow_interactive` 冷启动 `page_watch interactive` 后 3.305s 才出现 `ws_forward_enter`（暖 0.794s），其中包含前端 3s/2s 轮询对齐。
- 发现层提前标 `verifying/waiting`：`_run_verification` 一旦在 `manager.status()` 看见 session 就把 `record['state']` 置为 `waiting`，随后因 `session_id` 非空置 `verifying`；`VerificationNotice` 把 `waiting || verifying` 当就绪并显示“在验证中心打开”。实测 `notice_ready` 仅 ~100ms，而手动会话仍 `opening`，点击后中心无法连接桌面。
- 空缓存放大问题：初始 `GET /api/manual-browser` 返回空后 `pollInterval` 为 15s；点“在验证中心打开”不会 refetch，10 次 discovery 运行 `center_open_initial` 全部是 0 行、显示“当前没有待处理的人工验证”。本探针手动点了“刷新”才能在 ~300–400ms 看到 `opening` 行；真实用户需等最多 15s 或手动刷新。
- 真实 f101w：35s 全程 `opening`，无任何 viewer/WS/noVNC；Xvfb 截图证明桌面其实已有内容。能否在首次打开时/停滞期查看，是产品取舍；当前连“查看进度”按钮也只弹出占位，不能看浏览器。

### 6.2 站点停滞超时与会话倒计时冲突

- 配置事实：`manual_browser_timeout` 最小 30s（`register_scope` / `manual_verification_task` clamp 30–300）；`SPINNER_MAX_WAIT=30s`、`SPINNER_STILL_AFTER=12s` 从首次 `challenge` 观测起算；`fetch` 的 `deadline` 与 `item['expires_at']` 在 Chromium 启动前就从 `fetch` 入口起算。
- 真实/夹具对照：

| 运行 | 首次 challenge→硬上限/停滞 | fetch 总耗时 | 终止原因 | UI 事件 |
| --- | --- | --- | --- | --- |
| 静态转圈 discovery（300s） | `stalled` 12.178s | 13.409s | 停滞文案 | ended（未到 300s 倒计时） |
| 持续转圈 discovery（300s） | `stalled` 30.236s | 31.647s | 停滞文案 | ended |
| 持续转圈 direct（timeout 30） | **未到 30.236s 硬上限** | 30.196s | **`人工验证等待超时`**（不是停滞文案） | `已过期，原操作按超时处理` |
| 持续转圈 direct（timeout 35） | `stalled` 31.427s | 31.427s | 停滞文案 | `会话已结束，结果以原操作日志为准`（ended；行消失时倒计时仍显示 00:01） |
| 真实 f101w discovery（300s） | `stalled` 30.244s | 35.023s | 停滞文案 | ended |

- 结论：持续变化时 Chrome 启动+导航约 1.3–3.5s，30s 硬上限实际需要 ~31.5–33.5s；任何 ≤ ~31.5s 的 `manual_timeout`（含允许的最小值 30s）都会先触发 `check()` 的“人工验证等待超时”，停滞分类与明确文案永远没有机会执行。前端 `sessionPhase` 只按服务端 `expires_at`（Unix 秒）与浏览器本地 `Date.now()` 比较：timeout 30 时在 29.332s 就显示“已过期”，早于后端 30.196s 结束；VM 与宿主时钟还有约 1–2s 偏差（实测 `vm-host ≈ -1.4～-1.9s`，受秒级取整影响），说明无时钟校正。发现侧 300s TTL 与 30s 硬上限不冲突；任务/直连 scope 的 30–35s 区间会冲突。
- 错误分类：停滞文案不含 `_VERIFICATION_FAILURES` 关键词（`超时/过期/取消/登录/空页面/权限/跳转`），发现侧映射为 `failed/verify_failed`；`等待超时` 映射 `expired/timeout`。UI 对 `failed` 只显示通用“验证未完成，旧榜单保持不变”，不显示停滞原因。

### 6.3 状态消失是否误报结束

- 服务端确认会话在 `fetch` `finally` 才从 `manager.status()` 移除（`finally` 中先 `requests.pop`，`_run_verification` 下次 0.4s 轮询更新 job/verification）；未观察到“会话仍运行但被误报结束”。
- 但前端 `sessionEvents(previous, next, now, cancelled)` 的分类只有：`cancelled`（仅手动中心自己的 DELETE 会 `markManualSessionCancelled`）→ `expired`（`expires_at <= now`）→ 其他一律 `ended`（“会话已结束，结果以原操作日志为准”）。
- 实测结果：
  - 自然成功冷/暖、慢加载交互成功、静态/持续转圈失败、连接失败、真实 f101w 失败：全部显示 `ended` 文案，即使实际分别是 `done` 或 `failed`。
  - 通过发现接口 `DELETE /api/discovery/rankings/verification/{id}` 取消（verification `state=cancelled`, `error_code=cancelled`）：手动中心行消失后仍显示 `会话已结束，结果以原操作日志为准`，不是“已跳过”。见 `shots/cancel-discovery-after.png`。
  - 只有 timeout 30（超过本地 `expires_at`）显示 `已过期，原操作按超时处理`；timeout 35（停滞在到期前）显示 `ended`。
- 滞后：会话从列表消失到发现 terminal 约 0.2s 级（探针 200ms 轮询：0.21–0.23s；发现后端 0.4s 循环）；手动中心列表下一次轮询（opening 时 3s）才移除行，期间仍显示“正在打开浏览器/等待手动验证”和“查看进度/打开验证”，点击桌面会得到 403。
- 轮询实测：发现 verification 约 2.0s/次（如冷启动 `[3005,5020,7030,9044,11054,13062,15075,17083]` ms）；手动 session 队列非空但不可操作时约 3.0s/次（`[624,3258,6280,9286,12302,15321,18340]`），可操作 waiting 时约 2.0s/次；空队列 15s。未出现网络错误导致的假结束（`query.isError` 时前端跳过 `sessionEvents`）。

### 6.4 清理与僵尸进程

- 业务状态清理正常：所有运行的 `harness_state_end` 均为 `sessions=0`、`desktop_session=''`、`hub_current=''`、`driver_present=false`、`owner_present=false`、`operation_locked=false`；`Xvfb` 保留；只有连接过 viewer 的容器 `x11vnc` 保留（按设计 600s 空闲后回收，实测未等 600s）。
- 僵尸进程：单独运行 `natural_success` 一次后 `ps` 显示 `8 chromium + 2 chrome_crashpad` 全为 `Z`（`<defunct>`，PPID=1）+ 运行中 `Xvfb`；`proc_names` 两次会话后为 `chromium=16, chrome=4, chromedriver=0`。业务探针计数 `processes.chromium` 因此包含僵尸。生产 PID1 为 `/app/docker-entrypoint.sh` exec 的 `python -m javsp_web.app_supervisor`，同样未 reap 孤儿；长时间运行可能耗尽 PID 表。

## 七、脱敏日志节选

启动日志（隔离容器 `run171-static`，`/tmp/171-start.log` 原样）：

```text
container_start=1797266263.864229988
hosts_override=1 www.f101w.com=127.0.0.1
supervisor_spawned=1797266263.865837280
display_socket_ready=1797266265.020435026 exists=1
```

服务端时间线（`spinner_static-cold`，摘要；URL 主机为 `www.f101w.com`，无 Cookie/Token）：

```json
{"mono":5.059,"kind":"session_start_enter","host":"www.f101w.com","timeout":300}
{"mono":5.059,"kind":"session_fetch_enter","host":"www.f101w.com","path":"/cn/vl_bestrated.php","timeout":300.0}
{"mono":6.127,"kind":"chromium_start_end","duration_ms":1067.1,"processes":{"Xvfb":1,"x11vnc":0,"chromium":9,"chrome":2,"chromedriver":1}}
{"mono":6.127,"kind":"navigate_begin","url":"http://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1"}
{"mono":6.193,"kind":"navigate_end","duration_ms":65.0}
{"mono":6.198,"kind":"first_page_source","duration_ms":5.5,"bytes":455}
{"mono":6.221,"kind":"page_watch","problem":"challenge","verdict":"loading","ready":"complete","title":"请稍候…","interactive":false,"resources":1}
{"mono":18.399,"kind":"page_watch","problem":"challenge","verdict":"stalled","ready":"complete","title":"请稍候…","interactive":false,"resources":1}
{"mono":18.469,"kind":"session_fetch_error","duration_ms":13409.4,"error":"www.f101w.com 的安全验证一直停在“Performing security verification”，页面没有可操作控件。已停止等待；可重试或跳过该来源。"}
```

连接失败（`connection_fail-cold`，栈信息已省略）：

```json
{"kind":"navigate_error","duration_ms":210.0,"error_type":"WebDriverException","error":"Message: unknown error: net::ERR_CONNECTION_REFUSED"}
{"kind":"session_fetch_error","duration_ms":1399.9,"error":"无法打开 www.f101w.com，浏览器连接异常（WebDriverException）。可重试或跳过该来源。"}
```

看板侧（`slow_interactive-cold`，会话/verification 标识已在探针日志中哈希；以下为原始文本节选，截图中的 `discovery:<随机>` 为一次性夹具 scope）：

```text
notice_ready elapsed_from_click_ms=100 manual_statuses=['opening']
center_open_initial rows=0 iframes=0   # 空缓存未自动刷新
center_row_visible phase=正在打开浏览器 iframes=0
ws_attempt_opening manual_status=opening opened=false code=1006 (握手 HTTP 403)
waiting_phase_ui elapsed_from_click_ms=9656
novnc_canvas_attached elapsed_from_click_ms=9980
novnc_first_frame elapsed_from_click_ms=10632 painted=true canvas=1440x900
verification_recovered_ui recovered=true bodyHasTop001=true noticeCount=0
final_dialog_ui events="…… 会话已结束，结果以原操作日志为准"
```

NAS 只读核对节选：

```text
name=javsp-web-fnos image=ghcr.io/cruz0407/javsp-web-fnos:sha-bc9cce4
revision=bc9cce4e81a14e62c819506005b4dae2c289ab7b
health={"status":"ok","version":"1.1.43"}
processes: app_supervisor -> browser_manager --desktop-supervisor -> Xvfb :99; server (no x11vnc at idle)
```

## 八、复现方法（可重跑）

1. 任选一个能运行 Docker 的隔离 Linux（本机为 VMware + boot2docker 19.03；`--security-opt seccomp=unconfined` 规避旧 seccomp 的 `clone3` 限制）。拉取上述 digest，核对 `/health` 和容器内 `chromium --version`、`x11vnc -version`、`/usr/share/novnc/vnc.html`。
2. 把只读挂载的 harness（`harness_app.py` + `start.sh`）放到容器 `/app/harness`；`start.sh` 按 `docker-entrypoint.sh` 启动 desktop supervisor + 等 X99 + 启动真实 `javsp_web.server.app`；测试数据目录为容器内临时目录，不挂生产数据。测试夹具在镜像内本地起 80 服务并在 `FIXTURE=1` 时把 `www.f101w.com` 指向 `127.0.0.1`；`FIXTURE=0` 不覆盖 hosts，用于真实 f101w。
3. 用 Playwright 以管理员登录 `/next#/discover?source=javlibrary_top&period=monthly`，点击“人工接管验证”，观察 `opening` 占位/iframe/WS；在 waiting 后打开 noVNC 并采样画布 5×5 像素判定首帧；对 `slow_interactive` 点击画布中心触发夹具正常页。
4. 复现四场景：
   - 慢加载转交互：`SCENARIO=slow_interactive`，发现流程 `monthly`（冷）→ 同容器 `all`（暖）。
   - 持续转圈：`SCENARIO=spinner_static`（12s 停滞）与 `SCENARIO=spinner_changing`（30s 硬上限）；后者另用 `/__171/start` 直接注册 `manual_timeout=30/35` scope 复现倒计时冲突。
   - 自然成功：`SCENARIO=natural_success`，4s 后页面正常，验证 `import_verified` 与 notice 清除。
   - 连接失败：`SCENARIO=connection_fail`，302 到关闭端口，验证 `WebDriverException net::ERR_CONNECTION_REFUSED` 与清理。
   - 真实站点：`FIXTURE=0`，只观察/截图，不点击真实挑战。
5. 每个运行抓取 `/__171/timeline`、`/__171/state`、容器日志、Playwright 截图与 Xvfb `ffmpeg x11grab` 截图；结果/时间线已保存在本轮临时目录，仓库仅新增本报告和 `shots/`。

## 九、未验与限制

- 未在生产 NAS 上创建会话、触发任务或写入任何数据；未读取生产 NAS 容器日志正文（`trim-cli file download-url` 只给脱敏占位，未绕过；SSH 无可用密钥，未尝试密码或读取凭据）。NAS 侧仅只读 inspect/top/health。
- 未验证生产反代/TLS(8091)/WSS 链路；隔离容器用 HTTP 18090 同源测试，noVNC 路径与 WebSocket 升级路径相同，但反代头、证书、真实浏览器跨网络延迟未测。
- 未验证真实 f101w 出现可见可操作控件后的交互/成功路径；live 运行只读观测到无控件、资源持续变化、最终停滞，未点击或输入。
- 隔离 VM 内 Docker 19.03 与生产 NAS 宿主 Docker 版本不同，需要 `seccomp=unconfined`；VM 与 Windows 宿主时钟有约 1–2s 偏差，影响前端倒计时/过期时刻，生产同机部署未校时偏差未测。
- 未覆盖 600s x11vnc 空闲回收、Xvfb/supervisor 崩溃重启、移动端触控、GPU/字体差异；未跑真实任务队列（copy/scrape）完整链路，`direct` 使用真实 `BrowserManager` + 真实 API/前端但 scope 由测试端点注册。夹具 `FIXTURE=1` 使用本地 80 端口与 http 替代生产 https/真实源站；发现层 `verified_url_matches` 与 `import_verified` 走真实代码且校验通过。
- 僵尸进程结论来自单次 `natural_success` 会话 `ps` 与多轮 `proc_names` 统计；未测长时运行或生产 NAS 的 PID 上限。

## 十、最小修复建议

1. **允许显式查看 `opening` 或至少消除前后端状态矛盾**
   - 若产品要求操作员可看慢加载/停滞桌面：`browser_manager.py::browser_active` 接受 `status in ('opening','waiting')`（仍保留 admin/origin/owner/未取消/未过期校验）；`manual_browser_api.py` 不再在握手前拒绝 `opening`；前端 `ManualVerificationCenter` 仅在用户显式点“查看进度/打开验证”时对 `opening` 挂 `ManualDesktopFrame`（不要自动弹窗，保留 #163 的“自然加载不自动占桌面”语义）。
   - 若坚持 `opening` 不可看：`discovery_api._run_verification` 仅在手动 session `status == 'waiting'` 时把 verification 标成 `waiting/verifying`，否则保持 `starting` 并返回“正在打开浏览器”；`VerificationNotice` 不要在 `opening` 时显示“验证窗口已就绪/在验证中心打开”。
   - 事件打开中心时立即 `invalidateQueries(manualSessionsQueryKey)`/refetch（或在 `openManualVerification` 中触发），避免空缓存 15s 才出现会话。
2. **把停滞硬上限纳入会话 deadline，统一倒计时与终态**
   - 让 `deadline`/`item['expires_at']` 覆盖浏览器启动+导航（例如在 `driver.get` 完成后才开始等待倒计时，或把已用启动时间从 `SPINNER_MAX_WAIT` 中扣除/保证 `SPINNER_MAX_WAIT ≤ timeout - startup - 2s`）；最小 `manual_timeout` 30s 时停滞上限取 `min(30, remaining-2)`，或把最小等待时间提高到能容纳 30s 硬上限（如 45s）。
   - `check()` 超时与 `_PageWatch` stalled 分类要有确定优先级并返回不同 error_code（如 `timeout` vs `stalled`）；`_verification_failure` 映射 `stalled` 为明确失败/超时状态而不是仅 `verify_failed`。
   - 前端 `sessionPhase` 不要在服务端会话仍存在时仅凭本地 `Date.now() >= expires_at` 显示“已过期”；改为服务端 terminal 为准或增加宽限/时钟偏移；至少不要把浏览器启动耗时算进用户可等待时间。
3. **准确标注“状态消失”，去掉通用 ended 误归类与行滞留**
   - `frontend/src/features/manual-verification/model.ts::sessionEvents` 不应只靠 `expires_at`/手动跳过集合分类：为 `scope` 以 `discovery:` 开头的会话关联发现 verification 终态（done/failed/cancelled/expired），或在 `/api/manual-browser` 对消失会话保留短期终态原因字段；发现 `DELETE` 取消同步 `markManualSessionCancelled`；手动中心事件分别展示“验证完成/失败原因/已取消/已过期”。
   - 发现 terminal 时立即 invalidate `/api/manual-browser` 并在 UI 移除行/断开 viewer，避免 terminal 后行继续显示 1.5–3s（且“打开验证”按钮已无法握手 403）。
4. **回收 Chromium 僵尸进程**
   - 生产镜像/入口加 PID1 reaper（`init: true` 到 compose、或镜像内置 tini/dumb-init，或在 `app_supervisor` 中 SIGCHLD `waitpid(-1, WNOHANG)` 循环），否则每次浏览器会话残留 ~10 个 defunct 进程。

## 十一、证据索引

- 截图目录：`docs/superpowers/reports/2026-12-15-171/shots/`
  - 冷/暖交互：`slow_interactive-{cold,warm}-{opening,waiting,done}.png`、`*-xvfb.png`
  - 静态/持续转圈：`spinner_static-{cold,warm}-{opening,failed}.png`、`spinner_changing-discovery-cold-*.png`
  - 自然成功：`natural_success-{cold,warm}-{opening,done}.png`
  - 连接失败：`connection_fail-{cold,warm}-{opening,failed}.png`
  - 真实 f101w：`live-f101w-cold-{opening,failed}.png`、`live-f101w-cold-opening-xvfb.png`
  - 直接 scope 倒计时：`direct-timeout30-cold-*.png`、`direct-timeout35-warm-*.png`
  - 发现侧取消：`cancel-discovery-after.png`
- 本轮原始 JSON/时间线/日志（临时目录，不入库）：`C:/Users/CRUZ/AppData/Local/Temp/pw171/runs/`，含每次运行的 `*.json`、`*-timeline.json`、`*-state.json`、`*-container.log` 与 `cancel-discovery.json`。
