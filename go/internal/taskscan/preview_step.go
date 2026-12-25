package taskscan

import (
	"context"
	"fmt"
	"sync"

	"javsp-go/internal/artwork"
	"javsp-go/internal/tasks"
)

// taskPreviewStep is the internal preview step of a primary task (257): the
// preview runs on the same task id while the handler does its copy/actor/
// artwork work, and the handler joins it before persisting a terminal status.
// It never creates a separate task or card.
type taskPreviewStep struct {
	cancel  context.CancelFunc
	done    chan struct{}
	watcher *tasks.TaskGoneWatcher

	mu      sync.Mutex
	lines   []string
	result  artwork.PreviewResult
	err     error
	preDone bool // early skip/missing-video branch: lines are already final
	started bool // a background preview worker actually started
}

// previewStepSnapshot builds the immutable item the preview worker reads. The
// progress.output projection mirrors TaskProgress/detail so the preview state
// fingerprint (which includes progress.output.save_dir) matches the final
// detail record.
func previewStepSnapshot(task tasks.Task) map[string]any {
	clone := task.Clone()
	item := map[string]any(clone)
	item["progress"] = tasks.TaskProgress(clone, clone.Strings("log_tail"))
	return item
}

// startTaskPreviewStep starts one bounded local preview step for the current
// task if its preview.jpg is missing. It returns nil when the call site should
// not run a preview step (preview_gap false or already complete).
func (s *Service) startTaskPreviewStep(task tasks.Task) *taskPreviewStep {
	if s == nil || s.artwork == nil || task == nil || !task.Bool("preview_gap") {
		return nil
	}
	step := &taskPreviewStep{done: make(chan struct{})}
	item := previewStepSnapshot(task)
	video := s.artwork.ResolveTaskVideo(item)
	if video == "" {
		step.lines = []string{"预览图未生成：未找到本地视频文件"}
		step.preDone = true
		close(step.done)
		return step
	}
	if !s.artwork.TaskPreviewGap(video).Missing {
		step.lines = []string{"预览图已存在，跳过生成"}
		step.result = artwork.PreviewResult{Status: "done", Reused: true}
		step.preDone = true
		close(step.done)
		return step
	}
	// H-2: the preview runs with a context that is cancelled as soon as the
	// task row turns cancelled or disappears from the store (not merely when a
	// handler checks its in-memory status). This stops ffprobe/ffmpeg promptly
	// even while the handler is still busy or the join is waiting.
	watcher := tasks.WatchTaskGone(context.Background(), s.store, task.ID(), 0)
	step.watcher = watcher
	ctx, cancel := context.WithCancel(watcher.Context())
	step.cancel = cancel
	step.started = true
	taskID := task.ID()
	go func() {
		defer close(step.done)
		defer watcher.Stop()
		defer cancel()
		logf := func(line string) {
			step.mu.Lock()
			step.lines = append(step.lines, line)
			step.mu.Unlock()
		}
		result, err := s.artwork.GenerateTaskPreviewContext(ctx, taskID, item, false, logf)
		step.mu.Lock()
		step.result = result
		step.err = err
		step.mu.Unlock()
	}()
	return step
}

// waitResult waits for the preview step and returns its log lines plus the
// terminal outcome. It never blocks longer than the bounded probe retry,
// extraction budget and ffmpeg slot wait used by GenerateTaskPreview, and the
// watcher cancellation unblocks a cancelled/deleted task's blocked preview.
func (p *taskPreviewStep) waitResult() ([]string, artwork.PreviewResult, error) {
	if p == nil {
		return nil, artwork.PreviewResult{}, nil
	}
	<-p.done
	p.mu.Lock()
	defer p.mu.Unlock()
	lines := append([]string(nil), p.lines...)
	if p.preDone {
		return lines, p.result, p.err
	}
	if p.err != nil {
		lines = append(lines, "本地预览图生成失败："+p.err.Error())
	} else if p.result.Reused {
		lines = append(lines, "预览图已存在，跳过生成")
	} else {
		lines = append(lines, fmt.Sprintf("本地预览图已生成：%d/%d 帧", p.result.FramesDone, p.result.FramesTotal))
	}
	return lines, p.result, p.err
}

// stopTaskPreviewStep cancels a running preview step and waits for its ffmpeg
// process/release before a deleted task finishes without persisting.
func stopTaskPreviewStep(step *taskPreviewStep) {
	if step == nil || !step.started {
		return
	}
	if step.cancel != nil {
		step.cancel()
	}
	_, _, _ = step.waitResult()
	if step.watcher != nil {
		step.watcher.Stop()
	}
}

// joinTaskPreviewStep folds the preview step outcome into the primary task's
// logs. A succeeded primary waits for the preview; a failed/cancelled primary
// cancels it and waits for its ffmpeg process/release before persisting. While
// waiting it detects a store-side cancellation/deletion (via the step watcher,
// plus a final store check for the pre-skipped branch) and converts the task to
// cancelled instead of letting a later persist report succeeded.
func (s *Service) joinTaskPreviewStep(task tasks.Task, step *taskPreviewStep, logs []string) []string {
	if step == nil {
		return logs
	}
	if task.Status() == tasks.TaskSucceeded {
		lines, result, err := step.waitResult()
		gone, deleted := false, false
		if step.watcher != nil {
			deleted = step.watcher.Deleted()
			gone = deleted || step.watcher.Cancelled()
		}
		if !gone && s != nil {
			deletedNow, cancelledNow := s.taskGone(context.Background(), task.ID())
			if deletedNow || cancelledNow {
				gone = true
				deleted = deletedNow
			}
		}
		if gone {
			if !deleted {
				task["status"] = tasks.TaskCancelled
				task["error"] = nil
				task["finished_at"] = tasks.NowISO()
			}
			return append(logs, "本地预览图生成已停止；已生成的文件保留")
		}
		if err == nil && result.Status == "done" && s != nil && s.store != nil {
			_, _ = s.store.ReconcilePairedPreviewChildren(context.Background(), task.ID(), "主任务已生成预览图")
		}
		return append(logs, lines...)
	}
	if !step.started {
		return append(logs, step.lines...)
	}
	if step.cancel != nil {
		step.cancel()
	}
	_, _, _ = step.waitResult()
	if step.watcher != nil {
		step.watcher.Stop()
	}
	return append(logs, "本地预览图生成已停止；已生成的文件保留")
}
