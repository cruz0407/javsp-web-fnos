# 356 · 修复替换后复验 SOURCE_CHANGED 误判 + 已安装 needs_attention 自动对账（含 357 快速校验后按策略自动清理备份、356 追加预览绑定）

- 基线：`main` `5b43de5e`（已 fetch 核对，含 354/355）；独立 worktree `postverify-reconcile`；未 push、未部署、未动生产或真实原片。
- 范围：`go/internal/videorepair/{pipeline,files,files_linux,files_stub,manager}.go`、`go/internal/artwork/preview.go`、`go/internal/wire/videorepair.go` 及对应测试；未改 self-update、清理/恢复 API 语义、队列/权限/原子替换机制。

## 问题与根因（用户实例 `j_7aef09792541b4e0` / HMN-446）

现场证据：预检→抽流→重建→回封→快速校验 passed→备份 reflink/ready→原子替换 installed→`post_verify started`→`post_verify SOURCE_CHANGED`，`status=needs_attention`、`error_detail=已替换，复验未完成，原片备份仍在`；commit `phase=installed, backup_state=ready`；`output_meta ino=1106014 size=5398579717`，`original_meta ino=837186`，`backup_meta ino=1106027`；原路径已是修复候选，备份 5.0GB 完好。

代码追踪结论（具体字段）：

- `postReplace` 的**第一道身份校验已通过**：`StatTarget` 与 `outputMeta` 的 `sameReplacedIdentity`（dev/ino/size/mtime）+ `mode/uid/gid` + `targetSrc.xattrs == work.Source.xattrs` 均一致；若此处失败，错误文案是「正式路径身份与已安装候选不一致」，与现场不符。
- 失败发生在随后的 `m.fs.VerifyParent(targetSrc)`：`files_linux.go` 用 `Fstatat(parentFD, BaseName)` 与 `Resolve` 时抓取的 `src.Stat` 做**完整 `sourceStatFromUnix` 全等比较**，其中包含 **`CTimeNS`**（`atime` 未入 `SourceStat`）。
- `Resolve` 之后到 `VerifyParent` 之间只有只读动作：`Fstatat`、`QuickCheck/ffprobe` 经继承 fd（`/proc/self/fd/3`）读取 moov/元数据、`fadvise(DONTNEED)`、`Flush`；仓内代码没有对已安装 inode 做 chmod/chown/xattr/写/rename 的路径。因此唯一可能变化的字段是 **ctime**（读取导致的元数据刷新，例如 fnOS trim ACL/厂商钩子首次访问新 inode，或 attrs 恢复后首次读取触发内核/守护进程刷新）。`dev/ino/size/mtime/mode/uid/gid/nlink` 与 xattrs 在 `postReplace` 首检和最终报告中都一致。
- 同盘的备份 `original.bak` 在发布后未被读取，因此其 ctime 仍与 `backup_meta` 一致；问题仅出现在“替换后第一次被读取”的新 inode 上。
- 另一后果：`recoverCommit` 对 `status=needs_attention` 且 phase 非 `cleanup_intent/restore_intent` 一律早退，导致已正确安装、备份完好的 commit 永远停在 needs_attention，只能人工恢复+重建。

本地无法在真实 fnOS 上复现 trim ACL 行为；Linux 单测用“设置再移除一个允许的 `user.*` xattr”精确模拟“仅 ctime 变化、其余字段与 xattr 集合不变”的读取后元数据刷新。

## 改动

### 1. 已安装路径复验容忍读取导致的 ctime/atime 变化（不放宽安全字段）

- `files.go` 新增 `sameInstalledFileMeta(actual, expected FileMeta)`：严格比较 `dev/ino/size/mtime/mode/uid/gid/nlink`，**仅排除 `CTimeNS`**；`sameMetaExact`、`sameReplacedIdentity`、`VerifyParent`、`atomicReplace` 内检查保持不变。
- 新增 `privateInstalledBackup(meta, target SourceStat)`：校验备份是 0600、单链接、独立 inode、与目标同设备的私有副本（不比较大小，原片与修复品大小本就不同）。
- `fsOps` 新增 `verifyInstalledParent`，`FileSystem.VerifyInstalledParent(src)` 暴露给管线：
  - Linux：`Fstatat(parentFD, BaseName)` 比 `sameInstalledFileMeta`（稳定字段全严格）+ **从锁定 fd 重新读取 xattrs/ACL 与 Resolve 快照 `matchXattrs(src.fd, src.xattrs)` 逐字节比较** + 父目录 dev/ino 检查。ctime 单独变化不再导致 SOURCE_CHANGED，但任何 xattr/ACL、mode、uid/gid、nlink、尺寸、mtime、dev/ino 变化仍被拒绝（xattr 探测不能靠 ctime 反推，所以重读校验）。
  - 非 Linux 测试沙箱：按 `statFromInfo` 暴露的全部字段做同样的稳定字段全等比较。
- `postReplace`：首检改为 `sameInstalledFileMeta(targetMeta, outputMeta)` + xattr 快照比对（多了 nlink 严格性）；QuickCheck 后用 `verifyInstalledAfterRead`（`VerifyInstalledParent` + 重新 `StatTarget` 同时与 `outputMeta`、`targetMeta` 稳定字段全等）确认正式路径仍绑定已安装 output。
- 保持原错误码与固定文案：身份不符仍是 `SOURCE_CHANGED`/「正式路径身份与已安装候选不一致，原片备份仍在」或「已替换，复验未完成，原片备份仍在」；`isExplicitOutputError` 触发的 `rollbackAfterFailure` 语义不变，身份类错误仍走 needs_attention 保留备份、不误触发回滚。
- pre-replace 源保护未放宽：`runJob` 的三处 `VerifyParent(src)`、`atomicReplace` 内 `verifyParent`、`cleanupJob` 末尾 `VerifyParent(targetSrc)` 均保持原严格全字段比较（包含 ctime）。

### 2. 启动恢复：已安装 needs_attention 的安全只读对账

- `recoverCommit` 不再对 `needs_attention` 的 `installed/post_verified/verified_installed` 一律早退；其余 phase（`backup_ready`/`prepared`/`cleanup_unknown`/`needs_attention` 等）早退逻辑不变，`cleanup_intent`/`restore_intent` 沿用原逻辑。
- 新增 `reconcileInstalledCommit` + `installedEvidence`：不重建、不替换、不恢复，只读校验并需全部满足才推进：
  1. `commit.BackupState == "ready"`；
  2. 锁定目标的整片摘要 `== commit.OutputSHA256`（且合法 SHA-256）；
  3. `OutputMeta` 存在且 `StatTarget` 的稳定字段（dev/ino/size/mtime/mode/uid/gid/nlink，ctl 容忍）与之一致；
  4. 备份 `original.bak` 存在、摘要 `== commit.OriginalSHA256`（且 `BackupMeta.SHA256` 一致）、`BackupMeta` 稳定字段一致、0600 私有独立 inode 且与目标不同 inode；
  5. `PlanJSON` 可解析；
  6. 只读 `QuickCheck(plan, target)` 通过且证据完整（`Passed && CheckVersion==CurrentCheckVersion && StructureOK && CandidateHasCtts && CttsHasNonzero && AudioParamsOK && CandidateSize==目标大小`）。
- 通过后 `finishRecoveredInstalled`：写 `phase=verified_installed`、`checks_json`、`postchecked_at`、`check_version=CurrentCheckVersion`；`refreshCompatibility`（要求 Analyze `state=ok`、`!MissingCtts`、`!Risk`、size/mtime 与目标一致、别名包含本片 ID）；随后按策略决定清理（见 §3），`require_playback=true` 时保留备份并置 `success_retained`；不提供新的危险 `allowed_action`。
- 失败处理：确定性的证据不符（目标/备份摘要或身份不符、QuickCheck 明确内容失败/证据不完整、plan/记录缺失、用户已手动恢复原片）→ 保持 `needs_attention`，**不覆盖原有 `error_code/error_detail`**，将 commit phase 收敛为 `needs_attention` 停止重复整片复验，记录 `post_verify/reconcile_rejected` 事件与恢复提示；仅环境/工具类失败（`TOOLS_UNAVAILABLE` 等非明确内容错误）→ 保持 phase 与审计不变，记录 `post_verify/reconcile_deferred`，下次启动可重试；备份非 ready → `reconcile_skipped`。任一失败均不动目标与原片备份。
- 普通（非 needs_attention）`replace_intent/installed/post_verified/verified_installed` 恢复分支复用同一 `installedEvidence` + `finishRecoveredInstalled`，使 `replace_intent` 已切换场景也走同一策略清理；`target==OriginalSHA256` 的“未切换”分支不变。
- 351/354：`cleanupJob` 未改（failed 未替换清理快路径语义不变）；`clear`/`restore`/`cleanup` 动作与状态机未改。

### 3. 357：快速校验通过 + 策略允许 → 走现有 intent 清理路径自动删除备份

`cleanupDecision` 的删除门禁调整（仍先写 `cleanup_intent` 再 `DeleteBackup`，`DeleteBackup` 自身再核验 dev/ino/size/mtime/ctime/nlink=1/非同一 inode + unlink + fsync + 复核不存在，最后 `cleaned/deleted` 记账）：

- 证据：`Checks` 必须同 `CurrentCheckVersion`。接受“全片解码证据”（原条件：`!Quick && Passed && VideoPayloadOK && AudioPayloadOK && DecodedFrames>0`）**或**“完整快速证据”（`Quick && Passed && StructureOK && CandidateHasCtts && CttsHasNonzero && AudioParamsOK && CandidateSize>0 && CandidateSize==目标大小`）；不再要求全片解码或第二次 5GB 整片哈希。
- 记账一致性：`phase=verified_installed && postchecked_at!="" && check_version==CurrentCheckVersion` 且 `output_sha256/original_sha256` 均为合法 SHA-256。
- 策略：`batch.PolicySnapshot.auto_delete_verified_backup` 与当前策略**同时**为 true；`require_playback=true` 在 `postReplace`/恢复收尾处就先行返回（`awaiting_playback` 或 `success_retained`），不会进入清理。
- 身份复核（写 intent 前）：`StatTarget` 与 `outputMeta` 稳定字段全等、`VerifyInstalledParent`（xattr 重读，仅容忍 ctime）、备份稳定字段 + ctime 与 `BackupMeta` 一致且 `privateInstalledBackup`（0600/单链接/独立 inode）、备份与目标不同 inode、任务无 cancel/pause 位。
- 任一不满足 → `success_retained` 并保留备份（取消/暂停/身份不符/备份不符/证据不完整或过旧版本/策略关闭）。
- 启动恢复对账成功（`finishRecoveredInstalled`）同样进入 `cleanupDecision`：策略允许则自动清理并 `success`，否则 `success_retained`；刷新失败保持 `refresh_pending` 保留备份。

### 4. 356 追加：修复替换后已生成的 `preview.jpg` 不误判 missing

- `artwork.Service.ReconcileRepairedVideoPreviewSource(videoPath, size, mtimeNS) int`：扫描 `data/preview-cache/state/*.json`，仅当
  - `version == previewStateVersion`、`status == "done"`、`owner == "generated"`；
  - `source.path` 正是本次修复的正式视频路径；
  - `previewOwned(state, target)`（target 存在且 `output_digest` 与磁盘上 `preview.jpg` 逐字节摘要一致）；
  - 当前视频 `stat` 的 size/mtime 与调用方传入的已验证目标身份一致；
  时，在既有 per-task 锁内只把 `source` 更新为 `{path, size, mtime_ns}`（保留 `target/output_digest/owner/status/frames/columns/task_fingerprint`），不重新抽帧、不删除/不修改 `preview.jpg`。
- 手动 preview（无 state / `owner != generated`）、未知状态、`status != done`、`preview.jpg` 被外部替换导致摘要不符、source 路径不符、期望身份过期 → 完全不改 state 与图片，沿用原逻辑；普通外部改片（未经修复对账）仍按 `source` 不一致返回 missing。`task_fingerprint` 保持不变（原位替换不改变任务字段；若确实不一致仍显示 missing，不放宽）。
- 接入：`videorepair.Deps.ReconcilePreview` → `wire.App.repairReconcilePreview` → artwork 方法；在 `postReplace`（refresh 成功后、播放确认门之前）、`finalizeInstalled`（refresh 成功后）、`finishRecoveredInstalled`（恢复/对账 refresh 成功后）以 best-effort 调用，失败不影响修复结果。
- 兼容缓存：`refreshCompatibility` 强制重新 Analyze 并要求 `state=ok && !MissingCtts && !Risk` 且 size/mtime/别名一致（恢复对账也统一走该路径），因此 refresh 后 ctts 风险告警消失；refresh 失败不会误报成功。

## 测试

新增/更新：

- `go/internal/videorepair/reconcile_postverify_test.go`
  - `TestSameInstalledFileMetaToleranceAndRejection`：仅 ctime 变化 → 通过；dev/ino/size/mtime/mode/uid/gid/nlink 任一变化 → 拒绝；`sameMetaExact` 仍对 ctime 严格。
  - `TestPostReplaceToleratesReadCtimeAndAutoDeletesBackup`：沙箱真实文件事务 + 假 QuickCheck；QuickCheck 期间 ctime 推进 + 策略开启 → `success_retained` 之前的旧语义改为 `success`、`cleaned/deleted`、备份删除、工作目录可释放、预览 hook 以已验证目标身份调用、事件审计齐全。
  - `TestPostReplacePolicyOffPlaybackAndFailuresRetainBackup`：策略关闭保留；`require_playback=true` → `awaiting_playback` 保留；refresh 失败 → `refresh_pending` 保留且不重绑预览；备份身份不符 → `success_retained` 不删除；QuickCheck 后目标 mtime 真变化 → `needs_attention/SOURCE_CHANGED` 固定文案、不删除、不改写目标、commit 仍 `installed`；显式输出错误（`DECODE_ERROR`）仍回滚为 `rolled_back` 且原片字节恢复、备份保留。
  - `TestCleanupDecisionQuickEvidenceGates`：完整 quick 证据 + 策略 → 删除；`Passed=false`/缺 `StructureOK`/缺 `CttsHasNonzero`/大小不符/旧 `CheckVersion`/不可解析证据 → 保留。
  - `TestRecoverNeedsAttentionInstalledReconcilesAndCleans`：`installed/post_verified/verified_installed` + `needs_attention(SOURCE_CHANGED)` → 对账 `success`、`cleaned/deleted`、备份删除、目标不动、`quick/refresh/delete` 各 1 次、备份整片哈希仅 1 次、预览重绑、`post_verify/reconciled` + `cleanup/deleted` 事件。
  - `TestRecoverNeedsAttentionInstalledPolicyRetainsOrDefers`：策略关闭 → `success_retained` 保留备份；`require_playback=true` → 保留；refresh 失败 → `refresh_pending` 保留；工具瞬时不可用 → 保持原 `SOURCE_CHANGED` 审计且 phase 仍 `installed`（可重试），工具恢复后再次启动成功对账。
  - `TestRecoverNeedsAttentionInstalledRejectsInsufficientEvidence`：备份缺失、备份摘要不符、目标摘要变化、目标 mtime 变化、用户已手动恢复原片、QuickCheck 明确失败、QuickCheck 证据不完整 → 全部保持 `needs_attention` 与原 `SOURCE_CHANGED` 文案、目标/备份字节不动、`backup_state=ready`、不删除、不重绑预览。
  - `TestRecoverNeedsAttentionOtherPhasesStillEarlyReturn`：`backup_ready/prepared/cleanup_unknown/needs_attention` 的 needs_attention 任务不触发对账。
- `go/internal/videorepair/files_linux_test.go`（Linux 专测，新增 `TestLinuxFSVerifyInstalledParentToleratesReadCtimeOnly`）：真实 inode 上 set+remove xattr 使**仅 ctime**推进 → 严格 `VerifyParent` 仍报 `SOURCE_CHANGED`，`VerifyInstalledParent` 通过；随后 chmod（mode）、新增 xattr、mtime 修改分别被 `VerifyInstalledParent` 拒绝。
- `go/internal/videorepair/reflink_linux_test.go`：`TestReflinkDeleteGate` 改为真实 ledger/元数据夹具的四场景（全片证据删除、完整 quick 证据按 357 删除、不完整 quick 证据保留、策略关闭保留）。
- `go/internal/videorepair/manager_test.go`（真实工具集成测试，语义随 357 更新）：`TestManagerQuickCheckAutoDeletesBackupWhenPolicyAllows`（原 `...RetainsDespiteAutoDelete`）：quick + auto_delete=true + require_playback=false → `success`、`cleaned/deleted`、备份物理删除、目标已修复、`refreshCalls>0`；`TestManagerRefreshFailureKeepsBackup`：refresh 失败阶段保留备份，恢复后按策略清理并 `success`。
- `go/internal/wire/videorepair_test.go`（集成流程）：按 357 更新期望为 `success` + backup `deleted`（原 `success_retained` + `ready`）。
- `go/internal/artwork/preview_reconcile_test.go`：owned generated 预览在修复替换后 source 绑定更新 → 状态仍 `done`、previewPath 仍为 `preview.jpg`、`preview.jpg` 与 `output_digest/owner/fingerprint` 不变、重复调用幂等；过期身份不重绑；之后真实外部改片仍 `missing`；无 state 手动预览、`owner=manual`、`preview.jpg` 被外部替换（digest 不符）、`status!=done`、其它 source 路径均不修改 state 与图片且状态不变。
- `go/internal/wire/videorepair_preview_reconcile_test.go`：`repairReconcilePreview` 钩子链路：过期身份不重绑；有效身份更新 source 且保留其它字段、`preview.jpg` 不变；`Artwork == nil` 安全 no-op。

已执行结果（Windows 本机，Go 1.22.12，`PATH` 指向 `C:\Users\CRUZ\tools\go\bin`）：

- `go vet ./internal/videorepair/ ./internal/artwork/ ./internal/wire/`：通过
- `GOOS=linux GOARCH=amd64 go vet ./internal/videorepair/ ./internal/artwork/ ./internal/wire/`：通过
- `GOOS=linux GOARCH=amd64 go test -c ./internal/videorepair/`：编译通过（Linux 专测文件）
- `go build ./...` 与 `GOOS=linux GOARCH=amd64 go build ./...`：通过
- `go test ./internal/videorepair/`：通过（含新增 356/357/对账/清理门禁用例；集成测试按环境变量跳过）
- `go test ./internal/artwork/`：通过
- `go test ./internal/wire/`：通过

## 未验证项 / 说明

- 未在真实 fnOS 上复现 trim ACL/首次访问导致 ctime 变化的细节；本地以“仅 ctime 推进”的等价模型与 Linux xattr 单测覆盖，真实机上读取导致 ctime 字段的最终来源仍属推断而非实机抓取。
- 未运行 Linux 专测（`TestLinuxFSVerifyInstalledParentToleratesReadCtimeOnly`、更新的 `TestReflinkDeleteGate`、`xattr_linux_test.go` 等）与真实工具集成测试 `JAVSP_REPAIR_INTEGRATION=1`：本机无 Linux 运行环境/QEMU，且缺少 `mkvmerge`（无法跑集成夹具，需 Linux 侧补跑）。
- 已安装 `needs_attention` 实例 `j_7aef09792541b4e0` 需在升级后下次启动时由 `recoverCommitted` 自动对账：届时会读取目标与备份各一次整片以核对摘要 + QuickCheck + refresh；若策略与 `require_playback` 允许，将自动走 `cleanup_intent` 删除 5.0GB 备份并置 `success`，否则 `success_retained` 保留备份。该实机结果未在本次本地验证。
- 未 push、未部署、未改生产环境或真实原片；仅本地 commit。
