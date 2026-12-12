# 同名爬虫版本选择与静默覆盖修复（#143）

## 基线

- `main` / `de6273d8d19fda4d01d7304a11c29179924e3396`
- 工作分支：`cruz0407/javsp-crawler-version`
- 未编辑 `javsp_web/source_health.py`；#141 的探活预算文件保持原样。

## 同名脚本盘点（2026-12-12，只读 SMB）

只读盘点 `data/crawlers` 七个文件。逐文件按 SHA-256、注册名、站点和可核实历史发行版比对；未仅凭 `fix` 后缀、修改时间或同站点推断旧副本。

| 文件 | 注册名 | 站点 | SHA-256 | 与内置/历史发行版关系 |
|---|---|---|---|---|
| `airavfix.py` | `airavfix` | `airav.io` | `b47e05d7d3ac50b028b5b43d160d8c9c710decb23e22e39ba30708933251348d` | 与 `32f94d4` 分发原件逐字节一致；当前内置为 `edb0ea6b7863…` |
| `fc2fix.py` | `fc2fix` | `adult.contents.fc2.com` | `c13e4300ef0c75e0cb1becd52805821b3ef33fce1b75195f034e64e457350feb` | 无同名内置；历史中未找到该名称发行版，只能按自定义保留 |
| `jabusfix.py` | `jabusfix` | `www.javbus.com` | `c7845c5e43c81c2c300c52c83783075f2f5c59516bfda2c9b330ce2502f0c86e` | 与 `32f94d4` 分发原件逐字节一致；当前内置为 `c9f80d5de85c…` |
| `jav321fix.py` | `jav321fix` | `www.jav321.com` | `1ea488daec1ed32fbb6465947d28f3a1c0e8ec5ddcf21bae0c1ccd854e76f278` | 与 `32f94d4` 分发原件逐字节一致；当前内置为 `5dc137eaf566…` |
| `javdbfix.py` | `javdbfix` | `javdb575.com` / `javdb.com` | `2499bce54e11ace916433bdc56b742c20e4dd4c1c02ac9c5022749311bf681c0` | 与 `32f94d4` 分发原件逐字节一致；当前内置为 `ba8df622ebdd…` |
| `javlibfix.py` | `javlibfix` | `www.javlibrary.com` | `05926c88303b6c9402c4173ea6e917ba18025f8cefc43bb94707d81c0c4b63f1` | 与 `32f94d4` 分发原件逐字节一致；当前内置为 `aab9d4549c9e…` |
| `javmenufix.py` | `javmenufix` | `mrzyx.xyz` | `edf2ecaade22fd9f9a2e705b171bd1ca9974736ee6434238fa02dd2e8d489f76` | 无同名内置（内置名为 `javmenu`）；历史中未找到该名称发行版 |

五个同名文件全部命中已记录的旧发行版哈希，因此按规则跟随可用内置新版；`fc2fix`、`javmenufix` 名称不同，保持自定义。七份文件哈希在验证前后不变。

现网预设：创建时选择 `normal` 包含 `jabusfix`、`airavfix`、`javdbfix`、`javlibfix`、`jav321fix`；文案链为 `dmm → jav321 → airavfix`；生产 `config.yml` 的 `copywriting` 为空，按默认 `dmm → jav321`。

## 解析入口与缓存

- 新建 `javsp_web/crawler_resolution.py`：唯一解析内置/自定义同名版本、显式选择、旧发行版、缺失/停用、自动回退和短哈希；不向前端返回路径。
- 普通刮削、补简介、探活、单源测试、封面搜索、扫尾子进程都通过 `JAVSP_WEB_SOURCE_CHOICES` 或 resolver 加载同一版本。
- `vendor/JavSP/javsp/crawler_sources.py` 的自定义模块缓存在 mtime/size 变化时重载，避免 UI 改写脚本后仍运行旧模块。
- `storage.effective_crawler_selection` 与预设保存/重开共用同一解析；自动迁移只重置受影响的同名来源熔断，不批量重置。
- `source_health.py` 未改；探活一致性通过 `health_probe._apply_source_choice` 最小接线，未触碰 #141 的探活预算。

## 行为

- 无冲突：只有一个版本时行为不变；仅有自定义来源时继续使用自定义文件。
- 同名内置/自定义都可用且用户未显式选择：默认使用当前镜像内置版，不比较时间戳、来源或是否旧自定义；`javlibfix`、`airavfix` 等 NAS 同名旧脚本不再覆盖内置版。
- 已持久化的非显式选择（旧配置自动带入、无法证明用户操作）按新策略重新计算；选择变化时只重置该来源熔断，让新版本重新探活。
- 内置版本不可用/缺失时才回退自定义并提示；显式选择缺失时明确报告不可用，不静默换到另一个版本；不重新启用停用项。
- 内置或自定义文件内容变化（包括镜像升级后内置版本变化）会更新记录的有效版本哈希并重置该来源熔断；重启后从设置文件恢复同一选择。
- 资料来源页展示内置/自定义、当前生效、完整短哈希、冲突提示和切换/自动解析按钮；管理员切换后只重置该来源熔断。
- 预设文案页显示实际生效版本、短哈希、旧副本提示、全不可用提示；预设顺序不变；列表能力与实际加载一致。
- 助手/夹具来源模块 `health`、`mirrors`、`parsing` 不再被列为可刮削来源。

## 默认策略增量（合并 #141/#143/#144 后）

需求变更：同名未显式选择必须跟随镜像内置最新，不再保留“未知来源旧自定义”例外。

- `resolve_source` 只信任 `explicit=True` 的决定；非显式 `choice` 一律重新计算。两版本都可用时选内置，`in_use` 不再影响结果。
- `ensure_same_name_decisions` 把旧的非显式自定义选择迁移为内置，并记录 `built_in_sha256`、`custom_sha256`、`effective_sha256`；显式选择只补哈希，不改选择。
- 首次自动迁移或有效版本哈希变化时调用 `source_health.reset_source(name)`，仅重置该来源，避免旧自定义的失败计数/熔断压制 #141 的慢成功恢复。
- 内置停用/缺失：自动策略回退自定义并保留“不会自动重新启用内置”的提示；显式选择则报告不可用。
- `tests/test_crawler_resolution.py` 覆盖旧自动自定义迁移、显式选择保留、内置升级重置、重启后读取持久化决定，以及 `javlibfix`/`airavfix` 实际加载路径、短哈希与列表能力一致。
- `tests/test_config_access.py` 覆盖新建同名自定义文件仍可被发现，但默认生效内置；显式切换自定义/自动解析均立即生效。

## jav321、逐源状态与任务详情

- `movie_copy` 现将超时、HTTP、拒绝/人工验证、服务不可用、解析、未收录、错片、同片无简介分别分类；Jav321 与 Jav321（修复版）保持独立。
- 识别 Jav321 省略数字前缀的番号（`300MIUM-1457` ↔ `mium-1457`），但仍拒绝不同期数（`1436` ≠ `1437`）。
- 修正 Jav321 当前页面结构：描述位于详情面板的嵌套 `col-md-12`，并排除播放器脚本；详情面板不再取到相关推荐。
- 尝试记录保留顺序、状态、脱敏原因、建议、实际版本短哈希；成功记录仍保留早先失败尝试。
- 摘要区分：成功、全部无简介、全部请求失败、混合失败、无来源；无简介不计为渠道故障。
- 兼容旧记录：旧 `attempts` 只有 `status` 时仍可渲染；旧事件没有摘要时不崩溃。

## Gyutto

- `producer`、`genre`、`publish_date` 先初始化，可选字段缺失不再 `UnboundLocalError`/`IndexError`。
- 空 `dt` 节点跳过；标题、详情容器缺失时明确 `WebsiteError`；403/429 为 `SiteBlocked`，404 为 `MovieNotFoundError`，5xx 为站点错误；错误页不再作为成功解析。
- 新增夹具 `tests/fixtures/gyutto/{normal,partial,error}.html`，覆盖正常、缺可选字段、错误页、403/404。

## 验证

| 检查 | 结果 |
|---|---|
| `python -m pytest tests/test_copy_crawlers.py tests/test_source_health.py tests/test_movie_copy.py tests/test_scrape_copy.py tests/test_crawler_resolution.py tests/test_gyutto.py tests/test_config_access.py -q` | 105 passed，13 subtests |
| 全量 `python -m pytest tests -q` | 1241 passed，6 skipped，5 failed；其中 1 项为本次漏导入 `DATA_DIR`，已修复并用 `tests/test_flaresolverr_api.py` 重跑确认（5 passed）；其余 4 项为既有基线失败（见下） |
| `npm run typecheck` | 通过 |
| `npm run test` | 94 passed |
| `npm run build` | 通过 |
| 浏览器 1280×900 / 390×844 | 资料来源同名冲突、内置/自定义切换、自动解析、预设文案实际版本/提示、任务详情逐源记录均通过；无横向溢出 |

浏览器截图：

- `docs/previews/same-name-crawler-143/desktop-sources.webp`
- `docs/previews/same-name-crawler-143/mobile-copy-chain.webp`

全量测试中与本改动无关的既有失败：

- `tests/test_flaresolverr_api.py::BrowserApiTests::test_crawler_test_uses_chosen_preset_configuration`
- `tests/test_flaresolverr_api.py::BrowserApiTests::test_manual_test_receives_capability_and_extended_bounded_timeout_then_revokes`
- `tests/test_organization_log.py::OrganizationLogTests::test_task_detail_passes_stored_organizer_without_mutating_record`
- `tests/test_scrape_logging.py::ParserTests::test_fc2_missing_optional_fields_preserves_title_and_cover`

## 真实补简介实测（隔离数据目录）

临时视频与空简介 NFO，使用工作台 `tasks._run_copy_task`，文案链 `jav321`，未写生产。补简介过程只改 `plot/originalplot`，标题保持不变。

| 番号 | DMM | Jav321 同片校验 | AirAV | NFO |
|---|---|---|---|---|
| `PPPD-451` | 未找到 | 成功，190 字，`https://www.jav321.com/video/pppd00451` | 未进入（前面已成功） | 写入简介，标题保持 |
| `300MIUM-1457` | 未找到 | `mium-1457` 同片，但详情无简介 | 403 拒绝（`blocked`） | 未写入，空简介保持 |
| `300MIUM-1436` | 未找到 | `mium-1436` 同片，但详情无简介 | 403 拒绝（`blocked`） | 未写入，空简介保持 |

NAS 旧 `jav321fix.py` 对 `300MIUM-*` 直接报“搜索响应中没有匹配的影片详情”，也不尝试无前缀详情；当前内置 `jav321` 能识别同片但取不到简介。两者差异已记录，未回写用户脚本。

`300MIUM-1436` 独立核对：Jav321 当前标题尾缀 `case.34`、`配信開始日 2026-12-04`、厂商 `プレステージプレミアム`；本地 NFO 同番号、同日期、同厂商、同 `case.34`，当前未复现 `case.35`，因此不写入。AirAV 历史 `hid` 170472、QC-DB-122737、QC-DB-126910 因 403 无法核对，保留为缺口；现网渠道健康记录 `airavfix` 探活为 `not_found`。

## Docker 同 SHA 验证

本机无 Docker CLI，使用分支 `cruz0407/javsp-crawler-version` 的 `docker-fnos.yml` `workflow_dispatch`：

- 代码 SHA：`87aa9046ebd007757c7403ee14f716c209626471`
- 运行：<https://github.com/cruz0407/javsp-web-fnos/actions/runs/48949620563>
- 结果：success，5m27s
- `javsp-web-fnos:verify`：538,432,981 bytes
- `javsp-web-fnos:sakura-verify`：558,371,540 bytes
- 构建、浏览器/媒体组件 smoke、SakuraMedia API 18、隔离升级/回滚、兼容 API 与 `/next` 容器浏览器测试全部通过。

首次同 SHA 运行在“隔离升级/回滚”失败：`recover_interrupted_tasks` 因 `python -m javsp_web.server` 与 uvicorn 字符串导入各执行一次，把同一中断任务计数为 2。已改为同进程按任务 ID 幂等恢复；复跑全绿。该修复已包含在 `87aa904`。

## 未完成 / 边界

- 本报告提交晚于 `87aa904`，仅文档变化；运行代码与 Docker 验证提交一致。
- 未部署生产、未改动生产 DB/NFO/脚本、未重跑历史失败任务、未新增文案源。
- AirAV 实站 403 人工验证入口保留，未绕过；真实 NAS 出口下的 AirAV 结果待有权限环境复核。
