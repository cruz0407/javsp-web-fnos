package taskscan

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"javsp-go/internal/tasks"
)

const testVendorConfig = `scanner:
  input_directory: null
  manual: yes
  skip_nfo_dir: yes
  minimum_size: 10B
  only_match_media_types: no
  strm_ignore_minimum_size: false
network:
  retry: 3
  timeout: PT10S
crawler:
  selection:
    normal: [javlib, jabusfix]
  required_keys: [cover, title]
translator:
  ai_enabled: false
  engine: null
  translation_engines:
    - name: google
    - name: mymemory
copywriting:
  fetch: false
  copy_crawlers: [dmm, jav321]
  translate: false
`

const testDefaultNFO = `<movie><title>Title</title><uniqueid type="num">ABC-123</uniqueid><actor><name>Actor A</name></actor></movie>`

type testEnv struct {
	t         *testing.T
	svc       *Service
	mux       *http.ServeMux
	dataDir   string
	vendorDir string
	root      string
	store     *tasks.TaskStore
	manager   *tasks.Manager
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	return newTestEnvWith(t, nil)
}

func newTestEnvWith(t *testing.T, mutate func(*Deps)) *testEnv {
	t.Helper()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	vendorDir := filepath.Join(root, "vendor", "JavSP")
	if err := os.MkdirAll(filepath.Join(vendorDir, "javsp", "web"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vendorDir, tasks.FileConfig), []byte(testVendorConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	data := tasks.NewDataStore(dataDir)
	store, err := tasks.OpenTaskStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	manager, err := tasks.NewManager(tasks.ManagerConfig{
		Store: store, DataDir: dataDir, VendorDir: vendorDir,
		Workers: 1, DisableWorkerStart: true, PythonPath: "python",
	})
	if err != nil {
		t.Fatal(err)
	}
	deps := Deps{DataDir: dataDir, VendorDir: vendorDir, Data: data, Tasks: store, Manager: manager}
	if mutate != nil {
		mutate(&deps)
	}
	svc := New(deps)
	t.Cleanup(svc.Close)
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	return &testEnv{
		t: t, svc: svc, mux: mux, dataDir: dataDir, vendorDir: vendorDir,
		root: root, store: store, manager: manager,
	}
}

func (e *testEnv) do(method, path string, body any) *httptest.ResponseRecorder {
	e.t.Helper()
	var reader io.Reader
	if body != nil {
		switch value := body.(type) {
		case string:
			reader = strings.NewReader(value)
		default:
			raw, err := json.Marshal(body)
			if err != nil {
				e.t.Fatal(err)
			}
			reader = bytes.NewReader(raw)
		}
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	return rec
}

func decodeJSONMap(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	return out
}

func decodeJSONAny(t *testing.T, rec *httptest.ResponseRecorder) any {
	t.Helper()
	var out any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	return out
}

func detailField(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	out := decodeJSONMap(t, rec)
	text, _ := out["detail"].(string)
	return text
}

func writePNG(t *testing.T, p string) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 10, 10))
	for x := 0; x < 10; x++ {
		for y := 0; y < 10; y++ {
			img.Set(x, y, color.RGBA{R: 10, G: 20, B: 30, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func makeOld(t *testing.T, paths ...string) {
	t.Helper()
	stamp := time.Now().Add(-time.Hour)
	for _, p := range paths {
		if err := os.Chtimes(p, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
}

// makeMovieDir creates <root>/<folder>/<name>.mp4 with an old mtime.
func makeMovieDir(t *testing.T, root, folder, name string) (string, string) {
	t.Helper()
	dir := filepath.Join(root, folder)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	video := filepath.Join(dir, name+".mp4")
	if err := os.WriteFile(video, bytes.Repeat([]byte("x"), 300000), 0o644); err != nil {
		t.Fatal(err)
	}
	makeOld(t, video)
	return dir, video
}

// writeCompleteMovie adds a valid NFO and complete artwork to a movie folder.
func writeCompleteMovie(t *testing.T, folder string) {
	t.Helper()
	nfo := filepath.Join(folder, "movie.nfo")
	if err := os.WriteFile(nfo, []byte(testDefaultNFO), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"poster.jpg", "fanart.jpg", "preview.jpg"} {
		writePNG(t, filepath.Join(folder, name))
	}
	makeOld(t, nfo, filepath.Join(folder, "poster.jpg"), filepath.Join(folder, "fanart.jpg"), filepath.Join(folder, "preview.jpg"))
}

func (e *testEnv) record(id string) tasks.Task {
	e.t.Helper()
	ctx := context.Background()
	record, err := e.store.Record(ctx, id, true)
	if err != nil {
		e.t.Fatal(err)
	}
	if record == nil {
		e.t.Fatalf("task %s not found", id)
	}
	return record
}

func (e *testEnv) taskIDs() []string {
	e.t.Helper()
	rows, err := e.store.DB().Query("SELECT id FROM tasks ORDER BY created_at, id")
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, id)
	}
	return out
}

// takePending pulls the next queued task from the manager without workers.
func (e *testEnv) takePending() tasks.Task {
	e.t.Helper()
	task, _, ok := e.manager.TakePending()
	if !ok {
		e.t.Fatal("no pending task")
	}
	return task
}

// seedPresets triggers the same config/presets seeding the routes rely on.
func (e *testEnv) seedPresets() {
	e.t.Helper()
	if _, err := tasks.LoadPresetConfigData(e.dataDir, e.vendorDir, "default"); err != nil {
		e.t.Fatal(err)
	}
}

// enableCopywritingPreset flips the vendor config's copywriting.fetch to true
// before seeding presets, so a film with an NFO but no plot classifies as
// state=copy (the FC2-PPV-2526023 shape) instead of the "预设未开启简介抓取"
// preview fallback.
func (e *testEnv) enableCopywritingPreset() {
	e.t.Helper()
	configPath := filepath.Join(e.vendorDir, tasks.FileConfig)
	raw, err := os.ReadFile(configPath)
	if err != nil {
		e.t.Fatal(err)
	}
	updated := strings.Replace(string(raw), "fetch: false", "fetch: true", 1)
	if updated == string(raw) {
		e.t.Fatalf("test vendor config has no copywriting.fetch: false: %s", raw)
	}
	if err := os.WriteFile(configPath, []byte(updated), 0o644); err != nil {
		e.t.Fatal(err)
	}
	e.seedPresets()
}

func readTestdata(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
func hexString(data []byte) string { return hex.EncodeToString(data) }
