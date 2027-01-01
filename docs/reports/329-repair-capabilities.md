# 329 · 修复中心能力与核验

已 fetch 并核对 `HEAD = origin/main = 52e5ff3d`（开工时）。参考 323、324 和并行 327（`c6e7b2fc`）报告。先补 VLD、镜像及面板契约回归用例，再修同设备探测、启动器握手和资源采样，最后以合成夹具和真实工具回归。没有改变功能默认关闭、授权、安全根、校验、备份或清理条件；后续已合入 `origin/main` 的 327（`c6e7b2fc`），保留管理员开关、自动根提示、可选强制禁用及 329 资源面板。基线没有单独的 `limits.go`，实际监控在 `launcher_linux.go`，相关测试在 `limits_linux_test.go`。

## 证据与更新后的状态

业主提供的旧容器只读证据：映射了渲染节点、FFmpeg 枚举 VAAPI，但无 `vainfo`；Seccomp 2、CapEff `00000000a80425fb`，同容器手动降 nice 和设置 idle 成功。以下不是已部署新镜像的实测结论。

- **硬解能力**：Go runtime 镜像在 Intel media driver 旁安装 Debian `vainfo`，构建和 CI 检查命令存在。只取 `vainfo --display drm --device <所选节点>` 的 `VAEntrypointVLD`，不借用默认显示设备、不把编码入口当解码证据。区分 H.264、HEVC Main、Main10、AV1；HD530 型模拟输出只确认前两项。缺工具、未发现节点、FFmpeg 无 vaapi、DRM 查询失败、未报告 H.264 VLD 分别提示并回退。设备探测不读取媒体；矩阵可用不等于本次解码成功。
- **全片验证**：另发现旧代码给 `ffprobe` 传 `-hwaccel`，本机 FFprobe 8.1.2 实测 `Option not found`。现在仅在原有验证阶段、auto 且能力可用时，通过受限启动器跑 FFmpeg VAAPI：指定同节点、要求硬件帧和 `hwdownload`，只有退出成功、无错误、`progress=end` 且完整帧数一致才报硬解。固定时间戳仅供空输出计数，避免损坏 CTTS 干扰空复用器；无落盘、无丢帧/补帧，绝不用于时间校验。原来的 CPU `ffprobe -show_frames` 逐帧、PTS、损坏帧、音视频和载荷门禁始终执行。任务详情 `decode_backend`/`decode_fallback` 区分实际两端和失败原因。取消、停滞不继续降级重试。**额外硬解遍历增加读量和耗时，不保证提速**；需要避免时选 CPU。无损重建本身仍不转码。
- **nice、ionice**：旧实现直接比较 x/sys 返回的原始内核值，实际 nice 19 对应原始 1；代码改用 `20−raw`。`IOPRIO_WHO_PROCESS` 从错误的 0 改为 1，idle 是 `3 << 13`。仅在 helper 锁定 OS 线程后设置再读回，同线程 exec，不给 Web 降权。未握手时原先会把零值 0/none 配上笼统拒绝文案，现在显示待运行；读回失败不虚构 0，拒绝/不支持/不匹配按系统调用名与 errno 区分。两项都读回才汇总为成功。预计允许降权时显示 19 / idle；idle 的真实效果依赖块调度器、缓存与回写。失败时 PSI 和已配置的软目标仍独立运行，不申请额外权限。
- **委派 cgroup**：未配置是正常关闭。仅管理员已有安全委派时才可将 `JAVSP_REPAIR_CGROUP_DIR` 指到容器内可见、独立空闲、非符号链接的 cgroup v2 叶组；父级预启用 cpu/io，部署端预设 `cpu.weight=10`、`io.weight=default 10` 并依法授予进程迁移权限。helper 只向已存在的 `cgroup.procs` 写自身 PID，读回成员与两项权重，缺项或不匹配不报成功。管理员可在隔离测试时对照工具 PID、叶组成员、两项权重及 Web 仍在原组。权重只在同父级竞争时相对分配。普通只读容器不必改 compose，不要暴露宿主 cgroup 根、提权或修改容器级权重。
- **内存与让步**：旧 `monitor-only` 为常量，未读 RSS。现在每 250 ms 读工具主进程 `/proc/<pid>/status` 的 `VmRSS`；面板显示最近样本，超过监控线有警示。短进程可能没有样本，读取失败或非 Linux 明确提示。不是进程树合计、不是硬限，不会自动强杀，也不能防 OOM。CPU/I/O 默认无固定上限，按可用 nice、ionice 和 PSI 让步。PSI 必须可读解析，优先已加入叶组，失败回退系统，信号丢失退出让步。可选软目标只在 low 下采样、短暂停让，非配额或物理盘带宽保证，normal 下明确关闭。取消时不遗留异步恢复定时器。

## 验证与限制

- Windows、Go 1.24.5：合成 2997/100、30000/1001 两组，设置 `JAVSP_REPAIR_INTEGRATION=1` 和夹具目录，`go test ./internal/videorepair -count=1 -v` 合并后 45 项通过（真实 FFmpeg/FFprobe、MKVToolNix 104.0，含坏设备 CPU 回退、篡改拒绝、备份/恢复）。`videorepair`、`videocompat`、`wire` 的 Repair/VAAPI/Hardware/Priority/Capabilities 定向回归通过。Linux amd64 `CGO_ENABLED=0 go test -c` 和 `go vet` 通过，非 Linux 实跑。
- 调试中出现浏览器等待 skipped、一次探测 JSON 解析失败及高负载下一次清理目录检查失败。延迟管道测试复现 `Cmd.Wait` 抢先关闭管道，可能丢失进度末行、错误或探测 JSON；改为两流读完再 Wait，针对测试重复 30 次通过，最终串行集成和浏览器全过。未独立证实清理目录瞬时失败根因，未修改该门禁或断言。
- `pytest tests/test_docker_image_contract.py tests/test_repair_capabilities.py` 合并后 30 项、146 子测试通过；诊断脚本 py_compile 通过。合并后前端 `npm test` 307 项、typecheck、build 通过。`tests/next_repair_browser.cjs` 用 Chromium、真实 Go 服务、隔离临时根和合成媒体通过，含开关、确认、清理/恢复、权限、旧 API、溢出检查。[面板截图](329-repair-ui/) 为模拟 Linux 状态，浅色 1440/320、深色 1440/390，非 NAS 证据。
- 本机没有 Docker、WSL 或 VAAPI 设备，未运行镜像构建、Linux 调度、真实 NAS、委派组、压力竞争或 HD530 全片解码。CI 新增真实 helper 冒烟：在测试镜像内执行 `python3 /app/scripts/repair_priority_probe.py`，打印 Seccomp、CapEff 与握手，只 exec `ffmpeg -version`，断言 nice 19 和 idle。部署端需再核实对应渲染节点的 VLD、在独立合成夹具上核实实际后端及降级、RSS 与 PSI。不以硬件枚举或模拟通过代替实测。
- 仅本地提交；未 push、未部署、未接触生产原视频。
