# 233 人工验证 Chromium 过期/取消后及时并完整释放（进程树 + 临时 profile + 会话文件页）

- 基线：`main` `c9a5e1de`（`fix(entrypoint): Web 服务不再等待桌面/桥就绪…(240)`）。
- 工作区/分支：`javsp-web-fnos` 独立工作区，临时非发布分支 `cruz0407/copepod`（仅本地与临时分支 Linux CI；**未推送 main、未合并、未部署、未触碰 NAS/生产/真实账号媒体库**）。
- 代码提交：`dcd97009`（主体）、`3f791df5`、`217527bf`；本报告与证据为后续文档提交（本地 SHA 见交付消息 / `git log`）。
- 生产现场证据（用户提供，19h/1144 条 memory-monitor）：平时 current 约 150–170 MiB、file 12–24、anon 约 130；14:01 Chromium 7 进程（PSS 155/100/66 MiB），current 854、file 449、anon 361、active_file 407；14:02 Chromium 退出后 anon 回 137，但 file 仍 439（active_file 420），Go heap 仅 29.8 MiB。
- 结论先行：**Linux CI 真实 Chrome 验证（2026-12-22，run 51088924059）**：会话 15 个进程 → 0（超时/取消/关闭触发到进程归零 253–357 ms）；`posix_fadvise(DONTNEED)` 释放本会话采集文件 276–311 个、约 **718–722 MiB**；cgroup `file` 在 Chromium 退出后仅降 0.8–20.7 MiB，**fadvise 后降至 3727.7 MiB（较退出后下降约 350 MiB）**，`active_file` 415–434 MiB → **73.1 MiB**；临时 profile 全部删除；5/5 场景通过。证据见 `docs/reports/233-evidence/`。

## 1. 生产实际由哪一路启动 Chromium（调查结论，非猜测）

沿代码与入口脚本逐段核对：

1. `docker-entrypoint-go.sh` 是 Go 生产镜像（`Dockerfile.go` / `docker-compose.fnos.yml`）的入口：它只启动 `python3 -m javsp_web.browser_manager --desktop-supervisor`（Xvfb/x11vnc 桌面监督）与 `scripts/go_browser_bridge.py`（默认常驻；`JAVSP_BRIDGE_LAZY=1` 时由 Go 内 `sidecar.BridgeManager` 按需拉起），随后 `exec javsp-go`；**没有设置 `JAVSP_BROWSER_ENGINE`**。
2. `go/internal/browser/engine.go`：`EngineFromEnv()` 默认 `python`；只有显式 `JAVSP_BROWSER_ENGINE=go` 才走 Go/rod 引擎。`go/internal/wire/app.go` 在默认下把 `sidecar.HTTPBrowserBackend{BaseURL:JAVSP_MANUAL_BROWSER_URL}` 接到 `127.0.0.1:8095`。
3. 手动浏览器实际链路（生产默认）：
   `Go 验证中心/任务` → `Go ScopeManager(令牌/预算)` → `verif.BrowserAdapter` / `taskscan` → `HTTPBrowserBackend` → `go_browser_bridge.py`（`/internal/browser/{fetch,result,sessions,scopes/close}`）→ `javsp_web.browser_manager.BrowserManager`（Selenium + 可选 undetected-chromedriver 补丁 + `ReapingChromeService`）→ `python -m javsp_web.browser_reaper -- chromedriver`（subreaper 包装）→ `chromedriver` → headed **Chromium**（`--user-data-dir`/`--disk-cache-dir`/`--crash-dumps-dir` 指向临时目录，`DISPLAY=:99`）。
   - 桌面监督 `DesktopSupervisor` 只拥有 Xvfb/x11vnc（以及跨进程 `browser-acquire` 租约），**不启动 Chromium**。
4. 触发/终止语义（改动前已核对）：
   - `Cancel`（界面取消/替代旧榜）：Go `VerificationRegistry.Cancel` → `Backend.Cancel(sessionID)` → 桥 `DELETE /internal/browser/sessions/{id}` → `BrowserManager.cancel`；若 `rec.SessionID` 尚未回填则退回 `finish→CloseScope→POST /scopes/close`，桥在 `close_scope(scope)` 里按名或 Go 令牌探针关闭。
   - `Scope` 关闭/任务结束/超时：Go `CloseScope(task_id/scope)` → 桥 `scopes/close`；`VerificationRegistry.run` 在 300s(+20s) 截止后 `finish→closeScope`；`javranking`/`taskCancelHandler` 同样即时调用。
   - 超时：Python `fetch` 会话自身有 `deadline/expires_at`（`effective = min(timeout, manual_timeout, scope_remaining)`），到期由 fetch 循环 `check()` 结束；`_PageWatch` 在自动预算耗尽且挑战仍在自动推进时给一次 `MANUAL_FALLBACK_SECONDS` 操作员窗口（旧语义，本轮保留）。
   - 成功后的复用：`finally` 保留 driver `IDLE_REUSE_SECONDS=60s`（且不超过 scope deadline），由 `threading.Timer` 到期 `_expire_idle` 关闭；下次同 owner 续取沿用，不同 owner 立即驱逐。
   - 桥空闲：常驻桥每 30s `_reaper` 探测 Go 令牌（Go 重启/令牌失效→关闭）；`BridgeManager` 空闲 300s 且无会话才停桥；桥进程收到 SIGTERM/父进程消失（`JAVSP_PARENT_PID`）会 `browser_manager.shutdown()`。
   - 临时 profile：改动前 `create_driver` 未显式传 `--user-data-dir`/`--disk-cache-dir`（由 chromedriver 自建隐式临时目录，强杀/异常退出可能残留，且无法精确归属文件）；`rod` Go 引擎使用 `os.MkdirTemp(ProfileRoot,"javsp-browser-")` 并在 `Close` 删除目录，但同样**不做 page cache 释放**。
5. 生产内存高来自 **Python/Selenium 路的 Chromium**（默认引擎），Go/rod 路为可选 `JAVSP_BROWSER_ENGINE=go`；本轮两路都补齐释放，归属见 §3。

## 2. 现状时序缺陷与隔离复现（改动前，已用日志/假树证明）

本地隔离脚本（不启动真实 Chromium，假 driver/进程表；结果存档 `233-evidence/local-repro.json`）：

| 缺陷 | 复现方法 | 改动前观察 | 原因 |
| --- | --- | --- | --- |
| 到期释放被阻塞调用拖慢 | `BrowserManager.fetch(timeout=0.2s)`，假 `driver.page_source` 阻塞 2.0s（模拟 Selenium HTTP 读挂起） | `driver.quit()` 在 **2.172s** 才调用（超期后 1.972s），fetch 线程 2.0s 才返回 | 截止只在 fetch 循环每 0.25s 的 `check()` 或下一次读取返回后才被发现 |
| 旧会话清理误杀新会话 | A 完成后 arm 空闲定时器；B（新会话）完成后 arm 60s 空闲；触发 A 的旧 `_expire_idle` 回调 | 新会话 B 的 `driver.quit` 被立即调用（`closed=True`） | `_expire_idle` 无 generation/到期时间校验，只抢 `operation` 锁即关闭 |
| 退出后文件页不释放 | Linux CI 实测 | Chrome 退出后 cgroup `file` 仅 4094.8→4077.8 MiB（−0.8～−20.7 MiB）；`active_file` 仍 400+ MiB | 无 `posix_fadvise`；Chromium 二进制/共享库/资源 `.pak` 与临时 profile 页面留在 cgroup page cache |
| 未确认进程树 | 代码审查 + 假树 | `_close_driver` 仅 `driver.quit()` 且 `except: pass`；Selenium/桥被强杀（如桥组 SIGKILL）时 Chromium 可能成孤儿 | 无独立进程归属/确认；wrapper 与桥同进程组，wrapper 被一起 SIGKILL 后 chromedriver 自成 session 仍存活 |
| 取消/关闭被 noVNC revoke 阻塞 | 本地首次导入 `vnc_proxy` 438ms；超时回调里先 revoke 后 quit | quit 比定时器回调晚 187ms | `_revoke_desktop()` 在终止前执行且首次导入 FastAPI/WebSocket 栈 |
| 懒加载桥丢弃冷启动期 scope 关闭 | Go 单测 + 代码 | `proxyPassive` 在桥 `starting` 时直接回 `{"ok":true}` 不转发；`pendingCancelStarting` 无差别取消所有 starting 请求 | scope 关闭未等待 in-flight 启动、不区分 scope |

## 3. 改动（按归属与兼容性）

### 3.1 Python/生产默认路（主要交付）

- **新增 `javsp_web/browser_release.py`**：
  - `session_processes(meta)`：仅按**本次启动**的显式标记归属进程：`wrapper_pid` 树、命令行包含本次 `base_dir/profile/cache/crash` 的进程、其后代，以及由会话成员或 `driver_binary` 领导的进程组（排除自身 PID/进程组与不相关 group）。不读取/不记录外部进程 cmdline 到证据（仅在内存匹配）。
  - `collect_candidates(meta, processes)`：退出前采集本次会话文件——临时 profile/cache/crash 下所有普通文件、`binary`/`driver_binary`、会话进程 `/proc/<pid>/maps`+`exe` 的文件；过滤受保护前缀（`/proc,/sys,/dev,/run,/media,/mnt,/video,/vol,/tmp/.X11-unix,/snap,JAVSP_WEB_DATA_DIR,JAVSP_VENDOR_DIR`）与共享宿主缓存（`/usr/share/fonts,/var/cache/fontconfig,/etc/fonts,/var/lib/fontconfig`）；`(deleted)`、非普通文件、无权限等均列入 `skipped`/`failed`，不静默。
  - `mapped_by_other_processes()`：释放前扫描其它存活进程 maps，仍被其它进程映射的文件跳过并列出；不可读者计数列入 `limitations`。
  - `release_pages()`：仅对过滤后的普通文件 `os.posix_fadvise(fd,0,0,POSIX_FADV_DONTNEED)`；非 Linux 无 `posix_fadvise` 时显式降级（`supported=false`+原因）；权限/单文件失败记录后继续其余文件。
  - `terminate_process_tree()`：重扫确认进程全退出；先 SIGTERM（仅本会话 PID 与会话独占进程组；不触碰自身组/无关组），等待后仍存活则 SIGKILL；返回 `remaining/zombies/escalated/term_sent/kill_sent/errors`。
  - `remove_session_dirs()`：仅删除 `tempfile.gettempdir()` 下 `javsp-chromium-` 前缀目录（不匹配拒绝并记录）。
  - `cgroup_snapshot()`：只读 cgroup v2/v1 `memory.stat/current`（file/active_file/inactive_file/anon/...）；非 Linux/不可读显式降级。
  - `emit_report()`：输出单行 `javsp-browser-release {json}` 到 stderr（容器日志），并追加 `<JAVSP_WEB_DATA_DIR>/browser-release.jsonl`（1 MiB 轮转，单行 ≤8 KiB 裁剪保留 cgroup/进程/fadvise/cleanup）；含 `cgroup_before`、`cgroup_after_exit`、`cgroup_after`、`processes_before/after`、`zombies_after`、`files.{kinds,released,released_bytes,released_paths,skipped,failed,limitations}`、`cleanup`、`duration_ms`。
- **`javsp_web/browser_manager.py`**：
  - `create_driver`：每次启动创建 `tempfile.mkdtemp(prefix='javsp-chromium-')` 下的 `profile/cache/crash`，显式传 `--user-data-dir/--disk-cache-dir/--crash-dumps-dir`；把本次路径、二进制、`wrapper_pid` 写入 `driver._javsp_session`；启动失败/初始化异常时删除临时目录。
  - **到期独立看门狗**：为每个 session arm `threading.Timer` 到最近截止（item/scope/expires_at），到期直接 `cancel.set()` + `_terminate_locked()` + 关闭 driver（不依赖 fetch 轮询/Selenium 返回）；`extend()`/`MANUAL_FALLBACK` 会更新/重排；到期若处于自动挑战待转人工窗口（`_fallback_pending`）最多让渡 `FALLBACK_WATCH_GRACE=1.0s` 给 fetch 线程授予既有的一次人工窗口（保持旧语义）。取消原因对应原文案（超时/取消/令牌失效）。
  - **空闲代际修复**：`_idle_gen/_idle_due`，`_schedule_idle`/`_cancel_idle_locked`/`_expire_idle(generation)` 校验代际与到期时间；旧回调不再关闭新会话。
  - **终止与完整释放**：`_close_driver(reason)` 单飞 + 并发等待（`_driver_closing/_closing_cond`），新会话创建 driver 前等待上一次完整释放结束；`_release_driver` **退出前快照**（cgroup、归属进程、maps+profile 候选）→ `driver.quit()`（异常也继续）→ 幂等 `service.stop()` → `terminate_process_tree` 确认（SIGTERM→SIGKILL）→ `cgroup_after_exit` → 其它进程映射过滤 → fadvise → 临时目录删除 → `cgroup_after` → 输出报告。`cancel/close_scope/session_deadline` 先终止浏览器再 revoke noVNC，避免 Web 栈导入延迟 kill。
  - 退出/未成功原因传 `cancelled/scope_closed/timeout/idle/evict/shutdown` 等，旧榜/取消响应语义、API 字段与终端记录不变。
- **`javsp_web/browser_reaper.py`**：`TreeReaper` 增加 `parent_pid` 监测（每 20ms 检查 `getppid()`，父进程消失即停止并清理子树）；`ReapingChromeService._start_process` 在 POSIX 下 `start_new_session=True`，使桥/服务组被 SIGKILL 时 wrapper 仍存活并回收 chromedriver/Chromium，避免孤儿。正常 wrapper stop 逻辑与退出码语义不变。
- **测试 `tests/test_browser_release.py`（34–37 用例）**：cgroup v2/v1/缺失/非 Linux；会话进程归属（wrapper/标记/进程组/排除无关/僵尸）；候选采集与跳过策略（保护数据根、共享字体缓存、deleted、非普通、maps 不可读）；`release_pages` 成功/权限失败/不支持平台/缺失；其它进程映射阻塞；SIGTERM→SIGKILL/顽固进程/不误杀无关组/自身组；profile 安全前缀拒绝；阻塞 Selenium 读时到期看门狗；extend 推迟看门狗；旧空闲代际不杀新会话；释放流水线顺序/报告/幂等 close/quit 异常仍终止/清理失败如实报告/新会话等待旧释放；`create_driver` 显式临时目录与失败清理；POSIX 真实进程树终止与 wrapper 父死清理。

### 3.2 Go 桥（生产懒加载模式 `JAVSP_BRIDGE_LAZY=1`）

- `go/internal/sidecar/bridge_manager.go`：
  - `handleScopeClose` 不再仅靠 `proxyPassive` 在 `starting` 期直接返回：记录关闭并 `waitReadyForClose`（有界等待启动代际）后以 `ForwardTimeout` 转发 `scopes/close`，确保刚启动的桥收到关闭；桥已 `stopped` 时仍不启动新桥。
  - `pendingCancelStarting(scope)` 仅取消匹配 scope（解析 fetch body 的 `scope`）或无 scope 的旧式令牌请求，**不取消其它显式 scope 的在途冷启动**（并发/新会话不被旧清理误杀）。
  - `pendingWorker` 在取消竞态（已转发 /fetch 后才发现取消）时补偿转发一次 `scopes/close`，不让该会话等到 30s reaper 或自身预算。
- 测试：`TestBridgeManagerScopeCloseDuringStartForwardsToBridge`、`TestBridgeManagerScopeCloseDoesNotCancelOtherScopePendingFetch`；既有 `TestBridgeManagerPendingCancelledByScopeClose` 等全部通过。

### 3.3 Go 浏览器引擎（可选 `JAVSP_BROWSER_ENGINE=go`）

- 新增 `go/internal/browser/release.go`（公共编排/报告/日志/临时目录安全删除）、`release_linux.go`（`/proc` 归属、maps 采集与含空格路径解析、`unix.Fadvise(FADV_DONTNEED)`、进程树 SIGTERM→SIGKILL、cgroup 读取）、`release_other.go`（非 Linux 显式降级：仍删除 profile，报告 fadvise/进程确认为 unsupported）；`rod.go` 在 `Close` 退出前 `beginBrowserRelease` 快照，退出后 `finishBrowserRelease`；`manager.go`/`driver.go` 传递 `ProfileRoot` 供安全删除校验。
- 归属说明：**生产默认走 §3.1，不依赖 Go 引擎**；若启用 `JAVSP_BROWSER_ENGINE=go`，同一释放语义/报告字段（`javsp-browser-release` 日志）生效，非 Linux 仅降级不清页。测试：`release_linux_test.go`（归属、策略、fadvise+删除+日志、真实 `sh` 树强制升级 kill）、`release_test.go`（安全删除前缀/自定义 root 拒绝/允许）；本机 Windows 交叉编译 + `GOOS=linux go vet` + Linux CI 通过。**未在 Linux 真机运行 `JAVSP_BROWSER_ENGINE=go` 的真实 Chromium 测量**（列为未验项）。

### 3.4 桌面监督与 Python 独立服务

- `DesktopSupervisor` 不启动浏览器，未改行为；仅 Python 路 `ReapingChromeService` 包装进程改独立 session。
- Python 独立服务（`docker-entrypoint.sh`/`javsp_web/server.py`）复用同一 `browser_manager`/`browser_release`，自动获得同样及时终止+释放。

## 4. 验证结果

### 4.1 本地（Windows 11，Python 3.12.10，Go 1.22.12）

| 项目 | 命令/范围 | 结果 |
| --- | --- | --- |
| 新释放单测 | `python -m pytest tests/test_browser_release.py -q` | 34 passed, 3 skipped（Windows 平台项）；Linux CI 37 tests OK |
| 浏览器/复现相关 Python 套件 | `tests/test_browser_release.py tests/test_browser_reaping.py tests/test_bridge_scope_contract.py tests/test_manual_browser_session.py tests/test_manual_browser_api.py tests/test_idle_desktop.py tests/test_desktop_lease.py tests/test_go_desktop_entrypoint.py tests/test_discovery_chromium.py tests/test_manual_verification_*.py tests/test_browser_uc.py tests/test_bd_fingerprint.py tests/test_entry_tls.py tests/test_page_problem.py tests/test_browser_return_removed.py` | 220 passed, 21 skipped；`test_discovery_chromium::test_a_challenge_that_solves_itself...` 在共享主机并行跑时偶发超时一次，单独复跑通过（既有真 Chrome 计时用例，与本轮无关）；`test_manual_browser::test_redirect_to_a_different_host...` 在本机基线 main 同样失败（既有测试竞态，见 §6） |
| Go 包 | `go test ./internal/browser ./internal/sidecar ./internal/discovery ./internal/verif ./internal/wire ./internal/taskscan ./internal/httpsrv ./internal/memmon -count=1` | 全部 ok |
| Go Linux 编译/vet | `GOOS=linux GOARCH=amd64 go vet ./internal/browser ./internal/sidecar`；`GOOS=linux go test -c ./internal/browser` | 通过 |

改动前/后的隔离复现数据见 `233-evidence/local-repro.json`（超时释放 2.172s→0.218s；旧空闲回调关闭新会话 True→False）。

### 4.2 Linux CI 真实 Chromium 测量（临时分支 `cruz0407/copepod`）

- 工作流：`.github/workflows/browser-release-linux.yml`，run `51088924059`（https://github.com/cruz0407/javsp-web-fnos/actions/runs/51088924059），ubuntu-latest，Google Chrome 159.0.8154.58 + ChromeDriver 159.0.8154.59 + Xvfb。
- 脚本：`scripts/bench_browser_release.py`：127.0.0.1 回环夹具页（`/login` 停在人工等待；`/done` 正常完成复用）；`JAVSP_WEB_DATA_DIR` 下放 2 MiB 哨兵 `poster-sentinel.bin` 并预热 page cache，校验其从不出现在释放集合；每场景断言进程归零、profile 删除、fadvise 支持且有释放、fadvise 后 cgroup `file` 不升且大文件释放时下降、证据含 cgroup 前后/进程清单。
- 结果（`233-evidence/measure.md` / `measure.json` / `releases.jsonl`）：

| 场景 | 触发→0 进程 ms | 进程 等待时→释放后 | 释放文件/字节 | cgroup file 前→退出后→fadvise 后 (MiB) | active_file 前→后 (MiB) | profile 删除 |
| --- | ---: | --- | --- | --- | --- | --- |
| timeout（5s 到期） | 252.9 | 15 → 0 | 311 / 718.4 MiB | 4078.6 → 4077.8 → 3727.8 | 415.0 → 73.1 | True |
| cancel（界面取消） | 347.0 | 15 → 0 | 276 / 722.3 MiB | 4115.5 → 4094.8 → 3727.8 | 434.2 → 73.1 | True |
| scope_close（作用域关闭） | 356.6 | 15 → 0 | 276 / 722.3 MiB | 4107.4 → 4086.7 → 3727.7 | 426.1 → 73.1 | True |
| idle（1.5s 空闲 TTL） | 1715.2（含 1500ms TTL） | 15 → 0 | 276 / 722.3 MiB | 4105.5 → 4085.5 → 3727.7 | 425.0 → 73.1 | True |
| switch（旧取消后新会话不被误杀） | 333.7 | — | — | — | — | True（第二会话正常取回页面、新 profile、仍存活直至各自 close_scope） |

- 释放集合构成（以 cancel 为例）：`profile:152, library:141, resource:26, executable:2`（含 `/opt/google/chrome/*` 二进制/库/`.pak` 与临时 cache/profile）。跳过项含 `deleted`、`shared_host_cache`（字体/字体缓存）等，保护数据根与哨兵从未进入释放集（`sentinel_not_released` 通过）；`failed=[]`。
- 关键对照：**仅进程退出只释放 0.8–20.7 MiB file，fadvise 再释放约 350 MiB file / 350–360 MiB active_file**，与用户 14:02 观察到的“Chromium 退出后 file/active_file 仍 439/420 MiB”一致，证明完整释放有效。
- 该 run 的 Python 步骤：`test_browser_release` 37 tests、`test_browser_reaping` 17、`test_bridge_scope_contract` 5、`test_manual_browser_session` 23 全部 OK；Go 步骤 `internal/browser`、`internal/sidecar`（含新桥用例）通过。

## 5. 取样/监控联动与生产首证/收尾步骤（未执行于生产，待部署后人工执行）

- 应用内证据：每次释放向 stderr 打印 `javsp-browser-release {json}`，并追加 `$JAVSP_WEB_DATA_DIR/browser-release.jsonl`（1 MiB 轮转）；字段含 `cgroup_before/after_exit/after`（file/active_file/inactive_file/anon/current）、`processes_before/after`、`termination`、`files.released_bytes/released_paths/skipped/failed/limitations`、`cleanup`。现有 `memory-monitor.jsonl` 每 60s 继续记录同口径 cgroup。
- 生产核对命令（容器内/挂载 data）：
  ```bash
  tail -n 20 /app/data/browser-release.jsonl
  jq -c '{ts,reason,ok,cg_before:.cgroup_before.stat.file,cg_exit:.cgroup_after_exit.stat.file,cg_after:.cgroup_after.stat.file,active_after:.cgroup_after.stat.active_file,released:.files.released_bytes,procs:(.processes_before|length),after:(.processes_after|length),removed:.cleanup.removed}' /app/data/browser-release.jsonl | tail -5
  jq -c 'select(.cgroup.available) | {ts,file:.cgroup.stat.file,active_file:.cgroup.stat.active_file,anon:.cgroup.stat.anon,current:.cgroup.current}' /app/data/memory-monitor.jsonl | tail -5
  # 进程清单（会话内 Chromium 是否归零；不要按名字杀非本会话进程）
  ps -eo pid,ppid,pgid,stat,comm,args | grep -E 'javsp-chromium|chromedriver|chrome' | grep -v grep
  ```
- **10 分钟首证**：重启/升级到候选镜像后，完成一次人工验证（等待→取消或到期），10 分钟内确认 `browser-release.jsonl` 出现对应 `reason` 记录、`processes_after=[]`、`cleanup.removed=true`、`cgroup_after.stat.file` 明显低于 `cgroup_after_exit.stat.file`、`/tmp/javsp-chromium-*` 无残留；memory-monitor 采样中 `file/active_file` 回落。
- **45 分钟止**：继续观察 45 分钟 memory-monitor，确认空闲 current 回到约 150–170 MiB 量级且无 Chromium/chromedriver 残留进程；记录一次前后采样作为生产证据，之后停止本轮观察。若某次 `ok=false`/`failed`/`limitations` 非空，按记录中的 `skipped/failed/limitations` 列出不可释放部分，不伪称全释放。

## 6. 未验项/限制与下步

1. **生产/NAS 10 分钟首证与 45 分钟止未执行**：本任务明确不碰 NAS/生产；仅在 Linux CI 用真实 Chrome + cgroup 完成隔离测量，生产实际以 §5 步骤人工确认。预计 `file` 下降约等于 `released_bytes` 中仍在页缓存的 Chromium 二进制/库/资源部分（CI 实测约 350 MiB；Chrome 与容器版本差异会有出入）。
2. **Go 引擎真机 Chromium 未做文件页实测**：`JAVSP_BROWSER_ENGINE=go` 非生产默认；其释放逻辑有 Linux 单测（含真实 `sh` 进程树强制升级）与交叉编译/vet，但未在 CI 启动真实 Chromium 走 rod 引擎测量；若后续启用该开关，建议复跑同一脚本或补充 rod 真机用例。
3. **`mapped_by_other_processes` 权限限制**：GitHub runner 上有 35 个其它用户/系统进程 `maps` 不可读（已计入 `limitations`），这些进程若恰好映射同一系统库，仍可能被本会话 fadvise（仅丢其可回收缓存页，不改数据）；容器内以 root 运行预计可读。仅释放本会话采集路径，绝无 `drop_caches`/媒体/Go/Python/数据库目录扫描。
4. **file 下降 ≠ released_bytes 1:1**：released_bytes 是候选文件总大小（含未必在 page cache 或被多个映射共享），cgroup `file` 才是内核记账；CI 中候选 718–722 MiB、file 实测下降约 350 MiB + active_file 降约 350 MiB。报告同时给出两者，不混淆口径。
5. **既有与本轮无关的本机测试现象**：`test_manual_browser::test_redirect_to_a_different_host...` 在基线 main 本机也失败（测试自身竞态，未改）；`test_discovery_chromium::test_a_challenge_that_solves_itself...` 在共享主机并行时偶发超时、单独通过（真 Chrome 计时）；Linux CI 不含这两项失败（前者未跑、后者不在本轮套件）。
6. 本轮未改 Go `VerificationRegistry` 300s 轮询节奏（400ms 内感知 Python 结束并 closeScope；浏览器自身已在截止时被看门狗终止），未改前端/路由/业务语义；Python `browser_manager.py` 体积增加约 500 行，主要集中在看门狗/空闲代际/释放编排，均有单测与 CI 覆盖。

## 7. 变更文件与证据索引

| 文件 | 归属 | 说明 |
| --- | --- | --- |
| `javsp_web/browser_release.py`（新） | Python 生产 | 归属/采集/fadvise/进程树确认/目录清理/cgroup/证据日志 |
| `javsp_web/browser_manager.py` | Python 生产 | 显式临时 profile、退出前快照、到期看门狗、空闲代际、单飞释放、先终止后 revoke |
| `javsp_web/browser_reaper.py` | Python 生产 | wrapper 父进程死亡自清理；`start_new_session` 隔离 wrapper |
| `tests/test_browser_release.py`（新） | 测试 | 上述行为/边界/降级/安全策略单测与 POSIX 真实树用例 |
| `go/internal/sidecar/bridge_manager.go` / `_test.go` | Go 桥（生产懒加载模式） | scope 关闭等待/转发、按 scope 取消、取消竞态补偿关闭 |
| `go/internal/browser/release.go` / `release_linux.go` / `release_other.go` / `release_linux_test.go` / `release_test.go` | Go 引擎（可选） | 与 Python 同语义的进程树确认/fadvise/profile 删除/降级/报告 |
| `go/internal/browser/{rod.go,manager.go,driver.go}` | Go 引擎（可选） | Close 前快照、Close 后释放、ProfileRoot 传递 |
| `scripts/bench_browser_release.py`（新） | 证据脚本 | 回环夹具真实 Chrome 计时/cgroup/释放集合/哨兵安全校验 |
| `.github/workflows/browser-release-linux.yml`（新） | Linux CI | 临时分支/手动触发：Python/Go 测试 + 真实 Chrome 测量 + artifact |
| `docs/reports/233-evidence/{measure.json,measure.md,releases.jsonl,ci-run.json,local-repro.json}` | 证据 | CI 运行产物与本地隔离复现数据 |
| `docs/reports/233-browser-release.md` | 文档 | 本报告 |

回滚：Python 路可回退 `browser_manager.py`/`browser_reaper.py` 并移除 `browser_release.py`（`javsp_browser_release.jsonl` 证据文件不影响业务）；Go 桥/Go 引擎改动各自独立，可按文件回退。临时分支 `cruz0407/copepod` 仅用于 Linux CI 验证，未合并、未部署。