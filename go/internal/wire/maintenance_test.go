package wire

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestUpgradeMaintenance(t *testing.T) {
	t.Setenv("JAVSP_UPGRADE_MAINTENANCE", "1")
	dir := t.TempDir()
	t.Setenv("JAVSP_FFMPEG_HWACCEL", "cuda")
	if err := os.WriteFile(filepath.Join(dir, "ffmpeg-settings.json"), []byte(`{"mode":"none"}`), 0600); err != nil {
		t.Fatal(err)
	}
	app, err := New(Options{DataDir: dir, WebDir: t.TempDir(), VendorDir: t.TempDir(), NoVncDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	srv := httptest.NewServer(app.Handler)
	defer srv.Close()
	client := login(t, srv.URL)
	resp, body := client.do(t, "POST", "/api/ffmpeg/verify", map[string]any{})
	var result map[string]any
	if resp.StatusCode != 200 || json.Unmarshal(body, &result) != nil || result["mode"] != "none" {
		t.Fatal("cold verification failed")
	}
	for _, path := range []string{"/api/tasks?view=overview", "/api/presets", "/api/library/collection/rules"} {
		if r, _ := client.do(t, "GET", path, nil); r.StatusCode != 200 {
			t.Errorf("%s: %d", path, r.StatusCode)
		}
	}
	if app.schedulerStarted || app.Manager != nil {
		t.Fatal("maintenance started scheduler")
	}
	for _, tc := range []struct {
		verb, path, addr string
		code             int
	}{
		{"GET", "/health", "127.0.0.1:1234", 200},
		{"POST", "/api/tasks", "127.0.0.1:1234", 503},
		{"GET", "/api/tasks", "192.0.2.1:1234", 503},
		{"PUT", "/api/ffmpeg/settings", "127.0.0.1:1234", 503},
	} {
		r := httptest.NewRequest(tc.verb, tc.path, nil)
		r.RemoteAddr = tc.addr
		w := httptest.NewRecorder()
		app.Handler.ServeHTTP(w, r)
		if w.Code != tc.code || w.Header().Get("X-Javsp-Maintenance") != "1" {
			t.Errorf("%s: %d", tc.path, w.Code)
		}
	}
}
