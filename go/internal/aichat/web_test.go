package aichat

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"javsp-go/internal/sidecar"
)

func webTestStore(t *testing.T, searchEnabled bool) *sidecar.AISettingsStore {
	t.Helper()
	store := sidecar.NewAISettingsStore(t.TempDir())
	if _, err := store.SaveSettings(map[string]any{
		"enabled": true, "provider": "compatible", "base_url": "https://llm.test/v1",
		"model": "test-model", "api_key": testAPIKey, "search_enabled": searchEnabled,
	}); err != nil {
		t.Fatal(err)
	}
	return store
}

func TestReadWebpageSanitizesDropsActiveContentAndDetectsLogin(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<html><head><title> 测试页面 </title><meta name="csrf-token" content="x"><script>evil()</script></head>
<body><div onclick="bad()" data-token="secret">Hello <a href="/next">Next</a><img src="/img.jpg"><input type="password" name="p"></div></body></html>`)
	}))
	defer server.Close()
	web := &WebClient{
		HTTPClient:    server.Client(),
		SettingsStore: webTestStore(t, true),
		PublicTarget:  func(string) bool { return true },
	}
	result, err := web.ReadWebpage(context.Background(), WebpageArgs{URL: server.URL + "/search", UseCookieCloud: false})
	if err != nil {
		t.Fatalf("ReadWebpage: %v", err)
	}
	if result["status"] != http.StatusOK || result["title"] != "测试页面" {
		t.Fatalf("status/title = %v / %v", result["status"], result["title"])
	}
	if result["access_status"] != "login_or_permission_required" || result["authentication_used"] != false {
		t.Fatalf("access=%v auth=%v", result["access_status"], result["authentication_used"])
	}
	if !strings.Contains(result["notice"].(string), "页面提示需要登录或没有访问权限") {
		t.Fatalf("notice = %v", result["notice"])
	}
	htmlText, _ := result["html"].(string)
	for _, forbidden := range []string{"<script", "evil()", "onclick", "data-token", "secret", "csrf-token"} {
		if strings.Contains(htmlText, forbidden) {
			t.Errorf("markup kept %q: %s", forbidden, htmlText)
		}
	}
	if !strings.Contains(htmlText, "Hello") {
		t.Errorf("markup lost content: %s", htmlText)
	}
	links, _ := result["links"].([]any)
	if len(links) != 1 || links[0].(map[string]any)["url"] != server.URL+"/next" {
		t.Fatalf("links=%v", result["links"])
	}
	images, _ := result["images"].([]any)
	if len(images) != 1 || images[0] != server.URL+"/img.jpg" {
		t.Fatalf("images=%v", result["images"])
	}
	text, _ := result["text"].(string)
	if strings.Contains(text, "evil") || !strings.Contains(text, "Hello") {
		t.Fatalf("text=%q", text)
	}
}

func TestReadWebpagePaginationAndNotice(t *testing.T) {
	body := "<html><head><title>长页面</title></head><body><p>" + strings.Repeat("a", 9000) + "</p></body></html>"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, body)
	}))
	defer server.Close()
	web := &WebClient{
		HTTPClient:    server.Client(),
		SettingsStore: webTestStore(t, true),
		PublicTarget:  func(string) bool { return true },
	}
	first, err := web.ReadWebpage(context.Background(), WebpageArgs{URL: server.URL, UseCookieCloud: false})
	if err != nil {
		t.Fatal(err)
	}
	if first["truncated"] != true || first["next_offset"] == nil || first["access_status"] != "page_received" {
		t.Fatalf("first page = %v", first)
	}
	if len([]rune(first["html"].(string))) != 8000 {
		t.Fatalf("first html len=%d", len([]rune(first["html"].(string))))
	}
	next, _ := toIntStrict(first["next_offset"])
	second, err := web.ReadWebpage(context.Background(), WebpageArgs{URL: server.URL, Offset: next, UseCookieCloud: false})
	if err != nil {
		t.Fatal(err)
	}
	if nextValue, _ := toIntStrict(second["offset"]); nextValue != next {
		t.Fatalf("second offset=%v want %d", second["offset"], next)
	}
	if second["html"] == first["html"] {
		t.Fatal("pagination returned the same HTML slice")
	}
}

func TestReadWebpageDisabledAndPublicTargetGuard(t *testing.T) {
	var requests int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		fmt.Fprint(w, "<html><body>ok</body></html>")
	}))
	defer server.Close()
	disabled := &WebClient{HTTPClient: server.Client(), SettingsStore: webTestStore(t, false), PublicTarget: func(string) bool { return true }}
	if _, err := disabled.ReadWebpage(context.Background(), WebpageArgs{URL: server.URL}); err == nil || err.Error() != "请先在 AI 接入中启用 AI 刮削和联网搜索" {
		t.Fatalf("disabled error = %v", err)
	}
	if atomic.LoadInt32(&requests) != 0 {
		t.Fatal("disabled web reader made a request")
	}
	// Default resolver rejects loopback/private hosts and credential URLs.
	guarded := &WebClient{HTTPClient: server.Client(), SettingsStore: webTestStore(t, true)}
	for _, raw := range []string{"http://127.0.0.1/", "http://user:pass@example.com", "file:///etc/passwd"} {
		if _, err := guarded.ReadWebpage(context.Background(), WebpageArgs{URL: raw}); err == nil || err.Error() != "只能读取公开的 HTTP 或 HTTPS 网页，不能访问本机或内网地址" {
			t.Errorf("guard(%q) error = %v", raw, err)
		}
	}
	if atomic.LoadInt32(&requests) != 0 {
		t.Fatal("guarded web reader contacted a private address")
	}
}

func TestReadWebpageRedirectLimitAnd403Message(t *testing.T) {
	var redirects int32
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/denied" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		atomic.AddInt32(&redirects, 1)
		http.Redirect(w, r, server.URL+"/loop", http.StatusFound)
	}))
	defer server.Close()
	web := &WebClient{
		HTTPClient:    server.Client(),
		SettingsStore: webTestStore(t, true),
		PublicTarget:  func(string) bool { return true },
	}
	if _, err := web.ReadWebpage(context.Background(), WebpageArgs{URL: server.URL + "/loop"}); err == nil || err.Error() != "网页重定向次数过多" {
		t.Fatalf("redirect error = %v", err)
	}
	if atomic.LoadInt32(&redirects) != 4 {
		t.Fatalf("redirect requests=%d want 4", redirects)
	}
	if _, err := web.ReadWebpage(context.Background(), WebpageArgs{URL: server.URL + "/denied"}); err == nil || err.Error() != "站点拒绝访问（HTTP 403），这不能单独证明 Cookie 失效；站点也可能需要浏览器验证或访问权限" {
		t.Fatalf("403 error = %v", err)
	}
}

func TestRedactPageTextHidesCredentials(t *testing.T) {
	secrets := map[string]bool{"abcdefghij": true}
	cleaned := redactPageText(`token=abc123&x=1 value=abcdefghij authorization: Bearer-ish`, secrets)
	if strings.Contains(cleaned, "abc123") || strings.Contains(cleaned, "abcdefghij") {
		t.Fatalf("cleaned=%q", cleaned)
	}
	if !strings.Contains(cleaned, "[已隐藏]") {
		t.Fatalf("missing redaction marker: %q", cleaned)
	}
}

func TestWebContentTypeRejected(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/binary" {
			w.Header().Set("Content-Type", "application/octet-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte{0, 1, 2})
			return
		}
		w.Header().Set("Content-Type", "text/html")
		time.Sleep(300 * time.Millisecond)
		fmt.Fprint(w, "<html></html>")
	}))
	defer server.Close()
	web := &WebClient{
		HTTPClient:    server.Client(),
		SettingsStore: webTestStore(t, true),
		PublicTarget:  func(string) bool { return true },
	}
	if _, err := web.ReadWebpage(context.Background(), WebpageArgs{URL: server.URL + "/binary"}); err == nil || err.Error() != "该地址不是 HTML 或文本网页" {
		t.Fatalf("content type error = %v", err)
	}
}
