# 影片库与影片详情缺图修复（2026-12-08）

新基线 `origin/main` `6c7272e`（#118/#120 内容，不含缺图回退版本），分支 `cruz0407/javsp-missing-covers`，代码与测试提交 `1c07e84`，证据/文档提交 `68c4ad2`。生产未部署。

## 根因

1. `81ff000`（#113「任务详情竖图使用实际 poster」）把排队/运行中任务的封面统一改成只认本轮 `poster_file`，并在 `_media_cover_for_task` 跳过媒体服务器回退。这个规则对工作台任务详情正确，但同一接口也是影片库卡片和影片详情的封面来源；本轮 poster 尚未生成时，库卡片和详情没有图，即使本地已有海报或媒体服务器有 Primary 封面。
2. 库卡片此前只在 `cover_count > 0` 时请求封面。历史摘要里的计数可能落后于磁盘文件；仅媒体服务器有封面、或仅有 backdrop/fanart 的条目也会被直接画成空白占位。
3. 影片详情顶部只请求横版 fanart，本地记录缺少 `fanart_file` 时不会读取同目录 fanart 或绑定媒体服务器的 backdrop。
4. 递归查找 `poster.*` 和按目录匹配媒体条目缺少消歧，同目录多片存在串图风险。

## 修复

- `/api/tasks/{id}/cover/{index}` 增加 `scope=library|task`，默认 `library`：排队/运行中任务仍可读已有本地 poster，并回退到唯一匹配的媒体服务器 Primary；工作台显式传 `scope=task`，只返回本轮真实 poster，不把下载源 fanart 或媒体服务器封面当海报。
- `/api/tasks/{id}/backdrop` 在本地 fanart 缺失时回退到唯一匹配的媒体服务器 Backdrop。
- 媒体条目按目录别名匹配后，若命中多条必须用番号消歧；歧义时不取图，避免串图。`_cover_paths` 递归扫描只接受影片自己的目录或番号命名目录；`get_backdrop_path` 在共享视频目录要求 `<视频名>-fanart.*`。
- 竖卡渲染改为 poster → 该影片自己的 backdrop（480px 派生、`object-fit: cover` 竖裁）→ 稳定占位。封面请求失败也会继续回退，不再空白。
- 详情顶部保持横版 fanart，新增右上竖版 poster 缩略图（360 宽派生），缺图时显示占位；隐私模式同时模糊该缩略图。

### 竖版 poster 缩略图保留说明

`a590110` 把详情主图改成横版 fanart 后，原布局没有任何竖版 poster 槽位；只有 poster、没有 fanart 的影片详情会完全无图。本缩略图是满足 #119「详情顶部 fanart、竖缩略 poster」和“有可用图片来源则显示”的最小还原：不把 poster 当横图、不用剧照冒充，只在右上角增加一个固定 2:3 的小图。CSS 将其限制在 hero 内（`clamp(86px,10vw,124px)`，手机 82px），无横向溢出、不改变横图主视觉；隐私模式模糊。因此保留。

## 81ff000 前后请求对比

同一隔离夹具：任务 `running-119`（`running`，只有本地 `fanart.jpg` 1600×900，`poster_file` 尚未生成），绑定媒体条目 `media-abc`。媒体服务器返回真实可解码 JPEG：Primary 420×600、Backdrop 1280×720。

| 版本 | 详情 `cover_count` | `/cover/0` | `/cover/0?scope=task` | `/backdrop`（本地 fanart 存在） | 本地 fanart 删除后 `/backdrop` |
| --- | ---: | --- | --- | --- | --- |
| `81ff000^`（4b1a68c） | 1 | 200，23429 B，1600×900，`696842d6…`（本地 fanart） | 200，同一 fanart（参数未生效） | 200，同 fanart | 404，31 B |
| `81ff000` | 0 | 404，28 B | 404 | 200，同 fanart | 404 |
| 本次修复 | 0 | 200，4734 B，420×600，`950f3093…`（媒体 Primary） | 404 | 200，同 fanart | 200，15030 B，1280×720，`2cb265cf…`（媒体 Backdrop） |

来源哈希：本地 fanart `696842d6…`，媒体 poster `950f3093…`，媒体 fanart `2cb265cf…`，三者不同。浏览器端实际解码尺寸与哈希同样匹配；媒体 poster/Backdrop 像素中心颜色不同。

结论：`81ff000` 之前把下载源 fanart 当竖版封面（错误来源但可见）；`81ff000` 之后工作台规则泄漏到影片库/详情，变成 404；本次把严格规则限定到 `scope=task`，库/详情恢复已有本地与媒体服务器图片。工作台仍不显示 fanart 冒充 poster。

## 隔离夹具与验证

夹具：仅 poster、仅 fanart/backdrop、两者都无、运行中任务 + 媒体服务器真实 JPEG、媒体服务器 404/500、共享目录多片、同目录媒体条目按番号消歧。新增后端 `tests/test_missing_covers.py`；浏览器夹具 `--missing-covers` 与 `tests/next_library_missing_covers_browser.cjs`。

浏览器断言（桌面 1440×900、手机 390×844）：

- 普通影片竖卡请求 `/cover/0`，解码为竖图；详情横图请求 `/backdrop`，解码为横图；两者哈希不同。
- 运行中任务竖卡实际显示媒体 Primary：解码 420×600，字节哈希等于媒体 poster，且不等于媒体 Backdrop。
- 运行中任务详情横图实际显示媒体 Backdrop：解码 1280×720，字节哈希等于媒体 fanart；竖缩略图解码 420×600 且哈希等于媒体 poster；两者像素中心颜色不同。
- 仅 fanart 卡片回退自己的 480×270 backdrop；无图卡片稳定显示“暂无封面”；封面 500 回退自己的 backdrop；隐私模式模糊卡片与详情缩略图；无横向溢出。
- 同目录多片与媒体服务器多条目不串图。

已验证：

- `python -m unittest tests.test_missing_covers tests.test_task_store tests.test_library_catalog tests.test_media tests.test_cover_progress tests.test_task_scans`：214 项通过。
- 全量 `python -m unittest discover -s tests`：947 项，仅 4 项基线既有失败（`fc2` mock 的 `status_code=None`、两处 FlareSolverr 路由 404、一个既有 `cover_status` KeyError）；这些在 `81ff000^` 同样失败。
- `npm --prefix frontend run typecheck`；`npm --prefix frontend test` 74 通过；`npm --prefix frontend run build`。
- `node tests/next_library_missing_covers_browser.cjs`、`next_preview_browser.cjs`、`next_film_detail_browser.cjs`、`next_workbench_split_browser.cjs`、`next_privacy_browser.cjs`、`next_film_first_open_browser.cjs`、`next_film_stills_browser.cjs`：通过。
- 截图：[桌面库](previews/missing-covers-20261208/desktop-library-missing-covers.png)、[手机库](previews/missing-covers-20261208/mobile-library-missing-covers.png)、[桌面运行中媒体图](previews/missing-covers-20261208/desktop-detail-media-running.png)、[手机运行中媒体图](previews/missing-covers-20261208/mobile-detail-media-running.png)、[桌面普通海报/横图](previews/missing-covers-20261208/desktop-detail-normal-poster-fanart.png)、[桌面仅海报详情](previews/missing-covers-20261208/desktop-detail-poster-only.png)、[桌面仅横图详情](previews/missing-covers-20261208/desktop-detail-fanart-only.png)、[桌面无图详情](previews/missing-covers-20261208/desktop-detail-missing.png)、[手机隐私](previews/missing-covers-20261208/mobile-detail-poster-privacy.png)。

## 未验证

- 未连接真实生产、NAS、Jellyfin/Emby 或反向代理；媒体服务器 404/500 与未授权分支使用 mocking 验证。
- 未构建 Docker 镜像，未部署生产。
- 仅验证本机 Windows 与 Chromium；iOS Safari、Firefox 未测。
