package wire

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"javsp-go/internal/artwork"
	"javsp-go/internal/tasks"
)

// 364: the scrape primary's internal local preview step runs in parallel with
// the Python worker (metadata crawl + image download) on the same task id.
//
// Before 364 the preview only ran in onTaskFinish, i.e. after the whole Python
// scrape (metadata, images, NFO, file organizer) had finished, even though the
// workflow graph draws "图片下载" and "预览抽帧" as a parallel branch. The step
// below starts right after the task row is persisted as running and before the
// worker process is spawned, writes the normal preview state (so the workflow
// preview node reports running/done), and is joined by onTaskFinish before the
// terminal succeeded state is persisted.
//
// Concurrency boundary: the step belongs to the running film's own primary task
// (same task id, never a separate preview task/card) and starts only when the
// task carries preview_gap (a missing preview.jpg). Queued films are never
// prefetched. ffmpeg work stays behind the existing preview slot cap and film
// single-flight in artwork.
//
// The scrape has not organized the video yet when the step starts, so the
// collage is extracted into the task's preview cache entry (staged) and
// published to the film's final preview target by onTaskFinish once the scrape
// result (organized video + output folder) is known. A missing/gone video, an
// existing preview.jpg, a preview failure or a changed video never alter the
// scrape result: they are log-only.

// scrapePreviewStep is one running internal preview step of a scrape primary.
// It never creates a separate task or card.
type scrapePreviewStep struct {
	cancel  context.CancelFunc
	done    chan struct{}
	watcher *tasks.TaskGoneWatcher

	mu      sync.Mutex
	lines   []string
	result  artwork.PreviewResult
	err     error
	preDone bool // early skip/missing-video branch: lines are already final
	started bool // a background extraction worker actually started
}

// scrapePreviewSnapshot freezes the task fields the preview step reads. The
// progress.output projection mirrors taskscan.previewStepSnapshot so the
// preview state fingerprint matches the record the detail path reads.
func scrapePreviewSnapshot(task tasks.Task) (map[string]any, bool) {
	clone := task.Clone()
	if clone == nil {
		return nil, false
	}
	item := map[string]any(clone)
	item["progress"] = tasks.TaskProgress(clone, clone.Strings("log_tail"))
	return item, true
}

// scrapePreviewStepFor returns the registered step for taskID (nil when none).
func (a *App) scrapePreviewStepFor(taskID string) *scrapePreviewStep {
	a.previewStepsMu.Lock()
	defer a.previewStepsMu.Unlock()
	return a.previewSteps[taskID]
}

// takeScrapePreviewStep removes and returns the registered step for taskID.
func (a *App) takeScrapePreviewStep(taskID string) *scrapePreviewStep {
	a.previewStepsMu.Lock()
	defer a.previewStepsMu.Unlock()
	step := a.previewSteps[taskID]
	delete(a.previewSteps, taskID)
	return step
}

// onTaskStart is the tasks.ManagerConfig.OnStart hook: it starts the internal
// preview step of a scrape primary task once its row is running and before the
// Python worker is spawned, so preview extraction runs in parallel with the
// metadata crawl and image downloads.
func (a *App) onTaskStart(task tasks.Task) {
	if a == nil || task == nil || a.Artwork == nil || a.Tasks == nil {
		return
	}
	if taskType := task.String("task_type"); taskType != "" && taskType != "scrape" {
		return
	}
	if !task.Bool("preview_gap") {
		return
	}
	taskID := strings.TrimSpace(task.ID())
	if taskID == "" || a.scrapePreviewStepFor(taskID) != nil {
		return
	}
	snapshot, ok := scrapePreviewSnapshot(task)
	if !ok {
		return
	}
	step := &scrapePreviewStep{done: make(chan struct{})}
	var ctx context.Context
	video := a.Artwork.ResolveTaskVideo(snapshot)
	switch {
	case video == "":
		step.lines = []string{"预览图未生成：未找到本地视频文件"}
		step.preDone = true
	case !a.Artwork.TaskPreviewGap(video).Missing:
		step.lines = []string{"预览图已存在，跳过生成"}
		step.result = artwork.PreviewResult{Status: "done", Reused: true}
		step.preDone = true
	default:
		// H-2 parity: the extraction context is cancelled as soon as the task row
		// turns cancelled or disappears from the store, so a Cancel/Delete stops
		// ffprobe/ffmpeg promptly even while the Python worker is still exiting.
		watcher := tasks.WatchTaskGone(context.Background(), a.Tasks, taskID, 0)
		step.watcher = watcher
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(watcher.Context())
		step.cancel = cancel
		step.started = true
	}
	// One step per task id: a duplicate start (requeue/recovery in the same
	// process or a repeated RunTask) reuses the registered step instead of
	// extracting the same film twice.
	a.previewStepsMu.Lock()
	if a.previewSteps == nil {
		a.previewSteps = map[string]*scrapePreviewStep{}
	}
	if _, exists := a.previewSteps[taskID]; exists {
		a.previewStepsMu.Unlock()
		if step.watcher != nil {
			step.watcher.Stop()
		}
		return
	}
	a.previewSteps[taskID] = step
	a.previewStepsMu.Unlock()
	if step.preDone {
		close(step.done)
		return
	}
	if step.started {
		go a.runScrapePreviewStep(ctx, taskID, snapshot, step)
	}
}

// runScrapePreviewStep extracts the staged collage in the background and closes
// step.done when the step settled (success, failure or cancellation).
func (a *App) runScrapePreviewStep(ctx context.Context, taskID string, snapshot map[string]any, step *scrapePreviewStep) {
	defer close(step.done)
	defer step.watcher.Stop()
	defer step.cancel()
	logf := func(line string) {
		step.mu.Lock()
		step.lines = append(step.lines, line)
		step.mu.Unlock()
	}
	result, err := a.Artwork.GenerateTaskPreviewStaged(ctx, taskID, snapshot, logf)
	step.mu.Lock()
	step.result = result
	step.err = err
	step.mu.Unlock()
}

// wait blocks until the step settled and returns its collected log lines and
// outcome.
func (p *scrapePreviewStep) wait() ([]string, artwork.PreviewResult, error) {
	if p == nil {
		return nil, artwork.PreviewResult{}, nil
	}
	<-p.done
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.lines...), p.result, p.err
}

// onTaskStop is the tasks.ManagerConfig.OnStop hook: when the scrape worker
// phase ends without OnFinish joining the step (failed, cancelled, deleted or a
// startup failure before the worker spawned) it cancels the extraction and
// waits for its ffmpeg process/release, so no preview outlives the task.
func (a *App) onTaskStop(task tasks.Task) {
	if a == nil || task == nil {
		return
	}
	step := a.takeScrapePreviewStep(strings.TrimSpace(task.ID()))
	if step == nil || !step.started {
		return
	}
	running := true
	select {
	case <-step.done:
		running = false
	default:
	}
	if running && step.cancel != nil {
		step.cancel()
	}
	_, _, _ = step.wait()
	if step.watcher != nil {
		step.watcher.Stop()
	}
	if !running || task.Status() == tasks.TaskSucceeded {
		return
	}
	logs := tasks.ToStrings(task["log_tail"])
	logs = append(logs, "本地预览图生成已停止；已生成的文件保留")
	task["log_tail"] = logs
}

// joinScrapePreviewStep waits for the step started in onTaskStart, publishes
// its staged collage into the film's final preview location and folds the step
// outcome into the task's logs (the manager then persists the terminal state).
// stopped=true mirrors queueLocalPreview's contract: the task was cancelled or
// deleted while the preview ran, so post-success hooks (fnOS auto-sync) must
// not run and the manager records cancelled.
func (a *App) joinScrapePreviewStep(task tasks.Task, step *scrapePreviewStep) (stopped bool) {
	taskID := strings.TrimSpace(task.ID())
	appendLog := func(entries ...string) {
		if len(entries) == 0 {
			return
		}
		logs := tasks.ToStrings(task["log_tail"])
		logs = append(logs, entries...)
		task["log_tail"] = logs
	}
	defer func() {
		if recover() != nil {
			appendLog("本地预览图生成失败，已保留刮削结果")
		}
	}()
	lines, result, err := step.wait()
	gone := false
	if step.watcher != nil {
		gone = step.watcher.Gone()
	}
	if !gone && a.Tasks != nil {
		if record, recErr := a.Tasks.Record(context.Background(), taskID, false); recErr == nil {
			if record == nil || record.Status() == tasks.TaskCancelled {
				gone = true
			}
		}
	}
	if gone {
		appendLog("本地预览图生成已停止；已生成的文件保留")
		return true
	}
	if step.preDone {
		// The step stopped before extraction (a preview.jpg next to the source
		// video, or no resolvable video at start). Re-check against the final
		// scrape record: when the video was organized into an output folder, a
		// stale preview.jpg next to the folder it left does not satisfy the film,
		// so the existing synchronous final preview path runs instead.
		if snapshot, ok := scrapePreviewSnapshot(task); ok {
			if video := a.Artwork.ResolveTaskVideo(snapshot); video != "" && a.Artwork.TaskPreviewGap(video).Missing {
				return a.queueLocalPreview(task)
			}
		}
		appendLog(lines...)
		if result.Reused && a.Tasks != nil {
			_, _ = a.Tasks.ReconcilePairedPreviewChildren(context.Background(), taskID, "主任务完成时预览图已存在")
		}
		return false
	}
	appendLog(lines...)
	if err != nil {
		if len(lines) == 0 || !strings.Contains(lines[len(lines)-1], "失败") {
			appendLog("本地预览图生成失败：" + err.Error())
		}
		return false
	}
	if result.Reused {
		appendLog("预览图已存在，跳过生成")
		if a.Tasks != nil {
			_, _ = a.Tasks.ReconcilePairedPreviewChildren(context.Background(), taskID, "主任务完成时预览图已存在")
		}
		return false
	}
	// The scrape result now carries the organized video and its output folder:
	// publish the staged collage there. When the staged collage no longer
	// matches the film's video (or the video is gone) fall back to the existing
	// synchronous final preview path so a succeeded scrape never loses the
	// preview.jpg it used to get from OnFinish.
	snapshot, ok := scrapePreviewSnapshot(task)
	if !ok {
		return a.queueLocalPreview(task)
	}
	published, ok := a.Artwork.PublishStagedTaskPreview(taskID, snapshot)
	if !ok {
		return a.queueLocalPreview(task)
	}
	appendLog(fmt.Sprintf("本地预览图已生成：%d/%d 帧", published.FramesDone, published.FramesTotal))
	if a.Tasks != nil {
		_, _ = a.Tasks.ReconcilePairedPreviewChildren(context.Background(), taskID, "主任务已生成预览图")
	}
	return false
}
