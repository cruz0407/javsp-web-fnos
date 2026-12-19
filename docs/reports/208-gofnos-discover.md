# 208 — 半 Go(Go) 飞牛同步补 204：增量发现未登记新 NFO

基线：`origin/main` = `842ab1b3`（含 204 PY 修复 `bcc86f37` / `134c1923`）。
分支：`cruz0407/208-gofnos-discover`。
改动范围：仅 `go/internal/fnos/`（`state.go`、`runner.go`、新增 `discover_test.go`）与本报告。
**未改 Python、未改飞牛影视库结构、未改 NFO 解析、未改 full/batch 候选语义。**

## 0. 结论

1. **根因**：204 只修了 Python `javsp_web/fnos_bridge`；半 Go 的 `go/internal/fnos/runner.go`
   `candidatesForRun` 增量分支只读 `entries` + `pending`，磁盘上已有 NFO 但 state 没记录的
   条目永远进不了候选 → 8092 半 Go 增量同步报「没有需要同步的变更」，飞牛行保持原始
   `type=Video` / `fetch_status=3`。
2. **修复**：把 204 语义逐条移植到 Go：增量（`scope == incremental`，含定时）每轮用与全库
   相同的 `CollectNFOFiles` 做一次轻量发现，挑出「不在 entries 也不在 pending」的 NFO，
   每轮上限 50 条 + `meta.discover_cursor` 持久化游标轮转；命中条目以 `reason=discovered`
   进入本轮候选，走同一个 `HandleNFO` 流程（`UpdateItem` 写 `type=Movie`/`fetch_status=1`/
   `status=Released`/title/overview/nfo_path、演员/标签、版本化 `poster-*.webp`/`fanart-*.webp`、
   `MarkSuccess` 入账），skip → `MarkSkipped`、失败 → `MarkFailure`（进 pending 重试），
   均不标 succeeded；`dry_run` 不写 state/游标/DB；full/batch 分支完全未动。
3. **验证**：`go test ./internal/fnos/` **103 PASS / 0 FAIL**（新增 8 个）；`go vet ./...` 干净；
   `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build` 成功（本机无 gcc，CGO=1 由 CI 跑）。
   本机 `go test ./...` 其余包中 `internal/artwork` 两个预览队列用例失败，已在 stash 掉本分支
   改动后复现 → 与本改动无关的既有环境问题（见 §5）。

## 1. 改动点

### `go/internal/fnos/state.go`
- `const DiscoveryCursorMeta = "discover_cursor"`：与 Python `state.DISCOVERY_CURSOR_META`
  同名同值，两边共用同一个 state 文件时游标互通。
- `(*State).DiscoveryCursor() string`：镜像 `state.discovery_cursor()`；state 文件不存在时
  直接返回 `""` 且**不创建文件**（状态轮询安全）。
- `(*State).SetDiscoveryCursor(value string) error`：镜像 `state.set_discovery_cursor()`
  （`INSERT OR REPLACE INTO meta VALUES('discover_cursor',?)`）。

### `go/internal/fnos/runner.go`
- `var DiscoveryLimit = 50`（镜像 `runner.DISCOVERY_LIMIT`；测试可覆盖，与 Python
  `patch.object(..., "DISCOVERY_LIMIT", 2)` 同法）。
- `rotateDiscovery(keys, cursor, limit) (selected, nextCursor)`：镜像 `_rotate_discovery`
  （按 key 排序；`bisect_right` 语义 = 第一个严格大于游标的 key；尾部不足时回绕一次补齐；
  整批覆盖完返回空游标）。
- `discoverNew(settings, extensions, knownKeys, pendingKeys, mutate, state) (rows, remaining)`：
  镜像 `_discover_new`（`CollectNFOFiles` 一次名录 → 按 `PathKey` 过滤 entries/pending →
  无新条目且残留游标时清空 → 游标分批 → 产出 `Candidate{Reason:"discovered", Discovered:true}`；
  `mutate=false` 不写游标）。
- `candidatesForRun` 增量分支（仅 `scope == incremental`，full/batch 早返回不受影响）：
  pending → changed 之后调用 `discoverNew`，`setdefault` 语义合并去重；命中时记日志
  「发现 N 条未登记的新 NFO（不在增量记录/待处理队列），本次处理 M 条[，其余 K 条留待后续轮次]」
  （INFO，文案与 Python 逐字一致）。
- `Candidate.Discovered bool` 新字段。
- `Summary.Discovered int \`json:"discovered"\``（位置在 `failed` 之后、`plot_backfill_total`
  之前，与 Python summary dict 键顺序一致；`/api/fnos-bridge/status` 的 `last_run` 自动带出）。
- `RunOnce`：
  - `summary.Discovered` = 进入本轮候选的 discovered 条目数（在 repairs 之前统计，同 Python）。
  - 增量 overview 补简介检测传入排除 discovered 的候选（discovered 走完整 `HandleNFO`，不再二次解析 NFO）。
  - 完成/跳过/失败三种结果的 detail 均追加「；新发现的未登记 NFO」，日志与 `results[]` 同现有格式。

### 测试 `go/internal/fnos/discover_test.go`（8 个）
| 测试 | 覆盖 |
|---|---|
| `TestStateDiscoveryCursorRoundTrip` | 缺 state 文件读到 `""` 且不建文件；写入/读回/清空；meta 键确为 `discover_cursor` |
| `TestRotateDiscoveryMirrorsPython` | 7 组游标表：`limit<=0`、装载得下、首页、游标之后、回绕一次、游标越界重置、乱序输入 |
| `TestIncrementalDiscoversUnregisteredNFOAndCorrectsRawVideoRow` | FPRE-131 形状：forget state 行 + 飞牛行重置为原始 Video → 增量 `discovered/found/updated=1/1/1`，`type=Movie`/`fetch_status=1`/`status=Released`/title/overview/nfo_path 纠正，竖版 `poster-guid-FPRE-131-v1.webp`（60×90）+ `fanart-*.webp` 各 1 个，entries=succeeded + video_path，日志「发现 1 条未登记的新 NFO（不在增量记录/待处理队列），本次处理 1 条」，结果含「新发现的未登记 NFO」；下一轮 `discovered/found/updated=0/0/0` 且 item 行逐列字节不变、entries 仍 1 条 |
| `TestIncrementalDiscoveryIsBoundedAndRotatesWithCursor` | `DiscoveryLimit=2` + 3 条新 NFO：首轮 2 条且留游标、次轮 1 条且清游标、第三轮 0 条；两轮合计恰好 N1/N2/N3；entries={A,N1,N2,N3}；guid-N3 标题正确 |
| `TestScrapeBatchDoesNotProcessUnregisteredNFO` | batch(mode=scrape-batch) 不发现未登记 NFO（discovered/found=0、B 标题不变、known=1）；随后 full 全库纳入 2 条 |
| `TestDiscoveredNFOWithoutFnosItemIsSkippedAndNotMarkedSucceeded` | 无飞牛条目：`discovered/found/updated/skipped/failed=1/1/0/1/0`，entries 行 `skipped`（非 succeeded），日志 `[跳过] GHOST`，detail 含「飞牛影视里还没有这个条目」+「新发现的未登记 NFO」；下一轮不重复发现 |
| `TestDiscoveredBrokenNFOMarksFailureAndRetriesFromPending` | 损坏 NFO：`discovered/found/updated/failed=1/1/0/1`，entries=`failed`、pending=1、stats.retry=1；修好后由 pending 重试成功（`0/1/1/0`）、标题更新、pending=0 |
| `TestDryRunDiscoversUnregisteredNFOWithoutStateOrDBWrites` | dry-run：`discovered/found/updated=1/1/1`，state 文件（db+wal+shm）指纹不变、游标仍 `""`、item 行不变、entries 仍 1 条 |

## 2. Python ↔ Go 逐项对照（204 语义）

| # | 语义 | Python（`javsp_web/fnos_bridge/`） | Go（`go/internal/fnos/`） | 一致 |
|---|---|---|---|---|
| 1 | NFO 收集/匹配 | `runner.collect_nfo_files(media_dirs, extensions)` | `CollectNFOFiles(mediaDirs, extensions)`（已存在，同一套精确同名/movie.nfo 回退/混合目录规则） | ✅ |
| 2 | 条目 key | `sync_state.key(path)`（`normcase(abspath)`） | `PathKey(path)` | ✅ |
| 3 | 单轮上限 | `runner.DISCOVERY_LIMIT = 50` | `var DiscoveryLimit = 50`（测试可覆盖） | ✅ |
| 4 | 轮转算法 | `_rotate_discovery(keys, cursor, limit)`：`sorted` + `bisect_right` + 回绕补齐 + 返回 `selected[-1]`，`len<=limit` 返回空游标 | `rotateDiscovery`：`sort.Strings` + `sort.Search(ordered[i] > cursor)` + 回绕补齐 + 返回末尾，`len<=limit` 返回空游标 | ✅ |
| 5 | 新条目过滤 | 不在 `known_keys`（`scan_entries` 全部 entries，含 skipped/failed）也不在 `pending_keys` | `knownKeys`（`ScanEntries`）与 `pendingKeys`（`PendingEntries`） | ✅ |
| 6 | 发现函数 | `_discover_new(settings, extensions, known_keys, pending_keys, mutate)` | `discoverNew(settings, extensions, knownKeys, pendingKeys, mutate, state)` | ✅ |
| 7 | 游标 meta 键 | `state.DISCOVERY_CURSOR_META = "discover_cursor"` | `DiscoveryCursorMeta = "discover_cursor"` | ✅ |
| 8 | 游标读写 | `discovery_cursor()`（缺文件返回 `""` 不建文件）/ `set_discovery_cursor()` | `DiscoveryCursor()`（`StateExists` 判定）/ `SetDiscoveryCursor()` | ✅ |
| 9 | 空 backlog 清游标 | `if mutate and cursor: set_discovery_cursor("")` | 同 | ✅ |
| 10 | 游标只在变化时写 | `if mutate and next_cursor != cursor` | 同 | ✅ |
| 11 | dry-run 不写游标 | `mutate = not dry_run` | `mutate = !opts.DryRun` | ✅ |
| 12 | 候选形态 | `{"key", "nfo_path", "video_path": "", "reason": "discovered", "discovered": True}` | `Candidate{Key, NFOPath, VideoPath:"", Reason:"discovered", Discovered:true}` | ✅ |
| 13 | 与 pending/changed 合并 | `candidates.setdefault(row["key"], row)` | `if _, exists := candidatesByKey[key]; exists { continue }` | ✅ |
| 14 | 生效范围 | 仅增量分支（full / batch 早返回，不发现） | 同（`scope == "incremental"`） | ✅ |
| 15 | 发现日志 | `发现 %d 条未登记的新 NFO（不在增量记录/待处理队列），本次处理 %d 条%s`，`%s`= `，其余 %d 条留待后续轮次` / `""`，级别 INFO | 逐字同（`logLines(..., "")` → `[INFO]`） | ✅ |
| 16 | summary 字段 | `summary["discovered"]`（`failed` 之后、`plot_backfill_total` 之前） | `Summary.Discovered` `json:"discovered"`（同位置） | ✅ |
| 17 | overview 补简介 | `_overview_missing_targets(..., [row for row in candidates if not row.get("discovered")])` | 传入过滤掉 `Discovered` 的候选切片 | ✅ |
| 18 | 结果 detail 后缀 | 完成/跳过/失败均追加 `；新发现的未登记 NFO` | 同（三分支） | ✅ |
| 19 | 成功入账 | `handle_nfo` → `mark_success`（含清 pending、artwork stamp） | `HandleNFO` → `MarkSuccessMany` / `MarkSuccess` | ✅ |
| 20 | 跳过不标成功 | `mark_skipped`（status=skipped） | `MarkSkipped` | ✅ |
| 21 | 失败进重试 | `mark_failure`（status=failed + pending attempts+1） | `MarkFailure` | ✅ |
| 22 | 不重复处理已有条目 | 已登记（含 skipped/failed）key 进 `known_keys` 排除；失败条目经 pending 重试 | 同 | ✅ |

**唯一命名差异**：Go 无 Python 的模块级 `_rotate_discovery` / `_discover_new` 私有前缀，
函数名为 `rotateDiscovery` / `discoverNew`；日志文案、summary 键名、游标键名、上限数值完全一致。

## 3. 与 full / batch 的差异（保持 204 约定）

| 维度 | incremental（本改动） | full | batch |
|---|---|---|---|
| NFO 来源 | entries 签名变化 + pending + **未登记发现**（`CollectNFOFiles` 同匹配） | `CollectNFOFiles` 全量 | 仅本批路径 / pending |
| 未登记 NFO | 每轮 ≤50 条，游标轮转 | 一次全量 | **不发现** |
| 游标 | `meta.discover_cursor`（dry-run 不写） | 不用 | 不用 |
| 结果 | `summary.discovered` + 常规 `results[]`/日志 | 同现有 | 同现有 |

## 4. 验证

```sh
cd go
go vet ./...                                   # 干净（无输出）
go test -count=1 ./internal/fnos/              # ok  javsp-go/internal/fnos（103 个测试全过）
go test -count=1 -run 'TestStateDiscoveryCursor|TestRotateDiscovery|TestIncrementalDisco|TestScrapeBatchDoesNot|TestDiscoveredNFO|TestDiscoveredBroken|TestDryRunDiscovers' ./internal/fnos/
                                               # ok（8 个新测试全过）
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -buildvcs=false -o /tmp/javsp-go-linux-amd64 .
                                               # 成功（35.9MB）
```

## 5. 未做 / 环境说明

- **本机无 gcc**：`CGO_ENABLED=1 go test ./...`（CI 用）与 `-race` 未在本机跑；本改动不涉 cgo，
  新增代码为纯 Go + 既有 `modernc.org/sqlite`，由 CI（`docker-fnos.yml`，`CGO_ENABLED=1`
  `go vet` / `go test ./...` / `GOOS=linux build`）覆盖。
- **既有失败（与本改动无关）**：本机 `go test ./...` 中 `internal/artwork` 的
  `TestAcquirePreviewFilmReleasedOnFailure`、`TestPreviewGenerateQueueAndServe` 超时失败，
  `internal/sidecar` `TestTaskRunnerStreamsProgressAndExitCode` 偶发失败（重跑通过）。
  用 `git stash -u` 暂存本分支全部改动后 `TestAcquirePreviewFilmReleasedOnFailure` 同样失败
  → 属分支基线在这台机器上的既有环境问题。其余 20 个包全绿。
- **NAS 复验**：由协调者按 204 的 8092 隔离容器测法执行（删 FPRE-131 state 行 → 增量同步
  应出现「发现 1 条未登记的新 NFO（不在增量记录/待处理队列），本次处理 1 条」+「[完成] FPRE-131
  → 已更新（…；新发现的未登记 NFO）」，item 纠正为 Movie/fetch_status=1/竖版 poster，重复增量幂等）。
- `docs/飞牛同步.md` 已在 204 更新为「增量发现未登记新 NFO」的行为描述，本改动让半 Go 与之
  一致，无需再改文档。