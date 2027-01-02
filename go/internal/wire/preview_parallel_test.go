package wire

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"javsp-go/internal/artwork"
	"javsp-go/internal/contracts"
	"javsp-go/internal/imaging"
	"javsp-go/internal/tasks"
)

// 364: the scrape primary's internal preview step must run in parallel with the
// Python worker (metadata/images) instead of only inside onTaskFinish. The test
// sidecar double below blocks inside the scrape phase until the test releases a
// gate file, then organizes the video into its output folder and reports the
// JavSP progress events a real sidecar emits.

func helperProgressEvent(payload map[string]any) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	fmt.Println("JAVSP_PROGRESS " + string(raw))
}

// TestParallelPreviewHelperProcess is the subprocess sidecar double.
func TestParallelPreviewHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") != "1" {
		return
	}
	if ready := os.Getenv("HELPER_READY_FILE"); ready != "" {
		_ = os.WriteFile(ready, []byte("ready"), 0o644)
	}
	switch os.Getenv("HELPER_MODE") {
	case "scrape_gate":
		helperProgressEvent(map[string]any{"stage": "metadata", "dvdid": "ABC-123", "title": "并行测试"})
		if gate := os.Getenv("HELPER_GATE_FILE"); gate != "" {
			deadline := time.Now().Add(20 * time.Second)
			for time.Now().Before(deadline) {
				if _, err := os.Stat(gate); err == nil {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
		}
		source, target := os.Getenv("HELPER_MOVE_FROM"), os.Getenv("HELPER_MOVE_TO")
		if source != "" && target != "" {
			if err := os.Rename(source, target); err != nil {
				fmt.Println("move failed: " + err.Error())
				os.Exit(4)
			}
			helperProgressEvent(map[string]any{"stage": "output", "save_dir": filepath.Dir(target), "fanart_file": "", "poster_file": ""})
			helperProgressEvent(map[string]any{"stage": "file_organizer", "original_files": []any{source}, "organized_files": []any{target}, "generated_files": []any{}})
		}
		fmt.Println("JavSP 执行完成")
	case "scrape_fail":
		helperProgressEvent(map[string]any{"stage": "movie", "status": "failed", "error": "具体失败"})
		os.Exit(7)
	}
	os.Exit(0)
}

// parallelPreviewFFmpeg is a deterministic fake ffprobe/ffmpeg that can block
// frame extraction until the test releases it, proving the preview extraction
// really overlaps the scrape worker and that a cancel/delete stops it.
type parallelPreviewFFmpeg struct {
	mu           sync.Mutex
	extractCalls int
	probeFail    bool
	block        bool

	started     chan struct{}
	finish      chan struct{}
	release     chan struct{}
	startOnce   sync.Once
	finishOnce  sync.Once
	releaseOnce sync.Once

	ff *artwork.FFmpeg
}

func newParallelPreviewFFmpeg(t *testing.T, block bool) *parallelPreviewFFmpeg {
	t.Helper()
	g := &parallelPreviewFFmpeg{
		block: block, started: make(chan struct{}), finish: make(chan struct{}), release: make(chan struct{}),
	}
	runner := artwork.CommandRunner(func(ctx context.Context, name string, args []string, timeout float64) (artwork.CommandResult, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "-show_entries"):
			g.mu.Lock()
			fail := g.probeFail
			g.mu.Unlock()
			if fail {
				return artwork.CommandResult{ExitCode: 1, Stderr: []byte("Invalid data found when processing input\n")}, nil
			}
			meta := `{"format":{"filename":"/movies/ABC-123.mp4","size":"1048576","duration":"60.0"},` +
				`"streams":[{"codec_type":"video","codec_name":"h264","width":1920,"height":1080,"r_frame_rate":"30000/1001","duration":"60.0"},` +
				`{"codec_type":"audio","codec_name":"aac"}]}`
			return artwork.CommandResult{ExitCode: 0, Stdout: []byte(meta)}, nil
		case strings.Contains(joined, "-hwaccels"):
			return artwork.CommandResult{ExitCode: 0, Stdout: []byte("Hardware acceleration methods:\nnone\n")}, nil
		case strings.Contains(joined, "-version"):
			return artwork.CommandResult{ExitCode: 0, Stdout: []byte("ffmpeg version 6.1\n")}, nil
		case strings.Contains(joined, "-init_hw_device"):
			return artwork.CommandResult{ExitCode: 1}, nil
		}
		g.mu.Lock()
		g.extractCalls++
		block := g.block
		g.mu.Unlock()
		g.startOnce.Do(func() { close(g.started) })
		if block {
			select {
			case <-g.release:
			case <-ctx.Done():
				g.finishOnce.Do(func() { close(g.finish) })
				return artwork.CommandResult{ExitCode: -1}, ctx.Err()
			}
		}
		writeFakePreviewFrameArgs(args)
		g.finishOnce.Do(func() { close(g.finish) })
		return artwork.CommandResult{ExitCode: 0}, nil
	})
	ff := artwork.NewFFmpeg(artwork.FFmpegDeps{
		Env:      func(string) string { return "" },
		LookPath: func(name string) (string, error) { return "/usr/bin/" + name, nil },
		Run:      runner,
		Glob:     func(pattern string) []string { matches, _ := filepath.Glob(pattern); return matches },
		Access:   func(string) bool { return false },
		Platform: "linux", OSName: "linux",
	})
	none := "none"
	_ = ff.SetMode(&none)
	g.ff = ff
	return g
}

func (g *parallelPreviewFFmpeg) Release() {
	g.releaseOnce.Do(func() { close(g.release) })
}

func (g *parallelPreviewFFmpeg) extractionCalls() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.extractCalls
}

func writeFakePreviewFrameArgs(args []string) {
	for _, arg := range args {
		if !strings.HasSuffix(strings.ToLower(arg), ".jpg") {
			continue
		}
		seed := byte(0)
		for i := 0; i < len(filepath.Base(arg)); i++ {
			seed = seed*31 + filepath.Base(arg)[i]
		}
		img := imaging.Fill(320, 180, color.NRGBA{R: 40 + seed%150, G: 60 + seed/3%150, B: 90 + seed/7%150, A: 255})
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
			continue
		}
		_ = os.MkdirAll(filepath.Dir(arg), 0o755)
		_ = os.WriteFile(arg, buf.Bytes(), 0o644)
	}
}

// parallelPreviewEnv is one scrape task running through a real tasks.Manager
// wired to the app's 364 hooks (OnStart/OnFinish/OnStop).
type parallelPreviewEnv struct {
	app        *App
	manager    *tasks.Manager
	ff         *parallelPreviewFFmpeg
	inbox      string
	finalDir   string
	source     string
	finalVideo string
	readyFile  string
	gateFile   string
}

func newParallelPreviewEnv(t *testing.T, blockFFmpeg bool, extra map[string]any) *parallelPreviewEnv {
	t.Helper()
	app := newTestApp(t)
	t.Cleanup(func() { artwork.ConfigureStillDecisionStore("") })
	ff := newParallelPreviewFFmpeg(t, blockFFmpeg)
	app.Artwork = artwork.New(artwork.Deps{
		DataDir: app.Options.DataDir,
		Tasks:   app.Tasks,
		FFmpeg:  ff.ff,
	})
	if extra == nil {
		extra = map[string]any{}
	}
	root := t.TempDir()
	env := &parallelPreviewEnv{
		app:       app,
		ff:        ff,
		inbox:     filepath.Join(root, "inbox"),
		finalDir:  filepath.Join(root, "organized", "ABC-123"),
		readyFile: filepath.Join(root, "worker-ready"),
		gateFile:  filepath.Join(root, "worker-gate"),
	}
	for _, dir := range []string{env.inbox, env.finalDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	env.source = filepath.Join(env.inbox, "ABC-123.mp4")
	env.finalVideo = filepath.Join(env.finalDir, "ABC-123.mp4")
	if err := os.WriteFile(env.source, []byte("video-bytes-0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	helperEnv := map[string]string{
		"GO_WANT_HELPER_PROCESS": "1",
		"HELPER_MODE":            "scrape_gate",
		"HELPER_READY_FILE":      env.readyFile,
		"HELPER_GATE_FILE":       env.gateFile,
		"HELPER_MOVE_FROM":       env.source,
		"HELPER_MOVE_TO":         env.finalVideo,
	}
	for key, value := range extra {
		if text, ok := value.(string); ok {
			helperEnv[key] = text
		}
	}
	manager, err := tasks.NewManager(tasks.ManagerConfig{
		Store: app.Tasks, DataDir: app.Options.DataDir, VendorDir: app.Options.VendorDir, Workers: 1,
		CommandBuilder: func(task tasks.Task) (string, []string, error) {
			return os.Args[0], []string{"-test.run=^TestParallelPreviewHelperProcess$"}, nil
		},
		EnvBuilder: func(task tasks.Task) (map[string]string, error) { return helperEnv, nil },
		OnStart:    app.onTaskStart,
		OnFinish:   app.onTaskFinish,
		OnStop:     app.onTaskStop,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	env.manager = manager
	return env
}

func (e *parallelPreviewEnv) seedTask(t *testing.T, id string, fields map[string]any) tasks.Task {
	t.Helper()
	task := tasks.Task{
		"id": id, "task_type": "scrape", "status": string(contracts.TaskQueued),
		"name": "ABC-123", "file_name": "ABC-123", "batch_id": id,
		"input_directory": e.source, "input_files": []any{e.source},
		"created_at": tasks.NowISO(), "log_tail": []any{"任务已排队: " + e.source},
	}
	for key, value := range fields {
		task[key] = value
	}
	if err := e.app.Tasks.Upsert(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	return task.Clone()
}

func (e *parallelPreviewEnv) releaseWorker() {
	if err := os.WriteFile(e.gateFile, []byte("go"), 0o644); err != nil {
		panic(err)
	}
}

func waitFor(t *testing.T, timeout time.Duration, description string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", description)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func previewStateFor(t *testing.T, app *App, taskID string) map[string]any {
	t.Helper()
	root := filepath.Join(app.Options.DataDir, "preview-cache", "state")
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(root, entry.Name()))
		if err != nil {
			continue
		}
		var payload map[string]any
		if json.Unmarshal(raw, &payload) != nil {
			continue
		}
		if text, _ := payload["task_id"].(string); text == taskID {
			return payload
		}
	}
	return nil
}

func taskRowCount(t *testing.T, app *App) int {
	t.Helper()
	var count int
	if err := app.Tasks.DB().QueryRowContext(context.Background(), `SELECT COUNT(*) FROM tasks`).Scan(&count); err != nil {
		t.Fatalf("count tasks: %v", err)
	}
	return count
}

func recordedTask(t *testing.T, app *App, id string) tasks.Task {
	t.Helper()
	record, err := app.Tasks.Record(context.Background(), id, true)
	if err != nil {
		t.Fatalf("record %s: %v", id, err)
	}
	return record
}

func fileExistsNoDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func logContains(record tasks.Task, needle string) bool {
	return strings.Contains(strings.Join(record.Strings("log_tail"), "\n"), needle)
}

func lastTaskLog(record tasks.Task) string {
	logs := record.Strings("log_tail")
	if len(logs) == 0 {
		return ""
	}
	return logs[len(logs)-1]
}

// TestScrapePreviewRunsInParallelWithWorkerAndPublishesOnJoin is the core 364
// check: the preview extraction starts while the scrape worker is still blocked
// in the scrape phase (metadata printed, no output/organizer events yet), the
// preview state reports running so the workflow preview node is running, the
// worker then organizes the video and the succeeded task's join publishes the
// staged collage into the film's final output folder on the same task id.
func TestScrapePreviewRunsInParallelWithWorkerAndPublishesOnJoin(t *testing.T) {
	env := newParallelPreviewEnv(t, true, nil)
	const taskID = "scrape-parallel"
	task := env.seedTask(t, taskID, map[string]any{"preview_gap": true, "preview_reason": "缺少 preview.jpg"})

	done := make(chan error, 1)
	startedAt := time.Now()
	go func() { done <- env.manager.RunTask(context.Background(), task.Clone()) }()

	// The extraction must begin while the sidecar is still blocked inside the
	// scrape phase: before 364 it only began after the worker exited.
	select {
	case <-env.ff.started:
	case <-time.After(8 * time.Second):
		t.Fatalf("preview extraction never started while the scrape worker was blocked (elapsed %s)", time.Since(startedAt))
	}
	waitFor(t, 5*time.Second, "scrape worker ready marker", func() bool { return fileExistsNoDir(env.readyFile) })
	if fileExistsNoDir(env.gateFile) {
		t.Fatal("worker gate must not be released yet")
	}
	record := recordedTask(t, env.app, taskID)
	if record.Status() != tasks.TaskRunning {
		t.Fatalf("task status during the parallel phase = %s, want running", record.Status())
	}
	if fields := env.app.Artwork.DetailPreviewFields(taskID, map[string]any(record)); fields.String("preview_status") != "running" {
		prevStatus, _ := fields.Get("preview_status")
		t.Fatalf("preview_status during the parallel phase = %v, want running", prevStatus)
	}
	if count := taskRowCount(t, env.app); count != 1 {
		t.Fatalf("parallel preview must not create another task row: rows=%d", count)
	}

	// Release the scrape worker: it organizes the video into its output folder.
	env.releaseWorker()
	// The preview branch is released too (the join waits for it either way).
	env.ff.Release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RunTask: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("RunTask did not return after the worker was released")
	}

	final := recordedTask(t, env.app, taskID)
	if final.Status() != tasks.TaskSucceeded || final.String("error") != "" {
		t.Fatalf("final status=%s error=%q logs=%v", final.Status(), final.String("error"), final.Strings("log_tail"))
	}
	if !logContains(final, "JavSP 执行完成") {
		t.Fatalf("worker log lost: %v", final.Strings("log_tail"))
	}
	if got := lastTaskLog(final); !strings.HasPrefix(got, "本地预览图已生成：") {
		t.Fatalf("join must record the preview outcome: %v", final.Strings("log_tail"))
	}
	if !tasks.ValidateImage(filepath.Join(env.finalDir, "preview.jpg")) {
		t.Fatalf("preview.jpg missing in the film's final output folder: %v", final.Strings("log_tail"))
	}
	if fileExistsNoDir(filepath.Join(env.inbox, "preview.jpg")) {
		t.Fatal("the folder the video left must not keep a staged preview.jpg")
	}
	state := previewStateFor(t, env.app, taskID)
	if state == nil || state["status"] != "done" || strings.TrimSpace(fmt.Sprint(state["target"])) != filepath.Join(env.finalDir, "preview.jpg") {
		t.Fatalf("final preview state = %v", state)
	}
	if staged, _ := state["staged"].(bool); staged {
		t.Fatalf("published preview state must not stay staged: %v", state)
	}
	fields := env.app.Artwork.DetailPreviewFields(taskID, map[string]any(final))
	if fields.String("preview_status") != "done" {
		t.Fatalf("final preview_status = %v, want done", fields)
	}
	if count := taskRowCount(t, env.app); count != 1 {
		t.Fatalf("parallel preview must never create a separate preview task/card: rows=%d", count)
	}
	if state := env.app.FnosScheduler.Status(); state.AutoDue == nil {
		t.Fatal("fnOS auto-sync must still be queued after the preview finished")
	}
}

// TestScrapePreviewJoinWaitsForSlowPreviewBeforeTerminalPersist proves the
// join contract when the preview is the slower branch: the scrape finished and
// was checkpointed (scrape_result_ready) but the task is only persisted as
// succeeded once the blocked preview finished and was published.
func TestScrapePreviewJoinWaitsForSlowPreviewBeforeTerminalPersist(t *testing.T) {
	env := newParallelPreviewEnv(t, true, nil)
	const taskID = "scrape-slow-preview"
	task := env.seedTask(t, taskID, map[string]any{"preview_gap": true})

	done := make(chan error, 1)
	go func() { done <- env.manager.RunTask(context.Background(), task.Clone()) }()
	select {
	case <-env.ff.started:
	case <-time.After(8 * time.Second):
		t.Fatal("preview extraction never started")
	}
	// No gate file: the worker finishes immediately and the manager checkpoints
	// the scrape result before OnFinish joins the blocked preview.
	env.releaseWorker()
	waitFor(t, 8*time.Second, "scrape_result_ready checkpoint", func() bool {
		record := recordedTask(t, env.app, taskID)
		return record != nil && record.Bool("scrape_result_ready")
	})
	record := recordedTask(t, env.app, taskID)
	if record.Status() != tasks.TaskRunning {
		t.Fatalf("task must stay running while the joined preview is still blocked: status=%s", record.Status())
	}
	if fileExistsNoDir(filepath.Join(env.finalDir, "preview.jpg")) {
		t.Fatal("preview.jpg must not exist while extraction is blocked")
	}
	select {
	case <-done:
		t.Fatal("RunTask returned before the joined preview finished")
	default:
	}

	env.ff.Release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RunTask: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("RunTask did not return after the preview was released")
	}
	final := recordedTask(t, env.app, taskID)
	if final.Status() != tasks.TaskSucceeded || final.Bool("scrape_result_ready") {
		t.Fatalf("final record: status=%s ready=%v", final.Status(), final.Bool("scrape_result_ready"))
	}
	if !logContains(final, "本地预览图已生成：") {
		t.Fatalf("final logs missing the joined preview line: %v", final.Strings("log_tail"))
	}
	if !tasks.ValidateImage(filepath.Join(env.finalDir, "preview.jpg")) {
		t.Fatal("preview.jpg missing after the join published the staged collage")
	}
}

// TestScrapePreviewFailureIsLogOnly: a failing preview (stubbed toolchain) never
// changes the scrape result, only the log and the preview state.
func TestScrapePreviewFailureIsLogOnly(t *testing.T) {
	env := newParallelPreviewEnv(t, false, nil)
	env.ff.mu.Lock()
	env.ff.probeFail = true
	env.ff.mu.Unlock()
	const taskID = "scrape-preview-fail"
	task := env.seedTask(t, taskID, map[string]any{"preview_gap": true})
	env.releaseWorker()
	if err := env.manager.RunTask(context.Background(), task.Clone()); err != nil {
		t.Fatalf("RunTask: %v", err)
	}
	final := recordedTask(t, env.app, taskID)
	if final.Status() != tasks.TaskSucceeded || final.String("error") != "" {
		t.Fatalf("preview failure leaked into the scrape task: status=%s error=%q", final.Status(), final.String("error"))
	}
	if !logContains(final, "影片预览图生成失败：") {
		t.Fatalf("preview failure must be logged: %v", final.Strings("log_tail"))
	}
	state := previewStateFor(t, env.app, taskID)
	if state == nil || state["status"] != "failed" {
		t.Fatalf("preview state = %v, want failed", state)
	}
	if fileExistsNoDir(filepath.Join(env.finalDir, "preview.jpg")) {
		t.Fatal("failed preview must not publish preview.jpg")
	}
	if count := taskRowCount(t, env.app); count != 1 {
		t.Fatalf("failed preview must not create a preview task/card: rows=%d", count)
	}
}

// TestScrapePreviewMissingAndExistingVideoCases covers the skip branches: a
// missing video and an existing preview.jpg are log-only and never start ffmpeg.
func TestScrapePreviewMissingAndExistingVideoCases(t *testing.T) {
	t.Run("missing video", func(t *testing.T) {
		env := newParallelPreviewEnv(t, false, nil)
		// The task points at a video path that does not exist; the worker only
		// reports the scrape result (no organizer move to perform).
		missing := filepath.Join(env.inbox, "GONE-000.mp4")
		env.manager = env.rebuildManager(t, map[string]string{"HELPER_MOVE_FROM": "", "HELPER_MOVE_TO": ""})
		const taskID = "scrape-missing-video"
		task := env.seedTask(t, taskID, map[string]any{
			"preview_gap": true, "input_directory": missing, "input_files": []any{missing},
		})
		env.releaseWorker()
		if err := env.manager.RunTask(context.Background(), task.Clone()); err != nil {
			t.Fatalf("RunTask: %v", err)
		}
		final := recordedTask(t, env.app, taskID)
		if final.Status() != tasks.TaskSucceeded || final.String("error") != "" {
			t.Fatalf("status=%s error=%q", final.Status(), final.String("error"))
		}
		if !logContains(final, "预览图未生成：未找到本地视频文件") {
			t.Fatalf("missing-video log = %v", final.Strings("log_tail"))
		}
		if calls := env.ff.extractionCalls(); calls != 0 {
			t.Fatalf("missing video must not start ffmpeg: calls=%d", calls)
		}
		if state := previewStateFor(t, env.app, taskID); state != nil {
			t.Fatalf("missing video must not write a preview state: %v", state)
		}
	})

	t.Run("existing preview in the film folder", func(t *testing.T) {
		env := newParallelPreviewEnv(t, false, nil)
		// The video stays next to its existing preview.jpg (no organizer move).
		writeTestPreviewJPEG(t, filepath.Join(env.inbox, "preview.jpg"))
		env.manager = env.rebuildManager(t, map[string]string{"HELPER_MOVE_FROM": "", "HELPER_MOVE_TO": ""})
		const taskID = "scrape-existing-preview"
		task := env.seedTask(t, taskID, map[string]any{"preview_gap": true})
		env.releaseWorker()
		if err := env.manager.RunTask(context.Background(), task.Clone()); err != nil {
			t.Fatalf("RunTask: %v", err)
		}
		final := recordedTask(t, env.app, taskID)
		if final.Status() != tasks.TaskSucceeded || final.String("error") != "" {
			t.Fatalf("status=%s error=%q", final.Status(), final.String("error"))
		}
		if !logContains(final, "预览图已存在，跳过生成") {
			t.Fatalf("existing-preview log = %v", final.Strings("log_tail"))
		}
		if calls := env.ff.extractionCalls(); calls != 0 {
			t.Fatalf("existing preview must not start ffmpeg: calls=%d", calls)
		}
		if !tasks.ValidateImage(filepath.Join(env.inbox, "preview.jpg")) {
			t.Fatal("existing preview.jpg must stay untouched")
		}
	})

	t.Run("stale preview next to a video that moved", func(t *testing.T) {
		env := newParallelPreviewEnv(t, false, nil)
		writeTestPreviewJPEG(t, filepath.Join(env.inbox, "preview.jpg"))
		const taskID = "scrape-stale-preview"
		task := env.seedTask(t, taskID, map[string]any{"preview_gap": true})
		env.releaseWorker()
		if err := env.manager.RunTask(context.Background(), task.Clone()); err != nil {
			t.Fatalf("RunTask: %v", err)
		}
		final := recordedTask(t, env.app, taskID)
		if final.Status() != tasks.TaskSucceeded {
			t.Fatalf("status=%s error=%q", final.Status(), final.String("error"))
		}
		// The stale preview.jpg stayed in the folder the video left; the join
		// must still generate the film's preview in the output folder.
		if !tasks.ValidateImage(filepath.Join(env.finalDir, "preview.jpg")) {
			t.Fatalf("moved film lost its preview: logs=%v", final.Strings("log_tail"))
		}
		if calls := env.ff.extractionCalls(); calls == 0 {
			t.Fatal("stale source preview must not satisfy the moved film's preview gap")
		}
	})
}

// rebuildManager replaces the manager with a different helper environment (for
// cases that keep the video in place).
func (e *parallelPreviewEnv) rebuildManager(t *testing.T, overrides map[string]string) *tasks.Manager {
	t.Helper()
	helperEnv := map[string]string{
		"GO_WANT_HELPER_PROCESS": "1",
		"HELPER_MODE":            "scrape_gate",
		"HELPER_READY_FILE":      e.readyFile,
		"HELPER_GATE_FILE":       e.gateFile,
		"HELPER_MOVE_FROM":       e.source,
		"HELPER_MOVE_TO":         e.finalVideo,
	}
	for key, value := range overrides {
		helperEnv[key] = value
	}
	manager, err := tasks.NewManager(tasks.ManagerConfig{
		Store: e.app.Tasks, DataDir: e.app.Options.DataDir, VendorDir: e.app.Options.VendorDir, Workers: 1,
		CommandBuilder: func(task tasks.Task) (string, []string, error) {
			return os.Args[0], []string{"-test.run=^TestParallelPreviewHelperProcess$"}, nil
		},
		EnvBuilder: func(task tasks.Task) (map[string]string, error) { return helperEnv, nil },
		OnStart:    e.app.onTaskStart,
		OnFinish:   e.app.onTaskFinish,
		OnStop:     e.app.onTaskStop,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	return manager
}

// TestScrapePreviewCancelStopsExtraction covers H-2 on the parallel step: Cancel
// during the scrape cancels the extraction context (ffmpeg exits), the task ends
// cancelled, post-success hooks are skipped and no preview is published.
func TestScrapePreviewCancelStopsExtraction(t *testing.T) {
	env := newParallelPreviewEnv(t, true, nil)
	const taskID = "scrape-cancel-preview"
	task := env.seedTask(t, taskID, map[string]any{"preview_gap": true})

	done := make(chan error, 1)
	go func() { done <- env.manager.RunTask(context.Background(), task.Clone()) }()
	select {
	case <-env.ff.started:
	case <-time.After(8 * time.Second):
		t.Fatal("preview extraction never started")
	}
	cancelled, err := env.manager.Cancel(context.Background(), taskID)
	if err != nil || !cancelled {
		t.Fatalf("Cancel = (%v, %v), want true", cancelled, err)
	}
	select {
	case <-env.ff.finish:
	case <-time.After(8 * time.Second):
		t.Fatal("blocked preview ffmpeg did not exit after Cancel")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RunTask: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("RunTask did not finish after Cancel")
	}
	final := recordedTask(t, env.app, taskID)
	if final.Status() != tasks.TaskCancelled || final.String("error") != "" {
		t.Fatalf("final status=%s error=%q, want cancelled/empty", final.Status(), final.String("error"))
	}
	logs := strings.Join(final.Strings("log_tail"), "\n")
	if !strings.Contains(logs, "任务已停止") {
		t.Fatalf("cancelled log missing stop line: %v", final.Strings("log_tail"))
	}
	if !strings.Contains(logs, "本地预览图生成已停止；已生成的文件保留") {
		t.Fatalf("cancelled log missing preview stop line: %v", final.Strings("log_tail"))
	}
	if strings.Contains(logs, "本地预览图已生成") {
		t.Fatalf("cancelled task must not claim a generated preview: %v", final.Strings("log_tail"))
	}
	if state := previewStateFor(t, env.app, taskID); state != nil && state["status"] == "done" {
		t.Fatalf("cancelled preview reached done: %v", state)
	}
	if fileExistsNoDir(filepath.Join(env.finalDir, "preview.jpg")) || fileExistsNoDir(filepath.Join(env.inbox, "preview.jpg")) {
		t.Fatal("cancelled preview must not publish preview.jpg")
	}
	if state := env.app.FnosScheduler.Status(); state.AutoDue != nil {
		t.Fatal("fnOS auto-sync must be skipped for a cancelled task")
	}
	if count := taskRowCount(t, env.app); count != 1 {
		t.Fatalf("cancel must not create a preview task: rows=%d", count)
	}
}

// TestScrapePreviewFailedWorkerStopsExtraction covers OnStop on a failed scrape:
// the blocked extraction is cancelled and waited for before the failed state is
// persisted, so no ffmpeg outlives the task.
func TestScrapePreviewFailedWorkerStopsExtraction(t *testing.T) {
	env := newParallelPreviewEnv(t, true, map[string]any{"HELPER_MODE": "scrape_fail"})
	const taskID = "scrape-worker-fail"
	task := env.seedTask(t, taskID, map[string]any{"preview_gap": true})

	done := make(chan error, 1)
	go func() { done <- env.manager.RunTask(context.Background(), task.Clone()) }()
	select {
	case <-env.ff.started:
	case <-time.After(8 * time.Second):
		t.Fatal("preview extraction never started")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RunTask: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("RunTask did not finish after the worker failed")
	}
	select {
	case <-env.ff.finish:
	default:
		t.Fatal("failed scrape left its preview ffmpeg running")
	}
	final := recordedTask(t, env.app, taskID)
	if final.Status() != tasks.TaskFailed {
		t.Fatalf("final status = %s, want failed", final.Status())
	}
	if !logContains(final, "本地预览图生成已停止；已生成的文件保留") {
		t.Fatalf("failed scrape missing preview stop line: %v", final.Strings("log_tail"))
	}
	if fileExistsNoDir(filepath.Join(env.finalDir, "preview.jpg")) || fileExistsNoDir(filepath.Join(env.inbox, "preview.jpg")) {
		t.Fatal("failed scrape must not publish preview.jpg")
	}
	if env.app.scrapePreviewStepFor(taskID) != nil {
		t.Fatal("preview step must be released after the failed scrape")
	}
}

// TestScrapePreviewDeleteStopsExtraction: a deleted task row stops the
// extraction and is never re-inserted.
func TestScrapePreviewDeleteStopsExtraction(t *testing.T) {
	env := newParallelPreviewEnv(t, true, nil)
	const taskID = "scrape-delete-preview"
	task := env.seedTask(t, taskID, map[string]any{"preview_gap": true})

	done := make(chan error, 1)
	go func() { done <- env.manager.RunTask(context.Background(), task.Clone()) }()
	select {
	case <-env.ff.started:
	case <-time.After(8 * time.Second):
		t.Fatal("preview extraction never started")
	}
	if deleted, err := env.app.Tasks.Delete(context.Background(), taskID); err != nil || !deleted {
		t.Fatalf("Delete = (%v, %v), want true", deleted, err)
	}
	select {
	case <-env.ff.finish:
	case <-time.After(8 * time.Second):
		t.Fatal("blocked preview ffmpeg did not exit after Delete")
	}
	env.releaseWorker()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RunTask: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("RunTask did not finish after Delete")
	}
	if record := recordedTask(t, env.app, taskID); record != nil {
		t.Fatalf("deleted task was re-inserted: %v", record)
	}
	if fileExistsNoDir(filepath.Join(env.finalDir, "preview.jpg")) || fileExistsNoDir(filepath.Join(env.inbox, "preview.jpg")) {
		t.Fatal("deleted task must not publish preview.jpg")
	}
	if env.app.scrapePreviewStepFor(taskID) != nil {
		t.Fatal("preview step must be released after deletion")
	}
}

// TestScrapePreviewFallsBackToOnFinishWhenNotStarted keeps the pre-364 path: a
// task without preview_gap starts no parallel step, and onTaskFinish still
// generates the film's preview synchronously on the final scrape record.
func TestScrapePreviewFallsBackToOnFinishWhenNotStarted(t *testing.T) {
	env := newParallelPreviewEnv(t, false, nil)
	const taskID = "scrape-no-preview-gap"
	task := env.seedTask(t, taskID, map[string]any{})
	env.releaseWorker()
	if err := env.manager.RunTask(context.Background(), task.Clone()); err != nil {
		t.Fatalf("RunTask: %v", err)
	}
	final := recordedTask(t, env.app, taskID)
	if final.Status() != tasks.TaskSucceeded || final.String("error") != "" {
		t.Fatalf("status=%s error=%q", final.Status(), final.String("error"))
	}
	if got := lastTaskLog(final); !strings.HasPrefix(got, "本地预览图已生成：") {
		t.Fatalf("OnFinish fallback must still generate the preview: %v", final.Strings("log_tail"))
	}
	if !tasks.ValidateImage(filepath.Join(env.finalDir, "preview.jpg")) {
		t.Fatal("fallback preview missing in the final output folder")
	}
	if state := previewStateFor(t, env.app, taskID); state == nil || state["status"] != "done" {
		t.Fatalf("fallback preview state = %v", state)
	}
	if staged, _ := previewStateFor(t, env.app, taskID)["staged"].(bool); staged {
		t.Fatal("OnFinish fallback must not mark its preview staged")
	}
	if env.app.scrapePreviewStepFor(taskID) != nil {
		t.Fatal("no preview step may stay registered for a task without preview_gap")
	}
}

// TestScrapePreviewStartIsIdempotent: a second onTaskStart for the same task id
// (requeue/recovery or a repeated RunTask) reuses the registered step.
func TestScrapePreviewStartIsIdempotent(t *testing.T) {
	env := newParallelPreviewEnv(t, true, nil)
	const taskID = "scrape-duplicate-start"
	task := env.seedTask(t, taskID, map[string]any{"preview_gap": true, "status": string(contracts.TaskRunning)})
	env.app.onTaskStart(task.Clone())
	select {
	case <-env.ff.started:
	case <-time.After(8 * time.Second):
		t.Fatal("preview extraction never started")
	}
	env.app.onTaskStart(task.Clone())
	env.app.onTaskStart(task.Clone())
	time.Sleep(150 * time.Millisecond)
	if calls := env.ff.extractionCalls(); calls != 1 {
		t.Fatalf("duplicate start must not extract twice: calls=%d", calls)
	}
	// Release: the stop hook cancels the blocked extraction.
	stopped := task.Clone()
	stopped["status"] = string(contracts.TaskFailed)
	env.app.onTaskStop(stopped)
	select {
	case <-env.ff.finish:
	case <-time.After(8 * time.Second):
		t.Fatal("preview ffmpeg did not stop")
	}
	if env.app.scrapePreviewStepFor(taskID) != nil {
		t.Fatal("preview step must be released")
	}
	if !strings.Contains(strings.Join(stopped.Strings("log_tail"), "\n"), "本地预览图生成已停止；已生成的文件保留") {
		t.Fatalf("stop hook must log the interrupted preview: %v", stopped.Strings("log_tail"))
	}
}

// Keep image/png-free imports honest when this file is compiled alone.
var _ = image.Rect
