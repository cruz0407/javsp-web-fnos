package browser

import (
	"bytes"
	"testing"
)

func TestCookieAllowed(t *testing.T) {
	t.Setenv("JAVSP_CF_COOKIE_PASSTHROUGH", "1")
	meta := map[string]any{"value": "secret", "domain": ".x.com"}
	cases := []struct {
		name  string
		entry any
		want  bool
	}{
		{"sessionid", "plain", true},
		{"_cfuvid", meta, false},
		{"__cf_chl_tk", meta, false},
		{"__CF_CHL_XX", "plain", false},
		{"cf_clearance", "plain", false},
		{"__cf_bm", "plain", false},
		{"cf_clearance", meta, true},
		{"__cf_bm", meta, true},
		{"CF_CLEARANCE", meta, true},
	}
	for _, tc := range cases {
		if got := CookieAllowed(tc.name, tc.entry); got != tc.want {
			t.Errorf("CookieAllowed(%s, %T) = %v, want %v", tc.name, tc.entry, got, tc.want)
		}
	}
	t.Setenv("JAVSP_CF_COOKIE_PASSTHROUGH", "0")
	if CookieAllowed("cf_clearance", meta) {
		t.Fatal("passthrough off must drop cf_clearance metadata")
	}
	if !CookieAllowed("sessionid", "plain") {
		t.Fatal("regular cookies stay allowed with passthrough off")
	}
}

func TestCDPCookieParamsDomainBinding(t *testing.T) {
	entry := map[string]any{"value": "v", "domain": ".example.com", "path": "/forum"}
	// Exact host and subdomain keep the parent domain.
	for _, host := range []string{"example.com", "www.example.com", "a.b.example.com"} {
		p := CDPCookieParams("sid", entry, host)
		if p.Domain != ".example.com" || p.Path != "/forum" || p.Value != "v" {
			t.Fatalf("host %s: %+v", host, p)
		}
	}
	// Unrelated domain falls back to the request host.
	p := CDPCookieParams("sid", entry, "other.com")
	if p.Domain != "other.com" {
		t.Fatalf("unrelated domain = %q", p.Domain)
	}
	// A lookalike suffix is not a parent domain.
	p = CDPCookieParams("sid", map[string]any{"value": "v", "domain": "badexample.com"}, "example.com")
	if p.Domain != "example.com" {
		t.Fatalf("lookalike domain = %q", p.Domain)
	}
	// Empty/missing domain -> host; path must start with '/'.
	p = CDPCookieParams("sid", map[string]any{"value": "v", "domain": "  ", "path": "relative"}, "x.com")
	if p.Domain != "x.com" || p.Path != "/" {
		t.Fatalf("fallback params = %+v", p)
	}
	// Plain value entry: host-bound session cookie.
	p = CDPCookieParams("sid", "plainvalue", "x.com")
	if p.Name != "sid" || p.Value != "plainvalue" || p.Domain != "x.com" || p.Path != "/" {
		t.Fatalf("plain entry = %+v", p)
	}
}

func TestCDPCookieParamsMetadata(t *testing.T) {
	entry := map[string]any{
		"value": "v", "secure": true, "httpOnly": true,
		"expires": float64(1_900_000_000), "sameSite": "no_restriction",
	}
	p := CDPCookieParams("sid", entry, "x.com")
	if !p.Secure || !p.HTTPOnly || p.SameSite != "None" || p.Expires == nil || *p.Expires != 1_900_000_000 {
		t.Fatalf("metadata = %+v", p)
	}
	// expirationDate fallback; numeric strings convert like float().
	entry = map[string]any{"value": "v", "expirationDate": "1899999999.5", "sameSite": "Lax"}
	p = CDPCookieParams("sid", entry, "x.com")
	if p.Expires == nil || *p.Expires != 1899999999.5 || p.SameSite != "Lax" {
		t.Fatalf("expirationDate = %+v", p)
	}
	// bool expires is skipped; non-positive expires is skipped; bad values skip.
	for _, raw := range []any{true, float64(0), float64(-5), "not-a-number", nil} {
		entry = map[string]any{"value": "v", "expires": raw}
		p = CDPCookieParams("sid", entry, "x.com")
		if p.Expires != nil {
			t.Fatalf("expires %v (%T) must be skipped: %+v", raw, raw, p)
		}
	}
	// sameSite mapping table.
	for raw, want := range map[string]string{"strict": "Strict", "lax": "Lax", "none": "None", "no_restriction": "None", "unspecified": "", "": ""} {
		entry = map[string]any{"value": "v", "sameSite": raw}
		if p := CDPCookieParams("sid", entry, "x.com"); p.SameSite != want {
			t.Fatalf("sameSite %q = %q, want %q", raw, p.SameSite, want)
		}
	}
	// Python truthiness: non-empty strings are truthy for secure/httpOnly.
	entry = map[string]any{"value": "v", "secure": "false", "httpOnly": ""}
	p = CDPCookieParams("sid", entry, "x.com")
	if !p.Secure || p.HTTPOnly {
		t.Fatalf("truthiness = %+v", p)
	}
}

func TestCookieKey(t *testing.T) {
	a := map[string]any{"sid": map[string]any{"value": "v1", "domain": ".x.com"}, "other": "plain"}
	b := map[string]any{"other": "plain", "sid": map[string]any{"value": "v1", "domain": ".x.com"}}
	if !bytes.Equal(CookieKey(a), CookieKey(b)) {
		t.Fatal("key must be order-independent")
	}
	c := map[string]any{"sid": map[string]any{"value": "v2", "domain": ".x.com"}, "other": "plain"}
	if bytes.Equal(CookieKey(a), CookieKey(c)) {
		t.Fatal("value change must change the key")
	}
	d := map[string]any{"sid": map[string]any{"value": "v1", "domain": ".y.com"}, "other": "plain"}
	if bytes.Equal(CookieKey(a), CookieKey(d)) {
		t.Fatal("metadata change must change the key")
	}
	if bytes.Equal(CookieKey(a), CookieKey(nil)) {
		t.Fatal("empty cookies must differ")
	}
}

func TestAllowedCookieParams(t *testing.T) {
	t.Setenv("JAVSP_CF_COOKIE_PASSTHROUGH", "1")
	cookies := map[string]any{
		"z":           "last",
		"a":           "first",
		"_cfuvid":     "drop",
		"__cf_chl_tk": "drop",
		"cf_clearance": map[string]any{"value": "clear", "domain": ".x.com"},
	}
	params := AllowedCookieParams(cookies, "www.x.com")
	if len(params) != 3 {
		t.Fatalf("params = %+v", params)
	}
	if params[0].Name != "a" || params[1].Name != "cf_clearance" || params[2].Name != "z" {
		t.Fatalf("order = %+v", params)
	}
	if params[1].Domain != ".x.com" || params[0].Domain != "www.x.com" {
		t.Fatalf("domains = %+v", params)
	}
}

func TestPyStr(t *testing.T) {
	cases := []struct {
		in   any
		want string
	}{
		{nil, ""},
		{"s", "s"},
		{true, "True"},
		{false, "False"},
		{float64(1), "1.0"},
		{float64(1.5), "1.5"},
		{float64(0), "0.0"},
		{int64(7), "7"},
	}
	for _, tc := range cases {
		if got := pyStr(tc.in); got != tc.want {
			t.Errorf("pyStr(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}
}