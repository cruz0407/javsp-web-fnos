# 演员与系列页（2026-12-05）

## 范围与边界

- 协调任务 `task_e443f22403a8`，dispatch `ctx_a015df533962`。
- 基线 `main` `aeffe3e`；工作树 `javsp-actor-series`，分支 `cruz0407/javsp-actor-series`。
- 只改新版前端影片库/影片详情、系列分组契约与隔离预览；没有改权限、任务执行、生产配置、刮削或媒体库写入语义，没有引入外部作品或额外服务，没有推送 `main`，没有部署。
- 演员链接沿用现有 `/library?by=actress&group=<原始组键>`，旧链接直接显示新的轻量页头；没有新增演员路由，避免复制 `Library` 的筛选/分页/返回恢复逻辑。
- 系列没有新增独立浏览目录；从影片详情的系列名称进入 `/library?by=series&group=<系列键>`，复用同一套列表、排序、分页、返回恢复和隐私模式。

## 数据核对：系列没有稳定标识

现有数据只保存系列显示名，没有可跨任务/媒体库稳定关联的系列 ID：

| 来源 | 字段/位置 | 结论 |
| --- | --- | --- |
| 本地刮削事件 | `progress.metadata.series`（`javsp_web/tasks.py`） | 原始显示名 |
| NFO | `<set><name>`（`javsp_web/incremental.py`、`javsp_web/tasks.py:_nfo_series`） | 原始显示名 |
| Emby/Jellyfin | `SeriesName`（`javsp_web/media.py:_movie_summary`） | 原始显示名 |
| 手动资料 | 可编辑字段不包含 `series` | 不新增可编辑语义 |

因此不伪造“系列 ID”。为减少同名误合并，系列键使用：

```text
trim(series name) + U+001F + trim(producer)   # producer 非空
trim(series name)                              # producer 为空
```

- 同名、不同制作商：键不同，绝不合并。
- 同名、同制作商：视为同一系列。
- 缺失 `series`：不生成系列组，影片详情不显示系列入口。
- 不做大小写折叠、别名解析、模糊匹配或跨字段猜测；现有数据无法区分同名同制作商的两个真实系列，这是已知边界。

## 实现

- `frontend/src/features/library/CollectionHeader.tsx`：演员/系列轻量页头。演员只在 `overview-groups` 已有 `avatar_id` 时显示头像；显示完整库内数量；系列显示制作商作为同名区分信息；提供返回影片库入口。
- `frontend/src/pages/Library.tsx`：`by=actress|series` 且选中组时以 `CollectionHeader` 替换普通“影片库”页头，保留原有搜索、排序、`LibraryResults` 无限分页、滚动/返回恢复和隐私模式；旧演员链接无需迁移。
- `frontend/src/library-url.ts`：新增 `groupLabels`（系列不进入分类导航）、`seriesKey`、`seriesParts`、`seriesRoute`；`parseLibrary` 接受 `by=series`。
- `frontend/src/pages/Film.tsx`：系列名称从纯文本改为可点击链接，目标为同系列影片列表；空系列仍不渲染。
- `javsp_web/task_store.py`：新增稳定的系列键/拆分、`series` 分组值、系列分组 SQL 条件；分组元数据包含 `producer`。
- `javsp_web/library.py`：分组条目使用统一 `group_entry`，支持 `overview-groups` 的精确 `group` 查询；系列按名称/制作商排序。
- `javsp_web/server.py`：`/api/tasks` 的 `group_by` 与 `/api/tasks/overview-groups` 的 `by` 接受 `series`；后者新增可选精确 `group` 查询，供页头读取单个组。
- `frontend/src/style.css`：页头、系列链接和移动端布局；隐私模式模糊演员头像。

## 验证

| 命令 | 结果 |
| --- | --- |
| `npm --prefix frontend run typecheck` | 通过 |
| `npm --prefix frontend test` | 39 通过（新增系列键/深链 2 项） |
| `npm --prefix frontend run build` | 通过；`app.css` gzip 9.73 kB，`app.js` gzip 102.69 kB |
| `python -m pytest -q tests/test_library_catalog.py tests/test_task_store.py` | 76 passed，6 subtests passed |
| `python -m pytest -q tests` | 733 passed，5 skipped，4 failed；4 项在基线 `aeffe3e` 干净工作树同样失败（见下） |
| `PYTHON=python node tests/next_actor_series_browser.cjs` | 桌面 1440×900、手机 390×844 通过 |
| `PYTHON=python node tests/next_preview_browser.cjs` | 既有桌面/手机全流程通过 |
| `PYTHON=python node tests/next_library_restore_browser.cjs` | 通过 |
| `PYTHON=python node tests/next_privacy_browser.cjs` | 通过 |

浏览器用例覆盖：

- 演员：旧 `/library?by=actress&group=林遥` 链接、完整数量大于首屏、精确组过滤、排序、续页、详情返回后的筛选/滚动/已载范围、无头像演员、`Abe Kanna` 现成头像及隐私模糊、空演员。
- 系列：影片详情系列链接、`by=series` 精确键、15 部系列跨页分页、返回恢复、同名不同制作商 `海岸系列` 不合并（15 部 vs 1 部）、空系列、缺少 `by=group` 时的入口提示。
- 每个截图前断言 `documentElement.scrollWidth` 等于 1440 或 390，桌面/手机均无横向溢出。

### 既存失败（不在本分支修复）

`tests` 全量中以下 4 项在基线 `aeffe3e` 的干净工作树同样失败，与本改动无关：

- `tests/test_flaresolverr_api.py::BrowserApiTests::test_crawler_test_uses_chosen_preset_configuration`
- `tests/test_flaresolverr_api.py::BrowserApiTests::test_manual_test_receives_capability_and_extended_bounded_timeout_then_revokes`
- `tests/test_organization_log.py::OrganizationLogTests::test_task_detail_passes_stored_organizer_without_mutating_record`
- `tests/test_scrape_logging.py::ParserTests::test_fc2_missing_optional_fields_preserves_title_and_cover`

## 参考对应表

只借鉴交互层级与信息组织，没有复制 Dart/TS 源码、整页结构或素材。版本按 2026-12-05 拉取的默认分支提交。

| 参考仓库/版本 | 许可 | 参考文件 | 借鉴点 | 本文实现 |
| --- | --- | --- | --- | --- |
| `tinypinglite/sakuramedia` @ `7dc41f323c6cdcc1583770763c1f8cde77d04d2a` | PolyForm Noncommercial 1.0.0 | `lib/features/actors/pages/actor_detail_page.dart` | 演员详情页把页头（头像/名称/作品数）与通用作品列表组合，列表保留筛选/排序 | `CollectionHeader` + 现有 `Library` 列表壳 |
| 同上 | 同上 | `lib/features/actors/widgets/actor_detail_header.dart` | 头像 + 名称 + 数量 + 资料行的轻量页头；无资料时不强造字段 | 仅在 `avatar_id` 存在时渲染头像，显示完整库内数 |
| 同上 | 同上 | `lib/features/movies/pages/series_movies_page.dart` | 系列页只显示系列名/总数，复用通用影片列表 | `/library?by=series&group=<键>` + `CollectionHeader` |
| `stashapp/stash` @ `6a55142d1d477b4d1af5f3d239afd3015b5d1b4d` | AGPL-3.0 | `ui/v2.5/src/components/Performers/PerformerDetails/Performer.tsx` | 详情页以实体页头进入作品集合；返回/筛选操作放在列表上下文 | 演员页头 + 原影片库搜索/排序/返回恢复 |
| 同上 | 同上 | `ui/v2.5/src/components/Groups/GroupDetails/Group.tsx` | 分组/系列详情先呈现实体名与数量，再列作品；不把同名组默认合并 | 系列键加入制作商，同名不同制作商保持独立 |

## 截图

目录 `docs/previews/next-actor-series/`，桌面 1440×900、手机 390×844：

- 演员页/旧链接：`desktop-actor.png`、`mobile-actor.png`
- 演员返回恢复：`desktop-actor-restored.png`、`mobile-actor-restored.png`
- 演员现成头像与隐私：`desktop-actor-avatar-privacy.png`、`mobile-actor-avatar-privacy.png`
- 演员空态：`desktop-actor-empty.png`、`mobile-actor-empty.png`
- 未知演员组（空组键）：`desktop-actor-unknown.png`、`mobile-actor-unknown.png`
- 系列页：`desktop-series.png`、`mobile-series.png`
- 系列分页：`desktop-series-pagination.png`、`mobile-series-pagination.png`
- 同名不合并：`desktop-series-namesake.png`、`mobile-series-namesake.png`
- 空系列：`desktop-series-empty.png`、`mobile-series-empty.png`
- 缺组入口：`desktop-series-no-selection.png`、`mobile-series-no-selection.png`

## 提交与 Docker

- 本报告与代码提交在同一分支 HEAD；最终 SHA 见交付消息。
- 本机无 Docker CLI，无法本地构建；使用仓库既有 `docker-fnos.yml` 的 `workflow_dispatch` 在本分支持有同一 HEAD SHA 上构建验证（非 main 分支只构建、不推送镜像），运行结果见交付消息。
- 没有启动对外本地预览；浏览器验收均使用隔离 FastAPI、临时 SQLite 与临时 Vite 构建产物。

## 未验证 / 风险

- 未连接真实 NAS、Emby/Jellyfin 或真实刮削数据；验收使用 60 部合成影片、隔离预览与本地 Chromium。
- 系列键依赖制作商消歧；同名且同制作商的两个真实系列仍会合并，缺失制作商的同名影片会单独成组。这是现有数据无系列 ID 的边界，不通过猜测补齐。
- 未新增系列分类目录；只能从影片详情进入系列列表，符合“只补所需筛选契约/route”。
- 未验证真实生产库的 1 万部规模性能；分组仍沿用现有全量 `_collection` 读取，与现有演员/片商分类一致。
