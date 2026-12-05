# 影片系列改按番号字母前缀分组（2026-12-05）

## 范围与边界

- 协调任务 `task_81468717fdfc`，dispatch `ctx_4e71a5b4e0f2`。
- 基线 `main` `19e86a4`；工作分支 `feat/series-prefix`。
- 只改新版前端详情/影片库、分组筛选契约与隔离预览夹具；没有改刮削器、任务执行、权限、媒体库写入或生产配置，没有覆盖任何 NFO 文件/字段，没有部署。
- NFO `<set><name>`、Emby `SeriesName` 和任务事件里的 `progress.metadata.series` 保持原值；页面与分组不再使用它们作为系列显示名。

## 根因

旧实现把「系列」当成 NFO/Emby 提供的原始显示名：

- 详情直接显示 `progress.metadata.series`。
- 影片库按 `trim(series name) + U+001F + trim(producer)` 分组，用制作商区分同名系列。
- 本地旧记录、不同来源的系列名写法不一致时，无法按用户要求的番号前缀聚合；`CJOD` 与 `CJODE` 也没有共享的解析规则。

用户规则是番号开头字母，因此旧键既不是稳定标识，也不是用户要的系列。

## 规则

```text
series = 番号开头连续的 ASCII 字母，统一大写；遇到数字/连字符/空格等第一个非字母即停止
```

| 番号 | 系列 |
| --- | --- |
| `CJOD-522` | `CJOD` |
| `cjod-001` | `CJOD` |
| `  CJOD-777  ` | `CJOD` |
| `CJODE-001` | `CJODE` |
| `ABC2-009` | `ABC` |
| `123-456`、`-ABC-1`、空值 | 无系列 |

- 取完整字母段，不截固定长度，所以 `CJOD` 与 `CJODE` 不会合并。
- 无开头字母时留空：详情不渲染系列入口，分组不生成空系列组。
- `FC2-...` 按同一规则得到 `FC`（开头两个字母），本轮没有为 FC2 做特例；这是规则边界，不是新语义。
- 旧复合深链（`group=<系列名>\u001f<制作商>`）不再对应新的前缀键；本轮只保证新前缀链接与大小写兼容，未迁移历史外链。

## 实现

| 文件 | 变更 |
| --- | --- |
| `javsp_web/series_prefix.py` | 新增共享 Python 解析：`series_prefix(identifier)`，返回大写开头字母段或空串。 |
| `javsp_web/task_store.py` | 系列分组值改为 `metadata.dvdid` 的前缀；SQL 精确筛选用 `substr(dvdid,1,len)=prefix AND substr(dvdid,len+1,1) NOT GLOB '[A-Z]'`；移除旧的系列名+制作商复合键。 |
| `javsp_web/library.py` | 影片库分组/筛选走同一 `_group_values`；`by=series` 的 `group` 统一归一为大写前缀，小写旧链接可用；系列组不再带制作商。 |
| `frontend/src/library-url.ts` | 新增镜像解析 `seriesPrefix` 与 `seriesRoute(identifier)`；移除 `seriesKey`/`seriesParts` 复合键。 |
| `frontend/src/features/film/FilmDetail.tsx` | 详情「系列」从 `meta.dvdid` 计算，显示/跳转均用前缀；不再读取 `meta.series` 做展示。 |
| `frontend/src/features/library/CollectionHeader.tsx` | 系列页头显示前缀，不显示制作商；大小写链接通过后端归一后显示规范前缀。 |
| `scripts/next_preview.py` | 隔离夹具改为 `CJOD-522`、另一部 `CJOD`、相似前缀 `CJODE-003`、其余 `DEMO-*`；NFO 系列仍写 `海岸系列`，用于证明页面不采用 NFO 系列名。 |
| 测试 | 新增 `tests/test_series_prefix.py`；更新 `tests/test_task_store.py`、`tests/test_library_catalog.py`、`frontend/tests/client.test.ts` 与四个浏览器用例。 |

后端详情 API 没有新增/改写 `series` 字段：NFO/Emby 原始系列仍原样返回，前端只按番号前缀展示。这样既满足页面规则，也不破坏 NFO 元数据。

## 验证

| 命令 | 结果 |
| --- | --- |
| `python -m pytest -q tests/test_series_prefix.py tests/test_task_store.py tests/test_library_catalog.py tests/test_incremental.py tests/test_media.py` | 128 passed，12 subtests passed |
| `npm --prefix frontend test` | 43 passed |
| `npm --prefix frontend run typecheck` | 通过 |
| `npm --prefix frontend run build` | 通过；`app.js` gzip 102.74 kB |
| `PYTHON=python node tests/next_actor_series_browser.cjs` | 桌面 1440×900、手机 390×844 通过 |
| `PYTHON=python node tests/next_film_detail_browser.cjs` | 桌面/手机详情布局、缺系列、灯箱、隐私通过 |
| `PYTHON=python node tests/next_preview_browser.cjs` | 桌面/手机全流程通过（含片商分组数量更新） |
| `PYTHON=python node tests/next_library_restore_browser.cjs` | 通过（片商分组数量更新） |

后端用例覆盖：

- `CJOD-522`、`cjod-001`、`  CJOD-777  ` 合并为 `CJOD`；`CJODE-001` 独立；`ABC2-009` 为 `ABC`；`123-456` 无组。
- `group_by=series` 的 SQL 筛选、`overview-groups` 精确组、小写 `cjod`、不存在前缀 `CJODX`。
- 详情 API 的 `metadata.series` 仍返回任务/NFO 原值，不被前缀覆盖。

浏览器用例覆盖：

- 详情 `preview-002` 的 NFO 系列是 `海岸系列`，页面显示 `CJOD` 并进入 15 部 `CJOD` 库集合。
- `preview-003` 的 `CJODE` 单独成组，只有 1 部，不与 `CJOD` 合并。
- `CJOD` 集合复用库搜索/排序/分页/返回恢复；小写 `group=cjod` 正常显示 `CJOD`；`CJODX` 空态；缺少 `by=group` 时仍提示从详情进入。
- 每个截图前断言滚动宽度等于 1440/390，桌面/手机均无横向溢出。

截图目录 `docs/previews/series-prefix/`：

- 详情：[桌面](../previews/series-prefix/desktop-detail.png) · [手机](../previews/series-prefix/mobile-detail.png)
- 系列库：[桌面](../previews/series-prefix/desktop-series.png) · [手机](../previews/series-prefix/mobile-series.png)
- 分页：[桌面](../previews/series-prefix/desktop-series-pagination.png) · [手机](../previews/series-prefix/mobile-series-pagination.png)
- 相似前缀 `CJODE`：[桌面](../previews/series-prefix/desktop-series-similar-prefix.png) · [手机](../previews/series-prefix/mobile-series-similar-prefix.png)
- 空系列：[桌面](../previews/series-prefix/desktop-series-empty.png) · [手机](../previews/series-prefix/mobile-series-empty.png)
- 缺组入口：[桌面](../previews/series-prefix/desktop-series-no-selection.png) · [手机](../previews/series-prefix/mobile-series-no-selection.png)

## Docker / 提交

- 本机没有 `docker` 命令，未在本地构建同 SHA 镜像。
- 提交后推送 `feat/series-prefix`，用 `.github/workflows/docker-fnos.yml` 的 `workflow_dispatch` 在同一 HEAD SHA 构建 `linux/amd64` 镜像并运行容器内浏览器/后端回归；非 `main` 分支只构建验证、不推送镜像。运行记录见交付消息。
- 未合入/推送 `main`、未部署；`main` 与镜像合入由协调方按交付流程处理。

## 未验证 / 风险

- 未连接真实 NAS、Emby/Jellyfin 或真实刮削数据；验收使用 60 部合成影片、隔离 FastAPI/SQLite 和本地 Chromium。
- 旧复合系列深链不迁移；旧链接会显示原键名但匹配 0 部。新链接统一为 `/library?by=series&group=<前缀>`。
- 无 `dvdid` 的旧记录不会从 NFO 系列名或标题猜测前缀，因此不显示系列；这是“按番号”规则的直接结果。
- `FC2-*` 得到 `FC`，不是 `FC2`；如产品要特殊处理 FC2，需要另立规则。
- 未测真实生产库 1 万部规模的分组性能；本轮沿用现有全量 `_collection` 读取，与演员/片商分组一致。
