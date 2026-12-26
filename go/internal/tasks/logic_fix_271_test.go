package tasks

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestUpsertIfStatusNeverOverwritesTerminalOrReinsertsDeleted(t *testing.T) {
	store, _ := openTestStore(t)
	ctx := context.Background()
	base := Task{"id": "cond-1", "status": TaskQueued, "task_type": "scrape", "created_at": NowISO()}
	if err := store.Upsert(ctx, base); err != nil {
		t.Fatal(err)
	}
	running := base.Clone()
	running["status"] = TaskRunning
	applied, err := store.UpsertIfStatus(ctx, running, TaskQueued, TaskRunning)
	if err != nil || !applied {
		t.Fatalf("queued->running applied=%v err=%v", applied, err)
	}
	cancelled := running.Clone()
	cancelled["status"] = TaskCancelled
	if err := store.Upsert(ctx, cancelled); err != nil {
		t.Fatal(err)
	}
	late := running.Clone()
	late["status"] = TaskSucceeded
	applied, err = store.UpsertIfStatus(ctx, late, TaskQueued, TaskRunning)
	if err != nil || applied {
		t.Fatalf("cancelled overwrite applied=%v err=%v", applied, err)
	}
	record, err := store.Record(ctx, "cond-1", false)
	if err != nil || record == nil || record.Status() != TaskCancelled {
		t.Fatalf("record after rejected write=%v err=%v", record, err)
	}
	if _, err := store.Delete(ctx, "cond-1"); err != nil {
		t.Fatal(err)
	}
	revived := base.Clone()
	revived["status"] = TaskRunning
	applied, err = store.UpsertIfStatus(ctx, revived, TaskQueued, TaskRunning)
	if err != nil || applied {
		t.Fatalf("deleted reinsert applied=%v err=%v", applied, err)
	}
	if record, _ := store.Record(ctx, "cond-1", false); record != nil {
		t.Fatalf("deleted row was reinserted: %v", record)
	}
}

func TestCommitBatchRollsBackAndRecoversChild(t *testing.T) {
	store, _ := openTestStore(t)
	ctx := context.Background()
	parent := Task{"id": "batch-parent", "status": TaskRunning, "task_type": "scan", "created_at": NowISO()}
	if err := store.Upsert(ctx, parent); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`CREATE TRIGGER stop_child BEFORE INSERT ON tasks WHEN NEW.status='queued' BEGIN SELECT RAISE(ABORT,'stop_child'); END`); err != nil {
		t.Fatal(err)
	}
	parentOK := parent.Clone()
	parentOK["status"] = TaskSucceeded
	child := Task{"id": "batch-child", "status": TaskQueued, "task_type": "scrape", "batch_id": "batch-parent", "created_at": NowISO()}
	ok, err := store.CommitBatch(ctx, parentOK, []Task{child}, TaskQueued, TaskRunning)
	if err == nil || ok {
		t.Fatalf("commit under trigger ok=%v err=%v, want error", ok, err)
	}
	record, err := store.Record(ctx, parent.ID(), false)
	if err != nil || record == nil || record.Status() != TaskRunning {
		t.Fatalf("parent after rollback=%v err=%v", record, err)
	}
	if _, err := store.Record(ctx, child.ID(), false); err != nil {
		t.Fatal(err)
	}
	if record, _ := store.Record(ctx, child.ID(), false); record != nil {
		t.Fatalf("child must be rolled back: %v", record)
	}
	if _, err := store.DB().Exec(`DROP TRIGGER stop_child`); err != nil {
		t.Fatal(err)
	}
	ok, err = store.CommitBatch(ctx, parentOK, []Task{child}, TaskQueued, TaskRunning)
	if err != nil || !ok {
		t.Fatalf("commit after trigger drop ok=%v err=%v", ok, err)
	}
	record, _ = store.Record(ctx, parent.ID(), false)
	if record == nil || record.Status() != TaskSucceeded {
		t.Fatalf("parent after commit=%v", record)
	}
	recoverable, err := store.Recoverable(ctx)
	if err != nil || len(recoverable) != 1 || recoverable[0].ID() != child.ID() {
		t.Fatalf("recoverable=%v err=%v", recoverable, err)
	}
	m, err := NewManager(ManagerConfig{
		Store: store, DataDir: t.TempDir(), VendorDir: t.TempDir(), Workers: 1, DisableWorkerStart: true,
		CommandBuilder: func(Task) (string, []string, error) { return "unused", nil, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := m.RecoverInterruptedTasks(ctx); err != nil || changed != 1 {
		t.Fatalf("recover changed=%d err=%v", changed, err)
	}
	if m.PendingCount() != 1 {
		t.Fatalf("recovered child not queued: pending=%d", m.PendingCount())
	}
	taken, _, ok := m.TakePending()
	if !ok || taken.ID() != child.ID() {
		t.Fatalf("recovered pending=%v ok=%v", taken, ok)
	}
	// Cancelled parent precondition: no parent update and no children.
	cancelled := parent.Clone()
	cancelled["id"] = "batch-cancelled"
	cancelled["status"] = TaskCancelled
	if err := store.Upsert(ctx, cancelled); err != nil {
		t.Fatal(err)
	}
	cancelledOK := cancelled.Clone()
	cancelledOK["status"] = TaskSucceeded
	child2 := Task{"id": "batch-child-2", "status": TaskQueued, "batch_id": cancelled.ID(), "created_at": NowISO()}
	ok, err = store.CommitBatch(ctx, cancelledOK, []Task{child2}, TaskQueued, TaskRunning)
	if err != nil || ok {
		t.Fatalf("cancelled parent commit ok=%v err=%v", ok, err)
	}
	if record, _ := store.Record(ctx, cancelled.ID(), false); record == nil || record.Status() != TaskCancelled {
		t.Fatalf("cancelled parent changed: %v", record)
	}
	if record, _ := store.Record(ctx, child2.ID(), false); record != nil {
		t.Fatalf("child created for cancelled parent: %v", record)
	}
}

func TestRunTaskCancelDuringStartDoesNotBecomeRunning(t *testing.T) {
	store, _ := openTestStore(t)
	ctx := context.Background()
	task := Task{"id": "start-race", "status": TaskQueued, "task_type": "scrape", "config_path": "unused", "created_at": NowISO()}
	if err := store.Upsert(ctx, task); err != nil {
		t.Fatal(err)
	}
	var m *Manager
	fired := false
	commandBuilt := false
	var err error
	m, err = NewManager(ManagerConfig{
		Store: store, DataDir: t.TempDir(), VendorDir: t.TempDir(), DisableWorkerStart: true,
		Now: func() time.Time {
			if !fired && task.Status() == TaskRunning {
				fired = true
				ok, cancelErr := m.Cancel(context.Background(), task.ID())
				if !ok || cancelErr != nil {
					t.Fatalf("cancel ok=%v err=%v", ok, cancelErr)
				}
			}
			return time.Now()
		},
		CommandBuilder: func(Task) (string, []string, error) {
			commandBuilt = true
			return "unused", nil, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.RunTask(ctx, task); err != nil {
		t.Fatalf("RunTask: %v", err)
	}
	if !fired {
		t.Fatal("cancel was not injected during start")
	}
	if commandBuilt {
		t.Fatal("cancelled task reached command construction")
	}
	record, err := store.Record(ctx, task.ID(), false)
	if err != nil || record == nil || record.Status() != TaskCancelled {
		t.Fatalf("record=%v err=%v", record, err)
	}
	recoverable, err := store.Recoverable(ctx)
	if err != nil || len(recoverable) != 0 {
		t.Fatalf("cancelled start must not be recoverable: %v err=%v", recoverable, err)
	}
	if changed, err := m.RecoverInterruptedTasks(ctx); err != nil || changed != 0 {
		t.Fatalf("recovery changed=%d err=%v", changed, err)
	}
	if m.PendingCount() != 0 {
		t.Fatalf("pending after recovery=%d", m.PendingCount())
	}
}

func TestPrimaryStartedIndexReleasedWhenNoPairedChild(t *testing.T) {
	store := newMemStore("release-primary")
	m, err := NewManager(ManagerConfig{
		Store: store, DataDir: t.TempDir(), VendorDir: t.TempDir(), Workers: 2,
		Handlers: map[string]TaskHandler{
			"scan": func(context.Context, *Manager, Task) error { return nil },
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		m.Enqueue(Task{"id": fmt.Sprintf("scan-%d", i), "task_type": "scan"})
	}
	m.Wait()
	m.Close()
	m.mu.Lock()
	running, started, blocked := len(m.running), len(m.primaryStarted), len(m.pairBlocked)
	m.mu.Unlock()
	if running != 0 || started != 0 || blocked != 0 {
		t.Fatalf("idle maps running=%d primaryStarted=%d pairBlocked=%d", running, started, blocked)
	}
}

func TestPrimaryStartedIndexReleasedAfterPairedChildFinishes(t *testing.T) {
	store := newMemStore("release-paired")
	primary := Task{"id": "primary-1", "task_type": "scan", "status": TaskQueued, "batch_id": "b1", "task_concurrency": 1}
	child := Task{
		"id": "preview-1", "task_type": "preview", "status": TaskQueued, "batch_id": "b1",
		"task_concurrency": 2, "parallel_preview_of": "primary-1",
	}
	if err := store.Upsert(context.Background(), primary); err != nil {
		t.Fatal(err)
	}
	if err := store.Upsert(context.Background(), child); err != nil {
		t.Fatal(err)
	}
	m, err := NewManager(ManagerConfig{
		Store: store, DataDir: t.TempDir(), VendorDir: t.TempDir(), Workers: 2,
		Handlers: map[string]TaskHandler{
			"scan": func(ctx context.Context, m *Manager, task Task) error {
				task["status"] = TaskSucceeded
				return m.persistTask(ctx, task)
			},
			"preview": func(ctx context.Context, m *Manager, task Task) error {
				task["status"] = TaskSucceeded
				return m.persistTask(ctx, task)
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	m.Enqueue(primary)
	m.Enqueue(child)
	m.Wait()
	m.Close()
	m.mu.Lock()
	running, started, blocked, paired := len(m.running), len(m.primaryStarted), len(m.pairBlocked), len(m.pairedRunning)
	m.mu.Unlock()
	if running != 0 || started != 0 || blocked != 0 || paired != 0 {
		t.Fatalf("idle maps running=%d primaryStarted=%d pairBlocked=%d pairedRunning=%d", running, started, blocked, paired)
	}
}
