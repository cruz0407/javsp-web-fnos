package tasks

import (
	"context"
	"testing"
	"time"
)

func TestQueueCopyCountersAreRunLocal(t *testing.T) {
	var end map[string]any
	m, err := NewManager(ManagerConfig{Store: newMemStore("copy"), OnOperation: func(kind string, fields map[string]any) {
		if kind == "task_end" {
			end = fields
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	var fetch context.Context
	m.RegisterHandler("copy", func(ctx context.Context, _ *Manager, task Task) error {
		fetch = CopyFetchContext(ctx)
		if task.ID() == "first" {
			for _, result := range []string{"not_found", "missing_plot", "empty_plot", "wrong_code", "manual_verification", "blocked", "network_error", "http_error", "timeout", "parse_error", "private", "success"} {
				CountCopyAttempt(ctx, result)
			}
		}
		return nil
	})
	for _, id := range []string{"first", "second"} {
		if err := m.RunTask(context.Background(), Task{"id": id, "task_type": "copy"}); err != nil {
			t.Fatal(err)
		}
		if fetch.Err() != context.Canceled || len(m.copyRuns) != 0 {
			t.Fatal("copy context leaked")
		}
		if id == "first" {
			for k, n := range map[string]int{"copy_not_found": 1, "copy_empty": 2, "copy_mismatch": 1, "copy_verification": 2, "copy_network": 2, "copy_timeout": 1, "copy_parse": 1, "copy_other": 1, "copy_success": 1} {
				if end[k] != n {
					t.Errorf("%s count=%v", k, end[k])
				}
			}
			if len(end) != 13 {
				t.Fatal("unexpected field")
			}
		} else if len(end) != 4 {
			t.Fatal("previous run counters reused")
		}
	}
}

func TestQueueWaitAndBatchBypass(t *testing.T) {
	first, release, bypass := make(chan struct{}), make(chan struct{}), make(chan struct{})
	events := make(chan map[string]any, 3)
	m, err := NewManager(ManagerConfig{Workers: 2, Store: newMemStore("queue"), OnOperation: func(kind string, fields map[string]any) {
		if kind == "task_start" {
			events <- fields
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	m.RegisterHandler("copy", func(_ context.Context, _ *Manager, task Task) error {
		switch task.ID() {
		case "first":
			close(first)
			<-release
		case "other":
			close(bypass)
		}
		return nil
	})
	enqueue := func(id, batch string) {
		m.Enqueue(Task{"id": id, "batch_id": batch, "task_type": "copy", "task_concurrency": 1})
	}
	enqueue("first", "a")
	<-first
	enqueue("second", "a")
	enqueue("other", "b")
	select {
	case <-bypass:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("other batch stalled")
	}
	close(release)
	m.Wait()
	for i, want := range []string{"first", "other", "second"} {
		e := <-events
		ms, ok := e["queue_wait_ms"].(int64)
		if e["task_id"] != want || !ok || ms < 0 || e["batch_blocked"] != (i == 2) {
			t.Fatalf("unexpected start: %v", e)
		}
	}
}
