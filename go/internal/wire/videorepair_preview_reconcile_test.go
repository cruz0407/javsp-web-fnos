package wire

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"javsp-go/internal/artwork"
)

// repairPreviewStatePath mirrors artwork's canonical preview state filename
// (previewSafeID + sha256(taskID) prefix) so the test can seed a state file.
func repairPreviewStatePath(dataDir, taskID string) string {
	sum := sha256.Sum256([]byte(taskID))
	dir := filepath.Join(dataDir, "preview-cache", "state")
	_ = os.MkdirAll(dir, 0o755)
	return filepath.Join(dir, taskID+"-"+hex.EncodeToString(sum[:])[:12]+".json")
}

func TestRepairReconcilePreviewRebindsOwnedPreviewAfterVerifiedReplace(t *testing.T) {
	app := newTestApp(t)
	app.Artwork = artwork.New(artwork.Deps{DataDir: app.Options.DataDir, Tasks: app.Tasks})
	saveDir := t.TempDir()
	video := filepath.Join(saveDir, "ABC-123.mp4")
	if err := os.WriteFile(video, []byte("original-video-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldMtime := time.Unix(1_700_000_000, 0)
	if err := os.Chtimes(video, oldMtime, oldMtime); err != nil {
		t.Fatal(err)
	}
	oldInfo, err := os.Stat(video)
	if err != nil {
		t.Fatal(err)
	}
	preview := filepath.Join(saveDir, "preview.jpg")
	previewBytes := []byte("owned-preview-jpeg-bytes")
	if err := os.WriteFile(preview, previewBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(previewBytes)
	digest := hex.EncodeToString(sum[:])
	statePath := repairPreviewStatePath(app.Options.DataDir, "task-1")
	seed := map[string]any{
		"version": 1, "task_id": "task-1", "status": "done", "stage": "done",
		"frames_done": 0, "frames_total": 27, "columns": 4,
		"owner": "generated", "target": preview, "output_digest": digest,
		"task_fingerprint": "fingerprint-1",
		"source":           map[string]any{"path": video, "size": oldInfo.Size(), "mtime_ns": oldInfo.ModTime().UnixNano()},
	}
	raw, err := json.Marshal(seed)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	// Verified in-place repair replacement: same path, new size and mtime.
	if err := os.WriteFile(video, bytes.Repeat([]byte("repaired-video-357"), 32), 0o644); err != nil {
		t.Fatal(err)
	}
	newMtime := time.Unix(1_800_000_321, 0)
	if err := os.Chtimes(video, newMtime, newMtime); err != nil {
		t.Fatal(err)
	}
	newInfo, err := os.Stat(video)
	if err != nil {
		t.Fatal(err)
	}
	// A stale expected identity must not re-bind.
	if err := app.repairReconcilePreview(context.Background(), "film-1", video, oldInfo.Size(), oldInfo.ModTime().UnixNano()); err != nil {
		t.Fatal(err)
	}
	var afterStale map[string]any
	if data, _ := os.ReadFile(statePath); json.Unmarshal(data, &afterStale) != nil ||
		int64OfJSON(afterStale["source"], "size") != oldInfo.Size() {
		t.Fatalf("stale identity must not re-bind: %v", afterStale)
	}
	// The hook re-binds the source to the verified target identity.
	if err := app.repairReconcilePreview(context.Background(), "film-1", video, newInfo.Size(), newInfo.ModTime().UnixNano()); err != nil {
		t.Fatal(err)
	}
	var after map[string]any
	data, err := os.ReadFile(statePath)
	if err != nil || json.Unmarshal(data, &after) != nil {
		t.Fatalf("read state: %v", err)
	}
	source, _ := after["source"].(map[string]any)
	if after["owner"] != "generated" || after["target"] != preview || after["output_digest"] != digest ||
		after["task_fingerprint"] != "fingerprint-1" || source["path"] != video ||
		int64OfJSON(source, "size") != newInfo.Size() || int64OfJSON(source, "mtime_ns") != newInfo.ModTime().UnixNano() {
		t.Fatalf("state not re-bound correctly: %v", after)
	}
	if got, err := os.ReadFile(preview); err != nil || !bytes.Equal(got, previewBytes) {
		t.Fatalf("preview.jpg must stay untouched: %v", err)
	}

	// Without an artwork service the hook is a safe no-op.
	app.Artwork = nil
	if err := app.repairReconcilePreview(context.Background(), "film-1", video, newInfo.Size(), newInfo.ModTime().UnixNano()); err != nil {
		t.Fatalf("nil artwork must be a no-op: %v", err)
	}
}

func int64OfJSON(value any, key string) int64 {
	m, _ := value.(map[string]any)
	if m == nil {
		return 0
	}
	switch v := m[key].(type) {
	case float64:
		return int64(v)
	case json.Number:
		n, _ := v.Int64()
		return n
	}
	return 0
}
