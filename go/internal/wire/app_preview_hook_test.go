package wire

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"javsp-go/internal/artwork"
	"javsp-go/internal/contracts"
	"javsp-go/internal/imaging"
	"javsp-go/internal/tasks"
)

// newPreviewHookApp boots the app with a deterministic local preview backend:
// ffmpeg/ffprobe are reported missing, so a queued background generation fails
// fast (log-only, exactly like a broken toolchain on a real host).
func newPreviewHookApp(t *testing.T) *App {
	t.Helper()
	app := newTestApp(t)
	app.Artwork = artwork.New(artwork.Deps{
		DataDir: app.Options.DataDir,
		Tasks:   app.Tasks,
		FFmpeg: artwork.NewFFmpeg(artwork.FFmpegDeps{
			LookPath: func(name string) (string, error) { return "", errors.New(name + " missing") },
			Run: func(context.Context, string, []string, float64) (artwork.CommandResult, error) {
				return artwork.CommandResult{ExitCode: 1}, nil
			},
		}),
	})
	return app
}

func writeTestPreviewJPEG(t *testing.T, path string) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 16, 12))
	for x := 0; x < 16; x++ {
		for y := 0; y < 12; y++ {
			img.Set(x, y, color.RGBA{R: 20, G: 30, B: 40, A: 255})
		}
	}
	if err := png.Encode(file, img); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

// previewHookSuccessFFmpeg is a deterministic fake ffprobe/ffmpeg so OnFinish's
// synchronous preview step can be tested end to end.
func previewHookSuccessFFmpeg() *artwork.FFmpeg {
	runner := artwork.CommandRunner(func(ctx context.Context, name string, args []string, timeout float64) (artwork.CommandResult, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "-show_entries"):
			meta := `{"format":{"filename":"/movies/ABC-123.mp4","size":"1048576","duration":"60.0"},` +
				`"streams":[{"codec_type":"video","codec_name":"h264","width":1920,"height":1080,"r_frame_rate":"30000/1001","duration":"60.0"},` +
				`{"codec_type":"audio","codec_name":"aac"}]}`
			return artwork.CommandResult{ExitCode: 0, Stdout: []byte(meta)}, nil
		case strings.Contains(joined, "-hwaccels"):
			return artwork.CommandResult{ExitCode: 0, Stdout: []byte("Hardware acceleration methods:\nvaapi\n")}, nil
		case strings.Contains(joined, "-init_hw_device"):
			return artwork.CommandResult{ExitCode: 1, Stderr: []byte("Device creation failed: -19\n")}, nil
		case strings.Contains(joined, "-version"):
			return artwork.CommandResult{ExitCode: 0, Stdout: []byte("ffmpeg version 6.1\n")}, nil
		}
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
		return artwork.CommandResult{ExitCode: 0}, nil
	})
	ff := artwork.NewFFmpeg(artwork.FFmpegDeps{
		Env:      func(string) string { return "" },
		LookPath: func(name string) (string, error) { return "/usr/bin/" + name, nil },
		Run:      runner,
		Glob:     func(pattern string) []string { matches, _ := filepath.Glob(pattern); return matches },
		Access:   func(string) bool { return false },
		Platform: "linux",
		OSName:   "linux",
	})
	none := "none"
	_ = ff.SetMode(&none)
	return ff
}

// TestOnTaskFinishGeneratesPreviewBeforeReturnAndReconcilesHistoricalChild
// proves the 257 single-task semantics: the preview is produced synchronously
// inside the scrape task (preview.jpg exists when OnFinish returns, log says
// generated), and an old failed paired preview child is marked reconciled while
// keeping its original status/error audit.
func TestOnTaskFinishGeneratesPreviewBeforeReturnAndReconcilesHistoricalChild(t *testing.T) {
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
	paired := tasks.Task{
		"id": "old-paired-preview", "task_type": "preview", "status": string(contracts.TaskFailed),
		"input_directory": video, "input_files": []any{video},
		"parallel_preview_of": "scrape-sync-preview", "error": "无法读取视频信息：文件不可解码",
		"created_at": tasks.NowISO(),
	}
	if err := app.Tasks.Upsert(ctx, paired); err != nil {
		t.Fatal(err)
	}
	task := scrapeTaskWithVideo("scrape-sync-preview", video)
	app.onTaskFinish(task)
	if got := lastLog(task); !strings.HasPrefix(got, "本地预览图已生成：") {
		t.Fatalf("preview must finish synchronously before OnFinish returns: %v", tasks.ToStrings(task["log_tail"]))
	}
	if !tasks.ValidateImage(filepath.Join(folder, "preview.jpg")) {
		t.Fatalf("preview.jpg missing when OnFinish returned: %v", tasks.ToStrings(task["log_tail"]))
	}
	if task.String("status") != string(contracts.TaskSucceeded) || task["error"] != nil {
		t.Fatalf("preview step changed scrape status: %v", task)
	}
	reconciled, err := app.Tasks.Record(ctx, "old-paired-preview", false)
	if err != nil || reconciled == nil {
		t.Fatalf("reconciled record: %v %v", reconciled, err)
	}
	if reconciled.Status() != tasks.TaskFailed || reconciled.String("error") != "无法读取视频信息：文件不可解码" {
		t.Fatalf("reconciliation must not forge success or erase the audit: %v", reconciled)
	}
	if reconciled.String("preview_reconciled_by") != "scrape-sync-preview" {
		t.Fatalf("historical paired child not reconciled: %v", reconciled)
	}
}

// scrapeTaskWithVideo mirrors the task dict the A2 Python worker hands to
// OnFinish: succeeded scrape task with input_files and a final log tail.
func scrapeTaskWithVideo(id, video string) tasks.Task {
	return tasks.Task{
		"id": id, "task_type": "scrape", "status": string(contracts.TaskSucceeded),
		"input_directory": video, "input_files": []any{video},
		"error": nil, "return_code": 0,
		"log_tail": []any{"JavSP 执行完成"},
	}
}

func lastLog(task tasks.Task) string {
	logs := tasks.ToStrings(task["log_tail"])
	if len(logs) == 0 {
		return ""
	}
	return logs[len(logs)-1]
}

// TestOnTaskFinishRunsLocalPreviewInsideSucceededScrape is the 257 check:
// OnFinish runs the missing preview synchronously inside the scrape task before
// the manager persists its terminal status, appending honest log lines without
// touching status or result. The stubbed toolchain fails the preview, which is
// reported in the task log/preview state and never as a separate preview task.
func TestOnTaskFinishRunsLocalPreviewInsideSucceededScrape(t *testing.T) {
	app := newPreviewHookApp(t)
	folder := t.TempDir()
	video := filepath.Join(folder, "ABC-123.mp4")
	if err := os.WriteFile(video, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}

	task := scrapeTaskWithVideo("scrape-1", video)
	app.onTaskFinish(task)
	if task.String("status") != string(contracts.TaskSucceeded) {
		t.Fatalf("preview queue changed the scrape status: %q", task.String("status"))
	}
	if task["error"] != nil {
		t.Fatalf("preview queue changed the scrape error: %v", task["error"])
	}
	if progress := task["progress"]; progress != nil {
		t.Fatalf("preview queue must not rewrite progress: %v", progress)
	}
	if got := lastLog(task); !strings.HasPrefix(got, "影片预览图生成失败：") {
		t.Fatalf("log tail=%v", tasks.ToStrings(task["log_tail"]))
	}
	if got := tasks.ToStrings(task["log_tail"]); len(got) != 2 || got[0] != "JavSP 执行完成" {
		t.Fatalf("existing log lines must be preserved: %v", got)
	}
	// The preview step completed (failed on the stubbed toolchain) before
	// OnFinish returned; that failure stays in the preview state/log and never
	// changes the scrape status or error.
	waitForPreviewState(t, app, "scrape-1", "failed")
	if task.String("status") != string(contracts.TaskSucceeded) || task["error"] != nil {
		t.Fatalf("preview failure leaked into the scrape task: %v", task)
	}
}

// TestOnTaskFinishPreviewSnapshotIsolatedFromCallerMutation keeps the item
// snapshot boundary honest now that the preview step is synchronous: the task
// record still owns its own map/nested values after OnFinish returns and a
// later caller mutation cannot alter the preview state or log lines.
func TestOnTaskFinishPreviewSnapshotIsolatedFromCallerMutation(t *testing.T) {
	app := newPreviewHookApp(t)
	folder := t.TempDir()
	video := filepath.Join(folder, "ABC-123.mp4")
	if err := os.WriteFile(video, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	task := scrapeTaskWithVideo("scrape-snapshot", video)
	progressOutput := map[string]any{"save_dir": folder}
	task["progress"] = map[string]any{"output": progressOutput}
	organized := []any{video}
	task["file_organizer"] = map[string]any{"organized_files": organized}
	inputFiles := []any{video}
	task["input_files"] = inputFiles

	app.onTaskFinish(task)
	if got := lastLog(task); !strings.HasPrefix(got, "影片预览图生成失败：") {
		t.Fatalf("log tail=%v", tasks.ToStrings(task["log_tail"]))
	}
	logsBefore := append([]string(nil), tasks.ToStrings(task["log_tail"])...)
	if len(logsBefore) != 2 || logsBefore[0] != "JavSP 执行完成" {
		t.Fatalf("existing log lines must be preserved: %v", logsBefore)
	}
	if task.String("status") != string(contracts.TaskSucceeded) || task["error"] != nil {
		t.Fatalf("preview step changed the scrape task: %v", task)
	}

	// Mutate every field the preview step reads (top-level plus nested
	// map/slice values) after OnFinish returns: the task log/state stay intact.
	progressOutput["save_dir"] = filepath.Join(folder, "mutated")
	organized[0] = filepath.Join(folder, "mutated.mp4")
	inputFiles[0] = filepath.Join(folder, "mutated.mp4")
	task["input_directory"] = filepath.Join(folder, "mutated.mp4")
	task["id"] = "mutated"

	// The preview state belongs to the original task id and the caller keeps
	// its own log lines; later mutation does not rewrite the preview state.
	waitForPreviewState(t, app, "scrape-snapshot", "failed")
	if got := tasks.ToStrings(task["log_tail"]); len(got) != len(logsBefore) || got[len(got)-1] != logsBefore[len(logsBefore)-1] {
		t.Fatalf("caller log tail changed: %v", got)
	}
	if task.String("id") != "mutated" {
		t.Fatalf("caller task map must stay caller-owned: %v", task["id"])
	}
}

// TestOnTaskFinishSkipsExistingPreview keeps an already generated preview.jpg
// from being queued again (and reports the skip as one log line).
func TestOnTaskFinishSkipsExistingPreview(t *testing.T) {
	app := newPreviewHookApp(t)
	folder := t.TempDir()
	video := filepath.Join(folder, "ABC-123.mp4")
	if err := os.WriteFile(video, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeTestPreviewJPEG(t, filepath.Join(folder, "preview.jpg"))

	task := scrapeTaskWithVideo("scrape-existing", video)
	app.onTaskFinish(task)
	if got := lastLog(task); got != "预览图已存在，跳过生成" {
		t.Fatalf("log tail=%v", tasks.ToStrings(task["log_tail"]))
	}
	if task.String("status") != string(contracts.TaskSucceeded) || task["error"] != nil {
		t.Fatalf("skip changed the scrape task: %v", task)
	}
}

// TestOnTaskFinishSkipsPreviewHookForNonScrapeAndUnfinishedTasks covers the
// task_type/status gates: failed, cancelled, failed-with-error, preview/copy
// and gap-plan tasks never touch the preview queue.
func TestOnTaskFinishSkipsPreviewHookForNonScrapeAndUnfinishedTasks(t *testing.T) {
	app := newPreviewHookApp(t)
	folder := t.TempDir()
	video := filepath.Join(folder, "ABC-123.mp4")
	if err := os.WriteFile(video, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []tasks.Task{
		{"id": "failed", "task_type": "scrape", "status": string(contracts.TaskFailed), "error": "boom", "input_files": []any{video}, "log_tail": []any{"失败"}},
		{"id": "cancelled", "task_type": "scrape", "status": string(contracts.TaskCancelled), "input_files": []any{video}, "log_tail": []any{"已停止"}},
		{"id": "copy", "task_type": "copy", "status": string(contracts.TaskSucceeded), "input_files": []any{video}, "log_tail": []any{"补抓完成"}},
		{"id": "preview", "task_type": "preview", "status": string(contracts.TaskSucceeded), "input_files": []any{video}, "log_tail": []any{"本地预览图已生成"}},
		{"id": "gap", "task_type": "gap", "status": string(contracts.TaskSucceeded), "input_directory": folder, "log_tail": []any{"本地缺口计划完成"}},
	}
	for _, task := range cases {
		before := append([]string(nil), tasks.ToStrings(task["log_tail"])...)
		status := task.String("status")
		errValue := task["error"]
		app.onTaskFinish(task)
		if after := tasks.ToStrings(task["log_tail"]); len(after) != len(before) || after[len(after)-1] != before[len(before)-1] {
			t.Fatalf("%s: log_tail changed: %v -> %v", task.ID(), before, after)
		}
		if task.String("status") != status || task["error"] != errValue {
			t.Fatalf("%s: task changed: %v", task.ID(), task)
		}
	}
}

// TestOnTaskFinishMissingVideoLogsSkipOnly covers a succeeded scrape whose
// video moved away: one log line, no queue, no status change.
func TestOnTaskFinishMissingVideoLogsSkipOnly(t *testing.T) {
	app := newPreviewHookApp(t)
	video := filepath.Join(t.TempDir(), "gone", "ABC-123.mp4")
	task := scrapeTaskWithVideo("scrape-missing", video)
	app.onTaskFinish(task)
	if got := lastLog(task); got != "预览图未生成：未找到本地视频文件" {
		t.Fatalf("log tail=%v", tasks.ToStrings(task["log_tail"]))
	}
	if task.String("status") != string(contracts.TaskSucceeded) || task["error"] != nil {
		t.Fatalf("missing video changed the scrape task: %v", task)
	}
}

// waitForPreviewState polls the persisted local_preview state for taskID until
// its status matches want (the background generation finished).
func waitForPreviewState(t *testing.T, app *App, taskID, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		root := filepath.Join(app.Options.DataDir, "preview-cache", "state")
		entries, _ := os.ReadDir(root)
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(root, entry.Name()))
			if err != nil {
				continue
			}
			text := string(raw)
			if strings.Contains(text, `"task_id": "`+taskID+`"`) && strings.Contains(text, `"status": "`+want+`"`) {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("preview state for %s never reached %q", taskID, want)
}
