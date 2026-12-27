package presets

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/httpsrv"
	"javsp-go/internal/tasks"
)

// Ports the preset slices of tests/test_config_access.py plus the network
// diagnostics endpoints.

type fixture struct {
	t        *testing.T
	root     string
	dataDir  string
	vendor   string
	service  *Service
	server   *httptest.Server
	role     string
	username string
	geo      func(*http.Request) (*http.Response, error)
	flare    func(*http.Request) (*http.Response, error)
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, root: t.TempDir(), role: "admin", username: "admin"}
	f.dataDir = filepath.Join(f.root, "data")
	f.vendor = filepath.Join("..", "..", "..", "vendor", "JavSP")
	if _, err := os.Stat(filepath.Join(f.vendor, "config.yml")); err != nil {
		t.Skipf("vendor config not available: %v", err)
	}
	f.build()
	t.Cleanup(func() { f.server.Close() })
	return f
}

func (f *fixture) build() {
	f.t.Helper()
	f.service = New(Deps{
		DataDir:   f.dataDir,
		VendorDir: f.vendor,
		Guard:     f.guard,
		CurrentUser: func(*http.Request) (User, bool) {
			if f.role == "" {
				return User{}, false
			}
			return User{Username: f.username, Role: f.role}, true
		},
		GeoEndpoints: []string{"https://geo.test/"},
		GeoClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if f.geo == nil {
				return jsonResponse(200, `{"ip":"203.0.113.9","country_code":"JP"}`), nil
			}
			return f.geo(r)
		})},
		FlareSolverrClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if f.flare == nil {
				return jsonResponse(200, `{"msg":"FlareSolverr is ready!","version":"v3.3.21"}`), nil
			}
			return f.flare(r)
		})},
	})
	mux := http.NewServeMux()
	f.service.RegisterRoutes(mux)
	f.server = httptest.NewServer(mux)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func jsonResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func (f *fixture) guard(method, path string, next http.Handler) http.Handler {
	levels := map[string]string{}
	for _, route := range f.service.Routes() {
		levels[route.GuardMethod+" "+route.Pattern] = route.Auth
	}
	level, ok := levels[method+" "+path]
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !ok {
			writeDetail(w, http.StatusForbidden, "该接口未在冻结路由表中登记鉴权级别")
			return
		}
		if f.role == "" {
			writeDetail(w, http.StatusUnauthorized, "未登录")
			return
		}
		if level == "admin" && f.role != "admin" {
			writeDetail(w, http.StatusForbidden, "需要管理员权限")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (f *fixture) do(method, path string, body any) (*http.Response, string) {
	f.t.Helper()
	var reader *bytes.Reader
	if body == nil {
		reader = bytes.NewReader(nil)
	} else if raw, ok := body.(string); ok {
		reader = bytes.NewReader([]byte(raw))
	} else {
		encoded, err := json.Marshal(body)
		if err != nil {
			f.t.Fatalf("marshal: %v", err)
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequest(method, f.server.URL+path, reader)
	if err != nil {
		f.t.Fatalf("request: %v", err)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		f.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	buf := new(bytes.Buffer)
	_, _ = buf.ReadFrom(response.Body)
	return response, buf.String()
}

func decodeAny(t *testing.T, text string) any {
	t.Helper()
	value, err := pyjson.ParseJSON([]byte(text))
	if err != nil {
		t.Fatalf("decode %q: %v", text, err)
	}
	return value
}

func pathOf(t *testing.T, value any, keys ...string) any {
	t.Helper()
	current := value
	for _, key := range keys {
		switch object := current.(type) {
		case *pyjson.OrderedMap:
			if object == nil {
				t.Fatalf("not an object at %q: %T", key, current)
			}
			next, has := object.Get(key)
			if !has {
				t.Fatalf("missing %q in %v", key, object.Keys())
			}
			current = next
		case map[string]any:
			next, has := object[key]
			if !has {
				t.Fatalf("missing %q in %v", key, object)
			}
			current = next
		default:
			t.Fatalf("not an object at %q: %T", key, current)
		}
	}
	return current
}

// writePresetFile writes data/presets.json directly (storage.save_preset).
func (f *fixture) writePresetFile(presets ...string) {
	f.t.Helper()
	if err := os.MkdirAll(f.dataDir, 0o755); err != nil {
		f.t.Fatalf("mkdir data: %v", err)
	}
	// Seed first (default preset), then append the extra entries like
	// storage.save_preset would.
	if err := f.service.store.EnsureSeed(); err != nil {
		f.t.Fatalf("seed presets: %v", err)
	}
	existing := f.service.store.readPresets()
	entries := make([]string, 0, len(existing)+len(presets))
	for _, item := range existing {
		encoded, err := tasks.DumpBytes(item)
		if err != nil {
			f.t.Fatalf("encode preset: %v", err)
		}
		entries = append(entries, string(encoded))
	}
	entries = append(entries, presets...)
	content := "[\n" + strings.Join(entries, ",\n") + "\n]\n"
	if err := os.WriteFile(filepath.Join(f.dataDir, PresetsFileName), []byte(content), 0o644); err != nil {
		f.t.Fatalf("write presets: %v", err)
	}
}

func (f *fixture) writeConfig(content string) {
	f.t.Helper()
	if err := os.MkdirAll(f.dataDir, 0o755); err != nil {
		f.t.Fatalf("mkdir data: %v", err)
	}
	if err := os.WriteFile(filepath.Join(f.dataDir, ConfigFileName), []byte(content), 0o644); err != nil {
		f.t.Fatalf("write config: %v", err)
	}
}

// customCrawler writes data/crawlers/<name>.py.
func (f *fixture) customCrawler(name, source string) {
	f.t.Helper()
	dir := filepath.Join(f.dataDir, CrawlersDirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		f.t.Fatalf("mkdir crawlers: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".py"), []byte(source), 0o644); err != nil {
		f.t.Fatalf("write crawler: %v", err)
	}
}

// disableBuiltIns writes data/crawler-settings.json with a disabled list.
func (f *fixture) disableBuiltIns(names ...string) {
	f.t.Helper()
	payload := map[string]any{"disabled_built_ins": names}
	encoded, _ := json.Marshal(payload)
	if err := os.MkdirAll(f.dataDir, 0o755); err != nil {
		f.t.Fatalf("mkdir data: %v", err)
	}
	if err := os.WriteFile(filepath.Join(f.dataDir, "crawler-settings.json"), encoded, 0o644); err != nil {
		f.t.Fatalf("write crawler settings: %v", err)
	}
}

func presetList(t *testing.T, text string) map[string]map[string]any {
	t.Helper()
	parsed, ok := decodeAny(t, text).([]any)
	if !ok {
		t.Fatalf("preset list is not an array: %s", text)
	}
	out := map[string]map[string]any{}
	for _, item := range parsed {
		object, ok := item.(*pyjson.OrderedMap)
		if !ok {
			t.Fatalf("preset entry is not an object: %v", item)
		}
		entry := map[string]any{}
		for _, key := range object.Keys() {
			value, _ := object.Get(key)
			entry[key] = value
		}
		out[pyStr(entry["id"])] = entry
	}
	return out
}

// ---------- tests ----------

func TestOperatorPresetListIsRedactedButUsable(t *testing.T) {
	f := newFixture(t)
	f.writeConfig("network:\n  proxy_server: socks5://global:global-pass-8842@127.0.0.1:1080\n")
	f.writePresetFile(
		`{"id":"form-secret","name":"表单预设","mode":"form","task_concurrency":2,"form":{"network":{"proxy_server":"http://user:proxy-pass-7731@proxy.local:8080"},"translator":{"engine":{"name":"openai","url":"https://api.example.com/v1?api_key=query-key-6612&model=x","api_key":"sk-translate-9911"}},"crawler":{"cookies":{"javdb":"_jdb_session=cookie-value-4410"}}}}`,
		`{"id":"yaml-secret","name":"YAML 预设","mode":"yaml","content":"translator:\n  engine:\n    name: baidu\n    app_id: baidu-app-5521\n    api_key: sk-translate-9911\nnetwork:\n  retry: 5\n"}`,
	)
	secrets := []string{"proxy-pass-7731", "sk-translate-9911", "cookie-value-4410", "baidu-app-5521", "query-key-6612", "global-pass-8842"}
	f.role = "operator"
	response, text := f.do(http.MethodGet, "/api/presets", nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("presets: %d %s", response.StatusCode, text)
	}
	for _, secret := range secrets {
		if strings.Contains(text, secret) {
			t.Errorf("operator payload leaked %s: %s", secret, text)
		}
	}
	presets := presetList(t, text)
	if _, ok := presets["default"]; !ok {
		t.Errorf("default preset missing: %v", presets)
	}
	form := presets["form-secret"]
	if form["redacted"] != true || form["name"] != "表单预设" {
		t.Errorf("form preset = %v", form)
	}
	if got := pyStr(form["task_concurrency"]); got != "2" {
		t.Errorf("task_concurrency = %v", form["task_concurrency"])
	}
	if got := pyStr(pathOf(t, form, "form_values", "network", "proxy_server")); got != "http://********@proxy.local:8080" {
		t.Errorf("form_values proxy_server = %q", got)
	}
	if got := pyStr(pathOf(t, form, "form_values", "translator", "engine", "api_key")); got != "********" {
		t.Errorf("form_values api_key = %q", got)
	}
	url := pyStr(pathOf(t, form, "form_values", "translator", "engine", "url"))
	if !strings.Contains(url, "api_key=********") || !strings.Contains(url, "model=x") {
		t.Errorf("form_values url = %q", url)
	}
	if got := pyStr(pathOf(t, form, "form_values", "crawler", "cookies", "javdb")); got != "********" {
		t.Errorf("form_values cookies = %q", got)
	}
	yamlPreset := presets["yaml-secret"]
	if got := pyStr(pathOf(t, yamlPreset, "form_values", "network", "retry")); got != "5" {
		t.Errorf("yaml retry = %q", got)
	}
	if got := pyStr(pathOf(t, yamlPreset, "form_values", "translator", "engine", "name")); got != "baidu" {
		t.Errorf("yaml engine name = %q", got)
	}
	if got := pyStr(pathOf(t, yamlPreset, "form_values", "network", "proxy_server")); got != "socks5://********@127.0.0.1:1080" {
		t.Errorf("inherited proxy_server = %q", got)
	}
}

func TestAdminPresetListKeepsSecretsAndHasNoRedactedFlag(t *testing.T) {
	f := newFixture(t)
	f.writeConfig("network:\n  proxy_server: socks5://global:global-pass-8842@127.0.0.1:1080\n")
	f.writePresetFile(`{"id":"form-secret","name":"表单预设","mode":"form","task_concurrency":2,"form":{"translator":{"engine":{"name":"openai","api_key":"sk-translate-9911"}}}}`)
	response, text := f.do(http.MethodGet, "/api/presets", nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("admin presets: %d %s", response.StatusCode, text)
	}
	if !strings.Contains(text, "sk-translate-9911") {
		t.Errorf("admin payload is missing the secret: %s", text)
	}
	if strings.Contains(text, `"redacted"`) {
		t.Errorf("admin payload contains redacted: %s", text)
	}
	// The public payload carries the copy-crawler description and form_text.
	presets := presetList(t, text)
	form := presets["form-secret"]
	_, hasDetails := form["copy_crawler_details"]
	if !hasDetails {
		t.Errorf("copy_crawler_details missing: %v", form)
	}
	if form["copy_crawler_all_unavailable"] != false {
		t.Errorf("copy_crawler_all_unavailable = %v", form["copy_crawler_all_unavailable"])
	}
	if _, hasText := form["form_text"]; !hasText {
		t.Errorf("form_text missing: %v", form)
	}
}

func TestLegacyPresetMigratesInOrderWithoutChangingSavedYAML(t *testing.T) {
	f := newFixture(t)
	names := []string{"jav321", "javlib", "javbus", "jabusfix", "airav", "javdb", "javlib"}
	expected := []string{"jav321fix", "javlib", "jabusfix", "airavfix", "javdbfix"}
	content := "crawler:\n  selection:\n    normal:\n    - jav321\n    - javlib\n    - javbus\n    - jabusfix\n    - airav\n    - javdb\n    - javlib\n"
	f.writePresetFile(`{"id":"old","name":"Old","mode":"yaml","content":` + mustQuote(content) + `}`)
	for _, name := range expected {
		f.customCrawler(name, "def parse_data(movie):\n    pass\n")
	}
	response, text := f.do(http.MethodGet, "/api/presets", nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("presets: %d %s", response.StatusCode, text)
	}
	preview := presetList(t, text)["old"]
	selection := pathOf(t, preview, "form_values", "crawler", "selection", "normal")
	got := []string{}
	for _, item := range selection.([]any) {
		got = append(got, pyStr(item))
	}
	if strings.Join(got, ",") != strings.Join(expected, ",") {
		t.Errorf("form_values selection = %v, want %v (names %v)", got, expected, names)
	}
	// The preview content is the migrated YAML, but the stored preset is intact.
	previewContent := pyStr(preview["content"])
	if !strings.Contains(previewContent, "jav321fix") {
		t.Errorf("preview content = %q", previewContent)
	}
	stored := f.service.store.GetPreset("old")
	if saved, _ := stored.Get("content"); saved != content {
		t.Errorf("stored content changed: %v", saved)
	}
}

func TestDisabledSourcesAreFilteredInLegacyPreset(t *testing.T) {
	f := newFixture(t)
	f.disableBuiltIns("airav", "jav321", "javbus", "javdb", "jabusfix", "javdbfix", "airavfix", "jav321fix")
	f.writePresetFile(`{"id":"old","name":"Old","mode":"yaml","content":"crawler:\n  selection:\n    normal: [airav, jav321, javbus, javdb, javlibfix]\n"}`)
	response, text := f.do(http.MethodGet, "/api/presets", nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("presets: %d %s", response.StatusCode, text)
	}
	legacy := presetList(t, text)["old"]
	selection := pathOf(t, legacy, "form_values", "crawler", "selection", "normal")
	got := []string{}
	for _, item := range selection.([]any) {
		got = append(got, pyStr(item))
	}
	if strings.Join(got, ",") != "javlibfix" {
		t.Errorf("selection = %v", got)
	}
	if content := pyStr(legacy["content"]); !strings.Contains(content, "javlibfix") || strings.Contains(content, "javbus") {
		t.Errorf("content = %q", content)
	}
	warnings := []string{}
	for _, item := range legacy["crawler_warnings"].([]any) {
		warnings = append(warnings, pyStr(item))
	}
	joined := strings.Join(warnings, "|")
	if !strings.Contains(joined, "javbus") || !strings.Contains(joined, "jabusfix") {
		t.Errorf("warnings = %v", warnings)
	}
}

func TestTranslationEngineChainMigratesOldPresets(t *testing.T) {
	f := newFixture(t)
	f.writePresetFile(
		`{"id":"old-google","name":"旧 Google","mode":"form","form":{"translator":{"engine":{"name":"google"},"fields":{"title":true,"plot":true}}}}`,
		`{"id":"old-off","name":"旧关闭","mode":"form","form":{"translator":{"engine":null,"fields":{"title":true,"plot":true}}}}`,
		`{"id":"old-yaml","name":"旧 YAML","mode":"yaml","content":"translator:\n  engine:\n    name: mymemory\n  fields:\n    title: true\n    plot: true\n"}`,
	)
	response, text := f.do(http.MethodGet, "/api/presets", nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("presets: %d %s", response.StatusCode, text)
	}
	presets := presetList(t, text)
	for _, tc := range []struct {
		id    string
		names []string
	}{
		{"old-google", []string{"google"}},
		{"old-off", []string{}},
		{"old-yaml", []string{"mymemory"}},
	} {
		selection := pathOf(t, presets[tc.id], "form_values", "translator", "translation_engines")
		got := []string{}
		for _, item := range selection.([]any) {
			got = append(got, pyStr(pathOf(t, item, "name")))
		}
		if strings.Join(got, ",") != strings.Join(tc.names, ",") {
			t.Errorf("%s engines = %v, want %v", tc.id, got, tc.names)
		}
	}
}

func TestMissAVCopyChainRoundTrip(t *testing.T) {
	f := newFixture(t)
	response, text := f.do(http.MethodPost, "/api/presets", map[string]any{
		"name": "copy-chain", "mode": "form",
		"form": map[string]any{"copywriting": map[string]any{
			"copy_crawlers": []string{"dmm", "jav321", "airavfix", "missav", "missavfix", "missing_source"},
		}},
	})
	if response.StatusCode != http.StatusOK {
		t.Fatalf("save status = %d", response.StatusCode)
	}
	id := pyStr(pathOf(t, decodeAny(t, text), "id"))
	_, text = f.do(http.MethodGet, "/api/presets", nil)
	preset := presetList(t, text)[id]
	rows := preset["copy_crawler_details"].([]any)
	if len(rows) != 5 || preset["copy_crawler_all_unavailable"] != false {
		t.Fatalf("unexpected chain length or availability: %d", len(rows))
	}
	for i, name := range []string{"dmm", "jav321", "airavfix", "missavfix", "missing_source"} {
		if pathOf(t, rows[i], "name") != name || pathOf(t, rows[i], "available") != (i < 4) {
			t.Fatalf("unexpected row %d: %v", i, rows[i])
		}
	}
	if pathOf(t, rows[3], "label") != "MissAV（修复版）" || pathOf(t, rows[3], "copy_capable") != true ||
		pathOf(t, rows[4], "reason") != "未注册或文件缺失" {
		t.Fatal("unexpected copy diagnostics after reload")
	}
}

func TestCreateUpdateDeletePreset(t *testing.T) {
	f := newFixture(t)
	response, text := f.do(http.MethodPost, "/api/presets", map[string]any{
		"name": "文案预设", "mode": "form",
		"form":             map[string]any{"copywriting": map[string]any{"fetch": true, "translate": true, "copy_crawlers": []any{"dmm", "jav321"}}},
		"task_concurrency": 1,
	})
	if response.StatusCode != http.StatusOK {
		t.Fatalf("create: %d %s", response.StatusCode, text)
	}
	created := decodeAny(t, text).(*pyjson.OrderedMap)
	id := pyStr(pathOf(t, created, "id"))
	if len(id) != 10 {
		t.Errorf("id = %q", id)
	}
	if got := pyStr(pathOf(t, created, "form_values", "copywriting", "fetch")); got != "True" {
		t.Errorf("copywriting = %v", pathOf(t, created, "form_values", "copywriting"))
	}
	if _, has := created.Get("crawler_warnings"); !has {
		t.Errorf("crawler_warnings missing")
	}
	// The created preset is readable back from storage.
	stored := f.service.store.GetPreset(id)
	if stored == nil {
		t.Fatalf("stored preset missing")
	}
	if name, _ := stored.Get("name"); name != "文案预设" {
		t.Errorf("stored name = %v", name)
	}
	// Update keeps created_at and rewrites updated_at.
	response, text = f.do(http.MethodPut, "/api/presets/"+id, map[string]any{
		"name": "文案预设", "mode": "form",
		"form":             map[string]any{"copywriting": map[string]any{"fetch": true, "translate": false, "copy_crawlers": []any{"dmm", "jav321"}}},
		"task_concurrency": 1,
	})
	if response.StatusCode != http.StatusOK {
		t.Fatalf("update: %d %s", response.StatusCode, text)
	}
	updated := decodeAny(t, text).(*pyjson.OrderedMap)
	if got := pyStr(pathOf(t, updated, "form_values", "copywriting", "translate")); got != "False" {
		t.Errorf("translate = %q", got)
	}
	if created_at, _ := created.Get("created_at"); created_at == nil {
		t.Errorf("created_at missing")
	}
	// Missing preset -> 404; deleting the default preset -> 400.
	response, text = f.do(http.MethodPut, "/api/presets/ghost", map[string]any{"name": "x", "mode": "form", "form": map[string]any{}})
	if response.StatusCode != http.StatusNotFound || !strings.Contains(text, "预设不存在") {
		t.Errorf("update ghost = %d %s", response.StatusCode, text)
	}
	response, text = f.do(http.MethodDelete, "/api/presets/default", nil)
	if response.StatusCode != http.StatusBadRequest || !strings.Contains(text, "默认预设不能删除，或预设不存在") {
		t.Errorf("delete default = %d %s", response.StatusCode, text)
	}
	response, text = f.do(http.MethodDelete, "/api/presets/"+id, nil)
	if response.StatusCode != http.StatusOK || strings.TrimSpace(text) != `{"ok":true}` {
		t.Errorf("delete = %d %s", response.StatusCode, text)
	}
	response, _ = f.do(http.MethodDelete, "/api/presets/"+id, nil)
	if response.StatusCode != http.StatusBadRequest {
		t.Errorf("second delete = %d", response.StatusCode)
	}
}

func TestDefaultPresetYAMLTimeoutReload(t *testing.T) {
	f := newFixture(t)
	for _, tc := range []struct{ content, flare, manual string }{
		{"other:\n  interactive: false\n", "60", "180"},
		{"network:\n  manual_browser_timeout: 30\n", "60", "30"},
		{"network:\n  flaresolverr_timeout: '45'\n  manual_browser_timeout: '240'\n", "45", "240"},
	} {
		resp, body := f.do(http.MethodPut, "/api/presets/default", map[string]any{"name": "test", "mode": "yaml", "content": tc.content})
		if resp.StatusCode != 200 {
			t.Fatalf("save YAML %q: %d %s", tc.content, resp.StatusCode, body)
		}
		got := f.service.publicPreset(f.service.store.GetPreset("default"))
		if got.String("mode") != "yaml" || got.String("content") != tc.content ||
			pyStr(pathOf(t, got, "form_values", "network", "flaresolverr_timeout")) != tc.flare ||
			pyStr(pathOf(t, got, "form_values", "network", "manual_browser_timeout")) != tc.manual {
			t.Fatal("YAML source or effective timeouts changed after reload")
		}
		snapshot, err := tasks.LoadPresetConfigData(f.dataDir, f.vendor, "default")
		if err != nil {
			t.Fatal(err)
		}
		network := tasks.MapValue(snapshot.Config["network"])
		if pyStr(network["flaresolverr_timeout"]) != tc.flare || pyStr(network["manual_browser_timeout"]) != tc.manual {
			t.Fatal("task snapshot differs from the reloaded editor")
		}
	}
	for _, bad := range []string{"null", "''", "29", "301", "60.5", "true", "PT60S"} {
		resp, body := f.do(http.MethodPut, "/api/presets/default", map[string]any{"name": "test", "mode": "yaml", "content": "network:\n  manual_browser_timeout: " + bad})
		if resp.StatusCode != 400 || !strings.Contains(body, "人工验证等待秒数") {
			t.Errorf("invalid manual timeout %s: %d", bad, resp.StatusCode)
		}
	}
}

func TestCreatePresetValidationAndCopywritingRule(t *testing.T) {
	f := newFixture(t)
	response, text := f.do(http.MethodPost, "/api/presets", map[string]any{
		"name": "缺少抓取", "mode": "form",
		"form": map[string]any{"copywriting": map[string]any{"fetch": false, "translate": true}},
	})
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid copywriting = %d %s", response.StatusCode, text)
	}
	if !strings.Contains(text, "配置校验失败: 配置：翻译影片简介前请先启用抓取 DMM/FANZA 日文简介") {
		t.Errorf("detail = %s", text)
	}
	// YAML preset edge messages.
	response, text = f.do(http.MethodPost, "/api/presets", map[string]any{"name": "x", "mode": "yaml", "content": ""})
	if response.StatusCode != http.StatusBadRequest || !strings.Contains(text, "YAML 预设不能为空") {
		t.Errorf("empty yaml = %d %s", response.StatusCode, text)
	}
	response, text = f.do(http.MethodPost, "/api/presets", map[string]any{"name": "x", "mode": "yaml", "content": "- just\n- a list\n"})
	if response.StatusCode != http.StatusBadRequest || !strings.Contains(text, "配置文件最外层应按“配置项: 内容”填写") {
		t.Errorf("list yaml = %d %s", response.StatusCode, text)
	}
	response, text = f.do(http.MethodPost, "/api/presets", map[string]any{"name": "x", "mode": "yaml", "content": "a: [1, 2\n"})
	if response.StatusCode != http.StatusBadRequest || !strings.Contains(text, "YAML 格式错误") {
		t.Errorf("broken yaml = %d %s", response.StatusCode, text)
	}
	// Pydantic edges.
	for _, payload := range []map[string]any{
		{"mode": "form"},
		{"name": "", "mode": "form"},
		{"name": strings.Repeat("x", 81), "mode": "form"},
		{"name": "ok", "mode": "banana"},
		{"name": "ok", "mode": "form", "task_concurrency": 33},
		{"name": "ok", "mode": "form", "task_concurrency": 0},
		{"name": "ok", "mode": "form", "form": "not-a-map"},
	} {
		response, text = f.do(http.MethodPost, "/api/presets", payload)
		if response.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("payload %v = %d %s", payload, response.StatusCode, text)
		}
	}
	response, text = f.do(http.MethodPost, "/api/presets", "not json")
	if response.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("bad body = %d %s", response.StatusCode, text)
	}
}

func TestFormModeNormalizesSectionsAndDropsEmptyStrings(t *testing.T) {
	f := newFixture(t)
	response, text := f.do(http.MethodPost, "/api/presets", map[string]any{
		"name": "form", "mode": "form",
		"form": map[string]any{
			"network": "retry: 4\nproxy_server: ''\n",
			"crawler": map[string]any{"selection": map[string]any{"normal": []any{"javlib"}, "ghost": []any{"javlib"}}},
			"scanner": map[string]any{"media_types": []any{map[string]any{
				"id": "normal", "name": "普通影片", "priority": 0, "detector": "fallback",
				"identifier_kind": "dvdid", "fallback": true,
			}}},
		},
	})
	if response.StatusCode != http.StatusOK {
		t.Fatalf("form create: %d %s", response.StatusCode, text)
	}
	created := decodeAny(t, text).(*pyjson.OrderedMap)
	form := pathOf(t, created, "form")
	if got := pyStr(pathOf(t, form, "network", "retry")); got != "4" {
		t.Errorf("retry = %q", got)
	}
	if value, has := pathOf(t, form, "network").(*pyjson.OrderedMap).Get("proxy_server"); has && value != nil {
		t.Errorf("empty string was not dropped: %v", value)
	}
	// The "ghost" category is not in media_types, so normalization drops it.
	selection := pathOf(t, form, "crawler", "selection").(*pyjson.OrderedMap)
	if _, has := selection.Get("ghost"); has {
		t.Errorf("ghost category kept: %v", selection.Keys())
	}
	if _, has := selection.Get("normal"); !has {
		t.Errorf("normal category dropped: %v", selection.Keys())
	}
	// Non-map section from YAML text is rejected.
	response, text = f.do(http.MethodPost, "/api/presets", map[string]any{
		"name": "form", "mode": "form",
		"form": map[string]any{"network": "- a\n- b\n"},
	})
	if response.StatusCode != http.StatusBadRequest || !strings.Contains(text, "应按“配置项: 内容”填写") {
		t.Errorf("list section = %d %s", response.StatusCode, text)
	}
}

func TestOperatorCannotWritePresets(t *testing.T) {
	f := newFixture(t)
	f.role = "operator"
	response, _ := f.do(http.MethodPost, "/api/presets", map[string]any{"name": "x", "mode": "form", "form": map[string]any{}})
	if response.StatusCode != http.StatusForbidden {
		t.Errorf("operator create = %d", response.StatusCode)
	}
	f.role = ""
	response, _ = f.do(http.MethodGet, "/api/presets", nil)
	if response.StatusCode != http.StatusUnauthorized {
		t.Errorf("anonymous list = %d", response.StatusCode)
	}
}

func TestRedactionHelpers(t *testing.T) {
	value := decodeAny(t, `{"cookies":{"a":["x",{"b":"y"}]},"enabled":true,"token":null,"password":"","retry":3}`)
	redacted := redactConfig(value)
	expected := `{"cookies":{"a":["********",{"b":"********"}]},"enabled":true,"token":null,"password":"","retry":3}`
	if got := pyjson.DumpString(redacted); got != expected {
		t.Errorf("redactConfig = %s, want %s", got, expected)
	}
	if got := redactedYAML("not: [valid"); got != "" {
		t.Errorf("redactedYAML invalid = %q", got)
	}
	if got := redactedYAML("- list"); got != "" {
		t.Errorf("redactedYAML list = %q", got)
	}
	if got := redactURL("https://api.example.com/v1?api_key=secret&model=x"); got != "https://api.example.com/v1?api_key=********&model=x" {
		t.Errorf("redactURL = %q", got)
	}
	if got := redactURL("socks5://user:pass@127.0.0.1:1080"); got != "socks5://********@127.0.0.1:1080" {
		t.Errorf("redactURL proxy = %q", got)
	}
	if got := redactURL("plain-text"); got != "plain-text" {
		t.Errorf("redactURL plain = %q", got)
	}
}

func TestProxyConnectivityTestDirectAndRestricted(t *testing.T) {
	f := newFixture(t)
	response, text := f.do(http.MethodPost, "/api/presets/network/proxy-test", map[string]any{
		"crawler_selection": map[string]any{"selection": map[string]any{"normal": []any{"fanza", "mgstage"}}},
	})
	if response.StatusCode != http.StatusOK {
		t.Fatalf("proxy-test: %d %s", response.StatusCode, text)
	}
	payload := decodeAny(t, text).(*pyjson.OrderedMap)
	if keys := strings.Join(payload.Keys(), ","); keys != "route,proxy_configured,reachable,ip,country,restricted_sites,japan_required,japan_compatible,clash_mihomo_hint,preflight_message" {
		t.Errorf("key order = %s", keys)
	}
	if pyStr(pathOf(t, payload, "route")) != "直连" || pathOf(t, payload, "proxy_configured") != false {
		t.Errorf("route = %v", payload)
	}
	if pathOf(t, payload, "reachable") != true || pyStr(pathOf(t, payload, "country")) != "JP" {
		t.Errorf("geo = %v", payload)
	}
	if pyStr(pathOf(t, payload, "ip")) != "203.0.113.9" {
		t.Errorf("ip = %v", pathOf(t, payload, "ip"))
	}
	sites := []string{}
	for _, item := range pathOf(t, payload, "restricted_sites").([]any) {
		sites = append(sites, pyStr(item))
	}
	if strings.Join(sites, ",") != "MGStage,FANZA" {
		t.Errorf("restricted_sites = %v", sites)
	}
	if pathOf(t, payload, "japan_required") != true || pathOf(t, payload, "japan_compatible") != true {
		t.Errorf("japan flags = %v", payload)
	}
	hint := pyStr(pathOf(t, payload, "clash_mihomo_hint"))
	if !strings.Contains(hint, "  - DOMAIN-SUFFIX,dmm.co.jp,JP") || !strings.Contains(hint, "  - DOMAIN-SUFFIX,mgstage.com,JP") {
		t.Errorf("hint = %q", hint)
	}
	preflight := pyStr(pathOf(t, payload, "preflight_message"))
	if !strings.Contains(preflight, "网络预检通过：MGStage、FANZA 的直连出口地区满足已知限制。") {
		t.Errorf("preflight = %q", preflight)
	}
}

func TestProxyConnectivityTestCountryAndUnreachable(t *testing.T) {
	f := newFixture(t)
	f.geo = func(*http.Request) (*http.Response, error) {
		return jsonResponse(200, `{"ip":"198.51.100.7","country_code":"us"}`), nil
	}
	response, text := f.do(http.MethodPost, "/api/presets/network/proxy-test", map[string]any{
		"proxy_server":      "http://127.0.0.1:7890",
		"crawler_selection": map[string]any{"selection": map[string]any{"cid": []any{"fanza"}}},
	})
	if response.StatusCode != http.StatusOK {
		t.Fatalf("proxy-test: %d %s", response.StatusCode, text)
	}
	payload := decodeAny(t, text).(*pyjson.OrderedMap)
	if pyStr(pathOf(t, payload, "route")) != "配置代理" || pathOf(t, payload, "proxy_configured") != true {
		t.Errorf("route = %v", payload)
	}
	if pathOf(t, payload, "japan_compatible") != false {
		t.Errorf("japan_compatible = %v", pathOf(t, payload, "japan_compatible"))
	}
	preflight := pyStr(pathOf(t, payload, "preflight_message"))
	if !strings.Contains(preflight, "但当前配置代理出口地区为 US。") {
		t.Errorf("preflight = %q", preflight)
	}

	// Unreachable: every endpoint fails.
	f.geo = func(*http.Request) (*http.Response, error) {
		return jsonResponse(503, `{}`), nil
	}
	response, text = f.do(http.MethodPost, "/api/presets/network/proxy-test", map[string]any{
		"crawler_selection": map[string]any{"selection": map[string]any{"cid": []any{"fanza"}}},
	})
	if response.StatusCode != http.StatusOK {
		t.Fatalf("unreachable: %d %s", response.StatusCode, text)
	}
	payload = decodeAny(t, text).(*pyjson.OrderedMap)
	if pathOf(t, payload, "reachable") != false || pyStr(pathOf(t, payload, "country")) != "" {
		t.Errorf("unreachable geo = %v", payload)
	}
	if pathOf(t, payload, "japan_compatible") != false {
		t.Errorf("japan_compatible = %v", pathOf(t, payload, "japan_compatible"))
	}
	preflight = pyStr(pathOf(t, payload, "preflight_message"))
	if !strings.Contains(preflight, "无法查询直连出口地区；将继续执行刮削。") ||
		!strings.Contains(preflight, "但无法查询直连出口地区。") {
		t.Errorf("preflight = %q", preflight)
	}

	// No restricted crawler selected: japan_compatible is null and the
	// preflight message reports no Japan requirement.
	response, text = f.do(http.MethodPost, "/api/presets/network/proxy-test", map[string]any{
		"crawler_selection": map[string]any{"selection": map[string]any{"normal": []any{"javlib"}}},
	})
	if response.StatusCode != http.StatusOK {
		t.Fatalf("no restricted: %d %s", response.StatusCode, text)
	}
	payload = decodeAny(t, text).(*pyjson.OrderedMap)
	if value, _ := payload.Get("japan_compatible"); value != nil {
		t.Errorf("japan_compatible = %v, want null", value)
	}
	if preflight := pyStr(pathOf(t, payload, "preflight_message")); preflight != "网络预检：当前爬虫选择中没有需要日本出口地区的爬虫。" {
		t.Errorf("preflight = %q", preflight)
	}
	if hint := pyStr(pathOf(t, payload, "clash_mihomo_hint")); hint != "" {
		t.Errorf("hint = %q", hint)
	}
}

func TestProxyConnectivityTestFallsBackToPresetSelection(t *testing.T) {
	f := newFixture(t)
	f.writePresetFile(`{"id":"jp","name":"JP","mode":"form","form":{"crawler":{"selection":{"cid":["fanza"]}}}}`)
	response, text := f.do(http.MethodPost, "/api/presets/network/proxy-test", map[string]any{"preset_id": "jp"})
	if response.StatusCode != http.StatusOK {
		t.Fatalf("proxy-test: %d %s", response.StatusCode, text)
	}
	payload := decodeAny(t, text).(*pyjson.OrderedMap)
	sites := []string{}
	for _, item := range pathOf(t, payload, "restricted_sites").([]any) {
		sites = append(sites, pyStr(item))
	}
	// form_values merges the vendor defaults, so every restricted crawler in
	// the merged selection is reported (Python does the same).
	if strings.Join(sites, ",") != "MGStage,Prestige,FC2,FANZA" {
		t.Errorf("restricted_sites = %v", sites)
	}
}

func TestProxyConnectivityTestRejectsInvalidProxyAndTimeout(t *testing.T) {
	f := newFixture(t)
	response, text := f.do(http.MethodPost, "/api/presets/network/proxy-test", map[string]any{"proxy_server": "ftp://proxy.local:21"})
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid proxy = %d %s", response.StatusCode, text)
	}
	if !strings.Contains(text, "代理服务器地址必须是 http、https、socks5 或 socks5h 地址") {
		t.Errorf("detail = %s", text)
	}
	// "null"/"~" spellings behave like no proxy.
	for _, value := range []any{"null", "~", "", nil} {
		response, text = f.do(http.MethodPost, "/api/presets/network/proxy-test", map[string]any{"proxy_server": value, "preset_id": "default"})
		if response.StatusCode != http.StatusOK {
			t.Errorf("proxy %v = %d %s", value, response.StatusCode, text)
		}
		payload := decodeAny(t, text).(*pyjson.OrderedMap)
		if pathOf(t, payload, "proxy_configured") != false {
			t.Errorf("proxy %v configured = %v", value, pathOf(t, payload, "proxy_configured"))
		}
	}
	for _, tc := range []struct {
		value string
		want  int
	}{
		{"", 6}, {"bogus", 6}, {"PT5S", 5}, {"PT1M", 10}, {"PT0S", 6}, {"PT1S", 2},
		{"pt20s", 10}, {"PT2M30S", 10}, {"PT1M5S", 10},
	} {
		if got := proxyTestTimeout(tc.value); got != tc.want {
			t.Errorf("proxyTestTimeout(%q) = %d, want %d", tc.value, got, tc.want)
		}
	}
	response, _ = f.do(http.MethodPost, "/api/presets/network/proxy-test", map[string]any{"timeout": strings.Repeat("x", 33)})
	if response.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("long timeout = %d", response.StatusCode)
	}
}

func TestFlareSolverrTest(t *testing.T) {
	f := newFixture(t)
	var seenURL string
	f.flare = func(r *http.Request) (*http.Response, error) {
		seenURL = r.URL.String()
		return jsonResponse(200, `{"msg":"FlareSolverr is ready!","version":"v3.3.21"}`), nil
	}
	response, text := f.do(http.MethodPost, "/api/presets/network/flaresolverr-test", map[string]any{"url": "http://flaresolverr:8191/v1"})
	if response.StatusCode != http.StatusOK {
		t.Fatalf("flaresolverr-test: %d %s", response.StatusCode, text)
	}
	if strings.TrimSpace(text) != `{"ok":true,"version":"v3.3.21"}` {
		t.Errorf("payload = %s", text)
	}
	if seenURL != "http://flaresolverr:8191/" {
		t.Errorf("health URL = %q", seenURL)
	}
	// Long versions are truncated to 80 characters.
	f.flare = func(r *http.Request) (*http.Response, error) {
		return jsonResponse(200, `{"msg":"FlareSolverr is ready!","version":"`+strings.Repeat("v", 100)+`"}`), nil
	}
	_, text = f.do(http.MethodPost, "/api/presets/network/flaresolverr-test", map[string]any{"url": "http://flaresolverr:8191"})
	if got := pyStr(pathOf(t, decodeAny(t, text), "version")); len(got) != 80 {
		t.Errorf("version length = %d", len(got))
	}
	// Not ready -> 400 with the readiness message.
	f.flare = func(r *http.Request) (*http.Response, error) {
		return jsonResponse(200, `{"msg":"starting","version":1}`), nil
	}
	response, text = f.do(http.MethodPost, "/api/presets/network/flaresolverr-test", map[string]any{"url": "http://flaresolverr:8191/v1"})
	if response.StatusCode != http.StatusBadRequest || !strings.Contains(text, "目标服务未返回 FlareSolverr 就绪状态，请检查服务地址") {
		t.Errorf("not ready = %d %s", response.StatusCode, text)
	}
	// HTTP error -> 400 with the status text, never the body.
	f.flare = func(r *http.Request) (*http.Response, error) {
		return jsonResponse(500, `{"message":"secret cookie"}`), nil
	}
	response, text = f.do(http.MethodPost, "/api/presets/network/flaresolverr-test", map[string]any{"url": "http://flaresolverr:8191/v1"})
	if response.StatusCode != http.StatusBadRequest || !strings.Contains(text, "FlareSolverr 服务 HTTP 500，请检查地址和容器状态") {
		t.Errorf("http error = %d %s", response.StatusCode, text)
	}
	if strings.Contains(text, "secret") {
		t.Errorf("leaked body: %s", text)
	}
	// Connection failure -> 400 connection text.
	f.flare = func(r *http.Request) (*http.Response, error) {
		return nil, io.EOF
	}
	response, text = f.do(http.MethodPost, "/api/presets/network/flaresolverr-test", map[string]any{"url": "http://flaresolverr:8191/v1"})
	if response.StatusCode != http.StatusBadRequest || !strings.Contains(text, "FlareSolverr 连接失败、超时或响应无效；请检查配套容器、地址与 Docker 网络") {
		t.Errorf("connection error = %d %s", response.StatusCode, text)
	}
	// Invalid URL -> 400 service_url message.
	response, text = f.do(http.MethodPost, "/api/presets/network/flaresolverr-test", map[string]any{"url": "ftp://flaresolverr:8191"})
	if response.StatusCode != http.StatusBadRequest || !strings.Contains(text, "FlareSolverr 地址需为 HTTP(S)，不能包含账号、密码、查询参数或片段") {
		t.Errorf("bad url = %d %s", response.StatusCode, text)
	}
	// Admin only.
	f.role = "operator"
	response, _ = f.do(http.MethodPost, "/api/presets/network/flaresolverr-test", map[string]any{"url": "http://flaresolverr:8191"})
	if response.StatusCode != http.StatusForbidden {
		t.Errorf("operator flaresolverr = %d", response.StatusCode)
	}
}

func TestPresetRoutesMatchTheFrozenRouteTable(t *testing.T) {
	table := map[string]httpsrv.RouteAuth{}
	for _, route := range httpsrv.Routes() {
		table[route.Method+" "+route.Path] = route.Auth
	}
	expected := []struct {
		method string
		path   string
		auth   httpsrv.RouteAuth
		want   string
	}{
		{"GET", "/api/presets", httpsrv.AuthUser, "user"},
		{"POST", "/api/presets", httpsrv.AuthAdmin, "admin"},
		{"PUT", "/api/presets/{preset_id}", httpsrv.AuthAdmin, "admin"},
		{"DELETE", "/api/presets/{preset_id}", httpsrv.AuthAdmin, "admin"},
		{"POST", "/api/presets/network/proxy-test", httpsrv.AuthAdmin, "admin"},
		{"POST", "/api/presets/network/flaresolverr-test", httpsrv.AuthAdmin, "admin"},
	}
	f := newFixture(t)
	registered := map[string]string{}
	for _, route := range f.service.Routes() {
		registered[route.GuardMethod+" "+route.Pattern] = route.Auth
	}
	for _, item := range expected {
		auth, ok := table[item.method+" "+item.path]
		if !ok {
			t.Fatalf("frozen table is missing %s %s", item.method, item.path)
		}
		if auth != item.auth {
			t.Errorf("%s %s auth = %s, want %s", item.method, item.path, auth, item.auth)
		}
		if registered[item.method+" "+item.path] != item.want {
			t.Errorf("%s %s registered = %q, want %q", item.method, item.path,
				registered[item.method+" "+item.path], item.want)
		}
	}
	if len(registered) != 6 {
		t.Errorf("registered routes = %d, want 6", len(registered))
	}
	// POST /api/presets/convert stays with httpsrv.
	if _, ours := registered["POST /api/presets/convert"]; ours {
		t.Errorf("presets must not claim /api/presets/convert")
	}
}

func mustQuote(text string) string {
	encoded, _ := json.Marshal(text)
	return string(encoded)
}
