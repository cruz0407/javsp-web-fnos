package artwork

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"javsp-go/internal/httpsrv"
	"javsp-go/internal/tasks"
)

// This file exposes the artwork/preview/copy/retry operations the taskscan
// task handlers reuse (task_type copy / preview / artwork_repair). Every
// function below is a thin exported wrapper over the existing local_preview,
// nfo_copy, manual_copy, cover retry and catalog copy ports: the handlers must
// not re-implement ffmpeg/collage/NFO logic, and the preview locks/cache stay
// shared with the HTTP routes that own the same task ids.

// PreviewGapInfo mirrors local_preview.preview_gap's result dict.
type PreviewGapInfo struct {
	Path     string
	Missing  bool
	Shared   bool
	ReadOnly bool
	Reason   string
}

// ResolveTaskVideo mirrors local_preview.resolve_video: organized output
// first, then the original inputs, then the path mappings.
func (s *Service) ResolveTaskVideo(item map[string]any) string {
	return s.previewResolveVideo(item)
}

// TaskPreviewGap mirrors local_preview.preview_gap (read-only completeness
// probe for the film's preview.jpg convention).
func (s *Service) TaskPreviewGap(video string) PreviewGapInfo {
	folder := filepath.Dir(video)
	shared := previewSharedFolder(folder)
	writable := previewWritable(folder)
	target := filepath.Join(folder, previewName)
	present := false
	if !shared {
		if info, err := os.Stat(target); err == nil && !info.IsDir() {
			present = tasks.ValidateImage(target)
		}
	}
	present = present && !shared
	reason := ""
	switch {
	case present:
		reason = ""
	case shared:
		reason = "同目录多片，preview.jpg 不能共用，预览图按任务生成到本地缓存"
	case !writable:
		reason = "目录只读，预览图生成到本地缓存"
	default:
		reason = "缺少 preview.jpg"
	}
	return PreviewGapInfo{Path: target, Missing: !present, Shared: shared, ReadOnly: !writable, Reason: reason}
}

// previewFilmWait bounds how long the synchronous "preview" task handler
// joins an already running generation of the same film before giving up.
// A variable so tests can shorten the join window.
var previewFilmWait = 330 * time.Second

// previewFilmBusyMessage is returned when another task kept the film's
// single-flight for longer than previewFilmWait.
const previewFilmBusyMessage = "影片预览图正在其他任务中生成，请稍后重试"

// GenerateTaskPreview mirrors local_preview.generate with the task defaults
// (FRAME_COLUMNS, DEFAULT_BUDGET_SECONDS, force=false at the call site). 257:
// primary tasks run it as an internal step on their own task id; it claims the
// film-level single-flight (joining any concurrent generation for the same
// film) and re-checks the preview gap so a preview.jpg produced while waiting
// is reused instead of overwritten.
func (s *Service) GenerateTaskPreview(taskID string, item map[string]any, force bool, logf func(string)) (PreviewResult, error) {
	return s.GenerateTaskPreviewContext(context.Background(), taskID, item, force, logf)
}

// GenerateTaskPreviewContext is GenerateTaskPreview with a cancellable context:
// the preview step inside a primary task uses it so a failed/cancelled primary
// task stops its ffprobe/ffmpeg work before the task records its terminal
// state. It keeps the same film single-flight, gap re-check and ffmpeg slot
// cap as the background queue.
func (s *Service) GenerateTaskPreviewContext(ctx context.Context, taskID string, item map[string]any, force bool, logf func(string)) (PreviewResult, error) {
	return s.generateTaskPreviewTo(ctx, taskID, item, force, false, logf)
}

// generateTaskPreviewTo is the shared entry point of the task-owned preview
// step: staged=false is GenerateTaskPreviewContext (target in the film folder or
// cache), staged=true is GenerateTaskPreviewStaged (364, extraction into the
// task's preview cache entry for the scrape primary's parallel step).
func (s *Service) generateTaskPreviewTo(ctx context.Context, taskID string, item map[string]any, force, staged bool, logf func(string)) (PreviewResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return PreviewResult{}, &PreviewError{Message: "预览图生成已停止"}
	}
	// H-1: auxiliary tasks (copy / actor_backfill / artwork_repair / preview)
	// share the linked film's preview identity. Resolve once up front so the
	// preview state file, cache target and task fingerprint are written under
	// the same (film id, film record) the detail decoration and /preview routes
	// read from; unresolved tasks keep their own id on both sides.
	taskID, item = s.resolveAuxiliaryPreviewTarget(ctx, taskID, item)
	video := s.previewResolveVideo(item)
	release, ok := s.acquirePreviewFilmContext(ctx, taskID, video, previewFilmWait)
	if !ok {
		if ctx.Err() != nil {
			return PreviewResult{}, &PreviewError{Message: "预览图生成已停止"}
		}
		return PreviewResult{}, &PreviewError{Message: previewFilmBusyMessage}
	}
	defer release()
	if ctx.Err() != nil {
		return PreviewResult{}, &PreviewError{Message: "预览图生成已停止"}
	}
	if !force && video != "" && !s.TaskPreviewGap(video).Missing {
		return PreviewResult{Status: "done", Reused: true, Columns: previewFrameColumns}, nil
	}
	// Share the local preview ffmpeg slot cap with the background queuePreview
	// jobs so a task's internal preview step can never flood ffmpeg and starve
	// the task's own image downloads running alongside it.
	select {
	case s.previewSlots <- struct{}{}:
		defer func() { <-s.previewSlots }()
	case <-ctx.Done():
		return PreviewResult{}, &PreviewError{Message: "预览图生成已停止"}
	}
	return s.generatePreviewContextTo(ctx, taskID, item, force, previewFrameColumns, previewDefaultBudget, staged, logf)
}

// ResumeTaskPreview schedules the missing preview for a task recovered after a
// restart (M-1). It skips the queue when a current generated/manual preview is
// already available, so startup recovery neither duplicates a preview job nor
// overwrites an already-done preview state.
func (s *Service) ResumeTaskPreview(taskID string, item map[string]any) bool {
	if s == nil || item == nil {
		return false
	}
	taskID, item = s.resolveAuxiliaryPreviewTarget(context.Background(), taskID, item)
	if strings.TrimSpace(taskID) == "" {
		return false
	}
	// 364: a scrape whose parallel preview step extracted into the staged cache
	// before the restart already has its collage; publish it to the film's final
	// target instead of queueing a second extraction.
	if published, ok := s.PublishStagedTaskPreview(taskID, item); ok && published.Path != "" {
		return false
	}
	if s.previewPath(taskID, item) != "" {
		return false
	}
	video := s.previewResolveVideo(item)
	if video == "" {
		return false
	}
	if !s.TaskPreviewGap(video).Missing {
		return false
	}
	return s.queuePreview(taskID, item, false, 0, nil)
}

// QueueTaskPreview mirrors local_preview.queue.
func (s *Service) QueueTaskPreview(taskID string, item map[string]any, force bool, logf func(string)) bool {
	return s.queuePreview(taskID, item, force, 0, logf)
}

// QueueScrapePreview is the legacy 207 background-queue helper: it queues the
// film's missing preview.jpg into the local background generator and returns
// the single log line to append ("" = nothing to log). 257 production tasks use
// GenerateTaskPreview synchronously inside the primary task instead; this helper
// remains for compatibility/background callers and keeps the gap probe and
// film-level single-flight.
func (s *Service) QueueScrapePreview(item map[string]any) string {
	if item == nil {
		return ""
	}
	taskID := stringOf(item["id"])
	if taskID == "" {
		return ""
	}
	video := s.previewResolveVideo(item)
	if video == "" {
		return "预览图未生成：未找到本地视频文件"
	}
	if !s.TaskPreviewGap(video).Missing {
		return "预览图已存在，跳过生成"
	}
	if s.queuePreview(taskID, item, false, 0, nil) {
		return "影片预览图已加入后台生成队列"
	}
	return "影片预览图已在生成中，未重复排队"
}

// WriteTaskCopyNFO mirrors tasks._write_copy_nfo: it updates only the plot
// tags of the film's NFO and returns (path, errorText).
func (s *Service) WriteTaskCopyNFO(task map[string]any, values map[string]string, dvdid string) (string, string) {
	return s.writeCopyNFOForTask(task, values, dvdid)
}

// WriteTaskActorsNFO rewrites only the <actor> tags of the task's NFO (#215
// actor backfill) and returns (path, errorText). The task's nfo_file wins over
// the folder-derived NFO path so a discovered NFO is never confused with a
// sibling film's file.
func (s *Service) WriteTaskActorsNFO(task map[string]any, actors []any) (string, string) {
	path := strings.TrimSpace(stringOf(task["nfo_file"]))
	if path == "" {
		path = metadataNFOPath(task)
	}
	if err := writeActorsNFO(path, actors); err != nil {
		return path, formatNFOError(err)
	}
	return path, ""
}

// ManualCopyEntry mirrors manual_copy.get(code): the per-identity manual
// protection record (title/plot). nil means the code has no manual entry.
func (s *Service) ManualCopyEntry(dvdid string) map[string]any {
	identity := manualIdentity(dvdid, nil)
	if identity == "" {
		return nil
	}
	store := newManualCopyStore(s)
	s.manualCopyMu.Lock()
	defer s.manualCopyMu.Unlock()
	if record := asMap(store.read()[identity]); record != nil {
		return deepCopyMap(record)
	}
	return nil
}

// UpdateCatalogCopy updates the library record after an automatic plot
// backfill; it refreshes normal metadata without marking the plot as a manual
// override (mirrors task_store.update_catalog_copy(..., manual=False)).
func (s *Service) UpdateCatalogCopy(ctx context.Context, filmID string, values map[string]string) error {
	_, err := s.updateCatalogCopy(ctx, filmID, values, false)
	return err
}

// NFOTitle returns the NFO's <title> text. ok=false mirrors an ET.ParseError or
// an unreadable file; a missing title yields ("", true).
func NFOTitle(path string) (string, bool) {
	root, valid := parseNFOTree(path)
	if !valid {
		return "", false
	}
	for _, child := range root.childTags("title") {
		return child.Text, true
	}
	return "", true
}

// DownloadTaskImage mirrors tasks._download_retry_image: one validated image
// download to destination (atomic .part + rename, 32 MiB cap).
func (s *Service) DownloadTaskImage(ctx context.Context, rawURL, destination string) (bool, error) {
	return s.downloadRetryImage(ctx, rawURL, destination, nil)
}

// PickTaskCover mirrors tasks._pick_retry_cover: probe the candidate URLs and
// publish the best landscape image to destination. false means no candidate
// produced a usable image (Python returns None).
func (s *Service) PickTaskCover(ctx context.Context, urls []string, destination string) bool {
	choice, err := s.pickRetryCover(ctx, urls, destination)
	return err == nil && choice != nil
}

// RebuildTaskPoster mirrors tasks._rebuild_retry_poster.
func RebuildTaskPoster(fanartFile, posterFile string) error {
	return rebuildRetryPoster(fanartFile, posterFile)
}

// CopyAttemptStatusLabel mirrors copy_crawlers.attempt_status_label.
func CopyAttemptStatusLabel(status string) string {
	if label, ok := copyAttemptLabels[strings.TrimSpace(status)]; ok {
		return label
	}
	return "已跳过"
}

// CopySourceLabel mirrors copy_crawlers.source_label.
func CopySourceLabel(name string) string { return copySourceLabel(name) }

// SummarizeCopyAttempts mirrors copy_crawlers.summarize_attempts.
func SummarizeCopyAttempts(attempts []map[string]any) *httpsrv.OrderedMap {
	return summarizeAttempts(attempts)
}

// copyAttemptLabels mirrors copy_crawlers._ATTEMPT_LABELS.
var copyAttemptLabels = map[string]string{
	"not_found": "未收录", "empty_plot": "同片无简介", "wrong_code": "返回了其他番号",
	"missing_plot": "详情缺少简介", "timeout": "请求超时", "blocked": "站点拒绝访问",
	"unavailable": "服务暂不可用", "manual_verification": "需要人工验证",
	"network_error": "无法连接", "parse_error": "页面解析异常", "http_error": "请求失败",
	"invalid": "请求无法执行", "failed": "抓取失败", "skipped": "未命中",
	"success": "已采用",
}
