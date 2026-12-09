# 工作台「清除勾选任务」

- 基线：`d5ea1de`
- 分支：`cruz0407/javsp-clear-selection`
- 浏览器夹具：`frontend/tests/batch-retry/`，桌面 1440×900、手机 390×844。

## 截图

- 桌面：[已勾选两项](desktop-batch-retry-selected.png) · [清除后](desktop-selection-cleared.png)
- 手机：[已勾选两项](mobile-batch-retry-selected.png) · [清除后](mobile-selection-cleared.png)

批量栏把原来的「取消选择」改成明确的「清除勾选任务」：一次点击清空全部已选 ID（含跨页、跨筛选选择），当前页卡片勾选与高亮同步取消，「已选 N」归零，清除和批量重试按钮恢复禁用；不会提交重试，也不会取消或停止任何任务。两种宽度均无横向溢出。
