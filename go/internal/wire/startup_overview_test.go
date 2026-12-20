package wire

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"javsp-go/internal/tasks"
)

// writeStartupMedia writes the minimal files the image-search scan inspects
// for one film (a video; artwork is optional and simply skipped when absent).
func writeStartupMedia(dir, id string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, id+".mp4"), []byte("video-bytes-"+id), 0o644)
}

// seedStartupCatalog writes n persisted library_films rows (the durable
// catalog a restart reads) plus their media files before wire.New starts the
// background image-search scan. n > 128 keeps the scan spanning more than one
// chunk query.
func seedStartupCatalog(t *testing.T, dataDir, mediaDir string, n int) {
	t.Helper()
	store, err := tasks.OpenTaskStore(dataDir)
	if err != nil {
		t.Fatalf("open tasks.db: %v", err)
	}
	defer store.Close()
	db := store.DB()
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("film-%03d", i)
		dir := filepath.Join(mediaDir, id)
		if err := writeStartupMedia(dir, id); err != nil {
			t.Fatalf("seed media %s: %v", id, err)
		}
		video := filepath.Join(dir, id+".mp4")
		summary, err := json.Marshal(map[string]any{
			"id": id, "title": "Film " + id, "status": "succeeded",
			"created_at": "2026-12-01T00:00:00+00:00", "updated_at": "2026-12-01T00:00:00+00:00",
			"added_at": "2026-12-01T00:00:00+00:00", "cover_count": 1, "fanart_count": 0,
			"input_directory": video,
			"progress": map[string]any{
				"metadata": map[string]any{"dvdid": id, "title": "Film " + id, "publish_date": "2026-01-01"},
				"output":   map[string]any{"save_dir": dir},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		payload, err := json.Marshal(map[string]any{
			"id": id, "task_type": "scrape", "status": "succeeded",
			"input_directory": video, "input_files": []any{video},
			"file_organizer": map[string]any{"organized_files": []any{video}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(context.Background(),
			"INSERT INTO library_films(id,summary,payload) VALUES(?,?,?)",
			id, string(summary), string(payload)); err != nil {
			t.Fatalf("insert library_films %s: %v", id, err)
		}
	}
}

// TestStartupOverviewNotBlockedByImageIndexScan guards item 194: after a
// restart the image-search index scans the catalog in the background. The
// first overview (and detail) must answer while that scan is still running.
// Before the fix the scan held tasks.db's single connection for its whole
// duration (forEachFilm iterated rows while decoding images/reading media on
// FUSE), so the first overview waited for the entire scan (NAS: 12.8s).
func TestStartupOverviewNotBlockedByImageIndexScan(t *testing.T) {
	// Simulated slow media I/O on the scan goroutine: 130 films x 20ms = 2.6s
	// of wall-clock scan work, long enough to still be running when the first
	// request arrives on a fast runner.
	t.Setenv("JAVSP_IMAGESEARCH_SCAN_LATENCY_MS", "20")
	dataDir := t.TempDir()
	mediaDir := t.TempDir()
	const films = 130
	seedStartupCatalog(t, dataDir, mediaDir, films)
	// The feature is explicitly enabled here: the original startup-scan
	// behaviour is re-verified enabled, while TestDefaultOffNoScan covers the
	// new default-off contract.
	enableImageSearchSettings(t, dataDir, true)

	app, err := New(Options{
		DataDir:          dataDir,
		WebDir:           t.TempDir(),
		VendorDir:        t.TempDir(),
		NoVncDir:         t.TempDir(),
		DisableScheduler: true,
		DisableManager:   true,
	})
	if err != nil {
		t.Fatalf("wire.New: %v", err)
	}
	t.Cleanup(app.Close)
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)

	start := time.Now()
	resp, payload := client.do(t, "GET", "/api/tasks/overview-groups?by=all", nil)
	overviewElapsed := time.Since(start)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("first overview status=%d body=%s", resp.StatusCode, payload)
	}
	if overviewElapsed > 1500*time.Millisecond {
		t.Fatalf("first overview took %v while the background scan was running; want <1.5s (not blocked by initialization)", overviewElapsed)
	}
	// The scan must still be running: the overview did not wait for it.
	statusResp, statusBody := client.do(t, "GET", "/api/image-search/status", nil)
	if statusResp.StatusCode != http.StatusOK {
		t.Fatalf("image-search status=%d body=%s", statusResp.StatusCode, statusBody)
	}
	var imageStatus map[string]any
	if err := json.Unmarshal(statusBody, &imageStatus); err != nil {
		t.Fatalf("decode image-search status: %v", err)
	}
	if imageStatus["state"] != "building" {
		t.Fatalf("image-search state=%v, want building while the first request was served", imageStatus["state"])
	}
	// Detail requests share the same tasks.db connection; they must not queue
	// behind the scan either.
	var wg sync.WaitGroup
	errs := make(chan string, 6)
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			c := &testClient{t: t, base: server.URL, cookie: client.cookie}
			path := fmt.Sprintf("/api/tasks/film-%03d", i)
			begin := time.Now()
			resp, body := c.do(t, "GET", path, nil)
			elapsed := time.Since(begin)
			if resp.StatusCode != http.StatusOK {
				errs <- fmt.Sprintf("%s status=%d body=%s", path, resp.StatusCode, truncate(string(body), 200))
				return
			}
			if elapsed > 1500*time.Millisecond {
				errs <- fmt.Sprintf("%s took %v while the scan was running", path, elapsed)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for message := range errs {
		t.Fatalf("concurrent detail blocked by initialization: %s", message)
	}
}
