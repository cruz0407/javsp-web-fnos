# #131 文案爬虫预设配置与番号恢复

## 基线

- `main` / `be8f2e98a599ac52010302970cd371ac625dca9e`
- 工作分支：`cruz0407/javsp-copy-crawler-config`
- 参考 #130：copy/plot-only 任务此前硬编码 DMM GraphQL + jav321，未读取预设已启用的 AirAV。

## 交付范围

1. 预设新增 `copywriting.copy_crawlers`，按保存顺序选择多个支持简介的来源；旧预设缺字段时仍为 `dmm → jav321`，显式空列表表示不抓取。
2. 手动补简介、copy-only 任务和完整刮削的文案阶段共用同一来源链；首个“同片且简介非空”命中即停止，不可达、未命中、空简介、错片继续下一个，并记录尝试源与跳过原因。
3. 新增 `/api/copy-crawlers` 注册表接口；预设“影片简介”页签提供可搜索、键盘可操作的多选下拉、上移/下移、移除、恢复默认和空列表说明。
4. 原爬虫选择页签的“添加爬虫”输入改为同一注册表的可搜索下拉，展示内置、修复版、自定义与停用/缺失状态；保留“资料来源 → 新建自定义爬虫”入口。
5. DMM 商品 ID 支持 `2` 前缀候选（例如 `SMRA-006 → 2smra00006`），候选详情仍按番号/`makerContentId` 校验后才采用。
6. 恢复 `300MIUM-*` 数字前缀：文件名识别与分组归一化修复；旧 NFO/旧任务只保留 `MIUM-*` 时，复制任务从原文件名恢复完整番号；查询归一化不修改库内显示，期数不一致仍拒绝写入。
7. 普通刮削、翻译梯队、人工简介保护、失败不覆盖路径保持不变。

## 关键改动

### 预设与注册表

- `vendor/JavSP/javsp/config.py`：`Copywriting.copy_crawlers: list[str] = ["dmm", "jav321"]`。
- `vendor/JavSP/config.yml`：新增默认值与顺序说明。
- `javsp_web/copy_crawlers.py`：默认值、顺序归一化、友好名称、内置/修复版/自定义注册表；自定义爬虫用 AST 静态判断是否写入 `plot`，不执行用户代码。
- `javsp_web/server.py`：`GET /api/copy-crawlers`，返回 `dmm`/`jav321` 内置项、可用内置与 fix、自定义、停用项及其原因。
- 旧预设读取时由基础配置补入默认列表；显式 `[]` 不会被替换。无数据库列新增，因此不需要 SQLite 迁移；预设仍为现有 JSON 存量格式。

### 来源链

- `javsp_web/movie_copy.py`：
  - `fetch_copy(..., crawlers=..., config=...)` 按顺序执行；结果使用 `CopyResult` 携带 `attempts`，错误 `CopyError` 同样携带尝试记录。
  - `dmm` 与 `jav321` 保持原有轻量实现；其他名称通过 `javsp.crawler_sources.load_crawler().parse_data()` 复用已注册爬虫。
  - 爬虫结果再次校验 `dvdid` 与目标一致，且简介非空才接受。
  - copy-only 服务端路径用预设配置作用域（全局锁序列化）复用代理、超时、FlareSolverr/人工验证和已导入请求链。
- `javsp_web/tasks.py`：copy 任务保存 `copy_crawlers` 快照；执行时写尝试日志和 `progress.copy.attempts`；人工简介按恢复后的完整番号与旧 `MIUM-*` 键同时检查。
- `vendor/JavSP/javsp/__main__.py`：完整刮削读取 `copy_crawlers`，空列表不进入文案阶段；应用结果携带尝试记录；人工保护兼容去掉数字前缀的旧键。

### DMM `2` 前缀

- `_dmm_copy` 依次尝试 `guessed` 与 `2<guessed>`，再进入搜索候选。
- 保留 `_identity_matches`/`_cid_matches` 校验：`SMRA-006` 的 `2smra00006` 只有在返回内容确为同一番号时才采用；错片仍返回 `NOT_FOUND`。

### 300MIUM 前缀

- `vendor/JavSP/javsp/avid.py`：普通带分隔符与紧凑番号识别允许 `1-4` 位数字前缀，`300MIUM-1436` / `300MIUM1436` 不再退化为 `MIUM-*`。
- `javsp_web/incremental.py`：分组 identity 接受数字前缀并归一为系列+期数，旧 `MIUM-1436` 与 `300MIUM-1436` 分组稳定；不修改库内显示值。
- `javsp_web/tasks.py::_copy_code_for`：旧任务若 NFO 只有 `MIUM-1436`，在文件名包含 `300MIUM-1436` 时恢复完整番号；其他系列不误用文件名番号。

### 前端

- `frontend/src/features/presets/fields.tsx`：共享 `SourcePicker`（搜索、上下键、回车、Esc、禁用项原因）与 `CopyCrawlersEditor`（顺序、移除、默认、空列表说明）。
- `frontend/src/features/presets/Presets.tsx`、`model.ts`：新页签接入、路径识别、重复/非法名称校验、默认列表。
- `frontend/src/organize/TaskInspector.tsx`、`features/film/FilmCopy.tsx`：显示实际来源和来源尝试记录。
- `frontend/src/features/presets/Crawlers.tsx` 未改动，保留原“新建自定义爬虫”入口；原预设页签的添加入口已变为注册表下拉。

## 测试证据

| 检查 | 结果 |
|---|---|
| `python -m pytest tests -q` | 1135 passed，6 skipped，4 failed；4 项均在基线 `be8f2e9` 干净工作树同样失败（见下） |
| 本改动相关后端子集 | `tests/test_movie_copy.py test_scrape_copy.py test_smart_copy.py test_copy_crawlers.py test_config_access.py`：85 passed，8 subtests |
| AirAV 隔离夹具 | 新增 `tests/fixtures/plot-fallback/airav-*.html`；覆盖首源不可达转 AirAV、错片拒绝、空简介继续、无异常但 `dvdid` 不一致仍拒绝 |
| DMM 回归 | `SMRA-006 → 2smra00006` 成功；错片仍拒绝；普通 cid 回归通过 |
| 300MIUM 回归 | 文件名识别、分组 identity、旧任务恢复、期数错拒绝、旧人工保护均有单测 |
| 前端 `npm run typecheck` | 通过 |
| 前端 `npm run test` | 79 passed |
| 前端 `npm run build` | 通过 |
| Chromium 1440×900 / 390×844 | 预设编辑、搜索、键盘添加、顺序、移除、恢复默认、保存重开、fix 源搜索均通过；无横向溢出 |

基线同样失败的 4 项（已在 `be8f2e9` 干净 worktree 逐项复现）：

- `tests/test_flaresolverr_api.py::BrowserApiTests::test_crawler_test_uses_chosen_preset_configuration`
- `tests/test_flaresolverr_api.py::BrowserApiTests::test_manual_test_receives_capability_and_extended_bounded_timeout_then_revokes`
- `tests/test_organization_log.py::OrganizationLogTests::test_task_detail_passes_stored_organizer_without_mutating_record`
- `tests/test_scrape_logging.py::ParserTests::test_fc2_missing_optional_fields_preserves_title_and_cover`

根目录全量 `pytest -q` 另含 `vendor/JavSP/unittest` 的实时网络用例；本机网络下 44 项站点 403/429/SSL/连接失败，与代码改动无关，未作为本次回归门槛。

### 截图

- `docs/previews/copy-crawler-config/desktop-preset-copy-crawlers.png`
- `docs/previews/copy-crawler-config/mobile-preset-copy-crawlers.png`
- `docs/previews/copy-crawler-config/desktop-preset-copy-picker.png`
- `docs/previews/copy-crawler-config/mobile-preset-copy-picker.png`
- `docs/previews/copy-crawler-config/desktop-preset-crawler-picker.png`
- `docs/previews/copy-crawler-config/mobile-preset-crawler-picker.png`

## 未验证 / 边界

- 未在真实 NAS 上复测 AirAV；AirAV 证据来自隔离 HTML 夹具和源码解析路径，未验证公网可达性。
- 未做 DMM `2smra00006` 与 `300MIUM-1436` 的公网实连复测；DMM 之外来源的线上可用性沿用现有健康探测。
- 未在 main 同提交构建 Docker 镜像；本地无 Docker CLI，需要 CI/`workflow_dispatch` 补 digest。
- 站点实时抓取类 vendor 用例依赖外部网络，本次未将其失败归因于本改动。
