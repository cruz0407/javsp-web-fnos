package taskscan

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"javsp-go/internal/tasks"
)

var nextRunPattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}[+-]\d{2}:\d{2}$`)

func TestAutoScrapeSchedulesCRUD(t *testing.T) {
	env := newTestEnv(t)
	env.seedPresets()
	movieDir, _ := makeMovieDir(t, env.root, "movies", "ABC-123")

	rec := env.do(http.MethodPost, "/api/auto-scrape-schedules", map[string]any{
		"cron": "0 2 * * *", "input_directory": movieDir,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("create = %d %s", rec.Code, rec.Body.String())
	}
	created := decodeJSONMap(t, rec)
	id := created["id"].(string)
	if len(id) != 12 {
		t.Fatalf("schedule id=%q", id)
	}
	if created["name"] != "movies" || created["enabled"] != true || created["cron"] != "0 2 * * *" {
		t.Fatalf("created=%v", created)
	}
	if created["input_directory"] != tasks.AbsPath(movieDir) || created["preset_id"] != "default" {
		t.Fatalf("created input=%v", created)
	}
	if created["last_result"] != "尚未执行" || created["last_run_key"] != "" || created["last_run_at"] != "" {
		t.Fatalf("created run fields=%v", created)
	}
	if runs, ok := created["runs"].([]any); !ok || len(runs) != 0 {
		t.Fatalf("created runs=%v", created["runs"])
	}
	next, ok := created["next_run_at"].(string)
	if !ok || !nextRunPattern.MatchString(next) {
		t.Fatalf("next_run_at=%v", created["next_run_at"])
	}
	if created["created_at"] == "" || created["updated_at"] == "" {
		t.Fatalf("timestamps=%v", created)
	}

	rec = env.do(http.MethodGet, "/api/auto-scrape-schedules", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d %s", rec.Code, rec.Body.String())
	}
	list := decodeJSONAny(t, rec).([]any)
	if len(list) != 1 || list[0].(map[string]any)["id"] != id {
		t.Fatalf("list=%v", list)
	}

	rec = env.do(http.MethodPut, "/api/auto-scrape-schedules/"+id, map[string]any{
		"name": "  夜间抓取  ", "enabled": false, "cron": "*/30 * * * *",
		"input_directory": movieDir, "preset_id": "default",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("update = %d %s", rec.Code, rec.Body.String())
	}
	updated := decodeJSONMap(t, rec)
	if updated["name"] != "夜间抓取" || updated["enabled"] != false || updated["cron"] != "*/30 * * * *" {
		t.Fatalf("updated=%v", updated)
	}
	if updated["created_at"] != created["created_at"] {
		t.Fatalf("created_at changed: %v -> %v", created["created_at"], updated["created_at"])
	}
	if updated["last_result"] != "尚未执行" {
		t.Fatalf("update lost run state: %v", updated)
	}

	if rec := env.do(http.MethodPut, "/api/auto-scrape-schedules/missing", map[string]any{
		"cron": "0 2 * * *", "input_directory": movieDir,
	}); rec.Code != http.StatusNotFound || detailField(t, rec) != "自动刮削规则不存在" {
		t.Fatalf("update missing = %d %s", rec.Code, rec.Body.String())
	}

	if rec := env.do(http.MethodDelete, "/api/auto-scrape-schedules/"+id+"/runs/nope", nil); rec.Code != http.StatusNotFound || detailField(t, rec) != "运行记录不存在" {
		t.Fatalf("delete missing run = %d %s", rec.Code, rec.Body.String())
	}

	rec = env.do(http.MethodDelete, "/api/auto-scrape-schedules/"+id, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body.String())
	}
	if body := decodeJSONMap(t, rec); body["ok"] != true {
		t.Fatalf("delete body=%v", body)
	}
	if rec := env.do(http.MethodDelete, "/api/auto-scrape-schedules/"+id, nil); rec.Code != http.StatusNotFound || detailField(t, rec) != "自动刮削规则不存在" {
		t.Fatalf("delete again = %d %s", rec.Code, rec.Body.String())
	}
	if rec := env.do(http.MethodGet, "/api/auto-scrape-schedules", nil); len(decodeJSONAny(t, rec).([]any)) != 0 {
		t.Fatalf("list after delete=%s", rec.Body.String())
	}
}

func TestAutoScrapeScheduleValidation(t *testing.T) {
	env := newTestEnv(t)
	env.seedPresets()
	movieDir, _ := makeMovieDir(t, env.root, "movies", "ABC-123")

	cases := []struct {
		body   map[string]any
		code   int
		detail string
	}{
		{map[string]any{"cron": "bogus", "input_directory": movieDir}, http.StatusBadRequest, "Cron 表达式无效，请使用标准五段格式，例如：0 2 * * *"},
		{map[string]any{"cron": "0 2 * *", "input_directory": movieDir}, http.StatusBadRequest, "Cron 表达式无效，请使用标准五段格式，例如：0 2 * * *"},
		{map[string]any{"cron": "0 2 * * *", "input_directory": filepath.Join(env.root, "missing")}, http.StatusBadRequest, "自动刮削目录不存在或不是文件夹"},
		{map[string]any{"cron": "0 2 * * *", "input_directory": movieDir, "preset_id": "gone"}, http.StatusBadRequest, "指定的刮削预设不存在"},
		{map[string]any{"input_directory": movieDir}, http.StatusUnprocessableEntity, "请求内容格式无效"},
		{map[string]any{"cron": "", "input_directory": movieDir}, http.StatusUnprocessableEntity, "请求内容格式无效"},
		{map[string]any{"cron": "0 2 * * *"}, http.StatusUnprocessableEntity, "请求内容格式无效"},
		{map[string]any{"cron": "0 2 * * *", "input_directory": movieDir, "enabled": "maybe"}, http.StatusUnprocessableEntity, "请求内容格式无效"},
		{map[string]any{"cron": "0 2 * * *", "input_directory": movieDir, "name": strings.Repeat("长", 81)}, http.StatusUnprocessableEntity, "请求内容格式无效"},
	}
	for _, tc := range cases {
		rec := env.do(http.MethodPost, "/api/auto-scrape-schedules", tc.body)
		if rec.Code != tc.code {
			t.Fatalf("body=%v code=%d want %d (%s)", tc.body, rec.Code, tc.code, rec.Body.String())
		}
		if got := detailField(t, rec); got != tc.detail {
			t.Fatalf("body=%v detail=%q want %q", tc.body, got, tc.detail)
		}
	}
}

func TestAutoScrapeScheduleManualRun(t *testing.T) {
	env := newTestEnv(t)
	env.seedPresets()
	movieDir, _ := makeMovieDir(t, env.root, "movies", "ABC-123")

	rec := env.do(http.MethodPost, "/api/auto-scrape-schedules", map[string]any{
		"cron": "0 2 * * *", "input_directory": movieDir,
	})
	created := decodeJSONMap(t, rec)
	id := created["id"].(string)

	rec = env.do(http.MethodPost, "/api/auto-scrape-schedules/"+id+"/run", nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("manual run = %d %s", rec.Code, rec.Body.String())
	}
	run := decodeJSONMap(t, rec)
	// 207: the new film gets a scrape task plus its paired preview task.
	if run["schedule_id"] != id || run["count"].(float64) != 2 || run["skipped"] != false {
		t.Fatalf("run response=%v", run)
	}
	runID, ok := run["run_id"].(string)
	if !ok || !strings.HasPrefix(runID, "manual-") || len(runID) != len("manual-")+32 {
		t.Fatalf("run_id=%v", run["run_id"])
	}
	if run["message"] != "已创建 2 个任务" {
		t.Fatalf("run message=%v", run["message"])
	}
	taskIDs := run["task_ids"].([]any)
	if len(taskIDs) != 2 {
		t.Fatalf("task_ids=%v", taskIDs)
	}
	sawPreview := false
	for _, rawID := range taskIDs {
		child := env.record(rawID.(string))
		if child.String("source") != "schedule" || child.String("schedule_id") != id {
			t.Fatalf("scheduled child source/schedule=%q/%q", child.String("source"), child.String("schedule_id"))
		}
		if child.String("batch_id") != rawID.(string) {
			t.Fatalf("scheduled child batch=%q", child.String("batch_id"))
		}
		if child.String("task_type") == "preview" {
			sawPreview = true
		}
	}
	if !sawPreview {
		t.Fatalf("scheduled new film missing its paired preview task: %v", taskIDs)
	}
	if env.manager.PendingCount() != 2 {
		t.Fatalf("children not enqueued: pending=%d", env.manager.PendingCount())
	}

	// Schedule list now reports the run with per-status counts.
	rec = env.do(http.MethodGet, "/api/auto-scrape-schedules", nil)
	list := decodeJSONAny(t, rec).([]any)
	schedule := list[0].(map[string]any)
	if schedule["last_result"] != "已创建 2 个任务" || schedule["last_run_key"] != runID {
		t.Fatalf("schedule after run=%v", schedule)
	}
	runs := schedule["runs"].([]any)
	if len(runs) != 1 {
		t.Fatalf("runs=%v", runs)
	}
	firstRun := runs[0].(map[string]any)
	if firstRun["id"] != runID || firstRun["result"] != "已创建 2 个任务" {
		t.Fatalf("run entry=%v", firstRun)
	}
	counts := firstRun["counts"].(map[string]any)
	if counts["total"].(float64) != 2 || counts["queued"].(float64) != 2 || counts["succeeded"].(float64) != 0 {
		t.Fatalf("run counts=%v", counts)
	}

	// A second manual run while the scheduled task is still active is skipped.
	rec = env.do(http.MethodPost, "/api/auto-scrape-schedules/"+id+"/run", nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("second run = %d %s", rec.Code, rec.Body.String())
	}
	second := decodeJSONMap(t, rec)
	if second["skipped"] != true || second["count"].(float64) != 0 || second["message"] != "上一次定时刮削尚未完成，已跳过本次运行" {
		t.Fatalf("second run response=%v", second)
	}
	if len(second["task_ids"].([]any)) != 0 {
		t.Fatalf("second run task_ids=%v", second["task_ids"])
	}
	secondRunID := second["run_id"].(string)

	// Deleting a stored run only removes the run entry.
	if rec := env.do(http.MethodDelete, "/api/auto-scrape-schedules/"+id+"/runs/"+secondRunID, nil); rec.Code != http.StatusOK {
		t.Fatalf("delete run = %d %s", rec.Code, rec.Body.String())
	}
	rec = env.do(http.MethodGet, "/api/auto-scrape-schedules", nil)
	schedule = decodeJSONAny(t, rec).([]any)[0].(map[string]any)
	if len(schedule["runs"].([]any)) != 1 {
		t.Fatalf("runs after delete=%v", schedule["runs"])
	}
	// The task itself is untouched.
	if stored := env.record(taskIDs[0].(string)); stored.Status() != tasks.TaskQueued {
		t.Fatalf("task changed by run delete: %s", stored.Status())
	}
}

func TestAutoScrapeScheduleRunMissing(t *testing.T) {
	env := newTestEnv(t)
	rec := env.do(http.MethodPost, "/api/auto-scrape-schedules/missing/run", nil)
	if rec.Code != http.StatusNotFound || detailField(t, rec) != "自动刮削规则不存在" {
		t.Fatalf("run missing = %d %s", rec.Code, rec.Body.String())
	}
}

func TestAutoScrapeScheduleRunEmptyDirectory(t *testing.T) {
	env := newTestEnv(t)
	env.seedPresets()
	emptyDir := filepath.Join(env.root, "empty")
	if err := os.MkdirAll(emptyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rec := env.do(http.MethodPost, "/api/auto-scrape-schedules", map[string]any{
		"cron": "0 2 * * *", "input_directory": emptyDir,
	})
	id := decodeJSONMap(t, rec)["id"].(string)
	rec = env.do(http.MethodPost, "/api/auto-scrape-schedules/"+id+"/run", nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("run = %d %s", rec.Code, rec.Body.String())
	}
	run := decodeJSONMap(t, rec)
	if run["count"].(float64) != 0 || run["skipped"] != false || run["message"] != "未发现符合条件的影片，已跳过本次运行" {
		t.Fatalf("empty run=%v", run)
	}
	rec = env.do(http.MethodGet, "/api/auto-scrape-schedules", nil)
	schedule := decodeJSONAny(t, rec).([]any)[0].(map[string]any)
	if len(schedule["runs"].([]any)) != 0 {
		t.Fatalf("empty runs must be omitted: %v", schedule["runs"])
	}
	if schedule["last_result"] != "未发现符合条件的影片，已跳过本次运行" {
		t.Fatalf("last_result=%v", schedule["last_result"])
	}
}

func TestAutoScrapeTickCreatesTasksOncePerMinute(t *testing.T) {
	env := newTestEnv(t)
	env.seedPresets()
	movieDir, _ := makeMovieDir(t, env.root, "movies", "ABC-123")
	otherDir, _ := makeMovieDir(t, env.root, "other", "DEF-456")

	rec := env.do(http.MethodPost, "/api/auto-scrape-schedules", map[string]any{
		"cron": "* * * * *", "input_directory": movieDir,
	})
	dueID := decodeJSONMap(t, rec)["id"].(string)
	rec = env.do(http.MethodPost, "/api/auto-scrape-schedules", map[string]any{
		"cron": "0 0 1 1 *", "input_directory": otherDir,
	})
	notDueID := decodeJSONMap(t, rec)["id"].(string)

	ctx := context.Background()
	if err := env.svc.AutoScrapeTick(ctx); err != nil {
		t.Fatalf("tick: %v", err)
	}
	// One scheduled new film -> scrape child + paired preview child.
	ids := env.taskIDs()
	if len(ids) != 2 {
		t.Fatalf("tasks after tick=%v", ids)
	}
	sawScrape, sawPreview := false, false
	for _, id := range ids {
		child := env.record(id)
		if child.String("source") != "schedule" || child.String("schedule_id") != dueID {
			t.Fatalf("tick child=%v", child)
		}
		switch child.String("task_type") {
		case "":
			sawScrape = true
		case "preview":
			sawPreview = true
		}
	}
	if !sawScrape || !sawPreview {
		t.Fatalf("tick children=%v (scrape=%v preview=%v)", ids, sawScrape, sawPreview)
	}

	rec = env.do(http.MethodGet, "/api/auto-scrape-schedules", nil)
	for _, item := range decodeJSONAny(t, rec).([]any) {
		schedule := item.(map[string]any)
		switch schedule["id"] {
		case dueID:
			if len(schedule["runs"].([]any)) != 1 || schedule["last_result"] != "已创建 2 个任务" {
				t.Fatalf("due schedule=%v", schedule)
			}
			if !strings.HasPrefix(schedule["last_run_key"].(string), "20") || strings.Contains(schedule["last_run_key"].(string), "manual-") {
				t.Fatalf("due last_run_key=%v", schedule["last_run_key"])
			}
		case notDueID:
			if len(schedule["runs"].([]any)) != 0 || schedule["last_run_key"] != "" {
				t.Fatalf("not-due schedule ran: %v", schedule)
			}
		}
	}

	// A second tick within the same minute claims nothing (last_run_key equal).
	if err := env.svc.AutoScrapeTick(ctx); err != nil {
		t.Fatalf("second tick: %v", err)
	}
	if ids := env.taskIDs(); len(ids) != 2 {
		t.Fatalf("second tick duplicated tasks: %v", ids)
	}
	rec = env.do(http.MethodGet, "/api/auto-scrape-schedules", nil)
	for _, item := range decodeJSONAny(t, rec).([]any) {
		schedule := item.(map[string]any)
		if schedule["id"] == dueID && len(schedule["runs"].([]any)) != 1 {
			t.Fatalf("second tick added a run: %v", schedule)
		}
	}
}

func TestDownloadAutoScrapeRuns(t *testing.T) {
	env := newTestEnv(t)
	env.putTask(tasks.Task{"id": "t-ok", "status": "succeeded", "created_at": tasks.NowISO()})
	env.putTask(tasks.Task{"id": "t-fail", "status": "failed", "created_at": tasks.NowISO()})
	env.putTask(tasks.Task{"id": "t-cancel", "status": "cancelled", "created_at": tasks.NowISO()})
	env.putTask(tasks.Task{"id": "t-run", "status": "running", "created_at": tasks.NowISO()})

	fixture := map[string]any{
		"dl-1:hash-a": map[string]any{
			"id": "dl-1:hash-a", "created_at": "2026-12-10T10:00:00+08:00",
			"downloader_id": "dl-1", "downloader_name": "qB", "rule_id": "rule-1",
			"download_name": "ABC-123", "download_path": "/downloads/a",
			"path": "/media/a", "preset_id": "default",
			"task_ids": []any{"t-ok", "t-fail"},
		},
		"dl-2:hash-b": map[string]any{
			"created_at":    "2026-12-11T10:00:00+08:00",
			"downloader_id": "dl-2", "downloader_name": "qB2", "rule_id": "rule-2",
			"download_name": "DEF-456", "download_path": "/downloads/b",
			"path": "/media/b", "preset_id": "default",
			"task_ids": []any{"t-cancel", "t-run", "t-missing"},
		},
	}
	raw, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(env.dataDir, tasks.FileAutoScrapeHistory), raw, 0o644); err != nil {
		t.Fatal(err)
	}

	rec := env.do(http.MethodGet, "/api/download-auto-scrape-runs", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("runs = %d %s", rec.Code, rec.Body.String())
	}
	runs := decodeJSONAny(t, rec).([]any)
	if len(runs) != 2 {
		t.Fatalf("runs=%v", runs)
	}
	// Sorted by created_at descending; the missing id falls back to the key.
	newest := runs[0].(map[string]any)
	if newest["id"] != "dl-2:hash-b" || newest["download_name"] != "DEF-456" {
		t.Fatalf("newest run=%v", newest)
	}
	counts := newest["counts"].(map[string]any)
	if counts["total"].(float64) != 3 || counts["failed"].(float64) != 1 || counts["running"].(float64) != 1 ||
		counts["queued"].(float64) != 0 || counts["succeeded"].(float64) != 0 {
		t.Fatalf("newest counts=%v", counts)
	}
	oldest := runs[1].(map[string]any)
	if oldest["id"] != "dl-1:hash-a" {
		t.Fatalf("oldest=%v", oldest)
	}
	oldCounts := oldest["counts"].(map[string]any)
	if oldCounts["total"].(float64) != 2 || oldCounts["succeeded"].(float64) != 1 || oldCounts["failed"].(float64) != 1 {
		t.Fatalf("oldest counts=%v", oldCounts)
	}
}

func TestDownloadAutoScrapeRunsEmpty(t *testing.T) {
	env := newTestEnv(t)
	rec := env.do(http.MethodGet, "/api/download-auto-scrape-runs", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("runs = %d %s", rec.Code, rec.Body.String())
	}
	if list, ok := decodeJSONAny(t, rec).([]any); !ok || len(list) != 0 {
		t.Fatalf("empty runs=%s", rec.Body.String())
	}
	// Malformed history file degrades to an empty list.
	if err := os.WriteFile(filepath.Join(env.dataDir, tasks.FileAutoScrapeHistory), []byte("not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec = env.do(http.MethodGet, "/api/download-auto-scrape-runs", nil)
	if rec.Code != http.StatusOK || len(decodeJSONAny(t, rec).([]any)) != 0 {
		t.Fatalf("malformed runs=%d %s", rec.Code, rec.Body.String())
	}
}

// TestAutoScrapeScheduleCopyStateCreatesParallelPreview covers the scheduled
// auto-scrape path (shared tasks.PrepareTasks child build): a state=copy film
// with a missing preview.jpg produces the copy task plus its paired preview
// task, both tagged with the schedule source.
func TestAutoScrapeScheduleCopyStateCreatesParallelPreview(t *testing.T) {
	env := newTestEnv(t)
	env.enableCopywritingPreset()
	movieDir, _ := makeMovieDir(t, env.root, "movies", "ABC-123")
	nfo := filepath.Join(movieDir, "movie.nfo")
	if err := os.WriteFile(nfo, []byte(testDefaultNFO), 0o644); err != nil {
		t.Fatal(err)
	}
	poster := filepath.Join(movieDir, "poster.jpg")
	fanart := filepath.Join(movieDir, "fanart.jpg")
	writePNG(t, poster)
	writePNG(t, fanart)
	makeOld(t, nfo, poster, fanart)

	rec := env.do(http.MethodPost, "/api/auto-scrape-schedules", map[string]any{
		"cron": "0 2 * * *", "input_directory": movieDir,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("create = %d %s", rec.Code, rec.Body.String())
	}
	id := decodeJSONMap(t, rec)["id"].(string)
	rec = env.do(http.MethodPost, "/api/auto-scrape-schedules/"+id+"/run", nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("manual run = %d %s", rec.Code, rec.Body.String())
	}
	run := decodeJSONMap(t, rec)
	if run["count"].(float64) != 2 || run["message"] != "已创建 2 个任务" {
		t.Fatalf("run response=%v", run)
	}
	taskIDs := run["task_ids"].([]any)
	if len(taskIDs) != 2 {
		t.Fatalf("task_ids=%v", taskIDs)
	}
	var copyChild, previewChild tasks.Task
	for _, rawID := range taskIDs {
		child := env.record(rawID.(string))
		if child.String("source") != "schedule" || child.String("schedule_id") != id {
			t.Fatalf("scheduled child source/schedule=%q/%q", child.String("source"), child.String("schedule_id"))
		}
		if child.String("task_type") == "preview" {
			previewChild = child
			continue
		}
		copyChild = child
	}
	if copyChild == nil || copyChild.String("task_type") != "copy" {
		t.Fatalf("copy child=%v", copyChild)
	}
	if previewChild == nil || previewChild.String("parallel_preview_of") != copyChild.ID() || !previewChild.Bool("preview_gap") {
		t.Fatalf("paired preview child=%v (copy=%v)", previewChild, copyChild)
	}
	if value, ok := previewChild.Int("task_concurrency"); !ok || value != 2 {
		t.Fatalf("paired preview task_concurrency=%v (%v)", value, ok)
	}
	if env.manager.PendingCount() != 2 {
		t.Fatalf("children not enqueued: pending=%d", env.manager.PendingCount())
	}
}
