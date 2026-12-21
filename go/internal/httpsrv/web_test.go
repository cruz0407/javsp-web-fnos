package httpsrv

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTestWeb(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	assets := filepath.Join(dir, "assets")
	if err := os.MkdirAll(filepath.Join(assets, "next", "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "login.html"), []byte("<html>v=__ASSET_VERSION__</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "next.html"), []byte("<html>next app</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assets, "app.js"), []byte("console.log('app');"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assets, "javsp-logo.ico"), []byte{0, 0, 1, 0}, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assets, "next", "assets", "index-abc.js"), []byte("console.log('hashed');"), 0o644); err != nil {
		t.Fatal(err)
	}
	catalog := `[{"id":"av1","name":"Actor One"},{"id":"av2","name":"Actor Two","url":"https://example.com/a.jpg"}]`
	if err := os.WriteFile(filepath.Join(assets, "avatar-catalog.json"), []byte(catalog), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func newWebTestServer(t *testing.T) (*Server, *httptest.Server, *MemoryUserStore) {
	t.Helper()
	webDir := writeTestWeb(t)
	store := NewMemoryUserStore()
	if _, err := store.UpsertUser("alice", "pw", "operator"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertUser("admin", "pw", "admin"); err != nil {
		t.Fatal(err)
	}
	srv := New(Deps{
		Users: store, WebDir: webDir, DataDir: t.TempDir(),
		TrustedProxies: map[string]bool{}, Version: "1.1.43",
	})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return srv, ts, store
}

func TestAssetVersionMatchesPythonAlgorithm(t *testing.T) {
	srv, _, _ := newWebTestServer(t)
	dir := srv.WebDir()
	entries, err := os.ReadDir(filepath.Join(dir, "assets"))
	if err != nil {
		t.Fatal(err)
	}
	hasher := sha256.New()
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(filepath.Join(dir, "assets"), entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		hasher.Write(data)
	}
	want := hex.EncodeToString(hasher.Sum(nil))[:16]
	if got := srv.AssetVersion(); got != want || len(got) != 16 {
		t.Fatalf("asset version %q want %q", got, want)
	}
}

func TestStaticPagesAndCacheRules(t *testing.T) {
	srv, ts, _ := newWebTestServer(t)
	client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error { return http.ErrUseLastResponse }}
	version := srv.AssetVersion()

	resp, body := doJSON(t, client, "GET", ts.URL+"/login", nil, nil)
	if resp.StatusCode != 200 || string(body) != "<html>v="+version+"</html>" {
		t.Fatalf("login page: %d %s", resp.StatusCode, body)
	}
	if resp.Header.Get("Cache-Control") != "no-cache" || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("login headers: %v", resp.Header)
	}

	resp, body = doJSON(t, client, "GET", ts.URL+"/", nil, nil)
	if resp.StatusCode != 200 || string(body) != "<html>next app</html>" || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("index: %d %s %v", resp.StatusCode, body, resp.Header)
	}
	resp, body = doJSON(t, client, "GET", ts.URL+"/next", nil, nil)
	if resp.StatusCode != 200 || string(body) != "<html>next app</html>" {
		t.Fatalf("next: %d %s", resp.StatusCode, body)
	}
	resp, body = doJSON(t, client, "GET", ts.URL+"/index.html", nil, nil)
	if resp.StatusCode != 307 || resp.Header.Get("Location") != "/" || resp.Header.Get("Cache-Control") != "no-store" || len(body) != 0 {
		t.Fatalf("legacy index: %d loc=%q body=%q", resp.StatusCode, resp.Header.Get("Location"), body)
	}
	resp, body = doJSON(t, client, "GET", ts.URL+"/classic", nil, nil)
	if resp.StatusCode != 200 || !strings.Contains(string(body), "location.replace('/#'") ||
		!strings.Contains(string(body), "'fnos-bridge': '/fnos-bridge'") {
		t.Fatalf("classic shim: %d %s", resp.StatusCode, truncate(string(body), 200))
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("classic cache: %v", resp.Header)
	}
	resp, _ = doJSON(t, client, "GET", ts.URL+"/favicon.ico", nil, nil)
	if resp.StatusCode != 200 || resp.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("favicon: %d %v", resp.StatusCode, resp.Header)
	}
	resp, _ = doJSON(t, client, "GET", ts.URL+"/fnos-bridge", nil, nil)
	if resp.StatusCode != 307 || resp.Header.Get("Location") != "/#fnos-bridge" {
		t.Fatalf("fnos-bridge redirect: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}

	// Asset cache policy: immutable only with ?v=ASSET_VERSION or Vite hashed path.
	resp, _ = doJSON(t, client, "GET", ts.URL+"/assets/app.js", nil, nil)
	if resp.StatusCode != 200 || resp.Header.Get("Cache-Control") != "public, no-cache" {
		t.Fatalf("asset no-cache: %d %v", resp.StatusCode, resp.Header)
	}
	resp, _ = doJSON(t, client, "GET", ts.URL+"/assets/app.js?v="+version, nil, nil)
	if resp.Header.Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Fatalf("asset immutable: %v", resp.Header)
	}
	resp, _ = doJSON(t, client, "GET", ts.URL+"/assets/next/assets/index-abc.js", nil, nil)
	if resp.StatusCode != 200 || resp.Header.Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Fatalf("hashed asset: %d %v", resp.StatusCode, resp.Header)
	}
	resp, body = doJSON(t, client, "GET", ts.URL+"/assets/missing.js", nil, nil)
	if resp.StatusCode != 404 || string(body) != `{"detail":"Not Found"}` {
		t.Fatalf("missing asset: %d %s", resp.StatusCode, body)
	}

	// Static file ETag/304 parity shape.
	resp, _ = doJSON(t, client, "GET", ts.URL+"/assets/app.js", nil, nil)
	etag := resp.Header.Get("ETag")
	if !strings.HasPrefix(etag, `"`) || resp.Header.Get("Accept-Ranges") != "bytes" || resp.Header.Get("Last-Modified") == "" {
		t.Fatalf("static headers: %v", resp.Header)
	}
	resp, body = doJSON(t, client, "GET", ts.URL+"/assets/app.js", nil, map[string]string{"If-None-Match": etag})
	if resp.StatusCode != 304 || len(body) != 0 {
		t.Fatalf("static 304: %d %q", resp.StatusCode, body)
	}

	// SPA fallback redirects known client routes and 404s unknown paths.
	resp, _ = doJSON(t, client, "GET", ts.URL+"/library", nil, nil)
	if resp.StatusCode != 307 || resp.Header.Get("Location") != "/#/library" {
		t.Fatalf("spa library: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	resp, _ = doJSON(t, client, "GET", ts.URL+"/film/ABC-001?tab=1", nil, nil)
	if resp.StatusCode != 307 || resp.Header.Get("Location") != "/#/film/ABC-001?tab=1" {
		t.Fatalf("spa film: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	resp, body = doJSON(t, client, "GET", ts.URL+"/unknown", nil, nil)
	if resp.StatusCode != 404 || string(body) != `{"detail":"页面不存在"}` {
		t.Fatalf("spa unknown: %d %s", resp.StatusCode, body)
	}
	resp, body = doJSON(t, client, "GET", ts.URL+"/api/not-a-route", nil, nil)
	if resp.StatusCode != 404 || string(body) != `{"detail":"页面不存在"}` {
		t.Fatalf("unknown api GET: %d %s", resp.StatusCode, body)
	}

	// Avatars: redirect to bundled asset or catalog URL.
	resp, _ = doJSON(t, client, "GET", ts.URL+"/api/avatars/av1", nil, nil)
	if resp.StatusCode != 302 || resp.Header.Get("Location") != "/assets/avatars/av1.webp" ||
		resp.Header.Get("Cache-Control") != "public, max-age=86400" {
		t.Fatalf("avatar av1: %d %v", resp.StatusCode, resp.Header)
	}
	resp, _ = doJSON(t, client, "GET", ts.URL+"/api/avatars/av2", nil, nil)
	if resp.Header.Get("Location") != "https://example.com/a.jpg" {
		t.Fatalf("avatar url: %q", resp.Header.Get("Location"))
	}
	resp, body = doJSON(t, client, "GET", ts.URL+"/api/avatars/nope", nil, nil)
	if resp.StatusCode != 404 || string(body) != `{"detail":"头像不存在"}` {
		t.Fatalf("avatar missing: %d %s", resp.StatusCode, body)
	}
}

func TestHealthPublicInfoAndRuntime(t *testing.T) {
	srv, ts, store := newWebTestServer(t)
	client := &http.Client{}
	resp, body := doJSON(t, client, "GET", ts.URL+"/health", nil, nil)
	if resp.StatusCode != 200 || string(body) != `{"status":"ok","version":"1.1.43"}` {
		t.Fatalf("health: %d %s", resp.StatusCode, body)
	}
	resp, body = doJSON(t, client, "GET", ts.URL+"/api/public-info", nil, nil)
	if resp.StatusCode != 200 || string(body) != `{"name":"JavSP WEB","version":"1.1.43"}` {
		t.Fatalf("public-info: %d %s", resp.StatusCode, body)
	}
	// /api/runtime requires a user session.
	resp, body = doJSON(t, client, "GET", ts.URL+"/api/runtime", nil, nil)
	if resp.StatusCode != 401 {
		t.Fatalf("runtime without auth: %d %s", resp.StatusCode, body)
	}
	user, _ := store.FindUser("alice")
	token := srv.Sessions.Create(*user)
	resp, body = doJSON(t, client, "GET", ts.URL+"/api/runtime", nil,
		map[string]string{"Cookie": SESSION_COOKIE + "=" + token})
	if resp.StatusCode != 200 {
		t.Fatalf("runtime: %d %s", resp.StatusCode, body)
	}
	parsed := map[string]any{}
	if err := json.Unmarshal(body, &parsed); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"deployment", "docker", "version", "app_version", "timezone", "ai_enabled"} {
		if _, ok := parsed[key]; !ok {
			t.Fatalf("runtime missing %s: %s", key, body)
		}
	}
	if parsed["version"] != "1.1.43" || parsed["app_version"] != "1.1.43" {
		t.Fatalf("runtime versions: %s", body)
	}
}

func TestGemVersionDisplayRules(t *testing.T) {
	// Release label strips leading v/V; app_version falls back to numeric __version__.
	cases := []struct {
		label, version, display, app string
	}{
		{"", "1.1.43", "1.1.43", "1.1.43"},
		{"v1.2.3", "1.1.43", "1.2.3", "1.2.3"},
		{"bata.20260101", "1.1.43", "bata.20260101", "1.1.43"},
		{"vv2.0.0-beta", "1.1.43", "2.0.0-beta", "2.0.0-beta"},
	}
	for _, c := range cases {
		s := New(Deps{ReleaseLabel: c.label, Version: c.version, Users: NewMemoryUserStore(), TrustedProxies: map[string]bool{}})
		if got := s.displayVersion(); got != c.display {
			t.Fatalf("display(%q): %q want %q", c.label, got, c.display)
		}
		if got := appVersion(s.displayVersion(), c.version); got != c.app {
			t.Fatalf("app_version(%q): %q want %q", c.label, got, c.app)
		}
	}
}

func TestOverviewHTTPEtag304AndGzip(t *testing.T) {
	srv, sources, _ := newLibraryFixtureServer(t)
	store := srv.Users.(*MemoryUserStore)
	if _, err := store.UpsertUser("alice", "pw", "operator"); err != nil {
		t.Fatal(err)
	}
	user, _ := store.FindUser("alice")
	token := srv.Sessions.Create(*user)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	client := &http.Client{}
	golden := loadGolden(t)["default"]

	resp, body := doJSON(t, client, "GET", ts.URL+"/api/tasks?view=overview", nil,
		map[string]string{"Cookie": HTTP_SESSION_COOKIE + "=" + token})
	if resp.StatusCode != 200 {
		t.Fatalf("overview: %d %s", resp.StatusCode, body)
	}
	if resp.Header.Get("ETag") != golden.ETag || resp.Header.Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("overview headers: %v", resp.Header)
	}
	if string(body) != golden.Payload {
		t.Fatalf("overview payload mismatch: %s", truncate(string(body), 200))
	}
	resp, body = doJSON(t, client, "GET", ts.URL+"/api/tasks?view=overview", nil,
		map[string]string{"Cookie": HTTP_SESSION_COOKIE + "=" + token, "If-None-Match": golden.ETag})
	if resp.StatusCode != 304 || len(body) != 0 || resp.Header.Get("ETag") != golden.ETag ||
		resp.Header.Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("overview 304: %d %v body=%q", resp.StatusCode, resp.Header, body)
	}

	// GZip applies when the client accepts it and the payload reaches 1024 bytes.
	resp, body = doJSON(t, client, "GET", ts.URL+"/api/tasks?view=overview", nil,
		map[string]string{"Cookie": HTTP_SESSION_COOKIE + "=" + token, "Accept-Encoding": "gzip"})
	if resp.Header.Get("Content-Encoding") != "gzip" || resp.Header.Get("Vary") != "Accept-Encoding" {
		t.Fatalf("gzip headers: %v", resp.Header)
	}
	reader, err := gzip.NewReader(strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if string(plain) != golden.Payload {
		t.Fatalf("gzip payload mismatch")
	}
	// Small responses are not compressed and carry no Vary.
	resp, body = doJSON(t, client, "GET", ts.URL+"/health", nil, map[string]string{"Accept-Encoding": "gzip"})
	if resp.Header.Get("Content-Encoding") != "" || resp.Header.Get("Vary") != "" || string(body) != `{"status":"ok","version":"1.1.43"}` {
		t.Fatalf("small response compressed: %v %s", resp.Header, body)
	}
	// 304 responses have no body and are never compressed.
	resp, _ = doJSON(t, client, "GET", ts.URL+"/api/tasks?view=overview", nil,
		map[string]string{"Cookie": HTTP_SESSION_COOKIE + "=" + token, "Accept-Encoding": "gzip", "If-None-Match": golden.ETag})
	if resp.StatusCode != 304 || resp.Header.Get("Content-Encoding") != "" {
		t.Fatalf("304 gzip: %d %v", resp.StatusCode, resp.Header)
	}
	// Query string shape: view=overview&sort=created_at maps to library sort added_at.
	_, payloadDefault := srv.lib.OverviewPageJSON(24, 0, sources.libs, OverviewOptions{Sort: "created_at", Direction: "desc"})
	resp, body = doJSON(t, client, "GET", ts.URL+"/api/tasks?view=overview&sort=created_at&direction=desc&limit=24&offset=0", nil,
		map[string]string{"Cookie": HTTP_SESSION_COOKIE + "=" + token})
	if resp.StatusCode != 200 || string(body) != golden.Payload {
		t.Fatalf("query default shape changed: %d", resp.StatusCode)
	}
	if ETagForPayload(payloadDefault) != golden.ETag {
		t.Fatal("library default sort golden mismatch")
	}
}

func TestRouteInventoryAndStubs(t *testing.T) {
	routes := Routes()
	if len(routes) != 237 {
		t.Fatalf("expected 237 frozen routes, got %d", len(routes))
	}
	seen := map[string]bool{}
	for _, route := range routes {
		key := route.Method + " " + route.Path
		if seen[key] {
			t.Fatalf("duplicate route %s", key)
		}
		seen[key] = true
	}
	for _, required := range []string{
		"GET /api/tasks", "GET /api/tasks/{task_id}", "POST /api/auth/login",
		"GET /api/discovery/rankings", "POST /api/image-search/query",
		"GET /api/image-search/settings", "PUT /api/image-search/settings", "DELETE /api/image-search/index",
		"GET /api/fnos-bridge/status", "POST /api/ai/chat", "WEBSOCKET /api/manual-browser/{session_id}/desktop",
		"GET /{path:path}", "GET /api/library/collection/rules",
	} {
		if !seen[required] {
			t.Fatalf("missing frozen route %s", required)
		}
	}
	if got := MuxPattern(Route{Method: "GET", Path: "/api/tasks/{task_id}/cover/{index:int}"}); got != "GET /api/tasks/{task_id}/cover/{index}" {
		t.Fatalf("int converter pattern %q", got)
	}
	if got := MuxPattern(Route{Method: "GET", Path: "/{path:path}"}); got != "GET /{path...}" {
		t.Fatalf("path converter pattern %q", got)
	}
	if got := MuxPattern(Route{Method: "GET", Path: "/"}); got != "GET /{$}" {
		t.Fatalf("root pattern %q", got)
	}

	srv, ts, store := newWebTestServer(t)
	_ = srv
	client := &http.Client{}
	// A write route stays a stub after auth; without auth it is 401 first.
	resp, body := doJSON(t, client, "POST", ts.URL+"/api/tasks", map[string]string{"input_directory": "/x"}, nil)
	if resp.StatusCode != 401 || string(body) != `{"detail":"未登录"}` {
		t.Fatalf("stub auth: %d %s", resp.StatusCode, body)
	}
	user, _ := store.FindUser("alice")
	token := newTestSession(ts.URL, store, "alice")
	_ = user
	resp, body = doJSON(t, client, "POST", ts.URL+"/api/tasks", map[string]string{"input_directory": "/x"},
		map[string]string{"Cookie": HTTP_SESSION_COOKIE + "=" + token})
	if resp.StatusCode != 501 || resp.Header.Get("X-JavSP-Stub") != "1" || !strings.Contains(string(body), "尚未在 Go 版本实现") {
		t.Fatalf("stub response: %d %v %s", resp.StatusCode, resp.Header, body)
	}
	// Admin-only stub rejects an operator with the admin message.
	resp, body = doJSON(t, client, "GET", ts.URL+"/api/ai/settings", nil,
		map[string]string{"Cookie": HTTP_SESSION_COOKIE + "=" + token})
	if resp.StatusCode != 403 || string(body) != `{"detail":"需要管理员权限"}` {
		t.Fatalf("admin stub: %d %s", resp.StatusCode, body)
	}
}

// newTestSession logs in over HTTP and returns the session token.
func newTestSession(baseURL string, store *MemoryUserStore, username string) string {
	client := &http.Client{}
	body := strings.NewReader(`{"username":"` + username + `","password":"pw"}`)
	req, _ := http.NewRequest("POST", baseURL+"/api/auth/login", body)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		panic(err)
	}
	defer resp.Body.Close()
	for _, header := range resp.Header.Values("Set-Cookie") {
		if strings.HasPrefix(header, HTTP_SESSION_COOKIE+"=") || strings.HasPrefix(header, SESSION_COOKIE+"=") {
			return cookieToken(header)
		}
	}
	return ""
}
