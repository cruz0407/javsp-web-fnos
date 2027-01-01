# 349 · 修复快速校验 PAYLOAD_CHANGED（重复 SPS / 尾零 PPS 误判）

基线 `d90dd9cc`（347 已合入；独立 worktree `cruz0407/avcc-normalize`）。开工时 `origin/main` 停在 `d90dd9cc`，任务进行中上游又合入了无关的 #348（`6c8b3c21`，PSI yield 归属修复），本分支仍按任务要求基于 `d90dd9cc` 单提交、未改 #348 涉及文件。本提交只修改 `go/internal/videorepair/timing.go` 的 `avcParamsCompatible` 及相关单测，并新增本报告；未改快速校验其它规则、深度校验、构建/替换/备份流程、策略、生产环境或真实原片。

## 现象与根因

用户现场（2027-01-02 04:31:53→04:43:31，失败 1 次）真实 Main profile 组在修复流程的快速校验报：

- `PAYLOAD_CHANGED · 候选视频配置与计划不一致`
- checks：`quick=true`, `structure_ok=false`, `candidate_has_ctts=true`, `ctts_samples=215828`
- 失败点：`go/internal/videorepair/fast.go:49-50` 的 `avcParamsCompatible(p.VideoTrack.avcC, v.avcC)`

协调方用真实源与真实 FFmpeg/mkvmerge 在同流程（只读源、临时目录）解析 avcC 得到确定证据（不含片名/路径）：

| 项目 | 源 avcC（len=80） | 候选 avcC（len=43，mkvmerge+ffmpeg remux 后） |
| --- | --- | --- |
| version | 1 | 1 |
| profile / compat / level | 77 (Main) / 64 / 40 | 77 / 64 / 40 |
| byte[4]（长度字段原始字节） | 0xFF（`&0x03+1` = 4） | 0xFF（4） |
| SPS 列表 | 2 个完全相同的 28 字节 SPS | 1 个相同的 28 字节 SPS |
| PPS 列表 | `68ebecb2`、`68ebecb200`（后者比前者多 1 个 trailing `0x00`） | 1 个 `68ebecb2` |
| extension | 无 | 无 |

根因：`avcParamsCompatible` 旧实现用 `sameList` 逐项精确比较 SPS/PPS 列表的长度与字节。重复的 SPS（2→1）、以及仅差末尾 `0x00`（H.264 `trailing_zero_8bits` 语义等价）的 PPS 导致列表长度与字节都不相等，于是被误判为视频载荷变更而返回 `PAYLOAD_CHANGED`。

正常路径上 avcC 生成与消费一致，读路径为：`parseAvcC`（源 avcC / 计划 `Plan.VideoTrack.avcC`）与候选 `parseAvcC` → `checkFastMetadata` → `avcParamsCompatible`。修复只改最后一步的比较语义。

## 归一化规则（`avcParamsCompatible`）

1. **单个参数集 NAL 校验与归一化**（`avcNormalizeParamSet`）：
   - 长度至少 2 字节（NAL 头 + 至少 1 字节载荷）；`forbidden_zero_bit`（`nal[0]&0x80`）必须为 0；
   - `nal_unit_type`（`nal[0]&0x1f`）必须匹配槽位：SPS = 7，PPS = 8；
   - 仅去掉**末尾**连续的 `0x00` 字节（H.264 `trailing_zero_8bits` 填充）；**不修改**内部字节、NAL 头字节与 avcC 的 2 字节长度前缀；
   - 去掉尾零后不足 2 字节（纯零、仅剩头字节）视为非法参数集，返回 nil → 整组拒绝。
2. **去重**（`avcUniqueParamSets`）：归一化后按内容去重，保留首次出现顺序组成唯一集合。列表为空或任一条目非法时整组拒绝（空列表不再视为“相等”）。
3. **集合比较**（`avcParamSetsEqual`）：源与候选各自归一化为唯一集合后按集合比较（顺序无关、要求基数相等且双向包含）：
   - 允许源重复/候选去重（如本证据 2 个相同 28 字节 SPS → 1 个）；
   - 允许源 PPS 带尾零/候选去掉尾零（如 `68ebecb200` 与 `68ebecb2`）；
   - 源有多个**不同**参数集而候选缺其中一个 → 拒绝；
   - 候选存在源没有的不同参数集 → 拒绝；
   - 任一参数集内容发生 1 字节变化 → 拒绝；
   - 源/候选内部零字节不相同（如 `68eb00b2` 与 `68ebb2`）→ 不归一化、拒绝。
4. **头部字段**：`Profile`、`Compat`、`Level` 相等规则保留；`LengthSize` 显式要求相等（原有 `parseAvcC` 已只接受 4，此处仅使比较契约完整）；extension 默认/相等规则原样保留（双方均为缺省/缺省值 4 字节 `FD F8 F8 00` 视为等价；否则必须字节相等）。
5. **错误码与详情不变**：`fast.go:49-50`、`verify.go:787-790` 未修改，仍返回 `PAYLOAD_CHANGED` 与中文详情“候选视频配置与计划不一致”/“候选 avcC 参数集与源不一致”；未改动其它快速/深度校验（含 `newAUDigester`）。候选通过快速校验后按 345 现有流程直接继续替换并保留备份。

## 测试与检查

### 新增/既有单测（`go/internal/videorepair/timing_test.go`）

- `TestAvcParamsCompatible349DuplicateSPSAndTrailingZeroPPS`：按现场证据构造完整的源 avcC（80 字节：version=1、profile=77、compat=64、level=40、byte[4]=0xFF、2 个相同 28 字节 SPS、PPS `68ebecb2` + `68ebecb200`、无 extension）与候选 avcC（43 字节：1 个 SPS、1 个 `68ebecb2`）；用 `parseAvcC` 解析后断言 `Profile=77/Compat=64/Level=40/LengthSize=4`、`HasExtension=false`、列表计数与 PPS 字节，并断言双向 `avcParamsCompatible` 通过。测试内 28 字节 SPS 为合成值（长度与 Main 头字节 `67 4d` 与现场一致；现场原始 28 字节未落到 worktree），PPS 字节与 80/43 长度为现场真实值。
- `TestAvcParamsCompatibleNormalizesParameterSets`：32 组表驱动用例（每例同时断言正反两个方向），覆盖：
  - 源重复同 SPS（2→1）、重复 PPS、双方都重复 → 通过；
  - 源 PPS `68ebecb2`+`68ebecb200` vs 候选单个 `68ebecb2`、多个尾零 → 通过；
  - 两个不同 SPS/PPS：源缺一个、候选多一个、内容一字节变化、候选取超集 → 拒绝；
  - 内部零字节不被当作尾零（`68eb00b2` vs `68ebb2`）→ 拒绝；
  - Profile / Compat / Level / LengthSize 不同 → 拒绝；
  - 空列表（双方均空、单侧空）、纯零 NAL、仅头字节 NAL、空 NAL 条目、SPS/PPS 槽位放错类型、`forbidden_zero_bit` 置位 → 拒绝；
  - extension：缺省值 vs 缺省值 → 通过；相同非缺省 extension → 通过；不同非缺省、非缺省 vs 缺失 → 拒绝；
  - `nil` 配置原有语义保持：双 nil 通过，单 nil 拒绝。
  - 另外直接断言 `avcNormalizeParamSet`：仅剥尾部零、内部零保留、仅头/纯零返回 nil。
- 既有 `TestAvcParamsCompatibleAllowsDefaultExtensionAndInBandDuplicates` 不改且通过。
- 回归确认：临时用修前 `timing.go`（HEAD `d90dd9cc` 版本）对同一 80/43 载荷跑一次性断言，旧实现拒绝（`src len=80 sps=2 pps=2; cand len=43 sps=1 pps=1`）；修复后通过。临时测试文件已删除，未入库。

### 本地真实 FFmpeg 补充夹具（一次性，未入库）

- 用本机 FFmpeg 8.1.2 生成 1 秒 `testsrc2` + libx264 Main + faststart 的合成 MP4，走 `parseContainerFileFromReader`/`parseTracks`/`parseAvcC` 读真实 avcC：`len=40, profile=77, compat=64, level=11, lengthSize=4, sps=1(24B), pps=1(5B)`。
- 以该真实 avcC 构造“源侧重复 SPS + PPS 追加 0x00”与真实候选比较 → 修复后通过；把真实 SPS 末字节翻转 1 位 → 仍拒绝。临时测试文件已删除。

### 已执行命令与结果（Go 1.24.5 本机工具链；`go.mod` 为 1.22）

| 命令 | 结果 |
| --- | --- |
| `gofmt -l internal/videorepair/timing.go internal/videorepair/timing_test.go` | 无输出 |
| `go vet ./internal/videorepair` | 通过 |
| `go test -count=1 ./internal/videorepair` | `ok javsp-go/internal/videorepair 1.4s` |
| `go test -count=1 ./internal/wire` | `ok javsp-go/internal/wire 31.3s` |
| `go build ./...` | 通过 |
| `GOOS=linux go vet ./internal/videorepair` | 通过 |
| `GOOS=linux go build ./...` | 通过 |
| `GOOS=linux go test -c ./internal/videorepair` | 编译成功 |

## 未验证项

- 本机没有 `mkvmerge`，也没有 349 现场源片/候选片：`TestIntegrationFastCheck`（`JAVSP_REPAIR_INTEGRATION=1` + `scripts/next_go_repair_editlist_fixture.py` 夹具）未实际运行；真实端到端 mkvmerge 去重 + ffmpeg 回封 → 快速校验 → 替换流程未在本机复跑，依赖协调方已完成的现场证据与本次归一化单测。
- 深度校验路径未改也未在 349 现场跑过：`verify.go:787` 复用同一个 `avcParamsCompatible`（本次修复对其同样生效），但 `newAUDigester` 对带内 SPS/PPS 仍按 `avcC` 字节精确忽略；若对这类流执行深度逐样本校验，带内参数集的字节级尾部差异不在本次范围。345 默认流程只走快速校验。
- Linux 专属系统调用测试未在 Linux 内核上运行（无 Docker/WSL），仅做 `GOOS=linux` 的 vet/构建/测试二进制编译。
- 未连接生产环境、未推送、未部署，未接触真实原片；仅本地提交。
