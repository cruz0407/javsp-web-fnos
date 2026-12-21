package tasks

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"
)

func TestCleanActorNamesNormalizesDisplayValues(t *testing.T) {
	cases := []struct {
		name  string
		value any
		want  []string
	}{
		{"nil", nil, []string{}},
		{"blank string", "   ", []string{}},
		{"plain string", " 演员甲 ", []string{"演员甲"}},
		{"empty list", []any{}, []string{}},
		{"blank and duplicate entries", []any{"", "  ", "演员甲", "演员甲", " 演员甲 ", "\t", "演员乙"}, []string{"演员甲", "演员乙"}},
		{"string slice", []string{"", " A ", "A", "B"}, []string{"A", "B"}},
		{"non string scalar", 123, []string{"123"}},
		{"map ignored", map[string]any{"name": "演员"}, []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := CleanActorNames(tc.value); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("CleanActorNames(%v)=%v want %v", tc.value, got, tc.want)
			}
		})
	}
}

func TestProgressDropsBlankActressEntries(t *testing.T) {
	lines := []string{
		`JAVSP_PROGRESS {"stage":"metadata","dvdid":"ABC-123","title":"Title","actress":["","  ","演员甲","演员甲","  演员甲  "]} `,
	}
	progress := ProgressFromLogs(lines)
	metadata := MapValue(progress["metadata"])
	if got := ToStrings(metadata["actress"]); !reflect.DeepEqual(got, []string{"演员甲"}) {
		t.Fatalf("deep progress actress=%v", metadata["actress"])
	}
	blank := ProgressFromLogs([]string{
		`JAVSP_PROGRESS {"stage":"metadata","dvdid":"ABC-123","title":"Title","actress":[""]}`,
	})
	blankMeta := MapValue(blank["metadata"])
	if _, exists := blankMeta["actress"]; exists {
		t.Fatalf("blank-only actress must not persist: %v", blankMeta)
	}
	ordered := OrderedTaskProgress(Task{"id": "t1", "log_tail": []any{
		`JAVSP_PROGRESS {"stage":"metadata","dvdid":"ABC-123","title":"Title","actress":[""," ","演员甲"]}`,
	}}, lines[0:1])
	if meta := ordered.Map("metadata"); meta != nil {
		value, ok := meta.Get("actress")
		if !ok {
			t.Fatalf("ordered actress missing: %v", meta.Keys())
		}
		if got, _ := value.([]any); !reflect.DeepEqual(got, []any{"演员甲"}) {
			t.Fatalf("ordered actress=%v", value)
		}
	}
}

func TestCatalogRecordsForVideoUsesSummaryOverlayAndPatchDedupes(t *testing.T) {
	store, _ := openTestStore(t)
	ctx := context.Background()
	folder := t.TempDir()
	video := filepath.Join(folder, "ABC-123.mp4")
	targetID := "indexed-target"
	makeRecord := func(id, taskType string, actress any, createdAt string) map[string]any {
		metadata := map[string]any{"dvdid": "ABC-123", "title": "Title"}
		if actress != nil {
			metadata["actress"] = actress
		}
		return map[string]any{
			"id": id, "task_type": taskType, "status": "succeeded", "created_at": createdAt,
			"input_directory": video, "input_files": []any{video}, "title": "Title",
			"progress": map[string]any{
				"metadata": metadata,
				"output":   map[string]any{"save_dir": folder},
			},
		}
	}
	if _, err := store.CatalogDiscoveryMany(ctx, []map[string]any{
		makeRecord(targetID, "scrape", []any{"旧缓存演员"}, "2026-01-01T00:00:00+08:00"),
		makeRecord("legacy-task", "scrape", []any{"旧任务演员"}, "2025-01-01T00:00:00+08:00"),
	}); err != nil {
		t.Fatal(err)
	}
	summary := makeRecord(targetID, "scrape", []any{"", "  "}, "2026-01-01T00:00:00+08:00")
	encodedSummary, err := json.Marshal(summary)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, "UPDATE library_films SET summary=? WHERE id=?", string(encodedSummary), targetID); err != nil {
		t.Fatal(err)
	}

	records, err := store.CatalogRecordsForVideo(ctx, video, targetID)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 {
		t.Fatalf("records=%d", len(records))
	}
	byID := map[string]Task{}
	for _, record := range records {
		byID[record.ID()] = record
	}
	target := byID[targetID]
	if target == nil {
		t.Fatalf("target record missing: %v", byID)
	}
	targetMeta := MapValue(MapValue(target["progress"])["metadata"])
	if got := CleanActorNames(targetMeta["actress"]); len(got) != 0 {
		t.Fatalf("summary blank actress should hide stale payload actors, got %v", got)
	}
	legacyMeta := MapValue(MapValue(byID["legacy-task"]["progress"])["metadata"])
	if got := CleanActorNames(legacyMeta["actress"]); !reflect.DeepEqual(got, []string{"旧任务演员"}) {
		t.Fatalf("legacy record folded away: %v", got)
	}

	updated, err := store.PatchFilmActors(ctx, []string{targetID, "legacy-task"}, []string{" 新演员 ", "", "新演员", " 新演员", "第二演员"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(updated, []string{targetID, "legacy-task"}) {
		t.Fatalf("updated=%v", updated)
	}
	for _, id := range []string{targetID, "legacy-task"} {
		detail, err := store.CatalogDetail(ctx, id)
		if err != nil || detail == nil {
			t.Fatalf("detail %s: %v", id, err)
		}
		meta := MapValue(MapValue(detail["progress"])["metadata"])
		if got := cleanActorValues(meta["actress"]); !reflect.DeepEqual(got, []string{"新演员", "第二演员"}) {
			t.Fatalf("record %s actress=%v", id, meta["actress"])
		}
	}
}

func cleanActorValues(value any) []string {
	return CleanActorNames(value)
}
