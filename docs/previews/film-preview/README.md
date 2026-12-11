# 影片预览（item 134 lane B）

- 基线：`b06a9c6`（main）
- 分支：`feat/film-preview-ui`
- 前端：`FilmPreview` 按后端契约读取 `GET /api/tasks/{id}/preview[/status]`、`POST /api/tasks/{id}/preview`，任务详情字段为 `preview_status/frames_done/frames_total`。浏览器用例用 Playwright 路由 mock 这些响应，后端 A 合并后无需改前端即可切真实端点。
- 预览图由后端生成整张 JPEG（档案信息头 + 40 帧时间戳）。前端不画信息区、不假设列数或固定尺寸，按图片天然宽高比适配容器宽度；高度受限时可滚动，放大后鼠标/触控拖动、滚轮缩放、键盘 `+`/`-`/`0` 缩放复位，拖动边界按实际渲染尺寸收敛。
- 影片详情：预览位于剧照与简介之间；「影片文案」从简介下方移入「管理与诊断」，抓取、翻译预览、勾选保存简介功能不变。
- 工作台任务详情：预览独立加载与轮询，显示 `frames_done/frames_total`，完成后刷新任务；失败显示原因并可重试，不阻塞剧照、来源、日志等内容。
- 隐私模式对整张预览图应用与剧照一致的模糊。

## 截图（1440×900 / 390×844）

- 桌面：[影片预览默认](desktop-film-preview.png) · [放大拖动](desktop-film-preview-zoom.png) · [隐私模糊](desktop-film-preview-privacy.png)
- 桌面任务详情：[抽帧中](desktop-task-preview-running.png) · [完成](desktop-task-preview-ready.png) · [失败重试](desktop-task-preview-failed.png)
- 手机：[影片预览默认](mobile-film-preview.png) · [放大拖动](mobile-film-preview-zoom.png) · [隐私模糊](mobile-film-preview-privacy.png)
- 手机文案入口状态：[生成中](mobile-film-preview-progress.png) · [完成](mobile-film-preview-ready.png) · [失败](mobile-film-preview-failed.png)
- 手机任务详情：[抽帧中](mobile-task-preview-running.png) · [完成](mobile-task-preview-ready.png) · [失败重试](mobile-task-preview-failed.png)
- 尺寸/拖动边界数据：[measurements.json](measurements.json)

## 验证

```sh
cd frontend && npm run typecheck && npm test && npm run build
PYTHON=python NEXT_FILM_PREVIEW_SCREENSHOTS=docs/previews/film-preview \
  NEXT_FILM_PREVIEW_MEASUREMENTS=docs/previews/film-preview/measurements.json \
  node tests/next_film_preview_browser.cjs
PYTHON=python node tests/next_film_copy_browser.cjs
PYTHON=python node tests/next_film_detail_browser.cjs
```

测试夹具 `tests/fixtures/preview-collage.jpg` 是 1600×4800 的 4×10 合成图；前端逻辑不依赖该尺寸，2×20 与超宽比例由 `frontend/tests/film-preview.test.ts` 的边界用例覆盖。

## 未验证

- 真实后端预览端点与真实拼图字节：本轮按契约 mock，未连接 lane A 实现。
- 生产部署未执行；只验证本地预览与浏览器用例。
