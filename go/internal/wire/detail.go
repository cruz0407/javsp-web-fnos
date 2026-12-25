package wire

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"

	"javsp-go/internal/artwork"
	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/httpsrv"
	"javsp-go/internal/tasks"
)

// This file implements GET /api/tasks/{task_id} parity with the Python
// server.task -> _film_detail -> tasks.get_task pipeline:
//
//  1. load tasks.payload (+ task_logs log_tail) — or library_films payload|summary;
//  2. tasks._decorate_task (log entries, progress from logs, artwork availability);
//  3. tasks.get_task tail (manual_verification, NFO presence/series, subtitles,
//     filesystem artwork counts, retry availability);
//  4. _film_detail added_at backfill (collection enrichment happens in httpsrv);
//  5. local_preview.decorate fields (via the httpsrv DetailDecorator hook).

// TaskDetail mirrors server._film_detail (without collection/preview, which the
// httpsrv handler appends in Python's order).
func (q *taskQuery) TaskDetail(taskID string) (*httpsrv.OrderedMap, bool) {
	ctx, cancel := readCtx()
	defer cancel()
	return q.TaskDetailContext(ctx, taskID)
}

// TaskDetailContext is TaskDetail with the HTTP request context. The detail
// handler passes r.Context() through the optional httpsrv interface so a
// request abandoned by fast film switching stops before expensive gallery
// warm/decode work and never persists a partial fanart_count.
func (q *taskQuery) TaskDetailContext(ctx context.Context, taskID string) (*httpsrv.OrderedMap, bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return nil, false
	}
	if strings.HasPrefix(taskID, "media-") {
		// media.catalog_task: the B4a media-server film cache.
		if q.app.MediaServers != nil {
			if item := q.app.MediaServers.CatalogTask(taskID); item != nil {
				return item, true
			}
		}
		return nil, false
	}
	item, logs, fromTask := q.detailRecord(ctx, taskID)
	if item == nil || ctx.Err() != nil {
		return nil, false
	}
	if fromTask {
		q.decorateTaskRecord(ctx, item, logs)
		if ctx.Err() != nil {
			return nil, false
		}
	}
	q.taskDetailTail(ctx, item)
	if ctx.Err() != nil {
		return nil, false
	}
	q.unifyArtworkVersion(ctx, taskID, item)
	q.assignArtworkVersion(ctx, taskID, item)
	if ctx.Err() != nil {
		return nil, false
	}
	if !item.Has("added_at") {
		item.Set("added_at", q.catalogAddedAt(ctx, taskID))
	}
	return item, true
}

// unifyArtworkVersion keeps the detail's `updated_at` at or above the library
// catalog's, because the overview list and this detail read different rows.
//
// GET /api/tasks?view=overview renders `library_films.summary` (library
// service catalog), while this path loads `tasks.payload` first. The frontend
// uses `updated_at` as the artwork cache-buster (frontend/src/artwork.ts: `v`),
// so a write that refreshes only the catalog row — a manual title/plot edit
// updates `library_films` (task_store.set_metadata_override) and leaves
// `tasks.payload` at its old timestamp — made the list version newer than the
// detail version. Opening such a film then re-downloaded every artwork URL with
// a second `v`: the 2026-12-19 卡顿 HAR recorded 7 of 18 films flipping from
// 2026-12-12 back to their 2026-11-29 payload stamp, re-fetching nine identical
// images per film (91 duplicate 200 responses, all byte-identical).
//
// Taking the newer of the two keeps overview and detail on one artwork version.
// Replacement still invalidates: artwork writes go through TaskStore.Upsert,
// which rewrites `tasks` and `library_films` together, so both move forward.
// Newer clients read the canonical `artwork_version` field set by
// assignArtworkVersion, which also covers linked auxiliary tasks.
func (q *taskQuery) unifyArtworkVersion(ctx context.Context, taskID string, item *httpsrv.OrderedMap) {
	catalog := q.catalogSummaryUpdatedAt(ctx, taskID)
	if catalog == "" {
		return
	}
	current := item.String("updated_at")
	catalogTime, catalogOK := tasks.ParseTimestamp(catalog)
	currentTime, currentOK := tasks.ParseTimestamp(current)
	if !catalogOK || (currentOK && catalogTime <= currentTime) {
		return
	}
	item.Set("updated_at", catalog)
}

// assignArtworkVersion attaches the same canonical artwork version every view
// of the same film must use. A linked auxiliary task (copy/preview/repair) uses
// the associated film record's version so its URLs match the film detail
// instead of carrying the auxiliary task's own updated_at. Media-server items
// keep their existing updated_at fallback because they have no local film row.
func (q *taskQuery) assignArtworkVersion(ctx context.Context, taskID string, item *httpsrv.OrderedMap) {
	if item == nil || strings.HasPrefix(taskID, "media-") || item.String("task_type") == "media" {
		return
	}
	target := taskID
	if tasks.IsAuxiliaryTaskType(item.String("task_type")) && item.String("linked_film_status") == "available" {
		if linkedID := strings.TrimSpace(item.String("linked_film_id")); linkedID != "" {
			target = linkedID
		}
	}
	item.Set("artwork_version", q.store().ArtworkVersion(ctx, target))
}

// catalogSummaryUpdatedAt reads `library_films.summary.updated_at` — the stamp
// the overview list reports for this film — without parsing the payload.
func (q *taskQuery) catalogSummaryUpdatedAt(ctx context.Context, taskID string) string {
	db := q.store().DB()
	if db == nil {
		return ""
	}
	var value sql.NullString
	if err := db.QueryRowContext(ctx,
		`SELECT json_extract(summary,'$.updated_at') FROM library_films WHERE id=?`, taskID).Scan(&value); err != nil {
		return ""
	}
	return strings.TrimSpace(value.String)
}

// detailRecord loads the task payload + log lines (tasks.load) or falls back
// to library_films payload|summary (task_store.catalog_detail).
func (q *taskQuery) detailRecord(ctx context.Context, taskID string) (*httpsrv.OrderedMap, []string, bool) {
	db := q.store().DB()
	if db != nil {
		var payloadText string
		var linesText sql.NullString
		err := db.QueryRowContext(ctx,
			`SELECT t.payload, l.lines FROM tasks t LEFT JOIN task_logs l ON l.id=t.id WHERE t.id=?`,
			taskID).Scan(&payloadText, &linesText)
		if err == nil {
			item := httpsrv.NewOrderedMap()
			if parsed, parseErr := pyjson.ParseJSON([]byte(payloadText)); parseErr == nil {
				if obj, ok := parsed.(*pyjson.OrderedMap); ok {
					item = obj
				}
			}
			logs := decodeLogLines(linesText.String)
			item.Set("log_tail", stringListAny(logs))
			return item, logs, true
		}
	}
	item, ok := q.catalogDetail(ctx, taskID)
	if !ok {
		return nil, nil, false
	}
	return item, nil, false
}

// decodeLogLines parses task_logs.lines (`json.loads(lines or '[]')`).
func decodeLogLines(text string) []string {
	if strings.TrimSpace(text) == "" {
		return []string{}
	}
	parsed, err := pyjson.ParseJSON([]byte(text))
	if err != nil {
		return []string{}
	}
	list, ok := parsed.([]any)
	if !ok {
		return []string{}
	}
	out := make([]string, 0, len(list))
	for _, entry := range list {
		if text, ok := entry.(string); ok {
			out = append(out, text)
		}
	}
	return out
}

func stringListAny(values []string) []any {
	out := make([]any, len(values))
	for i, value := range values {
		out[i] = value
	}
	return out
}

// plainItem converts the ordered item into the plain map the tasks/artwork
// helpers operate on.
func plainItem(item *httpsrv.OrderedMap) map[string]any {
	converted, _ := tasks.OrderedToPlain(item).(map[string]any)
	if converted == nil {
		return map[string]any{}
	}
	return converted
}

func childMap(parent *pyjson.OrderedMap, key string) *pyjson.OrderedMap {
	if parent == nil {
		return nil
	}
	value, ok := parent.Get(key)
	if !ok {
		return nil
	}
	if child, ok := value.(*pyjson.OrderedMap); ok {
		return child
	}
	if plain, ok := value.(map[string]any); ok {
		converted := pyjson.NewOrderedMap()
		keys := make([]string, 0, len(plain))
		for k := range plain {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			converted.Set(k, plain[k])
		}
		return converted
	}
	return nil
}

func plainChildMap(parent map[string]any, key string) map[string]any {
	if parent == nil {
		return nil
	}
	if child, ok := parent[key].(map[string]any); ok {
		return child
	}
	return nil
}

func plainSlice(value any) []any {
	if list, ok := value.([]any); ok {
		return list
	}
	return []any{}
}

func stringSlicesEqual(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

// decorateTaskRecord mirrors tasks._decorate_task for the task-record path.
func (q *taskQuery) decorateTaskRecord(ctx context.Context, item *httpsrv.OrderedMap, logs []string) {
	taskType := item.String("task_type")
	if taskType == "scan" || taskType == "gap" {
		// taskscan.decorate_scan / tasks._decorate_task gap branch: batch
		// containers expose no per-film presentation fields.
		item.Set("title", "").
			Set("cover_count", 0).
			Set("fanart_count", 0).
			Set("image_retry_available", false).
			Set("restore_available", false).
			Set("progress", httpsrv.NewOrderedMap()).
			Set("log_entries", []any{})
		return
	}
	plain := tasks.Task(plainItem(item))
	status := plain.String("status")
	retryRunning := pyTruthy(plain["image_retry_running"])

	fileName := strings.TrimSpace(plain.String("file_name"))
	if fileName == "" {
		fileName = tasks.TaskName(plain.String("input_directory"))
	}
	item.Set("file_name", fileName)
	plain["file_name"] = fileName
	if raw, exists := plain["size_bytes"]; !exists || raw == nil {
		size := tasks.FileSize(plain.String("input_directory"))
		item.Set("size_bytes", size)
		plain["size_bytes"] = size
	} else if size, ok := tasks.ToInt(raw); ok {
		item.Set("size_bytes", size)
		plain["size_bytes"] = size
	}

	cleaned := tasks.CleanLogLines(logs)
	if len(cleaned) > tasks.MaxLogLines {
		cleaned = cleaned[len(cleaned)-tasks.MaxLogLines:]
	}
	progress := tasks.OrderedTaskProgress(plain, cleaned)
	item.Set("progress", progress)
	plain["progress"] = tasks.OrderedToPlain(progress)

	// crawler_details[].reason readable text
	if details := childMap(progress, "crawler_details"); details != nil {
		for _, name := range details.Keys() {
			if detail := childMap(details, name); detail != nil {
				if reason := detail.String("reason"); reason != "" {
					detail.Set("reason", tasks.ReadableError(reason))
				}
			}
		}
	}

	metadata := childMap(progress, "metadata")
	title := ""
	if metadata != nil {
		title = metadata.String("title")
	}
	if strings.TrimSpace(title) == "" && taskType == "copy" {
		title = strings.TrimSpace(plain.String("title"))
	}
	item.Set("title", title)
	name := fileName
	if status == "succeeded" && title != "" {
		name = title
	}
	item.Set("name", name)
	entries := tasks.BuildLogEntries(cleaned, status, plain.String("error"), retryRunning, tasks.MapValue(plain["file_organizer"]))
	if len(entries) > tasks.MaxDisplayLogs {
		entries = entries[len(entries)-tasks.MaxDisplayLogs:]
	}
	entryValues := make([]any, len(entries))
	for i, entry := range entries {
		entryValues[i] = entry
	}
	item.Set("log_entries", entryValues)
	item.Set("log_tail", stringListAny(tasks.LogText(entries)))

	if status == "failed" {
		errorText := strings.TrimSpace(plain.String("error"))
		if strings.Contains(errorText, "JavSP 退出码:") {
			for _, line := range cleaned {
				if strings.Contains(line, "个抓取器均未获取到影片信息") {
					errorText = "抓取器均未获取到影片信息"
					break
				}
			}
		}
		normalized := ""
		if errorText != "" {
			normalized = tasks.ReadableError(errorText)
		}
		item.Set("error", normalized)
		plain["error"] = normalized
	}

	stages := childMap(progress, "stages")
	images := childMap(progress, "images")
	if images == nil {
		images = pyjson.NewOrderedMap()
		progress.Set("images", images)
	}
	output := plainChildMap(plainChildMap(plain, "progress"), "output")
	if stages != nil && status == "succeeded" {
		for _, key := range []string{"concurrent", "summary"} {
			if stage := childMap(stages, key); stage != nil {
				stage.Set("percent", 100)
				if total, _ := stage.Get("total"); !pyTruthy(total) {
					stage.Set("done", 1)
					stage.Set("total", 1)
				}
			}
		}
		if failed, _ := images.Get("failed"); !pyTruthy(failed) && !retryRunning {
			if imageStage := childMap(stages, "images"); imageStage != nil {
				imageStage.Set("percent", 100)
				if total, _ := imageStage.Get("total"); !pyTruthy(total) {
					imageStage.Set("done", 1)
					imageStage.Set("total", 1)
				}
			}
		}
	}
	if (status == "succeeded" || retryRunning) && pyTruthy(output["save_dir"]) && !detailTailClassifies(status, retryRunning) {
		images.Set("fanart_done", len(artwork.FanartPaths(plain.String("input_directory"), output, false)))
	}
	fanartDone, _ := images.Get("fanart_done")
	fanartCount := omIntValue(fanartDone)
	item.Set("fanart_count", fanartCount)
	plain["fanart_count"] = fanartCount

	coverCount, retryAvailable := q.detailArtworkAvailability(plain, output)
	item.Set("cover_count", coverCount)
	item.Set("image_retry_available", retryAvailable)
	plain["cover_count"] = coverCount
	plain["image_retry_available"] = retryAvailable

	if status == "queued" || status == "running" {
		coverCount = len(artwork.DetailLivePosterPaths(plain))
		item.Set("cover_count", coverCount)
		plain["cover_count"] = coverCount
	}
	if live := plainChildMap(plain, "live_artwork"); live != nil && len(live) > 0 {
		if _, hasFanart := live["fanart"]; hasFanart {
			fanartCount = len(artwork.DetailLiveArtworkPaths(plain, "fanart"))
		} else {
			fanartCount = len(artwork.FanartPaths(plain.String("input_directory"), output, false))
		}
		item.Set("fanart_count", fanartCount)
		plain["fanart_count"] = fanartCount
	}
	if _, exists := plain["live_artwork"]; exists {
		item.Delete("live_artwork")
		delete(plain, "live_artwork")
	}

	overrides := plainChildMap(plain, "artwork_override")
	if rawFanart, hasFanart := overrides["fanart"]; hasFanart {
		stills := make([]string, 0)
		for _, path := range tasks.ToStrings(rawFanart) {
			if info, err := os.Stat(path); err == nil && !info.IsDir() && !artwork.IsPlaceholder(path) {
				stills = append(stills, path)
			}
		}
		fanartCount = len(artwork.UniqueStills(stills))
		item.Set("fanart_count", fanartCount)
		plain["fanart_count"] = fanartCount
		images.Set("fanart_done", fanartCount)
	}

	if coverStatus, _ := images.Get("cover_status"); status == "succeeded" && coverStatus == "failed" {
		var posterPaths []string
		if rawCover, hasCover := overrides["cover"]; hasCover {
			posterPaths = tasks.ToStrings(rawCover)
		} else {
			posterPaths = artwork.CoverPaths(plain.String("input_directory"), output)
		}
		validCovers := 0
		for _, path := range posterPaths {
			if artwork.ValidImage(path) {
				validCovers++
			}
		}
		if validCovers > 0 {
			item.Set("cover_count", validCovers)
			plain["cover_count"] = validCovers
			images.Set("cover_done", 1)
			images.Set("cover_status", "completed")
			kept := make([]any, 0)
			rawErrors, _ := images.Get("errors")
			for _, raw := range plainSlice(rawErrors) {
				if entry, ok := raw.(*pyjson.OrderedMap); ok && entry.String("kind") == "cover" {
					continue
				}
				kept = append(kept, raw)
			}
			images.Set("errors", kept)
			images.Set("failed", len(kept) > 0)
		}
	}
	if failedFlag, _ := images.Get("failed"); status == "succeeded" && !pyTruthy(failedFlag) && !retryRunning {
		if imageStage := childMap(stages, "images"); imageStage != nil {
			imageStage.Set("percent", 100)
		}
	}

	organizer := tasks.MapValue(plain["file_organizer"])
	restore := false
	if organizer != nil {
		original := tasks.ToStrings(organizer["original_files"])
		organized := tasks.ToStrings(organizer["organized_files"])
		if len(original) > 0 && len(organized) > 0 &&
			!pyTruthy(organizer["preexisting_output"]) && !pyTruthy(organizer["replaced_existing"]) &&
			!stringSlicesEqual(original, organized) {
			restore = true
		}
	}
	item.Set("restore_available", restore)
	plain["restore_available"] = restore
}

// detailArtworkAvailability mirrors tasks._artwork_availability through the
// artwork package helper (task-covers fallback lives under the data dir).
func (q *taskQuery) detailArtworkAvailability(task map[string]any, output map[string]any) (int, bool) {
	if q.app.Artwork == nil {
		return 0, false
	}
	return q.app.Artwork.DetailArtworkAvailability(task, output)
}

// detailTailClassifies reports whether taskDetailTail will run its own
// placeholder + dedup pass over the gallery. When it does (every terminal
// record that is not an image retry), the decorate-time count would be a
// second directory read plus a second stat per still for a value the tail
// immediately overwrites: the 210 detail path now classifies once.
func detailTailClassifies(status string, retryRunning bool) bool {
	return status != "queued" && status != "running" && !retryRunning
}

// taskDetailTail mirrors the tasks.get_task tail after the record lookup:
// manual_verification, copy task artwork link, cover-candidate filtering and
// the terminal (succeeded/failed/cancelled) NFO/subtitle/artwork enrichment.
func (q *taskQuery) taskDetailTail(ctx context.Context, item *httpsrv.OrderedMap) {
	plain := plainItem(item)
	item.Set("manual_verification", tasks.ManualVerification(plain))

	if taskType := item.String("task_type"); tasks.IsAuxiliaryTaskType(taskType) {
		q.applyLinkedCopyArtwork(item, plain)
	}
	if candidates, ok := plain["google_cover_candidates"]; ok && pyTruthy(candidates) {
		filtered := make([]any, 0)
		disabled := disabledCrawlers(q.app.crawlerStore)
		for _, raw := range plainSlice(candidates) {
			if entry, ok := raw.(*pyjson.OrderedMap); ok {
				if disabled[entry.String("source")] {
					continue
				}
				filtered = append(filtered, entry)
				continue
			}
			if entry, ok := raw.(map[string]any); ok {
				source, _ := entry["source"].(string)
				if disabled[source] {
					continue
				}
				filtered = append(filtered, orderedPlainValue(entry))
				continue
			}
			filtered = append(filtered, raw)
		}
		item.Set("google_cover_candidates", filtered)
		plain["google_cover_candidates"] = tasks.OrderedToPlain(filtered)
	}
	status := item.String("status")
	taskType := item.String("task_type")
	if status == "queued" || status == "running" || pyTruthy(plain["image_retry_running"]) || taskType == "scan" || taskType == "gap" {
		return
	}
	progress := childMap(item, "progress")
	if progress == nil {
		progress = pyjson.NewOrderedMap()
		item.Set("progress", progress)
	}
	// _attach_nfo_series: fill a legacy detail record's series from its NFO.
	if taskType != "media" && !strings.HasPrefix(item.String("id"), "media-") {
		metadata := childMap(progress, "metadata")
		if metadata == nil {
			metadata = pyjson.NewOrderedMap()
			progress.Set("metadata", metadata)
		}
		if metadata.String("series") == "" {
			plain["progress"] = tasks.OrderedToPlain(progress)
			if series := tasks.NFOSeries(tasks.Task(plain)); series != "" {
				metadata.Set("series", series)
				plain["progress"] = tasks.OrderedToPlain(progress)
			}
		}
		override := childMap(item, "metadata_override")
		hasOverrideActress := false
		if override != nil {
			_, hasOverrideActress = override.Get("actress")
		}
		currentActress, hasActress := metadata.Get("actress")
		cleanActors := tasks.CleanActorNames(currentActress)
		if hasActress {
			metadata.Set("actress", tasks.ActorNamesAny(cleanActors))
			plain["progress"] = tasks.OrderedToPlain(progress)
		}
		if !hasOverrideActress && len(cleanActors) == 0 {
			plain["progress"] = tasks.OrderedToPlain(progress)
			if actors := tasks.NFOActors(tasks.Task(plain)); len(actors) > 0 {
				metadata.Set("actress", tasks.ActorNamesAny(actors))
				plain["progress"] = tasks.OrderedToPlain(progress)
			}
		}
	}
	plain = plainItem(item)
	nfoStatus, nfoFile := tasks.NFOPresence(tasks.Task(plain))
	item.Set("nfo_status", nfoStatus)
	if nfoFile != "" {
		item.Set("nfo_file", nfoFile)
	}

	output := plainChildMap(plainChildMap(plain, "progress"), "output")
	if output == nil {
		output = map[string]any{}
	}
	overrides := plainChildMap(plain, "artwork_override")
	var bad, good []string
	var fanartCount int
	var classifyErr error
	if rawFanart, hasFanart := overrides["fanart"]; hasFanart {
		paths := make([]string, 0)
		for _, path := range tasks.ToStrings(rawFanart) {
			if ctx.Err() != nil {
				return
			}
			if info, err := os.Stat(path); err == nil && !info.IsDir() {
				paths = append(paths, path)
			}
		}
		bad, good, fanartCount, classifyErr = artwork.ClassifyStillsContext(ctx, paths)
	} else {
		// Placeholder split + dedup count: one directory scan, one stat per
		// still, caches warmed in parallel (cold detail) and answered from
		// the LRUs (hot detail / 304).
		bad, good, fanartCount, classifyErr = artwork.ClassifyGalleryStillsContext(ctx, rawStringValue(plain["input_directory"]), output)
	}
	if classifyErr != nil || ctx.Err() != nil {
		// Request abandoned before the expensive decode finished: do not
		// persist a partial fanart_count or mark image retry failure.
		return
	}
	item.Set("fanart_count", fanartCount)
	plain["fanart_count"] = fanartCount
	_ = q.store().UpdateFanartCount(ctx, item.String("id"), fanartCount)
	item.Set("subtitle_files", stringListAny(tasks.LocalSubtitles(tasks.Task(plain))))

	images := childMap(progress, "images")
	if images == nil {
		images = pyjson.NewOrderedMap().Set("errors", []any{})
		progress.Set("images", images)
	}
	images.Set("fanart_done", fanartCount)
	if len(bad) > 0 && fanartCount == 0 {
		stages := childMap(progress, "stages")
		if stages == nil {
			stages = pyjson.NewOrderedMap()
			progress.Set("stages", stages)
		}
		images.Set("failed", true)
		images.Set("fanart_status", "failed")
		message := "检测到 " + itoa(len(bad)) + " 张已有占位图，已从有效剧照中排除；原文件保留，可重试补图"
		rawErrors, _ := images.Get("errors")
		errorsList := plainSlice(rawErrors)
		entry := pyjson.NewOrderedMap().Set("kind", "fanart").Set("current", nil).Set("error", message)
		images.Set("errors", append(errorsList, entry))
		coverDone, _ := images.Get("cover_done")
		fanartTotal, _ := images.Get("fanart_total")
		done := omIntValue(coverDone) + fanartCount
		// len(bad)+len(good) is the old placeholder-inclusive candidate count
		// (every stat'ed gallery path is either a placeholder or kept).
		total := 1 + maxIntValue(omIntValue(fanartTotal), len(bad)+len(good))
		percent := 0
		if total != 0 {
			percent = int(math.Round(float64(done) / float64(total) * 100))
		}
		stages.Set("images", pyjson.NewOrderedMap().Set("done", done).Set("total", total).Set("percent", percent))
	}
	plain["progress"] = tasks.OrderedToPlain(progress)
	coverCount, retryAvailable := q.detailArtworkAvailability(plain, output)
	item.Set("cover_count", coverCount)
	item.Set("image_retry_available", retryAvailable)
	plain["cover_count"] = coverCount
	plain["image_retry_available"] = retryAvailable
	if !retryAvailable && pyTruthy(output["fanart_file"]) && (coverCount == 0 || fanartCount == 0) {
		artworkAvailable, stillsEnabled := tasks.TaskArtworkFallback(tasks.Task(plain), progress)
		retryAvailable = artworkAvailable && (coverCount == 0 || (stillsEnabled && fanartCount == 0))
		item.Set("image_retry_available", retryAvailable)
	}
}

// applyLinkedCopyArtwork mirrors tasks._linked_copy_artwork, extended to every
// auxiliary backfill child (copy / actor_backfill / artwork_repair / preview).
// It resolves the existing film record by library_id first and then by a
// unique trusted video-path/NFO/code match, so a stale discovery hash or an
// empty library_id no longer hides an existing film's artwork and metadata.
func (q *taskQuery) applyLinkedCopyArtwork(item *httpsrv.OrderedMap, plain map[string]any) {
	ctx, cancel := readCtx()
	defer cancel()
	originalLibraryID := strings.TrimSpace(rawStringValue(plain["library_id"]))
	resolved, reason := q.store().ResolveLinkedFilm(ctx, plain)
	if resolved == nil || resolved.Record == nil {
		item.Set("linked_film_id", originalLibraryID)
		item.Set("linked_film_status", "missing")
		if reason == "" {
			reason = "关联影片记录已不存在"
		}
		item.Set("linked_film_reason", reason)
		return
	}
	linked := resolved.Record
	filmID := resolved.ID
	tasks.ApplyLinkedFilmFields(plain, resolved)
	item.Set("linked_film_id", filmID)
	item.Set("linked_film_status", "available")
	if _, has := plain["progress"]; has {
		item.Set("progress", orderedPlainValue(plain["progress"]))
	}
	if title := strings.TrimSpace(rawStringValue(plain["title"])); title != "" {
		item.Set("title", title)
	}
	if resolved.Backfilled && originalLibraryID != filmID {
		if taskID := strings.TrimSpace(item.String("id")); taskID != "" {
			_ = q.store().BackfillTaskLibraryID(ctx, taskID, filmID)
			item.Set("library_id", filmID)
			plain["library_id"] = filmID
		}
	}
	output := map[string]any{}
	for key, value := range tasks.MapValue(linked["image_output"]) {
		output[key] = value
	}
	if progress := tasks.MapValue(linked["progress"]); progress != nil {
		for key, value := range tasks.MapValue(progress["output"]) {
			output[key] = value
		}
	}
	resolvedOutput := map[string]any{}
	for _, key := range orderedKeysOfMap(output) {
		resolvedOutput[key] = output[key]
	}
	resolvedOrdered := tasks.ResolveImageOutput(linked, orderedMapFromMap(resolvedOutput))
	resolvedPlain, _ := tasks.OrderedToPlain(resolvedOrdered).(map[string]any)
	overrides := tasks.MapValue(linked["artwork_override"])
	var stills []string
	if rawFanart, hasFanart := overrides["fanart"]; hasFanart {
		filtered := make([]string, 0)
		for _, path := range tasks.ToStrings(rawFanart) {
			if info, statErr := os.Stat(path); statErr == nil && !info.IsDir() && !artwork.IsPlaceholder(path) {
				filtered = append(filtered, path)
			}
		}
		stills = artwork.UniqueStills(filtered)
	} else {
		stills = artwork.FanartPaths(rawStringValue(mapStringValue(linked)["input_directory"]), resolvedPlain, false)
	}
	coverCount := 0
	if q.app.Artwork != nil {
		coverCount, _ = q.app.Artwork.DetailArtworkAvailability(mapStringValue(linked), resolvedPlain)
	}
	item.Set("linked_film_status", "available")
	item.Set("linked_cover_count", coverCount)
	item.Set("linked_fanart_count", len(stills))
}

func mapStringValue(value map[string]any) map[string]any {
	if value == nil {
		return map[string]any{}
	}
	return value
}

func rawStringValue(v any) string {
	if v == nil {
		return ""
	}
	if text, ok := v.(string); ok {
		return text
	}
	return strings.TrimSpace(pyStrValue(v))
}

func pyStrValue(v any) string {
	switch typed := v.(type) {
	case string:
		return typed
	case pyjson.Number:
		return string(typed)
	case float64:
		text := strconv.FormatFloat(typed, 'g', -1, 64)
		if !strings.ContainsAny(text, ".eE") {
			text += ".0"
		}
		return text
	case int:
		return strconv.Itoa(typed)
	case int64:
		return strconv.FormatInt(typed, 10)
	case bool:
		if typed {
			return "True"
		}
		return "False"
	case nil:
		return "None"
	}
	return fmt.Sprint(v)
}

func orderedKeysOfMap(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func orderedMapFromMap(m map[string]any) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	for _, key := range orderedKeysOfMap(m) {
		out.Set(key, m[key])
	}
	return out
}

func orderedPlainValue(v any) any {
	switch typed := v.(type) {
	case map[string]any:
		out := pyjson.NewOrderedMap()
		for _, key := range orderedKeysOfMap(typed) {
			out.Set(key, orderedPlainValue(typed[key]))
		}
		return out
	default:
		return v
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

// omIntValue reads an int from an ordered value (pyjson.Number aware).
func omIntValue(v any) int {
	if number, ok := v.(pyjson.Number); ok {
		if i, err := strconv.ParseInt(string(number), 10, 64); err == nil {
			return int(i)
		}
		if f, err := strconv.ParseFloat(string(number), 64); err == nil {
			return int(f)
		}
		return 0
	}
	n, _ := tasks.ToInt(v)
	return n
}

func maxIntValue(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// pyTruthy mirrors Python bool(value) for JSON-ish values.
func pyTruthy(v any) bool {
	switch typed := v.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case pyjson.Number:
		return typed != "" && typed != "0" && typed != "0.0"
	case int:
		return typed != 0
	case int64:
		return typed != 0
	case float64:
		return typed != 0
	case []any:
		return len(typed) > 0
	case []string:
		return len(typed) > 0
	case map[string]any:
		return len(typed) > 0
	case *pyjson.OrderedMap:
		return typed != nil && typed.Len() > 0
	default:
		return true
	}
}
