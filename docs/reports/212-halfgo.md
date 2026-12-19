# 212 · 半 Go 常驻进程生命周期（桥接按需网关：显式开关、默认关闭）

- 基线：`origin/main` = `6d84604dce9b45226d434b1a9f84daaf1e5c90b7`（对照 `py-final`）。
- 分支：`cruz0407/halfgo-212`。未合并主线、未推送、未发布镜像、未碰 NAS、未改 go-full、未动 8090 Python 入口 `docker-entrypoint.sh`、未改 `go/` 与 `.github/workflows`。
- 交付提交：`94eaf5a9`（第一轮：按需网关）→ 本报告对应第二轮提交（默认关闭开关、Go 超时预算修复、E2E/恢复测试、Dockerfile/HEALTHCHECK 路径核对、Go 工具链验证、Linux 验证脚本）。
- 改动面：
  - `scripts/go_sidecar_gateway.py`（新增；按需 sidecar 网关：桥接默认懒启动 + 冷启动异步 job 交接；`JAVSP_DESKTOP_LAZY=1` 时接管桌面控制 socket）；
  - `docker-entrypoint-go.sh`（`JAVSP_BRIDGE_LAZY` 默认 **0**：默认保持原常驻桥 + P6 桌面 respawn 包装；`=1` 才启用网关；`JAVSP_DESKTOP_LAZY` 默认 0）；
  - `scripts/go_browser_bridge.py`（`--port`/`--parent-pid`、输出实际端口、父进程消失自退）；
  - `javsp_web/browser_manager.py`（`run_supervisor` 可选 `JAVSP_PARENT_PID` 监视）；
  - `scripts/bench_sidecar_lifecycle.py`（Linux PSS / Windows RSS / 首用预算测量，含原桥 vs 候选延迟对照）；
  - `scripts/verify_sidecar_linux.sh`（新增：Linux PSS/AF_UNIX/入口/镜像冒烟的隔离可执行验证）；
  - `tests/test_sidecar_gateway.py`（19 用例）、`tests/test_sidecar_entrypoint_e2e.py`（新增：真实入口 + 硬杀网关恢复 E2E）、`tests/test_go_desktop_entrypoint.py`（原 4 个 P6 用例 + 1 个延迟网关用例 + 网关 respawn 循环清理）。

## 0. 结论摘要

1. **按需模式默认关闭**：`JAVSP_BRIDGE_LAZY` 默认 `0`，入口恢复基线逐字节路径（常驻桥 + 桌面 respawn 包装）；只有显式 `JAVSP_BRIDGE_LAZY=1` 才启动网关。Linux 的 PSS/AF_UNIX/镜像验证通过前不启用，满足本轮协调要求。
2. **候选仍引入一个常驻 Python 网关（如实记录）**：显式开启后，常驻桥（含 Selenium/UC；Linux 基线空闲 RSS 53.3 MiB）被一个仅用标准库的网关进程替代（本机 Windows 空闲 RSS 26.5–27.9 MiB，无子进程；Linux PSS 未实测）。它并不消除空闲期的 Python 常驻进程，只是从"重桥"降为"轻网关"；若要求空闲零 Python，需要把按需启动逻辑上移到 Go（`HTTPBrowserBackend`/`EnsureDesktop`），属 Go 改动，本轮未做，列为后续决策项（§9）。桌面守护 52.0 MiB + Xvfb 15.8 MiB 的休眠（`JAVSP_DESKTOP_LAZY=1`）同样默认关闭，等 Linux PSS 实测决定。
3. **Go 首次调用超时预算核对与修复**：爬虫侧 POST `/api/manual-browser/internal/fetch` 的超时只有 **5 s**（`vendor/JavSP/javsp/flaresolverr.py:246`），Go `HTTPBrowserBackend` 客户端 30 s（`go/internal/sidecar/manual_browser.go:541`）。原同步方案在慢冷启动/桌面懒启动时会超过 5 s 并留下无人轮询的孤立会话。已改为**冷启动异步交接**：冷 `fetch` 立即返回合成 `pending-*` job id（本机 16–47 ms），spawn+转发在后台进行，结果轮询返回 `pending` → 映射到桥真实 job（或启动失败返回 `state=error`）；热桥保持原同步 `job_id` 形状（0–16 ms）。并发首用仍只 1 次 spawn，`scopes/close` 取消启动中的 pending job。
4. **端到端恢复已验证（本机 Git Bash 真实入口）**：新增 `tests/test_sidecar_entrypoint_e2e.py` 驱动真实 `docker-entrypoint-go.sh` + 真实网关：无使用不唤醒、冷 fetch 立即受理、活动会话 `sessions` 原样可见、轮询不续命、**硬杀网关后由入口 respawn 循环自动恢复、下次 fetch 成功、无第二实例、每个网关生命周期只 spawn 1 个桥、旧桥自退无孤儿**。原 `tests/test_sidecar_gateway.py` 扩展到 19 用例（含进程级硬杀恢复、真实 sessions 透传、pending 映射与取消）。
5. **Go 工具链已找到并验证**：`/c/Users/CRUZ/go-toolchain/go/bin/go`（go1.22.12，与 `go.mod`/CI 版本一致）、`/c/tmp/gotool/go/bin/go`（go1.24.5）。以 go1.22.12 `CGO_ENABLED=0` 运行 `go vet ./...` 干净、`go test -count=1 ./...` **21 个有测试的包全部 ok**（本改动未触碰任何 Go 文件）。CGO 路径（libwebp golden、`-race`）未在本机跑，见 §11。
6. **Dockerfile/入口/HEALTHCHECK 路径核对通过**：`Dockerfile.go` 的 `COPY scripts ./scripts` 自动包含新脚本；入口 `/app/docker-entrypoint-go.sh` → `/app/scripts/go_sidecar_gateway.py`（默认关闭不会用到）与 `/app/scripts/go_browser_bridge.py`；`HEALTHCHECK`（30 s）探测 Go `127.0.0.1:${JAVSP_WEB_PORT:-8090}/health` 与 `127.0.0.1:${JAVSP_BROWSER_BRIDGE_PORT:-8095}/health`，在开关开启时由网关本地应答（不唤醒桥）。静态断言已加入单测。
7. **Linux 隔离验证已准备但本机无法执行**：`scripts/verify_sidecar_linux.sh`（PSS/AF_UNIX/入口/Go/本地镜像冒烟，全程不登录 registry、不推送、只在本地打 tag）；本机在 Git Bash 以 `ALLOW_NON_LINUX=1 SKIP_DOCKER=1` 做了脚本干跑通过；无 Docker/WSL/Linux，`gh auth status` 超时未登录，且现有 workflow 只有会推镜像的 `docker-fnos.yml` 可覆盖入口，故未跑远端 CI，阻塞与命令见 §11。

## 1. 真实调用链（入口脚本追踪）

### 1.1 入口 `docker-entrypoint-go.sh`

1. 导出 `JAVSP_BROWSER_BRIDGE_PORT=8095`、`JAVSP_XDESKTOP_CONTROL=/tmp/javsp-xdesktop.sock`、`JAVSP_BRIDGE_LAZY=0`（默认）、`JAVSP_DESKTOP_LAZY=0`、`JAVSP_BROWSER_BRIDGE_SCRIPT=$app_dir/scripts/go_browser_bridge.py`、`JAVSP_MANUAL_BROWSER_URL=http://127.0.0.1:8095`。
2. 默认：后台常驻起桌面 respawn 包装（P6）与 `python3 $app_dir/scripts/go_browser_bridge.py &`（与基线逐字节相同）。
3. 显式 `JAVSP_BRIDGE_LAZY=1`：后台起 `python3 $app_dir/scripts/go_sidecar_gateway.py` 的退避 respawn 循环（1 s→30 s，退出码 75 或 `--owner-check` 认领到另一 owner 时让位）；`JAVSP_DESKTOP_LAZY=1` 时跳过常驻桌面包装与 X 就绪等待，由网关按需拉起并监督 supervisor。
4. 就绪门不变（X socket 等待（桌面常驻时）、控制 socket `status`、bridge `/health`）→ `export JAVSP_MANUAL_BROWSER_URL` → `exec javsp-go`（Go 为 PID1）。

### 1.2 桥 `go_browser_bridge.py` 的生产调用者

| 调用者 | 契约 | 触发时机 |
| --- | --- | --- |
| Go `HTTPBrowserBackend.Start` ← `POST /api/manual-browser/internal/fetch`（`ScopeManager.InternalFetchHandler`） | `POST /internal/browser/fetch` | 爬虫遇挑战真正发起人工验证时；**爬虫侧 POST 超时 5 s** |
| `HTTPBrowserBackend.Result` ← `InternalResultHandler` | `GET /internal/browser/result/{job}` | 人工验证任务进行中轮询（爬虫侧每次 poll 超时 5 s，`manual_solve` 循环间隔 0.5 s） |
| `HTTPBrowserBackend.Status` ← `ControlHandler.SessionsHandler`（`GET /api/manual-browser`） | `GET /internal/browser/sessions` | 管理端前端轮询：空闲 15 s、有会话 2–3 s、隐藏页停止（`frontend/src/features/manual-verification/model.ts:298`） |
| `HTTPBrowserBackend.BrowserActive`（调 `Status`）← `DesktopHandler` 的 `allowed()`（`go/internal/sidecar/novnc.go:583`、`usable()` 每 100 ms） | `GET /internal/browser/sessions` | 有 noVNC 查看器连接期间 |
| `discovery.VerificationRegistry.scopeSession`（`go/internal/discovery/verification.go:376`） | `GET /internal/browser/sessions` | 仅验证记录等待/轮询期间，每 400 ms |
| 桥自身 reaper（`scripts/go_browser_bridge.py` `_reaper`） | 每 30 s 调 `close_scope('')`；无 scope 时不访问网络；不会自行退出 | 常驻周期 |
| 入口就绪门 / CI `--probe` | `GET /health` | 入口启动一次、CI 两处 |
| 镜像 `HEALTHCHECK`（`Dockerfile.go:145`，`--interval=30s`） | Go `/health` + bridge `/health` | **运行期每 30 s** |

`JAVSP_BROWSER_BRIDGE_PORT` 无其他调用者（`docker-compose*.yml` 无 healthcheck；`scripts/bench_tree_memory.py` 直接起桥，不经入口，未改）。

### 1.3 桌面 `browser_manager --desktop-supervisor` 的调用者

- 入口 P6 respawn 包装 + 控制 socket 就绪门（默认常驻路径）；
- Go `sidecar.EnsureDesktop`（`go/internal/sidecar/novnc.go:379`）发 `vnc-start`（打开 noVNC 时）；
- `browser-acquire <owner>` / `browser-release` 租约：Go 原生引擎（`JAVSP_BROWSER_ENGINE=go`，非默认）与 Python 应用内 Google 图搜（`javsp_web/tasks.py:3483`）；
- 默认 python 引擎的桥内 Chromium 只用 `DISPLAY=:99`，不直接访问控制 socket；无人会话/无查看器时没有运行期调用者。

## 2. 证伪依据（健康检查/轮询是否误唤醒）

1. **HEALTHCHECK 每 30 s**（`Dockerfile.go`，本轮核对真实路径）：网关 `/health` 本地应答（`lazy:true`、`bridge_running`、`bridge_state`、`sessions`），不 spawn、不刷新空闲计时；`test_unused_gateway_answers_probes_without_starting_children` 与 `test_polling_after_idle_does_not_pin_the_bridge` 覆盖。
2. **`/internal/browser/sessions` 轮询**（15 s / 100 ms / 400 ms）：只做代际内直通或空列表兜底，不 spawn、不刷新 `last_activity`；E2E 测试在会话结束后持续健康+会话轮询，桥仍按 1 s 空闲窗口退出（`test_hard_kill_gateway_recovers_through_entrypoint`）。
3. **`/internal/browser/result`**：pending 合成 job 直接返回 `{"state":"pending"}`（不等待）；未命中且桥未运行时返回 404 固定文案，不拉起桥。
4. **`refresh/extend/cancel`、`scopes/close`**：桥未运行时返回与桥/Go 一致的“无会话”响应；`scopes/close` 还会取消启动中的 pending job（`test_pending_fetch_cancelled_by_scope_close`）。
5. **reaper**：桥自身 reaper 无 scope 时不发请求也不退出；空闲退出由网关按“当前代际+无在途+无会话”判定。
6. **会话存活**：桥 `sessions` 含活跃会话与 60 s 终端记录（`TERMINAL_TTL=60`），有效空闲下限 = max(配置, 60 s)，默认 300 s 满足；`test_session_keeps_bridge_while_idle_window_elapses` 验证有会话跨越空闲窗口不退出。
7. **桌面无人使用**：`status` 本地应答不启动桌面；`vnc-start`/`browser-acquire` 才按需启动（`test_desktop_status_does_not_wake_and_vnc_start_does`）。

## 3. 方案与实现

### 3.1 开关（本轮改为默认关闭）

| 开关（默认） | 行为 |
| --- | --- |
| `JAVSP_BRIDGE_LAZY=0`（**默认**） | 基线：常驻 `go_browser_bridge.py` + 常驻桌面 respawn 包装（回退/默认路径） |
| `JAVSP_BRIDGE_LAZY=1` | 入口起受监督网关：桥按需启动/空闲退出；桌面默认仍常驻 |
| `JAVSP_DESKTOP_LAZY=1`（默认 0，需同时 `JAVSP_BRIDGE_LAZY=1`） | 网关额外接管桌面控制 socket：按需启动桌面、租约/查看器保护、崩溃退避重启、空闲退出 |

其他可调（默认值）：`JAVSP_BRIDGE_IDLE_SECONDS=300`、`JAVSP_DESKTOP_IDLE_SECONDS=300`、`JAVSP_BRIDGE_START_TIMEOUT=25`、`JAVSP_DESKTOP_START_TIMEOUT=25`、`JAVSP_BRIDGE_STOP_TIMEOUT=8`、`JAVSP_DESKTOP_STOP_TIMEOUT=8`、`JAVSP_SIDECAR_TICK_SECONDS=2`、`JAVSP_DESKTOP_RESPAWN_GRACE=60`、`JAVSP_PENDING_TTL_SECONDS=900`、`JAVSP_SIDECAR_LOCK`、`JAVSP_SIDECAR_PID_FILE`。

### 3.2 四态、并发、租约与代际（`BridgeManager` / `DesktopManager`）

- 状态 `stopped → starting → ready → stopping → stopped`（Condition + `generation`）。
- 并发首用共享同一次启动与结果；`inflight` 在 `begin_active/begin_passive` 递增、结束时递减；空闲扫描要求 `ready && inflight=0 && now-last_activity>=idle && 会话空`。
- 桌面侧另有 `leases`（`browser-acquire` 代理连接持有到释放/EOF）、桥活跃、查看器探测（`vnc_started` + `/proc/net/tcp`，不可读保守视为有查看器）。
- 旧扫描按代际 `(generation, port)` 校验；停止完成只更新自己那一代；`stopping` 中到达的请求等待旧代结束后启动新一代并共享结果（`test_request_during_stop_waits_for_next_generation`）。
- 单实例：网关 `JAVSP_SIDECAR_LOCK` 非阻塞文件锁 + `--owner-check`；外部控制 socket owner 不被抢占；外部桥占用 8095 返回退出码 75 让位。
- 异常重启：桥崩→监视转 `stopped`，下次 `fetch` 起新代；桌面在仍被需要时 1 s→30 s 退避重启，不需要时清理遗留 Xvfb（POSIX，按 X lock pid + 命令行校验）。
- 容器退出/无孤儿：POSIX 子进程 `start_new_session=True`，停止 `SIGTERM` 整组→超时 `SIGKILL`；桥与 supervisor 带 `JAVSP_PARENT_PID` 监视，网关被硬杀后子进程约 1 s 内自退；入口对网关保持 1 s→30 s 退避 respawn（原 P6 监督语义上移一层）。

### 3.3 冷启动异步 job 交接（本轮新增，修复 5 s POST 预算）

- **热路径**（桥已 `ready`）：`POST /internal/browser/fetch` 直接同步转发，返回桥真实 `job_id`（与基线同形状，延迟约 0–47 ms）。
- **冷路径**（桥未运行/刚退出）：校验 JSON 后立即返回 `{"job_id":"pending-<token>"}`（本机 16–47 ms），后台线程：
  1. `JAVSP_DESKTOP_LAZY=1` 且有头模式先 `desktop.ensure(deadline)`；
  2. `bridge.begin_active(deadline)` 共享启动（并发首用仍只 1 次 spawn）；
  3. 转发原 fetch 到桥，记录桥真实 job id，状态 `starting → ready`；失败（超时/提前退出/HTTP 非 200）置 `state=error` + `error_code=browser_start`。
- **结果轮询** `GET /internal/browser/result/pending-*`：`starting` → `200 {"state":"pending"}`（不阻塞，远低于爬虫 5 s poll 超时）；`error` → `200 {"state":"error","error":...,"error_code":...}`（爬虫按 `SiteBlocked` 报错，不悬挂）；`ready` → 用原 query（token）转发桥真实 job result。
- **取消**：`POST /internal/browser/scopes/close` 将 `starting` 的 pending job 标为 `error/scope_closed`，后台线程不再转发 fetch（`test_pending_fetch_cancelled_by_scope_close` 断言桥未收到 fetch）；pending 表按 TTL（默认 900 s）与 128 条上限清理。
- **兼容性**：Go `browserJobIDRE=^[\w-]+$` 接受 `pending-...`；Go `InternalResultHandler` 只透传 `state/result/error/error_code`；`ScopeManager` 自己的 job/budget 记账不变。

## 4. Go 首次调用超时预算与延迟对照

### 4.1 预算表（代码位置）

| 环节 | 值 | 位置 |
| --- | ---: | --- |
| 爬虫 POST `/api/manual-browser/internal/fetch` | **5 s** | `vendor/JavSP/javsp/flaresolverr.py:246`（`_service_call('post', endpoint, timeout=5, ...)`） |
| 爬虫本次人工验证整体 deadline | `network_deadline(seconds + 5)`，`seconds = min(manual_browser_timeout, 310-5)` | `flaresolverr.py:245` |
| 爬虫 result poll | 每次 5 s，循环间隔 0.5 s | `flaresolverr.py:253, 261` |
| Go `HTTPBrowserBackend` HTTP 客户端 | 30 s | `go/internal/sidecar/manual_browser.go:541` |
| 网关桥启动超时（冷路径后台） | 25 s（共享给桌面 ensure 的同一 deadline） | `JAVSP_BRIDGE_START_TIMEOUT` |
| 网关热/被动转发超时 | fetch 30 s、被动读 4 s、健康 1.5 s | `JAVSP_BRIDGE_FORWARD_TIMEOUT` / 常量 |
| 桥内 `browser_manager.start` 返回 | 立即（仅创建 job 线程） | `javsp_web/browser_manager.py:849` |

**发现的问题**：同步实现把“桥冷启动 + 桌面启动”放在 POST 响应路径上。本机实测桥冷启动 0.59–2.33 s（Windows）；若叠加 `JAVSP_DESKTOP_LAZY=1` 的真实 supervisor/Xvfb 启动（Linux 未实测）或 NAS 慢盘/慢 CPU，POST 可能超过 5 s：爬虫报连接/超时错误，而 Go 已 `BeginJob` 并创建了无人轮询的会话。**修复**：§3.3 的异步交接，使 POST 不再依赖 spawn 耗时。

### 4.2 实测延迟对照（本机 Windows 11、Python 3.12.10、真实 `scripts/go_browser_bridge.py`，无效 scheme `ftp://invalid/` 触发真实导入但不启动 Chromium）

| 指标 | 数值 | 来源 |
| --- | ---: | --- |
| 原桥（常驻）直接 `POST /fetch` | 0.03–0.17 s | `bench_sidecar_lifecycle.py` / 预算脚本（含首请求波动） |
| 候选冷 `/fetch` POST ack（合成 job id） | **0.016–0.047 s** | `bench_sidecar_lifecycle.py` |
| 候选冷启动到桥 ready | **0.625–1.844 s**（另两次手工 1.14 s / 2.33 s 冷缓存） | 同上 |
| 候选冷 job 首次非 pending result（桥 ready 后即映射） | < 0.05 s（ready 前轮询返回 `pending`） | 同上 |
| 候选热 `/fetch`（桥已 ready） | 0.000–0.016 s，返回桥真实 `job_id` | 同上 |
| `JAVSP_DESKTOP_LAZY=1` 额外桌面启动 | fake supervisor 路径 < 0.6 s；真实 Xvfb/x11vnc Linux 未实测 | 单测与 E2E |

结论：POST 预算从“可能超 5 s”变为恒定为毫秒级；冷启动的秒级成本落在人工验证预算（30–300 s）与后台 pending 阶段内。热路径延迟与原常驻桥同量级。

## 5. 改动点明细

### 5.1 `scripts/go_sidecar_gateway.py`

- HTTP 网关：`/health` 本地应答；`/sessions` 就绪直通/否则空列表；`/fetch` 热同步、冷异步 pending 交接；`/result/pending-*` 状态机映射；`/scopes/close` 取消 starting pending；`refresh/extend/cancel` 未就绪返回一致“无会话”响应；非回环 403。
- `BridgeManager`：四态/代际/共享启动/空闲扫描/进程组终止/父进程存活。
- `DesktopManager` + `ControlGateway`（`JAVSP_DESKTOP_LAZY=1`）：冻结控制 socket 代理、外部 owner 让位、租约透传与断开释放、崩溃退避重启、空闲停止、孤儿 Xvfb 清理。
- 运维/测试：单实例锁、`--owner-check`、`--print-config`、`--self-test`、`JAVSP_SIDECAR_PID_FILE`；`JAVSP_SIDECAR_TEST_TRANSPORT=1` 允许控制路径 `tcp://`（仅测试用，生产默认 unix socket）。
- Windows 父进程存活用 `OpenProcess/GetExitCodeProcess`（`os.kill(pid, 0)` 对已退出进程不报错）；`allow_reuse_address` 在 Windows 关闭以便正确识别端口被占用。

### 5.2 `docker-entrypoint-go.sh`

- `JAVSP_BRIDGE_LAZY` 默认改为 **0**（本轮），`JAVSP_DESKTOP_LAZY` 默认 0。
- `start_desktop_supervisor()`（原 P6 respawn 包装）与 `start_sidecar_gateway()`（同样退避监督、退出码 75/owner-check 让位）按开关选择；默认路径与基线一致。
- 保留 `JAVSP_BROWSER_BRIDGE_SCRIPT` 默认 `$app_dir/scripts/go_browser_bridge.py`、桥 `/health` 与控制 socket 就绪门、`JAVSP_MANUAL_BROWSER_URL` 导出与 `exec "$app_dir/javsp-go"`。

### 5.3 其他

- `scripts/go_browser_bridge.py`：`--port`/`--parent-pid`、实际端口输出、父进程监视；`--self-test`/`--probe` 不变。
- `javsp_web/browser_manager.py`：`run_supervisor()` 仅在 `JAVSP_PARENT_PID` 存在时监视父进程。
- `scripts/bench_sidecar_lifecycle.py`：增加常驻桥 `/fetch` 延迟、冷 POST ack、冷到 ready、冷首次非 pending、热 `/fetch` 指标；Linux 读 `smaps_rollup` Pss，非 Linux 回退 psutil RSS。
- `scripts/verify_sidecar_linux.sh`：§11 的隔离 Linux 验证入口（默认仅本地操作，不推送）。

## 6. Dockerfile / 入口 / HEALTHCHECK 真实路径核对

| 项 | 真实值 | 核对方式 |
| --- | --- | --- |
| 脚本进入镜像 | `Dockerfile.go` `COPY scripts ./scripts`（含 `go_sidecar_gateway.py`、`go_browser_bridge.py`、`bench_sidecar_lifecycle.py`、`verify_sidecar_linux.sh`） | 静态单测 `test_dockerfile_entrypoint_and_healthcheck_real_paths` |
| 入口路径 | `COPY docker-entrypoint-go.sh ./` | 同上 |
| `CMD` | `["/app/docker-entrypoint-go.sh"]` | 同上 |
| `WORKDIR` | `/app` | 同上 |
| 网关路径 | `python3 "$app_dir/scripts/go_sidecar_gateway.py"`，`app_dir` 默认 `/app` → `/app/scripts/go_sidecar_gateway.py` | 同上 |
| 桥脚本路径 | `JAVSP_BROWSER_BRIDGE_SCRIPT` 默认 `$app_dir/scripts/go_browser_bridge.py` | 同上 |
| 轮询 `python3` | 入口用 PATH 的 `python3`（镜像 `/usr/local/bin/python3`）；网关拉起子进程用 `JAVSP_PYTHON`（入口默认 `/usr/local/bin/python3`） | 同上 |
| HEALTHCHECK | `Dockerfile.go:145` 每 30 s 探测 `127.0.0.1:${JAVSP_WEB_PORT:-8090}/health` 与 `127.0.0.1:${JAVSP_BROWSER_BRIDGE_PORT:-8095}/health`；`ENV` 固定 `JAVSP_WEB_PORT=8090`、`JAVSP_BROWSER_BRIDGE_PORT=8095` | 同上 + 脚本 §2 |
| 默认模式 | `JAVSP_BRIDGE_LAZY:-0`，默认常驻桥 + 桌面 respawn 包装（镜像冒烟中原有 `Xvfb X99` 与 bridge probe 断言继续成立） | 同上 |

未改 `.github/workflows`（CI 现有断言 `grep go_browser_bridge.py /app/docker-entrypoint-go.sh`、bridge `--self-test`、`--probe`、`test -e /tmp/.X11-unix/X99` 在默认模式下均成立）。

## 7. 测试与验证（本机 Windows 11 / Python 3.12.10）

| 命令 | 结果 |
| --- | --- |
| `python -m unittest tests.test_sidecar_gateway` | **19 tests OK**（含：无使用不唤醒、冷 POST 立即返回/结果映射、并发首用共享 1 次启动、启动失败经 result 报错并重试、pending 被 scope close 取消、活动会话 sessions 原样透传、会话中空闲不退出、轮询不续命、桥崩溃换代、硬杀无孤儿、**硬杀后下次 fetch 恢复+单实例+sessions+轮询**、停止中请求等下一代、单实例/owner-check、外部桥/桌面 owner 不被抢、桌面租约/崩溃重启、Dockerfile/入口/HEALTHCHECK 路径） |
| `python -m unittest tests.test_sidecar_entrypoint_e2e` | **1 test OK**（真实 `docker-entrypoint-go.sh` 经 `sh`：硬杀网关 → 入口 respawn → 下次 fetch 成功 → 无重复实例 → sessions 可见 → 轮询不续命 → 停网关无孤儿） |
| `python -m unittest tests.test_go_desktop_entrypoint` | 5 tests skipped（Windows 无 AF_UNIX；新增延迟网关用例与清理逻辑需 Linux CI 运行） |
| `python -m unittest tests.test_idle_desktop tests.test_manual_browser tests.test_browser_uc tests.test_desktop_lease` | **52 tests OK（skipped=7）** |
| 合并运行 `tests.test_sidecar_gateway + test_sidecar_entrypoint_e2e + idle_desktop + manual_browser + browser_uc + desktop_lease` | **72 tests OK（skipped=7）** |
| `python scripts/go_sidecar_gateway.py --self-test` / `python scripts/go_browser_bridge.py --self-test` | 两者 `self-test ok` |
| `python -m ruff check scripts/go_sidecar_gateway.py scripts/bench_sidecar_lifecycle.py tests/test_sidecar_gateway.py tests/test_sidecar_entrypoint_e2e.py tests/test_go_desktop_entrypoint.py` | All checks passed |
| `bash -n docker-entrypoint-go.sh` / `sh -n scripts/verify_sidecar_linux.sh` | 语法通过 |
| `PATH=<python3 shim> ALLOW_NON_LINUX=1 SKIP_DOCKER=1 sh scripts/verify_sidecar_linux.sh` | **干跑通过**（Git Bash；Linux PSS 分支提示仅 RSS、Go/Docker 步骤按条件跳过；脚本退出 0） |

Go（`/c/Users/CRUZ/go-toolchain/go/bin/go` = go1.22.12，与 `go.mod`/CI go1.22 一致；`CGO_ENABLED=0`）：

| 命令 | 结果 |
| --- | --- |
| `go vet ./...` | 干净（退出 0） |
| `go test -count=1 ./...` | **21 个有测试的包全部 ok**：aichat / artwork / browser / contracts/pyjson / crawlerconfig / discovery / downloaders / fnos / fnosdb / httpsrv / imagesearch / imaging / javranking / mediaservers / pathbrowse / presets / profile / sidecar / tasks / taskscan / verif / wire（另 4 个无测试包）；耗时约 6–109 s/包 |

`/c/tmp/gotool/go/bin/go` = go1.24.5 可用但未用于本轮（CI/`go.mod` 以 1.22 为准）；本改动未改 `go/` 任何文件。

## 8. 内存与首次调用成本

### 8.1 本机实测（Windows，RSS 口径；PSS 不可得）

`python scripts/bench_sidecar_lifecycle.py`（最新一次输出）：

```text
- resident bridge (idle): RSS 49.6 MiB
- lazy gateway only (idle): RSS 27.9 MiB, children=0
- resident bridge /fetch latency: 0.172 s
- candidate cold /fetch POST ack: 0.047 s (synthetic=True); bridge ready after 1.844 s; first non-pending result after 0.0 s (state=error)
- candidate warm /fetch latency: 0.016 s
- bridge child after first call: 1 process(es): RSS 49.8 MiB
- orphans after gateway SIGKILL: 0 (child exit within 0.67 s)
- note: idle stop after a session is bounded below by the bridge terminal-record TTL (60s) plus the idle window
```

多次循环波动：常驻桥 49.6–50.9 MiB，网关 26.5–29.2 MiB（空闲节省 20.4–23.2 MiB；Windows 口径）；硬杀后桥自退 0.67–0.94 s。

### 8.2 Linux 基线与未实测项

- 189 B11（`docs/reports/189-perf-compare.md` §10.3.1，run `50000305385`，RSS 合计非 PSS）：Go 栈空闲 **151.3 MiB** = Python 桥 **53.3** + 桌面守护 **52.0** + Xvfb **15.8** + `javsp-go` **30.2**；Python 栈 166.5 MiB。
- 显式开启后预期 Linux 空闲 = 141.3 + 网关自身；**网关 Linux PSS/RSS 未实测**（本机无 Linux/Docker/WSL），不编造数值；`scripts/bench_sidecar_lifecycle.py` 在 Linux 用 `smaps_rollup` 的 Pss 精测。
- 桌面休眠候选（`JAVSP_DESKTOP_LAZY=1`）另可省桌面守护 52.0 + Xvfb 15.8（Linux 空闲 RSS），按协调要求等 Linux PSS 实测后决定；默认关闭。

## 9. 关于"候选仍引入常驻 Python 网关"

- 事实：显式 `JAVSP_BRIDGE_LAZY=1` 时，进程树里仍有 1 个常驻 Python 网关（无 Selenium/UC，仅标准库；Windows 空闲 RSS 26.5–29.2 MiB，Linux PSS 待测）。它替代了更重的常驻桥（Linux 基线 RSS 53.3 MiB），但没有实现"空闲零 Python"。
- 已做：按协调要求**默认关闭**（`JAVSP_BRIDGE_LAZY=0`），保留显式开关与回退；桌面休眠同样默认关闭。
- 可选后续（需协调者决策，本轮未做）：把网关职责上移到 Go 进程（`HTTPBrowserBackend` 在 `fetch` 时直接 spawn 桥并等待/异步映射；`EnsureDesktop` 按需 spawn supervisor），可消除空闲 Python 网关；代价是改 `go/internal/sidecar` 与 Go 侧生命周期/权限逻辑，且需 Go 构建与 CI 验证。当前候选在 Linux 验证通过前不默认启用。

## 10. Linux 验证：可执行脚本、已完成部分与阻塞

### 10.1 已准备的可执行隔离验证（`scripts/verify_sidecar_linux.sh`）

脚本内容（全部隔离、安全，不登录 registry、不推送、不改 git）：

1. 网关/桥 `--self-test`；
2. 入口/Dockerfile/HEALTHCHECK 静态契约（`JAVSP_BRIDGE_LAZY:-0` 默认、网关/桥脚本路径、`COPY scripts`、`CMD`、HEALTHCHECK 8090/8095、`sh -n`）；
3. Linux 真 AF_UNIX：`test_sidecar_gateway`、`test_sidecar_entrypoint_e2e`、`test_go_desktop_entrypoint`、`test_idle_desktop`、`test_desktop_lease`（有 selenium 时追加 `test_manual_browser`、`test_browser_uc`）；
4. Linux PSS：`bench_sidecar_lifecycle.py --json` 断言 PSS 字段存在并再跑一次确认退出码 0（常驻桥 vs 网关 + 首用延迟对照，无 Chromium）；
5. 若安装 Go：`go vet ./...` + `go test -count=1 ./...`；
6. 若安装 Docker：`docker build -f Dockerfile.go -t javsp-sidecar-verify:local .`（仅本地 tag）→ 容器内脚本存在/自测 → 默认模式起容器断言 Go `/health`、bridge probe、`X99`；显式 `JAVSP_BRIDGE_LAZY=1` 起容器断言网关 `/health`（`lazy:true`、`bridge_state:stopped`）、bridge probe、`/proc` 无 `go_browser_bridge.py` 常驻、默认桌面 `X99` 仍在；结束强制删除容器（trap）。

本机干跑：`ALLOW_NON_LINUX=1 SKIP_DOCKER=1`（Git Bash + python3 shim）退出 0，完成步骤 1–4（步骤 4 仅 RSS），步骤 5 因 PATH 无 go 跳过。**正式 Linux 运行未执行**。

### 10.2 为什么本机不能跑远端 CI（阻塞）

| 需要项 | 本机状态 | 阻塞 |
| --- | --- | --- |
| Linux / WSL | `wsl` 仅存根桩（未安装发行版） | 无 Linux 内核（AF_UNIX 在 Windows Python 不存在、无 `/proc/*/smaps_rollup` PSS） |
| Docker | `which docker` 无结果 | 不能构建/起镜像冒烟 |
| GitHub 认证 | `gh auth status` → `X Timeout trying to log in to github.com account cruz0407 (keyring)` | 不能 push 分支或 `workflow_dispatch` |
| 现有 workflow | `docker-fnos.yml` 触发分支不含本分支，`workflow_dispatch` 的 go-prod/go-preview job 会 `docker push` 预览/生产镜像；`tree-memory.yml`/`perf-compare.yml` 不推镜像但只跑内存基准、不覆盖入口/AF_UNIX/PSS 对照 | 无"非发布且覆盖本验证"的现成可跑 CI；按"不发镜像、不改线上/CI"不执行 |

### 10.3 给协调者的执行命令（Linux/CI runner，按顺序）

```sh
# 1) 完整隔离验证（本地镜像 tag，不推送；约需 Go+Docker）
sh scripts/verify_sidecar_linux.sh

# 2) 无 Docker 的 Linux runner（AF_UNIX 测试 + PSS + Go）
SKIP_DOCKER=1 sh scripts/verify_sidecar_linux.sh

# 3) 单独看 Linux PSS / 首用延迟 JSON
python3 scripts/bench_sidecar_lifecycle.py --json

# 4) 单独跑 POSIX-only 入口用例（含 P6 4 个 + 延迟网关 1 个）
python3 -m unittest tests.test_go_desktop_entrypoint -v

# 5) 若需 CI：把分支推到允许的非发布分支后手动 workflow_dispatch，
#    并确认 workflow 不执行 docker push（当前 docker-fnos.yml 会推预览镜像，
#    不满足“不发镜像”，需协调者决定是否单独加非发布验证 job）
```

## 11. 未验证项（保持未验收）

1. **Linux PSS 未实测**：只有 Windows RSS（网关 26.5–29.2 MiB vs 桥 49.6–50.9 MiB）；`bench_sidecar_lifecycle.py` 的 Pss 分支未在 Linux 运行。桌面休眠的 PSS 取舍同样未测。
2. **POSIX-only `tests/test_go_desktop_entrypoint.py` 本机全部 skip**：含既有 P6 4 个与新增延迟网关用例（以及本轮新增的网关 respawn 清理逻辑），需 Linux runner 执行（`scripts/verify_sidecar_linux.sh` 已包含）。
3. **真实 AF_UNIX 控制 socket 路径**（网关代理 `status`/`vnc-start`/`browser-acquire`/`browser-release` 经 unix socket）本机用 `tcp://` 测试接缝验证；unix 分支未在本机运行。
4. **真实 Xvfb/x11vnc/X11 与桌面休眠**：`JAVSP_DESKTOP_LAZY=1` 用 fake supervisor 验证；真实 Xvfb 启动耗时、崩溃后新 supervisor 接管旧 Xvfb 的会话连续性、孤儿 Xvfb 清理（`cleanup_orphan_display` 的 `/proc` 探测）需 Linux 实测。
5. **镜像构建与容器冒烟未跑**：`Dockerfile.go` 未构建；默认模式保留既有 CI 断言，但未经 CI 实跑。
6. **Go CGO/`-race`**：本机 `CGO_ENABLED=0`；`libwebp` golden（`internal/imaging` cgo）与 `-race` 未跑（CI Linux 用 `CGO_ENABLED=1`）。本改动未改 Go 代码。
7. **真实爬虫 + 真 Chromium 的人工验证全链路未在本机跑**：冷 fetch 用真实桥 + 无效 scheme 测量了预算路径；完整挑战→人工窗口→完成链路需 Linux/浏览器环境。
8. **`bench_tree_memory.py` / `tree-memory.yml` 未改**（属 209 测量与共享 CI）：仍 eager 起桥，不反映延迟模式；如需树内存对照，需由协调者指定人更新进程构图并识别 `go_sidecar_gateway.py`。
9. **极端清理**：桥被强制 `SIGKILL` 且 Chromium 由 `browser_reaper` 新会话另起时，reaper 子树不在桥进程组（既有行为）；默认空闲只在无会话（driver 已关闭）时停止，不触发该路径。

## 12. 回退与集成注意

- 默认即基线：不改任何环境变量即为原常驻布局；如需验证候选，运维显式 `-e JAVSP_BRIDGE_LAZY=1`（桌面休眠再加 `-e JAVSP_DESKTOP_LAZY=1`）。
- 共享文件：`docker-entrypoint-go.sh`、`javsp_web/browser_manager.py`、`scripts/go_browser_bridge.py`、`tests/test_go_desktop_entrypoint.py` 由协调者指定整合人合入；新增 `scripts/go_sidecar_gateway.py`、`scripts/bench_sidecar_lifecycle.py`、`scripts/verify_sidecar_linux.sh`、`tests/test_sidecar_gateway.py`、`tests/test_sidecar_entrypoint_e2e.py`、本报告无冲突。
- 镜像：`COPY scripts ./scripts` 已覆盖新脚本，无需改 `Dockerfile.go`；默认模式保持 `HEALTHCHECK` 与既有 CI 断言；建议协调者在 Linux 验证通过后再决定是否默认开启或上移网关到 Go。
- 8090 Python 入口未改；8092 未部署。
