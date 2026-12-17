package artwork

import (
	"context"
	"image/color"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"javsp-go/internal/imaging"
)

// fakeMediaArtwork serves canned bytes per (taskID, kind, index) and can fail
// on demand (the media server has no Primary image).
type fakeMediaArtwork struct {
	images map[string][]byte
	fail   map[string]bool
}

func mediaKey(taskID, kind string, index int) string {
	return taskID + "|" + kind + "|" + string(rune('0'+index))
}

func (f *fakeMediaArtwork) Image(ctx context.Context, taskID, kind string, index int, thumbnail bool) ([]byte, string, error) {
	key := mediaKey(taskID, kind, index)
	if f.fail[key] {
		return nil, "", context.DeadlineExceeded
	}
	content, ok := f.images[key]
	if !ok {
		return nil, "", context.DeadlineExceeded
	}
	return content, "image/jpeg", nil
}

func (f *fakeMediaArtwork) WriteImage(ctx context.Context, taskID, kind string, index int, content []byte) error {
	return nil
}
func (f *fakeMediaArtwork) DeleteImage(ctx context.Context, taskID, kind string, index int) error {
	return nil
}

// fakeMediaCatalog is the bound media-server movie list (catalog_movies) and
// the media-* lookup (catalog_task).
type fakeMediaCatalog struct {
	movies []map[string]any
	tasks  map[string]map[string]any
}

func (f *fakeMediaCatalog) Movies(ctx context.Context) []map[string]any { return f.movies }
func (f *fakeMediaCatalog) CatalogTask(ctx context.Context, taskID string) map[string]any {
	return f.tasks[taskID]
}

func mediaMovie(id, folder, dvdid string) map[string]any {
	return map[string]any{
		"id": id, "task_type": "media",
		"input_directory": filepath.Join(folder, "video.mp4"),
		"progress": map[string]any{
			"output":   map[string]any{"save_dir": folder},
			"metadata": map[string]any{"dvdid": dvdid},
		},
	}
}

// TestCoverBackdropMediaFallback covers server._media_cover_for_task /
// _media_backdrop_for_task: missing local artwork is served from the bound
// media movie when the film folder matches uniquely (path-mapping aliases
// included), and ambiguous folders stay 404 unless the dvdid breaks the tie.
func TestCoverBackdropMediaFallback(t *testing.T) {
	mediaBytes := jpegBytes(t, 360, 540, color.NRGBA{R: 10, G: 200, B: 30, A: 255})
	fanartBytes := jpegBytes(t, 1280, 720, color.NRGBA{R: 200, G: 10, B: 30, A: 255})
	media := &fakeMediaArtwork{
		images: map[string][]byte{
			mediaKey("media-1", "cover", 0):  mediaBytes,
			mediaKey("media-1", "fanart", 0): fanartBytes,
			mediaKey("media-2", "cover", 0):  mediaBytes,
			mediaKey("media-2", "fanart", 0): fanartBytes,
		},
		fail: map[string]bool{},
	}
	catalog := &fakeMediaCatalog{
		movies: []map[string]any{mediaMovie("media-1", "/media/library/ABC-123", "ABC-123")},
		tasks:  map[string]map[string]any{},
	}
	f := newTestFixture(t, func(d *Deps) {
		d.Media = media
		d.MediaCatalog = catalog
	})
	// The local task's film folder maps onto the media server's mount.
	touchFile(t, filepath.Join(f.dataDir, "path-mappings.json"),
		`{"mappings":[{"source_path":"`+filepath.ToSlash(f.saveDir)+`","target_path":"/media/library/ABC-123"}]}`)

	// Remove the local poster: the library scope falls back to the media cover.
	if err := os.Remove(f.poster); err != nil {
		t.Fatal(err)
	}
	rec := f.request(t, "GET", "/api/tasks/task-1/cover/0?thumbnail=true", nil, "")
	if rec.Code != http.StatusOK || rec.Body.String() != string(mediaBytes) {
		t.Fatalf("media cover fallback = %d (%d bytes)", rec.Code, rec.Body.Len())
	}
	if got, want := rec.Header().Get("ETag"), `"`+imaging.SHA256Hex(mediaBytes)+`"`; got != want {
		t.Errorf("media ETag = %q, want %q", got, want)
	}
	// The workbench scope keeps the strict current-run poster (no fallback).
	if rec := f.request(t, "GET", "/api/tasks/task-1/cover/0?scope=task", nil, ""); rec.Code != http.StatusNotFound {
		t.Errorf("scope=task fallback = %d, want 404", rec.Code)
	}
	// Index > 0 never falls back.
	if rec := f.request(t, "GET", "/api/tasks/task-1/cover/1", nil, ""); rec.Code != http.StatusNotFound {
		t.Errorf("index=1 fallback = %d, want 404", rec.Code)
	}

	// Backdrop: remove the local fanart, the media wide image answers.
	if err := os.Remove(f.backdrop); err != nil {
		t.Fatal(err)
	}
	recB := f.request(t, "GET", "/api/tasks/task-1/backdrop?width=1280", nil, "")
	if recB.Code != http.StatusOK || recB.Body.String() != string(fanartBytes) {
		t.Fatalf("media backdrop fallback = %d (%d bytes)", recB.Code, recB.Body.Len())
	}

	// Ambiguous shared folder: two movies and a dvdid matching neither -> 404.
	catalog.movies = append(catalog.movies, mediaMovie("media-2", "/media/library/ABC-123", "OTHER-999"))
	task := f.repo.getRecord(f.taskID)
	progress := asMap(task["progress"])
	metadata := asMap(progress["metadata"])
	metadata["dvdid"] = "NO-MATCH-000"
	progress["metadata"] = metadata
	task["progress"] = progress
	f.repo.setRecord(f.taskID, task)
	if rec := f.request(t, "GET", "/api/tasks/task-1/cover/0", nil, ""); rec.Code != http.StatusNotFound {
		t.Errorf("ambiguous folder fallback = %d, want 404", rec.Code)
	}
	// The task's dvdid breaks the tie uniquely.
	metadata["dvdid"] = "other-999" // casefold match against media-2
	f.repo.setRecord(f.taskID, task)
	if rec := f.request(t, "GET", "/api/tasks/task-1/cover/0", nil, ""); rec.Code != http.StatusOK {
		t.Errorf("dvdid tie-break fallback = %d, want 200", rec.Code)
	}
}

// TestMediaCoverLocalFallback covers server._local_cover_for_media: a media-*
// film whose Primary read fails serves the locally scraped cover sharing its
// folder (index 0 only).
func TestMediaCoverLocalFallback(t *testing.T) {
	media := &fakeMediaArtwork{
		images: map[string][]byte{},
		fail:   map[string]bool{mediaKey("media-9", "cover", 0): true},
	}
	f := newTestFixture(t, func(d *Deps) {
		d.Media = media
		d.MediaCatalog = &fakeMediaCatalog{
			movies: nil,
			tasks: map[string]map[string]any{
				"media-9": mediaMovie("media-9", "/media/library/ABC-123", "ABC-123"),
			},
		}
	})
	touchFile(t, filepath.Join(f.dataDir, "path-mappings.json"),
		`{"mappings":[{"source_path":"`+filepath.ToSlash(f.saveDir)+`","target_path":"/media/library/ABC-123"}]}`)
	// The local scraped task appears in the catalog summaries.
	f.repo.setItem(f.taskID, map[string]any{
		"id": f.taskID, "input_directory": f.video,
		"progress": map[string]any{"output": map[string]any{"save_dir": f.saveDir}},
	})
	rec := f.request(t, "GET", "/api/tasks/media-9/cover/0?thumbnail=true", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("local cover fallback = %d body=%s", rec.Code, rec.Body.String())
	}
	cfg, _, err := imaging.DecodeConfigBytes(rec.Body.Bytes())
	if err != nil || cfg.Width != 360 {
		t.Errorf("local fallback must serve the bounded local thumbnail: %v %dx%d", err, cfg.Width, cfg.Height)
	}
	// Index > 0 keeps the media error.
	if rec := f.request(t, "GET", "/api/tasks/media-9/cover/1", nil, ""); rec.Code != http.StatusNotFound ||
		decodeJSONBody(t, rec)["detail"] != "媒体库图片读取失败" {
		t.Errorf("index=1 media error = %d %s", rec.Code, rec.Body.String())
	}
}
