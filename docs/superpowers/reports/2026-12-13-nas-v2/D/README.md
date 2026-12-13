# 路线 D：任务存储与工作台批量 P1

分支 `perf/nasv2-D-taskstore`，基线 `a39484325a7ad2dd65b9e63481904b411d3de157`。

> 计划文件 `docs/superpowers/plans/2026-12-13-javsp-nas-v2.md` 在本工作区、本地分支和 `origin` 均不存在；
> 本报告按任务单正文与仓库现有 `2026-12-13-javsp-integration.md` 的约束执行，未臆造额外的 §2/§3D/§4 要求。

## 结论

`selection()` 和 `active_records()` 的耗时与锁占用都来自同一原因：每次读取都重新解析多 KB 的
`summary`/`payload`，且 `active_records` 在持有 `tasks._lock` 时完成整个表扫描。

- 新增覆盖索引 `tasks_selection`：`selection` 的 5 个标量全部来自索引，10k 行不再读取 11.6 MB summary。
- 新增部分索引 `tasks_active_flags`：只索引补图/搜封面任务，活跃读取不再扫描全部 payload。
- `active_records()` 改为“锁内快照 → 锁外按 id 批读 payload 投影 → 再补齐期间进入的保留任务”，
  投影只取调用方实际读取的 6 个字段。
- `delete_selected()` 预检改读 `summary` 投影（写入时与 payload 同步），删除语句仍在 payload
  上重校验状态、补图标志和 `task_type=media`；写边界不放宽。

## 测量方法

`tests/perf_task_store.py` 在独立临时数据目录写入真实形状的 summary/payload，分别播种
9 / 1,000 / 10,000 行，取 5 次中位数；baseline 与 candidate 在同一机器交替运行 3 轮，下表取
3 轮中位数。`baseline.json`、`candidate.json` 为最后一轮的原始输出（本文件数值以 3 轮中位数为准）。

```bash
python tests/perf_task_store.py --out docs/superpowers/reports/2026-12-13-nas-v2/D/baseline.json
python tests/perf_task_store.py --out docs/superpowers/reports/2026-12-13-nas-v2/D/candidate.json
```

## 前后对比

| 项目 | 基线 | 候选 | 变化 |
|---|---|---|---|
| `selection` 9 行 | 2.32 ms | 2.19 ms | 持平 |
| `selection` 1k 行 | 14.32 ms | 3.41 ms | 4.2× |
| `selection` 10k 行 | 144.25 ms | 18.64 ms | 7.7× |
| `active_records` 9 行 | 2.63 ms | 2.28 ms | 持平 |
| `active_records` 1k 行 | 12.48 ms | 2.32 ms | 5.4× |
| `active_records` 10k 行 | 96.46 ms | 2.57 ms | 37.6× |
| `active_records` 读库期间持锁 | 整个读库期间（探针 2 s 超时） | 0.002 ms | 不再持锁 |
| `delete_selected` 61 行 | 15.73 ms | 15.59 ms | 持平 |
| `upsert_many` 61 行 | 49.95 ms | 49.44 ms | 持平 |
| `upsert_many` 1k 行 | 535.97 ms | 510.67 ms | 持平（noise 内） |
| 10k 行数据库大小 | 42.48 MB | 43.15 MB | +1.6% |

索引写入成本：裸 `INSERT` 1,000 行（不走 `summary_for_storage`）由 70.9 ms 升至 77.1 ms（+8.8%）；
真实 `upsert_many` 由 summary 构造主导，1k 行测量落在噪声内。10k 行库首次打开时建索引约 80 ms（一次性）。

## SQL 与解码次数

基线 `selection`（10k）：

```text
SCAN tasks USING INDEX tasks_created
```

每行 3 次 `json_extract(summary, …)`，10k 行读取 11,610,000 B summary；无 Python 解码。

候选 `selection`（10k）：

```text
SCAN tasks USING COVERING INDEX tasks_selection
```

summary 解析次数 0；同样的 5 个输出列。带 `status` 过滤时仍走 `tasks_status`
（`SEARCH … USING INDEX tasks_status`），只对命中的行回表读 summary。

基线 `active_records`：单条 OR 查询 `SCAN tasks`，WHERE 中的 payload 标志迫使扫描全部行，
锁在整个查询与解码期间持有；10k 行读 14,220,000 B payload。

候选 `active_records`：

```text
COMPOUND QUERY
  SEARCH tasks USING COVERING INDEX tasks_status (status=?)
  UNION USING TEMP B-TREE
  SCAN tasks USING INDEX tasks_active_flags
SEARCH tasks USING INDEX sqlite_autoindex_tasks_1 (id=?)
```

活跃 id 由两个索引得到，再按 id 分块（500）读取 payload 投影；10k 行时为 2 次索引查找加 9 行投影，
不再解码整行。`active_records` 的锁只在两次保留任务快照时持有；需要原子性的调用方
（`submit_scan`、`create_tasks`、`retry_batch`）本来就在 `tasks._queue_condition` 内调用。

`delete_selected` 61 行：基线读取并解码 61 个完整 payload（86,742 B）；候选读取 61 个 summary
标志投影（每行 3 个标量），删除语句仍在 payload 上做最终校验。

## 批量正确性

新增 `tests/test_task_store_batch.py`：

- 跨页 39 选减 1：38 条清除、末条保留、`page(offset=24)` 钳制到末页；
- 61 条分两批（50 + 11）清除，重复 id 去重，重复清除返回“不存在”；
- summary 与 payload 不一致时，删除边界仍拒绝补图中的记录和 `task_type=media` 的记录；
- 10k 级归档中 `active_records` 只返回运行中、补图中、退出中的任务，并保留
  `input_files`/`file_organizer.organized_files`/`gap_plan`/`preset_id`；
- 读库期间其他线程可取得 `tasks._lock`（基线红测，候选通过）；
- 同一失败任务重复提交重试只创建一个扫描；
- `catalog_metrics` 缓存按数据库路径隔离。

已跑：

```bash
python -m pytest -q tests/test_task_store_batch.py tests/test_batch_selection.py tests/test_task_store.py \
  tests/test_task_scans.py tests/test_daily_workflow.py tests/test_incremental.py tests/test_smart_gap.py \
  tests/test_completed_cleanup.py tests/test_fnos_incremental.py
# 223 passed, 6 subtests passed

python -m pytest -q tests/test_core_recovery.py tests/test_placeholder_artwork.py \
  tests/test_sakura_artwork.py tests/test_copy_task_images.py
# 39 passed, 27 subtests passed
```

## 迁移与回退

- 无数据迁移、无新列。仅新增两个索引，`CREATE INDEX IF NOT EXISTS` 于首次连接执行。
- 回退：`DROP INDEX IF EXISTS tasks_selection; DROP INDEX IF EXISTS tasks_active_flags;`
  或回退实现提交；旧读取路径不依赖索引，可随时删除。
- 实现提交 `73674db1bb5f1ee84ba3d4261bb9fdb80efca54e`；
  测试提交 `0c134fc26e858e04679a92a860364b8c91e5e6eb`；
  回退到 `a39484325a7ad2dd65b9e63481904b411d3de157`。

## 未测

- 100k 行以上、真实 SMB/NAS 挂载与多进程 WAL 争用（本机 SQLite 3.49.1、本地临时目录）。
- 浏览器端跨页勾选与分批请求（属 UI 路线；服务端 50 条上限未改）。
- 图片补图/搜封面并发途中的真实进程切换；测试用保留 id 与数据库状态模拟。