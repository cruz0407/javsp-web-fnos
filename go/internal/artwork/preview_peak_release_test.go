package artwork

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"

	"javsp-go/internal/imaging"
)

// TestPreviewFortyFramesReleasesVideoPagesPerBatch verifies the preview
// extraction keeps the 40-frame / 4-column result without evicting the
// video between 8-frame FFmpeg batches, and that
// preview_start/preview_end carry the peak correlation fields.
func TestPreviewFortyFramesReleasesVideoPagesPerBatch(t *testing.T) {
	var mu sync.Mutex
	type event struct {
		kind   string
		fields map[string]any
	}
	var events []event
	record := func(kind string, fields map[string]any) {
		mu.Lock()
		defer mu.Unlock()
		copied := map[string]any{}
		for key, value := range fields {
			copied[key] = value
		}
		events = append(events, event{kind: kind, fields: copied})
	}
	t.Setenv("JAVSP_PREVIEW_EARLY_UNLINK", "1")
	f := newTestFixture(t, func(d *Deps) { d.LogOperation = record })
	runner := newFakeFFmpegRunner()
	runner.duration = "300.0" // long enough for the 40-frame cap
	f.service.ffmpeg = newFakeFFmpeg(runner)
	item := f.service.getFilmDetail(context.Background(), f.taskID)
	result, err := f.service.generatePreview(f.taskID, item, true, 4, 30, nil)
	if err != nil {
		t.Fatalf("generatePreview: %v", err)
	}
	if result.FramesTotal != previewMaxFrames || result.FramesDone != previewMaxFrames {
		t.Fatalf("frames total/done = %d/%d, want %d/%d", result.FramesTotal, result.FramesDone, previewMaxFrames, previewMaxFrames)
	}
	if result.Columns != previewFrameColumns {
		t.Fatalf("columns = %d, want %d", result.Columns, previewFrameColumns)
	}
	info, err := os.Stat(result.Path)
	if err != nil || info.Size() == 0 {
		t.Fatalf("preview output missing/empty: %v", err)
	}
	data, err := os.ReadFile(result.Path)
	if err != nil {
		t.Fatalf("read preview output: %v", err)
	}
	if _, _, err := imaging.DecodeConfigBytes(data); err != nil {
		t.Fatalf("preview output is not a valid image: %v", err)
	}

	batches := previewMaxFrames / previewFrameBatch // 5 batches -> 5 releases, the last one before compose
	mu.Lock()
	defer mu.Unlock()
	batchReleases, finalReleases := 0, 0
	lastBatchIndex, finalIndex := -1, -1
	var start, end *event
	cleaned := false
	for i := range events {
		item := &events[i]
		if item.kind == "file_release" {
			switch item.fields["operation"] {
			case "preview_batch_release":
				batchReleases++
				lastBatchIndex = i
				if item.fields["attempted"] != 0 || item.fields["skipped"] != 1 {
					t.Fatalf("batch must skip the video: %+v", item.fields)
				}
			case "preview_extraction":
				finalReleases++
				finalIndex = i
			}
		}
		if item.kind == "preview_frame_cleanup" && item.fields["frames"] == previewMaxFrames {
			cleaned = true
		}
		if item.kind == "preview_start" {
			start = item
		}
		if item.kind == "preview_end" {
			end = item
		}
	}
	if !cleaned {
		t.Fatal("expected early cleanup of all decoded frames")
	}
	if batchReleases != batches {
		t.Fatalf("preview_batch_release events = %d, want %d (every batch including the last)", batchReleases, batches)
	}
	if finalReleases != 1 {
		t.Fatalf("preview_extraction final release events = %d, want 1", finalReleases)
	}
	if lastBatchIndex < 0 || finalIndex < 0 || lastBatchIndex > finalIndex {
		t.Fatalf("last batch release (%d) must precede the final release (%d)", lastBatchIndex, finalIndex)
	}
	if start == nil || end == nil {
		t.Fatalf("missing preview_start/preview_end events")
	}
	if intOf(end.fields["frames"], -1) != previewMaxFrames {
		t.Fatalf("preview_end frames = %v", end.fields["frames"])
	}
	// Peak correlation fields are optional (no readable cgroup on some hosts)
	// but must be numeric and path-free whenever present.
	for _, ev := range []*event{start, end} {
		for _, key := range []string{"peak_before_bytes", "peak_after_bytes", "peak_delta_bytes"} {
			value, ok := ev.fields[key]
			if !ok {
				continue
			}
			switch typed := value.(type) {
			case uint64, int64:
				_ = typed
			default:
				t.Fatalf("%s field %s is not numeric: %T", ev.kind, key, value)
			}
		}
		for key, value := range ev.fields {
			text := strings.ToLower(toStringValue(value))
			if strings.Contains(text, strings.ToLower(f.dir)) || strings.Contains(text, strings.ToLower(f.saveDir)) {
				t.Fatalf("%s leaked path in %s", ev.kind, key)
			}
		}
	}
}
