package tasks

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"javsp-go/internal/contracts"
)

// Store is the persistence surface the queue needs. TaskStore implements it.
type Store interface {
	Upsert(ctx context.Context, task Task) error
	UpsertMany(ctx context.Context, tasks []Task) error
	Record(ctx context.Context, id string, logs bool) (Task, error)
	Load(ctx context.Context, ids []string, logs bool) ([]Task, error)
	Recoverable(ctx context.Context) ([]Task, error)
	Delete(ctx context.Context, id string) (bool, error)
	StoreKey() string
}

// TaskHandler runs a non-scrape task type (copy/preview/scan/gap/artwork_repair).
type TaskHandler func(ctx context.Context, m *Manager, task Task) error

// ManagerConfig configures a Manager. Zero values mirror the Python defaults.
type ManagerConfig struct {
	Store      Store
	DataDir    string
	VendorDir  string
	PythonPath string
	Workers    int

	// CommandBuilder overrides command construction (tests / bundled sidecars).
	CommandBuilder func(task Task) (string, []string, error)
	// EnvBuilder adds/overrides environment variables for the sidecar process.
	EnvBuilder func(task Task) (map[string]string, error)
	// Classifier is used for incremental_check tasks before spawning Python.
	Classifier func(task Task) (Decision, error)
	// OnEvent receives parsed JAVSP_PROGRESS events.
	OnEvent func(task Task, event contracts.IPCEvent)
	// OnOperation receives bounded structured operation events (task start/end,
	// image download/processing, sidecar page release) for the memory
	// operation log. It must never receive media paths/titles/credentials.
	OnOperation func(kind string, fields map[string]any)
	// OnEnqueue observes accepted queue entries (mirrors _enqueue_task patching).
	OnEnqueue func(task Task)
	// OnFinish runs after the task is persisted in a terminal state.
	OnFinish func(task Task)
	// OnStart runs once a scrape (Python worker) task row is persisted as running
	// and before its worker process is spawned (364: the internal local preview
	// step starts here so extraction runs in parallel with metadata/images). It
	// must return promptly; the work belongs in a goroutine on the same task id.
	OnStart func(task Task)
	// OnStop runs when the worker phase of a task that saw OnStart has ended, for
	// every outcome (success, failure, cancellation, startup failure). It runs
	// after OnFinish and before the terminal state is persisted, so a released
	// internal step can still append its log line; OnFinish already joined the
	// internal preview step on success, so OnStop releases whatever is still
	// running. Startup failures that return before the worker spawns call it on
	// the way out.
	OnStop func(task Task)
	// Handlers register non-scrape task_type handlers.
	Handlers map[string]TaskHandler

	PersistInterval time.Duration
	CancelGrace     time.Duration
	Now             func() time.Time
	// DisableWorkerStart prevents lazy goroutine creation (queue tests).
	DisableWorkerStart bool
}

// Keep monotonic queue timing out of the persisted/API task map.
type pendingTask struct {
	Task
	queuedAt     time.Time
	batchBlocked bool
}

// Manager owns the fixed worker pool, per-batch concurrency limiter, lazy start,
// process table, cancellation markers and restart recovery (plan §7.2).
type Manager struct {
	cfg ManagerConfig

	mu             sync.Mutex
	cond           *sync.Cond
	stopping       bool
	workersStarted bool
	workerCount    int
	pending        []pendingTask
	copyRuns       map[*copyRun]struct{}
	workerBatches  map[string]int
	// running holds the ids currently owned by a worker. primaryStarted keeps
	// every primary (non-paired) task id that ever entered execution so its
	// paired preview child can still run after the primary failed; pairBlocked
	// records primaries whose paired children were cancelled.
	running        map[string]bool
	pairedRunning  map[string]string
	primaryStarted map[string]bool
	pairBlocked    map[string]bool
	processes      map[string]*os.Process
	logs           map[string][]string
	cancelled      map[string]bool
	deleted        map[string]bool
	handlers       map[string]TaskHandler
	wg             sync.WaitGroup
}

// recoveredOnce mirrors tasks._recovered_once scoped by (TASKS_DB path, task id).
var recoveredOnce sync.Map

// NewManager builds a task manager. It does not start worker goroutines; they
// start lazily on the first Enqueue.
func NewManager(cfg ManagerConfig) (*Manager, error) {
	if cfg.Store == nil {
		return nil, errors.New("tasks: Store is required")
	}
	if cfg.Workers <= 0 {
		cfg.Workers = WorkersFromEnv()
	}
	cfg.Workers = ClampInt(cfg.Workers, MinWorkers, MaxWorkers)
	if cfg.PersistInterval <= 0 {
		cfg.PersistInterval = 500 * time.Millisecond
	}
	if cfg.CancelGrace <= 0 {
		cfg.CancelGrace = 5 * time.Second
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if strings.TrimSpace(cfg.DataDir) == "" {
		cfg.DataDir = "data"
	}
	if strings.TrimSpace(cfg.PythonPath) == "" {
		cfg.PythonPath = os.Getenv("JAVSP_PYTHON")
		if cfg.PythonPath == "" {
			cfg.PythonPath = "python"
		}
	}
	m := &Manager{
		cfg:            cfg,
		workerBatches:  map[string]int{},
		running:        map[string]bool{},
		pairedRunning:  map[string]string{},
		primaryStarted: map[string]bool{},
		pairBlocked:    map[string]bool{},
		processes:      map[string]*os.Process{},
		logs:           map[string][]string{},
		cancelled:      map[string]bool{},
		deleted:        map[string]bool{},
		handlers:       map[string]TaskHandler{},
	}
	m.cond = sync.NewCond(&m.mu)
	for name, handler := range cfg.Handlers {
		if handler != nil {
			m.handlers[name] = handler
		}
	}
	return m, nil
}

// RegisterHandler registers a non-scrape task handler.
func (m *Manager) RegisterHandler(taskType string, handler TaskHandler) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if handler == nil {
		delete(m.handlers, taskType)
		return
	}
	m.handlers[taskType] = handler
}

// Workers returns the configured global worker limit.
func (m *Manager) Workers() int { return m.cfg.Workers }

// StartedWorkers returns how many worker goroutines were lazily started.
func (m *Manager) StartedWorkers() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.workerCount
}

func (m *Manager) now() time.Time { return m.cfg.Now() }
func (m *Manager) nowISO() string { return FormatISO(m.now()) }

// pairEligibleLocked reports whether a pending paired preview child may start.
// A paired preview only runs after its own film's primary task entered
// execution (running, or already finished when it failed): queued films never
// trigger ffmpeg and the batch concurrency slot stays owned by the primary, not
// by a preview child of another film in the same batch.
func (m *Manager) pairEligibleLocked(task Task) bool {
	primary := task.String("parallel_preview_of")
	if primary == "" {
		return true
	}
	if m.pairBlocked[primary] {
		return false
	}
	return m.running[primary] || m.primaryStarted[primary]
}

func (m *Manager) hasPairedReferenceLocked(primary string) bool {
	for _, task := range m.pending {
		if task.String("parallel_preview_of") == primary {
			return true
		}
	}
	for _, runningPrimary := range m.pairedRunning {
		if runningPrimary == primary {
			return true
		}
	}
	return false
}

// releasePairedPrimaryLocked forgets the pairing index for primary once no
// pending or running paired child still references it (271 07).
func (m *Manager) releasePairedPrimaryLocked(primary string) {
	if primary == "" || m.hasPairedReferenceLocked(primary) {
		return
	}
	delete(m.primaryStarted, primary)
	delete(m.pairBlocked, primary)
}

func (m *Manager) markRunningLocked(task Task) {
	id := task.ID()
	if id == "" {
		return
	}
	m.running[id] = true
	if primary := task.String("parallel_preview_of"); primary != "" {
		m.pairedRunning[id] = primary
	} else {
		m.primaryStarted[id] = true
	}
}

func (m *Manager) finishTaskLocked(task Task, batch string, paired bool) {
	id := task.ID()
	delete(m.running, id)
	if paired {
		primary := task.String("parallel_preview_of")
		delete(m.pairedRunning, id)
		m.releasePairedPrimaryLocked(primary)
		return
	}
	m.workerBatches[batch]--
	if m.workerBatches[batch] == 0 {
		delete(m.workerBatches, batch)
	}
	m.releasePairedPrimaryLocked(id)
}

// takePendingExLocked mirrors tasks._take_pending_task and reports whether the
// taken task is a paired preview child (which consumes no batch concurrency
// slot of its own: it runs alongside its primary film task).
func (m *Manager) takePendingExLocked() (pendingTask, string, bool, bool) {
	for index, entry := range m.pending {
		task := entry.Task
		batch := task.String("batch_id")
		if batch == "" {
			batch = task.ID()
		}
		if task.String("parallel_preview_of") != "" {
			if !m.pairEligibleLocked(task) {
				continue
			}
			m.pending = append(m.pending[:index], m.pending[index+1:]...)
			m.markRunningLocked(task)
			return entry, batch, true, true
		}
		limit := 1
		if raw, ok := task.Int("task_concurrency"); ok && raw > 0 {
			limit = ClampInt(raw, 1, MaxWorkers)
		}
		if m.workerBatches[batch] < limit {
			m.pending = append(m.pending[:index], m.pending[index+1:]...)
			m.workerBatches[batch]++
			m.markRunningLocked(task)
			return entry, batch, false, true
		}
		m.pending[index].batchBlocked = true
	}
	return pendingTask{}, "", false, false
}

// takePendingLocked mirrors tasks._take_pending_task.
func (m *Manager) takePendingLocked() (Task, string, bool) {
	entry, batch, _, ok := m.takePendingExLocked()
	return entry.Task, batch, ok
}

// TakePending removes the next eligible pending task (test seam).
func (m *Manager) TakePending() (Task, string, bool) {
	m.cond.L.Lock()
	defer m.cond.L.Unlock()
	return m.takePendingLocked()
}

// PendingCount returns the queue length.
func (m *Manager) PendingCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.pending)
}

// Enqueue appends a task and lazily starts the fixed worker pool.
// Enqueue hands the task to the worker pool. The worker owns and mutates the
// task map while it runs (status/started_at/progress/logs), so Enqueue stores a
// deep copy and the caller keeps its own snapshot. Without the copy, a caller
// that serialises the enqueued task straight into an HTTP response (taskscan's
// POST /api/tasks and POST /api/tasks/plan return the task they enqueue) races
// the worker with a fatal "concurrent map read and map write".
func (m *Manager) Enqueue(task Task) {
	queued := task
	if task != nil {
		if copied, ok := DeepCopyValue(task).(map[string]any); ok {
			queued = Task(copied)
		}
	}
	m.cond.L.Lock()
	m.pending = append(m.pending, pendingTask{Task: queued, queuedAt: time.Now()})
	// A historical paired preview child enqueued after its primary already
	// finished must still be allowed to run; terminal primaries are indexed
	// only for this pairing case and released when the child finishes (271 07).
	if primary := queued.String("parallel_preview_of"); primary != "" && !m.running[primary] && !m.primaryStarted[primary] && !m.pairBlocked[primary] {
		if record, err := m.cfg.Store.Record(context.Background(), primary, false); err == nil && record != nil {
			switch record.Status() {
			case TaskSucceeded, TaskFailed:
				m.primaryStarted[primary] = true
			case TaskCancelled:
				m.pairBlocked[primary] = true
			}
		}
	}
	if !m.workersStarted && !m.cfg.DisableWorkerStart {
		m.workersStarted = true
		for index := 0; index < m.cfg.Workers; index++ {
			m.workerCount++
			m.wg.Add(1)
			go m.taskWorker(index)
		}
	}
	m.cond.Broadcast()
	m.cond.L.Unlock()
	if m.cfg.OnEnqueue != nil {
		m.cfg.OnEnqueue(queued)
	}
}

func (m *Manager) logAppendLocked(id, line string) {
	if id == "" || line == "" {
		return
	}
	m.logs[id] = AppendLogLine(m.logs[id], line)
}

func (m *Manager) logsSnapshot(id string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.logs[id]...)
}

func (m *Manager) setProcess(id string, p *os.Process) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p == nil {
		delete(m.processes, id)
	} else {
		m.processes[id] = p
	}
}

func (m *Manager) getProcess(id string) *os.Process {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.processes[id]
}

// Logs returns a snapshot of the live log ring for task id.
func (m *Manager) Logs(id string) []string { return m.logsSnapshot(id) }

func (m *Manager) taskWorker(index int) {
	defer m.wg.Done()
	for {
		m.cond.L.Lock()
		entry, batch, paired, ok := m.takePendingExLocked()
		for !ok {
			if m.stopping {
				m.cond.L.Unlock()
				return
			}
			m.cond.Wait()
			entry, batch, paired, ok = m.takePendingExLocked()
		}
		m.cond.L.Unlock()
		selected := entry.Task

		func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					// Python catches Exception (not BaseException) and marks failed.
					selected["status"] = TaskFailed
					selected["error"] = fmt.Sprint(recovered)
					selected["finished_at"] = m.nowISO()
					_, _ = m.persistIfActiveOrNew(context.Background(), selected, TaskQueued, TaskRunning)
				}
				m.mu.Lock()
				delete(m.logs, selected.ID())
				m.finishTaskLocked(selected, batch, paired)
				m.cond.Broadcast()
				m.mu.Unlock()
			}()
			if err := m.runTask(context.Background(), entry); err != nil {
				selected["status"] = TaskFailed
				selected["error"] = err.Error()
				selected["finished_at"] = m.nowISO()
				_, _ = m.persistIfActiveOrNew(context.Background(), selected, TaskQueued, TaskRunning)
			}
		}()
	}
}

func (m *Manager) persistTask(ctx context.Context, task Task) error {
	task["updated_at"] = m.nowISO()
	return m.cfg.Store.Upsert(ctx, task)
}

// persistIfActive writes task only while its persisted row is still active
// (queued/running), so start transitions, progress writes and failure cleanup
// never overwrite a concurrent cancellation or re-insert a deleted row. Stores
// without conditional support (test doubles) keep the unconditional behaviour.
func (m *Manager) persistIfActive(ctx context.Context, task Task, allowed ...string) (bool, error) {
	if len(allowed) == 0 {
		allowed = []string{TaskQueued, TaskRunning}
	}
	task["updated_at"] = m.nowISO()
	if store, ok := m.cfg.Store.(interface {
		UpsertIfStatus(context.Context, Task, ...string) (bool, error)
	}); ok {
		return store.UpsertIfStatus(ctx, task, allowed...)
	}
	return true, m.cfg.Store.Upsert(ctx, task)
}

// persistIfActiveOrNew is persistIfActive plus the legacy behaviour for tasks
// that were never persisted (direct RunTask test calls): a missing row is
// inserted only when no in-memory cancel/delete marker exists. A row that is
// present in a terminal state or a cancelled/deleted task is never revived.
func (m *Manager) persistIfActiveOrNew(ctx context.Context, task Task, allowed ...string) (bool, error) {
	applied, err := m.persistIfActive(ctx, task, allowed...)
	if err != nil || applied {
		return applied, err
	}
	m.mu.Lock()
	stopped := m.deleted[task.ID()] || m.cancelled[task.ID()]
	m.mu.Unlock()
	if stopped {
		return false, nil
	}
	record, err := m.cfg.Store.Record(ctx, task.ID(), false)
	if err != nil || record != nil {
		return false, err
	}
	task["updated_at"] = m.nowISO()
	if err := m.cfg.Store.Upsert(ctx, task); err != nil {
		return false, err
	}
	return true, nil
}

// resolveUnstartedTask handles every early return before cmd.Start: it clears
// the in-memory cancel/delete markers and verifies the persisted row is
// terminal. A row left queued/running by a raced cancel is persisted as
// cancelled so restart recovery cannot requeue a stopped task (271 03).
func (m *Manager) resolveUnstartedTask(ctx context.Context, task Task) error {
	finishedAt := m.nowISO()
	m.cond.L.Lock()
	defer m.cond.L.Unlock()
	id := task.ID()
	delete(m.cancelled, id)
	deleted := m.deleted[id]
	delete(m.deleted, id)
	if deleted {
		task["status"] = TaskCancelled
		return nil
	}
	record, err := m.cfg.Store.Record(ctx, id, false)
	if err != nil {
		return err
	}
	if record == nil {
		task["status"] = TaskCancelled
		return nil
	}
	switch record.Status() {
	case TaskCancelled:
		task["status"] = TaskCancelled
		task["error"] = nil
		return nil
	case TaskSucceeded, TaskFailed:
		task["status"] = record.Status()
		return nil
	}
	// The row is still active: cancellation/deletion won in memory before the
	// transition persisted, so write the terminal cancelled state ourselves.
	task["status"] = TaskCancelled
	task["error"] = nil
	task["finished_at"] = finishedAt
	logs := append([]string(nil), task.Strings("log_tail")...)
	if len(logs) == 0 || logs[len(logs)-1] != "任务已停止" {
		logs = append(logs, "任务已停止")
	}
	task["log_tail"] = TailLogs(CleanLogLines(logs), MaxLogLines)
	task["updated_at"] = finishedAt
	return m.cfg.Store.Upsert(ctx, task)
}

// PersistHandlerResult writes a handler-owned task's terminal state with
// cancellation/deletion precedence over success. Manager.Cancel holds the same
// manager lock while it marks and persists the cancelled row, so a cancel that
// returned true can never be overwritten by a concurrently finishing handler:
// either this call observes the cancelled marker/row and persists cancelled,
// or it persists the terminal result first and the later Cancel sees a
// terminal row and returns false. A deleted row is never re-inserted.
func (m *Manager) PersistHandlerResult(ctx context.Context, task Task) error {
	if m == nil || m.cfg.Store == nil {
		return errors.New("任务存储未初始化")
	}
	taskID := task.ID()
	m.cond.L.Lock()
	defer m.cond.L.Unlock()
	cancelled := m.cancelled[taskID]
	deleted := m.deleted[taskID]
	if !cancelled && !deleted {
		if record, err := m.cfg.Store.Record(ctx, taskID, false); err == nil {
			if record == nil {
				deleted = true
			} else if record.Status() == TaskCancelled {
				cancelled = true
			}
		}
	}
	delete(m.cancelled, taskID)
	if deleted {
		return nil
	}
	if cancelled {
		task["status"] = TaskCancelled
		task["error"] = nil
		task["finished_at"] = m.nowISO()
		logs := task.Strings("log_tail")
		if len(logs) == 0 || logs[len(logs)-1] != "任务已停止" {
			logs = append(logs, "任务已停止")
		}
		task["log_tail"] = TailLogs(CleanLogLines(logs), MaxLogLines)
		task["progress"] = TaskProgress(task, task.Strings("log_tail"))
	}
	return m.persistTask(ctx, task)
}

// Wait blocks until the pending queue and all batch reservations are empty.
func (m *Manager) Wait() {
	m.cond.L.Lock()
	defer m.cond.L.Unlock()
	for len(m.pending) > 0 || m.batchReservationsLocked() > 0 {
		m.cond.Wait()
	}
}

func (m *Manager) batchReservationsLocked() int {
	total := 0
	for _, count := range m.workerBatches {
		total += count
	}
	return total
}

// Close stops the worker goroutines after idle.
func (m *Manager) Close() {
	m.cond.L.Lock()
	m.stopping = true
	m.cond.Broadcast()
	m.cond.L.Unlock()
	m.wg.Wait()
}

// Cancel mirrors tasks.cancel_task: mark cancelled, terminate the process and
// persist the cancelled state. A second goroutine kills it after CancelGrace.
func (m *Manager) Cancel(ctx context.Context, taskID string) (bool, error) {
	m.cond.L.Lock()
	defer m.cond.L.Unlock()
	task, err := m.cfg.Store.Record(ctx, taskID, true)
	if err != nil {
		return false, err
	}
	if task == nil {
		return false, nil
	}
	status := task.Status()
	if status != TaskQueued && status != TaskRunning {
		return false, nil
	}
	m.cancelled[taskID] = true
	if _, ok := m.logs[taskID]; !ok {
		m.logs[taskID] = append([]string(nil), task.Strings("log_tail")...)
	}
	logs := m.logs[taskID]
	if len(logs) == 0 || logs[len(logs)-1] != "任务已停止" {
		logs = append(logs, "任务已停止")
	}
	m.logs[taskID] = logs
	if process := m.processes[taskID]; process != nil {
		_ = terminateProcess(process)
		grace := m.cfg.CancelGrace
		go func(id string, p *os.Process) {
			timer := time.NewTimer(grace)
			defer timer.Stop()
			<-timer.C
			m.mu.Lock()
			current := m.processes[id]
			m.mu.Unlock()
			if current == p && processAlive(p) {
				_ = p.Kill()
			}
		}(taskID, process)
	}
	task["status"] = TaskCancelled
	task["finished_at"] = m.nowISO()
	task["error"] = nil
	if task.String("task_type") == "gap" {
		if plan, ok := task["gap_plan"].(map[string]any); ok {
			plan["phase"] = "done"
			plan["message"] = "已取消，未创建修复子任务"
		}
	}
	cleaned := CleanLogLines(m.logs[taskID])
	task["log_tail"] = TailLogs(cleaned, MaxLogLines)
	if err := m.persistTask(ctx, task); err != nil {
		return true, err
	}
	for run := range m.copyRuns {
		if run.id == taskID {
			run.cancel()
		}
	}
	m.cancelPairedChildrenLocked(ctx, taskID)
	m.cond.Broadcast()
	return true, nil
}

// cancelPairedChildrenLocked cancels the paired preview children of a primary
// task the user stopped. Pending children are removed from the queue (they must
// never start for a cancelled film); a paired child already running is marked
// cancelled in the store so its handler stops at the next cancellation check.
func (m *Manager) cancelPairedChildrenLocked(ctx context.Context, primaryID string) {
	if primaryID == "" || !m.hasPairedReferenceLocked(primaryID) {
		return
	}
	m.pairBlocked[primaryID] = true
	kept := m.pending[:0]
	for _, task := range m.pending {
		if task.String("parallel_preview_of") != primaryID {
			kept = append(kept, task)
			continue
		}
		m.cancelled[task.ID()] = true
		m.persistCancelledLocked(ctx, task.Task)
	}
	m.pending = kept
	for childID, primary := range m.pairedRunning {
		if primary != primaryID {
			continue
		}
		m.cancelled[childID] = true
		child, err := m.cfg.Store.Record(ctx, childID, true)
		if err != nil || child == nil {
			continue
		}
		if status := child.Status(); status == TaskQueued || status == TaskRunning {
			m.persistCancelledLocked(ctx, child)
		}
	}
	// Drop the pairing index once every paired child is gone (271 07).
	m.releasePairedPrimaryLocked(primaryID)
}

func (m *Manager) persistCancelledLocked(ctx context.Context, task Task) {
	task["status"] = TaskCancelled
	task["finished_at"] = m.nowISO()
	task["error"] = nil
	logs := append([]string(nil), task.Strings("log_tail")...)
	if len(logs) == 0 || logs[len(logs)-1] != "任务已停止" {
		logs = append(logs, "任务已停止")
	}
	task["log_tail"] = TailLogs(CleanLogLines(logs), MaxLogLines)
	_ = m.persistTask(ctx, task)
}

// defaultCommand builds [python, -m, javsp, -c, config_path].
func (m *Manager) defaultCommand(task Task) (string, []string, error) {
	if m.cfg.CommandBuilder != nil {
		return m.cfg.CommandBuilder(task)
	}
	configPath := task.String("config_path")
	if configPath == "" {
		return "", nil, errors.New("任务缺少 config_path")
	}
	return m.cfg.PythonPath, []string{"-m", "javsp", "-c", configPath}, nil
}

// SidecarRepoRoot mirrors the repository-root entry Python's task runner puts
// on the scraper PYTHONPATH (javsp_web/tasks.py: Path(__file__).parent.parent).
// `python -m javsp` imports javsp_web from this root after a successful crawl
// (manual copy / plot overrides), so the child env must carry it too. The
// bundled layout is <root>/vendor/JavSP; when the layout differs a candidate
// that actually contains javsp_web/ wins, otherwise the derived parent is kept.
func SidecarRepoRoot(vendorDir string) string {
	vendorAbs := AbsPath(vendorDir)
	parent := filepath.Dir(vendorAbs)
	candidates := []string{parent}
	if strings.EqualFold(filepath.Base(parent), "vendor") {
		candidates = append([]string{filepath.Dir(parent)}, candidates...)
	}
	for _, candidate := range candidates {
		if candidate == "" || candidate == string(filepath.Separator) {
			continue
		}
		if info, err := os.Stat(filepath.Join(candidate, "javsp_web")); err == nil && info.IsDir() {
			return candidate
		}
	}
	if len(candidates) > 0 {
		return candidates[0]
	}
	return parent
}

// disabledBuiltInsJSON mirrors tasks.py's
// json.dumps(sorted(get_disabled_built_in_crawlers())): a missing settings file
// or a settings object without the disabled_built_ins key is an empty list, and
// the value is always a JSON array (never null) because javsp parses it with
// set(json.loads(os.environ['JAVSP_WEB_DISABLED_BUILT_INS'])).
func disabledBuiltInsJSON(dataDir string) string {
	disabled := []string{}
	store := NewDataStore(dataDir)
	if raw := asRawMap(store.ReadJSONFallback(FileCrawlerSettings, map[string]any{})); raw != nil {
		if parsed := ToStrings(raw["disabled_built_ins"]); parsed != nil {
			disabled = parsed
		}
	}
	sort.Strings(disabled)
	encoded, err := DumpJSON(disabled)
	if err != nil || strings.TrimSpace(encoded) == "" || strings.TrimSpace(encoded) == "null" {
		return "[]"
	}
	return encoded
}

// WorkerEnv returns the frozen sidecar environment a worker subprocess gets
// for task (buildEnv). In-process handlers that run a Python sidecar one-shot
// script (the copy task's movie_copy/copy_translate bridge) reuse it so the
// PYTHONPATH, data/custom-crawler paths and the coordinator's EnvBuilder
// (manual-browser scope, CookieCloud snapshot, health skip file) match the
// scrape worker exactly.
func (m *Manager) WorkerEnv(task Task) ([]string, error) {
	return m.buildEnv(task)
}

// defaultEnv builds the frozen sidecar environment (task env subset from
// inventory §5.2) plus an integration EnvBuilder hook.
func (m *Manager) buildEnv(task Task) ([]string, error) {
	env := map[string]string{}
	for _, entry := range os.Environ() {
		if idx := strings.Index(entry, "="); idx >= 0 {
			env[entry[:idx]] = entry[idx+1:]
		}
	}
	dataDirAbs := AbsPath(m.cfg.DataDir)
	customCrawlers := filepath.Join(dataDirAbs, DirCrawlers)
	vendorAbs := AbsPath(m.cfg.VendorDir)
	repoRoot := SidecarRepoRoot(vendorAbs)
	pythonPath := []string{customCrawlers, vendorAbs, filepath.Dir(vendorAbs)}
	if repoRoot != "" && !slices.Contains(pythonPath, repoRoot) {
		pythonPath = append(pythonPath, repoRoot)
	}
	if existing := env["PYTHONPATH"]; existing != "" {
		pythonPath = append(pythonPath, existing)
	}
	env["PYTHONPATH"] = strings.Join(pythonPath, string(os.PathListSeparator))
	env["JAVSP_WEB_DATA_DIR"] = dataDirAbs
	env["JAVSP_WEB_CUSTOM_CRAWLERS_DIR"] = AbsPath(customCrawlers)
	env["JAVSP_WEB_DISABLED_BUILT_INS"] = disabledBuiltInsJSON(dataDirAbs)
	env["JAVSP_WEB_SOURCE_CHOICES"] = "{}"
	env["JAVSP_PROGRESS"] = "1"
	env["JAVSP_WEB_SKIP_SOURCES"] = "[]"
	env["JAVSP_WEB_SKIP_REASONS"] = "{}"
	env["JAVSP_WEB_SKIP_FILE"] = filepath.Join(dataDirAbs, FileChannelHealthSkip)
	if backfill, ok := task["backfill"]; ok && backfill != nil {
		if encoded, err := DumpJSON(backfill); err == nil {
			env["JAVSP_BACKFILL"] = encoded
		}
	}
	logsDir := filepath.Join(dataDirAbs, DirTaskLogs)
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		return nil, err
	}
	env["JAVSP_DIAGNOSTIC_LOG"] = filepath.Join(logsDir, task.ID()+".log")
	if m.cfg.EnvBuilder != nil {
		extra, err := m.cfg.EnvBuilder(task)
		if err != nil {
			return nil, err
		}
		for k, v := range extra {
			env[k] = v
		}
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+env[k])
	}
	return out, nil
}

// RunTask mirrors tasks._run_task for the scrape path (plus handler dispatch and
// incremental_check preflight).
func (m *Manager) RunTask(ctx context.Context, task Task) error {
	return m.runTask(ctx, pendingTask{Task: task})
}
func (m *Manager) runTask(ctx context.Context, entry pendingTask) error {
	task := entry.Task
	taskID := task.ID()
	taskType := task.String("task_type")
	startedAt := time.Now()
	start := map[string]any{"task_id": taskID, "task_type": taskType, "status": "running"}
	if !entry.queuedAt.IsZero() {
		start["queue_wait_ms"] = startedAt.Sub(entry.queuedAt).Milliseconds()
		start["batch_blocked"] = entry.batchBlocked
	}
	m.emitOperation("task_start", start)
	var copyRunState *copyRun
	if taskType == "copy" {
		ctx, copyRunState = m.startCopyRun(ctx, taskID)
		defer m.finishCopyRun(copyRunState)
	}
	defer func() {
		status := string(task.Status())
		fields := map[string]any{
			"task_id": taskID, "task_type": taskType, "status": status,
			"duration_ms": time.Since(startedAt).Milliseconds(),
		}
		if status == string(TaskFailed) {
			fields["error"] = "task_failed"
		}
		if copyRunState != nil {
			for k, v := range copyRunState.counts {
				fields[k] = v
			}
		}
		m.emitOperation("task_end", fields)
	}()
	if taskType != "" && taskType != "scrape" {
		if handler := m.getHandler(taskType); handler != nil {
			return handler(ctx, m, task)
		}
		if taskType == "copy" || taskType == "preview" || taskType == "scan" || taskType == "gap" || taskType == "artwork_repair" || taskType == "actor_backfill" {
			return m.failTask(ctx, task, fmt.Sprintf("任务类型未注册处理器: %s", taskType), true)
		}
	}

	if task.Bool("incremental_check") && m.cfg.Classifier != nil {
		decision, err := m.cfg.Classifier(task)
		if err != nil {
			return m.failTask(ctx, task, err.Error(), true)
		}
		if DecisionState(decision) != "new" {
			m.mu.Lock()
			if m.deleted[taskID] {
				delete(m.deleted, taskID)
				m.mu.Unlock()
				return nil
			}
			status := TaskSucceeded
			if m.cancelled[taskID] {
				status = TaskCancelled
			}
			task["status"] = status
			task["finished_at"] = m.nowISO()
			task["error"] = nil
			logs := task.Strings("log_tail")
			logs = append(logs, "执行前重新检查，未启动刮削："+DecisionReason(decision))
			task["log_tail"] = logs
			task["incremental_outcome"] = DecisionState(decision)
			task["incremental_reason"] = DecisionReason(decision)
			pErr := m.persistTask(ctx, task)
			delete(m.cancelled, taskID)
			m.mu.Unlock()
			return pErr
		}
	}

	m.mu.Lock()
	stopped := m.deleted[taskID] || m.cancelled[taskID]
	m.mu.Unlock()
	if stopped {
		return m.resolveUnstartedTask(ctx, task)
	}

	task["status"] = TaskRunning
	task["started_at"] = m.nowISO()
	applied, err := m.persistIfActiveOrNew(ctx, task, TaskQueued, TaskRunning)
	if err != nil {
		return err
	}
	if !applied {
		return m.resolveUnstartedTask(ctx, task)
	}

	// 364: the scrape primary's internal preview step starts here, in parallel
	// with the Python worker (metadata crawl + image download). The task row is
	// already persisted as running so the step's task-gone watcher can see a
	// cancellation/deletion while the worker runs.
	started := false
	if m.cfg.OnStart != nil {
		m.cfg.OnStart(task)
		started = true
	}
	stopStarted := func() {
		if !started {
			return
		}
		started = false
		if m.cfg.OnStop != nil {
			m.cfg.OnStop(task)
		}
	}
	// Startup failures below (command/env/pipe/start) return before the join
	// point, so the deferred release guarantees no preview ffmpeg is left behind.
	defer stopStarted()

	command, args, err := m.defaultCommand(task)
	if err != nil {
		return m.failTask(ctx, task, "启动失败: "+err.Error(), false)
	}
	env, err := m.buildEnv(task)
	if err != nil {
		return m.failTask(ctx, task, "启动失败: "+err.Error(), false)
	}
	cmd := exec.Command(command, args...)
	cmd.Dir = AbsPath(m.cfg.VendorDir)
	cmd.Env = env
	reader, writer, err := os.Pipe()
	if err != nil {
		return m.failTask(ctx, task, "启动失败: "+err.Error(), false)
	}
	cmd.Stdout = writer
	cmd.Stderr = writer

	m.mu.Lock()
	if m.cancelled[taskID] || m.deleted[taskID] {
		m.mu.Unlock()
		_ = reader.Close()
		_ = writer.Close()
		return m.resolveUnstartedTask(ctx, task)
	}
	if err := cmd.Start(); err != nil {
		m.mu.Unlock()
		_ = reader.Close()
		_ = writer.Close()
		return m.failTask(ctx, task, "启动失败: "+err.Error(), false)
	}
	m.processes[taskID] = cmd.Process
	m.mu.Unlock()
	_ = writer.Close()

	lastPersist := m.now()
	readErr := m.consumeOutput(ctx, task, reader, &lastPersist)
	_ = reader.Close()
	waitErr := cmd.Wait()
	_ = waitErr
	code := 0
	if cmd.ProcessState != nil {
		code = cmd.ProcessState.ExitCode()
	}
	task["return_code"] = code

	m.mu.Lock()
	cancelled := m.cancelled[taskID] || task.Status() == TaskCancelled
	m.mu.Unlock()

	runErr := readErr
	if runErr == nil {
		if cancelled {
			task["status"] = TaskCancelled
			task["error"] = nil
			m.mu.Lock()
			m.logAppendLocked(taskID, "任务已停止")
			m.mu.Unlock()
		} else if code == 0 {
			task["status"] = TaskSucceeded
			m.mu.Lock()
			m.logAppendLocked(taskID, "JavSP 执行完成")
			m.mu.Unlock()
		} else {
			task["status"] = TaskFailed
			logs := m.logsSnapshot(taskID)
			noResult := false
			for _, line := range logs {
				if strings.Contains(line, "个抓取器均未获取到影片信息") {
					noResult = true
					break
				}
			}
			reason := ProcessFailureReason(logs)
			var message string
			switch {
			case noResult:
				message = "抓取器均未获取到影片信息"
			case reason != "":
				message = reason
			default:
				message = fmt.Sprintf("JavSP 执行失败（退出码: %d）", code)
			}
			task["error"] = message
			m.mu.Lock()
			m.logAppendLocked(taskID, message)
			m.mu.Unlock()
		}
	} else {
		if process := m.getProcess(taskID); process != nil {
			_ = terminateProcess(process)
			go func(p *os.Process) {
				timer := time.NewTimer(5 * time.Second)
				defer timer.Stop()
				<-timer.C
				_ = p.Kill()
			}(process)
		}
		task["status"] = TaskFailed
		task["error"] = runErr.Error()
		m.mu.Lock()
		m.logAppendLocked(taskID, "启动失败: "+runErr.Error())
		m.mu.Unlock()
	}

	m.mu.Lock()
	logs := append([]string(nil), m.logs[taskID]...)
	delete(m.processes, taskID)
	delete(m.cancelled, taskID)
	m.mu.Unlock()

	task["finished_at"] = m.nowISO()
	cleaned := CleanLogLines(logs)
	task["log_tail"] = TailLogs(cleaned, MaxLogLines)
	delete(task, "live_artwork")
	task["progress"] = TaskProgress(task, task.Strings("log_tail"))

	// M-1: persist the completed scrape result (status kept running so Cancel
	// still works while the post-scrape preview runs) with an explicit marker.
	// A crash during OnFinish's preview therefore leaves a recoverable
	// "scrape done, preview pending" row instead of a plain running scrape that
	// startup recovery would rerun from the first crawler.
	checkpointed := false
	if task.Status() == TaskSucceeded && m.cfg.OnFinish != nil && !cancelled {
		task["status"] = TaskRunning
		task["scrape_result_ready"] = true
		if appliedCheckpoint, err := m.persistIfActive(ctx, task, TaskQueued, TaskRunning); err == nil && appliedCheckpoint {
			checkpointed = true
		} else if err == nil && !appliedCheckpoint {
			cancelled = true
		}
		task["status"] = TaskSucceeded
	}

	if m.cfg.OnFinish != nil && !cancelled {
		m.cfg.OnFinish(task)
	}
	// 364: release an internal parallel preview step OnFinish did not join (a
	// failed or cancelled scrape) before the terminal state is persisted, so the
	// stop is recorded and no ffmpeg outlives the task.
	stopStarted()

	// H-2: re-confirm cancellation/deletion after OnFinish and persist under
	// the manager lock so a Cancel that returned true can never be overwritten
	// by the succeeded state. Persisting inside the lock keeps Cancel's
	// read-status/persist and this final write serialized: if Cancel wins it
	// sees the running row and we see its cancelled marker; if this write wins
	// Cancel observes the terminal row and returns false.
	m.cond.L.Lock()
	cancelledNow := cancelled || task.Status() == TaskCancelled || m.cancelled[taskID]
	delete(m.cancelled, taskID)
	deleted := false
	if record, recErr := m.cfg.Store.Record(ctx, taskID, false); recErr == nil {
		if record == nil {
			deleted = true
		} else if record.Status() == TaskCancelled {
			cancelledNow = true
		}
	}
	if deleted {
		m.cond.L.Unlock()
		m.mu.Lock()
		delete(m.logs, taskID)
		m.mu.Unlock()
		return nil
	}
	delete(task, "scrape_result_ready")
	if cancelledNow {
		task["status"] = TaskCancelled
		task["error"] = nil
		task["finished_at"] = m.nowISO()
		logLines := task.Strings("log_tail")
		if len(logLines) == 0 || logLines[len(logLines)-1] != "任务已停止" {
			logLines = append(logLines, "任务已停止")
			task["log_tail"] = TailLogs(CleanLogLines(logLines), MaxLogLines)
		}
	}
	_ = checkpointed
	persistErr := m.persistTask(ctx, task)
	m.cond.L.Unlock()
	m.mu.Lock()
	delete(m.logs, taskID)
	m.mu.Unlock()
	if persistErr != nil {
		return persistErr
	}
	return nil
}

func (m *Manager) getHandler(taskType string) TaskHandler {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.handlers[taskType]
}

// failTask sets a failed status, appends a log line and persists.
func (m *Manager) failTask(ctx context.Context, task Task, message string, appendLog bool) error {
	task["status"] = TaskFailed
	task["error"] = message
	task["finished_at"] = m.nowISO()
	if appendLog {
		logs := append([]string(nil), task.Strings("log_tail")...)
		logs = append(logs, message)
		task["log_tail"] = TailLogs(CleanLogLines(logs), MaxLogLines)
	}
	if _, err := m.persistIfActiveOrNew(ctx, task, TaskQueued, TaskRunning); err != nil {
		return err
	}
	return nil
}

func (m *Manager) consumeOutput(ctx context.Context, task Task, reader io.Reader, lastPersist *time.Time) error {
	taskID := task.ID()
	buf := bufio.NewReaderSize(reader, 64*1024)
	for {
		raw, readErr := buf.ReadBytes('\n')
		if len(raw) > 0 {
			line := FoldLine(raw)
			if line != "" {
				m.mu.Lock()
				m.logAppendLocked(taskID, line)
				m.mu.Unlock()
				changed := false
				if event, ok := ParseProgressMarker(line); ok {
					changed = applyTaskEvent(task, event)
					if m.cfg.OnEvent != nil {
						m.cfg.OnEvent(task, event)
					}
					m.recordProgressOperation(task, event)
				}
				now := m.now()
				if changed || now.Sub(*lastPersist) >= m.cfg.PersistInterval {
					m.mu.Lock()
					logs := append([]string(nil), m.logs[taskID]...)
					m.mu.Unlock()
					task["log_tail"] = append([]string(nil), logs...)
					task["progress"] = TaskProgress(task, logs)
					applied, err := m.persistIfActive(ctx, task, TaskQueued, TaskRunning)
					if err != nil {
						return err
					}
					if !applied {
						// Cancelled/deleted while running: stop writing progress so a
						// cancelled row is never overwritten back to running.
						return nil
					}
					*lastPersist = now
				}
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return nil
			}
			return readErr
		}
	}
}

func (m *Manager) emitOperation(kind string, fields map[string]any) {
	if m == nil || m.cfg.OnOperation == nil {
		return
	}
	m.cfg.OnOperation(kind, fields)
}

// recordProgressOperation forwards the sidecar's structured image/release
// events to the bounded operation log (sanitised downstream; never paths).
func (m *Manager) recordProgressOperation(task Task, event contracts.IPCEvent) {
	if m == nil || m.cfg.OnOperation == nil {
		return
	}
	raw := event.Raw
	if raw == nil {
		raw = map[string]any{}
	}
	taskID := task.ID()
	status := eventString(event, "status")
	switch event.Stage {
	case "images":
		m.cfg.OnOperation("image_download", map[string]any{
			"task_id": taskID, "kind": eventString(event, "kind"), "status": status,
			"total": raw["total"], "done": raw["done"], "current": raw["current"],
		})
	case "image_processing":
		m.cfg.OnOperation("image_processing", map[string]any{
			"task_id": taskID, "kind": eventString(event, "kind"), "status": status,
			"count": raw["count"], "failed": raw["failed"], "duration_ms": raw["duration_ms"],
		})
	case "resource_release":
		fields := map[string]any{"task_id": taskID}
		for _, key := range []string{
			"operation", "supported", "attempted", "released", "skipped", "failed",
			"deduped", "bytes", "duration_ms", "reason", "kinds", "cgroup_before",
			"cgroup_after", "cgroup_delta", "failures",
		} {
			if value, ok := raw[key]; ok {
				fields[key] = value
			}
		}
		m.cfg.OnOperation("file_release", fields)
	}
}

// applyTaskEvent mirrors _capture_task_artwork_event for the fields the task
// summary/storage cares about. Returns true when the event changed task state.
func applyTaskEvent(task Task, event contracts.IPCEvent) bool {
	stage := event.Stage
	payload := event.Raw
	if payload == nil {
		payload = map[string]any{}
	}
	status := eventString(event, "status")
	switch stage {
	case "image_retry":
		if status == "running" {
			task["fanart_attempt"] = map[string]any{"total": payload["total"], "done": 0}
			return true
		}
	case "images":
		kind := eventString(event, "kind")
		if kind == "fanart" {
			attempt, _ := task["fanart_attempt"].(map[string]any)
			if attempt == nil {
				attempt = map[string]any{}
				task["fanart_attempt"] = attempt
			}
			attempt["total"] = payload["total"]
			attempt["done"] = payload["done"]
			recordFanartResult(attempt, payload)
			if status != "completed" || eventString(event, "path") == "" {
				return status == "completed" || status == "duplicate" || status == "failed"
			}
		}
		if status == "completed" && eventString(event, "path") != "" && (kind == "cover" || kind == "fanart") {
			artwork, _ := task["live_artwork"].(map[string]any)
			if artwork == nil {
				artwork = map[string]any{}
				task["live_artwork"] = artwork
			}
			if kind == "cover" {
				artwork["cover"] = []any{eventString(event, "path")}
			} else {
				existing := ToStrings(artwork["fanart"])
				existing = append(existing, eventString(event, "path"))
				artwork["fanart"] = interfaceSlice(existing)
			}
			return true
		}
	case "images_rollback":
		if attempt, ok := task["fanart_attempt"].(map[string]any); ok {
			attempt["done"] = 0
			rollbackFanartResults(attempt)
		}
		delete(task, "live_artwork")
		return true
	case "movie":
		if status == "failed" && task.Has("live_artwork") {
			if attempt, ok := task["fanart_attempt"].(map[string]any); ok {
				attempt["done"] = 0
				rollbackFanartResults(attempt)
			}
			delete(task, "live_artwork")
			return true
		}
		if status == "running" || status == "completed" || status == "failed" {
			if task.Has("live_artwork") {
				delete(task, "live_artwork")
				return true
			}
		}
	case "image_sources":
		previous, _ := task["image_sources"].(map[string]any)
		next := map[string]any{
			"cover_urls":   interfaceSlice(filterNonEmpty(StringSliceValue(payload["cover_urls"]))),
			"preview_pics": interfaceSlice(filterNonEmpty(StringSliceValue(payload["preview_pics"]))),
		}
		if groups := imageSourceGroups(payload["preview_pic_groups"]); len(groups) > 0 {
			next["preview_pic_groups"] = groups
		}
		if source, ok := payload["fanart_source"].(map[string]any); ok {
			next["fanart_source"] = DeepCopyValue(source)
		} else if previous != nil {
			if source, ok := previous["fanart_source"].(map[string]any); ok {
				next["fanart_source"] = DeepCopyValue(source)
			}
		}
		task["image_sources"] = next
		return true
	case "output":
		output := map[string]any{}
		for _, key := range []string{"save_dir", "fanart_file", "poster_file"} {
			output[key] = eventString(event, key)
		}
		task["image_output"] = output
		if ToBool(payload["live_images"]) {
			task["live_artwork"] = map[string]any{"cover": []any{}, "fanart": []any{}}
		}
		return true
	case "file_organizer":
		task["file_organizer"] = map[string]any{
			"original_files":     interfaceSlice(filterNonEmpty(StringSliceValue(payload["original_files"]))),
			"organized_files":    interfaceSlice(filterNonEmpty(StringSliceValue(payload["organized_files"]))),
			"generated_files":    interfaceSlice(filterNonEmpty(StringSliceValue(payload["generated_files"]))),
			"preexisting_output": ToBool(payload["preexisting_output"]),
			"replaced_existing":  ToBool(payload["replaced_existing"]),
		}
		return true
	}
	return false
}

func interfaceSlice(values []string) []any {
	out := make([]any, len(values))
	for i, v := range values {
		out[i] = v
	}
	return out
}

func filterNonEmpty(values []string) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

func imageSourceGroups(value any) []any {
	list, ok := value.([]any)
	if !ok {
		return nil
	}
	out := make([]any, 0)
	for _, entry := range list {
		group, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		urls := filterNonEmpty(StringSliceValue(group["urls"]))
		if len(urls) == 0 {
			continue
		}
		out = append(out, map[string]any{"source": rawString(group, "source"), "urls": interfaceSlice(urls)})
	}
	return out
}

func recordFanartResult(images map[string]any, event map[string]any) {
	status := rawString(event, "status")
	current := rawString(event, "current")
	if current == "" || (status != "downloading" && status != "completed" && status != "duplicate" && status != "failed") {
		return
	}
	results, _ := images["fanart_results"].(map[string]any)
	if results == nil {
		results = map[string]any{}
		images["fanart_results"] = results
	}
	result := map[string]any{"status": status}
	if status == "failed" {
		errText := rawString(event, "error")
		if errText == "" {
			errText = "图片下载失败"
		}
		result["error"] = errText
	}
	results[current] = result
}

func rollbackFanartResults(attempt map[string]any) {
	results, _ := attempt["fanart_results"].(map[string]any)
	for _, value := range results {
		if result, ok := value.(map[string]any); ok && rawString(result, "status") == "completed" {
			result["status"] = "rolled_back"
		}
	}
}

// RecoverInterruptedTasks mirrors tasks.recover_interrupted_tasks. Recovery is
// idempotent per process and per tasks.db path via recoveredOnce.
func (m *Manager) RecoverInterruptedTasks(ctx context.Context) (int, error) {
	m.cond.L.Lock()
	tasks, err := m.cfg.Store.Recoverable(ctx)
	if err != nil {
		m.cond.L.Unlock()
		return 0, err
	}
	changed := 0
	toResume := make([]Task, 0)
	storeKey := m.cfg.Store.StoreKey()
	recoverable := make(map[string]bool, len(tasks))
	for _, task := range tasks {
		recoverable[task.ID()] = true
	}
	// A paired preview child recovered without its primary (the primary already
	// finished successfully or failed before the restart) may still run once;
	// queued/running primaries are requeued together and keep their gate.
	for _, task := range tasks {
		if primary := task.String("parallel_preview_of"); primary != "" && !recoverable[primary] {
			m.primaryStarted[primary] = true
		}
	}
	for _, task := range tasks {
		taskID := task.ID()
		status := task.Status()
		imageRetry := task.Bool("image_retry_running")
		googleRunning := task.Bool("google_cover_search_running")
		if status != TaskQueued && status != TaskRunning && !imageRetry && !googleRunning {
			continue
		}
		// m.cond.L is &m.mu; the whole recovery pass holds it.
		localStart := changed
		logs := append([]string(nil), m.logs[taskID]...)
		if len(logs) == 0 {
			logs = append([]string(nil), task.Strings("log_tail")...)
		}
		if imageRetry {
			task["image_retry_running"] = false
			logs = append(logs, "服务重启，图片下载已中止，可重新下载")
			changed++
		}
		if status == TaskQueued || status == TaskRunning {
			wasRunning := status == TaskRunning
			recoveryKey := storeKey + "\x00" + taskID
			if taskID != "" {
				if _, seen := recoveredOnce.Load(recoveryKey); seen {
					// Still persist this task's earlier flag changes if any.
					if changed > localStart {
						task["log_tail"] = TailLogs(CleanLogLines(logs), MaxLogLines)
					}
					continue
				}
			}
			recoveryCount := 0
			if value, ok := task.Int("recovery_count"); ok && value > 0 {
				recoveryCount = value
			}
			if status == TaskRunning && task.Bool("scrape_result_ready") {
				// M-1: the scrape itself already completed and was checkpointed;
				// only the post-scrape preview was interrupted. Finalize the
				// scrape result without requeuing the scraper/crawlers; the
				// preview state file (started before/while OnFinish ran) is
				// resumed by StartPreviewRecovery without a duplicate scrape.
				task["status"] = TaskSucceeded
				task["error"] = nil
				delete(task, "scrape_result_ready")
				// The app startup hook resumes the preview for this task even if
				// the crash happened before its preview state file was written.
				task["preview_recovery_pending"] = true
				if strings.TrimSpace(task.String("finished_at")) == "" {
					task["finished_at"] = m.nowISO()
				}
				task["recovery_count"] = recoveryCount + 1
				task["recovered_at"] = m.nowISO()
				if taskID != "" {
					recoveredOnce.Store(recoveryKey, struct{}{})
				}
				logs = append(logs, "服务重启，刮削结果已保留，仅恢复预览图")
				if googleRunning {
					task["google_cover_search_running"] = false
					task["google_cover_search_status"] = "failed"
					task["google_cover_search_error"] = "服务重启后搜索已中止，请重试"
					logs = append(logs, "爬虫封面搜索已因服务重启中止，请重试")
				}
				task["log_tail"] = TailLogs(CleanLogLines(logs), MaxLogLines)
				m.logs[taskID] = append([]string(nil), logs...)
				changed++
				continue
			}
			task["status"] = TaskQueued
			task["started_at"] = nil
			task["finished_at"] = nil
			task["return_code"] = nil
			task["error"] = nil
			task["recovery_count"] = recoveryCount + 1
			task["recovered_at"] = m.nowISO()
			if taskID != "" {
				recoveredOnce.Store(recoveryKey, struct{}{})
			}
			if wasRunning {
				logs = append(logs, "服务重启，正在重新排队并恢复刮削任务")
			} else {
				logs = append(logs, "服务重启，已恢复排队中的刮削任务")
			}
			toResume = append(toResume, task)
			changed++
		}
		if googleRunning {
			task["google_cover_search_running"] = false
			task["google_cover_search_status"] = "failed"
			task["google_cover_search_error"] = "服务重启后搜索已中止，请重试"
			logs = append(logs, "爬虫封面搜索已因服务重启中止，请重试")
			changed++
		}
		task["log_tail"] = TailLogs(CleanLogLines(logs), MaxLogLines)
		m.logs[taskID] = append([]string(nil), logs...)
	}
	if changed > 0 {
		if err := m.cfg.Store.UpsertMany(ctx, tasks); err != nil {
			m.cond.L.Unlock()
			return changed, err
		}
		m.cond.Broadcast()
	}
	m.cond.L.Unlock()
	for _, task := range toResume {
		m.Enqueue(task)
	}
	return changed, nil
}

// MarshalJSONEnv is a small helper used by tests/integration to encode task env.
func MarshalJSONEnv(value any, sorted bool) string {
	if sorted {
		if m, ok := value.(map[string]any); ok {
			keys := make([]string, 0, len(m))
			for k := range m {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			ordered := make([]any, 0, len(keys)*2)
			for _, k := range keys {
				ordered = append(ordered, k, m[k])
			}
			b, _ := json.Marshal(ordered)
			return string(b)
		}
	}
	b, _ := json.Marshal(value)
	return string(b)
}

// unused guard for strconv import in some build paths.
var _ = strconv.Itoa
