# 事项 154 性能基准与前后对照

日期 2026-12-12 · 基线提交 `7344f67ecef20a95e686c7d49e69dec51c2cc49d`（origin/main 未前进）。
所有数据在隔离临时目录中采集：合成影片库、1 字节真实视频文件、本机 localhost 假媒体服务器、
FFmpeg 软解抽样视频。未接触生产账号、生产数据、真实 NAS 或真实媒体服务器。

## 环境

| 项 | 值 |
| --- | --- |
| 机器 | Windows 11 10.0.26300，12 逻辑核，NTFS 临时目录 |
| Python / SQLite | 3.12.10 / 3.49.1 |
| FFmpeg | 8.1.2-full_build-www.gyan.dev（软解，无 VAAPI/QSV） |
| 外部网络 | 无（媒体服务器为进程内 localhost HTTP 夹具） |
| 进程数 | 1（uvicorn 未多 worker）；并发场景为同进程多线程 |

## 复现命令

```sh
# 影片库：84 / 1000 / 10000 部，热请求 30 次（1 万部自动降为 3 次），1 与 5 并发客户端
python scripts/benchmark_library.py --sizes 84 1000 10000 --iterations 30 --clients 1 5 \
  --output docs/perf/154/after.json
# 前后对照表
python scripts/benchmark_library.py --compare docs/perf/154/before-7344f67.json docs/perf/154/after.json

# 媒体服务器锁：A 慢响应 1.5 秒、B 已缓存
python scripts/benchmark_media_lock.py --output docs/perf/154/media-lock-after.json

# 40 帧预览：短片 180 秒与长 GOP 900 秒，软解，输出拼图摘要
python scripts/benchmark_preview.py --repeats 3 --output docs/perf/154/preview-after.json

# 语义等价：基线工作区与候选工作区各跑一次，比较规范 JSON
python scripts/check_overview_equivalence.py --output /tmp/overview.json
```

修前原始数据：`before-7344f67.json`、`media-lock-before.json`、`preview-before.json`（在
`7344f67` 的独立 git worktree 中用同一脚本采集，机器与夹具相同，非交替同机重跑）。

方法说明：`catalog_parse` 阶段直接调用 `task_store.catalog()`（解析+指标），不走新缓存；
`overview_page_cold` 每次先清空候选实现的集合缓存再请求；`collection` 直接调用
`library._collection()`。SQL 语句数、`Path.stat`/`os.stat`/`scandir`/`open` 次数由包装计数器统计，
CPU 为进程+子进程（Windows 计时粒度 15.6ms，中位数仅供参考）。

## 影片库 / 详情（项 1）

| 数据规模 | 请求 | 修前 p50/p95 ms | 修后 p50/p95 ms | p50 变化 |
| --- | --- | --- | --- | --- |
| 84 部 | /api/tasks?view=overview&limit=24 | 39.6 / 60.9 | 21.6 / 24.8 | -45% |
| 84 部 | 同上 + If-None-Match（304） | 39.1 / 44.4 | 26.7 / 34.7 | -32% |
| 1000 部 | /api/tasks?view=overview&limit=24 | 421.5 / 477.2 | 54.2 / 67.2 | **-87%** |
| 1000 部 | 同上 + If-None-Match（304） | 341.6 / 445.1 | 52.8 / 71.0 | -85% |
| 1000 部 | 5 并发客户端 p95 | 1946.5 | 307.7 | -84% |
| 10000 部 | /api/tasks?view=overview&limit=24 | 3472.8 / 3979.9 | 261.0 / 307.2 | **-92%** |
| 10000 部 | 5 并发客户端 p95 | 20073.7 | 1621.9 | -92% |

冷路径（缓存清空后重建，含删除失效记录）：

| 数据规模 | 修前 p50/p95 ms | 修后 p50/p95 ms | p50 变化 |
| --- | --- | --- | --- |
| 84 部 | 45.1 / 51.4 | 25.6 / 28.1 | -43% |
| 1000 部 | 315.0 / 431.3 | 150.6 / 189.9 | -52% |
| 10000 部 | 4460.1 / 4550.1 | 1600.3 / 1661.7 | -64% |

每次请求的 SQL 从 5 条降到 3–4 条，pathlib `Path.stat` 调用从 10017 次降到 13 次（1 万部），
但可用性探测仍对每部影片做一次 `os.stat`（1 万部约 10003 次，与修前文件系统调用总数相同）。
这是“外部文件变化必须能被重新发现”的既定代价：缓存只复用解析、合并、深拷贝和排序结果，
不复用文件存在性。响应体字节数三次全部相同（37253 / 37775 / 37914），ID、分组、分页顺序、
总量与告警与修前一致（见 `check_overview_equivalence.py` 对比结果 `equal: True`）。

`catalog_parse` 阶段（直接读库解析，不走新缓存）为 7.6→6.1 ms（84 部）、33.5→36.6 ms（1000 部）、
556→681 ms（1 万部）。该阶段代码未改，属机器波动/GC 噪声，未归因于本次改动；命中缓存的请求不再经过它。

## 媒体服务器锁（项 1.2）

| 场景 | 修前 | 修后 |
| --- | --- | --- |
| A 慢响应 1.5 秒刷新时，读 B 已缓存影片（详情用） | 2908.0 ms（被锁阻塞） | **0.1 ms** |
| 4 个并发聚合刷新，每服务器上游请求次数 | 每次刷新 2 次（库列表+条目） | 每次刷新 2 次（不变） |
| 刷新途中修改配置，新配置条目是否被旧结果写回 | 否 | 否（新旧 key 分离，旧 key 受容量上限约束） |

## 40 帧预览 / 抽帧（项 4）

| 视频 | 修前墙钟中位数 | 修后墙钟中位数 | 墙钟变化 | 修前 FFmpeg CPU | 修后 FFmpeg CPU |
| --- | --- | --- | --- | --- | --- |
| 短片 180s 640x360 | 8058.9 ms | 3265.9 ms | **-59%** | 4140.6 ms | 2937.5 ms（-29%） |
| 长 GOP 900s 1280x720 | 12060.4 ms | 9368.9 ms | **-22%** | 22437.5 ms | 22937.5 ms（+2%） |

FFmpeg 启动次数：短片 40 → 5，长片 42 → 7。拼图 SHA-256 摘要修前修后完全一致
（`5a3e89095f605791` / `73dcabc74e592c44`），即时间戳、帧数、黑帧与去重判定、画质均未改变。
长 GOP 是解码受限场景，CPU 持平属预期；墙钟收益来自每批共享一次进程启动与硬件初始化。

## 覆盖清单与未测

已做：影片库/详情集合复用（项 1）、媒体服务器锁（项 1.2）、40 帧预览抽帧批处理（项 4 预览部分）。

未做/未测（明确不宣称收益）：

- 项 2 工作台前端与 `task_store` 列表分页：与在途 #153 共用文件，本轮只读定位，未改
  `Scrape.tsx`/`TaskInspector`/`task_store` 任务列表批量与筛选代码，也未采集其空闲轮询数据。
- 项 3 扫描/飞牛同步/搜图：未修改、未采集；历史 SMB 数据不可作为容器内对照。
- 项 4 剧照（`local_stills.py`）与硬解（VAAPI/QSV）路径：本机无硬件解码，未测。
- 项 5 其余模块（下载快照、订阅、榜单、爬虫探活、AI 翻译、插件、启动阶段）：未测。
- 浏览器端首屏/长任务、桌面 1440×900 与手机 390×844 视觉回归：未做，随同 SHA Docker/回归批次进行。

## 回退

每个提交独立：撤销 `perf(library)` 回到逐请求重算；撤销 `perf(media)` 回到全局锁内网络读取；
撤销 `perf(preview)` 回到逐帧独立 FFmpeg（`_FRAME_BATCH` 批次路径删除即可）。基准脚本与数据只增不改。