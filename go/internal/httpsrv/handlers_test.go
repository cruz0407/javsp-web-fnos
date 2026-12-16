package httpsrv

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type stubDiscovery struct {
	lastSource  string
	lastPeriod  *string
	lastRefresh bool
	lastUser    *User
	sourcesErr  *HTTPError
	rankErr     *HTTPError
	firstErr    *HTTPError
	discoverErr *HTTPError
}

func (d *stubDiscovery) Sources() (*OrderedMap, *HTTPError) {
	if d.sourcesErr != nil {
		return nil, d.sourcesErr
	}
	return NewOrderedMap().Set("sources", []any{NewOrderedMap().Set("id", "javdb")}), nil
}
func (d *stubDiscovery) Rankings(source string, period *string, refresh bool, user *User) (*OrderedMap, *HTTPError) {
	d.lastSource, d.lastPeriod, d.lastRefresh, d.lastUser = source, period, refresh, user
	if d.rankErr != nil {
		return nil, d.rankErr
	}
	return NewOrderedMap().Set("source", source).Set("items", []any{}), nil
}
func (d *stubDiscovery) FirstPage(source, period string) (*OrderedMap, *HTTPError) {
	if d.firstErr != nil {
		return nil, d.firstErr
	}
	return NewOrderedMap().Set("source", source).Set("period", period).Set("snapshot", nil), nil
}
func (d *stubDiscovery) Discover(source string, period *string, refresh bool, user *User) (*OrderedMap, *HTTPError) {
	d.lastSource, d.lastPeriod, d.lastRefresh = source, period, refresh
	if d.discoverErr != nil {
		return nil, d.discoverErr
	}
	return NewOrderedMap().Set("local", []any{}).Set("subscriptions", []any{}).Set("ranking", NewOrderedMap()),
		nil
}

type stubImageSearch struct {
	status    *OrderedMap
	queryData []byte
	queryMIME string
	queryErr  *HTTPError
	matches   []any
	thumbData []byte
	thumbOK   bool
	thumbErr  *HTTPError
	queries   int
}

func (s *stubImageSearch) Status() *OrderedMap { return s.status }
func (s *stubImageSearch) Query(content []byte, mime string) ([]any, *HTTPError) {
	s.queries++
	s.queryData, s.queryMIME = content, mime
	if s.queryErr != nil {
		return nil, s.queryErr
	}
	return s.matches, nil
}
func (s *stubImageSearch) Thumbnail(imageID string) ([]byte, bool, *HTTPError) {
	if s.thumbErr != nil {
		return nil, false, s.thumbErr
	}
	return s.thumbData, s.thumbOK, nil
}

func newHandlerTestServer(t *testing.T, deps Deps) (*Server, *httptest.Server, string) {
	t.Helper()
	store := NewMemoryUserStore()
	if deps.Users == nil {
		_, _ = store.UpsertUser("alice", "pw", "operator")
		_, _ = store.UpsertUser("admin", "pw", "admin")
		deps.Users = store
	}
	if deps.WebDir == "" {
		deps.WebDir = writeTestWeb(t)
	}
	if deps.DataDir == "" {
		deps.DataDir = t.TempDir()
	}
	if deps.TrustedProxies == nil {
		deps.TrustedProxies = map[string]bool{}
	}
	srv := New(deps)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	token := newTestSession(ts.URL, deps.Users.(*MemoryUserStore), "alice")
	return srv, ts, token
}

func TestDiscoveryReadEndpoints(t *testing.T) {
	stub := &stubDiscovery{}
	srv, ts, token := newHandlerTestServer(t, Deps{DiscoverySource: stub})
	client := &http.Client{}
	cookie := map[string]string{"Cookie": HTTP_SESSION_COOKIE + "=" + token}

	// Unauthenticated discovery reads are rejected before the source is touched.
	resp, _ := doJSON(t, client, "GET", ts.URL+"/api/discovery/sources", nil, nil)
	if resp.StatusCode != 401 {
		t.Fatalf("sources unauth: %d", resp.StatusCode)
	}
	resp, body := doJSON(t, client, "GET", ts.URL+"/api/discovery/sources", nil, cookie)
	if resp.StatusCode != 200 || string(body) != `{"sources":[{"id":"javdb"}]}` {
		t.Fatalf("sources: %d %s", resp.StatusCode, body)
	}

	// Defaults: source=javdb, period absent, refresh=false, user passed through.
	resp, body = doJSON(t, client, "GET", ts.URL+"/api/discovery/rankings", nil, cookie)
	if resp.StatusCode != 200 || string(body) != `{"source":"javdb","items":[]}` {
		t.Fatalf("rankings: %d %s", resp.StatusCode, body)
	}
	if stub.lastSource != "javdb" || stub.lastPeriod != nil || stub.lastRefresh || stub.lastUser == nil ||
		stub.lastUser.Username != "alice" {
		t.Fatalf("ranking params: %+v user=%+v", stub, stub.lastUser)
	}
	resp, _ = doJSON(t, client, "GET", ts.URL+"/api/discovery/rankings?source=fc2&period=weekly&refresh=true", nil, cookie)
	if resp.StatusCode != 200 {
		t.Fatalf("rankings params: %d", resp.StatusCode)
	}
	if stub.lastSource != "fc2" || stub.lastPeriod == nil || *stub.lastPeriod != "weekly" || !stub.lastRefresh {
		t.Fatalf("ranking query passthrough: %+v", stub)
	}
	for _, query := range []string{"source=" + strings.Repeat("x", 201), "period=" + strings.Repeat("p", 33)} {
		resp, _ := doJSON(t, client, "GET", ts.URL+"/api/discovery/rankings?"+query, nil, cookie)
		if resp.StatusCode != 422 {
			t.Fatalf("ranking query %q: %d", query[:12], resp.StatusCode)
		}
	}
	// SourceError challenge/selection statuses pass through unchanged.
	stub.rankErr = ErrHTTP(422, "榜单源不可用")
	resp, body = doJSON(t, client, "GET", ts.URL+"/api/discovery/rankings", nil, cookie)
	if resp.StatusCode != 422 || string(body) != `{"detail":"榜单源不可用"}` {
		t.Fatalf("ranking error passthrough: %d %s", resp.StatusCode, body)
	}
	stub.rankErr = nil

	// first-page defaults: source=javdb, period=monthly.
	resp, body = doJSON(t, client, "GET", ts.URL+"/api/discovery/rankings/first-page", nil, cookie)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"period":"monthly"`) {
		t.Fatalf("first-page: %d %s", resp.StatusCode, body)
	}

	// /api/discovery aggregate.
	resp, _ = doJSON(t, client, "GET", ts.URL+"/api/discovery", nil, cookie)
	if resp.StatusCode != 200 || stub.lastSource != "javdb" {
		t.Fatalf("discover: %d", resp.StatusCode)
	}

	// Missing dependency returns a labelled stub.
	srv.Deps.DiscoverySource = nil
	resp, body = doJSON(t, client, "GET", ts.URL+"/api/discovery/sources", nil, cookie)
	if resp.StatusCode != 501 || resp.Header.Get("X-JavSP-Stub") != "1" {
		t.Fatalf("discovery stub: %d %s", resp.StatusCode, body)
	}
	_ = srv
}

func TestImageSearchQueryErrorContract(t *testing.T) {
	stub := &stubImageSearch{status: NewOrderedMap().Set("ready", true), matches: []any{NewOrderedMap().Set("id", "abc")}}
	srv, ts, token := newHandlerTestServer(t, Deps{ImageSearch: stub})
	client := &http.Client{}
	cookie := map[string]string{"Cookie": HTTP_SESSION_COOKIE + "=" + token}

	// Status is no-store.
	resp, body := doJSON(t, client, "GET", ts.URL+"/api/image-search/status", nil, cookie)
	if resp.StatusCode != 200 || resp.Header.Get("Cache-Control") != "no-store" || string(body) != `{"ready":true}` {
		t.Fatalf("status: %d %v %s", resp.StatusCode, resp.Header, body)
	}

	// Not ready: use status detail or the default message.
	stub.status = NewOrderedMap().Set("ready", false).Set("detail", "")
	resp, body = doJSON(t, client, "POST", ts.URL+"/api/image-search/query", nil,
		map[string]string{"Cookie": HTTP_SESSION_COOKIE + "=" + token, "Content-Type": "image/jpeg"})
	if resp.StatusCode != 503 || string(body) != `{"detail":"图片索引尚未就绪，请稍后重试"}` {
		t.Fatalf("not ready: %d %s", resp.StatusCode, body)
	}
	stub.status = NewOrderedMap().Set("ready", false).Set("detail", "正在重建索引")
	resp, body = doJSON(t, client, "POST", ts.URL+"/api/image-search/query", nil,
		map[string]string{"Cookie": HTTP_SESSION_COOKIE + "=" + token, "Content-Type": "image/jpeg"})
	if resp.StatusCode != 503 || string(body) != `{"detail":"正在重建索引"}` {
		t.Fatalf("not ready detail: %d %s", resp.StatusCode, body)
	}

	stub.status = NewOrderedMap().Set("ready", true)
	// Unsupported MIME.
	resp, body = doJSON(t, client, "POST", ts.URL+"/api/image-search/query", nil,
		map[string]string{"Cookie": HTTP_SESSION_COOKIE + "=" + token, "Content-Type": "image/gif"})
	if resp.StatusCode != 415 || string(body) != `{"detail":"仅支持 JPEG、PNG 或 WebP 图片"}` {
		t.Fatalf("mime: %d %s", resp.StatusCode, body)
	}
	// Content-Length over 8 MiB is rejected before reading the body (direct
	// handler request; the client transport would override a manual header).
	rec := httptest.NewRecorder()
	clReq := httptest.NewRequest("POST", "/api/image-search/query", strings.NewReader(""))
	clReq.Header.Set("Content-Type", "image/jpeg")
	clReq.Header.Set("Content-Length", "8388609")
	clReq.Header.Set("Cookie", HTTP_SESSION_COOKIE+"="+token)
	srv.wrapRoute(Route{Method: "POST", Path: "/api/image-search/query", Auth: AuthUser}, srv.ImageSearchQueryHandler)(rec, clReq)
	if rec.Code != 413 || rec.Body.String() != `{"detail":"图片不能超过 8 MiB"}` {
		t.Fatalf("content-length: %d %s", rec.Code, rec.Body.String())
	}
	// Missing auth -> 401 before the index is consulted.
	stub.queries = 0
	resp, _ = doJSON(t, client, "POST", ts.URL+"/api/image-search/query", bytes.Repeat([]byte("x"), 10),
		map[string]string{"Content-Type": "image/jpeg"})
	if resp.StatusCode != 401 || stub.queries != 0 {
		t.Fatalf("unauth query: %d queries=%d", resp.StatusCode, stub.queries)
	}
	// Oversized body with no Content-Length header -> 413.
	big := bytes.Repeat([]byte("x"), imageSearchMaxUpload+1)
	resp, body = doJSON(t, client, "POST", ts.URL+"/api/image-search/query", big,
		map[string]string{"Cookie": HTTP_SESSION_COOKIE + "=" + token, "Content-Type": "image/jpeg"})
	if resp.StatusCode != 413 || string(body) != `{"detail":"图片不能超过 8 MiB"}` {
		t.Fatalf("oversized body: %d %s", resp.StatusCode, body)
	}
	// Successful query forwards bytes + mime and returns {"results":[...]} no-store.
	successReq, err := http.NewRequest("POST", ts.URL+"/api/image-search/query", bytes.NewReader([]byte("jpeg-bytes")))
	if err != nil {
		t.Fatal(err)
	}
	successReq.Header.Set("Cookie", HTTP_SESSION_COOKIE+"="+token)
	successReq.Header.Set("Content-Type", "image/jpeg; charset=binary")
	successResp, err := client.Do(successReq)
	if err != nil {
		t.Fatal(err)
	}
	successBody, _ := io.ReadAll(successResp.Body)
	_ = successResp.Body.Close()
	if successResp.StatusCode != 200 || string(successBody) != `{"results":[{"id":"abc"}]}` ||
		successResp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("query success: %d %v %s", successResp.StatusCode, successResp.Header, successBody)
	}
	if string(stub.queryData) != "jpeg-bytes" || stub.queryMIME != "image/jpeg" {
		t.Fatalf("forwarded query: %q %q", stub.queryData, stub.queryMIME)
	}
	// Dependency error statuses pass through (415/422/503/429/408).
	for _, apiErr := range []*HTTPError{
		ErrHTTP(415, "不支持的图片格式"), ErrHTTP(422, "图片无法解析"),
		ErrHTTP(503, "SQLite 图片索引暂不可读，请检查索引状态"), ErrHTTP(429, "图搜正在处理其他图片，请稍后重试"),
		ErrHTTP(408, "上传超时，请重新提交图片"),
	} {
		stub.queryErr = apiErr
		resp, body = doJSON(t, client, "POST", ts.URL+"/api/image-search/query", []byte("x"),
			map[string]string{"Cookie": HTTP_SESSION_COOKIE + "=" + token, "Content-Type": "image/jpeg"})
		if resp.StatusCode != apiErr.Status || !strings.Contains(string(body), apiErr.Detail) {
			t.Fatalf("error passthrough %d: %d %s", apiErr.Status, resp.StatusCode, body)
		}
	}
	stub.queryErr = nil

	// Thumbnail endpoint.
	id := strings.Repeat("a", 64)
	stub.thumbOK, stub.thumbData = true, []byte{0xff, 0xd8, 0xff}
	resp, body = doJSON(t, client, "GET", ts.URL+"/api/image-search/images/"+id, nil, cookie)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/jpeg" ||
		resp.Header.Get("Cache-Control") != "private, no-store" || len(body) != 3 {
		t.Fatalf("thumbnail: %d %v len=%d", resp.StatusCode, resp.Header, len(body))
	}
	stub.thumbOK = false
	resp, body = doJSON(t, client, "GET", ts.URL+"/api/image-search/images/"+id, nil, cookie)
	if resp.StatusCode != 404 || string(body) != `{"detail":"匹配图片已失效"}` {
		t.Fatalf("thumbnail missing: %d %s", resp.StatusCode, body)
	}
	resp, _ = doJSON(t, client, "GET", ts.URL+"/api/image-search/images/not-hex", nil, cookie)
	if resp.StatusCode != 422 {
		t.Fatalf("bad image id: %d", resp.StatusCode)
	}
	stub.status = NewOrderedMap().Set("ready", false)
	resp, body = doJSON(t, client, "GET", ts.URL+"/api/image-search/images/"+id, nil, cookie)
	if resp.StatusCode != 503 || string(body) != `{"detail":"图片索引尚未就绪"}` {
		t.Fatalf("thumbnail not ready: %d %s", resp.StatusCode, body)
	}
	// Missing index dependency maps to the startup 503 message.
	srv.Deps.ImageSearch = nil
	resp, body = doJSON(t, client, "GET", ts.URL+"/api/image-search/status", nil, cookie)
	if resp.StatusCode != 503 || string(body) != `{"detail":"图片索引正在启动，请稍后重试"}` {
		t.Fatalf("missing index: %d %s", resp.StatusCode, body)
	}
}
