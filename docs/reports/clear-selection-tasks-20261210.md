# 工作台增加「清除勾选任务」

- 日期：2026-12-10
- 基线：`d5ea1de33fcfa93a146fde8d003c1992fe594e56`
- 分支：`cruz0407/javsp-clear-selection`
- 范围：`frontend/src/pages/Scrape.tsx`、`frontend/tests/batch-retry/browser.mjs`。

## 调查

`ScrapeQueue` 的已选状态是 `selected: Set<string>`，跨分页/筛选保留；当前页重构时只清理本页已失效的可重试项，其他页的选择保留。「取消选择」原本就是 `setSelected(new Set())`，语义已满足“一次清空全部已选 ID”，只是文案不明确，因此直接改用「清除勾选任务」，不新增重复入口。

## 改动

1. 批量栏按钮「取消选择」改为「清除勾选任务」，并补充 title：清除全部已勾选任务，不会取消或停止任务本身。
2. 行为保持一次点击清空 `selected`：卡片勾选/高亮取消、「已选 N」归零、清除与「重试所选任务」禁用；批量栏在当前页仍有可重试任务时继续显示「已选 0 / 50」。
3. 清除是纯前端操作，不发请求，不调用批量重试或取消接口。
4. 浏览器测试新增：单选后清除、多选后清除、清除后重新勾选、跨页选择在另一页清除、切换状态筛选后清除、清除后刷新列表不恢复勾选；并断言清除不产生重试/取消请求、不清空任务状态。

## 验证

| 检查 | 结果 |
| --- | --- |
| `cd frontend && npm run typecheck` | 通过 |
| `cd frontend && npm test` | 79 通过 |
| `cd frontend && npm run build` | 通过 |
| `PYTHON=python NEXT_BATCH_RETRY_SCREENSHOTS=../docs/previews/clear-selection-tasks node tests/batch-retry/browser.mjs` | 桌面 1440×900、手机 390×844 均通过；覆盖单选/多选清除、跨页与跨筛选清除、重新勾选、刷新不恢复、批量重试只提交当前已选、无横向溢出 |

浏览器用例同时在清除后断言当前页勾选框与卡片高亮为 0、计数为 0、「清除勾选任务」与「重试所选任务」禁用、失败计数仍为 4 且无 `/cancel` 请求。

## 未验证 / 约定

- 只改前端，未跑后端单测、未构建 Docker；仓库约定同 SHA 的前端改动由推送后的 Docker 工作流构建镜像并跑容器内回归。
- 未在真实 NAS 或真机移动浏览器上验证，仅 Chromium 桌面/手机视口。
- 生产未部署。
