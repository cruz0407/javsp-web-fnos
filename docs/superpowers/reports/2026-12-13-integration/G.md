# G 内核加载与 Sakura 插件（第一阶段：测试与审计）

日期 2026-12-13。基线 `cruz0407/javsp-web-fnos` `8e8f31b3c7190a0b9b9fdeb6f41812ea8786b80b`。
本阶段只新增测试与报告，未改 `javsp_web/*`、`vendor/*`、Dockerfile、`JavSPWeb.spec`、共享脚本、CSS、依赖、CI。
本机 Windows 10.0.26300 / Python 3.12.10；工作区 `C:/Users/CRUZ/orca/workspaces/javsp-web-fnos/integration-G`。

测试提交：`2a203f97ed712cc2935de02640e22a7296e636da`（`tests/test_vendor_loading.py`，单文件本提交）。

## 一、运行记录

计划命令，基线（提交 `8e8f31b`，未加新测试）：

```bash
python -m pytest -q tests/test_crawler_resolution.py tests/test_sakura_runtime.py tests/test_sakura_plugins.py tests/test_sakura_artwork.py
# 39 passed, 5 skipped, 14 subtests passed in 11.70s
```

同一命令加 `tests/test_vendor_loading.py`（提交 `2a203f9`，重跑）：

```bash
python -m pytest -q tests/test_crawler_resolution.py tests/test_sakura_runtime.py tests/test_sakura_plugins.py tests/test_sakura_artwork.py tests/test_vendor_loading.py
# 62 passed, 5 skipped, 14 subtests passed in 14.50s
```

新文件单跑：`python -m pytest -q tests/test_vendor_loading.py` → `23 passed in 3.27s`。
差异：+23 条测试，其余文件未改，跳过数与子测试数不变。没有生产代码改动，因此前后没有行为差异可记录，只有覆盖增量。

## 二、调用清单（`sys.path` 与子进程）

以下由 `tests/test_vendor_loading.py::test_path_insertions_match_the_audited_inventory` 用 AST 锁定（每项断言插入位置为字面量 0，并统计 `not in sys.path` 成员检查）。新增第 13 处插入或去掉守卫都会让该测试失败，必须同步本表。

### 2.1 同一 Web 进程内插入（模块级/函数级）

| # | 位置 | 触发 | 插入值 | 守卫 | 随后导入 |
|---|---|---|---|---|---|
| 1 | `javsp_web/config_validation.py:164` | 函数 `validate_config_data` 每次调用 | `str(VENDOR_DIR)` | 有 | `javsp.config.Cfg`、`pydantic.ValidationError`（同函数内） |
| 2 | `javsp_web/copy_translate.py:67` | 函数 `_vendor_translate`（首次翻译） | `str(storage.VENDOR_DIR)` | 有 | `javsp.web.translate.translate_with_engines` |
| 3 | `javsp_web/cover_edit.py:29` | **模块导入时** | `str(VENDOR_DIR)` | 有 | `javsp.poster_crop`（模块级 from） |
| 4 | `javsp_web/fanart_edit.py:29` | **模块导入时** | `str(VENDOR_DIR)` | 有 | `javsp.fanart_select`（模块级 from） |
| 5 | `javsp_web/flaresolverr_api.py:20` | 路由 `POST /api/presets/network/flaresolverr-test` | `str(VENDOR_DIR)` | 有 | `javsp.flaresolverr`、`javsp.web.exceptions` |
| 6 | `javsp_web/manual_browser_api.py:33` | 路由 `POST /api/manual-browser/internal/fetch`（通过本机/令牌检查后） | `str(VENDOR_DIR)` | 有 | `javsp.flaresolverr.browser_proxy_url` |
| 7 | `javsp_web/source_health.py:67` | 函数 `_health_rules` | `str(storage.VENDOR_DIR)` | 有 | `javsp.web.health` |
| 8 | `javsp_web/source_health.py:578` | 函数 `_probe_deadline`（FlareSolverr 已启用时） | `str(storage.VENDOR_DIR)` | 有 | `javsp.flaresolverr.MAX_WAIT_SECONDS/SERVICE_OVERHEAD_SECONDS` |
| 9 | `javsp_web/tasks.py:2361` | 扫描任务函数体内（模块级没有核心导入，测试单独断言） | `str(VENDOR_DIR)` | 有 | `javsp.avid`、`javsp.config.Cfg`、`javsp.multipart` 等延迟导入 |

`javsp_web/artwork_validation.py` 故意不在表内：它用 `importlib.util.spec_from_file_location` 以私有模块名 `_javsp_artwork_validation`、`_javsp_sakura_artwork` 直接加载 `VENDOR_DIR/javsp/*.py`，**不改 `sys.path`，也不进 `sys.modules`**。`javsp_web/crawler_sources.py` 同理（`_javsp_crawler_sources`），只是本文未展开。

### 2.2 `vendor` 内部与冻结入口

| 位置 | 触发 | 插入值 | 守卫 | 说明 |
|---|---|---|---|---|
| `vendor/JavSP/javsp/crawler_sources.py:137` | `load_crawler(name, custom_path)` 加载自定义爬虫 | 自定义文件所在目录 | 有 | 该目录**永久**留在 `sys.path[0]`，自定义目录里的裸模块名可影响之后的导入（见第八节） |
| `launcher.py:35` | 冻结包 `--run-javsp` 入口，进程内一次 | `_MEIPASS/vendor/JavSP` | **无** | 只跑一次；重复调用会重复插入 |

### 2.3 子进程（各自的路径由调用方拼装，不共享父进程 `sys.path`）

| 位置 | 命令 | 路径来源 | 说明 |
|---|---|---|---|
| `tasks.py:2863`、`2931` | `python -m javsp -c <config>`（冻结：`sys.executable --run-javsp`） | `PYTHONPATH=自定义爬虫:VENDOR_DIR:仓库根`，`cwd=VENDOR_DIR` | 正常刮削任务；另外传 `JAVSP_WEB_DISABLED_BUILT_INS`、`JAVSP_WEB_CUSTOM_CRAWLERS_DIR`、`JAVSP_WEB_DATA_DIR` |
| `tasks.py:3675`、`3699` | `python -c <_COVER_CRAWLER_SCRIPT>` | 同上 + `JAVSP_WEB_SOURCE_CHOICES` | 补封面搜索，`cwd=VENDOR_DIR`，脚本内 `from javsp.*` |
| `source_health.py:602` | `python -m javsp_web.health_probe -c … --source …`（冻结：`--run-health-probe`） | `PYTHONPATH=自定义爬虫:VENDOR_DIR:仓库根`；`health_probe._ensure_vendor_path` 再按 `JAVSP_VENDOR_DIR`/`__file__` 计算一次 | 渠道探针，输出 `JAVSP_HEALTH ` JSON 行 |
| `server.py:1528` | 资料来源测试路由的浏览器/爬虫子进程 | `PYTHONPATH=自定义爬虫:VENDOR_DIR` + `SOURCE_CHOICES` | 与任务子进程同构 |
| `javsp_web/sakura_host.py:134` | `[插件解释器, -I, -B, -X utf8, -c, "import sys; sys.path.insert(0, sys.argv.pop(1)); import sakura_worker; sakura_worker.main()", <javsp_web 目录>]` | 只加 `javsp_web` 目录 | `-I` 丢弃 cwd、`PYTHONPATH`、用户 site；每个请求一个进程 |
| `scripts/next_preview.py:936`、`scripts/verify_sakura_plugins.py:107` | 预览/校验脚本内嵌同款 worker 命令 | 同上 | 非运行时路径，仅列出 |

## 三、模块真实路径、重复与版本选择（同一 Web 进程）

证据：`test_swapping_the_import_order_does_not_change_the_core_copy`（两个全新解释器，正序/逆序导入 9 个 Web 入口）、`test_repeated_web_insertions_keep_one_vendor_entry`、`test_artwork_validator_loads_independently_of_the_core_package`。

正序与逆序结果逐项相同（测试断言两个字典全等），每个 `javsp.*` 的真实文件：

| 模块 | 真实文件 |
|---|---|
| `javsp` | **无 `__init__.py`，PEP 420 命名空间包**：`__file__ is None`，`__path__ == [vendor/JavSP/javsp]` |
| `javsp.config` / `datatype` / `poster_crop` / `fanart_select` / `stills_select` / `artwork_validation` / `sakura_artwork` / `crawler_sources` / `flaresolverr` | `vendor/JavSP/javsp/<同名>.py` |
| `javsp.web.base` / `health` / `translate` / `javlibfix` | `vendor/JavSP/javsp/web/<同名>.py` |

重复情况：

1. `sys.path` 中指向 vendor 的条目在受审计入口执行后**只有一种拼写**（默认 `str(VENDOR_DIR)` 绝对路径），多次调用不增长；同一会话里其他测试文件无条件 `sys.path.insert` 会造出重复条目，属测试代码，不是运行时缺陷。
2. **同一文件两个模块对象**：`javsp_web.artwork_validation` 以私有名加载 `javsp/artwork_validation.py`，与常规 `import javsp.artwork_validation` 得到的对象不同。文件里有两处 `lru_cache`（`_cached_placeholder` 2048、`_still_signature` 512），因此两套缓存互不共享。行为正确，代价是内存与重复计算。
3. **命名空间合并**：`javsp` 无 `__init__.py`，`sys.path` 上任何第二个 `javsp/` 目录都会并入同一命名空间。`test_another_javsp_directory_merges_into_the_namespace_core` 用诱饵目录证明：vendor 排第一时，vendor 里没有的子模块仍从诱饵目录解析成功。当前环境未安装第二个 `javsp`，故不影响现网；这是"版本选择"唯一的结构性漏洞（见第八节）。

版本选择（`insert(0)` 的作用）：因为所有运行时插入都在 0 位，vendor 先于 site-packages/cwd；测试另断言 `javsp.config.__file__` 等全部落在 `vendor/JavSP` 下，不存在另一个可导入的核心。

## 四、爬虫选源矩阵（`crawler_resolution.py:346` `load_effective_crawler`）

已有覆盖（基线文件，未改）：`test_crawler_resolution.py` 覆盖同名自定义、显式选择、内置停用、文件缺失、`ensure_same_name_decisions` 迁移与重构；这些断言继续通过。

本阶段新增跨进程（"重启"）证据：`test_explicit_custom_choice_survives_a_restart_and_never_falls_back`。

| 场景 | 决策来源 | `resolve_source` 结果 | 加载结果 |
|---|---|---|---|
| 进程 1：写入显式自定义 | `save_same_name_choice(name, {choice: custom, explicit: true})` → `data/crawler-settings.json` | — | — |
| 进程 2（全新解释器）：读取持久化决策 | 同文件 | `choice=custom, origin=explicit, explicit=true, available=true` | 模块 `__name__` 为裸名 `auditfix`，`__file__` 指向自定义文件，`__javsp_source_choice__=custom`；`sys.path[0]` 变为自定义目录 |
| 进程 2：删除自定义文件后再解析 | 同一显式决策 | `choice=custom, available=false`，理由含"不存在" | `CrawlerUnavailable("来源 … 当前选择的版本不可用：已选择自定义版本，但文件不存在")`，**不回退**到内置 |

同名自定义 / 内置停用 / 缺失的自动选择分支由既有 `test_crawler_resolution.py` 锁定（默认内置、旧分发按 SHA 识别、内置停用时自动用自定义并给警告、显式选择永不静默切换），本次重跑通过，未重复实现。

## 五、公开图片过滤（`sakura_scrape.py:43` `public_images`）

`test_public_images_filters_only_the_plugin_stage`：

| 输入 | 结果 |
|---|---|
| `https://cdn.example/0.jpg` | 保留 |
| `<stage>/nested/0.jpg`（存在于工作区） | 过滤 |
| `<stage>-copy/0.jpg`（同前缀的兄弟目录） | **保留**（`Path.is_relative_to` 按路径分量比较，不是字符串前缀） |
| `<stage>/../private.jpg`（含 `..`） | 过滤（`is_relative_to` 不做规范化，包含 `..` 的路径被判为 stage 内，方向偏保守，不泄露） |
| `local_stage=None` | 原样返回同一列表对象 |

插件退出/失败的分支（`PluginError('empty')` → `not_found`，其余 → `failed`，`OSError` → `io_error`）由 `test_sakura_plugins.py:test_metadata_adapter_feeds_the_local_image_pipeline_and_falls_back` 覆盖（超时、失败事件、stage 清理），本次重跑通过，未复制。

## 六、插件停用与子进程隔离

- `test_plugin_capabilities_come_from_saved_flags_and_fail_closed`：`sakura-plugins.json` 中 `metadata: true` 的插件进入 `enabled('metadata')`，`metadata: false` 的不进入；配置文件损坏、布尔位写成字符串、出现未知键时 `enabled()` 返回空元组且 `entries()` 抛 `PluginError('settings_invalid')`，即配置坏时全部插件停用（fail-closed）。
- `test_plugin_worker_interpreter_is_isolated_from_project_paths`：`_worker_command()` 形如 `[python, -I, -B, -X utf8, -c, 引导代码, javsp_web 目录]`；用相同参数在子进程复现，`sys.flags.isolated is True`、`sakura_worker.__file__ == javsp_web/sakura_worker.py`，且在人为设置 `PYTHONPATH=仓库根:vendor` 的情况下 `importlib.util.find_spec('javsp')` 与 `find_spec('javsp_web')` **都为 None**。插件因此拿不到核心与 Web 包，密钥不会通过模块全局泄露。
- `test_plugin_worker_refuses_to_start_when_frozen`：`sys.frozen` 为真时 `_worker_command()` 抛 `PluginError('isolation_unavailable')`，冻结包不会在没有隔离的情况下起插件。

## 七、打包对照（源码 / Dockerfile / JavSPWeb.spec）

`test_packaging_ships_the_vendor_core_and_every_crawler_module`：

- `Dockerfile` 含 `COPY vendor/JavSP ./vendor/JavSP`，与 `storage.VENDOR_DIR = BUNDLE_DIR/vendor/JavSP` 一致；Dockerfile 未设置 `JAVSP_VENDOR_DIR`，容器内即默认路径。
- `JavSPWeb.spec`：`datas` 含 `vendor/JavSP → vendor/JavSP`，`pathex` 含 `root/vendor/JavSP`（两处字面量都断言）。
- 隐藏导入：`javsp.web.<name>` 由 `importlib.import_module('javsp.web.' + name)` 按字符串动态导入，PyInstaller 必须显式列出。测试用 `crawler_sources.built_in_paths(vendor/javsp/web)` 得出当前 20 个内置爬虫名（`airavfix`、`arzon`、`arzon_iv`、`avsox`、`avwiki`、`dl_getchu`、`fanza`、`fc2`、`fc2fan`、`fc2ppvdb`、`gyutto`、`jabusfix`、`jav321fix`、`javdbfix`、`javlib`、`javlibfix`、`javmenu`、`mgstage`、`njav`、`prestige`），断言**每一个**都在 `hiddenimports` 中。新增内置爬虫文件而忘记改 spec 会失败。

## 八、缺陷与风险（本阶段不改生产代码）

1. **`config_validation.py:166-173` 吞掉加载失败原因**：`try` 内先 `from javsp.config import Cfg`，再 `from pydantic import ValidationError`；当第一条导入失败时，`except ValidationError` 求值阶段 `ValidationError` 未绑定，抛 `UnboundLocalError`，下面 `except (ImportError, ModuleNotFoundError)` 永远到不了。复现即"从其他工作目录启动 + 相对 `JAVSP_VENDOR_DIR`"（见第 2 条）。建议：把 `from pydantic import ValidationError` 移到 `try` 之前，或先捕获 `ImportError`。该文件属 A 路，移交 A；测试目前只锁定"核心不可达"，未锁定异常类型。
2. **相对 `JAVSP_VENDOR_DIR` 造成 cwd 依赖**（`storage.py:22`）：值被原样插入 `sys.path`。`test_relative_vendor_dir_makes_core_imports_cwd_dependent`：从仓库根启动正常；换一个工作目录重启后 `javsp.config` 找不到，配置校验直接失败。默认未设置该变量，现网不受影响；`vendor_access.py` 应 `Path(...).resolve()` 后再比较与插入。
3. **命名空间包可被第二个 `javsp/` 目录合并**（vendor 无 `__init__.py`）：仅当系统里出现另一份 `javsp`（pip 安装、仓库根目录、其他包）时，vendor 缺失的子模块会从别处解析，形成"半套核心"。现网无此目录。建议 `vendor_access` 在导入后校验 `javsp.__path__` 只含 vendor 根，发现第二根即记录/拒绝，而不是新增一套导入机制。
4. **`load_crawler` 把自定义目录永久插入 `sys.path[0]`**（`crawler_sources.py:137`）：之后的裸名导入优先命中用户目录。文件名需与爬虫名一致且为合法标识符，风险有限，但属"用户脚本影响进程全局"的唯一入口。G 不修改用户脚本，也不解除隔离；如需收敛，应由内核侧改为按文件加载、不插目录。
5. **同一文件两套模块对象**（`artwork_validation`/`sakura_artwork` 私有加载）：正确但重复缓存，见第三节第 2 点。
6. `launcher.py:35` 无守卫：只在冻结模式进程内执行一次，目前安全；若将来重复调用会重复插入。

## 九、建议提取范围（与 A/F 交接后实施 `javsp_web/vendor_access.py`）

只收敛"同一 Web 进程内已证明等价"的部分：

- `vendor_root()`：`Path(os.environ.get('JAVSP_VENDOR_DIR', BUNDLE_DIR/'vendor'/'JavSP')).resolve()`，唯一路径来源。
- `ensure_vendor_path()`：按 `realpath/normcase` 判重后 `sys.path.insert(0, ...)`，返回根路径；替换第二节 2.1 的 9 处（`config_validation`、`copy_translate`、`cover_edit`、`fanart_edit`、`flaresolverr_api`、`manual_browser_api`、`source_health`×2、`tasks`）。
- `core_file(*parts)`：给 `artwork_validation`、`crawler_sources` 的 `spec_from_file_location` 提供同一根，**保留独立加载**（不改模块名、不注册 `sys.modules`）。
- `health_probe._ensure_vendor_path` 改为复用 `vendor_root()` 的规范化结果，但保持子进程自行计算（不依赖父进程状态）。

明确保持原样：`sakura_host` 的 `-I` 隔离子进程与命令拼装；`tasks`/`source_health`/`server` 的子进程 `PYTHONPATH` 顺序（自定义爬虫在 vendor 之前是有意的优先级）；启动器 `--run-javsp`；插件停用与 fail-closed 逻辑。

依赖顺序：`config_validation.py` 属 A，`cover_edit.py`/`fanart_edit.py` 属 F。等 A、F 合入后，由 G 在其提交之上替换为 `vendor_access`，避免与其他路的同文件编辑冲突。

## 十、未验证项

- 只在 Windows 上执行；POSIX 的大小写敏感 `sys.path`、Landlock/seccomp 插件隔离（`isolation_unavailable` 的真实拒绝路径）未在本机验证。
- 未构建 PyInstaller 冻结包；spec 结论来自静态解析，未跑 `--run-javsp`/`--run-health-probe`。
- 未构建 Docker 镜像，未在容器内核对 `/app/vendor/JavSP`。
- 未在装有第二份 `javsp` 的真实环境复现命名空间合并（用诱饵目录合成）。
- 未测多线程同时穿越"检查成员 + 插入"窗口的竞态。
- 未跑真实网络爬虫与真实插件包（沙箱无外站、无 SakuraMedia 包）；`load_crawler` 对 `JAVSP_WEB_SOURCE_CHOICES` 环境选择的行为仅由既有测试覆盖。
- 冻结包中 `__file__` 指向 `_MEIPASS` 的假设未实测。

## 十一、提交与撤销

- 测试：`2a203f97ed712cc2935de02640e22a7296e636da`（仅 `tests/test_vendor_loading.py`）。
- 报告：本文件单独提交。
- 撤销：`git revert` 上述两个提交即可；二者不触碰运行时文件，回退无数据迁移、无缓存失效问题。
- 复跑：`python -m pytest -q tests/test_vendor_loading.py`（约 3.3 s，含 9 次短命子解释器执行）。