# C 路线：剧照与补图 P0

- 基线 `8e8f31b3c7190a0b9b9fdeb6f41812ea8786b80b`，分支 `feat/integration-C-stills`；
  第二阶段另合入 A 分支 `abd005d301ae8a1a30dceb58e3544495461dd8de`（见下节）。
计划原件：`docs/superpowers/plans/2026-12-13-javsp-integration.md` 第三节 C 与第二节共用约束。

## 范围

本阶段只改内核与测试，未触碰 A 独占的 `javsp_web/tasks.py`、`javsp_web/server.py`、`javsp_web/config_validation.py`。

- `vendor/JavSP/javsp/stills_select.py`（确认实际位于 vendor 内核侧，不是 Web 侧）
- `vendor/JavSP/javsp/__main__.py` 的 `fetch_stills`
- `tests/test_cover_progress.py`、`tests/test_placeholder_artwork.py`（其余两文件 `test_sakura_artwork.py`、`test_core_provenance.py` 只作为回归运行，未修改）

## 命令与结果

```bash
python -m pytest -q tests/test_cover_progress.py tests/test_placeholder_artwork.py tests/test_sakura_artwork.py tests/test_core_provenance.py
```

| 时点 | 结果 |
|---|---|
| 基线 `8e8f31b` | `48 passed, 20 subtests passed in 3.64s` |
| 本阶段完成后 | `50 passed, 40 subtests passed in 5.23s` |

差异全部来自新增用例：内核 `test_shared_stills_scenario_table`（10 个子测试）与 Web
`test_shared_stills_scenario_table_matches_core`（10 个子测试）。

补充回归（未要求，确认内核调用点未受影响）：

```bash
python -m pytest -q tests/test_core_pipeline.py tests/test_core_recovery.py tests/test_fanart_selection.py tests/test_multipart.py tests/test_scrape_logging.py tests/test_sakura_plugins.py tests/test_copy_task_images.py
# 91 passed, 4 skipped, 39 subtests passed
```

测试先行的证据：仅保留测试、暂存内核改动后运行两个新用例，内核场景表 3 个场景失败
（`five-failures-then-shorter-group`、`overlapping-failed-urls-skip-the-mirror-group`、
`missing-image-keeps-the-candidate-position`），Web 场景表全绿。即测试确实锁定了内核
与 Web 原先的三处差异。

## 内核改动

提交：

- `279bd61dd339aa3fae73a660dc82ddcf4d20623a` 测试：共用参数集
- `f42b7c0425982adf2aa6f46388708446b5b06901` 实现：`stills_select` 抽取 + `fetch_stills` 重写
- `564ddf8323f34c6bd777b768c0b90042b71707bf` 仅缩进（测试文件）

`stills_select.py` 新增/保留：

- `primary_selection(preview_pics, groups) -> (urls, backups)`：首组与后备组。
  已记录的实际剧照（`preview_pics` 为组的子集）优先，避免把候选当产物；
  未过滤的爬虫结果（`preview_pics` 含组外候选）仍按排名组处理；旧扁平任务无组时按单组处理。
- `untried_urls(urls, tried)`：分组迭代与已尝试集合的唯一实现。
- `fill_verdict(missing, attempted, failures, started_with, used)`：整组切换决策。
  无新 URL 或该组失败 → 继续下一组；该组只补成功过 → 停止填充；若首组零成功，
  该组即为实际采用组（`FILL_ADOPT`）。
- 保留 `normalize_urls`、`rank_groups`、`public_groups`。

`fetch_stills` 改为单次首组扫描 + 后备组填充，删除了原先“整组全败则换主组重扫”的循环：

- 镜像组（URL 与首组重叠）不再重复请求。
- 首组全败、后备组补齐时，`total/done` 采用实际产物数量（发出一条无状态的 `images` 事件），
  不再把候选组长度当产物数量。
- 重跑时以 `info.preview_pics` 记录的已发布剧照为首组，已存在的文件直接计入，
  不会再次请求失败过的候选。
- 下载事务、取消、进度事件、插件 `public_images` 仍留在适配层；vendor 未导入任何 `javsp_web`。

行为等价性：除上述三处差异外，`test_cover_progress` 原有 21 个用例与其余内核回归全部保持通过。

## 共用参数集

`tests/test_cover_progress.py::STILL_SCENARIOS` 是唯一参数集，Web 侧
`tests/test_placeholder_artwork.py` 直接导入。双方都断言同一份
`calls/total/done/failed/duplicates/preview` 与 `retry_calls`，并核对
最终剧照文件数等于 `done`、失败位置无文件。

| 场景 | 请求与结果 |
|---|---|
| `fpre-251-20-22-20` | 组 20/20/20，原始列表 22（含 2 张封面）；仅首组 20 次，`20/20` |
| `five-failures-then-shorter-group` | 首组 5 败 → 次组 3 成：调用 5+3，`3/3`，第三组 0 次，重跑 0 次 |
| `overlapping-failed-urls-skip-the-mirror-group` | 镜像组 0 次；首组 5 + 第三组 3，`3/3`，重跑 0 次 |
| `partial-gap-is-filled-from-the-backup-group` | 首组 1 成 1 败，后备补 1 次，`2/2`，重跑 0 次 |
| `duplicate-content-is-not-a-second-still` | 组内重复记 1 次 duplicate、不计 done；`3` 个候选 / `done 2`；重跑仅重试重复位置 1 次 |
| `recorded-selection-beats-a-larger-later-group` | 已记录选择优先，不因后备组更大而改选 |
| `flat-task-without-groups` | 旧扁平任务按单组 4 次 |
| `interrupted-gallery-resumes-the-missing-position` | 已有 2 张时只补 1 次，`3/3`，重跑 0 次 |
| `disabled-stills-request-nothing` | 禁用时 0 次请求，预览列表不改写 |
| `missing-image-keeps-the-candidate-position` | 全败 `0/2`，失败位置 1、2，候选 URL 保留但无文件 |

FPRE-251 与 5→3 的具体断言：
`tests/test_cover_progress.py::test_fpre_251_record_downloads_only_the_largest_source_group`
（`stills_calls == bus` 恰好 20 条、`image_sources.preview_pics` 20 条）与
`test_shorter_second_group_success_stops_before_the_third`
（`stills_calls == broken + second`、事件 `total` 为 3）；Web 侧对应
`test_retry_uses_only_the_first_group_from_a_flat_candidate_payload` 与
`test_retry_adopts_a_shorter_second_group_without_false_failures`（含二次补图 0 次）。

## 第一阶段遗留：Web 适配层待接入（第二阶段已完成，见下节）

第一阶段时 `javsp_web/tasks.py`（A 独占）未改；第二阶段按下节接入，四项均已落地：

1. `_retry_still_selection(preview_pics, groups)` → `stills_select.primary_selection`，
   去掉 Web 侧的集合相等判断；尤其“扁平列表是某个后备组”时应从该组之后继续回退。
2. `_retry_task_images.fill_missing` → `untried_urls` + `fill_verdict`，删除重复的
   `attempted/failures/started_with` 记账与两段拷贝的 artwork 循环。
3. `preview_pics` 为空且 `stills_enabled` 时选用首组：可直接用 `primary_selection` 的返回值，
   保持“不把候选当实际产物”。
4. 已确认的 Web 侧小偏差（不影响本阶段断言）：禁用补图时
   `_retry_task_images` 的 `image_retry running` 事件仍以候选数作为 `total`
   （共用参数集以 `web_expect.total = 6` 显式记录，内核为 0）；接入时一并收口。

## 未验证

- 未走真实网络/真实爬虫与真实图床；全部为离线合成夹具。
- 未运行浏览器脚本（`next_film_stills_browser.cjs` 等），UI 层不在本阶段范围。
- 第一阶段未改 Web 补图路径，其与内核的上述 4 点在接入前由各自实现承担（第二阶段已统一）。
- 未测超大图集（数百张）下的耗时与内存，只验证了 60 候选规模。

## 撤销

```bash
git revert --no-edit f42b7c0425982adf2aa6f46388708446b5b06901
git revert --no-edit 279bd61dd339aa3fae73a660dc82ddcf4d20623a
```

或丢弃分支 `feat/integration-C-stills`（未推送 main）。两个提交互不依赖其它分支改动。

## 第二阶段：合入 A 与 Web 适配层接入

### 合并

```bash
git merge --no-edit abd005d301ae8a1a30dceb58e3544495461dd8de
# Merge made by the 'ort' strategy.
```

- 合并提交：`593209f`（`Merge commit 'abd005d…' into feat/integration-C-stills`），无冲突。
- 合入内容：`javsp_web/config_merge.py`、四处同构合并替换（`config_validation` / `movie_copy` / `server` / `tasks`）、
  `config_validation` 的 `import javsp.config` 失败转 `ValueError`、`tests/test_config_merge.py`、
  `tests/test_config_validation_messages.py`、`A.md`。
- 合并后核对：四个入口均为 `from .config_merge import merge_config as …` 别名，无残留私有 `_merge`/`_deep_merge`
  实现；`validate_config_data` 的导入与 `Cfg.model_validate` 分别在独立 `try` 中，导入失败与校验失败给出不同
  `ValueError`；A 的 `test_config_merge` 在合并树上通过。

### Web 适配层（`javsp_web/tasks.py`）

`_retry_task_images` 改为复用内核 `javsp/stills_select` 的规则，删除 Web 侧重复实现：

- 删除 `_retry_still_selection`；改用 `primary_selection(preview_pics, source_groups)` 得到首扫列表与后备组。
  已记录的实际剧照（`preview_pics` 为某组的子集）仍优先；未过滤的扁平候选/全组并集改用首组；
  扁平列表恰好等于某个后备组时从该组之后继续回退；`preview_pics` 为空且启用剧照时直接取首组。
- 删除内联 `fill_missing` 的 `attempted/failures/started_with` 记账与两段拷贝的 artwork 循环，改为
  `fill_group` + `untried_urls` + `fill_verdict`：镜像组 0 次请求、失败组后移、只补成功即停、
  首组零成功时采用实际可用的后备组（`FILL_ADOPT`）。
- 已存在的剧照先计入 `done` 再发布（`existing_indexes`），`tried` 以首扫列表初始化；adoption 仍替换
  持久化列表并裁掉超出 `total` 的 `fanart_attempt` 结果。
- `image_retry running` 事件改在选组之后发出，`total` 取实际首扫数量，因此禁用剧照时为 `0`
  （此前为候选数，参数表以 `web_expect.total = 6` 记录该偏差；现已删除该偏差记录）。
- 禁用剧照时首扫与后备组均为空、跳过 artwork 兜底，持久化的 `preview_pics` 保持候选列表不变。
- `server.py` 本阶段无需改动（A 的别名导入即满足接口）；下载事务（`.part` 写入后改名）、取消、
  进度事件与插件 `public_images` 仍在适配层；`vendor/JavSP/javsp/stills_select.py` 不导入任何 `javsp_web`，
  `__main__.py` 对 Web 的懒导入仍是基线 `8e8f31b` 已有的插件/复制/字幕边界，未新增。

### 命令与结果

```bash
python -m pytest -q tests/test_placeholder_artwork.py tests/test_cover_progress.py \
  tests/test_config_merge.py tests/test_config_validation_messages.py
# 54 passed, 109 subtests passed

python -m pytest -q tests/test_sakura_artwork.py tests/test_core_provenance.py tests/test_core_pipeline.py \
  tests/test_core_recovery.py tests/test_fanart_selection.py tests/test_multipart.py tests/test_scrape_logging.py \
  tests/test_sakura_plugins.py tests/test_copy_task_images.py
# 100 passed, 4 skipped, 53 subtests passed

python -m pytest -q tests/test_config_access.py tests/test_movie_copy.py tests/test_translation_engines.py \
  tests/test_error_messages.py tests/test_task_store.py tests/test_batch_selection.py tests/test_completed_cleanup.py \
  tests/test_cover_edit.py tests/test_daily_workflow.py tests/test_organization_log.py tests/test_local_stills.py \
  tests/test_media.py tests/test_missing_covers.py tests/test_scrape_copy.py
# 267 passed, 59 subtests passed
```

`tests/test_cover_progress.py::STILL_SCENARIOS` 同一参数集现由内核与 Web 两侧逐项断言一致
（`tests/test_placeholder_artwork.py::test_shared_stills_scenario_table_matches_core`）：

| 场景 | Web 断言 |
|---|---|
| `fpre-251-20-22-20` | 仅首组 20 次（候选 22+20 中的组 20、原始列表 22），`20/20`，重跑 0 次 |
| `five-failures-then-shorter-group` | 首组 5 败 → 次组 3 成，第三组 0 次，`3/3`，重跑 0 次 |
| `overlapping-failed-urls-skip-the-mirror-group` | 镜像组 0 次，首组 5 + 第三组 3，`3/3`，重跑 0 次 |
| `partial-gap-is-filled-from-the-backup-group` | 首组 1 成 1 败 + 后备 1 次，`2/2`，重跑 0 次 |
| `duplicate-content-is-not-a-second-still` | 组内重复记 1 duplicate、不计 done，`done 2`；重跑仅重试重复位置 1 次 |
| `recorded-selection-beats-a-larger-later-group` | 已记录选择优先，不因后备组更大而改选 |
| `flat-task-without-groups` | 旧扁平任务单组 4 次 |
| `interrupted-gallery-resumes-the-missing-position` | 已有 2 张时只补 1 次，`3/3`，重跑 0 次 |
| `disabled-stills-request-nothing` | 0 次请求，`total/done = 0/0`，预览列表不改写 |
| `missing-image-keeps-the-candidate-position` | 全败 `0/2`，失败位置 1、2，候选 URL 保留但无文件 |

新增 `test_image_retry_running_event_counts_the_selected_candidates`：`image_retry running` 的 `total`
在 20/22/20 场景为 20、5→3 场景为 5（后续 adoption 后为 3）、禁用场景为 0。

### 未验证

- 未走真实网络/真实爬虫与真实图床；全部为离线合成夹具。
- 未运行浏览器脚本；前端未改。
- 未测超大图集（数百张）的耗时与内存，只验证到 60 候选规模。
- 未跑 CI/容器；未部署。

### 撤销

```bash
git revert -m 1 --no-edit 593209f   # 撤销 A 合并（保留本分支第一阶段与 Web 适配提交前需先撤销适配提交）
git revert --no-edit <Web 适配提交>  # 再撤销 Web 适配层接入
```

或直接丢弃分支 `feat/integration-C-stills`；未推 main。