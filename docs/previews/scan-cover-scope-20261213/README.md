# 扫描任务详情不再显示封面调整（item 157）

基线 `main` `c72e11d`。问题：`Organize` 的任务详情只要拿到 `id` 就挂载 `CoverEditor`，普通扫描、智能补漏计划和批次父任务也会请求 `/api/tasks/{id}/cover/edit`，并在右侧留下无封面/报错的卡片。

## 行为

只有影片任务拥有可编辑封面；扫描父任务、智能补漏计划只聚合子任务，空任务 id 没有记录。

| 任务详情 | 封面卡片 | `/cover/edit` 请求 | 子任务入口 |
| --- | --- | --- | --- |
| 普通扫描 / 运行中扫描 | 不挂载 | 无 | 保留 |
| 智能补漏计划 | 不挂载 | 无 | 保留 |
| 批次父任务（`task_type=scan`） | 不挂载 | 无 | 保留 |
| 单片影片任务 | 保留 | 只在当前影片 id 上读取一次 | — |
| 可编辑子任务 | 保留 | 只在当前子任务 id 上读取一次 | — |
| 关联影片已丢失的补简介任务 | 不挂载 | 无 | — |
| 空任务 id | 不挂载 | 无 | — |

- 新增 `coverEditorAvailable` 判定，任务类型为 `scan` / `gap` 或补简介关联影片缺失时不渲染编辑器。
- 右侧只保留现有「整理记录」和「飞牛同步」两张卡片，不占封面空位；任务进度、整理记录和同步面板未改动。
- 封面卡片复用任务详情已有的 `taskUrl(id)` 查询键，不新增轮询；切换 `taskView` / `id` 时会先卸载旧编辑器，新任务确认可编辑后才挂载，避免闪出上一部影片的海报。
- 单片任务和扫描创建的可编辑子任务继续显示封面调整。

## 截图

桌面 1440×900、手机 390×844，`scripts/next_preview.py --task-detail --cover-edit` 隔离夹具。

| 画面 | 桌面 | 手机 |
| --- | --- | --- |
| 扫描父任务：无封面卡片、无空位 | [桌面](desktop-scan-parent.png) | [手机](mobile-scan-parent.png) |
| 智能补漏计划：无封面卡片 | [桌面](desktop-gap-plan.png) | [手机](mobile-gap-plan.png) |
| 单片影片任务：保留封面调整 | [桌面](desktop-single-film.png) | [手机](mobile-single-film.png) |
| 扫描子任务：保留封面调整 | [桌面](desktop-editable-child.png) | [手机](mobile-editable-child.png) |
| 单片 → 扫描切换完成 | [桌面](desktop-switch-scan-loaded.png) | — |
| 单片 → 单片切换完成 | [桌面](desktop-switch-film-loaded.png) | — |

## 验证

```sh
npm --prefix frontend run typecheck
npm --prefix frontend run test
npm --prefix frontend run build
PYTHON=python node tests/next_task_cover_scope_browser.cjs
PYTHON=python node tests/next_cover_edit_browser.cjs
PYTHON=python node tests/next_smart_gap_browser.cjs
python -m pytest tests/test_cover_edit.py tests/test_smart_gap.py -q
```

- 新增浏览器回归覆盖扫描父任务、运行中父任务、智能补漏计划、空任务、单片、扫描子任务和两种切换；断言扫描/计划/空任务无 `.cover-edit`、右侧只有两张卡片、对应 id 无任何 `/cover` 请求；单片和子任务只读取一次封面信息、无编辑写请求、复用一次任务详情查询。
- 负向核对：临时移除判定后，同一回归在扫描父任务上失败（右侧 3 张卡片、1 个编辑器），确认测试能捕获原问题。
- 未执行：本机无 `docker` 命令，无法在本地构建同 SHA 镜像；未部署，未访问 NAS 或生产媒体库。