# 358 · 修复一键升级回滚：启动恢复不再同步读取 10GB 阻塞 /health

- 基线：`main` `9c0f4617`（已 fetch 核对，含 355/356/357）；独立 worktree `startup-recovery-nonblock`；本地 commit，未 push、未部署、未改生产/真实原片。
- 范围：`go/internal/videorepair/{manager,pipeline,files,files_linux,files_stub}.go`、`go/internal/wire/{app,videorepair}.go` 及对应测试；未改自更新 helper、超时、健康检查实现、repair 状态机/权限语义、`cleanupJob`/`restoreJob` 语义。

## 现场与根因证据

用户现场：点击一键升级后提示「升级失败，已恢复旧版本（查看日志）」；`trim-cli` 显示 `javsp-web-fnos` 仍是旧镜像 `5c6f...`（release commit `dd340ae2`），旧容器恢复运行；新镜像 `709daaaa`（build `9c0f4617`，含 356/357）已拉到本地但新容器未通过健康检查，被 helper 回滚。旧镜像容器重启后健康。

代码链（基线 `9c0f4617`）：

1. `go/internal/wire/app.go:560` 在 `NewApp` 注册路由后、`app.Handler` 组装和 HTTP server 启动前同步调用 `app.initVideoRepair()`。
2. `go/internal/wire/videorepair.go:48` 同步调用 `manager.Start(context.Background())`。
3. `go/internal/videorepair/manager.go` 的 `Start` 在调用 goroutine 中同步执行：
   - 355 的首次 `CheckTools`（`toolsStartCheckTimeout = 10s`）；
   - 随后同步 `m.recoverCommitted(ctx)`；
   - 最后才启动 `workerLoop`。
4. `m.recoverCommitted` → `m.recoverCommit` 在进入任何 phase 分支前**无条件**执行：
   - `m.fs.HashWorkFile(work, "original.bak", nil, nil)` 读取完整 5.0GB 备份；
   - `m.hashLockedSource(ctx, targetSrc, ...)` 读取完整 5.4GB 已安装目标；
   之后才进入 356 的 `reconcileInstalledCommit` / `installedEvidence` / `QuickCheck`。
5. `scripts/docker_self_update.py:498/572/647/689`：helper 的 `wait_until_ready` 默认 `health_timeout=240s`，轮询新容器 `/health`；`NewApp` 未返回前监听端口尚未绑定，`/health` 无法响应。

因此现场任务 `j_7aef...`（`status=needs_attention`、commit `phase=installed`、`backup_state=ready`、备份完好）在新镜像启动时触发约 10.4GB 顺序读取；NAS 低优先级盘下耗时超过 240s → helper 判定新容器启动失败 → 停止/删除新容器、恢复旧容器。旧镜像（`dd340ae2`，早于 356）对 `needs_attention` 的 installed commit 走早退分支，不会读取整片，所以旧容器重启后健康。

## 修复

### 1. 启动不阻塞 HTTP / health（`manager.go`、`wire/app.go`、`wire/videorepair.go`）

- `Manager.Start(ctx)` 改为**立即返回**：
  - 仅同步做 O(1) 状态设置（store 不可用/部署 kill switch；显式注入的 `ToolsStatus`）；
  - 其余（首次有界 `CheckTools`、`recoverCommitted`，以及严格回退路径上的大文件哈希）在单个 `startupRecovery` 后台 goroutine 中执行（受 `wg` 跟踪）；
  - 恢复完成前 `recovering=true`；`recoverCommitted` 完成后才启动 `workerLoop`，且 `tick` 也显式在 `isRecovering()` 时返回，保证恢复先于领取。
- 恢复期内对外状态：
  - `Availability()` 返回 `false, BUSY, "启动恢复进行中，完成前不接收新任务"`；`Preview`/`CreateBatch`/`Action` 等因此得到可重试的 `BUSY`，不并发写状态、不 panic。
  - `Snapshot` 的 `queue` 新增 `recovering: bool`；`wait_reason` 显示「启动恢复进行中，完成前不领取新任务」；`recovery_notices` 仍在恢复结束时给出。
  - `Snapshot` 在调用 `Availability()` 之前采样 `recovering`（该标志只会 `true -> false`），避免同一响应出现 `recovering=false` + `BUSY` 的不一致快照。
- 关闭清理：`Close` 取消 `m.ctx`（并取消传入调用方 ctx 的派生上下文）→ `startupRecovery` 中断/结束 → `wg.Wait()` 等待恢复 goroutine（以及已启动的 worker）→ 最后关闭 repair DB/runner；恢复期被取消时不会把任务/commit 写成 `needs_attention`，下次启动幂等重试。
- 所有整片哈希消费上下文取消：
  - `FileSystem.HashWorkFile(ctx, ...)` / `fsOps.hashWorkFile` 增加 `ctx` 参数（Linux fd 读取与测试沙箱均传入 `copyReaderToFile(ctx, ...)`）；runJob/cleanupJob/recoverCommit 的调用点全部传入当前 ctx；
  - `recoverCommit` 的备份/目标哈希完成后先检查 `ctx.Err()`，取消（关闭）时直接返回不落库；`recoverCommitted` 在 phase/job 循环检查取消，取消后跳过 active job 的 `interrupted` 写入。
- wire 启动顺序：
  - `initVideoRepair()` 移到 `app.Handler`（路由 + 中间件）组装完成之后、维护模式早退之后；维护模式下不再启动修复 manager/恢复；
  - `Manager.Start` 本身不阻塞，因此 `/health` 在修复工具检查或后台恢复期间立即可服务；
  - `App.Close` 仍按闭包逆序先关修复（取消/等待后台恢复、关 repair DB），再关 VideoCompat/任务库。
- 新增仅测试 seam：`Manager.recoveryHashSource`（覆盖启动恢复的目标整片摘要，生产为 nil）；`installedQuickCheck`、`cleanupHashSource` 原语义不变。

### 2. 已安装 needs_attention 恢复快路径（`pipeline.go`）

`recoverCommit` 不再先做两次整片哈希；仅在需要时计算：

- 仅当 `job.Status == "needs_attention"` 且 `commit.Phase ∈ {installed, post_verified, verified_installed}` 且 `BackupState == "ready"` 且工作目录/`original.bak` 可 stat 时，尝试元数据快路径 `installedRecoveryFastPathEligible`。
- 快路径必须**同时满足**以下全部条件，任何缺失或不一致 → 回退原严格路径（整片 target + backup 哈希 + QuickCheck/拒绝）：
  1. `commit.OutputSHA256`、`commit.OriginalSHA256` 均为合法 SHA-256；
  2. `OutputMeta`、`OriginalMeta`、`BackupMeta` 均可解析且 `Size > 0`，且 `outputMeta.SHA256 == OutputSHA256`、`originalMeta.SHA256 == OriginalSHA256`、`backupMeta.SHA256 == OriginalSHA256`（摘要绑定）；
  3. 备份大小与 `OriginalMeta.Size`、`BackupMeta.Size` 一致；
  4. Linux 严格模式要求三份 meta 与当前备份的 `dev/ino/size/mtime/ctime/mode/nlink` 字段完整非零（避免缺字段被当匹配）；
  5. 当前目标 `StatTarget` 与 `OutputMeta` 满足 `sameInstalledFileMeta`（`dev/ino/size/mtime/mode/uid/gid/nlink` 全等；**目标 ctime 按 356 容忍**：rename 与只读 ffprobe/QuickCheck 都可能只移动 ctime，现场任务正是如此）；
  6. `VerifyInstalledParent(targetSrc)` 通过：目录项仍绑定锁定 inode 的稳定字段，且从锁定 fd 重读的 xattr/ACL 快照一致（xattr/ACL 变化 → 回退严格路径）；
  7. 当前备份 `StatWorkFile` 与 `BackupMeta` 满足 `sameMetaExact`（**备份 ctime 严格一致**：备份发布后从未被读取），且通过 `privateInstalledBackup`（私有 0600、单链接、独立 inode、与目标同设备）与目标 inode 不同、与 `OriginalMeta.Ino` 不同；备份大小与 `OriginalMeta.Size` 一致。
- 快路径命中时：
  - 以已记录且前序已验证的 `OutputSHA256` 作为目标摘要绑定、`backupValid=true`，跳过整片 target/backup 读取；
  - 记录 `post_verify/recovery_fast_path` 事件与恢复提示；
  - 仍进入现有 `reconcileInstalledCommit` → `installedEvidence`（再次核对 `OutputMeta/BackupMeta/PlanJSON/私有备份/inode`）→ **完整只读 QuickCheck**（ffprobe 结构/流参数/样本表，不整片读取）→ `finishRecoveredInstalled`（写 `verified_installed/postchecked_at/check_version`、`refreshCompatibility`、`Preview` 重绑）→ `cleanupDecision`（357 快速证据 + 身份门禁，`cleanup_intent` → `DeleteBackup` → `cleaned/deleted`），自动清理不再重复整片哈希；
  - 策略关闭/`require_playback`/刷新失败/校验失败/身份变化等仍按 356/357 规则保留 `needs_attention` 或 `success_retained`，不重建、不改写安装目标、不删除备份；
  - 现场任务预期：新容器启动立即 healthy；后台几秒内完成 QuickCheck + refresh + preview 重绑；策略允许则自动删除 5.0GB `original.bak` 并置 `success`。
- 其他 phase（`cleanup_intent`、`restore_intent`、`prepared`、`backup_ready`、`replace_intent` 等）和非 `needs_attention` 的 installed commit **不启用快路径**，保留原有意图/身份/hash/QuickCheck 校验；这些哈希现在也在后台恢复 goroutine 中执行，不再阻塞 health。

## 测试

新增/更新：

- `go/internal/videorepair/startup_recovery_nonblock_test.go`
  - `TestRecoveryFastPathSkipsWholeFileDigests`：元数据全匹配 + 注入 target/backup 整片哈希直接失败 → 仍成功：`success`、`cleaned/deleted`、备份删除、目标字节未变、`quick/refresh/delete/preview` 各 1 次、`post_verify/recovery_fast_path` + `reconciled` + `cleanup/deleted` 事件。
  - `TestRecoveryFastPathRequiresCompleteMatchingMetadata`（12 例）：output mtime/size/inode/mode 不符、backup ctime/mode/inode/size/digest 副本不符、OutputMeta 缺失、OutputMeta 摘要副本缺失、xattr/ACL 身份校验失败 → 均断言严格回退恰好整片哈希 target/backup 各 1 次且不删除证据不足的备份；其中 output 摘要副本缺失由全片 hash 证明后成功清理，backup ctime 不符回退后 `success_retained` 保留备份，xattr/ACL 不符回退后清理门禁 `success_retained` 保留备份。
  - `TestRecoveryFastPathOnlyForInstalledNeedsAttention`：`cleanup_intent` 与 `status=post_verifying` 的 installed commit 仍执行整片哈希（各 1 次），证明快路径仅限 needs_attention installed。
  - `TestStartNonBlockingWhileRecoveryHashBlocked`：注入阻塞的整片哈希；`Start` 立即返回；恢复期间 `Snapshot`/`JobDetail`/`Availability`/`Preview` 不阻塞并显示 `available=false, reason_code=BUSY, queue.recovering=true` 与 wait_reason；策略已开启且存在 queued 任务时 worker 不领取（500ms 后仍 queued、`busyJobID==""`）；释放后严格回退完成且 worker 才领取该排队任务。
  - `TestCloseCancelsBlockedStartupRecovery`：阻塞哈希等待 ctx 取消；`Close` 及时返回、哈希被取消、`recoveryDone` 关闭/`recovering=false`、worker 未启动；重新打开 DB 确认 job 仍 `needs_attention`、commit 仍 `installed/ready`（取消不落库）。
  - `TestCloseCancelsBlockedStartupToolsCheck`：注入阻塞的 `CheckTools`；`Start` 立即返回，`Availability` 为 `BUSY`，`Close` 取消并返回。
- `go/internal/videorepair/reconcile_postverify_test.go`：fixture 增加 `targetHashes`（通过 `recoveryHashSource`）计数；`TestRecoverNeedsAttentionInstalledReconcilesAndCleans` 断言快路径 `backupHashes=0, targetHashes=0`（原为 backup 1 次）；其余 356/357 对账、策略保留/延迟、QuickCheck 失败、预览绑定、清理门禁测试保持通过。
- `go/internal/videorepair/cleanup_fast_test.go`、`files_linux_test.go`、`reclaim_stage_linux_test.go`、`xattr_linux_test.go`：适配 `HashWorkFile(ctx, ...)` 签名（354 快路径仍断言 0 次整片读取）。
- `manager_test.go` / `root_test.go` / `tools_recheck_test.go` / `cleanup_failed_test.go`：新增 `waitStartupRecovery` 测试辅助以等待非阻塞 `Start` 的后台检查/恢复（生产不等待）。
- `go/internal/wire/startup_recovery_test.go`：`TestRepairStartupDoesNotBlockHealth`：注入阻塞的 `CheckTools`，`Manager.Start` 立即返回；后台检查期间 `GET /health` 1 秒内返回 200；`GET /api/library/video-repairs` 返回 `available=false, reason_code=BUSY, queue.recovering=true` 且不泄漏媒体路径；`POST preview` 返回 409 `BUSY`/`retryable=true`；释放后恢复完成、root `available=true`、CheckTools 仅调用 1 次。
- `go/internal/wire/videorepair_test.go`：新增 `waitRepairRecovery` 轮询 `queue.recovering==false`（覆盖 355 运行时工具恢复测试）。

本地结果（Windows 开发机，Linux 交叉编译检查）：

- `go vet ./internal/videorepair ./internal/wire` → OK
- `go test ./internal/videorepair/ -count=1` → `ok`（约 9s）
- `go test ./internal/wire/ -count=1` → `ok`（约 32s）
- `go vet ./internal/httpsrv` → OK
- `GOOS=linux GOARCH=amd64 go vet ./internal/videorepair ./internal/wire` → OK
- `GOOS=linux GOARCH=amd64 go build ./...` → OK
- `go test -race` 未运行：本机 Windows 工具链无 cgo（`-race requires cgo`）；并发行为通过阻塞通道/并发读测试覆盖。

## 未验证项

- 未在真实 fnOS/NAS 上构建/部署新镜像，也未复现真实 `5.0GB` 备份 + `5.4GB` 目标 的 trim ACL/xattr 行为与 `/health` 实际耗时；无法在本机验证现场任务 `j_7aef...` 的真实对账结果（预期启动立即 healthy，后台快路径跳过整片读取，QuickCheck/refresh/preview 后按策略自动删除备份并置 `success`）。
- 未验证真实 fnOS 上 `StatTarget`/`VerifyInstalledParent` 在安装后仅 ctime 变化、xattr/ACL 快照读回的行为；本地以沙箱/注入 seam 覆盖字段不符与 xattr 失败回退。
- 未验证 Docker healthcheck 在真实容器内的轮询与 helper 240s 窗口下的时序；仅验证 `Start` 非阻塞与 `/health` 路径不依赖修复恢复。
- 未执行真实一键升级/镜像拉取/容器切换；未 push、未部署、未修改生产或真实原片。
