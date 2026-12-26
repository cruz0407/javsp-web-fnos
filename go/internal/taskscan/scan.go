package taskscan

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"javsp-go/internal/tasks"
)

const (
	maxLogLines       = 5000
	maxScanLogTail    = 200
	maxScanDecisions  = 200
	maxRetryBatch     = 50
	maxRetryVisited   = 200
	maxScrapeStatuses = 10000
)

// scopePartRe mirrors the CD/part suffix matcher in task_actions.scope_key.
var scopePartRe = regexp.MustCompile(`(?i)(?:[-_ .]+(?:cd|part|pt|p)?\s*|(?:cd|part|pt|p)\s*)(\d{1,3})(?:(?:[-_ .]+)(?:\d{3,4}p|\d{1,2}k))?$`)

var (
	digitsRe = regexp.MustCompile(`\d`)
	partRe   = regexp.MustCompile(`(?i)(?:cd|part|pt|p)`)
)

// randomHex returns n hex characters like uuid.uuid4().hex[:n].
func randomHex(n int) string {
	buf := make([]byte, (n+1)/2)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%0*x", n, time.Now().UnixNano())[:n]
	}
	return hex.EncodeToString(buf)[:n]
}

// dedupeAbs mirrors `list(dict.fromkeys(os.path.abspath(os.path.expanduser(p.strip())) ...))`.
func dedupeAbs(values []string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(values))
	for _, value := range values {
		abs := tasks.AbsPath(value)
		if _, ok := seen[abs]; ok {
			continue
		}
		seen[abs] = struct{}{}
		out = append(out, abs)
	}
	return out
}

// scopeKeyOf mirrors task_actions.scope_key for a manifest/directory pair.
// The returned string is "<kind>:<payload>" and only compared for equality.
func scopeKeyOf(files []string, inputDirectory string) string {
	paths := make([]string, 0, len(files))
	if len(files) > 0 {
		set := map[string]struct{}{}
		for _, p := range files {
			set[tasks.PathKey(p)] = struct{}{}
		}
		for key := range set {
			paths = append(paths, key)
		}
		sort.Strings(paths)
	}
	if len(paths) == 1 {
		stem := filepath.Base(paths[0])
		if ext := filepath.Ext(stem); ext != "" {
			stem = strings.TrimSuffix(stem, ext)
		}
		if loc := scopePartRe.FindStringSubmatchIndex(stem); loc != nil {
			prefix := stem[:loc[0]]
			whole := stem[loc[0]:loc[1]]
			if digitsRe.MatchString(prefix) || partRe.MatchString(whole) {
				return "files:" + strings.Join(paths, "\x00")
			}
		}
	}
	if len(paths) > 1 {
		return "files:" + strings.Join(paths, "\x00")
	}
	if len(paths) == 0 {
		return "path:" + tasks.PathKey(inputDirectory)
	}
	return "path:" + paths[0]
}

// taskInputFiles returns the task's input_files manifest (nil when absent/null).
func taskInputFiles(task tasks.Task) []string {
	value, ok := task["input_files"]
	if !ok || value == nil {
		return nil
	}
	files := tasks.ToStrings(value)
	if files == nil {
		return []string{}
	}
	return files
}

// reservedIDs mirrors task_actions._reserved_ids: the coordinator's in-process
// cancel markers plus live artwork_repair handlers (artwork_repair.running_jobs).
func (s *Service) reservedIDs() []string {
	out := make([]string, 0)
	if s.deps.ReservedIDs != nil {
		out = append(out, s.deps.ReservedIDs()...)
	}
	out = append(out, s.artworkJobIDs()...)
	return out
}

// activeRecords mirrors task_actions.active_records.
func (s *Service) activeRecords(ctx context.Context) ([]map[string]any, error) {
	if s.store == nil {
		return nil, errors.New("任务存储未初始化")
	}
	reserved := s.reservedIDs()
	values, err := s.store.ActiveRecords(ctx, reserved)
	if err != nil {
		return nil, err
	}
	return values, nil
}

// activeRecordScope extracts a scope key from an active-record projection.
func activeRecordScope(record map[string]any) string {
	files := tasks.ToStrings(record["input_files"])
	dir := rawString(record, "input_directory")
	return scopeKeyOf(files, dir)
}

// filterActiveChildren mirrors task_actions.filter_active_children: children
// whose paths collide with an active non-scan/gap task are skipped. Historical
// (207-era) paired preview children (parallel_preview_of = their primary's id)
// still share the film with that primary by design, so that pair is not treated
// as a duplicate; new plans (257) create one task per film and any other owner
// (active task or another child) still blocks it.
func (s *Service) filterActiveChildren(ctx context.Context, prepared []tasks.Task) (kept, skipped []tasks.Task, err error) {
	active, err := s.activeRecords(ctx)
	if err != nil {
		return nil, nil, err
	}
	// paths maps a film path key to the id of the batch child that claimed it;
	// paths claimed by an already active task carry an empty owner.
	paths := map[string]string{}
	for _, task := range active {
		taskType := rawString(task, "task_type")
		if taskType == "scan" || taskType == "gap" {
			continue
		}
		var items []string
		if files := tasks.ToStrings(task["input_files"]); len(files) > 0 {
			items = files
		} else if dir := rawString(task, "input_directory"); dir != "" {
			items = []string{dir}
		}
		for _, p := range items {
			if p == "" {
				continue
			}
			paths[tasks.PathKey(p)] = ""
		}
	}
	kept = make([]tasks.Task, 0, len(prepared))
	skipped = make([]tasks.Task, 0)
	for _, child := range prepared {
		var items []string
		if files := taskInputFiles(child); len(files) > 0 {
			items = files
		} else {
			items = []string{child.String("input_directory")}
		}
		childPaths := make([]string, 0, len(items))
		for _, p := range items {
			if p == "" {
				continue
			}
			childPaths = append(childPaths, tasks.PathKey(p))
		}
		pairedID := child.String("parallel_preview_of")
		collides := false
		for _, key := range childPaths {
			owner, taken := paths[key]
			if !taken {
				continue
			}
			if owner != "" && (owner == child.ID() || (pairedID != "" && owner == pairedID)) {
				continue
			}
			collides = true
			break
		}
		if collides {
			skipped = append(skipped, child)
			continue
		}
		kept = append(kept, child)
		ownerID := child.ID()
		if pairedID != "" {
			ownerID = pairedID
		}
		for _, key := range childPaths {
			if _, taken := paths[key]; !taken {
				paths[key] = ownerID
			}
		}
	}
	return kept, skipped, nil
}

// skippedFilmCount counts the distinct films among skipped children: historical
// paired preview children could share one film with their primary, and a skip
// must still report one film per film.
func skippedFilmCount(children []tasks.Task) int {
	films := map[string]bool{}
	for _, child := range children {
		items := taskInputFiles(child)
		if len(items) == 0 {
			items = []string{child.String("input_directory")}
		}
		for _, p := range items {
			if p != "" {
				films[tasks.PathKey(p)] = true
			}
		}
	}
	if len(films) == 0 {
		return len(children)
	}
	return len(films)
}

// discardPrepared mirrors task_scans.discard_prepared (removes generated
// data/task-config/<id>.yml files for uncommitted children).
func (s *Service) discardPrepared(prepared []tasks.Task) {
	for _, task := range prepared {
		configPath := task.String("config_path")
		if strings.TrimSpace(configPath) == "" {
			continue
		}
		folder := tasks.AbsPath(filepath.Join(s.deps.DataDir, tasks.DirTaskConfig))
		resolved := tasks.AbsPath(configPath)
		if filepath.Dir(resolved) != folder {
			continue
		}
		_ = os.Remove(resolved)
	}
}

// persistTask mirrors tasks._persist (updated_at + upsert).
func (s *Service) persistTask(ctx context.Context, task tasks.Task) error {
	task["updated_at"] = tasks.NowISO()
	if s.store == nil {
		return errors.New("任务存储未初始化")
	}
	return s.store.Upsert(ctx, task)
}

// persistActiveTask writes progress/status only while the persisted row is
// still active (queued/running), so a concurrent cancel or delete wins and is
// never overwritten back to running/succeeded (271 01).
func (s *Service) persistActiveTask(ctx context.Context, task tasks.Task) (bool, error) {
	if s.store == nil {
		return false, errors.New("任务存储未初始化")
	}
	task["updated_at"] = tasks.NowISO()
	return s.store.UpsertIfStatus(ctx, task, tasks.TaskQueued, tasks.TaskRunning)
}

// scanRequest carries submit_scan arguments.
type scanRequest struct {
	InputDirectory string
	PresetID       string
	InputFiles     []string // nil = directory scan
	SkipScraped    bool
	RetryOf        string
	Backfill       map[string]any
	ReviewGuard    bool
}

// submitScan mirrors task_scans.submit_scan. It never touches the media mount.
func (s *Service) submitScan(ctx context.Context, req scanRequest) (tasks.Task, error) {
	s.queueMu.Lock()
	defer s.queueMu.Unlock()
	return s.submitScanLocked(ctx, req)
}

// submitScanLocked is submitScan for callers that already hold queueMu
// (retry_batch holds the Python _queue_condition RLock across submissions).
func (s *Service) submitScanLocked(ctx context.Context, req scanRequest) (tasks.Task, error) {
	rawPaths := req.InputFiles
	if rawPaths == nil {
		rawPaths = []string{req.InputDirectory}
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
	presetID := req.PresetID
	if strings.TrimSpace(presetID) == "" {
		presetID = "default"
	}
	taskID := randomHex(12)
	var name string
	if req.InputFiles != nil {
		name = fmt.Sprintf("扫描：%d 个所选文件", len(paths))
	} else {
		name = "扫描：" + pyPathName(paths[0])
	}
	backfill := req.Backfill
	var inputFilesValue any
	if req.InputFiles != nil {
		inputFilesValue = toAnyStrings(paths)
	}
	task := tasks.Task{
		"id": taskID, "task_type": "scan", "name": name, "file_name": name,
		"input_directory": paths[0], "input_files": inputFilesValue,
		"preset_id": presetID, "preset_name": presetID, "source": "manual",
		"skip_scraped": req.SkipScraped, "review_guard": req.ReviewGuard,
		"retry_of": stringValueOrNil(req.RetryOf),
		"status":   tasks.TaskQueued, "created_at": tasks.NowISO(),
		"started_at": nil, "finished_at": nil,
		"batch_id": taskID, "task_concurrency": 1, "size_bytes": 0, "error": nil,
		"scan": map[string]any{
			"discovered_files": 0, "created_tasks": 0,
			"message": "等待后台扫描；挂载盘响应较慢时请勿重复提交",
		},
		"log_tail": []string{"已接收扫描请求，等待后台读取目录或所选文件"},
	}
	if backfill != nil {
		task["backfill"] = backfill
	}

	actives, err := s.activeRecords(ctx)
	if err != nil {
		return nil, err
	}
	scope := scopeKeyOf(paths, paths[0])
	for _, active := range actives {
		if rawString(active, "task_type") != "scan" {
			continue
		}
		if activeRecordScope(active) != scope {
			continue
		}
		out := tasks.Task(cloneMap(active))
		out["reused"] = true
		out["stopping"] = rawString(active, "status") == "cancelled"
		return out, nil
	}
	if err := s.persistTask(ctx, task); err != nil {
		return nil, err
	}
	if s.manager != nil {
		s.manager.Enqueue(task)
	}
	return task, nil
}

// decorateScan mirrors task_scans.decorate_scan (scan polling/cancellation must
// not stat the mount being scanned). Exported for the read-path layer.
func DecorateScan(task tasks.Task) tasks.Task {
	task["title"] = ""
	task["cover_count"] = 0
	task["fanart_count"] = 0
	task["image_retry_available"] = false
	task["restore_available"] = false
	task["progress"] = map[string]any{}
	task["log_entries"] = []any{}
	return task
}

// scanCancelled reports tasks._cancelled_tasks/_deleted_tasks: Manager.Cancel
// persists status=cancelled, and a deleted queued task disappears from tasks.db.
func (s *Service) scanCancelled(ctx context.Context, taskID string) bool {
	record, err := s.store.Record(ctx, taskID, false)
	if err != nil {
		return false
	}
	if record == nil {
		return true
	}
	return record.Status() == tasks.TaskCancelled
}

// runScan mirrors task_scans.run_scan, registered as the "scan" task handler.
func (s *Service) runScan(ctx context.Context, m *tasks.Manager, task tasks.Task) error {
	taskID := task.ID()
	scan := tasks.MapValue(task["scan"])
	if scan == nil {
		scan = map[string]any{}
		task["scan"] = scan
	}
	scan["discovered_files"] = 0
	scan["created_tasks"] = 0
	scan["message"] = "等待后台扫描；挂载盘响应较慢时请勿重复提交"

	fields := []string{"nfo", "title", "plot", "poster", "fanart", "stills", "preview", "subtitles"}
	counts := map[string]int{}
	countOrder := make([]string, 0)
	availabilityCounts := map[string]map[string]int{}
	for _, field := range fields {
		availabilityCounts[field] = map[string]int{"present": 0, "missing": 0, "unknown": 0}
	}
	gapCounts := map[string]int{}
	decisions := make([]any, 0)
	totalDecisions := 0

	onDecision := func(d tasks.Decision) {
		state := tasks.DecisionState(d)
		if _, seen := counts[state]; !seen {
			countOrder = append(countOrder, state)
		}
		counts[state]++
		availability := map[string]any{}
		if raw := tasks.MapValue(d["availability"]); raw != nil {
			for k, v := range raw {
				availability[k] = v
			}
		}
		if state == "new" {
			if _, ok := availability["nfo"]; !ok {
				availability["nfo"] = false
			}
		}
		if _, ok := availability["preview"]; !ok {
			if value, has := d["preview_missing"]; has {
				availability["preview"] = !tasks.ToBool(value)
			}
		}
		if value, has := d["subtitles"]; has {
			availability["subtitles"] = len(tasks.ToStrings(value))
		}
		for _, field := range fields {
			status := "unknown"
			if value, ok := availability[field]; ok {
				if tasks.ToBool(value) {
					status = "present"
				} else {
					status = "missing"
				}
			}
			availabilityCounts[field][status]++
		}
		gaps := tasks.ToStrings(d["gaps"])
		if gaps == nil {
			gaps = []string{}
		}
		for _, gap := range gaps {
			gapCounts[gap]++
		}
		totalDecisions++
		if len(decisions) < maxScanDecisions {
			entry := map[string]any{
				"path": d["path"], "name": d["name"], "state": d["state"],
				"label": d["label"], "reason": d["reason"], "files": d["files"],
				"availability":    availability,
				"subtitles":       d["subtitles"],
				"gaps":            gaps,
				"actions":         anySliceOrEmpty(d["actions"]),
				"readonly":        tasks.ToBool(d["readonly"]),
				"preview_missing": tasks.ToBool(d["preview_missing"]),
				"manual_plot":     tasks.ToBool(d["manual_plot"]),
				"actors_missing":  tasks.ToBool(d["actors_missing"]),
			}
			if entry["subtitles"] == nil {
				entry["subtitles"] = []any{}
			}
			decisions = append(decisions, entry)
		}
		incremental := map[string]any{}
		for _, key := range countOrder {
			incremental[key] = counts[key]
		}
		gapOut := map[string]any{}
		for key, value := range gapCounts {
			gapOut[key] = value
		}
		availabilityOut := map[string]any{}
		for _, field := range fields {
			c := availabilityCounts[field]
			availabilityOut[field] = map[string]any{
				"present": c["present"], "missing": c["missing"], "unknown": c["unknown"],
			}
		}
		scan["incremental_counts"] = incremental
		scan["decisions"] = decisions
		scan["decisions_total"] = totalDecisions
		scan["gap_counts"] = gapOut
		scan["availability_counts"] = availabilityOut
	}

	appendLog := func(lines ...string) {
		logs := append(tasks.ToStrings(task["log_tail"]), lines...)
		if len(logs) > maxScanLogTail {
			logs = logs[len(logs)-maxScanLogTail:]
		}
		task["log_tail"] = logs
	}
	fail := func(message string) error {
		if s.scanCancelled(ctx, taskID) {
			return nil
		}
		task["status"] = tasks.TaskFailed
		task["finished_at"] = tasks.NowISO()
		task["error"] = message
		scan["message"] = message
		appendLog(message)
		task["log_tail"] = tasks.TailLogs(tasks.CleanLogLines(tasks.ToStrings(task["log_tail"])), maxLogLines)
		if _, err := s.persistActiveTask(ctx, task); err != nil {
			return err
		}
		return nil
	}

	if s.scanCancelled(ctx, taskID) {
		return nil
	}
	task["status"] = tasks.TaskRunning
	task["started_at"] = tasks.NowISO()
	scan["discovered_files"] = 0
	scan["created_tasks"] = 0
	scan["message"] = "正在读取输入路径；网络挂载盘可能需要较长时间"
	if applied, err := s.persistActiveTask(ctx, task); err != nil {
		return err
	} else if !applied {
		return nil
	}
	// The first _prepare_tasks progress callback (Go has no OnProgress hook):
	// update the message and append the line like the Python progress helper.
	scan["discovered_files"] = 0
	scan["message"] = "正在检查输入路径"
	appendLog("正在检查输入路径")
	if applied, err := s.persistActiveTask(ctx, task); err != nil {
		return err
	} else if !applied {
		return nil
	}

	backfill := tasks.MapValue(task["backfill"])
	inputDirectory := task.String("input_directory")
	presetID := task.String("preset_id")
	if strings.TrimSpace(presetID) == "" {
		presetID = "default"
	}
	skipScraped := task.Bool("skip_scraped")
	if backfill != nil {
		skipScraped = false
	}
	reviewGuard := task.Bool("review_guard") && !skipScraped && backfill == nil

	var prepared []tasks.Task
	committed := false
	defer func() {
		if !committed {
			s.discardPrepared(prepared)
		}
	}()

	if backfill != nil {
		info, statErr := os.Stat(inputDirectory)
		if statErr != nil || info.IsDir() {
			return fail("扫描失败：" + "回填需要一个可访问的视频文件，请检查 NAS 文件路径")
		}
	}
	inputFiles := taskInputFiles(task)
	if backfill != nil {
		inputFiles = []string{tasks.AbsPath(inputDirectory)}
	}
	result, prepareErr := tasks.PrepareTasks(ctx, tasks.PrepareOptions{
		InputDirectory: inputDirectory,
		PresetID:       presetID,
		BatchID:        taskID,
		Source:         "manual",
		InputFiles:     inputFiles,
		SkipScraped:    skipScraped,
		ReviewGuard:    reviewGuard,
		PlanOnly:       false,
		DataDir:        s.deps.DataDir,
		VendorDir:      s.deps.VendorDir,
		Media:          s.mediaIndex(),
		Tasks:          s.store,
		OnDecision:     onDecision,
	})
	if prepareErr != nil {
		// run_scan catches AllScrapedError (a NoScrapeTasksError subclass) as a
		// normal finish; plain NoScrapeTasksError/ValueError falls into the
		// generic failure handler ("扫描失败：…").
		var allScraped *tasks.AllScrapedError
		if errors.As(prepareErr, &allScraped) {
			if s.scanCancelled(ctx, taskID) {
				return nil
			}
			message := prepareErr.Error()
			task["status"] = tasks.TaskSucceeded
			task["finished_at"] = tasks.NowISO()
			task["error"] = nil
			scan["created_tasks"] = 0
			scan["message"] = message
			appendLog(message)
			task["log_tail"] = tasks.TailLogs(tasks.CleanLogLines(tasks.ToStrings(task["log_tail"])), maxLogLines)
			if applied, err := s.persistActiveTask(ctx, task); err != nil {
				return err
			} else if !applied {
				return nil
			}
			return nil
		}
		return fail("扫描失败：" + prepareErr.Error())
	}
	if result == nil {
		result = &tasks.PrepareResult{}
	}
	prepared = result.Prepared
	if backfill != nil {
		for _, child := range prepared {
			if taskType := child.String("task_type"); taskType == "" || taskType == "scrape" {
				child["backfill"] = backfill
			}
		}
	}

	s.queueMu.Lock()
	defer s.queueMu.Unlock()
	if s.scanCancelled(ctx, taskID) {
		return nil
	}
	kept, skipped, filterErr := s.filterActiveChildren(ctx, prepared)
	if filterErr != nil {
		return fail("扫描失败：" + filterErr.Error())
	}
	s.discardPrepared(skipped)
	prepared = kept
	count := len(prepared)
	// 207: a film can own two children (scrape + paired preview child), so
	// discovered files are counted per distinct path, not per child.
	seenFiles := map[string]bool{}
	for _, child := range prepared {
		files := taskInputFiles(child)
		if len(files) == 0 {
			files = []string{child.String("input_directory")}
		}
		for _, file := range files {
			if file != "" {
				seenFiles[tasks.PathKey(file)] = true
			}
		}
	}
	discovered := len(seenFiles)
	skippedActive := skippedFilmCount(skipped)
	message := fmt.Sprintf("扫描完成，已创建 %d 个处理任务（分 P 已合并），跳过 %d 个已在队列中的影片", count, skippedActive)
	if len(countOrder) > 0 {
		parts := make([]string, 0, len(countOrder))
		for _, state := range countOrder {
			label := tasks.Labels[state]
			if label == "" {
				label = state
			}
			parts = append(parts, fmt.Sprintf("%s %d", label, counts[state]))
		}
		message += "；" + strings.Join(parts, "，")
	}
	task["status"] = tasks.TaskSucceeded
	task["finished_at"] = tasks.NowISO()
	scan["created_tasks"] = count
	scan["skipped_active"] = skippedActive
	scan["discovered_files"] = discovered
	scan["message"] = message
	appendLog(message)
	task["log_tail"] = tasks.TailLogs(tasks.CleanLogLines(tasks.ToStrings(task["log_tail"])), maxLogLines)
	task["updated_at"] = tasks.NowISO()
	for _, child := range prepared {
		child["updated_at"] = tasks.NowISO()
	}
	// 271 01/02: the parent success and every child insert commit in one
	// transaction only while the parent is still queued/running. Cancellation
	// or a write failure rolls the whole batch back (leaving the parent
	// recoverable) and prepared config files are discarded by the deferred
	// cleanup.
	ok, err := s.store.CommitBatch(ctx, task, prepared, tasks.TaskQueued, tasks.TaskRunning)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	committed = true
	if m != nil {
		for _, child := range prepared {
			m.Enqueue(child)
		}
	}
	return nil
}

func anySliceOrEmpty(v any) []any {
	if list, ok := v.([]any); ok {
		return list
	}
	stringsList := tasks.ToStrings(v)
	out := make([]any, len(stringsList))
	for i, item := range stringsList {
		out[i] = item
	}
	return out
}
