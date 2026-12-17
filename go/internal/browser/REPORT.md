# 191 · P3b-linux — Go 浏览器 Linux/真机验证 + 进程治理

> **后续批次**：191·P3c（引擎接线 + head-only 验收门 2 兜底 + A/B 复跑）见
> [`REPORT-P3C.md`](REPORT-P3C.md)。本文件为 P3b-linux 基线报告（A/B「前」数字出处）。

基线 `origin/go-full@dffb2f91`（含 P3b-manager）。分支 `cruz0407/191-p3b-linux`。
模型 `ali/qwen4-max`（百炼全量）。依据 `docs/reports/191-study-antibot.md` §5/§6 与
P3b-manager REPORT §8 遗留清单。范围：`go/internal/browser/`（+`abrun` 对照 runner）、
supervisor 侧桌面租约（`javsp_web/browser_manager.py` DesktopSupervisor +
`javsp_web/tasks.py` headed Google 路径的最小接线）、CI/脚本/测试/报告。
**未改 wire/sidecar 契约**（本包仍实现 `sidecar.BrowserBackend`，默认引擎仍 `python`）。

**结论（TL;DR）**：进程治理（Setpgid/Pdeathsig/创建线程驻留/subreaper+waitid/wait4/组 kill 兜底）
与 supervisor 跨进程桌面租约落地；**最终 CI run 50038973383 双 job 全绿**（unit：零外网
build/vet/test/**-race**/linux cross + Python 租约/桌面/reaping 45 passed；ab：Xvfb headed
真机测试全 PASS + 完整 A/B）。同出口 A/B（Chrome 159，数据中心出口，两个不同 runner
MSP/SJC 复现）：**javdb 对照双臂 3/3**；**javlibrary 双臂对称 0/3（240s 超时）= 出口
不可过**（研究 §6 风险行，非 Go 缺陷）；**f101w Python 3/3 vs Go 0/3——HTML 取证确证
Go 臂读到 372 字节 head-only 骨架页（无 body）即 done**：rod 快读取在页面 JS 渲染前
命中首个 page_problem-clean 页（Python 同语义、慢读取恰好掩盖）；生产侧由研究验收
门 2（解析行数兜底）拦截，P3 接线建议见 §5。真机治理：空闲 60s 关闭 PASS、8 轮压测
RSS 16.7→16.8MB/fd 10→10/孤儿回收 74、取消收树、A/B 全 36 轮残留 0/僵尸 0。NAS 家宽
A/B 与 48h soak 留业主（§7 runbook），不阻塞本批。

## 1. 交付物

| 文件 | 职责 |
|---|---|
| `go/internal/browser/proc_linux.go` | Linux 进程治理：Setpgid+Pdeathsig 启动、创建线程驻留、`PR_SET_CHILD_SUBREAPER`+waitid/wait4 孤儿回收（owned 注册防抢 `cmd.Wait`）、进程组 kill 兜底、`/proc` 扫描（进程树/RSS/僵尸/profile 归属） |
| `go/internal/browser/proc_other.go` | 非 Linux 回退：rod launcher 自管进程（Windows CREATE_NEW_PROCESS_GROUP），接口语义一致 |
| `go/internal/browser/rod.go`（改） | Linux 自管 exec（净化 flags/UA/stealth 不变）；Close=优雅 CDP→5s 等待→进程组 SIGKILL→5s 等待→清 profile；启动失败路径同样 kill+release |
| `go/internal/browser/proc_linux_test.go` | 治理单测（零浏览器零外网）：孤儿回收、不抢 owned 子进程、组 kill 全树、Pdeathsig 行为（re-exec helper 父死子必死）、/proc 自采样 |
| `go/internal/browser/realbrowser_linux_test.go` | 门控真机测试（`JAVSP_BROWSER_REAL=1`+DISPLAY+Chromium；页面全部本地 httptest，零外网）：launch/close 无残留、**空闲 60s 关闭**、压测循环（CI 8 轮，NAS 48h 同路径）、取消即收树 |
| `go/internal/browser/abrun/main.go` | A/B 臂 B runner：生产 `browser.Manager`（rod+XDesktopLease）单轮，结构化判定+资源采样+JSON 输出 |
| `javsp_web/browser_manager.py`（改） | DesktopSupervisor `browser-acquire/browser-release`：连接绑定租约、busy 拒绝、EOF 自动释放、shutdown 唤醒 holder；`DesktopLeaseClient`/`acquire_desktop_lease` Python 客户端 |
| `javsp_web/tasks.py`（改，13 行） | headed Google 图片浏览器在进程内锁之外再持跨进程桌面租约（单桌面互斥，不抢 Go 手动焦点）；无租约 supervisor 时保持旧行为 |
| `tests/test_desktop_lease.py` | 租约协议测试：socketpair 跨平台 + AF_UNIX 端到端（CI Linux）；busy/EOF/非 holder release/未知命令回归/vnc-start/status 回归/shutdown 唤醒/Python 客户端 |
| `scripts/browser_ab.py` | A/B 编排：臂 A 生产 Python `BrowserManager`（UC+stealth）进程内、臂 B abrun 子进程；交替顺序、每轮新 profile、preflight cf-ray、出口 trace、RSS/进程/僵尸采样、残留检查+清理、JSON+摘要 |
| `.github/workflows/browser-linux.yml` | CI：unit（零外网 build/vet/test/**-race**/linux cross + Python 租约/桌面/reaping 测试）+ ab（Xvfb+系统 Chrome+匹配 chromedriver+supervisor，门控真机测试，3 站×3 轮 A/B） |
| `go/go.mod`（改） | `golang.org/x/sys` 提升直接依赖（Prctl/Waitid；版本不变 v0.28.0） |

## 2. 进程治理设计（研究 §6「进程/僵尸/内存泄漏」行）

- **Setpgid**：每次 Chromium 启动 `SysProcAttr{Setpgid:true}`，pgid==pid；Close 兜底
  `kill(-pgid, SIGKILL)` 收全树（renderer/gpu/utility/crashpad 同组）。
- **Pdeathsig=SIGKILL**：Go 进程被 kill -9/崩溃时内核立即收掉浏览器，:99 不留孤儿窗口。
  Go 线程会漂移/退出，故**创建线程 `runtime.LockOSThread` 后驻留到会话 Release**，
  保证 parent-death 语义绑定进程而非瞬时线程（`TestPdeathsigOnParentDeath` 用 re-exec
  helper 父进程直接 `os.Exit` 验证子进程 3s 内必死）。
- **subreaper+wait4**：首次 Linux 启动即 `prctl(PR_SET_CHILD_SUBREAPER)`；后台 reaper
  用 `waitid(P_ALL, WEXITED|WNOWAIT|WNOHANG)` **peek 不 reap**，非 owned 且僵尸持续
  ≥300ms 才 `wait4(pid)` 回收——owned 注册表 + 持续窗口保证绝不抢正在 `cmd.Wait` 的
  子进程（`TestReaperDoesNotStealOwnedChild`）。Python 侧 chromedriver 树已有
  `browser_reaper.py` 子 subreaper；Go subreaper 兜底回收任何 reparent 过来的孤儿
  （含 chromedriver 残树）。32 位 Linux 不启用（siginfo 布局按 64 位读取；生产/CI
  均 amd64/arm64）。
- **Close 顺序**：page.Close→browser.Close（CDP 优雅退出、flush profile）→等 5s→
  组 kill→等 5s→Release 线程→RemoveAll profile。CDP 挂死也不会留浏览器。
- **空闲 60s 关闭**：沿用 Manager 冻结 `idleReuseSeconds=60`（未改常量）；
  `TestRealIdleClose60s` 真机验证成功会话→驱动保留→60s 窗口后自动关闭、进程树清零、
  profile 目录清零。
- **压测**：`TestRealStressCycles` 每轮 launch/navigate/close 后断言 profile 进程 0、
  僵尸不增长、profile 目录清空；结束断言 fd 增量≤8、RSS 增量≤150MB。CI 8 轮短程；
  NAS 48h 用同一路径加大循环数（§7 runbook）。

## 3. 跨进程桌面租约（研究 §4.7 / §6「单桌面互斥」行）

supervisor 控制 socket（`JAVSP_XDESKTOP_CONTROL`，默认 `/tmp/javsp-xdesktop.sock`）新增：

```
browser-acquire <owner>\n -> "ok\n"（租约授予，连接保持）| "error desktop busy\n"
                             | "error missing owner\n"
browser-release\n         -> "ok\n"（仅 holder 连接有效；非 holder 幂等 ok 不动租约）
```

- **租约绑定连接**：holder 进程崩溃→EOF→supervisor 自动释放（`test_holder_disconnect_releases_lease`）；
  Go `XDesktopLease`（P3b-manager 已实现客户端）与此协议精确对接，旧 supervisor
  回 `error unknown command`→Go 侧 `ErrLeaseUnsupported` 响亮失败（不串屏）。
- **Python Google 浏览器**：headed（`JAVSP_GOOGLE_BROWSER_VNC=1`）时在进程内
  `_google_browser_session_lock` 之外再 `acquire_desktop_lease(timeout=30)`，busy 重试
  到超时抛与现状同形 RuntimeError；headless/无 supervisor/旧 supervisor 保持旧行为。
  Go 手动会话与 Python Google 会话由此互斥，操作员不会看到错窗口。
- supervisor `shutdown()` 主动 shutdown holder 连接，不留阻塞线程；`status` 增
  `browser_lease_owner` 字段（向后兼容）。
- Python 手动 `BrowserManager`（engine=python）与 Google 同进程，进程内锁已互斥；
  Go 引擎启用时 Python 手动路径不运行（引擎开关二选一），无第三方竞争。

## 4. CI 结构（`.github/workflows/browser-linux.yml`）

- **unit**（零外网）：`go build ./...` / `go vet ./...` / `go test -count=1 ./...` /
  `GOOS=linux GOARCH=amd64 go build ./...` / **`go test -race -count=1 ./internal/browser/`**
  （runner 有 gcc；含全部 proc 治理测试）+ `pytest tests/test_desktop_lease.py
  tests/test_idle_desktop.py tests/test_browser_reaping.py`。cgo 依赖按仓库惯例
  安装 `libwebp-dev pkg-config`（imaging）。
- **ab**（真机，外网仅对照站点）：apt 安装 Xvfb/x11vnc + 系统 Chrome（Chromium 家族，
  Ubuntu runner 的 chromium 为 snap  transitional 不可用，故用 google-chrome-stable
  .deb，两臂同一二进制保证公平）+ Chrome for Testing 精确匹配 chromedriver（UC 补丁
  用）；`python -m javsp_web.browser_manager --desktop-supervisor` 起 Xvfb :99 与租约
  socket；门控真机 Go 测试（本地 httptest，含 idle-60s 与 8 轮压测）；随后
  `scripts/browser_ab.py --rounds 3 --timeout 120 --gap 5`：f101w/javlibrary/javdb
  各 3 轮、奇偶轮交替臂序、每轮全新 profile、preflight 记 cf-ray/cf-mitigated、
  起止 cloudflare trace 记出口 ip/colo、轮内 0.5s 采样 RSS/进程数/僵尸、轮后残留
  检查+清理。A/B 通过率是**数据**不是 CI 门槛（数据中心出口可能「出口不可过」，
  研究 §6 风险行）；协议完成即绿，数字进 artifact+step summary。

## 5. 真机 A/B 结果（CI ubuntu Xvfb headed，同出口）

CI run **50031768549**（ab job success；ubuntu-latest 26.04 runner，Xvfb :99
1440x900x24，Google Chrome **159.0.8154.107** headed，ChromeDriver 159.0.8154.107
UC 补丁，Go 1.22.x，Python 3.12.16）。出口起止一致：`ip=52.173.237.34 colo=MSP
loc=US`（Azure 数据中心）；全部 preflight/轮次 cf-ray 后缀均 `-MSP`。
协议：3 站×3 轮×2 臂，奇偶轮交替臂序，每轮全新 profile，timeout=120s（+冻结
120s 人工兜底），轮间隔 5s（CI 短程；NAS 用 ≥300s）。原始数据：
`go/internal/browser/ci-evidence/ab-results.json`（run 50031768549 artifact）。

| 站点 | 臂 | 通过 | 平均耗时 | 平均峰值 RSS | 峰值进程数 | 轮后残留/僵尸 |
|---|---|---|---|---|---|---|
| f101w | Python UC | **3/3** | 5.02s | 1696MB | 15 | 0 / 0 |
| f101w | Go rod | **0/3**（done 但结构 0，见下） | 3.59s | 1950MB | 16 | 0 / 0 |
| javlibrary | Python UC | **0/3**（timeout×3） | 240.2s | 2468MB | 15 | 0 / 0 |
| javlibrary | Go rod | **0/3**（timeout×3） | 240.5s | 2690MB | 16 | 0 / 0 |
| javdb（对照） | Python UC | **3/3** | 2.67s | 1418MB | — | 0 / 0 |
| javdb（对照） | Go rod | **3/3** | 2.16s | 1707MB | — | 0 / 0 |

**归因（cf-ray/出口区分出口问题 vs 实现缺陷）**：

1. **javlibrary = 出口不可过（对称失败）**：两臂每轮都耗尽 120s 自动预算 + 120s
   人工兜底后 `timeout`（240s），preflight 恒 403 `cf-mitigated: challenge`（-MSP）。
   同出口、同时段、同二进制、交替臂序下 Python UC 与 Go 完全对称——按研究 §5.2
   验收 1 如实记录为数据中心出口 IP 信誉问题，**不归因 Go/Python 实现**。UC README
   本身警告 datacenter IP。NAS 家宽出口复验见 §7。
2. **f101w = Go 读取时序暴露的「干净页早返回」（实现层发现，非挑战失败；HTML 取证确证）**：
   Go 臂 3 轮均 `state=done`、标题为真实榜单页（`评价最高的影片 - JAVLibrary`）、
   `challenge=false`，但 `video_cards=0/class_id=0`（Python 同页 20/20，24587 字节）。
   **失败轮全量 HTML 取证（run 50038973383 artifact `ab-html/f101w-go.html`）：3 轮均为
   372 字节 head-only 骨架**——仅 `<head>`（title/meta/favicon/CSS/jQuery loader）+
   `</head></html>`，**无 body**；页面 body 由站点 JS 在 load 后构建。Manager 语义与
   Python 一致：首个 `page_problem` 干净页即 ready 返回（有效 title、无挑战标记、
   非 empty）；rod 的 CDP 读取（~10ms 级）快于 selenium chromedriver 往返（~100-300ms
   级），Go 在 body 物化前读到骨架即返回，Python 的慢读取恰好等到渲染完成。P3a spike
   的 rod 在「等待结构标记」循环下 f101w 3/3（20 卡）佐证此时序归因。**这不是挑战
   不过**（挑战 ~2s 即过），而是「干净页 ≠ 有内容页」的判定边界：生产侧研究验收门 2
   （解析行数 >0 才入缓存）会兜住；P3 接线建议在 fetch 结果消费端做行数校验/短重试，
   或后续给 Manager 增加内容稳定等待（本批不改冻结语义）。**两个不同数据中心出口
   （MSP run 50031768549 / SJC run 50038973383）结果完全复现**。
3. **javdb 对照双臂 3/3 且结构一致**（`main_title=1, video_title=60`），Go 更快
   （2.16s vs 2.67s）——普通 200 站无回归（研究验收 4）。
4. **资源/治理**：Go 峰值 RSS 约为 Python 1.15–1.2×（同量级，rod 树略大）；全部
   18 轮轮后残留进程 0、僵尸 0；Go 每轮 `lease_kind=xdesktop`（真实 supervisor
   租约）、`reaper.subreaper=true`、轮内孤儿回收计数 8；轮内瞬时僵尸（Go 峰值 6、
   Python 峰值 1）均被各自 reaper 收掉。preflight：f101w/javlibrary 403 challenge、
   javdb 200，与研究 §5.1 本机探测模式一致（边缘不同）。

**最终确认 run 50038973383（双 job success）**：出口 `ip=52.159.243.169 colo=SJC
loc=US`（另一 Azure runner），全部 cf-ray `-SJC`；数字与 MSP run 同构：

| 站点 | 臂 | 通过 | 平均耗时 | 平均峰值 RSS | 轮后残留/僵尸 |
|---|---|---|---|---|---|
| f101w | Python UC | 3/3 | 5.53s | 1690MB | 0 / 0 |
| f101w | Go rod | 0/3（372B 骨架，见上） | 4.49s | 1956MB | 0 / 0 |
| javlibrary | Python UC | 0/3（timeout×3） | 240.4s | 2443MB | 0 / 0 |
| javlibrary | Go rod | 0/3（timeout×3） | 240.4s | 2740MB | 0 / 0 |
| javdb | Python UC | 3/3 | 2.86s | 1403MB | 0 / 0 |
| javdb | Go rod | 3/3 | 2.47s | 1696MB | 0 / 0 |

原始数据：`go/internal/browser/ci-evidence/final/ab-results.json` +
`final/ab-html/f101w-go.html`（372B 骨架实证）。unit job 同 run 全绿（含 -race 与
Python 45 passed，预存线程顺序竞态修复生效）。

**验收门对照（研究 §5.2）**：门 1（f101w B≥A-1）本出口不成立——但 A 可过而 B
「done-空结构」属上述时序缺陷而非挑战通过率差异，已定位并留取证/接线建议；
javlibrary 双臂同败=出口不可过。门 2（挑战页零误解析）：A/B 判定全部结构化，
挑战页未进任何通过计数。门 3（续页/取消/CloseScope 无残留）：真机取消/关闭测试
绿、A/B 轮后残留 0。门 4（javdb 恒 200）：绿。门 5（预算/兜底/延长）：冻结常量
单测 + 真机 idle/取消覆盖。门 6（资源/无僵尸/48h）：CI 短程绿，48h 留 NAS。

## 6. 验证矩阵

| 检查 | 本机 Windows（go1.24.5） | CI ubuntu（最终 run 50038973383 双 job success） |
|---|---|---|
| `go build ./...` | 绿 | 绿（cgo libwebp-dev） |
| `go vet ./...` | 绿 | 绿 |
| `go test -count=1 ./...`（零外网） | 绿 | 绿 |
| `GOOS=linux GOARCH=amd64 go build ./...` | 绿 | 绿（原生） |
| `GOOS=linux GOARCH=arm64` build/vet（browser） | 绿 | — |
| **`go test -race ./internal/browser/`** | 不可用（无 gcc） | **绿 11.2s**（含 proc 治理全测试） |
| 真机 launch/close 无残留 | —（门控跳过） | **PASS 3.88s** |
| 真机**空闲 60s 关闭** | — | **PASS 61.13s** |
| 真机压测 8 轮 | — | **PASS 19.37s**：RSS 16.7→16.8MB，fd 10→10，**孤儿回收 74**，profile 0 残留 |
| 真机取消收树（交互挑战页） | — | **PASS 2.40s** |
| Python 租约/桌面/reaping 测试 | 22+15 passed（AF_UNIX e2e 跳过） | **45 passed**（含 AF_UNIX 端到端） |
| A/B 3 站×3 轮×2 臂 | — | 协议完成，数字见 §5 |

CI 迭代中实测捕获并修复的真实缺陷（非假设）：
1. Linux 自管 exec 漏 `launcher.ResolveURL`（rod URLParser 只给 host:port）→
   ws 握手 404；已补 /json/version 解析。
2. reaper 把 `waitid(WNOHANG)` 无退出子进程时的清零 siginfo 当退出事件 →
   blocking `wait4(0)` 抢同进程组 owned 子进程（cmd.Wait ECHILD）；已加
   signo/pid 守卫 + 回收改 WNOHANG（-race 下复验绿）。
3. CfT chromedriver zip 误选 `LICENSE.chromedriver`（同后缀）→ Exec format
   error；改 basename 精确匹配。
4. 预存测试缺陷（仅 Linux 跑到）：`test_idle_desktop` 期望滞后于 9aaedc04 的
   优雅 close(1000)，且 rfb/accept 跨线程顺序不定——改顺序无关断言。

证据存档：`go/internal/browser/ci-evidence/`（run 50031768549：ab-results.json、
ab-job-run5.log、unit-job-run5.log、supervisor.log）与 `ci-evidence/final/`
（run 50038973383：ab-results.json、ab-html/f101w-go.html、supervisor.log）。

## 7. NAS 出口 A/B runbook（留业主/协调者执行，本批未阻塞）

NAS SSH 未提供给本批，**未在 NAS 执行**。以下为业主在 NAS 家宽出口复跑 §5.2 协议的
完整步骤（与 CI 同一脚本/同一判定，仅出口与轮次/间隔不同）：

```sh
# 1) 进入 NAS 上的应用容器（生产镜像已含 Chromium/chromedriver/Xvfb/supervisor）
ssh <user>@<nas-host>
docker exec -it <javsp-container> bash
cd /app                                  # 容器内仓库根（按实际挂载路径）

# 2) 环境（生产容器通常已设；确认即可）
export DISPLAY=:99 JAVSP_GOOGLE_BROWSER_VNC=1
export JAVSP_GOOGLE_CHROMIUM="$(command -v chromium || command -v chromium-browser)"
export JAVSP_GOOGLE_CHROMEDRIVER="$(command -v chromedriver || command -v chromium-driver)"
export JAVSP_XDESKTOP_CONTROL=/tmp/javsp-xdesktop.sock

# 3) 桌面 supervisor 若未随容器启动，则手动起（flock 保证单 owner，重复起会自行退出）
python -m javsp_web.browser_manager --desktop-supervisor &
test -S "$JAVSP_XDESKTOP_CONTROL"        # 租约 socket 就绪

# 4) 臂 B runner：生产容器无 Go 工具链时，用 CI artifact 的 abrun（linux/amd64）
#    docker cp 进容器；或在构建机：
cd go && go build -o /tmp/abrun ./internal/browser/abrun && cd ..

# 5) A/B：研究 §5.2 建议 ≥3 轮（建议 5）、间隔 ≥5min、超时 300s 预算
python scripts/browser_ab.py --rounds 5 --timeout 300 --gap 300 \
  --abrun /tmp/abrun --out /tmp/nas-ab.json
# 输出：每轮 pass/耗时/RSS/僵尸/残留 + preflight cf-ray + 出口 trace；
# 对照门槛见研究 §5.2 验收 1-6（javdb 必须 200；A 可过则 B 至少同等；
# A 也过不了 => 记录「出口不可过」，不归因 Go/Python）。

# 6) 可选 48h 泄漏压测（同一路径，加大循环；容器内 Go 工具链或 CI 预编译测试二进制）
JAVSP_BROWSER_REAL=1 JAVSP_BROWSER_STRESS_CYCLES=20000 \
  go test -count=1 -timeout 48h -run TestRealStressCycles ./internal/browser/
# 或业主侧 cron 每 5min 跑一轮 browser_ab.py --rounds 1 --sites f101w,javdb 累积 48h。
```

注意：NAS 容器 Chromium 为 Debian chromium（与 CI 的 google-chrome-stable 不同品牌），
UC chromedriver 必须与容器 chromium 版本匹配（生产镜像已保证）；cf_clearance 设备/IP
绑定，不做回灌；每轮新 profile 由脚本保证。

## 8. 遗留与风险

- NAS 真机 A/B 与 48h  soak 待业主执行（§7）；CI 数据中心出口数字不能外推 NAS 家宽。
- CI 用 google-chrome-stable（Ubuntu runner 无原生 chromium deb）；与生产 Debian
  chromium 的品牌差异可能影响 CF 评估，NAS runbook 用生产 chromium 复验。
- 32 位 Linux 不启用 subreaper（siginfo 布局按 64 位）；生产/CI 均 64 位。
- reaper 为进程级（sidecar 进程内启用后回收所有 reparent 孤儿）；与 Python
  `browser_reaper.py` 并存不冲突（各自回收各自子树）。
- 交互式 Turnstile/JSD 持续评估未自动点击（协议禁止）；人工兜底/noVNC 路径由
  P3b-manager 语义保证，本批真机取消/租约测试覆盖桌面互斥。

---

## 附录 A · P3b-manager 原报告（基线交付，历史存档）

以下为 P3b-manager 批次报告原文（基线 `origin/go-full@e14d90b5`→merge `9f9fcf47`），
本批在其 §8 遗留清单上继续。

基线 `origin/go-full@e14d90b5`；已 merge `origin/go-full=9f9fcf47`（上游 W-int 基线编译修复 + provider wiring，
merge commit `3e284e89`，无冲突）。分支 `cruz0407/191-p3b`。模型 `ali/qwen4-max`。
范围：仅 `go/internal/browser/`（新包）+ 其测试；为引入 rod 驱动对 `go/go.mod`/`go/go.sum`
做了最小依赖增补。**未改 wire/sidecar 内部**——本包实现 `sidecar.BrowserBackend` 接口，
由协调者 P3 接线按 `JAVSP_BROWSER_ENGINE` 选择。Linux/Xvfb/subreaper/NAS A/B 留 P3b-linux。

## 1. 交付物

`go/internal/browser/`（19 个 `.go`，约 5.4k 行，含测试）：

| 文件 | 职责 | 移植来源 |
|---|---|---|
| `manager.go` | `Manager` 实现 `sidecar.BrowserBackend`；scope/job/session/terminal 记账、`RegisterScope`、`Start/Result/Status/Cancel/Refresh/Extend/BrowserActive/CloseScope/Shutdown`、空闲复用 | `browser_manager.py:BrowserManager` |
| `fetch.go` | 会话读取循环：operation 单浏览器槽 + 桌面租约获取、cookie 注入、导航、PageWatch 判定、人工兜底、终态 | `browser_manager.py:fetch` |
| `pagewatch.go` | `PageWatch`（时钟注入）+ `PageState` + `PageStateJS`/`PasswordProbeJS` | `_PageWatch`/`_PAGE_STATE_JS`/`_PASSWORD_PROBE_JS` |
| `pageproblem.go` | `PageProblem` + 静态 `_PasswordProbe`（x/net/html 分词）+ `LOGIN_PATHS` | `page_problem`/`_PasswordProbe`/`_hidden_by_declaration` |
| `cookies.go` | `CookieAllowed`/`CookieKey`/`CDPCookieParams`/`AllowedCookieParams` + Python 真值/str/float 语义 | `_browser_cookie_allowed`/`_cookie_key`/`_cdp_cookie_params` |
| `driver.go` | `Driver`/`Session` 接口、`CookieParam`/`LaunchConfig`、`sessionStop`、错误码映射、冻结文案 | `_SessionStop`/`_value_error_code` |
| `rod.go` | rod 驱动：净化 flags、`NoDefaultDevice`、zh-CN UA+`userAgentMetadata`、STEALTH_JS、CDP `Network.setCookie` | browserspike `rod.go`（P3a 胜者） |
| `stealth.go`/`platform.go` | STEALTH_JS 模板 + 平台指纹/UA profile/版本探测 | browserspike（源自 `browser_stealth.py`） |
| `lease.go` | `DesktopLease`：`LocalLease`（进程内）+ `XDesktopLease`（`/tmp/javsp-xdesktop.sock` `browser-acquire/release`） | 研究 §4.7 跨进程桌面租约 |
| `engine.go` | `EngineFromEnv`/`GoEngineEnabled`（默认 `python`） | 回退开关 |

## 2. 冻结常量（只复用 sidecar，不新造）

`150/6/4/120/240/120/30` 全部取自 `sidecar.ChallengeNoProgressWindow / EmptyStallAfter /
ReadFailureGrace / SessionExtensionSeconds / SessionExtensionLimit / ManualFallbackSeconds /
ManualFallbackMinBudget`；`MaxJobs=32 / MaxAttempts=2 / TokenTTL=24h / TerminalTTL=60s /
TerminalLimit=64`  likewise。`TestFrozenConstants` 断言这些值不漂移。错误码取值限定在
`discovery.browserErrorCodes` 集合（`stalled/empty_stalled/connection_lost/navigation_failed/
browser_start/browser_error/redirect/page_too_large/timeout/cancelled/scope_closed`），未新增。

## 3. 关键语义对齐

- **PageWatch**：signature=(ready,title,text,resources,interactive) 变化即刷新 `changedAt`；
  challenge 无 live probe→interactive、interactive→interactive、未完成→loading、到 deadline→manual、
  仍在推进（`now-changedAt<150` 或 `now-challengeSince<150` 或 `deadline-now<150`）→loading、否则 stalled；
  login 清 challenge/empty；empty 满 6s→empty-stalled；未知 problem 保守 interactive。
  `ReadFailed` 4s 宽限、`ReadOK` 清零、`Reset(keepChallenge)`。
- **page_problem**：登录路径集合→login；`discovery.IsChallengePage` 或 `<title>…attention required`→challenge；
  空/非 http(s)/`<title>privacy error`→empty；live DOM password 探针（出错→login 保持等待）或静态探针→login。
  静态探针跳过 script/style/template/noscript、hidden/inert/aria-hidden/inline 隐藏与隐藏祖先。
- **读取循环**：导航 15s 超时非致命；refresh 事件→opening→Reload→`Reset`；读失败先 `check()` 再按 4s 宽限判
  connection_lost；最终 host 不一致或带 userinfo→redirect；无问题且 >12MiB→page_too_large，否则 ready+`{status:200,url,response}`；
  manual/empty-stalled/interactive/stalled 分支与人工兜底（一次性 +120s，同步延长 session/scope/job）与 Python 一致。
- **cookie CDP 注入**：首次导航前 `Network.setCookie`；`_cfuvid/__cf_chl*` 丢弃；`cf_clearance/__cf_bm` 仅在
  passthrough 开且为元数据 dict 时放行；域绑定（同域/父域，否则回退 host）、path 归一、secure/httpOnly/expires/sameSite
  与 Python 真值语义一致；CDP 失败降级到简化 cookie 一次，再失败按 browser_error。
- **noVNC 回调**：`Manager` 持 `DesktopRevoker`（`*sidecar.DesktopHub` 满足），会话终结/取消/scope 关闭/shutdown
  调 `Revoke(sessionID)`；`Status` 行含 `_PUBLIC_FIELDS` 全字段，`viewable/needs_interaction/BrowserActive` 与
  `_viewable_locked`/`browser_active` 对齐，供现有 `DesktopHandler`/`ControlHandler` 直接复用。
- **跨进程桌面租约**：`XDesktopLease` 走 supervisor 控制 socket，租约绑定连接（进程崩溃自动释放）；对旧 supervisor
  返回 `ErrLeaseUnsupported`，Manager **响亮失败**（browser_start）而非与 Python Google 浏览器串屏。supervisor 侧
  `browser-acquire/browser-release` 命令是 P3b-linux 集成点。
- **rod 驱动**：剥离 `--enable-automation`/`--disable-site-isolation-trials`/`--no-startup-window`，保留
  `--disable-features=TranslateUI`；`NoDefaultDevice` + 显式 `Emulation.setUserAgentOverride`（zh-CN、
  `userAgentMetadata` 取 live `navigator.userAgentData`，回退按 Chromium 版本构造）；首次导航前装 STEALTH_JS；
  headed（继承容器 `DISPLAY`），不用 headless。

## 4. 默认回退不变

`EngineFromEnv()` 默认返回 `python`；本包不自行切换引擎、不改 wire/main。`sidecar.HTTPBrowserBackend`
与 Python bridge 契约原样保留，P3 接线只需把 `app.browserBackend` 在 `JAVSP_BROWSER_ENGINE=go` 时换成本包 `Manager`。
`Manager` 可选 `Scopes *sidecar.ScopeManager`：挂载后接受 sidecar token 且 `Start` **不重复** BeginJob 的
预算/次数记账（`TestAttachedScopeManagerNoDoubleAccounting` 验证 attempts 不被二次扣减/回退）。

## 5. 测试（零外网）

fake `Driver`/`Session` + 本地 `httptest` 挑战页（前 N 次返回 Cloudflare 挑战、之后返回真实页）。覆盖：
PageWatch 全分支与常量、page_problem/静态 password 探针（含 JavDB 关闭 modal）、cookie 过滤/域绑定/元数据/Key、
RegisterScope 钳制与重发、Start 预算/次数/MaxJobs、Result 校验与过期、Cancel/Refresh/Extend(120/240 上限)、
CloseScope/Shutdown、redirect/page_too_large/导航超时非致命/读失败宽限与瞬态、empty_stalled、challenge
stalled→waiting、progress 永不提示、人工兜底一次性 +120、小预算不兜底、已提示不自动延期、空闲复用/单浏览器排队、
挂载 ScopeManager 不双扣、租约不支持响亮失败、工厂错误码、XDesktopLease 协议（net.Pipe）、rod flags 净化、
UA/profile/STEALTH 渲染、本地挑战页 markup-only/auto-solving/waiting→cancel/scope-close 端到端。

## 6. 验证结果（本机 Windows，go1.22.12；merge origin/go-full=9f9fcf47 后）

本分支已 `git fetch` + `merge origin/go-full`（merge commit `3e284e89`，无冲突），带入上游 W-int 的基线编译修复
与 provider wiring。merge 后整模块全绿：

- `go build ./...`：**绿**（exit 0）。
- `go vet ./...`：**绿**（exit 0）。
- `go test ./...`：**全部 ok**（含 `crawler/sites`、`crawlone`、`wire`、`browser`；exit 0）。
- `GOOS=linux GOARCH=amd64 go build ./...`：**绿**（exit 0）。
- `go test -count=1 ./internal/browser/`：**ok**（9.29s，无缓存复跑；此前 `-count=3` 亦无 flake）。
- `GOOS=linux GOARCH=amd64 go vet ./internal/browser/`：绿。
- `-race` 本机不可用（无 C 编译器，cgo 关闭）；竞态检测留 P3b-linux 在 Linux 跑。

## 7. 基线预存缺陷——已由上游 W-int 修复（本分支未越界）

pristine `e14d90b5` 的 `go/internal/crawler/sites` 曾**无法编译**：P1 合并带入的 `helpers.go` 与 P2 的 `common.go`
重复声明 `firstDirectText/tailText/normalizeSpace/strftimeToMinutes`（xhtml.Node 版 vs goquery.Selection 版）且调用点
签名不匹配。该缺陷在本任务开始前即存在、与本任务无关。**协调者裁决：不越界修**——上游 W-int 已以零语义机械改名
修复（`12cd1016`）并合入 `origin/go-full=9f9fcf47`。本分支据此 `fetch`+`merge origin/go-full`（`3e284e89`），
merge 后整模块 `go build ./...`/`go test ./...` 全绿（见 §6）。本任务**未重复改名、未动 wire/sidecar/crawler**；
相对 `origin/go-full` 的增量严格为 `go/internal/browser/`（含测试与本报告）+ `go.mod`/`go.sum` 的 rod 依赖。

## 8. 留 P3b-linux

Linux/Xvfb headed 真机、`Setpgid/Pdeathsig` + `PR_SET_CHILD_SUBREAPER`/wait4 回收、临时 profile 清理压测、
supervisor 侧 `browser-acquire/browser-release` 命令、`-race`、NAS A/B（f101w/javlibrary/javdb 对照）与 48h 泄漏。