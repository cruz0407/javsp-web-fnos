# 350 · 修复候选暂存文件继承扩展属性被误拒

基线：fetch 后 HEAD 与 origin/main 均为 `c4d825a0`；在独立 worktree 修改。源文件快照/危险属性名单/总量与数量边界、权限/属主/模式/ACL、原子替换、备份回滚与删除门禁均未改变。未推送、未部署、未改生产或原片。

## 根因

`prepareWithAttrs`（候选 `candidate.part` 与恢复 `restore.part` 共用）读取暂存 inode 当前扩展属性后，除 `system.posix_acl_access` 与 `system.trim_acl` 外，只要候选存在源快照没有或值不同的属性，就直接返回 `CONFLICT · 待替换文件扩展属性与源文件冲突`。暂存文件由 ffmpeg/mkvmerge 或恢复副本在私有工作目录新建，可能从工作目录、父目录或文件系统继承允许的 `user.*`、厂商/SMB/安全描述符等属性；合法候选会在预处理阶段被误拒。该函数只打开并修改工作目录下的暂存 inode，锁定的源 fd 与源属性快照保持不变。

## 处理

1. `xattr.go` 增加 `clearInheritedAttrs`，`xattr_linux.go` 在候选/恢复暂存 inode 的属性快照上逐项移除源快照没有、且不属于 `system.posix_acl_access`/`system.trim_acl` 的继承属性；移除通过既有锚定 fd 的 `Fremovexattr` 完成，任一项失败即按固定文案返回 `CONFLICT`，不在错误、日志或报告中输出属性名、属性值、真实路径或片名，不替换原片。`unsafeXattr` 命中的属性仍在 `readXattrs` 与清除辅助中拒绝，不会被清除或覆盖绕过；候选属性列表、合计值、数量与名字边界检查保持不变。
2. 源快照已有的同名属性不再因值不同直接冲突：`user.*` 由原有写入循环覆盖为源值，其他允许属性由 `restoreSystemAttrs` 按原顺序写入（访问 ACL、其他属性、`trim_acl` clear/write、SMB 描述符），随后仍用 `matchXattrs` 对源快照逐字节回读。chown/chmod 或厂商 ACL 恢复后若又出现额外属性，再核对清除一次；任何写入、移除或最终回读失败都保留原片与已就绪备份并返回 `CONFLICT`。
3. 保留既有职责划分：`system.posix_acl_access` 仍先于 chmod 清除并由 `restoreSystemAttrs` 恢复，`system.trim_acl` 仍由 `restoreSystemAttrs` clear/write 处理；`user.*` 仍在属主/模式设置前写入。`candidate.part` 与 `restore.part` 走同一 `prepareWithAttrs`，源 fd 只读，源属性快照不被修改。

## 验证

- 新增可移植测试 `TestXattrClearInheritedAttrs`：仅清除源没有的继承额外属性；保留同名属性供覆盖；跳过访问 ACL/`trim_acl`；源值覆盖后属性集合逐字节相等；移除失败返回固定 `CONFLICT` 且不泄露属性名或底层错误；unsafe 继承属性被拒绝且不会调用移除。
- Linux 测试：新增实际暂存文件继承场景——源没有的额外 `user.*`、源已有但值不同的 `user.*`、继承访问 ACL（源有/无）、继承的允许厂商与安全描述符属性被清除或覆盖、注入不可移除属性失败、unsafe 继承属性被拒绝；失败场景均核对候选未替换、原片字节与属性完整、备份保留；`restore.part` 继承额外用户/ACL/厂商属性经 `ApplySourceAttrs` 后精确等于源属性。成功场景断言准备后候选、替换后目标及恢复后文件的属性集合逐字节等于源快照。
- Windows Go 1.22.12，`go/` 下 `go test -count=1 ./internal/{videorepair,filepages}`、`go vet ./internal/videorepair` 均通过；`GOOS=linux go vet ./internal/videorepair` 与 `GOOS=linux go test -c -o <临时文件> ./internal/videorepair` 通过。
- 本地 QEMU TCG、Alpine Linux virt 内核、tmpfs 与 btrfs 分别运行、无网络、无宿主盘挂载：执行 `-test.v -test.run 'TestLinux(Xattr|FS|Reclaim|Private|Vendor|Work|RestoreStaging)|TestXattr|TestJobReclaimsAfterExit|TestClear|TestAutoThreads|TestDerived|TestDisplayTimeline|TestValidateCandidateVideoEdit|TestApplyCandidate|TestDefaultPolicy|TestPolicyValidation|TestVAAPIRequires|TestReflink'`，两种文件系统均为 `RESULT <nil>`，无 FAIL、无 SKIP。覆盖原有访问 ACL/`trim_acl`/属主/模式、私有工作目录、页回收、备份恢复与删除门禁，以及本次继承属性清除/覆盖/拒绝与恢复暂存用例。

## 未验证与回滚

- `TestIntegrationXattrProbeBuildVerifyReplace` 已调整为：候选继承属性应成功替换，并保留不可写属性与硬链接拒绝用例；需要真实 ffmpeg/ffprobe/mkvmerge 与夹具目录，本环境未执行。
- 标准 Linux 不具备 fnOS 专有内核语义；实机新失败样本未在真实 NAS 上重跑，未验证真实继承属性的写入/清除权限细节或全片结果。
- 回退可 revert 本提交；不要删除未决备份或旧工作目录。未推送、未部署、未修改生产数据或原片。
