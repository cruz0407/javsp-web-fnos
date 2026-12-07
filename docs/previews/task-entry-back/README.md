# 任务入口简化与详情返回

## 行为

- 工作台任务卡只保留统一入口：点击卡片主体进入 `/task/:id` 现有详情页。
- 卡片上移除「日志」「影片详情/详细结果」按钮；日志、来源、封面、剧照仍在详情页查看。
- 停止/取消、重试、重试失败图片等任务状态操作保留在卡片上。
- 详情页顶部「返回整理与刮削」回到工作台：
  - 从工作台进入时恢复搜索、状态筛选、页码、页面滚动和任务列表内部滚动。
  - 直接打开详情链接时回到工作台默认第一页，不虚构筛选状态。

## 截图

| 内容 | 桌面 1440×900 | 手机 390×844 |
| --- | --- | --- |
| 筛选与分页后的工作台 | [desktop-01-filtered-page.png](desktop-01-filtered-page.png) | — |
| 详情页返回按钮 | [desktop-02-task-detail.png](desktop-02-task-detail.png) | [mobile-01-task-detail.png](mobile-01-task-detail.png) |
| 返回后的筛选/分页/滚动恢复 | [desktop-03-restored.png](desktop-03-restored.png) | [mobile-02-restored.png](mobile-02-restored.png) |

## 验证

- `cd frontend && npm run typecheck`：通过。
- `cd frontend && npm test`：73 passed。
- `cd frontend && npm run build`：通过。
- `PYTHON=python node tests/next_task_entry_back_browser.cjs`：桌面/手机通过（卡片入口、返回、搜索/状态/页码/双滚动恢复、直接链接、键盘、日志）。
- `PYTHON=python node tests/next_workbench_split_browser.cjs`：桌面/手机通过。
- `PYTHON=python node tests/next_preview_browser.cjs`：桌面/手机通过。
- `cd frontend && PYTHON=python node tests/batch-retry/browser.mjs`：桌面/手机通过。

## 未验证

- 生产环境部署与真机 FNOS 未执行。
- 与 #119 共用的图片取图来源逻辑未改动。
