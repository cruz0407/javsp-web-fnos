# 路线 D：React 页面与视觉一致性 P1

基线 `8e8f31b3c7190a0b9b9fdeb6f41812ea8786b80b`；工作分支 `feat/integration-D-ui`（本地 worktree 分支名 `cruz0407/integration-D`）。

## 提交

| 顺序 | SHA | 内容 |
|---|---|---|
| 1 | `880fafb77fb6c7a572b79d6d3bbce2dc76440a7c` | 仅扩展 `tests/next_workbench_split_browser.cjs` |
| 2 | `dcf0a8fbf449fabe55e90b993452514d47485693` | 导航单表、Organize 收敛；附带 `shots-D/before.log`、`shots-D/after.log` 测试输出 |

## 改动文件

- `frontend/src/pages/scrape-tabs.ts`（新增）：`ScrapeTab` 表，涵盖 `path/tab/label/content/admin/nav/detail`；`tabHref`、`navTabs`、`requestedTab`、`activeTab`。
- `frontend/src/pages/ScrapeChrome.tsx`：导航渲染、活动态与管理员过滤改为读同一张表；`aria-label="刮削模块"` 与链接文案不变。
- `frontend/src/pages/Workbench.tsx`：删除本地 `adminOnly` 映射；`?tab=health` 渲染渠道健康、`?tab=presets`/`?tab=crawlers` 跳转、`?tab=automation` 对非管理员显示 `权限不足` 均由表中 `content/admin/detail` 决定。
- `frontend/src/pages/Organize.tsx`：只保留 `task/:id` 详情；删除 `taskView` 参数、`OrganizeForm` 新建分支、`code` 预填提示、`location.state.submission` 提示；返回工作台、整理记录、`SyncPanel`、封面编辑器保持原布局。
- `tests/next_workbench_split_browser.cjs`：+197 行，见“浏览器验证”。

未改 `frontend/src/main.tsx`、全局 CSS、`ui.tsx`、`types.ts`、`features/fnos/**`、`pages/FnosBridge.tsx`。

## `main.tsx` 待同步点（整合者执行）

`Organize` 现在不接受props，两处调用需要去掉 `taskView`：

1. `frontend/src/main.tsx:164`
   `- <Route path="task/:id" element={<Organize taskView />} />`
   `+ <Route path="task/:id" element={<Organize />} />`
2. `frontend/tests/fnos-scrape-preview.tsx:38`（预览壳，同样注册路由）
   `- <Route path="/task/:id" element={<Organize taskView />} />`
   `+ <Route path="/task/:id" element={<Organize />} />`

证据：在本地临时改这两行后 `npm --prefix frontend run typecheck` 退出码 0；两文件已还原。仅本分支保留上述两行时，typecheck 只报这两处 `Property 'taskView' does not exist`。

## 动态引用检查

`git grep -n "Organize"`：`Organize` 组件只有 `main.tsx:16,164` 与 `frontend/tests/fnos-scrape-preview.tsx:38` 两个消费者；`/organize` 链接来自 `Library.tsx:103`、`LibraryResults.tsx:92`、`ui.tsx:135`、`Subscriptions.tsx:83`（`/organize?code=…`）、`FilmDetail.tsx:221` 与 `TaskInspector.tsx:528`（`/organize/{id}`），全部由 `main.tsx` 的 `organize/:id?` 路由交给 `Workbench`。`location.state.submission` 无写入方；`workbench` 快照由 `Scrape.tsx:196` 写入、`scrape-tabs` 之外的 `workbenchSnapshot` 读取保持不变。`/task/:id` 仅由 `ui.taskRoute` 生成。

## 导航与权限（单表结果）

| key | 入口 | content | 管理员 | 导航可见 |
|---|---|---|---|---|
| workspace | `/scrape` | workspace | 否 | 是 |
| health | `/scrape?tab=health` | health | 否 | 是 |
| presets | `/presets` | link | 否 | 是 |
| crawlers | `/crawlers` | link | 是 | 是 |
| automation | `/scrape?tab=automation` | workspace，非管理员显示“只有管理员可以维护定时同步。” | 是 | 否 |

`activeTab` 对未知 tab（`tasks`、`automation`、空值）仍落到“工作台”，与改前行为一致；`?tab=presets`/`?tab=crawlers` 仍 302 式跳转到独立入口，刮削预设与资料来源保持独立页面。

## CSS 重叠清单

解析三份样式（去注释后规则块）：`scrape.css` 56 条、`workbench.css` 38 条、`next-workspace.css` 38 条。按“同一选择器 + 同一媒体条件”跨文件比较，重叠数为 **0**；三份文件共 144 个仅出现在单一文件的顶层选择器键，没有可合并的重复声明。因此本路未改任何 CSS（全局 CSS 不在本路范围）。

媒体条件分布：

- `scrape.css`：`max-width: 400px`、`max-width: 700px`
- `workbench.css`：`max-width: 700px`、`min-width: 1100px`、`min-width: 1200px`
- `next-workspace.css`：`max-width: 1180px`、`max-width: 1100px`、`max-width: 700px`

同一媒体条件（`max-width:700px`）下三份文件的选择器互不相同。

### 已证明无消费者的旧布局声明（未删除，仅报告）

`workbench.css` 中以下 class 在 `frontend/src`、`frontend/tests` 均无引用（`git grep` 逐项确认）：`workbench-page`、`workbench-section`、`workbench-section-head`、`workbench-step`、`workbench-form`、`workbench-tasks-layout`、`workbench-task-list`、`has-schedule`、`has-feedback`、`has-detail`；`.workbench-task-detail` 只有同名 `id`（`TaskLogPanel.tsx:27`），class 选择器同样无匹配。对应 `@media (min-width:1100px)` 整块与 `min-width:1200px` 中除 `.task-log` 外的布局规则均属旧工作台。建议整合者在合入后单独删除，本次未动以免越出“只报告重叠声明”的范围。

### 统一建议（报告项，未实施）

- 标题：页面级 `h1` 已由 `style.css` 的 `clamp(25px,2.1vw,32px)` 与 `.page-heading` 统一；区块标题并存 `h2` 17px、`.section-heading h2` 与旧 `.workbench-section-head h2` 20px/18px，删除旧规则后只剩 17px，无需再造一套。
- 主次按钮：全局 `.button` 38px/13px + `.button.primary`；工作台内存在 26/28/33/34px 的紧凑变体（`.scrape-task-actions`、`.scrape-title-row`、`.scrape-selection`、`.scrape-filter-row`）。建议保留列表内 26–28px、工具栏 34px 两档，写入命名变量而不是继续按容器覆写。
- 状态色：成功/失败/警告目前分别由 `.chip.warning`（`--accent` + `#6b4139`）、`.scrape-batch-result.is-warning`（同色边框 + `--selected`）、`.scrape-plan-progress .is-warning`（`--accent`）表达；与渠道健康的 `#9fe0b8/#f2c486/var(--danger)` 并存。建议状态色收敛到 `--ok/--warn/--danger` 三个变量，工作台警告用 `--warn`，不要再以 accent 兼作警告。
- 焦点：全局 `:focus-visible` 2px accent + 3px offset；`.scrape-task-entry:focus-visible` 为 -2px 内描边（覆盖层需要）。两者语义不同，建议保留并注释，不要合并。
- 空态：全局 `.state` 44px 图标 + 44/16 内边距；`.panel` 内空态沿用。工作台“暂无刮削任务/没有符合条件的任务”已走该组件，无重复实现。
- 间距：`.scrape-workspace` 20px（≤1180px 16px）、左右列 18px（≤1100px 16px）、任务列表 6px、面板内 12px。建议把这四档写成工作台局部变量；本次未改。

## 验证

环境：Node 24.16.0、npm 11.17.0、Python 3.12.10、Windows；`npm --prefix frontend ci`（80 包）。预览：`python scripts/next_preview.py --port 18996 --task-detail`（隔离临时夹具；`PYTHON=python` 覆盖本机残留的 `PYTHON` 变量）。

基线（`8e8f31b`）：

- `npm --prefix frontend run typecheck` → 通过。
- `npm --prefix frontend test` → `tests 99 / pass 99 / fail 0`。
- `npm --prefix frontend run build` → 通过（`app.js` 323.92 kB）。
- 扩展前 `tests/next_workbench_split_browser.cjs` → desktop/mobile 全通过。
- 扩展后（仍为基线代码）→ 全部通过，日志 `docs/superpowers/reports/2026-12-13-integration/shots-D/before.log`。

改后：

- `npm --prefix frontend test` → 99/99；`npm --prefix frontend run build` → 通过（`app.js` 324.00 kB）。
- `npm --prefix frontend run typecheck` → 仅 `main.tsx:164`、`frontend/tests/fnos-scrape-preview.tsx:38` 两处 `taskView` 报错；临时同步这两行后 0 错误（已还原，见上节）。
- `tests/next_workbench_split_browser.cjs` → desktop/mobile/320 全通过，日志 `shots-D/after.log`。

新增浏览器断言（`tests/next_workbench_split_browser.cjs`）：

- 旧 hash：`#/health` 落到 `#/scrape?tab=health` 且“渠道健康”tab 为 `aria-current=page`；`#/scrape?tab=tasks` 回到工作台；`#/organize/preview-001` 仍带出源路径（原有断言）。
- 带 code：`#/organize?code=DEMO-001`、`#/scrape?code=DEMO-001` 只显示“待整理影片”提示，源路径为空、智能刮削禁用。
- 权限不足：拦截 `/api/auth/me` 为 `operator` 后 `?tab=automation` 显示“权限不足/只有管理员可以维护定时同步。”，不渲染表单，导航不出现“资料来源”。
- 任务返回：点卡片进详情、返回后回到 `#/scrape` 且列表在（原有断言）；键盘 Enter 打开详情后同样返回。
- 刷新：工作台源路径刷新保留（原有）；任务详情 `#/task/preview-001` 刷新后标题、封面与 `none` 滤镜保持（320 段）。
- 空列表：mock 空页后显示“暂无刮削任务”、0 条任务、指标为 0。
- 跨页选择：mock 39 条/当前页 12 条，全选 39 后取消 1 条，按钮显示“批量重试（38）”，提交体恰为 38 个 id 且不含被取消的 `bulk-01`。
- 隐藏暂停：可见时 3 秒内至少一次 `/api/tasks?view=all` 轮询；`document.visibilityState` 置 `hidden` 并派发 `visibilitychange` 后 3 秒 0 次；恢复后立即补拉一次。
- 键盘：连续 Tab 可达 `.scrape-task-entry`，焦点环 `solid 2px`，Enter 打开任务。
- 扫描无封面请求：扫描详情打开后 300ms 内 `/api/tasks/preview-scan/cover` 请求数为 0。
- 视口：1440/390/320 的工作台长路径、320 的详情与隐私均 `scrollWidth` 不超视口；320 首屏 `color-scheme: dark`、根背景 `rgb(35,34,34)`；隐私模式滤镜 `blur(18px)`，关闭后 `none`。

截图（未提交，保留在工作区）：

- 基线：`docs/superpowers/reports/2026-12-13-integration/shots-D/before/`（38 张）
- 改后：`docs/superpowers/reports/2026-12-13-integration/shots-D/after/`（38 张）
- 重点：`desktop-20-tab-health.png`、`desktop-21-code-prefill.png`、`desktop-22-operator-gate.png`、`desktop-23-long-path.png`、`desktop-24-keyboard-focus.png`、`desktop-25-empty-list.png`、`desktop-26-selection-38.png`、`mobile-20-long-path.png`、`narrow-01-workbench.png`、`narrow-02-long-path.png`、`narrow-03-detail-privacy.png`。

像素比较说明：合成封面与任务耗时/状态文本每轮不同，两次基线运行之间 19 张截图已有逐像素差异（最大 90 万像素），故不能把跨运行像素差当作回归依据；布局以断言（两列起点、堆叠顺序、`scrollWidth`、焦点环、滤镜）为准。改后未观察到结构性位移或新增溢出。

## 未验证项

- 仅有深色主题（`style.css` 固定 `color-scheme: dark`），无亮色主题可对比。
- 真机移动浏览器、Safari/Firefox、系统 200% 缩放与真实超长 Windows 路径未跑；320/390 为 Chromium headless。
- 隐藏标签暂停通过覆盖 `document.visibilityState` 验证客户端行为，不是真实最小化窗口。
- `frontend/tests/fnos-scrape-preview.tsx` 的 `taskView` 同步未由本路提交，需整合者或 E 路处理。

## 撤销办法

- 整体：`git revert dcf0a8f 880fafb`（后提交先 revert），或把分支指回 `8e8f31b`。
- 仅导航表：`git revert dcf0a8f`，同时恢复 `main.tsx`/预览壳中的 `taskView`。
- 仅测试：`git revert 880fafb`。
- 本路未改 CSS、依赖、CI 与路由注册；撤销不涉及数据迁移。