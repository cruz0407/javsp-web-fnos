# 362 · 修复 HMN-485 多参数集 avcC 误拒（PAYLOAD_CHANGED）

> 基线：`main` `499ff0c2`（已 `git fetch origin main` 核对，开工时无更新；含 361）。独立 worktree `cruz0407/avcc-limits`。本提交只改 `go/internal/videorepair`（`timing.go` / `fast.go` 相关比较复核 / `verify.go` 调用点不变 / `timing_test.go`）并新增本报告；未 push、未部署、未接触生产、NAS、真实原片或容器内运行中任务。

## 1. 现场证据与根因

批次 `b_ea12a33038c654e7` 任务 `j_18570742de602528`（hmn-485）在快速校验失败：

- `PAYLOAD_CHANGED · 候选视频配置与计划不一致`
- 失败点在 `fast.go` 的 `avcParamsCompatible(p.VideoTrack.avcC, v.avcC)`；verify 快速路径也复用同一函数；backup 未创建、原片未动。

协调方用真实源 + 真实 FFmpeg 8.1.2 / mkvmerge v104 重跑同流程取得 avcC（不含片名/路径）：

| 项目 | 源 avcC（len=81） | 候选 avcC（len=43，MKV→MP4 remux） |
| --- | --- | --- |
| version / lengthSize | 1 / 4 | 1 / 4 |
| profile / compat / level（avcC 头） | 77 (Main) / 64 / **42 (4.2)** | 77 / 64 / **40 (4.0)** |
| SPS | 2 个且**不同**：`674d402a...`(profile 77 compat 64 level 42)、`674d4028...`(profile 77 compat 64 level 40) | 1 个：`674d4028...`(level 40) |
| PPS | 2 个且不同：`68ebe132c8`、`68ebecb200` | 1 个：`68ebecb2`（= 源第二个 PPS 去尾零） |

旧 `avcParamsCompatible`（349 版本）要求：

1. avcC 头 `Profile/Compat/Level` 与源**硬相等**（42 ≠ 40 直接拒绝）；
2. 归一化去重后的源/候选 SPS 集合、PPS 集合**基数相等且双向包含**（源 2 个不同 SPS/PPS，候选只选其中 1 个有效 SPS/PPS 也拒绝）。

但源含多个不同参数集（多参数集/自适应流）时，remux 只保留候选实际使用/有效的那个 SPS/PPS 子集是合法行为；源多余的不同 SPS/PPS 不应导致 `PAYLOAD_CHANGED`。

## 2. 修复后的 avcC 兼容语义

改动集中在 `go/internal/videorepair/timing.go`：`avcNormalizeParamSet`（复用 349）、`avcUniqueParamSets`（复用 349）、`avcSPSFields`（新增）、`avcParamsCompatible`（重写）；`fast.go` 与 `verify.go` 的 `avcParamsCompatible` 调用点、错误码与中文详情均未变（仍为 `PAYLOAD_CHANGED`）。

1. **参数集规范化/合法性（保留 349 + 新增 SPS 头解析）**
   - 每个 NAL 至少 2 字节、`forbidden_zero_bit=0`、`nal_unit_type` 必须匹配槽位（SPS=7，PPS=8）；只剥末尾 `0x00`（`trailing_zero_8bits`），不修改内部字节、NAL 头与 avcC 长度前缀；空/纯零/仅头/槽位放错/禁止位为 1 仍整组拒绝。
   - SPS 还必须至少 4 字节：`[0]` NAL 头（0x67），`[1]=profile_idc`，`[2]=constraint_flags`，`[3]=level_idc`。不足 4 字节或头非法时 `avcSPSFields` 失败并拒绝。
   - SPS/PPS 列表仍按规范化内容去重/排序无关；源或候选列表为空、纯零、非法仍拒绝；候选至少需有 1 个合法 SPS 与 1 个合法 PPS。
2. **子集语义（允许源多参数集，候选选子集）**
   - 候选每个规范化 SPS 必须字节相等地存在于源规范化 SPS 集合；候选每个规范化 PPS 必须存在于源规范化 PPS 集合。
   - 源可保留候选未使用的额外不同 SPS/PPS（如 HMN-485 的 level 4.2 SPS、`68ebe132c8`/`68ebecb200` 两个 PPS）。
   - 候选出现源没有的新/不同 SPS/PPS（哪怕 1 字节变化）仍拒绝；候选缺少全部 PPS/SPS 仍拒绝。
3. **avcC 头 profile/compat/level**
   - 候选头部三元组 `(Profile, Compat, Level)` 必须等于**源 SPS 集合中某个 SPS**的 `(profile_idc, constraint_flags, level_idc)`；若都不匹配，允许回退为与源 avcC 头三元组相等。
   - 不再要求候选头与源头硬相等；HMN-485 候选头 `77/64/40` 命中源 `674d4028...` SPS 的 `77/64/40` → 通过。
   - 头三元组既不匹配任何源 SPS、也不等于源 avcC 头 → 拒绝。
4. **保留规则**
   - `LengthSize` 必须相等（parseAvcC 仍只接受 4）；
   - extension 规则原样保留：双方缺省或缺省值 4 字节 `FD F8 F8 00` 等价，否则必须字节相等；
   - `nil` 配置规则原样保留（双 nil 通过、单 nil 拒绝）。
5. **安全检查**
   - 候选用源没有的新 SPS/PPS 或篡改参数集仍被拒绝；没有放宽 `avcConfig` 版本/NAL 长度/长度前缀或 extension 校验。

## 3. 其它 level/profile 比较复核（fast/verify/build/plan）

- `Plan.Video` / `VideoInfo` 来自 ffprobe 的 `stream.profile` / `stream.level`，不是 avcC 头字节；`fast.go` 的 `checkFastMetadata` 与 `verify.go` 的深度 verify 都会用 `videoSignatureEqual(plan.Video, candidateVideoInfo)` 比较 `Profile`（字符串）与 `Level`（整数）。
- `build.go` 不比较 ffprobe 的 level/profile；`Plan.Variant` 只用 profile 字符串 + rate，不使用 level。
- 本地用真实 FFmpeg 8.1.2 对同一结构做验证（合成 Main MP4，仅把 avcC 改成 HMN-485 的顺序/头字节：源 avcC 头 level 42 + SPS 顺序 `[level 42, level 40]`；候选头 level 40 + `[level 40]`，PPS 保留原真实值）：
  - `ffprobe -show_entries stream=profile,level`：源输出 `profile=Main level=40`；候选输出 `profile=Main level=40`（FFmpeg 解析 avcC 多个 SPS 时取最后一个 SPS 的 level）。两边可正常解码（`ffmpeg -f null -` 无错）。
  - 因此实际现场源（SPS 顺序 level 42 → level 40）的 ffprobe `VideoInfo.Level` 与候选均为 40，`videoSignatureEqual` 的 profile/level 比较不会被源 avcC 头 level 42 卡住；本任务未放宽 `videoSignatureEqual`，避免削弱其它校验。
  - 该实验使用的是本地生成真实 SPS 字节并替换头/level 的结构复刻，不是生产原片；生产端的 ffprobe 版本若与 8.1.2 行为不同，仍需实机复验（见未验证项）。

## 4. 测试

`go/internal/videorepair/timing_test.go`：

- 新增 `TestAvcParamsCompatible362HMN485MultiSPSSubset`：
  - 按 HMN-485 真实结构构造源 avcC len=81（头 77/64/42，2 个不同 28 字节 SPS level 42/40，2 个不同 PPS `68ebe132c8`/`68ebecb200`）与候选 len=43（头 77/64/40，1 个 level 40 SPS，1 个 `68ebecb2`），经真实 `parseAvcC` 解析；
  - 断言正向 `avcParamsCompatible(src,cand)==true`、反向为 false；
  - 反例：候选新增未知 SPS、PPS 改 1 字节、候选无 PPS、候选头 level 41 不匹配任何源 SPS/头 → 均拒绝；候选头 level 42 命中源头作回退、候选选源 level 42 SPS、候选带尾零 PPS 变体 → 接受；并断言 3 字节 SPS 无法解析头字段。
- 更新 `TestAvcParamsCompatibleNormalizesParameterSets`（349 表格）：改为方向性期望（`want`/`wantRev`），覆盖子集允许/新增拒绝/1 字节变化/内部零不归一/头三元组匹配源 SPS 或回退源头/nil/extension/禁止位/空列表；保留 349 duplicate/trailing-zero 全部通过。
- `TestAvcParamsCompatible349DuplicateSPSAndTrailingZeroPPS`（HMN-446 重复 SPS/尾零 PPS）未改且通过；既有 `TestAvcParamsCompatibleAllowsDefaultExtensionAndInBandDuplicates`、`newAUDigester` 相关断言未改且通过。

已执行（Go 1.22.12 本机工具链；`go.mod` 为 1.22）：

| 命令 | 结果 |
| --- | --- |
| `go test -count=1 ./internal/videorepair ./internal/videocompat` | PASS（videorepair 9.851s，videocompat 0.862s） |
| `go vet ./internal/videorepair ./internal/videocompat` | PASS |
| `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go vet ./internal/videorepair ./internal/videocompat` | PASS |
| `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build ./...` / `go test -c ./internal/videorepair` | PASS（交叉编译成功） |
| `go test ./... -count=1` | 全部包 PASS（videorepair 20.953s，videocompat 2.586s，wire 47.673s） |
| ffprobe 8.1.2 结构复验（本地临时 MP4，已删除） | 源 level=40、候选 level=40，均可解码 |

## 5. 未验证项与边界

- 本 worktree 无法访问真实媒体库/生产 NAS/实机容器镜像，未对 HMN-485 真实原片与真实 mkvmerge/ffmpeg 候选跑端到端 Probe/QuickCheck/Build/Verify；现场结论基于协调方已取的 avcC 真实字节结构与本机结构复验。
- 深度校验路径（非默认的 `Verify`）虽同样复用 `avcParamsCompatible` 而获得本次子集语义，但 `newAUDigester` 仍按各文件 avcC 的精确字节忽略带内参数集；多参数集/尾零 PPS 在深度逐 AU 摘要路径的带内参数集等价性未改也未在本机复现（默认 345 流程走 QuickCheck，不触发深度全片扫描）。
- 本机无 mkvmerge，也未在 Linux/NAS 上跑真实 Build/Verify、备份删除门禁或容器替换；仅本地提交，未 push、未部署、未修改生产原片/备份/镜像。
