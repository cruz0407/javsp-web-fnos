package wire

import (
	"context"
	"encoding/json"
	"fmt"
	"javsp-go/internal/tasks"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSameMediaTimeOrderBothEntrypoints(t *testing.T) {
	root := t.TempDir()
	t.Setenv("JAVSP_FNOS_MEDIA_DIRS", root)
	a := newTestApp(t)
	s := httptest.NewServer(a.Handler)
	defer s.Close()
	client := login(t, s.URL)
	ctx := context.Background()
	r := a.Tasks.MediaTimes()
	r.SetStatFunc(func(p string) (int64, bool) {
		ns := int64(1780000000000000000)
		if filepath.Base(p) == "d.mp4" {
			ns++
		}
		return ns, true
	})
	for i, id := range []string{"z", "b", "d"} {
		p := filepath.Join(root, id, id+".mp4")
		if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(p, []byte(id), 0600); e != nil {
			t.Fatal(e)
		}
		item := tasks.Task{"id": id, "task_type": "scrape", "status": string(tasks.TaskSucceeded), "created_at": "2026-12-01T00:00:00+00:00", "finished_at": "2026-12-01T00:05:00+00:00", "artwork_override": map[string]any{"poster": "local"}, "input_directory": p, "input_files": []any{p}, "file_organizer": map[string]any{"organized_files": []any{p}}, "log_tail": []any{fmt.Sprintf(`JAVSP_PROGRESS {"stage":"metadata","title":"Film %d","dvdid":"TEST-%03d"}`, i, i)}}
		if e := a.Tasks.Upsert(ctx, item); e != nil {
			t.Fatal(e)
		}
	}
	for direction, want := range map[string]string{"asc": "b,z,d", "desc": "d,b,z"} {
		var ui, store []string
		for _, off := range []int{0, 2} {
			resp, body := client.do(t, "GET", fmt.Sprintf("/api/tasks?view=overview&sort=added_at&direction=%s&offset=%d&limit=2", direction, off), nil)
			var page struct {
				Items []struct{ ID string }
				Total int
			}
			if resp.StatusCode != 200 || json.Unmarshal(body, &page) != nil || page.Total != 3 {
				t.Fatalf("%d: %s", resp.StatusCode, body)
			}
			for _, x := range page.Items {
				ui = append(ui, x.ID)
			}
			raw, e := a.Tasks.Page(ctx, tasks.TaskFilters{View: "overview", Sort: "added_at", Direction: direction, Offset: off, Limit: 2})
			if e != nil || raw["total"] != 3 {
				t.Fatal(e, raw)
			}
			for _, x := range raw["items"].([]map[string]any) {
				store = append(store, x["id"].(string))
			}
		}
		if strings.Join(store, ",") != want || strings.Join(ui, ",") != want {
			t.Fatalf("%s: UI=%v tasks=%v", direction, ui, store)
		}
	}
}
