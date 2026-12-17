package downloaders

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"javsp-go/internal/tasks"
)

type testApp struct {
	t       *testing.T
	service *Service
	mux     *http.ServeMux
	dataDir string
	guard   []string
	mu      sync.Mutex
}

func newTestApp(t *testing.T, deps Deps) *testApp {
	t.Helper()
	app := &testApp{t: t, dataDir: deps.DataDir}
	app.mux = http.NewServeMux()
	if deps.Guard == nil {
		deps.Guard = func(method, path string, next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				app.mu.Lock()
				app.guard = append(app.guard, method+" "+path)
				app.mu.Unlock()
				w.Header().Set("X-Guard", method+" "+path)
				next.ServeHTTP(w, r)
			})
		}
	}
	app.service = New(deps)
	app.service.RegisterRoutes(app.mux)
	return app
}

func (a *testApp) do(method, path, body string) *httptest.ResponseRecorder {
	a.t.Helper()
	rec := httptest.NewRecorder()
	var reader *strings.Reader
	if body == "" {
		reader = strings.NewReader("")
	} else {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	a.mux.ServeHTTP(rec, req)
	return rec
}

func decodeJSON(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %s: %v", rec.Body.String(), err)
	}
	return out
}

func decodeList(t *testing.T, rec *httptest.ResponseRecorder) []any {
	t.Helper()
	var out []any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode list %s: %v", rec.Body.String(), err)
	}
	return out
}

func expectStatus(t *testing.T, rec *httptest.ResponseRecorder, status int, bodyContains string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status %d want %d body=%s", rec.Code, status, rec.Body.String())
	}
	if bodyContains != "" && !strings.Contains(rec.Body.String(), bodyContains) {
		t.Fatalf("body %s missing %q", rec.Body.String(), bodyContains)
	}
}

func fakeSettings(fake *fakeQb) Settings {
	return Settings{ID: "d1", Name: "MyQB", Type: "qbittorrent", URL: fake.URL(), Username: "admin", Password: "secret"}
}

func TestDownloaderRoutesCRUD(t *testing.T) {
	fake := newFakeQb(t)
	fake.username = "admin"
	fake.password = "pw1"
	dir := t.TempDir()
	app := newTestApp(t, Deps{
		DataDir: dir,
		UUID:    func() string { return "aabbccddeeff00112233445566778899" },
	})

	rec := app.do("GET", "/api/downloaders", "")
	expectStatus(t, rec, 200, "")
	if rec.Body.String() != "[]" {
		t.Fatalf("empty list %s", rec.Body.String())
	}

	createBody := `{"name":" Home ","url":"  ` + fake.URL() + `/  ","username":" admin ","password":"pw1"}`
	rec = app.do("POST", "/api/downloaders", createBody)
	expectStatus(t, rec, 200, "")
	wantCreate := `{"id":"aabbccddeeff00112233445566778899","name":"Home","type":"qbittorrent","url":"` + fake.URL() + `","username":"admin","password_set":true}`
	if rec.Body.String() != wantCreate {
		t.Fatalf("create response\n%s\nwant\n%s", rec.Body.String(), wantCreate)
	}
	if strings.Contains(rec.Body.String(), "pw1") {
		t.Fatal("password leaked")
	}

	// Persisted file keeps the normalized downloader including the password.
	stored, err := os.ReadFile(filepath.Join(dir, "qbittorrent.json"))
	if err != nil {
		t.Fatal(err)
	}
	var storedDoc map[string]any
	if err := json.Unmarshal(stored, &storedDoc); err != nil {
		t.Fatal(err)
	}
	rows := storedDoc["downloaders"].([]any)
	if len(rows) != 1 {
		t.Fatalf("stored rows %v", rows)
	}
	row := rows[0].(map[string]any)
	if row["id"] != "aabbccddeeff00112233445566778899" || row["name"] != "Home" || row["password"] != "pw1" || row["url"] != fake.URL() {
		t.Fatalf("stored row %v", row)
	}

	rec = app.do("GET", "/api/downloaders", "")
	expectStatus(t, rec, 200, "")
	if rec.Body.String() != "["+wantCreate+"]" {
		t.Fatalf("list response %s", rec.Body.String())
	}

	// Validation error (missing name).
	rec = app.do("POST", "/api/downloaders", `{"url":"`+fake.URL()+`","username":"admin","password":"pw1"}`)
	expectStatus(t, rec, 422, "请求内容格式无效")

	// Connection failure on create.
	rec = app.do("POST", "/api/downloaders", `{"name":"Bad","url":"`+fake.URL()+`","username":"admin","password":"nope"}`)
	expectStatus(t, rec, 400, "qBittorrent 用户名或密码错误")

	// Missing downloader on update.
	rec = app.do("PUT", "/api/downloaders/unknown", `{"name":"X","url":"`+fake.URL()+`","username":"admin","password":"pw1"}`)
	expectStatus(t, rec, 404, "下载器不存在")

	// Update with an empty password keeps the stored password.
	rec = app.do("PUT", "/api/downloaders/aabbccddeeff00112233445566778899", `{"name":" New ","url":"`+fake.URL()+`","username":"admin","password":""}`)
	expectStatus(t, rec, 200, "")
	updated := decodeJSON(t, rec)
	if updated["name"] != "New" || updated["password_set"] != true || updated["id"] != "aabbccddeeff00112233445566778899" {
		t.Fatalf("update %v", updated)
	}

	// Unsaved test endpoint.
	rec = app.do("POST", "/api/downloaders/test", `{"name":"T","url":"`+fake.URL()+`","username":"admin","password":"pw1"}`)
	expectStatus(t, rec, 200, "")
	if rec.Body.String() != `{"ok":true,"version":"v4.6.0"}` {
		t.Fatalf("test response %s", rec.Body.String())
	}
	rec = app.do("POST", "/api/downloaders/test", `{"name":"T","url":"`+fake.URL()+`","username":"admin","password":"bad"}`)
	expectStatus(t, rec, 400, "qBittorrent 用户名或密码错误")

	// Saved test endpoint keeps the stored password.
	rec = app.do("POST", "/api/downloaders/aabbccddeeff00112233445566778899/test", `{"name":"T","url":"`+fake.URL()+`","username":"admin"}`)
	expectStatus(t, rec, 200, "")
	rec = app.do("POST", "/api/downloaders/missing/test", `{"name":"T","url":"`+fake.URL()+`","username":"admin","password":"pw1"}`)
	expectStatus(t, rec, 404, "下载器不存在")

	// Delete.
	rec = app.do("DELETE", "/api/downloaders/missing", "")
	expectStatus(t, rec, 404, "下载器不存在")
	rec = app.do("DELETE", "/api/downloaders/aabbccddeeff00112233445566778899", "")
	expectStatus(t, rec, 200, "")
	if rec.Body.String() != `{"ok":true}` {
		t.Fatalf("delete response %s", rec.Body.String())
	}
	rec = app.do("GET", "/api/downloaders", "")
	if rec.Body.String() != "[]" {
		t.Fatalf("after delete %s", rec.Body.String())
	}
}

func TestQbittorrentSettingsRoutes(t *testing.T) {
	fake := newFakeQb(t)
	fake.username = "admin"
	fake.password = "pw1"
	dir := t.TempDir()
	app := newTestApp(t, Deps{DataDir: dir})

	rec := app.do("GET", "/api/qbittorrent/settings", "")
	expectStatus(t, rec, 200, "")
	if rec.Body.String() != `{"url":"http://127.0.0.1:8080","username":"","password_set":false}` {
		t.Fatalf("default settings %s", rec.Body.String())
	}

	rec = app.do("PUT", "/api/qbittorrent/settings", `{"url":"`+fake.URL()+`/","username":" admin ","password":"pw1"}`)
	expectStatus(t, rec, 200, "")
	want := `{"url":"` + fake.URL() + `","username":"admin","password_set":true}`
	if rec.Body.String() != want {
		t.Fatalf("put response %s", rec.Body.String())
	}
	rec = app.do("GET", "/api/qbittorrent/settings", "")
	if rec.Body.String() != want {
		t.Fatalf("get after put %s", rec.Body.String())
	}
	stored, err := os.ReadFile(filepath.Join(dir, "qbittorrent.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(stored), `"id": "qbittorrent-default"`) || !strings.Contains(string(stored), `"name": "qBittorrent"`) {
		t.Fatalf("stored settings %s", stored)
	}

	// Test uses the stored password when the body omits/empties it.
	rec = app.do("POST", "/api/qbittorrent/test", `{"url":"`+fake.URL()+`","username":"admin","password":""}`)
	expectStatus(t, rec, 200, "")
	if rec.Body.String() != `{"ok":true,"version":"v4.6.0"}` {
		t.Fatalf("test response %s", rec.Body.String())
	}
	rec = app.do("POST", "/api/qbittorrent/test", `{"url":"`+fake.URL()+`","username":"admin","password":"bad"}`)
	expectStatus(t, rec, 400, "qBittorrent 用户名或密码错误")

	// PUT with a failing connection does not overwrite stored settings.
	rec = app.do("PUT", "/api/qbittorrent/settings", `{"url":"`+fake.URL()+`","username":"admin","password":"bad"}`)
	expectStatus(t, rec, 400, "qBittorrent 用户名或密码错误")
	rec = app.do("GET", "/api/qbittorrent/settings", "")
	if rec.Body.String() != want {
		t.Fatalf("settings changed after failed put %s", rec.Body.String())
	}

	// Validation.
	rec = app.do("PUT", "/api/qbittorrent/settings", `{"url":"`+fake.URL()+`"}`)
	expectStatus(t, rec, 422, "请求内容格式无效")
}

func seedPresets(t *testing.T, dir string, ids ...string) {
	t.Helper()
	presets := make([]any, 0, len(ids))
	for _, id := range ids {
		presets = append(presets, map[string]any{"id": id, "name": id, "mode": "form", "content": "", "form": map[string]any{}})
	}
	data, err := json.Marshal(presets)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "presets.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDownloadsSettingsRoutes(t *testing.T) {
	dir := t.TempDir()
	seedPresets(t, dir, "default", "p2")
	shortIDs := []string{"shortgen0001", "shortgen0002"}
	shortIndex := 0
	app := newTestApp(t, Deps{
		DataDir: dir,
		ShortID: func() string {
			id := shortIDs[shortIndex%len(shortIDs)]
			shortIndex++
			return id
		},
	})

	rec := app.do("GET", "/api/downloads/settings", "")
	expectStatus(t, rec, 200, "")
	wantDefault := `{"takeover_enabled":false,"takeover_tags":"","takeover_category":"","ratio_limit":-1,"seeding_time_limit":-1,"inactive_seeding_time_limit":-1,"download_limit_kib":-1,"upload_limit_kib":-1,"auto_remove":false,"auto_scrape_enabled":false,"auto_scrape_tags":"","auto_scrape_category":"","auto_scrape_preset_id":"default","auto_scrape_rules":[]}`
	if rec.Body.String() != wantDefault {
		t.Fatalf("default settings\n%s\nwant\n%s", rec.Body.String(), wantDefault)
	}

	body := `{
		"takeover_enabled": true, "takeover_tags": " a ", "takeover_category": " cat ",
		"ratio_limit": 1.5, "seeding_time_limit": 60, "inactive_seeding_time_limit": -1,
		"download_limit_kib": 2, "upload_limit_kib": -1, "auto_remove": true,
		"auto_scrape_enabled": true, "auto_scrape_tags": "legacy", "auto_scrape_category": "old",
		"auto_scrape_preset_id": "default",
		"auto_scrape_rules": [
			{"id": " r1 ", "enabled": true, "tags": " t1 ", "category": " c1 ", "preset_id": "default"},
			{"id": "r1", "enabled": false, "tags": "t2", "category": "", "preset_id": " p2 "},
			{"id": "", "enabled": true, "tags": "", "category": "", "preset_id": ""}
		]
	}`
	rec = app.do("PUT", "/api/downloads/settings", body)
	expectStatus(t, rec, 200, "")
	wantRules := `[{"id":"r1","enabled":true,"tags":"t1","category":"c1","preset_id":"default"},{"id":"shortgen0001","enabled":false,"tags":"t2","category":"","preset_id":"p2"},{"id":"shortgen0002","enabled":true,"tags":"","category":"","preset_id":"default"}]`
	want := `{"takeover_enabled":true,"takeover_tags":"a","takeover_category":"cat","ratio_limit":1.5,"seeding_time_limit":60,"inactive_seeding_time_limit":-1,"download_limit_kib":2,"upload_limit_kib":-1,"auto_remove":true,"auto_scrape_enabled":true,"auto_scrape_tags":"t1","auto_scrape_category":"c1","auto_scrape_preset_id":"default","auto_scrape_rules":` + wantRules + `,"limit_applied_count":0,"limit_apply_errors":[]}`
	if rec.Body.String() != want {
		t.Fatalf("put response\n%s\nwant\n%s", rec.Body.String(), want)
	}

	// Persisted management file order + content.
	stored, err := os.ReadFile(filepath.Join(dir, "qbittorrent-management.json"))
	if err != nil {
		t.Fatal(err)
	}
	var storedDoc map[string]any
	if err := json.Unmarshal(stored, &storedDoc); err != nil {
		t.Fatal(err)
	}
	if storedDoc["ratio_limit"] != 1.5 || storedDoc["takeover_tags"] != "a" || storedDoc["auto_scrape_tags"] != "t1" ||
		storedDoc["auto_scrape_enabled"] != true || storedDoc["auto_scrape_preset_id"] != "default" {
		t.Fatalf("stored management %v", storedDoc)
	}
	if !strings.HasPrefix(string(stored), "{\n  \"takeover_enabled\": true,") {
		t.Fatalf("management key order %s", stored)
	}

	// Missing preset rejects the update.
	rec = app.do("PUT", "/api/downloads/settings", `{"auto_scrape_rules":[{"id":"x","enabled":true,"preset_id":"nope"}]}`)
	expectStatus(t, rec, 400, "指定的刮削预设不存在")

	// Validation failures.
	rec = app.do("PUT", "/api/downloads/settings", `{"ratio_limit": -2}`)
	expectStatus(t, rec, 422, "请求内容格式无效")
	rec = app.do("PUT", "/api/downloads/settings", `{"auto_scrape_rules": "bad"}`)
	expectStatus(t, rec, 422, "请求内容格式无效")

	// Legacy saved rule upgrades on read.
	legacy := `{"auto_scrape_enabled": true, "auto_scrape_tags": " old ", "auto_scrape_category": "cat2", "auto_scrape_preset_id": "p2"}`
	if err := os.WriteFile(filepath.Join(dir, "qbittorrent-management.json"), []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	rec = app.do("GET", "/api/downloads/settings", "")
	expectStatus(t, rec, 200, "")
	got := decodeJSON(t, rec)
	rules := got["auto_scrape_rules"].([]any)
	if len(rules) != 1 {
		t.Fatalf("legacy rules %v", rules)
	}
	rule := rules[0].(map[string]any)
	if rule["id"] != "legacy-default" || rule["enabled"] != true || rule["tags"] != "old" || rule["category"] != "cat2" || rule["preset_id"] != "p2" {
		t.Fatalf("legacy rule %v", rule)
	}
	if got["takeover_tags"] != "" || got["ratio_limit"] != float64(-1) || got["auto_scrape_enabled"] != true {
		t.Fatalf("legacy public %v", got)
	}
}

func TestDownloadsSettingsMissingPresetsSeedsDefault(t *testing.T) {
	dir := t.TempDir()
	vendorDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(vendorDir, "config.yml"), []byte("scanner:\n  input_directory: null\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	app := newTestApp(t, Deps{
		DataDir:   dir,
		VendorDir: vendorDir,
		ShortID:   func() string { return "generated001" },
	})
	rec := app.do("PUT", "/api/downloads/settings", `{"auto_scrape_rules":[{"id":"r1","enabled":true,"preset_id":"default"}]}`)
	expectStatus(t, rec, 200, "")
	presets, err := os.ReadFile(filepath.Join(dir, "presets.json"))
	if err != nil {
		t.Fatalf("presets not seeded: %v", err)
	}
	if !strings.Contains(string(presets), `"id": "default"`) {
		t.Fatalf("seeded presets %s", presets)
	}
}

func TestTransferLimitsOnSettingsUpdate(t *testing.T) {
	fake := newFakeQb(t)
	fake.setTorrents([]map[string]any{
		{"hash": "m1", "name": "Managed", "tags": "take,tag", "category": "cat", "progress": 1, "dl_limit": 0, "up_limit": 0, "content_path": "/x/m1"},
		{"hash": "u1", "name": "Other", "tags": "other", "category": "cat", "progress": 1, "dl_limit": 0, "up_limit": 0, "content_path": "/x/u1"},
	})
	dir := t.TempDir()
	seedPresets(t, dir, "default")
	app := newTestApp(t, Deps{DataDir: dir})
	if err := app.service.store.SaveDownloaders([]Settings{fakeSettings(fake)}); err != nil {
		t.Fatal(err)
	}

	body := `{"takeover_enabled":true,"takeover_tags":"take","takeover_category":"cat","download_limit_kib":2,"upload_limit_kib":3}`
	rec := app.do("PUT", "/api/downloads/settings", body)
	expectStatus(t, rec, 200, "")
	got := decodeJSON(t, rec)
	if got["limit_applied_count"] != float64(1) {
		t.Fatalf("applied %v", got)
	}
	if errs := got["limit_apply_errors"].([]any); len(errs) != 0 {
		t.Fatalf("errors %v", errs)
	}
	// Only the managed torrent got limit calls, both download and upload.
	setCalls := 0
	for _, req := range fake.requests() {
		if req.Path == "/api/v2/torrents/setDownloadLimit" || req.Path == "/api/v2/torrents/setUploadLimit" {
			setCalls++
			if !strings.Contains(req.Form, "hashes=m1") {
				t.Fatalf("unexpected limits call %+v", req)
			}
		}
	}
	if setCalls != 2 {
		t.Fatalf("set calls %d", setCalls)
	}

	// Mismatch: new expected limits but qBittorrent keeps reporting old ones.
	fake.mu.Lock()
	fake.limitsUpdate = false
	fake.mu.Unlock()
	rec = app.do("PUT", "/api/downloads/settings", `{"takeover_enabled":true,"takeover_tags":"take","takeover_category":"cat","download_limit_kib":4,"upload_limit_kib":3}`)
	expectStatus(t, rec, 200, "")
	got = decodeJSON(t, rec)
	if got["limit_applied_count"] != float64(0) {
		t.Fatalf("mismatch applied %v", got)
	}
	errs := got["limit_apply_errors"].([]any)
	if len(errs) != 1 || errs[0] != "MyQB: qBittorrent 未确认 Managed 的限速设置" {
		t.Fatalf("mismatch errors %v", errs)
	}

	// Set error path.
	fake.mu.Lock()
	fake.limitsUpdate = true
	fake.setErr["/api/v2/torrents/setDownloadLimit"] = 500
	fake.mu.Unlock()
	rec = app.do("PUT", "/api/downloads/settings", body)
	expectStatus(t, rec, 200, "")
	got = decodeJSON(t, rec)
	errs = got["limit_apply_errors"].([]any)
	if len(errs) != 1 || errs[0] != "MyQB: qBittorrent API 请求失败（HTTP 500）：set failed" {
		t.Fatalf("set error %v", errs)
	}
	fake.mu.Lock()
	fake.setErr = map[string]int{}
	fake.mu.Unlock()

	// Takeover disabled skips limits entirely.
	before := len(fake.requests())
	rec = app.do("PUT", "/api/downloads/settings", `{"takeover_enabled":false}`)
	expectStatus(t, rec, 200, "")
	got = decodeJSON(t, rec)
	if got["limit_applied_count"] != float64(0) {
		t.Fatalf("disabled applied %v", got)
	}
	if len(got["limit_apply_errors"].([]any)) != 0 {
		t.Fatalf("disabled errors %v", got)
	}
	after := fake.requests()
	for _, req := range after[before:] {
		if strings.HasPrefix(req.Path, "/api/v2/torrents/") {
			t.Fatalf("disabled takeover still called torrents: %+v", req)
		}
	}
}

func TestDownloadsSnapshotCacheLifecycle(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	var clockMu sync.Mutex
	current := now
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return current
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		current = current.Add(d)
		clockMu.Unlock()
	}
	type gate struct {
		result chan error
	}
	gates := make(chan gate, 8)
	startGate := func() gate {
		g := gate{result: make(chan error, 1)}
		gates <- g
		return g
	}
	calls := 0
	var callsMu sync.Mutex
	refresh := func(settings Settings) ([]TorrentItem, error) {
		callsMu.Lock()
		calls++
		callsMu.Unlock()
		g := <-gates
		if err := <-g.result; err != nil {
			return nil, err
		}
		return []TorrentItem{{Hash: "h1", Name: "Movie", Progress: 100, Tags: "take", Category: "cat", ContentPath: "/x"}}, nil
	}
	cache := newCache(refresh, clock, func() string { return "2026-01-02T03:04:05+08:00" })
	dir := t.TempDir()
	app := newTestApp(t, Deps{DataDir: dir, Cache: cache, Now: clock})
	downloader := Settings{ID: "d1", Name: "MyQB", Type: "qbittorrent", URL: "http://127.0.0.1:1", Username: "u", Password: "p"}
	if err := app.service.store.SaveDownloaders([]Settings{downloader}); err != nil {
		t.Fatal(err)
	}
	// Takeover enabled on tag "take" / category "cat" so the item is managed.
	management := httpsrvOrdered(
		"takeover_enabled", true,
		"takeover_tags", "take",
		"takeover_category", "cat",
	)
	if err := app.service.store.SaveQbittorrentManagement(management); err != nil {
		t.Fatal(err)
	}

	waitCalls := func(want int) {
		deadline := time.Now().Add(2 * time.Second)
		for {
			callsMu.Lock()
			got := calls
			callsMu.Unlock()
			if got >= want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("refresh calls %d < %d", got, want)
			}
			time.Sleep(2 * time.Millisecond)
		}
	}
	waitSettled := func() {
		deadline := time.Now().Add(2 * time.Second)
		for {
			rec := app.do("GET", "/api/downloads", "")
			entry := decodeJSON(t, rec)["downloaders"].([]any)[0].(map[string]any)
			if entry["refreshing"] == false {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("refresh never settled: %s", rec.Body.String())
			}
			time.Sleep(2 * time.Millisecond)
		}
	}

	g := startGate()
	rec := app.do("GET", "/api/downloads", "")
	expectStatus(t, rec, 200, "")
	wantFirst := `{"takeover_enabled":true,"downloaders":[{"id":"d1","name":"MyQB","items":[],"error":null,"updated_at":null,"refreshing":true}]}`
	if rec.Body.String() != wantFirst {
		t.Fatalf("first snapshot\n%s\nwant\n%s", rec.Body.String(), wantFirst)
	}
	waitCalls(1)
	g.result <- nil
	waitSettled()

	rec = app.do("GET", "/api/downloads", "")
	expectStatus(t, rec, 200, "")
	body := rec.Body.String()
	wantItem := `{"hash":"h1","name":"Movie","progress":100.0,"state":"","size":0,"seeds":0,"peers":0,"eta":0,"popularity":0.0,"added_on":0,"completed_on":0,"download_speed":0,"upload_speed":0,"download_limit":0,"upload_limit":0,"ratio":0.0,"seeding_time":0,"inactive_seeding_time":0,"tags":"take","category":"cat","content_path":"/x","managed":true}`
	wantSecond := `{"takeover_enabled":true,"downloaders":[{"id":"d1","name":"MyQB","items":[` + wantItem + `],"error":null,"updated_at":"2026-01-02T03:04:05+08:00","refreshing":false}]}`
	if body != wantSecond {
		t.Fatalf("second snapshot\n%s\nwant\n%s", body, wantSecond)
	}
	// Within the 5 second window no new refresh starts.
	rec = app.do("GET", "/api/downloads", "")
	if rec.Body.String() != wantSecond {
		t.Fatalf("cached snapshot changed: %s", rec.Body.String())
	}
	callsMu.Lock()
	if calls != 1 {
		t.Fatalf("refresh called again within TTL: %d", calls)
	}
	callsMu.Unlock()

	// After 5 seconds the snapshot is stale; a refresh starts but keeps items.
	advance(6 * time.Second)
	g2 := startGate()
	rec = app.do("GET", "/api/downloads", "")
	expectStatus(t, rec, 200, "")
	got := decodeJSON(t, rec)
	entry := got["downloaders"].([]any)[0].(map[string]any)
	if entry["refreshing"] != true {
		t.Fatalf("expected refreshing true: %v", entry)
	}
	if len(entry["items"].([]any)) != 1 {
		t.Fatalf("stale refresh dropped items: %v", entry)
	}
	waitCalls(2)
	g2.result <- nil
	waitSettled()

	// Error snapshot: empty items, error text, null updated_at.
	advance(6 * time.Second)
	g3 := startGate()
	rec = app.do("GET", "/api/downloads", "")
	expectStatus(t, rec, 200, "")
	waitCalls(3)
	g3.result <- &QbittorrentError{Message: "qBittorrent 用户名或密码错误"}
	waitSettled()
	rec = app.do("GET", "/api/downloads", "")
	expectStatus(t, rec, 200, "")
	got = decodeJSON(t, rec)
	entry = got["downloaders"].([]any)[0].(map[string]any)
	if entry["error"] != "qBittorrent 用户名或密码错误" || entry["updated_at"] != nil || entry["refreshing"] != false {
		t.Fatalf("error snapshot %v", entry)
	}
	if len(entry["items"].([]any)) != 0 {
		t.Fatalf("error snapshot items %v", entry["items"])
	}
}

func TestDownloadsHandlerEndToEndWithFakeServer(t *testing.T) {
	fake := newFakeQb(t)
	fake.setTorrents([]map[string]any{{"hash": "h1", "name": "One", "progress": 0.5, "tags": "take", "category": "cat", "content_path": "/x"}})
	dir := t.TempDir()
	app := newTestApp(t, Deps{DataDir: dir})
	if err := app.service.store.SaveDownloaders([]Settings{fakeSettings(fake)}); err != nil {
		t.Fatal(err)
	}
	if err := app.service.store.SaveQbittorrentManagement(httpsrvOrdered("takeover_enabled", true, "takeover_tags", "take", "takeover_category", "cat")); err != nil {
		t.Fatal(err)
	}
	// First request starts the background snapshot.
	rec := app.do("GET", "/api/downloads", "")
	expectStatus(t, rec, 200, "")
	deadline := time.Now().Add(2 * time.Second)
	for {
		rec = app.do("GET", "/api/downloads", "")
		got := decodeJSON(t, rec)
		entry := got["downloaders"].([]any)[0].(map[string]any)
		items := entry["items"].([]any)
		if len(items) == 1 && entry["refreshing"] == false {
			item := items[0].(map[string]any)
			if item["managed"] != true || item["progress"] != float64(50) {
				t.Fatalf("item %v", item)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("snapshot never refreshed: %s", rec.Body.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestPathCheckHandlerAndPathMapping(t *testing.T) {
	fake := newFakeQb(t)
	accessibleDir := t.TempDir()
	accessiblePath := filepath.Join(accessibleDir, "MovieA")
	if err := os.WriteFile(accessiblePath, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	fake.setTorrents([]map[string]any{
		{"hash": "h1", "name": "Accessible", "tags": "a,b", "category": "cat", "progress": 1, "content_path": filepath.ToSlash(accessiblePath)},
		{"hash": "h2", "name": "Missing", "tags": "a", "category": "cat", "progress": 1, "content_path": "/nonexistent/path/Missing"},
		{"hash": "h3", "name": "SkipTag", "tags": "z", "category": "cat", "progress": 1, "content_path": filepath.ToSlash(accessiblePath)},
		{"hash": "h4", "name": "EmptyPath", "tags": "a", "category": "cat", "progress": 1, "content_path": ""},
	})
	dir := t.TempDir()
	app := newTestApp(t, Deps{DataDir: dir})
	if err := app.service.store.SaveDownloaders([]Settings{fakeSettings(fake)}); err != nil {
		t.Fatal(err)
	}

	rec := app.do("POST", "/api/downloads/auto-scrape/path-check", `{"tags":" a ","category":" cat "}`)
	expectStatus(t, rec, 200, "")
	got := decodeJSON(t, rec)
	if got["ok"] != false || got["candidates"] != float64(2) || got["accessible"] != float64(1) {
		t.Fatalf("path check %v", got)
	}
	issues := got["issues"].([]any)
	if len(issues) != 1 || issues[0] != "Missing：/nonexistent/path/Missing 无法映射到当前环境可访问的文件" {
		t.Fatalf("issues %v", issues)
	}
	if got["message"] != "路径映射可识别当前匹配下载任务。" {
		t.Fatalf("message %v", got["message"])
	}

	rec = app.do("POST", "/api/downloads/auto-scrape/path-check", `{"tags":"zz","category":""}`)
	expectStatus(t, rec, 200, "")
	got = decodeJSON(t, rec)
	if got["ok"] != true || got["candidates"] != float64(0) || got["accessible"] != float64(0) || len(got["issues"].([]any)) != 0 {
		t.Fatalf("no candidates %v", got)
	}
	if got["message"] != "未找到可验证的现有下载任务；规则已允许创建，首个匹配任务会再次校验路径。" {
		t.Fatalf("no candidate message %v", got["message"])
	}

	// Read error: issue uses the downloader name but does not fail ok.
	closed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := closed.URL
	closed.Close()
	dead := Settings{ID: "d2", Name: "Dead", Type: "qbittorrent", URL: deadURL, Username: "u", Password: "p"}
	if err := app.service.store.SaveDownloaders([]Settings{dead}); err != nil {
		t.Fatal(err)
	}
	rec = app.do("POST", "/api/downloads/auto-scrape/path-check", `{}`)
	expectStatus(t, rec, 200, "")
	got = decodeJSON(t, rec)
	issues = got["issues"].([]any)
	if len(issues) != 1 || issues[0] != "Dead 无法读取：无法连接 qBittorrent，请检查服务地址后重试" {
		t.Fatalf("read error issues %v", issues)
	}
	if got["ok"] != true || got["candidates"] != float64(0) {
		t.Fatalf("read error result %v", got)
	}

	// Validation.
	rec = app.do("POST", "/api/downloads/auto-scrape/path-check", `{"tags":123}`)
	expectStatus(t, rec, 422, "请求内容格式无效")
	rec = app.do("POST", "/api/downloads/auto-scrape/path-check", `{"tags":"`+strings.Repeat("x", 513)+`"}`)
	expectStatus(t, rec, 422, "请求内容格式无效")

	// Path mapping translation with longest prefix first.
	mappings := []PathMapping{
		{ID: "1", SourcePath: "/remote", TargetPath: "/target-short"},
		{ID: "2", SourcePath: "/remote/media", TargetPath: accessibleDir},
	}
	mapped := mapDownloadPath("/remote/media/Movie A", mappings)
	if mapped != filepath.Clean(filepath.Join(accessibleDir, "Movie A")) {
		t.Fatalf("mapped %q", mapped)
	}
	driveMapped := mapDownloadPath("D:/Downloads/Item", []PathMapping{{SourcePath: "d:/downloads", TargetPath: "/local"}})
	if driveMapped != filepath.Clean(filepath.Join("/local", "Item")) {
		t.Fatalf("drive mapped %q", driveMapped)
	}
	if mapDownloadPath("  /other/file/ ", mappings) != "  /other/file/ " {
		t.Fatalf("no mapping result %q", mapDownloadPath("  /other/file/ ", mappings))
	}
	if mapDownloadPath("   ", mappings) != "" {
		t.Fatalf("empty source %q", mapDownloadPath("   ", mappings))
	}
	if mapDownloadPath("/remote", []PathMapping{{SourcePath: "/remote", TargetPath: "/local/"}}) != filepath.Clean("/local/") {
		t.Fatalf("root mapping %q", mapDownloadPath("/remote", []PathMapping{{SourcePath: "/remote", TargetPath: "/local/"}}))
	}
}

func TestRemoveManagedDownloadHandler(t *testing.T) {
	fake := newFakeQb(t)
	fake.setTorrents([]map[string]any{
		{"hash": "m1", "name": "Managed", "tags": "take", "category": "cat", "progress": 1, "content_path": "/x/m1"},
	})
	dir := t.TempDir()
	app := newTestApp(t, Deps{DataDir: dir})
	if err := app.service.store.SaveDownloaders([]Settings{fakeSettings(fake)}); err != nil {
		t.Fatal(err)
	}
	// Takeover enabled, matching m1.
	if err := app.service.store.SaveQbittorrentManagement(httpsrvOrdered("takeover_enabled", true, "takeover_tags", "take", "takeover_category", "cat")); err != nil {
		t.Fatal(err)
	}

	rec := app.do("DELETE", "/api/downloads/missing/m1", "")
	expectStatus(t, rec, 404, "下载器不存在")

	rec = app.do("DELETE", "/api/downloads/d1/unknown", "")
	expectStatus(t, rec, 404, "该任务不在当前接管范围内")

	// Takeover disabled: nothing is managed.
	if err := app.service.store.SaveQbittorrentManagement(httpsrvOrdered("takeover_enabled", false)); err != nil {
		t.Fatal(err)
	}
	rec = app.do("DELETE", "/api/downloads/d1/m1", "")
	expectStatus(t, rec, 404, "该任务不在当前接管范围内")

	if err := app.service.store.SaveQbittorrentManagement(httpsrvOrdered("takeover_enabled", true, "takeover_tags", "take", "takeover_category", "cat")); err != nil {
		t.Fatal(err)
	}
	rec = app.do("DELETE", "/api/downloads/d1/m1", "")
	expectStatus(t, rec, 200, "")
	if rec.Body.String() != `{"ok":true}` {
		t.Fatalf("delete response %s", rec.Body.String())
	}
	sawDelete := false
	for _, req := range fake.requests() {
		if req.Path == "/api/v2/torrents/delete" {
			sawDelete = true
			if req.Form != "hashes=m1&deleteFiles=false" {
				t.Fatalf("delete form %q", req.Form)
			}
		}
	}
	if !sawDelete {
		t.Fatal("delete endpoint not called")
	}

	// List failure -> 400.
	fake.mu.Lock()
	fake.infoStatus = 500
	fake.infoBody = "failed"
	fake.mu.Unlock()
	rec = app.do("DELETE", "/api/downloads/d1/m1", "")
	expectStatus(t, rec, 400, "qBittorrent API 请求失败（HTTP 500）：failed")
	fake.mu.Lock()
	fake.infoStatus = 0
	fake.mu.Unlock()

	// Delete failure -> 400.
	fake.mu.Lock()
	fake.setErr["/api/v2/torrents/delete"] = 500
	fake.mu.Unlock()
	rec = app.do("DELETE", "/api/downloads/d1/m1", "")
	expectStatus(t, rec, 400, "qBittorrent API 请求失败（HTTP 500）：set failed")
}

func TestDownloaderRoutesGuardAndRegistration(t *testing.T) {
	dir := t.TempDir()
	app := newTestApp(t, Deps{DataDir: dir})
	routes := []struct {
		method string
		path   string
	}{
		{"GET", "/api/downloaders"},
		{"POST", "/api/downloaders"},
		{"POST", "/api/downloaders/test"},
		{"DELETE", "/api/downloaders/d1"},
		{"PUT", "/api/downloaders/d1"},
		{"POST", "/api/downloaders/d1/test"},
		{"GET", "/api/downloads"},
		{"POST", "/api/downloads/auto-scrape/path-check"},
		{"GET", "/api/downloads/settings"},
		{"PUT", "/api/downloads/settings"},
		{"DELETE", "/api/downloads/d1/h1"},
		{"GET", "/api/qbittorrent/settings"},
		{"PUT", "/api/qbittorrent/settings"},
		{"POST", "/api/qbittorrent/test"},
	}
	for _, route := range routes {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(route.method, route.path, strings.NewReader("{}"))
		app.mux.ServeHTTP(rec, req)
		if rec.Header().Get("X-Guard") == "" {
			t.Fatalf("%s %s not registered (status %d)", route.method, route.path, rec.Code)
		}
	}

	// The guard receives the frozen route pattern (with placeholders).
	rec := httptest.NewRecorder()
	app.mux.ServeHTTP(rec, httptest.NewRequest("PUT", "/api/downloaders/d1", strings.NewReader(`{"name":"N","url":"http://127.0.0.1:1","username":"u"}`)))
	if rec.Header().Get("X-Guard") != "PUT /api/downloaders/{downloader_id}" {
		t.Fatalf("guard header %q", rec.Header().Get("X-Guard"))
	}

	// No guard at all -> every route answers 503.
	unwired := New(Deps{DataDir: t.TempDir()})
	mux := http.NewServeMux()
	unwired.RegisterRoutes(mux)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/downloaders", nil))
	expectStatus(t, rec, 503, "下载器管理路由尚未完成鉴权装配")
}

func TestStorePathMappingsAndPresetSeed(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir, "", nil)
	if err := store.data.WriteBytes(tasks.FilePathMappings, []byte(`{"mappings":[{"id":"m1","source_path":" /remote ","target_path":" /local "},{"source_path":"","target_path":"x"},{"source_path":"/a","target_path":"/b"}]}`)); err != nil {
		t.Fatal(err)
	}
	mappings := store.ListPathMappings()
	if len(mappings) != 2 || mappings[0].ID != "m1" || mappings[0].SourcePath != "/remote" || mappings[0].TargetPath != "/local" {
		t.Fatalf("mappings %+v", mappings)
	}
	if mappings[1].ID == "" || mappings[1].SourcePath != "/a" {
		t.Fatalf("generated id %+v", mappings[1])
	}
	// List form is accepted too.
	if err := store.data.WriteBytes(tasks.FilePathMappings, []byte(`[{"source_path":"/x","target_path":"/y"}]`)); err != nil {
		t.Fatal(err)
	}
	if mappings = store.ListPathMappings(); len(mappings) != 1 || mappings[0].SourcePath != "/x" {
		t.Fatalf("list mappings %+v", mappings)
	}

	// Missing presets file seeds the default preset from the vendor config.
	vendorDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(vendorDir, "config.yml"), []byte("scanner:\n  input_directory: null\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	seedStore := NewStore(dir, vendorDir, nil)
	if !seedStore.PresetExists("default") {
		t.Fatal("default preset should be seeded")
	}
	if seedStore.PresetExists("missing") {
		t.Fatal("missing preset must not exist")
	}
	// Corrupt presets.json: Present check returns false.
	if err := seedStore.data.WriteBytes(tasks.FilePresets, []byte("{bad json")); err != nil {
		t.Fatal(err)
	}
	if seedStore.PresetExists("default") {
		t.Fatal("corrupt presets should not match")
	}
}
