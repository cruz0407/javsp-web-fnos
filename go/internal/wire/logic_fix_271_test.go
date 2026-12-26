package wire

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"javsp-go/internal/artwork"
	"javsp-go/internal/tasks"
)

func writeOldFile(t *testing.T, path string, content []byte) {
	t.Helper()
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
	stamp := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
}

// TestIncrementalRecheckWiredInProductionManager covers 271 04: the production
// Manager receives a real Classifier built from the task snapshot and refuses
// to spawn the scraper when the re-read file evidence is no longer "new".
func TestIncrementalRecheckWiredInProductionManager(t *testing.T) {
	app := newTestAppWithManager(t)
	ctx := context.Background()
	folder := t.TempDir()
	video := filepath.Join(folder, "SYNTH-999.mp4")
	writeOldFile(t, video, []byte("sample-video"))
	if err := os.WriteFile(strings.TrimSuffix(video, filepath.Ext(video))+".nfo", []byte("<broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	task := tasks.Task{
		"id": "recheck-271", "task_type": "", "status": tasks.TaskQueued,
		"incremental_check": true, "input_directory": video, "input_files": []any{video},
		"created_at": tasks.NowISO(), "log_tail": []any{"任务已排队"},
	}
	if err := app.Tasks.Upsert(ctx, task); err != nil {
		t.Fatal(err)
	}
	if err := app.Manager.RunTask(ctx, task); err != nil {
		t.Fatalf("RunTask: %v", err)
	}
	record, err := app.Tasks.Record(ctx, task.ID(), true)
	if err != nil || record == nil {
		t.Fatalf("record=%v err=%v", record, err)
	}
	if record.Status() != tasks.TaskSucceeded || record.String("error") != "" {
		t.Fatalf("status=%s error=%q", record.Status(), record.String("error"))
	}
	if record.String("incremental_outcome") != "review" {
		t.Fatalf("incremental_outcome=%q want review", record.String("incremental_outcome"))
	}
	logs := strings.Join(record.Strings("log_tail"), "\n")
	if !strings.Contains(logs, "执行前重新检查，未启动刮削：") {
		t.Fatalf("logs=%s", logs)
	}
	if strings.Contains(logs, "启动失败") {
		t.Fatalf("recheck fell through to command construction: %s", logs)
	}
}

// TestIncrementalRecheckWiredErrorAndForcedBranches covers 271 04 error
// handling and the explicit force-scan path that deliberately bypasses the
// incremental skip.
func TestIncrementalRecheckWiredErrorAndForcedBranches(t *testing.T) {
	app := newTestAppWithManager(t)
	ctx := context.Background()
	noPath := tasks.Task{
		"id": "recheck-no-path", "task_type": "", "status": tasks.TaskQueued,
		"incremental_check": true, "created_at": tasks.NowISO(), "log_tail": []any{"任务已排队"},
	}
	if err := app.Tasks.Upsert(ctx, noPath); err != nil {
		t.Fatal(err)
	}
	if err := app.Manager.RunTask(ctx, noPath); err != nil {
		t.Fatalf("RunTask error branch: %v", err)
	}
	record, err := app.Tasks.Record(ctx, noPath.ID(), false)
	if err != nil || record == nil {
		t.Fatalf("record=%v err=%v", record, err)
	}
	if record.Status() != tasks.TaskFailed || !strings.Contains(record.String("error"), "增量重查缺少输入路径") {
		t.Fatalf("error branch status=%s error=%q", record.Status(), record.String("error"))
	}

	folder := t.TempDir()
	video := filepath.Join(folder, "SYNTH-998.mp4")
	writeOldFile(t, video, []byte("sample-video"))
	if err := os.WriteFile(strings.TrimSuffix(video, filepath.Ext(video))+".nfo", []byte("<broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	forced := tasks.Task{
		"id": "forced-271", "task_type": "", "status": tasks.TaskQueued,
		"input_directory": video, "input_files": []any{video},
		"created_at": tasks.NowISO(), "log_tail": []any{"任务已排队"},
	}
	if err := app.Tasks.Upsert(ctx, forced); err != nil {
		t.Fatal(err)
	}
	if err := app.Manager.RunTask(ctx, forced); err != nil {
		t.Fatalf("RunTask forced task: %v", err)
	}
	record, err = app.Tasks.Record(ctx, forced.ID(), false)
	if err != nil || record == nil {
		t.Fatalf("forced record=%v err=%v", record, err)
	}
	if record.Status() != tasks.TaskFailed || !strings.Contains(record.String("error"), "启动失败") {
		t.Fatalf("forced task must reach the scrape command path: status=%s error=%q", record.Status(), record.String("error"))
	}
	if record.String("incremental_outcome") != "" {
		t.Fatalf("forced task must not be skipped by incremental recheck: %v", record)
	}
}

// TestPreviewRecoveryMarkerKeptWhileVideoOffline covers 271 06: an unreachable
// video during startup recovery must keep preview_recovery_pending (with a
// bounded retry/explanation) and consume it once the video is reachable.
func TestPreviewRecoveryMarkerKeptWhileVideoOffline(t *testing.T) {
	app := newPreviewHookApp(t)
	t.Cleanup(func() { artwork.ConfigureStillDecisionStore("") })
	ctx := context.Background()
	video := filepath.Join(t.TempDir(), "sample.mp4")
	task := tasks.Task{
		"id": "offline-271", "task_type": "scrape", "status": tasks.TaskSucceeded,
		"preview_recovery_pending": true, "input_directory": video, "input_files": []any{video},
		"created_at": tasks.NowISO(),
	}
	if err := app.Tasks.Upsert(ctx, task); err != nil {
		t.Fatal(err)
	}
	pending, err := app.Tasks.PendingPreviewRecovery(ctx)
	if err != nil || len(pending) != 1 {
		t.Fatalf("setup pending=%v err=%v", pending, err)
	}
	app.resumeRecoveredScrapePreviews()
	record, err := app.Tasks.Record(ctx, task.ID(), false)
	if err != nil || record == nil {
		t.Fatalf("record=%v err=%v", record, err)
	}
	if !record.Bool("preview_recovery_pending") {
		t.Fatalf("offline video cleared preview_recovery_pending: %v", record)
	}
	if attempts, _ := record.Int("preview_recovery_attempts"); attempts < 1 {
		t.Fatalf("preview_recovery_attempts=%v", record["preview_recovery_attempts"])
	}
	if message := record.String("preview_recovery_message"); !strings.Contains(message, "暂不可访问") {
		t.Fatalf("preview_recovery_message=%q", message)
	}
	if _, state := previewStateJSONByTaskID(t, app.Options.DataDir, task.ID()); state != nil {
		t.Fatalf("offline recovery must not write preview state: %v", state)
	}

	writeOldFile(t, video, []byte("sample-video"))
	app.Artwork = artwork.New(artwork.Deps{
		DataDir: app.Options.DataDir,
		Tasks:   app.Tasks,
		FFmpeg:  previewHookSuccessFFmpeg(),
	})
	app.resumeRecoveredScrapePreviews()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		record, _ = app.Tasks.Record(ctx, task.ID(), false)
		_, state := previewStateJSONByTaskID(t, app.Options.DataDir, task.ID())
		if record != nil && !record.Bool("preview_recovery_pending") &&
			state != nil && state["status"] == "done" && filepathExists(filepath.Join(filepath.Dir(video), "preview.jpg")) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if record == nil || record.Bool("preview_recovery_pending") {
		t.Fatalf("online recovery did not consume marker: %v", record)
	}
	if _, state := previewStateJSONByTaskID(t, app.Options.DataDir, task.ID()); state == nil || state["status"] != "done" {
		t.Fatalf("preview state after online recovery=%v", state)
	}
	if !filepathExists(filepath.Join(filepath.Dir(video), "preview.jpg")) {
		t.Fatal("preview.jpg was not generated after online recovery")
	}
}
