package artwork

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"javsp-go/internal/httpsrv"
)

// editableMetadataKeys mirrors tasks._EDITABLE_METADATA_KEYS.
var editableMetadataKeys = []string{"dvdid", "title", "actress", "director", "producer", "publisher", "publish_date", "plot"}

func editableMetadataSet() map[string]bool {
	out := map[string]bool{}
	for _, key := range editableMetadataKeys {
		out[key] = true
	}
	return out
}

// updateTaskMetadata mirrors tasks.update_task_metadata.
func (s *Service) updateTaskMetadata(ctx context.Context, taskID string, values map[string]any, applyToFolder bool) (*httpsrv.OrderedMap, error) {
	s.taskMu.Lock()
	defer s.taskMu.Unlock()
	task, err := s.getTaskRecord(ctx, taskID, true)
	if err != nil {
		return nil, nil
	}
	catalogRecord := false
	if task == nil && s.deps.Tasks != nil {
		if detail, detailErr := s.deps.Tasks.CatalogDetail(ctx, taskID); detailErr == nil && detail != nil {
			task = detail
			catalogRecord = true
		}
	}
	if task == nil {
		return nil, nil
	}
	status := stringOf(task["status"])
	if status == "queued" || status == "running" {
		return nil, nil
	}
	existing := deepCopyMap(mapValue(task, "metadata_override"))
	if existing == nil {
		existing = map[string]any{}
	}
	metadata := existing
	before := manualTaskMetadata(task)
	previous := map[string]string{
		"title": effectiveManualValue(task, before, "title"),
		"plot":  effectiveManualValue(task, before, "plot"),
	}
	manualChanges := map[string]any{}
	editable := editableMetadataSet()
	for _, key := range editableMetadataKeys {
		value, supplied := values[key]
		if !supplied || !editable[key] {
			continue
		}
		if key == "actress" {
			var cleaned []any
			for _, item := range asList(value) {
				text := strings.TrimSpace(stringOf(item))
				if text != "" {
					cleaned = append(cleaned, text)
				}
			}
			if cleaned == nil {
				cleaned = []any{}
			}
			metadata[key] = cleaned
		} else {
			metadata[key] = strings.TrimSpace(stringOf(value))
		}
		if prev, ok := previous[key]; ok && stringOf(metadata[key]) != prev {
			manualChanges[key] = metadata[key]
		}
	}
	task["metadata_override"] = metadata
	nfoPath := ""
	if applyToFolder {
		// Only fields owned by the override are rewritten; untouched tags in
		// the existing NFO (actors, plot, uniqueid, ...) are preserved.
		path, writeErr := writeMetadataNFO(task, metadata)
		if writeErr != nil {
			return nil, fail(500, "NFO 写入失败："+writeErr.Error())
		}
		nfoPath = path
	}
	line := "已手动更新影片资料"
	if nfoPath != "" {
		line += "并同步 NFO：" + nfoPath
	}
	if catalogRecord {
		progress := nestedMap(task, "progress", true)
		progressMetadata := nestedMap(progress, "metadata", true)
		for key, value := range metadata {
			progressMetadata[key] = deepCopyValue(value)
		}
		if title, ok := metadata["title"]; ok {
			task["title"] = stringOf(title)
			task["name"] = stringOf(title)
		}
		task["updated_at"] = nowISO()
		if s.deps.Tasks != nil {
			if _, err := s.deps.Tasks.CatalogDiscoveryMany(ctx, []map[string]any{task}); err != nil {
				return nil, fail(500, "影片记录保存失败："+err.Error())
			}
		}
	} else {
		appendTaskLog(task, line)
		if err := s.persistTask(ctx, task); err != nil {
			return nil, fail(500, "影片记录保存失败："+err.Error())
		}
	}
	s.rememberManualCopy(task, manualChanges)
	return httpsrv.NewOrderedMap().Set("metadata", metadata).Set("nfo_path", nfoPath), nil
}

func (s *Service) writeCopyNFOForTask(task map[string]any, values map[string]string, dvdid string) (string, string) {
	imageSave := ""
	if output := mapValue(task, "image_output"); output != nil {
		imageSave = trimmed(output["save_dir"])
	}
	progressSave := ""
	if progress := mapValue(task, "progress"); progress != nil {
		if output := mapValue(progress, "output"); output != nil {
			progressSave = trimmed(output["save_dir"])
		}
	}
	inputDir := trimmed(task["input_directory"])
	if imageSave == "" && progressSave == "" && inputDir == "" {
		return "", "影片记录缺少本地目录，未写入 NFO"
	}
	path, ok := selectTaskNFOPath(task)
	if !ok {
		return "", "目录中存在多个 NFO，无法确定与当前影片绑定的文件"
	}
	if problem := validateTaskNFOTarget(task, path, dvdid); problem != "" {
		return path, problem
	}
	if err := writeCopyNFO(path, values, dvdid); err != nil {
		return path, formatNFOError(err)
	}
	return path, ""
}

// updateTaskCopy mirrors tasks.update_task_copy.
func (s *Service) updateTaskCopy(ctx context.Context, taskID string, values map[string]string) (*httpsrv.OrderedMap, error) {
	s.taskMu.Lock()
	defer s.taskMu.Unlock()
	task, err := s.getTaskRecord(ctx, taskID, true)
	if err != nil || task == nil {
		return nil, nil
	}
	status := stringOf(task["status"])
	if status == "queued" || status == "running" {
		return nil, nil
	}
	plot := values["plot"]
	if strings.TrimSpace(plot) == "" {
		return nil, fail(400, "请选择要保存的简介")
	}
	plot = strings.TrimSpace(plot)
	metadata := deepCopyMap(mapValue(task, "metadata_override"))
	if metadata == nil {
		metadata = map[string]any{}
	}
	metadata["plot"] = plot
	task["metadata_override"] = metadata
	dvdid := stringOf(metadata["dvdid"])
	if dvdid == "" {
		dvdid = stringOf(manualTaskMetadata(task)["dvdid"])
	}
	nfoValues := map[string]string{"plot": plot}
	if original, ok := values["original_plot"]; ok && strings.TrimSpace(original) != "" {
		nfoValues["originalplot"] = strings.TrimSpace(original)
	}
	nfoPath, nfoError := s.writeCopyNFOForTask(task, nfoValues, dvdid)
	line := "已保存影片简介"
	if nfoPath != "" && nfoError == "" {
		line += "，NFO：" + nfoPath
	}
	appendTaskLog(task, line)
	if nfoError != "" {
		appendTaskLog(task, "简介已保存，NFO 未更新："+nfoError)
	}
	if err := s.persistTask(ctx, task); err != nil {
		return nil, fail(500, "影片记录保存失败："+err.Error())
	}
	s.rememberManualCopy(task, map[string]any{"plot": plot})
	return httpsrv.NewOrderedMap().
		Set("metadata", httpsrv.NewOrderedMap().Set("plot", metadata["plot"])).
		Set("nfo_path", nfoPath).
		Set("nfo_error", nfoError), nil
}

// updateCatalogCopy mirrors task_store.update_catalog_copy. When the
// coordinator passes tasks.db it uses the exact SQL; otherwise it persists the
// merged catalog record through CatalogDiscoveryMany.
func (s *Service) updateCatalogCopy(ctx context.Context, filmID string, values map[string]string, manualFlag ...bool) (map[string]any, error) {
	manual := true
	if len(manualFlag) > 0 {
		manual = manualFlag[0]
	}
	if s.deps.DB != nil {
		return s.updateCatalogCopySQL(ctx, filmID, values, manual)
	}
	record := s.getFilmDetail(ctx, filmID)
	if record == nil {
		return nil, nil
	}
	progress := nestedMap(record, "progress", true)
	metadata := nestedMap(progress, "metadata", true)
	override := deepCopyMap(mapValue(record, "metadata_override"))
	if override == nil {
		override = map[string]any{}
	}
	for _, key := range []string{"title", "plot"} {
		value, ok := values[key]
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		metadata[key] = value
		if manual {
			override[key] = value
		}
		if key == "title" {
			record["title"] = value
			record["name"] = value
		}
	}
	if manual {
		record["metadata_override"] = override
	}
	record["updated_at"] = nowISO()
	if s.deps.Tasks != nil {
		if _, err := s.deps.Tasks.CatalogDiscoveryMany(ctx, []map[string]any{record}); err != nil {
			return nil, err
		}
	}
	s.invalidateRecordMemo(filmID)
	return map[string]any{"id": filmID, "summary": record, "payload": record}, nil
}

func (s *Service) updateCatalogCopySQL(ctx context.Context, filmID string, values map[string]string, manualFlag ...bool) (map[string]any, error) {
	manual := true
	if len(manualFlag) > 0 {
		manual = manualFlag[0]
	}
	tx, err := s.deps.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var summaryText, payloadText sql.NullString
	err = tx.QueryRowContext(ctx, "SELECT summary, payload FROM library_films WHERE id=?", filmID).Scan(&summaryText, &payloadText)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	summary := decodeJSONMap(summaryText.String)
	payload := decodeJSONMap(payloadText.String)
	progress := nestedMap(summary, "progress", true)
	metadata := nestedMap(progress, "metadata", true)
	override := deepCopyMap(mapValue(summary, "metadata_override"))
	if override == nil {
		override = map[string]any{}
	}
	for _, key := range []string{"title", "plot"} {
		value, ok := values[key]
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		metadata[key] = value
		if manual {
			override[key] = value
		}
		if key == "title" {
			summary["title"] = value
			summary["name"] = value
		}
	}
	if manual {
		summary["metadata_override"] = override
		payloadOverride := deepCopyMap(mapValue(payload, "metadata_override"))
		if payloadOverride == nil {
			payloadOverride = map[string]any{}
		}
		for key, value := range override {
			if key == "title" || key == "plot" {
				payloadOverride[key] = value
			}
		}
		payload["metadata_override"] = payloadOverride
	}
	if payloadProgress := nestedMap(payload, "progress", false); payloadProgress != nil {
		if payloadMetadata := nestedMap(payloadProgress, "metadata", false); payloadMetadata != nil {
			for _, key := range []string{"title", "plot"} {
				if _, ok := metadata[key]; ok {
					payloadMetadata[key] = metadata[key]
				}
			}
		}
	}
	now := nowISO()
	summary["updated_at"] = now
	payload["updated_at"] = now
	summaryJSON, err := encodeJSONMap(summary)
	if err != nil {
		return nil, err
	}
	payloadJSON, err := encodeJSONMap(payload)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE library_films SET summary=?, payload=? WHERE id=?", summaryJSON, payloadJSON, filmID); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO task_store_meta VALUES(?,?)", "library_revision_v1", "0"); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE task_store_meta SET value=CAST(value AS INTEGER)+1 WHERE key=?", "library_revision_v1"); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	// This path writes library_films directly and bumps library_revision_v1
	// without going through TaskStore's write paths, so bump the in-process
	// write revision and drop/invalidate the record memo (261 L-4). The
	// revision bump makes cached entries keyed on the previous revision stale
	// immediately; the invalidation generation rejects any load that started
	// before the commit from writing its old value back afterwards.
	s.bumpStoreRevision()
	s.invalidateRecordMemo(filmID)
	return map[string]any{"id": filmID, "summary": summary, "payload": payload}, nil
}

func decodeJSONMap(text string) map[string]any {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil || out == nil {
		return map[string]any{}
	}
	return out
}

func encodeJSONMap(value map[string]any) (string, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// updateFilmCopy mirrors tasks.update_film_copy.
func (s *Service) updateFilmCopy(ctx context.Context, taskID string, values map[string]string) (*httpsrv.OrderedMap, error) {
	task, err := s.getTaskRecord(ctx, taskID, true)
	if err != nil {
		return nil, err
	}
	if task != nil {
		status := stringOf(task["status"])
		if status == "queued" || status == "running" {
			return nil, fail(400, "任务仍在运行，请等待完成后再保存文案")
		}
		result, err := s.updateTaskCopy(ctx, taskID, values)
		if err != nil {
			return nil, err
		}
		if result == nil {
			return nil, nil
		}
		metadata := manualTaskMetadata(task)
		out := httpsrv.NewOrderedMap().
			Set("target", "task").
			Set("film_id", taskID).
			Set("dvdid", stringOf(metadata["dvdid"]))
		for _, key := range result.Keys() {
			v, _ := result.Get(key)
			out.Set(key, v)
		}
		return out, nil
	}
	record := s.getFilmDetail(ctx, taskID)
	if record == nil {
		return nil, nil
	}
	status := stringOf(record["status"])
	if status == "queued" || status == "running" {
		return nil, fail(400, "影片记录仍在处理中，请等待完成后再保存文案")
	}
	metadata := deepCopyMap(mapValue(mapValue(record, "progress"), "metadata"))
	if metadata == nil {
		metadata = map[string]any{}
	}
	if override := mapValue(record, "metadata_override"); override != nil {
		for k, v := range override {
			metadata[k] = v
		}
	}
	if plot, ok := values["plot"]; ok && strings.TrimSpace(plot) != "" {
		metadata["plot"] = strings.TrimSpace(plot)
	}
	catalogValues := map[string]string{}
	if plot := stringOf(metadata["plot"]); plot != "" {
		catalogValues["plot"] = plot
	}
	updated, err := s.updateCatalogCopy(ctx, taskID, catalogValues)
	if err != nil {
		return nil, err
	}
	if updated == nil {
		return nil, nil
	}
	nfoValues := map[string]string{}
	if plot := stringOf(metadata["plot"]); plot != "" {
		nfoValues["plot"] = plot
	}
	if original, ok := values["original_plot"]; ok && strings.TrimSpace(original) != "" {
		nfoValues["originalplot"] = strings.TrimSpace(original)
	}
	nfoPath, nfoError := s.writeCopyNFOForTask(record, nfoValues, stringOf(metadata["dvdid"]))
	if plot := stringOf(metadata["plot"]); plot != "" {
		s.rememberManualCopy(record, map[string]any{"plot": plot})
	}
	metadataOut := httpsrv.NewOrderedMap()
	if plot := stringOf(metadata["plot"]); plot != "" {
		metadataOut.Set("plot", plot)
	}
	return httpsrv.NewOrderedMap().
		Set("target", "library").
		Set("film_id", taskID).
		Set("dvdid", stringOf(metadata["dvdid"])).
		Set("metadata", metadataOut).
		Set("nfo_path", nfoPath).
		Set("nfo_error", nfoError), nil
}

var _ = fmt.Sprintf
