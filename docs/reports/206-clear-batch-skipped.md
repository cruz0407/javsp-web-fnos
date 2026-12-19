# 206 · 半 Go clear-batch 返回 skipped 为数字致前端 Spread syntax 错

基线 `origin/main`（`bcc86f37`），分支 `cruz0407/206-clearbatch`。

## 根因

- 前端 `frontend/src/pages/Scrape.tsx` `clearSelected` 用
  `skipped.push(...(result.skipped ?? []))`，并按 `types.ts`
  `BatchClearResult = { deleted: number; deleted_ids: string[]; skipped: BatchRetrySkipped[] }`
  消费 `skipped` 数组。
- PY `javsp_web/tasks.py::clear_selected_tasks` 返回
  `{'deleted': len(outcome['deleted_ids']), 'deleted_ids': [...], 'skipped': outcome['skipped']}`，
  其中 `task_store.delete_selected` 的 `skipped` 项为 `{id, reason}`。
- Go `go/internal/wire/routes.go::clearBatchHandler` 误把 `skipped` 写成
  `len(outcome.Skipped)`（数字），`...数字` 触发
  `Spread syntax requires ...iterable[Symbol.iterator] to be a function`，
  整批 chunk 抛错 → 前端计入「失败 21」并保留勾选。

## 修复

1. `go/internal/wire/routes.go::clearBatchHandler`：`skipped` 改为数组，每项
   `{id, reason}`（用 `httpsrv.OrderedMap` 保持键序），空时不省略仍为 `[]`；
   `deleted` / `deleted_ids` 维持 PY 形状（`deleted_ids` 为数组）。
   `go/internal/tasks/store.go::DeleteSelected` 本就返回 `[]SkippedRecord{ID, Reason}`，
   无需改动。
2. 跳过语义对齐：Python `clear_selected_tasks` 传入的 active 集合是
   `_processes | running_jobs | _cancelled_tasks`，Go 原来只收集 `status == running`
   的行（这些行在 `delete_selected` 中已先命中「执行中或排队中」），现补上
   `a.reservedTaskIDs()`（API 取消后进程仍在退出的窗口，对应 `_cancelled_tasks`），
   使该窗口返回「任务进程仍在退出，请稍后再清除」而不是误删。
3. 接口形状核对（PY vs Go，逐字段）：
   - `POST /api/tasks/clear-batch`：修后一致（`deleted` 数字、`deleted_ids` 字符串数组、
     `skipped` `{id, reason}` 数组）。
   - `POST /api/tasks/completed/clear`、`POST /api/tasks/failed/clear`：
     PY `_clear_idle_tasks` 返回 `{'deleted', 'deleted_ids', 'skipped': 数字}`，
     Go `clearIdleTasks` 同键同类型（`skipped` 为数字，与 PY 一致，保持不动）。
   - `POST /api/tasks/retry-batch`：Go 已有 `skipped` 为 `{id, reason}` 数组。
   - `GET /api/tasks/selection`：已由既有测试固定键序与形状。
   - 其他 `skipped` 字段端点（stills / image-search / schedule-run）PY 侧也是数字/布尔，
     Go 一致，未动。
4. 前端未改行为：`frontend/src/types.ts` 的 `BatchClearResult` 已与 PY 返回精确匹配
   （`skipped: BatchRetrySkipped[]`，`name?` 可选），无需补类型。

## 测试与验证（本机 Windows，Go 1.26.12 toolchain，CGO_ENABLED=0）

- 新增 `go/internal/wire/app_test.go::TestTasksClearBatchSkippedArrayShape`：
  种子 `clear-me(cancelled)` / `running` / `queued` / `busy(image_retry_running)` /
  `media(task_type=media)`，请求含 `missing`，逐字节断言响应为
  `{"deleted":1,"deleted_ids":["clear-me"],"skipped":[{"id":"missing","reason":"记录不存在或已被清除"},{"id":"running","reason":"任务执行中或排队中，不能清除"},{"id":"busy","reason":"正在补图或搜索封面，不能清除"},{"id":"media","reason":"影片库记录需在影片页维护，不随工作台清除"},{"id":"queued","reason":"任务执行中或排队中，不能清除"}]}`，
  并断言无跳过时 `skipped` 为 `[]`。
- `go vet ./...`：无输出（通过）。
- `CGO_ENABLED=0 go test ./... -count=1`：23 个包全部 `ok`（含 wire 19.5s / tasks / taskscan）。
- Linux 构建：`CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -buildvcs=false -ldflags='-s -w'` 成功（26M）。
- Python 对照：`python -m pytest tests/test_batch_selection.py -q` → 8 passed（PY 形状未变）。

## 待协调者复验（NAS 8092 半 Go）

点「批量清除」不再出现 Spread syntax 报错；提示「成功 N 条、跳过 M 条、失败 0 条」
且跳过列表逐条显示 `{id, reason}`。