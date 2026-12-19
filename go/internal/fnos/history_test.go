package fnos

import (
	"os"
	"strings"
	"testing"
)

func TestHistoryAppendLoadLimitsAndShape(t *testing.T) {
	dir := t.TempDir()
	results := make([]RunResult, 0, 205)
	for index := 0; index < 205; index++ {
		results = append(results, RunResult{Name: "film", Status: "succeeded", Detail: "ok"})
	}
	first := &Summary{DryRun: false, Mode: "manual", Scope: "incremental", Found: 205, Results: results}
	record, err := AppendHistoryRun(dir, first)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := record.Get("id")
	if text, ok := id.(string); !ok || len(text) != 32 {
		t.Fatalf("id=%v want 32 hex chars", id)
	}
	if value, _ := record.Get("results_total"); value != 205 {
		t.Fatalf("results_total=%v want 205", value)
	}
	if value, _ := record.Get("results"); len(value.([]any)) != 200 {
		t.Fatalf("results truncated len=%d want 200", len(value.([]any)))
	}
	runs, err := LoadHistoryRuns(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 {
		t.Fatalf("runs=%d want 1", len(runs))
	}
	loadedID, _ := runs[0].Get("id")
	if loadedID != id {
		t.Fatalf("loaded id=%v want %v", loadedID, id)
	}
	raw, err := os.ReadFile(HistoryPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if !strings.Contains(text, "\"results_total\": 205") || !strings.Contains(text, "\"id\": \""+id.(string)+"\"") {
		t.Fatalf("history file missing Python-shaped fields: %.200s", text)
	}
	// Keep at most 20 runs, newest first.
	for index := 0; index < 24; index++ {
		if _, err := AppendHistoryRun(dir, &Summary{DryRun: true, Mode: "manual", Scope: "incremental"}); err != nil {
			t.Fatal(err)
		}
	}
	runs, err = LoadHistoryRuns(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 20 {
		t.Fatalf("runs=%d want capped 20", len(runs))
	}
	if newest, _ := runs[0].Get("dry_run"); newest != true {
		t.Fatalf("newest record not first: %v", newest)
	}
}

func TestHistoryLoadMissingAndCorrupt(t *testing.T) {
	dir := t.TempDir()
	runs, err := LoadHistoryRuns(dir)
	if err != nil || len(runs) != 0 {
		t.Fatalf("missing file runs=%v err=%v", runs, err)
	}
	if err := os.WriteFile(HistoryPath(dir), []byte("{not-json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadHistoryRuns(dir); err == nil {
		t.Fatal("corrupt history must return an error")
	}
	// Non-list or entries without an id are ignored like history.load_runs.
	if err := os.WriteFile(HistoryPath(dir), []byte(`{"runs":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	runs, err = LoadHistoryRuns(dir)
	if err != nil || len(runs) != 0 {
		t.Fatalf("non-list runs=%v err=%v", runs, err)
	}
	if err := os.WriteFile(HistoryPath(dir), []byte(`[{"mode":"manual"},{"id":"","mode":"x"},{"id":"abc","mode":"scheduled"}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	runs, err = LoadHistoryRuns(dir)
	if err != nil || len(runs) != 1 {
		t.Fatalf("filtered runs=%v err=%v", runs, err)
	}
	if mode, _ := runs[0].Get("mode"); mode != "scheduled" {
		t.Fatalf("mode=%v", mode)
	}
}
