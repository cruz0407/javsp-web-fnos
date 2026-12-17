package downloaders

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

type recordedRequest struct {
	Method string
	Path   string
	Query  string
	Form   string
	Header http.Header
	Body   string
}

type fakeQb struct {
	mu           sync.Mutex
	server       *httptest.Server
	username     string
	password     string
	version      string
	torrents     []map[string]any
	calls        []recordedRequest
	loginStatus  int
	loginBody    string
	loginNoSet   bool
	versionCode  int
	versionBody  string
	infoStatus   int
	infoBody     string
	infoRaw      string
	limitsUpdate bool
	setErr       map[string]int
	updateLims   map[string][2]int64

	// lastSetShare form for assertions.
	lastShareForm string
}

func newFakeQb(t *testing.T) *fakeQb {
	t.Helper()
	fake := &fakeQb{
		username:     "admin",
		password:     "secret",
		version:      "v4.6.0",
		loginBody:    "Ok.",
		limitsUpdate: true,
		setErr:       map[string]int{},
		updateLims:   map[string][2]int64{},
		torrents:     []map[string]any{},
	}
	fake.server = httptest.NewServer(http.HandlerFunc(fake.handle))
	t.Cleanup(fake.server.Close)
	return fake
}

func (f *fakeQb) URL() string { return f.server.URL }

func (f *fakeQb) setTorrents(items []map[string]any) {
	f.mu.Lock()
	f.torrents = items
	f.mu.Unlock()
}

func (f *fakeQb) requests() []recordedRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]recordedRequest, len(f.calls))
	copy(out, f.calls)
	return out
}

func (f *fakeQb) handle(w http.ResponseWriter, r *http.Request) {
	bodyBytes, _ := io.ReadAll(r.Body)
	bodyText := string(bodyBytes)
	recorded := recordedRequest{
		Method: r.Method,
		Path:   r.URL.Path,
		Query:  r.URL.RawQuery,
		Form:   bodyText,
		Header: r.Header.Clone(),
		Body:   bodyText,
	}
	f.mu.Lock()
	f.calls = append(f.calls, recorded)
	f.mu.Unlock()

	if r.URL.Path == "/api/v2/auth/login" {
		values, _ := url.ParseQuery(bodyText)
		if f.loginStatus >= 400 {
			w.WriteHeader(f.loginStatus)
			_, _ = io.WriteString(w, f.loginBody)
			return
		}
		if f.loginBody != "" && f.loginBody != "Ok." {
			_, _ = io.WriteString(w, f.loginBody)
			return
		}
		if values.Get("username") != f.username || values.Get("password") != f.password {
			_, _ = io.WriteString(w, "Fails.")
			return
		}
		if !f.loginNoSet {
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "sid-123", Path: "/"})
		}
		_, _ = io.WriteString(w, "Ok.")
		return
	}
	cookie, err := r.Cookie("SID")
	if err != nil || cookie.Value != "sid-123" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	switch r.URL.Path {
	case "/api/v2/app/version":
		if f.versionCode >= 400 {
			w.WriteHeader(f.versionCode)
			_, _ = io.WriteString(w, f.versionBody)
			return
		}
		_, _ = io.WriteString(w, f.version)
	case "/api/v2/torrents/info":
		if f.infoStatus >= 400 {
			w.WriteHeader(f.infoStatus)
			_, _ = io.WriteString(w, f.infoBody)
			return
		}
		if f.infoRaw != "" {
			_, _ = io.WriteString(w, f.infoRaw)
			return
		}
		f.mu.Lock()
		items := append([]map[string]any{}, f.torrents...)
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(items)
	case "/api/v2/torrents/setShareLimits":
		f.mu.Lock()
		f.lastShareForm = bodyText
		f.mu.Unlock()
		f.writeSetResult(w, r.URL.Path)
	case "/api/v2/torrents/setDownloadLimit", "/api/v2/torrents/setUploadLimit":
		values, _ := url.ParseQuery(bodyText)
		if f.limitsUpdate && f.setErr[r.URL.Path] == 0 {
			f.mu.Lock()
			hashes := values.Get("hashes")
			limit := int64(0)
			fmt.Sscanf(values.Get("limit"), "%d", &limit)
			entry := f.updateLims[hashes]
			for i := range f.torrents {
				if fmt.Sprint(f.torrents[i]["hash"]) == hashes {
					if r.URL.Path == "/api/v2/torrents/setDownloadLimit" {
						entry[0] = limit
						f.torrents[i]["dl_limit"] = limit
					} else {
						entry[1] = limit
						f.torrents[i]["up_limit"] = limit
					}
				}
			}
			f.updateLims[hashes] = entry
			f.mu.Unlock()
		}
		f.writeSetResult(w, r.URL.Path)
	default:
		f.writeSetResult(w, r.URL.Path)
	}
}

func (f *fakeQb) writeSetResult(w http.ResponseWriter, path string) {
	if code := f.setErr[path]; code >= 400 {
		w.WriteHeader(code)
		_, _ = io.WriteString(w, "set failed")
		return
	}
	_, _ = io.WriteString(w, "Ok.")
}

func settingsFor(fake *fakeQb) Settings {
	return Settings{ID: "d1", Name: "MyQB", Type: "qbittorrent", URL: fake.URL(), Username: "admin", Password: "secret"}
}

func TestOpenValidationAndLoginContract(t *testing.T) {
	cases := []struct {
		name     string
		settings Settings
	}{
		{"scheme", Settings{URL: "ftp://127.0.0.1:8080", Username: "u", Password: "p"}},
		{"no host", Settings{URL: "http://", Username: "u", Password: "p"}},
		{"plain text", Settings{URL: "not a url", Username: "u", Password: "p"}},
	}
	for _, tc := range cases {
		_, err := Open(tc.settings)
		if err == nil || err.Error() != "qBittorrent 地址必须是完整 URL，例如 http://127.0.0.1:8080" {
			t.Fatalf("%s: got %v", tc.name, err)
		}
	}
	if _, err := Open(Settings{URL: "http://127.0.0.1:1"}); err == nil || err.Error() != "请先填写 qBittorrent 用户名和密码" {
		t.Fatalf("missing credentials: %v", err)
	}

	t.Run("login has headers and form order", func(t *testing.T) {
		fake := newFakeQb(t)
		session, err := Open(settingsFor(fake))
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		if session == nil {
			t.Fatal("nil session")
		}
		reqs := fake.requests()
		if len(reqs) != 1 {
			t.Fatalf("requests %d", len(reqs))
		}
		req := reqs[0]
		if req.Method != http.MethodPost || req.Path != "/api/v2/auth/login" {
			t.Fatalf("unexpected request %+v", req)
		}
		if req.Form != "username=admin&password=secret" {
			t.Fatalf("form order %q", req.Form)
		}
		if req.Header.Get("Accept") != "application/json, text/plain, */*" ||
			req.Header.Get("User-Agent") != "JavSP-WEB/0.1" ||
			req.Header.Get("Referer") != fake.URL()+"/" ||
			req.Header.Get("Origin") != fake.URL() ||
			req.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
			t.Fatalf("headers %+v", req.Header)
		}
	})

	t.Run("Fails", func(t *testing.T) {
		fake := newFakeQb(t)
		settings := settingsFor(fake)
		settings.Password = "wrong"
		_, err := Open(settings)
		if err == nil || err.Error() != "qBittorrent 用户名或密码错误" {
			t.Fatalf("got %v", err)
		}
	})

	t.Run("login http error with detail", func(t *testing.T) {
		fake := newFakeQb(t)
		fake.loginStatus = 401
		fake.loginBody = "bad credentials"
		_, err := Open(settingsFor(fake))
		if err == nil || err.Error() != "qBittorrent 拒绝登录（HTTP 401）：bad credentials" {
			t.Fatalf("got %v", err)
		}
	})

	t.Run("login http error fallback", func(t *testing.T) {
		fake := newFakeQb(t)
		fake.loginStatus = 502
		fake.loginBody = "   "
		_, err := Open(settingsFor(fake))
		if err == nil || err.Error() != "qBittorrent 拒绝登录（HTTP 502）：请检查 Web UI 地址、用户名和反向代理设置" {
			t.Fatalf("got %v", err)
		}
	})

	t.Run("unexpected login body", func(t *testing.T) {
		fake := newFakeQb(t)
		fake.loginBody = "weird"
		_, err := Open(settingsFor(fake))
		if err == nil || err.Error() != "qBittorrent 登录响应异常：weird" {
			t.Fatalf("got %v", err)
		}
	})

	t.Run("empty login body keeps session", func(t *testing.T) {
		// Simulate a reverse proxy that strips the login body but keeps SID.
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v2/auth/login" {
				http.SetCookie(w, &http.Cookie{Name: "SID", Value: "sid-123", Path: "/"})
				return
			}
			if cookie, err := r.Cookie("SID"); err != nil || cookie.Value != "sid-123" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_, _ = io.WriteString(w, "v5.0.0")
		}))
		defer server.Close()
		settings := Settings{URL: server.URL, Username: "u", Password: "p"}
		session, err := Open(settings)
		if err != nil || session == nil {
			t.Fatalf("open empty body: %v", err)
		}
		version, err := TestConnection(settings)
		if err != nil || version != "v5.0.0" {
			t.Fatalf("version %q err %v", version, err)
		}
	})

	t.Run("connection refused", func(t *testing.T) {
		closed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		target := closed.URL
		closed.Close()
		_, err := Open(Settings{URL: target, Username: "u", Password: "p"})
		if err == nil || err.Error() != "无法连接 qBittorrent，请检查服务地址后重试" {
			t.Fatalf("got %v", err)
		}
	})
}

func TestTestConnectionContract(t *testing.T) {
	fake := newFakeQb(t)
	version, err := TestConnection(settingsFor(fake))
	if err != nil || version != "v4.6.0" {
		t.Fatalf("version=%q err=%v", version, err)
	}
	requests := fake.requests()
	if len(requests) != 2 || requests[1].Path != "/api/v2/app/version" || requests[1].Method != http.MethodGet {
		t.Fatalf("requests %+v", requests)
	}
	if requests[1].Header.Get("User-Agent") != "JavSP-WEB/0.1" || !strings.Contains(requests[1].Header.Get("Cookie"), "SID=sid-123") {
		t.Fatalf("api headers %+v", requests[1].Header)
	}

	t.Run("403 gets login hint", func(t *testing.T) {
		fake := newFakeQb(t)
		fake.versionCode = 403
		_, err := TestConnection(settingsFor(fake))
		want := "qBittorrent 未接受登录。请确认填写的是网页管理地址；如使用反向代理，请确保代理保留登录 Cookie（SID）。"
		if err == nil || err.Error() != want {
			t.Fatalf("got %v", err)
		}
	})

	t.Run("api http detail", func(t *testing.T) {
		fake := newFakeQb(t)
		fake.versionCode = 500
		fake.versionBody = " boom \n"
		_, err := TestConnection(settingsFor(fake))
		if err == nil || err.Error() != "qBittorrent API 请求失败（HTTP 500）：boom" {
			t.Fatalf("got %v", err)
		}
	})

	t.Run("api http fallback detail", func(t *testing.T) {
		fake := newFakeQb(t)
		fake.versionCode = 401
		fake.versionBody = ""
		_, err := TestConnection(settingsFor(fake))
		if err == nil || err.Error() != "qBittorrent API 请求失败（HTTP 401）：请检查认证方式与 Web UI 地址" {
			t.Fatalf("got %v", err)
		}
	})
}

func TestListDownloadsMapping(t *testing.T) {
	fake := newFakeQb(t)
	fake.setTorrents([]map[string]any{
		{
			"hash": "h1", "name": "Movie A", "progress": 0.12345, "state": "downloading",
			"size": 1000, "num_seeds": 3, "num_leechs": 2, "eta": 60, "popularity": 0.75,
			"added_on": 1700000000, "completion_on": 1700000100, "dlspeed": 100, "upspeed": 20,
			"dl_limit": 0, "up_limit": 0, "ratio": 0.5, "seeding_time": 10, "inactive_seeding_time": 3,
			"tags": "a, b", "category": "cat", "content_path": "/downloads/MovieA", "save_path": "/downloads",
		},
		{
			"hash": "h2", "name": "Movie B", "progress": 1, "state": "uploading",
			"size": "2000", "num_seeds": "4", "tags": nil, "save_path": "/downloads/B",
		},
	})
	items, err := ListDownloads(settingsFor(fake))
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("items %d", len(items))
	}
	first := items[0]
	if first.Hash != "h1" || first.Name != "Movie A" || first.Progress != 12.3 || first.State != "downloading" ||
		first.Size != 1000 || first.Seeds != 3 || first.Peers != 2 || first.ETA != 60 || first.Popularity != 0.75 ||
		first.AddedOn != 1700000000 || first.CompletedOn != 1700000100 || first.DownloadSpeed != 100 ||
		first.UploadSpeed != 20 || first.Ratio != 0.5 || first.SeedingTime != 10 || first.InactiveSeedingTime != 3 ||
		first.Tags != "a, b" || first.Category != "cat" || first.ContentPath != "/downloads/MovieA" {
		t.Fatalf("first item %+v", first)
	}
	second := items[1]
	if second.Progress != 100 || second.Size != 2000 || second.Seeds != 4 {
		t.Fatalf("second values %+v", second)
	}
	if second.Tags != nil || second.Category != "" || second.ContentPath != "/downloads/B" {
		t.Fatalf("second item %+v", second)
	}
	infoRequests := fake.requests()
	if len(infoRequests) < 2 || infoRequests[1].Query != "filter=all" {
		t.Fatalf("info request %+v", infoRequests)
	}

	t.Run("non dict entries are skipped", func(t *testing.T) {
		fake := newFakeQb(t)
		fake.infoRaw = `[134, {"hash":"h3","name":"C","progress":0.5},{"x":1}]`
		items, err := ListDownloads(settingsFor(fake))
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		if len(items) != 2 || items[0].Hash != "h3" || items[0].Progress != 50 {
			t.Fatalf("items %+v", items)
		}
	})

	t.Run("invalid json", func(t *testing.T) {
		fake := newFakeQb(t)
		fake.infoRaw = "not json"
		_, err := ListDownloads(settingsFor(fake))
		if err == nil || err.Error() != "qBittorrent 返回的下载列表格式无效" {
			t.Fatalf("got %v", err)
		}
	})

	t.Run("non list json", func(t *testing.T) {
		fake := newFakeQb(t)
		fake.infoRaw = `{"a":1}`
		_, err := ListDownloads(settingsFor(fake))
		if err == nil || err.Error() != "qBittorrent 返回的下载列表格式无效" {
			t.Fatalf("got %v", err)
		}
	})

	t.Run("http error", func(t *testing.T) {
		fake := newFakeQb(t)
		fake.infoStatus = 500
		fake.infoBody = "failed"
		_, err := ListDownloads(settingsFor(fake))
		if err == nil || err.Error() != "qBittorrent API 请求失败（HTTP 500）：failed" {
			t.Fatalf("got %v", err)
		}
	})
}

func TestSessionWriteOperations(t *testing.T) {
	fake := newFakeQb(t)
	settings := settingsFor(fake)

	if err := SetShareLimits(settings, "h1", map[string]any{"ratio_limit": 1.5, "seeding_time_limit": 60}); err != nil {
		t.Fatalf("share limits: %v", err)
	}
	var share recordedRequest
	for _, req := range fake.requests() {
		if req.Path == "/api/v2/torrents/setShareLimits" {
			share = req
		}
	}
	if share.Form != "hashes=h1&ratioLimit=1.5&seedingTimeLimit=60&inactiveSeedingTimeLimit=-1" {
		t.Fatalf("share form %q", share.Form)
	}

	if err := SetTorrentTransferLimits(settings, "h1", -1, 2); err != nil {
		t.Fatalf("transfer limits: %v", err)
	}
	var down, up recordedRequest
	for _, req := range fake.requests() {
		switch req.Path {
		case "/api/v2/torrents/setDownloadLimit":
			down = req
		case "/api/v2/torrents/setUploadLimit":
			up = req
		}
	}
	if down.Form != "hashes=h1&limit=0" {
		t.Fatalf("download form %q", down.Form)
	}
	if up.Form != "hashes=h1&limit=2048" {
		t.Fatalf("upload form %q", up.Form)
	}

	if err := DeleteTorrent(settings, "h1"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	var del recordedRequest
	for _, req := range fake.requests() {
		if req.Path == "/api/v2/torrents/delete" {
			del = req
		}
	}
	if del.Form != "hashes=h1&deleteFiles=false" {
		t.Fatalf("delete form %q", del.Form)
	}

	if err := AddTorrent(settings, AddOptions{URLs: "magnet:?xt=1", SavePath: "/downloads", Tags: "a b", Category: "cat"}); err != nil {
		t.Fatalf("add: %v", err)
	}
	var add recordedRequest
	for _, req := range fake.requests() {
		if req.Path == "/api/v2/torrents/add" {
			add = req
		}
	}
	wantAdd := "urls=magnet%3A%3Fxt%3D1&savepath=%2Fdownloads&tags=a+b&category=cat"
	if add.Form != wantAdd {
		t.Fatalf("add form %q want %q", add.Form, wantAdd)
	}

	if err := RecheckTorrent(settings, "h1"); err != nil {
		t.Fatalf("recheck: %v", err)
	}
	var recheck recordedRequest
	for _, req := range fake.requests() {
		if req.Path == "/api/v2/torrents/recheck" {
			recheck = req
		}
	}
	if recheck.Form != "hashes=h1" {
		t.Fatalf("recheck form %q", recheck.Form)
	}
}

func TestStoreDownloaderNormalizationAndLegacy(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir, "", nil)
	// Legacy single-connection format upgrades without losing the password.
	if err := store.data.WriteBytes("qbittorrent.json", []byte(`{"url":"http://127.0.0.1:8080/","username":"u","password":"p"}`)); err != nil {
		t.Fatal(err)
	}
	list := store.ListDownloaders()
	if len(list) != 1 {
		t.Fatalf("list %+v", list)
	}
	if list[0].ID != "qbittorrent-default" || list[0].Name != "qBittorrent" || list[0].Type != "qbittorrent" ||
		list[0].URL != "http://127.0.0.1:8080" || list[0].Username != "u" || list[0].Password != "p" {
		t.Fatalf("legacy %+v", list[0])
	}
	// Invalid rows are dropped; name defaults to qBittorrent.
	if err := store.data.WriteBytes("qbittorrent.json", []byte(`{"downloaders":[{"id":"x","url":"http://h/"},{"id":"","url":"http://h"},"bad",{"id":"y"}]}`)); err != nil {
		t.Fatal(err)
	}
	list = store.ListDownloaders()
	if len(list) != 1 || list[0].ID != "x" || list[0].Name != "qBittorrent" || list[0].URL != "http://h" {
		t.Fatalf("normalized %+v", list)
	}
}

// Grow keeps unused helper methods from tripping vet in truncated edits.
func (t TorrentItem) Grow() string { return "" }
