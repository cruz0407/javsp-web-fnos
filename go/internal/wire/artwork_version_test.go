package wire

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"javsp-go/internal/tasks"
)

func testMultipartBody(t *testing.T, field, filename string, content []byte) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	boundary := "----javsp-artwork-version-test"
	buf.WriteString("--" + boundary + "\r\n")
	buf.WriteString(fmt.Sprintf(`Content-Disposition: form-data; name="%s"; filename="%s"`+"\r\n", field, filename))
	buf.WriteString("Content-Type: application/octet-stream\r\n\r\n")
	buf.Write(content)
	buf.WriteString("\r\n--" + boundary + "--\r\n")
	return buf.Bytes(), "multipart/form-data; boundary=" + boundary
}

func decodeDetail(t *testing.T, client *testClient, id string) map[string]any {
	t.Helper()
	resp, payload := client.do(t, "GET", "/api/tasks/"+id, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET detail %s status=%d body=%s", id, resp.StatusCode, payload)
	}
	var decoded map[string]any
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatalf("decode detail %s: %v", id, err)
	}
	return decoded
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// TestLinkedTasksShareCanonicalArtworkVersion reproduces the 2026-12-24 HAR:
// the library overview merged an auxiliary copy task's newer updated_at into
// the film item, while the film detail and linked task detail carried different
// stamps for the same /api/tasks/<film-id>/fanart|preview URLs. Every view must
// report the owning film's canonical artwork_version, and an artwork edit must
// move all of them together.
func TestLinkedTasksShareCanonicalArtworkVersion(t *testing.T) {
	app := newTestApp(t)
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)
	ctx := context.Background()

	folder := t.TempDir()
	video := filepath.Join(folder, "VER-100.mp4")
	if err := os.WriteFile(video, []byte("video-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	poster := filepath.Join(folder, "poster.jpg")
	fanart := filepath.Join(folder, "fanart.jpg")
	writeLinkedJPEG(t, poster, 400, 538)
	writeLinkedJPEG(t, fanart, 640, 360)
	const filmID = "film-version-1"
	const copyID = "copy-version-1"
	const previewID = "preview-version-1"
	const filmStamp = "2026-12-09T20:53:00.895550+08:00"
	const copyStamp = "2026-12-12T16:49:11.084601+08:00"
	const previewStamp = "2026-12-13T08:00:00+08:00"

	film := tasks.Task{
		"id": filmID, "task_type": "scrape", "status": string(tasks.TaskSucceeded),
		"created_at": "2026-12-01T00:00:00+08:00", "finished_at": "2026-12-09T20:53:00.639941+08:00",
		"updated_at": filmStamp, "source": "manual",
		"input_directory": video, "input_files": []any{video}, "file_name": "VER-100.mp4", "title": "版本一致性",
		"cover_count": 1, "fanart_count": 1,
		"image_output": map[string]any{"save_dir": folder, "poster_file": poster, "fanart_file": fanart},
		"progress": map[string]any{
			"metadata": map[string]any{"dvdid": "VER-100", "title": "版本一致性"},
			"output":   map[string]any{"save_dir": folder, "poster_file": poster, "fanart_file": fanart},
			"images":   map[string]any{"cover_done": 1, "fanart_done": 1},
		},
		"log_tail": []any{"JAVSP_PROGRESS " + string(mustJSON(t, map[string]any{"stage": "metadata", "dvdid": "VER-100", "title": "版本一致性"})),
			"JAVSP_PROGRESS " + string(mustJSON(t, map[string]any{"stage": "output", "save_dir": folder, "poster_file": poster, "fanart_file": fanart}))},
	}
	if err := app.Tasks.Upsert(ctx, film); err != nil {
		t.Fatalf("upsert film: %v", err)
	}
	aux := func(id, taskType, stamp string) tasks.Task {
		return tasks.Task{
			"id": id, "task_type": taskType, "status": string(tasks.TaskSucceeded),
			"created_at": "2026-12-10T00:00:00+08:00", "finished_at": stamp, "updated_at": stamp,
			"source": "manual", "library_id": filmID,
			"input_directory": video, "input_files": []any{video}, "file_name": "VER-100.mp4",
			"title": "版本一致性",
			"progress": map[string]any{
				"metadata": map[string]any{"dvdid": "VER-100", "title": "版本一致性"},
				"output":   map[string]any{"save_dir": folder},
			},
			"log_tail": []any{"JAVSP_PROGRESS " + string(mustJSON(t, map[string]any{"stage": "metadata", "dvdid": "VER-100", "title": "版本一致性"})),
				"JAVSP_PROGRESS " + string(mustJSON(t, map[string]any{"stage": "output", "save_dir": folder}))},
		}
	}
	if err := app.Tasks.Upsert(ctx, aux(copyID, "copy", copyStamp)); err != nil {
		t.Fatalf("upsert copy: %v", err)
	}
	if err := app.Tasks.Upsert(ctx, aux(previewID, "preview", previewStamp)); err != nil {
		t.Fatalf("upsert preview: %v", err)
	}
	if rec, err := app.Tasks.CatalogDetail(ctx, filmID); err != nil || rec == nil {
		t.Fatalf("film catalog row missing after upsert: rec=%v err=%v", rec, err)
	}
	if got := app.Tasks.ArtworkVersion(ctx, filmID); got != filmStamp {
		t.Fatalf("store artwork version = %q, want %q", got, filmStamp)
	}

	filmDetail := decodeDetail(t, client, filmID)
	if got := filmDetail["artwork_version"]; got != filmStamp {
		t.Fatalf("film artwork_version = %v, want %q", got, filmStamp)
	}
	for _, entry := range []struct{ id, stamp string }{{copyID, copyStamp}, {previewID, previewStamp}} {
		detail := decodeDetail(t, client, entry.id)
		if detail["linked_film_id"] != filmID || detail["linked_film_status"] != "available" {
			t.Fatalf("%s linked film = %v/%v reason=%v", entry.id, detail["linked_film_id"], detail["linked_film_status"], detail["linked_film_reason"])
		}
		if detail["updated_at"] != entry.stamp {
			t.Fatalf("%s own updated_at = %v, want %q", entry.id, detail["updated_at"], entry.stamp)
		}
		if detail["artwork_version"] != filmStamp {
			t.Fatalf("%s artwork_version = %v, want film canonical %q", entry.id, detail["artwork_version"], filmStamp)
		}
	}

	// The overview merges the aux rows by video path; updated_at may track the
	// newest sibling, but the artwork version must stay the owning film's.
	resp, payload := client.do(t, "GET", "/api/tasks?view=overview&limit=12&offset=0&sort=added_at&direction=desc", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("overview status=%d body=%s", resp.StatusCode, payload)
	}
	var page struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(payload, &page); err != nil {
		t.Fatalf("decode overview: %v", err)
	}
	found := false
	for _, item := range page.Items {
		if item["id"] != filmID {
			continue
		}
		found = true
		if item["artwork_version"] != filmStamp {
			t.Fatalf("overview artwork_version = %v, want %q", item["artwork_version"], filmStamp)
		}
		if item["updated_at"] == filmStamp {
			t.Fatalf("overview fixture did not merge a newer sibling stamp (updated_at=%v)", item["updated_at"])
		}
	}
	if !found {
		t.Fatalf("overview did not include %s: %s", filmID, payload)
	}

	// Replacing the cover through the artwork endpoint moves the canonical
	// version forward for the film and every linked task view.
	replacement := filepath.Join(t.TempDir(), "new-cover.jpg")
	writeLinkedJPEG(t, replacement, 500, 600)
	content, err := os.ReadFile(replacement)
	if err != nil {
		t.Fatal(err)
	}
	body, contentType := testMultipartBody(t, "file", "new-cover.jpg", content)
	putReq, err := http.NewRequest("PUT", server.URL+"/api/tasks/"+filmID+"/artwork/cover/0", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	putReq.Header.Set("Content-Type", contentType)
	putReq.AddCookie(client.cookie)
	putResp, err := http.DefaultClient.Do(putReq)
	if err != nil {
		t.Fatalf("PUT artwork: %v", err)
	}
	putResp.Body.Close()
	if putResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT artwork status=%d", putResp.StatusCode)
	}

	updatedFilm := decodeDetail(t, client, filmID)
	updatedCopy := decodeDetail(t, client, copyID)
	newVersion, _ := updatedFilm["artwork_version"].(string)
	oldTime, oldOK := tasks.ParseTimestamp(filmStamp)
	newTime, newOK := tasks.ParseTimestamp(newVersion)
	if newVersion == "" || newVersion == filmStamp || !oldOK || !newOK || newTime <= oldTime {
		t.Fatalf("artwork version did not move forward: %q", newVersion)
	}
	if updatedCopy["artwork_version"] != newVersion {
		t.Fatalf("linked copy artwork_version = %v, want updated %q", updatedCopy["artwork_version"], newVersion)
	}
}

// TestRunningTaskDetailArtworkVersionStaysStable covers the active-task poll:
// progress persists rewrite updated_at every 500ms, but artwork_version must
// stay fixed so the frontend does not re-download images or reset the strip.
func TestRunningTaskDetailArtworkVersionStaysStable(t *testing.T) {
	app := newTestApp(t)
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)
	ctx := context.Background()

	folder := t.TempDir()
	video := filepath.Join(folder, "RUN-100.mp4")
	if err := os.WriteFile(video, []byte("video-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	const taskID = "running-version-1"
	task := tasks.Task{
		"id": taskID, "task_type": "scrape", "status": string(tasks.TaskRunning),
		"created_at": "2026-12-01T00:00:00+08:00", "updated_at": "2026-12-01T00:00:01+08:00",
		"source": "manual", "input_directory": video, "input_files": []any{video}, "file_name": "RUN-100.mp4",
		"progress": map[string]any{"metadata": map[string]any{"dvdid": "RUN-100", "title": "运行中影片"}},
	}
	if err := app.Tasks.Upsert(ctx, task); err != nil {
		t.Fatalf("upsert running task: %v", err)
	}
	first := decodeDetail(t, client, taskID)
	if first["artwork_version"] != "" {
		t.Fatalf("running task artwork_version = %v, want empty stable stamp", first["artwork_version"])
	}
	task["updated_at"] = "2026-12-01T00:00:02+08:00"
	task["progress"] = map[string]any{"metadata": map[string]any{"dvdid": "RUN-100", "title": "运行中影片"}, "images": map[string]any{"fanart_done": 1}}
	if err := app.Tasks.Upsert(ctx, task); err != nil {
		t.Fatalf("upsert progress update: %v", err)
	}
	second := decodeDetail(t, client, taskID)
	if second["updated_at"] != "2026-12-01T00:00:02+08:00" {
		t.Fatalf("updated_at did not move: %v", second["updated_at"])
	}
	if second["artwork_version"] != first["artwork_version"] {
		t.Fatalf("progress poll changed artwork_version: %v -> %v", first["artwork_version"], second["artwork_version"])
	}
}
