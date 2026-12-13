# J 预览与跨模块重复工作（NAS v2）

基线 `a39484325a7ad2dd65b9e63481904b411d3de157`，候选 `ce9a5a70de`（实现）、`861a1474bc`（测试与基准），分支 `perf/nasv2-J-preview`。
范围：`javsp_web/local_preview.py`、`local_stills.py`、`ffmpeg_hwaccel.py`、`artwork_repair.py`（仅审查）。未改 `server.py`、CI、Dockerfile、全局样式、总报告，未在生产环境转码。

## 1 结论

| 项目 | 基线 | 候选 | 判定 |
|---|---|---|---|
| 预览 + 补剧照同一文件同一次请求的 FFprobe 进程 | 2 | 1 | 省 1 次/影片（-50%），子进程 CPU 与出图字节不变 |
| 8 个并发 `ffmpeg_hwaccel.status()` 的能力/后端探测 | cuda 探测 8 次、`-hwaccels` 1 次 | 各 1 次 | 每次探测单飞 |
| 两部影片并发生成剧照（各 8 张，不同目录） | 墙钟 3.64 s（3.64/3.64/3.82，进程级串行） | 2.30 s（2.23/2.30/2.36） | -37%，两组区间不重叠 |
| 其余场景进程数（40 帧、黑帧、长 GOP、短片、损坏、同名不同文件、队列去重） | 见 §4 | 完全相同 | 无重复调用，也无新增调用 |
| 逐帧 SHA256、拼图字节、剧照字节 | — | 与基线逐项一致 | 输出未变 |

没有证据支持“硬解提速”：本文所有数字都取自同一台装有可用 `d3d11va` 的 Windows 开发机，基线候选同一配置，结论只涉及进程次数、CPU 与墙钟，不涉及解码器快慢。

## 2 环境与样本

- 版本：Python 3.12.10，FFmpeg `8.1.2-full_build-www.gyan.dev`，12 逻辑核，Windows 10.0.26300。
- 硬件解码：`auto`，`ffmpeg -hwaccels` 与 `-init_hw_device d3d11va` 探测通过，`effective=d3d11va`。无独立 Linux/VAAPI 机器，未测 vaapi/qsv/cuda。
- 基线与候选隔离：基线用 `git worktree add --detach <tmp> a394843`（同一提交的独立工作树），候选为本工作区；两边跑同一份 `tests/perf_j_preview.py`、同一个合成夹具目录（`--fixtures` 指向同一绝对路径，保证 `rng` 种子与帧时间点一致）。
- 夹具（`tests/.perf-j-fixtures`，已被 `.gitignore` 忽略，不入库）：`testsrc2` 120 s/640x360 长片、30 s 黑场 + 30 s 运动片、120 s 长 GOP（`-g 288 -sc_threshold 0 -bf 0`）、12 s 短片、2 MiB 随机字节的伪 mp4、90 s/60 s 的 FC2 片、两个不同目录下同名 `ABC-123.mp4`。
- 样本量：每场景 3 次，基线与候选交替（B,C,B,C,B,C）各 3 轮合并；表中为 3 次的 min/median/max 摘要，JSON 里保留每一轮原始值（`runs`），不挑最快结果。
- 单位：次数为进程启动次数；墙钟 s；CPU s（子进程 CPU 由 10 ms 采样 `psutil` 子进程 `cpu_times()` 累加，本进程为 `time.process_time()`）；RSS MB（本进程为 `peak_wset`，子进程为采样峰值）。采样手段对 100 ms 级进程有约 10 ms 量级误差。

## 3 先测量：额外 FFprobe / FFmpeg / 硬件初始化（基线）

| 场景 | 触发 | FFprobe | FFmpeg 进程 | 其中硬件初始化 | 墙钟 s | 子进程 CPU s |
|---|---|---|---|---|---|---|
| 40 帧长片 120 s | 冷缓存一次生成 | 1 | 7（5 批次 + 2 单帧重试） | 1 | 7.75 | 5.72 |
| 黑帧前段 30 s + 运动 30 s | 27 段，14 段入图 | 1 | 46（4 批次 + 42 单帧重试；13 段用满 4 次尝试） | 1 | 22.97 | 14.55 |
| 长 GOP 120 s | `-ss` 输入定位 | 1 | 7（5 批次 + 2 重试） | 1 | 7.82 | 5.55 |
| 短片 12 s | 4 段 | 1 | 3（1 批次 + 2 重试） | 1 | 1.19 | 0.94 |
| 损坏输入 | `ffprobe` 返回非 0 | 1 | 0 | 0 | 0.16 | 0.11 |
| 预览 + 补剧照同文件 | 同一 `size+mtime` 并发 | **2** | 8 | 1 | 8.91 | 6.55 |
| 两片并发剧照 | 不同目录 | 2 | 4 | 1 | 3.64 | 2.08 |
| 同 gallery 3 并发 | 同目录、同 8 张 | 1 | 3 | 1 | 1.78 | 1.16 |
| 同任务 3 次 `queue` | 在途作业合并 | 1 | 4 | 1 | 3.39 | 1.92 |
| 不同文件同名 `ABC-123.mp4` | 两个目录 | 2 | 6 | 1 | 5.32 | 3.88 |

重试与黑帧是内容驱动：每段最多 4 次尝试（`FRAME_ATTEMPTS`），全黑/重复段用完 4 次即跳过，这部分没有可复用的“同输入同参数”作业，未改。长 GOP 与普通 GOP 进程数相同（7），说明 `-ss` 前置定位没有随 GOP 放大子进程数。

## 4 缺陷与修复

1. **同一文件同一版本被预处理两次**（`local_preview.video_metadata` 与 `local_stills._probe` 各起一次 ffprobe）。红测：`test_preview_and_stills_share_one_probe_sequentially`、`..._when_started_together`、`test_unchanged_file_is_probed_once_across_both_modules`（基线 2 次，断言 1 次）。
   修复：`ffmpeg_hwaccel.probe_text()` 以 `(ffprobe 路径, 路径, size, mtime_ns)` 为键复用成功结果，并让并发调用等待在途进程；失败不缓存；等锁超时按调用方自己的超时独占探测，不会无限阻塞。
2. **能力/状态探测惊群**（`_cached_probe` 在锁外计算，8 个并发 `status()` 各起一次 `-hwaccels`/后端探测）。红测：`test_concurrent_status_spawns_each_probe_once`（基线 cuda 探测 8 次，断言 1 次）。
   修复：按缓存键单飞（`_probe_slots`），命中判定与写入改在独立 `_probe_guard` 下，避免与 `_cache_lock` 形成锁序环。
3. **剧照全局锁把不同影片串成一条队**。红测：`test_two_galleries_reach_the_probe_together`（基线第二片等锁，越界后报 `BrokenBarrierError`）。
   修复：按 `extrafanart` 目录取锁（两请求同目录仍串行安装），外加 `Semaphore(2)` 限制同时进行的影片数。取消、超时预算、软解回退、手工保护（`_install` 备份回滚、`_owned`/`_manual_preview`）逻辑未动。

`artwork_repair.py` 审查后未改：补图链路不调用 ffprobe/FFmpeg，也没有硬件初始化；两次 `Inspector.classify_group`（开头预检、结尾复核）与每个文件写前的 `check()`（NFO 哈希 + 视频 size/mtime）是中途改写保护，删掉会失去“补图期间文件变化即停”的语义。实测补图额外调用为 0 次进程。

## 5 结果（交替 3 次，median，min/max 见 JSON）

| 场景 | FFprobe | FFmpeg | 硬件初始化 | 墙钟 s | 子进程 CPU s | 本进程 CPU s | 进程峰值 RSS MB | 子进程峰值 RSS MB |
|---|---|---|---|---|---|---|---|---|
| 40 帧长片 | 1 → 1 | 7 → 7 | 1 → 1 | 7.75 → 8.37 | 5.72 → 5.48 | 3.91 → 3.97 | 69.2 → 68.3 | 178.0 → 179.0 |
| 黑帧前段 | 1 → 1 | 46 → 46 | 1 → 1 | 22.97 → 25.60 | 14.55 → 14.25 | 10.48 → 11.08 | 69.2 → 68.3 | 177.6 → 179.4 |
| 长 GOP | 1 → 1 | 7 → 7 | 1 → 1 | 7.82 → 8.44 | 5.55 → 5.62 | 3.67 → 3.94 | 69.3 → 69.3 | 182.6 → 181.5 |
| 短片 12 s | 1 → 1 | 3 → 3 | 1 → 1 | 1.19 → 1.34 | 0.94 → 1.03 | 0.58 → 0.69 | 69.3 → 69.3 | 116.9 → 119.4 |
| 损坏输入 | 1 → 1 | 0 → 0 | 0 → 0 | 0.16 → 0.17 | 0.11 → 0.12 | 0.08 → 0.09 | 69.3 → 69.3 | 18.2 → 18.6 |
| 预览 + 剧照同文件 | **2 → 1** | 8 → 8 | 1 → 1 | 8.91 → 8.14 | 6.55 → 6.45 | 4.00 → 4.14 | 69.7 → 70.1 | 145.7 → 148.2 |
| 两片并发剧照 | 2 → 2 | 4 → 4 | 1 → 1 | **3.64 → 2.30** | 2.08 → 2.02 | 1.63 → 1.23 | 69.7 → 70.1 | 141.6 → 141.0 |
| 同 gallery 3 并发 | 1 → 1 | 3 → 3 | 1 → 1 | 1.78 → 1.64 | 1.16 → 1.20 | 0.80 → 0.77 | 69.7 → 70.1 | 165.9 → 176.7 |
| 同任务 3 次 queue | 1 → 1 | 4 → 4 | 1 → 1 | 3.39 → 2.80 | 1.92 → 1.81 | 1.45 → 1.38 | 69.7 → 70.1 | 147.0 → 147.2 |
| 不同文件同名 | 2 → 2 | 6 → 6 | 1 → 1 | 5.32 → 5.45 | 3.88 → 3.58 | 2.48 → 2.55 | 69.7 → 70.1 | 168.3 → 169.3 |

墙钟在未改路径上摆动 -17%…+13%（例：队列去重 3.39→2.80，短片 1.19→1.34），两组 min/max 区间互相重叠（40 帧基线 7.62/7.75/13.15，候选 6.75/8.37/10.16），属于机器噪声；子进程 CPU 摆动 -7.7%…+14.6%，最大偏差出现在 0.1 s 量级的短片与损坏输入，方向不一致，说明做的工作量没有变。两片并发剧照的区间不重叠（基线最小 2.66 s > 候选最大 2.36 s），是本次唯一有统计意义的墙钟改善。

## 6 正确性

- 逐帧 SHA256：40 帧长片 40/40、长 GOP 40/40、黑帧 14/14、短片 4/4、预览+剧照同文件 40/40 与 8/8 剧照，基线与候选逐项相等（合并摘要 `frame_hashes` 16 位：`5c8345dc07e6c73b`、`33623d0750d5c306`、`737c8e23a4ce48c7`、`e7e5de6dc75eb3cb`、`2fd658f484eda9da`；剧照 `b3c9d27d8aef2d1a`）。
- 拼图字节：同一任务的 `preview.jpg` SHA256 基线候选一致（`642fa50ed708d9f9`、`92b39d1673b7bffb`、`148a3ba4951b6100`、`12e9ed550e63a273`）；同名不同文件输出两两不同（`fc4fc6c6…` vs `3e7034f4…`），路径不冲突。
- 损坏输入：`无法读取视频信息：…Invalid data found when processing input`，1 次 ffprobe、0 次 FFmpeg，状态 `failed`。
- 并发/取消路径：同 gallery 3 并发只抽取一次（`generated=[0,0,8]`），手工 `0.png` 逐字节保留，安装不重叠，无 `.fc2local-*` 残留；中途失败（抽帧全失败）无残留清单、重试成功；同任务 3 次 `queue` 返回 `[True, False, False]` 且只运行一次。
- 测试：`python -m pytest -q tests/test_local_preview.py tests/test_local_stills.py tests/test_ffmpeg_hwaccel.py tests/test_j_preview_work.py tests/test_placeholder_artwork.py` → 102 passed / 29 subtests；另 `tests/test_cover_progress.py tests/test_ffmpeg_settings_api.py` → 30 passed / 16 subtests。
- 红测复核：同一份 `tests/test_j_preview_work.py` 在 `a394843` 工作树运行 → 6 failed / 7 passed，失败项正好是 §4 的三类缺陷；候选 13 passed。

## 7 未测与风险

- 未测：Linux/`vaapi`/`qsv`/`cuda` 真机硬解；NAS 真库影片（HEVC、10 bit、可变帧率）解码差异；生产容器 `linux/amd64` FFmpeg 版本下的同名调用计数；冷文件缓存（本次同一台机器、页缓存预热）。
- 未改：`tasks.py` 的取消只在 `generate()` 返回后生效，在途 FFmpeg 不可中断（属 tasks 层，J 未扩大范围）；黑帧/重复段的重试次数与单帧进程数保持原样。
- 风险：探测缓存以 `size+mtime_ns` 判定文件版本，若用 `rsync -t` 之类的原地覆盖同时保留两者则不会重新探测——与既有 `_source_record`（预览失效判定）同一规则，未引入新的失效口径。缓存上限 16 条 FFprobe 文本；`_probe_locks`/`_gallery_locks` 随文件版本数和影片数增长，只是小锁对象，与既有 `_task_locks` 同构。剧照并行上限 2 与预览的 4 个槽位独立，极端情况下同时存在 6 个批处理 FFmpeg 进程。

## 8 回退

- 已知基线 `a39484325a7ad2dd65b9e63481904b411d3de157`。
- 单路回退：`git revert ce9a5a70de 861a1474bc`（先实现后测试），或直接丢弃 `perf/nasv2-J-preview`。回退后 `local_preview`/`local_stills` 回到各自的 ffprobe 与全局锁，行为与 a394843 相同。
- 未推送 main，未更新 latest，未动生产容器与真实数据库。

## 9 复现

```bash
python tests/perf_j_preview.py --help
python tests/perf_j_preview.py --tag candidate --repeat 3 --out docs/superpowers/reports/2026-12-13-nas-v2/J/candidate.json
# 基线：在 a394843 的独立 worktree 里跑同一脚本，并共用同一夹具目录
git worktree add --detach /tmp/j-baseline a39484325a7ad2dd65b9e63481904b411d3de157
cp tests/perf_j_preview.py tests/test_j_preview_work.py /tmp/j-baseline/tests/
python /tmp/j-baseline/tests/perf_j_preview.py --tag baseline --repeat 3 \
  --fixtures "$PWD/tests/.perf-j-fixtures" --out .../J/baseline.json
```

`baseline.json` / `candidate.json` 保存环境、每场景 3 轮的原始计数、CPU、墙钟、RSS 与逐帧哈希；路径、仓库、用户名已匿名化为 `<fixtures>`、`<repo>`、`<user>`。