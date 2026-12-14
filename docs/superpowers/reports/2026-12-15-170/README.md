# 170 整合候选：飞牛旧缩略图巡检与定向刷新（2026-12-15）

- 基线：`bc9cce4e81a14e62c819506005b4dae2c289ab7b`（`cruz0407/javsp-web-fnos` `main`，fetch 后未前进）
- 整合分支：`feat/170-integration`（工作区 `.../workspaces/javsp-web-fnos/170-E`）
- 合并来源：
  - B `feat/170-B-thumb-audit` @ `046f16da9b10e262df85a9764a86c211a0488a3f` → `--no-ff` 合并 `cc0f1f71926f8dfefae7182a2f2b6d8c6f98de34`
  - C `feat/170-C-thumb-ui` @ `d9cd9600129ec5fdbc39a7924459e6a270b25f18` → `--no-ff` 合并 `e3dc89e876fa6155b17b6fc11ba042e0169ed5ba`
- 整合提交（接线/文档/测试适配）：`8573edd5dd70321381c65580c98edd970de3ad3b`
- A 只读核验报告：`docs/superpowers/reports/2026-12-15-170/A.md`（从 `170-A` 工作树原样复制，SHA-256
  `4433b8f73a2d41a5d76c5bcd7556aa2e70a59030a6dcaa53096d9417db30a3ea`）
- 范围：只推候选分支；未合 `main`、未更新 `latest`、未部署 NAS、未改生产挂载/容器/数据库。

## 一、合并与接线

B、C 均直接基于基线 `bc9cce4e`，两次 `--no-ff` 合并无冲突；#166 版本/强刷、#163 权限与挑战处理、
#167/#168 前端文件未被本轮改动，合并树原样保留。C 的截图与 B/C 报告随分支合并保留。

整合补充：

1. **`javsp_web/fnos_bridge_api.py` 状态接线**：按本轮要求，现有 `/api/fnos-bridge/status`
   在 `manager.status()` 基础上返回 `thumb_audit_status = last_run.thumb_audit`（无 `last_run`/
   `thumb_audit` 时为 `null`）。不新增端点、不新增前端轮询或查询；`GET /status` 仍是唯一读取通道。
2. **`frontend/src/features/fnos/thumb-audit.ts`**：`thumb_audit_status` 类型允许
   `ThumbAuditResult`（`last_run.thumb_audit` 的实际结构）与原有 `ThumbAuditStatus`。
3. **C 浏览器夹具适配**：C 原夹具通过覆盖 `manager.status()` 直接注入 `thumb_audit_status`；整合后真实
   API 从 `last_run.thumb_audit` 派生。夹具移除直接注入分支，浏览器脚本改为断言：无本轮结果时
   `thumb_audit_status=null`；有 `last_run.thumb_audit` 时状态接口返回对应计数与缓存边界；未挂载
   缓存的本轮结果仍显示「当前环境无法检测旧缩略图」。其余桌面/手机巡检断言保持不变。
4. **文档**：README「飞牛同步」补充巡检行为、只读缓存挂载/环境变量配置与无法检测提示，并链接本报告。

## 二、改动文件

- 合并 B：`javsp_web/fnos_bridge/audit.py`、`javsp_web/fnos_bridge/runner.py`、
  `tests/test_fnos_thumb_audit.py`、`docs/superpowers/reports/2026-12-15-170/B.md`
- 合并 C：`frontend/src/features/fnos/{thumb-audit.ts,ThumbAudit.tsx,thumb-audit.css}`、
  `frontend/src/pages/FnosBridge.tsx`、`frontend/tests/{thumb-audit.test.ts,fnos-thumb-audit-preview.*}`、
  `tests/next_fnos_thumb_audit_browser.cjs`、`tests/next_fnos_thumb_audit_fixture.py`、
  `docs/superpowers/reports/2026-12-15-170/{C.md,shots/*}`
- 整合：`javsp_web/fnos_bridge_api.py`、`README.md`、`docs/superpowers/reports/2026-12-15-170/A.md`、
  `frontend/src/features/fnos/thumb-audit.ts`（类型）、`tests/test_fnos_bridge_api.py`（接线断言）、
  `tests/next_fnos_thumb_audit_browser.cjs`、`tests/next_fnos_thumb_audit_fixture.py`、本文件
- 候选补验：`javsp_web/fnos_bridge/audit.py`（真实缓存命名 + 当前 rel 精确匹配 + `address_changed`/`display_verified`）、
  `tests/test_fnos_thumb_audit.py`（+6 项真实命名/隔离/并发/读失败）、
  `frontend/src/features/fnos/thumb-audit.ts`、`frontend/tests/thumb-audit.test.ts`、根 `README.md`、
  `B.md`、`C.md`、本文件

## 三、验证（本机实际执行）

| 命令 | 结果 |
| --- | --- |
| `python -m unittest tests.test_fnos_thumb_audit -v` | **27 项通过**（原 21 项 + 6 项真实缓存命名/隔离/并发/读失败/版本链） |
| `python -m unittest tests.test_fnos_bridge tests.test_fnos_bridge_api tests.test_fnos_incremental tests.test_fnos_poster_refresh tests.test_fnos_poster_force_refresh tests.test_poster_display_166b tests.test_fnos_writes_164b tests.test_fnos_path_io tests.test_fnos_automation -q` | **158 项通过**（#166 版本/强刷与飞牛同步回归） |
| `npm --prefix frontend run typecheck` | 通过 |
| `npm --prefix frontend test` | **170 项通过**（含 10 项缩略图巡检，新增只换地址不得报成功断言） |
| `npm --prefix frontend run build` | 通过（`FnosBridge-*.js` 47.44 kB / gzip 15.01 kB；`app.js` 352.18 kB / gzip 113.38 kB） |
| 浏览器回归 | 本轮由同 SHA CI 的 `/next` 浏览器套件与真实桌面验收执行（见第四节）；本机未重复跑浏览器 |

### 要求 → 用例对照

候选补验专项（真实缓存命名：SSH 只读核实 `/vol2/trim.media/cache/img` 同时存在旧固定名 171 与 v1 88，poster 400px 共 262）：

| 要求 | 覆盖用例（已通过） |
| --- | --- |
| 只有旧固定名、当前 v1 无缓存 → `unverified`、零写 | `test_old_fixed_cache_only_is_unverified_with_zero_writes` |
| 旧固定名与正确 v1 共存 → 不刷新 | `test_old_fixed_and_correct_current_v1_coexist_is_fresh_without_refresh` |
| v1 确认旧图 → 升 v2、保留旧缓存；再跑两次不换版；未读新图前区分 `address_changed` 与 `display_verified` | `test_v1_stale_refreshes_to_v2_retains_old_cache_and_never_versions_again`、前端 `an address-only refresh never reports the unread new display as verified success` |
| 真实后缀 `.webp.400.0.-1` 识别，非只认 `-v1.webp` | 全部真实命名夹具；`.540` 与 fanart 不参与当前 poster 判定 |
| 同 GUID/不同 GUID 隔离 | `test_real_suffix_same_guid_other_shard_and_other_guid_are_isolated` |
| 并发生成只升一次版本 | `test_real_suffix_concurrent_audits_generate_only_one_new_version`、`test_v1_stale_refreshes...` 后续新 v2 缓存生成 |
| 真实命名读失败 | `test_real_suffix_read_failure_is_unverified_with_zero_writes` |

原有对照：

| 要求 | 覆盖用例（已通过） |
| --- | --- |
| 无 `/trim/cache` 挂载：全部 `unverified`、提示配置、不得显示刷新成功 | `test_missing_cache_directory_marks_every_checked_film_unverified`、`test_unmounted_cache_reports_unverified_cannot_detect`、浏览器 `unmountedRun`（`当前环境无法检测旧缩略图`） |
| 旧图才 `refreshed` | `test_unchanged_sync_detects_stale_400px_display_and_refreshes_one_film`、`test_full_scope_covers_all_existing_stock`、`test_isolated_http_thumbnail_is_actually_updated` |
| 正常压缩不写 | `test_normal_compression_and_crop_are_fresh_with_zero_writes` |
| 无变化零写 | `test_second_sync_same_data_zero_refresh_and_zero_content_write` |
| 并发 `concurrent_skip` | `test_concurrent_row_update_is_explicit_concurrent_skip`、`test_vanished_cache_between_scan_and_decode_is_explicit_concurrent_skip`、`test_concurrent_audits_refresh_only_once` |
| 失败限次 | `test_refresh_failure_is_reported_and_retry_succeeds_later`、`test_retry_limit_stops_repeated_failed_refreshes` |
| 只读缓存可刷新且不声称清理 | `test_readonly_cache_refreshes_without_claiming_cache_purge` |
| 状态接线从 `last_run.thumb_audit` 读取，无新端点/轮询 | `tests.test_fnos_bridge_api` 新增断言、浏览器真实 FastAPI 夹具断言、浏览器请求记录断言无 `/api/fnos-bridge/thumb-audit/*` |
| 只换地址不冒充展示图验证成功 | 后端 `address_changed=1/display_verified=0`；前端状态「地址已更换，展示图待验证」`success=false` |

## 四、同 SHA CI

- 候选提交：`feat/170-integration` `f170341a88be12b9ed8af8957ca431f3889874ef`
  （真实缓存命名/版本链补验 + `address_changed`/`display_verified` + 文档更新）。
- 工作流 `Docker (fnos bridge)`，`workflow_dispatch` on `feat/170-integration`：
  run [49350242967](https://github.com/cruz0407/javsp-web-fnos/actions/runs/49350242967)，
  head SHA `f170341a88be12b9ed8af8957ca431f3889874ef`，**success**（`build` 14m22s）。
- 关键步骤：Docker 构建（`javsp-web-fnos:verify` 489125901 bytes、`sakura-verify` 509064472 bytes）、
  SakuraMedia 18 验证 `109 passed, 1 skipped, 21 subtests`、前端 typecheck/单测 `170 passed`、
  镜像内 `/next` 浏览器回归、manual verification 回归 `84 passed, 8 subtests`、真实桌面验收、
  升级/回滚演练 `upgrade/restart/rollback passed`、兼容 API 容器套件 `391 passed, 1 skipped, 26 subtests`
  （含 `tests/test_fnos_bridge_api.py` 状态接线断言）、来源/爬虫/封面回归 `225 passed, 72 subtests`。
- 分支非 `main`：`Push verified container` 与 `Compare last published image size` 按条件跳过；
  未推送 `latest`/镜像，未部署。
- 记录 CI 结果的本次提交只改文档，不改变代码树；分支 tip 前进一个 docs 提交（沿用 #166 记录方式）。
- 上一轮整合候选 `0f3b4e971e69009caa4fbf1d65be35d68acb5518` 的同 SHA CI（run `49335021758`）此前已 success；本轮在其上仅追加补验修改。

## 五、未验与边界

- 真实生产容器仍无 `/trim/cache` 只读挂载与媒体令牌（见 A 报告）；本轮未改生产挂载/容器/数据库，
  未验证真实 NAS 缓存布局、飞牛媒体 200 响应、`trimmedia.db` 当前 `posters` 与生产 UI 是否显示旧图。
- 本轮仅通过 SSH 只读核实缓存命名计数（旧固定名 171、v1 88、poster 400px 262、fanart 同类后缀）；
  未挂载真实缓存做端到端解码、未写 NAS、未改生产挂载/容器/数据库。
- 所有 B/C 验证使用临时目录、合成图片、临时 SQLite 与本地回环 HTTP；未在生产触发同步或刷新。
- 本地未构建 Docker 镜像；容器构建/升级回滚/前端浏览器回归由同 SHA CI 执行（结果见第四节）。
- 跨进程同时巡检仅靠 SQLite `BEGIN IMMEDIATE` 保证写一致；未做跨进程并发跳过压测（沿用 B 边界）。
- 只读缓存挂载下旧缓存无法删除；候选补验已按当前 rel basename 精确匹配真实缓存，旧固定名/旧版本缓存仅记
  `legacy_display` 历史残留，新版本缓存未生成时返回 `unverified/待生成`，不会反复换版或误报成功。
