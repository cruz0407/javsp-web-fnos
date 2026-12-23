package tasks

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
)

// auxiliaryFilmTaskTypes are backfill children that never own the film's
// artwork/metadata: copy (plot), actor_backfill, artwork_repair and preview.
// A gap/plan scan creates them with library_id = DiscoveryID(video) even
// though the surviving film record is usually the scrape task row (keyed by
// its task id). When the indexed- discovery duplicate is collapsed by
// /api/library/repair or never existed, the old library_id dangles and the
// task detail reported "关联影片记录已不存在" while the film record, poster and
// stills were still in library_films and on disk.
var auxiliaryFilmTaskTypes = map[string]bool{
	"copy": true, "preview": true, "artwork_repair": true, "actor_backfill": true,
}

// IsAuxiliaryTaskType reports whether taskType is one of the backfill children
// that display the associated film's existing artwork and metadata.
func IsAuxiliaryTaskType(taskType string) bool {
	return auxiliaryFilmTaskTypes[strings.TrimSpace(taskType)]
}

// LinkedFilm is the existing library_films record an auxiliary task belongs to.
type LinkedFilm struct {
	ID         string
	Record     map[string]any // payload | summary effective record
	Backfilled bool           // true when resolved via fallback (library_id was missing/stale)
}

// ResolveLinkedFilm resolves the existing film record for an auxiliary task.
// Priority: the task's library_id record when it exists; otherwise a unique
// trusted match by normalized video path (input_directory / input_files /
// file_organizer.organized_files / file_organizer.original_files), then NFO
// path, then code. Returns (nil, reason) when no record exists or the match is
// ambiguous; never guesses across distinct films.
func (s *TaskStore) ResolveLinkedFilm(ctx context.Context, task map[string]any) (*LinkedFilm, string) {
	if s == nil || task == nil {
		return nil, ""
	}
	libraryID := strings.TrimSpace(rawString(task, "library_id"))
	if libraryID != "" {
		if record, err := s.CatalogDetail(ctx, libraryID); err == nil && record != nil {
			return &LinkedFilm{ID: libraryID, Record: record}, ""
		}
	}
	currentID := strings.TrimSpace(rawString(task, "id"))
	if paths := linkedTaskPaths(task); len(paths) > 0 {
		if records, err := s.linkedCatalogCandidates(ctx, "path", paths, "", ""); err == nil && len(records) > 0 {
			if linked, reason := chooseLinkedFilm(records, currentID, libraryID); linked != nil || reason != "" {
				return linked, reason
			}
		}
	}
	if nfo := strings.TrimSpace(rawString(task, "nfo_file")); nfo != "" {
		if records, err := s.linkedCatalogCandidates(ctx, "nfo", nil, nfo, ""); err == nil && len(records) > 0 {
			if linked, reason := chooseLinkedFilm(records, currentID, libraryID); linked != nil || reason != "" {
				return linked, reason
			}
		}
	}
	if code := linkedTaskCode(task); code != "" {
		if records, err := s.linkedCatalogCandidates(ctx, "code", nil, "", code); err == nil && len(records) > 0 {
			if linked, reason := chooseLinkedFilm(records, currentID, libraryID); linked != nil || reason != "" {
				return linked, reason
			}
		}
	}
	if libraryID != "" {
		return nil, "关联影片记录已不存在"
	}
	return nil, "任务未记录关联影片标识"
}

// BackfillTaskLibraryID persists a uniquely resolved film id on the task row
// when its stored library_id is empty or stale. It never touches status,
// error, progress or images.
func (s *TaskStore) BackfillTaskLibraryID(ctx context.Context, taskID, filmID string) error {
	taskID = strings.TrimSpace(taskID)
	filmID = strings.TrimSpace(filmID)
	if s == nil || taskID == "" || filmID == "" {
		return nil
	}
	changed := false
	err := s.withImmediate(ctx, func(conn *sql.Conn) error {
		var summaryText, payloadText sql.NullString
		err := conn.QueryRowContext(ctx, "SELECT summary, payload FROM tasks WHERE id=?", taskID).Scan(&summaryText, &payloadText)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		summary := decodeLinkedJSON(summaryText.String)
		payload := decodeLinkedJSON(payloadText.String)
		if payload == nil {
			payload = map[string]any{}
		}
		current := strings.TrimSpace(rawString(payload, "library_id"))
		if summary != nil && strings.TrimSpace(rawString(summary, "library_id")) != current {
			if strings.TrimSpace(rawString(summary, "library_id")) != "" {
				current = strings.TrimSpace(rawString(summary, "library_id"))
			}
		}
		if current == filmID {
			return nil
		}
		payload["library_id"] = filmID
		if summary != nil {
			summary["library_id"] = filmID
		}
		encodedPayload, err := DumpJSON(payload)
		if err != nil {
			return err
		}
		encodedSummary := encodedPayload
		if summary != nil {
			encodedSummary, err = DumpJSON(summary)
			if err != nil {
				return err
			}
		}
		if _, err := conn.ExecContext(ctx, "UPDATE tasks SET payload=?, summary=? WHERE id=?", encodedPayload, encodedSummary, taskID); err != nil {
			return err
		}
		changed = true
		return nil
	})
	if err != nil {
		return err
	}
	if changed {
		s.bumpGeneration()
	}
	return nil
}

func decodeLinkedJSON(text string) map[string]any {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	decoded, err := jsonUnmarshalNumber([]byte(text))
	if err != nil {
		return nil
	}
	return decoded
}

// linkedTaskPaths returns the normalized video paths a task references.
func linkedTaskPaths(task map[string]any) []string {
	raw := make([]string, 0)
	organizer := MapValue(task["file_organizer"])
	if organizer != nil {
		raw = append(raw, ToStrings(organizer["organized_files"])...)
		raw = append(raw, ToStrings(organizer["original_files"])...)
	}
	raw = append(raw, ToStrings(task["input_files"])...)
	raw = append(raw, rawString(task, "input_directory"))
	seen := map[string]bool{}
	out := make([]string, 0, len(raw))
	for _, value := range raw {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if !VideoExtensions[strings.ToLower(filepath.Ext(value))] {
			// input_directory may be a folder for older tasks; still match a
			// record whose input_directory is that folder.
			if !strings.ContainsAny(value, `/\`) {
				continue
			}
		}
		key := NormalizePath(value)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, value)
	}
	return out
}

func linkedTaskCode(task map[string]any) string {
	if progress := MapValue(task["progress"]); progress != nil {
		if metadata := MapValue(progress["metadata"]); metadata != nil {
			if code := strings.ToUpper(strings.TrimSpace(rawString(metadata, "dvdid"))); code != "" {
				return code
			}
		}
	}
	return strings.ToUpper(strings.TrimSpace(rawString(task, "dvdid")))
}

// linkedCatalogCandidates queries library_films for records referencing any of
// the given normalized paths, the NFO path, or the film code.
func (s *TaskStore) linkedCatalogCandidates(ctx context.Context, mode string, paths []string, nfo, code string) ([]Task, error) {
	var clauses []string
	var args []any
	switch mode {
	case "path":
		arrayMatch := func(extract string) {
			clauses = append(clauses, "EXISTS (SELECT 1 FROM json_each(coalesce(json_extract(payload,'"+extract+"'),'[]')) WHERE lower(rtrim(replace(coalesce(value,''),'\\','/'),'/')) = ?)")
		}
		for _, path := range paths {
			key := NormalizePath(path)
			if key == "" {
				continue
			}
			clauses = append(clauses, "lower(rtrim(replace(coalesce(json_extract(payload,'$.input_directory'),''),'\\','/'),'/')) = ?")
			args = append(args, key)
			arrayMatch("$.input_files")
			args = append(args, key)
			arrayMatch("$.file_organizer.organized_files")
			args = append(args, key)
			arrayMatch("$.file_organizer.original_files")
			args = append(args, key)
		}
	case "nfo":
		key := NormalizePath(nfo)
		clauses = append(clauses, "lower(rtrim(replace(coalesce(json_extract(payload,'$.nfo_file'),''),'\\','/'),'/')) = ?")
		args = append(args, key)
		clauses = append(clauses, "EXISTS (SELECT 1 FROM json_each(coalesce(json_extract(payload,'$.file_organizer.organized_files'),'[]')) WHERE lower(rtrim(replace(coalesce(value,''),'\\','/'),'/')) = ?)")
		args = append(args, key)
	case "code":
		clauses = append(clauses, "upper(trim(coalesce(json_extract(payload,'$.progress.metadata.dvdid'), json_extract(payload,'$.dvdid'), ''))) = ?")
		args = append(args, strings.ToUpper(strings.TrimSpace(code)))
	}
	if len(clauses) == 0 {
		return nil, nil
	}
	query := `SELECT coalesce(summary,'{}'), coalesce(payload,'{}') FROM library_films WHERE ` +
		strings.Join(clauses, " OR ") + ` ORDER BY id LIMIT 200`
	var out []Task
	err := s.withRead(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var summaryText, payloadText sql.NullString
			if err := rows.Scan(&summaryText, &payloadText); err != nil {
				return err
			}
			payload := decodeLinkedJSON(payloadText.String)
			if payload == nil {
				continue
			}
			if summary := decodeLinkedJSON(summaryText.String); summary != nil {
				for field, value := range summary {
					payload[field] = value
				}
			}
			out = append(out, Task(payload))
		}
		return rows.Err()
	})
	return out, err
}

// chooseLinkedFilm filters auxiliary/self records and only accepts a single
// distinct film (duplicate records of the same concrete video collapse into
// one; two different videos with the same code are ambiguous and stay missing).
func chooseLinkedFilm(records []Task, currentID, originalLibraryID string) (*LinkedFilm, string) {
	usable := make([]Task, 0, len(records))
	for _, record := range records {
		if record == nil {
			continue
		}
		id := record.ID()
		if id == "" || id == currentID {
			continue
		}
		if IsAuxiliaryTaskType(record.String("task_type")) {
			continue
		}
		if strings.HasPrefix(id, "media-") || record.String("task_type") == "media" {
			continue
		}
		usable = append(usable, record)
	}
	if len(usable) == 0 {
		if originalLibraryID != "" {
			return nil, "关联影片记录已不存在"
		}
		return nil, "任务未记录关联影片标识"
	}
	groups := linkedFilmGroups(usable)
	if len(groups) > 1 {
		return nil, "存在多条候选影片记录，无法唯一关联"
	}
	best := usable[0]
	for _, candidate := range usable[1:] {
		if linkedDisplayOutranks(candidate, best) {
			best = candidate
		}
	}
	return &LinkedFilm{ID: best.ID(), Record: map[string]any(best), Backfilled: best.ID() != originalLibraryID}, ""
}

func linkedFilmGroups(records []Task) [][]Task {
	n := len(records)
	keys := make([]map[string]bool, n)
	for i, record := range records {
		keys[i] = linkedRecordIdentityKeys(record)
	}
	parent := make([]int, n)
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(i int) int {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}
	union := func(a, b int) {
		ra, rb := find(a), find(b)
		if ra != rb {
			parent[rb] = ra
		}
	}
	owners := map[string]int{}
	for i := range records {
		for key := range keys[i] {
			if owner, ok := owners[key]; ok {
				union(i, owner)
			} else {
				owners[key] = i
			}
		}
	}
	grouped := map[int][]Task{}
	for i, record := range records {
		root := find(i)
		grouped[root] = append(grouped[root], record)
	}
	out := make([][]Task, 0, len(grouped))
	for _, group := range grouped {
		out = append(out, group)
	}
	return out
}

func linkedRecordIdentityKeys(record Task) map[string]bool {
	keys := map[string]bool{}
	progress := MapValue(record["progress"])
	organizer := MapValue(record["file_organizer"])
	raw := make([]string, 0)
	if organizer != nil {
		raw = append(raw, ToStrings(organizer["organized_files"])...)
		raw = append(raw, ToStrings(organizer["original_files"])...)
	}
	raw = append(raw, ToStrings(record["input_files"])...)
	raw = append(raw, record.String("input_directory"))
	for _, value := range raw {
		if !VideoExtensions[strings.ToLower(filepath.Ext(value))] {
			continue
		}
		if key := NormalizePath(value); key != "" {
			keys["file:"+key] = true
		}
	}
	folder := ""
	if progress != nil {
		if output := MapValue(progress["output"]); output != nil {
			folder = NormalizePath(rawString(output, "save_dir"))
		}
	}
	code := ""
	if progress != nil {
		if metadata := MapValue(progress["metadata"]); metadata != nil {
			code = strings.ToUpper(strings.TrimSpace(rawString(metadata, "dvdid")))
		}
	}
	if code == "" {
		code = strings.ToUpper(strings.TrimSpace(record.String("dvdid")))
	}
	if folder == "" && len(keys) == 0 {
		// No concrete video; folder+code is the only identity available.
		folder = NormalizePath(record.String("input_directory"))
	}
	if folder != "" && code != "" {
		keys["film:"+folder+"|"+code] = true
	}
	if len(keys) == 0 {
		keys["id:"+record.ID()] = true
	}
	return keys
}

func linkedDisplayOutranks(candidate, current Task) bool {
	candidateAux := IsAuxiliaryTaskType(candidate.String("task_type"))
	currentAux := IsAuxiliaryTaskType(current.String("task_type"))
	if candidateAux != currentAux {
		return !candidateAux
	}
	candidateIndexed := !strings.HasPrefix(candidate.ID(), "indexed-")
	currentIndexed := !strings.HasPrefix(current.ID(), "indexed-")
	if candidateIndexed != currentIndexed {
		return candidateIndexed
	}
	candidateSucceeded := candidate.Status() == TaskSucceeded
	currentSucceeded := current.Status() == TaskSucceeded
	if candidateSucceeded != currentSucceeded {
		return candidateSucceeded
	}
	candidateCreated := candidate.String("created_at")
	currentCreated := current.String("created_at")
	if candidateCreated != currentCreated {
		return candidateCreated > currentCreated
	}
	return candidate.ID() > current.ID()
}

var linkedMetadataKeys = []string{"dvdid", "title", "actress", "director", "producer", "publisher", "publish_date", "plot", "series"}

// ApplyLinkedFilmFields fills the task's display metadata/output fields from
// the existing film record without overwriting task-specific values or manual
// overrides (metadata_override on the film always wins). It never changes
// status, error, logs or stored images.
func ApplyLinkedFilmFields(task map[string]any, linked *LinkedFilm) {
	if task == nil || linked == nil || linked.Record == nil {
		return
	}
	film := linked.Record
	filmProgress := MapValue(film["progress"])
	filmMeta := map[string]any{}
	if filmProgress != nil {
		for key, value := range MapValue(filmProgress["metadata"]) {
			filmMeta[key] = value
		}
	}
	manual := map[string]bool{}
	if override := MapValue(film["metadata_override"]); override != nil {
		for _, key := range linkedMetadataKeys {
			if value, ok := override[key]; ok {
				if key == "actress" {
					filmMeta[key] = ActorNamesAny(CleanActorNames(value))
				} else {
					filmMeta[key] = value
				}
				manual[key] = true
			}
		}
	}
	progress := MapValue(task["progress"])
	if progress == nil {
		progress = map[string]any{}
		task["progress"] = progress
	}
	meta := MapValue(progress["metadata"])
	if meta == nil {
		meta = map[string]any{}
		progress["metadata"] = meta
	}
	for _, key := range linkedMetadataKeys {
		if manual[key] {
			meta[key] = filmMeta[key]
			continue
		}
		if linkedMetaBlank(meta[key]) && !linkedMetaBlank(filmMeta[key]) {
			meta[key] = filmMeta[key]
		}
	}
	if strings.TrimSpace(rawString(task, "title")) == "" {
		if title := strings.TrimSpace(rawString(meta, "title")); title != "" {
			task["title"] = title
		}
	}
	out := MapValue(progress["output"])
	if out == nil {
		out = map[string]any{}
	}
	if strings.TrimSpace(rawString(out, "save_dir")) == "" {
		if filmProgress != nil {
			if filmOut := MapValue(filmProgress["output"]); filmOut != nil {
				if saveDir := strings.TrimSpace(rawString(filmOut, "save_dir")); saveDir != "" {
					out["save_dir"] = saveDir
				}
			}
		}
	}
	if filmProgress != nil {
		if filmOut := MapValue(filmProgress["output"]); filmOut != nil {
			for _, key := range []string{"poster_file", "fanart_file"} {
				if strings.TrimSpace(rawString(out, key)) == "" {
					if value := strings.TrimSpace(rawString(filmOut, key)); value != "" {
						out[key] = value
					}
				}
			}
		}
	}
	progress["output"] = out
}

func linkedMetaBlank(value any) bool {
	switch typed := value.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(typed) == ""
	case []any:
		return len(typed) == 0
	case []string:
		return len(typed) == 0
	}
	return false
}

// ReassignLibraryID updates auxiliary task rows whose library_id points at a
// removed duplicate film record (e.g. an indexed- record collapsed by
// /api/library/repair) so they keep the surviving record's artwork/metadata.
func (s *TaskStore) ReassignLibraryID(ctx context.Context, oldID, newID string) (int, error) {
	oldID = strings.TrimSpace(oldID)
	newID = strings.TrimSpace(newID)
	if s == nil || oldID == "" || newID == "" || oldID == newID {
		return 0, nil
	}
	changed := int64(0)
	err := s.withImmediate(ctx, func(conn *sql.Conn) error {
		res, err := conn.ExecContext(ctx, `UPDATE tasks SET
			payload=json_set(payload,'$.library_id',?),
			summary=json_set(summary,'$.library_id',?)
			WHERE json_extract(payload,'$.library_id')=? OR json_extract(summary,'$.library_id')=?`,
			newID, newID, oldID, oldID)
		if err != nil {
			return err
		}
		changed, _ = res.RowsAffected()
		return nil
	})
	if err != nil {
		return 0, err
	}
	if changed > 0 {
		s.bumpGeneration()
	}
	return int(changed), nil
}
