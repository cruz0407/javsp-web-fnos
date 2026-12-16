package tasks

import (
	"context"
	"sync"
	"testing"
)

// TestEnqueueCopiesTaskForWorkerOwnership locks the fix for the fatal
// "concurrent map read and map write" seen when a caller serialises the task it
// just enqueued (taskscan returns the task in the POST /api/tasks response)
// while the worker mutates its own copy.
func TestEnqueueCopiesTaskForWorkerOwnership(t *testing.T) {
	store := newMemStore("enqueue-copy")
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	manager, err := NewManager(ManagerConfig{
		Store:   store,
		Workers: 1,
		Handlers: map[string]TaskHandler{
			"scan": func(ctx context.Context, m *Manager, task Task) error {
				// The worker owns (and mutates) the task map while running.
				task["status"] = TaskRunning
				task["progress"] = map[string]any{"stage": "scanning"}
				task["worker_marker"] = "set-by-worker"
				once.Do(func() { close(started) })
				<-release
				task["status"] = TaskFailed
				task["error"] = "worker finished"
				// Handler tasks own their terminal persist (RunTask returns the
				// handler result without writing a terminal state).
				_ = m.cfg.Store.Upsert(ctx, task)
				return nil
			},
		},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer manager.Close()

	caller := Task{
		"id":        "enq-1",
		"status":    TaskQueued,
		"task_type": "scan",
		"scan":      map[string]any{"discovered_files": 0},
	}
	manager.Enqueue(caller)
	<-started

	// The caller's snapshot must be untouched by the worker: no concurrent map
	// write can land on it, and it still describes the queued request.
	if caller["status"] != TaskQueued {
		t.Fatalf("caller status mutated by worker: %v", caller["status"])
	}
	if _, ok := caller["worker_marker"]; ok {
		t.Fatalf("caller map mutated by worker: %v", caller)
	}
	if _, ok := caller["progress"]; ok {
		t.Fatalf("caller map gained worker progress: %v", caller)
	}
	// Nested maps are copied too (mutating the worker's copy must not touch the
	// caller's nested structure).
	if _, ok := caller["scan"].(map[string]any)["worker"]; ok {
		t.Fatalf("caller nested map mutated: %v", caller["scan"])
	}

	close(release)
	manager.Wait()

	// The persisted record carries the worker's terminal state.
	record, err := store.Record(context.Background(), "enq-1", false)
	if err != nil || record == nil {
		t.Fatalf("record err=%v", err)
	}
	if record.String("status") != TaskFailed {
		t.Fatalf("persisted status=%v want failed", record["status"])
	}
	if caller["status"] != TaskQueued {
		t.Fatalf("caller snapshot changed after worker finished: %v", caller["status"])
	}
}
