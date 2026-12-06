# 影片详情图片加载优化（2026-12-06）

基线 `abff4f2c2fef53c345439bb9a19f4e89745c338a`，分支 `perf/image-loading`。目标是降低同一批大图下首屏可见图片的传输量，以及主图解码可见时间；后测数据保留在：

- [改前原始测量](image-loading-before-2026-12-06.json)
- [改后原始测量](image-loading-after-2026-12-06.json)
- 截图：[改前桌面](previews/image-loading/before-desktop.png)、[改前手机](previews/image-loading/before-mobile.png)、[改后桌面](previews/image-loading/after-desktop.png)、[改后手机](previews/image-loading/after-mobile.png)

## 测量条件

- 同一合成夹具：主图 2560×1440，剧照 12 张 1920×1080；内容为可区分的合成场景，避免被图库去重规则合并。
- 每个视口 5 个全新浏览器上下文；每个上下文先做一次不计入统计的预热。桌面 1440×900，手机 390×844。
- Chromium CDP 模拟下行 20 Mbps、上行 10 Mbps、延迟 35 ms；本机预览服务、本机磁盘，不是生产、NAS 或反向代理。
- 主图时间从点击影片库卡片到 `.film-artwork img` 解码并等待两帧；剧照时间到首张剧照解码并等待两帧。
- 首屏可见图片传输量取主图与当时横向可见剧照的 `transferSize` 之和；首屏总请求字节包含首张剧照完成前已加载的图片。
- 剧照请求数取首张剧照完成时及再 600 ms 时已发起的剧照请求数。
- 详情 JSON 为浏览器 `PerformanceResourceTiming` 中 `/api/tasks/preview-002` 的 `duration`；冷开时大图租用连接会拉长该值，未单独归因。

## 结果（中位数）

| 指标 | 桌面改前 | 桌面改后 | 变化 | 手机改前 | 手机改后 | 变化 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 主图解码可见 | 5513 ms | 396 ms | -92.8% | 3783.7 ms | 277.4 ms | -92.7% |
| 首张剧照解码可见 | 5641 ms | 542 ms | -90.4% | 3899 ms | 406.7 ms | -89.6% |
| 主图传输字节 | 2,020,566 B | 314,002 B | -84.5% | 2,020,566 B | 86,071 B | -95.7% |
| 首屏可见图片传输量 | 10,011,899 B | 402,542 B | -96.0% | 5,447,832 B | 124,400 B | -97.7% |
| 首屏图片总请求字节 | 14,578,875 B | 452,914 B | -96.9% | 10,011,899 B | 150,019 B | -98.5% |
| 首张完成时剧照请求数 | 11 | 11 | 持平 | 7 | 5 | -2 张 |
| 首张完成后再 600 ms 剧照请求数 | 11 | 11 | 持平 | 7 | 5 | -2 张 |
| 图片端点 200 / 304 | 14 / 0 | 14 / 0 | — | 10 / 0 | 8 / 0 | — |
| 详情 JSON 资源计时 | 2705.9 ms | 129.5 ms | -95.2% | 141.4 ms | 84.9 ms | -40.0% |

主图改后桌面取 1280×720、手机取 768×432；剧照卡片取 320×180。改前桌面请求 7 张可见剧照，手机 3 张；邻近预取后改后桌面仍为 11 张（每张约 12 KB），手机为 5 张。请求数持平或下降，字节量下降两个数量级。

补充记录：返回影片库再打开主图，桌面 351.9 ms → 420.3 ms，手机 338.3 ms → 314.6 ms。该指标不是本次验收目标，桌面样本反而变慢，不能据此断言缓存收益。

真实生产图片尺寸、NAS 读取、反向代理、上游媒体服务器和公网带宽均未测量；以上不是 LCP 或生产 p95。

## 实现

- `javsp_web/artwork.py`：在现有海报缩略图机制上增加 320/480/768/1280 有界档位。派生缓存键包含源路径和档位，修订标记包含源 `mtime_ns`、字节数和档位；保持比例、EXIF 方向、不放大源图。源图超过 6000 万像素或派生失败时回退原图。派生目标与修订标记均原子写；缓存超过 4096 个文件或 512 MiB 时按最旧文件清理。
- `javsp_web/server.py`：`/fanart/{index}` 和 `/backdrop` 增加可选 `width`，白名单外的值返回 400；原图端点不带 `width` 时行为不变。登录校验、`private, no-cache`、ETag 和条件请求保留；媒体库任务仍走原代理路径。
- `frontend/src/features/film/FilmDetail.tsx`：主图和模糊底色共用 `768w/1280w` 的同一 `srcset`，`sizes=100vw`，没有原图候选，避免再次请求大图。
- `frontend/src/features/film/FilmStills.tsx`：横向卡片使用 `320w/480w`；电影详情的横向滚动区按可见卡片加邻近一屏预取，未进入窗口的卡片保留按钮、编号和尺寸但暂不加载图片；灯箱仍请求不带 `width` 的原图。任务详情网格不走窗口，保留每次最多 8 张的既有批量。
- 未在 `tasks.py` 增加图库路径短期缓存：本机 12 张剧照的 `_fanart_paths` 实测约 6.0 ms/次（200 次平均），本次页面耗时主要来自图片传输与解码；NAS 冷目录尚未复测，不凭本机数据改动。

## 验证

在相同 SHA 上运行：

- `npm --prefix frontend run typecheck`
- `npm --prefix frontend test`：54 通过，0 失败
- `npm --prefix frontend run build`
- `python -m unittest tests.test_task_store tests.test_library_catalog`：87 通过
- `tests/next_film_detail_browser.cjs`：派生图尺寸、来源共享、灯箱原图、缺图底色、隐私模糊、键盘焦点通过
- `tests/next_film_stills_browser.cjs`：横向窗口/邻近预取、最后一张滚动加载、灯箱原图、任务详情 8 张、隐私与错误回退通过
- `tests/next_preview_browser.cjs`、`tests/next_film_first_open_browser.cjs`、`tests/next_privacy_browser.cjs`、`tests/next_workbench_split_browser.cjs`：通过
- 新增后端测试覆盖：宽高派生的登录/ETag、原图仍可单独取得、不同档位区分、源图变更新 ETag 与内容、小图不放大、非法档位、EXIF 旋转、源像素上限回退、缓存文件上限。

截图另见 [桌面详情](previews/image-loading/desktop-detail.png)、[手机详情](previews/image-loading/mobile-detail.png)、[横向剧照末尾](previews/image-loading/desktop-stills-all-end.png)。

## 未验证 / 未做

- 本机没有可用的 Docker 命令或守护进程，未构建同 SHA 镜像，未产生镜像 digest。
- 生产、NAS、上游媒体服务器、真实反向代理与真实图片尺寸未测；测量使用本机预览服务和合成大图。
- 媒体代理未改；没有测量其首字节占比。
- 没有在冷 NAS 目录上验证剧照扫描耗时；本机约 6 ms/次不足以证明需要缓存。
- 冷上下文没有出现 304；304 路径由 ETag 单测与重复请求断言覆盖。
