package tasks

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// actorlessNFO is a valid NFO with no <actor> element: the #215 actor gap.
const actorlessNFO = `<movie>
  <title>Title</title>
  <plot>Plain plot</plot>
  <uniqueid type="num" default="true">ABC-123</uniqueid>
</movie>`

// seedPreUpgradeScanCache stores the row an earlier build (#215 absent) wrote
// for the unchanged folder: directory signature version 4 and a "complete"
// verdict without any actor fields.
func seedPreUpgradeScanCache(t *testing.T, media *MediaIndex, store *TaskStore, config map[string]any, folder, video string) {
	t.Helper()
	inspector := NewInspector(InspectorConfig{Media: media, Tasks: store, Config: config})
	entries, err := inspector.directorySignature(folder)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := DumpJSON([]string{PathKey(video)})
	if err != nil {
		t.Fatal(err)
	}
	oldSignature, err := DumpJSON([]any{4, extraFanartsEnabled(config), entries})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(oldSignature, "[4,true,") {
		t.Fatalf("old signature shape=%q", oldSignature)
	}
	oldDecision := map[string]any{
		"state": "complete", "label": Labels["complete"],
		"reason": "NFO 有效且对应影片，所需图片完整，跳过",
		"metadata_valid": true, "nfo": filepath.Join(folder, "movie.nfo"),
		"path": video, "name": filepath.Base(video),
		"files": []any{video}, "members": []any{},
	}
	if _, err := media.ScanCache(context.Background(), scope, oldSignature, oldDecision); err != nil {
		t.Fatal(err)
	}
}

// TestClassifyGroupReclassifiesWhenScanCachePredatesActorGap reproduces the
// upgrade path in NAS shape: a directory that an earlier build cached as
// "complete" (directory signature [4, extra, entries], decision without the
// actor fields) stays byte-identical on disk. The first skip-scraped scan
// after the upgrade must not serve that stale verdict: the unchanged NFO has
// no actors, so the group has to be reclassified and turn into the actor-only
// backfill (no NFO edit, no manual cache clear required).
func TestClassifyGroupReclassifiesWhenScanCachePredatesActorGap(t *testing.T) {
	ctx := context.Background()
	media, store, _ := newIncrementalEnv(t)
	config := actorConfig("javdbfix")
	folder, video := makeMovieDir(t)
	nfo := writeMovieNFO(t, folder, actorlessNFO)
	writeMovieImages(t, folder)
	makeOld(t, nfo, filepath.Join(folder, "poster.jpg"), filepath.Join(folder, "fanart.jpg"), filepath.Join(folder, "preview.jpg"))
	seedPreUpgradeScanCache(t, media, store, config, folder, video)

	inspector := NewInspector(InspectorConfig{Media: media, Tasks: store, Config: config})
	decision, err := inspector.ClassifyGroup(ctx, []string{video}, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if DecisionState(decision) == "complete" && !ToBool(decision["actors_missing"]) {
		t.Fatalf("stale pre-upgrade scan_cache verdict reused: %v", decision)
	}
	if !ToBool(decision["actors_missing"]) || len(ToStrings(decision["nfo_actors"])) != 0 {
		t.Fatalf("actor gap not detected: %v", decision)
	}
	gap := ActorGapDecision(decision, config)
	if DecisionState(gap) != "actors" {
		t.Fatalf("actor gap state=%s reason=%s", DecisionState(gap), DecisionReason(gap))
	}

	// The refreshed row is keyed by the new signature version, so the stale
	// v4 row cannot answer again, while the refreshed row keeps the gap.
	scope, err := DumpJSON([]string{PathKey(video)})
	if err != nil {
		t.Fatal(err)
	}
	entries, err := inspector.directorySignature(folder)
	if err != nil {
		t.Fatal(err)
	}
	oldSignature, err := DumpJSON([]any{4, extraFanartsEnabled(config), entries})
	if err != nil {
		t.Fatal(err)
	}
	if stale, _ := media.ScanCache(ctx, scope, oldSignature, nil); stale != nil {
		t.Fatalf("stale v4 row still answers: %v", stale)
	}
	reopened := NewInspector(InspectorConfig{Media: media, Tasks: store, Config: config})
	second, err := reopened.ClassifyGroup(ctx, []string{video}, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if !ToBool(second["actors_missing"]) || DecisionState(ActorGapDecision(second, config)) != "actors" {
		t.Fatalf("refreshed cache lost the actor gap: %v", second)
	}
}

// TestPrepareTasksCreatesActorBackfillAfterStaleUpgradeCache drives the real
// skip_scraped scan entry (PlanOnly=false, so scan_cache is read) against the
// pre-upgrade cached row: the prepared child must be the actor-only backfill,
// not an empty "all scraped" skip.
func TestPrepareTasksCreatesActorBackfillAfterStaleUpgradeCache(t *testing.T) {
	ctx := context.Background()
	media, store, _ := newIncrementalEnv(t)
	config := actorConfig("javdbfix")
	folder, video := makeMovieDir(t)
	nfo := writeMovieNFO(t, folder, actorlessNFO)
	writeMovieImages(t, folder)
	makeOld(t, nfo, filepath.Join(folder, "poster.jpg"), filepath.Join(folder, "fanart.jpg"), filepath.Join(folder, "preview.jpg"))
	seedPreUpgradeScanCache(t, media, store, config, folder, video)

	result, err := PrepareTasks(ctx, PrepareOptions{
		InputDirectory: folder, PresetID: "default", SkipScraped: true,
		Config: config, Media: media, Tasks: store,
	})
	if err != nil {
		t.Fatalf("PrepareTasks: %v", err)
	}
	if len(result.Prepared) != 1 || result.Prepared[0].String("task_type") != "actor_backfill" {
		t.Fatalf("prepared=%v", result.Prepared)
	}
	child := result.Prepared[0]
	if child.String("dvdid") != "ABC-123" || child.String("nfo_file") != nfo {
		t.Fatalf("child identity=%v", child)
	}
	if child.String("library_id") != DiscoveryID(video) {
		t.Fatalf("library_id=%q want %q", child.String("library_id"), DiscoveryID(video))
	}
}

// TestClassifyGroupRefreshesScanCacheAfterActorBackfill: once the actors are
// written into the NFO the directory signature changes, the group is complete
// again and no second actor_backfill is planned.
func TestClassifyGroupRefreshesScanCacheAfterActorBackfill(t *testing.T) {
	ctx := context.Background()
	media, store, _ := newIncrementalEnv(t)
	config := actorConfig("javdbfix")
	folder, video := makeMovieDir(t)
	nfo := writeMovieNFO(t, folder, actorlessNFO)
	writeMovieImages(t, folder)
	makeOld(t, nfo, filepath.Join(folder, "poster.jpg"), filepath.Join(folder, "fanart.jpg"), filepath.Join(folder, "preview.jpg"))

	inspector := NewInspector(InspectorConfig{Media: media, Tasks: store, Config: config})
	first, err := inspector.ClassifyGroup(ctx, []string{video}, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if DecisionState(ActorGapDecision(first, config)) != "actors" {
		t.Fatalf("before backfill state=%s", DecisionState(first))
	}

	filled := strings.Replace(actorlessNFO, "</movie>", "  <actor><name>Actor A</name></actor>\n</movie>", 1)
	writeMovieNFO(t, folder, filled)
	makeOld(t, nfo)
	reopened := NewInspector(InspectorConfig{Media: media, Tasks: store, Config: config})
	second, err := reopened.ClassifyGroup(ctx, []string{video}, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if DecisionState(second) != "complete" || ToBool(second["actors_missing"]) {
		t.Fatalf("after backfill decision=%v", second)
	}
	if DecisionState(ActorGapDecision(second, config)) != "complete" {
		t.Fatalf("after backfill actor gap still pending: %v", second)
	}
}