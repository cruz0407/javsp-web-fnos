package taskscan

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"javsp-go/internal/tasks"
)

func TestScrapeStatusDirectoryAndFiles(t *testing.T) {
	env := newTestEnv(t)
	movieDir, video := makeMovieDir(t, env.root, "movies", "ABC-123")

	rec := env.do(http.MethodPost, "/api/scrape-status", map[string]any{"path": movieDir})
	if rec.Code != http.StatusOK {
		t.Fatalf("scrape-status = %d %s", rec.Code, rec.Body.String())
	}
	body := decodeJSONMap(t, rec)
	if body["path"] != tasks.AbsPath(movieDir) || body["is_dir"] != true || body["error"] != "" {
		t.Fatalf("status header=%v", body)
	}
	if body["algorithm"] != "smart-incremental-v1" || body["total"].(float64) != 1 ||
		body["scraped"].(float64) != 0 || body["unscraped"].(float64) != 1 {
		t.Fatalf("status counts=%v", body)
	}
	counts := body["counts"].(map[string]any)
	if counts["new"].(float64) != 1 {
		t.Fatalf("counts=%v", counts)
	}
	items := body["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items=%v", items)
	}
	item := items[0].(map[string]any)
	if item["state"] != "new" || item["label"] != "新影片" || item["path"] != video || item["scraped"] != false {
		t.Fatalf("item=%v", item)
	}

	// Complete the movie: scraped counts flip.
	writeCompleteMovie(t, movieDir)
	rec = env.do(http.MethodPost, "/api/scrape-status", map[string]any{"path": movieDir})
	body = decodeJSONMap(t, rec)
	if body["scraped"].(float64) != 1 || body["unscraped"].(float64) != 0 {
		t.Fatalf("complete status=%v", body)
	}
	counts = body["counts"].(map[string]any)
	if counts["complete"].(float64) != 1 {
		t.Fatalf("complete counts=%v", counts)
	}
	item = body["items"].([]any)[0].(map[string]any)
	if item["state"] != "complete" || item["scraped"] != true {
		t.Fatalf("complete item=%v", item)
	}

	// Explicit manifest scan of the same directory reports only the selection.
	rec = env.do(http.MethodPost, "/api/scrape-status", map[string]any{
		"path": movieDir, "input_files": []any{video},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("manifest status = %d %s", rec.Code, rec.Body.String())
	}
	body = decodeJSONMap(t, rec)
	if body["is_dir"] != true || body["total"].(float64) != 1 || body["error"] != "" {
		t.Fatalf("manifest status=%v", body)
	}

	// A single video file target.
	rec = env.do(http.MethodPost, "/api/scrape-status", map[string]any{"path": video})
	body = decodeJSONMap(t, rec)
	if body["is_dir"] != false || body["total"].(float64) != 1 || body["path"] != video {
		t.Fatalf("file status=%v", body)
	}

	// Preset-scoped check loads the preset config (default exists).
	rec = env.do(http.MethodPost, "/api/scrape-status", map[string]any{"path": movieDir, "preset_id": "default"})
	if rec.Code != http.StatusOK {
		t.Fatalf("preset status = %d %s", rec.Code, rec.Body.String())
	}
}

func TestScrapeStatusValidation(t *testing.T) {
	env := newTestEnv(t)
	movieDir, video := makeMovieDir(t, env.root, "movies", "ABC-123")

	if rec := env.do(http.MethodPost, "/api/scrape-status", map[string]any{"path": "   "}); rec.Code != http.StatusBadRequest ||
		detailField(t, rec) != "请先选择要检查的路径" {
		t.Fatalf("blank path = %d %s", rec.Code, rec.Body.String())
	}
	if rec := env.do(http.MethodPost, "/api/scrape-status", ""); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("no body = %d %s", rec.Code, rec.Body.String())
	}
	invalidLists := []any{
		"not-a-list",
		[]any{},
		[]any{1},
		[]any{"  "},
		[]any{video, ""},
	}
	for _, list := range invalidLists {
		rec := env.do(http.MethodPost, "/api/scrape-status", map[string]any{"path": movieDir, "input_files": list})
		if rec.Code != http.StatusBadRequest || detailField(t, rec) != "所选文件清单无效。" {
			t.Fatalf("input_files=%v = %d %s", list, rec.Code, rec.Body.String())
		}
	}
	notVideo := filepath.Join(movieDir, "notes.txt")
	if err := os.WriteFile(notVideo, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, selected := range []string{video, notVideo} {
		rec := env.do(http.MethodPost, "/api/scrape-status", map[string]any{
			"path": movieDir, "input_files": []any{selected},
		})
		if selected == video {
			if rec.Code != http.StatusOK {
				t.Fatalf("valid selection = %d %s", rec.Code, rec.Body.String())
			}
			continue
		}
		if rec.Code != http.StatusBadRequest || detailField(t, rec) != "检查失败：所选文件不存在或不是支持的视频文件，请重新选择。" {
			t.Fatalf("non-video selection = %d %s", rec.Code, rec.Body.String())
		}
	}
	missing := filepath.Join(movieDir, "nope.mp4")
	rec := env.do(http.MethodPost, "/api/scrape-status", map[string]any{
		"path": movieDir, "input_files": []any{missing},
	})
	if rec.Code != http.StatusBadRequest || detailField(t, rec) != "检查失败：所选文件不存在或不是支持的视频文件，请重新选择。" {
		t.Fatalf("missing selection = %d %s", rec.Code, rec.Body.String())
	}
	if rec := env.do(http.MethodPost, "/api/scrape-status", map[string]any{
		"path": movieDir, "preset_id": 123,
	}); rec.Code != http.StatusBadRequest || detailField(t, rec) != "检查失败：预设标识无效" {
		t.Fatalf("bad preset type = %d %s", rec.Code, rec.Body.String())
	}
}

func TestScrapeStatusMissingPathAndNonVideoTarget(t *testing.T) {
	env := newTestEnv(t)
	movieDir, _ := makeMovieDir(t, env.root, "movies", "ABC-123")

	missing := filepath.Join(env.root, "no-such-dir")
	rec := env.do(http.MethodPost, "/api/scrape-status", map[string]any{"path": missing})
	if rec.Code != http.StatusOK {
		t.Fatalf("missing dir = %d %s", rec.Code, rec.Body.String())
	}
	body := decodeJSONMap(t, rec)
	if body["error"] != "路径不存在" || body["total"].(float64) != 0 || body["is_dir"] != false {
		t.Fatalf("missing dir body=%v", body)
	}
	if items, ok := body["items"].([]any); !ok || len(items) != 0 {
		t.Fatalf("missing items=%v", body["items"])
	}

	textFile := filepath.Join(movieDir, "readme.txt")
	if err := os.WriteFile(textFile, []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec = env.do(http.MethodPost, "/api/scrape-status", map[string]any{"path": textFile})
	if rec.Code != http.StatusOK {
		t.Fatalf("text target = %d %s", rec.Code, rec.Body.String())
	}
	body = decodeJSONMap(t, rec)
	if body["error"] != "不是视频文件" || body["total"].(float64) != 0 || body["is_dir"] != false {
		t.Fatalf("text target body=%v", body)
	}
}
