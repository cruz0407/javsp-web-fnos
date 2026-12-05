# `/next` 工作台扫描任务列表复用

提交后台扫描后，工作台不再新增独立的「本次扫描」卡片，也不再自动打开日志面板。新扫描直接复用右侧「任务与进度」的现有任务行：按任务 ID 只保留一条，高亮并显示「本次扫描」标记；进度、日志、详细结果、停止和重试仍从该行进入。

## 行为

- 提交成功：只刷新当前任务查询，不改变搜索、状态筛选和页码。新扫描若已进入当前列表，就高亮对应行；若被筛选或分页挡住，则使用同一个任务行组件在列表顶部临时置顶，并提示「当前筛选或分页未包含本次扫描」。
- 去重：置顶行只在任务 ID 不在当前页时出现；列表刷新包含该 ID 后立即移除置顶，仍只显示一条。
- 复用与退出中：`reused` 显示一行提示并高亮原任务；`stopping` 显示一行提示，不创建任务、不显示扫描卡。
- 展开：点击行内「日志」打开原有实时日志面板，日志继续自动跟随底部；点击「详细结果」打开原有详情弹窗，保留扫描判断、子任务和封面剧照入口；停止、取消、重试仍在行内按状态出现。
- 布局：桌面保持左侧新建/定时、右侧任务与进度两栏；窄屏按新建、定时、任务顺序堆叠，无横向溢出。
- 提交、后台 API、权限和独立 `/task/:id` 详情页均未改动。

## 截图

隔离预览数据，桌面 1440×900 与窄屏 390×844；窄屏提交时保留 `DEMO-001` 搜索条件，因此验证并截取了置顶状态。

| 画面 | 桌面 | 窄屏 |
| --- | --- | --- |
| 提交前 | [桌面](desktop-01-before-submit.png) | [窄屏](mobile-01-before-submit.png) |
| 提交后：列表内高亮，无独立卡片/日志 | [桌面](desktop-02-after-submit.png) | [窄屏](mobile-02-after-submit.png)（筛选外置顶） |
| 筛选/分页置顶与清除后去重 | [桌面置顶](desktop-03-pinned-by-filter.png) / [桌面去重](desktop-04-deduped.png) | [窄屏去重](mobile-03-deduped.png) |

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
- `tests/next_workbench_split_browser.cjs`：桌面与窄屏通过；覆盖提交后单行高亮、无独立卡片/自动日志、筛选置顶后去重、分页置顶后去重、reused/stopping 一行提示、日志与扫描详情展开、两栏宽度及窄屏无横向溢出。
- `tests/next_preview_browser.cjs`：桌面与窄屏全部通过（截图流程同步更新为高亮任务行）。
- `tests/next_fnos_scrape_browser.cjs`：桌面与窄屏通过（空状态、后台路径失败、任务分页筛选、提交后日志展开与飞牛联动）。
- 本机没有 `docker` 命令和可用 WSL，未在本机构建镜像；同 SHA 镜像由 main 推送后的 `Docker (fnos bridge)` 工作流在 linux/amd64 构建并打 `sha-<commit>` 标签。生产未部署。
