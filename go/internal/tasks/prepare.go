package tasks

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// PrepareOptions configures PrepareTasks (mirrors tasks._prepare_tasks).
type PrepareOptions struct {
	InputDirectory string
	PresetID       string
	PresetName     string
	BatchID        string
	Source         string
	ScheduleID     string
	InputFiles     []string
	SkipScraped    bool
	ReviewGuard    bool
	PlanOnly       bool
	Concurrency    int
	Config         map[string]any
	// DataDir/VendorDir gate data/task-config/<id>.yml generation and preset
	// config resolution (defaults: Media.DataDir / env / data, vendor/JavSP).
	DataDir       string
	VendorDir     string
	Snapshot      *PresetSnapshot
	Media         *MediaIndex
	Tasks         *TaskStore
	ManualRecords map[string]map[string]any
	OnDecision    func(Decision)
}

// PrepareResult holds prepared child tasks and per-film decisions.
type PrepareResult struct {
	Prepared  []Task
	Decisions []Decision
}

func newTaskID() string {
	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err == nil {
		return hex.EncodeToString(buf)
	}
	return fmt.Sprintf("%012x", time.Now().UnixNano()&0xffffffffffff)
}

func taskName(inputPath string) string {
	info, err := statPath(inputPath)
	if err == nil && !info.IsDir() {
		return strings.TrimSuffix(filepath.Base(inputPath), filepath.Ext(inputPath))
	}
	if err == nil && info.IsDir() {
		videos := make([]string, 0)
		filepath.WalkDir(inputPath, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			if VideoExtensions[strings.ToLower(filepath.Ext(p))] {
				videos = append(videos, p)
			}
			return nil
		})
		if len(videos) > 0 {
			sort.Slice(videos, func(a, b int) bool { return strings.ToLower(videos[a]) < strings.ToLower(videos[b]) })
			return strings.TrimSuffix(filepath.Base(videos[0]), filepath.Ext(videos[0]))
		}
	}
	ext := strings.ToLower(filepath.Ext(inputPath))
	if VideoExtensions[ext] {
		return strings.TrimSuffix(filepath.Base(inputPath), filepath.Ext(inputPath))
	}
	if base := filepath.Base(inputPath); base != "" && base != "." {
		return base
	}
	return inputPath
}

func fileSize(inputPath string) int64 {
	info, err := statPath(inputPath)
	if err != nil || info.IsDir() {
		return 0
	}
	return info.Size()
}

func configCopywriting(config map[string]any) map[string]any {
	if config == nil {
		return nil
	}
	return MapValue(config["copywriting"])
}

func configTranslatorEngines(config map[string]any) []any {
	if config == nil {
		return []any{}
	}
	translator := MapValue(config["translator"])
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
	if engine := MapValue(translator["engine"]); engine != nil && rawString(engine, "name") != "" {
		return []any{engine}
	}
	return []any{}
}

func newScrapeTask(paths []string, opts PrepareOptions, concurrency int, recheckNew bool) (Task, error) {
	video := paths[0]
	fileName := taskName(video)
	id := newTaskID()
	batch := opts.BatchID
	if batch == "" {
		batch = id
	}
	source := opts.Source
	if source == "" {
		source = "manual"
	}
	files := make([]any, 0, len(paths))
	for _, p := range paths {
		files = append(files, p)
	}
	size := int64(0)
	for _, p := range paths {
		size += fileSize(p)
	}
	task := Task{
		"id": id, "name": fileName, "file_name": fileName, "size_bytes": size,
		"input_directory": video, "input_files": files,
		"status": TaskQueued, "created_at": NowISO(), "started_at": nil, "finished_at": nil,
		"return_code": nil, "error": nil,
		"batch_id": batch, "task_concurrency": concurrency,
		"source": source, "schedule_id": nullableString(opts.ScheduleID),
		"preset_id": opts.PresetID, "preset_name": opts.PresetName,
		"log_tail": []any{"任务已排队: " + video},
	}
	configPath, presetName, err := BuildTaskConfigFromSnapshot(opts.DataDir, id, video, paths, opts.Snapshot, opts.PresetID, opts.PresetName)
	if err != nil {
		return nil, err
	}
	task["config_path"] = configPath
	if presetName != "" {
		task["preset_name"] = presetName
	}
	if opts.Snapshot != nil {
		for _, warning := range opts.Snapshot.Warnings {
			if warning != "" {
				logs := task["log_tail"].([]any)
				task["log_tail"] = append(logs, warning)
			}
		}
	}
	copywriting := configCopywriting(opts.Config)
	fetch := copywriting != nil && ToBool(copywriting["fetch"])
	crawlers := CopyCrawlerNames(opts.Config)
	task["copywriting_enabled"] = fetch && len(crawlers) > 0
	task["copywriting_translate"] = copywriting != nil && ToBool(copywriting["translate"])
	task["copy_crawlers"] = interfaceSlice(crawlers)
	if recheckNew {
		task["incremental_check"] = true
	}
	return task, nil
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func newCopyTask(paths []string, decision Decision, opts PrepareOptions) Task {
	video := paths[0]
	fileName := filepath.Base(video)
	id := newTaskID()
	batch := opts.BatchID
	if batch == "" {
		batch = id
	}
	source := opts.Source
	if source == "" {
		source = "manual"
	}
	size := int64(0)
	files := interfaceSlice(paths)
	for _, p := range paths {
		size += fileSize(p)
	}
	copywriting := configCopywriting(opts.Config)
	nfoNumber := rawString(map[string]any(decision), "nfo_number")
	identityValue := rawString(map[string]any(decision), "identity")
	dvdid := CopyCodeFor(nfoNumber, fileName)
	if dvdid == "" {
		dvdid = CopyCodeFor(identityValue, fileName)
	}
	task := Task{
		"id": id, "task_type": "copy", "name": "补简介：" + fileName, "file_name": fileName,
		"size_bytes": size, "input_directory": video, "input_files": files,
		"status": TaskQueued, "created_at": NowISO(), "started_at": nil, "finished_at": nil,
		"error": nil, "batch_id": batch, "task_concurrency": 1,
		"source": source, "schedule_id": nullableString(opts.ScheduleID),
		"preset_id": opts.PresetID, "preset_name": opts.PresetName,
		"copywriting_enabled":   true,
		"copywriting_translate": copywriting != nil && ToBool(copywriting["translate"]),
		"copy_crawlers":         interfaceSlice(CopyCrawlerNames(opts.Config)),
		"translation_engines":   configTranslatorEngines(opts.Config),
		"network":               valueOrEmptyMap(opts.Config["network"]),
		"nfo_file":              rawString(map[string]any(decision), "nfo"),
		"dvdid":                 dvdid, "title": rawString(map[string]any(decision), "nfo_title"),
		"library_id":     DiscoveryID(video),
		"preview_gap":    ToBool(decision["preview_missing"]),
		"preview_reason": rawString(map[string]any(decision), "preview_reason"),
		"log_tail":       []any{"任务已排队：补抓简介 " + fileName + "：" + CopySourceSummary(opts.Config)},
	}
	return task
}

func newActorBackfillTask(paths []string, decision Decision, opts PrepareOptions) Task {
	video := paths[0]
	fileName := filepath.Base(video)
	id := newTaskID()
	batch := opts.BatchID
	if batch == "" {
		batch = id
	}
	source := opts.Source
	if source == "" {
		source = "manual"
	}
	size := int64(0)
	for _, p := range paths {
		size += fileSize(p)
	}
	nfoNumber := rawString(map[string]any(decision), "nfo_number")
	identityValue := rawString(map[string]any(decision), "identity")
	dvdid := CopyCodeFor(nfoNumber, fileName)
	if dvdid == "" {
		dvdid = CopyCodeFor(identityValue, fileName)
	}
	reason := DecisionReason(decision)
	if strings.TrimSpace(reason) == "" {
		reason = "NFO 缺少演员"
	}
	return Task{
		"id": id, "task_type": "actor_backfill", "name": "补演员：" + fileName, "file_name": fileName,
		"size_bytes": size, "input_directory": video, "input_files": interfaceSlice(paths),
		"status": TaskQueued, "created_at": NowISO(), "started_at": nil, "finished_at": nil,
		"error": nil, "batch_id": batch, "task_concurrency": 1,
		"source": source, "schedule_id": nullableString(opts.ScheduleID),
		"preset_id": opts.PresetID, "preset_name": opts.PresetName,
		"network":            valueOrEmptyMap(opts.Config["network"]),
		"nfo_file":           rawString(map[string]any(decision), "nfo"),
		"dvdid":              dvdid,
		"title":              rawString(map[string]any(decision), "nfo_title"),
		"library_id":         DiscoveryID(video),
		"actor_crawlers":     interfaceSlice(ActorSourceNames(opts.Config)),
		"preview_gap":        ToBool(decision["preview_missing"]),
		"preview_reason":     rawString(map[string]any(decision), "preview_reason"),
		"incremental_reason": reason,
		"log_tail":           []any{"任务已排队：补录缺失演员 " + fileName + "：" + ActorSourceSummary(opts.Config)},
	}
}

func newPreviewTask(paths []string, decision Decision, opts PrepareOptions) Task {
	video := paths[0]
	fileName := filepath.Base(video)
	id := newTaskID()
	batch := opts.BatchID
	if batch == "" {
		batch = id
	}
	source := opts.Source
	if source == "" {
		source = "manual"
	}
	size := int64(0)
	for _, p := range paths {
		size += fileSize(p)
	}
	reason := DecisionReason(decision)
	if strings.TrimSpace(reason) == "" {
		reason = "缺少 preview.jpg"
	}
	return Task{
		"id": id, "task_type": "preview", "name": "补预览：" + fileName, "file_name": fileName,
		"size_bytes": size, "input_directory": video, "input_files": interfaceSlice(paths),
		"status": TaskQueued, "created_at": NowISO(), "started_at": nil, "finished_at": nil,
		"error": nil, "batch_id": batch, "task_concurrency": 1,
		"source": source, "schedule_id": nullableString(opts.ScheduleID),
		"preset_id": opts.PresetID, "preset_name": opts.PresetName,
		"incremental_reason": reason, "preview_gap": true,
		"preview_reason": rawString(map[string]any(decision), "preview_reason"),
		"log_tail":       []any{"任务已排队：本地生成预览（不联网）：" + reason},
	}
}

// newParallelPreviewTask builds the preview child that runs alongside a film's
// primary child (207 parity with taskscan/gap.go): the local ffmpeg preview
// does not depend on the scrape/copy/artwork result, so both children are
// created together and linked through parallel_preview_of. task_concurrency is
// opts.Concurrency+1 because the Manager's batch slot cap reads the pending
// task's own task_concurrency — with the preset value (often 1) the preview
// would otherwise wait behind its primary task in the same batch.
func newParallelPreviewTask(paths []string, decision Decision, opts PrepareOptions, primaryID string) Task {
	task := newPreviewTask(paths, decision, opts)
	reason := rawString(map[string]any(decision), "preview_reason")
	if strings.TrimSpace(reason) == "" {
		reason = "缺少 preview.jpg"
	}
	task["incremental_reason"] = reason
	task["preview_reason"] = reason
	task["log_tail"] = interfaceSlice([]string{"任务已排队：本地生成预览（不联网）：" + reason})
	task["parallel_preview_of"] = primaryID
	task["task_concurrency"] = ClampInt(opts.Concurrency+1, 2, MaxWorkers)
	return task
}

func newRepairTask(paths []string, decision Decision, opts PrepareOptions) Task {
	video := paths[0]
	fileName := filepath.Base(video)
	id := newTaskID()
	batch := opts.BatchID
	if batch == "" {
		batch = id
	}
	source := opts.Source
	if source == "" {
		source = "manual"
	}
	artwork := MapValue(decision["artwork"])
	output := map[string]any{
		"fanart_file": rawString(artwork, "fanart_file"),
		"poster_file": rawString(artwork, "poster_file"),
		"save_dir":    filepath.Dir(video),
	}
	reason := DecisionReason(decision)
	extraEnabled := extraFanartsEnabled(opts.Config)
	task := Task{
		"id": id, "task_type": "artwork_repair", "name": "补图：" + fileName, "file_name": fileName,
		"input_directory": video, "input_files": interfaceSlice(paths),
		"preset_id": opts.PresetID, "preset_name": opts.PresetName,
		"image_output": output, "batch_id": batch, "task_concurrency": 1,
		"source": source, "status": TaskQueued, "created_at": NowISO(),
		"log_tail": []any{reason}, "incremental_reason": reason, "size_bytes": 0,
		"incremental_config": map[string]any{"summarizer": map[string]any{"extra_fanarts": map[string]any{"enabled": extraEnabled}}},
		"preview_gap":        ToBool(decision["preview_missing"]),
		"preview_reason":     rawString(map[string]any(decision), "preview_reason"),
	}
	if opts.ScheduleID != "" {
		task["schedule_id"] = opts.ScheduleID
	}
	if ToBool(decision["copy_needed"]) {
		copyTask := newCopyTask(paths, decision, opts)
		for _, key := range []string{"nfo_file", "dvdid", "title", "copywriting_enabled", "copywriting_translate", "copy_crawlers", "translation_engines", "network", "library_id", "preset_id", "preset_name"} {
			task[key] = copyTask[key]
		}
		task["copy_gap"] = true
		logs := ToStrings(task["log_tail"])
		logs = append(logs, "补图后按预设补抓简介")
		task["log_tail"] = interfaceSlice(logs)
	}
	return task
}

// PrepareTasks mirrors tasks._prepare_tasks: discovery, multipart grouping,
// minimum-size filtering, whole-batch review_guard, incremental decisions,
// copy-plot decisions and child task preparation. plan_only returns decisions
// without writing indexes/configs/tasks.
func PrepareTasks(ctx context.Context, opts PrepareOptions) (*PrepareResult, error) {
	result := &PrepareResult{Prepared: []Task{}, Decisions: []Decision{}}
	if opts.PresetID == "" {
		opts.PresetID = "default"
	}
	if opts.DataDir == "" && opts.Media != nil {
		opts.DataDir = opts.Media.DataDir()
	}
	var snapshot *PresetSnapshot
	if opts.Snapshot != nil {
		snapshot = opts.Snapshot
		if opts.Config == nil {
			opts.Config = snapshot.Config
		}
		if opts.PresetName == "" {
			opts.PresetName = snapshot.PresetName(opts.PresetID)
		}
	} else if opts.Config == nil {
		loaded, err := LoadPresetConfigData(opts.DataDir, opts.VendorDir, opts.PresetID)
		if err != nil {
			return nil, err
		}
		snapshot = loaded
		opts.Config = loaded.Config
		if opts.PresetName == "" {
			opts.PresetName = loaded.PresetName(opts.PresetID)
		}
	}
	if opts.PresetName == "" {
		opts.PresetName = opts.PresetID
	}
	if opts.Config == nil {
		opts.Config = map[string]any{}
	}
	if snapshot == nil {
		snapshot = &PresetSnapshot{
			Config: opts.Config,
			Preset: map[string]any{"id": opts.PresetID, "name": opts.PresetName},
		}
	}
	opts.Snapshot = snapshot
	if opts.Concurrency <= 0 {
		opts.Concurrency = snapshot.TaskConcurrency()
	}
	opts.Concurrency = ClampInt(opts.Concurrency, MinWorkers, MaxWorkers)
	opts.DataDir = DataDirOrDefault(opts.DataDir)
	inputPath := AbsPath(opts.InputDirectory)
	if InternalMediaPath(inputPath) {
		return nil, errors.New("整理事务/恢复目录不能作为影片输入，请先恢复对应任务")
	}
	for _, p := range opts.InputFiles {
		if InternalMediaPath(p) {
			return nil, errors.New("整理事务/恢复目录不能作为影片输入，请先恢复对应任务")
		}
	}
	if opts.InputFiles == nil {
		if _, err := statPath(inputPath); err != nil {
			return nil, errors.New("输入路径不存在")
		}
	}
	minimumSize, err := MinSizeBytes(opts.Config)
	if err != nil {
		return nil, err
	}
	// Discover with threshold 0 so a short final part stays attached to a
	// group whose other part passes the minimum size. The per-video stat
	// snapshot it returns feeds the size filter below and seeds the Inspector
	// stat cache, so a video is stat'ed once per scan instead of three times.
	videos, videoStats, err := discoverVideosDetailed(inputPath, opts.InputFiles, 0)
	if err != nil {
		return nil, err
	}
	if len(videos) == 0 {
		return nil, &NoScrapeTasksError{Message: "输入目录中未找到符合预设最小匹配文件大小的影片文件"}
	}
	groups, ambiguous := GroupVideos(videos)
	if !opts.SkipScraped && len(ambiguous) > 0 {
		return nil, errors.New(DecisionReason(ambiguous[0]))
	}
	eligible := make([][]string, 0, len(groups))
	for _, group := range groups {
		for _, p := range group {
			if passesMinimumSizeKnown(p, minimumSize, opts.Config, videoStats[p]) {
				eligible = append(eligible, group)
				break
			}
		}
	}
	groups = eligible
	if opts.SkipScraped {
		result.Decisions = append(result.Decisions, ambiguous...)
		for _, decision := range ambiguous {
			if opts.OnDecision != nil {
				opts.OnDecision(decision)
			}
		}
	}
	if len(groups) == 0 {
		if opts.PlanOnly {
			if len(result.Decisions) > 0 {
				return result, nil
			}
			return result, &NoScrapeTasksError{Message: "输入目录中未找到符合预设最小匹配文件大小的影片文件"}
		}
		if opts.SkipScraped && len(ambiguous) > 0 {
			return nil, &AllScrapedError{Message: fmt.Sprintf("智能检查完成，%d 组影片的分 P / 同番号副本有歧义，未自动处理，请查看原因。", len(ambiguous))}
		}
		return nil, &NoScrapeTasksError{Message: "输入目录中未找到符合预设最小匹配文件大小的影片文件"}
	}

	var inspector *Inspector
	needsInspector := opts.SkipScraped || opts.ReviewGuard
	if needsInspector {
		discovered := map[string]map[string]any{}
		if opts.Tasks != nil {
			ids := make([]string, 0, len(groups))
			for _, group := range groups {
				ids = append(ids, DiscoveryID(group[0]))
			}
			if loaded, err := opts.Tasks.CatalogArtworkRecords(ctx, ids); err == nil {
				discovered = loaded
			}
		}
		inspector = NewInspector(InspectorConfig{
			Config: opts.Config, ExcludeActive: true, Media: opts.Media, Tasks: opts.Tasks,
			Discovered: discovered, BatchIndex: !opts.PlanOnly, BatchValidations: !opts.PlanOnly,
			StatCache: videoStats,
		})
	}
	if opts.ReviewGuard && !opts.SkipScraped {
		if err := inspector.GuardGroups(ctx, groups); err != nil {
			return nil, err
		}
	}
	// Group work runs on a bounded worker pool (min(8, GOMAXPROCS*2)) so the
	// per-film stat/NFO/image probes overlap on a FUSE/NAS media mount. Results
	// are delivered strictly in group order (runIndexed), so decisions, gap
	// counts, OnDecision progress order, messages and prepared child tasks are
	// identical to the serial scan.
	workers := scanWorkerLimit()
	switch {
	case !opts.SkipScraped && !opts.PlanOnly:
		// Forced rescans bypass incremental classification but keep the
		// pre-check above; every group becomes a scrape task.
		outTasks := make([]Task, len(groups))
		outErrs := make([]error, len(groups))
		var failErr error
		runIndexed(len(groups), workers, func(idx int) {
			outTasks[idx], outErrs[idx] = newScrapeTask(groups[idx], opts, opts.Concurrency, false)
		}, func(idx int) bool {
			if outErrs[idx] != nil {
				failErr = outErrs[idx]
				discard := append([]Task{}, result.Prepared...)
				for later := idx; later < len(groups); later++ {
					if outTasks[later] != nil {
						discard = append(discard, outTasks[later])
					}
				}
				DiscardPrepared(discard, opts.DataDir)
				return false
			}
			result.Prepared = append(result.Prepared, outTasks[idx])
			return true
		})
		if failErr != nil {
			return nil, failErr
		}
	case opts.SkipScraped:
		outDecisions := make([]Decision, len(groups))
		outErrs := make([]error, len(groups))
		var failErr error
		runIndexed(len(groups), workers, func(idx int) {
			outDecisions[idx], outErrs[idx] = inspector.ClassifyGroup(ctx, groups[idx], !opts.PlanOnly, !opts.PlanOnly)
		}, func(idx int) bool {
			paths := groups[idx]
			if outErrs[idx] != nil {
				failErr = outErrs[idx]
				DiscardPrepared(result.Prepared, opts.DataDir)
				return false
			}
			decision := CopyPlotDecision(outDecisions[idx], opts.Config, opts.ManualRecords)
			// #215: an otherwise complete film whose NFO has no actors becomes an
			// actor-only backfill (never a full rescrape).
			decision = ActorGapDecision(decision, opts.Config)
			result.Decisions = append(result.Decisions, decision)
			if opts.OnDecision != nil {
				opts.OnDecision(decision)
			}
			if opts.PlanOnly {
				return true
			}
			state := DecisionState(decision)
			switch state {
			case "new":
				task, err := newScrapeTask(paths, opts, opts.Concurrency, true)
				if err != nil {
					failErr = err
					DiscardPrepared(result.Prepared, opts.DataDir)
					return false
				}
				result.Prepared = append(result.Prepared, task)
				// 207: a film whose preview.jpg is missing gets its local preview
				// scheduled right away, in parallel with the primary child
				// (scrape / copy / artwork_repair).
				if ToBool(decision["preview_missing"]) {
					result.Prepared = append(result.Prepared, newParallelPreviewTask(paths, decision, opts, task.ID()))
				}
			case "copy":
				task := newCopyTask(paths, decision, opts)
				result.Prepared = append(result.Prepared, task)
				if ToBool(decision["preview_missing"]) {
					result.Prepared = append(result.Prepared, newParallelPreviewTask(paths, decision, opts, task.ID()))
				}
			case "repair":
				task := newRepairTask(paths, decision, opts)
				result.Prepared = append(result.Prepared, task)
				if ToBool(decision["preview_missing"]) {
					result.Prepared = append(result.Prepared, newParallelPreviewTask(paths, decision, opts, task.ID()))
				}
			case "preview":
				result.Prepared = append(result.Prepared, newPreviewTask(paths, decision, opts))
			case "actors":
				task := newActorBackfillTask(paths, decision, opts)
				result.Prepared = append(result.Prepared, task)
				if ToBool(decision["preview_missing"]) {
					result.Prepared = append(result.Prepared, newParallelPreviewTask(paths, decision, opts, task.ID()))
				}
			}
			return true
		})
		if failErr != nil {
			return nil, failErr
		}
	}
	if inspector != nil && !opts.PlanOnly {
		_, _ = inspector.FlushIndex(ctx)
		_, _ = inspector.FlushValidations(ctx)
	}
	if opts.PlanOnly {
		return result, nil
	}
	if len(result.Prepared) == 0 && len(result.Decisions) > 0 {
		counts := map[string]int{}
		order := make([]string, 0)
		for _, decision := range result.Decisions {
			label := DecisionLabel(decision)
			if label == "" {
				label = DecisionState(decision)
			}
			if _, exists := counts[label]; !exists {
				order = append(order, label)
			}
			counts[label]++
		}
		parts := make([]string, 0, len(order))
		for _, label := range order {
			parts = append(parts, fmt.Sprintf("%s %d", label, counts[label]))
		}
		return nil, &AllScrapedError{Message: "智能检查完成，没有需要自动处理的影片：" + strings.Join(parts, "，") + "。待检查项请查看原因；不会自动覆盖。"}
	}
	return result, nil
}
