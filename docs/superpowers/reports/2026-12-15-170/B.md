# 170-B 自动巡检与定向刷新：历史旧 400px 展示图

日期：2026-12-15
基线：`bc9cce4e81a14e62c819506005b4dae2c289ab7b`
候选分支：`feat/170-B-thumb-audit`（未合入 main/latest，未部署，未写生产）
提交：
- 测试：`649d1465187d417d0c85b7426e9853db78cca507`（`test(fnos): 锁定 400px 展示图巡检与定向刷新`）
- 实现：`bcfd727e8316a652aaa06afb564394d2973e1eea`（`feat(fnos): 自动巡检并定向刷新历史 400px 展示图`）
- 收口修复：`4a8f098b700138dc8626f2d4a9493e72484653dd`（`fix(fnos): 校准 400px 巡检计数并显式记录并发跳过`）
- 报告：独立文档提交（本文件，含收口更新）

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
   - 不可读、权限不足、无法解码、尺寸异常、源图/目标缺失、数据库不可用、缓存目录缺失/不可读、当前 rel 无 400px 缓存均返回 `unverified`，不写库、不删缓存。
5. **展示图发现**：复用 166-C 的缓存边界（`JAVSP_FNOS_TRIM_CACHE_DIR`，默认 `/trim/cache`），最多 3 层、不跟随符号链接，只取图片扩展名；文件名包含影片 `guid`（含去连字符形式）、当前/旧 `poster-<guid>` 文件名或目标 stem 的作为候选。**当前 rel 没有对应 400px 缓存时计 `unverified`（“当前 rel 的 400px 展示图缓存不存在”），不再计 `fresh`/正常**；不凭空刷新。
6. **定向刷新复用现有链路**：只调用 `refresh._refresh_locked`，在 `pins.film_lock(guid)` 内执行；复用现有版本号单调递增、路径切换、数据库事务/备份/回滚、提交后旧版本清理、缓存定向清理和写入戳更新。刷新失败会回滚并清理新版本文件。
7. **保护**：手工封面标记 `.javsp-manual-cover.json` 与源图字节不改；数据库引用不属于该影片版本链的外部/手动海报直接标记 `protected`，不刷新不删缓存；共享旧路径的其它行随刷新一起迁移，指向其它图片的行和文件保持不变。
8. **并发单次刷新与显式并发跳过**：同一影片的“检测 + 刷新”都在 `pins.film_lock(guid)` 内；并发的第二次巡检在进锁前记录当前 `posters` 引用，等待锁后若引用已被其他任务更新或扫描到的展示图缓存已消失，则显式计 `concurrent_skip`（同时计 `unverified`），不重复刷新、不删除其它任务正在处理的缓存。
9. **失败与限次重试**：刷新异常计 `failed`，不增加 `refreshed`，保留旧目标与展示图，记录失败尝试与指纹；同一指纹最多尝试 `MAX_REFRESH_ATTEMPTS = 3` 次，后续返回“重试上限”失败计数。源图/目标/展示图指纹变化后重新计数。
10. **无变化零写**：新鲜/无当前 rel 缓存/无法检测路径不写数据库、目标 WebP、源图、展示图缓存；无失败且无需推进游标时不创建/改写巡检状态文件；同数据二次同步零刷新。

### 最小接入 `javsp_web/fnos_bridge/runner.py`

- 仅增加 `_run_thumb_audit` 与 4 个返回路径调用；不修改 `server.py`、前端、Dockerfile、CI、`artwork.py`。
- `run_once` 汇总新增：
  - 嵌套 `summary["thumb_audit"]`：`checked / fresh / detected / planned / refreshed / failed / unverified / concurrent_skip / protected / items / reasons / cache / rotation / duration`
  - 扁平计数：`thumb_detected / thumb_refreshed / thumb_failed / thumb_unverified / thumb_concurrent_skip`
  - 收口后 `cache` 额外含 `unreadable / config_hint`，`checked` 项额外含 `concurrent_skip` 布尔字段；`audit.status()` 额外返回 `cache_available` 与 `config_hint`。
- 原有 `found/updated/skipped/failed` 语义不变：展示图刷新单独计数，不冒充元数据更新。

### 计数语义（收口后）

| 字段 | 含义 |
| --- | --- |
| `checked` | 本轮巡检的影片数（有界） |
| `fresh` | **有当前 rel 的 400px 展示图缓存且**与当前源/目标一致（正常压缩/裁剪） |
| `detected` | 确证旧展示图/目标不一致的影片数（试运行也计入） |
| `planned` | 试运行中本应刷新的数量 |
| `refreshed` | 定向刷新成功数 |
| `failed` | 刷新失败（含达到重试上限），绝不计入 `refreshed` |
| `unverified` | 无法检测：缓存目录缺失/不可读/当前 rel 无 400px 缓存/权限不足/解码失败/差异不足/源目标或数据库缺失，以及显式并发跳过等 |
| `concurrent_skip` | **显式并发跳过计数**（同时计入 `unverified`）：等待影片锁期间引用已被其他任务更新，或扫描后展示图缓存被其他任务清理；item 同时带 `concurrent_skip: true` 与 `status: "unverified"`，不再由 C 从“文件消失”报错文案推断 |
| `protected` | 外部/手动海报跳过 |

计数器不再存在“无缓存 = 正常”的歧义：缓存目录缺失/不可读或当前 rel 无 400px 缓存时不会增加 `fresh`；未挂载飞牛缓存目录时本轮所有 `checked` 影片全部计 `unverified`，并在结果 `cache.note` / `cache.config_hint`、item 原因、日志与 `audit.status().config_hint` 给出配置提示（只读挂载 `/vol2/trim.media/cache/img -> /trim/cache:ro` 或设置 `JAVSP_FNOS_TRIM_CACHE_DIR`）。

## 三、先红测与测试覆盖

测试文件：`tests/test_fnos_thumb_audit.py`（21 项，较首版新增 5 项收口测试）。

先红记录：实现前在基线 `bc9cce4e` 运行 `python -m unittest tests.test_fnos_thumb_audit -q`，失败：
`ImportError: cannot import name 'audit' from 'javsp_web.fnos_bridge'`。随后实现模块与 runner 接入转绿。

| 要求 | 测试 |
| --- | --- |
| 旧图 + 签名未变仍发现并定向刷新 | `test_unchanged_sync_detects_stale_400px_display_and_refreshes_one_film` |
| 全库存量覆盖 | `test_full_scope_covers_all_existing_stock` |
| 正常压缩/裁剪不误报、零写 | `test_normal_compression_and_crop_are_fresh_with_zero_writes` |
| 二次同步零刷新零内容写 | `test_second_sync_same_data_zero_refresh_and_zero_content_write` |
| 不可读/无权限/不确定返回“无法检测” | `test_unreadable_or_uncertain_display_returns_cannot_detect_without_refresh`、`test_permission_error_is_unverified`、`test_uncertain_difference_is_unverified_and_not_refreshed`、`test_unreadable_cache_directory_is_unverified_and_does_not_skip_rotation`、`test_unmounted_cache_reports_unverified_cannot_detect` |
| 无缓存目录全部 unverified + 配置提示 | `test_missing_cache_directory_marks_every_checked_film_unverified`、`test_unmounted_cache_reports_unverified_cannot_detect` |
| 无当前 rel 400px 缓存不得计 fresh | `test_missing_current_rel_cache_is_unverified_not_fresh` |
| 只读缓存仍可检测旧图并刷新但不声称清理 | `test_readonly_cache_refreshes_without_claiming_cache_purge` |
| 显式并发跳过 | `test_concurrent_row_update_is_explicit_concurrent_skip`、`test_vanished_cache_between_scan_and_decode_is_explicit_concurrent_skip` |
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
| `python -m unittest tests.test_fnos_thumb_audit -q` | **21 项通过**（收口后复跑） |
| `python -m unittest tests.test_fnos_bridge tests.test_fnos_bridge_api tests.test_fnos_incremental tests.test_fnos_poster_refresh tests.test_fnos_poster_force_refresh tests.test_poster_display_166b tests.test_fnos_writes_164b tests.test_fnos_path_io tests.test_fnos_automation -q` | **158 项通过**（收口后相关回归） |
| 有界批次性能采样（12 部库，批次 4，4 部旧图实际刷新） | `audit duration 0.2763s`，解码 12 次，`checked=4 detected=4 refreshed=4` |

说明：首次合并跑 197 项时出现过一次与断言无关的 Windows 临时目录清理竞态（`test_fnos_poster_refresh` 中临时目录非空），该用例单独运行通过、整组立即复跑 197 项全部通过；未改该既有测试。

## 五、页面/API 接线（交 E，未应用）

现有 `/api/fnos-bridge/status`、`/api/fnos-bridge/history` 已返回完整 `last_run`，无需改 `server.py` 即可读取：
`thumb_detected`、`thumb_refreshed`、`thumb_failed`、`thumb_unverified`、`thumb_concurrent_skip` 及 `thumb_audit` 明细（含显式 `concurrent_skip` 字段/计数、item `concurrent_skip`）。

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
+            for key in ("thumb_detected", "thumb_refreshed", "thumb_failed", "thumb_unverified", "thumb_concurrent_skip")
+        },
+    }
+
+
+@router.post("/api/fnos-bridge/thumb-audit/run")
+def fnos_thumb_audit_run(_: dict = Depends(require_operator)) -> dict:
+    return thumb_audit.run(manager.settings(), manager.log, scope="full")
```

页面侧最小接线：在 `frontend/src/features/fnos/model.ts` 的 `BridgeRun` 增加
`thumb_detected?: number; thumb_refreshed?: number; thumb_failed?: number; thumb_unverified?: number; thumb_concurrent_skip?: number;`
并在同步结果/历史卡片显示“检测 / 刷新 / 失败 / 未能验证 / 并发跳过”计数即可；并发跳过为显式字段，不再从“文件消失”错误文案推断。若增加手动巡检按钮，调用上面的 POST 端点，权限沿用 `require_operator`，并与现有同步按钮相同在运行中禁用。

## 六、未验证与边界

- **真实飞牛缓存布局与挂载未验证**：本机没有挂载 `@appmeta/trim.media` 缓存做端到端解码；真实命名已由候选补验通过 SSH 只读核实（见第七节），未挂载或当前 rel 缓存无法关联时明确返回“无法检测/待生成”，不会误刷新。
- **真实 NAS/飞牛数据库、生产图片、Docker 构建与 CI 未运行**：全部为临时目录合成夹具与本地回环 HTTP 验证。
- **全库存量范围**：全库巡检覆盖 `sync_state` 中已有的 NFO 条目；没有 NFO/不在同步状态且无法定位源图的数据库条目不做无源猜测。
- **性能**：每轮解码与比对受批次上限约束（实测 4 部刷新 0.276s），但缓存目录元数据枚举仍随缓存文件数线性增长；未在真实 NAS 大缓存上测过。
- **并发范围**：进程内同影片巡检/刷新由 `pins.film_lock` 串行，单次刷新有测试；跨进程同时巡检仅由 SQLite `BEGIN IMMEDIATE` 保证写一致，未做跨进程单次去重验证。
- **手工/外部/共享保护**：由合成测试覆盖；未在真实飞牛 UI 人工选图场景复验。
- **只读缓存挂载的边界**：只读挂载下巡检仍可读取并检测旧图，定向刷新通过版本化路径成功且不声称删除缓存；但旧缓存文件无法删除。若旧缓存文件名仍包含同一 guid 并在后续轮次被当作当前缓存命中，可能再次判定旧图；正式挂载需按运维策略提供可读写缓存目录或在只读场景接受旧缓存残留提示。
- **并发跳过检测**：进程内按影片锁前快照的引用变化与缓存文件存在性显式判定，同时保留 `concurrent_skip` 计数与 item 标记；跨进程同时修改的极端时序仍由 SQLite 事务保证一致，未做跨进程并发跳过压测。

## 七、候选补验：真实缓存命名与版本链（2026-12-15）

依据 SSH 只读核实的生产缓存布局（`/vol2/trim.media/cache/img`）：
- `poster-<guid>.webp.400.0.-1` 171 个、`poster-<guid>-v1.webp.400.0.-1` 88 个，poster 400px 共 262 个；fanart 也有固定名/v1 同类后缀。
- 旧 `_scan_cache` 按最后一个扩展名过滤，会把 `.webp.400.0.-1` 误判为非图片；且按 guid 子串匹配会把旧固定名、其它版本甚至同 guid fanart 都当作当前展示图候选。

最小修（`javsp_web/fnos_bridge/audit.py`）：
1. **真实后缀识别**：`_DISPLAY_NAME` 解析 `<basename>.<ext>.<width>.<...>`，识别 `.webp.400.0.-1` 并只保留 width=400（跳过 `.540`/`.1440` 等非 400 缓存），同时兼容既有 `thumb-<guid>-400.webp` 普通扩展名夹具。
2. **当前 rel 精确匹配**：真实结构化缓存必须 `stem == basename(current posters rel)`；旧固定名、旧 `-vN` 缓存、fanart/act 均不参与当前展示图判定，旧结构化缓存记录到 `item.legacy_display`。当前 rel 无缓存时返回 `unverified`（原因含「当前 rel」「400px」「待生成/未验证」，并注明历史残留数量），零写库/零删缓存。
3. **区分 address_changed 与 display_verified**：结果新增 `address_changed`/`display_verified` 计数，item/refresh 明细新增 `address_changed`/`display_verified`/`display_status`/`display_reason`。确认旧图刷新只代表地址已换（`address_changed=true`，`display_verified=false`，`display_status=unverified`，说明待生成/未验证）；后续轮次若只有旧缓存残留而当前 rel 无缓存，仍为 `unverified`，不会继续升版；只有读到当前 rel 的 400px 缓存且内容一致才计 `fresh` 并 `display_verified=1`。

补验覆盖矩阵（`tests/test_fnos_thumb_audit.py`，21 项基础上新增 6 项 → 27 项）：

| 要求 | 用例 |
| --- | --- |
| 只有旧固定名、当前 v1 无缓存 → unverified、零写 | `RealCacheNamingTests.test_old_fixed_cache_only_is_unverified_with_zero_writes` |
| 旧固定名与正确 v1 共存 → 不刷新 | `RealCacheNamingTests.test_old_fixed_and_correct_current_v1_coexist_is_fresh_without_refresh` |
| v1 确认旧图 → 升 v2、保留旧缓存；再跑两次不换版；未读新图前区分 address_changed/display_verified | `RealCacheNamingTests.test_v1_stale_refreshes_to_v2_retains_old_cache_and_never_versions_again` |
| 真实后缀 `.webp.400.0.-1` 识别（非仅 `-v1.webp`） | 上述全部真实命名夹具；`_scan_cache` 识别旧固定名与 v1 两种后缀并跳过非 400 宽度 |
| 真实命名读失败 | `RealCacheNamingTests.test_real_suffix_read_failure_is_unverified_with_zero_writes` |
| 同 GUID/不同 GUID 隔离 | `RealCacheNamingTests.test_real_suffix_same_guid_other_shard_and_other_guid_are_isolated` |
| 并发生成只升一次版本 | `RealCacheNamingTests.test_real_suffix_concurrent_audits_generate_only_one_new_version` |

## 八、回退

- 生产无改动。回退收口修复 `4a8f098b700138dc8626f2d4a9493e72484653dd` 可仅撤销计数语义/并发字段改动；完整回退实现提交 `bcfd727e8316a652aaa06afb564394d2973e1eea` 与测试提交 `649d1465187d417d0c85b7426e9853db78cca507` 即可恢复原同步行为；无数据库 schema 迁移。
- 预留状态文件 `data/fnos_thumb_audit.json`（轮巡游标/失败重试计数）可直接删除，不影响源图、目标 WebP 与版本注册表。
- 已由巡检触发的定向刷新沿用现有版本注册表（`data/fnos_poster_versions.json`）与版本化路径，文件本身有效；回退后默认增量不会改回旧路径。
