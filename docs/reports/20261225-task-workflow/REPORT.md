# 主任务详情 workflow 风格阶段流程图（2026-12-25）

基线：`cruz0407/javsp-web-fnos` 的 `origin/main @ dcdbd302`（含 257 单任务内部预览与 256 艺术版本统一），独立工作区 `workflow-ui`。仅修改本地仓库，未 push、未部署、未触碰真实媒体库/凭据。

## 节点模型

后端 `go/internal/tasks/workflow.go` 在任务详情阶段生成 `workflow`（版本 1），数据只来自详情路径已加载的任务字段、`progress` 和预览装饰字段，不读取日志正文/文件、不增加网络请求：

- `scrape`（主刮削任务，含 257 内部预览）：
  `identify 识别影片 → metadata 元数据抓取 → [images 图片下载 || preview 预览抽帧] → organize 整理输出 → complete 完成入库`
  - 并行组 `media`：`images` 与 `preview` 由 `groups[{id:"media",nodes:["images","preview"]}]` 与节点 `group:"media"` 标记，前端按 split/join 绘制。
  - `metadata` 状态来自 `crawlers` / `stages.concurrent` / `stages.summary` / `metadata`；`images` 来自 `images.cover_status/fanart_*`、`stages.images`、`images.errors` 与 `image_retry_available`；`preview` 来自详情已有的 `preview_status/frames_done/frames_total/preview_columns/preview_error/preview_stage/preview_gap`；`organize` 来自 `progress.output`、`file_organizer`、`nfo_status`、`progress.subtitles`；`complete` 来自任务状态。
  - 状态枚举：`pending | running | done | failed | skipped | cancelled`；失败节点带 `error`/`errors`/`retryable`；预览节点带 `frames_done/frames_total/columns`；节点可带 `progress{done,total,percent}`。
- 辅助影片任务（257 单任务内预览并行）：
  - `copy`：`读取影片 → [补抓简介 || 预览抽帧] → 完成`（`progress.copy` 状态/尝试摘要）。
  - `artwork_repair`：`读取影片 → [补齐图片 || 预览抽帧] → 完成`；带 `copy_gap` 时按真实顺序为 `读取影片 → 补齐图片 → [补抓简介 || 预览抽帧] → 完成`。
  - `actor_backfill`：`读取影片 → [补录演员 || 预览抽帧] → 完成`（`actor_backfill` 字段）。
  - `preview`（旧任务类型）：`读取影片 → 预览抽帧 → 完成`。
- 降级：
  - 旧 scrape 任务无结构化阶段字段时降级为线性 `识别影片 → 处理影片 → 完成`（`kind:"legacy"`），仅按任务状态标记，不伪造失败节点/并行组。
  - 老 copy/artwork/actor 任务无 `preview_gap` 且预览状态为 `missing` 时不显示预览分支（不伪造并行组）。
  - `scan`/`gap`/`media` 不返回 `workflow`。
- 前端 `frontend/src/organize/workflow.ts` 优先消费后端 `task.workflow`（`normalizeWorkflow` 校验）；缺失时用同一套结构化字段推导（兼容 Python 预览服务/旧缓存），不解析日志。

## 前端渲染

- 组件 `TaskWorkflow.tsx` 插入主任务详情头部与影片预览之间（`TaskInspector.tsx`），scan/gap 不渲染。
- 桌面横向流程、移动端纵向流程；并行组在桌面为上下分支 + 分叉/汇合连线（SVG），移动端为左右分支 + 纵向分叉/汇合，无横向溢出。
- 节点使用图标 + 文本状态（不依赖颜色）；运行节点 `aria-current="step"` 并带轻微脉冲/旋转动画，`prefers-reduced-motion` 下关闭；`<ol>` 主流程与嵌套 `<ol>` 并行分支、`aria-label`、`aria-expanded` 详情面板。
- 悬停 `title` 与点击/键盘展开面板显示结果、计数、帧进度、时间、错误摘要；失败图片节点在面板内触发既有重试图片接口，失败任务仍保留既有“重试任务”入口，预览失败提示使用下方“影片预览”的重新生成入口。
- 不引入图表库；点击节点不发起任何网络请求，已完成任务不会因流程图额外轮询详情。

## 改动文件

- `go/internal/tasks/workflow.go`（新增）：workflow 投影与状态映射。
- `go/internal/tasks/workflow_test.go`（新增）：阶段/并行/失败/跳过/取消/旧任务降级/预览帧/无副作用单测。
- `go/internal/wire/app.go`：详情装饰串联 `decorateDetailPreview` + `decorateDetailWorkflow`。
- `go/internal/wire/app_test.go`：详情响应断言 `workflow`。
- `frontend/src/organize/workflow.ts`（新增）：类型、校验、推导、stage 折叠、ARIA 文本。
- `frontend/src/organize/TaskWorkflow.tsx`（新增）：流程图组件与详情面板。
- `frontend/src/organize/workflow.css`（新增）：桌面横向/移动纵向、并行连线、状态与动效样式。
- `frontend/src/organize/TaskInspector.tsx`：主任务详情接入流程图及既有重试回调。
- `frontend/src/types.ts`：补充 `workflow`、`preview_gap`、`copy_gap`、`actor_backfill`、`started_at`、`progress.stages/subtitles` 等字段类型。
- `frontend/tests/task-workflow.test.ts`（新增）：状态映射/并行折叠/旧任务降级/无障碍标签单测。
- `tests/next_task_workflow_browser.cjs`（新增）：Playwright 桌面/移动端、运行高亮、并行分支、失败展开重试、完成状态、无额外请求、reduced-motion、scan 不显示。
- `docs/reports/20261225-task-workflow/shots/*.png`：截图。

## 验证命令与结果

- `go test ./internal/tasks ./internal/taskscan ./internal/wire -count=1` → 三个包全部 `ok`（tasks 25.0s、taskscan 9.9s、wire 18.3s）。
- `frontend: npm run typecheck` → 通过。
- `frontend: npm test` → 252 tests, 252 pass, 0 fail。
- `frontend: npm run build` → 构建成功（`javsp_web/web/assets/next/`）。
- `PYTHON= NEXT_TASK_WORKFLOW_SCREENSHOTS=docs/reports/20261225-task-workflow/shots node tests/next_task_workflow_browser.cjs` → `task workflow browser checks passed`。
  - 验证桌面横向顺序/并行上下分支、移动端纵向/左右分支与无横向溢出、运行节点 `aria-current=step` 与动画、并行组 `aria-label`、点击节点 0 请求、完成任务详情 900ms 内 1 次详情请求、失败节点错误摘要/详情/既有重试接口调用 1 次、既有“重试任务”可见、后端 `workflow` 负载直出、`prefers-reduced-motion` 动画为 `none`、scan 详情无流程图。
- 回归：`node tests/next_smart_copy_browser.cjs`、`node tests/next_smart_gap_browser.cjs`、`node tests/next_task_cover_scope_browser.cjs` 通过。
- 说明：本地运行 `tests/next_task_entry_back_browser.cjs` 在移动端任务卡片高度断言（82px > 70px）失败、`tests/next_workbench_split_browser.cjs` 在详情封面自然尺寸（360x514 vs 420x600）失败；两者位于本次未修改的列表卡片/图片解码路径，与流程图改动无关，未作为本次阻断项。

## 截图

- `docs/reports/20261225-task-workflow/shots/desktop-completed-workflow.png`
- `docs/reports/20261225-task-workflow/shots/desktop-running-workflow.png`
- `docs/reports/20261225-task-workflow/shots/desktop-structured-workflow.png`
- `docs/reports/20261225-task-workflow/shots/desktop-failed-workflow.png`
- `docs/reports/20261225-task-workflow/shots/mobile-failed-workflow.png`

## 未验证/边界

- 未在真实 NAS/生产 Docker 或真实主任务运行中端到端验证；前端浏览器测试使用仓库既有 `scripts/next_preview.py` 夹具 + 路由注入（后端结构化 `workflow` 形状由 Go 单测/集成测试覆盖，夹具通过推导路径覆盖旧响应兼容）。
- 未能用完整本地 Go 服务 + 真实任务跑浏览器端到端（环境未提供完整生产数据/浏览器登录栈）。
- 浏览器验证仅在本地 Windows/Chromium 运行；Linux CI 未跑。
- 历史残留的 `next_task_entry_back` / `next_workbench_split` 本地断言失败为既有环境/夹具差异，未修改相关路径。
- 未 push、未合并 main、未部署。
