# 事项 154 · 项5 剩余模块审查与语义断言

日期 2026-12-13 · 基线 `82b82160f29d96cd694fff9482d3c3d0fc1e8eee`
（`origin/cruz0407/javsp-performance-154`）· 代码提交 `6b43cc9bfcf417a868d37f1e0a3f66c7f32aa99d`
（分支 `perf/154-item5-audit`）。本文件不改动既有 `README.md` 与既有 JSON；
逐项数据在 `item5-semantics.json`。

## 范围与方法

只读审查 `state`（`javsp_web/fnos_bridge/state.py`）、`media`、`download_cache`、
`artwork`、`avatars` 与相关路由；只落地可验证的低风险改动，其余记录证据。
所有语义数据在隔离临时目录中用合成夹具采集，不接触生产账号、真实 NAS、
真实媒体服务器或真实下载器。未在 A 的计时窗口内并发跑大功能基准；
本轮只跑定向单测（单进程顺序执行）。

## 模块逐项审查

| 模块 | 路径重建 | 重复读/序列化 | 每次 payload 重建 | 结论 |
| --- | --- | --- | --- | --- |
| `fnos_bridge/state.py` | `key()` 每次规范化绝对路径；`pending_entries()`/`entries()` 直接返回 SQL 行 | `stats()` 每次 3 条 `COUNT(*)` + 批次 + 2 条 meta 查询 | `connection()` 每次打开连接；已就绪文件仍做一次 `sqlite_master` 校验 | 已把 3 条计数并为 1 条；其余保留（校验用于外部删库恢复） |
| `media.py` | `_movie_summary()` 规范化一次路径；`playback_links()` 每次重建映射路径 | `_film_records()` 300 秒缓存 + 单飞；失败保留上一快照；`overview_libraries()` 300/60 秒缓存 | `_movie_summary()` 只在刷新时按条目重建；失败不重建空库 | 不改：失败保留与缓存语义已正确，播放页 `list_media_libraries()` 每请求一次网络读只记录 |
| `download_cache.py` | 无路径处理 | 同一请求内 `_key(settings)` 被计算两次（集合 + 循环） | 每次请求深拷贝条目，路由再补 `managed` 字段 | 已改为每个下载器一次 key；深拷贝保留，防止路由改共享缓存 |
| `artwork.py` | `image_response()` 先 `stat()`，再 `resolve()` 两次（ETag + 缓存键） | `_cache_key()` 与 ETag 各算一次 SHA-256 | 304 在派生图生成前短路；命中缓存不再解码源图 | 已复用一次 `resolve()`；单飞、容量上限、revision 标记未改 |
| `avatars.py` | 模块路径只拼一次，`lru_cache(maxsize=1)` 缓存目录 | 目录 JSON 每进程只读一次；每次请求只做字典查找 | 路由返回 302，不读图片字节 | 不改 |
| 路由 | 图片路由把路径交给 `image_response`；`/api/downloads` 读取缓存快照 | 图片路由每请求 1 次 `stat`；FNOS 状态每轮询 1 次 `stats()` | `/api/downloads` 每次重建 `managed` 标记（管理配置可变，必须重建）；图片 ETag 每次按 stat 计算 | 仅改 `image_response` 的重复 `resolve`，其余保留 |

静态路由计数：`server.py` 144 条 `@app.*`，各 `*_api.py` 64 条 `@router.*`，合计 208 条。
本轮重点核对 `/api/downloads`、`/api/avatars/{id}`、`/api/tasks/{id}/{cover,fanart,backdrop,preview}`、
`/api/fnos-bridge/status`、`/api/media-servers/*` 与 `/api/tasks/{id}/playback*`。

## 低风险改动

1. `download_cache.snapshots()`：先构造 `(settings, key)` 列表，同一请求内每个下载器只
   `_key()` 一次；输出顺序、失效键集合、5 秒 TTL 与单飞行为不变。
2. `fnos_bridge.state.stats()`：3 条独立 `COUNT(*)` 合并为 1 条带子查询的 SELECT；
   返回值字段与类型不变。
3. `artwork.image_response()`：复用已解析的绝对路径同时生成 ETag 与缓存键，
   派生图请求的 `Path.resolve()` 从 2 次降为 1 次；ETag 字节不变。
4. `fnos_bridge.runner.run_once()`：
   - 所有配置媒体根都不可达时，直接以 `媒体目录不可达` 结束，保留 `entries`、`pending`
     与基线，不再把断挂当成空库；
   - 仅部分根不可达时，只保留该根下的条目，其余可达根继续同步；
   - 只有 NFO 确实缺失且其所在根仍可访问时，才执行原有的 `forget()` 移出队列。

## 计数前后对照

| 指标 | 修前 | 修后 | 方法 |
| --- | --- | --- | --- |
| `download_cache` 每次请求 `_key()` 次数（2 个下载器） | 4 | 2 | 包装 `_key` 计数 |
| `state.stats()` SELECT 数（冷进程首次） | 6 | 4 | sqlite `execute` 追踪 |
| `state.stats()` SELECT 数（同进程后续） | 7 | 5 | 同上，含 `sqlite_master` 校验 |
| 缩略图请求 `Path.resolve()` 次数 | 2 | 1 | 包装 `Path.resolve` |
| FNOS 断挂后 `known` 条目（基线 2 条） | 0 | 2 | `item5-semantics.json` |
| FNOS 断挂全库同步后 `baseline_entries` | 0 | 2 | 同上 |
| 媒体不可达时页面条目（本地 1 + 远端 1） | 2 | 2 | 同上，修前修后一致 |

## 语义断言（不只是 status_ok）

### 扫描缺口与任务状态

夹具 120 部 / 2 目录 / 4 剧照；同一进程连跑两次：

- 状态汇总：`complete=107`、`new=1`、`review=12`，合计 120，等于规范化行数；
- 缺口集合：`poster=12`，`missing_total=12`，`films_with_gaps=12`；
- `same_twice: true`；逐行 `state/label/missing_kinds/missing_count/availability/
  metadata_valid/readonly/preview_missing/has_nfo/nfo_title` 修前修后完全相等
  （`scan_equal: true`）；
- 媒体根改名后扫描抛出 `ValueError: 输入路径不存在`，决策列表为空而不是“干净空库”。

样例断言（`item5-semantics.json` 的 `candidate.scan.checks`）：

```json
{"all_rows_have_a_state": true, "same_twice": true,
 "mount_lost_is_not_empty": true, "mount_lost_reports_error": true}
```

### FNOS 断挂保留记录

同一夹具先全库建立基线（2 部），再把媒体根改名：

| 场景 | 修前 | 修后 |
| --- | --- | --- |
| 断挂后增量 `known` | 2 → **0** | 2 → **2** |
| 断挂后增量 `entries` | 2 → **0** | 2 → **2**（`A/movie.nfo`、`B/movie.nfo`） |
| 断挂后增量日志 | `[失败] A：NFO 已不存在，已移出增量队列` | `媒体目录不可达：<media>；已保留增量记录，恢复挂载后重试` |
| 断挂后全库 `baseline_entries` | 2 → **0** | 2 → **2** |
| 恢复挂载后增量 | `found=0, unchanged=0, known=0` | `found=0, unchanged=2, known=2` |

对应断言：`incremental_kept_entries`、`incremental_reported_unreachable`、
`full_kept_baseline`、`restore_resumes_without_rewriting` 修后全部为 `true`，修前全部为 `false`。

### 媒体不可达保留本地片库与告警

本地 1 部（`local-only`）+ 远端 1 部（`media-…`），先正常读取，再把媒体库读取改为
`ConnectionError`：

| 读取 | 条目 | 告警 |
| --- | --- | --- |
| 正常 | `local-only`, `media-…`（2） | 无 |
| 不可达 | `local-only`, `media-…`（2，远端为上一快照） | `Cinema：无法读取媒体服务器，请检查地址、网络及返回数据` |
| 恢复 | 与首次读取完全相同 | 无 |

断言 `local_library_retained`、`last_remote_snapshot_retained`、`warning_exposed`、
`warning_does_not_leak_secret`、`restored_matches_first_read` 修前修后都为 `true`；
说明媒体层原本已满足“保留本地片库 + 告警”，本轮只补回归断言，不改其行为。

## 前后 diff 摘要

`item5-semantics.json` 的 `comparison`：

- `scan_equal: true`，`task_state_summary_equal: true`（扫描与任务状态无变化）；
- `media_unreachable_equal: true`（媒体不可达语义无变化）；
- `fnos_disconnect.retention_fixed: true`：修前断挂清空记录/基线，修后保留并在恢复后
  增量继续。

## 未测与风险

- 真实 SMB/NFS 断挂、真实飞牛/Emby/Jellyfin 不可达未复现；本轮用本地目录改名与
  `requests.ConnectionError` 夹具，网络层超时/部分响应未覆盖。
- `playback_links()` 每次请求仍对每个媒体服务器调用一次 `list_media_libraries()`；
  这是可优化的网络读，但缓存会改变“配置刚改就立即生效”的语义，本轮只记录。
- `state.connection()` 在已就绪文件上仍做一次 `sqlite_master` 校验；去掉会在外部删库/
  换库时失去自愈，未改。
- `/api/downloads` 的条目深拷贝与 `managed` 标记每次重建属于必要行为；未做计时。
- 前端双视口、真实下载器轮询、生产数据未测；A 的计时基准不在本报告内。

## 复现

```sh
# 候选树
python scripts/audit_item5_semantics.py --repo . --label candidate --output /tmp/item5-after.json
# 基线树（独立 worktree）
python scripts/audit_item5_semantics.py --repo <baseline-worktree> --label baseline --output /tmp/item5-before.json
# 合并成 docs/perf/154/item5-semantics.json
python scripts/audit_item5_semantics.py --combine /tmp/item5-before.json /tmp/item5-after.json \
  --output docs/perf/154/item5-semantics.json
```

定向单测（单进程顺序）：

```sh
python -m unittest tests.test_download_cache tests.test_media tests.test_avatar_assets
python -m unittest tests.test_fnos_incremental tests.test_fnos_bridge tests.test_fnos_bridge_api
python -m unittest tests.test_library_catalog tests.test_task_store
```

最终实际执行：`tests.test_download_cache`、`tests.test_media`、`tests.test_avatar_assets`、
`tests.test_fnos_incremental`、`tests.test_fnos_bridge`、`tests.test_fnos_bridge_api`、
`tests.test_library_catalog`、`tests.test_task_store`，共 167 项，全部通过。