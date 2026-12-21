# 215 补录演员误跳过修复（本地、脱敏）

- 基线：`main 79f1ccce`；工作分支：`cruz0407/tripodfish`
- 范围：仅本地合成夹具/脱敏回放与本地提交；未推送、未合并、未部署、未访问生产/NAS/真实库。
- 说明：本报告与测试夹具中的演员名、标题、路径均为合成值，不含生产真实数据或日志原文。

## 根因

1. `runActorBackfillTask` 的“已有演员”保护遍历 `CatalogRecordsForVideo` 匹配到的所有记录，并对 `progress.metadata.actress` 直接做 `len(ToStrings(...)) > 0`：
   - `[""]`、`["   "]`、重复空白等被算作已有演员（详情前端会 trim/filter，所以详情显示“未记录”）；
   - 旧任务记录、辅助任务记录（actor_backfill/copy/preview/artwork_repair）或与当前展示无关的重复记录中的 actress 也会触发提前 skipped；
   - 只读 `library_films.payload`，而 `catalog_detail`/详情把 `summary` 覆盖在 `payload` 上，摘要中的空值/展示值可能与 payload 不一致。
2. `progress.metadata.actress` 在解析 `JAVSP_PROGRESS` 事件时未规范化：草稿值 `[""]`/空白/重复直接进入 summary/payload。
3. 详情 `taskDetailTail` 用 `pyTruthy(metadata.actress)` 决定是否回退读取 NFO：`[""]` 为 truthy，导致即使补录已写入 NFO，详情仍不回填演员、继续显示无演员。
4. `PatchFilmActors` 只 trim 未去重，重复/空白写法可能重复写入记录。

## 修复

- 新增 `tasks.CleanActorNames/ActorNamesAny`：接受字符串或列表，逐项 trim、丢弃空白项、按源顺序去重（与详情展示一致）。
- `tasks/progress.go`、`tasks/detail.go`：`ProgressFromLogs` / `TaskProgress` / `OrderedProgressFromLogs` / `OrderedTaskProgress` 解析 metadata 事件及 `metadata_override` 时规范化 actress（仅保留有效非空值）。
- `tasks/store.go`：
  - `CatalogRecordsForVideo` 返回 `summary` 覆盖 `payload` 的展示有效记录（与 `catalog_detail` 同口径），SQL 路径匹配 trim 尾部 `/`、确定性 `ORDER BY id`、上限 100；
  - `PatchFilmActors` 写入前去重/过滤空白。
- `taskscan/actor_backfill_task.go`：
  - 人工 `metadata_override`（含主动清空 `[]`）仍对匹配到的所有同影片记录全局保护，不放宽；
  - “已有演员”只判定当前目标展示记录：优先任务的 `library_id` 记录；缺失时回退到与库展示同优先级的代表记录（非辅助、非 indexed、succeeded、最新 created_at、id）；以 `CleanActorNames` 判断有效演员；
  - 其他旧/辅助/重复匹配记录不再阻断补录；取源结果同样规范化去重。
- `wire/detail.go`：详情在无 override 且清洗后无有效演员时回退 NFO 演员，并对展示值做规范化（修复 NFO 已写入但详情仍空白的展示同步问题）。

## 回归覆盖（新增）

- `go/internal/taskscan/actor_backfill_test.go`
  - `TestActorBackfillHandlerTargetRecordIgnoresInvalidAndOtherRecordActors`：目标 NFO 无演员；覆盖目标 actress 为空字符串、空白、重复空白，旧任务记录有真实演员，辅助旧补录记录有演员，摘要空 actress 覆盖陈旧 payload 等；修复后从可信来源补录并同步 NFO/目标记录/其他匹配记录/任务详情进度。
  - `TestActorBackfillHandlerFallsBackToDisplayRecordWhenLibraryIDMissing`：`library_id` 记录不存在时回退展示代表记录，辅助旧记录不阻断。
  - `TestGapPlanToActorBackfillFillsNFOAndDetail`：真实 `POST /api/tasks/plan` → `gap` 任务创建 `actor_backfill` 子任务 → 子任务补录 → NFO/库记录/详情。
  - `TestActorBackfillHandlerNFOReplaceFailureWritesNothing`：NFO 原子替换失败时任务 failed、NFO 与记录不变。
- `go/internal/tasks/actress_test.go`：`CleanActorNames` 归一化、进度解析丢弃空白 actress、`CatalogRecordsForVideo` summary 覆盖与 `PatchFilmActors` 去重。
- `go/internal/wire/actor_detail_test.go`：任务行详情与库记录详情在 metadata actress 为空白时回退 NFO 演员。

## 验证

- 修复前（临时回退 `actor_backfill_task.go` 到基线跳过逻辑）运行新增回归：5 个子用例 + `FallsBackToDisplayRecord` 全部按预期失败，日志为 `影片资料已有演员，跳过补录`（skipped）。
- 修复后：
  - `cd go && go test ./internal/tasks ./internal/taskscan ./internal/wire -count=1` 全绿；
  - `cd go && go test ./... -count=1` 全绿；
  - `cd go && go vet ./...` 无输出；
  - 新增/改动文件 `gofmt` 无差异（仓库既有文件为 CRLF 检出，未批量改写既有文件）。
- 已有测试复跑通过：手动 override/主动清空保护、已有演员跳过、无来源/超时/番号不一致失败、并发改 NFO 保留并发结果、幂等重跑、图片字节不变、其他标签保留。

## 失败记录/未验项

- 未访问生产库/NAS、未做真实来源联网实测；未验证生产现有历史记录的字段分布（仅以合成夹具覆盖空字符串/空白/重复/旧任务/摘要覆盖形状）。
- 未跑 `-race`（本机无 gcc/CGO 工具链）；未做多进程同时写同一 NFO 压测。
- 未验证 Python 服务模式的同名展示路径（本次修复集中在 Go 生产链路）；未部署/推送/合并。