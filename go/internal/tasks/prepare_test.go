package tasks

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func makePrepareMovie(t *testing.T, root, name, nfo string, withImages bool) string {
	t.Helper()
	folder := filepath.Join(root, name)
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	video := filepath.Join(folder, name+".mp4")
	if err := os.WriteFile(video, bytes.Repeat([]byte("x"), 100), 0o644); err != nil {
		t.Fatal(err)
	}
	if nfo != "" {
		writeMovieText(t, filepath.Join(folder, "movie.nfo"), nfo)
	}
	if withImages {
		writeMovieImages(t, folder)
	}
	makeOld(t, video)
	if entries, err := os.ReadDir(folder); err == nil {
		old := []string{}
		for _, e := range entries {
			old = append(old, filepath.Join(folder, e.Name()))
		}
		makeOld(t, old...)
	}
	return video
}

func TestPrepareTasksReviewGuardBlocksBeforeChildren(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "state")
	media, err := OpenMediaIndex(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer media.Close()
	store, err := OpenTaskStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	media.Tasks = store
	root := t.TempDir()
	makePrepareMovie(t, root, "ABC-123", `<movie><title>Conflict</title><num>XYZ-999</num></movie>`, true)
	opts := PrepareOptions{
		InputDirectory: root, PresetID: "default", ReviewGuard: true,
		Config: map[string]any{"scanner": map[string]any{"minimum_size": "10B"}},
		Media:  media, Tasks: store,
	}
	result, err := PrepareTasks(context.Background(), opts)
	if err == nil {
		t.Fatalf("expected review_guard error, got %+v", result)
	}
	want := "强制重刮已终止：1 组影片需要人工确认（待检查）。ABC-123.mp4：NFO 影片标识与视频文件名冲突。未创建子任务。"
	if err.Error() != want {
		t.Fatalf("guard error=%q want %q", err.Error(), want)
	}
	if result != nil {
		t.Fatalf("no children may be prepared: %+v", result)
	}
	if row, _ := media.Lookup(context.Background(), filepath.Join(root, "ABC-123", "ABC-123.mp4")); row != nil {
		t.Fatal("review_guard learned media index")
	}
	// Forced scan of a new file still prepares a scrape child.
	root2 := t.TempDir()
	makePrepareMovie(t, root2, "DEF-456", "", false)
	opts.InputDirectory = root2
	result, err = PrepareTasks(context.Background(), opts)
	if err != nil {
		t.Fatalf("new file forced scan: %v", err)
	}
	if len(result.Prepared) != 1 || result.Prepared[0].String("task_type") != "" || result.Prepared[0].Bool("incremental_check") {
		t.Fatalf("prepared=%+v", result.Prepared)
	}
}

func TestPrepareTasksSkipScrapedMixAndCopyPreviewRepair(t *testing.T) {
	ctx := context.Background()
	dataDir := filepath.Join(t.TempDir(), "state")
	media, _ := OpenMediaIndex(dataDir)
	defer media.Close()
	store, _ := OpenTaskStore(dataDir)
	defer store.Close()
	media.Tasks = store
	root := t.TempDir()
	// new: no nfo
	newVideo := makePrepareMovie(t, root, "NEW-001", "", false)
	// complete + copy: NFO without plot, complete images; copywriting on.
	completeVideo := makePrepareMovie(t, root, "DEF-456", `<movie><title>Done</title><uniqueid type="num">DEF-456</uniqueid></movie>`, true)
	// review: broken NFO
	makePrepareMovie(t, root, "XYZ-789", "<movie/>", false)
	// preview: NFO with plot, images minus preview
	previewVideo := makePrepareMovie(t, root, "GHI-321", `<movie><title>Prev</title><plot>已有简介</plot><uniqueid type="num">GHI-321</uniqueid></movie>`, true)
	if err := os.Remove(filepath.Join(filepath.Dir(previewVideo), "preview.jpg")); err != nil {
		t.Fatal(err)
	}
	// repair with missing poster trusted artwork
	repairVideo := makePrepareMovie(t, root, "JKL-654", `<movie><title>Repair</title><uniqueid type="num">JKL-654</uniqueid></movie>`, true)
	if d := decideNew(media, nil, repairVideo); DecisionState(d) != "complete" {
		t.Fatalf("repair seed state=%s reason=%s", DecisionState(d), DecisionReason(d))
	}
	row, _ := media.Lookup(ctx, repairVideo)
	row["artwork"] = map[string]any{
		"cover_urls": []any{"https://example.test/cover"}, "preview_pics": []any{},
		"fanart_file": filepath.Join(filepath.Dir(repairVideo), "fanart.jpg"),
		"poster_file": filepath.Join(filepath.Dir(repairVideo), "poster.jpg"),
		"save_dir":    filepath.Dir(repairVideo),
	}
	if err := media.Save(ctx, row); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(filepath.Dir(repairVideo), "poster.jpg")); err != nil {
		t.Fatal(err)
	}
	config := map[string]any{
		"scanner":     map[string]any{"minimum_size": "10B"},
		"copywriting": map[string]any{"fetch": true, "translate": false},
	}
	var decisions []Decision
	result, err := PrepareTasks(ctx, PrepareOptions{
		InputDirectory: root, PresetID: "default", SkipScraped: true,
		Config: config, Media: media, Tasks: store,
		OnDecision: func(d Decision) { decisions = append(decisions, d) },
	})
	if err != nil {
		t.Fatalf("PrepareTasks: %v", err)
	}
	if len(decisions) != 5 {
		t.Fatalf("decisions=%d want 5", len(decisions))
	}
	counts := map[string]int{}
	for _, d := range decisions {
		counts[DecisionState(d)]++
	}
	if counts["new"] != 1 || counts["copy"] != 1 || counts["review"] != 1 || counts["preview"] != 1 || counts["repair"] != 1 {
		t.Fatalf("decision counts=%v", counts)
	}
	if len(result.Prepared) != 5 { // new scrape + paired preview, copy, preview, repair; review has no child
		t.Fatalf("prepared=%d: %+v", len(result.Prepared), result.Prepared)
	}
	byType := map[string]Task{}
	previews := []Task{}
	for _, task := range result.Prepared {
		if task.String("task_type") == "preview" {
			previews = append(previews, task)
			continue
		}
		byType[task.String("task_type")] = task
	}
	scrape := byType[""]
	if scrape == nil || !scrape.Bool("incremental_check") || len(scrape.Strings("input_files")) != 1 || scrape.Strings("input_files")[0] != newVideo {
		t.Fatalf("scrape task=%v", scrape)
	}
	// 207: the new film's missing preview.jpg also gets a paired preview child
	// that runs in parallel with the scrape child.
	var parallelPreview Task
	for _, task := range previews {
		if task.String("parallel_preview_of") != "" {
			parallelPreview = task
		}
	}
	if parallelPreview == nil || parallelPreview.String("parallel_preview_of") != scrape.ID() ||
		!parallelPreview.Bool("preview_gap") || parallelPreview.Strings("input_files")[0] != newVideo ||
		!strings.Contains(strings.Join(parallelPreview.Strings("log_tail"), "\n"), "本地生成预览（不联网）") {
		t.Fatalf("parallel preview task=%v scrape=%v", parallelPreview, scrape)
	}
	copyTask := byType["copy"]
	if copyTask == nil || copyTask.String("dvdid") != "DEF-456" || copyTask.String("nfo_file") == "" ||
		!copyTask.Bool("copywriting_enabled") || len(copyTask.Strings("input_files")) != 1 ||
		copyTask.Strings("input_files")[0] != completeVideo || !strings.Contains(strings.Join(copyTask.Strings("log_tail"), "\n"), "补抓简介") {
		t.Fatalf("copy task=%v", copyTask)
	}
	var previewTask Task
	for _, task := range previews {
		if task.String("parallel_preview_of") == "" {
			previewTask = task
		}
	}
	if previewTask == nil || !previewTask.Bool("preview_gap") || previewTask.Strings("input_files")[0] != previewVideo ||
		!strings.Contains(strings.Join(previewTask.Strings("log_tail"), "\n"), "本地生成预览（不联网）") {
		t.Fatalf("preview task=%v", previewTask)
	}
	repairTask := byType["artwork_repair"]
	if repairTask == nil || repairTask.Strings("input_files")[0] != repairVideo || repairTask["incremental_config"] == nil {
		t.Fatalf("repair task=%v", repairTask)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(repairVideo), "poster.jpg"), []byte("broken"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestPrepareTasksPlanOnlyAndAllScraped(t *testing.T) {
	ctx := context.Background()
	dataDir := filepath.Join(t.TempDir(), "state")
	media, _ := OpenMediaIndex(dataDir)
	defer media.Close()
	store, _ := OpenTaskStore(dataDir)
	defer store.Close()
	media.Tasks = store
	root := t.TempDir()
	video := makePrepareMovie(t, root, "DEF-456", `<movie><title>Done</title><plot>已有简介</plot><uniqueid type="num">DEF-456</uniqueid></movie>`, true)
	config := map[string]any{"scanner": map[string]any{"minimum_size": "10B"}}
	plan, err := PrepareTasks(ctx, PrepareOptions{
		InputDirectory: root, PresetID: "default", SkipScraped: true, PlanOnly: true,
		Config: config, Media: media, Tasks: store,
	})
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if len(plan.Prepared) != 0 || len(plan.Decisions) != 1 || DecisionState(plan.Decisions[0]) != "complete" {
		t.Fatalf("plan=%+v", plan)
	}
	// plan_only must not write media index or catalog.
	if row, _ := media.Lookup(ctx, video); row != nil {
		t.Fatal("plan_only wrote media index")
	}
	if catalog, _ := store.Catalog(ctx); len(catalog["items"].([]map[string]any)) != 0 {
		t.Fatal("plan_only wrote catalog")
	}
	// Normal smart scan with only completed film -> AllScrapedError.
	_, err = PrepareTasks(ctx, PrepareOptions{
		InputDirectory: root, PresetID: "default", SkipScraped: true,
		Config: config, Media: media, Tasks: store,
	})
	if err == nil {
		t.Fatal("expected AllScrapedError")
	}
	if !IsNoScrapeTasks(err) || !strings.Contains(err.Error(), "没有需要自动处理的影片") || !strings.Contains(err.Error(), "已完成 1") {
		t.Fatalf("all scraped error=%v", err)
	}
	// Empty directory -> NoScrapeTasksError.
	empty := t.TempDir()
	_, err = PrepareTasks(ctx, PrepareOptions{
		InputDirectory: empty, PresetID: "default", Config: config, Media: media, Tasks: store,
	})
	if err == nil || !IsNoScrapeTasks(err) {
		t.Fatalf("empty dir err=%v", err)
	}
	// Internal transaction path is rejected.
	if _, err := PrepareTasks(ctx, PrepareOptions{
		InputDirectory: filepath.Join(empty, ".javsp-txn-abc"), Config: config,
	}); err == nil || !strings.Contains(err.Error(), "整理事务/恢复目录不能作为影片输入") {
		t.Fatalf("internal path err=%v", err)
	}
}

// TestPrepareTasksPlanOnlyNewFilmWithPreviewGapCreatesNoPreviewChild keeps the
// dry-run path read-only: a new film with a missing preview.jpg reports both
// gaps in its decision but prepares no scrape or preview child and writes no
// task config.
func TestPrepareTasksPlanOnlyNewFilmWithPreviewGapCreatesNoPreviewChild(t *testing.T) {
	ctx := context.Background()
	dataDir := filepath.Join(t.TempDir(), "state")
	media, _ := OpenMediaIndex(dataDir)
	defer media.Close()
	store, _ := OpenTaskStore(dataDir)
	defer store.Close()
	media.Tasks = store
	root := t.TempDir()
	video := makePrepareMovie(t, root, "NEW-002", "", false)
	config := map[string]any{"scanner": map[string]any{"minimum_size": "10B"}}
	plan, err := PrepareTasks(ctx, PrepareOptions{
		InputDirectory: root, PresetID: "default", SkipScraped: true, PlanOnly: true,
		Config: config, Media: media, Tasks: store,
	})
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if len(plan.Prepared) != 0 {
		t.Fatalf("plan_only must not prepare children: %+v", plan.Prepared)
	}
	if len(plan.Decisions) != 1 {
		t.Fatalf("decisions=%d", len(plan.Decisions))
	}
	decision := plan.Decisions[0]
	if DecisionState(decision) != "new" || !ToBool(decision["preview_missing"]) {
		t.Fatalf("decision=%v", decision)
	}
	gaps := ToStrings(decision["gaps"])
	if len(gaps) != 2 || gaps[0] != "NFO" || gaps[1] != "预览" {
		t.Fatalf("gaps=%v", gaps)
	}
	if row, _ := media.Lookup(ctx, video); row != nil {
		t.Fatal("plan_only wrote media index")
	}
	entries, err := os.ReadDir(filepath.Join(dataDir, DirTaskConfig))
	if err == nil && len(entries) != 0 {
		t.Fatalf("plan_only wrote task configs: %v", entries)
	}
}

// TestPrepareTasksSkipScrapedCopyAndRepairGetPairedPreviewChild is the 207
// rework for the shared smart-scan / auto-scrape child builder: state=copy and
// state=repair films with a missing preview.jpg get a paired preview child
// running in parallel with the copy / artwork_repair child, linked through
// parallel_preview_of with task_concurrency = concurrency+1.
func TestPrepareTasksSkipScrapedCopyAndRepairGetPairedPreviewChild(t *testing.T) {
	ctx := context.Background()
	dataDir := filepath.Join(t.TempDir(), "state")
	media, _ := OpenMediaIndex(dataDir)
	defer media.Close()
	store, _ := OpenTaskStore(dataDir)
	defer store.Close()
	media.Tasks = store
	root := t.TempDir()
	// copy: NFO without plot, poster + fanart present, preview.jpg missing.
	copyVideo := makePrepareMovie(t, root, "CPY-001", `<movie><title>Copy</title><uniqueid type="num">CPY-001</uniqueid><actor><name>Actor A</name></actor></movie>`, false)
	writeMovieImage(t, filepath.Join(filepath.Dir(copyVideo), "poster.jpg"))
	writeMovieImage(t, filepath.Join(filepath.Dir(copyVideo), "fanart.jpg"))
	// repair: NFO with plot, trusted artwork, poster removed, preview.jpg missing.
	repairVideo := makePrepareMovie(t, root, "REP-002", `<movie><title>Repair</title><plot>已有简介</plot><uniqueid type="num">REP-002</uniqueid><actor><name>Actor A</name></actor></movie>`, false)
	repairFanart := filepath.Join(filepath.Dir(repairVideo), "fanart.jpg")
	repairPoster := filepath.Join(filepath.Dir(repairVideo), "poster.jpg")
	writeMovieImage(t, repairFanart)
	writeMovieImage(t, repairPoster)
	makeOld(t, filepath.Join(filepath.Dir(copyVideo), "poster.jpg"), filepath.Join(filepath.Dir(copyVideo), "fanart.jpg"), repairFanart, repairPoster)
	// Seed the media index record the way the production inspector learns it,
	// then attach trusted artwork and remove the poster (state=repair).
	if d := decideNew(media, nil, repairVideo); DecisionState(d) != "preview" {
		t.Fatalf("repair seed state=%s reason=%s", DecisionState(d), DecisionReason(d))
	}
	row, _ := media.Lookup(ctx, repairVideo)
	row["artwork"] = map[string]any{
		"cover_urls": []any{"https://example.test/cover"}, "preview_pics": []any{},
		"fanart_file": repairFanart, "poster_file": repairPoster,
		"save_dir": filepath.Dir(repairVideo),
	}
	if err := media.Save(ctx, row); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(repairPoster); err != nil {
		t.Fatal(err)
	}
	config := map[string]any{
		"scanner":     map[string]any{"minimum_size": "10B"},
		"copywriting": map[string]any{"fetch": true, "translate": false, "copy_crawlers": []any{"dmm"}},
	}

	// Dry-run (plan_only) stays read-only while naming the 预览 gap for both.
	plan, err := PrepareTasks(ctx, PrepareOptions{
		InputDirectory: root, PresetID: "default", SkipScraped: true, PlanOnly: true,
		Config: config, Media: media, Tasks: store,
	})
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if len(plan.Prepared) != 0 {
		t.Fatalf("plan_only must not prepare children: %+v", plan.Prepared)
	}
	states := map[string][]string{}
	for _, decision := range plan.Decisions {
		states[DecisionState(decision)] = ToStrings(decision["gaps"])
	}
	if gaps := states["copy"]; len(gaps) != 2 || gaps[0] != "简介" || gaps[1] != "预览" {
		t.Fatalf("copy gaps=%v (states=%v)", gaps, states)
	}
	if gaps := states["repair"]; len(gaps) != 2 || gaps[0] != "海报" || gaps[1] != "预览" {
		t.Fatalf("repair gaps=%v (states=%v)", gaps, states)
	}

	result, err := PrepareTasks(ctx, PrepareOptions{
		InputDirectory: root, PresetID: "default", SkipScraped: true, BatchID: "batch-207",
		Config: config, Media: media, Tasks: store,
	})
	if err != nil {
		t.Fatalf("PrepareTasks: %v", err)
	}
	if len(result.Prepared) != 4 {
		t.Fatalf("prepared=%d want 4 (copy+preview, repair+preview): %+v", len(result.Prepared), result.Prepared)
	}
	byType := map[string][]Task{}
	for _, task := range result.Prepared {
		byType[task.String("task_type")] = append(byType[task.String("task_type")], task)
	}
	if len(byType["copy"]) != 1 || len(byType["artwork_repair"]) != 1 || len(byType["preview"]) != 2 {
		t.Fatalf("child types=%v", byType)
	}
	copyTask := byType["copy"][0]
	repairTask := byType["artwork_repair"][0]
	paired := map[string]Task{}
	for _, task := range byType["preview"] {
		paired[task.String("parallel_preview_of")] = task
	}
	for _, primary := range []Task{copyTask, repairTask} {
		previewTask, ok := paired[primary.ID()]
		if !ok {
			t.Fatalf("%s has no paired preview child: %v", primary.String("task_type"), paired)
		}
		if previewTask.String("batch_id") != "batch-207" || primary.String("batch_id") != "batch-207" {
			t.Fatalf("batch mismatch: primary=%q preview=%q", primary.String("batch_id"), previewTask.String("batch_id"))
		}
		if !primary.Bool("preview_gap") || !previewTask.Bool("preview_gap") {
			t.Fatalf("preview_gap missing: primary=%v preview=%v", primary, previewTask)
		}
		want := "缺少 preview.jpg"
		if !strings.HasPrefix(previewTask.Strings("input_files")[0], filepath.Dir(root)) ||
			previewTask.String("incremental_reason") != want || previewTask.String("preview_reason") != want {
			t.Fatalf("paired preview=%v", previewTask)
		}
		if logs := previewTask.Strings("log_tail"); len(logs) != 1 || logs[0] != "任务已排队：本地生成预览（不联网）："+want {
			t.Fatalf("paired preview log=%v", logs)
		}
		if value, ok := previewTask.Int("task_concurrency"); !ok || value != 2 {
			t.Fatalf("paired preview task_concurrency=%v (%v)", value, ok)
		}
		if value, ok := primary.Int("task_concurrency"); !ok || value != 1 {
			t.Fatalf("primary %s task_concurrency=%v (%v)", primary.String("task_type"), value, ok)
		}
	}
	if paired[copyTask.ID()].Strings("input_files")[0] != copyVideo {
		t.Fatalf("copy paired preview video=%v want %s", paired[copyTask.ID()].Strings("input_files"), copyVideo)
	}
	if paired[repairTask.ID()].Strings("input_files")[0] != repairVideo {
		t.Fatalf("repair paired preview video=%v want %s", paired[repairTask.ID()].Strings("input_files"), repairVideo)
	}
}
