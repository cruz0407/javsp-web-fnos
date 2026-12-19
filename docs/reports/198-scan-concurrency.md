# 198 · 刮削/扫描提速：Go 并发优化影片扫描（gap plan / scan）

- 基线：`origin/main` = `359c06c1`（含 194）。分支：`cruz0407/198-scanspeed`。
- 提交：`f363023e`（fs 延迟注入缝 + 110 片夹具 + 分段 benchmark/parity 基线，**行为不变**）→ 本提交（并发/去重优化）。
- 改动范围：`go/internal/tasks`（`scanpool.go` 新增、`incremental.go`、`prepare.go`、`fsops.go`、`fs_*.go`）、
  `go/internal/taskscan/deps.go`（启动预热）、`go/internal/wire/serve.go`（预热接线）+ 测试/benchmark + 本报告。
  **判定语义、decision 字段、gap_plan 计数、消息文案、Chinese labels、排序全部未改；未改 Python 栈与前端。**

## 0. 结论

1. 串行瓶颈在 **FUSE/媒体盘上的元数据调用次数 × 串行等待**：110 片夹具上一次智能计划（`SkipScraped + PlanOnly`）
   共发出 **2,970 次**媒体盘 fs 操作（stat 920 / readdir 401 / readdir 条目 lstat 1207 / NFO 读 103 / 图片 open 339），
   且逐片串行。按 NAS 4.0s / 约 1,800 ops 折算单次 ≈2ms，与本地注入 2ms 的口径同形。
2. 两类修复叠加：
   - **有界并发 worker pool**（`min(8, GOMAXPROCS*2)`）：`DiscoverVideos` 目录遍历、`GuardGroups`、`PrepareTasks` 的逐组
     `ClassifyGroup`（skip_scraped）与逐组 `newScrapeTask`（普通/强制分支）、NFO/图片检查都并发跑；
     结果**按组序收集/交付**，与串行逐字节一致。
   - **去重同一文件的重复 stat/readdir**：发现阶段只 stat 视频文件并把 stat 快照喂给最小体积过滤 + Inspector 缓存；
     `listing` 不再对目录条目/非签名后缀做 lstat；`ValidateImage`/`parseNFO` 复用已缓存的 stat（不再二次 stat）；
     unix `isWritable` 复用“目录已成功列举”这一事实省一次目录 stat。
3. **110 片夹具、每次 fs 操作注入 2ms（`JAVSP_TEST_STAT_DELAY_MS=2`）实测（3 次取中位）**：
   智能计划端到端 **45,913ms → 3,185ms（14.4×）**，fs 操作 **2,970 → 1,677（-43.5%）**，其中 `stat 920 → 157（-83%）`。
   门禁单测在 8 片夹具上实测 **3.28s → 0.51s（6.4×）**并断言 ≥2×。
4. **一致性**：同一 110+ 片夹具在 `f363023e`（修复前）与优化后导出的 canonical JSON
   （discovery 列表 / 分组 / review_guard 否决文案 / 122 条 plan decision / 强制扫描错误文案 / 子任务字段）
   **逐字节相同**：`341,670 bytes, sha256=29b8f1d5c10adb55a257a4c5350efefe1e2e9140d6c34479c1aba4a208d3c7f9`
   （`cmp` 无差异）。新增单测再锁“workers=1 串行 vs workers=8 并发”的决策字节、`OnDecision` 流顺序、发现顺序、
   guard 文案完全一致。
5. **验收门**：`go test -count=1 ./...`（23 包）全绿、`go vet ./...` 无输出、`GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build ./...` 通过、
   `go test -race -count=1 ./internal/tasks/ ./internal/taskscan/` 全绿。
6. NAS 复验（协调者部署 8092 后）：同 `POST /api/tasks/plan{input_directory:/video,preset_id:default,skip_scraped:true}`
   对照修复前 4.0s，目标 96 片 **≤1.5s 或 ≥2×**；本地同形夹具为 14.4×（详见 §7 口径说明）。

## 1. 分段基线（本机 Windows，110+ 片夹具，`JAVSP_TEST_STAT_DELAY_MS=2`）

夹具（`go/internal/tasks/scan_fixture_test.go::buildScanFixture`，确定性命名/内容，`/video` 形态每片独立目录）：
110 片普通影片按 `i%20` 混合 **complete 60% / preview 缺图 15% / new 10% / review 5%（坏 NFO）/ copy 5%（NFO 缺简介）/
deferred 5%（视频未来 mtime）**，另加 6 片 repair（media_index 里带可信 `cover_urls` 的 artwork、海报横图缺盘）、
2 组 multipart（`MVA-300-CD1/CD2`）、1 组同番号歧义（`MVA-400` + `MVA-400 (1)`）。
合计 **122 个视频 → 118 组 + 1 条歧义 decision = 119 个 decision**（complete 72 / copy 5 / deferred 5 / new 10 /
preview 15 / repair 6 / review 6）。media_index.db + tasks.db 真实建库（repair 6 片预置 media 行）。

分段（`go test ./internal/tasks -run TestScanStageProfile -v`，`JAVSP_SCAN_PROFILE=1`，单次观测）：

| 段 | 修复前 ms | 修复后 ms | fs ops 前 | fs ops 后 | 说明 |
| --- | ---: | ---: | ---: | ---: | --- |
| DiscoverVideos | 9,344.9 | **458.4** | 773（readdir 190 / entryinfo 582 / stat 1） | **313**（readdir 190 / entryinfo 122 / stat 1） | 目录遍历并发 + 只 stat 视频 |
| GroupVideos | 1.0 | 0.5 | 0 | 0 | 纯 CPU（分 P/身份正则），未改 |
| GuardGroups | 28,034.1 | **1,951.5** | 2,078 | 1,481 | 逐组 Classify 并发 + 去重 |
| ClassifyGroup(单片 complete) | 308.5 | **157.6** | 22（stat 8） | **15**（stat 2） | NFO 读 1 / 图 open 4 / 目录签名 |
| ClassifyGroups(plan 全量，串行调用) | 25,622.2 | 19,553.6 | 2,078（stat 800） | 1,481（stat 273） | 仅去重收益（benchmark 自身串行） |
| ClassifyGroups(cached=true) | 24,004.9 | 21,673.4 | 2,038 | 1,441 | 目录签名 + scan_cache 查询 |
| **PrepareTasks(plan，端到端)** | **36,158.0** | **2,631.6** | **2,970**（stat 920 / readdir 401 / entryinfo 1207 / readfile 103 / open 339） | **1,677**（stat 157 / readdir 401 / entryinfo 677 / readfile 103 / open 339） | gap plan 走的路径 |
| PrepareTasks(forced，普通分支) | （夹具含歧义组，串行直接否决） | 5,062.2 | — | 549 | 逐组 newScrapeTask 并发 |

说明：`JAVSP_TEST_STAT_DELAY_MS=2` 在 Windows 计时器粒度下实测约 **12ms/op**（sleep 地板），因此绝对 ms 被等比放大；
前后同口径，加速比有效。Linux/容器上每次 `stat`/`readdir`/`open` 为真实系统调用，本地夹具绝对 ms 会显著更小。

## 2. 修复前后对比（benchmark，110+ 片夹具，`-benchtime=1x -count=3` 中位）

| Benchmark | 修复前 | 修复后 | 加速 | fs ops 前 → 后 |
| --- | ---: | ---: | ---: | --- |
| `BenchmarkScanDiscoverVideos` | 11,099 ms | **644 ms** | **17.2×** | 773 → 313（entryinfo 582→122） |
| `BenchmarkScanGroupVideos` | 0.53 ms | 0.53 ms | 1.0× | 0 → 0 |
| `BenchmarkScanGuardGroups` | 29,996 ms | **2,897 ms** | **10.4×** | 2,078 → 1,481 |
| `BenchmarkScanClassifyGroup`（单片） | 325.9 ms | **223.7 ms** | 1.46× | 22 → 15（stat 8→2） |
| `BenchmarkScanClassifyGroups`（串行调用） | 29,686 ms | 22,900 ms | 1.30× | 2,078 → 1,481（stat 800→273） |
| `BenchmarkScanClassifyGroupsCached` | 31,571 ms | 22,247 ms | 1.42× | 2,038 → 1,441（stat 682→155） |
| **`BenchmarkScanPrepareTasksPlan`** | **45,913 ms** | **3,185 ms** | **14.4×** | 2,970 → 1,677（stat 920→157，entryinfo 1207→677） |
| **`BenchmarkScanPrepareTasksForced`** | **17,400 ms** | **1,031 ms** | **16.9×** | 1,127 → 549（stat 240 / readdir 189 / entryinfo 120） |

`BenchmarkScan*` 命令（两处 worktree 同命令，基准提交 = `f363023e`）：

```sh
cd go && JAVSP_TEST_STAT_DELAY_MS=2 go test ./internal/tasks -run '^$' -bench 'BenchmarkScan' -benchtime=1x -count=3
```

单片 `Classify` 只吃去重收益（1.46×，无并发可叠）；整批 `ClassifyGroups` benchmark 自身是串行循环，所以也只有去重收益
（1.30–1.42×，ops -44%/-29%）；真正的整批并发收益体现在 `GuardGroups`（10.4×）与端到端 `PrepareTasks`（14.4×）。

## 3. 并发设计

### 3.1 有界 worker pool（`go/internal/tasks/scanpool.go`）

- `scanWorkerLimit()` = `min(8, GOMAXPROCS*2)`，下限 1；`JAVSP_SCAN_WORKERS` 可覆盖（**诊断用**，`1` 复现 198 前串行扫描）。
  上限 8 是为了不给 FUSE/NAS 挂载点打满并发元数据请求（与 189-B10 的 4 分片、194 后台扫描的保守并发同一取向）。
- `runIndexed(n, workers, fn, deliver)`：`fn(i)` 并发执行，`deliver(i)` **严格按 index 顺序**交付——只要 `0..i` 都完成就立刻交付 `i`，
  所以 progress 回调（gap 任务的 `OnDecision` → 800ms 节流的 `gap_plan` 落盘）仍按组序流式推进，不是等全部跑完才一次性回调。
  `deliver` 返回 false 立刻停止交付；`done` 通道容量为 n，未消费的完成信号不会阻塞 worker，`wg.Wait()` 保证返回前所有 worker 结束
  （不留后台 goroutine、不与调用方的 `FlushIndex/FlushValidations` 竞争）。`workers<=1` 时直接串行循环（无 goroutine）。

### 3.2 `PrepareTasks`（`prepare.go`）

- `GuardGroups`（`incremental.go`）：逐组 `Classify` 并发；每组结果写入 `outcomes[idx]`，再用 group 序重建 `blocked`
  → `ReviewGuardMessage` 的条目顺序、8 条截断、`另有 N 组`、review/deferred 判定与串行完全一致（并发不改文案）。
- **skip_scraped 分支**：`ClassifyGroup(ctx, group, !PlanOnly, !PlanOnly)` 并发；`CopyPlotDecision` / `result.Decisions` 追加 /
  `OnDecision` / 按 state 生成子任务（`newScrapeTask` / `newCopyTask` / `newRepairTask` / `newPreviewTask`）/
  `DiscardPrepared` 全部在调用方 goroutine 按**组序**执行。错误：按组序第一个失败的组生效（`failErr`），
  与串行“跑到哪组失败”一致；该组之前已生成的 config 走 `DiscardPrepared`。
- **普通/强制分支**（`!SkipScraped && !PlanOnly`）：`newScrapeTask` 逐组并发（内部 `BuildTaskConfigFromSnapshot` 只读快照 + 写
  `data/task-config/<id>.yml` 独立文件，天然线程安全）；结果按组序收进 `Prepared`。错误时把“已并入 `Prepared` 的”与
  “并发已写出但尚未并入的”子任务 config 一起 `DiscardPrepared`，不留孤儿 yml。
- `PlanOnly && !SkipScraped` 保持“什么都不准备”（与串行同样的空转分支）。
- 接线：`Inspector` 仍是**单实例**跨 worker 共享（只读 config、`i.mu` 保护所有缓存 map、media/tasks DB 单连接串行），
  没有新增全局状态；`loadActivePaths` 改为在 `i.mu` 下计算，修掉并发 Classify 下 `activePaths/activeLoaded` 的竞态。

### 3.3 `DiscoverVideos`（`incremental.go`）

- `walkVideoDirs`：`sync.Cond` 工作队列 + `pending`（排队 + 在途目录数）控制循环终止；最多 `scanWorkerLimit()` 个 worker
  并行 `readdir` 与视频 `entry.Info`；目录入栈/出栈都在锁内更新计数，最后一个目录完成时唤醒所有等待者（无死锁/忙等）。
  根目录 `readdir` 失败仍返回 `无法读取输入目录: ...`；子目录失败仍跳过。
- `scanVideoDir`：**先按扩展名过滤再 `entry.Info()`**，只 stat 视频文件（原来对 jpg/nfo/txt 等每个条目都 lstat）；
  返回 `FileStat{Size,MtimeNS,CtimeNS}` 快照。
- `discoverVideosDetailed` 把快照交给 `PrepareTasks`：
  - `passesMinimumSizeKnown(p, min, cfg, stat)` 用快照做最小体积过滤，省掉 `PassesMinimumSize` 的逐片 `os.Stat`（122 次）；
  - `InspectorConfig.StatCache` 预置视频 stat，`Classify` 的 `i.stat(video)` 直接命中（省 118 次）；
  - `input_files` 分支同样带快照。
- 排序：先按小写路径，再以原始路径做 tie-break（原 `sort.Slice` 仅按小写，大小写仅异的同名文件顺序未定义；现在确定性）。

### 3.4 `Classify` 内部去重（`incremental.go` / `fs_*.go`）

| 点 | 修复前 | 修复后 |
| --- | --- | --- |
| `listing(folder)` | 对每个条目 `entry.Info()`（含子目录），并逐条加锁写 `stats` | 先 `entry.IsDir()`（dirent，无 syscall）跳过目录；只对 `SignatureSuffixes`（视频/nfo/图片）做 lstat；非签名后缀（字幕/txt）只列名；本目录 stats 一次性合并入 `i.stats` |
| `ValidateImage` | stat + open + 解码；调用方（preview 检查、`imageOk`）自己已 stat 过一次 | 拆成 `ValidateImage`(stat+`validateImageOpen`) 与 `validateImageOpen`；`imageOk`、preview 检查、`previewGap` 复用缓存/已有 stat，只 open（339 次 open 不变，省掉 339+ 次 stat） |
| `parseNFO` / `metadata` | stat(NFO) + `os.ReadFile` | 拆 `parseNFOSized(p, size)`；`Classify` 用 `listing` 缓存里的 NFO 尺寸（`metadataWithSize`），0 次额外 stat；`metadata(nfo)` 语义不变（别的调用点仍自己 stat） |
| `isWritable` | `os.Stat(dir)` + `access(W_OK)` | 先 `listing(folder)`（后面 `sharedFolder` 本来也要列目录，命中缓存零成本），成功即证明是目录 → `dirWritable(folder, knownDir)`：unix 只做 `access`（省 118 次目录 stat）；Windows 仍需 `FileInfo` 权限位，保留 stat |
| 缓存 | `listings/listingRecords/nfos/imageCache/sharedFolders/stats/writableCache/galleries/stills/fileStates/...` | 全部沿用并保持 `i.mu` 保护；同一目录被多个组/多片访问时只探一次 |

未改：`directorySignature` 的签名内容与排序、`scan_cache` scope/signature 字节、`Fingerprint`、`media_index.db`/`tasks.db`
schema 与 SQL、`decision` 字段、`CopyPlotDecision`/`SmartPlanFields`、`gap_plan` 计数与消息。

### 3.5 启动后后台预热（d）

- `taskscan.Service.WarmScanCache()`（`deps.go`）：`mediaIndex()`（打开 `media_index.db` + 建表/WAL pragma）+ 
  `tasks.LoadPresetConfigData(dataDir, vendorDir, "default")`（base.yml + 预设 YAML + crawler 扫描）。
- `wire.ServePlan` 在监听器绑定后与 `WarmOverview` 并列起后台 goroutine（`a.TaskScan != nil` 时），不阻塞 HTTP 就绪，
  ctx 取消即退；`mediaIndex` 的 `sync.Once` 保证只打开一次；全部失败被忽略（调用方按原逻辑降级）。
- **刻意不做目录预取**：输入目录只有请求到达才知道，且智能计划（gap 任务）/扫描本身都在后台任务里跑，
  预热只能消掉“首次建库 schema + YAML 解析”的固定开销（本机 ~10ms 量级）；扫描速度来自并发与去重。

## 4. 一致性证据

### 4.1 跨提交逐字节对比（canonical JSON）

`go/internal/tasks/scan_parity_test.go`（`JAVSP_SCAN_PARITY_OUT=<file>`）把固定路径夹具
（`%TEMP%/javsp-198-parity-fixture`）的全部确定性产物导出为 pretty JSON：
`discovered`（122 个视频路径有序）、`groups`（118 组，含 2 组多 P 顺序）、`ambiguous`（1 条歧义 decision）、
`guard`（review_guard 完整否决文案）、`decisions`（119 条 plan decision 全字段）、`forced_error`（强制扫描歧义否决文案）、
`forced_task`（单个 scrape 子任务去掉 id/created_at/batch_id/config_path 后的全部字段）。

```sh
# 基线 worktree（f363023e）与优化后分别执行
JAVSP_SCAN_PARITY_OUT=/tmp/x.json go test ./internal/tasks -run TestScanParityDump -count=1
```

| 版本 | bytes | sha256 |
| --- | ---: | --- |
| 修复前（`f363023e` worktree） | 341,670 | `29b8f1d5c10adb55a257a4c5350efefe1e2e9140d6c34479c1aba4a208d3c7f9` |
| 修复后（本提交） | 341,670 | `29b8f1d5c10adb55a257a4c5350efefe1e2e9140d6c34479c1aba4a208d3c7f9` |

`cmp` 结果：无差异（0 行）。

### 4.2 新增/更新的门禁测试

| 测试 | 断言 |
| --- | --- |
| `TestScanPlanParityAcrossWorkerCounts` | 同一夹具 `JAVSP_SCAN_WORKERS=1`（串行）vs `8`（池）：`DumpJSON(decisions)` 字节相同、`OnDecision` 流逐条相同且与 decision 顺序一致、`DiscoverVideos` 顺序相同、`GuardGroups` 文案相同 |
| `TestScanForcedPreparedParityAcrossWorkerCounts` | 强制分支串行 vs 池：子任务（去随机字段）JSON 相同、组序相同 |
| `TestScanPlanParallelSpeedup` | 8 片夹具 + 注入延迟：并发 `≤ 串行/2`（断言 ≥2×）且 decision 字节相同；本机实测 3.28s → 0.51s（**6.4×**） |
| `TestScanPlanFilesystemOpBudget` | 24 片夹具：`stat ≤ 4/组`、总 fs ops `≤ 22/组`（实测 13.9/组，stat 51/33 组）；`DiscoverVideos` 的 stat ≤ 视频数+4（只 stat 视频） |
| `TestInspectorConcurrentClassifySharedInspector` | 单 Inspector 被池并发调用且 `learn/batch` 写入打开：`go test -race` 覆盖内部缓存、media 写入、discovery 批写、`FlushIndex/FlushValidations` |
| `TestWarmScanCacheOpensMediaIndexAndPreset` | `WarmScanCache` 打开 media_index 且幂等（不重复打开） |
| `TestScanParityDump` + `TestScanStageProfile` | env 门（默认 skip）：跨提交 parity 产物 / 分段表 |

## 5. 测试与构建

本机（Windows amd64，Go 1.22.12，`go` 位于 `C:\Users\CRUZ\go-toolchain\go`）：

- `cd go && go test -count=1 ./...`：**23 个包全部 ok**（含 `tasks` 17.2s、`taskscan` 9.0s、`wire` 16.8s）。
- `cd go && go vet ./...`：无输出。
- `cd go && GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build ./...`：通过。
- `cd go && go test -race -count=1 ./internal/tasks/ ./internal/taskscan/`：ok（29.8s / 19.4s）。
  Windows 的 `-race` 需要 cgo + gcc，本机原无 gcc，临时在仓库外下载 w64devkit 2.12.1（`C:\Users\CRUZ\.cache\w64\w64devkit`）
  `CC=<...>/gcc.exe CGO_ENABLED=1` 运行；仓库内未引入任何工具链文件。

## 6. 口径与注意点

- 夹具注入的延迟是**每次 fs op 睡一次**（stat/readdir/目录条目 lstat/readFile/open/access 各自计数并计时），
  所以“ops 减少”与“并发重叠”两个收益是可分离的：§2 里 `ClassifyGroups`（benchmark 自身串行）只体现 ops 收益（1.30×），
  `PrepareTasksPlan`/`GuardGroups` 体现两者叠加（14.4×/10.4×）。
- `JAVSP_TEST_STAT_DELAY_MS`、`JAVSP_SCAN_PROFILE` 只在测试/benchmark 里生效；`JAVSP_SCAN_WORKERS` 是诊断旋钮
  （生产默认 `min(8, GOMAXPROCS*2)`，未设置时行为即 198 优化）。
- 语义级唯一差别（非正常路径）：视频 stat 采用发现阶段快照（省 1 次 stat），若视频在“发现 → 分类”之间被替换，
  分类看到的是发现时刻的 size/mtime；`learn=true` 路径末尾仍有 `os.Stat(video)` 复核并在变化时返回
  `deferred`（原文案），所以不会被误学进 media 索引。
- `discoverVideosDetailed` 的排序对“仅大小写不同”的路径加了 tie-break（原不稳定排序）；实际库中不出现，且更确定。
- 错误路径：并发下后续组会先被算完（可能多写若干 media/learn 记录），但返回的错误与串行一致，且所有已生成的 task-config
  都被 `DiscardPrepared`；正常路径无差别。

## 7. 待协调者（NAS 8092 复验）

1. 用本分支 `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build` 出的二进制替换 8092 `/app/javsp-go`，重启容器（保留 go-preview-data）。
2. 冷启动后立刻（与修复前同口径、同 `/video` 96 片）执行：
   `POST /api/tasks/plan{"input_directory":"/video","preset_id":"default","skip_scraped":true}`
   轮询 `GET /api/tasks/{id}` 到 `gap_plan.phase == "done"` 记耗时；对照修复前 **4.0s**，目标 **≤1.5s 或 ≥2×**。
   预期：fs 操作数降到约 56%（2,970→1,677 同形推算 96 片 ≈1,350 次）再叠加 8 路并发 → 若 FUSE 元数据并发不被单连接串行化，
   应显著优于 2×；若 fnos FUSE 对并行 stat 有全局串行化，下限仍是 ops 收益（约 1.4–1.8×）。
3. 复验 `gap_plan` 字段/消息/计数与修复前一致（`checked/items_total/counts/gap_counts/gap_total/created/
   skipped_complete/skipped_attention/message` + `items[]` 顺序），以及 `/api/tasks/plan` 仍 202 立即返回（扫描在后台）。
4. 可选：`JAVSP_SCAN_WORKERS=1` 启动同二进制再测一次，即得“同机同二进制 A/B”的纯并发加速比（预期 3–6×）；
   `JAVSP_SCAN_WORKERS=12` 可试探 FUSE 并发上限（默认 8）。