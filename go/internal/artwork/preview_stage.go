package artwork

import (
	"context"
	"os"
	"strings"

	"javsp-go/internal/tasks"
)

// 364: parallel internal preview of a scrape primary task.
//
// The scrape primary starts its local preview step before the Python worker
// crawls metadata or downloads images. At that moment the film's final output
// folder is still unknown (JavSP derives it from the scraped metadata and moves
// the video into it at the end of the run), and the source folder is about to
// lose the video. Writing preview.jpg next to the source file would therefore
// leave a stray collage in a folder the film leaves and would not satisfy the
// final film's preview gap.
//
// The parallel step therefore extracts into the task's preview cache entry and
// marks the terminal state staged=true. previewPublicStatus/previewPath report
// a staged collage as done while the film's video content (size + mtime, which
// a same-filesystem rename preserves) still matches the staged source record.
// Once the scrape succeeded and its organized video/save_dir are known,
// PublishStagedTaskPreview moves the collage to the film's final target
// (preview.jpg in the output folder, or the per-film cache entry for a shared
// or read-only folder) and rewrites the state so it is current for the final
// task record exactly like a preview generated after the scrape.

// GenerateTaskPreviewStaged is GenerateTaskPreviewContext for the scrape
// primary's parallel preview step (364). It keeps the same film single-flight,
// gap re-check, ffmpeg slot cap and cancellation contract, but writes the
// collage into the task's preview cache entry and marks the done state staged.
func (s *Service) GenerateTaskPreviewStaged(ctx context.Context, taskID string, item map[string]any, logf func(string)) (PreviewResult, error) {
	return s.generateTaskPreviewTo(ctx, taskID, item, false, true, logf)
}

// previewStagedCurrent reports whether state holds a staged collage (364) that
// is still valid for the film's current video: the staged target exists and the
// resolved video's content identity (size + mtime, renamed by the organizer)
// matches the source record the collage was extracted from.
func (s *Service) previewStagedCurrent(state map[string]any, video string) bool {
	if len(state) == 0 || !tasks.ToBool(state["staged"]) || stringOf(state["status"]) != "done" {
		return false
	}
	target := stringOf(state["target"])
	if target == "" || !fileExists(target) || video == "" {
		return false
	}
	current, err := previewSourceRecord(video)
	if err != nil {
		return false
	}
	return samePreviewContent(asMap(state["source"]), current)
}

// samePreviewContent compares the content identity of two preview source
// records (size + mtime_ns). The path is deliberately ignored: the file
// organizer renames the video into the output folder, which keeps both.
func samePreviewContent(left, right map[string]any) bool {
	if left == nil || right == nil {
		return false
	}
	return int64Of(left["size"], -1) == int64Of(right["size"], -2) &&
		int64Of(left["mtime_ns"], -1) == int64Of(right["mtime_ns"], -2)
}

// PublishStagedTaskPreview publishes a staged task preview (364) to the film's
// final target now that item carries the scrape result (organized video and
// output save_dir). It returns the final result and true when the collage was
// published (or already sat at the final target). false means there is no
// staged collage, the video is gone, or the video content no longer matches the
// staged source (the caller then runs the normal preview path).
func (s *Service) PublishStagedTaskPreview(taskID string, item map[string]any) (PreviewResult, bool) {
	if s == nil || item == nil {
		return PreviewResult{}, false
	}
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return PreviewResult{}, false
	}
	lock := s.previewTaskLock(taskID)
	lock.Lock()
	defer lock.Unlock()
	state := s.loadPreviewState(taskID)
	if stringOf(state["status"]) != "done" || !tasks.ToBool(state["staged"]) {
		return PreviewResult{}, false
	}
	video := s.previewResolveVideo(item)
	if video == "" {
		return PreviewResult{}, false
	}
	finalSource, err := previewSourceRecord(video)
	if err != nil {
		return PreviewResult{}, false
	}
	if !samePreviewContent(asMap(state["source"]), finalSource) {
		return PreviewResult{}, false
	}
	stagedTarget := stringOf(state["target"])
	if stagedTarget == "" || !fileExists(stagedTarget) {
		return PreviewResult{}, false
	}
	target := s.previewTargetPath(taskID, item, video, finalSource)
	if target != stagedTarget {
		data, readErr := os.ReadFile(stagedTarget)
		if readErr != nil {
			return PreviewResult{}, false
		}
		if writeErr := atomicWriteBytes(target, data, ".preview-", ".tmp"); writeErr != nil {
			return PreviewResult{}, false
		}
	}
	framesDone := intOf(state["frames_done"], 0)
	framesTotal := intOf(state["frames_total"], 0)
	columns := clampInt(intOf(state["columns"], previewFrameColumns), 1, previewMaxFrames)
	now := nowISOAt(s.now)
	startedAt := stringOf(state["started_at"])
	if startedAt == "" {
		startedAt = now
	}
	s.writePreviewState(taskID, map[string]any{
		"status": "done", "stage": "done", "error": "",
		"frames_done": framesDone, "frames_total": framesTotal,
		"source": finalSource, "task_fingerprint": previewTaskFingerprint(item),
		"metadata": state["metadata"], "columns": columns,
		"target": target, "owner": "generated",
		"output_digest": fileDigestHex(target),
		"started_at":    startedAt, "finished_at": now,
	})
	if target != stagedTarget {
		_ = os.Remove(stagedTarget)
	}
	s.touchArtworkVersion(context.Background(), taskID, item)
	return PreviewResult{
		Status: "done", FramesDone: framesDone, FramesTotal: framesTotal,
		Path: target, Columns: columns,
	}, true
}
