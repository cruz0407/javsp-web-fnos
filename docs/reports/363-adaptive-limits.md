# 363 · 按源文件大小自适应的 MP4 上限（27GiB 兼容 + 内存/DoS 边界）

> 基线：`main` `499ff0c2`（已 `git fetch origin main` 核对，开工时无更新；含 361 stts cap）。独立 worktree `cruz0407/avcc-limits`。本提交只改 `go/internal/videorepair`（`timing.go` / `probe.go` / `verify.go` / `build.go` / `pipeline.go` / `manager.go` 及测试）并新增本报告；未 push、未部署、未接触生产、NAS、真实原片或运行中任务。

## 1. 用户诉求与旧上限矛盾审计

用户反馈：

1. “stts不能根据原文件大小，给个合理的偏差判断吗，我要是弄个27g的（影片），不是又报错了吗，什么脑残设计”
2. “现在又报错了”

27GiB 源在旧代码里会被多重固定阈值拦住：

| 位置/常量（旧值） | 用途 | 问题/分类 |
| --- | --- | --- |
| `timing.go: mp4MaxSourceSize = 64 GiB`、`probe.go:391` | Probe 支持上限 | 业务阈值；64GiB 本身能放 27GiB，但见下一行 |
| `pipeline.go:399: plan.SizeBytes > mp4MaxSourceSize/4`（**16GiB**） | 执行前“源文件过大”硬拒（`TOO_LARGE`） | **与 Probe 矛盾**；27GiB 必被拒，是用户愤怒点 |
| `timing.go: mp4MaxSamples = 4,000,000` | `stts` 总样本、`stsz`/`ctts` 样本、时间线展开、样本循环 | 4.19GiB 以上就可能触顶；27GiB 高帧数/长时长可能被拒（业务阈值） |
| `timing.go: mp4MaxSttsEntries = mp4MaxSamples` | `stts` 条目数 | 29.97 系列每帧一条时 4M 对应约 37h@30fps；27GiB 长片可能不足（业务阈值） |
| `timing.go: mp4MaxMoovBytes = 128 MiB` | `moov` 载荷上限（Probe/Verify/Build 解析） | 对 27GiB 长片/多表可能偏小（业务阈值与内存安全混合） |
| `timing.go: mp4MaxStsc = 1,000,000`、`mp4MaxChunks = 1,000,000` | `stsc`/`stco`/`co64` 条目 | 332 放宽后的业务阈值；27GiB 长片一帧一块可能超 1M |
| `timing.go: mp4MaxBoxCount = 200,000` | 顶层/子盒数量循环保护 | **结构安全上限**（不是样本表条目，保留） |
| `probe.go:640: containerDur > 6*3600` | 视频时长上限 6h | 业务阈值；27GiB 低码率 10h+ 会被误拒（`TOO_LARGE`） |
| `verify.go:430: maxSize > 64<<20` | 单个视频样本扫描缓冲上限 | **硬内存安全上限**（单 AU 64MiB 足够 H.264；保留） |
| `pipeline.go repairBudgetBytes` / `manager.go Preview` | 空间预算 `ceil(4.2*S)+max(5GiB,reserve)` | 27GiB → 约 118.4GiB；154GiB 可用时应通过，空间不足应是 `LOW_SPACE` 暂停 |
| 相邻包 `videocompat/detect.go: maxMoovBytes = 128 MiB` | Probe/Verify 319 检测器读 moov | 未在本任务范围（`go/internal/videorepair`）修改；见“边界” |

## 2. 自适应公式与实现

核心在 `timing.go: mp4LimitsForSourceSize(size)`，所有位置统一使用同一推导：

```text
mp4MaxSourceSize  = 256 GiB          // 统一绝对支持上限（Probe/执行/解析）
mp4MinBytesPerSample = 4096
mp4MaxHardSamples = 256 GiB / 4096 = 67,108,864 (64 Mi samples)

rawSamples  = size / 4096
maxSamples  = clamp(rawSamples, 4,000,000, 64,000,000)
maxSttsEntries = maxSamples
maxStsc     = clamp(rawSamples, 1,000,000, 64,000,000)
maxChunks   = clamp(rawSamples, 1,000,000, 64,000,000)
maxMoovBytes = clamp(size / 32, 128 MiB, 512 MiB)
maxDurationSec = clamp(maxSamples * 1001 / 30000, 6h, 7天=604800s)  // 按最慢支持帧率 2997/100 的帧预算
```

设计依据：

- **样本数/条目**：合法流每个样本至少有容器开销/编码字节，按 4096 字节/样本下限推导是合理偏差，避免按“1 字节/样本”把上限放大到 27B 级别；同时保留 4M 基础安全值（小文件行为不变）和 64Mi 硬上限（与 256GiB 支持上限一致）。
- **moov**：按 `size/32` 增长（27GiB/32 ≈ 864MiB，封顶 512MiB；16GiB/32 = 512MiB；小文件保底 128MiB），既能容纳长片大表，又避免无界读取；所有表解析仍**先校验声明条目数与真实 box payload 长度**再 `make()`，受 moov 上限与表上限双重约束。
- **时长**：取 `max(6h, 样本预算/29.97fps)`，27GiB 预算 → 65.6h（10h+ 合法通过），硬上限 7 天；同时检查容器时长与 `stts` 时长，拒绝 NaN/Inf/负数等畸形时长。
- **stsc/chunks**：与样本预算同源（rawSamples/4096，保底 1M），避免长片一帧一块再次撞 1M。
- **绝对值保留**：`mp4MaxBoxCount = 200,000`（盒数量循环）、单样本 64MiB（AU 扫描缓冲）保留为硬结构安全上限；所有乘法/长度检查使用 `int64`，`stts` ticks/count 溢出检查保留。

## 3. 各路径统一行为

- **Probe**（`probe.go`）：`sourceSizeSupported(src.Size)` 使用与执行相同的 256GiB 上限；`parseContainerFileFromReaderWithLimits` 与 `parseTracksWithLimits` 使用 `mp4LimitsForSourceSize(src.Size)`；时长校验改为 `durationLimitExceeded(containerDur, plan.DurationSec, limits)`。
- **执行/取消 16GiB 截断**（`pipeline.go`）：删除 `plan.SizeBytes > mp4MaxSourceSize/4`；先跑统一的 `sourceSizeSupported(plan.SizeBytes)`（超限 `TOO_LARGE skipped`），再跑原空间预算检查（不足 `LOW_SPACE` 并暂停批次）。27GiB 通过大小门禁，空间不足仍正确 `LOW_SPACE`。`manager.go` 的预览预算复用 `repairBudgetBytes`，公式不再重复漂移。
- **候选解析**（`build.go applyCandidateVideoEditSkip`、`verify.go QuickCheck/Verify`）：统一使用 `mp4LimitsForSourceSize(plan.SizeBytes)`（plan 缺失时回退候选/源大小），候选与源使用同一组 limits；候选大小偏差检查仍保留 3%+1MiB。
- **解析器**（`timing.go`）：`parseSttsWithLimits` / `parseCttsWithLimits` / `parseStszWithLimits` / `parseStscWithLimits` / `parseChunksWithLimits` 接受 limits；保留无参数包装（测试/独立调用按基础 limits）；`parseCtts` 新增 payload 长度 int64 校验与条目数上限（原来只查整数长度与总样本）；`trackBox.maxSamples` 带入 `analyzeVideoStts`/`firstDisplayTimeAtOrAfter`/`candidateDisplayTimes`/`displayTimeline`，避免旧 4M 在这些后续循环再次拦截。

## 4. 数值示例（纯函数计算，无 27GB 实文件）

| 源大小 | rawSamples(=maxStsc/chunks) | maxSamples/stts | moov 上限（size/32 → clamp） | maxDuration |
| --- | --- | --- | --- | --- |
| 小文件（≤1GiB 足够触发 floor） | 0~262k → 1,000,000 | 4,000,000 | 保底 128 MiB | 37h（floor 4M 帧预算） |
| 16GiB | 4,194,304 | 4,194,304（旧 4M） | 512 MiB | 38.9h |
| **27GiB** | **7,077,888** | **7,077,888** | **512 MiB** | **236,165s ≈ 65.6h** |
| 64GiB | 16,777,216 | 16,777,216 | 512 MiB | 559,799s ≈ 155.5h |
| 256GiB（支持上限） | 67,108,864 | 67,108,864 | 512 MiB | 封顶 604,800s（7 天） |

27GiB 预算：`ceil(4.2 * 28,991,029,248) + 5 GiB = 127,131,031,962 B ≈ 118.4 GiB`；154GiB 可用时通过，100GiB 时因预算不足命中 `LOW_SPACE`（不是 `TOO_LARGE`）。旧执行检查 `27GiB > 64GiB/4 (16GiB)` 会直接 `TOO_LARGE`，本提交已删除。

## 5. 内存与 DoS 边界

- **先长度后分配**：`stts`/`ctts`/`stsc`/`stco`/`co64`/`stsz` 均先用 `int64(len(payload)-header)/entrySize` 校验声明条目，再检查自适应 limits，再 `make()`；畸形巨大 count 不会驱动与 box 内容无关的分配。
- **moov 有界**：最大 512MiB（读取缓冲）；27GiB 实际典型 moov 远小于此。所有表条目受 `maxSamples`/`maxStsc`/`maxChunks` 与 moov payload 双重限制。
- **27GiB 最坏内存**：moov 缓冲 512MiB；表结构最坏（stts 7.08M×8B ≈54MiB、ctts ≈54MiB、stsz ≈27MiB、stsc ≈81MiB、chunks ≈54MiB，合计约 270MiB，且都受真实 payload 限制）；时间线展开数组 7.08M×8B ≈54MiB/个（`candidateDisplayTimes` 或 `displayTimeline` 一次一个）。峰值上界约 **0.8~0.9GiB**。
- **硬上限 256GiB 最坏**：moov 512MiB；表分配受 moov payload 与 max 64Mi 限制（stco 4B→8B 最多 2x 放大），加上 64Mi 样本时间线数组（512MiB），峰值有界在约 **2~2.5GiB**，不会出现几十 GB 无界分配；真实 27GiB 正常片远低于该上界。
- **时长**：非有限/负数/超 7 天（或 size-derived 更小值）拒绝；帧数仍由 `stts`/`stsz`/`ctts` 一致性与 `displayTimeline` 校验。

## 6. 测试

`go/internal/videorepair/timing_test.go`：

- `TestMp4LimitsAdaptiveForLargeSources`：27GiB/64GiB/16GiB/小文件/256GiB 的 samples、stts、stsc/chunks、moov、时长与支持门禁纯函数断言；27GiB 样本数 7,077,888 > 旧 4M；64GiB 16,777,216。
- `TestSourceSize27GiBPassesExecutionGateAndBudget`：构造 `Plan{SizeBytes: 27GiB}` 通过统一大小门禁；预算 ≈118.4GiB ≤154GiB；验证低空间仍走预算失败（`LOW_SPACE` 路径）而非大小拒绝；27GiB 10h 时长通过，超过派生上限/NaN/负数拒绝。
- `TestParseSttsAdaptiveLimitBeyondOldCap`：构造 4,000,001 条 `stts`（> 旧 4M、< 27GiB 派生 7,077,888）payload；基础 `parseStts` 仍拒绝（旧边界不回归），`parseSttsWithLimits(27GiB)` 成功解析并核对条目/样本/ticks。
- `TestParserLimitsAreWiredToAdaptiveValues`：用小 limits（`MaxSamples=100, MaxSttsEntries=100, MaxStsc=2, MaxChunks=2`）验证 stts（条目上限、样本上限）、stsz、ctts（条目上限、样本上限）、stsc、stco 都按传入 limits 拒绝边界外条目。
- `TestParseContainerAdaptiveMoovLimit`：同一 moov box 在自适应 moov 上限小 1 字节时拒绝、等于上限时通过；fileSize 超过统一支持上限时返回 `TOO_LARGE`（不实际创建大文件）。
- 既有 332（stsc/chunk）、335（editlist）、349（avcC normalize）、361（270k stts / 4M 边界 / 截断/溢出）全部回归通过。

已执行（Go 1.22.12 本机工具链）：

| 命令 | 结果 |
| --- | --- |
| `go test -count=1 ./internal/videorepair ./internal/videocompat` | PASS（videorepair 9.851s，videocompat 0.862s） |
| `go vet ./internal/videorepair ./internal/videocompat` | PASS |
| `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go vet ./internal/videorepair ./internal/videocompat` | PASS |
| `go build ./...` / `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build ./...` / `GOOS=linux ... go test -c` | PASS（本机与 Linux 交叉编译成功） |
| `go test ./... -count=1` | 全部包 PASS（videorepair 20.953s，videocompat 2.586s，wire 47.673s） |

## 7. 未验证项与保留项

- 本 worktree 无法访问真实媒体库/生产 NAS/容器镜像，未对 27GiB 实机原片创建/运行真实 `Probe/Build/QuickCheck/Verify`（仅纯函数、合成表与 27GiB 逻辑值测试）；未实测 27GiB 候选的真实 moov/内存峰值与完整 remux 耗时。
- 未在 Linux/NAS 上跑真实 Build/Verify、备份删除门禁或容器替换；未 push、未部署、未修改生产原片/备份/镜像，也未干预同批 HMN-485 等运行中任务。
- 保留的硬安全上限：盒数量 200,000、单 AU 扫描缓冲 64MiB、moov 硬顶 512MiB、样本/条目硬顶 64Mi、时长硬顶 7 天、支持源大小 256GiB。相邻包 `internal/videocompat` 仍有 `maxMoovBytes=128MiB`（Probe/Verify 的 319 检测器路径）；本任务按范围未改该包，若真实 27GiB 源 moov 超过 128MiB，会在 `AnalyzeFile` 返回“兼容性检测读取失败”，需要后续在 videocompat 同步自适应或单独处理；典型 27GiB 影片 moov 通常远小于 128MiB。
