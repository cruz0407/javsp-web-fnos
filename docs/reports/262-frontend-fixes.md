# #262 — 261 L-2 前端失效边缘收敛与 M-4 手动刷新入口对接

- 仓库：`cruz0407/javsp-web-fnos`；工作区 `fix261-frontend` 基于 main `324c02cd506458e27a7d8ad095d1e6bfd400b6d8`（含 256 版本统一、257 单主任务预览、258 workflow 图、260 前端失效收敛）。
- 范围：**只改前端**（`frontend/src`、`frontend/tests`、`tests` 浏览器回归与 `docs/reports` 报告/截图）；未改 Go / Python / 飞牛 / 生产数据；未 push、未部署、未合并；本地 commit。
- 依据：`full-audit/docs/reports/261-main-full-audit.md` 的 L-2（3 个边缘项 + 其它边缘核查）与 M-4 的前端手动刷新入口部分。

---

## 0. 结论摘要

| 项 | 修复前 | 修复后 |
| --- | --- | --- |
| **L-2.1** `overview-groups` 不在失效集合 | `refreshRecords/refreshOverviews` 只标记 `view=overview` 列表；`CollectionHeader`（`useApi('/api/tasks/overview-groups?...')`，无轮询）与 `LibraryCategories`（`['overview-groups', by, search]`）都不更新 | 新增 `isOverviewGroupsKey`（同时匹配路径 key 与 `['overview-groups', ...]`）；`refreshRecords/refreshOverviews` 只把它们**标记 stale**（`refetchType:'none'`，不重取所有分页）。`CollectionHeader` 订阅 `recordsVersion`，仅在可见（`active`）且记录版本变化时刷新这 1 条 `limit=1` 请求；库探针检测到任务落地时同样 `bumpRecords()`。`LibraryCategories` 不做全量自动重取 |
| **L-2.2** 辅助任务 id 的合集 patch 打不中卡片 | `patchFilmCollection(task.id)` 只匹配 `task.id`；`/film/{auxId}` 时 overview 卡片 id 是影片 id，徽标保持旧值 | `patchFilmCollection(id, collection, linkedId?)` 同时 patch 打开的任务详情、缓存的关联影片详情（未缓存则不额外 GET）与两种 id 的 overview 卡片；`FilmDetail.judgeCollection` 传入 `linkedFilmAvailable(task) ? task.linked_film_id : undefined`；过滤页成员判定仍按 query 的 `collection=` 参数标 stale |
| **L-2.3** 封面编辑后的其它列表缩略图 | 保存后只失效 task/film 详情 + overview（标记 stale） | 核查结论：CoverEditor 只在 `/task/:id` 出现，该页面同时挂载的列表（整理记录 `view=manual`、同步状态）**不渲染影片缩略图**；库列表在 `/library`↔`/film` 栈卸载后重新挂载时发起普通首屏请求并拿到新 `updated_at`/`artwork_version`（浏览器回归已断言）。未增加任何列表失效；`refreshOverviews()` 额外标记 `overview-groups` stale，使分类目录封面在下次挂载/刷新时更新 |
| **L-2.4** 其它边缘 | — | 核查 workbench/records 当前页、合集筛选页成员判定、keep-mounted/返回位置，未发现长期旧数据，未改；相关既有浏览器回归重跑通过 |
| **M-4** 生产无手动刷新入口 | 库页面没有显式刷新；overview/overview-groups 只能等后端 30s availability TTL | 影片库新增“刷新”按钮（结果/合集筛选页 filter-bar，以及分类目录标题行）。一次点击对每个**可见**的 availability 视图各发**一次** `refresh=1` 请求（overview 首屏 / `overview-groups` 头 / 分类目录首屏），用 `client.setQueryData` 写回第一页；查询 key 与普通请求**永不**带 `refresh`；普通轮询与 `limit=1` 探针不带该参数，继续共享后端 TTL 缓存 |

---

## 1. 实现

### L-2.1 `overview-groups` 纳入失效范围（只标 stale）

- `frontend/src/query-scope.ts`
  - 新增 `isOverviewGroupsKey(queryKey)`：匹配 `['/api/tasks/overview-groups?...']`（`CollectionHeader` 的 `useApi` key）和 `['overview-groups', by, search]`（`LibraryCategories` 的无限查询 key）。
- `frontend/src/query.ts`
  - `refreshRecords()`：`view=manual|all` 可见列表仍立即失效；`view=overview` 列表与 `overview-groups` 改为同一 predicate **只标 stale**（`refetchType: 'none'`）；探针不命中。
  - `refreshOverviews()`：同样标记 overview 列表 + `overview-groups` stale（封面编辑也影响分类目录卡片封面 `cover.v`）。
  - 导出 `bumpRecords()`（原内部函数），供库探针的“记录落地”路径复用。
- `frontend/src/features/library/CollectionHeader.tsx`
  - 新增 `active` 属性（由 `Library` 传入 `active={active}`，被影片详情覆盖时不刷新）。
  - 订阅 `recordsVersion`（`useSyncExternalStore`）：可见且版本推进时 `refetch()` 这一条 `limit=1` 的组查询一次；非轮询。
  - 额外注册为手动刷新目标（见 M-4）。
- `frontend/src/pages/LibraryResults.tsx`
  - 探针检测到 `total/succeeded/failed` 变化（任务落地）时，先 `bumpRecords()` 再 `refreshFirstPage()`；`refreshFirstPage` 会同步 `seenRecords`，不会二次刷新。普通探针请求路径不变、不带 `refresh`。

### L-2.2 辅助任务 id 的合集判定 PATCH

- `frontend/src/query-scope.ts`
  - `patchOverviewCollection(data, ids, collection)` 的 `ids` 支持 `string | readonly string[]`。
- `frontend/src/query.ts`
  - `patchFilmCollection(id, collection, linkedId?)`：`ids = [id, linkedId]`（去重）。
    - 详情缓存：打开的任务详情 `[taskUrl(id)]` 命中则原地 patch，未命中回退失效（保持 260）；关联影片详情 `[taskUrl(linkedId)]` 仅在其**已缓存**时 patch，未缓存不发起额外 GET。
    - 概览卡片：按 `ids` 匹配并原地 patch；若存在 `collection=` 过滤页且新判定不再匹配，照旧 `overviewCollectionFilterMismatch` 标 stale + `bumpRecords()`。
- `frontend/src/features/film/FilmDetail.tsx`
  - `judgeCollection` 计算 `linkedFilmId = linkedFilmAvailable(task) ? task.linked_film_id : undefined`，调用 `patchFilmCollection(task.id, result.collection, linkedFilmId)`。后端合集身份按路径/番号（`collection.film_key`）写入，所以对辅助任务 id 调用 PUT 后返回的 `collection` 即代表影片记录，前端同时更新影片卡片 id。

### L-2.3 封面编辑后的缩略图刷新时机（核查结论，不改失效集合）

- 证据：
  - `CoverEditor` 仅由 `/task/:id`（`Organize.tsx`）挂载；该路由属于 `LibraryStack` 之外（`main.tsx` 中 `library/film` 栈在离开时卸载），因此保存封面时**没有**保活的库列表或库分类列表挂载。
  - 同页其它列表：`Records`（`/api/tasks?view=manual&limit=12&offset=…`）只渲染名称/状态 chip，不含缩略图；`SyncPanel` 无关。
  - 保存后 `invalidateQueries([taskUrl(taskId)])` + 关联 `film_id` 详情 + `refreshOverviews()`（标记 overview 列表与 `overview-groups` stale + `bumpRecords`）。返回 `/library` 时组件重新挂载，正常首屏请求拿到新 `updated_at`/`artwork_version`；卡片/目录缩略图 URL 的 `v` 随之更新。
- 结论：保持 260 “不重取 `view=manual|all` 列表”的方向，不增加列表失效；由新增浏览器场景验证“保存后重新进入影片库，卡片缩略图版本 = 新版本”。

### L-2.4 其它边缘核查（未改）

- workbench 当前页：`ScrapeQueue` 轮询 `/api/tasks?view=all&limit=12&offset=…`（执行中 2.5s / 空闲 10s / 不变 30s 退避），并 `trackSucceededTasks` 触发 `refreshRecords()`；`refreshRecords` 立即失效 `view=manual|all`（`isRecordListKey && !isOverviewListKey`）。无旧数据。
- `Records` 当前页：`view=manual&limit=12&offset=…` 被 `refreshRecords` 直接失效重取（含非 0 offset 当前页）。无旧数据。
- 合集筛选页成员判定：`patchFilmCollection` 对带 `collection=` 的 overview 查询仍按 `overviewCollectionFilterMismatch` 标记 stale，并在库可见时由 `recordsVersion` 刷新首屏；与 L-2.2 的 `linkedId` 组合由单测覆盖。
- keep-mounted / 返回位置：本次仅在 filter-bar 增加了刷新按钮，未改 `Library`/`LibraryResults` 的位置保存与“隐藏时不刷新”逻辑；`CollectionHeader` 仅在 `active` 时刷新计数。既有 keep-mounted、detail-return、restore 回归通过。

### M-4 前端手动刷新入口（`refresh=1`）

- 契约：用户**显式刷新**时对 availability 缓存读取（`GET /api/tasks?view=overview&…` 与 `GET /api/tasks/overview-groups?…`）追加 `refresh=1`；普通轮询、`limit=1` 探针不带该参数。后端（Go Worker 并行实现）需在这两个路由接受 `refresh=1`（如 `parseBoolQuery(q, "refresh", false)`）以绕过/清除 30s availability TTL。当前前端改动的下发路径与现有 Go `parseBoolQuery` 接受的 `1` 一致；本工作区未改 Go，在 Go 侧参数合并前未知参数会被忽略（前端行为安全降级，只是仍命中 TTL）。
- `frontend/src/query-scope.ts`
  - `isAvailabilityReadPath`、`manualRefreshPath(path)`：仅对 `view=overview` 列表与 `overview-groups` 追加/替换 `refresh=1`；`overviewProbePath` 原样返回；其它路径（详情、`view=manual|all`）原样返回。
- `frontend/src/query.ts`
  - `useManualRefreshTarget(handler)` / `refreshAvailability()` / `useRefreshAvailability()`：可见 availability 视图各自注册一个目标；点击刷新时并行执行全部目标（`Promise.allSettled`），每个目标只发 1 次带 `refresh=1` 的请求，结果用 `client.setQueryData` 写回**原有 query key**（无限查询写回第一页 `{pages:[page], pageParams:[0]}`）。因此缓存 key 从不携带 `refresh`，后续普通请求/滚动加载仍是原 URL。
- `frontend/src/pages/LibraryResults.tsx`：结果列表注册目标：`manualRefreshPath(libraryRequest(filters, 0))` → 写回首屏并同步 `seenRecords`。
- `frontend/src/features/library/CollectionHeader.tsx`：组头部（`limit=1`）注册目标：`manualRefreshPath(path)` → `setQueryData([path], fresh)`。
- `frontend/src/pages/LibraryCategories.tsx`：分类目录注册目标：`manualRefreshPath(groupPath(0))`（保留 `by/limit=24/offset=0/query/actress_scope`）→ 写回首屏；`Library` 传入 `active`。
- `frontend/src/pages/Library.tsx`
  - filter-bar 新增“刷新”按钮（`aria-label="刷新影片库"`），调用 `useRefreshAvailability()`；失败时显示 `刷新失败：…`。分类目录标题行新增“刷新”按钮（`aria-label="刷新{label}分类"`，位于 `LibraryCategories`）。
  - 请求数：普通库结果页 1 次 `refresh=1`；女优/系列合集页 2 次（列表首屏 + 组头，各 1 次）；分类目录页 1 次；任何情况下探针与普通轮询都不带 `refresh`，点击刷新也不会产生额外的无参数重复请求。

---

## 2. 验证

### 2.1 单测 / 构建

- `frontend: npm run typecheck` — 通过（`tsc --noEmit`）。
- `frontend: npm test` — **264/264 通过**（257 → 264，新增 7 项）：
  - `frontend/tests/query-scope.test.ts`：overview-groups 两种 key 形状匹配；`manualRefreshPath` 追加/替换 `refresh=1` 且不碰探针/详情/`view=manual`；`patchOverviewCollection` 同时接受辅助 id 与关联影片 id。
  - 新增 `frontend/tests/query-refresh.test.ts`：`refreshRecords`/`refreshOverviews` 将 `[overview-groups path]` 与 `['overview-groups', by, search]` 标为 invalidated 且不触碰探针；`patchFilmCollection('copy-aux', …, 'film-66')` 同时更新缓存的辅助/影片详情与影片 id 卡片；过滤页成员变化标 stale 并推进 `recordsVersion`。
- `frontend: npm run build` — 通过（产物写入 gitignore 的 `javsp_web/web/assets/next/`，未入库；因单测在 Node 下直接 import `src/query.ts`，其相对导入带 `.ts` 扩展，Vite/tsc 均接受）。

### 2.2 新增浏览器回归

- `PYTHON=python node tests/next_frontend_fixes_browser.cjs` — 通过（5 个场景，截图见 `docs/reports/frontend-fixes-screenshots/`）：
  1. **L-2.2**：`/library?q=DEMO-001` 卡片 `preview-001` 初始为“合集”；SPA 导航到 `/film/copy-aux`（copy 任务，`linked_film_id=preview-001`）→ 管理与诊断 → 标记非合集：1 次 `PUT /api/tasks/copy-aux/collection`，0 次数据 GET（仅 1 张懒加载剧照图片）；浏览器后退返回保活库列表：0 次 overview 重取、同一卡片 DOM 节点保留、卡片去掉“合集”徽标与 aria-label。
  2. **L-2.1 头部计数**：`/library?by=actress&group=林遥` 只加载 1 次 `overview-groups?...limit=1`，空闲 1.2s 无轮询；探针检测到落地（总/成功数变化）后头部计数自动 +1，期间仅 1 次无 `refresh` 的组头请求（附 1 次列表首屏刷新，符合 260）。
  3. **L-2.1 / M-4 目录**：`/library?by=actress` 初始请求无 `refresh`、无轮询；点击“刷新女优分类”发 1 次 `overview-groups?by=actress&limit=24&offset=0&actress_scope=existing&refresh=1`，0 次无参数重复请求，卡片计数更新；随后普通目录读取（切换片商）仍不带 `refresh`。
  4. **M-4 库列表**：库首屏探针每 2.5s 轮询、全程不带 `refresh`；模拟外部删除（带 `refresh=1` 的响应 total-1 且少 1 项），点击“刷新影片库”只发 1 次 `refresh=1` 的首屏请求（无重复无参数列表请求），结果数 67→66、卡片 12→11；随后探针触发的普通首屏重载（无 `refresh`）说明 query key/URL 未永久带参。
  5. **L-2.1 / L-2.3 封面编辑**：`/task/preview-cover-edit` 右旋 + 保存：1 次任务详情 GET，0 次 `view=manual` 列表/overview GET；任务封面 URL 版本变化；点击侧栏“影片库”后 `preview-cover-edit` 卡片缩略图 `v=` 等于新版本（1 次普通 overview 首屏请求）。

### 2.3 既有回归（在本次构建上重跑）

- `next_waste_fix_browser.cjs`（260 L-2/L-3/L-4）— 通过（注意 `PYTHON=python`；首次因端口复用抖了一下，重跑通过）。
- `next_artwork_version_browser.cjs`（256 版本统一/共享 URL）— 通过。
- `next_task_workflow_browser.cjs`（258 workflow 图）— 通过。
- `next_library_keep_mounted_browser.cjs` — 通过（`NEXT_KEEP_MOUNTED_PORT=19031`，桌面/移动，DOM/offset/请求数不变）。
- `next_library_detail_return_browser.cjs`、`next_library_restore_browser.cjs` — 通过。
- `next_collection_judge_browser.cjs`、`next_collection_rules_browser.cjs`、`next_cover_edit_browser.cjs`、`next_film_first_open_browser.cjs`、`next_film_detail_p0_browser.cjs` — 通过（测试会重写 `docs/previews/next-collection-judge/` 下既有截图，已 `git checkout` 还原，未入库）。
- `next_preview_browser.cjs` — **环境抖动**：桌面断言通过；移动端在 `shot('actress')` 等待分类目录里一张**外部**头像（`/api/avatars/223b962662f1b50a` → 302 `raw.githubusercontent.com`，2880px）加载完成时超时。该头像来自仓库既有 `avatar-catalog.json`，与本改动无关；同一沙箱里 baseline 构建的一次完整运行曾在该图于 4.5s 内加载完成时通过，但 baseline 的调试采样也看到同一张图 `complete:false`（未在 1.5s 内完成）。该测试在本环境受外网访问速度影响，非本次代码回归。

---

## 3. 改动文件

- `frontend/src/query-scope.ts` — `isOverviewGroupsKey`、`isAvailabilityReadPath`、`manualRefreshPath`、`patchOverviewCollection` 支持多 id。
- `frontend/src/query.ts` — overview/overview-groups stale 收敛、`bumpRecords` 导出、`patchFilmCollection(..., linkedId?)`、手动刷新注册表与 hooks。
- `frontend/src/features/library/CollectionHeader.tsx` — `active` + 记录版本订阅（单次刷新组头）+ 手动刷新目标。
- `frontend/src/features/film/FilmDetail.tsx` — 合集判定传入 `linked_film_id`。
- `frontend/src/pages/Library.tsx` — filter-bar 刷新按钮与错误提示、向 `CollectionHeader`/`LibraryCategories` 传 `active`。
- `frontend/src/pages/LibraryResults.tsx` — 探针落地 `bumpRecords()`、手动刷新目标。
- `frontend/src/pages/LibraryCategories.tsx` — 分类目录刷新按钮、手动刷新目标、`groupPath` 复用。
- `frontend/tests/query-scope.test.ts` — 新增 3 项。
- `frontend/tests/query-refresh.test.ts`（新）— 4 项 query 层面单测。
- `tests/next_frontend_fixes_browser.cjs`（新）— 261 L-2/M-4 浏览器回归。
- `docs/reports/262-frontend-fixes.md`（本报告）、`docs/reports/frontend-fixes-screenshots/*.png`（4 张，1440×900/1440×500 fixture 截图）。

---

## 4. 未验证项 / 边界

- **后端 `refresh=1` 尚未在本工作区合并**：前端按约定发送 `refresh=1`（`parseBoolQuery` 可接受的 `1` 形式），需与 Go Worker 合并后的 overview / overview-groups 参数解析保持一致；未改 Go，未运行 Go 测试。Go 侧合并前该参数会被忽略，功能安全降级为仍受 TTL 影响，但不影响其它请求/缓存语义。
- 未运行 Python 后端测试（只读使用 `scripts/next_preview.py` fixture），未访问生产 NAS/数据库/凭据。
- 未在真实移动设备验证；刷新按钮的移动端布局只由现有 Playwright 桌面/移动 fixture 的溢出断言与既有移动端回归覆盖。
- 手动刷新在结果列表会像探针刷新一样把无限查询裁回第一页（后续页随滚动重取），因此用户已滚动到很深位置时点击刷新会回到 12 张卡片；这是保持“一次显式刷新只发 1 个首屏请求、不重取所有分页”的取舍。
- 外部删除被手动刷新清除 TTL 后，下一次探针（2.5–10s）可能因 `total/succeeded` 变化再触发一次普通首屏刷新（与正常任务落地的 260 行为一致），属于一次真实变化后的既有路径。
- `next_preview_browser.cjs` 移动端场景受本沙箱对 `raw.githubusercontent.com` 头像的访问速度影响，未能 100% 跑完（桌面场景通过，见 2.3）。
- 未 push、未部署、未合并；仅本地 commit。
