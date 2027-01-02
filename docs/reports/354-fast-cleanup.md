# 354 · 清理失败任务备份不再整片读两份 5GB

基线 `7f3f7af5`（已 `git fetch origin main` 核对等同，含 351/352），独立 worktree，只改 `go/internal/videorepair/{pipeline,manager}.go`、前端 cleaning 阶段展示、测试与报告。未 push、未部署、未接触生产/真实原片。

## 问题与原因

- 351 清理失败任务残留备份时，`cleanupJob` 对 failed/interrupted/cancelled + `backup_ready`（原片未替换，`phase=="backup_ready"` 且 target 摘要 == `OriginalSHA256`）仍先 `hashLockedSource` 读完整目标（5GB），再 `HashWorkFile` 读完整备份（5GB），最后才删除；低优先级磁盘 I/O 需要几分钟。
- 截图的“原子替换 0% · 总进度 93%”来自旧阶段残留：`cleanup` 动作只把 `status` 改成 `cleaning`，DB 里的 `stage` 仍是失败时的 `replacing`（`stageOverall("replacing", 0) = 93`）；`cleanupJob` 直到两次整片摘要之后才写 `stage=cleaning`。前端按 `stageLabel(job.stage) + stage_pct + overall_pct` 渲染，于是整段等待时间都显示旧标签。

## 元数据快路径（`cleanupFastPathEligible`）

仅当全部条件成立时跳过两次整片 SHA 读取：

1. `CommitRecord.Phase == "backup_ready"` 且 `BackupState == "ready"`（原片从未进入替换；`rolled_back`、`verified_installed`、`installed`、`needs_attention`、`cleanup_unknown` 等一律不启用）。
2. `OriginalSHA256` 为 64 位小写 hex，且 `OriginalMeta.SHA256` 与 `BackupMeta.SHA256` 都等于它（账本摘要绑定）。
3. 当前目标三份快照完全一致：`Resolve` 返回的 `Stat`、`StatTarget` 的 `FileMeta`、`OriginalMeta`、计划快照 `Plan.SourceStat` 的 `dev/ino/size/mtime_ns/ctime_ns/mode/uid/gid/nlink` 逐字段相等。
4. 备份 `StatWorkFile("original.bak")` 与 `BackupMeta` 的同一组字段逐字段相等（忽略仅账本携带的 SHA 字段）。
5. Linux 生产严格模式额外要求：原片/备份 `dev/ino/ctime/mtime/nlink` 非零；备份与目标同设备、独立 inode（`ino != 0 && ino != target.ino`）、`nlink == 1`、普通文件、`mode&07777 == 0600`、`uid == euid`（与既有 `privateBackup` 同规则）。非 Linux 仅用于隔离测试沙盒，只校验 size 与“不得与 target 同 inode”，不改变生产判定。

满足后仍然走原来的删除与记账链路，不跳过任何一步：`VerifyParent`（`fstatat` 复核目标身份）→ 写入 `cleanup_intent`（`phase/backup_state/cleanup_intent_at`）→ `DeleteBackup`（`fstatat` 再次核对 dev/ino/size/mtime/ctime/nlink、拒绝与目标同 inode、`unlinkat` + 工作目录 `fsync` + 删除后不存在验证）→ 写入 `cleaned/deleted/deleted_at/cleanup_code` → 事件 `cleanup/deleted` → 原有 `finishJob` 状态映射（failed/interrupted/cancelled/rolled_back 语义不变，清理失败任务不会被误报为修复成功）。

## 安全回退

任一字段不匹配、缺失（空/零值）、`ctime/size/mtime` 变化、备份与目标同 inode、备份非 0600/非单链接/非当前用户、`OriginalMeta`/`BackupMeta` 缺摘要、`Plan.SourceStat` 缺失、非 `backup_ready`/已替换/`needs_attention`/`cleanup_unknown` 等：`cleanupFastPathEligible` 返回 false，`cleanupJob` 完整走原有的“目标全片 SHA + 身份复核 → 已替换成品走 `verifyOfficialTarget` 全片复核 → 备份全片 SHA + `privateBackup`”路径或按原规则拒绝；失败/不可确认仍保留备份与原片，错误文案保持原固定文案（不泄露路径/摘要）。删除前 `DeleteBackup` 的第二次身份核对也会拦截快路径判定后的任何外部改动。

## UI / 阶段

- `manager.go` 的 `cleanup` 动作在写入 `status=cleaning` 的同一次 CAS 中写入 `stage=cleaning, stage_done=0, stage_total=0`；`cleanupJob` 一开始也立即发布 `cleaning` 阶段，不再等摘要。
- `frontend/src/video-repair.ts` 新增 `isUnmeasuredStage`/`progressLabel`：`cleaning` 固定显示“清理备份中…”，正常阶段仍显示 `阶段 42% · 总进度约 52%`。`RepairCenter` 对 `cleaning` 用不确定进度条并隐藏无意义的“预计剩余”，其它阶段进度展示不变。
- 保留 352 单列工作台结构、351 `allowed_actions` 驱动的清理按钮与二次确认，不重设计、不改接口。

## 验证与证据

Windows 本机；Go 1.22.12；前端 `npm ci` 后 Vite 实际产物；Playwright Chromium + 隔离路由夹具（未连接生产）。

| 检查 | 结果 |
| --- | --- |
| `go test -count=1 ./internal/videorepair` | 通过。新增 `cleanup_fast_test.go`：1 MiB 夹具 + 真实 SQLite 提交。未替换 failed+`backup_ready` 快路径：注入的 `cleanupHashSource`/`hashWorkFile` 一旦被调用即失败且计数为 0，备份删除、`cleanup_intent` 落库后再删、`cleaned/deleted`、事件 `cleanup/deleted`、原片字节不变、任务回到 failed 且保留原错误码与“临时原片备份已清理”文案；`cleanup` 动作后 `JobDetail` 投影 `stage=cleaning, stage_pct=0, overall_pct=99`。 |
| 同上 | 通过。`TestCleanupFastPathEligibleRules` 表驱动逐项证明：phase 非 `backup_ready`、backup_state 非 ready、SHA 缺失/不匹配、target meta/stat 的 dev/ino/size/mtime/ctime/mode/uid/gid/nlink 任一变、`Plan.SourceStat` 缺失/变化、backup meta/now 任一变、同 inode、非 0600、nlink>1、非 euid、严格模式字段缺失，全部不快删；同 inode 在沙盒模式也拒绝；沙盒宽松仅限 POSIX 字段存在性。 |
| 同上 | 通过。`TestCleanupFastPathRefusesChangedFiles` 真实文件篡改 target mtime/size、backup size/content：快路径拒绝并回退整片摘要（读计数 >0），按原规则落到 `needs_attention`/`cleanup_failed`，原片与备份保留。`TestCleanupReplacedJobStillHashesAndVerifies`：`verified_installed` 已替换成品仍整片读目标并进入 `verifyOfficialTarget` 复核门禁（复核未通过→`cleanup_failed`，备份与原片不变）。`TestCleanupFastPathRefusesLinuxIdentityChange`（新 inode、备份 chmod 0644）在 Windows 跳过，仅交叉编译。 |
| `go test -count=1 ./internal/wire`、`go vet ./internal/videorepair` | 通过；含既有 351/343/352 清理/清表/流水线测试。 |
| `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go test -c ./internal/videorepair` | 通过（仅交叉编译，未在 Linux 运行）。 |
| `cd frontend`：`npm test`、`npm run typecheck`、`npm run build` | 通过，313/313；含 cleaning 阶段标签/进度文案与普通阶段不回归断言。 |
| `node tests/next_repair_clear_browser.cjs`（`GO=...`） | 通过。新增 390 dark cleaning 夹具：显示“清理中”“清理备份中…”，不出现“原子替换/总进度约/预计剩余”，进度条为不确定态（无 value）；原 343 清表、351 清理按钮/确认/刷新、键盘/触控/对比度/无横向溢出全部保持。截图：[cleaning-dark-390.png](354-fast-cleanup/cleaning-dark-390.png)。 |

**跳过 / 未验证**：`node tests/next_repair_browser.cjs` 因本机缺少 `mkvmerge`（夹具 `scripts/next_go_repair_fixture.py` 失败）未运行；未在 Linux 实机执行 strict 路径与 POSIX 身份测试（仅交叉编译，`gofmt` 以 LF 核对无差异）；未验证真实 5GB 备份在 fnOS 上的耗时、断电恢复或生产 NAS；Windows 沙盒无法观测 inode/ctime/0600，相关规则由严格模式纯函数单测覆盖。未 push、未部署、未改生产。

## 改动文件

- `go/internal/videorepair/pipeline.go`：`sameMetaExact`、`isSHA256Hex`、`cleanupBackupPrivate`、`cleanupFastPathEligible`、`cleanupJob` 快路径 + 回退 + 提前发布 cleaning 阶段。
- `go/internal/videorepair/manager.go`：`cleanupHashSource` 测试注入点；`cleanup` 动作同时写入 `stage=cleaning`。
- `go/internal/videorepair/cleanup_fast_test.go`：新增 Go 单测/集成测试。
- `frontend/src/video-repair.ts`、`frontend/src/features/repair/RepairCenter.tsx`：cleaning 非测量阶段展示。
- `frontend/tests/video-repair.test.ts`、`tests/next_repair_clear_browser.cjs`：前端单测与浏览器断言/截图。
