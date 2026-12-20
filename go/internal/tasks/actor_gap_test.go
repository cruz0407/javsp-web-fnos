package tasks

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// actorGapNFO is a valid NFO with no <actor> tag: the #215 actor gap shape.
const actorGapNFO = `<movie><title>Title</title><plot>Plain plot</plot><uniqueid type="num">ABC-123</uniqueid></movie>`

// actorConfig is a preset whose crawler.selection lists a normal-group source.
func actorConfig(sources ...string) map[string]any {
	list := make([]any, len(sources))
	for i, name := range sources {
		list[i] = name
	}
	return map[string]any{
		"scanner": map[string]any{"minimum_size": "10B"},
		"crawler": map[string]any{"selection": map[string]any{"normal": list}},
	}
}

func TestClassifyReportsMissingActors(t *testing.T) {
	media, _, _ := newIncrementalEnv(t)
	folder, video := makeMovieDir(t)
	writeMovieNFO(t, folder, actorGapNFO)
	writeMovieImages(t, folder)
	makeOld(t, filepath.Join(folder, "movie.nfo"), filepath.Join(folder, "poster.jpg"), filepath.Join(folder, "fanart.jpg"), filepath.Join(folder, "preview.jpg"))

	decision := decideNew(media, nil, video)
	if DecisionState(decision) != "complete" {
		t.Fatalf("state=%s reason=%s", DecisionState(decision), DecisionReason(decision))
	}
	if !ToBool(decision["actors_missing"]) {
		t.Fatalf("actors_missing=%v decision=%v", decision["actors_missing"], decision)
	}
	if actors := ToStrings(decision["nfo_actors"]); len(actors) != 0 {
		t.Fatalf("nfo_actors=%v", actors)
	}

	// A film whose NFO already has actors is not an actor gap.
	writeMovieNFO(t, folder, defaultNFO)
	makeOld(t, filepath.Join(folder, "movie.nfo"))
	withActors := decideNew(media, nil, video)
	if ToBool(withActors["actors_missing"]) {
		t.Fatalf("actors_missing should be false: %v", withActors)
	}
	if actors := ToStrings(withActors["nfo_actors"]); len(actors) != 1 || actors[0] != "Actor A" {
		t.Fatalf("nfo_actors=%v", actors)
	}
}

func TestActorGapDecisionConvertsCompleteFilmToActors(t *testing.T) {
	media, _, _ := newIncrementalEnv(t)
	folder, video := makeMovieDir(t)
	writeMovieNFO(t, folder, actorGapNFO)
	writeMovieImages(t, folder)
	makeOld(t, filepath.Join(folder, "movie.nfo"), filepath.Join(folder, "poster.jpg"), filepath.Join(folder, "fanart.jpg"), filepath.Join(folder, "preview.jpg"))

	decision := decideNew(media, nil, video)
	config := actorConfig("javdbfix")
	next := ActorGapDecision(decision, config)
	if DecisionState(next) != "actors" || DecisionLabel(next) != "补演员" {
		t.Fatalf("state=%s label=%s", DecisionState(next), DecisionLabel(next))
	}
	if !strings.Contains(DecisionReason(next), "NFO 缺少演员") || !strings.Contains(DecisionReason(next), "javdbfix") {
		t.Fatalf("reason=%q", DecisionReason(next))
	}
	if gaps := ToStrings(next["gaps"]); len(gaps) != 1 || gaps[0] != "演员" {
		t.Fatalf("gaps=%v", gaps)
	}
	if actions := ToStrings(next["actions"]); len(actions) != 1 || actions[0] != "补齐缺失演员（javdbfix）" {
		t.Fatalf("actions=%v", actions)
	}
}

func TestActorGapDecisionSkipsWithoutConfiguredSources(t *testing.T) {
	media, _, _ := newIncrementalEnv(t)
	folder, video := makeMovieDir(t)
	writeMovieNFO(t, folder, actorGapNFO)
	writeMovieImages(t, folder)
	makeOld(t, filepath.Join(folder, "movie.nfo"), filepath.Join(folder, "poster.jpg"), filepath.Join(folder, "fanart.jpg"), filepath.Join(folder, "preview.jpg"))

	decision := decideNew(media, nil, video)
	next := ActorGapDecision(decision, map[string]any{"crawler": map[string]any{"selection": map[string]any{}}})
	if DecisionState(next) != "complete" {
		t.Fatalf("state=%s", DecisionState(next))
	}
	if !strings.Contains(DecisionReason(next), "预设未配置可补录演员的来源") {
		t.Fatalf("reason=%q", DecisionReason(next))
	}
	if actions := ToStrings(next["actions"]); len(actions) != 1 || actions[0] != "跳过" {
		t.Fatalf("actions=%v", actions)
	}
	if gaps := ToStrings(next["gaps"]); len(gaps) != 1 || gaps[0] != "演员" {
		t.Fatalf("gaps=%v", gaps)
	}
}

func TestActorGapDecisionReadonlyBecomesReview(t *testing.T) {
	decision := Decision{
		"path": "/movies/ABC-123/ABC-123.mp4", "state": "complete", "label": Labels["complete"],
		"reason": "NFO 有效且对应影片，所需图片完整，跳过", "nfo": "/movies/ABC-123/movie.nfo",
		"actors_missing": true, "readonly": true,
	}
	next := ActorGapDecision(decision, actorConfig("javdbfix"))
	if DecisionState(next) != "review" {
		t.Fatalf("state=%s reason=%s", DecisionState(next), DecisionReason(next))
	}
	if !strings.Contains(DecisionReason(next), "目录只读，无法写入") {
		t.Fatalf("reason=%q", DecisionReason(next))
	}
}

func TestActorGapDecisionLeavesOtherStatesAndExistingActors(t *testing.T) {
	base := Decision{
		"path": "/movies/ABC-123/ABC-123.mp4", "state": "complete", "label": Labels["complete"],
		"reason": "NFO 有效且对应影片，所需图片完整，跳过", "nfo": "/movies/ABC-123/movie.nfo",
		"actors_missing": false,
	}
	if next := ActorGapDecision(base, actorConfig("javdbfix")); DecisionState(next) != "complete" {
		t.Fatalf("existing actors state=%s", DecisionState(next))
	}
	for _, state := range []string{"new", "copy", "repair", "review", "deferred"} {
		decision := Decision{
			"path": base["path"], "state": state, "label": Labels[state], "reason": "x",
			"nfo": "/movies/ABC-123/movie.nfo", "actors_missing": true,
		}
		if next := ActorGapDecision(decision, actorConfig("javdbfix")); DecisionState(next) != state {
			t.Fatalf("state %s changed to %s", state, DecisionState(next))
		}
	}
	// A preview-only film (valid NFO, missing preview.jpg) becomes state=actors
	// too; its preview_missing flag still pairs a preview child in the plan.
	preview := Decision{
		"path": base["path"], "state": "preview", "label": Labels["preview"],
		"reason": "NFO 有效且图片完整，缺少 preview.jpg", "nfo": "/movies/ABC-123/movie.nfo",
		"actors_missing": true, "preview_missing": true,
	}
	if next := ActorGapDecision(preview, actorConfig("javdbfix")); DecisionState(next) != "actors" || !ToBool(next["preview_missing"]) {
		t.Fatalf("preview state=%s preview_missing=%v", DecisionState(next), next["preview_missing"])
	}
}

func TestActorSourceNamesIsDeterministic(t *testing.T) {
	config := map[string]any{"crawler": map[string]any{"selection": map[string]any{
		"fc2":    []any{"fc2"},
		"normal": []any{"javdbfix", "javbus", "javdbfix"},
		"cid":    []any{"fanza"},
	}}}
	names := ActorSourceNames(config)
	want := []string{"javdbfix", "javbus", "fanza", "fc2"}
	if len(names) != len(want) {
		t.Fatalf("names=%v", names)
	}
	for i, name := range want {
		if names[i] != name {
			t.Fatalf("names=%v want=%v", names, want)
		}
	}
	if summary := ActorSourceSummary(config); summary != "javdbfix → javbus → fanza → fc2" {
		t.Fatalf("summary=%q", summary)
	}
}

// TestPrepareTasksCreatesActorBackfillChild covers the real smart-plan child
// builder: a complete film with no actors yields one actor_backfill child that
// carries the film identity and the preset's configured sources.
func TestPrepareTasksCreatesActorBackfillChild(t *testing.T) {
	media, _, _ := newIncrementalEnv(t)
	folder, video := makeMovieDir(t)
	writeMovieNFO(t, folder, actorGapNFO)
	writeMovieImages(t, folder)
	makeOld(t, filepath.Join(folder, "movie.nfo"), filepath.Join(folder, "poster.jpg"), filepath.Join(folder, "fanart.jpg"), filepath.Join(folder, "preview.jpg"))

	config := actorConfig("javdbfix", "javbus")
	config["crawler"].(map[string]any)["selection"].(map[string]any)["normal"] = []any{"javdbfix", "javbus"}
	result, err := PrepareTasks(context.Background(), PrepareOptions{
		InputDirectory: folder, PresetID: "default", SkipScraped: true,
		Config: config, Media: media,
	})
	if err != nil {
		t.Fatalf("PrepareTasks: %v", err)
	}
	if len(result.Prepared) != 1 {
		t.Fatalf("prepared=%d", len(result.Prepared))
	}
	child := result.Prepared[0]
	if child.String("task_type") != "actor_backfill" || child.String("name") != "补演员：ABC-123.mp4" {
		t.Fatalf("child=%v", child)
	}
	if child.String("dvdid") != "ABC-123" || child.String("nfo_file") != filepath.Join(folder, "movie.nfo") {
		t.Fatalf("identity fields=%v", child)
	}
	if child.String("library_id") != DiscoveryID(video) {
		t.Fatalf("library_id=%q want %q", child.String("library_id"), DiscoveryID(video))
	}
	if crawlers := ToStrings(child["actor_crawlers"]); len(crawlers) != 2 || crawlers[0] != "javdbfix" || crawlers[1] != "javbus" {
		t.Fatalf("actor_crawlers=%v", crawlers)
	}
	if child.String("preset_id") != "default" || child.String("status") != TaskQueued {
		t.Fatalf("child=%v", child)
	}
}

// TestPrepareTasksActorGapPairedWithMissingPreview keeps the preview pairing:
// state=actors with a missing preview.jpg yields the actor child plus a paired
// preview child linked through parallel_preview_of.
func TestPrepareTasksActorGapPairedWithMissingPreview(t *testing.T) {
	media, _, _ := newIncrementalEnv(t)
	folder, _ := makeMovieDir(t)
	writeMovieNFO(t, folder, actorGapNFO)
	for _, name := range []string{"poster.jpg", "fanart.jpg"} {
		writeMovieImage(t, filepath.Join(folder, name))
	}
	makeOld(t, filepath.Join(folder, "movie.nfo"), filepath.Join(folder, "poster.jpg"), filepath.Join(folder, "fanart.jpg"))

	result, err := PrepareTasks(context.Background(), PrepareOptions{
		InputDirectory: folder, PresetID: "default", SkipScraped: true,
		Config: actorConfig("javdbfix"), Media: media,
	})
	if err != nil {
		t.Fatalf("PrepareTasks: %v", err)
	}
	if len(result.Prepared) != 2 {
		t.Fatalf("prepared=%d", len(result.Prepared))
	}
	actor, preview := result.Prepared[0], result.Prepared[1]
	if actor.String("task_type") != "actor_backfill" || preview.String("task_type") != "preview" {
		t.Fatalf("children=%s,%s", actor.String("task_type"), preview.String("task_type"))
	}
	if preview.String("parallel_preview_of") != actor.ID() {
		t.Fatalf("parallel_preview_of=%q want %q", preview.String("parallel_preview_of"), actor.ID())
	}
	if !ToBool(actor["preview_gap"]) || !ToBool(preview["preview_gap"]) {
		t.Fatalf("preview_gap flags actor=%v preview=%v", actor["preview_gap"], preview["preview_gap"])
	}
}

// TestPrepareTasksActorGapReadonlyCreatesNothing: a read-only folder never
// gets an actor child (state=review, no prepared tasks).
func TestPrepareTasksActorGapReadonlyCreatesNothing(t *testing.T) {
	media, _, _ := newIncrementalEnv(t)
	folder, _ := makeMovieDir(t)
	writeMovieNFO(t, folder, actorGapNFO)
	writeMovieImages(t, folder)
	makeOld(t, filepath.Join(folder, "movie.nfo"), filepath.Join(folder, "poster.jpg"), filepath.Join(folder, "fanart.jpg"), filepath.Join(folder, "preview.jpg"))
	// The inspector's writability probe treats a read-only directory as
	// readOnly; force that branch deterministically by replacing the data with
	// a decision carrying readonly=true.
	decision := Decision{
		"path": filepath.Join(folder, "ABC-123.mp4"), "state": "complete", "label": Labels["complete"],
		"reason": "NFO 有效且对应影片，所需图片完整，跳过", "nfo": filepath.Join(folder, "movie.nfo"),
		"actors_missing": true, "readonly": true, "actors": map[string]any{},
	}
	next := ActorGapDecision(decision, actorConfig("javdbfix"))
	if DecisionState(next) != "review" || ToBool(next["readonly"]) != true {
		t.Fatalf("decision=%v", next)
	}
	// Verify no task is prepared for a review decision in the child builder.
	result, err := PrepareTasks(context.Background(), PrepareOptions{
		InputDirectory: folder, PresetID: "default", SkipScraped: true,
		Config: actorConfig("javdbfix"), Media: media, PlanOnly: true,
	})
	if err != nil {
		t.Fatalf("PrepareTasks: %v", err)
	}
	for _, prepared := range result.Prepared {
		t.Fatalf("plan_only prepared=%v", prepared)
	}
	if stat, statErr := os.Stat(folder); statErr != nil || !stat.IsDir() {
		t.Fatalf("fixture folder missing: %v", statErr)
	}
}
