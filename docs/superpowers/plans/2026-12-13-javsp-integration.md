# JavSP 多模块整合与去冗余实施计划

> **For agentic workers:** 使用 Superpowers executing-plans 逐项执行。ompbot 负责并行隔离、合并和一次整体验证，GPTBot 独立验收。

**目标** 同一操作从工作台、详情、补图或飞牛入口发起时，选择同一影片、采用同一规则、给出一致的结果与恢复方式。保留既有书签、人工编辑和用户配置。

**架构** 纯规则只保留一个实现，内核负责采集与候选决策，Web 持有权限、持久化和重试，飞牛持有外部库匹配及同步状态，React 消费明确的接口。SakuraMedia 风格的界面和 Sakura 插件运行时分开验收。

**技术栈** Python / FastAPI / SQLite / Pillow / FFmpeg，React 19 / React Router 7 / TanStack Query 5 / Vite，Docker。基线 cruz0407/javsp-web-fnos main 8e8f31b3c7190a0b9b9fdeb6f41812ea8786b80b，2026-12-13。

## 一、审查结论与取舍

本轮按基线文件树检查路由、关键函数和调用点，并用 Python AST 对比跨文件函数体。下面区分确认重复、可合并候选和需要验证的差异。没有把静态线索算作线上故障或承诺性能收益。

|入口|目前的分界|用户可能看到的影响|负责|
|---|---|---|---|
|预设保存→刮削→补简介|四个相同递归合并实现|改一处可能只在一个入口生效|A|
|扫描→NFO→飞牛|目录候选和单片选择分别实现|多片、分段、离线时可能对错片|B|
|正常下载→中断→补图|已有 rank_groups，还有两套 fill_missing|修复回退时容易遗漏重试|C|
|整理与刮削→详情→返回|旧表单分支和现有工作台共存，三层样式|重复维护，返回后筛选或布局漂移|D|
|飞牛摘要→完整同步页|同一 API 的两份类型、两处刷新逻辑|状态、权限、错误提示可能不一致|E|
|预览、剧照、人工编辑|黑帧检测重复，人工保护分两类|阈值漂移、备份误覆盖风险|F|
|插件、爬虫与打包|多处初始化模块路径，存在独立子进程|运行环境改变后选源不同|G|

选择按边界渐进收敛。只换皮能很快改善外观，但保留两套行为。整体重写会同时改变索引、插件、UI 和回滚方式。优先抽纯函数与共享视图模型，保留不同的存储、授权和副作用。README.md:120、server.py:673 与 Dockerfile:55 表明经典入口已做兼容跳转，禁止因名称含 classic/next 就删除。禁止把所有任务、路径或图片统一为一个万能类型。

## 二、调度和共用检查

- [ ] 调度者先 git fetch origin，记录 git rev-parse origin/main、git status --short、git worktree list 与开放 PR。基线变化对比 git diff --stat 8e8f31b..origin/main 后再开独立工作区。模型 ali/deepseek-v4.1-flash-1017。复用一个验收事项。
- [ ] 第一波 A/B/C/D/E 同时开始，F/G 同时只读或资源空出即接力。A 独占 tasks.py、server.py、config_validation.py，C 先在内核和测试完成，A 交付后基于 A 提交接 Web。E 独占 ui.tsx、types.ts、features/fnos，D 不碰这三处。F 独占两个本地生成模块及编辑器 Python，G 第一波仅测试、审计，后续与 A/F 顺序移交。共享脚本、全局 CSS、路由注册、依赖文件、CI、总报告仅整合者动。
- [ ] 每路先保存旧输出，再添加锁定行为的测试。实际缺陷应先看到预期的失败，等价重构先记绿基线。分开提交测试、最小实现及结果，禁止删断言、放宽过滤或引入无依据的新抽象。每路结果写 docs/superpowers/reports/2026-12-13-integration/对应字母.md，记录命令、输入、前后值、提交、未测及撤销办法。
- [ ] 必需 Git、仓库现有 Python 依赖、Node 22.12+、npm ci、隔离临时数据、浏览器和 CI。可选本机 FFmpeg/硬件与真实平台只影响对应验证。无外站、NAS 或生产凭据依赖。合成夹具，禁止使用生产写路径、泄露 URL 凭据、自动迁库、动生产或部署。

## 三、分路实施清单

### A 配置语义与预设 P0

javsp_web/config_validation.py:119、movie_copy.py:216 的 _merge 与 server.py:883、tasks.py:1695 的 _deep_merge 同构。

- [ ] 新增 tests/test_config_merge.py，以嵌套字典、空字典、显式 false、0、null、列表和未知插件字段对照四入口，校验原对象不被修改。
- [ ] 先在基线运行下方命令，保存结果。
- [ ] 新增 javsp_web/config_merge.py 的 merge_config(base, override)，只有两边是 dict 才递归，其余覆盖；保留未改动项的现有复制语义。替换四处，扫描私有函数导入，有外部引用时保留薄别名。
- [ ] 对照默认、用户、预设、任务覆盖顺序及补简介翻译引擎顺序。秘密字段掩码与空密码留存仍归各调用者。不要合并不同来源的权限处理。
- [ ] 重跑并记录差异，只提交本路文件。

```bash
python -m pytest -q tests/test_config_merge.py tests/test_config_access.py tests/test_config_validation_messages.py tests/test_movie_copy.py tests/test_task_store.py
```

### B 飞牛与片库识别 P0

javsp_web/fnos_bridge/runner.py:130、202 从 listdir 选择视频，state.py:172 另用 iterdir、is_file 和 casefold。incremental.py:156 从视频找 NFO 是反向查找。

- [ ] 扩展 tests/test_fnos_incremental.py，覆盖同名优先、大小写、movie.nfo、CD1/2、同番号不同文件、混合目录、伪装成 .mp4 的目录、空目录、权限失败、断挂恢复。按不同枚举顺序重复。
- [ ] 先在基线运行下方命令，保存结果。
- [ ] 在 fnos_bridge/video_match.py 提取只接收候选的纯匹配函数，复用 scrape_status.movie_file_key。runner 保留多候选查库，state 保留单一代表语义。签名、实际写入指向同片，歧义给原因并跳过。不要为每个候选新增网络 stat。
- [ ] 用临时库验证 dry-run 零写、增量无变化零写、失败保留基线、恢复不重复。对比 1000 部扫描目录读取和 SQL，路径映射、播放记录与删除规则不得变化。
- [ ] 重跑并记录差异，只提交本路文件。

```bash
python -m pytest -q tests/test_fnos_bridge.py tests/test_fnos_incremental.py tests/test_fnos_path_map.py tests/test_fnos_database.py tests/test_library_catalog.py
```

### C 剧照与补图 P0

vendor/JavSP/javsp/__main__.py:780 与 javsp_web/tasks.py:3954 都有 fill_missing。已有 stills_select.py 和 _retry_still_selection。

- [ ] 给 tests/test_cover_progress.py 和 test_placeholder_artwork.py 共用同一参数集，比较请求顺序、总数、成功 URL、失败位置、重复数及重试次数。
- [ ] 先在基线运行下方命令，保存结果。
- [ ] 优先复用 stills_select.py，抽取分组迭代、已尝试集合和整组切换决策。输入有序组、已有成功数和逐 URL 结果，输出下一动作及实际采用组。下载事务、取消、进度事件、插件 public_images 仍在各自适配层。禁止 vendor 反向依赖 Web。
- [ ] 复现 FPRE-251 的 20/22/20，剔除封面两张后首组仅20次。5败→3成应3/3，第三组0次，再补0次。覆盖重叠失败 URL、部分缺口、内容重复、旧扁平任务、中断和禁用，检查不把候选当实际产物。
- [ ] 重跑并记录差异，只提交本路文件。

```bash
python -m pytest -q tests/test_cover_progress.py tests/test_placeholder_artwork.py tests/test_sakura_artwork.py tests/test_core_provenance.py
```

### D React 页面与视觉一致性 P1

frontend/src/main.tsx:159–164 将 organize 和 scrape 交给 Workbench，Organize.tsx:52 仍保留新建分支。Workbench.tsx 同时加载 scrape.css、workbench.css、next-workspace.css。

- [ ] 用 git grep 检查动态引用、预览和深链。扩展 tests/next_workbench_split_browser.cjs，录入旧 hash、带 code、权限不足、任务返回、刷新、空列表和跨页选择。
- [ ] 先在基线运行下方命令，保存结果。
- [ ] 确认无调用后移除 Organize 的新建分支及无用参数，由整合者同步 main.tsx 调用。保留任务详情与工作台各自布局。对照 ScrapeChrome.tsx、Workbench.tsx 的 tab 和权限，提取同源导航表，保留刮削预设、资料来源独立入口。
- [ ] 列出三份 CSS 同选择器同媒体条件的最终样式。只合已证明重叠的声明，统一标题、主次按钮、状态色、焦点、空态与间距。比较 1440/390/320 宽、隐私、深色、键盘、长路径。验证39选减1只处理38、隐藏暂停、扫描无封面请求。
- [ ] 重跑并记录差异，只提交本路文件。

```bash
npm --prefix frontend run typecheck && npm --prefix frontend test && npm --prefix frontend run build
```

### E 飞牛状态与交互 P1

frontend/src/ui.tsx:156 直接查询同步状态，types.ts:114 Sync 与 features/fnos/model.ts:59 BridgeStatus 分别声明。pages/FnosBridge.tsx:103–147 有轮询和手动补拉。

- [ ] 新增 frontend/tests/fnos-summary.test.ts。模拟空历史、同步、待恢复、自动等待、预演、部分失败、无权限、离线和迟到响应，核对摘要与完整页可见字段。
- [ ] 先在基线运行下方命令，保存结果。
- [ ] 复用 features/fnos/api.ts 的 bridgeStatusPath 与既有查询键。按实际响应提取共享字段及纯状态映射，保留摘要可选字段，不把配置和日志暴露给摘要。仅在证实重复请求后合并在途查询，保留启动确认逻辑。
- [ ] 从任务详情、飞牛页来回切换，比较同一运行的状态和计数。模拟刷新并发、切页、旧请求晚到。60秒空闲/运行分别记录请求数，权限受限不显示管理入口，刷新不能触发同步。
- [ ] 重跑并记录差异，只提交本路文件。

```bash
npm --prefix frontend test && python -m pytest -q tests/test_fnos_bridge_api.py tests/test_fnos_automation.py
```

### F 图片生命周期 P1

javsp_web/local_preview.py:445 与 local_stills.py:149 的 _black_frame 函数体完全相同。cover_edit.py 与 fanart_edit.py 都有 marker 读取且后者依赖前者。

- [ ] 扩展 test_local_preview.py 和 test_local_stills.py，覆盖纯黑、暗景、阈值上下、不同模式和坏图。对照两条路径的帧序号和输出摘要。
- [ ] 先在基线运行下方命令，保存结果。
- [ ] 提取无 FFmpeg 初始化的 javsp_web/frame_quality.py。保留抽帧策略、缓存键、40 帧与硬解回退。独立核对人工保护标记、原子写入与备份，只有字段及异常行为一致的底层操作才复用。
- [ ] 测试 800×438 上下各50黑边、标准图、窄图、宽图、反复保存、恢复、重刮、写失败回滚。海报和横版标记不得互相覆盖，原图哈希不变。
- [ ] 重跑并记录差异，只提交本路文件。

```bash
python -m pytest -q tests/test_local_preview.py tests/test_local_stills.py tests/test_cover_edit.py tests/test_poster_crop.py
```

### G 内核加载与 Sakura 插件 P1

config_validation、copy_translate、cover_edit、fanart_edit、manual_browser_api、source_health 等各自插入 sys.path。artwork_validation.py 使用独立加载，sakura_host.py:134 为子进程。

- [ ] 新增 tests/test_vendor_loading.py，用全新解释器交换导入顺序，记录模块真实路径、重复路径、版本选择、插件停用与子进程隔离。对照源码、Dockerfile、JavSPWeb.spec。
- [ ] 先在基线运行下方命令，保存结果。
- [ ] 先产出调用清单。只对同一 Web 进程中已证明等价的路径初始化提取 javsp_web/vendor_access.py，延迟导入、路径优先级、独立验证器与隔离子进程保持原样。与 A/F 交接后实施。
- [ ] 核对 crawler_resolution.py:346、sakura_scrape.py:43 的选源与公开图片，测试同名自定义、显式选择、停用、缺失、重启、插件退出及私有路径过滤。禁止修改用户脚本、解除隔离或把插件密钥写进报告。
- [ ] 重跑并记录差异，只提交本路文件。

```bash
python -m pytest -q tests/test_crawler_resolution.py tests/test_sakura_runtime.py tests/test_sakura_plugins.py tests/test_sakura_artwork.py
```

## 四、整合与验收

- [ ] 整合者维护跨模块表，按页面→API→领域函数→持久化→缓存失效列出工作台、详情、影片库、发现、订阅、下载、图搜、AI、设置、插件与飞牛。检查未引用导出、重复状态文案、API 路径常量、路由别名、错误重试和权限。用 git grep、动态导入、插件注册、打包清单和运行覆盖交叉确认。无调用证据不足时保留并写明消费者；本轮不顺带重做无关功能。
- [ ] 用 A→C→B→F→G→D→E 顺序在临时整合分支合入，校验交接点，不覆盖已有修复。统一执行 python -m pytest -q、npm --prefix frontend run typecheck、npm --prefix frontend test、npm --prefix frontend run build。Windows PowerShell 5 分行执行 && 两侧命令并检查退出码。
- [ ] 按仓库预览脚本启动隔离服务，运行 tests/next_workbench_split_browser.cjs、next_task_cover_scope_browser.cjs、next_fnos_scrape_browser.cjs、next_cover_edit_browser.cjs。覆盖 admin 与实际受限角色，截图按相同视口并列。检查旧 /classic、/next、根路径、hash、浏览器前进后退及无痕刷新，API 原路由、鉴权、失败状态和返回字段保持。
- [ ] 使用 docs/perf/154 的相同输入，交替测基线与候选，冷启动3次、热请求30次，分别报告中位数、p95、请求/SQL/文件访问、CPU和波动。重计时独占。确认影片 ID、首次入库顺序、缺口、任务状态、图片和同步结果一致。持续退化先定位并撤回对应项。禁止用减少正确性校验换速度。
- [ ] 合并前复核最新 main 和新增提交。仅通过且无行为争议的改动正常推 main，检查同一 SHA Actions、容器回归与镜像摘要。失败按逆依赖顺序 revert 单路提交，禁止强推或重置共享工作区。未验证的硬件、真实 SMB、飞牛真库、生产 UI 单列。
- [ ] 原群交付同一份总报告，逐项列出已消除、保留理由、实测前后值与残余风险，附分支 SHA、CI、前后截图、回退点。没有生产部署。本计划中的新增模块是建议落点，已有等价模块优先复用。

