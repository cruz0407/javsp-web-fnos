# 200 — JavSP 整理锁残留导致影片永久无法再整理

基线：`origin/main` = `359c06c1`。分支：`cruz0407/200-lock`。
改动范围：`vendor/JavSP/javsp/organization.py`、`vendor/JavSP/javsp/transaction_recovery.py`、新增 `tests/test_organization_lock_recovery.py`、本报告。
未改 `javsp_web/tasks.py`（finally 的 `recover(..., expected_pid=process.pid)` 语义不变），未改半 Go sidecar 与其它 Go 代码。

## 0. 结论

1. 根因：`OrganizationTransaction.__enter__` 用 `O_EXCL` 创建 `.javsp-organize.lock`，只要锁文件存在就抛
   `RecoveryRequired('目标目录正在整理或上次异常退出，请检查锁文件：…')`，从不判断持有进程是否还活着；
   崩溃/容器重启后残留锁（或残留 `.javsp-txn-*`）会让该影片目录**永久拒绝整理**，只能人工删文件。
2. 修复：进入事务前先做「残留检查」（`_clear_abandoned_state`）：
   - 锁内容 `{pid,id}`（新锁额外记录 Linux `boot` = `/proc/sys/kernel/random/boot_id` 与 `start` = `/proc/<pid>/stat` 第 22 字段）：
     - 持有进程存活且身份匹配 → 保持原 `RecoveryRequired` 文案（`目标目录正在整理或上次异常退出，请检查锁文件：…`）拒绝；
     - 持有进程已死（`/proc/<pid>` 不存在、僵尸态 `Z/X`，非 Linux 走 `os.kill(pid,0)` / Windows `OpenProcess`）→
       调用 `transaction_recovery.recover(output, confirmed_stopped=True, expected_pid=…, expected_id=…)` 自动恢复（回滚/完成清理、删除事务目录与残留锁）后继续整理；
     - PID 复用（容器/宿主重启后 `boot` 变化，或 `start` 与记录不一致）→ 判定为残留，自动恢复；
     - 锁为符号链接/非普通文件 → 拒绝并提示人工移除；
     - 锁为空/非法 JSON：短重试（3×50ms）后仍在 5s 写入宽限期内 → 视为并发写入中拒绝；超过宽限期 → 视为残留自动恢复。
   - 无锁但存在 `.javsp-txn-*` 残留：
     - journal `state == 'recovery_required'`（上次回滚本身失败）或 journal 不可读 → 不自动重试，抛 `RecoveryRequired` 并给出可执行恢复命令
       `python -m javsp.transaction_recovery recover "<output>" --confirm-stopped`；
     - 其它状态（staging/preparing/publishing/committed/committed_cleanup_required）→ 调用 `recover(output, confirmed_stopped=True, expected_lock_absent=True)` 自动恢复后继续整理。
   - 并发安全：`recover` 新增可选 `expected_id` 与 `expected_lock_absent`（在恢复 guard 内复核），
     避免 A 刚恢复完并拿到新锁时，B 的恢复把 A 的新锁/新事务当成残留回滚；默认行为与原 `expected_pid` 完全兼容。
   - journal 额外记录 `pid` 与 `lock_id`（不升 version，`_validated` 校验规则不变）。
3. 测试：新增 `tests/test_organization_lock_recovery.py` 8 个用例：
   死 pid 残留锁 → 自动回滚旧发布并成功完成新整理；活 pid 锁（手写 + 真实活动事务两种）→ 仍 `RecoveryRequired` 且证据保留；
   无锁残留 `.javsp-txn-*`（publishing / committed）→ 自动恢复后继续整理；`recovery_required` 日志 → 仍拒绝并含恢复命令；
   `recover` 的 `expected_id` / `expected_lock_absent` 并发保护。
4. 验证（本机 Windows，Python 3.12）：
   - `pytest tests/test_organization_lock_recovery.py tests/test_core_organization.py tests/test_core_recovery.py` → 30 passed；
   - 相关套件 `test_core_organization / test_core_recovery / test_organization_lock_recovery / test_organization_log / test_core_pipeline /
     test_core_network / test_cover_progress / test_fanart_selection / test_multipart / test_sakura_artwork` → 131 passed, 101 subtests passed；
   - 顺带跑到的 `test_task_scans.py::test_smart_plan_returns_a_task_row_before_any_mount_check` 与
     `test_cookie_e2e_recovery.py` 浏览器 3 个 subtest 失败均在 `origin/main` 基线复现（与本次改动无关，基线环境问题）。
5. 部署说明：Linux 容器内 `/proc` 可用，死进程与 PID 复用均按 `boot`+`start` 精确判定；Windows 用 `OpenProcess`（因 Windows 的
   `os.kill(pid,0)` 会终止进程，未使用）。旧版遗留锁（仅 `{pid,id}`）在 Linux 上仍能判定死 pid，若恰逢 PID 复用且无 `start` 记录则保守视为存活，需人工按提示删除一次。