# 新建刮削：路径记忆、智能/全量按钮与混合目录筛选

工作台的「新建刮削」保留源路径、预设和原地任务进度，移除「指定文件清单」与「智能增量」勾选。源路径在路径选择器确认或提交成功后记入 `localStorage`，刷新后自动带出；旧任务仍会带入原路径与预设。`POST /api/tasks` 继续接收 `skip_scraped` 和后端 `input_files` 字段，本次只移除前端入口。

## 行为

- **智能刮削**：提交 `skip_scraped=true`，不弹确认；保留已完成资料，只补全缺失项。
- **全量刮削**：提交 `skip_scraped=false`，先显示源路径、预设和覆盖策略确认；确认后只发送一次请求。后台 `review_guard` 保持不变，命中待检查/暂缓项时在创建子任务前终止扫描。
- 按钮在源路径为空、没有可用预设或提交中禁用；连续点击由 mutation 状态和提交锁挡住，不产生第二次 `POST /api/tasks`。
- 目标路径预览读取 `/api/presets` 的 `form_values.summarizer`：`move_files=false`（目标就是源目录）或模板与源路径完全相同时隐藏整块；预设写到其他目录时只显示一行目录模板；缺少模板不显示占位文案。
- 路径浏览器的「只看未刮削」按目录直属视频统计。仍有未刮削视频的混合目录保留，已全部刮削或没有视频的目录隐藏，视频行按有效 NFO 隐藏；筛选后列表和「N 项」计数同步更新，进入子目录、返回上级、刷新和取消勾选都保留正确状态。
- 「只选视频文件」模式的空目录提示改为「此文件夹没有视频文件，请返回上一级或更换目录」，按钮显示「选择视频文件」而不是「选择当前文件夹」；只有子目录时额外提示进入子文件夹/返回上一级/更换目录。含视频目录仍可直接选择文件，取消不提交。

## 截图

桌面 1440×900、窄屏 390×844，隔离预览数据。

| 画面 | 桌面 | 窄屏 |
| --- | --- | --- |
| 新建刮削两按钮与目标路径 | [桌面](desktop-01-before-submit.png) | [窄屏](mobile-01-before-submit.png) |
| 全量刮削确认 | [桌面](desktop-17-full-confirm.png) | — |
| 全量提交后留在工作台 | [桌面](desktop-18-full-submitted.png) | — |
| 「只看未刮削」隐藏已刮削目录、保留混合目录 | [桌面](desktop-path-picker-filter.png) | [窄屏](mobile-path-picker-filter.png) |
| 只选视频：空目录提示 | [桌面](desktop-path-file-empty.png) | [窄屏](mobile-path-file-empty.png) |
| 只选视频：只有子目录 | [桌面](desktop-path-file-subdirs.png) | — |

完整的智能提交、筛选置顶、分页去重、日志、扫描/影片详情、隐私、停止/重试已纳入工作台回归断言；本目录只保留与本次变更相关的截图。

## 验证

```sh
npm --prefix frontend run typecheck
npm --prefix frontend run test
npm --prefix frontend run build
python -m pytest tests/test_path_browse.py tests/test_scrape_status.py
PYTHON=python NEXT_SCREENSHOTS=docs/previews/next-scrape-smart-full node tests/next_path_picker_browser.cjs
PYTHON=python NEXT_WORKBENCH_SCAN_SCREENSHOTS=docs/previews/next-scrape-smart-full node tests/next_workbench_split_browser.cjs
PYTHON=python node tests/next_preview_browser.cjs
PYTHON=python node tests/next_fnos_scrape_browser.cjs
node tests/next_path_file_mode_browser.cjs
```

结果：TypeScript 类型检查通过；前端 46 项测试通过；Vite build 通过；路径浏览、刮削状态与任务提交 73 项 Python 测试通过；路径选择器、只选视频模式、工作台桌面/窄屏、总预览与飞牛隔离夹具浏览器回归通过。桌面与窄屏都断言同一目录的智能/全量请求分别携带 `skip_scraped=true/false`、全量确认前不发请求、确认后只发一次、URL 留在 `#/scrape`、刷新恢复源路径、旧任务带路径、空路径/预设缺失禁用、无文件清单/旧勾选，以及目标预览条件。

本机没有 `docker` 命令和 WSL，无法在本工作区构建同 SHA 镜像；与既有工作台特性一致，待 `main` 推送后由 Docker 工作流按同一提交构建 `sha-<commit>`，不部署生产。
