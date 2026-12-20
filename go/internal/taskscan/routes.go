package taskscan

import (
	"net/http"
	"strings"

	"javsp-go/internal/httpsrv"
	"javsp-go/internal/tasks"
)

// RegisterHandlers installs the scan/gap/copy/preview/artwork_repair task
// handlers on the A2 manager. It is called by RegisterRoutes when
// Deps.Manager is set; a coordinator that built the Manager separately can
// call it directly instead.
func (s *Service) RegisterHandlers(manager *tasks.Manager) {
	if manager == nil {
		return
	}
	manager.RegisterHandler("scan", s.runScan)
	manager.RegisterHandler("gap", s.runGapPlan)
	// Smart-plan children and retries (tasks._run_task): copy plots, local
	// preview.jpg, and missing-artwork repair.
	manager.RegisterHandler("copy", s.runCopyTask)
	manager.RegisterHandler("actor_backfill", s.runActorBackfillTask)
	manager.RegisterHandler("preview", s.runPreviewTask)
	manager.RegisterHandler("artwork_repair", s.runArtworkRepairTask)
}

// RegisterRoutes mounts the B1 routes on mux and registers the scan/gap task
// handlers on Deps.Manager. Each route is wrapped with Deps.Guard (the
// coordinator's frozen-route auth wrapper) when provided. The returned Service
// exposes AutoScrapeTick / UpdaterTick for the A2 scheduler and Close.
func (s *Service) RegisterRoutes(mux *http.ServeMux) {
	if mux == nil {
		return
	}
	if s.manager != nil {
		s.RegisterHandlers(s.manager)
	}
	mux.Handle("POST /api/tasks", s.guard("POST", "/api/tasks", http.HandlerFunc(s.handleStartTask)))
	mux.Handle("POST /api/tasks/plan", s.guard("POST", "/api/tasks/plan", http.HandlerFunc(s.handlePlanTask)))
	mux.Handle("POST /api/tasks/retry-batch", s.guard("POST", "/api/tasks/retry-batch", http.HandlerFunc(s.handleRetryBatch)))
	mux.Handle("POST /api/scrape-status", s.guard("POST", "/api/scrape-status", http.HandlerFunc(s.handleScrapeStatus)))

	mux.Handle("GET /api/auto-scrape-schedules", s.guard("GET", "/api/auto-scrape-schedules", http.HandlerFunc(s.handleSchedulesList)))
	mux.Handle("POST /api/auto-scrape-schedules", s.guard("POST", "/api/auto-scrape-schedules", http.HandlerFunc(s.handleScheduleCreate)))
	mux.Handle("PUT /api/auto-scrape-schedules/{schedule_id}", s.guard("PUT", "/api/auto-scrape-schedules/{schedule_id}", http.HandlerFunc(s.handleScheduleUpdate)))
	mux.Handle("DELETE /api/auto-scrape-schedules/{schedule_id}", s.guard("DELETE", "/api/auto-scrape-schedules/{schedule_id}", http.HandlerFunc(s.handleScheduleDelete)))
	mux.Handle("POST /api/auto-scrape-schedules/{schedule_id}/run", s.guard("POST", "/api/auto-scrape-schedules/{schedule_id}/run", http.HandlerFunc(s.handleScheduleRun)))
	mux.Handle("DELETE /api/auto-scrape-schedules/{schedule_id}/runs/{run_id}", s.guard("DELETE", "/api/auto-scrape-schedules/{schedule_id}/runs/{run_id}", http.HandlerFunc(s.handleScheduleRunDelete)))
	mux.Handle("GET /api/download-auto-scrape-runs", s.guard("GET", "/api/download-auto-scrape-runs", http.HandlerFunc(s.handleDownloadAutoScrapeRuns)))

	mux.Handle("GET /api/update", s.guard("GET", "/api/update", http.HandlerFunc(s.handleUpdateStatus)))
	mux.Handle("POST /api/update/check", s.guard("POST", "/api/update/check", http.HandlerFunc(s.handleUpdateCheck)))
	mux.Handle("POST /api/update/apply", s.guard("POST", "/api/update/apply", http.HandlerFunc(s.handleUpdateApply)))
	mux.Handle("PUT /api/update/settings", s.guard("PUT", "/api/update/settings", http.HandlerFunc(s.handleUpdateSettings)))
}

// RegisterRoutes builds the service and mounts every B1 route on mux.
func RegisterRoutes(mux *http.ServeMux, deps Deps) *Service {
	service := New(deps)
	service.RegisterRoutes(mux)
	return service
}

// ---------------------------------------------------------------------------
// POST /api/tasks, POST /api/tasks/plan, POST /api/tasks/retry-batch
// ---------------------------------------------------------------------------

// taskBody mirrors server.TaskBody (Pydantic validation -> 422).
type taskBody struct {
	InputDirectory string
	PresetID       string
	InputFiles     []string
	HasInputFiles  bool
	SkipScraped    bool
	Backfill       map[string]any
}

// parseTaskBody validates TaskBody; ok=false means HTTP 422.
func parseTaskBody(body map[string]any) (taskBody, bool) {
	out := taskBody{PresetID: "default", SkipScraped: true}
	rawDirectory, exists := body["input_directory"]
	if !exists {
		return out, false
	}
	inputDirectory, isStr := rawDirectory.(string)
	if !isStr || runeLen(inputDirectory) < 1 {
		return out, false
	}
	out.InputDirectory = inputDirectory
	if raw, ok := body["preset_id"]; ok {
		text, isStr := raw.(string)
		if !isStr {
			return out, false
		}
		out.PresetID = text
	}
	if raw, ok := body["input_files"]; ok && raw != nil {
		list, isList := raw.([]any)
		if !isList || len(list) < 1 || len(list) > 10000 {
			return out, false
		}
		files := make([]string, 0, len(list))
		for _, item := range list {
			text, isStr := item.(string)
			if !isStr {
				return out, false
			}
			files = append(files, text)
		}
		out.InputFiles = files
		out.HasInputFiles = true
	}
	if raw, ok := body["skip_scraped"]; ok {
		value, valid := pydanticBool(raw)
		if !valid {
			return out, false
		}
		out.SkipScraped = value
	}
	if raw, ok := body["backfill"]; ok && raw != nil {
		backfill, valid := parseBackfillMetadata(raw)
		if !valid {
			return out, false
		}
		out.Backfill = backfill
	}
	return out, true
}

func (s *Service) handleStartTask(w http.ResponseWriter, r *http.Request) {
	body, err := decodeBodyObject(r)
	if err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	parsed, valid := parseTaskBody(body)
	if !valid {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	if parsed.Backfill != nil {
		title, _ := parsed.Backfill["title"].(string)
		suffix := lowerExt(strings.TrimSpace(parsed.InputDirectory))
		if title == "" || parsed.HasInputFiles || !tasks.VideoExtensions[suffix] {
			writeDetail(w, http.StatusBadRequest, "请补全标题并选择一个 NAS 上的视频文件")
			return
		}
	}
	ctx, cancel := readCtx()
	defer cancel()
	req := scanRequest{
		InputDirectory: parsed.InputDirectory,
		PresetID:       parsed.PresetID,
		SkipScraped:    parsed.SkipScraped && parsed.Backfill == nil,
		Backfill:       parsed.Backfill,
		ReviewGuard:    true,
	}
	if parsed.HasInputFiles {
		req.InputFiles = parsed.InputFiles
	}
	task, submitErr := s.submitScan(ctx, req)
	if submitErr != nil {
		writeDetail(w, http.StatusBadRequest, submitErr.Error())
		return
	}
	s.writeJSON(w, http.StatusAccepted, httpsrv.NewOrderedMap().
		Set("tasks", []any{orderedCreatedTask(task, "reused", "stopping")}).
		Set("count", 1).
		Set("scan", true).
		Set("reused", tasks.ToBool(task["reused"])).
		Set("stopping", tasks.ToBool(task["stopping"])))
}

// lowerExt mirrors `Path(value).suffix.lower()` (leading-dot names have no suffix).
func lowerExt(value string) string {
	base := value
	if idx := strings.LastIndexAny(base, "/\\"); idx >= 0 {
		base = base[idx+1:]
	}
	idx := strings.LastIndex(base, ".")
	if idx <= 0 {
		return ""
	}
	return strings.ToLower(base[idx:])
}

func (s *Service) handlePlanTask(w http.ResponseWriter, r *http.Request) {
	body, err := decodeBodyObject(r)
	if err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	parsed, valid := parseTaskBody(body)
	if !valid {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	if parsed.Backfill != nil {
		writeDetail(w, http.StatusBadRequest, "资料回填不适用智能计划")
		return
	}
	ctx, cancel := readCtx()
	defer cancel()
	var inputFiles []string
	if parsed.HasInputFiles {
		inputFiles = parsed.InputFiles
	}
	task, planErr := s.createGapPlan(ctx, parsed.InputDirectory, parsed.PresetID, inputFiles)
	if planErr != nil {
		writeDetail(w, http.StatusBadRequest, planErr.Error())
		return
	}
	normalizeGapPlanCounts(task)
	s.writeJSON(w, http.StatusAccepted, httpsrv.NewOrderedMap().
		Set("tasks", []any{orderedCreatedTask(task, "reused")}).
		Set("count", 0).
		Set("scan", false).
		Set("plan", true).
		Set("plan_id", task.ID()).
		Set("reused", tasks.ToBool(task["reused"])))
}

func (s *Service) handleRetryBatch(w http.ResponseWriter, r *http.Request) {
	body, items, ok := httpsrv.DecodeBodyOrdered(r)
	if !ok {
		httpsrv.WriteValidationErrors(w, items)
		return
	}
	ids, errs := httpsrv.ValidateBatchIDs(body)
	if len(errs) > 0 {
		httpsrv.WriteValidationErrors(w, errs)
		return
	}
	ctx, cancel := readCtx()
	defer cancel()
	accepted, skipped, retryErr := s.retryBatch(ctx, ids)
	if retryErr != nil {
		writeDetail(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}
	tasksOut := make([]any, 0, len(accepted))
	for _, task := range accepted {
		tasksOut = append(tasksOut, task)
	}
	s.writeJSON(w, http.StatusAccepted, httpsrv.NewOrderedMap().
		Set("tasks", tasksOut).
		Set("count", len(tasksOut)).
		Set("scan", true).
		Set("skipped", skipped))
}
