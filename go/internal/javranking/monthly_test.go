package javranking

import (
	"os"
	"strings"
	"testing"
)

func TestMonthlyTableUsesItsSourceAndKeepsPublishedRanks(t *testing.T) {
	body := markdown("dmm-monthly-2026-10", [][4]string{
		{"1", "MON-001", "First", "11"},
		{"3", "MON-003", "Third", "12"},
		{"100", "MON-100", "Last", "13"},
	}, "榜单")
	rows, err := ParseTable(body, "dmm-monthly-2026-10")
	if err != nil {
		t.Fatalf("ParseTable: %v", err)
	}
	if len(rows) != 3 || rows[0]["rank"] != 1 || rows[1]["rank"] != 3 || rows[2]["rank"] != 100 {
		t.Fatalf("rows = %v", rows)
	}
	for _, row := range rows {
		if row["source"] != MonthlySource {
			t.Fatalf("source = %v want %s", row["source"], MonthlySource)
		}
	}
	if rows[1]["source_url"] != Site+"videos/12/" {
		t.Fatalf("source_url = %v", rows[1]["source_url"])
	}
	_, err = ParseTable(body, "dmm-monthly-2026-11")
	if err == nil || !strings.Contains(err.Error(), "未收到该榜") {
		t.Fatalf("slug mismatch err = %v", err)
	}
}

func TestMonthlyFetchUsesBoardURLsMinimumAndCovers(t *testing.T) {
	setMonthlyMin(t, 2)
	body := markdown("dmm-monthly-2026-11", [][4]string{
		{"1", "MON-001", "First", "11"}, {"2", "MON-002", "Second", "12"},
	}, "榜单")
	cover := "https://static.javranking.cc/video/cover/12.webp"
	fetcher := &recordingFetcher{fetch: func(url string) (string, error) {
		if strings.HasSuffix(url, ".md") {
			return body, nil
		}
		return boardPageHTML(map[string]string{"MON-001": cover}), nil
	}}
	rows, err := FetchItems(MonthlySource, "2026-11", ItemFetchOptions{
		FetchMD: fetcher.call, CoverFetch: fetcher.call,
	})
	if err != nil {
		t.Fatalf("FetchItems: %v", err)
	}
	urls := fetcher.snapshot()
	if len(urls) != 2 || urls[0] != Base+"dmm-monthly-2026-11.md" || urls[1] != Base+"dmm-monthly-2026-11/" {
		t.Fatalf("requested = %v", urls)
	}
	if rows[0]["cover"] != cover || rows[1]["cover"] != "" {
		t.Fatalf("covers = %v %v", rows[0]["cover"], rows[1]["cover"])
	}

	setMonthlyMin(t, 3)
	_, err = FetchItems(MonthlySource, "2026-11", ItemFetchOptions{
		FetchMD: func(string) (string, error) { return body, nil },
	})
	if err == nil || !strings.Contains(err.Error(), "至少 3") {
		t.Fatalf("minimum err = %v", err)
	}
	_, err = FetchItems(MonthlySource, "2026-13", ItemFetchOptions{
		FetchMD: func(string) (string, error) { return body, nil },
	})
	if err == nil || !strings.Contains(err.Error(), "周期无效") {
		t.Fatalf("invalid period err = %v", err)
	}
}

func TestCatalogPersistsMonthsAndCachesDirectoryFailures(t *testing.T) {
	now := 10000.0
	pages := []any{monthIndexMarkdown([]string{"2026-11", "2026-10"}), javError("目录不可用")}
	calls := 0
	fetch := func(string) (string, error) {
		calls++
		if len(pages) == 0 {
			return "", javError("目录不可用")
		}
		page := pages[0]
		pages = pages[1:]
		if err, ok := page.(error); ok {
			return "", err
		}
		return page.(string), nil
	}
	path := t.TempDir() + "/months.json"
	catalog := NewMonthlyCatalog(path, fetch, func() float64 { return now }, 60)
	if got := catalog.Months(false); !equalStrings(got, []string{"2026-11", "2026-10"}) {
		t.Fatalf("months = %v", got)
	}
	stored := storedMap(t, path)
	months, _ := stored["months"].([]any)
	if len(months) != 2 || months[0] != "2026-11" || months[1] != "2026-10" {
		t.Fatalf("stored = %v", stored)
	}
	now += 61
	if got := catalog.Months(false); !equalStrings(got, []string{"2026-11", "2026-10"}) {
		t.Fatalf("months after ttl = %v", got)
	}
	if calls != 2 {
		t.Fatalf("calls after ttl = %d", calls)
	}
	now++
	if got := catalog.Months(false); !equalStrings(got, []string{"2026-11", "2026-10"}) {
		t.Fatalf("months after failed refresh = %v", got)
	}
	if calls != 2 {
		t.Fatalf("calls after cached failure = %d", calls)
	}
	// A fresh process reuses the saved listing without touching the directory.
	restarted := NewMonthlyCatalog(path, func(string) (string, error) {
		t.Fatal("directory must not be requested")
		return "", nil
	}, func() float64 { return 10001 }, 60)
	if got := restarted.Months(false); !equalStrings(got, []string{"2026-11", "2026-10"}) {
		t.Fatalf("restarted months = %v", got)
	}
}

func TestCatalogRefreshBypassesTTLAndKeepsKnownOnFailure(t *testing.T) {
	now := 10000.0
	calls := 0
	fetch := func(string) (string, error) {
		calls++
		if calls == 1 {
			return monthIndexMarkdown([]string{"2026-11", "2026-10"}), nil
		}
		return "", javError("目录不可用")
	}
	catalog := NewMonthlyCatalog("", fetch, func() float64 { return now }, 60)
	if got := catalog.Months(false); len(got) != 2 {
		t.Fatalf("months = %v", got)
	}
	if got := catalog.Months(true); len(got) != 2 || got[0] != "2026-11" {
		t.Fatalf("refresh months = %v", got)
	}
	if calls != 2 {
		t.Fatalf("refresh did not bypass ttl (calls=%d)", calls)
	}
	// Offline catalog keeps saved months and never calls a nil fetch.
	offline := NewMonthlyCatalog("", nil, func() float64 { return now }, 60)
	if got := offline.Months(true); len(got) != 0 {
		t.Fatalf("offline months = %v", got)
	}
}

func TestCatalogSavedMalformedFileIsIgnored(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/months.json"
	if err := os.WriteFile(path, []byte(`{"months": "not-a-list", "timestamp": 5}`), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	catalog := NewMonthlyCatalog(path, nil, func() float64 { return 100 }, 60)
	if got := catalog.Months(false); len(got) != 0 {
		t.Fatalf("malformed months = %v", got)
	}
	// Timestamps stored as booleans are not trusted (Python isinstance(bool, int) guard):
	// checked stays 0, so with now=60.5 and ttl=60 the directory is refetched
	// (a coerced True=1 would have kept it cached until 61).
	if err := os.WriteFile(path, []byte(`{"months": ["2026-11"], "timestamp": true}`), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	calls := 0
	catalog = NewMonthlyCatalog(path, func(string) (string, error) {
		calls++
		return monthIndexMarkdown([]string{"2026-12"}), nil
	}, func() float64 { return 60.5 }, 60)
	got := catalog.Months(false)
	if calls != 1 || !equalStrings(got, []string{"2026-12"}) {
		t.Fatalf("calls=%d months=%v", calls, got)
	}
}

func TestFetchMonthIndexDefaultAndErrors(t *testing.T) {
	months, err := FetchMonthIndex(func(url string) (string, error) {
		if url != IndexURL {
			t.Fatalf("url = %q", url)
		}
		return monthIndexMarkdown([]string{"2026-11", "2026-10", "2025-12"}), nil
	})
	if err != nil || !equalStrings(months, []string{"2026-11", "2026-10", "2025-12"}) {
		t.Fatalf("FetchMonthIndex = %v %v", months, err)
	}
	if _, err := FetchMonthIndex(func(string) (string, error) { return "", javError("boom") }); err == nil {
		t.Fatal("fetch error swallowed")
	}
}
