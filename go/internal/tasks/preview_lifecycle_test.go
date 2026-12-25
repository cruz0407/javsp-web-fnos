package tasks

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// TestFinalPersistPreservesPreviewArtworkVersion covers L-5: the post-scrape
// preview touches artwork_version while the task map in memory predates that
// write; the final task persistence must preserve the explicit revision (on
// both tasks and library_films) and must not make the canonical version jump
// again through the newer terminal updated_at.
func TestFinalPersistPreservesPreviewArtworkVersion(t *testing.T) {
	store, _ := openTestStore(t)
	ctx := context.Background()
	temp := t.TempDir()
	video := filepath.Join(temp, "ABC-123.mp4")
	if err := os.WriteFile(video, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	task := storeTestItem(temp, "film-l5", TaskRunning, map[string]any{
		"task_type":       "scrape",
		"input_directory": video,
		"input_files":     []any{video},
		"title":           "版本测试",
		"updated_at":      "2026-12-01T10:00:00+08:00",
		"progress": map[string]any{
			"metadata": map[string]any{"dvdid": "ABC-123", "title": "版本测试"},
			"output":   map[string]any{"save_dir": temp},
		},
	})
	if err := store.Upsert(ctx, task); err != nil {
		t.Fatal(err)
	}
	if err := store.TouchArtworkVersion(ctx, "film-l5"); err != nil {
		t.Fatal(err)
	}
	touched := store.ArtworkVersion(ctx, "film-l5")
	if touched == "" {
		t.Fatal("touch did not write artwork_version")
	}

	// Simulate RunTask's in-memory task map (no artwork_version) finalized
	// after the preview step: its updated_at is far newer than the touch stamp.
	final := task.Clone()
	final["status"] = TaskSucceeded
	final["finished_at"] = "2026-12-01T10:00:05+08:00"
	final["updated_at"] = "2099-01-01T00:00:00+08:00"
	if err := store.Upsert(ctx, final); err != nil {
		t.Fatal(err)
	}
	if got := store.ArtworkVersion(ctx, "film-l5"); got != touched {
		t.Fatalf("canonical artwork version after final persist = %q, want preserved %q", got, touched)
	}
	record, err := store.Record(ctx, "film-l5", false)
	if err != nil || record == nil {
		t.Fatalf("record: %v %v", record, err)
	}
	if record.String("artwork_version") != touched {
		t.Fatalf("task artwork_version = %q, want %q", record.String("artwork_version"), touched)
	}
	if record.String("updated_at") != touched {
		t.Fatalf("task updated_at = %q, want clamped to artwork revision %q", record.String("updated_at"), touched)
	}
	var libSummaryAV, libPayloadAV string
	if err := store.DB().QueryRowContext(ctx, `SELECT
		coalesce(json_extract(summary,'$.artwork_version'),''),
		coalesce(json_extract(payload,'$.artwork_version'),'')
		FROM library_films WHERE id=?`, "film-l5").Scan(&libSummaryAV, &libPayloadAV); err != nil {
		t.Fatalf("library_films ready: %v", err)
	}
	if libSummaryAV != touched || libPayloadAV != touched {
		t.Fatalf("library_films artwork_version = %q/%q, want %q", libSummaryAV, libPayloadAV, touched)
	}
}

// TestRecoverInterruptedScrapeWithResultReadyOnlyFinalizes proves M-1: a
// scrape that already completed (checkpoint persisted with scrape_result_ready)
// is finalized to succeeded on restart without re-enqueueing the scraper; a
// normal interrupted running task is still requeued.
func TestRecoverInterruptedScrapeWithResultReadyOnlyFinalizes(t *testing.T) {
	store, _ := openTestStore(t)
	ctx := context.Background()
	temp := t.TempDir()
	finishedAt := "2026-12-01T10:00:05+08:00"
	ready := storeTestItem(temp, "scrape-ready", TaskRunning, map[string]any{
		"task_type":           "scrape",
		"scrape_result_ready": true,
		"finished_at":         finishedAt,
		"title":               "已完成影片",
		"progress": map[string]any{
			"metadata": map[string]any{"dvdid": "ABC-123", "title": "已完成影片"},
			"output":   map[string]any{"save_dir": temp},
		},
	})
	normal := storeTestItem(temp, "scrape-normal", TaskRunning, map[string]any{"task_type": "scrape"})
	if err := store.Upsert(ctx, ready); err != nil {
		t.Fatal(err)
	}
	if err := store.Upsert(ctx, normal); err != nil {
		t.Fatal(err)
	}
	var started atomic.Int32
	manager, err := NewManager(ManagerConfig{
		Store: store, DataDir: t.TempDir(), VendorDir: t.TempDir(), Workers: 1, DisableWorkerStart: true,
		CommandBuilder: func(task Task) (string, []string, error) {
			started.Add(1)
			return "", nil, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	changed, err := manager.RecoverInterruptedTasks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if changed != 2 {
		t.Fatalf("recovered changed=%d, want 2", changed)
	}
	record, err := store.Record(ctx, "scrape-ready", true)
	if err != nil || record == nil {
		t.Fatalf("ready record: %v %v", record, err)
	}
	if record.Status() != TaskSucceeded || record.String("error") != "" {
		t.Fatalf("ready task status=%s error=%q", record.Status(), record.String("error"))
	}
	if record.Bool("scrape_result_ready") {
		t.Fatalf("recovery must clear scrape_result_ready: %v", record)
	}
	if record.String("finished_at") != finishedAt {
		t.Fatalf("finished_at=%q want preserved %q", record.String("finished_at"), finishedAt)
	}
	if record.String("title") != "已完成影片" {
		t.Fatalf("scrape result fields lost: %v", record)
	}
	if output := MapValue(MapValue(record["progress"])["output"]); output == nil || output["save_dir"] != temp {
		t.Fatalf("scrape output lost: %v", record["progress"])
	}
	if !record.Bool("preview_recovery_pending") {
		t.Fatalf("recovered scrape must mark preview_recovery_pending for the app startup preview hook: %v", record)
	}
	if logs := strings.Join(record.Strings("log_tail"), "\n"); !strings.Contains(logs, "仅恢复预览图") {
		t.Fatalf("recovery log missing preview-only marker: %v", record.Strings("log_tail"))
	}
	if manager.PendingCount() != 1 {
		t.Fatalf("pending=%d want only the normal interrupted task", manager.PendingCount())
	}
	pending, _, ok := manager.TakePending()
	if !ok || pending.ID() != "scrape-normal" {
		t.Fatalf("pending=%v ok=%v, want scrape-normal only (scrape-ready must not requeue)", pending, ok)
	}
	if started.Load() != 0 {
		t.Fatalf("recovery must not run the scraper command: calls=%d", started.Load())
	}
}

// TestRunTaskCancelDuringOnFinishPersistsCancelled covers H-2 on the scrape
// manager path: Cancel called while OnFinish (the internal preview step) is
// blocked returns true, and the final persistence after OnFinish must record
// cancelled instead of overwriting with succeeded. It also asserts the M-1
// checkpoint is present while OnFinish runs.
func TestRunTaskCancelDuringOnFinishPersistsCancelled(t *testing.T) {
	store, _ := openTestStore(t)
	ctx := context.Background()
	temp := t.TempDir()
	task := storeTestItem(temp, "scrape-onfinish-cancel", TaskQueued, map[string]any{
		"task_type":  "scrape",
		"created_at": "2026-12-01T10:00:00+08:00",
		"title":      "取消测试",
		"progress": map[string]any{
			"metadata": map[string]any{"dvdid": "ABC-123", "title": "取消测试"},
			"output":   map[string]any{"save_dir": temp},
		},
	})
	started := make(chan struct{})
	release := make(chan struct{})
	var once atomic.Bool
	manager, err := NewManager(ManagerConfig{
		Store: store, DataDir: t.TempDir(), VendorDir: t.TempDir(), Workers: 1,
		CommandBuilder: func(task Task) (string, []string, error) {
			return os.Args[0], []string{"-test.run=^TestHelperProcess$"}, nil
		},
		EnvBuilder: func(task Task) (map[string]string, error) {
			return map[string]string{"GO_WANT_HELPER_PROCESS": "1", "HELPER_MODE": ""}, nil
		},
		OnFinish: func(task Task) {
			if once.CompareAndSwap(false, true) {
				close(started)
				<-release
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	runDone := make(chan error, 1)
	go func() { runDone <- manager.RunTask(ctx, task.Clone()) }()
	<-started

	checkpoint, err := store.Record(ctx, task.ID(), false)
	if err != nil || checkpoint == nil {
		t.Fatalf("checkpoint record: %v %v", checkpoint, err)
	}
	if checkpoint.Status() != TaskRunning || !checkpoint.Bool("scrape_result_ready") {
		t.Fatalf("OnFinish checkpoint = status %s ready=%v, want running+scrape_result_ready", checkpoint.Status(), checkpoint.Bool("scrape_result_ready"))
	}
	if checkpoint.String("title") != "取消测试" {
		t.Fatalf("checkpoint lost scrape result: %v", checkpoint)
	}

	cancelled, err := manager.Cancel(ctx, task.ID())
	if err != nil || !cancelled {
		t.Fatalf("Cancel = (%v, %v), want true", cancelled, err)
	}
	close(release)
	if err := <-runDone; err != nil {
		t.Fatalf("RunTask: %v", err)
	}
	final, err := store.Record(ctx, task.ID(), true)
	if err != nil || final == nil {
		t.Fatalf("final record: %v %v", final, err)
	}
	if final.Status() != TaskCancelled || final.String("error") != "" {
		t.Fatalf("final status=%s error=%q, want cancelled with empty error", final.Status(), final.String("error"))
	}
	if final.Bool("scrape_result_ready") {
		t.Fatalf("final record kept checkpoint marker: %v", final)
	}
	if logs := strings.Join(final.Strings("log_tail"), "\n"); !strings.Contains(logs, "任务已停止") {
		t.Fatalf("final logs missing stop line: %v", final.Strings("log_tail"))
	}
}
