package taskscan

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"javsp-go/internal/tasks"
)

// planScope mirrors tasks._plan_scope.
func planScope(inputDirectory, presetID string, inputFiles []string) string {
	if len(inputFiles) > 0 {
		keys := make([]string, 0, len(inputFiles))
		set := map[string]struct{}{}
		for _, p := range inputFiles {
			set[tasks.PathKey(p)] = struct{}{}
		}
		for key := range set {
			keys = append(keys, key)
		}
		sortStrings(keys)
		return "files:" + presetID + ":" + strings.Join(keys, "\x00")
	}
	return "path:" + presetID + ":" + tasks.PathKey(inputDirectory)
}

// createGapPlan mirrors tasks.create_gap_plan: persist a background smart plan.
func (s *Service) createGapPlan(ctx context.Context, inputDirectory, presetID string, inputFiles []string) (tasks.Task, error) {
	s.queueMu.Lock()
	defer s.queueMu.Unlock()
	return s.createGapPlanLocked(ctx, inputDirectory, presetID, inputFiles)
}

// createGapPlanLocked is createGapPlan for callers already holding queueMu.
func (s *Service) createGapPlanLocked(ctx context.Context, inputDirectory, presetID string, inputFiles []string) (tasks.Task, error) {
	rawPaths := inputFiles
	if inputFiles == nil {
		rawPaths = []string{inputDirectory}
	}
	if len(rawPaths) == 0 {
		return nil, errors.New("请选择目录或视频文件")
	}
	for _, p := range rawPaths {
		if strings.TrimSpace(p) == "" || strings.ContainsRune(p, 0) {
			return nil, errors.New("请选择目录或视频文件")
		}
	}
	paths := dedupeAbs(rawPaths)
	directory := paths[0]
	if strings.TrimSpace(presetID) == "" {
		presetID = "default"
	}
	scope := planScope(directory, presetID, inputFiles)

	actives, err := s.activeRecords(ctx)
	if err != nil {
		return nil, err
	}
	for _, active := range actives {
		if rawString(active, "task_type") != "gap" || active["gap_plan"] == nil {
			continue
		}
		status := rawString(active, "status")
		if status != tasks.TaskQueued && status != tasks.TaskRunning {
			continue
		}
		if planScope(rawString(active, "input_directory"), rawString(active, "preset_id"), tasks.ToStrings(active["input_files"])) != scope {
			continue
		}
		out := tasks.Task(cloneMap(active))
		out["reused"] = true
		return out, nil
	}
	snapshot, err := tasks.LoadPresetConfigData(s.deps.DataDir, s.deps.VendorDir, presetID)
	if err != nil {
		return nil, err
	}
	planID := randomHex(12)
	name := "智能补漏：" + pyPathName(directory)
	var inputFilesValue any
	if inputFiles != nil {
		inputFilesValue = toAnyStrings(paths)
	}
	task := tasks.Task{
		"id": planID, "task_type": "gap", "name": name, "file_name": name,
		"size_bytes": 0, "input_directory": directory, "input_files": inputFilesValue,
		"status": tasks.TaskQueued, "created_at": tasks.NowISO(),
		"started_at": nil, "finished_at": nil, "error": nil,
		"batch_id": planID, "task_concurrency": 1,
		"source": "manual", "schedule_id": nil,
		"preset_id": presetID, "preset_name": snapshot.PresetName(presetID),
		"gap_plan": map[string]any{
			"phase": "queued", "message": "已排队，等待后台只读检查本地资料",
			"checked": 0, "total": 0, "items_total": 0, "items": []any{},
			"counts": map[string]any{}, "gap_counts": map[string]any{}, "gap_total": 0,
			"created": 0, "skipped_complete": 0, "skipped_attention": 0,
			"skipped_active": 0, "failed": 0, "failures": []any{},
		},
		"log_tail": []string{"智能计划已排队：" + directory},
	}
	if err := s.persistTask(ctx, task); err != nil {
		return nil, err
	}
	if s.manager != nil {
		s.manager.Enqueue(task)
	}
	out := task.Clone()
	out["reused"] = false
	return out, nil
}

// normalizeGapPlanCounts keeps the gap_plan counters as ints (D5). A reused
// plan is read back from tasks.db where JSON numbers arrive as float64; Python
// keeps these counters as ints, so whole floats are narrowed back to int before
// the response is serialised (otherwise pyjson renders 0.0 instead of 0).
func normalizeGapPlanCounts(task tasks.Task) {
	plan, ok := task["gap_plan"].(map[string]any)
	if !ok {
		return
	}
	for _, key := range []string{"checked", "total", "items_total", "gap_total", "created", "skipped_complete", "skipped_attention", "skipped_active", "failed"} {
		if f, ok := plan[key].(float64); ok && f == float64(int64(f)) {
			plan[key] = int(f)
		}
	}
	for _, key := range []string{"counts", "gap_counts"} {
		if counts, ok := plan[key].(map[string]any); ok {
			for name, value := range counts {
				if f, ok := value.(float64); ok && f == float64(int64(f)) {
					counts[name] = int(f)
				}
			}
		}
	}
}

// planItems mirrors tasks._plan_items.
func planItems(decisions []tasks.Decision) []any {
	items := make([]any, 0, len(decisions))
	for _, decision := range decisions {
		d := map[string]any(decision)
		state := rawString(d, "state")
		if state == "" {
			state = "review"
		}
		submit := state == "new" || state == "copy" || state == "repair" || state == "preview" || state == "actors"
		items = append(items, map[string]any{
			"path":            rawString(d, "path"),
			"name":            rawString(d, "name"),
			"files":           anySliceOrEmpty(d["files"]),
			"state":           state,
			"label":           rawString(d, "label"),
			"reason":          rawString(d, "reason"),
			"gaps":            anySliceOrEmpty(d["gaps"]),
			"actions":         anySliceOrEmpty(d["actions"]),
			"missing_kinds":   anySliceOrEmpty(d["missing_kinds"]),
			"availability":    valueOrEmptyMap(d["availability"]),
			"preview_missing": tasks.ToBool(d["preview_missing"]),
			"preview_reason":  rawString(d, "preview_reason"),
			"readonly":        tasks.ToBool(d["readonly"]),
			"manual_plot":     tasks.ToBool(d["manual_plot"]),
			"manual_title":    tasks.ToBool(d["manual_title"]),
			"submit":          submit,
		})
	}
	return items
}

// planSummaryMap mirrors tasks._plan_summary.
func planSummaryMap(decisions []tasks.Decision) map[string]any {
	states := map[string]int{}
	gapCounts := map[string]int{}
	gapTotal := 0
	for _, decision := range decisions {
		d := map[string]any(decision)
		states[rawString(d, "state")]++
		gaps := tasks.ToStrings(d["gaps"])
		for _, gap := range gaps {
			gapCounts[gap]++
		}
		gapTotal += len(gaps)
	}
	items := planItems(decisions)
	if len(items) > 200 {
		items = items[:200]
	}
	return map[string]any{
		"checked": len(decisions), "items_total": len(decisions), "items": items,
		"counts": toAnyIntMap(states), "gap_counts": toAnyIntMap(gapCounts),
		"gap_total":         gapTotal,
		"skipped_complete":  states["complete"],
		"skipped_attention": states["review"] + states["deferred"],
	}
}

// gapBatchPayload mirrors tasks._gap_batch_payload.
func gapBatchPayload(decisions []tasks.Decision, created, skippedActive int, failures []map[string]any) (map[string]any, string) {
	states := map[string]int{}
	gapCounts := map[string]int{}
	gapTotal := 0
	for _, decision := range decisions {
		d := map[string]any(decision)
		states[rawString(d, "state")]++
		gaps := tasks.ToStrings(d["gaps"])
		for _, gap := range gaps {
			gapCounts[gap]++
		}
		gapTotal += len(gaps)
	}
	skippedComplete := states["complete"]
	skippedAttention := states["review"] + states["deferred"]
	message := fmt.Sprintf("本地缺口计划完成：检查 %d 部，发现 %d 项缺口；直接创建 %d 个修复子任务，跳过完整片 %d 部。",
		len(decisions), gapTotal, created, skippedComplete)
	if skippedAttention > 0 {
		message += fmt.Sprintf("另有 %d 部需人工检查，未创建任务。", skippedAttention)
	}
	if skippedActive > 0 {
		message += fmt.Sprintf("跳过 %d 个正在处理的影片。", skippedActive)
	}
	if len(failures) > 0 {
		message += fmt.Sprintf(" %d 项无法创建任务。", len(failures))
	}
	payload := map[string]any{
		"total_films": len(decisions), "gap_total": gapTotal,
		"gap_counts": toAnyIntMap(gapCounts), "created_tasks": created,
		"skipped_complete": skippedComplete, "skipped_attention": skippedAttention,
		"skipped_active": skippedActive, "failed": len(failures),
		"failures": failureList(failures, 50), "message": message,
	}
	return payload, message
}

func failureList(failures []map[string]any, limit int) []any {
	out := make([]any, 0, len(failures))
	for index, item := range failures {
		if index >= limit {
			break
		}
		out = append(out, item)
	}
	return out
}

// failGapPlan mirrors tasks._fail_gap_plan.
func (s *Service) failGapPlan(ctx context.Context, task tasks.Task, plan map[string]any, message string) error {
	if s.scanCancelled(ctx, task.ID()) {
		return nil
	}
	task["status"] = tasks.TaskFailed
	task["finished_at"] = tasks.NowISO()
	task["error"] = message
	plan["phase"] = "done"
	plan["message"] = message
	logs := append(tasks.ToStrings(task["log_tail"]), message)
	task["log_tail"] = tasks.TailLogs(tasks.CleanLogLines(logs), maxLogLines)
	if err := s.persistTask(ctx, task); err != nil {
		return err
	}
	return nil
}

// valueOrEmptyMap mirrors tasks.valueOrEmptyMap.
func valueOrEmptyMap(v any) map[string]any {
	if m := tasks.MapValue(v); m != nil {
		return m
	}
	return map[string]any{}
}

// extraFanartsEnabled mirrors incremental.extraFanartsEnabled.
func extraFanartsEnabled(config map[string]any) bool {
	if config == nil {
		return true
	}
	summarizer := tasks.MapValue(config["summarizer"])
	if summarizer == nil {
		return true
	}
	extra := tasks.MapValue(summarizer["extra_fanarts"])
	if extra == nil {
		return true
	}
	if value, ok := extra["enabled"]; ok && value != nil {
		return tasks.ToBool(value)
	}
	return true
}

// translatorEngines mirrors tasks._config translator engines resolution.
func translatorEngines(config map[string]any) []any {
	if config == nil {
		return []any{}
	}
	translator := tasks.MapValue(config["translator"])
	if translator == nil {
		return []any{}
	}
	if engines, ok := translator["translation_engines"]; ok && engines != nil {
		if list, ok := engines.([]any); ok && len(list) > 0 {
			return list
		}
		if list, ok := engines.([]string); ok && len(list) > 0 {
			out := make([]any, len(list))
			for i, v := range list {
				out[i] = v
			}
			return out
		}
	}
	if engine := tasks.MapValue(translator["engine"]); engine != nil && rawString(engine, "name") != "" {
		return []any{engine}
	}
	return []any{}
}

// totalFileSize sums regular file sizes (directories contribute 0).
func totalFileSize(paths []string) int64 {
	var total int64
	for _, p := range paths {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			total += info.Size()
		}
	}
	return total
}

// makeCopyTask mirrors tasks._make_copy_task / tasks.newCopyTask.
func (s *Service) makeCopyTask(paths []string, decision tasks.Decision, presetID string, snapshot *tasks.PresetSnapshot, batchID string) tasks.Task {
	d := map[string]any(decision)
	video := paths[0]
	fileName := filepath.Base(video)
	config := snapshot.Config
	copywriting := tasks.MapValue(config["copywriting"])
	nfoNumber := rawString(d, "nfo_number")
	identityValue := rawString(d, "identity")
	dvdid := tasks.CopyCodeFor(nfoNumber, fileName)
	if dvdid == "" {
		dvdid = tasks.CopyCodeFor(identityValue, fileName)
	}
	return tasks.Task{
		"id": randomHex(12), "task_type": "copy", "name": "补简介：" + fileName, "file_name": fileName,
		"size_bytes": totalFileSize(paths), "input_directory": video, "input_files": toAnyStrings(paths),
		"status": tasks.TaskQueued, "created_at": tasks.NowISO(), "started_at": nil, "finished_at": nil,
		"error": nil, "batch_id": batchID, "task_concurrency": 1,
		"source": "manual", "schedule_id": nil,
		"preset_id": presetID, "preset_name": snapshot.PresetName(presetID),
		"copywriting_enabled":   true,
		"copywriting_translate": copywriting != nil && tasks.ToBool(copywriting["translate"]),
		"copy_crawlers":         toAnyStrings(tasks.CopyCrawlerNames(config)),
		"translation_engines":   translatorEngines(config),
		"network":               valueOrEmptyMap(config["network"]),
		"nfo_file":              rawString(d, "nfo"),
		"dvdid":                 dvdid,
		"title":                 rawString(d, "nfo_title"),
		"library_id":            tasks.DiscoveryID(video),
		"preview_gap":           tasks.ToBool(d["preview_missing"]),
		"preview_reason":        rawString(d, "preview_reason"),
		"log_tail":              []string{"任务已排队：补抓简介 " + fileName + "：" + tasks.CopySourceSummary(config)},
	}
}

// makeActorBackfillTask mirrors tasks.newActorBackfillTask (#215): one child
// that only fetches verified actress names for an otherwise complete film
// whose NFO has no <actor> tag. It never rescrapes, renames or moves files.
func (s *Service) makeActorBackfillTask(paths []string, decision tasks.Decision, presetID string, snapshot *tasks.PresetSnapshot, batchID string) tasks.Task {
	d := map[string]any(decision)
	video := paths[0]
	fileName := filepath.Base(video)
	config := snapshot.Config
	nfoNumber := rawString(d, "nfo_number")
	identityValue := rawString(d, "identity")
	dvdid := tasks.CopyCodeFor(nfoNumber, fileName)
	if dvdid == "" {
		dvdid = tasks.CopyCodeFor(identityValue, fileName)
	}
	reason := tasks.DecisionReason(decision)
	if strings.TrimSpace(reason) == "" {
		reason = "NFO 缺少演员"
	}
	return tasks.Task{
		"id": randomHex(12), "task_type": "actor_backfill", "name": "补演员：" + fileName, "file_name": fileName,
		"size_bytes": totalFileSize(paths), "input_directory": video, "input_files": toAnyStrings(paths),
		"status": tasks.TaskQueued, "created_at": tasks.NowISO(), "started_at": nil, "finished_at": nil,
		"error": nil, "batch_id": batchID, "task_concurrency": 1,
		"source": "manual", "schedule_id": nil,
		"preset_id": presetID, "preset_name": snapshot.PresetName(presetID),
		"network":            valueOrEmptyMap(config["network"]),
		"nfo_file":           rawString(d, "nfo"),
		"dvdid":              dvdid,
		"title":              rawString(d, "nfo_title"),
		"library_id":         tasks.DiscoveryID(video),
		"actor_crawlers":     toAnyStrings(tasks.ActorSourceNames(config)),
		"preview_gap":        tasks.ToBool(d["preview_missing"]),
		"preview_reason":     rawString(d, "preview_reason"),
		"incremental_reason": reason,
		"log_tail":           []string{"任务已排队：补录缺失演员 " + fileName + "：" + tasks.ActorSourceSummary(config)},
	}
}

// makePreviewTask mirrors tasks._make_preview_task / tasks.newPreviewTask.
func (s *Service) makePreviewTask(paths []string, decision tasks.Decision, presetID string, snapshot *tasks.PresetSnapshot, batchID string) tasks.Task {
	d := map[string]any(decision)
	video := paths[0]
	fileName := filepath.Base(video)
	reason := tasks.DecisionReason(decision)
	if strings.TrimSpace(reason) == "" {
		reason = "缺少 preview.jpg"
	}
	return tasks.Task{
		"id": randomHex(12), "task_type": "preview", "name": "补预览：" + fileName, "file_name": fileName,
		"size_bytes": totalFileSize(paths), "input_directory": video, "input_files": toAnyStrings(paths),
		"status": tasks.TaskQueued, "created_at": tasks.NowISO(), "started_at": nil, "finished_at": nil,
		"error": nil, "batch_id": batchID, "task_concurrency": 1,
		"source": "manual", "schedule_id": nil,
		"preset_id": presetID, "preset_name": snapshot.PresetName(presetID),
		"incremental_reason": reason, "preview_gap": true,
		"preview_reason": rawString(d, "preview_reason"),
		"log_tail":       []string{"任务已排队：本地生成预览（不联网）：" + reason},
	}
}

// makeParallelPreviewTask builds the preview child paired with a film's
// primary repair child (207/234): a "new" film's scrape child, a copy state's
// copy child or a repair state's artwork_repair child. The local preview is
// ffmpeg frame extraction that does not depend on the scrape, copy or artwork
// result, so it runs in parallel once the primary task entered execution and
// still finishes when the copy/repair task fails. The child is linked to its
// primary task through parallel_preview_of so the active-child filter treats
// the pair as one film instead of a duplicate AND the Manager only releases the
// preview after its own primary task started (queued films never pre-extract
// frames). task_concurrency keeps its 207 value (concurrency+1) for existing
// stored rows; the Manager no longer uses it to let a paired child jump the
// batch cap.
func (s *Service) makeParallelPreviewTask(paths []string, decision tasks.Decision, presetID string, snapshot *tasks.PresetSnapshot, batchID, primaryID string, concurrency int) tasks.Task {
	task := s.makePreviewTask(paths, decision, presetID, snapshot, batchID)
	reason := rawString(map[string]any(decision), "preview_reason")
	if strings.TrimSpace(reason) == "" {
		reason = "缺少 preview.jpg"
	}
	task["incremental_reason"] = reason
	task["preview_reason"] = reason
	task["log_tail"] = []string{"任务已排队：本地生成预览（不联网）：" + reason}
	task["parallel_preview_of"] = primaryID
	task["task_concurrency"] = tasks.ClampInt(concurrency+1, 2, tasks.MaxWorkers)
	return task
}

// makeRepairTask mirrors tasks.newRepairTask (artwork_repair child with the
// optional copy-need merge).
func (s *Service) makeRepairTask(paths []string, decision tasks.Decision, presetID string, snapshot *tasks.PresetSnapshot, batchID string) tasks.Task {
	d := map[string]any(decision)
	video := paths[0]
	fileName := filepath.Base(video)
	config := snapshot.Config
	artwork := tasks.MapValue(d["artwork"])
	output := map[string]any{
		"fanart_file": rawString(artwork, "fanart_file"),
		"poster_file": rawString(artwork, "poster_file"),
		"save_dir":    filepath.Dir(video),
	}
	reason := tasks.DecisionReason(decision)
	extraEnabled := extraFanartsEnabled(config)
	task := tasks.Task{
		"id": randomHex(12), "task_type": "artwork_repair", "name": "补图：" + fileName, "file_name": fileName,
		"input_directory": video, "input_files": toAnyStrings(paths),
		"preset_id": presetID, "preset_name": snapshot.PresetName(presetID),
		"image_output": output, "batch_id": batchID, "task_concurrency": 1,
		"source": "manual", "status": tasks.TaskQueued, "created_at": tasks.NowISO(),
		"log_tail": []string{reason}, "incremental_reason": reason, "size_bytes": 0,
		"incremental_config": map[string]any{"summarizer": map[string]any{"extra_fanarts": map[string]any{"enabled": extraEnabled}}},
		"preview_gap":        tasks.ToBool(d["preview_missing"]),
		"preview_reason":     rawString(d, "preview_reason"),
	}
	if tasks.ToBool(d["copy_needed"]) {
		copyTask := s.makeCopyTask(paths, decision, presetID, snapshot, batchID)
		for _, key := range []string{"nfo_file", "dvdid", "title", "copywriting_enabled", "copywriting_translate",
			"copy_crawlers", "translation_engines", "network", "library_id", "preset_id", "preset_name"} {
			task[key] = copyTask[key]
		}
		task["copy_gap"] = true
		logs := append(tasks.ToStrings(task["log_tail"]), "补图后按预设补抓简介")
		task["log_tail"] = logs
	}
	return task
}

// childTasksForDecision mirrors tasks._child_tasks_for_decision (recheck_new
// is always false for smart-plan children).
func (s *Service) childTasksForDecision(ctx context.Context, paths []string, decision tasks.Decision, presetID string, snapshot *tasks.PresetSnapshot, batchID string, concurrency int) ([]tasks.Task, error) {
	state := tasks.DecisionState(decision)
	previewMissing := tasks.ToBool(map[string]any(decision)["preview_missing"])
	// pairPreview appends the paired preview child when the film's preview.jpg
	// is missing: the local preview does not depend on the primary child's
	// scrape/copy/artwork result, so it runs in parallel and survives a failed
	// primary task (207 rework: copy/repair states, not only new).
	pairPreview := func(primary tasks.Task) []tasks.Task {
		children := []tasks.Task{primary}
		if previewMissing {
			children = append(children, s.makeParallelPreviewTask(paths, decision, presetID, snapshot, batchID, primary.ID(), concurrency))
		}
		return children
	}
	switch state {
	case "copy":
		return pairPreview(s.makeCopyTask(paths, decision, presetID, snapshot, batchID)), nil
	case "actors":
		return pairPreview(s.makeActorBackfillTask(paths, decision, presetID, snapshot, batchID)), nil
	case "repair":
		return pairPreview(s.makeRepairTask(paths, decision, presetID, snapshot, batchID)), nil
	case "preview":
		return []tasks.Task{s.makePreviewTask(paths, decision, presetID, snapshot, batchID)}, nil
	case "new":
		task, err := tasks.CreateTask(paths[0], tasks.CreateTaskOptions{
			DataDir: s.deps.DataDir, VendorDir: s.deps.VendorDir,
			PresetID: presetID, BatchID: batchID, Source: "manual",
			TaskConcurrency: concurrency, InputFiles: paths, Snapshot: snapshot,
		})
		if err != nil {
			return nil, err
		}
		return pairPreview(task), nil
	}
	return nil, nil
}

// planChildren mirrors tasks._plan_children.
func (s *Service) planChildren(ctx context.Context, decisions []tasks.Decision, planID, presetID string,
	snapshot *tasks.PresetSnapshot, concurrency int, checkCancelled func() error, onProgress func(int, []map[string]any)) ([]tasks.Task, []map[string]any, error) {
	children := make([]tasks.Task, 0)
	failures := make([]map[string]any, 0)
	for _, decision := range decisions {
		if checkCancelled != nil {
			if err := checkCancelled(); err != nil {
				s.discardPrepared(children)
				return nil, nil, err
			}
		}
		state := tasks.DecisionState(decision)
		if state != "new" && state != "copy" && state != "repair" && state != "preview" && state != "actors" {
			continue
		}
		d := map[string]any(decision)
		paths := make([]string, 0)
		if files := tasks.ToStrings(d["files"]); len(files) > 0 {
			for _, p := range files {
				if p != "" {
					paths = append(paths, p)
				}
			}
		} else if p := rawString(d, "path"); p != "" {
			paths = append(paths, p)
		}
		accessible := len(paths) > 0
		for _, p := range paths {
			if info, err := os.Stat(p); err != nil || info.IsDir() {
				accessible = false
				break
			}
		}
		if !accessible {
			name := rawString(d, "name")
			if name == "" {
				name = pyPathName(rawString(d, "path"))
			}
			failures = append(failures, map[string]any{"name": name, "reason": "影片文件已不可访问，请重新检查"})
			continue
		}
		created, err := s.childTasksForDecision(ctx, paths, decision, presetID, snapshot, planID, concurrency)
		if err != nil {
			name := rawString(d, "name")
			if name == "" {
				name = filepath.Base(paths[0])
			}
			failures = append(failures, map[string]any{"name": name, "reason": err.Error()})
		} else {
			children = append(children, created...)
		}
		if onProgress != nil {
			onProgress(len(children), failures)
		}
	}
	return children, failures, nil
}

// runGapPlan mirrors tasks.run_gap_plan, registered as the "gap" task handler.
func (s *Service) runGapPlan(ctx context.Context, m *tasks.Manager, task tasks.Task) error {
	taskID := task.ID()
	plan := tasks.MapValue(task["gap_plan"])
	if plan == nil {
		plan = map[string]any{}
		task["gap_plan"] = plan
	}
	decisions := make([]tasks.Decision, 0)
	var children []tasks.Task
	var failures []map[string]any
	committed := false
	var lastUpdate time.Time
	cancelRequested := false

	checkCancelled := func() error {
		if s.scanCancelled(ctx, taskID) {
			return errScanCancelled
		}
		return nil
	}
	update := func(force bool, values map[string]any) error {
		now := time.Now()
		if !force && !lastUpdate.IsZero() && now.Sub(lastUpdate) < 800*time.Millisecond {
			return nil
		}
		lastUpdate = now
		if err := checkCancelled(); err != nil {
			return err
		}
		for k, v := range values {
			plan[k] = v
		}
		return s.persistTask(ctx, task)
	}
	onDecision := func(decision tasks.Decision) {
		decisions = append(decisions, decision)
		if err := update(false, planSummaryMap(decisions)); err != nil {
			if errors.Is(err, errScanCancelled) {
				cancelRequested = true
			}
		}
	}

	appendLog := func(lines ...string) {
		logs := append(tasks.ToStrings(task["log_tail"]), lines...)
		task["log_tail"] = logs
	}

	defer func() {
		if !committed {
			s.discardPrepared(children)
		}
	}()

	if err := checkCancelled(); err != nil {
		return nil
	}
	task["status"] = tasks.TaskRunning
	task["started_at"] = tasks.NowISO()
	plan["phase"] = "scanning"
	plan["message"] = "正在只读检查本地资料，不会联网"
	appendLog("开始只读检查本地 NFO、标题/简介、海报、横图、剧照与预览")
	if err := s.persistTask(ctx, task); err != nil {
		return err
	}

	presetID := task.String("preset_id")
	if strings.TrimSpace(presetID) == "" {
		presetID = "default"
	}
	_, prepareErr := tasks.PrepareTasks(ctx, tasks.PrepareOptions{
		InputDirectory: task.String("input_directory"),
		PresetID:       presetID,
		InputFiles:     taskInputFiles(task),
		SkipScraped:    true,
		ReviewGuard:    false,
		PlanOnly:       true,
		DataDir:        s.deps.DataDir,
		VendorDir:      s.deps.VendorDir,
		Media:          s.mediaIndex(),
		Tasks:          s.store,
		OnDecision:     onDecision,
	})
	if cancelRequested || s.scanCancelled(ctx, taskID) {
		return nil
	}
	if prepareErr != nil {
		return s.failGapPlan(ctx, task, plan, "智能计划失败："+prepareErr.Error())
	}

	if err := checkCancelled(); err != nil {
		return nil
	}
	plan["phase"] = "creating"
	plan["message"] = "正在创建修复任务"
	plan["total"] = len(decisions)
	for k, v := range planSummaryMap(decisions) {
		plan[k] = v
	}
	if err := s.persistTask(ctx, task); err != nil {
		return err
	}

	snapshot, snapshotErr := tasks.LoadPresetConfigData(s.deps.DataDir, s.deps.VendorDir, presetID)
	if snapshotErr != nil {
		return s.failGapPlan(ctx, task, plan, "智能计划失败："+snapshotErr.Error())
	}
	concurrency := snapshot.TaskConcurrency()
	childProgress := func(created int, currentFailures []map[string]any) {
		err := update(false, map[string]any{
			"created": created, "failed": len(currentFailures),
			"failures": failureList(currentFailures, 50),
			"message":  fmt.Sprintf("正在创建修复任务：已准备 %d 个", created),
		})
		if errors.Is(err, errScanCancelled) {
			cancelRequested = true
		}
	}
	var err error
	children, failures, err = s.planChildren(ctx, decisions, taskID, presetID, snapshot, concurrency, checkCancelled, childProgress)
	if err != nil {
		if errors.Is(err, errScanCancelled) {
			return nil
		}
		return s.failGapPlan(ctx, task, plan, "智能计划失败："+err.Error())
	}
	if cancelRequested {
		return nil
	}

	s.queueMu.Lock()
	defer s.queueMu.Unlock()
	if err := checkCancelled(); err != nil {
		return nil
	}
	kept, skipped, filterErr := s.filterActiveChildren(ctx, children)
	if filterErr != nil {
		return filterErr
	}
	s.discardPrepared(skipped)
	skippedActive := skippedFilmCount(skipped)
	payload, message := gapBatchPayload(decisions, len(kept), skippedActive, failures)
	task["status"] = tasks.TaskSucceeded
	task["finished_at"] = tasks.NowISO()
	task["error"] = nil
	task["gap_batch"] = payload
	plan["phase"] = "done"
	plan["checked"] = len(decisions)
	plan["total"] = len(decisions)
	plan["created"] = len(kept)
	plan["skipped_active"] = skippedActive
	plan["failed"] = len(failures)
	plan["failures"] = failureList(failures, 50)
	plan["message"] = message
	logs := append(tasks.ToStrings(task["log_tail"]), message)
	if len(kept) > 0 {
		names := make([]string, 0, len(kept))
		for index, child := range kept {
			if index >= 20 {
				break
			}
			name := child.String("name")
			if name == "" {
				name = child.ID()
			}
			names = append(names, fmt.Sprintf("%s（%s）", name, child.ID()))
		}
		logs = append(logs, "已创建子任务："+strings.Join(names, "、"))
	}
	for index, item := range failures {
		if index >= 20 {
			break
		}
		logs = append(logs, fmt.Sprintf("%s：%s", plainValue(item["name"]), plainValue(item["reason"])))
	}
	task["log_tail"] = tasks.TailLogs(tasks.CleanLogLines(logs), maxLogLines)
	batch := append(append([]tasks.Task{}, kept...), task)
	if err := s.store.UpsertMany(ctx, batch); err != nil {
		return err
	}
	committed = true
	if m != nil {
		for _, child := range kept {
			m.Enqueue(child)
		}
	}
	return nil
}

func plainValue(v any) string {
	if text, ok := v.(string); ok {
		return text
	}
	return fmt.Sprint(v)
}

func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}
