# 飞牛增量补同步缺失简介（#116 修正版）

- 基线：`a7454e3`（origin/main，合并榜单横版 fanart 后；本分支未改动榜单逻辑）。
- 功能提交：`fbf6f5a2d1`（`fix: 飞牛增量只补同步缺失简介，不在同步内抓取文案`）。
- 分支：`feat/fnos-backfill-plot`；不推 main，不部署生产。
- 修正点：飞牛同步不再抓取 DMM、不再调用翻译。NFO 缺简介由刮削侧既有“补简介”copy 任务按预设完成；飞牛同步只负责把 NFO 已有简介补写进飞牛影视。

## 职责边界

- 刮削侧（现有能力，复用）：
  - 智能扫描 `_copy_plot_decision` 发现 NFO 缺 `plot`/`outline` 时，按预设创建 `task_type=copy` 任务。
  - `_run_copy_task` 用 `movie_copy` + 预设翻译梯队抓取并写入 NFO `plot/originalplot`。
  - 成功后 `_notify_fnos_after_scrape` 调用 `notify_scrape_completed`，把影片 NFO 加入飞牛增量队列；即使关闭“刮削后自动同步”也会入队。
- 飞牛同步侧（本分支）：
  - 增量只读已知 `entries`，不遍历媒体目录，不联网抓文案。
  - 对文件未变、NFO `plot`（含 `outline`）非空、但飞牛 `item.overview` 为空的条目，加入本次增量候选。
  - 候选走现有 `handle_nfo`：把 NFO 简介写入飞牛 `item.overview`，不重写 NFO。
  - 两边一致时不产生候选，不写飞牛 DB、不改签名。
  - 飞牛 `overview` 已有内容（人工或旧同步）时不覆盖。
  - 设置项 `plot_backfill_enabled` 默认开启，控制是否启用上述缺失简介补同步；关闭后只处理原有变更/失败重试。

## 候选 SQL（独立状态库 `data/fnos_sync_state.db` 与飞牛 DB）

```sql
-- 已知条目；增量只 stat 这些 NFO，不遍历媒体目录
SELECT key, nfo_path, video_path, item_guid, signature, status, updated_at, error
FROM entries ORDER BY updated_at, key;

-- 飞牛侧简介为空（检测时按 item_guid / video_path / 目录逐条读取）
SELECT guid, path, overview FROM item
WHERE overview IS NULL OR trim(overview)='';

-- 失败/待重试
SELECT key, nfo_path, reason, attempts, last_error, added_at
FROM pending ORDER BY added_at, key;
```

候选判定：`entries.current_signature == entries.signature`（文件未变）、NFO `plot` 或 `outline` 非空、且飞牛对应 `item.overview` 为空。常规变更/失败重试优先；缺失简介条目只补当前缺失片，不做全库重扫。

## 请求与网络

- 飞牛同步：零 DMM 请求、零翻译请求；测试用 `AssertionError` 断言 `movie_copy.fetch_copy` 与 `copy_translate.translate_values_with_engines` 均未被调用。
- 刮削侧补简介仍复用既有 DMM `movie_copy.fetch_copy` 与预设 `translation_engines`，不属于本次飞牛增量。

## NFO 与飞牛写入

```xml
<!-- 同步只读取该 NFO，不修改 title/plot/originalplot -->
<movie>
  <title>标题不变</title>
  <originaltitle>日本語タイトル</originaltitle>
  <uniqueid type="num" default="true">TEST-001</uniqueid>
  <plot>中文简介</plot>
  <originalplot>日本語の紹介</originalplot>
</movie>
```

- NFO 已有简介、飞牛 `overview` 为空：本次增量写 `item.overview=NFO.plot`，NFO 字节不变。
- 再跑一次：检测到 `overview` 已非空，`found=0`、`updated=0`、`plot_backfilled=0`，`item.update_time` 不变。
- 多片：只选缺失片；已一致影片不进入结果。
- 失败：`handle_nfo` 异常时 `mark_failure`，`pending.attempts` 增加；下次增量重试，成功后清空。
- 试运行：只读探测并报告 `plot_backfill_total/planned/samples`，不写飞牛 DB、NFO、图片或增量状态。

## 验证

```text
python -m unittest tests.test_fnos_bridge tests.test_fnos_bridge_api tests.test_fnos_incremental \
  tests.test_fnos_automation tests.test_smart_copy tests.test_library_copy tests.test_scrape_copy \
  tests.test_task_store tests.test_library_catalog
# Ran 192 tests ... OK

cd frontend
npm test          # 71 pass, 0 fail
npm run typecheck # OK
npm run build     # OK
```

新增回归覆盖：NFO 有简介且文件未变、飞牛 overview 为空 -> 单次增量只补该片；第二次零写入；多片只选缺失片；已有/人工飞牛简介不覆盖；失败后 pending/attempts=1 且下次重试；手动/定时/试运行；同步内零 DMM/翻译调用；仅 `outline` 视为已有简介。

## 未验证

- 未连接真实飞牛 `trim.media` 数据库与真实 NAS 长批次；测试使用隔离 SQLite。
- 未发起真实 DMM/翻译网络请求；刮削侧补简介链路为既有能力，本次仅复用并入队。
- 未做生产部署、未推 main。
