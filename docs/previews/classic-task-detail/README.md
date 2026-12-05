# 经典功能 / Next 视觉 刮削工作台预览

## 布局

- 顶部保持 Next 页头与「工作台 / 刮削预设 / 资料来源」按钮栏。
- 桌面两栏：
  - 左栏上方「新建刮削」Next 表单，下方紧接「定时同步」。
  - 右栏「任务与进度」：扫描进度、搜索/筛选/分页、实时日志面板、来源结果、影片详情弹窗（封面/剧照灯箱）、停止/重试、列表切换。
- 手机按「新建刮削 → 定时同步 → 任务与进度」堆叠；1440 与 390 均无横向溢出。
- 经典功能保留，但不再使用浅色经典页头、经典侧栏或经典样式。

## 直链（本机免登录）

- 工作台：<http://127.0.0.1:18132/#/scrape>
- 直接打开影片详情：在工作台搜索 `DEMO-001`，点任务行「影片详情」。
- 定时同步已放在左栏下方，不再占用顶部标签。

## 截图

| 内容 | 桌面 1440×900 | 手机 390×844 |
| --- | --- | --- |
| 完整工作台 | [next/desktop-workspace.png](next/desktop-workspace.png) | [next/mobile-workspace.png](next/mobile-workspace.png) |
| 影片详情弹窗 | [next/desktop-detail-modal.png](next/desktop-detail-modal.png) | [next/mobile-detail-modal.png](next/mobile-detail-modal.png) |
| 实时日志面板 | [next/desktop-log-panel.png](next/desktop-log-panel.png) | — |

## 源码

- `frontend/src/pages/Workbench.tsx`：两栏工作台、左栏表单/定时同步、右栏任务、详情弹窗。
- `frontend/src/pages/Scrape.tsx`：Next 任务队列、扫描进度、日志/影片详情入口、停止/重试。
- `frontend/src/features/scrape/TaskLogPanel.tsx`：Next 实时日志面板。
- `frontend/src/organize/TaskInspector.tsx`：Next 影片详情内容（封面、来源结果、失败原因、剧照灯箱、日志）。
- `frontend/src/organize/OrganizeForm.tsx`：Next 新建刮削表单（新增 `plain` 以嵌入面板）。
- `frontend/src/features/scrape/next-workspace.css`：两栏/移动堆叠、任务列表限高、详情弹窗尺寸。
- 经典时期新增的 `GET /api/tasks/{id}/children` 保留。

## 验证

- `cd frontend && npm run typecheck`：通过。
- `cd frontend && npm run build`：通过。
- `python -m pytest -q tests/test_task_store.py tests/test_task_scans.py tests/test_cover_progress.py tests/test_placeholder_artwork.py`：112 passed，12 subtests passed。
- `next_preview_browser.cjs`：桌面/手机通过。
- `next_workbench_split_browser.cjs`：桌面/手机通过（两栏布局、左栏定时同步、日志、详情/剧照、停止/重试、直接提交、移动堆叠与无横向溢出）。
- 截图流程验证：封面与 3 张剧照 `naturalWidth > 0`；详情弹窗和剧照灯箱可用；桌面/手机 `scrollWidth === viewport width`。

## 尚未覆盖

- 顶部现在只有「工作台 / 刮削预设 / 资料来源」三项；原来的自动化规则独立入口已合并为左栏「定时同步」。
- 详情弹窗内容复用现有 Next 任务详情组件；日志面板在右栏任务列表之后，点击「日志」会自动滚动到该面板。
- 未提交、未 push、未合并 main/Docker。
