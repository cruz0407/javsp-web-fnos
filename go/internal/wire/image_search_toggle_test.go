package wire

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const imageSearchDisabledDetail = "以图搜片未启用，请在系统设置中启用"

func solidJPEG(t *testing.T, w, h int, c color.NRGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), &image.Uniform{C: c}, image.Point{}, draw.Src)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// seedImageSearchMedia seeds one library film with a real poster JPEG so the
// enabled index has something to match.
func seedImageSearchMedia(t *testing.T) (dataDir, mediaDir string, poster []byte) {
	t.Helper()
	root := t.TempDir()
	dataDir = filepath.Join(root, "data")
	mediaDir = filepath.Join(root, "media")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	seedStartupCatalog(t, dataDir, mediaDir, 1)
	poster = solidJPEG(t, 800, 538, color.NRGBA{R: 200, G: 40, B: 40, A: 255})
	if err := os.WriteFile(filepath.Join(mediaDir, "film-000", "poster.jpg"), poster, 0o644); err != nil {
		t.Fatal(err)
	}
	return dataDir, mediaDir, poster
}

func bootWireApp(t *testing.T, dataDir string) *App {
	t.Helper()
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
	return app
}

func rawRequest(t *testing.T, client *testClient, method, path string, body []byte, contentType string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, client.base+path, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if client.cookie != nil {
		req.AddCookie(client.cookie)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp, payload
}

func loginRole(t *testing.T, base, username, password string) *testClient {
	t.Helper()
	client := &testClient{t: t, base: base}
	resp, payload := client.do(t, "POST", "/api/auth/login", map[string]string{"username": username, "password": password})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login %s status=%d body=%s", username, resp.StatusCode, payload)
	}
	for _, cookie := range resp.Cookies() {
		if strings.HasPrefix(cookie.Name, "javsp_web_session") {
			client.cookie = cookie
		}
	}
	if client.cookie == nil {
		t.Fatalf("login %s set no session cookie", username)
	}
	return client
}

func decodeJSONMap(t *testing.T, payload []byte) map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber()
	out := map[string]any{}
	if err := dec.Decode(&out); err != nil {
		t.Fatalf("decode %s: %v", payload, err)
	}
	return out
}

func waitIndexStatus(t *testing.T, client *testClient, wantReady bool) map[string]any {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	var last map[string]any
	for {
		resp, payload := client.do(t, "GET", "/api/image-search/status", nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("image-search status=%d body=%s", resp.StatusCode, payload)
		}
		last = decodeJSONMap(t, payload)
		if ready, _ := last["ready"].(bool); ready == wantReady {
			return last
		}
		if time.Now().After(deadline) {
			t.Fatalf("image index readiness=%v not reached: %v", wantReady, last)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestImageSearchDefaultOffLifecycle covers the complete user-facing lifecycle
// on the Go server: default off with no scan/database, data endpoints refusing
// without waking it, explicit admin-only enable, build+hit, disable, double
// confirmation cleanup limited to image-search files, and re-enable.
func TestImageSearchDefaultOffLifecycle(t *testing.T) {
	dataDir, mediaDir, poster := seedImageSearchMedia(t)
	app := bootWireApp(t, dataDir)
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	defer app.Close()
	if app.ImageSearch.Enabled() {
		t.Fatal("default boot must start with image search disabled")
	}
	// No settings file at all: leave time to pass so a stray scan could run.
	time.Sleep(200 * time.Millisecond)
	dbPath := filepath.Join(dataDir, "image-search.sqlite3")
	if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
		t.Fatalf("default-off boot created the index database: %v", err)
	}

	if _, err := app.Server.Users.UpsertUser("operator", "op-pass", "operator"); err != nil {
		t.Fatalf("create operator: %v", err)
	}
	admin := login(t, server.URL)
	operator := loginRole(t, server.URL, "operator", "op-pass")
	anon := &testClient{t: t, base: server.URL}

	// Settings readable by any session, admin-only to write.
	resp, payload := admin.do(t, "GET", "/api/image-search/settings", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET settings=%d body=%s", resp.StatusCode, payload)
	}
	settings := decodeJSONMap(t, payload)
	if settings["enabled"] != false || settings["index_present"] != false {
		t.Fatalf("default settings=%v", settings)
	}
	resp, _ = operator.do(t, "GET", "/api/image-search/settings", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("operator GET settings=%d", resp.StatusCode)
	}
	resp, _ = operator.do(t, "PUT", "/api/image-search/settings", map[string]any{"enabled": true})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("operator PUT settings=%d want 403", resp.StatusCode)
	}
	resp, _ = anon.do(t, "GET", "/api/image-search/settings", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous GET settings=%d want 401", resp.StatusCode)
	}
	resp, _ = anon.do(t, "PUT", "/api/image-search/settings", map[string]any{"enabled": true})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous PUT settings=%d want 401", resp.StatusCode)
	}

	// Every data endpoint refuses and cannot wake the feature.
	for _, call := range []struct {
		method string
		path   string
		body   any
	}{
		{"GET", "/api/image-search/status", nil},
		{"POST", "/api/image-search/query", []byte("not-an-image")},
		{"GET", "/api/image-search/images/" + strings.Repeat("ab", 32), nil},
		{"POST", "/api/image-search/rebuild", nil},
		{"POST", "/api/image-search/pause", map[string]any{"paused": true}},
	} {
		resp, payload := admin.do(t, call.method, call.path, call.body)
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s %s status=%d want 404 body=%s", call.method, call.path, resp.StatusCode, payload)
			continue
		}
		if decodeJSONMap(t, payload)["detail"] != imageSearchDisabledDetail {
			t.Errorf("%s %s detail=%s", call.method, call.path, payload)
		}
	}
	if app.ImageSearch.Enabled() {
		t.Fatal("disabled endpoint calls woke image search")
	}
	if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
		t.Fatalf("disabled endpoint calls initialized the index database: %v", err)
	}

	// Strict validation on the setting.
	resp, payload = admin.do(t, "PUT", "/api/image-search/settings", map[string]any{})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(payload), "enabled") {
		t.Fatalf("PUT settings missing enabled: %d %s", resp.StatusCode, payload)
	}
	resp, payload = admin.do(t, "PUT", "/api/image-search/settings", map[string]any{"enabled": "yes"})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(payload), "enabled") {
		t.Fatalf("PUT settings non-bool: %d %s", resp.StatusCode, payload)
	}
	if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
		t.Fatalf("invalid settings wake created index db: %v", err)
	}

	// Explicit enable builds the index on demand and the query hits.
	resp, payload = admin.do(t, "PUT", "/api/image-search/settings", map[string]any{"enabled": true})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("enable status=%d body=%s", resp.StatusCode, payload)
	}
	if decodeJSONMap(t, payload)["enabled"] != true {
		t.Fatalf("enable payload=%s", payload)
	}
	status := waitIndexStatus(t, admin, true)
	if jsonInt(status["images"]) != 1 || jsonInt(status["films"]) != 1 {
		t.Fatalf("enabled status=%v", status)
	}
	resp, payload = rawRequest(t, admin, "POST", "/api/image-search/query", poster, "image/jpeg")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("query status=%d body=%s", resp.StatusCode, payload)
	}
	results, _ := decodeJSONMap(t, payload)["results"].([]any)
	if len(results) != 1 {
		t.Fatalf("query results=%s", payload)
	}
	if match, _ := results[0].(map[string]any); match["film_id"] != "film-000" {
		t.Fatalf("query match=%v", results[0])
	}

	// Cleanup is refused while enabled.
	resp, payload = admin.do(t, "DELETE", "/api/image-search/index", map[string]any{"confirm": true})
	if resp.StatusCode != http.StatusConflict || !strings.Contains(string(payload), "请先关闭以图搜片") {
		t.Fatalf("cleanup while enabled=%d %s", resp.StatusCode, payload)
	}

	// Explicit disable persists and rejects data endpoints again.
	resp, payload = admin.do(t, "PUT", "/api/image-search/settings", map[string]any{"enabled": false})
	if resp.StatusCode != http.StatusOK || decodeJSONMap(t, payload)["enabled"] != false {
		t.Fatalf("disable=%d %s", resp.StatusCode, payload)
	}
	if app.ImageSearch.Enabled() {
		t.Fatal("manager still enabled after disable")
	}
	resp, payload = admin.do(t, "GET", "/api/image-search/status", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status after disable=%d body=%s", resp.StatusCode, payload)
	}
	rawSettings, err := os.ReadFile(filepath.Join(dataDir, "image-search-settings.json"))
	if err != nil || decodeJSONMap(t, rawSettings)["enabled"] != false {
		t.Fatalf("persisted off setting=%s err=%v", rawSettings, err)
	}
	// Disabling keeps the existing index by default.
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("disable removed the index: %v", err)
	}

	// Manual cleanup: auth, explicit confirmation, scope.
	decoyDir := filepath.Join(dataDir, "thumbnails")
	if err := os.MkdirAll(decoyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	decoy := filepath.Join(decoyDir, "keep.jpg")
	if err := os.WriteFile(decoy, []byte("thumbnail-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	resp, _ = anon.do(t, "DELETE", "/api/image-search/index", map[string]any{"confirm": true})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous cleanup=%d want 401", resp.StatusCode)
	}
	resp, _ = operator.do(t, "DELETE", "/api/image-search/index", map[string]any{"confirm": true})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("operator cleanup=%d want 403", resp.StatusCode)
	}
	for _, body := range []any{nil, map[string]any{}, map[string]any{"confirm": false}, map[string]any{"confirm": "true"}} {
		resp, payload = admin.do(t, "DELETE", "/api/image-search/index", body)
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("cleanup without explicit confirm body=%v status=%d body=%s", body, resp.StatusCode, payload)
		}
		if _, err := os.Stat(dbPath); err != nil {
			t.Fatalf("unconfirmed cleanup removed the index: %v", err)
		}
	}
	resp, payload = admin.do(t, "DELETE", "/api/image-search/index", map[string]any{"confirm": true})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("confirmed cleanup=%d body=%s", resp.StatusCode, payload)
	}
	cleaned := decodeJSONMap(t, payload)
	if cleaned["ok"] != true || cleaned["enabled"] != false || cleaned["index_present"] != false {
		t.Fatalf("cleanup payload=%s", payload)
	}
	removed, _ := cleaned["removed"].([]any)
	if len(removed) == 0 || removed[0] != "image-search.sqlite3" {
		t.Fatalf("cleanup removed=%v", removed)
	}
	if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
		t.Fatalf("cleanup left index db: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "image-search-settings.json")); err != nil {
		t.Fatalf("cleanup removed settings: %v", err)
	}
	if _, err := os.Stat(decoy); err != nil {
		t.Fatalf("cleanup touched unrelated thumbnails: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "tasks.db")); err != nil {
		t.Fatalf("cleanup touched tasks.db: %v", err)
	}
	if _, err := os.Stat(filepath.Join(mediaDir, "film-000", "poster.jpg")); err != nil {
		t.Fatalf("cleanup touched media artwork: %v", err)
	}
	if _, err := os.Stat(filepath.Join(mediaDir, "film-000", "film-000.mp4")); err != nil {
		t.Fatalf("cleanup touched media video: %v", err)
	}

	// Cleanup is recoverable: enabling builds a fresh index again.
	resp, payload = admin.do(t, "PUT", "/api/image-search/settings", map[string]any{"enabled": true})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("re-enable=%d %s", resp.StatusCode, payload)
	}
	waitIndexStatus(t, admin, true)
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("re-enable did not rebuild index: %v", err)
	}
}

// TestImageSearchRestartPersistenceAndOldIndexUpgrade covers explicit choices
// across restarts and an upgraded data dir that has an old index database but
// no explicit setting: it stays off and untouched until the admin enables it,
// then reuses the existing index.
func TestImageSearchRestartPersistenceAndOldIndexUpgrade(t *testing.T) {
	dataDir, _, poster := seedImageSearchMedia(t)
	dbPath := filepath.Join(dataDir, "image-search.sqlite3")

	// Start enabled, build the index.
	enableImageSearchSettings(t, dataDir, true)
	app := bootWireApp(t, dataDir)
	server := httptest.NewServer(app.Handler)
	admin := login(t, server.URL)
	status := waitIndexStatus(t, admin, true)
	if jsonInt(status["images"]) != 1 {
		t.Fatalf("initial enabled status=%v", status)
	}
	server.Close()
	app.Close()

	// Upgrade scenario: the old database remains, the new settings file does
	// not exist. The upgraded install must default to off and leave the
	// existing index byte-for-byte untouched (no scan, no reads/writes).
	if err := os.Remove(filepath.Join(dataDir, "image-search-settings.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(dbPath + "-wal"); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.Remove(dbPath + "-shm"); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	before, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatalf("read existing index: %v", err)
	}
	beforeSum := sha256.Sum256(before)

	app2 := bootWireApp(t, dataDir)
	server2 := httptest.NewServer(app2.Handler)
	if app2.ImageSearch.Enabled() {
		t.Fatal("upgrade without explicit setting must default off")
	}
	admin2 := login(t, server2.URL)
	time.Sleep(300 * time.Millisecond)
	resp, payload := admin2.do(t, "GET", "/api/image-search/status", nil)
	if resp.StatusCode != http.StatusNotFound || decodeJSONMap(t, payload)["detail"] != imageSearchDisabledDetail {
		t.Fatalf("upgraded default-off status=%d %s", resp.StatusCode, payload)
	}
	after, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatalf("existing index missing after default-off boot: %v", err)
	}
	if sha256.Sum256(after) != beforeSum {
		t.Fatal("default-off upgraded boot modified the existing index database")
	}
	// Explicit enable reuses the existing index and matches again.
	resp, payload = admin2.do(t, "PUT", "/api/image-search/settings", map[string]any{"enabled": true})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("upgrade enable=%d %s", resp.StatusCode, payload)
	}
	status = waitIndexStatus(t, admin2, true)
	if jsonInt(status["images"]) != 1 {
		t.Fatalf("re-enabled old index status=%v", status)
	}
	resp, payload = rawRequest(t, admin2, "POST", "/api/image-search/query", poster, "image/jpeg")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("upgrade query=%d %s", resp.StatusCode, payload)
	}
	if results, _ := decodeJSONMap(t, payload)["results"].([]any); len(results) != 1 {
		t.Fatalf("upgrade query results=%s", payload)
	}

	// Explicit disable survives another restart.
	resp, payload = admin2.do(t, "PUT", "/api/image-search/settings", map[string]any{"enabled": false})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("disable before restart=%d %s", resp.StatusCode, payload)
	}
	server2.Close()
	app2.Close()

	app3 := bootWireApp(t, dataDir)
	defer app3.Close()
	if app3.ImageSearch.Enabled() {
		t.Fatal("explicit disabled must persist across restart")
	}
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("explicit disabled restart must keep existing index: %v", err)
	}
}

func jsonInt(value any) int {
	switch v := value.(type) {
	case json.Number:
		n, _ := v.Int64()
		return int(n)
	case float64:
		return int(v)
	case int:
		return v
	}
	return 0
}

var _ = hex.EncodeToString
