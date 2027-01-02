package artwork

import (
	"bytes"
	"context"
	"image/color"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// 356: after a verified in-place repair replacement, an owned generated
// preview stays available by re-binding only its source size/mtime; manual
// previews, foreign digests and external content changes keep the old rules.

func TestReconcileRepairedPreviewRebindsOwnedGeneratedState(t *testing.T) {
	f := newTestFixture(t)
	ctx := context.Background()
	item := f.service.getFilmDetail(ctx, f.taskID)
	target := filepath.Join(f.saveDir, previewName)
	writeJPEGFile(t, target, 320, 180, color.NRGBA{R: 12, G: 34, B: 56, A: 255})
	digest := fileDigestHex(target)
	oldSource, err := previewSourceRecord(f.video)
	if err != nil {
		t.Fatal(err)
	}
	fingerprint := previewTaskFingerprint(item)
	f.service.writePreviewState(f.taskID, map[string]any{
		"status": "done", "stage": "done", "frames_done": 0, "frames_total": 27, "columns": 4,
		"source": oldSource, "task_fingerprint": fingerprint,
		"target": target, "owner": "generated", "output_digest": digest, "error": "",
	})
	if got := f.service.previewPublicStatus(f.taskID, item); got.String("status") != "done" {
		t.Fatalf("initial preview status = %v", got)
	}

	// Simulate the repair replacement: same path, new content, new size+mtime.
	if err := os.WriteFile(f.video, bytes.Repeat([]byte("repaired-media-356"), 128), 0o644); err != nil {
		t.Fatal(err)
	}
	newMtime := time.Unix(1_800_000_123, 0)
	if err := os.Chtimes(f.video, newMtime, newMtime); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(f.video)
	if err != nil {
		t.Fatal(err)
	}
	// Before reconciliation the moved source invalidates the done state.
	if got := f.service.previewPublicStatus(f.taskID, item); got.String("status") != "missing" {
		t.Fatalf("stale source must report missing before reconcile: %v", got)
	}
	// A stale expected identity (old size/mtime) must never re-bind.
	if n := f.service.ReconcileRepairedVideoPreviewSource(f.video, int64Of(oldSource["size"], 0), int64Of(oldSource["mtime_ns"], 0)); n != 0 {
		t.Fatalf("stale expected identity must not re-bind, updated=%d", n)
	}
	if got := f.service.previewPublicStatus(f.taskID, item); got.String("status") != "missing" {
		t.Fatalf("failed identity match must leave the preview missing: %v", got)
	}
	if n := f.service.ReconcileRepairedVideoPreviewSource(f.video, info.Size(), info.ModTime().UnixNano()); n != 1 {
		t.Fatalf("owned generated preview must be re-bound, updated=%d", n)
	}
	if got := f.service.previewPublicStatus(f.taskID, item); got.String("status") != "done" {
		t.Fatalf("reconciled preview status = %v", got)
	}
	if got := f.service.previewPath(f.taskID, item); got != target {
		t.Fatalf("previewPath = %q, want %q", got, target)
	}
	saved := f.service.loadPreviewState(f.taskID)
	source := asMap(saved["source"])
	if stringOf(saved["owner"]) != "generated" || stringOf(saved["target"]) != target ||
		stringOf(saved["output_digest"]) != digest || stringOf(saved["task_fingerprint"]) != fingerprint ||
		int64Of(source["size"], -1) != info.Size() || int64Of(source["mtime_ns"], -1) != info.ModTime().UnixNano() ||
		stringOf(source["path"]) != f.video || stringOf(saved["status"]) != "done" {
		t.Fatalf("reconciled state changed more than the source binding: %v", saved)
	}
	if fileDigestHex(target) != digest {
		t.Fatal("preview.jpg must not be modified or regenerated")
	}
	// Idempotent on repeat.
	if n := f.service.ReconcileRepairedVideoPreviewSource(f.video, info.Size(), info.ModTime().UnixNano()); n != 0 {
		t.Fatalf("repeat reconcile should be a no-op, updated=%d", n)
	}
	// A later real external content change still reports missing.
	if err := os.WriteFile(f.video, []byte("external-change-outside-repair"), 0o644); err != nil {
		t.Fatal(err)
	}
	later := time.Unix(1_800_000_500, 0)
	if err := os.Chtimes(f.video, later, later); err != nil {
		t.Fatal(err)
	}
	if got := f.service.previewPublicStatus(f.taskID, item); got.String("status") != "missing" {
		t.Fatalf("external content change must still report missing: %v", got)
	}
}

func TestReconcileRepairedPreviewLeavesManualAndForeignStates(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, f *testFixture, target string)
	}{
		{"manual preview without state", func(t *testing.T, f *testFixture, target string) {}},
		{"manual owner state", func(t *testing.T, f *testFixture, target string) {
			writeRepairedTestPreviewState(t, f, target, map[string]any{"owner": "manual", "output_digest": fileDigestHex(target)})
		}},
		{"generated state with replaced preview.jpg", func(t *testing.T, f *testFixture, target string) {
			writeRepairedTestPreviewState(t, f, target, map[string]any{
				"owner": "generated", "output_digest": fileDigestHex(target),
			})
			// A later manual/external overwrite makes the recorded digest stale.
			writeJPEGFile(t, target, 64, 48, color.NRGBA{R: 200, G: 10, B: 10, A: 255})
		}},
		{"generated state not done", func(t *testing.T, f *testFixture, target string) {
			writeRepairedTestPreviewState(t, f, target, map[string]any{
				"owner": "generated", "output_digest": fileDigestHex(target), "status": "failed",
			})
		}},
		{"generated state for another source", func(t *testing.T, f *testFixture, target string) {
			writeRepairedTestPreviewState(t, f, target, map[string]any{
				"owner": "generated", "output_digest": fileDigestHex(target),
				"source": map[string]any{"path": filepath.Join(f.saveDir, "OTHER-999.mp4"), "size": 4, "mtime_ns": 1},
			})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newTestFixture(t)
			ctx := context.Background()
			item := f.service.getFilmDetail(ctx, f.taskID)
			target := filepath.Join(f.saveDir, previewName)
			writeJPEGFile(t, target, 320, 180, color.NRGBA{R: 44, G: 55, B: 66, A: 255})
			tc.setup(t, f, target)
			previewBefore := fileDigestHex(target)
			statusBefore := f.service.previewPublicStatus(f.taskID, item).String("status")
			statePath := f.service.previewStatePath(f.taskID)
			stateBefore, stateErr := os.ReadFile(statePath)

			// Replace the video with its repaired identity, then reconcile.
			if err := os.WriteFile(f.video, bytes.Repeat([]byte("repaired-manual-case"), 64), 0o644); err != nil {
				t.Fatal(err)
			}
			when := time.Unix(1_800_000_777, 0)
			if err := os.Chtimes(f.video, when, when); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(f.video)
			if err != nil {
				t.Fatal(err)
			}
			if n := f.service.ReconcileRepairedVideoPreviewSource(f.video, info.Size(), info.ModTime().UnixNano()); n != 0 {
				t.Fatalf("manual/foreign state must not be re-bound, updated=%d", n)
			}
			if fileDigestHex(target) != previewBefore {
				t.Fatal("preview.jpg must not be modified")
			}
			stateAfter, afterErr := os.ReadFile(statePath)
			if (stateErr == nil) != (afterErr == nil) || !bytes.Equal(stateAfter, stateBefore) {
				t.Fatalf("state file must be unchanged: before=%s after=%s", stateBefore, stateAfter)
			}
			statusAfter := f.service.previewPublicStatus(f.taskID, item).String("status")
			if statusBefore != statusAfter {
				t.Fatalf("status changed from %s to %s", statusBefore, statusAfter)
			}
		})
	}
}

func writeRepairedTestPreviewState(t *testing.T, f *testFixture, target string, overrides map[string]any) {
	t.Helper()
	ctx := context.Background()
	item := f.service.getFilmDetail(ctx, f.taskID)
	source, err := previewSourceRecord(f.video)
	if err != nil {
		t.Fatal(err)
	}
	state := map[string]any{
		"status": "done", "stage": "done", "frames_done": 0, "frames_total": 27, "columns": 4,
		"source": source, "task_fingerprint": previewTaskFingerprint(item),
		"target": target, "owner": "generated", "output_digest": fileDigestHex(target), "error": "",
	}
	for key, value := range overrides {
		state[key] = value
	}
	f.service.writePreviewState(f.taskID, state)
}
