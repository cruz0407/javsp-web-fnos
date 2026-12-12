# SNOS-017 封面返工：从横版主图裁剪海报

分支：`fix/snos017-poster-crop`（基线 `origin/main` `6c00703`）

## 结论

生产实际运行的是 `ghcr.io/cruz0407/javsp-web-fnos:sha-6c00703`，镜像 ID
`sha256:3c071fd5aee9…`，RepoDigest `sha256:d15d7ff141b2…`，revision
`6c0070317033eae21c5fce2925711c9fa9a18fcf`。`4e32d69`（上一轮 fanart 修复）是它的祖先，
**修复已经部署，问题不是“没部署”**。本次是三个真实代码缺陷叠加。

## 根因

### 1. 人工海报被自动补图覆盖

生产 SNOS-017 目录状态（只读 SMB 核对；未写入生产）：

| 文件 | 尺寸 | 比例 | SHA-256 前 12 位 | mtime |
|---|---|---|---|---|
| `poster.jpg` | 359×538 | 0.667 | `4ffe5e5c1985` | 18:11 |
| `fanart.jpg` | 800×538 | 1.487 | `d77b0316ac7f` | 18:11 |
| `.javsp-manual-cover.json` | 记录 292×438，backup `poster.original.jpg` | — | — | 15:35 |
| `poster.original.jpg` | **不存在** | — | — | — |

任务 `973c7d2fb48f` 在 18:11 执行“仅补图”，把 fanart 从不合格来源替换成 800×538 DMM pl，
同时用 `_rebuild_retry_poster` 无条件重写 poster。代码没有检查 `.javsp-manual-cover.json`，
因此 15:35 的人工海报被覆盖；原图备份随后缺失，编辑器 save 时 `_backup_for_save` 返回 409，
用户看到“没法调整”。这是“封面还是不对 + 没法调整”的直接原因。

### 2. 横版来源被旋转成竖版

`process_poster` 旧的逻辑对宽高比 ≥ 1.7 的横图执行 `ROTATE_270`，于是 JavDB 800×438
宽封面会变成 438×800 的侧向海报；这不是合格海报。正常横版则只做中心裁剪，SNOS-017 的
`359×538` 正好把人物切在画面中间/左侧，内容也不对。

### 3. 编辑器只能从“当前海报”裁剪

海报本身已经是 2:3 时，固定 2:3 裁剪框占满整张图，拖动没有空间；编辑器也没有“从横版主图
裁剪海报”的来源切换。用户只能在一个已经被错误裁剪的海报上继续裁，无法换回横版源图。

## 改动

### 后端海报生成

- 新增 `vendor/JavSP/javsp/poster_crop.py`：横版只裁剪、绝不旋转；DMM package 来源右对齐
  （主体通常在右侧），其他横版居中；竖版居中裁成 2:3。不放大、不拉伸。
- `process_poster` 使用该策略；FC2/无码仍保留原有 face-aware cropper。
- `_rebuild_retry_poster` 同样使用该策略，并接收实际来源 URL。
- `_retry_task_images` 在重建海报前检查 `manual_poster_preserved`；自动补图只更新 fanart，
  不再覆盖人工 poster。

### 后端海报编辑器

- `cover_edit` 新增 `source=poster|fanart`：
  - `GET /api/tasks/{id}/cover/edit?source=fanart`
  - `GET /api/tasks/{id}/cover/edit/original?source=fanart`
  - `rotate|crop|reset|save` body 增加 `source`
- 从 fanart 保存时，2:3 裁剪结果写入 `poster.jpg`，备份原 poster，marker 记录
  `source=fanart`、`source_width/source_height`；fanart 文件本身不改。
- marker 存在但备份丢失时不再永久锁死：保存会用当前 poster 重建备份；`info` 返回
  `backup_missing`，前端明确提示。
- 无 fanart 时 `fanart_available=false`；有 fanart 但比例非标准/竖版时返回 warning，
  仍允许裁剪保存。

### 前端

- 海报编辑器增加来源切换「当前海报 / 横版主图」；选择横版后标题变为
  「从横版主图裁剪海报」，显示实际 W×H/比例。
- 复用现有裁剪框：可拖动、右下角缩放、滑杆缩放、实时预览；保存后立即刷新详情/列表/任务。
- 备份丢失、无横版源、非标准比例均有明确提示；“恢复原图”仍用原 marker 备份。

## 验证

### 后端

```sh
PYTHONPATH="$PWD;$PWD/vendor/JavSP" python -m pytest -q \
  tests/test_poster_crop.py tests/test_cover_edit.py tests/test_fanart_selection.py \
  tests/test_cover_progress.py tests/test_core_pipeline.py tests/test_sakura_artwork.py \
  tests/test_same_site_crawlers.py tests/test_incremental.py tests/test_placeholder_artwork.py
# 117 passed, 39 subtests passed
```

覆盖：800×538 / 800×438 / 640×480 / 竖版、不旋转、右对齐、人工标记保护、备份重建、
从 fanart 裁剪保存/恢复、无 fanart、非标准提示。

### 前端

```sh
npm --prefix frontend run typecheck   # passed
npm --prefix frontend test            # 96 passed
npm --prefix frontend run build       # passed
```

### Playwright

```sh
PYTHON="$(which python)" NEXT_COVER_EDIT_SCREENSHOTS=docs/reports/snos017-poster-crop/screenshots \
  node tests/next_cover_edit_browser.cjs
# cover editor desktop/mobile ... passed

PYTHON="$(which python)" NEXT_SCREENSHOTS=docs/reports/snos017-poster-crop/screenshots \
  NEXT_SCREENSHOT_PAGES=organize,task,detail-fanart-hero,detail-replaced,detail-missing-fanart \
  npm --prefix frontend run test:browser
# desktop/mobile 主预览 passed
```

新增点按验证：桌面/手机进入海报编辑器 → 切「横版主图」→ 拖动裁剪框 → 保存 →
刷新后仍为 `480×720`（夹具）或 `358×537`（真实 SNOS）→ 恢复原图。截图见
`desktop-poster-from-fanart*.png`、`mobile-poster-from-fanart*.png`。

### 真实 SNOS-017 数据端到端（临时副本，未写生产）

从 SMB 只读复制真实 `poster.jpg`、`fanart.jpg`、marker 和任务 DB 到临时目录，改写 DB 路径后
启动隔离服务，使用真实浏览器点按：

| 阶段 | poster | fanart | marker |
|---|---|---|---|
| 修复前 | 359×538 `4ffe5e5c1985` | 800×538 `d77b0316ac7f` | 292×438，backup 缺失 |
| 编辑器保存后 | 358×537 `f85119de6efe` | 800×538 `d77b0316ac7f` | source `fanart`，backup `poster.original.jpg` |
| 自动 `process_poster`（真实 DMM pl URL） | 359×538 `f97ea80bd45d`，右侧人物 | 800×538 | — |

真实浏览器断言：保存前 `backup_missing=true`；切横版主图后可见 800×538；拖动裁剪框后保存；
刷新后仍为 358×537；影片详情/列表读取到新海报；桌面 1440×900 与手机 390×844 均无横向溢出。
截图：`real-snos017-before.png`、`real-snos017-crop.png`、`real-snos017-after-reload.png`、
`real-snos017-detail.png`、`real-snos017-library.png`、`real-snos017-mobile-*.png`。

重刮/补图保护真实数据验证：在临时副本把来源改成非标准并调用真实 `_retry_task_images`，
poster SHA 前后均为 `76714e62186b`，marker 保留，fanart 仍为 800×538。

## 同 SHA Docker

- 分支 `fix/snos017-poster-crop` 提交 `06a81040b997eebf76f1b49bf1795d1960d9d602`。
- `docker-fnos.yml` `workflow_dispatch`：run `48966066885`，7m7s，全部容器内验证通过
  （`/next` 与经典 UI Playwright、兼容 API、升级/回滚、源健康、crawler 版本、文案与图片）。
- 非 main 分支按工作流设计不推送镜像；同 SHA 镜像已构建验证，未发布到 GHCR。
- PR：https://github.com/cruz0407/javsp-web-fnos/pull/3

## 未验证 / 部署

- 未修改生产、未重跑生产 SNOS-017；真实源站重刮未执行（只使用只读副本与真实图片）。
- 合并与生产切换待用户批准；本报告不声称生产已修复。
