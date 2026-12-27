package crawlerconfig

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/httpsrv"
	"javsp-go/internal/tasks"
)

type testApp struct {
	t          *testing.T
	root       string
	dataDir    string
	vendorDir  string
	service    *Service
	mux        *http.ServeMux
	routeTable map[string]httpsrv.Route
	resets     []string
	role       string
}

func newTestApp(t *testing.T) *testApp {
	t.Helper()
	root := t.TempDir()
	app := &testApp{
		t: t, root: root, dataDir: filepath.Join(root, "data"),
		vendorDir: filepath.Join(root, "vendor"), role: "admin",
	}
	webDir := filepath.Join(app.vendorDir, "javsp", "web")
	writeCrawlerFile(t, filepath.Join(webDir, "javdbfix.py"), "built-in", false)
	writeCrawlerFile(t, filepath.Join(webDir, "javlib.py"), "javlib", true)
	writeCrawlerFile(t, filepath.Join(webDir, "javlibfix.py"), "javlibfix", true)
	writeCrawlerFile(t, filepath.Join(webDir, "fanza.py"), "fanza", true)
	writeCrawlerFile(t, filepath.Join(webDir, "javbus.py"), "retired", false)
	if err := os.WriteFile(filepath.Join(webDir, "base.py"), []byte("shared support module\n"), 0o644); err != nil {
		t.Fatalf("write base.py: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(app.dataDir, tasks.DirCrawlers), 0o755); err != nil {
		t.Fatalf("mkdir data: %v", err)
	}
	if err := os.MkdirAll(app.vendorDir, 0o755); err != nil {
		t.Fatalf("mkdir vendor: %v", err)
	}
	configYAML := "crawler:\n  selection:\n    normal:\n      - javdbfix\ncopywriting:\n  fetch: false\n  copy_crawlers:\n    - dmm\n"
	if err := os.WriteFile(filepath.Join(app.vendorDir, "config.yml"), []byte(configYAML), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	presets := `[{"id":"default","name":"默认配置","mode":"form","form":{"crawler":{"selection":{"normal":["javdbfix"]}}}},` +
		`{"id":"old","name":"旧预设","mode":"yaml","content":"crawler:\n  selection:\n    normal:\n      - javlib\n"}]`
	if err := os.WriteFile(filepath.Join(app.dataDir, tasks.FilePresets), []byte(presets), 0o644); err != nil {
		t.Fatalf("write presets: %v", err)
	}
	app.routeTable = map[string]httpsrv.Route{}
	for _, route := range httpsrv.Routes() {
		app.routeTable[route.Method+" "+route.Path] = route
	}
	app.service = New(Deps{
		DataDir: app.dataDir, VendorDir: app.vendorDir, Guard: app.guard,
		ResetBreaker: func(name string) { app.resets = append(app.resets, name) },
	})
	app.mux = http.NewServeMux()
	app.service.RegisterRoutes(app.mux)
	return app
}

// guard mirrors wire's guard: it looks the frozen auth level up in
// httpsrv.Routes() so a wrongly-patterned route fails the test loudly.
func (a *testApp) guard(method, path string, next http.Handler) http.Handler {
	route, ok := a.routeTable[method+" "+path]
	if !ok {
		a.t.Errorf("route %s %s is not part of the frozen route table", method, path)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if route.Auth == httpsrv.AuthAdmin && a.role != "admin" {
			httpsrv.WriteHTTPError(w, httpsrv.ErrHTTP(http.StatusForbidden, "需要管理员权限"))
			return
		}
		if route.Auth == httpsrv.AuthUser && a.role == "" {
			httpsrv.WriteHTTPError(w, httpsrv.ErrHTTP(http.StatusUnauthorized, "请先登录"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (a *testApp) request(method, path, body string) *httptest.ResponseRecorder {
	a.t.Helper()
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
	rec := httptest.NewRecorder()
	a.mux.ServeHTTP(rec, req)
	return rec
}

func decodeObject(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	value, err := pyjson.ParseJSON(rec.Body.Bytes())
	if err != nil {
		t.Fatalf("decode %s: %v", rec.Body.String(), err)
	}
	obj, ok := value.(*pyjson.OrderedMap)
	if !ok {
		t.Fatalf("response is not an object: %s", rec.Body.String())
	}
	return orderedToMap(obj)
}

func detailOf(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	value := decodeObject(t, rec)
	detail, _ := value["detail"].(string)
	return detail
}

func TestEveryRegisteredRouteMatchesTheFrozenRouteTable(t *testing.T) {
	app := newTestApp(t)
	expected := []struct {
		method string
		path   string
		auth   httpsrv.RouteAuth
	}{
		{"GET", "/api/crawler-config", httpsrv.AuthUser},
		{"GET", "/api/crawlers", httpsrv.AuthUser},
		{"GET", "/api/crawler-config/names", httpsrv.AuthUser},
		{"GET", "/api/copy-crawlers", httpsrv.AuthUser},
		{"GET", "/api/crawler-config/{name}", httpsrv.AuthAdmin},
		{"PUT", "/api/crawler-config/{name}/version", httpsrv.AuthAdmin},
		{"PUT", "/api/crawler-config/custom", httpsrv.AuthAdmin},
		{"DELETE", "/api/crawler-config/custom/{name}", httpsrv.AuthAdmin},
		{"DELETE", "/api/crawler-config/built-in/{name}", httpsrv.AuthAdmin},
		{"POST", "/api/crawler-config/built-in/{name}/restore", httpsrv.AuthAdmin},
		{"POST", "/api/crawler-config/test", httpsrv.AuthAdmin},
	}
	for _, item := range expected {
		route, ok := app.routeTable[item.method+" "+item.path]
		if !ok {
			t.Fatalf("frozen table is missing %s %s", item.method, item.path)
		}
		if route.Auth != item.auth {
			t.Fatalf("%s %s auth = %s, want %s", item.method, item.path, route.Auth, item.auth)
		}
	}
}

func TestCatalogListsBuiltInsMinusRetiredAndSupportModules(t *testing.T) {
	app := newTestApp(t)
	rec := app.request("GET", "/api/crawler-config", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := decodeObject(t, rec)
	crawlers, _ := body["crawlers"].([]any)
	names := map[string]bool{}
	for _, raw := range crawlers {
		entry, _ := raw.(map[string]any)
		name, _ := entry["name"].(string)
		names[name] = true
	}
	if names["javbus"] || names["base"] {
		t.Fatalf("retired/support modules leaked into catalog: %v", names)
	}
	for _, want := range []string{"javdbfix", "javlib", "javlibfix", "fanza"} {
		if !names[want] {
			t.Fatalf("catalog missing %s: %v", want, names)
		}
	}
	retired, _ := body["retired_crawlers"].([]any)
	if len(retired) != 4 || retired[0] != "javbus" || retired[1] != "javdb" || retired[2] != "airav" || retired[3] != "jav321" {
		t.Fatalf("retired_crawlers = %v", retired)
	}
	for _, path := range []string{"/api/crawlers", "/api/crawler-config/names"} {
		alias := app.request("GET", path, "")
		if alias.Code != http.StatusOK {
			t.Fatalf("%s status = %d", path, alias.Code)
		}
		if alias.Body.String() != strings.ReplaceAll(strings.ReplaceAll(rec.Body.String(), "", ""), "", "") &&
			alias.Body.String() != rec.Body.String() {
			// Same handler, same payload (byte-identical).
			t.Fatalf("%s payload differs: %s vs %s", path, alias.Body.String(), rec.Body.String())
		}
	}
}

func TestAnonymousAndOperatorGuards(t *testing.T) {
	app := newTestApp(t)
	app.role = ""
	if rec := app.request("GET", "/api/crawler-config", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous catalog status = %d", rec.Code)
	}
	if rec := app.request("GET", "/api/crawler-config/javdbfix", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("anonymous admin route status = %d", rec.Code)
	}
	app.role = "operator"
	if rec := app.request("GET", "/api/copy-crawlers", ""); rec.Code != http.StatusOK {
		t.Fatalf("operator copy catalog status = %d", rec.Code)
	}
	if rec := app.request("DELETE", "/api/crawler-config/built-in/javlib", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("operator disable status = %d", rec.Code)
	}
}

func TestCustomCrawlerLifecycleAndVersionSwitching(t *testing.T) {
	app := newTestApp(t)
	source := "def parse_data(movie):\n    movie.title = \"Custom title\"\n    movie.plot = \"自定义\"\n"
	rec := app.request("PUT", "/api/crawler-config/custom",
		`{"name":"javdbfix_v5","source":`+mustJSON(source)+`}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("create status = %d body=%s", rec.Code, rec.Body.String())
	}
	if body := decodeObject(t, rec); body["ok"] != true || body["name"] != "javdbfix_v5" {
		t.Fatalf("create body = %v", body)
	}
	// Custom source with the same name as a built-in shadows it and records an
	// explicit custom choice.
	shadow := "def parse_data(movie):\n    movie.title = \"shadow\"\n    movie.plot = \"shadow\"\n"
	if rec := app.request("PUT", "/api/crawler-config/custom",
		`{"name":"javdbfix","original_name":"javdbfix","source":`+mustJSON(shadow)+`}`); rec.Code != http.StatusOK {
		t.Fatalf("shadow status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := decodeObject(t, app.request("GET", "/api/crawler-config", ""))
	found := false
	for _, raw := range body["crawlers"].([]any) {
		entry := raw.(map[string]any)
		if entry["name"] != "javdbfix" {
			continue
		}
		found = true
		if entry["conflict"] != true || entry["kind"] != "custom" || entry["choice"] != "custom" || entry["explicit"] != true {
			t.Fatalf("shadowed entry = %v", entry)
		}
	}
	if !found {
		t.Fatalf("catalog missing javdbfix")
	}
	detail := decodeObject(t, app.request("GET", "/api/crawler-config/javdbfix", ""))
	if detail["effective"] != "custom" || detail["source"] != shadow {
		t.Fatalf("detail = %v", detail)
	}
	versions, _ := detail["versions"].(map[string]any)
	if len(versions) != 2 {
		t.Fatalf("versions = %v", versions)
	}
	// Switch back to the bundled version explicitly.
	switched := app.request("PUT", "/api/crawler-config/javdbfix/version", `{"choice":"built_in"}`)
	if switched.Code != http.StatusOK {
		t.Fatalf("switch status = %d body=%s", switched.Code, switched.Body.String())
	}
	switchBody := decodeObject(t, switched)
	if switchBody["ok"] != true || switchBody["effective"] != "built_in" {
		t.Fatalf("switch body = %v", switchBody)
	}
	if len(app.resets) != 1 || app.resets[0] != "javdbfix" {
		t.Fatalf("breaker resets = %v", app.resets)
	}
	after := decodeObject(t, app.request("GET", "/api/crawler-config/javdbfix", ""))
	if after["effective"] != "built_in" || contains(after["source"].(string), "shadow") {
		t.Fatalf("after switch detail = %v", after)
	}
	// Auto drops the explicit decision and recomputes to built-in.
	if rec := app.request("PUT", "/api/crawler-config/javdbfix/version", `{"choice":"auto"}`); rec.Code != http.StatusOK {
		t.Fatalf("auto switch status = %d body=%s", rec.Code, rec.Body.String())
	}
	autoBody := decodeObject(t, app.request("GET", "/api/crawler-config/javdbfix", ""))
	if autoBody["effective"] != "built_in" || autoBody["explicit"] != false {
		t.Fatalf("auto detail = %v", autoBody)
	}
	// Delete the shadowing custom crawler: the explicit decision goes away too.
	if rec := app.request("DELETE", "/api/crawler-config/custom/javdbfix", ""); rec.Code != http.StatusOK {
		t.Fatalf("delete custom status = %d body=%s", rec.Code, rec.Body.String())
	}
	body = decodeObject(t, app.request("GET", "/api/crawler-config", ""))
	for _, raw := range body["crawlers"].([]any) {
		entry := raw.(map[string]any)
		if entry["name"] == "javdbfix" && entry["conflict"] == true {
			t.Fatalf("conflict survived delete: %v", entry)
		}
	}
	if rec := app.request("DELETE", "/api/crawler-config/custom/javdbfix", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("second delete status = %d", rec.Code)
	}
	if detailOf(t, app.request("DELETE", "/api/crawler-config/custom/javdbfix", "")) != "自定义爬虫不存在" {
		t.Fatalf("second delete detail mismatch")
	}
}

func TestCustomCrawlerValidationMessages(t *testing.T) {
	app := newTestApp(t)
	if rec := app.request("PUT", "/api/crawler-config/custom", `{"name":"x_1","source":"print(1)"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing parse_data status = %d", rec.Code)
	} else if got := detailOf(t, rec); got != "爬虫代码必须定义 parse_data(movie) 函数" {
		t.Fatalf("missing parse_data detail = %q", got)
	}
	rec := app.request("PUT", "/api/crawler-config/custom",
		`{"name":"broken","source":`+mustJSON("def parse_data(movie):\n    movie.title = 'unterminated\n")+`}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("syntax error status = %d body=%s", rec.Code, rec.Body.String())
	}
	if got := detailOf(t, rec); !strings.HasPrefix(got, "Python 语法错误: ") || !strings.Contains(got, "（第 2 行）") {
		t.Fatalf("syntax detail = %q", got)
	}
	// Retired name and built-in name collisions keep the frozen conflicts.
	if rec := app.request("PUT", "/api/crawler-config/custom",
		`{"name":"javdb","source":`+mustJSON("def parse_data(movie):\n    pass\n")+`}`); rec.Code != http.StatusConflict ||
		detailOf(t, rec) != "该名称已退役，请使用其他名称" {
		t.Fatalf("retired status = %d detail=%q", rec.Code, detailOf(t, rec))
	}
	if rec := app.request("PUT", "/api/crawler-config/custom",
		`{"name":"javlib","source":`+mustJSON("def parse_data(movie):\n    pass\n")+`}`); rec.Code != http.StatusConflict ||
		detailOf(t, rec) != "爬虫名称已被内置爬虫使用，请使用其他名称" {
		t.Fatalf("built-in collision status = %d detail=%q", rec.Code, detailOf(t, rec))
	}
	// Renaming keeps the old file removal and 404s on a missing source.
	if rec := app.request("PUT", "/api/crawler-config/custom",
		`{"name":"renamed","original_name":"ghost","source":`+mustJSON("def parse_data(movie):\n    pass\n")+`}`); rec.Code != http.StatusNotFound ||
		detailOf(t, rec) != "原自定义爬虫不存在，无法重命名" {
		t.Fatalf("rename missing status = %d detail=%q", rec.Code, detailOf(t, rec))
	}
	// Invalid pydantic shape.
	if rec := app.request("PUT", "/api/crawler-config/custom", `{"name":"Bad-Name","source":"x"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid name status = %d", rec.Code)
	}
}

func TestDisableAndRestoreBuiltIn(t *testing.T) {
	app := newTestApp(t)
	if rec := app.request("DELETE", "/api/crawler-config/built-in/javlibfix", ""); rec.Code != http.StatusOK {
		t.Fatalf("disable status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := decodeObject(t, app.request("GET", "/api/crawler-config", ""))
	disabled, _ := body["disabled_built_ins"].([]any)
	if len(disabled) != 1 || disabled[0] != "javlibfix" {
		t.Fatalf("disabled_built_ins = %v", disabled)
	}
	for _, raw := range body["crawlers"].([]any) {
		entry := raw.(map[string]any)
		if entry["name"] == "javlibfix" {
			t.Fatalf("disabled built-in stayed in catalog: %v", entry)
		}
	}
	if rec := app.request("GET", "/api/crawler-config/javlibfix", ""); rec.Code != http.StatusOK {
		// A disabled built-in is still readable for the restore UI (available=false).
		t.Fatalf("disabled source status = %d body=%s", rec.Code, rec.Body.String())
	} else {
		detail := decodeObject(t, rec)
		if detail["available"] != false || !contains(detail["reason"].(string), "停用") {
			t.Fatalf("disabled source detail = %v", detail)
		}
	}
	if rec := app.request("POST", "/api/crawler-config/built-in/javlibfix/restore", ""); rec.Code != http.StatusOK {
		t.Fatalf("restore status = %d body=%s", rec.Code, rec.Body.String())
	}
	body = decodeObject(t, app.request("GET", "/api/crawler-config", ""))
	if len(body["disabled_built_ins"].([]any)) != 0 {
		t.Fatalf("disabled_built_ins after restore = %v", body["disabled_built_ins"])
	}
	if rec := app.request("DELETE", "/api/crawler-config/built-in/ghost", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown built-in status = %d", rec.Code)
	}
}

func TestCopyCrawlersBundledMissAV(t *testing.T) {
	app := newTestApp(t)
	vendor := filepath.Join("..", "..", "..", "vendor", "JavSP")
	service := New(Deps{DataDir: app.dataDir, VendorDir: vendor, Guard: app.guard})
	app.mux = http.NewServeMux()
	service.RegisterRoutes(app.mux)
	rec := app.request("GET", "/api/copy-crawlers", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("catalog status = %d", rec.Code)
	}
	for _, raw := range decodeObject(t, rec)["sources"].([]any) {
		row := raw.(map[string]any)
		if row["name"] == "missavfix" {
			if row["label"] != "MissAV（修复版）" || row["kind"] != "fix" || row["effective"] != "built_in" ||
				row["available"] != true || row["copy_capable"] != true || row["short_sha256"] == "" {
				t.Fatalf("unexpected catalog row: %v", row)
			}
			return
		}
	}
	t.Fatal("missavfix missing from bundled catalog")
}

func TestCopyCrawlersEndpointMatchesCatalog(t *testing.T) {
	app := newTestApp(t)
	rec := app.request("GET", "/api/copy-crawlers", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := decodeObject(t, rec)
	defaults, _ := body["defaults"].([]any)
	if len(defaults) != 2 || defaults[0] != "dmm" || defaults[1] != "jav321" {
		t.Fatalf("defaults = %v", defaults)
	}
	byName := map[string]map[string]any{}
	for _, raw := range body["sources"].([]any) {
		entry := raw.(map[string]any)
		byName[entry["name"].(string)] = entry
	}
	if byName["fanza"]["copy_capable"] != true || byName["javdbfix"]["copy_capable"] != false {
		t.Fatalf("copy capability mismatch: fanza=%v javdbfix=%v", byName["fanza"], byName["javdbfix"])
	}
	if byName["jav321fix"] != nil {
		t.Fatalf("unexpected source jav321fix")
	}
}

func TestCrawlerSourceDetailAndErrors(t *testing.T) {
	app := newTestApp(t)
	if rec := app.request("GET", "/api/crawler-config/javdb", ""); rec.Code != http.StatusNotFound ||
		detailOf(t, rec) != "爬虫不存在或已移除" {
		t.Fatalf("retired detail status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := app.request("GET", "/api/crawler-config/ghost", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown source status = %d", rec.Code)
	}
	if rec := app.request("PUT", "/api/crawler-config/javdb/version", `{"choice":"custom"}`); rec.Code != http.StatusBadRequest ||
		detailOf(t, rec) != "爬虫名称无效" {
		t.Fatalf("retired version status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := app.request("PUT", "/api/crawler-config/javdbfix/version", `{"choice":"nope"}`); rec.Code != http.StatusBadRequest ||
		detailOf(t, rec) != "请选择内置、自定义或自动解析" {
		t.Fatalf("bad choice status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := app.request("PUT", "/api/crawler-config/javdbfix/version", `{"choice":"custom"}`); rec.Code != http.StatusConflict ||
		detailOf(t, rec) != "所选版本的文件不存在" {
		t.Fatalf("missing custom status=%d body=%s", rec.Code, rec.Body.String())
	}
	// Disabled built-in cannot be chosen explicitly.
	app.request("DELETE", "/api/crawler-config/built-in/javdbfix", "")
	if rec := app.request("PUT", "/api/crawler-config/javdbfix/version", `{"choice":"built_in"}`); rec.Code != http.StatusConflict ||
		detailOf(t, rec) != "所选内置版本已停用，请先恢复内置爬虫" {
		t.Fatalf("disabled built-in status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := app.request("PUT", "/api/crawler-config/javdbfix/version", `{}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("missing choice status=%d", rec.Code)
	}
}

func TestCrawlerTestEndpointValidation(t *testing.T) {
	app := newTestApp(t)
	var seenRequest CrawlerTestRequest
	app.service.TestRunner = func(ctx context.Context, req CrawlerTestRequest, config map[string]any) (CrawlerTestResult, error) {
		seenRequest = req
		if selection := mapValue(mapValue(config)["crawler"])["selection"]; selection == nil {
			t.Errorf("runner config lost crawler.selection: %v", config)
		}
		return CrawlerTestResult{
			Crawler: req.Name, InputValue: strings.TrimSpace(req.InputValue),
			TaskID: "crawler-test-fixed", Data: map[string]any{"title": "x"}, Error: "",
			Output: "log line",
		}, nil
	}
	rec := app.request("POST", "/api/crawler-config/test",
		`{"name":"javdbfix","input_value":" TEST-001 ","preset_id":"old"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := decodeObject(t, rec)
	if body["crawler"] != "javdbfix" || body["input_value"] != "TEST-001" || body["task_id"] != "crawler-test-fixed" {
		t.Fatalf("body = %v", body)
	}
	if seenRequest.PresetID != "old" || seenRequest.PresetName != "旧预设" {
		t.Fatalf("runner request = %+v", seenRequest)
	}
	// Response key order matches result["task_id"] / result["output"] attaches.
	wantOrder := []string{"crawler", "input_value", "data", "error", "task_id", "output"}
	parsed, _ := pyjson.ParseJSON(rec.Body.Bytes())
	if got := parsed.(*pyjson.OrderedMap).Keys(); !equalStrings(got, wantOrder) {
		t.Fatalf("response key order = %v, want %v", got, wantOrder)
	}
	if rec := app.request("POST", "/api/crawler-config/test",
		`{"name":"javdb","input_value":"TEST-001"}`); rec.Code != http.StatusNotFound || detailOf(t, rec) != "爬虫不存在" {
		t.Fatalf("retired test status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := app.request("POST", "/api/crawler-config/test",
		`{"name":"javdbfix","input_value":"   "}`); rec.Code != http.StatusBadRequest || detailOf(t, rec) != "请输入要测试的番号" {
		t.Fatalf("blank input status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := app.request("POST", "/api/crawler-config/test",
		`{"name":"javdbfix","input_value":"TEST-001","preset_id":"ghost"}`); rec.Code != http.StatusNotFound ||
		detailOf(t, rec) != "测试预设不存在" {
		t.Fatalf("missing preset status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := app.request("POST", "/api/crawler-config/test",
		`{"name":"javdbfix","input_value":"TEST-001","task_id":"bad id"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad task id status=%d", rec.Code)
	}
}

func TestUnwiredGuardDeniesEverything(t *testing.T) {
	root := t.TempDir()
	service := New(Deps{DataDir: filepath.Join(root, "data"), VendorDir: filepath.Join(root, "vendor")})
	mux := http.NewServeMux()
	service.RegisterRoutes(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/crawler-config", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unwired status = %d", rec.Code)
	}
}

func TestCrawlerTestTimeoutParity(t *testing.T) {
	base := map[string]any{"network": map[string]any{}}
	if got := CrawlerTestTimeout(base); got != 90 {
		t.Fatalf("base timeout = %d", got)
	}
	flare := map[string]any{"network": map[string]any{"flaresolverr_enabled": true, "flaresolverr_timeout": 60}}
	if got := CrawlerTestTimeout(flare); got != 90+2*(60+15) {
		t.Fatalf("flaresolverr timeout = %d", got)
	}
	manual := map[string]any{"network": map[string]any{"manual_browser_enabled": true, "manual_browser_timeout": 180}}
	if got := CrawlerTestTimeout(manual); got != 90+2*(180+5) {
		t.Fatalf("manual timeout = %d", got)
	}
	both := map[string]any{"network": map[string]any{
		"manual_browser_enabled": true, "manual_browser_timeout": 120.0,
		"flaresolverr_enabled": true, "flaresolverr_timeout": 45.0,
	}}
	if got := CrawlerTestTimeout(both); got != 90+2*(45+15)+2*(120+5) {
		t.Fatalf("combined timeout = %d", got)
	}
	if got := CrawlerTestTimeout(nil); got != 90 {
		t.Fatalf("nil timeout = %d", got)
	}
}

func TestCrawlerTestResultParsing(t *testing.T) {
	request := CrawlerTestRequest{Name: "javdbfix", InputValue: "ABC-001", PresetID: "default"}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(`{"crawler":"javdbfix","input_value":"ABC-001","data":{"title":"T"},"error":""}`), &parsed); err != nil {
		t.Fatalf("json: %v", err)
	}
	result := crawlerTestResultFromMap(request, "task-1", parsed)
	if result.Crawler != "javdbfix" || result.Data["title"] != "T" || result.TaskID != "task-1" || result.Error != "" {
		t.Fatalf("result = %+v", result)
	}
	empty := emptyCrawlerTestResult(request, "task-2", "爬虫测试超时（90 秒）")
	if empty.Error != "爬虫测试超时（90 秒）" || empty.Data == nil || len(empty.Data) != 0 || !empty.FailureShape() {
		t.Fatalf("empty result = %+v", empty)
	}
	// Result key orders match the Python dicts: the script result dict plus
	// task_id/output, and the literal failure dict for timeout/no-marker.
	successParsed, _ := pyjson.ParseJSON(pyjson.Dump(result))
	if got := successParsed.(*pyjson.OrderedMap).Keys(); !equalStrings(got,
		[]string{"crawler", "input_value", "data", "error", "task_id", "output"}) {
		t.Fatalf("success key order = %v", got)
	}
	failure := crawlerTestFailurePayload{
		Crawler: empty.Crawler, InputValue: empty.InputValue, TaskID: empty.TaskID,
		Data: empty.Data, Error: empty.Error, Output: empty.Output,
	}
	failureParsed, _ := pyjson.ParseJSON(pyjson.Dump(failure))
	if got := failureParsed.(*pyjson.OrderedMap).Keys(); !equalStrings(got,
		[]string{"crawler", "input_value", "task_id", "data", "error", "output"}) {
		t.Fatalf("failure key order = %v", got)
	}
}

func mustJSON(value string) string {
	data, _ := json.Marshal(value)
	return string(data)
}

var _ = time.Now

// findPython locates a working interpreter: Windows ships "python3" Store
// stubs that exit silently, so each candidate is probed with a real command.
func findPython(t *testing.T) string {
	t.Helper()
	for _, candidate := range []string{"python", "python3"} {
		path, err := exec.LookPath(candidate)
		if err != nil {
			continue
		}
		out, err := exec.Command(path, "-c", "print(1)").Output()
		if err == nil && strings.Contains(string(out), "1") {
			return path
		}
	}
	return ""
}

// writeFakeVendor creates the minimal Python crawler package the embedded
// crawler-test script imports, so the real subprocess path can be exercised
// without the full vendor/JavSP tree.
func writeFakeVendor(t *testing.T, root string) string {
	t.Helper()
	vendor := filepath.Join(root, "vendor")
	pkg := filepath.Join(vendor, "javsp")
	if err := os.MkdirAll(pkg, 0o755); err != nil {
		t.Fatalf("mkdir vendor pkg: %v", err)
	}
	files := map[string]string{
		"__init__.py": "",
		"datatype.py": "class MovieInfo:\n    def __init__(self, dvdid):\n        self.dvdid = dvdid\n",
		"crawler_sources.py": "import os\n" +
			"from pathlib import Path\n" +
			"import importlib.util\n" +
			"def custom_directory():\n    return os.environ.get('JAVSP_WEB_CUSTOM_CRAWLERS_DIR')\n" +
			"def custom_paths(directory):\n    if not directory:\n        return {}\n" +
			"    return {p.stem: p for p in Path(directory).glob('*.py')}\n" +
			"def load_crawler(name, custom_path=None):\n" +
			"    spec = importlib.util.spec_from_file_location(name, custom_path)\n" +
			"    module = importlib.util.module_from_spec(spec)\n" +
			"    spec.loader.exec_module(module)\n" +
			"    return module\n",
		"network_budget.py": "from contextlib import contextmanager\n" +
			"@contextmanager\n" +
			"def network_deadline(budget):\n    yield\n",
		"flaresolverr.py": "def manual_budget(network, budget):\n    return budget\n",
		"config.py": "class _Network:\n    flaresolverr_enabled = False\n" +
			"    manual_browser_enabled = False\n" +
			"    flaresolverr_timeout = 60\n" +
			"    manual_browser_timeout = 180\n" +
			"class Cfg:\n    network = _Network()\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(pkg, name), []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	if err := os.WriteFile(filepath.Join(vendor, "config.yml"),
		[]byte("crawler:\n  selection:\n    normal:\n      - demo\n"), 0o644); err != nil {
		t.Fatalf("write vendor config: %v", err)
	}
	return vendor
}

func TestCrawlerTestSubprocessPath(t *testing.T) {
	python := findPython(t)
	if python == "" {
		t.Skip("no working python interpreter available")
	}
	// The crawler sidecar runs on Linux where stdout is UTF-8; on Windows the
	// pipe would default to the ANSI code page, so pin it for this test.
	t.Setenv("PYTHONIOENCODING", "utf-8")
	root := t.TempDir()
	vendor := writeFakeVendor(t, root)
	dataDir := filepath.Join(root, "data")
	customDir := filepath.Join(dataDir, tasks.DirCrawlers)
	if err := os.MkdirAll(customDir, 0o755); err != nil {
		t.Fatalf("mkdir data: %v", err)
	}
	crawlerSource := "def parse_data(movie):\n    movie.title = '示例标题'\n    movie.plot = '示例简介'\n"
	if err := os.WriteFile(filepath.Join(customDir, "demo.py"), []byte(crawlerSource), 0o644); err != nil {
		t.Fatalf("write custom crawler: %v", err)
	}
	presets := `[{"id":"default","name":"默认配置","mode":"form","form":{"crawler":{"selection":{"normal":["demo"]}}}}]`
	if err := os.WriteFile(filepath.Join(dataDir, tasks.FilePresets), []byte(presets), 0o644); err != nil {
		t.Fatalf("write presets: %v", err)
	}
	service := New(Deps{
		DataDir: dataDir, VendorDir: vendor, PythonPath: python,
		Guard: func(method, path string, next http.Handler) http.Handler { return next },
	})
	mux := http.NewServeMux()
	service.RegisterRoutes(mux)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/crawler-config/test",
		strings.NewReader(`{"name":"demo","input_value":"ABC-001"}`))
	req.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := decodeObject(t, rec)
	if body["crawler"] != "demo" || body["input_value"] != "ABC-001" {
		t.Fatalf("body = %v", body)
	}
	if body["error"] != "" {
		t.Fatalf("unexpected crawler error: %v (output=%v)", body["error"], body["output"])
	}
	data, _ := body["data"].(map[string]any)
	if data["title"] != "示例标题" || data["plot"] != "示例简介" || data["dvdid"] != "ABC-001" {
		t.Fatalf("data = %v", data)
	}
	if taskID, _ := body["task_id"].(string); !strings.HasPrefix(taskID, "crawler-test-") {
		t.Fatalf("task_id = %v", body["task_id"])
	}
}

func TestCrawlerTestSubprocessMissingPythonPackageReportsError(t *testing.T) {
	python := findPython(t)
	if python == "" {
		t.Skip("no working python interpreter available")
	}
	root := t.TempDir()
	vendor := filepath.Join(root, "vendor")
	if err := os.MkdirAll(vendor, 0o755); err != nil {
		t.Fatalf("mkdir vendor: %v", err)
	}
	dataDir := filepath.Join(root, "data")
	customDir := filepath.Join(dataDir, tasks.DirCrawlers)
	if err := os.MkdirAll(customDir, 0o755); err != nil {
		t.Fatalf("mkdir data: %v", err)
	}
	if err := os.WriteFile(filepath.Join(customDir, "demo.py"),
		[]byte("def parse_data(movie):\n    pass\n"), 0o644); err != nil {
		t.Fatalf("write crawler: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, tasks.FilePresets),
		[]byte(`[{"id":"default","name":"d","mode":"form","form":{}}]`), 0o644); err != nil {
		t.Fatalf("write presets: %v", err)
	}
	service := New(Deps{
		DataDir: dataDir, VendorDir: vendor, PythonPath: python,
		Guard: func(method, path string, next http.Handler) http.Handler { return next },
	})
	mux := http.NewServeMux()
	service.RegisterRoutes(mux)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/crawler-config/test",
		strings.NewReader(`{"name":"demo","input_value":"ABC-001"}`))
	req.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := decodeObject(t, rec)
	errorText, _ := body["error"].(string)
	if errorText == "" {
		t.Fatalf("expected crawler import error, body=%v", body)
	}
	if body["data"] == nil {
		t.Fatalf("data must be present even on failure: %v", body)
	}
}
