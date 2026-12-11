# 影片预览（#134 合并验证）

- 合并基线：`b06a9c6`（main），后端 `feat/film-preview-backend`，前端 `feat/film-preview-ui`。
- 契约：`POST /api/tasks/{id}/preview` 返回 202；`GET /api/tasks/{id}/preview/status` 返回 `status/frames_done/frames_total/columns/error/stage`；`GET /api/tasks/{id}/preview` 返回 JPEG；任务详情附带 `preview_status/frames_done/frames_total/preview_columns/preview_error/preview_stage`。
- 状态取值：`missing`（从未生成或缓存失效）、`pending`/`running`（排队、抽帧、合成）、`done`（完成）、`failed`（失败并带原因）。前端按 `missing|running|ready|failed` 四态渲染；`pending` 只在真实作业排队时出现，不再把从未生成的预览当成永久排队。
- 预览图由后端生成整张 JPEG（档案信息头 + 40 帧时间戳）。默认 4×10 为 1280×1932，2×20 为 640×3732；前端不画信息区、不假设列数或固定尺寸。2026-12-12 起默认适应容器（完整图片可见、预览卡内不滚动），相对倍率缩放、指针中心滚轮缩放、放大后拖动；交互修正见 [`../film-preview-ux/README.md`](../film-preview-ux/README.md)。
- 影片详情：预览位于剧照与简介之间；「影片文案」从简介下方移入「管理与诊断」，抓取、翻译预览、勾选保存简介功能不变。
- 工作台任务详情：预览独立加载与轮询，显示 `frames_done/frames_total`，完成后刷新任务；失败显示后端原因并可重试，不阻塞剧照、来源、日志等内容。
- 隐私模式对整张预览图应用与剧照一致的模糊。

## 截图（1440×900 / 390×844）

完成、2 列、缩放拖动、隐私、失败重试与任务详情截图由真实后端夹具（`scripts/next_preview.py --task-detail --film-preview`）生成，预览 JPEG、状态轮询与失败原因都来自 `javsp_web/local_preview.py`，没有路由 mock。抽帧中与文案入口状态截图由同一张真实 40 帧夹具配合状态路由用例生成，只用于稳定复现中间态。

- 桌面：[影片预览默认](desktop-film-preview.png) · [放大拖动](desktop-film-preview-zoom.png) · [2 列 40 帧](desktop-film-preview-2col.png) · [隐私模糊](desktop-film-preview-privacy.png)
- 桌面任务详情：[完成](desktop-task-preview-ready.png)
- 手机：[影片预览默认](mobile-film-preview.png) · [放大拖动](mobile-film-preview-zoom.png) · [2 列 40 帧](mobile-film-preview-2col.png) · [隐私模糊](mobile-film-preview-privacy.png)
- 手机文案入口状态：[生成中](mobile-film-preview-progress.png) · [完成](mobile-film-preview-ready.png) · [失败](mobile-film-preview-failed.png)
- 手机任务详情：[抽帧中](mobile-task-preview-running.png) · [完成](mobile-task-preview-ready.png) · [失败重试](mobile-task-preview-failed.png)
- 真实预览失败：[桌面](desktop-film-preview-failed.png) · [手机](mobile-film-preview-failed.png)
- 尺寸/拖动边界数据：[measurements.json](measurements.json)

## 验证

```sh
cd frontend && npm run typecheck && npm test && npm run build
PYTHON=python node tests/next_film_preview_real_browser.cjs   # 真实端点 + 真实视频
PYTHON=python node tests/next_film_preview_browser.cjs       # 状态、轮询与布局回归（路由 mock）
PYTHON=python node tests/next_film_detail_browser.cjs
PYTHON=python node tests/next_film_stills_browser.cjs
PYTHON=python node tests/next_workbench_split_browser.cjs
PYTHON=python node tests/next_fc2_stills_browser.cjs
python -m pytest -q tests/test_local_preview.py
```

`tests/fixtures/preview-collage.jpg` 由后端对 90 秒测试视频真实抽帧生成，尺寸 1280×1932（4×10、40 帧）。真实联调用例使用 `scripts/next_preview.py --film-preview` 的 90 秒真实视频与不可解码视频，覆盖 4 列/2 列切换、状态轮询、失败重试、缩放拖动边界、隐私模糊和任务详情。

## 未验证

- 生产部署未执行；Docker 镜像只在同一 SHA 的 CI 中构建与验证。
- 真实影片（非测试视频）的抽帧耗时与编码兼容性未在本轮逐片验证。
