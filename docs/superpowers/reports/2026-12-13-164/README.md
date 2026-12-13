# #164 整合：飞牛重复写入与旧海报

- 基线：`main` `1297c662da36ce19237ba1684e84174b7cd7d86e`（含 #163 整合）
- 候选分支：`fix/164-integration`（只推候选，未合 `main`，未更新 `latest`，未部署 NAS）
- 输入：A 报告；B `fix/164-B-fnos-writes` @ `71e5a071`；C `fix/164-C-fnos-ui` @ `f3aba745`；
  D `fix/164-D-poster-trace` @ `82cc25ea`

## 一、合并与祖先核对

| 步骤 | 提交 | 说明 |
| --- | --- | --- |
| 基线 | `1297c662` | #163 的 A/B/C 已并入（browser/discovery/frontend discovery） |
| 合 B | `246dea4e` | `--no-ff`，无冲突 |
| 合 C | `be006631` | `--no-ff`，无冲突 |
| 合 D | `5a9e7236` | `--no-ff`，无树改动：D 只新增 `tests/test_fnos_poster_refresh.py` 与 `docs/.../D.md`，二者在 B 中逐字节相同（`git diff 82cc25ea 71e5a071 -- <两文件>` 为空） |

- 祖先核对：`71e5a071`、`f3aba745`、`82cc25ea` 均为候选分支祖先
  （`git merge-base --is-ancestor <sha> HEAD` 均成立）。
- 与 `main` 的 #163 无内容冲突：`2e402c00..1297c662` 只改 `javsp_web/browser_manager.py`、
  `discovery*.py`、`frontend/src/features/{discovery,manual-verification,task}`、
  `frontend/src/pages/Explore.*` 与对应测试；#164 只改 `javsp_web/fnos_bridge/*`、
  `javsp_web/fnos_bridge_api.py`、`frontend/src/features/fnos/*`、`frontend/src/pages/FnosBridge.tsx`。
  合并后 #163 的后端与前端回归仍通过（见第五节），B/C/D 的飞牛改动全部保留。

## 二、18 批的根因（A 证据 + 代码）

23:32:12–23:35:48 的 18 次运行 = 1 次全库 + 17 次服务端自动 resume：

1. `GET /api/fnos-bridge/status` 调用 `manager.start()`（旧 `fnos_bridge_api.py:72-75`）。
2. `start()` 每次都执行 `recover_interrupted()`，把任何 `status='running'` 的批次改成
   `interrupted`（旧 `manager.py:160-169`、`state.py:398-405`）——包括本进程正在跑的那一批。
3. 状态请求落在批次运行期间时，`start()` 置 `_resume_due = now + 5`；单批约 11.4 秒，到期时批次早已结束，
   `_tick` 立即启动 `mode=resume`。
4. resume 继承 `scope=full`，`_candidates(scope="full")` 直接返回全部 89 个 NFO，绕过未变更跳过。
5. `sync_artwork` 每轮无条件重编码并覆盖 2 张目标 WebP；`update_item`/`update_artwork` 每轮都写
   `update_time`，飞牛界面因此认为“已更新”。

计量（A 报告）：18 批 × 89 条 = 1,602 次 `handle_nfo`、1,602 条影片 SQL UPDATE、
1,602–3,204 条封面/背景 SQL UPDATE、3,204 次目标 WebP 写入；每批 `pending_before/after = 0`，
增量队列始终为空，失败/跳过 0。

修复：`GET /status` 改为纯读（不再调用 `start()`）；`start()` 每个进程只做一次恢复
（`_start_lock` + `_started`），后续调用只保证调度线程存活。`_state_stats()` 在状态库不存在时
直接返回空统计，不创建状态库。

## 三、四条旧海报链

| 链 | 旧行为 | 修复 |
| --- | --- | --- |
| 失败重试 | `_write_webp`/`update_artwork` 的异常被吞，条目仍记 `succeeded`，目标停在旧图 | 写入或数据库引用失败时返回失败、条目留在 `pending`，下次同步重试；重试成功后目标与源图逐字节一致 |
| 同名同尺寸改图 | 重刮写回同名同尺寸且 mtime 未变的图，签名相等 → 入队事件被跳过，旧图残留 | 显式入队（scrape 事件）强制处理一次；`entries.artwork` 记录本轮实际写出的目标标记（大小/mtime），下一轮据此判断目标是否仍是自己写的 |
| 目录+直属影片行 | 只更新匹配到的目录行，同目录影片行仍指向旧封面 | `TrimDB.items_for_directory()` 同时返回目录行与直属子项（LIKE 通配符转义、只取直接子级），两行引用同一张新图 |
| 目标被删 | 引用有效但目标 WebP 丢失，签名未变 → 增量永远跳过 | 目标缺失时按“需要修图”处理，全库与增量都会补齐；补图完成后只对该影片做一次增量更新 |

另外：`TrimDB.update_item`/`update_artwork` 先与库内行做差量比较，未变化的列不再写，
也不刷新 `update_time`；全库第二次运行只走读、零业务 SQL、零图片写。

## 四、计数（同一批数据）

| 指标 | 值 |
| --- | --- |
| 飞牛条目 | 89 |
| 源/目标图片 | 89 poster + 89 fanart = 178 |
| 循环期 `handle_nfo` | 1,602（18 × 89） |
| 循环期影片 SQL UPDATE | 1,602 |
| 循环期封面/背景 SQL UPDATE | 1,602–3,204（目录行是否存在） |
| 循环期目标 WebP 写入 | 3,204（18 × 178） |
| 循环期失败/跳过 | 0 / 0 |
| 循环期增量队列 | 每批前后均为 0 |
| 修复后第二轮全库 | 业务 SQL 0、图片写 0 |
| 修复后增量（无变更） | 0 候选、不遍历媒体目录 |

## 五、验证（本机，候选分支）

后端（`PYTHONPATH=.;vendor/JavSP python -m pytest`）：

- 飞牛套件 11 个文件 **162 passed**：`test_fnos_bridge`、`test_fnos_bridge_api`、`test_fnos_database`、
  `test_fnos_database_delete`、`test_fnos_incremental`、`test_fnos_path_io`、`test_fnos_path_map`、
  `test_fnos_video_match`、`test_fnos_automation`、`test_fnos_writes_164b`、`test_fnos_poster_refresh`。
- 本次新增 1 例：`test_polling_leaves_a_running_batch_running`（100 次状态轮询后批次仍 `running`、
  `resume_pending` 保持 false、状态库 mtime 不变）。该例在基线 `1297c662` 上为红
  （`resume_pending=True`），修复后转绿。
- 既有覆盖：`test_hundred_status_polls_create_nothing`（不建状态库、不拉线程）、
  `test_real_interrupted_batch_recovers_once_per_process`、`test_concurrent_tabs_and_startup_recover_once`、
  `test_concurrent_manual_runs_are_serialized`；
  `test_second_full_sync_walks_but_writes_nothing`、`test_incremental_after_full_is_a_no_op_and_never_walks`、
  `test_single_movie_change_touches_only_that_movie`；
  四条海报链：`test_failed_webp_write_keeps_entry_retryable`、`test_failed_db_artwork_update_keeps_entry_retryable`、
  `test_same_size_same_mtime_rescrape_replaces_old_poster`、`test_stale_video_row_follows_directory_reference`、
  `test_missing_target_file_is_repaired_without_a_signature_change`、
  `test_missing_target_is_repaired_by_incremental_sync`、`test_directory_reference_drift_is_repaired_without_copying_the_image`；
  自动同步补图：`test_scrape_completion_updates_artwork_incrementally_once`、
  `test_artwork_repair_completion_updates_film_incrementally`。
- WebP 内容与引用：`assert_target_matches` 对目标文件同时比对 SHA-256 与解码像素，
  并要求目录行与影片行 `posters` 引用同一张新图（`test_rescrape_refreshes_target_and_directory_reference`）。

#163 回归（证明 main 侧未被破坏）：`tests/test_page_problem.py`、`tests/test_discovery_priority.py`
39 passed + 31 subtests。

前端（`npm --prefix frontend`）：

- `npm test` → **148/148**（含 C 的 10 例本轮用例与 #163 的恢复用例）。
- `npm run typecheck` → 通过（0 错误）。
- `npm run build` → 通过（`app.js` 352.18 kB，产物在 gitignore 内，未提交）。

浏览器（`PYTHON=python node tests/next_fnos_scrape_browser.cjs`，真实后端 fixture + Vite）：

- 原有：空状态/未登录/状态与任务失败重试/路径失败、桌面与手机的同步与刮削、数据库缺失、进行中、
  失败恢复、设置展开、重复提交。
- 本次新增桌面 1440×900 与手机 390×844 各一组“本轮”断言：
  全库结束（模式/范围/计数 `更新 89 · 跳过 0 · 失败 0 · 检查 89 · 无变化 0 · 待处理 0 → 0`、
  开始/结束时间、`封面/背景 写入 2 · 未写入 1 · 失败 1`、明细截断提示、“仍显示旧海报”告警）；
  定时全库运行中（`正在同步 · 自动 · 全库`、计数取运行中批次、日志只含本轮“开始定时同步”、
  不含上一轮“成功 89”）；空跑（`本轮已结束 · 增量 · 无变化`、“本轮没有需要处理的变更”、
  `图片 本轮没有处理条目`、无旧海报告警）；重试（`重试 · 全库`、`待处理 2 → 1`）；
  双确认只发 1 次 POST（取消 0 次；同帧双击“确认同步” 1 次）。
- 隐私：断言本轮统计块不含 `trim_db`、`trim_img_dir`、媒体目录路径；两尺寸均无横向溢出。
- 截图：`shots/`（`*-fnos-round-full/live/empty.png` 及既有状态图）。

## 六、候选 SHA 与 CI

- 候选 SHA：`2183a97118c13209bc08d24e5fdc85804f7c67e9`（`2183a971`，代码 + 测试 + 截图）。
- CI：GitHub Actions `Docker (fnos bridge)`，`workflow_dispatch` on `fix/164-integration`，
  run [49131896467](https://github.com/cruz0407/javsp-web-fnos/actions/runs/49131896467)。
  CI 状态：**success**（`2026-12-13T16:06:24Z` → `16:18:28Z`，全部步骤通过，含
  `Real desktop acceptance (Chromium/Xvfb/x11vnc/noVNC)`、`Manual verification regression`、
  `Rehearse isolated upgrade and rollback`、`Verify source health, crawler versions, copy and artwork`；
  `Push verified container` 与 `Compare last published image size` 按设计跳过——分支不是 `main`）。
- 本报告以 docs-only 提交追加，不改变代码内容；该追加提交不再重跑同 SHA CI（沿用仓库既有约定）。
- `main` 在本候选期间前进到 `5ed49177`（仅 #163 报告文档），合并后 `main` 上的同 SHA 运行与
  镜像 digest 见合并回报。
- 候选分支未推送镜像标签；`latest` 只在 `main` 的同 SHA 运行里重打，未部署 NAS、
  未运行 `trim-cli`、未触碰生产库。

## 七、测试/实现/报告提交

| 类型 | 提交 |
| --- | --- |
| 测试 | `1a65c65c` test(164): lock read-only polling and this-round UI |
| 实现 | B `246dea4e`、C `be006631`、D `5a9e7236`（合并提交，内容来自各分支） |
| 报告 | `e1b0d688`（A 报告）、`2183a971`（截图）、本报告提交 |

## 八、未验证 / 已知限制

- 真机飞牛库（`trimmedia.db`）与 `/trim/img` 的实际写入未在本机复验；A 报告记录目标 WebP 的
  SHA-256 在现有只读权限下不可读，只能证明“大小一致 + 同参数确定性编码”。B 的单元测试
  在独立 SQLite/临时目录中做了逐字节与像素比对，不等价于生产库实测。
- NAS 侧 100 次 1 秒真实轮询未重放；以单元测试的同路径 100 次请求代替。
- Windows 下 `test_signature_cache_is_scoped_to_one_run` 曾在一次合并跑中出现临时目录清理竞争
  （`WinError 145 目录不是空的`），单独重跑与整套重跑均通过；未在 CI（Linux）出现。
- 跨两个浏览器标签同时确认同步仍可能各自 POST，服务端 409 会拒绝第二个；本轮只验证单页双确认。
- 试运行进行中刷新页面时，`current_mode` 不含 `dry_run`，面板显示“进行中”而非“试运行”。
- `History.tsx` 的同步记录摘要仍由 `model.ts` 的 `runSummary` 渲染，未改成本轮模型。

## 九、回退

- 整体：`git revert -m 1 5a9e7236`、`be006631`、`246dea4e`（按需从新到旧），或直接把候选分支删除、
  继续使用 `1297c662`。
- 数据兼容：`entries` 新增 `artwork` 列，`connection()` 打开旧状态库时自动 `ALTER TABLE` 补列；
  回退代码后该列保留但不被读取，旧库可继续使用（已同步条目首轮可能因缺少 artwork 标记多写一次图）。
  `TrimDB` 只改写入的差量与目标行选择，不迁移飞牛库结构。
- 回退后必须同时撤回 `fix/164` 之前部署的镜像；本分支未构建/推送镜像。