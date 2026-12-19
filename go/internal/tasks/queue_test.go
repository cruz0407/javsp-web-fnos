package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"javsp-go/internal/contracts"
)

type memStore struct {
	mu      sync.Mutex
	tasks   map[string]Task
	key     string
	upserts []Task
}

func newMemStore(key string) *memStore {
	return &memStore{tasks: map[string]Task{}, key: key}
}

func (m *memStore) Upsert(ctx context.Context, task Task) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	clone := task.Clone()
	m.tasks[clone.ID()] = clone
	m.upserts = append(m.upserts, clone)
	return nil
}

func (m *memStore) UpsertMany(ctx context.Context, tasks []Task) error {
	for _, task := range tasks {
		if err := m.Upsert(ctx, task); err != nil {
			return err
		}
	}
	return nil
}

func (m *memStore) Record(ctx context.Context, id string, logs bool) (Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	task, ok := m.tasks[id]
	if !ok {
		return nil, nil
	}
	return task.Clone(), nil
}

func (m *memStore) Load(ctx context.Context, ids []string, logs bool) ([]Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Task{}
	for _, id := range ids {
		if task, ok := m.tasks[id]; ok {
			out = append(out, task.Clone())
		}
	}
	return out, nil
}

func (m *memStore) Recoverable(ctx context.Context) ([]Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Task{}
	for _, task := range m.tasks {
		status := task.Status()
		if status == TaskQueued || status == TaskRunning ||
			task.Bool("image_retry_running") || task.Bool("google_cover_search_running") {
			out = append(out, task.Clone())
		}
	}
	return out, nil
}

func (m *memStore) Delete(ctx context.Context, id string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.tasks[id]
	delete(m.tasks, id)
	return ok, nil
}

func (m *memStore) StoreKey() string { return m.key }

func (m *memStore) snapshot(id string) Task {
	m.mu.Lock()
	defer m.mu.Unlock()
	if task, ok := m.tasks[id]; ok {
		return task.Clone()
	}
	return nil
}

func (m *memStore) upsertSnapshot() []Task {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Task, len(m.upserts))
	for i, task := range m.upserts {
		out[i] = task.Clone()
	}
	return out
}

// TestHelperProcess is the subprocess sidecar double.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") != "1" {
		return
	}
	mode := os.Getenv("HELPER_MODE")
	switch mode {
	case "ipc":
		fmt.Println("plain stdout line")
		fmt.Println(`JAVSP_PROGRESS {"stage":"metadata","title":"标题","dvdid":"ABC-123"}`)
		fmt.Fprintln(os.Stderr, "stderr merged line")
	case "timed":
		fmt.Println("line1")
		time.Sleep(650 * time.Millisecond)
		fmt.Println("line2")
		time.Sleep(650 * time.Millisecond)
		fmt.Println("line3")
	case "slow_cancel":
		fmt.Println("started")
		time.Sleep(30 * time.Second)
	case "movie_fail":
		fmt.Println(`JAVSP_PROGRESS {"stage":"movie","status":"failed","error":"具体失败"}`)
		os.Exit(2)
	case "no_result":
		fmt.Println("所有站点均失败，0 个抓取器均未获取到影片信息")
		os.Exit(3)
	case "exit7":
		fmt.Println("some error")
		os.Exit(7)
	case "cr_fold":
		fmt.Print("old\rnewest\r\n")
		fmt.Print("second\r\n")
	}
	os.Exit(0)
}

func helperManager(t *testing.T, store Store, mode string) *Manager {
	t.Helper()
	vendor := t.TempDir()
	cfg := ManagerConfig{
		Store:     store,
		DataDir:   t.TempDir(),
		VendorDir: vendor,
		Workers:   2,
		CommandBuilder: func(task Task) (string, []string, error) {
			return os.Args[0], []string{"-test.run=^TestHelperProcess$"}, nil
		},
		EnvBuilder: func(task Task) (map[string]string, error) {
			return map[string]string{
				"GO_WANT_HELPER_PROCESS": "1",
				"HELPER_MODE":            rawString(task, "helper_mode"),
			}, nil
		},
	}
	if mode != "" {
		cfg.EnvBuilder = func(task Task) (map[string]string, error) {
			return map[string]string{"GO_WANT_HELPER_PROCESS": "1", "HELPER_MODE": mode}, nil
		}
	}
	m, err := NewManager(cfg)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	return m
}

func TestParseWorkersClamp(t *testing.T) {
	cases := map[string]int{"": 4, "1": 1, "0": 1, "-3": 1, "8": 8, "32": 32, "99": 32, "abc": 4}
	for raw, want := range cases {
		if got := ParseWorkers(raw); got != want {
			t.Errorf("ParseWorkers(%q)=%d want %d", raw, got, want)
		}
	}
	t.Setenv(EnvTaskWorkers, "12")
	if got := WorkersFromEnv(); got != 12 {
		t.Fatalf("WorkersFromEnv=%d want 12", got)
	}
	t.Setenv(EnvTaskWorkers, "999")
	if got := WorkersFromEnv(); got != 32 {
		t.Fatalf("WorkersFromEnv clamp=%d want 32", got)
	}
}

func TestPendingDispatchRespectsBatchAndFixedWorkers(t *testing.T) {
	store := newMemStore("queue-key")
	m, err := NewManager(ManagerConfig{Store: store, DataDir: t.TempDir(), VendorDir: t.TempDir(), Workers: 4, DisableWorkerStart: true})
	if err != nil {
		t.Fatal(err)
	}
	record := func(id, batch string, concurrency int) Task {
		return Task{"id": id, "status": TaskQueued, "batch_id": batch, "task_concurrency": concurrency}
	}
	m.Enqueue(record("a", "batch1", 1))
	m.Enqueue(record("b", "batch1", 1))
	m.Enqueue(record("c", "batch2", 1))
	if m.StartedWorkers() != 0 {
		t.Fatalf("DisableWorkerStart should not start workers")
	}
	first, batch1, ok := m.TakePending()
	if !ok || first.ID() != "a" || batch1 != "batch1" {
		t.Fatalf("first = %v %v %v", first, batch1, ok)
	}
	second, batch2, ok := m.TakePending()
	if !ok || second.ID() != "c" || batch2 != "batch2" {
		t.Fatalf("second = %v %v %v", second, batch2, ok)
	}
	if _, _, ok := m.TakePending(); ok {
		t.Fatalf("batch1 should be limited to concurrency 1")
	}
	m.mu.Lock()
	m.workerBatches["batch1"] = 0
	m.mu.Unlock()
	third, _, ok := m.TakePending()
	if !ok || third.ID() != "b" {
		t.Fatalf("third = %v %v", third, ok)
	}
}

func TestLazyWorkersStartOnFirstEnqueue(t *testing.T) {
	store := newMemStore("lazy")
	m := helperManager(t, store, "ipc")
	if m.StartedWorkers() != 0 {
		t.Fatalf("workers started before enqueue")
	}
	task := Task{"id": "t1", "status": TaskQueued, "config_path": "cfg.yml", "helper_mode": "ipc"}
	m.Enqueue(task)
	if m.StartedWorkers() != 2 {
		t.Fatalf("StartedWorkers=%d want 2", m.StartedWorkers())
	}
	m.Wait()
	m.Close()
	got := store.snapshot("t1")
	if got.Status() != TaskSucceeded {
		t.Fatalf("status=%s error=%v", got.Status(), got["error"])
	}
}

func TestSubprocessIPCStderrMergeAndProgress(t *testing.T) {
	store := newMemStore("ipc")
	events := make(chan contracts.IPCEvent, 4)
	m := helperManager(t, store, "ipc")
	m.cfg.OnEvent = func(task Task, event contracts.IPCEvent) { events <- event }
	task := Task{"id": "ipc1", "status": TaskQueued, "config_path": "cfg.yml"}
	m.Enqueue(task)
	m.Wait()
	m.Close()
	select {
	case ev := <-events:
		if ev.Stage != "metadata" {
			t.Fatalf("stage=%q", ev.Stage)
		}
		if fmt.Sprint(ev.Raw["title"]) != "标题" {
			t.Fatalf("payload title=%v", ev.Raw["title"])
		}
	case <-time.After(time.Second):
		t.Fatal("no IPC event delivered")
	}
	got := store.snapshot("ipc1")
	if got.Status() != TaskSucceeded {
		t.Fatalf("status=%s error=%v", got.Status(), got["error"])
	}
	// ParseIPCLine requires the frozen prefix; title must be in progress metadata.
	progress := MapValue(got["progress"])
	metadata := MapValue(progress["metadata"])
	if rawString(metadata, "title") != "标题" || rawString(metadata, "dvdid") != "ABC-123" {
		t.Fatalf("metadata=%v", metadata)
	}
	logs := ToStrings(got["log_tail"])
	joined := strings.Join(logs, "\n")
	for _, want := range []string{"plain stdout line", "stderr merged line", "JAVSP_PROGRESS"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in log_tail: %v", want, logs)
		}
	}
	if code, _ := got.Int("return_code"); code != 0 {
		t.Fatalf("return_code=%v", got["return_code"])
	}
}

func TestCleanLogLinesAndDisplayRing(t *testing.T) {
	raw := []string{
		"正在抓取: 10%|##   | 1/10 [00:01<00:09]",
		"javsp.web.javdb: 50%|#####| 5/10: 1/2",
		"Downloading extrafanart 1 from url: http://example.test/1.jpg",
		"cover.jpg: 12.5KiB",
		"下载进度: 10% (1/10)",
		"下载进度: 50% (5/10)",
		"重复行",
		"重复行",
		"alpha\rbeta",
		"  ",
		"普通日志",
	}
	cleaned := CleanLogLines(raw)
	want := []string{"下载进度: 50% (5/10)", "重复行", "alpha", "beta", "普通日志"}
	if len(cleaned) != len(want) {
		t.Fatalf("cleaned=%v want %v", cleaned, want)
	}
	for i := range want {
		if cleaned[i] != want[i] {
			t.Errorf("cleaned[%d]=%q want %q", i, cleaned[i], want[i])
		}
	}
	logs := []string{}
	for i := 0; i < MaxLogLines+25; i++ {
		logs = AppendLogLine(logs, fmt.Sprintf("line-%d", i))
	}
	if len(logs) != MaxLogLines || logs[0] != "line-25" {
		t.Fatalf("ring len=%d first=%q", len(logs), logs[0])
	}
	display := DisplayLogLines(logs)
	if len(display) != MaxDisplayLogs || display[len(display)-1] != fmt.Sprintf("line-%d", MaxLogLines+24) {
		t.Fatalf("display len=%d", len(display))
	}
}

func TestSubprocessFailureReasonParity(t *testing.T) {
	cases := []struct {
		mode string
		want string
	}{
		{"movie_fail", "具体失败"},
		{"no_result", "抓取器均未获取到影片信息"},
		{"exit7", "JavSP 执行失败（退出码: 7）"},
	}
	for _, tc := range cases {
		store := newMemStore("fail-" + tc.mode)
		m := helperManager(t, store, tc.mode)
		m.Enqueue(Task{"id": "f-" + tc.mode, "status": TaskQueued, "config_path": "cfg.yml"})
		m.Wait()
		m.Close()
		got := store.snapshot("f-" + tc.mode)
		if got.Status() != TaskFailed {
			t.Errorf("%s status=%s want failed", tc.mode, got.Status())
		}
		if got.String("error") != tc.want {
			t.Errorf("%s error=%q want %q", tc.mode, got.String("error"), tc.want)
		}
	}
}

func TestCRFoldRuntimeLines(t *testing.T) {
	store := newMemStore("cr")
	m := helperManager(t, store, "cr_fold")
	m.Enqueue(Task{"id": "cr1", "status": TaskQueued, "config_path": "cfg.yml"})
	m.Wait()
	m.Close()
	got := store.snapshot("cr1")
	logs := ToStrings(got["log_tail"])
	if len(logs) != 3 || logs[0] != "newest" || logs[1] != "second" || logs[2] != "JavSP 执行完成" {
		t.Fatalf("logs=%v", logs)
	}
}

func TestPersistThrottleHalfSecond(t *testing.T) {
	store := newMemStore("throttle")
	m := helperManager(t, store, "timed")
	m.Enqueue(Task{"id": "th1", "status": TaskQueued, "config_path": "cfg.yml"})
	m.Wait()
	m.Close()
	snapshots := store.upsertSnapshot()
	foundIntermediate := false
	runningCount := 0
	for _, snap := range snapshots {
		if snap.ID() != "th1" {
			continue
		}
		if snap.Status() == TaskRunning {
			runningCount++
			logs := snap.Strings("log_tail")
			if len(logs) > 0 && !containsString(logs, "line3") {
				foundIntermediate = true
			}
		}
	}
	if !foundIntermediate {
		t.Fatalf("expected intermediate throttled persist while running, snapshots=%d", len(snapshots))
	}
	if runningCount > 4 {
		t.Fatalf("too many running persists (%d), throttle missing", runningCount)
	}
	final := store.snapshot("th1")
	if final.Status() != TaskSucceeded {
		t.Fatalf("final status=%s", final.Status())
	}
	logs := final.Strings("log_tail")
	if len(logs) != 4 || logs[0] != "line1" || logs[2] != "line3" || logs[3] != "JavSP 执行完成" {
		t.Fatalf("final logs=%v", logs)
	}
}

func containsString(values []string, needle string) bool {
	for _, v := range values {
		if v == needle {
			return true
		}
	}
	return false
}

func TestCancelSendsTerminateAndMarksCancelled(t *testing.T) {
	store := newMemStore("cancel")
	m := helperManager(t, store, "slow_cancel")
	m.cfg.CancelGrace = 500 * time.Millisecond
	m.Enqueue(Task{"id": "c1", "status": TaskQueued, "config_path": "cfg.yml"})
	deadline := time.Now().Add(5 * time.Second)
	started := false
	for time.Now().Before(deadline) {
		if containsString(m.Logs("c1"), "started") {
			started = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !started {
		t.Fatal("helper never started")
	}
	ok, err := m.Cancel(context.Background(), "c1")
	if err != nil || !ok {
		t.Fatalf("Cancel = %v, %v", ok, err)
	}
	immediate := store.snapshot("c1")
	if immediate.Status() != TaskCancelled {
		t.Fatalf("status after cancel=%s", immediate.Status())
	}
	done := make(chan struct{})
	go func() {
		m.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("cancel did not stop helper")
	}
	m.Close()
	final := store.snapshot("c1")
	if final.Status() != TaskCancelled {
		t.Fatalf("final status=%s", final.Status())
	}
	if final["error"] != nil {
		t.Fatalf("cancelled error=%v", final["error"])
	}
	if !containsString(final.Strings("log_tail"), "任务已停止") {
		t.Fatalf("log missing stop line: %v", final.Strings("log_tail"))
	}
}

func TestRecoverInterruptedTasksIdempotentPerStore(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenTaskStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	records := []Task{
		{"id": "done", "status": TaskSucceeded, "created_at": "2026-09-23T12:00:00+00:00", "input_directory": "/x/done.mp4"},
		{"id": "interrupted", "status": TaskRunning, "created_at": "2026-09-23T12:01:00+00:00", "input_directory": "/x/interrupted.mp4", "recovery_count": 2, "log_tail": []any{"old"}},
		{"id": "queued", "status": TaskQueued, "created_at": "2026-09-23T12:02:00+00:00", "input_directory": "/x/queued.mp4"},
		{"id": "search", "status": TaskRunning, "created_at": "2026-09-23T12:03:00+00:00", "input_directory": "/x/search.mp4", "google_cover_search_running": true},
		{"id": "images", "status": TaskSucceeded, "created_at": "2026-09-23T12:04:00+00:00", "input_directory": "/x/images.mp4", "image_retry_running": true},
	}
	if err := store.UpsertMany(ctx, records); err != nil {
		t.Fatal(err)
	}
	var enqueued []string
	m, err := NewManager(ManagerConfig{
		Store: store, DataDir: dir, VendorDir: t.TempDir(), DisableWorkerStart: true,
		OnEnqueue: func(task Task) { enqueued = append(enqueued, task.ID()) },
	})
	if err != nil {
		t.Fatal(err)
	}
	changed, err := m.RecoverInterruptedTasks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// search has status running AND google_cover_search_running, so Python
	// increments changed once for each flag branch (5 total).
	if changed != 5 {
		t.Fatalf("changed=%d want 5", changed)
	}
	if len(enqueued) != 3 {
		t.Fatalf("enqueued=%v want interrupted,queued,search", enqueued)
	}
	recovered, _ := store.Record(ctx, "interrupted", true)
	if recovered.Status() != TaskQueued {
		t.Fatalf("status=%s", recovered.Status())
	}
	if rec, _ := recovered.Int("recovery_count"); rec != 3 {
		t.Fatalf("recovery_count=%d want 3", rec)
	}
	if recovered["started_at"] != nil || recovered["finished_at"] != nil || recovered["return_code"] != nil || recovered["error"] != nil {
		t.Fatalf("interrupted fields not reset: %v", recovered)
	}
	if recovered.String("recovered_at") == "" {
		t.Fatal("missing recovered_at")
	}
	joined := strings.Join(recovered.Strings("log_tail"), "\n")
	if !strings.Contains(joined, "服务重启，正在重新排队并恢复刮削任务") {
		t.Fatalf("logs=%s", joined)
	}
	done, _ := store.Record(ctx, "done", true)
	if done.Status() != TaskSucceeded {
		t.Fatalf("done changed: %s", done.Status())
	}
	search, _ := store.Record(ctx, "search", true)
	if search.Status() != TaskQueued || search.Bool("google_cover_search_running") || search.String("google_cover_search_status") != "failed" ||
		search.String("google_cover_search_error") != "服务重启后搜索已中止，请重试" {
		t.Fatalf("search flags wrong: %v", search)
	}
	images, _ := store.Record(ctx, "images", true)
	if images.Bool("image_retry_running") || !strings.Contains(strings.Join(images.Strings("log_tail"), "\n"), "服务重启，图片下载已中止，可重新下载") {
		t.Fatalf("image retry flags wrong: %v", images)
	}
	// Second recovery in same process/store must not re-enqueue.
	second, err := m.RecoverInterruptedTasks(ctx)
	if err != nil || second != 0 {
		t.Fatalf("second recovery=%d err=%v", second, err)
	}
	if len(enqueued) != 3 {
		t.Fatalf("second recovery re-enqueued: %v", enqueued)
	}
	// Same task ID in another data directory is a different task store.
	otherDir := t.TempDir()
	otherStore, err := OpenTaskStore(otherDir)
	if err != nil {
		t.Fatal(err)
	}
	defer otherStore.Close()
	if err := otherStore.Upsert(ctx, Task{"id": "interrupted", "status": TaskRunning, "created_at": "2026-09-23T12:01:00+00:00", "input_directory": "/y/interrupted.mp4"}); err != nil {
		t.Fatal(err)
	}
	otherManager, err := NewManager(ManagerConfig{Store: otherStore, DataDir: otherDir, VendorDir: t.TempDir(), DisableWorkerStart: true})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := otherManager.RecoverInterruptedTasks(ctx); err != nil || n != 1 {
		t.Fatalf("other store recovery=%d err=%v", n, err)
	}
}

func TestIncrementalCheckPreflightSkipsSpawn(t *testing.T) {
	store := newMemStore("precheck")
	m, err := NewManager(ManagerConfig{
		Store: store, DataDir: t.TempDir(), VendorDir: t.TempDir(),
		CommandBuilder: func(task Task) (string, []string, error) {
			return "", nil, errors.New("must not spawn")
		},
		Classifier: func(task Task) (Decision, error) {
			return Decision{"state": "review", "reason": "NFO 影片标识与视频文件名冲突", "label": Labels["review"]}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	task := Task{
		"id": "pre1", "status": TaskQueued, "config_path": "cfg.yml", "incremental_check": true,
		"input_directory": "/x/ABC-123.mp4", "log_tail": []any{"任务已排队: /x/ABC-123.mp4"},
	}
	if err := m.RunTask(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	got := store.snapshot("pre1")
	if got.Status() != TaskSucceeded {
		t.Fatalf("status=%s want succeeded", got.Status())
	}
	if got.String("incremental_outcome") != "review" || got.String("incremental_reason") != "NFO 影片标识与视频文件名冲突" {
		t.Fatalf("outcome=%v reason=%v", got["incremental_outcome"], got["incremental_reason"])
	}
	joined := strings.Join(got.Strings("log_tail"), "\n")
	if !strings.Contains(joined, "执行前重新检查，未启动刮削：NFO 影片标识与视频文件名冲突") {
		t.Fatalf("logs=%s", joined)
	}
	// Ensure no process was created.
	if _, err := json.Marshal(got); err != nil {
		t.Fatal(err)
	}
}

// TestTakePendingAllowsPairedPreviewChild is the 207 batch-cap check: a new
// film's paired preview child carries task_concurrency = preset+1 so it leaves
// the pending queue while its scrape task is running (the same batch), while a
// plain preview task with task_concurrency 1 stays blocked behind the scrape.
func TestTakePendingAllowsPairedPreviewChild(t *testing.T) {
	store := newMemStore("paired-preview")
	m, err := NewManager(ManagerConfig{Store: store, DataDir: t.TempDir(), VendorDir: t.TempDir(), Workers: 4, DisableWorkerStart: true})
	if err != nil {
		t.Fatal(err)
	}
	m.Enqueue(Task{
		"id": "scrape", "status": TaskQueued, "batch_id": "plan-1", "task_concurrency": 1,
	})
	m.Enqueue(Task{
		"id": "paired-preview", "task_type": "preview", "status": TaskQueued, "batch_id": "plan-1",
		"task_concurrency": 2, "parallel_preview_of": "scrape",
	})
	m.Enqueue(Task{
		"id": "plain-preview", "task_type": "preview", "status": TaskQueued, "batch_id": "plan-1",
		"task_concurrency": 1,
	})
	first, batch, ok := m.TakePending()
	if !ok || first.ID() != "scrape" || batch != "plan-1" {
		t.Fatalf("first = %v %v %v", first, batch, ok)
	}
	second, _, ok := m.TakePending()
	if !ok || second.ID() != "paired-preview" {
		t.Fatalf("paired preview child must run alongside its scrape: second=%v ok=%v", second, ok)
	}
	if third, _, ok := m.TakePending(); ok {
		t.Fatalf("batch cap (concurrency+1) must still hold: third=%v", third)
	}
}
