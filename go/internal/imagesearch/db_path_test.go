package imagesearch

import (
	"context"
	"database/sql"
	"encoding/json"
	"image/color"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func TestIndexReadsTasksDBAndGroupsVersionsByCode(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	filmDir := filepath.Join(root, "film")
	video := filepath.Join(filmDir, "ABC-123.mp4")
	poster := filepath.Join(filmDir, "poster.jpg")
	writeFile(t, video, []byte("video-bytes"))
	posterB := solidImage(800, 538, color.NRGBA{R: 210, G: 30, B: 30, A: 255})
	writeFile(t, poster, posterB)

	// A second film with the same code normalized to the same group, using
	// different bytes so it does not match the exact digest.
	otherDir := filepath.Join(root, "other")
	otherVideo := filepath.Join(otherDir, "XYZ-999.mp4")
	otherPoster := filepath.Join(otherDir, "poster.jpg")
	writeFile(t, otherVideo, []byte("other-video"))
	// Same bytes as the first poster so it matches, but a different code group.
	writeFile(t, otherPoster, posterB)

	db, err := sql.Open("sqlite", filepath.Join(dataDir, "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE TABLE library_films (id TEXT PRIMARY KEY, summary TEXT, payload TEXT)"); err != nil {
		t.Fatal(err)
	}
	insert := func(id, dir, video, code string) {
		summary := map[string]any{
			"id": id, "input_directory": video, "updated_at": "2026-01-01T00:00:00+08:00",
			"progress": map[string]any{
				"metadata": map[string]any{"dvdid": code, "title": "影片 " + id},
				"output":   map[string]any{"save_dir": dir},
			},
		}
		payload := map[string]any{
			"id": id, "input_directory": video,
			"file_organizer": map[string]any{"organized_files": []any{video}},
			"image_output":   map[string]any{"save_dir": dir},
		}
		sb, _ := json.Marshal(summary)
		pb, _ := json.Marshal(payload)
		if _, err := db.Exec("INSERT INTO library_films VALUES (?,?,?)", id, string(sb), string(pb)); err != nil {
			t.Fatal(err)
		}
	}
	// A fourth film shares the code but has its own video file (separate version).
	thirdDir := filepath.Join(root, "third")
	thirdVideo := filepath.Join(thirdDir, "ABC-123.mp4")
	writeFile(t, thirdVideo, []byte("third-video"))
	writeFile(t, filepath.Join(thirdDir, "poster.jpg"), posterB)

	insert("indexed-aaa", filmDir, video, "ABC-123")
	insert("film-bbb", filmDir, video, "ABC-123")
	insert("film-ccc", otherDir, otherVideo, "XYZ-999")
	insert("film-ddd", thirdDir, thirdVideo, "ABC-123")

	idx := NewIndex(IndexDeps{DataDir: dataDir, DB: db, ScanDelay: 1e-9, Interval: time.Hour})
	if err := idx.ScanNow(false); err != nil {
		t.Fatalf("ScanNow with DB: %v", err)
	}
	status := statusMap(t, idx.Status())
	if status["state"] != "ready" || intOfAny(status["images"]) != 4 || intOfAny(status["films"]) != 4 {
		t.Errorf("db status = %v", status)
	}
	results, apiErr := idx.Query(posterB, "image/jpeg")
	if apiErr != nil {
		t.Fatalf("query: %v", apiErr)
	}
	if len(results) != 2 {
		t.Fatalf("query results = %d, want 2 groups (same code merged, other code separate)", len(results))
	}
	// The ABC-123 group has a non-indexed primary; the same video's indexed-
	// record is absorbed into it, while the separate video is a second version.
	var first map[string]any
	for _, raw := range results {
		if m := mapOfAny(raw); m["code"] == "ABC-123" {
			first = m
			break
		}
	}
	if first == nil {
		t.Fatalf("ABC-123 group missing: %v", results)
	}
	primary := stringOfAny(first["film_id"])
	if primary != "film-bbb" && primary != "film-ddd" {
		t.Errorf("primary film = %v, want a non-indexed film (film-bbb or film-ddd)", primary)
	}
	versions := listOfAny(first["versions"])
	if len(versions) != 1 {
		t.Fatalf("versions = %v, want exactly one secondary version", versions)
	}
	secondary := stringOfAny(mapOfAny(versions[0])["film_id"])
	if secondary == primary || (secondary != "film-bbb" && secondary != "film-ddd") {
		t.Errorf("secondary version = %v, primary=%v", secondary, primary)
	}
	if mapOfAny(versions[0])["code"] != "ABC-123" || intOfAny(mapOfAny(versions[0])["score"]) == 0 {
		t.Errorf("version payload = %v", versions[0])
	}
	foundXYZ := false
	for _, raw := range results {
		m := mapOfAny(raw)
		if m["code"] == "XYZ-999" && m["film_id"] == "film-ccc" {
			foundXYZ = true
		}
		if m["film_id"] == "indexed-aaa" {
			t.Errorf("indexed record must not be a primary: %v", m)
		}
	}
	if !foundXYZ {
		t.Errorf("XYZ-999 group missing: %v", results)
	}
	_ = context.Background()
}
