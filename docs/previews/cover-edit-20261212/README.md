# 任务详情手动封面调整

日期：2026-12-12。基线 `63f6d98`；工作分支从工作区 `1aa40be`（含 #136）创建 `feat/manual-cover-edit`。

## 入口与行为

「整理与刮削 → 任务详情」右侧，放在「飞牛同步」卡片之后。桌面和手机都按单列堆叠；手机 390×844 无横向溢出。

- 左旋/右旋 90°、重置方向；2:3 固定比例裁剪框可拖动、右下角手柄缩放、滑杆缩放，并显示裁剪后的最终效果。
- 保存为新封面、取消、恢复原图；显示当前尺寸、来源、原图尺寸、人工保护状态、保存/恢复结果与错误。
- 隐私模式仍按现有规则模糊当前封面、编辑画布和最终效果画布，不会显示清晰图。

## API 契约

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/tasks/{id}/cover/edit` | 当前尺寸、原图尺寸、来源、人工标记、备份是否存在、封面/缩略图/原图 URL。复制任务解析到关联影片；媒体库影片读取媒体服务器封面。 |
| GET | `/api/tasks/{id}/cover/edit/original` | 原图备份；首次编辑前返回当前封面。 |
| POST | `/api/tasks/{id}/cover/edit/rotate` | body `{rotation, crop?}`，返回 `preview` 数据 URL 和最终尺寸；不落盘。 |
| POST | `/api/tasks/{id}/cover/edit/crop` | 同上，裁剪参数为旋转后图片的归一化 `{x,y,width,height}`。 |
| POST | `/api/tasks/{id}/cover/edit/reset` | 返回未旋转的预览；不落盘。 |
| POST | `/api/tasks/{id}/cover/edit/save` | 提交 `{rotation, crop?}`；用 Pillow/EXIF 方向处理、固定 2:3 输出 JPEG，返回 `width/height/urls/manual`。 |
| POST | `/api/tasks/{id}/cover/edit/restore` | 恢复原图备份，清除人工标记并恢复记录。 |

仅操作员/管理员可调用。所有文件路径由任务/影片记录解析，写操作限制在封面所在影片目录；符号链接和越界路径被拒绝。

## 人工保护

首次保存把原图复制为 `poster.original.<ext>`，并在同目录写入 `.javsp-manual-cover.json`。后续刮削在 `RunNormalMode` 中检测标记和有效海报后跳过封面下载/重写，只刷新资料、NFO 和剧照；补图和图片重试遇到有效海报也不会覆盖。恢复原图时删除标记和备份。

## SNOS-017 只读核对

通过 SMB 只读读取 `\\192.168.5.250\飞牛影视\11\SNOS-017\poster.jpg`（生产未写入）：

- 尺寸：438×800，RGB JPEG，无 EXIF Orientation。
- 方向：竖版，画面文字和人物均为正向，不是旋转 90°。
- 来源：NAS 任务 `SNOS-017` 的 `poster.jpg`；大小 92473 字节；SHA-256 `a23af0a88b856f138de8611aec9d94abb03438d6fe8cc6e659223fb87135e719`；文件时间 2026-12-12 04:35。
- `fanart.jpg` 为 800×438 横图，同样无 EXIF 方向。仅确认了尺寸/方向元数据，未修改 NAS 文件。

另只读核对 FC2 真实封面：`FC2-2498047/poster.jpg` 447×800、`FC2-PPV-2526023/poster.jpg` 229×326，均无 EXIF 方向；浏览器验收的横图和侧置 FC2 使用隔离合成夹具。

## 验证

- 后端：`python -m unittest tests.test_cover_edit -q`（14 项）与 `tests.test_core_pipeline`（含人工标记阻止刮削覆盖）通过。
- 前端：`npm run typecheck`、`npm test`（91 项）、`npm run build` 通过。
- 浏览器：`tests/next_cover_edit_browser.cjs` 在 1440×900 与 390×844 通过；覆盖旋转、自由裁剪、重置方向、取消、保存、恢复、横图、侧置 FC2、坏图、隐私、工作台/影片库/影片详情的缓存失效。
- 后端全量 `unittest discover`：1080 项，4 项既有失败（`test_organization_log`、`test_scrape_logging` 的 FC2 mock、`test_flaresolverr_api` 两项 404）；均不在本次改动文件内。
- 未执行：真实 NAS 刮削重跑、生产部署、同 SHA Docker 构建（当前环境无 `docker` 命令）。

## 截图

- [桌面任务卡片](desktop-task-cover-card.png)
- [桌面旋转编辑](desktop-editor-rotated.png)
- [桌面隐私模式](desktop-editor-privacy.png)
- [桌面坏图](desktop-broken-cover.png)
- [桌面影片库新封面](desktop-library-new-cover.png)
- [桌面影片详情新封面](desktop-film-new-cover.png)
- [手机任务卡片](mobile-task-cover-card.png)
- [手机旋转编辑](mobile-editor-rotated.png)
