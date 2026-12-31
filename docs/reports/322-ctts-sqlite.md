# 322 · 视频兼容性缓存改存轻量 SQLite

## 0. 基线、范围与交付

- 仓库 `cruz0407/javsp-web-fnos`，`git fetch origin main` 后基线 `HEAD = origin/main = faed95f4`（含 319 的 ctts 检测/UI），独立 worktree `C:\Users\CRUZ\orca\workspaces\javsp-web-fnos\ctts-mark`，分支 `cruz0407/ctts-mark`。
- 背景：319 把直放兼容性缓存写成 `data/video-compatibility.json`；按用户反馈改为项目已有的轻量 SQLite 模式（`modernc.org/sqlite`，与 `still-decisions.sqlite3`、`image-search.sqlite3`、`fnos_sync_state.db` 同风格），不再生成或读取 JSON。
- 只改 Go `videocompat` 持久化层、相关测试与文档：检测逻辑、API 响应字段、前端 UI、权限、缓存失效语义（`size` + `mtime_ns`、`force`、revision 触发）均保持不变；未引入新依赖，未改扫描行为/风险判定，未改生产 NAS/容器/数据，未 push、未部署。
- 交付：本地 commit（见交付消息的 commit SHA）。

## 1. SQLite 文件与 schema

- 路径：`<dataDir>/video-compatibility.sqlite3`（`go/internal/videocompat/store.go`；`CachePath()` 返回该路径）。
- 打开时：目录 `0755`（项目现有约定），数据库文件预创建/收紧为 `0600`；连接串设置 `busy_timeout=5000`、`journal_mode=WAL`、`synchronous=NORMAL`，`SetMaxOpenConns(1)`；`PRAGMA user_version = 1`。

`meta` 表：

| 列 | 含义 |
| --- | --- |
| `key` TEXT PRIMARY KEY | `cache_version`、`schema_version`、`updated_at`、`revision` |
| `value` TEXT NOT NULL | 对应值 |

`entries` 表（主键为清理后的文件路径）：

| 列 | 类型 | 对应字段 |
| --- | --- | --- |
| `path` | TEXT PRIMARY KEY | `Entry.Path`（仅管理员 API 响应返回） |
| `film_ids` | TEXT (JSON 数组) | `Entry.FilmIDs`（保留 `null`/`[]` 形态与顺序） |
| `title` / `dvdid` | TEXT | 影片标签 |
| `size` / `mtime_ns` | INTEGER | 失效键（不一致即重新检测） |
| `checked_at` | TEXT | 检测时间（RFC3339） |
| `state` / `reason` | TEXT | `ok`/`unsupported`/`error`/`missing` 与说明 |
| `container` / `video_codec` | TEXT | 容器与编码 |
| `missing_ctts` / `has_b_frames` / `risk` | INTEGER (0/1) | 检测判定 |
| `detect_method` / `video_tracks` | TEXT / INTEGER | 检测方式与视频轨数 |

`Snapshot` 仍从内存快照读取（不阻塞、不读视频文件）；`GET /api/library/video-compatibility` 响应字段与 319 完全一致。

## 2. 写入、失败与并发语义

- `Service.runScan` 仍为单飞后台 goroutine；每 25 条做一次检查点，扫描结束后在**一个事务**内完成全部 `INSERT ... ON CONFLICT(path) DO UPDATE` upsert、删除不再属于媒体库的陈旧行、更新 `meta`，提交后才标记扫描成功并更新 `revision`/`updated_at`/`scanned`。
- 任一写入失败会回滚整个事务，旧数据库快照保持完整；同时本次扫描不标记成功（`scanned=false`、`revision/updated_at` 不前进、`scan.error` 为通用中文“保存兼容性缓存失败”），下一次请求会重新扫描重试。错误信息不含路径/标题/番号。
- `Service.Close` 取消并等待在飞扫描后关闭 SQLite 连接（幂等）；并发读取/刷新由 `Service.mu` 与存储层互斥保护。

## 3. 旧 JSON 迁移

- 启动时若检测到 `<dataDir>/video-compatibility.json` 且 SQLite `entries` 为空：
  1. 解析 JSON 并校验 `version == 1`；
  2. 逐条校验路径与 `state`（`ok`/`unsupported`/`error`/`missing`），规范化清理路径；至少一条有效才导入；
  3. 单事务写入全部条目与 `meta`（保留原 `updated_at`/`revision`）；
  4. 成功后把旧文件改名为 `video-compatibility.json.migrated`（改名失败则尝试删除），之后不再读取或生成 JSON；仅记录条目数量的脱敏日志。
- 若 JSON 版本/格式非法：忽略并保留原文件（不删除、不改名、不误标风险）。
- 若 SQLite 已有条目：不导入旧 JSON，避免覆盖新缓存。

## 4. 损坏/不可用降级

- 数据库无法打开或 schema 校验失败（如文件被写成非 SQLite 内容）：关闭连接，把损坏文件改名为 `video-compatibility.sqlite3.corrupt` 并清理 `-wal`/`-shm`，立即重建空 SQLite；不填充任何风险结论（`total=0, risky=0`），下一次扫描重新检测后持久化。
- 若目录不可写或重建仍失败：服务降级为仅内存缓存（不 panic、不崩溃），后续扫描仍可产出内存快照并尝试再次打开/保存；日志只输出通用信息，不含真实路径/标题/番号/凭据。

## 5. 测试

`go/internal/videocompat/store_test.go`（新增）与既有 `service_test.go`：

- 首次创建 SQLite schema（`meta`/`entries` 表、`user_version=1`、`journal_mode=wal`、文件无 group/other 权限位，Windows 跳过权限位断言）；数据目录不存在时自动创建；不生成 JSON 文件。
- 新 `Service` 实例从 SQLite 重载缓存（保留 `film_ids` 顺序、`size`/`mtime_ns`、`updated_at`、风险判定），增量扫描不重复 `analyze`。
- 扫描后持久化、删除陈旧条目（目标移除后 DB 行数减少且快照同步）；文件改写 + mtime 变化后重新检测并持久化新风险结论，重启可读。
- 旧 JSON 迁移：有效文件导入后改名/移除、DB 行数与 `meta` 正确、重启仍从 SQLite 读取且不重建 JSON；非法版本忽略且保留原文件；DB 已有数据时不覆盖。
- 损坏 SQLite：启动不误标风险、生成 `.corrupt` 备份、重建后可扫描并持久化、重启可读。
- 持久化失败：关闭存储后扫描不标记成功（`scan.error`、`scanned=false`、`revision/updated_at` 不变、允许重试），磁盘上旧快照保持完好；SQLite 触发器强制 upsert 失败时事务回滚，旧行与 `meta` 不变。
- `go/internal/wire/videocompat_test.go`：保留 319 的 401/权限/路径保护/`film_id` 过滤/重扫用例，并断言缓存文件为 SQLite（非 JSON）、旧 JSON 不存在、重扫后 `entries` 行数为 2 且风险结果不回退。

本 worktree 实测：

| 命令 | 结果 |
| --- | --- |
| `cd go && go test ./internal/videocompat -count=1` | 通过 |
| `cd go && go test ./internal/wire ./internal/httpsrv -count=1` | 通过 |
| `cd go && go vet ./...` | 无输出通过 |
| `git diff --check` | 无输出通过（仅 Windows autocrlf 提示） |

## 6. 限制与未验证项

- 未在真实飞牛 NAS / 生产容器数据上运行迁移；迁移与损坏恢复均在本机临时目录中用合成夹具验证。
- `entries` 表每次完整快照在单事务中逐条 upsert 并查询现有路径删除陈旧行；对当前媒体库规模足够，未做百万级条目的分页写入优化。
- SQLite 损坏判定依赖打开/建表/查询时的错误；若文件内部出现可读但字段语义被人工篡改的行，读取时会跳过非法 `state`/布尔值行，但不会对语义上“看起来合法”的篡改做校验和校验。
- 侧车 `-wal`/`-shm` 权限由 SQLite 依据数据库文件权限创建；仅在 Windows 测试环境验证了功能，未在 Linux/容器内单独断言侧车文件权限位。
- 未跑完整 `go test ./...`（耗时较长）；已运行全部受影响包 `videocompat`、`wire`、`httpsrv` 并全部通过。未 push、未部署、未改生产。
