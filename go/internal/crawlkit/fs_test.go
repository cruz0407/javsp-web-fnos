package crawlkit

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestFlareSolverrSolveSuccessAndCookieFiltering(t *testing.T) {
	var captured map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&captured)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","solution":{"response":"<html>ok</html>","status":200,"url":"https://target.test/page"}}`))
	}))
	defer server.Close()
	client, err := NewFlareSolverr(FlareSolverrConfig{Endpoint: server.URL, TimeoutSeconds: 30, Proxy: "http://127.0.0.1:8888"})
	if err != nil {
		t.Fatal(err)
	}
	cookies := map[string]any{
		"cf_clearance": map[string]any{"value": "clear", "domain": ".target.test", "path": "/"},
		"dv":           "1",
		"__cf_bm":      "flat-no-metadata",
		"__cf_chl_x":   "drop",
		"_cfuvid":      "drop",
	}
	result, err := client.Solve(context.Background(), "https://target.test/movie", 30, "http://127.0.0.1:8888", cookies)
	if err != nil {
		t.Fatal(err)
	}
	if result.StatusCode != 200 || result.URL != "https://target.test/page" || result.Text() != "<html>ok</html>" {
		t.Fatalf("result = %+v", result)
	}
	if captured["cmd"] != "request.get" || captured["url"] != "https://target.test/movie" {
		t.Fatalf("payload = %v", captured)
	}
	if _, ok := captured["proxy"]; !ok {
		t.Fatalf("proxy missing from payload: %v", captured)
	}
	cookieItems, _ := captured["cookies"].([]any)
	names := map[string]map[string]any{}
	for _, item := range cookieItems {
		entry, _ := item.(map[string]any)
		names[entry["name"].(string)] = entry
	}
	if _, ok := names["_cfuvid"]; ok {
		t.Fatal("_cfuvid should be dropped")
	}
	if _, ok := names["__cf_chl_x"]; ok {
		t.Fatal("__cf_chl* should be dropped")
	}
	if _, ok := names["__cf_bm"]; ok {
		t.Fatal("flat __cf_bm without metadata should be dropped")
	}
	if names["cf_clearance"]["domain"] != ".target.test" || names["cf_clearance"]["value"] != "clear" {
		t.Fatalf("cf_clearance = %v", names["cf_clearance"])
	}
	if names["dv"]["domain"] != "target.test" || names["dv"]["value"] != "1" {
		t.Fatalf("dv = %v", names["dv"])
	}
	// Passthrough disabled drops cf_clearance metadata too.
	t.Setenv("JAVSP_CF_COOKIE_PASSTHROUGH", "0")
	captured = nil
	if _, err := client.Solve(context.Background(), "https://target.test/movie", 30, "", map[string]any{
		"cf_clearance": map[string]any{"value": "clear", "domain": ".target.test"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok := captured["cookies"]; ok {
		t.Fatalf("passthrough off should omit drop-only cookies: %v", captured)
	}
}

func TestFlareSolverrSolveErrorMapping(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		target, _ := payload["url"].(string)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(target, "service-challenge"):
			w.WriteHeader(500)
			_, _ = w.Write([]byte(`{"message":"Challenge timeout"}`))
		case strings.Contains(target, "service-other"):
			w.WriteHeader(500)
			_, _ = w.Write([]byte(`{"message":"other failure"}`))
		case strings.Contains(target, "invalid-json"):
			_, _ = w.Write([]byte(`{not-json`))
		case strings.Contains(target, "/login"):
			_, _ = w.Write([]byte(`{"status":"ok","solution":{"response":"login","status":200,"url":"https://target.test/login"}}`))
		case strings.Contains(target, "/pay"):
			_, _ = w.Write([]byte(`{"status":"ok","solution":{"response":"pay","status":200,"url":"https://target.test/pay"}}`))
		case strings.Contains(target, "rate-limit"):
			_, _ = w.Write([]byte(`{"status":"ok","solution":{"response":"429","status":429,"url":"https://target.test/x"}}`))
		case strings.Contains(target, "challenge"):
			_, _ = w.Write([]byte(`{"status":"ok","solution":{"response":"<title>Just a moment...</title> cloudflare","status":403,"url":"https://target.test/x"}}`))
		case strings.Contains(target, "status-fail"):
			_, _ = w.Write([]byte(`{"status":"error","message":"failed"}`))
		default:
			_, _ = w.Write([]byte(`{"status":"ok","solution":{}}`))
		}
	})
	server := httptest.NewServer(handler)
	defer server.Close()
	client, err := NewFlareSolverr(FlareSolverrConfig{Endpoint: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		target  string
		kind    string
		message string
	}{
		{"https://target.test/service-challenge", BrowserKindChallenge, "浏览器等待时间"},
		{"https://target.test/service-other", BrowserKindWebsite, "FlareSolverr 服务 HTTP 500"},
		{"https://target.test/invalid-json", BrowserKindWebsite, "连接失败、超时或响应无效"},
		{"https://target.test/login", BrowserKindCredential, "登录或年龄确认页"},
		{"https://target.test/pay", BrowserKindPermission, "订阅或权限页面"},
		{"https://target.test/rate-limit", BrowserKindBlocked, "HTTP 429"},
		{"https://target.test/challenge", BrowserKindChallenge, "仍被拦截或验证未完成"},
		{"https://target.test/status-fail", BrowserKindChallenge, "未取得可用页面"},
		{"https://target.test/empty", BrowserKindWebsite, "空页面或无效结果"},
	}
	for _, tc := range cases {
		_, err := client.Solve(context.Background(), tc.target, 30, "", nil)
		if err == nil {
			t.Errorf("%s: expected error", tc.target)
			continue
		}
		var solveErr *BrowserSolveError
		if !asBrowserError(err, &solveErr) {
			t.Errorf("%s: error type %T", tc.target, err)
			continue
		}
		if solveErr.Kind != tc.kind || !strings.Contains(solveErr.Reason, tc.message) {
			t.Errorf("%s: got kind=%s reason=%q, want kind=%s containing %q", tc.target, solveErr.Kind, solveErr.Reason, tc.kind, tc.message)
		}
	}
	// Remaining deadline too short.
	shortCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := client.Solve(shortCtx, "https://target.test/x", 60, "", nil); err == nil {
		t.Fatal("short deadline should fail before calling service")
	}
	// Invalid target / endpoint / proxy validation.
	if _, err := client.Solve(context.Background(), "ftp://target.test/x", 30, "", nil); err == nil {
		t.Fatal("ftp target accepted")
	}
	if _, err := NewFlareSolverr(FlareSolverrConfig{Endpoint: "ftp://x"}); err == nil {
		t.Fatal("ftp endpoint accepted")
	}
	if _, err := NewFlareSolverr(FlareSolverrConfig{Endpoint: server.URL, Proxy: "http://user:pw@127.0.0.1:1"}); err == nil {
		t.Fatal("authenticated proxy accepted")
	}
}

func asBrowserError(err error, target **BrowserSolveError) bool {
	for err != nil {
		if typed, ok := err.(*BrowserSolveError); ok {
			*target = typed
			return true
		}
		unwrapper, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = unwrapper.Unwrap()
	}
	return false
}

func TestFlareSolverrHealth(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/" {
			_, _ = w.Write([]byte(`{"msg":"FlareSolverr is ready!","version":"3.3.0"}`))
			return
		}
		_, _ = w.Write([]byte(`{"msg":"not ready","version":123}`))
	}))
	defer server.Close()
	client, _ := NewFlareSolverr(FlareSolverrConfig{Endpoint: server.URL})
	health, err := client.Health(context.Background())
	if err != nil || health["ok"] != true || health["version"] != "3.3.0" {
		t.Fatalf("health = %v, %v", health, err)
	}
	bad, _ := NewFlareSolverr(FlareSolverrConfig{Endpoint: server.URL + "/bad"})
	// /bad/v1 normalizes; health root becomes /bad/ which returns not ready.
	if _, err := bad.Health(context.Background()); err == nil || !strings.Contains(err.Error(), "就绪状态") {
		t.Fatalf("bad health err = %v", err)
	}
}

func TestManualBrowserSolvePollingAndPageReuse(t *testing.T) {
	var jobs int32
	var polls int32
	var seenToken string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenToken = r.Header.Get("X-Javsp-Browser-Token")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/manual-browser/internal/fetch":
			job := atomic.AddInt32(&jobs, 1)
			if job == 1 {
				_, _ = w.Write([]byte(`{"job_id":"job-1"}`))
			} else {
				_, _ = w.Write([]byte(`{"job_id":"job-2"}`))
			}
		case strings.HasPrefix(r.URL.Path, "/api/manual-browser/internal/result/"):
			if r.URL.Path == "/api/manual-browser/internal/result/job-1" {
				if atomic.AddInt32(&polls, 1) == 1 {
					_, _ = w.Write([]byte(`{"state":"pending"}`))
					return
				}
				_, _ = w.Write([]byte(`{"state":"done","result":{"status":200,"url":"https://target.test/page","response":"<html>manual</html>"}}`))
				return
			}
			if r.URL.Path == "/api/manual-browser/internal/result/job-2" {
				_, _ = w.Write([]byte(`{"state":"done","result":{"status":200,"url":"https://target.test/next","response":"<html>page2</html>"}}`))
				return
			}
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	manual := NewManualBrowser(ManualBrowserConfig{
		URL: server.URL + "/api/manual-browser/internal/fetch", Token: "tok-123", TimeoutSeconds: 10,
	})
	result, err := manual.Solve(context.Background(), "https://target.test/page", 5, map[string]any{"dv": "1"})
	if err != nil || result.Text() != "<html>manual</html>" || result.URL != "https://target.test/page" {
		t.Fatalf("manual solve = %+v, %v", result, err)
	}
	if seenToken != "tok-123" {
		t.Fatalf("token header = %q", seenToken)
	}
	if !manual.verified["tok-123|target.test"] {
		t.Fatalf("verified state = %v", manual.verified)
	}
	page, err := manual.Page(context.Background(), "https://target.test/next")
	if err != nil || page == nil || page.Text() != "<html>page2</html>" {
		t.Fatalf("manual page = %+v, %v", page, err)
	}
	if unverified, err := manual.Page(context.Background(), "https://other.test/x"); err != nil || unverified != nil {
		t.Fatalf("unverified page = %+v, %v", unverified, err)
	}
	if _, err := manual.Solve(context.Background(), "https://target.test/page", 5, nil); err != nil {
		t.Fatalf("second manual solve should succeed against done job: %v", err)
	}
}

func TestManualBrowserValidationAndErrors(t *testing.T) {
	// Endpoint validation mirrors flaresolverr.manual_solve.
	bad := NewManualBrowser(ManualBrowserConfig{URL: "http://example.com/api/manual-browser/internal/fetch", Token: "t"})
	if _, err := bad.Solve(context.Background(), "https://target.test/x", 5, nil); err == nil || !strings.Contains(err.Error(), "更新后的 Web 面板") {
		t.Fatalf("non-loopback endpoint err = %v", err)
	}
	noToken := NewManualBrowser(ManualBrowserConfig{URL: "http://127.0.0.1:1/api/manual-browser/internal/fetch"})
	if _, err := noToken.Solve(context.Background(), "https://target.test/x", 5, nil); err == nil || !strings.Contains(err.Error(), "更新后的 Web 面板") {
		t.Fatalf("missing token err = %v", err)
	}
	state := "error"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			_, _ = w.Write([]byte(`{"job_id":"job-x"}`))
			return
		}
		switch state {
		case "error":
			_, _ = w.Write([]byte(`{"state":"error","error":"人工验证失败原因"}`))
		case "crosshost":
			_, _ = w.Write([]byte(`{"state":"done","result":{"status":200,"url":"https://evil.test/x","response":"ok"}}`))
		case "challenge":
			_, _ = w.Write([]byte(`{"state":"done","result":{"status":200,"url":"https://target.test/x","response":"<title>Just a moment...</title> cloudflare"}}`))
		case "badstate":
			_, _ = w.Write([]byte(`{"state":"weird"}`))
		}
	}))
	defer server.Close()
	manual := NewManualBrowser(ManualBrowserConfig{URL: server.URL + "/api/manual-browser/internal/fetch", Token: "tok"})
	if _, err := manual.Solve(context.Background(), "https://target.test/x", 5, nil); err == nil || !strings.Contains(err.Error(), "人工验证失败原因") {
		t.Fatalf("error state err = %v", err)
	}
	state = "crosshost"
	if _, err := manual.Solve(context.Background(), "https://target.test/x", 5, nil); err == nil || !strings.Contains(err.Error(), "跳转到其他网站") {
		t.Fatalf("crosshost err = %v", err)
	}
	state = "challenge"
	if _, err := manual.Solve(context.Background(), "https://target.test/x", 5, nil); err == nil || !strings.Contains(err.Error(), "仍未完成") {
		t.Fatalf("challenge err = %v", err)
	}
	state = "badstate"
	if _, err := manual.Solve(context.Background(), "https://target.test/x", 5, nil); err == nil || !strings.Contains(err.Error(), "状态无效") {
		t.Fatalf("bad state err = %v", err)
	}
}
