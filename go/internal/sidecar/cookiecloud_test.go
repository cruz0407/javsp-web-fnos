package sidecar

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// Fixtures generated with Python pycryptodome using the exact cookiecloud.py
// key derivation for test-only uuid/passphrase constants.
const (
	legacyFixture = "U2FsdGVkX18xMjM0NTY3OL03VA35HiwVNAbMv47JWlaJooFucQDo426agFBLMrUcOnzrFIxIVa8AY3S1XZdHJb+EhGs3tPvdEmzM4AmiL9U+x6roqovQRgPa+H0E1cP1sGWTmTEw59xYuALmueOqIQ=="
	fixedFixture  = "KB0cpBj2cf/WaPaaQ1Dazir1jbhi02gl5HvDRTyCra6qwN3kh8UtWm6Jqjax8VoEYrwxFU5qTXbl2a39tC/Q5OM9A92HweyRmZwix3R7l1jghLdn2XG4DFMiXAo63pGT"
)

func TestDecryptLegacyAndFixedIVMatchPythonFixtures(t *testing.T) {
	legacy, err := DecryptLegacy(legacyFixture, "u-123", "p-456")
	if err != nil {
		t.Fatalf("legacy decrypt: %v", err)
	}
	fixed, err := DecryptFixedIV(fixedFixture, "u-123", "p-456")
	if err != nil {
		t.Fatalf("fixed decrypt: %v", err)
	}
	for name, payload := range map[string]map[string]any{"legacy": legacy, "fixed": fixed} {
		cookieData, _ := payload["cookie_data"].(map[string]any)
		example, _ := cookieData["example.com"].(map[string]any)
		sid, _ := example["sid"].(map[string]any)
		if sid["value"] != "v1" || sid["secure"] != true {
			t.Fatalf("%s payload = %#v", name, payload)
		}
	}
	if _, err := DecryptLegacy(fixedFixture, "u-123", "p-456"); err == nil {
		t.Fatal("fixed IV payload must not decrypt as legacy")
	}
}

func TestUnpadPKCS7StrictAndTolerant(t *testing.T) {
	data := append([]byte("hello"), 11, 11, 11, 11, 11, 11, 11, 11, 11, 11, 11)
	out, err := UnpadPKCS7(data)
	if err != nil || string(out) != "hello" {
		t.Fatalf("unpad = %q, %v", out, err)
	}
	if _, err := UnpadPKCS7([]byte{}); err == nil {
		t.Fatal("empty plaintext must error")
	}
	if _, err := UnpadPKCS7([]byte{'a', 'b', 1, 2}); err == nil {
		t.Fatal("invalid padding must error")
	}
	if got := UnpadPKCS7Tolerant([]byte("raw")); string(got) != "raw" {
		t.Fatalf("tolerant unpadded = %q", got)
	}
}

func TestDecodePayloadErrorsUseChineseContract(t *testing.T) {
	body, _ := json.Marshal(map[string]any{"encrypted": fixedFixture, "crypto_type": "aes-128-cbc-fixed"})
	payload, err := DecodePayload(body, "u-123", "wrong", "auto")
	if err == nil {
		t.Fatalf("expected decrypt failure, got %#v", payload)
	}
	if !strings.Contains(err.Error(), "AES-128-CBC（固定 IV） 解密失败") && !strings.Contains(err.Error(), "解密失败") {
		t.Fatalf("unexpected error: %v", err)
	}
	// Unencrypted payload passes through.
	plain, err := DecodePayload([]byte(`{"cookie_data":{"a.com":{"n":{"value":"v"}}}}`), "u", "p", "auto")
	if err != nil || plain["cookie_data"] == nil {
		t.Fatalf("plain payload = %#v, %v", plain, err)
	}
	if _, err := DecodePayload([]byte(`[1,2]`), "u", "p", "auto"); err == nil {
		t.Fatal("array payload must be rejected")
	}
}

func TestNormalizeCookiePairsShapes(t *testing.T) {
	raw := map[string]any{
		"example.com": map[string]any{
			"sid": map[string]any{"value": "abc", "path": "/x", "secure": true, "expires": 123.5},
			"old": "flatvalue",
		},
		".other.com": []any{
			map[string]any{"name": "n1", "value": "v1", "domain": ".other.com", "session": true},
			map[string]any{"name": "__cf_bm", "value": "cf", "domain": ".other.com", "httpOnly": true},
		},
	}
	cookies := NormalizeCookiePairs(raw)
	if cookies["example.com"]["sid"].Value != "abc" || cookies["example.com"]["sid"].Path != "/x" {
		t.Fatalf("sid = %#v", cookies["example.com"]["sid"])
	}
	if cookies["example.com"]["old"].Value != "flatvalue" {
		t.Fatalf("flat = %#v", cookies["example.com"]["old"])
	}
	if cookies["other.com"]["n1"].Expires != nil {
		t.Fatalf("session cookie expires must be nil")
	}
	if !cookies["other.com"]["__cf_bm"].HTTPOnly {
		t.Fatalf("httpOnly lost")
	}
	if cookies["example.com"]["sid"].Expires != 123.5 {
		t.Fatalf("expires = %#v", cookies["example.com"]["sid"].Expires)
	}
}

func TestFetchCookieCloudHTTPAndCredentialSafety(t *testing.T) {
	var gotPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		body, _ := json.Marshal(map[string]any{"encrypted": fixedFixture, "crypto_type": "aes-128-cbc-fixed"})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	defer server.Close()
	settings := CookieCloudSettings{Enabled: true, ServerURL: server.URL, UUID: "u-123", Password: "p-456", CryptoType: "aes-128-cbc-fixed"}
	cookies, err := FetchCookieCloud(settings, 5*time.Second, server.Client())
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if gotPath != "/get/u-123" {
		t.Fatalf("path = %q", gotPath)
	}
	if cookies["example.com"]["sid"].Value != "v1" {
		t.Fatalf("cookies = %#v", cookies)
	}
	// HTTP failure must not leak credentials in error text.
	badServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer badServer.Close()
	bad := settings
	bad.ServerURL = badServer.URL
	if _, err := FetchCookieCloud(bad, 5*time.Second, badServer.Client()); err == nil || strings.Contains(err.Error(), "p-456") {
		t.Fatalf("error = %v", err)
	}
	if _, err := CookieCloudURL("ftp://x", "u"); err == nil || !strings.Contains(err.Error(), "http:// 或 https://") {
		t.Fatalf("url validation error = %v", err)
	}
	if _, err := CookieCloudURL("http://x", "  "); err == nil || !strings.Contains(err.Error(), "请填写 CookieCloud UUID") {
		t.Fatalf("uuid validation error = %v", err)
	}
}

func TestWriteCookieCloudSnapshot(t *testing.T) {
	dir := t.TempDir()
	cookies := Cookies{"a.com": {"sid": {Value: "secret", Domain: "a.com", Path: "/"}}}
	path, err := WriteCookieCloudSnapshot(dir, "task-1", cookies)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(path, "task-cookiecloud") && !strings.Contains(path, "task-cookiecloud") {
		t.Fatalf("path = %q", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Cookies
	if err := json.Unmarshal(data, &decoded); err != nil || decoded["a.com"]["sid"].Value != "secret" {
		t.Fatalf("snapshot = %s (%v)", data, err)
	}
}

func TestCookieCloudSyncStateMachine(t *testing.T) {
	now := 1000.0
	settings := CookieCloudSettings{Enabled: true, ServerURL: "http://x", UUID: "u", Password: "p", CryptoType: "auto", SyncIntervalMinutes: 30}
	fail := false
	provider := func() CookieCloudSettings { return settings }
	sync := NewCookieCloudSync(t.TempDir(), provider)
	sync.now = func() float64 { return now }
	calls := 0
	sync.fetch = func(CookieCloudSettings, time.Duration) (Cookies, error) {
		calls++
		if fail {
			return nil, &CookieCloudError{Message: "boom"}
		}
		return Cookies{"a.com": {"sid": {Value: "v", Domain: "a.com"}}}, nil
	}
	cookies, err := sync.SyncedCookies(settings, false, time.Second)
	if err != nil || cookies["a.com"]["sid"].Value != "v" {
		t.Fatalf("first sync = %#v, %v", cookies, err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d", calls)
	}
	// Cached within next_attempt window.
	now = 1500
	if _, err := sync.SyncedCookies(settings, false, time.Second); err != nil || calls != 1 {
		t.Fatalf("cache miss: calls=%d err=%v", calls, err)
	}
	// Failure records a 60s retry and generic message, never leaking error detail.
	now = 5000
	fail = true
	if _, err := sync.SyncedCookies(settings, true, time.Second); err == nil || !strings.Contains(err.Error(), "一分钟后重试") {
		t.Fatalf("failure error = %v", err)
	}
	if strings.Contains(sync.SyncStatus()["last_error"].(string), "boom") {
		t.Fatal("raw error leaked into status")
	}
	if _, err := sync.SyncedCookies(settings, false, time.Second); err == nil {
		t.Fatal("within failure window must raise cached error")
	}
	if calls != 2 {
		t.Fatalf("throttle failed: calls=%d", calls)
	}
	now = 5061
	fail = false
	if _, err := sync.SyncedCookies(settings, false, time.Second); err != nil {
		t.Fatalf("retry after 60s failed: %v", err)
	}
	if calls != 3 {
		t.Fatalf("retry calls = %d", calls)
	}
	status := sync.SyncStatus()
	if status["domains"] != 1 || status["cookies"] != 1 || status["last_sync_at"] == "" {
		t.Fatalf("status = %#v", status)
	}
	// Disabled returns empty and does not fetch.
	settings.Enabled = false
	empty, err := sync.SyncedCookies(settings, false, time.Second)
	if err != nil || len(empty) != 0 || calls != 3 {
		t.Fatalf("disabled = %#v, %v, calls=%d", empty, err, calls)
	}
}

func TestCookieCloudIdentityChangeResetsCache(t *testing.T) {
	settings := CookieCloudSettings{Enabled: true, ServerURL: "http://x", UUID: "u", Password: "p", SyncIntervalMinutes: 30}
	sync := NewCookieCloudSync(t.TempDir(), func() CookieCloudSettings { return settings })
	sync.now = func() float64 { return 100 }
	sync.fetch = func(CookieCloudSettings, time.Duration) (Cookies, error) {
		return Cookies{"a.com": {"sid": {Value: "v"}}}, nil
	}
	if _, err := sync.SyncedCookies(settings, false, time.Second); err != nil {
		t.Fatal(err)
	}
	settings.Password = "changed"
	status := sync.SyncStatus()
	if status["last_sync_at"] != "" || status["domains"] != 0 {
		t.Fatalf("identity change must clear snapshot: %#v", status)
	}
}
func TestDecryptECBPKCS7(t *testing.T) {
	const ecbFixture = "KB0cpBj2cf/WaPaaQ1Dazg/9cDjbpR5QPpRgl/1/hOD8AGS82VXMESBSOVtl2R1h2HhN8zz4qRslQR46iVlGrw=="
	out, err := DecryptECB(ecbFixture, "u-123", "p-456")
	if err != nil {
		t.Fatalf("DecryptECB: %v", err)
	}
	cookieData := out["cookie_data"].(map[string]any)
	sid := cookieData["ecb.com"].(map[string]any)["sid"].(map[string]any)
	if sid["value"] != "ecb-v" {
		t.Fatalf("decrypted = %#v", out)
	}
}
