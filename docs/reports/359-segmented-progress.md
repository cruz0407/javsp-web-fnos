# 359 · 当前任务进度条改为分段总进度

基线 `0290a069`（已 `git fetch origin main` 核对等同），独立 worktree。只改前端修复中心进度展示、测试、截图与报告；后端未动，未 push、未部署、未接触生产或真实原片。

## 目标

当前任务卡原本只有一条原生进度条和“回封 42% · 总进度约 49%”文字，看不出整条流程由哪些环节组成。现在改成**一条分段总进度条**：每段宽度按后端 `stageWeights` 占比，当前阶段之前的段填满，当前段按 `stage_pct` 填充，之后段留空；保留原文字含义、速度/ETA、暂停/取消/详情/任务操作，不新增面板或依赖。

## 分段定义与后端同步

以当前 `go/internal/videorepair/manager.go` 的 `stageWeights` 为准（总 0–100，345 快速校验后的权重）：

| 顺序 | stage | 前端文案 | 累计区间 | 权重 |
| --- | --- | --- | --- | --- |
| 1 | `preflight` | 预检 | 0–3 | 3 |
| 2 | `extract` | 抽流 | 3–19 | 16 |
| 3 | `rebuild` | 重建时间戳 | 19–39 | 20 |
| 4 | `remux` | 回封 | 39–65 | 26 |
| 5 | `verify` | 快速校验 | 65–67 | 2 |
| 6 | `output_digest` | 计算候选摘要 | 67–75 | 8 |
| 7 | `backing_up` | 备份并核对原片 | 75–85 | 10 |
| 8 | `backup_digest` | 复读校验备份 | 85–93 | 8 |
| 9 | `replacing` | 原子替换 | 93–95 | 2 |
| 10 | `post_verify` | 替换后快速校验 | 95–97 | 2 |
| 11 | `refresh` | 刷新兼容性 | 97–99 | 2 |
| 12 | `cleaning` | 清理备份 | 99–100 | 1 |

- 345 后 `verify` 与 `post_verify` 各占 2%，前端文案已是“快速校验”“替换后快速校验”，没有旧“全片验证”的阶段进度名称或旧权重。
- 兼容 `manager.go` 的 `overallForInternal`：`verify_source`/`verify_candidate` 归入 `verify`，`post_verifying` 归入 `post_verify`；进度文案与图例统一显示规范阶段名。
- 总进度计算沿用后端整数向下取整：`start + floor(weight * stage_pct / 100)`；例如回封 42% → `39 + floor(26*42/100) = 49`。

## 进度映射与回退

`progressSegments()`（`frontend/src/video-repair.ts`，纯函数）返回 12 个分段及 `currentIndex`、`stagePct`、`overallPct`、`completed/total`：

- 已知阶段：当前段之前 `complete`（`pct/fillPct=100`）；当前段 `current`（填充 `stage_pct`）；之后 `pending`（0%）。`cleaning` 为不可测量当前段。
- `overall_pct` 缺失、非数字、超过 0–100 或落在当前阶段区间外时，按权重用 `stage_pct` 回退；`overall_pct` 有效且位于区间内时以接口值为准。
- `stage_pct` 缺失但 `overall_pct` 有效时，从当前段区间反推阶段百分比（整数取整），不显示 `NaN/undefined`。
- 未知新阶段：不抛错，用 `overall_pct`（缺失时退回 `stage_pct`）推断已完成/当前/未开始段；当前段标签保留原始 stage 文案，进度不丢。
- 空 stage（排队/旧数据）：12 段均为未开始，`currentIndex=-1`，文案“等待 0% · 总进度约 0%”。
- 零权重/无宽度段在渲染分段中过滤；`cleaning` 段不填伪百分比，也不显示“总进度约/预计剩余”。
- `paused`/`failed`/`cancelled`/`interrupted`/`rolled_back`/`needs_attention` 仍按保存的 `stage` 与 `stage_pct` 映射；`success`/`success_retained` 全部段记为已完成（终态行当前不渲染进度条）。

`progressLabel()` 使用同一映射并保留原有文案格式：普通阶段为“阶段名 42% · 总进度约 49%”，`cleaning` 仍为“清理备份中…”；`cleaning` 保持 354 的不可测量语义。

## UI 与可访问性

- 新组件 `frontend/src/features/repair/RepairProgress.tsx`：原 `.repair-progress` 标签行保留，速度/ETA 逻辑不变；下方是一条 `.repair-progress-segments`。
- 分段用 flex 布局按 `flexGrow: weight` 分配宽度，段间固定 2px 细缝；完成段实心珊瑚色，当前段描边加按 `stage_pct` 的填充，未开始段为中性轨道并带内描边，浅/深色和 `prefers-contrast: more` 均复用现有 Lumen 变量，未新增颜色 token、卡片套卡片或依赖。
- `cleaning`：前 11 段已完成，当前 `cleaning` 段显示斜纹脉冲且无 `aria-valuenow`，组标签为“清理备份中”，文字只有“清理备份中…”，不出现任何旧阶段/总进度/ETA 数字；`prefers-reduced-motion` 下退化为静态斜纹。
- 可访问性：分段容器 `role="group" tabIndex={0}`，`aria-label` 为“分段总进度：回封 42% · 总进度约 49%”（cleaning 为“清理备份中”），键盘焦点沿用全局 `:focus-visible`；每个分段 `role="progressbar"`，带 `aria-label`/`title`“阶段名：已完成 / 当前 42% / 未开始 / 进行中”及 `aria-valuenow`（cleaning 省略）。
- 小图例用原生 `<details>` 默认折叠，摘要显示“各阶段 3/12”，展开后按紧凑网格逐项列出“阶段名 + 已完成/当前 42%/未开始/进行中”，移动端不会把卡片撑高；`390` 下摘要触控高度 44px，网格换行不溢出。
- 未改变取消、暂停、详情、二次确认、任务动作与服务端接口。

## 验证与证据

Windows 本机；`frontend` 安装锁文件依赖；Chromium 使用真实 Vite 产物与真实 Go 后端（空数据目录，仅用于登录/启动，未连接生产）。

| 检查 | 结果 |
| --- | --- |
| `cd frontend && npm run typecheck` | 通过 |
| `cd frontend && npm test` | 通过，317/317。新增 359 测试覆盖：12 段/权重/累计区间与后端一致；回封 42% → 49 的完成/当前/未开始填充；逐阶段当前段映射；别名、`overall_pct` 回退、`stage_pct` 回退；未知 stage、空 stage、零权重段；paused/failed/cancelled/完成与 cleaning 不可测量 |
| `cd frontend && npm run build` | 通过 |
| `GO=... NEXT_REPAIR_PROGRESS_SCREENSHOTS=docs/reports/359-segmented-progress node tests/next_repair_progress_browser.cjs` | 通过。真实 Chromium 校验 12 段顺序/宽度占比/2px 细缝、当前/完成/未开始填充与 aria/title、`overall_pct` 回退、未知 stage、paused、cleaning 无数字且无 ETA、图例键盘展开/12 项文案、焦点环、对比度、390 触控高度、无横向溢出；截图 21 张 |
| `GO=... node tests/next_repair_clear_browser.cjs` | 通过。更新原夹具为回封 42%/49 与分段断言，保留 354 cleaning 断言；343/351 清表、清理确认、键盘/触控/对比度/溢出全部保持 |
| `node tests/next_repair_browser.cjs` | 未运行：本机缺少 `mkvmerge`（同 354 记录）；后端未改动，未跑 Go 测试 |

截图目录 [359-segmented-progress](359-segmented-progress/)（21 张）：
- 1440 light：`extract`、`rebuild`、`remux`、`verify`、`backing_up`、`post_verify`、`cleaning`、`unknown`，以及 `remux-legend-open-light-1440`；
- 1440 dark：`remux`、`backing_up`、`cleaning`；
- 390 light：`extract`、`remux`、`verify`、`cleaning`，以及 `remux-legend-open-light-390`；
- 390 dark：`remux`、`post_verify`、`cleaning`、`paused-remux-dark-390`。

## 未验证 / 跳过

- 未使用真实屏幕阅读器或实体手机；390/1440 由 Chromium 布局、对比度与截图断言覆盖。
- 本机 modlens 视觉模型配额耗尽，未对 PNG 逐张做视觉问答；控件宽度/位置/颜色/对比度/高度由真实浏览器 DOM 几何与计算样式断言验证。
- 未验证 `refresh` 阶段作为真实运行中阶段出现（后端 `refreshCompatibility` 目前在 `post_verify` 内执行，权重与 UI 映射已为它保留）；未验证未知阶段在真实后端出现（仅夹具与单测）。
- 未 push、未部署、未修改生产或真实原片；后端 `stageWeights` 未改。

## 改动文件

- `frontend/src/video-repair.ts`：`repairStageWindows`、`progressSegments()`、`progressLabel()` 回退与别名映射。
- `frontend/src/features/repair/RepairProgress.tsx`：分段总进度条、可访问进度语义与折叠图例。
- `frontend/src/features/repair/RepairCenter.tsx`：接入进度组件，保留原标签行/速度/ETA 与任务操作。
- `frontend/src/features/repair/repair.css`：分段、细缝、状态、cleaning 不可测量、图例、窄屏/触控样式。
- `frontend/tests/video-repair.test.ts`：359 单测与既有 progressLabel 夹具同步。
- `tests/next_repair_progress_browser.cjs`：新增真实浏览器分段进度脚本与截图。
- `tests/next_repair_clear_browser.cjs`：同步回封 42%/49 夹具与分段/cleaning 断言。
- `docs/reports/359-segmented-progress/`、`docs/reports/359-segmented-progress.md`：截图与报告。
