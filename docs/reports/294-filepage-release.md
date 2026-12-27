# 294｜预览私有帧读后删除，gap 图片头可选限制预读

**未证明空闲 `memory.current` 下降，不能据此承诺 150 MiB。** `git fetch origin main` 后核对独立工作树 HEAD 与 origin/main 同为 `041b14a6`。本次只做本地代码、隔离 fixture 和测试；未推送、部署或访问生产环境。

## 能回收什么

- #293 的 310–400 MiB 高位窗口有约 238 MiB file、116 MiB anon，但全量空闲代理 P50 已是 144.1 MiB。要把高位压到 150 需净降 160–250 MiB。启动附近曾出现约 225–237 MiB file，部分以 active 为主；gap 子任务前另有约 65–71 MiB 台阶。两者不能相加，也没有逐文件归因。即使消除整段 71 MiB 增量，310 仍有 239 MiB。不能拿 `current-inactive_file` 当实际计费。
- #291 已观察到旧版预览批处理时 file 下降；不是漏清理。原 `filepages/release_linux.go:20–36` 打开路径后给 `(fd,0,0,DONTNEED)`，覆盖整个文件。允许目录、扩展名和瞬时 `/proc` 检查都不能证明私有：包括无打开者的热页、其他命名空间和稍后复用。**停用这条原片路径可能提高预览/剧照峰值及后续空闲计费**，不能假定私有帧收益能抵消。未改变独立的 browser 会话清理，本报告不为其归属做背书。
- `taskscan/gap.go:637–643` → `tasks/prepare.go:491–496,536–556` → `tasks/incremental.go:170–190,746–764,920,1014`：检查发现、索引、校验缓存、NFO、图片头和预览；未发现可安全逐出的私有大文件。共享库、数据库及 WAL、配置、NFO、原片、用户图、已发布图片/预览、回滚备份、其他任务文件都不做主动驱逐。不改权限、不操作全局或 cgroup 回收、不强制 GC。

## 实现（行号相对 go/internal）

1. `artwork/pagerelease.go:25–40` → `filepages/release.go:41–45`。保留 artwork 批次、失败、成功、图片编辑/重试的 `file_release` 标记，但只传候选数，不解析、重开或建议驱逐这些路径。`reason=ownership_unverified`、`skipped` 为候选数，`attempted/released/bytes` 均为零；不再输出该标记的 cgroup 前后窗，仍有预览开始/结束及 memmon 采样。旧 `filepages.Release` 保留兼容，本次检查无生产调用方；测试替换 Linux syscall，不实际丢缓存。不能用历史 released 或 bytes 推算已回收量。
2. `artwork/preview.go:986–1000,1049,1091–1128,1183,1222–1239`、`imaging/collage.go:480–522`、`imaging/decode.go:25–30`。每个任务单独 MkdirTemp，按序号和尝试号产生帧。FFmpeg、筛选、去重结束后才拼图；同步读完、关闭及解码成功后，在该路径最后一次消费时只删除本任务临时目录直属的已接受 JPEG，最多 40 次。其他 Compose 调用没有删除回调。未读、拒绝、删除失败、超时或取消仍走既有 defer RemoveAll；剧照需安装和回滚，不提前删。其他打开句柄仍由内核管理，unlink 不保证立即回收，也不为即将删除的脏文件强制写回。`JAVSP_PREVIEW_EARLY_UNLINK=0` 可恢复末尾清理时序，不能恢复共享驱逐。`preview_frame_cleanup` 仅记录 `frames`（删除成功数）、`failed`；经 `wire/app.go:519`、`memmon/oplog.go:34,250–290`。无新增路径日志。
3. `tasks/header_hint.go:10–20`、`header_hint_linux.go:10–18`、`header_hint_other.go:7`、`prepare.go:496`。仅 Linux 且显式 `JAVSP_GAP_RANDOM_READ=1`，只在 `PlanOnly && SkipScraped`（当前仅 gap）对 Inspector 打开的图片头描述符首次读前给 `(fd,0,0,FADV_RANDOM)`。这是该 open file description 的预读策略，**不是**区间驱逐，也不限制解码读取所需字节；公共 ValidateImage、NFO、视频和普通整理不变。每计划原子计数共享 4096 次上限，失败消耗额度、不重试、不影响校验；非 Linux、默认或设置 0 均关闭。文件系统可忽略，长头或网络盘可能增加往返，因此先做对照。仅能减少实际未使用的预读页；已缓存页无直接收益。

## 本地证据和缺口

Windows amd64，Go 1.26.12，GOPROXY=off。`go/` 执行：

```sh
go test ./internal/{filepages,memmon,tasks,imaging,artwork,taskscan,wire} -run 'Test(PrivateFrame|GapHeader|Release|Preview|Stills|Compose|GapPlan|CreateGapPlan|PrepareTasks|Burst|Writer|MemoryMonitor|OnTaskFinish|AuxiliaryPreview|ScanConcurrency|ValidateImage|Inspector)' -count=1 -json
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go test -exec=true ./internal/{filepages,tasks,artwork,taskscan,imaging,memmon,wire} -run '^$' -count=1
```

- 第一条 95 个顶层测试通过（依序 3/8/12/6/33/21/12）。`artwork/private_frames_test.go:13–90` 覆盖重复路径最后读取、另一目录同名文件保护、输出逐字节相同、关闭开关、部分解码失败不删未读文件；40 张 320×180 中性色块帧从拼图前逻辑 **62,180 B 到拼图后 0 B**。这只是提前消失的文件，不是 RSS/file/current；原实现任务返回后也删除，所以这批帧对正常结束后稳态的预期新增节约约 **0**。`preview_*test.go` 另验证 40 帧五批跳过、编码失败及取消。`tasks/header_hint_test.go` 以 12 个并发读者、2 次预算注入拒绝，验证读前位置、缺失文件、禁用及无平台实现。`filepages` 覆盖保护路径和非 Linux 降级。
- 第二条仅交叉编译七包测试二进制，`-exec=true` 不执行 Linux 测试。`filepages/release_linux_test.go` 的旧 DONTNEED 参数、部分失败及跳过零调用，`tasks/header_hint_linux_test.go` 的 RANDOM 参数及 EPERM 为 mock，未在 Linux 运行。本机无 Docker 和可用 WSL；未测 Linux 驻留、内核建议效果、延迟、race、全量套件或生产基线。
- 根目录 `python -m unittest tests.test_browser_release.{CgroupSnapshotTests,SessionProcessDiscoveryTests,CandidateCollectionTests,ReleasePagesTests}` 14 项通过；`frontend/` 用 Node 24 `node --experimental-strip-types --disable-warning=ExperimentalWarning --test tests/film-preview.test.ts tests/artwork-version.test.ts` 18 项通过。

## 上线前验收

先在独立 Linux 叶 cgroup、同文件系统中用中性文件集，分别重放只启动、只 gap、预览/剧照、图片编辑；基线与新版交错至少五轮，冷/热分开，新版独立切换两开关。每秒采 current、file、active/inactive、anon、峰值、refault、swap、PSI、读字节及延迟，结束后 30/120/300/900 秒复查；有条件按类别聚合 cachestat，不记录路径。核对结果、帧数、取消和失败一致；比较 5–15 分钟原始 current P50/P95、≤150 比例、下轮首次访问与重复检查 P95。若峰值/压力、回读或延迟恶化，或仅短暂下降，不推广；关闭实验开关不能抵消原片驱逐策略变化，须单独评估，不能用全局清缓存补偿。
