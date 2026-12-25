package tasks

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// TaskGonePollInterval is how often a TaskGoneWatcher re-reads the task store
// while a post-processing step (the internal local-preview step or a scrape's
// OnFinish preview) runs. A cancelled/deleted task is persisted to the store by
// Manager.Cancel / delete handlers, so polling the store (not the in-memory
// task map) detects cancellation that arrives while the step is blocked in
// ffmpeg/ffprobe.
var TaskGonePollInterval = 50 * time.Millisecond

// TaskGoneWatcher cancels its Context as soon as the watched task row is
// marked cancelled or deleted in the TaskStore. It is used by the
// post-processing preview steps so a user "stop task" request interrupts the
// blocking ffmpeg/ffprobe work instead of letting it finish and overwrite the
// cancelled state with succeeded.
type TaskGoneWatcher struct {
	ctx    context.Context
	cancel context.CancelFunc
	stop   chan struct{}
	done   chan struct{}

	stopOnce  sync.Once
	seen      atomic.Bool
	deleted   atomic.Bool
	cancelled atomic.Bool

	// pollInterval is only used by tests.
	pollInterval time.Duration
}

// WatchTaskGone starts watching taskID in store. The returned watcher owns a
// goroutine that stops on Stop() or when the parent context ends; callers must
// always call Stop (safe to call multiple times). A task row that was never
// present (unit tests that call a hook with an unpersisted task) is not treated
// as deleted; once a row has been observed, disappearing counts as deletion.
func WatchTaskGone(parent context.Context, store *TaskStore, taskID string, interval time.Duration) *TaskGoneWatcher {
	if parent == nil {
		parent = context.Background()
	}
	if interval <= 0 {
		interval = TaskGonePollInterval
	}
	ctx, cancel := context.WithCancel(parent)
	w := &TaskGoneWatcher{
		ctx:          ctx,
		cancel:       cancel,
		stop:         make(chan struct{}),
		done:         make(chan struct{}),
		pollInterval: interval,
	}
	if store == nil || taskID == "" {
		close(w.done)
		return w
	}
	// One synchronous probe records whether the row exists, so a cancel/delete
	// that landed before the watcher started is still seen immediately and so
	// "never existed" is distinguishable from "deleted while running".
	if record, err := store.Record(context.Background(), taskID, false); err == nil && record != nil {
		w.seen.Store(true)
		if record.Status() == TaskCancelled {
			w.cancelled.Store(true)
			cancel()
			close(w.done)
			return w
		}
	}
	go func() {
		defer close(w.done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-w.stop:
				return
			case <-parent.Done():
				return
			case <-ticker.C:
			}
			record, err := store.Record(context.Background(), taskID, false)
			if err != nil {
				continue
			}
			if record == nil {
				if w.seen.Load() {
					w.deleted.Store(true)
					cancel()
					return
				}
				continue
			}
			w.seen.Store(true)
			if record.Status() == TaskCancelled {
				w.cancelled.Store(true)
				cancel()
				return
			}
		}
	}()
	return w
}

// Context returns the cancellable context tied to the watched task.
func (w *TaskGoneWatcher) Context() context.Context {
	if w == nil || w.ctx == nil {
		return context.Background()
	}
	return w.ctx
}

// Deleted reports whether the watched row disappeared after being observed.
func (w *TaskGoneWatcher) Deleted() bool { return w != nil && w.deleted.Load() }

// Cancelled reports whether the watched row reached the cancelled status.
func (w *TaskGoneWatcher) Cancelled() bool { return w != nil && w.cancelled.Load() }

// Gone reports either deletion or cancellation.
func (w *TaskGoneWatcher) Gone() bool { return w.Deleted() || w.Cancelled() }

// Stop cancels the watcher context and waits for its goroutine to exit.
func (w *TaskGoneWatcher) Stop() {
	if w == nil {
		return
	}
	w.stopOnce.Do(func() {
		close(w.stop)
		if w.cancel != nil {
			w.cancel()
		}
		<-w.done
	})
}
