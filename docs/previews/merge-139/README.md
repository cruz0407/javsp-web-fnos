# 合并 #138/#135/#137 验证截图（2026-12-12）

同一最终 SHA 的合并回归截图，由真实后端预览（`scripts/next_preview.py`）在
1440×900 与 390×844 两个视口下生成。截图只用于本次合并验证，功能说明见各自分支目录。

| 功能 | 生成测试 | 截图 |
| --- | --- | --- |
| 智能补漏缺口计划、批次详情 | `tests/next_smart_gap_browser.cjs` | `desktop-01-gap-plan`、`desktop-02-complete-plan`、`desktop-03-batch-detail`、`mobile-01-gap-plan` |
| FFmpeg 设置保存/验证/软解回退 | `tests/next_ffmpeg_settings_browser.cjs` | `desktop-ffmpeg-settings`、`desktop-ffmpeg-fallback`、`mobile-ffmpeg-settings`、`mobile-ffmpeg-fallback` |
| 封面旋转/裁剪/恢复与人工保护 | `tests/next_cover_edit_browser.cjs` | `desktop-editor-rotated`、`desktop-broken-cover`、`desktop-editor-privacy`、`desktop-task-cover-card`、`desktop-film-new-cover`、`desktop-library-new-cover`、`mobile-editor-rotated`、`mobile-task-cover-card` |
| 影片预览交互、文案入口 | `tests/next_film_preview_browser.cjs` | `desktop-film-preview-fit`、`desktop-film-preview-fit-page`、`desktop-film-preview-zoom`、`desktop-film-preview-privacy`、`desktop-task-preview-*`、`mobile-film-preview-*`、`mobile-task-preview-*` |

`desktop-film-preview-fit-page` 与 `mobile-film-preview-fit-page` 为整页截图，其余为视口截图。
