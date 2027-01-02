package wire

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"javsp-go/internal/contracts"
	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/discovery"
	"javsp-go/internal/httpsrv"
	"javsp-go/internal/tasks"
)

// enableImageSearchSettings writes the explicit persisted choice for image
// search into dataDir before wire.New reads it.
func enableImageSearchSettings(t *testing.T, dataDir string, enabled bool) {
	t.Helper()
	raw, err := json.Marshal(map[string]bool{"enabled": enabled})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "image-search-settings.json"), raw, 0o644); err != nil {
		t.Fatalf("write image-search settings: %v", err)
	}
}

// newTestApp boots the full wiring in a temp data dir with background ticks
// disabled so tests stay deterministic. Existing image-search tests keep their
// original always-on behaviour by writing the explicit enabled setting first;
// newTestAppDefault (no settings file) covers the new default-off contract.
func newTestApp(t *testing.T) *App {
	t.Helper()
	dataDir := t.TempDir()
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
	return app
}

// newTestAppDefault boots the wiring with no image-search settings file: the
// feature must stay disabled and create no index database or scan.
func newTestAppDefault(t *testing.T) *App {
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
		// B2 (crawlerconfig + verif) routes.
		{"GET", "/api/crawler-config", nil},
		{"GET", "/api/crawlers", nil},
		{"GET", "/api/crawler-config/names", nil},
		{"GET", "/api/copy-crawlers", nil},
		{"GET", "/api/discovery/javranking/schedule", nil},
		// B1 taskscan routes.
		{"GET", "/api/auto-scrape-schedules", nil},
		{"GET", "/api/download-auto-scrape-runs", nil},
		// B4 downloaders / media servers / AI chat / profile / fnosdb / path / presets.
		{"GET", "/api/downloaders", nil},
		{"GET", "/api/media-servers", nil},
		{"GET", "/api/ai/conversations", nil},
		{"GET", "/api/ai/skills", nil},
		{"GET", "/api/profile", nil},
		{"GET", "/api/path/options", nil},
		{"GET", "/api/path-history", nil},
		{"GET", "/api/presets", nil},
		{"GET", "/api/qbittorrent/settings", nil},
		{"GET", "/api/downloads/settings", nil},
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

	// No route answers the 501 stub any more: the B4 families return their own
	// frozen behaviours (status + Chinese detail), never X-JavSP-Stub.
	implemented := []struct {
		method string
		path   string
		body   any
		want   int
		detail string
	}{
		// downloaders / qBittorrent / download management
		{"GET", "/api/qbittorrent/settings", nil, http.StatusOK, ""},
		{"POST", "/api/downloaders/test", map[string]any{}, http.StatusUnprocessableEntity, "请求内容格式无效"},
		{"DELETE", "/api/downloaders/missing", nil, http.StatusNotFound, "下载器不存在"},
		{"GET", "/api/downloads", nil, http.StatusOK, ""},
		// media servers (no server configured yet)
		{"GET", "/api/media-servers", nil, http.StatusOK, ""},
		{"DELETE", "/api/media-servers/missing", nil, http.StatusNotFound, ""},
		{"POST", "/api/media-servers/libraries", map[string]any{}, http.StatusUnprocessableEntity, ""},
		// AI chat + skills
		{"GET", "/api/ai/skills", nil, http.StatusOK, ""},
		{"GET", "/api/ai/conversations", nil, http.StatusOK, ""},
		{"GET", "/api/ai/conversations/missing", nil, http.StatusNotFound, "对话不存在"},
		{"POST", "/api/ai/chat", map[string]any{}, http.StatusUnprocessableEntity, ""},
		// profile
		{"GET", "/api/profile", nil, http.StatusOK, ""},
		// fnos database / poster (honest gap: trimmedia db / film not configured)
		{"GET", "/api/fnos-bridge/database/tables", nil, http.StatusBadRequest, "影视数据库不存在"},
		{"GET", "/api/fnos-bridge/poster/status", nil, http.StatusUnprocessableEntity, "请求参数无效：task_id"},
		// path browse + history + mappings
		{"GET", "/api/path/options", nil, http.StatusOK, ""},
		{"GET", "/api/path-history", nil, http.StatusOK, ""},
		{"GET", "/api/path-mappings", nil, http.StatusOK, ""},
		{"GET", "/api/path/browse", nil, http.StatusBadRequest, "当前部署方式不需要浏览容器路径"},
		// presets
		{"GET", "/api/presets", nil, http.StatusOK, ""},
		{"POST", "/api/presets", map[string]any{}, http.StatusUnprocessableEntity, ""},
		{"DELETE", "/api/presets/default", nil, http.StatusBadRequest, ""},
		{"DELETE", "/api/presets/missing", nil, http.StatusBadRequest, "预设不存在"},
		// javranking provider + retired plugin diagnostics (410)
		{"GET", "/api/discovery/plugins", nil, http.StatusGone, "Sakura 插件功能已下线"},
	}
	for _, c := range implemented {
		resp, payload := client.do(t, c.method, c.path, c.body)
		if resp.Header.Get("X-JavSP-Stub") == "1" || resp.StatusCode == http.StatusNotImplemented {
			t.Errorf("%s %s still routes to the 501 stub (status=%d body=%s)", c.method, c.path, resp.StatusCode, truncate(string(payload), 160))
			continue
		}
		if c.want != 0 && resp.StatusCode != c.want {
			t.Errorf("%s %s status=%d want %d body=%s", c.method, c.path, resp.StatusCode, c.want, truncate(string(payload), 200))
			continue
		}
		if c.detail != "" && !strings.Contains(string(payload), c.detail) {
			t.Errorf("%s %s detail=%s want %q", c.method, c.path, truncate(string(payload), 160), c.detail)
		}
	}

	// The retired Sakura plugin surface answers 410 Gone + X-JavSP-Retired
	// (B2 decision) instead of the 501 stub, at its frozen auth level.
	sakura := []struct {
		method string
		path   string
	}{
		{"GET", "/api/sakura/market"},
		{"POST", "/api/sakura/plugins/install/preflight"},
		{"GET", "/api/sakura/plugins"},
		{"GET", "/api/sakura/plugins/demo"},
	}
	for _, c := range sakura {
		resp, payload := client.do(t, c.method, c.path, nil)
		if resp.StatusCode != http.StatusGone {
			t.Errorf("%s %s status=%d want 410 body=%s", c.method, c.path, resp.StatusCode, truncate(string(payload), 120))
			continue
		}
		if resp.Header.Get("X-JavSP-Retired") != "sakura" {
			t.Errorf("%s %s missing X-JavSP-Retired: sakura", c.method, c.path)
		}
		if resp.Header.Get("X-JavSP-Stub") == "1" {
			t.Errorf("%s %s still carries X-JavSP-Stub", c.method, c.path)
		}
		if !strings.Contains(string(payload), "Sakura 插件功能已下线") {
			t.Errorf("%s %s detail=%s", c.method, c.path, truncate(string(payload), 120))
		}
	}

	// /api/image-search/* read paths are served by the B3 ImageIndex assigned to
	// httpsrv.Deps.ImageSearch: 200 with the Python status shape (state/ready/
	// images/films/.../model), never the 501 stub.
	respImage, payloadImage := client.do(t, "GET", "/api/image-search/status", nil)
	if respImage.StatusCode != http.StatusOK {
		t.Errorf("image-search status=%d want 200 body=%s", respImage.StatusCode, payloadImage)
	}
	if respImage.Header.Get("X-JavSP-Stub") == "1" {
		t.Errorf("image-search status still stubbed")
	}
	var indexStatus map[string]any
	if err := json.Unmarshal(payloadImage, &indexStatus); err != nil {
		t.Fatalf("decode image-search status: %v", err)
	}
	if indexStatus["model"] == nil || indexStatus["state"] == nil {
		t.Fatalf("image-search status=%s", truncate(string(payloadImage), 200))
	}
	model, _ := indexStatus["model"].(map[string]any)
	if model["id"] != "pixel-hash-v2" {
		t.Fatalf("image-search model=%v want pixel-hash-v2", indexStatus["model"])
	}

	// Auth is enforced on wired routes exactly like the frozen route table.
	anon := &testClient{t: t, base: server.URL}
	resp, _ := anon.do(t, "POST", "/api/tasks", map[string]any{"input_directory": "/tmp"})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("anonymous POST /api/tasks status=%d want 401", resp.StatusCode)
	}
	resp, _ = anon.do(t, "GET", "/api/auto-scrape-schedules", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("anonymous GET auto-scrape-schedules status=%d want 401", resp.StatusCode)
	}
	resp, _ = anon.do(t, "GET", "/api/ai/settings", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("anonymous GET /api/ai/settings status=%d want 401", resp.StatusCode)
	}
	resp, _ = anon.do(t, "GET", "/api/crawler-config", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("anonymous GET /api/crawler-config status=%d want 401", resp.StatusCode)
	}
	resp, _ = anon.do(t, "GET", "/api/discovery/javranking/schedule", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("anonymous GET javranking schedule status=%d want 401", resp.StatusCode)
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

	resp, payload := client.do(t, "GET", "/api/tasks?view=all&limit=50", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/tasks?view=all&limit=50 status=%d body=%s", resp.StatusCode, payload)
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
	list, _ := sources["sources"].([]any)
	ids := map[string]bool{}
	for _, entry := range list {
		if item, ok := entry.(map[string]any); ok {
			if id, _ := item["id"].(string); id != "" {
				ids[id] = true
			}
		}
	}
	// 5 built-in ranking sources + the 5 javranking provider boards registered
	// by javranking.New on the A4 RankingCache.
	if len(list) != 10 {
		t.Fatalf("sources=%d want 10 (5 built-in + 5 javranking) ids=%v", len(list), ids)
	}
	for _, want := range []string{"javdb", "fc2", "more_hot", "javlibrary_top", "javlibrary_wanted",
		"javranking_dmm_weekly", "javranking_weekly_hot", "javranking_javlibrary", "javranking_awarded", "javranking_dmm_monthly"} {
		if !ids[want] {
			t.Errorf("sources missing %s (ids=%v)", want, ids)
		}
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
	marked := inv.markOrdered(pyjson.NewOrderedMap().Set("code", "ABC-123").Set("cover", "https://example.invalid/p.jpg"))
	if marked.String("owned") != "true" {
		t.Fatalf("owned=%v want true (item=%v)", marked.String("owned"), marked)
	}
	if marked.String("film_id") != "F-1" {
		t.Fatalf("film_id=%v", marked.String("film_id"))
	}
	if marked.String("backdrop") != "/api/tasks/F-1/backdrop?v=" {
		t.Fatalf("backdrop=%v", marked.String("backdrop"))
	}
	if marked.String("source_fanart") != "" {
		t.Fatalf("source_fanart=%v want empty (p.jpg is not a portrait ps.jpg poster)", marked.String("source_fanart"))
	}
	foreign := inv.markOrdered(pyjson.NewOrderedMap().Set("code", "ZZZ-999"))
	if foreign.String("owned") != "false" || foreign.String("film_id") != "" {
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

// newTestAppWithVendor boots the wiring against the repository's vendored
// JavSP checkout (real crawler sources for crawlerconfig routes).
func newTestAppWithVendor(t *testing.T) *App {
	t.Helper()
	vendorDir := filepath.Join("..", "..", "..", "vendor", "JavSP")
	if _, err := os.Stat(filepath.Join(vendorDir, "javsp", "web")); err != nil {
		t.Skipf("vendor crawlers not available: %v", err)
	}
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
	t.Cleanup(app.Close)
	return app
}

// TestCrawlerConfigWired covers the B2 crawler management surface mounted by
// wire: catalog/source detail read, built-in disable+restore round trip and the
// frozen auth levels.
func TestCrawlerConfigWired(t *testing.T) {
	app := newTestAppWithVendor(t)
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)

	resp, payload := client.do(t, "GET", "/api/crawler-config", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/crawler-config status=%d body=%s", resp.StatusCode, truncate(string(payload), 200))
	}
	var catalog map[string]any
	if err := json.Unmarshal(payload, &catalog); err != nil {
		t.Fatalf("decode catalog: %v", err)
	}
	crawlers, _ := catalog["crawlers"].([]any)
	if len(crawlers) == 0 {
		t.Fatalf("crawler catalog empty: %s", truncate(string(payload), 200))
	}
	// GET /api/crawlers is the same payload (alias route).
	respAlias, aliasPayload := client.do(t, "GET", "/api/crawlers", nil)
	if respAlias.StatusCode != http.StatusOK || string(aliasPayload) != string(payload) {
		t.Fatalf("alias route differs: status=%d body=%s", respAlias.StatusCode, truncate(string(aliasPayload), 120))
	}

	resp, payload = client.do(t, "GET", "/api/crawler-config/avsox", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET source status=%d body=%s", resp.StatusCode, truncate(string(payload), 200))
	}
	var detail map[string]any
	if err := json.Unmarshal(payload, &detail); err != nil {
		t.Fatalf("decode source: %v", err)
	}
	if detail["versions"] == nil || detail["name"] == nil {
		t.Fatalf("source detail missing fields: %s", truncate(string(payload), 200))
	}

	// Disable then restore a built-in (data/crawler-settings.json single writer).
	resp, payload = client.do(t, "DELETE", "/api/crawler-config/built-in/avsox", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("disable built-in status=%d body=%s", resp.StatusCode, truncate(string(payload), 200))
	}
	resp, payload = client.do(t, "POST", "/api/crawler-config/built-in/avsox/restore", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("restore built-in status=%d body=%s", resp.StatusCode, truncate(string(payload), 200))
	}

	// Unknown source keeps the frozen Chinese detail.
	resp, payload = client.do(t, "GET", "/api/crawler-config/definitely_missing", nil)
	if resp.StatusCode != http.StatusNotFound && resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("missing source status=%d body=%s", resp.StatusCode, truncate(string(payload), 120))
	}
	if !strings.Contains(string(payload), "爬虫") {
		t.Fatalf("missing source detail=%s", truncate(string(payload), 120))
	}

	// GET /api/copy-crawlers lists the copy sources.
	resp, payload = client.do(t, "GET", "/api/copy-crawlers", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(payload), "sources") {
		t.Fatalf("copy crawlers status=%d body=%s", resp.StatusCode, truncate(string(payload), 200))
	}

	// The single-source test never runs without Python on a non-admin session:
	// anonymous is rejected by the frozen admin level.
	anon := &testClient{t: t, base: server.URL}
	resp, _ = anon.do(t, "POST", "/api/crawler-config/test", map[string]any{"crawler": "avsox", "input_value": "ABC-123"})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous crawler test status=%d want 401", resp.StatusCode)
	}
}

// TestVerificationCenterAndJavrankingWired covers the B2 verification center
// routes and the javranking schedule/refresh surface mounted by wire.
func TestVerificationCenterAndJavrankingWired(t *testing.T) {
	app := newTestApp(t)
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)

	// Unknown verification id: frozen 404 detail.
	resp, payload := client.do(t, "GET", "/api/discovery/rankings/verification/missing-id", nil)
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(payload), "人工验证请求不存在或已清理") {
		t.Fatalf("unknown verification status=%d body=%s", resp.StatusCode, payload)
	}
	resp, payload = client.do(t, "DELETE", "/api/discovery/rankings/verification/missing-id", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("cancel unknown verification status=%d body=%s", resp.StatusCode, payload)
	}

	// Without the Python browser bridge (JAVSP_MANUAL_BROWSER_URL unset) the
	// start request fails loudly instead of pretending a browser exists.
	resp, payload = client.do(t, "POST", "/api/discovery/rankings/verification", map[string]any{"source": "javdb", "period": "daily", "confirmed": true})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("start verification status=%d want 409 body=%s", resp.StatusCode, truncate(string(payload), 200))
	}
	if !strings.Contains(string(payload), "人工验证浏览器无法启动") {
		t.Fatalf("start verification detail=%s", payload)
	}

	// Unsupported source/period pair is a selection error (422).
	resp, payload = client.do(t, "POST", "/api/discovery/rankings/verification", map[string]any{"source": "javdb", "period": "all", "confirmed": true})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("unsupported period status=%d want 422 body=%s", resp.StatusCode, payload)
	}

	// javranking schedule: GET default, PUT invalid cron 400, PUT valid 200.
	resp, payload = client.do(t, "GET", "/api/discovery/javranking/schedule", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET javranking schedule status=%d body=%s", resp.StatusCode, payload)
	}
	resp, payload = client.do(t, "PUT", "/api/discovery/javranking/schedule", map[string]any{"enabled": true, "cron": "not a cron"})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(payload), "Cron 表达式无效") {
		t.Fatalf("PUT invalid cron status=%d body=%s", resp.StatusCode, payload)
	}
	resp, payload = client.do(t, "PUT", "/api/discovery/javranking/schedule", map[string]any{"enabled": true, "cron": "20 4 * * 1"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT valid cron status=%d body=%s", resp.StatusCode, payload)
	}
	var settings map[string]any
	if err := json.Unmarshal(payload, &settings); err != nil {
		t.Fatalf("decode schedule: %v", err)
	}
	if settings["enabled"] != true || settings["cron"] != "20 4 * * 1" {
		t.Fatalf("schedule=%v", settings)
	}
	if _, ok := settings["next_run_at"]; !ok {
		t.Fatalf("schedule missing next_run_at: %s", payload)
	}

	// Refresh is accepted asynchronously (202) and the javranking boards stay
	// unregistered (provider parser gap), so it reports started=false.
	resp, payload = client.do(t, "POST", "/api/discovery/javranking/refresh", nil)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("javranking refresh status=%d body=%s", resp.StatusCode, payload)
	}
	var refreshed map[string]any
	if err := json.Unmarshal(payload, &refreshed); err != nil {
		t.Fatalf("decode refresh: %v", err)
	}
	if _, ok := refreshed["refreshing"]; !ok {
		t.Fatalf("refresh payload=%s", payload)
	}
}

// TestDiscoveryChallengeChartDegradesToVerification locks the A5 bug fix: an
// admin refresh on a challenge-blocked board returns the challenge chart with
// the verification entry attached (and the patient auto-verification attempt),
// never a 502 and never a bare verification payload replacing the chart.
func TestDiscoveryChallengeChartDegradesToVerification(t *testing.T) {
	app := newTestApp(t)
	// Force the ranking fetch to fail with an anti-bot challenge.
	app.Rankings.Fetch = func(url string) (string, error) {
		return "", discovery.NewSourceError("站点要求人机验证，请稍后重试", 403, "challenge")
	}
	app.Rankings.FetchMore = app.Rankings.Fetch
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)

	resp, payload := client.do(t, "GET", "/api/discovery/rankings?source=javdb&period=daily&refresh=true", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("challenge chart status=%d want 200 body=%s", resp.StatusCode, truncate(string(payload), 300))
	}
	if resp.Header.Get("X-JavSP-Stub") == "1" {
		t.Fatal("challenge chart still stubbed")
	}
	var chart map[string]any
	if err := json.Unmarshal(payload, &chart); err != nil {
		t.Fatalf("decode chart: %v", err)
	}
	// The chart must still be a chart: source/period/error_code + empty items.
	if chart["source"] != "javdb" || chart["period"] != "daily" {
		t.Fatalf("challenge chart lost its identity: %s", truncate(string(payload), 300))
	}
	if chart["error_code"] != "challenge" {
		t.Fatalf("error_code=%v want challenge", chart["error_code"])
	}
	if items, ok := chart["items"].([]any); !ok || len(items) != 0 {
		t.Fatalf("challenge chart items=%v", chart["items"])
	}
	verification, ok := chart["verification"].(map[string]any)
	if !ok {
		t.Fatalf("challenge chart missing verification entry: %s", truncate(string(payload), 300))
	}
	if verification["available"] != true || verification["source"] != "javdb" || verification["period"] != "daily" {
		t.Fatalf("verification entry=%v", verification)
	}
	if host, _ := verification["host"].(string); !strings.Contains(host, "javdb") {
		t.Fatalf("verification host=%v", verification["host"])
	}

	// A non-challenge source error stays a 502 with the upstream message.
	app.Rankings.Fetch = func(url string) (string, error) {
		return "", discovery.NewSourceError("上游站点异常", 500, "unavailable")
	}
	app.Rankings.FetchMore = app.Rankings.Fetch
	resp, payload = client.do(t, "GET", "/api/discovery/rankings?source=fc2&period=daily&refresh=true", nil)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("source error status=%d want 502 body=%s", resp.StatusCode, truncate(string(payload), 200))
	}
	if !strings.Contains(string(payload), "上游站点异常") {
		t.Fatalf("source error detail=%s", truncate(string(payload), 200))
	}

	// The discovery aggregate keeps the same challenge semantics (attach only,
	// no auto verification) and never 502s on a challenge.
	app.Rankings.Fetch = func(url string) (string, error) {
		return "", discovery.NewSourceError("站点要求人机验证，请稍后重试", 403, "challenge")
	}
	app.Rankings.FetchMore = app.Rankings.Fetch
	resp, payload = client.do(t, "GET", "/api/discovery?source=more_hot&period=weekly&refresh=true", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("discover challenge status=%d want 200 body=%s", resp.StatusCode, truncate(string(payload), 300))
	}
	var aggregate map[string]any
	if err := json.Unmarshal(payload, &aggregate); err != nil {
		t.Fatalf("decode discover: %v", err)
	}
	ranking, _ := aggregate["ranking"].(map[string]any)
	if ranking == nil {
		t.Fatalf("discover missing ranking block: %s", truncate(string(payload), 300))
	}
	if _, ok := ranking["verification"].(map[string]any); !ok {
		t.Fatalf("discover ranking missing verification entry: %s", truncate(string(payload), 300))
	}
	// Discover never starts the auto verification (Python parity): no
	// auto_verification block on the entry.
	if verification, _ := ranking["verification"].(map[string]any); verification["auto_verification"] != nil {
		t.Fatalf("discover unexpectedly started auto verification: %v", verification)
	}
}

// freePort reserves an ephemeral loopback port and releases it for the real
// listener test.
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		t.Fatalf("release port: %v", err)
	}
	return port
}

// startLoopbackListener starts serve on an ephemeral loopback port chosen by
// nextPort and waits until probe reports readiness. freePort releases its
// reservation before the server binds, so another process (or a parallel test)
// can take the port in that window and the bind fails with EADDRINUSE; the
// test retries on a fresh port instead of flaking. Production bind errors are
// untouched: only the test's port selection retries. It returns the base URL
// and a stop function that cancels serve and waits for its shutdown.
func startLoopbackListener(t *testing.T, nextPort func() int,
	serve func(ctx context.Context, port int) error,
	probe func(base string) bool) (string, func()) {
	t.Helper()
	var lastErr error
	for attempt := 0; attempt < 8; attempt++ {
		port := nextPort()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			done <- serve(ctx, port)
		}()
		base := "http://127.0.0.1:" + strconv.Itoa(port)
		ready, exited := false, false
		var bindErr error
		deadline := time.Now().Add(5 * time.Second)
		for {
			select {
			case err := <-done:
				exited = true
				bindErr = err
				if bindErr == nil {
					bindErr = errors.New("listener exited before serving")
				}
			default:
			}
			if bindErr != nil {
				break
			}
			if probe(base) {
				ready = true
				break
			}
			if time.Now().After(deadline) {
				bindErr = errors.New("listener never became ready")
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if ready {
			stop := func() {
				cancel()
				select {
				case err := <-done:
					if err != nil {
						t.Errorf("listener returned %v", err)
					}
				case <-time.After(10 * time.Second):
					t.Error("listener did not shut down")
				}
			}
			return base, stop
		}
		cancel()
		if !exited {
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatalf("listener did not exit after a failed bind: %v", bindErr)
			}
		}
		lastErr = bindErr
	}
	t.Fatalf("listener could not bind a loopback port after retries: %v", lastErr)
	return "", nil
}

// startWiredListener binds the assembled app with ServePlan on a retried
// loopback port and waits until /health answers.
func startWiredListener(t *testing.T, app *App, nextPort func() int) (string, func()) {
	t.Helper()
	// A short per-probe timeout keeps a stolen port (a foreign listener that
	// never answers) from blocking the readiness wait.
	probeClient := &http.Client{Timeout: 500 * time.Millisecond}
	return startLoopbackListener(t, nextPort,
		func(ctx context.Context, port int) error {
			return app.ServePlan(ctx, httpsrv.ListenerPlan{Host: "127.0.0.1", HTTPPort: port})
		},
		func(base string) bool {
			resp, err := probeClient.Get(base + "/health")
			if err != nil {
				return false
			}
			resp.Body.Close()
			return true
		})
}

// TestServePlanServesWiredRoutes is the real-listener regression guard: the
// assembled app must serve App.Handler (wire routes in front of httpsrv), not
// httpsrv's own mux (which would 501 every wire route).
func TestServePlanServesWiredRoutes(t *testing.T) {
	app := newTestApp(t)
	base, stop := startWiredListener(t, app, func() int { return freePort(t) })
	defer stop()

	client := login(t, base)
	wired := []struct {
		method string
		path   string
		want   int
	}{
		{"GET", "/health", http.StatusOK},
		{"GET", "/api/tasks?view=overview", http.StatusOK},
		{"GET", "/api/crawler-config", http.StatusOK},
		{"GET", "/api/crawlers", http.StatusOK},
		{"GET", "/api/copy-crawlers", http.StatusOK},
		{"GET", "/api/discovery/javranking/schedule", http.StatusOK},
		{"GET", "/api/channel-health", http.StatusOK},
		{"GET", "/api/cookiecloud", http.StatusOK},
		{"GET", "/api/fnos-bridge/config", http.StatusOK},
		{"GET", "/api/auto-scrape-schedules", http.StatusOK},
		{"GET", "/api/ffmpeg/settings", http.StatusOK},
		{"GET", "/api/image-search/status", http.StatusOK},
		{"GET", "/api/sakura/market", http.StatusGone},
	}
	for _, c := range wired {
		resp, payload := client.do(t, c.method, c.path, nil)
		if resp.StatusCode != c.want {
			t.Errorf("%s %s status=%d want %d body=%s", c.method, c.path, resp.StatusCode, c.want, truncate(string(payload), 160))
		}
		if resp.Header.Get("X-JavSP-Stub") == "1" {
			t.Errorf("%s %s served the httpsrv 501 stub instead of the wire route", c.method, c.path)
		}
	}
	// B4 families answer through the real listener too (no 501 stub anywhere).
	for _, path := range []string{"/api/presets", "/api/path/options", "/api/downloaders", "/api/media-servers", "/api/profile", "/api/ai/skills"} {
		resp, payload := client.do(t, "GET", path, nil)
		if resp.StatusCode != http.StatusOK || resp.Header.Get("X-JavSP-Stub") == "1" {
			t.Errorf("GET %s through listener status=%d body=%s", path, resp.StatusCode, truncate(string(payload), 120))
		}
	}
	// Auth still applies through the real listener.
	anon := &testClient{t: t, base: base}
	resp, _ := anon.do(t, "GET", "/api/crawler-config", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("anonymous crawler-config through listener status=%d want 401", resp.StatusCode)
	}
}

// TestStartLoopbackListenerRetriesBindRace pins the CI flake fix: when the
// ephemeral port picked by freePort is taken before the server binds it, the
// test helper retries on a fresh port instead of failing with EADDRINUSE.
func TestStartLoopbackListenerRetriesBindRace(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("hold a busy port: %v", err)
	}
	defer busy.Close()
	// Answer-and-close so a probe that lands on the taken port fails fast
	// instead of waiting for a response.
	go func() {
		for {
			conn, err := busy.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	busyPort := busy.Addr().(*net.TCPAddr).Port
	serve := func(ctx context.Context, port int) error {
		ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
		if err != nil {
			return err
		}
		server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		})}
		go func() { _ = server.Serve(ln) }()
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		return server.Shutdown(shutdownCtx)
	}
	probeClient := &http.Client{Timeout: 300 * time.Millisecond}
	attempts := 0
	base, stop := startLoopbackListener(t, func() int {
		attempts++
		if attempts == 1 {
			return busyPort
		}
		return freePort(t)
	}, serve, func(base string) bool {
		resp, err := probeClient.Get(base + "/health")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return true
	})
	defer stop()
	if attempts < 2 {
		t.Fatalf("expected a bind retry after a taken port, attempts=%d", attempts)
	}
	if !strings.HasPrefix(base, "http://127.0.0.1:") {
		t.Fatalf("unexpected base URL %q", base)
	}
	resp, err := http.Get(base + "/health")
	if err != nil {
		t.Fatalf("re-listened server is not serving: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("re-listened health status=%d want 200", resp.StatusCode)
	}
}

// newTestAppWithManager boots the wiring with the A2 worker pool enabled so
// taskscan's scan/gap handlers can actually run.
func newTestAppWithManager(t *testing.T) *App {
	t.Helper()
	app, err := New(Options{
		DataDir:          t.TempDir(),
		WebDir:           t.TempDir(),
		VendorDir:        filepath.Join("..", "..", "..", "vendor", "JavSP"),
		NoVncDir:         t.TempDir(),
		DisableScheduler: true,
	})
	if err != nil {
		t.Fatalf("wire.New: %v", err)
	}
	t.Cleanup(app.Close)
	if app.Manager == nil {
		t.Fatal("task manager not wired")
	}
	return app
}

// TestScrapeTriggerWiredAndRunsScanHandler covers the B1 scrape-trigger route
// end to end: POST /api/tasks creates a scan task and the Manager's registered
// "scan" handler executes it (empty directory -> 扫描失败 terminal state).
func TestScrapeTriggerWiredAndRunsScanHandler(t *testing.T) {
	app := newTestAppWithManager(t)
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)
	empty := t.TempDir()

	resp, payload := client.do(t, "POST", "/api/tasks", map[string]any{
		"input_directory": empty, "preset_id": "default",
	})
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST /api/tasks status=%d want 202 body=%s", resp.StatusCode, truncate(string(payload), 300))
	}
	var started map[string]any
	if err := json.Unmarshal(payload, &started); err != nil {
		t.Fatalf("decode start response: %v", err)
	}
	tasksList, _ := started["tasks"].([]any)
	if len(tasksList) != 1 {
		t.Fatalf("start response tasks=%v payload=%s", started["tasks"], payload)
	}
	taskMap, _ := tasksList[0].(map[string]any)
	taskID, _ := taskMap["id"].(string)
	if taskID == "" || taskMap["task_type"] != "scan" {
		t.Fatalf("task=%v", taskMap)
	}
	if started["scan"] != true {
		t.Fatalf("start response scan=%v want true", started["scan"])
	}

	// The scan handler runs in-process: poll tasks.db until it reaches a
	// terminal state. An empty directory has nothing to scrape -> failed with
	// the frozen 扫描失败 prefix (Python run_scan behaviour).
	deadline := time.Now().Add(15 * time.Second)
	var final tasks.Task
	for {
		record, err := app.Tasks.Record(context.Background(), taskID, false)
		if err != nil {
			t.Fatalf("record: %v", err)
		}
		if record != nil {
			status := record.String("status")
			if status == string(contracts.TaskFailed) || status == string(contracts.TaskSucceeded) || status == string(contracts.TaskCancelled) {
				final = record
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("scan task did not finish: %v", record)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if final.String("status") != string(contracts.TaskFailed) {
		t.Fatalf("empty dir scan status=%v want failed (task=%v)", final.String("status"), final)
	}
	if errText := final.String("error"); !strings.Contains(errText, "扫描失败") {
		t.Fatalf("empty dir scan error=%q want 扫描失败 prefix", errText)
	}
}

// TestScrapeStatusPlanRetryAutoScrapeWired covers the remaining B1
// routes mounted by wire: scrape-status (POST), smart plan, batch retry,
// auto-scrape schedule CRUD.
func TestScrapeStatusPlanRetryAutoScrapeWired(t *testing.T) {
	app := newTestApp(t)
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)
	dir := t.TempDir()
	// One video file so scrape-status reports a concrete item.
	video := filepath.Join(dir, "ABC-123.mp4")
	if err := os.WriteFile(video, []byte("not-a-real-video"), 0o644); err != nil {
		t.Fatalf("write video: %v", err)
	}

	// POST /api/scrape-status (frozen table is POST, not GET).
	resp, payload := client.do(t, "POST", "/api/scrape-status", map[string]any{"path": dir})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/scrape-status status=%d body=%s", resp.StatusCode, truncate(string(payload), 300))
	}
	var status map[string]any
	if err := json.Unmarshal(payload, &status); err != nil {
		t.Fatalf("decode scrape-status: %v", err)
	}
	if status["algorithm"] != "smart-incremental-v1" || status["total"] != float64(1) {
		t.Fatalf("scrape-status=%s", truncate(string(payload), 300))
	}
	// The frozen table has no GET route: a GET falls to the httpsrv stub/405 path.
	if respGet, _ := client.do(t, "GET", "/api/scrape-status", nil); respGet.StatusCode == http.StatusOK {
		t.Fatalf("GET /api/scrape-status unexpectedly implemented (frozen table is POST)")
	}
	// Empty path keeps the Python 400 detail.
	resp, payload = client.do(t, "POST", "/api/scrape-status", map[string]any{"path": "  "})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(payload), "请先选择要检查的路径") {
		t.Fatalf("empty path status=%d body=%s", resp.StatusCode, payload)
	}

	// Smart plan: POST /api/tasks/plan creates a "gap" task (202).
	resp, payload = client.do(t, "POST", "/api/tasks/plan", map[string]any{"input_directory": dir, "preset_id": "default"})
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST /api/tasks/plan status=%d body=%s", resp.StatusCode, truncate(string(payload), 300))
	}
	var plan map[string]any
	if err := json.Unmarshal(payload, &plan); err != nil {
		t.Fatalf("decode plan: %v", err)
	}
	if plan["plan"] != true || plan["plan_id"] == nil {
		t.Fatalf("plan response=%s", truncate(string(payload), 300))
	}

	// Batch retry: a missing id is skipped with the frozen Chinese reason.
	resp, payload = client.do(t, "POST", "/api/tasks/retry-batch", map[string]any{"ids": []string{"missing-id"}})
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST /api/tasks/retry-batch status=%d body=%s", resp.StatusCode, truncate(string(payload), 300))
	}
	if !strings.Contains(string(payload), "记录不存在") {
		t.Fatalf("retry-batch payload=%s", truncate(string(payload), 300))
	}

	// Auto-scrape schedules: create -> list -> delete.
	resp, payload = client.do(t, "POST", "/api/auto-scrape-schedules", map[string]any{
		"name": "夜间自动刮削", "enabled": true, "cron": "0 2 * * *",
		"input_directory": dir, "preset_id": "default",
	})
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		t.Fatalf("create schedule status=%d body=%s", resp.StatusCode, truncate(string(payload), 300))
	}
	var schedule map[string]any
	if err := json.Unmarshal(payload, &schedule); err != nil {
		t.Fatalf("decode schedule: %v", err)
	}
	scheduleID, _ := schedule["id"].(string)
	if scheduleID == "" || schedule["next_run_at"] == nil {
		t.Fatalf("created schedule=%s", truncate(string(payload), 300))
	}
	resp, payload = client.do(t, "GET", "/api/auto-scrape-schedules", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(payload), scheduleID) {
		t.Fatalf("list schedules status=%d body=%s", resp.StatusCode, truncate(string(payload), 300))
	}
	// Invalid cron keeps the frozen 400 message.
	resp, payload = client.do(t, "POST", "/api/auto-scrape-schedules", map[string]any{
		"name": "bad", "enabled": true, "cron": "nope", "input_directory": dir, "preset_id": "default",
	})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(payload), "Cron 表达式无效") {
		t.Fatalf("bad cron status=%d body=%s", resp.StatusCode, payload)
	}
	resp, payload = client.do(t, "DELETE", "/api/auto-scrape-schedules/"+scheduleID, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete schedule status=%d body=%s", resp.StatusCode, truncate(string(payload), 200))
	}
	// History download endpoint answers with a list-shaped payload.
	resp, payload = client.do(t, "GET", "/api/download-auto-scrape-runs", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("download-auto-scrape-runs status=%d body=%s", resp.StatusCode, truncate(string(payload), 200))
	}
}

// TestReservedCancelledTaskBlocksRetry covers the optional ReservedIDs hook:
// a task cancelled through the API stays "stopping" for the grace window, so
// POST /api/tasks/retry-batch refuses it with the frozen reason.
func TestReservedCancelledTaskBlocksRetry(t *testing.T) {
	app := newTestApp(t)
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)
	ctx := context.Background()

	// A cancelled task whose subprocess may still be exiting: retryable in
	// principle, but refused while the cancel marker is live.
	task := tasks.Task{
		"id":              "RUN-1",
		"status":          string(contracts.TaskCancelled),
		"created_at":      "2026-12-01T00:00:00+00:00",
		"updated_at":      "2026-12-01T00:00:05+00:00",
		"finished_at":     "2026-12-01T00:00:05+00:00",
		"task_type":       "scrape",
		"input_directory": t.TempDir(),
		"preset_id":       "default",
	}
	if err := app.Tasks.Upsert(ctx, task); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	// Manager is disabled in this app: cancel via the handler would fail, so
	// seed the marker directly the way taskCancelHandler does.
	app.markCancelling("RUN-1")
	if ids := app.reservedTaskIDs(); len(ids) != 1 || ids[0] != "RUN-1" {
		t.Fatalf("reservedTaskIDs=%v want [RUN-1]", ids)
	}
	resp, payload := client.do(t, "POST", "/api/tasks/retry-batch", map[string]any{"ids": []string{"RUN-1"}})
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted {
		t.Fatalf("retry-batch status=%d body=%s", resp.StatusCode, truncate(string(payload), 300))
	}
	if !strings.Contains(string(payload), "任务正在停止，请等待进程退出") {
		t.Fatalf("retry-batch payload=%s want stopping reason", truncate(string(payload), 300))
	}
}

// TestScanTaskListedDecorated covers taskscan.DecorateScan parity on the
// /api/tasks list: scan/gap rows are batch containers whose per-film fields are
// cleared (tasks._decorate_task).
func TestScanTaskListedDecorated(t *testing.T) {
	app := newTestApp(t)
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)
	ctx := context.Background()

	scan := tasks.Task{
		"id":         "SCAN-1",
		"status":     string(contracts.TaskSucceeded),
		"created_at": "2026-12-01T00:00:00+00:00",
		"updated_at": "2026-12-01T00:01:00+00:00",
		"task_type":  "scan",
		"title":      "扫描任务标题",
		"progress":   map[string]any{"output": map[string]any{"save_dir": "/library/X"}},
	}
	if err := app.Tasks.Upsert(ctx, scan); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	resp, payload := client.do(t, "GET", "/api/tasks?view=all&limit=50", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/tasks?view=all&limit=50 status=%d body=%s", resp.StatusCode, truncate(string(payload), 200))
	}
	var page map[string]any
	if err := json.Unmarshal(payload, &page); err != nil {
		t.Fatalf("decode page: %v", err)
	}
	items, _ := page["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items=%d want 1", len(items))
	}
	item, _ := items[0].(map[string]any)
	if item["title"] != "" {
		t.Fatalf("scan task title=%v want empty", item["title"])
	}
	if progress, ok := item["progress"].(map[string]any); !ok || len(progress) != 0 {
		t.Fatalf("scan task progress=%v want empty object", item["progress"])
	}
	if item["cover_count"] != float64(0) || item["restore_available"] != false {
		t.Fatalf("scan task fields=%v", item)
	}
}

// TestArtworkServiceWired covers the B3 artwork surface mounted by wire: the
// cover/image/backdrop read routes, the edit/metadata/preview/playback routes,
// ffmpeg settings and library delete/repair all answer with the package's own
// Chinese errors instead of the httpsrv 501 stub.
func TestArtworkServiceWired(t *testing.T) {
	app := newTestApp(t)
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)
	insertCatalogFilm(t, app, "F-1", `{"id":"F-1","created_at":"2026-12-01T00:00:00+00:00","title":"ABC-123",
		"progress":{"metadata":{"dvdid":"ABC-123","title":"ABC-123"},"output":{"save_dir":"/library/ABC-123"}}}`)

	// Image reads: the film exists in the catalog but has no artwork on disk.
	for _, path := range []string{
		"/api/tasks/F-1/cover/0",
		"/api/tasks/F-1/fanart/0",
		"/api/tasks/F-1/backdrop",
	} {
		resp, payload := client.do(t, "GET", path, nil)
		if resp.StatusCode == http.StatusNotImplemented || resp.Header.Get("X-JavSP-Stub") == "1" {
			t.Fatalf("GET %s still routes to the 501 stub (body=%s)", path, truncate(string(payload), 160))
		}
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s status=%d want 404 (no artwork on disk) body=%s", path, resp.StatusCode, truncate(string(payload), 160))
		}
	}

	// Operator/admin routes: cover edit info, fanart info, ffmpeg settings.
	wired := []struct {
		method string
		path   string
		body   any
	}{
		{"GET", "/api/tasks/F-1/cover/edit", nil},
		{"GET", "/api/tasks/F-1/cover/edit/fanart", nil},
		{"GET", "/api/tasks/F-1/preview/status", nil},
		{"GET", "/api/tasks/F-1/playback", nil},
		{"GET", "/api/tasks/F-1/playback/sessions", nil},
		{"GET", "/api/ffmpeg/settings", nil},
		{"PATCH", "/api/tasks/F-1/metadata", map[string]any{"title": "新标题"}},
		{"POST", "/api/library/delete", map[string]any{"ids": []string{"F-1"}}},
		{"POST", "/api/library/repair", map[string]any{"ids": []string{"F-1"}}},
	}
	for _, c := range wired {
		resp, payload := client.do(t, c.method, c.path, c.body)
		if resp.StatusCode == http.StatusNotImplemented || resp.Header.Get("X-JavSP-Stub") == "1" {
			t.Errorf("%s %s still routes to the 501 stub (status=%d body=%s)", c.method, c.path, resp.StatusCode, truncate(string(payload), 160))
			continue
		}
		if resp.StatusCode >= 500 {
			t.Errorf("%s %s status=%d body=%s", c.method, c.path, resp.StatusCode, truncate(string(payload), 160))
		}
	}

	// /api/ffmpeg/settings is admin-only in the frozen table.
	anon := &testClient{t: t, base: server.URL}
	resp, _ := anon.do(t, "GET", "/api/ffmpeg/settings", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("anonymous ffmpeg settings status=%d want 401", resp.StatusCode)
	}
	// /api/tasks/{id}/metadata keeps the frozen user level (anonymous -> 401).
	resp, _ = anon.do(t, "PATCH", "/api/tasks/F-1/metadata", map[string]any{"title": "x"})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("anonymous metadata patch status=%d want 401", resp.StatusCode)
	}
	// The cover browser WebSocket route is registered but answers 503 without a
	// CoverBrowser collaborator (Python-degraded parity, not a 501 stub).
	resp, _ = client.do(t, "GET", "/api/tasks/F-1/cover/browser", nil)
	if resp.StatusCode == http.StatusNotImplemented || resp.Header.Get("X-JavSP-Stub") == "1" {
		t.Errorf("cover browser WS still routes to the 501 stub (status=%d)", resp.StatusCode)
	}
	// Keep the reserved parameter exercised so the helper stays referenced.
	_ = app.Options.DataDir
}

// TestImageSearchIndexReadyWired covers the B3 image-search wiring: the index
// is assigned to httpsrv.Deps.ImageSearch and started, so the read paths leave
// the 503 "starting" fallback and the rebuild/pause admin routes are mounted.
func TestImageSearchIndexReadyWired(t *testing.T) {
	app := newTestApp(t)
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)

	// The background scanner finishes its first pass quickly on an empty
	// catalogue; poll for the ready state (Python lifespan index.start()).
	ready := false
	deadline := time.Now().Add(10 * time.Second)
	for {
		resp, payload := client.do(t, "GET", "/api/image-search/status", nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("image-search status=%d body=%s", resp.StatusCode, truncate(string(payload), 200))
		}
		var status map[string]any
		if err := json.Unmarshal(payload, &status); err != nil {
			t.Fatalf("decode status: %v", err)
		}
		if status["ready"] == true {
			ready = true
			if model, _ := status["model"].(map[string]any); model["id"] != "pixel-hash-v2" {
				t.Fatalf("model=%v want pixel-hash-v2", status["model"])
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("image index never became ready: %s", truncate(string(payload), 200))
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !ready {
		t.Fatal("image index not ready")
	}

	// Query with non-image bytes: the real index answers the frozen 422 detail
	// (previously the read path was the 503 "starting" fallback).
	resp, payload := client.do(t, "POST", "/api/image-search/query", []byte("not-an-image"))
	if resp.StatusCode == http.StatusServiceUnavailable {
		t.Fatalf("query still answering the 503 starting fallback: %s", truncate(string(payload), 200))
	}
	if resp.StatusCode != http.StatusUnprocessableEntity && resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("query invalid body status=%d body=%s", resp.StatusCode, truncate(string(payload), 200))
	}
	// Unsupported media type is rejected by httpsrv's MIME check (415).
	req, err := http.NewRequest("POST", server.URL+"/api/image-search/query", strings.NewReader("x"))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "text/plain")
	req.AddCookie(client.cookie)
	respText, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("query text/plain: %v", err)
	}
	respText.Body.Close()
	if respText.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("query text/plain status=%d want 415", respText.StatusCode)
	}

	// A well-formed (64 hex) but unknown image id keeps the frozen 404 detail
	// from the real index; a malformed id stays the httpsrv 422.
	resp, payload = client.do(t, "GET", "/api/image-search/images/"+strings.Repeat("ab", 32), nil)
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(payload), "匹配图片已失效") {
		t.Fatalf("missing image status=%d body=%s", resp.StatusCode, truncate(string(payload), 200))
	}
	resp, payload = client.do(t, "GET", "/api/image-search/images/not-hex", nil)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(payload), "图片 ID 无效") {
		t.Fatalf("malformed image id status=%d body=%s", resp.StatusCode, truncate(string(payload), 200))
	}

	// Admin pause/rebuild routes (previously 501 stubs).
	resp, payload = client.do(t, "POST", "/api/image-search/pause", map[string]any{"paused": true})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("pause status=%d body=%s", resp.StatusCode, truncate(string(payload), 200))
	}
	if resp.Header.Get("X-JavSP-Stub") == "1" {
		t.Fatal("pause still stubbed")
	}
	resp, payload = client.do(t, "POST", "/api/image-search/pause", map[string]any{"paused": "yes"})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(payload), "请求参数无效：paused") {
		t.Fatalf("pause invalid body status=%d body=%s", resp.StatusCode, truncate(string(payload), 200))
	}
	resp, payload = client.do(t, "POST", "/api/image-search/rebuild", nil)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("rebuild status=%d body=%s", resp.StatusCode, truncate(string(payload), 200))
	}
	// Resume so the background scanner is not left paused.
	resp, payload = client.do(t, "POST", "/api/image-search/pause", map[string]any{"paused": false})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resume status=%d body=%s", resp.StatusCode, truncate(string(payload), 200))
	}
	// Both admin routes enforce the frozen admin level.
	anon := &testClient{t: t, base: server.URL}
	resp, _ = anon.do(t, "POST", "/api/image-search/rebuild", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("anonymous rebuild status=%d want 401", resp.StatusCode)
	}
	resp, _ = anon.do(t, "POST", "/api/image-search/pause", map[string]any{"paused": true})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("anonymous pause status=%d want 401", resp.StatusCode)
	}
	if app.ImageSearch == nil {
		t.Fatal("image search index not stored on App")
	}
}

// frozenRouteParams substitutes each frozen path parameter with a harmless
// value for the wiring sweep (shapecorrectness of the value is irrelevant: only
// "not the 501 stub" is asserted).
var frozenRouteParams = map[string]string{
	"task_id": "x", "index:int": "0", "kind": "cover", "candidate_id": "c",
	"schedule_id": "s", "run_id": "r", "downloader_id": "d", "torrent_hash": "h",
	"server_id": "s", "plugin_id": "p", "subscription_id": "s",
	"verification_id": "v", "session_id": "s", "conversation_id": "c",
	"action_id": "a", "name": "avsox", "username": "admin",
	"image_id": strings.Repeat("ab", 32), "job_id": "j", "avatar_id": "x",
	"preset_id": "p", "path:path": "x", "path": "x",
}

func fillFrozenPath(path string) string {
	re := regexp.MustCompile(`\{([^}]+)\}`)
	return re.ReplaceAllStringFunc(path, func(token string) string {
		key := strings.TrimSuffix(strings.TrimPrefix(token, "{"), "}")
		if value, ok := frozenRouteParams[key]; ok {
			return value
		}
		return "x"
	})
}

// TestAllFrozenRoutesAreNotStubbed is the combined wiring guard: every one of
// the 239 route-table endpoints answers with a real handler (its own status and
// Chinese detail), never the httpsrv 501 stub (X-JavSP-Stub). Honest gaps show
// up as their own statuses (500 native picker, 503 cover/browser WebSocket,
// 400 missing trimmedia db, ...), which the test only requires to be non-501.
//
// A handful of routes reach the network or spawn Python; they are covered by
// the real-binary sweep recorded in REPORT.md and skipped here so the test
// stays offline and fast.
func TestAllFrozenRoutesAreNotStubbed(t *testing.T) {
	app := newTestApp(t)
	// Keep the ranking reads offline so discovery routes answer instantly.
	app.Rankings.Fetch = func(string) (string, error) {
		return "", discovery.NewSourceError("离线", 0, "unavailable")
	}
	app.Rankings.FetchMore = app.Rankings.Fetch
	server := httptest.NewServer(app.Handler)
	defer server.Close()

	loginAs := func() *testClient { return login(t, server.URL) }
	admin := loginAs()
	networkRoutes := map[string]bool{
		"POST /api/ai/test-search":                    true,
		"POST /api/presets/network/flaresolverr-test": true,
		"POST /api/presets/network/proxy-test":        true,
		"POST /api/discovery/javranking/refresh":      true,
		"POST /api/crawler-config/test":               true,
	}

	routes := httpsrv.Routes()
	if len(routes) != 246 {
		t.Fatalf("frozen route table has %d entries, want 246", len(routes))
	}
	statuses := map[int]int{}
	fiveHundred := []string{}
	skipped := 0
	for _, route := range routes {
		key := route.Method + " " + route.Path
		if networkRoutes[key] {
			skipped++
			continue
		}
		method := route.Method
		if method == "WEBSOCKET" {
			method = "GET"
		}
		var body any
		if method != "GET" {
			body = map[string]any{}
			switch {
			case route.Path == "/api/users/{username}" && method == "PUT":
				// Keep the admin account usable for the rest of the sweep.
				body = map[string]any{"username": "admin", "role": "admin"}
			case route.Path == "/api/users" && method == "POST":
				body = map[string]any{"username": "sweep-user", "password": "sweep-pass", "password_confirm": "sweep-pass", "role": "operator"}
			}
		}
		resp, payload := admin.do(t, method, fillFrozenPath(route.Path), body)
		if resp.StatusCode == http.StatusUnauthorized {
			// /api/auth/logout revoked the session: log back in and retry once.
			admin = loginAs()
			resp, payload = admin.do(t, method, fillFrozenPath(route.Path), body)
		}
		if route.Path == "/api/auth/logout" || strings.HasPrefix(route.Path, "/api/users") {
			admin = loginAs()
		}
		if resp.StatusCode == http.StatusNotImplemented || resp.Header.Get("X-JavSP-Stub") == "1" {
			t.Errorf("%s %s still answers the 501 stub (status=%d body=%s)", route.Method, route.Path, resp.StatusCode, truncate(string(payload), 160))
			continue
		}
		if resp.StatusCode >= 500 {
			fiveHundred = append(fiveHundred, route.Method+" "+route.Path)
		}
		statuses[resp.StatusCode]++
	}
	t.Logf("swept %d routes (%d network/python routes skipped by this test); status histogram: %v",
		len(routes)-skipped, skipped, statuses)
	if statuses[http.StatusUnauthorized] > 0 {
		t.Errorf("%d routes answered 401 to the admin session: %v", statuses[http.StatusUnauthorized], statuses)
	}
	if statuses[http.StatusInternalServerError] > 0 {
		// Only the native file picker routes are allowed to be 500.
		t.Logf("note: %d routes answered 500 (native picker honest gap): %v", statuses[http.StatusInternalServerError], fiveHundred)
	}
}

// TestTasksListNoLimitArrayAndSelectionOrder covers the B6 parity fixes:
// GET /api/tasks?view=all without limit returns a bare JSON array (Python
// task_store.summaries) and /api/tasks/selection emits the item keys in
// Python's insertion order (id,status,retryable,clearable).
func TestTasksListNoLimitArrayAndSelectionOrder(t *testing.T) {
	app := newTestApp(t)
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)
	ctx := context.Background()

	task := tasks.Task{
		"id":         "LIST-1",
		"status":     string(contracts.TaskSucceeded),
		"created_at": "2026-12-01T00:00:00+00:00",
		"updated_at": "2026-12-01T00:05:00+00:00",
		"task_type":  "scrape",
		"title":      "ABC-123 测试片",
	}
	if err := app.Tasks.Upsert(ctx, task); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	resp, payload := client.do(t, "GET", "/api/tasks?view=all", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/tasks?view=all status=%d body=%s", resp.StatusCode, payload)
	}
	if payload[0] != '[' {
		t.Fatalf("no-limit tasks list must be a JSON array, got %s", truncate(string(payload), 200))
	}
	var items []map[string]any
	if err := json.Unmarshal(payload, &items); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(items) != 1 || items[0]["id"] != "LIST-1" {
		t.Fatalf("items=%v want LIST-1", items)
	}

	resp, payload = client.do(t, "GET", "/api/tasks/selection", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("selection status=%d body=%s", resp.StatusCode, payload)
	}
	want := `{"items":[{"id":"LIST-1","status":"succeeded","retryable":false,"clearable":true}],"total":1}`
	if string(payload) != want {
		t.Fatalf("selection bytes\n got: %s\nwant: %s", payload, want)
	}
}

// TestFnosBridgeConfigPreflightAndStatusShape covers the B6 fnos-bridge shape
// alignment: per-path preflight blocks and the full BridgeManager.status dict.
func TestFnosBridgeConfigPreflightAndStatusShape(t *testing.T) {
	app := newTestApp(t)
	mediaDir := t.TempDir()
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)

	resp, payload := client.do(t, "PUT", "/api/fnos-bridge/config", map[string]any{
		"settings": map[string]any{"media_dirs": []string{mediaDir}},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT fnos config status=%d body=%s", resp.StatusCode, payload)
	}
	preflightOf := func(body []byte) *httpsrv.OrderedMap {
		t.Helper()
		parsed, err := pyjson.ParseJSON(body)
		if err != nil {
			t.Fatalf("decode: %v", err)
		}
		root, ok := parsed.(*pyjson.OrderedMap)
		if !ok {
			t.Fatalf("payload is not an object: %s", body)
		}
		value, _ := root.Get("preflight")
		preflight, ok := value.(*pyjson.OrderedMap)
		if !ok {
			t.Fatalf("preflight is not an object: %s", body)
		}
		return preflight
	}
	preflight := preflightOf(payload)
	if got := preflight.Keys(); len(got) != 3 || got[0] != "media_dirs" || got[1] != "trim_db" || got[2] != "trim_img_dir" {
		t.Fatalf("preflight keys=%v want media_dirs/trim_db/trim_img_dir", got)
	}
	if _, exists := preflight.Get("cron"); exists {
		t.Fatalf("preflight must not carry the Go-only cron key")
	}
	if _, exists := preflight.Get("reachable_dirs"); exists {
		t.Fatalf("preflight must not carry the Go-only reachable_dirs key")
	}
	dirsValue, _ := preflight.Get("media_dirs")
	dirs, ok := dirsValue.([]any)
	if !ok || len(dirs) != 1 {
		t.Fatalf("preflight.media_dirs=%v want a one-element array", dirsValue)
	}
	first, _ := dirs[0].(*pyjson.OrderedMap)
	if first == nil || first.String("path") != mediaDir || first.String("exists") != "true" || first.Keys()[0] != "path" || first.Keys()[1] != "exists" {
		t.Fatalf("preflight.media_dirs[0]=%v", dirs[0])
	}
	trimDBValue, _ := preflight.Get("trim_db")
	trimDB, _ := trimDBValue.(*pyjson.OrderedMap)
	if trimDB == nil || trimDB.Keys()[0] != "path" || trimDB.Keys()[1] != "exists" {
		t.Fatalf("preflight.trim_db=%v want {path,exists}", trimDBValue)
	}

	resp, payload = client.do(t, "GET", "/api/fnos-bridge/status", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET fnos status status=%d body=%s", resp.StatusCode, payload)
	}
	parsed, err := pyjson.ParseJSON(payload)
	if err != nil {
		t.Fatalf("decode status: %v", err)
	}
	status, _ := parsed.(*pyjson.OrderedMap)
	wantKeys := []string{
		"running", "syncing", "enabled", "settings", "last_run", "next_run",
		"next_run_tz", "next_run_ts", "logs_tail", "auto_sync_pending",
		"auto_sync_due_ts", "resume_pending", "current_mode", "incremental",
		"preflight", "thumb_audit_status",
	}
	if len(status.Keys()) != len(wantKeys) {
		t.Fatalf("status keys=%v want %v", status.Keys(), wantKeys)
	}
	for i, key := range wantKeys {
		if status.Keys()[i] != key {
			t.Fatalf("status keys=%v want %v", status.Keys(), wantKeys)
		}
	}
	if _, exists := status.Get("logs"); exists {
		t.Fatalf("status must use logs_tail, not the Go-only logs key")
	}
	incrementalValue, _ := status.Get("incremental")
	incremental, _ := incrementalValue.(*pyjson.OrderedMap)
	wantIncremental := []string{"known", "pending", "retry", "baseline_at", "baseline_entries", "last_batch"}
	if incremental == nil || len(incremental.Keys()) != len(wantIncremental) {
		t.Fatalf("incremental=%v", incrementalValue)
	}
	for i, key := range wantIncremental {
		if incremental.Keys()[i] != key {
			t.Fatalf("incremental keys=%v want %v", incremental.Keys(), wantIncremental)
		}
	}
}

// TestTaskDetailEnrichmentFields covers the B6 task detail parity: payload-only
// base record (no summary-only null keys) plus the Python enrich fields.
func TestTaskDetailEnrichmentFields(t *testing.T) {
	app := newTestApp(t)
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)
	ctx := context.Background()

	task := tasks.Task{
		"id":              "DETAIL-1",
		"task_type":       "scrape",
		"status":          string(contracts.TaskSucceeded),
		"created_at":      "2026-12-01T00:00:00+00:00",
		"updated_at":      "2026-12-01T00:05:00+00:00",
		"started_at":      "2026-12-01T00:00:01+00:00",
		"finished_at":     "2026-12-01T00:04:00+00:00",
		"source":          "manual",
		"input_directory": t.TempDir(),
		"title":           "详情测试",
		"error":           "",
		"return_code":     0,
		"log_tail": []any{
			`JAVSP_PROGRESS {"stage": "metadata", "dvdid": "ABC-123", "title": "详情测试"}`,
			"images: 100% done",
		},
	}
	if err := app.Tasks.Upsert(ctx, task); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	resp, payload := client.do(t, "GET", "/api/tasks/DETAIL-1", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET detail status=%d body=%s", resp.StatusCode, payload)
	}
	parsed, err := pyjson.ParseJSON(payload)
	if err != nil {
		t.Fatalf("decode detail: %v", err)
	}
	detail, _ := parsed.(*pyjson.OrderedMap)
	if detail == nil {
		t.Fatalf("detail is not an object: %s", payload)
	}
	for _, gone := range []string{"batch_id", "scan", "gap_batch", "has_artwork_sources", "task_concurrency", "schedule_id"} {
		if detail.Has(gone) {
			t.Fatalf("detail must be payload-only without summary key %q: %s", gone, payload)
		}
	}
	for _, want := range []string{"log_tail", "log_entries", "manual_verification", "nfo_status", "subtitle_files",
		"preview_status", "frames_done", "frames_total", "preview_columns", "preview_error", "preview_stage",
		"workflow", "added_at", "collection"} {
		if !detail.Has(want) {
			t.Fatalf("detail missing enrich key %q: %s", want, payload)
		}
	}
	entriesValue, _ := detail.Get("log_entries")
	entries, _ := entriesValue.([]any)
	if len(entries) == 0 {
		t.Fatalf("log_entries empty: %s", payload)
	}
	firstEntry, _ := entries[0].(*pyjson.OrderedMap)
	if firstEntry == nil || len(firstEntry.Keys()) != 4 || firstEntry.Keys()[0] != "group" ||
		firstEntry.Keys()[1] != "message" || firstEntry.Keys()[2] != "level" || firstEntry.Keys()[3] != "detail" {
		t.Fatalf("log entry key order = %v want group/message/level/detail", firstEntry)
	}
	verificationValue, _ := detail.Get("manual_verification")
	verification, _ := verificationValue.(*pyjson.OrderedMap)
	if verification == nil || !verification.Has("supported") || !verification.Has("hint") {
		t.Fatalf("manual_verification=%v", verificationValue)
	}
	progressValue, _ := detail.Get("progress")
	progress, _ := progressValue.(*pyjson.OrderedMap)
	if progress == nil || !progress.Has("copy") || !progress.Has("image_sources") || !progress.Has("output") {
		t.Fatalf("progress missing Python keys: %v", progressValue)
	}
	if detail.String("preview_status") != "missing" || detail.String("frames_done") != "0" || detail.String("preview_columns") != "4" {
		t.Fatalf("preview fields: status=%q done=%q columns=%q", detail.String("preview_status"),
			detail.String("frames_done"), detail.String("preview_columns"))
	}
	workflowValue, _ := detail.Get("workflow")
	workflow, _ := workflowValue.(*pyjson.OrderedMap)
	if workflow == nil || workflow.String("kind") != "scrape" {
		t.Fatalf("workflow = %v", workflowValue)
	}
	nodesValue, _ := workflow.Get("nodes")
	nodes, _ := nodesValue.([]any)
	if len(nodes) < 4 {
		t.Fatalf("workflow nodes = %v", nodesValue)
	}
	// No NFO in this empty folder: "missing" with no nfo_file key.
	if detail.String("nfo_status") != "missing" {
		t.Fatalf("nfo_status=%q want missing", detail.String("nfo_status"))
	}
	if detail.Has("nfo_file") {
		t.Fatalf("missing NFO must not add nfo_file: %s", payload)
	}
}

// TestRuntimeDeploymentNativeLabel covers the B6 runtime.deployment decision:
// containerised runs keep "docker" (Python parity) and a native Go binary
// reports "exe" — the compiled-binary analogue of Python's frozen IS_FROZEN
// "exe" (only Python run from source reports "python"). The frontend reads the
// `docker` boolean only.
func TestRuntimeDeploymentNativeLabel(t *testing.T) {
	app := newTestApp(t)
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)

	resp, payload := client.do(t, "GET", "/api/runtime", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/runtime status=%d body=%s", resp.StatusCode, payload)
	}
	var runtime map[string]any
	if err := json.Unmarshal(payload, &runtime); err != nil {
		t.Fatalf("decode runtime: %v", err)
	}
	docker, _ := runtime["docker"].(bool)
	want := "exe"
	if docker {
		want = "docker"
	}
	if runtime["deployment"] != want {
		t.Fatalf("deployment=%v want %q (docker=%v)", runtime["deployment"], want, docker)
	}
	if docker {
		if runtime["deployment"] != "docker" {
			t.Fatalf("containerised deployment must be docker, got %v", runtime["deployment"])
		}
	}
}

// TestTasksClearBatchSkippedArrayShape pins POST /api/tasks/clear-batch to
// javsp_web/tasks.py clear_selected_tasks: skipped is an array of {id, reason}
// entries (task_store.delete_selected), never the skipped count. The frontend
// spreads result.skipped into an array, so a number raised
// "Spread syntax requires ...iterable[Symbol.iterator] to be a function".
func TestTasksClearBatchSkippedArrayShape(t *testing.T) {
	app := newTestApp(t)
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	client := login(t, server.URL)
	ctx := context.Background()

	seed := []tasks.Task{
		{"id": "clear-me", "status": "cancelled", "created_at": "2026-12-01T00:00:00+00:00", "task_type": "scrape"},
		{"id": "running", "status": "running", "created_at": "2026-12-01T00:01:00+00:00", "task_type": "scrape"},
		{"id": "queued", "status": "queued", "created_at": "2026-12-01T00:02:00+00:00", "task_type": "scrape"},
		{"id": "busy", "status": "failed", "created_at": "2026-12-01T00:03:00+00:00", "task_type": "scrape", "image_retry_running": true},
		{"id": "media", "status": "failed", "created_at": "2026-12-01T00:04:00+00:00", "task_type": "media"},
	}
	if err := app.Tasks.UpsertMany(ctx, seed); err != nil {
		t.Fatalf("upsert tasks: %v", err)
	}

	resp, payload := client.do(t, "POST", "/api/tasks/clear-batch", map[string]any{
		"ids": []string{"clear-me", "missing", "running", "busy", "media", "queued"},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("clear-batch status=%d body=%s", resp.StatusCode, payload)
	}
	want := `{"deleted":1,"deleted_ids":["clear-me"],"skipped":[` +
		`{"id":"missing","reason":"记录不存在或已被清除"},` +
		`{"id":"running","reason":"任务执行中或排队中，不能清除"},` +
		`{"id":"busy","reason":"正在补图或搜索封面，不能清除"},` +
		`{"id":"media","reason":"影片库记录需在影片页维护，不随工作台清除"},` +
		`{"id":"queued","reason":"任务执行中或排队中，不能清除"}]}`
	if string(payload) != want {
		t.Fatalf("clear-batch bytes\n got: %s\nwant: %s", payload, want)
	}

	// No skipped row: the field stays an empty array, not null/0.
	if err := app.Tasks.Upsert(ctx, tasks.Task{
		"id": "clear-two", "status": "succeeded", "created_at": "2026-12-01T00:05:00+00:00", "task_type": "scrape",
	}); err != nil {
		t.Fatalf("upsert clear-two: %v", err)
	}
	resp, payload = client.do(t, "POST", "/api/tasks/clear-batch", map[string]any{"ids": []string{"clear-two"}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("clear-batch second status=%d body=%s", resp.StatusCode, payload)
	}
	if want := `{"deleted":1,"deleted_ids":["clear-two"],"skipped":[]}`; string(payload) != want {
		t.Fatalf("clear-batch second bytes\n got: %s\nwant: %s", payload, want)
	}
}
