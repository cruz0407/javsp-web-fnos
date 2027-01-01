# 348 · 修复低优先级“让出资源”检测不准确/不可解释

基线 `main` = `d90dd9cc`（347 合入后 fetch 核对）。范围：`go/internal/videorepair` 的 PSI 采样与避让判定、`resources` API 字段与前端修复中心/策略面板显示、单测与报告。未 push、未部署、未改动生产数据或原片。

## 1. 用户截图证据（任务提供的现场记录）

- 修复中心“重建时间戳”阶段 37%、估计总进度 26%，顶部 chip 显示 **“正在为其他应用让出资源”**；调度能力摘要显示 **“低优先级 · 已读回 nice 19 和 ionice idle（PSI 让步已启用）”**。
- 同一时刻飞牛资源管理显示：CPU 10%，内存 22%（3.64 GB），GPU 0%，磁盘2 忙碌度 63%、读 28 MB/s、写 26.9 MB/s，硬盘1 写 3.2 MB/s。
- 用户反馈：“避让检测的不准确啊……实际才 10%”（实际 CPU 只有 10% 却显示在让出，既不准也看不懂）。

截图本身未随仓库保存，以上为任务描述中记录的现场数值；本报告的所有判定结论都由这些数值与代码路径推导，并可被 `policy_test.go` / `video-repair.test.ts` 的用例复现。

## 2. 复现与根因（沿一条路径定位）

路径：`/proc/pressure/{cpu,io}` 或委派叶组 `*.pressure` → `samplePSI` → `YieldController.Observe` → `LinuxLauncher.monitor` 的 `setYield` → `Capabilities()` 的 `yielding`/`wait_reason` → 前端 `RepairCenter.tsx` chip / `RepairPolicy.tsx` banner。

1. **`some avg10` 含本修复工具自身，阈值又很低（主因）**
   - 旧 `DefaultYieldConfig`：`CPUEnter=25`、`IOEnter=10`（`some avg10`），退出 `CPUExit=15`、`IOExit=5`，进入 3 次/退出 5 次。
   - 截图阶段 `mkvmerge` 顺序读 28 MB/s、写 26.9 MB/s（磁盘2 忙碌度 63%），本进程在 I/O 上等待的时间就是系统 `io some avg10` 的主要来源。`IOEnter=10` 远低于"自身顺序读写"产生的 some 值，而退出阈值 5 更低，所以一旦触发就会因自身 I/O 持续维持让步。
   - 旧 `samplePSI` 只解析 `some` 行的 `avg10`，不读 `full`，也没有任何"自身 vs 其他应用"的归属信号。
2. **委派 cgroup 叶组只含修复工具自身，`some`/`full` 语义被误当"其他应用压力"**
   - `JAVSP_REPAIR_CGROUP_DIR` 不配置时（默认）读系统 `/proc/pressure/*`（包含整机全部任务，含自身）。
   - 配置并成功加入叶组时，`joinDelegatedCgroup` 要求叶组为空且只写入工具 PID 并读回校验（`cgroup.procs` 必须恰好等于该 PID）。因此叶组 `*.pressure` 的 `some`/`full` **全部来自本工具自己**，旧代码却把它当作"其他应用压力"的首选来源——语义上必然误报。
3. **CPU 通道没有区分"其他应用占用"与"自身线程"**：CPU 10% 利用率（整机容量占比）与 CPU PSI `some` 不是同一指标；即使自身多线程把 CPU 压到排队，也没有"其他应用是否真的在用 CPU"的门槛。
4. **不可解释**：UI 只显示 `yielding` 布尔与固定文案，没有任何 PSI 数值、触发通道或归属信息，用户无法区分"别的应用忙"与"自己在读写"。

### 为什么不是简单把 `some` 换成 `full`

- 在只含本工具的委派叶组里，`full` = "本工具自己全部被阻塞"的时间占比，仍然只是自己等自己。
- 系统级 `full` = "所有非空闲任务都在等 I/O"。截图场景里本修复工具是主要/唯一的活跃任务，它阻塞时系统 `full` 同样上升，依然无法排除自身顺序 I/O。
- 因此方案选"**归属（attribution）**"：`full` 作为诊断字段上报并展示，但不作为唯一进入判据；进入判据改为"归因给其他应用的压力"，并有纯逻辑测试与阈值对照。

## 3. 改动

### 3.1 归属判据（`policy.go` + 新增 `pressure.go`）

新增 `PressureSample`（`System`/`Self` 两组 `PSIMetrics` + `OtherCPUUtilPct` + `OwnIOMiBps`）与 `YieldDecision`/`YieldReport`，控制台状态机仍在 `policy.go`，纯逻辑可 faketime 测试。

| 项目 | 旧（326） | 新（348） | 说明 |
| --- | --- | --- | --- |
| CPU 压力来源 | 系统/叶组 `cpu some avg10` | 归因给其他应用的 `cpu some avg10`（有委派叶组时 = 系统 some − 自身 some，下界，负值截 0） | 叶组自身阻塞时间被扣除 |
| CPU 归属门槛 | 无 | 其他应用 CPU 占用 `OtherCPUUtilPct ≥ 15%`（占整机容量；由 `/proc/stat` 聚合 busy jiffies − 工具 `/proc/<pid>/stat` utime+stime 得到） | CPU 10% 场景其他占用≈8% → 不触发 |
| I/O 压力来源 | 系统/叶组 `io some avg10` ≥ 10 | 有委派叶组：`系统 io some − 叶组 io some ≥ 10`；无叶组：`系统 io some ≥ 10` **且** 本工具自身逻辑吞吐 `OwnIOMiBps < 4 MiB/s` | 自身顺序读写不再自我让出 |
| 进入/退出滞回 | 3 / 5 次 | **保持 3 / 5 次**，阈值 CPU 25/15、I/O 10/5 不变 | 真实高负载时行为与旧版一致 |
| 让步上限/防饿死 | 最长 75% 让步、≥250 ms/秒可运行、50 ms 脉动 | **不变**（`NextYieldPulse` 未改） | |
| nice 19 / ionice idle / 取消与进程组 CONT/TERM/KILL | 不变 | **不变** | |
| PSI 不可用回退 | 关闭让步并提示 | **保持**，并输出 `reason=unavailable` | |
| `full avg10` | 未读取 | 读取并在 `resources.yield` 上报 `cpu_system_full_avg10` / `io_system_full_avg10` | 用于诊断与前端解释 |

实现要点：

- `pressure.go`（无平台 tag，Windows/Linux 都可测）：`parsePSIFile`（`some` 与 `full` 的 `avg10`，老内核缺 `full` 视为 0 仍有效；缺 `some` 判无效）、`readPSIFiles`、`parseSysCPUStat`（只取聚合 `cpu ` 行前 8 列，避免 guest 重复计数；`idle+iowait` 不算忙）、`otherCPUUtilPct(prev, cur, ownDelta) = (Δbusy − Δown)/Δtotal × 100`（同一 jiffies 单位，不依赖 USER_HZ 或核数假设）。
- `launcher_linux.go`：`samplePSI` 先读系统 `/proc/pressure`，仅当 `handshake.Cgroup` 非空（叶组已校验加入）且叶组压力文件可读时才填 `Self`；2 s 的 PSI tick 里同时采样 `/proc/stat` 与工具 `/proc/<pid>/{stat,io}` 的增量，得到 `OtherCPUUtilPct` 与 `OwnIOMiBps`；每次采样都生成 `YieldReport`，`yielding` 时 `wait_reason` 即新摘要（例如“正在让出：其他应用磁盘 I/O 压力 15%”）。进程结束/取消时清空报告并恢复进程组（原逻辑）。
- 阈值/对照结论：截图场景（CPU 10%、系统 `io some≈38`、工具自身读写 55 MiB/s）→ CPU 通道因其他占用 8% < 15 关闭；I/O 通道无叶组时因自身 55 ≥ 4 MiB/s 关闭，有叶组时 38 − 36 = 2 < 10 关闭 → **不让出**。真实其他应用压力（例如其他应用占 CPU ≥ 15% 且 `cpu some ≥ 25`，或无叶组时自身 I/O 空闲而 `io some ≥ 10`，或有叶组时 `系统 io some − 自身 io some ≥ 10`）连续 3 个 2 s 采样后仍会进入让步，连续 5 个平静采样退出——没有把阈值调到失效，也没有永久禁用让步。

### 3.2 暴露的安全可解释信息

`ResourceCapabilities` 新增 `yield` 对象（原有 `yielding`、`wait_reason` 保留，`wait_reason` 在让步时等于新摘要）。字段全部是读数与枚举，不含路径、PID、命令行：

`yielding`、`reason`（`idle|cpu|io|cpu_io|unavailable|disabled|pending`）、`summary`、`scope`（`system|delegated-cgroup|unavailable|disabled`）、`attribution`（`self-subtracted|own-io-gate|none`）、`sample_valid`、`cpu_pressure_avg10`、`io_pressure_avg10`、`cpu_system_some_avg10`、`cpu_system_full_avg10`、`io_system_some_avg10`、`io_system_full_avg10`、`other_cpu_util_pct`、`own_io_mib_s`。

非 Linux 的 `StubCapabilities` 给出 `reason=unavailable`，不假装已生效。

### 3.3 前端（`video-repair.ts` / `RepairCenter.tsx` / `RepairPolicy.tsx`）

- 新增 `yieldLabel(resources)`：让步时明确写清通道与数值——`正在让出：其他应用磁盘 I/O 压力 15%`、`正在让出：其他应用 CPU 压力 31%`、`正在让出：其他应用 CPU 压力 28% / 磁盘 I/O 压力 22%`；未让出时 `让步检测正常：其他应用空闲（未让出）`；PSI 缺失 `让步检测不可用：PSI 压力信号缺失`；关闭/等待采样也各有短句。旧 API 无 `yield` 字段时退化到原布尔文案。
- 新增 `yieldDetail(resources)`：只有策略面板展示的一行证据（系统 CPU/I/O some/full、其他应用 CPU 占用、本工具读写 MiB/s、归属方式），不堆叠到任务列表。
- 顶部 chip：让步时告警 chip 显示 `yieldLabel`（`title` 为 `yieldDetail`）；未让出且 `reason=idle` 时显示灰色 chip“让步检测：空闲正常”——修复中心不再出现无原因的“正为其他应用让出资源”。
- 策略面板原本的固定 banner 改为按状态展示 `yieldLabel` + `yieldDetail`；`adaptive_yield` 复选框文案改为“仅当其他应用确实存在 CPU/磁盘 I/O 压力时短暂让出，自身读写与空闲不误报”。

## 4. 测试与结果

Go 1.22.12（Windows amd64）；Node v24.16.0。

- `go vet ./internal/videorepair`、`go test -count=1 ./internal/videorepair`：通过（Windows 下运行 `policy_test.go`、`pressure_test.go` 及既有测试）。
  - `TestYieldIgnoresOwnSequentialIOAndLowCPU`：截图场景（CPU some 3 / other util 8% / io some 38 / io full 30 / 自身 55 MiB/s）在无叶组与委派叶组两种归属下 20 个采样均不触发；自身多线程 CPU（other util 4%）也不触发。
  - `TestYieldTriggersOnRealOtherAppPressure`：其他应用 CPU some=25 且 util=15%（边界）、CPU full 高、无叶组且自身 I/O 空闲时 `io some=10`（边界）、委派叶组 30−10=20、CPU+I/O 同时高，均连续 3 次后进入并给出正确通道；`NextYieldPulse` 仍 ≤250 ms 且 ≥250 ms/秒可运行。
  - `TestYieldControllerHysteresisAndAntiStarvation`、`TestYieldHysteresisExitAndMidBand`：3/5 滞回、退出阈值边界（恰为 15 不算平静）、中间带保持状态、持续高负载不退出。
  - `TestYieldOwnIOBecomingBusyIsCalmWithoutCgroup`：无叶组时自身 I/O 开始繁忙后 5 个平静采样退出，之后自身 I/O 繁忙期间不再进入。
  - `TestBuildYieldReportIsSafeAndExplainable`：字段取整/摘要文案/通道/归属/无效与关闭报告。
  - `pressure_test.go`：PSI `some`/`full` 解析、缺 `full` 兼容、双文件校验、`/proc/stat` 解析（含 guest 不重复计数）与 `otherCPUUtilPct` 边界。
  - 既有 326/345–347 回归（策略校验、窗口、令牌桶、StubCapabilities 等）保持通过。
- Linux 专属代码：`GOOS=linux GOARCH=amd64 go vet ./internal/videorepair` 与 `go test -c ./internal/videorepair` 均通过（编译通过，含 `limits_linux_test.go` 新增的叶组/系统 PSI 回退用例）。
- 前端：`node --experimental-strip-types --test tests/video-repair.test.ts` 11/11 通过，新增 `348 yield labels explain…`（三通道文案、空闲/不可用/关闭/等待、`yieldDetail` 证据与归属、旧 API 退化）。
- `go test -count=1 -run TestVideoRepairAPIIntegrationFlow ./internal/wire`：默认环境跳过（需要 `JAVSP_REPAIR_FIXTURE_DIR`，本机无 324/335 夹具），未改其断言。

## 5. 未验证项与已知权衡

- **未在 Linux 内核/飞牛真机运行**：本机为 Windows，无 WSL/Docker/QEMU，`launcher_linux.go` 的真实 `/proc/pressure` 采样、委派叶组 `*.pressure` 读取、SIGSTOP/SIGCONT 脉动仅完成 `GOOS=linux` 编译与 `go vet`；真实 PSI 数值与阈值现场对照需要在 Linux 测试机/飞牛复跑 `go test -count=1 ./internal/videorepair` 并观察 `resources.yield`。
- **前端 `tsc --noEmit` 未运行**：`frontend/node_modules` 不存在（无网络安装），因此只用 node 的 type-stripping 测试执行了 `video-repair.ts` 与测试文件；TSX 改动仅做人工核对。
- **无委派叶组时自身正在重度读写 I/O 的场景**：由于无法从系统 PSI 中减去自身阻塞时间，此时不因 I/O 让出（避免自身顺序 I/O 误报，这正是本次用户问题）；若此时另有应用争用磁盘，建议按 329 的说明配置 `JAVSP_REPAIR_CGROUP_DIR` 叶组（本版本用 `系统 some − 自身 some` 精确归属，另可配合 `io.weight=default 10`）。自身脏页回写（内核 kworker，不在叶组）可能在自身吞吐下降后短暂推高系统 `io some`，属于保守误差：会在连续 5 个平静采样（约 10 s）后退出。
- 若工具连续两次 2 s 采样之间退出，`OwnIOMiBps` 记为 0（不会误把已结束的自身计入"其他应用"）。
