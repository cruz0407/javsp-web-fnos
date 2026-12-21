package wire

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"javsp-go/internal/tasks"
)

// TestTaskDetailFallsBackToNFOWhenActressIsBlank guards the #215 display-sync
// path: a persisted metadata.actress list of blank/whitespace entries used to
// count as truthy, so the detail never attached the NFO actors that the actor
// backfill had just written and the film detail kept showing no actresses.
func TestTaskDetailFallsBackToNFOWhenActressIsBlank(t *testing.T) {
	app := newTestApp(t)
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)
	ctx := context.Background()

	folder := t.TempDir()
	video := filepath.Join(folder, "ABC-123.mp4")
	if err := os.WriteFile(video, []byte("video-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	nfo := `<movie>
  <title>Title</title>
  <uniqueid type="num" default="true">ABC-123</uniqueid>
  <actor><name>新补演员甲</name></actor>
  <actor><name>新补演员乙</name></actor>
</movie>`
	if err := os.WriteFile(filepath.Join(folder, "movie.nfo"), []byte(nfo), 0o644); err != nil {
		t.Fatal(err)
	}

	detailActors := func(id string) []string {
		resp, payload := client.do(t, "GET", "/api/tasks/"+id, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET detail %s status=%d body=%s", id, resp.StatusCode, payload)
		}
		var decoded map[string]any
		if err := json.Unmarshal(payload, &decoded); err != nil {
			t.Fatalf("decode detail %s: %v", id, err)
		}
		progress, _ := decoded["progress"].(map[string]any)
		metadata, _ := progress["metadata"].(map[string]any)
		return tasks.CleanActorNames(metadata["actress"])
	}

	t.Run("task row detail", func(t *testing.T) {
		const taskID = "actor-detail-task"
		task := tasks.Task{
			"id": taskID, "task_type": "scrape", "status": tasks.TaskSucceeded,
			"created_at": "2026-01-01T00:00:00+08:00", "finished_at": "2026-01-01T00:01:00+08:00",
			"source": "manual", "input_directory": video, "input_files": []any{video},
			"file_name": "ABC-123.mp4", "title": "Title", "cover_count": 1,
			"progress": map[string]any{
				"metadata": map[string]any{"dvdid": "ABC-123", "title": "Title", "actress": []any{"", "  "}},
				"output":   map[string]any{"save_dir": folder},
			},
			"log_tail": []any{
				`JAVSP_PROGRESS {"stage":"metadata","dvdid":"ABC-123","title":"Title","actress":["","  "]}`,
			},
		}
		if err := app.Tasks.Upsert(ctx, task); err != nil {
			t.Fatalf("upsert: %v", err)
		}
		if got := detailActors(taskID); !reflect.DeepEqual(got, []string{"新补演员甲", "新补演员乙"}) {
			t.Fatalf("task detail actresses=%v", got)
		}
	})

	t.Run("library record detail", func(t *testing.T) {
		const filmID = "indexed-actor-detail"
		if _, err := app.Tasks.CatalogDiscoveryMany(ctx, []map[string]any{{
			"id": filmID, "task_type": "scrape", "status": "succeeded",
			"input_directory": video, "input_files": []any{video}, "title": "Title",
			"progress": map[string]any{
				"metadata": map[string]any{"dvdid": "ABC-123", "title": "Title", "actress": []any{"   "}},
				"output":   map[string]any{"save_dir": folder},
			},
		}}); err != nil {
			t.Fatalf("catalog discovery: %v", err)
		}
		if got := detailActors(filmID); !reflect.DeepEqual(got, []string{"新补演员甲", "新补演员乙"}) {
			t.Fatalf("library detail actresses=%v", got)
		}
	})
}
