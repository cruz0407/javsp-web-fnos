package artwork

import (
	"context"
	"math/rand"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

type releaseEvent struct {
	kind   string
	fields map[string]any
}

// releaseRecorder captures operation events in order so tests can assert
// release coverage and ordering (batch release before compose/final).
func releaseRecorder() (func(string, map[string]any), func() []releaseEvent) {
	var mu sync.Mutex
	var events []releaseEvent
	record := func(kind string, fields map[string]any) {
		mu.Lock()
		defer mu.Unlock()
		copied := map[string]any{}
		for key, value := range fields {
			copied[key] = value
		}
		events = append(events, releaseEvent{kind: kind, fields: copied})
	}
	snapshot := func() []releaseEvent {
		mu.Lock()
		defer mu.Unlock()
		return append([]releaseEvent(nil), events...)
	}
	return record, snapshot
}

func releasesByOp(events []releaseEvent, op string) []releaseEvent {
	var out []releaseEvent
	for _, item := range events {
		if item.kind == "file_release" && item.fields["operation"] == op {
			out = append(out, item)
		}
	}
	return out
}

func eventIndex(events []releaseEvent, kind, op string) int {
	for i, item := range events {
		if item.kind != kind {
			continue
		}
		if op == "" || item.fields["operation"] == op {
			return i
		}
	}
	return -1
}

func lastEventIndex(events []releaseEvent, kind, op string) int {
	last := -1
	for i, item := range events {
		if item.kind != kind {
			continue
		}
		if op == "" || item.fields["operation"] == op {
			last = i
		}
	}
	return last
}

func TestPreviewMetadataFailureStillReleasesVideo(t *testing.T) {
	record, snapshot := releaseRecorder()
	f := newTestFixture(t, func(d *Deps) { d.LogOperation = record })
	runner := newFakeFFmpegRunner()
	runner.probeFail = true
	f.service.ffmpeg = newFakeFFmpeg(runner)
	item := f.service.getFilmDetail(context.Background(), f.taskID)
	if _, err := f.service.generatePreview(f.taskID, item, true, 4, 15, nil); err == nil {
		t.Fatal("probe failure must fail the preview")
	}
	events := snapshot()
	failed := releasesByOp(events, "preview_failed_release")
	if len(failed) != 1 {
		t.Fatalf("preview_failed_release events = %d, want 1: %+v", len(failed), events)
	}
	if intOf(failed[0].fields["skipped"], 0) < 1 {
		t.Fatalf("metadata failure must skip the video: %+v", failed[0].fields)
	}
	if len(releasesByOp(events, "preview_extraction")) != 0 {
		t.Fatal("failed preview must not emit a success release")
	}
	end := eventIndex(events, "preview_end", "")
	if end < 0 || events[end].fields["status"] != "failed" {
		t.Fatalf("preview_end = %+v", events)
	}
	if end < eventIndex(events, "file_release", "preview_failed_release") {
		t.Fatal("preview_end must be logged after the failed release")
	}
}

func TestPreviewNoValidFramesReleasesVideoAndTemp(t *testing.T) {
	record, snapshot := releaseRecorder()
	f := newTestFixture(t, func(d *Deps) { d.LogOperation = record })
	runner := newFakeFFmpegRunner()
	runner.blackAll = true
	f.service.ffmpeg = newFakeFFmpeg(runner)
	item := f.service.getFilmDetail(context.Background(), f.taskID)
	if _, err := f.service.generatePreview(f.taskID, item, true, 4, 15, nil); err == nil {
		t.Fatal("all-black video must fail the preview")
	}
	events := snapshot()
	failed := releasesByOp(events, "preview_failed_release")
	if len(failed) != 1 {
		t.Fatalf("preview_failed_release events = %d, want 1: %+v", len(failed), events)
	}
	if intOf(failed[0].fields["skipped"], 0) < 1 {
		t.Fatalf("no-frame failure must skip the video: %+v", failed[0].fields)
	}
	if got := len(releasesByOp(events, "preview_batch_release")); got == 0 {
		t.Fatal("batches must still report the skipped video even when all frames are rejected")
	}
	if got := len(releasesByOp(events, "preview_extraction")); got != 0 {
		t.Fatalf("no-frame failure must not emit a success release: %d", got)
	}
	// The task-owned temp directory is removed after its release.
	tmpRoot := filepath.Join(f.dataDir, "preview-cache", "tmp")
	entries, err := os.ReadDir(tmpRoot)
	if err == nil {
		for _, entry := range entries {
			t.Fatalf("preview temp dir left behind: %s", entry.Name())
		}
	}
}

func TestPreviewComposeFailureReleasesLastBatchBeforeCompose(t *testing.T) {
	t.Setenv("JAVSP_PREVIEW_EARLY_UNLINK", "1")
	record, snapshot := releaseRecorder()
	f := newTestFixture(t, func(d *Deps) { d.LogOperation = record })
	runner := newFakeFFmpegRunner()
	runner.duration = "300.0" // 40 frames -> 5 batches of 8
	f.service.ffmpeg = newFakeFFmpeg(runner)
	ctx := context.Background()
	item := f.service.getFilmDetail(ctx, f.taskID)
	video := f.service.previewResolveVideo(item)
	source, err := previewSourceRecord(video)
	if err != nil {
		t.Fatalf("source record: %v", err)
	}
	target := f.service.previewTargetPath(f.taskID, item, video, source)
	// Block the target path with a directory so imaging.Compose fails.
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatalf("mkdir target blocker: %v", err)
	}
	if _, err := f.service.generatePreview(f.taskID, item, true, 4, 30, nil); err == nil {
		t.Fatal("compose into a directory must fail the preview")
	}
	events := snapshot()
	batches := previewMaxFrames / previewFrameBatch
	if got := len(releasesByOp(events, "preview_batch_release")); got != batches {
		t.Fatalf("preview_batch_release events = %d, want %d (last batch released before compose)", got, batches)
	}
	failed := releasesByOp(events, "preview_failed_release")
	if len(failed) != 1 {
		t.Fatalf("preview_failed_release events = %d, want 1", len(failed))
	}
	// Encode failure follows successful decoding: all private frames are gone.
	if got := intOf(failed[0].fields["skipped"], 0); got != 2 {
		t.Fatalf("expected only video and target, got %d candidates", got)
	}
	if got := len(releasesByOp(events, "preview_extraction")); got != 0 {
		t.Fatalf("compose failure must not emit a success release: %d", got)
	}
	lastBatch := lastEventIndex(events, "file_release", "preview_batch_release")
	cleanup := eventIndex(events, "file_release", "preview_failed_release")
	if lastBatch < 0 || cleanup < 0 || lastBatch > cleanup {
		t.Fatalf("last batch release (%d) must precede compose-failure cleanup (%d)", lastBatch, cleanup)
	}
}

func TestStillsFailureReleasesVideoAndSuccessReleasesBatchBeforeInstall(t *testing.T) {
	// Failure path: all-black video yields no stills; video stays untouched.
	record, snapshot := releaseRecorder()
	f := newFC2FixtureWithLog(t, func(d *Deps) { d.LogOperation = record })
	runner := newFakeFFmpegRunner()
	runner.blackAll = true
	f.service.ffmpeg = newFakeFFmpeg(runner)
	task := f.service.getFilmDetail(context.Background(), f.taskID)
	if _, err := f.service.generateStills(task, 2, nil, rand.New(rand.NewSource(1)), 15); err == nil {
		t.Fatal("all-black video must fail stills generation")
	}
	events := snapshot()
	failed := releasesByOp(events, "stills_failed_release")
	if len(failed) != 1 || intOf(failed[0].fields["skipped"], 0) < 1 {
		t.Fatalf("stills_failed_release = %+v", failed)
	}
	if got := len(releasesByOp(events, "stills_extraction")); got != 0 {
		t.Fatalf("failed stills must not emit a success release: %d", got)
	}

	// Success path: the video is skipped after extraction, before install,
	// and the final stills release still covers video + installed files.
	record2, snapshot2 := releaseRecorder()
	g := newFC2FixtureWithLog(t, func(d *Deps) { d.LogOperation = record2 })
	g.service.ffmpeg = newFakeFFmpeg(newFakeFFmpegRunner())
	task2 := g.service.getFilmDetail(context.Background(), g.taskID)
	if _, err := g.service.generateStills(task2, 2, nil, rand.New(rand.NewSource(2)), 15); err != nil {
		t.Fatalf("generateStills: %v", err)
	}
	events2 := snapshot2()
	if got := len(releasesByOp(events2, "stills_batch_release")); got < 1 {
		t.Fatalf("stills_batch_release events = %d, want >= 1", got)
	}
	final := releasesByOp(events2, "stills_extraction")
	if len(final) != 1 {
		t.Fatalf("stills_extraction events = %d, want 1", len(final))
	}
	if intOf(final[0].fields["skipped"], 0) < 2 {
		t.Fatalf("final stills release must cover video + stills: %+v", final[0].fields)
	}
	if lastEventIndex(events2, "file_release", "stills_batch_release") > eventIndex(events2, "file_release", "stills_extraction") {
		t.Fatal("stills batch release must precede the final release")
	}
	if got := len(releasesByOp(events2, "stills_failed_release")); got != 0 {
		t.Fatalf("successful stills must not emit a failed release: %d", got)
	}
}
