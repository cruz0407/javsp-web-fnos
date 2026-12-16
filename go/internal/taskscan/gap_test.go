package taskscan

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"

	"javsp-go/internal/tasks"
)

func TestCreateGapPlanAndRunNewMovie(t *testing.T) {
	env := newTestEnv(t)
	env.seedPresets()
	movieDir, video := makeMovieDir(t, env.root, "movies", "ABC-123")
	ctx := context.Background()

	rec := env.do(http.MethodPost, "/api/tasks/plan", map[string]any{"input_directory": movieDir})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST /api/tasks/plan = %d %s", rec.Code, rec.Body.String())
	}
	body := decodeJSONMap(t, rec)
	if body["count"].(float64) != 0 || body["scan"] != false || body["plan"] != true || body["reused"] != false {
		t.Fatalf("plan response=%v", body)
	}
	task := body["tasks"].([]any)[0].(map[string]any)
	planID := task["id"].(string)
	if body["plan_id"] != planID {
		t.Fatalf("plan_id=%v want %v", body["plan_id"], planID)
	}
	if task["task_type"] != "gap" || task["name"] != "智能补漏：movies" || task["status"] != "queued" {
		t.Fatalf("gap task=%v", task)
	}
	if task["batch_id"] != planID || task["task_concurrency"].(float64) != 1 || task["source"] != "manual" {
		t.Fatalf("gap batch fields=%v", task)
	}
	if task["preset_id"] != "default" || task["preset_name"] != "默认配置" {
		t.Fatalf("gap preset=%v/%v", task["preset_id"], task["preset_name"])
	}
	if task["input_directory"] != tasks.AbsPath(movieDir) || task["input_files"] != nil || task["schedule_id"] != nil {
		t.Fatalf("gap input fields=%v", task)
	}
	plan := task["gap_plan"].(map[string]any)
	if plan["phase"] != "queued" || plan["message"] != "已排队，等待后台只读检查本地资料" {
		t.Fatalf("initial gap_plan=%v", plan)
	}
	if plan["checked"].(float64) != 0 || plan["total"].(float64) != 0 || plan["created"].(float64) != 0 {
		t.Fatalf("initial counters=%v", plan)
	}
	if items, ok := plan["items"].([]any); !ok || len(items) != 0 {
		t.Fatalf("initial items=%v", plan["items"])
	}
	logTail := task["log_tail"].([]any)
	if len(logTail) != 1 || logTail[0] != "智能计划已排队："+tasks.AbsPath(movieDir) {
		t.Fatalf("initial log_tail=%v", logTail)
	}

	// Reusing an active plan for the same scope.
	reusedRec := env.do(http.MethodPost, "/api/tasks/plan", map[string]any{"input_directory": movieDir})
	reusedBody := decodeJSONMap(t, reusedRec)
	if reusedBody["reused"] != true || reusedBody["plan_id"] != planID {
		t.Fatalf("reuse response=%v", reusedBody)
	}
	if ids := env.taskIDs(); len(ids) != 1 {
		t.Fatalf("reuse must not create a second plan: %v", ids)
	}

	// Run the plan handler.
	planTask := env.takePending()
	if err := env.manager.RunTask(ctx, planTask); err != nil {
		t.Fatalf("runGapPlan: %v", err)
	}
	record := env.record(planID)
	if record.String("status") != "succeeded" || record.String("error") != "" {
		t.Fatalf("plan status=%s error=%s", record.String("status"), record.String("error"))
	}
	plan = tasks.MapValue(record["gap_plan"])
	wantMessage := "本地缺口计划完成：检查 1 部，发现 1 项缺口；直接创建 1 个修复子任务，跳过完整片 0 部。"
	if plan["phase"] != "done" || plan["message"] != wantMessage {
		t.Fatalf("final gap_plan phase=%v message=%q", plan["phase"], plan["message"])
	}
	if plan["checked"].(float64) != 1 || plan["total"].(float64) != 1 || plan["created"].(float64) != 1 ||
		plan["skipped_active"].(float64) != 0 || plan["failed"].(float64) != 0 {
		t.Fatalf("final counters=%v", plan)
	}
	if failures, ok := plan["failures"].([]any); !ok || len(failures) != 0 {
		t.Fatalf("final failures=%v", plan["failures"])
	}
	counts := plan["counts"].(map[string]any)
	if counts["new"].(float64) != 1 {
		t.Fatalf("plan counts=%v", counts)
	}
	items := plan["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("plan items=%v", items)
	}
	item := items[0].(map[string]any)
	if item["state"] != "new" || item["submit"] != true || item["path"] != video {
		t.Fatalf("plan item=%v", item)
	}
	gapValues := item["gaps"].([]any)
	if len(gapValues) != 1 || gapValues[0] != "NFO" {
		t.Fatalf("plan item gaps=%v", gapValues)
	}
	actions := item["actions"].([]any)
	if len(actions) != 1 || actions[0] != "正常刮削" {
		t.Fatalf("plan item actions=%v", actions)
	}

	batch := tasks.MapValue(record["gap_batch"])
	if batch["total_films"].(float64) != 1 || batch["gap_total"].(float64) != 1 || batch["created_tasks"].(float64) != 1 ||
		batch["skipped_complete"].(float64) != 0 || batch["skipped_attention"].(float64) != 0 ||
		batch["skipped_active"].(float64) != 0 || batch["failed"].(float64) != 0 || batch["message"] != wantMessage {
		t.Fatalf("gap_batch=%v", batch)
	}
	gapCounts := batch["gap_counts"].(map[string]any)
	if gapCounts["NFO"].(float64) != 1 {
		t.Fatalf("gap_counts=%v", gapCounts)
	}

	logs := record.Strings("log_tail")
	if logs[len(logs)-2] != wantMessage || !strings.HasPrefix(logs[len(logs)-1], "已创建子任务：") {
		t.Fatalf("log tail=%v", logs)
	}
	if !strings.Contains(strings.Join(logs, "\n"), "开始只读检查本地 NFO、标题/简介、海报、横图、剧照与预览") {
		t.Fatalf("log tail missing start line: %v", logs)
	}

	// The child scrape task is persisted without an incremental_check and
	// owns the plan batch.
	ids := env.taskIDs()
	if len(ids) != 2 {
		t.Fatalf("task ids=%v", ids)
	}
	var child tasks.Task
	for _, id := range ids {
		if id == planID {
			continue
		}
		child = env.record(id)
	}
	if child == nil {
		t.Fatal("child task missing")
	}
	if child.String("batch_id") != planID {
		t.Fatalf("child batch_id=%q", child.String("batch_id"))
	}
	if child.Bool("incremental_check") {
		t.Fatalf("plan children must not set incremental_check: %v", child)
	}
	if child.String("config_path") == "" {
		t.Fatal("child config_path missing")
	}
	if _, err := os.Stat(child.String("config_path")); err != nil {
		t.Fatalf("child config not written: %v", err)
	}
	if env.manager.PendingCount() != 1 {
		t.Fatalf("child not enqueued: pending=%d", env.manager.PendingCount())
	}
}

func TestGapPlanPreviewChild(t *testing.T) {
	env := newTestEnv(t)
	env.seedPresets()
	movieDir, video := makeMovieDir(t, env.root, "movies", "ABC-123")
	nfo := movieDir + string(os.PathSeparator) + "movie.nfo"
	if err := os.WriteFile(nfo, []byte(testDefaultNFO), 0o644); err != nil {
		t.Fatal(err)
	}
	writePNG(t, movieDir+string(os.PathSeparator)+"poster.jpg")
	writePNG(t, movieDir+string(os.PathSeparator)+"fanart.jpg")
	makeOld(t, nfo, movieDir+string(os.PathSeparator)+"poster.jpg", movieDir+string(os.PathSeparator)+"fanart.jpg")
	ctx := context.Background()

	rec := env.do(http.MethodPost, "/api/tasks/plan", map[string]any{"input_directory": movieDir})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("plan = %d %s", rec.Code, rec.Body.String())
	}
	planID := decodeJSONMap(t, rec)["plan_id"].(string)
	if err := env.manager.RunTask(ctx, env.takePending()); err != nil {
		t.Fatalf("runGapPlan: %v", err)
	}
	record := env.record(planID)
	if record.String("status") != "succeeded" {
		t.Fatalf("status=%s error=%s", record.String("status"), record.String("error"))
	}
	plan := tasks.MapValue(record["gap_plan"])
	// Missing plot (智能跳过：NFO 缺少简介…) plus preview gap.
	if plan["message"] != "本地缺口计划完成：检查 1 部，发现 2 项缺口；直接创建 1 个修复子任务，跳过完整片 0 部。" {
		t.Fatalf("message=%q", plan["message"])
	}
	items := plan["items"].([]any)
	item := items[0].(map[string]any)
	if item["state"] != "preview" || item["submit"] != true {
		t.Fatalf("item=%v", item)
	}
	gaps := item["gaps"].([]any)
	if len(gaps) != 2 || gaps[0] != "简介" || gaps[1] != "预览" {
		t.Fatalf("gaps=%v", gaps)
	}
	var child tasks.Task
	for _, id := range env.taskIDs() {
		if id != planID {
			child = env.record(id)
		}
	}
	if child == nil || child.String("task_type") != "preview" {
		t.Fatalf("child=%v", child)
	}
	if child.String("input_directory") != video || child.Bool("preview_gap") != true {
		t.Fatalf("preview child=%v", child)
	}
	logs := child.Strings("log_tail")
	if len(logs) != 1 || !strings.HasPrefix(logs[0], "任务已排队：本地生成预览（不联网）：") {
		t.Fatalf("preview child log=%v", logs)
	}
}

func TestGapPlanCompleteMovieSkips(t *testing.T) {
	env := newTestEnv(t)
	env.seedPresets()
	movieDir, _ := makeMovieDir(t, env.root, "movies", "ABC-123")
	nfoContent := `<movie><title>Title</title><plot>Plain plot</plot><uniqueid type="num">ABC-123</uniqueid></movie>`
	nfoPath := movieDir + string(os.PathSeparator) + "movie.nfo"
	if err := os.WriteFile(nfoPath, []byte(nfoContent), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"poster.jpg", "fanart.jpg", "preview.jpg"} {
		writePNG(t, movieDir+string(os.PathSeparator)+name)
	}
	makeOld(t, nfoPath, movieDir+string(os.PathSeparator)+"poster.jpg", movieDir+string(os.PathSeparator)+"fanart.jpg", movieDir+string(os.PathSeparator)+"preview.jpg")
	ctx := context.Background()

	rec := env.do(http.MethodPost, "/api/tasks/plan", map[string]any{"input_directory": movieDir})
	planID := decodeJSONMap(t, rec)["plan_id"].(string)
	if err := env.manager.RunTask(ctx, env.takePending()); err != nil {
		t.Fatalf("runGapPlan: %v", err)
	}
	record := env.record(planID)
	plan := tasks.MapValue(record["gap_plan"])
	if record.String("status") != "succeeded" {
		t.Fatalf("status=%s error=%s", record.String("status"), record.String("error"))
	}
	if plan["message"] != "本地缺口计划完成：检查 1 部，发现 0 项缺口；直接创建 0 个修复子任务，跳过完整片 1 部。" {
		t.Fatalf("message=%q", plan["message"])
	}
	batch := tasks.MapValue(record["gap_batch"])
	if batch["created_tasks"].(float64) != 0 || batch["skipped_complete"].(float64) != 1 {
		t.Fatalf("batch=%v", batch)
	}
	if ids := env.taskIDs(); len(ids) != 1 {
		t.Fatalf("complete movie must not create children: %v", ids)
	}
}

func TestGapPlanNoEligibleFilesFails(t *testing.T) {
	env := newTestEnv(t)
	env.seedPresets()
	emptyDir := env.root + string(os.PathSeparator) + "empty"
	if err := os.MkdirAll(emptyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rec := env.do(http.MethodPost, "/api/tasks/plan", map[string]any{"input_directory": emptyDir})
	planID := decodeJSONMap(t, rec)["plan_id"].(string)
	if err := env.manager.RunTask(context.Background(), env.takePending()); err != nil {
		t.Fatalf("runGapPlan: %v", err)
	}
	record := env.record(planID)
	want := "智能计划失败：输入目录中未找到符合预设最小匹配文件大小的影片文件"
	if record.String("status") != "failed" || record.String("error") != want {
		t.Fatalf("status=%s error=%q", record.String("status"), record.String("error"))
	}
	plan := tasks.MapValue(record["gap_plan"])
	if plan["phase"] != "done" || plan["message"] != want {
		t.Fatalf("gap_plan=%v", plan)
	}
	logs := record.Strings("log_tail")
	if logs[len(logs)-1] != want {
		t.Fatalf("log tail=%v", logs)
	}
}

func TestGapPlanCancelledLeavesNoChildren(t *testing.T) {
	env := newTestEnv(t)
	env.seedPresets()
	movieDir, _ := makeMovieDir(t, env.root, "movies", "ABC-123")
	ctx := context.Background()
	rec := env.do(http.MethodPost, "/api/tasks/plan", map[string]any{"input_directory": movieDir})
	planID := decodeJSONMap(t, rec)["plan_id"].(string)
	planTask := env.takePending()
	if ok, err := env.manager.Cancel(ctx, planID); err != nil || !ok {
		t.Fatalf("cancel ok=%v err=%v", ok, err)
	}
	if err := env.manager.RunTask(ctx, planTask); err != nil {
		t.Fatalf("runGapPlan after cancel: %v", err)
	}
	record := env.record(planID)
	if record.String("status") != "cancelled" {
		t.Fatalf("status=%s", record.String("status"))
	}
	if ids := env.taskIDs(); len(ids) != 1 {
		t.Fatalf("cancelled plan must not create children: %v", ids)
	}
	plan := tasks.MapValue(record["gap_plan"])
	if plan["message"] != "已取消，未创建修复子任务" {
		t.Fatalf("cancel message=%v", plan["message"])
	}
}

func TestPlanValidation(t *testing.T) {
	env := newTestEnv(t)
	env.seedPresets()
	if rec := env.do(http.MethodPost, "/api/tasks/plan", ""); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("empty body = %d", rec.Code)
	}
	rec := env.do(http.MethodPost, "/api/tasks/plan", map[string]any{"input_directory": "/x", "input_files": []any{""}})
	if rec.Code != http.StatusBadRequest || detailField(t, rec) != "请选择目录或视频文件" {
		t.Fatalf("blank manifest = %d %s", rec.Code, rec.Body.String())
	}
}
