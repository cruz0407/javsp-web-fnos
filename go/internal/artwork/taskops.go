package artwork

import (
	"context"
	"os"
	"path/filepath"
	"strings"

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

// GenerateTaskPreview mirrors local_preview.generate with the task defaults
// (FRAME_COLUMNS, DEFAULT_BUDGET_SECONDS, force=false at the call site).
func (s *Service) GenerateTaskPreview(taskID string, item map[string]any, force bool, logf func(string)) (PreviewResult, error) {
	return s.generatePreview(taskID, item, force, previewFrameColumns, previewDefaultBudget, logf)
}

// QueueTaskPreview mirrors local_preview.queue.
func (s *Service) QueueTaskPreview(taskID string, item map[string]any, force bool, logf func(string)) bool {
	return s.queuePreview(taskID, item, force, 0, logf)
}

// WriteTaskCopyNFO mirrors tasks._write_copy_nfo: it updates only the plot
// tags of the film's NFO and returns (path, errorText).
func (s *Service) WriteTaskCopyNFO(task map[string]any, values map[string]string, dvdid string) (string, string) {
	return s.writeCopyNFOForTask(task, values, dvdid)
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

// UpdateCatalogCopy mirrors task_store.update_catalog_copy (the library record
// plot follows the fetched copy).
func (s *Service) UpdateCatalogCopy(ctx context.Context, filmID string, values map[string]string) error {
	_, err := s.updateCatalogCopy(ctx, filmID, values)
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
