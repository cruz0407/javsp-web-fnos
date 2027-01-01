# 335 · 修复引擎支持真实高风险文件（非零视频 editlist、40040/40041 近恒帧率）

> 基线 `main` `882ec2f1`（已 `git fetch` 核对；含 324/327/329/331/332/333）。独立 worktree；改动仅限 `go/internal/videorepair`（timing/probe/build/verify + 测试）与两个夹具脚本，另新增本报告。本地 commit，**未 push、未部署、未触碰生产原视频/原文件**；真实媒体库文件不在本机/本 worktree 可读范围内，全部证据为合成真实结构夹具（不输出番号/文件名，真实数据仅用大小/组代称描述）。
>
> 功能开关、策略、全片验证强度、payload/audio 哈希、备份/删除门禁（325）、低优先级调度（326）、硬解（VAAPI）、Linux 权限/文件事务均未改动。

## 1. 根因

用户反馈的修复确认框 6 个高风险文件全部被跳过，可修复 0：

1. **High 组 4 个**（大小 7900963506 / 5927457417 / 6360581447 / 7634426574，均已入库）被 `validateVideoEdit` 的 `if entry.MediaTime != 0 → EDIT_UNSAFE "视频编辑起点非零"` 直接拒绝。
   该组结构合法：视频 `mdhd` timescale **11988**、`stts` 1 条（`Σcount=N`，delta 始终 **400** → 精确 **2997/100**）、`elst` 单段 `rate=65536(1.0)`、`media_time=800`（**= 2 帧 × 400**，精确帧边界）、`segment_duration`（movie timescale 1000）。旧代码把“任何非零 media_time”一律当不安全，没有区分“合法单段、1 倍率、帧边界整帧跳过”与“多段/变速/越界/非帧边界”。
2. **Main 组 2 个**（大小 5399023895 / 6132540343，均已入库；同模式 6841577302 未入库）先被 `rateUniqueness` 拒绝为 `RATE_UNCERTAIN "无法用整数样本表唯一确定帧率（VFR 或时间跳变）"`。
   该组结构合法：视频 `mdhd` timescale **1200000**，`stts` 仅两种相邻 delta **40040 / 40041**（约 60%/40%），样本数 215828 / 244768 / 272433，总 ticks 8641839451 / 9800608627 / 10908326293，平均帧长 **40040.4 ticks = 33.367 ms → 29.96973057 fps**（等于 1 ms 时间轴 33.367 ms 帧间隔被 1.2 MHz 时基量化后的结果；`round(N×40040.4)` 与三个真实总 ticks 完全相等）；`elst` 单段 `rate=1`、`media_time=40039`（≈1 帧）、`segment_duration` 7201499 / 8167140 / 9090238 ms = 展示时长（(N-1)×33.367 ms 截断）。
   旧代码只允许白名单分子/分母，且 `analyzeVideoStts` 对白名单候选按“每前缀 ≤1 tick”校验：2997/100 在 1.2 MHz 下均值 40040.04 ticks，真实表 40040.4 ticks 从第 3 帧起累计误差就超过 1 tick，30000/1001（40040.0）更不匹配，于是两类白名单候选都失败 → `RATE_UNCERTAIN`。

## 2. 数据证据（真实文件只读解析，任务提供）与合成复现

| 组 | 视频 timescale | `stts` | 均值/精确帧率 | `elst`（movie ts 1000） | 展示帧数 | 合成夹具 |
| --- | --- | --- | --- | --- | --- | --- |
| High（4 个已入库） | 11988 | 1 条，delta 400 | 2997/100 精确 | 单段 `media_time=800`（2 帧精确）、`rate=1` | N-2 | `skip2-broken-high.mp4`（240 帧，skip 2，`media_time=800`，`segment_duration=7941`） |
| Main（2 个已入库） | 1200000 | 多条目，delta 仅 40040/40041 | 精确有理数 `N×1200000/ticks`：215828 → `258993600000/8641839451`；244768 → `293721600000/9800608627`；272433 → `326919600000/10908326293`（均 = 29.9697305727 fps，相对 2997/100 偏差 8.99e-6） | 单段 `media_time=40039`（帧 1 = 40040 或 40041，差 1–2 ticks）、`rate=1`、`segment_duration` = 展示时长 | N-1 | `nearcfr-broken-main.mp4`（240 帧，demo 率 1000000/33367 → `stts` delta 40040/40041，最大累计偏差 0.6 tick，`media_time=40039`，`segment_duration=7974`） |

两类夹具均由真实 ffmpeg 生成（H.264 High/Main、B 帧、AAC-LC、`+faststart`）后在 ISO-BMFF box 级改写（`ctts` 等长改名 `free`，`elst` 字段就地改写，不改编码载荷），并用 `ffprobe` 校验：默认视图解码帧数 = 展示帧数（N-2 / N-1）、`-ignore_editlist 1` 帧数 = N、存在 PTS 倒退（直放风险）。

## 3. 实现

### 3.1 帧率判定（`timing.go` / `probe.go`）

- **近恒帧率精确有理帧率** `derivedNearConstantRate`：
  - 要求 `stts` 所有 count>0 条目 delta>0，仅取**相邻两个整数值**（`max-min ≤ 1`）；delta 跨度更大（VFR）、缺帧/跳变（某 delta 变成 2 倍）、或多条目长程累积偏离 → `RATE_UNCERTAIN`（“样本时长存在跳变（VFR 或时间跳变）”/“累计时间戳误差超出 1 tick”）。
  - 精确帧率 = `帧数 × timescale / Σticks` 约分（如 272433×1200000/10908326293）；再复用 `analyzeVideoStts` 校验“每个 delta ∈ {⌊mean⌋, ⌈mean⌉} 且每前缀相对精确均值 ≤ 1 tick”，保证无异常累积。
  - **支持域门禁**：精确帧率必须落在白名单帧率 `{2997/100, 30000/1001}` 的 **0.005%（1/20000）** 相对范围内。依据：Main 类（1 ms 量化 33.367 ms 帧间隔）相对 2997/100 偏差 8.99e-6，5.5 倍余量；25 fps（-16.6%）、30 fps、以及非标准 timescale `2998/delta 100=29.98`（偏差 3.3e-4，超门禁 6.6 倍）仍被拒。不放开任意帧率。
  - 与 ffprobe `avg_frame_rate` 交叉校验：可解析时必须与精确帧率相对误差 ≤1/20000（实测 ffprobe 对两类夹具分别报告 `2997/100` 与 `1000000/33367`，即同一精确有理数），冲突 → `RATE_UNCERTAIN "帧率证据冲突"`。候选显示 PTS/帧数/时长由后续全片校验与源展示对齐（§3.4）。
- **大分子/分母与防溢出**：
  - `Rate` 可携带大整数（真实需要 12 位分子 326919600000 / 11 位分母 10908326293）；`maxRateComponent=1e12`、`maxRateTimescale=1e7`、`T*Den ≤ MaxInt64/8` 是硬门禁（超限报 `RATE_UNCERTAIN`/`PTS_INVALID`，绝不回绕）。
  - `analyzeVideoStts`、`displayTimeline`、`scanVideoFramesOnce` 全部改写为 `(q, rem)` 余数形式（`T*Den/Num = q + rem/Num`，`q,rem` 用 `big.Int` 算一次）：漂移 `d_{k+1}=d_k+delta*Num-T*Den`、参考 `m*Num - j*rem`，所有乘积都在 int64 安全范围（真实 Main：`T*Den=1.3e16`、`m ≤ 4e6`、`j*rem ≤ 1e17`）。旧写法 `k*T*Den` 在 272433 帧时会溢出（~3.5e21）。
  - `parsePositiveInt` 上限 12 → 18 位并做溢出检查（旧上限恰好会拒绝更长的精确分数/avg 串）。
- **`mkvmerge --default-duration` 精确有理数**：取证 MKVToolNix 104.0 官方源码（`mkvtoolnix-104.0.tar.xz`，sha256 与 `scripts/mkvtoolnix.lock` 一致）：`src/common/strings/parsing.cpp: parse_duration_number_with_unit` 用正则 `^(-?\d+)/(-?\d+)(p)?$` 解析分子/分母到 int64，再转 `boost::multiprecision::gmp_rational`（GMP 任意精度有理数）计算 `1e9/r`，无 int64 溢出风险。**实测 Windows mkvmerge v104.0**（官方 zip，sha256 `74fc4c80…7d78` 与上游 `.sha256` 一致）：`0:326919600000/10908326293p`、`0:258993600000/8641839451p`、`0:293721600000/9800608627p`、`0:302400000/10090181p` 全部 exit 0，`default_duration` 分别为 33366999 / 33366999 / 33366999 / 33367000 ns（精确值 33367000 ns；1 ns/帧截断在 272433 帧上累计 0.27 ms，远小于 MKV 1 ms 时间栅格与 2 ms 容差）。`2997/100`、`30000/1001` 行为不变。

### 3.2 视频 `elst` 校验（源侧）

`validateVideoEdit` 由“仅 identity”改为“合法单段起点”：

- 允许无 `elst`（skip=0）或**单段** `elst`：`rate == 0x00010000 (1.0)`、`media_time >= 0`、`segment_duration > 0`；多段/空剪辑、`rate != 1`、负起点、`segment_duration <= 0` → `EDIT_UNSAFE`。
- `media_time > 0`：按 `stts` 解码序时间轴（源无 `ctts`，媒体时间 = 样本起点）求“首个起点 ≥ `media_time` 的样本” → `SkipFrames=k`、`SkipTicks=该帧起点`（展示首帧媒体时间）。要求 `1 ≤ k < N`、`media_time` 落在 `SkipTicks` 之前 **≤ 2 ticks**（帧边界容差）：High `800=2×400`（差 0）；Main `40039` 对帧 1（40040/40041，精确均值 40040.4）差 1–2 ticks。`media_time` 超末帧起点、非帧边界（如 2.5 帧）、跳满全部帧 → `EDIT_UNSAFE`。
- `segment_duration`（movie ticks）必须匹配 **全长**（ffmpeg 约定：`N` 帧）或 **展示时长**（`(N-k)` 帧，真实 1.2 MHz 文件采用的约定），媒体/影片时间换算后容差 **2 movie ticks**（muxer 毫秒取整可上下偏 1 ms）。两者都不符 → `EDIT_UNSAFE "视频编辑时长与可用展示时长不一致"`。
- 音频 `elst`/priming 校验（`validateAudioEdit`）完全保留；候选音频经原逻辑逐包哈希、priming/tail/有效采样数一致。

### 3.3 重建对齐（`build.go`）

- 帧率门禁改为 `rateSupported` + `plan.RateDerived == !rateInWhitelist(plan.Rate)`；`mkvmerge` 仍接收 `0:<num>/<den>p`（源自 `plan.Rate` 的数值，不接受客户端字符串）。
- 视频前导帧**不剔除**：显示序前 2 帧包含首个 GOP 的参考帧（IDR/B），在解码序上剔除会破坏参考链，因此采用**保留等价合法 `elst`** 的方案：三步重建（抽裸流 → mkvmerge 以精确有理帧率重建显示序时间戳 → 以原音频回封）后，对 `candidate.part` 做**就地**编辑表改写（`applyCandidateVideoEditSkip`）：
  - 解析候选 `stts+ctts` 展开所有样本显示时间并排序，`media_time` 置为第 `k` 个显示帧的显示时间（H.264 显示序第 `k` 帧在展示时刻 0），`segment_duration` 置为 `max(显示时间+帧时长) - media_time` 的 movie ticks 舍入值；
  - `elst` 盒长度不变 → 只改写 8 字节（v0）或 16 字节（v1），**不移动任何 `stco` 偏移**、不重写编码载荷；写后 `Sync` 并通过 box 解析器复读确认；跨 32 位 v0 字段溢出/缺 `elst`/多段等一律失败关闭。
- 保留全部 N 个视频样本 → 逐 AU 摘要（解码序）与源一一对应；音频数据/priming/尾裁剪不变；外挂字幕、海报、NFO 不读取不改写；中途产物 `raw.h264`/`rebuilt.mkv` 仍在成功后删除。

### 3.4 全片校验（`verify.go`）

- 计划侧：`RateDerived` 与精确帧率在 `Verify` 中**从源 box 重新推导核对**（`derivedNearConstantRate` 必须得到同一有理数；否则 `RATE_UNCERTAIN`），并重新执行 `validateVideoEdit` 核对 `SkipFrames`（否则 `EDIT_UNSAFE`）——持久化计划无法放宽任何类别。
- 展示范围：
  - `presentationFrames = plan.FrameCount - EditSkipFrames`；源与候选**默认视图全片解码帧数都必须等于 presentationFrames**（缺/多帧、跳过帧数多 1 少 1 均 `DECODE_ERROR`/`PTS_INVALID`）；AU 摘要计数仍必须等于 `plan.FrameCount`（全部编码帧都在）。
  - `displayTimeline(candVideo, rate, skip)`：排序后的显示时间（`dts+ctts-media_time`）必须满足 `|pts[i] - (i-skip)×mean| ≤ 2ms+1tick`，且**落在编辑起点之前的显示时间个数必须恰为 skip**；`media_time` 偏到相邻帧、缺 `elst`、段不符 → `PTS_INVALID`。旧有 2ms+1 tick 阈值不变（依据：MKV 1 ms 时间栅格实测最大偏差 0.5 ms + 1 tick）。
  - 全片解码逐帧 PTS 偏差检查（`|pts_i - first - i×mean|`）改为余数形式，对派生大分数不溢出。
- 同步：视频展示起点/终点相对计划（起点 0、终点 `presentationFrames/fps`）≤ 1 帧；音频有效起止相对源 ≤ 1 ms+1 tick；音画相对偏移（候选 vs 源展示）≤ 1 帧（不变）。绝对终点界：`max(80 ms, (skip+1)×帧长 + 1 AAC 包)`，依据是源自身合法 edit 本来就会让视频展示比音频早 k 帧结束（High 2 帧 = 66.7 ms、Main 1 帧 = 33.4 ms），这只避免拒绝合法源；候选若多/少一帧仍被帧数与展示时间线严格拒绝。容器时长/大小/结构阈值不变。
- 新增持久化字段（`plan.rate_derived`、`plan.edit_skip_frames`、`plan.edit_skip_ticks`、`checks.edit_skip_frames`、`checks.presentation_frames`，均 `omitempty`）；`CurrentCheckVersion` 保持 1（旧证据仅覆盖 skip=0 且阈值未变，不再变化；避免影响既有 325 门禁对历史提交的记录比对）。

### 3.5 容差一览

| 项 | 值 | 依据 |
| --- | --- | --- |
| `stts` 相邻 delta | `max-min ≤ 1` tick | 真实 Main 仅 40040/40041；缺帧/跳变/VFR 直接拒绝 |
| `stts` 累计偏差 | ≤ 1 tick（每前缀） | 真实总 ticks = `round(N×40040.4)`，与累计取整 muxer 一致；合成夹具实测 0.6 tick |
| 精确帧率域 | 白名单 ±0.005%（1/20000） | Main 实测 8.99e-6（5.5× 余量）；29.98 类 3.3e-4 仍拒 |
| 编辑起点帧边界 | `boundary - media_time ∈ [0, 2]` ticks | High 差 0；Main 差 1–2（均值 40040.4 vs 40039 = 1.4 tick） |
| `elst` 段时长 | 全长或展示时长 ±2 movie ticks | ffmpeg 写全长、真实 Main 写展示时长；毫秒取整 ±1 ms |
| 候选显示时间线 | 2 ms + 1 tick，且负显示时间个数 = skip | 原阈值（MKV 毫秒量化 0.5 ms）；skip 计数严格 |
| 音画相对偏移 | ≤ 1 帧（候选 vs 源展示） | 原阈值 |
| 音画绝对终点界 | `max(80 ms, (skip+1)×帧长 + 1 AAC 包)` | 源 edit 合法提前量 + 1 帧 + 1 AAC 包 |
| `mkvmerge` 精确帧率 | 分子/分母 ≤ 1e12、T·Den ≤ MaxInt64/8 | GMP 有理数解析；实测 33366999–33367000 ns |

## 4. 测试与证据

新增/修改测试：

- `go/internal/videorepair/editlist_test.go`（纯单测，无外部工具）：
  - `TestDerivedNearConstantRateRealMainShapes`：用**三个真实样本数/总 ticks**（215828/244768/272433）按累计取整生成 `stts`，验证派生精确有理数分别为 `258993600000/8641839451`、`293721600000/9800608627`、`326919600000/10908326293`，`rateUniqueness` 在 avg 一致时接受、avg=25/1 冲突时拒绝，且相对 2997/100 在域内而 25 fps 在域外。
  - `TestDerivedNearConstantRateRejectsVFRJumpAndDrift`：delta 跨度 >1、缺帧（delta 翻倍）、长程累积 >1 tick、25 fps、30 fps 全部 `RATE_UNCERTAIN` 且原因明确。
  - `TestDisplayTimelineWithEditSkipAndLargeDerivedRate` / `...NoSkipLegacyStillPasses`：用真实大分数（timescale 16000，5000 帧，ms 量化 533/534 ticks）验证旧写法会溢出的场景下 `skip=2` 通过（首展示帧=0、末帧 = sorted[N-1]-sorted[2]），skip=1/3、media_time 偏移、缺 `elst` 均 `PTS_INVALID`。
  - `TestValidateCandidateVideoEdit`：展示/全长段通过；段不符、rate≠1、缺 `elst`+skip、多段拒绝。
  - `TestApplyCandidateVideoEditSkipPatchesElstInPlace`：合成 MP4（含 `mvhd/mdhd/stsd+avcC/stts/ctts/stsc/stsz/stco/elst`，分别覆盖 `elst` v0 与 v1），验证就地改写后**文件大小不变、改动字节数 1–16、其余字节完全一致**，`media_time == sorted[skip]`、`segment_duration == 展示时长`，再由 `displayTimeline` 复验。
  - `TestApplyCandidateVideoEditSkipRequiresEditListAndSkip`：skip=0 为 no-op，skip ≥ 帧数 `PTS_INVALID`。
  - `timing_test.go`：`TestVideoEditValidation` 重写覆盖 High 精确 2 帧、Main 40039≈1 帧、非帧边界 200、负起点、rate≠1、过短/两者都不符的段、起点越界、多段、空剪辑；`displayTimeline` 调用补 skip 参数。
- `go/internal/videorepair/editlist_integration_test.go`（真实工具，`JAVSP_REPAIR_INTEGRATION=1` + `JAVSP_REPAIR_EDITLIST_FIXTURE_DIR`；缺工具/夹具即失败）：
  - `TestIntegrationEditlistSkipAndNearCFRProbeBuildVerify`：两组夹具 Probe→Build→Verify 全通过；断言 `Rate`/`RateDerived`（Main=true，High=false）/`EditSkipFrames`（2 / 1）/`EditSkipTicks`（800 / 40041）/`FrameCount`（240）/`VideoPlannedEndSec = (N-k)/fps`；`Verify` 断言 `Passed/StructureOK/VideoPayloadOK/AudioPayloadOK/AVDriftOK/CandidateHasCtts/CandidateHasB/SourceHasB`、`SourceFrames == CandidateFrames == presentation_frames`（238 / 239）、`SourceAUs == CandidateAUs == 240`、源有 PTS 倒退（直放风险存在）、候选倒退/重复 0、候选逐样本 `elst` 单段 rate=1 且 `displayTimeline` 首展示帧为 0。
  - `TestIntegrationEditlistFramesMissingOrExtraIsRejected`：把候选 `elst` 改成“少跳 1 帧”（视频比源展示晚 1 帧 = 33.4 ms）→ `PTS_INVALID`；改 `segment_duration=1234` → `PTS_INVALID`。
  - `TestIntegrationEditlistRejects`：6 个拒绝夹具（真实 VFR 抽帧、25 fps、`elst` rate≠1、负 `media_time`、段不符、起点越界/非帧边界）Probe 分别返回 `RATE_UNCERTAIN`/`EDIT_UNSAFE` 且 detail 非空。
- 夹具脚本：
  - 新增 `scripts/next_go_repair_editlist_fixture.py`：生成上述两组合法夹具 + 6 个拒绝夹具 + `manifest.json`（含实际帧数、skip、边界 ticks、精确有理帧率、stts 抖动），自查 `stts` 漂移 ≤1 tick、`ffprobe` 默认视图帧数 = 展示帧数、`-ignore_editlist 1` 帧数 = N。
  - `scripts/next_go_repair_fixture.py`（324）`make_edit_reject` 由 `media_time = 2*delta` 改为 `2.5*delta`（**非帧边界**）：精确 2 帧起点现在属于 335 的合法 edit-skip 类，`TestIntegrationProbeRejectsEditedAndNonRiskFixtures` 的 `EDIT_UNSAFE` 夹具改为 2.5 帧，语义（拒绝非法编辑）不变；`docs/reports/324…` 保留历史记录。

执行命令与结果（本机 Windows 11，Go 1.22.12，ffmpeg/ffprobe 8.1.2，mkvmerge v104.0 官方 zip sha256 已核对）：

| 命令 | 结果 |
| --- | --- |
| `python scripts/next_go_repair_editlist_fixture.py <out> --seconds 8` | 生成 high-skip2（240 帧，N-2=238，`stts` Δ=400，drift 0.0）、main-nearcfr（240 帧，N-1=239，Δ=40040/40041，drift 0.6 tick，精确帧率 `1000000/33367`，skip=1、边界 40041）+ 6 拒绝夹具 |
| `python scripts/next_go_repair_fixture.py <out324> --seconds 6` | 两组 324 夹具（high-2997 / main-30000，180 帧，broken_regressions=78） |
| 直接对 mkvmerge v104.0 传精确有理数（真实三文件分子/分母 + 合成 + 两类白名单） | 全部 exit 0；`default_duration` 33366999 / 33366999 / 33366999 / 33367000 / 33366700 / 33366666 ns |
| `JAVSP_REPAIR_INTEGRATION=1 JAVSP_REPAIR_EDITLIST_FIXTURE_DIR=… JAVSP_REPAIR_FIXTURE_DIR=… JAVSP_FFMPEG=… JAVSP_FFPROBE=… JAVSP_MKVMERGE=… go test ./internal/videorepair -run TestIntegrationEditlist -v -count=1` | PASS（两组合法夹具 Probe→Build→Verify 全过，1.78s；跳帧不匹配/段不符拒绝 0.70s；6 拒绝夹具 0.59s） |
| `… go test ./internal/videorepair ./internal/videocompat -count=1`（同一环境变量） | PASS（35.5s / 0.7s；含 324 原有真实工具集成测试、篡改拒绝、hw 回退、管理器/队列/恢复/325 门禁） |
| `… go test ./... -count=1`（同一环境变量） | 全部 PASS（含 wire 30–50s、videorepair 39.7s） |
| `go vet ./...` | PASS |
| `GOOS=linux GOARCH=amd64 go test -c ./internal/videorepair` / `GOOS=linux GOARCH=amd64 go build .` | 编译通过（Linux 真机测试仍需 CI/测试机执行） |
| `python -m compileall -q scripts/next_go_repair_editlist_fixture.py scripts/next_go_repair_fixture.py` / `git diff --check` | PASS |
| `python -m pytest -q tests/test_docker_image_contract.py` | 29 passed, 146 subtests passed |
| `go test ./internal/videorepair -count=1`（不带集成环境变量，纯单测） | PASS（0.83s） |

说明：既有 `TestManagerAutoDeleteSuccess` 存在测试级时序竞争（`finishJob("success")` 写入状态后，worker 才在 `releaseWork` 删除私有工作目录），在 Windows 上约 1/4 概率瞬时失败；本次仅把该测试的目录断言改为最多 3 秒轮询（不改任何生产代码/门禁），改后 `-run TestManager` 连跑 4 次与整套 `./...` 均通过。

## 5. 限制与未验证项

1. **未实测真实 6 个文件**：真实媒体库（SMB/飞牛）在本 worktree 不可访问，无法只读 Probe/Build/Verify 真实副本；全部结论来自按真实结构复现的合成夹具（真实字段值：11988/400/800、1200000/40040-40041/40039、真实样本数与总 ticks）。首次上线前应在测试副本上只读跑一次 Probe，再小批量 Build/Verify。
2. **真实 `stts` 排列假设**：接受条件是“delta 仅相邻两值 + 每前缀相对精确均值 ≤1 tick”。三个真实总 ticks 恰好等于 `round(N×40040.4)`，与累计取整的 muxer 行为一致（合成/ffmpeg 输出实测 0.6 tick）；若真实文件把 40041 集中成长段导致累计偏离 >1 tick，Probe 会以 `RATE_UNCERTAIN "累计时间戳误差超出 1 tick"` 失败关闭（不会误修），需拿到真实文件后再确认。
3. **真实 High 组 `segment_duration` 约定未知**（任务数据未给出数值）：已同时接受“全长（ffmpeg 约定）”与“展示时长（Main 组约定）”±2 movie ticks；若真实值两者都不符，会以 `EDIT_UNSAFE` 失败关闭。
4. **候选 `elst` 就地改写依赖 ffmpeg 写出视频 `elst`**（B 帧视频实测有；v0/v1 均支持）。若某版本 ffmpeg 不写 `elst`，Build 会以 `PTS_INVALID` 失败关闭（不会产出错误候选）。未覆盖把 `elst` 从无到有插入 moov（会移动 `stco`，风险更高，故意不做）。
5. **音画对齐语义**：按任务要求“候选展示从源 edit 起点开始”，即候选展示视频与原文件 `elst` 定义的展示一致（High 跳过 2 帧、Main 跳过 1 帧，音频 priming 不变）；这保持了源自身的展示/音画关系，但不等价于“恢复被删 `ctts` 之前原始 muxer 意图”。真实文件的实际听感/播放器行为需在飞牛实测（324 报告未验证项 3 仍成立）。
6. **未运行**：Docker 镜像构建/`repair_runtime_probe.sh`（容器 ffmpeg 7.1.6 无 libx264，夹具脚本需 libx264 的开发机/CI 生成）；Linux 真文件系统/PSI/权限/删除门禁真实执行（本机 Windows）；`go test -race`（本机无 C 编译器）。均沿用 324 的 CI/部署端验证项。
7. 未改动任何阈值以外的功能/门禁：payload/audio 哈希、逐 AU 摘要、源 319 复检、备份/删除/恢复、低优先与硬解均保持原样并随套件回归通过。

## 6. 交付确认

- 本地 commit（见最终消息 SHA）；**未 push、未部署、未改生产服务/配置、未触碰或复制生产原视频**；真实文件名/番号/路径未出现在代码、测试或本报告中。
- 变更文件：`go/internal/videorepair/{timing,probe,build,verify}.go`、`go/internal/videorepair/{timing_test,integration_test,manager_test}.go`、新增 `go/internal/videorepair/{editlist_test,editlist_integration_test}.go`、`scripts/next_go_repair_fixture.py`、新增 `scripts/next_go_repair_editlist_fixture.py`、新增 `docs/reports/335-editlist-nearcfr.md`。
