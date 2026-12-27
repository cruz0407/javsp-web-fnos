package verif

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/discovery"
	"javsp-go/internal/httpsrv"
	"javsp-go/internal/sidecar"
	"javsp-go/internal/tasks"
)

// ---------------------------------------------------------------------------
// Fake Python browser owner (sidecar.BrowserBackend).
// ---------------------------------------------------------------------------

type fakeBrowser struct {
	mu       sync.Mutex
	starts   []fakeStart
	sessions map[string]map[string]any
	cancels  []string
	closed   []string
	// jobScript returns successive job states per call.
	pending bool
	payload map[string]any
	errMsg  string
	errCode string
	calls   int
	// scopeOf resolves the scope a token belongs to (the Go ScopeManager owns
	// the token->scope binding; the Python bridge receives the token only).
	scopeOf func(token string) string
}

type fakeStart struct {
	token   string
	url     string
	timeout float64
	cookies map[string]any
}

func newFakeBrowser() *fakeBrowser {
	return &fakeBrowser{sessions: map[string]map[string]any{}}
}

func (b *fakeBrowser) Start(ctx context.Context, token, targetURL string, timeout float64, cookies map[string]any, proxy string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.starts = append(b.starts, fakeStart{token: token, url: targetURL, timeout: timeout, cookies: cookies})
	scope := ""
	if b.scopeOf != nil {
		scope = b.scopeOf(token)
	}
	b.sessions["session-1"] = map[string]any{
		"id": "session-1", "scope": scope, "host": "javdb.com",
		"status": "waiting", "phase": "waiting", "viewable": true,
		"expires_at": float64(time.Now().Unix()) + 300,
	}
	return "job-1", nil
}

// bridgeScopeLabel mirrors scripts/go_browser_bridge.py::_bridge_scope_label:
// the Python bridge labels a session with a token-derived scope when Go does
// not pass the scope name in the fetch payload.
func bridgeScopeLabel(token string) string {
	digest := sha256.Sum256([]byte(token))
	return "go-" + hex.EncodeToString(digest[:])[:16]
}

// StartScoped lets a fake backend mimic a bridge that honours the scope name
// Go sent in the fetch payload; an empty scope keeps the legacy token-derived
// label.
func (b *fakeBrowser) StartScoped(ctx context.Context, scope, token, targetURL string, timeout float64, cookies map[string]any, proxy string) (string, error) {
	jobID, err := b.Start(ctx, token, targetURL, timeout, cookies, proxy)
	if err != nil {
		return "", err
	}
	if scope != "" {
		b.mu.Lock()
		if session := b.sessions["session-1"]; session != nil {
			session["scope"] = scope
		}
		b.mu.Unlock()
	}
	return jobID, nil
}

// setSessionPhase updates every live fake session's public phase flags.
func (b *fakeBrowser) setSessionPhase(phase string, viewable, needs bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, session := range b.sessions {
		session["status"] = phase
		session["phase"] = phase
		session["viewable"] = viewable
		session["needs_interaction"] = needs
	}
}

func (b *fakeBrowser) Result(ctx context.Context, token, jobID string) (sidecar.JobState, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls++
	if b.errMsg != "" {
		return sidecar.JobState{State: "error", Error: b.errMsg, ErrorCode: b.errCode}, nil
	}
	if b.pending {
		return sidecar.JobState{State: "pending"}, nil
	}
	return sidecar.JobState{State: "done", Result: b.payload}, nil
}

func (b *fakeBrowser) Status(ctx context.Context) ([]map[string]any, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]map[string]any, 0, len(b.sessions))
	for _, session := range b.sessions {
		out = append(out, session)
	}
	return out, nil
}

func (b *fakeBrowser) Cancel(ctx context.Context, sessionID string) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.cancels = append(b.cancels, sessionID)
	delete(b.sessions, sessionID)
	return true, nil
}

func (b *fakeBrowser) Refresh(ctx context.Context, sessionID string) (map[string]any, error) {
	return map[string]any{"ok": true}, nil
}

func (b *fakeBrowser) Extend(ctx context.Context, sessionID string) (map[string]any, error) {
	return map[string]any{"ok": true}, nil
}

func (b *fakeBrowser) BrowserActive(ctx context.Context, sessionID string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.sessions[sessionID]
	return ok
}

func (b *fakeBrowser) CloseScope(ctx context.Context, scope string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = append(b.closed, scope)
	return nil
}

// ---------------------------------------------------------------------------
// Fake CookieCloud provider.
// ---------------------------------------------------------------------------

type fakeCookies struct {
	enabled bool
	cookies sidecar.Cookies
	err     error
}

func (f *fakeCookies) Enabled() bool { return f.enabled }
func (f *fakeCookies) SyncedCookies() (sidecar.Cookies, error) {
	return f.cookies, f.err
}

// ---------------------------------------------------------------------------
// Test app.
// ---------------------------------------------------------------------------

type verifApp struct {
	t           *testing.T
	root        string
	dataDir     string
	role        string
	service     *Service
	mux         *http.ServeMux
	routeTable  map[string]httpsrv.Route
	backend     *fakeBrowser
	browser     bool
	scopes      *sidecar.ScopeManager
	cookieProv  discovery.CookieCloudProvider
	refreshes   []refreshCall
	refreshErr  map[string]error
	refreshMu   sync.Mutex
	refreshGate chan struct{}
}

type refreshCall struct{ source, period string }

func newVerifApp(t *testing.T, withBackend bool) *verifApp {
	t.Helper()
	root := t.TempDir()
	app := &verifApp{
		t: t, root: root, dataDir: filepath.Join(root, "data"), role: "admin",
		browser: withBackend, refreshErr: map[string]error{},
	}
	if err := os.MkdirAll(app.dataDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	app.routeTable = map[string]httpsrv.Route{}
	for _, route := range httpsrv.Routes() {
		app.routeTable[route.Method+" "+route.Path] = route
	}
	app.backend = newFakeBrowser()
	app.backend.scopeOf = func(token string) string {
		scope, err := app.scopes.ValidateToken(token)
		if err != nil {
			return ""
		}
		return scope
	}
	var backend sidecar.BrowserBackend
	if withBackend {
		backend = app.backend
	}
	app.scopes = sidecar.NewScopeManager(18099, "http", backend)
	app.service = New(Deps{
		DataDir: app.dataDir, Guard: app.guard,
		Scopes: app.scopes, Backend: backend,
		Cookies: app.cookieProv,
		RefreshChart: func(source, period string) (map[string]any, error) {
			if app.refreshGate != nil {
				<-app.refreshGate
			}
			app.refreshMu.Lock()
			app.refreshes = append(app.refreshes, refreshCall{source, period})
			err := app.refreshErr[source]
			app.refreshMu.Unlock()
			if err != nil {
				return nil, err
			}
			return map[string]any{"items": []any{map[string]any{"code": "ABC-001", "rank": 1}}, "stale": false, "error": ""}, nil
		},
	})
	app.mux = http.NewServeMux()
	app.service.RegisterRoutes(app.mux)
	// Mirror the browser sessions onto the adapter scope names so scope
	// filtering works with the fake backend.
	app.service.Adapter.Context = func() context.Context { return context.Background() }
	return app
}

func (a *verifApp) guard(method, path string, next http.Handler) http.Handler {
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

func (a *verifApp) request(method, path, body string) *httptest.ResponseRecorder {
	a.t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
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
	out := map[string]any{}
	for _, key := range obj.Keys() {
		item, _ := obj.Get(key)
		out[key] = item
	}
	return out
}

func detailOf(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	value := decodeObject(t, rec)
	detail, _ := value["detail"].(string)
	return detail
}

// boardHTML mirrors the Python verification test fixtures.
func boardHTML() string {
	return `<html><h3 class="main-title">Rankings</h3><div class="movie-list">` +
		`<div class="item"><a class="box" href="/v/first" title="Verified"><div class="cover">` +
		`<img src="https://c0.jdbstatic.com/covers/first.jpg"></div><div class="video-title">` +
		`<strong>ABC-001</strong></div></a></div>` +
		`</div></html>`
}

// ---------------------------------------------------------------------------
// Adapter tests.
// ---------------------------------------------------------------------------

func TestAdapterRegisterScopeStartBudgetAndCookies(t *testing.T) {
	backend := newFakeBrowser()
	scopes := sidecar.NewScopeManager(18099, "http", backend)
	backend.scopeOf = func(token string) string {
		scope, err := scopes.ValidateToken(token)
		if err != nil {
			return ""
		}
		return scope
	}
	cookies := &fakeCookies{enabled: true, cookies: sidecar.Cookies{
		"javdb.com": {
			"cf_clearance": {Value: "fixture-clearance", Domain: ".javdb.com", Path: "/", Secure: true},
			"__cf_bm":      {Value: "fixture-bm", Domain: ".javdb.com", Path: "/"},
			"_cfuvid":      {Value: "drop-me", Domain: ".javdb.com", Path: "/"},
			"session":      {Value: "login-session", Domain: "javdb.com", Path: "/"},
		},
		"other.example": {"unrelated": {Value: "x", Domain: "other.example", Path: "/"}},
	}}
	adapter := NewBrowserAdapter(scopes, backend, cookies)
	token, err := adapter.RegisterScope("discovery:abc", 300)
	if err != nil {
		t.Fatalf("RegisterScope: %v", err)
	}
	if token == "" {
		t.Fatalf("empty token")
	}
	scope, err := scopes.ValidateToken(token)
	if err != nil || scope != "discovery:abc" {
		t.Fatalf("ValidateToken scope=%q err=%v", scope, err)
	}
	url := discovery.RankingPageURL("javdb", "weekly", 1)
	jobID, err := adapter.Start(token, url, 300, map[string]any{})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if jobID != "job-1" {
		t.Fatalf("jobID = %q", jobID)
	}
	start := backend.starts[0]
	if start.url != url {
		t.Fatalf("url = %q", start.url)
	}
	if start.timeout != 300 {
		t.Fatalf("effective timeout = %v, want 300", start.timeout)
	}
	// cf_clearance/__cf_bm keep their browser metadata together with the login
	// cookie; in-progress challenge cookies (_cfuvid) and other hosts are dropped.
	for _, name := range []string{"cf_clearance", "__cf_bm", "session"} {
		if _, ok := start.cookies[name]; !ok {
			t.Fatalf("cookie %s missing from browser start: %v", name, start.cookies)
		}
	}
	for _, name := range []string{"_cfuvid", "unrelated"} {
		if _, ok := start.cookies[name]; ok {
			t.Fatalf("cookie %s must be dropped: %v", name, start.cookies)
		}
	}
	entry, _ := start.cookies["cf_clearance"].(*pyjson.OrderedMap)
	if entry == nil {
		t.Fatalf("cookie entry is not an ordered metadata dict: %v", start.cookies["cf_clearance"])
	}
	if value, _ := entry.Get("value"); value != "fixture-clearance" {
		t.Fatalf("cf_clearance value = %v", value)
	}
	// A succeeded start decrements the attempt counter (manager.start run()).
	if used, _ := scopes.Attempts("discovery:abc"); used != 0 {
		t.Fatalf("attempts used = %d, want 0", used)
	}
	// Result maps the browser job state.
	backend.payload = map[string]any{"status": 200, "url": url, "response": boardHTML()}
	result := adapter.Result(token, jobID)
	if result["state"] != "done" {
		t.Fatalf("result state = %v", result["state"])
	}
	if _, ok := result["result"].(map[string]any); !ok {
		t.Fatalf("result payload = %v", result["result"])
	}
	// Status/Cancel/CloseScope pass through.
	if sessions := adapter.Status(); len(sessions) != 1 {
		t.Fatalf("sessions = %v", sessions)
	}
	if !adapter.Cancel("session-1") {
		t.Fatalf("Cancel returned false")
	}
	if len(backend.cancels) != 1 || backend.cancels[0] != "session-1" {
		t.Fatalf("cancels = %v", backend.cancels)
	}
	if err := adapter.CloseScope("discovery:abc"); err != nil {
		t.Fatalf("CloseScope: %v", err)
	}
	if _, err := scopes.ValidateToken(token); err == nil {
		t.Fatalf("token still valid after CloseScope")
	}
	// Result on an invalid token keeps the frozen message and no error_code
	// (Python raises ValueError in manual_manager.result).
	stale := adapter.Result(token, jobID)
	if stale["state"] != "error" || stale["error"] != sidecar.BrowserProfileErrorText {
		t.Fatalf("stale result = %v", stale)
	}
	if _, hasCode := stale["error_code"]; hasCode {
		t.Fatalf("stale result must not carry an error_code: %v", stale)
	}
}

// The browser owner keys its driver-reuse decision on the cookie payload, so a
// verification round must send every continuation job the same cookies the
// first page used. Python resolves them once per round; Go re-resolved them per
// Start, which discarded the solved browser between page 1 and page 2.
func TestAdapterReusesFirstJobCookiesForContinuationPages(t *testing.T) {
	backend := newFakeBrowser()
	scopes := sidecar.NewScopeManager(18099, "http", backend)
	provider := &rotatingCookies{value: "first-clearance"}
	adapter := NewBrowserAdapter(scopes, backend, provider)
	token, err := adapter.RegisterScope("discovery:round", 300)
	if err != nil {
		t.Fatalf("RegisterScope: %v", err)
	}
	pageOne := discovery.RankingPageURL("javlibrary_top", "monthly", 1)
	pageTwo := discovery.RankingPageURL("javlibrary_top", "monthly", 2)
	if _, err := adapter.Start(token, pageOne, 15, map[string]any{}); err != nil {
		t.Fatalf("page 1 start: %v", err)
	}
	// A CookieCloud sync lands between the two pages.
	provider.value = "second-clearance"
	if _, err := adapter.Start(token, pageTwo, 15, map[string]any{}); err != nil {
		t.Fatalf("page 2 start: %v", err)
	}
	first := cookieValueOf(t, backend.starts[0].cookies, "cf_clearance")
	second := cookieValueOf(t, backend.starts[1].cookies, "cf_clearance")
	if first != "first-clearance" || second != first {
		t.Fatalf("continuation cookies = %q, %q; want both %q", first, second, "first-clearance")
	}
	// A new verification round (new token) resolves fresh cookies again.
	next, err := adapter.RegisterScope("discovery:next", 300)
	if err != nil {
		t.Fatalf("RegisterScope next: %v", err)
	}
	if _, err := adapter.Start(next, pageOne, 15, map[string]any{}); err != nil {
		t.Fatalf("next round start: %v", err)
	}
	if got := cookieValueOf(t, backend.starts[2].cookies, "cf_clearance"); got != "second-clearance" {
		t.Fatalf("next round cookie = %q, want the fresh snapshot", got)
	}
	// Explicit caller cookies stay authoritative and are remembered for the token.
	if _, err := adapter.Start(token, pageTwo, 15, map[string]any{
		"session": map[string]any{"value": "explicit", "domain": "www.f101w.com", "path": "/"},
	}); err != nil {
		t.Fatalf("explicit start: %v", err)
	}
	if _, err := adapter.Start(token, pageTwo, 15, map[string]any{}); err != nil {
		t.Fatalf("explicit continuation start: %v", err)
	}
	if got := cookieValueOf(t, backend.starts[4].cookies, "session"); got != "explicit" {
		t.Fatalf("remembered explicit cookie = %q", got)
	}
	// Closing the scope forgets the payload.
	if err := adapter.CloseScope("discovery:round"); err != nil {
		t.Fatalf("CloseScope: %v", err)
	}
	if _, ok := adapter.cachedCookies(token); ok {
		t.Fatalf("cookies for a closed scope are still cached")
	}
}

func cookieValueOf(t *testing.T, cookies map[string]any, name string) string {
	t.Helper()
	entry, ok := cookies[name]
	if !ok {
		t.Fatalf("cookie %s missing: %v", name, cookies)
	}
	switch value := entry.(type) {
	case *pyjson.OrderedMap:
		raw, _ := value.Get("value")
		return fmt.Sprint(raw)
	case map[string]any:
		return fmt.Sprint(value["value"])
	}
	return fmt.Sprint(entry)
}

// rotatingCookies returns a fresh cf_clearance value on every read, like a
// CookieCloud snapshot that syncs while a verification round is running.
type rotatingCookies struct{ value string }

func (r *rotatingCookies) Enabled() bool { return true }

func (r *rotatingCookies) SyncedCookies() (sidecar.Cookies, error) {
	return sidecar.Cookies{
		"www.f101w.com": {
			"cf_clearance": {Value: r.value, Domain: ".f101w.com", Path: "/", Secure: true},
		},
	}, nil
}

func TestAdapterWithoutBrowserFailsLoudly(t *testing.T) {
	scopes := sidecar.NewScopeManager(18099, "http", nil)
	adapter := NewBrowserAdapter(scopes, nil, nil)
	record, _, err := discovery.NewVerificationRegistry(adapter).Begin("javdb", "weekly")
	if err == nil || record != nil {
		t.Fatalf("Begin without browser succeeded: %v %v", record, err)
	}
	if err.Error() != "人工验证浏览器无法启动" {
		t.Fatalf("error = %q", err.Error())
	}
}

func TestAdapterResultMapsBrowserErrors(t *testing.T) {
	backend := newFakeBrowser()
	scopes := sidecar.NewScopeManager(18099, "http", backend)
	adapter := NewBrowserAdapter(scopes, backend, nil)
	token, err := adapter.RegisterScope("discovery:x", 300)
	if err != nil {
		t.Fatalf("RegisterScope: %v", err)
	}
	if _, err := adapter.Start(token, discovery.RankingPageURL("javdb", "weekly", 1), 300, map[string]any{}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	backend.errMsg = "人工验证请求不存在、已过期或任务不匹配"
	backend.errCode = ""
	result := adapter.Result(token, "job-1")
	if result["state"] != "error" || result["error"] != backend.errMsg {
		t.Fatalf("result = %v", result)
	}
	state, code := discovery.VerificationFailure(result["error"].(string), "")
	if state != "expired" || code != "expired" {
		t.Fatalf("failure mapping = %v/%v", state, code)
	}
	backend.errMsg = "站点安全验证一直没有可操作控件"
	backend.errCode = "stalled"
	result = adapter.Result(token, "job-1")
	state, code = discovery.VerificationFailure(result["error"].(string), "stalled")
	if state != "failed" || code != "stalled" {
		t.Fatalf("stalled mapping = %v/%v", state, code)
	}
}

// ---------------------------------------------------------------------------
// Verification endpoint tests.
// ---------------------------------------------------------------------------

func TestVerificationRoutesMatchFrozenTable(t *testing.T) {
	app := newVerifApp(t, true)
	expected := []struct {
		method string
		path   string
		auth   httpsrv.RouteAuth
	}{
		{"POST", "/api/discovery/rankings/verification", httpsrv.AuthAdmin},
		{"GET", "/api/discovery/rankings/verification/{verification_id}", httpsrv.AuthAdmin},
		{"DELETE", "/api/discovery/rankings/verification/{verification_id}", httpsrv.AuthAdmin},
		{"GET", "/api/discovery/javranking/schedule", httpsrv.AuthAdmin},
		{"PUT", "/api/discovery/javranking/schedule", httpsrv.AuthAdmin},
		{"POST", "/api/discovery/javranking/refresh", httpsrv.AuthUser},
		{"GET", "/api/sakura/market", httpsrv.AuthUser},
		{"POST", "/api/sakura/market/install/preflight", httpsrv.AuthUser},
		{"GET", "/api/sakura/plugins", httpsrv.AuthAdmin},
		{"POST", "/api/sakura/plugins/install/confirm", httpsrv.AuthUser},
		{"POST", "/api/sakura/plugins/install/preflight", httpsrv.AuthUser},
		{"GET", "/api/sakura/plugins/{plugin_id}", httpsrv.AuthAdmin},
		{"PUT", "/api/sakura/plugins/{plugin_id}", httpsrv.AuthAdmin},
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

func TestVerificationStartValidationAndAuth(t *testing.T) {
	app := newVerifApp(t, true)
	app.role = "operator"
	if rec := app.request("POST", "/api/discovery/rankings/verification", `{"source":"javdb","period":"weekly"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("operator start status = %d", rec.Code)
	}
	if rec := app.request("GET", "/api/discovery/rankings/verification/anything", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("operator read status = %d", rec.Code)
	}
	if rec := app.request("DELETE", "/api/discovery/rankings/verification/anything", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("operator cancel status = %d", rec.Code)
	}
	app.role = "admin"
	if rec := app.request("POST", "/api/discovery/rankings/verification", `{"source":"evil","period":"weekly","confirmed":true}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unsupported source status = %d body=%s", rec.Code, rec.Body.String())
	} else if detailOf(t, rec) != "该来源不支持人工验证" {
		t.Fatalf("unsupported source detail = %q", detailOf(t, rec))
	}
	if rec := app.request("POST", "/api/discovery/rankings/verification", `{"source":"javdb","period":"weekly","confirmed":true,"extra":1}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("extra key status = %d", rec.Code)
	}
	if rec := app.request("POST", "/api/discovery/rankings/verification", `{"source":"javdb"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("missing period status = %d", rec.Code)
	}
	if rec := app.request("POST", "/api/discovery/rankings/verification", `{"source":5,"period":"weekly"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("typed source status = %d", rec.Code)
	}
	if rec := app.request("GET", "/api/discovery/rankings/verification/ghost", ""); rec.Code != http.StatusNotFound ||
		detailOf(t, rec) != "人工验证请求不存在或已清理" {
		t.Fatalf("unknown id status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := app.request("DELETE", "/api/discovery/rankings/verification/ghost", ""); rec.Code != http.StatusNotFound ||
		detailOf(t, rec) != "人工验证请求不存在或已清理" {
		t.Fatalf("unknown cancel status=%d body=%s", rec.Code, rec.Body.String())
	}
}

const confirmedWeekly = `{"source":"javdb","period":"weekly","confirmed":true}`

func TestVerificationRequiresExplicitConfirmation(t *testing.T) {
	app := newVerifApp(t, true)
	for _, body := range []string{`{"source":"javdb","period":"weekly"}`, `{"source":"javdb","period":"weekly","confirmed":false}`, `{"source":"javdb","period":"weekly","confirmed":"true"}`} {
		if rec := app.request("POST", "/api/discovery/rankings/verification", body); rec.Code != 422 || len(app.backend.starts) != 0 {
			t.Fatal("unconfirmed request must be rejected without starting a browser")
		}
	}
}

func TestVerificationWithoutBrowserReportsConflict(t *testing.T) {
	app := newVerifApp(t, false)
	rec := app.request("POST", "/api/discovery/rankings/verification", confirmedWeekly)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if detailOf(t, rec) != "人工验证浏览器无法启动" {
		t.Fatalf("detail = %q", detailOf(t, rec))
	}
}

func TestVerificationEndToEndImportsVerifiedBoard(t *testing.T) {
	app := newVerifApp(t, true)
	// Real ranking cache with a challenge-raising fetch: the verified page is
	// the only source of board items.
	cachePath := filepath.Join(app.dataDir, "rankings-cache.json")
	cache := discovery.NewRankingCache(cachePath, func(url string) (string, error) {
		return "", discovery.NewSourceError("javdb.com 返回 HTTP 403（Cloudflare 人机验证，未自动绕过）", 403, "challenge")
	})
	app.service.Registry.Importer = cache
	url := discovery.RankingPageURL("javdb", "weekly", 1)
	app.backend.payload = map[string]any{"status": 200, "url": url, "response": boardHTML()}

	started := app.request("POST", "/api/discovery/rankings/verification", confirmedWeekly)
	if started.Code != http.StatusAccepted {
		t.Fatalf("start status = %d body=%s", started.Code, started.Body.String())
	}
	body := decodeObject(t, started)
	requestID, _ := body["id"].(string)
	if requestID == "" {
		t.Fatalf("missing id: %v", body)
	}
	if body["operation_id"] != requestID || body["page"] != pyjson.Number("1") || body["state"] != "starting" {
		t.Fatalf("start body = %v", body)
	}
	// Public payload key order matches _verification_public.
	wantOrder := []string{"id", "operation_id", "state", "source", "period", "page", "host",
		"session_id", "started_at", "expires_at", "version", "import_scope", "phase",
		"viewable", "needs_interaction", "terminal_reason", "error", "error_code"}
	parsed, _ := pyjson.ParseJSON(started.Body.Bytes())
	if got := parsed.(*pyjson.OrderedMap).Keys(); !equalStrings(got, wantOrder) {
		t.Fatalf("public key order = %v, want %v", got, wantOrder)
	}
	status := waitVerificationState(t, app, requestID, "done")
	if status["state"] != "done" || status["import_scope"] != "full" {
		t.Fatalf("status = %v", status)
	}
	if status["session_id"] != "session-1" {
		t.Fatalf("session_id = %v", status["session_id"])
	}
	chart, err := cache.Get("javdb", strPtr("weekly"), false)
	if err != nil {
		t.Fatalf("cache get: %v", err)
	}
	items, _ := chart["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("chart items = %v", items)
	}
	first, _ := items[0].(map[string]any)
	if first["code"] != "ABC-001" {
		t.Fatalf("item = %v", first)
	}
	if chart["operation_id"] != requestID {
		t.Fatalf("chart operation_id = %v, want %s", chart["operation_id"], requestID)
	}
	// The scope was closed after completion.
	if len(app.backend.closed) == 0 {
		t.Fatalf("scope was not closed after completion")
	}
}

func TestVerificationCancelReleasesScopeAndSession(t *testing.T) {
	app := newVerifApp(t, true)
	app.backend.pending = true
	started := app.request("POST", "/api/discovery/rankings/verification", confirmedWeekly)
	if started.Code != http.StatusAccepted {
		t.Fatalf("start status = %d body=%s", started.Code, started.Body.String())
	}
	requestID, _ := decodeObject(t, started)["id"].(string)
	// A second POST while the first session is active joins the same record.
	joined := app.request("POST", "/api/discovery/rankings/verification", confirmedWeekly)
	if joined.Code != http.StatusAccepted {
		t.Fatalf("joined status = %d body=%s", joined.Code, joined.Body.String())
	}
	if joinedID, _ := decodeObject(t, joined)["id"].(string); joinedID != requestID {
		t.Fatalf("second POST opened a second session: %s vs %s", joinedID, requestID)
	}
	if len(app.backend.starts) != 1 {
		t.Fatalf("browser starts = %d, want 1", len(app.backend.starts))
	}
	// Wait until the run loop has adopted the session id.
	deadline := time.Now().Add(2 * time.Second)
	for {
		status := decodeObject(t, app.request("GET", "/api/discovery/rankings/verification/"+requestID, ""))
		if status["session_id"] == "session-1" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("session id never appeared: %v", status)
		}
		time.Sleep(10 * time.Millisecond)
	}
	reply := app.request("DELETE", "/api/discovery/rankings/verification/"+requestID, "")
	if reply.Code != http.StatusOK {
		t.Fatalf("cancel status = %d body=%s", reply.Code, reply.Body.String())
	}
	cancelled := decodeObject(t, reply)
	if cancelled["state"] != "cancelled" || cancelled["error"] != "人工验证已取消" || cancelled["error_code"] != "cancelled" {
		t.Fatalf("cancelled = %v", cancelled)
	}
	if len(app.backend.cancels) == 0 || app.backend.cancels[0] != "session-1" {
		t.Fatalf("session cancel = %v", app.backend.cancels)
	}
	if len(app.backend.closed) == 0 {
		t.Fatalf("scope was not closed")
	}
	// A second DELETE on a terminal record returns the record unchanged.
	again := decodeObject(t, app.request("DELETE", "/api/discovery/rankings/verification/"+requestID, ""))
	if again["state"] != "cancelled" {
		t.Fatalf("second cancel = %v", again)
	}
}

func TestVerificationAutoVerifyOnRefreshChallenge(t *testing.T) {
	app := newVerifApp(t, true)
	app.backend.pending = true
	chart := map[string]any{
		"source": "javdb", "period": "weekly", "error_code": "challenge",
		"error": "javdb.com 返回 HTTP 403（Cloudflare 人机验证，未自动绕过）",
	}
	attached := app.service.Attach(chart)
	verification, _ := attached["verification"].(map[string]any)
	if verification["available"] != true || verification["host"] != "javdb.com" {
		t.Fatalf("attached verification = %v", verification)
	}
	if _, hasAuto := verification["auto"]; hasAuto {
		t.Fatalf("plain attach must not carry auto: %v", verification)
	}
	auto := app.service.MaybeAutoVerify(chart)
	verification, _ = auto["verification"].(map[string]any)
	if verification["state"] != "pending_confirmation" || verification["id"] != nil || len(app.backend.starts) != 0 {
		t.Fatal("refresh must wait for confirmation")
	}
	firstID := decodeObject(t, app.request("POST", "/api/discovery/rankings/verification", confirmedWeekly))["id"]
	if len(app.backend.starts) != 1 {
		t.Fatalf("browser starts = %d", len(app.backend.starts))
	}
	// A repeated refresh joins the active browser session.
	second := app.service.MaybeAutoVerify(chart)
	verification, _ = second["verification"].(map[string]any)
	if verification["id"] != firstID || len(app.backend.starts) != 1 {
		t.Fatalf("repeated auto verification = %v starts=%d", verification, len(app.backend.starts))
	}
	// A newer normal page supersedes the waiting verification.
	app.service.Supersede("javdb", "weekly", float64(time.Now().Unix())+60)
	status := waitVerificationState(t, app, firstID.(string), "done")
	if status["state"] != "done" {
		t.Fatalf("superseded state = %v", status)
	}
}

// Production runs the Python browser bridge by default (docker-entrypoint-go.sh
// does not set JAVSP_BROWSER_ENGINE=go). The bridge labels a session with the
// scope name Go sent in the fetch payload and falls back to a token-derived
// "go-<hash>" label when Go sends none. With the fallback the registry's
// scopeSession never matches, so the record stays state=starting / phase=""
// (frontend renders "正在启动远程浏览器，请稍候…") and never exposes session_id,
// viewable or needs_interaction: the operator cannot open the verification
// center for a session that actually waits for interaction. This test pins the
// contract end to end through the real ScopeManager and BrowserAdapter.
func TestVerificationAutoVerifyExposesLiveBridgeSession(t *testing.T) {
	app := newVerifApp(t, true)
	app.backend.pending = true
	app.backend.scopeOf = func(token string) string { return bridgeScopeLabel(token) }
	app.request("POST", "/api/discovery/rankings/verification", confirmedWeekly)
	chart := map[string]any{
		"source": "javdb", "period": "weekly", "error_code": "challenge",
		"error": "javdb.com 返回 HTTP 403（Cloudflare 人机验证，未自动绕过）",
	}
	auto := app.service.MaybeAutoVerify(chart)
	verification, _ := auto["verification"].(map[string]any)
	id, _ := verification["id"].(string)
	if id == "" {
		t.Fatalf("auto verification did not start: %v", auto)
	}
	app.backend.setSessionPhase("waiting", true, true)
	deadline := time.Now().Add(3 * time.Second)
	var body map[string]any
	for {
		body = decodeObject(t, app.request("GET", "/api/discovery/rankings/verification/"+id, ""))
		if body["session_id"] == "session-1" && body["phase"] == "waiting" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("live bridge session never surfaced on the record: %v", body)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if body["needs_interaction"] != true || body["viewable"] != true {
		t.Fatalf("interactive session flags = %v", body)
	}
	if body["state"] == "starting" {
		t.Fatalf("record still claims starting with a live session: %v", body)
	}
}

func TestVerificationAutoVerifyKeepsChallengeWithoutBrowser(t *testing.T) {
	app := newVerifApp(t, false)
	chart := map[string]any{"source": "javdb", "period": "weekly", "error_code": "challenge"}
	auto := app.service.MaybeAutoVerify(chart)
	verification, _ := auto["verification"].(map[string]any)
	if verification["available"] != true {
		t.Fatalf("verification = %v", verification)
	}
	if _, hasAuto := verification["auto"]; hasAuto {
		t.Fatalf("browser failure must keep the plain challenge entry: %v", verification)
	}
	if _, hasID := verification["id"]; hasID {
		t.Fatalf("browser failure must not expose an id: %v", verification)
	}
}

func TestVerificationExpiredReportsMappedState(t *testing.T) {
	app := newVerifApp(t, true)
	app.backend.errMsg = "人工验证请求不存在、已过期或任务不匹配"
	started := app.request("POST", "/api/discovery/rankings/verification", confirmedWeekly)
	if started.Code != http.StatusAccepted {
		t.Fatalf("start status = %d body=%s", started.Code, started.Body.String())
	}
	requestID, _ := decodeObject(t, started)["id"].(string)
	status := waitVerificationState(t, app, requestID, "expired")
	if status["state"] != "expired" || status["error_code"] != "expired" {
		t.Fatalf("status = %v", status)
	}
	if status["terminal_reason"] != "expired" {
		t.Fatalf("terminal_reason = %v", status["terminal_reason"])
	}
}

func waitVerificationState(t *testing.T, app *verifApp, id string, wanted ...string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		rec := app.request("GET", "/api/discovery/rankings/verification/"+id, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status probe failed: %d %s", rec.Code, rec.Body.String())
		}
		body := decodeObject(t, rec)
		state, _ := body["state"].(string)
		for _, want := range wanted {
			if state == want {
				return body
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("verification never reached %v: %v", wanted, body)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// ---------------------------------------------------------------------------
// javranking tests.
// ---------------------------------------------------------------------------

func TestJavRankingScheduleDefaultsAndConfigure(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	store := tasks.NewDataStore(dataDir)
	fixed := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	sync := NewJavRankingSync(filepath.Join(dataDir, fileSJavRankingSchedule()), nil, nil, store)
	sync.Clock = func() time.Time { return fixed }
	sync.Location = time.UTC

	settings := sync.Settings()
	if settings.Enabled || settings.Cron != JavRankingDefaultCron || settings.Refreshing {
		t.Fatalf("defaults = %+v", settings)
	}
	if settings.LastRunAt != nil || settings.NextRunAt != nil || settings.LastResult != "" || len(settings.LastFailed) != 0 {
		t.Fatalf("defaults = %+v", settings)
	}
	updated, err := sync.Configure(true, " 20 4 * * 1 ")
	if err != nil {
		t.Fatalf("configure: %v", err)
	}
	if !updated.Enabled || updated.Cron != "20 4 * * 1" {
		t.Fatalf("updated = %+v", updated)
	}
	// 2026-12-17 is a Thursday; the next Monday 04:20 is 2026-12-21T04:20+00:00.
	if updated.NextRunAt != "2026-12-21T04:20+00:00" {
		t.Fatalf("next_run_at = %v", updated.NextRunAt)
	}
	if _, err := sync.Configure(true, "* * *"); err == nil ||
		err.Error() != "Cron 表达式无效，请使用标准五段格式，例如：20 4 * * 1" {
		t.Fatalf("invalid cron error = %v", err)
	}
	// Empty cron falls back to the default expression.
	fallback, err := sync.Configure(false, "")
	if err != nil || fallback.Cron != JavRankingDefaultCron || fallback.Enabled {
		t.Fatalf("fallback = %+v err=%v", fallback, err)
	}
	// The schedule persists to data/javranking-schedule.json.
	reopened := NewJavRankingSync(filepath.Join(dataDir, fileSJavRankingSchedule()), nil, nil, store)
	if reopened.Settings().Cron != JavRankingDefaultCron {
		t.Fatalf("reopened cron = %q", reopened.Settings().Cron)
	}
}

func fileSJavRankingSchedule() string { return fileJavRankingSchedule }

func TestJavRankingTickAndManualRefresh(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	store := tasks.NewDataStore(dataDir)
	calls := []refreshCall{}
	var mu sync.Mutex
	fail := map[string]error{"javranking_awarded": errors.New("来源超时")}
	refresh := func(source, period string) (map[string]any, error) {
		mu.Lock()
		calls = append(calls, refreshCall{source, period})
		err := fail[source]
		mu.Unlock()
		if err != nil {
			return nil, err
		}
		return map[string]any{"items": []any{map[string]any{"code": "ABC-001", "rank": 1}}, "stale": false, "error": ""}, nil
	}
	clock := time.Date(2026, 12, 7, 4, 20, 0, 0, time.UTC)
	sync := NewJavRankingSync(filepath.Join(dataDir, fileJavRankingSchedule), refresh, nil, store)
	sync.Clock = func() time.Time { return clock }
	sync.Location = time.UTC

	// Disabled and non-matching cron submit nothing.
	if _, err := sync.Configure(false, "20 4 * * 1"); err != nil {
		t.Fatalf("configure: %v", err)
	}
	if sync.Tick(clock) {
		t.Fatalf("disabled tick started work")
	}
	if _, err := sync.Configure(true, "20 4 * * 1"); err != nil {
		t.Fatalf("configure: %v", err)
	}
	if sync.Tick(clock.Add(time.Minute)) {
		t.Fatalf("non-matching minute started work")
	}
	if len(calls) != 0 {
		t.Fatalf("calls before due = %v", calls)
	}
	// A matching minute claims the run once and fails only the broken board.
	if !sync.Tick(clock) {
		t.Fatalf("due tick did not start")
	}
	result := sync.Wait(3 * time.Second)
	if result == nil {
		t.Fatalf("refresh did not finish")
	}
	if result["message"] != "已刷新 3/4 个榜单；失败：javranking_awarded：来源超时" {
		t.Fatalf("message = %q", result["message"])
	}
	if got := len(calls); got != 4 {
		t.Fatalf("refresh calls = %d", got)
	}
	for i, board := range JavRankingBoards {
		if calls[i].source != JavRankingSourceID(board) || calls[i].period != JavRankingPeriod {
			t.Fatalf("call %d = %+v", i, calls[i])
		}
	}
	if sync.Tick(clock) {
		t.Fatalf("same minute claimed twice")
	}
	settings := sync.Settings()
	if settings.LastResult != "已刷新 3/4 个榜单；失败：javranking_awarded：来源超时" {
		t.Fatalf("last_result = %q", settings.LastResult)
	}
	if settings.LastRunAt == nil || settings.LastRunAt != "2026-12-07T04:20:00+00:00" {
		t.Fatalf("last_run_at = %v", settings.LastRunAt)
	}
	if len(settings.LastFailed) != 1 || !strings.Contains(settings.LastFailed[0].(string), "来源超时") {
		t.Fatalf("last_failed = %v", settings.LastFailed)
	}
	// Manual refresh starts work and reports "already running" while busy.
	delete(fail, "javranking_awarded")
	if !sync.RefreshAll() {
		t.Fatalf("manual refresh did not start")
	}
	if sync.RefreshAll() {
		t.Fatalf("manual refresh started twice while running")
	}
	manual := sync.Wait(3 * time.Second)
	if manual == nil || !strings.Contains(manual["message"].(string), "已刷新 4/4") {
		t.Fatalf("manual result = %v", manual)
	}
}

func TestJavRankingAllBoardsSucceedSummary(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	store := tasks.NewDataStore(dataDir)
	sync := NewJavRankingSync(filepath.Join(dataDir, fileJavRankingSchedule),
		func(source, period string) (map[string]any, error) {
			return map[string]any{"items": []any{}, "stale": false, "error": ""}, nil
		}, nil, store)
	clock := time.Date(2026, 12, 7, 4, 20, 0, 0, time.UTC)
	sync.Clock = func() time.Time { return clock }
	sync.Location = time.UTC
	if _, err := sync.Configure(true, "20 4 * * 1"); err != nil {
		t.Fatalf("configure: %v", err)
	}
	if !sync.Tick(clock) {
		t.Fatalf("tick did not start")
	}
	result := sync.Wait(3 * time.Second)
	if result == nil || result["message"] != "已刷新 4/4 个榜单" {
		t.Fatalf("result = %v", result)
	}
	if sync.Settings().LastFailed == nil || len(sync.Settings().LastFailed) != 0 {
		t.Fatalf("last_failed = %v", sync.Settings().LastFailed)
	}
}

func TestMonthIndexParsingAndMonthlyTarget(t *testing.T) {
	index := "Canonical HTML: https://javranking.cc/zh-hans/rankings/\n" +
		"- [dmm-monthly-2026-11.md](dmm-monthly-2026-11.md)\n" +
		"- [dmm-monthly-2026-10.md](dmm-monthly-2026-10.md)\n" +
		"- [dmm-monthly-2026-13.md](dmm-monthly-2026-13.md)\n"
	months, err := ParseMonthIndex(index)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !equalStrings(months, []string{"2026-11", "2026-10"}) {
		t.Fatalf("months = %v", months)
	}
	if _, err := ParseMonthIndex("no canonical\n"); err == nil || err.Error() != "未收到 JavRanking 榜单目录" {
		t.Fatalf("missing canonical error = %v", err)
	}
	if _, err := ParseMonthIndex("Canonical HTML: https://javranking.cc/zh-hans/rankings/\n"); err == nil ||
		err.Error() != "JavRanking 目录未列出 DMM 月度榜单" {
		t.Fatalf("empty index error = %v", err)
	}
	if MonthPeriod("2026-11") != "2026-11" || MonthPeriod("2026-13") != "" || MonthPeriod("2026-11-01") != "" ||
		MonthPeriod(202611) != "" || MonthPeriod("1999-01") != "" {
		t.Fatalf("MonthPeriod mismatch")
	}

	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	store := tasks.NewDataStore(dataDir)
	current := time.Date(2026, 12, 14, 4, 20, 0, 0, time.UTC)
	catalog := NewMonthlyCatalog(filepath.Join(dataDir, fileJavRankingMonths),
		func(url string) (string, error) {
			if url != JavRankingIndexURL {
				t.Errorf("unexpected index url %q", url)
			}
			return index, nil
		}, func() float64 { return float64(current.Unix()) }, store)
	catalog.TTL = 3600
	if latest := catalog.Latest(catalog.Months(false), current); latest != "2026-11" {
		t.Fatalf("latest = %q", latest)
	}
	// The directory page is cached for the TTL and persisted for restarts.
	reopened := NewMonthlyCatalog(filepath.Join(dataDir, fileJavRankingMonths), func(url string) (string, error) {
		return "", errors.New("blocked")
	}, func() float64 { return float64(current.Unix()) + 10 }, store)
	if got := reopened.Months(false); !equalStrings(got, []string{"2026-11", "2026-10"}) {
		t.Fatalf("reopened months = %v", got)
	}

	// The sync refreshes only the current or latest month (5/5 targets).
	calls := []refreshCall{}
	sync := NewJavRankingSync(filepath.Join(dataDir, fileJavRankingSchedule),
		func(source, period string) (map[string]any, error) {
			calls = append(calls, refreshCall{source, period})
			return map[string]any{"items": []any{}, "stale": false, "error": ""}, nil
		}, catalog, store)
	sync.Clock = func() time.Time { return current }
	sync.Location = time.UTC
	if _, err := sync.Configure(true, "20 4 * * 1"); err != nil {
		t.Fatalf("configure: %v", err)
	}
	if !sync.Tick(current) {
		t.Fatalf("tick did not start")
	}
	result := sync.Wait(3 * time.Second)
	if result == nil || result["message"] != "已刷新 5/5 个榜单" {
		t.Fatalf("result = %v", result)
	}
	monthlyCalls := []string{}
	for _, call := range calls {
		if call.source == JavRankingMonthlySrc {
			monthlyCalls = append(monthlyCalls, call.period)
		}
	}
	if !equalStrings(monthlyCalls, []string{"2026-11"}) {
		t.Fatalf("monthly calls = %v", monthlyCalls)
	}
	// When the current month is published, it wins.
	withCurrent := []string{"2027-01", "2026-12", "2026-11"}
	if latest := catalog.Latest(withCurrent, time.Date(2027, 1, 11, 4, 20, 0, 0, time.UTC)); latest != "2027-01" {
		t.Fatalf("current month latest = %q", latest)
	}
}

func TestJavRankingEndpointHandlers(t *testing.T) {
	app := newVerifApp(t, true)
	app.role = "operator"
	if rec := app.request("GET", "/api/discovery/javranking/schedule", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("operator GET schedule status = %d", rec.Code)
	}
	if rec := app.request("PUT", "/api/discovery/javranking/schedule", `{"enabled":true,"cron":"20 4 * * 1"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("operator PUT schedule status = %d", rec.Code)
	}
	if rec := app.request("POST", "/api/discovery/javranking/refresh", ""); rec.Code != http.StatusAccepted {
		t.Fatalf("operator refresh status = %d body=%s", rec.Code, rec.Body.String())
	}
	app.service.JavRanking.Wait(3 * time.Second)
	body := decodeObject(t, app.request("POST", "/api/discovery/javranking/refresh", ""))
	if body["refreshing"] != true || body["started"] != true {
		t.Fatalf("refresh body = %v", body)
	}
	app.service.JavRanking.Wait(3 * time.Second)

	app.role = "admin"
	get := app.request("GET", "/api/discovery/javranking/schedule", "")
	if get.Code != http.StatusOK {
		t.Fatalf("GET schedule status = %d body=%s", get.Code, get.Body.String())
	}
	settings := decodeObject(t, get)
	wantOrder := []string{"enabled", "cron", "refreshing", "last_run_key", "last_run_at",
		"last_result", "last_failed", "next_run_at"}
	parsed, _ := pyjson.ParseJSON(get.Body.Bytes())
	if got := parsed.(*pyjson.OrderedMap).Keys(); !equalStrings(got, wantOrder) {
		t.Fatalf("settings key order = %v, want %v", got, wantOrder)
	}
	if settings["cron"] != JavRankingDefaultCron || settings["enabled"] != false {
		t.Fatalf("settings = %v", settings)
	}
	put := app.request("PUT", "/api/discovery/javranking/schedule", `{"enabled":true,"cron":"20 4 * * 1"}`)
	if put.Code != http.StatusOK {
		t.Fatalf("PUT status = %d body=%s", put.Code, put.Body.String())
	}
	updated := decodeObject(t, put)
	if updated["enabled"] != true || updated["cron"] != "20 4 * * 1" || updated["next_run_at"] == nil {
		t.Fatalf("updated = %v", updated)
	}
	invalid := app.request("PUT", "/api/discovery/javranking/schedule", `{"enabled":true,"cron":"* * *"}`)
	if invalid.Code != http.StatusBadRequest ||
		detailOf(t, invalid) != "Cron 表达式无效，请使用标准五段格式，例如：20 4 * * 1" {
		t.Fatalf("invalid cron status=%d body=%s", invalid.Code, invalid.Body.String())
	}
	if rec := app.request("PUT", "/api/discovery/javranking/schedule", `{"cron":"20 4 * * 1"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("missing enabled status = %d", rec.Code)
	}
	if rec := app.request("PUT", "/api/discovery/javranking/schedule", `{"enabled":"nope"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad enabled status = %d", rec.Code)
	}
	if rec := app.request("PUT", "/api/discovery/javranking/schedule", `{"enabled":true,"cron":`+
		strings.Repeat("1", 130)+`}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("long cron status = %d", rec.Code)
	}
}

// ---------------------------------------------------------------------------
// Sakura retirement tests.
// ---------------------------------------------------------------------------

func TestSakuraRoutesAreRetiredWithGone(t *testing.T) {
	app := newVerifApp(t, true)
	routes := []struct {
		method string
		path   string
		admin  bool
	}{
		{"GET", "/api/sakura/market", false},
		{"POST", "/api/sakura/market/install/preflight", false},
		{"GET", "/api/sakura/plugins", true},
		{"POST", "/api/sakura/plugins/install/confirm", false},
		{"POST", "/api/sakura/plugins/install/preflight", false},
		{"GET", "/api/sakura/plugins/demo", true},
		{"PUT", "/api/sakura/plugins/demo", true},
	}
	for _, route := range routes {
		rec := app.request(route.method, route.path, "")
		if rec.Code != http.StatusGone {
			t.Fatalf("%s %s status = %d body=%s", route.method, route.path, rec.Code, rec.Body.String())
		}
		if detail := detailOf(t, rec); !strings.Contains(detail, "已下线") {
			t.Fatalf("%s %s detail = %q", route.method, route.path, detail)
		}
		if rec.Header().Get("X-JavSP-Retired") != "sakura" {
			t.Fatalf("%s %s missing retirement header", route.method, route.path)
		}
		if rec.Header().Get("X-JavSP-Stub") != "" {
			t.Fatalf("%s %s still carries the 501 stub header", route.method, route.path)
		}
	}
	// The frozen auth levels still apply before the retirement answer.
	app.role = "operator"
	if rec := app.request("GET", "/api/sakura/plugins", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("operator plugin management status = %d", rec.Code)
	}
	app.role = ""
	if rec := app.request("GET", "/api/sakura/market", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous market status = %d", rec.Code)
	}
}

func TestUnwiredGuardDeniesVerificationRoutes(t *testing.T) {
	root := t.TempDir()
	service := New(Deps{DataDir: filepath.Join(root, "data")})
	mux := http.NewServeMux()
	service.RegisterRoutes(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/discovery/rankings/verification",
		strings.NewReader(`{"source":"javdb","period":"weekly"}`)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unwired status = %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/sakura/market", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unwired sakura status = %d", rec.Code)
	}
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

func strPtr(value string) *string { return &value }

func equalStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}
