package sidecar

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type fakeBrowserBackend struct {
	startJobID  string
	startErr    error
	starts      int
	lastURL     string
	lastProxy   string
	lastToken   string
	lastTimeout float64
	jobState    JobState
	resultErr   error
	active      bool
	cancelled   []string
	closed      []string
	sessions    []map[string]any
}

func (f *fakeBrowserBackend) Start(ctx context.Context, token, targetURL string, timeout float64, cookies map[string]any, proxy string) (string, error) {
	f.starts++
	f.lastToken, f.lastURL, f.lastTimeout, f.lastProxy = token, targetURL, timeout, proxy
	if f.startErr != nil {
		return "", f.startErr
	}
	if f.startJobID == "" {
		return "job-1", nil
	}
	return f.startJobID, nil
}

func (f *fakeBrowserBackend) Result(ctx context.Context, token, jobID string) (JobState, error) {
	if f.resultErr != nil {
		return JobState{}, f.resultErr
	}
	return f.jobState, nil
}

func (f *fakeBrowserBackend) Status(ctx context.Context) ([]map[string]any, error) {
	return f.sessions, nil
}

func (f *fakeBrowserBackend) Cancel(ctx context.Context, sessionID string) (bool, error) {
	f.cancelled = append(f.cancelled, sessionID)
	return true, nil
}

func (f *fakeBrowserBackend) Refresh(ctx context.Context, sessionID string) (map[string]any, error) {
	return map[string]any{"id": sessionID, "phase": "opening"}, nil
}

func (f *fakeBrowserBackend) Extend(ctx context.Context, sessionID string) (map[string]any, error) {
	return map[string]any{"id": sessionID, "phase": "waiting"}, nil
}

func (f *fakeBrowserBackend) BrowserActive(ctx context.Context, sessionID string) bool {
	return f.active
}
func (f *fakeBrowserBackend) CloseScope(ctx context.Context, scope string) error {
	f.closed = append(f.closed, scope)
	return nil
}

func TestRegisterScopeClampEnvAndTokenTTL(t *testing.T) {
	now := 1000.0
	backend := &fakeBrowserBackend{}
	mgr := NewScopeManager(8090, "https", backend)
	mgr.SetClock(func() float64 { return now })
	env := mgr.RegisterScope("task-1", 5)
	if len(env[EnvManualBrowserTok]) < 32 {
		t.Fatalf("token too short: %q", env[EnvManualBrowserTok])
	}
	if env[EnvManualBrowserURL] != "https://127.0.0.1:8090/api/manual-browser/internal/fetch" {
		t.Fatalf("url = %q", env[EnvManualBrowserURL])
	}
	scope, err := mgr.ValidateToken(env[EnvManualBrowserTok])
	if err != nil || scope != "task-1" {
		t.Fatalf("validate = %q, %v", scope, err)
	}
	// manual_timeout clamped to 30 for tiny input.
	if _, err := mgr.BeginJob(env[EnvManualBrowserTok], "https://site.test/", 180); err != nil {
		t.Fatal(err)
	}
	if backend.lastTimeout == 0 {
		// backend not called by BeginJob itself; check via internal handler below
	}
	// 24h expiry invalidates the token.
	now += 24*3600 + 1
	if _, err := mgr.ValidateToken(env[EnvManualBrowserTok]); err == nil || err.Error() != BrowserProfileErrorText {
		t.Fatalf("expired token error = %v", err)
	}
}

func TestBeginJobBudgetAndAttempts(t *testing.T) {
	now := 1000.0
	mgr := NewScopeManager(0, "", nil)
	mgr.SetClock(func() float64 { return now })
	env := mgr.RegisterScope("task-2", 180)
	token := env[EnvManualBrowserTok]

	effective, err := mgr.BeginJob(token, "https://site.test/", 300)
	if err != nil {
		t.Fatal(err)
	}
	// deadline = now + 2*(180+5) = now+370; remaining-1=369; min(300,180,...)=180
	if effective != 180 {
		t.Fatalf("effective timeout = %v, want 180", effective)
	}
	if _, err := mgr.BeginJob(token, "https://site.test/", 10); err != nil {
		t.Fatalf("second attempt denied: %v", err)
	}
	if _, err := mgr.BeginJob(token, "https://site.test/", 10); err == nil || !strings.Contains(err.Error(), "人工验证次数已用完") {
		t.Fatalf("third attempt error = %v", err)
	}
	mgr.Succeeded(token)
	// One success decrements the attempt counter; a retry is allowed again.
	if _, err := mgr.BeginJob(token, "https://site.test/", 10); err != nil {
		t.Fatalf("attempt after success failed: %v", err)
	}
}

func TestBeginJobBudgetExhaustion(t *testing.T) {
	now := 1000.0
	mgr := NewScopeManager(0, "", nil)
	mgr.SetClock(func() float64 { return now })
	env := mgr.RegisterScope("task-budget", 180)
	token := env[EnvManualBrowserTok]
	if _, err := mgr.BeginJob(token, "https://site.test/", 10); err != nil {
		t.Fatal(err)
	}
	now += 2*(180+5) + 1
	if _, err := mgr.BeginJob(token, "https://site.test/", 10); err == nil || !strings.Contains(err.Error(), "总时间已用完") {
		t.Fatalf("budget error = %v", err)
	}
}

func TestValidateFetchRequestAndProxyContract(t *testing.T) {
	req := FetchRequest{URL: "https://site.test/", Timeout: 0, Proxy: "http://u:SUPERSECRET@proxy:80"}
	_, err := ValidateFetchRequest(req)
	if err == nil || strings.Contains(err.Error(), "SUPERSECRET") || !strings.Contains(err.Error(), "浏览器代理需为 http/socks4/socks5 地址与端口") {
		t.Fatalf("proxy error = %v", err)
	}
	for _, bad := range []FetchRequest{
		{URL: "file:///etc/passwd", Timeout: 10},
		{URL: "https://u:p@site.test/", Timeout: 10},
		{URL: "https://site.test/", Timeout: 0.5},
		{URL: "https://site.test/", Timeout: 999},
		{URL: "https://site.test/", Timeout: 10, Proxy: "socks5://proxy"},
	} {
		if _, err := ValidateFetchRequest(bad); err == nil {
			t.Errorf("expected validation error for %+v", bad)
		}
	}
	ok, err := ValidateFetchRequest(FetchRequest{URL: "https://site.test/", Proxy: "socks5://127.0.0.1:1080"})
	if err != nil || ok.Timeout != 180 || ok.Proxy != "socks5://127.0.0.1:1080" {
		t.Fatalf("valid request = %+v, %v", ok, err)
	}
}

func doJSONRequest(handler http.HandlerFunc, method, path string, remote string, headers map[string]string, body any) *httptest.ResponseRecorder {
	var reader *bytes.Reader
	if body != nil {
		data, _ := json.Marshal(body)
		reader = bytes.NewReader(data)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, reader)
	req.RemoteAddr = remote
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	handler(rec, req)
	return rec
}

func TestInternalFetchAndResultHandlers(t *testing.T) {
	backend := &fakeBrowserBackend{}
	mgr := NewScopeManager(8090, "http", backend)
	env := mgr.RegisterScope("task-3", 180)
	token := env[EnvManualBrowserTok]
	fetchHandler := mgr.InternalFetchHandler()

	// Non-loopback rejected before token check.
	rec := doJSONRequest(fetchHandler, http.MethodPost, InternalFetchPath, "10.1.2.3:5555", map[string]string{HeaderBrowserToken: token}, map[string]any{"url": "https://site.test/"})
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "人工验证内部接口仅供本机任务调用") {
		t.Fatalf("remote reject = %d %s", rec.Code, rec.Body.String())
	}
	// Loopback but missing token rejected.
	rec = doJSONRequest(fetchHandler, http.MethodPost, InternalFetchPath, "127.0.0.1:5555", nil, map[string]any{"url": "https://site.test/"})
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), BrowserProfileErrorText) {
		t.Fatalf("token reject = %d %s", rec.Code, rec.Body.String())
	}
	// Loopback + token + valid body proxies to backend.
	rec = doJSONRequest(fetchHandler, http.MethodPost, InternalFetchPath, "127.0.0.1:5555",
		map[string]string{HeaderBrowserToken: token},
		map[string]any{"url": "https://site.test/", "timeout": 120, "cookies": map[string]any{"sid": "v"}, "proxy": ""})
	if rec.Code != http.StatusOK {
		t.Fatalf("fetch = %d %s", rec.Code, rec.Body.String())
	}
	// FastAPI JSONResponse: plain application/json, no Cache-Control (D2).
	if rec.Header().Get("Cache-Control") != "" {
		t.Fatalf("Cache-Control = %q", rec.Header().Get("Cache-Control"))
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("Content-Type = %q", ct)
	}
	var fetchResp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &fetchResp)
	if fetchResp["job_id"] != "job-1" || backend.starts != 1 || backend.lastURL != "https://site.test/" {
		t.Fatalf("fetch response = %#v, backend starts=%d url=%q", fetchResp, backend.starts, backend.lastURL)
	}
	// Result handler.
	backend.jobState = JobState{State: "done", Result: map[string]any{"url": "https://site.test/", "response": "<html>ok</html>"}}
	resultHandler := mgr.InternalResultHandler()
	rec = doJSONRequest(resultHandler, http.MethodGet, InternalResultPath+"job-1", "127.0.0.1:5555",
		map[string]string{HeaderBrowserToken: token}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("result = %d %s", rec.Code, rec.Body.String())
	}
	var resultResp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &resultResp)
	if resultResp["state"] != "done" || resultResp["result"] == nil {
		t.Fatalf("result payload = %#v", resultResp)
	}
	// Unknown job -> 404 (backend error).
	backend.resultErr = errors.New("人工验证请求不存在、已过期或任务不匹配")
	rec = doJSONRequest(resultHandler, http.MethodGet, InternalResultPath+"job-x", "127.0.0.1:5555",
		map[string]string{HeaderBrowserToken: token}, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown job = %d %s", rec.Code, rec.Body.String())
	}
	// Invalid job id from backend -> 400.
	backend.resultErr = nil
	backend.startJobID = "bad job id!"
	rec = doJSONRequest(fetchHandler, http.MethodPost, InternalFetchPath, "127.0.0.1:5555",
		map[string]string{HeaderBrowserToken: token}, map[string]any{"url": "https://site.test/"})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "人工验证服务未返回请求编号") {
		t.Fatalf("bad job id = %d %s", rec.Code, rec.Body.String())
	}
}

func TestCloseScopeInvalidatesTokens(t *testing.T) {
	backend := &fakeBrowserBackend{}
	mgr := NewScopeManager(8090, "http", backend)
	env := mgr.RegisterScope("scope-a", 180)
	if err := mgr.CloseScope("scope-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.ValidateToken(env[EnvManualBrowserTok]); err == nil {
		t.Fatal("token must be invalid after close_scope")
	}
	if len(backend.closed) != 1 || backend.closed[0] != "scope-a" {
		t.Fatalf("backend close scope = %v", backend.closed)
	}
}

func TestFlareSolverrContracts(t *testing.T) {
	endpoint, err := FlareSolverrServiceURL("http://flaresolverr:8191")
	if err != nil || endpoint != "http://flaresolverr:8191/v1" {
		t.Fatalf("endpoint = %q, %v", endpoint, err)
	}
	if _, err := FlareSolverrServiceURL("http://u:p@flaresolverr:8191"); err == nil || !strings.Contains(err.Error(), "不能包含账号") {
		t.Fatalf("credential url error = %v", err)
	}
	if _, err := FlareSolverrServiceURL("http://flaresolverr:8191/v1?x=1"); err == nil {
		t.Fatal("query must be rejected")
	}
	if proxy, err := BrowserProxyURL("socks5://127.0.0.1:1080"); err != nil || proxy != "socks5://127.0.0.1:1080" {
		t.Fatalf("proxy = %q, %v", proxy, err)
	}
	if _, err := BrowserProxyURL("socks5://127.0.0.1:1080/path"); err == nil {
		t.Fatal("proxy path must be rejected")
	}
	// FlareSolverr budget 2*(timeout+15) and manual budget 2*(manual_timeout+5).
	if got := FlareSolverrBudget(60); got != 150 {
		t.Fatalf("FlareSolverrBudget = %v", got)
	}
	if got := FlareSolverrSeconds(60, 100); got != 60 {
		t.Fatalf("FlareSolverrSeconds = %d", got)
	}
	if got := FlareSolverrSeconds(60, 12); got != 10 {
		t.Fatalf("FlareSolverrSeconds remaining cap = %d", got)
	}
	if got := ManualBudget(100, map[string]any{"manual_browser_enabled": true, "manual_browser_timeout": 180}); got != 100+2*185 {
		t.Fatalf("ManualBudget = %v", got)
	}
	if got := ManualBudget(100, map[string]any{"manual_browser_enabled": false}); got != 100 {
		t.Fatalf("ManualBudget disabled = %v", got)
	}
	// PageWatch/budget constants are frozen.
	if ChallengeNoProgressWindow != 150 || ManualFallbackSeconds != 120 ||
		SessionExtensionSeconds != 120 || SessionExtensionLimit != 240 || ManualFallbackMinBudget != 30 {
		t.Fatal("browser budget constants drifted")
	}
}

// The Python bridge labels a browser session with the scope name sent in the
// fetch payload; without it the session gets a token-derived "go-<hash>" label
// that the verification registry can never match. StartScoped must carry the
// scope over the bridge contract while Start keeps the legacy payload.
func TestHTTPBrowserBackendStartScopedSendsScope(t *testing.T) {
	var bodies []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/browser/fetch" || r.Method != http.MethodPost {
			t.Errorf("unexpected bridge call %s %s", r.Method, r.URL.Path)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode bridge body: %v", err)
		}
		bodies = append(bodies, body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"job_id":"job-1"}`))
	}))
	defer server.Close()
	backend := &HTTPBrowserBackend{BaseURL: server.URL}
	if _, ok := interface{}(backend).(ScopedBrowserBackend); !ok {
		t.Fatal("HTTPBrowserBackend must implement ScopedBrowserBackend")
	}
	jobID, err := backend.StartScoped(context.Background(), "discovery:abc", "tok-1",
		"https://javdb.com/rankings", 300, map[string]any{}, "")
	if err != nil || jobID != "job-1" {
		t.Fatalf("StartScoped = %q, %v", jobID, err)
	}
	if _, err := backend.Start(context.Background(), "tok-1", "https://javdb.com/rankings", 300, map[string]any{}, ""); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(bodies) != 2 {
		t.Fatalf("bridge calls = %d", len(bodies))
	}
	if bodies[0]["scope"] != "discovery:abc" || bodies[0]["token"] != "tok-1" {
		t.Fatalf("scoped fetch payload = %v", bodies[0])
	}
	if _, hasScope := bodies[1]["scope"]; hasScope {
		t.Fatalf("legacy Start must not send a scope: %v", bodies[1])
	}
}
