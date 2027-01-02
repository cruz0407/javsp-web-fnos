# 360 · 候选文件权限/ACL 回读不一致改为 best-effort 保留（不阻止替换）

基线 `0290a069`（已 `git fetch origin main` 核对与 origin/main 一致，含 356/357/358）；独立 worktree，仅修改 `go/internal/videorepair/{xattr.go,xattr_linux.go,files.go,files_linux.go,pipeline.go}`、对应测试与本报告。未 push、未部署、未接触生产或真实原片。

## 按业主要求调整后的口径

业主要求：“不是我只要，可以替换源文件就行，我不管这那”。因此候选/恢复暂存 inode 对源 owner/mode/xattr/ACL 改为 **best-effort 保留**：能写就写、能复制就复制、能按顺序收敛就尝试收敛，但最终回读不完全一致时**不再作为替换/恢复门禁**，只记录安全、非阻塞、无路径/属性名/属性值的 warning 事件。保留真正内容/数据安全门禁。

## 根因分类（实际证据与推断分开）

- 实机证据（来自任务记录，未访问真实文件）：批次 `b_ea12a33038c654e7`、任务 `j_11025ee834a2b624`（JUR-020）源文件 mode=33221 decimal → 权限位 0705，uid/gid=0/0，nlink=1，源属性含 `system.trim_acl`；流程已到 `backup_ready`，旧 `prepareWithAttrs` 抛出 `CONFLICT · 待替换文件权限或扩展属性/ACL 回读不一致`，原片未被替换、备份保留。
- 旧代码：`xattr_linux.go prepareWithAttrs` 最终把 `!matchXattrs(fd, src.xattrs) || uid/gid 不等 || mode&07777 != src&0777 || nlink != 1` 合并成同一错误，无法从错误/事件分辨具体字段。
- 合成 Linux 复现（注入 syscall 模拟 fnOS 行为）：写 `system.trim_acl` 后内核对 mode 做 ACL 投影（0705 → 0755），随后 `Fchmod(0705)` 又会重写/规范化 `trim_acl`。因此旧顺序（先 chmod 再写 trim_acl）下最终回读会命中 **mode 不一致**，或内核规范化导致 **xattr（trim_acl 字节）不一致**；两者旧文案相同。真实 fnOS 上究竟是 mode、trim_acl 还是二者同时不一致未在真实 NAS 上观测，报告中不做断言；新实现会分别给出 `mode` / `xattr` 的安全类别，便于后续从事件判断。

## 实现

1. **分离字段分类与安全文案**（`xattr_linux.go`）
   - `inspectCandidate` 分开比较 xattr（只分“数量/类别不同”与“值不同”，从不输出属性名/值）、uid/gid、mode、nlink。
   - 最终不再因 mode/owner/xattr/ACL 不一致返回错误；只在 `work.attrWarnings` 记录固定 token：`mode`、`owner`、`xattr`。
   - candidate nlink != 1 仍 fail-closed（结构门禁）；candidate 普通文件/size>0/单链接/特殊位检查、`readXattrs` 的受保护属性与 64KiB/256/255 边界、Utimes/fsync 失败仍保持原子且阻断。
   - 所有属性写入/清除/移除失败都转为 best-effort 计数，不再携带底层错误或敏感名称。

2. **有序、有限次收敛后 best-effort 保留**（`xattr_linux.go`）
   - 保持原有顺序：清除候选继承 access ACL → 清理源没有的继承属性 → 写 `user.*` → chown → chmod → `restoreSystemAttrs`（access ACL → 其他允许属性 → trim_acl clear/write → `security.NTACL`）→ 再清理写回后新出现的额外属性。
   - 追加最多 `maxAttrFixRounds = 2` 轮修复（总计 ≤3 次应用）：每轮重读当前候选快照；若 xattr 不同先重写 ACL/trim_acl，若 mode 不同再 chmod（写 trim_acl 后被投影的 mode 可在下一轮恢复；chmod 改写的 ACL 也在下一轮回写）；owner 不同补 chown。每轮都基于真实 fd 回读，无猜测。
   - 收敛成功则字段完全一致且不产生 warning；仍不一致（例如内核规范化使 trim_acl 字节永不可能等于源值，或 chmod 被拒）则记录安全 warning 并继续替换/恢复，不弱化成功判定为“完全一致”。

3. **暂存身份绑定与替换门禁**（`files.go`、`files_linux.go`、`pipeline.go`）
   - `WorkDir` 增加 `preparedAttrs`（候选实际回读快照）与 `attrWarnings`；`prepareWithAttrs` 末尾用实际 Fstat 记录 `prepared`（含实际 mode/uid/gid/mtime/ctime）与实际属性快照，不再要求等于源。
   - `atomicReplace` 改为对比候选当前状态与 `work.prepared` / `work.preparedAttrs`（防止准备后被篡改），仍保留源属性快照一致检查、源身份/父目录校验、同文件系统校验、rename+目录 fsync。
   - `postReplace` 身份校验仍严格要求正式路径 dev/ino/size/mtime/mode/uid/gid/nlink 与已安装候选一致；不再用源 xattr 快照否决已安装结果，仅在目标属性与候选快照不同时记录 `post_verify/attr_best_effort_warning`。
   - `pipeline.go` 新增 `recordAttrWarnings`：把候选准备/恢复/回滚后的 warning token 排序去重后写成 `attr_warning_<mode|owner|xattr>` 事件（如 `replacing/attr_warning_mode_xattr`），不包含路径、片名、属性名或值。

4. **保留的原安全边界**
   - `unsafeXattr` 名单及 `restoreSystemAttrs` 防御性跳过（绝不写受保护/危险属性）、`snapshotXattrs` 边界；不引入任意属性写或提权。
   - 源 Resolve/身份/flock、候选普通文件/size>0/单链接/同文件系统、备份 0600/独立复制/摘要复读/ready、原子 rename+父子目录 fsync、替换后身份+内容复验、失败回滚、手动恢复、磁盘空间与快速结构校验/ctts/PTS/音频门禁均未放宽。
   - Linux 暂存 syscall 注入点（`readCandidateXattrs`、`setCandidateAttr`、`getCandidateAttr`、`removeCandidateAttr`、`chmodCandidate`、`chownCandidate`）仅用于测试模拟，生产默认等同原 unix 调用。

## 验证

Windows Go 1.22.12：
- `go vet ./internal/videorepair`、`go test -count=1 ./internal/videorepair ./internal/wire`：通过。
- `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go vet ./internal/videorepair`、`go test -c ./internal/videorepair`：通过。

QEMU TCG（Alpine Linux virt 内核，无网络、无宿主盘；tmpfs 与 btrfs 各跑一遍，原有测试选择集 + 新增测试）：
- `RESULT /tmp <nil>`、`RESULT /btr <nil>`，`FAIL` 0 处、`SKIP` 0 处。
- 新增 Linux 测试 `TestLinuxTrimACLMode0705BestEffort`：
  - `converged`：0705 + 模拟“写 trim_acl 改 mode、chmod 回写 trim_acl”下有限轮收敛，最终 mode=0705、属性完全匹配、无 warning，替换成功且备份不变；
  - `normalized_mismatch`：模拟内核规范化使 trim_acl 字节永不同，候选最终 mode/xattr 均不一致仍替换成功，产生 `xattr`+`mode` 安全 warning，备份与内容门禁不变；
  - `chmod_denied`：chmod 一直 EPERM，仍替换成功并产生 `mode` warning。
- `TestLinuxRestoreAttrBestEffortNoBlock`：`restore.part` 同时模拟 chmod 失败与 `user.*` 写入失败，`ApplySourceAttrs` 不阻断、产生 `mode`+`xattr` warning，`AtomicReplace` 成功恢复原片内容，备份完整。
- `TestAttrWarningEventSafe`：warning token 去重排序、仅产生 `attr_warning_mode_xattr` 事件、不泄露路径/名称/值；空 warning 不发事件。
- 更新/保留回归：`TestXattrInheritedVendorACL`、`TestXattrClearInheritedAttrs`（属性写/移除失败计数且不报错、unsafe 仍拒绝且不调用写入）、`TestXattrListBoundsAndRace`、`TestXattrSnapshotPolicy`；Linux `TestLinuxXattrTransaction` 的 unsupported/unremovable 改为 best-effort 成功并断言 warning，hardlink/late/source/inherit_unsafe 仍失败回滚且原片/备份完整；`TestLinuxRestoreStagingInheritedAttrs` 等既有 341/344/350/354/356/357/358 相关用例通过。

## 未验证项

- 未在真实 fnOS 内核上验证 `system.trim_acl` 的写入投影/规范化具体行为，也未对实机批次 `b_ea12a33038c654e7` 或真实原片重跑；上述“写 trim_acl 改 mode、chmod 改 trim_acl”为按任务要求的注入模拟。
- 标准 Linux/QEMU 的 tmpfs/btrfs 不支持 fnOS 专有 `system.trim_acl`，相关路径由注入测试覆盖。
- 未验证真实 6GB 文件替换耗时、断电恢复或生产 NAS 权限；Windows 沙盒无法观测 Linux mode/uid/gid。
- 未 push、未部署、未修改生产数据或真实原片；回滚可 revert 本提交，不要删除未决备份或旧工作目录。
