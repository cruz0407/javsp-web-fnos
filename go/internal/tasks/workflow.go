package tasks

import (
	"fmt"
	"math"
	"strings"

	"javsp-go/internal/contracts/pyjson"
)

// WorkflowVersion freezes the workflow projection contract the task detail
// endpoint returns (frontend/src/organize/workflow.ts mirrors this shape).
const WorkflowVersion = 1

// Node states shared by the workflow projection and its frontend renderer.
const (
	WorkflowPending   = "pending"
	WorkflowRunning   = "running"
	WorkflowDone      = "done"
	WorkflowFailed    = "failed"
	WorkflowSkipped   = "skipped"
	WorkflowCancelled = "cancelled"
)

// Workflow node ids frozen for both the backend mapping and the renderer/tests.
const (
	WorkflowNodeIdentify = "identify"
	WorkflowNodeMetadata = "metadata"
	WorkflowNodeImages   = "images"
	WorkflowNodePreview  = "preview"
	WorkflowNodeCopy     = "copy"
	WorkflowNodeArtwork  = "artwork"
	WorkflowNodeActor    = "actor"
	WorkflowNodeOrganize = "organize"
	WorkflowNodeComplete = "complete"
)

// WorkflowGroupMedia is the parallel media group id (images/preview or the
// auxiliary task's primary branch beside preview extraction).
const WorkflowGroupMedia = "media"

type workflowProgress struct {
	Done    int
	Total   int
	Percent int
}

type workflowNode struct {
	ID          string
	Label       string
	State       string
	Group       string
	Detail      string
	Error       string
	Errors      []string
	Retryable   bool
	Progress    *workflowProgress
	FramesDone  int
	FramesTotal int
	Columns     int
	HasFrames   bool
	StartedAt   string
	FinishedAt  string
}

type workflowGroup struct {
	ID    string
	Label string
	Nodes []string
}

type workflowSpec struct {
	Kind    string
	Nodes   []workflowNode
	Groups  []workflowGroup
	Current string
}

func (w workflowSpec) ordered() *pyjson.OrderedMap {
	nodes := make([]any, 0, len(w.Nodes))
	for _, node := range w.Nodes {
		entry := pyjson.NewOrderedMap().
			Set("id", node.ID).
			Set("label", node.Label).
			Set("state", node.State)
		if node.Group != "" {
			entry.Set("group", node.Group)
		}
		if node.Detail != "" {
			entry.Set("detail", node.Detail)
		}
		if node.Error != "" {
			entry.Set("error", node.Error)
		}
		if len(node.Errors) > 0 {
			errors := make([]any, len(node.Errors))
			for i, text := range node.Errors {
				errors[i] = text
			}
			entry.Set("errors", errors)
		}
		if node.Retryable {
			entry.Set("retryable", true)
		}
		if node.Progress != nil {
			entry.Set("progress", pyjson.NewOrderedMap().
				Set("done", node.Progress.Done).
				Set("total", node.Progress.Total).
				Set("percent", node.Progress.Percent))
		}
		if node.HasFrames {
			entry.Set("frames_done", node.FramesDone).
				Set("frames_total", node.FramesTotal).
				Set("columns", node.Columns)
		}
		if node.StartedAt != "" {
			entry.Set("started_at", node.StartedAt)
		}
		if node.FinishedAt != "" {
			entry.Set("finished_at", node.FinishedAt)
		}
		nodes = append(nodes, entry)
	}
	groups := make([]any, 0, len(w.Groups))
	for _, group := range w.Groups {
		ids := make([]any, len(group.Nodes))
		for i, id := range group.Nodes {
			ids[i] = id
		}
		groups = append(groups, pyjson.NewOrderedMap().
			Set("id", group.ID).
			Set("label", group.Label).
			Set("nodes", ids))
	}
	out := pyjson.NewOrderedMap().
		Set("version", WorkflowVersion).
		Set("kind", w.Kind).
		Set("nodes", nodes)
	if len(groups) > 0 {
		out.Set("groups", groups)
	}
	if w.Current != "" {
		out.Set("current", w.Current)
	}
	return out
}

// WorkflowFor projects the structured primary-task workflow from a task detail
// payload (task fields + progress + preview decoration). It never reads logs,
// files or preview state files: every node state comes from fields the detail
// path already loaded, so no extra request or filesystem pass is introduced.
// scan/gap/media rows have no film workflow and return nil.
func WorkflowFor(item map[string]any) *pyjson.OrderedMap {
	if item == nil {
		return nil
	}
	taskType := strings.TrimSpace(rawString(item, "task_type"))
	if taskType == "" {
		taskType = "scrape"
	}
	switch taskType {
	case "scan", "gap", "media":
		return nil
	}
	ev := collectWorkflowEvidence(item, taskType)
	var spec *workflowSpec
	switch taskType {
	case "scrape":
		spec = scrapeWorkflowSpec(ev)
	case "copy", "artwork_repair", "actor_backfill":
		spec = auxiliaryWorkflowSpec(ev, taskType)
	case "preview":
		spec = previewTaskWorkflowSpec(ev)
	default:
		return nil
	}
	if spec == nil || len(spec.Nodes) == 0 {
		return nil
	}
	if spec.Current == "" {
		spec.Current = workflowCurrent(spec.Nodes)
	}
	return spec.ordered()
}

type workflowEvidence struct {
	taskType string
	status   string
	error    string

	metadata    map[string]any
	crawlers    map[string]any
	stages      map[string]any
	images      map[string]any
	copy        map[string]any
	subtitles   map[string]any
	output      map[string]any
	organizer   map[string]any
	actor       map[string]any
	itemCopyGap bool

	imageSources map[string]any
	nfoStatus    string

	previewStatus  string
	previewStage   string
	previewError   string
	framesDone     int
	framesTotal    int
	columns        int
	hasPreviewGap  bool
	previewGap     bool
	includePreview bool

	imageRetryAvailable bool
	imageRetryRunning   bool

	startedAt  string
	finishedAt string
}

func collectWorkflowEvidence(item map[string]any, taskType string) *workflowEvidence {
	progress := MapValue(item["progress"])
	if progress == nil {
		progress = map[string]any{}
	}
	ev := &workflowEvidence{
		taskType:            taskType,
		status:              taskStatusValue(item),
		error:               strings.TrimSpace(rawString(item, "error")),
		metadata:            MapValue(progress["metadata"]),
		crawlers:            MapValue(progress["crawlers"]),
		stages:              MapValue(progress["stages"]),
		images:              MapValue(progress["images"]),
		copy:                MapValue(progress["copy"]),
		subtitles:           MapValue(progress["subtitles"]),
		output:              MapValue(progress["output"]),
		organizer:           MapValue(item["file_organizer"]),
		actor:               MapValue(item["actor_backfill"]),
		imageSources:        MapValue(progress["image_sources"]),
		nfoStatus:           strings.TrimSpace(rawString(item, "nfo_status")),
		previewStatus:       strings.TrimSpace(rawString(item, "preview_status")),
		previewStage:        strings.TrimSpace(rawString(item, "preview_stage")),
		previewError:        strings.TrimSpace(rawString(item, "preview_error")),
		framesDone:          workflowInt(item, "frames_done"),
		framesTotal:         workflowInt(item, "frames_total"),
		columns:             workflowInt(item, "preview_columns"),
		imageRetryAvailable: ToBool(item["image_retry_available"]),
		imageRetryRunning:   ToBool(item["image_retry_running"]),
		startedAt:           strings.TrimSpace(rawString(item, "started_at")),
		finishedAt:          strings.TrimSpace(rawString(item, "finished_at")),
		itemCopyGap:         ToBool(item["copy_gap"]),
	}
	if _, ok := item["preview_gap"]; ok {
		ev.hasPreviewGap = true
		ev.previewGap = ToBool(item["preview_gap"])
	}
	if ev.columns < 1 {
		ev.columns = 4
	}
	// The preview branch is part of the current single-task model when the
	// record carries preview_gap, or when preview state itself progressed past
	// "missing". Legacy records without either omit the branch instead of
	// inventing a skipped/failed preview node.
	ev.includePreview = ev.hasPreviewGap ||
		(ev.previewStatus != "" && ev.previewStatus != "missing")
	return ev
}

func taskStatusValue(item map[string]any) string {
	status := strings.TrimSpace(rawString(item, "status"))
	switch status {
	case TaskPending:
		return TaskQueued
	default:
		return status
	}
}

func workflowInt(m map[string]any, key string) int {
	if m == nil {
		return 0
	}
	n, _ := ToInt(m[key])
	return n
}

func workflowMapString(m map[string]any, key string) string {
	return strings.TrimSpace(rawString(m, key))
}

func workflowBool(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	return ToBool(m[key])
}

func workflowPercent(done, total int) int {
	if total <= 0 {
		return 0
	}
	return int(math.Round(float64(done) / float64(total) * 100))
}

func workflowStage(ev *workflowEvidence, name string) (done, total, percent int, ok bool) {
	if ev.stages == nil {
		return 0, 0, 0, false
	}
	stage := MapValue(ev.stages[name])
	if stage == nil {
		return 0, 0, 0, false
	}
	done = workflowInt(stage, "done")
	total = workflowInt(stage, "total")
	percent = workflowInt(stage, "percent")
	if stageHasCounts(done, total, percent) {
		return done, total, percent, true
	}
	return done, total, percent, false
}

func stageHasCounts(done, total, percent int) bool {
	return total > 0 || done > 0 || percent > 0
}

func workflowCrawlers(ev *workflowEvidence) (entries int, done int, active int) {
	for name := range ev.crawlers {
		label := strings.TrimSpace(fmt.Sprint(ev.crawlers[name]))
		entries++
		switch {
		case label == "完成":
			done++
		case strings.HasPrefix(label, "抓取中"), strings.HasPrefix(label, "重试"):
			active++
		}
	}
	return entries, done, active
}

func workflowMetadataDone(ev *workflowEvidence) bool {
	title := workflowMapString(ev.metadata, "title")
	if title != "" {
		return true
	}
	done, total, _, ok := workflowStage(ev, "summary")
	if ok && total > 0 && done >= total {
		return true
	}
	if _, _, _, ok := workflowStage(ev, "summary"); ok && total > 0 {
		return false
	}
	entries, crawlerDone, active := workflowCrawlers(ev)
	// Only a successful crawler counts as metadata fetched; all-not-found or
	// failed rows keep the stage in progress/failed instead of looking done.
	return entries > 0 && active == 0 && crawlerDone > 0
}

func workflowIdentifyEvidence(ev *workflowEvidence) bool {
	if workflowMapString(ev.metadata, "dvdid") != "" || workflowMapString(ev.metadata, "title") != "" {
		return true
	}
	if len(ev.crawlers) > 0 {
		return true
	}
	if _, _, _, ok := workflowStage(ev, "concurrent"); ok {
		return true
	}
	if workflowImagesEvidence(ev) || workflowOutputEvidence(ev) {
		return true
	}
	return false
}

func workflowImagesEvidence(ev *workflowEvidence) bool {
	if ev.images == nil {
		return false
	}
	coverStatus := workflowMapString(ev.images, "cover_status")
	if coverStatus != "" && coverStatus != "pending" {
		return true
	}
	if workflowInt(ev.images, "cover_done") > 0 ||
		workflowInt(ev.images, "fanart_total") > 0 ||
		workflowInt(ev.images, "fanart_done") > 0 ||
		workflowBool(ev.images, "failed") {
		return true
	}
	if len(workflowImageErrors(ev)) > 0 {
		return true
	}
	if _, _, _, ok := workflowStage(ev, "images"); ok {
		return true
	}
	if ev.imageSources != nil {
		if len(ToStrings(ev.imageSources["cover_urls"])) > 0 || len(ToStrings(ev.imageSources["preview_pics"])) > 0 {
			return true
		}
	}
	return false
}

func workflowImagesFailed(ev *workflowEvidence) bool {
	if workflowBool(ev.images, "failed") {
		return true
	}
	if workflowMapString(ev.images, "cover_status") == "failed" ||
		workflowMapString(ev.images, "fanart_status") == "failed" {
		return true
	}
	return len(workflowImageErrors(ev)) > 0
}

func workflowImageErrors(ev *workflowEvidence) []string {
	if ev.images == nil {
		return nil
	}
	list, _ := ev.images["errors"].([]any)
	out := make([]string, 0, len(list))
	for _, raw := range list {
		entry := MapValue(raw)
		if entry == nil {
			continue
		}
		message := strings.TrimSpace(rawString(entry, "error"))
		if message == "" {
			continue
		}
		kind := strings.TrimSpace(rawString(entry, "kind"))
		current, _ := ToInt(entry["current"])
		switch {
		case kind == "cover":
			out = append(out, "封面："+message)
		case kind == "fanart" && current > 0:
			out = append(out, fmt.Sprintf("剧照 %d：%s", current, message))
		default:
			out = append(out, message)
		}
	}
	return out
}

func workflowOutputEvidence(ev *workflowEvidence) bool {
	if workflowMapString(ev.output, "save_dir") != "" {
		return true
	}
	if workflowMapString(ev.output, "fanart_file") != "" || workflowMapString(ev.output, "poster_file") != "" {
		return true
	}
	if ev.organizer != nil {
		if len(ToStrings(ev.organizer["organized_files"])) > 0 ||
			len(ToStrings(ev.organizer["generated_files"])) > 0 ||
			len(ToStrings(ev.organizer["original_files"])) > 0 {
			return true
		}
	}
	return ev.nfoStatus == "present"
}

func workflowSubtitlesEvidence(ev *workflowEvidence) bool {
	if ev.subtitles == nil {
		return false
	}
	return workflowMapString(ev.subtitles, "status") != "" || len(ToStrings(ev.subtitles["messages"])) > 0
}

func workflowHasScrapeEvidence(ev *workflowEvidence) bool {
	if workflowIdentifyEvidence(ev) || workflowImagesEvidence(ev) || workflowOutputEvidence(ev) {
		return true
	}
	if workflowSubtitlesEvidence(ev) {
		return true
	}
	if ev.copy != nil {
		status := workflowMapString(ev.copy, "status")
		if status != "" && status != "disabled" {
			return true
		}
		if len(ToStrings(ev.copy["attempts"])) > 0 {
			return true
		}
	}
	return false
}

func workflowImageStatusLabel(status string) string {
	switch strings.TrimSpace(status) {
	case "completed", "done", "success":
		return "已完成"
	case "downloading", "running":
		return "下载中"
	case "failed":
		return "失败"
	case "skipped":
		return "已跳过"
	case "duplicate":
		return "重复"
	case "pending", "":
		return "等待"
	default:
		return status
	}
}

func workflowImagesNode(ev *workflowEvidence) workflowNode {
	state := WorkflowPending
	detail := ""
	errors := workflowImageErrors(ev)
	failed := workflowImagesFailed(ev)
	coverStatus := workflowMapString(ev.images, "cover_status")
	fanartDone := workflowInt(ev.images, "fanart_done")
	fanartTotal := workflowInt(ev.images, "fanart_total")
	stageDone, stageTotal, stagePercent, hasStage := workflowStage(ev, "images")

	coverDone := workflowMapString(ev.images, "cover_status") == "completed" ||
		workflowMapString(ev.images, "cover_status") == "duplicate" ||
		workflowMapString(ev.images, "cover_status") == "skipped" ||
		workflowInt(ev.images, "cover_done") >= 1
	countsDone := hasStage && stageTotal > 0 && stageDone >= stageTotal
	if !countsDone && fanartTotal > 0 && fanartDone >= fanartTotal && coverDone {
		countsDone = true
	}
	if !countsDone && fanartTotal == 0 && coverDone && workflowMapString(ev.images, "cover_status") != "" {
		countsDone = true
	}

	parts := make([]string, 0, 2)
	if coverStatus != "" && coverStatus != "pending" {
		parts = append(parts, "封面"+workflowImageStatusLabel(coverStatus))
	}
	if fanartTotal > 0 || fanartDone > 0 {
		parts = append(parts, fmt.Sprintf("剧照 %d/%d", fanartDone, fanartTotal))
	}
	if len(parts) > 0 {
		detail = strings.Join(parts, " · ")
	}

	evidence := workflowImagesEvidence(ev)
	switch ev.status {
	case TaskQueued:
		state = WorkflowPending
	case TaskRunning:
		switch {
		case failed:
			state = WorkflowFailed
		case countsDone:
			state = WorkflowDone
		case evidence:
			state = WorkflowRunning
		case workflowMetadataDone(ev) || workflowIdentifyEvidence(ev):
			state = WorkflowRunning
		default:
			state = WorkflowPending
		}
	case TaskSucceeded:
		switch {
		case failed:
			state = WorkflowFailed
		default:
			state = WorkflowDone
		}
	case TaskFailed:
		switch {
		case failed:
			state = WorkflowFailed
		case countsDone:
			state = WorkflowDone
		default:
			state = WorkflowPending
		}
	case TaskCancelled:
		if failed {
			state = WorkflowFailed
		} else if countsDone {
			state = WorkflowDone
		} else if evidence {
			state = WorkflowCancelled
		} else {
			state = WorkflowPending
		}
	}

	progress := &workflowProgress{}
	if hasStage && stageTotal > 0 {
		progress.Done, progress.Total, progress.Percent = stageDone, stageTotal, stagePercent
	} else {
		combinedDone := 0
		combinedTotal := 0
		if coverDone || coverStatus != "" && coverStatus != "pending" {
			combinedTotal = 1
			if coverDone {
				combinedDone = 1
			}
		}
		if fanartTotal > 0 {
			combinedTotal += fanartTotal
			combinedDone += fanartDone
		}
		if combinedTotal > 0 {
			progress.Done, progress.Total, progress.Percent = combinedDone, combinedTotal, workflowPercent(combinedDone, combinedTotal)
		} else {
			progress = nil
		}
	}

	node := workflowNode{
		ID:        WorkflowNodeImages,
		Label:     "图片下载",
		State:     state,
		Detail:    detail,
		Progress:  progress,
		Retryable: failed && ev.imageRetryAvailable,
	}
	if failed {
		if len(errors) > 0 {
			node.Error = errors[0]
			node.Errors = errors
		} else {
			node.Error = "图片下载失败"
		}
		if detail == "" {
			node.Detail = "封面或剧照下载失败"
		}
	}
	return node
}

func workflowPreviewNode(ev *workflowEvidence) workflowNode {
	node := workflowNode{
		ID:          WorkflowNodePreview,
		Label:       "预览抽帧",
		FramesDone:  ev.framesDone,
		FramesTotal: ev.framesTotal,
		Columns:     ev.columns,
	}
	if ev.framesTotal > 0 || ev.framesDone > 0 {
		node.HasFrames = true
	}
	ps := ev.previewStatus
	stage := ev.previewStage
	switch {
	case ev.status == TaskCancelled && ps == "running":
		node.State = WorkflowCancelled
		node.Detail = "任务已取消，抽帧已停止"
	case ev.status == TaskCancelled && (ps == "pending" || ps == "queued"):
		node.State = WorkflowSkipped
		node.Detail = "任务已取消，未执行预览"
	case ps == "done" || ps == "completed" || ps == "ready" || ps == "succeeded":
		node.State = WorkflowDone
		switch {
		case ev.framesTotal > 0:
			node.Detail = fmt.Sprintf("%d 帧 · %d 列", ev.framesTotal, ev.columns)
		default:
			node.Detail = "预览图已生成"
		}
	case ps == "failed" || ps == "error":
		node.State = WorkflowFailed
		node.Detail = "预览抽帧失败"
		node.Error = ev.previewError
		if node.Error == "" {
			node.Error = "预览图生成失败"
		}
		node.Retryable = true
	case ps == "running":
		node.State = WorkflowRunning
		switch {
		case stage == "probe":
			node.Detail = "正在探测视频信息"
		case ev.framesTotal > 0:
			node.Detail = fmt.Sprintf("抽帧中 %d/%d 帧", ev.framesDone, ev.framesTotal)
		default:
			node.Detail = "正在生成预览拼图"
		}
	case ps == "pending" || ps == "queued":
		node.State = WorkflowPending
		if ev.status == TaskRunning {
			node.Detail = "排队等待抽帧"
		} else {
			node.Detail = "等待抽帧"
		}
	case ev.status == TaskQueued:
		node.State = WorkflowPending
		node.Detail = "等待抽帧"
	case ev.status == TaskRunning:
		node.State = WorkflowPending
		node.Detail = "等待抽帧"
	case ev.status == TaskFailed:
		node.State = WorkflowSkipped
		node.Detail = "未执行预览"
	case ev.status == TaskCancelled:
		node.State = WorkflowSkipped
		node.Detail = "任务已取消，未执行预览"
	default:
		// Succeeded with no preview state: current single-task model may have
		// reused an existing preview (preview_gap false) or a legacy record did
		// not track preview at all. Never report this as a failure.
		node.State = WorkflowSkipped
		if ev.hasPreviewGap && !ev.previewGap {
			node.Detail = "预览图已存在，无需生成"
		} else {
			node.Detail = "未记录预览生成"
		}
	}
	return node
}

func scrapeWorkflowSpec(ev *workflowEvidence) *workflowSpec {
	if !workflowHasScrapeEvidence(ev) {
		return legacyScrapeWorkflowSpec(ev)
	}
	identify := workflowNode{
		ID:        WorkflowNodeIdentify,
		Label:     "识别影片",
		Detail:    "开始处理影片",
		StartedAt: ev.startedAt,
	}
	if dvdid := workflowMapString(ev.metadata, "dvdid"); dvdid != "" {
		identify.Detail = "已识别番号 " + dvdid
	}
	switch ev.status {
	case TaskQueued:
		identify.State = WorkflowPending
		identify.Detail = "等待开始"
	case TaskRunning:
		if workflowIdentifyEvidence(ev) {
			identify.State = WorkflowDone
		} else {
			identify.State = WorkflowRunning
			identify.Detail = "正在识别影片"
		}
	case TaskFailed:
		if workflowIdentifyEvidence(ev) || ev.startedAt != "" {
			identify.State = WorkflowDone
		} else {
			identify.State = WorkflowFailed
			identify.Error = ev.error
			identify.Retryable = true
			identify.Detail = "无法开始处理影片"
		}
	default:
		identify.State = WorkflowDone
	}

	metadata := workflowNode{
		ID:    WorkflowNodeMetadata,
		Label: "元数据抓取",
	}
	entries, crawlerDone, _ := workflowCrawlers(ev)
	metaDone := workflowMetadataDone(ev)
	summaryDone, summaryTotal, summaryPercent, hasSummary := workflowStage(ev, "summary")
	concurrentDone, concurrentTotal, concurrentPercent, hasConcurrent := workflowStage(ev, "concurrent")
	switch {
	case ev.status == TaskQueued:
		metadata.State = WorkflowPending
		metadata.Detail = "等待抓取元数据"
	case ev.status == TaskRunning:
		switch {
		case metaDone:
			metadata.State = WorkflowDone
		case entries > 0 || hasConcurrent || hasSummary:
			metadata.State = WorkflowRunning
		default:
			metadata.State = WorkflowPending
		}
	case ev.status == TaskSucceeded:
		metadata.State = WorkflowDone
	case ev.status == TaskFailed:
		if metaDone {
			metadata.State = WorkflowDone
		} else if identify.State == WorkflowFailed {
			metadata.State = WorkflowPending
		} else {
			metadata.State = WorkflowFailed
			metadata.Error = ev.error
			if metadata.Error == "" {
				metadata.Error = "元数据抓取失败"
			}
			metadata.Retryable = true
		}
	case ev.status == TaskCancelled:
		if metaDone {
			metadata.State = WorkflowDone
		} else if entries > 0 || hasConcurrent || hasSummary {
			metadata.State = WorkflowCancelled
			metadata.Detail = "任务已取消，停止抓取"
		} else {
			metadata.State = WorkflowPending
		}
	}
	if metadata.State != WorkflowFailed && metadata.State != WorkflowPending {
		switch {
		case entries > 0 && crawlerDone > 0:
			metadata.Detail = fmt.Sprintf("%d 个来源 · %d 完成", entries, crawlerDone)
		case entries > 0:
			metadata.Detail = fmt.Sprintf("%d 个来源", entries)
		case metadata.State == WorkflowDone && workflowMapString(ev.metadata, "title") != "":
			metadata.Detail = "影片资料已汇总"
		case metadata.State == WorkflowRunning:
			metadata.Detail = "正在抓取并汇总影片资料"
		}
	}
	if hasSummary && summaryTotal > 0 {
		metadata.Progress = &workflowProgress{Done: summaryDone, Total: summaryTotal, Percent: summaryPercent}
	} else if hasConcurrent && concurrentTotal > 0 {
		metadata.Progress = &workflowProgress{Done: concurrentDone, Total: concurrentTotal, Percent: concurrentPercent}
	} else if entries > 0 {
		metadata.Progress = &workflowProgress{Done: crawlerDone, Total: entries, Percent: workflowPercent(crawlerDone, entries)}
	}

	imagesNode := workflowImagesNode(ev)
	previewNode := workflowPreviewNode(ev)
	if ev.includePreview {
		imagesNode.Group = WorkflowGroupMedia
		previewNode.Group = WorkflowGroupMedia
	}

	organize := workflowNode{ID: WorkflowNodeOrganize, Label: "整理输出"}
	outputEvidence := workflowOutputEvidence(ev)
	imagesSettled := imagesNode.State == WorkflowDone || imagesNode.State == WorkflowSkipped || imagesNode.State == WorkflowFailed
	previewSettled := !ev.includePreview || previewNode.State == WorkflowDone || previewNode.State == WorkflowSkipped
	parts := make([]string, 0, 3)
	if workflowMapString(ev.output, "save_dir") != "" {
		parts = append(parts, "输出目录已确认")
	}
	if ev.organizer != nil && (len(ToStrings(ev.organizer["organized_files"])) > 0 || len(ToStrings(ev.organizer["generated_files"])) > 0) {
		parts = append(parts, "文件整理完成")
	}
	if ev.nfoStatus == "present" {
		parts = append(parts, "NFO 已写入")
	}
	if workflowSubtitlesEvidence(ev) {
		switch workflowMapString(ev.subtitles, "status") {
		case "running":
			parts = append(parts, "字幕处理中")
		case "disabled":
			parts = append(parts, "字幕未启用")
		default:
			parts = append(parts, "字幕已处理")
		}
	}
	organize.Detail = strings.Join(parts, " · ")
	switch ev.status {
	case TaskQueued:
		organize.State = WorkflowPending
	case TaskRunning:
		if outputEvidence && imagesSettled && previewSettled {
			organize.State = WorkflowRunning
			if organize.Detail == "" {
				organize.Detail = "正在收尾整理输出"
			}
		} else {
			organize.State = WorkflowPending
		}
	case TaskSucceeded:
		organize.State = WorkflowDone
		if organize.Detail == "" {
			organize.Detail = "整理输出完成"
		}
	case TaskFailed:
		switch {
		case metadata.State == WorkflowFailed || identify.State == WorkflowFailed:
			organize.State = WorkflowPending
		case imagesNode.State == WorkflowFailed && !outputEvidence:
			organize.State = WorkflowPending
		default:
			organize.State = WorkflowFailed
			organize.Error = ev.error
			if organize.Error == "" {
				organize.Error = "整理输出失败"
			}
			organize.Retryable = true
		}
	case TaskCancelled:
		if outputEvidence && imagesSettled {
			organize.State = WorkflowCancelled
			organize.Detail = "任务已取消，整理输出已停止"
		} else {
			organize.State = WorkflowPending
		}
	}

	complete := workflowNode{
		ID:         WorkflowNodeComplete,
		Label:      "完成入库",
		State:      WorkflowPending,
		FinishedAt: ev.finishedAt,
	}
	if ev.status == TaskSucceeded {
		complete.State = WorkflowDone
		complete.Detail = "已写入影片库"
	}

	nodes := []workflowNode{identify, metadata, imagesNode}
	if ev.includePreview {
		nodes = append(nodes, previewNode)
	}
	nodes = append(nodes, organize, complete)
	spec := &workflowSpec{Kind: "scrape", Nodes: nodes}
	if ev.includePreview {
		spec.Groups = []workflowGroup{{
			ID:    WorkflowGroupMedia,
			Label: "并行处理",
			Nodes: []string{WorkflowNodeImages, WorkflowNodePreview},
		}}
	}
	return spec
}

// legacyScrapeWorkflowSpec degrades a record with no structured stage fields
// (very old task payload/log rows) to a truthful three-step linear graph driven
// only by the task status. It never fabricates a failed node.
func legacyScrapeWorkflowSpec(ev *workflowEvidence) *workflowSpec {
	identify := workflowNode{ID: WorkflowNodeIdentify, Label: "识别影片", StartedAt: ev.startedAt}
	process := workflowNode{ID: "process", Label: "处理影片"}
	complete := workflowNode{ID: WorkflowNodeComplete, Label: "完成", FinishedAt: ev.finishedAt}
	switch ev.status {
	case TaskQueued:
		identify.State = WorkflowPending
		identify.Detail = "等待开始"
		process.State = WorkflowPending
		complete.State = WorkflowPending
	case TaskRunning:
		identify.State = WorkflowDone
		identify.Detail = "任务已开始"
		process.State = WorkflowRunning
		process.Detail = "正在处理影片"
		complete.State = WorkflowPending
	case TaskSucceeded:
		identify.State = WorkflowDone
		identify.Detail = "任务已开始"
		process.State = WorkflowDone
		process.Detail = "影片处理完成"
		complete.State = WorkflowDone
		complete.Detail = "已写入影片库"
	case TaskFailed:
		identify.State = WorkflowDone
		identify.Detail = "任务已开始"
		process.State = WorkflowFailed
		process.Error = ev.error
		if process.Error == "" {
			process.Error = "影片处理失败"
		}
		process.Retryable = true
		process.Detail = "影片处理失败"
		complete.State = WorkflowPending
	case TaskCancelled:
		identify.State = WorkflowDone
		identify.Detail = "任务已开始"
		process.State = WorkflowCancelled
		process.Detail = "任务已取消"
		complete.State = WorkflowPending
	default:
		identify.State = WorkflowPending
		process.State = WorkflowPending
		complete.State = WorkflowPending
	}
	return &workflowSpec{Kind: "legacy", Nodes: []workflowNode{identify, process, complete}}
}

func workflowCopyNode(ev *workflowEvidence, taskType string) workflowNode {
	node := workflowNode{ID: WorkflowNodeCopy, Label: "补抓简介"}
	copyStatus := workflowMapString(ev.copy, "status")
	copyError := workflowMapString(ev.copy, "error")
	node.Detail = ""
	switch copyStatus {
	case "running":
		if ev.status == TaskCancelled {
			node.State = WorkflowCancelled
			node.Detail = "任务已取消，补抓简介已停止"
		} else {
			node.State = WorkflowRunning
			node.Detail = "正在抓取影片简介"
		}
	case "success":
		node.State = WorkflowDone
		node.Detail = "已获取简介"
		if source := workflowMapString(ev.copy, "source"); source != "" {
			node.Detail = "已获取简介（" + source + "）"
		}
	case "translated":
		node.State = WorkflowDone
		node.Detail = "已获取并翻译简介"
	case "skipped":
		node.State = WorkflowSkipped
		node.Detail = copyError
		if node.Detail == "" {
			node.Detail = "已跳过简介抓取"
		}
	case "translation_failed":
		node.State = WorkflowDone
		node.Detail = "已获取简介，翻译失败保留原文"
	case "failed":
		node.State = WorkflowFailed
		node.Detail = "补抓简介失败"
		node.Error = copyError
		if node.Error == "" {
			node.Error = "补抓简介失败"
		}
		node.Retryable = ev.status == TaskFailed || ev.status == TaskCancelled
	default:
		if taskType == "artwork_repair" {
			// artwork_repair + copy_gap runs the copy flow only after the repair
			// stage succeeds. While progress.copy is empty/disabled the copy
			// branch has not executed, so a repair failure/cancel must never
			// mark it failed or copy the repair error into it.
			switch ev.status {
			case TaskQueued:
				node.State = WorkflowPending
				node.Detail = "等待补抓简介"
			case TaskRunning:
				node.State = WorkflowPending
				node.Detail = "等待补齐图片完成后补抓简介"
			case TaskSucceeded:
				node.State = WorkflowDone
				node.Detail = "简介已写入"
			case TaskFailed:
				node.State = WorkflowSkipped
				node.Detail = "任务在补齐图片阶段失败，未执行补抓简介"
			case TaskCancelled:
				node.State = WorkflowSkipped
				node.Detail = "任务已取消，未执行补抓简介"
			default:
				node.State = WorkflowPending
			}
		} else {
			switch ev.status {
			case TaskQueued:
				node.State = WorkflowPending
				node.Detail = "等待补抓简介"
			case TaskRunning:
				node.State = WorkflowRunning
				node.Detail = "正在抓取影片简介"
			case TaskSucceeded:
				node.State = WorkflowDone
				node.Detail = "简介已写入"
			case TaskFailed:
				node.State = WorkflowFailed
				node.Detail = "补抓简介失败"
				node.Error = ev.error
				if node.Error == "" {
					node.Error = "补抓简介失败"
				}
				node.Retryable = true
			case TaskCancelled:
				node.State = WorkflowCancelled
				node.Detail = "任务已取消"
			default:
				node.State = WorkflowPending
			}
		}
	}
	if summary := MapValue(ev.copy["attempt_summary"]); summary != nil {
		total := workflowInt(summary, "total")
		if total > 0 {
			success := workflowInt(summary, "success")
			node.Progress = &workflowProgress{Done: success, Total: total, Percent: workflowPercent(success, total)}
			if node.Detail == "" {
				node.Detail = fmt.Sprintf("已尝试 %d 个来源", total)
			}
		}
	}
	return node
}

func workflowArtworkNode(ev *workflowEvidence) workflowNode {
	node := workflowNode{ID: WorkflowNodeArtwork, Label: "补齐图片"}
	copyStatus := workflowMapString(ev.copy, "status")
	if copyStatus != "" && copyStatus != "disabled" {
		node.State = WorkflowDone
		node.Detail = "图片补齐完成，继续补抓简介"
		return node
	}
	switch ev.status {
	case TaskQueued:
		node.State = WorkflowPending
		node.Detail = "等待补齐缺失图片"
	case TaskRunning:
		node.State = WorkflowRunning
		node.Detail = "正在补齐缺失图片"
	case TaskSucceeded:
		node.State = WorkflowDone
		node.Detail = "缺失图片已补齐"
	case TaskFailed:
		node.State = WorkflowFailed
		node.Detail = "补齐图片失败"
		node.Error = ev.error
		if node.Error == "" {
			node.Error = "补齐图片失败"
		}
		node.Retryable = true
	case TaskCancelled:
		node.State = WorkflowCancelled
		node.Detail = "任务已取消"
	default:
		node.State = WorkflowPending
	}
	return node
}

func workflowActorNode(ev *workflowEvidence) workflowNode {
	node := workflowNode{ID: WorkflowNodeActor, Label: "补录演员"}
	status := workflowMapString(ev.actor, "status")
	reason := workflowMapString(ev.actor, "reason")
	switch status {
	case "filled":
		node.State = WorkflowDone
		if count := workflowInt(ev.actor, "actress_count"); count > 0 {
			node.Detail = fmt.Sprintf("已补录 %d 位演员", count)
		} else {
			node.Detail = "演员已补录"
		}
	case "skipped":
		node.State = WorkflowSkipped
		node.Detail = reason
		if node.Detail == "" {
			node.Detail = "无需补录演员"
		}
	case "failed":
		node.State = WorkflowFailed
		node.Detail = reason
		node.Error = reason
		if node.Error == "" {
			node.Error = ev.error
		}
		if node.Error == "" {
			node.Error = "补录演员失败"
		}
		node.Retryable = ev.status == TaskFailed || ev.status == TaskCancelled
	default:
		switch ev.status {
		case TaskQueued:
			node.State = WorkflowPending
			node.Detail = "等待补录演员"
		case TaskRunning:
			node.State = WorkflowRunning
			node.Detail = "正在补录演员"
		case TaskSucceeded:
			node.State = WorkflowDone
			node.Detail = "演员已补录"
		case TaskFailed:
			node.State = WorkflowFailed
			node.Detail = "补录演员失败"
			node.Error = ev.error
			if node.Error == "" {
				node.Error = "补录演员失败"
			}
			node.Retryable = true
		case TaskCancelled:
			node.State = WorkflowCancelled
			node.Detail = "任务已取消"
		default:
			node.State = WorkflowPending
		}
	}
	return node
}

func auxiliaryWorkflowSpec(ev *workflowEvidence, taskType string) *workflowSpec {
	identify := workflowNode{
		ID:        WorkflowNodeIdentify,
		Label:     "读取影片",
		State:     WorkflowPending,
		Detail:    "等待开始",
		StartedAt: ev.startedAt,
	}
	if ev.status != TaskQueued {
		identify.State = WorkflowDone
		identify.Detail = "已读取影片任务"
	}

	var branches []workflowNode
	switch taskType {
	case "copy":
		branches = append(branches, workflowCopyNode(ev, taskType))
	case "artwork_repair":
		artwork := workflowArtworkNode(ev)
		copyPhase := ev.itemCopyGap || (workflowMapString(ev.copy, "status") != "" && workflowMapString(ev.copy, "status") != "disabled")
		if copyPhase {
			// artwork_repair with copy_gap: image repair finishes, then the copy
			// flow runs bounded parallel with the preview step (same task id).
			branches = append(branches, artwork, workflowCopyNode(ev, taskType))
		} else {
			branches = append(branches, artwork)
		}
	case "actor_backfill":
		branches = append(branches, workflowActorNode(ev))
	}
	if ev.includePreview {
		branches = append(branches, workflowPreviewNode(ev))
	}
	// Parallel styling only applies when the task really runs its primary
	// branch beside preview extraction (copy / artwork repair / actor backfill).
	if ev.includePreview && len(branches) > 1 {
		for i := range branches {
			branches[i].Group = WorkflowGroupMedia
		}
	} else {
		for i := range branches {
			branches[i].Group = ""
		}
	}

	var nodes []workflowNode
	nodes = append(nodes, identify)
	nodes = append(nodes, branches...)

	complete := workflowNode{
		ID:         WorkflowNodeComplete,
		Label:      "完成",
		FinishedAt: ev.finishedAt,
	}
	switch ev.status {
	case TaskSucceeded:
		complete.State = WorkflowDone
		complete.Detail = "影片资料已写入"
	case TaskFailed:
		complete.State = WorkflowPending
	case TaskCancelled:
		complete.State = WorkflowPending
	default:
		complete.State = WorkflowPending
	}
	nodes = append(nodes, complete)

	spec := &workflowSpec{Kind: taskType, Nodes: nodes}
	var mediaNodes []string
	for _, branch := range branches {
		if branch.Group == WorkflowGroupMedia {
			mediaNodes = append(mediaNodes, branch.ID)
		}
	}
	if len(mediaNodes) > 1 {
		spec.Groups = []workflowGroup{{
			ID:    WorkflowGroupMedia,
			Label: "并行处理",
			Nodes: mediaNodes,
		}}
	}
	return spec
}

func previewTaskWorkflowSpec(ev *workflowEvidence) *workflowSpec {
	identify := workflowNode{
		ID:        WorkflowNodeIdentify,
		Label:     "读取影片",
		State:     WorkflowPending,
		Detail:    "等待开始",
		StartedAt: ev.startedAt,
	}
	if ev.status != TaskQueued {
		identify.State = WorkflowDone
		identify.Detail = "已读取影片任务"
	}
	preview := workflowPreviewNode(ev)
	if ev.status == TaskSucceeded && (preview.State == WorkflowPending || preview.State == WorkflowSkipped) {
		preview.State = WorkflowDone
		if preview.Detail == "" || preview.Detail == "未记录预览生成" {
			preview.Detail = "预览图已就绪"
		}
	}
	complete := workflowNode{
		ID:         WorkflowNodeComplete,
		Label:      "完成",
		FinishedAt: ev.finishedAt,
	}
	switch ev.status {
	case TaskSucceeded:
		complete.State = WorkflowDone
		complete.Detail = "预览任务已完成"
	case TaskFailed:
		if preview.State != WorkflowFailed {
			identify.State = WorkflowDone
			complete.State = WorkflowFailed
			complete.Error = ev.error
			if complete.Error == "" {
				complete.Error = "预览任务失败"
			}
			complete.Retryable = true
		}
	case TaskCancelled:
		complete.State = WorkflowPending
	default:
		complete.State = WorkflowPending
	}
	nodes := []workflowNode{identify, preview, complete}
	return &workflowSpec{Kind: "preview", Nodes: nodes}
}

func workflowCurrent(nodes []workflowNode) string {
	for _, node := range nodes {
		if node.State == WorkflowRunning {
			return node.ID
		}
	}
	for _, node := range nodes {
		if node.State == WorkflowFailed || node.State == WorkflowCancelled {
			return node.ID
		}
	}
	for i := len(nodes) - 1; i >= 0; i-- {
		if nodes[i].State == WorkflowDone {
			return nodes[i].ID
		}
	}
	return ""
}
