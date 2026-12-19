# 212 · 半 Go 常驻进程生命周期（桥接按需 + 桌面休眠候选）

- 基线：`origin/main` = `6d84604dce9b45226d434b1a9f84daaf1e5c90b7`（核对 `py-final` 对照基线）。
- 分支：`cruz0407/halfgo-212`（仅本分支提交；未合并主线、未推送、未碰 NAS、未改 go-full、未动 8090 Python 入口）。
- 改动面：
  - `scripts/go_sidecar_gateway.py`（新增：按需 sidecar 网关，默认只延迟桥接；`JAVSP_DESKTOP_LAZY=1` 时同时接管桌面进程）；
  - `docker-entrypoint-go.sh`（默认走网关；`JAVSP_BRIDGE_LAZY=0` 保留原常驻模式；`JAVSP_DESKTOP_LAZY` 默认 0）；
  - `scripts/go_browser_bridge.py`（新增 `--port`/`--parent-pid`、输出实际端口、父进程消失自退）；
  - `javsp_web/browser_manager.py`（`run_supervisor` 新增可选 `JAVSP_PARENT_PID` 监视；未设置时行为不变）；
  - `scripts/bench_sidecar_lifecycle.py`（新增：Linux PSS / Windows RSS 与首次调用测量脚本）；
  - `tests/test_sidecar_gateway.py`（新增 14 个用例）；`tests/test_go_desktop_entrypoint.py`（4 个既有 P6 用例固定 `JAVSP_BRIDGE_LAZY=0` 验证回退路径，新增 1 个延迟网关用例）。
- 未改：Go 代码、前端、`docker-entrypoint.sh`（Python 入口）、`.github/workflows`、`docker-compose*`、`Dockerfile*`、209/210 的测量或冷加载文件。

## 0. 结论摘要

1. **第一阶段（默认生效）只延迟 Python 浏览器桥**：入口不再常驻 `scripts/go_browser_bridge.py`（含 Selenium/UC，Linux 基线空闲 RSS 53.3 MiB）。回环网关在 `JAVSP_BROWSER_BRIDGE_PORT`（默认 8095）上保持冻结的 `/health` 与 `/internal/browser/*` 契约；**只有 `POST /internal/browser/fetch` 会启动真实桥**，健康检查与管理端/查看器/验证轮询不会唤醒它；无会话且空闲超过 `JAVSP_BRIDGE_IDLE_SECONDS`（默认 300 s）后优雅退出。
2. **第二阶段（候选，默认关闭）**：`JAVSP_DESKTOP_LAZY=1` 时网关同时接管 `/tmp/javsp-xdesktop.sock` 契约，按需启动/监督 `browser_manager --desktop-supervisor`（Xvfb + 按需 x11vnc），在有桥会话、桌面租约或查看器连接时不允许空闲退出，崩溃按 1 s→30 s 退避重启；默认保持原常驻桌面（52.0 + 15.8 = 67.8 MiB Linux 空闲 RSS），按第二轮要求等 Linux PSS 实测后再由协调者决定是否默认开启。
3. **四态与并发**：`stopped → starting → ready → stopping → stopped`；并发首用共享同一次启动与结果；租约/在途请求与空闲退出互斥；停止中到达的请求等待旧代退出后再起新一代；代际号保证旧扫描不会杀掉新进程。
4. **回退**：`JAVSP_BRIDGE_LAZY=0` 逐字节恢复原入口（常驻桥 + 桌面 respawn 包装）；`JAVSP_DESKTOP_LAZY` 默认 0，桌面仍由原 P6 respawn 包装监督。
5. **本机实测（Windows）**：常驻桥空闲 RSS 49.7 MiB → 网关空闲 26.5 MiB（无子进程，省 23.2 MiB）；真实桥首次拉起（完整 Selenium/UC 导入）0.59–2.33 s；网关被硬杀后桥在 0.86 s 内自退，零孤儿。Linux PSS 因本机无 Linux/Docker/WSL 未实测（§8）。

## 1. 真实调用链（入口脚本追踪）

### 1.1 入口 `docker-entrypoint-go.sh`（基线）

1. 导出 `JAVSP_BROWSER_BRIDGE_PORT=8095`、`JAVSP_XDESKTOP_CONTROL=/tmp/javsp-xdesktop.sock`、`JAVSP_MANUAL_BROWSER_URL=http://127.0.0.1:8095`。
2. 后台常驻起 `( while :; python3 -m javsp_web.browser_manager --desktop-supervisor ... ) &`（P6 respawn 包装）与 `python3 scripts/go_browser_bridge.py &`。
3. 启动就绪门：等 `${JAVSP_X11_SOCKET_DIR}/X99`、向控制 socket 发 `status`（100×0.1 s）、GET bridge `/health`（100×0.1 s）；失败只告警。
4. `exec javsp-go`（PID1）。

### 1.2 桥 `go_browser_bridge.py` 的生产调用者

| 调用者 | 契约 | 触发时机 |
| --- | --- | --- |
| Go `sidecar.HTTPBrowserBackend.Start` ← `ScopeManager.InternalFetchHandler`（`POST /api/manual-browser/internal/fetch`） | `POST /internal/browser/fetch` | 仅在爬虫遇到挑战、真正发起人工验证时（`JAVSP_MANUAL_BROWSER_URL` 指向 Go 8090 的 internal fetch，再转发到桥） |
| `HTTPBrowserBackend.Result` ← `ScopeManager.InternalResultHandler` | `GET /internal/browser/result/{job}` | 仅人工验证任务进行中轮询 |
| `HTTPBrowserBackend.Status` ← `ControlHandler.SessionsHandler`（`GET /api/manual-browser`） | `GET /internal/browser/sessions` | 管理端前端轮询：空闲 15 s、有会话 2–3 s、隐藏标签页停止（`frontend/src/features/manual-verification/model.ts:298`） |
| `HTTPBrowserBackend.BrowserActive`（内部调用 `Status`）← `DesktopHandler` 的 `allowed()`（`go/internal/sidecar/novnc.go:583`、`usable()` 每 100 ms） | `GET /internal/browser/sessions` | 有 noVNC 查看器连接期间，持续授权复查 |
| `discovery.VerificationRegistry.scopeSession`（`go/internal/discovery/verification.go:376`） | `GET /internal/browser/sessions` | 仅验证记录等待/轮询期间，每 400 ms |
| 桥自身 reaper（`scripts/go_browser_bridge.py` `_reaper`） | 每 30 s 调 `close_scope('')`；**无 bridge scope 时直接返回，不访问网络**；有 scope 才探测 Go loopback result（403 判定失效） | 常驻周期；不会自行退出 |
| 入口就绪门 / CI `--probe` | `GET /health` | 仅启动时一次（入口）、CI 两处 |
| 镜像 `HEALTHCHECK`（`Dockerfile.go:145`，`--interval=30s`） | Go `/health` + bridge `/health` | **运行期每 30 s**（基线就存在，第二轮要求核查的对象） |

`JAVSP_BROWSER_BRIDGE_PORT` 无其他调用者（`docker-compose*.yml` 无 healthcheck；`scripts/bench_tree_memory.py` 与 `tree-memory.yml` 直接起桥做内存基准，不经入口）。

### 1.3 桌面 `browser_manager --desktop-supervisor` 的生产调用者

| 调用者 | 命令 | 时机 |
| --- | --- | --- |
| 入口 P6 respawn 包装 + 控制 socket 就绪门 | 启动 supervisor；`status` | 启动时 |
| Go `sidecar.EnsureDesktop`（`go/internal/sidecar/novnc.go:379`） | `vnc-start` | 管理员打开 noVNC 查看器时 |
| Go 浏览器引擎租约（`go/internal/browser/lease.go`，仅 `JAVSP_BROWSER_ENGINE=go`，默认不是）与 Python 应用内 Google 图搜（`javsp_web/tasks.py:3483`） | `browser-acquire <owner>` / `browser-release` | 有头浏览器会话期间 |
| 默认 python 引擎的桥内 Chromium | 不直接访问控制 socket，仅用 `DISPLAY=:99` 启动有头 Chromium | 桥的人工验证会话（`JAVSP_GOOGLE_BROWSER_VNC=1`） |

即：在 Go 默认（python 引擎）栈里，Xvfb 只服务桥内有头 Chromium 与 x11vnc 查看器；无人会话/无查看器时没有任何运行期调用者。

## 2. 证伪依据（健康检查/轮询是否误唤醒）

1. **健康检查**：`Dockerfile.go` 的 `HEALTHCHECK` 每 30 s GET bridge `/health`；入口就绪门与 CI `--probe` 也只看 `/health`。若网关在 `/health` 时启动桥，或把 `/health` 计入空闲活动，桥将永久常驻 → 延迟收益为零。**实测/设计：`/health` 由网关本地应答（`lazy:true`、`bridge_running`、`bridge_state`、`sessions`），不拉起子进程、不刷新空闲计时**；测试 `test_unused_gateway_answers_probes_without_starting_children` 与 `test_polling_after_idle_does_not_pin_the_bridge` 覆盖。
2. **`/internal/browser/sessions` 轮询**：空闲 15 s（管理端）、100 ms（noVNC 授权）、400 ms（验证等待）。若这些读请求唤醒或续命，桥同样永不退出。**设计：读请求只做“代际内直通/空列表兜底”，不 spawn、不刷新 `last_activity`；`test_polling_after_idle_does_not_pin_the_bridge` 在 15 s/100 ms 形态的密集轮询下仍按期望退出。**
3. **`/internal/browser/result`**：只在人工任务进行中调用；桥未运行时返回与 `BrowserManager.result` 相同的 404 文案（`人工验证请求不存在、已过期或任务不匹配`），不拉起桥。
4. **`refresh/extend/cancel`、`scopes/close`**：桥未运行时分别返回 `200 null`、`200 {ok:false}`、`200 {ok:true}`（与桥/Go 既有“会话不存在”路径一致），不拉起桥。
5. **reaper**：桥自身 reaper 在无 scope 时不发请求，也不退出；空闲退出由网关按“当前代际 + 无在途 + 无会话”判定，不依赖桥自退。
6. **会话存活**：桥的 `sessions` 列表包含活跃会话与 60 s 终端记录（`TERMINAL_TTL=60`），因此**有效空闲窗口下限 = max(配置值, 60 s)**；默认 300 s 满足，且 `test_session_keeps_bridge_while_idle_window_elapses` 验证有会话时跨越空闲窗口不退出。
7. **桌面无人使用**：`/api/manual-browser` 状态与 noVNC 授权不触碰控制 socket 的 `browser-acquire`/`vnc-start`；`status` 也不启动桌面（`test_desktop_status_does_not_wake_and_vnc_start_does`）。

## 3. 方案与实现（对应第二轮 212 节）

### 3.1 两阶段与开关

| 开关（默认） | 行为 |
| --- | --- |
| `JAVSP_BRIDGE_LAZY=1`（默认） | 入口只起“受监督的网关”；桥按需启动/空闲退出；桌面沿用原常驻 respawn 包装 |
| `JAVSP_DESKTOP_LAZY=1`（默认 0） | 网关额外接管控制 socket 契约，桌面按需启动/租约与查看器保护/崩溃重启/空闲退出（第二阶段候选） |
| `JAVSP_BRIDGE_LAZY=0` | 恢复原入口：常驻启动桥 + 桌面 respawn 包装（回退） |

其余可调环境变量（均有默认）：`JAVSP_BRIDGE_IDLE_SECONDS=300`、`JAVSP_DESKTOP_IDLE_SECONDS=300`、`JAVSP_BRIDGE_START_TIMEOUT=25`、`JAVSP_DESKTOP_START_TIMEOUT=25`、`JAVSP_BRIDGE_STOP_TIMEOUT=8`、`JAVSP_DESKTOP_STOP_TIMEOUT=8`、`JAVSP_SIDECAR_TICK_SECONDS=2`、`JAVSP_DESKTOP_RESPAWN_GRACE=60`、`JAVSP_SIDECAR_LOCK`、`JAVSP_SIDECAR_PID_FILE`。

### 3.2 四态状态机与并发（`BridgeManager` / `DesktopManager`）

- 状态：`stopped → starting → ready → stopping → stopped`（`threading.Condition` + 代际号 `generation`）。
- **并发首用共享就绪结果**：首个 `fetch` 把状态置 `starting` 并在锁外启动子进程 + 健康探测；其余并发请求在条件变量上等待同一代际结果（成功全部前进，失败共享同一错误），不会重复 spawn。
- **租约与空闲退出互斥**：`inflight` 在 `begin_active/begin_passive` 递增、`end_active/end_passive` 递减；空闲扫描要求 `state=ready && inflight=0 && now-last_activity>=idle && 会话列表空` 才置 `stopping`。桌面侧另有 `leases` 计数（`browser-acquire` 代理连接持有到释放/EOF）、桥活跃、查看器连接（`vnc_started` + `/proc/net/tcp` 端口连接探测，不可读时保守视为有查看器）。
- **旧计时器不能杀新进程**：空闲扫描在锁内捕获 `(generation, port)`，真正置 `stopping` 前再次校验代际/inflight/活动时间；停止完成只更新自己那一代。测试 `test_request_during_stop_waits_for_next_generation` 覆盖。
- **退出中到达的请求等下一代**：`ensure()` 在 `stopping` 状态等待；旧代 `stopped` 后，等待者立刻以新代际重新启动并共享结果（同上测试断言等待线程在 `stopping` 中保持阻塞、随后 `begin_active()` 成功且 spawn 计数 = 2、新 pid 存活、旧 pid 已死）。
- **单实例**：网关持有 `JAVSP_SIDECAR_LOCK`（POSIX `flock`/Windows `msvcrt`）非阻塞锁；`--owner-check` 供入口 respawn 循环判定“另一 owner 仍活着则让位”。桌面单 owner 仍由 supervisor 自身 flock 保证；若外部 owner 已应答控制 socket 或另一个桥已占用 8095，网关让位（控制 socket 外部 owner 不被抢占；端口被外部桥占用返回退出码 75，入口停止 respawn）。
- **接口保持**：`/health`、`/internal/browser/{fetch,result,sessions,sessions/{id}(/refresh,/extend),scopes/close}` 的路径、方法、状态码、错误文案与桥一致；控制 socket 命令 `status`/`vnc-start`/`browser-acquire`/`browser-release` 与 supervisor/Go 一致；`JAVSP_MANUAL_BROWSER_URL` 不变；`JAVSP_WEB_PORT=8090` 的 Go API 不变。`status` 在 supervisor 未运行时返回 `{display, display_running:false, vnc_started:false, browser_lease_owner:null}`。
- **异常重启**：桥进程异常退出由监视 tick 反映为 `stopped`，下一次 `fetch` 起新代；桌面在“仍被需要”（桥活跃/租约/查看器/最近活动宽限）时按 1 s→30 s 退避重启（存活 ≥30 s 重置），不再需要时清理 supervisor 死亡后遗留的 Xvfb（校验 `.X<N>-lock` 的 pid 命令行确为本 display 的 Xvfb 才终止；POSIX）。
- **容器退出/无孤儿**：子进程 POSIX 下 `start_new_session=True`，停止时 `SIGTERM` 整组 → 超时 `SIGKILL` 整组；桥与 supervisor 都带 `JAVSP_PARENT_PID`（网关 pid）监视，网关被硬杀后子进程在约 1 s 内自退；入口对网关本身保持 1 s→30 s 退避 respawn（原 P6 监督语义上移一层，未关闭任何监督）。
- **回退**：`JAVSP_BRIDGE_LAZY=0` 走原代码路径；`JAVSP_DESKTOP_LAZY=0`（默认）时网关完全不绑定/不触碰控制 socket。

### 3.3 入口改动摘要

- 新增 `start_desktop_supervisor()`（原 P6 respawn 包装原样移入函数）与 `start_sidecar_gateway()`（同样的退避监督，退出码 75 或 `--owner-check` 为 0 时让位）。
- 默认（`JAVSP_BRIDGE_LAZY=1`）：起网关 + 桌面 respawn 包装（`JAVSP_DESKTOP_LAZY=0` 时）；不再后台起桥；保留 X 就绪等待、控制 socket 就绪门与 bridge `/health` 就绪门（网关即时应答，启动更快）。
- `JAVSP_BRIDGE_LAZY=0`：原两行后台常驻（监督包装 + 桥）原样保留。
- `JAVSP_DESKTOP_LAZY=1`：跳过 X 就绪等待与常驻 supervisor（按需启动后由网关等待 `display_running` 再转发 `fetch`）。
- 仍保留 `JAVSP_BROWSER_BRIDGE_SCRIPT` 默认 `$app_dir/scripts/go_browser_bridge.py`（CI 对入口内容的既有断言仍成立）。

## 4. 分组对照（四路径，修复前 vs 修复后）

| 路径 | 基线（`JAVSP_BRIDGE_LAZY=0` / 常驻） | 延迟后默认（桥延迟，桌面常驻） | 延迟 + `JAVSP_DESKTOP_LAZY=1` | 证据 |
| --- | --- | --- | --- | --- |
| 无人使用（空闲） | 桥常驻（Linux 空闲 RSS 53.3 MiB）；桌面 52.0 + Xvfb 15.8 常驻；`/health` 与 15 s/30 s 轮询直接命中桥 | 网关 + 桌面常驻，桥未起（`bridge_state=stopped`、0 子进程）；`/health`、`/sessions`、`/result`、`scopes/close`、`refresh/extend/cancel` 均不唤醒桥 | 网关单独常驻，桌面与桥均未起；`status` 本地应答不唤醒桌面 | `test_unused_gateway_answers_probes_without_starting_children`、`test_polling_after_idle_does_not_pin_the_bridge`、`test_desktop_status_does_not_wake_and_vnc_start_does` |
| 会话中 | 桥常驻；有会话期间不退出 | 首个 `fetch` 拉起桥（并发 8 路共享 1 次启动）；有活跃会话/在途请求/终端记录期间不退出；任务结束 + 空闲窗口后才退出 | 有头 `fetch` 先确保桌面 `display_running` 再拉桥；租约 `browser-acquire` 持有期间、桥活跃或查看器连接期间桌面不退出；租约释放/无会话空闲后退出 | `test_concurrent_first_use_shares_one_bridge_start`、`test_session_keeps_bridge_while_idle_window_elapses`、`test_desktop_lease_blocks_idle_stop_and_release_stops`、`test_desktop_crash_is_respawned_while_bridge_is_active` |
| 崩溃 | 桥崩溃：Go 请求直接连接失败；桌面崩溃：入口 P6 respawn 重启（保留 Xvfb） | 桥崩溃：监视 tick 转 `stopped`，下次 `fetch` 起新代（新 pid，无旧进程残留）；网关自身崩溃：入口 respawn + 锁 owner-check 让位；桥启动超时：终止子进程、共享 503、下次重试 | 桌面崩溃：仍被需要则 1 s→30 s 退避重启（测试 12 s 内第 2 次 spawn 且 `display_running` 恢复）；外部 owner 存在时不被抢占 | `test_bridge_crash_is_detected_and_next_use_starts_new_generation`、`test_start_failure_is_shared_cleaned_and_retried`、`test_single_instance_and_owner_check`、`test_external_bridge_owner_is_not_fought`、`test_external_desktop_owner_is_not_stolen` |
| 容器退出 | 依赖容器回收；旧包装 trap 退出 | 网关 SIGTERM 优雅停子进程；网关被硬杀：桥/桌面经 `JAVSP_PARENT_PID` 监视在 1 s 内自退（实测 0.86 s），端口释放；入口 respawn 循环 trap 退出 | 同上，桌面及其 Xvfb/x11vnc 同组终止无孤儿 | `test_hard_killed_gateway_leaves_no_orphan_children`、`bench_sidecar_lifecycle.py`（orphans=0，0.86 s） |

## 5. 改动点明细

### 5.1 `scripts/go_sidecar_gateway.py`（新增）

- HTTP 网关（8095）：`GET /health` 本地应答；`GET /internal/browser/sessions` 就绪时直通、否则空列表；`POST /internal/browser/fetch` 是唯一 spawn 桥的入口（先确保桌面（有头时），再 `begin_active()` 启动/等待桥，转发失败重试 1 次）；`result` 未就绪返回 404 固定文案；`scopes/close`、`refresh/extend/cancel` 未就绪返回与桥一致的“无会话”响应；其余 404 `{"detail":"not found"}`；非回环 403。直通超时：健康 1.5 s、被动读 4 s、fetch 默认 30 s。
- `BridgeManager`：四态、代际、共享启动、`tick()` 空闲扫描与崩溃感知、进程组终止、`JAVSP_BRIDGE_IDLE_SECONDS`。
- `DesktopManager` + `ControlGateway`（仅 `JAVSP_DESKTOP_LAZY=1`）：绑定冻结控制 socket（检测外部 owner 则让位不抢占），本地 `status`、`vnc-start`/`browser-acquire` 按需启动 supervisor（子进程控制路径为内部路径 `<frozen>.owner`，可用 `JAVSP_XDESKTOP_SUPERVISOR_CONTROL` 覆盖），租约连接双向透传与断开释放，崩溃退避重启，空闲停止，孤儿 Xvfb 清理（POSIX，按 X lock pid + 命令行校验）。
- 单实例锁、`--owner-check`、`--print-config`、`--self-test`、`JAVSP_SIDECAR_PID_FILE`（运维/测试）。
- 测试专用接缝：`JAVSP_SIDECAR_TEST_TRANSPORT=1` 允许控制路径写成 `tcp://host:port`（Windows 无 `AF_UNIX` 时用同一份网关代码验证生命周期）；生产默认仍是 unix socket。
- 父进程存活检测在 Windows 用 `OpenProcess/GetExitCodeProcess`（`os.kill(pid, 0)` 在 Windows 对已退出进程不报错）。

### 5.2 `scripts/go_browser_bridge.py`

- `--port N`（显式端口，0 允许内核分配）与 `--parent-pid N`（或 `JAVSP_PARENT_PID` 环境）：父进程消失后 1 s 内触发与原 SIGTERM 相同的优雅退出（`browser_manager.shutdown()`）；未设置时行为不变。`--self-test`/`--probe` 未改；监听日志输出实际端口（`server.server_address[1]`）。

### 5.3 `javsp_web/browser_manager.py`

- `run_supervisor()`：仅当 `JAVSP_PARENT_PID` 存在时启动 1 s 监视线程，父进程消失则置 `stopping` 并走原 `shutdown()`（停 Xvfb/x11vnc、删控制 socket）；`docker-entrypoint.sh` 与手工启动不设该变量，行为不变。

### 5.4 `scripts/bench_sidecar_lifecycle.py`（新增）

- Linux：读取 `/proc/<pid>/status`（VmRSS）与 `/proc/<pid>/smaps_rollup`（Pss）；Windows/macOS 回退 psutil RSS（标 `pss_kib=null`）。测常驻桥、网关空闲、真实桥首次 `fetch`（`ftp://invalid/` 使桥完成完整导入但不启动 Chromium）、硬杀后孤儿与清理耗时。退出码 0 表示延迟后占用更小；`--json` 可机读。

## 6. 验证命令与结果（本机 Windows 11 / Python 3.12.10）

| 命令 | 结果 |
| --- | --- |
| `python -m unittest tests.test_sidecar_gateway` | **14 tests OK**（29.6 s；覆盖无人使用、并发首用、会话不断、轮询不唤醒、启动失败清理重试、桥崩溃、桌面租约/空闲/崩溃重启/外部 owner、硬杀无孤儿、单实例/owner-check、退出中请求等下一代） |
| `python -m unittest tests.test_idle_desktop tests.test_manual_browser tests.test_browser_uc tests.test_desktop_lease` | **52 tests OK（skipped=7：Windows 无 AF_UNIX 的既有 POSIX 用例）** |
| `python -m unittest tests.test_go_desktop_entrypoint` | **5 tests skipped**（POSIX-only；本机无法运行，见 §8） |
| `python scripts/go_sidecar_gateway.py --self-test` | `go_sidecar_gateway self-test ok` |
| `python scripts/go_browser_bridge.py --self-test` | `go_browser_bridge self-test ok` |
| `python -m ruff check scripts/go_sidecar_gateway.py scripts/bench_sidecar_lifecycle.py tests/test_sidecar_gateway.py tests/test_go_desktop_entrypoint.py` | **All checks passed** |
| `python -m ruff check javsp_web/browser_manager.py scripts/go_browser_bridge.py --statistics` | 29 项，与基线逐项相同（改动未引入新项；均为既有风格规则） |
| `bash -n docker-entrypoint-go.sh` | 语法通过（Git Bash） |
| Git Bash 入口烟测（fake `javsp-go`/fake 桥 + 网关，`JAVSP_BRIDGE_LAZY=1 JAVSP_DESKTOP_LAZY=1`） | `exec javsp-go` 带 `JAVSP_MANUAL_BROWSER_URL=http://127.0.0.1:<port>`；`/health` 200 `lazy:true,bridge_state:stopped`；`POST fetch` 200 `job_id`；1 s 空闲后 `bridge_state:stopped` 并打印 `bridge stopped gen=1`（AF_UNIX 就绪门在 Windows 报 AttributeError 仅触发既有告警路径） |
| `python scripts/bench_sidecar_lifecycle.py` | 见下表（Windows RSS 口径，退出码 0） |

## 7. 内存与首次调用成本

### 7.1 本机实测（Windows，RSS 口径；PSS 不可得）

`python scripts/bench_sidecar_lifecycle.py` 输出：

```text
- resident bridge (idle): RSS 49.7 MiB
- lazy gateway only (idle): RSS 26.5 MiB, children=0
- first /internal/browser/fetch: 0.594 s (status=200, job=True)
- bridge child after first call: 1 process(es): RSS 49.5 MiB
- orphans after gateway SIGKILL: 0 (child exit within 0.86 s)
- note: idle stop after a session is bounded below by the bridge terminal-record TTL (60s) plus the idle window
```

多次手工运行首次调用为 0.59 s / 1.14 s / 2.33 s（差异为 Windows 文件缓存冷热；其中约 2.1 s 是本机 `import javsp_web.browser_manager` 的时间）。Windows 空闲节省 **23.2 MiB RSS**（49.7 → 26.5）。并发首用测试（模拟桥启动 0.6 s）8 线程全部成功且仅 1 次 spawn，端到端 ≈0.6 s + 转发开销。

### 7.2 Linux 基线参照与未实测项

- 189 B11（`docs/reports/189-perf-compare.md` §10.3.1，run `50000305385`，RSS 合计口径、非 PSS）Go 栈空闲 **151.3 MiB** = Python 桥 **53.3** + 桌面守护 **52.0** + Xvfb **15.8** + `javsp-go` **30.2**；Python 栈空闲 166.5 MiB。
- 第一阶段（默认）移除常驻桥 → 预期 Linux 空闲为 `151.3 - 53.3 + 网关自身`；网关是仅标准库、未导入 Selenium/UC 的 Python 进程，**Linux 上的 RSS/PSS 本机无法实测**，故不给出推断的 PSS 数值。已提供 `scripts/bench_sidecar_lifecycle.py`（Linux 读 `smaps_rollup` Pss）供协调者/CI 在 Linux runner 上取证。
- 第二阶段（`JAVSP_DESKTOP_LAZY=1`）额外可省桌面守护 52.0 + Xvfb 15.8（Linux 空闲 RSS），但按第二轮要求须以 Linux PSS 实测决定；**默认关闭**，待协调者按实测取舍。
- 首次调用成本：人工验证本身需要拉起 Chromium（秒级）且预算 30–300 s；桥冷启动实测约 0.6–2.3 s（Windows、完整导入、不含 Chromium）落在预算内；`/api/manual-browser` 状态面板与 noVNC 授权不触发冷启动（因为不 spawn，只返回空/已有桥数据）。noVNC 打开时 `EnsureDesktop` 在桌面延迟模式下会先拉起 supervisor+Xvfb+x11vnc（实测 fake 快路径 <0.5 s；真实 Xvfb/x11vnc 启动成本未在 Linux 实测）。

## 8. 未验证项与限制（保持未验收）

1. **无 Go 工具链**（本机 `go: command not found`）：未运行 `go test ./...`/`go vet ./...`；本改动**未触碰任何 Go 文件**，但需在 CI 复核 Go 构建/测试全绿。
2. **无 Linux/Docker/WSL**（WSL 未安装、无 docker）：未复现容器内入口、AF_UNIX 控制 socket、进程组 `SIGTERM/SIGKILL`、Xvfb/x11vnc 真实启动、`HEALTHCHECK`；`tests/test_go_desktop_entrypoint.py`（含新增延迟网关用例）为 POSIX-only，本机全部 skip，需在 Linux CI/runner 运行。`cleanup_orphan_display()` 的 Xvfb 清理与 `_vnc_clients()` 的真实 `/proc/net/tcp` 探测亦未在 Linux 实测。
3. **Linux PSS 未实测**：仅有 Windows RSS。`scripts/bench_sidecar_lifecycle.py` 的 Pss 分支未在 Linux 运行过。
4. **镜像构建未验证**：未构建 `Dockerfile.go` 镜像；默认模式保留既有 CI 断言（入口含 `go_browser_bridge.py`、bridge `/health` 探测、Xvfb X99 存在）应继续满足，但未在 CI 实跑。
5. **`bench_tree_memory.py` / `tree-memory.yml` 未改**（属 209 测量工具与共享 CI）：它们直接 eager 起桥，不会反映延迟模式；如要重启树内存对照，需协调者指定人把 Go 栈进程构图改为经入口/网关并识别 `go_sidecar_gateway.py` 与按需子进程。
6. **桌面第二阶段未做 Linux PSS 取舍**：`JAVSP_DESKTOP_LAZY=1` 仅为候选开关，功能用 fake supervisor 验证，真实 Xvfb 采用/释放与 PSS 需 Linux 实测后由协调者决定是否默认开启。
7. **Windows 测试接缝不影响生产**：`tcp://` 控制路径仅在 `JAVSP_SIDECAR_TEST_TRANSPORT=1` 下接受；生产默认 unix socket。Windows `allow_reuse_address=False` 仅影响测试可复现的端口冲突判定，生产为 Linux。
8. **桥启动超时/卡死的极端清理**：正常/超时路径会终止子进程组；若 Chromium 由 `browser_reaper` 以新会话另起且桥被强制 `SIGKILL`，`browser_reaper` 子树不在桥进程组内（既有行为，依赖 reaper 自身与容器退出回收）；默认空闲退出只在无会话（driver 已关闭）时发生，不触发此路径。

## 9. 回退与集成注意

- 立即回退：入口设置 `JAVSP_BRIDGE_LAZY=0` 即恢复基线常驻布局（原代码路径逐行保留）；`JAVSP_DESKTOP_LAZY` 默认 0 无需额外动作。
- 共享文件：`docker-entrypoint-go.sh`、`javsp_web/browser_manager.py`、`scripts/go_browser_bridge.py`、`tests/test_go_desktop_entrypoint.py` 由协调者指定整合人合入；新增 `scripts/go_sidecar_gateway.py`、`scripts/bench_sidecar_lifecycle.py`、`tests/test_sidecar_gateway.py` 与 CI 断言无冲突。
- 镜像内容：`Dockerfile.go` 已有 `COPY scripts ./scripts`，新脚本自动进镜像；建议后续在 CI 镜像内容检查加 `python3 /app/scripts/go_sidecar_gateway.py --self-test`（本任务未改 CI）。
- `docker-compose*.yml` 无 healthcheck；镜像 `HEALTHCHECK` 仍每 30 s 探测 Go `/health` 与网关 `/health`，网关本地应答不唤醒子进程。
- 若 209/210 需要同口径内存对照：Linux 上运行 `python scripts/bench_sidecar_lifecycle.py --json`（real bridge、无 Chromium 会话），并在 `JAVSP_BRIDGE_LAZY=0/1`、`JAVSP_DESKTOP_LAZY=0/1` 四种组合采集 PSS；报告未验证项保持未验收直到该实测完成。
- 8090 Python 入口 `docker-entrypoint.sh` 未改；8092 未部署、未触碰。