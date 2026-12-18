# 189 · P18 修复报告：生产 Python entrypoint 桌面 supervisor respawn + 单 owner/就绪门

- 分支：`cruz0407/189-p18-pyentry`（从 `origin/main` @ `f6dc4bfe` 建；**不部署生产**，不动生产 tag）
- 模型/运行时：pi + ali/deepseek-v4.1-flash-1214；本机 Windows 11 / Python 3.12.10（Git Bash `sh`）
- 参考实现：`docker-entrypoint-go.sh`（GO 预览入口 P6 respawn 语义，`docs/reports/189-p6-vnc.md`）
- 改动面：`docker-entrypoint.sh`、新增 `tests/test_py_desktop_entrypoint.py`、`tests/test_idle_desktop.py`（fake `date` 一行）、`.github/workflows/docker-fnos.yml`（新增一个 job）、本报告。
- **明确未动**：`javsp_web/browser_manager.py`（DesktopSupervisor/flock/租约/空闲停 x11vnc）、`javsp_web/app_supervisor`、`javsp_web/vnc_proxy.py`、bridge / 刷新 / UC 路径、`Dockerfile`、`tests/test_idle_desktop.py` 的既有语义、任何 Go 文件（本任务 go 无关）。

---

## 1. 根因

生产 Python 入口 `docker-entrypoint.sh` 只有一次后台拉起：

```sh
python -m javsp_web.browser_manager --desktop-supervisor &
```

`run_supervisor()` 用 `flock(<control>.lock)` 保证单 owner，但**入口不监控它是否还活着**。supervisor 在容器启动后死亡（崩溃或被 OOM kill）时：

1. Xvfb 作为其子进程被过继继续跑，但 `/tmp/javsp-xdesktop.sock` 文件遗留（非正常退出不做清理）；
2. 此后 `vnc_proxy.ensure_desktop()`（`vnc-start` 控制协议）dial 该 socket 无人监听 → 返回 `false`；
3. `forward_vnc` 连 `127.0.0.1:5900` 也无人监听（x11vnc 是按需启动的，从来没有被请求过）→ 远程浏览器 UI 恒「启动失败」，**容器余生无法自愈**，只能重建容器。

与 GO 预览 P6 完全同源（GO 侧已用 respawn 修复）。本任务把同一语义对齐回生产 PY 入口。

---

## 2. 修复内容（`docker-entrypoint.sh`）

1. **bounded backoff respawn 包装**（在子 shell 中运行 supervisor）：

   - 退避 `1s → 2s → 4s … 30s` 封顶；单次存活 `≥30s` 后把退避重置回 `1s`（长时间稳定运行后再挂，不继承历史退避）。
   - `python -m javsp_web.browser_manager --desktop-supervisor || true`：**`set -eu` 下 supervisor 非零退出（崩溃/OOM）正是这个循环存在的理由**，绝不能让 `set -e` 杀掉包装（GO P6 §4.2 在本地烟测中抓到的真实 bug，这里一次写对）。
   - `trap 'exit 0' TERM INT`：容器停止信号下干净退出。
2. **单 owner flock/lease 语义不变 + 让位**：互斥仍由 `run_supervisor()` 自己的 `flock($JAVSP_XDESKTOP_CONTROL.lock)` 强制。每次 supervisor 退出后，包装用冻结控制协议探测 `status`：

   - 若**另一 owner 应答**（如运维手工起的 supervisor）→ 包装立即 `exit 0` 让位，绝不竞争、绝不抢 socket；
   - 无人应答（NAS 形态：stale socket）→ 继续 respawn。
3. **就绪门 warning-only**：`exec python -m javsp_web.app_supervisor` 之前轮询控制 socket（`100 × 0.1s`，与既有 X socket 门同风格）。超时**仅告警** `desktop supervisor … did not become ready; remote desktop is unavailable`，不阻塞 web 服务（保持生产「降级不拒服」语义）。
4. **`export JAVSP_XDESKTOP_CONTROL="${JAVSP_XDESKTOP_CONTROL:-/tmp/javsp-xdesktop.sock}"`**：supervisor / `vnc_proxy` / 就绪门三方同一契约默认值（运维覆盖仍生效）。
5. 既有 X display 等待循环与 `exec python -m javsp_web.app_supervisor` 保持原样；**x11vnc 仍绝不 eager 启动**（按需 `vnc-start`）。

> 注：未引入 `JAVSP_APP_DIR` / `PYTHONPATH` 等 Go 预览入口专有钩子（生产入口在镜像里已 `WORKDIR /app`，加钩子属越界改动）；入口调用方式仍为 `python -m …`。

---

## 3. 测试

### 3.1 新增 POSIX 入口契约测试 `tests/test_py_desktop_entrypoint.py`（4 用例，纯 stdlib，POSIX-only）

驱动**真实 `docker-entrypoint.sh`**（fake `PATH` 二进制 + 真实 stdlib 控制 socket owner，fake supervisor 讲冻结控制协议）：

| 用例 | 断言 |
| --- | --- |
| `test_one_owner_supervisor_and_app_with_no_eager_vnc` | 恰 1 次 supervisor 启动、1 次 `app_supervisor`、无就绪告警；Xvfb 起、**x11vnc 绝不 eager**；`status` 应答 `:97`，`vnc-start` 后才出现 x11vnc |
| `test_dead_supervisor_is_respawned_and_ready_gate_passes` | supervisor 起 X 后死亡（NAS 形态，`crash-once`）→ **respawn 第 2 次**、Xvfb ×2、就绪门通过且无告警、app 仍启动 |
| `test_respawn_loop_stands_down_when_another_owner_answers` | SIGKILL owner（stale socket）→ 测试成为应答 owner → 包装**让位**（≤2 次启动后收敛），不竞争 |
| `test_missing_owner_only_warns_and_the_app_still_starts` | owner 永不就绪（`no-control`）→ 仅告警 `did not become ready`，`app_supervisor` 仍启动 |

与 `tests/test_go_desktop_entrypoint.py`（GO P6）同构：fake 分发器（本入口是 `python`，非 `python3`）、fake supervisor 用 `probe`+bind 失败模拟真 supervisor 的 flock 让位、`_cleanup_processes` 用「接管控制 socket → 等 stand-down 收敛 → 强杀 straggler」避免孤儿残留。

### 3.2 既有入口测试适配 `tests/test_idle_desktop.py`

`DesktopEntrypointTests` 的 fake `PATH` 是**最小 PATH**（无系统 `date`），respawn 包装用 `date +%s` 量存活时间 → 补一个 fake `date`（恒 `1000`，保持退避算术有定义）。该用例断言（1 次 supervisor、0 Xvfb/x11vnc、1 次 app_supervisor、rc=0）**逐条不变**；其 fake `python` 恒返回 0，因此包装探测到"另一 owner 应答"即让位退出 —— 既有测试不改语义即通过（也顺带覆盖了让位分支的一次真实执行）。

### 3.3 新增 CI 门 `.github/workflows/docker-fnos.yml`

新增 job `desktop-entrypoint`（`Desktop entrypoint contract (POSIX)`，ubuntu-latest，15min，stdlib only、不建镜像）：

```sh
python3 -m unittest tests.test_py_desktop_entrypoint -v
```

与既有 `build`（镜像内全量 acceptance）并列；工作流 push 触发仍是 `main` + `v*`，因此该门在合入 main 后成为固定门，也可用 `workflow_dispatch` 在分支上验证。

---

## 4. 验证证据（本机 Windows）

```text
python -m pytest -q tests/test_idle_desktop.py tests/test_manual_browser.py \
  tests/test_manual_browser_api.py tests/test_browser_uc.py \
  tests/test_docker_image_contract.py tests/test_py_desktop_entrypoint.py
→ 69 passed, 8 skipped, 40 subtests passed（skip 全部为 Windows 无 AF_UNIX/POSIX 信号）

python -m unittest tests.test_py_desktop_entrypoint -v
→ Ran 4 tests OK (skipped=4)（POSIX-only，与 test_go_desktop_entrypoint / test_idle_desktop 同惯例）
```

**入口 shell 语法**：`sh -n docker-entrypoint.sh` → OK；`yaml.safe_load(.github/workflows/docker-fnos.yml)` → jobs `['desktop-entrypoint', 'build']`。

**respawn 烟测（Git Bash `sh` + fake `python`，本机无 AF_UNIX 也能验）**

1. fake supervisor 每次 `exit 1` 且探测失败 → 启动时刻：`115.78 → 117.17(+1s) → 119.51(+2s) → 124.03(+4s) → 132.42(+8s)`，**退避倍增对齐 GO（1/2/4/8…30 封顶）**；X display 未就绪 → `warning: X display :99 did not become ready`，控制 socket 门超时 → `warning: desktop supervisor /tmp/javsp-xdesktop.sock did not become ready; remote desktop is unavailable`，**随后 `python -m javsp_web.app_supervisor` 仍然启动**（warning-only 门成立）。
2. fake 探测恒成功（等价"另一 owner 应答"）→ calls.log 仅有 `1 次 supervisor + 1 次 status 探测`，包装 **exit 0 让位**，无第二次拉起。

**全量套件说明**：`pytest tests` 收集 1806 项，本机 >700s 未跑完（耗时/网络/ffmpeg/chromium 依赖），已按 CI 相关面定向验证。抽查到 1 个与本改动无关的失败 `tests/test_task_scans.py::ScanTests::test_smart_plan_returns_a_task_row_before_any_mount_check`，已在**基线 `f6dc4bfe` worktree 复现同样失败**（pre-existing，非本次引入）。

---

## 5. 未验证 / 已知限制

- `tests/test_py_desktop_entrypoint.py` 4 个用例在本机 Windows 全部 skip（`socket.AF_UNIX` 不存在），AF_UNIX 正路径（respawn 后控制 socket 应答、真让位竞态、stale socket 恢复）**留待 Linux runner**：`workflow_dispatch` 手动跑 `desktop-entrypoint` job，或合入 main 后由 push 门覆盖。GO P6 同款流程（其 POSIX 套件也是在 CI 才真跑）。
- 该分支 push 不会自动触发 `docker-fnos.yml`（触发分支只有 `main` / `v*`），故 CI 结果需协调者用 `workflow_dispatch` 在分支上取，或等合入 main。
- supervisor 在 NAS 死亡的精确诱因（OOM vs 崩溃）仍未判定；respawn 对两者都覆盖。若长期被内存限额压死，属配额议题，不属本改动面。
- 容器停止时信号发给 PID 1（`app_supervisor`），子 shell 的 `trap` 只在信号直达时生效——与 GO 预览入口行为一致，未做增强（不在本任务范围）。

---

## 6. 交付与回滚

- 提交：`fix(189-P18): PY entrypoint 桌面 supervisor bounded respawn + 单 owner 让位 + 就绪门 warning-only` + 本报告。
- 分支：`cruz0407/189-p18-pyentry`（从 `main` 建），**未部署生产、未打 tag、未改 compose**。
- 回滚：生产现网运行 sha `04fade5d`（`04fade5`）未受本分支影响；若协调者在统一窗口构建/部署后需回退，回滚到 `sha-04fade5` 镜像即可（本分支未合 main，回滚无需 revert）。

### NAS 复验 runbook（协调者统一窗口执行）

```sh
# 1) 窗口内构建/部署候选镜像后，确认进程树含 desktop-supervisor + Xvfb
docker exec <container> sh -c \
  'for p in /proc/[0-9]*/cmdline; do tr "\0" " " < "$p" | grep -q desktop-supervisor && echo OWNER-ALIVE; done'

# 2) 控制协议：status 应答；vnc-start 按需拉起 x11vnc
docker exec <container> python - <<'PY'
import socket
for cmd in (b'status\n', b'vnc-start\n'):
    with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as c:
        c.settimeout(15); c.connect('/tmp/javsp-xdesktop.sock')
        c.sendall(cmd); print(cmd.strip().decode(), '->', c.recv(256))
PY

# 3) 自愈演练：杀掉 supervisor，等退避后应自动重生（关键验收）
docker exec <container> sh -c 'pkill -f "browser_manager --desktop-supervisor"'
sleep 5
docker exec <container> sh -c \
  'for p in /proc/[0-9]*/cmdline; do tr "\0" " " < "$p" | grep -q desktop-supervisor && echo RESPAWNED; done'
# 4) 前端打开人工验证桌面 → 应正常出图，不再「启动失败」；refresh/extend/skip 与 UC 会话照旧（未动）
```