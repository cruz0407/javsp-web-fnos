# #260 — 前端资源浪费修复（#259 L-2 / L-3 / L-4）

- 仓库：`cruz0407/javsp-web-fnos`，工作区基于 `origin/main @ 95fe977e`（含 256 版本统一、257 单主任务预览、258 workflow 图）。
- 范围：**只改前端**（`frontend/src`、`frontend/tests`、`tests`）；未改 Go / Python / 光鸭 / 其他工作区；未访问生产 NAS、真实数据库或凭据；未 push、未部署。
- 性质：代码、前端单测、Playwright fixture 浏览器回归与截图（见文末）。
- 依据：`docs/reports/259-resource-waste-audit.md` 的 L-2 / L-3 / L-4 项；H-1/M-1/M-2/L-1/L-5 保持 256 的既有实现，未重做图片版本/URL 统一。

---

## 0. 结论摘要

| 项 | 修复前 | 修复后 |
| --- | --- | --- |
| **L-2** `FilmDetail` 双 `FilmBackdrop` | 模糊底图与 hero 各渲染一个 `<img>`，同一 1280 JPEG 解码/驻留两份 | hero 保留唯一 `<img>`；模糊底图改为 CSS `background-image` 复用 hero 的 `currentSrc`（同 URL、同请求、同解码资源）；0 新增请求 |
| **L-3** 预览状态双来源 | 库列表 summary 不带 `preview_status`，打开详情必发 1 次 `/preview/status`；预览生成时 1.5s 状态轮询与 2.5s 详情轮询并存 | 等详情到达后再决定；详情已有字段时不再请求 `/preview/status`（首屏 1 → **0**）；详情轮询活跃时停用 1.5s 状态轮询；任务空闲且预览在跑时仍保留 1.5s 状态轮询；`/playback` 因首屏播放入口必需保留 1 次 |
| **L-4** 失效范围过大 | `refreshRecords` 失效所有 `view=overview`（含隐藏库已加载页、`limit=1` 探针）；合集判定失效所有 `/api/tasks*`（详情/playback/status/children/隐藏库）；封面编辑失效所有 `/api/tasks?` 列表 | 列表失效只覆盖当前工作台/整理记录页；隐藏库只标记 stale，不重取分页；库列表刷新只重取首屏（后续页随滚动重取）；合集判定改为原地 patch 详情与缓存卡片（**0 个 GET**）；封面编辑只重取当前任务详情 + 标记 overview，不重取可见整理记录列表；探针不再作为失效目标 |

---

## 1. 调查与实现

### L-2：FilmDetail 只保留一份 backdrop 解码

- `frontend/src/features/film/FilmDetail.tsx`
  - 删除底图处第二个 `<FilmBackdrop>`；底图改为 `.film-detail-backdrop-image` 的 `background-image`，URL 来自 hero `<img>` 加载后实际选中的 `currentSrc`（内置缓存图在 `complete` 时也会补报，避免 SPA 复用漏事件）。
  - hero 仍是唯一 `<img data-artwork>`，保留 `srcSet`（768w/1280w）、`sizes="100vw"`、`fetchPriority="high"` 与卸载取消请求的清理逻辑；图片失败时清空底图背景，保留原基色 `#262324`。
- `frontend/src/features/film/film-detail.css`
  - `.film-detail-backdrop > img` 改为 `.film-detail-backdrop-image`（`background-position: center 32%`、`background-size: cover`、`opacity: .58`、`filter: blur(42px) saturate(.85)`、`transform: scale(1.18)`）。
- `frontend/src/style.css`
  - 隐私模式遮罩同步到 `.film-detail-backdrop-image`（`blur(40px) brightness(.3)`），并与旧选择器并存。
- 兼容性：桌面 1280w / 移动 768w 仍各只下一次 backdrop 请求；`background-image` 应用的是 hero 已请求的同一 URL，不会在移动端额外拉 1280w。测试断言 `document.querySelectorAll('.film-detail-backdrop img').length === 0`、底图背景 URL === hero `currentSrc`。

### L-3：预览状态单一来源、避免双轮询

- `frontend/src/features/film/FilmPreview.tsx`
  - 新增可选属性 `complete`（父详情是否已到达，默认 true）与 `liveDetail`（父级 2.5s 详情轮询是否活跃，默认 false）。
  - `pollsStatus` 变为：
    - `!liveDetail` 且满足以下之一：`tracking`（刚点击生成）、`previewRunning`、`compact && complete`（任务详情的实时视图）、`complete && task.preview_status === undefined`（旧接口缺字段）。
  - 摘要首屏（`complete=false`）不再提前请求 `/preview/status`；详情到达且带 `preview_status/frames_*` 时直接使用详情字段，不再额外请求。
  - `liveDetail=true`（任务 `queued/running/image_retry_running`，`useTask` 每 2.5s 轮询详情）时停用 1.5s 状态轮询，进度由既有详情轮询更新；任务空闲但预览生成中（`preview_status=running` 或 `tracking`）时仍保留 1.5s 状态轮询。
  - `compact` 模式下 `liveDetail=true` 同样不叠加状态轮询；任务空闲时仍保留任务页原有的实时读取。
- `frontend/src/features/film/FilmDetail.tsx`：传入 `complete` 与 `liveDetail = complete && activeTask(task)`。
- `frontend/src/organize/TaskInspector.tsx`：传入 `liveDetail = Boolean(activeTask(task))`。
- `/playback` **未延后**：核对 UI 后确认它是首屏操作区的主入口（成功显示播放按钮/链接，404/503 显示“未在绑定媒体库中找到影片/播放入口不可用”状态，测试 `next_preview_browser` 明确断言打开详情即查询）；延后会导致首屏缺少播放入口或改变错误提示时机，不属于“低风险最小改”。当前保持每部影片打开 1 次。

### L-4：查询失效收敛

- 新增 `frontend/src/query-scope.ts`（纯函数，便于 Node 单测）：
  - `isTaskListPath` / `isOverviewListKey` / `isRecordListKey`：只匹配 `/api/tasks?view=(manual|overview|all)&…` 列表键，不匹配详情、`/playback`、`/preview/status`、`/preview`、`/children`、`overview-groups`。
  - `overviewProbePath`：`limit=1&offset=0` 探针被明确排除在失效目标之外。
  - `isFilmDetailPath`：只匹配 `/api/tasks/{id}` 详情键。
  - `firstInfinitePage`：overview 无限查询只保留第一页；后续页由滚动重新取。
  - `patchOverviewCollection` / `overviewCollectionFilterMismatch`：把合集判定原地写入已缓存的 overview 页；若该页带 `collection=` 过滤且卡片不再匹配，则标记 stale。
- `frontend/src/query.ts`
  - `refreshRecords()`：递增 `recordsVersion` 并通知挂载中的库列表；只立即失效 `view=manual|all` 的可见页；overview 列表仅标记 stale（`refetchType: 'none'`）；不再触碰探针、详情、playback、status、children。
  - 新增 `refreshOverviews()`（封面/规则重算：标记 overview stale + 通知库首屏刷新）、`invalidateFilmDetails()`（只失效详情键，不碰子资源）、`patchFilmCollection()`（patch 当前详情 + 缓存 overview 卡片；无匹配时回退失效当前详情）。
  - 导出 `subscribeRecords` / `getRecordsVersion` 供库列表订阅。
- `frontend/src/pages/LibraryResults.tsx`
  - `overviewProbePath` 探针在 key 变化时不再 `refetch()` 所有已加载页：先把无限查询裁剪为第一页，再刷新首屏（`refreshFirstPage`）；后续页随滚动重新加载。
  - 订阅 `recordsVersion`：库列表被详情覆盖（`active=false`）时不产生任何 overview 请求；返回可见后再只刷新首屏，隐藏期间保留原有 DOM、卡片数与位置（keep-mounted / 返回位置不变）。
- `frontend/src/features/film/FilmDetail.tsx`
  - 合集判定（标记合集/非合集/恢复自动/重新判定）：读取响应里的 `collection`，原地 patch 当前详情与缓存 overview 卡片；仅当集合过滤页面成员关系改变时标记 stale；不再失效 playback / preview status / children / 隐藏库所有分页。
- `frontend/src/features/settings/CollectionRules.tsx`
  - “保存并重算”后只调用 `refreshOverviews()` + `invalidateFilmDetails()`，不再失效所有 `/api/tasks*`。
- `frontend/src/organize/CoverEditor.tsx`
  - 保存/恢复后只失效当前 `taskUrl(taskId)` 详情（`filmId` 不同时再失效该详情），并用 `refreshOverviews()` 标记 overview；不再失效可见的整理记录 `view=manual` 列表、探针和其他任务列表。
- `frontend/src/pages/Scrape.tsx`
  - 分页钳制与“失效其他页”的 predicate 改用 `isRecordListKey`（排除 `limit=1` 探针）。

### 其它非图片板块抽查（低风险范围内未改）

- 人工验证：共享 `manualSessionsQueryKey`，仅中心按 `pollInterval` 轮询，页面隐藏停轮询；未改。
- 下载管理/磁链：`pair` 仅 pending 时 2s，作业列表 3s/8s 退避，刷新按精确 key；未改。
- 飞牛同步：状态 1s（同步中）/10s，历史/日志按 run 变化失效；未改。
- 图搜：索引进度 building/waiting 1s 否则 5s；未改。
- 订阅/榜单发现：仅刷新进行中 2.5s 或固定 key；未改。
- AI 助手：会话运行中 500ms，其余按操作失效；未改。
- 未改项原因：均已有共享 key / 停隐藏轮询 / 退避，未发现 L-2~L-4 同级的重复轮询或跨板块过度失效。

---

## 2. 请求数/流量变化（Playwright fixture 实测）

| 场景 | 修复前 | 修复后（实测） |
| --- | --- | --- |
| 影片库摘要 → 详情（`preview-002`） | `GET /api/tasks/preview-002` ×1、`/playback` ×1、`/preview/status` ×1、`/backdrop` ×1（2 个 `<img>`） | detail ×1、playback ×1、**preview/status 0**、backdrop ×1；底图 `<img>` 0 个，CSS 背景 URL === hero `currentSrc` |
| 活跃任务 + 预览生成中（详情页，2.5s 详情轮询） | 详情 2.5s + `/preview/status` 1.5s 双轮询 | 观测 2.6s 窗口：detail ≥2 次、`/preview/status` **0 次**；进度仍按详情轮询更新 |
| 空闲任务 + 预览生成中 | `/preview/status` 1.5s | 保留 `/preview/status` ≥1 次，详情仍仅 1 次（不轮询） |
| 详情页合集判定（库已加载 ≥2 页后打开） | 失效 `/api/tasks*`：详情/playback（+ preview status）及隐藏库全部已加载分页重取 | 仅 1 次 `PUT /api/tasks/{id}/collection`，**0 个 GET**；详情 chip 立即更新，返回库后卡片徽标已更新、卡片 DOM 节点不变、无 overview 重取 |
| 库探针检测到任务落地（已加载 2 页） | 探针变化后 `refetch()` 重放 offset 0 + 12（全部已加载页） | 只重取 **offset=0 一次**；滚动到底部后才重取 offset=12 |
| 封面编辑保存（`/task/preview-cover-edit`） | 失效所有 `/api/tasks?`：可见 `view=manual` 整理记录列表被重取 + task/film 详情 | 仅 1 次当前任务详情 GET（刷新新素材版本），**0 次 `/api/tasks?` 列表/探针**、playback/status/children 0 次 |

---

## 3. 验证

### 3.1 命令结果

- `frontend: npm run typecheck` — 通过（`tsc --noEmit`）。
- `frontend: npm test` — **257/257 通过**（新增 `frontend/tests/query-scope.test.ts` 5 项）。
- `frontend: npm run build` — 通过（产出写入 gitignore 的 `javsp_web/web/assets/next/`，未入库）。
- 新增浏览器回归：`PYTHON=python node tests/next_waste_fix_browser.cjs` — 通过（L-2/L-3/L-4 全场景，含截图）。
- 既有浏览器回归（均在修复后构建上运行）：
  - `next_artwork_version_browser.cjs`（256 版本统一/预览 URL 共享/运行中轮询）— 通过；
  - `next_film_detail_browser.cjs`（桌面/移动详情布局、backdrop 解码、缺失 fanart、隐私）— 通过；
  - `next_preview_browser.cjs`（桌面/移动详情、封面替换、playback、工作台）— 通过；
  - `next_film_first_open_browser.cjs`（首屏复用摘要、隐私首屏、直接链接骨架）— 通过；
  - `next_privacy_browser.cjs` — 通过；
  - `next_task_workflow_browser.cjs`（258 workflow 图，无额外请求）— 通过；
  - `next_library_keep_mounted_browser.cjs` — 通过（使用独立端口 18935，见下）；
  - `next_library_detail_return_browser.cjs`、`next_library_restore_browser.cjs` — 通过；
  - `next_collection_judge_browser.cjs`、`next_collection_rules_browser.cjs`、`next_cover_edit_browser.cjs` — 通过；
  - `next_film_detail_p0_browser.cjs`（首屏 `preview_status_requests=0`）— 通过；
  - `next_film_preview_browser.cjs`（适应/缩放/进度/失败/移动端）— 通过。
- 截图证据（工作区，随本提交）：`docs/reports/waste-fix-screenshots/waste-detail-desktop.png`、`waste-library-collection.png`、`waste-task-cover-edit.png`（非空，1440×900；详情截图由 Playwright 真实 fixture 采集）。
- `next_library_keep_mounted_browser.cjs` 首次运行连到了机器上残留的 `next_preview.py --port 18931 --cover-edit` 进程（非本工作区启动），换 `NEXT_KEEP_MOUNTED_PORT=18935` 后通过；该残留进程未终止。

### 3.2 测试夹具修正（仅测试文件，均先在基线 95fe977e 复现）

- `next_preview_browser.cjs`：`offsets` 断言把 `limit=1` 的 overview 探针误算成列表页（基线即失败 `[0,0]` vs `[0]`）；现让探针请求直接 `continue` 不进入列表 offsets（与 L-4 “探针不是列表失效目标”一致）。
- `next_film_first_open_browser.cjs`：`DEMO-001` 查询同时命中 `indexed-preview-alias/alternate` 与 `preview-001`，基线 `verifyNoPreviousFilm` 点错卡片导致超时；`openFromLibrary` 增加可选 `filmId` 并在该用例指定 `preview-001`。
- 其余为 L-2 DOM 变更（`.film-backdrop img` → `.film-detail-backdrop-image` 的 CSS 背景）对应的选择器/解码断言更新，以及 `artwork-version-preview.tsx` 摘要去掉真实 overview 不带有的 preview 字段，用于验证 L-3。

---

## 4. 未验证项 / 边界

- 未运行 Go / Python 测试与构建（按要求只改前端；Go/Python 接口只读核对，未修改）。
- 未访问生产 NAS、真实数据库或凭据，未 push、未合并、未部署。
- 未在真实移动设备验证；桌面/移动布局、srcSet 选择与隐私模式由 Playwright（1440×900 / 390×844）fixture 覆盖。
- 合集判定在 `collection=` 过滤页且成员关系变化时走 stale + 返回可见后首屏刷新，不会即时从隐藏列表移除（需返回库页刷新），该边界未在真实大库上压测。
- `next_film_preview_reentry_browser.cjs` 未重跑（依赖真实/镜像预览生成，时间较长）；`next_film_preview_browser.cjs` 与 `next_film_detail_p0_browser.cjs` 已覆盖预览重入状态、进度与请求数。
- 当前工作区保留未跟踪截图目录 `docs/reports/waste-fix-screenshots/` 已随提交入库；构建产物在 `.gitignore` 内。
