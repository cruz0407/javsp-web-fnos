# #370 持久化影片原始创建时间，清除修复/任务列表后仍保持原排序位置

基线：`origin/main` = `59220c90`（含 #367 创建时间排序与 #368）。工作树：`cruz0407/durable-creation-time`。改动范围：`go/internal/mediatime`、`go/internal/tasks`、`go/internal/httpsrv`、`go/internal/videorepair`（修复流程稳定持久化接入）、Go 测试与本报告。未改前端、Python 运行时、API 字段或排序参数名；未写/未改任何媒体文件；未推送、未部署、未修改生产数据或原片。

## 问题与根因

#367 从 `video-repair.sqlite3` 的 `commits.original_meta` 读取修复前创建时间，但该记录位于修复列表账本中：用户在“转换与修复中心”执行**清除列表**（`ClearTerminalRecords` 删除 terminal `jobs`/`commits`/`events`/空 `batches`）或此前清理记录后，`video-repair.sqlite3` 中 HMN-446/JUR-769 的提交已不存在（现场 `jobs=0`）。已修复影片因此失去原时间，只能回退到修复后新 inode 的 btime/mtime（2027-01-02 修复时间），再次跳到“最近入库”最前。

修复后的新 inode 的 btime/mtime 无法仅靠 statx 还原；决定媒体库排序的原始创建时间/首次入库位置不能只存在于可被清除的 repair ledger 中。

## 持久存储与排序规则

### 1. 稳定持久存储 `data/media_creation_time.sqlite3`

- 独立 SQLite 文件（WAL），表 `media_creation_time(key TEXT PRIMARY KEY, time_ns INTEGER NOT NULL, source TEXT NOT NULL, updated_at TEXT NOT NULL)`。
- 键：`film:<film_id>`（影片 id 及 repair 返回的别名/task_ids）与 `file:<canonical absolute path>`（含路径映射变体），解析器只按精确 id/路径匹配，不按 basename、不遍历目录。
- `source`：
  - `original`：权威原始创建时间（修复替换前捕获的 source btime，无 btime 时为 pre-repair mtime；或从既有 repair ledger 迁移的原时间）。同一键最早时间优先，后续连续修复不会把时间推进；`first_seen` 永不覆盖 `original`。
  - `first_seen`：首次入库/首次记录时间（`summary.added_at`、`summary.created_at`、`summary.finished_at`、`film_added.added_at` 中最早有效值），仅用于封顶明显晚于首次入库的当前文件时间。
- 清除修复列表（`ClearTerminalRecords` 只操作 `video-repair.sqlite3` 的 jobs/commits/events/batches）、清除任务列表（只删 `tasks`，不动 `library_films`/`film_added`）、自动删除备份、重启、重新扫描均不会删除该文件或表。

### 2. 修复替换前同步捕获（`videorepair`）

- `pipeline.go` 的 `captureOriginalCreationTime` 在写入 `prepared` 提交/任何替换之前执行：
  1. 优先沿用稳定存储中已有的 `original` 时间（连续修复/账本已清时不丢失）；
  2. 否则沿用 #367 的 `originalRepairBTimeNS`（repair ledger 继承 + source statx btime）；
  3. 稳定存储值使用 `originalBTimeNS`，无 btime 文件系统回退 pre-repair `src.Stat.MTimeNS`；
  4. 写入 `film:*`/`file:*` 稳定键后才允许继续备份/替换；写入失败则任务以 `CodeStoreUnavailable` 失败且原片未替换。
- 保留 #367 的 `commits.original_meta`（`btime_ns` 可选键、`FileMeta` 结构不变）写入，同时同步稳定存储；不写媒体文件、不依赖备份保留。

### 3. 解析优先级（`mediatime`）

每片解析顺序：

1. 稳定存储 `source=original`（按 id 或精确路径匹配，取最早）——修复过/已记录原始时间的影片永远使用原位置；
2. `video-repair.sqlite3` 中仍存在的修复原片时间（兼容 #367 旧账本/尚未迁移的记录）；
3. 候选本地文件当前 btime（Linux statx `STATX_BTIME`，测试可注入）；文件系统无 btime 时回退当前 mtime；
4. 文件缺失/不可读时回退 `media_index.db` 中精确路径的 `files.mtime_ns` → `media.mtime_ns`；
5. 首次入库封顶（仅当缺少 durable original）：
   - 当前文件是 birth time（真实/注入 btime）时，与 `durable first_seen` 和调用方传入的 `Query.FirstSeenNS` 比较；若当前 btime 比首次记录晚 **超过 1 小时**（`firstSeenCapTolerance`，用于过滤小范围时钟/时区偏差），使用首次记录保持原位；若首次记录晚于 btime（新批次文件）则不覆盖 btime。
   - 当前文件是 mtime/media_index 回退时，仅由迁移回填的 `durable first_seen` 封顶（同样 1 小时容差），避免旧逻辑中“mtime 晚于 added_at”的普通文件被误改。
   - 无任何当前文件时间但有 `durable first_seen` 时直接使用该首次记录（例如文件暂不可用）。
6. 仍无法解析时由调用方沿用原回退链：`summary.added_at` → `summary.created_at` → `tasks.created_at` → 排序尾；同时间保持 `id` 升序 tie-break。

`publish_date`、`updated_at` 及任务列表排序分支未改。分页、搜索、筛选、分组、合集都在同一全局序上排序后切片。

### 4. 已有数据迁移/回填（`tasks` 启动迁移 `durable_media_times_v1`）

`OpenTaskStore` 首次打开（或旧库升级）时执行一次：

- 先读取仍存在的 `video-repair.sqlite3` 修复提交，将该帐本中的原片时间以 `source=original` 复制到稳定存储（防止升级后再清列表丢失）；
- 再扫描 `library_films`（summary+payload）与 `film_added`：
  - 提取影片 id 与所有视频候选路径（`input_directory`、`progress.output.save_dir`+`file_name`、`file_organizer.organized_files/original_files`、`input_files`）；
  - 取 `summary.added_at`、`summary.created_at`、`summary.finished_at` 及匹配 `film_added.added_at` 的最早有效时间；
  - 以 `source=first_seen` 写入稳定存储（不覆盖任何已存在的 `original`）。
- 对现场已清空 repair 记录的 HMN-446 / JUR-769，只要 `library_films`/`film_added` 仍保留首次入库时间（2026-12-19 / 2026-12-07），迁移后即写入 `first_seen`，当前修复后 btime（2027-01-02）被首次时间封顶，影片回到原位置；无需改媒体文件、无需重跑修复、无需备份存在。
- 新批次文件（如 ssis-588 等）：当前 btime 早于首次入库记录，`min` 规则保留 btime，不受较晚 `added_at` 影响。
- 调用方（`tasks` overview 与 `httpsrv` 影片库）同时把每条记录的 `added_at`/`summary.created_at`/`_first_at` 最早值作为 `Query.FirstSeenNS` 传入，即使尚未回填稳定存储的旧记录也能按首次入库封顶。

### 5. 缓存与边界

- 路径/修复/稳定存储解析结果均为 30 秒 TTL 有界缓存（稳定存储读取 LIMIT 200000 行，内存表有界，路径缓存 8192 条上限）；`Invalidate` 同时清空稳定存储缓存；取消的请求不污染缓存。
- 解析器只对已知影片路径 stat，不遍历目录；只读打开稳定存储，不会在读取时创建它；本次修改不写任何媒体文件。
- 30 秒内刚完成修复/刚写入的稳定原时间可能仍走旧缓存，TTL 到期或重启后生效。

## 测试与验证

新增/调整测试：

- `go/internal/mediatime/durable_test.go`
  - 稳定 `original` 在 repair jobs/commits 清空、repair DB 删除、新 resolver（重启）后仍保持原位置；按 id、组 `task_ids`、纯路径均命中；
  - HMN-446 / JUR-769 形状：当前 btime=修复时间（2027-01-02），首次记录（2026-12-19 / 2026-12-07）封顶回到原位；无首次记录时不伪造；
  - 新批次首次记录晚于 btime 时不覆盖 btime；
  - 稳定 `first_seen` 回填无需调用方传值即可封顶修复 btime/mtime；无 btime 文件系统回退 mtime 时也被 durable first_seen 封顶；缺失文件用 durable first_seen；
  - 迁移复制既有 repair ledger 原时间后再清账本不丢；
  - `RecordOriginalTime` 最早值优先、不被后写入/后 first_seen 覆盖；小范围时钟偏差（10 分钟）不触发封顶；读取不创建稳定 DB。
- `go/internal/tasks/library_durable_time_test.go`
  - 清空 repair jobs/commits 后 HMN/JUR 形状在任务 overview 中保持原位（desc/asc、第 2 页、分组）；
  - durable original 优先于更晚的 summary/btime；
  - 新批次 btime、外部新文件、旧文件晚刮削、缺失文件回退的全局排序；
  - 启动迁移从 `library_films`/`film_added` 回填 HMN/JUR 首次时间；迁移复制现有 repair ledger 原时间后清账本仍生效。
- `go/internal/httpsrv/library_creation_time_test.go`
  - 影片库 overview 在清空 repair 记录后按 durable first_seen 保持 HMN/JUR 形状（分页/分组）；
  - 无稳定记录时按 `added_at`/`created_at` 首次时间封顶修复 btime；
  - 既有 `publish_date`/`updated_at`/mtime/media_index 测试不变并通过。
- `go/internal/videorepair/durable_creation_time_test.go`
  - 修复流程 `captureOriginalCreationTime` 在替换前写入稳定 original，连续修复保留最早值，`ClearTerminalRecords` 清列表后不丢，新 resolver（重启）仍解析到该值。

命令结果：

- `go test ./... -count=1`：全部包通过；首轮 `internal/memmon` 的计时敏感用例受机器负载抖动失败，单独重跑 `go test ./internal/memmon -count=1` 通过，改动相关包 `mediatime`/`tasks`/`httpsrv`/`videorepair` 均通过。
- `go vet ./...`：通过。
- `GOOS=linux GOARCH=amd64 go build ./...`：通过；`GOOS=linux GOARCH=amd64 go test -c` 编译 `internal/mediatime`、`internal/videorepair` 测试通过。
- `frontend/`：`npm run typecheck` 通过；`npm test` 317/317 通过；`npm run build` 通过（前端未改动，产物未入库）。

## 未验证 / 限制

- 本机为 Windows，无 Linux 运行时/Docker/WSL：Linux 专属 statx/btime 测试（`birth_linux_test.go` 等）仅完成 Linux 交叉编译，未在 Linux/fnOS 内核上实际运行；Windows 测试通过 `SetStatFunc` 注入 btime 与模拟无 btime 场景。
- 未直接读取生产 `tasks.db`/`media_index.db`/`video-repair.sqlite3` 逐项复核现场数据；HMN-446/JUR-769 的首次入库日期与 #367 报告/任务给出的 2026-12-19 / 2026-12-07 一致，迁移按 `library_films`/`film_added` 的最早有效字段自动取值，不硬编码影片 id 或日期。
- 若某已修复影片既无稳定存储原时间、repair 账本已清、且 `library_films`/`film_added` 也没有任何首次时间，则物理上无法恢复其原始创建时间，只能回退当前文件 btime/mtime。
- 30 秒解析缓存窗口内，刚修复/刚回填完成的时间可能短暂仍按旧缓存排序，TTL 到期或重启后生效。
- 未推送、未部署、未修改生产数据或原片。
