package wire

import (
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"javsp-go/internal/artwork"
	"javsp-go/internal/tasks"
)

func writeLinkedJPEG(t *testing.T, path string, w, h int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for x := 0; x < w; x++ {
		for y := 0; y < h; y++ {
			img.Set(x, y, color.NRGBA{R: uint8(40 + x%200), G: uint8(60 + y%150), B: 90, A: 255})
		}
	}
	if err := jpeg.Encode(file, img, &jpeg.Options{Quality: 90}); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

type linkedFilmFixture struct {
	app       *App
	server    *httptest.Server
	client    *testClient
	folder    string
	video     string
	filmID    string
	poster    string
	fanart    string
	preview   string
	store     *tasks.TaskStore
	ctx       context.Context
	seedError error
}

func newLinkedFilmFixture(t *testing.T) *linkedFilmFixture {
	t.Helper()
	app := newTestApp(t)
	t.Cleanup(func() { artwork.ConfigureStillDecisionStore("") })
	server := httptest.NewServer(app.Handler)
	t.Cleanup(server.Close)
	client := login(t, server.URL)
	folder := t.TempDir()
	video := filepath.Join(folder, "NMSL-026.mp4")
	if err := os.WriteFile(video, []byte("video-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	poster := filepath.Join(folder, "poster.jpg")
	fanart := filepath.Join(folder, "extrafanart", "1.jpg")
	preview := filepath.Join(folder, "preview.jpg")
	writeLinkedJPEG(t, poster, 400, 538)
	writeLinkedJPEG(t, fanart, 640, 360)
	writeLinkedJPEG(t, preview, 64, 36)
	const filmID = "film-success-1"
	metadataEvent, _ := json.Marshal(map[string]any{
		"stage": "metadata", "dvdid": "NMSL-026", "title": "既存片名", "actress": []any{"既存演员"}, "plot": "既存简介",
	})
	outputEvent, _ := json.Marshal(map[string]any{
		"stage": "output", "save_dir": folder, "poster_file": poster, "fanart_file": fanart,
	})
	film := tasks.Task{
		"id": filmID, "task_type": "scrape", "status": tasks.TaskSucceeded,
		"created_at": "2026-01-01T00:00:00+08:00", "finished_at": "2026-01-01T00:01:00+08:00",
		"source": "manual", "input_directory": video, "input_files": []any{video},
		"file_name": "NMSL-026.mp4", "title": "既存片名", "cover_count": 1, "fanart_count": 1,
		"progress": map[string]any{
			"metadata": map[string]any{"dvdid": "NMSL-026", "title": "既存片名", "actress": []any{"既存演员"}, "plot": "既存简介"},
			"output": map[string]any{
				"save_dir": folder, "poster_file": poster, "fanart_file": fanart,
			},
		},
		"log_tail": []any{
			"JAVSP_PROGRESS " + string(metadataEvent),
			"JAVSP_PROGRESS " + string(outputEvent),
		},
	}
	if err := app.Tasks.Upsert(context.Background(), film); err != nil {
		t.Fatal(err)
	}
	return &linkedFilmFixture{
		app: app, server: server, client: client, folder: folder, video: video,
		filmID: filmID, poster: poster, fanart: fanart, preview: preview,
		store: app.Tasks, ctx: context.Background(),
	}
}

func (f *linkedFilmFixture) upsertTask(t *testing.T, task tasks.Task) {
	t.Helper()
	if err := f.store.Upsert(f.ctx, task); err != nil {
		t.Fatal(err)
	}
}

func (f *linkedFilmFixture) detail(t *testing.T, id string) map[string]any {
	t.Helper()
	resp, payload := f.client.do(t, "GET", "/api/tasks/"+id, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET detail %s status=%d body=%s", id, resp.StatusCode, payload)
	}
	var decoded map[string]any
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatalf("decode detail: %v", err)
	}
	return decoded
}

func linkedTestMetadata(detail map[string]any) map[string]any {
	progress, _ := detail["progress"].(map[string]any)
	metadata, _ := progress["metadata"].(map[string]any)
	return metadata
}

// TestLinkedFilmFallbackResolvesExistingLibraryRecord reproduces the incident:
// a copy task whose library_id is the discovery hash (or empty) while the film
// record lives under the scrape task id. The detail must resolve the existing
// record by video path and expose its artwork/metadata/preview instead of
// claiming the linked record no longer exists.
func TestLinkedFilmFallbackResolvesExistingLibraryRecord(t *testing.T) {
	cases := []struct {
		name      string
		libraryID func(f *linkedFilmFixture) string
	}{
		{"stale discovery library_id", func(f *linkedFilmFixture) string { return tasks.DiscoveryID(f.video) }},
		{"empty library_id", func(f *linkedFilmFixture) string { return "" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newLinkedFilmFixture(t)
			const copyID = "copy-failed-1"
			f.upsertTask(t, tasks.Task{
				"id": copyID, "task_type": "copy", "status": tasks.TaskFailed,
				"created_at": "2026-01-02T00:00:00+08:00", "finished_at": "2026-01-02T00:01:00+08:00",
				"source": "manual", "input_directory": f.video, "input_files": []any{f.video},
				"file_name": "NMSL-026.mp4", "title": "",
				"library_id": tc.libraryID(f),
				"error":      "抓取简介失败，已保留原有资料",
				"progress":   map[string]any{"metadata": map[string]any{"dvdid": "NMSL-026", "title": ""}},
			})
			detail := f.detail(t, copyID)
			if detail["linked_film_status"] != "available" {
				t.Fatalf("linked_film_status=%v reason=%v", detail["linked_film_status"], detail["linked_film_reason"])
			}
			if detail["linked_film_id"] != f.filmID {
				t.Fatalf("linked_film_id=%v want %s", detail["linked_film_id"], f.filmID)
			}
			if got := detail["linked_cover_count"]; got != float64(1) {
				t.Fatalf("linked_cover_count=%v", got)
			}
			if got := detail["linked_fanart_count"]; got != float64(1) {
				t.Fatalf("linked_fanart_count=%v", got)
			}
			meta := linkedTestMetadata(detail)
			if meta["title"] != "既存片名" || meta["plot"] != "既存简介" {
				t.Fatalf("metadata not merged from linked film: %v", meta)
			}
			if detail["preview_status"] != "done" {
				t.Fatalf("preview_status=%v", detail["preview_status"])
			}
			// The failure reason stays as is.
			if detail["error"] != "抓取简介失败，已保留原有资料" || detail["status"] != "failed" {
				t.Fatalf("failure state changed: status=%v error=%v", detail["status"], detail["error"])
			}
			// Artwork must be accessible through the linked film id.
			resp, _ := f.client.do(t, "GET", "/api/tasks/"+f.filmID+"/cover/0", nil)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("cover status=%d", resp.StatusCode)
			}
			resp, _ = f.client.do(t, "GET", "/api/tasks/"+f.filmID+"/fanart/0", nil)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("fanart status=%d", resp.StatusCode)
			}
			resp, _ = f.client.do(t, "GET", "/api/tasks/"+f.filmID+"/preview", nil)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("preview status=%d", resp.StatusCode)
			}
			// The backfill task id itself also serves the existing film's preview
			// and artwork (old clients / direct URLs).
			for _, path := range []string{"/preview/status", "/preview", "/fanart/0"} {
				resp, body := f.client.do(t, "GET", "/api/tasks/"+copyID+path, nil)
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("backfill %s status=%d body=%s", path, resp.StatusCode, body)
				}
			}
		})
	}
}

// TestLinkedFilmBackfillsStaleLibraryIDOnce proves a unique trusted path match
// backfills the task's library_id so downstream writes (copy plot update) use
// the surviving film record id.
func TestLinkedFilmBackfillsStaleLibraryIDOnce(t *testing.T) {
	f := newLinkedFilmFixture(t)
	const copyID = "copy-backfill-1"
	stale := tasks.DiscoveryID(f.video)
	f.upsertTask(t, tasks.Task{
		"id": copyID, "task_type": "copy", "status": tasks.TaskFailed,
		"input_directory": f.video, "input_files": []any{f.video}, "library_id": stale,
		"progress": map[string]any{"metadata": map[string]any{"dvdid": "NMSL-026"}},
	})
	_ = f.detail(t, copyID)
	record, err := f.store.Record(f.ctx, copyID, false)
	if err != nil || record == nil {
		t.Fatalf("record: %v %v", record, err)
	}
	if record.String("library_id") != f.filmID {
		t.Fatalf("library_id not backfilled: %q", record.String("library_id"))
	}
}

// TestLinkedFilmMissingAndAmbiguousStayMissing verifies no record and
// ambiguous code matches keep the explicit missing status.
func TestLinkedFilmMissingAndAmbiguousStayMissing(t *testing.T) {
	t.Run("no record", func(t *testing.T) {
		f := newLinkedFilmFixture(t)
		otherDir := t.TempDir()
		otherVideo := filepath.Join(otherDir, "ZZZ-999.mp4")
		if err := os.WriteFile(otherVideo, []byte("bytes"), 0o644); err != nil {
			t.Fatal(err)
		}
		f.upsertTask(t, tasks.Task{
			"id": "copy-none", "task_type": "copy", "status": tasks.TaskFailed,
			"input_directory": otherVideo, "input_files": []any{otherVideo},
			"progress": map[string]any{"metadata": map[string]any{"dvdid": "ZZZ-999"}},
		})
		detail := f.detail(t, "copy-none")
		if detail["linked_film_status"] != "missing" {
			t.Fatalf("linked_film_status=%v", detail["linked_film_status"])
		}
		if detail["linked_film_reason"] == "" {
			t.Fatalf("missing reason empty")
		}
	})
	t.Run("ambiguous code", func(t *testing.T) {
		f := newLinkedFilmFixture(t)
		// A second distinct film with the same code but another video path.
		otherDir := t.TempDir()
		otherVideo := filepath.Join(otherDir, "NMSL-026-copy.mp4")
		if err := os.WriteFile(otherVideo, []byte("bytes"), 0o644); err != nil {
			t.Fatal(err)
		}
		f.upsertTask(t, tasks.Task{
			"id": "film-other", "task_type": "scrape", "status": tasks.TaskSucceeded,
			"input_directory": otherVideo, "input_files": []any{otherVideo},
			"progress": map[string]any{
				"metadata": map[string]any{"dvdid": "NMSL-026", "title": "另一部"},
				"output":   map[string]any{"save_dir": otherDir},
			},
		})
		thirdDir := t.TempDir()
		thirdVideo := filepath.Join(thirdDir, "NMSL-026.mkv")
		if err := os.WriteFile(thirdVideo, []byte("bytes"), 0o644); err != nil {
			t.Fatal(err)
		}
		f.upsertTask(t, tasks.Task{
			"id": "copy-ambiguous", "task_type": "copy", "status": tasks.TaskFailed,
			"input_directory": thirdVideo, "input_files": []any{thirdVideo},
			"progress": map[string]any{"metadata": map[string]any{"dvdid": "NMSL-026"}},
		})
		detail := f.detail(t, "copy-ambiguous")
		if detail["linked_film_status"] != "missing" {
			t.Fatalf("ambiguous match must stay missing, got %v id=%v", detail["linked_film_status"], detail["linked_film_id"])
		}
	})
}

// TestLinkedFilmAppliesToAllAuxiliaryTaskTypes covers actor_backfill,
// artwork_repair and preview tasks using the same resolution/display fields.
func TestLinkedFilmAppliesToAllAuxiliaryTaskTypes(t *testing.T) {
	for _, taskType := range []string{"actor_backfill", "artwork_repair", "preview"} {
		t.Run(taskType, func(t *testing.T) {
			f := newLinkedFilmFixture(t)
			id := taskType + "-1"
			f.upsertTask(t, tasks.Task{
				"id": id, "task_type": taskType, "status": tasks.TaskFailed,
				"input_directory": f.video, "input_files": []any{f.video},
				"library_id": tasks.DiscoveryID(f.video),
				"progress":   map[string]any{"metadata": map[string]any{"dvdid": "NMSL-026"}},
			})
			detail := f.detail(t, id)
			if detail["linked_film_status"] != "available" || detail["linked_film_id"] != f.filmID {
				t.Fatalf("linked=%v id=%v reason=%v", detail["linked_film_status"], detail["linked_film_id"], detail["linked_film_reason"])
			}
			if detail["linked_cover_count"] != float64(1) || detail["linked_fanart_count"] != float64(1) {
				t.Fatalf("counts cover=%v fanart=%v", detail["linked_cover_count"], detail["linked_fanart_count"])
			}
			if linkedTestMetadata(detail)["title"] != "既存片名" {
				t.Fatalf("metadata title=%v", linkedTestMetadata(detail)["title"])
			}
		})
	}
}

// TestLinkedFilmMetadataOverrideWins guards manual overrides on the existing
// film record taking priority over source-provided values while keeping task
// progress/fields intact.
func TestLinkedFilmMetadataOverrideWins(t *testing.T) {
	f := newLinkedFilmFixture(t)
	if _, err := f.store.DB().ExecContext(f.ctx, `UPDATE library_films SET payload=json_set(payload,'$.metadata_override.plot','人工简介','$.progress.metadata.plot','旧简介') WHERE id=?`, f.filmID); err != nil {
		t.Fatal(err)
	}
	f.upsertTask(t, tasks.Task{
		"id": "copy-override", "task_type": "copy", "status": tasks.TaskFailed,
		"input_directory": f.video, "input_files": []any{f.video},
		"progress": map[string]any{"metadata": map[string]any{"dvdid": "NMSL-026"}},
	})
	detail := f.detail(t, "copy-override")
	if detail["linked_film_status"] != "available" {
		t.Fatalf("linked=%v reason=%v", detail["linked_film_status"], detail["linked_film_reason"])
	}
	if got := linkedTestMetadata(detail)["plot"]; got != "人工简介" {
		t.Fatalf("manual override must win, plot=%v", got)
	}
}

// TestLibraryRepairReassignsBackfillLibraryID guards the cleanup layer root
// cause: repair_catalog collapses an indexed- duplicate into the surviving
// scrape record; a backfill task still holding the removed indexed- id must be
// re-pointed (and its detail must keep showing the film) instead of dangling.
func TestLibraryRepairReassignsBackfillLibraryID(t *testing.T) {
	f := newLinkedFilmFixture(t)
	const copyID = "copy-repair-1"
	indexedID := tasks.DiscoveryID(f.video)
	f.upsertTask(t, tasks.Task{
		"id": copyID, "task_type": "copy", "status": tasks.TaskFailed,
		"input_directory": f.video, "input_files": []any{f.video}, "library_id": indexedID,
		"progress": map[string]any{"metadata": map[string]any{"dvdid": "NMSL-026"}},
	})
	// A discovery duplicate under the indexed- hash (same video/folder/code).
	if _, err := f.store.DB().ExecContext(f.ctx, `INSERT OR REPLACE INTO library_films VALUES (?,?,?)`, indexedID,
		`{"id":"`+indexedID+`","status":"succeeded","input_directory":"`+escapedJSON(f.video)+`","input_files":["`+escapedJSON(f.video)+`"],"progress":{"metadata":{"dvdid":"NMSL-026","title":"旧索引"},"output":{"save_dir":"`+escapedJSON(f.folder)+`"}}}`,
		`{"id":"`+indexedID+`","status":"succeeded","input_directory":"`+escapedJSON(f.video)+`","input_files":["`+escapedJSON(f.video)+`"],"progress":{"metadata":{"dvdid":"NMSL-026","title":"旧索引"},"output":{"save_dir":"`+escapedJSON(f.folder)+`"}}}`); err != nil {
		t.Fatal(err)
	}
	resp, payload := f.client.do(t, "POST", "/api/library/repair", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("repair status=%d body=%s", resp.StatusCode, payload)
	}
	if rec, err := f.store.CatalogDetail(f.ctx, indexedID); err != nil || rec != nil {
		t.Fatalf("indexed duplicate should be removed: rec=%v err=%v repair=%s", rec, err, payload)
	}
	record, err := f.store.Record(f.ctx, copyID, false)
	if err != nil || record == nil {
		t.Fatalf("record: %v %v", record, err)
	}
	if record.String("library_id") != f.filmID {
		t.Fatalf("library_id after repair=%q want %s", record.String("library_id"), f.filmID)
	}
	detail := f.detail(t, copyID)
	if detail["linked_film_status"] != "available" || detail["linked_film_id"] != f.filmID {
		t.Fatalf("linked=%v id=%v reason=%v", detail["linked_film_status"], detail["linked_film_id"], detail["linked_film_reason"])
	}
}

func escapedJSON(value string) string {
	raw, _ := json.Marshal(value)
	return string(raw[1 : len(raw)-1])
}
