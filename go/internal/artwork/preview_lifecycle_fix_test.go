package artwork

import (
	"context"
	"errors"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"javsp-go/internal/tasks"
)

// ResolveLinkedFilm gives the artwork fakeRepo the linked-film resolver the
// production TaskStore implements, so H-1 auxiliary-preview identity tests can
// exercise resolveAuxiliaryPreviewTarget.
func (r *fakeRepo) ResolveLinkedFilm(ctx context.Context, task map[string]any) (*tasks.LinkedFilm, string) {
	id := strings.TrimSpace(stringOf(task["library_id"]))
	if id == "" {
		return nil, "任务未记录关联影片标识"
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if item, ok := r.catalog[id]; ok {
		return &tasks.LinkedFilm{ID: id, Record: cloneValue(item).(map[string]any)}, ""
	}
	if item, ok := r.records[id]; ok {
		return &tasks.LinkedFilm{ID: id, Record: cloneValue(item).(map[string]any)}, ""
	}
	return nil, "关联影片记录已不存在"
}

func (r *fakeRepo) BackfillTaskLibraryID(ctx context.Context, taskID, filmID string) error {
	return nil
}

// blockingPreviewFFmpeg is a deterministic ffprobe/ffmpeg whose extraction
// blocks until the caller cancels the context. started fires once when the
// first extraction command begins; finished closes when that command returns.
func blockingPreviewFFmpeg(t *testing.T) (ff *FFmpeg, started <-chan struct{}, finished <-chan struct{}) {
	t.Helper()
	startedCh := make(chan struct{})
	finishedCh := make(chan struct{})
	var onceStart, onceFinish sync.Once
	runner := CommandRunner(func(ctx context.Context, name string, args []string, timeout float64) (CommandResult, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "-show_entries"):
			meta := `{"format":{"filename":"/movies/ABC-123.mp4","size":"1048576","duration":"60.0"},` +
				`"streams":[{"codec_type":"video","codec_name":"h264","width":1920,"height":1080,"r_frame_rate":"30000/1001","duration":"60.0"},` +
				`{"codec_type":"audio","codec_name":"aac"}]}`
			return CommandResult{ExitCode: 0, Stdout: []byte(meta)}, nil
		case strings.Contains(joined, "-hwaccels"):
			return CommandResult{ExitCode: 0, Stdout: []byte("Hardware acceleration methods:\nnone\n")}, nil
		case strings.Contains(joined, "-version"):
			return CommandResult{ExitCode: 0, Stdout: []byte("ffmpeg version 6.1\n")}, nil
		case strings.Contains(joined, "-init_hw_device"):
			return CommandResult{ExitCode: 1}, nil
		}
		onceStart.Do(func() { close(startedCh) })
		<-ctx.Done()
		onceFinish.Do(func() { close(finishedCh) })
		return CommandResult{ExitCode: -1}, ctx.Err()
	})
	ff = NewFFmpeg(FFmpegDeps{
		Env:      func(string) string { return "" },
		LookPath: func(name string) (string, error) { return "/usr/bin/" + name, nil },
		Run:      runner,
		Glob:     func(string) []string { return nil },
		Access:   func(string) bool { return false },
		Platform: "linux", OSName: "linux",
	})
	none := "none"
	_ = ff.SetMode(&none)
	return ff, startedCh, finishedCh
}

func resetPreviewReadCounters() {
	previewReadStats.pathMappingsLoads.Store(0)
	previewReadStats.videoChecks.Store(0)
	previewReadStats.sharedDirReads.Store(0)
	folderWriteProbes.Store(0)
}

// TestAuxiliaryPreviewWritesLinkedFilmIdentity covers H-1: a copy/preview
// auxiliary task with preview_gap resolves to its linked film id/record before
// writing preview state/target/fingerprint, so the detail/read paths find the
// same state in a shared folder where the cache target is used.
func TestAuxiliaryPreviewWritesLinkedFilmIdentity(t *testing.T) {
	f := newTestFixture(t)
	runner := newFakeFFmpegRunner()
	f.service.ffmpeg = newFakeFFmpeg(runner)
	// Two videos in the folder -> shared folder -> preview target is cache.
	if err := os.WriteFile(filepath.Join(f.saveDir, "ZZZ-999.mp4"), []byte("other"), 0o644); err != nil {
		t.Fatal(err)
	}
	filmRecord := f.repo.getRecord(f.taskID)
	aux := map[string]any{
		"id": "copy-aux-h1", "task_type": "copy", "library_id": f.taskID,
		"input_directory": f.video, "input_files": []any{f.video},
		"progress": map[string]any{"output": map[string]any{"save_dir": f.saveDir}},
	}
	result, err := f.service.GenerateTaskPreviewContext(context.Background(), "copy-aux-h1", aux, false, nil)
	if err != nil {
		t.Fatalf("GenerateTaskPreviewContext: %v (logs state=%v)", err, f.service.loadPreviewState("copy-aux-h1"))
	}
	if result.Status != "done" || result.FramesDone <= 0 {
		t.Fatalf("result = %+v", result)
	}
	if !strings.Contains(result.Path, "preview-cache") {
		t.Fatalf("shared-folder preview target = %q, want preview-cache path", result.Path)
	}
	if state := f.service.loadPreviewState(f.taskID); stringOf(state["status"]) != "done" || intOf(state["frames_done"], 0) <= 0 {
		t.Fatalf("linked film preview state = %v", state)
	}
	if state := f.service.loadPreviewState("copy-aux-h1"); len(state) != 0 {
		t.Fatalf("auxiliary task id must not own a diverging preview state: %v", state)
	}
	status := f.service.previewPublicStatus(f.taskID, filmRecord)
	if status.String("status") != "done" || intOf(mustGet(status, "frames_done"), 0) <= 0 {
		t.Fatalf("film status = %v", status)
	}
	if got := f.service.previewPath(f.taskID, filmRecord); got != result.Path {
		t.Fatalf("previewPath = %q, want %q", got, result.Path)
	}
}

// TestAuxiliaryPreviewFailureVisibleOnLinkedFilm covers H-1 error visibility:
// an ffprobe failure for an auxiliary task is recorded under the linked film
// identity so detail/preview status and workflow show failed + error.
func TestAuxiliaryPreviewFailureVisibleOnLinkedFilm(t *testing.T) {
	f := newTestFixture(t)
	runner := newFakeFFmpegRunner()
	runner.probeFail = true
	f.service.ffmpeg = newFakeFFmpeg(runner)
	if err := os.WriteFile(filepath.Join(f.saveDir, "ZZZ-999.mp4"), []byte("other"), 0o644); err != nil {
		t.Fatal(err)
	}
	filmRecord := f.repo.getRecord(f.taskID)
	aux := map[string]any{
		"id": "copy-aux-fail", "task_type": "copy", "library_id": f.taskID,
		"input_directory": f.video, "input_files": []any{f.video},
		"progress": map[string]any{"output": map[string]any{"save_dir": f.saveDir}},
	}
	if _, err := f.service.GenerateTaskPreviewContext(context.Background(), "copy-aux-fail", aux, false, nil); err == nil {
		t.Fatal("probe failure must fail the preview")
	}
	status := f.service.previewPublicStatus(f.taskID, filmRecord)
	if status.String("status") != "failed" || status.String("error") == "" {
		t.Fatalf("linked film failure status = %v", status)
	}
	if len(f.service.loadPreviewState("copy-aux-fail")) != 0 {
		t.Fatal("auxiliary task id must not own the failure state")
	}
}

// TestPreviewCancelStopsBlockedFFmpegAndLeavesNoOutput covers the preview core
// of H-2: cancelling the context unblocks the ffprobe/ffmpeg work, records
// stopped/failed state and leaves no preview output behind.
func TestPreviewCancelStopsBlockedFFmpegAndLeavesNoOutput(t *testing.T) {
	f := newTestFixture(t)
	ff, started, finished := blockingPreviewFFmpeg(t)
	f.service.ffmpeg = ff
	item := f.service.getFilmDetail(context.Background(), f.taskID)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := f.service.generatePreviewContext(ctx, f.taskID, item, true, 4, 30, nil)
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("ffmpeg extraction never started")
	}
	cancel()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("blocked ffmpeg did not stop after cancel")
	}
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "已停止") {
			t.Fatalf("cancel error = %v, want stopped", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("generatePreviewContext did not return after cancel")
	}
	if state := f.service.loadPreviewState(f.taskID); stringOf(state["status"]) != "failed" || !strings.Contains(stringOf(state["error"]), "已停止") {
		t.Fatalf("cancel state = %v", state)
	}
	if _, err := os.Stat(filepath.Join(f.saveDir, previewName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cancelled preview left preview.jpg behind: %v", err)
	}
	tmpEntries, _ := os.ReadDir(filepath.Join(f.dataDir, "preview-cache", "tmp"))
	if len(tmpEntries) != 0 {
		t.Fatalf("cancelled preview left temp dir: %v", tmpEntries)
	}
}

// TestPreviewStatusPollingIsReadOnlyAndBounded covers M-3: empty-state/detail
// polling performs zero folder write probes, at most one path-mappings read,
// bounded video stat checks and at most one shared-folder ReadDir, while still
// reflecting an existing manual preview.jpg immediately.
func TestPreviewStatusPollingIsReadOnlyAndBounded(t *testing.T) {
	resetPreviewReadCounters()
	f := newTestFixture(t)
	// Give path-mappings a real file so its read is observable.
	if err := os.MkdirAll(f.dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.dataDir, "path-mappings.json"),
		[]byte(`{"mappings":[{"source_path":"/remote","target_path":"/local"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	item := f.service.getFilmDetail(context.Background(), f.taskID)
	for i := 0; i < 12; i++ {
		if got := f.service.previewPublicStatus(f.taskID, item).String("status"); got != "missing" {
			t.Fatalf("poll %d status = %q, want missing", i, got)
		}
		if got := f.service.previewPath(f.taskID, item); got != "" {
			t.Fatalf("poll %d previewPath = %q, want empty", i, got)
		}
		if fields := f.service.DetailPreviewFields(f.taskID, item); fields.String("preview_status") != "missing" {
			t.Fatalf("poll %d detail preview_status = %q, want missing", i, fields.String("preview_status"))
		}
	}
	if got := folderWriteProbes.Load(); got != 0 {
		t.Fatalf("read-only status polling created %d folder write probes, want 0", got)
	}
	if got := previewReadStats.pathMappingsLoads.Load(); got > 1 {
		t.Fatalf("path-mappings loads = %d, want <= 1", got)
	}
	if got := previewReadStats.videoChecks.Load(); got > 2 {
		t.Fatalf("video existence stat checks = %d, want <= 2", got)
	}
	if got := previewReadStats.sharedDirReads.Load(); got > 1 {
		t.Fatalf("shared-folder ReadDir calls = %d, want <= 1", got)
	}
	entries, _ := os.ReadDir(f.saveDir)
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".javsp-write-probe-") {
			t.Fatalf("status polling left a write probe file: %s", entry.Name())
		}
	}

	// Adding a manual preview.jpg is reflected immediately (one extra dir
	// signature check/read is allowed, still zero write probes).
	manual := filepath.Join(f.saveDir, previewName)
	writeJPEGFile(t, manual, 640, 480, color.NRGBA{R: 90, G: 120, B: 160, A: 255})
	if got := f.service.previewPublicStatus(f.taskID, item).String("status"); got != "done" {
		t.Fatalf("manual preview status = %q, want done", got)
	}
	if got := folderWriteProbes.Load(); got != 0 {
		t.Fatalf("manual preview status created %d write probes, want 0", got)
	}
	if got := previewReadStats.sharedDirReads.Load(); got > 2 {
		t.Fatalf("shared-folder ReadDir calls after dir change = %d, want <= 2", got)
	}
}

// TestPathMappingsCacheValidatesFileSignature covers the M-3 path-mappings
// cache: repeated calls reuse the parsed list; changing the file invalidates.
func TestPathMappingsCacheValidatesFileSignature(t *testing.T) {
	resetPreviewReadCounters()
	f := newTestFixture(t)
	if err := os.MkdirAll(f.dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(f.dataDir, "path-mappings.json")
	if err := os.WriteFile(path, []byte(`{"mappings":[{"source_path":"/a","target_path":"/b"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	first := f.service.pathMappings()
	if len(first) != 1 || stringOf(first[0]["source_path"]) != "/a" {
		t.Fatalf("first mappings = %v", first)
	}
	for i := 0; i < 5; i++ {
		_ = f.service.pathMappings()
	}
	if got := previewReadStats.pathMappingsLoads.Load(); got != 1 {
		t.Fatalf("path-mappings loads = %d, want 1", got)
	}
	if err := os.WriteFile(path, []byte(`{"mappings":[{"source_path":"/longer-remote","target_path":"/longer-local"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	updated := f.service.pathMappings()
	if len(updated) != 1 || stringOf(updated[0]["source_path"]) != "/longer-remote" {
		t.Fatalf("updated mappings = %v", updated)
	}
	if got := previewReadStats.pathMappingsLoads.Load(); got != 2 {
		t.Fatalf("path-mappings loads after change = %d, want 2", got)
	}
}

// TestPreviewVideoResolutionMemoHonoursTTL covers the M-3 short-TTL video
// existence cache: a missing video is re-checked after the TTL.
func TestPreviewVideoResolutionMemoHonoursTTL(t *testing.T) {
	f := newTestFixture(t)
	f.service.previewReadTTL = 30 * time.Millisecond
	item := f.service.getFilmDetail(context.Background(), f.taskID)
	if got := f.service.previewResolveVideo(item); got != f.video {
		t.Fatalf("resolve video = %q, want %q", got, f.video)
	}
	if err := os.Remove(f.video); err != nil {
		t.Fatal(err)
	}
	if got := f.service.previewResolveVideo(item); got != f.video {
		t.Fatalf("inside TTL resolve video = %q, want cached %q", got, f.video)
	}
	time.Sleep(60 * time.Millisecond)
	if got := f.service.previewResolveVideo(item); got != "" {
		t.Fatalf("after TTL resolve video = %q, want empty", got)
	}
}

// TestCleanupTaskPreviewRemovesOnlyOwnedArtifacts covers L-3: cleanup removes
// the task's state JSON and cache JPEGs, leaving other tasks' files, unrelated
// cache entries and media-folder previews untouched.
func TestCleanupTaskPreviewRemovesOnlyOwnedArtifacts(t *testing.T) {
	f := newTestFixture(t)
	f.service.writePreviewState("task-clean", map[string]any{"status": "done", "stage": "done"})
	f.service.writePreviewState("task-other", map[string]any{"status": "done", "stage": "done"})
	cleanCache := filepath.Join(f.service.previewCacheRoot(), previewSafeID("task-clean")+"-0123456789abcdef.jpg")
	otherCache := filepath.Join(f.service.previewCacheRoot(), previewSafeID("task-other")+"-0123456789abcdef.jpg")
	unrelated := filepath.Join(f.service.previewCacheRoot(), "keep-me.jpg")
	mediaPreview := filepath.Join(f.saveDir, previewName)
	for _, path := range []string{cleanCache, otherCache, unrelated, mediaPreview} {
		writeJPEGFile(t, path, 64, 36, color.NRGBA{R: 90, G: 120, B: 160, A: 255})
	}
	removed := f.service.CleanupTaskPreview("task-clean")
	if removed != 2 {
		t.Fatalf("removed = %d, want 2 (state + cache jpg)", removed)
	}
	for _, gonePath := range []string{f.service.previewStatePath("task-clean"), cleanCache} {
		if _, err := os.Stat(gonePath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("cleanup left %s: %v", gonePath, err)
		}
	}
	for _, kept := range []string{f.service.previewStatePath("task-other"), otherCache, unrelated, mediaPreview} {
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("cleanup removed unrelated file %s: %v", kept, err)
		}
	}
}

// TestPreviewRecoveryAdoptsRunningJobAndCleansOrphans covers L-3/M-1 startup
// recovery: a running state resumes via the preview queue and reaches done, and
// a state whose film/task no longer exists is deleted instead of becoming a
// permanent orphan/failed file.
func TestPreviewRecoveryAdoptsRunningJobAndCleansOrphans(t *testing.T) {
	f := newTestFixture(t)
	runner := newFakeFFmpegRunner()
	f.service.ffmpeg = newFakeFFmpeg(runner)
	f.service.writePreviewState(f.taskID, map[string]any{
		"status": "running", "stage": "extract", "columns": 4,
	})
	f.service.recoverPreviewState(f.service.previewStatePath(f.taskID))
	waitFor(t, 30*time.Second, func() bool {
		return stringOf(f.service.loadPreviewState(f.taskID)["status"]) == "done" &&
			fileExists(filepath.Join(f.saveDir, previewName))
	}, "running preview recovery")
	waitPreviewBackgroundIdle(t, f.service, 30*time.Second)

	// Orphan state: no task/film record -> removed with its cache file.
	f.service.writePreviewState("deleted-task", map[string]any{"status": "running", "stage": "probe"})
	orphanCache := filepath.Join(f.service.previewCacheRoot(), previewSafeID("deleted-task")+"-0123456789abcdef.jpg")
	writeJPEGFile(t, orphanCache, 32, 18, color.NRGBA{R: 90, G: 120, B: 160, A: 255})
	f.service.recoverPreviewState(f.service.previewStatePath("deleted-task"))
	if _, err := os.Stat(f.service.previewStatePath("deleted-task")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("orphan state not cleaned: %v", err)
	}
	if _, err := os.Stat(orphanCache); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("orphan cache not cleaned: %v", err)
	}
}
