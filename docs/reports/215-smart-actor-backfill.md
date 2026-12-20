# #215 智能刮削：只补已有影片缺失的演员（脱敏报告）

- 分支：`cruz0407/215-actor-backfill-smart`（基于 `3911c8dc`，本地提交，未推送/未部署）
- 提交：`380dd310`（原 215 修复代码+测试移植）＋ `69b8854b`（智能刮削演员补缺接入）
- 范围：只增加「已有影片缺演员」的补齐链路；不改线上、不碰 NAS/真实库、不写生产；全部验证在合成夹具与离线脱敏回放中完成。

## 1. 半 Go 界面智能刮削真实入口与跳过条件（只读排查）

打勾入口：前端“智能刮削”按钮 → `POST /api/tasks/plan` → `taskscan.createGapPlan` → 后台 `gap` 任务 `runGapPlan` → `tasks.PrepareTasks{SkipScraped:true, PlanOnly:true}` → `Inspector.ClassifyGroup/Classify` → 决策 → `planChildren/childTasksForDecision` 创建修复子任务。

原有跳过/分类条件（本次未改动，只在其后追加演员缺口判断）：

| 条件 | 结果 |
| --- | --- |
| 无对应 NFO / 目录内 NFO 无法唯一对应 | `new`（重刮）或 `review` |
| NFO 标识与视频文件名冲突、索引版本/指纹不一致、NFO 不可解析 | `review` |
| 视频正在队列/处理（active）、空文件、15s 内写入 | `deferred` |
| 目录只读且缺 NFO/标题/图片 | `review` |
| NFO 有效且图片/预览完整 | `complete`（跳过）→ **本次新增：NFO 无 `<actor>` 时改判 `actors`** |
| 仅缺 `preview.jpg` | `preview` → 本次新增：缺演员时改判 `actors`（保留 `preview_missing` 配对预览子任务） |
| 仅缺简介（预设开启抓取） | `copy`（先补简介，演员缺口留待下一轮） |
| 仅缺图片且有可信图源 | `repair`（同上） |
| 扫描结果缓存（目录签名 `[版本, extra, entries]`） | 命中时直接返回旧决策；集成时把签名的版本号从 4 升到 5，升级前缓存的「已完成」行自动失效并在首次扫描重判（无需改文件或手动清缓存） |
| 只有库记录（`library_films` 无 `tasks` 行） | 计划仍按本地 NFO 判定；写入时按影片路径匹配 `library_films` 记录回填，无需任务行 |
| 飞牛增量游标 `discover_cursor` | 与本入口无关（增量发现只登记新 NFO），本次未改 |

## 2. 本次接入

- 分类：`Inspector.Classify` 记录 `nfo_actors`/`actors_missing`；新增 `ActorGapDecision`（`complete|preview` + 缺演员 → `actors`，label「补演员」，gap「演员」）。只读→`review`；预设无来源→跳过并说明原因；其它状态/已有演员不变。`Labels` 新增 `actors:补演员`，`GapLabels` 不变（缺口名直接为「演员」）。
- 子任务：`actor_backfill`（`taskscan.makeActorBackfillTask` / `tasks.newActorBackfillTask`），携带 `dvdid`、`nfo_file`、`title`、`library_id`（`indexed-…`）、`actor_crawlers`（预设 `crawler.selection`，normal 优先、其余按组名排序去重）、`network`。`preview_missing` 时按 207 规则配一个并行预览子任务。
- 处理器 `runActorBackfillTask`（`actor_backfill` 注册于 Manager）：
  1. 取消/删除即退出，不写任何文件；
  2. 写前复核：NFO 存在且 `uniqueid(num/cid)` 与任务番号一致（`tasks.NFOActorsFor`）；已有 `<actor>` → 跳过；
  3. 保护：按视频路径匹配的 `library_films` 记录及 `library_id` 记录中，`metadata_override` 含 `actress` 键（含主动清空 `[]`）→ 跳过；`progress.metadata.actress` 非空 → 跳过；
  4. 取源：一次性 Python sidecar（`javsp_web/actor_fetch.py`）复用预设选择的爬虫源码与各自 `parse_data`（含 215 的 JavDB `actor-female/actor-male` 性别识别），番号精确匹配、去重/清洗、拒绝空值/多候选（`MovieDuplicateError`）/番号不一致/超时；
  5. 写入：只重写 NFO 的 `<actor>`（其余标签、标题、简介、uniqueid、set、tag 原样），随后二写前复核 NFO（身份与演员，防并发编辑覆盖）；同事务 `progress.metadata.actress` 回写 `library_films` 与 `tasks` 的 summary/payload（不写 `metadata_override`），bump library revision；任务自身记录写入 `metadata`/`actor_backfill` 事件；
  6. 结果区分：`actor_backfill.status = filled | skipped | failed`（含 source/actress_count/records_updated/reason）；不重刮其它字段、不移动/重命名、不触发无关派生任务。成功时按现有约定调用 `OnFinish`（飞牛刷新）。
- 一致性：`actor_backfill` 归入辅助任务类型（Go `httpsrv` + Python `library`），不会在影片库另生成影片条目；详情接口对 `actor_backfill` 复用 `linked_film_id` 关联；旧详情无 override 且 metadata 无演员时沿用 215 的 NFO 演员回退。
- 前端：`INCREMENTAL_LABELS` 增 `actors`，任务类型标签/列表显示「补演员」。

## 3. 验证（合成夹具、离线）

- Go：`go build ./...`；`go test ./internal/tasks ./internal/taskscan ./internal/artwork ./internal/wire -count=1` 全部 ok。`internal/httpsrv` 存在基线自带的偶发失败 `TestDirOfAndDirSignatureBasics`（在未改动基线 worktree 重复运行同样偶发失败，与本改动无关）。
- Go 新测试：
  - `go/internal/tasks/actor_gap_test.go`：缺演员识别、`complete→actors`、无来源跳过、只读→review、其它状态不变、来源顺序确定性、`PrepareTasks` 生成 `actor_backfill` 子任务、与缺预览配对、plan_only 不产生任务。
  - `go/internal/taskscan/actor_backfill_test.go`：真实入口 `POST /api/tasks/plan` 生成 `actor_backfill` 子任务（gap_counts「演员」=1、items state=actors/submit=true）；补齐后 NFO 只增演员、其余标签不变、图片字节不变、库记录与任务进度含演员且不写 override；人工覆盖（含主动清空）与库内已有演员跳过；无演员/多候选/番号不一致/超时失败不写；NFO 身份变化拒绝写入；并发改 NFO 时保留并发结果；取消不写；重跑幂等（第二次 skipped 且不再取源）。
- Python：`pytest` 定向 297 passed（含 `tests/test_actor_fetch.py` 16 例、`tests/test_actor_backfill.py` 10 例及爬虫/复制/资料库相关用例）。
- 真实 sidecar 脱敏回放（临时自定义爬虫，未联网）：正常返回 `ok:true actress:[两人]`；多候选/番号不一致/无演员分别返回 `ambiguous` / `wrong_code` / `empty_actress` 且 `actresses` 为空。
- 前端：`npm run typecheck` 通过；`npm test` 208 passed。

## 4. 修复与生产补录的区别

本次只交付**代码修复**：让半 Go 智能刮削在离线/线上运行时对「已成功、NFO 有效但无演员」的影片自动创建 `actor_backfill` 子任务并按配置来源补齐。**没有**对任何生产库执行补录，也没有手工 PATCH 写入。生产余量需用户在界面重跑一次智能刮削；源缺失（来源无演员/多候选/超时）时任务失败并保留原因，不猜填。

## 5. 涉及文件

- Go：`internal/tasks/incremental.go`、`prepare.go`、`detail.go`、`store.go`、`queue.go`、`internal/taskscan/gap.go`、`actor_backfill_task.go`(新)、`routes.go`、`retry.go`、`scan.go`、`deps.go`、`internal/artwork/nfo.go`、`taskops.go`、`internal/wire/detail.go`、`internal/httpsrv/library.go`
- Python：`javsp_web/actor_fetch.py`(新)、`library.py`
- 前端：`src/organize/TaskInspector.tsx`、`src/pages/Scrape.tsx`
- 测试：Go `internal/tasks/actor_gap_test.go`、`internal/taskscan/actor_backfill_test.go`（以及既有夹具 NFO 补演员以匹配新语义）；Python `tests/test_actor_fetch.py`、`tests/test_actor_backfill.py`（移植）

## 6. 集成风险/未验

- 分类语义变化：NFO 无演员的“完整”影片由 `complete` 变为 `actors`，会多创建一个只读网络子任务；若某库普遍无演员，首次运行任务量增加（每个子任务一次来源请求，失败即止，不重试刷源）。
- 计划阶段不读 `metadata_override`（与 Go 版 copy 任务一致，由处理阶段权威保护）；人工清空演员的影片每轮仍会生成一个立即 skipped 的 `actor_backfill` 子任务。
- 扫描目录缓存签名版本已在集成时从 4 升到 5（`scanCacheSignatureVersion`）：升级前缓存的「已完成」目录首次 skip_scraped 扫描即重判并识别演员缺口（回归测试 `go/internal/tasks/actor_gap_cache_test.go` 覆盖升级前旧签名行）。
- Python 服务模式（`py-final`）的 `_copy_plot_decision` 链未接入演员缺口；本仓库 main 的半 Go 路径已接入。
- 未做真实来源（JavDB 线上）实测：JavDB 解析沿用 215 的离线夹具与单测；线上抓取受 403/网络影响时按“失败不写”处理。
- 未做多进程并发（两个智能计划同时改同一 NFO）压测；已有单进程写前二次复核与原子替换（tmp+rename）。