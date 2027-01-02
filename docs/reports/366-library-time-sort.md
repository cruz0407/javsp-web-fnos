# #366 影片库“最近入库”排序对齐飞牛媒体文件时间

基线：`origin/main` = `4f82751b`（合并了 #365 任务流程重设计；本分支已 fast-forward 合并并保留其文件）。改动范围：`go/internal/tasks`、`go/internal/httpsrv`、新增 `go/internal/mediatime`、Go 测试、本报告。未改 Python 运行时、前端、写操作、`library_films` 内容语义、生产或原片。

## 结论与根因

- Go 的真实 `/api/tasks?view=overview` 由 `httpsrv.TasksHandler` 交给 `LibraryService`（`library.go::ordered`），不是 `tasks.TaskStore.Page`。`LibraryService.ordered` 选择 `sort=added_at`/默认排序时按 `library_films.summary.added_at`（缺失时 `_first_at`）排序；同一批扫描的 `added_at` 是抓取完成顺序，不是飞牛展示的媒体文件时间。
- `tasks.TaskStore.Page` 的 overview 分支只识别 `publish_date`，其余（包括 `added_at`）全部落到 `created_at`；同一批次 `created_at` 相同后仅剩 `id` 顺序。该路径仍按任务要求修正，保持与 `LibraryService` 同一排序语义，覆盖 parity/测试调用方。
- 飞牛按本地媒体文件时间展示；现场 NAS `mtime`/`ctime`/`btime` 一致，因此选真实文件 `mtime` 作为首选时间。

## 实现

### 共享媒体时间解析 `go/internal/mediatime`

- 候选路径优先取 `payload.file_organizer.organized_files`，其次 `payload.input_files`、`summary.input_directory`，最后 `save_dir + file_name`（并尝试目录+文件名）；只接受视频扩展名的普通文件。
- 优先 `os.Stat` 真实文件（仅 regular file）的 `ModTime`，有界 8 并发；单次查询内去重。
- 真实文件不存在或不可读时才查 `data/media_index.db`（只读、不创建库）：先 `files.mtime_ns`，再 `media.payload.mtime_ns`（`json_valid` 保护）。只按绝对路径精确匹配（统一斜杠/大小写/相对路径绝对化；可选 `JAVSP_FNOS_PATH_MAP` 容器↔宿主前缀互转），绝不按文件名 basename 匹配；同名不同目录不会误绑。
- 解析结果按规范路径缓存 30 秒（有界 8192 条），缺失也缓存；不会遍历目录，只探测已匹配影片的已知视频路径。
- 不新增数据库字段、不改变写路径或 `library_films`；不向前端返回额外路径字段。

### `TaskStore.Page`（overview，`sort=added_at`）

- 对当前搜索/筛选/分组条件后的所有 eligible 影片做一次轻量投影查询，解析媒体时间；回退链：真实文件 mtime → `summary.added_at` → `summary.created_at` → `tasks.created_at` → 排序尾。
- 全局 Go 排序后再切片 `offset/limit`（offset 仍按原 total 夹紧），分页只回查当前页的完整 `summary/task_ids`；方向 `desc/asc` 均生效，同时间固定 `id` 升序 tie-break。
- 无时间影片始终排在末尾；分页稳定。
- `publish_date`、`created_at`、`updated_at`、任务列表（`view=all/manual`）排序保持原分支不变。

### `LibraryService`（实际影片库 overview）

- `ordered`：入库排序（`added_at` 与默认/旧 `created_at`）的主时间优先使用媒体文件 `mtime`，缺失时用 `summary.added_at`（仍保留原 `_first_at` 兜底）；`publish_date`、`updated_at` 分支不动。
- 媒体时间按 collection entry 缓存 30 秒；`mediaVersion` 参与 order 缓存 key 和 overview response/ETag 缓存 key，因此文件时间变化后在 TTL/刷新时可产生新排序与新 ETag；搜索、分组、合集过滤、分页仍在全局顺序上执行。
- 现有 `overview_golden.json`（无真实文件的夹具、`added_at` 缺失场景）排序与 payload/ETag 保持不变。

## 验证

- `go test ./internal/mediatime ./internal/httpsrv ./internal/tasks -count=1`：通过（含新增 `TestOverviewAddedAt*`、`TestOverviewOtherSortsNotRegressed`、`TestLibraryOverviewAddedAt*`、`TestResolve*` 及既有 golden/缓存测试）。
- `go test ./internal/wire -count=1`：通过。
- `go vet ./...`、`go build ./...`：通过。
- `frontend/`：`npm run typecheck`、`npm test`（317/317）、`npm run build` 通过（前端未改，`libraryRequest` 继续发送 `sort=added_at&direction=desc`）。
- 新增测试覆盖：同批次相同 `created_at` 且 `added_at` 顺序与 mtime 不同时的全局 desc/asc 与分页；时间相同 id tie-break；搜索/女优/年份分组下顺序；mtime→added_at→summary.created_at→列 created_at→尾部回退；`media_index` files/media 路径精确匹配与同名不同目录安全；组织后路径优先；合并组取代表影片时间；`publish_date`/`updated_at`/任务列表不回归。

## 未验证/限制

- 本机 `data/` 仅有测试夹具，未连接生产 NAS 或生产 `tasks.db`/`media_index.db`；未对真实 120 部影片和现场截图做只读对比（按现场给出的文件时间顺序用合成夹具等价验证）。
- 未改 Python `javsp_web/library.py`（Go runtime 为当前生产入口）；若仍运行 Python 后端，其排序不会自动采用媒体 mtime。
- 本机 `CGO_ENABLED=0`，未运行 `-race`；未部署、未推送、未修改生产数据或原片。
