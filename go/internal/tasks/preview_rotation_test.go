package tasks

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// rotationFixture drives one batch of paired scrape + preview children through
// the real Manager worker pool. Scrape tasks run the helper subprocess (timed
// exit), paired preview children run an in-process handler that records when it
// actually started.
type rotationFixture struct {
	mu           sync.Mutex
	scrapeStarts map[string]time.Time
	previewStart map[string]time.Time
	previewDone  chan string
}

func newRotationFixture() *rotationFixture {
	return &rotationFixture{
		scrapeStarts: map[string]time.Time{},
		previewStart: map[string]time.Time{},
		previewDone:  make(chan string, 32),
	}
}

func (f *rotationFixture) manager(t *testing.T, store Store, workers int, scrapeMode string) *Manager {
	t.Helper()
	m, err := NewManager(ManagerConfig{
		Store: store, DataDir: t.TempDir(), VendorDir: t.TempDir(), Workers: workers,
		CommandBuilder: func(task Task) (string, []string, error) {
			if task.ID() != "" {
				f.mu.Lock()
				if _, seen := f.scrapeStarts[task.ID()]; !seen {
					f.scrapeStarts[task.ID()] = time.Now()
				}
				f.mu.Unlock()
			}
			return os.Args[0], []string{"-test.run=^TestHelperProcess$"}, nil
		},
		EnvBuilder: func(task Task) (map[string]string, error) {
			return map[string]string{"GO_WANT_HELPER_PROCESS": "1", "HELPER_MODE": scrapeMode}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	m.RegisterHandler("preview", func(ctx context.Context, m *Manager, task Task) error {
		f.mu.Lock()
		f.previewStart[task.String("parallel_preview_of")] = time.Now()
		f.mu.Unlock()
		task["status"] = TaskSucceeded
		f.previewDone <- task.String("parallel_preview_of")
		return nil
	})
	return m
}

func rotationTask(id, batch, primary string, concurrency int) Task {
	task := Task{
		"id": id, "task_type": "scrape", "status": TaskQueued, "batch_id": batch,
		"task_concurrency": concurrency, "config_path": "unused",
		"input_directory": filepath.Join("videos", id+".mp4"), "created_at": NowISO(),
	}
	if primary != "" {
		task["task_type"] = "preview"
		task["parallel_preview_of"] = primary
	}
	return task
}

// TestPairedPreviewRotatesWithItsOwnFilmTask is the 234 regression for the
// 16-film workbench screenshot: before the fix every queued film's paired
// preview child carried task_concurrency=preset+1, so the Manager kept taking
// preview children of still-queued films while only the first scrape ran.
// Now a paired preview only becomes eligible once its own primary task entered
// execution, it runs in parallel with that scrape, and the next film's preview
// waits for the next film's scrape.
func TestPairedPreviewRotatesWithItsOwnFilmTask(t *testing.T) {
	store := newMemStore("rotation")
	f := newRotationFixture()
	m := f.manager(t, store, 4, "timed")
	defer m.Close()
	const films = 5
	for i := 1; i <= films; i++ {
		scrapeID := fmt.Sprintf("scrape-%d", i)
		previewID := fmt.Sprintf("preview-%d", i)
		m.Enqueue(rotationTask(scrapeID, "batch-1", "", 1))
		m.Enqueue(rotationTask(previewID, "batch-1", scrapeID, 2))
	}
	for i := 1; i <= films; i++ {
		select {
		case got := <-f.previewDone:
			if got == "" {
				t.Fatal("preview handler ran without a primary id")
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("timed out waiting for preview %d", i)
		}
	}
	// The last preview can be taken while its scrape is still starting; wait
	// for every primary's RunTask to reach command construction.
	deadline := time.Now().Add(10 * time.Second)
	for {
		f.mu.Lock()
		started := len(f.scrapeStarts)
		f.mu.Unlock()
		if started == films {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d/%d scrapes entered execution", started, films)
		}
		time.Sleep(20 * time.Millisecond)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.scrapeStarts) != films || len(f.previewStart) != films {
		t.Fatalf("starts scrape=%v preview=%v", f.scrapeStarts, f.previewStart)
	}
	for i := 1; i <= films; i++ {
		scrapeID := fmt.Sprintf("scrape-%d", i)
		previewAt := f.previewStart[scrapeID]
		scrapeAt := f.scrapeStarts[scrapeID]
		// A preview may be taken the instant its primary leaves the queue (a few
		// ms before the primary's RunTask reaches command construction); what
		// matters is that it never starts before the primary was taken, which the
		// previous-film bounds below prove deterministically.
		if scrapeAt.Sub(previewAt) > 200*time.Millisecond {
			t.Fatalf("film %d preview started long before its scrape: preview=%v scrape=%v", i, previewAt, scrapeAt)
		}
		if i > 1 {
			previous := f.scrapeStarts[fmt.Sprintf("scrape-%d", i-1)]
			if previewAt.Before(previous.Add(1000 * time.Millisecond)) {
				t.Fatalf("film %d preview ran before the previous film's scrape finished (queued batch pre-run): preview=%v previous scrape=%v",
					i, previewAt, previous)
			}
		}
	}
	// The first film's preview runs alongside its own scrape (timed ≈1.3s),
	// not after it: no other scrape may have started yet when it began.
	firstPreview := f.previewStart["scrape-1"]
	if !firstPreview.Before(f.scrapeStarts["scrape-2"]) {
		t.Fatalf("paired preview did not run in parallel with its scrape: preview1=%v scrape2=%v",
			firstPreview, f.scrapeStarts["scrape-2"])
	}
}

// TestCancelQueuedPrimaryCancelsPairedPreview: cancelling a film's queued task
// removes its paired preview child from the queue and persists it as cancelled,
// so a stopped film never triggers ffmpeg afterwards.
func TestCancelQueuedPrimaryCancelsPairedPreview(t *testing.T) {
	store := newMemStore("cancel-pair")
	m, err := NewManager(ManagerConfig{Store: store, DataDir: t.TempDir(), VendorDir: t.TempDir(), Workers: 2, DisableWorkerStart: true})
	if err != nil {
		t.Fatal(err)
	}
	scrape := rotationTask("scrape-1", "batch-1", "", 1)
	preview := rotationTask("preview-1", "batch-1", "scrape-1", 2)
	if err := store.Upsert(context.Background(), scrape); err != nil {
		t.Fatal(err)
	}
	if err := store.Upsert(context.Background(), preview); err != nil {
		t.Fatal(err)
	}
	m.Enqueue(scrape)
	m.Enqueue(preview)
	if ok, cancelErr := m.Cancel(context.Background(), "scrape-1"); cancelErr != nil || !ok {
		t.Fatalf("cancel scrape: ok=%v err=%v", ok, cancelErr)
	}
	m.cond.L.Lock()
	for _, task := range m.pending {
		if task.ID() == "preview-1" {
			m.cond.L.Unlock()
			t.Fatal("paired preview child still pending after cancelling its primary")
		}
	}
	m.cond.L.Unlock()
	stored := store.snapshot("preview-1")
	if stored == nil || stored.Status() != TaskCancelled {
		t.Fatalf("paired preview child=%v want cancelled", stored)
	}
	if logs := stored.Strings("log_tail"); len(logs) == 0 || logs[len(logs)-1] != "任务已停止" {
		t.Fatalf("paired preview child logs=%v", logs)
	}
}

// TestPairedPreviewStillRunsAfterPrimaryFailure keeps the 207 FC2 behaviour: a
// film whose task entered execution and then failed (copy parse error) still
// gets its local preview generated; only queued films are gated.
func TestPairedPreviewStillRunsAfterPrimaryFailure(t *testing.T) {
	store := newMemStore("failed-pair")
	f := newRotationFixture()
	m := f.manager(t, store, 2, "exit7")
	defer m.Close()
	m.Enqueue(rotationTask("scrape-fail", "batch-1", "", 1))
	m.Enqueue(rotationTask("preview-fail", "batch-1", "scrape-fail", 2))
	select {
	case primary := <-f.previewDone:
		if primary != "scrape-fail" {
			t.Fatalf("unexpected preview primary=%q", primary)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("paired preview never ran after its primary failed")
	}
}

// TestTakePendingBlocksPairedPreviewOfQueuedFilm is the direct queue-level
// check: with two queued films in one batch (concurrency 1), taking scrape-1
// and its paired preview still leaves scrape-2 + preview-2 pending and
// preview-2 is not selectable before scrape-2 runs.
func TestTakePendingBlocksPairedPreviewOfQueuedFilm(t *testing.T) {
	store := newMemStore("take-gate")
	m, err := NewManager(ManagerConfig{Store: store, DataDir: t.TempDir(), VendorDir: t.TempDir(), Workers: 4, DisableWorkerStart: true})
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 2; i++ {
		m.Enqueue(rotationTask(fmt.Sprintf("scrape-%d", i), "batch-1", "", 1))
		m.Enqueue(rotationTask(fmt.Sprintf("preview-%d", i), "batch-1", fmt.Sprintf("scrape-%d", i), 2))
	}
	first, _, ok := m.TakePending()
	if !ok || first.ID() != "scrape-1" {
		t.Fatalf("first=%v ok=%v", first, ok)
	}
	second, _, ok := m.TakePending()
	if !ok || second.ID() != "preview-1" {
		t.Fatalf("second=%v ok=%v want preview-1 (parallel with its scrape)", second, ok)
	}
	if third, _, ok := m.TakePending(); ok {
		t.Fatalf("queued film preview was taken early: %s", third.ID())
	}
}
