# 271 · 270 审计修复（爬虫/简介/NFO/翻译链路）

基线 `b7ea49b4`，分支 `cruz0407/fix271-crawlers`。只改 JavSP 仓内文件，中性 fixture 测试，未访问真实站点/账号/库，未 push、未部署。另并入协调者转来的逻辑审计 08（MissAV Twitter 备用图宽高校验）。

## 修复项

### H1 · 扫描/NFO 选择与写入绑定

- 现状：写入路径 `_metadata_nfo_path` 忽略 `task["nfo_file"]`/生成清单，只取目录内排序第一的 NFO；Go `metadataNFOPath` 同样。双文件目录中读 B、写 A。
- 修复：
  - `javsp_web/tasks.py:1229` 新增 `_resolve_task_nfo`（优先 `nfo_file`/`generated_files`，其次同名 NFO，再仅在同片目录接受 `movie.nfo`/唯一 NFO；歧义返回 None）。`_nfo_presence`、`_nfo_detail_root`、`_metadata_nfo_path` 共用。
  - `javsp_web/tasks.py:1269` 新增 `_validate_task_nfo_target`：写入前核对任务影片/NFO/`uniqueid`（支持数字前缀 identity），绑定到别片或混合目录无绑定 `movie.nfo` 时返回 `nfo_error` 且不写。
  - `javsp_web/tasks.py:1622` `_write_copy_nfo`、`:1417` `_write_metadata_nfo` 使用新选择与校验；`javsp_web/incremental.py` 的 `nfo_for` 改调 `scrape_status.nfo_for_video`，读写规则一致。
  - Go：`go/internal/artwork/paths.go:978` `selectTaskNFOPath`、`:1053` `validateTaskNFOTarget`；`go/internal/artwork/nfo.go:226`、`go/internal/artwork/metadata.go:139` 接入；显式 `nfo_file` 指向 `movie.nfo`（同片标识已核对）仍允许，未绑定的混合目录 `movie.nfo` 拒绝。
- 测试：`tests/test_smart_copy.py::test_dual_nfo_folder_writes_only_the_nfo_bound_to_the_task_video`、`test_write_refuses_an_nfo_bound_to_another_film`；`go/internal/artwork/metadata_test.go::TestCopySaveWritesOnlyTheNFOSelectedForTheTaskVideo`。Go 全量 `artwork`、`taskscan` 既有共享目录测试保持通过。

### H2 · NFO 解析失败不得覆盖旧内容

- 现状：`write_copy_nfo` 与 `_write_metadata_nfo` 将读错/解析错/非 movie 根变成空树继续写；Go `parseNFOTree` 把缺失与损坏都变成空 movie 继续写。
- 修复：
  - `javsp_web/nfo_copy.py:25` 仅目标不存在时新建最小 movie 树；已存在但不可读/解析失败/非 movie 根抛 `ValueError`，原字节不动。
  - `javsp_web/tasks.py:1417` `_write_metadata_nfo` 同样只对缺失建树，其余保留原文件并抛错；`update_task_metadata` 捕获后返回 `nfo_error`。
  - Go：`go/internal/artwork/nfo.go:36` 新增 `parseNFOTreeState`（缺失/有效/损坏三态）；`:226` `writeMetadataNFO`、`:312` `writeCopyNFO` 仅缺失建树，损坏返回错误；原文件不变。
- 测试：`tests/test_smart_copy.py::test_copy_write_preserves_unparseable_or_wrong_root_nfo`（截断、非影片根、有效文件、缺失新建）；`go/internal/artwork/metadata_test.go::TestCopySavePreservesUnparseableOrWrongRootNFO`（含 metadata PATCH 路径）。

### M1 · 翻译期间取消仍落盘并成功

- 现状：翻译前最后一次取消检查，翻译返回后直接写 NFO、更新库、通知并设 succeeded。
- 修复：`javsp_web/tasks.py:2833` `_run_copy_task` 在翻译后、写入前进入 `_queue_condition` 锁提交点，再次校验 `_deleted_tasks`/`_cancelled_tasks`/`status` 与人工文案保护，再写 NFO/更新库/置 succeeded；`cancel_task` 使用同一锁，提交前取消则不写 NFO、不更新库、不通知。通知在锁外仅对已 committed succeeded 的任务执行。
- 测试：`tests/test_smart_copy.py::test_cancel_during_translation_blocks_write_and_success`（阻塞翻译中取消，断言 NFO 未改、通知零调用、状态 cancelled）。

### M2 · 手动抓取丢失预设网络参数

- 现状：`_network()` 已返回 network 子字典，`fetch_copy` 再 `.get("network", {})` 得空字典，手动抓取超时/代理丢失。
- 修复：`javsp_web/movie_copy.py:852` `fetch_copy` 一次读取完整预设，仅从完整配置解包一次 `network`；显式传入的 network 快照用于自动任务/排队任务。
- 测试：`tests/test_movie_copy.py::PresetNetworkParityTests::test_manual_preset_fetch_and_explicit_network_send_same_request_options`（断言 timeout=9.0 与代理参数手动/自动一致，不发真实请求）。

### M3 · 排队后改预设混用新旧网络设置

- 现状：复制任务只存来源/引擎/network，注册爬虫仍按 `preset_id` 重读当前预设作为 `Cfg()`，与旧 `network` 请求参数混用。
- 修复：
  - `javsp_web/tasks.py:2450` 复制任务增加 `copy_config` 快照（`network` + `crawler`），`copy_gap` 子任务也复制该字段。
  - `javsp_web/tasks.py:2821` `_copy_task_config` 返回快照；`:2833` `_run_copy_task` 将快照作为 `config` 传给 `fetch_copy`，`missavfix` 的 `Cfg().network.proxy_free` 与请求 timeout/代理来自同一入队快照。旧记录无快照时回退当前预设一次（兼容已有任务）。
  - `javsp_web/movie_copy.py:865` 仅在显式提供快照时使用快照；未显式提供时最多读一次预设，并在 network 为完整网络快照时覆盖作用域 network，避免 Go sidecar 等仅传 network 路径的新旧混用。
- 测试：`tests/test_smart_copy.py::test_queued_copy_task_keeps_preset_snapshot_after_preset_changes`（入队后 A→B，断言 `Cfg()` 入口、timeout、代理仍为 A）。

### M4 · 自动补抓被标为手工编辑

- 现状：自动补抓复用 `update_catalog_copy`，同时写 `metadata_override.plot`，前端 `_existing` 据此判 manual=true。
- 修复：
  - `javsp_web/task_store.py:478` `update_catalog_copy(..., manual=True)`；自动路径 `javsp_web/tasks.py:2940` 传 `manual=False`，只更新普通元数据、保留已有人工 override。
  - Go：`go/internal/artwork/metadata.go:205`/`:251` 增加 manual 选项；`go/internal/artwork/taskops.go:225` 公共 `UpdateCatalogCopy`（自动补抓路径）改为非手工，手工保存内部仍默认 manual=true。
- 测试：`tests/test_smart_copy.py::test_auto_backfill_keeps_library_plot_out_of_manual_override`（自动后 override 无 plot，手工保存后 override 有 plot）；Go `TestAutomaticCatalogCopyDoesNotMarkManualOverride`。

### M5 · Jav321 空结果吞掉候选详情超时

- 现状：明确无结果页 + 生成候选详情一项超时其余 404，因 `search_outcome == not_found` 提前返回 not_found。
- 修复：`javsp_web/movie_copy.py:697` 候选 `candidate_error` 优先于 not_found；全 404 才保持 not_found。`fetch_copy` 最终 `CopyError` 同时保留来源状态（超时不再降为 failed）。
- 测试：`tests/test_movie_copy.py::Jav321DiscoveryTests::test_explicit_no_result_page_keeps_candidate_detail_timeout`（含全 404 对照）。

### M6 · MissAV 单镜像 404 掩盖其他镜像故障

- 现状：任一镜像 404 即置 `not_found`，循环结束后先抛 `MovieNotFoundError`。
- 修复：`vendor/JavSP/javsp/web/missavfix.py:437` 统计 404 镜像数，`:511` 仅当全部候选镜像明确 404 且无 challenge/blocked/credential/timeout/network/parse/wrong_code 时才判 `MovieNotFoundError`；混合结果按挑战/超时等真实错误抛出。`movie_copy.py` 状态映射保留 timeout/blocked。
- 测试：`tests/test_missav_crawler.py::test_single_not_found_mirror_does_not_mask_other_mirror_timeout`、`test_single_not_found_mirror_does_not_mask_other_mirror_challenge`（均测两种顺序）；`tests/test_missav_copy.py::test_mixed_mirror_not_found_and_timeout_is_reported_as_timeout`；原双 404 用例保留。

### L1 · Go 任务摘要统一 MissAV 别名

- 现状：`go/internal/tasks/incremental.go` 的 `ResolveCopyCrawlers` 只 trim，不映射 `missav -> missavfix`；Python 注册/解析先映射。
- 修复：`go/internal/tasks/incremental.go:1619` 增加 `copySourceAliases = {"missav": "missavfix"}` 并在解析时应用；摘要/任务快照与 Python 一致。
- 测试：`go/internal/tasks/missav_label_test.go::TestResolveCopyCrawlersUnifiesMissavAlias`（别名、混排、`CopyCrawlerNames`、`CopySourceSummary`）。

### 逻辑审计 08 · MissAV Twitter 备用图宽高校验

- 现状：`_image_dimensions` 读取 `<meta property="twitter:image:width/height">`，而 Twitter 卡片常用 `name=` 属性，导致宽高为空，竖图被当作横图候选。
- 修复：`vendor/JavSP/javsp/web/missavfix.py:284` `_image_dimensions` 对 width/height 同时查 `property=` 与 `name=`，OG/Twitter 都返回真实尺寸；`_extract_cover` 复用横图过滤（宽>高且宽>=320）。
- 测试：`tests/test_missav_crawler.py::test_twitter_fallback_image_uses_its_own_width_and_height`（横向接受、竖向拒绝、property 风格拒绝）。

## 验证记录

- Python（本机 Python 3.12.10 / pytest 9.2.0）：
  `PYTHONUTF8=1 PYTHONPATH=vendor/JavSP python -m pytest tests/test_smart_copy.py tests/test_library_copy.py tests/test_movie_copy.py tests/test_missav_copy.py tests/test_missav_crawler.py tests/test_actor_backfill.py tests/test_scrape_copy.py tests/test_translation_engines.py tests/test_manual_verification_binding.py tests/test_fnos_incremental.py tests/test_task_store.py tests/test_incremental.py tests/test_task_scans.py tests/test_copy_concurrency.py tests/test_copy_crawlers.py tests/test_crawler_offline_contract.py tests/test_task_store_batch.py tests/test_scrape_status.py tests/test_manual_verification_task.py tests/test_cookiecloud_sync.py -q`
  → **396 passed, 28 subtests passed**。
  注：Windows 默认 locale 下 `test_task_scans` 的无编码 `write_text` 依赖 UTF-8 模式，故以 `PYTHONUTF8=1` 运行（与本次改动无关）；隔离运行 `test_copy_concurrency` 时需 `vendor/JavSP` 在 `PYTHONPATH`（既有测试依赖）。
- Go（`C:\Users\CRUZ\go-sdk\go\bin\go.exe`，go1.22.12 windows/amd64）：
  `go test ./internal/artwork ./internal/tasks ./internal/crawlerconfig ./internal/taskscan -count=1`
  → 四个包全部 **ok**。
- 基线失败证据：修复前静态复现与审计一致（H1 排序首项、H2 空树覆盖、M2 双层 `.get`、M5 not_found 提前返回、M6 `if not_found: raise`、L1 无别名映射）；新增测试在旧逻辑下分别对应失败分支，修复后通过。

## 未验证 / 共享文件说明

- 未进行真实站点网络、真实 NAS/生产库、账号/CookieCloud/FlareSolverr 浏览器回退或前端浏览器 E2E 验证；仅离线单元/接口测试。
- 未改动 `go/internal/dlmgr/**`、`go/internal/taskscan/**`、`go/internal/wire/app.go`、`go/internal/presets/**`、`javsp_web/server.py`。
- 共享/相邻文件最小改动：`go/internal/artwork/metadata.go`、`go/internal/artwork/taskops.go`（M4 自动/手工目录写入区分）、`go/internal/tasks/incremental.go` 与 `go/internal/tasks/missav_label_test.go`（仅 L1 别名与测试）。
- 工具链提示：pi-lens 对既有 `xml.etree` 解析与既有文件风格/类型诊断有历史告警（未引入新依赖，未改动无关格式）；功能测试全部通过。
