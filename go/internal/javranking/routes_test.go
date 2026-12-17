package javranking

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"javsp-go/internal/discovery"
	"javsp-go/internal/httpsrv"
)

type guardState struct{ role string }

func frozenRouteAuth(method, path string) (httpsrv.RouteAuth, bool) {
	for _, route := range httpsrv.Routes() {
		if route.Method == method && route.Path == path {
			return route.Auth, true
		}
	}
	return "", false
}

func (g *guardState) guard(method, path string, next http.Handler) http.Handler {
	auth, known := frozenRouteAuth(method, path)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !known {
			httpsrv.WriteHTTPError(w, httpsrv.ErrHTTP(http.StatusForbidden, "无权访问"))
			return
		}
		switch auth {
		case httpsrv.AuthAdmin:
			if g.role == "" {
				httpsrv.WriteHTTPError(w, httpsrv.ErrHTTP(http.StatusUnauthorized, "请先登录"))
				return
			}
			if g.role != "admin" {
				httpsrv.WriteHTTPError(w, httpsrv.ErrHTTP(http.StatusForbidden, "需要管理员权限"))
				return
			}
		case httpsrv.AuthUser:
			if g.role == "" {
				httpsrv.WriteHTTPError(w, httpsrv.ErrHTTP(http.StatusUnauthorized, "请先登录"))
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func offlineFetch(string) (string, error) { return "", javError("offline") }

func doRequest(mux *http.ServeMux, method, path, body string) *httptest.ResponseRecorder {
	var reader *strings.Reader
	if body == "" {
		reader = strings.NewReader("")
	} else {
		reader = strings.NewReader(body)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(method, path, reader))
	return rec
}

func TestRoutesMatchFrozenTable(t *testing.T) {
	expected := []struct {
		method string
		path   string
		auth   httpsrv.RouteAuth
	}{
		{"GET", "/api/discovery/javranking/schedule", httpsrv.AuthAdmin},
		{"PUT", "/api/discovery/javranking/schedule", httpsrv.AuthAdmin},
		{"POST", "/api/discovery/javranking/refresh", httpsrv.AuthUser},
		{"GET", "/api/discovery/plugins", httpsrv.AuthAdmin},
	}
	for _, item := range expected {
		auth, ok := frozenRouteAuth(item.method, item.path)
		if !ok {
			t.Fatalf("frozen table is missing %s %s", item.method, item.path)
		}
		if auth != item.auth {
			t.Fatalf("%s %s auth = %s want %s", item.method, item.path, auth, item.auth)
		}
	}
	state := &guardState{role: "admin"}
	service := New(Deps{DataDir: t.TempDir(), Guard: state.guard, FetchMarkdown: offlineFetch, FetchHTML: offlineFetch})
	trackServiceSync(t, service)
	mux := http.NewServeMux()
	service.RegisterRoutes(mux)
	if rec := doRequest(mux, "GET", "/api/discovery/javranking/schedule", ""); rec.Code != http.StatusOK {
		t.Fatalf("GET schedule = %d %s", rec.Code, rec.Body.String())
	}
	if rec := doRequest(mux, "GET", "/api/discovery/plugins", ""); rec.Code != http.StatusGone {
		t.Fatalf("GET plugins = %d %s", rec.Code, rec.Body.String())
	}
}

func TestScheduleEndpointsMatchPythonParity(t *testing.T) {
	dir := t.TempDir()
	state := &guardState{role: "admin"}
	schedulePath := dir + "/javranking-schedule.json"
	syncInstance := newTestSync(t, schedulePath, &fakeCache{}, func() float64 { return 1000 }, nil)
	syncInstance.Now = func() time.Time { return time.Date(2026, 12, 14, 4, 20, 0, 0, time.UTC) }
	service := New(Deps{
		DataDir:       dir,
		Guard:         state.guard,
		FetchMarkdown: offlineFetch,
		FetchHTML:     offlineFetch,
		Sync:          syncInstance,
	})
	trackServiceSync(t, service)
	mux := http.NewServeMux()
	service.RegisterRoutes(mux)

	// Fresh schedule: exact Python key order and falsy defaults.
	rec := doRequest(mux, "GET", "/api/discovery/javranking/schedule", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET schedule = %d", rec.Code)
	}
	wantDefault := `{"enabled":false,"cron":"20 4 * * 1","refreshing":false,"last_run_key":"","last_run_at":null,"last_result":"","last_failed":[],"next_run_at":null}`
	if rec.Body.String() != wantDefault {
		t.Fatalf("GET schedule body\n got=%s\nwant=%s", rec.Body.String(), wantDefault)
	}

	// Invalid cron is the frozen 400 Chinese message.
	rec = doRequest(mux, "PUT", "/api/discovery/javranking/schedule", `{"enabled": true, "cron": "not a cron"}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Cron 表达式无效，请使用标准五段格式，例如：20 4 * * 1") {
		t.Fatalf("PUT invalid cron = %d %s", rec.Code, rec.Body.String())
	}

	// Valid write persists the Python-identical pretty JSON and returns next_run_at.
	rec = doRequest(mux, "PUT", "/api/discovery/javranking/schedule", `{"enabled": true, "cron": "20 4 * * 1"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT valid = %d %s", rec.Code, rec.Body.String())
	}
	var settings map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &settings); err != nil {
		t.Fatalf("decode settings: %v", err)
	}
	if settings["enabled"] != true || settings["cron"] != "20 4 * * 1" {
		t.Fatalf("settings = %v", settings)
	}
	if settings["next_run_at"] != "2026-12-21T04:20+00:00" {
		t.Fatalf("next_run_at = %v", settings["next_run_at"])
	}
	fileData, err := readRaw(schedulePath)
	if err != nil {
		t.Fatalf("read schedule: %v", err)
	}
	if want := loadGolden(t).JSONFiles["schedule"]; fileData != want {
		t.Fatalf("schedule file\n got=%q\nwant=%q", fileData, want)
	}

	// Empty cron falls back to DEFAULT_CRON; whitespace-only is invalid.
	rec = doRequest(mux, "PUT", "/api/discovery/javranking/schedule", `{"enabled": true, "cron": ""}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"cron":"20 4 * * 1"`) {
		t.Fatalf("PUT empty cron = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(mux, "PUT", "/api/discovery/javranking/schedule", `{"enabled": true, "cron": "   "}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("PUT whitespace cron = %d %s", rec.Code, rec.Body.String())
	}

	// Pydantic-equivalent validation failures are 422.
	invalidBodies := []string{
		`{"cron": "20 4 * * 1"}`,
		`{"enabled": "maybe"}`,
		`{"enabled": null}`,
		`{"enabled": true, "cron": 123}`,
		`{"enabled": true, "cron": null}`,
		`{"enabled": true, "cron": "` + strings.Repeat("a", 121) + `"}`,
		`[]`,
		`not json`,
	}
	for _, body := range invalidBodies {
		rec = doRequest(mux, "PUT", "/api/discovery/javranking/schedule", body)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("PUT %q = %d want 422 (%s)", body, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "请求内容格式无效") {
			t.Fatalf("PUT %q detail = %s", body, rec.Body.String())
		}
	}
}

func TestRefreshEndpointAndRetiredPluginsRoute(t *testing.T) {
	dir := t.TempDir()
	state := &guardState{role: "admin"}
	fake := &fakeCache{started: make(chan struct{}, 1), block: make(chan struct{})}
	service := New(Deps{DataDir: dir, Guard: state.guard, FetchMarkdown: offlineFetch, FetchHTML: offlineFetch})
	service.Sync = newTestSync(t, dir+"/javranking-schedule.json", fake, func() float64 { return 1000 }, nil)
	// test cleanup waits for any async refresh before t.TempDir() is removed;
	// the operator refresh below starts a second run that must also finish.
	trackServiceSync(t, service)
	mux := http.NewServeMux()
	service.RegisterRoutes(mux)

	rec := doRequest(mux, "POST", "/api/discovery/javranking/refresh", "")
	if rec.Code != http.StatusAccepted || rec.Body.String() != `{"refreshing":true,"started":true}` {
		t.Fatalf("refresh = %d %s", rec.Code, rec.Body.String())
	}
	<-fake.started
	rec = doRequest(mux, "POST", "/api/discovery/javranking/refresh", "")
	if rec.Code != http.StatusAccepted || rec.Body.String() != `{"refreshing":true,"started":false}` {
		t.Fatalf("second refresh = %d %s", rec.Code, rec.Body.String())
	}
	close(fake.block)
	if service.Sync.Wait(3*time.Second) == nil {
		t.Fatal("refresh never finished")
	}

	// GET /api/discovery/plugins is retired: 410 with the Sakura detail/header.
	rec = doRequest(mux, "GET", "/api/discovery/plugins", "")
	if rec.Code != http.StatusGone {
		t.Fatalf("plugins status = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != `{"detail":"Sakura 插件功能已下线"}` {
		t.Fatalf("plugins body = %s", rec.Body.String())
	}
	if rec.Header().Get("X-JavSP-Retired") != "sakura" {
		t.Fatalf("plugins missing retirement header: %v", rec.Header())
	}
	if rec.Header().Get("X-JavSP-Stub") != "" {
		t.Fatalf("plugins still carries the stub header")
	}

	// The frozen auth levels run before the handlers.
	state.role = "operator"
	if rec := doRequest(mux, "GET", "/api/discovery/plugins", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("operator plugins status = %d", rec.Code)
	}
	if rec := doRequest(mux, "GET", "/api/discovery/javranking/schedule", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("operator schedule GET status = %d", rec.Code)
	}
	if rec := doRequest(mux, "POST", "/api/discovery/javranking/refresh", ""); rec.Code != http.StatusAccepted || rec.Body.String() != `{"refreshing":true,"started":true}` {
		t.Fatalf("operator refresh = %d %s", rec.Code, rec.Body.String())
	}
	if service.Sync.Wait(3*time.Second) == nil {
		t.Fatal("operator refresh never finished")
	}
	// The second async run has already persisted its summary before the test
	// body ends, so nothing writes into dir during t.TempDir() cleanup.
	if schedule, err := readRaw(dir + "/javranking-schedule.json"); err != nil ||
		!strings.Contains(schedule, "last_result") || !strings.Contains(schedule, "已刷新 4/4") {
		t.Fatalf("schedule after operator refresh = %q err=%v", schedule, err)
	}
	state.role = ""
	if rec := doRequest(mux, "GET", "/api/discovery/javranking/schedule", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous schedule status = %d", rec.Code)
	}
	if rec := doRequest(mux, "POST", "/api/discovery/javranking/refresh", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous refresh status = %d", rec.Code)
	}
	if rec := doRequest(mux, "GET", "/api/discovery/plugins", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous plugins status = %d", rec.Code)
	}
}

func TestUnwiredGuardDeniesAllRoutes(t *testing.T) {
	service := New(Deps{DataDir: t.TempDir(), FetchMarkdown: offlineFetch, FetchHTML: offlineFetch})
	trackServiceSync(t, service)
	mux := http.NewServeMux()
	service.RegisterRoutes(mux)
	for _, item := range []struct{ method, path, body string }{
		{"GET", "/api/discovery/javranking/schedule", ""},
		{"PUT", "/api/discovery/javranking/schedule", `{"enabled": true, "cron": "20 4 * * 1"}`},
		{"POST", "/api/discovery/javranking/refresh", ""},
		{"GET", "/api/discovery/plugins", ""},
	} {
		rec := doRequest(mux, item.method, item.path, item.body)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("unwired %s %s = %d", item.method, item.path, rec.Code)
		}
	}
}

func TestRegisterRoutesAttachesProviderAndJoinsRankingReads(t *testing.T) {
	setMonthlyMin(t, 1)
	setMinItems(t, map[string]int{"dmm_weekly": 1, "weekly_hot": 1, "javlibrary": 1})
	dir := t.TempDir()
	coverURL := "https://static.javranking.cc/video/cover/12.webp"
	cachePath := dir + "/rankings-cache.json"
	cache := discovery.NewRankingCache(cachePath, nil)
	cache.Clock = func() float64 { return 10000 }
	cache.TTL = 3600
	index := monthIndexMarkdown([]string{"2026-11"})
	fetchMD := func(url string) (string, error) {
		switch {
		case strings.HasSuffix(url, "index.md"):
			return index, nil
		case strings.HasSuffix(url, "dmm-weekly.md"):
			return markdown("dmm-weekly", [][4]string{{"1", "ABC-001", "First", "12"}}, "榜单"), nil
		case strings.HasSuffix(url, "dmm-monthly-2026-11.md"):
			return markdown("dmm-monthly-2026-11", [][4]string{{"1", "MON-001", "First", "11"}}, "榜单"), nil
		}
		return "", javError("unexpected url " + url)
	}
	fetchHTML := func(url string) (string, error) {
		if strings.HasSuffix(url, ".md") {
			return "", javError("html fetcher got markdown url " + url)
		}
		if strings.Contains(url, "/videos/") {
			return detailHTML("AAA-001", ""), nil
		}
		return boardPageHTML(map[string]string{"ABC-001": coverURL}), nil
	}
	state := &guardState{role: "admin"}
	mux := http.NewServeMux()
	service := RegisterRoutes(mux, Deps{
		DataDir:          dir,
		Guard:            state.guard,
		Rankings:         cache,
		FetchMarkdown:    fetchMD,
		FetchHTML:        fetchHTML,
		MonthsFetch:      fetchMD,
		AwardedCachePath: dir + "/javranking-awarded.json",
		MonthsPath:       dir + "/javranking-months.json",
		SchedulePath:     dir + "/javranking-schedule.json",
		Sleep:            noSleep,
	})
	if service == nil || service.Provider == nil {
		t.Fatal("RegisterRoutes did not build the provider")
	}
	trackServiceSync(t, service)

	sources := cache.Sources()
	if len(sources) != len(discovery.SourceInfos)+5 {
		t.Fatalf("sources = %d want %d", len(sources), len(discovery.SourceInfos)+5)
	}
	byID := map[string]map[string]any{}
	for _, info := range sources {
		byID[info["id"].(string)] = info
	}
	for _, board := range Boards {
		info, ok := byID[SourceID(board)]
		if !ok {
			t.Fatalf("missing source %s", SourceID(board))
		}
		periods, _ := info["periods"].([]string)
		if !equalStrings(periods, []string{"all"}) || info["default_period"] != "all" {
			t.Fatalf("source %s = %v", SourceID(board), info)
		}
	}
	monthly, ok := byID[MonthlySource]
	if !ok {
		t.Fatal("missing monthly source")
	}
	periods, _ := monthly["periods"].([]string)
	if !equalStrings(periods, []string{"2026-11"}) || monthly["default_period"] != "2026-11" {
		t.Fatalf("monthly source = %v", monthly)
	}

	chart, err := cache.Get("javranking_dmm_weekly", strPtr("all"), false)
	if err != nil {
		t.Fatalf("Get weekly: %v", err)
	}
	if chart["source_url"] != Base+"dmm-weekly/" {
		t.Fatalf("weekly source_url = %v", chart["source_url"])
	}
	items, _ := chart["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("weekly items = %v", items)
	}
	row, _ := items[0].(map[string]any)
	if row["code"] != "ABC-001" || row["rank"] != 1 || row["cover"] != coverURL {
		t.Fatalf("weekly row = %v", row)
	}
	if row["source"] != "javranking_dmm_weekly" {
		t.Fatalf("weekly row source = %v", row["source"])
	}

	monthChart, err := cache.Get(MonthlySource, nil, false)
	if err != nil {
		t.Fatalf("Get monthly: %v", err)
	}
	if monthChart["period"] != "2026-11" || monthChart["source_url"] != Base+"dmm-monthly-2026-11/" {
		t.Fatalf("monthly chart = %v / %v", monthChart["period"], monthChart["source_url"])
	}
	if rows := chartRows(t, monthChart); len(rows) != 1 || rows[0] != [2]string{"1", "MON-001"} {
		t.Fatalf("monthly rows = %v", rows)
	}
	if _, err := cache.Get("javranking_dmm_weekly", strPtr("weekly"), false); err == nil || !discovery.IsSelectionError(err) {
		t.Fatalf("unknown period err = %v", err)
	}
	stored := storedMap(t, cachePath)
	if _, ok := stored["javranking_dmm_weekly:all"]; !ok {
		t.Fatalf("shared cache missing weekly entry: %v", stored)
	}
	if _, ok := stored["javranking_dmm_monthly:2026-11"]; !ok {
		t.Fatalf("shared cache missing monthly entry: %v", stored)
	}
}

func TestMinimalWiringProviderAttachAndRetiredRoute(t *testing.T) {
	dir := t.TempDir()
	cache := discovery.NewRankingCache(dir+"/rankings-cache.json", nil)
	state := &guardState{role: "admin"}
	// New() attaches the provider without mounting the javranking schedule
	// routes, so verif's existing three registrations can stay untouched.
	service := New(Deps{
		DataDir:       dir,
		Guard:         state.guard,
		Rankings:      cache,
		FetchMarkdown: offlineFetch,
		FetchHTML:     offlineFetch,
		MonthsFetch:   offlineFetch,
		Sleep:         noSleep,
	})
	trackServiceSync(t, service)
	mux := http.NewServeMux()
	// Simulate verif's already-registered javranking schedule pattern.
	mux.Handle("GET /api/discovery/javranking/schedule", state.guard("GET", "/api/discovery/javranking/schedule", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpsrv.WriteJSON(w, http.StatusOK, map[string]any{"owner": "verif"})
	})))
	var panicked any
	func() {
		defer func() { panicked = recover() }()
		service.RegisterRetiredRoutes(mux)
	}()
	if panicked != nil {
		t.Fatalf("RegisterRetiredRoutes panicked: %v", panicked)
	}
	rec := doRequest(mux, "GET", "/api/discovery/javranking/schedule", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "verif") {
		t.Fatalf("verif schedule route clobbered: %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(mux, "GET", "/api/discovery/plugins", "")
	if rec.Code != http.StatusGone || rec.Body.String() != `{"detail":"Sakura 插件功能已下线"}` {
		t.Fatalf("plugins = %d %s", rec.Code, rec.Body.String())
	}
	var hasWeekly bool
	for _, info := range cache.Sources() {
		if info["id"] == "javranking_dmm_weekly" {
			hasWeekly = true
		}
	}
	if !hasWeekly {
		t.Fatal("New(Deps{Rankings}) did not attach the provider")
	}
	before := len(cache.Sources())
	service.AttachRankings(cache)
	if len(cache.Sources()) != before {
		t.Fatalf("AttachRankings duplicated the provider: %d -> %d", before, len(cache.Sources()))
	}
}

func TestRegisterRoutesComposesWithExistingVerifRegistrations(t *testing.T) {
	dir := t.TempDir()
	cache := discovery.NewRankingCache(dir+"/rankings-cache.json", nil)
	state := &guardState{role: "admin"}
	mux := http.NewServeMux()
	verifHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpsrv.WriteJSON(w, http.StatusOK, map[string]any{"owner": "verif"})
	})
	// Simulate verif.RegisterRoutes having mounted its three javranking routes.
	mux.Handle("GET /api/discovery/javranking/schedule", state.guard("GET", "/api/discovery/javranking/schedule", verifHandler))
	mux.Handle("PUT /api/discovery/javranking/schedule", state.guard("PUT", "/api/discovery/javranking/schedule", verifHandler))
	mux.Handle("POST /api/discovery/javranking/refresh", state.guard("POST", "/api/discovery/javranking/refresh", verifHandler))

	var panicked any
	var service *Service
	func() {
		defer func() { panicked = recover() }()
		service = RegisterRoutes(mux, Deps{
			DataDir:       dir,
			Guard:         state.guard,
			Rankings:      cache,
			FetchMarkdown: offlineFetch,
			FetchHTML:     offlineFetch,
			MonthsFetch:   offlineFetch,
			Sleep:         noSleep,
		})
	}()
	if panicked != nil {
		t.Fatalf("RegisterRoutes panicked with verif routes present: %v", panicked)
	}
	if service == nil {
		t.Fatal("RegisterRoutes returned nil")
	}
	trackServiceSync(t, service)
	// Existing verif handlers keep ownership of the three javranking routes.
	for _, item := range []struct{ method, path string }{{"GET", "/api/discovery/javranking/schedule"}, {"PUT", "/api/discovery/javranking/schedule"}, {"POST", "/api/discovery/javranking/refresh"}} {
		rec := doRequest(mux, item.method, item.path, "")
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "verif") {
			t.Fatalf("%s %s = %d %s", item.method, item.path, rec.Code, rec.Body.String())
		}
	}
	// The retired plugins route still joins the mux and answers 410.
	rec := doRequest(mux, "GET", "/api/discovery/plugins", "")
	if rec.Code != http.StatusGone || rec.Body.String() != `{"detail":"Sakura 插件功能已下线"}` {
		t.Fatalf("plugins = %d %s", rec.Code, rec.Body.String())
	}
	// The provider is attached even though the three patterns were skipped.
	var hasWeekly bool
	for _, info := range cache.Sources() {
		if info["id"] == "javranking_dmm_weekly" {
			hasWeekly = true
		}
	}
	if !hasWeekly {
		t.Fatal("provider not attached when patterns were already registered")
	}
	// Calling RegisterRoutes twice stays a no-op instead of panicking.
	service.RegisterRoutes(mux)
	service.RegisterRoutes(mux)
}
