# JavRanking DMM 月度榜单（167-A）

- 分支：`feat/167-A-backend`
- 基线：`a3948432`
- 范围：只新增后端来源与调度，不改原四来源、周榜、订阅流程。

## 线上只读探测（2026-12-14）

只记录月份、条数、名次、HTTP 状态、长度和 SHA-256；请求正文未落盘、未提交。

| 页面 | 状态 | 长度 | SHA-256 前缀 | 可识别条数 / 名次 |
| --- | --- | ---: | --- | --- |
| `rankings/index.md` | 200 | 5959 | `fe4c0fc38fc170c8` | 目录列出 9 个 `YYYY-MM` |
| `dmm-monthly-2026-11.md` | 200 | 19955 | `cac9ce2fe4d14cc0` | 100 / 1-100 |
| `dmm-monthly-2026-10.md` | 200 | 17169 | `a56bdaa9c88dd72e` | 92 / 1-100，含缺位 |
| `dmm-monthly-2026-09.md` | 404 | 0 | `e3b0c44298fc1c14` | 无 |
| `dmm-monthly-2026-12.md` | 404 | 0 | `e3b0c44298fc1c14` | 当前月尚未发布 |

目录中的可用月份（新到旧）：`2026-11`、`2026-10`、`2025-12`、`2025-11`、`2025-10`、`2025-09`、`2025-08`、`2025-07`、`2025-06`。

## 契约

- 新来源 ID：`javranking_dmm_monthly`。
- 周期：目录动态发现的 `YYYY-MM`，新到旧；`default_period` 为当前月（若已发布），否则最新月。
- 缓存：沿用共享 `RankingCache` 的 `source:period` 键，例如
  `data/rankings-cache.json` 中的 `javranking_dmm_monthly:2026-11`。
- 目录缓存：`data/javranking-months.json`，含成功时间戳与月份列表；TTL 1 小时。目录失败时保留上次成功列表，并缓存失败一小时，避免每个榜单请求重试。
- 校验：周期必须是 `YYYY-MM`，月份 01-12、年份 2000-2100；不在目录中的月份（如 `2026-09`、未来的 `2026-12`）在抓取前返回“不支持的榜单周期”。
- 榜单完整性：至少 80 个有效番号；低于阈值拒绝覆盖旧榜。`2026-10` 的 92 条可通过。
- 调度：原四个固定榜仍按 `all` 周期刷新；月度榜只刷新当前/最新一个月，不遍历全部已缓存月份。
- 原四来源 `javranking_dmm_weekly`、`javranking_weekly_hot`、`javranking_javlibrary`、`javranking_awarded` 的 ID、周期 `all` 和缓存键不变。

## 实现

- `javranking.py`：
  - `month_period` / `monthly_from_slug` / `monthly_board`：严格月份解析与动态榜单描述。
  - `parse_month_index` / `fetch_month_index`：从目录 Markdown 提取 `dmm-monthly-YYYY-MM.md`，去重排序，拒绝无 Canonical 或无月度链接的页面。
  - `MonthlyCatalog`：内存 + 持久化目录、1 小时 TTL、失败负缓存；`latest` 优先当前月，否则最新月。
  - `parse_table` 识别动态月度 slug，行来源固定为 `javranking_dmm_monthly`。
  - `fetch_items` 支持 `(source, period)`，月度页复用表格解析、封面增强和最低条数校验。
  - `JavRankingProvider.sources` 注册月度来源及其动态周期；`url` 指向 `dmm-monthly-YYYY-MM/`。
  - `JavRankingSync` 可选接收目录；调度刷新四个固定榜加一个当前/最新月。
- `discovery_api.py`：月度目录持久化到数据目录，目录抓取与调度共用同一 `MonthlyCatalog`。

## 验证

```text
python -m pytest tests/test_javranking.py tests/test_discovery_subscriptions.py tests/test_ranking_import.py -q
51 passed, 23 subtests passed in 16.52s

python -m compileall -q javsp_web/javranking.py javsp_web/discovery_api.py tests/test_javranking.py
# 通过
```

新增覆盖：

- 目录识别、去重、非法月份过滤、缺失 Canonical、无月度链接。
- 月度表动态来源、缺位名次、Canonical 不匹配拒绝。
- 月度页 URL、封面增强、最低条数、非法周期。
- 来源注册、默认周期、`source:period` 缓存键、未知/非法周期拒绝。
- 目录持久化、TTL、失败保留旧目录、重启复用。
- 调度只刷当前/最新月；跨年、缺月、新月份出现后的切换。
- 6 线程并发读同一月度榜，目录和榜单各只抓取一次。
- 原四来源、周榜与订阅测试回归通过。

## 未验证

- 月度页真实封面数量与前端月度标签的浏览器截图未做；封面解析复用已有逻辑。
- 真实 cron 到点的长时运行未等待；调度逻辑用注入时钟覆盖。
- 站点后续若改变目录格式或取消 `.md` 链接，目录识别会失败并保留上次成功月份。
