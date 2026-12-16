package wire

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"javsp-go/internal/contracts"
	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/httpsrv"
	"javsp-go/internal/tasks"
)

// newTestApp boots the full wiring in a temp data dir with background ticks
// disabled so tests stay deterministic.
func newTestApp(t *testing.T) *App {
	t.Helper()
	app, err := New(Options{
		DataDir:          t.TempDir(),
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
	return app
}

type testClient struct {
	t      *testing.T
	base   string
	cookie *http.Cookie
}

func (c *testClient) do(t *testing.T, method, path string, body any) (*http.Response, []byte) {
	t.Helper()
	var reader io.Reader
	switch typed := body.(type) {
	case nil:
	case []byte:
		reader = bytes.NewReader(typed)
	case string:
		reader = strings.NewReader(typed)
	default:
		raw, err := json.Marshal(typed)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, c.base+path, reader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.cookie != nil {
		req.AddCookie(c.cookie)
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

// login authenticates as admin (FileUserStore seeds admin/admin) and stores
// the session cookie.
func login(t *testing.T, base string) *testClient {
	t.Helper()
	client := &testClient{t: t, base: base}
	resp, payload := client.do(t, "POST", "/api/auth/login", map[string]string{"username": "admin", "password": "admin"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login status=%d body=%s", resp.StatusCode, payload)
	}
	for _, cookie := range resp.Cookies() {
		if strings.HasPrefix(cookie.Name, "javsp_web_session") {
			client.cookie = cookie
		}
	}
	if client.cookie == nil {
		t.Fatalf("login set no session cookie")
	}
	return client
}

// TestWiredAppServesCoreSurface is the combined wiring check: every A2/A3/A4
// capability mounted by wire answers with its implementation instead of the
// httpsrv 501 stub, and the routes still unimplemented keep the stub contract.
func TestWiredAppServesCoreSurface(t *testing.T) {
	app := newTestApp(t)
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)

	ok := []struct {
		method string
		path   string
		body   any
	}{
		{"GET", "/health", nil},
		{"GET", "/api/public-info", nil},
		{"GET", "/api/runtime", nil},
		{"GET", "/api/tasks?view=all", nil},
		{"GET", "/api/tasks?view=overview", nil},
		{"GET", "/api/tasks/selection", nil},
		{"GET", "/api/library/collection/rules", nil},
		{"GET", "/api/discovery", nil},
		{"GET", "/api/discovery/sources", nil},
		{"GET", "/api/channel-health", nil},
		{"GET", "/api/cookiecloud", nil},
		{"GET", "/api/subscriptions", nil},
		{"GET", "/api/ai/settings", nil},
		{"GET", "/api/manual-browser", nil},
		{"GET", "/api/fnos-bridge/config", nil},
		{"GET", "/api/fnos-bridge/status", nil},
		{"GET", "/api/fnos-bridge/logs", nil},
		{"POST", "/api/extension/owned", map[string]any{"ids": []string{"ABC-123"}}},
	}
	for _, c := range ok {
		resp, payload := client.do(t, c.method, c.path, c.body)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s %s status=%d body=%s", c.method, c.path, resp.StatusCode, truncate(string(payload), 200))
		}
		if resp.Header.Get("X-JavSP-Stub") == "1" {
			t.Errorf("%s %s still routes to the 501 stub", c.method, c.path)
		}
	}

	// Routes whose capability is still missing keep the frozen 501 stub
	// (X-JavSP-Stub header + Chinese detail).
	stubs := []struct {
		method string
		path   string
		body   any
	}{
		{"GET", "/api/presets", nil},
		{"GET", "/api/media-servers", nil},
		{"POST", "/api/tasks", map[string]any{"input_directory": "/tmp"}},
		{"POST", "/api/tasks/plan", map[string]any{"input_directory": "/tmp"}},
		{"GET", "/api/update", nil},
		{"GET", "/api/sakura/market", nil},
		{"GET", "/api/path/options", nil},
	}
	for _, c := range stubs {
		resp, payload := client.do(t, c.method, c.path, c.body)
		if resp.StatusCode != http.StatusNotImplemented {
			t.Errorf("%s %s status=%d want 501 body=%s", c.method, c.path, resp.StatusCode, truncate(string(payload), 160))
			continue
		}
		if resp.Header.Get("X-JavSP-Stub") != "1" {
			t.Errorf("%s %s missing X-JavSP-Stub header", c.method, c.path)
		}
	}

	// /api/image-search/* answers 503 "索引未就绪" because A3 ports feature
	// extraction but not the ImageIndex sqlite worker (documented gap), which is
	// the Python pre-startup contract rather than the 501 stub.
	respImage, payloadImage := client.do(t, "GET", "/api/image-search/status", nil)
	if respImage.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("image-search status=%d want 503 body=%s", respImage.StatusCode, payloadImage)
	}
	if respImage.Header.Get("X-JavSP-Stub") == "1" {
		t.Errorf("image-search status still stubbed")
	}

	// Auth is enforced on wired routes exactly like the frozen route table.
	anon := &testClient{t: t, base: server.URL}
	resp, _ := anon.do(t, "POST", "/api/tasks", map[string]any{"input_directory": "/tmp"})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("anonymous POST /api/tasks status=%d want 401", resp.StatusCode)
	}
	resp, _ = anon.do(t, "GET", "/api/ai/settings", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("anonymous GET /api/ai/settings status=%d want 401", resp.StatusCode)
	}
	// Internal manual-browser callback without a token is rejected by A4.
	resp, payload := anon.do(t, "POST", "/api/manual-browser/internal/fetch", map[string]any{})
	if resp.StatusCode == http.StatusNotImplemented || resp.Header.Get("X-JavSP-Stub") == "1" {
		t.Errorf("internal fetch still stub: status=%d body=%s", resp.StatusCode, payload)
	}
	if resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusForbidden {
		t.Errorf("internal fetch without token status=%d want 401/403 body=%s", resp.StatusCode, truncate(string(payload), 160))
	}
}

// TestTaskReadAndWritePaths walks an A2 task through the wired read
// (TaskQuerySource) and write (cancel/delete/clear) endpoints.
func TestTaskReadAndWritePaths(t *testing.T) {
	app := newTestApp(t)
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)
	ctx := context.Background()

	task := tasks.Task{
		"id":              "T-1",
		"status":          string(contracts.TaskSucceeded),
		"created_at":      "2026-12-01T00:00:00+00:00",
		"updated_at":      "2026-12-01T00:05:00+00:00",
		"task_type":       "scrape",
		"title":           "ABC-123 测试片",
		"input_directory": "/library/ABC-123",
		"progress":        map[string]any{"output": map[string]any{"save_dir": "/library/ABC-123"}},
	}
	if err := app.Tasks.Upsert(ctx, task); err != nil {
		t.Fatalf("upsert task: %v", err)
	}

	resp, payload := client.do(t, "GET", "/api/tasks?view=all", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/tasks?view=all status=%d body=%s", resp.StatusCode, payload)
	}
	var page map[string]any
	if err := json.Unmarshal(payload, &page); err != nil {
		t.Fatalf("decode page: %v", err)
	}
	items, _ := page["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("page items=%d want 1 payload=%s", len(items), payload)
	}
	if id, _ := items[0].(map[string]any)["id"].(string); id != "T-1" {
		t.Fatalf("item id=%v", items[0])
	}

	resp, payload = client.do(t, "GET", "/api/tasks/T-1", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/tasks/T-1 status=%d body=%s", resp.StatusCode, payload)
	}
	var detail map[string]any
	if err := json.Unmarshal(payload, &detail); err != nil {
		t.Fatalf("decode detail: %v", err)
	}
	if detail["id"] != "T-1" {
		t.Fatalf("detail=%v", detail)
	}
	if _, ok := detail["added_at"]; !ok {
		t.Fatalf("detail missing added_at backfill: %v", detail)
	}

	resp, payload = client.do(t, "POST", "/api/tasks/completed/clear", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("completed/clear status=%d body=%s", resp.StatusCode, payload)
	}
	var cleared map[string]any
	if err := json.Unmarshal(payload, &cleared); err != nil {
		t.Fatalf("decode clear: %v", err)
	}
	if cleared["deleted"] != float64(1) {
		t.Fatalf("cleared=%v want deleted=1", cleared)
	}
	if _, err := app.Tasks.Record(ctx, "T-1", false); err != nil {
		t.Fatalf("record after clear: %v", err)
	}

	// Deleting a missing task keeps the Python 400 message.
	resp, payload = client.do(t, "DELETE", "/api/tasks/T-1", nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("delete missing status=%d body=%s", resp.StatusCode, payload)
	}
	if !strings.Contains(string(payload), "任务不存在或仍在运行") {
		t.Fatalf("delete missing detail=%s", payload)
	}
}

// TestCollectionRulesRoundTripPersistsThroughDataStore checks the wired
// CollectionStore persists rules in data/collection-rules.json.
func TestCollectionRulesRoundTripPersistsThroughDataStore(t *testing.T) {
	app := newTestApp(t)
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)

	body := map[string]any{
		"duration_threshold_minutes": 240,
		"number_features":            []string{"OFJE", "ABC"},
		"suffix_number_features":     []string{"-C"},
		"tag_names":                  []string{"合集"},
	}
	resp, payload := client.do(t, "PUT", "/api/library/collection/rules", body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT rules status=%d body=%s", resp.StatusCode, payload)
	}
	resp, payload = client.do(t, "GET", "/api/library/collection/rules", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET rules status=%d body=%s", resp.StatusCode, payload)
	}
	var rules map[string]any
	if err := json.Unmarshal(payload, &rules); err != nil {
		t.Fatalf("decode rules: %v", err)
	}
	if rules["duration_threshold_minutes"] != float64(240) {
		t.Fatalf("threshold=%v", rules["duration_threshold_minutes"])
	}
	// The rules file must be readable by a fresh app (single-writer data/ file).
	reopened, err := New(Options{DataDir: app.Options.DataDir, WebDir: app.Options.WebDir, VendorDir: app.Options.VendorDir, DisableScheduler: true, DisableManager: true})
	if err != nil {
		t.Fatalf("reopen app: %v", err)
	}
	defer reopened.Close()
	reloaded := reopened.Server.Collection.PublicRules()
	if reloaded.String("duration_threshold_minutes") != "240" {
		t.Fatalf("reloaded rules=%s", pyjson.DumpString(reloaded))
	}
}

// TestSQLiteCollectionMatchesMemoryCollection proves the SQLite-backed store
// emits byte-identical public payloads to httpsrv's reference MemoryCollection.
func TestSQLiteCollectionMatchesMemoryCollection(t *testing.T) {
	item := func(metadata map[string]any, id string) *httpsrv.OrderedMap {
		return httpsrv.NewOrderedMap().
			Set("id", id).
			Set("title", "ABC-123").
			Set("progress", httpsrv.NewOrderedMap().Set("metadata", pyjson.ConvertToOrdered(metadata)))
	}
	meta := map[string]any{"duration": 320, "dvdid": "OFJE-123", "tags": []any{"合集"}}

	// Runs the same operation sequence on a store and serialises every public
	// payload (timestamps aside, which differ by wall clock).
	run := func(store httpsrv.CollectionStore) string {
		first := item(meta, "A")
		if err := store.Enrich([]*httpsrv.OrderedMap{first}); err != nil {
			t.Fatalf("enrich: %v", err)
		}
		judged, err := store.JudgeItem(item(meta, "B"))
		if err != nil {
			t.Fatalf("judge: %v", err)
		}
		manualState := httpsrv.CollectionState
		manual, err := store.SetManual(item(meta, "C"), &manualState)
		if err != nil {
			t.Fatalf("set manual: %v", err)
		}
		cleared, err := store.SetManual(item(meta, "C"), nil)
		if err != nil {
			t.Fatalf("clear manual: %v", err)
		}
		if _, err := store.RecomputeAll([]*httpsrv.OrderedMap{item(meta, "B")}); err != nil {
			t.Fatalf("recompute: %v", err)
		}
		strip := func(obj *httpsrv.OrderedMap) any {
			if obj == nil {
				return nil
			}
			clone := obj.Clone()
			clone.Delete("updated_at")
			if auto := clone.Map("auto"); auto != nil {
				auto.Set("updated_at", "")
			}
			return clone
		}
		return pyjson.DumpString([]any{
			strip(first.Map("collection")), strip(judged), strip(manual), strip(cleared),
		})
	}

	sqliteStore := &sqliteCollection{app: newTestApp(t)}
	got := run(sqliteStore)
	want := run(httpsrv.NewMemoryCollection())
	if got != want {
		t.Fatalf("sqlite collection differs from memory reference:\n got=%s\nwant=%s", got, want)
	}
	if key, ok := sqliteStore.JudgmentKey(); !ok || !strings.HasPrefix(key, "[") {
		t.Fatalf("JudgmentKey=%q ok=%v", key, ok)
	}
}

// TestDiscoverySourceUsesRankingCache verifies the wired DiscoverySource reads
// through A4's RankingCache (422 selection errors, sources list, first page).
func TestDiscoverySourceUsesRankingCache(t *testing.T) {
	app := newTestApp(t)
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)

	resp, payload := client.do(t, "GET", "/api/discovery/sources", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("sources status=%d body=%s", resp.StatusCode, payload)
	}
	var sources map[string]any
	if err := json.Unmarshal(payload, &sources); err != nil {
		t.Fatalf("decode sources: %v", err)
	}
	if list, _ := sources["sources"].([]any); len(list) != 5 {
		t.Fatalf("sources=%v want 5 built-in sources", sources["sources"])
	}

	// Unknown source is a selection error -> 422 with A4's Chinese message.
	resp, payload = client.do(t, "GET", "/api/discovery/rankings?source=nope&period=daily", nil)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("unknown source status=%d body=%s", resp.StatusCode, payload)
	}

	// First page snapshot for a valid source comes from the cache (empty, not 501).
	resp, payload = client.do(t, "GET", "/api/discovery/rankings/first-page?source=javdb&period=daily", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("first-page status=%d body=%s", resp.StatusCode, payload)
	}
	if resp.Header.Get("X-JavSP-Stub") == "1" {
		t.Fatalf("first-page still stub")
	}
}

// TestCookieCloudSettingsRoundTrip covers the wired A4 CookieCloud settings.
func TestCookieCloudSettingsRoundTrip(t *testing.T) {
	app := newTestApp(t)
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)

	resp, payload := client.do(t, "GET", "/api/cookiecloud", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET cookiecloud status=%d body=%s", resp.StatusCode, payload)
	}
	var current map[string]any
	if err := json.Unmarshal(payload, &current); err != nil {
		t.Fatalf("decode cookiecloud: %v", err)
	}
	if current["enabled"] != false {
		t.Fatalf("default enabled=%v", current["enabled"])
	}
	if _, ok := current["sync"]; !ok {
		t.Fatalf("GET /api/cookiecloud missing sync block: %s", payload)
	}

	resp, payload = client.do(t, "PUT", "/api/cookiecloud", map[string]any{
		"enabled": true, "server_url": "https://cc.example", "uuid": "abc", "password": "secret",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT cookiecloud status=%d body=%s", resp.StatusCode, payload)
	}
	var saved map[string]any
	if err := json.Unmarshal(payload, &saved); err != nil {
		t.Fatalf("decode saved: %v", err)
	}
	if saved["has_password"] != true || saved["server_url"] != "https://cc.example" {
		t.Fatalf("saved=%v", saved)
	}
	if _, leaked := saved["password"]; leaked {
		t.Fatalf("PUT response leaked password: %v", saved)
	}

	// Validation mirrors server.update_cookiecloud.
	resp, payload = client.do(t, "PUT", "/api/cookiecloud", map[string]any{"enabled": true, "clear_password": true})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("clear-enabled status=%d body=%s", resp.StatusCode, payload)
	}
}

// TestFnosBridgeConfigWired covers the A3 fnos settings surface.
func TestFnosBridgeConfigWired(t *testing.T) {
	app := newTestApp(t)
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)

	resp, payload := client.do(t, "GET", "/api/fnos-bridge/config", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET fnos config status=%d body=%s", resp.StatusCode, payload)
	}
	var config map[string]any
	if err := json.Unmarshal(payload, &config); err != nil {
		t.Fatalf("decode fnos config: %v", err)
	}
	settingsMap, _ := config["settings"].(map[string]any)
	if settingsMap == nil {
		t.Fatalf("missing settings block: %s", payload)
	}
	if _, ok := settingsMap["media_dirs"]; !ok {
		t.Fatalf("settings missing media_dirs: %v", settingsMap)
	}

	resp, payload = client.do(t, "PUT", "/api/fnos-bridge/config", map[string]any{
		"settings": map[string]any{"enabled": false, "media_dirs": []string{"/video"}},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT fnos config status=%d body=%s", resp.StatusCode, payload)
	}
	if !strings.Contains(string(payload), `"enabled":false`) {
		t.Fatalf("PUT fnos config body=%s", payload)
	}

	resp, payload = client.do(t, "POST", "/api/fnos-bridge/run", map[string]any{"mode": "bogus"})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(payload), "同步模式只能是增量或全库") {
		t.Fatalf("fnos run bad mode status=%d body=%s", resp.StatusCode, payload)
	}
}

// TestSubscriptionsWired covers A4 subscriptions CRUD on the wired routes.
func TestSubscriptionsWired(t *testing.T) {
	app := newTestApp(t)
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)

	resp, payload := client.do(t, "GET", "/api/subscriptions", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list status=%d body=%s", resp.StatusCode, payload)
	}
	resp, payload = client.do(t, "POST", "/api/subscriptions", map[string]any{"kind": "film", "value": "abc-123"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create status=%d body=%s", resp.StatusCode, payload)
	}
	var created map[string]any
	if err := json.Unmarshal(payload, &created); err != nil {
		t.Fatalf("decode created: %v", err)
	}
	id, _ := created["id"].(string)
	if id == "" {
		t.Fatalf("created row missing id: %s", payload)
	}
	resp, payload = client.do(t, "GET", "/api/subscriptions/"+id, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get status=%d body=%s", resp.StatusCode, payload)
	}
	resp, payload = client.do(t, "PATCH", "/api/subscriptions/"+id, map[string]any{"paused": true})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("patch status=%d body=%s", resp.StatusCode, payload)
	}
	resp, payload = client.do(t, "DELETE", "/api/subscriptions/"+id, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete status=%d body=%s", resp.StatusCode, payload)
	}
	resp, payload = client.do(t, "GET", "/api/subscriptions/"+id, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("get deleted status=%d body=%s", resp.StatusCode, payload)
	}
	// Invalid film code keeps the Python 422 detail.
	resp, payload = client.do(t, "POST", "/api/subscriptions", map[string]any{"kind": "film", "value": "??"})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("invalid film status=%d body=%s", resp.StatusCode, payload)
	}
}

// TestExtensionDraftAndOwnedWired covers the A4 extension API on the wired mux.
func TestExtensionDraftAndOwnedWired(t *testing.T) {
	app := newTestApp(t)
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)

	resp, payload := client.do(t, "POST", "/api/extension/owned", map[string]any{"ids": []string{"ABC-123"}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("owned status=%d body=%s", resp.StatusCode, payload)
	}
	// Anonymous access is refused by the ExtensionAPI session callback.
	anon := &testClient{t: t, base: server.URL}
	resp, _ = anon.do(t, "POST", "/api/extension/owned", map[string]any{"ids": []string{"ABC-123"}})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous owned status=%d want 401", resp.StatusCode)
	}
}

// TestAppInventoryMarksOwnedFilms checks the owned-marker inventory built from
// the A2 catalog (discovery.Inventory parity) and the LibrarySources catalog
// adapter reading library_films.
func TestAppInventoryMarksOwnedFilms(t *testing.T) {
	app := newTestApp(t)
	insertCatalogFilm(t, app, "F-1", `{"id":"F-1","created_at":"2026-12-01T00:00:00+00:00","cover_count":1,
		"title":"ABC-123","progress":{"metadata":{"dvdid":"ABC-123","title":"ABC-123"},"output":{"save_dir":"/library/ABC-123"}}}`)

	items, err := (&librarySources{app: app}).Catalog()
	if err != nil {
		t.Fatalf("catalog: %v", err)
	}
	if len(items) != 1 || items[0].String("id") != "F-1" {
		t.Fatalf("catalog items=%v", items)
	}
	// The pipeline needs the _video_paths/_original_paths helper fields on every
	// catalog row (task_store.catalog parity); with no input files the fallback
	// is [input_directory].
	if !items[0].Has("_video_paths") || !items[0].Has("_original_paths") {
		t.Fatalf("catalog item missing helper fields: %s", pyjson.DumpString(items[0]))
	}
	if got := pyjson.DumpString(mustGetAny(items[0], "_video_paths")); got != "[null]" {
		t.Fatalf("_video_paths=%s want [null] fallback", got)
	}

	inv := app.inventory()
	marked := inv.mark(map[string]any{"code": "ABC-123", "cover": "https://example.invalid/p.jpg"})
	if marked["owned"] != true {
		t.Fatalf("owned=%v want true (item=%v)", marked["owned"], marked)
	}
	if marked["film_id"] != "F-1" {
		t.Fatalf("film_id=%v", marked["film_id"])
	}
	if marked["backdrop"] != "/api/tasks/F-1/backdrop" {
		t.Fatalf("backdrop=%v", marked["backdrop"])
	}
	if marked["source_fanart"] != "https://example.invalid/p_fanart.jpg" {
		t.Fatalf("source_fanart=%v", marked["source_fanart"])
	}
	foreign := inv.mark(map[string]any{"code": "ZZZ-999"})
	if foreign["owned"] != false || foreign["film_id"] != "" {
		t.Fatalf("foreign=%v", foreign)
	}
	if _, err := app.ownedIdentifiers(); err != nil {
		t.Fatalf("ownedIdentifiers: %v", err)
	}
}

// TestOverviewReadsCatalogThroughAdapters drives GET /api/tasks?view=overview
// end-to-end: tasks.db library_films -> LibrarySources adapter -> library.go
// payload (ordered item, ETag, 304 revalidation).
func TestOverviewReadsCatalogThroughAdapters(t *testing.T) {
	app := newTestApp(t)
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)
	insertCatalogFilm(t, app, "F-1", `{"id":"F-1","created_at":"2026-12-01T00:00:00+00:00","updated_at":"2026-12-01T00:00:00+00:00",
		"title":"ABC-123 标题","cover_count":1,"fanart_count":0,"added_at":"2026-12-01T00:00:00+00:00",
		"progress":{"metadata":{"dvdid":"ABC-123","title":"ABC-123 标题","actress":["演员甲"],"publish_date":"2026-01-01"},"output":{"save_dir":"/library/ABC-123"}}}`)

	resp, payload := client.do(t, "GET", "/api/tasks?view=overview", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("overview status=%d body=%s", resp.StatusCode, payload)
	}
	etag := resp.Header.Get("ETag")
	if etag == "" || !strings.HasPrefix(etag, "W/\"") {
		t.Fatalf("overview ETag=%q", etag)
	}
	var page map[string]any
	if err := json.Unmarshal(payload, &page); err != nil {
		t.Fatalf("decode overview: %v", err)
	}
	items, _ := page["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("overview items=%d want 1 payload=%s", len(items), truncate(string(payload), 400))
	}
	item, _ := items[0].(map[string]any)
	if item["id"] != "F-1" {
		t.Fatalf("overview item=%v", item)
	}
	// The collection judgment is attached through the SQLite CollectionStore.
	collection, _ := item["collection"].(map[string]any)
	if collection == nil || collection["source"] == nil {
		t.Fatalf("overview item missing collection judgment: %s", truncate(string(payload), 400))
	}
	// Metrics come from tasks.db with Python's key order.
	metrics, _ := page["metrics"].(map[string]any)
	if metrics["total"] == nil {
		t.Fatalf("overview metrics=%v", page["metrics"])
	}
	// Revalidation with the same ETag returns 304 and an empty body.
	req, _ := http.NewRequest("GET", server.URL+"/api/tasks?view=overview", nil)
	req.AddCookie(client.cookie)
	req.Header.Set("If-None-Match", etag)
	notModified, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("revalidate: %v", err)
	}
	defer notModified.Body.Close()
	if notModified.StatusCode != http.StatusNotModified {
		t.Fatalf("revalidate status=%d want 304", notModified.StatusCode)
	}
	// Grouping reads the same merged collection.
	resp, payload = client.do(t, "GET", "/api/tasks/overview-groups?by=actress", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("overview-groups status=%d body=%s", resp.StatusCode, payload)
	}
}

// insertCatalogFilm writes one library_films row through tasks.db (the same
// table A2's catalog projection reads).
func insertCatalogFilm(t *testing.T, app *App, id, summary string) {
	t.Helper()
	db := app.Tasks.DB()
	if db == nil {
		t.Fatal("tasks.db unavailable")
	}
	payload := `{"id":"` + id + `","task_type":"scrape"}`
	if _, err := db.ExecContext(context.Background(),
		"INSERT INTO library_films(id,summary,payload) VALUES(?,?,?)", id, summary, payload); err != nil {
		t.Fatalf("insert library_films: %v", err)
	}
}

func mustGetAny(m *httpsrv.OrderedMap, key string) any {
	v, _ := m.Get(key)
	return v
}

// TestActiveSourcesReadsVendorCrawlerSelection checks the channel-health source
// list is derived from crawler.selection (config.yml / presets / vendor base).
func TestActiveSourcesReadsVendorCrawlerSelection(t *testing.T) {
	vendorDir := filepath.Join("..", "..", "..", "vendor", "JavSP")
	if _, err := os.Stat(filepath.Join(vendorDir, "config.yml")); err != nil {
		t.Skipf("vendor config not available: %v", err)
	}
	// Boot with the repository's vendor dir so SeedData copies the real base
	// config (crawler.selection) like a production data directory.
	app, err := New(Options{
		DataDir:          t.TempDir(),
		WebDir:           t.TempDir(),
		VendorDir:        vendorDir,
		NoVncDir:         t.TempDir(),
		DisableScheduler: true,
		DisableManager:   true,
	})
	if err != nil {
		t.Fatalf("wire.New: %v", err)
	}
	defer app.Close()
	sources := app.activeSources()
	want := map[string]bool{"jabusfix": true, "javdbfix": true, "fc2": true}
	got := map[string]bool{}
	for _, name := range sources {
		got[name] = true
	}
	for name := range want {
		if !got[name] {
			t.Fatalf("activeSources=%v missing %s", sources, name)
		}
	}
	// The 5s cache returns the same slice without re-reading the files.
	if again, ok := app.cachedActive(); !ok || len(again) != len(sources) {
		t.Fatalf("cachedActive=%v ok=%v", again, ok)
	}
}

func truncate(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	return value[:limit] + "…"
}
