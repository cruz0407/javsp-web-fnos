# 定时同步编辑器

隔离预览 `scripts/next_preview.py --empty` 下的工作台「定时同步」验证截图，由 `tests/next_schedule_editor_browser.cjs` 生成。

| 场景 | 桌面 | 手机 |
| --- | --- | --- |
| 立即运行 · 无符合条件影片 | [desktop-run-empty.png](desktop-run-empty.png) | [mobile-run-empty.png](mobile-run-empty.png) |
| 立即运行 · 上次任务仍在运行 | [desktop-run-skipped.png](desktop-run-skipped.png) | — |
| 立即运行 · 成功创建 3 个任务 | [desktop-run-success.png](desktop-run-success.png) | — |

运行：

```sh
PYTHON=python NEXT_SCHEDULE_EDITOR_SCREENSHOTS=docs/previews/schedule-editor node tests/next_schedule_editor_browser.cjs
```
