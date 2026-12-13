# 路线 H：飞牛同步与路径 I/O P0

分支 `perf/nasv2-H-fnos`，基线 `a39484325a7ad2dd65b9e63481904b411d3de157`。

> 计划文件 `docs/superpowers/plans/2026-12-13-javsp-nas-v2.md` 在本工作区、本地分支和
> `origin` 均不存在；本报告按任务单正文与仓库现有 `2026-12-13-javsp-integration.md`
> 的约束执行，未臆造额外的 §2/§3H/§4 要求。仓库也没有
> `javsp_web/fnos_bridge/incremental.py`；增量选择逻辑在 `runner._candidates` 与
> `state.scan_entries`，本路在现有模块内收敛，未新建重复模块。

## 结论

同一目录的结构被三处分别枚举：`state.signature` 用 `Path.iterdir`，`state._video_for_nfo`
再枚举一次，`runner.handle_nfo` 又用 `os.listdir`，且 `_video_candidates` 对目录内每个视频
扩展名逐个 `os.path.isfile`。平铺目录里每个 NFO 都要 stat 整目录一次：

- 1000 部影片（10 个平铺目录 × 100）的增量签名基线做 **304,001** 次 `os.stat`、**1,000**
  次目录枚举；候选 **5,001** 次 stat、**10** 次 `scandir`，签名指纹逐字节一致。
- `collect_nfo_files` 对每个视频调用一次 `nfo_for_video(entry, entries)`，在 100 部平铺
  影片的目录里重复分组/正则 10,000 次；候选改为每目录一次索引。
- `enqueue` 先 `os.walk` 再对目录下的每个视频反查 NFO，并且每次重入都重写
  `reason`/`added_at`，使失败重试的排队顺序被后续刮削事件推后；每次还执行两条
  `SELECT COUNT(*)`。
- `signature` 的缓存以 `nfo_path` 为键且不校验文件状态：NFO/同目录视频被改写、目录被卸载
  后仍返回旧值。候选把缓存拆成“目录快照（按目录 dev/ino/mtime/size 校验）”“NFO 哈希
  （按 NFO size/mtime/ino 校验）”，同级文件 marker 每次重新 stat。

## 测量方法

`tests/perf_fnos_paths.py` 在独立临时目录生成 1000 部影片：10 个平铺目录 × 100 部，
每部 `FILM-nnnn.mp4` + `.nfo` + `.srt`，每目录一张 `poster.jpg`；所有文件写入固定
`mtime_ns`，使基线/候选的签名指纹可直接比较。基线在基线提交的独立 worktree 运行同一份
脚本，候选在当前分支运行。

- Windows 10.0.26300，Python 3.12.10，SQLite 3.49.1，本地 NTFS 临时目录，单机单进程。
- `scan_1000` 为 3 次中位数；`full_sync` 与 `incremental_50` 为一次干净运行；计数通过
  包装 `os.scandir`/`os.listdir`/`os.walk`/`os.stat`/`Path.read_bytes` 与 SQLite
  `set_trace_callback` 取得，计数运行与计时运行分开。
- `incremental_50` 修改 50 个 NFO 后执行 `mode="manual"`；`enqueue_repeat` 对同一平铺目录
  连续 `enqueue` 5 次，输入为 `[目录, 目录内每 10 个视频取 1]`；`for_paths_100` 显式传入
  100 个视频路径。

```bash
python tests/perf_fnos_paths.py --out docs/superpowers/reports/2026-12-13-nas-v2/H/baseline.json
python tests/perf_fnos_paths.py --out docs/superpowers/reports/2026-12-13-nas-v2/H/candidate.json
```

## 前后对比

| 项目 | 基线 | 候选 | 变化 |
|---|---|---|---|
| 全库同步 1000 部 | 26.0 s | 14.0 s | 1.86× |
| 无变化扫描 1000 条（3 次中位数） | 8,190 ms | 809 ms | 10.1× |
| 50 条增量 | 9,720 ms | 1,357 ms | 7.2× |
| 100 个视频反查 NFO | 506 ms | 193 ms | 2.6× |
| 扫描 1000 条：`os.stat` | 304,001 | 5,001 | 60.8× 更少 |
| 扫描 1000 条：目录枚举 | 1,000 次 `listdir` | 10 次 `scandir` | 100× 更少 |
| 反查 100 个视频：目录枚举 | 100 次 `listdir` | 1 次 `scandir` | 100× 更少 |
| 反查 100 个视频：`os.stat` | 10,200 | 500 | 20.4× 更少 |
| 同目录 `enqueue` 5 次：`os.stat` | 115 | 20 | 5.75× 更少 |
| 同目录 `enqueue` 5 次：`SELECT COUNT` | 10 | 0 | 移除 |
| 同目录 `enqueue` 5 次：写语句 | 504 | 104 | 4.8× 更少 |
| 同目录 `enqueue` 5 次：实际行写入 | 500（100 插 + 400 改） | 100（仅插入） | 5× 更少 |
| 同目录 `enqueue` 5 次：`reason`/`added_at` 稳定 | 否 | 是 | 修复 |
| 50 条增量：状态写语句 | 102 | 102 | 持平（设计未改） |
| 50 条增量：批处理 | 50 entries 一次 `executemany` | 同上 | 未改 |

50 条增量的状态写语句两边都是 `51 INSERT`（50 个 entry + 1 个 batch 行）、`50 DELETE`
（成功条目清 pending，无 pending 时为无操作）、`1 UPDATE`（`finish_batch`），共 115 条 SQL、
`pending_after=0`。标记仍按 50 条一批提交，`mark_skipped`/`mark_failure` 各自一个事务；
本路没有改动提交边界。

## 等价性指纹

同一份临时夹具上，基线/候选的四个指纹完全一致（`fingerprint` 字段）：

| 指纹 | 值 |
|---|---|
| `collect` | `895a701fecf81e1114be3fe3b0251c4957d6c56c89fc0bd29f97ed7795689191` |
| `signatures` | `47625958ac9b355ffc460e6b557a2fe3deaf21406f25d0d1c4c28cc5459c4739` |
| `for_paths` | `a73a94fea399c966c2d87daefa76f9fc77503deb67df6a995e3305ede46c4912` |
| `enqueue` | `3ae7d0569d7669df73517d33a479cee0bdef615c7cab3007fd75c931f2156afb` |

即：1000 部影片的 NFO 集合、每条签名、100 个视频的代表片与入队 key/reason 均未变化。

## 正确性矩阵

| 场景 | 覆盖 |
|---|---|
| `ABC-123.1080p` 精确同名优先 | `test_dotted_stem_writes_the_full_name_version_under_reversed_listdir`、`test_multi_dot_nfo_syncs_only_the_full_stem_version`、`test_state_signature_and_representative_ignore_directory_order` |
| `movie.nfo` 歧义不猜片 | `test_movie_nfo_between_dotted_versions_is_ambiguous`、`test_ambiguous_folder_is_skipped_with_a_reason_and_no_write`、`test_movie_nfo_ambiguity_still_covers_every_candidate` |
| CD1/CD2 分段共用 NFO | `test_multipart_group_still_finds_the_registered_part`、`test_enqueue_directory_and_video_paths_enumerates_once` |
| 伪装成 `.mp4` 的目录不算视频 | `test_pretend_video_directory_does_not_make_the_folder_mixed`、`collect_nfo_files` 参考对照 |
| 断挂/恢复不重建、不重复写 | `test_disconnected_media_root_keeps_entries_and_resumes_after_restore`、`test_partial_unmount_keeps_entries_and_restore_does_not_rewrite`、`test_signature_cache_does_not_survive_unmount`、`test_unreadable_folder_fails_then_recovers_without_duplicates` |
| 缓存不跨修改 | `test_signature_cache_does_not_hide_nfo_change`、`test_signature_cache_does_not_hide_sibling_change` |
| 同目录入队原因与顺序 | `test_repeated_enqueue_keeps_reason_and_queue_order` |
| 反查 NFO 去重 | `test_for_paths_dedupes_directory_and_nested_video`、`test_collect_nfo_files_matches_reference_reverse_lookup` |
| 无变化零写 | `test_unchanged_incremental_and_dry_run_write_no_state` |
| dry-run 零写 | 上一测试 + `test_dry_run_reports_without_writing_db_state_or_queue`、`test_dry_run_keeps_stale_queue_for_the_real_run` |

## 实现

- `state.py`
  - `directory_entries(directory, cache)`：单轮 `os.scandir` 快照；按目录
    `(st_dev, st_ino, st_mtime_ns, st_size)` 校验，目录变化或重新挂载会重新扫描；
    读取失败不缓存。
  - `_directory_info`：每目录一次派生索引（视频、`stem`、`movie_file_key`、图片、字幕），
    同目录的多个 NFO 与反查共用；缓存键带扩展名集合。
  - `signature`：不再以 NFO 路径缓存最终值；NFO 哈希按自身 stat 缓存，视频/封面/字幕
    marker 每次重新 stat。目录快照变化、NFO 改写、文件删除/目录卸载都不会被缓存掩盖。
  - `_nfos_for_paths`/`enqueue`：按 `normcase(abspath)` 批量去重，已 `os.walk` 的目录覆盖
    其下所有路径；只插入尚不存在的 pending 行，保留首次 `reason`/`added_at`；删除两条
    `COUNT(*)`。并发入队用 `INSERT OR IGNORE` 兜底。
  - `for_paths`：同一轮内复用快照与视频索引，目录与其中视频同时传入时只产生一行。
- `runner.py`
  - `collect_nfo_files`：每目录一次视频分组；同名 NFO 优先，其次大小写不敏感 stem，
    最后仅在整目录同片时用 `movie.nfo` 兜底；无匹配/歧义目录仍保留 NFO 作为跳过结果。
  - `handle_nfo`：视频匹配、混合目录判断与封面查找共用 `state.directory_entries` 快照
    （调用时重新校验目录 stat），不再单独 `os.listdir` + 逐候选 `isfile`。
  - `_candidates`：把单轮 `signatures` 缓存传给 `for_paths` 与 `handle_nfo`。

不写生产 trimdb：性能脚本只使用临时 SQLite 副本；状态库仍是独立
`fnos_sync_state.db`，schema 未改。

## 测试

```bash
python -m pytest -q tests/test_fnos_path_io.py tests/test_fnos_video_match.py \
  tests/test_fnos_incremental.py tests/test_fnos_bridge.py tests/test_fnos_bridge_api.py \
  tests/test_fnos_automation.py tests/test_fnos_database.py tests/test_fnos_database_delete.py \
  tests/test_fnos_path_map.py tests/test_library_catalog.py tests/test_core_organization.py
# 190 passed
```

## 迁移与回退

- 无 schema/数据迁移；`fnos_sync_state.db` 结构不变。旧状态库可直接被候选读取。
- 回退实现提交 `088862ba22fcb336d28afd45de3dc23fe98b4c20`，回到基线
  `a39484325a7ad2dd65b9e63481904b411d3de157`；测试可单独回退
  `2179d8f389304bb9634e286278e306c6d04d05ed`、`2d5ff0a8ecc1bdf32423632b2b1518438eb5f51a`。
- 候选代码回退后，已入队 pending 行不受影响；`added_at` 只在首次入队时写入，回退版本仍可读取。

## 未测

- 真实飞牛/SMB/NFS 挂载、真实 `trimmedia.db`、100k 以上条目与多进程并发入队。
- 目录 mtime 粒度粗（如部分 FAT/网络文件系统）且同秒内多次增删的极端缓存失效窗口。
- 完整 UI/任务链路的浏览器验证（属 E/D 路线）。
- 全库计时为单次干净运行；50 条增量为单次运行，未做交替 3 轮取中位数。