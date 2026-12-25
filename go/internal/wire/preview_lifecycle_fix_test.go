package wire

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"javsp-go/internal/artwork"
	"javsp-go/internal/contracts"
	"javsp-go/internal/tasks"
)

// TestWireScrapeHelperProcess is the sidecar double for the H-2 scrape OnFinish
// cancel test: it exits successfully so the manager reaches OnFinish's
// synchronous preview step.
func TestWireScrapeHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_WIRE_SCRAPE_HELPER") != "1" {
		return
	}
	os.Exit(0)
}

func wireBlockingPreviewFFmpeg(t *testing.T) (*artwork.FFmpeg, <-chan struct{}, <-chan struct{}) {
	t.Helper()
	started := make(chan struct{})
	finished := make(chan struct{})
	var startOnce, finishOnce sync.Once
	runner := artwork.CommandRunner(func(ctx context.Context, name string, args []string, timeout float64) (artwork.CommandResult, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "-show_entries"):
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
		startOnce.Do(func() { close(started) })
		<-ctx.Done()
		finishOnce.Do(func() { close(finished) })
		return artwork.CommandResult{ExitCode: -1}, ctx.Err()
	})
	ff := artwork.NewFFmpeg(artwork.FFmpegDeps{
		Env:      func(string) string { return "" },
		LookPath: func(name string) (string, error) { return "/usr/bin/" + name, nil },
		Run:      runner,
		Glob:     func(string) []string { return nil },
		Access:   func(string) bool { return false },
		Platform: "linux", OSName: "linux",
	})
	none := "none"
	_ = ff.SetMode(&none)
	return ff, started, finished
}

func seedLinkedFilmForPreview(t *testing.T, app *App, filmID, video, folder string) tasks.Task {
	t.Helper()
	film := tasks.Task{
		"id": filmID, "task_type": "scrape", "status": string(contracts.TaskSucceeded),
		"created_at": "2026-12-01T00:00:00+08:00", "finished_at": "2026-12-01T00:01:00+08:00",
		"source": "manual", "input_directory": video, "input_files": []any{video},
		"file_name": filepath.Base(video), "title": "关联影片", "cover_count": 1,
		"progress": map[string]any{
			"metadata": map[string]any{"dvdid": "ABC-123", "title": "关联影片"},
			"output":   map[string]any{"save_dir": folder},
		},
		"log_tail": []any{
			"JAVSP_PROGRESS " + previewEventJSON(t, map[string]any{"stage": "metadata", "dvdid": "ABC-123", "title": "关联影片"}),
			"JAVSP_PROGRESS " + previewEventJSON(t, map[string]any{"stage": "output", "save_dir": folder}),
			"JavSP 执行完成",
		},
	}
	if err := app.Tasks.Upsert(context.Background(), film); err != nil {
		t.Fatal(err)
	}
	return film
}

func addSiblingVideo(t *testing.T, folder string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(folder, "ZZZ-999.mp4"), []byte("sibling"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func previewEventJSON(t *testing.T, payload map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func auxPreviewTask(t *testing.T, id, taskType, filmID, video string) tasks.Task {
	return tasks.Task{
		"id": id, "task_type": taskType, "status": string(contracts.TaskSucceeded),
		"created_at": "2026-12-02T00:00:00+08:00", "finished_at": "2026-12-02T00:01:00+08:00",
		"source": "manual", "library_id": filmID,
		"input_directory": video, "input_files": []any{video},
		"file_name": filepath.Base(video), "title": "关联影片",
		"progress": map[string]any{
			"metadata": map[string]any{"dvdid": "ABC-123", "title": "关联影片"},
			"output":   map[string]any{"save_dir": filepath.Dir(video)},
		},
		"log_tail": []any{
			"JAVSP_PROGRESS " + previewEventJSON(t, map[string]any{"stage": "metadata", "dvdid": "ABC-123", "title": "关联影片"}),
			"JAVSP_PROGRESS " + previewEventJSON(t, map[string]any{"stage": "output", "save_dir": filepath.Dir(video)}),
		},
	}
}

func decodeDetailMap(t *testing.T, client *testClient, id string) map[string]any {
	t.Helper()
	resp, payload := client.do(t, "GET", "/api/tasks/"+id, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET detail %s status=%d body=%s", id, resp.StatusCode, payload)
	}
	var decoded map[string]any
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatalf("decode detail %s: %v", id, err)
	}
	return decoded
}

func workflowPreviewNodeOf(t *testing.T, detail map[string]any) map[string]any {
	t.Helper()
	wf, _ := detail["workflow"].(map[string]any)
	nodes, _ := wf["nodes"].([]any)
	for _, raw := range nodes {
		node, _ := raw.(map[string]any)
		if node != nil && node["id"] == "preview" {
			return node
		}
	}
	t.Fatalf("workflow preview node missing: %v", detail["workflow"])
	return nil
}

// TestAuxiliaryPreviewRoutesShareLinkedFilmIdentity covers H-1 end to end:
// an auxiliary task preview generated in a shared folder is visible through
// both the auxiliary and linked-film /preview routes and detail preview fields
// (same bytes, same status/frames/artwork version).
func TestAuxiliaryPreviewRoutesShareLinkedFilmIdentity(t *testing.T) {
	app := newTestApp(t)
	t.Cleanup(func() { artwork.ConfigureStillDecisionStore("") })
	app.Artwork = artwork.New(artwork.Deps{
		DataDir: app.Options.DataDir,
		Tasks:   app.Tasks,
		FFmpeg:  previewHookSuccessFFmpeg(),
	})
	server := httptest.NewServer(app.Handler)
	t.Cleanup(server.Close)
	client := login(t, server.URL)
	ctx := context.Background()

	folder := t.TempDir()
	video := filepath.Join(folder, "ABC-123.mp4")
	if err := os.WriteFile(video, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	addSiblingVideo(t, folder)
	seedLinkedFilmForPreview(t, app, "film-h1", video, folder)
	aux := auxPreviewTask(t, "copy-h1-route", "copy", "film-h1", video)
	if err := app.Tasks.Upsert(ctx, aux); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Artwork.GenerateTaskPreviewContext(ctx, "copy-h1-route", map[string]any(aux), false, nil); err != nil {
		t.Fatalf("aux preview generate: %v", err)
	}

	statusOf := func(id string) map[string]any {
		resp, payload := client.do(t, "GET", "/api/tasks/"+id+"/preview/status", nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status %s = %d %s", id, resp.StatusCode, payload)
		}
		var out map[string]any
		if err := json.Unmarshal(payload, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	auxStatus := statusOf("copy-h1-route")
	filmStatus := statusOf("film-h1")
	if auxStatus["status"] != "done" || filmStatus["status"] != "done" {
		t.Fatalf("status aux=%v film=%v, want both done", auxStatus, filmStatus)
	}
	if auxStatus["frames_done"].(float64) <= 0 || auxStatus["frames_done"] != filmStatus["frames_done"] {
		t.Fatalf("frames aux=%v film=%v", auxStatus["frames_done"], filmStatus["frames_done"])
	}
	auxResp, auxBytes := client.do(t, "GET", "/api/tasks/copy-h1-route/preview", nil)
	filmResp, filmBytes := client.do(t, "GET", "/api/tasks/film-h1/preview", nil)
	if auxResp.StatusCode != http.StatusOK || filmResp.StatusCode != http.StatusOK {
		t.Fatalf("preview status aux=%d film=%d", auxResp.StatusCode, filmResp.StatusCode)
	}
	if len(auxBytes) == 0 || !bytes.Equal(auxBytes, filmBytes) {
		t.Fatalf("aux and film preview bytes differ (len %d vs %d)", len(auxBytes), len(filmBytes))
	}
	auxDetail := decodeDetailMap(t, client, "copy-h1-route")
	filmDetail := decodeDetailMap(t, client, "film-h1")
	if auxDetail["preview_status"] != "done" || filmDetail["preview_status"] != "done" {
		t.Fatalf("detail preview_status aux=%v film=%v", auxDetail["preview_status"], filmDetail["preview_status"])
	}
	if auxDetail["frames_done"] != filmDetail["frames_done"] || auxDetail["frames_done"].(float64) <= 0 {
		t.Fatalf("detail frames_done aux=%v film=%v", auxDetail["frames_done"], filmDetail["frames_done"])
	}
	if auxDetail["artwork_version"] != filmDetail["artwork_version"] || strings.TrimSpace(auxDetail["artwork_version"].(string)) == "" {
		t.Fatalf("artwork_version aux=%v film=%v", auxDetail["artwork_version"], filmDetail["artwork_version"])
	}
	if node := workflowPreviewNodeOf(t, auxDetail); node["state"] != "done" {
		t.Fatalf("aux workflow preview node = %v, want done", node)
	}
}

// TestAuxiliaryPreviewFailureShowsInDetailAndWorkflow covers H-1 error
// visibility: an auxiliary preview failure is shown as preview_status=failed
// with error in both details and the workflow preview node.
func TestAuxiliaryPreviewFailureShowsInDetailAndWorkflow(t *testing.T) {
	app := newPreviewHookApp(t)
	server := httptest.NewServer(app.Handler)
	t.Cleanup(server.Close)
	client := login(t, server.URL)
	ctx := context.Background()

	folder := t.TempDir()
	video := filepath.Join(folder, "ABC-123.mp4")
	if err := os.WriteFile(video, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	addSiblingVideo(t, folder)
	seedLinkedFilmForPreview(t, app, "film-h1-fail", video, folder)
	aux := auxPreviewTask(t, "copy-h1-fail", "copy", "film-h1-fail", video)
	if err := app.Tasks.Upsert(ctx, aux); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Artwork.GenerateTaskPreviewContext(ctx, "copy-h1-fail", map[string]any(aux), false, nil); err == nil {
		t.Fatal("expected preview failure")
	}
	auxDetail := decodeDetailMap(t, client, "copy-h1-fail")
	filmDetail := decodeDetailMap(t, client, "film-h1-fail")
	for _, detail := range []map[string]any{auxDetail, filmDetail} {
		if detail["preview_status"] != "failed" || strings.TrimSpace(detail["preview_error"].(string)) == "" {
			t.Fatalf("detail failure fields = %v", detail)
		}
	}
	node := workflowPreviewNodeOf(t, auxDetail)
	if node["state"] != "failed" || strings.TrimSpace(node["error"].(string)) == "" {
		t.Fatalf("aux workflow preview node = %v, want failed+error", node)
	}
	resp, payload := client.do(t, "GET", "/api/tasks/copy-h1-fail/preview/status", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(payload), `"status":"failed"`) {
		t.Fatalf("aux preview/status = %d %s", resp.StatusCode, payload)
	}
	resp, _ = client.do(t, "GET", "/api/tasks/copy-h1-fail/preview", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("failed preview GET status=%d, want 404", resp.StatusCode)
	}
}

// TestScrapePreviewCancelDuringOnFinish covers H-2 on the scrape path: with the
// manager's OnFinish running a blocked internal preview, Cancel returns true,
// ffmpeg exits, and the final persistence is cancelled (never succeeded).
func TestScrapePreviewCancelDuringOnFinish(t *testing.T) {
	app := newTestApp(t)
	t.Cleanup(func() { artwork.ConfigureStillDecisionStore("") })
	ff, started, finished := wireBlockingPreviewFFmpeg(t)
	app.Artwork = artwork.New(artwork.Deps{DataDir: app.Options.DataDir, Tasks: app.Tasks, FFmpeg: ff})
	folder := t.TempDir()
	video := filepath.Join(folder, "ABC-123.mp4")
	if err := os.WriteFile(video, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	manager, err := tasks.NewManager(tasks.ManagerConfig{
		Store: app.Tasks, DataDir: t.TempDir(), VendorDir: t.TempDir(), Workers: 1,
		CommandBuilder: func(task tasks.Task) (string, []string, error) {
			return os.Args[0], []string{"-test.run=^TestWireScrapeHelperProcess$"}, nil
		},
		EnvBuilder: func(task tasks.Task) (map[string]string, error) {
			return map[string]string{"GO_WANT_WIRE_SCRAPE_HELPER": "1"}, nil
		},
		OnFinish: app.onTaskFinish,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	task := tasks.Task{
		"id": "scrape-cancel-h2", "task_type": "scrape", "status": string(contracts.TaskQueued),
		"created_at": "2026-12-01T00:00:00+08:00", "title": "取消测试",
		"input_directory": video, "input_files": []any{video},
		"progress": map[string]any{
			"metadata": map[string]any{"dvdid": "ABC-123", "title": "取消测试"},
			"output":   map[string]any{"save_dir": folder},
		},
		"log_tail": []any{"排队"},
	}
	runDone := make(chan error, 1)
	go func() { runDone <- manager.RunTask(ctx, task) }()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("scrape OnFinish preview never started")
	}
	// While OnFinish is blocked the row is running with the M-1 checkpoint.
	mid, err := app.Tasks.Record(ctx, task.ID(), false)
	if err != nil || mid == nil {
		t.Fatalf("mid record: %v %v", mid, err)
	}
	if mid.Status() != tasks.TaskRunning || !mid.Bool("scrape_result_ready") {
		t.Fatalf("mid record status=%s ready=%v, want running+scrape_result_ready", mid.Status(), mid.Bool("scrape_result_ready"))
	}
	cancelled, err := manager.Cancel(ctx, task.ID())
	if err != nil || !cancelled {
		t.Fatalf("Cancel = (%v, %v), want true", cancelled, err)
	}
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("blocked preview ffmpeg did not exit after cancel")
	}
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("RunTask: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RunTask did not return after cancel")
	}
	final, err := app.Tasks.Record(ctx, task.ID(), true)
	if err != nil || final == nil {
		t.Fatalf("final record: %v %v", final, err)
	}
	if final.Status() != tasks.TaskCancelled || final.String("error") != "" {
		t.Fatalf("final status=%s error=%q, want cancelled/empty", final.Status(), final.String("error"))
	}
	if final.Bool("scrape_result_ready") {
		t.Fatalf("final record kept checkpoint marker: %v", final)
	}
	if logs := strings.Join(final.Strings("log_tail"), "\n"); strings.Contains(logs, "本地预览图已生成") {
		t.Fatalf("cancelled scrape logged preview success: %v", final.Strings("log_tail"))
	}
}

func previewStateJSONByTaskID(t *testing.T, dataDir, taskID string) (string, map[string]any) {
	t.Helper()
	root := filepath.Join(dataDir, "preview-cache", "state")
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", nil
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(root, entry.Name())
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var payload map[string]any
		if json.Unmarshal(raw, &payload) != nil {
			continue
		}
		if text, _ := payload["task_id"].(string); text == taskID {
			return path, payload
		}
	}
	return "", nil
}

// TestDeleteAndClearBatchCleanPreviewCache covers L-3: deleting a task and
// batch-clearing another remove only their preview state/cache files; another
// task's cache, unrelated cache files and media previews stay.
func TestDeleteAndClearBatchCleanPreviewCache(t *testing.T) {
	app := newTestApp(t)
	t.Cleanup(func() { artwork.ConfigureStillDecisionStore("") })
	app.Artwork = artwork.New(artwork.Deps{
		DataDir: app.Options.DataDir,
		Tasks:   app.Tasks,
		FFmpeg:  previewHookSuccessFFmpeg(),
	})
	server := httptest.NewServer(app.Handler)
	t.Cleanup(server.Close)
	client := login(t, server.URL)
	ctx := context.Background()

	folder := t.TempDir()
	video := filepath.Join(folder, "ABC-123.mp4")
	if err := os.WriteFile(video, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	addSiblingVideo(t, folder)
	makeTask := func(id string) tasks.Task {
		task := tasks.Task{
			"id": id, "task_type": "scrape", "status": string(contracts.TaskSucceeded),
			"created_at": "2026-12-01T00:00:00+08:00", "finished_at": "2026-12-01T00:01:00+08:00",
			"source": "manual", "input_directory": video, "input_files": []any{video},
			"file_name": filepath.Base(video), "title": "缓存清理",
			"progress": map[string]any{
				"metadata": map[string]any{"dvdid": "ABC-123", "title": "缓存清理"},
				"output":   map[string]any{"save_dir": folder},
			},
		}
		if err := app.Tasks.Upsert(ctx, task); err != nil {
			t.Fatal(err)
		}
		return task
	}
	taskA := makeTask("cleanup-a")
	taskB := makeTask("cleanup-b")
	for _, task := range []tasks.Task{taskA, taskB} {
		if _, err := app.Artwork.GenerateTaskPreviewContext(ctx, task.ID(), map[string]any(task), true, nil); err != nil {
			t.Fatalf("generate %s: %v", task.ID(), err)
		}
	}
	stateA, payloadA := previewStateJSONByTaskID(t, app.Options.DataDir, "cleanup-a")
	stateB, payloadB := previewStateJSONByTaskID(t, app.Options.DataDir, "cleanup-b")
	if stateA == "" || stateB == "" {
		t.Fatalf("preview states missing: A=%q B=%q", stateA, stateB)
	}
	targetA, _ := payloadA["target"].(string)
	targetB, _ := payloadB["target"].(string)
	if targetA == "" || targetB == "" || !strings.Contains(filepath.ToSlash(targetA), "/preview-cache/") {
		t.Fatalf("shared-dir cache targets A=%q B=%q", targetA, targetB)
	}
	unrelated := filepath.Join(app.Options.DataDir, "preview-cache", "keep-me.jpg")
	if err := os.WriteFile(unrelated, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	mediaPreview := filepath.Join(folder, "preview.jpg")
	if err := os.WriteFile(mediaPreview, []byte("media"), 0o644); err != nil {
		t.Fatal(err)
	}

	resp, payload := client.do(t, "DELETE", "/api/tasks/cleanup-a", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE cleanup-a = %d %s", resp.StatusCode, payload)
	}
	for _, gone := range []string{stateA, targetA} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Fatalf("delete left preview artifact %s (err=%v)", gone, err)
		}
	}
	for _, kept := range []string{stateB, targetB, unrelated, mediaPreview} {
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("delete removed unrelated file %s: %v", kept, err)
		}
	}

	resp, payload = client.do(t, "POST", "/api/tasks/clear-batch", map[string]any{"ids": []string{"cleanup-b"}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("clear-batch cleanup-b = %d %s", resp.StatusCode, payload)
	}
	for _, gone := range []string{stateB, targetB} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Fatalf("clear-batch left preview artifact %s (err=%v)", gone, err)
		}
	}
	for _, kept := range []string{unrelated, mediaPreview} {
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("clear-batch removed unrelated file %s: %v", kept, err)
		}
	}
}

// TestStartupRecoveryResumesOnlyPreviewForCheckpointedScrape covers M-1 end to
// end: a scrape task interrupted during its OnFinish preview (running row with
// scrape_result_ready, no preview state file yet) is finalized to succeeded by
// RecoverInterruptedTasks without re-enqueueing the scraper, and the startup
// preview hook schedules only the missing preview to completion.
func TestStartupRecoveryResumesOnlyPreviewForCheckpointedScrape(t *testing.T) {
	app := newTestApp(t)
	t.Cleanup(func() { artwork.ConfigureStillDecisionStore("") })
	app.Artwork = artwork.New(artwork.Deps{
		DataDir: app.Options.DataDir,
		Tasks:   app.Tasks,
		FFmpeg:  previewHookSuccessFFmpeg(),
	})
	folder := t.TempDir()
	video := filepath.Join(folder, "ABC-123.mp4")
	if err := os.WriteFile(video, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	task := tasks.Task{
		"id": "scrape-recover-m1", "task_type": "scrape", "status": string(contracts.TaskRunning),
		"created_at": "2026-12-01T00:00:00+08:00", "finished_at": "2026-12-01T00:01:00+08:00",
		"title": "恢复测试", "scrape_result_ready": true,
		"input_directory": video, "input_files": []any{video},
		"progress": map[string]any{
			"metadata": map[string]any{"dvdid": "ABC-123", "title": "恢复测试"},
			"output":   map[string]any{"save_dir": folder},
		},
		"log_tail": []any{
			"JAVSP_PROGRESS " + previewEventJSON(t, map[string]any{"stage": "metadata", "dvdid": "ABC-123", "title": "恢复测试"}),
			"JAVSP_PROGRESS " + previewEventJSON(t, map[string]any{"stage": "output", "save_dir": folder}),
			"JavSP 执行完成",
		},
	}
	if err := app.Tasks.Upsert(ctx, task); err != nil {
		t.Fatal(err)
	}
	manager, err := tasks.NewManager(tasks.ManagerConfig{
		Store: app.Tasks, DataDir: t.TempDir(), VendorDir: t.TempDir(), Workers: 1, DisableWorkerStart: true,
		CommandBuilder: func(task tasks.Task) (string, []string, error) {
			t.Error("recovery must not run the scraper command")
			return "", nil, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.RecoverInterruptedTasks(ctx); err != nil {
		t.Fatal(err)
	}
	if manager.PendingCount() != 0 {
		t.Fatalf("recovered scrape must not requeue: pending=%d", manager.PendingCount())
	}
	record, err := app.Tasks.Record(ctx, task.ID(), true)
	if err != nil || record == nil {
		t.Fatalf("recovered record: %v %v", record, err)
	}
	if record.Status() != tasks.TaskSucceeded || !record.Bool("preview_recovery_pending") {
		t.Fatalf("recovered record status=%s pending=%v", record.Status(), record.Bool("preview_recovery_pending"))
	}
	app.resumeRecoveredScrapePreviews()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		_, payload := previewStateJSONByTaskID(t, app.Options.DataDir, task.ID())
		if payload != nil && payload["status"] == "done" && filepathExists(filepath.Join(folder, "preview.jpg")) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !filepathExists(filepath.Join(folder, "preview.jpg")) {
		t.Fatal("startup recovery did not regenerate preview.jpg")
	}
	after, err := app.Tasks.Record(ctx, task.ID(), false)
	if err != nil || after == nil {
		t.Fatalf("record after preview resume: %v %v", after, err)
	}
	if after.Bool("preview_recovery_pending") {
		t.Fatalf("preview_recovery_pending not cleared: %v", after)
	}
	if after.Status() != tasks.TaskSucceeded || after.String("title") != "恢复测试" {
		t.Fatalf("recovered scrape result changed: status=%s title=%q", after.Status(), after.String("title"))
	}
}

func filepathExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
