package tasks

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNFOActorsReadsMatchingNFO(t *testing.T) {
	dir := t.TempDir()
	nfo := filepath.Join(dir, "movie.nfo")
	if err := os.WriteFile(nfo, []byte(`<?xml version="1.0" encoding="utf-8"?>
<movie>
  <uniqueid type="num">ABC-123</uniqueid>
  <actor><name>旧演员甲</name></actor>
  <actor><name>旧演员乙</name></actor>
</movie>`), 0o644); err != nil {
		t.Fatal(err)
	}
	task := Task{
		"id": "task-1", "status": "succeeded", "task_type": "scrape",
		"file_organizer": map[string]any{"generated_files": []any{nfo}},
		"progress": map[string]any{
			"metadata": map[string]any{"dvdid": "ABC-123", "title": "旧标题"},
			"output":   map[string]any{"save_dir": dir},
		},
	}
	actors := NFOActors(task)
	if len(actors) != 2 || actors[0] != "旧演员甲" || actors[1] != "旧演员乙" {
		t.Fatalf("NFOActors = %v", actors)
	}
}

func TestNFOActorsRejectsMismatchedIdentity(t *testing.T) {
	dir := t.TempDir()
	nfo := filepath.Join(dir, "movie.nfo")
	if err := os.WriteFile(nfo, []byte(`<movie><uniqueid type="num">OTHER-1</uniqueid><actor><name>旧演员</name></actor></movie>`), 0o644); err != nil {
		t.Fatal(err)
	}
	task := Task{
		"id": "task-1", "status": "succeeded", "task_type": "scrape",
		"file_organizer": map[string]any{"generated_files": []any{nfo}},
		"progress": map[string]any{
			"metadata": map[string]any{"dvdid": "ABC-123", "title": "旧标题"},
			"output":   map[string]any{"save_dir": dir},
		},
	}
	if actors := NFOActors(task); len(actors) != 0 {
		t.Fatalf("mismatched NFO actors = %v", actors)
	}
}
