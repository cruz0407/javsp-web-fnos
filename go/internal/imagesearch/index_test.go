package imagesearch

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"javsp-go/internal/httpsrv"
	"javsp-go/internal/imaging"
)

// fakeCatalog implements CatalogRepository for index tests.
type fakeCatalog struct {
	mu      sync.Mutex
	details map[string]map[string]any
}

func (c *fakeCatalog) Catalog(ctx context.Context) (map[string]any, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	items := []any{}
	for id := range c.details {
		items = append(items, map[string]any{"id": id})
	}
	return map[string]any{"items": items}, nil
}

func (c *fakeCatalog) CatalogDetail(ctx context.Context, filmID string) (map[string]any, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	item, ok := c.details[filmID]
	if !ok {
		return nil, nil
	}
	return cloneMap(item), nil
}

func cloneMap(m map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		switch t := v.(type) {
		case map[string]any:
			out[k] = cloneMap(t)
		case []any:
			cp := make([]any, len(t))
			for i, item := range t {
				if sub, ok := item.(map[string]any); ok {
					cp[i] = cloneMap(sub)
				} else {
					cp[i] = item
				}
			}
			out[k] = cp
		default:
			out[k] = v
		}
	}
	return out
}

func solidImage(w, h int, c color.NRGBA) []byte {
	img := imaging.Fill(w, h, c)
	var buf bytes.Buffer
	_ = jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90})
	return buf.Bytes()
}

func writeFile(t *testing.T, path string, content []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
}

type indexFixture struct {
	root    string
	dataDir string
	filmDir string
	video   string
	poster  string
	fanart  string
	still   string
	posterB []byte
	fanartB []byte
	stillB  []byte
	catalog *fakeCatalog
	index   *ImageIndex
}

func newIndexFixture(t *testing.T) *indexFixture {
	t.Helper()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	filmDir := filepath.Join(root, "film")
	video := filepath.Join(filmDir, "ABC-123.mp4")
	poster := filepath.Join(filmDir, "poster.jpg")
	fanart := filepath.Join(filmDir, "fanart.jpg")
	still := filepath.Join(filmDir, "extrafanart", "1.jpg")
	writeFile(t, video, []byte("video-bytes"))
	posterB := solidImage(800, 538, color.NRGBA{R: 200, G: 60, B: 60, A: 255})
	fanartB := solidImage(1280, 720, color.NRGBA{R: 60, G: 200, B: 60, A: 255})
	stillB := solidImage(640, 360, color.NRGBA{R: 60, G: 60, B: 200, A: 255})
	writeFile(t, poster, posterB)
	writeFile(t, fanart, fanartB)
	writeFile(t, still, stillB)
	catalog := &fakeCatalog{details: map[string]map[string]any{
		"film-1": {
			"id": "film-1", "input_directory": video,
			"file_organizer": map[string]any{"organized_files": []any{video}},
			"progress": map[string]any{
				"metadata": map[string]any{"dvdid": "ABC-123", "title": "测试影片"},
				"output":   map[string]any{"save_dir": filmDir},
			},
			"image_output": map[string]any{"save_dir": filmDir},
		},
	}}
	idx := NewIndex(IndexDeps{
		DataDir: dataDir, Tasks: catalog,
		ScanDelay: 1e-9, Interval: time.Hour,
	})
	return &indexFixture{root: root, dataDir: dataDir, filmDir: filmDir, video: video,
		poster: poster, fanart: fanart, still: still, posterB: posterB, fanartB: fanartB, stillB: stillB,
		catalog: catalog, index: idx}
}

func statusMap(t *testing.T, status *httpsrv.OrderedMap) map[string]any {
	t.Helper()
	data := httpsrv.DumpJSON(status)
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		t.Fatalf("status json: %v", err)
	}
	return out
}

func TestIndexScanStatusQueryAndThumbnail(t *testing.T) {
	f := newIndexFixture(t)
	status := statusMap(t, f.index.Status())
	if status["state"] != "building" || status["ready"] != false || intOfAny(status["images"]) != 0 {
		t.Errorf("initial status = %v", status)
	}
	if status["last_finished_at"] != nil || status["detail"] != nil {
		t.Errorf("initial nulls = %v / %v", status["last_finished_at"], status["detail"])
	}
	model := mapOfAny(status["model"])
	if model["id"] != imaging.ModelV2.ID || model["weights_required"] != false || model["semantic"] != false {
		t.Errorf("model = %v", model)
	}

	if err := f.index.ScanNow(false); err != nil {
		t.Fatalf("ScanNow: %v", err)
	}
	status = statusMap(t, f.index.Status())
	if status["state"] != "ready" || status["ready"] != true || intOfAny(status["images"]) != 3 || intOfAny(status["films"]) != 1 || intOfAny(status["scanned_films"]) != 1 || intOfAny(status["skipped"]) != 0 {
		t.Errorf("scanned status = %v", status)
	}
	if status["last_finished_at"] == nil || status["detail"] != nil {
		t.Errorf("finished fields = %v / %v", status["last_finished_at"], status["detail"])
	}

	// SQLite rows carry the full feature set and the video binding fingerprint.
	db, err := sql.Open("sqlite", filepath.Join(f.dataDir, "image-search.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var count int
	if err := db.QueryRow("SELECT count(*) FROM images").Scan(&count); err != nil || count != 3 {
		t.Errorf("images rows = %d err=%v", count, err)
	}
	var digest, gradient, colors []byte
	var ratio float64
	var imageID, kind string
	posterPath := f.poster
	if err := db.QueryRow("SELECT id,kind,digest,ratio,gradient,colors FROM images WHERE path=?", posterPath).Scan(&imageID, &kind, &digest, &ratio, &gradient, &colors); err != nil {
		t.Fatalf("poster row: %v", err)
	}
	if kind != "cover" || len(digest) != 32 || len(gradient) != 16 || len(colors) != 108 || ratio <= 0.3 || ratio >= 0.5 {
		t.Errorf("poster row kind=%s digest=%d gradient=%d colors=%d ratio=%v", kind, len(digest), len(gradient), len(colors), ratio)
	}
	var binding string
	if err := db.QueryRow("SELECT digest FROM video_bindings WHERE film_id='film-1'").Scan(&binding); err != nil || len(binding) != 64 {
		t.Errorf("binding = %q err=%v", binding, err)
	}

	// Query exact poster bytes -> one match with the Python payload fields.
	results, apiErr := f.index.Query(f.posterB, "image/jpeg")
	if apiErr != nil {
		t.Fatalf("Query poster: %v", apiErr)
	}
	if len(results) != 1 {
		t.Fatalf("query results = %d, want 1", len(results))
	}
	match := mapOfAny(results[0])
	if match["film_id"] != "film-1" || match["title"] != "测试影片" || match["code"] != "ABC-123" ||
		match["detail_url"] != "/next#/film/film-1" || match["file_label"] != "film/ABC-123.mp4" ||
		match["kind"] != "cover" || match["score"] != json.Number("1") && match["score"] != 1.0 {
		t.Errorf("match = %v", match)
	}
	wantImageURL := "/api/image-search/images/" + sha256HexText("film-1\x00cover\x00"+posterPath)
	if match["image_url"] != wantImageURL {
		t.Errorf("image_url = %v, want %v", match["image_url"], wantImageURL)
	}
	if versions := listOfAny(match["versions"]); len(versions) != 0 {
		t.Errorf("versions = %v", versions)
	}

	// Fanart exact bytes match the fanart row.
	fanartResults, apiErr := f.index.Query(f.fanartB, "image/jpeg")
	if apiErr != nil || len(fanartResults) != 1 {
		t.Fatalf("fanart query: %v len=%d", apiErr, len(fanartResults))
	}
	if kind := mapOfAny(fanartResults[0])["kind"]; kind != "fanart" {
		t.Errorf("fanart match kind = %v", kind)
	}

	// An unrelated image is below the score threshold.
	unrelated := solidImage(320, 240, color.NRGBA{R: 250, G: 0, B: 250, A: 255})
	if results, apiErr := f.index.Query(unrelated, "image/jpeg"); apiErr != nil || len(results) != 0 {
		t.Errorf("unrelated results = %v err=%v", results, apiErr)
	}

	// Error contract: invalid bytes 422, MIME mismatch 415, tiny image 422, busy 429.
	if _, apiErr := f.index.Query([]byte("not-an-image"), "image/jpeg"); apiErr == nil || apiErr.Status != 422 || apiErr.Detail != "图片无法解码，请使用有效的 JPEG、PNG 或 WebP 图片" {
		t.Errorf("invalid image = %v", apiErr)
	}
	if _, apiErr := f.index.Query(f.posterB, "image/png"); apiErr == nil || apiErr.Status != 415 || apiErr.Detail != "图片内容与声明的格式不一致" {
		t.Errorf("mime mismatch = %v", apiErr)
	}
	tiny := solidImage(4, 4, color.NRGBA{R: 10, G: 10, B: 10, A: 255})
	if _, apiErr := f.index.Query(tiny, "image/jpeg"); apiErr == nil || apiErr.Status != 422 || apiErr.Detail != "请使用单帧图片，边长至少 8 像素且总像素不超过 1600 万" {
		t.Errorf("tiny image = %v", apiErr)
	}
	f.index.querySlots <- struct{}{}
	f.index.querySlots <- struct{}{}
	if _, apiErr := f.index.Query(f.posterB, "image/jpeg"); apiErr == nil || apiErr.Status != 429 || apiErr.Detail != "图搜正在处理其他图片，请稍后重试" {
		t.Errorf("busy = %v", apiErr)
	}
	<-f.index.querySlots
	<-f.index.querySlots

	// Thumbnail returns a bounded JPEG for the indexed image.
	thumbnail, found, apiErr := f.index.Thumbnail(imageID)
	if apiErr != nil || !found {
		t.Fatalf("Thumbnail = found=%v err=%v", found, apiErr)
	}
	cfg, _, err := imaging.DecodeConfigBytes(thumbnail)
	if err != nil || cfg.Width != 320 || cfg.Height > 320 {
		t.Errorf("thumbnail dims = %dx%d err=%v", cfg.Width, cfg.Height, err)
	}
	if _, found, apiErr := f.index.Thumbnail(strings.Repeat("0", 64)); apiErr != nil || found {
		t.Errorf("unknown thumbnail found=%v err=%v", found, apiErr)
	}

	// Replacing the poster makes old bytes unmatchable; a rescan reindexes it.
	newPoster := solidImage(800, 538, color.NRGBA{R: 10, G: 220, B: 220, A: 255})
	writeFile(t, f.poster, newPoster)
	if results, apiErr := f.index.Query(f.posterB, "image/jpeg"); apiErr != nil || len(results) != 0 {
		t.Errorf("old poster bytes should not match after replacement: %v %v", results, apiErr)
	}
	if err := f.index.ScanNow(false); err != nil {
		t.Fatalf("rescan: %v", err)
	}
	if results, apiErr := f.index.Query(f.posterB, "image/jpeg"); apiErr != nil || len(results) != 0 {
		t.Errorf("old poster bytes should stay unmatchable after rescan: %v %v", results, apiErr)
	}
	if results, apiErr := f.index.Query(newPoster, "image/jpeg"); apiErr != nil || len(results) != 1 {
		t.Errorf("new poster bytes should match after rescan: %v %v", results, apiErr)
	}
	// Explicit invalidation marks the row dirty and schedules a rescan.
	f.index.invalidateRow(imageID)
	if state := statusMap(t, f.index.Status())["state"]; state != "building" {
		t.Errorf("invalidate should schedule a scan, state=%v", state)
	}
	if err := f.index.ScanNow(false); err != nil {
		t.Fatalf("rescan after invalidation: %v", err)
	}
	if results, apiErr := f.index.Query(newPoster, "image/jpeg"); apiErr != nil || len(results) != 1 {
		t.Errorf("invalidated poster should reindex: %v %v", results, apiErr)
	}
}

func TestIndexPauseRebuildRoutesAndWorker(t *testing.T) {
	f := newIndexFixture(t)
	var guardCalls []string
	var mu sync.Mutex
	guard := func(method, path string, next http.Handler) http.Handler {
		mu.Lock()
		guardCalls = append(guardCalls, method+" "+path)
		mu.Unlock()
		return next
	}
	idx := NewIndex(IndexDeps{
		DataDir: f.dataDir, Tasks: f.catalog,
		ScanDelay: 1e-9, Interval: time.Hour,
	})
	mux := http.NewServeMux()
	RegisterRoutes(mux, Deps{Index: idx, Guard: guard})

	// Pause requires a strict JSON bool.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/image-search/pause", strings.NewReader(`{"paused":1}`))
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("pause with non-bool status = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/image-search/pause", strings.NewReader(`{"paused":true}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("pause status = %d body=%s", rec.Code, rec.Body.String())
	}
	var pausedPayload map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &pausedPayload)
	if pausedPayload["state"] != "paused" {
		t.Errorf("paused payload = %v", pausedPayload)
	}
	// ScanNow is a no-op while paused.
	if err := idx.ScanNow(false); err != nil {
		t.Fatal(err)
	}
	if statusMap(t, idx.Status())["state"] != "paused" {
		t.Errorf("paused scan should not change state")
	}

	// Rebuild schedules a rebuild and returns 202 with the status payload.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/image-search/rebuild", nil))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("rebuild status = %d body=%s", rec.Code, rec.Body.String())
	}
	var rebuildPayload map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &rebuildPayload)
	// While paused the status keeps state="paused" even though pending/rebuild are set.
	if rebuildPayload["state"] != "paused" || rebuildPayload["ready"] != false {
		t.Errorf("rebuild payload while paused = %v", rebuildPayload)
	}
	mu.Lock()
	joined := strings.Join(guardCalls, "|")
	mu.Unlock()
	if !strings.Contains(joined, "POST /api/image-search/pause") || !strings.Contains(joined, "POST /api/image-search/rebuild") {
		t.Errorf("guard calls = %v", guardCalls)
	}

	// Unpause + Start: background thread scans and becomes ready; Stop is safe twice.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/image-search/pause", strings.NewReader(`{"paused":false}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("unpause status = %d", rec.Code)
	}
	idx.Start()
	defer func() {
		idx.Stop()
		idx.Stop()
	}()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		status := statusMap(t, idx.Status())
		if status["state"] == "ready" && status["ready"] == true && intOfAny(status["images"]) == 3 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	status := statusMap(t, idx.Status())
	if status["state"] != "ready" || status["ready"] != true || intOfAny(status["images"]) != 3 {
		t.Errorf("background scan status = %v", status)
	}
	// Schedule rebuild via API and let the worker perform it; status returns to ready.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/image-search/rebuild", nil))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("second rebuild status = %d", rec.Code)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if statusMap(t, idx.Status())["state"] == "ready" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := statusMap(t, idx.Status())["state"]; got != "ready" {
		t.Errorf("post-rebuild state = %v", got)
	}
}

func TestIndexNormalizedCode(t *testing.T) {
	cases := map[string]string{
		"ABC-123":          "ABC123",
		"abc_123":          "ABC123",
		"FC-2-PPV-1234567": "FC2-1234567",
		"FC2PPV1234567":    "FC2-1234567",
		"fc2_ppv_123456":   "FC2-123456",
		"300MIUM-1457":     "300MIUM-1457",
		"SMRA-006":         "SMRA006",
		"abc　123":          "ABC123",
	}
	for input, want := range cases {
		if got := normalizedCode(input); got != want {
			t.Errorf("normalizedCode(%q) = %q, want %q", input, got, want)
		}
	}
}

func mapOfAny(value any) map[string]any {
	switch t := value.(type) {
	case map[string]any:
		return t
	case *httpsrv.OrderedMap:
		if t == nil {
			return nil
		}
		out := map[string]any{}
		for _, key := range t.Keys() {
			v, _ := t.Get(key)
			out[key] = v
		}
		return out
	}
	return nil
}

func listOfAny(value any) []any {
	if list, ok := value.([]any); ok {
		return list
	}
	return nil
}

func stringOfAny(value any) string {
	if s, ok := value.(string); ok {
		return s
	}
	return ""
}

func intOfAny(value any) int {
	switch t := value.(type) {
	case json.Number:
		i, _ := t.Int64()
		return int(i)
	case float64:
		return int(t)
	case int:
		return t
	}
	return 0
}

var _ httpsrv.ImageSearchSource = (*ImageIndex)(nil)
