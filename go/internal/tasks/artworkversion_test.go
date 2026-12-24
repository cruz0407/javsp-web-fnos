package tasks

import (
	"context"
	"testing"
)

// TestArtworkVersionIgnoresRunningProgressUpdates covers the running-task poll
// case: the scheduler rewrites a running task's updated_at every 500ms, but
// artwork URLs must stay stable until the task reaches a terminal state or an
// artwork revision is recorded.
func TestArtworkVersionIgnoresRunningProgressUpdates(t *testing.T) {
	store, _ := openTestStore(t)
	ctx := context.Background()
	task := storeTestItem(t.TempDir(), "run-1", TaskRunning, map[string]any{
		"updated_at": "2026-12-01T10:00:00+08:00",
	})
	if err := store.Upsert(ctx, task); err != nil {
		t.Fatal(err)
	}
	if got := store.ArtworkVersion(ctx, "run-1"); got != "" {
		t.Fatalf("running task artwork version = %q, want empty/stable", got)
	}
	task["updated_at"] = "2026-12-01T10:00:03+08:00"
	if err := store.Upsert(ctx, task); err != nil {
		t.Fatal(err)
	}
	if got := store.ArtworkVersion(ctx, "run-1"); got != "" {
		t.Fatalf("running task progress update leaked into artwork version: %q", got)
	}

	// Once the task is terminal, its stamp becomes the canonical fallback.
	task["status"] = TaskSucceeded
	task["updated_at"] = "2026-12-01T10:05:00+08:00"
	task["finished_at"] = "2026-12-01T10:04:59+08:00"
	if err := store.Upsert(ctx, task); err != nil {
		t.Fatal(err)
	}
	if got := store.ArtworkVersion(ctx, "run-1"); got != "2026-12-01T10:05:00+08:00" {
		t.Fatalf("terminal artwork version = %q", got)
	}

	// An explicit artwork revision wins even while the task is active again.
	if err := store.TouchArtworkVersion(ctx, "run-1"); err != nil {
		t.Fatal(err)
	}
	touched := store.ArtworkVersion(ctx, "run-1")
	if touched == "" || touched == "2026-12-01T10:05:00+08:00" {
		t.Fatalf("touch did not advance artwork version: %q", touched)
	}
	task["status"] = TaskRunning
	task["updated_at"] = "2026-12-01T11:00:00+08:00"
	if err := store.Upsert(ctx, task); err != nil {
		t.Fatal(err)
	}
	if got := store.ArtworkVersion(ctx, "run-1"); got != touched {
		t.Fatalf("running progress changed explicit artwork version: %q != %q", got, touched)
	}
}
