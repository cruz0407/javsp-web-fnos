# 定时同步编辑器交互修复（2026-12-06）

## 范围与边界

- 协调任务 `task_8207239cb5d7`，dispatch `ctx_d1deb1f6059d`；追加要求：预设加载失败提示/重试。
- 后续任务 `task_79cd29559f4b`，dispatch `ctx_a2aa178bb4de`，计划第7项：立即运行结果使用接口实际原因。
- 基线 `main` `9391f91`（当时工作区 `main` 已前进到 `a04704b`，按任务指定保留 `9391f91` 为基线）；工作分支 `fix/schedule-editor-state`。
- 只改工作台「定时同步」局部：`frontend/src/features/presets/ScheduleSync.tsx`、`schedule.ts`、`frontend/src/style.css`、新增单元/浏览器用例与截图。
- 未改路径筛选、智能/全量刮削按钮、其他工作台区块、后端接口或生产配置；未部署，未发布预览。

## 交互规则

| 场景 | 行为 |
| --- | --- |
| 默认 | 编辑器收起，仅显示规则列表；列表为空时显示「暂无定时同步规则」。 |
| 新建 | 收起状态下点击「新建定时规则」展开空草稿；已展开时重复点击不重置草稿、不重复渲染表单。 |
| 编辑已有规则 | 点击规则行展开编辑器并加载名称、目录、Cron、预设、启停。 |
| 保存成功 | 先刷新列表，再收起编辑器并显示「定时同步规则已保存。」；编辑保存原地更新，不新增重复规则。 |
| 删除成功 | 退出编辑、收起编辑器、刷新列表后显示「定时同步规则已删除。」；规则从列表移除。 |
| 取消 | 收起编辑器、丢弃草稿、保留已有规则与列表。 |
| 预设加载失败 | 编辑器内显示「刮削预设加载失败：<原因>」与「重试」；预设下拉和保存按钮禁用。 |
| 预设为空 | 显示「暂无可用刮削预设，请先在「刮削预设」中创建后再保存定时规则。」；新建与编辑均禁用保存。 |
| 已有规则的预设缺失 | 下拉仍显示保存值并标注「（不可用）」，显示提示，保存禁用，避免盲存。 |
| 重试成功 | 重新拉取预设，恢复已有规则所选预设，保存按钮恢复；提交请求的 `preset_id` 与界面所选一致。 |

保存前额外做了状态守卫：即使通过回车触发提交，预设未就绪也不会发出请求。

### 立即运行反馈

`POST /api/auto-scrape-schedules/{id}/run` 的 `skipped` 只在「上次任务仍在运行」时为真；无符合条件的影片返回 `skipped=false, count=0, message=原因`。页面改为统一按结果生成提示：

| 接口结果 | 页面提示 |
| --- | --- |
| `count=0, skipped=false, message=未发现符合条件的影片，已跳过本次运行` | 显示该原因，不再显示「已创建 0 个任务」 |
| `count=0, skipped=true, message=上一次定时刮削尚未完成，已跳过本次运行` | 显示该跳过原因 |
| `count=3, skipped=false` | 显示「已创建 3 个任务。」 |

三种情况执行后都会 `refetch` 规则列表。`frontend/src/features/presets/schedule.ts` 提供纯函数 `scheduleRunMessage`，并有 node 单测覆盖空原因回退。

## 实际复现（Playwright 路由注入）

隔离预览 `scripts/next_preview.py --empty`，数据目录为临时目录。

1. 预设失败：首次 `/api/presets` 返回 `503 {"detail":"预设存储暂时不可用"}`。
   - 展开新建编辑器后实际显示「刮削预设加载失败：预设存储暂时不可用」和「重试」。
   - 预设下拉、保存按钮均为禁用态；规则数为 0。
2. 重试成功：放行后续 `/api/presets` 请求后点击「重试」。
   - 失败提示消失，下拉恢复并选中 `default`，保存按钮启用。
   - 新建保存请求体 `preset_id` 与界面所选一致；编辑该规则时下拉仍为同一预设。
   - 编辑保存（PUT）请求体 `preset_id` 与界面所选一致，规则数保持 1。
3. 已有规则 + 预设失败（手机 390×844）：规则 `规则B` 展开后显示失败提示、保存禁用；重试后下拉恢复 `default` 并保存成功，请求体一致，页面无横向溢出。
4. 空预设：`/api/presets` 返回 `[]`。
   - 新建编辑器显示空预设提示，保存禁用。
   - 编辑已有规则时下拉保留 `default`（标注不可用）并显示提示，保存禁用。
   - 删除仍可用；删除成功后退出编辑、规则移除、回到空态。
5. 同一 `/api/presets` 也服务于同页「新建刮削」区块；按 URL 模拟失败时该区块同时进入错误态，因此用例将定时同步的提示与断言限定在 `#workbench-schedule` 内。定时同步自己的「重试」只重取本区块预设。
6. 立即运行三种返回依次注入：无符合条件影片、上次运行未完成、成功创建 3 个任务。实际页面分别显示对应原因与数量，均确认触发了一次 `GET /api/auto-scrape-schedules` 刷新，且不存在「已创建 0 个任务」。截图见 [`docs/previews/schedule-editor/`](../previews/schedule-editor/)。

## 验证

| 命令 | 结果 |
| --- | --- |
| `npm --prefix frontend run typecheck` | 通过 |
| `npm --prefix frontend run build` | 通过 |
| `npm --prefix frontend test` | 48 passed（含 `scheduleRunMessage` 4 项） |
| `PYTHON=<python> NEXT_SCHEDULE_EDITOR_SCREENSHOTS=docs/previews/schedule-editor node tests/next_schedule_editor_browser.cjs` | 桌面默认/新建/重复新建/失败→重试/保存/编辑/取消/三种立即运行；手机失败→重试/已有规则/保存/运行原因/布局；桌面空预设新建+编辑+删除，全部通过 |
| `PYTHON=<python> node tests/next_workbench_split_browser.cjs` | 通过（工作台桌面/手机布局、任务详情等既有用例未回归） |

新增用例覆盖：默认收起、空态、新建→输入→重复新建保留草稿、保存请求 `preset_id` 与界面一致、编辑加载、取消保留、删除退出并移除、桌面/手机无横向溢出、预设失败→重试成功、空预设阻止新建与编辑保存、立即运行空/跳过/成功三种提示与刷新。

截图：

| 场景 | 文件 |
| --- | --- |
| 桌面 · 无符合条件影片 | [`desktop-run-empty.png`](../previews/schedule-editor/desktop-run-empty.png) |
| 桌面 · 上次运行未完成 | [`desktop-run-skipped.png`](../previews/schedule-editor/desktop-run-skipped.png) |
| 桌面 · 成功创建 3 个任务 | [`desktop-run-success.png`](../previews/schedule-editor/desktop-run-success.png) |
| 手机 · 无符合条件影片 | [`mobile-run-empty.png`](../previews/schedule-editor/mobile-run-empty.png) |

## 未验证项

- 未在本 worker 内构建或运行同 SHA Docker 镜像；需协调方按本分支最终提交构建并核对镜像 SHA。
- 未合并到 `main`；`main` 当前含其他在途改动，按任务保留独立分支，合并由协调方执行。
- 预设失败与立即运行三种结果通过浏览器路由注入复现，未在真实后端故障/真实任务队列下演练；后端 `/api/presets` 共享给「新建刮削」，真实故障时该区块也会显示自身错误。后端空目录结果已有 `tests/test_task_scans.py` 覆盖。
- 手机验证为 390×844 视口模拟，未在实体设备上测试。
