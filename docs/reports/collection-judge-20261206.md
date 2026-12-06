# 内置合集影片判定（#109）

基线 `36a17b3`，分支 `feat/collection-judge`。目标是替代 SakuraMedia 插件
`sakuramedia_judge_collecttion_movie`：复用 JavSP 已有影片字段自动判定合集，人工判定优先，
既有影片懒判定，不改写原始影片元数据。生产不部署。

## 上游规则对照

上游证据来自公开市场与发布包，未运行上游二进制：

| 证据 | 内容 |
| --- | --- |
| 市场索引 | `tinypinglite/sakuramedia-plugin-market` 提交 `01e1ea92b41be3d28596179fbde04bca06a3d0f5` 的 `index.json` 与 `plugins/sakuramedia_judge_collecttion_movie.json` |
| 发布包 | `sakuramedia_judge_collecttion_movie-0.2.9.zip`，2026-11-17 发布，SHA-256 `2148b33ab612ca689e960934e935a2f477ad8b5aa049c10c550d4d19687ba009`，与市场索引一致 |
| manifest | `version 0.2.9`、Host API 18、`requires_python >=3.10,<3.11`、`settings_model DurationCollectionSettings` |
| 可读文档 | 包内 `README.md`、`manifest.json`、`i18n/zh-CN.json`、`i18n/en.json` |
| 实现形态 | 包内主体为 Nuitka 编译的 `cpython-310-linux-gnu` 扩展；市场仓库树只有索引、发布记录和包，没有插件源码目录 |

判定字段、默认值和语义：

| 字段 | 上游默认 | 匹配语义 |
| --- | --- | --- |
| `duration_threshold_minutes` | `300` 分钟 | 视频时长 `>= 300` 分钟 |
| `number_features` | `OFJE`、`DVAJ`、`CJOB`、`REBD` | 番号以任一前缀开头 |
| `suffix_number_features` | 空 | 番号以任一后缀结尾，例如 `-V` 命中 `STAR-600-V` |
| `tag_names` | 空 | 关联标签与任一名称精确匹配；多标签为「或」 |
| 规范化 | — | 前缀、后缀和标签忽略首尾空格与大小写 |
| 任务 | 每天 04:00 | 也可由宿主任意手动触发 |

手动语义：上游 README 明确“在 APP 内手动标记的合集和单体不会被此插件覆盖”。编译产物字符串还包含
`plugin_owner`、`is_collection`、`owner`、`skipped_owned` 以及测试名
`test_judge_movies_marks_only_collections_and_respects_owner`，与“跳过已有 owner、只写命中项”的说明一致。

**证据边界**：上游是 Linux Python 3.10 编译扩展，本轮未在 Linux 容器加载执行；以上语义来自公开 README、
manifest、i18n 和发布包静态字符串，不是运行时观测。市场仓库未提供插件源码，无法逐行核对实现。JavSP
按这些可公开核对的规则独立实现，不包含上游代码或二进制。

### 与上游的差异

- 上游未命中时不写入。JavSP 额外保存自动 `not_collection` 与 `unjudged`，用于「非合集 / 未判定」
  筛选和可解释原因；这只是附加状态，不会压过人工值。
- 上游由插件按日任务扫描；JavSP 在刮削成功后判定、读取时懒判定，并支持单部或批量重算，管理员和
  现有操作员角色可手动标记。
- 上游设置页可改阈值和列表；JavSP 在「系统设置 → 合集判定」提供管理员表单，并通过
  `PUT /api/library/collection/rules` 保存同一组规则，默认值仍为 0.2.9 的上游默认；保存后按需重算。

## 实现

### 后端

- 新模块 `javsp_web/collection.py`：
  - `Rules`、`evaluate()`：时长、番号前缀、番号后缀、标签的「或」规则，返回状态、命中规则、中文原因和置信度。
  - `duration_minutes()`：兼容爬虫写入的 `118`、`118分钟`、`1:30`；缺失或非数字视为未知，不伪造非合集。
  - `load_rules()` / `save_rules()`：读取与校验 `data/collection-rules.json`；缺省或损坏时回退上游默认，
    文件身份变化后自动失效缓存。
  - `film_key()`：优先输出目录，其次整理文件、输入路径、番号、任务 ID；重刮或重新索引后仍复用同一人工判定。
- 迁移：`task_store.connection()` 内 `CREATE TABLE IF NOT EXISTS film_collection`，字段为
  `film_key`、`manual_state`、`auto_state`、`auto_rule`、`auto_reason`、`auto_confidence`、
  `auto_at`、`manual_at`、`updated_at`。没有启动时全库回填；旧记录首次从影片库或详情读取时懒判定；
  重复执行幂等。
- 刮削成功钩子：`tasks._run_task()` 收尾时写侧车记录；异常只记录日志，不改变刮削状态。
- 自动重算只更新 `auto_*`；人工状态只由 `PUT .../collection` 或恢复自动改变。
- 原始 `tasks` / `library_films` 的 `summary`、`payload` 与影片元数据不改写，合集结果只存在侧车表和响应字段。

### API

| 方法与路径 | 权限 | 行为 |
| --- | --- | --- |
| `GET /api/tasks?view=overview&collection=collection\|not_collection\|unjudged` | 已登录 | 影片库合集筛选，保留原分页、搜索、分组和排序 |
| `GET /api/tasks/{id}` | 已登录 | 返回 `collection` 对象：有效状态、来源、人工值、规则、原因、置信度和自动结果 |
| `PUT /api/tasks/{id}/collection` | 管理员 / 操作员 | `{"manual":"collection"}`、`"not_collection"` 或 `null`（恢复自动）；请求体校验 |
| `POST /api/tasks/{id}/collection/recompute` | 管理员 / 操作员 | 单部重算，人工值保留 |
| `POST /api/library/collection/recompute` | 管理员 / 操作员 | 已有影片库记录批量重算，人工值保留 |
| `GET /api/library/collection/rules` | 已登录 | 回传当前阈值和前缀/后缀/标签 |
| `PUT /api/library/collection/rules` | 管理员 | 保存同一组规则；缺省字段沿用当前值，校验阈值与列表长度 |

### 界面

- 系统设置 → 合集判定（仅管理员）：编辑时长阈值、番号前缀集合和标签集合；支持保存、保存并重算、
  刷新回读。普通账号不显示入口，直接访问显示「权限不足」，保存 API 返回 403。
- 影片库：封面左上角显示「合集」标记；筛选栏新增「仅合集 / 仅非合集 / 仅未判定」。筛选写入 URL，
  与搜索、排序、分组、分页和返回位置恢复共存。
- 影片详情：标题区显示合集状态；「管理与诊断」内显示命中原因、来源和置信度，并提供
  「标记合集 / 标记非合集 / 恢复自动 / 重新判定」。
- 桌面与手机均验证无横向溢出；隐私模式仍只影响图片显示。

## 验证

| 项目 | 结果 |
| --- | --- |
| 后端重点测试 | `python -m pytest -q tests/test_collection_judge.py tests/test_library_catalog.py tests/test_task_store.py`：100 passed，6 subtests |
| 后端全量 | `python -m pytest -q tests`：837 passed，4 failed，5 skipped；4 项失败在基线 `36a17b3` 的独立 worktree 复现，均与本功能无关（2 项 FlareSolverr 路由 404、1 项 organizer `cover_status` 夹具、1 项 FC2 mock 响应） |
| 前端类型 | `npm --prefix frontend run typecheck`：通过 |
| 前端单测 | `npm --prefix frontend test`：60 passed |
| 前端构建 | `npm --prefix frontend run build`：通过 |
| 浏览器验收 | `tests/next_collection_judge_browser.cjs` 与 `tests/next_collection_rules_browser.cjs`：桌面 1440×900、手机 390×844 均通过 |

标签规则样本（仅标签触发）：

| 字段 | 值 |
| --- | --- |
| 番号 | `DEMO-023`（不命中 `OFJE/DVAJ/CJOB/REBD`） |
| 时长 | `90` 分钟（低于 300） |
| 标签 | `['剧情', '精选合集']` |
| 配置规则 | `tag_names=['精选合集']` |
| 自动结果 | `collection`，`rule=tag`，原因「标签命中 精选合集」，置信度 `0.99` |

该样本同时走直接判定、SQLite 侧车、`GET /api/tasks/{id}` 和浏览器详情；浏览器截图显示
「合集 · 自动判定：标签命中 精选合集」。

夹具覆盖：

- 自动为合集：时长 360 分钟；番号 `OFJE-021` 前缀命中；仅标签命中 `DEMO-023`。
- 自动为非合集：时长 118 / 126 分钟。
- 证据不足：无时长、番号、标签时返回 `unjudged`，详情显示「未判定」。
- 手动覆盖：自动合集改为人工非合集，刷新页面、重算、同一目录的重新索引任务、以及新进程读取 SQLite
  侧车后仍是人工非合集。
- 恢复自动：清除人工值后回到自动合集。
- 新入库：刮削成功钩子写侧车；旧记录首次读取懒判定。
- 重刮：同输出目录的新任务 ID 复用人工值。
- 权限：匿名请求 401；操作员可手动、单部重算和批量重算，但读取规则外的修改返回 403；无效状态 422，
  不存在影片 404；系统设置入口仅管理员可见。
- 规则表单：默认值回读、空时长被原生校验阻止、超长前缀被客户端拒绝、保存后刷新回读；普通账号
  直接访问显示「权限不足」，对应 PUT 返回 403。
- 元数据：判定前后 `library_films` 的 metadata 字段一致。

截图位于 `docs/previews/next-collection-judge/`：

| 文件 | 内容 |
| --- | --- |
| `desktop-library-collection-filter.png` | 桌面「仅合集」筛选与封面标记 |
| `desktop-settings-collection-rules.png` | 桌面管理员合集规则表单（默认值） |
| `desktop-settings-collection-rules-saved.png` | 桌面保存后刷新回读 |
| `desktop-film-detail-collection.png` | 桌面详情自动合集标记 |
| `desktop-film-detail-tag.png` | 桌面仅标签命中的自动合集与原因 |
| `desktop-film-detail-manual.png` | 桌面人工非合集、重算保持人工 |
| `mobile-library-collection-filter.png` | 手机筛选 |
| `mobile-settings-collection-rules.png` | 手机管理员合集规则表单 |
| `mobile-settings-collection-rules-saved.png` | 手机保存后刷新回读 |
| `mobile-film-detail-collection.png` | 手机详情自动合集 |
| `mobile-film-detail-tag.png` | 手机仅标签命中的自动合集 |
| `mobile-film-detail-manual.png` | 手机人工判定 |

## 交付与未验证

- 实现提交：`15a37fc42d48d9ece7026bc80c7f957c006f8d36`
- 标签验收提交：`df61ef051f8c229c4725e59960ccbd444d208b85`
- 设置页提交：`bc96a49e2faa09ec6cbf30bc2643f2e3a0dc3289`
- 分支：`feat/collection-judge`
- 同 SHA Docker 镜像：**未构建**。本机没有 `docker`、`podman` 或 `nerdctl`，无法生成与提交同 SHA 的镜像。
- 生产部署：未执行。
- 未验证：上游编译插件在 Linux 的真实运行；真实 NAS 媒体库和飞牛影视；Docker 镜像启动与容器浏览器验收。
