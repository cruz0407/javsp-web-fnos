package taskscan

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"javsp-go/internal/httpsrv"
	"javsp-go/internal/tasks"
)

func (e *testEnv) putTask(task tasks.Task) {
	e.t.Helper()
	if task["created_at"] == nil {
		task["created_at"] = tasks.NowISO()
	}
	if err := e.store.Upsert(context.Background(), task); err != nil {
		e.t.Fatal(err)
	}
}

func skippedEntry(t *testing.T, body map[string]any, index int) map[string]any {
	t.Helper()
	skipped, ok := body["skipped"].([]any)
	if !ok || len(skipped) <= index {
		t.Fatalf("skipped=%v", body["skipped"])
	}
	return skipped[index].(map[string]any)
}

func TestRetryBatchValidation(t *testing.T) {
	env := newTestEnv(t)
	if rec := env.do(http.MethodPost, "/api/tasks/retry-batch", ""); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("empty body = %d", rec.Code)
	}
	if rec := env.do(http.MethodPost, "/api/tasks/retry-batch", map[string]any{"ids": []any{}}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("empty ids = %d", rec.Code)
	}
	if rec := env.do(http.MethodPost, "/api/tasks/retry-batch", map[string]any{"ids": []any{1}}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("non-string id = %d", rec.Code)
	}
	tooMany := make([]any, 51)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("id-%d", i)
	}
	if rec := env.do(http.MethodPost, "/api/tasks/retry-batch", map[string]any{"ids": tooMany}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("51 ids = %d", rec.Code)
	}
}

func TestRetryBatchSkipReasons(t *testing.T) {
	env := newTestEnv(t)
	env.seedPresets()
	movieDir, _ := makeMovieDir(t, env.root, "movies", "ABC-123")
	env.putTask(tasks.Task{"id": "media1", "task_type": "media", "status": "failed", "input_directory": movieDir, "preset_id": "default"})
	env.putTask(tasks.Task{"id": "ok1", "status": "succeeded", "input_directory": movieDir, "preset_id": "default"})
	env.putTask(tasks.Task{"id": "img1", "status": "failed", "input_directory": movieDir, "preset_id": "default", "image_retry_running": true})
	env.putTask(tasks.Task{"id": "nopath", "status": "failed", "preset_id": "default"})
	env.putTask(tasks.Task{"id": "nopreset", "status": "failed", "input_directory": movieDir, "preset_id": "gone"})

	rec := env.do(http.MethodPost, "/api/tasks/retry-batch", map[string]any{
		"ids": []any{"missing", "media1", "ok1", "img1", "nopath", "nopreset"},
	})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("retry-batch = %d %s", rec.Code, rec.Body.String())
	}
	body := decodeJSONMap(t, rec)
	if body["count"].(float64) != 0 || body["scan"] != true {
		t.Fatalf("response=%v", body)
	}
	if tasksList, ok := body["tasks"].([]any); !ok || len(tasksList) != 0 {
		t.Fatalf("tasks=%v", body["tasks"])
	}
	wantReasons := []string{
		"记录不存在",
		"媒体库记录不可重试",
		"任务不再处于失败或停止状态",
		"正在补图或搜索封面",
		"历史记录缺少输入路径",
		"原预设已删除，请单条重试并选择可用预设",
	}
	wantIDs := []string{"missing", "media1", "ok1", "img1", "nopath", "nopreset"}
	for index, want := range wantReasons {
		entry := skippedEntry(t, body, index)
		if entry["id"] != wantIDs[index] || entry["reason"] != want {
			t.Fatalf("skipped[%d]=%v want id=%s reason=%s", index, entry, wantIDs[index], want)
		}
		if wantIDs[index] == "missing" {
			if name, exists := entry["name"]; !exists || name != nil {
				t.Fatalf("missing record name should be null, got %v (present=%v)", name, exists)
			}
		}
	}
}

func TestRetryBatchFailedScrapeCreatesScan(t *testing.T) {
	env := newTestEnv(t)
	env.seedPresets()
	movieDir, _ := makeMovieDir(t, env.root, "movies", "ABC-123")
	env.putTask(tasks.Task{
		"id": "fail1", "name": "ABC-123.mp4", "file_name": "ABC-123.mp4",
		"status": "failed", "input_directory": tasks.AbsPath(movieDir),
		"preset_id": "default", "review_guard": false,
	})

	rec := env.do(http.MethodPost, "/api/tasks/retry-batch", map[string]any{"ids": []any{"fail1"}})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("retry = %d %s", rec.Code, rec.Body.String())
	}
	body := decodeJSONMap(t, rec)
	if body["count"].(float64) != 1 || len(body["skipped"].([]any)) != 0 {
		t.Fatalf("response=%v", body)
	}
	scan := body["tasks"].([]any)[0].(map[string]any)
	if scan["task_type"] != "scan" || scan["retry_of"] != "fail1" || scan["status"] != "queued" {
		t.Fatalf("retry scan=%v", scan)
	}
	if scan["review_guard"] != false {
		t.Fatalf("review_guard=%v", scan["review_guard"])
	}
	// Original record links to the new scan submission.
	original := env.record("fail1")
	if original.String("retry_task_id") != scan["id"].(string) {
		t.Fatalf("retry_task_id=%q want %v", original.String("retry_task_id"), scan["id"])
	}

	// Retrying the same record again while the scan is queued is skipped.
	rec = env.do(http.MethodPost, "/api/tasks/retry-batch", map[string]any{"ids": []any{"fail1"}})
	body = decodeJSONMap(t, rec)
	if body["count"].(float64) != 0 {
		t.Fatalf("second retry count=%v", body["count"])
	}
	entry := skippedEntry(t, body, 0)
	if entry["reason"] != "已提交重试，请等待扫描完成" || entry["name"] != "ABC-123.mp4" {
		t.Fatalf("second retry skipped=%v", entry)
	}
}

func TestRetryBatchCopyCloneKeepsIdentity(t *testing.T) {
	env := newTestEnv(t)
	env.seedPresets()
	movieDir, _ := makeMovieDir(t, env.root, "movies", "ABC-123")
	video := filepath.Join(movieDir, "ABC-123.mp4")
	env.putTask(tasks.Task{
		"id": "copy1", "task_type": "copy", "name": "补简介：ABC-123.mp4", "file_name": "ABC-123.mp4",
		"status": "failed", "input_directory": video, "input_files": []any{video},
		"preset_id": "default", "nfo_file": filepath.Join(movieDir, "movie.nfo"),
		"dvdid": "ABC-123", "title": "Title", "error": "boom", "finished_at": "2026-01-01T00:00:00+08:00",
		"retry_task_id": "stale", "progress": map[string]any{"stages": map[string]any{}},
	})

	rec := env.do(http.MethodPost, "/api/tasks/retry-batch", map[string]any{"ids": []any{"copy1"}})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("retry copy = %d %s", rec.Code, rec.Body.String())
	}
	body := decodeJSONMap(t, rec)
	if body["count"].(float64) != 1 {
		t.Fatalf("response=%v", body)
	}
	clone := body["tasks"].([]any)[0].(map[string]any)
	cloneID := clone["id"].(string)
	if cloneID == "copy1" || clone["task_type"] != "copy" || clone["status"] != "queued" {
		t.Fatalf("clone=%v", clone)
	}
	if clone["retry_of"] != "copy1" || clone["nfo_file"] != filepath.Join(movieDir, "movie.nfo") || clone["dvdid"] != "ABC-123" {
		t.Fatalf("clone kept fields=%v", clone)
	}
	for _, removed := range []string{"error", "finished_at", "progress", "retry_task_id"} {
		if _, exists := clone[removed]; exists {
			t.Fatalf("clone must drop %s: %v", removed, clone)
		}
	}
	logs := clone["log_tail"].([]any)
	if len(logs) != 1 || logs[0] != "重试copy任务：补简介：ABC-123.mp4" {
		t.Fatalf("clone log_tail=%v", logs)
	}
	original := env.record("copy1")
	if original.String("retry_task_id") != cloneID {
		t.Fatalf("original retry_task_id=%q want %q", original.String("retry_task_id"), cloneID)
	}
	if stored := env.record(cloneID); stored.String("status") != "queued" {
		t.Fatalf("clone not persisted: %v", stored)
	}
	if env.manager.PendingCount() != 1 {
		t.Fatalf("clone not enqueued: pending=%d", env.manager.PendingCount())
	}
}

func TestRetryBatchGapCreatesNewPlan(t *testing.T) {
	env := newTestEnv(t)
	env.seedPresets()
	movieDir, _ := makeMovieDir(t, env.root, "movies", "ABC-123")
	env.putTask(tasks.Task{
		"id": "gap1", "task_type": "gap", "name": "智能补漏：movies",
		"status": "failed", "input_directory": tasks.AbsPath(movieDir),
		"preset_id": "default",
		"gap_plan":  map[string]any{"phase": "done", "message": "智能计划失败：boom"},
	})
	rec := env.do(http.MethodPost, "/api/tasks/retry-batch", map[string]any{"ids": []any{"gap1"}})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("retry gap = %d %s", rec.Code, rec.Body.String())
	}
	body := decodeJSONMap(t, rec)
	if body["count"].(float64) != 1 {
		t.Fatalf("response=%v", body)
	}
	newPlan := body["tasks"].([]any)[0].(map[string]any)
	if newPlan["task_type"] != "gap" || newPlan["status"] != "queued" {
		t.Fatalf("new plan=%v", newPlan)
	}
	original := env.record("gap1")
	if original.String("retry_task_id") != newPlan["id"].(string) {
		t.Fatalf("retry_task_id=%q", original.String("retry_task_id"))
	}
	// A second retry reuses the active plan and reports the same-scope message.
	rec = env.do(http.MethodPost, "/api/tasks/retry-batch", map[string]any{"ids": []any{"gap1"}})
	body = decodeJSONMap(t, rec)
	if body["count"].(float64) != 1 {
		// The original's retry_task_id points at a queued plan → previous queued skip.
		entry := skippedEntry(t, body, 0)
		if entry["reason"] != "已提交重试，请等待扫描完成" {
			t.Fatalf("second gap retry skip=%v", entry)
		}
	}
}

func TestRetryBatchPreviousSucceededResubmitsFailedChildren(t *testing.T) {
	env := newTestEnv(t)
	env.seedPresets()
	movieDir, _ := makeMovieDir(t, env.root, "movies", "ABC-123")
	// Original failed scan with a succeeded retry scan that produced 2 failed
	// children and 1 succeeded child.
	env.putTask(tasks.Task{
		"id": "orig1", "task_type": "scan", "status": "failed",
		"name": "扫描：movies", "file_name": "扫描：movies",
		"input_directory": tasks.AbsPath(movieDir), "preset_id": "default",
		"retry_task_id": "scan2",
	})
	env.putTask(tasks.Task{
		"id": "scan2", "task_type": "scan", "status": "succeeded",
		"input_directory": tasks.AbsPath(movieDir), "preset_id": "default", "batch_id": "scan2",
	})
	env.putTask(tasks.Task{
		"id": "child1", "status": "failed", "batch_id": "scan2",
		"input_directory": tasks.AbsPath(movieDir), "preset_id": "default",
		"name": "child one",
	})
	env.putTask(tasks.Task{
		"id": "child2", "status": "cancelled", "batch_id": "scan2",
		"input_directory": tasks.AbsPath(movieDir), "preset_id": "default",
		"name": "child two",
	})
	env.putTask(tasks.Task{
		"id": "child3", "status": "succeeded", "batch_id": "scan2",
		"input_directory": tasks.AbsPath(movieDir), "preset_id": "default",
		"name": "child three",
	})

	rec := env.do(http.MethodPost, "/api/tasks/retry-batch", map[string]any{"ids": []any{"orig1"}})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("retry = %d %s", rec.Code, rec.Body.String())
	}
	body := decodeJSONMap(t, rec)
	entry := skippedEntry(t, body, 0)
	if entry["reason"] != "上次扫描已完成，改为处理其中 2 条失败/停止影片任务" || entry["name"] != "扫描：movies" {
		t.Fatalf("resubmit notice=%v", entry)
	}
	// The first failed child became a scan submission; the second shares the
	// same scope and is reported as a reused-scan skip.
	if body["count"].(float64) != 1 {
		t.Fatalf("accepted count=%v tasks=%v", body["count"], body["tasks"])
	}
	scan := body["tasks"].([]any)[0].(map[string]any)
	if scan["task_type"] != "scan" || scan["retry_of"] != "child1" {
		t.Fatalf("accepted task=%v", scan)
	}
	skippedAll := body["skipped"].([]any)
	if len(skippedAll) != 2 {
		t.Fatalf("skipped=%v", skippedAll)
	}
	duplicate := skippedAll[1].(map[string]any)
	if !strings.HasPrefix(duplicate["reason"].(string), "相同范围已有活动扫描，未重复提交：") {
		t.Fatalf("duplicate child skip=%v", duplicate)
	}
}

func TestRetryBatchSkipsUnretriableChildren(t *testing.T) {
	env := newTestEnv(t)
	env.seedPresets()
	movieDir, _ := makeMovieDir(t, env.root, "movies", "ABC-123")
	env.putTask(tasks.Task{
		"id": "orig2", "task_type": "scan", "status": "failed",
		"input_directory": tasks.AbsPath(movieDir), "preset_id": "default",
		"retry_task_id": "scan3",
	})
	env.putTask(tasks.Task{
		"id": "scan3", "task_type": "scan", "status": "succeeded",
		"input_directory": tasks.AbsPath(movieDir), "preset_id": "default", "batch_id": "scan3",
	})
	env.putTask(tasks.Task{
		"id": "child-ok", "status": "succeeded", "batch_id": "scan3",
		"input_directory": tasks.AbsPath(movieDir), "preset_id": "default",
	})
	rec := env.do(http.MethodPost, "/api/tasks/retry-batch", map[string]any{"ids": []any{"orig2"}})
	body := decodeJSONMap(t, rec)
	if body["count"].(float64) != 0 {
		t.Fatalf("count=%v", body["count"])
	}
	entry := skippedEntry(t, body, 0)
	if entry["reason"] != "重试影片仍在处理或已完成，没有需要再次重试的失败影片" {
		t.Fatalf("skip=%v", entry)
	}
}

func TestRetryBatchLimitsAcceptedCount(t *testing.T) {
	env := newTestEnv(t)
	env.seedPresets()
	ids := make([]string, 0, 55)
	for i := 0; i < 55; i++ {
		id := fmt.Sprintf("fail-%02d", i)
		folder, _ := makeMovieDir(t, env.root, fmt.Sprintf("movie-%02d", i), "ABC-123")
		env.putTask(tasks.Task{
			"id": id, "status": "failed", "input_directory": folder,
			"preset_id": "default", "name": "movie",
		})
		ids = append(ids, id)
	}
	accepted, skipped, err := env.svc.retryBatch(context.Background(), ids)
	if err != nil {
		t.Fatal(err)
	}
	if len(accepted) != maxRetryBatch {
		t.Fatalf("accepted=%d want %d", len(accepted), maxRetryBatch)
	}
	if len(skipped) != 5 {
		t.Fatalf("skipped=%d want 5: %v", len(skipped), skipped)
	}
	entry, ok := skipped[0].(*httpsrv.OrderedMap)
	if !ok {
		t.Fatalf("skipped entry type=%T", skipped[0])
	}
	if omString(entry, "id") != "fail-50" || omString(entry, "reason") != "单次最多提交 50 条，请在失败列表分批重试" {
		t.Fatalf("limit skip entry id=%q reason=%q", omString(entry, "id"), omString(entry, "reason"))
	}
	// The server-side body limit is 50, so the handler rejects 55 up front.
	rawIDs := make([]any, 0, 55)
	for _, id := range ids {
		rawIDs = append(rawIDs, id)
	}
	if rec := env.do(http.MethodPost, "/api/tasks/retry-batch", map[string]any{"ids": rawIDs}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("55 ids via HTTP = %d", rec.Code)
	}
}

func TestReservedIDsHookBlocksRetryAndScanDedupe(t *testing.T) {
	reserved := []string{"fail-reserved", "cancel-scan"}
	env := newTestEnvWith(t, func(deps *Deps) {
		deps.ReservedIDs = func() []string { return reserved }
	})
	env.seedPresets()
	movieDir, _ := makeMovieDir(t, env.root, "movies", "ABC-123")
	env.putTask(tasks.Task{
		"id": "fail-reserved", "status": "failed", "name": "movie",
		"input_directory": tasks.AbsPath(movieDir), "preset_id": "default",
	})
	rec := env.do(http.MethodPost, "/api/tasks/retry-batch", map[string]any{"ids": []any{"fail-reserved"}})
	body := decodeJSONMap(t, rec)
	if body["count"].(float64) != 0 {
		t.Fatalf("reserved task retried: %v", body)
	}
	entry := skippedEntry(t, body, 0)
	if entry["reason"] != "任务正在停止，请等待进程退出" {
		t.Fatalf("reserved skip=%v", entry)
	}

	// A reserved cancelled scan still owns its scope: submit returns reused+stopping.
	env.putTask(tasks.Task{
		"id": "cancel-scan", "task_type": "scan", "status": "cancelled",
		"input_directory": tasks.AbsPath(movieDir), "input_files": nil,
		"preset_id": "default", "created_at": tasks.NowISO(),
	})
	rec = env.do(http.MethodPost, "/api/tasks", map[string]any{"input_directory": movieDir})
	resp := decodeJSONMap(t, rec)
	if resp["reused"] != true || resp["stopping"] != true {
		t.Fatalf("cancelled scan reuse=%v", resp)
	}
	reused := resp["tasks"].([]any)[0].(map[string]any)
	if reused["id"] != "cancel-scan" {
		t.Fatalf("reused id=%v", reused["id"])
	}
}

func TestRunScanFiltersActiveChildren(t *testing.T) {
	env := newTestEnv(t)
	env.seedPresets()
	movieDir, video := makeMovieDir(t, env.root, "movies", "ABC-123")
	// An active scrape task already owns this video path.
	env.putTask(tasks.Task{
		"id": "active-child", "status": "running", "name": "ABC-123.mp4",
		"input_directory": video, "input_files": []any{video}, "created_at": tasks.NowISO(),
	})
	rec := env.do(http.MethodPost, "/api/tasks", map[string]any{"input_directory": movieDir})
	scanID := decodeJSONMap(t, rec)["tasks"].([]any)[0].(map[string]any)["id"].(string)
	if err := env.manager.RunTask(context.Background(), env.takePending()); err != nil {
		t.Fatal(err)
	}
	record := env.record(scanID)
	if record.String("status") != "succeeded" {
		t.Fatalf("status=%s error=%s", record.String("status"), record.String("error"))
	}
	scan := tasks.MapValue(record["scan"])
	if scan["created_tasks"].(float64) != 0 || scan["skipped_active"].(float64) != 1 {
		t.Fatalf("scan counters=%v", scan)
	}
	if scan["message"] != "扫描完成，已创建 0 个处理任务（分 P 已合并），跳过 1 个已在队列中的影片；新影片 1" {
		t.Fatalf("scan message=%q", scan["message"])
	}
	// Only the active task and the scan remain; the skipped child config was discarded.
	if ids := env.taskIDs(); len(ids) != 2 {
		t.Fatalf("task ids=%v", ids)
	}
}
