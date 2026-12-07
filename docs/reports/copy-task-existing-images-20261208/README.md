# 补简介任务详情显示关联影片已有海报/剧照（#117）

- 基线：`main` `c0b57de`（本分支未改动主分支）。
- 功能提交：`7edc0314113b7b9d6f6aeb7cc6a57a3e7c73c59d`（`fix: 补简介任务详情读取关联影片已有海报与剧照`）。
- 分支：`fix/copy-task-existing-images`；不推 main，不部署生产。
- 问题：补简介（`task_type=copy`）任务只写 NFO 简介、没有图片下载记录；详情原本只看本任务图片进度，因此排队时显示“等待封面/0 张暂无剧照”，即使关联影片已有 poster/剧照。

## 关联标识

- copy 任务入队时已写入 `library_id = Inspector.discovery_id(video)`，即稳定影片记录 ID `indexed-<sha256(media_index.key(video))[:24]>`。
- 详情读取只使用该 ID 查询影片库记录，不扫描目录、不按海报文件名猜测、不挑选同目录其他影片。
- 同目录多部影片各有自己的 `library_id`；测试使用同一目录下 `indexed-a` / `indexed-b` 的不同 poster、剧照，封面路由分别返回各自文件。

## 详情读取与请求

- 后端 `get_task()` 对 `task_type=copy` 增加只读字段：
  - `linked_film_id`
  - `linked_film_status`：`available` / `missing`
  - `linked_film_reason`
  - `linked_cover_count`
  - `linked_fanart_count`
- 关联记录优先读取 `artwork_override.cover` / `artwork_override.fanart`；没有显式剧照列表时读取记录自身的 `image_output` / `progress.output` 与 `extrafanart`。计数分别复用 `_artwork_availability` 和 `_fanart_paths`，仅 `stat` / 列目录，不写图片、不更新关联影片记录。
- 前端图片请求改为稳定关联 ID：
  - `GET /api/tasks/{linked_film_id}/cover/0?v=...`
  - `GET /api/tasks/{linked_film_id}/fanart/{index}?v=...&width=...`
- 没有新增下载请求、写接口或任务类型。

## 界面行为

- 排队、运行、完成三态都显示关联影片已有竖版封面与剧照；完成态“查看影片详情”跳转到关联影片。
- 补简介任务的“逐张图片进度”不再展示本任务的 `0/0`，改为说明“补简介任务不下载图片；封面与剧照读取关联影片已有文件”。
- copy 任务不提供图片重试入口，避免重新下载。
- 关联 ID 缺失或记录已删除时：
  - 封面占位显示“关联影片记录已不存在”；
  - 剧照区显示“关联影片不可用：…”，不读取同目录图片；
  - 详情顶部给出明确提示，完成态不跳转影片详情。
- 普通刮削任务仍走原 `cover_count` / `fanart_count` 与重试逻辑，无回归。

## 验证

- 后端：
  - `python -m pytest tests/test_copy_task_images.py -q` → `5 passed`。
  - `python -m pytest tests/test_smart_copy.py tests/test_library_catalog.py tests/test_task_store.py -q` → `100 passed, 6 subtests passed`。
  - 覆盖：排队/运行/完成三态、关联记录读取前后不变、详情字段、关联封面/剧照路由、同目录多片不串图、关联缺失占位、无显式剧照列表时读取 `extrafanart`。
- 前端：
  - `npm run typecheck` → 通过。
  - `npm test` → `72 passed`。
  - `npm run build` → 成功。
- 浏览器（`tests/next_smart_copy_browser.cjs`，桌面 1440×900 / 手机 390×844）：
  - 排队态加载关联封面与 3 张剧照，封面请求指向 `indexed-preview-alias`；
  - 运行态、完成态同样显示关联图片，完成态详情链接指向关联影片；
  - 剧照灯箱请求关联 `fanart`；
  - 隐私模式开启后封面与剧照 `filter: blur(18px)`，关闭后恢复 `none`；
  - 关联缺失态显示占位与原因，且没有剧照卡片。
- 普通任务详情回归：`tests/next_workbench_split_browser.cjs` 桌面/手机通过（原有图片、隐私、弹窗尺寸、扫描详情）。

## 截图

目录：`docs/reports/copy-task-existing-images-20261208/`

- `desktop-copy-linked-artwork.png` / `mobile-copy-linked-artwork.png`：排队态关联封面与剧照。
- `desktop-copy-linked-running.png` / `mobile-copy-linked-running.png`：运行态。
- `desktop-copy-linked-done.png` / `mobile-copy-linked-done.png`：完成态。
- `desktop-copy-linked-lightbox.png` / `mobile-copy-linked-lightbox.png`：剧照灯箱。
- `desktop-copy-linked-privacy.png` / `mobile-copy-linked-privacy.png`：隐私模式。
- `desktop-copy-linked-missing.png` / `mobile-copy-linked-missing.png`：关联记录缺失占位。

## 未验证

- 未部署生产，未连接真实飞牛媒体库或真实 DMM/FANZA 网络；本次功能为只读读取已有图片，不涉及下载与外部请求。
