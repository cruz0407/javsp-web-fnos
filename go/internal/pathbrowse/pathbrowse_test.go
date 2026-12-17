package pathbrowse

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/httpsrv"
)

// Ports tests/test_path_browse.py, tests/test_path_history.py,
// tests/test_path_history_api.py plus the path-mappings/select edges.

type fixture struct {
	t        *testing.T
	root     string
	dataDir  string
	service  *Service
	server   *httptest.Server
	role     string
	username string
	docker   bool
	picker   func(kind string, multiple bool) ([]string, error)
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, root: t.TempDir(), role: "admin", username: "alice", docker: true}
	f.dataDir = filepath.Join(f.root, "data")
	f.build()
	t.Cleanup(func() { f.server.Close() })
	return f
}

func (f *fixture) build() {
	f.t.Helper()
	docker := f.docker
	f.service = New(Deps{
		DataDir:    f.dataDir,
		Guard:      f.guard,
		BrowseRoot: f.root,
		Docker:     &docker,
		CurrentUser: func(*http.Request) (User, bool) {
			if f.role == "" {
				return User{}, false
			}
			return User{Username: f.username, Role: f.role}, true
		},
		NativePicker: func(kind string, multiple bool) ([]string, error) {
			if f.picker == nil {
				return nil, os.ErrNotExist
			}
			return f.picker(kind, multiple)
		},
		VideoExtensions: map[string]bool{".mp4": true, ".mkv": true},
	})
	f.server = httptest.NewServer(f.mux())
}

func (f *fixture) mux() http.Handler {
	mux := http.NewServeMux()
	f.service.RegisterRoutes(mux)
	return mux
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

func (f *fixture) do(method, path string, body any) (*http.Response, map[string]any, string) {
	f.t.Helper()
	var reader *bytes.Reader
	if body == nil {
		reader = bytes.NewReader(nil)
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
	text := buf.String()
	var parsed map[string]any
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	_ = decoder.Decode(&parsed)
	return response, parsed, text
}

func (f *fixture) get(path string) (*http.Response, map[string]any, string) {
	return f.do(http.MethodGet, path, nil)
}

func (f *fixture) seedMovies() {
	root := filepath.Join(f.root, "movies")
	if err := os.MkdirAll(root, 0o755); err != nil {
		f.t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "ABC-123.mp4"), bytes.Repeat([]byte("x"), 2048), 0o644); err != nil {
		f.t.Fatalf("write video: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "notes.txt"), []byte("n"), 0o644); err != nil {
		f.t.Fatalf("write notes: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(f.root, "photos"), 0o755); err != nil {
		f.t.Fatalf("mkdir photos: %v", err)
	}
}

func TestBrowseListsDirsFirstAndVideoMetadata(t *testing.T) {
	f := newFixture(t)
	f.seedMovies()
	response, payload, text := f.get("/api/path/browse?path=/")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("browse: %d %s", response.StatusCode, text)
	}
	if payload["path"] != "/" || payload["parent"] != nil {
		t.Errorf("root payload = %v", payload)
	}
	names := []string{}
	for _, item := range payload["entries"].([]any) {
		names = append(names, item.(map[string]any)["name"].(string))
	}
	if strings.Join(names, ",") != "movies,photos" {
		t.Errorf("names = %v", names)
	}
	response, payload, text = f.get("/api/path/browse?path=/movies")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("browse /movies: %d %s", response.StatusCode, text)
	}
	if payload["parent"] != "/" {
		t.Errorf("parent = %v", payload["parent"])
	}
	entries := map[string]map[string]any{}
	for _, item := range payload["entries"].([]any) {
		entry := item.(map[string]any)
		entries[entry["name"].(string)] = entry
	}
	if _, ok := entries["notes.txt"]; ok {
		t.Errorf("notes.txt should be filtered out")
	}
	video, ok := entries["ABC-123.mp4"]
	if !ok {
		t.Fatalf("entries = %v", entries)
	}
	if video["kind"] != "file" || numberText(video["size"]) != "2048" {
		t.Errorf("video entry = %v", video)
	}
	if _, numeric := video["mtime"].(json.Number); !numeric {
		t.Errorf("mtime = %v", video["mtime"])
	}
	if _, has := video["unscraped"]; has {
		t.Errorf("file entry must not carry unscraped: %v", video)
	}
	if got := int64(mustNumber(t, video["mtime"])); diffToNow(got) > 120 {
		t.Errorf("mtime too far from now: %d", got)
	}
	if video["scraped"] != false {
		t.Errorf("scraped = %v", video["scraped"])
	}
}

func TestBrowseEscapeAndMissingAndFileRejected(t *testing.T) {
	f := newFixture(t)
	f.seedMovies()
	for _, path := range []string{"/../etc", "/nope", "/movies/ABC-123.mp4"} {
		response, payload, _ := f.get("/api/path/browse?path=" + url.QueryEscape(path))
		if response.StatusCode != http.StatusBadRequest {
			t.Errorf("%s = %d", path, response.StatusCode)
		}
		if payload["detail"] == "" {
			t.Errorf("%s missing detail", path)
		}
	}
	_, payload, _ := f.get("/api/path/browse?path=/../etc")
	if payload["detail"] != "路径超出可浏览范围" {
		t.Errorf("escape detail = %v", payload["detail"])
	}
	_, payload, _ = f.get("/api/path/browse?path=/nope")
	if payload["detail"] != "目录不存在或不可访问" {
		t.Errorf("missing detail = %v", payload["detail"])
	}
	// Outside the root, a symlink is skipped rather than followed.
	if runtime.GOOS != "windows" {
		outside := filepath.Join(t.TempDir(), "secret")
		if err := os.MkdirAll(outside, 0o755); err != nil {
			t.Fatalf("mkdir outside: %v", err)
		}
		link := filepath.Join(f.root, "escape")
		if err := os.Symlink(outside, link); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		_, payload, _ := f.get("/api/path/browse?path=/")
		for _, item := range payload["entries"].([]any) {
			if item.(map[string]any)["name"] == "escape" {
				t.Errorf("symlink escaping the root was listed")
			}
		}
	}
}

func TestBrowseScrapedFlag(t *testing.T) {
	f := newFixture(t)
	f.seedMovies()
	if err := os.WriteFile(filepath.Join(f.root, "movies", "movie.nfo"),
		[]byte("<movie><title>Test title</title></movie>"), 0o644); err != nil {
		t.Fatalf("write nfo: %v", err)
	}
	mixed := filepath.Join(f.root, "mixed")
	if err := os.MkdirAll(mixed, 0o755); err != nil {
		t.Fatalf("mkdir mixed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(mixed, "MIX-001.mp4"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.WriteFile(filepath.Join(mixed, "MIX-001.nfo"), []byte("<movie><title>Old</title></movie>"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.WriteFile(filepath.Join(mixed, "MIX-002.mp4"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	_, payload, _ := f.get("/api/path/browse?path=/movies")
	entries := map[string]map[string]any{}
	for _, item := range payload["entries"].([]any) {
		entry := item.(map[string]any)
		entries[entry["name"].(string)] = entry
	}
	if entries["ABC-123.mp4"]["scraped"] != true {
		t.Errorf("ABC-123 scraped = %v", entries["ABC-123.mp4"]["scraped"])
	}
	_, rootPayload, _ := f.get("/api/path/browse?path=/")
	dirs := map[string]map[string]any{}
	for _, item := range rootPayload["entries"].([]any) {
		entry := item.(map[string]any)
		dirs[entry["name"].(string)] = entry
	}
	if dirs["movies"]["scraped"] != true || numberText(dirs["movies"]["unscraped"]) != "0" {
		t.Errorf("movies = %v", dirs["movies"])
	}
	if dirs["photos"]["scraped"] != false || numberText(dirs["photos"]["unscraped"]) != "0" {
		t.Errorf("photos = %v", dirs["photos"])
	}
	if dirs["mixed"]["scraped"] != true || numberText(dirs["mixed"]["unscraped"]) != "1" {
		t.Errorf("mixed = %v", dirs["mixed"])
	}
}

func TestBrowseRequiresDockerAndAuth(t *testing.T) {
	f := newFixture(t)
	f.docker = false
	f.build()
	response, payload, _ := f.get("/api/path/browse?path=/")
	if response.StatusCode != http.StatusBadRequest {
		t.Errorf("non-docker browse = %d", response.StatusCode)
	}
	if payload["detail"] != "当前部署方式不需要浏览容器路径" {
		t.Errorf("detail = %v", payload["detail"])
	}
	_, options, text := f.get("/api/path/options")
	if text != "[]" {
		t.Errorf("non-docker options = %s", text)
	}
	_ = options
	f.role = ""
	response, _, _ = f.get("/api/path/options")
	if response.StatusCode != http.StatusUnauthorized {
		t.Errorf("anonymous options = %d", response.StatusCode)
	}
}

func TestOptionsExposesFirstLevelOnly(t *testing.T) {
	f := newFixture(t)
	f.seedMovies()
	_, payload, text := f.get("/api/path/options")
	if !strings.HasPrefix(text, "[") {
		t.Fatalf("options = %s", text)
	}
	_ = payload
	response, _, text := f.get("/api/path/options")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("options: %d %s", response.StatusCode, text)
	}
	var list []map[string]any
	if err := json.Unmarshal([]byte(text), &list); err != nil {
		t.Fatalf("decode options: %v (%s)", err, text)
	}
	if len(list) != 3 {
		t.Fatalf("options = %v", list)
	}
	if list[0]["path"] != "/" || list[0]["kind"] != "directory" {
		t.Errorf("first option = %v", list[0])
	}
	// Only directories and videos, folders first; the child path keeps the
	// absolute container spelling (item.as_posix()).
	if list[1]["kind"] != "directory" || list[2]["kind"] != "directory" {
		t.Errorf("options = %v", list)
	}
}

func TestSelectAndSelectMulti(t *testing.T) {
	f := newFixture(t)
	f.docker = false
	f.build()
	f.picker = func(kind string, multiple bool) ([]string, error) {
		if kind == "file" && multiple {
			return []string{"/a.mp4", "/b.mp4"}, nil
		}
		if kind == "file" {
			return []string{"/a.mp4"}, nil
		}
		return []string{"/videos"}, nil
	}
	response, payload, text := f.do(http.MethodPost, "/api/path/select", map[string]any{"kind": "file"})
	if response.StatusCode != http.StatusOK {
		t.Fatalf("select: %d %s", response.StatusCode, text)
	}
	if payload["path"] != "/a.mp4" {
		t.Errorf("select = %v", payload)
	}
	response, payload, text = f.do(http.MethodPost, "/api/path/select-multi", map[string]any{"kind": "file"})
	if response.StatusCode != http.StatusOK {
		t.Fatalf("select-multi: %d %s", response.StatusCode, text)
	}
	if len(payload["paths"].([]any)) != 2 {
		t.Errorf("select-multi = %v", payload)
	}
	// directory multi keeps a single value, like _select_native_paths.
	response, payload, _ = f.do(http.MethodPost, "/api/path/select-multi", map[string]any{"kind": "directory"})
	if response.StatusCode != http.StatusOK || len(payload["paths"].([]any)) != 1 {
		t.Errorf("select-multi directory = %d %v", response.StatusCode, payload)
	}
	// Empty selection -> {"path": None}.
	f.picker = func(string, bool) ([]string, error) { return nil, nil }
	response, payload, _ = f.do(http.MethodPost, "/api/path/select", map[string]any{})
	if response.StatusCode != http.StatusOK || payload["path"] != nil {
		t.Errorf("empty select = %d %v", response.StatusCode, payload)
	}
	// Invalid kind -> 422.
	response, _, _ = f.do(http.MethodPost, "/api/path/select", map[string]any{"kind": "banana"})
	if response.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("bad kind = %d", response.StatusCode)
	}
	// Container deployment refuses the native picker.
	f.docker = true
	f.build()
	response, payload, _ = f.do(http.MethodPost, "/api/path/select", map[string]any{"kind": "file"})
	if response.StatusCode != http.StatusBadRequest || payload["detail"] != "容器环境请使用网页内的路径浏览器" {
		t.Errorf("docker select = %d %v", response.StatusCode, payload)
	}
}

func TestSelectWithoutNativePickerReportsGap(t *testing.T) {
	f := newFixture(t)
	f.docker = false
	f.picker = nil
	f.build()
	// The default seam (nil NativePicker) answers the honest 500 gap.
	docker := false
	service := New(Deps{DataDir: f.dataDir, BrowseRoot: f.root, Docker: &docker})
	mux := http.NewServeMux()
	service.RegisterRoutes(mux)
	server := httptest.NewServer(mux)
	defer server.Close()
	request, _ := http.NewRequest(http.MethodPost, server.URL+"/api/path/select", strings.NewReader(`{"kind":"file"}`))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer response.Body.Close()
	buf := new(bytes.Buffer)
	_, _ = buf.ReadFrom(response.Body)
	if response.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d %s", response.StatusCode, buf.String())
	}
	if !strings.Contains(buf.String(), "无法打开系统选择窗口") {
		t.Errorf("body = %s", buf.String())
	}
}

func TestHistoryRecordLoadDedupeLimitAndIsolation(t *testing.T) {
	data := t.TempDir()
	record, recordErr := RecordPath(data, "alice", "scrape", "/video/A")
	if recordErr != nil {
		t.Fatalf("record: %v", recordErr)
	}
	if record.Keys()[0] != "last" || record.Keys()[1] != "recent" || record.Keys()[2] != "updated_at" {
		t.Errorf("record key order = %v", record.Keys())
	}
	histories := LoadHistory(data, "alice")
	if account, ok := histories.Get("scrape"); !ok || account == nil {
		t.Errorf("histories = %v", histories)
	}
	data = t.TempDir()
	for _, path := range []string{"/a", "/b", "/c", "/a"} {
		if _, err := RecordPath(data, "alice", "scrape", path); err != nil {
			t.Fatalf("record %s: %v", path, err)
		}
	}
	scrape := loadRecord(t, data, "alice", "scrape")
	if scrape["last"] != "/a" {
		t.Errorf("last = %v", scrape["last"])
	}
	recent := asStrings(scrape["recent"])
	if strings.Join(recent, ",") != "/a,/c,/b" {
		t.Errorf("recent = %v", recent)
	}
	for index := 0; index < 8; index++ {
		if _, err := RecordPath(data, "alice", "scrape", "/d"+string(rune('0'+index))); err != nil {
			t.Fatalf("record: %v", err)
		}
	}
	scrape = loadRecord(t, data, "alice", "scrape")
	if len(asStrings(scrape["recent"])) != 5 {
		t.Errorf("recent limit = %v", scrape["recent"])
	}
	if _, err := RecordPath(data, "alice", "scrape", "/alice"); err != nil {
		t.Fatalf("record: %v", err)
	}
	if _, err := RecordPath(data, "bob", "scrape", "/bob"); err != nil {
		t.Fatalf("record bob: %v", err)
	}
	if got := loadRecord(t, data, "alice", "scrape")["last"]; got != "/alice" {
		t.Errorf("alice last = %v", got)
	}
	if got := loadRecord(t, data, "bob", "scrape")["last"]; got != "/bob" {
		t.Errorf("bob last = %v", got)
	}
	if len(LoadHistory(data, "carol").Keys()) != 0 {
		t.Errorf("carol histories = %v", LoadHistory(data, "carol"))
	}
	for _, tc := range []struct{ username, key, path, message string }{
		{"alice", "evil", "/x", "不支持的路径用途：evil"},
		{"alice", "scrape", "", "路径不能为空"},
		{"", "scrape", "/x", "缺少用户名"},
	} {
		_, err := RecordPath(data, tc.username, tc.key, tc.path)
		if err == nil || err.Message != tc.message {
			t.Errorf("record(%s,%s,%s) = %v, want %s", tc.username, tc.key, tc.path, err, tc.message)
		}
	}
	// Corrupted file degrades to empty and is rewritten by the next record.
	if err := os.WriteFile(filepath.Join(data, HistoryFileName), []byte("not-json{"), 0o644); err != nil {
		t.Fatalf("corrupt history: %v", err)
	}
	if len(LoadHistory(data, "alice").Keys()) != 0 {
		t.Errorf("corrupted history should load empty")
	}
	record, recordErr = RecordPath(data, "alice", "scrape", "/ok")
	if recordErr != nil {
		t.Fatalf("record after corrupt: %v", recordErr)
	}
	if got, _ := record.Get("last"); got != "/ok" {
		t.Errorf("last = %v", got)
	}
	raw, err := os.ReadFile(filepath.Join(data, HistoryFileName))
	if err != nil {
		t.Fatalf("read history: %v", err)
	}
	if !strings.Contains(string(raw), `"/ok"`) {
		t.Errorf("history content = %s", raw)
	}
}

func TestHistoryFilePermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX mode bits are not supported by Windows")
	}
	data := t.TempDir()
	if _, err := RecordPath(data, "alice", "scrape", "/video/A"); err != nil {
		t.Fatalf("record: %v", err)
	}
	info, err := os.Stat(filepath.Join(data, HistoryFileName))
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %o, want 600", info.Mode().Perm())
	}
}

func TestHistoryAPI(t *testing.T) {
	f := newFixture(t)
	response, payload, text := f.do(http.MethodPut, "/api/path-history", map[string]any{"key": "scrape", "path": "/video/A"})
	if response.StatusCode != http.StatusOK {
		t.Fatalf("put history: %d %s", response.StatusCode, text)
	}
	if payload["key"] != "scrape" || payload["last"] != "/video/A" {
		t.Errorf("payload = %v", payload)
	}
	if recent := asStrings(payload["recent"]); len(recent) != 1 || recent[0] != "/video/A" {
		t.Errorf("recent = %v", recent)
	}
	_, payload, _ = f.get("/api/path-history")
	histories := payload["histories"].(map[string]any)
	if histories["scrape"].(map[string]any)["last"] != "/video/A" {
		t.Errorf("histories = %v", payload)
	}
	response, payload, _ = f.do(http.MethodPut, "/api/path-history", map[string]any{"key": "evil", "path": "/x"})
	if response.StatusCode != http.StatusBadRequest {
		t.Errorf("invalid key = %d", response.StatusCode)
	}
	if payload["detail"] != "不支持的路径用途：evil" {
		t.Errorf("detail = %v", payload["detail"])
	}
	// Accounts are isolated.
	f.username = "bob"
	_, payload, _ = f.get("/api/path-history")
	if len(payload["histories"].(map[string]any)) != 0 {
		t.Errorf("bob histories = %v", payload)
	}
	// A session without a username cannot record; anonymous callers are
	// stopped by the guard with 401 first.
	f.username = ""
	_, payload, _ = f.do(http.MethodPut, "/api/path-history", map[string]any{"key": "scrape", "path": "/x"})
	if payload["detail"] != "缺少用户名" {
		t.Errorf("empty username put = %v", payload)
	}
	_, payload, _ = f.get("/api/path-history")
	if len(payload["histories"].(map[string]any)) != 0 {
		t.Errorf("empty username histories = %v", payload)
	}
	f.role = ""
	response, _, _ = f.get("/api/path-history")
	if response.StatusCode != http.StatusUnauthorized {
		t.Errorf("anonymous get = %d", response.StatusCode)
	}
}

func TestPathMappingsAPI(t *testing.T) {
	f := newFixture(t)
	response, payload, text := f.do(http.MethodPut, "/api/path-mappings", map[string]any{
		"mappings": []any{
			map[string]any{"source_path": " /container ", "target_path": "/host/media"},
			map[string]any{"source_path": "/b", "target_path": "/c"},
		},
	})
	if response.StatusCode != http.StatusOK {
		t.Fatalf("put mappings: %d %s", response.StatusCode, text)
	}
	mappings := payload["mappings"].([]any)
	if len(mappings) != 2 {
		t.Fatalf("mappings = %v", mappings)
	}
	first := mappings[0].(map[string]any)
	if first["source_path"] != "/container" || first["target_path"] != "/host/media" {
		t.Errorf("first = %v", first)
	}
	if id, _ := first["id"].(string); len(id) != 12 {
		t.Errorf("id = %v", first["id"])
	}
	_, payload, _ = f.get("/api/path-mappings")
	if len(payload["mappings"].([]any)) != 2 {
		t.Errorf("list mappings = %v", payload)
	}
	// Stored file shape is {"mappings": [...]} with ensure_ascii=False indent=2.
	raw, err := os.ReadFile(filepath.Join(f.dataDir, PathMappingsFileName))
	if err != nil {
		t.Fatalf("read mappings: %v", err)
	}
	if !strings.HasPrefix(string(raw), "{\n  \"mappings\": [\n") {
		t.Errorf("file = %s", raw)
	}
	// Operator cannot read or write the mappings.
	f.role = "operator"
	response, _, _ = f.get("/api/path-mappings")
	if response.StatusCode != http.StatusForbidden {
		t.Errorf("operator get = %d", response.StatusCode)
	}
	response, _, _ = f.do(http.MethodPut, "/api/path-mappings", map[string]any{"mappings": []any{}})
	if response.StatusCode != http.StatusForbidden {
		t.Errorf("operator put = %d", response.StatusCode)
	}
	// Field validation.
	f.role = "admin"
	response, _, _ = f.do(http.MethodPut, "/api/path-mappings", map[string]any{
		"mappings": []any{map[string]any{"source_path": "", "target_path": "/x"}},
	})
	if response.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("empty source_path = %d", response.StatusCode)
	}
	response, _, _ = f.do(http.MethodPut, "/api/path-mappings", map[string]any{"mappings": "nope"})
	if response.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("bad mappings = %d", response.StatusCode)
	}
	// Missing mappings saves an empty set (default_factory=list).
	response, payload, _ = f.do(http.MethodPut, "/api/path-mappings", map[string]any{})
	if response.StatusCode != http.StatusOK || len(payload["mappings"].([]any)) != 0 {
		t.Errorf("empty put = %d %v", response.StatusCode, payload)
	}
}

func TestListPathMappingsDropsIncompleteEntries(t *testing.T) {
	data := t.TempDir()
	raw := `{"mappings":[{"source_path":"/a","target_path":"/b"},{"source_path":"","target_path":"/c"},{"id":"keep-me","source_path":" /d ","target_path":"/e"},"junk"]}`
	if err := os.WriteFile(filepath.Join(data, PathMappingsFileName), []byte(raw), 0o644); err != nil {
		t.Fatalf("seed mappings: %v", err)
	}
	mappings := ListPathMappings(data)
	if len(mappings) != 2 {
		t.Fatalf("mappings = %v", mappings)
	}
	first := mappings[0].(*pyjson.OrderedMap)
	if id, _ := first.Get("id"); id == nil || len(id.(string)) != 16 {
		t.Errorf("generated id = %v", id)
	}
	second := mappings[1].(*pyjson.OrderedMap)
	if id, _ := second.Get("id"); id != "keep-me" {
		t.Errorf("preserved id = %v", id)
	}
}

func TestPathBrowseRoutesMatchTheFrozenRouteTable(t *testing.T) {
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
		{"GET", "/api/path/browse", httpsrv.AuthUser, "user"},
		{"GET", "/api/path/options", httpsrv.AuthUser, "user"},
		{"POST", "/api/path/select", httpsrv.AuthUser, "user"},
		{"POST", "/api/path/select-multi", httpsrv.AuthUser, "user"},
		{"GET", "/api/path-history", httpsrv.AuthUser, "user"},
		{"PUT", "/api/path-history", httpsrv.AuthUser, "user"},
		{"GET", "/api/path-mappings", httpsrv.AuthAdmin, "admin"},
		{"PUT", "/api/path-mappings", httpsrv.AuthAdmin, "admin"},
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
	if len(registered) != 8 {
		t.Errorf("registered routes = %d, want 8", len(registered))
	}
}

// ---------- helpers ----------

func loadRecord(t *testing.T, data, username, key string) map[string]any {
	t.Helper()
	histories := LoadHistory(data, username)
	raw, ok := histories.Get(key)
	if !ok {
		t.Fatalf("no history for %s/%s", username, key)
	}
	record, isObject := raw.(*pyjson.OrderedMap)
	if !isObject {
		t.Fatalf("record is not an object: %T", raw)
	}
	out := map[string]any{}
	for _, name := range record.Keys() {
		value, _ := record.Get(name)
		out[name] = value
	}
	return out
}

func asStrings(value any) []string {
	list, _ := value.([]any)
	out := make([]string, 0, len(list))
	for _, item := range list {
		out = append(out, item.(string))
	}
	return out
}

func numberText(value any) string {
	if number, ok := value.(json.Number); ok {
		return string(number)
	}
	return ""
}

func mustNumber(t *testing.T, value any) float64 {
	t.Helper()
	number, ok := value.(json.Number)
	if !ok {
		t.Fatalf("not a number: %v", value)
	}
	parsed, err := number.Float64()
	if err != nil {
		t.Fatalf("parse number: %v", err)
	}
	return parsed
}

func diffToNow(value int64) int64 {
	delta := time.Now().Unix() - value
	if delta < 0 {
		return -delta
	}
	return delta
}
