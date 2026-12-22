package tasks

import (
	"context"
	"os"
	"testing"
	"time"
)

// TestSingleSucceededTaskLandsInLibraryBeforeBatchEnds is the 234 library-sync
// check: a batch of scrape tasks runs with concurrency 1; the first task's
// success must write its library_films record and bump the catalog revision
// while the rest of the batch is still running (never at batch end).
func TestSingleSucceededTaskLandsInLibraryBeforeBatchEnds(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenTaskStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	m, err := NewManager(ManagerConfig{
		Store: store, DataDir: dir, VendorDir: t.TempDir(), Workers: 2,
		CommandBuilder: func(task Task) (string, []string, error) {
			return os.Args[0], []string{"-test.run=^TestHelperProcess$"}, nil
		},
		EnvBuilder: func(task Task) (map[string]string, error) {
			return map[string]string{"GO_WANT_HELPER_PROCESS": "1", "HELPER_MODE": "ipc"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// The rest of the batch stays in flight on this channel.
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	m.RegisterHandler("scan", func(ctx context.Context, m *Manager, task Task) error {
		started <- struct{}{}
		<-release
		return nil
	})
	_, beforeRevision, err := store.CatalogRevision(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	scrape := Task{
		"id": "film-1", "task_type": "scrape", "status": TaskQueued, "batch_id": "batch-1",
		"task_concurrency": 1, "config_path": "unused",
		"input_directory": "/videos/ABC-123.mp4", "created_at": NowISO(),
	}
	rest := Task{
		"id": "batch-tail", "task_type": "scan", "status": TaskQueued, "batch_id": "batch-1",
		"task_concurrency": 1, "input_directory": "/videos", "created_at": NowISO(),
	}
	m.Enqueue(scrape)
	m.Enqueue(rest)
	select {
	case <-started:
	case <-time.After(15 * time.Second):
		close(release)
		m.Close()
		t.Fatal("batch tail never started after the first scrape")
	}
	// First task finished while the batch tail is still executing.
	var count int
	if err := store.DB().QueryRowContext(context.Background(), "SELECT count(*) FROM library_films WHERE id='film-1'").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		close(release)
		m.Close()
		t.Fatalf("library_films rows for completed film=%d while rest of batch still running", count)
	}
	_, afterRevision, err := store.CatalogRevision(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if afterRevision <= beforeRevision {
		close(release)
		m.Close()
		t.Fatalf("catalog revision did not bump on single completion: before=%d after=%d", beforeRevision, afterRevision)
	}
	close(release)
	m.Close()
}
