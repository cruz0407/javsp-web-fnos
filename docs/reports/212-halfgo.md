# 212 · 半 Go 常驻进程生命周期（Go 服务内置按需桥接；a8a5a142 保留作对照）

- 基线：`origin/main` = `6d84604dce9b45226d434b1a9f84daaf1e5c90b7`（对照 `py-final`）。
- 分支：`cruz0407/halfgo-212`。未合并主线、未推送、未发布镜像、未碰 NAS/线上、未改 `go-full`、未动 8090 Python 入口 `docker-entrypoint.sh`、未改 `.github/workflows`。
- 提交：
  - `94eaf5a9` / `a8a5a142`：**Python 网关候选**（a8a5a142 保留在分支历史中作对照；其脚本与测试已从当前树移除，可经 `git show a8a5a142:...` 复现/测量）。
  - **`55505b8a`（本候选）**：最低限度桥接生命周期管理移入现有 Go 服务（`go/internal/sidecar`），按需模式空闲时**没有 Python 网关、也没有 Python 桥**；默认关闭（显式 `JAVSP_BRIDGE_LAZY=1` 开启），默认路径与基线一致。
  - 本报告（紧随代码提交的文档提交）。
- 与 a8a5a142 相比活跃树的差异：
  - 删除 `scripts/go_sidecar_gateway.py`、`tests/test_sidecar_gateway.py`、`tests/test_sidecar_entrypoint_e2e.py`（仅作为 a8a5a142 对照保留在历史中）；
  - 回退 `javsp_web/browser_manager.py` 的 `JAVSP_PARENT_PID` 监视（桌面不再走 Python 网关的桌面休眠候选，恢复基线）；
  - 入口 `JAVSP_DESKTOP_LAZY` 分支移除（桌面监督在两种模式下都常驻、沿用原 P6 respawn 包装）；
  - 新增 Go 实现 + Go/Python 测试 + 新对照脚本 + 新 Linux 验证脚本。

## 0. 结论摘要

1. **最低限度生命周期放入现有 Go 服务**：新增 `sidecar.BridgeManager`（`go/internal/sidecar/bridge_manager.go` + 平台进程终止文件）。在 `JAVSP_BRIDGE_LAZY=1` 时由 `javsp-go` 自己监听 `127.0.0.1:JAVSP_BROWSER_BRIDGE_PORT`（默认 8095，**仅本地回环**），冻结的 `/health` 与 `/internal/browser/*` 契约直接由 Go 进程应答；只有 `POST /internal/browser/fetch` 才 spawn `scripts/go_browser_bridge.py --port <临时回环端口>`，无会话且空闲超过 `JAVSP_BRIDGE_IDLE_SECONDS`（默认 300 s）后停止子进程。**按需路径空闲时整棵变体进程树里只有 Go 进程**（本机实测 48.3 MiB RSS，1 个进程；无 Python 网关/桥）。
2. **默认常驻回退不变**：`JAVSP_BRIDGE_LAZY` 默认 `0`，入口仍逐字启动常驻桥与桌面 respawn 包装；只有显式 `=1` 才把 8095 交给 Go 进程。桌面监督（Xvfb/x11vnc 的 P6 respawn 包装）在两种模式下都常驻保留（「沿用必要桌面监督」）。
3. **5 s 爬虫预算保持修复**：沿用 a8a5a142 验证过的冷启动异步交接——冷 `fetch` 由 Go 立即返回合成 `pending-*` job id（本机 0–31 ms），后台 goroutine 完成 spawn+转发；结果轮询返回 `pending` → 映射到桥真实 job（或启动失败 `state=error`）；`scopes/close` 取消启动中的 pending 且不转发 fetch；热路径保持同步真实 `job_id`。
4. **全部 8095 直连调用者已核对，启动无死锁**：入口在 `JAVSP_BRIDGE_LAZY=1` 时跳过“Go exec 前等待 8095 `/health`”的门（否则 Go 尚未启动必死锁），Go 在 `wire.New` 内即绑定回环 8095；`HEALTHCHECK`、CI `--probe`、Go `HTTPBrowserBackend` 继续打 8095 契约（由 Go 应答）。端口被外部桥占用时 Go 不失败，打日志并回退使用该端口上已有桥（单测覆盖）。
5. **复测**：Go 单测覆盖并发首用共享启动、pending 取消不遗留会话、活动会话 sessions 原样可见与保活、轮询不续命、子进程崩溃换代、停止中请求等下一代、Close 释放端口无孤儿、端口冲突回退、真实桥脚本集成；真实 `javsp-go` 二进制 E2E 覆盖空闲无 Python、冷 fetch 映射、会话保活/空闲停止、子进程崩溃恢复、**硬杀 Go 后桥子进程自退无孤儿**；`go vet ./...` 干净、`go test -count=1 ./...` 21 个有测试包全 ok；Python 组合 53 用例 OK（7 个既有 POSIX 跳过）。
6. **三候选对照（本机 Windows，RSS；桌面监督各栈相同已排除）**：
   - 整树空闲内存：基线 98.3 MiB（go 48.8 + 常驻桥 49.5）→ a8a5a142 Python 网关 76.4 MiB（go 48.6 + 网关 27.8）→ **Go 内置 48.3 MiB（仅 go）**；相对基线省 50.0 MiB、相对 Python 网关省 28.1 MiB。
   - 首次真正可用（fake 桥：0.8 s 冷启动 + 0.2 s 完成；以“会话可见且 result=done”为准）：基线 0.234 s；Python 网关 1.391 s；Go 内置 1.516 s（同一冷启动成本；受理 ack 仅 0–31 ms 不作判据）。
   - 首次真正可用（真实桥脚本、无效 scheme：spawn + 终态 error）：基线 0.016 s；Python 网关 1.156 s；Go 内置 1.047 s。
7. **Linux 验证仍未执行（阻塞未变）**：`scripts/verify_sidecar_linux.sh` 已更新为 Go 路径（Go vet/测试/构建、POSIX 入口/生命周期测试、真实二进制 E2E、三候选 PSS 对照、本地镜像冒烟），本机在 Git Bash 以 `ALLOW_NON_LINUX=1 SKIP_DOCKER=1` 干跑通过；本机无 Linux/Docker（`gh auth status` 超时未登录），且 `docker-fnos.yml` 的 dispatch 会推镜像（不符合“不发镜像”），故未跑远端 CI。Linux PSS/AF_UNIX/真实 Xvfb/镜像冒烟保持未验收。

## 1. 8095 直连调用者与启动顺序核对

### 1.1 全部直连 8095 的调用者（`grep 8095|JAVSP_BROWSER_BRIDGE_PORT|JAVSP_MANUAL_BROWSER_URL`）

| 调用者 | 用途 | 在 Go 内置模式下 |
| --- | --- | --- |
| Go `sidecar.HTTPBrowserBackend`（`wire.New` 用 `JAVSP_MANUAL_BROWSER_URL=http://127.0.0.1:8095` 构造；`JAVSP_BRIDGE_LAZY=1` 时改用 `manager.BaseURL()`） | `/internal/browser/{fetch,result,sessions,sessions/*,scopes/close}` | 由 Go 自己的回环监听应答/代理 |
| `docker-entrypoint-go.sh` 启动就绪门 | exec Go 前 GET `/health` 等就绪 | **lazy=1 时跳过**（Go 尚未启动，等待必死锁）；默认 lazy=0 保留原门 |
| `Dockerfile.go` HEALTHCHECK（30 s，`Dockerfile.go:152`） | GET Go 8090 `/health` + 8095 `/health` | Go 进程本地应答（即使桥在休眠） |
| CI 烟测 `python3 /app/scripts/go_browser_bridge.py --probe 127.0.0.1:8095`（`.github/workflows/docker-fnos.yml` 两处） | GET 8095 `/health` | Go 应答（`status=ok`、`service=javsp-browser-bridge`） |
| Go `ScopeManager` 交给爬虫的 `JAVSP_MANUAL_BROWSER_URL` | 指向 Go 8090 `/api/manual-browser/internal/fetch` | 不变（不是 8095） |
| 桥自身 reaper `_go_probe_target` | 探测 Go `JAVSP_WEB_PORT`（8090）result 端点 | 不变 |
| Python `browser_manager.register_scope` | URL 用 `JAVSP_WEB_PORT`（8090） | 不变 |
| `scripts/bench_tree_memory.py` | 自选 `bridge_port` 直接起桥（不经 8095 常量） | 不冲突；未改（属 209 测量工具） |
| 前端 | 无直连 8095（只经 8090 `/api/manual-browser`） | 不变 |
| `tests/test_go_desktop_entrypoint.py` | fake 环境只记录 `JAVSP_MANUAL_BROWSER_URL` | 已按新契约更新 |

其他 `JAVSP_MANUAL_BROWSER_URL` 引用（`vendor/JavSP/javsp/flaresolverr.py`、`tests/test_*`、`go/internal/sidecar/env_config_test.go` 等）均为 8090 的 Go internal 端点或测试夹具，不是 8095。

### 1.2 启动顺序与就绪死锁分析

- 基线顺序：入口起桌面 supervisor（常驻、P6 respawn）→ 起常驻桥 → 等 X socket → 等控制 socket `status` → 等桥 `/health` → `exec javsp-go`。因为 Go 不拥有 8095，所以该顺序无死锁。
- Go 内置按需模式（`JAVSP_BRIDGE_LAZY=1`）顺序：
  1. 入口起桌面 supervisor（保留必要监督）→ **不启动桥、不启动任何 Python 网关**；
  2. 等 X socket、等控制 socket `status`（桌面就绪门保留）；
  3. **跳过 8095 就绪门**，打印提示 `browser bridge ... is managed on demand by javsp-go (JAVSP_BRIDGE_LAZY=1)`，导出 `JAVSP_MANUAL_BROWSER_URL`，`exec javsp-go`；
  4. `javsp-go` 在 `wire.New` 中创建 `sidecar.BridgeManager` 并绑定 `127.0.0.1:8095`（`net.Listen("tcp4","127.0.0.1:<port>")`，仅回环），随后开始服务 8090；因此 Go 一旦开始对外服务，8095 契约就已可用（`/health` 返回 `lazy:true, bridge_state:stopped, bridge_running:false`）；
  5. Docker HEALTHCHECK 有 `--start-period=60s`，CI 先等 Go `/health` 再探 8095，均不会在 Go 绑定前命中。
- 端口冲突：若 8095 已被外部桥占用，`NewBridgeManager` 返回错误，`wire.New` 只打日志并回退到 `JAVSP_MANUAL_BROWSER_URL` 指向的该端口（不阻止 Go 启动）；`TestBridgeLazyWiringFallsBackWhenPortTaken` 覆盖。
- 仅本地监听：`BridgeManager` 固定绑定 `tcp4 127.0.0.1:<port>`，无 0.0.0.0/外网监听；HTTP handler 仍校验 `isLoopbackRemote`。
- 桌面监督：不移动、不关闭——入口 P6 respawn 包装、supervisor 单 owner flock、按需 x11vnc 全部原样；Go 的 `EnsureDesktop`/租约路径未改（本候选不包含桌面休眠）。

## 2. 实现（限定在 `go/internal/sidecar` 的 Go 侧生命周期）

### 2.1 `sidecar.BridgeManager`（`go/internal/sidecar/bridge_manager.go`）

- **配置（环境变量，与 a8a5a142 兼容）**：`JAVSP_BRIDGE_LAZY`（`=1` 启用 Go 内置管理）、`JAVSP_BROWSER_BRIDGE_PORT`（默认 8095）、`JAVSP_BROWSER_BRIDGE_SCRIPT`（默认 `scripts/go_browser_bridge.py`）、`JAVSP_BRIDGE_IDLE_SECONDS`（默认 300，负数禁用空闲退出）、`JAVSP_BRIDGE_START_TIMEOUT`（25）、`JAVSP_BRIDGE_STOP_TIMEOUT`（8）、`JAVSP_BRIDGE_FORWARD_TIMEOUT`（30）、`JAVSP_SIDECAR_TICK_SECONDS`（2）、`JAVSP_PENDING_TTL_SECONDS`（900）；Python 取 `opts.PythonPath`→`JAVSP_PYTHON`→`python3`。
- **四态与并发**：`stopped → starting → ready → stopping → stopped`（`sync.Mutex/Cond` + `generation`）。并发首用共享同一次启动：首个请求置 `starting` 并在锁外 spawn+健康探测；其他调用者等待同一代际结果（成功共享 ready，失败共享同一 `startErr`）；`stopping` 中到达的请求等待旧代结束再启动下一代；空闲扫描在锁内捕获 `(generation, port)` 后二次校验，只停止自己那一代。
- **租约/在途与空闲互斥**：`inflight` 由 `beginActive/beginPassive` 递增、`endActive/endPassive` 递减；空闲停止需 `state=ready && inflight=0 && now-lastActivity>=idle && 桥 /sessions 列表为空`。读探针（`/health`、`/sessions`、`/result`）不 spawn、不刷新 `lastActivity`，所以 HEALTHCHECK（30 s）、管理端（15 s）、noVNC 授权（100 ms）、验证等待（400 ms）不会把桥钉住。桥自身 `sessions` 含 60 s 终端记录 → 有效空闲下限 = max(配置, 60 s)，默认 300 s 满足。
- **冷启动异步交接（保持 5 s POST 预算）**：
  - 热路径（桥 `ready`）：同步转发 `/internal/browser/fetch`，返回桥真实 `job_id`（与基线同形状）。
  - 冷路径：校验 JSON 后立即返回 `{"job_id":"pending-<random>"}`；`pendingWorker` goroutine 调 `beginActive(deadline)` 共享启动 → 转发 fetch 获取真实 job id → `starting → ready`；失败（超时/提前退出/非 200/无 job id）→ `state=error, error_code=browser_start`。
  - `GET /internal/browser/result/pending-*`：`starting` → `200 {"state":"pending"}`（不阻塞）；`error` → `200 {"state":"error","error":...,"error_code":...}`；`ready` → 带原 query（token）转发桥 `/result/<realJob>`。
  - `POST /internal/browser/scopes/close`：把 `starting` 的 pending 标为 `error/scope_closed` 并取消（后台线程不再转发 fetch），再按桥是否就绪转发或返回 `{"ok":true}`。pending 表按 TTL（900 s）与 128 上限清理。
- **其余契约**：`/health` 本地应答（`status/service/sessions/lazy/bridge_running/bridge_state`，就绪时向桥取真实 sessions 数，失败不报错、不唤醒）；`/sessions` 就绪直通原文、否则 `{"sessions":[]}`；`refresh/extend` 未就绪 `null`、`cancel` 未就绪 `{"ok":false}`、`result` 未命中 404 固定文案；未知路径 404 `{"detail":"not found"}`；非回环 403；请求体上限 1 MiB（`请求内容过大` / `请求内容格式无效`）。
- **子进程与清理**：
  - spawn `python python scripts/go_browser_bridge.py --port <临时回环端口>`，环境注入 `JAVSP_BROWSER_BRIDGE_HOST=127.0.0.1`、`JAVSP_PARENT_PID=<javsp-go pid>`；
  - `bridge_proc_unix.go`：`Setpgid` 新进程组，停止时 `SIGTERM` 整组 → 超时 `SIGKILL` 整组；`bridge_proc_windows.go`：`Process.Kill`；
  - 子进程退出由 `cmd.Wait()` goroutine 关闭 `exited` channel 通知；监视 tick 发现异常退出转 `stopped`，下次 fetch 起新代；
  - `Close()`（App closer）幂等：置 `closing`、`server.Shutdown`、终止当前子进程/等待在途启动退出、释放 8095 监听；桥脚本保留 `JAVSP_PARENT_PID` 监视（94eaf5a9 加入），Go 被硬杀时子进程约 1 s 内自退。
- **测试专用接缝（同包未导出字段）**：`BridgeManagerConfig.spawn` / `terminate` 供单测用测试二进制充当 fake 桥、确定性阻塞 stop 窗口；不暴露到生产配置。
- **未改 Go 其他逻辑**：`HTTPBrowserBackend`、`ScopeManager`、`ControlHandler`、`DesktopHandler`、`verif`、`discovery` 全部复用现有接口；`wire.New` 仍用 `HTTPBrowserBackend` 指向 Go 自己的回环 8095。

### 2.2 共享文件集成点（尽量限定 sidecar 包）

| 文件 | 性质 | 改动 |
| --- | --- | --- |
| `go/internal/sidecar/bridge_manager.go`、`bridge_proc_unix.go`、`bridge_proc_windows.go` | 新增（sidecar 包内） | 生命周期管理器 + 平台进程终止 |
| `go/internal/sidecar/bridge_manager_test.go` | 新增（sidecar 包内） | 11 个生命周期/契约/真实脚本测试 + helper 进程 |
| `go/internal/wire/app.go` | **共享文件（唯一改动的非 sidecar Go 文件）** | `log` import；`App.BridgeManager` 字段；`New` 中 `JAVSP_BRIDGE_LAZY=1` 分支（启动 manager、注册 closer、backend 指向 `manager.BaseURL()`，绑定失败回退）；共 23 行 |
| `go/internal/wire/bridge_lazy_test.go` | 新增测试 | 3 个集成测试：lazy 启动 manager + 空闲 health、端口占用回退、默认关闭保持常驻 backend |
| `docker-entrypoint-go.sh` | 共享文件 | 默认 `JAVSP_BRIDGE_LAZY=0`；lazy=1 时不起桥/不起网关、跳过 8095 预就绪门并提示由 javsp-go 管理；桌面 supervision 与其它就绪门保持；删除 `JAVSP_DESKTOP_LAZY`/`start_sidecar_gateway` |
| `scripts/go_browser_bridge.py` | 共享文件（94eaf5a9 已改，本提交沿用） | `--port`/`--parent-pid`/`JAVSP_PARENT_PID` 监视、实际端口输出；Go 管理器依赖这些参数 |
| `javsp_web/browser_manager.py` | 共享文件 | **回退到基线**（a8a5a142 的父进程监视仅服务 Python 网关桌面休眠；本候选不管理桌面） |
| `scripts/bench_sidecar_lifecycle.py` | 新增对照脚本 | 三候选整树空闲内存 + 首次真正可用对照（见 §5） |
| `scripts/verify_sidecar_linux.sh` | 新增 Linux 验证脚本 | 见 §6 |
| `tests/test_bridge_lazy_go_e2e.py` | 新增 E2E 测试 | 真实 `javsp-go` 二进制 + fake 桥子进程全生命周期（含硬杀清理） |
| `tests/test_go_desktop_entrypoint.py` | 共享测试 | 原 P6 4 用例固定 `JAVSP_BRIDGE_LAZY=0` 走常驻路径；新增 lazy=1 入口契约用例（桌面监督保留、入口不 spawn 桥/网关、跳过 8095 门、把 `JAVSP_BRIDGE_LAZY`/脚本/URL 交给 Go） |
| 删除：`scripts/go_sidecar_gateway.py`、`tests/test_sidecar_gateway.py`、`tests/test_sidecar_entrypoint_e2e.py` | a8a5a142 对照物 | 仅保留在 a8a5a142 历史中，不在当前树/镜像中 |

## 3. 复测与结果（本机 Windows 11 / Python 3.12.10 / Go 1.22.12）

### 3.1 Go（`/c/Users/CRUZ/go-toolchain/go/bin/go` = go1.22.12，与 `go.mod`/CI 一致；`CGO_ENABLED=0`）

| 命令 | 结果 |
| --- | --- |
| `go vet ./...` | 干净（退出 0） |
| `go test -count=1 ./...` | **21 个有测试的包全部 ok**（sidecar 25.1 s、wire 44.5 s，含本提交新测试；另 4 个无测试包） |
| `go test -count=1 -run TestBridgeManager -v ./internal/sidecar` | 全部通过：`IdleProbesDoNotSpawn`、`ConcurrentFirstUseSharesStart`、`ColdFetchMapsResult`、`PendingCancelledByScopeClose`、`StartFailureReportedAndRetried`、`SessionsVisibleAndKeepalive`、`ChildCrashRecovery`、`RequestDuringStopWaitsForNextGeneration`、`CloseStopsChildAndFreesListener`、`PortConflictReturnsError`、`RealBridgeScriptIntegration` |
| `go test -count=1 -run TestBridgeLazy -v ./internal/wire` | 3 个通过：`StartsLoopbackManager`、`FallsBackWhenPortTaken`、`OffKeepsResidentBackend` |
| `go build -trimpath -buildvcs=false -ldflags='-s -w' -o javsp-go.exe .` | 成功（24 MB，本地用于 E2E/bench） |

复测覆盖：并发首用（8 并发 fetch 共享 1 次 spawn、全部 200 `pending-*`、转发 8 次、热 fetch 返回 `job-*`）、取消 pending（`scopes/close` 后 result=`state=error,error_code=scope_closed` 且桥从未收到 fetch）、会话可见与保活（2 条 session 原样透传、`health.sessions=2`、有会话跨越空闲窗不退出、清空后密集 health/sessions 轮询仍停止且 spawns 仍 1）、子进程崩溃（杀掉子进程 → 检测 stopped → 下次 fetch 新 pid、spawns=2）、退出清理（`Close` 停子进程、释放 8095、重复 Close 安全）、停止中请求（terminate 阻塞期间 accept pending 并等待，释放后第 2 代启动，spawns=2、旧代已死）、端口冲突、真实桥脚本（真实 `go_browser_bridge.py` 经 Go 管理器 spawn，`ftp://invalid/` fetch → pending → 终态 error，health 显示 bridge_running）。

### 3.2 Python / E2E / 静态

| 命令 | 结果 |
| --- | --- |
| `JAVSP_GO=... python -m unittest tests.test_bridge_lazy_go_e2e -v` | **OK**（构建真实 `javsp-go` 二进制 + fake 桥：空闲探针不 spawn；冷 fetch ack<0.5 s、session 可见、result 映射 done；保活与轮询不续命；杀子进程恢复新代；**硬杀 Go 后子进程经 `JAVSP_PARENT_PID` 自退、端口释放、零孤儿**） |
| `JAVSP_GO_BINARY=<built> python -m unittest tests.test_bridge_lazy_go_e2e tests.test_idle_desktop tests.test_manual_browser tests.test_browser_uc tests.test_desktop_lease` | **53 tests OK（skipped=7：Windows 无 AF_UNIX 的既有 POSIX 用例）** |
| `python -m unittest tests.test_go_desktop_entrypoint` | 5 tests skipped（POSIX-only；新增 lazy 入口契约用例在 Linux 运行） |
| `python scripts/go_browser_bridge.py --self-test` | ok |
| `ruff check scripts/bench_sidecar_lifecycle.py tests/test_bridge_lazy_go_e2e.py tests/test_go_desktop_entrypoint.py` | All checks passed |
| `bash -n docker-entrypoint-go.sh`、`sh -n scripts/verify_sidecar_linux.sh` | 语法通过 |
| `ALLOW_NON_LINUX=1 SKIP_DOCKER=1 sh scripts/verify_sidecar_linux.sh`（Git Bash + go + python3 shim） | 退出 0：静态契约、bridge self-test、`go vet`+sidecar/wire tests+构建、Python 回归（含真实 Go E2E）、三候选 bench 全跑通（Windows 上 PSS 缺失仅 WARN）、Docker 跳过 |

## 4. 三候选对照（整树空闲内存 + 首次真正可用）

`python scripts/bench_sidecar_lifecycle.py --go-binary <built javsp-go>`（本机 Windows 11，RSS 口径；桌面 supervisor/Xvfb 各栈完全相同，未纳入受影响树，Linux 基线 52.0+15.8=67.8 MiB 见 189 B11）：

### 4.1 整树空闲内存（Go 进程树 + 该候选的旁路进程树）

| 候选 | 整树 RSS | 组成 | 与基线差 |
| --- | ---: | --- | ---: |
| baseline（常驻桥，`JAVSP_BRIDGE_LAZY=0`） | **98.3 MiB** | go 48.8 + 真实 `go_browser_bridge.py` 49.5（2 进程） | — |
| a8a5a142 Python 网关 | **76.4 MiB** | go 48.6 + Python 网关 27.8（2 进程） | −21.9 MiB |
| **本候选 Go 内置**（`JAVSP_BRIDGE_LAZY=1`） | **48.3 MiB** | go 48.3（**1 进程，无 Python 网关/桥**） | **−50.0 MiB（−50.9%）** |

### 4.2 首次真正可用时间（不以受理时间为判据）

fake 桥：冷启动延迟 0.8 s、会话 0.2 s 后完成；判据 = `GET /internal/browser/sessions` 出现 `sess-bench` **且** result 轮询返回 `state=done`。

| 候选 | POST 受理 ack（仅参考） | **首次真正可用** |
| --- | ---: | ---: |
| baseline（桥已常驻） | 0.031 s | **0.234 s** |
| a8a5a142 Python 网关 | 0.016 s | **1.391 s** |
| 本候选 Go 内置 | 0.016 s | **1.516 s** |

真实 `scripts/go_browser_bridge.py`（无效 scheme `ftp://invalid/`：完整 Selenium 导入但不启动 Chromium；判据 = result 首次非 `pending`）：

| 候选 | POST 受理 ack（仅参考） | **首次终态结果** |
| --- | ---: | ---: |
| baseline（桥已常驻） | 0.000 s | **0.016 s**（state=error） |
| a8a5a142 Python 网关 | 0.000 s | **1.156 s**（state=error） |
| 本候选 Go 内置 | 0.031 s | **1.047 s**（state=error） |

结论：冷启动成本由 Python 桥导入决定（约 1 s，Windows 缓存波动 0.6–2.3 s），Go 内置与 Python 网关在该项相当（Go 略快）；受理 ack 两者都是毫秒级（异步交接），不能代表可用；**主要收益是空闲内存/进程数**：Go 内置空闲时变体树只剩 1 个 Go 进程。桌面 supervisor/Xvfb（各栈相同，Linux 基线约 67.8 MiB RSS）未在本机测（Windows 无 AF_UNIX/Xvfb），在完整容器空闲口径下三栈都应加上这一常量（实际 Linux 数值由 verify 脚本的 PSS 对照验证）。

## 5. Linux 验证脚本、命令与阻塞

`scripts/verify_sidecar_linux.sh`（全程隔离，不登录 registry、不推镜像、不改 git；只在本地打 tag）：

1. 静态契约：默认 `JAVSP_BRIDGE_LAZY:-0`、入口保留常驻桥、不出现 `go_sidecar_gateway.py`、Dockerfile `COPY scripts`/`CMD`/HEALTHCHECK 8090+8095；
2. `go_browser_bridge.py --self-test`；
3. Go：`go vet ./...`、`go test ./internal/sidecar/... ./internal/wire/...`（`FULL_GO_TESTS=1` 跑全量）、构建 `javsp-go`；
4. Python：`tests.test_go_desktop_entrypoint`（含 P6 4 用例 + Go 内置 lazy 入口契约）、`tests.test_bridge_lazy_go_e2e`（真实 Go 二进制）、桌面/手动/UC/租约回归（有 selenium 时）；
5. 三候选对照脚本（Linux 读取 `/proc/<pid>/smaps_rollup` 的 Pss + VmRSS，含 fake 与真实桥首次真正可用，断言 PSS 字段存在）；
6. 可选 Docker（`SKIP_DOCKER=1` 跳过）：本地 tag 构建；容器内脚本检查；默认模式冒烟（Go `/health`、bridge probe、X99）；`-e JAVSP_BRIDGE_LAZY=1` 容器检查：8095 `/health` 由 Go 应答（`lazy:true, state:stopped, sessions:0`）、`/proc` 无 `go_browser_bridge.py`/`go_sidecar_gateway.py`、X99 仍在（桌面监督保留）；随后用 `ftp://invalid/` 冷 fetch 触发按需 spawn，确认 `/proc` 出现 `go_browser_bridge.py` 且 result 到终态，再清理容器。

本机干跑：`PATH=<python3 shim>:/c/Users/CRUZ/go-toolchain/go/bin:$PATH ALLOW_NON_LINUX=1 SKIP_DOCKER=1 sh scripts/verify_sidecar_linux.sh` → **退出 0**（PSS 缺失在 Windows 只 WARN）。**正式 Linux 运行未执行**。

阻塞：
- 本机无 Linux/WSL（`wsl` 仅有未安装桩）、无 Docker（`which docker` 空）；
- `gh auth status` 报 `X Timeout trying to log in to github.com account cruz0407 (keyring)` → 无法推送分支或 dispatch workflow；
- 现有 `docker-fnos.yml` 触发分支不含本分支，`workflow_dispatch` 的 go-prod/go-preview 会 `docker push` 镜像，不满足“不发镜像”；`tree-memory.yml`/`perf-compare.yml` 不推镜像但不覆盖本验证且需 dispatch 认证。

给协调者的命令（Linux runner / 有 docker 的机器）：

```sh
sh scripts/verify_sidecar_linux.sh                 # 全套（含本地镜像冒烟，不推送）
SKIP_DOCKER=1 sh scripts/verify_sidecar_linux.sh    # 无 docker：Go+Python+真实二进制 E2E+Linux PSS 对照
FULL_GO_TESTS=1 sh scripts/verify_sidecar_linux.sh  # 另跑全量 go test ./...
python3 scripts/bench_sidecar_lifecycle.py --json --go-binary <built javsp-go>  # 单独取三候选 PSS/RSS/首用
```

## 6. 未验证项（保持未验收）

1. **Linux PSS 未实测**：只有 Windows RSS；`bench_sidecar_lifecycle.py` 的 `/proc/.../smaps_rollup` PSS 分支与 `verify_sidecar_linux.sh` 的 Linux 断言未在 Linux 运行（本机干跑仅 RSS 并 WARN）。
2. **POSIX-only `tests/test_go_desktop_entrypoint.py` 在本机全部 skip**（含新增 Go 内置 lazy 入口契约用例与既有 P6 4 用例），需 Linux runner 运行。
3. **真实 AF_UNIX 控制 socket/桌面监督/真实 Xvfb+x11vnc**：本候选未改桌面路径；真实 Xvfb 与 noVNC 会话连续性、`EnsureDesktop` 对实际 supervisor 的调用未在本机运行（既有 POSIX 测试 + 镜像冒烟覆盖）。
4. **真实镜像构建/容器冒烟**：`Dockerfile.go` 未构建；`verify_sidecar_linux.sh` 的 Docker 段未执行；默认模式原有 CI 断言未在 CI 实跑。
5. **真实人工验证 + Chromium 全链路**：未在 Windows 运行浏览器会话；冷启动预算用真实桥脚本 + 无效 scheme 验证了 spawn/映射/终态，真实挑战→人工窗口→完成链路需 Linux/浏览器环境（a8a5a142 亦未端到端跑真实 Chromium）。
6. **Go CGO/`-race`**：本机 `CGO_ENABLED=0`；`internal/imaging` libwebp golden 与 `-race` 未跑（CI Linux 用 CGO）。
7. **`bench_tree_memory.py` / tree-memory.yml 未改**（属 209 测量与共享 CI）：若要整树 1000 部对照，需协调者指定人把 Go 按需模式进程图（Go 自持 8095、按需桥子进程）纳入。

## 7. 回退、集成与取舍

- 默认即基线：`JAVSP_BRIDGE_LAZY` 默认 `0`，不改任何环境变量就是原常驻桥 + 桌面 respawn 包装；显式 `-e JAVSP_BRIDGE_LAZY=1` 才启用 Go 内置按需生命周期；再回退只需去掉该变量（无需改镜像）。
- 取舍说明：
  - Go 内置方案避免了“为休眠 Python 再常驻 Python 网关”，空闲无 Python；代价是 Go 进程常驻内存增加极小（Go 本身已常驻，8095 回环监听 + 状态机，本机 Go RSS 48.3 vs 基线 48.8，在波动内），实现落在 `go/internal/sidecar` 与 `wire/app.go` 一个分支。
  - 非 lazy 模式不启动 `BridgeManager`（`wire.New` 不建监听），对现有测试/行为零影响。
  - 若最终决定继续保留 Python 网关候选，可检出 `a8a5a142` 对照；本分支最新提交为 Go 内置候选。
- 共享文件集成点：`go/internal/wire/app.go`（唯一非 sidecar Go 改动，23 行）、`docker-entrypoint-go.sh`、`scripts/go_browser_bridge.py`（94eaf5a9 的 `--port`/`--parent-pid` 改动沿用）、`tests/test_go_desktop_entrypoint.py`；新增文件全部独立，无冲突。
- 8090 Python 入口未改；8092 未部署；未发镜像、未合主线。
