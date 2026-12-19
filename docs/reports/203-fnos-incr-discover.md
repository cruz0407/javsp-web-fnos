# 203 — 飞牛增量同步发现未登记的新 NFO（FPRE-131 形状）

基线：`origin/main` = `406ab174`。分支：`cruz0407/203-fnos-incr-discover`。
改动范围：`javsp_web/fnos_bridge/state.py`、`javsp_web/fnos_bridge/runner.py`、
`tests/test_fnos_incremental.py`、`tests/test_fnos_writes_164b.py`、`docs/飞牛同步.md`、本报告。
**未改飞牛影视库结构、未改 NFO 解析、未改 batch/full 的候选语义。**

## 0. 结论

1. **根因**：增量分支 `_candidates`（`scope != full/batch`）只读 `fnos_sync_state.entries`
   （`scan_entries`）与 `pending`。磁盘上已有 `movie.nfo`（并配 `poster.jpg`/`fanart.jpg`），
   但 state 里没有该条记录、也不在 pending 时，永远进不了候选 → 飞牛该行保持原始
   `type=Video` / `fetch_status=3` / 1920x1080 帧海报 → App 显示「封面同步失败」。
   点一次全库同步才会被 `collect_nfo_files` 扫到并修正。
2. **修复**：增量每轮做一次轻量目录发现（复用 `collect_nfo_files` 的同一套 NFO 匹配规则），
   把「不在 entries、也不在 pending」的 NFO 作为 `reason=discovered` 候选加入本轮，
   走与常规条目**同一个** `handle_nfo` 处理链（`update_item` 写 title/type/fetch_status/
   nfo_path/overview，演员/标签、封面/背景 WebP 版本化写入、`mark_success` 登记 entries 并清 pending，
   失败/跳过分别 `mark_failure`（进 pending 待重试）/`mark_skipped`）。
   发现量有界：**每轮最多 50 条**新 NFO（`runner.DISCOVERY_LIMIT`），超出部分把游标
   写入 state 的 `meta.discover_cursor`，后续轮次从游标之后继续（回绕一次），不会一轮拖太久。

## 1. 改动点

- `javsp_web/fnos_bridge/state.py`
  - 新增 `meta` 读写：`discovery_cursor()` / `set_discovery_cursor()`（键 `discover_cursor`）；
    state 文件不存在时 `discovery_cursor()` 直接返回 `""`，不创建文件。
  - 模块文档更新：增量 = 已知条目按签名比对 + 一次轻量目录发现（有界游标）。
- `javsp_web/fnos_bridge/runner.py`
  - `DISCOVERY_LIMIT = 50`：单轮新发现条目上限。
  - `_rotate_discovery(keys, cursor, limit)`：按 `sync_state.key` 排序，从游标之后取
    `limit` 条，尾部不足时回绕补齐并返回新游标；整批覆盖完返回空游标。
  - `_discover_new(settings, extensions, known_keys, pending_keys, mutate)`：
    `collect_nfo_files(media_dirs, extensions)` 一次名录 → 过滤掉 `entries` 与 `pending`
    已有 key → 游标分批；`mutate=False`（dry-run）不写游标；无新条目且残留游标时清空。
  - `_candidates` 增量分支末尾接入发现；发现候选与 pending/changed 合并去重（`setdefault`）；
    命中时记日志「发现 N 条未登记的新 NFO（不在增量记录/待处理队列），本次处理 M 条…其余 K 条留待后续轮次」。
  - `run_once`：
    - summary 新增 `discovered` 计数（本轮发现并进入候选的条目数）。
    - 新发现条目不走 overview-only 补简介分支（它本来就整条 `handle_nfo`，避免重复解析 NFO）。
    - 完成/跳过/失败三种结果都追加结果明细后缀「新发现的未登记 NFO」，并沿用现有
      `[完成]` / `[跳过]` / `[失败]` 中文日志与 `results[]` 记录。
- 测试
  - `tests/test_fnos_incremental.py` 新增 5 例：
    - `test_incremental_discovers_unregistered_nfo_and_corrects_raw_video_row`
      （movie.nfo + 单视频、state 记录被删、飞牛行是原始 `type=Video`/`fetch_status=3`/无海报；
      增量后 `type=Movie`、`fetch_status=1`、`status=Released`、竖版 `poster-*.webp`/`fanart-*.webp`、
      entries 登记 succeeded；下一轮不重复处理且该行字节不变）。
    - `test_incremental_discovery_is_bounded_and_rotates_with_cursor`
      （`DISCOVERY_LIMIT=2` + 3 条新 NFO：首轮 2 条并留游标，次轮 1 条并清游标，第三轮 0 条）。
    - `test_scrape_batch_does_not_process_unregistered_nfo`
      （batch 只处理本批路径，未登记 NFO 不动；随后 full 全库仍能纳入 2 条）。
    - `test_discovered_nfo_without_fnos_item_is_skipped_and_not_marked_succeeded`
      （skip 记 skipped、不标成功，下一轮不重复发现）。
    - `test_discovered_broken_nfo_marks_failure_and_retries_from_pending`
      （解析失败记 failed + pending attempts，修好后由 pending 重试成功）。
    - `test_dry_run_discovers_unregistered_nfo_without_state_or_db_writes`
      （dry-run 报告 1 条待同步，但 state 零 SQL 写、游标为空、DB 不变）。
  - 更新 2 个旧契约用例（旧断言“增量绝不调 `collect_nfo_files`”与本任务要求的增量发现冲突）：
    - `tests/test_fnos_incremental.py::test_first_incremental_builds_baseline_then_unchanged_does_not_resync`
    - `tests/test_fnos_writes_164b.py::test_incremental_after_full_is_a_no_op_and_rewrites_nothing`
      仍是零业务 SQL / 零图片复制 / 快照不变，只断言发现阶段恰好走一次 `collect_nfo_files`。

## 2. 与 full / batch 的差异

| 维度 | incremental（本改动） | full | batch（刮削后自动同步） |
| --- | --- | --- | --- |
| NFO 来源 | 已知 entries 签名变化 + pending + **未登记发现**（`collect_nfo_files` 同一匹配） | `collect_nfo_files` 全量 | 仅本批路径 / pending |
| 未登记 NFO | 每轮最多 50 条，游标轮转，直到覆盖 | 一次全量 | **不发现**（行为未变） |
| 已登记未变化 | 只 stat/签名比较，不写库、不 bump `update_time` | 全量候选，但 `update_item`/artwork stamp 比较后同样零写 | 同 existing 比较逻辑 |
| 去重 | 命中 entries 任意 status 或 pending 即不重复发现 | 不回退状态，按签名/差分写 | pending 清理由现有逻辑 |
| 游标 | `meta.discover_cursor`（dry-run 不写） | 不用 | 不用 |
| 结果 | `summary.discovered` 计数 + 常规 `results[]`/日志（完成/跳过/失败） | 同现有 | 同现有 |

安全/幂等：
- 未变化影片不写 DB（`update_item` 逐列 diff，`_sync_artwork` 用 artwork stamp 判定），
  已有条目不重复发现（`known_keys` 含全部 entries，含 skipped/failed）。
- skip 走 `mark_skipped`、失败走 `mark_failure`（进 pending 重试），均不标记 succeeded。
- dry-run：`mutate=False` 不写游标，`mark_*` 不执行，图片/DB 走 `TrimDB(dry_run=True)`。

## 3. 性能考虑（NAS FUSE）

- 发现阶段只做一次 `os.walk` 目录名录（`collect_nfo_files` 按文件名匹配，不做每文件内容哈希/签名 stat；
  仅在同名 NFO 不在文件名集合时沿用现有的一次 `isfile` 兜底）；
  已知条目的签名/目录快照沿用现有 `signatures` 单轮缓存（`state._directory_snapshot`），
  新发现目录在 `handle_nfo` 里也复用同一 `directory_entries` 快照（问一次 scandir）。
- 新条目数有上限 50/轮 + 持久游标，backlog 很大时分轮处理，单轮时长可控；
  每轮只在有新 backlog 或清游标时写一次 `meta`（无新条目时不产生任何 state 写）。
- 增量只在发现命中时多出候选，未命中的常规轮与原来一致（额外成本 ≈ 一次目录名录）。

## 4. 验证

本地：

```sh
PYTHONPATH=.:vendor/JavSP python -m pytest -q \
  tests/test_fnos_incremental.py tests/test_fnos_writes_164b.py tests/test_fnos_path_io.py
# 68 passed
PYTHONPATH=.:vendor/JavSP python -m pytest -q \
  tests/test_fnos_bridge_api.py tests/test_fnos_video_match.py tests/test_fnos_incremental.py \
  tests/test_fnos_bridge.py tests/test_fnos_poster_refresh.py tests/test_fnos_poster_force_refresh.py \
  tests/test_fnos_writes_164b.py tests/test_fnos_path_io.py tests/test_fnos_path_map.py \
  tests/test_fnos_automation.py tests/test_fnos_thumb_audit.py tests/test_fnos_database.py \
  tests/test_fnos_database_delete.py
# 221 passed
```

NAS 复验（协调者执行，镜像需含本分支提交）：

```sh
# 1) 复现 FPRE-131 形状：state 里删掉该条（或造一个新影片目录+nfo+poster 不进 state）
docker exec javsp-web-fnos python - <<'PY'
import sqlite3, os
p = "/app/data/fnos_sync_state.db"
con = sqlite3.connect(p)
con.execute("DELETE FROM entries WHERE nfo_path LIKE '%FPRE-131%'")
con.execute("DELETE FROM pending WHERE nfo_path LIKE '%FPRE-131%'")
con.commit()
print("entries", con.execute("SELECT COUNT(*) FROM entries").fetchone()[0],
      "pending", con.execute("SELECT COUNT(*) FROM pending").fetchone()[0])
PY

# 2) 网页「飞牛同步 → 立即同步」（mode=incremental）或调用 API
#    POST /api/fnos-bridge/run {"mode":"incremental"}；查看日志应有
#    「发现 1 条未登记的新 NFO」+「[完成] FPRE-131 → 已更新（…；新发现的未登记 NFO）」

# 3) 检查 entries 出现 + 飞牛行被纠正（容器内/宿主 sqlite 均可）
docker exec javsp-web-fnos python - <<'PY'
import sqlite3
s = sqlite3.connect("/app/data/fnos_sync_state.db")
print("entries", s.execute("SELECT nfo_path,status,mode FROM entries WHERE nfo_path LIKE '%FPRE-131%'").fetchall())
t = sqlite3.connect("/trim/db/trimmedia.db")
t.row_factory = sqlite3.Row
for r in t.execute("SELECT guid,type,fetch_status,status,title,posters,poster_width,poster_height FROM item WHERE path LIKE '%FPRE-131%'"):
    print(dict(r))
PY
# 期望：entries 有 FPRE-131 succeeded；item.type=Movie、fetch_status=1、
#      poster 为 /..poster-<guid>-vN.webp 竖图（height > width），重复增量不再更新该行。

# 4) 确认幂等/无抖动：再次点增量，日志「没有需要同步的变更」，item.update_time 不变
```

## 5. 未做 / 后续

- 发现阶段仍每轮遍历 media_dirs（只列名录，不逐文件 stat）；若将来媒体库大到名录本身
  成为瓶颈，可把游标升级为目录级分段游标，语义不变。
- 既有 `delta` 中的 `_candidates`/`run_once` 类型检查告警（pyright L145/L573 等）
  为本次之前已存在问题，未在本任务范围扩大修改。