# 361 · 修复候选 MP4 `stts` 条目上限误拒（`CORRUPT_CONTAINER · stts 条目异常`）

> 基线：`main` `73543aa8`（已 `git fetch origin main` 核对；含 359/360）。独立 worktree `cruz0407/stts-limit`；仅改 `go/internal/videorepair/timing.go` 及相关测试，新增本报告。本地 commit，未 push、未部署、未触碰生产/原片/新备份，未操作容器内正在跑的任务。真实媒体库文件名不在本报告输出。

## 1. 根因

- 现场：批次 `b_ea12a33038c654e7` 任务 `j_7ea072f66265712d`（ACHJ-089）在 `remux` 阶段失败，错误 `CORRUPT_CONTAINER · stts 条目异常`；原片/新备份未受影响，未进入 verify/backup。
- 代码定位：`timing.go` 的 `parseStts` 旧检查为

  ```go
  count := int(binary.BigEndian.Uint32(payload[4:8]))
  if count < 0 || count > mp4MaxBoxCount || 8+count*8 > len(payload) {
      return nil, 0, 0, failf(CodeCorrupt, "stts 条目异常")
  }
  ```

  其中 `mp4MaxBoxCount = 200_000` 原本只应约束容器盒数量，却被复用成 `stts` 条目数上限。
- 合法大文件：29.97 类 High 大文件（ACHJ 约 270303 帧、7.9GB）经 `mkvmerge` 精确 `2997/100` + `ffmpeg` 回封 MP4 后，时间基/毫秒量化会让每帧一个 `stts` 条目、delta 呈 33/34ms 交替（或累进舍入的 33/34 组合），条目数可达 27 万，超过 20 万但 `stts` 样本数与总时长都合法。`applyCandidateVideoEditSkip` 在 remux 后调用 `parseContainerFileFromReader` → `parseTracks` → `parseStts`，因此在 remux 阶段就被误拒。
- 与 332 同类：332 已为 `stsc`/`stco` 放宽上限，但 `stts` 仍依赖盒数量上限；这不是真正的截断/畸形/超限，而是边界误判。

## 2. 上限与检查改动（`go/internal/videorepair/timing.go`）

### 2.1 常量

| 常量 | 旧值 | 新值 | 说明 |
| --- | --- | --- | --- |
| `mp4MaxSttsEntries` | 无（误用 `mp4MaxBoxCount` 200,000） | **`mp4MaxSamples` = 4,000,000** | `stts` 合法条目数与合法样本数同阶（最细为每帧一条），6 小时/30fps 约 64.8 万帧；4M 留足余量并与总样本上限一致。 |
| `mp4MaxBoxCount` | 200,000 | **200,000（不变）** | 仅用于 `readTopBoxes`、`parseChildBoxes` 的盒数量循环保护。 |
| `mp4MaxSamples` | 4,000,000 | 不变 | `stts` 总样本数仍 ≤ 4,000,000。 |
| `mp4MaxMoovBytes` | 128 MiB | 不变 | 先限制整个 `moov` 载荷大小。 |
| `mp4MaxStsc` / `mp4MaxChunks` / `mp4MaxSourceSize` | 1,000,000 / 1,000,000 / 64 GiB | 不变 | 332 的边界保持。 |

`mp4MaxBoxCount` 全仓核查（非文档）：仅剩 `timing.go` 的 `readTopBoxes`（约 322 行）和 `parseChildBoxes`（约 361 行）两处盒数量循环；`parseStts` 不再引用它。`stts` 条目内存上界：每条 `sttsEntry` 8 字节，4M 条目 = 32 MiB；同时先按 payload 长度校验，整个 `moov` ≤128 MiB，因此不存在按恶意 count 无界分配。

### 2.2 `parseStts`

1. `len(payload) < 8` → `stts 过短`。
2. 用 `int64` 读取 `count`（`uint32` 转 `int64`，避免 32 位 `int` 溢出），先做 payload 长度/整除校验：
   `maxByPayload := int64(len(payload)-8) / 8`，若 `count > maxByPayload` → `stts 表被截断`，**在分配前拒绝**（等价于 `8+uint64(count)*8 <= len(payload)`，无乘法溢出）。
3. 再检查 `count > mp4MaxSttsEntries` → `stts 条目数超出上限`（同样在分配前）。
4. 仅通过以上检查后才 `make([]sttsEntry, count)` 并按声明条目读取；有效条目数不改写、不忽略。
5. 逐条校验总样本数：`c > mp4MaxSamples-totalCount` → `stts 样本数异常`，保证总样本数 ≤4,000,000 且加法不溢出。
6. 逐条校验并累加 ticks：先查 `c != 0 && int64(d) > math.MaxInt64/int64(c)`，再查 `totalTicks > math.MaxInt64-term`，溢出返回 `stts 时长溢出`；`delta=0` 仍由后续 `analyzeVideoStts`/`derivedNearConstantRate` 拒绝。
7. 未改 `parseCtts` 的 `ctts` 总样本 ≤ `mp4MaxSamples`/payload 长度/与 `stsz` 一致性校验，未改 `stsz`/`stsc`/`stco`/`co64`/`elst`/`stsd` 与盒数量限制；真正截断、畸形、超限仍返回 `CORRUPT_CONTAINER`。

### 2.3 270k 条目下的路径检查与性能

- `parseTracks`：`parseStts` 返回的条目直接挂到 `track.stts`，线性一次遍历 270303 条。
- `candidateDisplayTimes`：按 `stts` 条目展开 DTS + `ctts` 偏移，总样本仍受 `mp4MaxSamples` 限制（270303 远低于 4M），`sortInt64` 为快速排序（O(n log n)），并保留重复显示时间/cts 覆盖不足/样本数不一致拒绝。
- `applyCandidateVideoEditSkip`：解析 candidate → `parseTracks` → `candidateDisplayTimes` 得到 `sorted[skip]` 与 `maxEnd`；原位改写单段 `elst`（不移动 chunk 偏移，文件大小不变），写后再次解析校验 `MediaTime`/`SegmentDuration` 一致；仍检查 `elst` 版本、32 位范围、耗时与展示时长一致。
- `validateCandidateVideoEdit` / `displayTimeline` 在 27 万样本下保持原有限制与帧率漂移校验（已用真实 2997/100 + 1ms 量化时间线测试通过）。

## 3. 测试

新增：

- `go/internal/videorepair/timing_test.go`
  - `TestParseSttsAcceptsLargeLegalTable`：270303 条 `stts`、每帧一条、33/34 交替，`parseStts` 成功并核对条目数、总样本数、总 ticks、首尾条目。
  - `TestParseSttsRejectsMalformedTruncatedAndOverflow`：截断表（声明 2 条仅 1 条）、声明 `0xffffffff` 但 payload 空（先截断不分配）、单条/多条总样本超 `mp4MaxSamples`、`0xffffffff` count 无 `int` 溢出、`0xffffffff * 0xffffffff` ticks 乘法溢出、头过短、payload 不足一条，均 `CORRUPT_CONTAINER` 且消息准确。
  - `TestParseSttsEntryCapBoundary`：复用一份约 32 MiB payload 验证声明 `mp4MaxSttsEntries+1` 拒绝 `stts 条目数超出上限`，声明恰好等于上限（4,000,000 条、总样本/ticks 均等于 4,000,000）接受。
- `go/internal/videorepair/editlist_test.go`
  - `TestApplyCandidateVideoEditSkipWith270kSttsEntries`：按 2997/100 在 1ms 时间基上累进舍入构造 270303 帧、每帧一条 `stts`（delta 33/34）与 `ctts` 重排的完整 MP4；验证 `parseContainerFileFromReader`/`parseTracks`/`candidateDisplayTimes` 成功，`applyCandidateVideoEditSkip` 原位改写（文件大小不变、`stts` 仍 270303 条）成功，`validateCandidateVideoEdit` 与 `displayTimeline(..., 2997/100, skip=2)` 通过。该测试实测约 0.11s。

既有回归：332/335/349 等在 `internal/videorepair`、`internal/videocompat` 的全部测试通过。

执行结果：

| 命令 | 结果 |
| --- | --- |
| `go test -count=1 ./internal/videorepair ./internal/videocompat` | PASS（videorepair 9.360s，videocompat 0.824s） |
| `go vet ./internal/videorepair ./internal/videocompat` | PASS（无输出） |
| `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go vet ./internal/videorepair ./internal/videocompat` | PASS（无输出） |
| `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go test -c -o /tmp/videorepair-linux.test.exe ./internal/videorepair` | 编译成功 |
| `go test ./... -count=1` | 全部包 PASS（videorepair 18.108s，wire 40.864s） |
| `go test -count=1 ./internal/videorepair -run TestParseStts -v` | PASS（含边界 4,000,000 条目测试，0.058s） |
| `go test -count=1 ./internal/videorepair -run TestApplyCandidateVideoEditSkipWith270kSttsEntries -v` | PASS（0.11s） |

## 4. 未验证项与边界

- 本 worktree 无法访问真实媒体库/生产 NAS，未对实机 ACHJ-089（`j_7ea072f66265712d`）的 7.9GB 原片与真实 `mkvmerge`/`ffmpeg` 候选做端到端 `Probe/Build/Verify`；也未实测 270303 帧真实候选的完整 remux 内存/耗时（仅以合成 270303 条 MP4 验证解析、显示时间、`elst` 改写与校验）。
- 未在 Linux/NAS 上跑真实 `Build/Verify`、备份删除门禁或容器替换；未 push、未部署、未修改生产原片/备份/容器镜像，也未干预同批 `HMN-485`/`SSNI` 等运行中任务。
- 用户实机仍需在包含 359/360 之后的镜像/构建上重新跑 ACHJ-089 以确认 remux 不再被 `stts` 条目数误拒；高帧数但存在真实 `stts` 截断、样本数超 4M 或 ticks 溢出的文件仍按 `CORRUPT_CONTAINER` 拒绝。
