# A2 tasks/storage/scheduler (item 189) — implementation report

Baseline updated: fast-forwarded to `cruz0407/189-go-dev` `4142154f` (includes A2 merge `553ba6d4` + contracts queued fix + direct sqlite/cron deps). Code changes live in `go/internal/tasks/`; `go/go.mod` was updated only via `go mod tidy` (indirect block) and `go/go.sum` generated, per coordinator instruction. `main.go`, other packages and `go/internal/contracts` were not edited by this worker.

## Delivered files

| File | Responsibility |
|---|---|
| `tasks.go` | Task map model/helpers, state constants (aliased to frozen `contracts` states), time/ISO helpers, path normalization, JSON encoding entry points |
| `pyjson.go` | Python-compatible JSON encoder: `ensure_ascii=False` string escaping (no HTML/U+2028/U+2029 escaping), compact/indent=2 layouts, `OrderedObject` insertion-order output, struct/map/slice encoding |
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

## go.mod / verification (latest dev)

Direct (coordinator already added in `4142154f`):
- `modernc.org/sqlite v1.34.5` (pure Go; WAL/foreign_keys/BEGIN IMMEDIATE/custom functions)
- `github.com/robfig/cron/v3 v3.0.1`

Indirect added by `go mod tidy` in this branch (`go/go.mod` + new `go/go.sum`): `modernc.org/libc v1.55.3`, `modernc.org/mathutil v1.6.0`, `modernc.org/memory v1.8.0`, `github.com/google/uuid v1.6.0`, `github.com/mattn/go-isatty v0.0.20`, `github.com/ncruces/go-strftime v0.1.9`, `github.com/dustin/go-humanize v1.0.1`, `github.com/remyoudompheng/bigfft`, `golang.org/x/sys v0.22.0`.

Verification run directly in repo `go/` (Go 1.22.12, Windows amd64):
- `go test -count=1 ./...` → all pass
- `GOOS=linux GOARCH=amd64 go build ./...` → passes
- `go vet ./...` → clean

## Contracts / deps notes

- **Status naming resolved**: contracts now exposes `TaskQueued = "queued"` and `TaskPending = "queued"` (Python parity). This package aliases those constants and no longer accepts the legacy `"pending"` value in recovery/metrics/delete/active SQL (SQL now uses only `'queued','running'`).
- No new shared types are required: `Manager` consumes the `Store` interface (implemented by `TaskStore`); `PrepareOptions`/`InspectorConfig`/`AutoScrapeDeps`/`ManagerConfig` expose hooks for integration.
- Caller-supplied sidecar env currently injected through `ManagerConfig.EnvBuilder` (browser scope vars, `JAVSP_COOKIECLOUD_FILE`, real `JAVSP_WEB_SOURCE_CHOICES`, skip sources/reasons). Defaults cover: `JAVSP_WEB_DATA_DIR`, `JAVSP_PROGRESS=1`, `JAVSP_WEB_SKIP_FILE`, `JAVSP_DIAGNOSTIC_LOG`, `JAVSP_BACKFILL`, `PYTHONPATH`, `JAVSP_WEB_DISABLED_BUILT_INS`, `JAVSP_WEB_CUSTOM_CRAWLERS_DIR`.
- Non-scrape task types (`copy`, `preview`, `scan`, `gap`, `artwork_repair`) are dispatched through `ManagerConfig.Handlers` / `Manager.RegisterHandler`; post-success hooks (collection judge, fnos notification, media-server sync, local preview queue) are exposed via `OnFinish`/handlers.
- Scheduler tick implementations for CookieCloud/updater/channel-health are wired via `Scheduler.AddDefaultJobs` callbacks (A4 owns their module logic); FnosScheduler exposes `RunNow` callback (A3 owns run/state).

## Parity test coverage (high-risk items touching this package)

- **#12 task ETag/304 + pagination/grouping SQL semantics**: `store_test.go` covers global filters before pagination, queue order, metrics, overview representative grouping (`task_ids`, representative status), actress/series/library/year grouping keys and walls, selection + delete_selected batch/revalidation. ETag hashing/304 response is A1's handler.
- **#13 incremental state machine**: `media_incremental_test.go` covers `new/copy/complete/repair/preview/review/deferred`, exact Chinese reasons/availability, trusted-source repair, file replacement fingerprint, move fingerprint hint + identity conflict, mixed-folder NFO/artwork rules, missing NFO after index, UTF-16/DTD NFO, copy-plot decisions (fetch on/off/empty/manual/readonly/repair/preview), multipart grouping/ambiguity.
- **#14 review_guard whole-batch veto**: `GuardGroups` + `PrepareTasks` tests verify exact veto text, no child tasks/media-index learning before veto, new file passes, deferred-only label, >8 groups suffix.
- **#17 data/ layout & filenames**: `jsonstore_cron_test.go` asserts 30+ frozen filenames, layout dirs, pretty JSON `ensure_ascii=False`, `.tmp`+fsync+flock, lock blocking, concurrent writer integrity, auto-scrape schedule JSON shape/claim/skip/record/empty normalization. `pyjson_test.go` verifies Python-compatible JSON bytes (raw UTF-8/U+2028, control escapes, `<>&`, OrderedObject order, indent=2).
- **#3/#10** belong to A3 (fnos state) / A4 (anti-crawl), not this package; not applicable here.

## Integration gap disposition (asked by coordinator)

| Gap | Status / owner | Notes |
|---|---|---|
| YAML `data/task-config/<id>.yml` serialization | **Coordinator approval needed; then A2** (or coordinator/A1 config layer) | Needs a YAML encoder preserving key order/unicode (`gopkg.in/yaml.v3` is a new direct dependency; `go.mod` is shared so A2 did not add it unilaterally). Also requires preset/base deep-merge (`_build_task_config`); once dep/merge layer is provided, A2 can wire `config_path` + file write into `PrepareTasks`/`CreateTask`. Currently prepared tasks carry inputs/fields but no `config_path`. |
| JSON insertion order + `ensure_ascii=False` encoder for A1 ETag parity | **A2 part done; A1 must use ordered inputs** | Added `pyjson.go`: `DumpJSON`/`DumpJSONPretty`/`DumpBytes` + `OrderedObject` produce Python-compatible string escaping (raw UTF-8/U+2028/U+2029, no HTML escaping, `\u00xx` control escapes, compact and indent=2) and are used by DataStore/DB persistence. Go maps still cannot recover Python dict insertion order (map output is sorted-key canonical); A1 should build ETag-sensitive responses from typed structs in Python field order or `tasks.OrderedObject`. Float textual formatting remains a small edge (Python `repr` vs Go shortest `f/e`) if responses contain non-integer floats. |
| gb18030/cp932 log decoding (`_decode_output`) | **Needs coordinator-approved dependency; then A2** | Requires `golang.org/x/text` direct dependency (`simplifiedchinese.GB18030` + `japanese` CP932/ShiftJIS). `go.mod` is shared, so A2 left current UTF-8→U+FFFD behavior; after approval the fallback chain UTF-8→gb18030→cp932→UTF-8 replace is a small change in `logs.go`. |
| Full Unicode `casefold` | **Needs coordinator-approved dependency; then A2** | Current SQLite `casefold`/`normalizePath` use Go `strings.ToLower` (ASCII/Chinese parity tests pass; `ß→ss`, `İ` etc. differ from Python `str.casefold()`). Same `golang.org/x/text` dependency (`cases.Fold()`) fixes both SQLite custom function and Go helpers. |
| Sidecar env hooks (browser scope, CookieCloud file, source choices/skip details) | **A4 + coordinator wiring** | `ManagerConfig.EnvBuilder` hook exists; defaults cover frozen core env. A4 supplies real values. |
| Non-scrape handlers (`copy`/`preview`/`scan`/`gap`/`artwork_repair`) + post-success hooks (subtitles, collection, media servers, local preview) | **A1/A4/coordinator wiring** | `ManagerConfig.Handlers` / `OnFinish` hooks exist; actual implementations are outside A2 package. |
| CookieCloud/updater/channel-health tick implementations | **A4** | A2 provides mirrored cycles/constants + `Scheduler.AddDefaultJobs` callbacks; A4 supplies tick functions. |
| Fnos sync run/state/recovery | **A3** | A2 provides `FnosScheduler.Tick` deadline parity and `RunNow` hook; A3 owns state/recovery/batch execution. |
| WebP real decode for image validation / still dedupe | **A3** | A2 validates jpg/png/gif via stdlib and checks WebP RIFF header only; A3 imaging owns real WebP decode. `stillCount` counts valid gallery images without perceptual `StillDuplicates` dedupe. |
| Filesystem artwork counts in list summary (`cover_count`/`fanart_count`, live artwork) | **A1 read-path layer** | `SummaryForStorage` matches stored event/override semantics; A1 owns per-request stat/artwork availability parity. |

## Known deviations / limitations (honest)

- `DataStore` leaves sibling `<file>.lock` files (required for cross-process flock while atomic rename replaces inodes); old Python ignores them.
- `Scheduler` tick cycles are mirrored constants/loops with callbacks; actual CookieCloud fetch / updater check / channel probe logic lives in A4.
- `PrepareTasks` does not serialize `data/task-config/<id>.yml` (see gap table).
- `_decode_output` UTF-8 replace only and `casefold` simple lower until `golang.org/x/text` is approved (see gap table).
- NFO parser supports UTF-16 BOM/UTF-8-sig and rejects DTD/ENTITY.