package taskscan

import (
	"context"
	"image/color"
	"net/http"
	"os"
	"path/filepath"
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
	// 207: a new film without NFO and without preview.jpg has two gaps and two
	// children (the scrape child plus its parallel preview child), so the gap
	// count and created_tasks agree.
	wantMessage := "本地缺口计划完成：检查 1 部，发现 2 项缺口；直接创建 2 个修复子任务，跳过完整片 0 部。"
	if plan["phase"] != "done" || plan["message"] != wantMessage {
		t.Fatalf("final gap_plan phase=%v message=%q", plan["phase"], plan["message"])
	}
	if plan["checked"].(float64) != 1 || plan["total"].(float64) != 1 || plan["created"].(float64) != 2 ||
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
	if len(gapValues) != 2 || gapValues[0] != "NFO" || gapValues[1] != "预览" {
		t.Fatalf("plan item gaps=%v", gapValues)
	}
	actions := item["actions"].([]any)
	if len(actions) != 2 || actions[0] != "正常刮削" || actions[1] != "本地生成预览（不联网）" {
		t.Fatalf("plan item actions=%v", actions)
	}

	batch := tasks.MapValue(record["gap_batch"])
	if batch["total_films"].(float64) != 1 || batch["gap_total"].(float64) != 2 || batch["created_tasks"].(float64) != 2 ||
		batch["skipped_complete"].(float64) != 0 || batch["skipped_attention"].(float64) != 0 ||
		batch["skipped_active"].(float64) != 0 || batch["failed"].(float64) != 0 || batch["message"] != wantMessage {
		t.Fatalf("gap_batch=%v", batch)
	}
	gapCounts := batch["gap_counts"].(map[string]any)
	if gapCounts["NFO"].(float64) != 1 || gapCounts["预览"].(float64) != 1 {
		t.Fatalf("gap_counts=%v", gapCounts)
	}

	logs := record.Strings("log_tail")
	if logs[len(logs)-2] != wantMessage || !strings.HasPrefix(logs[len(logs)-1], "已创建子任务：") {
		t.Fatalf("log tail=%v", logs)
	}
	if !strings.Contains(strings.Join(logs, "\n"), "开始只读检查本地 NFO、标题/简介、海报、横图、剧照与预览") {
		t.Fatalf("log tail missing start line: %v", logs)
	}

	// Two children share the plan batch: the scrape task (owns config_path) and
	// the paired preview task that runs in parallel with it.
	ids := env.taskIDs()
	if len(ids) != 3 {
		t.Fatalf("task ids=%v", ids)
	}
	var child, previewChild tasks.Task
	for _, id := range ids {
		if id == planID {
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
		t.Fatal("child scrape task missing")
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
	if previewChild == nil {
		t.Fatal("parallel preview child missing")
	}
	if previewChild.String("batch_id") != planID || previewChild.String("input_directory") != video ||
		!previewChild.Bool("preview_gap") || previewChild.String("parallel_preview_of") != child.ID() {
		t.Fatalf("preview child=%v scrape=%v", previewChild, child)
	}
	if logs := previewChild.Strings("log_tail"); len(logs) != 1 || logs[0] != "任务已排队：本地生成预览（不联网）：缺少 preview.jpg" {
		t.Fatalf("preview child log=%v", logs)
	}
	if env.manager.PendingCount() != 2 {
		t.Fatalf("children not enqueued: pending=%d", env.manager.PendingCount())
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
	nfoContent := `<movie><title>Title</title><plot>Plain plot</plot><uniqueid type="num">ABC-123</uniqueid><actor><name>Actor A</name></actor></movie>`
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

// TestGapPlanNewMovieWithExistingPreviewCreatesOnlyScrape: an existing valid
// preview.jpg removes the 预览 gap, so only the scrape child is created and no
// preview child is queued (207 existing-preview dedupe).
func TestGapPlanNewMovieWithExistingPreviewCreatesOnlyScrape(t *testing.T) {
	env := newTestEnv(t)
	env.seedPresets()
	movieDir, _ := makeMovieDir(t, env.root, "movies", "ABC-123")
	writePNG(t, movieDir+string(os.PathSeparator)+"preview.jpg")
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
	if record.String("status") != tasks.TaskSucceeded {
		t.Fatalf("status=%s error=%s", record.String("status"), record.String("error"))
	}
	plan := tasks.MapValue(record["gap_plan"])
	if plan["message"] != "本地缺口计划完成：检查 1 部，发现 1 项缺口；直接创建 1 个修复子任务，跳过完整片 0 部。" {
		t.Fatalf("message=%q", plan["message"])
	}
	item := plan["items"].([]any)[0].(map[string]any)
	gaps := item["gaps"].([]any)
	if len(gaps) != 1 || gaps[0] != "NFO" {
		t.Fatalf("gaps=%v", gaps)
	}
	actions := item["actions"].([]any)
	if len(actions) != 1 || actions[0] != "正常刮削" {
		t.Fatalf("actions=%v", actions)
	}
	ids := env.taskIDs()
	if len(ids) != 2 {
		t.Fatalf("existing preview must not add a preview child: %v", ids)
	}
	for _, id := range ids {
		if id == planID {
			continue
		}
		if child := env.record(id); child.String("task_type") == "preview" || child.Bool("preview_gap") {
			t.Fatalf("unexpected preview child: %v", child)
		}
	}
	if env.manager.PendingCount() != 1 {
		t.Fatalf("pending=%d", env.manager.PendingCount())
	}
}

// TestGapPlanNewMovieParallelPreviewIsIdempotent: while the first plan's
// scrape + preview children are active, a second plan for the same folder
// creates nothing (one in-flight preview per film, no duplicate children).
func TestGapPlanNewMovieParallelPreviewIsIdempotent(t *testing.T) {
	env := newTestEnv(t)
	env.seedPresets()
	movieDir, _ := makeMovieDir(t, env.root, "movies", "ABC-123")
	ctx := context.Background()

	firstRec := env.do(http.MethodPost, "/api/tasks/plan", map[string]any{"input_directory": movieDir})
	firstID := decodeJSONMap(t, firstRec)["plan_id"].(string)
	if err := env.manager.RunTask(ctx, env.takePending()); err != nil {
		t.Fatalf("first runGapPlan: %v", err)
	}
	if env.record(firstID).String("status") != tasks.TaskSucceeded {
		t.Fatalf("first plan failed: %s", env.record(firstID).String("error"))
	}
	idsAfterFirst := append([]string(nil), env.taskIDs()...)
	if len(idsAfterFirst) != 3 {
		t.Fatalf("first plan should create scrape + preview children: %v", idsAfterFirst)
	}

	secondRec := env.do(http.MethodPost, "/api/tasks/plan", map[string]any{"input_directory": movieDir})
	if secondRec.Code != http.StatusAccepted {
		t.Fatalf("second plan = %d %s", secondRec.Code, secondRec.Body.String())
	}
	secondID := decodeJSONMap(t, secondRec)["plan_id"].(string)
	if secondID == firstID {
		t.Fatal("completed plan must not be reused")
	}
	// The first plan's children sit ahead of the second plan in the pending
	// queue; drain them (TakePending keeps the batch reservation) until the
	// second plan task itself is taken.
	var secondTask tasks.Task
	for i := 0; i < 4 && secondTask == nil; i++ {
		taken := env.takePending()
		if taken.ID() == secondID {
			secondTask = taken
		}
	}
	if secondTask == nil {
		t.Fatal("second plan task was never pending")
	}
	if err := env.manager.RunTask(ctx, secondTask); err != nil {
		t.Fatalf("second runGapPlan: %v", err)
	}
	second := env.record(secondID)
	if second.String("status") != tasks.TaskSucceeded {
		t.Fatalf("second plan status=%s error=%s", second.String("status"), second.String("error"))
	}
	plan := tasks.MapValue(second["gap_plan"])
	if plan["created"].(float64) != 0 || plan["skipped_attention"].(float64) != 0 || plan["skipped_active"].(float64) != 1 {
		t.Fatalf("second plan counters=%v", plan)
	}
	if plan["message"] != "本地缺口计划完成：检查 1 部，发现 2 项缺口；直接创建 0 个修复子任务，跳过完整片 0 部。跳过 1 个正在处理的影片。" {
		t.Fatalf("second plan message=%q", plan["message"])
	}
	idsAfterSecond := env.taskIDs()
	if len(idsAfterSecond) != len(idsAfterFirst)+1 { // only the second plan itself
		t.Fatalf("second plan created children: %v -> %v", idsAfterFirst, idsAfterSecond)
	}
}

// TestGapPlanParallelPreviewChildIsNotBlockedByBatchConcurrency checks the
// shape of the pair created for one new film: the scrape child keeps the preset
// concurrency, the paired preview child carries parallel_preview_of pointing at
// it and the retained 207 concurrency+1 field, and both await the Manager. The
// Manager now releases the preview only after its primary task enters execution
// (tasks.TestPairedPreviewRotatesWithItsOwnFilmTask); queued films no longer
// pre-run preview extraction.
func TestGapPlanParallelPreviewChildIsNotBlockedByBatchConcurrency(t *testing.T) {
	env := newTestEnv(t)
	env.seedPresets()
	movieDir, _ := makeMovieDir(t, env.root, "movies", "ABC-123")
	ctx := context.Background()

	rec := env.do(http.MethodPost, "/api/tasks/plan", map[string]any{"input_directory": movieDir})
	planID := decodeJSONMap(t, rec)["plan_id"].(string)
	if err := env.manager.RunTask(ctx, env.takePending()); err != nil {
		t.Fatalf("runGapPlan: %v", err)
	}
	if env.record(planID).String("status") != tasks.TaskSucceeded {
		t.Fatalf("plan failed: %s", env.record(planID).String("error"))
	}
	byType := map[string]tasks.Task{}
	for _, id := range env.taskIDs() {
		if id == planID {
			continue
		}
		record := env.record(id)
		taskType := record.String("task_type")
		if taskType == "" {
			taskType = "scrape"
		}
		byType[taskType] = record
	}
	scrape, preview := byType["scrape"], byType["preview"]
	if scrape == nil || preview == nil {
		t.Fatalf("paired children missing: scrape=%v preview=%v", scrape, preview)
	}
	if value, ok := scrape.Int("task_concurrency"); !ok || value != 1 {
		t.Fatalf("scrape task_concurrency=%v (%v)", value, ok)
	}
	// Preview slot = preset concurrency + 1 so the Manager's batch cap lets the
	// preview start while its scrape task runs (tasks.TestTakePendingAllowsPairedPreviewChild).
	if value, ok := preview.Int("task_concurrency"); !ok || value != 2 {
		t.Fatalf("paired preview task_concurrency=%v (%v)", value, ok)
	}
	if preview.String("parallel_preview_of") != scrape.ID() || preview.String("batch_id") != scrape.String("batch_id") {
		t.Fatalf("preview child not paired in the plan batch: %v scrape=%v", preview, scrape)
	}
	if env.manager.PendingCount() != 2 {
		t.Fatalf("pending=%d", env.manager.PendingCount())
	}
}

// TestGapPlanCopyStateGetsParallelPreviewChild is the 207 rework for the
// owner's FC2-PPV-2526023 case: state=copy with a missing preview.jpg used to
// create only the copy child, so a failed copy left the preview ungenerated.
// Now the film gets a paired preview child that runs in parallel; the two gaps
// (简介 + 预览) match the two created children, and a second plan while both
// are active creates nothing.
func TestGapPlanCopyStateGetsParallelPreviewChild(t *testing.T) {
	env := newTestEnv(t)
	env.enableCopywritingPreset()
	movieDir, video := makeMovieDir(t, env.root, "movies", "ABC-123")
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

	rec := env.do(http.MethodPost, "/api/tasks/plan", map[string]any{"input_directory": movieDir})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("plan = %d %s", rec.Code, rec.Body.String())
	}
	firstID := decodeJSONMap(t, rec)["plan_id"].(string)
	if err := env.manager.RunTask(ctx, env.takePending()); err != nil {
		t.Fatalf("runGapPlan: %v", err)
	}
	record := env.record(firstID)
	if record.String("status") != tasks.TaskSucceeded {
		t.Fatalf("status=%s error=%s", record.String("status"), record.String("error"))
	}
	plan := tasks.MapValue(record["gap_plan"])
	if plan["message"] != "本地缺口计划完成：检查 1 部，发现 2 项缺口；直接创建 2 个修复子任务，跳过完整片 0 部。" {
		t.Fatalf("message=%q", plan["message"])
	}
	item := plan["items"].([]any)[0].(map[string]any)
	if item["state"] != "copy" {
		t.Fatalf("item=%v", item)
	}
	gaps := item["gaps"].([]any)
	if len(gaps) != 2 || gaps[0] != "简介" || gaps[1] != "预览" {
		t.Fatalf("gaps=%v", gaps)
	}
	actions := item["actions"].([]any)
	if len(actions) != 2 || !strings.HasPrefix(actions[0].(string), "补抓简介（") || actions[1] != "本地生成预览（不联网）" {
		t.Fatalf("actions=%v", actions)
	}
	batch := tasks.MapValue(record["gap_batch"])
	if batch["gap_total"].(float64) != 2 || batch["created_tasks"].(float64) != 2 ||
		batch["skipped_active"].(float64) != 0 || batch["message"] != plan["message"] {
		t.Fatalf("gap_batch=%v", batch)
	}
	gapCounts := batch["gap_counts"].(map[string]any)
	if gapCounts["简介"].(float64) != 1 || gapCounts["预览"].(float64) != 1 {
		t.Fatalf("gap_counts=%v", gapCounts)
	}

	ids := env.taskIDs()
	if len(ids) != 3 {
		t.Fatalf("task ids=%v", ids)
	}
	var copyChild, previewChild tasks.Task
	for _, id := range ids {
		if id == firstID {
			continue
		}
		child := env.record(id)
		if child.String("task_type") == "preview" {
			previewChild = child
			continue
		}
		copyChild = child
	}
	if copyChild == nil || copyChild.String("task_type") != "copy" || copyChild.String("batch_id") != firstID {
		t.Fatalf("copy child=%v", copyChild)
	}
	// The copy task keeps preview_gap as the fallback when the paired preview
	// child fails, and its own batch slot stays at the preset concurrency.
	if !copyChild.Bool("preview_gap") {
		t.Fatalf("copy child must keep preview_gap: %v", copyChild)
	}
	if value, ok := copyChild.Int("task_concurrency"); !ok || value != 1 {
		t.Fatalf("copy task_concurrency=%v (%v)", value, ok)
	}
	if previewChild == nil || previewChild.String("batch_id") != firstID ||
		previewChild.String("parallel_preview_of") != copyChild.ID() ||
		previewChild.String("input_directory") != video || !previewChild.Bool("preview_gap") {
		t.Fatalf("preview child=%v copy=%v", previewChild, copyChild)
	}
	if value, ok := previewChild.Int("task_concurrency"); !ok || value != 2 {
		t.Fatalf("paired preview task_concurrency=%v (%v)", value, ok)
	}
	if logs := previewChild.Strings("log_tail"); len(logs) != 1 || logs[0] != "任务已排队：本地生成预览（不联网）：缺少 preview.jpg" {
		t.Fatalf("preview child log=%v", logs)
	}
	if env.manager.PendingCount() != 2 {
		t.Fatalf("children not enqueued: pending=%d", env.manager.PendingCount())
	}

	// Idempotency: while the copy + preview pair is active, another plan for
	// the same folder creates no child (skipped counts the film once).
	secondRec := env.do(http.MethodPost, "/api/tasks/plan", map[string]any{"input_directory": movieDir})
	secondID := decodeJSONMap(t, secondRec)["plan_id"].(string)
	var secondTask tasks.Task
	for i := 0; i < 4 && secondTask == nil; i++ {
		taken := env.takePending()
		if taken.ID() == secondID {
			secondTask = taken
		}
	}
	if secondTask == nil {
		t.Fatal("second plan task was never pending")
	}
	if err := env.manager.RunTask(ctx, secondTask); err != nil {
		t.Fatalf("second runGapPlan: %v", err)
	}
	second := env.record(secondID)
	if second.String("status") != tasks.TaskSucceeded {
		t.Fatalf("second plan status=%s error=%s", second.String("status"), second.String("error"))
	}
	secondPlan := tasks.MapValue(second["gap_plan"])
	if secondPlan["created"].(float64) != 0 || secondPlan["skipped_active"].(float64) != 1 {
		t.Fatalf("second plan counters=%v", secondPlan)
	}
	if got := env.taskIDs(); len(got) != 4 { // plan + copy + preview + second plan only
		t.Fatalf("second plan created children: %v", got)
	}
}

// TestGapPlanRepairStateGetsParallelPreviewChild covers state=repair with a
// missing preview.jpg: the repair child and a paired preview child run in
// parallel, so a failed artwork repair no longer blocks the local preview.
func TestGapPlanRepairStateGetsParallelPreviewChild(t *testing.T) {
	env := newTestEnv(t)
	env.seedPresets()
	movieDir, video := makeMovieDir(t, env.root, "movies", "ABC-123")
	nfo := filepath.Join(movieDir, "movie.nfo")
	if err := os.WriteFile(nfo, []byte(testPlotNFO), 0o644); err != nil {
		t.Fatal(err)
	}
	fanart := filepath.Join(movieDir, "fanart.jpg")
	poster := filepath.Join(movieDir, "poster.jpg")
	writeTestJPEG(t, fanart, 640, 360, color.NRGBA{R: 90, G: 120, B: 160, A: 255})
	makeOld(t, nfo, fanart)
	seedArtworkRecord(t, env, seededMovie{folder: movieDir, video: video, nfo: nfo}, map[string]any{
		"fanart_file": fanart, "poster_file": poster, "cover_urls": []any{}, "preview_pics": []any{},
	})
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
	if record.String("status") != tasks.TaskSucceeded {
		t.Fatalf("status=%s error=%s", record.String("status"), record.String("error"))
	}
	plan := tasks.MapValue(record["gap_plan"])
	if plan["message"] != "本地缺口计划完成：检查 1 部，发现 2 项缺口；直接创建 2 个修复子任务，跳过完整片 0 部。" {
		t.Fatalf("message=%q", plan["message"])
	}
	item := plan["items"].([]any)[0].(map[string]any)
	if item["state"] != "repair" {
		t.Fatalf("item=%v", item)
	}
	gaps := item["gaps"].([]any)
	if len(gaps) != 2 || gaps[0] != "海报" || gaps[1] != "预览" {
		t.Fatalf("gaps=%v", gaps)
	}

	ids := env.taskIDs()
	if len(ids) != 3 {
		t.Fatalf("task ids=%v", ids)
	}
	var repairChild, previewChild tasks.Task
	for _, id := range ids {
		if id == planID {
			continue
		}
		child := env.record(id)
		if child.String("task_type") == "preview" {
			previewChild = child
			continue
		}
		repairChild = child
	}
	if repairChild == nil || repairChild.String("task_type") != "artwork_repair" ||
		repairChild.String("batch_id") != planID || !repairChild.Bool("preview_gap") || repairChild.Bool("copy_gap") {
		t.Fatalf("repair child=%v", repairChild)
	}
	if value, ok := repairChild.Int("task_concurrency"); !ok || value != 1 {
		t.Fatalf("repair task_concurrency=%v (%v)", value, ok)
	}
	if previewChild == nil || previewChild.String("batch_id") != planID ||
		previewChild.String("parallel_preview_of") != repairChild.ID() ||
		previewChild.String("input_directory") != video {
		t.Fatalf("preview child=%v repair=%v", previewChild, repairChild)
	}
	if value, ok := previewChild.Int("task_concurrency"); !ok || value != 2 {
		t.Fatalf("paired preview task_concurrency=%v (%v)", value, ok)
	}
	if env.manager.PendingCount() != 2 {
		t.Fatalf("pending=%d", env.manager.PendingCount())
	}
}
