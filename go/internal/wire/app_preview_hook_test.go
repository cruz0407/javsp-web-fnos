package wire

import (
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"javsp-go/internal/artwork"
	"javsp-go/internal/contracts"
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

// TestOnTaskFinishQueuesLocalPreviewForSucceededScrape is the 207 parity check
// for tasks._queue_local_preview: a succeeded scrape queues the missing local
// preview and appends the frozen log line without touching status or result.
func TestOnTaskFinishQueuesLocalPreviewForSucceededScrape(t *testing.T) {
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
	if got := lastLog(task); got != "影片预览图已加入后台生成队列" {
		t.Fatalf("log tail=%v", tasks.ToStrings(task["log_tail"]))
	}
	if got := tasks.ToStrings(task["log_tail"]); len(got) != 2 || got[0] != "JavSP 执行完成" {
		t.Fatalf("existing log lines must be preserved: %v", got)
	}
	// The background generation fails on the stubbed toolchain; that failure
	// stays in the preview state and never reaches the scrape task.
	waitForPreviewState(t, app, "scrape-1", "failed")
	if task.String("status") != string(contracts.TaskSucceeded) || task["error"] != nil {
		t.Fatalf("background preview failure leaked into the scrape task: %v", task)
	}
}

// TestOnTaskFinishPreviewSnapshotIsolatedFromCallerMutation is the race
// regression for the async preview boundary. After onTaskFinish returns, the
// caller keeps mutating the task's top-level and nested maps/slices while the
// background preview worker reads the item snapshot. Before queueLocalPreview
// delivered an independent deep snapshot, `go test -race` reported concurrent
// map read/write (the worker reading progress/file_organizer/input_files and
// the caller appending log_tail).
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
	if got := lastLog(task); got != "影片预览图已加入后台生成队列" {
		t.Fatalf("log tail=%v", tasks.ToStrings(task["log_tail"]))
	}
	if logs := tasks.ToStrings(task["log_tail"]); len(logs) != 2 || logs[0] != "JavSP 执行完成" {
		t.Fatalf("existing log lines must be preserved: %v", logs)
	}
	if task.String("status") != string(contracts.TaskSucceeded) || task["error"] != nil {
		t.Fatalf("preview queue changed the scrape task: %v", task)
	}

	// Mutate every field the background worker reads (top-level plus nested
	// map/slice values) right after the async boundary. With a shared map the
	// race detector reports concurrent read/write; with the snapshot it is silent.
	progressOutput["save_dir"] = filepath.Join(folder, "mutated")
	organized[0] = filepath.Join(folder, "mutated.mp4")
	inputFiles[0] = filepath.Join(folder, "mutated.mp4")
	task["input_directory"] = filepath.Join(folder, "mutated.mp4")
	task["id"] = "mutated"

	// The worker still completes against the snapshot captured for the
	// original task id, and the caller keeps its own persisted log line.
	waitForPreviewState(t, app, "scrape-snapshot", "failed")
	if got := lastLog(task); got != "影片预览图已加入后台生成队列" {
		t.Fatalf("caller log tail changed: %v", tasks.ToStrings(task["log_tail"]))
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
