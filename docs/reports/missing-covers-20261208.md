# 影片库与影片详情缺图修复（2026-12-08）

基线 `91c182a`，分支 `cruz0407/javsp-missing-covers`，代码提交 `18a46aed4dff5c0297a8f49c38d32d376de8db77`。生产未部署。

## 根因

1. `81ff000`（#113「任务详情竖图使用实际 poster」）把排队/运行中任务的封面统一改成只认本轮 `poster_file`，并在 `_media_cover_for_task` 跳过媒体服务器回退。这个规则对工作台任务详情正确，但同一接口也是影片库卡片和影片详情的封面来源；本轮 poster 尚未生成时，库卡片和详情没有图，即使本地已有海报或媒体服务器有 Primary 封面。
2. 库卡片此前只在 `cover_count > 0` 时请求封面。历史摘要里的计数可能落后于磁盘文件；仅媒体服务器有封面、或仅有 backdrop/fanart 的条目也会被直接画成空白占位。
3. 影片详情顶部只请求横版 fanart，没有竖版 poster 槽位；本地记录缺少 `fanart_file` 时也不会读取同目录 fanart 或绑定媒体服务器的 backdrop。
4. 递归查找 `poster.*` 和按目录匹配媒体条目缺少消歧，同目录多片存在串图风险。

## 修复

- `/api/tasks/{id}/cover/{index}` 增加 `scope=library|task`，默认 `library`：排队/运行中任务仍可读已有本地 poster，并回退到唯一匹配的媒体服务器 Primary；工作台显式传 `scope=task`，只返回本轮真实 poster，不把下载源 fanart 或媒体服务器封面当海报。
- `/api/tasks/{id}/backdrop` 在本地 fanart 缺失时回退到唯一匹配的媒体服务器 Backdrop。
- 媒体条目按目录别名匹配后，若命中多条必须用番号消歧；歧义时不取图，避免串图。`_cover_paths` 递归扫描只接受影片自己的目录或番号命名目录；`get_backdrop_path` 在共享视频目录要求 `<视频名>-fanart.*`。
- 竖卡渲染改为 poster → 该影片自己的 backdrop（480px 派生、`object-fit: cover` 竖裁）→ 稳定占位。封面请求失败也会继续回退，不再空白。
- 详情顶部保持横版 fanart，新增右上竖版 poster 缩略图（360 宽派生），缺图时显示占位；隐私模式同时模糊该缩略图。

## 81ff000 前后请求对比

同一隔离夹具：任务 `running-119`（状态 `running`，只有下载源 `fanart.jpg`，`poster_file` 尚未生成），绑定媒体条目 `media-abc`（Primary 与 Backdrop 均可用）。

| 版本 | 详情 `cover_count` | `/cover/0` | `/cover/0?scope=task` | `/backdrop`（本地 fanart 存在） | 本地 fanart 删除后 `/backdrop` |
| --- | ---: | --- | --- | --- | --- |
| `81ff000^`（4b1a68c） | 1 | 200，23429 B，`696842d6…`（fanart.jpg） | 200，同一 fanart（参数未生效） | 200，同 fanart | 404，31 B |
| `81ff000`（本基线） | 0 | 404，28 B | 404 | 200，同 fanart | 404 |
| 本次修复 | 0 | 200，18 B，`1f2f3862…`（媒体服务器 Primary） | 404 | 200，同 fanart | 200，20 B，`c16981b1…`（媒体服务器 Backdrop） |

结论：`81ff000` 之前把下载源 fanart 当竖版封面（错误来源但可见）；`81ff000` 之后工作台规则泄漏到影片库/详情，变成 404；本次把严格规则限定到 `scope=task`，库/详情恢复已有本地与媒体服务器图片。工作台仍不显示 fanart 冒充 poster。

## 隔离夹具与验证

夹具：仅 poster、仅 fanart/backdrop、两者都无、媒体服务器 404/500、共享目录多片、同目录媒体条目按番号消歧。新增后端 `tests/test_missing_covers.py`；浏览器夹具 `--missing-covers` 与 `tests/next_library_missing_covers_browser.cjs`。

已验证：

- `python -m unittest tests.test_missing_covers tests.test_task_store tests.test_library_catalog tests.test_media tests.test_cover_progress tests.test_placeholder_artwork tests.test_copy_task_images tests.test_library_copy`：通过。
- 全量 `python -m unittest discover -s tests`：940 项，仅 4 项基线既有失败（`fc2` mock 的 `status_code=None`、两处 FlareSolverr 路由 404、一个既有 `cover_status` KeyError）；这些在 `81ff000^` 同样失败，与本次改动无关。
- `npm --prefix frontend run typecheck`；`npm --prefix frontend test` 72 通过；`npm --prefix frontend run build`。
- `node tests/next_library_missing_covers_browser.cjs`：桌面 1440×900、手机 390×844 通过；poster-only/fanart-only/none、封面 500 回退、隐私、无横向溢出。
- `tests/next_preview_browser.cjs`、`next_film_detail_browser.cjs`、`next_workbench_split_browser.cjs`、`next_privacy_browser.cjs`、`next_film_first_open_browser.cjs`、`next_film_stills_browser.cjs`：通过。
- 截图：[桌面库](previews/missing-covers-20261208/desktop-library-missing-covers.png)、[手机库](previews/missing-covers-20261208/mobile-library-missing-covers.png)、[桌面仅海报详情](previews/missing-covers-20261208/desktop-detail-poster-only.png)、[桌面仅横图详情](previews/missing-covers-20261208/desktop-detail-fanart-only.png)、[桌面无图详情](previews/missing-covers-20261208/desktop-detail-missing.png)、[手机仅海报详情](previews/missing-covers-20261208/mobile-detail-poster-only.png)、[手机隐私](previews/missing-covers-20261208/mobile-detail-poster-privacy.png)。

## 未验证

- 未连接真实生产、NAS、Jellyfin/Emby 或反向代理；媒体服务器 404/500 与未授权分支使用 mocking 验证。
- 未构建 Docker 镜像，未部署生产。
- 仅验证本机 Windows 与 Chromium；iOS Safari、Firefox 未测。
