# 332 · 修复合法大 `stsc` 被误判（Probe/修复中心跳过）

> 基线：`main` `c232f502`（已 fetch 核对，含 324/327/329/331）。独立 worktree；仅修改 `go/internal/videorepair/timing.go`、`go/internal/videocompat/detect.go` 及对应测试，新增本报告。本地 commit，未 push、未部署、未触碰生产原视频/服务。真实媒体库文件名不在本报告输出。

## 1. 根因

- 现场只读扫描（任务提供）：真实媒体库有 7 个 MP4 的 `stsc` 条目数为 121796、174069、181678、183433、183864、249544、250204，均超过 Go 常量 `mp4MaxStsc = 100000`。这些文件可被 ffmpeg 正常读取，并非损坏；其中 6 个有 `ctts`+B 帧、1 个缺 `ctts` 且无 B 帧。
- 旧 `parseStsc`：

  ```go
  count := int(binary.BigEndian.Uint32(payload[4:8]))
  if count < 0 || count > mp4MaxStsc || 8+count*12 > len(payload) {
      return nil, failf(CodeCorrupt, "stsc 条目异常")
  }
  ```

  只要 `count > 100000` 就返回 `CORRUPT_CONTAINER` / “stsc 条目异常”。`Probe` 在 `parseTracks` 阶段即失败，既不会运行后续 ffprobe 交叉校验，也不会进入 319 风险检测、帧率判定、edit/音频校验和修复队列，因此修复中心显示“可修复 0 个 / 跳过 1 个 / stsc 条目异常”。
- 语义确认：ISO/IEC 14496-12 中 `stsc` 为 FullBox，`entry_count` 后每项 12 字节 `(first_chunk, samples_per_chunk, sample_description_index)`；`first_chunk` 从 1 开始且严格递增，每项适用于从 `first_chunk` 到下一项 `first_chunk - 1` 的所有 chunk，最后一项覆盖余下全部 chunk。长视频/逐 chunk 写入的合法文件完全可以有 >10 万条（甚至每条 chunk 一条冗余 run），旧上限是误判来源。
- 其它上限核查：
  - `mp4MaxChunks = 500000` 同样偏紧（合法文件 chunk 数可超过 50 万，且 `stco`/`co64` 的 chunk 数 ≥ `stsc` 条目覆盖范围）；已提高。
  - `mp4MaxMoovBytes = 128 MiB`：25 万条 `stsc` 仅约 3 MiB，100 万条约 12 MiB；加 `stco`/`stsz` 仍在 128 MiB 内，保持。
  - `mp4MaxSamples = 4_000_000`：白名单帧率上限约 30 fps，6 小时最多约 64.8 万帧，4M 足够，保持。
  - `mp4MaxBoxCount = 200_000`：只用于盒数量与 `stts` 条目上限，真实文件盒数极少，保持。
  - `mp4MaxSourceSize = 64 GiB`：未发现需调整依据，保持。
  - 真实 7 个文件的 `stco`/chunk 数在本 worktree 无法读取（真实媒体库不在本机/本 worktree，只收到 stsc 计数扫描结论）；按 `stsc` 条目数与“chunk ≤ 样本数”推导新上限可覆盖，具体真实 chunk 值列为未验证项。

## 2. 修复与防分配保护（`go/internal/videorepair/timing.go`）

### 2.1 上限

| 常量 | 旧值 | 新值 | 依据与内存边界 |
| --- | --- | --- | --- |
| `mp4MaxStsc` | 100000 | **1000000** | 6 小时/30fps 合法文件最多约 64.8 万 chunk/run；100 万留余量。每条 `stscEntry` 12 B，表峰值 12 MiB。 |
| `mp4MaxChunks` | 500000 | **1000000** | 支持合法长文件 >50 万 chunk；每个偏移 `int64` 8 B，表峰值 8 MiB。 |

其它上限不变；`mp4MaxMoovBytes` 仍先约束整个 `moov` 载荷 ≤128 MiB，`parseContainerFileFromReader` 先检查 `moov` 大小再读取。

### 2.2 `parseStsc`

- **先校验 payload 长度再分配**：用 `int64` 计算 `maxByPayload = (len(payload)-8)/12`（等价于 `8+count*12 <= len(payload)`，避免 32 位乘法溢出）；`count > maxByPayload` 返回 `CORRUPT_CONTAINER` / “stsc 表被截断”，绝不会按恶意 count 分配。
- 仅通过长度与上限检查后才 `make([]stscEntry, count)`；`count` 同时受 `<= mp4MaxStsc` 与 `<= payload 实际条目数` 双重约束。
- 错误消息拆分准确：
  - `len(payload) < 8` → “stsc 过短”
  - 声明 count 超过 payload → “stsc 表被截断”
  - count 为 0 → “stsc 条目为空”
  - count 超过新上限 → “stsc 条目数超出上限”
  - 首条 `FirstChunk != 1` → “stsc 首条目 FirstChunk 非 1”
  - 后续 `FirstChunk` 未严格递增 → “stsc FirstChunk 未严格递增”
  - `SamplesPerChunk == 0` → “stsc 每块样本数为 0”
  - `SampleDescIndex == 0` → “stsc 样本描述索引为 0”
- 不弱化校验：真正截断/越界/非法字段仍 `CORRUPT_CONTAINER`，不忽略 `stsc`，不改任何风险判定、帧率阈值、edit 校验、无损重建流程、备份删除门禁、低优先级或权限。

### 2.3 `parseChunks` 与 `validateStscMapping`

- `parseChunks`（`stco`/`co64`）：同样先用 `int64` 做 payload 长度校验再检查 `mp4MaxChunks` 并分配，错误消息保留 `stco`/`co64` 正确名称（“stco 表被截断”/“co64 表被截断”、“stco/co64 条目数超出上限”）。
- 新增 `validateStscMapping(stsc, chunkCount, sampleDescCount)`：在 `stsc` 与 `stco`/`co64` 解析后检查最后一条 `FirstChunk` 不超过实际 chunk 数（“stsc FirstChunk 超出 stco 块数”），并检查 `SampleDescIndex` 不超过 `stsd` 样本描述数量（“stsc 样本描述索引越界”）。`parseStsd` 记录 `sampleDescCount`（仍限制 1..8）。

### 2.4 `videocompat` 检测

- `videocompat.AnalyzeFile` 的大 `stsc` 不会失败：`parseStsc` 为有界采样扫描只取前 10000 条、`parseStco` 只取前 4096 个偏移。`stsc` 按 `first_chunk` 升序，前 4096 个 chunk 至多需要前 4096 条 `stsc`，而检测只读前 180 个样本，因此截断窗口不影响 B 帧/风险判定。补充说明注释，未改检测阈值与判定逻辑。
- 新增测试用 100001 条 `stsc`（每 chunk 一样本）合成 MP4，验证 319 检测仍为 `ok / missing_ctts / has_b_frames / risk`。

## 3. 测试

新增/调整：

- `go/internal/videorepair/timing_test.go`
  - `TestParseStscAcceptsLargeLegalTable`：100001 与 250204 条合法 `stsc` 直接 payload 解析成功，字段与首尾条目正确。
  - `TestParseStscRejectsMalformedAndOversizedTables`：空表、声明数超 payload（截断）、首条 `FirstChunk != 1`、`FirstChunk` 重复/递减、`SamplesPerChunk=0`、`SampleDescIndex=0`、头过短、超过新上限都返回 `CORRUPT_CONTAINER` 且消息准确。
  - `TestParseStscCountsBeyondNewCapWithoutAllocation`：声明 `0xffffffff` 但 payload 仅 8 字节 → 先按截断拒绝，不分配。
  - `TestValidateStscMapping`：最后 `FirstChunk` 超 chunk 数、`SampleDescIndex` 越界拒绝；合法映射通过。
  - `TestParseChunksAcceptsLargeTablesAndRejectsTruncated`：600000 条 `stco`（超过旧 50 万上限）解析成功；截断 `stco`、截断 `co64` 拒绝且消息相应；`TestParseChunksRejectsCountAboveNewCap` 验证 >100 万拒绝。
  - `TestForEachSampleUsesLastStscRunAndChunkOrder`：验证多段 `stsc` 与“最后一项覆盖余下全部 chunk”语义及样本偏移展开正确。
  - `TestAnalyzeVideoSttsExactRatesAndTwoHourRounding`：补 30000/1001 两小时回归与反向候选错配，保留 2997/100 回归。
- `go/internal/videocompat/detect_test.go` / `fixture_test.go`
  - `TestAnalyzeLargeStscTable`：100001 条 `stsc` + 每 chunk 一样本的合成 MP4，检测状态/风险正确。
- 全量：`go test ./... -count=1` PASS；`go vet ./internal/videorepair ./internal/videocompat` PASS。
- 手工真实 ffmpeg/ffprobe Probe 验证（未提交大夹具，未输出真实文件名）：
  - 用 ffmpeg 生成 160×120、H.264 High/Main、带 B 帧与 AAC 的小样本，再用 box 级脚本改写为 `stts` 单条 100001 帧、`stsc`/`stco`/`stsz` 各 100001 条（每 chunk 一样本）、移除 `ctts`（模拟真实缺 ctts 高风险文件），保留真实 avcC/esds/音频轨并修正音频 `stco` 偏移与 `mdhd`/`tkhd`/`mvhd` 时长。
  - 2997/100 夹具（timescale 2997，delta 100）：`Probe` PASS，`frames=100001`、`rate=2997/100`、`duration=3336.703s`，耗时约 214 ms；`ffprobe -v error` 无错误输出。
  - 30000/1001 夹具（timescale 30000，delta 1001）：`Probe` PASS，`frames=100001`、`rate=30000/1001`、`duration=3336.700s`，耗时约 220 ms。
  - 未对该 10 万帧合成夹具跑 `Build/Verify`（本机无 mkvmerge，且合成样本为重复载荷不用于解码全片）；完整 `Probe/Build/Verify` 的真实 ffmpeg 夹具路径仍由既有 `JAVSP_REPAIR_INTEGRATION=1` 集成测试覆盖，本次未改变其流程与阈值。

## 4. 未验证项与边界

- 本 worktree 无法直接读取生产/媒体库的 7 个真实文件，未实测其 `stco`/chunk 数、单文件内存峰值和真实 Probe 耗时；已按任务给定 stsc 计数与 6 小时/白名单帧率上限推导上限，并用手工 ffmpeg 合成大 `stsc` 夹具验证 Probe 通过。
- 未在 Linux/NAS 上跑真实 `Build/Verify`、低优先级/权限/备份删除门禁与生产替换；未 push、未部署、未修改生产原视频或服务。
- 真实 7 个文件中“缺 ctts 且无 B 帧”的那个按原逻辑应为 `NOT_RISK`（无需修复），其余有 `ctts`+B 的文件在 Probe 通过后按既有规则判定（已有 ctts 不在无损修复范围）；本次仅移除 stsc 误判，不改变这些风险判定。
