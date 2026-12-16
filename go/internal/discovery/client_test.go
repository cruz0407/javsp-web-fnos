package discovery

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"javsp-go/internal/sidecar"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type fakeProvider struct {
	enabled bool
	cookies sidecar.Cookies
	err     error
}

func (f *fakeProvider) Enabled() bool { return f.enabled }
func (f *fakeProvider) SyncedCookies() (sidecar.Cookies, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.cookies, nil
}

func htmlResponse(status int, contentType, body string, extra map[string]string) *http.Response {
	h := http.Header{}
	h.Set("Content-Type", contentType)
	for k, v := range extra {
		h.Set(k, v)
	}
	return &http.Response{
		Status:     http.StatusText(status),
		StatusCode: status,
		Header:     h,
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    httptest.NewRequest("GET", "https://javdb.com/", nil),
	}
}

func TestResponseProblemContract(t *testing.T) {
	cases := []struct {
		status   int
		headers  map[string]string
		location string
		host     string
		hostname string
		sample   string
		wantCode string
		wantMsg  string
	}{
		{403, map[string]string{"cf-mitigated": "challenge"}, "", "javdb.com", "javdb.com", "", "challenge", "javdb.com 返回 HTTP 403（Cloudflare 人机验证，未自动绕过）"},
		{403, nil, "", "javdb.com", "javdb.com", "<html><title>Just a moment...</title></html>", "challenge", "javdb.com 返回 HTTP 403（Cloudflare 人机验证，未自动绕过）"},
		{403, nil, "", "www.f101w.com", "www.f101w.com", "<title>Just a moment...</title>", "challenge", "www.f101w.com 返回 HTTP 403（Cloudflare 人机验证，未自动绕过）；站点要求人工完成验证后才能继续读取"},
		{403, nil, "", "javdb.com", "javdb.com", "<title>Attention Required!</title>", "forbidden", "javdb.com 返回 HTTP 403（站点拒绝访问）"},
		{429, nil, "", "javdb.com", "javdb.com", "", "rate_limit", "javdb.com 返回 HTTP 429（来源站限流，请稍后重试）"},
		{302, nil, "/login", "javdb.com", "javdb.com", "", "login", "javdb.com 要求登录，当前无法读取公开搜索"},
		{401, nil, "", "javdb.com", "javdb.com", "", "login", "javdb.com 要求登录，当前无法读取公开搜索"},
		{404, nil, "", "javdb.com", "javdb.com", "", "not_indexed", "javdb.com 返回 HTTP 404（来源站未收录）"},
		{503, nil, "", "javdb.com", "javdb.com", "", "unavailable", "javdb.com 返回 HTTP 503（来源站暂不可用）"},
	}
	for _, tc := range cases {
		h := http.Header{}
		for k, v := range tc.headers {
			h.Set(k, v)
		}
		problem := ResponseProblem(tc.status, h, tc.location, tc.host, tc.hostname, tc.sample)
		if problem.Code != tc.wantCode || problem.Message != tc.wantMsg || problem.Status != tc.status {
			t.Errorf("status %d => %q/%q/%d, want %q/%q", tc.status, problem.Code, problem.Message, problem.Status, tc.wantCode, tc.wantMsg)
		}
	}
}

func TestFetchHTMLStatusMappingAndLimits(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte("<html><body>hello</body></html>"))
		case "/challenge":
			w.Header().Set("cf-mitigated", "challenge")
			w.WriteHeader(403)
		case "/challenge200":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html><title>Just a moment...</title></html>"))
		case "/rate":
			w.WriteHeader(429)
		case "/login":
			w.Header().Set("Location", "/login")
			w.WriteHeader(302)
		case "/notfound":
			w.WriteHeader(404)
		case "/redirect":
			w.Header().Set("Location", "/ok")
			w.WriteHeader(302)
		case "/json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		case "/empty":
			w.Header().Set("Content-Type", "text/html")
		default:
			w.WriteHeader(500)
		}
	}))
	defer server.Close()
	client := NewClient(ClientConfig{TrustEnv: false})
	cases := map[string]struct {
		path string
		code string
		msg  string
	}{
		"challenge":    {"/challenge", "challenge", "Cloudflare 人机验证"},
		"challenge200": {"/challenge200", "challenge", "返回 Cloudflare 人机验证页"},
		"rate":         {"/rate", "rate_limit", "HTTP 429"},
		"login":        {"/login", "login", "要求登录"},
		"notfound":     {"/notfound", "not_indexed", "HTTP 404"},
		"redirect":     {"/redirect", "login", "要求登录"},
		"json":         {"/json", "parse", "未返回 HTML"},
		"empty":        {"/empty", "empty", "返回空页面"},
	}
	for name, tc := range cases {
		_, err := client.FetchHTML(server.URL + tc.path)
		if err == nil {
			t.Errorf("%s: expected error", name)
			continue
		}
		src := sourceErrorOf(err)
		if src == nil || src.Code != tc.code || !strings.Contains(src.Message, tc.msg) {
			t.Errorf("%s: error = %v (code %v), want code %q msg containing %q", name, err, src, tc.code, tc.msg)
		}
	}
	if body, err := client.FetchHTML(server.URL + "/ok"); err != nil || !strings.Contains(body, "hello") {
		t.Fatalf("ok fetch = %q, %v", body, err)
	}
	// Offline error is not reported as a challenge.
	closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closedURL := closed.URL
	closed.Close()
	_, err := client.FetchHTML(closedURL + "/x")
	src := sourceErrorOf(err)
	if src == nil || src.Code != "offline" || strings.Contains(src.Message, "人机验证") {
		t.Fatalf("offline error = %v", err)
	}
}

func TestFetchHTMLSizeLimit(t *testing.T) {
	huge := bytes.Repeat([]byte("a"), 2*1024*1024+10)
	client := NewClient(ClientConfig{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return htmlResponse(200, "text/html", string(huge), nil), nil
	})})
	_, err := client.FetchHTML("https://javdb.com/rankings/movies?p=daily")
	if src := sourceErrorOf(err); src == nil || src.Code != "parse" || !strings.Contains(src.Message, "响应超出限制") {
		t.Fatalf("size error = %v", err)
	}
}

func TestFetchHTMLCookiesAndReferer(t *testing.T) {
	var lastHeaders http.Header
	client := NewClient(ClientConfig{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		lastHeaders = r.Header.Clone()
		return htmlResponse(200, "text/html", "<html>ok</html>", nil), nil
	})})
	provider := &fakeProvider{enabled: true, cookies: sidecar.Cookies{
		"f101w.com": {
			"sid":          {Value: "login", Domain: "f101w.com", Path: "/"},
			"cf_clearance": {Value: "clear", Domain: "f101w.com", Path: "/"},
			"__cf_bm":      {Value: "bm", Domain: "f101w.com", Path: "/"},
			"_cfuvid":      {Value: "drop", Domain: "f101w.com", Path: "/"},
			"__cf_chl_2":   {Value: "drop2", Domain: "f101w.com", Path: "/"},
		},
	}}
	passthrough := true
	client.Provider = provider
	client.Passthrough = &passthrough
	if _, err := client.FetchHTML("https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1"); err != nil {
		t.Fatal(err)
	}
	if lastHeaders.Get("Referer") != "https://www.f101w.com/cn/" {
		t.Errorf("Referer = %q", lastHeaders.Get("Referer"))
	}
	cookie := lastHeaders.Get("Cookie")
	for _, want := range []string{"sid=login", "cf_clearance=clear", "__cf_bm=bm"} {
		if !strings.Contains(cookie, want) {
			t.Errorf("Cookie = %q missing %q", cookie, want)
		}
	}
	if strings.Contains(cookie, "_cfuvid") || strings.Contains(cookie, "__cf_chl") {
		t.Errorf("in-progress challenge cookies leaked: %q", cookie)
	}
	// Passthrough disabled drops clearance cookies but keeps login cookies.
	passthrough = false
	client.Passthrough = &passthrough
	_, _ = client.FetchHTML("https://www.f101w.com/")
	cookie = lastHeaders.Get("Cookie")
	if strings.Contains(cookie, "cf_clearance") || strings.Contains(cookie, "__cf_bm") {
		t.Errorf("passthrough disabled leaked cf cookies: %q", cookie)
	}
	if !strings.Contains(cookie, "sid=login") {
		t.Errorf("login cookie missing: %q", cookie)
	}
}

func TestCookieCloudCookiesFilteringAndNotes(t *testing.T) {
	provider := &fakeProvider{enabled: false}
	if cookies, note := CookieCloudCookies("https://javdb.com/", provider, true); len(cookies) != 0 || note != "未启用 CookieCloud，无法携带站点登录 Cookie" {
		t.Fatalf("disabled = %v %q", cookies, note)
	}
	provider = &fakeProvider{enabled: true, err: errorsNew("boom")}
	if cookies, note := CookieCloudCookies("https://javdb.com/", provider, true); len(cookies) != 0 || note != "CookieCloud 同步失败，未携带站点登录 Cookie" {
		t.Fatalf("error = %v %q", cookies, note)
	}
	provider = &fakeProvider{enabled: true, cookies: sidecar.Cookies{
		"other.com": {"sid": {Value: "x", Domain: "other.com"}},
	}}
	if cookies, note := CookieCloudCookies("https://javdb.com/", provider, true); len(cookies) != 0 || note != "CookieCloud 中没有 javdb.com 的常规登录 Cookie" {
		t.Fatalf("no match = %v %q", cookies, note)
	}
	// Longest matching domain wins; usable cookie filter applies.
	provider = &fakeProvider{enabled: true, cookies: sidecar.Cookies{
		"javdb.com":     {"sid": {Value: "root", Domain: "javdb.com"}},
		"sub.javdb.com": {"sid": {Value: "sub", Domain: "sub.javdb.com"}, "cf_clearance": {Value: "cf", Domain: "sub.javdb.com"}},
	}}
	cookies, note := CookieCloudCookies("https://www.sub.javdb.com/v/x", provider, true)
	if note != "" || cookies["sid"].Value != "sub" || cookies["cf_clearance"].Value != "cf" {
		t.Fatalf("cookies = %#v note=%q", cookies, note)
	}
	cookies, _ = CookieCloudCookies("https://www.sub.javdb.com/v/x", provider, false)
	if _, ok := cookies["cf_clearance"]; ok {
		t.Fatalf("cf_clearance must drop when passthrough disabled: %#v", cookies)
	}
	if UsableCookieWith("CF_ClEARANCE", false) || !UsableCookieWith("__cf_bm", true) || UsableCookieWith("__cf_chl_tk", true) {
		t.Fatal("UsableCookieWith broken")
	}
}

func errorsNew(msg string) error { return &SourceError{Message: msg} }

func TestFetchMoreHTMLSameSiteRedirects(t *testing.T) {
	calls := []string{}
	client := NewClient(ClientConfig{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls = append(calls, r.URL.String())
		switch r.URL.Path {
		case "/en/today-hot":
			return htmlResponse(302, "text/html", "", map[string]string{"Location": "https://missav.live/en/dm123/today-hot"}), nil
		case "/en/dm123/today-hot":
			return htmlResponse(200, "text/html", "<html>page</html>", nil), nil
		case "/cross":
			return htmlResponse(302, "text/html", "", map[string]string{"Location": "https://evil.com/x"}), nil
		}
		return htmlResponse(404, "text/html", "", nil), nil
	})})
	body, err := client.FetchMoreHTML("https://missav.live/en/today-hot")
	if err != nil || !strings.Contains(body, "page") || len(calls) != 2 {
		t.Fatalf("same-site redirect = %q, %v, calls=%v", body, err, calls)
	}
	if _, err := client.FetchMoreHTML("https://missav.live/cross"); err == nil || !strings.Contains(err.Error(), "跳转到未知地址") {
		t.Fatalf("cross-site redirect error = %v", err)
	}
}

func TestIsChallengeResponseVendorRule(t *testing.T) {
	h := http.Header{}
	if IsChallengeResponse(429, h, "<title>Just a moment...</title> cloudflare") {
		t.Fatal("429 is not a challenge")
	}
	h.Set("cf-mitigated", "challenge")
	if !IsChallengeResponse(200, h, "") {
		t.Fatal("cf-mitigated challenge header must win")
	}
	h = http.Header{}
	body := "<html><title>Just a moment...</title><script src='/cdn-cgi/challenge-platform/x'></script></html>"
	if !IsChallengeResponse(403, h, body) {
		t.Fatal("challenge title + cloudflare marker must match")
	}
	if IsChallengeResponse(403, h, "<html><title>Just a moment...</title> normal page</html>") {
		t.Fatal("title without cloudflare marker must not match")
	}
	if IsChallengeResponse(404, h, body) {
		t.Fatal("404 is not classified as challenge")
	}
}

type socks5Proxy struct {
	addr      string
	received  []byte
	target    string
	forwardTo string
}

func startSocks5Proxy(t *testing.T, forwardTo string) *socks5Proxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	proxy := &socks5Proxy{addr: ln.Addr().String(), forwardTo: forwardTo}
	proxy.target = forwardTo
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go proxy.handle(conn)
		}
	}()
	return proxy
}

func (p *socks5Proxy) handle(conn net.Conn) {
	defer conn.Close()
	greeting := make([]byte, 3)
	if _, err := io.ReadFull(conn, greeting); err != nil {
		return
	}
	if greeting[0] != 0x05 || greeting[2] != 0x00 {
		return
	}
	_, _ = conn.Write([]byte{0x05, 0x00})
	head := make([]byte, 4)
	if _, err := io.ReadFull(conn, head); err != nil {
		return
	}
	var host string
	switch head[3] {
	case 0x01:
		buf := make([]byte, 4)
		_, _ = io.ReadFull(conn, buf)
		host = net.IP(buf).String()
	case 0x03:
		var length [1]byte
		_, _ = io.ReadFull(conn, length[:])
		buf := make([]byte, int(length[0]))
		_, _ = io.ReadFull(conn, buf)
		host = string(buf)
	case 0x04:
		buf := make([]byte, 16)
		_, _ = io.ReadFull(conn, buf)
		host = net.IP(buf).String()
	}
	portBuf := make([]byte, 2)
	_, _ = io.ReadFull(conn, portBuf)
	port := binary.BigEndian.Uint16(portBuf)
	_ = host
	_ = port
	upstream, err := net.DialTimeout("tcp", p.forwardTo, 2*time.Second)
	if err != nil {
		_, _ = conn.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	defer upstream.Close()
	_, _ = conn.Write([]byte{0x05, 0x00, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(upstream, conn)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(conn, upstream)
		done <- struct{}{}
	}()
	<-done
}

func TestSocks5ProxyTransport(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html>through socks</html>"))
	}))
	defer origin.Close()
	proxy := startSocks5Proxy(t, strings.TrimPrefix(origin.URL, "http://"))
	client := NewClient(ClientConfig{TrustEnv: false, Proxies: map[string]string{"all": "socks5://" + proxy.addr}})
	body, err := client.FetchHTML("http://example.invalid/page")
	if err != nil {
		t.Fatalf("socks fetch: %v", err)
	}
	if !strings.Contains(body, "through socks") {
		t.Fatalf("body = %q", body)
	}
}
