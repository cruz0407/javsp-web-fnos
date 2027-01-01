# 342 · 修复任务收尾回收内存和文件页

`internal/memmon` 负责采样，不执行回收。复用 `internal/filepages` 已有的 Linux `FADV_DONTNEED` 调用，增加 `ReleaseFD` 入口，避免将已锚定文件重新按绝对路径打开。Go 堆回收使用与项目诊断入口相同的 `debug.FreeOSMemory`，不调用诊断 HTTP 接口。

- 统一在已启动的 run/restore/cleanup 工作协程退出时处理，任务栈及局部缓冲已退出；沿用 Runner 的进程 Wait、管道与监控退出机制。取消上下文、释放租约、清理 runCancel 和进度后调用一次 FreeOSMemory；不在状态更新、API 请求、锁或每个阶段里强制 GC。未启动的排队取消没有分配修复资源，不触发。补上回滚后摘要异常路径的 fd/锁释放。
- Linux 在释放源或已安装目标的锁前使用原 fd。成功回封后的 raw.h264、rebuilt.mkv 改走与异常收尾相同的工作目录清理入口；临时文件（含 candidate.part、original.partial、restore.part）删除前、original.bak 删除检查前或保留并关闭工作目录时，按私有目录 fd + openat2 禁止跨挂载/符号链接，仅提示普通单链接文件。复制中断对仍打开的临时 fd 处理，避免 close 出错重复操作已复用 fd。成功替换的候选随正式路径复验 fd 释放。无全局清缓存、无新增删除权限、无改动低优先级策略。失败仅固定文案，不将路径、错误正文带入日志，不改变任务状态。
- DONTNEED 是建议，不保证脏页、正在使用的页立即释放；同一 inode 的其他读者可能重新读盘。FreeOSMemory 只影响本进程，可能有短暂 GC 成本，不承诺 RSS 下降固定数值。

Windows Go 1.22.12：`go/` 下 `go test -count=1 ./internal/{videorepair,filepages}` 和 `go vet ./internal/{videorepair,filepages}` 通过；`TestJobReclaimsAfterExit` 使用真实临时 SQLite 和注入任务体，验证成功/保留、构建失败、验证失败、取消、中止、回滚的终态落库与释放后调用一次。`GOOS=linux go test -c -o <tmp>/pkg.test ./internal/<pkg>` 分别编译两包、`GOOS=linux go vet ./internal/{videorepair,filepages}` 通过。Linux `TestLinuxReclaimFailureIsAdvisory` 注入 EIO 并核对各 inode、备份保留及删除、原文件不变。本机无 WSL/Docker，Linux 系统调用测试仅交叉编译，未实测持续修复的 RSS/页缓存或吞吐。可单独 revert 本提交回退 342，不影响 341。
