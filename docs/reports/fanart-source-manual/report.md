# Fanart 来源通用质量策略与横版手动调整

分支：`fix/fanart-source-manual`（基线 `origin/main` `de6273d`）
报告时已推送分支 tip：`ef2bc2e77ab7a8caeeed8604b2766e56c70f77ca`
最终 SHA 以远端 `origin/fix/fanart-source-manual` tip 为准。
报告目录：`docs/reports/fanart-source-manual/`

## 问题与修复结果

SNOS-017 夹具（同一内容，两种尺寸）：

| 来源 | 尺寸 | 比例 | SHA-256 前 12 位 | 自动结果 |
|---|---|---|---|---|
| DMM package `snos00017pl.jpg` | 800×538 | 1.487 | `4a3503910e2f` | 选中 |
| JavDB cover `yxd6zX.jpg` | 800×438 | 1.8265 | `1e14083a3538` | 不再作为标准 fanart |

修复前：按抓取器顺序直接下载第一个有效封面，JavDB 800×438 可成为 `fanart.jpg`，随后海报阶段把它当宽图旋转/裁剪。
修复后：候选先测量再评分，DMM package 800×538 选中；JavDB 800×438 保留为实际尺寸并被标记“非标准”，不放大、不拉伸、不静默裁剪。

## 通用选择策略

实现：`vendor/JavSP/javsp/fanart_select.py`，供 scraper、图片重试和补图共用。

不再用 `438/538` 作为唯一判定。策略为：

1. 几何分类
   - 横版：`1.2 ≤ 宽高比 ≤ 1.75` 且分辨率可用（≥ 640×360，过滤头像/缩略图）。
   - 目标比例：`1.45 ≤ 比例 ≤ 1.55`（3:2 附近）优先。
   - 非标准：比例不在 3:2 区间、或分辨率不足、或宽高比 > 1.75。
   - 竖版/近方形（< 1.2）、超宽（> 2.2）、缩略图尺寸只作为最后回退，并明确标记。
2. 候选评分
   - 来源权重：DMM package/pl 最高，其次 DMM 其他横版，再刮削站/其他；JavDB 最低。
   - 分辨率/面积参与评分，像素越多分越高。
   - 比例越接近 1.5 分越高；非标准大幅降分。
   - 选择顺序：3:2 横版 → 其他可用横版 → 任意横版回退 → 最后才用竖版/缩略图回退。
3. 不改变像素
   - 下载候选写入临时目录，只发布选中的原始字节。
   - 低分辨率只记录“源图尺寸不足”，不放大、不加黑边、不拉伸。
4. 记录与展示
   - `image_sources.fanart_source` 记录实际 `url / width / height / ratio / sha12 / kind / preferred / standard / nonstandard / insufficient / reason / manual`。
   - 任务详情、影片详情显示实际尺寸、比例、短哈希和“非标准/分辨率不足”标记。
5. 自动替换与保护
   - 重试/补图时，自动来源若被标记 `nonstandard` 且不是低分辨率，会重新测量候选并在有更好来源时替换。
   - 人工标记的横版主图永不被重试/补图/重刮覆盖；恢复原图后清除标记。

## 手动横版主图

后端：`javsp_web/fanart_edit.py`，接口：

- `GET /api/tasks/{id}/cover/edit/fanart`
- `GET /api/tasks/{id}/cover/edit/fanart/original`
- `GET /api/tasks/{id}/cover/edit/fanart/selected`
- `GET /api/tasks/{id}/cover/edit/fanart/candidates`
- `POST .../fanart/select|deselect|rotate|crop|save|restore`

能力：

- 现有封面编辑器增加「海报 / 横版主图」切换。
- 横版主图支持任意输入尺寸，旋转 90°，按 3:2 或 16:9 裁剪，显示实际 W×H、比例。
- 从任务已有候选 URL 中选择；候选先做公网地址校验，再下载、测量、评分，低分/非标准候选仍可手动采用并显示原因。
- 保存前备份原图，写 `.javsp-manual-fanart.json`；恢复原图写回备份并清除标记。
- 本地目录不可写、媒体库拒绝写入时返回明确错误文案。

## 测试

执行：

```sh
PYTHONPATH="$PWD;$PWD/vendor/JavSP" python -m pytest -q \
  tests/test_fanart_selection.py tests/test_cover_edit.py tests/test_cover_progress.py \
  tests/test_core_pipeline.py tests/test_sakura_artwork.py tests/test_same_site_crawlers.py \
  tests/test_incremental.py tests/test_placeholder_artwork.py
# 108 passed, 39 subtests passed
```

覆盖：

- 800×538、800×438、800×450（16:9）、640×480（4:3）、1000×667（3:2）、竖版、320×180 低分辨率。
- 自动选择 DMM pl 800×538；800×438 标记非标准；无放大/拉伸。
- 手动任意尺寸旋转/裁剪、备份、人工标记、恢复原图。
- 人工标记下重试不覆盖；自动非标准来源在有更好来源时替换。
- 非 FC2/普通刮削路径回归（core pipeline、Sakura、同站 crawler、incremental、placeholder）。

前端：

```sh
npm --prefix frontend run typecheck   # passed
npm --prefix frontend test            # 91 passed
npm --prefix frontend run build       # passed
```

浏览器（Playwright Chromium）：

```sh
PYTHON="$(which python)" NEXT_COVER_EDIT_SCREENSHOTS=docs/reports/fanart-source-manual/screenshots \
  node tests/next_cover_edit_browser.cjs
# cover editor: desktop/mobile rotation, free crop, restore, landscape, FC2, broken image, privacy passed
# 含横版主图候选、3:2 裁剪、保存、恢复、移动端

PYTHON="$(which python)" NEXT_SCREENSHOTS=docs/reports/fanart-source-manual/screenshots \
  NEXT_SCREENSHOT_PAGES=organize,task,detail-fanart-hero,detail-replaced,detail-missing-fanart \
  npm --prefix frontend run test:browser
# desktop/mobile 主预览通过
```

桌面 1440×900、手机 390×844 截图：

- `desktop-fanart-card.png` / `mobile-fanart-rotated.png`：横版主图编辑、3:2 裁剪、非标准提示。
- `desktop-fanart-saved.png`：保存后人工保护与备份。
- `desktop-film-fanart-nonstandard.png`：影片详情非标准标记。
- `desktop-task.png`、`mobile-task.png`、`desktop-organize.png`、`mobile-organize.png`、详情/缺图截图。

## Docker 与未验证项

- 本机无 Docker/Podman/WSL，无法构建“同 SHA Docker 镜像”或运行容器内浏览器/测试；未执行，未部署。
- 未修改生产、未重跑生产任务。
- 远端 main 未推送；仅推送分支 `fix/fanart-source-manual`。
- 真实 SNOS-017 联网抓取未重跑；使用等尺寸/比例的本地合成夹具验证选择逻辑。
