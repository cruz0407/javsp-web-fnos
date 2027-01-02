# #367 影片库“最近入库”改为文件创建时间并保留无损修复原位置

基线：`origin/main` = `bd754222`（含 #366 媒体时间排序）。改动范围：`go/internal/mediatime`、`go/internal/httpsrv`、`go/internal/tasks`、`go/internal/videorepair`（修复记录持久化/继承）、Go 测试与本报告。未改前端、Python 运行时、API 字段或排序参数名，未写/未改媒体文件，未部署、未推送、未改生产数据或原片。

## 结论与根因

- #366 使用媒体文件 `mtime` 排序。普通文件在 fnOS 上 `mtime/ctime/btime` 接近一致，所以恰好与原入库顺序相符；但 JavSP 无损修复把目标替换成新 inode 后，修复后的 `mtime`/`btime` 变成修复时间（现场 HMN-446 16:10、JUR-769 18:08），两片跳到最前。
- 文件创建/出生时间是 fnOS `btim` 的语义（Linux `statx STATX_BTIME`），普通文件对应原始下载/入库顺序。修复后的新 inode 的当前 `btime`/`mtime` 都不能代表原位置；修复提交已持久化原片 `original_meta`（`mtime_ns`；后续修复还会记录 `btime_ns`），可据此恢复原位置，无需保留原片备份、无需重跑修复、无需改媒体文件。

## 实现

### 1. 创建时间解析 `go/internal/mediatime`

- Linux 新增 `birth_linux.go`：`unix.Statx(..., STATX_BTIME, ...)`，要求 `Mask & STATX_BTIME != 0` 且 `Btime.Sec > 0`，返回纳秒；syscall 失败/文件系统不提供 btime 时返回 `ok=false`，绝不伪造 btime。非 Linux（`birth_other.go`）返回 `ok=false`。
- 每片解析顺序：
  1. 若 `video-repair.sqlite3` 中有该影片（影片 id 或合并组 `task_ids`）的有效修复原片记录：使用 `original_meta.btime_ns`（新记录优先），否则 `original_meta.mtime_ns`（已有记录）；当前候选的新 inode `btime/mtime` 不参与覆盖。
  2. 否则取候选普通本地文件的 birth time（statx）；文件系统无 btime 时回退 `os.Stat` 的 `mtime`。
  3. 文件缺失/不可读时回退 `data/media_index.db` 的 `files.mtime_ns` → `media.mtime_ns`（只按绝对路径精确匹配，保持 #366 的同名不同目录安全）。
  4. 仍未解析时由调用方按原有顺序回退：`summary.added_at` → `created_at` → `tasks.created_at` → 排序尾；同时间固定按 `id` 升序 tie-break。
- `Query{IDs, Paths}` + `ResolveQueries` 为影片级入口；`Resolve`/`ResolveBatch` 保持兼容。新增 `SetStatFunc` 注入创建时间/回退（测试用），生产为 nil 时走平台 statx。
- 修复原片记录只读查询 `video-repair.sqlite3`（`commits JOIN jobs`，只取真正发生替换/恢复的 phase：`replace_intent/installed/post_verified/verified_installed/cleanup_intent/cleanup_unknown/cleaned/rolled_back/needs_attention`；按 `created_at DESC, job_id DESC` 取每片最新一条，最多 10000 条）。查询只返回 `Time` 数值，不返回路径/标题；媒体文件只 stat 不打开写入，不遍历目录。
- 路径缓存与修复记录缓存均为 30 秒有界缓存（路径缓存 8192 条上限），`Invalidate` 同时清空；被取消的请求不污染修复缓存。

### 2. 修复持久化原创建时间 `go/internal/videorepair`

- `commits.original_meta` 在替换前（`prepared` 与 `backup_ready` 写入口）追加可选 `btime_ns`（`originalMetaJSON`）。`FileMeta` 字段与 JSON 结构不变，旧恢复/清理路径反序列化到 `FileMeta` 时忽略该新增键；没有 btime 时完全省略该键，旧记录字节不变。
- Linux `stat_linux.go`：`sourceBTimeNS` 通过 statx 读取锁定源文件的 birth time；非 Linux 返回 0。
- 连续修复继承（`originalRepairBTimeNS` / `inheritOriginalBTime` + `Store.PreviousOriginalMeta`）：若同一影片已有更早的修复提交，且原片 `original_meta.mtime_ns` 等于当前源文件 mtime（说明无损修复链保留了原 mtime），则沿用更早记录的原 `btime_ns`，避免第二次修复把上一次修复的新 inode 时间当成原始创建时间；新下载文件（mtime 不同）仍记录自身 btime。

### 3. 排序调用方 `go/internal/tasks`、`go/internal/httpsrv`

- `TaskStore.Page`（overview，`sort=added_at`）：投影查询新增组内 `task_ids`，把 `[id] + task_ids` 与候选路径一起交给 `ResolveQueries`；其余回退链、全局 Go 排序后切片、分组/过滤/分页与 `publish_date`/`created_at`/`updated_at`/任务列表分支不变。
- `LibraryService.entryMediaTimes`（实际影片库 overview）：`libraryMediaQuery` 同样携带 `id + task_ids`；30 秒 entry 缓存与 `mediaVersion`（order 缓存键、response/ETag 缓存键）机制不变，搜索/筛选/分组/合集/分页仍在同一全局顺序上执行；`publish_date`、`updated_at` 分支不动，API 仍接收 `sort=added_at`。

## 验证

- `go test ./... -count=1`：全部通过（含 `internal/mediatime`、`internal/tasks`、`internal/httpsrv`、`internal/videorepair`、`internal/wire`）。
- `go vet ./...`：通过。
- Linux 交叉编译：`GOOS=linux GOARCH=amd64 go build ./...` 通过；`GOOS=linux GOARCH=amd64 go test -c` 编译 `mediatime`/`videorepair` Linux 测试通过。
- `frontend/`：`npm run typecheck` 通过；`npm test` 317/317 通过；`npm run build` 通过（前端未改动，`libraryRequest` 仍发送 `sort=added_at`）。
- 新增/调整测试覆盖：
  - birth time 优先、mtimes 顺序相反时仍按创建时间 asc/desc；文件系统无 btime 时正确回退 mtime；media_index/added_at/created_at/column created_at/排序尾回退链保持（原 #366 测试在无 btime 模拟下继续通过）。
  - 修复路径：`original_meta.mtime_ns`（现场 HMN-446/JUR-769 数值）在只有修复 DB 记录、无备份、文件 mtime/btime 均更新为修复时间时仍保持原位置；新记录 `btime_ns` 优先于 `mtime_ns`；替换前 phase（`prepared`/`backup_ready`）不覆盖真实 btime；同片多次修复取最新记录；合并组 `task_ids` 可命中；修复 DB 缺失/缺表安全；30 秒缓存 TTL 到期后生效。
  - 任务 overview 与影片库 overview 的 desc/asc、分页第 2 页、搜索、女优分组在全局创建时间顺序上一致；`publish_date`/`updated_at`/任务列表排序不回归；返回页不泄露 btime/修复原片元数据。
  - 修复提交 `original_meta` 持久化 `btime_ns` 且不改变 `FileMeta` 反序列化；连续修复继承原 btime、新下载不继承、其他影片不串用。
  - Linux `statx` 解析测试（`STATX_BTIME` mask、纳秒、零值拒绝）与临时文件 btime/回退测试（`birth_linux_test.go`、`btime_linux_test.go`，本机为 Linux 构建标签测试，仅交叉编译未运行）。

## 未验证/限制

- 本机为 Windows（无 Linux 运行时、无 Docker/WSL），Linux 专属 statx/btime 测试仅完成交叉编译，未在 Linux/fnOS 内核上实际运行；Windows 上默认走 mtime 回退，测试通过 `SetStatFunc` 注入创建时间与无 btime 场景。
- 只读现场核对：通过 `trim-cli` 只读确认容器 data 目录挂载及 `video-repair.sqlite3` 存在；`trim-cli file download-url` 对下载地址做了脱敏、文件数据接口在本机探测失败，未能直接读取生产 `tasks.db`/`media_index.db`/`video-repair.sqlite3`，因此未对生产 10 部影片顺序做逐项脱敏复核；测试使用现场给出的 `original_meta.mtime_ns` 数值（1797624299090515317、1796569888092046067）做等价恢复验证。
- 生产环境 30 秒缓存窗口内新完成的无损修复仍可能短暂按旧缓存排序，TTL 到期或进程重启后使用修复原片时间；不重跑已有修复成品，不改媒体文件。
- 未改 Python `javsp_web/library.py`（Go runtime 为当前生产入口）。未部署、未推送、未修改生产数据或原片。
