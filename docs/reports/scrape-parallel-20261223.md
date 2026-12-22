# 单影片刮削阶段并行优化：先测量、再做有界并发（2026-12-23）

- 工作区：`javsp-web-fnos` 独立工作区 `cruz0407/bakekujira`（基线 `main@725d5cc5`，无冲突纳入 243 `ac4aee43`、244 `867ba849`）。
- 范围：本地/合成夹具 + 本地提交；**未**访问 NAS、真实媒体、真实元数据源或凭据，**未**推送/合并/部署。
- 改动层：Python sidecar（`vendor/JavSP/javsp/`）；Go 侧仅新增测量用例（`go/internal/tasks/scrape_parallel_timeline_test.go`），**未改 Go 生产代码**，243 硬解与 244 调度/即时入库语义原样保留。

## 1. 先核对层：半 Go 入口到底谁在做什么

| 步骤 | 执行层 | 现状（测量前） |
|---|---|---|
| 批次/影片排队、`task_concurrency` 批槽位、全局 worker（`JAVSP_WEB_TASK_WORKERS` 默认 4） | Go `internal/tasks` Manager | 已并行/有界；预设默认 `task_concurrency=1` → 同一批 5 部影片逐部执行 |
| 单影片抓取子进程 | Go Manager 启动 `python -m javsp -c cfg`（每片一个子任务） | 子进程内完成元数据/图片/NFO/整理 |
| 配对本地预览（ffmpeg 抽帧） | Go `internal/artwork` handler（`task_type=preview`，`parallel_preview_of`） | 244：仅在该片主任务进入执行后才可被取出；不占批槽位；`GenerateTaskPreview` 共享 `previewSlots`（NumCPU clamp 1..4）；243：8 帧/块 + 命名 VAAPI 设备 |
| 多来源元数据抓取 | Python `parallel_crawler` | **已是线程并行**（每源一线程、统一 round deadline、失败/超时/熔断/跳过、按配置优先级合并） |
| 汇总合并 `info_summary` | Python | 串行（必须保持来源优先级/字段覆盖规则）→ **不改** |
| 文案抓取/翻译 | Python（`copywriting`/`translate`，默认 copywriting 关） | 串行依赖（translate 改 `title` → 影响目录名） |
| 字幕同步 | Python | 已有 `ThreadPoolExecutor(1)`，与翻译/图片阶段重叠 |
| 封面下载 / 海报裁剪 / 剧照下载 + 去重特征 | Python `RunNormalMode` → `MovieTransaction` | **串行**：封面→海报→剧照逐个下载（且 `scrap_interval` 默认 1.5s 串行 sleep）← 单影片关键路径最大项 |
| NFO 写入、文件整理、事务提交 | Python `write_nfo` + `MovieTransaction` | 串行、原子事务（**不改**） |
| 失败任务即时入库/同步触发 | Go `OnFinish` → `FnosScheduler.QueueAutoSync`（合并后 30s 自动同步，互斥串行）+ `QueueScrapePreview` + `persistTask` | 244 已保证单项完成即落库可见；预览不阻塞入库（**不改**） |

结论：多来源抓取并行已存在于 Python `parallel_crawler`；Go 调度在 243/244 后已无单影片关键路径瓶颈；真正可收回的时间在 Python 单影片图片阶段（封面/海报/剧照串行）。因此实现集中在 Python sidecar，Go 只加测量用例。

## 2. 测量夹具（确定性、无网络）

- Python：`tests/bench_scrape_pipeline_parallel.py` — 用与现有测试相同的 AST 切片方式执行真实 `RunNormalMode`，注入固定延迟：多源爬虫（6 源并行线程）、汇总、字幕、翻译、封面下载、海报处理、剧照下载（含 `scrap_interval`）、NFO；记录每阶段 start/end、每片完成时间、整批时间与各资源并发峰值；支持 `--films/--stills/--still-interval/...` 与 JSON 输出。
- Go：`go/internal/tasks/scrape_parallel_timeline_test.go` — 5 片同批（`task_concurrency=1`、4 workers），每片 scrape 子进程 helper（1.3s）+ 配对预览 handler（0.7s），记录 scrape/preview/landing 时间与并发峰值。
- 运行：`python tests/bench_scrape_pipeline_parallel.py --label ... [--json out.json]`；`cd go && go test -run TestScrapeBatchParallelTimeline -v ./internal/tasks/`。

### 2.1 缩放夹具（5 片；crawl 0.30、translate 0.20、cover 0.15、poster 0.10、still×6 0.08、interval 0.05、nfo 0.02）

| 指标 | 基线 | 候选 | 变化 |
|---|---|---|---|
| 整批 5 片 | 8.556 s | 4.926 s | **−42.4%** |
| 单片（SYN-001..005） | 1.758 / 1.696 / 1.700 / 1.699 / 1.698 s | 1.023 / 0.974 / 0.960 / 0.984 / 0.978 s | −42% ~ −45% |
| 图片下载并发峰值 | 1（封面与剧照全串行） | 3（1 封面 + 2 剧照下载） | 有界 |
| 爬虫源并发峰值 | 6（已有并行） | 6 | 不变 |
| 网络阶段峰值（translate+字幕） | 2 | 2 | 不变 |

### 2.2 生产权重夹具（3 片；crawl 1.5、translate 0.8、cover 1.2、poster 0.15、still×6 下载 0.4、interval 1.5（默认）、nfo 0.05）

| 指标 | 基线 | 候选 | 变化 |
|---|---|---|---|
| 整批 3 片 | 45.914 s | 31.161 s | **−32.1%** |
| 单片 | 15.35 / 15.29 / 15.27 s | 10.42 / 10.36 / 10.38 s | −32% |
| 图片下载并发峰值 | 1 | 2 | 有界（封面 1 + 剧照 2；`scrap_interval` 节流下多数时刻 2） |

说明：候选仍严格保持 `scrap_interval` 作为**请求起始最小间隔**（请求速率上限不变），收益来自 (a) 剧照下载互相重叠（最多 `JAVSP_STILL_DOWNLOAD_WORKERS`，默认 2、上限 4）、(b) 封面下载+海报裁剪与剧照相册完全重叠、(c) 去掉最后一个剧照后的尾部空 sleep。

### 2.3 Go 侧时间线（5 片，每片 scrape 1.312s + 配对预览 0.7s，`task_concurrency=1`，workers=4）

| 指标 | 数值 |
|---|---|
| 整批 5 片 | 6.562 s（≈ 5 × 单次 scrape，预览不追加时间） |
| 单片 scrape / 预览 | 1.312 s / 0.700 s；预览与自身 scrape 重叠 ≈1.31 s |
| 并发峰值 | scrape=1、配对预览=1、任务合计=2 |
| 排队影片预热预览 | 0（第 N 片预览起始 ≥ 第 N−1 片 scrape 结束） |
| 单项完成 → landing 回调 / 下一片启动 | 同片结束立即触发；片间间隔 ≈0 ms |

## 3. 实施的并行点（2 个，独立回退，均可配置上限）

1. **剧照下载有界并发 + 去重/发布保持候选顺序**（`vendor/JavSP/javsp/__main__.py` `fetch_stills`）
   - 下载池：`JAVSP_STILL_DOWNLOAD_WORKERS`（默认 2，clamp 1..4）且不超过 `os.cpu_count()`；低资源自动降为 1（`/proc/meminfo` `MemAvailable<384MiB` 或 cgroup memory limit `<1GiB`）。`=1` 即退回原来串行请求顺序。
   - 每个 worker：按配置 `scrap_interval` 用全局 pacer 预约起始时刻 → `download(url, stage/…png, transaction=None, accept=always)`（真实 `validate_image`/占位图校验/响应校验仍生效，目标后缀 `.png` 保证图片校验路径）→ `still_signature()` 计算 sha256+32px 缩略图（CPU 特征处理在池内并发，受同一上限约束）。
   - 事务内**按候选 index 顺序**统一做去重判定（`StillDuplicates.add`，与串行循环完全相同的顺序）→ `image_partial` + 原子发布 `publish_image` → 仅成功/失败按 index 确定性记录 `history`/`preview_pics` 与进度事件。
   - 后退组补洞 `fill_missing` 仍串行遍历来源组（`FILL_ADOPT/FILL_NEXT` 逻辑不变）；已有文件跳过、同内容去重、失败保留索引位、`history` 语义、字节内容（无重编码）与串行版本一致。
2. **封面下载 + 海报裁剪与剧照相册重叠**（`RunNormalMode` 图片阶段）
   - 在 `MovieTransaction.stage_assets()` 后先提交 `fetch_stills` 到单线程 pipeline，主线程继续原有封面/manual 分支；两者只操作互不重叠的字段与文件名（`fanart/poster` vs `extrafanart/N.png`），随后 join 再 `publish_image_sources`/`write_nfo`/`organize`。
   - 仅当前执行影片进入该块后才会启动（244 保证排队影片不进图片阶段）。
   - 失败语义：封面/海报失败与原来一致（只记失败事件继续）；NFO/整理异常时事务整批回滚已发布剧照并清理 stage（有单测）。
   - 支撑改动：`OrganizationTransaction` 加 `RLock`（`_journal`/`image_partial`/`publish_image`/`commit`/`_rollback`，只串行化短本地发布与 journal，不串行网络）；`StillDuplicates` 特征签名在锁外计算、判定在锁内；`SakuraArtwork` 惰性 matched 页加锁；`tqdm` 进度条用 `ThreadSafeBar`；`_still_signature` 抽出 `still_signature()` 供两阶段共享缓存。

### 3.1 明确不并行的项（保留原语义）

- `info_summary` 字段优先级合并（串行、按来源优先级，不改字段覆盖规则）。
- `write_nfo` 与最终 `MovieTransaction` 提交/文件整理（串行、原子事务、同一目录锁）。
- 影片库记录写入（Go `tasks.db` 单项落库 + `library_revision_v1`）、Fnos 飞行同步（`tryStartFnosRun` 互斥、30s 合并自动同步）、数据库事务：全部保持串行/既有锁。
- 同一文件写入：每个剧照目标路径唯一、下载先入事务 stage 再原子 replace；同路径/同内容去重；不重复 FFmpeg/浏览器/下载。
- 多来源抓取已并行（`parallel_crawler`），本次不再叠加并发（避免突破每源限流/超时/熔断语义）。
- 字幕同步保持既有 `ThreadPoolExecutor(1)`。

## 4. 测试与验证

- 新增/更新测试：
  - `tests/test_scrape_parallel.py`（8 例）：下载池上限/重叠、`=1` 串行、`scrap_interval` 起始间隔、乱序完成时去重仍按候选 index 顺序、封面/海报与剧照重叠、已有剧照跳过 + 单张失败不阻塞 NFO、海报失败仍保剧照与 NFO、事务失败整批回滚且无 `.part`/stage 残留、发布字节与下载字节一致。
  - `tests/test_core_pipeline.py`、`tests/test_cover_progress.py`：把原先“严格串行顺序”的断言改成新并发契约（并发后“已完成即已原子发布且 lock 覆盖”、发布字节可读、预览/失败/去重/补洞结果仍精确断言，主组下载顺序改为集合比较）。
  - `go/internal/tasks/scrape_parallel_timeline_test.go`：上述 Go 时间线 + 断言。
  - `tests/bench_scrape_pipeline_parallel.py`：可重复基线/候选测量夹具。
- 结果：
  - `go vet ./...` 通过；`go test -count=1 ./...` 全部通过（含 243/244 既有用例与新增时间线用例）。
  - Python：相关 12 文件 + 扩展集共 **264 passed / 70 subtests**；覆盖 `tests/test_core_pipeline.py`、`test_cover_progress.py`、`test_scrape_parallel.py`、`test_core_organization.py`、`test_core_recovery.py`、`test_local_stills.py`、`test_sakura_artwork.py`、`test_multipart.py`、`test_vendor_loading.py` 等。
  - 前端：`npm run typecheck` 通过、`npm test` 219 passed、`npm run build` 通过（本改动未改前端；244 前端用例含在 `npm test` 内）。
  - 已知环境抖动（**基线同样存在**）：Windows 上 `test_multipart.py::…test_existing_extrafanart_reaches_organization` 的 journal `os.replace` 偶发 `WinError 5`；40 次循环基线 2 次失败、候选 1 次失败，与本次改动无关。全量 `pytest tests` 在本机 9 分钟预算内未跑完（已跑到 76%，含若干与本次无关的环境类 F），受影响模块用上述定向集合覆盖。

## 5. 未验证项

- 真实网络来源/限流/超时/取消行为（仅有本地 stub；未向任何真实站点发请求）。
- 生产 Linux/VAAPI 硬件解码与 243 分块（本次未改 `artwork`/`ffmpeg.go`，沿用 243 证据）。
- 低内存自动降并发分支（`/proc/meminfo` / cgroup）在 Windows 主机无法触发，仅验证了环境变量上限与 `=1` 退化；Linux 上需一次运行观察日志确认。
- 浏览器 E2E（未改前端与本改动无 UI 新语义；任务列表/即时入库沿用 244 既有证据）。

## 6. 保留 / 回退策略

- 全部改动为本地提交（分支 `cruz0407/bakekujira`，不推 main、不部署）。
- 运行期降级：`JAVSP_STILL_DOWNLOAD_WORKERS=1` 立即回到串行剧照下载（保留与封面/海报的重叠）；`=0/非法` 回落默认 2。
- 代码回退：单提交可用 `git revert <candidate sha>` 整体回退；若要保留封面/剧照重叠而只回退并行剧照，回退 `fetch_stills` 的 staged/pool 部分并保留 `ThreadSafeBar`/事务锁；若要保留并行剧照而只回退重叠，把 `stills_pool.submit(...)` 改回在封面分支后同步调用 `fetch_stills` 即可（两处独立）。
- 回退后语义即等价于 244+243 基线（同一批测量夹具基线数值可复现）。
