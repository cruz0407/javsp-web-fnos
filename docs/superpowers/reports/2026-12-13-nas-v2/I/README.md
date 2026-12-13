# I 图搜与缩略图 P1

- 基线 `a39484325a7ad2dd65b9e63481904b411d3de157`，分支 `perf/nasv2-I-imagesearch`。
- 提交：测试 `e3421371bab3bacef80b0306e5485c6c9c521d87`，实现 `47e32dfc5fb0c1675035c91e210de8d9343de5f9`，报告即本提交。
- 数据：本目录 `baseline.json`（基线工作树）与 `candidate.json`（候选），含版本、工作树、环境、样本量、单位、原始分布与正确性摘要。
- 环境：Windows 10.0.26300 x64、Python 3.12.10、SQLite 3.49.1、Pillow 12、本地 NTFS 临时目录；同一台机器、同一冻结夹具，基线候选交替 5 组取中位。
- 夹具：303 片 / 1212 图（每片 poster 420x600、fanart 640x360、2 张 extrafanart，目录 blob 2673 B/行）；另设 20 片共用同一张图的别名场景与 1000 片规模点。规模与生产观察的 303 行、summary 740 026 B、payload 1 169 635 B 同量级。

## 改动前量化（303 片）

| 项目 | 实测 |
|---|---|
| `films()` 通过 | 73.6 ms，`SELECT id,summary,payload` ×3 页，逐行 `json.loads` 两次共 606 次，传输 1 620 450 B |
| revision 计算 | 约 6 ms/303 行（`json.dumps`+`sorted`+`sha256`），占 `films()` 通过 8%，占全量建索引不到 0.1% |
| 冷建索引 | 9.27 s，其中 1212 次 `Features.extract` ≈ 9.0 s，目录列举 0.32 s，视频指纹 0.3 s，目录解析 0.07 s |
| 无变化重扫 | 0.639 s，其中目录列举 315 ms；每次扫描 9705 次 `stat`、4848 次 `lstat` |
| 搜索（单命中） | p50 14.3 ms：评分 SQL 约 9.5 ms（全表 1212 行 + 逐行 Python 回调）、上传解码 3–5 ms、候选校验其余 |
| 缩略图 | 首个请求 10.3 ms：`film_by_id` 2.7 ms（每个候选新建 tasks.db 连接）、读图+sha256 1.7 ms、解码+JPEG 5.1 ms、指纹 0.4 ms、目录 0.9 ms |
| 同图并发 8 请求 | 8 次完整解码/编码，墙钟 40 ms |
| 别名场景（20 片同图） | 单次查询 p50 102.6 ms，SQLite 连接 21 次/查询（索引 1 + `film_by_id` 20） |

## 改动

1. `ImageIndex._scan`：`video_bindings` 一次预载（原每片一次查询）。
2. `Film.artwork`：`os.scandir` + DirEntry 缓存状态，一次列举完成视频/图片判定；显式覆盖路径优先命中同目录条目（不再对同一文件重复 `is_symlink`/`is_file`）。语义不变：同目录通用命名、`-poster/-cover/-fanart/-thumb` 命名、extrafanart 子目录、symlink 排除、独占目录判定全部保留。
3. `_validated` 拆为 `_content`（读取并比对索引内容摘要）与 `_mapped`（revision、视频指纹、目录归属）；先证内容再证归属，过期条目不再解析 catalog、不再计算视频指纹。
4. `films_by_ids`：一次连接读取全部候选影片，搜索从每候选一次连接降为每查询一次。
5. 缩略图按 `(image_id, digest, stamp)` 内容寻址单飞：并发同键只生成一次，之后有界复用（64 条 / 16 MiB）。每次请求仍重读并比对内容摘要，源图改写、人工替换、恢复都会换键；陈旧条目照旧 404。

未重新引入 #154 已撤回的跨请求目录映射缓存，图片内容依旧逐请求读盘校验。

## 前后对照（中位 [最小–最大]，5 组交替）

| 指标 | 基线 | 候选 | 变化 |
|---|---|---|---|
| `films()` 通过（303 片） | 73.63 ms [60.0–90.5] | 67.54 ms [52.9–81.1] | −8% |
| 全量建索引（303 片，删库重建） | 9.265 s [8.36–10.29] | 9.298 s [7.77–10.36] | 0（在波动内） |
| 进程内首次扫描（已有索引） | 0.687 s [0.648–0.987] | 0.572 s [0.482–0.615] | −17% |
| 无变化重扫 | 0.639 s [0.584–0.743] | 0.548 s [0.539–0.680] | −14% |
| 其中目录列举 | 315.0 ms | 215.5 ms | −32% |
| 每次扫描 stat / lstat（303 片） | 9705 / 4848 | 5160 / 2424 | −47% / −50% |
| 搜索 p50 / p95（单命中） | 14.26 / 21.11 ms | 14.06 / 20.75 ms | 持平 |
| 别名查询 p50 / p95（20 候选片） | 102.59 / 113.27 ms | 54.54 / 63.34 ms | −47% / −44% |
| 查询 SQLite 连接（别名 15 次查询） | 315 | 30 | 21 → 2 次/查询 |
| 200 张不同缩略图总耗时 | 2.767 s | 2.731 s | 持平（同一生成路径） |
| 同一缩略图重复请求 p50 | 12.27 ms | 6.98 ms | −43% |
| 同图并发 8 请求解码次数 | 8 | 1 | −87.5% |
| 同图并发 8 请求墙钟 | 40 ms | 33 ms | −18% |
| 200 张缩略图后峰值 RSS | 38.09 MB | 38.78 MB | +0.69 MB |
| 缩略图缓存占用 | 0 | 64 条 / 509 916 B（上界 16 MiB） | 有界 |

1000 片规模点（单次，同夹具）：进程内首次扫描 2.68 → 1.93 s，无变化重扫 2.451 → 2.101 s，目录列举 1212 → 819 ms，stat 32 019 → 17 019；单命中查询 p50 22.23 → 21.69 ms。

## 正确性

- 索引决策逐字段一致：删库重建后 1212 行 `images`（id/film_id/kind/path/video/video_hash/revision/stamp/digest/ratio/gradient/colors）与 `video_bindings` 的 sha256 在基线与候选完全相同（`e7637ab0…` / `b937afa1…`）。
- 搜索 topK 顺序、分数、kind、image_url 在 5 组 × 3 条查询（原图、缩放重压缩、无关键图）上逐项一致；别名场景 12 条结果 5 组全部一致。
- 缩略图字节 sha256 一致；源图改写后返回 404；恢复内容并重扫后字节与原来相同。
- 小图哈希未被改动：`Features.extract` 与索引行 `digest/ratio/gradient/colors` 全部保持原值（见上面的行 sha256 对比）。
- 测试：`tests/test_image_search.py` 13 项全绿，其中新增并发共享生成、内容变化复用/失效、缓存上界 3 项；`tests/test_task_store.py`、`tests/test_library_catalog.py` 一并通过（117 passed）。

## 未采用

- SQLite `json_extract` 投影（`title`/`dvdid`/`summary.title`/`progress.output` 各一次 C 解析，只传 payload）：303 行 181 ms，现有实现 131 ms。同一 summary blob 被解析 4 次，C 解析省下的传输不抵重复解析，撤回。
- `SELECT id,payload,json_extract(summary,'$.progress.output')` 单次投影（扫描不再解析 summary）：98–129 ms vs 113–131 ms，差异在噪声内，且要用 payload 补 title/code 会改变 legacy 行的语义，撤回。
- 单次取行 + Python 评分循环替代 `similarity()` SQL 回调（1000 片）：9.5 ms vs 10–11.7 ms，持平且多一次结果组装，撤回。

## 未测

- 真实 NAS/SMB 挂载的 stat 延迟与 `d_type` 行为（Linux ext4 下 scandir 可免 stat，理论上收益更大，未实测）；生产 303 行真库。
- 10k 片冷建索引（只到 1000 片规模点）。
- 浏览器端图搜页与缩略图瀑布（归 E）；Sakura 变体、离线授权路径未变，未重测。

## 风险

- 缩略图缓存为进程内存，上界 64 条 / 16 MiB；键含内容摘要且每次请求都重证内容，不会返回旧源图。多 worker 时每进程各一份。
- 缩略图仍每请求重读源图并算 sha256（保留 #154 的内容校验语义），因此重复请求只省解码与编码，不省读盘。
- Windows 下候选影片批量查询已合并为一次连接，但缩略图仍每请求一次 tasks.db 连接；Linux 连接成本更低。
- 删除的 `artwork_for`/`_artwork_cache` 是全仓无引用的死代码（#154 回滚残留），与本次优化无关。

## 回退

- 单路回退：`git revert 47e32dfc5fb0c1675035c91e210de8d9343de5f9`（已推送的只追加，不改写历史）；基线 `a39484325a7ad2dd65b9e63481904b411d3de157`。
- 测试基线：`python -m pytest -q` 下 `tests/` 全绿（1376 passed）；仅 vendor/JavSP 联网插件用例失败（airav/javbus/javdb HTTP 521 等，30–36 条随网络波动），与本次改动无关。