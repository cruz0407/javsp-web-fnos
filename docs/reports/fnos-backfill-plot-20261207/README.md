# 飞牛增量同步补抓缺失 DMM 简介（#116）

- 基线：开工复核 `d61fcf2`；推送前 `origin/main` 已前进到 `a7454e3`（合并榜单横版 fanart），本分支已 rebase 到该基线，未改动榜单逻辑。
- 功能提交：`7b20934`（`feat: 飞牛增量同步补抓缺失 DMM 简介`）。
- 分支：`feat/fnos-backfill-plot`；不推 main，不部署生产。

## 行为

- 增量候选：原有新入库、文件/资料/图片/字幕变化、失败重试之外，新增“NFO `plot` 与 `outline` 都为空且番号可识别”的已知条目。扫描只读已知 `entries` 的 NFO，不遍历媒体目录。
- 复用 `movie_copy.fetch_copy` 抓取 DMM/FANZA 日文简介，复用 `copy_translate.engines_for_preset("default")` 的预设翻译梯队（默认 Google → MyMemory）。翻译全部失败时不写 NFO，按失败处理并进入重试。
- 补抓成功只写 NFO 的 `plot` 与 `originalplot`，`title`/`originaltitle` 不动；已有 `plot`、仅 `outline` 的 NFO、`manual-copy.json` 中的人工 plot 都不覆盖。联网前会再次读 NFO 校验，避免并发写入被覆盖。
- 成功后在同一次增量运行内调用 `handle_nfo` 更新飞牛影视 `item.overview`，不依赖“刮削后自动同步”或下一轮。飞牛条目不存在时只写 NFO，保留旧签名让下次增量重试入库。
- 设置（`data/fnos_bridge.json`）：
  - `plot_backfill_enabled` 默认 **开启**：这是 #116 的用户预期；只补空简介、每批限量、失败可重试，不覆盖人工内容。
  - `plot_backfill_limit` 默认 **20**，范围 1~200。
  - `plot_backfill_timeout` 默认 **60 秒**，范围 5~300；单条抓取+翻译超时只影响该条。
- 试运行只读扫描 NFO 并报告 `plot_backfill_total`、`plot_backfill_planned`、`plot_backfill_samples`，不联网、不写 NFO、不写飞牛 DB/图片、不改增量状态。

## 候选与失败排查 SQL（独立状态库 `data/fnos_sync_state.db`）

```sql
-- 已知条目（增量只 stat 这些 NFO，不遍历媒体目录）
SELECT key, nfo_path, video_path, status, mode, updated_at, error
FROM entries ORDER BY updated_at, key;

-- 下次增量会重试的失败/待处理条目
SELECT key, nfo_path, reason, attempts, last_error, added_at
FROM pending ORDER BY added_at, key;

-- 最近批次统计
SELECT id, mode, scope, status, total, updated, skipped, failed, resumed, started_at, finished_at, error
FROM batches ORDER BY started_at DESC LIMIT 5;
```

候选不是由 SQL 直接选出：`state.scan_entries()` 读取 `entries` 后逐个解析 NFO，条件为 `plot`/`outline` 均空、`uniqueid type=num|cid` 或 `num` 可被 `normalize_code` 识别、且 `manual_copy` 无人工 plot。每批取 `plot_backfill_limit` 条，常规变更/失败重试优先，其余按 `updated_at` 由旧到新。

## DMM/FANZA 请求

复用 `javsp_web/movie_copy.py`：

- 详情：`POST https://api.video.dmm.co.jp/graphql`，`JavSPWebCopy` 查询 `ppvContent(id)` 只取 `id/description/makerContentId`。
- 兜底搜索：`legacySearchPPV(limit: 30, queryWord: "<字母> <数字><后缀>")`，只保留与番号严格匹配的 cid。
- 先猜 cid 直查，再搜索最多 3 个候选；返回只保留日文 `description`，标题不进入简介链路。
- 翻译：预设 `default` 的 `translator.translation_engines`；未配置时回退 `google → mymemory`。

## NFO 写入示例

```xml
<!-- 补抓前：无 plot/originalplot，title 与 originaltitle 保持原值 -->
<movie>
  <title>标题不变</title>
  <originaltitle>日本語タイトル</originaltitle>
  <uniqueid type="num" default="true">TEST-001</uniqueid>
  <outline>（若存在则视为已有简介，不补抓）</outline>
</movie>

<!-- 补抓成功后：只新增/替换简介字段 -->
<movie>
  <title>标题不变</title>
  <originaltitle>日本語タイトル</originaltitle>
  <uniqueid type="num" default="true">TEST-001</uniqueid>
  <plot>中文简介</plot>
  <originalplot>日本語の紹介</originalplot>
</movie>
```

## 失败与重试

- 抓取失败、翻译失败、单条超时、NFO 写入失败：记录安全原因，`pending.reason='retry'`、`attempts+1`、`last_error` 保留；继续处理其余影片。
- 失败条目下次增量作为待重试候选重新走抓取/翻译；成功后清空 `pending` 并写入最新签名。
- 飞牛 DB 同步失败：NFO 已写但保留旧签名，下次增量按“文件变更”重新入库。
- 试运行不产生上述状态变更。

## 验证

```text
python -m unittest tests.test_fnos_incremental tests.test_fnos_bridge_api tests.test_fnos_bridge \
  tests.test_movie_copy tests.test_smart_copy tests.test_library_copy tests.test_scrape_copy
# Ran 109 tests ... OK

cd frontend
npm test          # 71 pass, 0 fail
npm run typecheck # OK
npm run build     # OK
```

测试均为隔离临时目录中的 NFO/飞牛 DB/状态 DB，DMM 与翻译使用 mock；覆盖：文件未变但缺 plot、已有 plot、仅 outline、人工 plot、抓取失败后重试、翻译失败后重试、超时后继续、其余影片继续、批量上限、重试持久化、试运行不写/不联网、设置开关关闭。

## 未验证

- 未对真实 DMM/FANZA、Google/MyMemory 发起网络请求（全部 mock）。
- 未连接真实飞牛影视 `trim.media` 数据库；仅用测试建表模拟 `item`/`person`/`item_tag`。
- 未做生产部署、未推 main、未在真实飞牛 NAS 上跑长批次。
