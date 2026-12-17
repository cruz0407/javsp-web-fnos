# 191·P4b1 Go 文件组织/rename parity 交付报告

- 基线：`origin/go-full@dd9198ee`
- 分支：`cruz0407/191-p4b1`
- 范围：仅新增 `go/internal/organize/`（实现 + 表驱动/fixture 测试 + `testdata/` + 本报告）；**未改** wire / Python 业务 / 其他 Go 包。Python 路径保持默认不变。
- 对应依据：`191-full-go-plan.md` §P4；`191-study-providers.md` R1 §4.11。
- 本批边界：文件组织纯逻辑、目录锁、manual cover/fanart marker 保护、多部分/分 P 命名、路径归一，以及无 journal 的文件发布/进程内回滚；**事务 journal/recovery（`.javsp-txn-*/journal.json`、`transaction_recovery.py` 对应恢复、stale 事务检测）留 P4b2**。

## 1. 交付内容

| 文件 | 内容 |
|---|---|
| `doc.go` | 包说明与 P4b1/P4b2 边界 |
| `paths.go` | `Policy`（`never/always/larger/newer`）；`Movie.OrganizationPaths`（对齐 `datatype.py:organization_paths`，自动 `1..N` 与显式分 P 编号、`-CD<n>`、保留各源扩展名、`zip` 长度截断、Python `os.path.splitext` 前导点语义）；`Movie.OrganizationConflicts`（`lexists` 目标 + 同 stem 视频扩展名集合，casefold）；`Movie.PrepareOrganization`（对齐 `prepare_organization`：preexisting 排除 `.javsp-txn-*`/`.javsp-organize.lock`、视频冲突策略比较 `samefile`/size/mtime_ns、非普通文件冲突报 `File exists: <abs>`、`never` 下既有 NFO/海报/fanart/备用图片扩展名/`extrafanart` 图片资产保护）；`ResolveOutput`/`NormalizeTarget`/`LogPath`（输出目录 resolve、拒绝符号链接与越界目标、拒绝锁路径、跨盘日志路径回退绝对路径） |
| `markers.go` | `ManualCoverMarker`/`ManualFanartMarker` 常量；`ManualCoverProtected`、`ManualFanartProtected`、`ManualPosterPreserved`、`ManualFanartPreserved` 对齐 `organization.py`；有效性复用 `internal/artwork.ValidImage`（解码/尺寸上限/占位图识别） |
| `lock.go` | `AcquireLock`/`DirLock`：输出目录创建+resolve、`.javsp-organize.lock` 以 `O_CREATE|O_EXCL|O_WRONLY` 0600 独占创建、写入 `{"pid": ..., "id": <32hex>}` 并 `fsync`、冲突返回 `*LockedError`（含锁路径，不覆盖既有锁文件）、`Release` 幂等删除 |
| `rename.go` | `Movie.RenameFiles`：加锁后执行 `prepare_organization(policy, include_assets=false)`；冲突/重复目标/越界/符号链接/缺失源在变更前校验；所有源先 stage（同 FS `os.Link`，跨设备 `copy+fsync+mode/mtime`，硬链接跨设备失败）；冲突目标按签名校验后备份、`os.Link(staged,target)` 独占发布并 `syncDirectory`；提交前复核源/输出签名；失败进程内回滚已发布目标与备份；成功后仅非 hardlink/非同文件源清理，清理失败返回 `*RecoveryRequiredError` 并保留暂存。**未写 journal、未实现 crash 恢复**（P4b2） |
| `sync_unix.go` / `sync_windows.go` | `syncDirectory` 对齐 `organization.py`：非 Windows 对目录 `fsync`，Windows no-op |
| `linkerr_unix.go` / `linkerr_windows.go` | 跨设备/权限/不支持硬链接的 errno 回退判定（对应 `EXDEV/EPERM/EACCES/ENOTSUP/EOPNOTSUPP`） |
| `errors.go` | `InvalidPolicyError`、`FileExistsError`、`LockedError`、`RecoveryRequiredError` |
| `testdata/naming_cases.json` | 8 个占位编号命名夹具（单文件/多部分自动/显式编号/单分片重试/显式 0 编号/前导点文件/编号短于文件/空文件列表），全部用 `TEST-001..TEST-008`，不含显式标题字符串 |
| `*_test.go` | 表驱动 + 临时目录构造：命名 fixture、`splitext`、冲突扫描、preexisting、四种覆盖策略（含相等/不同扩展名/同文件）、非文件冲突拒绝、资产保护矩阵、路径归一/越界/符号链接/日志相对路径、marker 保护（PNG/损坏图/缺图/目录 marker）、锁独占/内容/释放/残留锁不覆盖、rename 单文件/硬链接/多部分/重试编号/冲突前置/策略表/跨扩展名替换/发布失败回滚/跨设备 copy 回退/硬链接跨设备拒绝/重复目标/越界/缺失源/源变更回滚/同文件 no-op |

## 2. 对齐规则明细

1. **命名**：`part_numbers` 为空时：多文件自动 `1..N`，单文件无后缀；显式列表按 `zip(part_numbers, files)` 截断，元素（含 `0`）生成 `-CD<n>`；扩展名取对应源文件最后一个后缀，采用 Python `os.path.splitext` 语义（`.mp4` 视为无扩展名）；目标为 `save_dir/basename[-CDn]<ext>`。
2. **冲突**：目标本身若 `lexists` 则入列；`save_dir` 中同 stem（casefold）且扩展名属于 20 个视频扩展名（含 `.strm`）的文件入列；`.nfo`/字幕/文本与不同 stem 不入列。
3. **prepare_organization**：非法 policy 抛 `InvalidPolicyError("Invalid existing file policy")`；`OrganizationReplaced` 每次重置；preexisting 忽略 `.javsp-txn-*` 与 `.javsp-organize.lock*`；视频冲突非普通文件或符号链接直接 `FileExists`；同文件 `samefile` 跳过；`always`、`larger`（严格大于 size）、`newer`（严格大于 mtime_ns）以外返回 skip 并写 `NewPaths`/`LastSkipReason=existing_video`；`include_assets && policy=="never"` 时检查 NFO、fanart/poster 原路径、同 stem 全部图片扩展名、`extrafanart` 下全部图片（`lexists`，含悬空符号链接），命中返回 skip（`existing_assets`）。
4. **marker 保护**：marker 必须是普通文件（跟随符号链接语义与 `Path.is_file` 一致）；`preserved` 同时要求 marker 存在且图片可解码、非已知 DMM 占位图；cover/fanart marker 互不影响。
5. **锁与路径归一**：锁文件 `O_EXCL` 原子独占，已存在（含残留/空文件）不覆盖并返回带路径的锁定错误；输出目录先 `MkdirAll` 再 resolve；目标必须绝对归一、非符号链接、resolve 后位于输出目录内且不等于锁路径；日志相对路径跨卷失败回退绝对路径（修复 `os.path.relpath` 跨盘 `ValueError` 场景）。
6. **rename 发布语义**：策略/冲突在锁内二次校验；重复目标在任何写入前失败；所有源先 stage（跨设备 copy 后校验 size 与 source 签名）；冲突先备份为 stage 硬链接并复核签名再移除；发布使用 `os.Link(staged,target)` 独占，晚到目标文件不会被覆盖；每目录发布后 `fsync`；提交前校验全部源与输出签名；失败逆序删除本次发布并恢复备份；成功后仅当所有输出仍完整才删除非硬链接源。
7. **P4b2 留项**：`.javsp-txn-*/journal.json` 持久化状态机、stale 事务检测与 `RecoveryRequired` 锁进入行为、`transaction_recovery.inspect/recover`、`MovieTransaction.stage_assets`/`image_partial`/`publish_image` 资产暂存发布、`signature`/`atomic_text` 复用（`atomic_text` 已由 P4a `internal/nfo` 覆盖）。

## 3. 测试与验证

环境：`go1.22.12 windows/amd64`（Go 路径 `/c/Users/CRUZ/tools/go/bin`）。

```sh
export PATH=/c/Users/CRUZ/tools/go/bin:$PATH
cd go
go test -count=1 ./internal/organize
go test -count=1 ./...
go vet ./...
GOOS=linux CGO_ENABLED=0 go build ./...
gofmt -l internal/organize
```

结果（本批）：

- `go test -count=1 ./internal/organize`：全绿（本包全部用例通过）。
- `go test -count=1 ./...`：全绿（含既有全部 Go 包）。
- `go vet ./...`：无输出。
- `GOOS=linux CGO_ENABLED=0 go build ./...`：通过。
- `gofmt -l internal/organize`：无输出。
- Python 交叉核对：用 `vendor/JavSP` 的 `Movie.organization_paths()` 跑 `testdata/naming_cases.json`，8/8 命名为逐项一致；marker 判定 `manual_cover_protected`/`manual_fanart_protected` 与 Go 一致。

## 4. 后续（不属于本批）

- P4b2：在 `go/internal/organize` 补齐 durable journal/recovery、stale `.javsp-txn-*` 进入保护、`transaction_recovery.inspect/recover`、图片部分发布与 MovieTransaction 资产暂存，并补充 crash/恢复夹具。
- P4-wire：由配置控制 Python/Go 组织路径切换；本批未接线，Python 仍为默认。
