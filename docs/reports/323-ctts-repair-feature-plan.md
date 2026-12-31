# 323 · 直放兼容性：无损修复与转换中心实施方案

> 交付 DeepSeek，按 §9 逐项执行、先写失败测试再实施。本文只做设计，不是已上线说明。`git fetch origin main` 后核对独立工作树 HEAD = origin/main = `eb083370ff14c402d89bfce004c9a5343c1e68d6`。本轮不改代码、镜像、配置或媒体，不接触生产，不部署、不推送。

**326 修订（基于 `6b75e56b`，取代默认低峰和固定限速）**：管理员启动后，单片、批量均默认全天可运行，空闲时利用余量，竞争时让其他应用优先。低优先级覆盖重建、验证、备份、恢复；低峰时窗、CPU/I/O 软上限改为可选，默认关闭。实际效果依内核、调度器和容器资源组而定，不承诺零干扰。详见 §3.3、§5、§9 D2。

**325 修订（取代原保留策略）**：原片备份仅用于安全替换和回滚。默认逐片在正式路径复验通过、缓存持久化成功后立即自动删除本次临时原片备份，不等待批次结束，不设按天到期任务。任何门槛未通过都不发起删除。本文仍仅为后续实现方案。

**目标**：管理员从问题清单或详情选定已索引的高风险视频，确认后后台逐个重建显示时间；候选验证通过才备份原件并原子切换，正式文件复验和更新风险标记后才按策略删除备份。管理员可在独立的「转换与修复」页管理队列、资源和备份。无损指视频编码内容和音频载荷不变，不是容器逐字节一致，也不保证所有播放器都能直放。

**首版边界**：Go + SQLite + Linux 本地文件系统 + 镜像内 ffmpeg/ffprobe/mkvmerge + React Query。先交付单片，再开放显式多选，同一条执行路径。不是通用转码器；不提供任意路径、参数、下载或自动重编码，不自动修全库。工具、权限、时间基或验证证据不足时拒绝替换。批量功能必须在两类帧率的单片副本、回滚和中断恢复通过后才开放。

## 1. 依据与选择

- [319](319-ctts-marking.md) §1–4 与 `go/internal/videocompat/detect.go:34–173`、`sps.go`：纯 Go 判容器、视频轨、ctts、SPS 重排能力和有界切片。`risk` 是入口，不等于已经证明全片有真实 B 图片、恒帧率且可修。`go/internal/wire/videocompat.go:58–165` 合并本地及媒体连接目标；`go/internal/videocompat/service.go:381–486` 同路径多 ID、管理员才有路径。**检测可见不等于授权写入**。
- [322](322-ctts-sqlite.md) §1–4、`videocompat/store.go:20–25,429`、`service.go:188–333,544–570`：revision 触发单飞扫描、size+mtime_ns 复用、整快照事务和损坏重建。不能把不可丢的提交日志放进可重建缓存；也不能靠 GET 必然发现同名替换。
- 320/321 的独立报告未出现在该基线 `docs/reports`，下列是任务交接的副本实验，非本次复测：普通 MP4→MKV→MP4 未恢复时间；Annex B 裸流重新解析后抽查倒退 691→0，NAL/AAC 哈希一致。File A–H 中 5 个 High 为 2997/100，3 个 Main 为 30000/1001（含 File F），均 1080p H.264 8-bit + AAC、无内封字幕。不能据 profile 推帧率，也未证明所有文件满足下述编辑表、起点和完整验证条件。
- File F 约 5.4 GB，i5-6400 NAS 本地副本：复制 48.6 s、抽流 47.8 s、重建 67.8 s、回封 116.7 s；后三步 232.3 s，含复制 280.9 s。生成 ctts、与 PC 输出等大，末段 900 帧无倒退，前两段在 NAS 未重测。直接读原件可省首次复制；磁盘是转换瓶颈。**这些时间未含全片解码、备份、限速及索引刷新**，不能承诺四分钟完工。
- 选现有 Go 容器内单 worker：同一媒体命名空间、锁和 UID，可用同盘 rename；宿主脚本、Docker socket、特权容器、常驻 sidecar 都不需要。复用现有数据卷和已授权可写媒体卷，根目录只由部署端指定；不增挂宿主根、设备或 cgroup 写权限。独立 sidecar 仅在将来确需独立硬资源配额时另评估。`wire/app.go:434–456` 现有任务有自己的分类、worker 数与完成回调，不将修复伪装为刮削任务。

## 2. 镜像与能力门禁（先做可行性样机）

1. `Dockerfile.go:12–50,62–85,124–153` 保留 Node、Go、Python、浏览器分支、FFmpeg 7 系验证与健康检查；在 runtime 之前加同 Debian suite 的 `mkv-build` 多阶段，目标 `linux/amd64`。首选固定 **MKVToolNix 104.0** 官方源发布包（从 [官方发布目录](https://mkvtoolnix.download/sources/) 核对实际文件名、签名和 [文档](https://mkvtoolnix.download/doc/mkvmerge.html)）。不假定系统 apt 候选 ≥90，禁止 latest。若该版本不可得或不兼容，停在样机阶段，提报另一固定 ≥90 版本，重跑全部媒体用例，不能静默降级。
2. 实现者新增 `scripts/mkvtoolnix.lock`（确切版本、HTTPS URL、SHA256、签名 URL、签名者完整指纹）及 `scripts/build-mkvmerge.sh`。先独立核对官方发布密钥和签名，再提交锁及公钥；构建用 `gpgv` 专用 keyring 和 `sha256sum -c` 双验，任何不符失败，不动态信任下载站给出的 hash。**本轮未核实上游制品/指纹**，不能填猜测值。检查 `.dockerignore` 是否允许早期 COPY。固定同套 trixie 基础镜像及 digest 前核对 CI 的 FROM 解析；不随意切换现有 runtime 发行版。
3. builder 依该版 INSTALL 装编译依赖，确认 `./configure --help` 禁用 GUI，按该版 rake 目标仅构建 CLI；用 `ldd`/`dpkg-query -S` 生成动态库包清单，runtime 仅安装审查后的 `--no-install-recommends` 运行库、复制 mkvmerge 及必要数据/版权文件，不复制工具链、GUI、私有 glibc 或整套 builder。核对该版 COPYING、依赖版权、GPL 对应源码提供/构建脚本和分发义务，随发布记录来源及 SBOM。对比同基线两种浏览器开关镜像体积、层和漏洞；增量 >100 MiB 需复审，不靠删除原有依赖过关。
4. `.github/workflows/docker-fnos.yml:198–254,583–631` 生产/预览同测，联查 `docker-image-audit.yml`、`tests/test_docker_image_contract.py`。构建时断言版本、无缺库、两种帧率探针；启动只用固定绝对路径 + 短超时检查版本、数据库、平台和根授权，无联网补装。运行环境不合格返回 `available=false, reason_code`，禁新任务但保留历史/恢复告警；不拖垮 319、主站健康检查或 Python 旧预览。无需改入口脚本，除非新增只读部署开关传递；建议 `JAVSP_REPAIR_ENABLED=0` 默认关闭、`JAVSP_REPAIR_ROOT` 无值即拒绝写，Web 不能改根。关闭也要检查未完成提交，不能继续自动写媒体。

## 3. 授权、文件边界与调度

### 3.1 从 ID 到稳定文件

- `wire/videorepair.go` 复用 319 本地目标提取，单独保留来源；只接收 `film_id`，必须唯一映射到一个本地已索引视频且在显式可写根内，拒绝仅远程连接、URL、目录、多个分片或歧义 ID。多个 ID 映射同一路径按设备+inode 去重并返回别名关系；不同硬链接（nlink≠1）拒绝。请求、出队、提交前都重查索引和身份。入队须 319 命中 `state=ok && risk && missing_ctts && has_b_frames`；正式执行重新 Analyze，不能以旧缓存或前端值授权。
- `go/go.mod:3,11` 已有 x/sys。Linux 以部署根目录 fd 为锚，拒绝绝对相对项、空/点/上跳、保留工作目录；`unix.Openat2` + `RESOLVE_BENEATH|NO_SYMLINKS|NO_MAGICLINKS|NO_XDEV`，逐级目录 fd、`O_NOFOLLOW`、`fstat` 普通文件；拒绝设备、FIFO、符号链接、跨挂载、非受控可写目录。非 Linux、缺 syscall 或未经认证的网络/叠加文件系统禁替换；提供平台 stub 使其他环境能编译。不要只用字符串前缀、EvalSymlinks 或先检查再按原路径打开。新增 `videocompat.AnalyzeFile(*os.File, ext)` 复用原解析，原 Analyze API 不变。
- 记录 root 身份、相对位置（仅受限 DB）、dev/ino/size/mtime_ns/ctime_ns，打开后持有源 fd 和非阻塞独占 advisory flock；子进程经 `ExtraFiles` 使用只读 `/proc/self/fd/3`，固定私有 cwd，禁外部数据引用、网络协议和非 MOV demuxer。工作目录在媒体父目录下 `.javsp-repair/<随机任务ID>/`，0700，独占创建、umask 077、文件 0600，备份/中间件用非媒体后缀；拒绝预置目录劫持。确认 JavSP、整理器、飞牛扫描排除此目录，不能确认则改为同文件系统受保护且不在扫描范围的专用目录或禁用。外部程序只读源、只写固定工作名；禁止 shell 拼接、继承凭据/任意环境或接受客户端命令。工作目录不能通过静态文件、文件浏览或下载 API 读取。
- `flock` 不阻止外部不合作的写者；校验和 rename 间也无通用 inode CAS。仅在单实例、可信父目录、无并发整理/下载覆盖的安全条件下开放（针对目标文件，不要求全机停工或等到夜间）。现有整理/删除/移动等写路径接入同一 target lease；不能接入的外部写者必须停用。检测到占用、身份/父目录变化即停止。容器看不到全部飞牛播放句柄，不宣称自动识别空闲；管理员必须确认已停播，播放中旧 fd 可能仍读原件。不要强制关闭其他进程。

### 3.2 独立持久化与互斥

新增 `go/internal/videorepair/`，`wire/app.go:145–147,221–222,801+` 持有 `Manager`，在索引/缓存可用后启动，关闭顺序为停接单→取消可中断步骤/等待提交安全点→回收进程和 worker→关闭 repair DB→关闭 VideoCompat/索引。复用 `modernc.org/sqlite`，`<dataDir>/video-repair.sqlite3`，私有目录、0600、单连接、WAL、busy_timeout=5000、synchronous=FULL、user_version=1、外键开启；进程级实例锁。**不可**照搬 322 损坏时自动重建或退化内存；失败则停写并提示人工恢复。

| 表 | 必需字段（时间 UTC，字节/纳秒 int64，ID 随机） |
| --- | --- |
| batches | id PK, actor_id, request_id, payload_hash, created_at, order_mode, schedule, paused, cancel_requested；UNIQUE(actor_id,request_id) |
| jobs | id PK, batch_id FK, ordinal, film_id, source_key, root_id, relative_name, src_stat, fps_num/den, status, stage, stage_done/total, attempt, retry_of, cancel_requested, error_code, version, created/started/updated/finished_at |
| commits | job_id PK, phase, original_sha256, output_sha256, output_stat, backup_stat, backup_state, backup_bytes, created_at, refreshed_at, policy_snapshot, check_version, checks_json, postchecked_at, cleanup_intent_at, deleted_at, cleanup_code；文件名按 job_id 推导 |
| settings / events | 单行版本化策略；事件只存 job_id、操作者内部 ID、阶段、枚举码、时间、计数，不存 stderr、标题或路径 |

`source_key` 为稳定设备+inode 标识，另以规范相对位置做活动唯一索引（含 paused、恢复中）；SQLite 部分唯一索引 + `BEGIN IMMEDIATE` 中创建批次/子项、CAS 领取和状态版本，事务不跨外部 I/O。终态历史默认 90 天，仍有备份或未决事务永不随历史清除。日志只用随机 ID、阶段、耗时、退出类别；屏蔽请求体、argv、ffprobe tags、PathError、进程输出和真实媒体标签。

`videocompat.Service` 加共享协调器：`EnsureScan` 启动前原子 TryAcquireScan，持有到 runScan 最后一次 persist/失败退出；修复单片开始前公平等待扫描结束，持有 repair lease 至复验、刷新及本轮清理决策落库完成；GET 仍立即返回快照，忙时合并待扫 revision/force，手动重扫忙返回原结构 `started:false` 并安排释放后执行。两片间让待扫先行。不可持 service.mu 等外部锁，也不可持 repair lease 调会反向等待的 EnsureScan。新增 `RefreshTarget` 在独占下重取目标、强制 Analyze、更新全部别名及 size/mtime、经 322 事务 persist 后发布新快照；失败标 `refresh_pending`，失效旧条目并排队重试，不能因此再转换。启动先恢复提交再允许扫描。

### 3.3 326 · 默认低优先级，按需让步而非定时停工

**分开控制面和重负载**：主 Go 服务维持正常优先级，负责 API、锁、状态机、审计和短事务。新增内部 Linux helper（固定入口、私有管道、继承已授权 fd、白名单操作，不接受客户端命令），承担媒体预检、读表、抽流、重建、回封、全部解码/哈希、备份/恢复复制及文件刷盘。网页 preview 只取现有轻量数据；需读媒体时也经过同一低优先槽，忙则返回等待，不另起满速探针。JavSP 日常扫描和其他应用不降权。

| 设置与默认 | 实现及真实边界 |
| --- | --- |
| `max_active=1`，允许 0/1 | 0 暂停领取，1 全局串行；片内 FFmpeg、mkvmerge、解码和哈希也串行，批量共用同一槽。不随主任务 worker 数扩张。 |
| `priority=low`（可明确改 `normal`），`decode_threads=1`（1–2） | 低优先启动器设绝对 nice **19**、`ionice -c 3`（idle，无级别参数），子进程继承；解码输入前 `-threads 1`，Go helper `GOMAXPROCS=1`、单循环分块。此为单解码线程，不声称 mkvmerge、copy、Go runtime 只有一个 OS 线程。normal 只对新进程停止主动降权，不申请提权。 |
| `cpu_percent=0`、`io_mib_s=0` | 0=不固定封顶，空闲可跑满可用单线程。管理员可选 CPU 25/50/60/80/100（100=一核）、逻辑读写合计 8/16/24/40/64 MiB/s，额外软上限不替代调度优先级。 |
| `adaptive_yield=true` | 优先靠内核调度；有可靠压力信号时再短暂让步，无信号不伪称系统空闲。可关闭主动让步，不改变 nice/ionice。 |
| `rss_mib=512`（384–1024） | 合计外部 RSS 连续 3 次每秒越线就终止，cgroup v2 可用余量不足 256 MiB 不启动；Go 仅流式解析，probe 元数据 ≤4 MiB、单行 ≤64 KiB、stderr 环形 32 KiB 仅在内存分类。RSS 采样不是防 OOM 硬限。 |
| `reserve_gib=5`（5–100），`window_enabled=false` | 默认单片/批量确认后即可排队，不以负载低或无人看其他片为启动条件。仅开启时校验服务端时区、起止不同、支持跨午夜；到点停领，当前片于安全阶段暂停，下一窗口重验后续跑，手动暂停不自动解除。目标片仍须停播、停写。 |

**实施顺序与降级**：

1. `limits_linux.go` 在 exec 前用单线程启动器设置 `setpriority(PRIO_PROCESS,0,19)` 和 `ioprio_set(IOPRIO_WHO_PROCESS,0,3<<13)`，再 exec helper/固定工具；Go 启动器须 `runtime.LockOSThread` 后直接 exec，不能给服务中的任意 goroutine 调 nice。避免依赖 slim 镜像含 ionice 命令。每次启动握手读回真实 nice 和 `ioprio_get`，对新线程抽查。nice 只影响竞争同调度域的普通 CPU 任务；idle 需要块调度器支持（如 BFQ），缓存、异步回写、虚拟盘和网络存储可能不服从。系统调用成功仅标“已设置”，未知设备效果标“未验证”。
2. **可选 cgroup v2**：从 `/proc/self/cgroup` 和 mountinfo 确定实际层级，查 controllers、父级 subtree_control、只读挂载及 worker 的实际归属。仅部署端已提供专用、合法委派的 worker 叶组时，由受限启动器在开始工作前加入该组并读回 `cpu.weight=10`、`io.weight=default 10`（常规兄弟组 100；由部署端预设），确认子工具也在该组。只与争用同一父级资源的兄弟组相比分权，不是 10% 硬限；容器内叶组权重不能决定与其他容器的份额，跨容器需宿主在共同父级安排独立 worker 组并验证块设备支持。若只有整个 JavSP 容器可调，保持不动，避免拖累 Web。禁止 Web 创建层级、写任意控制文件、加 SYS_NICE/特权或挂宿主 cgroup。严格上限另由部署端配置 `cpu.max/io.max/memory.max`。
3. **动态让步与防饥饿**：每 2 s 采样可读的 CPU/I/O PSI `some avg10`（标注 host 或本组范围，不能推断具体应用），连续 3 次 CPU≥25% 或 I/O≥10% 时进入让步，连续 5 次两者低于 15%/5% 后退出。复用统一预算器，忙时对重负载最多主动让出 75% 时间，短片段等待 ≤250 ms，每秒至少给 250 ms 可运行机会，不能因一直忙而无限延迟领取；手动软上限更严时按上限。10 分钟无有效工作量但确认仍受争用时告警，允许管理员改下次启动为 normal 或另选时窗，不偷偷提权。idle I/O 可能长期得不到服务，不能保证持续饱和下必然完工；压力消退后自动恢复，FIFO 保序。
4. **预算器**：helper 复制/哈希按块令牌桶（突发 ≤2 MiB）；外部程序按 250 ms 差分统计进程组 CPU ticks、`/proc/<pid>/io` rchar+wchar，按单调时钟和读写总量取最大等待，不重复扣账。仅在主动让步或显式软上限触发时短时 STOP/CONT 专属工具组，监督端在组外、必须保证恢复信号；不冻结锁管理、数据库和提交。逻辑字节不等于物理盘带宽。取消先 CONT 再 TERM，5 s 后 KILL+Wait；父死信号和启动回收须覆盖整个组，校验 PID 起始时间，不误杀复用 PID。
5. **能力必须可见**：每项输出 `requested/observed/state/reason`，状态 `off/applied/unverified/unsupported/denied`。cgroup 不可用则退回进程优先级，ionice 被拒则保留 nice+主动让步，PSI 缺失仅关闭自适应并提示；nice 不可用时优先使用已核实的独立 CPU 权重，否则降级为可计量的 50% 单核软目标。I/O 优先级与独立权重均不可设置时尝试 16 MiB/s 逻辑软目标。若连对应回退预算也不可实施，或明确要求的上限失效，则 `resource_blocked` 暂停并提示，不默默全速跑。降级值只在对应故障下生效，取用户更严上限；每次重启/恢复重新探测，不缓存上次绿灯。

**暂停不是断点续转**：队列/批次暂停立刻阻止领取；当前片软暂停等当前阶段完成，持久化阶段后释放 lease，恢复重新绑定身份、校验中间件摘要；首版可直接清理中间件、恢复从预检重跑，UI 明示。紧急停止在提交前终止并清临时，批取消只影响未完成项。提交临界区不可暂停/取消，等待结果；已成功项不随批取消回滚。持久化策略、用户暂停位、等待原因及阶段，不持久化可重用 PID 或瞬时令牌。重启先做 §5 对账，queued/paused 等管理员恢复，运行中未提交项 `interrupted` 可重试，不自动续写；已替换项只复验/恢复，不重新转换或因恢复自动删备份。普通负载让步不是暂停，不清中间件、不重置进度。

## 4. 单片算法与验收合同

### 4.1 预检与帧率

命令块是工程师在**中性私有工作目录**的等价示意，生产用固定 argv；`SRC` 为继承 fd，`RATE` 仅由后端有理数白名单生成。先用 Go 检查顶层、样本表和自包含 dref；再探测默认展示视图和忽略编辑表的物理视图，二者不可混算。

```sh
ffprobe -v error -protocol_whitelist file -f mov -show_streams -show_format -show_chapters -of json "$SRC"
ffprobe -v error -protocol_whitelist file -f mov -ignore_editlist 1 -show_streams -show_format -of json "$SRC"
```

1. 首版仅非分片、自包含、无加密 MP4、单 `avc1` Main/High 逐行 8-bit yuv420p，≤1920×1080，1 条 AAC-LC 单/双声道，固定配置；实际切片或解码须见 B。多音轨、无音轨、HEVC、MOV、10-bit、隔行、封面轨、字幕/附件/数据轨、章节、旋转矩阵、色彩或参数集切换、不支持的 tag/私有元数据、损坏/越界/大小或时长异常均 `skipped` 并给具体码，不能只 map 第一条悄悄丢轨。建议源 ≤64 GiB、时长 ≤6 h、样本数及盒长度设上限并检查整数溢出。外挂字幕、海报、NFO 不读取重写或改名；保持视频原路径。
2. 解析 `mdhd.timescale` 和完整 `stts`，校验 `Σcount=stsz.count=N`、每个 delta>0、总时长及每个前缀累计 tick 与 `k*timescale*den/num` 误差 ≤1 tick（整数交叉乘、防溢出），只允许恒定或同一时基舍入的相邻整数。用精确 `avg_frame_rate`、`r_frame_rate`、N/物理时长及可用的 SPS timing 交叉检查；后两种近似提示不能覆盖样本表。若两候选都落容差，要求存在精确唯一的时基证据，否则拒绝。`30000/1001≈29.97002997` 与 `2997/100=29.97` 两小时约差 7.2 ms；禁止浮点四舍五入、按 High/Main 或整批继承。VFR、缺表、时间跳变、异常首尾、证据冲突不硬套。
3. 校验 `elst` 及物理包范围。视频无 edit 或单段 rate=1、无空段、media_time=0、全长（电影时基舍入 ≤1 tick）才可忽略；有剪辑、非零起点、空白或复杂偏移先拒绝。AAC 允许明确可解释的单段 priming/尾填充（以 skip_samples、包时长和编辑表核对），回封音频输入保留默认 editlist；无法证明实际播放区间不变即拒绝。两种视图记录首尾、包数和有效采样范围。若副本显示目标组有其他合法 edit，必须另补夹具和数学证明后扩范围，不能一律忽略。

### 4.2 三步无损重建

```sh
ffmpeg -nostdin -n -v error -xerror -progress pipe:1 -nostats -protocol_whitelist file -f mov -ignore_editlist 1 -i "$SRC" -map 0:v:0 -an -sn -dn -c:v copy -bsf:v h264_mp4toannexb -f h264 raw.h264
mkvmerge --ui-language en --output rebuilt.mkv --default-duration "0:${RATE}p" raw.h264
ffmpeg -nostdin -n -v error -xerror -progress pipe:1 -nostats -protocol_whitelist file -f matroska -i rebuilt.mkv -protocol_whitelist file -f mov -i "$SRC" -map 0:v:0 -map 1:a -map_metadata 1 -map_metadata:s:v:0 1:s:v:0 -map_metadata:s:a:0 1:s:a:0 -map_chapters -1 -c copy -movflags +faststart -f mp4 candidate.part
```

- `RATE=30000/1001` 或 `2997/100`；先在锁定版本验证参数可解析且实际输出正确。裸流去掉错误的容器时间戳，mkvmerge 按 AVC 图片顺序重建；直接把原 MP4 喂给 mkvmerge 不能替代。不要 `-r`、CFR 滤镜、`-shortest`、强行平移音频或补删帧。若自动探测裸流失败不用强制猜测。每步要求退出 0（mkvmerge 1 为警告也拒绝），产物普通非空、在预算内，成功后才进入下一步。
- 仅接受可保留的基本全局 tag、轨语言、标题及 disposition，预检列白名单，回封按源复制并复核，允许 muxer/brand/时间表变化，不泄漏 tag 到日志。工作目录权限隔离且被扫描排除；中间件验证不再依赖它时尽早删，候选保持 `.part`，Go AnalyzeFile 显式给 `.mp4`，不能因临时扩展名误判。

### 4.3 完整验证（替换的必要条件）

对源和候选分别执行下列**流式**审计，逐行处理、不把全片 JSON 收进内存。命令供对照；正式版以整数 tick、time_base 和有理数运算为准。`-show_frames` 读解码器输出顺序，不按时间再排序，不以包 DTS、包 PTS 顺序或自动修正的 best_effort 代替显示时间。

```sh
ffprobe -v error -threads 1 -select_streams v:0 -show_frames -show_entries frame=pts,best_effort_timestamp,duration,pict_type,decode_error_flags -of compact=p=0:nk=0 "$FILE"
ffprobe -v error -ignore_editlist 1 -select_streams a:0 -show_packets -show_data_hash sha256 -show_entries packet=pts,dts,duration,size,data_hash -of compact=p=0:nk=0 "$FILE"
ffprobe -v error -select_streams a:0 -show_packets -show_entries packet=pts,duration:packet_side_data=side_data_type,skip_samples,discard_padding -of compact=p=0:nk=0 "$FILE"
```

| 检查 | 放行条件（全部 AND） |
| --- | --- |
| 结构与计数 | 源、候选重新跑 319；候选 `state=ok && !missing_ctts && !risk`，ctts 条目合法、计数和=N、有非零 offset；stsz、全片 VCL 图片数、源与输出解码帧数均 N。源实际有 B；两边解码退出 0、无 error 级 stderr/损坏帧，缺时间戳或不完整结果拒绝。 |
| 显示顺序 | 源只记录倒退/重复作对照，不要求坏时间本来正常。候选逐帧实际 `pts[i]>pts[i-1]`，倒退=重复=0；每帧相对首帧与 i/fps 偏差 ≤2 ms + 1 输出 tick（容纳 MKV 毫秒量化），不允许跳帧或尾帧缺失；另核算逐样本 DTS+ctts 及 edit 映射，避免探针合成时间掩盖错误。 |
| 视频载荷 | 源与候选 `codec/profile/level/width/height/pix_fmt/SAR/field_order/color_*` 一致；按 MP4 样本解码顺序拆长度前缀，逐 AU 对 `长度+原始 NAL bytes` 做 SHA-256 流摘要并比数量与顺序，含 SEI/VCL；avcC 中 SPS/PPS 按 ID 与内容核对，仅允许 Annex B 转换带来的同字节参数集重复和起始码/长度表示变化，未知差异拒绝。不要比较整个容器或直接比较带自动插入 SPS 的裸流文件。 |
| 音频 | codec/profile/采样率/声道布局/ASC、语言、默认轨一致；忽略 edit 后逐包 size+数据 SHA-256 有序相等、包数和总采样数一致；正常播放视图有效样本、priming/padding 一致，时间轴无新间隙，包时间相对原偏差 ≤1 音频 tick（另计电影时基舍入）。 |
| 同步及尺寸 | 用源**计划**视频起点+N/fps 和源有效音频首尾作参考，不用坏源末个解码 PTS。候选视频起、尾、总时长各差 ≤1 帧，音频有效首尾差 ≤1 ms+1 音频 tick；首尾 A−V 相对源变化各 ≤1 帧且绝对值 ≤80 ms，容器时长差 ≤max(1 帧,1 AAC 包)+2 ms；候选非零且大小差 ≤max(源 3%,1 MiB)。超界人工审查，不自动放宽。 |

替换前两次、替换后一次全片软件解码，2 h 片可能比回封慢得多；按实测解码 fps 估算 `3N/fps_decode` 加复制和转换，先测 60 s 再给 ETA。首中尾各 900 帧仅作早退/诊断，**没有仅抽样即可替换的入口**。单工具无字节/帧/CPU 进展 180 s 报停滞（排除已计量的主动让步、窗口外等待及可证的调度饥饿，faststart 搬移需监控读写；无证据的卡死不无限豁免），单片活动时长上限 `max(60 min, 6×片长)`、封顶 24 h，超时不提交；若已替换则保留备份待核。全片验证证明时间和载荷约束，不等于飞牛真实直放验收。

## 5. 空间、提交协议和恢复

**先算最坏峰值**：S=源逻辑大小，`f_bavail * f_frsize` 取实际可用，考虑配额/inode；按 raw、mkv、candidate、独立备份最多各 S 约 4S 估算，另留增长与安全线。实现预算 `ceil(4.2*S) + max(5 GiB,配置保留量)`，5 GB 文件约 15–20 GB 中间件及备份，实际准入约 21 GB+保留线；源本身已占用不重复计。逐阶段按剩余产物预算重检，每秒检查保留线和产物上限；另查数据卷可用 ≥256 MiB 供 DB。释放 raw/mkv 后再备份，不能假设删除立即回收。低空间、配额未知且无法安全写、ENOSPC、短写或 fsync 失败都停；不借跨盘 copy 覆盖原文件，不自动删历史备份腾空间。

**326 调度边界**：低优先策略同样覆盖备份、回读、正式路径复验、回滚复制；长时间让步、暂停恢复、重新进入窗口及进入替换前重新查空间、授权和源身份。每秒空间/内存监护与取消响应独立于低优先 worker，不因让步停止。磁盘保留线、内存安全和同片占用优先于防饥饿；不能为赶进度跳过验证、提前删除或提高权限。短暂的意图落库、rename/unlink、必要目录 fsync 和结果记账属于不可中断区，不施加 STOP/人为延迟；若窗口结束或请求暂停，先完成当前原子步骤再停，未复验完保留备份。

**提交采用同文件系统独立副本 + 原子 rename**，不以硬链接作唯一备份，不先移走原件。提交状态落库与文件系统不是一个事务，以可重放的意图、文件摘要和目录 fsync 衔接：

1. 完整验证后算候选整文件 SHA-256；确认源仍为原 inode、元数据未变。复制源 fd 到受保护的 `original.partial`（O_EXCL，低优先，按需限速），计算整文件 SHA-256，与预先记录的源摘要比对；落盘后重读备份、核对长度和 SHA，fsync，再 `RENAME_NOREPLACE` 到 `original.bak`，fsync 工作目录及新建目录的父目录，写 `backup_ready`。备份目录 0700、文件 0600，另存原 mode/uid/gid/时间等恢复所需元信息。备份不可读、工具失败、取消时原路径仍是旧文件。
2. 候选承接原 uid/gid 和普通权限（先 chown 后 chmod），不扩权，ACL/xattr 无法无损处理或存在特殊位即拒绝；不为此增加 capability。mtime 使用新的提交时间以触发媒体扫描，保存原 mtime 供恢复。fsync 候选和目录，再次检查索引、根/父 fd、源身份、摘要、候选身份、停播确认、剩余空间和取消位；持锁 CAS 到 `replace_intent` 后禁止取消。用同盘 `renameat(workfd,candidate,parentfd,basename)` 一次替换，fsync 两目录；EXDEV/只读/占用即停，不 unlink 原件、不原地写。
3. 写 `installed`，执行 §5.1 正式路径复验，全部通过才记 `verified_installed`，更新 §3.2 缓存，再执行 §5.2；此处不能提前标 success。相同路径不重复建影片，不动其他媒体、字幕和库主键；必要时按项目既有索引刷新元数据。提示飞牛可能需刷新该片/重开播放，不能保证立即清索引。缓存失败只重刷，不回写媒体。
4. 后验失败：仅当现目标确为本任务刚装入的文件且备份完好才允许回滚。将备份复制到同盘 `restore.part`，验证、恢复属性及原 mtime、fsync，持久化 `restore_intent` 后原子替回并 fsync，复核原 SHA、强制重扫，状态 `rolled_back`；仍保留备份。若磁盘不足、目标被外部更改、目录 fsync 或 DB 提交结果不明，标 `needs_attention`，冻结该目标/批次、保留两份证据，不猜测或连续覆盖。不能承诺掉电后永远无需人工处理。
5. 重启在领取前核对 DB 和已知私有工作目录：意图前且源摘要匹配→`interrupted`，只清本任务可证的临时件；`replace_intent/installed` 下目标=输出且备份=原→补后验和刷新，目标=原→未切换，不自动再装；`restore_intent` 下目标=原→补回滚记录，否则需重新授权恢复。目标丢失、第三种摘要、备份不符、孤儿或 DB 损坏→人工处理，禁自动删/重建。断电点逐一注入，恢复反复运行幂等。
6. 恢复仅在仍有可验证备份时允许，走同一串行队列和第 4 步，不允许与清理竞态。常规临时件清理使用任务白名单与目录 fd，永远排除备份和未决证据，不对用户路径 RemoveAll。备份与影片同盘不能抵御盘坏；删除后 JavSP 无法撤销，重要媒体另做独立备份。

### 5.1 325 · 删除前必须具备的证据

- **正式路径再验，不只看候选**：替换后关闭旧源及构建进程句柄，从可信根重新解析库目标，确认仍是已安装候选的 dev/ino、大小、权限、mtime 和完整 SHA-256，索引别名未变；比对受保护备份与原 SHA、长度、身份。所有检查绑定 `job_id + attempt + 原/新摘要 + check_version`，不得复用其他片、旧尝试或仅缓存的绿标。
- **再次完整跑 §4.3 的输出侧**：从正式文件逐帧软件解码到 EOF，无错误、真实 B、显示 PTS 倒退/重复/丢帧均为 0，N、时长、分辨率、编码/profile、像素格式、逐 AU NAL 摘要、AAC 逐包有序摘要及音轨参数、有效采样数、音画起尾偏差全部满足同表阈值。与先前已落库且由原片 SHA 绑定的源侧基准比，缺基准必须从已核验备份重建或停；不能以相同大小、抽样或 ffprobe 退出 0 代替。预算改为源、候选、正式文件**三轮**解码，约 `3N/fps_decode` 加 I/O；替换后复验可停止但只转为保留待核，不撤销已完成的 rename。
- **检测及播放**：正式文件重新 Analyze 及 `RefreshTarget`，内存和 SQLite 回读同一新身份对应的 size/mtime、全部别名、`state=ok && !missing_ctts && !risk`，ctts 样本覆盖完整。缓存失败、超时、权限变化、检查结果缺项或不确定一律保留，明确提示“已替换，复验未完成，原片备份仍在”；明确成品错误按第 4 步回滚。启用前两组副本分别在飞牛确认实际直放（非转码），首中尾各约 30 秒、拖动、音画同步；换工具链/新增未认证组合须重新验收。已认证组合常规任务无需逐片人工点播；管理员选 `require_playback=true` 时留在 `awaiting_playback`，等待时释放全局扫描锁和执行槽、保留目标预约；确认实播通过并停播后重新获锁、核验身份、摘要及刷新结果才能继续；无法确认或播放异常则保留并提供恢复，不把本地解码说成飞牛实测。

### 5.2 325 · 一次性自动清理与审计

1. 修复功能本身仍默认关闭；启用后管理员策略 `auto_delete_verified_backup=true`、`require_playback=false`，预检与确认显示并绑定策略版本。只有**提交时已明确同意且当前仍允许**的任务可自动删；关闭立即阻止尚未进入删除临界区的操作，重新开启不追溯旧任务。关闭时 `success_retained`，主动保留至管理员逐项处理。历史、孤儿、失败、回滚、未决或重启中断的备份不做定时清扫；释放空间不是绕过校验的理由。
2. `CanDelete` 必须同时满足上述授权、§5.1 全部通过且记录持久化、无恢复/取消/暂停/并发写/待处理错误、任务及文件身份未变。继续持目标锁，在短事务 CAS 写 `cleanup_intent` 和审计证据，提交失败绝不删；再用父目录 fd 和 `fstatat(...,AT_SYMLINK_NOFOLLOW)` 复查两文件普通、各自 inode/ctime/size/mtime 匹配最终验收值、nlink=1 且互不相同。**不再改名**：`original.bak` 已是私有目录中的独立回滚副本，二次改名不释放空间、反而增加崩溃分支。仅 `unlinkat(workfd,"original.bak",0)`，永不删除影片正式路径、任意传入路径或整个目录；关闭备份 fd，fsync 工作目录，复查备份名不存在、成品仍在，再事务写 `backup_state=deleted,deleted_at,success`。此后禁恢复，保留审计而非原片。
3. 门禁未过不调用 unlink；unlink 返回错误且文件仍匹配时 `cleanup_failed`，界面明确“修复通过，删除失败，原片备份仍在”，提供复核后重试清理/恢复，不能重复转换。管理员手动 `cleanup` 以本次单片明确授权代替自动策略许可，也必须重走 §5.1、权限、锁及意图，不得强删。中断或 DB/目录同步不确定时冻结自动删除：若备份仍在则保留并要求人工复核；若已 unlink 但 fsync/记账失败，**不能保证原片仍在**，标 `cleanup_unknown`，提示“删除结果待核，暂不可恢复”。启动先检查 `cleanup_intent`，优先于第 5 步：备份存在不续删，缺失且意图及完整通过证据、正式文件摘要均匹配才补同步、记 `deleted_reconciled`，否则 `needs_attention`；绝不向新同名文件重放 unlink。无意图的缺失不能推断成功。
4. 每项记录策略、检查版本与计数、摘要匹配结果、确认者、时间、删除结果/错误码及逻辑字节；审计沿用 90 天，未决记录不清，历史清理绝不触发媒体删除。删除后重新 statfs，显示“已删除备份 X 字节”和当前可用量，而非承诺立即腾出 X（旧播放 fd、快照、回收站可能延迟）。释放前仍按 4.2S 预检；空间告急、清理失败或不明时暂停后续片，通知管理员，不借下一片覆盖未决备份。

## 6. 批次、状态和进度

- 管理员显式勾选 1–20 个 ID，预检逐项展示可修、受阻、重复、帧率与字节；默认按选择顺序，可选小文件优先或按精确帧率分组再按大小、原序稳定排序。未知帧率不猜。批次为单片作业集合，不合并命令或共享 fps；首批推荐两组各 1 片先验收，余下再手动提交。默认逐片删除时按 `max_i(4.2*S_i)+保留线` 估计新增同卷峰值，选择保留时按 `max_i(Σ前序保留备份大小 + 4.2*S_i)+保留线`；开跑前及每片重算，空间不足暂停剩余项，不替用户删除备份或无声缩减选择。
- 状态 `queued → running(preflight/extract/rebuild/remux) → verifying → backing_up → replacing → post_verifying → refreshing → cleaning → success`；另有 `awaiting_playback/success_retained/cleanup_failed/cleanup_unknown`（后两项批次记 partial，禁止转码重试）；并列 `paused/cancel_requested/cancelled/skipped/failed/interrupted/refresh_pending/rolled_back/needs_attention`，恢复操作 `restoring`。预检不适用 skipped；单片验证失败不影响已成功片，可继续下一片；依赖/空间/DB/锁环境失效、连续两片验证失败或不明提交状态暂停全批。取消 queued 直接终态，运行中等清理完再终态。重试生成新 job、链接 retry_of、重走授权预检，未决提交禁止重试。批次显示 completed/partial/failed/cancelled 或运行/暂停和各状态计数，不把 skipped 计成成功。
- 每秒最多更新一次内存快照，5 s 或变化 ≥2 个百分点做 DB 检查点，阶段/意图即时持久化。ffmpeg 读 `-progress pipe:1` 的 frame/out_time_us/total_size，损坏源优先用 frame/N；faststart 时显示“整理索引”，等待进程成功。mkvmerge 固定语言解析 `Progress: n%`（兼容 CR、分片读取），失败用不定条；验证按替换前两轮、正式复验一轮分别统计帧数与哈希字节，备份按复制及复读量。工具未退出不能提前报阶段完成。
- 初始权重预检 5、抽流 8、重建 12、回封 15、验证 26、备份 10、替换 1、正式复验 20、刷新和清理 3；显示阶段真实进度和加权**估计**总进度，同一 attempt 单调、成功前 ≤99%。批总进度按预检预计工作秒数加权，缺样本退回按 S；终态算已处理并单列成功数，取消标停止而非全绿。近 30 s EWMA 分别给 MiB/s 或 fps；样本不足、暂停、主动让步、窗口外、阶段不可计量显示“估算中/等待”，不编 ETA。累计剩余工作量与下次开跑时间分开显示。仅活跃页一个列表轮询（2 s，后台标签页停，空闲 30 s 或手刷，断网指数退避上限 30 s），不逐行开连接、不新增 SSE。

## 7. API 合同（全部 AuthAdmin）

`go/internal/httpsrv/routes_table.go:136–137` 与 `wire/routes.go:83–84` 双注册，`wire/app.go:1330–1349` 的 `a.guard`/RequireAdmin 先行。保留 319 两条路由和 322 schema。`httpsrv/auth.go:932` 有 OriginAllowed，但不能据此假定所有 POST 已校验 CSRF；`frontend/src/api.ts:15–35` 是同源 cookie + JSON。新写接口强制 `application/json`、非空非 null Origin，按可信外部 scheme/Host/端口严格同源（核对 OriginAllowed 默认端口行为，代理只信部署配置），拒绝跨站 Fetch Metadata，不启跨域凭据；缺 Origin 失败关闭。若项目接入统一 CSRF token 同步复用。限制 16 KiB、拒未知字段/多 JSON、所有响应 no-store。禁止 GET 启动写任务。

前缀 `/api/library/video-repairs`，用固定路径避免动态路由冻结表歧义，共 6 条：

| 方法/后缀 | 合同 |
| --- | --- |
| GET 根 | `?batch_id=&status=&cursor=&limit=30`，上限 100；返回 `{available,reason_code,policy,resources,queue,batches,jobs,next_cursor}`，只读 DB/内存，列表不重探媒体。 |
| GET `/job` | `?id=<job_id>` → `{job,events,checks,backup,allowed_actions}`，事件分页/限最近 50；无真实路径、原始探针输出或标签。 |
| POST `/preview` | `{film_ids:[...],order:"selected"}` → 200 `{preview_id,expires_at,items:[{film_id,eligible,code,rate,size_bytes}],required_bytes,available_bytes,retained_bytes,auto_delete_verified_backup,require_playback,policy_version}`。仅本地有界读表，不跑全片；缓存绑定管理员、选择、排序、策略和文件身份 5 分钟，重启失效；大表/超时标未确认。 |
| POST `/batches` | `{request_id,preview_id,film_ids,order,schedule:"now"（默认）或"window"（仅开启窗口时）,confirm_backup:true,confirm_stopped:true,confirm_auto_delete,policy_version}` → 202 `{batch_id,jobs:[{id,film_id,status,code}]}`。只接收预检明确确认的可执行集合；不合格原因在 preview 明示，选择变化须重预检。 |
| POST `/actions` | `{request_id,scope:"job"或"batch"或"queue",id,action,version,confirm?}`，限定 pause/resume/cancel/retry/restore/cleanup/confirm_playback；全队列仅暂停/恢复，恢复、复核清理和实播确认仅 job 且二次确认，confirm_auto_delete 必须与预检策略一致；202 或同步 200。 |
| POST `/settings` | `{request_id,version,max_active,priority,decode_threads,io_mib_s,cpu_percent,rss_mib,reserve_gib,adaptive_yield,window_enabled,window_start,window_end,auto_delete_verified_backup,require_playback}`，按 §3/5 校验，200 返回有效策略及软限制能力；降速下一采样生效，删除授权收紧按 §5.2 即时生效，其他下片生效。 |

```json
{"id":"j_01","batch_id":"b_01","film_id":"f_A","version":7,"status":"verifying","stage":"decode_output","rate":"2997/100","stage_pct":42,"overall_pct":73,"speed":{"value":46,"unit":"fps"},"eta_seconds":null,"attempt":1,"code":null,"backup_state":"none","allowed_actions":["pause","cancel"]}
```

`request_id` 为客户端随机 UUID；所有变更以 `(actor_id,request_id)` 记幂等结果（actions/settings 增 `requests` 表，与业务写同事务），**先查重再验 preview 过期**；同内容重放返回原结果，不同内容 409。另设来源唯一约束挡多标签并发。`version` 为动作状态版本，不因进度轮询变化。错误 `{code,detail,retryable}`，401/403 鉴权或 CSRF，400/413/415 结构或大小，404 未知 ID，409 `STALE_PREVIEW/SOURCE_CHANGED/ACTIVE_JOB/BUSY/COMMIT_LOCKED`，422 `NOT_RISK/AMBIGUOUS/UNSUPPORTED_TRACKS/EDIT_UNSAFE/RATE_UNCERTAIN`，507 `LOW_SPACE`，503 `TOOLS_UNAVAILABLE/STORE_UNAVAILABLE`；执行中 `DECODE_ERROR/PTS_INVALID/PAYLOAD_CHANGED/AV_DRIFT/BACKUP_FAILED/RECOVERY_REQUIRED` 存 job 返回可读中文。只有允许的可重试状态显示重试，不回显底层异常。

## 8. 界面与操作流程

- `frontend/src/main.tsx:36,72,176,285` 加懒路由 `/next#/repairs`，影片库导航下管理员专属「转换与修复」，独立任务中心，兼容性清单及详情都有返回链接。`features/compatibility/VideoCompatibility.tsx:75–98,157+` 高风险候选显示“无损修复”和多选栏，`features/film/FilmDetail.tsx:161` 同一确认组件。普通用户无入口、直访拒绝且不请求任务数据；旧后端 404 隐藏，不影响 319。工具缺失显示管理员诊断，非候选给原因而非可点空按钮。
- 确认框列可执行/跳过数、帧率分组、磁盘峰值/已保留/可用、默认“立即排队 · 低优先级”（自选时窗另示）、备份位置“原片同卷受保护目录”、自动删除策略及是否需实播。默认文案：“将重建视频时间戳，不重新编码。替换后会再次全片检查；全部通过即自动删除临时原片备份，之后无法在 JavSP 恢复。复验未通过则保留备份。检查可能比转换更久，期间会占用磁盘。请先停止播放、下载和整理；完成后可能需要刷新飞牛影视。”保留模式改为“检查通过后保留备份，占用同卷空间”。停播与备份策略确认不预勾，自动模式另须勾选“我了解复验通过后将永久移除本次原片备份”，明确“确认修复 N 个”，提交禁双击，成功跳转批次；不自动全选。
- 任务页顶部队列开关、剩余空间、备份占用；`resources` 展开显示实际 nice、I/O 类、两类权重、软上限、PSI 范围、`yielding/wait_reason` 和降级原因。默认文案“低优先级 · 全天可运行，系统忙时可能变慢”，让步时“正为其他应用让出资源”，权限不足示例“CPU nice 19 已设置；磁盘优先级不可用，改用 16 MiB/s 软目标”。未启用时窗不显示倒计时；运行卡片显示阶段、双进度、速度、ETA、等待原因及暂停/取消；下方队列、历史、备份页签，批次可展开逐片查看校验摘要、失败原因、重试、恢复和复核清理。按 §5.2 显示已删除/已保留/待复核、逻辑字节与删除时间；已删除项隐藏恢复和清理，删除失败保留告警。危险动作分别二次确认。刷新/重新登录能恢复同批视图。`refresh_pending` 明示“文件已替换，标记更新中”，成功/恢复后 React Query invalidate 兼容性列表、`?film_id=` 全部别名、影片详情和库卡片，避免重新触发转换。
- 沿用 `features/compatibility/compatibility.css` 与 Lumen `--surface/--ink/--muted/--warn*/--danger*/--accent`，浅深、320/390 单栏、1440 表格，长文本换行，无横向溢出。进度条有文字及 aria 属性，阶段变化才播报，弹窗键盘焦点可回退，风险/失败不用颜色单独表达。管理员操作区设置仅给枚举/数字，注明软目标、实际能力与本次是否受限。

## 9. DeepSeek 实施顺序与放行清单

每项先在独立开发树写失败用例并复现，最小实现后跑对应命令、记录输出、单独提交。只用隔离临时根与合成数据，镜像测试禁生产挂载。以下命令为**后续验收**，本方案未运行。

- [ ] **A 工具链和真实夹具**：`Dockerfile.go`、§2 脚本/锁、`.github/workflows/docker-fnos.yml`、`tests/test_docker_image_contract.py`。新增 `scripts/next_go_repair_fixture.py` 生成两种 profile/rate 正常片；仅在合成副本中解析 box 层级，将目标视频 `stbl/ctts` type 等长改 `free`，不全局替换字节；处理合成器自带视频 edit，构造无剪辑组和单独拒绝组。先证 319 risk、解码倒退、两种准确 stts，再跑 §4 CLI。**任一组无法通过全片合同先停，不能靠放宽校验上线**。

```sh
# 两次用不同输出名；另一组替换为 main、30000/1001 和对应 timescale 30000
ffmpeg -nostdin -n -f lavfi -i testsrc2=size=640x360:rate=2997/100 -f lavfi -i sine=frequency=440:sample_rate=48000 -t 40 -c:v libx264 -profile:v high -pix_fmt yuv420p -bf 3 -g 60 -video_track_timescale 2997 -c:a aac -movflags +faststart good.mp4
python -m pytest -q tests/test_docker_image_contract.py
python -m compileall -q scripts/next_go_repair_fixture.py
for b in 0 1; do
  docker buildx build --load --platform linux/amd64 -f Dockerfile.go --build-arg JAVSP_WEB_BROWSER=$b -t javsp-repair:test-$b . || exit 1
  docker run --rm --network none --entrypoint sh javsp-repair:test-$b -ec 'mkvmerge --version | grep -F "v104.0"; ffmpeg -version; ffprobe -version; python --version; ldd "$(command -v mkvmerge)"' || exit 1
  docker image inspect javsp-repair:test-$b --format '{{.Size}}'
done
```

- [ ] **B 只读引擎**：新增 `go/internal/videorepair/{probe,timing,runner,verify}.go` 及同名 `_test.go`，`videocompat/detect.go` 提供 fd 入口。接口 `Probe(ctx,source)→Plan`、`Build(ctx,plan,work,progress)→Candidate`、`Verify(ctx,plan,candidate)→Checks`，不给 runner 目标目录写操作。Go 表驱动覆盖两种有理数、两小时累计舍入、VFR、损坏 box、无 B/仅 SPS、已有 ctts、HEVC、MOV、剪辑、偏移、AAC priming、多音轨、内封字幕、章节、外挂不动。故意改 1 个 NAL/音频包、删帧、重复 PTS、尾部漂移、产物过大，均不得通过。工具集成测试显式启用时缺工具必须失败，不能 skip。
- [ ] **C 文件事务与恢复**：新增 `videorepair/{files_linux,files_stub,commit,recover,store}.go` 和故障注入测试。`Commit` 只接受通过验证的内部对象。测目录逃逸、别名、链接竞态、路径换 inode、权限/ACL、占用、只读、EXDEV、空间预检/中途满、fsync、SQLite busy/损坏、每个意图前后 kill 与二次恢复。断言目标字节为原或已验输出、无缺口、备份可读且恢复哈希相同、不碰旁文件。Linux 真文件系统测 rename 和目录 fsync，Windows 只测禁用分支。
- [ ] **C2 325 删除门禁**：新增 `videorepair/{postcheck,cleanup}.go` 和对应测试，以 spy 断言每个检查失败、结果缺项、超时、缓存事务失败、策略撤销、未确认实播、身份变化、链接替换、恢复竞态时 unlink 调用为 0 且备份 SHA 不变。真实隔离目录成功路径只删指定备份一次，正式文件及旁文件完好、重启不再删；关闭策略保留可恢复。注入 EACCES、只读、意图落库失败、意图后/删除后/目录同步后/终态落库前 kill，分别验证保留、未知、补账及重复恢复幂等，后建同名文件绝不被删。模拟持 fd 和可用量不增时下一片重新预检。浏览器覆盖策略提示、未勾选无法提交、正式复验中、实播待确认、删除失败重试、删除后无恢复按钮和批次 partial。
- [ ] **D 管理器**：新增 `videorepair/{manager,limits_linux,progress,policy}.go`、`videocompat/service.go` 协调和 RefreshTarget、`wire/app.go` 生命周期。假时钟/进程测试窗口跨日、队列公平、重复提交、批消、暂停、越限、超时、重启、工具警告、扫描竞争、同 size/mtime 强刷、缓存提交失败。真实 Linux 测节流、退出无残留及 8 个中性样本按两组执行，故障不串片。单片先验收再开多选。
- [ ] **D2 326 低优先验收**：新增 `videorepair/{launcher_linux,limits_linux,policy}_test.go` 和隔离 Linux 集成用例。假 procfs/cgroup、时钟和 syscall 覆盖默认全天无上限、0/1 并发、PSI 滞回/缺失、持续忙仍给运行机会、只读/无委派/无控制器、EPERM、读回不符、软上限失效阻塞、跨夜窗口与手动暂停、让步中取消/重启、空间不足及临界区不冻结。浏览器验证降级文案和等待原因。执行 `(cd go && go test ./internal/videorepair -run 'Priority|Limits|Yield|Window|Restart' -count=1 -v)`，Linux 集成显式启用时要求实际启动工具。
- [ ] **D2 实测**：仅在测试机，用 `ps -L -p "$PID" -o pid,tid,ni,comm`、`ionice -p "$PID"` 或 helper 读回检查抽流、重建、解码、备份和恢复进程，核对 Web 未降级；用 `cat /proc/$PID/cgroup` 对应实际挂载下叶组 `cpu.weight/io.weight/cpu.stat/io.stat`，核对父组与兄弟组，不能只看容器根值。分别跑无委派普通容器与已委派测试组，同核 CPU、同测试盘前台负载做空闲→竞争→解除各 60 s，对比 normal 与 low 的前台吞吐/p95、修复进度和恢复速度；记录调度器、缓存影响、真实读写差分及 API 延迟。空闲可推进、竞争时主动让步、解除后自动提速、进度不回退；未观察到相对改善则标未验证并复查降级，不宣称硬保障。确认无遗留 STOP 进程、错误删除或跨片并发。
- [ ] **E API**：新增 `wire/videorepair.go`、`wire/videorepair_test.go`，改 §7 两路由表；`go/internal/httpsrv/web_test.go:324–325`、`wire/app_test.go:1735,1764–1765` 基线 239，按本设计 +6=245，保留全部真实 handler 断言。测匿名、operator、admin、跨站/缺 Origin、代理端口、过期预检、请求重放、版本冲突、非法路径/参数、日志脱敏、备份动作和 319/322 兼容。

```sh
(cd go && go test ./internal/videocompat ./internal/videorepair ./internal/wire ./internal/httpsrv -count=1)
(cd go && JAVSP_REPAIR_INTEGRATION=1 go test ./internal/videorepair -run Integration -count=1 -v)
(cd go && go test -race ./internal/videorepair ./internal/videocompat ./internal/wire -count=1 && go vet ./...)
(cd go && go test ./... && go build -o ../javsp-go .)
```

- [ ] **F UI 与回归**：新增 `frontend/src/video-repair.ts`、`pages/Repairs.tsx`、`features/repair/{RepairDialog,RepairCenter,RepairPolicy}.tsx`、`features/repair/repair.css`、`frontend/tests/video-repair.test.ts`、`tests/next_repair_browser.cjs`，修改 §8 入口。复用 `tests/next_compat_browser.cjs` 启动真实 Go 的方式，测试根为临时目录，启用独立修复 worker；真实浏览器覆盖确认/取消、重复点击、暂停恢复、刷新续看、失败重试、备份恢复与清理、成功后风险数更新、普通用户无请求、旧 API 降级。截图保存至新报告目录，浅深 1440/390/320，检查对比度 ≥4.5、无溢出；只截中性夹具。

```sh
(cd frontend && npm ci && npm test && npm run typecheck && npm run build)
JAVSP_GO_BIN="$PWD/javsp-go" PYTHON=python node tests/next_compat_browser.cjs
JAVSP_GO_BIN="$PWD/javsp-go" PYTHON=python NEXT_REPAIR_SCREENSHOTS=docs/reports/repair-ui node tests/next_repair_browser.cjs
(cd frontend && node tests/ui312.browser.mjs)
git diff --check
```

- [ ] **G 发布前评审，不部署**：更新 `README.md`、镜像依赖/许可、启停策略、空间算法、恢复手册、真实测试报告。CI 将短合成片与镜像 smoke 设为必过；长片、资源测量、断电/权限矩阵单列 Linux 验收，不能用浏览器 mock 代替。记录构建耗时、体积差、资源曲线、样例两组的帧/包计数、起尾误差、哈希相等布尔值、恢复耗时，不放真实媒体或日志。更新镜像前停止领取、等待临界区结束并备份任务 DB；降级前先处理未决意图，旧版本不识别新日志。生产切换、实际 NAS 验证另行授权。

## 10. 未验证项与业主决策

1. 本轮仅核对基线与架构。未下载构建 MKVToolNix、未复测 320/321、未检查真实 editlist/音频 priming、NAS 文件系统及 UID/ACL、扫描排除、cgroup/procfs 或飞牛刷新行为。上游锁、准确依赖、工具默认时基与全片阈值须在 A/B 证明，限速有效性和 I/O 干扰在 D 证明。若 File A–H 中有不满足安全门槛者，应报告具体拒绝原因，不能宣称 8 个都能修。
2. 325 已明确默认复验通过自动删除，不再征询保留天数。326 已明确默认全天低优先、单并发、无固定速率上限，不再要求选择低峰时段。启用前仍须两组各一份**独立副本**通过全片校验、恢复和飞牛实际直放后，才允许人工确认替换原件。未确认前功能默认关闭。
3. 无损失败只给原因和重试/人工处理，不自动转码、不建议重下同版。若以后另立有损功能，必须分离按钮、质量/耗时告知、单独授权和验收，不能作为本流程失败分支。本文没有对生产做任何变更。
