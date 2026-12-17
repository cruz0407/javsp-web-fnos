package sites

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"javsp-go/internal/crawlkit"
)

func TestArtworkURLStringParity(t *testing.T) {
	cases := []struct {
		name    string
		value   string
		base    string
		want    string
		wantNil bool
	}{
		{name: "empty", value: "  ", wantNil: true},
		{name: "placeholder_no_image", value: "https://example.com/no_image.jpg", wantNil: true},
		{name: "placeholder_now_printing", value: "https://example.com/now-printing/a.jpg", wantNil: true},
		{name: "relative_resolved", value: "/relative/sample2.jpg", base: "https://adult.contents.fc2.com/article/718323/",
			want: "https://adult.contents.fc2.com/relative/sample2.jpg"},
		{name: "dmm_scheme_upgrade_and_collapse", value: " http://pics.dmm.co.jp/digital//video/a.jpg?w=1#frag ",
			want: "https://pics.dmm.co.jp/digital/video/a.jpg?w=1"},
		{name: "userinfo_rejected", value: "https://user:pass@example.com/a.jpg", wantNil: true},
		{name: "non_http_rejected", value: "/tmp/local.jpg", wantNil: true},
		{name: "query_preserved", value: "https://awsimgsrc.dmm.co.jp/a.jpg?w=800", want: "https://awsimgsrc.dmm.co.jp/a.jpg?w=800"},
		{name: "other_scheme_kept", value: "https://example.com/a//b.jpg", want: "https://example.com/a/b.jpg"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := artworkURLString(tc.value, tc.base)
			if tc.wantNil {
				if got != nil {
					t.Fatalf("artworkURLString(%q) = %q, want nil", tc.value, *got)
				}
				return
			}
			if got == nil || *got != tc.want {
				t.Fatalf("artworkURLString(%q) = %v, want %q", tc.value, got, tc.want)
			}
		})
	}
}

func TestArtworkURLsDedupAndOrder(t *testing.T) {
	urls := artworkURLs([]string{
		"https://example.com/a.jpg",
		"https://example.com/no_image.jpg",
		"/relative/b.jpg",
		"https://example.com/a.jpg",
		"",
	}, "https://site.test/dir/page")
	want := []string{"https://example.com/a.jpg", "https://site.test/relative/b.jpg"}
	if strings.Join(urls, "\n") != strings.Join(want, "\n") {
		t.Fatalf("artworkURLs = %v, want %v", urls, want)
	}
}

func TestSampleImageParity(t *testing.T) {
	cases := []struct {
		name  string
		value any
		cid   string
		want  string
		nil   bool
	}{
		{
			name:  "numbered_awsimgsrc_maps_to_jp",
			value: "https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/abc123/abc123-1.jpg?w=800",
			cid:   "abc123",
			want:  "https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/abc123/abc123jp-1.jpg?w=800",
		},
		{
			name:  "numbered_awsimgsrc_without_query",
			value: "https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/abc123/abc123-12.jpg",
			cid:   "abc123",
			want:  "https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/abc123/abc123jp-12.jpg",
		},
		{
			name:  "non_numbered_unchanged",
			value: "https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/abc123/abc123jp-1.jpg",
			cid:   "abc123",
			want:  "https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/abc123/abc123jp-1.jpg",
		},
		{
			name:  "other_host_unchanged",
			value: "https://example.com/pics_dig/digital/video/abc123/abc123-1.jpg",
			cid:   "abc123",
			want:  "https://example.com/pics_dig/digital/video/abc123/abc123-1.jpg",
		},
		{name: "placeholder_nil", value: "https://example.com/no_image.jpg", cid: "abc123", nil: true},
		{name: "non_string_nil", value: 123, cid: "abc123", nil: true},
		{name: "nil_nil", value: nil, cid: "abc123", nil: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sampleImage(tc.value, tc.cid)
			if tc.nil {
				if got != nil {
					t.Fatalf("sampleImage = %q, want nil", *got)
				}
				return
			}
			if got == nil || *got != tc.want {
				t.Fatalf("sampleImage = %v, want %q", got, tc.want)
			}
		})
	}
}

func TestStrftimeToMinutesParity(t *testing.T) {
	cases := []struct {
		input string
		want  int
		ok    bool
	}{
		{"01:18:20", 78, true},
		{"00:00:20", 0, true},
		{"01:30", 1, true},  // Python round(0.5) == 0 (half to even)
		{"01:31", 2, true},  // round(0.516) == 1
		{"78:30", 78, true}, // Python round(0.5) == 0
		{"78:31", 79, true},
		{"1:2:3", 62, true},
		{" 01 : 18 : 20 ", 78, true},
		{"01", 0, false},
		{"1:2:3:4", 0, false},
		{"aa:bb", 0, false},
		{"01:", 0, false},
		{"", 0, false},
	}
	for _, tc := range cases {
		got, err := strftimeToMinutes(tc.input)
		if (err == nil) != tc.ok {
			t.Fatalf("strftimeToMinutes(%q) err=%v want ok=%v", tc.input, err, tc.ok)
		}
		if tc.ok && got != tc.want {
			t.Fatalf("strftimeToMinutes(%q) = %d, want %d", tc.input, got, tc.want)
		}
	}
}

func TestParsePythonISO8601Parity(t *testing.T) {
	cases := []struct {
		input string
		want  string
	}{
		{"2021-01-02T20:04:05Z", "2021-01-03"},
		{"2021-01-02T20:04:05+00:00", "2021-01-03"},
		{"2021-01-02T03:04:05", "2021-01-02"},
		{"2021-01-02 03:04:05", "2021-01-02"},
		{"2021-01-02T23:30:00+09:00", "2021-01-02"},
		{"2021-01-02", "2021-01-02"},
	}
	for _, tc := range cases {
		got, err := parsePythonISO8601(tc.input)
		if err != nil {
			t.Fatalf("parsePythonISO8601(%q): %v", tc.input, err)
		}
		if got.Format("2006-01-02") != tc.want {
			t.Fatalf("parsePythonISO8601(%q) = %s, want %s", tc.input, got.Format(time.RFC3339), tc.want)
		}
	}
	if _, err := parsePythonISO8601("not-a-date"); err == nil {
		t.Fatal("expected invalid date error")
	}
}

func TestPyJSONStringMatchesPythonEnsureASCII(t *testing.T) {
	got, err := pyJSONString("a<\n\u3042\U0001F600")
	if err != nil {
		t.Fatal(err)
	}
	want := `"a<\n\u3042\ud83d\ude00"`
	if got != want {
		t.Fatalf("pyJSONString = %s, want %s", got, want)
	}
}

func TestMergedCookiesCookieCloudThenExplicitOverride(t *testing.T) {
	path := filepath.Join(t.TempDir(), "task-cookiecloud.json")
	payload := map[string]any{
		"prestige-av.com": map[string]any{
			"__age_auth__": map[string]any{"value": "from-cookiecloud", "domain": ".prestige-av.com", "path": "/"},
			"extra":        map[string]any{"value": "1", "domain": ".prestige-av.com", "path": "/"},
		},
		"other.example": map[string]any{
			"ignored": map[string]any{"value": "yes"},
		},
	}
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	store := crawlkit.NewCookieStore(path)
	merged := mergedCookies(store, "https://www.prestige-av.com/goods/goods_detail.php?sku=ABP-647",
		map[string]string{"__age_auth__": "true"})
	if merged["__age_auth__"] != "true" || merged["extra"] != "1" {
		t.Fatalf("merged cookies = %v", merged)
	}
	if _, exists := merged["ignored"]; exists {
		t.Fatalf("unrelated domain cookie leaked: %v", merged)
	}
}

func TestJSONHelpersParity(t *testing.T) {
	value, err := parseJSONAny([]byte(`{"n":3725,"f":1.0,"b":true,"s":"","a":[],"o":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	obj, ok := asJSONObject(value)
	if !ok {
		t.Fatal("expected object")
	}
	if n, ok := jsonInt(obj["n"]); !ok || n != 3725 {
		t.Fatalf("jsonInt(n) = %v,%v", n, ok)
	}
	if _, ok := jsonInt(obj["f"]); ok {
		t.Fatal("float must not be Python int-isinstance")
	}
	if n, ok := jsonInt(obj["b"]); !ok || n != 1 {
		t.Fatalf("jsonInt(true) = %v,%v", n, ok)
	}
	if isTruthy(obj["s"]) || isTruthy(obj["a"]) || isTruthy(obj["o"]) || isTruthy(nil) || isTruthy(false) {
		t.Fatal("falsy JSON values misclassified")
	}
	if !isTruthy(obj["n"]) || !isTruthy(obj["b"]) || !isTruthy("x") || !isTruthy([]any{1}) {
		t.Fatal("truthy JSON values misclassified")
	}
	if _, err := parseJSONAny([]byte(`{"a":1} trailing`)); err == nil {
		t.Fatal("trailing data should be rejected like Python json.loads")
	}
}

func TestDetectChallengeHelper(t *testing.T) {
	resp := &crawlkit.Response{StatusCode: 200, Header: map[string][]string{}, Body: []byte(`<html><head><title>Just a moment...</title></head><body>cf_chl_opt cloudflare</body></html>`)}
	if err := detectChallenge("x", resp); err == nil {
		t.Fatal("expected challenge error")
	}
	resp429 := &crawlkit.Response{StatusCode: 429, Header: map[string][]string{"cf-mitigated": {"challenge"}}, Body: []byte("cf")}
	if err := detectChallenge("x", resp429); err != nil {
		t.Fatalf("429 must not be challenge: %v", err)
	}
}
