package taskscan

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"javsp-go/internal/tasks"
)

type planGolden struct {
	ScopeCases []struct {
		Files []string `json:"files"`
		Dir   *string  `json:"dir"`
		Kind  string   `json:"kind"`
		Val   any      `json:"val"`
	} `json:"scope_cases"`
	Identifiers []struct {
		In  string `json:"in"`
		Out string `json:"out"`
		Err string `json:"err"`
	} `json:"identifiers"`
	CopyCodes []struct {
		NFO  string `json:"nfo"`
		Name string `json:"name"`
		Out  string `json:"out"`
	} `json:"copy_codes"`
	BlobSHAs []struct {
		Content string `json:"content"`
		SHA     string `json:"sha"`
	} `json:"blob_shas"`
	Decisions       []map[string]any `json:"decisions"`
	PlanItems3      any              `json:"plan_items_3"`
	PlanSummary     any              `json:"plan_summary"`
	GapPayload      any              `json:"gap_payload"`
	GapPayloadClean any              `json:"gap_payload_clean"`
	CronCases       []struct {
		Cron string `json:"cron"`
		From string `json:"from"`
		Next string `json:"next"`
	} `json:"cron_cases"`
}

func loadGolden(t *testing.T) planGolden {
	t.Helper()
	var golden planGolden
	if err := json.Unmarshal(readTestdata(t, "plan_golden.json"), &golden); err != nil {
		t.Fatal(err)
	}
	return golden
}

func normaliseJSON(t *testing.T, value any) any {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestScopeKeyMatchesPythonGolden(t *testing.T) {
	golden := loadGolden(t)
	for _, tc := range golden.ScopeCases {
		inputDirectory := ""
		if tc.Dir != nil {
			inputDirectory = *tc.Dir
		}
		got := scopeKeyOf(tc.Files, inputDirectory)
		kind, _, _ := strings.Cut(got, ":")
		if kind != tc.Kind {
			t.Fatalf("scope kind for files=%v dir=%q = %q, want %q", tc.Files, inputDirectory, kind, tc.Kind)
		}
		switch tc.Kind {
		case "files":
			keys := make([]string, 0, len(tc.Files))
			set := map[string]bool{}
			for _, p := range tc.Files {
				set[tasks.PathKey(p)] = true
			}
			for key := range set {
				keys = append(keys, key)
			}
			sortStrings(keys)
			if want := "files:" + strings.Join(keys, "\x00"); got != want {
				t.Fatalf("scope for files=%v = %q, want %q", tc.Files, got, want)
			}
		case "path":
			source := inputDirectory
			if len(tc.Files) == 1 {
				source = tc.Files[0]
			}
			if want := "path:" + tasks.PathKey(source); got != want {
				t.Fatalf("path scope for %q = %q, want %q", source, got, want)
			}
		}
	}
}

func TestIdentifierAndCopyCodeMatchPythonGolden(t *testing.T) {
	golden := loadGolden(t)
	for _, tc := range golden.Identifiers {
		out, ok := validateIdentifier(tc.In)
		if tc.Err != "" {
			if ok {
				t.Fatalf("identifier %q accepted as %q, want error %q", tc.In, out, tc.Err)
			}
			if tc.Err != "番号格式无效，请核对并修正，例如 ABC-123" {
				t.Fatalf("unexpected python error golden %q", tc.Err)
			}
			continue
		}
		if !ok || out != tc.Out {
			t.Fatalf("identifier %q = %q ok=%v, want %q", tc.In, out, ok, tc.Out)
		}
	}
	for _, tc := range golden.CopyCodes {
		if got := tasks.CopyCodeFor(tc.NFO, tc.Name); got != tc.Out {
			t.Fatalf("CopyCodeFor(%q, %q) = %q, want %q", tc.NFO, tc.Name, got, tc.Out)
		}
	}
}

func TestGitObjectIDMatchesPythonGolden(t *testing.T) {
	golden := loadGolden(t)
	for _, tc := range golden.BlobSHAs {
		if got := gitObjectID([]byte(tc.Content)); got != tc.SHA {
			t.Fatalf("gitObjectID(%q) = %q, want %q", tc.Content, got, tc.SHA)
		}
	}
	// Streaming write across the 64-byte block boundary must match one-shot.
	large := strings.Repeat("abcdefghij", 20) // 200 bytes
	want := gitObjectID([]byte(large))
	h := newGitObjectHash()
	h.Write([]byte("blob " + "200" + "\x00"))
	for i := 0; i < len(large); i += 7 {
		end := i + 7
		if end > len(large) {
			end = len(large)
		}
		h.Write([]byte(large[i:end]))
	}
	got := hexString(h.Sum())
	if got != want {
		t.Fatalf("streaming git object id = %q, want %q", got, want)
	}
}

func TestPlanHelpersMatchPythonGolden(t *testing.T) {
	golden := loadGolden(t)
	decisions := make([]tasks.Decision, 0, len(golden.Decisions))
	for _, item := range golden.Decisions {
		decisions = append(decisions, tasks.Decision(item))
	}
	items := planItems(decisions)
	if len(items) > 3 {
		items = items[:3]
	}
	if got, want := normaliseJSON(t, items), normaliseJSON(t, golden.PlanItems3); !reflect.DeepEqual(got, want) {
		t.Fatalf("planItems mismatch\n got=%v\nwant=%v", got, want)
	}
	summary := planSummaryMap(decisions)
	if got, want := normaliseJSON(t, summary), normaliseJSON(t, golden.PlanSummary); !reflect.DeepEqual(got, want) {
		t.Fatalf("planSummary mismatch\n got=%v\nwant=%v", got, want)
	}
	failures := []map[string]any{{"name": "BAD-1.mp4", "reason": "影片文件已不可访问，请重新检查"}}
	payload, _ := gapBatchPayload(decisions, 2, 1, failures)
	if got, want := normaliseJSON(t, payload), normaliseJSON(t, golden.GapPayload); !reflect.DeepEqual(got, want) {
		t.Fatalf("gapBatchPayload mismatch\n got=%v\nwant=%v", got, want)
	}
	clean, _ := gapBatchPayload([]tasks.Decision{decisions[2]}, 0, 0, nil)
	if got, want := normaliseJSON(t, clean), normaliseJSON(t, golden.GapPayloadClean); !reflect.DeepEqual(got, want) {
		t.Fatalf("gapBatchPayload(clean) mismatch\n got=%v\nwant=%v", got, want)
	}
}

func TestScheduleNextRunMatchesPythonGolden(t *testing.T) {
	golden := loadGolden(t)
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Skipf("tzdata unavailable: %v", err)
	}
	for _, tc := range golden.CronCases {
		base, parseErr := time.Parse(time.RFC3339, tc.From)
		if parseErr != nil {
			t.Fatal(parseErr)
		}
		got := tasks.CronNextISO(tc.Cron, base.In(loc), loc)
		if got == nil || *got != tc.Next {
			t.Fatalf("CronNextISO(%q, %q) = %v, want %q", tc.Cron, tc.From, got, tc.Next)
		}
	}
}

func TestSubmitScanTaskPayloadAndReuse(t *testing.T) {
	env := newTestEnv(t)
	movieDir, _ := makeMovieDir(t, env.root, "movies", "ABC-123")

	rec := env.do(http.MethodPost, "/api/tasks", map[string]any{"input_directory": movieDir})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST /api/tasks = %d %s", rec.Code, rec.Body.String())
	}
	resp := decodeJSONMap(t, rec)
	if resp["count"].(float64) != 1 || resp["scan"] != true || resp["reused"] != false || resp["stopping"] != false {
		t.Fatalf("submit response=%v", resp)
	}
	tasksList := resp["tasks"].([]any)
	if len(tasksList) != 1 {
		t.Fatalf("tasks=%v", tasksList)
	}
	created := tasksList[0].(map[string]any)
	absDir := tasks.AbsPath(movieDir)
	if created["task_type"] != "scan" {
		t.Fatalf("task_type=%v", created["task_type"])
	}
	if created["name"] != "扫描：movies" || created["file_name"] != "扫描：movies" {
		t.Fatalf("name=%v file_name=%v", created["name"], created["file_name"])
	}
	if created["input_directory"] != absDir {
		t.Fatalf("input_directory=%v want %v", created["input_directory"], absDir)
	}
	if created["input_files"] != nil {
		t.Fatalf("input_files=%v", created["input_files"])
	}
	if created["preset_id"] != "default" || created["preset_name"] != "default" || created["source"] != "manual" {
		t.Fatalf("preset/source fields=%v", created)
	}
	if created["skip_scraped"] != true || created["review_guard"] != true || created["status"] != "queued" {
		t.Fatalf("flags=%v", created)
	}
	if created["batch_id"] != created["id"] || created["task_concurrency"].(float64) != 1 || created["size_bytes"].(float64) != 0 {
		t.Fatalf("batch fields=%v", created)
	}
	if created["started_at"] != nil || created["finished_at"] != nil || created["error"] != nil || created["retry_of"] != nil {
		t.Fatalf("nullable fields=%v", created)
	}
	scan := created["scan"].(map[string]any)
	if scan["discovered_files"].(float64) != 0 || scan["created_tasks"].(float64) != 0 ||
		scan["message"] != "等待后台扫描；挂载盘响应较慢时请勿重复提交" {
		t.Fatalf("scan state=%v", scan)
	}
	stored := env.record(created["id"].(string))
	if stored.String("status") != "queued" || len(stored.Strings("log_tail")) != 1 ||
		stored.Strings("log_tail")[0] != "已接收扫描请求，等待后台读取目录或所选文件" {
		t.Fatalf("stored scan task=%v", stored)
	}

	// A second submission for the same directory reuses the queued scan.
	rec = env.do(http.MethodPost, "/api/tasks", map[string]any{"input_directory": movieDir})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("reuse POST = %d %s", rec.Code, rec.Body.String())
	}
	reused := decodeJSONMap(t, rec)
	if reused["reused"] != true || reused["stopping"] != false {
		t.Fatalf("reuse response=%v", reused)
	}
	reusedTask := reused["tasks"].([]any)[0].(map[string]any)
	if reusedTask["id"] != created["id"] {
		t.Fatalf("reused id=%v want %v", reusedTask["id"], created["id"])
	}
	if ids := env.taskIDs(); len(ids) != 1 {
		t.Fatalf("expected one scan task, got %v", ids)
	}

	// Explicit input_files manifest uses the selected-file name and keeps the list.
	manifestDir, manifestVideo := makeMovieDir(t, env.root, "other", "DEF-456")
	rec = env.do(http.MethodPost, "/api/tasks", map[string]any{
		"input_directory": manifestDir, "input_files": []any{manifestVideo}, "skip_scraped": false,
	})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("manifest POST = %d %s", rec.Code, rec.Body.String())
	}
	manifestTask := decodeJSONMap(t, rec)["tasks"].([]any)[0].(map[string]any)
	if manifestTask["name"] != "扫描：1 个所选文件" {
		t.Fatalf("manifest name=%v", manifestTask["name"])
	}
	files := manifestTask["input_files"].([]any)
	if len(files) != 1 || files[0] != tasks.AbsPath(manifestVideo) {
		t.Fatalf("manifest input_files=%v", files)
	}
	if manifestTask["skip_scraped"] != false {
		t.Fatalf("manifest skip_scraped=%v", manifestTask["skip_scraped"])
	}
}

func TestSubmitScanValidation(t *testing.T) {
	env := newTestEnv(t)

	// Empty body -> 422 (Pydantic required field).
	if rec := env.do(http.MethodPost, "/api/tasks", ""); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("empty body = %d", rec.Code)
	}
	if rec := env.do(http.MethodPost, "/api/tasks", map[string]any{"input_directory": ""}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("empty input_directory = %d", rec.Code)
	}
	if rec := env.do(http.MethodPost, "/api/tasks", map[string]any{"input_directory": "/x", "input_files": []any{}}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("empty input_files = %d", rec.Code)
	}
	if rec := env.do(http.MethodPost, "/api/tasks", map[string]any{"input_directory": "/x", "input_files": []any{1}}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("non-string input_files = %d", rec.Code)
	}
	if rec := env.do(http.MethodPost, "/api/tasks", map[string]any{"input_directory": "/x", "skip_scraped": "maybe"}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad bool = %d", rec.Code)
	}
	// Blank manifest entry passes Pydantic and is rejected by submit_scan.
	rec := env.do(http.MethodPost, "/api/tasks", map[string]any{"input_directory": "/x", "input_files": []any{"  "}})
	if rec.Code != http.StatusBadRequest || detailField(t, rec) != "请选择目录或视频文件" {
		t.Fatalf("blank manifest = %d %s", rec.Code, rec.Body.String())
	}
}

func TestStartTaskBackfillValidation(t *testing.T) {
	env := newTestEnv(t)
	movieDir, movie := makeMovieDir(t, env.root, "movies", "ABC-123")

	// Missing title -> 400 with the Python message.
	rec := env.do(http.MethodPost, "/api/tasks", map[string]any{
		"input_directory": movie, "backfill": map[string]any{"dvdid": "ABC-123"},
	})
	if rec.Code != http.StatusBadRequest || detailField(t, rec) != "请补全标题并选择一个 NAS 上的视频文件" {
		t.Fatalf("backfill no title = %d %s", rec.Code, rec.Body.String())
	}
	// A directory is not a video file.
	rec = env.do(http.MethodPost, "/api/tasks", map[string]any{
		"input_directory": movieDir, "backfill": map[string]any{"dvdid": "ABC-123", "title": "Title"},
	})
	if rec.Code != http.StatusBadRequest || detailField(t, rec) != "请补全标题并选择一个 NAS 上的视频文件" {
		t.Fatalf("backfill dir = %d %s", rec.Code, rec.Body.String())
	}
	// Invalid identifier -> 422 (Pydantic validator).
	rec = env.do(http.MethodPost, "/api/tasks", map[string]any{
		"input_directory": movie, "backfill": map[string]any{"dvdid": "123", "title": "Title"},
	})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("backfill bad dvdid = %d %s", rec.Code, rec.Body.String())
	}
	// Unknown backfill key -> 422 (extra='forbid').
	rec = env.do(http.MethodPost, "/api/tasks", map[string]any{
		"input_directory": movie,
		"backfill":        map[string]any{"dvdid": "abc-123", "title": "Title", "extra": "x"},
	})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("backfill extra key = %d %s", rec.Code, rec.Body.String())
	}
	// Bad cover host -> 422.
	rec = env.do(http.MethodPost, "/api/tasks", map[string]any{
		"input_directory": movie,
		"backfill":        map[string]any{"dvdid": "abc-123", "title": "Title", "cover": "https://example.test/c.jpg"},
	})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("backfill bad cover = %d %s", rec.Code, rec.Body.String())
	}
	// Valid backfill: skip_scraped forced off, model_dump attached to the task.
	rec = env.do(http.MethodPost, "/api/tasks", map[string]any{
		"input_directory": movie,
		"backfill": map[string]any{
			"dvdid": " abc-123 ", "title": " Title ", "actress": []any{" Actress "},
			"genre": []any{"Drama"}, "cover": "https://c01.javdb.com/abc.jpg",
		},
	})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("valid backfill = %d %s", rec.Code, rec.Body.String())
	}
	body := decodeJSONMap(t, rec)
	created := body["tasks"].([]any)[0].(map[string]any)
	if created["skip_scraped"] != false {
		t.Fatalf("backfill skip_scraped=%v", created["skip_scraped"])
	}
	backfill := created["backfill"].(map[string]any)
	if backfill["dvdid"] != "ABC-123" || backfill["title"] != "Title" ||
		backfill["cover"] != "https://c01.javdb.com/abc.jpg" {
		t.Fatalf("backfill=%v", backfill)
	}
	actress := backfill["actress"].([]any)
	if len(actress) != 1 || actress[0] != "Actress" {
		t.Fatalf("backfill actress=%v", actress)
	}

	// POST /api/tasks/plan rejects backfill.
	rec = env.do(http.MethodPost, "/api/tasks/plan", map[string]any{
		"input_directory": movie, "backfill": map[string]any{"dvdid": "ABC-123", "title": "T"},
	})
	if rec.Code != http.StatusBadRequest || detailField(t, rec) != "资料回填不适用智能计划" {
		t.Fatalf("plan backfill = %d %s", rec.Code, rec.Body.String())
	}
}

func TestRunScanCreatesChildTask(t *testing.T) {
	env := newTestEnv(t)
	movieDir, video := makeMovieDir(t, env.root, "movies", "ABC-123")
	ctx := context.Background()

	rec := env.do(http.MethodPost, "/api/tasks", map[string]any{"input_directory": movieDir})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("submit = %d %s", rec.Code, rec.Body.String())
	}
	scanID := decodeJSONMap(t, rec)["tasks"].([]any)[0].(map[string]any)["id"].(string)
	scanTask := env.takePending()
	if err := env.manager.RunTask(ctx, scanTask); err != nil {
		t.Fatalf("runScan: %v", err)
	}
	record := env.record(scanID)
	if record.String("status") != "succeeded" {
		t.Fatalf("scan status=%s error=%s", record.String("status"), record.String("error"))
	}
	if record.String("finished_at") == "" || record.String("started_at") == "" {
		t.Fatalf("scan timestamps missing: %v", record)
	}
	scan := tasks.MapValue(record["scan"])
	// 207: the new film gets two children (scrape + paired preview), while the
	// discovered file is still counted once.
	if scan["created_tasks"].(float64) != 2 || scan["discovered_files"].(float64) != 1 || scan["decisions_total"].(float64) != 1 {
		t.Fatalf("scan counters=%v", scan)
	}
	if scan["message"] != "扫描完成，已创建 2 个处理任务（分 P 已合并），跳过 0 个已在队列中的影片；新影片 1" {
		t.Fatalf("scan message=%q", scan["message"])
	}
	counts := scan["incremental_counts"].(map[string]any)
	if counts["new"].(float64) != 1 {
		t.Fatalf("incremental_counts=%v", counts)
	}
	decisions := scan["decisions"].([]any)
	if len(decisions) != 1 {
		t.Fatalf("decisions=%v", decisions)
	}
	decision := decisions[0].(map[string]any)
	if decision["state"] != "new" || decision["path"] != video || decision["label"] != "新影片" {
		t.Fatalf("decision=%v", decision)
	}
	availability := scan["availability_counts"].(map[string]any)
	for _, field := range []string{"nfo", "title", "plot", "poster", "fanart", "stills", "preview", "subtitles"} {
		if _, ok := availability[field]; !ok {
			t.Fatalf("availability_counts missing %s: %v", field, availability)
		}
	}
	nfoCounts := availability["nfo"].(map[string]any)
	if nfoCounts["missing"].(float64) != 1 {
		t.Fatalf("nfo availability=%v", nfoCounts)
	}

	// Child scrape task persisted with the scan batch and an incremental check,
	// plus the paired preview child running in parallel with it.
	ids := env.taskIDs()
	if len(ids) != 3 {
		t.Fatalf("task ids=%v", ids)
	}
	var child, previewChild tasks.Task
	for _, id := range ids {
		if id == scanID {
			continue
		}
		record := env.record(id)
		if record.String("task_type") == "preview" {
			previewChild = record
			continue
		}
		child = record
	}
	if child == nil {
		t.Fatal("child scrape task not persisted")
	}
	if child.String("batch_id") != scanID || child.Bool("incremental_check") != true {
		t.Fatalf("child batch/incremental=%v", child)
	}
	if child.String("task_type") != "" {
		t.Fatalf("scrape child task_type=%q", child.String("task_type"))
	}
	configPath := child.String("config_path")
	if configPath == "" {
		t.Fatal("child missing config_path")
	}
	if _, err := os.Stat(configPath); err != nil {
		t.Fatalf("child config not written: %v", err)
	}
	if child.String("preset_name") != "默认配置" {
		t.Fatalf("child preset_name=%q", child.String("preset_name"))
	}
	if previewChild == nil || previewChild.String("batch_id") != scanID ||
		previewChild.String("parallel_preview_of") != child.ID() || !previewChild.Bool("preview_gap") {
		t.Fatalf("parallel preview child=%v", previewChild)
	}
	if env.manager.PendingCount() != 2 {
		t.Fatalf("children not enqueued: pending=%d", env.manager.PendingCount())
	}
}

func TestRunScanAllScrapedSucceedsWithZeroChildren(t *testing.T) {
	env := newTestEnv(t)
	movieDir, _ := makeMovieDir(t, env.root, "movies", "ABC-123")
	writeCompleteMovie(t, movieDir)
	ctx := context.Background()

	rec := env.do(http.MethodPost, "/api/tasks", map[string]any{"input_directory": movieDir})
	scanID := decodeJSONMap(t, rec)["tasks"].([]any)[0].(map[string]any)["id"].(string)
	scanTask := env.takePending()
	if err := env.manager.RunTask(ctx, scanTask); err != nil {
		t.Fatalf("runScan: %v", err)
	}
	record := env.record(scanID)
	if record.String("status") != "succeeded" || record.String("error") != "" {
		t.Fatalf("all-scraped status=%s error=%s", record.String("status"), record.String("error"))
	}
	scan := tasks.MapValue(record["scan"])
	if scan["created_tasks"].(float64) != 0 {
		t.Fatalf("created_tasks=%v", scan["created_tasks"])
	}
	message := scan["message"].(string)
	if !strings.HasPrefix(message, "智能检查完成，没有需要自动处理的影片：") ||
		!strings.HasSuffix(message, "。待检查项请查看原因；不会自动覆盖。") || !strings.Contains(message, "已完成 1") {
		t.Fatalf("all-scraped message=%q", message)
	}
	if ids := env.taskIDs(); len(ids) != 1 {
		t.Fatalf("no children expected, got %v", ids)
	}
}

func TestRunScanNoEligibleFiles(t *testing.T) {
	env := newTestEnv(t)
	emptyDir := filepath.Join(env.root, "empty")
	if err := os.MkdirAll(emptyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rec := env.do(http.MethodPost, "/api/tasks", map[string]any{"input_directory": emptyDir})
	scanID := decodeJSONMap(t, rec)["tasks"].([]any)[0].(map[string]any)["id"].(string)
	scanTask := env.takePending()
	if err := env.manager.RunTask(context.Background(), scanTask); err != nil {
		t.Fatalf("runScan: %v", err)
	}
	record := env.record(scanID)
	want := "扫描失败：输入目录中未找到符合预设最小匹配文件大小的影片文件"
	if record.String("status") != "failed" || record.String("error") != want {
		t.Fatalf("status=%s error=%q", record.String("status"), record.String("error"))
	}
	scan := tasks.MapValue(record["scan"])
	if scan["message"] != want {
		t.Fatalf("message=%q", scan["message"])
	}
	if scan["created_tasks"].(float64) != 0 {
		t.Fatalf("created_tasks=%v", scan["created_tasks"])
	}
	logs := record.Strings("log_tail")
	if logs[len(logs)-1] != want || logs[0] != "已接收扫描请求，等待后台读取目录或所选文件" {
		t.Fatalf("log tail=%v", logs)
	}
}

func TestRunScanCancelledLeavesStateAlone(t *testing.T) {
	env := newTestEnv(t)
	movieDir, _ := makeMovieDir(t, env.root, "movies", "ABC-123")
	ctx := context.Background()
	rec := env.do(http.MethodPost, "/api/tasks", map[string]any{"input_directory": movieDir})
	scanID := decodeJSONMap(t, rec)["tasks"].([]any)[0].(map[string]any)["id"].(string)
	scanTask := env.takePending()
	// Cancel through the manager like POST /api/tasks/{id}/cancel.
	if ok, err := env.manager.Cancel(ctx, scanID); err != nil || !ok {
		t.Fatalf("cancel ok=%v err=%v", ok, err)
	}
	if err := env.manager.RunTask(ctx, scanTask); err != nil {
		t.Fatalf("runScan after cancel: %v", err)
	}
	record := env.record(scanID)
	if record.String("status") != "cancelled" {
		t.Fatalf("cancelled scan status=%s", record.String("status"))
	}
	if ids := env.taskIDs(); len(ids) != 1 {
		t.Fatalf("cancelled scan must not create children: %v", ids)
	}
}

func TestRunScanBackfillAttachesMetadata(t *testing.T) {
	env := newTestEnv(t)
	_, video := makeMovieDir(t, env.root, "movies", "ABC-123")
	ctx := context.Background()
	rec := env.do(http.MethodPost, "/api/tasks", map[string]any{
		"input_directory": video,
		"skip_scraped":    true,
		"backfill":        map[string]any{"dvdid": "ABC-123", "title": "Backfilled"},
	})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("submit backfill = %d %s", rec.Code, rec.Body.String())
	}
	scanTask := env.takePending()
	if err := env.manager.RunTask(ctx, scanTask); err != nil {
		t.Fatalf("runScan backfill: %v", err)
	}
	ids := env.taskIDs()
	if len(ids) != 2 {
		t.Fatalf("expected scan+child, got %v", ids)
	}
	found := false
	for _, id := range ids {
		child := env.record(id)
		if child.String("task_type") == "scan" {
			continue
		}
		backfill := tasks.MapValue(child["backfill"])
		if backfill == nil || backfill["dvdid"] != "ABC-123" || backfill["title"] != "Backfilled" {
			t.Fatalf("child backfill=%v", child["backfill"])
		}
		found = true
	}
	if !found {
		t.Fatal("no backfill child created")
	}
}

// scanCacheRows reads the (scope, signature) pairs of media_index.scan_cache.
func scanCacheRows(t *testing.T, env *testEnv) map[string]string {
	t.Helper()
	index := env.svc.mediaIndex()
	if index == nil {
		t.Fatal("media_index.db was not opened")
	}
	query, err := index.DB().Query("SELECT scope, signature FROM scan_cache")
	if err != nil {
		t.Fatal(err)
	}
	defer query.Close()
	out := map[string]string{}
	for query.Next() {
		var scope, signature string
		if err := query.Scan(&scope, &signature); err != nil {
			t.Fatal(err)
		}
		out[scope] = signature
	}
	if err := query.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// catalogFilmIDs lists the durable library_films ids (the library the overview
// and detail routes read).
func catalogFilmIDs(t *testing.T, env *testEnv) []string {
	t.Helper()
	rows, err := env.store.DB().Query("SELECT id FROM library_films ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return ids
}

// TestRescanAfterScanCacheInvalidationKeepsLibrary is the 189·P14 CI gate in
// NAS shape: the input directory is a media root with one folder per film
// (video + NFO + poster/fanart/preview + extrafanart stills, like /video on
// the NAS), the durable catalog holds the indexed- discovery records a scan
// writes, and scan_cache holds the per-directory "complete" decisions.
//
// The gate: once a film folder (and its NFO) changes ctime/mtime, the cached
// verdict is invalidated and the rescan recomputes it. The library must stay
// non-empty, the film record must still be readable, and the refreshed verdict
// must be cached again under the new directory signature.
func TestRescanAfterScanCacheInvalidationKeepsLibrary(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	media := filepath.Join(env.root, "video")
	folder, video := makeMovieDir(t, media, "ABC-123", "ABC-123")
	writeCompleteMovie(t, folder)
	stillDir := filepath.Join(folder, "extrafanart")
	if err := os.MkdirAll(stillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	still := filepath.Join(stillDir, "1.png")
	writePNG(t, still)
	makeOld(t, still)

	runScan := func() {
		t.Helper()
		rec := env.do(http.MethodPost, "/api/tasks", map[string]any{"input_directory": media})
		if rec.Code != http.StatusAccepted {
			t.Fatalf("submit = %d %s", rec.Code, rec.Body.String())
		}
		scanID := decodeJSONMap(t, rec)["tasks"].([]any)[0].(map[string]any)["id"].(string)
		scanTask := env.takePending()
		if err := env.manager.RunTask(ctx, scanTask); err != nil {
			t.Fatalf("runScan: %v", err)
		}
		record := env.record(scanID)
		if record.String("status") != "succeeded" {
			t.Fatalf("scan status=%s error=%s", record.String("status"), record.String("error"))
		}
	}

	// First scan: the complete film is cached and indexed into the library.
	runScan()
	filmID := tasks.DiscoveryID(video)
	if ids := catalogFilmIDs(t, env); len(ids) != 1 || ids[0] != filmID {
		t.Fatalf("library after first scan = %v, want [%s]", ids, filmID)
	}
	before := scanCacheRows(t, env)
	if len(before) != 1 {
		t.Fatalf("scan_cache rows after first scan = %v, want 1", before)
	}
	var scope, signature string
	for key, value := range before {
		scope, signature = key, value
	}

	// Directory ctime/mtime move (a file written and removed inside the film
	// folder) plus an NFO touch: the cached directory signature expires.
	probe := filepath.Join(folder, ".p14-probe")
	if err := os.WriteFile(probe, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(probe); err != nil {
		t.Fatal(err)
	}
	touched := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(filepath.Join(folder, "movie.nfo"), touched, touched); err != nil {
		t.Fatal(err)
	}

	// Rescan: the verdict is recomputed (never served from the stale row) and
	// the library is still non-empty.
	runScan()
	if ids := catalogFilmIDs(t, env); len(ids) != 1 || ids[0] != filmID {
		t.Fatalf("library after rescan = %v, want [%s] (empty library is the NAS regression)", ids, filmID)
	}
	if detail, _ := env.store.CatalogDetail(ctx, filmID); detail == nil {
		t.Fatalf("detail record %s disappeared after rescan", filmID)
	}
	after := scanCacheRows(t, env)
	if len(after) != 1 {
		t.Fatalf("scan_cache rows after rescan = %v, want 1", after)
	}
	if after[scope] == signature {
		t.Fatalf("scan_cache signature did not refresh after the directory change: %s", signature)
	}
	if after[scope] == "" {
		t.Fatalf("scan_cache scope %s lost its decision", scope)
	}
	// A second rescan with the directory unchanged hits the refreshed row and
	// keeps the library intact (the cache gain P12/P13 shipped).
	runScan()
	if ids := catalogFilmIDs(t, env); len(ids) != 1 || ids[0] != filmID {
		t.Fatalf("library after warm rescan = %v, want [%s]", ids, filmID)
	}
	if stable := scanCacheRows(t, env); stable[scope] != after[scope] {
		t.Fatalf("warm rescan rewrote a matching scan_cache row: %v", stable)
	}
}

// TestRunScanCopyStateCreatesParallelPreviewChild is the 207 rework on the
// skip_scraped smart-scan path: a state=copy film with a missing preview.jpg
// gets the copy child plus its paired preview child (209-style pair), both
// counted as created tasks while the discovered file is counted once.
func TestRunScanCopyStateCreatesParallelPreviewChild(t *testing.T) {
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
	ctx := context.Background()

	rec := env.do(http.MethodPost, "/api/tasks", map[string]any{"input_directory": movieDir})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("submit = %d %s", rec.Code, rec.Body.String())
	}
	scanID := decodeJSONMap(t, rec)["tasks"].([]any)[0].(map[string]any)["id"].(string)
	if err := env.manager.RunTask(ctx, env.takePending()); err != nil {
		t.Fatalf("runScan: %v", err)
	}
	record := env.record(scanID)
	if record.String("status") != tasks.TaskSucceeded {
		t.Fatalf("scan status=%s error=%s", record.String("status"), record.String("error"))
	}
	scan := tasks.MapValue(record["scan"])
	if scan["created_tasks"].(float64) != 2 || scan["discovered_files"].(float64) != 1 || scan["decisions_total"].(float64) != 1 {
		t.Fatalf("scan counters=%v", scan)
	}
	if scan["message"] != "扫描完成，已创建 2 个处理任务（分 P 已合并），跳过 0 个已在队列中的影片；补简介 1" {
		t.Fatalf("scan message=%q", scan["message"])
	}
	decision := scan["decisions"].([]any)[0].(map[string]any)
	if decision["state"] != "copy" {
		t.Fatalf("decision=%v", decision)
	}
	gaps := decision["gaps"].([]any)
	if len(gaps) != 2 || gaps[0] != "简介" || gaps[1] != "预览" {
		t.Fatalf("decision gaps=%v", gaps)
	}
	gapCounts := scan["gap_counts"].(map[string]any)
	if gapCounts["简介"].(float64) != 1 || gapCounts["预览"].(float64) != 1 {
		t.Fatalf("scan gap_counts=%v", gapCounts)
	}

	var copyChild, previewChild tasks.Task
	for _, id := range env.taskIDs() {
		if id == scanID {
			continue
		}
		child := env.record(id)
		if child.String("task_type") == "preview" {
			previewChild = child
			continue
		}
		copyChild = child
	}
	if copyChild == nil || copyChild.String("task_type") != "copy" || copyChild.String("batch_id") != scanID {
		t.Fatalf("copy child=%v", copyChild)
	}
	if previewChild == nil || previewChild.String("batch_id") != scanID ||
		previewChild.String("parallel_preview_of") != copyChild.ID() || !previewChild.Bool("preview_gap") {
		t.Fatalf("paired preview child=%v (copy=%v)", previewChild, copyChild)
	}
	if value, ok := previewChild.Int("task_concurrency"); !ok || value != 2 {
		t.Fatalf("paired preview task_concurrency=%v (%v)", value, ok)
	}
	if env.manager.PendingCount() != 2 {
		t.Fatalf("children not enqueued: pending=%d", env.manager.PendingCount())
	}
}
