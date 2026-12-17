# 189 阶段B/C 前·B10 可感速度杠杆优化：目录级 stat 快照缓存 + 抽帧任务级 VAAPI 批量初始化

- 分支：`cruz0407/189-b10-cache`（自 `go@7d9a2417` 拉出；**未合 `main`，未合 `cruz0407/189-go-dev`**）
- 提交：`016799fe`（生产代码 + 基准脚本，CI run `#5` 即此提交）、`6a1e0524`（补测试/文档与本报告）
- 只改 `go/` 相关包 + 测试 + 性能夹具/基准脚本 + 报告；**未改 `javsp_web/` 业务逻辑**，未改 `main`，未触碰生产镜像/tag。
- 真实 CI：`Perf compare (Python vs Go)` `#5`（`workflow_dispatch --ref cruz0407/189-b10-cache`），run ID `49995714787`，全部步骤 success；基线 run `#4`（`go@7d9a2417`，同日）run ID `49990356665`。完整对照表与口径见 `docs/reports/189-perf-compare.md` **§9**。

---

## 1. 结论（全部同 run 实测）

1. **可用性判定从「逐片每请求 stat」改为「目录级快照 + 增量失效」**：同目录未变则复用判定，只有目录签名变化（或修订号变化）才重探。单次请求的 stat 次数从 `N 路径` 降为 `N 目录`（单片独占目录时仍为 `N`，不增不减）。
2. **NAS 模拟 stat 延迟口径（0.2ms 请求 / 实测约 1.1ms 每次探测），同二进制同夹具 `cache=off`（B10 前语义） vs `on`（B10）实测**：

   | 规模 | 布局 | 热请求中位 off | 热请求中位 on | 变化 |
   | ---: | --- | ---: | ---: | ---: |
   | 1000 | grouped（100 片/目录） | 270.4 ms | **5.2 ms** | **51.6× 更快** |
   | 10000 | grouped | 2695.7 ms | **65.7 ms** | **41.0× 更快** |
   | 1000 | film（每片独立目录） | 270.4 ms | 270.9 ms | ±0（无收益也无回退） |
   | 10000 | film | 2697.9 ms | 2699.6 ms | ±0（无收益也无回退） |

   - 冷首请求四种组合都 ≈ 1.1s（1000）/11.1s（10000）：快照必须首轮填满（每片至少一次 stat），B10 不改冷请求的必要取证。
   - `film` 布局（JavSP 默认，每片一个文件夹）下，「外部删除下一请求即时生效」的下限就是每片每请求一次 stat，目录快照无法再降（§6）。
3. **失效语义完全保留**：无 TTL；外部删除/替换在**下一请求**生效并触发 `DeleteCatalogEntries`；仅 `ENOENT` 视为删除（非 ENOENT 错误永不误删）；修订号变化全量重探；目录被删/不可 stat 时回落逐路径探测；并发单飞与 4 分片保留。
4. **抽帧（预览 40 帧 / 剧照最多 24 帧）的硬件解码初始化从每 8 帧一次降为每任务一次**：一次任务的 attempt-0 帧在单个 ffmpeg 进程内完成，VAAPI 上下文只初始化 1 次（原 5 次 ≈ 1.5s → 1 次 ≈ 0.3s，按 `docs/reports/vaapi-intel-fnos-146.md` 的 0.3s/进程 实测口径）；失败即降级并回落原有 8 帧分块软解 + 单帧重试，`ffmpeg_hwaccel` 探测 TTL 30s / `set_mode` / `reset` 语义不变。
5. **parity 未动**：`shadow_compare.py` `gating_fail = 0`（51 pass / 1 既有非 gating `/api/presets` YAML 差异 / 2 Windows-only skip，与 B9 §8.5 一致）；overview payload、ETag、304、响应字节与 `/api/tasks` 全部逐字节一致；0.5s metrics TTL 保持；`go test ./...` 21 包全绿、`go vet ./...` 绿、Linux 构建成功。

---

## 2. 优化点

### 2.1 目录级可用性快照缓存（`go/internal/httpsrv/library_statcache.go`、`library_dirsig_{linux,other}.go`、`library.go`）

**问题**：`library.py::_available_local_items/_missing_range` 的 Go 移植为 parity 保留了逐请求 `os.stat`：万片库每次 overview 10000 次 stat（catalog 构建 pass 与可用性 pass 各一次），NAS 0.2ms/次 ≈ 2s/请求（实测口径约 1.1ms/次 ≈ 11s）。

**做法**：

- 每个目录维护一份**快照**：`目录签名 → {规范化路径: 是否 ENOENT}`。
  - 签名（Linux）：目录 inode 的 `mtime + ctime + size + ino + dev`；其它平台（Windows dev/CI）：`mtime + size`。目录内任何条目被创建/删除/重命名/替换都会推动目录 mtime/ctime。
- 判定一个路径 `p`：
  1. `dir = dirOf(p)`；若该目录在本 pass 的受判路径计数 ≤1，**直接逐路径 stat**（快照只会多一次系统调用）。
  2. 否则取该目录快照：`stat(dir)` 一次 → 签名与快照一致则复用判定（0 次路径 stat）；不一致则**只重探该目录已知路径**（增量失效），并写入新快照。
  3. 签名采样在逐路径探测**之前**：因此快照永远不"新于"它持有的判定，任何后续变化都会推动目录签名，下一请求必然重探——不需要 TTL。
- 每个 pass（catalog 构建 / 可用性判定）对每个目录只做一次校验（pass 内单飞），4 分片 worker 共享。
- 目录被删/不可 stat：丢弃该目录快照，本 pass 回落逐路径探测（只有 `ENOENT` 算删除）。

### 2.2 读路径缓存联动（`library.go`）

- 快照缓存的版本键 = **集合签名**（`CatalogRevision + MediaRevision + librariesKey + pathMappings`，与 collection LRU 同一个键，每请求只算一次，无额外 DB 访问）：修订号变化 → 丢弃全部快照重 stat（避免脏快照）。
- `ClearLibraryCaches()` 同步清空快照（与 collection/response cache 一致）。
- 目录计数按 collection entry 缓存（`entryDirCounts`），热请求不再重复统计。
- 0.5s metrics TTL（`MetricsCache`）与 response LRU(64)/collection LRU(8) 均未改；`TestMetricsCacheHalfSecondTTL`、`TestCollectionAndResponseCacheBoundsAndRevisionInvalidation`、`TestCollectionRulesAndManualChangesInvalidateETag` 全绿。

### 2.3 抽帧任务级 VAAPI 批量初始化（`go/internal/artwork/ffmpeg.go`、`preview.go`、`local_stills.go`）

- 新增 `FFmpeg.ExtractFramesBatch`：一次任务（预览最多 40 帧、剧照最多 24 帧）的 attempt-0 帧用**一个** ffmpeg 进程完成（`FramesCommand`：每帧仍各自 `-ss/-i/-map/-frames:v 1/-vf/-q:v`），硬件解码上下文每任务只初始化一次。
- 预算：`max(10s, 0.25s × 帧数)`，并受任务剩余时间夹取（原每 8 帧分块的 10s 上限保留为下限）。
- 失败处理：批次未全部成功 → `degrade()`（与原来一致：本次进程后续不再尝试硬解）并返回全 false，调用方按原 8 帧分块走软解、单帧尝试 1..3 时间点重试；进度回写、黑帧/重复帧过滤、拼图完全不变。
- 实测（本机 Windows ffmpeg 8.1.2，软解，40 帧 60s 720p）：40 次单帧进程 9.2–11.4s、5×8 分块 3.4–4.6s、**1×40 单进程 3.5–4.3s**；三种方式输出的 JPEG 逐字节相同（40/40）。
- 生产 VAAPI 口径（`vaapi-intel-fnos-146` 实测 0.3s/进程）：40 帧预览从 5 次初始化 ≈1.5s 降到 1 次 ≈0.3s。

### 2.4 诊断开关（默认即生产行为）

| 环境变量 | 默认 | 作用 |
| --- | --- | --- |
| `JAVSP_LIBRARY_STAT_LATENCY_MS` | 未设置（0） | 每次可用性探测前休眠指定毫秒，模拟 NAS stat 往返；仅用于 CI 性能口径 |
| `JAVSP_LIBRARY_STAT_CACHE` | 未设置（on） | `off` 还原 B10 前逐请求 stat 语义，用于同二进制 A/B |

两者只读一次（`newStatDirCache`），不改变任何判定语义；`LibraryCacheStats()` 追加诊断计数 `stat_path / stat_dir / stat_reuse / stat_dir_refresh / stat_fallback / stat_revision_drop`（atomic，不参与热路径加锁）。

---

## 3. 失效语义矩阵（断言 ⇔ 用例）

| 场景 | 期望 | 用例 |
| --- | --- | --- |
| 冷首请求 | 每片 1 次路径探测；同目录多片再 1 次目录探测 | `TestStatCacheHitAndExternalDeletion`、`TestStatProbeCountsForGroupedAndPerFilmLayouts` |
| 热请求（同目录多片） | 0 次路径探测 + 1 次目录探测（每目录每 pass 一次） | 同上 + `TestConcurrentIdenticalRequestsShareOneStatPass` |
| 外部删除文件 | **下一请求**即生效：只重探该目录的已知路径，`DeleteCatalogEntries` 命中，ETag 变化 | `TestStatCacheHitAndExternalDeletion`、`TestStatCacheIncrementalInvalidation` |
| 其它目录未变 | 0 次重探（增量失效） | `TestStatCacheIncrementalInvalidation` |
| 文件被替换（删+建同名） | 目录签名变化 → 重探 → 仍判"存在"，**不误删** | `TestStatCacheIncrementalInvalidation` |
| 整目录被删 | 目录 stat 失败 → 回落逐路径探测 → 判删 | `TestStatCacheIncrementalInvalidation` |
| 非 ENOENT 错误（权限等） | 永不判删 | `TestStatCacheHitAndExternalDeletion`（路径与目录两路） |
| 目录不可 stat（权限/未挂载） | 回落逐路径探测，不沿用旧快照 | 同上 |
| catalog/media 修订号变化 | 丢弃全部快照 → 全量重探（之后重新变热） | `TestStatCacheIncrementalInvalidation` |
| `ClearLibraryCaches()` | 一并清空快照 | `TestCollectionAndResponseCacheBoundsAndRevisionInvalidation`（间接） |
| 并发同请求 | 共享一次可用性 pass（冷/热各一条） | `TestConcurrentIdenticalRequestsShareOneColdStatPass`、`TestConcurrentIdenticalRequestsShareOneStatPass` |
| 单片独占目录 | 逐请求每片 1 次 stat（与 B10 前相同，不回退） | `TestStatCachePerFilmDirectoryKeepsOneProbePerFilm` |
| 硬解批次成功 | 1 个 ffmpeg 进程 / 任务，输出与单帧一致 | `TestExtractFramesBatchUsesOneHardwareProcessPerJob`、`TestPreviewJobRunsOneHardwareProcessPerJob`、`TestStillsJobRunsOneHardwareProcessPerJob`、`TestFramesCommandMatchesSingleFrameCommandsWithRealFFmpeg` |
| 硬解批次失败 | `degrade()` + 回落 8 帧分块软解，结果不变 | `TestExtractFramesBatchDegradesOnHardwareFailure`、`TestPreviewJobFallsBackToChunkedSoftwareWhenHardwareFails` |
| 软解策略 | 不启动硬件批次（`ExtractFramesBatch` 直接返回全 false） | `TestExtractFramesBatchSoftwareSkipsHardwareSilently` |
| `SetMode` / `Reset` | 清空探测与解码器缓存（原语义） | `TestExtractFramesBatchDegradesOnHardwareFailure`、`TestFFmpegStatusCachesProbesFor30Seconds` |

---

## 4. 前后数字

### 4.1 NAS 模拟 stat 延迟（同 run、同二进制、同夹具 A/B，run `#5`）

| 规模 | 布局 | 缓存 | 首请求（ms） | 热请求中位（ms） | 热请求 p95（ms） | 热请求相对 B10 前 |
| ---: | --- | --- | ---: | ---: | ---: | ---: |
| 1000 | film | off | 1115.9 | 270.4 | 271.0 | — |
| 1000 | film | on | 1133.7 | 270.9 | 270.9 | ±0 |
| 1000 | grouped | off | 1120.6 | 270.4 | 270.6 | — |
| 1000 | grouped | on | 1117.4 | **5.2** | 6.2 | **51.6×** |
| 10000 | film | off | 11057.7 | 2697.9 | 2698.6 | — |
| 10000 | film | on | 11244.8 | 2699.6 | 2702.0 | ±0 |
| 10000 | grouped | off | 11028.1 | 2695.7 | 2704.0 | — |
| 10000 | grouped | on | 11164.6 | **65.7** | 72.5 | **41.0×** |

- 口径细节：`JAVSP_LIBRARY_STAT_LATENCY_MS=0.2` 请求值，实测每次探测有效开销 ≈1.1ms（Go `time.Sleep` 定时器粒度），故上表是**保守上限**。
- probe 次数（单元测试锁定）：`grouped` 冷 10000 路径 + 100 目录 / 热 0 路径 + 100 目录；`film` 冷热均 10000 路径。
- 常规基准（无延迟模拟，run `#5`）：Go 热 overview p50 1.50ms（1000）/ 11.63ms（10000），同 run Python 11.16 / 90.79ms；冷首请求 42.3 / 357.2ms，同 run Python 108.8 / 1014.2ms；峰值 RSS 42.5 / 123.1 MiB，同 run Python 97.8 / 175.7 MiB；ETag/304 两侧 100%，响应字节一致。跨 run 绝对值受 runner CPU 变化影响（基线 run `#4` 为 Xeon 6975P-C，本次为 EPYC 9V74），不直接归因。

### 4.2 抽帧批处理

| 场景 | 修复前 | 修复后 |
| --- | --- | --- |
| 40 帧预览的 ffmpeg 进程数 | 5（8 帧/块） | **1** |
| 40 帧预览的 VAAPI 初始化次数 | 5 | **1** |
| 24 张剧照的 VAAPI 初始化次数 | 3 | **1** |
| 每任务初始化耗时（0.3s/进程，vaapi-146 实测口径） | ≈1.5s（40 帧）/ ≈0.9s（24 张） | ≈0.3s |
| 本机实测（软解，40 帧）：40 次单帧 / 5×8 分块 / 1×40 | 9.2–11.4s / 3.4–4.6s | 3.5–4.3s（与分块同量级，省 4 次进程启动） |
| 输出 JPEG | — | 与分块/单帧**逐字节相同**（40/40，ffmpeg 8.1.2 实测） |

---

## 5. 验证

- `go test ./...`（`CGO_ENABLED=0`，Windows，2026-12-17）：21 包全部 `ok`（新增 13 个用例，见 §3 矩阵）。
- `go vet ./...`：绿（`GOOS=linux` 与 `GOOS=windows` 各一遍）。
- Linux 构建：`CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -buildvcs=false -ldflags='-s -w'` 成功（20,013,218 bytes）。
- `shadow_compare.py --go-binary <built>`：`gating_fail = 0`（51 pass / 1 既有非 gating / 2 Windows skip）。
- CI `Perf compare (Python vs Go)` run `49995714787`：success（含新增 `grouped` 夹具、NAS 场景与 artifact 上传）。
- 产物核对：`docs/reports/189-perf-compare.md` §9（同 run 对照 + NAS 口径 + 改动范围 + 验证）。

---

## 6. 边界与后续（如实记录）

1. **单片独占目录（JavSP 默认布局）没有收益**：库路径为 `<root>/<code>/<code>.mp4` 时，要保证「外部删除下一请求即时生效」，每片每请求至少需要一次目录 stat；目录快照退化为 1:1（因此实现里单片目录直接走逐路径 stat，连那一次多余目录探测都不做）。§9.3 的 `film` 行就是这条边界（off/on 都是 2.7s）。
2. 要在这类布局上进一步降低，只能引入**事件驱动失效**（Linux inotify 递归 watch，事件到达即失效，队列溢出/达 watch 上限时回落当前 stat 路径）或**放松即时性**（TTL）。两者都会改变语义或引入平台差异（Windows dev/CI 无 inotify），已列为后续独立项，本轮未做。
3. 冷首请求 stat 次数不变（快照必须首轮填满），B10 只降低稳态请求；冷首请求的 B9 优化（`pyjson` 快速解析、10k 峰值内存）保持不变。
4. 目录签名依赖文件系统正确维护 mtime/ctime（Linux 上额外含 size/ino/dev）；NFS/SMB 等网络挂载若时间戳精度较粗（整秒），极端情况下同一秒内的删除+重建可能不推动签名——此时与 B10 前相比只是「该片判定可能延迟到该目录下一次变化」，不会误删；真实 NAS 本地盘（ext4/btrfs）为纳秒精度，不受影响。
5. VAAPI 侧的「会话级上下文」只能通过减少 ffmpeg 进程数实现（ffmpeg CLI 不提供跨进程复用）；本轮做到「每任务 1 个进程」，预览/剧照的失败重试仍按原语义独立起进程。