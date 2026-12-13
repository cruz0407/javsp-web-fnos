# 164-B 飞牛旧海报写入侧修复（合并 164-D）

基线：`2e402c00`；合并 D 分支 `fix/164-D-poster-trace`（`82cc25ea`）的报告与测试。
本分支只改写入侧：`javsp_web/fnos_bridge/runner.py`、`state.py`、`trimdb.py`；不写 NAS、不触发真实同步。

## 修复映射

| 链 | D 结论 | 本分支实现 | 覆盖测试 |
|---|---|---|---|
| F1 `_write_webp` 失败 | 失败被吞仍记成功 | `sync_artwork` 把失败种类放进 `errors`，`handle_nfo` 返回“失败”，`run_once` 走 `mark_failure` 留 pending 重试 | `test_failed_webp_write_keeps_entry_retryable`、`test_webp_failure_is_not_marked_as_success_and_retries` |
| F2 `update_artwork` 失败 | 图片落盘但引用未写仍记成功 | 异常穿出 `sync_artwork`；`handle_nfo` 记录后返回“失败”，条目留待重试 | `test_failed_db_artwork_update_keeps_entry_retryable` |
| F3 同名同尺寸 + mtime 保留 | 签名相等被清队列 | `_artwork_changed` 按内容哈希比对（entries 保存写入时的 `src` 标记、`hash`、`tgt` 标记），命中则把事件标记 `verify_artwork` 强制真正写一次；legacy 条目无 stamp 时同样不跳过 | `test_same_size_same_mtime_rescrape_replaces_old_poster` |
| F4 只匹配目录行 | 影片行保留旧引用 | 新增 `TrimDB.items_for_directory`，一次更新目录行与直属影片行 | `test_stale_video_row_follows_directory_reference` |
| F5 目标图缺失 | 增量不补 | `_repair_candidates` 每轮核对 stamp 记录的目标文件与影片/目录引用，漂移或缺失即加入本批；全库另按 `verify_artwork` 重编码比对 | `test_missing_target_file_is_repaired_without_a_signature_change`、`test_missing_target_is_repaired_by_incremental_sync` |
| 二次同步 | — | stamp 的 `src`/`hash`/`tgt`/`refs` 与 `_artwork_reference` 共同保证不重复编码/写库 | `test_repeated_batch_does_not_rewrite_unchanged_target`、`assert_zero_writes` 系列 |

时序链（重刮/补图完成后入队、30 秒合批、入队不推进基线、补图完成走增量）由 D 的绿测锁定，未改动。

## LIKE 转义评估

`items_for_directory` 用 `path = ? OR path LIKE ? ESCAPE '\'`，对目录前缀里的 `\`、`%`、`_` 逐字符转义；随后在 Python 端只保留直属子项，避免父目录封面落到嵌套影片。
不按 `type IN ('Video','Directory')` 过滤：`update_item` 会把影片行的 `type` 写成 `Movie`，限制类型会漏掉已同步过的影片行。多影片目录本身不走 `sync_artwork`，影响面不变。

## 内容版本化文件名

未采用（F6）。路径继续按 item guid 复用，靠 entries 里的内容哈希与目标标记判定是否需要重写；把内容哈希写进文件名需要旧文件清理与影片/目录行同时换引用，且飞牛按路径缓存的假设本机无法验证。等真实飞牛环境确认后再定。

## 验证

```bash
python -m pytest -q tests/test_fnos_poster_refresh.py -p no:cacheprovider
# 12 passed（合并前 7 passed / 5 failed）
python -m pytest -q tests/test_fnos_bridge.py tests/test_fnos_incremental.py \
  tests/test_fnos_automation.py tests/test_fnos_database.py tests/test_fnos_path_map.py \
  -p no:cacheprovider
# 89 passed
python -m pytest -q tests/test_fnos_writes_164b.py -p no:cacheprovider
# 10 passed
```

上述 7 个文件合计 111 passed；其余飞牛测试（`test_fnos_bridge_api.py`、`test_fnos_database_delete.py`、`test_fnos_path_io.py`、`test_fnos_video_match.py`）47 passed。

## 未验证

- 未连接真实 NAS/飞牛影视库；飞牛客户端/服务端缩略图缓存（F6）未验证。
- 未覆盖多影片目录、fanart 单独同尺寸替换、fnOS 重建条目后的缓存路径。
- 定时同步与真实 30 秒合并窗口只由单元测试替身覆盖。