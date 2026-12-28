package tasks

import "context"

// A handler must retain its original context for cancellation checks, preview
// cleanup and terminal writes. Only the sidecar gets the interruptible child.
type copyRun struct {
	id     string
	fetch  context.Context
	cancel context.CancelFunc
	counts map[string]int
}
type copyRunKey struct{}

func (m *Manager) startCopyRun(ctx context.Context, id string) (context.Context, *copyRun) {
	fetch, cancel := context.WithCancel(ctx)
	run := &copyRun{id: id, fetch: fetch, cancel: cancel, counts: make(map[string]int)}
	m.mu.Lock()
	if m.copyRuns == nil {
		m.copyRuns = make(map[*copyRun]struct{})
	}
	m.copyRuns[run] = struct{}{}
	if m.cancelled[id] || m.deleted[id] {
		cancel()
	}
	m.mu.Unlock()
	return context.WithValue(ctx, copyRunKey{}, run), run
}
func (m *Manager) finishCopyRun(run *copyRun) {
	m.mu.Lock()
	delete(m.copyRuns, run)
	m.mu.Unlock()
	run.cancel()
}

func CopyFetchContext(ctx context.Context) context.Context {
	if run, _ := ctx.Value(copyRunKey{}).(*copyRun); run != nil {
		return run.fetch
	}
	return ctx
}

// CountCopyAttempt is called synchronously by the handler, once per returned
// source row. Never use arbitrary provider strings as metric keys or values.
func CountCopyAttempt(ctx context.Context, result string) {
	run, _ := ctx.Value(copyRunKey{}).(*copyRun)
	if run == nil {
		return
	}
	key := "copy_other"
	switch result {
	case "success":
		key = "copy_success"
	case "not_found":
		key = "copy_not_found"
	case "empty_plot", "missing_plot":
		key = "copy_empty"
	case "wrong_code":
		key = "copy_mismatch"
	case "manual_verification", "blocked":
		key = "copy_verification"
	case "timeout":
		key = "copy_timeout"
	case "network_error", "http_error":
		key = "copy_network"
	case "parse_error":
		key = "copy_parse"
	}
	run.counts[key]++
}
