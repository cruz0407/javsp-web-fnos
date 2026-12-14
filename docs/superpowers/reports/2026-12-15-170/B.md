# 170-B 自动巡检与定向刷新：历史旧 400px 展示图

日期：2026-12-15
基线：`bc9cce4e81a14e62c819506005b4dae2c289ab7b`
候选分支：`feat/170-B-thumb-audit`（未合入 main/latest，未部署，未写生产）
提交：
- 测试：`649d1465187d417d0c85b7426e9853db78cca507`（`test(fnos): 锁定 400px 展示图巡检与定向刷新`）
- 实现：`bcfd727e8316a652aaa06afb564394d2973e1eea`（`feat(fnos): 自动巡检并定向刷新历史 400px 展示图`）
- 报告：独立文档提交（本文件）

隔离：全部测试使用临时目录、合成图片、临时 SQLite 与本地回环 HTTP 服务；未连接 NAS/飞牛、未挂载真实缓存、未触发真实同步、不含凭据或真实影片信息。

## 一、根因

同步写入链的“正确”只证明**源图**与**飞牛目标 WebP**以及写入戳/数据库引用一致；飞牛 400px 展示图是另一层按路径/条目缓存的派生文件。只要媒体目录签名与写入戳未变，`run_once` 的增量候选为 0，历史旧展示图不会被检查，即使源图和目标 WebP 都已正确。

- 旧同步路径：`runner.run_once` 只在候选非空时处理；无候选直接返回。
- 旧强刷路径：`fnos_bridge.refresh` 只能按影片手动触发，不会在同步中自动发现历史旧展示图。
- 旧检测方式：没有解码比对源图/目标/展示图，也没有区分正常重压缩与旧图；按字节比较会因 JPEG/WebP/质量差异误报。

## 二、实现

### 新增 `javsp_web/fnos_bridge/audit.py`

1. **同步全路径接入**：`runner._run_thumb_audit` 在正常结束、无候选提前返回、媒体不可达、数据库打开失败四类路径都会执行巡检；因此“源图与目标正确、签名未变”的增量同步仍能发现旧 400px 展示图。
2. **全库覆盖存量**：`scope=full` 审计所有已知条目（`sync_state.entries()` 中状态为 `succeeded` 的影片），不受轮巡上限限制。
3. **增量/自动有界轮巡**：非全库按 `guid` 排序，用持久游标每次取 `AUDIT_BATCH_LIMIT`（默认 8）条循环推进，写回 `data/fnos_thumb_audit.json`。游标只在完整审计该批次后推进；未挂载/不可读缓存或数据库不可用时**不推进**，恢复后不会漏检。条目数不大于批次时每轮覆盖全部条目，不写游标状态文件。
4. **解码比对**：现用 `PIL` 解码源图、目标 WebP、展示图，按展示图解码尺寸归一化，比较 `fit` 与中心/左/右/上/下裁剪后的 RGB 平均绝对误差（MAE）：
   - `MAE <= 8.0`：正常压缩/不同编码/裁剪变化，判定新鲜，不写不删。
   - `MAE >= 22.0`：确证旧图（或目标与源图不一致），才进入定向刷新。
   - `8.0 < MAE < 22.0`：差异不足以确证，返回 `unverified`（“无法检测”+原因），不刷新。
   - 不可读、权限不足、无法解码、尺寸异常、源图/目标缺失、数据库不可用、未挂载缓存均返回 `unverified`，不写库、不删缓存。
5. **展示图发现**：复用 166-C 的缓存边界（`JAVSP_FNOS_TRIM_CACHE_DIR`，默认 `/trim/cache`），最多 3 层、不跟随符号链接，只取图片扩展名；文件名包含影片 `guid`（含去连字符形式）、当前/旧 `poster-<guid>` 文件名或目标 stem 的作为候选。未命中缓存即视为无旧展示图（fresh），不凭空刷新。
6. **定向刷新复用现有链路**：只调用 `refresh._refresh_locked`，在 `pins.film_lock(guid)` 内执行；复用现有版本号单调递增、路径切换、数据库事务/备份/回滚、提交后旧版本清理、缓存定向清理和写入戳更新。刷新失败会回滚并清理新版本文件。
7. **保护**：手工封面标记 `.javsp-manual-cover.json` 与源图字节不改；数据库引用不属于该影片版本链的外部/手动海报直接标记 `protected`，不刷新不删缓存；共享旧路径的其它行随刷新一起迁移，指向其它图片的行和文件保持不变。
8. **并发单次刷新**：同一影片的“检测 + 刷新”都在 `pins.film_lock(guid)` 内；并发的第二次巡检等待后重新读取数据库与缓存，看到展示图已清理/新鲜而不再刷新。
9. **失败与限次重试**：刷新异常计 `failed`，不增加 `refreshed`，保留旧目标与展示图，记录失败尝试与指纹；同一指纹最多尝试 `MAX_REFRESH_ATTEMPTS = 3` 次，后续返回“重试上限”失败计数。源图/目标/展示图指纹变化后重新计数。
10. **无变化零写**：新鲜/无缓存/无法检测路径不写数据库、目标 WebP、源图、展示图缓存；无失败且无需推进游标时不创建/改写巡检状态文件；同数据二次同步零刷新。

### 最小接入 `javsp_web/fnos_bridge/runner.py`

- 仅增加 `_run_thumb_audit` 与 4 个返回路径调用（+47 行）；不修改 `server.py`、前端、Dockerfile、CI、`artwork.py`。
- `run_once` 汇总新增：
  - 嵌套 `summary["thumb_audit"]`：`checked / fresh / detected / planned / refreshed / failed / unverified / protected / items / reasons / cache / rotation / duration`
  - 扁平计数：`thumb_detected / thumb_refreshed / thumb_failed / thumb_unverified`
- 原有 `found/updated/skipped/failed` 语义不变：展示图刷新单独计数，不冒充元数据更新。

### 计数语义

| 字段 | 含义 |
| --- | --- |
| `checked` | 本轮巡检的影片数（有界） |
| `fresh` | 有展示图且与当前源/目标一致，或无展示图缓存 |
| `detected` | 确证旧展示图/目标不一致的影片数（试运行也计入） |
| `planned` | 试运行中本应刷新的数量 |
| `refreshed` | 定向刷新成功数 |
| `failed` | 刷新失败（含达到重试上限），绝不计入 `refreshed` |
| `unverified` | 无法检测：未挂载/不可读/权限/损坏/差异不足/源目标数据库缺失等 |
| `protected` | 外部/手动海报跳过 |

## 三、先红测与测试覆盖

测试文件：`tests/test_fnos_thumb_audit.py`（16 项）。

先红记录：实现前在基线 `bc9cce4e` 运行 `python -m unittest tests.test_fnos_thumb_audit -q`，失败：
`ImportError: cannot import name 'audit' from 'javsp_web.fnos_bridge'`。随后实现模块与 runner 接入转绿。

| 要求 | 测试 |
| --- | --- |
| 旧图 + 签名未变仍发现并定向刷新 | `test_unchanged_sync_detects_stale_400px_display_and_refreshes_one_film` |
| 全库存量覆盖 | `test_full_scope_covers_all_existing_stock` |
| 正常压缩/裁剪不误报、零写 | `test_normal_compression_and_crop_are_fresh_with_zero_writes` |
| 二次同步零刷新零内容写 | `test_second_sync_same_data_zero_refresh_and_zero_content_write` |
| 不可读/无权限/不确定返回“无法检测” | `test_unreadable_or_uncertain_display_returns_cannot_detect_without_refresh`、`test_permission_error_is_unverified`、`test_uncertain_difference_is_unverified_and_not_refreshed`、`test_unreadable_cache_directory_is_unverified_and_does_not_skip_rotation`、`test_unmounted_cache_reports_unverified_cannot_detect` |
| 并发只刷新一次 | `test_concurrent_audits_refresh_only_once` |
| 失败不误报成功、恢复后重试 | `test_refresh_failure_is_reported_and_retry_succeeds_later` |
| 限次重试 | `test_retry_limit_stops_repeated_failed_refreshes` |
| 手工图/外部海报/共享引用 | `test_manual_external_and_shared_references_are_protected` |
| 增量有界轮巡、不漏检、无变化队列 | `test_incremental_rotation_is_bounded_and_never_misses_stale_display` |
| 隔离验证实际返回缩略图更新 | `test_isolated_http_thumbnail_is_actually_updated`（本地 HTTP：刷新前返回 400×600 旧绿色，刷新后返回 400×600 新红色） |
| 性能预算 | `test_audit_performance_budget_on_bounded_batch`（每部最多解码 3 张；6 部以上 4 部批次 < 5 秒） |

## 四、实际验证

| 命令 | 结果 |
| --- | --- |
| `python -m unittest tests.test_fnos_thumb_audit -q` | **16 项通过** |
| `python -m unittest tests.test_fnos_thumb_audit tests.test_fnos_bridge tests.test_fnos_bridge_api tests.test_fnos_incremental tests.test_fnos_poster_refresh tests.test_fnos_poster_force_refresh tests.test_poster_display_166b tests.test_fnos_writes_164b tests.test_fnos_path_io tests.test_fnos_path_map tests.test_fnos_video_match tests.test_fnos_automation -q` | **197 项通过**（16 新 + 181 既有回归） |
| 有界批次性能采样（12 部库，批次 4，4 部旧图实际刷新） | `audit duration 0.2763s`，解码 12 次，`checked=4 detected=4 refreshed=4` |

说明：首次合并跑 197 项时出现过一次与断言无关的 Windows 临时目录清理竞态（`test_fnos_poster_refresh` 中临时目录非空），该用例单独运行通过、整组立即复跑 197 项全部通过；未改该既有测试。

## 五、页面/API 接线（交 E，未应用）

现有 `/api/fnos-bridge/status`、`/api/fnos-bridge/history` 已返回完整 `last_run`，无需改 `server.py` 即可读取：
`thumb_detected`、`thumb_refreshed`、`thumb_failed`、`thumb_unverified` 及 `thumb_audit` 明细。

如需显式巡检状态/手动触发端点，建议在 `javsp_web/fnos_bridge_api.py` 接线：

```diff
--- a/javsp_web/fnos_bridge_api.py
+++ b/javsp_web/fnos_bridge_api.py
@@
 from .fnos_bridge import refresh as poster_refresh
+from .fnos_bridge import audit as thumb_audit
@@
 from .fnos_bridge import database_delete
@@
+@router.get("/api/fnos-bridge/thumb-audit/status")
+def fnos_thumb_audit_status(_: dict = Depends(current_user)) -> dict:
+    last_run = manager.status().get("last_run") or {}
+    return {
+        "audit": thumb_audit.status(),
+        "last_run": last_run.get("thumb_audit") or {},
+        "counts": {
+            key: int(last_run.get(key) or 0)
+            for key in ("thumb_detected", "thumb_refreshed", "thumb_failed", "thumb_unverified")
+        },
+    }
+
+
+@router.post("/api/fnos-bridge/thumb-audit/run")
+def fnos_thumb_audit_run(_: dict = Depends(require_operator)) -> dict:
+    return thumb_audit.run(manager.settings(), manager.log, scope="full")
```

页面侧最小接线：在 `frontend/src/features/fnos/model.ts` 的 `BridgeRun` 增加
`thumb_detected?: number; thumb_refreshed?: number; thumb_failed?: number; thumb_unverified?: number;`
并在同步结果/历史卡片显示“检测 / 刷新 / 失败 / 未能验证”四项计数即可；若增加手动巡检按钮，调用上面的 POST 端点，权限沿用 `require_operator`，并与现有同步按钮相同在运行中禁用。

## 六、未验证与边界

- **真实飞牛缓存布局与挂载未验证**：本机没有挂载 `@appmeta/trim.media` 缓存，无法确认真实 400px 文件名一定包含 `guid` 或 `poster` stem；未挂载或命名无法关联时明确返回“无法检测”，不会误刷新。
- **真实 NAS/飞牛数据库、生产图片、Docker 构建与 CI 未运行**：全部为临时目录合成夹具与本地回环 HTTP 验证。
- **全库存量范围**：全库巡检覆盖 `sync_state` 中已有的 NFO 条目；没有 NFO/不在同步状态且无法定位源图的数据库条目不做无源猜测。
- **性能**：每轮解码与比对受批次上限约束（实测 4 部刷新 0.276s），但缓存目录元数据枚举仍随缓存文件数线性增长；未在真实 NAS 大缓存上测过。
- **并发范围**：进程内同影片巡检/刷新由 `pins.film_lock` 串行，单次刷新有测试；跨进程同时巡检仅由 SQLite `BEGIN IMMEDIATE` 保证写一致，未做跨进程单次去重验证。
- **手工/外部/共享保护**：由合成测试覆盖；未在真实飞牛 UI 人工选图场景复验。

## 七、回退

- 生产无改动。回退实现提交 `bcfd727e8316a652aaa06afb564394d2973e1eea` 与测试提交 `649d1465187d417d0c85b7426e9853db78cca507` 即可恢复原同步行为；无数据库 schema 迁移。
- 预留状态文件 `data/fnos_thumb_audit.json`（轮巡游标/失败重试计数）可直接删除，不影响源图、目标 WebP 与版本注册表。
- 已由巡检触发的定向刷新沿用现有版本注册表（`data/fnos_poster_versions.json`）与版本化路径，文件本身有效；回退后默认增量不会改回旧路径。
