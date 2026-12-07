# 飞牛增量补同步缺失简介（#116 修正版）

- 基线：`a7454e3`（origin/main，合并榜单横版 fanart 后；本分支未改动榜单逻辑）。
- 功能提交：`PENDING_SHA`（`fix: 飞牛增量按标识批查缺失简介，只条件写 overview`）。
- 分支：`feat/fnos-backfill-plot`；不推 main，不部署生产。
- 修正点：飞牛同步不再抓取 DMM、不再调用翻译。NFO 缺简介由刮削侧既有“补简介”copy 任务按预设完成；飞牛同步只负责把 NFO 已有简介补写进飞牛影视。

## 职责边界

- 刮削侧（现有能力，复用）：
  - 智能扫描 `_copy_plot_decision` 发现 NFO 缺 `plot`/`outline` 时，按预设创建 `task_type=copy` 任务。
  - `_run_copy_task` 用 `movie_copy` + 预设翻译梯队抓取并写入 NFO `plot/originalplot`。
  - 成功后 `_notify_fnos_after_scrape` 调用 `notify_scrape_completed`，把影片 NFO 加入飞牛增量队列；即使关闭“刮削后自动同步”也会入队。
- 飞牛同步侧（本分支）：
  - 增量只读已知 `entries`，不遍历媒体目录，不联网抓文案。
  - 先按已知 `item_guid` / path_map 后的视频路径分批查询飞牛 `item.overview` 为空（NULL 或空白）的条目。
  - 只对这批缺失条目读取并解析 NFO；NFO `plot`（含 `outline`）非空才补同步，不解析其余已知 NFO。
  - 仅因飞牛缺简介入选的条目只执行条件更新 `UPDATE item SET overview=? WHERE overview 为空`，不调用 `handle_nfo`，不更新标题/演员/标签/图片/`update_time`，也不重写 NFO。
  - 写前条件再次确认 overview 为空；若检测后已被人工补上则跳过，不覆盖。
  - 两边一致时不产生候选，不写飞牛 DB、不改签名。
  - 飞牛 `overview` 已有内容（人工或旧同步）时不覆盖。
  - 设置项 `plot_backfill_enabled` 默认开启，控制是否启用上述缺失简介补同步；关闭后只处理原有变更/失败重试。

## 候选 SQL（独立状态库 `data/fnos_sync_state.db` 与飞牛 DB）

```sql
-- 已知条目；增量只 stat 这些 NFO，不遍历媒体目录
SELECT key, nfo_path, video_path, item_guid, signature, status, updated_at, error
FROM entries ORDER BY updated_at, key;

-- 飞牛侧简介为空；按已知 identifier 分批查询（每批 400 个 guid/path）
SELECT guid, path FROM item
WHERE (overview IS NULL OR trim(overview)='')
  AND (guid IN (...) OR path IN (...));

-- 失败/待重试
SELECT key, nfo_path, reason, attempts, last_error, added_at
FROM pending ORDER BY added_at, key;
```

候选判定：先批量得到飞牛 `item.overview` 为空的已知条目，再只解析这些 NFO，要求 `plot` 或 `outline` 非空。常规变更/失败重试走原路径；仅缺简介条目只补当前缺失片，不解析全部 NFO、不做全库重扫。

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

- NFO 已有简介、飞牛 `overview` 为空：本次增量只写 `item.overview=NFO.plot`，NFO 字节不变；除 `overview` 外 item 行字段（含 `update_time`）不变。
- 再跑一次：批量查询已无空 overview，`found=0`、`updated=0`、`plot_backfilled=0`，且不再解析已知 NFO（解析列表为空）。
- 多片：只选缺失片；已一致影片不进入结果，也不读取其 NFO。
- 写前若人工已补 overview，条件更新影响 0 行，跳过并保留人工值。
- 失败：条件更新异常时 `mark_failure(reason='overview')`，`pending.attempts` 增加；下次增量仍走仅 overview 路径重试。
- 试运行：只读探测并报告 `plot_backfill_total/planned/samples`，不写飞牛 DB、NFO、图片或增量状态。

## 验证

```text
python -m unittest tests.test_fnos_bridge tests.test_fnos_bridge_api tests.test_fnos_incremental \
  tests.test_fnos_automation tests.test_smart_copy tests.test_library_copy tests.test_scrape_copy \
  tests.test_task_store tests.test_library_catalog
# Ran 194 tests ... OK

cd frontend
npm test          # 71 pass, 0 fail
npm run typecheck # OK
npm run build     # OK
```

新增回归覆盖：NFO 有简介且文件未变、飞牛 overview 为空 -> 单次增量只补该片；NFO 解析列表仅缺失片；item 实际变更字段仅 `overview`（`update_time` 不变）；第二次零写入且零 NFO 解析；多片只选缺失片；已有/并发人工飞牛简介不覆盖；失败后 pending reason=overview、attempts=1 且下次重试；手动/定时/试运行；同步内零 DMM/翻译调用；仅 `outline` 视为已有简介。

## 未验证

- 未连接真实飞牛 `trim.media` 数据库与真实 NAS 长批次；测试使用隔离 SQLite。
- 未发起真实 DMM/翻译网络请求；刮削侧补简介链路为既有能力，本次仅复用并入队。
- 未做生产部署、未推 main。
