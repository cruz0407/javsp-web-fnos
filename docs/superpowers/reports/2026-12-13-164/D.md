# 164-D 飞牛旧海报触发链（只读排查，测试 + 报告）

基线：`2e402c00`（与 164-B 同一基线）
分支：`fix/164-D-poster-trace`
生产代码：本分支不修改，补丁只写在本文，交 164-B 落地
隔离：全部使用临时目录、合成图片与内存/临时 SQLite；不写 NAS、不触发真实同步、不含凭据与真实影片信息

## 结论

重刮/补刮后“飞牛仍显示旧海报”不是单一缓存问题。可复现的写入侧触发链有 4 条，另有 1 条界面缓存风险无法在本机验证：

| 编号 | 触发链 | 级别 | 当前行为 |
|---|---|---|---|
| F1 | `_write_webp` 失败被吞 → 条目仍记成功 | P0 | 新签名写入 entries，pending 清空，后续增量永远跳过，旧图保留 |
| F2 | `db.update_artwork` 失败被吞 → 条目仍记成功 | P0 | 图片已落盘但飞牛引用未写；第二次同步 found=0 |
| F3 | 显式入队事件被“签名相同”清掉 → 同名同尺寸改图不写 | P0 | `st_size`/`st_mtime_ns` 都相同（copy2/rsync/时间戳保留）时签名相同，pending 被 `clear_pending`，目标 WebP 哈希不变 |
| F4 | 只匹配到目录条目时，同目录影片行保留旧引用 | P1 | 目录行换成新图，影片行仍指向旧路径，飞牛详情/列表可能读影片行 |
| F5 | 目标图缺失时增量同步不补 | P1 | entries 签名只覆盖媒体目录，删除 `trim_img_dir` 内的目标后 found=0；只有全库同步会重建 |
| F6 | 相对路径按 item guid 固定复用 | 风险 | 内容哈希变化但 `posters` 路径不变；若飞牛按路径缓存缩略图，界面仍可能显示旧图（本机无法验证） |

时序本身没有缺陷：重刮、补图、失败重试都在文件写完且 `_persist` 之后才 `notify_scrape_completed`；入队只排队，不提前推进条目签名；30 秒合并后按本批路径做 `scrape-batch`。相关测试为绿测锁定。

## 调用点（基线 `2e402c00`）

- `javsp_web/fnos_bridge/runner.py:75` `_write_webp`：所有异常 `return None`。
- `javsp_web/fnos_bridge/runner.py:91` `sync_artwork`：`size` 为 None 时静默跳过；两个都失败返回 0；`db.update_artwork` 异常向上抛。
- `javsp_web/fnos_bridge/runner.py:229` `handle_nfo`：封面异常只记 `WARN` 后继续返回“完成”。
- `javsp_web/fnos_bridge/runner.py:690-703` `run_once`：只要 `status == "完成"` 就 `mark_success` 并推进签名；`mark_failure` 只在 `handle_nfo` 抛异常时触发。
- `javsp_web/fnos_bridge/runner.py:298-316` `_candidates` batch 分支：签名相同即 `clear_pending`，不检查目标图。
- `javsp_web/fnos_bridge/runner.py:318-320` `_candidates` incremental 分支：只比较媒体目录签名，不检查 `trim_img_dir`。
- `javsp_web/fnos_bridge/runner.py:120-123` `sync_artwork`：只更新 `find_directory_item` 找到的一条目录行。
- `javsp_web/fnos_bridge/state.py:341-...` `signature`：NFO 内容哈希 + 视频/图片/字幕的 `(name, size, mtime_ns)`，不含图片内容。
- `javsp_web/fnos_bridge/state.py:223` `enqueue`：只写 `pending`；同一路径已在队列时 `INSERT OR IGNORE`，不改 added_at/reason。
- `javsp_web/fnos_bridge/manager.py:192-212` `notify_scrape_completed`：先入队，再合并 30 秒。
- `javsp_web/fnos_bridge/manager.py:236-245` `_tick`：到期以 `mode=scrape-batch, paths=batch_paths` 启动同步。
- `javsp_web/tasks.py:3072` 刮削完成持久化后通知；`3172`（2e402c00 的 `_notify_fnos_after_scrape` 在 3125-3135）取 `organized_files or input_files or [input_directory]`。
- `javsp_web/tasks.py:4027-4029`（2e402c00）补图重试完成后 `_notify_fnos_after_scrape`。
- `javsp_web/artwork_repair.py:119-120` 补图 `run` 在 `finally` 持久化之后通知。

## 实测证据（基线，未打补丁）

WebP 哈希为文件内容 SHA-256 前 16 位；`rel` 为飞牛 `item.posters` 相对路径；`update_time` 为毫秒。

### 正常重刮（同名不同像素，mtime 变化）

| 阶段 | rel | sha256_16 | 影片行 update_time | 目录行 rel |
|---|---|---|---|---|
| 全库后 | `/aa/35/poster-guid-film.webp` | `b03cdbb3d8e7b953` | `1797176712956` | 同一路径 |
| 重刮 batch 后 | `/aa/35/poster-guid-film.webp` | `c9018a719171df42` | `1797176713045` | 同一路径 |

内容确实更新、影片/目录引用一致；路径复用（F6 风险）。

### 同名同尺寸 + mtime 保留

- 源文件字节数相同：`True`；替换后 `signature` 前 10 位与基线相同：`True`。
- `scrape-batch`：`found=0, updated=0, unchanged=1`，pending 被清空。
- 目标图哈希前后都为 `b03cdbb3d8e7b953`，`update_time` 不变 → 旧图保留（F3）。

### `_write_webp` 失败

- batch 结果：`status=完成`，`detail=字段 1，演员 0，标签 0，图片 0`。
- entries：`status=succeeded`；pending=0；目标哈希仍 `b03cdbb3d8e7b953`。
- 恢复写入能力后 `manual`：`found=0, unchanged=1`，旧图仍在（F1）。

### `db.update_artwork` 失败

- batch 结果同为 `完成`、`图片 0`；entries `succeeded`，pending=0。
- 下一次 `manual`：`found=0, unchanged=1`，飞牛引用不修（F2）。

### 目标图缺失

- 删除目标后 `manual`：`found=0, unchanged=1`，文件仍不存在。
- `full`：`found=1, updated=1`，文件恢复（F5；全库可修复存量，增量不能）。

### 只匹配到目录行

- 目录行：`/12/93/poster-guid-dir.webp`（哈希 `b03cdbb3d8e7b953`）。
- 影片行：`/aa/bb/poster-old.webp`，目标文件不存在 → 详情仍读旧引用（F4）。

### 二次同步

- 签名未变、目标图已是最新时，连续两次 `scrape-batch` 都 `found=0`，目标 `mtime_ns` 不变 → 不重复编码/写入。
- `full` 会重写所有条目：哈希相同但 `mtime` 变化。这是“存量修复”代价，不是错误。

## 缓存区分

- 应用内没有海报字节缓存；签名缓存是单轮 `dict`，目录时间戳变化即失效，跨轮不保留（有测试锁定）。
- 因此“源图已变、目标 WebP 哈希已变、数据库引用已变，界面仍旧”只剩飞牛侧缩略图/HTTP 缓存；本机无 NAS、不触发同步，**未验证**。
- 缓解方案见补丁 F6 可选项：把内容版本加入文件名（`poster-<guid>-<sha8>.webp`），让路径随内容变化；代价是旧文件需要清理，且目录/影片行必须同时换引用。主补丁不包含它。

## 最小修复补丁（交 164-B）

分支上未应用；在独立 worktree 验证：`tests/test_fnos_poster_refresh.py` 12/12 通过，既有飞牛 5 个测试文件 89/89 通过。

```diff
--- a/javsp_web/fnos_bridge/runner.py
+++ b/javsp_web/fnos_bridge/runner.py
@@ -2,6 +2,7 @@
 from __future__ import annotations
 
 import hashlib
+import io
 import json
 import os
 from pathlib import Path
@@ -72,6 +73,54 @@ def _artwork_relative(guid: str, kind: str) -> str:
     return "/%s/%s/%s-%s.webp" % (digest[0:2], digest[2:4], kind, guid)
 
 
+def _artwork_target(settings: BridgeSettings, guid: str, kind: str) -> str:
+    return os.path.join(settings.trim_img_dir, _artwork_relative(guid, kind).lstrip("/"))
+
+
+def _artwork_missing(settings: BridgeSettings, entry: dict, nfo_path: str) -> bool:
+    """目标图缺失或旧于海报源时，增量同步要把这条当成变更（只看 stat）。"""
+    guid = str(entry.get("item_guid") or "")
+    if not settings.sync_artwork or not guid:
+        return False
+    poster = _find_local_image(os.path.dirname(nfo_path), ["poster", "cover"])
+    if not poster:
+        return False
+    try:
+        target_mtime = os.stat(_artwork_target(settings, guid, "poster")).st_mtime_ns
+    except OSError:
+        return True
+    try:
+        return os.stat(poster).st_mtime_ns > target_mtime
+    except OSError:
+        return False
+
+
+def _artwork_changed(settings: BridgeSettings, entry: dict, nfo_path: str) -> bool:
+    """显式刮削事件里按内容比对目标图；签名相同但图片像素已变时不能直接清队列。"""
+    guid = str(entry.get("item_guid") or "")
+    if not settings.sync_artwork or not guid:
+        return False
+    directory = os.path.dirname(nfo_path)
+    poster = _find_local_image(directory, ["poster", "cover"])
+    if not poster:
+        return False
+    target = _artwork_target(settings, guid, "poster")
+    try:
+        with open(target, "rb") as handle:
+            existing = handle.read()
+    except OSError:
+        return True
+    try:
+        from PIL import Image
+
+        with Image.open(poster) as image:
+            buffer = io.BytesIO()
+            image.convert("RGB").save(buffer, "WEBP", quality=90, method=4)
+    except Exception:  # noqa: BLE001 - 无法比对时交给同步流程去写入/报告
+        return True
+    return existing != buffer.getvalue()
+
+
 def _write_webp(source: str, img_root: str, relative: str, quality: int = 90) -> tuple[int, int] | None:
     try:
         from PIL import Image
@@ -114,13 +163,18 @@ def sync_artwork(db: TrimDB, item_guid: str, directory: str, settings: BridgeSet
         if size:
             fanart_info = (relative, size[0], size[1])
             written += 1
+        else:
+            _log_lines(log, "背景图写入失败（%s），下次同步重试" % os.path.basename(directory), "WARN")
+    if poster and not poster_info:
+        # 海报是主图：失败必须让条目保持待重试，不能把新签名记成已同步。
+        raise RuntimeError("封面写入失败：%s" % os.path.basename(directory))
     if not poster_info and not fanart_info:
         return 0
     db.update_artwork(item_guid, poster=poster_info, fanart=fanart_info)
     host_directory = db.to_host_path(directory)
-    directory_item = db.find_directory_item(host_directory)
-    if directory_item and directory_item["guid"] != item_guid:
-        db.update_artwork(directory_item["guid"], poster=poster_info, fanart=fanart_info)
+    for row in db.items_for_directory(host_directory):
+        if row["guid"] != item_guid:
+            db.update_artwork(row["guid"], poster=poster_info, fanart=fanart_info)
     return written
 
 
@@ -271,6 +325,7 @@ def handle_nfo(db: TrimDB, nfo_path: str, media_exts: list[str], settings: Bridg
             artwork = sync_artwork(db, item["guid"], directory, settings, log, names)
         except Exception as exc:  # noqa: BLE001
             _log_lines(log, "封面同步失败（%s）：%s" % (os.path.basename(directory), exc), "WARN")
+            raise
     detail = "字段 %d，演员 %d，标签 %d，图片 %d" % (changed, len(linked), tags, artwork)
     if mixed:
         detail += "（多影片目录，跳过无法对应的通用封面/背景图）"
@@ -307,7 +362,8 @@ def _candidates(settings: BridgeSettings, mode: str, scope: str, paths, log: Log
             stored = known.get(row["key"])
             if stored and stored["status"] != "failed":
                 current = sync_state.signature(row["nfo_path"], extensions, signatures)
-                if current and current == stored["signature"]:
+                if (current and current == stored["signature"]
+                        and not _artwork_changed(settings, stored, row["nfo_path"])):
                     if mutate:
                         sync_state.clear_pending(row["key"])
                     unchanged += 1
@@ -316,7 +372,9 @@ def _candidates(settings: BridgeSettings, mode: str, scope: str, paths, log: Log
         return candidates, 0, unchanged, []
 
     known = sync_state.scan_entries(extensions, signatures)
-    changed = [row for row in known if row["current_signature"] != row["signature"]]
+    changed = [row for row in known
+               if row["current_signature"] != row["signature"]
+               or _artwork_missing(settings, row, row["nfo_path"])]
     pending = sync_state.pending_entries()
     candidates: dict[str, dict] = {}
     unchanged = max(0, len(known) - len(changed))
--- a/javsp_web/fnos_bridge/trimdb.py
+++ b/javsp_web/fnos_bridge/trimdb.py
@@ -382,6 +382,16 @@ class TrimDB:
             "SELECT guid, type, path FROM item WHERE path = ? LIMIT 1", (host_directory,)
         ).fetchone()
 
+    def items_for_directory(self, host_directory):
+        """影片行和目录行：只匹配到目录时，同目录的影片行也必须换到同一张封面。"""
+        if not self.has_column("item", "path"):
+            return []
+        prefix = host_directory.rstrip("/") + "/"
+        return self.conn.execute(
+            "SELECT guid, type, path FROM item WHERE path = ? OR path LIKE ?",
+            (host_directory, prefix + "%"),
+        ).fetchall()
+
     def link_person(self, item_guid, person_guid, order=0):
         exists = self.conn.execute(
             "SELECT 1 FROM item_person WHERE item_guid = ? AND person_guid = ? AND job = 'Actor' LIMIT 1",
```

补丁语义：

1. F1/F2：海报写入失败或数据库引用写入失败时，`sync_artwork` 抛异常，`handle_nfo` 记录日志后重新抛出；`run_once` 走 `mark_failure`，条目留在 pending，恢复后重试。
2. F3：batch 判定“签名相同可跳过”前，按当前写入参数在内存编码海报并与目标文件字节比对；不同则继续同步。只在显式入队事件上做，正常二次同步仍跳过（无写入）。
3. F4：新增 `TrimDB.items_for_directory`，把目录下所有 item 行的 `posters/backdrops` 一起更新，替代只更新一条目录行的写法。
4. F5：增量扫描把“目标缺失或旧于海报源”的条目加入 changed，无需全库即可补图。

注意/待 B 决定：

- `items_for_directory` 用 `LIKE prefix%`，目录名含 `_`/`%` 时是 SQL 通配符；建议改成 Python 端前缀过滤或 `ESCAPE`，并限制 `type IN ('Video','Directory')`。多影片目录目前本来不走 `sync_artwork`，影响面小。
- `_artwork_changed` 对每个入队事件编码一次海报（不写盘），换来实现成本；如果觉得贵，可改为在 entries 里持久化海报源内容哈希。
- F6（路径复用导致飞牛按路径缓存）未包含在主补丁；需要真实飞牛环境确认后再决定是否把内容版本写进文件名。

## 测试

新增 `tests/test_fnos_poster_refresh.py`：

- 绿测：正常重刮刷新影片/目录引用；完成事件在文件写完后入队；入队不提前推进基线；30 秒合并只传本批路径；补图新增海报走增量；连续同步不重复写；全库修复旧图/缺失目标；签名缓存只属于单轮。
- 红测（基线 5 个失败）：同名同尺寸+mtime 保留的重刮；`_write_webp` 失败被吞；`db.update_artwork` 失败被吞；目标缺失增量不补；只匹配目录时影片行保留旧引用。

基线运行：

```bash
python -m pytest -q tests/test_fnos_poster_refresh.py -p no:cacheprovider
# 5 failed, 7 passed
python -m pytest -q tests/test_fnos_bridge.py tests/test_fnos_incremental.py \
  tests/test_fnos_automation.py tests/test_fnos_poster_refresh.py -p no:cacheprovider
# 5 failed, 82 passed
```

补丁后（独立 worktree）：

```bash
python -m pytest -q tests/test_fnos_poster_refresh.py -p no:cacheprovider
# 12 passed
python -m pytest -q tests/test_fnos_bridge.py tests/test_fnos_incremental.py \
  tests/test_fnos_automation.py tests/test_fnos_database.py tests/test_fnos_path_map.py -p no:cacheprovider
# 89 passed
```

## 未验证 / 未做

- 未连接真实 NAS/飞牛影视库，未触发任何同步，未检查 fnOS 客户端或服务端缩略图缓存。
- 未修改生产代码；补丁未提交到本分支，由 164-B 在其写入改动中落地。
- 未覆盖多影片目录、fanart 内容变化、item guid 变化（fnOS 重建条目）等相邻路径。