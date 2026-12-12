# 横向短片黑底补边后按标准裁剪（隔离验证）

日期：2026-12-12。分支 `cruz0407/javsp-poster-pad`，基于 `7344f67`。未部署、未写入生产人工海报、未改动 NAS 或生产数据；样图全部为合成夹具。

## 规则

| 源横图 | 海报输出 | 说明 |
|---|---|---|
| 宽 ≥ 800 且高 < 538 | 378×538 | 宽 800 原像素、宽 >800 等比缩到 800 宽（保留完整画面），居中放到 800×538 纯黑画布后按标准右对齐裁剪；不左右裁切、不拉伸 |
| 800×538（标准） | 378×538 | 原规则不变：右对齐裁剪，无黑边 |
| 其他尺寸，宽度 ≥ 378 | min(宽,378)×原高 | 保持现有实际尺寸策略，`1280×720 → 378×720` |
| 窄图，宽度 < 378 | 原宽×原高 | 不放大、不拉伸、不补边，`320×180 → 320×180` |

- 判定只用尺寸：`poster_pad_required(width, height) := width >= 800 and height < 538`，不读取影片 ID、番号或标题。800×538 因 `height < 538` 严格不成立而保持标准路径；1200×538、799×500、438×800、1280×720 均不进入补边分支。
- 补边只发生在生成海报/编辑保存时。`fanart.jpg` 始终保留原始字节，不覆盖、不改写。
- `poster.original.*`、`.javsp-manual-cover.json`、旋转/裁剪/换源/恢复、重刮保护路径未改动。
- 编辑预览与保存共用同一函数：`javsp.poster_crop.prepare_poster` + `crop_poster`；编辑器的服务端预览、`/cover/edit/prepared` 画布和保存后的 378×538 一致。再次保存已生成的 378×538 海报不会加边或再次裁切。

## 实现点

- `vendor/JavSP/javsp/poster_crop.py`：新增 `STANDARD_SIZE`、`poster_pad_required()`、`poster_canvas_size()`、`prepare_poster()`；宽 >800 的短横图在 `prepare_poster()` 内用 LANCZOS 等比缩到 800 宽（高度四舍五入），完整画面保留，再上下补黑边；`poster_size()` 对通用谓词命中的源返回 378×538；`crop_poster()` 再按既有标准右对齐裁剪。抓取主流程 `process_poster()` 与补图 `_rebuild_retry_poster()` 自动复用。
- `javsp_web/cover_edit.py`：编辑源图经过同一个 `prepare_poster()`；命中谓词时返回 800×538 画布并给出 `/cover/edit/prepared?source=...` 编辑图片；保存同样走补边后的图。`prepare_poster(800×538)` 保持原对象，因此重复保存不会二次补边。
- `javsp_web/server.py`：新增只读 `GET /api/tasks/{id}/cover/edit/prepared`。
- `frontend/src/organize/CoverEditor.tsx`：编辑画布优先使用 `urls.edit`，因此预览直接显示黑边画布与 378×538 裁剪框。

## 隔离样图

- [三种短横图：原图 / 画布 / 裁剪结果对比](compare-short-landscapes.png)
- 800×437：[原图](short-800x437-original.png)、[画布](short-800x437-canvas.png)、[海报](short-800x437-poster.png)（上 50 px、下 51 px 黑边）
- 800×500：[原图](short-800x500-original.png)、[画布](short-800x500-canvas.png)、[海报](short-800x500-poster.png)（上下各 19 px 黑边）
- 1200×500：[原图](short-1200x500-original.png)、[画布](short-1200x500-canvas.png)、[海报](short-1200x500-poster.png)（完整画面等比缩到 800×333，上 102 px、下 103 px 黑边，无左右丢失；保存再走标准 378×538 右对齐裁剪）
- 800×438（原 SNOS 尺寸）：[原图](dmm-original-800x438.png)、[画布](dmm-canvas-800x538.png)、[海报](dmm-poster-378x538.png)
- 标准回归 800×538：[原图](standard-original-800x538.png)、[海报](standard-poster-378x538.png)
- 其他尺寸回归 1280×720：[原图](tall-1280x720-original.png)、[海报](tall-1280x720-poster.png)（不补边、不缩放，按实际高度 378×720 右对齐裁剪）
- 窄图不放大 320×180：[原图](narrow-original-320x180.png)、[海报](narrow-poster-320x180.png)（保留原策略，原宽×原高）
- 像素/尺寸证据：[evidence.json](evidence.json)（各画布顶部/底部为纯黑，首个内容行开始出现原图像素；裁剪结果 378×538，右侧主体保留）。

浏览器实拍（真实点击，隔离预览夹具）：

| 画面 | 桌面 1440×900 | 手机 390×844 |
|---|---|---|
| 800×438 编辑画布/裁剪框 | [desktop-poster-dmm-padded.png](desktop-poster-dmm-padded.png) | [mobile-poster-dmm-padded.png](mobile-poster-dmm-padded.png) |
| 800×438 保存后 378×538 | [desktop-poster-dmm-padded-saved.png](desktop-poster-dmm-padded-saved.png) | 同夹具由 `tests/next_cover_edit_browser.cjs` 断言 378×538 |
| 1200×500 编辑画布/裁剪框 | [desktop-poster-short-padded.png](desktop-poster-short-padded.png) | [mobile-poster-short-padded.png](mobile-poster-short-padded.png) |
| 1200×500 保存后 378×538 | [desktop-poster-short-padded-saved.png](desktop-poster-short-padded-saved.png) | 同夹具由 `tests/next_cover_edit_browser.cjs` 断言 378×538 |
| 现有编辑/横版/FC2 回归 | [desktop-editor-rotated.png](desktop-editor-rotated.png)、[desktop-fanart-card.png](desktop-fanart-card.png) | [mobile-editor-rotated.png](mobile-editor-rotated.png)、[mobile-fanart-rotated.png](mobile-fanart-rotated.png) |

## 验证

- 后端：`python -m unittest tests.test_poster_crop tests.test_cover_edit tests.test_core_pipeline tests.test_cover_progress tests.test_fanart_selection tests.test_scrape_copy -q`，86 项通过。
- 后端全量：`python -m unittest discover -s tests -q`，1203 项中 3 failures + 2 errors，均为既有问题：`test_flaresolverr_api` 两项 404、`test_organization_log`、`test_scrape_logging` 的 FC2 mock；`test_task_store.test_recovery_only_changes_interrupted_records` 在全量运行时曾失败、单独运行通过，未在本次改动文件内。本次相关模块无失败。
- 前端：`npm run typecheck` 通过；`npm test` 96 项通过；`npm run build` 通过。
- 浏览器：`PYTHON=<python> node tests/next_cover_edit_browser.cjs` 在桌面 1440×900 与手机 390×844 通过，覆盖 800×438 与 1200×500 两种通用补边输入、378×538 默认裁剪框、保存后上下黑边与中心主体、fanart 字节不变、恢复原图；同时回归旋转、自由裁剪、标准 800×538、1280×720、FC2 侧置、坏图与隐私。
- 样例生成：仅使用合成夹具，不读取生产海报。
- 远端 feature 分支：`feat/snos017-poster-pad-standard-crop`；代码 SHA 见 worker_done。

## 未验证 / 边界

- 未在真实 NAS 上重跑 SNOS-017 刮削，未部署，未覆盖生产人工海报，未做同 SHA Docker 构建。
- 通用谓词为 `width >= 800 and height < 538`。799×500、800×538、1200×538 不进入补边分支，继续按实际尺寸右对齐裁剪；窄图不放大。
- 宽度 >800 的短横图先等比缩到 800 宽（1200×500 → 800×333），完整画面进入画布，不左右裁切、不拉伸；缩放高度四舍五入，黑边余数放到底部。
- 最终 378×538 仍使用既有标准右对齐裁剪框（与 800 宽源相同），因此海报保留的是缩放画布右侧 378 px；本次改的是准备阶段，不再额外裁掉 1200×500 左右各 200 px。
- 高度为奇数差值时余数放到底部，例如 800×437 为上 50 px、下 51 px。
- 编辑源图旋转 90° 后会先补边再旋转，属于用户主动旋转后的结果；未单独生成旋转后 538×800 的样图。
