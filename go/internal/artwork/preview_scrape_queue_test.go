package artwork

import (
	"context"
	"image/color"
	"os"
	"path/filepath"
	"testing"
	"time"

	"javsp-go/internal/tasks"
)

// previewScrapeItem builds a succeeded scrape task item for the fixture film,
// matching the shape Python's tasks._queue_local_preview receives.
func previewScrapeItem(t *testing.T, f *testFixture, id string) map[string]any {
	t.Helper()
	item := map[string]any(f.service.getFilmDetail(context.Background(), f.taskID))
	item["id"] = id
	return item
}

// TestQueueScrapePreviewLogsQueueSkipAndVideoMissing covers the 207 parity
// hook: a succeeded scrape queues the local preview once and returns the
// frozen log line; an existing preview.jpg is never queued again and a missing
// video file is reported as text without touching anything.
func TestQueueScrapePreviewLogsQueueSkipAndVideoMissing(t *testing.T) {
	f := newTestFixture(t)
	runner := newFakeFFmpegRunner()
	f.service.ffmpeg = newFakeFFmpeg(runner)
	item := previewScrapeItem(t, f, "task-1")

	if line := f.service.QueueScrapePreview(item); line != "影片预览图已加入后台生成队列" {
		t.Fatalf("first queue line=%q", line)
	}
	waitFor(t, 30*time.Second, func() bool {
		return fileExists(filepath.Join(f.saveDir, previewName))
	}, "queued scrape preview")
	if !tasks.ValidateImage(filepath.Join(f.saveDir, previewName)) {
		t.Fatalf("preview.jpg was not generated: %v", f.service.loadPreviewState("task-1"))
	}

	// The preview now exists: a second queue (another scrape, same film) only
	// logs the skip line and never starts ffmpeg again.
	calls := len(runner.callsSnapshot())
	other := previewScrapeItem(t, f, "task-2")
	if line := f.service.QueueScrapePreview(other); line != "预览图已存在，跳过生成" {
		t.Fatalf("existing preview line=%q", line)
	}
	time.Sleep(50 * time.Millisecond)
	if got := len(runner.callsSnapshot()); got != calls {
		t.Fatalf("existing preview must not run ffmpeg again: calls %d -> %d", calls, got)
	}

	// A film whose video moved away is reported as text (no queue, no error).
	missing := previewScrapeItem(t, f, "task-3")
	missing["input_directory"] = filepath.Join(f.dir, "gone", "ABC-123.mp4")
	if line := f.service.QueueScrapePreview(missing); line != "预览图未生成：未找到本地视频文件" {
		t.Fatalf("missing video line=%q", line)
	}
	// No id -> nothing to log.
	if line := f.service.QueueScrapePreview(map[string]any{}); line != "" {
		t.Fatalf("empty item line=%q", line)
	}
}

// TestQueueScrapePreviewJoinsPairedFilmGeneration proves the film-level
// single-flight: while another task id (the gap plan's paired preview child)
// is generating the same film, the scrape task's queue does not start a second
// ffmpeg run.
func TestQueueScrapePreviewJoinsPairedFilmGeneration(t *testing.T) {
	f := newTestFixture(t)
	runner := newFakeFFmpegRunner()
	f.service.ffmpeg = newFakeFFmpeg(runner)
	item := previewScrapeItem(t, f, "task-scrape")

	release, ok := f.service.acquirePreviewFilm("task-preview-child", f.video, 0)
	if !ok {
		t.Fatal("film reservation failed")
	}
	if line := f.service.QueueScrapePreview(item); line != "影片预览图已在生成中，未重复排队" {
		t.Fatalf("busy film line=%q", line)
	}
	if calls := runner.callsSnapshot(); len(calls) != 0 {
		t.Fatalf("busy film must not run ffmpeg: %v", calls)
	}
	// A second task's queue for the same film also reports "already running".
	if queued := f.service.QueueTaskPreview("task-other", previewScrapeItem(t, f, "task-other"), false, nil); queued {
		t.Fatal("second task id queued the same film while busy")
	}
	release()
	if line := f.service.QueueScrapePreview(item); line != "影片预览图已加入后台生成队列" {
		t.Fatalf("after release line=%q", line)
	}
	waitFor(t, 30*time.Second, func() bool {
		return fileExists(filepath.Join(f.saveDir, previewName))
	}, "queued scrape preview after release")
}

// TestGenerateTaskPreviewJoinsConcurrentFilmGeneration proves the synchronous
// preview handler joins a running generation of the same film and then reuses
// the produced preview.jpg instead of running ffmpeg a second time.
func TestGenerateTaskPreviewJoinsConcurrentFilmGeneration(t *testing.T) {
	f := newTestFixture(t)
	runner := newFakeFFmpegRunner()
	f.service.ffmpeg = newFakeFFmpeg(runner)
	item := previewScrapeItem(t, f, "task-preview-child")

	release, ok := f.service.acquirePreviewFilm("task-scrape", f.video, 0)
	if !ok {
		t.Fatal("film reservation failed")
	}
	type outcome struct {
		result PreviewResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := f.service.GenerateTaskPreview("task-preview-child", item, false, nil)
		done <- outcome{result, err}
	}()
	select {
	case got := <-done:
		t.Fatalf("GenerateTaskPreview did not wait for the film: %+v", got)
	case <-time.After(120 * time.Millisecond):
	}
	// The paired scrape task finishes first and leaves preview.jpg behind.
	writeJPEGFile(t, filepath.Join(f.saveDir, previewName), 640, 480, color.NRGBA{R: 10, G: 20, B: 30, A: 255})
	release()
	select {
	case got := <-done:
		if got.err != nil {
			t.Fatalf("joined generation error: %v", got.err)
		}
		if !got.result.Reused {
			t.Fatalf("expected a reused result after the paired generation, got %+v", got.result)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("GenerateTaskPreview did not resume after the film was released")
	}
	if calls := runner.callsSnapshot(); len(calls) != 0 {
		t.Fatalf("joined handler must not run ffmpeg: %v", calls)
	}
}

// TestGenerateTaskPreviewFilmBusyTimeout reports the user-facing error when
// another task keeps the film for longer than the join window.
func TestGenerateTaskPreviewFilmBusyTimeout(t *testing.T) {
	f := newTestFixture(t)
	f.service.ffmpeg = newFakeFFmpeg(newFakeFFmpegRunner())
	item := previewScrapeItem(t, f, "task-preview-child")

	previous := previewFilmWait
	previewFilmWait = 40 * time.Millisecond
	t.Cleanup(func() { previewFilmWait = previous })

	release, ok := f.service.acquirePreviewFilm("task-scrape", f.video, 0)
	if !ok {
		t.Fatal("film reservation failed")
	}
	defer release()
	if _, err := f.service.GenerateTaskPreview("task-preview-child", item, false, nil); err == nil || err.Error() != previewFilmBusyMessage {
		t.Fatalf("busy error=%v", err)
	}
}

// TestAcquirePreviewFilmReleasedOnFailure keeps the film reusable when a
// background generation fails (no leaked reservation).
func TestAcquirePreviewFilmReleasedOnFailure(t *testing.T) {
	f := newTestFixture(t)
	runner := newFakeFFmpegRunner()
	// A failing probe makes the background generation fail fast (no frames).
	runner.probeFail = true
	f.service.ffmpeg = newFakeFFmpeg(runner)
	item := previewScrapeItem(t, f, "task-1")

	if line := f.service.QueueScrapePreview(item); line != "影片预览图已加入后台生成队列" {
		t.Fatalf("queue line=%q", line)
	}
	waitFor(t, 30*time.Second, func() bool {
		return stringOf(f.service.loadPreviewState("task-1")["status"]) == "failed"
	}, "failed preview state")
	// The state is written just before the background worker finishes its
	// targeted release and releases the film gate; wait for that worker so the
	// next queue check does not race the failure cleanup.
	waitPreviewBackgroundIdle(t, f.service, 30*time.Second)
	if _, err := os.Stat(filepath.Join(f.saveDir, previewName)); err == nil {
		t.Fatal("unprobeable video must not leave a preview.jpg")
	}
	// The film gate was released: a new scrape task for the same film can queue.
	if line := f.service.QueueScrapePreview(previewScrapeItem(t, f, "task-2")); line != "影片预览图已加入后台生成队列" {
		t.Fatalf("queue after failure line=%q", line)
	}
	// Wait for the second background generation's explicit terminal state and
	// for its worker to finish before the fixture temp dir is cleaned up.
	waitFor(t, 30*time.Second, func() bool {
		return stringOf(f.service.loadPreviewState("task-2")["status"]) == "failed"
	}, "second failed preview state")
	waitPreviewBackgroundIdle(t, f.service, 30*time.Second)
}
