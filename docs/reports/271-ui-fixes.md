# 271 · 270 UI 审计修复（非下载范围）

基线 `b7ea49b4`，工作分支 `cruz0407/fix271-ui`。本轮只修改整理任务详情、预设编辑器及对应前端测试；未修改 `frontend/src/features/downloads/**`、`go/internal/**`、`go/internal/dlmgr/**`、`javsp_web/**`。未登录真实服务、未使用真实数据、未 push/部署。

## 1. P1 #2 · 任务详情把全部跳过报成重试成功

- 原因：`TaskInspector.tsx` 调用 `POST /api/tasks/retry-batch` 后丢弃响应，无条件提示“已提交重试，新的扫描任务会出现在列表中。”；同一文件 `GapBatchDetail` 对全跳过的回包提示“部分子任务未重试”，仍不准确。202 响应本身不代表 `tasks` 非零（`go/internal/taskscan/retry.go` 会逐条放入 `skipped`）。
- 修复：
  - `frontend/src/features/scrape/model.ts:59` 的 `singleRetryMessage` 改为仅当 `tasks.length`（或 `count > 0`）时报告已提交；`skipped` 命中当前 ID 或全跳过时显示 `重试未提交：<原因>`；补预览/补简介等修复子任务返回 `task_type !== 'scan'` 时使用“新任务”措辞，不再承诺新的扫描任务。
  - `frontend/src/features/scrape/model.ts:74` 新增 `batchRetryMessage`，区分全部跳过、部分成功、全部成功和零结果。
  - `frontend/src/organize/TaskInspector.tsx:409` 使用 `post<BatchRetryResult>` 与 `singleRetryMessage`，仅在 `result.tasks?.length` 时触发 `refreshRecords()`。
  - `frontend/src/organize/TaskInspector.tsx:284` `GapBatchDetail` 复用 `batchRetryMessage`。
- 测试：
  - `frontend/tests/scrape.test.ts:94` 单条跳过/成功/修复子任务/空结果；`frontend/tests/scrape.test.ts:107` 批量全部跳过/部分/全部/空结果。
  - `frontend/tests/ui271.browser.mjs` 在桌面 1440×900 与移动 390×844 浏览器中 mock 202 `count:0, skipped:[{id:'demo', reason:'历史记录缺少输入路径'}]`，断言显示未提交原因且不出现成功提示；随后返回补预览任务，断言显示“新任务”而非“新的扫描任务”。
  - 先在旧源码上运行 `node tests/ui271.browser.mjs`，在等待“重试未提交：历史记录缺少输入路径”处失败（复现原缺陷）；恢复修复后通过。

## 2. P2 #3 · 预设保存迟到响应覆盖新草稿

- 原因：`Presets.save()` 保存期间不锁定名称与表单，响应后无条件 `setName(saved.name)` 等回填；随后 `query.refetch()` 更新 `preset.updated_at` 触发加载 effect，也会再次用已保存内容覆盖草稿。
- 修复：
  - `frontend/src/features/presets/model.ts:583` 新增 `canSyncPresetDraft`，预设重新加载仅在切换到不同预设或当前无脏草稿时允许覆盖编辑器。
  - `frontend/src/features/presets/model.ts:593` 新增 `saveDraftOutcome`，按编辑器上下文代次和草稿版本判定 `apply` / `keep-draft` / `keep-context`。
  - `frontend/src/features/presets/Presets.tsx:100` 起维护 `draftVersion`、`contextVersion`、`dirtyRef`/`dirty`；名称、并发、字段、YAML、媒体分类及模式切换均递增草稿版本。
  - `frontend/src/features/presets/Presets.tsx:82` 加载 effect 遵守 `canSyncPresetDraft`，脏草稿不会被 refetch 覆盖。
  - `frontend/src/features/presets/Presets.tsx:294` 保存返回后比较保存前版本：有更新草稿时保留当前输入、标记“有未保存的更改。”并提示“预设已保存，但保存期间继续编辑了草稿；当前草稿尚未保存，请再次保存。”；保存期间禁用预设列表与新建按钮（`Presets.tsx:361`、`Presets.tsx:365`），编辑器本身仍可继续编辑。
  - `frontend/src/features/presets/Presets.tsx:383` 显示未保存标记。
- 测试：
  - `frontend/tests/presets.test.ts:181` 覆盖保存结果判定；`frontend/tests/presets.test.ts:188` 覆盖 refetch 替换条件。
  - `frontend/tests/ui271.browser.mjs` 模拟 PUT 延迟 1500ms：提交 `Saved` 后立即改名 `Later`，断言响应返回及 refetch 后输入仍为 `Later`、显示未保存标记和提示；再次保存后持久化 `Later` 且标记清除。桌面与移动视口均通过。

## 3. 270 报告其他 UI 发现

- P1 #1（磁力解析输入替换/选择错配）、P2 #4（跨卡片解锁首条作业）、P3 #5（下载设置无权限点击“刷新下载”请求 `GET /null`）均位于下载页面/下载功能，按任务边界留给下载 worker；本轮未改 `frontend/src/features/downloads/**` 或 `frontend/src/pages/Downloads.tsx`。
- 270 报告中已通过的键盘、错误宽度、空态等项目未改动；相关组件没有回归变更。

## 4. 验证记录

在本 worktree 执行（Node 24.16.0，Chromium headless）：

- `npm --prefix frontend ci --offline --no-audit --no-fund`：本 worktree 安装 80 包（原无 `node_modules`）。
- `npm --prefix frontend test`：272/272 通过（原 269 + 新增 3 项）。
- `npx --prefix frontend tsc --noEmit`（等价在 `frontend` 执行 `npx tsc --noEmit`）：通过。
- `node tests/ui271.browser.mjs`：桌面与移动两个视口通过（Vite 内存构建 + Playwright route mock，无真实后端）。
- `PYTHON=python node tests/batch-retry/browser.mjs`：桌面、移动及权限断言通过（本机环境变量 `PYTHON` 指向不存在的 venv，首次直接运行 spawn 失败；指定可用 Python 后首次运行移动端“清除后计数”断言偶发失败，复跑全部通过，与本轮改动无直接关系）。
- `git diff --stat` 仅包含本报告列出的前端文件；未运行依赖真实后端的 `next_task_workflow_browser.cjs`、`next_preset_editor_browser.cjs` 及完整集成套件。

## 5. 未验证 / 后续

- 未验证真实后端持久化、真实网络延迟和真实浏览器触控；所有 API 行为按 `go/internal/taskscan` 契约 mock。
- 未新增后端接口或修改 Go 代码；需要后端配合的行为（retry-batch 的 `tasks/count/skipped` 契约）已按现有实现使用，无需额外 hunk。
- 下载相关三项需由下载 worker 的提交覆盖；本分支未触碰其文件，避免冲突。
- 未 push、未部署、未访问生产 NAS、真实库或凭据。
