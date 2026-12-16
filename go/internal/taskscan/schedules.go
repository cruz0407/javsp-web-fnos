package taskscan

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/httpsrv"
	"javsp-go/internal/tasks"
)

// ---------------------------------------------------------------------------
// auto-scrape schedule CRUD + manual run (server.py 2784-2925)
// ---------------------------------------------------------------------------

type scheduleBody struct {
	Name           string
	Enabled        bool
	Cron           string
	InputDirectory string
	PresetID       string
}

// pydanticBool accepts the lax bool spellings pydantic v2 accepts.
func pydanticBool(value any) (bool, bool) {
	switch v := value.(type) {
	case bool:
		return v, true
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "true", "1", "yes", "on", "y", "t":
			return true, true
		case "false", "0", "no", "off", "n", "f":
			return false, true
		}
	case float64:
		if v == 1 {
			return true, true
		}
		if v == 0 {
			return false, true
		}
	case int:
		if v == 1 {
			return true, true
		}
		if v == 0 {
			return false, true
		}
	}
	return false, false
}

func runeLen(text string) int { return len([]rune(text)) }

// parseAutoScrapeScheduleBody validates AutoScrapeScheduleBody (422 on failure).
func parseAutoScrapeScheduleBody(body map[string]any) (scheduleBody, bool) {
	out := scheduleBody{Enabled: true, PresetID: "default"}
	if raw, ok := body["name"]; ok {
		text, isStr := raw.(string)
		if !isStr || runeLen(text) > 80 {
			return out, false
		}
		out.Name = text
	}
	if raw, ok := body["enabled"]; ok {
		value, valid := pydanticBool(raw)
		if !valid {
			return out, false
		}
		out.Enabled = value
	}
	rawCron, ok := body["cron"]
	if !ok || rawCron == nil {
		return out, false
	}
	cron, isStr := rawCron.(string)
	if !isStr || runeLen(cron) < 1 || runeLen(cron) > 160 {
		return out, false
	}
	out.Cron = cron
	rawDir, ok := body["input_directory"]
	if !ok || rawDir == nil {
		return out, false
	}
	inputDirectory, isStr := rawDir.(string)
	if !isStr || runeLen(inputDirectory) < 1 || runeLen(inputDirectory) > 2048 {
		return out, false
	}
	out.InputDirectory = inputDirectory
	if raw, ok := body["preset_id"]; ok {
		text, isStr := raw.(string)
		if !isStr || runeLen(text) > 128 {
			return out, false
		}
		out.PresetID = text
	}
	return out, true
}

// validateAutoScrapeSchedule mirrors server._validate_auto_scrape_schedule.
func (s *Service) validateAutoScrapeSchedule(body scheduleBody) (cron, inputDirectory, presetID, detail string) {
	cron = strings.TrimSpace(body.Cron)
	inputDirectory = strings.TrimSpace(body.InputDirectory)
	presetID = strings.TrimSpace(body.PresetID)
	if presetID == "" {
		presetID = "default"
	}
	if err := tasks.ValidateAutoScrapeCron(cron); err != nil {
		return "", "", "", tasks.AutoScrapeCronMessage
	}
	path := tasks.AbsPath(inputDirectory)
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		return "", "", "", "自动刮削目录不存在或不是文件夹"
	}
	if !s.presetExists(presetID) {
		return "", "", "", "指定的刮削预设不存在"
	}
	return cron, path, presetID, ""
}

// listSchedules mirrors storage.list_auto_scrape_schedules.
func (s *Service) listSchedules() ([]*tasks.AutoScrapeSchedule, error) {
	schedules, err := s.data.ListAutoScrapeSchedules()
	if err != nil {
		return nil, err
	}
	if schedules == nil {
		schedules = []*tasks.AutoScrapeSchedule{}
	}
	return schedules, nil
}

// scheduleRuns converts a schedule's recorded runs to ordered run objects.
func scheduleRunObjects(schedule *tasks.AutoScrapeSchedule) []*httpsrv.OrderedMap {
	out := make([]*httpsrv.OrderedMap, 0, len(schedule.Runs))
	for _, run := range schedule.Runs {
		out = append(out, httpsrv.NewOrderedMap().
			Set("id", run.ID).
			Set("started_at", run.StartedAt).
			Set("result", run.Result).
			Set("task_ids", toAnyStrings(run.TaskIDs)))
	}
	return out
}

// runCounts mirrors task_store.run_counts: adds a status counts object to each
// run (cancelled counted as failed).
func (s *Service) runCounts(ctx context.Context, runs []*httpsrv.OrderedMap) ([]any, error) {
	counts := make([]map[string]any, len(runs))
	if s.store != nil && len(runs) > 0 {
		inputs := make([]map[string]any, len(runs))
		for i, run := range runs {
			value, _ := run.Get("task_ids")
			inputs[i] = map[string]any{"task_ids": value}
		}
		summary, err := s.store.RunSummaryCounts(ctx, inputs)
		if err != nil {
			return nil, err
		}
		for i, item := range summary {
			if i < len(counts) {
				counts[i] = tasks.MapValue(item["counts"])
			}
		}
	}
	out := make([]any, 0, len(runs))
	for i, run := range runs {
		count := counts[i]
		if count == nil {
			value, _ := run.Get("task_ids")
			total := len(tasks.ToStrings(value))
			count = map[string]any{"total": total, "succeeded": 0, "failed": 0, "running": 0, "queued": 0}
		}
		entry := run.Clone()
		entry.Set("counts", httpsrv.NewOrderedMap().
			Set("total", count["total"]).
			Set("succeeded", count["succeeded"]).
			Set("failed", count["failed"]).
			Set("running", count["running"]).
			Set("queued", count["queued"]))
		out = append(out, entry)
	}
	return out, nil
}

// publicSchedule mirrors server._public_auto_scrape_schedule.
func (s *Service) publicSchedule(ctx context.Context, schedule *tasks.AutoScrapeSchedule) (*httpsrv.OrderedMap, error) {
	runs, err := s.runCounts(ctx, scheduleRunObjects(schedule))
	if err != nil {
		return nil, err
	}
	loc := tasks.LocalNow().Location()
	out := httpsrv.NewOrderedMap().
		Set("id", schedule.ID).
		Set("name", schedule.Name).
		Set("enabled", schedule.Enabled).
		Set("cron", schedule.Cron).
		Set("input_directory", schedule.InputDirectory).
		Set("preset_id", schedule.PresetID).
		Set("created_at", schedule.CreatedAt).
		Set("updated_at", schedule.UpdatedAt).
		Set("last_run_key", schedule.LastRunKey).
		Set("last_run_at", schedule.LastRunAt).
		Set("last_result", schedule.LastResult).
		Set("runs", runs)
	next := tasks.CronNextISO(schedule.Cron, s.now(), loc)
	if next == nil {
		out.Set("next_run_at", nil)
	} else {
		out.Set("next_run_at", *next)
	}
	return out, nil
}

// activeScheduleTaskIDs mirrors tasks.active_schedule_task_ids.
func (s *Service) activeScheduleTaskIDs(ctx context.Context, scheduleID string) ([]string, error) {
	if s.store == nil {
		return nil, nil
	}
	rows, err := s.store.DB().QueryContext(ctx,
		`SELECT id FROM tasks WHERE json_extract(payload,'$.schedule_id')=?
		 AND (status IN ('queued','running') OR coalesce(json_extract(payload,'$.image_retry_running'),0)=1)`,
		scheduleID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// createTasks mirrors tasks.create_tasks (PrepareTasks + active-child filter +
// persist + enqueue). PrepareTasks validation failures surface as
// *tasks.ValueError so the auto-scrape scheduler records "执行失败：…".
func (s *Service) createTasks(ctx context.Context, inputDirectory, presetID, source, scheduleID string, skipScraped bool) ([]tasks.Task, error) {
	result, err := tasks.PrepareTasks(ctx, tasks.PrepareOptions{
		InputDirectory: inputDirectory,
		PresetID:       presetID,
		Source:         source,
		ScheduleID:     scheduleID,
		SkipScraped:    skipScraped,
		ReviewGuard:    false,
		PlanOnly:       false,
		DataDir:        s.deps.DataDir,
		VendorDir:      s.deps.VendorDir,
		Media:          s.mediaIndex(),
		Tasks:          s.store,
	})
	if err != nil {
		if tasks.IsNoScrapeTasks(err) {
			return nil, err
		}
		return nil, &tasks.ValueError{Message: err.Error()}
	}
	prepared := []tasks.Task{}
	if result != nil {
		prepared = result.Prepared
	}
	s.queueMu.Lock()
	defer s.queueMu.Unlock()
	kept, skipped, filterErr := s.filterActiveChildren(ctx, prepared)
	if filterErr != nil {
		return nil, filterErr
	}
	s.discardPrepared(skipped)
	for _, task := range kept {
		if err := s.persistTask(ctx, task); err != nil {
			return nil, err
		}
	}
	if s.manager != nil {
		for _, task := range kept {
			s.manager.Enqueue(task)
		}
	}
	return kept, nil
}

// AutoScrapeTick runs one auto-scrape scheduler cycle (tasks._auto_scrape_schedule_worker
// body: due schedules claim a minute and really create tasks via PrepareTasks).
func (s *Service) AutoScrapeTick(ctx context.Context) error {
	s.autoScrape.RunOnce(ctx)
	return nil
}

// isValueError reports whether the auto-scrape helper error is a Python
// ValueError (HTTP 400) rather than an unexpected exception (HTTP 500).
func isValueError(err error) bool {
	if err == nil {
		return false
	}
	var valueErr *tasks.ValueError
	if errors.As(err, &valueErr) {
		return true
	}
	switch err.Error() {
	case "本次定时运行已处理", "无法创建定时自动刮削运行记录":
		return true
	}
	return false
}

// ---------------------------------------------------------------------------
// route handlers
// ---------------------------------------------------------------------------

func (s *Service) handleSchedulesList(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := readCtx()
	defer cancel()
	schedules, err := s.listSchedules()
	if err != nil {
		writeDetail(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}
	out := make([]any, 0, len(schedules))
	for _, schedule := range schedules {
		item, perr := s.publicSchedule(ctx, schedule)
		if perr != nil {
			writeDetail(w, http.StatusInternalServerError, "Internal Server Error")
			return
		}
		out = append(out, item)
	}
	s.writeJSON(w, http.StatusOK, out)
}

func (s *Service) handleScheduleCreate(w http.ResponseWriter, r *http.Request) {
	body, err := decodeBodyObject(r)
	if err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	parsed, valid := parseAutoScrapeScheduleBody(body)
	if !valid {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	cron, inputDirectory, presetID, detail := s.validateAutoScrapeSchedule(parsed)
	if detail != "" {
		writeDetail(w, http.StatusBadRequest, detail)
		return
	}
	schedules, err := s.listSchedules()
	if err != nil {
		writeDetail(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}
	now := tasks.NowISO()
	name := strings.TrimSpace(parsed.Name)
	if name == "" {
		name = pyPathName(inputDirectory)
	}
	if name == inputDirectory {
		name = "自动刮削规则"
	}
	schedule := &tasks.AutoScrapeSchedule{
		ID: randomHex(12), Name: name, Enabled: parsed.Enabled, Cron: cron,
		InputDirectory: inputDirectory, PresetID: presetID,
		CreatedAt: now, UpdatedAt: now, LastRunKey: "", LastRunAt: "",
		LastResult: "尚未执行", Runs: []tasks.AutoScrapeRun{},
	}
	schedules = append(schedules, schedule)
	if err := s.data.SaveAutoScrapeSchedules(schedules); err != nil {
		writeDetail(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}
	ctx, cancel := readCtx()
	defer cancel()
	item, perr := s.publicSchedule(ctx, schedule)
	if perr != nil {
		writeDetail(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}
	s.writeJSON(w, http.StatusOK, item)
}

func (s *Service) handleScheduleUpdate(w http.ResponseWriter, r *http.Request) {
	scheduleID := r.PathValue("schedule_id")
	body, err := decodeBodyObject(r)
	if err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	parsed, valid := parseAutoScrapeScheduleBody(body)
	if !valid {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	cron, inputDirectory, presetID, detail := s.validateAutoScrapeSchedule(parsed)
	if detail != "" {
		writeDetail(w, http.StatusBadRequest, detail)
		return
	}
	schedules, err := s.listSchedules()
	if err != nil {
		writeDetail(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}
	index := -1
	var existing *tasks.AutoScrapeSchedule
	for i, schedule := range schedules {
		if schedule.ID == scheduleID {
			index = i
			existing = schedule
			break
		}
	}
	if existing == nil {
		writeDetail(w, http.StatusNotFound, "自动刮削规则不存在")
		return
	}
	name := strings.TrimSpace(parsed.Name)
	if name == "" {
		name = pyPathName(inputDirectory)
	}
	if name == inputDirectory {
		name = "自动刮削规则"
	}
	updated := *existing
	updated.Name = name
	updated.Enabled = parsed.Enabled
	updated.Cron = cron
	updated.InputDirectory = inputDirectory
	updated.PresetID = presetID
	updated.UpdatedAt = tasks.NowISO()
	schedules[index] = &updated
	if err := s.data.SaveAutoScrapeSchedules(schedules); err != nil {
		writeDetail(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}
	ctx, cancel := readCtx()
	defer cancel()
	item, perr := s.publicSchedule(ctx, &updated)
	if perr != nil {
		writeDetail(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}
	s.writeJSON(w, http.StatusOK, item)
}

func (s *Service) handleScheduleDelete(w http.ResponseWriter, r *http.Request) {
	scheduleID := r.PathValue("schedule_id")
	schedules, err := s.listSchedules()
	if err != nil {
		writeDetail(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}
	filtered := make([]*tasks.AutoScrapeSchedule, 0, len(schedules))
	for _, schedule := range schedules {
		if schedule.ID == scheduleID {
			continue
		}
		filtered = append(filtered, schedule)
	}
	if len(filtered) == len(schedules) {
		writeDetail(w, http.StatusNotFound, "自动刮削规则不存在")
		return
	}
	if err := s.data.SaveAutoScrapeSchedules(filtered); err != nil {
		writeDetail(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}
	s.writeJSON(w, http.StatusOK, httpsrv.NewOrderedMap().Set("ok", true))
}

func (s *Service) handleScheduleRun(w http.ResponseWriter, r *http.Request) {
	scheduleID := r.PathValue("schedule_id")
	schedules, err := s.listSchedules()
	if err != nil {
		writeDetail(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}
	found := false
	for _, schedule := range schedules {
		if schedule.ID == scheduleID {
			found = true
			break
		}
	}
	if !found {
		writeDetail(w, http.StatusNotFound, "自动刮削规则不存在")
		return
	}
	ctx, cancel := readCtx()
	defer cancel()
	claimed, created, runErr := s.autoScrape.RunSchedule(ctx, scheduleID, "manual-"+randomHex(32))
	if runErr != nil {
		if isValueError(runErr) {
			writeDetail(w, http.StatusBadRequest, runErr.Error())
			return
		}
		writeDetail(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}
	taskIDs := make([]any, 0, len(created))
	for _, task := range created {
		taskIDs = append(taskIDs, task.ID())
	}
	message := ""
	runKey := ""
	if claimed != nil {
		message = claimed.LastResult
		runKey = claimed.LastRunKey
	}
	skipped := len(created) == 0 && message == "上一次定时刮削尚未完成，已跳过本次运行"
	s.writeJSON(w, http.StatusAccepted, httpsrv.NewOrderedMap().
		Set("schedule_id", scheduleID).
		Set("run_id", runKey).
		Set("count", len(created)).
		Set("task_ids", taskIDs).
		Set("skipped", skipped).
		Set("message", message))
}

func (s *Service) handleScheduleRunDelete(w http.ResponseWriter, r *http.Request) {
	scheduleID := r.PathValue("schedule_id")
	runID := r.PathValue("run_id")
	deleted, err := s.data.DeleteAutoScrapeScheduleRun(scheduleID, runID)
	if err != nil {
		writeDetail(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}
	if !deleted {
		writeDetail(w, http.StatusNotFound, "运行记录不存在")
		return
	}
	s.writeJSON(w, http.StatusOK, httpsrv.NewOrderedMap().Set("ok", true))
}

// ---------------------------------------------------------------------------
// GET /api/download-auto-scrape-runs
// ---------------------------------------------------------------------------

func orderedString(entry *pyjson.OrderedMap, key string) string {
	value, ok := entry.Get(key)
	if !ok || value == nil {
		return ""
	}
	switch v := value.(type) {
	case string:
		return v
	case pyjson.Number:
		return string(v)
	default:
		return fmt.Sprint(v)
	}
}

// downloadAutoScrapeRuns mirrors server.download_auto_scrape_runs.
func (s *Service) downloadAutoScrapeRuns(ctx context.Context) ([]any, error) {
	runs := make([]*httpsrv.OrderedMap, 0)
	raw, err := s.data.ReadBytes(tasks.FileAutoScrapeHistory)
	if err == nil && len(raw) > 0 {
		if parsed, perr := pyjson.ParseJSON(raw); perr == nil {
			if obj, ok := parsed.(*pyjson.OrderedMap); ok {
				for _, runID := range obj.Keys() {
					value, _ := obj.Get(runID)
					entry, isObj := value.(*pyjson.OrderedMap)
					if !isObj {
						continue
					}
					item := entry.Clone()
					idValue := orderedString(item, "id")
					if strings.TrimSpace(idValue) == "" {
						idValue = runID
					}
					item.Set("id", idValue)
					runs = append(runs, item)
				}
			}
		}
	}
	sort.SliceStable(runs, func(i, j int) bool {
		return orderedString(runs[i], "created_at") > orderedString(runs[j], "created_at")
	})
	return s.runCounts(ctx, runs)
}

func (s *Service) handleDownloadAutoScrapeRuns(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := readCtx()
	defer cancel()
	runs, err := s.downloadAutoScrapeRuns(ctx)
	if err != nil {
		writeDetail(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}
	s.writeJSON(w, http.StatusOK, runs)
}
