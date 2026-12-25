package artwork

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"javsp-go/internal/httpsrv"
	"javsp-go/internal/imaging"
	"javsp-go/internal/tasks"
)

// ---------------------------------------------------------------------------
// JSON copy helpers for test repositories
// ---------------------------------------------------------------------------

func cloneValue(value any) any {
	switch t := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, v := range t {
			out[k] = cloneValue(v)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, v := range t {
			out[i] = cloneValue(v)
		}
		return out
	default:
		return value
	}
}

// fakeRepo implements TaskRepository in memory.
type fakeRepo struct {
	mu        sync.Mutex
	records   map[string]map[string]any
	catalog   map[string]map[string]any // CatalogDetail / CatalogArtworkRecord payloads
	items     map[string]map[string]any // Catalog() summary items
	removed   []string
	discovery []map[string]any

	revision           atomic.Uint64
	recordCalls        atomic.Int64
	catalogCalls       atomic.Int64
	catalogDetailCalls atomic.Int64
}

// StoreRevision mirrors tasks.TaskStore.StoreRevision for the read-only memo.
func (r *fakeRepo) StoreRevision() uint64 { return r.revision.Load() }

// BumpStoreRevision mirrors tasks.TaskStore.BumpStoreRevision.
func (r *fakeRepo) BumpStoreRevision() { r.revision.Add(1) }

func (r *fakeRepo) resetCallCounts() {
	r.recordCalls.Store(0)
	r.catalogCalls.Store(0)
	r.catalogDetailCalls.Store(0)
}

func (r *fakeRepo) callCounts() (record, catalog, catalogDetail int64) {
	return r.recordCalls.Load(), r.catalogCalls.Load(), r.catalogDetailCalls.Load()
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{
		records: map[string]map[string]any{},
		catalog: map[string]map[string]any{},
		items:   map[string]map[string]any{},
	}
}

func (r *fakeRepo) setRecord(id string, item map[string]any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.records[id] = cloneValue(item).(map[string]any)
	r.revision.Add(1)
}

func (r *fakeRepo) setCatalog(id string, payload map[string]any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.catalog[id] = cloneValue(payload).(map[string]any)
	r.revision.Add(1)
}

func (r *fakeRepo) setItem(id string, summary map[string]any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.items[id] = cloneValue(summary).(map[string]any)
	r.revision.Add(1)
}

// setRecordRaw updates a record without moving the store revision, modelling
// an out-of-process writer for the TTL expiry test.
func (r *fakeRepo) setRecordRaw(id string, item map[string]any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.records[id] = cloneValue(item).(map[string]any)
}

func (r *fakeRepo) removeRecord(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.records, id)
	delete(r.catalog, id)
	r.revision.Add(1)
}

func (r *fakeRepo) getRecord(id string) map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	item, ok := r.records[id]
	if !ok || item == nil {
		return nil
	}
	return cloneValue(item).(map[string]any)
}

func (r *fakeRepo) getCatalog(id string) map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	item, ok := r.catalog[id]
	if !ok || item == nil {
		return nil
	}
	return cloneValue(item).(map[string]any)
}

func (r *fakeRepo) Record(ctx context.Context, id string, logs bool) (tasks.Task, error) {
	r.recordCalls.Add(1)
	r.mu.Lock()
	defer r.mu.Unlock()
	if item, ok := r.records[id]; ok {
		return tasks.Task(cloneValue(item).(map[string]any)), nil
	}
	return nil, nil
}

func (r *fakeRepo) Upsert(ctx context.Context, task tasks.Task) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.records[task.String("id")] = cloneValue(map[string]any(task)).(map[string]any)
	r.revision.Add(1)
	return nil
}

func (r *fakeRepo) Catalog(ctx context.Context) (map[string]any, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	items := make([]any, 0, len(r.items))
	for _, item := range r.items {
		items = append(items, cloneValue(item))
	}
	return map[string]any{"items": items, "metrics": map[string]any{}}, nil
}

func (r *fakeRepo) CatalogDetail(ctx context.Context, filmID string) (map[string]any, error) {
	r.catalogDetailCalls.Add(1)
	r.mu.Lock()
	defer r.mu.Unlock()
	if item, ok := r.catalog[filmID]; ok {
		return cloneValue(item).(map[string]any), nil
	}
	if item, ok := r.records[filmID]; ok {
		return cloneValue(item).(map[string]any), nil
	}
	return nil, nil
}

func (r *fakeRepo) CatalogArtworkRecord(ctx context.Context, filmID string) (map[string]any, error) {
	r.catalogCalls.Add(1)
	r.mu.Lock()
	defer r.mu.Unlock()
	if item, ok := r.catalog[filmID]; ok {
		return cloneValue(item).(map[string]any), nil
	}
	return nil, nil
}

func (r *fakeRepo) CatalogDiscoveryMany(ctx context.Context, items []map[string]any) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, item := range items {
		id := stringOf(item["id"])
		r.catalog[id] = cloneValue(item).(map[string]any)
		r.discovery = append(r.discovery, cloneValue(item).(map[string]any))
	}
	r.revision.Add(1)
	return len(items), nil
}

func (r *fakeRepo) UpdateFanartCount(ctx context.Context, filmID string, count int) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if item, ok := r.records[filmID]; ok {
		item["fanart_count"] = count
	}
	if item, ok := r.catalog[filmID]; ok {
		item["fanart_count"] = count
	}
	r.revision.Add(1)
	return nil
}

func (r *fakeRepo) ArtworkVersion(ctx context.Context, filmID string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var artworkVersions, updatedAts, finishedAts []string
	collect := func(item map[string]any) {
		if item == nil {
			return
		}
		artworkVersions = append(artworkVersions, stringOf(item["artwork_version"]))
		updatedAts = append(updatedAts, stringOf(item["updated_at"]))
		finishedAts = append(finishedAts, stringOf(item["finished_at"]))
	}
	collect(r.records[filmID])
	collect(r.catalog[filmID])
	collect(r.items[filmID])
	return tasks.PickArtworkVersion(artworkVersions, updatedAts, finishedAts)
}

func (r *fakeRepo) TouchArtworkVersion(ctx context.Context, filmID string) error {
	stamp := tasks.NowISO()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, item := range []map[string]any{r.records[filmID], r.catalog[filmID], r.items[filmID]} {
		if item != nil {
			item["artwork_version"] = stamp
		}
	}
	r.revision.Add(1)
	return nil
}

func (r *fakeRepo) DeleteCatalogEntries(ctx context.Context, ids []string) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	removed := 0
	for _, id := range ids {
		if _, ok := r.items[id]; ok {
			delete(r.items, id)
			removed++
		}
		if _, ok := r.catalog[id]; ok {
			delete(r.catalog, id)
			removed++
		}
		r.removed = append(r.removed, id)
	}
	if removed > 0 {
		r.revision.Add(1)
	}
	return removed, nil
}

// ---------------------------------------------------------------------------
// fake collaborators
// ---------------------------------------------------------------------------

type fakeFetcher struct {
	mu        sync.Mutex
	responses map[string]fakeFetchResponse
	calls     []string
}

type fakeFetchResponse struct {
	content     []byte
	contentType string
	err         error
}

func (f *fakeFetcher) Fetch(ctx context.Context, url, referer string) ([]byte, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, url)
	resp, ok := f.responses[url]
	if !ok {
		return nil, "", fmt.Errorf("unexpected fetch %s", url)
	}
	return resp.content, resp.contentType, resp.err
}

func (f *fakeFetcher) set(url string, content []byte, contentType string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.responses == nil {
		f.responses = map[string]fakeFetchResponse{}
	}
	f.responses[url] = fakeFetchResponse{content: content, contentType: contentType}
}

type fakeCoverSearch struct {
	results []map[string]any
	err     error
	calls   int
}

func (f *fakeCoverSearch) SearchCover(ctx context.Context, task map[string]any, query string) ([]map[string]any, error) {
	f.calls++
	return f.results, f.err
}

type fakeCopyFetcher struct {
	result   map[string]any
	attempts []map[string]any
	err      error
}

func (f *fakeCopyFetcher) FetchCopy(ctx context.Context, code, presetID string) (map[string]any, []map[string]any, error) {
	return f.result, f.attempts, f.err
}

type fakeTranslator struct {
	translated map[string]any
	errText    string
	used       string
	engines    []string
}

func (f *fakeTranslator) Translate(ctx context.Context, code string, actress []string, plot string) (map[string]any, string, string) {
	return f.translated, f.errText, f.used
}

func (f *fakeTranslator) Engines(ctx context.Context, item map[string]any) []string { return f.engines }

type fakePlayback struct {
	links    []any
	sessions []any
	seekErr  error
}

func (f *fakePlayback) PlaybackLinks(ctx context.Context, item map[string]any) ([]any, error) {
	return f.links, nil
}
func (f *fakePlayback) Sessions(ctx context.Context, item map[string]any) ([]any, error) {
	return f.sessions, nil
}
func (f *fakePlayback) Seek(ctx context.Context, item map[string]any, serverID, sessionID string, seconds int) error {
	return f.seekErr
}

// ---------------------------------------------------------------------------
// image/video fixtures
// ---------------------------------------------------------------------------

func solidNRGBA(w, h int, c color.NRGBA) *image.NRGBA { return imaging.Fill(w, h, c) }

func writeJPEGFile(t *testing.T, path string, w, h int, c color.NRGBA) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := jpeg.Encode(f, solidNRGBA(w, h, c), &jpeg.Options{Quality: 90}); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func writePNGFile(t *testing.T, path string, w, h int, c color.NRGBA) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, solidNRGBA(w, h, c)); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func jpegBytes(t *testing.T, w, h int, c color.NRGBA) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, solidNRGBA(w, h, c), &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func touchFile(t *testing.T, path string, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// testTaskFixture builds a task record with a video, poster, fanart, and
// backdrop in a temp folder.
type testFixture struct {
	dir      string
	dataDir  string
	repo     *fakeRepo
	service  *Service
	taskID   string
	video    string
	poster   string
	fanart   string
	backdrop string
	saveDir  string
}

func newTestFixture(t *testing.T, depsMut ...func(*Deps)) *testFixture {
	t.Helper()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	saveDir := filepath.Join(root, "film")
	video := filepath.Join(saveDir, "ABC-123.mp4")
	poster := filepath.Join(saveDir, "poster.jpg")
	fanart := filepath.Join(saveDir, "extrafanart", "1.jpg")
	backdrop := filepath.Join(saveDir, "fanart.jpg")
	touchFile(t, video, "video-bytes")
	writeJPEGFile(t, poster, 800, 538, color.NRGBA{R: 200, G: 80, B: 80, A: 255})
	writeJPEGFile(t, fanart, 1280, 720, color.NRGBA{R: 80, G: 200, B: 80, A: 255})
	writeJPEGFile(t, backdrop, 1280, 720, color.NRGBA{R: 60, G: 90, B: 220, A: 255})
	repo := newFakeRepo()
	const taskID = "task-1"
	repo.setRecord(taskID, map[string]any{
		"id": taskID, "status": "succeeded", "task_type": "scrape",
		"input_directory": video,
		"image_output": map[string]any{
			"save_dir": saveDir, "poster_file": poster, "fanart_file": backdrop,
		},
		"progress": map[string]any{
			"metadata": map[string]any{"dvdid": "ABC-123", "title": "测试影片"},
			"output":   map[string]any{"save_dir": saveDir, "poster_file": poster, "fanart_file": backdrop},
		},
		"image_sources": map[string]any{
			"cover_urls":   []any{"https://img.example/cover.jpg"},
			"preview_pics": []any{"https://img.example/still1.jpg", "https://img.example/still2.jpg"},
		},
		"updated_at": "2026-01-01T00:00:00+08:00",
	})
	deps := Deps{DataDir: dataDir, Tasks: repo, FFmpeg: newNeutralFFmpeg()}
	for _, mut := range depsMut {
		mut(&deps)
	}
	s := New(deps)
	// Wait for background preview workers before t.TempDir cleanup removes the
	// fixture tree; otherwise a test that returns right after queueing a preview
	// races TempDir RemoveAll with the worker creating preview-cache/state
	// ("directory not empty"). Registered after t.TempDir(), so it runs first.
	t.Cleanup(func() { waitPreviewBackgroundIdle(t, s, 30*time.Second) })
	return &testFixture{
		dir: root, dataDir: dataDir, repo: repo, service: s, taskID: taskID,
		video: video, poster: poster, fanart: fanart, backdrop: backdrop, saveDir: saveDir,
	}
}

// waitPreviewBackgroundIdle waits until every queued preview worker released
// its per-task slot and film reservation (the goroutine's last defer).
func waitPreviewBackgroundIdle(t *testing.T, s *Service, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		s.previewMu.Lock()
		active := len(s.previewActive)
		films := len(s.previewFilms)
		s.previewMu.Unlock()
		if active == 0 && films == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("preview background still running: active=%d films=%d", active, films)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (f *testFixture) request(t *testing.T, method, target string, body []byte, contentType string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, bytes.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	return f.requestRequest(t, req)
}

func (f *testFixture) requestRequest(t *testing.T, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	mux := http.NewServeMux()
	f.service.RegisterRoutes(mux)
	mux.ServeHTTP(rec, req)
	return rec
}

func decodeJSONBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(rec.Body.Bytes()))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		t.Fatalf("response is not JSON: %v body=%s", err, rec.Body.String())
	}
	return out
}

func multipartBody(t *testing.T, field, filename string, content []byte) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	boundary := "----javsp-test-boundary"
	buf.WriteString("--" + boundary + "\r\n")
	buf.WriteString(fmt.Sprintf(`Content-Disposition: form-data; name="%s"; filename="%s"`+"\r\n", field, filename))
	buf.WriteString("Content-Type: application/octet-stream\r\n\r\n")
	buf.Write(content)
	buf.WriteString("\r\n--" + boundary + "--\r\n")
	return buf.Bytes(), "multipart/form-data; boundary=" + boundary
}

func newNeutralFFmpeg() *FFmpeg {
	ff := NewFFmpeg(FFmpegDeps{Platform: "linux", OSName: "linux"})
	none := "none"
	_ = ff.SetMode(&none)
	return ff
}

var _ = strings.TrimSpace
var _ = httpsrv.NewOrderedMap
