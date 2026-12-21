package taskscan

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"javsp-go/internal/tasks"
)

// actorGapNFO has no <actor> tag; every other field must survive the backfill.
const actorGapNFO = `<movie>
  <title>Title</title>
  <plot>Plain plot</plot>
  <originaltitle>Original</originaltitle>
  <director>Director</director>
  <studio>Studio</studio>
  <premiered>2026-01-02</premiered>
  <set><name>SER</name></set>
  <uniqueid type="num" default="true">ABC-123</uniqueid>
  <tag>KeepTag</tag>
</movie>`

func actorBackfillTask(id string, movie seededMovie, dvdid string, extra map[string]any) tasks.Task {
	task := tasks.Task{
		"id": id, "task_type": "actor_backfill", "name": "补演员：" + filepath.Base(movie.video),
		"file_name": filepath.Base(movie.video), "size_bytes": 0,
		"input_directory": movie.video, "input_files": []any{movie.video},
		"status": tasks.TaskQueued, "created_at": tasks.NowISO(),
		"source": "manual", "batch_id": nil, "task_concurrency": 1,
		"preset_id": "default", "preset_name": "默认配置",
		"network": map[string]any{}, "nfo_file": movie.nfo, "dvdid": dvdid,
		"title": "Title", "library_id": "", "actor_crawlers": []any{"javdbfix"},
		"preview_gap": false,
		"log_tail":    []any{"任务已排队：补录缺失演员 " + filepath.Base(movie.video) + "：javdbfix"},
	}
	for key, value := range extra {
		task[key] = value
	}
	return task
}

// actorSidecarStub returns a runner that prints the encoded result (or the raw
// output, when raw is not empty) behind the real marker prefix.
func actorSidecarStub(t *testing.T, payload map[string]any) (actorSidecarRunner, *string) {
	t.Helper()
	var seen string
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	runner := func(ctx context.Context, request string, env []string) (string, error) {
		seen = request
		return "noise line\nJAVSP_WEB_ACTOR_TASK " + string(encoded) + "\n", nil
	}
	return runner, &seen
}

func actorFilledPayload(source string, names ...string) map[string]any {
	actress := make([]any, len(names))
	for i, name := range names {
		actress[i] = name
	}
	return map[string]any{
		"ok": true, "error": "", "status": "", "error_type": "",
		"source": source, "source_url": "https://example.test/movie",
		"source_version": map[string]any{"choice": "built_in", "short_sha256": "abcdef123456"},
		"actress":        actress,
		"attempts": []any{map[string]any{
			"source": source, "label": source, "status": "success", "result": "success",
			"reason": "", "suggestion": "", "version": map[string]any{"choice": "built_in"},
		}},
	}
}

// TestGapPlanCreatesActorBackfillChild drives the real smart-scrape entry
// (POST /api/tasks/plan -> gap plan) for a complete film whose NFO has no
// actors and checks the created child + plan summary.
func TestGapPlanCreatesActorBackfillChild(t *testing.T) {
	env := newTestEnv(t)
	env.seedPresets()
	movieDir, video := makeMovieDir(t, env.root, "movies", "ABC-123")
	nfo := filepath.Join(movieDir, "movie.nfo")
	if err := os.WriteFile(nfo, []byte(actorGapNFO), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"poster.jpg", "fanart.jpg", "preview.jpg"} {
		writePNG(t, filepath.Join(movieDir, name))
	}
	makeOld(t, nfo, filepath.Join(movieDir, "poster.jpg"), filepath.Join(movieDir, "fanart.jpg"), filepath.Join(movieDir, "preview.jpg"))
	ctx := context.Background()

	rec := env.do("POST", "/api/tasks/plan", map[string]any{"input_directory": movieDir})
	if rec.Code != 202 {
		t.Fatalf("plan = %d %s", rec.Code, rec.Body.String())
	}
	planID := decodeJSONMap(t, rec)["plan_id"].(string)
	if err := env.manager.RunTask(ctx, env.takePending()); err != nil {
		t.Fatalf("runGapPlan: %v", err)
	}
	record := env.record(planID)
	if record.String("status") != tasks.TaskSucceeded {
		t.Fatalf("plan status=%s error=%s", record.String("status"), record.String("error"))
	}
	batch := tasks.MapValue(record["gap_batch"])
	if batch["created_tasks"].(float64) != 1 || batch["gap_total"].(float64) != 1 {
		t.Fatalf("batch=%v", batch)
	}
	if gaps := tasks.MapValue(batch["gap_counts"]); gaps["演员"].(float64) != 1 {
		t.Fatalf("gap_counts=%v", batch["gap_counts"])
	}
	plan := tasks.MapValue(record["gap_plan"])
	item := plan["items"].([]any)[0].(map[string]any)
	if item["state"] != "actors" || item["label"] != "补演员" || item["submit"] != true {
		t.Fatalf("item=%v", item)
	}
	var child tasks.Task
	for _, id := range env.taskIDs() {
		if id != planID {
			child = env.record(id)
		}
	}
	if child == nil || child.String("task_type") != "actor_backfill" {
		t.Fatalf("child=%v ids=%v", child, env.taskIDs())
	}
	if child.String("dvdid") != "ABC-123" || child.String("nfo_file") != nfo {
		t.Fatalf("child identity=%v", child)
	}
	if child.String("library_id") != tasks.DiscoveryID(video) {
		t.Fatalf("library_id=%q", child.String("library_id"))
	}
	if crawlers := tasks.ToStrings(child["actor_crawlers"]); len(crawlers) == 0 {
		t.Fatalf("actor_crawlers empty: %v", child["actor_crawlers"])
	}
}

// TestGapPlanToActorBackfillFillsNFOAndDetail drives the real smart-scrape
// entry (POST /api/tasks/plan -> gap plan child) and then the actor_backfill
// handler for a film whose target NFO has no actors while the library target
// record only has blank actress entries and an old task row has genuine
// actors. Before the fix the child skipped ("影片资料已有演员，跳过补录");
// after it the NFO, the target/old records and the detail all carry the
// fetched names.
func TestGapPlanToActorBackfillFillsNFOAndDetail(t *testing.T) {
	env := newTestEnv(t)
	env.seedPresets()
	movieDir, video := makeMovieDir(t, env.root, "movies", "ABC-123")
	nfo := filepath.Join(movieDir, "movie.nfo")
	if err := os.WriteFile(nfo, []byte(actorGapNFO), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"poster.jpg", "fanart.jpg", "preview.jpg"} {
		writePNG(t, filepath.Join(movieDir, name))
	}
	makeOld(t, nfo, filepath.Join(movieDir, "poster.jpg"), filepath.Join(movieDir, "fanart.jpg"), filepath.Join(movieDir, "preview.jpg"))
	runner, _ := actorSidecarStub(t, actorFilledPayload("javdbfix", "新补演员甲", "新补演员乙"))
	env.svc.actorSidecar = runner
	libraryID := tasks.DiscoveryID(video)
	ctx := context.Background()
	if _, err := env.store.CatalogDiscoveryMany(ctx, []map[string]any{
		actorLibraryRecord(libraryID, "scrape", video, movieDir, "succeeded", []any{"", "  "}, "2026-01-01T00:00:00+08:00"),
		actorLibraryRecord("legacy-plan-task", "scrape", video, movieDir, "succeeded", []any{"旧任务演员"}, "2025-01-01T00:00:00+08:00"),
	}); err != nil {
		t.Fatal(err)
	}

	rec := env.do("POST", "/api/tasks/plan", map[string]any{"input_directory": movieDir})
	if rec.Code != 202 {
		t.Fatalf("plan = %d %s", rec.Code, rec.Body.String())
	}
	planID := decodeJSONMap(t, rec)["plan_id"].(string)
	if err := env.manager.RunTask(ctx, env.takePending()); err != nil {
		t.Fatalf("runGapPlan: %v", err)
	}
	var childID string
	for _, id := range env.taskIDs() {
		if id != planID {
			childID = id
		}
	}
	if childID == "" {
		t.Fatalf("gap plan created no actor_backfill child: %v", env.taskIDs())
	}
	finished := env.runHandlerTask(childID)
	if finished.String("status") != tasks.TaskSucceeded || finished.String("error") != "" {
		t.Fatalf("child status=%s error=%s logs=%v", finished.String("status"), finished.String("error"), finished.Strings("log_tail"))
	}
	if outcome := tasks.MapValue(finished["actor_backfill"]); outcome["status"] != "filled" {
		t.Fatalf("outcome=%v logs=%v", outcome, finished.Strings("log_tail"))
	}
	if actors, ok := tasks.NFOActorsFor(nfo, "ABC-123"); !ok || len(actors) != 2 || actors[0] != "新补演员甲" || actors[1] != "新补演员乙" {
		t.Fatalf("NFO actors=%v ok=%v", actors, ok)
	}
	for _, id := range []string{libraryID, "legacy-plan-task"} {
		detail, err := env.store.CatalogDetail(ctx, id)
		if err != nil || detail == nil {
			t.Fatalf("detail %s: %v", id, err)
		}
		metadata := tasks.MapValue(tasks.MapValue(detail["progress"])["metadata"])
		if actors := tasks.CleanActorNames(metadata["actress"]); len(actors) != 2 || actors[0] != "新补演员甲" || actors[1] != "新补演员乙" {
			t.Fatalf("detail %s metadata=%v", id, metadata)
		}
	}
}

// TestActorBackfillHandlerFillsOnlyActors: the handler writes the fetched
// actors to the NFO (keeping every other tag), updates the film records and
// reports a filled outcome.
func TestActorBackfillHandlerFillsOnlyActors(t *testing.T) {
	env := newTestEnv(t)
	movie := seedMovie(t, env, actorGapNFO)
	runner, seen := actorSidecarStub(t, actorFilledPayload("javdbfix", "演员甲", "演员乙"))
	env.svc.actorSidecar = runner
	libraryID := tasks.DiscoveryID(movie.video)
	ctx := context.Background()
	if _, err := env.store.CatalogDiscoveryMany(ctx, []map[string]any{{
		"id": libraryID, "task_type": "scrape", "status": "succeeded",
		"input_directory": movie.video, "input_files": []any{movie.video},
		"title": "Title",
		"progress": map[string]any{
			"metadata": map[string]any{"dvdid": "ABC-123", "title": "Title", "plot": "Plain plot"},
			"output":   map[string]any{"save_dir": movie.folder},
		},
	}}); err != nil {
		t.Fatal(err)
	}
	id := env.seedTask(actorBackfillTask("actors-ok", movie, "ABC-123", map[string]any{"library_id": libraryID}))

	record := env.runHandlerTask(id)
	if record.String("status") != tasks.TaskSucceeded || record.String("error") != "" {
		t.Fatalf("status=%s error=%s logs=%v", record.String("status"), record.String("error"), record.Strings("log_tail"))
	}
	if !strings.Contains(*seen, `"code":"ABC-123"`) || !strings.Contains(*seen, `"crawlers":["javdbfix"]`) {
		t.Fatalf("sidecar request=%s", *seen)
	}
	if record.String("nfo_path") != movie.nfo {
		t.Fatalf("nfo_path=%q", record.String("nfo_path"))
	}
	raw, err := os.ReadFile(movie.nfo)
	if err != nil {
		t.Fatal(err)
	}
	nfo := string(raw)
	for _, want := range []string{
		"<title>Title</title>", "<plot>Plain plot</plot>", "<originaltitle>Original</originaltitle>",
		"<director>Director</director>", "<studio>Studio</studio>", "<premiered>2026-01-02</premiered>",
		"<name>SER</name>", "<uniqueid type=\"num\" default=\"true\">ABC-123</uniqueid>",
		"<tag>KeepTag</tag>", "<name>演员甲</name>", "<name>演员乙</name>",
	} {
		if !strings.Contains(nfo, want) {
			t.Fatalf("NFO missing %q:\n%s", want, nfo)
		}
	}
	if got, ok := tasks.NFOActorsFor(movie.nfo, "ABC-123"); !ok || len(got) != 2 || got[0] != "演员甲" || got[1] != "演员乙" {
		t.Fatalf("NFO actors=%v ok=%v", got, ok)
	}
	if !strings.Contains(nfo, "<set>") || !strings.Contains(nfo, "<actor>") {
		t.Fatalf("NFO structure lost:\n%s", nfo)
	}
	outcome := tasks.MapValue(record["actor_backfill"])
	if outcome["status"] != "filled" || outcome["source"] != "javdbfix" || outcome["actress_count"] != float64(2) {
		t.Fatalf("actor_backfill=%v", outcome)
	}
	// The film's library record follows the backfill without a manual override.
	detail, err := env.store.CatalogDetail(ctx, libraryID)
	if err != nil || detail == nil {
		t.Fatalf("library record: %v", err)
	}
	metadata := tasks.MapValue(tasks.MapValue(detail["progress"])["metadata"])
	if actors := tasks.ToStrings(metadata["actress"]); len(actors) != 2 || actors[0] != "演员甲" || actors[1] != "演员乙" {
		t.Fatalf("library metadata=%v", metadata)
	}
	if metadata["plot"] != "Plain plot" || metadata["title"] != "Title" {
		t.Fatalf("library metadata changed other fields=%v", metadata)
	}
	if override := tasks.MapValue(detail["metadata_override"]); override != nil {
		if _, exists := override["actress"]; exists {
			t.Fatalf("auto backfill must not write metadata_override: %v", override)
		}
	}
	// The task's own progress carries the filled metadata (detail consistency).
	progress := tasks.MapValue(record["progress"])
	if got := tasks.ToStrings(tasks.MapValue(progress["metadata"])["actress"]); len(got) != 2 || got[0] != "演员甲" {
		t.Fatalf("task progress metadata=%v", progress["metadata"])
	}
	joined := strings.Join(record.Strings("log_tail"), "\n")
	if !strings.Contains(joined, `JAVSP_PROGRESS {"stage":"metadata","dvdid":"ABC-123","title":"Title","actress":["演员甲","演员乙"]}`) {
		t.Fatalf("metadata event missing: %v", record.Strings("log_tail"))
	}

	// Re-running the same child is idempotent: existing NFO actors win and the
	// sidecar is never asked again.
	rerun := env.seedTask(actorBackfillTask("actors-again", movie, "ABC-123", map[string]any{"library_id": libraryID}))
	env.svc.actorSidecar = func(ctx context.Context, request string, envv []string) (string, error) {
		t.Fatal("sidecar must not run when the NFO already has actors")
		return "", nil
	}
	again := env.runHandlerTask(rerun)
	if again.String("status") != tasks.TaskSucceeded {
		t.Fatalf("rerun status=%s error=%s", again.String("status"), again.String("error"))
	}
	if outcome := tasks.MapValue(again["actor_backfill"]); outcome["status"] != "skipped" {
		t.Fatalf("rerun outcome=%v", outcome)
	}
	if got := strings.Join(again.Strings("log_tail"), "\n"); !strings.Contains(got, "NFO 已有演员，跳过补录") {
		t.Fatalf("rerun logs=%v", again.Strings("log_tail"))
	}
}

// TestActorBackfillHandlerSingleActorKeepsManualFieldsAndImages: a single
// actor is filled, a manual title/plot override stays intact, and existing
// artwork bytes never change.
func TestActorBackfillHandlerSingleActorKeepsManualFieldsAndImages(t *testing.T) {
	env := newTestEnv(t)
	movie := seedMovie(t, env, actorGapNFO)
	for _, name := range []string{"poster.jpg", "fanart.jpg", "preview.jpg"} {
		writePNG(t, filepath.Join(movie.folder, name))
	}
	makeOld(t, filepath.Join(movie.folder, "poster.jpg"), filepath.Join(movie.folder, "fanart.jpg"), filepath.Join(movie.folder, "preview.jpg"))
	before := map[string][]byte{}
	for _, name := range []string{"poster.jpg", "fanart.jpg", "preview.jpg"} {
		raw, err := os.ReadFile(filepath.Join(movie.folder, name))
		if err != nil {
			t.Fatal(err)
		}
		before[name] = raw
	}
	runner, _ := actorSidecarStub(t, actorFilledPayload("javdbfix", "单人演员"))
	env.svc.actorSidecar = runner
	libraryID := tasks.DiscoveryID(movie.video)
	ctx := context.Background()
	if _, err := env.store.CatalogDiscoveryMany(ctx, []map[string]any{{
		"id": libraryID, "task_type": "scrape", "status": "succeeded",
		"input_directory": movie.video, "input_files": []any{movie.video},
		"title":             "人工标题",
		"metadata_override": map[string]any{"title": "人工标题", "plot": "人工简介"},
		"progress": map[string]any{
			"metadata": map[string]any{"dvdid": "ABC-123", "title": "Title", "plot": "Plain plot"},
			"output":   map[string]any{"save_dir": movie.folder},
		},
	}}); err != nil {
		t.Fatal(err)
	}
	id := env.seedTask(actorBackfillTask("actors-single", movie, "ABC-123", map[string]any{"library_id": libraryID}))

	finished := env.runHandlerTask(id)
	if finished.String("status") != tasks.TaskSucceeded {
		t.Fatalf("status=%s error=%s logs=%v", finished.String("status"), finished.String("error"), finished.Strings("log_tail"))
	}
	raw, err := os.ReadFile(movie.nfo)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "<name>单人演员</name>") || strings.Count(string(raw), "<actor>") != 1 {
		t.Fatalf("single actor NFO=%s", string(raw))
	}
	for _, want := range []string{"<title>Title</title>", "<plot>Plain plot</plot>", "<tag>KeepTag</tag>"} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("NFO lost %q: %s", want, string(raw))
		}
	}
	detail, err := env.store.CatalogDetail(ctx, libraryID)
	if err != nil || detail == nil {
		t.Fatalf("library record: %v", err)
	}
	override := tasks.MapValue(detail["metadata_override"])
	if override["title"] != "人工标题" || override["plot"] != "人工简介" {
		t.Fatalf("manual override changed: %v", override)
	}
	if _, exists := override["actress"]; exists {
		t.Fatalf("actor backfill must not touch manual override: %v", override)
	}
	metadata := tasks.MapValue(tasks.MapValue(detail["progress"])["metadata"])
	if actors := tasks.ToStrings(metadata["actress"]); len(actors) != 1 || actors[0] != "单人演员" {
		t.Fatalf("library metadata=%v", metadata)
	}
	if metadata["title"] != "Title" || metadata["plot"] != "Plain plot" {
		t.Fatalf("library metadata changed other fields=%v", metadata)
	}
	for name, want := range before {
		after, readErr := os.ReadFile(filepath.Join(movie.folder, name))
		if readErr != nil {
			t.Fatal(readErr)
		}
		if string(after) != string(want) {
			t.Fatalf("artwork %s changed after actor backfill", name)
		}
	}
}

// TestActorBackfillHandlerProtectsManualOverrideAndExistingActors covers both
// manual protection shapes: an explicit actress override (including a
// deliberate empty list) and actors already present in the library metadata.
func TestActorBackfillHandlerProtectsManualOverrideAndExistingActors(t *testing.T) {
	for _, tc := range []struct {
		name     string
		override map[string]any
		metadata map[string]any
		wantLog  string
	}{
		{
			name:     "manual override with actors",
			override: map[string]any{"actress": []any{"人工演员"}},
			wantLog:  "人工演员覆盖已保护（含主动清空），未补录",
		},
		{
			name:     "manual clear",
			override: map[string]any{"actress": []any{}},
			wantLog:  "人工演员覆盖已保护（含主动清空），未补录",
		},
		{
			name:     "library metadata already has actors",
			metadata: map[string]any{"actress": []any{"已有演员"}},
			wantLog:  "影片资料已有演员，跳过补录",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnv(t)
			movie := seedMovie(t, env, actorGapNFO)
			env.svc.actorSidecar = func(ctx context.Context, request string, envv []string) (string, error) {
				t.Fatal("sidecar must not run for a protected film")
				return "", nil
			}
			libraryID := tasks.DiscoveryID(movie.video)
			ctx := context.Background()
			metadata := map[string]any{"dvdid": "ABC-123", "title": "Title"}
			for k, v := range tc.metadata {
				metadata[k] = v
			}
			record := map[string]any{
				"id": libraryID, "task_type": "scrape", "status": "succeeded",
				"input_directory": movie.video, "input_files": []any{movie.video},
				"title":    "Title",
				"progress": map[string]any{"metadata": metadata, "output": map[string]any{"save_dir": movie.folder}},
			}
			if tc.override != nil {
				record["metadata_override"] = tc.override
			}
			if _, err := env.store.CatalogDiscoveryMany(ctx, []map[string]any{record}); err != nil {
				t.Fatal(err)
			}
			id := env.seedTask(actorBackfillTask("actors-protected", movie, "ABC-123", map[string]any{"library_id": libraryID}))

			finished := env.runHandlerTask(id)
			if finished.String("status") != tasks.TaskSucceeded || finished.String("error") != "" {
				t.Fatalf("status=%s error=%s", finished.String("status"), finished.String("error"))
			}
			if outcome := tasks.MapValue(finished["actor_backfill"]); outcome["status"] != "skipped" {
				t.Fatalf("outcome=%v", outcome)
			}
			if got := strings.Join(finished.Strings("log_tail"), "\n"); !strings.Contains(got, tc.wantLog) {
				t.Fatalf("logs=%v want %q", finished.Strings("log_tail"), tc.wantLog)
			}
			raw, err := os.ReadFile(movie.nfo)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), "<actor>") {
				t.Fatalf("NFO was written: %s", string(raw))
			}
		})
	}
}

// TestActorBackfillHandlerFailuresNeverWrite: missing actors, ambiguous results,
// wrong codes, timeouts and source errors fail the task without touching NFO.
func TestActorBackfillHandlerFailuresNeverWrite(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload map[string]any
		wantErr string
	}{
		{
			name: "source returns no actors",
			payload: map[string]any{
				"ok": true, "source": "jav321fix", "actress": []any{}, "attempts": []any{
					map[string]any{"source": "jav321fix", "label": "jav321fix", "status": "empty_actress", "result": "empty_actress", "reason": "无演员"},
				},
			},
			wantErr: "来源返回的详情没有演员，未补录演员",
		},
		{
			name: "ambiguous search result",
			payload: map[string]any{
				"ok": false, "error": "来源 javdbfix 来源返回多个同名候选，无法精确匹配，未补录演员", "status": "ambiguous",
				"attempts": []any{map[string]any{"source": "javdbfix", "label": "javdbfix", "status": "ambiguous", "reason": "多候选"}},
			},
			wantErr: "无法精确匹配，未补录演员",
		},
		{
			name: "wrong code returned",
			payload: map[string]any{
				"ok": false, "error": "来源 javdbfix 返回的番号与目标不一致，未补录演员", "status": "wrong_code",
				"attempts": []any{map[string]any{"source": "javdbfix", "label": "javdbfix", "status": "wrong_code", "reason": "番号不一致"}},
			},
			wantErr: "返回的番号与目标不一致，未补录演员",
		},
		{
			name: "source timeout",
			payload: map[string]any{
				"ok": false, "error": "来源 javdbfix 请求超时，未补录演员", "status": "timeout",
				"attempts": []any{map[string]any{"source": "javdbfix", "label": "javdbfix", "status": "timeout", "reason": "超时"}},
			},
			wantErr: "请求超时，未补录演员",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnv(t)
			movie := seedMovie(t, env, actorGapNFO)
			runner, _ := actorSidecarStub(t, tc.payload)
			env.svc.actorSidecar = runner
			id := env.seedTask(actorBackfillTask("actors-fail", movie, "ABC-123", nil))

			finished := env.runHandlerTask(id)
			if finished.String("status") != tasks.TaskFailed {
				t.Fatalf("status=%s error=%s", finished.String("status"), finished.String("error"))
			}
			if !strings.Contains(finished.String("error"), tc.wantErr) {
				t.Fatalf("error=%q want contains %q", finished.String("error"), tc.wantErr)
			}
			if outcome := tasks.MapValue(finished["actor_backfill"]); outcome["status"] != "failed" {
				t.Fatalf("outcome=%v", outcome)
			}
			raw, err := os.ReadFile(movie.nfo)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), "<actor>") {
				t.Fatalf("NFO was written on failure: %s", string(raw))
			}
		})
	}
}

// TestActorBackfillHandlerRejectsChangedIdentity: a NFO whose uniqueid changed
// between plan and run (or a deleted NFO) is never overwritten.
func TestActorBackfillHandlerRejectsChangedIdentity(t *testing.T) {
	env := newTestEnv(t)
	movie := seedMovie(t, env, actorGapNFO)
	env.svc.actorSidecar = func(ctx context.Context, request string, envv []string) (string, error) {
		t.Fatal("sidecar must not run when the NFO identity conflicts")
		return "", nil
	}
	raw, err := os.ReadFile(movie.nfo)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(movie.nfo, []byte(strings.ReplaceAll(string(raw), "ABC-123", "OTHER-999")), 0o644); err != nil {
		t.Fatal(err)
	}
	id := env.seedTask(actorBackfillTask("actors-mismatch", movie, "ABC-123", nil))

	finished := env.runHandlerTask(id)
	if finished.String("status") != tasks.TaskFailed {
		t.Fatalf("status=%s error=%s", finished.String("status"), finished.String("error"))
	}
	if !strings.Contains(finished.String("error"), "NFO 与任务影片标识不一致") {
		t.Fatalf("error=%q", finished.String("error"))
	}
	if after, _ := os.ReadFile(movie.nfo); strings.Contains(string(after), "<actor>") || !strings.Contains(string(after), "OTHER-999") {
		t.Fatalf("NFO changed: %s", string(after))
	}
}

// TestActorBackfillHandlerConcurrentNFOEditWins: an actor written into the NFO
// while the source fetch runs is kept (the backfill skips instead of clobbering).
func TestActorBackfillHandlerConcurrentNFOEditWins(t *testing.T) {
	env := newTestEnv(t)
	movie := seedMovie(t, env, actorGapNFO)
	runner, _ := actorSidecarStub(t, actorFilledPayload("javdbfix", "演员甲"))
	env.svc.actorSidecar = func(ctx context.Context, request string, envv []string) (string, error) {
		raw, err := os.ReadFile(movie.nfo)
		if err != nil {
			t.Fatal(err)
		}
		edited := strings.Replace(string(raw), "</movie>", "  <actor><name>并发演员</name></actor>\n</movie>", 1)
		if err := os.WriteFile(movie.nfo, []byte(edited), 0o644); err != nil {
			t.Fatal(err)
		}
		return runner(ctx, request, envv)
	}
	id := env.seedTask(actorBackfillTask("actors-concurrent", movie, "ABC-123", nil))

	finished := env.runHandlerTask(id)
	if finished.String("status") != tasks.TaskSucceeded {
		t.Fatalf("status=%s error=%s", finished.String("status"), finished.String("error"))
	}
	if outcome := tasks.MapValue(finished["actor_backfill"]); outcome["status"] != "skipped" {
		t.Fatalf("outcome=%v", outcome)
	}
	raw, err := os.ReadFile(movie.nfo)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "并发演员") || strings.Contains(string(raw), "演员甲") {
		t.Fatalf("concurrent edit was clobbered: %s", string(raw))
	}
}

// actorDisplayFixture builds one durable library_films-like record payload for
// a matched-video fixture.
func actorLibraryRecord(id, taskType, video, folder, status string, actress []any, createdAt string) map[string]any {
	metadata := map[string]any{"dvdid": "ABC-123", "title": "Title"}
	if actress != nil {
		metadata["actress"] = actress
	}
	return map[string]any{
		"id": id, "task_type": taskType, "status": status,
		"created_at": createdAt, "input_directory": video, "input_files": []any{video},
		"title": "Title",
		"progress": map[string]any{
			"metadata": metadata,
			"output":   map[string]any{"save_dir": folder},
		},
	}
}

// TestActorBackfillHandlerTargetRecordIgnoresInvalidAndOtherRecordActors is
// the #215 regression for the production skip "影片资料已有演员，跳过补录" when
// the target NFO and detail actually have no actresses:
//   - the target record's actress list may hold blank / whitespace / duplicate
//     entries (display filters them, ToStrings counted them);
//   - old task rows or auxiliary backfill/copy rows for the same video may
//     still hold genuine actresses while the film detail shows the target (or
//     the summary shown by catalog_detail overrides a stale payload).
//
// After the fix the handler fetches from the trusted source, writes NFO,
// patches every matched record and the detail view shows the fetched names.
func TestActorBackfillHandlerTargetRecordIgnoresInvalidAndOtherRecordActors(t *testing.T) {
	const legacyID = "legacy-task"
	const oldBackfillID = "old-backfill"
	const duplicateID = "duplicate-task"
	for _, tc := range []struct {
		name           string
		targetActress  []any
		summaryActress []any
		otherActors    map[string][]any
	}{
		{
			name:          "target actress is an empty string entry",
			targetActress: []any{""},
			otherActors: map[string][]any{
				legacyID: {"旧任务演员"},
			},
		},
		{
			name:          "target actress is whitespace only",
			targetActress: []any{"   ", "\t", "　"},
			otherActors: map[string][]any{
				oldBackfillID: {"旧补录演员"},
			},
		},
		{
			name:          "target actress duplicates blank entries",
			targetActress: []any{"", " ", "", "  "},
			otherActors: map[string][]any{
				legacyID:      {"旧任务演员", "旧任务演员"},
				duplicateID:   {"重复记录演员"},
				oldBackfillID: {"旧补录演员"},
			},
		},
		{
			name:          "other old task record has genuine actors",
			targetActress: nil,
			otherActors: map[string][]any{
				legacyID: {"旧任务演员"},
			},
		},
		{
			name:          "summary blank actress overrides stale payload actors",
			targetActress: []any{"旧缓存演员"},
			summaryActress: []any{"   "},
			otherActors: map[string][]any{
				legacyID: {"旧任务演员"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnv(t)
			movie := seedMovie(t, env, actorGapNFO)
			runner, _ := actorSidecarStub(t, actorFilledPayload("javdbfix", "新补演员甲", "新补演员乙"))
			env.svc.actorSidecar = runner
			libraryID := tasks.DiscoveryID(movie.video)
			ctx := context.Background()
			records := []map[string]any{
				actorLibraryRecord(libraryID, "scrape", movie.video, movie.folder, "succeeded", tc.targetActress, "2026-01-01T00:00:00+08:00"),
			}
			type other struct {
				id       string
				taskType string
				created  string
				actress  []any
			}
			specs := []other{
				{legacyID, "scrape", "2025-01-01T00:00:00+08:00", tc.otherActors[legacyID]},
				{duplicateID, "scrape", "2025-02-01T00:00:00+08:00", tc.otherActors[duplicateID]},
				{oldBackfillID, "actor_backfill", "2026-06-01T00:00:00+08:00", tc.otherActors[oldBackfillID]},
			}
			for _, spec := range specs {
				if spec.actress == nil {
					continue
				}
				records = append(records, actorLibraryRecord(spec.id, spec.taskType, movie.video, movie.folder, "succeeded", spec.actress, spec.created))
			}
			if _, err := env.store.CatalogDiscoveryMany(ctx, records); err != nil {
				t.Fatal(err)
			}
			if tc.summaryActress != nil {
				summary := actorLibraryRecord(libraryID, "scrape", movie.video, movie.folder, "succeeded", tc.summaryActress, "2026-01-01T00:00:00+08:00")
				encoded, err := json.Marshal(summary)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := env.store.DB().ExecContext(ctx, "UPDATE library_films SET summary=? WHERE id=?", string(encoded), libraryID); err != nil {
					t.Fatal(err)
				}
			}
			id := env.seedTask(actorBackfillTask("actors-target", movie, "ABC-123", map[string]any{"library_id": libraryID}))

			finished := env.runHandlerTask(id)
			if finished.String("status") != tasks.TaskSucceeded || finished.String("error") != "" {
				t.Fatalf("status=%s error=%s logs=%v", finished.String("status"), finished.String("error"), finished.Strings("log_tail"))
			}
			outcome := tasks.MapValue(finished["actor_backfill"])
			if outcome["status"] != "filled" || outcome["source"] != "javdbfix" {
				t.Fatalf("outcome=%v logs=%v", outcome, finished.Strings("log_tail"))
			}
			if got, ok := tasks.NFOActorsFor(movie.nfo, "ABC-123"); !ok || len(got) != 2 || got[0] != "新补演员甲" || got[1] != "新补演员乙" {
				t.Fatalf("NFO actors=%v ok=%v", got, ok)
			}
			raw, err := os.ReadFile(movie.nfo)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"<title>Title</title>", "<plot>Plain plot</plot>", "<tag>KeepTag</tag>", "<name>新补演员甲</name>", "<name>新补演员乙</name>"} {
				if !strings.Contains(string(raw), want) {
					t.Fatalf("NFO lost %q:\n%s", want, string(raw))
				}
			}
			// The target library record and the film detail follow the fill.
			detail, err := env.store.CatalogDetail(ctx, libraryID)
			if err != nil || detail == nil {
				t.Fatalf("detail: %v", err)
			}
			metadata := tasks.MapValue(tasks.MapValue(detail["progress"])["metadata"])
			if got := tasks.ToStrings(metadata["actress"]); len(got) != 2 || got[0] != "新补演员甲" || got[1] != "新补演员乙" {
				t.Fatalf("detail metadata=%v", metadata)
			}
			if metadata["title"] != "Title" {
				t.Fatalf("detail title changed: %v", metadata)
			}
			if override := tasks.MapValue(detail["metadata_override"]); override != nil {
				if _, exists := override["actress"]; exists {
					t.Fatalf("backfill wrote metadata_override: %v", override)
				}
			}
			// Matched non-target records are synced as well so whichever record
			// a detail request resolves shows the actors.
			for _, spec := range specs {
				if spec.actress == nil {
					continue
				}
				record, err := env.store.CatalogDetail(ctx, spec.id)
				if err != nil || record == nil {
					t.Fatalf("record %s detail: %v", spec.id, err)
				}
				recMeta := tasks.MapValue(tasks.MapValue(record["progress"])["metadata"])
				if got := tasks.ToStrings(recMeta["actress"]); len(got) != 2 || got[0] != "新补演员甲" {
					t.Fatalf("record %s metadata=%v", spec.id, recMeta)
				}
			}
			// The task detail progress (JAVSP_PROGRESS metadata event) carries
			// the same fetched names.
			progress := tasks.OrderedTaskProgress(finished, finished.Strings("log_tail"))
			var taskActors []any
			if meta := progress.Map("metadata"); meta != nil {
				if value, ok := meta.Get("actress"); ok {
					taskActors, _ = value.([]any)
				}
			}
			if got := tasks.ToStrings(taskActors); len(got) != 2 || got[0] != "新补演员甲" {
				t.Fatalf("task detail progress actors=%v", taskActors)
			}
		})
	}
}

// TestActorBackfillHandlerFallsBackToDisplayRecordWhenLibraryIDMissing: when
// the gap plan's library_id record does not exist, the display representative
// (non-auxiliary scrape record) is the target and an auxiliary old backfill
// row with genuine actors does not block the fill.
func TestActorBackfillHandlerFallsBackToDisplayRecordWhenLibraryIDMissing(t *testing.T) {
	env := newTestEnv(t)
	movie := seedMovie(t, env, actorGapNFO)
	runner, _ := actorSidecarStub(t, actorFilledPayload("javdbfix", "新补演员甲"))
	env.svc.actorSidecar = runner
	ctx := context.Background()
	const scrapeID = "scrape-display"
	if _, err := env.store.CatalogDiscoveryMany(ctx, []map[string]any{
		actorLibraryRecord(scrapeID, "scrape", movie.video, movie.folder, "succeeded", nil, "2026-02-01T00:00:00+08:00"),
		actorLibraryRecord("old-actor-backfill", "actor_backfill", movie.video, movie.folder, "succeeded", []any{"旧补录演员"}, "2026-05-01T00:00:00+08:00"),
	}); err != nil {
		t.Fatal(err)
	}
	id := env.seedTask(actorBackfillTask("actors-fallback", movie, "ABC-123", map[string]any{"library_id": "indexed-missing"}))

	finished := env.runHandlerTask(id)
	if finished.String("status") != tasks.TaskSucceeded || finished.String("error") != "" {
		t.Fatalf("status=%s error=%s logs=%v", finished.String("status"), finished.String("error"), finished.Strings("log_tail"))
	}
	if outcome := tasks.MapValue(finished["actor_backfill"]); outcome["status"] != "filled" {
		t.Fatalf("outcome=%v", outcome)
	}
	detail, err := env.store.CatalogDetail(ctx, scrapeID)
	if err != nil || detail == nil {
		t.Fatalf("detail: %v", err)
	}
	metadata := tasks.MapValue(tasks.MapValue(detail["progress"])["metadata"])
	if got := tasks.ToStrings(metadata["actress"]); len(got) != 1 || got[0] != "新补演员甲" {
		t.Fatalf("display record metadata=%v", metadata)
	}
}

// TestActorBackfillHandlerNFOReplaceFailureWritesNothing: when the NFO
// atomic replace cannot be staged (a directory occupies <nfo>.tmp), the task
// fails with the write error, the NFO and the film records keep their prior
// state and nothing claims the actor list is persisted.
func TestActorBackfillHandlerNFOReplaceFailureWritesNothing(t *testing.T) {
	env := newTestEnv(t)
	movie := seedMovie(t, env, actorGapNFO)
	runner, _ := actorSidecarStub(t, actorFilledPayload("javdbfix", "新补演员甲"))
	env.svc.actorSidecar = runner
	libraryID := tasks.DiscoveryID(movie.video)
	ctx := context.Background()
	if _, err := env.store.CatalogDiscoveryMany(ctx, []map[string]any{
		actorLibraryRecord(libraryID, "scrape", movie.video, movie.folder, "succeeded", nil, "2026-01-01T00:00:00+08:00"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(movie.nfo+".tmp", 0o755); err != nil {
		t.Fatalf("stage NFO replace failure: %v", err)
	}
	id := env.seedTask(actorBackfillTask("actors-write-fail", movie, "ABC-123", map[string]any{"library_id": libraryID}))

	finished := env.runHandlerTask(id)
	if finished.String("status") != tasks.TaskFailed {
		t.Fatalf("status=%s error=%s", finished.String("status"), finished.String("error"))
	}
	if !strings.Contains(finished.String("error"), "NFO 写入失败") {
		t.Fatalf("error=%q", finished.String("error"))
	}
	if outcome := tasks.MapValue(finished["actor_backfill"]); outcome["status"] != "failed" {
		t.Fatalf("outcome=%v", outcome)
	}
	raw, err := os.ReadFile(movie.nfo)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "<actor>") {
		t.Fatalf("NFO written on failure: %s", string(raw))
	}
	detail, err := env.store.CatalogDetail(ctx, libraryID)
	if err != nil || detail == nil {
		t.Fatalf("detail: %v", err)
	}
	metadata := tasks.MapValue(tasks.MapValue(detail["progress"])["metadata"])
	if got := tasks.CleanActorNames(metadata["actress"]); len(got) != 0 {
		t.Fatalf("library record updated on NFO write failure: %v", got)
	}
}

// TestActorBackfillHandlerCancelledBeforeStart: a cancelled child writes nothing.
func TestActorBackfillHandlerCancelledBeforeStart(t *testing.T) {
	env := newTestEnv(t)
	movie := seedMovie(t, env, actorGapNFO)
	env.svc.actorSidecar = func(ctx context.Context, request string, envv []string) (string, error) {
		t.Fatal("sidecar must not run for a cancelled task")
		return "", nil
	}
	id := env.seedTask(actorBackfillTask("actors-cancelled", movie, "ABC-123", nil))
	// Cancel persists status=cancelled before the handler is dispatched.
	record, err := env.store.Record(context.Background(), id, true)
	if err != nil || record == nil {
		t.Fatal(err)
	}
	record["status"] = tasks.TaskCancelled
	if err := env.store.Upsert(context.Background(), record); err != nil {
		t.Fatal(err)
	}
	finished := env.runHandlerTask(id)
	if finished.String("status") != tasks.TaskCancelled || finished.String("error") != "" {
		t.Fatalf("status=%s error=%q", finished.String("status"), finished.String("error"))
	}
	if outcome := tasks.MapValue(finished["actor_backfill"]); outcome != nil {
		t.Fatalf("outcome=%v", outcome)
	}
	raw, err := os.ReadFile(movie.nfo)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "<actor>") {
		t.Fatalf("NFO written for cancelled task: %s", string(raw))
	}
}
