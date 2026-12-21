# 240 · Go 入口启动阻塞：容器重启到 HTTP 就绪约 5.29 秒

- 基线：`moonjelly` 工作区 `79f1ccce`（含 233 排查记录）。生产参照：`javsp-web-fnos`（Go 镜像），测试实例 `javsp-web-fnos-scope-test`，`JAVSP_BRIDGE_LAZY=1`。
- 边界：仅本地脚本级时序验证、Go/Python 单测与本地提交；未碰测试容器/生产/NAS，未推送、未合并、未部署。
- 结论：**根因是 `docker-entrypoint-go.sh` 在 `exec javsp-go` 之前串行等待桌面/桥就绪**。Go 进程自身绑定很快，但入口要先等桌面 supervisor 的 Python import + Xvfb 启动（X socket），再等 control socket 应答，非 lazy 模式还要等浏览器桥 `/health`，这些等待发生在 Web 端口监听之前，所以「首次打开登录页等约 5 秒，就绪后正常，仅 Go」。本任务已把 Web 服务与桌面/桥就绪解耦，并补齐桌面稍晚就绪时的重试与明确错误。

## 1. 根因定位（入口阻塞链）

`docker-entrypoint-go.sh`（修复前）在 `exec "$app_dir/javsp-go"` 前依次阻塞：

1. `update-ca-certificates`（与 Python 入口共有）。
2. `start_desktop_supervisor` 后台启动后，入口前台等待 `X${display}` socket（最多 100×0.1s=10s）。桌面 supervisor 是 `python3 -m javsp_web.browser_manager --desktop-supervisor`：先 import 整个 `browser_manager`（本机 0.56–0.64s，NAS 上更慢），再 `run_supervisor()` 里 `ensure_display()` 才启动 Xvfb 并等 socket。
3. 再等 `$JAVSP_XDESKTOP_CONTROL` 应答 `status`（最多 100 次，每次独立 python3 进程 + 1s timeout + 0.1s sleep）。control socket 在 supervisor 的 `ensure_display()` 返回之后才 `serve_control()` 绑定，所以这一步实际又串了一轮 Python 启动/调度时间。
4. 非 lazy 模式再等浏览器桥 `/health`（又一个 python3 进程 + `go_browser_bridge.py` 的 `import browser_manager`）。`JAVSP_BRIDGE_LAZY=1` 时跳过此步（测试实例正是 lazy=1），但仍保留 2/3 两段等待。
5. 上述全部完成后才 `exec javsp-go`；Go 二进制本地冷启动到 `/health` 仅 92–284ms（见 233 报告），Python 自身 `uvicorn` 冷启动 1.05–1.89s。

对照 `docker-entrypoint.sh`（Python 版）：只等 X socket 后立即 `exec python -m javsp_web.app_supervisor`，**不等 control socket、不等桥**，浏览器会话在进程内。因此 Go 独有额外等待 = control socket 就绪 +（默认模式）桥 `/health`，叠加 supervisor import/Xvfb 的就绪时间，正好解释「Go 版部署后首次打开网页卡约 5 秒、后续不卡」。

卡尺数据与入口链一致：`trim-cli restart` 返回约 2.47s（容器运行时重启），从开始到 8092 `/health` 首次 200 约 5.29s（剩余约 2.8s 落在容器入口的上述预等待 + Go 绑定），`/health` 后访问 `/` 仅 0.01s（Web 自身不慢）。

## 2. 脚本级时序验证（修复前/后）

本地无 Linux/Docker，按入口脚本真实调用方式做脚本级时序仿真：fake `python3` 模拟慢桌面 supervisor（3s 后才创建 X socket + control 就绪标记）与慢桥（2s），fake `javsp-go` 记录启动时刻；`JAVSP_X11_SOCKET_DIR` 指向临时目录，入口逻辑与真实脚本一致（`update-ca-certificates`/`id` 桩）。

| 模式 | 修复前 Go 收到 exec 的时间（从启动入口计） | 修复后 |
| --- | ---: | ---: |
| `JAVSP_BRIDGE_LAZY=1` | **3634 ms**（等完 3s Xvfb + control 探针后才 exec） | **285 ms**（含 Git-Bash/MSYS 进程启动约 230ms；Go 启动日志早于 supervisor/bridge 的 python3 启动日志，入口等待≈0） |
| `JAVSP_BRIDGE_LAZY=0`（默认常驻桥） | 同样被 3s Xvfb/control 阻塞（桥 2s 就绪后仍要等前两步） | **255 ms**（同上；`go-start` 时间戳在 bridge/supervisor python3 调用前约 15–30ms） |

修复后调用时间线（lazy 仿真，Windows 毫秒时间戳）：`go-start ...727`，`python3 -m javsp_web.browser_manager --desktop-supervisor ...760`；常驻模式：`go_browser_bridge.py ...593`，`go-start ...608`，`desktop-supervisor ...630`。即 Web 进程先 exec，桌面/桥随后在后台起来。

> 说明：本地 Windows 伪延迟验证的是「入口是否还等待」这一控制流；容器内 `/health` 的真实下降幅度需在 Linux/容器上复测（本环境无 Docker）。

## 3. 修复内容

### 3.1 `docker-entrypoint-go.sh`

- 删除 `exec javsp-go` 前的 X socket 前台等待、control socket 应答等待、桥 `/health` 等待。
- 保留后台桌面 supervisor 常驻/拉起循环（单 owner flock + respawn + 另行 owner 时 stand down 逻辑不变）与常驻桥后台启动（`JAVSP_BRIDGE_LAZY=0`）；lazy 模式仍不启动桥/Python 网关，并保留 `managed on demand by javsp-go` 日志。
- 就绪检查移入**后台诊断 watchdog 子 shell**：仍会在超时（10s）后输出原有三条 warning（`X display ... did not become ready` / `desktop supervisor ... did not become ready` / `browser bridge ... did not become ready`），但不再阻塞 Go 监听。
- `JAVSP_MANUAL_BROWSER_URL` 导出与 `exec javsp-go` 参数不变；`scripts/verify_sidecar_linux.sh` 与 CI 对入口的静态断言（lazy 默认、桥后台启动、`managed on demand`、`exec "$app_dir/javsp-go"`、`sh -n`）全部保持通过。

### 3.2 Go `internal/sidecar/novnc.go`（首次 noVNC 查看器）

- 新增 `VNCProxyConfig.DesktopWait`（默认 12s）。`ServeVNC` 不再只尝试一次 `EnsureDesktop + dial`：在桌面 supervisor / x11vnc 尚未就绪时，按 150ms 间隔重试（每次重试前仍做授权/`Superseded` 检查），超时后返回原 `502 vnc unavailable` 明确错误。
- 已运行 x11vnc 但 control socket 缺失/过期的场景仍**立即**放行（`EnsureDesktop` 失败很快，首次 dial 成功即退出循环），不破坏既有「stale socket 下 viewer 仍能连上既有 x11vnc」语义与测试。

### 3.3 Python 手动验证/Google 浏览器链路（桌面稍晚就绪重试）

- `javsp_web/browser_manager.py`：新增 `_x11_display_socket()` / `wait_for_display_socket()` / `wait_for_display_ready()` / `wait_for_x11_display()`（`DISPLAY_WAIT_SECONDS = 15.0`，可用 `JAVSP_X11_SOCKET_DIR` 覆盖 X socket 目录）。`BrowserManager.fetch` 在创建 Selenium driver 前（仅 `JAVSP_GOOGLE_BROWSER_VNC=1` 的容器有头模式）等待 X socket，期间继续执行 `check()`（取消/超时仍即时生效）；15s 内未就绪则以 `X 显示不可用，人工验证浏览器无法启动` 失败并映射为 `browser_start` 错误码（明确错误，不再在 Selenium 内抛出含糊的启动失败）。
- `javsp_web/tasks.py::_google_images_with_chromium`：有头 Google 浏览器在 `webdriver.Chrome` 前同样调用 `wait_for_x11_display()`，超时报 `X 显示不可用，Google 浏览器无法启动`，并沿既有 `finally` 释放桌面租约与进程内锁。
- Go `browser.EngineFromEnv=go` 引擎本身通过 `XDesktopLease` 的 100ms 重试循环获取 control socket；supervisor 只有在 `ensure_display()` 成功后才绑定 control socket，因此租约成功即 X display 就绪，无需额外改动。

### 3.4 测试

- `tests/test_go_desktop_entrypoint.py`：更新为异步就绪契约；fake supervisor/bridge 支持 `FAKE_SUPERVISOR_DELAY` / `FAKE_BRIDGE_DELAY`；新增 `test_go_exec_is_not_blocked_by_slow_desktop_and_bridge` 与 `test_lazy_bridge_is_managed_by_go_and_entrypoint_spawns_no_python_gateway` 的非阻塞时序断言（Go 必须在 Xvfb/桥存在前已 exec，<1.5s），保留单 owner、崩溃拉起、stand-down、缺失 owner 异步 warning、lazy 不启动桥/网关与 env 传递断言。
- `tests/test_manual_browser.py`：新增晚到 X display 下首次人工验证等待后成功、缺失 X display 时 `X 显示不可用` + `browser_start` 错误码两个测试。
- `go/internal/sidecar/novnc_test.go`：新增 `TestServeVNCWaitsForLateDesktop`（DialVNC 前两次失败、第三次成功，握手仍 101）。

## 4. 验证结果

| 检查 | 结果 |
| --- | --- |
| 脚本级时序仿真（入口控制流） | 修复前 lazy 3634ms；修复后 lazy 285ms / resident 255ms（含 MSYS 启动 ~230ms，Go 在 supervisor/桥之前 exec） |
| `sh -n docker-entrypoint-go.sh` + entrypoint 静态契约 grep | 通过 |
| `go test ./internal/sidecar/... ./internal/browser/...` | 通过（sidecar 10.79s / browser 11.33s）；`-run 'TestServeVNC|TestEnsureDesktop'` 全 PASS，其中 `TestServeVNCWaitsForLateDesktop` 0.31s |
| `go vet ./internal/sidecar/... ./internal/browser/... ./internal/wire/...` + `go build` | 通过 |
| Python：`tests.test_manual_browser test_manual_browser_api test_desktop_lease test_idle_desktop test_bridge_scope_contract` | 69 tests OK（7 skipped，POSIX-only） |
| Python：`tests.test_bd_fingerprint test_browser_uc` | 13 tests OK |
| Python：`tests.test_go_desktop_entrypoint` | 本地 Windows 5 tests skipped（无 `socket.AF_UNIX`/POSIX），需 Linux CI 实跑 |

## 5. 失败与未验项

- 本地无 Linux/Docker/WSL：**未实测容器重启到 8092 `/health` 的真实新耗时**，也未实测容器内首次 noVNC 查看器/首次人工验证（桌面晚到 1–3s）的端到端时间；需要 Linux runner/测试实例复测（预期 `restart→health` 减少约 2–3s，接近容器运行时重启 + `update-ca-certificates` + Go 绑定）。
- `tests/test_go_desktop_entrypoint.py` 在本地被跳过（Windows 无 AF_UNIX）；其 Linux 运行未在本次会话内执行。
- Python 入口 `docker-entrypoint.sh` 仍保留 X socket 前台等待（与 Go 共有基线，未在本次改动范围；Go 独有额外等待已移除）。若后续复测仍见 Python 启动慢，可单独评估把该等待也异步化。
- 未改鉴权、会话、缓存头与安全逻辑；未推送/合并/部署。