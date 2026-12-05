# 影片详情正式版：独立实现的 Sakura 风格布局

## 基线与边界

- 仓库 `cruz0407/javsp-web-fnos`，基线 `main` `2e0c45c`，实现分支 `feat/film-detail-sakura-layout`。
- 实现提交：`7d97de5`（`正式实现影片详情 Sakura 风格布局`）。
- 只参考已确认的预览布局与交互：大幅渐隐/模糊封面背景、遮罩海报、左侧播放与操作列、右侧评分/资料/系列、下方横向剧照与资料。
- **独立实现**：全部使用 JavSP 自有 React 组件、CSS token 与 Lucide 图标；没有复制或夹带 SakuraMedia 的 Dart/React/CSS/图片/字体/许可证文件，也没有引入其运行时、后端或外部请求。`Film.tsx` 不再引用预览目录中的 `SakuraFilmDetail.tsx`、`sakuramedia-film-detail.css` 或相关许可文件。
- 未新增演示评分、Story/Production 星级或虚构演员头像。右侧评分只在任务元数据确有 `score` 时渲染；缺失时只保留状态、资料与系列。
- 未修改权限、任务执行、刮削或媒体库写入语义；仅把 JavSP 已有的 `plot`、`score`、`duration`、`genre` 加入现有进度元数据事件，用于真实详情展示。

## 实现

### 整页布局

- `frontend/src/features/film/FilmDetail.tsx` + `film-detail.css`：整页详情，桌面 60vh Hero、底部与左右羽化遮罩海报，信息块叠压 Hero 底部；移动端 72vw Hero、海报通栏、信息不叠压。
- 左侧 296px 操作列：真实播放入口 pill、无入口/加载失败说明、演员/剧照/管理/刷新/复制工具栏；移动端资料列在上、操作列在下。
- 右侧资料列：状态与人工资料 chip、真实评分、发行日期/时长/制作商/导演、系列入口、题材标签。
- 下方顺序：横向剧照、简介、匹配版本、影片资料、管理与诊断。演员与系列在「影片资料」中可点，系列同时提供右侧入口。
- 标题最多两行截断；多演员自动换行；缺系列时不渲染系列入口与 `.film-series`。

### 灯箱

- `Modal` 支持附加类名；剧照灯箱使用固定 `.still-modal` 与 `.still-lightbox-stage`。
- 图片在舞台内 `object-fit: contain` 居中，小图不放大；加载时显示占位，舞台与按钮不移动。
- 保留编号、上一张/下一张、方向键、Esc、焦点返回、错误回退、图片重试入口和隐私模糊。

### 真实元数据

- `vendor/JavSP/javsp/__main__.py` 的既有 metadata 进度事件追加 `plot`、`score`、`duration`、`genre`。
- `javsp_web/tasks.py` 只透传上述字段并丢弃空值；没有评分时前端不生成评分元素。
- 隔离预览的 `preview-002` 使用真实接口返回的混合尺寸剧照：`1200×675`、`675×1200`、`320×180` JPEG。

## 验证

### 自动化

| 检查 | 结果 |
| --- | --- |
| `npm --prefix frontend run typecheck` | 通过 |
| `npm --prefix frontend test` | 39/39 通过 |
| `npm --prefix frontend run build` | 通过 |
| `node tests/next_film_detail_browser.cjs` | 通过；整页布局、长标题/12 演员/缺系列、混合尺寸灯箱、加载占位、隐私、焦点返回 |
| `node tests/next_film_stills_browser.cjs` | 通过；网格、展开、灯箱编号/键盘、隐私、错误、空状态、重试 |
| `node tests/next_preview_browser.cjs` | 桌面/手机全流程通过；详情封面/替换/缺失、无播放入口、飞牛播放 |
| `node tests/next_actor_series_browser.cjs` | 通过；演员/系列入口、同名系列拆分、分页与返回恢复 |
| `node tests/next_library_restore_browser.cjs` | 通过；筛选、分页、滚动位置在详情返回和刷新后恢复 |
| `node tests/next_privacy_browser.cjs` | 通过；海报/背景/剧照/灯箱模糊与持久化 |
| `python -m pytest -q tests/test_task_store.py tests/test_library_catalog.py tests/test_media.py tests/test_cover_progress.py tests/test_task_scans.py tests/test_extension_api.py tests/test_incremental.py` | 160 passed |
| 新增元数据定向测试 | 3 passed；`plot/score/duration/genre` 透传、空值丢弃 |

全量 `tests/test_scrape_logging.py` 中 1 项 FC2 网络 mock 既有失败（`status_code=None`），与本改动无关；该文件其余用例和新增用例通过。

### 实测尺寸（CSS px）

| 项目 | 桌面 1440×900 | 手机 390×844 |
| --- | --- | --- |
| 页面/滚动宽度 | 1440 / 1440 | 390 / 390 |
| Hero | 1224×540 @ x216 | 390×280.8 |
| 海报 | 360×540 | 390×280.8 |
| 操作列 | 296×94，位于资料列左侧 | 366×94，位于资料列下方 |
| 资料列 | 820×122 @ x574 | 366×122 @ y401.9 |
| 横向剧照 | 1132×100 | 366×91 |
| 灯箱 dialog | 1120×760 @ (160,10) | 356×828 @ (17,10) |
| 灯箱舞台 | 1078×635 @ (181,64) | 330×723 @ (30,54) |
| 按钮（上一张/下一张/关闭） | y=711，x=1055/1130/1205 | y=787，x=30/142.66/255.33 |

混合尺寸连续切换时，三态 dialog、舞台与按钮坐标完全一致；竖图加载期间同样一致。桌面图片显示盒：1200×675→1062×597.38、675×1200→348.19×619、320×180→320×180；手机：314×176.63、313.98×558.22、314×176.63。原始数值见 [measurements.json](../previews/film-detail-sakura-layout/measurements.json)。

### 截图

- 桌面：[详情](../previews/film-detail-sakura-layout/desktop-detail.png) · [完整页](../previews/film-detail-sakura-layout/desktop-detail-full.png) · [隐私](../previews/film-detail-sakura-layout/desktop-detail-privacy.png) · [长标题/多演员/缺系列](../previews/film-detail-sakura-layout/desktop-detail-long-title.png)
- 手机：[详情](../previews/film-detail-sakura-layout/mobile-detail.png) · [完整页](../previews/film-detail-sakura-layout/mobile-detail-full.png) · [隐私](../previews/film-detail-sakura-layout/mobile-detail-privacy.png) · [长标题/多演员/缺系列](../previews/film-detail-sakura-layout/mobile-detail-long-title.png)
- 灯箱桌面：[横图](../previews/film-detail-sakura-layout/desktop-lightbox-landscape.png) · [竖图](../previews/film-detail-sakura-layout/desktop-lightbox-portrait.png) · [小图](../previews/film-detail-sakura-layout/desktop-lightbox-small.png) · [加载占位](../previews/film-detail-sakura-layout/desktop-lightbox-loading.png)
- 灯箱手机：[横图](../previews/film-detail-sakura-layout/mobile-lightbox-landscape.png) · [竖图](../previews/film-detail-sakura-layout/mobile-lightbox-portrait.png) · [小图](../previews/film-detail-sakura-layout/mobile-lightbox-small.png) · [加载占位](../previews/film-detail-sakura-layout/mobile-lightbox-loading.png)

## Docker / 发布

- 中文提交合入 `main` 后，由 `.github/workflows` 的 `Docker (fnos bridge)` 在推送的同一 SHA 上构建 `linux/amd64` 镜像、运行容器内浏览器与后端回归并推送 GHCR。
- **生产未部署**。
- 未验证：真实 NAS/媒体库播放、真机移动浏览器与高 DPR；本轮不涉及。
