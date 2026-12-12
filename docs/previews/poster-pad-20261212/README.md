# SNOS-017 黑底补边后按标准裁剪（隔离验证）

日期：2026-12-12。分支 `cruz0407/javsp-poster-pad`，基于 `7344f67`。未部署、未写入生产人工海报、未改动 NAS 或生产数据；样图全部为合成夹具。

## 规则

| 源横图 | 海报输出 | 说明 |
|---|---|---|
| 800×538（标准） | 378×538 | 原规则不变：右对齐裁剪，无黑边 |
| 800×438（DMM 常见） | 378×538 | 先居中放到 800×538 纯黑画布（上下各 50 px），再按标准右对齐裁剪 |
| 其他尺寸，宽度 ≥ 378 | min(宽,378)×原高 | 保持现有实际尺寸策略，`1280×720 → 378×720` |
| 窄图，宽度 < 378 | 原宽×原高 | 不放大、不拉伸、不补边，`320×180 → 320×180` |

- 补边只发生在生成海报/编辑保存时。`fanart.jpg` 始终保留原始 800×438 字节，不覆盖、不改写。
- `poster.original.*`、`.javsp-manual-cover.json`、旋转/裁剪/换源/恢复、重刮保护路径未改动。
- 编辑预览与保存共用同一函数：`javsp.poster_crop.prepare_poster` + `crop_poster`；编辑器的服务端预览、`/cover/edit/prepared` 画布和保存后的 378×538 一致。再次保存已生成的 378×538 海报不会加边或再次裁切。

## 实现点

- `vendor/JavSP/javsp/poster_crop.py`：新增 `STANDARD_SIZE`、`DMM_LANDSCAPE_SIZE`、`poster_canvas_size()`、`prepare_poster()`；`poster_size()` 仅对精确 800×438 返回 378×538；`crop_poster()` 先补边再右对齐裁剪。抓取主流程 `process_poster()` 与补图 `_rebuild_retry_poster()` 自动复用。
- `javsp_web/cover_edit.py`：编辑源图经过 `prepare_poster()`；800×438 时返回的画布尺寸为 800×538，并给出 `/cover/edit/prepared?source=...` 编辑图片；保存同样走补边后的图。
- `javsp_web/server.py`：新增只读 `GET /api/tasks/{id}/cover/edit/prepared`。
- `frontend/src/organize/CoverEditor.tsx`：编辑画布优先使用 `urls.edit`，因此预览直接显示黑边画布与 378×538 裁剪框。

## 隔离样图

- [原图 / 画布 / 裁剪结果对比](compare-dmm-original-canvas-poster.png)
- 原图 800×438：[dmm-original-800x438.png](dmm-original-800x438.png)
- 补边画布 800×538：[dmm-canvas-800x538.png](dmm-canvas-800x538.png)
- 海报 378×538：[dmm-poster-378x538.png](dmm-poster-378x538.png)
- 标准回归 800×538：[standard-original-800x538.png](standard-original-800x538.png)、[standard-poster-378x538.png](standard-poster-378x538.png)
- 窄图不放大 320×180：[narrow-original-320x180.png](narrow-original-320x180.png)、[narrow-poster-320x180.png](narrow-poster-320x180.png)
- 像素/尺寸证据：[evidence.json](evidence.json)（画布第 0、25、49 行为纯黑，第 50 行开始为原图像素；第 488–537 行为纯黑；裁剪结果 378×538，主体位于右侧保留区）。

浏览器实拍（真实点击，隔离预览夹具）：

| 画面 | 桌面 1440×900 | 手机 390×844 |
|---|---|---|
| DMM 800×438 编辑画布/裁剪框 | [desktop-poster-dmm-padded.png](desktop-poster-dmm-padded.png) | [mobile-poster-dmm-padded.png](mobile-poster-dmm-padded.png) |
| 保存后 378×538 | [desktop-poster-dmm-padded-saved.png](desktop-poster-dmm-padded-saved.png) | 同夹具由 `tests/next_cover_edit_browser.cjs` 断言 378×538 |
| 现有编辑/横版/FC2 回归 | [desktop-editor-rotated.png](desktop-editor-rotated.png)、[desktop-fanart-card.png](desktop-fanart-card.png) | [mobile-editor-rotated.png](mobile-editor-rotated.png)、[mobile-fanart-rotated.png](mobile-fanart-rotated.png) |

## 验证

- 后端：`python -m unittest tests.test_poster_crop tests.test_cover_edit tests.test_core_pipeline tests.test_cover_progress tests.test_fanart_selection tests.test_scrape_copy -q`，82 项通过。
- 后端全量：`python -m unittest discover -s tests -q`，1199 项中 3 failures + 2 errors，均为既有问题：`test_flaresolverr_api` 两项 404、`test_organization_log`、`test_scrape_logging` 的 FC2 mock；`test_task_store.test_recovery_only_changes_interrupted_records` 在全量运行时曾失败、单独运行通过，未在本次改动文件内。本次相关模块无失败。
- 前端：`npm run typecheck` 通过；`npm test` 96 项通过；`npm run build` 通过。
- 浏览器：`PYTHON=<python> node tests/next_cover_edit_browser.cjs` 在桌面 1440×900 与手机 390×844 通过，覆盖 DMM 800×438 补边画布、378×538 默认裁剪框、保存后上下黑边、主体保留、fanart 字节不变、恢复原图；同时回归旋转、自由裁剪、标准 800×538、1280×720、FC2 侧置、坏图与隐私。
- 样例生成：仅使用合成夹具，不读取生产海报。
- 远端 feature 分支：`feat/snos017-poster-pad-standard-crop`；代码 SHA 见 worker_done。

## 未验证 / 边界

- 未在真实 NAS 上重跑 SNOS-017 刮削，未部署，未覆盖生产人工海报，未做同 SHA Docker 构建。
- 仅精确 800×438 进入补边分支；799×438、800×437 等相邻尺寸按原实际尺寸策略处理，这是按需求写明的适用范围。
- 编辑源图旋转 90° 后会先补边再旋转，属于用户主动旋转后的结果；未单独生成旋转后 538×800 的样图。
