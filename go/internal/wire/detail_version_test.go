package wire

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"javsp-go/internal/contracts"
	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/tasks"
)

// seedCatalogRow writes the library_films row the overview list renders, with
// its own summary.updated_at (the shape a catalog-only write leaves behind).
func seedCatalogRow(t *testing.T, app *App, taskID, video, payloadStamp, summaryStamp string) {
	t.Helper()
	db := app.Tasks.DB()
	if db == nil {
		t.Fatal("tasks.db unavailable")
	}
	payload, err := json.Marshal(map[string]any{
		"id": taskID, "status": "succeeded", "title": "版本测试",
		"input_directory": video, "input_files": []any{video}, "updated_at": payloadStamp,
	})
	if err != nil {
		t.Fatal(err)
	}
	summary, err := json.Marshal(map[string]any{
		"id": taskID, "status": "succeeded", "title": "版本测试",
		"input_directory": video, "updated_at": summaryStamp,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(context.Background(),
		`INSERT OR REPLACE INTO library_films VALUES (?,?,?)`, taskID, string(summary), string(payload)); err != nil {
		t.Fatalf("seed library_films: %v", err)
	}
}

// artworkVersionDetail bumps the catalog summary (or leaves it) and returns
// the detail payload's updated_at.
func artworkVersionDetail(t *testing.T, app *App, client *testClient, taskID, catalogStamp string) string {
	t.Helper()
	ctx := context.Background()
	if catalogStamp != "" {
		db := app.Tasks.DB()
		if db == nil {
			t.Fatal("tasks.db unavailable")
		}
		if _, err := db.ExecContext(ctx,
			`UPDATE library_films SET summary=json_set(summary,'$.updated_at',?) WHERE id=?`,
			catalogStamp, taskID); err != nil {
			t.Fatalf("bump catalog summary: %v", err)
		}
	}
	resp, payload := client.do(t, "GET", "/api/tasks/"+taskID, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET detail status=%d body=%s", resp.StatusCode, payload)
	}
	parsed, err := pyjson.ParseJSON(payload)
	if err != nil {
		t.Fatalf("decode detail: %v", err)
	}
	detail, _ := parsed.(*pyjson.OrderedMap)
	if detail == nil {
		t.Fatalf("detail is not an object: %s", payload)
	}
	// updated_at must stay a single key in its payload position.
	count := 0
	for _, key := range detail.Keys() {
		if key == "updated_at" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("detail has %d updated_at keys: %v", count, detail.Keys())
	}
	return detail.String("updated_at")
}

// TestTaskDetailArtworkVersionMatchesOverview is the 210 version-stability
// gate: the overview list (library_films.summary) and the detail
// (tasks.payload) must report the same `updated_at`, because the frontend uses
// it as the artwork cache-buster (`v` in frontend/src/artwork.ts). The 卡顿 HAR
// had 7 of 18 films where the list reported 2026-12-12 and the detail reported
// the stale 2026-11-29 payload stamp, so opening a film re-downloaded every
// artwork URL under a second version.
func TestTaskDetailArtworkVersionMatchesOverview(t *testing.T) {
	app := newTestApp(t)
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)
	ctx := context.Background()

	folder := t.TempDir()
	video := filepath.Join(folder, "VER-001.mp4")
	if err := os.WriteFile(video, []byte("video-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	const catalogStamp = "2026-12-12T18:16:31.188996+08:00"
	task := tasks.Task{
		"id":              "VER-1",
		"task_type":       "scrape",
		"status":          string(contracts.TaskSucceeded),
		"created_at":      "2026-11-29T05:36:22+08:00",
		"started_at":      "2026-11-29T05:39:20+08:00",
		"finished_at":     "2026-11-29T05:39:58+08:00",
		"updated_at":      "2026-11-29T05:39:59.173381+08:00",
		"source":          "manual",
		"input_directory": video,
		"input_files":     []any{video},
		"file_name":       "VER-001.mp4",
		"title":           "版本测试",
		"cover_count":     1,
		"fanart_count":    0,
		"return_code":     0,
		"progress": map[string]any{
			"metadata": map[string]any{"dvdid": "VER-001", "title": "版本测试"},
			"output":   map[string]any{"save_dir": folder},
			"images":   map[string]any{"cover_done": 1, "fanart_done": 0},
		},
	}
	if err := app.Tasks.Upsert(ctx, task); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	seedCatalogRow(t, app, "VER-1", video, "2026-11-29T05:39:59.173381+08:00", "2026-11-29T05:39:59.173381+08:00")

	// A manual metadata edit refreshes the catalog row only.
	if catalogStampDetail := artworkVersionDetail(t, app, client, "VER-1", catalogStamp); catalogStampDetail != catalogStamp {
		t.Fatalf("detail updated_at = %q, want the newer catalog stamp %q", catalogStampDetail, catalogStamp)
	}

	resp, payload := client.do(t, "GET", "/api/tasks?view=overview&limit=12&offset=0&sort=added_at&direction=desc", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET overview status=%d body=%s", resp.StatusCode, payload)
	}
	parsed, err := pyjson.ParseJSON(payload)
	if err != nil {
		t.Fatalf("decode overview: %v", err)
	}
	page, _ := parsed.(*pyjson.OrderedMap)
	items := page.List("items")
	var listStamp string
	for _, raw := range items {
		item, _ := raw.(*pyjson.OrderedMap)
		if item != nil && item.String("id") == "VER-1" {
			listStamp = item.String("updated_at")
		}
	}
	if listStamp == "" {
		t.Fatalf("overview page did not carry VER-1: %s", payload)
	}
	if listStamp != catalogStamp {
		t.Fatalf("overview updated_at = %q, want the catalog stamp %q", listStamp, catalogStamp)
	}
	detailStamp := artworkVersionDetail(t, app, client, "VER-1", "")
	if detailStamp != listStamp {
		t.Fatalf("overview (%q) and detail (%q) disagree on the artwork version", listStamp, detailStamp)
	}
}

// TestTaskDetailKeepsNewerPayloadVersion pins the other direction: a task
// record written after the catalog row keeps its own stamp, so an artwork
// replacement still moves the version forward.
func TestTaskDetailKeepsNewerPayloadVersion(t *testing.T) {
	app := newTestApp(t)
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)
	ctx := context.Background()

	folder := t.TempDir()
	video := filepath.Join(folder, "VER-002.mp4")
	if err := os.WriteFile(video, []byte("video-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	const payloadStamp = "2026-12-19T19:06:40+08:00"
	task := tasks.Task{
		"id":              "VER-2",
		"task_type":       "scrape",
		"status":          string(contracts.TaskSucceeded),
		"created_at":      "2026-11-29T05:36:22+08:00",
		"finished_at":     "2026-11-29T05:39:58+08:00",
		"updated_at":      payloadStamp,
		"source":          "manual",
		"input_directory": video,
		"input_files":     []any{video},
		"file_name":       "VER-002.mp4",
		"title":           "版本测试 2",
		"cover_count":     1,
		"fanart_count":    0,
		"return_code":     0,
		"progress": map[string]any{
			"metadata": map[string]any{"dvdid": "VER-002", "title": "版本测试 2"},
			"output":   map[string]any{"save_dir": folder},
			"images":   map[string]any{"cover_done": 1, "fanart_done": 0},
		},
	}
	if err := app.Tasks.Upsert(ctx, task); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	seedCatalogRow(t, app, "VER-2", video, payloadStamp, "2026-11-29T05:39:59.173381+08:00")
	got := artworkVersionDetail(t, app, client, "VER-2", "2026-11-29T05:39:59.173381+08:00")
	if got != payloadStamp {
		t.Fatalf("detail updated_at = %q, want the newer payload stamp %q", got, payloadStamp)
	}
}