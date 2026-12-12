# JavSP 多模块整合、回归与同 SHA Docker（2026-12-13）

- 基线：`8e8f31b3c7190a0b9b9fdeb6f41812ea8786b80b`（cruz0407/javsp-web-fnos `main`，fetch 后未前进）
- 整合分支：`feat/integration-all-20261213`，工作区 `.../workspaces/javsp-web-fnos/integration-all-20261213`
- 计划原件：`C:/Users/CRUZ/.orca/bots/gptbot/docs/superpowers/plans/2026-12-13-javsp-integration.md`
  源 / 目标 SHA256 均为 `28658d2b30ebd2808fad0ea24cc96a8e96bd834fd0e85264ab71347efd5170d3`（随 `ba52100` 入库）。

## 一、合并顺序与提交

| 顺序 | 路线 | 分支 | 分支 SHA | 合并提交 | 报告 |
|---|---|---|---|---|---|
| 0 | 计划 | — | `ba521006f4b7` | `ba52100` | 本文件 |
| 1 | A 配置语义 | `feat/integration-A-config` | `abd005d301ae` | `d5f53e53e9f1` | `A.md` |
| 2 | C 剧照与补图 | `feat/integration-C-stills` | `701a7cc0b0f1`（含 A） | `e564da6ad928` | `C.md` |
| 3 | B 飞牛识别 | `feat/integration-B-fnos` | `ba097733dddc` | `387e848e0eab` | `B.md` |
| 4 | F 图片生命周期 | `feat/integration-F-images` | `6b860bfda62b` | `658ceb9a1119` | `F.md` |
| 5 | G 内核加载 | `feat/integration-G-vendor` | `763b07d2d2cc`（含 A、F） | `c14d2f84e62f` | `G.md` |
| 6 | D React 页面 | `feat/integration-D-ui` | `70d4775e1ab0` | `94c88baf279b` | `D.md` |
| 7 | E 飞牛状态 | `feat/integration-E-fnos` | `291df9718e97` | `3580646646c1` | `E.md` |
| 8 | 整合同步 | — | `09a659ea8ebc` | — | 本文件 |

每路提交与 `docs/superpowers/reports/2026-12-13-integration/<字母>.md` 均保留；未覆盖任何路内修复。

### 更正：B 路合并用了陈旧 tip（2026-12-13，`fix/159-b-dotted`）

上表 B 行的分支 SHA `ba097733dddc` 只是计划登记值；`387e848e0eab` 实际合并的第二父提交是
**`d484ad96b3f6`**，即合并当时的 B tip。B 分支在 `d484ad9` 之后还有两个提交未进入该合并：

| 提交 | 内容 | 是否在 `e0200fd` 主线 |
|---|---|---|
| `a65910a949dd` | fix(fnos)：多点文件名只去一次扩展名，保持完整 stem | 否 |
| `ba097733dddc` | docs(fnos)：记录多点修复与回归结果（B.md） | 否 |

根因：整合者建合并时取的是本地陈旧 B tip `d484ad9`，而不是计划登记的
`ba09773`。于是 `main` 的 `javsp_web/fnos_bridge/video_match.py` 仍为
`base = _stem(base_name)`（二次剥扩展名）：调用方传入的 `ABC-123.1080p` 被剥成
`ABC-123`，同目录存在 `ABC-123.mp4` 时错选后者，`ABC-123.1080p.mp4` 不被更新。

修复：从 `origin/main` 建 `fix/159-b-dotted`，先加入主线真树断言并在未修树上确认失败
（`test_dotted_stem_writes_the_full_name_version_under_reversed_listdir`、
`test_state_signature_and_representative_ignore_directory_order` 失败；纯函数
`match_video('ABC-123.1080p', …)` 返回 `ABC-123.mp4`），再以 `--no-ff` 合并
`ba09773`（合并提交 `e22a0f011327`），保留 B 的测试与 `B.md`。补合后
`base = _name(base_name).casefold()`，候选仍只去最后一个扩展名；`ABC-123.1080p.nfo`
选中 `ABC-123.1080p.mp4`，`movie.nfo` 面对两个不同 `movie_file_key` 仍判歧义。
同一分支把 `tests/test_fnos_video_match.py`、`tests/test_fnos_incremental.py` 加入
`.github/workflows/docker-fnos.yml` 的 fnos 容器 pytest 步骤。

#### 祖先核对表（以 `e0200fd` 为基准，`git merge-base --is-ancestor`）

| 路线 | 分支 tip | main 祖先 | 备注 |
|---|---|---|---|
| A 配置 | `abd005d301ae` | 是 | 合并 `d5f53e5` |
| C 剧照 | `701a7cc0b0f1` | 是 | 合并 `e564da6` |
| B 飞牛识别 | `ba097733dddc` | **否** | 补合前；`a65910a` 也否，`d484ad9` 是 |
| F 图片 | `6b860bfda62b` | 是 | 合并 `658ceb9` |
| G 内核 | `763b07d2d2cc` | 是 | 合并 `c14d2f8` |
| D 页面 | `70d4775e1ab0` | 是 | 合并 `94c88ba` |
| E 状态 | `291df9718e97` | 是 | 合并 `3580646` |

补合后 `ba09773` 经 `e22a0f011327` 成为主线祖先；`e0200fd` 的
`video_match.py:50` 已由 `_stem(base_name)` 改为只取 basename。

### 整合者同步的交接点

- D 路确认的两行：`frontend/src/main.tsx` 与 `frontend/tests/fnos-scrape-preview.tsx` 的
  `<Organize taskView />` → `<Organize />`，提交 `09a659e`。`Organize` 已不接收 props（D 路删除新建分支）。
- D 与 E 的边界：D 未改 `ui.tsx`、`types.ts`、`features/fnos/**`、`pages/FnosBridge.tsx`；合并后
  `ui.tsx` 的 `SyncPanel` 使用 E 的 `bridgeSummary`/`summaryText` 与共享查询键
  `['/api/fnos-bridge/status']`，与 D 的页面导航表无文件重叠。合并后 typecheck 0 错误。
- 全局 CSS：D 证明 `scrape.css`/`workbench.css`/`next-workspace.css` 在同一选择器 + 同一媒体条件下
  重叠为 0，故未合并声明。整合者删除 D 列出的无消费者旧工作台规则（见下节）。

## 二、整合者改动

| 提交 | 内容 |
|---|---|
| `09a659e` | 去掉两处 `Organize taskView`。 |
| `567c257` | `workbench.css` 删除无任何 `className` 引用的旧工作台规则：`.workbench-page`、`.workbench-section`、`.workbench-section-head`、`.workbench-step`、`.workbench-form`、`.workbench-tasks-layout`、`.workbench-task-list`、`.workbench-task-detail` 及 `has-schedule/has-feedback/has-detail`、`min-width:1100px` 与 `min-width:1200px` 布局块。保留 `.schedule-row`、`.schedule-runs`、`.scrape-image-list`、`.organize-hint`、`.task-log-section`、`.task-log`。`git grep` 在 `frontend/src`、`frontend/tests` 对删除项 0 命中；构建产物哈希与删除前一致（无规则被引用）。 |
| `98e8a51` | `tests/test_vendor_loading.py`：全量套件同时收集 `vendor/JavSP/unittest` 时，pytest 会把该子目录插入 `sys.path`；原断言把“vendor 根下任意条目”都当作重复，导致在完整套件中误报。改为按 realpath 精确比较 vendor 根本身（子目录是不同 import root，`ensure_vendor_path()` 不应也不能折叠它）。单跑与“先收集 vendor 测试再跑本测试”均通过。 |

## 三、跨模块表（页面 → API → 领域函数 → 持久化 → 缓存失效）

交叉确认方式：前端 `/api/` 字面量与后端路由逐一比对（含 11 个 `APIRouter` 前缀与
`app.include_router`），`git grep` 动态导入/插件注册/打包清单，浏览器四条脚本实际运行。

| 入口 | 页面 | API（路径常量） | 领域函数 | 持久化 | 缓存失效 |
|---|---|---|---|---|---|
| 工作台 | `pages/Workbench.tsx`、`pages/Scrape.tsx`、`organize/OrganizeForm.tsx` | `/api/tasks`（view=all/plan/POST）、`/api/tasks/retry-batch`、`/api/tasks/clear-batch`、`/api/tasks/selection`、`/api/presets`、`/api/runtime` | `tasks.create_*`/`task_store.page`、`tasks.plan_scan` | `data/tasks.db`（tasks、library_films、task_store_meta）、任务日志文件 | 写入影片库的变更 bump `library_revision_v1` → `library._COLLECTION_CACHE` 失效；纯进度写入不 bump（`task_store.py:114`） |
| 详情 | `pages/Organize.tsx`、`organize/TaskInspector.tsx`、`CoverEditor.tsx` | `/api/tasks/{id}`、`children`、`metadata`、`artwork/*`、`cover/edit/*`、`fanart/*`、`stills/generate`、`playback` | `task_store.record/load`、`cover_edit`、`fanart_edit`、`artwork.invalidate_derivatives` | 同上 + `data/task-covers/`、原图与派生图文件 | 保存/恢复写原图后按 mtime 失效派生图；元数据写入 bump 修订 → 合集缓存失效 |
| 影片库 | `pages/Library.tsx`、`LibraryResults.tsx`、`LibraryCategories.tsx`、`features/library/CollectionHeader.tsx` | `/api/tasks?view=overview|overview-groups`、`/api/library/collection/rules`、`/api/library/collection/recompute`、`/api/avatars/{id}` | `library.overview_page/overview_groups/_collection`、`series_prefix` | `tasks.db` catalog + 外部媒体服务器目录 | `_COLLECTION_CACHE` 以 task_store/media 双修订、路径映射与媒体版本为键；媒体服务器/配置写入后 `clear_catalog_cache()`（`server.py:2244` 起）；`check_overview_equivalence.py` 逐页 ID/顺序一致 |
| 发现 | `pages/Discover.tsx`、`pages/Explore.tsx` | `/api/discovery/rankings*`、`sources`、`plugins`、`ranking-extension.zip`、导入状态 | `discovery.RankingCache`、`discovery_api` | `data/rankings-cache.json`、`data/javranking-*.json` | TTL 缓存；导入/刷新请求显式写回或取消 |
| 订阅 | `pages/Subscriptions.tsx` | `/api/subscriptions*` | `subscriptions.Subscriptions` | `data/subscriptions.json` | 写入即整体写回 JSON，下次读盘生效 |
| 下载 | `pages/Downloads.tsx`、`features/downloads/*` | `/api/downloads`、`/api/downloads/settings`、`/api/downloaders*`、`/api/qbittorrent/*` | `download_cache.snapshots`、下载器客户端 | 外部下载器（qBittorrent 等）+ 进程内快照 | 单飞快照按设置列表键；不写本地库 |
| 图搜 | `pages/ImageSearch.tsx` | `/api/image-search/{status,query,images/{id},rebuild,pause}` | `image_search.ImageIndex` | `data/image-search.sqlite3` | 索引与缩略图按派生 key 单飞；304/ETag 与 revision 标记沿用 |
| AI | `pages/Assistant.tsx`、`features/assistant/*` | `/api/ai/{settings,models,skills,conversations,chat}` | `ai_router`、`ai_translate`、`ai_tools` | `data/ai-settings.json`、`ai-skills.json`、`ai-conversations/` | 设置写回 JSON；配置合并走 A 的 `merge_config` |
| 设置 | `pages/Settings.tsx`、`features/settings/*` | `/api/config`、`/api/users`、`/api/media-servers`、`/api/ffmpeg/*`、`/api/cookiecloud` | `config_validation`、`media`、`ffmpeg_hwaccel` | `data/config.yml`、用户/服务器 JSON | 配置/媒体服务器写入后清媒体缓存；FFmpeg 探测 30 s TTL |
| 插件 | `pages/Sources.tsx`、`features/presets/Crawlers.tsx`、`settings/Plugins.tsx` | `/api/crawler-config*`、`/api/copy-crawlers`、`/api/sakura/{plugins,market}` | `crawler_sources`、`sakura_host`、`vendor_access` | `data/crawlers/`、插件包目录 | 无跨请求缓存；`vendor_access` 只规范 `sys.path` |
| 飞牛 | `pages/FnosBridge.tsx`、`features/fnos/*`、`ui.tsx` 的 `SyncPanel` | `/api/fnos-bridge/{status,run,history,logs,config,database/*}`（`bridgeStatusPath` 单一常量） | `fnos_bridge.runner/state/incremental`、`video_match`、`status.bridgePhase` | 飞牛 trim SQLite（外部）、同步状态 JSON | 摘要与完整页共用查询键，一次挂载 1 个请求；轮询仅在运行/待恢复时 1 s |

### 审计结论

- **API 路径常量**：前端 11 个页面/特性目录引用的 `/api/...` 全部能匹配后端路由（含
  `/api/ai`、`/api/image-search`、`/api/channel-health`、`/api/extension`、
  `/api/manual-browser`、`/api/presets/network` 前缀）。本轮没有新增/删除后端路由。
- **路由别名**：`/` 与 `/next` 返回同一 `next.html`，`/index.html` 307 → `/`，`/classic` 用内联
  hash 重写脚本跳到 React 页面；前端保留 `health`、`automation`、`dashboard`、`tasks`、
  `overview`、`crawler-config`、`maintenance`、`auto-scrape` 的 `<Navigate>` 别名。浏览器已覆盖
  旧 hash、带 `code`、刷新与前进后退。
- **未引用导出**：TS 扫描发现 7 个无消费者的既有导出，均存在于基线 `8e8f31b`，本轮无调用方、
  无行为证据，按计划“无调用证据不足时保留”处理并在此登记：`isHealthyStatus`
  （`source-health.ts`）、`Inspection`（`types.ts`）、`PathHistories`（`organize/path-browser.ts`）、
  `CRAWLER_NAMES`（`features/presets/model.ts`）、`SelectionSnapshot`（`features/scrape/model.ts`）、
  `TaskLogPanel`（`features/scrape/TaskLogPanel.tsx`）、`AiSettings`（`features/settings/Ai.tsx`）。
  新增/改动的后端模块 `config_merge`、`vendor_access`、`frame_quality`、`fnos_bridge/video_match`、
  `stills_select` 均有实际导入方。
- **重复状态文案**：任务状态统一走 `ui.stateLabel`；飞牛状态由 `features/fnos/model.ts` 的
  `bridgePhase/bridgeState` 单点派生，摘要与完整页共用（E）。下载、订阅等各自领域标签无跨页重复。
- **错误重试**：全局 `QueryClient` `retry:false`，`Failure` 统一给“重试”按钮；工作台列表轮询
  标签隐藏时停发、回焦补拉、空闲退避（既有）；飞牛运行中 1 s/空闲 10 s 保持不变。
- **权限**：`/api/ai/*` 路由级 `require_admin`；配置、用户、预设、媒体服务器、FFmpeg、更新
  等写接口逐路由 `require_admin`；前端 admin 门控在 `main.tsx`/`ScrapeChrome`/`FnosBridge`
  一致，operator 不出现“资料来源”“工具”入口。浏览器实测 operator 门控。

## 四、全量验证

命令在 PowerShell 5 外由 bash 分行执行并检查退出码；Node 24.16.0 / npm 11.17.0 / Python 3.12.10。

### 后端

| 套件 | 结果 | 基线对照 |
|---|---|---|
| `python -m pytest -q`（候选，修复前） | 39 failed, 1433 passed, 6 skipped, 378 subtests（436.9 s） | 基线 36 failed, 1357 passed, 6 skipped, 259 subtests（363.1 s） |
| 失败集差异 | 仅候选：`[082713-417: avsox]`、`[082713-417: javdb]`、`[130614-KEIKO: avsox]`、`[130614-KEIKO: javdb]`（实时外站响应）与 `test_vendor_loading::test_repeated_web_insertions_keep_one_vendor_entry`（已修）；仅基线：`[FC2-10000: javmenu]`、`[STARS-256: javdb]`（实时外站响应） | 其余 33 条失败两棵树共同存在：javbus 空文档、airav 521、javmenu 期望、gyutto 空白、`vendor/JavSP/unittest` 需 `dist`/行为差异、proxyfree 空串。均不涉及本轮改动。 |
| 修复后复跑（最终树） | 44 failed, 1428 passed, 6 skipped, 378 subtests（395.9 s）；`test_vendor_loading` 全绿。44 条失败中 40 条为实时外站（javbus/airav/javmenu/avsox/javdb/jav321/fanza/prestige/arzon/fc2/gyutto/avwiki 等，逐次运行集合不同），4 条为基线同样的 `vendor/JavSP/unittest`（缺 `dist`、`scan_movies` 既有差异、proxyfree）| 与基线对照无代码相关新增失败 |

### 前端

| 检查 | 结果 |
|---|---|
| `npm --prefix frontend run typecheck` | 退出码 0 |
| `npm --prefix frontend test` | 109 tests / 109 pass / 0 fail（基线 99，新增 10 条飞牛摘要） |
| `npm --prefix frontend run build` | 通过，`app.js` 329.51 kB（gzip 105.87 kB） |

### 浏览器（隔离 `scripts/next_preview.py` 夹具，Playwright Chromium）

| 脚本 | 结果 | 覆盖 |
|---|---|---|
| `tests/next_workbench_split_browser.cjs` | 通过（36 s） | 1440×900、390×844、320×800；工作台/日志/详情/剧照/停止重试/直接提交；旧 hash、带 `code`、operator 门控、空列表、跨页 39 选 38、隐藏暂停、键盘焦点、扫描无封面请求、隐私与溢出 |
| `tests/next_task_cover_scope_browser.cjs` | 通过（9 s） | 扫描父任务/计划/空/单片/子任务封面作用域，双视口 |
| `tests/next_fnos_scrape_browser.cjs` | 通过（29 s） | 飞牛同步空态/数据库缺失/进行中/失败恢复/设置展开/重复提交，双视口；未登录、状态与任务失败重试 |
| `tests/next_cover_edit_browser.cjs` | 通过（14 s） | 桌面/移动旋转、自由裁剪、恢复、横版、FC2、坏图、隐私 |

截图（同视口并列，工作区保留并随报告提交）：`docs/superpowers/reports/2026-12-13-integration/shots-integration/`
— `workbench/`（38，含 `desktop-22-operator-gate.png` 受限角色与 `desktop-*` admin 同视口）、
`cover-scope/`（10）、`fnos-scrape/`（23）、`cover-edit/`（22）。D 路的前后运行日志在
`shots-D/before.log`、`shots-D/after.log`（基线 vs 改后同一脚本输出；截图未入库）。

## 五、性能（docs/perf/154 相同输入，交替测量）

方法：基线工作区 `perf-baseline-8e8f31b` @ `8e8f31b` 与候选工作区交替各 3 个独立进程；
共用同一合成夹具（`/tmp/perf-int/fixtures`），84 / 1000 部，`--iterations 30 --clients 1 5`，
另有每进程冷启动 1 次与冷缓存阶段。重计时期间无其他基准脚本运行（另一 agent 的 Vite 端口占用
不影响本机 CPU 计时，已记录）。原始数据：`docs/perf/integration-20261213/{baseline,candidate}-{1,2,3}.json`。

### 影片库 / 详情（3 次中位数）

| 规模 | 场景 | 基线 p50 [范围] / p95 | 候选 p50 [范围] / p95 | 变化 |
|---|---|---|---|---|
| 84 | 首次（冷进程） | 68.41 [67.22–68.47] / 68.41 | 67.26 [66.13–68.08] / 67.26 | -1.7% |
| 84 | 热请求 200（30 次） | 10.92 [10.77–11.00] / 11.86 | 10.80 [10.72–11.13] / 11.73 | -1.1% |
| 84 | 热请求 304（30 次） | 10.06 [9.82–10.23] / 11.44 | 10.06 [9.82–10.06] / 11.28 | 0% |
| 84 | 外部新增影片 | 41.48 [38.12–42.21] / 64.41 | 39.60 [38.02–40.19] / 64.56 | -4.5% |
| 84 | 媒体服务器不可达 | 11.03 [10.77–12.06] / 11.53 | 11.08 [10.60–11.37] / 11.86 | +0.5% |
| 84 | 配置轮换 | 40.95 [39.39–41.60] / 43.45 | 40.56 [40.31–40.73] / 43.19 | -1.0% |
| 1000 | 首次（冷进程） | 107.30 [106.69–108.06] / 107.30 | 107.13 [106.22–108.72] / 107.13 | -0.2% |
| 1000 | 热请求 200（30 次） | 11.47 [11.44–11.56] / 12.37 | 11.38 [11.34–11.49] / 12.09 | -0.8% |
| 1000 | 热请求 304（30 次） | 10.70 [10.57–10.77] / 12.49 | 10.61 [10.59–10.77] / 11.99 | -0.8% |
| 1000 | 外部新增影片 | 77.78 [77.78–78.11] / 134.07 | 80.02 [79.96–80.07] / 131.98 | +2.9% |
| 1000 | 媒体服务器不可达 | 11.52 [11.38–12.36] / 12.50 | 11.85 [11.59–11.96] / 12.46 | +2.9% |
| 1000 | 配置轮换 | 149.21 [141.22–161.93] / 172.74 | 156.14 [155.76–156.38] / 163.36 | +4.6% |

- 每请求 SQL 与文件访问两边逐项相同：热请求 3 SQL、~21 `Path.stat`/`os.stat`、0 `scandir`、0 `open`；
  命中/未命中/重建均为 1/0/0；外部变更 15 SQL、1 次重建且新片 `visible:true`。
- 响应字节数完全相同：84 部 34925、1000 部 35435；304 响应 0 字节。
- 5 并发 p95：84 部 22.66 → 23.05 ms（+1.7%），1000 部 25.69 → 27.19 ms（+5.8%），均在 ±6% 噪声带；
  三次交替的候选内部范围为 22.0–27.9 / 25.4–28.8 ms（原始 JSON）。
- CPU（同进程热请求中位）：两边均 15.62 ms（Windows 15.6 ms 计时粒度，仅作量级参考）。
- 结论：没有可重复的持续退化；+2.9%/+4.6% 与基线三次间自身波动（141→162 ms）重叠，不归因于本分支。
- 本次计时在 `09a659e` 之后的运行树执行；其后只有测试断言与未引用 CSS 删除，不含运行时代码变化。

### 等价性（同一夹具，规范 JSON 对比）

- `check_overview_equivalence.py`：`groups_actress/groups_all/groups_library/groups_producer/groups_year/
  page_1/page_2/page_group_actress/page_last` 规范化结果 `base == cand`（True）。覆盖影片 ID、首次入库
  顺序、分页与缺口告警。
- `benchmark_fnos.py --films 1000 --dirs 4`（各 1 次，同一夹具）：
  `counts` 完全一致 —— full 1000/1000/0/0、incremental 0/0/0/0/1000（写 0、提交 4）、change 1/1/0/0/999、
  batch 50/0/50/0、dry 1000/1000/0/0。墙钟 9254.2 → 9256.0 ms（0%）、无变化 444.1 → 467.6（+5.3%，
  单次样本）、单变更 647.2 → 668.8（+3.3%）、dry 1432.4 → 1495.1（+4.4%）；SQL/写入 SQL/提交/listdir/stat
  逐项相同，`batch_paths_50` 的 stat 1212 vs 1512（候选更少，来自 B 的一次枚举）。原始
  `fnos-{baseline,candidate}.json`。
- `benchmark_stills.py --repeats 3 --count 8`：8 张产物 SHA-256 摘要两棵树完全一致，
  各 3 次内部稳定（`stable_digests: true`）；墙钟 745.8 → 711.4 ms，FFmpeg CPU 953.1 → 734.4 ms。
  原始 `stills-{baseline,candidate}.json`。

## 六、已消除 / 保留

### 已消除

- 四处同构递归合并 → `javsp_web/config_merge.py`（A）；秘密掩码与空密码留存仍在各调用方。
- 飞牛目录候选/单片匹配 → `fnos_bridge/video_match.py` 纯函数（B）；runner 的多候选查库与
  state 的单一代表语义保留。
- 补图两侧 fill_missing → 复用 `vendor/JavSP/javsp/stills_select.py` 的组迭代与整组切换（C）；
  下载事务/取消/进度/插件 public_images 仍在适配层，vendor 未反向依赖 Web。
- 工作台/详情导航分叉 → `pages/scrape-tabs.ts` 单表（D）；Organize 新建分支与 `taskView` 删除，
  任务详情与工作台各自布局保留。
- 飞牛摘要/完整页两套类型与文案 → `features/fnos/status.ts`（E）；删除 `types.Sync`，摘要不含配置、
  路径与日志。
- 黑帧检测两份实现 → `javsp_web/frame_quality.py`（F）；抽帧策略、缓存键、40 帧与硬解回退保留。
- 多处 `sys.path` 插入 → `javsp_web/vendor_access.py`（G）；延迟导入、路径优先级、独立验证器与
  子进程隔离保持原样。
- 旧工作台 CSS 死规则（9 个 class + 2 个媒体块）本轮删除。

### 保留（含理由）

- 7 个无消费者前端导出（见第三节）：基线既有、无调用证据、非本轮范围，登记而不删除。
- `/classic` 跳转、旧 hash 别名、`/health`→`/scrape?tab=health` 等路由：兼容既有书签。
- `_merge`/`_deep_merge` 别名导入：`javsp_web/ai_tools.py` 以 `server._deep_merge` 调用，属薄兼容层。
- 媒体库可用性逐请求 `os.stat`：删/缓存会引入外部删除/恢复的过期窗口，按 154 报告留作产品决策。
- `TaskLogPanel.tsx` 整文件无消费者但含完整日志视图：基线既有，保留待确认产品取舍。
- 三条共享 CSS 无可合并重叠声明，未为“统一”再造变量体系。

## 七、CI、容器与镜像

- 本机无 `docker` 可执行文件（`docker: command not found`），未本地构建镜像。整合分支
  `feat/integration-all-20261213` 与 `main` 均为 **`31b53bfb0e1dd24f44942ef85c197f16260854ca`**
  （`31b53bf`，普通 fast-forward 推送）时触发 GitHub Actions `Docker (fnos bridge)`：
  run [49024811194](https://github.com/cruz0407/javsp-web-fnos/actions/runs/49024811194)，
  `conclusion: success`，6m40s，head SHA 与上述一致。
- 同一 SHA 的镜像：`ghcr.io/cruz0407/javsp-web-fnos:sha-31b53bf` 与 `:latest` 指向
  **`sha256:69cac62c5087ec85c65b4ade0b25ae961547d0bee78976a12936640a0e3968de`**（OCI manifest，
  17 层，压缩层合计 544780693 字节）。镜像配置标签
  `org.opencontainers.image.revision=31b53bfb0e1dd24f44942ef85c197f16260854ca`，来源
  `https://github.com/cruz0407/javsp-web-fnos`。
- 容器内回归（同一 run，全部 success）：`/next`、旧 `/classic` 跳转与浏览器用例；
  兼容 API 与历史持久化用例；source health/crawler/copy/artwork 用例；SakuraMedia Host API 18；
  运行时浏览器/FFmpeg 冒烟；隔离升级与回滚演练；镜像体积对比与推送。未部署，未接触 NAS/生产。
- 本报告自身以 docs-only 提交追加在 `31b53bf` 之后，不改变代码内容；该追加提交随后触发的同一
  workflow 运行结果与镜像 digest 以最终 `main` SHA 的运行记录为准。
- `JavSPWeb.spec`：`javsp_web` 整目录与 `vendor/JavSP` 均作为 datas 打包，新模块静态导入可被
  PyInstaller 发现，无需改 hiddenimports。`Dockerfile` `COPY javsp_web ./javsp_web` 同样覆盖新模块。

## 八、回退点

| 回退目标 | 操作 |
|---|---|
| 单路 A | `git revert -m 1 d5f53e5`（或 revert 该路两个提交） |
| 单路 C | `git revert -m 1 e564da6` |
| 单路 B | 先 `git revert -m 1 e22a0f0` 撤补合，再 `git revert -m 1 387e848`；单撤补合会留下测试断言失败 |
| 补合 B | `git revert -m 1 e22a0f0`（若同时撤主线断言，追加 `git revert f707dbd`） |
| 单路 F | `git revert -m 1 658ceb9` |
| 单路 G | `git revert -m 1 c14d2f8` |
| 单路 D | `git revert -m 1 94c88ba 09a659e`（先 D 合并再 chore） |
| 单路 E | `git revert -m 1 3580646` |
| 全部 | 把 `main` 指回 `8e8f31b` 的普通 revert 合并，或继续使用基线分支；禁止强推/重置共享工作区 |

每路报告末节另有该路独立的 revert 命令与数据迁移说明（本整合无数据迁移）。

## 九、未验证项

- 真实飞牛影视数据库、真实 SMB/NFS 延迟与权限、真实 NAS 只读/断挂；浏览器中的飞牛进行中/
  失败恢复为拦截响应构造。
- 真实外站爬虫：全量套件中的 javbus/airav/javmenu/avsox/javdb/gyutto 失败为实时站点响应，
  两棵树共同存在，未逐个复测。
- FFmpeg 硬解（VAAPI/QSV/CUDA）与真实硬件；本机仅有软解。
- 生产 UI 与真实用户数据未触碰；320/390/1440 为 Chromium headless，无真机/Safari/Firefox。
- POSIX 大小写敏感文件系统、Landlock/seccomp 插件隔离、PyInstaller 冻结包运行、Docker 镜像
  摘要（待 CI）。
- 10000 部规模的本次交替测量未跑（84/1000 覆盖本轮改动路径；154 的 10000 部基线数据仍在
  `docs/perf/154/`，本轮改动未触及该热路径）。

## 十、复现命令

```sh
# 后端
python -m pytest -q
# 前端
npm --prefix frontend run typecheck
npm --prefix frontend test
npm --prefix frontend run build
# 浏览器（每条脚本自起隔离预览服务）
PYTHON=python node tests/next_workbench_split_browser.cjs
PYTHON=python node tests/next_task_cover_scope_browser.cjs
PYTHON=python node tests/next_fnos_scrape_browser.cjs
PYTHON=python node tests/next_cover_edit_browser.cjs
# 性能（两棵树交替，共用夹具）
python scripts/benchmark_library.py --sizes 84 1000 --iterations 30 --clients 1 5 --fixtures <fixtures> --output <out.json>
python scripts/benchmark_library.py --compare docs/perf/integration-20261213/baseline-1.json docs/perf/integration-20261213/candidate-1.json
python scripts/benchmark_fnos.py --films 1000 --dirs 4 --fixtures <fixtures> --output <out.json>
python scripts/check_overview_equivalence.py --output <out.json>
python scripts/benchmark_stills.py --repeats 3 --count 8 --fixtures <fixtures> --output <out.json>
```