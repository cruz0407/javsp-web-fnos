package httpsrv

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRedactConfigMasksURLsNestedCookiesAndInherited(t *testing.T) {
	value := NewOrderedMap().
		Set("network", NewOrderedMap().
			Set("proxy_server", "http://user:proxy-pass-7731@proxy.local:8080").
			Set("retry", 3)).
		Set("translator", NewOrderedMap().Set("engine", NewOrderedMap().
			Set("name", "openai").
			Set("api_key", "sk-translate-9911").
			Set("app_id", "baidu-app-5521").
			Set("url", "https://api.example.com/v1?api_key=query-key-6612&model=x"))).
		Set("crawler", NewOrderedMap().Set("cookies", NewOrderedMap().
			Set("javdb", "_jdb_session=cookie-value-4410"))).
		Set("cookies_list", []any{"plain-cookie", NewOrderedMap().Set("nested", "deep-secret")}).
		Set("enabled", true).
		Set("empty", "").
		Set("none", nil)

	redacted := redactConfig(value)
	text := string(DumpJSON(redacted))
	for _, secret := range []string{"proxy-pass-7731", "sk-translate-9911", "baidu-app-5521", "query-key-6612", "cookie-value-4410", "plain-cookie", "deep-secret"} {
		if strings.Contains(text, secret) {
			t.Fatalf("redacted config leaked %q: %s", secret, text)
		}
	}
	if got := redacted.Map("network").String("proxy_server"); got != "http://********@proxy.local:8080" {
		t.Fatalf("proxy_server = %q", got)
	}
	if got := redacted.Map("network").String("retry"); got != "3" {
		t.Fatalf("retry = %q", got)
	}
	engine := redacted.Map("translator").Map("engine")
	if engine.String("api_key") != redactedValue || engine.String("app_id") != redactedValue {
		t.Fatalf("engine credentials = %v", engine)
	}
	if got := engine.String("url"); got != "https://api.example.com/v1?api_key=********&model=x" {
		t.Fatalf("url = %q", got)
	}
	if got := redacted.Map("crawler").Map("cookies").String("javdb"); got != redactedValue {
		t.Fatalf("cookie = %q", got)
	}
	if got, _ := redacted.Get("enabled"); got != true {
		t.Fatalf("bool changed: %#v", got)
	}
	if got, _ := redacted.Get("empty"); got != "" {
		t.Fatalf("empty string changed: %#v", got)
	}
	if got, _ := redacted.Get("none"); got != nil {
		t.Fatalf("nil changed: %#v", got)
	}
}

func TestRedactURL(t *testing.T) {
	cases := map[string]string{
		"http://user:proxy-pass@proxy.local:8080":              "http://********@proxy.local:8080",
		"socks5://user:pass@127.0.0.1:1080":                    "socks5://********@127.0.0.1:1080",
		"https://api.example.com/v1?api_key=secret&model=x":    "https://api.example.com/v1?api_key=********&model=x",
		"https://api.example.com/v1?model=x&token=secret#part": "https://api.example.com/v1?model=x&token=********#part",
		"plain-text": "plain-text",
	}
	for input, want := range cases {
		if got := RedactURL(input); got != want {
			t.Errorf("RedactURL(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestPresetConvertRedactsBaseConfigForOperator(t *testing.T) {
	store := NewMemoryUserStore()
	_, _ = store.UpsertUser("admin", "pw", "admin")
	_, _ = store.UpsertUser("alice", "pw", "operator")
	dataDir := t.TempDir()
	config := `network:
  proxy_server: http://user:proxy-pass-7731@proxy.local:8080
  retry: 4
translator:
  engine:
    name: openai
    url: https://api.example.com/v1?api_key=query-key-6612&model=x
    api_key: sk-translate-9911
    model: example-model
crawler:
  cookies:
    javdb: _jdb_session=cookie-value-4410
`
	if err := os.WriteFile(filepath.Join(dataDir, "config.yml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := New(Deps{
		Users: store, DataDir: dataDir, WebDir: writeTestWeb(t),
		VendorConfigPath: vendorConfigPath(t), TrustedProxies: map[string]bool{},
	})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	client := &http.Client{}
	adminToken := newTestSession(ts.URL, store, "admin")
	userToken := newTestSession(ts.URL, store, "alice")
	adminCookie := map[string]string{"Cookie": HTTP_SESSION_COOKIE + "=" + adminToken}
	userCookie := map[string]string{"Cookie": HTTP_SESSION_COOKIE + "=" + userToken}
	secrets := []string{"proxy-pass-7731", "sk-translate-9911", "query-key-6612", "cookie-value-4410"}

	for _, body := range []map[string]any{
		{"mode": "yaml", "content": "network:\n  retry: 4\n"},
		{"mode": "form", "form": map[string]any{}},
	} {
		resp, payload := doJSON(t, client, "POST", ts.URL+"/api/presets/convert", body, userCookie)
		if resp.StatusCode != 200 {
			t.Fatalf("operator convert %v: %d %s", body, resp.StatusCode, payload)
		}
		for _, secret := range secrets {
			if strings.Contains(string(payload), secret) {
				t.Fatalf("operator convert leaked %q: %s", secret, payload)
			}
		}
		resp, payload = doJSON(t, client, "POST", ts.URL+"/api/presets/convert", body, adminCookie)
		if resp.StatusCode != 200 {
			t.Fatalf("admin convert %v: %d %s", body, resp.StatusCode, payload)
		}
		for _, secret := range secrets {
			if !strings.Contains(string(payload), secret) {
				t.Fatalf("admin convert %v missing %q: %s", body, secret, payload)
			}
		}
	}
}

func TestCredentialFilesUsePrivateMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX file modes are not meaningful on Windows")
	}
	dataDir := t.TempDir()
	if err := writeConfigContent(dataDir, "network:\n  retry: 1\n"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dataDir, "config.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("config.yml mode = %o, want 600", mode)
	}
	store, err := NewFileUserStore(filepath.Join(dataDir, "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertUser("bob", "pw", "operator"); err != nil {
		t.Fatal(err)
	}
	info, err = os.Stat(filepath.Join(dataDir, "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("users.json mode = %o, want 600", mode)
	}
}
