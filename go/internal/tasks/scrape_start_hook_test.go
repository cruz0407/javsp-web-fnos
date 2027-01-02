package tasks

import (
	"context"
	"errors"
	"os"
	"reflect"
	"sync"
	"testing"
)

// hookRecorder captures the 364 OnStart/OnFinish/OnStop hook order.
type hookRecorder struct {
	mu         sync.Mutex
	events     []string
	startState string
	finishState string
	stopState  string
	startedMsg bool
}

func (h *hookRecorder) record(event string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.events = append(h.events, event)
}

func (h *hookRecorder) snapshot() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.events...)
}

// TestRunTaskStartStopHooksWrapScrapeWorker proves the 364 hook contract on the
// scrape worker path: OnStart runs after the task row is persisted as running
// and before the worker spawns, OnFinish runs on success, and OnStop runs once
// for every outcome (here after OnFinish).
func TestRunTaskStartStopHooksWrapScrapeWorker(t *testing.T) {
	store, _ := openTestStore(t)
	ctx := context.Background()
	temp := t.TempDir()
	rec := &hookRecorder{}
	task := storeTestItem(temp, "scrape-hooks", TaskQueued, map[string]any{"task_type": "scrape"})
	manager, err := NewManager(ManagerConfig{
		Store: store, DataDir: t.TempDir(), VendorDir: t.TempDir(), Workers: 1,
		CommandBuilder: func(Task) (string, []string, error) {
			return os.Args[0], []string{"-test.run=^TestHelperProcess$"}, nil
		},
		EnvBuilder: func(Task) (map[string]string, error) {
			return map[string]string{"GO_WANT_HELPER_PROCESS": "1", "HELPER_MODE": "ipc"}, nil
		},
		OnStart: func(t Task) {
			rec.record("start")
			if record, err := store.Record(ctx, t.ID(), false); err == nil && record != nil {
				rec.mu.Lock()
				rec.startState = string(record.Status())
				rec.mu.Unlock()
			}
		},
		OnFinish: func(Task) { rec.record("finish") },
		OnStop: func(t Task) {
			rec.record("stop")
			rec.mu.Lock()
			rec.stopState = string(t.Status())
			rec.mu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.RunTask(ctx, task.Clone()); err != nil {
		t.Fatalf("RunTask: %v", err)
	}
	if got := rec.snapshot(); !reflect.DeepEqual(got, []string{"start", "finish", "stop"}) {
		t.Fatalf("hook order = %v, want [start finish stop]", got)
	}
	if rec.startState != string(TaskRunning) {
		t.Fatalf("OnStart saw task status %q, want running (row persisted before the hook)", rec.startState)
	}
	if rec.stopState != string(TaskSucceeded) {
		t.Fatalf("OnStop saw task status %q, want succeeded", rec.stopState)
	}
	final, err := store.Record(ctx, task.ID(), false)
	if err != nil || final == nil || final.Status() != TaskSucceeded {
		t.Fatalf("final record = %v (%v)", final, err)
	}
}

// TestRunTaskStopHookRunsOnFailedScrape: the manager calls OnFinish for a
// failed scrape too (the hook gates on status on its own), and OnStop runs once
// afterwards with the failed status so a parallel preview step is cancelled and
// waited for before the terminal state is persisted.
func TestRunTaskStopHookRunsOnFailedScrape(t *testing.T) {
	store, _ := openTestStore(t)
	ctx := context.Background()
	temp := t.TempDir()
	rec := &hookRecorder{}
	task := storeTestItem(temp, "scrape-hooks-fail", TaskQueued, map[string]any{"task_type": "scrape"})
	manager, err := NewManager(ManagerConfig{
		Store: store, DataDir: t.TempDir(), VendorDir: t.TempDir(), Workers: 1,
		CommandBuilder: func(Task) (string, []string, error) {
			return os.Args[0], []string{"-test.run=^TestHelperProcess$"}, nil
		},
		EnvBuilder: func(Task) (map[string]string, error) {
			return map[string]string{"GO_WANT_HELPER_PROCESS": "1", "HELPER_MODE": "exit7"}, nil
		},
		OnStart: func(Task) { rec.record("start") },
		OnFinish: func(t Task) {
			rec.record("finish")
			rec.mu.Lock()
			rec.finishState = string(t.Status())
			rec.mu.Unlock()
		},
		OnStop: func(t Task) {
			rec.record("stop")
			rec.mu.Lock()
			rec.stopState = string(t.Status())
			rec.mu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.RunTask(ctx, task.Clone()); err != nil {
		t.Fatalf("RunTask: %v", err)
	}
	if got := rec.snapshot(); !reflect.DeepEqual(got, []string{"start", "finish", "stop"}) {
		t.Fatalf("hook order = %v, want [start finish stop]", got)
	}
	if rec.finishState != string(TaskFailed) || rec.stopState != string(TaskFailed) {
		t.Fatalf("OnFinish saw %q, OnStop saw %q; want failed for both", rec.finishState, rec.stopState)
	}
	final, err := store.Record(ctx, task.ID(), false)
	if err != nil || final == nil || final.Status() != TaskFailed {
		t.Fatalf("final record = %v (%v)", final, err)
	}
}

// TestRunTaskStopHookRunsOnStartupFailure: a worker that never spawns (command
// build failure) still releases the hook state started in OnStart.
func TestRunTaskStopHookRunsOnStartupFailure(t *testing.T) {
	store, _ := openTestStore(t)
	ctx := context.Background()
	temp := t.TempDir()
	rec := &hookRecorder{}
	task := storeTestItem(temp, "scrape-hooks-startup", TaskQueued, map[string]any{"task_type": "scrape"})
	manager, err := NewManager(ManagerConfig{
		Store: store, DataDir: t.TempDir(), VendorDir: t.TempDir(), Workers: 1,
		CommandBuilder: func(Task) (string, []string, error) {
			return "", nil, errors.New("no such sidecar")
		},
		OnStart: func(Task) { rec.record("start") },
		OnStop:  func(Task) { rec.record("stop") },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.RunTask(ctx, task.Clone()); err != nil {
		t.Fatalf("RunTask: %v", err)
	}
	if got := rec.snapshot(); !reflect.DeepEqual(got, []string{"start", "stop"}) {
		t.Fatalf("hook order = %v, want [start stop]", got)
	}
	final, err := store.Record(ctx, task.ID(), false)
	if err != nil || final == nil || final.Status() != TaskFailed {
		t.Fatalf("final record = %v (%v)", final, err)
	}
}

// TestRunTaskHooksSkipHandlerTasks: handler-owned task types (copy/preview/...)
// dispatch before the worker path, so the scrape start/stop hooks never run.
func TestRunTaskHooksSkipHandlerTasks(t *testing.T) {
	store, _ := openTestStore(t)
	ctx := context.Background()
	temp := t.TempDir()
	rec := &hookRecorder{}
	task := storeTestItem(temp, "copy-hooks", TaskQueued, map[string]any{"task_type": "copy"})
	manager, err := NewManager(ManagerConfig{
		Store: store, DataDir: t.TempDir(), VendorDir: t.TempDir(), Workers: 1,
		CommandBuilder: func(Task) (string, []string, error) {
			t.Fatal("handler tasks must not spawn the scrape worker")
			return "", nil, nil
		},
		OnStart: func(Task) { rec.record("start") },
		OnStop:  func(Task) { rec.record("stop") },
	})
	if err != nil {
		t.Fatal(err)
	}
	manager.RegisterHandler("copy", func(ctx context.Context, m *Manager, task Task) error {
		task["status"] = TaskSucceeded
		return nil
	})
	if err := manager.RunTask(ctx, task.Clone()); err != nil {
		t.Fatalf("RunTask: %v", err)
	}
	if got := rec.snapshot(); len(got) != 0 {
		t.Fatalf("handler task ran scrape hooks: %v", got)
	}
}
