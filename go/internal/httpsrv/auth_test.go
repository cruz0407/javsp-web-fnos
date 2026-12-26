package httpsrv

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const pbkdf2GoldenHash = "4ccd15c50dfb617e95b67de96a3cdac82948b80763306e2bd125c9e441a1792c"
const pbkdf2GoldenSalt = "0123456789abcdef0123456789abcdef"

func TestPBKDF2GoldenVectorAndFormat(t *testing.T) {
	if got := PBKDF2SHA256Hex("admin", pbkdf2GoldenSalt, 240000); got != pbkdf2GoldenHash {
		t.Fatalf("pbkdf2 sha256 mismatch:\n got %s\nwant %s", got, pbkdf2GoldenHash)
	}
	encoded := "pbkdf2_sha256$" + pbkdf2GoldenSalt + "$" + pbkdf2GoldenHash
	if !VerifyPassword("admin", encoded) {
		t.Fatal("verify_password rejected the golden vector")
	}
	if VerifyPassword("wrong", encoded) {
		t.Fatal("verify_password accepted a wrong password")
	}
	for _, bad := range []string{"", "plain", "bcrypt$salt$hash", "pbkdf2_sha256$salt$" + strings.Repeat("0", 64)} {
		if VerifyPassword("admin", bad) {
			t.Fatalf("verify_password accepted malformed encoded value %q", bad)
		}
	}
	hashed := HashPasswordWithSalt("admin", pbkdf2GoldenSalt)
	if hashed != encoded {
		t.Fatalf("hash format changed:\n got %s\nwant %s", hashed, encoded)
	}
	auto := HashPassword("admin")
	parts := strings.Split(auto, "$")
	if len(parts) != 3 || parts[0] != "pbkdf2_sha256" || len(parts[1]) != 32 {
		t.Fatalf("unexpected hash format %q", auto)
	}
	if !VerifyPassword("admin", auto) {
		t.Fatal("roundtrip verify failed")
	}
}

func TestSessionCookieNamesAndPreference(t *testing.T) {
	if SessionCookieName(true) != SESSION_COOKIE || SessionCookieName(false) != HTTP_SESSION_COOKIE {
		t.Fatal("scheme cookie names changed")
	}
	if SESSION_COOKIE != "javsp_web_session" || HTTP_SESSION_COOKIE != "javsp_web_session_http" {
		t.Fatal("historical cookie names must not change")
	}
	cookies := map[string]string{SESSION_COOKIE: "secure-token", HTTP_SESSION_COOKIE: "http-token"}
	if got := SessionToken(cookies, true); got != "secure-token" {
		t.Fatalf("https must prefer the secure cookie, got %q", got)
	}
	if got := SessionToken(cookies, false); got != "http-token" {
		t.Fatalf("http must prefer the http cookie, got %q", got)
	}
	// A pre-upgrade historical cookie remains usable over HTTP.
	if got := SessionToken(map[string]string{SESSION_COOKIE: "legacy"}, false); got != "legacy" {
		t.Fatalf("http fallback failed: %q", got)
	}
	// On HTTPS the http cookie is still accepted when the secure one is absent.
	if got := SessionToken(map[string]string{HTTP_SESSION_COOKIE: "http-token"}, true); got != "http-token" {
		t.Fatalf("https fallback failed: %q", got)
	}
}

func newAuthTestServer(t *testing.T) (*Server, *httptest.Server, *httptest.Server, *MemoryUserStore) {
	t.Helper()
	store := NewMemoryUserStore()
	if _, err := store.UpsertUser("alice", "old-password", "operator"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertUser("bob", "bob-password", "operator"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertUser("admin", "admin", "admin"); err != nil {
		t.Fatal(err)
	}
	deps := Deps{Users: store, DataDir: t.TempDir(), WebDir: t.TempDir(), TrustedProxies: map[string]bool{}}
	srv := New(deps)
	httpSrv := httptest.NewServer(srv.Handler())
	httpsSrv := httptest.NewTLSServer(srv.Handler())
	t.Cleanup(httpSrv.Close)
	t.Cleanup(httpsSrv.Close)
	return srv, httpSrv, httpsSrv, store
}

func doJSON(t *testing.T, client *http.Client, method, url string, body any, headers map[string]string) (*http.Response, []byte) {
	t.Helper()
	var reader *strings.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = strings.NewReader(string(raw))
	} else {
		reader = strings.NewReader("")
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	buf := make([]byte, 0, 4096)
	tmp := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if err != nil {
			break
		}
	}
	return resp, buf
}

func setCookieHeaders(resp *http.Response) []string {
	return resp.Header.Values("Set-Cookie")
}

func cookieNamed(resp *http.Response, name string) string {
	for _, header := range setCookieHeaders(resp) {
		if strings.HasPrefix(header, name+"=") {
			return header
		}
	}
	return ""
}

func TestLoginWritesOnlyTheCookieNameForItsScheme(t *testing.T) {
	_, httpSrv, httpsSrv, _ := newAuthTestServer(t)
	httpClient := &http.Client{}
	httpsClient := httpsSrv.Client()

	resp, body := doJSON(t, httpClient, "POST", httpSrv.URL+"/api/auth/login",
		map[string]string{"username": "alice", "password": "old-password"}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("http login status %d body %s", resp.StatusCode, body)
	}
	if string(body) != `{"username":"alice","role":"operator"}` {
		t.Fatalf("login body %s", body)
	}
	headers := setCookieHeaders(resp)
	if len(headers) != 1 {
		t.Fatalf("expected exactly one Set-Cookie, got %v", headers)
	}
	wantPrefix := HTTP_SESSION_COOKIE + "="
	if !strings.HasPrefix(headers[0], wantPrefix) {
		t.Fatalf("http login cookie %q", headers[0])
	}
	if strings.Contains(headers[0], "Secure") || strings.Contains(headers[0], SESSION_COOKIE+"=") {
		t.Fatalf("http cookie must not be Secure or use the secure name: %q", headers[0])
	}
	for _, flag := range []string{"HttpOnly", "Max-Age=43200", "Path=/", "SameSite=lax"} {
		if !strings.Contains(headers[0], flag) {
			t.Fatalf("cookie %q missing %s", headers[0], flag)
		}
	}

	resp, body = doJSON(t, httpsClient, "POST", httpsSrv.URL+"/api/auth/login",
		map[string]string{"username": "alice", "password": "old-password"}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("https login status %d body %s", resp.StatusCode, body)
	}
	headers = setCookieHeaders(resp)
	if len(headers) != 1 || !strings.HasPrefix(headers[0], SESSION_COOKIE+"=") {
		t.Fatalf("https login cookies %v", headers)
	}
	if strings.Contains(headers[0], HTTP_SESSION_COOKIE+"=") {
		t.Fatalf("https cookie used http name: %q", headers[0])
	}
	if !strings.Contains(headers[0], "Secure") {
		t.Fatalf("https cookie missing Secure: %q", headers[0])
	}
}

func TestCookiePriorityAndLogoutSemantics(t *testing.T) {
	srv, httpSrv, httpsSrv, _ := newAuthTestServer(t)
	httpClient := &http.Client{}
	httpsClient := httpsSrv.Client()

	httpsLogin, _ := doJSON(t, httpsClient, "POST", httpsSrv.URL+"/api/auth/login",
		map[string]string{"username": "alice", "password": "old-password"}, nil)
	secureToken := cookieToken(cookieNamed(httpsLogin, SESSION_COOKIE))
	httpLogin, _ := doJSON(t, httpClient, "POST", httpSrv.URL+"/api/auth/login",
		map[string]string{"username": "alice", "password": "old-password"}, nil)
	httpToken := cookieToken(cookieNamed(httpLogin, HTTP_SESSION_COOKIE))
	if secureToken == "" || httpToken == "" || secureToken == httpToken {
		t.Fatalf("expected two distinct tokens: %q %q", secureToken, httpToken)
	}
	both := SESSION_COOKIE + "=" + secureToken + "; " + HTTP_SESSION_COOKIE + "=" + httpToken
	resp, body := doJSON(t, httpsClient, "GET", httpsSrv.URL+"/api/auth/me", nil, map[string]string{"Cookie": both})
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"alice"`) {
		t.Fatalf("https me status=%d body=%s", resp.StatusCode, body)
	}
	resp, body = doJSON(t, httpClient, "GET", httpSrv.URL+"/api/auth/me", nil, map[string]string{"Cookie": both})
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"alice"`) {
		t.Fatalf("http me status=%d body=%s", resp.StatusCode, body)
	}

	// HTTP logout cannot revoke the secure session it cannot see.
	resp, _ = doJSON(t, httpClient, "POST", httpSrv.URL+"/api/auth/logout", nil,
		map[string]string{"Cookie": HTTP_SESSION_COOKIE + "=" + httpToken})
	if resp.StatusCode != 200 {
		t.Fatalf("logout status %d", resp.StatusCode)
	}
	headers := setCookieHeaders(resp)
	if len(headers) != 2 {
		t.Fatalf("logout must clear both names, got %v", headers)
	}
	secureDelete := cookieNamed(resp, SESSION_COOKIE)
	httpDelete := cookieNamed(resp, HTTP_SESSION_COOKIE)
	if !strings.Contains(secureDelete, "Max-Age=0") || !strings.Contains(secureDelete, "Secure") {
		t.Fatalf("secure delete cookie %q", secureDelete)
	}
	if !strings.Contains(httpDelete, "Max-Age=0") || strings.Contains(httpDelete, "Secure") {
		t.Fatalf("http delete cookie %q", httpDelete)
	}
	if srv.Sessions.Exists(httpToken) {
		t.Fatal("presented http session was not revoked")
	}
	if !srv.Sessions.Exists(secureToken) {
		t.Fatal("http logout revoked the unseen secure session")
	}

	// Full logout revokes every presented session.
	resp, _ = doJSON(t, httpsClient, "POST", httpsSrv.URL+"/api/auth/logout", nil, map[string]string{"Cookie": both})
	if resp.StatusCode != 200 {
		t.Fatal("https logout failed")
	}
	if srv.Sessions.Exists(httpToken) || srv.Sessions.Exists(secureToken) {
		t.Fatal("logout did not revoke both presented sessions")
	}
}

func cookieToken(header string) string {
	if header == "" {
		return ""
	}
	first := strings.SplitN(header, ";", 2)[0]
	parts := strings.SplitN(first, "=", 2)
	if len(parts) != 2 {
		return ""
	}
	return parts[1]
}

func TestAuthFailureMessagesAndRevocation(t *testing.T) {
	srv, httpSrv, _, store := newAuthTestServer(t)
	client := &http.Client{}

	// No cookie -> 未登录
	resp, body := doJSON(t, client, "GET", httpSrv.URL+"/api/auth/me", nil, nil)
	if resp.StatusCode != 401 || string(body) != `{"detail":"未登录"}` {
		t.Fatalf("unauthenticated: %d %s", resp.StatusCode, body)
	}
	// Unknown token -> 登录已过期
	resp, body = doJSON(t, client, "GET", httpSrv.URL+"/api/auth/me", nil,
		map[string]string{"Cookie": SESSION_COOKIE + "=nope"})
	if resp.StatusCode != 401 || string(body) != `{"detail":"登录已过期"}` {
		t.Fatalf("unknown token: %d %s", resp.StatusCode, body)
	}
	// Wrong password message
	resp, body = doJSON(t, client, "POST", httpSrv.URL+"/api/auth/login",
		map[string]string{"username": "alice", "password": "wrong"}, nil)
	if resp.StatusCode != 401 || string(body) != `{"detail":"用户名或密码错误"}` {
		t.Fatalf("wrong password: %d %s", resp.StatusCode, body)
	}

	// Session bound to the account snapshot: a password change revokes it.
	user, _ := store.FindUser("alice")
	token := srv.Sessions.Create(*user)
	resp, _ = doJSON(t, client, "GET", httpSrv.URL+"/api/auth/me", nil,
		map[string]string{"Cookie": SESSION_COOKIE + "=" + token})
	if resp.StatusCode != 200 {
		t.Fatal("fresh session rejected")
	}
	if _, err := store.UpsertUser("alice", "new-password", "operator"); err != nil {
		t.Fatal(err)
	}
	resp, body = doJSON(t, client, "GET", httpSrv.URL+"/api/auth/me", nil,
		map[string]string{"Cookie": SESSION_COOKIE + "=" + token})
	if resp.StatusCode != 401 || string(body) != `{"detail":"登录已失效，请重新登录"}` {
		t.Fatalf("revoked session: %d %s", resp.StatusCode, body)
	}
	if srv.Sessions.Len() != 0 {
		t.Fatalf("revoked token remained in the store: %d", srv.Sessions.Len())
	}

	// Deleted then recreated username gets a new user_id and cannot reuse a session.
	user, _ = store.FindUser("bob")
	bobToken := srv.Sessions.Create(*user)
	oldID := user.UserID
	store.DeleteUser("bob")
	if _, err := store.UpsertUser("bob", "different", "operator"); err != nil {
		t.Fatal(err)
	}
	recreated, _ := store.FindUser("bob")
	if recreated.UserID == oldID {
		t.Fatal("recreated username reused the old user_id")
	}
	resp, _ = doJSON(t, client, "GET", httpSrv.URL+"/api/auth/me", nil,
		map[string]string{"Cookie": SESSION_COOKIE + "=" + bobToken})
	if resp.StatusCode != 401 {
		t.Fatalf("recreated account reused session: %d", resp.StatusCode)
	}

	// Role changes revoke; changing back does not restore the old session.
	user, _ = store.FindUser("alice")
	t1 := srv.Sessions.Create(*user)
	if _, err := store.UpsertUser("alice", "", "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertUser("alice", "", "operator"); err != nil {
		t.Fatal(err)
	}
	resp, _ = doJSON(t, client, "GET", httpSrv.URL+"/api/auth/me", nil,
		map[string]string{"Cookie": SESSION_COOKIE + "=" + t1})
	if resp.StatusCode != 401 {
		t.Fatalf("role change did not revoke: %d", resp.StatusCode)
	}
	// No-op update keeps the session.
	user, _ = store.FindUser("alice")
	t2 := srv.Sessions.Create(*user)
	if _, err := store.UpsertUser("alice", "", "operator"); err != nil {
		t.Fatal(err)
	}
	resp, _ = doJSON(t, client, "GET", httpSrv.URL+"/api/auth/me", nil,
		map[string]string{"Cookie": SESSION_COOKIE + "=" + t2})
	if resp.StatusCode != 200 {
		t.Fatalf("no-op update revoked session: %d", resp.StatusCode)
	}

	// Expired sessions are rejected.
	expired := srv.Sessions.Create(*user)
	srv.Sessions.SetExpiryForTest(expired, 0)
	resp, body = doJSON(t, client, "GET", httpSrv.URL+"/api/auth/me", nil,
		map[string]string{"Cookie": SESSION_COOKIE + "=" + expired})
	if resp.StatusCode != 401 || string(body) != `{"detail":"登录已过期"}` {
		t.Fatalf("expired session: %d %s", resp.StatusCode, body)
	}
}

func TestRequireAdminAndOperatorMessages(t *testing.T) {
	srv, httpSrv, _, store := newAuthTestServer(t)
	client := &http.Client{}
	op, _ := store.FindUser("alice")
	opToken := srv.Sessions.Create(*op)
	admin, _ := store.FindUser("admin")
	adminToken := srv.Sessions.Create(*admin)

	// /api/users requires admin.
	resp, body := doJSON(t, client, "GET", httpSrv.URL+"/api/users", nil,
		map[string]string{"Cookie": SESSION_COOKIE + "=" + opToken})
	if resp.StatusCode != 403 || string(body) != `{"detail":"需要管理员权限"}` {
		t.Fatalf("operator admin check: %d %s", resp.StatusCode, body)
	}
	resp, body = doJSON(t, client, "GET", httpSrv.URL+"/api/users", nil,
		map[string]string{"Cookie": SESSION_COOKIE + "=" + adminToken})
	if resp.StatusCode != 200 {
		t.Fatalf("admin users: %d %s", resp.StatusCode, body)
	}
}

func TestLoginLimiterAdmission(t *testing.T) {
	now := 1000.0
	limiter := NewLoginLimiter()
	limiter.Clock = func() float64 { return now }
	fail := func(ip, user string) *HTTPError {
		release, err := limiter.Attempt(ip, user)
		if err != nil {
			return err
		}
		release(false)
		return nil
	}
	// 10 failures for one (username, IP) lock only that pair.
	for i := 0; i < 10; i++ {
		if err := fail("198.51.100.1", "alice"); err != nil {
			t.Fatalf("unexpected reject at %d: %v", i, err)
		}
	}
	err := fail("198.51.100.1", "alice")
	if err == nil || err.Status != 429 || err.Detail != "登录失败次数过多，请稍后重试" || err.Headers["Retry-After"] != "300" {
		t.Fatalf("expected 429 with Retry-After=300, got %#v", err)
	}
	// A different client IP can still authenticate the same username.
	if err := fail("203.0.113.1", "alice"); err != nil {
		t.Fatalf("different IP was locked out: %v", err)
	}
	// Another username from the saturated IP is admitted.
	if err := fail("198.51.100.1", "another"); err != nil {
		t.Fatalf("another user rejected: %v", err)
	}
	now += 300
	if err := fail("198.51.100.1", "alice"); err != nil {
		t.Fatalf("window did not expire: %v", err)
	}

	// 30 IP failures across usernames lock the IP.
	for i := 0; i < 30; i++ {
		if err := fail("198.51.100.77", fmt.Sprintf("missing-%d", i)); err != nil {
			t.Fatalf("unexpected ip reject at %d: %v", i, err)
		}
	}
	if err := fail("198.51.100.77", "alice"); err == nil || err.Status != 429 {
		t.Fatalf("ip limit not enforced: %#v", err)
	}
}

func TestLoginLimiterReservationAndMemoryBound(t *testing.T) {
	limiter := NewLoginLimiter()
	now := 1000.0
	limiter.Clock = func() float64 { return now }
	// Reserve before hashing: a pending attempt counts toward the limit.
	var releases []func(bool)
	for i := 0; i < 10; i++ {
		release, err := limiter.Attempt("203.0.113.10", "alice")
		if err != nil {
			t.Fatalf("attempt %d: %v", i, err)
		}
		releases = append(releases, release)
	}
	if _, err := limiter.Attempt("203.0.113.10", "alice"); err == nil || err.Status != 429 {
		t.Fatalf("pending reservations did not count: %#v", err)
	}
	now += 301 // in-flight reservations must not expire while hashing
	if _, err := limiter.Attempt("203.0.113.10", "alice"); err == nil || err.Status != 429 {
		t.Fatal("expired pending reservation should not admit")
	}
	for _, r := range releases {
		r(false)
	}

	// Max keys: live limits cannot be evicted.
	bounded := NewLoginLimiter()
	bounded.MaxKeys = 4
	bounded.Clock = func() float64 { return now }
	for i := 0; i < 2; i++ {
		release, err := bounded.Attempt(fmt.Sprintf("10.0.0.%d", i), fmt.Sprintf("u%d", i))
		if err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
		release(false)
	}
	if _, err := bounded.Attempt("10.0.0.9", "u9"); err == nil || err.Status != 429 {
		t.Fatalf("capacity limit bypassed: %#v", err)
	}
	if bounded.BucketCount() != 4 {
		t.Fatalf("unexpected bucket count %d", bounded.BucketCount())
	}
	now += 301
	release, err := bounded.Attempt("10.0.0.9", "u9")
	if err != nil {
		t.Fatalf("after window: %v", err)
	}
	release(true)
	if bounded.BucketCount() != 0 {
		t.Fatalf("successful expired buckets should clear, got %d", bounded.BucketCount())
	}
}

func TestLoginContextProxyTrustMatchesPython(t *testing.T) {
	trusted := map[string]bool{"192.168.0.1": true}
	ctx := func(peer, scheme string, headers map[string][]string) (string, bool) {
		target := "http://example/"
		if scheme == "https" {
			target = "https://example/"
		}
		req := httptest.NewRequest("GET", target, nil)
		req.RemoteAddr = peer + ":12345"
		for k, values := range headers {
			for _, v := range values {
				req.Header.Add(k, v)
			}
		}
		return LoginContextOf(req, trusted)
	}
	if ip, secure := ctx("192.168.0.1", "http", map[string][]string{
		"X-Real-IP": {"::ffff:198.51.100.1"}, "X-Forwarded-Proto": {"https"},
	}); ip != "198.51.100.1" || !secure {
		t.Fatalf("trusted proxy real-ip: %q %v", ip, secure)
	}
	for _, value := range []string{"bad", "1.2.3.4, 5.6.7.8", "fe80::1%eth0"} {
		if ip, secure := ctx("192.168.0.1", "http", map[string][]string{"X-Real-IP": {value}}); ip != "192.168.0.1" || secure {
			t.Fatalf("malformed x-real-ip %q: %q %v", value, ip, secure)
		}
	}
	if ip, secure := ctx("192.168.0.1", "http", map[string][]string{
		"X-Real-IP": {"1.2.3.4", "5.6.7.8"}, "X-Forwarded-Proto": {"https", "http"},
	}); ip != "192.168.0.1" || secure {
		t.Fatalf("duplicate headers: %q %v", ip, secure)
	}
	if ip, secure := ctx("127.0.0.1", "http", map[string][]string{
		"X-Forwarded-For": {"192.168.0.1"}, "X-Forwarded-Proto": {"https"},
	}); ip != "127.0.0.1" || secure {
		t.Fatalf("untrusted peer must ignore headers: %q %v", ip, secure)
	}
	if ip, secure := ctx("192.168.0.1", "https", map[string][]string{"X-Forwarded-Proto": {"http"}}); ip != "192.168.0.1" || !secure {
		t.Fatalf("direct TLS stays secure: %q %v", ip, secure)
	}
	if ip, secure := ctx("192.168.0.1", "http", map[string][]string{}); ip != "192.168.0.1" || secure {
		t.Fatalf("trusted proxy no headers: %q %v", ip, secure)
	}
	// XFF rightmost untrusted hop, across duplicate header lines.
	if ip, _ := ctx("192.168.0.1", "http", map[string][]string{"X-Forwarded-For": {"1.2.3.4, 198.51.100.7"}}); ip != "198.51.100.7" {
		t.Fatalf("xff rightmost: %q", ip)
	}
	if ip, _ := ctx("192.168.0.1", "http", map[string][]string{"X-Forwarded-For": {"1.2.3.4", "198.51.100.7"}}); ip != "198.51.100.7" {
		t.Fatalf("xff duplicate lines: %q", ip)
	}
	if ip, _ := ctx("192.168.0.1", "http", map[string][]string{
		"X-Real-IP": {"198.51.100.8"}, "X-Forwarded-For": {"1.2.3.4, 198.51.100.7"},
	}); ip != "198.51.100.8" {
		t.Fatalf("x-real-ip wins: %q", ip)
	}
	if ip, _ := ctx("192.168.0.1", "http", map[string][]string{"X-Forwarded-For": {"198.51.100.7, not-an-ip"}}); ip != "192.168.0.1" {
		t.Fatalf("malformed nearest hop: %q", ip)
	}
	if ip, _ := ctx("192.168.0.1", "http", map[string][]string{
		"X-Real-IP": {"not-an-ip"}, "X-Forwarded-For": {"198.51.100.7"},
	}); ip != "192.168.0.1" {
		t.Fatalf("invalid x-real-ip must not fall through: %q", ip)
	}
	// Empty trust set (proxy_headers=False equivalent): XFF is never trusted.
	untrustedReq := httptest.NewRequest("GET", "http://example/", nil)
	untrustedReq.RemoteAddr = "192.168.0.1:12345"
	untrustedReq.Header.Set("X-Forwarded-For", "198.51.100.7")
	untrustedReq.Header.Set("X-Forwarded-Proto", "https")
	if ip, secure := LoginContextOf(untrustedReq, map[string]bool{}); ip != "192.168.0.1" || secure {
		t.Fatalf("empty trust set trusted headers: %q %v", ip, secure)
	}
}

func TestOriginAllowedMatchesPython(t *testing.T) {
	cases := []struct {
		origin, host string
		want         bool
	}{
		{"", "example.com", true},
		{"https://example.com", "example.com", true},
		{"https://example.com", "example.com:443", true},
		{"https://example.com:443", "example.com", true},
		{"http://example.com", "example.com", true},
		{"http://example.com", "example.com:443", false},
		{"https://example.com", "example.com:8443", false},
		{"https://example.com:8443", "example.com", false},
		{"https://evil.example", "example.com", false},
		{"https://user@example.com", "example.com", false},
		{"not-a-url", "example.com", false},
	}
	for _, c := range cases {
		if got := OriginAllowed(c.origin, c.host); got != c.want {
			t.Fatalf("origin_allowed(%q, %q) = %v want %v", c.origin, c.host, got, c.want)
		}
	}
}

func TestSessionTokenIsUrlSafeAndTwelveHourTTL(t *testing.T) {
	store := NewSessionStore()
	now := time.Unix(1700000000, 0)
	store.Clock = func() time.Time { return now }
	user := User{Username: "alice", UserID: "id", AuthVersion: "v1"}
	token := store.Create(user)
	if len(token) != 43 || strings.ContainsAny(token, "+/=") {
		t.Fatalf("token should be 32 random bytes url-safe base64 without padding, got %q", token)
	}
	rec, ok := store.Lookup(token)
	if !ok || rec.UserID != "id" || rec.AuthVersion != "v1" {
		t.Fatalf("record %#v ok=%v", rec, ok)
	}
	if got := rec.Expiry - float64(now.Unix()); got != 43200 {
		t.Fatalf("expiry should be now+12h, delta=%v", got)
	}
}
