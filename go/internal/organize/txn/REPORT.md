# 191·P4b2 Go 事务 journal/recovery parity 交付报告

- 基线：`origin/go-full@cd47c76e`
- 分支：`cruz0407/191-p4b2`
- 范围：仅新增 `go/internal/organize/txn/`（实现 + 测试 + `testdata/crash_matrix.json` + 本报告）；**未改** wire / Python 业务 / 父 `go/internal/organize`（复用其 P4b1 命名、冲突、路径归一与 `.javsp-organize.lock` 锁）。Python 组织路径保持默认不变。
- 对应依据：`191-full-go-plan.md` P4；`191-study-providers.md` R1 §4.11；inventory §8/§21#5 高风险项。
- 对齐源码：`vendor/JavSP/javsp/organization.py`（`OrganizationTransaction`、`MovieTransaction`、`atomic_text`、`signature`、`sync_directory`）与 `vendor/JavSP/javsp/transaction_recovery.py`（`inspect`、`recover`）。

## 1. 交付内容

| 文件 | 内容 |
|---|---|
| `doc.go` | 包边界说明：事务层未接线，Python 仍默认 |
| `errors.go` | 复用 `organize.RecoveryRequiredError`/`FileExistsError`/`InvalidPolicyError`；新增 `ValueError` |
| `atomic.go` | `AtomicText`：`MkdirAll` → 同目录 `.javsp-write-*`（0600）→ 写入 → `fsync` → close → rename → 非 Windows 父目录 `fsync`；失败保留旧目标并清理临时文件 |
| `sync_unix.go` / `sync_windows.go` | `syncDirectory` 对齐 `organization.sync_directory`（Windows no-op） |
| `signature.go` / `stat_unix.go` / `stat_windows.go` | `Signature(path)` 返回四元 `[st_dev, st_ino, st_size, st_mtime_ns]`（Unix `Stat_t`；Windows 卷序列+文件索引） |
| `linkerr_unix.go` / `linkerr_windows.go` | 跨设备/权限/不支持硬链接 errno 回退判定 |
| `files.go` | `sameFile`（保留 stat 错误）、`resolvePath`（`Path.resolve(strict=False)` 语义）、`pathInside`、`pathlibSuffix`（区分 `os.path.splitext`）、`copy2File`（copy2+fsync）、严格/缺失容忍 unlink |
| `journal.go` | journal 结构与字段顺序：`version/state/output/operations/backups/published/partials`；state 常量；`encode`（`ensure_ascii=False` 等价、2 空格、不 HTML 转义、无尾换行）；`decodeJournal` 顶层必填字段校验；stage 目录排序扫描 |
| `transaction.go` | `OrganizationTransaction`：`Enter`（`organize.ResolveOutput` + `organize.AcquireLock` + stale `.javsp-txn-*` 检测 + stage 创建 + 初始 journal）；`AddVideo`/`AddAsset`（复用 `organize.NormalizeTarget` 与 policy 冲突规则）；`OpenImagePartial`/`WithImagePartial`/`PublishImage`；`Commit`/`Close` 状态机与进程内回滚；`_prepare`（hardlink 或跨设备 copy+fsync）、`_backup`、`_rollback`、源清理 |
| `movie.go` | `MovieTransaction`：`Enter`、`StageAssets`、`FinalPath`、`CollectStagedAssets`、`Organize`、`Close`；对齐 NFO 暂存 stage/assets、fanart/poster 直写最终输出、图片部分发布、失败恢复原 movie 字段 |
| `recovery.go` | `Inspect`（`.javsp-organize.lock` 状态 + 每个 `.javsp-txn-*/journal.json` 的 `{journal,state,files}` 或 `{journal,error}`）；`Recover`（`confirmed_stopped` 强制、`expected_pid` 锁属主判定、`.javsp-recovery.lock` O_EXCL 互斥、全量 journal 预校验、committed/committed_cleanup_required 清理、其它状态回滚、partials 清理、成功删锁+父目录 fsync、失败保留备份/日志） |
| `testdata/crash_matrix.json` | 21 个 crash 恢复夹具场景（仅占位编号 `TEST-*`，不含显式标题） |
| `*_test.go` | 47 个测试函数 + 21 个 crash 矩阵子用例 + 15 个 journal 校验子用例；覆盖原子写、锁/stale/PID/guard、状态机、失败注入回滚、commit 清理失败、资产暂存发布、inspect/recover 矩阵、畸形 journal 预校验、重试恢复、图片 partial 隔离 |

## 2. 对齐规则明细

1. **journal 字段与写出**：`version=1`、`state`、`output`（解析后的输出目录）、`operations`（`source/target/kind/hardlink/same/signature/conflicts`，prepare 后追加 `staged`）、`backups`（`path/signature/backup/removed`）、`published`（`path/staged/signature`）、`partials`。空列表写为 `[]` 而非 `null`。每次状态/列表变化通过 `AtomicText` 重写 `journal.json`。
2. **状态机**：`staging → preparing → publishing → committed`。publish/verify 失败进入 `_rollback`（成功 `rolled_back`，有失败项 `recovery_required` 并保留 stage/journal）；提交成功后清理视频源失败进入 `committed_cleanup_required` 并保留 stage/journal，返回 `RecoveryRequiredError`（消息含日志路径）；`committed` 与 `committed_cleanup_required` 在恢复时只验证并清理源，绝不回滚已发布输出；其余状态恢复即回滚。
3. **两把锁**：`.javsp-organize.lock` 复用 P4b1 `AcquireLock`（`O_CREAT|O_EXCL|O_WRONLY` 0600，写入 `{"pid":...,"id":<32hex>}` + fsync），已存在（含残留/空文件/符号链接）返回 `RecoveryRequiredError`，不覆盖；`.javsp-recovery.lock` 由 `Recover` 以同样 O_EXCL 0600 创建，已存在返回“已有恢复操作或遗留恢复锁”，无论恢复成功/失败/提前返回都在 finally 清理，防止并发恢复。
4. **stale 检测**：`Enter` 遇到任意 `.javsp-txn-*` 立即返回“发现未清理的整理事务，先检查恢复日志：<首个>/journal.json”，并释放刚获取的 organizer 锁；`Recover` 要求 `confirmed_stopped=true`；指定 `expected_pid` 时仅当 `.javsp-organize.lock` 是普通文件且 JSON `pid` 匹配才恢复，否则返回 `{recovered:0, output}` 且不创建 guard、不触碰 partial/事务；锁缺失时同样返回 0。
5. **journal 预校验**：先扫描排序后的全部 `.javsp-txn-*` 并进行路径校验，再执行任何写操作：目录非符号链接且解析父目录为 output；`version==1` 且 `output.resolve()==output`；published/backup/operation/partials 目标绝对、非符号链接、位于 output 内且不在事务目录内；published staged 与 operation staged（非空）父目录为事务目录且前缀 `publish-`；backup 前缀 `backup-`；published/operation signature 长度必须为 4；operation source 必须绝对且非符号链接；partial 名必须匹配 `.javsp-image-<32 位小写 hex>.part`。任一失败整体返回 `RecoveryRequiredError("恢复日志校验失败：…")`，不产生部分写入。
6. **未提交恢复**：按 published 逆序验证目标：若目标仍是本事务 staged inode 则删除；若目标已由签名匹配的备份恢复则保留；否则报“目标不是此事务发布的文件，未删除”。再按 backups 逆序恢复：备份存在则校验签名，目标缺失用硬链接恢复，目标已被占用/备份缺失（`removed=true`）/备份变化均记为错误并保留现场。
7. **已提交恢复**：逐个验证每个 published：目标与 staged `samefile` 且四元签名一致；全部通过后才对 `kind=video && !hardlink && !same` 的源文件做存在性/签名复核后删除；若源已变化则保留源并报错；任一输出被替换/缺失/属性变化则绝不删除任何源，保留 journal/备份/lock。
8. **图片 partial 与资产暂存**：`OpenImagePartial` 在目标同目录分配 `.javsp-image-<uuidhex>.part`，先写 journal 再 `O_CREAT|O_EXCL` 0600 创建；`WithImagePartial`/`Close` 退出时 unlink（missing_ok）并从内存列表移除（对齐 Python finally 不额外 journal，下一次 journal 写入才落盘）。`PublishImage` 先以 hardlink 在 stage 保留 `publish-image-<n>` inode 引用，`_backup(keep_target=true)` 留存旧目标 inode，journal 后 `os.replace`，失败时弹出 published/回退 backups 并清理 staged。`MovieTransaction.StageAssets` 将 NFO 等资产指向 `<stage>/assets`，fanart/poster 保留最终输出路径，`FinalPath` 将 stage 资产映射回 output，`Organize` 通过父 `organize.Movie` 计算命名/冲突后调用事务 API，失败 `Close` 恢复全部 movie 字段含 `save_dir`。
9. **原子写**：`AtomicText` 失败注入覆盖文件 fsync 失败（旧目标保持不变、无临时残留）与 rename 失败（目标目录/旧内容不变、临时文件清理），并验证父目录 fsync 调用。
10. **错误语义**：重复目标、越界目标、符号链接目标、缺失/符号链接源、`never`/`larger`/`newer` 晚到冲突、源/输出变化、回滚部分失败、已提交清理失败均返回与 Python 对应的消息前缀与错误类别（`ValueError`、`FileExistsError`、`RecoveryRequiredError`）。

## 3. Crash 恢复矩阵

夹具文件：`testdata/crash_matrix.json`，测试：`TestCrashRecoveryMatrix`（在临时目录真实构造 stage/journal/backup/partial 后调用 `Recover`）。所有阻塞场景均验证 stage/journal 与 organizer lock 保留、`.javsp-recovery.lock` 已清理。

| # | 场景 | 中断 state | 磁盘构造（模拟中断点） | Recover 结果 |
|---|---|---|---|---|
| 1 | `staging_empty` | `staging` | 刚进入事务，只有初始 journal | `recovered=1`，目标保持 `old`，源保留，stage/lock 删除 |
| 2 | `preparing_staged_only` | `preparing` | 已 stage `publish-0.mp4`，未备份/未发布 | `recovered=1`，目标保持 `old`，源保留，stage 删除 |
| 3 | `staging_active_partial` | `staging` | journal 登记 1 个未完成 `.javsp-image-*.part` + 1 个未登记无关 partial | 只删登记 partial，无关 partial 保留，`recovered=1` |
| 4 | `publishing_backup_only` | `publishing` | 已 `_backup` 移除旧目标，尚未发布 | 备份恢复旧目标，源保留，`recovered=1` |
| 5 | `publishing_published` | `publishing` | 已发布新目标 + 旧目标备份（journal 记录 published/backups） | 逆序删除新目标并从备份恢复旧目标，`recovered=1` |
| 6 | `publishing_two_published` | `publishing` | 两个视频均已备份并发布 | 两个目标均恢复旧内容，两源保留，`recovered=1` |
| 7 | `publishing_external_writer` | `publishing` | 发布后目标被外部写入者替换 | 拒绝删除/覆盖外部目标，报“目标不是此事务发布的文件/旧文件恢复目标被占用”，stage/lock 保留 |
| 8 | `publishing_missing_removed_backup` | `publishing` | backups 中 `removed=true` 的备份文件缺失 | 报“原文件备份缺失”，stage/lock 保留，源保留 |
| 9 | `publishing_changed_backup` | `publishing` | 备份文件内容/属性被改动 | 报“原文件备份已变化”，stage/lock 保留，源保留 |
| 10 | `publishing_active_partial` | `publishing` | 已发布 cover 图 + 备份 + 一个活动 partial + 未登记无关 partial | cover 恢复旧图，活动 partial 删除，无关 partial 保留，`recovered=1` |
| 11 | `committed_retire_source` | `committed` | 输出完整，非 hardlink 源仍存在 | 保留新输出，删除源，stage/lock 删除，`recovered=1` |
| 12 | `committed_hardlink_keep_source` | `committed` | 输出与源为 hardlink | 保留输出与源（samefile），不回滚，`recovered=1` |
| 13 | `committed_same_keep_source` | `committed` | 源=目标（in-place no-op） | 文件与内容保持不变，stage 删除，`recovered=1` |
| 14 | `committed_cleanup_required_retry` | `committed_cleanup_required` | 输出已提交但源清理未完成 | 验证输出后清理源，保留新输出，stage/lock 删除，`recovered=1` |
| 15 | `committed_tampered_output` | `committed` | 已提交输出被改写 | 报“已提交目标被替换或内容属性已变化”，不删源，stage/lock 保留 |
| 16 | `committed_missing_output` | `committed` | 已提交输出缺失 | 报错，不删源，stage/lock 保留 |
| 17 | `committed_cleanup_required_source_changed` | `committed_cleanup_required` | 输出完整但源被改写 | 报“源文件被更改，保留原文件”，保留改动后的源与 stage/lock |
| 18 | `rolled_back_retry` | `rolled_back` | 上次回滚已把旧目标恢复到备份 inode，残留 journal/stage | 识别目标已恢复，不误删，清理 stage/lock，`recovered=1` |
| 19 | `recovery_required_retry` | `recovery_required` | 上次部分恢复失败后现场，目标已恢复 | 幂等重试成功，目标 `old`，源保留，`recovered=1` |
| 20 | `image_committed_keep_output` | `committed` | 图片已通过 `publish_image` 替换并记录 published | 保留新图片与无关 partial，清理 stage/lock，`recovered=1` |
| 21 | `image_uncommitted_restore` | `publishing` | 图片已替换但未提交 + 无关 partial | 删除新图片并从备份恢复旧图片，无关 partial 保留，`recovered=1` |

在线进程/api 测试另覆盖：当前 worker 持有锁时 `OpenImagePartial` 活动 partial 在 `expected_pid` 不匹配时不清理、匹配后连同直接发布图片一起回滚（对应 Python `test_stopped_worker_rolls_back_direct_images_and_only_its_one_active_partial`）；rollback 失败保留 journal 并可由 `Recover` 重试；`Commit` 在 committed journal 写出后源变化触发 `committed_cleanup_required`，恢复后完成源清理。

## 4. 测试与验证

环境：`go1.22.12 windows/amd64`（Go 路径 `/c/Users/CRUZ/tools/go/bin`）；Python 3.12.10。

```sh
export PATH=/c/Users/CRUZ/tools/go/bin:$PATH
cd go
go test -count=1 ./internal/organize/txn
go test -count=1 ./...
go vet ./...
GOOS=linux CGO_ENABLED=0 go build ./...
gofmt -l internal/organize/txn
python -m pytest -q tests/test_core_organization.py tests/test_core_recovery.py
```

结果：

- `go test -count=1 ./internal/organize/txn`：全绿（47 个测试函数，含 21 个 crash 矩阵子用例与 15 个 journal 校验子用例）。
- `go test -count=1 ./...`：全绿（全部 Go 包）。
- `go vet ./...`：无输出。
- `GOOS=linux CGO_ENABLED=0 go build ./...`：通过。
- `gofmt -l internal/organize/txn`：无输出。
- Python 基线对照：`tests/test_core_organization.py` + `tests/test_core_recovery.py` 22 passed；未修改 vendor/Python/wire。

## 5. 边界与后续

- 本批交付的是独立事务子包 `go/internal/organize/txn`，未接线到 wire/task 管线，Python 仍为默认组织实现；父 `go/internal/organize` 的 P4b1 journal-free 接口保持不变。
- 父 `organize.Movie.RenameFiles` 若要切换 durable transaction，应在 P4-wire 中改为调用 `txn.MovieTransaction`（含 `prepare_organization` 门控），本批未改父包以避免越界。
- 后续 P4-wire 可按 `JAVSP_*` 开关在两个实现间灰度/shadow，并复用 `recover(output, confirmed_stopped=true, expected_pid=<worker pid>)` 在 worker 退出后清理中断事务。
