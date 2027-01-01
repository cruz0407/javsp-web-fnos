# 347 · 修复阶段内及时释放文件页缓存

基线 `f54d02b7`（345/346 已合入）。本提交只调整 `go/internal/videorepair` 阶段内页缓存释放与中间产物删除时序，没有改动无损重建参数、345 快速校验/保留备份默认、346 FICLONE 独立 inode 备份与源单次摘要、ACL/xattr 保留、原子替换/回滚/恢复及删除门禁，也未涉及全局 `drop_caches`、cgroup 写入、生产环境或真实原片。

## 修改点

| 文件 | 位置 | 行为 |
| --- | --- | --- |
| `build.go` | `build()` | mkvmerge 产出并通过尺寸校验的 `rebuilt.mkv` 后，先 `removeIntermediate("raw.h264")` 再启动回封；回封产出并通过校验的 `candidate.part` 后，在候选编辑表调整/摘要之前 `removeIntermediate("rebuilt.mkv")`。回调为空也安全；失败清理时缺失文件由清理入口兼容。 |
| `files.go` | `fsOps` / `FileSystem.ReleaseWorkPages` | 新增仅提示、不删除、不改身份的私有工作文件页释放入口（白名单工作文件名，非 Linux/沙箱为空操作）。 |
| `files_linux.go` | `reclaimWorkPages(work, name, syncFirst)` | 复用 342 的 `releasePages`（`filepages.ReleaseFD` → `FADV_DONTNEED`），沿用 `openat2` + `RESOLVE_BENEATH/NO_SYMLINKS/NO_XDEV` 与普通单链接校验。`syncFirst=true` 时先 `fsync` 再提示；打开/校验/`fsync` 失败只输出固定无路径日志 `videorepair: work file page release skipped`，advise 失败输出 `videorepair: file page release hint failed`，均不影响返回值/任务状态/回滚。 |
| `files_linux.go` | `copyFromSource` | 源摘要（最后一次源内容读取）完成且 `Fstat(src.fd)` 身份校验仍在锁内通过后，对已锚定源 fd 直接调用 `releasePages(src.fd)`（只读源无需 fsync）；不 close、不释放 flock、不动 parentFD，后续 `VerifyParent`/身份/元数据检查照旧。`original.partial` 的页不在此处丢弃，避免备份复读被迫二次读盘。 |
| `files_linux.go` | `hashWorkFile` | 摘要/复读校验通过后 `reclaimWorkPages(work, name, true)`：`fsync` 使页变干净后丢弃。覆盖 `candidate.part` 摘要后（备份复制前）与 `original.partial` 复读校验后（重命名为 `original.bak` 前），也覆盖清理/恢复时的 `original.bak` 复读。 |
| `files_linux.go` | `prepareCandidate` | `prepareWithAttrs`（含元数据回读与 `fsync`）成功后、`AtomicReplace` 前调用 `releaseWorkPages(work, candName)`，只丢页缓存，文件保留供替换，不提前删。`applySourceAttrs`（`restore.part`）未加提示，避免替换后复核被迫重读。 |
| `files_linux.go` | `copyBackupRestore` | 恢复副本读取 `original.bak` 完成后、关闭只读 fd 前提示其页缓存；不删备份、不改 345/346 保留门禁。 |
| `files_linux.go` | 既有释放点 | `removeWorkFile`（含早期删除 `raw.h264`/`rebuilt.mkv` 及其它工作临时文件）、`deleteBackup`、`closeWorkDir` 继续在 unlink/关闭前提示；`release` 保留 342 的源/目标终态提示。 |
| `pipeline.go` | `runJob` 替换前 | 备份身份再次核对通过后、写 `replace_intent` 前调用 `ReleaseWorkPages(work, "original.bak")`，仅提示且不删除、不放宽任何门禁。342 的终态 `debug.FreeOSMemory` 保持不变，不在锁内/API 协程/阶段内强制 GC。 |

## 释放时序（成功路径）

1. 抽取：`ffmpeg` 读源写 `raw.h264`。
2. 重建：`mkvmerge` 读 `raw.h264` 写 `rebuilt.mkv`；校验通过后 `raw.h264` 先 `FADV_DONTNEED` 再 unlink，**早于回封启动**。
3. 回封：`ffmpeg` 读 `rebuilt.mkv` 和源音频写 `candidate.part`；校验通过后 `rebuilt.mkv` 先提示再 unlink，**早于候选编辑与摘要**。
4. 快速校验/候选摘要：`hashWorkFile(candidate.part)` 读完后 `fsync` + 提示丢弃候选页（备份复制开始前），文件保留。
5. 备份：`copyFromSource` 用已锁源 fd 做源摘要读取 → 立即提示已锚定源 fd（flock/身份校验保持）→ 写/克隆并 `fsync` 备份；`hashWorkFile(original.partial)` 复读校验后 `fsync` + 提示；随后才 `rename` 为 `original.bak`。
6. 替换前：备份身份复核后提示 `original.bak`；`prepareCandidate` 完成属性回读与 `fsync` 后提示 `candidate.part`；二者都不提前删除；`AtomicReplace` 后保留备份，由既有保留/自动删除门禁处理。
7. 恢复/回滚：`copyBackupRestore` 读完 `original.bak` 后提示备份 fd；`restore.part` 不提前提示以免替换后摘要复核重读。

## 峰值理论下降

记源大小 S、`raw.h264`/`rebuilt.mkv` 约 V、`candidate.part`/备份约 S（生产样本 S≈5.4 GB / 7.9 GB，仅说明数量级，非实测）。

- 旧时序（仅 342 终态释放）：`raw.h264`、`rebuilt.mkv` 在回封成功、候选编辑结束才删除；候选摘要、备份复制阶段源页、raw、rebuilt、candidate、备份页可同时驻留，理论 clean/工作页可叠到约 `S+raw+rebuilt+candidate+backup ≈ 5S`，终态才释放。5.4 GB 源的理论叠加约 27 GB；同容器实测旧版 cgroup peak 10.2 GB（内核回写/回收与并非所有页同时驻留）。
- 新时序：
  - `raw.h264` 在重建校验后即提示+unlink，回封阶段不会与 `source`/`candidate` 同时驻留；回封窗口最多约 `rebuilt+source+candidate ≈ 3S`。
  - 回封后 `rebuilt.mkv` 即提示+unlink；候选摘要后 `candidate` 页先丢弃再进入备份复制；源在最后一次读取（备份哈希）后提示；备份复读后提示；保留备份与候选在替换前各再提示一次。验证/备份/替换阶段同时驻留最多约 `source+backup ≈ 2S`，不再出现 `raw/rebuilt` 与 `source/candidate` 全部同时驻留。
- 因此理论 clean page cache 峰值由约 5S 降至约 3S（单次回封工具运行内的瞬时叠加），阶段间稳态峰值约 2S。`FADV_DONTNEED` 只是建议：脏页、正在使用的页、同一 inode 其他读者或内核回写时机都会影响实际值，不能承诺固定降幅。

## 测试与检查

- 新增/修整 `go/internal/videorepair/reclaim_stage_linux_test.go`（Linux，替换原 Astra 未完成草稿）：
  - `TestLinuxReclaimStages`：断言回封启动时 `raw.h264` 已删、`rebuilt.mkv` 尚在；回调删除顺序为 `raw.h264,rebuilt.mkv` 且各自在 unlink 前恰好提示一次；缺失中间文件清理不重复提示/不误用 fd；备份读取后源 fd 恰好提示一次且 `lockHeld` 保持、`VerifyParent` 与第二次独占 flock 拒绝仍成立；备份复读提示且重命名不换 inode、不提前删；候选摘要后与 `prepareCandidate` 后各提示一次且替换前文件仍在；替换后候选与保留备份内容正确；`copyBackupRestore` 读取备份后提示；终态源释放与保留备份关闭时提示仍生效（342 行为）。
  - `TestLinuxReclaimFailureCleansUpAfterEarlyRemoval`：mkvmerge/remux 失败（含部分产物）后，即使 `raw.h264` 已提前删除，`Manager.releaseWork` 清理仍成功删除工作目录，源内容不变，剩余中间文件在 unlink 前获得提示。
  - `TestLinuxReclaimAdviceFailureIsAdvisory`：注入 `EIO` 的 advice 贯穿构建/摘要/候选准备/替换/恢复副本，流程仍成功、候选正确安装、备份保留，日志只出现固定文案且不含路径。
  - `TestLinuxReclaimDeleteBackupGate`：同 inode / 记录身份不符时拒绝删除并保留备份；合法删除前提示备份且删除后目标不变。
- 新增 `go/internal/videorepair/build_test.go::TestBuildReleasesIntermediatesBeforeNextStage`（可移植，Windows 实际执行）：验证 `raw.h264` 在回封开始前删除、`rebuilt.mkv` 仅在回封成功后删除、回封失败时 `rebuilt.mkv` 保留且 `raw.h264` 已释放。
- 345/346 既有回归：`fast_test.go`、`manager_test.go::TestManagerQuickCheckRetainsDespiteAutoDelete`、`reflink_linux_test.go`（独立 inode/0600/ACL、同 inode 与硬链拒绝、自动删除与保留门禁、崩溃窗口恢复）保持不改并通过交叉编译；`TestLinuxReclaimFailureIsAdvisory`（342 终态提示、备份保留/删除）不变。
- 已执行（Go 1.22.12）：
  - Windows：`go vet ./internal/videorepair ./internal/filepages` 通过；`go test -count=1 ./internal/videorepair ./internal/filepages` 通过；`go test -count=1 -run TestVideoRepairAPIIntegrationFlow ./internal/wire` 通过。
  - Linux 交叉编译：`GOOS=linux go vet ./internal/videorepair ./internal/filepages` 通过；`GOOS=linux go test -c ./internal/videorepair`、`GOOS=linux go test -c ./internal/filepages` 均成功。

## 未验证项

- 当前 Windows 主机没有 WSL、Docker 或 QEMU 可执行文件：Linux 专属系统调用测试（`reclaim_stage_linux_test.go`、`reflink_linux_test.go` 等）仅完成 `GOOS=linux` 编译与 `go vet`，**未在 Linux 内核上实际运行**；在真实 Linux 上仍需复跑 `go test -count=1 ./internal/videorepair`。
- 未用 5.4 GB/7.9 GB 夹具或 NAS 卷实测 cgroup `memory.peak`/`memory.stat`、吞吐或磁盘 I/O 变化；报告中的峰值是 clean page cache 理论叠加。`FADV_DONTNEED` 对脏页、活跃页与并发读者不保证立即释放。
- 未连接生产环境、未推送、未部署，也未接触真实原片；仅本地提交。
