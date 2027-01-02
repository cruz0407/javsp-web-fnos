package artwork

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"javsp-go/internal/tasks"
)

// 364: the scrape primary's parallel preview step extracts into the task's
// preview cache entry (staged) while the metadata/images are still running, and
// publishes the collage into the film's final output folder once the scrape
// result (organized video + save_dir) is known.
func stagedPreviewFixture(t *testing.T) (f *testFixture, inbox, finalDir, sourceVideo, finalVideo string) {
	t.Helper()
	f = newTestFixture(t)
	f.service.ffmpeg = newFakeFFmpeg(newFakeFFmpegRunner())
	inbox = filepath.Join(f.dir, "inbox")
	finalDir = filepath.Join(f.dir, "organized", "ABC-123")
	for _, dir := range []string{inbox, finalDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sourceVideo = filepath.Join(inbox, "ABC-123.mp4")
	if err := os.WriteFile(sourceVideo, []byte("video-bytes-0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	return f, inbox, finalDir, sourceVideo, filepath.Join(finalDir, "ABC-123.mp4")
}

func scrapeStartSnapshot(taskID, video string) map[string]any {
	return map[string]any{
		"id": taskID, "task_type": "scrape", "status": "running",
		"input_directory": video, "input_files": []any{video},
		"progress": map[string]any{"output": map[string]any{"save_dir": ""}},
	}
}

func scrapeDoneSnapshot(taskID, sourceVideo, finalVideo, finalDir string) map[string]any {
	return map[string]any{
		"id": taskID, "task_type": "scrape", "status": "succeeded",
		"input_directory": sourceVideo, "input_files": []any{sourceVideo},
		"file_organizer": map[string]any{"organized_files": []any{finalVideo}},
		"progress":       map[string]any{"output": map[string]any{"save_dir": finalDir}},
	}
}

func TestStagedTaskPreviewExtractsToCacheAndPublishesToFinalFolder(t *testing.T) {
	f, inbox, finalDir, sourceVideo, finalVideo := stagedPreviewFixture(t)
	taskID := f.taskID
	start := scrapeStartSnapshot(taskID, sourceVideo)

	result, err := f.service.GenerateTaskPreviewStaged(context.Background(), taskID, start, nil)
	if err != nil {
		t.Fatalf("GenerateTaskPreviewStaged: %v (state=%v)", err, f.service.loadPreviewState(taskID))
	}
	if result.Status != "done" || result.FramesDone <= 0 || result.FramesTotal <= 0 {
		t.Fatalf("staged result = %+v", result)
	}
	if !strings.Contains(filepath.ToSlash(result.Path), "/preview-cache/") {
		t.Fatalf("staged target = %q, want preview-cache entry", result.Path)
	}
	if !tasks.ValidateImage(result.Path) {
		t.Fatalf("staged collage missing: %q", result.Path)
	}
	if fileExists(filepath.Join(inbox, previewName)) {
		t.Fatalf("staged extraction must not write preview.jpg into the folder the video is about to leave")
	}
	state := f.service.loadPreviewState(taskID)
	if stringOf(state["status"]) != "done" || !tasks.ToBool(state["staged"]) || stringOf(state["target"]) != result.Path {
		t.Fatalf("staged state = %v", state)
	}
	// While the scrape is still running the workflow polls the pre-scrape item:
	// the staged collage is reported as done with its frame counts.
	status := f.service.previewPublicStatus(taskID, start)
	if status.String("status") != "done" || intOf(mustGet(status, "frames_done"), 0) != result.FramesDone {
		t.Fatalf("staged public status = %v", status)
	}
	if got := f.service.previewPath(taskID, start); got != result.Path {
		t.Fatalf("staged previewPath = %q, want %q", got, result.Path)
	}

	// The organizer renames the video into its output folder (same content).
	if err := os.Rename(sourceVideo, finalVideo); err != nil {
		t.Fatal(err)
	}
	done := scrapeDoneSnapshot(taskID, sourceVideo, finalVideo, finalDir)
	if got := f.service.previewPublicStatus(taskID, done).String("status"); got != "done" {
		t.Fatalf("staged status after move = %q, want done (content identity survives the rename)", got)
	}
	published, ok := f.service.PublishStagedTaskPreview(taskID, done)
	if !ok {
		t.Fatalf("PublishStagedTaskPreview refused (state=%v)", f.service.loadPreviewState(taskID))
	}
	finalTarget := filepath.Join(finalDir, previewName)
	if published.Path != finalTarget || published.FramesDone != result.FramesDone || published.FramesTotal != result.FramesTotal {
		t.Fatalf("published result = %+v, want target %q", published, finalTarget)
	}
	if !tasks.ValidateImage(finalTarget) {
		t.Fatalf("published preview.jpg missing at %q", finalTarget)
	}
	if fileExists(result.Path) {
		t.Fatalf("staged cache collage must be removed after publish: %q", result.Path)
	}
	finalState := f.service.loadPreviewState(taskID)
	if tasks.ToBool(finalState["staged"]) || stringOf(finalState["status"]) != "done" || stringOf(finalState["target"]) != finalTarget {
		t.Fatalf("published state = %v", finalState)
	}
	finalVideoSource, err := previewSourceRecord(finalVideo)
	if err != nil {
		t.Fatal(err)
	}
	if !f.service.previewStateCurrent(finalState, done, finalVideo) {
		t.Fatalf("published state must be current for the final scrape record: state=%v source=%v", finalState, finalVideoSource)
	}
	status = f.service.previewPublicStatus(taskID, done)
	if status.String("status") != "done" || intOf(mustGet(status, "frames_done"), -1) != result.FramesDone {
		t.Fatalf("final public status = %v", status)
	}
	if got := f.service.previewPath(taskID, done); got != finalTarget {
		t.Fatalf("final previewPath = %q, want %q", got, finalTarget)
	}
}

func TestStagedTaskPreviewPublishesToCacheForSharedFinalFolder(t *testing.T) {
	f, _, finalDir, sourceVideo, finalVideo := stagedPreviewFixture(t)
	taskID := f.taskID
	start := scrapeStartSnapshot(taskID, sourceVideo)
	result, err := f.service.GenerateTaskPreviewStaged(context.Background(), taskID, start, nil)
	if err != nil {
		t.Fatalf("GenerateTaskPreviewStaged: %v", err)
	}
	if err := os.Rename(sourceVideo, finalVideo); err != nil {
		t.Fatal(err)
	}
	// A second film in the output folder makes it shared: one preview.jpg must
	// not be shared between two films, so the final target is the film's cache.
	if err := os.WriteFile(filepath.Join(finalDir, "ZZZ-999.mp4"), []byte("sibling"), 0o644); err != nil {
		t.Fatal(err)
	}
	done := scrapeDoneSnapshot(taskID, sourceVideo, finalVideo, finalDir)
	published, ok := f.service.PublishStagedTaskPreview(taskID, done)
	if !ok {
		t.Fatalf("PublishStagedTaskPreview refused (state=%v)", f.service.loadPreviewState(taskID))
	}
	if !strings.Contains(filepath.ToSlash(published.Path), "/preview-cache/") {
		t.Fatalf("shared folder target = %q, want preview-cache entry", published.Path)
	}
	if published.Path == result.Path {
		t.Fatalf("moved video must resolve its own cache entry, got the staging path %q", published.Path)
	}
	if !tasks.ValidateImage(published.Path) {
		t.Fatalf("published cache collage missing: %q", published.Path)
	}
	if fileExists(result.Path) {
		t.Fatalf("staged collage must be removed after publish: %q", result.Path)
	}
	if fileExists(filepath.Join(finalDir, previewName)) {
		t.Fatalf("shared folder must not receive a preview.jpg")
	}
	if state := f.service.loadPreviewState(taskID); tasks.ToBool(state["staged"]) || stringOf(state["target"]) != published.Path {
		t.Fatalf("published shared state = %v", state)
	}
	if got := f.service.previewPath(taskID, done); got != published.Path {
		t.Fatalf("previewPath = %q, want %q", got, published.Path)
	}
}

func TestStagedTaskPreviewPublishRefusesChangedOrMissingVideo(t *testing.T) {
	f, inbox, finalDir, sourceVideo, finalVideo := stagedPreviewFixture(t)
	taskID := f.taskID
	if _, err := f.service.GenerateTaskPreviewStaged(context.Background(), taskID, scrapeStartSnapshot(taskID, sourceVideo), nil); err != nil {
		t.Fatalf("GenerateTaskPreviewStaged: %v", err)
	}
	// The organizer wrote a different video (different content identity).
	if err := os.WriteFile(finalVideo, []byte("a-completely-different-video-payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	done := scrapeDoneSnapshot(taskID, sourceVideo, finalVideo, finalDir)
	if _, ok := f.service.PublishStagedTaskPreview(taskID, done); ok {
		t.Fatalf("publish must refuse a staged collage for different video content")
	}
	if fileExists(filepath.Join(finalDir, previewName)) {
		t.Fatalf("refused publish must not write preview.jpg")
	}
	if state := f.service.loadPreviewState(taskID); !tasks.ToBool(state["staged"]) || stringOf(state["status"]) != "done" {
		t.Fatalf("refused publish must leave the staged state untouched: %v", state)
	}
	// A missing final video also refuses instead of publishing blindly.
	if err := os.Remove(finalVideo); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.service.PublishStagedTaskPreview(taskID, done); ok {
		t.Fatalf("publish must refuse when the video is gone")
	}
	if fileExists(filepath.Join(inbox, previewName)) || fileExists(filepath.Join(finalDir, previewName)) {
		t.Fatalf("no preview.jpg may appear outside the publish target")
	}
}

func TestStagedTaskPreviewFailureWritesFailedStateAndNeverPublishes(t *testing.T) {
	f, inbox, finalDir, sourceVideo, finalVideo := stagedPreviewFixture(t)
	runner := newFakeFFmpegRunner()
	runner.probeFail = true
	f.service.ffmpeg = newFakeFFmpeg(runner)
	taskID := f.taskID
	if _, err := f.service.GenerateTaskPreviewStaged(context.Background(), taskID, scrapeStartSnapshot(taskID, sourceVideo), nil); err == nil {
		t.Fatal("staged preview must fail when ffprobe fails")
	}
	state := f.service.loadPreviewState(taskID)
	if stringOf(state["status"]) != "failed" || tasks.ToBool(state["staged"]) {
		t.Fatalf("failed staged state = %v", state)
	}
	if err := os.Rename(sourceVideo, finalVideo); err != nil {
		t.Fatal(err)
	}
	done := scrapeDoneSnapshot(taskID, sourceVideo, finalVideo, finalDir)
	if _, ok := f.service.PublishStagedTaskPreview(taskID, done); ok {
		t.Fatalf("a failed staged preview must not publish")
	}
	if fileExists(filepath.Join(inbox, previewName)) || fileExists(filepath.Join(finalDir, previewName)) {
		t.Fatalf("failed staged preview must not leave preview.jpg behind")
	}
}

// TestResumeTaskPreviewPublishesStagedCollageAfterRestart covers the M-1 crash
// window: the staged collage finished before the restart, the recovered scrape
// record already carries its output folder, so recovery publishes the collage
// instead of queueing a second extraction into the folder the video left.
func TestResumeTaskPreviewPublishesStagedCollageAfterRestart(t *testing.T) {
	f, _, finalDir, sourceVideo, finalVideo := stagedPreviewFixture(t)
	taskID := f.taskID
	start := scrapeStartSnapshot(taskID, sourceVideo)
	if _, err := f.service.GenerateTaskPreviewStaged(context.Background(), taskID, start, nil); err != nil {
		t.Fatalf("GenerateTaskPreviewStaged: %v", err)
	}
	if err := os.Rename(sourceVideo, finalVideo); err != nil {
		t.Fatal(err)
	}
	done := scrapeDoneSnapshot(taskID, sourceVideo, finalVideo, finalDir)
	if f.service.ResumeTaskPreview(taskID, done) {
		t.Fatal("recovery must publish the staged collage instead of queueing another preview")
	}
	if !tasks.ValidateImage(filepath.Join(finalDir, previewName)) {
		t.Fatalf("recovered staged preview was not published: state=%v", f.service.loadPreviewState(taskID))
	}
	state := f.service.loadPreviewState(taskID)
	if tasks.ToBool(state["staged"]) || stringOf(state["target"]) != filepath.Join(finalDir, previewName) {
		t.Fatalf("recovered published state = %v", state)
	}
	f.service.previewMu.Lock()
	active, films := len(f.service.previewActive), len(f.service.previewFilms)
	f.service.previewMu.Unlock()
	if active != 0 || films != 0 {
		t.Fatalf("recovery queued a duplicate preview: active=%d films=%d", active, films)
	}
}
