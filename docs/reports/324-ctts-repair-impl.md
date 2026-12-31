# 324 · JavSP 直放兼容性无损修复/转换中心实施报告

> 方案依据：`docs/reports/323-ctts-repair-feature-plan.md`（含 325 删除门禁修订与 326 全天低优先调度修订），基线 `6a5a9cf2`，合入 `6b75e56b`（325）与 `14e8eb47`（326）后实施。本文记录实现、默认策略、测试证据与未验证项；不部署、不改生产 NAS/原视频/凭据。所有图片均为中性合成夹具截图（`docs/reports/324-repair-ui/`）。

## 1. 交付范围与提交

按 §9 顺序分阶段提交（本地 commit，未 push、未部署）：

| 阶段 | 提交 | 内容 |
| --- | --- | --- |
| A | `57213b48` | `Dockerfile.go` 固定 mkvmerge v104.0 多阶段构建、`scripts/mkvtoolnix.lock`、官方公钥、`scripts/build-mkvmerge.sh`（HTTPS+`sha256sum -c`+`gpgv` 双验）、`scripts/repair_runtime_probe.sh`（双帧率真实探针）、`scripts/next_go_repair_fixture.py`（真实合成夹具）、CI/contract 测试 |
| B | `628b7b60` | `go/internal/videorepair` 只读引擎：`timing.go`、`probe.go`、`build.go`、`verify.go`、`runner.go`、`hwaccel.go`、`policy.go`、`launcher_*.go`；`videocompat.AnalyzeFile` fd 入口；全片验证与故障注入集成测试 |
| C/D | `6cbb0781` | `files_linux.go`（openat2/RESOLVE_*/O_NOFOLLOW/flock/xattr/statfs/renameat/fsync/恢复）、`files_stub.go`（非 Linux 禁用 + 显式测试沙箱）、`store.go`（独立 SQLite 队列/提交台账/幂等请求）、`manager.go`/`pipeline.go`/`recover.go`（恢复/复验/回滚/325 删除门禁/低优先/PSI 让步/软上限）、`files_linux_test.go`、Linux `limits_linux_test.go` |
| E | `3f44ba47` | `wire/videorepair.go` 6 条 `/api/library/video-repairs*` 管理员 API（JSON/Origin/Sec-Fetch-Site/16KiB/未知字段/no-store/幂等/版本冲突/错误映射）、路由表 239→245、`videocompat.Service` 共享扫描/修复租约与 `RefreshTarget`（SQLite 回读）、API 集成测试 |
| F | `7eb9e50f` | 独立前端「转换与修复」中心、确认框、策略/能力/硬件面板、兼容性清单与影片详情入口、`video-repair.ts`、单测 306 通过、真实 Go+Chromium 浏览器回归与截图 |

## 2. 工具链（A）与真实证据

- 锁定并**本机核实** MKVToolNix `104.0`：源包 `https://mkvtoolnix.download/sources/mkvtoolnix-104.0.tar.xz`，SHA256 `8f07b39d6cea1aad029f253e0e6e6a54c0e0f3ba91bfc3b2157915630d48a62b`（与上游 `.sha256` 一致），`gpgv --keyring scripts/mkvtoolnix-signing-key.gpg` 验签 `VALIDSIG 3301A29D88D01A0CF999954F74AF00ADF2E32C85` / 主密钥 `D9199745B0545F2E8197062B0F92290A445B9007` / `GOODSIG Moritz Bunkus`。锁值被篡改时 `build-mkvmerge.sh` 在下载/校验阶段失败（已实测）。
- `--ui-language` 移除修正：镜像内 mkvmerge 为 CLI-only 构建且未安装 translations，传入 `--ui-language en` 会报 `no translation available for 'en'`；运行时调用（`repair_runtime_probe.sh` 两处、`go/internal/videorepair/build.go`）已全部改为默认语言（英文）并保持进度解析：容器内无 translations 时默认英文输出 `Progress: n%`，解析器同时兼容本地化开发机前缀（如 Windows zh-CN 的 `进度: n%`）与 CR 分片；契约/单测断言运行参数不再包含 `--ui-language`；设计文档 323 §4.2 的示意命令同步去掉该参数。
- 运行库映射/探针修正：① `dpkg-query -S` 可能输出 diversion 行且 usrmerge 下 `/lib` 路径需经 `readlink -f` 或 `/usr` 合并回退查询；`build-mkvmerge.sh` 现逐库尝试原路径/真实路径/合并路径、跳过 diversion、仅接受合法包名，并在未映射非基础库（如 libboost）或清单为空时 fail；② Debian trixie `ffmpeg` 7.1.6 包**未启用 libx264**（Debian `debian/rules` 的 configure 列表无 `--enable-libx264`，亦无原生 H.264 软件编码器），因此 `repair_runtime_probe.sh` 不再调用 `-c:v libx264/testsrc2` 生成视频，改用随脚本提交的两个中性微合成 Annex B H.264 夹具（`repair_probe_high_2997.h264.b64` High/2997/100、`repair_probe_main_30000.h264.b64` Main/30000/1001，各 ~9 KB，仅 testsrc2 合成图案），由目标镜像内 ffmpeg 原生 AAC 编码器与 mkvmerge 生成源 MP4 后仍执行真实抽流→mkvmerge→回封→PTS/B 帧/ctts/音频哈希/帧数/Profile 全检查；所有外部命令逐步打印并在失败时输出命令/退出码/stdout/stderr；`Dockerfile.go` 将三个文件复制到 `/tmp` 供构建期探针并在之后删除。
- 构建产物定位修正：`rake apps:mkvmerge` 按 Rakefile `$applications` 实际链接到 `src/mkvmerge`（CI run 53004246025 已在 `LINK src/mkvmerge` 成功后才因旧检查 `src/mkvtoolnix/mkvmerge` 失败）；`build-mkvmerge.sh` 现通过 `resolve_built_mkvmerge` 依次检查 `src/mkvmerge`、`src/mkvtoolnix/mkvmerge`，要求可执行普通文件并校验版本，找不到时列出检查路径明确失败；新增 `--locate-only <源码根>` 诊断入口与无 Docker 的契约测试（真实路径/兼容路径/缺失/版本不符四种情况）。
- `Dockerfile.go` 新增 `mkv-build`（`debian:trixie-slim`，与 runtime 同 suite）阶段：仅构建 `rake apps:mkvmerge` CLI，`--enable-gui=no --disable-dbus`；`ldd`/`dpkg-query` 生成运行库清单；runtime 只安装运行库与 `/usr/local/bin/mkvmerge` + COPYING/源码提供说明；镜像默认 `JAVSP_REPAIR_ENABLED=0`、`JAVSP_REPAIR_ROOT=`；构建阶段以 `scripts/repair_runtime_probe.sh` 对两种帧率跑真实抽流→mkvmerge→回封并校验单调 PTS 与音频逐包哈希；CI 增加 `mkvmerge --version | grep -F "v104.0"`、`ldd` 无缺库、镜像契约断言。
- **本机未运行 Docker 构建**（该 Windows 主机无 Docker，且未安装 Linux/WSL）：`docker buildx` 步骤与镜像内运行库/体积/SBOM 对比保留在 CI/部署端执行；契约测试 `tests/test_docker_image_contract.py` 24 项全过（含 mkvmerge 锁/脚本/工作流/Dockerfile.go 检查）。
- 夹具 `scripts/next_go_repair_fixture.py`（ffmpeg 8.1.2 本地实测）生成 High/2997/100 与 Main/30000/1001 两类正常片（180 帧/6s 验证规模）：按 box 层级折叠合成器自带视频 edit 到 ctts（`ctts_delay_folded=200/2002` ticks），等长把视频 `stbl/ctts` 类型改写为 `free` 得缺 ctts 坏片；解码回归 78 处；另生成保持非零视频编辑的 `reject-edit` 组与无 B 帧 `nob` 组。319 对 good/broken/reject/nob 的判定与预期一致（`TestRepairFixtureDetection`）。
- 本机 mkvmerge 104.0（Windows 官方 zip，SHA256 与上游 .sha256 一致）与 ffmpeg 8.1.2 下：两类坏片跑通 §4 CLI，回封后 180 帧、解码 PTS 倒退 0、音频逐包 `size+sha256` 前后一致。

## 3. 引擎（B）

- `Probe(ctx, source)`：Go 侧完整 box/样本表解析（stts/ctts/stsz/stsc/stco/co64/mdhd/elst/avcC/esds，dref 自包含，`moof`/多轨/字幕/章节/旋转/10-bit/HEVC/MOV/Main10/AV1 等跳过码），两次 ffprobe（默认与 `-ignore_editlist 1`）交叉校验；仅接收 `avc1` H.264 Main/High 逐行 8-bit yuv420p ≤1080p、单 AAC-LC 单/双声道；精确帧率白名单 `{2997/100, 30000/1001}`，整数交叉乘校验 `Σcount=N`、每前缀误差 ≤1 tick，双候选落容差时要求恒定精确时基或 avg/r 帧率一致，否则 `RATE_UNCERTAIN`；视频 edit 仅允许无 edit 或单段 rate=1、media_time=0、全长（≤1 movie tick），音频 elst 以 priming/尾填充（skip_samples/discard_padding/包时长）核对，容差 1 audio tick + 1 movie tick；外挂字幕/海报/NFO 不读取改写。
- `Build(ctx, plan, work, progress)`：固定 argv 三步（`h264_mp4toannexb` 抽裸流 → `mkvmerge --default-duration "0:RATEp"`（默认英文输出；CLI-only 构建不装 translations，不传 `--ui-language`）→ 以原音频回封 `candidate.part` + faststart）；mkvmerge 退出码 1 警告也拒绝；中途产物 `raw.h264`/`rebuilt.mkv` 在成功回封后删除；进度解析 ffmpeg `-progress pipe:1` 与 mkvmerge `Progress: n%`（40ms 级分片/CR 兼容）；工具无进展 180 s 报停滞；Linux 源 fd 经 `ExtraFiles` 提供 `/proc/self/fd/3`，固定私有工作目录、禁 shell/子命令注入。
- `Verify(ctx, plan, source, candidate)`：§4.3 全表实现——候选 319 复检（`AnalyzeFile(fd, ".mp4")` 显式扩展名）、ctts 覆盖完整且非零；源/候选全片解码（退出码、stderr、`decode_error_flags`、缺失 PTS、帧数=N、源有 B）；候选显示 PTS 严格递增（倒退/重复 0，相对首帧偏差 ≤2ms+1 tick）；逐样本 `DTS+ctts`−edit 排序时间线与 `i/fps` 偏差（2ms 量化容差，MKV ms 量化实测 0.499 ms / 7.99 ticks@16kHz）；视频逐 AU 对 `长度+NAL` 做 SHA-256 流摘要（忽略仅与 avcC 参数集字节相同的带内 SPS/PPS 重复），avcC SPS/PPS/默认 High 扩展核对；音频忽略编辑后逐包 `size+sha256` 有序相等、包数/总时长一致、包时间相对偏差 ≤1 tick、正常视图 priming/padding 与有效采样数一致；音画起尾相对源计划（视频起点+N/fps、源有效音频首尾）≤1 帧 / ≤1ms+1 tick / A−V 绝对 ≤80ms、容器时长差 ≤max(1帧,1AAC包)+2ms、大小差 ≤max(3%,1MiB)。任何一项失败返回分类码（`DECODE_ERROR/PTS_INVALID/PAYLOAD_CHANGED/AV_DRIFT/SIZE_DRIFT/...`）。
- **硬解（VAAPI）**：`hwaccel.go` 自动发现 `/dev/dri/renderD*`（不硬编码设备）、检查 `ffmpeg -hwaccels` 含 `vaapi`、用 `vainfo` 解析 profile 矩阵（区分 H.264、HEVC Main 8-bit、HEVC Main10、AV1；vainfo 缺失时保守回退 CPU，不假定 HD530）、检查 `h264_vaapi/hevc_vaapi` 并做短试编码。全片验证解码在 `hardware_decode=auto` 且能力可用时尝试 `-hwaccel vaapi -hwaccel_device <detected>`，失败/帧数或错误异常自动回退 CPU，仍执行完全相同的阈值，并在 `checks.decode_backend`/`decode_fallback`、API `resources`/`hardware` 与 UI 显示实际后端与降级原因。**无损重建本身不转码、不依赖硬解**；硬件编码仅检测并报告能力（`hardware_encode` 默认 `off`，非 `off` 被策略校验拒绝），有损硬件转码/重编码模式**本版本未开放**（需业主/管理员单独确认与独立验收，永不替代无损）。
- 集成测试（真实 ffmpeg/ffprobe/mkvmerge，`JAVSP_REPAIR_INTEGRATION=1` 缺工具/夹具即失败）覆盖：两组帧率 Probe→Build→Verify 全通过；`reject-edit`→`EDIT_UNSAFE`、`good`/`nob`→`NOT_RISK`、`.mov`→不支持容器；篡改音频字节→`PAYLOAD_CHANGED`；截断/坏源作候选/超 3% 大小→失败；强制伪造 VAAPI 设备使 hw 尝试失败→回退 CPU 且检查仍通过（`DecodeFallback` 含“回退 CPU”）。

## 4. 文件事务、队列、恢复与删除门禁（C/D/325/326）

- **Linux 文件层**（`files_linux.go`）：根 fd 锚定；拒绝绝对/`.`/`..`/反斜杠/保留目录/越界/符号链接/硬链接（nlink≠1）/设备/FIFO/特殊位/扩展属性 ACL；`unix.Openat2(RESOLVE_BENEATH|NO_SYMLINKS|NO_MAGICLINKS|NO_XDEV)` + `O_NOFOLLOW` + `fstat`；源 fd 非阻塞独占 `flock`；仅允许本地/传统文件系统类型（ext/xfs/btrfs/zfs/f2fs/tmpfs/vfat/exfat），拒绝 NFS/CIFS/overlay/fuse；工作目录 `<parent>/.javsp-repair/<jobID>` 0700、属主校验、O_NOFOLLOW、独占创建；复制/哈希共用可选令牌桶（0=关闭）；备份 `original.partial`(O_EXCL,0600)→复读哈希→fsync→`RENAME_NOREPLACE`→目录 fsync；候选先 `fchown→fchmod→新 mtime→fsync`；`renameat` 同盘原子替换；恢复复制→摘要/属性/原 mtime→原子替回；清理只 `unlinkat(workfd,"original.bak")` 并经 stat 复核；不触碰旁文件。Linux 真实文件系统测试（`files_linux_test.go`，含逃逸/符号链接/flock/硬链接/特殊位/替换/恢复/清理）已交叉编译通过（`GOOS=linux go test -c`），**本机 Windows 未实际运行**，列 CI/部署端执行。
- **非 Linux**：默认 stub 始终 `available=false`（不支持替换，仅只读探测/验证可用）；仅显式 `JAVSP_REPAIR_TEST_SANDBOX=1` 时启用隔离临时根测试沙箱（Windows `MoveFileEx` 原子替换；不做 POSIX 属主/ACL/dir fsync，非生产路径），用于本机真实引擎/浏览器验收。
- **独立 SQLite 存储**（`<dataDir>/video-repair.sqlite3`）：0600、WAL、`busy_timeout=5000`、`synchronous=FULL`、外键、`user_version=1`、单连接、实例文件锁（Linux flock）；表 `settings/batches/jobs/commits/events/requests`（jobs 活动相对路径/source_key 部分唯一索引防并发；`commits` 含 325 要求 `policy_snapshot/check_version/checks_json/postchecked_at/cleanup_intent_at/deleted_at/cleanup_code` 与备份/原件/输出元信息）；损坏**不自动重建/不降级内存**，`quick_check` 失败即关闭写入报 `STORE_UNAVAILABLE`（测试写入垃圾字节验证未产生 `.corrupt`）。
- **管理器/队列**：单 worker 串行，`max_active=0/1`，默认关闭（`JAVSP_REPAIR_ENABLED` + 管理员 `policy.enabled` 双层）；阶段 `preflight/extract/rebuild/remux/verify/backing_up/replacing/post_verify/refresh/cleanup`，状态含 `queued/running/verifying/backing_up/replacing/post_verifying/refreshing/cleaning/success/success_retained/failed/skipped/cancelled/paused/interrupted/refresh_pending/awaiting_playback/restored/rolled_back/needs_attention/cleanup_failed/cleanup_unknown`；加权估计总进度（5/8/12/15/26/10/1/20/3）内存 1s 内快照 + 5s/2% 落库检查点；`request_id` 幂等（先查重再验预检过期）、版本 CAS、预检 5 分钟内存缓存绑定管理员/选择/排序/策略/文件身份（重启失效）；取消/暂停：预检/抽流/回封/验证阶段可取消并清理临时件，备份完成后取消仅在替换意图前中止并删除临时备份（原件未动），进入 `replace_intent` 后为不可中断临界区；普通暂停只阻止领取（当前片完成）；`paused` 恢复从预检重跑。
- **325 正式路径复验与删除门禁**：替换后释放旧源锁，从可信根重解析正式路径，核对 dev/ino/size/mtime 与整文件 SHA-256、索引别名、重新 319；以受保护备份为源基准执行第三次全片解码（§4.3 输出侧全套阈值）；持久化 `postchecked_at/check_version/checks_json` 后 `RefreshTarget`（强制 Analyze + 322 SQLite 事务 persist + 同租约内 SQLite 回读 size/mtime/state 一致）；`require_playback=true` 时置 `awaiting_playback` 释放槽位，管理员二次确认后重新获锁、核验身份/摘要/刷新再继续；自动删除需“提交时同意 + 当前策略仍允许”，短事务 CAS `cleanup_intent` 落库失败绝不删；`unlinkat` 前复查两文件 dev/ino/size/mtime/ctime/nlink 与互异 inode；删除失败→`cleanup_failed`（保留备份并暂停批次），unlink 后 fsync/记账失败→`cleanup_unknown`（不可恢复提示），成功→`cleaned/deleted` 并记录逻辑字节与重新 statfs；关闭自动删除/复验证据不完整/身份变化→`success_retained`；手动 `cleanup` 重走全片复核+身份+意图；`restore` 走同槽复制/校验/属性/原子替回/刷新；已删除项隐藏恢复与清理。
- **后端显式回退/保守点**：后验出现明确成品错误时按 §5.4 回滚（复制备份→校验→属性/原 mtime→`restore_intent`→原子替回→原摘要复核→刷新→`rolled_back`，保留备份）；不确定/取消/工具失败→`needs_attention` 保留备份。启动恢复按 325 优先级：`cleanup_intent` 备份仍在→冻结 `success_retained`（不续删）；备份缺失且意图+通过证据+成品摘要匹配→`deleted_reconciled`，否则 `cleanup_unknown`；`restore_intent` 目标=原→补 `rolled_back`；`replace_intent/installed/post_verified/verified_installed` 目标=输出且备份校验通过→重跑全片复验+刷新，**不自动删除备份**，置 `success_retained`（符合“已替换项只复验/恢复，不因恢复自动删备份”）；目标=原→`interrupted`/`backup_ready` 保留备份；第三摘要/备份不符/缺失→`needs_attention` 不删不猜；无提交记录的运行中任务→`interrupted`。重复恢复幂等（测试覆盖）。
- **326 低优先调度**：`priority=low` 默认（Linux 内部 helper 在 exec 前 `setpriority(19)` + `ioprio_set(idle class 3)` 并读回；`normal` 不主动降权）；单 worker、单解码线程 `-threads 1`；`adaptive_yield=true` 用 PSI（优先委派 cgroup 压力文件，否则 `/proc/pressure`）滞回：连续 3 次 CPU≥25% 或 I/O≥10% 进入让步、连续 5 次低于 15%/5% 退出，让步时按 75% 停/25% 运行（每 50ms 脉动，≥250ms/秒可运行机会，防饿死），不冻结数据库/提交；`cpu_percent`/`io_mib_s` 可选（0=关闭，默认）；RSS 仅采样监控并在能力面板标明非硬限；磁盘保留线 `reserve_gib=5`；`window_enabled=false` 默认全天，启用后支持跨午夜窗口；委派 cgroup 只加入部署端预置叶组（`JAVSP_REPAIR_CGROUP_DIR`），不创建层级、不拖累 Web；能力 `requested/observed/state/reason` 状态 `off/applied/unverified/unsupported/denied`，降级如实显示（`resources`/策略面板）；`launcher_linux.go` 为隐藏内部 helper（`--javsp-repair-launch-helper`，固定入口、私有 stdin 配置与握手管道、白名单工具 basename、最小环境、父死 SIGKILL、进程组 CONT→TERM→5s KILL）。本机 Windows 无 Linux/procfs/VAAPI，仅以单测覆盖 PSI 解析/滞回/令牌桶/能力矩阵/降级；真实容器竞争让步、cgroup 权重、STOP/CONT 清理、nice/ionice 读回需在 Linux 测试机验证（`limits_linux_test.go` + 集成命令，本报告列未验证）。

## 5. API（E）

固定路径（全部 `AuthAdmin`，计入冻结路由表 239→245）：
`GET /api/library/video-repairs`（`?batch_id=&status=&cursor=&limit=30`，只读 DB/内存返回 `available/reason_code/reason/policy/resources/hardware/queue/batches/jobs/next_cursor`，含 `free_bytes/retained_bytes`）、`GET /job`、`POST /preview`、`POST /batches`、`POST /actions`、`POST /settings`。
- 写接口强制 `application/json`、非空且非 `null` 同源 `Origin`（复用 `httpsrv.OriginAllowed` 默认端口比较）、拒绝 `Sec-Fetch-Site` 跨站/same-site、16 KiB 限制（413）、未知字段/多 JSON 拒绝（400）、所有响应 `Cache-Control: no-store`；无 GET 写任务。
- 错误体 `{code, detail, retryable}`：400/403/404/409（`STALE_PREVIEW/SOURCE_CHANGED/ACTIVE_JOB/BUSY/DISABLED/CONFLICT`）/413/415/422（`NOT_RISK/AMBIGUOUS/UNSUPPORTED_*/EDIT_UNSAFE/RATE_UNCERTAIN/CORRUPT/TOO_LARGE`）/507 `LOW_SPACE`/503 `TOOLS_UNAVAILABLE/STORE_UNAVAILABLE/PLATFORM_UNSUPPORTED/ROOT_UNAVAILABLE`；不返回真实路径、原始探针输出、媒体标签或底层异常文本；`request_id` 幂等（同内容重放返回原结果，不同内容 409）、`version` CAS（过期 409）。
- 扫描协调：`EnsureScan` 以原子 scan lease 运行至最后一次 persist/失败；修复在领取前通过 `BeginRepairLease` 公平等待扫描结束并持有到复验+刷新+清理决策落库；期间新扫描/手动重扫合并挂起（手动 rescan 返回原 `{started:false}` 结构）并在释放后执行；`RefreshTarget` 在租约内强制 Analyze、更新全部别名与 size/mtime、写 322 事务并回读 SQLite 验证。旧 319 两条路由与 322 schema/行为保持不变。
- 测试：`go/internal/wire/videorepair_test.go` 覆盖匿名 401、operator 403 且无路径泄露、admin 默认关闭 `available=false/DISABLED`、CSRF（缺/`null`/跨站 Origin、cross-site Fetch Metadata）、Content-Type 415、未知字段/多 JSON 400、17KiB 413、no-store、settings 幂等/版本冲突/硬件编码拒绝、未知 job 404、319 兼容；真实引擎 API 集成流覆盖预览（2997/100 可修、无路径）、确认校验（缺停播/自动删除不一致 400）、批次幂等重放、任务成功+备份自动删除+checks、硬件字段存在、兼容性缓存 risky 0 更新、operator 全程拒绝。

## 6. 前端（F）

- 新增 `frontend/src/video-repair.ts`、`pages/Repairs.tsx`、`features/repair/{RepairDialog,RepairPolicy,RepairCenter}.tsx`、`features/repair/repair.css`、`frontend/tests/video-repair.test.ts`、`tests/next_repair_browser.cjs`；`main.tsx` 懒路由 `/next#/repairs` 与管理员专属导航「转换与修复」；`Compatibility`/`VideoCompatibility.tsx` 与 `FilmDetail.tsx` 接入同一确认框（仅高风险候选显示“无损修复”与多选栏；普通用户无入口、不请求修复数据；旧后端 404 隐藏入口并显示“当前后端不支持转换与修复”）。
- 确认框展示可修/跳过数、精确帧率分组、磁盘峰值/可用/已保留、调度（立即排队 · 低优先级/全天，未启用窗口不显示倒计时）、备份位置文案、325 默认自动删除文案与保留模式文案；三个确认框默认不勾选，自动删除额外知情同意；提交按钮未勾选禁用、提交中禁用防双击；成功后跳转 `#/repairs?batch=...`（URL 保留批次视图，刷新/重新登录可达）。
- 修复中心：队列总开关、暂停/恢复领取、剩余空间/保留备份/活动任务/调度能力卡片；资源能力逐项 requested/observed/state/reason 与降级；硬件 decode/encode 能力与回退文案；当前运行片双进度（阶段/估计总进度，文字+aria）、速度、ETA（估算中）、等待/让步原因、暂停/取消；队列/历史/备份页签；批次暂停/恢复/取消（二次确认）；任务详情事件/复验摘要/备份状态（已删除项隐藏恢复/清理，`cleanup_unknown` 明确不可恢复）；重试（二次确认后生成链接新任务）、恢复/清理/实播确认（行内二次确认）；终态/操作后 invalidate 兼容性、影片详情和库列表；活跃任务仅前台 2s 轮询；普通用户直达仅显示“需要管理员权限”且 0 次修复 API 请求。
- Lumen 主题 token 复用，浅/深/1440/390/320 截图 `docs/reports/324-repair-ui/`（中性夹具）：`repairs-policy-light-1440`、`repairs-success-light-1440`、`repairs-states-light-1440`、`repairs-dark-1440`、`repairs-mobile-light-390/320`、`repairs-mobile-dark-390`、`repairs-operator-denied-1440`、`compatibility-repair-*`、`compat-old-api-light-1440`；对比度 ≥4.5、无横向溢出检查通过。

## 7. 真实测试证据（本机 Windows，Go 1.22.12 / Node 24 / ffmpeg 8.1.2 / mkvmerge v104.0 / Chromium Playwright）

| 命令 | 结果 |
| --- | --- |
| `python scripts/next_go_repair_fixture.py <out> --seconds 6` | 两组夹具生成；`broken_regressions=78`；`ctts_delay_folded=200/2002` |
| `JAVSP_REPAIR_FIXTURE_DIR=... go test ./internal/videocompat -run TestRepairFixtureDetection` | PASS（319：good 非风险；broken/reject 风险；nob 非风险） |
| `JAVSP_REPAIR_INTEGRATION=1 ... go test ./internal/videorepair -run 'Test(Integration|Manager|Action)' -count=1` | PASS（37s；两组真实 Probe→Build→Verify、篡改拒绝、hw 回退、自动删除、保留+手动清理、恢复、回滚、刷新失败重试、启动对账、幂等/版本/权限、active 唯一约束、预览过期） |
| `go test ./internal/videocompat ./internal/videorepair ./internal/wire ./internal/httpsrv -count=1` | PASS（videocompat 1.6s / videorepair 0.4s / wire 39.2s / httpsrv 7.2s） |
| `JAVSP_REPAIR_INTEGRATION=1 ... go test ./internal/wire -run TestVideoRepairAPIIntegrationFlow` | PASS（2.6s） |
| `go vet ./...` / `go build -trimpath -o ../javsp-go .` | PASS |
| `cd frontend && npm test && npm run typecheck && npm run build` | PASS（306 单测；vite build 4.9s） |
| `JAVSP_GO_BIN=... PYTHON=... node tests/next_repair_browser.cjs`（含 `NEXT_REPAIR_SCREENSHOTS=docs/reports/324-repair-ui`） | PASS（真实后端+真实工具+Chromium：队列 UI 开启、确认框校验、自动删除成功、保留→恢复→保留→手动清理、失败重试、暂停领取、批次 URL 刷新续看、operator 无请求拒绝、旧 API 404 降级、合成 awaiting_playback/partial 状态、浅深/移动截图与对比度/溢出） |
| `JAVSP_GO_BIN=... node tests/next_compat_browser.cjs` | PASS（319 既有兼容性 UI 回归未破坏） |
| `python -m pytest -q tests/test_docker_image_contract.py` | 24 passed, 89 subtests |
| `python -m compileall -q scripts/next_go_repair_fixture.py` / `git diff --check` | PASS |
| `GOOS=linux GOARCH=amd64 go test -c ./internal/videorepair` | 编译通过（Linux 真实文件系统/PSI/limits 测试与 helper 握手在 CI/部署端运行） |
| `go test -race ...` | **本机未运行**：需要 cgo/gcc，该 Windows 主机无 C 编译器；CI Linux 执行 `go test -race ./internal/videorepair ./internal/videocompat ./internal/wire -count=1` |

## 8. 未验证项与上线前置

1. **未运行 Docker 镜像构建与镜像内契约**（本机无 Docker/WSL，未安装 Linux/系统依赖）：`Dockerfile.go` 中 MKVToolNix 104.0 源码编译依赖/动态库包清单、两开关镜像体积与漏洞对比、镜像内 `repair_runtime_probe.sh`/CI smoke 需在 CI 或部署端执行。锁/哈希/GPG 签名与 Windows 104.0 二进制已本机核实。
2. **未运行 Linux 真文件系统/故障注入测试**：`files_linux_test.go`（openat2 逃逸/符号链接/flock/硬链接/特殊位/替换/恢复/清理）与 `limits_linux_test.go`、EPERM/只读/EXDEV/ENOSPC/fsync/断电点 kill 等矩阵在 CI Linux 执行；真实 Linux helper 的 nice 19/ioprio idle 读回、cgroup v2 委派权重、PSI 让步与软上限 STOP/CONT、僵尸/孤儿清理、容器与兄弟负载竞争 60 s 曲线需测试机验证；本机仅验证纯逻辑（滞回/令牌桶/能力矩阵降级）与 Windows 沙箱上的原子替换/备份/恢复/清理流程。
3. **未验证真实飞牛影视直放**：首版界面与流程已提供“正式路径全片复验 + 缓存刷新 + 可选实播确认”；启用前须按 325/326 要求，在飞牛上用**两组（High 2997/100、Main 30000/1001）各一份独立合成/副本**验证实际直放（首中尾拖动、音画同步），确认后再对真实媒体开放。本机仅做本地全片软件解码与载荷/同步验证，不等价飞牛实测。
4. **未验证真实长片与资源曲线**：本机夹具 3–6 s；2 h/5 GB 片的全片解码耗时（3 轮）、磁盘峰值、内存、低优先进度与播放干扰、API 延迟需 NAS/测试机实测；速度/ETA 为估算。
5. **VAAPI 真实硬件**：本机无 `/dev/dri` 与 vainfo，仅以假环境单测矩阵（H.264/HEVC Main8/Main10/AV1 区分、无设备/无 vaapi/缺 vainfo/H.264 缺失/试编码失败降级）和“强制不可用设备→回退 CPU”集成测试验证；HD530 实测需部署端确认。**硬件编码（有损）转换模式本版本未开放**（仅能力检测/报告，策略保持 `off`），如业主需要，须另行确认画质/耗时/资源/风险并独立验收，不替代无损。
6. **恢复保守策略差异**：启动时对 `replace_intent/installed/post_verified/verified_installed` 且目标=输出、备份有效的情况，执行“重新全片复验+刷新、保留备份为 `success_retained`”，不自动删除备份、不自动回滚（符合 325 “已替换项只复验/恢复，不因恢复自动删备份”）；明确后验失败走 §5.4 回滚，不确定/证据不符走 `needs_attention`。真实断电点逐一注入需 Linux 测试机完成。
7. **备份与低峰默认的业主确认**：325 已确定默认“正式路径全片复验通过+缓存持久化后自动删除本次临时备份”；326 已确定默认“全天低优先级、单并发、无固定 CPU/I/O 上限、可选窗口”。启用前请业主确认：① 自动删除策略与保留模式选择；② 两组各一份独立副本通过全片校验、恢复与飞牛实际直放后，才允许对真实媒体确认替换；③ 部署端提供 `JAVSP_REPAIR_ROOT`（并让飞牛/整理器排除 `.javsp-repair`，可选提供委派 cgroup 叶组 `JAVSP_REPAIR_CGROUP_DIR`）。功能默认关闭，不能由 Web 绕过部署开关。
8. **未改动/未触碰**：未 push、未部署、未改生产 NAS/原视频/凭据；测试仅在隔离临时根与合成夹具上进行。
