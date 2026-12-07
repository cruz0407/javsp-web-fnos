# 工作台任务卡压缩（#122）

## 行为

- 标题与状态固定同一行：标题占据剩余宽度，最长两行后截断；状态始终贴右，不被长标题挤到下一行。
- 来源、预设、封面状态、图片进度合并到标题下的一行；桌面单行并排，手机空间不足时自然换行，无横向溢出。
- 重试、取消、重试失败图片与批量选择移入信息行，桌面卡片明显变矮；没有操作的卡片不再渲染空白操作行。
- 保留任务卡统一入口、详情返回与滚动恢复；不恢复「日志 / 影片详情」重复按钮。
- 扫描任务仍显示扫描消息与发现/创建数量；错误与逐张图片进度仍可展开查看。

## 截图

| 内容 | 桌面 1440×900 | 手机 390×844 |
| --- | --- | --- |
| 多状态任务卡列表 | [desktop-00-task-card-list.png](desktop-00-task-card-list.png) | [mobile-00-task-card-list.png](mobile-00-task-card-list.png) |
| 长标题截断与右侧状态 | [desktop-00b-long-title.png](desktop-00b-long-title.png) | [mobile-00b-long-title.png](mobile-00b-long-title.png) |
| 筛选分页后的列表 | [desktop-01-filtered-page.png](desktop-01-filtered-page.png) | — |
| 详情页返回按钮 | [desktop-02-task-detail.png](desktop-02-task-detail.png) | [mobile-01-task-detail.png](mobile-01-task-detail.png) |
| 返回后的筛选/分页/滚动恢复 | [desktop-03-restored.png](desktop-03-restored.png) | [mobile-02-restored.png](mobile-02-restored.png) |

## 高度与一屏条数

| 项目 | 修改前 | 修改后 |
| --- | --- | --- |
| 桌面已完成卡片 | 133px | 61px |
| 桌面长标题卡片 | 133px | 61px |
| 桌面运行中卡片 | 164px | 69px |
| 桌面失败卡片（含重试/错误） | 200px | 95px |
| 桌面扫描卡片 | 133px | 104px |
| 桌面一屏可容纳已完成卡片（列表 560px） | 4 条 | 8 条 |
| 手机已完成卡片 | 133px | 61px |
| 手机长标题卡片 | 175px | 73px |
| 手机运行中卡片 | 164px | 90px |
| 手机失败卡片（含重试/错误） | 200px | 116px |
| 手机一屏可容纳已完成卡片（列表 480px） | 3 条 | 7 条 |

## 验证

- `cd frontend && npm run typecheck`：通过。
- `cd frontend && npm test`：74 passed。
- `cd frontend && npm run build`：通过。
- `PYTHON=python NEXT_TASK_ENTRY_SCREENSHOTS=docs/previews/task-card-compact node tests/next_task_entry_back_browser.cjs`：桌面/手机通过；新增长标题同行/贴右、元信息单行、卡片高度、一屏条数、无横向溢出断言，并复跑点击/返回/筛选/页码/双滚动恢复。
- `PYTHON=python node tests/next_workbench_split_browser.cjs`：桌面/手机通过。
- `PYTHON=python node tests/next_preview_browser.cjs`：桌面/手机通过。
- `cd frontend && PYTHON=python node tests/batch-retry/browser.mjs`：桌面/手机通过。
- `PYTHON=python node tests/next_fnos_scrape_browser.cjs`：桌面/手机通过；把依赖旧「日志」按钮的步骤改为任务卡统一入口。

## 未验证

- 生产环境部署与真机 FNOS 未执行。
- 截图为 Playwright 自动生成，未做额外的人工视觉审美复核；布局通过 DOM 几何断言验证。
