# A2 tasks/storage/scheduler (item 189) — implementation report

> Historical record: [295](../../../docs/reports/295-inapp-update.md) retired the application update scheduler and removed its data layout entries.

Baseline updated: fast-forwarded to `cruz0407/189-go-dev` `e78d1090` (includes A1 httpsrv `6f5b4fdb`, A2 recheck `319867e0`, A3 fnos/imaging `8c535009`, and go.mod direct deps `e78d1090`). All code changes live in `go/internal/tasks/`; `go/go.mod` was not edited by hand (dev already shipped `gopkg.in/yaml.v3 v3.0.1`, `golang.org/x/text v0.21.0`, `golang.org/x/image v0.15.0`, `modernc.org/sqlite v1.34.5`), `go mod tidy` refreshed `go/go.sum` indirect entries. `main.go`, `contracts` and other workstream packages were not modified.

## Delivered files

| File | Responsibility |
|---|---|
| `tasks.go` | Task map model/helpers, state constants (aliased to frozen `contracts` states), time/ISO helpers, path normalization (`Casefold`), JSON encoding entry points |
| `pyjson.go` | Python-compatible JSON encoder: `ensure_ascii=False` string escaping (no HTML/U+2028/U+2029 escaping), compact/indent=2 layouts, `OrderedObject` insertion-order output, struct/map/slice encoding |
| `unicode.go` | `Casefold` full Unicode case folding via `golang.org/x/text/cases` (`ß→ss`, `İ→i̇`, fullwidth) |
| `taskconfig.go` | YAML task-config/ preset layer: `ParseYAMLConfig` (YAML 1.1 yes/no/on/off booleans like PyYAML), `DumpYAML`, `MergeConfig` deep-merge, `MigrateTranslationEngines`, `LoadBaseConfig` (vendor+local), preset/config seeding, `LoadPresetConfigData(+WithOptions)` with validation hook, `EffectiveCrawlerSelection` (retired migration/site dedupe/disabled/choices), `BuildTaskConfig(FromSnapshot)`, `CreateTask`, `DiscardPrepared`, `CleanTaskConfigs` |
| `logs.go` | `DecodeOutput` strict UTF-8 → strict GB18030 (`x/text`) → strict CP932 (Windows-31J incl. 0x80/A0/FD-FF single-byte PUA) → per-byte U+FFFD replace; `FoldLine` `\r` folding; `CleanLogLines` parity; 5000 ring; 1500 display cap; `JAVSP_PROGRESS` via `contracts.ParseIPCLine`; `ProcessFailureReason` |
| `queue.go` | Fixed worker pool (`JAVSP_WEB_TASK_WORKERS` clamp 1..32), lazy start, per-batch `task_concurrency`, `os/exec` subprocess (`python -m javsp -c cfg`, cwd=vendor), stdout+stderr merged, 0.5s persist throttle, cancel SIGTERM→grace Kill, state machine, restart recovery with `(tasks.db path, task id)` dedupe |
| `store.go` | `tasks.db` 6-table converged schema, WAL/foreign_keys/BEGIN IMMEDIATE, full Unicode `casefold` custom function, `json_extract`/partial indexes, migration markers, `tasks.json` backup+fail-closed import, sources/film_added migrations, selection/page/overview_groups/delete_selected SQL parity, catalog, metrics TTL |
| `media_index.go` | `media_index.db` 3-table schema + `media_candidates` index, scan cache, media lookup/candidates/records_for, files validations 200k cap, fingerprint parity, legacy evidence, remember_task |
| `jsonstore.go` | Frozen `data/` 30+ file layout constants, single-writer atomic JSON/text (mutex + flock/lockfile + `.tmp` + fsync + rename + dir fsync), auto-scrape schedule normalize/claim/skip/record/empty/delete |
| `lock_unix.go` / `lock_windows.go` | `flock` (Unix) / `LockFileEx` (Windows) + dir fsync |
| `process_unix.go` / `process_windows.go` | SIGTERM vs Kill terminate, liveness check |
| `fs_unix.go` / `fs_windows.go` | writable-dir and ctime_ns helpers |
| `progress.go` | `_progress_from_logs`/`_task_progress`/`summary_for_storage` parity projections |
| `incremental.go` | Identity/movie_file_key/internal path/part number (full casefold), NFO parser (UTF-16/DTD reject/cache), full `Inspector.classify`/`classify_group` state machine (`new/copy/complete/repair/preview/review/deferred` + Chinese reasons), discovery indexing, review_guard whole-batch veto, copy-plot decision + smart plan fields, video discovery/grouping/min-size helpers |
| `prepare.go` | `PrepareTasks` batch planning: preset resolution/snapshot, discovery, multipart grouping, min-size filter, review_guard before children, incremental + copy decisions, child task maps (scrape config-path write, copy/preview/artwork_repair), plan_only, cleanup on failure |
| `cron.go` | robfig/cron/v3 5-field validation + exact Chinese error messages, next/match helpers, auto-scrape scheduler with atomic minute claim, mirrored tick cycle constants, generic `Scheduler`, `FnosScheduler` deadline tick |
| `errors.go` | `NoScrapeTasksError` / `AllScrapedError` + `IsNoScrapeTasks` |

## go.mod / verification (latest dev)

`go/go.mod` direct deps are coordinator-provided in `e78d1090` (unchanged content); `go mod tidy` only refreshed `go/go.sum` indirect entries (`x/image`, `x/text`, `yaml.v3`, `x/mod`, `x/sync`, `x/tools`, `check.v1`).

Verification run in repo `go/` (Go 1.22.12, Windows amd64):
- `go test -count=1 ./...` → all packages pass
- `GOOS=linux GOARCH=amd64 go build ./...` → passes
- `go vet ./...` → clean

Windows note: repo `core.autocrlf=true` converts `go/internal/fnos/testdata/consistency_table.md` to CRLF while A3's test builds LF; that unrelated golden mismatch was resolved for the verification run by restoring the working-tree file to index LF (no committed change; restored afterwards). Linux checkout has LF and passes without intervention.

## Contracts / deps notes

- **Status naming resolved**: contracts exposes `TaskQueued = "queued"` and `TaskPending = "queued"`. This package aliases those constants and SQL uses only `'queued','running'`.
- No new shared types are required: `Manager` consumes the `Store` interface (implemented by `TaskStore`); `PrepareOptions`/`InspectorConfig`/`AutoScrapeDeps`/`ManagerConfig`/`PresetConfigOptions` expose hooks for integration.
- Caller-supplied sidecar env injected through `ManagerConfig.EnvBuilder` (browser scope vars, `JAVSP_COOKIECLOUD_FILE`, real `JAVSP_WEB_SOURCE_CHOICES`, skip sources/reasons). Defaults cover core env.
- Non-scrape task types are dispatched through `ManagerConfig.Handlers` / `Manager.RegisterHandler`; post-success hooks via `OnFinish`/handlers.
- Scheduler tick implementations for CookieCloud/updater/channel-health are wired via `Scheduler.AddDefaultJobs` callbacks (A4); FnosScheduler exposes `RunNow` callback (A3 owns run/state).

## Parity test coverage (high-risk items touching this package)

- **#12 task ETag/304 + pagination/grouping SQL semantics**: `store_test.go` covers global filters before pagination, queue order, metrics, overview representative grouping, actress/series/library/year grouping keys/walls, selection + delete_selected batch/revalidation; `unicode_logs_test.go` covers full-Unicode casefold search. ETag hashing/304 response is A1.
- **#13 incremental state machine**: `media_incremental_test.go` covers `new/copy/complete/repair/preview/review/deferred`, exact Chinese reasons/availability, trusted-source repair, file replacement fingerprint, move fingerprint hint + identity conflict, mixed-folder NFO/artwork rules, missing NFO after index, UTF-16/DTD NFO, copy-plot decisions, multipart grouping/ambiguity.
- **#14 review_guard whole-batch veto**: `GuardGroups` + `PrepareTasks` tests verify exact veto text, no child tasks/media-index learning before veto, new file passes, deferred-only label, >8 groups suffix.
- **#17 data/ layout & filenames**: `jsonstore_cron_test.go` asserts 30+ frozen filenames, layout dirs, pretty JSON `ensure_ascii=False`, `.tmp`+fsync+flock, lock blocking, concurrent writer integrity, auto-scrape schedule JSON shape/claim/skip/record/empty normalization. `pyjson_test.go` verifies Python-compatible JSON bytes.
- **New**: `taskconfig_test.go` covers deep merge/non-dict replacement/no-mutation, translation engine migration, YAML 1.1 bool vs quoted scalars, preset form/yaml loading, copywriting/translator defaults/order, preset/config seeding, Validate hook, invalid YAML Chinese prefix, `BuildTaskConfig` scanner overrides + file write + nil input_files + snapshot immutability, `CreateTask` validation/size/manifest/fields, `PrepareTasks` preset load+config write+concurrency, crawler retired migration/warnings/disabled filter. `unicode_logs_test.go` covers GB18030/CP932/PUA/replacement parity and full Unicode casefold in Go+SQLite.
- **#3/#10** belong to A3 (fnos state) / A4 (anti-crawl), not this package.

## Integration gap disposition (updated)

| Gap | Status / owner | Notes |
|---|---|---|
| YAML `data/task-config/<id>.yml` serialization + `_build_task_config` deep merge | **Done in A2** | `taskconfig.go` + `PrepareTasks`/`CreateTask` now resolve preset/base config, run `MergeConfig` (dict recursive; false/0/null/lists replace; inputs immutable), `MigrateTranslationEngines`, seed config/presets, apply `EffectiveCrawlerSelection`, write `data/task-config/<id>.yml` (scanner.input_directory/input_files/manual=false/skip_nfo_dir=false) and attach `config_path`/`preset_name`/`task_concurrency`. Caveats: yaml.v3 sorts map keys (Python `sort_keys=False` preserves insertion order; parsed semantics match); default pydantic-equivalent validation is a hook (`PresetConfigOptions.Validate`, wire to A1 `ValidateConfigData`); automatic same-name crawler decision caching/warnings are a close subset (explicit choices, retired/site/disabled warnings covered). |
| gb18030 + cp932 log decoding | **Done in A2** | Strict UTF-8 → strict GB18030 (structure-validated before `x/text`, rejecting 0x80/0xFF like Python) → strict CP932 (ShiftJIS + Python cp932 single-byte 0x80/0xA0/0xFD-0xFF PUA mappings) → per-byte U+FFFD replace. Tests include Python-golden byte sequences. |
| Full Unicode casefold | **Done in A2** | `Casefold` via `x/text/cases.Fold` wired to SQLite `casefold` function, `NormalizePath`, search params/sort/filter, `Identity`, `MovieFileKey`; tests cover `ß/ẞ/İ/fullwidth` and SQLite/API search. Unicode-version drift vs Python's codepoint tables remains a theoretical edge. |
| JSON insertion order + `ensure_ascii=False` encoder for A1 ETag parity | **A2 local done; canonical consolidation coordinator** | `pyjson.go` remains in package (Python-compatible escaping/pretty/compact + `OrderedObject`) until coordinator moves the single canonical encoder into `contracts`. A1 has its own `OrderedMap`/`DumpJSON`; A1 must feed ordered structs/objects for Python dict order; float textual formatting edge remains. |
| Sidecar env hooks (browser scope, CookieCloud file, source choices/skip details) | **A4 + coordinator wiring** | `ManagerConfig.EnvBuilder` hook exists. |
| Non-scrape handlers (`copy`/`preview`/`scan`/`gap`/`artwork_repair`) + post-success hooks (subtitles, collection, media servers, local preview) | **A1/A4/coordinator wiring** | `ManagerConfig.Handlers` / `OnFinish` hooks exist. |
| CookieCloud/updater/channel-health tick implementations | **A4** | A2 provides mirrored cycles/constants + `Scheduler.AddDefaultJobs` callbacks. |
| Fnos sync run/state/recovery | **A3** | A2 provides `FnosScheduler.Tick` deadline parity + `RunNow` hook. |
| WebP real decode for image validation / still dedupe | **A3** | A2 validates jpg/png/gif via stdlib and checks WebP RIFF header only; A3 imaging owns real WebP decode. `stillCount` lacks perceptual `StillDuplicates` dedupe. |
| Filesystem artwork counts in list summary (`cover_count`/`fanart_count`, live artwork) | **A1 read-path layer** | `SummaryForStorage` matches stored event/override semantics. |

## Known deviations / limitations (honest)

- `DataStore` leaves sibling `<file>.lock` files (required for cross-process flock while atomic rename replaces inodes); old Python ignores them.
- `Scheduler` tick cycles are mirrored constants/loops with callbacks; actual CookieCloud fetch / updater check / channel probe logic lives in A4.
- YAML output key order is sorted by yaml.v3 (semantic parity; Python `sort_keys=False` insertion order differs).
- `LoadPresetConfigData` skips pydantic validation unless `PresetConfigOptions.Validate` is injected.
- NFO parser supports UTF-16 BOM/UTF-8-sig and rejects DTD/ENTITY.
- `CreateTask`/`PrepareTasks` do not enqueue or persist tasks themselves; callers persist via `TaskStore` and enqueue via `Manager`.