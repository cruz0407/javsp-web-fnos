# 341 · Linux 修复保留 xattr / ACL

基线：fetch 后 HEAD 与 origin/main 均为 `69508c80`。批次 `b_c151507e93222255` 六例在 335 后已过 Probe；执行时 `Resolve` 看到 `Flistxattr` 长度非零即报 CONFLICT，早于构建，与帧率无关。仅放行源仍会在候选检查失败或随 inode 替换丢失权限。日志只证明属性列表非空，不证明是哪种属性；没有已授权的 NAS 只读入口，未访问真实文件。SMB DOS 标记、NT 安全描述符、POSIX 访问 ACL 是兼容目标，不是六例的实测结论。上线前请管理员仅在本地按允许类别统计名称和数量，未知名称脱敏，不导出路径、片名或值。

## 处理与回滚

- 原 openat2 路径限制、普通文件/单链接/特殊位门禁保留，非阻塞打开防 FIFO 挂起。flock 后从 fd 读取内核可见属性；名称列表和合计值各 ≤64 KiB，≤256 项，名字 ≤255 字节。允许 `user.*`（含 `user.DOSATTRIB`）、`system.posix_acl_access`、`security.NTACL`。普通文件不接受目录 default ACL、capability、签名、安全标签、其他特权/未知类型。不提权；读写不允许、超限、读回不一致均停止；不记录名字或值。无法发现内核对当前进程隐藏的属性。
- ffmpeg 生成 candidate.part；原全片 Verify、摘要和私有备份复读后才准备替换。受保护目录 fd 下 O_NOFOLLOW 打开单链接候选，拒绝额外/冲突属性，移除临时继承的 access ACL，依次写用户属性、属主、精确 mode（不将 000 放宽）、access ACL 和 NTACL，保持候选当前时间/恢复原 mtime，fsync 并逐字节回读。rename 前复核源及候选的属性、身份、ctime、链接数；正式路径重开后再比较权限与属性，异常保留备份。保留原 rename、目录 fsync、复验与删除门禁。flock 是协作锁，最后检查和 rename 间仍依赖受控目录。
- 替换前失败走既有临时清理，原片不变，已就绪的 original.bak 保留 0600，不向备份授予原 ACL。回滚/恢复从锁定的已安装目标继承属性快照、使用原记录的属主/权限/时间；未持久化属性，不能从裸备份重建后续被外部改写的历史属性。代码回退可 revert 本提交（恢复原拒绝策略），不要清除未决备份。

## 验证

Windows Go 1.22.12，`go/` 下 `go test -count=1 ./internal/videorepair`、`go vet ./internal/videorepair`、`GOOS=linux go test -c -o <tmp>/341.test ./internal/videorepair`、`GOOS=linux go vet ./internal/videorepair` 通过。可移植测试覆盖空值、名字/值边界、非法列表与拒绝策略。Linux 测试包含多属性、二进制、ACL、替换/恢复、候选冲突、硬链、准备后篡改源/候选、备份与清理。系统不支持 xattr/ACL 时对应测试 skip。

本机无 WSL/Docker，Linux 测试仅编译，未实际执行。待在隔离 Linux 受支持文件系统执行 `go test -v ./internal/videorepair -run 'TestLinux(Xattr|FS)'`；用 `scripts/next_go_repair_editlist_fixture.py` 生成 335 结构夹具，配置真实 ffmpeg/ffprobe/mkvmerge 和 `JAVSP_REPAIR_INTEGRATION=1 JAVSP_REPAIR_EDITLIST_FIXTURE_DIR=<dir>` 后执行 `go test -v ./internal/videorepair -run TestIntegrationXattrProbeBuildVerifyReplace`（各组 Probe→Build→Verify→备份→替换→恢复，并测冲突保留）。真实六例属性、容器写权限及修复结果尚未核验。未推送、部署或修改生产数据。
