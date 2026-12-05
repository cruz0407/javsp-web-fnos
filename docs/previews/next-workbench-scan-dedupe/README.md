# `/next` 工作台扫描任务列表复用

提交后台扫描后，工作台不再新增独立的「本次扫描」卡片，也不再自动打开日志面板。新扫描直接复用右侧「任务与进度」的现有任务行：按任务 ID 只保留一条，高亮并显示「本次扫描」标记；进度、日志、详细结果、停止和重试仍从该行进入。

## 行为

- 提交成功：只刷新当前任务查询，不改变搜索、状态筛选和页码。新扫描若已进入当前列表，就高亮对应行；若被筛选或分页挡住，则使用同一个任务行组件在列表顶部临时置顶，并提示「当前筛选或分页未包含本次扫描」。
- 去重：置顶行只在任务 ID 不在当前页时出现；列表刷新包含该 ID 后立即移除置顶，仍只显示一条。
- 复用与退出中：`reused` 显示一行提示并高亮原任务；`stopping` 显示一行提示，不创建任务、不显示扫描卡。
- 展开：点击行内「日志」打开原有实时日志面板，日志继续自动跟随底部；点击「详细结果」打开扫描结果弹窗；停止、取消、重试仍在行内按状态出现。
- 扫描结果弹窗：复用原任务详情弹窗，标题按任务类型显示「扫描结果」或「影片详情」。扫描结果无影片海报列，摘要占满弹窗宽度；顶部依次显示源路径、状态、发现视频、创建子任务，长扫描说明独立成行，另给异常/待检查摘要。
- 逐文件判断：与子任务合并为一个默认折叠项；展开后在弹窗内部固定高度滚动，采用虚拟列表，70+ 条时只渲染可视窗口（含少量缓冲），可滚到最后一条。状态、数量、异常摘要和折叠标题固定在滚动区上方，弹窗高度不随条目数量或滚动变化。
- 影片任务：继续使用「影片详情」标题、封面和剧照。弹窗默认只保留封面、结果摘要与剧照预览；刮削来源、逐张图片进度、任务日志三项默认折叠。三项共用同一手风琴，展开时其他项自动收起，展开区固定高度（桌面 260px、窄屏 230px）内部滚动，不把弹窗继续撑长。
- 剧照预览：`FilmStills` 保持默认 6 张；仅刮削任务详情弹窗传入 8 张上限，影片库详情沿用默认 6 张。不超过上限时全部显示，超过时保留「展开其余 N 张」，展开后可收起。灯箱、键盘和隐私规则不变。
- 隐私模式：弹窗内 `.task-cover` 与独立任务页封面在开启时模糊（`blur(18px)`），关闭恢复；剧照与灯箱沿用原隐私规则。
- 影片详情页和灯箱结构未改；任务弹窗按需传入 8 张预览上限。
- 布局：桌面保持左侧新建/定时、右侧任务与进度两栏；窄屏按新建、定时、任务顺序堆叠，无横向溢出。
- 提交、后台 API、权限和独立 `/task/:id` 详情页均未改动。

## 截图

隔离预览数据，桌面 1440×900 与窄屏 390×844；窄屏提交时保留 `DEMO-001` 搜索条件，因此验证并截取了置顶状态。扫描结果截图使用 `scripts/next_preview.py` 的 `DEMO-DETAIL` 夹具，包含 84 条逐文件判断。

| 画面 | 桌面 | 窄屏 |
| --- | --- | --- |
| 提交前 | [桌面](desktop-01-before-submit.png) | [窄屏](mobile-01-before-submit.png) |
| 提交后：列表内高亮，无独立卡片/日志 | [桌面](desktop-02-after-submit.png) | [窄屏](mobile-02-after-submit.png)（筛选外置顶） |
| 筛选/分页置顶与清除后去重 | [桌面置顶](desktop-03-pinned-by-filter.png) / [桌面去重](desktop-04-deduped.png) | [窄屏去重](mobile-03-deduped.png) |
| 扫描结果 · 默认折叠 | [桌面](desktop-05-scan-default.png) | [窄屏](mobile-04-scan-default.png) |
| 扫描结果 · 展开滚动中间（84 条虚拟列表） | [桌面](desktop-06-scan-expanded.png) | [窄屏](mobile-05-scan-expanded.png) |
| 扫描结果 · 滚到最后一条（子任务随后） | [桌面](desktop-07-scan-bottom.png) | [窄屏](mobile-06-scan-bottom.png) |
| 影片任务弹窗 · 默认收起 | [桌面](desktop-08-film-default.png) | [窄屏](mobile-07-film-default.png) |
| 影片任务弹窗 · 来源 / 图片进度 / 日志 | [来源](desktop-09-film-sources.png) · [图片](desktop-10-film-images.png) · [日志](desktop-11-film-log.png) | [来源](mobile-08-film-sources.png) · [图片](mobile-09-film-images.png) · [日志](mobile-10-film-log.png) |
| 隐私模式 · 弹窗封面 | [桌面](desktop-12-film-privacy.png) | [窄屏](mobile-11-film-privacy.png) |
| 隐私模式 · 独立任务页封面 | [桌面](desktop-13-task-page-privacy.png) | — |
| 任务弹窗剧照 · 默认 8 张 + 展开 | [桌面](desktop-08-film-default.png) · [展开](desktop-14-film-stills-expanded.png) | [窄屏](mobile-07-film-default.png) · [8 张预览](mobile-15-film-stills-default8.png) · [展开](mobile-12-film-stills-expanded.png) |
| 影片详情剧照 · 默认 6 张 + 展开 | [桌面](desktop-15-film-detail-stills.png) · [展开](desktop-16-film-detail-stills-expanded.png) | [窄屏](mobile-13-film-detail-stills.png) · [展开](mobile-14-film-detail-stills-expanded.png) |

## 复现

```sh
npm --prefix frontend ci
npm --prefix frontend run typecheck
npm --prefix frontend test
npm --prefix frontend run build
PYTHON=python node tests/next_workbench_split_browser.cjs
PYTHON=python NEXT_WORKBENCH_SCAN_SCREENSHOTS=docs/previews/next-workbench-scan-dedupe \
  node tests/next_workbench_split_browser.cjs
PYTHON=python NEXT_SCREENSHOTS=docs/previews/next-workbench-scan-dedupe \
  NEXT_SCREENSHOT_PAGES=organize,scan node tests/next_preview_browser.cjs
```

## 验证结果

- `npm --prefix frontend run typecheck`：通过。
- `npm --prefix frontend test`：43 项通过。
- `npm --prefix frontend run build`：通过。
- `tests/next_workbench_split_browser.cjs`：桌面与窄屏通过；覆盖提交后单行高亮、无独立卡片/自动日志、筛选置顶后去重、分页置顶后去重、reused/stopping 一行提示、日志展开、扫描结果标题/无海报/摘要全宽/默认折叠、84 条虚拟列表只渲染可视窗口、鼠标滚轮滚动、滚到最后一条、滚动时弹窗高度不变、影片任务弹窗默认收起与三项固定高度折叠、隐私开/关封面恢复、影片封面剧照未受影响、两栏宽度及窄屏无横向溢出。
- 扫描结果弹窗实测（84 条判断）：桌面默认 482px、展开 722px（视口 900px）；窄屏默认 516px、展开 736px（视口 844px）。虚拟列表固定在内部视口滚动，展开高度不随 84 条判断增长，滚到顶部/中间/底部时弹窗高度保持不变。
- 影片任务弹窗实测（9 张剧照）：桌面默认与展开均为 838px（视口 900px）；窄屏均为 782px（视口 844px，弹窗内容区滚动）。剧照预览上限 8 张与折叠共用固定高度面板，切换来源/图片进度/日志时弹窗高度不变。
- `tests/next_film_stills_browser.cjs`：组件默认 9 张时渲染 6 张并显示「展开其余 3 张」，`limit=8` 的 8 张样本无展开按钮；展开后灯箱编号、键盘、隐私模糊、错误回退与空状态通过。工作台回归同时验证同一 9 张样本：任务弹窗默认 8 + 展开其余 1，影片详情默认 6 + 展开其余 3。
- 隐私模式：弹窗与独立任务页 `.task-cover img` 计算样式在开启时为 `blur(18px)`，关闭后恢复 `none`；剧照/灯箱规则未改。
- `tests/next_preview_browser.cjs`：桌面与窄屏全部通过（截图流程同步更新为高亮任务行）。
- `tests/next_fnos_scrape_browser.cjs`：桌面与窄屏通过（空状态、后台路径失败、任务分页筛选、提交后日志展开与飞牛联动）。
- 本机没有 `docker` 命令和可用 WSL，未在本机构建镜像；同 SHA 镜像由 main 推送后的 `Docker (fnos bridge)` 工作流在 linux/amd64 构建并打 `sha-<commit>` 标签。生产未部署。
