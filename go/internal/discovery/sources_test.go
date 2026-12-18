package discovery

import (
	"strings"
	"testing"
)

func TestNormalizeCodeContract(t *testing.T) {
	cases := map[string]string{
		"abc-123":         "ABC-123",
		"ABC_123":         "ABC-123",
		"abc 123":         "ABC-123",
		"fc2-ppv-1234567": "FC2-1234567",
		"FC2_PPV_12345":   "FC2-12345",
		"N1234":           "N1234",
		"red012":          "RED012",
		"sky012":          "SKY012",
		"EX0012":          "EX0012",
		"heyDOUGA-1234":   "HEYDOUGA-1234",
		"ABCD1234":        "ABCD-1234",
		"123ABC-456":      "123ABC-456",
		"ＡＢＣ－１２３":         "ABC-123",
	}
	for input, want := range cases {
		got, ok := NormalizeCode(input)
		if !ok || got != want {
			t.Errorf("NormalizeCode(%q) = %q, %v; want %q", input, got, ok, want)
		}
	}
	for _, bad := range []any{"FC2-123", "FC2-PPV-123", "abc", nil, 123, "", "123456"} {
		if got, ok := NormalizeCode(bad); ok {
			t.Errorf("NormalizeCode(%v) = %q, true; want failure", bad, got)
		}
	}
}

func TestNormalizeActorNameNFKC(t *testing.T) {
	if got := NormalizeActorName("  ＡＢＣ 123  "); got != "ABC 123" {
		t.Fatalf("NormalizeActorName = %q", got)
	}
	if got := NormalizeActorName(123); got != "" {
		t.Fatalf("non-string actor = %q", got)
	}
}

func TestRankingURLContract(t *testing.T) {
	cases := []struct {
		source, period string
		page           int
		want           string
	}{
		{"javdb", "weekly", 1, "https://javdb.com/rankings/movies?p=weekly&t=censored&locale=en"},
		{"fc2", "monthly", 1, "https://adult.contents.fc2.com/ranking/article/monthly"},
		{"more_hot", "daily", 1, "https://missav.live/cn/today-hot"},
		{"more_hot", "weekly", 2, "https://missav.live/cn/weekly-hot?page=2"},
		{"javlibrary_top", "monthly", 1, "https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1"},
		{"javlibrary_wanted", "all", 3, "https://www.f101w.com/cn/vl_mostwanted.php?&mode=2&page=3"},
		{"unknown", "daily", 1, ""},
		{"javdb", "all", 1, "https://javdb.com/rankings/movies?p=all&t=censored&locale=en"},
	}
	for _, tc := range cases {
		if got := RankingPageURL(tc.source, tc.period, tc.page); got != tc.want {
			t.Errorf("RankingPageURL(%s,%s,%d) = %q, want %q", tc.source, tc.period, tc.page, got, tc.want)
		}
	}
}

func TestVerifiedURLMatches(t *testing.T) {
	cases := []struct {
		source, period string
		page           int
		url            string
		want           bool
	}{
		{"javdb", "weekly", 1, "https://javdb.com/rankings/movies?p=weekly&t=censored&locale=en", true},
		{"javdb", "weekly", 1, "https://javdb.com/rankings/movies?p=daily", false},
		{"javdb", "weekly", 1, "http://javdb.com/rankings/movies?p=weekly", true},
		{"javdb", "weekly", 1, "https://user:pw@javdb.com/rankings/movies?p=weekly", false},
		{"javdb", "weekly", 1, "https://evil.com/rankings/movies?p=weekly", false},
		{"javdb", "weekly", 1, "https://javdb.com/other?p=weekly", false},
		{"fc2", "daily", 1, "https://adult.contents.fc2.com/ranking/article/daily/", true},
		{"more_hot", "daily", 1, "https://missav.live/cn/today-hot", true},
		{"more_hot", "daily", 1, "https://missav.live/cn/today-hot?page=1", true},
		{"more_hot", "daily", 1, "https://missav.live/cn/today-hot?page=2", false},
		{"more_hot", "daily", 2, "https://missav.live/cn/today-hot?page=2", true},
		// MissAV's per-session mirror prefix is the same board page.
		{"more_hot", "daily", 1, "https://missav.live/dm170/cn/today-hot", true},
		{"more_hot", "weekly", 2, "https://missav.live/dm170/cn/weekly-hot?page=2", true},
		{"more_hot", "daily", 1, "https://missav.live/dm170/cn/today-hot?page=2", false},
		{"more_hot", "daily", 1, "https://missav.live/dm170/en/today-hot", false},
		{"more_hot", "daily", 1, "https://missav.live/en/today-hot", false},
		{"javlibrary_top", "monthly", 2, "https://www.f101w.com/cn/vl_bestrated.php?mode=1&page=2", true},
		{"javlibrary_top", "monthly", 2, "https://www.f101w.com/cn/vl_bestrated.php?mode=2&page=2", false},
		{"javlibrary_top", "all", 1, "https://www.f101w.com/cn/vl_bestrated.php?mode=2&page=1", true},
		{"unknown", "daily", 1, "https://example.com/", false},
	}
	for _, tc := range cases {
		if got := VerifiedURLMatches(tc.source, tc.period, tc.page, tc.url); got != tc.want {
			t.Errorf("VerifiedURLMatches(%s,%s,%d,%q) = %v, want %v", tc.source, tc.period, tc.page, tc.url, got, tc.want)
		}
	}
}

func TestSafeURLAndUtcTime(t *testing.T) {
	if got := SafeURL("https://javdb.com/", "/v/abc", []string{"jdbstatic.com"}); got != "" {
		t.Fatalf("SafeURL should reject path without cover host: %q", got)
	}
	if got := SafeURL("https://javdb.com/", "//c0.jdbstatic.com/a.jpg", []string{"jdbstatic.com"}); got != "https://c0.jdbstatic.com/a.jpg" {
		t.Fatalf("SafeURL cover = %q", got)
	}
	if got := SafeURL("https://javdb.com/", "https://sub.jdbstatic.com/a.jpg", []string{"jdbstatic.com"}); got != "https://sub.jdbstatic.com/a.jpg" {
		t.Fatalf("SafeURL subdomain = %q", got)
	}
	if got := SafeURL("https://javdb.com/", "http://c0.jdbstatic.com/a.jpg", []string{"jdbstatic.com"}); got != "" {
		t.Fatalf("SafeURL must require https: %q", got)
	}
	if got := SafeURL("https://javdb.com/", "https://u:p@jdbstatic.com/a.jpg", []string{"jdbstatic.com"}); got != "" {
		t.Fatalf("SafeURL must reject credentials: %q", got)
	}
	if got := UtcTime(0); got != "1970-01-01T00:00:00+00:00" {
		t.Fatalf("UtcTime = %q", got)
	}
	if !IsSourceError(NewSourceError("x", 403, "challenge")) || IsSourceError(selectionErr("y")) {
		t.Fatal("error classifiers broken")
	}
	if !strings.Contains(SourceName("javdb"), "JavDB") || SourceName("nope") != "nope" {
		t.Fatal("SourceName broken")
	}
}
