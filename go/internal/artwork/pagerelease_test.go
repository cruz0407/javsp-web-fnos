package artwork

import (
	"context"
	"math/rand"
	"os"
	"strings"
	"sync"
	"testing"
)

func TestPreviewAndStillsEmitOperationAndTargetedReleaseEvents(t *testing.T) {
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
	f := newTestFixture(t, func(d *Deps) { d.LogOperation = record })
	runner := newFakeFFmpegRunner()
	f.service.ffmpeg = newFakeFFmpeg(runner)
	ctx := context.Background()
	item := f.service.getFilmDetail(ctx, f.taskID)
	if _, err := f.service.generatePreview(f.taskID, item, true, 4, 15, nil); err != nil {
		t.Fatalf("generatePreview: %v", err)
	}

	g := newFC2FixtureWithLog(t, func(d *Deps) { d.LogOperation = record })
	g.service.ffmpeg = newFakeFFmpeg(newFakeFFmpegRunner())
	task := g.service.getFilmDetail(ctx, g.taskID)
	if _, err := g.service.generateStills(task, 2, nil, rand.New(rand.NewSource(1)), 15); err != nil {
		t.Fatalf("generateStills: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	want := map[string]bool{
		"preview_start": false, "preview_end": false, "file_release": false,
		"stills_start": false, "stills_end": false,
	}
	releaseOps := map[string]bool{}
	for _, item := range events {
		if _, ok := want[item.kind]; ok {
			want[item.kind] = true
		}
		if item.kind == "file_release" {
			if op, _ := item.fields["operation"].(string); op != "" {
				releaseOps[op] = true
			}
		}
		// Operation event fields must stay path/title free.
		for key, value := range item.fields {
			text := strings.ToLower(key) + "=" + strings.ToLower(toStringValue(value))
			if strings.Contains(text, "task-1") {
				continue
			}
			for _, secret := range []string{f.dir, g.dir, "ABC-123", "preview.jpg"} {
				if strings.Contains(text, strings.ToLower(secret)) {
					t.Fatalf("operation event leaked %q: %v=%v", secret, key, value)
				}
			}
		}
	}
	for key, seen := range want {
		if !seen {
			t.Fatalf("missing operation event %q: %+v", key, events)
		}
	}
	if !releaseOps["preview_extraction"] || !releaseOps["stills_extraction"] {
		t.Fatalf("release operations = %v", releaseOps)
	}
}

func toStringValue(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case []string:
		return strings.Join(typed, ",")
	default:
		return ""
	}
}

func newFC2FixtureWithLog(t *testing.T, mut ...func(*Deps)) *testFixture {
	t.Helper()
	f := newTestFixture(t, mut...)
	_ = os.Remove(f.fanart)
	task := f.repo.getRecord(f.taskID)
	asMap(asMap(task["progress"])["metadata"])["dvdid"] = "FC2-PPV-1234567"
	f.repo.setRecord(f.taskID, task)
	return f
}

func TestReleaseTaskFilesReturnsPathFreeReport(t *testing.T) {
	var captured map[string]any
	f := newTestFixture(t, func(d *Deps) {
		d.LogOperation = func(kind string, fields map[string]any) {
			if kind == "file_release" {
				captured = fields
			}
		}
	})
	report := f.service.ReleaseTaskFiles("task-1", "image_processing", []string{f.video, f.poster}, []string{f.saveDir})
	if report.Op != "image_processing" || report.Attempted != 0 || report.Skipped != 2 || report.Released != 0 || report.Bytes != 0 || report.Reason != "ownership_unverified" {
		t.Fatalf("report = %+v", report)
	}
	if captured == nil || captured["operation"] != "image_processing" || captured["attempted"] != 0 || captured["skipped"] != 2 {
		t.Fatalf("captured event = %v", captured)
	}
	for key, value := range captured {
		if strings.Contains(toStringValue(value), f.saveDir) {
			t.Fatalf("release event leaked path in %s: %v", key, value)
		}
	}
}
