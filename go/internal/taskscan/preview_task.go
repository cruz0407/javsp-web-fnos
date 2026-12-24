package taskscan

import (
	"context"
	"errors"
	"strconv"

	"javsp-go/internal/artwork"
	"javsp-go/internal/tasks"
)

// runPreviewTask mirrors tasks._run_preview_task: fill only a missing
// preview.jpg through the local (no-network) preview backend, registered as the
// "preview" Manager handler for smart-plan children and retries.
func (s *Service) runPreviewTask(ctx context.Context, m *tasks.Manager, task tasks.Task) error {
	taskID := task.ID()
	logs := tasks.ToStrings(task["log_tail"])
	appendLog := func(lines ...string) { logs = append(logs, lines...) }

	deleted, cancelled := s.taskGone(ctx, taskID)
	if deleted || cancelled {
		return nil
	}
	task["status"] = tasks.TaskRunning
	task["started_at"] = tasks.NowISO()
	if err := s.persistHandlerTask(ctx, task); err != nil {
		return err
	}

	// Python's finally: block always writes the cleaned log tail, the progress
	// snapshot and the final status, even for the skip/failure branches.
	finish := func() error { return s.finishHandlerTask(ctx, task, logs) }

	video := s.artwork.ResolveTaskVideo(map[string]any(task))
	if video == "" {
		message := "未找到可用的本地视频文件，请确认影片未移走且当前环境可以访问该目录"
		task["status"] = tasks.TaskFailed
		task["error"] = message
		appendLog("本地预览图生成失败：" + message)
		return finish()
	}
	gap := s.artwork.TaskPreviewGap(video)
	if !gap.Missing {
		appendLog("预览图已存在，跳过生成")
		task["status"] = tasks.TaskSucceeded
		task["error"] = nil
		task["finished_at"] = tasks.NowISO()
		return finish()
	}
	result, err := s.artwork.GenerateTaskPreview(taskID, map[string]any(task), false, func(line string) {
		appendLog(line)
	})
	if err != nil {
		var previewErr *artwork.PreviewError
		if errors.As(err, &previewErr) {
			task["status"] = tasks.TaskFailed
			task["error"] = previewErr.Error()
			appendLog("本地预览图生成失败：" + previewErr.Error())
			return finish()
		}
		task["status"] = tasks.TaskFailed
		task["error"] = "本地预览图生成失败，请查看服务日志"
		appendLog("本地预览图生成失败，请查看服务日志")
		return finish()
	}
	if s.handlerCancelled(ctx, taskID) {
		task["status"] = tasks.TaskCancelled
		task["error"] = nil
		appendLog("预览图生成已停止；已生成的文件保留")
		return finish()
	}
	if result.Reused {
		appendLog("预览图已存在，跳过生成")
	} else {
		appendLog("本地预览图已生成：" + strconv.Itoa(result.FramesDone) + "/" + strconv.Itoa(result.FramesTotal) + " 帧")
	}
	task["status"] = tasks.TaskSucceeded
	task["error"] = nil
	task["finished_at"] = tasks.NowISO()
	return finish()
}

// touchLinkedArtwork moves the owning film's artwork revision forward after a
// handler writes artwork files (repair/preview) so every view of the film
// invalidates its artwork URLs together.
func (s *Service) touchLinkedArtwork(ctx context.Context, task tasks.Task) {
	if s.store == nil || task == nil {
		return
	}
	target := task.ID()
	if tasks.IsAuxiliaryTaskType(task.String("task_type")) {
		if linked, _ := s.store.ResolveLinkedFilm(ctx, map[string]any(task)); linked != nil && linked.ID != "" {
			target = linked.ID
		}
	}
	_ = s.store.TouchArtworkVersion(ctx, target)
}

// queueGapPreview mirrors tasks._queue_gap_preview: after a successful copy or
// artwork repair the missing preview.jpg joins the local generation queue
// (no network). Failures are log-only, exactly like Python.
func (s *Service) queueGapPreview(task tasks.Task, logs []string) []string {
	if !task.Bool("preview_gap") || task.Status() != tasks.TaskSucceeded {
		return logs
	}
	video := s.artwork.ResolveTaskVideo(map[string]any(task))
	if video == "" {
		return append(logs, "预览图未生成：未找到本地视频文件")
	}
	gap := s.artwork.TaskPreviewGap(video)
	if !gap.Missing {
		return append(logs, "预览图已存在，跳过生成")
	}
	queued := s.artwork.QueueTaskPreview(task.ID(), map[string]any(task), false, nil)
	if queued {
		return append(logs, "影片预览图已按缺口加入本地生成队列（不联网）")
	}
	return append(logs, "影片预览图已在生成中，未重复排队")
}
