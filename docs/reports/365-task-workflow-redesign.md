# #365 任务流程：用时间线替换状态卡片

基线：`git fetch origin main` 后，`origin/main` 与独立工作树均为 `6ea34d28`。未包含 #364。未改 API、后端、`workflow.ts` 或任务数据。

## 取舍

[旧完成态](20261225-task-workflow/shots/desktop-completed-workflow.png) 的绿色整卡、重复状态点、满进度条和箭头让所有步骤一样突出。现在直接在任务详情底面排布，用细线、小图标和状态文字标记顺序；完成只在小勾上用绿色。用“并行处理”及括线表达分支，避免硬编码两条 SVG 路径。容器不足 580px 时改纵向，分支两列；更长的桌面流程仍可横向滚动。

保留标题、阶段和状态 chip；只给进行中且有计数的节点画进度条。完成计数仍可见；失败给一行错误，长文、时间、详细计数和错误列表放在节点详情，避免多行文字挤压分支。复用主题变量、Lucide 图标、Button 和 chip。取消脉冲、套框、重复状态和完成态满条；只在允许动效时旋转进行中图标。没有新增依赖。

## 行为核对

- `TaskInspector` → `workflowForTask` → `workflowStages`：优先后端投影，保留旧记录推导、节点 ID、组顺序、六种状态及当前阶段。copy、artwork、actor 等仍由同一渲染器处理。无适用流程不渲染。
- 节点使用真实按钮和有序列表，修正原有 `li > li`；保留 title、ARIA 名称、当前步骤及展开状态。展开用 `aria-controls` 关联详情，收起返回原节点。详情保留预览提示、图片/任务重试和忙碌禁用。
- 主题 token 按 WCAG 相对亮度抽查：浅/深正文次色对页面底色 7.73/8.34，进行中文字对选中底色 5.70/5.68。深色错误文字直接叠普通选中底仅 4.20，改用错误语义底后浅/深分别 5.19/5.75。不是全页面自动审计。

## 验证

`frontend/` 下 `npm ci --no-audit --no-fund`、`npm run typecheck`、`npm test`（317/317）、`npm run build` 通过。根目录运行：

```sh
PYTHON= NEXT_TASK_WORKFLOW_PORT=19035 NEXT_TASK_WORKFLOW_SCREENSHOTS=docs/reports/365-task-workflow-redesign node tests/next_task_workflow_browser.cjs
```

Playwright Chromium + 本地隔离预览服务通过。断言覆盖实际布局、文档及节点无水平溢出、按钮高度 ≥44px、图标/文字/title/ARIA、Tab 焦点、Enter 展开、收起返回焦点、两类重试请求与禁用、无额外请求、减少动画、扫描任务不渲染。

[36 张流程区截图](365-task-workflow-redesign/)：每种状态均有 1440、768、390 × light、dark。示例：[识别](365-task-workflow-redesign/identify-390-dark.png) · [抓取与媒体并行](365-task-workflow-redesign/parallel-390-light.png) · [等待抽帧结束](365-task-workflow-redesign/preview-768-dark.png) · [完成](365-task-workflow-redesign/completed-1440-light.png) · [失败与跳过](365-task-workflow-redesign/failed-skipped-1440-dark.png) · [键盘选中详情](365-task-workflow-redesign/inspector-1440-light.png)。

未验证：#364 实际后端并发、真实下载/重试写入、其他浏览器、真机触控和读屏器。截图使用合成任务与拦截的接口响应，不代表生产数据。工作树未提供 `skills/unslop-dashboard/SKILL.md`，按任务列出的克制设计标准检查。未推送、部署或接触生产。
