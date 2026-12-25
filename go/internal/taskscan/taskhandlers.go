package taskscan

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/tasks"
)

// The copy / preview / artwork_repair task types are created by the smart gap
// plan (taskscan/gap.go, tasks.PrepareTasks) and by task retries. Python runs
// them in-process (tasks._run_task → _run_copy_task / _run_preview_task /
// artwork_repair.run); the Go port registers one Manager handler per type in
// RegisterHandlers, reusing artwork's local preview / NFO / cover-retry ports
// and running the Python movie_copy/copy_translate sidecar for the plot fetch.

// ManualScopeRegistry mirrors browser_manager.register_scope / close_scope.
// *sidecar.ScopeManager satisfies it.
type ManualScopeRegistry interface {
	RegisterScope(scope string, manualTimeout int) map[string]string
	CloseScope(scope string) error
}

// taskGone mirrors tasks._deleted_tasks / _cancelled_tasks for handler-owned
// tasks: Manager.Cancel persists status=cancelled, and a deleted task has no
// row in tasks.db any more.
func (s *Service) taskGone(ctx context.Context, taskID string) (deleted, cancelled bool) {
	if s.store == nil {
		return false, false
	}
	record, err := s.store.Record(ctx, taskID, false)
	if err != nil {
		return false, false
	}
	if record == nil {
		return true, false
	}
	return false, record.Status() == tasks.TaskCancelled
}

// handlerCancelled reports whether a handler should stop now. It is the
// equivalent of the `if task_id in _cancelled_tasks or task['status'] ==
// 'cancelled'` checks spread through _run_copy_task / _run_preview_task.
func (s *Service) handlerCancelled(ctx context.Context, taskID string) bool {
	deleted, cancelled := s.taskGone(ctx, taskID)
	return deleted || cancelled
}

// persistHandlerTask mirrors tasks._persist's deleted guard: a task removed
// while the handler runs must not be re-inserted by the handler's write.
func (s *Service) persistHandlerTask(ctx context.Context, task tasks.Task) error {
	if s.store == nil {
		return errors.New("任务存储未初始化")
	}
	if record, err := s.store.Record(ctx, task.ID(), false); err == nil && record == nil {
		return nil
	}
	return s.persistTask(ctx, task)
}

// appendProgressEvent mirrors the `event(stage, **payload)` helper of
// _run_copy_task: one JAVSP_PROGRESS marker line whose JSON keeps Python dict
// insertion order (progress.FromLogs / TaskProgress parse it back).
func appendProgressEvent(logs []string, event *pyjson.OrderedMap) []string {
	encoded, err := tasks.DumpJSON(event)
	if err != nil {
		return logs
	}
	return append(logs, progressMarker+encoded)
}

// progressMarker is the frozen JAVSP_PROGRESS prefix the sidecar prints.
const progressMarker = "JAVSP_PROGRESS "

// finishHandlerTask mirrors the `finally:` block shared by the copy and
// preview handlers: clean+tail the log, recompute progress, drop cancel
// markers and persist. With a manager it uses PersistHandlerResult, which
// serializes with Manager.Cancel and lets a store-side cancellation/deletion
// win over a concurrently finishing succeeded handler (H-2).
func (s *Service) finishHandlerTask(ctx context.Context, m *tasks.Manager, task tasks.Task, logs []string) error {
	task["log_tail"] = tasks.TailLogs(tasks.CleanLogLines(logs), maxLogLines)
	task["progress"] = tasks.TaskProgress(task, tasks.ToStrings(task["log_tail"]))
	if m != nil {
		return m.PersistHandlerResult(ctx, task)
	}
	return s.persistHandlerTask(ctx, task)
}

// notifyFnos mirrors tasks._notify_fnos_after_scrape: the coordinator's
// OnFinish hook queues the fnOS auto-sync for a succeeded task. The manager
// only calls OnFinish on the Python worker path, so handlers call it here.
func (s *Service) notifyFnos(task tasks.Task) {
	if s.deps.OnFinish != nil && task.Status() == tasks.TaskSucceeded {
		s.deps.OnFinish(task)
	}
}

// artworkJobStart / artworkJobDone mirror artwork_repair.running_jobs.
func (s *Service) artworkJobStart(taskID string) {
	s.artworkMu.Lock()
	s.artworkJobs[taskID] = true
	s.artworkMu.Unlock()
}

func (s *Service) artworkJobDone(taskID string) {
	s.artworkMu.Lock()
	delete(s.artworkJobs, taskID)
	s.artworkMu.Unlock()
}

// artworkJobIDs lists the live artwork_repair handler task ids.
func (s *Service) artworkJobIDs() []string {
	s.artworkMu.Lock()
	defer s.artworkMu.Unlock()
	if len(s.artworkJobs) == 0 {
		return nil
	}
	out := make([]string, 0, len(s.artworkJobs))
	for id := range s.artworkJobs {
		out = append(out, id)
	}
	return out
}

// taskNetworkOptions mirrors manual_verification_task.network_options: the
// task's own preset snapshot (config_path) wins over the embedded network map
// so a changed preset never rewrites a queued task's timeout.
func (s *Service) taskNetworkOptions(task tasks.Task) (enabled bool, timeout int) {
	timeout = manualTimeoutDefault
	network := tasks.MapValue(task["network"])
	if path := strings.TrimSpace(task.String("config_path")); path != "" {
		if raw, err := os.ReadFile(path); err == nil {
			if parsed, parseErr := tasks.ParseYAMLConfig(string(raw)); parseErr == nil {
				if loaded := tasks.MapValue(tasks.MapValue(parsed)["network"]); loaded != nil {
					network = loaded
				}
			}
		}
	}
	if network == nil {
		return false, timeout
	}
	enabled = network["manual_browser_enabled"] == true
	if value, ok := network["manual_browser_timeout"]; ok {
		if seconds, valid := tasks.ToInt(value); valid {
			timeout = clampManualTimeout(seconds)
		}
	}
	return enabled, timeout
}

const (
	manualTimeoutDefault = 180
	manualTimeoutMin     = 30
	manualTimeoutMax     = 300
)

// clampManualTimeout mirrors manual_verification_task.clamp_timeout.
func clampManualTimeout(value int) int {
	if value < manualTimeoutMin {
		return manualTimeoutMin
	}
	if value > manualTimeoutMax {
		return manualTimeoutMax
	}
	return value
}

// handlerEnv mirrors tasks._run_task's worker environment for an in-process
// handler that spawns a Python one-shot script: it reuses Manager.buildEnv so
// PYTHONPATH, the data/custom-crawler paths and the coordinator's EnvBuilder
// (manual-browser scope, CookieCloud snapshot, channel health skip file) are
// the same a scrape worker gets.
func (s *Service) handlerEnv(m *tasks.Manager, task tasks.Task) []string {
	if m != nil {
		if env, err := m.WorkerEnv(task); err == nil {
			return env
		}
	}
	return append([]string(nil), os.Environ()...)
}

// textOf renders a JSON-ish value as a trimmed string (nil -> "").
func textOf(value any) string {
	if text, ok := value.(string); ok {
		return strings.TrimSpace(text)
	}
	return ""
}

// envValue reads one KEY=VALUE entry from an environment slice.
func envValue(env []string, key string) string {
	prefix := key + "="
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			return strings.TrimPrefix(entry, prefix)
		}
	}
	return ""
}

// nowISO returns the frozen task timestamp used by handler writes.
func nowISOAt(now func() time.Time) string { return tasks.FormatISO(now()) }
