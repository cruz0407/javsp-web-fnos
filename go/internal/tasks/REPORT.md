# A2 tasks/storage/scheduler (item 189) — implementation report

Baseline: `cruz0407/189-go-dev` (`d42e8bbb`). All code lives in `go/internal/tasks/`; `contracts`, `main.go`, `go.mod` and other packages were not modified.

## Delivered files

| File | Responsibility |
|---|---|
| `tasks.go` | Task map model/helpers, state constants, time/ISO helpers, path normalization, JSON encoding (`ensure_ascii=False`, compact / pretty) |
| `logs.go` | `DecodeOutput` UTF-8 replace, `FoldLine` `\r` folding, `CleanLogLines` parity (tqdm/progress replace/adjacent dedupe), 5000 ring, 1500 display cap, `JAVSP_PROGRESS` via `contracts.ParseIPCLine`, `ProcessFailureReason` |
| `queue.go` | Fixed worker pool (`JAVSP_WEB_TASK_WORKERS` clamp 1..32), lazy start, per-batch `task_concurrency`, `os/exec` subprocess (`python -m javsp -c cfg`, cwd=vendor), stdout+stderr merged, 0.5s persist throttle, cancel SIGTERM→grace Kill, state machine, restart recovery with `(tasks.db path, task id)` dedupe |
| `store.go` | `tasks.db` 6-table converged schema (task_store/tasks/task_logs/library_films/film_added/film_collection), WAL/foreign_keys/BEGIN IMMEDIATE, `casefold` custom function, `json_extract`/partial indexes, migration markers, `tasks.json` backup+fail-closed import, sources/film_added migrations, selection/page/overview_groups/delete_selected SQL parity, catalog, metrics TTL |
| `media_index.go` | `media_index.db` 3-table schema + `media_candidates` index, scan cache, media lookup/candidates/records_for, files validations 200k cap, fingerprint parity (sha256 size+3 blocks + before/after stat check), legacy evidence, remember_task |
| `jsonstore.go` | Frozen `data/` 30+ file layout constants, single-writer atomic JSON/text (mutex + flock/lockfile + `.tmp` + fsync + rename + dir fsync), auto-scrape schedule normalize/claim/skip/record/empty/delete |
| `lock_unix.go` / `lock_windows.go` | `flock` (Unix) / `LockFileEx` (Windows) + dir fsync |
| `process_unix.go` / `process_windows.go` | SIGTERM vs Kill terminate, liveness check |
| `fs_unix.go` / `fs_windows.go` | writable-dir and ctime_ns helpers |
| `progress.go` | `_progress_from_logs`/`_task_progress`/`summary_for_storage` parity projections |
| `incremental.go` | Identity/movie_file_key/internal path/part number, NFO parser (UTF-16/DTD reject/cache), full `Inspector.classify`/`classify_group` state machine (`new/copy/complete/repair/preview/review/deferred` + Chinese reasons), discovery indexing, review_guard whole-batch veto, copy-plot decision + smart plan fields, video discovery/grouping/min-size helpers |
| `prepare.go` | `PrepareTasks` batch planning: discovery, multipart grouping, min-size filter, review_guard before children, incremental + copy decisions, child task maps (scrape/copy/preview/artwork_repair), plan_only |
| `cron.go` | robfig/cron/v3 5-field validation + exact Chinese error messages, next/match helpers, auto-scrape scheduler with atomic minute claim, mirrored tick cycle constants, generic `Scheduler`, `FnosScheduler` deadline tick |
| `errors.go` | `NoScrapeTasksError` / `AllScrapedError` + `IsNoScrapeTasks` |

## Required go.mod additions (coordinator)

Direct:
- `modernc.org/sqlite v1.34.5` (pure Go; WAL/foreign_keys/BEGIN IMMEDIATE/custom functions)
- `github.com/robfig/cron/v3 v3.0.1`

Indirect (produced by `go mod tidy` in a temp module copy): `modernc.org/libc v1.55.3`, `modernc.org/mathutil v1.6.0`, `modernc.org/memory v1.8.0`, `github.com/google/uuid v1.6.0`, `github.com/mattn/go-isatty v0.0.20`, `github.com/ncruces/go-strftime v0.1.9`, `github.com/dustin/go-humanize v1.0.1`, `github.com/remyoudompheng/bigfft`, `golang.org/x/sys v0.22.0`.

Because repo `go/go.mod` was intentionally untouched, verification ran in a temporary copy with those two requirements added:
- `go test -count=1 ./...` → all tests pass (Windows amd64, Go 1.22.12)
- `GOOS=linux GOARCH=amd64 go build ./...` → passes
- `go vet ./...` → clean

## Contracts / deps notes (no edits made to contracts)

- **Status naming mismatch**: frozen `contracts.TaskPending = "pending"`, while Python tasks and `tasks.db` use `"queued"`. This package keeps `"queued"` for DB/parity writes and accepts `"pending"` during recovery/metrics. Coordinator should either add `TaskQueued = "queued"` to contracts or document the mapping.
- No new shared types are required: `Manager` consumes the `Store` interface (implemented by `TaskStore`); `PrepareOptions`/`InspectorConfig`/`AutoScrapeDeps`/`ManagerConfig` expose hooks for integration.
- Caller-supplied sidecar env currently injected through `ManagerConfig.EnvBuilder` (browser scope vars, `JAVSP_COOKIECLOUD_FILE`, real `JAVSP_WEB_SOURCE_CHOICES`, skip sources/reasons). Defaults cover: `JAVSP_WEB_DATA_DIR`, `JAVSP_ON...` (see `buildEnv`), `JAVSP_PROGRESS=1`, `JAVSP_WEB_SKIP_FILE`, `JAVSP_DIAGNOSTIC_LOG`, `JAVSP_BACKFILL`, `PYTHONPATH`, `JAVSP_WEB_DISABLED_BUILT_INS`.
- Non-scrape task types (`copy`, `preview`, `scan`, `gap`, `artwork_repair`) are dispatched through `ManagerConfig.Handlers` / `Manager.RegisterHandler`; post-success hooks (collection judge, fnos notification, media-server sync, local preview queue) are exposed via `OnFinish`/handlers.
- Scheduler tick implementations for CookieCloud/updater/channel-health are wired via `Scheduler.AddDefaultJobs` callbacks (A4 owns their module logic); FnosScheduler exposes `RunNow` callback (A3 owns run/state).

## Parity test coverage (high-risk items touching this package)

- **#12 task ETag/304 + pagination/grouping SQL semantics**: `store_test.go` covers global filters before pagination, queue order, metrics, overview representative grouping (`task_ids`, representative status), actress/series/library/year grouping keys and walls, selection + delete_selected batch/revalidation. ETag hashing/304 response is A1's handler.
- **#13 incremental state machine**: `media_incremental_test.go` covers `new/copy/complete/repair/preview/review/deferred`, exact Chinese reasons/availability, trusted-source repair, file replacement fingerprint, move fingerprint hint + identity conflict, mixed-folder NFO/artwork rules, missing NFO after index, UTF-16/DTD NFO, copy-plot decisions (fetch on/off/empty/manual/readonly/repair/preview), multipart grouping/ambiguity.
- **#14 review_guard whole-batch veto**: `GuardGroups` + `PrepareTasks` tests verify exact veto text, no child tasks/media-index learning before veto, new file passes, deferred-only label, >8 groups suffix.
- **#17 data/ layout & filenames**: `jsonstore_cron_test.go` asserts 30+ frozen filenames, layout dirs, pretty JSON `ensure_ascii=False`, `.tmp`+fsync+flock, lock blocking, concurrent writer integrity, auto-scrape schedule JSON shape/claim/skip/record/empty normalization.
- **#3/#10** belong to A3 (fnos state) / A4 (anti-crawl), not this package; not applicable here.

## Known deviations / limitations (honest)

- `_decode_output` Python tries `utf-8`, `gb18030`, `cp932`; Go scaffold implements UTF-8 with U+FFFD replacement only (per plan §7.2 wording). Add `golang.org/x/text` if GBK/CP932 log bytes are required.
- `casefold` uses `strings.ToLower` (no full Unicode case folding like `ß→ss`); ASCII/Chinese test cases match Python.
- `PrepareTasks` does not serialize `data/task-config/<id>.yml` (no YAML dependency in this package); child task maps carry inputs/fields but integration must attach/write config path via the coordinator's YAML/config_merge layer.
- Task subtitles sync after complete/repair, collection auto-judge, media-server sync and local preview queueing are hooks, not reimplemented here.
- `SummaryForStorage` does not rescan the filesystem for artwork counts (read-path layer owns `cover_count`/`fanart_count` filesystem semantics); stored summary/grouping matches tests built from log/override events.
- `stillCount` counts valid gallery images without perceptual `StillDuplicates` dedupe.
- Image validation uses stdlib jpeg/png/gif decode; WebP is checked by RIFF/WEBP header only (A3 imaging owns real WebP decode). NFO parser supports UTF-16 BOM/UTF-8-sig and rejects DTD/ENTITY.
- Go `encoding/json` sorts map keys and escapes U+2028/U+2029; Python preserves insertion order. Parsed JSON semantics and SQL `json_extract` behavior match, byte-for-byte JSON strings may not.
- `DataStore` leaves sibling `<file>.lock` files (required for cross-process flock while atomic rename replaces inodes); old Python ignores them.
- `Scheduler` tick cycles are mirrored constants/loops with callbacks; actual CookieCloud fetch / updater check / channel probe logic lives in A4.