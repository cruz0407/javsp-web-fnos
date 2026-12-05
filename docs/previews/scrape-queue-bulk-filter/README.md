# 刮削队列批量栏与状态筛选

- 基线：`9391f91`
- 分支：`fix/scrape-queue-bulk-filter`
- 浏览器夹具：`frontend/tests/batch-retry/`，桌面 1440×900、手机 390×844。

## 截图

- 桌面：[批量选择](desktop-batch-retry-selected.png) · [部分成功/跳过](desktop-batch-retry-partial.png) · [单条重试被跳过](desktop-single-retry-skipped.png) · [清理失败并保留弹窗](desktop-clear-failed-error.png) · [空队列](desktop-empty-queue.png) · [末页清理回退](desktop-pagination-clamped.png)
- 手机：[批量选择](mobile-batch-retry-selected.png) · [部分成功/跳过](mobile-batch-retry-partial.png) · [单条重试被跳过](mobile-single-retry-skipped.png) · [清理失败并保留弹窗](mobile-clear-failed-error.png) · [空队列](mobile-empty-queue.png) · [末页清理回退](mobile-pagination-clamped.png)

桌面状态筛选六列，手机自动折为三列；两种宽度均无横向溢出。空队列时批量栏隐藏、清理按钮禁用；末页清理后回到第 1 页并保留搜索条件。
