package mediaservers

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type mediaRequest struct {
	Method      string
	Path        string
	RawPath     string
	RawQuery    string
	Header      http.Header
	Body        []byte
	ContentType string
}

type mediaHandler func(w http.ResponseWriter, r *http.Request)

type fakeMedia struct {
	mu       sync.Mutex
	server   *httptest.Server
	handlers map[string]mediaHandler
	requests []mediaRequest
}

func newFakeMedia(t *testing.T) *fakeMedia {
	t.Helper()
	fake := &fakeMedia{handlers: map[string]mediaHandler{}}
	fake.server = httptest.NewServer(http.HandlerFunc(fake.serve))
	t.Cleanup(fake.server.Close)
	return fake
}

func (f *fakeMedia) URL() string { return f.server.URL }

func (f *fakeMedia) set(methodPath string, handler mediaHandler) {
	f.mu.Lock()
	f.handlers[methodPath] = handler
	f.mu.Unlock()
}

func (f *fakeMedia) json(methodPath string, status int, payload string) {
	f.set(methodPath, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, payload)
	})
}

func (f *fakeMedia) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	recorded := mediaRequest{
		Method:      r.Method,
		Path:        r.URL.Path,
		RawPath:     r.URL.EscapedPath(),
		RawQuery:    r.URL.RawQuery,
		Header:      r.Header.Clone(),
		Body:        body,
		ContentType: r.Header.Get("Content-Type"),
	}
	f.mu.Lock()
	f.requests = append(f.requests, recorded)
	handler := f.handlers[r.Method+" "+r.URL.Path]
	f.mu.Unlock()
	if handler == nil {
		http.NotFound(w, r)
		return
	}
	handler(w, r)
}

func (f *fakeMedia) calls() []mediaRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]mediaRequest, len(f.requests))
	copy(out, f.requests)
	return out
}

func (f *fakeMedia) resetCalls() {
	f.mu.Lock()
	f.requests = nil
	f.mu.Unlock()
}

func testZeroBool() *bool {
	value := false
	return &value
}

func defaultLibraries() string {
	return `{"Items":[
		{"ItemId":"lib1","Name":"Movies","Locations":["/media/movies"]},
		{"Id":"lib2","CollectionType":"tv","Path":"/media/tv"}
	]}`
}

func TestClientListLibrariesParsingAndHeaders(t *testing.T) {
	fake := newFakeMedia(t)
	fake.json("GET /Library/VirtualFolders", 200, `{"Items":[
		{"ItemId":"lib1","Name":"Movies","Locations":["/media/movies"]},
		{"Id":"lib2","CollectionType":"tv","Path":"/media/tv"},
		{"Name":"NoId"},
		"bad",
		{"ItemId":"lib4","Name":"Empty"}
	]}`)
	client := &Client{IsDocker: testZeroBool()}
	server := Server{ID: "s1", Name: "Emby", Type: "emby", URL: fake.URL() + "/", APIKey: "  key-1  "}
	// The API key is trimmed by the client like media._headers.
	libraries, err := client.ListLibraries(context.Background(), server)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(libraries) != 4 {
		t.Fatalf("libraries %+v", libraries)
	}
	if libraries[0].ID != "lib1" || libraries[0].Name != "Movies" || len(libraries[0].Locations) != 1 || libraries[0].Locations[0] != "/media/movies" {
		t.Fatalf("lib1 %+v", libraries[0])
	}
	if libraries[1].ID != "lib2" || libraries[1].Name != "tv" || libraries[1].Locations[0] != "/media/tv" {
		t.Fatalf("lib2 %+v", libraries[1])
	}
	if libraries[2].ID != "NoId" || libraries[2].Name != "NoId" || len(libraries[2].Locations) != 0 {
		t.Fatalf("no id %+v", libraries[2])
	}
	if libraries[3].ID != "lib4" || libraries[3].Name != "Empty" || len(libraries[3].Locations) != 0 {
		t.Fatalf("lib4 %+v", libraries[3])
	}
	calls := fake.calls()
	if len(calls) != 1 || calls[0].Path != "/Library/VirtualFolders" || calls[0].Method != http.MethodGet || calls[0].RawQuery != "" {
		t.Fatalf("calls %+v", calls)
	}
	headers := calls[0].Header
	if headers.Get("Accept") != "application/json" || headers.Get("X-Emby-Token") != "key-1" || headers.Get("Authorization") != "" {
		t.Fatalf("headers %+v", headers)
	}

	// Jellyfin adds the MediaBrowser Authorization header and strips quotes.
	fake.resetCalls()
	if _, err := client.ListLibraries(context.Background(), Server{Type: "jellyfin", URL: fake.URL(), APIKey: `k"1`}); err != nil {
		t.Fatalf("jellyfin list: %v", err)
	}
	calls = fake.calls()
	wantAuth := `MediaBrowser Client="JavSP Web", Device="Server", DeviceId="javsp-web", Version="1.0", Token="k1"`
	if calls[0].Header.Get("Authorization") != wantAuth || calls[0].Header.Get("X-Emby-Token") != `k"1` {
		t.Fatalf("jellyfin headers %+v", calls[0].Header)
	}

	// No key: no token headers.
	fake.resetCalls()
	if _, err := client.ListLibraries(context.Background(), Server{Type: "emby", URL: fake.URL()}); err != nil {
		t.Fatalf("no key list: %v", err)
	}
	calls = fake.calls()
	if calls[0].Header.Get("X-Emby-Token") != "" || calls[0].Header.Get("Authorization") != "" {
		t.Fatalf("no key headers %+v", calls[0].Header)
	}
}

func TestListLibrariesJellyfinFallbackAndErrors(t *testing.T) {
	fake := newFakeMedia(t)
	fake.json("GET /Library/VirtualFolders", 401, `{"err":"auth"}`)
	fake.json("GET /Library/MediaFolders", 200, `[{"ItemId":"m1","Name":"Jelly","Locations":["/jelly"]}]`)
	client := &Client{IsDocker: testZeroBool()}
	libraries, err := client.ListLibraries(context.Background(), Server{Type: "jellyfin", URL: fake.URL(), APIKey: "k"})
	if err != nil {
		t.Fatalf("fallback: %v", err)
	}
	if len(libraries) != 1 || libraries[0].ID != "m1" || libraries[0].Name != "Jelly" {
		t.Fatalf("fallback libraries %+v", libraries)
	}
	calls := fake.calls()
	if len(calls) != 2 || calls[1].Path != "/Library/MediaFolders" || calls[1].RawQuery != "" {
		t.Fatalf("fallback calls %+v", calls)
	}

	// Emby never falls back on 401.
	fake.resetCalls()
	_, err = client.ListLibraries(context.Background(), Server{Type: "emby", URL: fake.URL(), APIKey: "k"})
	if err == nil || ConnectionError(err) != "HTTP 401：认证未通过，请确认密钥属于当前服务器且未被撤销" {
		t.Fatalf("emby 401 err %v", err)
	}

	// 403 fallback only for jellyfin; 500 does not fall back.
	fake.json("GET /Library/VirtualFolders", 403, `{}`)
	if _, err := client.ListLibraries(context.Background(), Server{Type: "jellyfin", URL: fake.URL()}); err != nil {
		t.Fatalf("403 jellyfin fallback: %v", err)
	}
	fake.json("GET /Library/VirtualFolders", 500, `{}`)
	fake.resetCalls()
	_, err = client.ListLibraries(context.Background(), Server{Type: "jellyfin", URL: fake.URL()})
	if err == nil || ConnectionError(err) != "HTTP 500：请检查服务地址与权限" {
		t.Fatalf("500 err %v", err)
	}
	if len(fake.calls()) != 1 {
		t.Fatalf("500 must not fall back: %+v", fake.calls())
	}

	// Top-level list, empty object and invalid JSON.
	fake.json("GET /Library/VirtualFolders", 200, `[{"ItemId":"a","Name":"A"}]`)
	libraries, err = client.ListLibraries(context.Background(), Server{Type: "emby", URL: fake.URL()})
	if err != nil || len(libraries) != 1 || libraries[0].ID != "a" {
		t.Fatalf("top-level list %+v err %v", libraries, err)
	}
	fake.json("GET /Library/VirtualFolders", 200, `{}`)
	libraries, err = client.ListLibraries(context.Background(), Server{Type: "emby", URL: fake.URL()})
	if err != nil || len(libraries) != 0 {
		t.Fatalf("empty object %+v err %v", libraries, err)
	}
	fake.json("GET /Library/VirtualFolders", 200, `not json`)
	_, err = client.ListLibraries(context.Background(), Server{Type: "emby", URL: fake.URL()})
	if err == nil || ConnectionError(err) != "无法读取媒体服务器，请检查地址、网络及返回数据" {
		t.Fatalf("invalid json err %v", err)
	}
	fake.json("GET /Library/VirtualFolders", 200, `{"Items":null}`)
	if _, err := client.ListLibraries(context.Background(), Server{Type: "emby", URL: fake.URL()}); err == nil {
		t.Fatal("Items null must fail")
	}
}

func TestSyncRequestsAndErrors(t *testing.T) {
	fake := newFakeMedia(t)
	fake.set("POST /Library/Refresh", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "")
	})
	client := &Client{IsDocker: testZeroBool()}
	server := Server{ID: "s1", Name: "Emby", Type: "emby", URL: fake.URL(), APIKey: "k", Libraries: []string{"lib1", "lib2"}}
	if err := client.Sync(context.Background(), server); err != nil {
		t.Fatalf("sync: %v", err)
	}
	calls := fake.calls()
	if len(calls) != 2 {
		t.Fatalf("sync calls %+v", calls)
	}
	if calls[0].Method != http.MethodPost || calls[0].Path != "/Library/Refresh" || calls[0].RawQuery != "LibraryId=lib1" ||
		calls[1].RawQuery != "LibraryId=lib2" {
		t.Fatalf("sync params %+v", calls)
	}
	if calls[0].Header.Get("X-Emby-Token") != "k" {
		t.Fatalf("sync headers %+v", calls[0].Header)
	}
	if len(calls[0].Body) != 0 {
		t.Fatalf("sync body %q", calls[0].Body)
	}

	// Empty/blank libraries -> one refresh without a LibraryId.
	fake.resetCalls()
	server.Libraries = []string{" ", ""}
	if err := client.Sync(context.Background(), server); err != nil {
		t.Fatalf("sync default: %v", err)
	}
	calls = fake.calls()
	if len(calls) != 1 || calls[0].RawQuery != "" {
		t.Fatalf("sync default calls %+v", calls)
	}

	// HTTP failure stops immediately and maps to ConnectionError.
	fake.json("POST /Library/Refresh", 500, `{}`)
	fake.resetCalls()
	server.Libraries = []string{"lib1", "lib2"}
	err := client.Sync(context.Background(), server)
	if err == nil || ConnectionError(err) != "HTTP 500：请检查服务地址与权限" {
		t.Fatalf("sync error %v", err)
	}
	if len(fake.calls()) != 1 {
		t.Fatalf("sync should stop on error: %+v", fake.calls())
	}
}

func TestServiceURLDockerGate(t *testing.T) {
	gateway := func() string { return "172.17.0.1" }
	client := &Client{IsDocker: func() *bool { v := true; return &v }(), DockerHostGateway: gateway}
	cases := map[string]string{
		"http://127.0.0.1:8096/emby":    "http://172.17.0.1:8096/emby",
		"http://localhost:8096/":        "http://172.17.0.1:8096",
		"http://[::1]:8096":             "http://172.17.0.1:8096",
		"http://192.168.1.10:8096":      "http://192.168.1.10:8096",
		"https://emby.example.com/base": "https://emby.example.com/base",
		"http://127.0.0.1:8096/?a=1":    "http://172.17.0.1:8096/?a=1",
	}
	for input, want := range cases {
		got := client.ServiceURL(Server{URL: input})
		if got != want {
			t.Fatalf("ServiceURL(%q) = %q want %q", input, got, want)
		}
	}
	// Probe path (no injected DockerHostGateway): the runner's own
	// /proc/net/route decides the bridge gateway, so stub the probe. A CI runner
	// usually has a default route (e.g. 10.1.0.1) and must still resolve to the
	// Docker host alias when no gateway can be read.
	probe := dockerGatewayProbe
	t.Cleanup(func() { dockerGatewayProbe = probe })
	dockerGatewayProbe = func() string { return "" }
	fallback := &Client{IsDocker: func() *bool { v := true; return &v }()}
	if got := fallback.ServiceURL(Server{URL: "http://localhost:8096"}); got != "http://host.docker.internal:8096" {
		t.Fatalf("fallback gateway %q", got)
	}
	dockerGatewayProbe = func() string { return "172.17.0.1" }
	if got := fallback.ServiceURL(Server{URL: "http://127.0.0.1:8096/emby"}); got != "http://172.17.0.1:8096/emby" {
		t.Fatalf("probed gateway %q", got)
	}
	plain := &Client{IsDocker: testZeroBool()}
	if got := plain.ServiceURL(Server{URL: "http://127.0.0.1:8096/"}); got != "http://127.0.0.1:8096" {
		t.Fatalf("outside docker %q", got)
	}
}

// TestParseDockerHostGateway pins the /proc/net/route semantics against
// media._docker_host_gateway: the first default route's little-endian hex
// gateway, or empty when there is none.
func TestParseDockerHostGateway(t *testing.T) {
	cases := []struct {
		name   string
		routes string
		want   string
	}{
		{
			name: "github runner default route",
			routes: "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n" +
				"eth0\t00000000\t0100010A\t0003\t0\t0\t0\t00000000\t0\t0\t0\n" +
				"eth0\t0001A8C0\t00000000\t0001\t0\t0\t0\t00FFFFFF\t0\t0\t0\n",
			want: "10.1.0.1",
		},
		{
			name: "docker bridge default route",
			routes: "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n" +
				"eth0\t00000000\t010011AC\t0003\t0\t0\t0\t00000000\t0\t0\t0\n",
			want: "172.17.0.1",
		},
		{
			name: "no default route",
			routes: "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n" +
				"eth0\t0001A8C0\t00000000\t0001\t0\t0\t0\t00FFFFFF\t0\t0\t0\n",
			want: "",
		},
		{
			name:   "header only",
			routes: "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n",
			want:   "",
		},
	}
	for _, tc := range cases {
		if got := parseDockerHostGateway(tc.routes); got != tc.want {
			t.Errorf("%s: parseDockerHostGateway = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// ---------------------------------------------------------------------------
// route handlers
// ---------------------------------------------------------------------------

type mediaTestApp struct {
	t       *testing.T
	service *Service
	mux     *http.ServeMux
	dataDir string
	mu      sync.Mutex
	guards  []string
}

func newMediaTestApp(t *testing.T, deps Deps) *mediaTestApp {
	t.Helper()
	app := &mediaTestApp{t: t, dataDir: deps.DataDir}
	app.mux = http.NewServeMux()
	deps.IsDocker = testZeroBool()
	if deps.Guard == nil {
		deps.Guard = func(method, path string, next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				app.mu.Lock()
				app.guards = append(app.guards, method+" "+path)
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

func (a *mediaTestApp) do(method, path, body string) *httptest.ResponseRecorder {
	a.t.Helper()
	rec := httptest.NewRecorder()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	a.mux.ServeHTTP(rec, req)
	return rec
}

func decodeMediaJSON(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %s: %v", rec.Body.String(), err)
	}
	return out
}

func expectMediaStatus(t *testing.T, rec *httptest.ResponseRecorder, status int, contains string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status %d want %d body=%s", rec.Code, status, rec.Body.String())
	}
	if contains != "" && !strings.Contains(rec.Body.String(), contains) {
		t.Fatalf("body %s missing %q", rec.Body.String(), contains)
	}
}

func TestMediaServerHandlersCRUD(t *testing.T) {
	fake := newFakeMedia(t)
	fake.json("GET /Library/VirtualFolders", 200, defaultLibraries())
	dir := t.TempDir()
	app := newMediaTestApp(t, Deps{DataDir: dir, UUID: func() string { return "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" }})

	rec := app.do("GET", "/api/media-servers", "")
	expectMediaStatus(t, rec, 200, "")
	if rec.Body.String() != "[]" {
		t.Fatalf("empty list %s", rec.Body.String())
	}

	body := `{"name":" Home ","type":"emby","url":"` + fake.URL() + `/","external_url":" https://m.example.com/web/ ","api_key":"  secret-key  ","auto_scan":true,"auto_scan_delay":30,"libraries":[" lib1 "," lib2 ","  "]}`
	rec = app.do("POST", "/api/media-servers", body)
	expectMediaStatus(t, rec, 200, "")
	wantCreate := `{"id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","name":"Home","type":"emby","url":"` + fake.URL() + `","external_url":"https://m.example.com/web","api_key_set":true,"auto_scan":true,"auto_scan_delay":30,"libraries":["lib1","lib2"]}`
	if rec.Body.String() != wantCreate {
		t.Fatalf("create response\n%s\nwant\n%s", rec.Body.String(), wantCreate)
	}
	if strings.Contains(rec.Body.String(), "secret-key") {
		t.Fatal("api key leaked")
	}
	stored, err := os.ReadFile(filepath.Join(dir, "media-servers.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(stored), "{\n  \"servers\": [\n    {\n      \"id\": \"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\",") {
		t.Fatalf("stored file order %s", stored)
	}
	if !strings.Contains(string(stored), `"api_key": "secret-key"`) {
		t.Fatalf("stored api key missing %s", stored)
	}
	// The list request used the trimmed api key.
	calls := fake.calls()
	if calls[len(calls)-1].Header.Get("X-Emby-Token") != "secret-key" {
		t.Fatalf("validation header %+v", calls[len(calls)-1].Header)
	}

	rec = app.do("GET", "/api/media-servers", "")
	expectMediaStatus(t, rec, 200, "")
	if rec.Body.String() != "["+wantCreate+"]" {
		t.Fatalf("list response %s", rec.Body.String())
	}

	// Validation failures.
	rec = app.do("POST", "/api/media-servers", `{"name":"NoLib","url":"`+fake.URL()+`"}`)
	expectMediaStatus(t, rec, 400, "请选择要管理的媒体库")
	rec = app.do("POST", "/api/media-servers", `{"name":"BadLib","url":"`+fake.URL()+`","libraries":["missing"]}`)
	expectMediaStatus(t, rec, 400, "选择的媒体库不存在或已失效，请重新读取")
	fake.json("GET /Library/VirtualFolders", 500, `{}`)
	rec = app.do("POST", "/api/media-servers", `{"name":"Down","url":"`+fake.URL()+`","libraries":["lib1"]}`)
	expectMediaStatus(t, rec, 400, "媒体服务器连接失败: HTTP 500：请检查服务地址与权限")
	fake.json("GET /Library/VirtualFolders", 200, defaultLibraries())
	rec = app.do("POST", "/api/media-servers", `{"url":"`+fake.URL()+`"}`)
	expectMediaStatus(t, rec, 422, "请求内容格式无效")
	rec = app.do("POST", "/api/media-servers", `{"name":"X","type":"plex","url":"`+fake.URL()+`"}`)
	expectMediaStatus(t, rec, 422, "请求内容格式无效")
	rec = app.do("POST", "/api/media-servers", `{"name":"X","url":"`+fake.URL()+`","auto_scan_delay":86401}`)
	expectMediaStatus(t, rec, 422, "请求内容格式无效")
	rec = app.do("POST", "/api/media-servers", `{"name":"X","url":"`+fake.URL()+`","api_key":123}`)
	expectMediaStatus(t, rec, 422, "请求内容格式无效")

	// Update missing server.
	rec = app.do("PUT", "/api/media-servers/missing", `{"name":"X","url":"`+fake.URL()+`","libraries":["lib1"]}`)
	expectMediaStatus(t, rec, 404, "媒体服务器不存在")

	// Update keeps the stored api key when the body omits it.
	fake.resetCalls()
	rec = app.do("PUT", "/api/media-servers/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", `{"name":"Renamed","type":"jellyfin","url":"`+fake.URL()+`","external_url":"","auto_scan":false,"auto_scan_delay":0,"libraries":["lib1"]}`)
	expectMediaStatus(t, rec, 200, "")
	updated := decodeMediaJSON(t, rec)
	if updated["name"] != "Renamed" || updated["type"] != "jellyfin" || updated["api_key_set"] != true || updated["external_url"] != "" {
		t.Fatalf("updated %v", updated)
	}
	calls = fake.calls()
	if calls[len(calls)-1].Header.Get("X-Emby-Token") != "secret-key" {
		t.Fatalf("update kept key header %+v", calls[len(calls)-1].Header)
	}

	// Whitespace api_key clears the stored key.
	fake.resetCalls()
	rec = app.do("PUT", "/api/media-servers/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", `{"name":"Cleared","type":"emby","url":"`+fake.URL()+`","api_key":"   ","libraries":["lib1"]}`)
	expectMediaStatus(t, rec, 200, "")
	cleared := decodeMediaJSON(t, rec)
	if cleared["api_key_set"] != false {
		t.Fatalf("cleared %v", cleared)
	}
	calls = fake.calls()
	if calls[len(calls)-1].Header.Get("X-Emby-Token") != "" {
		t.Fatalf("cleared key still sent: %+v", calls[len(calls)-1].Header)
	}

	// Delete.
	rec = app.do("DELETE", "/api/media-servers/missing", "")
	expectMediaStatus(t, rec, 404, "媒体服务器不存在")
	rec = app.do("DELETE", "/api/media-servers/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "")
	expectMediaStatus(t, rec, 200, "")
	if rec.Body.String() != `{"ok":true}` {
		t.Fatalf("delete %s", rec.Body.String())
	}
	rec = app.do("GET", "/api/media-servers", "")
	if rec.Body.String() != "[]" {
		t.Fatalf("after delete %s", rec.Body.String())
	}
}

func TestMediaServerSyncAndProbeHandlers(t *testing.T) {
	fake := newFakeMedia(t)
	fake.json("GET /Library/VirtualFolders", 200, defaultLibraries())
	fake.set("POST /Library/Refresh", func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "") })
	dir := t.TempDir()
	app := newMediaTestApp(t, Deps{DataDir: dir})
	server := Server{ID: "srv1", Name: "Living Room", Type: "emby", URL: fake.URL(), APIKey: "key-1", Libraries: []string{"lib1"}}
	if err := app.service.store.SaveMediaServers([]Server{server}); err != nil {
		t.Fatal(err)
	}

	revBefore := app.service.MediaRevision()
	rec := app.do("POST", "/api/media-servers/srv1/sync", "")
	expectMediaStatus(t, rec, 200, "")
	want := `{"id":"srv1","name":"Living Room","ok":true,"message":"媒体库扫描已启动"}`
	if rec.Body.String() != want {
		t.Fatalf("sync response\n%s\nwant\n%s", rec.Body.String(), want)
	}
	revAfter := app.service.MediaRevision()
	if revAfter == revBefore {
		t.Fatalf("sync must clear catalog cache (rev %s -> %s)", revBefore, revAfter)
	}
	var refreshCall *mediaRequest
	for index := range fake.calls() {
		if fake.calls()[index].Path == "/Library/Refresh" {
			call := fake.calls()[index]
			refreshCall = &call
		}
	}
	if refreshCall == nil || refreshCall.RawQuery != "LibraryId=lib1" || refreshCall.Header.Get("X-Emby-Token") != "key-1" {
		t.Fatalf("refresh call %+v", refreshCall)
	}

	rec = app.do("POST", "/api/media-servers/missing/sync", "")
	expectMediaStatus(t, rec, 404, "媒体服务器不存在")

	fake.json("POST /Library/Refresh", 500, `{}`)
	rec = app.do("POST", "/api/media-servers/srv1/sync", "")
	expectMediaStatus(t, rec, 400, "媒体库同步失败: HTTP 500：请检查服务地址与权限")

	// Probe libraries (no server_id -> api key from body).
	fake.resetCalls()
	rec = app.do("POST", "/api/media-servers/libraries", `{"name":"Probe","url":"`+fake.URL()+`","api_key":" probe-key ","libraries":[]}`)
	expectMediaStatus(t, rec, 200, "")
	wantProbe := `{"libraries":[{"id":"lib1","name":"Movies","locations":["/media/movies"]},{"id":"lib2","name":"tv","locations":["/media/tv"]}]}`
	if rec.Body.String() != wantProbe {
		t.Fatalf("probe response\n%s\nwant\n%s", rec.Body.String(), wantProbe)
	}
	calls := fake.calls()
	if calls[len(calls)-1].Header.Get("X-Emby-Token") != "probe-key" {
		t.Fatalf("probe key header %+v", calls[len(calls)-1].Header)
	}

	// Probe with server_id inherits the stored api key.
	fake.resetCalls()
	rec = app.do("POST", "/api/media-servers/libraries", `{"server_id":"srv1","name":"Probe","url":"`+fake.URL()+`","libraries":[]}`)
	expectMediaStatus(t, rec, 200, "")
	calls = fake.calls()
	if calls[len(calls)-1].Header.Get("X-Emby-Token") != "key-1" {
		t.Fatalf("probe inherited key %+v", calls[len(calls)-1].Header)
	}

	// Probe connection failure.
	fake.json("GET /Library/VirtualFolders", 403, `{}`)
	rec = app.do("POST", "/api/media-servers/libraries", `{"name":"Probe","url":"`+fake.URL()+`"}`)
	expectMediaStatus(t, rec, 400, "媒体服务器连接失败: HTTP 403：密钥没有读取媒体库的权限")
	rec = app.do("POST", "/api/media-servers/libraries", `{"name":"Probe","url":"`+fake.URL()+`","libraries":"bad"}`)
	expectMediaStatus(t, rec, 422, "请求内容格式无效")
}

func TestMediaServerRouteRegistrationAndGuard(t *testing.T) {
	app := newMediaTestApp(t, Deps{DataDir: t.TempDir()})
	routes := []struct{ method, path string }{
		{"GET", "/api/media-servers"},
		{"POST", "/api/media-servers"},
		{"POST", "/api/media-servers/libraries"},
		{"DELETE", "/api/media-servers/s1"},
		{"PUT", "/api/media-servers/s1"},
		{"POST", "/api/media-servers/s1/sync"},
	}
	for _, route := range routes {
		rec := httptest.NewRecorder()
		app.mux.ServeHTTP(rec, httptest.NewRequest(route.method, route.path, strings.NewReader("{}")))
		if rec.Header().Get("X-Guard") == "" {
			t.Fatalf("%s %s not registered (status %d)", route.method, route.path, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	app.mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/media-servers/s1/sync", nil))
	if rec.Header().Get("X-Guard") != "POST /api/media-servers/{server_id}/sync" {
		t.Fatalf("guard pattern %q", rec.Header().Get("X-Guard"))
	}

	unwired := New(Deps{DataDir: t.TempDir()})
	mux := http.NewServeMux()
	unwired.RegisterRoutes(mux)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/media-servers", nil))
	expectMediaStatus(t, rec, 503, "媒体服务器管理路由尚未完成鉴权装配")
}
