# 368 · 修复 postReplace/恢复对账仍严格比较源 xattr/属性导致 JUR-020 卡 needs_attention（含 wire 测试端口 flake 修复）

基线 `main` `3fed31b3`（已 `git fetch origin` 核对与 origin/main 一致，含 350/354/356/357/358/360/362/363/364/365/366/367）；独立 worktree `postverify-attrs`；改动范围 `go/internal/videorepair/{files,pipeline}.go`、对应测试、`go/internal/wire/app_test.go`（只修测试稳定性）与本报告。本地 commit，未 push、未部署、未接触生产数据或真实原片。

## 现场证据与代码追踪

现场（任务 `j_0e50c4e468d7c800`，容器 release `bd754222`，已含 360 属性 best-effort）：事件 `replacing/attr_warning_mode` → `installed` → `post_verify started` → `post_verify identity_mismatch` → 启动后 `post_verify reconcile_rejected`；`status=needs_attention`、`error_code=SOURCE_CHANGED`；commit `phase=needs_attention`、`backup_state=ready`；`output_meta ino=1108788 size=6363983498 mode=33216(0700)`、`original_meta mode=33221(0705)`、`backup_meta ready`；正式路径已是输出（size 一致），备份 5.9GB 完好。

代码定位（基线 `3fed31b3`）：

1. **安装后身份门禁把 mode 当身份字段**：`pipeline.go postReplace` 第一道门禁是
   `!sameInstalledFileMeta(targetMeta, outputMeta)`；`files.go sameInstalledFileMeta` 对
   `dev/ino/size/mtime/mode/uid/gid/nlink` 全严格（仅排除 ctime，356）。同一函数还被
   `installedRecoveryFastPathEligible`、`installedEvidence`（356 对账）、`cleanupDecision`、
   `finalizeInstalled`、`verifyInstalledAfterRead` 使用。
   360 把候选 inode 的 owner/mode/xattr/ACL 保留改为 **best-effort**（候选最终 mode=0700 ≠ 源 0705，仅 `attr_warning_mode`，允许替换；`work.prepared`/`output_meta` 记录的是实际 0700）。替换进媒体目录后，fnOS 的 `system.trim_acl` 投影会把源 ACL 对应的 mode（源实测 0705）重新投到正式路径 → `targetMeta.Mode=0705` vs `output_meta.Mode=0700` → **identity_mismatch**，`needs_attention`，备份保留。快速路径与 356 对账对同一字段同样判失败 → **reconcile_rejected**。
   xattr 侧基线 360 已不再用源/候选快照否决（`postReplace` 只告警 `attr_best_effort_warning`）；`Resolve`/`readXattrs` 仍对不安全/受保护属性 fail-closed。
2. **phase 折叠死锁**：356/358 的对账只处理 `commit.Phase ∈ {installed, post_verified, verified_installed}`；一次 `reconcile_rejected` 会把 phase 写成 `needs_attention`，而 `recoverCommitted` 的 phase 列表与 `reconcileInstalled` 判断都不含 `needs_attention`。因此 JUR-020（`phase=needs_attention`）即使升级/重启也**永远不会再自动对账**，只能人工恢复+重做。
3. **CI flake**：`go/internal/wire/app_test.go TestServePlanServesWiredRoutes` 用 `freePort`（`Listen(:0)` → `Close`）后再让 `ServePlan` 绑定；释放到绑定之间有端口竞争，偶发 `bind: address already in use`，导致 Go tests failure/生产镜像跳过。

## 实现

### 1. 安装后身份 / 恢复对账：属性是 best-effort，稳定身份仍严格（`files.go`、`pipeline.go`）

- 新增 `sameInstalledTargetMeta(actual, outputMeta, originalMeta)`：
  - `dev/ino/size/mtime/uid/gid/nlink` **仍严格**与 `output_meta`（及 `work.prepared`，prepare 后实际回读）一致；ctime 按 356 容忍；`nlink` 必须为 1（未新增链接）。
  - `mode` 按 360 口径视为**属性**：`installedAttrModeCompatible(actual, output, original)` 只接受“等于已记录的 `output_meta` mode”或“等于已记录的 `original_meta` 源 mode”（vendor ACL/mode 投影的合法结果）；**其他任何 mode（含 setuid/setgid/sticky、任意放宽/收紧）仍判真实权限变化**；`original_meta` 缺失时退化为严格等于 `output_meta`（安全默认）。
  - 独立对比 `mode` 时用 `withoutModeField` 复用原严格比较，不改变 `sameInstalledFileMeta` 语义（备份快照、`sameMetaExact`、未替换源保护仍全严格）。
  - xattr 不要求等于源/候选快照：`Resolve`→`readXattrs`/`snapshotXattrs` 仍对 `unsafeXattr`（`security.capability/ima/evm/selinux/apparmor/tomoyo`、`system.posix_acl_default`、`system.data`、SMACK/overlay/fscrypt/fsverity 前缀等）与 64KiB/256 项边界 fail-closed。
- 应用点（全部改为 `sameInstalledTargetMeta`）：`postReplace`、`verifyInstalledAfterRead`、`finalizeInstalled`、`cleanupDecision` 目标身份复核、`installedRecoveryFastPathEligible`、`installedEvidence`；备份 vs `backup_meta`（`cleanupDecision`、`installedEvidence`）仍用严格 `sameInstalledFileMeta`/`sameMetaExact`（备份发布后从未被读取，ctime 也严格）。
- 安全 warning/审计：`postReplace` 在“目标 xattr ≠ 候选快照”**或**“目标 mode ≠ `output_meta` mode（即源投影容忍）”时记 `post_verify/attr_best_effort_warning`（固定 token，无路径/属性名/值）；对账通过且 mode 与 `output_meta` 不同也记同一安全事件。`attr_warning_*` 事件格式不变。
- 保留门禁未动：候选/替换的源身份+flock+父目录校验、`atomicReplace` 对 `work.prepared`/`preparedAttrs` 与源快照一致、rename+fsync、备份 0600/独立 inode/摘要复读/`ready`、`privateInstalledBackup`、`VerifyInstalledParent`（目录项绑定锁定 inode + xattr 重读）、`DeleteBackup` 身份复核、350/354/356/357/360/362/363 的候选内容/ctts/PTS/音频/快速证据门禁全部保持。

### 2. 已折叠 needs_attention 的 JUR-020 可自动对账（`pipeline.go`）

- `installedReconcileEvidencePresent(commit)`（纯 ledger 判断，无文件系统访问）：`backup_state=ready`、`output_sha256/original_sha256` 合法、`output_meta`/`original_meta`/`backup_meta` 可解析且 `size>0`、三份快照的 `sha256` 与记录摘要互相绑定。
- `recoverCommitted`：phase 列表追加 `needs_attention`，但**只有** `installedReconcileEvidencePresent` 为真的 commit 才会进入 `recoverCommit`；历史其它 `needs_attention`（prepared/backup_ready 未替换、cleanup_unknown、无输出快照等）完全不触达文件系统，保持原早退行为。
- `recoverCommit`：`reconcileInstalled` 增加“phase=needs_attention”分支；且对已折叠的 commit **只走 358 元数据快路径**（`installedRecoveryFastPathEligible` 允许该 phase，其余校验完全不变），快路径不成立时记 `reconcile_skipped` 并保持审计字段，**不会每次重启重读 6GB 目标/5.9GB 备份**；快路径成立则照旧 `installedEvidence`（身份 + 备份绑定 + 私有备份 + 只读 QuickCheck 证据）→ `finishRecoveredInstalled`（写 `verified_installed/postchecked_at/check_version` → refresh → 预览重绑）→ `cleanupDecision`（357：策略允许 + `require_playback=false` → `cleanup_intent` → `DeleteBackup` → `cleaned/deleted` + `success`；策略关闭/等待播放/任一不符 → `success_retained` 保留备份）。不重建、不替换、不恢复原片。
- 对账失败（身份/摘要/备份/QuickCheck 不通过）仍保持 `needs_attention` 与原 `error_code/error_detail`，`backup_state=ready`，目标与备份字节不动，记 `reconcile_rejected`。

### 3. `TestServePlanServesWiredRoutes` 端口竞争修复（仅测试，`go/internal/wire/app_test.go`）

- 新增 `startLoopbackListener(t, nextPort, serve, probe)`：绑定失败（含 `EADDRINUSE`）→ 丢弃该端口、**换新端口重试（≤8 次）**；每个探测用 500ms 超时的 client，避免落到“被占用的陌生监听”上无限等待；只有在 `serve` 提前返回错误或超过 5s 未就绪才失败，最后以最后一次错误 `Fatalf`。
- `startWiredListener` 用 `startLoopbackListener` 包 `app.ServePlan` + `/health` 探测；`TestServePlanServesWiredRoutes` 改用该 helper（断言与请求集合不变）。
- 新增 `TestStartLoopbackListenerRetriesBindRace`：先占住一个端口再让 `nextPort` 首次返回它，断言发生重试（attempts≥2）且最终 base URL 上的 `/health` 返回 200。
- **未改生产 listener 行为**：`bindPlanListener`/`ServePlan`/`httpsrv` 的绑定与错误文案一字未动，重试只存在于测试 helper。

## 测试

Windows Go 1.22.12（`PATH` 指向 `C:\Users\CRUZ\tools\go\bin`）：

- `go vet ./...`、`go build ./...`：通过。
- `go test -count=1 ./internal/videorepair/ ./internal/wire/`：通过（13.5s / 47.5s）。
- `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go vet ./internal/videorepair/ ./internal/wire/`、`go test -c` 两包：编译通过（本机无 Linux 运行时）。
- 新/回归用例 `-count=10` 通过：`TestSameInstalledTargetMetaModeBestEffort`、`TestPostReplaceBestEffortAttrProjectionPasses`、`TestPostReplaceRejectsRealIdentityChanges`（mode/inode/size/mtime/uid/gid/nlink/dev）、`TestRecoverJUR020ShapeReconciles`、`TestRecoverJUR020CollapsedRejectsChangedTarget`、356 `TestPostReplaceToleratesReadCtimeAndAutoDeletesBackup`/`TestPostReplacePolicyOffPlaybackAndFailuresRetainBackup`、`TestRecoverNeedsAttention*`、358 `TestRecoveryFastPath*`、`TestCleanupDecisionQuickEvidenceGates`。
- `go test -count=10 ./internal/wire/ -run 'TestServePlanServesWiredRoutes|TestStartLoopbackListenerRetriesBindRace'`：通过（11.4s，无 flake）。

新增/更新用例说明：

- `postverify_attrs_test.go`
  - `TestSameInstalledTargetMetaModeBestEffort`：用 JUR-020 账本字面值（`output_meta mode=33216(0100700)`、`original_meta mode=33221(0100705)`、ino/size 同现场）验证：源 mode 投影(0100705)、记录 output mode(0100700) 接受；`0100755/0100600/带 setuid/仅 0100000` 拒绝；缺 `original_meta` 时关闭容忍；即使 mode 被容忍，dev/ino/size/mtime/uid/gid/nlink 任一变化仍拒绝。
  - `TestPostReplaceBestEffortAttrProjectionPasses`：安装目标 mode 被源投影（Windows 0444 / POSIX 0705，`output_meta` 仍为原记录值）+ 候选 xattr 快照与正式路径不同 → `postReplace` 通过 → refresh → 策略允许自动清理（`cleaned/deleted`、`success`），目标字节未变，事件含 `attr_best_effort_warning`，无 `identity_mismatch`。
  - `TestPostReplaceRejectsRealIdentityChanges`：mode 同时不等于两份快照 → `needs_attention`/`SOURCE_CHANGED`/「正式路径身份与已安装候选不一致，原片备份仍在」+ `identity_mismatch`，不删备份；dev/ino/size/mtime/uid/gid/nlink 变化同样拒绝。
  - `TestRecoverJUR020ShapeReconciles`：`needs_attention`（已折叠）与 `installed` 两形状：目标被源 mode 投影 + 备份 ready → 自动对账；策略开 → `success`+`cleaned/deleted`（备份删除）；策略关 → `success_retained`+`verified_installed` 保留备份；两种都 `targetHashes=0/backupHashes=0`（快路径，无整片读取）、QuickCheck/refresh 各 1 次、目标字节未变、事件 `reconciled`+`attr_best_effort_warning`，无 `reconcile_rejected`。
  - `TestRecoverJUR020CollapsedRejectsChangedTarget`：已折叠 commit 但目标 mtime 变、`output_meta` inode 不符、备份被篡改 → 保持 `needs_attention`/原审计、不删、不读整片（`targetHashes=0/backupHashes=0`）、目标与备份字节不动。
- `postverify_attrs_linux_test.go`（`//go:build linux`）：`TestLinuxInstalledModeProjectionRealBits` 用真实 `Lstat` 的 0100705/0100700 类型+权限位验证同一规则。
- 更新 358 `startup_recovery_nonblock_test.go` 的 `output mode mismatch falls back and rejects`：新口径下“mode 等于已记录源 mode”是 tolerated，故该用例改为把正式路径 chmod 到与两份快照都不同的 mode（真实权限变化），仍断言回退整片摘要并 `needs_attention`。
- 更新 356 `TestRecoverNeedsAttentionOtherPhasesStillEarlyReturn`：`needs_attention` phase 从“永不处理”列表移除（368 明确要求已安装证据完整时可对账），并补充“缺 `output_meta` / `backup_state!=ready` / 摘要副本未绑定”三种无证据形状仍零工作早退、状态与原审计不动。
- 其余 350/354/356/357/358/360/362/363 相关用例（含 `TestLinuxXattrTransaction`、`TestLinuxRestoreAttrBestEffortNoBlock`、`TestReflinkDeleteGate` 等）未改动并随全包通过（Linux 专测见未验证项）。

修复前对照（证据）：把 `files.go`/`pipeline.go` 临时回退到基线并给 `sameInstalledTargetMeta` 加“等同 `sameInstalledFileMeta`”的临时 shim 后，`TestPostReplaceBestEffortAttrProjectionPasses` 得到 `needs_attention/SOURCE_CHANGED`「正式路径身份与已安装候选不一致，原片备份仍在」，`TestRecoverJUR020ShapeReconciles` 三个子例全部停在 `needs_attention/SOURCE_CHANGED`；恢复改动后全部通过。

## 未验证项 / 说明

- 未在真实 fnOS 内核/容器上复现 `system.trim_acl` 对正式路径 mode 的重投影，也未对任务 `j_0e50c4e468d7c800` 或真实原片重跑；现场 commit 的正式路径实际 stat（除 size 已确认为输出）未在本次获取，诊断依据为事件顺序 + `output_meta 0700 / original_meta 0705` + 360 的 `attr_warning_mode`，属代码+现场数值推演。
- 若未来 fnOS 投影出的是 **既非 output_meta 也非 original_meta** 的 mode（例如 0755），按 368“真实 mode 不符仍拒绝”的口径仍会 `identity_mismatch`/`needs_attention`（需人工确认后再决定是否扩展容忍集合）。
- JUR-020 升级后首次启动的预期：`recoverCommitted` 命中已折叠 needs_attention 证据 → 元数据快路径（不读 6GB/5.9GB 整片）→ QuickCheck + refresh → 策略允许则 `cleanup_intent` 删除备份并 `success`，否则 `success_retained`；该实机结果未在本地验证。
- `VerifyInstalledParent`（356）仍要求“读取后目录项与锁定 inode 稳定字段一致 + xattr 重读等于 resolve 快照”（自洽比较，不与源比较）；若某次只读 QuickCheck 期间 fnOS 改写属性，会得到 `needs_attention/SOURCE_CHANGED`「已替换，复验未完成」而不是 identity_mismatch，随后启动对账仍可经快路径恢复——该时序未在原机观测。
- 本机无 Linux 运行时/QEMU/Docker/WSL 发行版，`postverify_attrs_linux_test.go` 与既有 Linux 专测（xattr_linux_test.go、files_linux_test.go、reflink_linux_test.go）仅做 `GOOS=linux` vet 与 `go test -c` 编译验证，未实际执行；`JAVSP_REPAIR_INTEGRATION=1` 真实工具集成测试未跑（缺 mkvmerge/Linux）。
- 未 push、未部署、未改生产环境、未触碰真实原片；回滚可 revert 本提交，不要删除未决备份或旧工作目录。
