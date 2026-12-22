package wire

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"javsp-go/internal/tasks"
)

// TestOverviewShowsSingleSucceededFilmImmediately is the 234 library visibility
// check: after the overview cache was warmed with the empty library, one task
// of a still-running batch succeeds and writes its library_films record; the
// very next overview request must contain that film (the per-task write bumps
// library_revision_v1, so the cached collection/response is not reused).
func TestOverviewShowsSingleSucceededFilmImmediately(t *testing.T) {
	app := newTestApp(t)
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)

	overviewIDs := func(payload []byte) []string {
		t.Helper()
		var page map[string]any
		if err := json.Unmarshal(payload, &page); err != nil {
			t.Fatalf("decode overview: %v", err)
		}
		ids := []string{}
		if items, ok := page["items"].([]any); ok {
			for _, raw := range items {
				if item, ok := raw.(map[string]any); ok {
					if id, ok := item["id"].(string); ok {
						ids = append(ids, id)
					}
				}
			}
		}
		return ids
	}

	resp, payload := client.do(t, "GET", "/api/tasks?view=overview", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("overview status=%d body=%s", resp.StatusCode, payload)
	}
	if ids := overviewIDs(payload); len(ids) != 0 {
		t.Fatalf("warm overview items=%v want empty", ids)
	}

	// One film of the batch finishes while the rest of the batch is still queued.
	item := tasks.Task{
		"id": "film-landed", "task_type": "scrape", "status": string(tasks.TaskSucceeded),
		"created_at": "2026-12-01T00:00:00+00:00", "finished_at": "2026-12-01T00:05:00+00:00",
		"input_directory": "/videos/ABC-123.mp4", "input_files": []any{"/videos/ABC-123.mp4"},
		"log_tail": []any{`JAVSP_PROGRESS {"stage":"metadata","title":"ABC-123 标题","dvdid":"ABC-123"}`},
	}
	if err := app.Tasks.Upsert(context.Background(), item); err != nil {
		t.Fatalf("upsert succeeded scrape task: %v", err)
	}

	resp, payload = client.do(t, "GET", "/api/tasks?view=overview", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("overview after landing status=%d body=%s", resp.StatusCode, payload)
	}
	ids := overviewIDs(payload)
	if len(ids) != 1 || ids[0] != "film-landed" {
		t.Fatalf("overview items=%v want [film-landed] (single task completion must be visible before the batch ends)", ids)
	}
}
