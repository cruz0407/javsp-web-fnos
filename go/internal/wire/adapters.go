package wire

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/httpsrv"
	"javsp-go/internal/mediatime"
	"javsp-go/internal/tasks"
)

// readTimeout bounds a single adapter read (the httpsrv interfaces take no
// context; every call is a short SQLite read or file stat).
const readTimeout = 20 * time.Second

func readCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), readTimeout)
}

// ---------------------------------------------------------------------------
// A2 -> httpsrv.LibrarySources
// ---------------------------------------------------------------------------

// librarySources adapts A2's tasks.db catalog (library_films), its revision /
// metrics and the data/path-mappings.json file onto httpsrv.LibrarySources.
//
// The catalog items are re-parsed from the stored summary JSON text with the
// canonical ordered codec so the serialised overview payload keeps Python's
// key order byte-for-byte (TasksStore.Catalog returns Go maps, which lose it).
type librarySources struct {
	app *App
}

func (s *librarySources) MediaTimes() *mediatime.Resolver { return s.store().MediaTimes() }

func (s *librarySources) store() *tasks.TaskStore { return s.app.Tasks }

// OwnedCatalog reports that Catalog returns freshly parsed rows the caller may
// mutate (httpsrv skips its defensive Clone for these).
func (s *librarySources) OwnedCatalog() bool { return true }

// Catalog mirrors task_store.catalog: every library_films summary plus the
// _video_paths/_original_paths helper fields.
func (s *librarySources) Catalog() ([]*httpsrv.OrderedMap, error) {
	ctx, cancel := readCtx()
	defer cancel()
	db := s.store().DB()
	if db == nil {
		return nil, errors.New("tasks.db 不可用")
	}
	rows, err := db.QueryContext(ctx, `SELECT lf.summary,
		coalesce(json_extract(lf.summary,'$.artwork_version'),''),
		coalesce(json_extract(lf.summary,'$.updated_at'),''),
		coalesce(json_extract(lf.summary,'$.finished_at'),''),
		coalesce(json_extract(lf.summary,'$.status'),''),
		coalesce(json_extract(lf.payload,'$.artwork_version'),''),
		coalesce(json_extract(lf.payload,'$.updated_at'),''),
		coalesce(json_extract(lf.payload,'$.finished_at'),''),
		coalesce(json_extract(lf.payload,'$.status'),''),
		coalesce(json_extract(t.summary,'$.artwork_version'),''),
		coalesce(json_extract(t.summary,'$.updated_at'),''),
		coalesce(json_extract(t.summary,'$.finished_at'),''),
		coalesce(json_extract(t.summary,'$.status'),''),
		coalesce(json_extract(t.payload,'$.artwork_version'),''),
		coalesce(json_extract(t.payload,'$.updated_at'),''),
		coalesce(json_extract(t.payload,'$.finished_at'),''),
		coalesce(json_extract(t.payload,'$.status'),''),
		coalesce(json_extract(lf.payload,'$.file_organizer.organized_files'), '[]'),
		coalesce(json_extract(lf.payload,'$.input_files'), '[]'),
		coalesce(json_extract(lf.payload,'$.file_organizer.original_files'), '[]')
		FROM library_films lf LEFT JOIN tasks t ON t.id = lf.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]*httpsrv.OrderedMap, 0)
	for rows.Next() {
		var summaryText, organizedText, inputsText, originalsText string
		var lfSummaryAV, lfSummaryUpdated, lfSummaryFinished, lfSummaryStatus string
		var lfPayloadAV, lfPayloadUpdated, lfPayloadFinished, lfPayloadStatus string
		var tSummaryAV, tSummaryUpdated, tSummaryFinished, tSummaryStatus string
		var tPayloadAV, tPayloadUpdated, tPayloadFinished, tPayloadStatus string
		if err := rows.Scan(&summaryText,
			&lfSummaryAV, &lfSummaryUpdated, &lfSummaryFinished, &lfSummaryStatus,
			&lfPayloadAV, &lfPayloadUpdated, &lfPayloadFinished, &lfPayloadStatus,
			&tSummaryAV, &tSummaryUpdated, &tSummaryFinished, &tSummaryStatus,
			&tPayloadAV, &tPayloadUpdated, &tPayloadFinished, &tPayloadStatus,
			&organizedText, &inputsText, &originalsText); err != nil {
			return nil, err
		}
		item, err := orderedObject(summaryText)
		if err != nil {
			return nil, err
		}
		item.Set("_artwork_version", tasks.PickArtworkVersionSources(
			tasks.ArtworkVersionSource{ArtworkVersion: lfSummaryAV, UpdatedAt: lfSummaryUpdated, FinishedAt: lfSummaryFinished, Status: lfSummaryStatus},
			tasks.ArtworkVersionSource{ArtworkVersion: lfPayloadAV, UpdatedAt: lfPayloadUpdated, FinishedAt: lfPayloadFinished, Status: lfPayloadStatus},
			tasks.ArtworkVersionSource{ArtworkVersion: tSummaryAV, UpdatedAt: tSummaryUpdated, FinishedAt: tSummaryFinished, Status: tSummaryStatus},
			tasks.ArtworkVersionSource{ArtworkVersion: tPayloadAV, UpdatedAt: tPayloadUpdated, FinishedAt: tPayloadFinished, Status: tPayloadStatus},
		))
		organized := decodeJSONList(organizedText)
		inputs := decodeJSONList(inputsText)
		originals := decodeJSONList(originalsText)
		videoPaths := organized
		if len(videoPaths) == 0 {
			videoPaths = inputs
		}
		if len(videoPaths) == 0 {
			if inputDir, ok := item.Get("input_directory"); ok {
				videoPaths = []any{inputDir}
			} else {
				videoPaths = []any{nil}
			}
		}
		item.Set("_media_organized", organized)
		item.Set("_media_inputs", inputs)
		item.Set("_video_paths", videoPaths)
		item.Set("_original_paths", originals)
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return items, nil
}

// DeleteCatalogEntries mirrors task_store.delete_catalog_entries and returns
// the number of removed films.
func (s *librarySources) DeleteCatalogEntries(ids []string) int {
	if len(ids) == 0 {
		return 0
	}
	ctx, cancel := readCtx()
	defer cancel()
	removed, err := s.store().DeleteCatalogEntries(ctx, ids)
	if err != nil {
		return 0
	}
	return removed
}

// CatalogRevision mirrors task_store.catalog_revision: a per-request direct
// read of task_store_meta.library_revision_v1 (no TTL, so a write by any
// process invalidates the overview caches on the next request).
func (s *librarySources) CatalogRevision() string {
	ctx, cancel := readCtx()
	defer cancel()
	path, rev, err := s.store().CatalogRevision(ctx)
	if err != nil {
		return path + ":-1"
	}
	return path + ":" + strconv.Itoa(rev)
}

// CatalogMetrics mirrors task_store.catalog_metrics (0.5s coalesced) with the
// Python SELECT key order preserved for the overview payload bytes.
func (s *librarySources) CatalogMetrics() *httpsrv.OrderedMap {
	ctx, cancel := readCtx()
	defer cancel()
	metrics, err := s.store().CatalogMetrics(ctx)
	if err != nil || metrics == nil {
		return httpsrv.NewOrderedMap()
	}
	return orderedMetrics(metrics)
}

// MediaCatalog mirrors media.catalog_movies: the B4a media-server film cache
// (Emby/Jellyfin). Empty while no media server is configured.
func (s *librarySources) MediaCatalog() ([]*httpsrv.OrderedMap, []string) {
	if s.app.MediaServers == nil {
		return nil, nil
	}
	return s.app.MediaServers.MediaCatalog()
}

// MediaRevision mirrors media.catalog_revision (the media-server cache bump
// counter; "0" without the service).
func (s *librarySources) MediaRevision() string {
	if s.app.MediaServers == nil {
		return "0"
	}
	return s.app.MediaServers.MediaRevision()
}

// ListPathMappings mirrors storage.list_path_mappings (data/path-mappings.json).
func (s *librarySources) ListPathMappings() []httpsrv.PathMapping {
	return s.app.Options.pathMappings()
}

// Libraries mirrors media.overview_libraries: the selected media-server
// libraries with their local roots (empty while no media server is configured).
func (s *librarySources) Libraries() []httpsrv.Library {
	if s.app.MediaServers == nil {
		return nil
	}
	return s.app.MediaServers.Libraries()
}

// Stat reports whether a media path exists (per-request availability pass).
func (s *librarySources) Stat(path string) error {
	_, err := os.Stat(path)
	return err
}

// orderedObject parses JSON text into an ordered object.
func orderedObject(text string) (*httpsrv.OrderedMap, error) {
	parsed, err := pyjson.ParseJSONString(text)
	if err != nil {
		return nil, err
	}
	obj, ok := parsed.(*pyjson.OrderedMap)
	if !ok {
		return nil, fmt.Errorf("JSON 对象格式无效")
	}
	return obj, nil
}

// decodeJSONList parses a JSON array column into ordered values.
func decodeJSONList(text string) []any {
	if strings.TrimSpace(text) == "" {
		return []any{}
	}
	parsed, err := pyjson.ParseJSONString(text)
	if err != nil {
		return []any{}
	}
	list, ok := parsed.([]any)
	if !ok {
		return []any{}
	}
	return list
}

// ---------------------------------------------------------------------------
// A2 -> httpsrv.TaskQuerySource
// ---------------------------------------------------------------------------

// taskQuery adapts A2's TaskStore page/selection/children/detail projections.
type taskQuery struct {
	app *App
}

func (q *taskQuery) store() *tasks.TaskStore { return q.app.Tasks }

func (q *taskQuery) filters(query httpsrv.TaskListQuery) tasks.TaskFilters {
	filters := tasks.TaskFilters{
		View:      query.View,
		Query:     query.Query,
		Field:     query.Field,
		Status:    query.Status,
		DateFrom:  query.DateFrom,
		DateTo:    query.DateTo,
		Sort:      query.Sort,
		Direction: query.Direction,
		GroupBy:   query.GroupBy,
		Group:     query.Group,
		Offset:    query.Offset,
	}
	if query.Limit != nil {
		filters.Limit = *query.Limit
	}
	if query.SizeMin != nil {
		value := int(*query.SizeMin)
		filters.SizeMin = &value
	}
	if query.SizeMax != nil {
		value := int(*query.SizeMax)
		filters.SizeMax = &value
	}
	return filters
}

// ListTaskSummaries mirrors tasks.list_task_summaries: with a limit it is
// task_store.page (view=all|manual); without a limit it is task_store.summaries
// (a bare JSON array of every stored summary, newest first, filters ignored —
// the Python `GET /api/tasks?view=all` no-limit shape).
func (q *taskQuery) ListTaskSummaries(query httpsrv.TaskListQuery) (any, error) {
	ctx, cancel := readCtx()
	defer cancel()
	if query.Limit == nil {
		return q.allSummaries(ctx)
	}
	result, err := q.store().Page(ctx, q.filters(query))
	if err != nil {
		return nil, err
	}
	return q.orderedPage(ctx, result)
}

// allSummaries mirrors task_store.summaries: every row's stored summary in
// (created_at DESC, id) order with the stored key order preserved.
func (q *taskQuery) allSummaries(ctx context.Context) ([]*httpsrv.OrderedMap, error) {
	db := q.store().DB()
	if db == nil {
		return []*httpsrv.OrderedMap{}, nil
	}
	rows, err := db.QueryContext(ctx, "SELECT summary FROM tasks WHERE coalesce(json_extract(payload,'$.parallel_preview_of'),'')='' ORDER BY created_at DESC,id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*httpsrv.OrderedMap, 0)
	for rows.Next() {
		var summaryText string
		if err := rows.Scan(&summaryText); err != nil {
			return nil, err
		}
		obj, err := orderedObject(summaryText)
		if err != nil {
			// Mirror json.loads(summary): a non-object row still round-trips
			// through the generic ordered decoder rather than failing the list.
			parsed, parseErr := pyjson.ParseJSON([]byte(summaryText))
			if parseErr == nil {
				if converted, ok := orderedValue(parsed).(*httpsrv.OrderedMap); ok {
					obj = converted
				}
			}
		}
		if obj == nil {
			obj = httpsrv.NewOrderedMap()
		}
		out = append(out, obj)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	items := make([]any, len(out))
	for i, item := range out {
		items[i] = item
	}
	q.fillCopyTaskTitles(ctx, items)
	return out, nil
}

// orderedPage rebuilds the page result with Python's key order
// (items/total/limit/offset/metrics) and the stored summary key order for each
// item, so ETag payloads stay byte-stable across JSON writers.
func (q *taskQuery) orderedPage(ctx context.Context, result map[string]any) (*httpsrv.OrderedMap, error) {
	rawItems, _ := result["items"].([]map[string]any)
	ordered, err := q.orderedTasks(ctx, mapsToIDs(rawItems))
	if err != nil {
		return nil, err
	}
	items := make([]any, len(rawItems))
	for i, item := range rawItems {
		var obj *httpsrv.OrderedMap
		if cached := ordered[rawID(item)]; cached != nil {
			obj = cached
		} else if converted, ok := orderedValue(item).(*httpsrv.OrderedMap); ok {
			obj = converted
		}
		if obj != nil {
			decorateTaskListed(obj)
		}
		items[i] = obj
	}
	out := httpsrv.NewOrderedMap().Set("items", items)
	for _, key := range []string{"total", "limit", "offset"} {
		if value, ok := result[key]; ok {
			out.Set(key, value)
		}
	}
	q.fillCopyTaskTitles(ctx, items)
	if metrics, ok := result["metrics"].(map[string]any); ok {
		out.Set("metrics", orderedMetrics(metrics))
	} else if value, ok := result["metrics"]; ok {
		out.Set("metrics", orderedValue(value))
	}
	return out, nil
}

// fillCopyTaskTitles recovers the film title of copy-task summaries written
// before #201 dropped the stored payload title. One bounded query per 500 ids;
// rows that already have a title are untouched.
func (q *taskQuery) fillCopyTaskTitles(ctx context.Context, items []any) {
	missing := map[string][]*httpsrv.OrderedMap{}
	ids := make([]string, 0)
	for _, raw := range items {
		item, ok := raw.(*httpsrv.OrderedMap)
		if !ok || item == nil || item.String("task_type") != "copy" {
			continue
		}
		if strings.TrimSpace(item.String("title")) != "" {
			continue
		}
		id := strings.TrimSpace(item.String("id"))
		if id == "" {
			continue
		}
		if _, seen := missing[id]; !seen {
			ids = append(ids, id)
		}
		missing[id] = append(missing[id], item)
	}
	if len(ids) == 0 {
		return
	}
	db := q.store().DB()
	if db == nil {
		return
	}
	titles := map[string]string{}
	for start := 0; start < len(ids); start += 500 {
		end := start + 500
		if end > len(ids) {
			end = len(ids)
		}
		chunk := ids[start:end]
		placeholders := make([]string, len(chunk))
		args := make([]any, len(chunk))
		for i, id := range chunk {
			placeholders[i] = "?"
			args[i] = id
		}
		rows, err := db.QueryContext(ctx,
			"SELECT t.id, coalesce("+
				"nullif(trim(coalesce(json_extract(t.payload,'$.title'),'')),''),"+
				"nullif(trim(coalesce((SELECT json_extract(f.summary,'$.title') FROM library_films f"+
				" WHERE f.id=json_extract(t.payload,'$.library_id')),'')),''),"+
				"nullif(trim(coalesce(json_extract(t.payload,'$.progress.metadata.title'),'')),''),'')"+
				" FROM tasks t WHERE t.id IN ("+strings.Join(placeholders, ",")+")", args...)
		if err != nil {
			continue
		}
		for rows.Next() {
			var id, title string
			if err := rows.Scan(&id, &title); err == nil && strings.TrimSpace(title) != "" {
				titles[id] = strings.TrimSpace(title)
			}
		}
		rows.Close()
	}
	for id, title := range titles {
		for _, item := range missing[id] {
			item.Set("title", title)
		}
	}
}

// decorateTaskListed mirrors tasks._decorate_task for the /api/tasks list views:
// scan and gap rows are batch containers, so the per-film presentation fields
// are cleared (task_scans.decorate_scan) and polling never stats the scanned
// path. `progress` becomes an empty object so the frontend shows no film
// progress for a container.
func decorateTaskListed(item *httpsrv.OrderedMap) {
	taskType := item.String("task_type")
	if taskType != "scan" && taskType != "gap" {
		return
	}
	item.Set("title", "")
	item.Set("cover_count", 0)
	item.Set("fanart_count", 0)
	item.Set("image_retry_available", false)
	item.Set("restore_available", false)
	item.Set("progress", httpsrv.NewOrderedMap())
	item.Set("log_entries", []any{})
}

// orderedTasks re-reads task summaries by id and parses them with the ordered
// codec (the TaskStore projections are unordered Go maps).
func (q *taskQuery) orderedTasks(ctx context.Context, ids []string) (map[string]*httpsrv.OrderedMap, error) {
	out := map[string]*httpsrv.OrderedMap{}
	if len(ids) == 0 {
		return out, nil
	}
	db := q.store().DB()
	if db == nil {
		return out, nil
	}
	placeholders := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		placeholders[i] = "?"
		args[i] = id
	}
	rows, err := db.QueryContext(ctx, "SELECT id, summary FROM tasks WHERE id IN ("+strings.Join(placeholders, ",")+")", args...)
	if err != nil {
		return out, nil
	}
	defer rows.Close()
	for rows.Next() {
		var id, summaryText string
		if err := rows.Scan(&id, &summaryText); err != nil {
			continue
		}
		if obj, err := orderedObject(summaryText); err == nil {
			out[id] = obj
			continue
		}
		// Legacy payloads may not be objects; fall back to the generic decode.
		if parsed, err := pyjson.ParseJSON([]byte(summaryText)); err == nil {
			if obj, ok := parsed.(*pyjson.OrderedMap); ok {
				out[id] = obj
			}
		}
	}
	return out, nil
}

// TaskSelection mirrors task_store.selection. The item dict is rebuilt in
// Python's insertion order (id/status/retryable/clearable) so the response
// bytes match; the store projection itself stays a plain Go map.
func (q *taskQuery) TaskSelection(query httpsrv.TaskListQuery) (*httpsrv.OrderedMap, error) {
	ctx, cancel := readCtx()
	defer cancel()
	result, err := q.store().Selection(ctx, query.View, query.Query, query.Field, query.Status)
	if err != nil {
		return nil, err
	}
	items := make([]any, 0)
	switch raw := result["items"].(type) {
	case []map[string]any:
		for _, entry := range raw {
			items = append(items, orderedSelectionItem(entry))
		}
	case []any:
		for _, entry := range raw {
			if item, ok := entry.(map[string]any); ok {
				items = append(items, orderedSelectionItem(item))
				continue
			}
			items = append(items, orderedValue(entry))
		}
	default:
		if converted, ok := orderedValue(result["items"]).([]any); ok {
			items = converted
		}
	}
	out := httpsrv.NewOrderedMap()
	out.Set("items", items)
	if total, ok := result["total"]; ok {
		out.Set("total", total)
	} else {
		out.Set("total", 0)
	}
	return out, nil
}

// orderedSelectionItem rebuilds one selection row as task_store.selection's
// dict literal: {"id", "status", "retryable", "clearable"}.
func orderedSelectionItem(entry map[string]any) *httpsrv.OrderedMap {
	item := httpsrv.NewOrderedMap()
	for _, key := range []string{"id", "status", "retryable", "clearable"} {
		item.Set(key, entry[key])
	}
	return item
}

// TaskChildren mirrors task_store.children (ordered by created_at,id).
func (q *taskQuery) TaskChildren(taskID string) ([]*httpsrv.OrderedMap, error) {
	ctx, cancel := readCtx()
	defer cancel()
	items, err := q.store().Children(ctx, taskID)
	if err != nil {
		return nil, err
	}
	ordered, _ := q.orderedTasks(ctx, mapsToIDs(items))
	out := make([]*httpsrv.OrderedMap, 0, len(items))
	for _, item := range items {
		if obj := ordered[rawID(item)]; obj != nil {
			out = append(out, obj)
			continue
		}
		converted, _ := orderedValue(item).(*httpsrv.OrderedMap)
		if converted == nil {
			converted = httpsrv.NewOrderedMap()
		}
		out = append(out, converted)
	}
	return out, nil
}

// taskRecord returns tasks.payload merged with tasks.summary in Python's
// payload | summary order (existing keys keep their payload position).
func (q *taskQuery) taskRecord(ctx context.Context, taskID string) (*httpsrv.OrderedMap, bool) {
	db := q.store().DB()
	if db == nil {
		return nil, false
	}
	var payloadText, summaryText sql.NullString
	err := db.QueryRowContext(ctx, "SELECT payload, summary FROM tasks WHERE id=?", taskID).Scan(&payloadText, &summaryText)
	if err != nil {
		return nil, false
	}
	out := httpsrv.NewOrderedMap()
	for _, text := range []string{payloadText.String, summaryText.String} {
		if strings.TrimSpace(text) == "" {
			continue
		}
		parsed, err := pyjson.ParseJSON([]byte(text))
		if err != nil {
			continue
		}
		obj, ok := parsed.(*pyjson.OrderedMap)
		if !ok {
			continue
		}
		for _, key := range obj.Keys() {
			value, _ := obj.Get(key)
			out.Set(key, value)
		}
	}
	if out.Len() == 0 {
		return nil, false
	}
	return out, true
}

// catalogDetail mirrors task_store.catalog_detail (payload | summary).
func (q *taskQuery) catalogDetail(ctx context.Context, taskID string) (*httpsrv.OrderedMap, bool) {
	db := q.store().DB()
	if db == nil {
		return nil, false
	}
	var summaryText, payloadText string
	err := db.QueryRowContext(ctx, "SELECT summary, payload FROM library_films WHERE id=?", taskID).Scan(&summaryText, &payloadText)
	if err != nil {
		return nil, false
	}
	out := httpsrv.NewOrderedMap()
	for _, text := range []string{payloadText, summaryText} {
		parsed, err := pyjson.ParseJSON([]byte(text))
		if err != nil {
			continue
		}
		obj, ok := parsed.(*pyjson.OrderedMap)
		if !ok {
			continue
		}
		for _, key := range obj.Keys() {
			value, _ := obj.Get(key)
			out.Set(key, value)
		}
	}
	if out.Len() == 0 {
		return nil, false
	}
	return out, true
}

// catalogAddedAt mirrors task_store.catalog_added_at.
func (q *taskQuery) catalogAddedAt(ctx context.Context, taskID string) string {
	db := q.store().DB()
	if db == nil {
		return ""
	}
	var summaryText string
	if err := db.QueryRowContext(ctx, "SELECT summary FROM library_films WHERE id=?", taskID).Scan(&summaryText); err != nil {
		return ""
	}
	obj, err := orderedObject(summaryText)
	if err != nil {
		return ""
	}
	return obj.String("added_at")
}

func mapsToIDs(items []map[string]any) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		if id := rawID(item); id != "" {
			out = append(out, id)
		}
	}
	return out
}

func rawID(item map[string]any) string {
	value, ok := item["id"]
	if !ok || value == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(value))
}

// ---------------------------------------------------------------------------
// media-* task repository wrapper (B4a CatalogTask -> artwork/fnosdb)
// ---------------------------------------------------------------------------

// taskRepo is the artwork.TaskRepository / fnosdb.TaskRepository adapter: it
// delegates to the A2 TaskStore and falls back to the media-server catalog for
// "media-..." film ids (media.catalog_task), so cover editing, playback and the
// fnOS poster routes resolve media-server films too.
type taskRepo struct {
	app *App
}

func (a *App) taskRepo() *taskRepo { return &taskRepo{app: a} }

// mediaCatalogTask converts the media-server ordered record into the plain map
// shape the artwork/fnosdb helpers read (tasks.MapValue / pyStr).
func (t *taskRepo) mediaCatalogTask(filmID string) (map[string]any, bool) {
	if t.app.MediaServers == nil || !strings.HasPrefix(filmID, "media-") {
		return nil, false
	}
	item := t.app.MediaServers.CatalogTask(filmID)
	if item == nil {
		return nil, false
	}
	raw := pyjson.Dump(item)
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, false
	}
	return out, true
}

func (t *taskRepo) Record(ctx context.Context, id string, logs bool) (tasks.Task, error) {
	if record, err := t.app.Tasks.Record(ctx, id, logs); err != nil || record != nil {
		return record, err
	}
	if item, ok := t.mediaCatalogTask(id); ok {
		return tasks.Task(item), nil
	}
	return nil, nil
}

func (t *taskRepo) Upsert(ctx context.Context, task tasks.Task) error {
	return t.app.Tasks.Upsert(ctx, task)
}

func (t *taskRepo) Catalog(ctx context.Context) (map[string]any, error) {
	return t.app.Tasks.Catalog(ctx)
}

func (t *taskRepo) CatalogDetail(ctx context.Context, filmID string) (map[string]any, error) {
	if item, ok := t.mediaCatalogTask(filmID); ok {
		return item, nil
	}
	return t.app.Tasks.CatalogDetail(ctx, filmID)
}

func (t *taskRepo) CatalogArtworkRecord(ctx context.Context, filmID string) (map[string]any, error) {
	if item, ok := t.mediaCatalogTask(filmID); ok {
		return item, nil
	}
	return t.app.Tasks.CatalogArtworkRecord(ctx, filmID)
}

func (t *taskRepo) CatalogDiscoveryMany(ctx context.Context, items []map[string]any) (int, error) {
	return t.app.Tasks.CatalogDiscoveryMany(ctx, items)
}

func (t *taskRepo) UpdateFanartCount(ctx context.Context, filmID string, count int) error {
	return t.app.Tasks.UpdateFanartCount(ctx, filmID, count)
}

func (t *taskRepo) ArtworkVersion(ctx context.Context, filmID string) string {
	return t.app.Tasks.ArtworkVersion(ctx, filmID)
}

func (t *taskRepo) TouchArtworkVersion(ctx context.Context, filmID string) error {
	return t.app.Tasks.TouchArtworkVersion(ctx, filmID)
}

func (t *taskRepo) DeleteCatalogEntries(ctx context.Context, ids []string) (int, error) {
	return t.app.Tasks.DeleteCatalogEntries(ctx, ids)
}

// StoreRevision exposes the TaskStore write counter so artwork read-only memos
// (259 M-3) invalidate immediately on a task write/edit/delete.
func (t *taskRepo) StoreRevision() uint64 {
	if t == nil || t.app == nil || t.app.Tasks == nil {
		return 0
	}
	return t.app.Tasks.StoreRevision()
}

// ResolveLinkedFilm / BackfillTaskLibraryID / ReassignLibraryID expose the
// shared auxiliary-task → existing film record resolver to the artwork
// service (detail artwork/preview, cover edit, library repair).
func (t *taskRepo) ResolveLinkedFilm(ctx context.Context, task map[string]any) (*tasks.LinkedFilm, string) {
	return t.app.Tasks.ResolveLinkedFilm(ctx, task)
}

func (t *taskRepo) BackfillTaskLibraryID(ctx context.Context, taskID, filmID string) error {
	return t.app.Tasks.BackfillTaskLibraryID(ctx, taskID, filmID)
}

func (t *taskRepo) ReassignLibraryID(ctx context.Context, oldID, newID string) (int, error) {
	return t.app.Tasks.ReassignLibraryID(ctx, oldID, newID)
}
