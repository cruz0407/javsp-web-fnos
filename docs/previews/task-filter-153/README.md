# 工作台任务筛选与批量操作（#153）

- 基线：`7344f67`
- 浏览器夹具：`frontend/tests/batch-retry/`，桌面 1440×900、手机 390×844。

## 截图

- 桌面：[未选择](desktop-unselected.png) · [全选 39 条](desktop-selected-39.png) · [清除确认](desktop-clear-confirm.png) · [并发跳过](desktop-clear-partial.png) · [61 条分批部分失败](desktop-clear-partial-failure.png)
- 手机：[未选择](mobile-unselected.png) · [全选 39 条](mobile-selected-39.png) · [清除确认](mobile-clear-confirm.png) · [并发跳过](mobile-clear-partial.png) · [61 条分批部分失败](mobile-clear-partial-failure.png)

状态卡片保留为唯一状态筛选，刷新移到标题旁；搜索行保留关键词、搜索与「全选筛选结果（N）」。列表复选框名为「选择任务」，勾选后出现紧凑操作栏；「取消选择」只清空勾选。全选按已提交关键词和状态取全部匹配 ID 快照，跨页保留并可逐条取消；批量清除二次确认数量/范围，只清选中的终态工作台记录，后备接口逐条复核状态与权限。两种宽度均无横向溢出。